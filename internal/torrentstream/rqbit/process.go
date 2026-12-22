//go:build !android && !ios

package rqbit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/procutil"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const (
	envBinaryPath = "NAGARE_RQBIT_BIN"

	defaultHealthTimeout  = 3 * time.Second
	defaultStartupTimeout = 10 * time.Second
	stopGraceTimeout      = 3 * time.Second
	maxBindRetries        = 3
	pidFileName           = "rqbit.pid"
)

// Options configures the rqbit sidecar torrent runtime.
type Options struct {
	torrentstream.Options

	// BinaryPath overrides automatic rqbit executable discovery when non-empty.
	BinaryPath string
	// ExeDir is the directory containing the Nagare executable (used for bundled lookup).
	ExeDir string
	// RuntimeDir stores the sidecar PID file; defaults to filepath.Dir(CacheDir) when empty.
	RuntimeDir string
	// ExtraArgs appends additional CLI arguments before "server start".
	ExtraArgs []string

	HealthTimeout  time.Duration
	StartupTimeout time.Duration
}

// fallbackRuntime wraps an anacrolix Runtime to expose why rqbit fell back.
type fallbackRuntime struct {
	torrentstream.Runtime
	reason string
}

func (f *fallbackRuntime) BackendInfo() torrentstream.BackendInfo {
	info := f.Runtime.BackendInfo()
	info.FallbackReason = f.reason
	return info
}

// NewOrFallback initializes the rqbit backend, transparently falling back to the
// built-in anacrolix engine if the rqbit binary is missing, fails its version
// health check, or cannot be initialized.
func NewOrFallback(opts Options) (torrentstream.Runtime, error) {
	rt, err := New(opts)
	if err == nil {
		return rt, nil
	}

	reason := summarizeFallbackReason(err)
	log.Printf("torrent: rqbit 不可用（%s），回落至内置 anacrolix 引擎", reason)

	fallback, fbErr := torrentstream.New(opts.Options)
	if fbErr != nil {
		return nil, fbErr
	}
	return &fallbackRuntime{Runtime: fallback, reason: reason}, nil
}

func summarizeFallbackReason(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
		msg = strings.TrimSpace(msg[:idx])
	}
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// DetectBinary locates the rqbit executable in precedence order:
// explicit binaryPath -> NAGARE_RQBIT_BIN -> bundled sibling paths -> PATH.
func DetectBinary(binaryPath, exeDir string) (string, error) {
	if p := strings.TrimSpace(binaryPath); p != "" {
		if isRegularExecutable(p) {
			return cleanAbs(p)
		}
		return "", fmt.Errorf("rqbit binary not found at configured path %q", p)
	}

	if env := strings.TrimSpace(os.Getenv(envBinaryPath)); env != "" {
		if isRegularExecutable(env) {
			return cleanAbs(env)
		}
		return "", fmt.Errorf("rqbit binary not found at %s=%q", envBinaryPath, env)
	}

	if exeDir != "" {
		binName := rqbitBinaryName()
		candidates := []string{
			filepath.Join(exeDir, binName),
			filepath.Join(exeDir, "..", "Resources", binName),
			filepath.Join(exeDir, "..", "lib", "nagare", binName),
		}
		for _, c := range candidates {
			if isRegularExecutable(c) {
				return cleanAbs(c)
			}
		}
	}

	if found, err := exec.LookPath("rqbit"); err == nil && isRegularExecutable(found) {
		return cleanAbs(found)
	}
	return "", errors.New("rqbit binary not found")
}

func rqbitBinaryName() string {
	if runtime.GOOS == "windows" {
		return "rqbit.exe"
	}
	return "rqbit"
}

func isRegularExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return false
	}
	return true
}

func cleanAbs(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

var checkBinaryVersion = defaultCheckBinaryVersion

func defaultCheckBinaryVersion(ctx context.Context, binPath string) error {
	cmd := exec.CommandContext(ctx, binPath, "--version")
	procutil.HideConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("rqbit health check failed: %w (%s)", err, detail)
		}
		return fmt.Errorf("rqbit health check failed: %w", err)
	}
	return nil
}

// processManager manages the lazy lifecycle of the rqbit child process.
type processManager struct {
	binPath        string
	cacheDir       string
	runtimeDir     string
	extraArgs      []string
	startupTimeout time.Duration

	// Test hooks.
	allocPort  func() (int, error)
	probeReady func(ctx context.Context, baseURL string) error
	startProc  func(ctx context.Context, bin string, args []string) (*managedProc, error)

	mu      sync.Mutex
	proc    *managedProc
	baseURL string
	liveCfg torrentstream.Config
	closed  bool
}

