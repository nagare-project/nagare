//go:build !android && !ios

package rqbit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

func TestDetectBinaryPrecedence(t *testing.T) {
	t.Setenv(envBinaryPath, "")

	root := t.TempDir()
	explicit := filepath.Join(root, "explicit", rqbitBinaryName())
	envBin := filepath.Join(root, "env", rqbitBinaryName())
	exeDir := filepath.Join(root, "app", "Contents", "MacOS")
	resBin := filepath.Join(root, "app", "Contents", "Resources", rqbitBinaryName())
	sibBin := filepath.Join(exeDir, rqbitBinaryName())

	for _, p := range []string{explicit, envBin, resBin, sibBin} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("bin"), 0o755))
	}

	// 1. Explicit path wins.
	got, err := DetectBinary(explicit, exeDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(explicit), got)

	// 2. Env var wins when explicit is empty.
	t.Setenv(envBinaryPath, envBin)
	got, err = DetectBinary("", exeDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(envBin), got)

	// 3. Bundled sibling next to executable wins over ../Resources.
	t.Setenv(envBinaryPath, "")
	got, err = DetectBinary("", exeDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(sibBin), got)

	// 4. Bundled ../Resources/rqbit used when sibling absent.
	require.NoError(t, os.Remove(sibBin))
	got, err = DetectBinary("", exeDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(resBin), got)

	// 5. PATH lookup fallback when no bundled binary exists.
	require.NoError(t, os.Remove(resBin))
	pathDir := filepath.Join(root, "pathbin")
	require.NoError(t, os.MkdirAll(pathDir, 0o755))
	pathBin := filepath.Join(pathDir, rqbitBinaryName())
	require.NoError(t, os.WriteFile(pathBin, []byte("bin"), 0o755))
	t.Setenv("PATH", pathDir)
	got, err = DetectBinary("", exeDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(pathBin), got)
}

func TestNewOrFallbackWhenBinaryMissing(t *testing.T) {
	t.Setenv(envBinaryPath, "")
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	rt, err := NewOrFallback(Options{
		Options: torrentstream.Options{
			CacheDir: filepath.Join(root, "cache", "torrent"),
			Config:   torrentstream.Config{ListenPort: 0},
		},
		ExeDir: filepath.Join(root, "empty-exe-dir"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = rt.Close() })

	info := rt.BackendInfo()
	assert.Equal(t, "anacrolix", info.Engine)
	assert.NotEmpty(t, info.FallbackReason)
	assert.Contains(t, info.FallbackReason, "not found")
}

func TestNewOrFallbackWhenHealthCheckFails(t *testing.T) {
	root := t.TempDir()
	badBin := filepath.Join(root, rqbitBinaryName())
	require.NoError(t, os.WriteFile(badBin, []byte("bad"), 0o755))

	prevHealth := checkBinaryVersion
	checkBinaryVersion = func(context.Context, string) error {
		return errors.New("rqbit health check failed: exit status 1")
	}
	t.Cleanup(func() { checkBinaryVersion = prevHealth })

	rt, err := NewOrFallback(Options{
		Options: torrentstream.Options{
			CacheDir: filepath.Join(root, "cache", "torrent"),
		},
		BinaryPath: badBin,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = rt.Close() })

	info := rt.BackendInfo()
	assert.Equal(t, "anacrolix", info.Engine)
	assert.Contains(t, info.FallbackReason, "health check failed")
}

func TestProcessManagerRetriesEADDRINUSEThreeTimes(t *testing.T) {
	root := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/torrents" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"torrents":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	srvPortStr := srv.URL[strings.LastIndexByte(srv.URL, ':')+1:]
	srvPort, err := strconv.Atoi(srvPortStr)
	require.NoError(t, err)

	pm := newProcessManager("/fake/rqbit", filepath.Join(root, "cache"), filepath.Join(root, "runtime"), nil, 2*time.Second, defaultProbeReady)

	var attempts atomic.Int32
	var seenArgs [][]string
	pm.allocPort = func() (int, error) {
		n := attempts.Load()
		if n < 2 {
			return 45000 + int(n), nil
		}
		return srvPort, nil
	}
	pm.startProc = func(_ context.Context, _ string, args []string) (*managedProc, error) {
		seenArgs = append(seenArgs, append([]string(nil), args...))
		n := attempts.Add(1)
		if n < 3 {
			return nil, errors.New("address already in use (EADDRINUSE)")
		}
		return &managedProc{
			pid:  12345,
			name: "rqbit",
			done: make(chan struct{}),
			stop: func() error { return nil },
		}, nil
	}

	baseURL, err := pm.ensureRunning(context.Background(), torrentstream.Config{
		PortForwarding:    false,
		ListenPort:        51413,
		PeerFilterRuleURL: "https://example.com/blocklist.gz",
	})
	require.NoError(t, err)
	assert.Equal(t, srv.URL, baseURL)
	assert.EqualValues(t, 3, attempts.Load())

	// Verify loopback-only HTTP API address & CLI flags.
	lastArgs := strings.Join(seenArgs[len(seenArgs)-1], " ")
	assert.Contains(t, lastArgs, "--http-api-listen-addr 127.0.0.1:")
	assert.NotContains(t, lastArgs, "0.0.0.0")
	assert.Contains(t, lastArgs, "--disable-dht-persistence")
	assert.Contains(t, lastArgs, "--peer-connect-timeout 6s")
	assert.Contains(t, lastArgs, "--peer-read-write-timeout 15s")
	assert.Contains(t, lastArgs, "--experimental-enable-utp-listen")
	assert.Contains(t, lastArgs, "-i 30s")
	assert.Contains(t, lastArgs, "--disable-upnp-port-forward")
	assert.Contains(t, lastArgs, "--listen-port 51413")
	assert.NotContains(t, lastArgs, "--blocklist-url")
	assert.Contains(t, lastArgs, "--disable-persistence")

	// PID file should exist while running and be removed on close.
	pidData, err := os.ReadFile(pm.pidFilePath())
	require.NoError(t, err)
	assert.Contains(t, string(pidData), "12345")
	require.NoError(t, pm.close())
	_, err = os.Stat(pm.pidFilePath())
	assert.True(t, os.IsNotExist(err))
}

func TestProcessManagerFailsAfterThreeBindFailures(t *testing.T) {
	root := t.TempDir()
	pm := newProcessManager("/fake/rqbit", filepath.Join(root, "cache"), filepath.Join(root, "runtime"), nil, time.Second, defaultProbeReady)

	var attempts atomic.Int32
	pm.allocPort = func() (int, error) { return 46000 + int(attempts.Load()), nil }
	pm.startProc = func(context.Context, string, []string) (*managedProc, error) {
		attempts.Add(1)
		return nil, errors.New("bind: address already in use")
	}

	_, err := pm.ensureRunning(context.Background(), torrentstream.Config{})
	require.Error(t, err)
	assert.EqualValues(t, 3, attempts.Load())
}

func TestBackendSetConfigAndRestartRequired(t *testing.T) {
	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(64*1024, 1)},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{ListenPort: 50000})

	// Idle sidecar not started yet: changing port does not require restart.
	restart, err := b.SetConfig(torrentstream.Config{ListenPort: 50001})
	require.NoError(t, err)
	assert.False(t, restart)
	assert.False(t, b.RestartRequired())

	// Start active session.
	_, err = b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet: "magnet:?xt=urn:btih:" + testInfohash,
	})
	require.NoError(t, err)

	// Tracker, PeerFilterRuleURL, and Seeding changes never require rqbit sidecar restart.
	restart, err = b.SetConfig(torrentstream.Config{
		ListenPort:        50001,
		Seeding:           true,
		PeerFilterRuleURL: "https://example.com/rules.txt",
		Trackers:          []string{"udp://tracker.example:1337/announce"},
	})
	require.NoError(t, err)
	assert.False(t, restart)
	assert.False(t, b.RestartRequired())

	// Port change while active requires restart and persists across checks.
	restart, err = b.SetConfig(torrentstream.Config{ListenPort: 50002})
	require.NoError(t, err)
	assert.True(t, restart)
	assert.True(t, b.RestartRequired())

	// Stopping active session and calling SetConfig with idle sidecar restarts lazily.
	b.Stop()
	restart, err = b.SetConfig(torrentstream.Config{ListenPort: 50003})
	require.NoError(t, err)
	assert.False(t, restart)
	assert.False(t, b.RestartRequired())
}

