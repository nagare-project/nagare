package mobile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/player"
)

type fakeStreamSource struct {
	item     library.Item
	path     string
	headers  map[string]string
	probeErr error

	closed atomic.Int32
}

func (s *fakeStreamSource) Item() library.Item { return s.item }
func (s *fakeStreamSource) Probe(context.Context) error {
	return s.probeErr
}
func (s *fakeStreamSource) MPVPath() string                { return s.path }
func (s *fakeStreamSource) HTTPHeaders() map[string]string { return cloneStringMap(s.headers) }
func (s *fakeStreamSource) Hash16M(context.Context) (string, error) {
	return "", player.ErrNoFingerprint
}
func (s *fakeStreamSource) Close() error {
	s.closed.Add(1)
	return nil
}

func TestMobileExtensionsLifecycleAndHooks(t *testing.T) {
	resetExtensionsForTest()
	t.Cleanup(resetExtensionsForTest)

	var (
		initCount       atomic.Int32
		stopCount       atomic.Int32
		suspendCount    atomic.Int32
		resumeCount     atomic.Int32
		sessionEndCount atomic.Int32
		capturedBase    func() string
		gotDepsVersion  string
	)

	RegisterExtension(nil)
	RegisterExtension(func(deps ExtraDeps) error {
		initCount.Add(1)
		gotDepsVersion = deps.Version
		capturedBase = deps.StreamBase

		if deps.Store == nil || deps.Player == nil || deps.APIHandler == nil || deps.Lib == nil {
			return errors.New("missing core dependency")
		}
		deps.RegisterRoutes(func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/ext/ping", func(w http.ResponseWriter, _ *http.Request) {
				httpserver.WriteJSON(w, http.StatusOK, map[string]any{
					"streamBase": deps.StreamBase(),
				})
			})
		})
		deps.RegisterTorrentSettings(func() map[string]any {
			return map[string]any{"enabled": true, "source": "test-ext"}
		})
		deps.RegisterStreamHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("stream:" + r.URL.Path))
		}))
		deps.RegisterOnStop(func() { stopCount.Add(1) })
		deps.RegisterOnSuspend(func() { suspendCount.Add(1) })
		deps.RegisterOnResume(func() { resumeCount.Add(1) })
		deps.RegisterOnSessionEnd(func() { sessionEndCount.Add(1) })
		return nil
	})
	RegisterExtension(func(ExtraDeps) error {
		// Extension failure must not abort Core.Start.
		return errors.New("optional extension failed")
	})

	root := t.TempDir()
	core := NewCore()
	ep, err := core.Start(Config{
		DataDir:        filepath.Join(root, "data"),
		CacheDir:       filepath.Join(root, "cache"),
		AnimegoBaseURL: "http://127.0.0.1:1",
		Version:        "9.9.9-ext",
		MemoryLimitMiB: -1,
	})
	if err != nil {
		t.Fatalf("Core.Start failed: %v", err)
	}
	if initCount.Load() != 1 || gotDepsVersion != "9.9.9-ext" {
		t.Fatalf("extension init not invoked properly: count=%d version=%q", initCount.Load(), gotDepsVersion)
	}

	// Extra route & live StreamBase.
	status, pingEnv := doJSON[map[string]string](t, ep, http.MethodGet, "/api/ext/ping", nil)
	if status != http.StatusOK || !pingEnv.Success || !strings.HasPrefix(pingEnv.Data["streamBase"], ep.BaseURL+"/stream/") {
		t.Fatalf("GET /api/ext/ping unexpected: status=%d env=%+v", status, pingEnv)
	}

	// StreamHandler registered via capability URL.
	streamResp, err := http.Get(capturedBase() + "/t/abc/0")
	if err != nil {
		t.Fatalf("GET stream handler: %v", err)
	}
	streamBody, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusOK || string(streamBody) != "stream:/t/abc/0" {
		t.Fatalf("stream handler unexpected: status=%d body=%q", streamResp.StatusCode, string(streamBody))
	}

	// TorrentSettings injected into GET /api/settings.
	status, setEnv := doJSON[map[string]any](t, ep, http.MethodGet, "/api/settings", nil)
	if status != http.StatusOK || !setEnv.Success {
		t.Fatalf("GET /api/settings failed: status=%d", status)
	}
	torrentObj, ok := setEnv.Data["torrent"].(map[string]any)
	if !ok || torrentObj["enabled"] != true || torrentObj["source"] != "test-ext" {
		t.Fatalf("settings.torrent = %#v", setEnv.Data["torrent"])
	}

	// Suspend -> clears streamBase and calls onSuspend.
	if err := core.Suspend(); err != nil {
		t.Fatalf("Suspend failed: %v", err)
	}
	if suspendCount.Load() != 1 {
		t.Fatalf("suspendCount = %d, want 1", suspendCount.Load())
	}
	if capturedBase() != "" {
		t.Fatalf("expected empty streamBase when suspended, got %q", capturedBase())
	}

	// Resume -> calls onResume and restores streamBase & stream handler.
	ep2, err := core.Resume()
	if err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if resumeCount.Load() != 1 {
		t.Fatalf("resumeCount = %d, want 1", resumeCount.Load())
	}
	if !strings.HasPrefix(capturedBase(), ep2.BaseURL+"/stream/") {
		t.Fatalf("streamBase after resume = %q, want prefix %q", capturedBase(), ep2.BaseURL+"/stream/")
	}

	// Stop -> calls onStop & cleans up active stream.
	if err := core.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if stopCount.Load() != 1 {
		t.Fatalf("stopCount = %d, want 1", stopCount.Load())
	}
	if sessionEndCount.Load() != 0 {
		t.Fatalf("sessionEndCount should be 0 when no stream was active, got %d", sessionEndCount.Load())
	}
}

