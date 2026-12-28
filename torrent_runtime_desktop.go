//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
	"github.com/nagare-project/nagare/internal/torrentstream/transfer"
)

var streamExperiment string

// newTorrentEngine initializes the desktop torrent runtime (defaults to nagare-rqbit dual
// mode when bundled, falling back to legacy rqbit/anacrolix if missing or when NAGARE_BT_MODE=legacy).
func newTorrentEngine(st *store.Store, cacheDir, dhtCacheDir, runtimeDir, exeDir string, base *streamBaseHolder) (torrentstream.Runtime, error) {
	eng, host, err := newTorrentEngineWithHost(st, cacheDir, dhtCacheDir, runtimeDir, filepath.Dir(cacheDir), exeDir, base)
	if err != nil {
		return nil, err
	}
	if host != nil {
		// Standalone callers that don't manage the shared host close it via engine wrapper.
		return &hostOwnedRuntime{Runtime: eng, host: host}, nil
	}
	return eng, nil
}

type hostOwnedRuntime struct {
	torrentstream.Runtime
	host *rqbit.V2RuntimeHost
}

func (r *hostOwnedRuntime) Close() error {
	err := r.Runtime.Close()
	if hErr := r.host.Close(); err == nil {
		err = hErr
	}
	return err
}

func resolveDesktopBTMode(exeDir string) rqbit.BTMode {
	raw := strings.TrimSpace(os.Getenv(rqbit.EnvBTMode))
	mode := rqbit.ParseBTMode(raw)
	if raw == "" && (mode == rqbit.BTModeDual || mode == rqbit.BTModeStream) {
		if env := strings.TrimSpace(os.Getenv("NAGARE_RQBIT_V2_BIN")); env != "" {
			if _, err := rqbit.DetectV2Binary("", exeDir); err != nil {
				log.Printf("磁力引擎：未检测到 nagare-rqbit（%v），自动回退 legacy 模式", err)
				return rqbit.BTModeLegacy
			}
			return mode
		}
		if _, err := rqbit.DetectBundledV2Binary(exeDir); err != nil {
			log.Printf("磁力引擎：未检测到内置 nagare-rqbit（%v），自动回退 legacy 模式", err)
			return rqbit.BTModeLegacy
		}
	}
	return mode
}

func newTorrentEngineWithHost(st *store.Store, cacheDir, dhtCacheDir, runtimeDir, dataDir, exeDir string, base *streamBaseHolder) (torrentstream.Runtime, *rqbit.V2RuntimeHost, error) {
	c := st.TorrentConfig()
	opts := rqbit.Options{
		Options: torrentstream.Options{
			CacheDir:    cacheDir,
			DHTCacheDir: dhtCacheDir,
			Version:     version,
			StreamBase:  base.get,
			Config: torrentstream.Config{
				Seeding:            c.Seeding,
				Trackers:           torrentstream.EffectiveTrackers(!c.DisableDefaultTrackers, c.Trackers),
				AutoUpdateTrackers: !c.DisableAutoUpdateTrackers,
				PeerFilterRuleURL:  c.PeerFilterRuleURL,
				PortForwarding:     c.PortForwarding,
				ListenPort:         c.ListenPort,
			},
		},
		ExeDir:     exeDir,
		RuntimeDir: runtimeDir,
	}
	if streamExperiment == "focused" {
		opts.FocusedStartup = true
		engine, err := torrentstream.New(opts.Options)
		if err != nil {
			return nil, nil, err
		}
		return engine, nil, nil
	}
	mode := resolveDesktopBTMode(exeDir)
	if mode == rqbit.BTModeStream || mode == rqbit.BTModeDual {
		if dataDir == "" {
			dataDir = filepath.Dir(cacheDir)
		}
		library.RegisterExcludedDir(filepath.Join(filepath.Clean(dataDir), "rqbit-v2"))
		library.RegisterExcludedDir(filepath.Join(filepath.Clean(cacheDir), "rqbit-v2"))
		host, err := rqbit.NewV2RuntimeHost(rqbit.V2RuntimeOptions{
			ExeDir:             exeDir,
			CacheDir:           cacheDir,
			DataDir:            dataDir,
			DownloadListenPort: c.ListenPort,
			PortForwarding:     c.PortForwarding,
			AutoReconcileEmpty: mode == rqbit.BTModeStream,
		})
		if err != nil {
			return nil, nil, err
		}
		ownsHost := mode == rqbit.BTModeStream
		streamRT, err := rqbit.NewV2Stream(opts, host, ownsHost)
		if err != nil {
			_ = host.Close()
			return nil, nil, err
		}
		if ownsHost {
			return streamRT, nil, nil
		}
		return streamRT, host, nil
	}
	rt, err := rqbit.NewOrFallback(opts)
	return rt, nil, err
}

