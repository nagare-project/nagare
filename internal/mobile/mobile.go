// Package mobile provides the embedded Go core for mobile hosts (Android / iOS).
//
// It composes Nagare's cross-platform services (store, animego client, library,
// catalog, cover cache, episode navigation, danmaku layout, watch-progress sync)
// behind a loopback-only HTTP server with clean mobile lifecycle management
// (Start / Suspend / Resume / Stop) and a C ABI layer for c-shared builds.
//
// Dependency isolation: this package MUST NOT import desktop-only or torrent
// packages (internal/desktop, internal/tray, internal/torrentstream,
// internal/sourceplugin, internal/rules, internal/rulesync, internal/api/sources,
// or github.com/anacrolix/*). This boundary is enforced by scripts/ci/check-api-deps.sh.
package mobile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/artcache"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/player"
	"github.com/nagare-project/nagare/internal/random"
	"github.com/nagare-project/nagare/internal/store"
)

const (
	// DefaultMemoryLimitMiB is the default Go soft memory limit applied on mobile
	// devices to stay well within mobile OS memory budgets.
	DefaultMemoryLimitMiB int64 = 256

	defaultVersion      = "0.1.0-mobile"
	httpShutdownGrace   = 3 * time.Second
	artCacheFlushGrace  = 2 * time.Second
	mobileTokenHexBytes = 16 // 128-bit random token
)

type coreState int

const (
	stateStopped coreState = iota
	stateRunning
	stateSuspended
)

// Config configures the embedded mobile Go core.
type Config struct {
	DataDir        string `json:"dataDir"`
	CacheDir       string `json:"cacheDir"`
	AnimegoBaseURL string `json:"animegoBaseUrl,omitempty"`
	Version        string `json:"version,omitempty"`
	// MemoryLimitMiB configures runtime/debug.SetMemoryLimit in MiB.
	// Zero uses DefaultMemoryLimitMiB (256); negative disables changing the limit.
	MemoryLimitMiB int64 `json:"memoryLimitMiB,omitempty"`
	// BundledSourceExecutable and BundledSourceRoot optionally point to the
	// app-bundled Nagare Source engine binary and BT-only rules repository.
	BundledSourceExecutable string `json:"bundledSourceExecutable,omitempty"`
	BundledSourceRoot       string `json:"bundledSourceRoot,omitempty"`
	// Optional in-memory loopback configuration for nagare-rqbit on Android.
	// Never exposed over HTTP config endpoints or dumped to logs.
	BTMode     string `json:"btMode,omitempty"`
	V2Port     int    `json:"v2Port,omitempty"`
	V2Instance string `json:"v2Instance,omitempty"`
	V2Token    string `json:"v2Token,omitempty"`
}

// Endpoint describes the active loopback HTTP endpoint exposed to the mobile host.
type Endpoint struct {
	BaseURL string `json:"baseUrl"`
	Port    int    `json:"port"`
	Token   string `json:"token"`
	Running bool   `json:"running"`
}

// Core owns the lifecycle of all embedded Nagare services on mobile.
// All exported methods are safe for concurrent use.
type Core struct {
	// opMu serializes lifecycle transitions (Start/Suspend/Resume/Stop).
	// HTTP request handlers never acquire opMu, so srv.Shutdown cannot deadlock.
	opMu sync.Mutex

	// stateMu protects the fast-path Status() snapshot and streamBaseStr.
	stateMu       sync.RWMutex
	endpoint      Endpoint
	streamBaseStr string

	state   coreState
	cfg     Config
	token   string
	lifeCtx context.Context
	lifeEnd context.CancelFunc

	store      *store.Store
	client     *animego.Client
	art        *artcache.Cache
	lib        *api.LibraryService
	spaces     *api.EpisodeSpaces
	identify   *api.Identifier
	player     *mobilePlayerAPI
	apiHandler *api.Handler
	danmaku    *mobileDanmakuService

	// Extension hooks and reusable stream proxy transports registered during Start.
	streamHandler    http.Handler
	extraRoutes      []func(*http.ServeMux)
	onStopHooks      []func()
	onSuspendHooks   []func()
	onResumeHooks    []func()
	loopbackStreamRT *http.Transport
	remoteStreamRT   *remoteStreamTransport

	// Active HTTP listener session (nil while stopped or suspended).
	srv          *httpserver.Server
	httpCancel   context.CancelFunc
	srvDone      chan struct{}
	artDone      chan struct{}
	identifyDone chan struct{}
	initScanDone chan struct{}
}

