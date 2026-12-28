//go:build !android && !ios

package rqbit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const v2BootIDRandomBytes = 8

// V2RuntimeOptions configures a shared nagare-rqbit desktop sidecar host.
type V2RuntimeOptions struct {
	BinaryPath         string
	ExeDir             string
	CacheDir           string
	DataDir            string
	ExpectedBuild      string
	DownloadListenPort int
	PortForwarding     bool
	StartupTimeout     time.Duration
	StopTimeout        time.Duration
	// AutoReconcileEmpty sends an empty reconcile permit list on boot when running
	// in stream-only mode so the download scope stays untouched without blocking health.
	// Dual mode leaves this false because transfer.Manager supplies permits.
	AutoReconcileEmpty bool
}

// V2RuntimeHost owns a single nagare-rqbit child process shared by the playback
// stream adapter and (in dual mode) the download manager.
// lifecycleMu serializes EnsureStarted/Stop/Close (including child teardown and
// stream dir removal) so concurrent restarts never race on locks or ports, while
// mu only guards fast state reads so IsRunning/BaseURL/Client never block on startup.
type V2RuntimeHost struct {
	opts V2RuntimeOptions

	hostCtx    context.Context
	hostCancel context.CancelFunc

	lifecycleMu sync.Mutex

	mu             sync.Mutex
	proc           *V2Process
	activeStream   string
	wantListenPort int
	wantPortFwd    bool
	liveListenPort   int
	livePortFwd      bool
	closed           bool
	onStartReconcile func(ctx context.Context, baseURL string, client *V2Client, instance string) error
}

// SetOnStartReconcile registers a callback invoked right after a new nagare-rqbit
// process starts and passes handshake validation, before EnsureStarted returns.
// Dual mode uses this to send SQLite-authorized download permits on every start/restart.
func (h *V2RuntimeHost) SetOnStartReconcile(fn func(ctx context.Context, baseURL string, client *V2Client, instance string) error) {
	h.mu.Lock()
	h.onStartReconcile = fn
	h.mu.Unlock()
}

// NewV2RuntimeHost constructs a lazy V2RuntimeHost; the child process is started
// on the first EnsureStarted call so idle apps spawn no torrent engine.
func NewV2RuntimeHost(opts V2RuntimeOptions) (*V2RuntimeHost, error) {
	opts.CacheDir = strings.TrimSpace(opts.CacheDir)
	opts.DataDir = strings.TrimSpace(opts.DataDir)
	if opts.CacheDir == "" || !filepath.IsAbs(opts.CacheDir) {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"磁力缓存目录未配置或不是绝对路径", "这是 nagare 自身的问题，请反馈")
	}
	if opts.DataDir == "" || !filepath.IsAbs(opts.DataDir) {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"下载数据目录未配置或不是绝对路径", "这是 nagare 自身的问题，请反馈")
	}
	opts.CacheDir = filepath.Clean(opts.CacheDir)
	opts.DataDir = filepath.Clean(opts.DataDir)
	if opts.ExpectedBuild == "" {
		opts.ExpectedBuild = "nagare-rqbit-v1"
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &V2RuntimeHost{
		opts:           opts,
		hostCtx:        ctx,
		hostCancel:     cancel,
		wantListenPort: opts.DownloadListenPort,
		wantPortFwd:    opts.PortForwarding,
	}, nil
}

func (h *V2RuntimeHost) StreamRootDir() string {
	return filepath.Join(h.opts.CacheDir, "rqbit-v2", "stream")
}

func (h *V2RuntimeHost) DownloadDir() string {
	return filepath.Join(h.opts.DataDir, "rqbit-v2", "jobs")
}

func (h *V2RuntimeHost) DownloadStateDir() string {
	return filepath.Join(h.opts.DataDir, "rqbit-v2", "state")
}

func (h *V2RuntimeHost) DownloadDHTDir() string {
	return filepath.Join(h.opts.DataDir, "rqbit-v2", "dht")
}