func TestMobileMediaProxyRangeHeadersLifecycleAndCancel(t *testing.T) {
	resetExtensionsForTest()
	t.Cleanup(resetExtensionsForTest)

	// Ensure own torrent loopback stream bypasses any configured HTTP proxy,
	// while remote streams use remoteStreamDialContext cleanly.
	origProxy := streamProxyFunc
	streamProxyFunc = func(*http.Request) (*url.URL, error) {
		return url.Parse("http://127.0.0.1:9")
	}
	t.Cleanup(func() { streamProxyFunc = origProxy })

	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	var lastReqHeaders http.Header
	var headerMu sync.Mutex

	var (
		sessionEnds  atomic.Int32
		capturedBase func() string
	)
	RegisterExtension(func(deps ExtraDeps) error {
		capturedBase = deps.StreamBase
		deps.RegisterOnSessionEnd(func() { sessionEnds.Add(1) })
		deps.RegisterStreamHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			headerMu.Lock()
			lastReqHeaders = r.Header.Clone()
			headerMu.Unlock()
			w.Header().Set("Content-Type", "video/x-matroska")
			w.Header().Set("Accept-Ranges", "bytes")
			http.ServeContent(w, r, "ep1.mkv", time.Time{}, bytes.NewReader(payload))
		}))
		return nil
	})

	core, ep, _ := startTestCore(t, "http://127.0.0.1:1")

	src1 := &fakeStreamSource{
		item: library.Item{
			FileID:   "torrent:abc:0",
			FileName: "[ANi] Sample - 01.mkv",
			Size:     int64(len(payload)),
		},
		path: capturedBase() + "/t/abc/0",
		headers: map[string]string{
			"Referer":    "https://cdn.example.test/watch",
			"User-Agent": "CustomMobileAgent/1.0",
			"Connection": "keep-alive", // hop-by-hop must be stripped
		},
	}

	res1, err := core.player.Play(context.Background(), src1, "")
	if err != nil {
		t.Fatalf("Play(src1) failed: %v", err)
	}
	if res1.FileID != src1.item.FileID || res1.PlaybackID == "" {
		t.Fatalf("unexpected PlayResult: %+v", res1)
	}

	// 1. Full GET + header forwarding + token non-leakage.
	req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src1.item.FileID), nil)
	req.Header.Set(httpserver.TokenHeader, ep.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET active stream: %v", err)
	}
	gotBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(gotBody, payload) {
		t.Fatalf("GET stream = (%d, %q), want (200, %q)", resp.StatusCode, string(gotBody), string(payload))
	}
	if resp.Header.Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges = %q", resp.Header.Get("Accept-Ranges"))
	}
	if resp.Header.Get("Content-Length") != fmt.Sprintf("%d", len(payload)) {
		t.Fatalf("Content-Length = %q", resp.Header.Get("Content-Length"))
	}
	headerMu.Lock()
	gotUpstreamHeaders := lastReqHeaders
	headerMu.Unlock()
	if gotUpstreamHeaders.Get("Referer") != "https://cdn.example.test/watch" {
		t.Fatalf("upstream Referer = %q", gotUpstreamHeaders.Get("Referer"))
	}
	if gotUpstreamHeaders.Get("User-Agent") != "CustomMobileAgent/1.0" {
		t.Fatalf("upstream User-Agent = %q", gotUpstreamHeaders.Get("User-Agent"))
	}
	if gotUpstreamHeaders.Get(httpserver.TokenHeader) != "" {
		t.Fatalf("X-Nagare-Token leaked to upstream!")
	}

	// 2. Range request (206 Partial Content).
	rangeReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src1.item.FileID), nil)
	rangeReq.Header.Set(httpserver.TokenHeader, ep.Token)
	rangeReq.Header.Set("Range", "bytes=10-19")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatalf("GET Range: %v", err)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent || string(rangeBody) != "ABCDEFGHIJ" {
		t.Fatalf("Range = (%d, %q), want (206, %q)", rangeResp.StatusCode, string(rangeBody), "ABCDEFGHIJ")
	}
	if wantCR := fmt.Sprintf("bytes 10-19/%d", len(payload)); rangeResp.Header.Get("Content-Range") != wantCR {
		t.Fatalf("Content-Range = %q, want %q", rangeResp.Header.Get("Content-Range"), wantCR)
	}

	// 3. HEAD request.
	headReq, _ := http.NewRequest(http.MethodHead, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src1.item.FileID), nil)
	headReq.Header.Set(httpserver.TokenHeader, ep.Token)
	headResp, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD = (%d, len=%d)", headResp.StatusCode, len(headBody))
	}

	// 4. Replace active stream with remote src2 -> old src1 is closed & 404, onSessionEnd fires.
	payload2 := []byte("second-stream-content")
	upstream2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "ep2.mp4", time.Time{}, bytes.NewReader(payload2))
	}))
	defer upstream2.Close()

	origDial := remoteStreamDialContext
	var activeTargetMu sync.RWMutex
	activeTarget := strings.TrimPrefix(upstream2.URL, "http://")
	remoteStreamDialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		activeTargetMu.RLock()
		addr := activeTarget
		activeTargetMu.RUnlock()
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	streamProxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(func() { remoteStreamDialContext = origDial })

	src2 := &fakeStreamSource{
		item: library.Item{FileID: "remote|second", FileName: "ep2.mp4"},
		path: "http://cdn.example.test/ep2.mp4",
	}
	if _, err := core.player.Play(context.Background(), src2, ""); err != nil {
		t.Fatalf("Play(src2) failed: %v", err)
	}
	if src1.closed.Load() != 1 || sessionEnds.Load() != 1 {
		t.Fatalf("replacing stream did not close old session: closed=%d ends=%d", src1.closed.Load(), sessionEnds.Load())
	}

	oldReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src1.item.FileID), nil)
	oldReq.Header.Set(httpserver.TokenHeader, ep.Token)
	oldResp, _ := http.DefaultClient.Do(oldReq)
	_, _ = io.Copy(io.Discard, oldResp.Body)
	oldResp.Body.Close()
	if oldResp.StatusCode != http.StatusNotFound {
		t.Fatalf("replaced fileId status = %d, want 404", oldResp.StatusCode)
	}

	// 5. Context cancellation aborts in-flight upstream stream.
	upstreamCanceled := make(chan struct{})
	slowUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("chunk"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
		close(upstreamCanceled)
	}))
	defer slowUpstream.Close()

	activeTargetMu.Lock()
	activeTarget = strings.TrimPrefix(slowUpstream.URL, "http://")
	activeTargetMu.Unlock()

	src3 := &fakeStreamSource{
		item: library.Item{FileID: "remote|slow", FileName: "slow.mp4"},
		path: "http://cdn.example.test/slow.mp4",
	}
	if _, err := core.player.Play(context.Background(), src3, ""); err != nil {
		t.Fatalf("Play(src3) failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	slowReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src3.item.FileID), nil)
	slowReq.Header.Set(httpserver.TokenHeader, ep.Token)
	slowResp, err := http.DefaultClient.Do(slowReq)
	if err != nil {
		t.Fatalf("GET slow stream: %v", err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(slowResp.Body, buf); err != nil {
		t.Fatalf("read initial chunk: %v", err)
	}
	cancel()
	slowResp.Body.Close()
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream request was not canceled when client aborted")
	}

	// 6. Stop clears active stream -> 404 + Close + onSessionEnd.
	core.player.Stop()
	if src3.closed.Load() != 1 || sessionEnds.Load() != 3 {
		t.Fatalf("Stop did not clean up src3: closed=%d ends=%d", src3.closed.Load(), sessionEnds.Load())
	}
	afterStopReq, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src3.item.FileID), nil)
	afterStopReq.Header.Set(httpserver.TokenHeader, ep.Token)
	afterStopResp, _ := http.DefaultClient.Do(afterStopReq)
	_, _ = io.Copy(io.Discard, afterStopResp.Body)
	afterStopResp.Body.Close()
	if afterStopResp.StatusCode != http.StatusNotFound {
		t.Fatalf("after Stop status = %d, want 404", afterStopResp.StatusCode)
	}

	// 7. Core.Stop automatically cleans up any active stream.
	closedBefore := src2.closed.Load()
	if _, err := core.player.Play(context.Background(), src2, ""); err != nil {
		t.Fatalf("Play(src2) before Core.Stop: %v", err)
	}
	if err := core.Stop(); err != nil {
		t.Fatalf("Core.Stop failed: %v", err)
	}
	if src2.closed.Load() != closedBefore+1 {
		t.Fatalf("Core.Stop did not close active stream src2: got %d, want %d", src2.closed.Load(), closedBefore+1)
	}
}