// NewCore creates a stopped mobile Core ready to be started via Start.
func NewCore() *Core {
	return &Core{}
}

// Start initializes persistent state, services, caches, and the loopback HTTP server.
// Calling Start while already running is idempotent and returns the current Endpoint.
// Calling Start while suspended resumes the HTTP listener and returns the new Endpoint.
func (c *Core) Start(cfg Config) (Endpoint, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	switch c.state {
	case stateRunning:
		return c.Status(), nil
	case stateSuspended:
		return c.resumeLocked()
	}

	norm, err := normalizeConfig(cfg)
	if err != nil {
		return Endpoint{}, err
	}
	if err := os.MkdirAll(norm.DataDir, 0o700); err != nil {
		return Endpoint{}, fmt.Errorf("mobile: create data dir: %w", err)
	}
	if err := os.MkdirAll(norm.CacheDir, 0o700); err != nil {
		return Endpoint{}, fmt.Errorf("mobile: create cache dir: %w", err)
	}

	if norm.MemoryLimitMiB > 0 {
		debug.SetMemoryLimit(norm.MemoryLimitMiB << 20)
	}

	st, err := store.Open(filepath.Join(norm.DataDir, "state.json"))
	if err != nil {
		return Endpoint{}, fmt.Errorf("mobile: open store: %w", err)
	}

	client := newMobileAnimegoClient(st, norm.AnimegoBaseURL, norm.Version)
	lib := api.NewLibraryService(st)
	spaces := api.NewEpisodeSpaces(client)
	identify := api.NewIdentifier(lib, st, client)
	lib.SetIdentify(identify.Kick, identify.Status)
	lib.SetIdentifyRetry(identify.RetryIfUnavailable)

	playerMgr := player.New(player.Options{
		Store:         st,
		Client:        client,
		Association:   lib.AssociationFor,
		GroupEpisodes: lib.GroupEpisodes,
		EpisodeSpace:  spaces.Lookup,
		LibraryItem:   lib.Item,
	})
	mobilePlayer := newMobilePlayerAPI(playerMgr)

	coversDir := filepath.Join(norm.CacheDir, "covers")
	art, err := artcache.New(coversDir)
	if err != nil {
		log.Printf("mobile: cover cache unavailable (continuing without cover cache): %v", err)
		art = nil
	} else {
		art.SetAnilistMirror(strings.TrimRight(norm.AnimegoBaseURL, "/") + "/img/anilist/")
	}

	apiHandler := api.New(api.Deps{
		Store:           st,
		Lib:             lib,
		Player:          mobilePlayer,
		Auth:            client,
		Lists:           client,
		Catalog:         client,
		RemoteArt:       api.NewRemoteArt(norm.AnimegoBaseURL, 4096),
		AnimegoBaseURL:  norm.AnimegoBaseURL,
		CatalogCacheDir: filepath.Join(norm.CacheDir, "catalog"),
		Version:         norm.Version,
		DataDir:         norm.DataDir,
		BackgroundMode:  "mobile",
		EpisodeSpaces:   spaces,
	})
	if art != nil {
		apiHandler.SetPosterTones(art)
		lib.SetPosterTones(art)
		apiHandler.SetCoverCache(art)
		art.SetPinned(apiHandler.PinnedArtSources)
	}

	lifeCtx, lifeEnd := context.WithCancel(context.Background())

	c.cfg = norm
	c.token = random.Hex(mobileTokenHexBytes)
	c.lifeCtx = lifeCtx
	c.lifeEnd = lifeEnd
	c.store = st
	c.client = client
	c.art = art
	c.lib = lib
	c.spaces = spaces
	c.identify = identify
	c.player = mobilePlayer
	c.apiHandler = apiHandler
	c.danmaku = newMobileDanmakuService(st, lib, client, mobilePlayer.StreamFor)
	c.streamHandler = nil
	c.extraRoutes = nil
	c.onStopHooks = nil
	c.onSuspendHooks = nil
	c.onResumeHooks = nil
	c.loopbackStreamRT = newLoopbackStreamTransport()
	c.remoteStreamRT = newRemoteStreamTransport()

	extraDeps := ExtraDeps{
		Store:                   st,
		Player:                  mobilePlayer,
		APIHandler:              apiHandler,
		Lib:                     lib,
		DataDir:                 norm.DataDir,
		CacheDir:                norm.CacheDir,
		Version:                 norm.Version,
		BundledSourceExecutable: norm.BundledSourceExecutable,
		BundledSourceRoot:       norm.BundledSourceRoot,
		BTMode:                  norm.BTMode,
		V2Port:                  norm.V2Port,
		V2Instance:              norm.V2Instance,
		V2Token:                 norm.V2Token,
		StreamBase:              c.streamBase,
		RegisterRoutes: func(fn func(*http.ServeMux)) {
			if fn != nil {
				c.extraRoutes = append(c.extraRoutes, fn)
			}
		},
		RegisterStreamHandler: func(h http.Handler) {
			c.streamHandler = h
			if c.srv != nil {
				c.srv.SetStreamHandler(h)
			}
		},
		RegisterTorrentSettings: func(fn func() map[string]any) {
			apiHandler.SetTorrentSettings(fn)
		},
		RegisterOnStop: func(fn func()) {
			if fn != nil {
				c.onStopHooks = append(c.onStopHooks, fn)
			}
		},
		RegisterOnSuspend: func(fn func()) {
			if fn != nil {
				c.onSuspendHooks = append(c.onSuspendHooks, fn)
			}
		},
		RegisterOnResume: func(fn func()) {
			if fn != nil {
				c.onResumeHooks = append(c.onResumeHooks, fn)
			}
		},
		RegisterOnSessionEnd: func(fn func()) {
			mobilePlayer.addOnSessionEnd(fn)
		},
	}
	for _, ext := range registeredExtensions() {
		if extErr := ext(extraDeps); extErr != nil {
			log.Printf("mobile: extension init failed (continuing): %v", extErr)
		}
	}

	ep, err := c.startHTTPServerLocked()
	if err != nil {
		lifeEnd()
		mobilePlayer.Stop()
		mobilePlayer.StopRetrying()
		c.runHooks(c.onStopHooks)
		c.resetLocked()
		return Endpoint{}, err
	}

	c.state = stateRunning
	c.setEndpoint(ep)

	identifyDone := make(chan struct{})
	c.identifyDone = identifyDone
	go func() {
		defer close(identifyDone)
		identify.Run(lifeCtx)
	}()

	initScanDone := make(chan struct{})
	c.initScanDone = initScanDone
	lib.RescanInBackground(func(api.Stats) {
		close(initScanDone)
	})
	mobilePlayer.KickPendingSyncs()

	return ep, nil
}

