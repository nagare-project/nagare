package transfer

import (
	"context"
	"encoding/base64"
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
	Add(ctx context.Context, body []byte, isMagnet bool, onlyFiles []int, paused bool, jobID string) (*EngineAddResult, error)
	Pause(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	Start(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	UpdateOnlyFiles(ctx context.Context, engineID int, onlyFiles []int, expectedHash string, gen uint64) error
	Forget(ctx context.Context, engineID int, expectedHash string, gen uint64) error
	Exists(ctx context.Context, infohash string) (engineID int, exists bool, err error)
	Stats(ctx context.Context, engineID int) (LiveProgress, bool, error)
}

// DirtyBootChecker is an optional extension on EngineAdapter for detecting dirty-boot mode.
type DirtyBootChecker interface {
	DirtyBoot(ctx context.Context) (bool, error)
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
	PollInterval            time.Duration
	EnableNewV2Adds         bool
	StagingBaseDir          string
	AllowReadOnlyV2         bool
	ResolveInfoHash         func(req torrentstream.DownloadRequest) (infohash string, body []byte, isMagnet bool, title string, err error)
	FetchTorrent            func(ctx context.Context, rawURL string) (infoHash string, rawBytes []byte, name string, err error)
	Trackers                func() []string
	OnCompleteRemove        func(job Job)
	OnClose                 func()
	RateLimitArbiter        *RateLimitArbiter
	// SeedAfterDownload reports whether completed downloads continue seeding.
	// nil defaults to false.
	SeedAfterDownload func() bool
	// MaxActiveSeeding caps concurrently active seeding jobs (0 uses platform default).
	MaxActiveSeeding int
	// DirtyBootDropSeeding drops persisted seeding jobs on dirty boot without rechecking (Android policy).
	DirtyBootDropSeeding bool
	// IsDirtyBoot optionally overrides DirtyBootChecker detection on Engine.
	IsDirtyBoot func(ctx context.Context) (bool, error)
}

// Manager composes legacy *torrentstream.Downloader jobs with SQLite-backed v2 jobs.
type Manager struct {
	opts        ManagerOptions
	arbiter     *RateLimitArbiter
	diagnostics *StallMonitor
	poller      *ActivePoller
	nowFn       func() time.Time

	mu                  sync.Mutex
	owners              map[string]OwnerKind
	live                map[string]LiveProgress
	engineIDByJob       map[string]int
	persistedProgress   map[string][2]int64
	persistedProgressAt map[string]time.Time
	lastEngineUploaded  map[string]int64
	persistedUploaded   map[string]int64
	persistedUploadedAt map[string]time.Time
	activeSeedingJobs   map[string]struct{}
	dirtyBootChecked    bool
	dirtyBootActive     bool
	recheckingSeedJob   string
	dirtyRecheckedSeeds map[string]struct{}
	rateHistory         map[string][]rateSamplePoint
	hashShards          [64]sync.Mutex
	suspended           bool
	closed              bool
	inFlightAddCnt      int
	pollStarted         bool
	pollCtx             context.Context
	pollCancel          context.CancelFunc
	pollWG              sync.WaitGroup
}

type rateSamplePoint struct {
	at        time.Time
	rate      int64
	bytesDone int64
}

const (
	rateWindowDuration       = 8 * time.Second
	rateIdleZeroDuration     = 6 * time.Second
	rateMinDisplayBps        = 1024
	rateHistoryMaxPoints     = 16
	progressPersistMinGap    = 5 * time.Second
	progressPersistMinDeltaB = 256 * 1024
	uploadedPersistMinGap    = 15 * time.Second
	uploadedPersistMinDeltaB = 512 * 1024

	// DefaultDesktopMaxActiveSeeding and DefaultAndroidMaxActiveSeeding bound
	// concurrently active seeding jobs (second layer alongside sidecar global conn cap).
	DefaultDesktopMaxActiveSeeding = 4
	DefaultAndroidMaxActiveSeeding = 2
)

// DefaultMaxActiveSeeding returns the platform default concurrent seeding cap.
func DefaultMaxActiveSeeding() int {
	if runtime.GOOS == "android" {
		return DefaultAndroidMaxActiveSeeding
	}
	return DefaultDesktopMaxActiveSeeding
}

// NewManager creates a composite Manager. If Store failed to open (StoreErr != nil),
// new v2 adds fail closed without falling back to creating duplicate legacy jobs.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = DefaultMaxConcurrent()
	}
	if opts.MaxActiveSeeding <= 0 {
		opts.MaxActiveSeeding = DefaultMaxActiveSeeding()
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = time.Second
	}
	arbiter := opts.RateLimitArbiter
	if arbiter == nil {
		arbiter = NewRateLimitArbiter(nil)
	}
	m := &Manager{
		opts:                opts,
		arbiter:             arbiter,
		diagnostics:         NewStallMonitor(),
		poller:              NewActivePollerWithInterval(opts.PollInterval),
		nowFn:               time.Now,
		owners:              map[string]OwnerKind{},
		live:                map[string]LiveProgress{},
		engineIDByJob:       map[string]int{},
		persistedProgress:   map[string][2]int64{},
		persistedProgressAt: map[string]time.Time{},
		lastEngineUploaded:  map[string]int64{},
		persistedUploaded:   map[string]int64{},
		persistedUploadedAt: map[string]time.Time{},
		activeSeedingJobs:   map[string]struct{}{},
		dirtyRecheckedSeeds: map[string]struct{}{},
		rateHistory:         map[string][]rateSamplePoint{},
	}
	if err := m.reloadOwnership(context.Background()); err != nil && opts.StoreErr == nil {
		return nil, err
	}
	return m, nil
}

const (
	maxPersistedTorrentBytes = 4 << 20
	maxPersistedMagnetBytes  = 64 << 10
	errCodeSourceCorrupt     = "ERR_SOURCE_CORRUPT"
)

var errCorruptJobSource = errors.New("corrupt persisted job source")

type preloadedLegacyAdder interface {
	AddWithMeta(ctx context.Context, req torrentstream.DownloadRequest, infoHash string, rawTorrent []byte) (torrentstream.DownloadView, error)
}

func isHexInfoHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (m *Manager) resolveRequest(ctx context.Context, req torrentstream.DownloadRequest) (string, []byte, bool, string, error) {
	if m.opts.ResolveInfoHash != nil {
		return m.opts.ResolveInfoHash(req)
	}
	magnet := strings.TrimSpace(req.Magnet)
	torrentURL := strings.TrimSpace(req.TorrentURL)
	if (magnet == "") == (torrentURL == "") {
		return "", nil, false, "", errs.New(errs.CategoryInput, "transfer.add",
			"需要提供一条磁力链接或种子文件地址", "换一条资源后重试")
	}
	var extraTrackers []string
	if m.opts.Trackers != nil {
		extraTrackers = m.opts.Trackers()
	}
	title := strings.TrimSpace(req.Title)
	if magnet != "" {
		sanitized, ih, dn, _, err := torrentstream.SanitizeMagnetURI(magnet)
		if err != nil {
			return "", nil, false, "", errs.Wrap(errs.CategoryInput, "transfer.add",
				"磁力链接无法解析", "复制完整的 magnet: 链接后重试", err)
		}
		if title == "" {
			title = dn
		}
		sanitized = torrentstream.AppendTrackersToMagnet(sanitized, extraTrackers)
		return strings.ToLower(ih), []byte(sanitized), true, title, nil
	}
	var (
		ih       string
		rawBytes []byte
		name     string
		err      error
	)
	if m.opts.FetchTorrent != nil {
		ih, rawBytes, name, err = m.opts.FetchTorrent(ctx, torrentURL)
	} else {
		ih, rawBytes, name, err = torrentstream.FetchPublicTorrentBytes(ctx, torrentURL, extraTrackers)
	}
	if err != nil {
		return "", nil, false, "", err
	}
	ih = strings.ToLower(strings.TrimSpace(ih))
	if !isHexInfoHash(ih) || len(rawBytes) == 0 || len(rawBytes) > maxPersistedTorrentBytes {
		return "", nil, false, "", errs.New(errs.CategoryInput, "transfer.add",
			"种子文件内容无效", "换一条资源后重试")
	}
	if title == "" {
		title = strings.TrimSpace(name)
	}
	return ih, rawBytes, false, title, nil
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

// IsClosed reports whether Close has been called on this manager.
func (m *Manager) IsClosed() bool {
	return m.isClosed()
}

// ResetEngineCache invalidates cached integer engine IDs and transient live rates
// when the underlying nagare-rqbit process restarts with a new instance ID.
func (m *Manager) ResetEngineCache() {
	m.mu.Lock()
	clear(m.engineIDByJob)
	clear(m.lastEngineUploaded)
	clear(m.activeSeedingJobs)
	clear(m.dirtyRecheckedSeeds)
	m.recheckingSeedJob = ""
	m.dirtyBootChecked = false
	m.dirtyBootActive = false
	for id, lp := range m.live {
		lp.DownRate = 0
		lp.UpRate = 0
		lp.Peers = 0
		lp.Seeders = 0
		lp.ConnectingPeers = 0
		lp.QueuedPeers = 0
		lp.Error = ""
		m.live[id] = lp
	}
	m.mu.Unlock()
}

func (m *Manager) seedAfterDownload() bool {
	return m.opts.SeedAfterDownload != nil && m.opts.SeedAfterDownload()
}

func (m *Manager) resetUploadBaselineLocked(jobID string) {
	delete(m.lastEngineUploaded, jobID)
}

// applyUploadedSampleLocked applies the new-cycle upload counter rule:
//   - Reading 0 never overwrites persisted cumulative uploaded_bytes.
//   - cur < last is treated as a new engine live-stats cycle (delta = cur).
//   - First sample after Start/Pause/Re-add reset also takes delta = cur.
func (m *Manager) applyUploadedSampleLocked(jobID string, persistedBase, cur int64) (int64, bool) {
	curTotal := max(persistedBase, m.live[jobID].UploadedBytes)
	if cur <= 0 {
		return curTotal, false
	}
	last, hasLast := m.lastEngineUploaded[jobID]
	var delta int64
	if !hasLast || cur < last {
		delta = cur
	} else {
		delta = cur - last
	}
	m.lastEngineUploaded[jobID] = cur
	if delta > 0 {
		curTotal = satAddInt64(curTotal, delta)
		return curTotal, true
	}
	return curTotal, false
}

func (m *Manager) persistUploadedIfChanged(ctx context.Context, jobID string, uploadedBytes int64, force bool) {
	if m.opts.Store == nil || m.opts.Store.readOnly || uploadedBytes <= 0 {
		return
	}
	now := m.now()
	m.mu.Lock()
	prev, seen := m.persistedUploaded[jobID]
	lastAt := m.persistedUploadedAt[jobID]
	m.mu.Unlock()
	if seen && uploadedBytes <= prev {
		return
	}
	if !force && seen {
		if (uploadedBytes-prev) < uploadedPersistMinDeltaB && now.Sub(lastAt) < uploadedPersistMinGap {
			return
		}
	}
	if err := m.opts.Store.UpdateJobUploaded(ctx, jobID, uploadedBytes); err != nil {
		return
	}
	m.mu.Lock()
	if uploadedBytes > m.persistedUploaded[jobID] {
		m.persistedUploaded[jobID] = uploadedBytes
	}
	m.persistedUploadedAt[jobID] = now
	m.mu.Unlock()
}

func (m *Manager) canStartSeedingLocked(jobID string) bool {
	if _, already := m.activeSeedingJobs[jobID]; already {
		return true
	}
	return len(m.activeSeedingJobs) < m.opts.MaxActiveSeeding
}

func (m *Manager) canStartSeeding(jobID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.canStartSeedingLocked(jobID)
}

func (m *Manager) checkDirtyBoot(ctx context.Context) (dirty bool, known bool) {
	m.mu.Lock()
	if m.dirtyBootChecked {
		d := m.dirtyBootActive
		m.mu.Unlock()
		return d, true
	}
	m.mu.Unlock()

	var (
		val bool
		err error
	)
	switch {
	case m.opts.IsDirtyBoot != nil:
		val, err = m.opts.IsDirtyBoot(ctx)
	case m.opts.Engine != nil:
		if dc, ok := m.opts.Engine.(DirtyBootChecker); ok {
			val, err = dc.DirtyBoot(ctx)
		} else {
			val = false
		}
	default:
		val = false
	}
	if err != nil {
		log.Printf("transfer: check dirty boot failed (category=%s)", safeErrCategory(err))
		return false, false
	}
	m.mu.Lock()
	if !m.dirtyBootChecked {
		m.dirtyBootChecked = true
		m.dirtyBootActive = val
	}
	d := m.dirtyBootActive
	m.mu.Unlock()
	return d, true
}

func (m *Manager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Manager) resetRateHistory(jobID string) {
	m.mu.Lock()
	delete(m.rateHistory, jobID)
	m.mu.Unlock()
}

func (m *Manager) smoothDownRate(jobID string, now time.Time, rawRate, bytesDone int64) int64 {
	if rawRate < 0 {
		rawRate = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	hist := append(m.rateHistory[jobID], rateSamplePoint{at: now, rate: rawRate, bytesDone: bytesDone})
	cutoff := now.Add(-rateWindowDuration)
	keep := 0
	for keep < len(hist) && hist[keep].at.Before(cutoff) {
		keep++
	}
	if keep > 0 {
		hist = append([]rateSamplePoint(nil), hist[keep:]...)
	}
	if len(hist) > rateHistoryMaxPoints {
		hist = append([]rateSamplePoint(nil), hist[len(hist)-rateHistoryMaxPoints:]...)
	}
	m.rateHistory[jobID] = hist

	if len(hist) == 0 {
		return 0
	}
	idleCutoff := now.Add(-rateIdleZeroDuration)
	allZero := true
	var oldestIdle time.Time
	var minBytes, maxBytes int64
	firstIdle := true
	zeroCount := 0
	for _, pt := range hist {
		if pt.at.Before(idleCutoff) {
			continue
		}
		if firstIdle {
			oldestIdle = pt.at
			minBytes = pt.bytesDone
			maxBytes = pt.bytesDone
			firstIdle = false
		} else {
			if pt.bytesDone < minBytes {
				minBytes = pt.bytesDone
			}
			if pt.bytesDone > maxBytes {
				maxBytes = pt.bytesDone
			}
		}
		if pt.rate > 0 {
			allZero = false
		} else {
			zeroCount++
		}
	}
	if !firstIdle && allZero && maxBytes <= minBytes && (now.Sub(oldestIdle) >= rateIdleZeroDuration || zeroCount >= 3) {
		return 0
	}
	var sum int64
	for _, pt := range hist {
		sum = satAddInt64(sum, pt.rate)
	}
	mean := sum / int64(len(hist))
	if mean < rateMinDisplayBps {
		return 0
	}
	return mean
}

func (m *Manager) persistProgressIfChanged(ctx context.Context, jobID string, bytesDone, totalBytes int64, force bool) {
	if m.opts.Store == nil || m.opts.Store.readOnly {
		return
	}
	if bytesDone < 0 {
		bytesDone = 0
	}
	if totalBytes < 0 {
		totalBytes = 0
	}
	if bytesDone == 0 && totalBytes == 0 {
		return
	}
	now := m.now()
	m.mu.Lock()
	prev, seen := m.persistedProgress[jobID]
	lastAt := m.persistedProgressAt[jobID]
	m.mu.Unlock()
	if seen && prev[0] == bytesDone && (totalBytes == 0 || prev[1] == totalBytes) {
		return
	}
	if !force && seen && (totalBytes == 0 || prev[1] == totalBytes) {
		delta := bytesDone - prev[0]
		if delta < 0 {
			delta = -delta
		}
		if delta < progressPersistMinDeltaB && now.Sub(lastAt) < progressPersistMinGap {
			return
		}
	}
	nextTotal := totalBytes
	if nextTotal == 0 && seen {
		nextTotal = prev[1]
	}
	if err := m.opts.Store.UpdateJobProgress(ctx, jobID, bytesDone, nextTotal); err != nil {
		return
	}
	m.mu.Lock()
	m.persistedProgress[jobID] = [2]int64{bytesDone, nextTotal}
	m.persistedProgressAt[jobID] = now
	m.mu.Unlock()
}

func (m *Manager) forgetJobTracking(jobID string) {
	m.poller.Forget(jobID)
	m.poller.Forget("scan:" + jobID)
	m.poller.Forget("seed:" + jobID)
	m.poller.Forget("start:" + jobID)
	m.poller.Forget("commit:" + jobID)
	m.diagnostics.Reset(jobID)
	m.mu.Lock()
	delete(m.persistedProgress, jobID)
	delete(m.persistedProgressAt, jobID)
	delete(m.lastEngineUploaded, jobID)
	delete(m.persistedUploaded, jobID)
	delete(m.persistedUploadedAt, jobID)
	delete(m.activeSeedingJobs, jobID)
	delete(m.dirtyRecheckedSeeds, jobID)
	if m.recheckingSeedJob == jobID {
		m.recheckingSeedJob = ""
	}
	delete(m.rateHistory, jobID)
	m.mu.Unlock()
}

func (m *Manager) clearLiveActiveMetricsLocked(jobID string) {
	if lp, ok := m.live[jobID]; ok {
		lp.DownRate = 0
		lp.UpRate = 0
		lp.Peers = 0
		lp.Seeders = 0
		lp.ConnectingPeers = 0
		lp.QueuedPeers = 0
		lp.Error = ""
		m.live[jobID] = lp
	}
}

func safeErrCategory(err error) string {
	if err == nil {
		return "none"
	}
	var e *errs.E
	if errors.As(err, &e) && e.Category != "" {
		return string(e.Category)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrClosed):
		return "closed"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	default:
		return "error"
	}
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
	if m.isClosed() {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.add", "下载器已关闭", "")
	}
	if m.opts.StoreErr != nil {
		return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryStorage, "transfer.add",
			"下载任务数据库不可用，已暂停新增下载", "保留数据目录并重启或检查磁盘空间后重试", m.opts.StoreErr)
	}
	ih, body, isMagnet, title, err := m.resolveRequest(ctx, req)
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
		var (
			v   torrentstream.DownloadView
			err error
		)
		if !isMagnet && len(body) > 0 {
			if adder, ok := m.opts.Legacy.(preloadedLegacyAdder); ok {
				v, err = adder.AddWithMeta(ctx, req, ih, body)
			} else {
				v, err = m.opts.Legacy.Add(ctx, req)
			}
		} else {
			v, err = m.opts.Legacy.Add(ctx, req)
		}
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
			log.Printf("transfer: list_only failed for %s (category=%s)", jobID, safeErrCategory(err))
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
		added, addErr := m.opts.Engine.Add(ctx, body, isMagnet, onlyFiles, false, jobID)
		if addErr != nil {
			log.Printf("transfer: engine add failed for %s (category=%s)", jobID, safeErrCategory(addErr))
			return torrentstream.DownloadView{}, errs.Wrap(errs.CategoryTorrent, "transfer.add",
				"无法启动新版下载任务", "稍后重试", addErr)
		}
		phase = PhaseDownloading
		m.mu.Lock()
		m.engineIDByJob[jobID] = added.EngineID
		m.mu.Unlock()
	}

	sourceKind := "torrent_b64"
	sourceRef := base64.StdEncoding.EncodeToString(body)
	if isMagnet {
		sourceKind = "magnet"
		sourceRef = string(body)
	}
	job, err := m.opts.Store.CreateJob(ctx, Job{
		ID:              jobID,
		InfoHash:        ih,
		Generation:      1,
		Wanted:          wanted,
		Phase:           phase,
		SourceKind:      sourceKind,
		SourceRef:       sourceRef,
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

// ActiveSummary aggregates active jobs across both engines, excluding paused or suspended jobs.
func (m *Manager) ActiveSummary() (active bool, count int, title string) {
	if m == nil || m.isSuspended() {
		return false, 0, ""
	}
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
			// Failed jobs still need staging cleanup, though engine lookup/forget is best-effort.
			// Seeding done jobs must forget and clean private staging before deleting DB row
			// while never touching published library files.
			if j.Phase == PhaseDone && j.Seeding {
				if err := forgetAndConfirm(ctx, m.opts.Engine, j); err != nil {
					return false, err
				}
				if rmErr := m.safeRemoveOwnedStagingDir(j); rmErr != nil {
					log.Printf("transfer: remove seeding staging dir for %s failed: %v", j.ID, rmErr)
				}
			} else if j.Phase != PhaseDone {
				wasFailed := j.Phase == PhaseFailed
				j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRemove, PhaseRemoving, j.ErrorCode, true)
				if err != nil {
					return false, err
				}
				engID, has, err := m.resolveEngineID(ctx, j)
				if err != nil {
					if !wasFailed {
						return false, err
					}
					log.Printf("transfer: resolve engine id while removing failed job %s failed (category=%s)", j.ID, safeErrCategory(err))
				} else if has && m.opts.Engine != nil {
					if err := m.opts.Engine.Forget(ctx, engID, j.InfoHash, j.Generation); err != nil {
						if !wasFailed {
							return false, err
						}
						log.Printf("transfer: forget engine handle for failed job %s failed (category=%s)", j.ID, safeErrCategory(err))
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
			delete(m.activeSeedingJobs, j.ID)
			delete(m.live, j.ID)
			delete(m.owners, h)
			m.mu.Unlock()
			m.forgetJobTracking(j.ID)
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

	prevPhase := j.Phase
	prevWanted := j.Wanted
	prevErrCode := j.ErrorCode

	j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedPause, PhasePaused, j.ErrorCode, true)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, prevWanted, prevPhase, prevErrCode, true)
		cancel()
		return torrentstream.DownloadView{}, err
	}
	if has && m.opts.Engine != nil {
		if err := m.opts.Engine.Pause(ctx, engID, j.InfoHash, j.Generation); err != nil {
			sCtx, sCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			st, exists, sErr := m.opts.Engine.Stats(sCtx, engID)
			sCancel()
			if sErr != nil || !exists || st.EngineState != "paused" {
				rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, prevWanted, prevPhase, prevErrCode, true)
				cancel()
				return torrentstream.DownloadView{}, err
			}
		}
	}
	m.mu.Lock()
	lp := m.live[j.ID]
	if lp.BytesDone <= 0 && j.BytesDone > 0 {
		lp.BytesDone = j.BytesDone
	}
	if lp.TotalBytes <= 0 && j.TotalBytes > 0 {
		lp.TotalBytes = j.TotalBytes
	}
	lp.DownRate = 0
	lp.UpRate = 0
	lp.Peers = 0
	lp.Seeders = 0
	lp.zeroRateStreak = 0
	lp.Error = ""
	m.live[j.ID] = lp
	m.resetUploadBaselineLocked(j.ID)
	delete(m.rateHistory, j.ID)
	m.mu.Unlock()
	m.persistProgressIfChanged(ctx, j.ID, lp.BytesDone, lp.TotalBytes, true)
	return ProjectJobView(j, lp, false), nil
}

