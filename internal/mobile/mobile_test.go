package mobile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/store"
)

type apiEnvelope[T any] struct {
	Success bool   `json:"success"`
	Data    T      `json:"data"`
	Error   string `json:"error"`
}

func doJSON[T any](t *testing.T, ep Endpoint, method, path string, body any) (int, apiEnvelope[T]) {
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
	var env apiEnvelope[T]
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("decode response (%d) %q: %v", resp.StatusCode, string(rawResp), err)
	}
	return resp.StatusCode, env
}

func startTestCore(t *testing.T, upstreamURL string) (*Core, Endpoint, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	core := NewCore()
	ep, err := core.Start(Config{
		DataDir:        dataDir,
		CacheDir:       cacheDir,
		AnimegoBaseURL: upstreamURL,
		Version:        "1.2.3-test",
		MemoryLimitMiB: -1, // keep process memory limit unchanged under -race
	})
	if err != nil {
		t.Fatalf("Core.Start failed: %v", err)
	}
	t.Cleanup(func() {
		if err := core.Stop(); err != nil {
			t.Errorf("Core.Stop cleanup failed: %v", err)
		}
	})
	return core, ep, root
}

// writeTestVideo creates a sparse >=1MiB video file (library.ScanDir skips videos <1MiB)
// with the given header bytes at offset 0.
func writeTestVideo(t *testing.T, path string, header []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create video %s: %v", path, err)
	}
	defer f.Close()
	const minSize = (1 << 20) + 4096
	if err := f.Truncate(minSize); err != nil {
		t.Fatalf("truncate video %s: %v", path, err)
	}
	if len(header) > 0 {
		if _, err := f.WriteAt(header, 0); err != nil {
			t.Fatalf("write header %s: %v", path, err)
		}
	}
}

func addTestFolder(t *testing.T, ep Endpoint, dir string) {
	t.Helper()
	status, env := doJSON[map[string]any](t, ep, http.MethodPost, "/api/library/folders", map[string]string{
		"path": dir,
	})
	if status != http.StatusOK || !env.Success {
		t.Fatalf("add folder failed: status=%d error=%q", status, env.Error)
	}
}

func libraryFileIDs(t *testing.T, ep Endpoint) map[string]string {
	t.Helper()
	type viewItem struct {
		FileID   string `json:"fileId"`
		FileName string `json:"fileName"`
	}
	type viewGroup struct {
		Items []viewItem `json:"items"`
	}
	type viewCluster struct {
		Groups []viewGroup `json:"groups"`
	}
	type libView struct {
		Clusters []viewCluster `json:"clusters"`
	}
	status, env := doJSON[libView](t, ep, http.MethodGet, "/api/library", nil)
	if status != http.StatusOK || !env.Success {
		t.Fatalf("get library failed: status=%d error=%q", status, env.Error)
	}
	out := make(map[string]string)
	for _, c := range env.Data.Clusters {
		for _, g := range c.Groups {
			for _, it := range g.Items {
				out[it.FileName] = it.FileID
			}
		}
	}
	return out
}

func TestNormalizeConfigDefaultsAndMemoryLimit(t *testing.T) {
	if _, err := normalizeConfig(Config{}); err == nil {
		t.Fatalf("expected error when dataDir is empty")
	}

	norm, err := normalizeConfig(Config{DataDir: "/tmp/nagare-test-data"})
	if err != nil {
		t.Fatalf("normalizeConfig: %v", err)
	}
	if norm.MemoryLimitMiB != DefaultMemoryLimitMiB {
		t.Fatalf("MemoryLimitMiB = %d, want %d", norm.MemoryLimitMiB, DefaultMemoryLimitMiB)
	}
	if norm.AnimegoBaseURL != animego.DefaultBaseURL {
		t.Fatalf("AnimegoBaseURL = %q, want %q", norm.AnimegoBaseURL, animego.DefaultBaseURL)
	}
	if norm.CacheDir != filepath.Join("/tmp/nagare-test-data", "cache") {
		t.Fatalf("CacheDir = %q", norm.CacheDir)
	}

	// Verify Start applies debug.SetMemoryLimit when MemoryLimitMiB > 0, and restore afterwards.
	prevLimit := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(prevLimit)

	dir := t.TempDir()
	core := NewCore()
	defer func() { _ = core.Stop() }()
	if _, err := core.Start(Config{DataDir: dir, MemoryLimitMiB: 384}); err != nil {
		t.Fatalf("Start with MemoryLimitMiB=384 failed: %v", err)
	}
	gotLimit := debug.SetMemoryLimit(-1)
	wantLimit := int64(384) << 20
	if gotLimit != wantLimit {
		t.Fatalf("debug.SetMemoryLimit = %d, want %d", gotLimit, wantLimit)
	}
}

