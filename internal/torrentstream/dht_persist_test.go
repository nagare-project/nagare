package torrentstream

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyTorrentHardeningIdentityAndDesktopLimits(t *testing.T) {
	prevAndroid := isAndroidRuntime
	isAndroidRuntime = func() bool { return false }
	t.Cleanup(func() { isAndroidRuntime = prevAndroid })

	tc := torrent.NewDefaultClientConfig()
	applyTorrentHardening(tc, hardeningOptions{Version: "", Seeding: true})
	assert.Equal(t, "-NG0100-", tc.Bep20)
	assert.Equal(t, "Nagare dev", tc.ExtendedHandshakeClientVersion)
	assert.Equal(t, "Nagare", tc.UpnpID)
	assert.True(t, tc.Seed)
	assert.False(t, tc.NoUpload)
	assert.Equal(t, 80, tc.EstablishedConnsPerTorrent)
	assert.Equal(t, 40, tc.HalfOpenConnsPerTorrent)
	assert.Equal(t, 80, tc.TotalHalfOpenConns)
	assert.Equal(t, int64(128<<20), tc.MaxUnverifiedBytes)

	tcVersioned := torrent.NewDefaultClientConfig()
	applyTorrentHardening(tcVersioned, hardeningOptions{Version: "0.9.5", Seeding: false})
	assert.Equal(t, "Nagare 0.9.5", tcVersioned.ExtendedHandshakeClientVersion)
	assert.False(t, tcVersioned.Seed)
	assert.False(t, tcVersioned.NoUpload)
}

func TestApplyTorrentHardeningAndroidThrottling(t *testing.T) {
	prevAndroid := isAndroidRuntime
	isAndroidRuntime = func() bool { return true }
	t.Cleanup(func() { isAndroidRuntime = prevAndroid })

	// Engine config on Android
	tc := torrent.NewDefaultClientConfig()
	applyTorrentHardening(tc, hardeningOptions{Version: "1.2.3", Seeding: false})
	assert.Equal(t, "-NG0100-", tc.Bep20)
	assert.Equal(t, "Nagare 1.2.3", tc.ExtendedHandshakeClientVersion)
	assert.Equal(t, "Nagare", tc.UpnpID)
	assert.Equal(t, 50, tc.EstablishedConnsPerTorrent)
	assert.Equal(t, 25, tc.HalfOpenConnsPerTorrent)
	assert.Equal(t, 50, tc.TotalHalfOpenConns)
	require.NotNil(t, tc.DialRateLimiter)
	assert.Equal(t, androidDialRateLimit, tc.DialRateLimiter.Limit())
	assert.Equal(t, androidDialRateBurst, tc.DialRateLimiter.Burst())
	assert.Equal(t, int64(64<<20), tc.MaxUnverifiedBytes)

	// Downloader config on Android also gets throttled
	dtc := newDownloadClientConfigWithOptions(false, "1.2.3", nil, nil)
	assert.Equal(t, "-NG0100-", dtc.Bep20)
	assert.Equal(t, "Nagare 1.2.3", dtc.ExtendedHandshakeClientVersion)
	assert.Equal(t, "Nagare", dtc.UpnpID)
	assert.False(t, dtc.NoUpload)
	assert.Equal(t, 50, dtc.EstablishedConnsPerTorrent)
	assert.Equal(t, 25, dtc.HalfOpenConnsPerTorrent)
	assert.Equal(t, 50, dtc.TotalHalfOpenConns)
	require.NotNil(t, dtc.DialRateLimiter)
	assert.Equal(t, androidDialRateLimit, dtc.DialRateLimiter.Limit())
	assert.Equal(t, androidDialRateBurst, dtc.DialRateLimiter.Burst())
	assert.Equal(t, int64(64<<20), dtc.MaxUnverifiedBytes)
}

func TestDownloaderAndEngineWireHardeningOptions(t *testing.T) {
	prevAndroid := isAndroidRuntime
	isAndroidRuntime = func() bool { return false }
	t.Cleanup(func() { isAndroidRuntime = prevAndroid })

	dtc := newDownloadClientConfigWithOptions(false, "2.0.0", nil, nil)
	assert.Equal(t, "-NG0100-", dtc.Bep20)
	assert.Equal(t, "Nagare 2.0.0", dtc.ExtendedHandshakeClientVersion)
	assert.Equal(t, "Nagare", dtc.UpnpID)
	assert.False(t, dtc.Seed)
	assert.False(t, dtc.NoUpload)

	dhtDir := filepath.Join(t.TempDir(), "custom-dht")
	cacheDir := filepath.Join(t.TempDir(), "torrent")
	engine, err := New(Options{
		CacheDir:    cacheDir,
		DHTCacheDir: dhtDir,
		Version:     "2.0.0",
		Config:      Config{ListenPort: 0},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, engine.Close()) })

	assert.Equal(t, "2.0.0", engine.version)
	assert.Equal(t, dhtDir, engine.dhtStore.dir)

	d := NewDownloader(DownloaderOptions{Version: "2.0.0"})
	t.Cleanup(func() { require.NoError(t, d.Close()) })
	assert.Equal(t, "2.0.0", d.opts.Version)
	assert.NotNil(t, d.blocklist)
	assert.NotNil(t, d.peerFilter)
}