// StopSeedingJob stops an active seeding job: flushes uploaded_bytes, forgets from
// engine, clears seeding flag, and cleans private staging (never touching library files).
// Calling it on an already-stopped done job is idempotent (200) and preserves uploadedBytes.
func (m *Manager) StopSeedingJob(ctx context.Context, id string) (torrentstream.DownloadView, error) {
	if m.isClosed() {
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInternal, "transfer.stop_seeding", "下载器已关闭", "")
	}
	if m.opts.Store == nil {
		return torrentstream.DownloadView{}, notFoundErr("transfer.stop_seeding")
	}
	h := strings.ToLower(strings.TrimSpace(id))
	unlock := m.lockHash(h)
	defer unlock()

	j, ok, err := m.opts.Store.GetJobByInfoHash(ctx, h)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if !ok {
		return torrentstream.DownloadView{}, notFoundErr("transfer.stop_seeding")
	}
	if m.isHashInLegacy(h) {
		return torrentstream.DownloadView{}, quarantinedErr("transfer.stop_seeding")
	}
	if m.opts.Store.readOnly {
		return torrentstream.DownloadView{}, readOnlyErr("transfer.stop_seeding", "只读兼容模式下无法停止做种")
	}
	if j.Phase != PhaseDone {
		return torrentstream.DownloadView{}, conflictErr("transfer.stop_seeding", "当前任务尚未完成下载", "")
	}
	if !j.Seeding {
		return ProjectJobView(j, m.liveSnapshot(j.ID), false), nil
	}
	updated, err := m.stopSeedingLocked(ctx, j)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	return ProjectJobView(updated, m.liveSnapshot(updated.ID), false), nil
}

// StopAllSeeding stops every currently seeding done job. Failures on individual
// jobs are collected and returned without aborting the remaining jobs.
func (m *Manager) StopAllSeeding(ctx context.Context) error {
	if m.isClosed() || m.opts.Store == nil || m.opts.Store.readOnly {
		return nil
	}
	jobs, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return err
	}
	var errsList []error
	for _, snap := range jobs {
		if snap.Phase != PhaseDone || !snap.Seeding {
			continue
		}
		unlock := m.lockHash(snap.InfoHash)
		cur, ok, gErr := m.opts.Store.GetJob(ctx, snap.ID)
		if gErr != nil {
			errsList = append(errsList, gErr)
			unlock()
			continue
		}
		if ok && cur.Phase == PhaseDone && cur.Seeding {
			if _, sErr := m.stopSeedingLocked(ctx, cur); sErr != nil {
				errsList = append(errsList, sErr)
			}
		}
		unlock()
	}
	return errors.Join(errsList...)
}

