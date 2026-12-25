package torrentstream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrackerSyncFetchParseFilterAndLimits(t *testing.T) {
	var hits atomic.Int32
	var oversized atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if oversized.Load() {
			_, _ = w.Write(make([]byte, maxTrackerResponseBytes+64))
			return
		}
		var b strings.Builder
		b.WriteString("# public trackers\n")
		b.WriteString("ftp://bad.example/announce\n")
		b.WriteString("file:///etc/passwd\n")
		b.WriteString("https://user:secret@bad.example/announce\n")
		b.WriteString("https://private.example/announce.php?passkey=deadbeef\n")
		b.WriteString("https://private.example/announce?authkey=123456\n")
		b.WriteString("https://private.example/0123456789abcdef0123456789abcdef/announce\n")
		for i := 0; i < 120; i++ {
			fmt.Fprintf(&b, "udp://tracker%03d.example:1337/announce\n", i)
		}
		_, _ = w.Write([]byte(b.String()))
	}))
	defer srv.Close()

	prevURL := defaultPublicTrackerListURL
	defaultPublicTrackerListURL = srv.URL + "/best.txt"
	t.Cleanup(func() { defaultPublicTrackerListURL = prevURL })

	cacheDir := filepath.Join(t.TempDir(), "torrent-trackers")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Unix(1_700_000_000, 0)
	syncer := newTrackerSyncer(ctx, cacheDir)
	syncer.now = func() time.Time { return now }
	syncer.httpClient = srv.Client()

	syncer.EnsureFresh()
	syncer.Wait()
	assert.Equal(t, int32(1), hits.Load())

	got := syncer.Trackers()
	require.Len(t, got, maxTrackers, "must cap at 100 trackers")
	assert.Equal(t, "udp://tracker000.example:1337/announce", got[0])
	for _, tr := range got {
		assert.NotContains(t, tr, "passkey")
		assert.NotContains(t, tr, "authkey")
		assert.NotContains(t, tr, "announce.php")
		assert.NotContains(t, tr, "user:secret")
	}

	// 24h cache hit on a new instance within TTL avoids HTTP call.
	syncer2 := newTrackerSyncer(ctx, cacheDir)
	syncer2.now = func() time.Time { return now.Add(23 * time.Hour) }
	syncer2.httpClient = srv.Client()
	syncer2.EnsureFresh()
	syncer2.Wait()
	assert.Equal(t, int32(1), hits.Load(), "24h cache hit should skip network fetch")
	assert.Len(t, syncer2.Trackers(), maxTrackers)

	// Stale cache (>= 24h) triggers refresh; > 1 MiB response is rejected without losing existing cache.
	oversized.Store(true)
	syncer2.now = func() time.Time { return now.Add(25 * time.Hour) }
	syncer2.EnsureFresh()
	syncer2.Wait()
	assert.Equal(t, int32(2), hits.Load())
	assert.Len(t, syncer2.Trackers(), maxTrackers)
}

func TestTrackerSyncNetworkErrorAndCorruptCacheFallBackToDefaults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	prevURL := defaultPublicTrackerListURL
	defaultPublicTrackerListURL = srv.URL + "/best.txt"
	t.Cleanup(func() { defaultPublicTrackerListURL = prevURL })

	cacheDir := filepath.Join(t.TempDir(), "torrent-trackers")
	require.NoError(t, os.MkdirAll(cacheDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cacheDir, trackerCacheFileName), []byte("{bad-json"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	syncer := newTrackerSyncer(ctx, cacheDir)
	syncer.httpClient = srv.Client()
	syncer.EnsureFresh()
	syncer.Wait()

	_, statErr := os.Stat(filepath.Join(cacheDir, trackerCacheFileName))
	assert.True(t, os.IsNotExist(statErr), "corrupt tracker cache should be auto-reset")
	assert.Equal(t, DefaultTrackers, syncer.Trackers())
	assert.Len(t, syncer.Trackers(), 16)
}

func TestEngineAutoUpdateTrackersNonBlockingAndSkipsPrivateTorrents(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	prevURL := defaultPublicTrackerListURL
	defaultPublicTrackerListURL = srv.URL + "/best.txt"
	t.Cleanup(func() { defaultPublicTrackerListURL = prevURL })

	parent := t.TempDir()
	cacheDir := filepath.Join(parent, "torrent")
	trackerDir := filepath.Join(parent, "torrent-trackers")
	require.NoError(t, os.MkdirAll(trackerDir, 0o700))

	// New must return immediately without blocking on slow tracker sync.
	start := time.Now()
	engine, err := New(Options{
		CacheDir: cacheDir,
		Config: Config{
			ListenPort:         0,
			AutoUpdateTrackers: true,
		},
	})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "Engine.New must not block on tracker sync")

	// ClearCache must not remove sibling torrent-trackers cache dir.
	require.NoError(t, engine.ClearCache())
	_, err = os.Stat(trackerDir)
	assert.NoError(t, err)

	// Public torrent gets fallback DefaultTrackers while fetch hasn't completed.
	pub := engine.trackersForAdd(&metainfo.Info{})
	assert.Equal(t, DefaultTrackers, pub)

	// BEP 27 private torrent NEVER receives public trackers.
	priv := engine.trackersForAdd(&metainfo.Info{Private: boolPtr(true)})
	assert.Nil(t, priv)

	close(release)
	require.NoError(t, engine.Close())
}