// SetListenConfig updates the desired BT listen port and UPnP forwarding setting
// applied the next time the sidecar starts.
func (h *V2RuntimeHost) SetListenConfig(listenPort int, portForwarding bool) {
	h.mu.Lock()
	h.wantListenPort = listenPort
	h.wantPortFwd = portForwarding
	h.mu.Unlock()
}

func checkNoSymlinkPath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink directory %q", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory at %q", path)
	}
	return nil
}

func safeRemoveOwnedStreamDir(cacheDir, streamDir string) {
	if streamDir == "" {
		return
	}
	v2Dir := filepath.Join(cacheDir, "rqbit-v2")
	streamRoot := filepath.Join(v2Dir, "stream")
	if err := checkNoSymlinkPath(v2Dir); err != nil {
		log.Printf("torrent: 跳过清理 v2 播放目录：%v", err)
		return
	}
	if err := checkNoSymlinkPath(streamRoot); err != nil {
		log.Printf("torrent: 跳过清理 v2 播放目录：%v", err)
		return
	}
	if filepath.Dir(filepath.Clean(streamDir)) != filepath.Clean(streamRoot) {
		log.Printf("torrent: 跳过清理越界的 v2 播放目录")
		return
	}
	if err := os.RemoveAll(streamDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("torrent: 清理 v2 播放目录失败：%v", err)
	}
}

func newV2BootID() (string, error) {
	var b [v2BootIDRandomBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate v2 boot id: %w", err)
	}
	return "boot-" + hex.EncodeToString(b[:]), nil
}

// EnsureStarted starts nagare-rqbit lazily if not running (or if a previous child exited).
func (h *V2RuntimeHost) EnsureStarted(ctx context.Context) (baseURL string, client *V2Client, instance string, err error) {
	// Fast path under mu only.
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return "", nil, "", errEngineClosed()
	}
	if h.proc != nil {
		select {
		case <-h.proc.Done():
		default:
			u, c, inst := h.proc.BaseURL(), h.proc.Client(), h.proc.Instance()
			h.mu.Unlock()
			return u, c, inst, nil
		}
	}
	h.mu.Unlock()

	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return "", nil, "", errEngineClosed()
	}
	var deadProc *V2Process
	var deadStream string
	if h.proc != nil {
		select {
		case <-h.proc.Done():
			deadProc = h.proc
			deadStream = h.activeStream
			h.proc = nil
			h.activeStream = ""
		default:
			u, c, inst := h.proc.BaseURL(), h.proc.Client(), h.proc.Instance()
			h.mu.Unlock()
			return u, c, inst, nil
		}
	}
	listenPort := h.wantListenPort
	portFwd := h.wantPortFwd
	onReconcile := h.onStartReconcile
	h.mu.Unlock()

	if deadProc != nil {
		_ = deadProc.Close()
		safeRemoveOwnedStreamDir(h.opts.CacheDir, deadStream)
	}

	if err := checkNoSymlinkPath(filepath.Join(h.opts.CacheDir, "rqbit-v2")); err != nil {
		return "", nil, "", errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.start",
			"磁力缓存目录异常", "检查缓存目录权限后重试", err)
	}
	if err := checkNoSymlinkPath(h.StreamRootDir()); err != nil {
		return "", nil, "", errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.start",
			"磁力播放目录异常", "检查缓存目录权限后重试", err)
	}

	bootID, err := newV2BootID()
	if err != nil {
		return "", nil, "", err
	}
	streamDir := filepath.Join(h.StreamRootDir(), bootID)

	startCtx, cancel := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(h.hostCtx, cancel)
	defer stopWatch()
	defer cancel()

	proc, err := StartV2Process(startCtx, V2ProcessOptions{
		BinaryPath:         h.opts.BinaryPath,
		ExeDir:             h.opts.ExeDir,
		StreamDir:          streamDir,
		DownloadDir:        h.DownloadDir(),
		DownloadStateDir:   h.DownloadStateDir(),
		DownloadDHTDir:     h.DownloadDHTDir(),
		DownloadListenPort: listenPort,
		PortForwarding:     portFwd,
		ExpectedBuild:      h.opts.ExpectedBuild,
		StartupTimeout:     h.opts.StartupTimeout,
		StopTimeout:        h.opts.StopTimeout,
	})
	if err != nil {
		safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
		return "", nil, "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbitv2.start",
			"新版磁力引擎启动失败", "检查系统日志或切换回兼容模式重试", err)
	}

	if onReconcile != nil {
		recCtx, recCancel := context.WithTimeout(startCtx, 10*time.Second)
		recErr := onReconcile(recCtx, proc.BaseURL(), proc.Client(), proc.Instance())
		recCancel()
		if recErr != nil {
			_ = proc.Close()
			safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
			return "", nil, "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbitv2.reconcile",
				"新版磁力引擎初始化对账失败", "重启 nagare 后重试", recErr)
		}
	} else if h.opts.AutoReconcileEmpty {
		recCtx, recCancel := context.WithTimeout(startCtx, 5*time.Second)
		_, recErr := proc.Client().Reconcile(recCtx, proc.BaseURL(), V2ReconcileRequest{
			Instance: proc.Instance(),
			Permits:  []V2ReconcilePermit{},
		})
		recCancel()
		if recErr != nil {
			_ = proc.Close()
			safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
			return "", nil, "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbitv2.reconcile",
				"新版磁力引擎初始化对账失败", "重启 nagare 后重试", recErr)
		}
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = proc.Close()
		safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
		return "", nil, "", errEngineClosed()
	}
	h.proc = proc
	h.activeStream = streamDir
	h.liveListenPort = listenPort
	h.livePortFwd = portFwd
	h.mu.Unlock()
	return proc.BaseURL(), proc.Client(), proc.Instance(), nil
}

