package mobile

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/nagare-project/nagare/internal/httpserver"
)

func parseCABI(t *testing.T, raw string) cabiResponse {
	t.Helper()
	var resp cabiResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("invalid C ABI JSON %q: %v", raw, err)
	}
	return resp
}

func TestCABIDispatchValidationErrors(t *testing.T) {
	resetDefaultCoreForTest()
	t.Cleanup(func() { resetDefaultCoreForTest() })

	// Empty config JSON.
	r := parseCABI(t, cabiDispatchStart(""))
	if r.OK || r.Error == "" {
		t.Fatalf("expected error on empty config JSON, got %+v", r)
	}

	// Malformed JSON.
	r = parseCABI(t, cabiDispatchStart("{not-json"))
	if r.OK || r.Error == "" {
		t.Fatalf("expected error on malformed JSON, got %+v", r)
	}

	// Missing required dataDir.
	r = parseCABI(t, cabiDispatchStart(`{"version":"1.0.0"}`))
	if r.OK || r.Error == "" {
		t.Fatalf("expected error on missing dataDir, got %+v", r)
	}

	// Resume before Start must fail cleanly.
	r = parseCABI(t, cabiDispatchResume())
	if r.OK || r.Error == "" {
		t.Fatalf("expected error on resume before start, got %+v", r)
	}
}

func TestCABIDispatchFullLifecycle(t *testing.T) {
	resetDefaultCoreForTest()
	t.Cleanup(func() { resetDefaultCoreForTest() })

	// Initial status: ok=true, running=false.
	st := parseCABI(t, cabiDispatchStatus())
	if !st.OK || st.Endpoint == nil || st.Endpoint.Running {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	root := t.TempDir()
	cfgRaw, err := json.Marshal(Config{
		DataDir:        filepath.Join(root, "data"),
		CacheDir:       filepath.Join(root, "cache"),
		AnimegoBaseURL: "http://127.0.0.1:1",
		Version:        "2.0.0-cabi",
		MemoryLimitMiB: -1,
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}

	// Start via C ABI dispatch.
	started := parseCABI(t, cabiDispatchStart(string(cfgRaw)))
	if !started.OK || started.Endpoint == nil || !started.Endpoint.Running || started.Endpoint.Port <= 0 || started.Endpoint.Token == "" {
		t.Fatalf("start failed: %+v", started)
	}

	// Verify live HTTP endpoint via health probe.
	req, _ := http.NewRequest(http.MethodGet, started.Endpoint.BaseURL+"/api/health", nil)
	req.Header.Set(httpserver.TokenHeader, started.Endpoint.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("health probe after cabi start: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", resp.StatusCode)
	}

	// Status reports running endpoint.
	st = parseCABI(t, cabiDispatchStatus())
	if !st.OK || st.Endpoint == nil || *st.Endpoint != *started.Endpoint {
		t.Fatalf("status mismatch: got %+v, want %+v", st, started)
	}

	// Suspend -> running=false.
	susp := parseCABI(t, cabiDispatchSuspend())
	if !susp.OK || susp.Endpoint == nil || susp.Endpoint.Running {
		t.Fatalf("suspend failed: %+v", susp)
	}

	// Resume -> running=true with active HTTP server.
	resumed := parseCABI(t, cabiDispatchResume())
	if !resumed.OK || resumed.Endpoint == nil || !resumed.Endpoint.Running || resumed.Endpoint.Port <= 0 {
		t.Fatalf("resume failed: %+v", resumed)
	}
	req2, _ := http.NewRequest(http.MethodGet, resumed.Endpoint.BaseURL+"/api/health", nil)
	req2.Header.Set(httpserver.TokenHeader, resumed.Endpoint.Token)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("health probe after cabi resume: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("resumed health status = %d, want 200", resp2.StatusCode)
	}

	// Stop -> running=false.
	stopped := parseCABI(t, cabiDispatchStop())
	if !stopped.OK || stopped.Endpoint == nil || stopped.Endpoint.Running {
		t.Fatalf("stop failed: %+v", stopped)
	}

	// Resume after stop -> ok=false.
	afterStop := parseCABI(t, cabiDispatchResume())
	if afterStop.OK || afterStop.Error == "" {
		t.Fatalf("expected resume after stop to fail, got %+v", afterStop)
	}
}