// stopSeedingLocked assumes lockHash(j.InfoHash) is held by the caller.
// It keeps seeding=1 and staging intact if Forget fails transiently.
func (m *Manager) stopSeedingLocked(ctx context.Context, j Job) (Job, error) {
	// Flush best-effort latest uploaded_bytes before forgetting.
	if m.opts.Engine != nil {
		if engID, has, rErr := m.resolveEngineID(ctx, j); rErr == nil && has {
			sCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			st, exists, sErr := m.opts.Engine.Stats(sCtx, engID)
			cancel()
			if sErr == nil && exists {
				m.mu.Lock()
				total, _ := m.applyUploadedSampleLocked(j.ID, j.UploadedBytes, st.UploadedBytes)
				lp := m.live[j.ID]
				if total > lp.UploadedBytes {
					lp.UploadedBytes = total
				}
				m.live[j.ID] = lp
				m.mu.Unlock()
				if total > 0 {
					m.persistUploadedIfChanged(ctx, j.ID, total, true)
					if total > j.UploadedBytes {
						j.UploadedBytes = total
					}
				}
			}
		}
	}
	m.mu.Lock()
	cachedUploaded := max(j.UploadedBytes, m.live[j.ID].UploadedBytes)
	m.mu.Unlock()
	if cachedUploaded > 0 {
		m.persistUploadedIfChanged(ctx, j.ID, cachedUploaded, true)
		j.UploadedBytes = cachedUploaded
	}

	if err := forgetAndConfirm(ctx, m.opts.Engine, j); err != nil {
		return j, err
	}
	if err := m.opts.Store.ClearSeeding(ctx, j.ID); err != nil {
		return j, err
	}
	cleanupStagingArtifacts(m.stagingBaseDir(), j)

	m.mu.Lock()
	delete(m.engineIDByJob, j.ID)
	delete(m.activeSeedingJobs, j.ID)
	delete(m.lastEngineUploaded, j.ID)
	if m.recheckingSeedJob == j.ID {
		m.recheckingSeedJob = ""
	}
	if m.dirtyBootActive {
		m.dirtyRecheckedSeeds[j.ID] = struct{}{}
	}
	lp := m.live[j.ID]
	lp.UpRate = 0
	lp.DownRate = 0
	lp.Peers = 0
	lp.Seeders = 0
	lp.ConnectingPeers = 0
	lp.QueuedPeers = 0
	lp.Error = ""
	if j.UploadedBytes > lp.UploadedBytes {
		lp.UploadedBytes = j.UploadedBytes
	}
	m.live[j.ID] = lp
	m.mu.Unlock()
	m.poller.Forget("seed:" + j.ID)

	j.Seeding = false
	return j, nil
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
		SeedAfterDownload:       m.opts.SeedAfterDownload,
		IsSuspended:             m.isSuspended,
		CanStartSeeding:         func(j Job) bool { return m.canStartSeeding(j.ID) },
		OnSeedingStart: func(jobID string, engID int) {
			m.mu.Lock()
			m.engineIDByJob[jobID] = engID
			m.activeSeedingJobs[jobID] = struct{}{}
			m.resetUploadBaselineLocked(jobID)
			m.mu.Unlock()
		},
		OnSeedingFailed: func(jobID string) {
			m.mu.Lock()
			delete(m.activeSeedingJobs, jobID)
			if m.recheckingSeedJob == jobID {
				m.recheckingSeedJob = ""
			}
			m.mu.Unlock()
		},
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
	if !has && !m.hasValidSourceRef(j) {
		_, _ = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedPause, PhaseFailed, errCodeSourceCorrupt, true)
		return torrentstream.DownloadView{}, errs.New(errs.CategoryInput, "transfer.resume",
			"任务源数据已损坏，无法恢复", "请删除该任务后重新添加")
	}
	reservedSlot := false
	if m.opts.Engine != nil {
		allV2, _ := m.opts.Store.ListJobs(ctx)
		var legacy []torrentstream.DownloadView
		if m.opts.Legacy != nil {
			legacy = m.opts.Legacy.List()
		}
		m.mu.Lock()
		canStart := !m.closed && !m.suspended && m.activeSlotCountLocked(allV2, legacy)+m.inFlightAddCnt < m.opts.MaxConcurrent
		if canStart {
			m.inFlightAddCnt++
			reservedSlot = true
			nextPhase = PhaseDownloading
		}
		m.mu.Unlock()
	}
	if reservedSlot {
		defer func() {
			m.mu.Lock()
			m.inFlightAddCnt--
			m.mu.Unlock()
		}()
	}
	j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, nextPhase, "", true)
	if err != nil {
		return torrentstream.DownloadView{}, err
	}
	if nextPhase == PhaseDownloading && m.opts.Engine != nil {
		var startErr error
		if has {
			startErr = m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation)
			if startErr != nil {
				sCtx, sCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				st, exists, sErr := m.opts.Engine.Stats(sCtx, engID)
				sCancel()
				if sErr == nil && exists && st.EngineState == "live" {
					startErr = nil
				}
			}
		} else {
			engID, startErr = m.registerJobInEngine(ctx, j)
		}
		if startErr != nil {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			if errors.Is(startErr, errCorruptJobSource) {
				_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, WantedPause, PhaseFailed, errCodeSourceCorrupt, true)
			} else {
				_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, WantedRun, PhaseQueued, "", true)
			}
			cancel()
			return torrentstream.DownloadView{}, startErr
		}
		if m.isSuspended() {
			pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_ = m.opts.Engine.Pause(pCtx, engID, j.InfoHash, j.Generation)
			cancel()
		}
	}
	m.mu.Lock()
	lp := m.live[j.ID]
	lp.DownRate = 0
	lp.zeroRateStreak = 0
	lp.Error = ""
	m.live[j.ID] = lp
	m.resetUploadBaselineLocked(j.ID)
	delete(m.rateHistory, j.ID)
	m.mu.Unlock()
	return ProjectJobView(j, lp, false), nil
}

func decodeJobSource(j Job) (body []byte, isMagnet bool, err error) {
	switch j.SourceKind {
	case "magnet":
		src := strings.TrimSpace(j.SourceRef)
		if src == "" || len(src) > maxPersistedMagnetBytes {
			return nil, false, fmt.Errorf("%w: invalid magnet source reference", errCorruptJobSource)
		}
		return []byte(src), true, nil
	case "torrent_b64":
		ref := strings.TrimSpace(j.SourceRef)
		if ref == "" {
			return nil, false, fmt.Errorf("%w: missing base64 torrent source reference", errCorruptJobSource)
		}
		if base64.StdEncoding.DecodedLen(len(ref)) > maxPersistedTorrentBytes+2 {
			return nil, false, fmt.Errorf("%w: base64 torrent source exceeds limit", errCorruptJobSource)
		}
		decoded, err := base64.StdEncoding.DecodeString(ref)
		if err != nil || len(decoded) == 0 || len(decoded) > maxPersistedTorrentBytes {
			return nil, false, fmt.Errorf("%w: invalid base64 torrent source reference", errCorruptJobSource)
		}
		return decoded, false, nil
	case "torrent":
		if len(j.SourceRef) == 0 || len(j.SourceRef) > maxPersistedTorrentBytes {
			return nil, false, fmt.Errorf("%w: invalid torrent source reference", errCorruptJobSource)
		}
		return []byte(j.SourceRef), false, nil
	default:
		return nil, false, fmt.Errorf("%w: unsupported source kind %q", errCorruptJobSource, j.SourceKind)
	}
}

func (m *Manager) hasValidSourceRef(j Job) bool {
	_, _, err := decodeJobSource(j)
	return err == nil
}

