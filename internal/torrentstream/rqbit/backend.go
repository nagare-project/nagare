//go:build !android && !ios

package rqbit

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const cacheStatInterval = 2 * time.Second

// prepareWallTimeout bounds a single blocking Prepare() HTTP request strictly below
// macOS WKWebView's 60s NSURLSession response-header timeout so slow swarms return a
// categorized timeout message rather than tripping a generic network disconnect error.
var prepareWallTimeout = 50 * time.Second

// Backend implements torrentstream.Runtime using a managed rqbit sidecar process.
type Backend struct {
	cacheDir         string
	engineName       string
	streamBase       func() string
	api              streamAPI
	proc             streamLauncher
	trackerSync      *torrentstream.TrackerSyncer
	onPlaybackActive func(active bool, gen uint64)

	rootCtx    context.Context
	rootCancel context.CancelFunc

	prepMu    sync.Mutex
	leaseMu   sync.Mutex
	leaseCbMu sync.Mutex

	mu          sync.Mutex
	cfg         torrentstream.Config
	sess        *session
	playbackGen uint64
	closed      bool

	fetchTorrent func(context.Context, string) ([]byte, error)

	cacheMu    sync.Mutex
	cacheBytes int64
	cacheAt    time.Time
}

var _ torrentstream.Runtime = (*Backend)(nil)

// New creates a new rqbit sidecar Runtime after verifying binary discovery and health.
func New(opts Options) (*Backend, error) {
	if strings.TrimSpace(opts.CacheDir) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbit.new",
			"磁力缓存目录未配置", "这是 nagare 自身的问题，请反馈")
	}
	opts.CacheDir = filepath.Clean(opts.CacheDir)

	binPath, err := DetectBinary(opts.BinaryPath, opts.ExeDir)
	if err != nil {
		return nil, err
	}

	healthTimeout := opts.HealthTimeout
	if healthTimeout <= 0 {
		healthTimeout = defaultHealthTimeout
	}
	hCtx, hCancel := context.WithTimeout(context.Background(), healthTimeout)
	err = checkBinaryVersion(hCtx, binPath)
	hCancel()
	if err != nil {
		return nil, err
	}

	base := opts.StreamBase
	if base == nil {
		base = func() string { return "" }
	}
	runtimeDir := opts.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = filepath.Join(filepath.Dir(opts.CacheDir), "rqbit-runtime")
	}

	cfg := normalizeConfig(opts.Config)
	api := newAPIClient()
	pm := newProcessManager(binPath, opts.CacheDir, runtimeDir, opts.ExtraArgs, opts.StartupTimeout, defaultProbeReady)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	trackerDir := filepath.Join(filepath.Dir(opts.CacheDir), "torrent-trackers")
	trackerSync := torrentstream.NewTrackerSyncer(rootCtx, trackerDir)
	if cfg.AutoUpdateTrackers {
		trackerSync.EnsureFresh()
	}

	b := &Backend{
		cacheDir:         opts.CacheDir,
		engineName:       "rqbit",
		streamBase:       base,
		api:              api,
		proc:             pm,
		trackerSync:      trackerSync,
		rootCtx:          rootCtx,
		rootCancel:       rootCancel,
		cfg:              cfg,
		fetchTorrent:     fetchTorrentBytes,
		onPlaybackActive: opts.OnPlaybackActive,
	}

	if err := b.purgeCache(); err != nil {
		rootCancel()
		trackerSync.Wait()
		return nil, err
	}
	return b, nil
}

func normalizeConfig(c torrentstream.Config) torrentstream.Config {
	c.Trackers, _ = torrentstream.NormalizeTrackers(c.Trackers)
	c.PeerFilterRuleURL = strings.TrimSpace(c.PeerFilterRuleURL)
	return c
}

func configNeedsSidecarRestart(a, b torrentstream.Config) bool {
	return a.ListenPort != b.ListenPort ||
		a.PortForwarding != b.PortForwarding
}

func (b *Backend) BackendInfo() torrentstream.BackendInfo {
	name := b.engineName
	if name == "" {
		name = "rqbit"
	}
	return torrentstream.BackendInfo{Engine: name}
}

