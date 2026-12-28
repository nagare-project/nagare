package transfer

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// EngineFile describes one file inside resolved torrent metadata using its original index.
type EngineFile struct {
	Index  int
	Path   string
	Length int64
}

// EngineAddResult is returned by EngineAdapter after registering a torrent in /download.
type EngineAddResult struct {
	EngineID int
	InfoHash string
	Name     string
	Files    []EngineFile
	Paused   bool
}

// EngineAdapter isolates the download manager from concrete HTTP/JNI bindings.
type EngineAdapter interface {
	ListOnly(ctx context.Context, body []byte, isMagnet bool) (*EngineAddResult, error)
	Add(ctx context.Context, body []byte, isMagnet bool, onlyFiles []int, paused bool) (*EngineAddResult, error)
	Pause(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	Start(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	UpdateOnlyFiles(ctx context.Context, engineID int, onlyFiles []int, expectedHash string, gen uint64) error
	Forget(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	Exists(ctx context.Context, infohash string) (engineID int, exists bool, err error)
	Stats(ctx context.Context, engineID int) (LiveProgress, bool, error)
}

// ManagerOptions configures the composite download manager.
type ManagerOptions struct {
	Store                   *Store
	StoreErr                error
	Legacy                  LegacyDownloader
	Engine                  EngineAdapter
	Root                    func() string
	IncludeDownloadsAndWait func(ctx context.Context, root string) error
	VolumeSpace             func(dir string) (totalBytes, freeBytes int64, err error)
	Exporter                DeliveryExporter
	MaxConcurrent           int
	EnableNewV2Adds         bool
	StagingBaseDir          string
	AllowReadOnlyV2         bool
	ResolveInfoHash         func(req torrentstream.DownloadRequest) (infohash string, body []byte, isMagnet bool, title string, err error)
	OnCompleteRemove        func(job Job)
	RateLimitArbiter        *RateLimitArbiter
}

// Manager composes legacy *torrentstream.Downloader jobs with SQLite-backed v2 jobs.
type Manager struct {
	opts        ManagerOptions
	arbiter     *RateLimitArbiter
	diagnostics *StallMonitor

	mu             sync.Mutex
	owners         map[string]OwnerKind
	live           map[string]LiveProgress
	engineIDByJob  map[string]int
	hashShards     [64]sync.Mutex
	suspended      bool
	closed         bool
	inFlightAddCnt int
}

// NewManager creates a composite Manager. If Store failed to open (StoreErr != nil),
// new v2 adds fail closed without falling back to creating duplicate legacy jobs.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = DefaultMaxConcurrent()
	}
	if opts.ResolveInfoHash == nil {
		opts.ResolveInfoHash = defaultResolveInfoHash
	}
	arbiter := opts.RateLimitArbiter
	if arbiter == nil {
		arbiter = NewRateLimitArbiter(nil)
	}
	m := &Manager{
		opts:          opts,
		arbiter:       arbiter,
		diagnostics:   NewStallMonitor(),
		owners:        map[string]OwnerKind{},
		live:          map[string]LiveProgress{},
		engineIDByJob: map[string]int{},
	}
	if err := m.reloadOwnership(context.Background()); err != nil && opts.StoreErr == nil {
		return nil, err
	}
	return m, nil
}

func defaultResolveInfoHash(req torrentstream.DownloadRequest) (string, []byte, bool, string, error) {
	magnet := strings.TrimSpace(req.Magnet)
	if magnet != "" {
		sanitized, ih, dn, _, err := torrentstream.SanitizeMagnetURI(magnet)
		if err != nil {
			return "", nil, false, "", errs.Wrap(errs.CategoryInput, "transfer.add",
				"磁力链接无法解析", "复制完整的 magnet: 链接后重试", err)
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = dn
		}
		return strings.ToLower(ih), []byte(sanitized), true, title, nil
	}
	return "", nil, false, strings.TrimSpace(req.Title), errs.New(errs.CategoryInput, "transfer.add",
		"当前适配器需要磁力链接或已解析的种子元数据", "请提供有效磁力链接后重试")
}

func (m *Manager) lockHash(infohash string) func() {
	h := strings.ToLower(strings.TrimSpace(infohash))
	hasher := fnv.New32a()
	_, _ = hasher.Write([]byte(h))
	shard := &m.hashShards[hasher.Sum32()%uint32(len(m.hashShards))]
	shard.Lock()
	return shard.Unlock
}

func (m *Manager) reloadOwnership(ctx context.Context) error {
	var legacy []torrentstream.DownloadView
	if m.opts.Legacy != nil {
		legacy = m.opts.Legacy.List()
	}
	var v2 []Job
	if m.opts.Store != nil {
		var err error
		v2, err = m.opts.Store.ListJobs(ctx)
		if err != nil {
			return err
		}
	}
	owners := buildOwnershipMap(legacy, v2)
	m.mu.Lock()
	m.owners = owners
	m.mu.Unlock()
	return nil
}

func (m *Manager) Ownership(infohash string) OwnerKind {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owners[strings.ToLower(strings.TrimSpace(infohash))]
}

func (m *Manager) stagingBaseDir() string {
	if m.opts.StagingBaseDir != "" {
		return filepath.Clean(m.opts.StagingBaseDir)
	}
	if m.opts.Store != nil {
		return filepath.Join(filepath.Dir(m.opts.Store.dbPath), "jobs")
	}
	return ""
}

func (m *Manager) liveSnapshot(jobID string) LiveProgress {
	m.mu.Lock()
	lp := m.live[jobID]
	m.mu.Unlock()
	return lp
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	c := m.closed
	m.mu.Unlock()
	return c
}

func (m *Manager) isHashInLegacy(infohash string) bool {
	if m.opts.Legacy == nil {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(infohash))
	for _, lv := range m.opts.Legacy.List() {
		if strings.EqualFold(strings.TrimSpace(lv.ID), want) {
			return true
		}
	}
	return false
}

func quarantinedErr(op string) error {
	return conflictErr(op, "该任务同时存在于旧版与新版存储中（ERR_OWNERSHIP_CONFLICT），已隔离保护", "请先核对数据后再处理")
}

func (m *Manager) resolveEngineID(ctx context.Context, j Job) (int, bool, error) {
	m.mu.Lock()
	engID, has := m.engineIDByJob[j.ID]
	m.mu.Unlock()
	if has {
		return engID, true, nil
	}
	if m.opts.Engine == nil {
		return 0, false, nil
	}
	id, exists, err := m.opts.Engine.Exists(ctx, j.InfoHash)
	if err != nil {
		return 0, false, err
	}
	if !exists {
		return 0, false, nil
	}
	m.mu.Lock()
	m.engineIDByJob[j.ID] = id
	m.mu.Unlock()
	return id, true, nil
}

func normalizeForOverlap(p string) string {
	clean := filepath.Clean(p)
	cur := clean
	var tail []string
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{r}, tail...)
			clean = filepath.Clean(filepath.Join(parts...))
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
	out := norm.NFC.String(clean)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		out = strings.ToLower(out)
	}
	return out
}