func (m *Manager) registerJobInEngine(ctx context.Context, j Job) (int, error) {
	if !isValidJobID(j.ID) {
		return 0, errors.New("invalid job id")
	}
	body, isMagnet, err := decodeJobSource(j)
	if err != nil {
		return 0, err
	}
	if !isMagnet {
		mi, priv, pErr := torrentstream.ParseTorrentBytes(body)
		if pErr != nil || priv || !strings.EqualFold(mi.HashInfoBytes().HexString(), j.InfoHash) {
			return 0, fmt.Errorf("%w: invalid, private, or mismatched torrent metadata", errCorruptJobSource)
		}
	}
	files, err := m.opts.Store.ListFiles(ctx, j.ID)
	if err != nil {
		return 0, err
	}
	onlyFiles := make([]int, 0, len(files))
	for _, f := range files {
		if f.Selected {
			onlyFiles = append(onlyFiles, f.FileIdx)
		}
	}
	added, err := m.opts.Engine.Add(ctx, body, isMagnet, onlyFiles, false, j.ID)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.engineIDByJob[j.ID] = added.EngineID
	m.resetUploadBaselineLocked(j.ID)
	m.mu.Unlock()
	return added.EngineID, nil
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

// Suspend pauses running engine tasks (including seeding jobs) WITHOUT changing
// persisted wanted='run' or seeding=1 intent. Uploaded bytes are flushed for seeding jobs.
func (m *Manager) Suspend() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suspended = true
	clear(m.rateHistory)
	m.mu.Unlock()
	if s, ok := m.opts.Legacy.(interface{ Suspend() }); ok {
		s.Suspend()
	}
	if m.opts.Store == nil || m.opts.Engine == nil || m.opts.Store.readOnly {
		return
	}
	ctx := context.Background()
	jobs, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return
	}
	for _, j := range jobs {
		if j.Phase == PhaseDone && j.Seeding {
			unlock := m.lockHash(j.InfoHash)
			engID, has, rErr := m.resolveEngineID(ctx, j)
			var total int64
			pauseOK := !has
			if rErr == nil && has {
				sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				st, exists, sErr := m.opts.Engine.Stats(sCtx, engID)
				cancel()
				if sErr == nil && exists {
					m.mu.Lock()
					total, _ = m.applyUploadedSampleLocked(j.ID, j.UploadedBytes, st.UploadedBytes)
					m.mu.Unlock()
				}
				if pErr := m.opts.Engine.Pause(ctx, engID, j.InfoHash, j.Generation); pErr == nil {
					pauseOK = true
				} else {
					log.Printf("transfer: suspend pause seeding failed for %s (category=%s)", j.ID, safeErrCategory(pErr))
				}
			}
			m.mu.Lock()
			total = max(total, max(j.UploadedBytes, m.live[j.ID].UploadedBytes))
			lp := m.live[j.ID]
			if total > lp.UploadedBytes {
				lp.UploadedBytes = total
			}
			if pauseOK {
				lp.UpRate = 0
				lp.Peers = 0
				lp.Seeders = 0
				m.resetUploadBaselineLocked(j.ID)
				delete(m.activeSeedingJobs, j.ID)
				if m.recheckingSeedJob == j.ID {
					m.recheckingSeedJob = ""
				}
			}
			m.live[j.ID] = lp
			m.mu.Unlock()
			if total > 0 {
				m.persistUploadedIfChanged(ctx, j.ID, total, true)
			}
			unlock()
			continue
		}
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

// Resume restarts only jobs with persisted wanted='run' (never resurrecting user-paused jobs)
// and resumes eligible seeding jobs subject to dirty-boot policy, staging verification, and caps.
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
	m.startPollLoop()
	pollCtx := m.getPollCtx()
	if pollCtx == nil {
		return
	}
	allJobs, err := m.opts.Store.ListJobs(pollCtx)
	if err != nil {
		return
	}
	queuedJobs, err := m.opts.Store.ListQueuedFIFO(pollCtx)
	if err != nil {
		return
	}

	// Build candidate order: active downloading/checking jobs first, then queued FIFO.
	candidates := make([]Job, 0, len(allJobs))
	seedingJobs := make([]Job, 0)
	for _, j := range allJobs {
		if j.Phase == PhaseDone && j.Seeding {
			seedingJobs = append(seedingJobs, j)
			continue
		}
		if j.Wanted == WantedRun && (j.Phase == PhaseDownloading || j.Phase == PhaseChecking) {
			candidates = append(candidates, j)
		}
	}
	candidates = append(candidates, queuedJobs...)

	for _, cand := range candidates {
		m.mu.Lock()
		_, cached := m.engineIDByJob[cand.ID]
		m.mu.Unlock()
		if cached {
			_ = m.tryStartCandidate(pollCtx, cand)
		} else {
			m.dispatchStartCandidate(pollCtx, cand)
		}
	}

	if len(seedingJobs) > 0 {
		dirty, known := m.checkDirtyBoot(pollCtx)
		if !known {
			// Unknown dirty-boot state: defer seeding resume until pollOnce / RunStartupReconcile checks health.
			return
		}
		hasCheckingDownload := false
		for _, j := range allJobs {
			if m.isDownloadPendingRecheck(j, dirty) {
				hasCheckingDownload = true
				break
			}
		}
		cachedSeeds := make([]Job, 0, len(seedingJobs))
		uncachedSeeds := make([]Job, 0, len(seedingJobs))
		for _, sj := range seedingJobs {
			if dirty && m.opts.DirtyBootDropSeeding {
				unlock := m.lockHash(sj.InfoHash)
				cur, ok, gErr := m.opts.Store.GetJob(pollCtx, sj.ID)
				if gErr == nil && ok && cur.Phase == PhaseDone && cur.Seeding {
					_, _ = m.stopSeedingLocked(pollCtx, cur)
				}
				unlock()
				continue
			}
			m.mu.Lock()
			_, cached := m.engineIDByJob[sj.ID]
			m.mu.Unlock()
			if cached {
				cachedSeeds = append(cachedSeeds, sj)
			} else {
				uncachedSeeds = append(uncachedSeeds, sj)
			}
		}
		for _, sj := range cachedSeeds {
			_ = m.resumeSeedingJob(pollCtx, sj, dirty, hasCheckingDownload)
		}
		if !dirty {
			for _, sj := range uncachedSeeds {
				_ = m.resumeSeedingJob(pollCtx, sj, false, hasCheckingDownload)
			}
		}
	}
}

func (m *Manager) resumeSeedingJob(ctx context.Context, cand Job, dirty bool, hasCheckingDownload bool) error {
	unlock := m.lockHash(cand.InfoHash)
	defer unlock()
	if m.isClosed() || m.isSuspended() {
		return nil
	}
	j, ok, err := m.opts.Store.GetJob(ctx, cand.ID)
	if err != nil || !ok || j.Phase != PhaseDone || !j.Seeding || m.isHashInLegacy(j.InfoHash) {
		return err
	}
	if !m.seedAfterDownload() {
		_, sErr := m.stopSeedingLocked(ctx, j)
		return sErr
	}
	if dirty && m.opts.DirtyBootDropSeeding {
		_, sErr := m.stopSeedingLocked(ctx, j)
		return sErr
	}

	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return err
	}
	if has {
		if !m.canStartSeeding(j.ID) {
			return nil
		}
		if dirty {
			m.mu.Lock()
			busy := hasCheckingDownload || (m.recheckingSeedJob != "" && m.recheckingSeedJob != j.ID)
			m.mu.Unlock()
			if busy {
				return nil
			}
		}
		m.mu.Lock()
		m.resetUploadBaselineLocked(j.ID)
		m.mu.Unlock()
		if sErr := m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation); sErr != nil {
			m.mu.Lock()
			delete(m.engineIDByJob, j.ID)
			delete(m.activeSeedingJobs, j.ID)
			if m.recheckingSeedJob == j.ID {
				m.recheckingSeedJob = ""
			}
			m.mu.Unlock()
			return sErr
		}
		m.mu.Lock()
		m.activeSeedingJobs[j.ID] = struct{}{}
		if dirty {
			m.recheckingSeedJob = j.ID
		}
		m.mu.Unlock()
		return nil
	}

	// Not currently in engine (e.g. restart with skip_persistence_auto_restore):
	// verify staging integrity BEFORE re-adding so we never trigger a re-download.
	if dirty {
		m.mu.Lock()
		busy := hasCheckingDownload || (m.recheckingSeedJob != "" && m.recheckingSeedJob != j.ID)
		m.mu.Unlock()
		if busy {
			return nil
		}
	}
	if !m.canStartSeeding(j.ID) {
		return nil
	}
	files, fErr := m.opts.Store.ListFiles(ctx, j.ID)
	if fErr != nil {
		return fErr
	}
	if !verifySeedingStagingIntact(m.stagingBaseDir(), j, selectedJobFiles(files)) {
		_, sErr := m.stopSeedingLocked(ctx, j)
		return sErr
	}
	engID, addErr := m.registerJobInEngine(ctx, j)
	if addErr != nil {
		if errors.Is(addErr, errCorruptJobSource) {
			_, sErr := m.stopSeedingLocked(ctx, j)
			return sErr
		}
		log.Printf("transfer: re-add seeding job %s failed (category=%s)", j.ID, safeErrCategory(addErr))
		return addErr
	}
	m.mu.Lock()
	m.activeSeedingJobs[j.ID] = struct{}{}
	if dirty {
		m.recheckingSeedJob = j.ID
	}
	m.mu.Unlock()
	if m.isSuspended() {
		pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = m.opts.Engine.Pause(pCtx, engID, j.InfoHash, j.Generation)
		cancel()
		m.mu.Lock()
		delete(m.activeSeedingJobs, j.ID)
		m.mu.Unlock()
	}
	return nil
}

func (m *Manager) getPollCtx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pollCtx
}