func newDesktopDownloadService(
	dataDir string,
	legacy *torrentstream.Downloader,
	v2Host *rqbit.V2RuntimeHost,
	streamRT torrentstream.Runtime,
	rootFn func() string,
	includeDownloadsAndWait func(ctx context.Context, root string) error,
	trackersFn func() []string,
	closeTrackers func(),
) downloadService {
	// Always protect any private rqbit-v2 data/staging directory from library scanning
	// regardless of active BT mode (covers dual, stream, and legacy rollback).
	if strings.TrimSpace(dataDir) != "" {
		library.RegisterExcludedDir(filepath.Join(filepath.Clean(dataDir), "rqbit-v2"))
	}
	if v2Host != nil {
		library.RegisterExcludedDir(v2Host.DownloadDir())
	}
	var legacyAPI transfer.LegacyDownloader
	if legacy != nil {
		legacyAPI = legacy
	}
	mode := rqbit.CurrentBTMode()
	if mode == rqbit.BTModeDual && v2Host != nil {
		st, stErr := transfer.OpenStore(dataDir, false)
		if stErr != nil {
			log.Printf("磁力新版数据库打开失败，已禁用新增下载：%v", stErr)
		}
		adapter := transfer.NewV2DownloadAdapter(func(ctx context.Context) (string, *rqbit.V2Client, error) {
			u, c, _, err := v2Host.EnsureStarted(ctx)
			return u, c, err
		})
		arbiter := transfer.NewRateLimitArbiter(func(target transfer.RateLimitTarget) {
			if target.PauseDownload {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			u, c, _, err := v2Host.EnsureStarted(ctx)
			if err != nil {
				log.Printf("磁力限速：无法连接下载引擎：%v", err)
				return
			}
			if err := c.SetDownloadRateLimit(ctx, u, rqbit.V2RateLimitRequest{
				DownloadBPS: target.DownBps,
				UploadBPS:   target.UpBps,
			}); err != nil {
				log.Printf("磁力限速：下发限速失败：%v", err)
			}
		})
		mgr, err := transfer.NewManager(transfer.ManagerOptions{
			Store:                   st,
			StoreErr:                stErr,
			Legacy:                  legacyAPI,
			Engine:                  adapter,
			Root:                    rootFn,
			IncludeDownloadsAndWait: includeDownloadsAndWait,
			EnableNewV2Adds:         stErr == nil,
			StagingBaseDir:          v2Host.DownloadDir(),
			RateLimitArbiter:        arbiter,
			Trackers:                trackersFn,
			OnClose: func() {
				v2Host.SetOnStartReconcile(nil)
				if closeTrackers != nil {
					closeTrackers()
				}
			},
		})
		if err != nil {
			if closeTrackers != nil {
				closeTrackers()
			}
			if st != nil {
				_ = st.Close()
			}
			// Fail closed: never drop to bare legacy when v2 store state is uncertain.
			log.Printf("磁力组合下载管理器初始化失败，已暂停新增下载：%v", err)
			if fc, fcErr := transfer.NewManager(transfer.ManagerOptions{
				StoreErr:        err,
				Legacy:          legacyAPI,
				Root:            rootFn,
				EnableNewV2Adds: false,
			}); fcErr == nil {
				fc.Resume()
				return fc
			}
			if legacy != nil {
				legacy.Resume()
			}
			return legacy
		}
		if st != nil {
			v2Host.SetOnStartReconcile(func(ctx context.Context, baseURL string, client *rqbit.V2Client, instance string) error {
				if mgr.IsClosed() {
					return transfer.ErrClosed
				}
				mgr.ResetEngineCache()
				jobs, err := st.ListJobs(ctx)
				if err != nil {
					return err
				}
				legacyHashes := map[string]struct{}{}
				if legacyAPI != nil {
					for _, lv := range legacyAPI.List() {
						legacyHashes[strings.ToLower(strings.TrimSpace(lv.ID))] = struct{}{}
					}
				}
				permits := make([]rqbit.V2ReconcilePermit, 0, len(jobs))
				for _, j := range jobs {
					if j.Phase == transfer.PhaseDone || j.Phase == transfer.PhaseRemoving {
						continue
					}
					ih := strings.ToLower(strings.TrimSpace(j.InfoHash))
					if ih == "" {
						continue
					}
					if _, dup := legacyHashes[ih]; dup {
						continue
					}
					wanted := transfer.WantedPause
					if j.Wanted == transfer.WantedRun && (j.Phase == transfer.PhaseDownloading || j.Phase == transfer.PhaseChecking) {
						wanted = transfer.WantedRun
					}
					permits = append(permits, rqbit.V2ReconcilePermit{
						JobID:      j.ID,
						InfoHash:   ih,
						Generation: j.Generation,
						Wanted:     wanted,
					})
				}
				_, err = client.Reconcile(ctx, baseURL, rqbit.V2ReconcileRequest{
					Instance: instance,
					Permits:  permits,
				})
				return err
			})
		}
		if hook, ok := streamRT.(interface {
			SetOnPlaybackActive(func(active bool, gen uint64))
		}); ok {
			hook.SetOnPlaybackActive(mgr.OnPlaybackLease)
		}
		mgr.Resume()
		if st != nil {
			mgr.RunStartupReconcile(adapter.ListInfoHashes)
		}
		return mgr
	}

	// Legacy / stream rollback compatibility: if a previous v2 tasks.sqlite exists,
	// mount it read-only so existing v2 jobs remain visible after rolling back to legacy.
	roStore, roErr := transfer.OpenStore(dataDir, true)
	if roErr == nil && roStore != nil {
		mgr, err := transfer.NewManager(transfer.ManagerOptions{
			Store:           roStore,
			Legacy:          legacyAPI,
			Root:            rootFn,
			EnableNewV2Adds: false,
			AllowReadOnlyV2: true,
		})
		if err == nil {
			if closeTrackers != nil {
				closeTrackers()
			}
			log.Print("磁力下载：检测到既有 v2 任务数据库，已以只读兼容模式挂载")
			mgr.Resume()
			return mgr
		}
		_ = roStore.Close()
		roErr = err
	}
	if roErr != nil && !errors.Is(roErr, fs.ErrNotExist) {
		log.Printf("磁力下载：读取既有 v2 任务数据库失败，已暂停新增下载以防止重复写入：%v", roErr)
		if mgr, err := transfer.NewManager(transfer.ManagerOptions{
			StoreErr:        roErr,
			Legacy:          legacyAPI,
			Root:            rootFn,
			EnableNewV2Adds: false,
		}); err == nil {
			if closeTrackers != nil {
				closeTrackers()
			}
			mgr.Resume()
			return mgr
		}
	}
	if legacy != nil {
		legacy.Resume()
	}
	if closeTrackers != nil {
		closeTrackers()
	}
	return legacy
}