// Suspend shuts down the active HTTP listener, cancels in-flight cover downloads,
// and flushes cover-cache metadata so mobile OS backgrounding does not leave dead sockets.
// Suspend is idempotent.
func (c *Core) Suspend() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if c.state != stateRunning {
		return nil
	}

	c.stopHTTPServerLocked()
	if c.player != nil {
		c.player.Stop()
	}
	c.runHooks(c.onSuspendHooks)
	if c.loopbackStreamRT != nil {
		c.loopbackStreamRT.CloseIdleConnections()
	}
	if c.remoteStreamRT != nil {
		c.remoteStreamRT.CloseIdleConnections()
	}
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	if c.art != nil {
		c.art.CloseIdleConnections()
	}
	c.state = stateSuspended
	c.setEndpoint(Endpoint{Running: false})
	return nil
}

// Resume re-opens the loopback HTTP listener on 127.0.0.1:0, restarts cover cache
// maintenance, and kicks pending watch-sync retries.
// Resume is idempotent when already running.
func (c *Core) Resume() (Endpoint, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	switch c.state {
	case stateRunning:
		return c.Status(), nil
	case stateStopped:
		return Endpoint{}, errors.New("mobile: core is not started")
	}

	return c.resumeLocked()
}

func (c *Core) resumeLocked() (Endpoint, error) {
	if c.token == "" {
		c.token = random.Hex(mobileTokenHexBytes)
	}
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	if c.art != nil {
		c.art.CloseIdleConnections()
		c.art.ResetBackoff()
	}
	ep, err := c.startHTTPServerLocked()
	if err != nil {
		return Endpoint{}, err
	}
	c.state = stateRunning
	c.setEndpoint(ep)
	c.runHooks(c.onResumeHooks)
	if c.identify != nil {
		c.identify.RetryIfUnavailable()
	}
	if c.player != nil {
		c.player.KickPendingSyncs()
	}
	return ep, nil
}

