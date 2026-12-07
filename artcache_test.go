package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/artcache"
	"github.com/nagare-project/nagare/internal/config"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/store"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

// 「收尾完成」要等封面缓存刷完索引：macOS ⌘Q 时系统在 Done 关闭后就结束进程，不会再走到 run 的末尾。
func TestAfterArtCacheWaitsForBoth(t *testing.T) {
	stopped, art := make(chan struct{}), make(chan struct{})
	all := afterArtCache(stopped, art)

	close(art)
	assert.False(t, closed(all), "播放等还没停好")
	close(stopped)
	assert.True(t, closed(all))

	stopped2, art2 := make(chan struct{}), make(chan struct{})
	all2 := afterArtCache(stopped2, art2)
	close(stopped2)
	assert.False(t, closed(all2), "索引还没刷完")
	close(art2)
	assert.True(t, closed(all2))
}

func TestListenArtServerSameOriginAndFallback(t *testing.T) {
	t.Run("同源开关跳过监听", func(t *testing.T) {
		called := false
		ln, port := listenArtServer(true, func() (net.Listener, int, error) {
			called = true
			return nil, 0, nil
		})
		assert.False(t, called)
		assert.Nil(t, ln)
		assert.Zero(t, port)
	})

	t.Run("环境变量开关识别", func(t *testing.T) {
		t.Setenv(envArtSameOrigin, "1")
		assert.True(t, artSameOriginEnabled())
		t.Setenv(envArtSameOrigin, "0")
		assert.False(t, artSameOriginEnabled())
		t.Setenv(envArtSameOrigin, "")
		assert.False(t, artSameOriginEnabled())
	})

	t.Run("独立端口监听失败降级同源", func(t *testing.T) {
		ln, port := listenArtServer(false, func() (net.Listener, int, error) {
			return nil, 0, errors.New("bind failed")
		})
		assert.Nil(t, ln)
		assert.Zero(t, port)
	})

	t.Run("正常分配独立回环端口", func(t *testing.T) {
		ln, port := listenArtServer(false, httpserver.ListenArt)
		require.NotNil(t, ln)
		defer func() { _ = ln.Close() }()
		assert.Greater(t, port, 0)
		assert.LessOrEqual(t, port, 65535)
	})
}

func TestSetupArtCacheIndependentAndSameOriginModes(t *testing.T) {
	newEnv := func(t *testing.T) (string, *api.Handler, *api.RemoteArt, *services) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(filepath.Join(dir, "state.json"))
		require.NoError(t, err)
		lib := api.NewLibraryService(st)
		remote := api.NewRemoteArt("https://animego.example", 16)
		h := api.New(api.Deps{
			Store:     st,
			Lib:       lib,
			RemoteArt: remote,
		})
		return dir, h, remote, &services{store: st, lib: lib}
	}

	const sampleURL = "https://s4.anilist.co/poster.png"

	t.Run("独立端口模式", func(t *testing.T) {
		dir, apiHandler, remote, svc := newEnv(t)
		artLn, artPort := listenArtServer(false, httpserver.ListenArt)
		require.NotNil(t, artLn)

		srv := httpserver.New(httpserver.Options{
			Token:     config.NewToken(),
			Port:      48750,
			Version:   "test",
			ArtOrigin: fmt.Sprintf("http://127.0.0.1:%d", artPort),
		})
		ctx, cancel := context.WithCancel(context.Background())
		artSrv, artStopped := setupArtCache(ctx, dir, srv, artLn, artPort, apiHandler, svc)
		require.NotNil(t, artSrv)
		t.Cleanup(func() {
			cancel()
			_ = artSrv.Close()
			<-artStopped
		})

		cache, err := artcache.New(filepath.Join(dir, "cache", "art"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cache.Path(sampleURL), []byte("cover-bytes"), 0o600))

		coverURL := remote.Register(sampleURL)
		require.True(t, strings.HasPrefix(coverURL, artSrv.Prefix()+"/remote/"), coverURL)

		resp, err := http.Get(coverURL)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "cover-bytes", string(body))
	})

	t.Run("同源降级模式", func(t *testing.T) {
		dir, apiHandler, remote, svc := newEnv(t)
		mainLn, mainPort, err := httpserver.Listen(48760)
		require.NoError(t, err)
		srv := httpserver.New(httpserver.Options{
			Token:   config.NewToken(),
			Port:    mainPort,
			Version: "test",
		})
		ctx, cancel := context.WithCancel(context.Background())
		artSrv, artStopped := setupArtCache(ctx, dir, srv, nil, 0, apiHandler, svc)
		assert.Nil(t, artSrv)

		serveDone := make(chan error, 1)
		go func() { serveDone <- srv.Serve(mainLn) }()
		t.Cleanup(func() {
			cancel()
			_ = srv.Close()
			<-serveDone
			<-artStopped
		})

		cache, err := artcache.New(filepath.Join(dir, "cache", "art"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cache.Path(sampleURL), []byte("fallback-bytes"), 0o600))

		coverPath := remote.Register(sampleURL)
		require.True(t, strings.HasPrefix(coverPath, "/art/"+srv.ArtCapability()+"/remote/"), coverPath)

		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", mainPort, coverPath))
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "fallback-bytes", string(body))
	})
}
