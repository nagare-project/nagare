//go:build !android && !ios

package main

import (
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
)

var streamExperiment string

// newTorrentEngine initializes the desktop torrent runtime (rqbit sidecar with
// transparent fallback to built-in anacrolix).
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
	return rqbit.NewOrFallback(opts)
}