func pathsOverlap(a, b string) bool {
	ca := normalizeForOverlap(a)
	cb := normalizeForOverlap(b)
	if ca == cb {
		return true
	}
	if rel, err := filepath.Rel(ca, cb); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	if rel, err := filepath.Rel(cb, ca); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	return false
}

func (m *Manager) safeRemoveOwnedStagingDir(j Job) error {
	base := m.stagingBaseDir()
	if base == "" || j.ID == "" || j.Staging == "" {
		return nil
	}
	if !isValidJobID(j.ID) {
		return fmt.Errorf("refusing invalid job id")
	}
	if !filepath.IsAbs(j.Staging) || !filepath.IsAbs(base) {
		return fmt.Errorf("refusing non-absolute staging path")
	}
	cleanBase := filepath.Clean(base)
	expected := filepath.Join(cleanBase, j.ID, "payload")
	if filepath.Clean(j.Staging) != expected {
		return fmt.Errorf("refusing unexpected staging path")
	}
	jobDir := filepath.Dir(expected)
	if j.Root != "" && pathsOverlap(jobDir, j.Root) {
		return fmt.Errorf("refusing staging path overlapping download root")
	}
	if m.opts.Store != nil {
		v2Dir := filepath.Dir(m.opts.Store.dbPath)
		if err := checkNoSymlinkPath(v2Dir); err != nil {
			return err
		}
	}
	if err := checkNoSymlinkPath(cleanBase); err != nil {
		return err
	}
	baseRoot, err := os.OpenRoot(cleanBase)
	if err != nil {
		return err
	}
	defer func() { _ = baseRoot.Close() }()
	info, err := baseRoot.Lstat(j.ID)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing non-directory or symlink staging entry")
	}
	return baseRoot.RemoveAll(j.ID)
}