func (b *Backend) Handler() http.Handler {
	return streamHandler{backend: b}
}

func (b *Backend) Prepare(ctx context.Context, req torrentstream.PrepareRequest) (result torrentstream.PrepareResult, prepareErr error) {
	req.Magnet = strings.TrimSpace(req.Magnet)
	req.TorrentURL = strings.TrimSpace(req.TorrentURL)
	if (req.Magnet == "") == (req.TorrentURL == "") {
		return torrentstream.PrepareResult{}, errs.New(errs.CategoryInput, "torrentstream.prepare",
			"需要提供一条磁力链接或种子文件地址", "换一条资源后重试")
	}

	var (
		locator      string
		cleanMagnet  string
		torrentBytes []byte
		meta         *metainfo.MetaInfo
		entries      []torrentstream.FileEntry
		infohash     string
		torrentName  string
	)

	if req.Magnet != "" {
		if !strings.HasPrefix(strings.ToLower(req.Magnet), "magnet:") {
			return torrentstream.PrepareResult{}, errs.New(errs.CategoryInput, "torrentstream.prepare",
				"这不是一条磁力链接", "复制完整的 magnet: 链接后重试")
		}
		sanitized, ih, dn, _, err := torrentstream.SanitizeMagnetURI(req.Magnet)
		if err != nil {
			return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryInput, "torrentstream.magnet",
				"磁力链接无法解析", "复制完整的 magnet: 链接后重试", err)
		}
		locator = req.Magnet
		cleanMagnet = sanitized
		infohash = ih
		torrentName = dn
	} else {
		if err := validateTorrentURL(req.TorrentURL); err != nil {
			return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryInput, "torrentstream.torrent-url",
				"种子文件地址无效", "换一条资源后重试", err)
		}
		locator = "torrent-url:" + req.TorrentURL
	}

	trace := newPlaybackTrace()
	source := "magnet"
	if req.TorrentURL != "" {
		source = "torrent"
	}
	trace.event("prepare", "source=%s index=%d timeout_ms=%d", source, req.FileIndex, prepareWallTimeout.Milliseconds())
	b.interrupt(locator)

	b.prepMu.Lock()
	defer b.prepMu.Unlock()

	if b.isClosed() {
		return torrentstream.PrepareResult{}, errEngineClosed()
	}

	cfg := b.snapshotConfig()
	prepCtx, prepCancel := context.WithTimeout(ctx, prepareWallTimeout)
	defer prepCancel()
	defer func() {
		if prepareErr == nil {
			trace.event("prepared", "selection_needed=%t", result.NeedSelection)
			return
		}
		reason := diagnosticResult(prepareErr)
		if reason == "error" && prepCtx.Err() != nil {
			reason = diagnosticResult(prepCtx.Err())
		}
		trace.event("failed", "result=%s", reason)
	}()

	trace.event("engine", "running=%t", b.proc.isRunning())
	baseURL, err := b.proc.ensureRunning(prepCtx, cfg)
	if err != nil {
		return torrentstream.PrepareResult{}, err
	}

	// Reuse awaiting session only if it belongs to the exact same running sidecar URL.
	// If the sidecar restarted on a new port, drop the stale session without sending
	// credentials to the old released port.
	if reusable := b.reusableSession(locator); reusable != nil {
		reusable.mu.Lock()
		sameEndpoint := reusable.baseURL == "" || reusable.baseURL == baseURL
		reusable.mu.Unlock()
		if sameEndpoint {
			trace.event("resume", "session_play=%d", reusable.trace.id)
			reusable.trace.event("selected_again", "request_play=%d", trace.id)
			reusable.resume()
			res, err := b.finishPrepare(ctx, prepCtx, reusable, baseURL, req)
			if err != nil {
				b.Stop()
				return torrentstream.PrepareResult{}, err
			}
			return res, nil
		}
		b.mu.Lock()
		if b.sess == reusable {
			b.sess = nil
		}
		b.mu.Unlock()
		_, _, _, leaseGen, _ := reusable.close()
		notifyPlaybackLease(b, reusable, false, leaseGen)
	}

	b.Stop()

	sess := b.newSession(trace, locator, cleanMagnet, nil, nil, nil, baseURL, infohash, torrentName)

	if req.TorrentURL != "" {
		fetch := b.fetchTorrent
		if fetch == nil {
			fetch = fetchTorrentBytes
		}
		trace.event("fetch", "source=torrent")
		raw, err := fetch(prepCtx, req.TorrentURL)
		trace.event("fetched", "result=%s bytes=%d", diagnosticResult(err), len(raw))
		if err != nil {
			b.Stop()
			return torrentstream.PrepareResult{}, err
		}
		mi, priv, err := torrentstream.ParseTorrentBytes(raw)
		if err != nil {
			b.Stop()
			return torrentstream.PrepareResult{}, err
		}
		if priv {
			b.Stop()
			return torrentstream.PrepareResult{}, errPrivateTorrent()
		}
		info, err := mi.UnmarshalInfo()
		if err != nil {
			b.Stop()
			return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
				"种子文件内容无效", "换一条资源后重试", err)
		}
		torrentBytes = raw
		meta = mi
		infohash = mi.HashInfoBytes().HexString()
		torrentName = info.BestName()
		entries = entriesFromMetaInfo(&info)
		trace.event("metadata", "files=%d piece_bytes=%d tracker_tiers=%d", len(entries), info.PieceLength, len(mi.UpvertedAnnounceList()))
		if info.PieceLength > 0 {
			sess.mu.Lock()
			sess.pieceLength = info.PieceLength
			sess.mu.Unlock()
		}
	} else {
		// Single-pass magnet add keeps hot peer connections alive instead of discarding
		// them via a separate list_only lookup.
		magnetWithTrackers := appendTrackersToMagnet(cleanMagnet, b.effectiveTrackers(cfg))
		trace.event("add", "source=magnet trackers=%d", strings.Count(magnetWithTrackers, "&tr=")+strings.Count(magnetWithTrackers, "?tr="))
		addResp, err := b.api.AddTorrent(prepCtx, baseURL, []byte(magnetWithTrackers), addTorrentOpts{
			IsURL:     true,
			Overwrite: true,
		})
		if err != nil {
			trace.event("metadata", "result=%s", diagnosticResult(err))
			b.Stop()
			if ctx.Err() != nil {
				return torrentstream.PrepareResult{}, errRequestCanceled(ctx.Err())
			}
			return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryTorrent, "torrentstream.metadata",
				"找不到可用的分享者", "换一条资源试试，或稍后重试", err)
		}
		var tid int
		switch {
		case addResp.ID != nil:
			tid = *addResp.ID
		case addResp.Details.ID != nil:
			tid = *addResp.Details.ID
		default:
			b.Stop()
			return torrentstream.PrepareResult{}, errs.New(errs.CategoryTorrent, "torrentstream.prepare",
				"磁力引擎未返回有效的任务标识", "换一条资源后重试")
		}
		if addResp.Details.InfoHash != "" {
			infohash = strings.ToLower(addResp.Details.InfoHash)
		}
		if addResp.Details.Name != "" {
			torrentName = addResp.Details.Name
		}
		entries = entriesFromDetails(addResp.Details.Files)
		trace.event("metadata", "result=ok files=%d pieces=%d", len(entries), addResp.Details.TotalPieces)
		var pieceLength int64

		// BEP 27 private check immediately after metadata resolution so private torrents
		// are removed before selection or buffering.
		metaCtx, metaCancel := context.WithTimeout(prepCtx, 3*time.Second)
		rawMeta, status, metaErr := b.api.TorrentMetadata(metaCtx, baseURL, tid)
		trace.event("metadata_check", "status=%d result=%s", status, diagnosticResult(metaErr))
		metaCancel()
		if metaErr == nil && status == http.StatusOK && len(rawMeta) > 0 {
			mi, priv, parseErr := torrentstream.ParseTorrentBytes(rawMeta)
			if parseErr == nil && mi.HashInfoBytes().HexString() == infohash {
				if info, err := mi.UnmarshalInfo(); err == nil {
					pieceLength = info.PieceLength
				}
			}
			if parseErr == nil && priv {
				delCtx, delCancel := context.WithTimeout(context.Background(), deleteActionTimeout)
				_ = deleteTorrentWithHash(delCtx, b.api, baseURL, tid, infohash)
				delCancel()
				b.Stop()
				return torrentstream.PrepareResult{}, errPrivateTorrent()
			}
		}

		sess.mu.Lock()
		if sess.closed {
			sess.mu.Unlock()
			delCtx, delCancel := context.WithTimeout(context.Background(), deleteActionTimeout)
			_ = deleteTorrentWithHash(delCtx, b.api, baseURL, tid, infohash)
			delCancel()
			b.Stop()
			return torrentstream.PrepareResult{}, errSessionStopped()
		}
		sess.baseURL = baseURL
		sess.torrentID = tid
		sess.hasTorrent = true
		if pieceLength > 0 {
			sess.pieceLength = pieceLength
		}
		sess.mu.Unlock()
	}

	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		b.Stop()
		return torrentstream.PrepareResult{}, errSessionStopped()
	}
	sess.torrentBytes = torrentBytes
	sess.metaInfo = meta
	sess.entries = entries
	if infohash != "" {
		sess.infohash = infohash
	}
	if torrentName != "" {
		sess.name = torrentName
	}
	sess.mu.Unlock()

	res, err := b.finishPrepare(ctx, prepCtx, sess, baseURL, req)
	if err != nil {
		b.Stop()
		return torrentstream.PrepareResult{}, err
	}
	return res, nil
}

