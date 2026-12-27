package androidsources

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/mobile"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

type apiEnvelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
}

func callAPI(t *testing.T, ep mobile.Endpoint, method, path string, body any) (int, apiEnvelope) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, ep.BaseURL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set(httpserver.TokenHeader, ep.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var env apiEnvelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("decode response (%d) %q: %v", resp.StatusCode, string(rawResp), err)
	}
	return resp.StatusCode, env
}

func TestAndroidSourcesIntegrationWithMobileCore(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")

	core := mobile.NewCore()
	ep, err := core.Start(mobile.Config{
		DataDir:        dataDir,
		CacheDir:       cacheDir,
		AnimegoBaseURL: "http://127.0.0.1:1",
		Version:        "0.9.0-android-test",
		MemoryLimitMiB: -1,
	})
	if err != nil {
		t.Fatalf("Core.Start failed: %v", err)
	}
	t.Cleanup(func() {
		if stopErr := core.Stop(); stopErr != nil {
			t.Errorf("Core.Stop cleanup failed: %v", stopErr)
		}
	})

	// 1. GET /api/settings includes torrent field with expected directories & enabled=true.
	status, setEnv := callAPI(t, ep, http.MethodGet, "/api/settings", nil)
	if status != http.StatusOK || !setEnv.Success {
		t.Fatalf("GET /api/settings failed: status=%d error=%q", status, setEnv.Error)
	}
	var settings map[string]any
	if err := json.Unmarshal(setEnv.Data, &settings); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	torrentCfg, ok := settings["torrent"].(map[string]any)
	if !ok {
		t.Fatalf("settings.torrent missing or wrong type: %#v", settings["torrent"])
	}
	if torrentCfg["enabled"] != true {
		t.Fatalf("settings.torrent.enabled = %v, want true", torrentCfg["enabled"])
	}
	if torrentCfg["cacheDir"] != filepath.Join(cacheDir, "torrent") {
		t.Fatalf("settings.torrent.cacheDir = %v, want %q", torrentCfg["cacheDir"], filepath.Join(cacheDir, "torrent"))
	}
	if torrentCfg["downloadDir"] != filepath.Join(dataDir, "downloads") {
		t.Fatalf("settings.torrent.downloadDir = %v, want %q", torrentCfg["downloadDir"], filepath.Join(dataDir, "downloads"))
	}
	if torrentCfg["downloadDirIsDefault"] != true {
		t.Fatalf("settings.torrent.downloadDirIsDefault = %v, want true", torrentCfg["downloadDirIsDefault"])
	}

	// 2. GET /api/sources returns rules dir under <DataDir>/rules.
	status, srcEnv := callAPI(t, ep, http.MethodGet, "/api/sources", nil)
	if status != http.StatusOK || !srcEnv.Success {
		t.Fatalf("GET /api/sources failed: status=%d error=%q", status, srcEnv.Error)
	}
	var sourcesData struct {
		Sources []any `json:"sources"`
		Rules   struct {
			Dir string `json:"dir"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(srcEnv.Data, &sourcesData); err != nil {
		t.Fatalf("decode /api/sources: %v", err)
	}
	if sourcesData.Rules.Dir != filepath.Join(dataDir, "rules") {
		t.Fatalf("rules.dir = %q, want %q", sourcesData.Rules.Dir, filepath.Join(dataDir, "rules"))
	}

	// 3. GET /api/source-plugin returns disabled status cleanly.
	status, pluginEnv := callAPI(t, ep, http.MethodGet, "/api/source-plugin", nil)
	if status != http.StatusOK || !pluginEnv.Success {
		t.Fatalf("GET /api/source-plugin failed: status=%d error=%q", status, pluginEnv.Error)
	}
	var pluginData struct {
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	if err := json.Unmarshal(pluginEnv.Data, &pluginData); err != nil {
		t.Fatalf("decode /api/source-plugin: %v", err)
	}
	if pluginData.Status.Phase != "disabled" {
		t.Fatalf("source-plugin phase = %q, want disabled", pluginData.Status.Phase)
	}

	// 4. GET /api/downloads returns default dir <DataDir>/downloads and empty list.
	status, dlEnv := callAPI(t, ep, http.MethodGet, "/api/downloads", nil)
	if status != http.StatusOK || !dlEnv.Success {
		t.Fatalf("GET /api/downloads failed: status=%d error=%q", status, dlEnv.Error)
	}
	var dlData struct {
		Downloads []any  `json:"downloads"`
		Dir       string `json:"dir"`
	}
	if err := json.Unmarshal(dlEnv.Data, &dlData); err != nil {
		t.Fatalf("decode /api/downloads: %v", err)
	}
	if dlData.Dir != filepath.Join(dataDir, "downloads") {
		t.Fatalf("downloads dir = %q, want %q", dlData.Dir, filepath.Join(dataDir, "downloads"))
	}

	// 5. GET /api/torrent/status returns idle phase.
	status, torEnv := callAPI(t, ep, http.MethodGet, "/api/torrent/status", nil)
	if status != http.StatusOK || !torEnv.Success {
		t.Fatalf("GET /api/torrent/status failed: status=%d error=%q", status, torEnv.Error)
	}
	var torStatus torrentstream.Status
	if err := json.Unmarshal(torEnv.Data, &torStatus); err != nil {
		t.Fatalf("decode /api/torrent/status: %v", err)
	}
	if torStatus.Phase != torrentstream.PhaseIdle {
		t.Fatalf("torrent status phase = %q, want idle", torStatus.Phase)
	}

	// 5b. GET /api/mobile/torrent/activity returns idle activity; POST /api/mobile/torrent/pause succeeds.
	status, actEnv := callAPI(t, ep, http.MethodGet, "/api/mobile/torrent/activity", nil)
	if status != http.StatusOK || !actEnv.Success {
		t.Fatalf("GET /api/mobile/torrent/activity failed: status=%d error=%q", status, actEnv.Error)
	}
	var act mobileTorrentActivity
	if err := json.Unmarshal(actEnv.Data, &act); err != nil {
		t.Fatalf("decode /api/mobile/torrent/activity: %v", err)
	}
	if act.StreamingActive || act.DownloadingActive || act.DownloadCount != 0 {
		t.Fatalf("expected idle torrent activity, got %+v", act)
	}
	status, pauseEnv := callAPI(t, ep, http.MethodPost, "/api/mobile/torrent/pause", map[string]any{})
	if status != http.StatusOK || !pauseEnv.Success {
		t.Fatalf("POST /api/mobile/torrent/pause failed: status=%d error=%q", status, pauseEnv.Error)
	}

	// 6. GET /api/search?q=frieren returns 200.
	status, searchEnv := callAPI(t, ep, http.MethodGet, "/api/search?q=frieren", nil)
	if status != http.StatusOK || !searchEnv.Success {
		t.Fatalf("GET /api/search failed: status=%d error=%q", status, searchEnv.Error)
	}

	// 7. Suspend -> Resume -> Stop lifecycle succeeds cleanly.
	if err := core.Suspend(); err != nil {
		t.Fatalf("Core.Suspend failed: %v", err)
	}
	epResumed, err := core.Resume()
	if err != nil {
		t.Fatalf("Core.Resume failed: %v", err)
	}
	status, torAfterResume := callAPI(t, epResumed, http.MethodGet, "/api/torrent/status", nil)
	if status != http.StatusOK || !torAfterResume.Success {
		t.Fatalf("GET /api/torrent/status after resume failed: status=%d", status)
	}
	if err := core.Stop(); err != nil {
		t.Fatalf("Core.Stop failed: %v", err)
	}
	if err := core.Stop(); err != nil {
		t.Fatalf("idempotent Core.Stop failed: %v", err)
	}
}

func TestAndroidSourcesDegradesGracefullyWhenTorrentInitFails(t *testing.T) {
	origEngine := newTorrentEngine
	newTorrentEngine = func(torrentstream.Options) (*torrentstream.Engine, error) {
		return nil, errors.New("simulated bt listen error")
	}
	t.Cleanup(func() { newTorrentEngine = origEngine })

	root := t.TempDir()
	core := mobile.NewCore()
	ep, err := core.Start(mobile.Config{
		DataDir:        filepath.Join(root, "data"),
		CacheDir:       filepath.Join(root, "cache"),
		AnimegoBaseURL: "http://127.0.0.1:1",
		Version:        "0.9.0-degraded",
		MemoryLimitMiB: -1,
	})
	if err != nil {
		t.Fatalf("Core.Start should succeed when torrent engine fails: %v", err)
	}
	t.Cleanup(func() { _ = core.Stop() })

	// Settings still contains torrent with enabled=false.
	status, setEnv := callAPI(t, ep, http.MethodGet, "/api/settings", nil)
	if status != http.StatusOK || !setEnv.Success {
		t.Fatalf("GET /api/settings failed: status=%d", status)
	}
	var settings map[string]any
	if err := json.Unmarshal(setEnv.Data, &settings); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	torrentCfg, ok := settings["torrent"].(map[string]any)
	if !ok || torrentCfg["enabled"] != false {
		t.Fatalf("expected settings.torrent.enabled=false, got %#v", settings["torrent"])
	}

	// Torrent and downloads endpoints return 503.
	if st, _ := callAPI(t, ep, http.MethodGet, "/api/torrent/status", nil); st != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/torrent/status = %d, want 503", st)
	}
	if st, _ := callAPI(t, ep, http.MethodGet, "/api/downloads", nil); st != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/downloads = %d, want 503", st)
	}

	// Core library, sources, source-plugin, search remain healthy.
	if st, env := callAPI(t, ep, http.MethodGet, "/api/library", nil); st != http.StatusOK || !env.Success {
		t.Fatalf("GET /api/library = %d, err=%q", st, env.Error)
	}
	if st, env := callAPI(t, ep, http.MethodGet, "/api/sources", nil); st != http.StatusOK || !env.Success {
		t.Fatalf("GET /api/sources = %d, err=%q", st, env.Error)
	}
	if st, env := callAPI(t, ep, http.MethodGet, "/api/source-plugin", nil); st != http.StatusOK || !env.Success {
		t.Fatalf("GET /api/source-plugin = %d, err=%q", st, env.Error)
	}
	if st, env := callAPI(t, ep, http.MethodGet, "/api/search?q=test", nil); st != http.StatusOK || !env.Success {
		t.Fatalf("GET /api/search = %d, err=%q", st, env.Error)
	}
}

func TestResolveBundledPlugin(t *testing.T) {
	root := t.TempDir()
	execPath := filepath.Join(root, "libnagare_source.so")
	repoDir := filepath.Join(root, "repo")
	schemaPath := filepath.Join(repoDir, "schema", "source-v1.schema.json")

	if err := os.WriteFile(execPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake executable: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(schemaPath), 0o755); err != nil {
		t.Fatalf("mkdir schema dir: %v", err)
	}
	if err := os.WriteFile(schemaPath, []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write schema: %v", err)
	}

	got, ok := resolveBundledPlugin(execPath, repoDir)
	if !ok {
		t.Fatalf("resolveBundledPlugin() = false, want true")
	}
	if got.Executable != execPath || got.Root != repoDir {
		t.Fatalf("got %+v, want exec=%q root=%q", got, execPath, repoDir)
	}

	if _, ok := resolveBundledPlugin("relative/libnagare_source.so", repoDir); ok {
		t.Fatalf("expected relative executable path to be rejected")
	}
	if _, ok := resolveBundledPlugin(repoDir, repoDir); ok {
		t.Fatalf("expected directory as executable to be rejected")
	}
	if _, ok := resolveBundledPlugin(execPath, filepath.Join(root, "missing-repo")); ok {
		t.Fatalf("expected repo without schema to be rejected")
	}
}

func TestRefreshStaleBundledExecutableOnUpgrade(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	bundledRoot := filepath.Join(root, "bundled-source", "repo")
	oldExec := filepath.Join(root, "old-native-lib", "libnagare_source.so")
	newExec := filepath.Join(root, "new-native-lib", "libnagare_source.so")
	if err := os.MkdirAll(filepath.Dir(newExec), 0o755); err != nil {
		t.Fatalf("mkdir new native lib: %v", err)
	}
	if err := os.WriteFile(newExec, []byte("bin"), 0o755); err != nil {
		t.Fatalf("write new exec: %v", err)
	}

	// Simulate state persisted from an older APK install whose nativeLibraryDir no longer exists.
	if err := st.SetSourcePluginConfig(store.SourcePluginConfig{
		Enabled:    true,
		Executable: oldExec,
		Root:       bundledRoot,
	}); err != nil {
		t.Fatalf("SetSourcePluginConfig: %v", err)
	}

	bundled, ok := resolveBundledPlugin(newExec, func() string {
		schema := filepath.Join(bundledRoot, "schema", "source-v1.schema.json")
		if err := os.MkdirAll(filepath.Dir(schema), 0o755); err != nil {
			t.Fatalf("mkdir schema: %v", err)
		}
		if err := os.WriteFile(schema, []byte(`{}`), 0o644); err != nil {
			t.Fatalf("write schema: %v", err)
		}
		return bundledRoot
	}())
	if !ok {
		t.Fatalf("resolveBundledPlugin failed")
	}

	refreshStaleBundledExecutable(st, bundled)
	if got := st.SourcePluginConfig().Executable; got != newExec {
		t.Fatalf("executable after upgrade refresh = %q, want %q", got, newExec)
	}

	// User-customized executable with a different basename must not be overwritten.
	customExec := filepath.Join(root, "custom", "my-source-bin")
	if err := st.SetSourcePluginConfig(store.SourcePluginConfig{
		Enabled:    true,
		Executable: customExec,
		Root:       bundledRoot,
	}); err != nil {
		t.Fatalf("SetSourcePluginConfig custom: %v", err)
	}
	refreshStaleBundledExecutable(st, bundled)
	if got := st.SourcePluginConfig().Executable; got != customExec {
		t.Fatalf("custom executable was overwritten: got %q, want %q", got, customExec)
	}
}

func TestManagedDownloadsSuspendAndResume(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	dlDir := filepath.Join(root, "downloads")
	if err := st.PutDownload(store.Download{
		ID:     "0123456789abcdef0123456789abcdef01234567",
		Magnet: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		Title:  "Test Anime",
		Root:   dlDir,
		State:  store.DownloadDownloading,
	}); err != nil {
		t.Fatalf("PutDownload: %v", err)
	}

	orig := newTorrentDownloader
	newTorrentDownloader = func(opts torrentstream.DownloaderOptions) *torrentstream.Downloader {
		// Force offline/no-network mode? NewDownloader doesn't hit network until Add/Resume,
		// and Resume only hits network if task is active; we want to verify managedDownloads
		// state transitions cleanly without external peers.
		return orig(opts)
	}
	t.Cleanup(func() { newTorrentDownloader = orig })

	md := newManagedDownloads(torrentstream.DownloaderOptions{
		Store: st,
		Root:  func() string { return dlDir },
	})
	t.Cleanup(func() { _ = md.Close() })

	active, count, title := md.ActiveSummary()
	if !active || count != 1 || title != "Test Anime" {
		t.Fatalf("initial ActiveSummary = (%v, %d, %q), want (true, 1, %q)", active, count, title, "Test Anime")
	}

	md.Suspend()
	active, count, _ = md.ActiveSummary()
	if active || count != 0 {
		t.Fatalf("after Suspend ActiveSummary = (%v, %d), want (false, 0)", active, count)
	}
	if list := md.List(); len(list) != 1 || list[0].State != store.DownloadDownloading {
		t.Fatalf("List while suspended = %+v, want 1 preserved downloading item", list)
	}

	md.Resume()
	active, count, _ = md.ActiveSummary()
	if !active || count != 1 {
		t.Fatalf("after Resume ActiveSummary = (%v, %d), want (true, 1)", active, count)
	}

	md.Suspend()
	removed, err := md.Remove("0123456789abcdef0123456789abcdef01234567")
	if err != nil || !removed {
		t.Fatalf("Remove while suspended = (%v, %v), want (true, nil)", removed, err)
	}
	if list := md.List(); len(list) != 0 {
		t.Fatalf("List after Remove = %+v, want empty", list)
	}
}

func TestManagedDownloadsConcurrentLifecycleNoRace(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	dlDir := filepath.Join(root, "downloads")
	const id1 = "0123456789abcdef0123456789abcdef01234567"
	const id2 = "fedcba9876543210fedcba9876543210fedcba98"
	for _, id := range []string{id1, id2} {
		if err := st.PutDownload(store.Download{
			ID:     id,
			Magnet: "magnet:?xt=urn:btih:" + id,
			Title:  "Concurrent Test " + id[:6],
			Root:   dlDir,
			State:  store.DownloadDownloading,
		}); err != nil {
			t.Fatalf("PutDownload(%s): %v", id, err)
		}
	}

	md := newManagedDownloads(torrentstream.DownloaderOptions{
		Store:    st,
		Root:     func() string { return dlDir },
		CacheDir: filepath.Join(root, "cache"),
	})
	t.Cleanup(func() { _ = md.Close() })

	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < 6; i++ {
				switch (worker + i) % 4 {
				case 0:
					md.Suspend()
				case 1:
					md.Resume()
				case 2:
					_, _, _ = md.ActiveSummary()
					_ = md.List()
				case 3:
					if i == 5 {
						_, _ = md.Remove(id2)
					} else {
						_, _ = md.Remove("nonexistent")
					}
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()

	if err := md.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if active, count, _ := md.ActiveSummary(); active || count != 0 {
		t.Fatalf("after Close ActiveSummary = (%v, %d), want (false, 0)", active, count)
	}
}

func TestMobileTorrentLifecycleRoutesHandleNilEngine(t *testing.T) {
	origNew := newTorrentEngine
	newTorrentEngine = func(torrentstream.Options) (*torrentstream.Engine, error) {
		return nil, errors.New("simulated engine init failure")
	}
	t.Cleanup(func() { newTorrentEngine = origNew })

	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mux := http.NewServeMux()
	err = installExtension(mobile.ExtraDeps{
		DataDir:        filepath.Join(root, "data"),
		CacheDir:       filepath.Join(root, "cache"),
		Version:        "test",
		Store:          st,
		RegisterRoutes: func(fn func(*http.ServeMux)) { fn(mux) },
	})
	if err != nil {
		t.Fatalf("installExtension: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/mobile/torrent/activity", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET activity status = %d, body = %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/mobile/torrent/pause", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST pause status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