func TestDHTNodeStoreRoundTripCapAndCorruptReset(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "torrent-dht")
	store := newDHTNodeStore(dir)

	// Missing file returns nil without error.
	assert.Nil(t, store.Load())

	// Build > 256 nodes including duplicates, IPv4-mapped IPv6, and invalid entries.
	raw := make([]string, 0, 310)
	raw = append(raw,
		"",
		"not-a-host-port",
		"1.2.3.4:0",
		"0.0.0.0:6881",
		"1.2.3.4:70000",
		"[::ffff:198.51.100.1]:6881",
		"198.51.100.1:6881", // duplicate of ::ffff:198.51.100.1
	)
	for i := 2; i <= 290; i++ {
		raw = append(raw, fmt.Sprintf("198.51.%d.%d:6881", i/256, i%256))
	}

	require.NoError(t, store.Save(raw))

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	fInfo, err := os.Stat(filepath.Join(dir, dhtNodesFileName))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fInfo.Mode().Perm())

	loaded := store.Load()
	require.Len(t, loaded, maxPersistedDHTNodes)
	assert.Equal(t, "198.51.100.1:6881", loaded[0])

	// Empty save does not wipe existing persisted nodes.
	require.NoError(t, store.Save(nil))
	assert.Len(t, store.Load(), maxPersistedDHTNodes)

	// Corrupt JSON auto-resets without error.
	require.NoError(t, os.WriteFile(filepath.Join(dir, dhtNodesFileName), []byte("{corrupt-json"), 0o600))
	assert.Nil(t, store.Load())
	_, statErr := os.Stat(filepath.Join(dir, dhtNodesFileName))
	assert.True(t, os.IsNotExist(statErr), "corrupt nodes.json should be removed on reset")
}

func TestDHTNodeStoreConfiguresStartingNodesAndSurvivesPurgeCache(t *testing.T) {
	parent := t.TempDir()
	// Trailing slash on CacheDir must still place DHT & tracker dirs outside e.cacheDir.
	cacheDir := filepath.Join(parent, "torrent") + string(filepath.Separator)
	expectedDHTDir := filepath.Join(parent, "torrent-dht")

	// Pre-seed saved nodes before Engine starts.
	preStore := newDHTNodeStore(expectedDHTDir)
	require.NoError(t, preStore.Save([]string{"198.51.100.10:6881", "203.0.113.20:6882"}))

	engine, err := New(Options{
		CacheDir: cacheDir,
		Config:   Config{ListenPort: 0},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, engine.Close()) })

	// Verify purgeCache did not wipe nodes.json.
	require.NoError(t, engine.ClearCache())
	assert.Equal(t, []string{"198.51.100.10:6881", "203.0.113.20:6882"}, preStore.Load())

	// Verify ConfigureClient merges saved nodes with default bootstrap nodes.
	tc := torrent.NewDefaultClientConfig()
	tc.DhtStartingNodes = func(string) dht.StartingNodesGetter {
		return func() ([]dht.Addr, error) {
			return []dht.Addr{
				dht.NewAddr(&net.UDPAddr{IP: net.ParseIP("198.51.100.10"), Port: 6881}), // dup
				dht.NewAddr(&net.UDPAddr{IP: net.ParseIP("192.0.2.99"), Port: 6883}),
			}, nil
		}
	}
	engine.dhtStore.ConfigureClient(tc)

	sc := &dht.ServerConfig{StartingNodes: tc.DhtStartingNodes("udp4")}
	tc.ConfigureAnacrolixDhtServer(sc)
	addrs, err := sc.StartingNodes()
	require.NoError(t, err)
	got := make([]string, 0, len(addrs))
	for _, a := range addrs {
		got = append(got, a.String())
	}
	assert.Equal(t, []string{"198.51.100.10:6881", "203.0.113.20:6882", "192.0.2.99:6883"}, got)
}