func (b *Backend) finishPrepare(parentCtx, waitCtx context.Context, s *session, baseURL string, req torrentstream.PrepareRequest) (torrentstream.PrepareResult, error) {
	s.setPhase(torrentstream.PhaseSelecting)
	s.mu.Lock()
	entries := s.entries
	infohash := s.infohash
	hasTorrent := s.hasTorrent
	tid := s.torrentID
	s.mu.Unlock()

	sel, err := torrentstream.SelectFile(entries, req)
	if err != nil {
		return torrentstream.PrepareResult{}, err
	}
	cands := sel.Candidates()
	s.mu.Lock()
	s.cands = cands
	s.mu.Unlock()

	if sel.Need {
		s.trace.event("selection", "choices=%d", len(sel.Files))
		if hasTorrent {
			_ = pauseTorrentWithHash(waitCtx, b.api, baseURL, tid, infohash)
		}
		s.markAwaiting()
		return torrentstream.PrepareResult{NeedSelection: true, Files: sel.Files}, nil
	}

	s.trace.event("selected", "index=%d size_bytes=%d", sel.Index, sel.Item.Size)
	if hasTorrent {
		if len(entries) > 1 {
			if err := updateOnlyFilesWithHash(waitCtx, b.api, baseURL, tid, []int{sel.Index}, infohash); err != nil {
				if parentCtx.Err() != nil {
					return torrentstream.PrepareResult{}, errRequestCanceled(parentCtx.Err())
				}
				return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryTorrent, "torrentstream.prepare",
					"无法选定种子文件", "换一条资源后重试", err)
			}
		}
		if err := startTorrentWithHash(waitCtx, b.api, baseURL, tid, infohash); err != nil {
			s.trace.event("start", "result=%s", diagnosticResult(err))
			if parentCtx.Err() != nil {
				return torrentstream.PrepareResult{}, errRequestCanceled(parentCtx.Err())
			}
		}
	} else {
		// .torrent path: add directly focusing solely on the selected file.
		cfg := b.snapshotConfig()
		var (
			body  []byte
			isURL bool
		)
		if len(s.torrentBytes) > 0 {
			body = s.torrentBytes
			isURL = false
		} else {
			body = []byte(appendTrackersToMagnet(s.cleanMagnet, b.effectiveTrackers(cfg)))
			isURL = true
		}

		s.trace.event("add", "source=torrent")
		addResp, err := b.api.AddTorrent(waitCtx, baseURL, body, addTorrentOpts{
			IsURL:     isURL,
			Overwrite: true,
			OnlyFiles: []int{sel.Index},
		})
		s.trace.event("added", "result=%s", diagnosticResult(err))
		if err != nil {
			if parentCtx.Err() != nil {
				return torrentstream.PrepareResult{}, errRequestCanceled(parentCtx.Err())
			}
			if waitCtx.Err() != nil {
				return torrentstream.PrepareResult{}, errs.New(errs.CategoryTorrent, "torrentstream.buffer",
					"缓冲超时，分享者太少", "稍后重试，或换一条分享者更多的资源")
			}
			return torrentstream.PrepareResult{}, errs.Wrap(errs.CategoryTorrent, "torrentstream.prepare",
				"无法加载种子", "换一条资源后重试", err)
		}

		switch {
		case addResp.ID != nil:
			tid = *addResp.ID
		case addResp.Details.ID != nil:
			tid = *addResp.Details.ID
		default:
			return torrentstream.PrepareResult{}, errs.New(errs.CategoryTorrent, "torrentstream.prepare",
				"磁力引擎未返回有效的任务标识", "换一条资源后重试")
		}

		if addResp.Details.InfoHash != "" {
			infohash = strings.ToLower(addResp.Details.InfoHash)
		}
		if addResp.Details.Name != "" {
			s.mu.Lock()
			s.name = addResp.Details.Name
			s.mu.Unlock()
		}
	}

	item := sel.Item
	item.FileID = torrentstream.TorrentFileID(infohash, sel.Index)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return torrentstream.PrepareResult{}, errSessionStopped()
	}
	s.baseURL = baseURL
	s.torrentID = tid
	s.hasTorrent = true
	s.infohash = infohash
	s.index = sel.Index
	s.item = item
	s.fileSize = sel.Item.Size
	s.awaiting = false
	s.stopAwaitTimerLocked()
	s.fileGen++
	s.phase = torrentstream.PhaseBuffering
	s.mu.Unlock()

	if err := s.waitBuffered(parentCtx, waitCtx); err != nil {
		return torrentstream.PrepareResult{}, err
	}

	subPaths := s.downloadSubtitles(waitCtx, sel.Index)
	s.setPhase(torrentstream.PhaseReady)
	s.trace.event("ready", "index=%d subtitles=%d", sel.Index, len(subPaths))
	return torrentstream.PrepareResult{Source: s.newSource(subPaths...)}, nil
}

