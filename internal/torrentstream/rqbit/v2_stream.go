//go:build !ios

package rqbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// streamAPI abstracts control and streaming calls against either the legacy rqbit CLI
// or the authenticated nagare-rqbit /stream scope.
type streamAPI interface {
	AddTorrent(ctx context.Context, baseURL string, body []byte, opts addTorrentOpts) (*addTorrentResponse, error)
	TorrentDetails(ctx context.Context, baseURL string, id int) (*torrentDetails, error)
	TorrentMetadata(ctx context.Context, baseURL string, id int) ([]byte, int, error)
	TorrentStats(ctx context.Context, baseURL string, id int) (*torrentStats, error)
	UpdateOnlyFiles(ctx context.Context, baseURL string, id int, onlyFiles []int) error
	PauseTorrent(ctx context.Context, baseURL string, id int) error
	StartTorrent(ctx context.Context, baseURL string, id int) error
	DeleteTorrent(ctx context.Context, baseURL string, id int) error
	OpenStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error)
	OpenStartupStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error)
	openStream(ctx context.Context, method, baseURL string, id, fileIdx int, rangeHeader, role string) (*http.Response, error)
	haves(ctx context.Context, baseURL string, id int) ([]byte, int64, error)
	closeIdle()
}

// streamHashAPI is optionally implemented by v2StreamAPI so every mutation carries
// X-Nagare-Expected-Hash, X-Nagare-Generation, and a unique X-Nagare-Op-Id.
type streamHashAPI interface {
	UpdateOnlyFilesWithHash(ctx context.Context, baseURL string, id int, onlyFiles []int, expectedHash string) error
	PauseTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error
	StartTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error
	DeleteTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error
}

// streamLauncher abstracts lazy lifecycle management for legacy rqbit CLI or V2RuntimeHost.
type streamLauncher interface {
	ensureRunning(ctx context.Context, cfg torrentstream.Config) (string, error)
	isRunning() bool
	liveConfig() (torrentstream.Config, bool)
	stop() error
	close() error
	isShared() bool
}

var (
	_ streamAPI      = (*apiClient)(nil)
	_ streamAPI      = (*v2StreamAPI)(nil)
	_ streamHashAPI  = (*v2StreamAPI)(nil)
	_ streamLauncher = (*staticV2StreamLauncher)(nil)
)

type staticV2StreamLauncher struct {
	baseURL string
	cfg     torrentstream.Config
}

func (l *staticV2StreamLauncher) ensureRunning(context.Context, torrentstream.Config) (string, error) {
	return l.baseURL, nil
}

func (l *staticV2StreamLauncher) isRunning() bool { return true }

func (l *staticV2StreamLauncher) liveConfig() (torrentstream.Config, bool) { return l.cfg, true }

func (l *staticV2StreamLauncher) stop() error { return nil }

func (l *staticV2StreamLauncher) close() error { return nil }

func (l *staticV2StreamLauncher) isShared() bool { return true }