func (m *Manager) activeSlotCountLocked(v2 []Job, legacy []torrentstream.DownloadView) int {
	count := 0
	for _, lv := range legacy {
		if lv.Active() {
			count++
		}
	}
	for _, j := range v2 {
		if j.Wanted == WantedRun && (j.Phase == PhaseChecking || j.Phase == PhaseDownloading) {
			count++
		}
	}
	return count
}

// Add routes a download request under per-infohash serialization so concurrent
// submissions of the same hash create only one record and one writer.
func (m *Manager) Add(ctx context.Context, req torrentstream.DownloadRequest) (torrentstream.DownloadView, error) {
	ih, body, isMagnet, title, err := m.opts.ResolveInfoHash(req)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}

	unlock := m.lockHash(ih)
	defer unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.add", "下载器已关闭", "")
	}
	m.mu.Unlock()

	if m.opts.StoreErr != nil {
		return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryStorage, "transfer.add",
			"下载任务数据库不可用，已暂停新增下载", "保留数据目录并重启或检查磁盘空间后重试", m.opts.StoreErr)
	}

	// Re-check ownership under the hash lock.
	if err := m.reloadOwnership(ctx); err != nil {
		return torrentstream.DownloadView{}, err
	}

	if m.opts.Store != nil {
		if existing, ok, err := m.opts.Store.GetJobByInfoHash(ctx, ih); err != nil {
			return torrentstream.DownloadView{}, err
		} else if ok {
			m.mu.Lock()
			lp := m.live[existing.ID]
			q := m.owners[ih] == OwnerQuarantined
			m.mu.Unlock()
			return ProjectJobView(existing, lp, q), nil
		}
	}

	if m.opts.Legacy != nil {
		for _, lv := range m.opts.Legacy.List() {
			if strings.EqualFold(lv.ID, ih) {
				return lv, nil
			}
		}
	}

	// If v2 new adds are disabled (legacy mode), delegate to legacy downloader.
	if !m.opts.EnableNewV2Adds || m.opts.Store == nil {
		if m.opts.Legacy == nil {
			return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.add",
				"磁力下载引擎未启用", "")
		}
		v, err := m.opts.Legacy.Add(ctx, req)
		if err == nil {
			_ = m.reloadOwnership(ctx)
		}
		return v, err
	}

	if m.opts.Store.readOnly {
		return torrentstream.DownloadView{}, readOnlyErr("transfer.add", "当前处于只读兼容模式，无法新建下载任务")
	}

	root := ""
	if m.opts.Root != nil {
		root = strings.TrimSpace(m.opts.Root())
	}
	if root == "" || !filepath.IsAbs(root) || strings.ContainsRune(root, '\x00') {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInput, "transfer.add",
			"下载目录未配置或无效", "先在设置中选择有效的绝对路径下载目录")
	}
	cleanRoot := filepath.Clean(root)
	v2Dir := filepath.Dir(m.opts.Store.dbPath)
	stagingBase := m.stagingBaseDir()
	if pathsOverlap(cleanRoot, v2Dir) || (stagingBase != "" && pathsOverlap(cleanRoot, stagingBase)) {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInput, "transfer.add",
			"下载目录不能与内部数据目录重叠", "请选择其他文件夹作为下载目录")
	}

	jobID, err := newJobID()
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	stagingDir := filepath.Join(stagingBase, jobID, "payload")

	// Resolve metadata first when an EngineAdapter is attached; never pass overwrite=true.
	var files []JobFile
	phase := PhaseQueued
	if m.opts.Engine != nil && len(body) > 0 {
		res, err := m.opts.Engine.ListOnly(ctx, body, isMagnet)
		if err != nil {
			return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryTorrent, "transfer.add",
				"无法解析种子元数据", "稍后重试或更换其他资源", err)
		}
		if res.InfoHash != "" && !strings.EqualFold(res.InfoHash, ih) {
			return torrentstream.DownloadView{}, errs.New(errs.CategoryInput, "transfer.add",
				"种子哈希与请求不匹配", "请检查链接后重试")
		}
		if res.Name != "" && title == "" {
			title = res.Name
		}
		files = make([]JobFile, 0, len(res.Files))
		for _, f := range res.Files {
			cleanRel, pathErr := SanitizeRelativePath(f.Path)
			if pathErr != nil {
				return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryInput, "transfer.add",
					"种子包含非法文件路径", "已拒绝该种子", pathErr)
			}
			files = append(files, JobFile{
				JobID:        jobID,
				FileIdx:      f.Index,
				RelativePath: cleanRel,
				ByteLength:   f.Length,
				Selected:     true,
			})
		}
	}

	// Reserve concurrency slot atomically under m.mu to prevent cross-hash races
	// and Add-vs-Suspend races before calling Engine.Add.
	var legacyViews []torrentstream.DownloadView
	if m.opts.Legacy != nil {
		legacyViews = m.opts.Legacy.List()
	}
	allV2, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	wanted := WantedRun
	reservedSlot := false
	if m.opts.Engine != nil {
		m.mu.Lock()
		if !m.closed && !m.suspended && m.activeSlotCountLocked(allV2, legacyViews)+m.inFlightAddCnt < m.opts.MaxConcurrent {
			m.inFlightAddCnt++
			reservedSlot = true
		}
		m.mu.Unlock()
	}
	if reservedSlot {
		defer func() {
			m.mu.Lock()
			m.inFlightAddCnt--
			m.mu.Unlock()
		}()
		onlyFiles := make([]int, 0, len(files))
		for _, f := range files {
			if f.Selected {
				onlyFiles = append(onlyFiles, f.FileIdx)
			}
		}
		added, addErr := m.opts.Engine.Add(ctx, body, isMagnet, onlyFiles, false)
		if addErr != nil {
			return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryTorrent, "transfer.add",
				"无法启动新版下载任务", "稍后重试", addErr)
		}
		phase = PhaseDownloading
		m.mu.Lock()
		m.engineIDByJob[jobID] = added.EngineID
		m.mu.Unlock()
	}

	sourceKind := "torrent"
	if isMagnet {
		sourceKind = "magnet"
	}
	job, err := m.opts.Store.CreateJob(ctx, Job{
		ID:              jobID,
		InfoHash:        ih,
		Generation:      1,
		Wanted:          wanted,
		Phase:           phase,
		SourceKind:      sourceKind,
		SourceRef:       string(body),
		Title:           title,
		Root:            cleanRoot,
		Staging:         stagingDir,
		DestinationKind: DestLocal,
	}, files)
	if err != nil {
		// Clean up engine registration if DB insert failed.
		if m.opts.Engine != nil {
			m.mu.Lock()
			engID, has := m.engineIDByJob[jobID]
			delete(m.engineIDByJob, jobID)
			m.mu.Unlock()
			if has {
				bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				if fErr := m.opts.Engine.Forget(bgCtx, engID, ih, 1); fErr != nil {
					log.Printf("transfer: rollback forget failed for %s: %v", ih, fErr)
				}
				cancel()
			}
		}
		if existing, ok, getErr := m.opts.Store.GetJobByInfoHash(ctx, ih); getErr == nil && ok {
			return ProjectJobView(existing, m.liveSnapshot(existing.ID), false), nil
		}
		return torrentstream.DownloadView{}, err
	}

	m.mu.Lock()
	m.owners[ih] = OwnerV2
	lp := m.live[job.ID]
	m.mu.Unlock()
	return ProjectJobView(job, lp, false), nil
}