func (b *Backend) newSession(trace playbackTrace, locator, cleanMagnet string, torrentBytes []byte, meta *metainfo.MetaInfo, entries []torrentstream.FileEntry, baseURL, infohash, name string) *session {
	ctx, cancel := context.WithCancel(b.rootCtx)
	s := &session{
		trace:        trace,
		backend:      b,
		locator:      locator,
		cleanMagnet:  cleanMagnet,
		torrentBytes: torrentBytes,
		metaInfo:     meta,
		entries:      entries,
		ctx:          ctx,
		cancel:       cancel,
		baseURL:      baseURL,
		infohash:     infohash,
		name:         name,
		index:        -1,
		phase:        torrentstream.PhaseMetadata,
	}
	b.mu.Lock()
	b.playbackGen++
	gen := b.playbackGen
	s.leaseGen = gen
	b.sess = s
	b.mu.Unlock()
	notifyPlaybackLease(b, s, true, gen)
	return s
}

func (b *Backend) currentSession() *session {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sess
}

func (b *Backend) reusableSession(locator string) *session {
	b.mu.Lock()
	sess := b.sess
	b.mu.Unlock()
	if sess != nil && sess.reusableFor(locator) {
		return sess
	}
	return nil
}

func (b *Backend) interrupt(locator string) {
	b.mu.Lock()
	sess := b.sess
	b.mu.Unlock()
	if sess != nil && sess.reusableFor(locator) {
		return
	}
	b.stopSession(sess)
}

