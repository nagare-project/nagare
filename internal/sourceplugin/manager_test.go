package sourceplugin

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func managerHelperConfig(t *testing.T) LaunchConfig {
	t.Helper()
	t.Setenv("NAGARE_SOURCEPLUGIN_MANAGER_HELPER", "1")
	executable, err := filepath.Abs(os.Args[0])
	require.NoError(t, err)
	return LaunchConfig{
		Executable: executable,
		Root:       t.TempDir(),
		Version:    "test",
		Arguments:  []string{"-test.run=^TestManagerHelperProcess$"},
	}
}

func hasWatchGoroutine() bool {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Contains(string(buf[:n]), "(*Manager).watch(")
		}
		buf = make([]byte, len(buf)*2)
	}
}

func TestManagerStopReapsPromptlyWithoutLeak(t *testing.T) {
	cfg := managerHelperConfig(t)
	manager := NewManager()
	t.Cleanup(manager.Stop)

	const cycles = 50
	for i := range cycles {
		require.NoError(t, manager.Start(cfg), "cycle %d start", i)
		require.Equal(t, "ready", manager.Status().Phase)

		manager.mu.RLock()
		done := manager.done
		manager.mu.RUnlock()
		require.NotNil(t, done)

		start := time.Now()
		manager.Stop()
		elapsed := time.Since(start)

		assert.Less(t, elapsed, shutdownTimeout/2, "cycle %d Stop() should not block until shutdownTimeout", i)
		select {
		case <-done:
		default:
			t.Fatalf("cycle %d Stop() returned before process exit was reaped", i)
		}
		assert.Equal(t, "stopped", manager.Status().Phase)
	}

	require.Eventually(t, func() bool {
		return !hasWatchGoroutine()
	}, 2*time.Second, 10*time.Millisecond, "watch goroutine should exit after Stop")
}

func TestManagerDetectsUnexpectedAndCleanChildExit(t *testing.T) {
	cases := []struct {
		name      string
		exitCode  int
		wantPhase string
		wantError string
	}{
		{
			name:      "unexpected non-zero exit",
			exitCode:  42,
			wantPhase: "failed",
			wantError: "source plugin exited unexpectedly",
		},
		{
			name:      "clean zero exit",
			exitCode:  0,
			wantPhase: "stopped",
			wantError: "source plugin exited",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := managerHelperConfig(t)
			manager := NewManager()
			t.Cleanup(manager.Stop)

			require.NoError(t, manager.Start(cfg))
			status := manager.Status()
			require.Equal(t, "ready", status.Phase)
			require.NotEmpty(t, status.URL)

			resp, err := http.Post(status.URL+"/exit?code="+strconv.Itoa(tc.exitCode), "", nil)
			if err == nil {
				_ = resp.Body.Close()
			}

			require.Eventually(t, func() bool {
				s := manager.Status()
				return s.Phase == tc.wantPhase && s.Error == tc.wantError
			}, 3*time.Second, 15*time.Millisecond)

			start := time.Now()
			manager.Stop()
			assert.Less(t, time.Since(start), shutdownTimeout/2)
			assert.Equal(t, "stopped", manager.Status().Phase)
		})
	}
}

func TestManagerConcurrentStartAndStop(t *testing.T) {
	cfg := managerHelperConfig(t)
	manager := NewManager()
	t.Cleanup(manager.Stop)

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 4 {
				_ = manager.Start(cfg)
				_ = manager.Status()
				manager.Stop()
			}
		}()
	}
	wg.Wait()

	manager.Stop()
	assert.Equal(t, "stopped", manager.Status().Phase)
	require.Eventually(t, func() bool {
		return !hasWatchGoroutine()
	}, 2*time.Second, 10*time.Millisecond, "watch goroutine should not leak after concurrent Start/Stop")
}

func TestManagerHelperProcess(t *testing.T) {
	if os.Getenv("NAGARE_SOURCEPLUGIN_MANAGER_HELPER") != "1" {
		return
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/manifest", func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, Manifest{
			ID:                   "org.example.helper",
			Name:                 "Helper",
			Version:              "1",
			ProtocolVersions:     []int{1},
			SourceSchemaVersions: []int{1},
		})
	})
	mux.HandleFunc("POST /exit", func(w http.ResponseWriter, r *http.Request) {
		code, _ := strconv.Atoi(r.URL.Query().Get("code"))
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go func() {
			time.Sleep(10 * time.Millisecond)
			os.Exit(code)
		}()
	})
	_ = json.NewEncoder(os.Stdout).Encode(ReadyEvent{
		Event:    "ready",
		Protocol: LaunchProtocol,
		URL:      "http://" + listener.Addr().String(),
	})
	if err := http.Serve(listener, mux); err != nil {
		os.Exit(3)
	}
}