// List returns the merged, deduplicated view of both v2 SQLite jobs and legacy downloads.
func (m *Manager) List() []torrentstream.DownloadView {
	var legacy []torrentstream.DownloadView
	if m.opts.Legacy != nil {
		legacy = m.opts.Legacy.List()
	}
	var v2 []Job
	storeOK := true
	if m.opts.Store != nil {
		if jobs, err := m.opts.Store.ListJobs(context.Background()); err == nil {
			v2 = jobs
		} else {
			storeOK = false
		}
	}
	m.mu.Lock()
	liveCopy := make(map[string]LiveProgress, len(m.live))
	for k, v := range m.live {
		liveCopy[k] = v
	}
	var owners map[string]OwnerKind
	if storeOK {
		owners = buildOwnershipMap(legacy, v2)
		m.owners = owners
	} else {
		owners = make(map[string]OwnerKind, len(m.owners))
		for k, v := range m.owners {
			owners[k] = v
		}
	}
	m.mu.Unlock()
	return mergeViews(legacy, v2, liveCopy, owners)
}

// ActiveSummary aggregates active jobs across both engines, excluding paused v2 jobs.
func (m *Manager) ActiveSummary() (active bool, count int, title string) {
	for _, item := range m.List() {
		if !item.Active() {
			continue
		}
		count++
		if title == "" {
			title = strings.TrimSpace(item.Name)
			if title == "" {
				title = strings.TrimSpace(item.Title)
			}
		}
	}
	return count > 0, count, title
}