func TestBackendMergesSyncedTrackers(t *testing.T) {
	const cachedTracker = "udp://cached-sync.example:6969/announce"
	writeTrackerCache := func(t *testing.T, cacheDir string) {
		t.Helper()
		dir := filepath.Join(filepath.Dir(cacheDir), "torrent-trackers")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		payload := `{"fetchedAt":"` + time.Now().UTC().Format(time.RFC3339) + `","trackers":["` + cachedTracker + `"]}`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "best.json"), []byte(payload), 0o600))
	}

	t.Run("autoUpdateTrackers enabled", func(t *testing.T) {
		tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
			{path: "Show - 01.mkv", data: deterministicBytes(64*1024, 3)},
		})
		b, cacheDir, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{AutoUpdateTrackers: false})
		writeTrackerCache(t, cacheDir)

		// Recreate trackerSync over the pre-populated cache, then enable AutoUpdateTrackers.
		b.trackerSync = torrentstream.NewTrackerSyncer(b.rootCtx, filepath.Join(filepath.Dir(cacheDir), "torrent-trackers"))
		_, err := b.SetConfig(torrentstream.Config{AutoUpdateTrackers: true})
		require.NoError(t, err)

		_, err = b.Prepare(context.Background(), torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
			FileIndex: -1,
		})
		require.NoError(t, err)

		tw.mu.Lock()
		magnets := append([]string(nil), tw.addedMagnets...)
		tw.mu.Unlock()
		require.NotEmpty(t, magnets)
		assert.Contains(t, magnets[len(magnets)-1], "cached-sync.example")
	})

	t.Run("autoUpdateTrackers disabled", func(t *testing.T) {
		tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
			{path: "Show - 01.mkv", data: deterministicBytes(64*1024, 4)},
		})
		b, cacheDir, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{AutoUpdateTrackers: false})
		writeTrackerCache(t, cacheDir)
		b.trackerSync = torrentstream.NewTrackerSyncer(b.rootCtx, filepath.Join(filepath.Dir(cacheDir), "torrent-trackers"))

		_, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
			FileIndex: -1,
		})
		require.NoError(t, err)

		tw.mu.Lock()
		magnets := append([]string(nil), tw.addedMagnets...)
		tw.mu.Unlock()
		require.NotEmpty(t, magnets)
		assert.NotContains(t, magnets[len(magnets)-1], "cached-sync.example")
	})
}
