package api

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/artcache"
	"github.com/nagare-project/nagare/internal/config"
	"github.com/nagare-project/nagare/internal/httpserver"
)

type blockingArtOpener struct {
	entered chan struct{}
	calls   atomic.Int32
}

func (b *blockingArtOpener) Open(ctx context.Context, _ string) (artcache.File, error) {
	b.calls.Add(1)
	if b.entered != nil {
		select {
		case <-b.entered:
		default:
			close(b.entered)
		}
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestArtHandlerShutdownContextCancelsInFlightDownload(t *testing.T) {
	art := NewRemoteArt("https://animego.example", 4)
	art.SetPrefix("/art/cap")
	addr := art.Register("https://s4.anilist.co/slow.png")
	path := strings.TrimPrefix(addr, "/art/cap")

	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	opener := &blockingArtOpener{entered: make(chan struct{})}
	h := NewArtHandler(nil, nil, art).WithShutdownContext(shutdownCtx)
	h.cache = opener

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	}()

	<-opener.entered
	start := time.Now()
	cancelShutdown()

	select {
	case <-done:
		assert.Less(t, time.Since(start), 200*time.Millisecond)
	case <-time.After(time.Second):
		t.Fatal("ArtHandler 未随 shutdownCtx 取消而及时退出")
	}
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestArtHandlerAlreadyCanceledShutdownContextSkipsOpen(t *testing.T) {
	art := NewRemoteArt("https://animego.example", 4)
	art.SetPrefix("/art/cap")
	addr := art.Register("https://s4.anilist.co/slow.png")
	path := strings.TrimPrefix(addr, "/art/cap")

	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	cancelShutdown()

	opener := &blockingArtOpener{}
	h := NewArtHandler(nil, nil, art).WithShutdownContext(shutdownCtx)
	h.cache = opener

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Zero(t, opener.calls.Load())
}

func TestSameOriginServerShutdownAbortsArtAndCompletesAPI(t *testing.T) {
	ln, port, err := httpserver.Listen(48620)
	require.NoError(t, err)

	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	defer cancelShutdown()

	apiEntered := make(chan struct{})
	token := config.NewToken()
	srv := httpserver.New(httpserver.Options{
		Token:   token,
		Port:    port,
		Version: "test",
		RegisterAPI: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/slow", func(w http.ResponseWriter, r *http.Request) {
				close(apiEntered)
				select {
				case <-time.After(180 * time.Millisecond):
					httpserver.WriteJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
				case <-r.Context().Done():
					w.WriteHeader(http.StatusRequestTimeout)
				}
			})
		},
	})

	art := NewRemoteArt("https://animego.example", 4)
	art.SetPrefix("/art/" + srv.ArtCapability())
	artAddr := art.Register("https://s4.anilist.co/hang.png")
	opener := &blockingArtOpener{entered: make(chan struct{})}
	h := NewArtHandler(nil, nil, art).WithShutdownContext(shutdownCtx)
	h.cache = opener
	srv.SetArtHandler(h)

	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ln) }()
	t.Cleanup(func() {
		cancelShutdown()
		_ = srv.Close()
		<-serveDone
	})

	base := "http://127.0.0.1:" + strings.Split(ln.Addr().String(), ":")[1]
	apiStatus := make(chan int, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, base+"/api/slow", nil)
		if err != nil {
			apiStatus <- 0
			return
		}
		req.Header.Set(httpserver.TokenHeader, token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			apiStatus <- 0
			return
		}
		_ = resp.Body.Close()
		apiStatus <- resp.StatusCode
	}()

	artDone := make(chan int, 1)
	go func() {
		resp, err := http.Get(base + artAddr)
		if err != nil {
			artDone <- 0
			return
		}
		_ = resp.Body.Close()
		artDone <- resp.StatusCode
	}()

	<-apiEntered
	<-opener.entered

	start := time.Now()
	cancelShutdown()
	graceCtx, cancelGrace := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelGrace()
	require.NoError(t, srv.Shutdown(graceCtx))
	elapsed := time.Since(start)

	assert.Equal(t, http.StatusOK, <-apiStatus, "同源降级退出时主服务慢 API 必须优雅完成")
	assert.Equal(t, http.StatusNotFound, <-artDone, "在途封面下载应随退出取消快速返回 404")
	assert.Less(t, elapsed, 800*time.Millisecond, "同源降级退出不得被挂起的封面拖满宽限期")
}

type staticErrOpener struct {
	err error
}

func (s staticErrOpener) Open(context.Context, string) (artcache.File, error) {
	return nil, s.err
}

func TestArtHandlerCacheControlAndErrCooldownSilencing(t *testing.T) {
	art := NewRemoteArt("https://animego.example", 4)
	art.SetPrefix("/art/cap")
	addr := art.Register("https://s4.anilist.co/secret-path/poster.png")
	path := strings.TrimPrefix(addr, "/art/cap")

	captureLogs := func(t *testing.T, fn func()) string {
		t.Helper()
		var buf bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(prev)
		fn()
		return buf.String()
	}

	t.Run("未匹配返回 404 且不设 Cache-Control", func(t *testing.T) {
		h := NewArtHandler(nil, nil, art)
		h.cache = staticErrOpener{err: errors.New("should not run")}
		rec := httptest.NewRecorder()
		logs := captureLogs(t, func() {
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/remote/unknown", nil))
		})
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Empty(t, rec.Header().Get("Cache-Control"))
		assert.Empty(t, logs)
	})

	t.Run("ErrCooldown 静默日志并设 60s 短缓存", func(t *testing.T) {
		h := NewArtHandler(nil, nil, art)
		h.cache = staticErrOpener{err: artcache.ErrCooldown}
		rec := httptest.NewRecorder()
		logs := captureLogs(t, func() {
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		})
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "private, max-age=60", rec.Header().Get("Cache-Control"))
		assert.Empty(t, logs, "ErrCooldown 不得刷日志")
	})

	t.Run("普通上游失败记录脱敏日志并设 60s 短缓存", func(t *testing.T) {
		h := NewArtHandler(nil, nil, art)
		h.cache = staticErrOpener{err: &url.Error{Op: "Get", URL: "https://s4.anilist.co/secret-path/poster.png", Err: errors.New("i/o timeout")}}
		rec := httptest.NewRecorder()
		logs := captureLogs(t, func() {
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		})
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "private, max-age=60", rec.Header().Get("Cache-Control"))
		assert.Contains(t, logs, "art: 取封面失败")
		assert.NotContains(t, logs, "secret-path", "日志不得包含上游 URL")
	})

	t.Run("请求取消静默且不设 Cache-Control", func(t *testing.T) {
		h := NewArtHandler(nil, nil, art)
		h.cache = staticErrOpener{err: context.Canceled}
		reqCtx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		logs := captureLogs(t, func() {
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(reqCtx))
		})
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Empty(t, rec.Header().Get("Cache-Control"))
		assert.Empty(t, logs)
	})
}
