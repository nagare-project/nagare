// Package androidsources wires torrent streaming, torrent downloads, magnet
// rule sources, and source plugins into mobile.Core via mobile.RegisterExtension.
//
// It is imported exclusively by internal/mobile/cshared under //go:build android
// so that iOS and dependency-isolated builds never pull in torrent or plugin packages.
package androidsources

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/api/sources"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/mobile"
	"github.com/nagare-project/nagare/internal/netproxy"
	"github.com/nagare-project/nagare/internal/rules"
	"github.com/nagare-project/nagare/internal/rulesync"
	"github.com/nagare-project/nagare/internal/sourceplugin"
	"github.com/nagare-project/nagare/internal/store"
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
	dhtCacheDir := filepath.Join(deps.CacheDir, "torrent-dht")
	defaultDownloadDir := filepath.Join(deps.DataDir, "downloads")

	torrentCfg := deps.Store.TorrentConfig()
	engine, err := newTorrentEngine(torrentstream.Options{
		CacheDir:    torrentCacheDir,
		DHTCacheDir: dhtCacheDir,
		Version:     deps.Version,
		StreamBase:  deps.StreamBase,
		Config: torrentstream.Config{
			Seeding:            torrentCfg.Seeding,
			Trackers:           torrentstream.EffectiveTrackers(!torrentCfg.DisableDefaultTrackers, torrentCfg.Trackers),
			AutoUpdateTrackers: !torrentCfg.DisableAutoUpdateTrackers,
			PeerFilterRuleURL:  torrentCfg.PeerFilterRuleURL,
			PortForwarding:     torrentCfg.PortForwarding,
			ListenPort:         torrentCfg.ListenPort,
		},
	})

	var downloads *managedDownloads
	if err != nil {
		log.Printf("androidsources: 磁力引擎不可用（不影响本地库与目录服务）：%v", err)
		engine = nil
	} else {
		if deps.RegisterStreamHandler != nil {
			deps.RegisterStreamHandler(engine.Handler())
		}
		dlOpts := torrentstream.DownloaderOptions{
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
			Version:            deps.Version,
			PeerFilterRuleURL:  torrentCfg.PeerFilterRuleURL,
			CacheDir:           deps.CacheDir,
			AutoUpdateTrackers: func() bool { return !deps.Store.TorrentConfig().DisableAutoUpdateTrackers },
		}
		downloads = newManagedDownloads(dlOpts)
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
	if bundled, ok := resolveBundledPlugin(deps.BundledSourceExecutable, deps.BundledSourceRoot); ok {
		pluginService.SetBundled(bundled, true)
		refreshStaleBundledExecutable(deps.Store, bundled)
		log.Printf("androidsources: 检测到安装包捆绑的 Nagare Source（%s）", bundled.Executable)
	}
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
	safExports := NewSAFExportService(deps.V2Instance, nil)

	if deps.RegisterRoutes != nil {
		deps.RegisterRoutes(sourcesHandler.Register)
		deps.RegisterRoutes(safExports.Register)
		var lifecycleEngine mobileTorrentEngine
		if engine != nil {
			lifecycleEngine = engine
		}
		deps.RegisterRoutes(func(mux *http.ServeMux) {
			registerMobileTorrentLifecycleRoutes(mux, deps.Player, lifecycleEngine, downloads)
		})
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
			if downloads != nil {
				downloads.Suspend()
			}
			pluginService.Stop()
		})
	}
	if deps.RegisterOnResume != nil {
		deps.RegisterOnResume(func() {
			if err := pluginService.StartConfigured(); err != nil {
				log.Printf("androidsources: 恢复来源插件失败（不影响本地播放）：%v", err)
			}
			if downloads != nil {
				downloads.Resume()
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

type mobileTorrentActivity struct {
	StreamingActive   bool   `json:"streamingActive"`
	DownloadingActive bool   `json:"downloadingActive"`
	ActiveTitle       string `json:"activeTitle,omitempty"`
	DownloadCount     int    `json:"downloadCount"`
}

type mobileTorrentEngine interface {
	Status() torrentstream.Status
	Stop()
}

func registerMobileTorrentLifecycleRoutes(
	mux *http.ServeMux,
	player interface{ Stop() },
	engine mobileTorrentEngine,
	downloads *managedDownloads,
) {
	mux.HandleFunc("GET /api/mobile/torrent/activity", func(w http.ResponseWriter, _ *http.Request) {
		var act mobileTorrentActivity
		var streamTitle string
		if engine != nil {
			st := engine.Status()
			act.StreamingActive = st.Active
			if st.Active {
				streamTitle = strings.TrimSpace(st.Name)
				if streamTitle == "" {
					streamTitle = strings.TrimSpace(st.FileName)
				}
			}
		}
		var dlTitle string
		if downloads != nil {
			act.DownloadingActive, act.DownloadCount, dlTitle = downloads.ActiveSummary()
		}
		if streamTitle != "" {
			act.ActiveTitle = streamTitle
		} else {
			act.ActiveTitle = dlTitle
		}
		httpserver.WriteJSON(w, http.StatusOK, act)
	})

	mux.HandleFunc("POST /api/mobile/torrent/pause", func(w http.ResponseWriter, _ *http.Request) {
		if player != nil {
			player.Stop()
		}
		if engine != nil {
			engine.Stop()
		}
		if downloads != nil {
			downloads.Suspend()
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"paused": true})
	})
}

type managedDownloads struct {
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	opts        torrentstream.DownloaderOptions
	dl          *torrentstream.Downloader
	paused      bool
	stopped     bool
}

func newManagedDownloads(opts torrentstream.DownloaderOptions) *managedDownloads {
	dl := newTorrentDownloader(opts)
	dl.Resume()
	return &managedDownloads{opts: opts, dl: dl}
}

func (m *managedDownloads) Add(ctx context.Context, req torrentstream.DownloadRequest) (torrentstream.DownloadView, error) {
	m.lifecycleMu.Lock()
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		m.lifecycleMu.Unlock()
		return torrentstream.DownloadView{}, errors.New("磁力下载器已关闭")
	}
	m.paused = false
	var created *torrentstream.Downloader
	if m.dl == nil {
		created = newTorrentDownloader(m.opts)
		m.dl = created
	}
	dl := m.dl
	m.mu.Unlock()
	if created != nil {
		created.Resume()
	}
	m.lifecycleMu.Unlock()
	return dl.Add(ctx, req)
}

func (m *managedDownloads) List() []torrentstream.DownloadView {
	m.mu.Lock()
	dl := m.dl
	m.mu.Unlock()
	if dl != nil {
		return dl.List()
	}
	if m.opts.Store == nil {
		return []torrentstream.DownloadView{}
	}
	recs := m.opts.Store.Downloads()
	out := make([]torrentstream.DownloadView, 0, len(recs))
	for _, rec := range recs {
		v := torrentstream.DownloadView{Download: rec}
		if rec.State == store.DownloadDone {
			v.BytesDone = rec.Size
		}
		out = append(out, v)
	}
	return out
}

func (m *managedDownloads) Remove(id string) (bool, error) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	dl := m.dl
	stopped := m.stopped
	m.mu.Unlock()
	if dl != nil {
		return dl.Remove(id)
	}
	if stopped {
		return false, nil
	}
	return torrentstream.RemoveStoredDownload(m.opts.Store, id)
}

func (m *managedDownloads) ActiveSummary() (active bool, count int, title string) {
	m.mu.Lock()
	paused := m.paused || m.stopped
	dl := m.dl
	m.mu.Unlock()
	if paused || dl == nil {
		return false, 0, ""
	}
	for _, item := range dl.List() {
		if !item.Active() {
			continue
		}
		count++
		if title == "" {
			title = strings.TrimSpace(item.Name)
			if title == "" {
				title = strings.TrimSpace(item.Title)
			}
		}
	}
	return count > 0, count, title
}

func (m *managedDownloads) Suspend() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	m.paused = true
	dl := m.dl
	m.dl = nil
	m.mu.Unlock()
	if dl != nil {
		_ = dl.Close()
	}
}

