//go:build !android && !ios

package rqbit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

func TestV2ClientBindPortRejectsMismatchedPort(t *testing.T) {
	c := NewV2Client("inst-port", "secret-token-0123456789abcdef0123456789abcdef")
	t.Cleanup(c.CloseIdle)
	require.NoError(t, c.BindPort(43121))

	_, err := c.Health(context.Background(), "http://127.0.0.1:43122")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match bound port")

	_, err = c.OpenStream(context.Background(), http.MethodGet, "http://127.0.0.1:43121", 0, 0, "", "admin")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid stream role")
}

func TestV2RuntimeHostRejectsRelativeAndSymlinkPaths(t *testing.T) {
	tmp := t.TempDir()
	_, err := NewV2RuntimeHost(V2RuntimeOptions{CacheDir: "rel/cache", DataDir: tmp})
	require.Error(t, err)
	_, err = NewV2RuntimeHost(V2RuntimeOptions{CacheDir: tmp, DataDir: "   "})
	require.Error(t, err)

	host, err := NewV2RuntimeHost(V2RuntimeOptions{CacheDir: tmp, DataDir: tmp})
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Close() })
	assert.False(t, host.IsRunning())

	// Symlink at <cache>/rqbit-v2/playback-subs must be rejected by NewV2Stream without touching target.
	victim := filepath.Join(tmp, "victim")
	require.NoError(t, os.MkdirAll(victim, 0o700))
	sentinel := filepath.Join(victim, "keep.txt")
	require.NoError(t, os.WriteFile(sentinel, []byte("keep"), 0o600))

	v2Root := filepath.Join(tmp, "rqbit-v2")
	require.NoError(t, os.MkdirAll(v2Root, 0o700))
	require.NoError(t, os.Symlink(victim, filepath.Join(v2Root, "playback-subs")))

	_, err = NewV2Stream(Options{Options: torrentstream.Options{CacheDir: tmp}}, host, false)
	require.Error(t, err)
	data, readErr := os.ReadFile(sentinel)
	require.NoError(t, readErr)
	assert.Equal(t, "keep", string(data))
}

func TestV2PlaybackLeaseHookPreventsOutOfOrderCallbacks(t *testing.T) {
	type leaseEvent struct {
		active bool
		gen    uint64
	}
	var mu sync.Mutex
	var events []leaseEvent

	b := &Backend{
		rootCtx:  context.Background(),
		cacheDir: t.TempDir(),
		onPlaybackActive: func(active bool, gen uint64) {
			mu.Lock()
			events = append(events, leaseEvent{active: active, gen: gen})
			mu.Unlock()
		},
	}

	s := b.newSession(playbackTrace{started: time.Now()}, "magnet:?xt=urn:btih:"+testInfohash, "", nil, nil, nil, "", testInfohash, "show")
	// Simulate concurrent Stop before delayed true arrives: once closed, true must be ignored.
	b.Stop()
	notifyPlaybackLease(b, s, true, s.leaseGen)
	// Duplicate false must also be ignored.
	notifyPlaybackLease(b, s, false, s.leaseGen)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []leaseEvent{{active: true, gen: 1}, {active: false, gen: 1}}, events)
}

func TestV2StreamAPISerializesMutations(t *testing.T) {
	const secretToken = "tok-serial-0123456789abcdef0123456789abcdef0123"
	var mu sync.Mutex
	var gens []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gens = append(gens, r.Header.Get(V2GenerationHeader))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	v2c := NewV2Client("inst-serial", secretToken)
	t.Cleanup(v2c.CloseIdle)
	api := newV2StreamAPI(func() *V2Client { return v2c })

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				_ = updateOnlyFilesWithHash(context.Background(), api, srv.URL, 0, []int{0}, testInfohash)
			} else {
				_ = deleteTorrentWithHash(context.Background(), api, srv.URL, 0, testInfohash)
			}
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, gens, 8)
	// Because mutMu serializes gen assignment with HTTP dispatch, server observes strictly 1..8.
	assert.Equal(t, []string{"1", "2", "3", "4", "5", "6", "7", "8"}, gens)
}
