//go:build !android && !ios

package rqbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/procutil"
)

const (
	envV2BinaryPath         = "NAGARE_RQBIT_V2_BIN"
	defaultV2StartupTimeout = 10 * time.Second
	defaultV2StopTimeout    = 5 * time.Second
	maxV2HandshakeBytes     = 16 * 1024
	maxV2StderrTailBytes    = 4 * 1024
)

// V2ProcessOptions configures a managed nagare-rqbit desktop sidecar process.
type V2ProcessOptions struct {
	BinaryPath         string
	ExeDir             string
	StreamDir          string
	DownloadDir        string
	DownloadStateDir   string
	DownloadDHTDir     string
	DownloadListenPort int
	PortForwarding     bool
	ExpectedBuild      string
	StartupTimeout     time.Duration
	StopTimeout        time.Duration
}

// V2Process owns a single nagare-rqbit child process, its stdin lifecycle pipe,
// and its authenticated loopback client.
type V2Process struct {
	instance    string
	token       string
	baseURL     string
	build       string
	client      *V2Client
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	done        chan struct{}
	waitErr     error
	stopTimeout time.Duration

	closeOnce sync.Once
	closeErr  error
}

// DetectBundledV2Binary locates a nagare-rqbit executable strictly inside
// application-bundled sibling paths (never searching PATH).
func DetectBundledV2Binary(exeDir string) (string, error) {
	binName := nagareRqbitBinaryName()
	if exeDir != "" {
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
	return "", fmt.Errorf("bundled %s binary not found", binName)
}

// DetectV2Binary locates the nagare-rqbit executable in precedence order:
// explicit path -> NAGARE_RQBIT_V2_BIN -> bundled sibling paths -> PATH.
func DetectV2Binary(binaryPath, exeDir string) (string, error) {
	if p := strings.TrimSpace(binaryPath); p != "" {
		if isRegularExecutable(p) {
			return cleanAbs(p)
		}
		return "", fmt.Errorf("nagare-rqbit binary not found at configured path %q", p)
	}
	if env := strings.TrimSpace(os.Getenv(envV2BinaryPath)); env != "" {
		if isRegularExecutable(env) {
			return cleanAbs(env)
		}
		return "", fmt.Errorf("nagare-rqbit binary not found at %s=%q", envV2BinaryPath, env)
	}
	if bundled, err := DetectBundledV2Binary(exeDir); err == nil {
		return bundled, nil
	}
	binName := nagareRqbitBinaryName()
	if found, err := exec.LookPath(binName); err == nil && isRegularExecutable(found) {
		return cleanAbs(found)
	}
	return "", fmt.Errorf("%s binary not found", binName)
}

func nagareRqbitBinaryName() string {
	if runtime.GOOS == "windows" {
		return "nagare-rqbit.exe"
	}
	return "nagare-rqbit"
}

// StartV2Process spawns nagare-rqbit, writes the one-shot config line to stdin,
// keeps stdin open, validates the single-line stdout handshake, and checks /admin/health.
func StartV2Process(ctx context.Context, opts V2ProcessOptions) (*V2Process, error) {
	binPath, err := DetectV2Binary(opts.BinaryPath, opts.ExeDir)
	if err != nil {
		return nil, err
	}
	if opts.StartupTimeout <= 0 {
		opts.StartupTimeout = defaultV2StartupTimeout
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = defaultV2StopTimeout
	}

	instance, token, err := NewV2Credentials()
	if err != nil {
		return nil, err
	}
	stateDir := opts.DownloadStateDir
	if stateDir == "" {
		stateDir = filepath.Join(opts.DownloadDir, "..", "state")
	}
	dhtDir := opts.DownloadDHTDir
	if dhtDir == "" {
		dhtDir = filepath.Join(opts.DownloadDir, "..", "dht")
	}

	startupCfg := V2StartupConfig{
		Protocol:           V2ProtocolVersion,
		Instance:           instance,
		Token:              token,
		StreamDir:          filepath.Clean(opts.StreamDir),
		DownloadDir:        filepath.Clean(opts.DownloadDir),
		DownloadStateDir:   filepath.Clean(stateDir),
		DownloadDHTDir:     filepath.Clean(dhtDir),
		DownloadListenPort: opts.DownloadListenPort,
		PortForwarding:     opts.PortForwarding,
		Build:              opts.ExpectedBuild,
	}
	cfgLine, err := json.Marshal(startupCfg)
	if err != nil {
		return nil, err
	}
	cfgLine = append(cfgLine, '\n')

	cmd := exec.Command(binPath)
	procutil.HideConsole(cmd)
	procutil.AttachChild(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start nagare-rqbit: %w", err)
	}
	if err := procutil.BindKillOnExit(cmd.Process); err != nil {
		log.Printf("torrent: bind nagare-rqbit kill-on-exit failed: %v", err)
	}

	done := make(chan struct{})
	stderrDone := make(chan struct{})
	stdoutDone := make(chan struct{})
	handshakeCh := make(chan handshakeReadResult, 1)
	stderrTail := newBoundedTail(maxV2StderrTailBytes, token)
	go func() {
		defer close(stderrDone)
		drainStderr(stderr, stderrTail, token)
	}()
	go func() {
		defer close(stdoutDone)
		br := bufio.NewReaderSize(io.LimitReader(stdout, maxV2HandshakeBytes+1), 4096)
		line, err := br.ReadBytes('\n')
		handshakeCh <- handshakeReadResult{line: line, err: err}
		_, _ = io.Copy(io.Discard, stdout)
	}()

	proc := &V2Process{
		instance:    instance,
		token:       token,
		cmd:         cmd,
		stdin:       stdin,
		done:        done,
		stopTimeout: opts.StopTimeout,
		client:      NewV2Client(instance, token),
	}
	go func() {
		<-stdoutDone
		<-stderrDone
		proc.waitErr = cmd.Wait()
		close(done)
	}()

	fail := func(cause error) (*V2Process, error) {
		_ = proc.Close()
		select {
		case <-stderrDone:
		case <-time.After(250 * time.Millisecond):
		}
		msg := SanitizeV2Log(cause.Error(), token)
		if tail := stderrTail.String(); tail != "" {
			return nil, fmt.Errorf("%s (stderr: %s)", msg, tail)
		}
		return nil, errors.New(msg)
	}

	if _, err := stdin.Write(cfgLine); err != nil {
		return fail(fmt.Errorf("write nagare-rqbit startup config: %w", err))
	}

	startCtx, cancel := context.WithTimeout(ctx, opts.StartupTimeout)
	defer cancel()

	handshake, err := readV2Handshake(startCtx, handshakeCh, done)
	if err != nil {
		return fail(err)
	}
	if handshake.Protocol != V2ProtocolVersion {
		return fail(fmt.Errorf("unexpected nagare-rqbit protocol %d (want %d)", handshake.Protocol, V2ProtocolVersion))
	}
	if handshake.Instance != instance {
		return fail(fmt.Errorf("nagare-rqbit instance mismatch"))
	}
	if handshake.Port <= 0 || handshake.Port > 65535 {
		return fail(fmt.Errorf("invalid nagare-rqbit port %d", handshake.Port))
	}
	if strings.TrimSpace(handshake.Build) == "" {
		return fail(errors.New("nagare-rqbit handshake missing build identifier"))
	}
	if opts.ExpectedBuild != "" && handshake.Build != opts.ExpectedBuild {
		return fail(fmt.Errorf("nagare-rqbit build mismatch: got %q want %q", handshake.Build, opts.ExpectedBuild))
	}

	if err := proc.client.BindPort(handshake.Port); err != nil {
		return fail(err)
	}
	proc.baseURL = fmt.Sprintf("http://127.0.0.1:%d", handshake.Port)
	proc.build = handshake.Build

	health, err := proc.client.Health(startCtx, proc.baseURL)
	if err != nil {
		return fail(fmt.Errorf("nagare-rqbit health check failed: %w", err))
	}
	if health.Protocol != V2ProtocolVersion || health.Instance != instance {
		return fail(errors.New("nagare-rqbit health response mismatch"))
	}
	if opts.ExpectedBuild != "" && health.Build != opts.ExpectedBuild {
		return fail(fmt.Errorf("nagare-rqbit health build mismatch: got %q want %q", health.Build, opts.ExpectedBuild))
	}

	return proc, nil
}

type handshakeReadResult struct {
	line []byte
	err  error
}

func readV2Handshake(ctx context.Context, ch <-chan handshakeReadResult, done <-chan struct{}) (*V2Handshake, error) {
	select {
	case res := <-ch:
		if res.err != nil && !errors.Is(res.err, io.EOF) {
			return nil, fmt.Errorf("read nagare-rqbit handshake: %w", res.err)
		}
		trimmed := bytes.TrimSpace(res.line)
		if len(trimmed) == 0 {
			return nil, errors.New("nagare-rqbit exited without handshake")
		}
		if len(trimmed) > maxV2HandshakeBytes {
			return nil, errors.New("nagare-rqbit handshake exceeded size limit")
		}
		var hs V2Handshake
		if err := json.Unmarshal(trimmed, &hs); err != nil {
			return nil, fmt.Errorf("decode nagare-rqbit handshake: %w", err)
		}
		return &hs, nil
	case <-done:
		return nil, errors.New("nagare-rqbit exited before handshake")
	case <-ctx.Done():
		return nil, fmt.Errorf("nagare-rqbit handshake timed out: %w", ctx.Err())
	}
}

func (p *V2Process) BaseURL() string   { return p.baseURL }
func (p *V2Process) Instance() string  { return p.instance }
func (p *V2Process) Build() string     { return p.build }
func (p *V2Process) Client() *V2Client { return p.client }
func (p *V2Process) Done() <-chan struct{} {
	return p.done
}

// Close shuts down the sidecar gracefully by closing stdin, falling back to
// killing only the child process spawned by this instance if it exceeds StopTimeout.
func (p *V2Process) Close() error {
	p.closeOnce.Do(func() {
		if p.client != nil {
			p.client.CloseIdle()
		}
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		select {
		case <-p.done:
			return
		case <-time.After(p.stopTimeout):
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
			<-p.done
			p.closeErr = errors.New("nagare-rqbit did not exit cleanly on stdin EOF and was killed")
		}
	})
	return p.closeErr
}

type boundedTail struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	token string
}

func newBoundedTail(max int, token string) *boundedTail {
	return &boundedTail{max: max, token: token}
}

func (t *boundedTail) append(s string) {
	clean := SanitizeV2Log(s, t.token)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, clean...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
}

func (t *boundedTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

func drainStderr(r io.Reader, tail *boundedTail, token string) {
	br := bufio.NewReaderSize(r, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			tail.append(string(buf[:n]))
		}
		if err != nil {
			return
		}
	}
}