func TestLifecycleStartSuspendResumeStopAndAuthBoundaries(t *testing.T) {
	core, ep, _ := startTestCore(t, "http://127.0.0.1:1")

	if !ep.Running || ep.Port <= 0 || ep.Token == "" {
		t.Fatalf("unexpected initial endpoint: %+v", ep)
	}
	if ep.BaseURL != fmt.Sprintf("http://127.0.0.1:%d", ep.Port) {
		t.Fatalf("BaseURL = %q, port = %d", ep.BaseURL, ep.Port)
	}
	if st := core.Status(); st != ep {
		t.Fatalf("Status() = %+v, want %+v", st, ep)
	}

	// Health check with valid token succeeds.
	status, health := doJSON[map[string]string](t, ep, http.MethodGet, "/api/health", nil)
	if status != http.StatusOK || !health.Success || health.Data["status"] != "ok" || health.Data["version"] != "1.2.3-test" {
		t.Fatalf("health response unexpected: status=%d env=%+v", status, health)
	}

	// Missing token -> 401.
	resp, err := http.Get(ep.BaseURL + "/api/health")
	if err != nil {
		t.Fatalf("GET without token: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", resp.StatusCode)
	}

	// CSRF guard: POST with token only in query string (missing X-Nagare-Token header) -> 403.
	csrfReq, _ := http.NewRequest(http.MethodPost, ep.BaseURL+"/api/mobile/danmaku/visible?token="+ep.Token, strings.NewReader(`{"visible":true}`))
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil {
		t.Fatalf("CSRF test request: %v", err)
	}
	_, _ = io.Copy(io.Discard, csrfResp.Body)
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("CSRF missing header status = %d, want 403", csrfResp.StatusCode)
	}

	// Host allowlist guard: spoofed Host -> 403.
	hostReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/health", nil)
	hostReq.Host = "evil.example.com"
	hostReq.Header.Set(httpserver.TokenHeader, ep.Token)
	hostResp, err := http.DefaultClient.Do(hostReq)
	if err != nil {
		t.Fatalf("Host test request: %v", err)
	}
	_, _ = io.Copy(io.Discard, hostResp.Body)
	hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("spoofed Host status = %d, want 403", hostResp.StatusCode)
	}

	// Idempotent Start while running returns the same endpoint.
	epAgain, err := core.Start(Config{DataDir: t.TempDir()})
	if err != nil || epAgain != ep {
		t.Fatalf("idempotent Start = (%+v, %v), want (%+v, nil)", epAgain, err, ep)
	}

	// Suspend shuts down the active listener cleanly and is idempotent.
	if err := core.Suspend(); err != nil {
		t.Fatalf("Suspend failed: %v", err)
	}
	if st := core.Status(); st.Running || st.Port != 0 {
		t.Fatalf("Status after Suspend = %+v, want stopped", st)
	}
	if _, err := http.Get(ep.BaseURL + "/api/health"); err == nil {
		t.Fatalf("expected old listener to refuse connections after Suspend")
	}
	if err := core.Suspend(); err != nil {
		t.Fatalf("idempotent Suspend failed: %v", err)
	}

	// Resume re-opens HTTP listener on a loopback port and is idempotent.
	epResumed, err := core.Resume()
	if err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if !epResumed.Running || epResumed.Port <= 0 || epResumed.Token == "" {
		t.Fatalf("unexpected resumed endpoint: %+v", epResumed)
	}
	status, health = doJSON[map[string]string](t, epResumed, http.MethodGet, "/api/health", nil)
	if status != http.StatusOK || !health.Success {
		t.Fatalf("health after Resume failed: status=%d env=%+v", status, health)
	}
	epResumedAgain, err := core.Resume()
	if err != nil || epResumedAgain != epResumed {
		t.Fatalf("idempotent Resume = (%+v, %v), want (%+v, nil)", epResumedAgain, err, epResumed)
	}

	// Stop shuts everything down cleanly and is idempotent.
	if err := core.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if st := core.Status(); st.Running {
		t.Fatalf("Status after Stop still running: %+v", st)
	}
	if err := core.Stop(); err != nil {
		t.Fatalf("idempotent Stop failed: %v", err)
	}
	if _, err := core.Resume(); err == nil {
		t.Fatalf("expected Resume after Stop to return error")
	}
}

func TestLifecycleConcurrentStress(t *testing.T) {
	dir := t.TempDir()
	core := NewCore()
	cfg := Config{
		DataDir:        filepath.Join(dir, "data"),
		CacheDir:       filepath.Join(dir, "cache"),
		AnimegoBaseURL: "http://127.0.0.1:1",
		MemoryLimitMiB: -1,
	}
	if _, err := core.Start(cfg); err != nil {
		t.Fatalf("initial Start: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 6; j++ {
				_ = core.Status()
				switch (id + j) % 3 {
				case 0:
					_ = core.Suspend()
				case 1:
					_, _ = core.Resume()
				case 2:
					_, _ = core.Start(cfg)
				}
			}
		}(i)
	}
	wg.Wait()

	if err := core.Stop(); err != nil {
		t.Fatalf("final Stop: %v", err)
	}
	if core.Status().Running {
		t.Fatalf("expected core stopped after concurrent stress")
	}
}

