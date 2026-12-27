//go:build !android && !ios

package main

import (
	"path/filepath"

	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
)

var streamExperiment string

// newTorrentEngine initializes the desktop torrent runtime (legacy rqbit CLI
// with fallback to anacrolix by default; NAGARE_BT_MODE=stream|dual enables nagare-rqbit).
func newTorrentEngine(st *store.Store, cacheDir, dhtCacheDir, runtimeDir, exeDir string, base *streamBaseHolder) (torrentstream.Runtime, error) {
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
			return nil, err
		}
		return engine, nil
	}
	mode := rqbit.CurrentBTMode()
	if mode == rqbit.BTModeStream || mode == rqbit.BTModeDual {
		dataDir := runtimeDir
		if dataDir == "" {
			dataDir = filepath.Dir(cacheDir)
		}
		host, err := rqbit.NewV2RuntimeHost(rqbit.V2RuntimeOptions{
			ExeDir:             exeDir,
			CacheDir:           cacheDir,
			DataDir:            dataDir,
			DownloadListenPort: c.ListenPort,
			PortForwarding:     c.PortForwarding,
			AutoReconcileEmpty: mode == rqbit.BTModeStream,
		})
		if err != nil {
			return nil, err
		}
		streamRT, err := rqbit.NewV2Stream(opts, host, true)
		if err != nil {
			_ = host.Close()
			return nil, err
		}
		return streamRT, nil
	}
	return rqbit.NewOrFallback(opts)
}