func (h *V2RuntimeHost) IsRunning() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc == nil {
		return false
	}
	select {
	case <-h.proc.Done():
		return false
	default:
		return true
	}
}

func (h *V2RuntimeHost) LiveConfig() (torrentstream.Config, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc == nil {
		return torrentstream.Config{}, false
	}
	select {
	case <-h.proc.Done():
		return torrentstream.Config{}, false
	default:
		return torrentstream.Config{
			ListenPort:     h.liveListenPort,
			PortForwarding: h.livePortFwd,
		}, true
	}
}

func (h *V2RuntimeHost) BaseURL() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc == nil {
		return ""
	}
	select {
	case <-h.proc.Done():
		return ""
	default:
		return h.proc.BaseURL()
	}
}

func (h *V2RuntimeHost) Client() *V2Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc == nil {
		return nil
	}
	select {
	case <-h.proc.Done():
		return nil
	default:
		return h.proc.Client()
	}
}

func (h *V2RuntimeHost) Instance() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc == nil {
		return ""
	}
	select {
	case <-h.proc.Done():
		return ""
	default:
		return h.proc.Instance()
	}
}

// Stop stops the currently running sidecar (if any) without marking the host closed.
// Holds lifecycleMu until the child has exited and its stream dir has been cleaned.
func (h *V2RuntimeHost) Stop() error {
	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()

	h.mu.Lock()
	proc := h.proc
	streamDir := h.activeStream
	h.proc = nil
	h.activeStream = ""
	h.mu.Unlock()

	var err error
	if proc != nil {
		err = proc.Close()
	}
	safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
	return err
}

// Close permanently shuts down the managed sidecar and removes only its own boot stream dir.
func (h *V2RuntimeHost) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	cancel := h.hostCancel
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()

	h.mu.Lock()
	proc := h.proc
	streamDir := h.activeStream
	h.proc = nil
	h.activeStream = ""
	h.mu.Unlock()

	var err error
	if proc != nil {
		err = proc.Close()
	}
	safeRemoveOwnedStreamDir(h.opts.CacheDir, streamDir)
	return err
}