func TestMobileDanmakuFullFlowAndZeroNetworkRerender(t *testing.T) {
	var matchCalls, commentsEp1Calls, commentsEp2Calls, searchCalls, episodesCalls atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/dandanplay/match":
			matchCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"matched": true,
				"source": "animeCache",
				"siteAnime": {
					"anilistId": 154587,
					"dandanAnimeId": 18001,
					"bgmId": 400602,
					"titleChinese": "葬送的芙莉莲",
					"episodes": 28
				},
				"episodeMap": {
					"1": {"dandanEpisodeId": 180010001, "title": "冒险的终点"},
					"2": {"dandanEpisodeId": 180010002, "title": "不必如此"}
				}
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/dandanplay/comments/180010001":
			commentsEp1Calls.Add(1)
			_, _ = w.Write([]byte(`{
				"count": 6,
				"comments": [
					{"cid": 1, "p": "1.5,1,16777215", "m": "开播打卡"},
					{"cid": 2, "p": "5.0,5,16711680", "m": "顶部弹幕"},
					{"cid": 3, "p": "12.0,4,65280", "m": "底部弹幕"},
					{"cid": 4, "p": "45.0,1,16777215", "m": "名场面来了"},
					{"cid": 5, "p": "120.0,1,16777215", "m": "ED神曲"},
					{"cid": 6, "p": "invalid", "m": "坏弹幕应该跳过"}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/dandanplay/comments/180010002":
			commentsEp2Calls.Add(1)
			_, _ = w.Write([]byte(`{
				"count": 2,
				"comments": [
					{"cid": 10, "p": "2.0,1,16777215", "m": "第二集弹幕A"},
					{"cid": 11, "p": "8.0,1,16777215", "m": "第二集弹幕B"}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/dandanplay/search":
			searchCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"results": [
					{"source": "animeCache", "title": "Sousou no Frieren", "titleChinese": "葬送的芙莉莲", "dandanAnimeId": 18001, "bgmId": 400602, "episodes": 28},
					{"source": "dandanplay", "title": "Frieren Mini", "dandanAnimeId": 18002, "bgmId": 0, "episodes": 11},
					{"source": "dandanplay", "title": "Invalid Zero ID", "dandanAnimeId": 0, "bgmId": 0, "episodes": 1}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/dandanplay/episodes/18001":
			episodesCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"dandanAnimeId": 18001,
				"bgmId": 400602,
				"title": "葬送的芙莉莲",
				"episodes": [
					{"dandanEpisodeId": 180010001, "title": "冒险的终点", "rawEpisodeNumber": "1", "number": 1},
					{"dandanEpisodeId": 180010002, "title": "不必如此", "rawEpisodeNumber": "2", "number": 2},
					{"dandanEpisodeId": 180019001, "title": "特别篇", "rawEpisodeNumber": "OVA1"}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	core, ep, root := startTestCore(t, upstream.URL)

	mediaDir := filepath.Join(root, "anime", "Frieren")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	ep1Name := "[ANi] Frieren - 01 [1080P].mkv"
	ep2Name := "[ANi] Frieren - 02 [1080P].mkv"
	writeTestVideo(t, filepath.Join(mediaDir, ep1Name), []byte("fake-mkv-ep1"))
	writeTestVideo(t, filepath.Join(mediaDir, ep2Name), []byte("fake-mkv-ep2"))
	addTestFolder(t, ep, filepath.Join(root, "anime"))
	files := libraryFileIDs(t, ep)
	ep1ID := files[ep1Name]
	if ep1ID == "" {
		t.Fatalf("missing ep1 fileId in %v", files)
	}

	// 1. Initial GET /api/mobile/danmaku triggers match + comments fetch + RenderPayload v1.
	status, dmResp := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodGet, "/api/mobile/danmaku?fileId="+url.QueryEscape(ep1ID), nil)
	if status != http.StatusOK || !dmResp.Success {
		t.Fatalf("GET danmaku failed: status=%d err=%q", status, dmResp.Error)
	}
	snap := dmResp.Data
	if !snap.HasTrack || !snap.Visible || snap.Count != 5 {
		t.Fatalf("unexpected snapshot flags/count: %+v", snap)
	}
	if snap.AnimeTitle != "葬送的芙莉莲" || snap.EpisodeID != 180010001 || snap.EpLabel != "第 1 集" {
		t.Fatalf("unexpected snapshot metadata: title=%q epId=%d label=%q", snap.AnimeTitle, snap.EpisodeID, snap.EpLabel)
	}
	if snap.Opacity != 75 || snap.Area != 0.75 || snap.FontSize != 50 || snap.ScrollDur != 11 {
		t.Fatalf("unexpected default style: %+v", snap)
	}
	if len(snap.Heatmap) != 48 {
		t.Fatalf("len(Heatmap) = %d, want 48", len(snap.Heatmap))
	}
	if len(snap.Episodes) != 2 || snap.AllLoaded {
		t.Fatalf("unexpected match episodes: len=%d allLoaded=%v", len(snap.Episodes), snap.AllLoaded)
	}
	if snap.Payload == nil {
		t.Fatalf("expected non-nil RenderPayload")
	}
	if snap.Payload.Version != danmaku.RenderPayloadVersion || snap.Payload.PlayResX != 1920 || snap.Payload.PlayResY != 1080 {
		t.Fatalf("unexpected payload header: %+v", snap.Payload)
	}
	if snap.Payload.Style.FontSize != 30 { // scale 50 -> 30px
		t.Fatalf("payload.Style.FontSize = %d, want 30", snap.Payload.Style.FontSize)
	}
	if len(snap.Payload.Events) != 5 {
		t.Fatalf("len(payload.Events) = %d, want 5", len(snap.Payload.Events))
	}
	if matchCalls.Load() != 1 || commentsEp1Calls.Load() != 1 {
		t.Fatalf("expected 1 match + 1 comments call, got match=%d comments=%d", matchCalls.Load(), commentsEp1Calls.Load())
	}

	// Second GET hits binding + memory comment cache (zero upstream network calls).
	status, dmResp2 := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodGet, "/api/mobile/danmaku?fileId="+url.QueryEscape(ep1ID), nil)
	if status != http.StatusOK || !dmResp2.Success || dmResp2.Data.Count != 5 {
		t.Fatalf("cached GET danmaku failed: status=%d", status)
	}
	if matchCalls.Load() != 1 || commentsEp1Calls.Load() != 1 {
		t.Fatalf("expected zero extra calls on cache hit, got match=%d comments=%d", matchCalls.Load(), commentsEp1Calls.Load())
	}

	// 2. POST /api/mobile/danmaku/style persists and re-renders with ZERO network calls.
	status, styleResp := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodPost, "/api/mobile/danmaku/style", map[string]any{
		"fileId":    ep1ID,
		"opacity":   90,
		"area":      0.5,
		"fontSize":  100,
		"scrollDur": 8.5,
	})
	if status != http.StatusOK || !styleResp.Success {
		t.Fatalf("POST style failed: status=%d err=%q", status, styleResp.Error)
	}
	if commentsEp1Calls.Load() != 1 {
		t.Fatalf("style update must not hit network, commentsCalls=%d", commentsEp1Calls.Load())
	}
	stSnap := styleResp.Data
	if stSnap.Opacity != 90 || stSnap.Area != 0.5 || stSnap.FontSize != 100 || stSnap.ScrollDur != 8.5 {
		t.Fatalf("updated style mismatch: %+v", stSnap)
	}
	if stSnap.Payload == nil || stSnap.Payload.Style.FontSize != 50 || stSnap.Payload.Style.Opacity != 0.9 || stSnap.Payload.Style.DisplayRatio != 0.5 || stSnap.Payload.Style.ScrollDuration != 8.5 {
		t.Fatalf("updated RenderPayload style mismatch: %+v", stSnap.Payload)
	}

	// Boundary clamping check (scale 0 -> 1 -> 10px, opacity 200 -> 100, area 0.01 -> 0.25, scrollDur 99 -> 24).
	status, clampResp := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodPost, "/api/mobile/danmaku/style", map[string]any{
		"fileId":    ep1ID,
		"opacity":   200,
		"area":      0.01,
		"fontSize":  0,
		"scrollDur": 99.0,
	})
	if status != http.StatusOK || !clampResp.Success {
		t.Fatalf("clamping style failed: status=%d", status)
	}
	if clampResp.Data.Opacity != 100 || clampResp.Data.Area != 0.25 || clampResp.Data.FontSize != 1 || clampResp.Data.ScrollDur != 24.0 {
		t.Fatalf("clamped values mismatch: %+v", clampResp.Data)
	}
	if clampResp.Data.Payload.Style.FontSize != 10 {
		t.Fatalf("scale=1 mapped fontSize = %d, want 10", clampResp.Data.Payload.Style.FontSize)
	}

	// 3. POST /api/mobile/danmaku/visible toggles visibility and persists DanmakuHidden.
	status, visResp := doJSON[map[string]bool](t, ep, http.MethodPost, "/api/mobile/danmaku/visible", map[string]any{
		"visible": false,
	})
	if status != http.StatusOK || !visResp.Success || visResp.Data["visible"] {
		t.Fatalf("POST visible=false failed: status=%d env=%+v", status, visResp)
	}
	if !core.store.PlayerConfig().DanmakuHidden {
		t.Fatalf("expected DanmakuHidden=true persisted in store")
	}

	// 4. POST /api/mobile/danmaku/reset clears Danmaku override with ZERO network calls.
	status, resetResp := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodPost, "/api/mobile/danmaku/reset", map[string]any{
		"fileId": ep1ID,
	})
	if status != http.StatusOK || !resetResp.Success {
		t.Fatalf("POST reset failed: status=%d err=%q", status, resetResp.Error)
	}
	if commentsEp1Calls.Load() != 1 {
		t.Fatalf("reset must not hit network, commentsCalls=%d", commentsEp1Calls.Load())
	}
	if resetResp.Data.Opacity != 75 || resetResp.Data.Area != 0.75 || resetResp.Data.FontSize != 50 || resetResp.Data.ScrollDur != 11 {
		t.Fatalf("reset style mismatch: %+v", resetResp.Data)
	}
	if resetResp.Data.Payload == nil || resetResp.Data.Payload.Style.FontSize != 30 {
		t.Fatalf("reset payload fontSize mismatch: %+v", resetResp.Data.Payload)
	}
	if core.store.PlayerConfig().Danmaku != nil {
		t.Fatalf("expected store.PlayerConfig().Danmaku == nil after reset")
	}

	// 5. GET /api/mobile/danmaku/search?q=...
	type searchEnvelope struct {
		Results []MobileDanmakuSearchItem `json:"results"`
	}
	status, sr := doJSON[searchEnvelope](t, ep, http.MethodGet, "/api/mobile/danmaku/search?q=Frieren", nil)
	if status != http.StatusOK || !sr.Success || len(sr.Data.Results) != 2 {
		t.Fatalf("GET danmaku search unexpected: status=%d env=%+v", status, sr)
	}
	if sr.Data.Results[0].Title != "葬送的芙莉莲" || sr.Data.Results[0].DandanAnimeID != 18001 || sr.Data.Results[0].BgmID != 400602 {
		t.Fatalf("unexpected search item[0]: %+v", sr.Data.Results[0])
	}
	if searchCalls.Load() != 1 {
		t.Fatalf("searchCalls = %d, want 1", searchCalls.Load())
	}

	// 6. GET /api/mobile/danmaku/episodes (with caching check).
	type episodesEnvelope struct {
		Episodes []MobileDanmakuEpisode `json:"episodes"`
	}
	status, er := doJSON[episodesEnvelope](t, ep, http.MethodGet, "/api/mobile/danmaku/episodes?dandanAnimeId=18001&bgmId=400602", nil)
	if status != http.StatusOK || !er.Success || len(er.Data.Episodes) != 3 {
		t.Fatalf("GET danmaku episodes unexpected: status=%d env=%+v", status, er)
	}
	if er.Data.Episodes[2].Num != "OVA1" || er.Data.Episodes[2].ID != 180019001 {
		t.Fatalf("unexpected OVA episode: %+v", er.Data.Episodes[2])
	}
	// Second call hits full-episodes cache.
	status, _ = doJSON[episodesEnvelope](t, ep, http.MethodGet, "/api/mobile/danmaku/episodes?dandanAnimeId=18001&bgmId=400602", nil)
	if status != http.StatusOK || episodesCalls.Load() != 1 {
		t.Fatalf("expected cached episodes call, status=%d calls=%d", status, episodesCalls.Load())
	}

	// Invalid episodes query returns 400.
	status, _ = doJSON[map[string]any](t, ep, http.MethodGet, "/api/mobile/danmaku/episodes", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400 when both IDs missing, got %d", status)
	}

	// 7. POST /api/mobile/danmaku/source switches episode comments while preserving AnilistID & Episode.
	status, srcResp := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodPost, "/api/mobile/danmaku/source", map[string]any{
		"fileId":        ep1ID,
		"episodeId":     180010002,
		"dandanAnimeId": 18001,
		"bgmId":         400602,
		"animeTitle":    "葬送的芙莉莲",
	})
	if status != http.StatusOK || !srcResp.Success {
		t.Fatalf("POST source failed: status=%d err=%q", status, srcResp.Error)
	}
	if commentsEp2Calls.Load() != 1 {
		t.Fatalf("commentsEp2Calls = %d, want 1", commentsEp2Calls.Load())
	}
	if srcResp.Data.Count != 2 || srcResp.Data.EpisodeID != 180010002 || !srcResp.Data.Visible || !srcResp.Data.AllLoaded {
		t.Fatalf("unexpected source switch snapshot: %+v", srcResp.Data)
	}
	// Verify AnilistID and Episode were NOT overwritten in store.Binding!
	b, ok := core.store.Binding(ep1ID)
	if !ok {
		t.Fatalf("binding missing after source switch")
	}
	if b.DandanEpisodeID != 180010002 || b.AnilistID != 154587 || b.Episode != 1 {
		t.Fatalf("binding integrity violated: %+v", b)
	}
}