// Remove deletes a download record. For committing v2 jobs it returns 409 conflict.
// For done v2 jobs it removes only the DB record and preserves published user files.
func (m *Manager) Remove(id string) (bool, error) {
	if m.isClosed() {
		return false, errs.New(errs.CategoryInternal, "transfer.remove", "下载器已关闭", "")
	}
	ctx := context.Background()
	h := strings.ToLower(strings.TrimSpace(id))
	unlock := m.lockHash(h)
	defer unlock()

	if m.opts.Store != nil {
		if j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h); err != nil {
			return false, err
		} else if ok {
			if m.isHashInLegacy(h) {
				return false, quarantinedErr("transfer.remove")
			}
			if m.opts.Store.readOnly {
				return false, readOnlyErr("transfer.remove", "只读兼容模式下无法移除新任务")
			}
			if j.Phase == PhaseCommitting {
				return false, conflictErr("transfer.remove", "任务正在校验并入库，暂不允许删除", "请等待提交完成或重试提交后再操作")
			}
			// Mark removing before asking engine to forget active handle.
			if j.Phase != PhaseDone && j.Phase != PhaseFailed {
				j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRemove, PhaseRemoving, j.ErrorCode, true)
				if err != nil {
					return false, err
				}
				engID, has, err := m.resolveEngineID(ctx, j)
				if err != nil {
					return false, err
				}
				if has && m.opts.Engine != nil {
					if err := m.opts.Engine.Forget(ctx, engID, j.InfoHash, j.Generation); err != nil {
						return false, err
					}
				}
				// Only remove this job's verified private staging dir, never published user files.
				if rmErr := m.safeRemoveOwnedStagingDir(j); rmErr != nil {
					log.Printf("transfer: remove staging dir for %s failed: %v", j.ID, rmErr)
				}
			}
			if err := m.opts.Store.DeleteJob(ctx, j.ID); err != nil {
				return false, err
			}
			m.mu.Lock()
			delete(m.engineIDByJob, j.ID)
			delete(m.live, j.ID)
			delete(m.owners, h)
			m.mu.Unlock()
			if m.opts.OnCompleteRemove != nil {
				m.opts.OnCompleteRemove(j)
			}
			return true, nil
		}
	}

	if m.opts.Legacy != nil {
		ok, err := m.opts.Legacy.Remove(id)
		if err == nil && ok {
			m.mu.Lock()
			delete(m.owners, h)
			m.mu.Unlock()
		}
		return ok, err
	}
	return false, nil
}

// PauseJob persists user pause intent (wanted='pause') before instructing the engine to pause.
func (m *Manager) PauseJob(ctx context.Context, id string) (torrentstream.DownloadView, error) {
	if m.isClosed() {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.pause", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return torrentstream.DownloadView{}, conflictErr("transfer.pause", "旧下载任务不支持暂停", "")
	}
	h := strings.ToLower(strings.TrimSpace(id))
	unlock := m.lockHash(h)
	defer unlock()

	j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if !ok {
		return torrentstream.DownloadView{}, notFoundErr("transfer.pause")
	}
	if m.isHashInLegacy(h) {
		return torrentstream.DownloadView{}, quarantinedErr("transfer.pause")
	}
	if m.opts.Store.readOnly {
		return torrentstream.DownloadView{}, readOnlyErr("transfer.pause", "只读兼容模式下无法暂停任务")
	}
	if j.Phase == PhasePaused && j.Wanted == WantedPause {
		// Re-send Engine.Pause idempotently so retries heal any prior DB/engine divergence.
		if engID, has, rErr := m.resolveEngineID(ctx, j); rErr == nil && has && m.opts.Engine != nil {
			_ = m.opts.Engine.Pause(ctx, engID, j.InfoHash, j.Generation)
		}
		return ProjectJobView(j, m.liveSnapshot(j.ID), false), nil
	}
	if j.Phase == PhaseCommitting || j.Phase == PhaseDone || j.Phase == PhaseRemoving {
		return torrentstream.DownloadView{}, conflictErr("transfer.pause", "当前阶段不支持暂停", "")
	}

	j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedPause, PhasePaused, j.ErrorCode, true)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if has && m.opts.Engine != nil {
		if err := m.opts.Engine.Pause(ctx, engID, j.InfoHash, j.Generation); err != nil {
			return torrentstream.DownloadView{}, err
		}
	}
	m.mu.Lock()
	lp := m.live[j.ID]
	lp.DownRate = 0
	m.live[j.ID] = lp
	m.mu.Unlock()
	return ProjectJobView(j, lp, false), nil
}