func (m *Manager) tryStartCandidate(ctx context.Context, cand Job) error {
	unlock := m.lockHash(cand.InfoHash)
	defer unlock()
	if m.isClosed() {
		return nil
	}
	j, ok, err := m.opts.Store.GetJob(ctx, cand.ID)
	if err != nil || !ok || j.Wanted != WantedRun || m.isHashInLegacy(j.InfoHash) {
		return err
	}
	if j.Phase != PhaseDownloading && j.Phase != PhaseChecking && j.Phase != PhaseQueued {
		return nil
	}
	reservedSlot := false
	if j.Phase == PhaseQueued {
		allV2, err := m.opts.Store.ListJobs(ctx)
		if err != nil {
			return err
		}
		var legacy []torrentstream.DownloadView
		if m.opts.Legacy != nil {
			legacy = m.opts.Legacy.List()
		}
		m.mu.Lock()
		canStart := !m.closed && !m.suspended && m.activeSlotCountLocked(allV2, legacy)+m.inFlightAddCnt < m.opts.MaxConcurrent
		if canStart {
			m.inFlightAddCnt++
			reservedSlot = true
		}
		m.mu.Unlock()
		if !canStart {
			return nil
		}
	}
	if reservedSlot {
		defer func() {
			m.mu.Lock()
			m.inFlightAddCnt--
			m.mu.Unlock()
		}()
	} else {
		m.mu.Lock()
		skip := m.closed || m.suspended
		m.mu.Unlock()
		if skip {
			return nil
		}
	}

	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return err
	}
	if !has && !m.hasValidSourceRef(j) {
		log.Printf("transfer: corrupt source for queued job %s; marking failed", j.ID)
		_, _ = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedPause, PhaseFailed, errCodeSourceCorrupt, true)
		return nil
	}

	prevPhase := j.Phase
	if prevPhase == PhaseQueued || prevPhase == PhaseChecking {
		// Transition queued/checking -> downloading BEFORE calling Engine.Start / Engine.Add.
		j, err = m.opts.Store.TransitionJob(ctx, j.ID, j.Generation, WantedRun, PhaseDownloading, "", true)
		if err != nil {
			return err
		}
	}

	var startErr error
	if has {
		startErr = m.opts.Engine.Start(ctx, engID, j.InfoHash, j.Generation)
	} else {
		engID, startErr = m.registerJobInEngine(ctx, j)
	}
	if startErr != nil {
		if errors.Is(startErr, errCorruptJobSource) {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, WantedPause, PhaseFailed, errCodeSourceCorrupt, true)
			cancel()
		} else if prevPhase == PhaseQueued || prevPhase == PhaseChecking {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_, _ = m.opts.Store.TransitionJob(rbCtx, j.ID, j.Generation, WantedRun, PhaseQueued, "", true)
			cancel()
		}
		log.Printf("transfer: start/register failed for %s (category=%s)", j.ID, safeErrCategory(startErr))
		return startErr
	}
	if m.isSuspended() {
		pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = m.opts.Engine.Pause(pCtx, engID, j.InfoHash, j.Generation)
		cancel()
	}
	return nil
}

func (m *Manager) startPollLoop() {
	m.mu.Lock()
	if m.closed || m.pollStarted || m.opts.Store == nil || m.opts.Engine == nil || m.opts.Store.readOnly {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.pollCtx = ctx
	m.pollCancel = cancel
	m.pollStarted = true
	interval := m.opts.PollInterval
	m.pollWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.pollWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.pollOnce(ctx)
			}
		}
	}()
}

// RunStartupReconcile runs dual-mode boot reconciliation on the manager's background
// lifecycle context so desktop startup never blocks on sidecar bring-up or large copies.
func (m *Manager) RunStartupReconcile(listEngineHashes func(ctx context.Context) ([]string, error)) {
	m.mu.Lock()
	if m.closed || m.opts.Store == nil || m.opts.Store.readOnly {
		m.mu.Unlock()
		return
	}
	if !m.pollStarted {
		m.mu.Unlock()
		m.startPollLoop()
		m.mu.Lock()
	}
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.pollWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.pollWG.Done()
		parentCtx := m.getPollCtx()
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
		defer cancel()
		if m.isClosed() {
			return
		}
		jobs, err := m.opts.Store.ListJobs(ctx)
		if err != nil {
			return
		}
		needsEngineHashes := false
		needsLocalReconcile := false
		hasSeeding := false
		for _, j := range jobs {
			if j.Phase == PhaseDone && j.Seeding {
				hasSeeding = true
				needsEngineHashes = true
				needsLocalReconcile = true
				continue
			}
			if j.Phase == PhaseDone && j.ScanPending {
				needsLocalReconcile = true
				continue
			}
			if j.Phase == PhaseCommitting || j.Phase == PhaseVerified {
				needsEngineHashes = true
				needsLocalReconcile = true
				continue
			}
			if j.Wanted == WantedRun && (j.Phase == PhaseDownloading || j.Phase == PhaseChecking) {
				needsEngineHashes = true
				needsLocalReconcile = true
			}
		}
		if !needsLocalReconcile {
			return
		}
		if hasSeeding {
			dirty, known := m.checkDirtyBoot(ctx)
			if known && dirty && m.opts.DirtyBootDropSeeding {
				// Android dirty boot: directly Forget + ClearSeeding + clean staging without recheck
				// so seeding jobs never drain battery or block all_persisted_hashes_rechecked.
				for _, snap := range jobs {
					if snap.Phase != PhaseDone || !snap.Seeding {
						continue
					}
					unlock := m.lockHash(snap.InfoHash)
					cur, ok, gErr := m.opts.Store.GetJob(ctx, snap.ID)
					if gErr == nil && ok && cur.Phase == PhaseDone && cur.Seeding {
						if _, sErr := m.stopSeedingLocked(ctx, cur); sErr != nil {
							log.Printf("transfer: dirty-boot drop seeding failed for %s (category=%s)", cur.ID, safeErrCategory(sErr))
						}
					}
					unlock()
				}
			}
		}
		var hashes []string
		if needsEngineHashes && listEngineHashes != nil {
			if h, hErr := listEngineHashes(ctx); hErr != nil {
				log.Printf("transfer: startup engine list failed (category=%s)", safeErrCategory(hErr))
			} else {
				hashes = h
			}
		}
		if m.isClosed() {
			return
		}
		if _, rErr := m.Reconcile(ctx, hashes); rErr != nil {
			log.Printf("transfer: startup reconcile failed (category=%s)", safeErrCategory(rErr))
		}
	}()
}

func (m *Manager) pollOnce(ctx context.Context) {
	m.mu.Lock()
	skip := m.closed || m.suspended
	m.mu.Unlock()
	if skip || m.opts.Store == nil || m.opts.Engine == nil || m.opts.Store.readOnly {
		return
	}
	jobs, err := m.opts.Store.ListJobs(ctx)
	if err != nil {
		return
	}

	var legacy []torrentstream.DownloadView
	if m.opts.Legacy != nil {
		legacy = m.opts.Legacy.List()
	}

	hasSeeding := false
	for _, j := range jobs {
		if j.Phase == PhaseDone && j.Seeding {
			hasSeeding = true
			break
		}
	}
	dirty := false
	dirtyKnown := true
	if hasSeeding {
		dirty, dirtyKnown = m.checkDirtyBoot(ctx)
	}

	// Pass 1: poll active downloads/checks first so dirty-boot status reflects fresh engine state.
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		if j.Wanted != WantedRun || (j.Phase != PhaseDownloading && j.Phase != PhaseChecking) {
			continue
		}
		if !m.poller.TryAcquire(j.ID) {
			continue
		}
		pErr := m.pollJob(ctx, j)
		m.poller.Release(j.ID, pErr)
	}

	hasCheckingDownload := false
	for _, j := range jobs {
		if m.isDownloadPendingRecheck(j, dirty) {
			hasCheckingDownload = true
			break
		}
	}

	// Pass 2: handle done jobs (scan retries and seeding).
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		if j.Phase != PhaseDone {
			continue
		}
		if j.ScanPending {
			m.dispatchCommit(ctx, j.ID, "scan:"+j.ID)
		}
		if j.Seeding && dirtyKnown && m.poller.TryAcquire("seed:"+j.ID) {
			pErr := m.pollSeedingJob(ctx, j, dirty, hasCheckingDownload)
			m.poller.Release("seed:"+j.ID, pErr)
		}
	}

	if dirtyKnown && dirty && !m.opts.DirtyBootDropSeeding && hasSeeding {
		m.mu.Lock()
		allRechecked := true
		for _, j := range jobs {
			if j.Phase == PhaseDone && j.Seeding {
				if _, ok := m.dirtyRecheckedSeeds[j.ID]; !ok {
					allRechecked = false
					break
				}
			}
		}
		capFullWithRechecked := len(m.activeSeedingJobs) >= m.opts.MaxActiveSeeding && m.recheckingSeedJob == ""
		if capFullWithRechecked {
			for id := range m.activeSeedingJobs {
				if _, ok := m.dirtyRecheckedSeeds[id]; !ok {
					capFullWithRechecked = false
					break
				}
			}
		}
		if allRechecked || capFullWithRechecked {
			m.dirtyBootActive = false
			m.recheckingSeedJob = ""
		}
		m.mu.Unlock()
	}

	m.mu.Lock()
	avail := m.opts.MaxConcurrent - (m.activeSlotCountLocked(jobs, legacy) + m.inFlightAddCnt)
	canDispatch := !m.closed && !m.suspended && avail > 0
	m.mu.Unlock()
	if !canDispatch || !hasQueuedRunnable(jobs) {
		return
	}
	queued, qErr := m.opts.Store.ListQueuedFIFO(ctx)
	if qErr != nil {
		return
	}
	dispatched := 0
	for _, q := range queued {
		if ctx.Err() != nil || dispatched >= avail {
			return
		}
		if m.dispatchStartCandidate(ctx, q) {
			dispatched++
		}
	}
}