type managedProc struct {
	pid  int
	name string
	done chan struct{}
	err  error
	stop func() error
}

func newProcessManager(binPath, cacheDir, runtimeDir string, extraArgs []string, startupTimeout time.Duration, probe func(context.Context, string) error) *processManager {
	if startupTimeout <= 0 {
		startupTimeout = defaultStartupTimeout
	}
	return &processManager{
		binPath:        binPath,
		cacheDir:       cacheDir,
		runtimeDir:     runtimeDir,
		extraArgs:      append([]string(nil), extraArgs...),
		startupTimeout: startupTimeout,
		allocPort:      allocateLoopbackPort,
		probeReady:     probe,
		startProc:      startOSProcess,
	}
}

func (pm *processManager) pidFilePath() string {
	return filepath.Join(pm.runtimeDir, pidFileName)
}

// ensureRunning lazily starts rqbit if it is not already running, retrying up to
// maxBindRetries times if ephemeral port allocation races with another process.
func (pm *processManager) ensureRunning(ctx context.Context, cfg torrentstream.Config) (string, error) {
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return "", errEngineClosed()
	}
	if pm.proc != nil {
		select {
		case <-pm.proc.done:
			pm.proc = nil
			pm.baseURL = ""
		default:
			base := pm.baseURL
			pm.mu.Unlock()
			return base, nil
		}
	}
	pm.mu.Unlock()

	// Serialize startup/shutdown on the process manager using a simple retry loop.
	pm.cleanupStalePID()

	var lastErr error
	for attempt := 0; attempt < maxBindRetries; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		port, err := pm.allocPort()
		if err != nil {
			lastErr = fmt.Errorf("allocate loopback port: %w", err)
			continue
		}
		baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
		args := pm.buildArgs(port, cfg)

		proc, err := pm.startProc(context.Background(), pm.binPath, args)
		if err != nil {
			lastErr = err
			if isRetryableBindError(err) {
				continue
			}
			return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbit.start",
				"磁力引擎启动失败", "检查系统日志或重启 nagare 后重试", err)
		}

		pm.writePIDFile(proc.pid, proc.name)

		if err := pm.waitReady(ctx, baseURL, proc); err != nil {
			_ = proc.stop()
			pm.removePIDFile()
			lastErr = err
			if isRetryableBindError(err) || attempt+1 < maxBindRetries && processExitedEarly(proc) {
				continue
			}
			return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbit.ready",
				"磁力引擎未就绪", "稍后重试，或重启 nagare", err)
		}

		pm.mu.Lock()
		if pm.closed {
			pm.mu.Unlock()
			_ = proc.stop()
			pm.removePIDFile()
			return "", errEngineClosed()
		}
		pm.proc = proc
		pm.baseURL = baseURL
		pm.liveCfg = cfg
		pm.mu.Unlock()
		return baseURL, nil
	}

	return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.rqbit.start",
		"磁力引擎绑定本地端口失败", "稍后重试，或检查本机端口占用", lastErr)
}

func (pm *processManager) buildArgs(httpPort int, cfg torrentstream.Config) []string {
	// Loopback-only HTTP API: NEVER bind 0.0.0.0.
	args := []string{
		"--http-api-listen-addr", fmt.Sprintf("127.0.0.1:%d", httpPort),
		"--disable-dht-persistence",
	}
	if !cfg.PortForwarding {
		args = append(args, "--disable-upnp-port-forward")
	}
	if cfg.ListenPort > 0 {
		args = append(args, "--listen-port", strconv.Itoa(cfg.ListenPort))
	}
	if u := safeBlocklistURL(cfg.PeerFilterRuleURL); u != "" {
		args = append(args, "--blocklist-url", u)
	}
	if len(pm.extraArgs) > 0 {
		args = append(args, pm.extraArgs...)
	}
	args = append(args, "server", "start", pm.cacheDir, "--disable-persistence")
	return args
}

func safeBlocklistURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return ""
	}
	return trimmed
}