func (m *Manager) commitDeps() CommitDeps {
	return CommitDeps{
		Store:                   m.opts.Store,
		Engine:                  m.opts.Engine,
		StagingBaseDir:          m.stagingBaseDir(),
		IncludeDownloadsAndWait: m.opts.IncludeDownloadsAndWait,
		VolumeSpace:             m.opts.VolumeSpace,
		ReservedBytes:           m.pendingReservedBytes,
		Exporter:                m.opts.Exporter,
	}
}

func (m *Manager) pendingReservedBytes() int64 {
	if m.opts.Store == nil {
		return 0
	}
	jobs, err := m.opts.Store.ListJobs(context.Background())
	if err != nil {
		return 0
	}
	var total int64
	for _, j := range jobs {
		if j.Phase == PhaseDownloading || j.Phase == PhaseChecking || j.Phase == PhaseQueued {
			files, fErr := m.opts.Store.ListFiles(context.Background(), j.ID)
			if fErr != nil {
				continue
			}
			for _, f := range files {
				if f.Selected {
					total = satAddInt64(total, max(f.ByteLength, 0))
				}
			}
		}
	}
	return total
}

// CommitJob executes the safe commit protocol for the specified job ID under per-infohash lock.
func (m *Manager) CommitJob(ctx context.Context, jobID string) (Job, error) {
	if m.isClosed() {
		return Job{}, errs.New(errs.CategoryInternal, "transfer.commit", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return Job{}, conflictErr("transfer.commit", "旧下载任务不支持提交协议", "")
	}
	j, ok, err := m.opts.Store.GetJob(ctx, jobID)
	if err != nil {
		return Job{}, err
	}
	if !ok {
		return Job{}, notFoundErr("transfer.commit")
	}
	unlock := m.lockHash(j.InfoHash)
	defer unlock()
	return CommitJob(ctx, jobID, m.commitDeps())
}

// Reconcile reconciles SQLite state against engine records and disk artifacts under per-infohash lock.
func (m *Manager) Reconcile(ctx context.Context, engineHashes []string) (ReconcileReport, error) {
	if m.isClosed() {
		return ReconcileReport{}, errs.New(errs.CategoryInternal, "transfer.reconcile", "下载器已关闭", "")
	}
	if m.opts.Store == nil || m.opts.Store.readOnly {
		return ReconcileReport{}, nil
	}
	return reconcileWithLock(ctx, m.commitDeps(), engineHashes, m.lockHash)
}

// ResumeJob persists wanted='run' and resumes a paused/failed job (respecting concurrency cap).
// If a job is blocked in phase='committing' with an errorCode, ResumeJob retries delivery only.
func (m *Manager) ResumeJob(ctx context.Context, id string) (torrentstream.DownloadView, error) {
	if m.isClosed() {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.resume", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return torrentstream.DownloadView{}, conflictErr("transfer.resume", "旧下载任务不支持恢复", "")
	}
	h := strings.ToLower(strings.TrimSpace(id))
	unlock := m.lockHash(h)
	defer unlock()

	j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if !ok {
		return torrentstream.DownloadView{}, notFoundErr("transfer.resume")
	}
	if m.isHashInLegacy(h) {
		return torrentstream.DownloadView{}, quarantinedErr("transfer.resume")
	}
	if m.opts.Store.readOnly {
		return torrentstream.DownloadView{}, readOnlyErr("transfer.resume", "只读兼容模式下无法恢复任务")
	}
	if j.Phase == PhaseDone || j.Phase == PhaseRemoving {
		return torrentstream.DownloadView{}, conflictErr("transfer.resume", "当前阶段不支持恢复", "")
	}
	if j.Phase == PhaseDownloading && j.Wanted == WantedRun {
		return ProjectJobView(j, m.liveSnapshot(j.ID), false), nil
	}
	if j.Phase == PhaseCommitting {
		if j.ErrorCode != "" {
			committed, cErr := CommitJob(ctx, j.ID, m.commitDeps())
			if cErr != nil {
				return ProjectJobView(committed, m.liveSnapshot(committed.ID), false), cErr
			}
			return ProjectJobView(committed, m.liveSnapshot(committed.ID), false), nil
		}
		return ProjectJobView(j, m.liveSnapshot(j.ID), false), nil
	}

	nextPhase := PhaseQueued
	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	m.mu.Lock()
	suspended := m.suspended
	m.mu.Unlock()

	if m.opts.Engine != nil && has && !suspended {
		allV2, _ := m.opts.Store.ListJobs(ctx)
		var legacy []torrentstream.DownloadView
		if m.opts.Legacy != nil {
			legacy = m.opts.Legacy.List()
		}
		m.mu.Lock()
		canStart := m.activeSlotCountLocked(allV2, legacy)+m.inFlightAddCnt < m.opts.MaxConcurrent
		m.mu.Unlock()
		if canStart {
			nextPhase = PhaseDownloading
		}
	}
	j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, nextPhase, "", true)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if nextPhase == PhaseDownloading && m.opts.Engine != nil && has {
		if err := m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation); err != nil {
			_, _ = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, PhaseQueued, "", true)
			return torrentstream.DownloadView{}, err
		}
	}
	return ProjectJobView(j, m.liveSnapshot(j.ID), false), nil
}

