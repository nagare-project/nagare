// Package androidsources wires torrent streaming, torrent downloads, magnet
// rule sources, and source plugins into mobile.Core via mobile.RegisterExtension.
//
// It is imported exclusively by internal/mobile/cshared under //go:build android
// so that iOS and dependency-isolated builds never pull in torrent or plugin packages.
package androidsources

import (
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/nagare-project/nagare/internal/api/sources"
	"github.com/nagare-project/nagare/internal/mobile"
	"github.com/nagare-project/nagare/internal/netproxy"
	"github.com/nagare-project/nagare/internal/rules"
	"github.com/nagare-project/nagare/internal/rulesync"
	"github.com/nagare-project/nagare/internal/sourceplugin"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

var (
	newTorrentEngine     = torrentstream.New
	newTorrentDownloader = torrentstream.NewDownloader
)

func init() {
	mobile.RegisterExtension(installExtension)
}

func installExtension(deps mobile.ExtraDeps) error {
	rulesDir := filepath.Join(deps.DataDir, "rules")
	torrentCacheDir := filepath.Join(deps.CacheDir, "torrent")
	defaultDownloadDir := filepath.Join(deps.DataDir, "downloads")

	torrentCfg := deps.Store.TorrentConfig()
	engine, err := newTorrentEngine(torrentstream.Options{
		CacheDir:   torrentCacheDir,
		StreamBase: deps.StreamBase,
		Config: torrentstream.Config{
			Seeding:        torrentCfg.Seeding,
			Trackers:       torrentstream.EffectiveTrackers(!torrentCfg.DisableDefaultTrackers, torrentCfg.Trackers),
			PortForwarding: torrentCfg.PortForwarding,
			ListenPort:     torrentCfg.ListenPort,
		},
	})

	var downloads *torrentstream.Downloader
	if err != nil {
		log.Printf("androidsources: 磁力引擎不可用（不影响本地库与目录服务）：%v", err)
		engine = nil
	} else {
		if deps.RegisterStreamHandler != nil {
			deps.RegisterStreamHandler(engine.Handler())
		}
		downloads = newTorrentDownloader(torrentstream.DownloaderOptions{
			Store: deps.Store,
			Root:  func() string { return sources.DownloadDir(deps.Store.TorrentConfig(), defaultDownloadDir) },
			Trackers: func() []string {
				c := deps.Store.TorrentConfig()
				return torrentstream.EffectiveTrackers(!c.DisableDefaultTrackers, c.Trackers)
			},
			PortForwarding: func() bool { return deps.Store.TorrentConfig().PortForwarding },
			OnComplete: func(root string) {
				if deps.Lib != nil {
					deps.Lib.IncludeDownloads(root)
				}
			},
		})
		downloads.Resume()
	}

	sourceClient := &http.Client{Timeout: 20 * time.Second, Transport: netproxy.NewSanitizingTransport()}
	ruleSources := sources.NewSourcesService(
		deps.Store,
		&rules.Fetcher{Client: sourceClient, UserAgent: "nagare-mobile/" + deps.Version},
		&rulesync.Syncer{Client: sourceClient, UserAgent: "nagare-mobile/" + deps.Version},
		rulesDir,
	)
	if n, loadErrs := ruleSources.Load(); n > 0 || len(loadErrs) > 0 {
		log.Printf("androidsources: 磁力源规则：%d 条已加载，%d 个文件有问题", n, len(loadErrs))
		for _, e := range loadErrs {
			log.Printf("androidsources:   规则错误：%s", e)
		}
	}

	pluginService := sources.NewSourcePluginService(deps.Store, sourceplugin.NewManager(), deps.Version)
	if err := pluginService.StartConfigured(); err != nil {
		log.Printf("androidsources: 来源插件未能启动（不影响本地播放）：%v", err)
	}

	sDeps := sources.Deps{
		Store:              deps.Store,
		Player:             deps.Player,
		Sources:            ruleSources,
		SourcePlugin:       pluginService,
		TorrentCacheDir:    torrentCacheDir,
		DefaultDownloadDir: defaultDownloadDir,
	}
	// Only assign non-nil concrete values so interface nil checks remain accurate.
	if engine != nil {
		sDeps.Torrent = engine
	}
	if downloads != nil {
		sDeps.Downloads = downloads
	}

	sourcesHandler := sources.New(sDeps)

	if deps.RegisterRoutes != nil {
		deps.RegisterRoutes(sourcesHandler.Register)
	}
	if deps.RegisterTorrentSettings != nil {
		deps.RegisterTorrentSettings(sourcesHandler.TorrentSettings)
	}
	if deps.RegisterOnSessionEnd != nil && engine != nil {
		deps.RegisterOnSessionEnd(engine.Stop)
	}
	if deps.RegisterOnSuspend != nil {
		deps.RegisterOnSuspend(func() {
			if engine != nil {
				engine.Stop()
			}
			pluginService.Stop()
		})
	}
	if deps.RegisterOnResume != nil {
		deps.RegisterOnResume(func() {
			if err := pluginService.StartConfigured(); err != nil {
				log.Printf("androidsources: 恢复来源插件失败（不影响本地播放）：%v", err)
			}
		})
	}
	if deps.RegisterOnStop != nil {
		deps.RegisterOnStop(func() {
			pluginService.Stop()
			if engine != nil {
				if err := engine.Close(); err != nil {
					log.Printf("androidsources: 关闭磁力引擎失败：%v", err)
				}
			}
			if downloads != nil {
				if err := downloads.Close(); err != nil {
					log.Printf("androidsources: 关闭磁力下载失败：%v", err)
				}
			}
		})
	}

	return nil
}
