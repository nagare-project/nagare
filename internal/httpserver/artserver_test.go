package httpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/config"
)

func TestArtOriginCSPAllowlistAndInjectionGuard(t *testing.T) {
	token := config.NewToken()

	t.Run("空 ArtOrigin 保持仅同源 CSP", func(t *testing.T) {
		s := New(Options{Token: token, Port: testPort, Version: "test"})
		rec := do(s, http.MethodGet, "/", localHost, nil)
		assert.Equal(t, contentSecurityPolicy, rec.Header().Get("Content-Security-Policy"))
	})

	for _, origin := range []string{
		"http://127.0.0.1:1",
		"http://127.0.0.1:54321",
		"http://127.0.0.1:65535",
	} {
		t.Run("合法_"+origin, func(t *testing.T) {
			s := New(Options{Token: token, Port: testPort, Version: "test", ArtOrigin: origin})
			rec := do(s, http.MethodGet, "/", localHost, nil)
			csp := rec.Header().Get("Content-Security-Policy")
			assert.Contains(t, csp, "img-src 'self' data: "+origin+";")
			assert.Contains(t, csp, "script-src 'self';")
			assert.Contains(t, csp, "connect-src 'self';")
		})
	}

	for _, bad := range []string{
		"http://127.0.0.1:8080; script-src 'unsafe-inline'",
		"http://127.0.0.1:8080 https://evil.test",
		"http://127.0.0.1:8080\r\nX-Injected: 1",
		"https://127.0.0.1:8080",
		"http://localhost:8080",
		"http://evil.example:8080",
		"http://127.0.0.1:0",
		"http://127.0.0.1:080",
		"http://127.0.0.1:65536",
		"http://127.0.0.1:8080/",
		"http://127.0.0.1:",
		"http://[::1]:8080",
		" http://127.0.0.1:8080",
	} {
		t.Run("拒绝非法_"+bad, func(t *testing.T) {
			assert.Panics(t, func() {
				New(Options{Token: token, Port: testPort, Version: "test", ArtOrigin: bad})
			}, "非法 ArtOrigin 必须被拒绝: %q", bad)
		})
	}
}

func TestArtServerRoutingHostAndSecurityHeaders(t *testing.T) {
	const artPort = 49123
	const capSeg = "0123456789abcdef0123456789abcdef"

	as := NewArtServer(ArtServerOptions{Port: artPort, Capability: capSeg})
	assert.Equal(t, fmt.Sprintf("http://127.0.0.1:%d", artPort), as.Origin())
	assert.Equal(t, fmt.Sprintf("http://127.0.0.1:%d/art/%s", artPort, capSeg), as.Prefix())

	doArt := func(method, target, host string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.Host = host
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		as.Handler().ServeHTTP(rec, req)
		return rec
	}

	artHost := fmt.Sprintf("127.0.0.1:%d", artPort)

	// 未注册 handler 时合法能力段返回 404
	assert.Equal(t, http.StatusNotFound, doArt(http.MethodGet, "/art/"+capSeg+"/remote/abc", artHost, nil).Code)

	var gotPath string
	as.SetArtHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("png"))
	}))

	// 合法 127.0.0.1 与 localhost Host 均放行并剥离能力段
	for _, host := range []string{artHost, fmt.Sprintf("localhost:%d", artPort)} {
		gotPath = ""
		rec := doArt(http.MethodGet, "/art/"+capSeg+"/remote/abc", host, map[string]string{
			"Origin": "https://evil.example",
		})
		require.Equal(t, http.StatusOK, rec.Code, host)
		assert.Equal(t, "/remote/abc", gotPath)
		assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
		assert.NotEqual(t, "same-origin", strings.ToLower(rec.Header().Get("Cross-Origin-Resource-Policy")))
		for k := range rec.Header() {
			assert.NotContains(t, strings.ToLower(k), "access-control", "不得输出 CORS 头: %s", k)
		}
	}

	// 非法 Host 与错误端口一律 403
	for _, badHost := range []string{"evil.example", "127.0.0.1:8590", "localhost:8590"} {
		rec := doArt(http.MethodGet, "/art/"+capSeg+"/remote/abc", badHost, nil)
		assert.Equal(t, http.StatusForbidden, rec.Code, badHost)
	}

	// 伪造能力段 404
	assert.Equal(t, http.StatusNotFound, doArt(http.MethodGet, "/art/"+strings.Repeat("f", 32)+"/remote/abc", artHost, nil).Code)

	// 非封面路由与非 GET 方法不可达
	assert.Equal(t, http.StatusNotFound, doArt(http.MethodGet, "/", artHost, nil).Code)
	assert.Equal(t, http.StatusNotFound, doArt(http.MethodGet, "/api/health", artHost, nil).Code)
	assert.Equal(t, http.StatusMethodNotAllowed, doArt(http.MethodPost, "/art/"+capSeg+"/remote/abc", artHost, nil).Code)
}

func TestArtServerNewValidation(t *testing.T) {
	assert.Panics(t, func() { NewArtServer(ArtServerOptions{Port: 0, Capability: "abc"}) })
	assert.Panics(t, func() { NewArtServer(ArtServerOptions{Port: 65536, Capability: "abc"}) })
	assert.Panics(t, func() { NewArtServer(ArtServerOptions{Port: 49123, Capability: ""}) })
}

func TestArtServerBaseContextCancelsInFlightRequest(t *testing.T) {
	ln, port, err := ListenArt()
	require.NoError(t, err)

	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	as := NewArtServer(ArtServerOptions{
		Port:        port,
		Capability:  "0123456789abcdef0123456789abcdef",
		BaseContext: baseCtx,
	})
	entered := make(chan struct{})
	canceledAt := make(chan time.Time, 1)
	as.SetArtHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		canceledAt <- time.Now()
		http.NotFound(w, r)
	}))

	serveDone := make(chan error, 1)
	go func() { serveDone <- as.Serve(ln) }()
	t.Cleanup(func() {
		cancelBase()
		_ = as.Close()
		<-serveDone
	})

	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		resp, err := http.Get(as.Prefix() + "/remote/slow")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-entered
	cancelAt := time.Now()
	cancelBase()
	require.NoError(t, as.Close())

	select {
	case at := <-canceledAt:
		assert.Less(t, at.Sub(cancelAt), 200*time.Millisecond, "退出取消应毫秒级传播到在途封面请求")
	case <-time.After(time.Second):
		t.Fatal("ArtServer 在途请求未在退出取消后及时中止")
	}
	<-reqDone
}