// UpdateSelection updates selected files for a queued or paused v2 job with optimistic locking.
func (m *Manager) UpdateSelection(ctx context.Context, id string, expectedRev int, onlyFiles []int) (torrentstream.DownloadView, error) {
	if m.isClosed() {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.selection", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return torrentstream.DownloadView{}, conflictErr("transfer.selection", "旧下载任务不支持改选", "")
	}
	h := strings.ToLower(strings.TrimSpace(id))
	unlock := m.lockHash(h)
	defer unlock()

	j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if !ok {
		return torrentstream.DownloadView{}, notFoundErr("transfer.selection")
	}
	if m.isHashInLegacy(h) {
		return torrentstream.DownloadView{}, quarantinedErr("transfer.selection")
	}
	if m.opts.Store.readOnly {
		return torrentstream.DownloadView{}, readOnlyErr("transfer.selection", "只读兼容模式下无法修改选集")
	}
	updated, err := m.opts.Store.UpdateSelection(ctx, j.ID, expectedRev, onlyFiles)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	engID, has, err := m.resolveEngineID(ctx, updated)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if has && m.opts.Engine != nil {
		sorted := append([]int(nil), onlyFiles...)
		sort.Ints(sorted)
		if err := m.opts.Engine.UpdateOnlyFiles(ctx, engID, sorted, updated.InfoHash, updated.Generation); err != nil {
			return torrentstream.DownloadView{}, err
		}
	}
	return ProjectJobView(updated, m.liveSnapshot(updated.ID), false), nil
}

// DownloadFiles returns the job's selection revision and safe file view list
// (original file indices, display relative paths, never private absolute paths).
func (m *Manager) DownloadFiles(ctx context.Context, id string) (int, []torrentstream.DownloadFileView, error) {
	rev, files, err := m.ListFiles(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	out := make([]torrentstream.DownloadFileView, 0, len(files))
	for _, f := range files {
		cleanRel, sErr := SanitizeRelativePath(f.RelativePath)
		if sErr != nil {
			continue
		}
		out = append(out, torrentstream.DownloadFileView{
			FileIdx:  f.FileIdx,
			Name:     cleanRel,
			Length:   f.ByteLength,
			Selected: f.Selected,
		})
	}
	return rev, out, nil
}

// ListFiles returns the job's selection revision and file list (original indices, no private paths).
func (m *Manager) ListFiles(ctx context.Context, id string) (int, []JobFile, error) {
	if m.isClosed() {
		return 0, nil, errs.New(errs.CategoryInternal, "transfer.files", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return 0, nil, conflictErr("transfer.files", "旧下载任务不支持文件列表查询", "")
	}
	h := strings.ToLower(strings.TrimSpace(id))
	j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h)
	if err != nil {
		return 0, nil, err
	}
	if !ok {
		return 0, nil, notFoundErr("transfer.files")
	}
	files, err := m.opts.Store.ListFiles(ctx, j.ID)
	if err != nil {
		return 0, nil, err
	}
	return j.SelectionRev, files, nil
}

// Suspend pauses running engine tasks WITHOUT changing persisted wanted='run' intent.
func (m *Manager) Suspend() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suspended = true
	m.mu.Unlock()
	if m.opts.Store == nil || m.opts.Engine == nil || m.opts.Store.readOnly {
		return
	}
	ctx := context.Background()
	jobs, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return
	}
	for _, j := range jobs {
		if j.Wanted != WantedRun {
			continue
		}
		if j.Phase == PhaseChecking || j.Phase == PhaseDownloading {
			engID, has, err := m.resolveEngineID(ctx, j)
			if err == nil && has {
				_ = m.opts.Engine.Pause(ctx, engID, j.InfoHash, j.Generation)
			}
		}
	}
}