func (b *Backend) stopSession(target *session) {
	if target == nil {
		return
	}
	b.mu.Lock()
	if b.sess != target {
		b.mu.Unlock()
		return
	}
	b.sess = nil
	b.mu.Unlock()
	b.finishSession(target)
}

func (b *Backend) finishSession(sess *session) {
	if sess == nil {
		return
	}
	baseURL, tid, infohash, leaseGen, hasTorrent := sess.close()
	sess.trace.event("stop", "has_task=%t", hasTorrent)
	if hasTorrent && baseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), deleteActionTimeout)
		if err := deleteTorrentWithHash(ctx, b.api, baseURL, tid, infohash); err != nil {
			log.Printf("torrent: 删除 rqbit 任务失败：%v", err)
		}
		cancel()
	}
	_ = b.purgeCache()
	notifyPlaybackLease(b, sess, false, leaseGen)
}

func (b *Backend) Stop() {
	b.mu.Lock()
	sess := b.sess
	b.sess = nil
	b.mu.Unlock()
	b.finishSession(sess)
}

func (b *Backend) Status() torrentstream.Status {
	b.mu.Lock()
	sess := b.sess
	seeding := b.cfg.Seeding
	b.mu.Unlock()

	st := torrentstream.Status{
		Phase:      torrentstream.PhaseIdle,
		Seeding:    seeding,
		CacheBytes: b.CacheBytes(),
	}
	if sess == nil {
		return st
	}
	_ = sess.refresh(b.rootCtx)
	sess.fill(&st)
	return st
}