// NewV2StreamLoopback constructs a playback Backend targeting an already-running
// loopback nagare-rqbit /stream endpoint (used by Android in-process JNI runtime).
func NewV2StreamLoopback(opts Options, baseURL string, client *V2Client) (*Backend, error) {
	if client == nil {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"新版磁力客户端未初始化", "这是 nagare 自身的问题，请反馈")
	}
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"新版磁力服务地址未配置", "这是 nagare 自身的问题，请反馈")
	}
	if strings.TrimSpace(client.token) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"新版磁力鉴权凭证未配置", "这是 nagare 自身的问题，请反馈")
	}
	u, err := validateV2LoopbackBaseURL(baseURL)
	if err != nil {
		return nil, errs.Wrap(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"新版磁力服务地址无效", "这是 nagare 自身的问题，请反馈", err)
	}
	if client.expectedPort > 0 {
		if p, pErr := strconv.Atoi(u.Port()); pErr != nil || p != client.expectedPort {
			return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
				"新版磁力服务端口与握手不匹配", "这是 nagare 自身的问题，请反馈")
		}
	}
	if strings.TrimSpace(opts.CacheDir) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"磁力缓存目录未配置", "这是 nagare 自身的问题，请反馈")
	}

	base := opts.StreamBase
	if base == nil {
		base = func() string { return "" }
	}
	cleanCache := filepath.Clean(opts.CacheDir)
	v2CacheRoot := filepath.Join(cleanCache, "rqbit-v2")
	subsCacheDir := filepath.Join(v2CacheRoot, "playback-subs")
	if err := checkNoSymlinkPath(v2CacheRoot); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.new",
			"磁力缓存目录异常", "检查缓存目录权限后重试", err)
	}
	if err := checkNoSymlinkPath(subsCacheDir); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.new",
			"磁力字幕缓存目录异常", "检查缓存目录权限后重试", err)
	}

	cfg := normalizeConfig(opts.Config)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	trackerDir := filepath.Join(filepath.Dir(cleanCache), "torrent-trackers")
	trackerSync := torrentstream.NewTrackerSyncer(rootCtx, trackerDir)
	if cfg.AutoUpdateTrackers {
		trackerSync.EnsureFresh()
	}

	api := newV2StreamAPI(func() *V2Client { return client })
	launcher := &staticV2StreamLauncher{baseURL: baseURL, cfg: cfg}

	b := &Backend{
		cacheDir:         subsCacheDir,
		engineName:       "nagare-rqbit",
		streamBase:       base,
		api:              api,
		proc:             launcher,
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

// v2StreamAPI routes playback operations strictly to the /stream namespace of nagare-rqbit.
// mutMu serializes generation assignment with HTTP dispatch so a concurrent Stop/Delete
// can never race ahead of a higher-generation mutation and fail with 409 stale generation.
type v2StreamAPI struct {
	getClient func() *V2Client
	mutMu     sync.Mutex
	nextGen   uint64
	nextOp    uint64
}

func newV2StreamAPI(getClient func() *V2Client) *v2StreamAPI {
	return &v2StreamAPI{getClient: getClient}
}

func (a *v2StreamAPI) client() (*V2Client, error) {
	if a == nil || a.getClient == nil {
		return nil, errors.New("nagare-rqbit client unavailable")
	}
	c := a.getClient()
	if c == nil {
		return nil, errors.New("nagare-rqbit runtime is not running")
	}
	return c, nil
}

func (a *v2StreamAPI) withSerializedMutation(expectedHash, op string, fn func(c *V2Client, meta V2MutationMeta) error) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	c, err := a.client()
	if err != nil {
		return err
	}
	a.nextOp++
	a.nextGen++
	meta := V2MutationMeta{
		ExpectedHash: strings.ToLower(strings.TrimSpace(expectedHash)),
		Generation:   a.nextGen,
		OpID:         "stream-" + op + "-" + strconv.FormatUint(a.nextOp, 10),
	}
	return fn(c, meta)
}

func (a *v2StreamAPI) AddTorrent(ctx context.Context, baseURL string, body []byte, opts addTorrentOpts) (*addTorrentResponse, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	// Never send overwrite=true to v2; the strict query allowlist only accepts is_url, list_only, only_files.
	raw, err := c.AddTorrent(ctx, baseURL, V2ScopeStream, body, opts.IsURL, opts.ListOnly, opts.OnlyFiles)
	if err != nil {
		return nil, err
	}
	var out addTorrentResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode v2 add torrent response: %w", err)
	}
	return &out, nil
}

func (a *v2StreamAPI) TorrentDetails(ctx context.Context, baseURL string, id int) (*torrentDetails, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	raw, err := c.TorrentDetails(ctx, baseURL, V2ScopeStream, id)
	if err != nil {
		return nil, err
	}
	var out torrentDetails
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode v2 torrent details: %w", err)
	}
	return &out, nil
}

func (a *v2StreamAPI) TorrentMetadata(ctx context.Context, baseURL string, id int) ([]byte, int, error) {
	c, err := a.client()
	if err != nil {
		return nil, 0, err
	}
	return c.TorrentMetadata(ctx, baseURL, V2ScopeStream, id)
}

func (a *v2StreamAPI) TorrentStats(ctx context.Context, baseURL string, id int) (*torrentStats, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	raw, err := c.TorrentStats(ctx, baseURL, V2ScopeStream, id)
	if err != nil {
		return nil, err
	}
	var out torrentStats
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode v2 torrent stats: %w", err)
	}
	return &out, nil
}

func (a *v2StreamAPI) UpdateOnlyFiles(ctx context.Context, baseURL string, id int, onlyFiles []int) error {
	return a.UpdateOnlyFilesWithHash(ctx, baseURL, id, onlyFiles, "")
}

func (a *v2StreamAPI) UpdateOnlyFilesWithHash(ctx context.Context, baseURL string, id int, onlyFiles []int, expectedHash string) error {
	return a.withSerializedMutation(expectedHash, "onlyfiles", func(c *V2Client, meta V2MutationMeta) error {
		return c.UpdateOnlyFiles(ctx, baseURL, V2ScopeStream, id, onlyFiles, meta)
	})
}

func (a *v2StreamAPI) PauseTorrent(ctx context.Context, baseURL string, id int) error {
	return a.PauseTorrentWithHash(ctx, baseURL, id, "")
}

func (a *v2StreamAPI) PauseTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error {
	return a.withSerializedMutation(expectedHash, "pause", func(c *V2Client, meta V2MutationMeta) error {
		return c.Pause(ctx, baseURL, V2ScopeStream, id, meta)
	})
}

