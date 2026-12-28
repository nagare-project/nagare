//go:build !android && !ios

package rqbit

import (
	"context"
	"path/filepath"
	"strings"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

var (
	_ streamLauncher = (*processManager)(nil)
	_ streamLauncher = (*v2StreamLauncher)(nil)
)

type v2StreamLauncher struct {
	host     *V2RuntimeHost
	ownsHost bool
}

func (l *v2StreamLauncher) ensureRunning(ctx context.Context, cfg torrentstream.Config) (string, error) {
	if l.ownsHost {
		l.host.SetListenConfig(cfg.ListenPort, cfg.PortForwarding)
	}
	baseURL, _, _, err := l.host.EnsureStarted(ctx)
	return baseURL, err
}

func (l *v2StreamLauncher) isRunning() bool {
	return l.host.IsRunning()
}

func (l *v2StreamLauncher) liveConfig() (torrentstream.Config, bool) {
	return l.host.LiveConfig()
}

func (l *v2StreamLauncher) stop() error {
	if !l.ownsHost {
		// Never stop a shared dual-mode host from playback SetConfig.
		return nil
	}
	return l.host.Stop()
}

func (l *v2StreamLauncher) close() error {
	if !l.ownsHost {
		return nil
	}
	return l.host.Close()
}

func (l *v2StreamLauncher) isShared() bool {
	return !l.ownsHost
}

// NewV2Stream constructs a playback Backend backed by the /stream namespace of
// a nagare-rqbit V2RuntimeHost. When ownsHost is false (dual mode), Close and
// SetConfig never terminate the shared sidecar serving downloads.
func NewV2Stream(opts Options, host *V2RuntimeHost, ownsHost bool) (*Backend, error) {
	if host == nil {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"新版磁力运行宿主未初始化", "这是 nagare 自身的问题，请反馈")
	}
	if strings.TrimSpace(opts.CacheDir) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbitv2.new",
			"磁力缓存目录未配置", "这是 nagare 自身的问题，请反馈")
	}

	base := opts.StreamBase
	if base == nil {
		base = func() string { return "" }
	}
	cleanCache := filepath.Clean(opts.CacheDir)
	v2CacheRoot := filepath.Join(cleanCache, "rqbit-v2")
	// Scope Backend.cacheDir strictly to playback sidecar subtitles and verify
	// neither ancestor nor leaf is a symlink before purgeCache() deletes children.
	subsCacheDir := filepath.Join(v2CacheRoot, "playback-subs")
	if err := checkNoSymlinkPath(v2CacheRoot); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.new",
			"磁力缓存目录异常", "检查缓存目录权限后重试", err)
	}
	if err := checkNoSymlinkPath(subsCacheDir); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "torrentstream.rqbitv2.new",
			"磁力字幕缓存目录异常", "检查缓存目录权限后重试", err)
	}

	cfg := normalizeConfig(opts.Config)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	trackerDir := filepath.Join(filepath.Dir(cleanCache), "torrent-trackers")
	trackerSync := torrentstream.NewTrackerSyncer(rootCtx, trackerDir)
	if cfg.AutoUpdateTrackers {
		trackerSync.EnsureFresh()
	}

	api := newV2StreamAPI(host.Client)
	launcher := &v2StreamLauncher{host: host, ownsHost: ownsHost}

	b := &Backend{
		cacheDir:         subsCacheDir,
		engineName:       "nagare-rqbit",
		streamBase:       base,
		api:              api,
		proc:             launcher,
		trackerSync:      trackerSync,
		rootCtx:          rootCtx,
		rootCancel:       rootCancel,
		cfg:              cfg,
		fetchTorrent:     fetchTorrentBytes,
		onPlaybackActive: opts.OnPlaybackActive,
	}

	if err := b.purgeCache(); err != nil {
		rootCancel()
		trackerSync.Wait()
		return nil, err
	}
	return b, nil
}
