//go:build !android && !ios

package rqbit

import (
	"context"
	"path/filepath"
	"strings"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// New creates a new rqbit sidecar Runtime after verifying binary discovery and health.
func New(opts Options) (*Backend, error) {
	if strings.TrimSpace(opts.CacheDir) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.rqbit.new",
			"磁力缓存目录未配置", "这是 nagare 自身的问题，请反馈")
	}
	opts.CacheDir = filepath.Clean(opts.CacheDir)

	binPath, err := DetectBinary(opts.BinaryPath, opts.ExeDir)
	if err != nil {
		return nil, err
	}

	healthTimeout := opts.HealthTimeout
	if healthTimeout <= 0 {
		healthTimeout = defaultHealthTimeout
	}
	hCtx, hCancel := context.WithTimeout(context.Background(), healthTimeout)
	err = checkBinaryVersion(hCtx, binPath)
	hCancel()
	if err != nil {
		return nil, err
	}

	base := opts.StreamBase
	if base == nil {
		base = func() string { return "" }
	}
	runtimeDir := opts.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = filepath.Join(filepath.Dir(opts.CacheDir), "rqbit-runtime")
	}

	cfg := normalizeConfig(opts.Config)
	api := newAPIClient()
	pm := newProcessManager(binPath, opts.CacheDir, runtimeDir, opts.ExtraArgs, opts.StartupTimeout, defaultProbeReady)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	trackerDir := filepath.Join(filepath.Dir(opts.CacheDir), "torrent-trackers")
	trackerSync := torrentstream.NewTrackerSyncer(rootCtx, trackerDir)
	if cfg.AutoUpdateTrackers {
		trackerSync.EnsureFresh()
	}

	b := &Backend{
		cacheDir:         opts.CacheDir,
		engineName:       "rqbit",
		streamBase:       base,
		api:              api,
		proc:             pm,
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