func TestMobileMediaProxySecurityBoundariesAndSSRF(t *testing.T) {
	resetExtensionsForTest()
	t.Cleanup(resetExtensionsForTest)

	var capturedBase func() string
	RegisterExtension(func(deps ExtraDeps) error {
		capturedBase = deps.StreamBase
		deps.RegisterStreamHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("local-stream"))
		}))
		return nil
	})

	core, ep, _ := startTestCore(t, "http://127.0.0.1:1")

	var loopbackHits atomic.Int32
	loopbackSecret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		loopbackHits.Add(1)
		_, _ = w.Write([]byte("internal-secret"))
	}))
	defer loopbackSecret.Close()

	// Reject disallowed schemes, userinfo, private IPs, arbitrary loopback URLs, and path traversal.
	for _, badURL := range []string{
		"file:///etc/passwd",
		"ftp://cdn.example.test/video.mkv",
		"http://user:pass@cdn.example.test/video.mkv",
		"http://10.0.0.1/internal.mkv",
		"http://192.168.1.10/internal.mkv",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/cgnat.mkv",
		"http://intranet/video.mkv",
		"http://2130706433/video.mkv",
		loopbackSecret.URL + "/secret",
		strings.Replace(loopbackSecret.URL, "127.0.0.1", "localhost", 1) + "/secret",
		capturedBase() + "/../api/settings",
	} {
		src := &fakeStreamSource{
			item: library.Item{FileID: "bad|" + badURL, FileName: "bad.mkv"},
			path: badURL,
		}
		if _, err := core.player.Play(context.Background(), src, ""); err != nil {
			t.Fatalf("Play(%s): %v", badURL, err)
		}
		req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src.item.FileID), nil)
		req.Header.Set(httpserver.TokenHeader, ep.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET(%s): %v", badURL, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("badURL=%q status = %d, want 502", badURL, resp.StatusCode)
		}
	}

	// Untrusted remoteSource (source-plugin candidate) targeting loopback or even our own streamBase must be rejected.
	for _, remoteLoopbackURL := range []string{
		loopbackSecret.URL + "/secret",
		strings.Replace(loopbackSecret.URL, "127.0.0.1", "localhost", 1) + "/secret",
		capturedBase() + "/t/abc/0",
	} {
		remoteSrc := player.NewRemoteSource(player.RemoteSourceOptions{
			CandidateID: "ssrf-" + remoteLoopbackURL,
			SourceID:    "evil-plugin",
			URL:         remoteLoopbackURL,
			Title:       "Evil",
			Episode:     1,
		})
		pr, err := core.player.Play(context.Background(), remoteSrc, "")
		if err != nil {
			t.Fatalf("Play remoteSource(%s): %v", remoteLoopbackURL, err)
		}
		req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(pr.FileID), nil)
		req.Header.Set(httpserver.TokenHeader, ep.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET remoteSource(%s): %v", remoteLoopbackURL, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("remoteSource loopback=%q status = %d, want 502", remoteLoopbackURL, resp.StatusCode)
		}
	}
	if loopbackHits.Load() != 0 {
		t.Fatalf("loopback secret server was unexpectedly hit %d times", loopbackHits.Load())
	}

	// Remote stream redirecting to loopback / private IP must be blocked.
	for _, redirTarget := range []string{
		"http://127.0.0.1:9999/secret",
		"http://localhost:9999/secret",
		"http://[::1]:9999/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"http://192.168.0.1/router",
	} {
		var targetReached atomic.Bool
		remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/secret" {
				targetReached.Store(true)
			}
			http.Redirect(w, r, redirTarget, http.StatusFound)
		}))

		origDial := remoteStreamDialContext
		origProxy := streamProxyFunc
		remoteStreamDialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(remoteSrv.URL, "http://"))
		}
		streamProxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }

		src := &fakeStreamSource{
			item: library.Item{FileID: "remote|redir", FileName: "video.mp4"},
			path: "http://cdn.example.test/video.mp4",
		}
		_, err := core.player.Play(context.Background(), src, "")
		if err != nil {
			remoteStreamDialContext = origDial
			streamProxyFunc = origProxy
			remoteSrv.Close()
			t.Fatalf("Play redirect source: %v", err)
		}
		req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(src.item.FileID), nil)
		req.Header.Set(httpserver.TokenHeader, ep.Token)
		resp, err := http.DefaultClient.Do(req)
		remoteStreamDialContext = origDial
		streamProxyFunc = origProxy
		remoteSrv.Close()
		if err != nil {
			t.Fatalf("GET redirect test: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("redirect to %q status = %d, want 502", redirTarget, resp.StatusCode)
		}
		if targetReached.Load() {
			t.Fatalf("redirect target %q was unexpectedly dialed", redirTarget)
		}
	}

	// Verify real guardedStreamDial blocks private/loopback/CGNAT/IPv4-mapped IPv6 literals.
	for _, blockedAddr := range []string{
		"127.0.0.1:80",
		"[::1]:80",
		"10.0.0.1:80",
		"172.16.0.1:80",
		"192.168.1.1:80",
		"169.254.169.254:80",
		"100.64.0.1:80",
		"[::ffff:127.0.0.1]:80",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		conn, err := guardedStreamDial(ctx, "tcp", blockedAddr)
		cancel()
		if err == nil {
			conn.Close()
			t.Fatalf("guardedStreamDial(%s) succeeded, expected rejection", blockedAddr)
		}
	}
}

