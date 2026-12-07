package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/config"
	"github.com/nagare-project/nagare/internal/httpserver"
)

// 双服务退出回归（B-3）：同时挂起一条慢 /api/* 和一条卡死 /art/*，
// 触发退出后 /art/* 须毫秒级中止，主服务 /api/* 仍优雅拿到 200，总停机远低于 shutdownGrace。
func TestDualServerShutdownAbortsArtAndCompletesAPI(t *testing.T) {
	artLn, artPort, err := httpserver.ListenArt()
	require.NoError(t, err)
	mainLn, mainPort, err := httpserver.Listen(48720)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	apiEntered := make(chan struct{})
	token := config.NewToken()
	srv := httpserver.New(httpserver.Options{
		Token:     token,
		Port:      mainPort,
		Version:   "test",
		ArtOrigin: fmt.Sprintf("http://127.0.0.1:%d", artPort),
		RegisterAPI: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/slow", func(w http.ResponseWriter, r *http.Request) {
				close(apiEntered)
				select {
				case <-time.After(180 * time.Millisecond):
					httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "completed"})
				case <-r.Context().Done():
					w.WriteHeader(http.StatusRequestTimeout)
				}
			})
		},
	})

	artEntered := make(chan struct{})
	artCanceledAt := make(chan time.Time, 1)
	artSrv := httpserver.NewArtServer(httpserver.ArtServerOptions{
		Port:        artPort,
		Capability:  srv.ArtCapability(),
		BaseContext: ctx,
	})
	artSrv.SetArtHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(artEntered)
		<-r.Context().Done()
		artCanceledAt <- time.Now()
		http.NotFound(w, r)
	}))

	mainServeDone := make(chan error, 1)
	artServeDone := make(chan error, 1)
	go func() { mainServeDone <- srv.Serve(mainLn) }()
	go func() { artServeDone <- artSrv.Serve(artLn) }()

	stopped := teardownOnCancel(ctx, srv, artSrv, nil, nil, nil, nil)
	t.Cleanup(func() {
		cancel()
		<-stopped
		<-mainServeDone
		<-artServeDone
	})

	apiStatus := make(chan int, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/slow", mainPort), nil)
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

	artReqDone := make(chan struct{})
	go func() {
		defer close(artReqDone)
		resp, err := http.Get(artSrv.Prefix() + "/remote/hang")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-apiEntered
	<-artEntered

	cancelAt := time.Now()
	cancel()

	select {
	case at := <-artCanceledAt:
		assert.Less(t, at.Sub(cancelAt), 100*time.Millisecond, "/art/* 必须在退出触发后毫秒级取消")
	case <-time.After(time.Second):
		t.Fatal("/art/* 请求未在退出后被取消")
	}

	assert.Equal(t, http.StatusOK, <-apiStatus, "主服务 /api/* 必须走优雅停机拿到完整 200")

	select {
	case <-stopped:
		assert.Less(t, time.Since(cancelAt), 1*time.Second, "总停机不应消耗 3s 宽限期")
	case <-time.After(2 * time.Second):
		t.Fatal("teardownOnCancel 超时未完成")
	}
	<-artReqDone
}