func (m *Manager) dispatchCommit(ctx context.Context, jobID string, key string) {
	if !m.poller.TryAcquire(key) {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.poller.Release(key, nil)
		return
	}
	m.pollWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.pollWG.Done()
		var cErr error
		defer func() {
			if cErr == nil {
				m.poller.Forget(key)
				m.poller.Forget(jobID)
				m.diagnostics.Reset(jobID)
			} else {
				m.poller.Release(key, cErr)
			}
		}()
		committed, err := m.CommitJob(ctx, jobID)
		cErr = err
		if err != nil {
			log.Printf("transfer: commit task failed for %s (category=%s)", jobID, safeErrCategory(err))
			return
		}
		if committed.Phase == PhaseDone {
			m.mu.Lock()
			if committed.Seeding {
				lp := m.live[jobID]
				lp.DownRate = 0
				lp.Error = ""
				m.live[jobID] = lp
			} else {
				m.clearLiveActiveMetricsLocked(jobID)
			}
			m.mu.Unlock()
		}
	}()
}

func (m *Manager) dispatchStartCandidate(ctx context.Context, q Job) bool {
	key := "start:" + q.ID
	if !m.poller.TryAcquire(key) {
		return false
	}
	m.mu.Lock()
	if m.closed || m.suspended {
		m.mu.Unlock()
		m.poller.Release(key, nil)
		return false
	}
	m.pollWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.pollWG.Done()
		err := m.tryStartCandidate(ctx, q)
		m.poller.Release(key, err)
	}()
	return true
}

func hasQueuedRunnable(jobs []Job) bool {
	for _, j := range jobs {
		if j.Wanted == WantedRun && j.Phase == PhaseQueued {
			return true
		}
	}
	return false
}

func (m *Manager) pollJob(ctx context.Context, j Job) error {
	if m.poller.IsInFlight("start:" + j.ID) {
		return nil
	}
	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return err
	}
	if !has {
		m.requeueIfMissing(ctx, j)
		return nil
	}
	lp, exists, err := m.opts.Engine.Stats(ctx, engID)
	if err != nil {
		return err
	}
	if !exists {
		m.mu.Lock()
		delete(m.engineIDByJob, j.ID)
		m.mu.Unlock()
		m.requeueIfMissing(ctx, j)
		return nil
	}

	unlock := m.lockHash(j.InfoHash)
	cur, ok, err := m.opts.Store.GetJob(ctx, j.ID)
	if err != nil || !ok || cur.Generation != j.Generation || cur.Wanted != WantedRun {
		unlock()
		return err
	}
	if cur.Phase != PhaseDownloading && cur.Phase != PhaseChecking {
		unlock()
		return nil
	}
	prev := m.liveSnapshot(cur.ID)

	if lp.EngineState == "error" {
		rawErr := lp.Error
		code := ClassifyEngineError(rawErr)
		if code == "" {
			code = ErrCodeEngineError
		}
		if lp.BytesDone == 0 && prev.BytesDone > 0 {
			lp.BytesDone = prev.BytesDone
		}
		if lp.BytesDone == 0 && cur.BytesDone > 0 {
			lp.BytesDone = cur.BytesDone
		}
		if lp.TotalBytes == 0 && cur.TotalBytes > 0 {
			lp.TotalBytes = cur.TotalBytes
		}
		lp.DownRate = 0
		lp.Peers = 0
		lp.Seeders = 0
		lp.ConnectingPeers = 0
		lp.QueuedPeers = 0
		lp.zeroRateStreak = 0
		lp.Error = ""
		if _, tErr := m.opts.Store.TransitionJob(ctx, cur.ID, cur.Generation, WantedPause, PhaseFailed, code, true); tErr != nil {
			log.Printf("transfer: persist engine error failed for %s (code=%s, category=%s)", cur.ID, code, safeErrCategory(tErr))
		} else {
			log.Printf("transfer: engine error for %s (code=%s)", cur.ID, code)
		}
		m.mu.Lock()
		m.live[cur.ID] = lp
		delete(m.rateHistory, cur.ID)
		m.mu.Unlock()
		m.persistProgressIfChanged(ctx, cur.ID, lp.BytesDone, lp.TotalBytes, true)
		unlock()
		return nil
	}

	if lp.EngineState == "initializing" {
		rawErr := lp.Error
		if lp.BytesDone == 0 && prev.BytesDone > 0 {
			lp.BytesDone = prev.BytesDone
		}
		if lp.BytesDone == 0 && cur.BytesDone > 0 {
			lp.BytesDone = cur.BytesDone
		}
		if lp.TotalBytes == 0 && cur.TotalBytes > 0 {
			lp.TotalBytes = cur.TotalBytes
		}
		lp.DownRate = 0
		lp.zeroRateStreak = 0
		lp.Error = ""
		m.diagnostics.Observe(StallSample{
			JobID:           cur.ID,
			Phase:           PhaseChecking,
			BytesDone:       lp.BytesDone,
			LivePeers:       lp.Peers,
			ConnectingPeers: lp.ConnectingPeers,
			QueuedPeers:     lp.QueuedPeers,
			Suspended:       m.isSuspended(),
			TrackerFailed:   ClassifyEngineError(rawErr) == ErrCodeTrackerUnreachable,
			DiskFull:        ClassifyEngineError(rawErr) == ErrCodeDiskFull,
		})
		m.mu.Lock()
		m.live[cur.ID] = lp
		delete(m.rateHistory, cur.ID)
		m.mu.Unlock()
		m.persistProgressIfChanged(ctx, cur.ID, lp.BytesDone, lp.TotalBytes, true)
		unlock()
		return nil
	}

	if lp.EngineState == "paused" && cur.Wanted == WantedRun && (cur.Phase == PhaseDownloading || cur.Phase == PhaseChecking) {
		if lp.BytesDone == 0 && prev.BytesDone > 0 {
			lp.BytesDone = prev.BytesDone
		}
		if lp.BytesDone == 0 && cur.BytesDone > 0 {
			lp.BytesDone = cur.BytesDone
		}
		if lp.TotalBytes == 0 && cur.TotalBytes > 0 {
			lp.TotalBytes = cur.TotalBytes
		}
		lp.DownRate = 0
		lp.zeroRateStreak = 0
		lp.Error = ""
		m.mu.Lock()
		m.live[cur.ID] = lp
		delete(m.rateHistory, cur.ID)
		m.mu.Unlock()
		m.persistProgressIfChanged(ctx, cur.ID, lp.BytesDone, lp.TotalBytes, true)
		// Keep lockHash held across Engine.Start so a concurrent PauseJob cannot
		// race ahead and have a stale generation re-start a user-paused job.
		if !m.isSuspended() {
			if sErr := m.opts.Engine.Start(ctx, engID, cur.InfoHash, cur.Generation); sErr != nil {
				log.Printf("transfer: self-heal start failed for %s (category=%s)", cur.ID, safeErrCategory(sErr))
			} else if m.isSuspended() {
				pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				_ = m.opts.Engine.Pause(pCtx, engID, cur.InfoHash, cur.Generation)
				cancel()
			}
		}
		unlock()
		return nil
	}

	if lp.BytesDone == 0 && prev.BytesDone > 0 && !lp.Finished {
		lp.BytesDone = prev.BytesDone
	}
	if lp.BytesDone == 0 && cur.BytesDone > 0 && !lp.Finished {
		lp.BytesDone = cur.BytesDone
	}
	if lp.TotalBytes == 0 && cur.TotalBytes > 0 {
		lp.TotalBytes = cur.TotalBytes
	}
	if lp.EngineState == "live" || lp.EngineState == "" {
		lp.DownRate = m.smoothDownRate(cur.ID, m.now(), lp.DownRate, lp.BytesDone)
		lp.zeroRateStreak = 0
	}

	rawErr := lp.Error
	lp.Error = ""
	if rawErr != "" && ClassifyEngineError(rawErr) == ErrCodeDiskFull {
		_, _ = m.opts.Store.SetJobError(ctx, cur.ID, cur.Generation, ErrCodeDiskFull)
	}
	diag := m.diagnostics.Observe(StallSample{
		JobID:           cur.ID,
		Phase:           cur.Phase,
		BytesDone:       lp.BytesDone,
		LivePeers:       lp.Peers,
		ConnectingPeers: lp.ConnectingPeers,
		QueuedPeers:     lp.QueuedPeers,
		Suspended:       m.isSuspended(),
		TrackerFailed:   ClassifyEngineError(rawErr) == ErrCodeTrackerUnreachable,
		DiskFull:        ClassifyEngineError(rawErr) == ErrCodeDiskFull,
	})
	if diag.ErrorCode != "" {
		lp.Error = diag.Hint
	}
	m.mu.Lock()
	m.live[cur.ID] = lp
	m.mu.Unlock()
	shouldCommit := lp.Finished && lp.TotalBytes > 0
	m.persistProgressIfChanged(ctx, cur.ID, lp.BytesDone, lp.TotalBytes, shouldCommit)
	unlock()

	if shouldCommit {
		m.resetRateHistory(cur.ID)
		m.dispatchCommit(ctx, cur.ID, "commit:"+cur.ID)
	}
	return nil
}