// Stop performs a full graceful shutdown and releases all services and caches.
// Stop is idempotent.
func (c *Core) Stop() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if c.state == stateStopped {
		return nil
	}

	c.stopHTTPServerLocked()
	if c.lifeEnd != nil {
		c.lifeEnd()
	}
	if c.player != nil {
		c.player.Stop()
		c.player.StopRetrying()
	}
	if c.identifyDone != nil {
		timer := time.NewTimer(httpShutdownGrace)
		select {
		case <-c.identifyDone:
		case <-timer.C:
			log.Printf("mobile: identifier shutdown timed out after %s", httpShutdownGrace)
		}
		timer.Stop()
	}
	if c.initScanDone != nil {
		timer := time.NewTimer(httpShutdownGrace)
		select {
		case <-c.initScanDone:
		case <-timer.C:
			log.Printf("mobile: initial scan wait timed out after %s", httpShutdownGrace)
		}
		timer.Stop()
	}
	c.runHooks(c.onStopHooks)

	c.resetLocked()
	return nil
}

// Status returns a snapshot of the current loopback HTTP endpoint state.
func (c *Core) Status() Endpoint {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.endpoint
}

func (c *Core) setEndpoint(ep Endpoint) {
	c.stateMu.Lock()
	c.endpoint = ep
	c.stateMu.Unlock()
}

func (c *Core) streamBase() string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.streamBaseStr
}

func (c *Core) setStreamBase(base string) {
	c.stateMu.Lock()
	c.streamBaseStr = base
	c.stateMu.Unlock()
}

func (c *Core) runHooks(hooks []func()) {
	for _, fn := range hooks {
		if fn != nil {
			fn()
		}
	}
}

func (c *Core) resetLocked() {
	c.state = stateStopped
	c.cfg = Config{}
	c.token = ""
	c.lifeCtx = nil
	c.lifeEnd = nil
	c.store = nil
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	c.client = nil
	if c.art != nil {
		c.art.CloseIdleConnections()
	}
	c.art = nil
	c.lib = nil
	c.spaces = nil
	c.identify = nil
	c.player = nil
	c.apiHandler = nil
	c.danmaku = nil
	c.streamHandler = nil
	c.extraRoutes = nil
	c.onStopHooks = nil
	c.onSuspendHooks = nil
	c.onResumeHooks = nil
	if c.loopbackStreamRT != nil {
		c.loopbackStreamRT.CloseIdleConnections()
	}
	c.loopbackStreamRT = nil
	if c.remoteStreamRT != nil {
		c.remoteStreamRT.CloseIdleConnections()
	}
	c.remoteStreamRT = nil
	c.srv = nil
	c.httpCancel = nil
	c.srvDone = nil
	c.artDone = nil
	c.identifyDone = nil
	c.initScanDone = nil
	c.setStreamBase("")
	c.setEndpoint(Endpoint{Running: false})
}

func normalizeConfig(cfg Config) (Config, error) {
	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	if cfg.DataDir == "" {
		return Config{}, errors.New("mobile: dataDir is required")
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)

	cfg.CacheDir = strings.TrimSpace(cfg.CacheDir)
	if cfg.CacheDir == "" {
		cfg.CacheDir = filepath.Join(cfg.DataDir, "cache")
	} else {
		cfg.CacheDir = filepath.Clean(cfg.CacheDir)
	}

	cfg.AnimegoBaseURL = strings.TrimSpace(cfg.AnimegoBaseURL)
	if cfg.AnimegoBaseURL == "" {
		cfg.AnimegoBaseURL = animego.DefaultBaseURL
	}
	cfg.Version = strings.TrimSpace(cfg.Version)
	if cfg.Version == "" {
		cfg.Version = defaultVersion
	}
	if cfg.MemoryLimitMiB == 0 {
		cfg.MemoryLimitMiB = DefaultMemoryLimitMiB
	}
	cfg.BundledSourceExecutable = strings.TrimSpace(cfg.BundledSourceExecutable)
	if cfg.BundledSourceExecutable != "" {
		cfg.BundledSourceExecutable = filepath.Clean(cfg.BundledSourceExecutable)
	}
	cfg.BundledSourceRoot = strings.TrimSpace(cfg.BundledSourceRoot)
	if cfg.BundledSourceRoot != "" {
		cfg.BundledSourceRoot = filepath.Clean(cfg.BundledSourceRoot)
	}
	return cfg, nil
}