func (b *Backend) CacheBytes() int64 {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if !b.cacheAt.IsZero() && time.Since(b.cacheAt) < cacheStatInterval {
		return b.cacheBytes
	}
	b.cacheBytes = torrentstream.DirBytes(b.cacheDir)
	b.cacheAt = time.Now()
	return b.cacheBytes
}

func (b *Backend) ClearCache() error {
	b.Stop()
	return b.purgeCache()
}

func (b *Backend) purgeCache() error {
	// Ensure cacheDir exists first, then delete children while preserving cacheDir's inode
	// so the running rqbit sidecar never loses its output_folder directory reference.
	if err := os.MkdirAll(b.cacheDir, cacheDirPerm); err != nil {
		return errs.Wrap(errs.CategoryStorage, "torrentstream.purge",
			"无法创建磁力缓存目录", "检查磁盘剩余空间与目录权限后重试", err)
	}
	entries, err := os.ReadDir(b.cacheDir)
	if err != nil {
		log.Printf("torrent: 读取磁力缓存目录失败：%v", err)
		return errs.Wrap(errs.CategoryStorage, "torrentstream.purge",
			"清理磁力缓存失败", "关掉可能占用这些文件的程序后重试", err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(b.cacheDir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("torrent: 清理磁力缓存失败：%v", err)
			return errs.Wrap(errs.CategoryStorage, "torrentstream.purge",
				"清理磁力缓存失败", "关掉可能占用这些文件的程序后重试", err)
		}
	}
	b.cacheMu.Lock()
	b.cacheBytes = 0
	b.cacheAt = time.Now()
	b.cacheMu.Unlock()
	return nil
}

func (b *Backend) SetConfig(c torrentstream.Config) (bool, error) {
	c = normalizeConfig(c)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false, errEngineClosed()
	}
	old := b.cfg
	b.cfg = c
	active := b.sess != nil
	b.mu.Unlock()

	if c.AutoUpdateTrackers && b.trackerSync != nil {
		b.trackerSync.EnsureFresh()
	}

	if !configNeedsSidecarRestart(c, old) {
		return b.RestartRequired(), nil
	}
	if active || !b.proc.isRunning() || b.proc.isShared() {
		return b.RestartRequired(), nil
	}

	// Sidecar is idle with no active session: restart lazily by stopping it now
	// so the next Prepare spawns it with the updated flags.
	b.prepMu.Lock()
	defer b.prepMu.Unlock()
	b.mu.Lock()
	activeNow := b.sess != nil
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return false, errEngineClosed()
	}
	if activeNow {
		return b.RestartRequired(), nil
	}
	if err := b.proc.stop(); err != nil {
		log.Printf("torrent: 停止空闲 rqbit 进程以应用配置失败：%v", err)
	}
	return b.RestartRequired(), nil
}