func (pm *processManager) waitReady(ctx context.Context, baseURL string, proc *managedProc) error {
	probeCtx, cancel := context.WithTimeout(ctx, pm.startupTimeout)
	defer cancel()

	backoff := 50 * time.Millisecond
	const maxBackoff = 250 * time.Millisecond

	for {
		select {
		case <-proc.done:
			if proc.err != nil {
				return fmt.Errorf("rqbit exited early: %w", proc.err)
			}
			return errors.New("rqbit exited early")
		case <-probeCtx.Done():
			return fmt.Errorf("rqbit readiness probe timed out: %w", probeCtx.Err())
		default:
		}

		reqCtx, reqCancel := context.WithTimeout(probeCtx, 1*time.Second)
		err := pm.probeReady(reqCtx, baseURL)
		reqCancel()
		if err == nil {
			return nil
		}

		timer := time.NewTimer(backoff)
		select {
		case <-proc.done:
			timer.Stop()
			if proc.err != nil {
				return fmt.Errorf("rqbit exited early: %w", proc.err)
			}
			return errors.New("rqbit exited early")
		case <-probeCtx.Done():
			timer.Stop()
			return fmt.Errorf("rqbit readiness probe timed out: %w", probeCtx.Err())
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func processExitedEarly(proc *managedProc) bool {
	if proc == nil {
		return false
	}
	select {
	case <-proc.done:
		return true
	default:
		return false
	}
}

func isRetryableBindError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "eaddrinuse") ||
		strings.Contains(msg, "wsaeddrinuse") ||
		strings.Contains(msg, "only one usage of each socket address")
}

func (pm *processManager) stop() error {
	pm.mu.Lock()
	proc := pm.proc
	pm.proc = nil
	pm.baseURL = ""
	pm.mu.Unlock()

	var err error
	if proc != nil {
		err = proc.stop()
	}
	pm.removePIDFile()
	return err
}

func (pm *processManager) close() error {
	pm.mu.Lock()
	pm.closed = true
	pm.mu.Unlock()
	return pm.stop()
}

func (pm *processManager) isRunning() bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.proc == nil {
		return false
	}
	select {
	case <-pm.proc.done:
		return false
	default:
		return true
	}
}

func (pm *processManager) currentBaseURL() string {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.proc == nil {
		return ""
	}
	select {
	case <-pm.proc.done:
		return ""
	default:
		return pm.baseURL
	}
}

func (pm *processManager) liveConfig() (torrentstream.Config, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.proc == nil {
		return torrentstream.Config{}, false
	}
	select {
	case <-pm.proc.done:
		return torrentstream.Config{}, false
	default:
		return pm.liveCfg, true
	}
}

func (pm *processManager) writePIDFile(pid int, name string) {
	if pid <= 0 || pm.runtimeDir == "" {
		return
	}
	if err := os.MkdirAll(pm.runtimeDir, 0o700); err != nil {
		log.Printf("torrent: 创建 rqbit 运行时目录失败：%v", err)
		return
	}
	content := fmt.Sprintf("%d\n%s\n", pid, name)
	if err := os.WriteFile(pm.pidFilePath(), []byte(content), 0o600); err != nil {
		log.Printf("torrent: 写入 rqbit PID 文件失败：%v", err)
	}
}

func (pm *processManager) removePIDFile() {
	if pm.runtimeDir == "" {
		return
	}
	_ = os.Remove(pm.pidFilePath())
}

func (pm *processManager) cleanupStalePID() {
	if pm.runtimeDir == "" {
		return
	}
	data, err := os.ReadFile(pm.pidFilePath())
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) == 0 {
		pm.removePIDFile()
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 0 {
		pm.removePIDFile()
		return
	}
	expectedName := filepath.Base(pm.binPath)
	if len(lines) > 1 && strings.TrimSpace(lines[1]) != "" {
		expectedName = strings.TrimSpace(lines[1])
	}
	if err := procutil.KillProcess(pid, expectedName); err != nil {
		log.Printf("torrent: 清理残留 rqbit 进程（pid=%d）跳过或失败：%v", pid, err)
	}
	pm.removePIDFile()
}

func allocateLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, errors.New("unexpected loopback listener address")
	}
	return addr.Port, nil
}

func startOSProcess(ctx context.Context, bin string, args []string) (*managedProc, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	procutil.HideConsole(cmd)
	procutil.AttachChild(cmd)
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if err := procutil.BindKillOnExit(cmd.Process); err != nil {
		log.Printf("torrent: 绑定 rqbit 子进程退出清理失败：%v", err)
	}

	mp := &managedProc{
		pid:  cmd.Process.Pid,
		name: filepath.Base(bin),
		done: make(chan struct{}),
	}
	go func() {
		mp.err = cmd.Wait()
		close(mp.done)
	}()
	mp.stop = func() error {
		select {
		case <-mp.done:
			return nil
		default:
		}
		if err := procutil.KillProcess(mp.pid, mp.name); err != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-mp.done:
			return nil
		case <-time.After(stopGraceTimeout):
			_ = cmd.Process.Kill()
			<-mp.done
			return nil
		}
	}
	return mp, nil
}

// defaultProbeReady checks GET <baseURL>/torrents returns HTTP 200.
func defaultProbeReady(ctx context.Context, baseURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(baseURL, "/")+"/torrents", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 1500 * time.Millisecond}).Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}