func newMobileAnimegoClient(st *store.Store, baseURL, version string) *animego.Client {
	persist := func(cur animego.Session) {
		prev := st.AnimegoSession()
		if cur.AccessToken == prev.AccessToken && cur.RefreshCookie == prev.RefreshCookie {
			return
		}
		prev.AccessToken = cur.AccessToken
		prev.RefreshCookie = cur.RefreshCookie
		if err := st.SetAnimegoSession(prev); err != nil {
			log.Printf("mobile: persist animego session failed: %v", err)
		}
	}
	client := animego.New(animego.Options{
		BaseURL:         baseURL,
		UserAgent:       "nagare-mobile/" + version,
		OnSessionChange: persist,
	})
	if sess := st.AnimegoSession(); sess.AccessToken != "" || sess.RefreshCookie != "" {
		client.RestoreSession(animego.Session{
			AccessToken:   sess.AccessToken,
			RefreshCookie: sess.RefreshCookie,
		})
	}
	return client
}

type activeStream struct {
	fileID    string
	url       string
	headers   map[string]string
	source    player.MediaSource
	item      library.Item
	anilistID int
	altTitles []string
	redacted  bool
}

type httpHeaderSource interface {
	HTTPHeaders() map[string]string
}

type redactedMediaSource interface {
	RedactMediaDiagnostics() bool
}

// mobilePlayerAPI implements api.PlayerAPI for mobile hosts.
// Native video playback happens directly in the mobile client (Media3 ExoPlayer / AVPlayer),
// while active stream sessions (torrent / remote source plugin) are tracked in memory for
// GET /api/mobile/media proxying and watch-progress sync retry reuses player.Manager cleanly.
type mobilePlayerAPI struct {
	mgr *player.Manager

	mu           sync.RWMutex
	active       *activeStream
	onSessionEnd []func()
}

var _ api.PlayerAPI = (*mobilePlayerAPI)(nil)

func newMobilePlayerAPI(mgr *player.Manager) *mobilePlayerAPI {
	return &mobilePlayerAPI{mgr: mgr}
}

func (p *mobilePlayerAPI) addOnSessionEnd(fn func()) {
	if fn == nil {
		return
	}
	p.mu.Lock()
	p.onSessionEnd = append(p.onSessionEnd, fn)
	p.mu.Unlock()
}

func (p *mobilePlayerAPI) Play(ctx context.Context, src player.MediaSource, _ string) (player.PlayResult, error) {
	if src == nil {
		return player.PlayResult{}, errs.New(errs.CategoryInput, "mobile.play", "缺少播放源", "")
	}
	if err := src.Probe(ctx); err != nil {
		return player.PlayResult{}, err
	}

	item := src.Item()
	var headers map[string]string
	if hs, ok := src.(httpHeaderSource); ok {
		headers = cloneStringMap(hs.HTTPHeaders())
	}
	var anilistID int
	var altTitles []string
	if mh, ok := src.(player.MatchHinted); ok {
		anilistID, altTitles = mh.MatchHints()
	}
	var redacted bool
	if rm, ok := src.(redactedMediaSource); ok {
		redacted = rm.RedactMediaDiagnostics()
	}

	next := &activeStream{
		fileID:    item.FileID,
		url:       strings.TrimSpace(src.MPVPath()),
		headers:   headers,
		source:    src,
		item:      item,
		anilistID: anilistID,
		altTitles: append([]string(nil), altTitles...),
		redacted:  redacted,
	}

	p.mu.Lock()
	prev := p.active
	p.active = next
	var hooks []func()
	if prev != nil && len(p.onSessionEnd) > 0 {
		hooks = append([]func(){}, p.onSessionEnd...)
	}
	p.mu.Unlock()

	if prev != nil {
		closeStreamSource(prev.source)
		for _, fn := range hooks {
			fn()
		}
	}

	title := item.FileName
	if item.ParsedTitle != nil && strings.TrimSpace(*item.ParsedTitle) != "" {
		title = strings.TrimSpace(*item.ParsedTitle)
	}
	return player.PlayResult{
		FileID:     item.FileID,
		Title:      title,
		PlaybackID: player.PlaybackID(random.Hex(8)),
		Danmaku: player.DanmakuInfo{
			State:  "none",
			Reason: "移动端请使用本地原生播放器与 /api/mobile/danmaku 接口",
		},
	}, nil
}