func (a *v2StreamAPI) StartTorrent(ctx context.Context, baseURL string, id int) error {
	return a.StartTorrentWithHash(ctx, baseURL, id, "")
}

func (a *v2StreamAPI) StartTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error {
	return a.withSerializedMutation(expectedHash, "start", func(c *V2Client, meta V2MutationMeta) error {
		return c.Start(ctx, baseURL, V2ScopeStream, id, meta)
	})
}

func (a *v2StreamAPI) DeleteTorrent(ctx context.Context, baseURL string, id int) error {
	return a.DeleteTorrentWithHash(ctx, baseURL, id, "")
}

func (a *v2StreamAPI) DeleteTorrentWithHash(ctx context.Context, baseURL string, id int, expectedHash string) error {
	return a.withSerializedMutation(expectedHash, "delete", func(c *V2Client, meta V2MutationMeta) error {
		return c.DeleteStream(ctx, baseURL, id, meta)
	})
}

func (a *v2StreamAPI) OpenStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error) {
	return a.openStream(ctx, http.MethodGet, baseURL, id, fileIdx, rangeHeader, "auxiliary")
}

func (a *v2StreamAPI) OpenStartupStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error) {
	return a.openStream(ctx, http.MethodGet, baseURL, id, fileIdx, rangeHeader, "startup")
}

func (a *v2StreamAPI) openStream(ctx context.Context, method, baseURL string, id, fileIdx int, rangeHeader, role string) (*http.Response, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	return c.OpenStream(ctx, method, baseURL, id, fileIdx, rangeHeader, role)
}

func (a *v2StreamAPI) haves(ctx context.Context, baseURL string, id int) ([]byte, int64, error) {
	c, err := a.client()
	if err != nil {
		return nil, 0, err
	}
	return c.Haves(ctx, baseURL, V2ScopeStream, id)
}

func (a *v2StreamAPI) closeIdle() {
	if a == nil || a.getClient == nil {
		return
	}
	if c := a.getClient(); c != nil {
		c.CloseIdle()
	}
}

func pauseTorrentWithHash(ctx context.Context, api streamAPI, baseURL string, id int, expectedHash string) error {
	if h, ok := api.(streamHashAPI); ok {
		return h.PauseTorrentWithHash(ctx, baseURL, id, expectedHash)
	}
	return api.PauseTorrent(ctx, baseURL, id)
}

func startTorrentWithHash(ctx context.Context, api streamAPI, baseURL string, id int, expectedHash string) error {
	if h, ok := api.(streamHashAPI); ok {
		return h.StartTorrentWithHash(ctx, baseURL, id, expectedHash)
	}
	return api.StartTorrent(ctx, baseURL, id)
}

func updateOnlyFilesWithHash(ctx context.Context, api streamAPI, baseURL string, id int, onlyFiles []int, expectedHash string) error {
	if h, ok := api.(streamHashAPI); ok {
		return h.UpdateOnlyFilesWithHash(ctx, baseURL, id, onlyFiles, expectedHash)
	}
	return api.UpdateOnlyFiles(ctx, baseURL, id, onlyFiles)
}

func deleteTorrentWithHash(ctx context.Context, api streamAPI, baseURL string, id int, expectedHash string) error {
	if h, ok := api.(streamHashAPI); ok {
		return h.DeleteTorrentWithHash(ctx, baseURL, id, expectedHash)
	}
	return api.DeleteTorrent(ctx, baseURL, id)
}

// SetOnPlaybackActive installs or clears the playback-lease callback safely.
// Called by dual-mode host wiring after the download manager is constructed.
func (b *Backend) SetOnPlaybackActive(fn func(active bool, gen uint64)) {
	if b == nil {
		return
	}
	b.leaseMu.Lock()
	b.onPlaybackActive = fn
	b.leaseMu.Unlock()
}

func notifyPlaybackLease(b *Backend, s *session, active bool, gen uint64) {
	if b == nil {
		return
	}
	// Serialize callback delivery strictly without holding leaseMu across external code
	// (prevents Acquire(gen) from landing after Release(gen) while keeping SetOnPlaybackActive non-blocking).
	b.leaseCbMu.Lock()
	defer b.leaseCbMu.Unlock()

	b.leaseMu.Lock()
	cb := b.onPlaybackActive
	if cb == nil {
		b.leaseMu.Unlock()
		return
	}
	if active {
		if s == nil || s.isClosed() || b.currentSession() != s {
			b.leaseMu.Unlock()
			return
		}
		if s.leaseActive {
			b.leaseMu.Unlock()
			return
		}
		s.leaseActive = true
	} else {
		if s == nil || !s.leaseActive {
			b.leaseMu.Unlock()
			return
		}
		s.leaseActive = false
	}
	b.leaseMu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("torrent: playback lease hook panicked: %v", r)
		}
	}()
	cb(active, gen)
}