func TestMobileProgressCompletionAndWatchSync(t *testing.T) {
	var subCalls, watchedCalls atomic.Int32
	watchedDone := make(chan struct{}, 1)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/anime/154587":
			_, _ = w.Write([]byte(`{"data": {"anilistId": 154587, "episodes": 28}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/anime/154587/episode-offset":
			_, _ = w.Write([]byte(`{"data": {"known": true, "offset": 0}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/subscriptions":
			if r.Header.Get("Authorization") != "Bearer test-access-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			subCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok": true}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/subscriptions/154587/episodes/1":
			if r.Header.Get("Authorization") != "Bearer test-access-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			watchedCalls.Add(1)
			select {
			case watchedDone <- struct{}{}:
			default:
			}
			_, _ = w.Write([]byte(`{"ok": true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	// Pre-seed a saved animego session in state.json to also verify session restoration on Start.
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	preStore, err := store.Open(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatalf("preStore open: %v", err)
	}
	if err := preStore.SetAnimegoSession(store.AnimegoSession{
		Email:         "user@example.com",
		AccessToken:   "test-access-token",
		RefreshCookie: "refresh=abc",
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	core := NewCore()
	ep, err := core.Start(Config{
		DataDir:        dataDir,
		CacheDir:       cacheDir,
		AnimegoBaseURL: upstream.URL,
		MemoryLimitMiB: -1,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = core.Stop() }()

	mediaDir := filepath.Join(root, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	ep1Name := "[ANi] Frieren - 01 [1080P].mkv"
	writeTestVideo(t, filepath.Join(mediaDir, ep1Name), []byte("video-ep1"))
	addTestFolder(t, ep, mediaDir)
	ep1ID := libraryFileIDs(t, ep)[ep1Name]
	if err := core.store.SetBinding(ep1ID, store.Binding{
		AnilistID:       154587,
		DandanEpisodeID: 180010001,
		Episode:         1,
		Title:           "葬送的芙莉莲",
	}); err != nil {
		t.Fatalf("SetBinding: %v", err)
	}

	// Reject invalid inputs.
	status, _ := doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", map[string]any{
		"fileId": "", "positionSec": 10, "durationSec": 100,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("empty fileId status = %d, want 400", status)
	}
	status, _ = doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", map[string]any{
		"fileId": ep1ID, "positionSec": -5, "durationSec": 100,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("negative positionSec status = %d, want 400", status)
	}
	status, _ = doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", map[string]any{
		"fileId": ep1ID, "positionSec": 10, "durationSec": -1,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("negative durationSec status = %d, want 400", status)
	}

	// Under 90% -> saved=true, completed=false, no watch sync.
	status, p1 := doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", MobileProgressRequest{
		FileID:      ep1ID,
		PositionSec: 600,
		DurationSec: 1400,
	})
	if status != http.StatusOK || !p1.Success || !p1.Data.Saved || p1.Data.Completed {
		t.Fatalf("partial progress response unexpected: status=%d env=%+v", status, p1)
	}
	if watchedCalls.Load() != 0 {
		t.Fatalf("watch sync should not trigger below 90%%")
	}

	// >= 90% -> saved=true, completed=true, triggers background watch sync.
	status, p2 := doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", MobileProgressRequest{
		FileID:      ep1ID,
		PositionSec: 1260, // exactly 90% of 1400
		DurationSec: 1400,
	})
	if status != http.StatusOK || !p2.Success || !p2.Data.Saved || !p2.Data.Completed {
		t.Fatalf("completed progress response unexpected: status=%d env=%+v", status, p2)
	}

	select {
	case <-watchedDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for background watch-progress sync")
	}
	if subCalls.Load() < 1 || watchedCalls.Load() != 1 {
		t.Fatalf("expected subscribe + markWatched calls, got sub=%d watched=%d", subCalls.Load(), watchedCalls.Load())
	}

	// Wait briefly for store.SetProgress(..., Synced=true) after MarkWatched returns.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if prog, ok := core.store.Progress(ep1ID); ok && prog.Synced {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	prog, ok := core.store.Progress(ep1ID)
	if !ok || !prog.Completed || !prog.Synced {
		t.Fatalf("expected persisted progress completed=true synced=true, got %+v (ok=%v)", prog, ok)
	}

	// Rewatching from early position preserves completed=true & synced=true.
	status, p3 := doJSON[MobileProgressResponse](t, ep, http.MethodPost, "/api/mobile/progress", MobileProgressRequest{
		FileID:      ep1ID,
		PositionSec: 30,
		DurationSec: 1400,
	})
	if status != http.StatusOK || !p3.Data.Completed {
		t.Fatalf("rewatch progress should preserve completed=true: %+v", p3)
	}
	progAfter, _ := core.store.Progress(ep1ID)
	if !progAfter.Completed || !progAfter.Synced {
		t.Fatalf("rewatch should preserve synced=true, got %+v", progAfter)
	}
}

func TestMobileEpisodesNav(t *testing.T) {
	_, ep, root := startTestCore(t, "http://127.0.0.1:1")

	mediaDir := filepath.Join(root, "anime")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	names := []string{
		"[ANi] Frieren - 01 [1080P].mkv",
		"[ANi] Frieren - 02 [1080P].mkv",
		"[ANi] Frieren - 04 [1080P].mkv",
		"[ANi] Frieren - OVA01 [1080P].mkv",
		"[ANi] Dandadan - 03 [1080P].mkv",
	}
	for _, name := range names {
		writeTestVideo(t, filepath.Join(mediaDir, name), []byte("data-"+name))
	}
	addTestFolder(t, ep, mediaDir)
	files := libraryFileIDs(t, ep)

	ep1 := files[names[0]]
	ep2 := files[names[1]]
	ep4 := files[names[2]]

	status, nav1 := doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav?fileId="+url.QueryEscape(ep1), nil)
	if status != http.StatusOK || !nav1.Success || nav1.Data.Prev != nil || nav1.Data.Next == nil || nav1.Data.Next.FileID != ep2 || nav1.Data.Next.Episode != 2 {
		t.Fatalf("nav(ep1) unexpected: status=%d env=%+v", status, nav1)
	}

	status, nav2 := doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav?fileId="+url.QueryEscape(ep2), nil)
	if status != http.StatusOK || !nav2.Success {
		t.Fatalf("nav(ep2) failed: status=%d", status)
	}
	if nav2.Data.Prev == nil || nav2.Data.Prev.FileID != ep1 || nav2.Data.Prev.Episode != 1 {
		t.Fatalf("nav(ep2).Prev unexpected: %+v", nav2.Data.Prev)
	}
	// Must skip Dandadan ep3 and Frieren OVA, jumping cleanly to Frieren ep4.
	if nav2.Data.Next == nil || nav2.Data.Next.FileID != ep4 || nav2.Data.Next.Episode != 4 {
		t.Fatalf("nav(ep2).Next unexpected: %+v", nav2.Data.Next)
	}
	if nav2.Data.Next.Path != filepath.Join(mediaDir, names[2]) {
		t.Fatalf("nav(ep2).Next.Path = %q", nav2.Data.Next.Path)
	}

	status, nav4 := doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav?fileId="+url.QueryEscape(ep4), nil)
	if status != http.StatusOK || nav4.Data.Prev == nil || nav4.Data.Prev.FileID != ep2 || nav4.Data.Next != nil {
		t.Fatalf("nav(ep4) unexpected: status=%d env=%+v", status, nav4)
	}

	// Missing fileId -> 400; unknown fileId -> 200 {prev: null, next: null}.
	status, _ = doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("missing fileId status = %d, want 400", status)
	}
	status, navUnknown := doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav?fileId=does-not-exist", nil)
	if status != http.StatusOK || navUnknown.Data.Prev != nil || navUnknown.Data.Next != nil {
		t.Fatalf("unknown fileId nav unexpected: status=%d env=%+v", status, navUnknown)
	}
}

func TestMobileMediaStreamingAndSecurityBoundaries(t *testing.T) {
	_, ep, root := startTestCore(t, "http://127.0.0.1:1")

	mediaDir := filepath.Join(root, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := "0123456789abcdefghijklmnopqrstuvwxyz"
	videoName := "[ANi] Sample - 01 [1080P].mkv"
	writeTestVideo(t, filepath.Join(mediaDir, videoName), []byte(payload))
	// Create a secret file outside the scanned media library to verify it cannot be read.
	secretPath := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	addTestFolder(t, ep, mediaDir)
	videoID := libraryFileIDs(t, ep)[videoName]

	// 1. Full GET stream with token header.
	req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(videoID), nil)
	req.Header.Set(httpserver.TokenHeader, ep.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET media: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.HasPrefix(body, []byte(payload)) {
		t.Fatalf("GET media = (%d, prefix=%q), want (200, prefix=%q)", resp.StatusCode, string(body[:min(len(body), 40)]), payload)
	}
	if resp.Header.Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("Content-Type = %q, want video/x-matroska", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", resp.Header.Get("X-Content-Type-Options"))
	}

	// 2. HTTP Range request (206 Partial Content).
	rangeReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(videoID), nil)
	rangeReq.Header.Set(httpserver.TokenHeader, ep.Token)
	rangeReq.Header.Set("Range", "bytes=4-11")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatalf("GET media Range: %v", err)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent || string(rangeBody) != "456789ab" {
		t.Fatalf("Range response = (%d, %q), want (206, %q)", rangeResp.StatusCode, string(rangeBody), "456789ab")
	}

	// 3. Reject unknown fileId, raw absolute paths, and path traversal payloads.
	for _, bad := range []string{
		"unknown-file-id",
		secretPath,
		"../../etc/passwd",
		"../secret.txt",
	} {
		badReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(bad), nil)
		badReq.Header.Set(httpserver.TokenHeader, ep.Token)
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil {
			t.Fatalf("bad fileId %q request: %v", bad, err)
		}
		_, _ = io.Copy(io.Discard, badResp.Body)
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusNotFound {
			t.Fatalf("fileId=%q status = %d, want 404", bad, badResp.StatusCode)
		}
	}

	// 4. Reject missing fileId (400) and missing token (401).
	noIDReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media", nil)
	noIDReq.Header.Set(httpserver.TokenHeader, ep.Token)
	noIDResp, _ := http.DefaultClient.Do(noIDReq)
	_, _ = io.Copy(io.Discard, noIDResp.Body)
	noIDResp.Body.Close()
	if noIDResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing fileId status = %d, want 400", noIDResp.StatusCode)
	}

	unauthResp, _ := http.Get(ep.BaseURL + "/api/mobile/media?fileId=" + url.QueryEscape(videoID))
	_, _ = io.Copy(io.Discard, unauthResp.Body)
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated media status = %d, want 401", unauthResp.StatusCode)
	}
}

func TestMobilePlayerAPIAndSettingsEndpoints(t *testing.T) {
	_, ep, root := startTestCore(t, "http://127.0.0.1:1")

	mediaDir := filepath.Join(root, "media")
	_ = os.MkdirAll(mediaDir, 0o755)
	name := "[ANi] TestShow - 01 [1080P].mkv"
	writeTestVideo(t, filepath.Join(mediaDir, name), []byte("abc"))
	addTestFolder(t, ep, mediaDir)
	fileID := libraryFileIDs(t, ep)[name]

	// POST /api/play returns mobile-handled result without spawning mpv.
	status, playEnv := doJSON[map[string]any](t, ep, http.MethodPost, "/api/play", map[string]string{"fileId": fileID})
	if status != http.StatusOK || !playEnv.Success || playEnv.Data["fileId"] != fileID {
		t.Fatalf("POST /api/play unexpected: status=%d env=%+v", status, playEnv)
	}

	// GET /api/player/status works cleanly.
	status, stEnv := doJSON[map[string]any](t, ep, http.MethodGet, "/api/player/status", nil)
	if status != http.StatusOK || !stEnv.Success {
		t.Fatalf("GET /api/player/status unexpected: status=%d env=%+v", status, stEnv)
	}

	// GET /api/settings reports mobile backgroundMode and active coverCache.
	status, setEnv := doJSON[map[string]any](t, ep, http.MethodGet, "/api/settings", nil)
	if status != http.StatusOK || !setEnv.Success {
		t.Fatalf("GET /api/settings unexpected: status=%d env=%+v", status, setEnv)
	}
	bg, _ := setEnv.Data["background"].(map[string]any)
	if bg["mode"] != "mobile" {
		t.Fatalf("background.mode = %v, want mobile", bg["mode"])
	}
	if setEnv.Data["coverCache"] == nil {
		t.Fatalf("expected non-nil coverCache in settings")
	}
}

func TestMobileResumeAndManualRescanRetryUnavailableIdentify(t *testing.T) {
	runCase := func(t *testing.T, trigger func(t *testing.T, core *Core, ep Endpoint) Endpoint) {
		var allowMatch atomic.Bool
		var matchCalls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/dandanplay/match" {
				http.NotFound(w, r)
				return
			}
			matchCalls.Add(1)
			if !allowMatch.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"upstream down"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"matched": true,
				"dandanAnimeId": 1001,
				"siteAnime": {
					"anilistId": 99901,
					"titleChinese": "重连测试番",
					"coverImageUrl": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx99901.jpg"
				},
				"episodeMap": {
					"1": {"dandanEpisodeId": 10010001, "title": "第一话"}
				}
			}`))
		}))
		defer upstream.Close()

		core, ep, root := startTestCore(t, upstream.URL)

		mediaDir := filepath.Join(root, "media")
		if err := os.MkdirAll(mediaDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		videoPath := filepath.Join(mediaDir, "[ANi] Reconnect Show - 01 [1080P].mkv")
		writeTestVideo(t, videoPath, []byte("reconnect-test-video"))
		settledTime := time.Now().Add(-5 * time.Minute)
		if err := os.Chtimes(videoPath, settledTime, settledTime); err != nil {
			t.Fatalf("chtimes: %v", err)
		}

		addTestFolder(t, ep, mediaDir)

		// Wait for the initial identify pass to fail and enter unavailable backoff.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			status, env := doJSON[struct {
				Identify *struct {
					Running bool   `json:"running"`
					Error   string `json:"error"`
				} `json:"identify"`
			}](t, ep, http.MethodGet, "/api/library", nil)
			if status == http.StatusOK && env.Success && env.Data.Identify != nil &&
				!env.Data.Identify.Running && env.Data.Identify.Error != "" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if matchCalls.Load() < 1 {
			t.Fatalf("expected at least 1 initial match attempt, got %d", matchCalls.Load())
		}

		// Bring upstream back and trigger recovery.
		allowMatch.Store(true)
		ep = trigger(t, core, ep)

		// Verify identify breaks out of the 5-minute backoff and binds the work immediately.
		matched := false
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			status, env := doJSON[struct {
				Clusters []struct {
					Matched *struct {
						AnilistID int `json:"anilistId"`
					} `json:"matched"`
				} `json:"clusters"`
			}](t, ep, http.MethodGet, "/api/library", nil)
			if status == http.StatusOK && env.Success {
				for _, cl := range env.Data.Clusters {
					if cl.Matched != nil && cl.Matched.AnilistID == 99901 {
						matched = true
						break
					}
				}
			}
			if matched {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !matched {
			t.Fatalf("expected identify to recover immediately from unavailable backoff (matchCalls=%d)", matchCalls.Load())
		}
	}

	t.Run("SuspendAndResume", func(t *testing.T) {
		runCase(t, func(t *testing.T, core *Core, _ Endpoint) Endpoint {
			if err := core.Suspend(); err != nil {
				t.Fatalf("Suspend failed: %v", err)
			}
			ep, err := core.Resume()
			if err != nil {
				t.Fatalf("Resume failed: %v", err)
			}
			return ep
		})
	})

	t.Run("ManualRescan", func(t *testing.T) {
		runCase(t, func(t *testing.T, _ *Core, ep Endpoint) Endpoint {
			status, env := doJSON[map[string]any](t, ep, http.MethodPost, "/api/library/rescan", map[string]any{})
			if status != http.StatusOK || !env.Success {
				t.Fatalf("POST /api/library/rescan failed: status=%d error=%q", status, env.Error)
			}
			return ep
		})
	})
}