func (p *mobilePlayerAPI) Stop() {
	p.mu.Lock()
	prev := p.active
	p.active = nil
	var hooks []func()
	if prev != nil && len(p.onSessionEnd) > 0 {
		hooks = append([]func(){}, p.onSessionEnd...)
	}
	p.mu.Unlock()

	if prev != nil {
		closeStreamSource(prev.source)
		for _, fn := range hooks {
			fn()
		}
	}
}

func (p *mobilePlayerAPI) StreamFor(fileID string) (activeStream, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.active == nil || p.active.fileID != fileID {
		return activeStream{}, false
	}
	cp := *p.active
	cp.headers = cloneStringMap(p.active.headers)
	cp.altTitles = append([]string(nil), p.active.altTitles...)
	return cp, true
}

func closeStreamSource(src player.MediaSource) {
	if src == nil {
		return
	}
	if c, ok := src.(io.Closer); ok {
		_ = c.Close()
		return
	}
	if c, ok := src.(interface{ Close() }); ok {
		c.Close()
	}
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (p *mobilePlayerAPI) SetPause(_ bool) error {
	return errs.New(errs.CategoryInput, "mobile.player", "移动端播放控制由原生播放器处理", "")
}

func (p *mobilePlayerAPI) Seek(_ float64) error {
	return errs.New(errs.CategoryInput, "mobile.player", "移动端进度跳转由原生播放器处理", "")
}

func (p *mobilePlayerAPI) Status() player.Status {
	if p.mgr == nil {
		return player.Status{}
	}
	return p.mgr.Status()
}

func (p *mobilePlayerAPI) RefreshShaders() (bool, error) {
	return false, nil
}

func (p *mobilePlayerAPI) RetryPendingSyncs(ctx context.Context) player.SyncRetryResult {
	if p.mgr == nil {
		return player.SyncRetryResult{}
	}
	return p.mgr.RetryPendingSyncs(ctx)
}

func (p *mobilePlayerAPI) KickPendingSyncs() {
	if p.mgr == nil {
		return
	}
	p.mgr.KickPendingSyncs()
}

func (p *mobilePlayerAPI) StopRetrying() {
	if p.mgr == nil {
		return
	}
	p.mgr.StopRetrying()
}

// registerMobileRoutes mounts all /api/mobile/* endpoints inside httpserver's
// authenticated /api/* chain (Host allowlist + token + CSRF).
func (c *Core) registerMobileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mobile/danmaku", c.danmaku.handleGetDanmaku)
	mux.HandleFunc("POST /api/mobile/danmaku/style", c.danmaku.handleStyle)
	mux.HandleFunc("POST /api/mobile/danmaku/visible", c.danmaku.handleVisible)
	mux.HandleFunc("POST /api/mobile/danmaku/reset", c.danmaku.handleReset)
	mux.HandleFunc("POST /api/mobile/danmaku/source", c.danmaku.handleSource)
	mux.HandleFunc("GET /api/mobile/danmaku/search", c.danmaku.handleSearch)
	mux.HandleFunc("GET /api/mobile/danmaku/episodes", c.danmaku.handleEpisodes)
	mux.HandleFunc("POST /api/mobile/progress", c.handleMobileProgress)
	mux.HandleFunc("GET /api/mobile/episodes/nav", c.handleMobileEpisodeNav)
	mux.HandleFunc("GET /api/mobile/media", c.handleMobileMedia)
}