func TestMobileMediaProxyConcurrentStress(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 64)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "race.mp4", time.Time{}, bytes.NewReader(payload))
	}))
	defer upstream.Close()

	origDial := remoteStreamDialContext
	origProxy := streamProxyFunc
	remoteStreamDialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(upstream.URL, "http://"))
	}
	streamProxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(func() {
		remoteStreamDialContext = origDial
		streamProxyFunc = origProxy
	})

	core, ep, _ := startTestCore(t, "http://127.0.0.1:1")

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				fid := fmt.Sprintf("remote|race-%d-%d", id, i)
				src := &fakeStreamSource{
					item: library.Item{FileID: fid, FileName: "race.mp4"},
					path: "http://cdn.example.test/race.mp4",
				}
				_, _ = core.player.Play(context.Background(), src, "")

				req, _ := http.NewRequest(http.MethodGet, ep.BaseURL+"/api/mobile/media?fileId="+url.QueryEscape(fid), nil)
				req.Header.Set(httpserver.TokenHeader, ep.Token)
				req.Header.Set("Range", "bytes=0-15")
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusNotFound {
						t.Errorf("unexpected status under race: %d", resp.StatusCode)
					}
				}
				if i%3 == 0 {
					core.player.Stop()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestMobileDanmakuAndNavForActiveStream(t *testing.T) {
	var failUpstream atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/dandanplay/match":
			_, _ = w.Write([]byte(`{
				"matched": true,
				"source": "animeCache",
				"siteAnime": {
					"anilistId": 154587,
					"dandanAnimeId": 18001,
					"bgmId": 400602,
					"titleChinese": "葬送的芙莉莲"
				},
				"episodeMap": {
					"3": {"dandanEpisodeId": 180010003, "title": "第三话"}
				}
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/dandanplay/comments/180010003":
			_, _ = w.Write([]byte(`{
				"count": 1,
				"comments": [{"cid": 1, "p": "2.0,1,16777215", "m": "在线弹幕测试"}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	core, ep, _ := startTestCore(t, upstream.URL)

	// 1. Remote source with MatchHints -> matches danmaku and returns 200.
	remoteSrc := player.NewRemoteSource(player.RemoteSourceOptions{
		CandidateID: "cand-3",
		SourceID:    "src-a",
		URL:         "https://cdn.example.test/ep3.m3u8",
		Title:       "葬送的芙莉莲",
		Episode:     3,
		AnilistID:   154587,
		AltTitles:   []string{"Sousou no Frieren"},
	})
	pr, err := core.player.Play(context.Background(), remoteSrc, "")
	if err != nil {
		t.Fatalf("Play remoteSrc: %v", err)
	}

	status, navEnv := doJSON[MobileEpisodeNavResponse](t, ep, http.MethodGet, "/api/mobile/episodes/nav?fileId="+url.QueryEscape(pr.FileID), nil)
	if status != http.StatusOK || !navEnv.Success || navEnv.Data.Prev != nil || navEnv.Data.Next != nil {
		t.Fatalf("nav for active stream = (%d, %+v), want 200 {nil, nil}", status, navEnv)
	}

	status, dmEnv := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodGet, "/api/mobile/danmaku?fileId="+url.QueryEscape(pr.FileID), nil)
	if status != http.StatusOK || !dmEnv.Success || !dmEnv.Data.HasTrack || dmEnv.Data.Count != 1 {
		t.Fatalf("danmaku for active stream = (%d, %+v), want 200 hasTrack=true count=1", status, dmEnv)
	}

	// 2. When upstream fails for another temporary stream -> graceful 200 degradation (no 404/500).
	failUpstream.Store(true)
	remoteSrc2 := player.NewRemoteSource(player.RemoteSourceOptions{
		CandidateID: "cand-4",
		SourceID:    "src-a",
		URL:         "https://cdn.example.test/ep4.m3u8",
		Title:       "未匹配测试",
		Episode:     4,
	})
	pr2, err := core.player.Play(context.Background(), remoteSrc2, "")
	if err != nil {
		t.Fatalf("Play remoteSrc2: %v", err)
	}
	status, dmDegraded := doJSON[MobileDanmakuSnapshot](t, ep, http.MethodGet, "/api/mobile/danmaku?fileId="+url.QueryEscape(pr2.FileID), nil)
	if status != http.StatusOK || !dmDegraded.Success || dmDegraded.Data.HasTrack || dmDegraded.Data.Payload != nil {
		t.Fatalf("degraded danmaku = (%d, %+v), want 200 hasTrack=false", status, dmDegraded)
	}
}