func (m *managedDownloads) Resume() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.paused = false
	var created *torrentstream.Downloader
	if m.dl == nil {
		created = newTorrentDownloader(m.opts)
		m.dl = created
	}
	m.mu.Unlock()
	if created != nil {
		created.Resume()
	}
}

func (m *managedDownloads) Close() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	m.stopped = true
	dl := m.dl
	m.dl = nil
	m.mu.Unlock()
	if dl != nil {
		return dl.Close()
	}
	return nil
}

func resolveBundledPlugin(executable, root string) (sourceplugin.Bundled, bool) {
	if executable == "" || root == "" {
		return sourceplugin.Bundled{}, false
	}
	if !filepath.IsAbs(executable) || !filepath.IsAbs(root) {
		return sourceplugin.Bundled{}, false
	}
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() {
		return sourceplugin.Bundled{}, false
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return sourceplugin.Bundled{}, false
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return sourceplugin.Bundled{}, false
	}
	schemaInfo, err := os.Stat(filepath.Join(root, "schema", "source-v1.schema.json"))
	if err != nil || !schemaInfo.Mode().IsRegular() {
		return sourceplugin.Bundled{}, false
	}
	return sourceplugin.Bundled{
		Executable: filepath.Clean(executable),
		Root:       filepath.Clean(root),
	}, true
}

// refreshStaleBundledExecutable handles Android app upgrades where the OS
// changes applicationInfo.nativeLibraryDir (e.g. /data/app/~~random==/.../lib/arm64)
// while state.json still points at the previous bundled executable path.
func refreshStaleBundledExecutable(st *store.Store, bundled sourceplugin.Bundled) {
	if st == nil {
		return
	}
	cfg := st.SourcePluginConfig()
	if !cfg.Enabled || cfg.Executable == bundled.Executable {
		return
	}
	if filepath.Base(cfg.Executable) != filepath.Base(bundled.Executable) {
		return
	}
	if _, err := os.Stat(cfg.Executable); err == nil {
		return
	}
	cfg.Executable = bundled.Executable
	if err := st.SetSourcePluginConfig(cfg); err != nil {
		log.Printf("androidsources: 更新捆绑插件路径失败：%v", err)
	}
}
