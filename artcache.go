package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/artcache"
	"github.com/nagare-project/nagare/internal/httpserver"
)

// artCacheFlushWait 是退出时等封面缓存最后一次刷索引的上限。索引只影响淘汰顺序，
// 磁盘卡住时不该拖住退出（下次启动按目录重建）。
const artCacheFlushWait = 3 * time.Second

// envArtSameOrigin 设为 "1" 时停用独立封面端口，退回主服务同源 /art/<能力段>
// （供 Vite 开发代理或单端口转发等场景使用）。
const envArtSameOrigin = "NAGARE_ART_SAME_ORIGIN"

func artSameOriginEnabled() bool {
	return strings.TrimSpace(os.Getenv(envArtSameOrigin)) == "1"
}

// listenArtServer 按开关决定是否监听独立封面端口；禁用或监听失败时返回 (nil, 0) 降级同源。
func listenArtServer(sameOrigin bool, listen func() (net.Listener, int, error)) (net.Listener, int) {
	if sameOrigin {
		log.Printf("封面服务：按 %s=1 使用主服务同源模式", envArtSameOrigin)
		return nil, 0
	}
	ln, port, err := listen()
	if err != nil {
		log.Printf("独立封面端口监听失败（降级回主服务同源）：%v", err)
		return nil, 0
	}
	return ln, port
}

// setupArtCache 建封面缓存并接上：/art 端点（独立端口或主服务同源）、目录与媒体库的封面地址前缀、
// 海报取色、设置页的占用与清空、「最后才淘汰」的封面清单，再起后台维护（超限淘汰、定期刷索引）。
//
// 起不来只是界面没图（走无图版式），不阻断启动 —— 它和播放、扫描、搜索都没有关系。
// 返回独立封面服务实例（未启用时为 nil）和后台维护收尾通道（ctx 结束后最后刷一次索引即关闭）。
func setupArtCache(
	ctx context.Context,
	configDir string,
	srv *httpserver.Server,
	artLn net.Listener,
	artPort int,
	apiHandler *api.Handler,
	svc *services,
) (*httpserver.ArtServer, <-chan struct{}) {
	done := make(chan struct{})
	art, err := artcache.New(filepath.Join(configDir, "cache", "art"))
	if err != nil {
		if artLn != nil {
			_ = artLn.Close()
		}
		log.Printf("封面缓存不可用（界面将不显示封面）：%v", err)
		close(done)
		return nil, done
	}

	art.SetShutdownContext(ctx)
	art.SetAnilistMirror(strings.TrimRight(animego.DefaultBaseURL, "/") + "/img/anilist/")
	artHandler := api.NewArtHandler(svc.store, art, apiHandler.RemoteArtwork()).WithShutdownContext(ctx)
	// 主服务始终保留 /art/* 路由，既承载降级同源模式也保持向后兼容。
	srv.SetArtHandler(artHandler)

	artPrefix := "/art/" + srv.ArtCapability()
	var artSrv *httpserver.ArtServer
	if artLn != nil {
		artSrv = httpserver.NewArtServer(httpserver.ArtServerOptions{
			Port:        artPort,
			Capability:  srv.ArtCapability(),
			BaseContext: ctx,
		})
		artSrv.SetArtHandler(artHandler)
		artPrefix = artSrv.Prefix()
		go func() {
			if err := artSrv.Serve(artLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("独立封面服务异常退出：%v", err)
			}
		}()
		log.Printf("封面服务已启动：%s", artSrv.Origin())
	}

	apiHandler.SetCatalogArtPrefix(artPrefix)
	svc.lib.SetArtPrefix(artPrefix)
	// 海报色从同一份封面缓存里取（只读已缓存的封面，不额外出站）
	apiHandler.SetPosterTones(art)
	svc.lib.SetPosterTones(art)
	apiHandler.SetCoverCache(art)
	// 媒体库认出作品的封面、离线目录用到的图最后才淘汰（只在后台淘汰时问）
	art.SetPinned(apiHandler.PinnedArtSources)
	go func() {
		defer close(done)
		art.Run(ctx)
	}()
	return artSrv, done
}

// afterArtCache 返回一个在 stopped 关闭、且封面缓存刷完索引（最多等 artCacheFlushWait）之后才关闭的通道。
// 所有「收尾完成」的等待方（托盘的 Done、桌面窗口的消息循环、run 末尾）都等它。
func afterArtCache(stopped, art <-chan struct{}) <-chan struct{} {
	all := make(chan struct{})
	go func() {
		defer close(all)
		<-stopped
		select {
		case <-art:
		case <-time.After(artCacheFlushWait):
			log.Print("封面缓存的索引没能在退出前写完（只影响淘汰顺序，下次启动按目录重建）")
		}
	}()
	return all
}
