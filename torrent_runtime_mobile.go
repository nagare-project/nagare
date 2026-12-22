//go:build android || ios

package main

import (
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// newTorrentEngine initializes the mobile torrent runtime using the built-in Go engine.
func newTorrentEngine(st *store.Store, cacheDir, dhtCacheDir, _ string, _ string, base *streamBaseHolder) (torrentstream.Runtime, error) {
	c := st.TorrentConfig()
	eng, err := torrentstream.New(torrentstream.Options{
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
	})
	if err != nil {
		return nil, err
	}
	return eng, nil
}