func (m *Manager) isDownloadPendingRecheck(j Job, dirty bool) bool {
	if j.Wanted != WantedRun {
		return false
	}
	if j.Phase == PhaseChecking {
		return true
	}
	if j.Phase == PhaseDownloading {
		st := m.liveSnapshot(j.ID).EngineState
		if dirty {
			return st != "live"
		}
		return st == "initializing"
	}
	return false
}

func (m *Manager) pollSeedingJob(ctx context.Context, j Job, dirty bool, hasCheckingDownload bool) error {
	if m.isClosed() || m.isSuspended() {
		return nil
	}
	if !m.seedAfterDownload() {
		unlock := m.lockHash(j.InfoHash)
		defer unlock()
		cur, ok, err := m.opts.Store.GetJob(ctx, j.ID)
		if err != nil || !ok || cur.Phase != PhaseDone || !cur.Seeding {
			return err
		}
		_, sErr := m.stopSeedingLocked(ctx, cur)
		return sErr
	}
	if dirty && m.opts.DirtyBootDropSeeding {
		unlock := m.lockHash(j.InfoHash)
		defer unlock()
		cur, ok, err := m.opts.Store.GetJob(ctx, j.ID)
		if err != nil || !ok || cur.Phase != PhaseDone || !cur.Seeding {
			return err
		}
		_, sErr := m.stopSeedingLocked(ctx, cur)
		return sErr
	}

	engID, has, err := m.resolveEngineID(ctx, j)
	if err != nil {
		return err
	}
	if !has {
		return m.resumeSeedingJob(ctx, j, dirty, hasCheckingDownload)
	}
	lp, exists, err := m.opts.Engine.Stats(ctx, engID)
	if err != nil {
		return err
	}
	if !exists {
		m.mu.Lock()
		delete(m.engineIDByJob, j.ID)
		delete(m.activeSeedingJobs, j.ID)
		m.resetUploadBaselineLocked(j.ID)
		if m.recheckingSeedJob == j.ID {
			m.recheckingSeedJob = ""
		}
		m.mu.Unlock()
		return nil
	}

	unlock := m.lockHash(j.InfoHash)
	defer unlock()
	cur, ok, err := m.opts.Store.GetJob(ctx, j.ID)
	if err != nil || !ok || cur.Phase != PhaseDone || !cur.Seeding {
		return err
	}

	if lp.EngineState == "error" {
		log.Printf("transfer: seeding engine error for %s; stopping seeding", cur.ID)
		_, sErr := m.stopSeedingLocked(ctx, cur)
		return sErr
	}

	if lp.EngineState == "initializing" {
		m.mu.Lock()
		m.activeSeedingJobs[cur.ID] = struct{}{}
		if dirty {
			m.recheckingSeedJob = cur.ID
		}
		snap := m.live[cur.ID]
		snap.EngineState = lp.EngineState
		snap.UpRate = 0
		snap.DownRate = 0
		snap.Peers = lp.Peers
		snap.Seeders = lp.Seeders
		snap.UploadedBytes = max(cur.UploadedBytes, snap.UploadedBytes)
		snap.Error = ""
		m.live[cur.ID] = snap
		m.mu.Unlock()
		return nil
	}

	if lp.EngineState == "paused" {
		m.mu.Lock()
		delete(m.activeSeedingJobs, cur.ID)
		if m.recheckingSeedJob == cur.ID {
			m.recheckingSeedJob = ""
		}
		total, _ := m.applyUploadedSampleLocked(cur.ID, cur.UploadedBytes, lp.UploadedBytes)
		snap := m.live[cur.ID]
		snap.EngineState = lp.EngineState
		snap.UpRate = 0
		snap.DownRate = 0
		snap.Peers = 0
		snap.Seeders = 0
		snap.UploadedBytes = max(cur.UploadedBytes, total)
		snap.Error = ""
		m.live[cur.ID] = snap
		m.mu.Unlock()
		if total > 0 {
			m.persistUploadedIfChanged(ctx, cur.ID, total, true)
		}
		if !m.isSuspended() && m.seedAfterDownload() && m.canStartSeeding(cur.ID) {
			if dirty {
				m.mu.Lock()
				busy := hasCheckingDownload || (m.recheckingSeedJob != "" && m.recheckingSeedJob != cur.ID)
				m.mu.Unlock()
				if busy {
					return nil
				}
			}
			m.mu.Lock()
			m.resetUploadBaselineLocked(cur.ID)
			m.mu.Unlock()
			if sErr := m.opts.Engine.Start(ctx, engID, cur.InfoHash, cur.Generation); sErr != nil {
				log.Printf("transfer: self-heal start seeding failed for %s (category=%s)", cur.ID, safeErrCategory(sErr))
			} else {
				m.mu.Lock()
				m.activeSeedingJobs[cur.ID] = struct{}{}
				if dirty {
					m.recheckingSeedJob = cur.ID
				}
				m.mu.Unlock()
			}
		}
		return nil
	}

	// Active/live seeding state.
	m.mu.Lock()
	m.activeSeedingJobs[cur.ID] = struct{}{}
	if dirty {
		if m.recheckingSeedJob == cur.ID {
			m.recheckingSeedJob = ""
		}
		m.dirtyRecheckedSeeds[cur.ID] = struct{}{}
	}
	total, _ := m.applyUploadedSampleLocked(cur.ID, cur.UploadedBytes, lp.UploadedBytes)
	snap := m.live[cur.ID]
	snap.EngineState = lp.EngineState
	snap.UpRate = lp.UpRate
	snap.DownRate = 0
	snap.Peers = lp.Peers
	snap.Seeders = lp.Seeders
	snap.UploadedBytes = max(cur.UploadedBytes, total)
	snap.Error = ""
	m.live[cur.ID] = snap
	m.mu.Unlock()

	if m.arbiter != nil && lp.UpRate > 0 {
		m.arbiter.RecordSample(0, lp.UpRate)
	}
	if total > 0 {
		m.persistUploadedIfChanged(ctx, cur.ID, total, false)
	}
	return nil
}

func (m *Manager) requeueIfMissing(ctx context.Context, j Job) {
	if m.isClosed() || m.poller.IsInFlight("start:"+j.ID) {
		return
	}
	unlock := m.lockHash(j.InfoHash)
	defer unlock()
	if m.isClosed() {
		return
	}
	m.mu.Lock()
	_, registered := m.engineIDByJob[j.ID]
	m.mu.Unlock()
	if registered {
		return
	}
	cur, ok, err := m.opts.Store.GetJob(ctx, j.ID)
	if err != nil || !ok || cur.Generation != j.Generation || cur.Wanted != WantedRun {
		return
	}
	if cur.Phase != PhaseDownloading && cur.Phase != PhaseChecking {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	if !m.hasValidSourceRef(cur) {
		_, _ = m.opts.Store.TransitionJob(rbCtx, cur.ID, cur.Generation, WantedPause, PhaseFailed, errCodeSourceCorrupt, true)
	} else {
		_, _ = m.opts.Store.TransitionJob(rbCtx, cur.ID, cur.Generation, WantedRun, PhaseQueued, "", true)
	}
	cancel()
}

func (m *Manager) isSuspended() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.suspended
}

// Close stops background polling, closes legacy downloader and SQLite store cleanly.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	cancel := m.pollCancel
	m.pollCancel = nil
	onClose := m.opts.OnClose
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.pollWG.Wait()
	if onClose != nil {
		onClose()
	}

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