func (b *Backend) RestartRequired() bool {
	b.mu.Lock()
	cfg := b.cfg
	b.mu.Unlock()

	liveCfg, running := b.proc.liveConfig()
	if !running {
		return false
	}
	return configNeedsSidecarRestart(cfg, liveCfg)
}

func (b *Backend) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	sess := b.sess
	b.sess = nil
	b.mu.Unlock()

	if sess != nil {
		b.finishSession(sess)
	}
	if b.rootCancel != nil {
		b.rootCancel()
	}
	b.trackerSync.Wait()

	b.prepMu.Lock()
	defer b.prepMu.Unlock()

	err := b.proc.close()
	if !b.proc.isShared() {
		b.api.closeIdle()
	}

	if rmErr := os.RemoveAll(b.cacheDir); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		log.Printf("torrent: 退出时清理缓存目录失败：%v", rmErr)
	}
	return err
}

func (b *Backend) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *Backend) effectiveTrackers(cfg torrentstream.Config) []string {
	merged := append([]string(nil), cfg.Trackers...)
	if cfg.AutoUpdateTrackers && b.trackerSync != nil {
		merged = append(merged, b.trackerSync.Trackers()...)
	}
	normalized, _ := torrentstream.NormalizeTrackers(merged)
	return normalized
}

func (b *Backend) snapshotConfig() torrentstream.Config {
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg := b.cfg
	cfg.Trackers = append([]string(nil), b.cfg.Trackers...)
	return cfg
}

func appendTrackersToMagnet(cleanMagnet string, extra []string) string {
	if len(extra) == 0 {
		return cleanMagnet
	}
	u, err := url.Parse(cleanMagnet)
	if err != nil {
		return cleanMagnet
	}
	q := u.Query()
	seen := make(map[string]struct{})
	for _, tr := range q["tr"] {
		seen[tr] = struct{}{}
	}
	for _, tr := range extra {
		if tr == "" {
			continue
		}
		if _, dup := seen[tr]; dup {
			continue
		}
		seen[tr] = struct{}{}
		q.Add("tr", tr)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func entriesFromDetails(files []torrentFileDetail) []torrentstream.FileEntry {
	out := make([]torrentstream.FileEntry, 0, len(files))
	for i, f := range files {
		out = append(out, torrentstream.FileEntry{
			Index: i,
			Path:  f.torrentPath(),
			Size:  f.Length,
		})
	}
	return out
}

func entriesFromMetaInfo(info *metainfo.Info) []torrentstream.FileEntry {
	files := info.UpvertedFiles()
	out := make([]torrentstream.FileEntry, 0, len(files))
	rootName := info.BestName()
	for i, f := range files {
		p := f.DisplayPath(info)
		if len(info.Files) > 0 && rootName != "" {
			p = rootName + "/" + p
		}
		out = append(out, torrentstream.FileEntry{
			Index: i,
			Path:  p,
			Size:  f.Length,
		})
	}
	return out
}

func errPrivateTorrent() error {
	return errs.New(errs.CategoryInput, "torrentstream.private",
		"这是私有站（PT）的种子，nagare 不支持边下边播",
		"私有站种子只该经该站自己的 tracker 交换、并按它的分享率规则做种，nagare 两样都做不到，继续下载可能导致账号被封；请改用该站推荐的客户端")
}

func errRequestCanceled(cause error) error {
	return errs.Wrap(errs.CategoryTorrent, "torrentstream.prepare",
		"播放准备已取消", "重新点一次播放", cause)
}

func errSessionStopped() error {
	return errs.New(errs.CategoryTorrent, "torrentstream.prepare",
		"播放已停止", "重新点一次播放")
}

func errEngineClosed() error {
	return errs.New(errs.CategoryInternal, "torrentstream",
		"磁力引擎已关闭", "重启 nagare 后重试")
}