// Resume restarts only jobs with persisted wanted='run' (never resurrecting user-paused jobs).
func (m *Manager) Resume() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suspended = false
	m.mu.Unlock()

	if m.opts.Legacy != nil {
		m.opts.Legacy.Resume()
	}
	if m.opts.Store == nil || m.opts.Engine == nil || m.opts.Store.readOnly {
		return
	}
	ctx := context.Background()
	allJobs, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return
	}
	queuedJobs, err := m.opts.Store.ListQueuedFIFO(ctx)
	if err != nil {
		return
	}

	// Build candidate order: already-downloading jobs first, then queued FIFO.
	candidates := make([]Job, 0, len(allJobs))
	for _, j := range allJobs {
		if j.Wanted == WantedRun && j.Phase == PhaseDownloading {
			candidates = append(candidates, j)
		}
	}
	candidates = append(candidates, queuedJobs...)

	for _, cand := range candidates {
		unlock := m.lockHash(cand.InfoHash)
		if m.isClosed() {
			unlock()
			return
		}
		j, ok, err := m.opts.Store.GetJob(ctx, cand.ID)
		if err != nil || !ok || j.Wanted != WantedRun || m.isHashInLegacy(j.InfoHash) {
			unlock()
			continue
		}
		if j.Phase != PhaseDownloading && j.Phase != PhaseQueued {
			unlock()
			continue
		}
		engID, has, err := m.resolveEngineID(ctx, j)
		if err != nil || !has {
			unlock()
			continue
		}
		if j.Phase == PhaseQueued {
			allV2, err := m.opts.Store.ListJobs(ctx)
			if err != nil {
				unlock()
				continue
			}
			var legacy []torrentstream.DownloadView
			if m.opts.Legacy != nil {
				legacy = m.opts.Legacy.List()
			}
			m.mu.Lock()
			canStart := !m.suspended && m.activeSlotCountLocked(allV2, legacy)+m.inFlightAddCnt < m.opts.MaxConcurrent
			m.mu.Unlock()
			if !canStart {
				unlock()
				continue
			}
			// Transition queued -> downloading BEFORE calling Engine.Start.
			j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, PhaseDownloading, "", true)
			if err != nil {
				unlock()
				continue
			}
			if err := m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation); err != nil {
				_, _ = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, PhaseQueued, "", true)
			}
		} else {
			_ = m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation)
		}
		unlock()
	}
}

// Close closes legacy downloader and SQLite store cleanly.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()

	var firstErr error
	if m.opts.Legacy != nil {
		if err := m.opts.Legacy.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if m.opts.Store != nil {
		if err := m.opts.Store.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if m.arbiter != nil {
		m.arbiter.Close()
	}
	return firstErr
}

// ErrConflictStatus helper reports whether err represents a 409 conflict.
func ErrConflictStatus(err error) bool {
	return errors.Is(err, ErrConflict)
}

// OnPlaybackLease connects torrent playback generation leases to the
// download-scope RateLimitArbiter. Local file playback never invokes this.
func (m *Manager) OnPlaybackLease(active bool, gen uint64) {
	if m == nil || m.arbiter == nil {
		return
	}
	if active {
		m.arbiter.AcquirePlaybackLease(gen)
		return
	}
	m.arbiter.ReleasePlaybackLease(gen)
}

// RateLimitArbiter returns the manager's bandwidth arbiter.
func (m *Manager) RateLimitArbiter() *RateLimitArbiter {
	return m.arbiter
}

// Diagnostics returns the manager's stall diagnostics monitor.
func (m *Manager) Diagnostics() *StallMonitor {
	return m.diagnostics
}

// FormatJobError returns a short safe message for logs/diagnostics.
func FormatJobError(j Job) string {
	if j.ErrorCode != "" {
		return fmt.Sprintf("%s (%s)", j.Phase, j.ErrorCode)
	}
	return j.Phase
}
