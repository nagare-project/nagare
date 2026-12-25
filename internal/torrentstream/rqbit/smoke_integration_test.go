//go:build rqbitsmoke && !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

func resolveSmokeRqbitBinary(t *testing.T) string {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv(envBinaryPath)); env != "" {
		require.True(t, isRegularExecutable(env),
			"%s=%q is missing or not executable", envBinaryPath, env)
		abs, err := cleanAbs(env)
		require.NoError(t, err)
		return abs
	}

	candidates := []string{
		filepath.Join("..", "..", "..", "dist", "rqbit", rqbitBinaryName()),
		filepath.Join("..", "..", "..", "dist", "rqbit", "MacOS_universal", rqbitBinaryName()),
		filepath.Join("..", "..", "..", "dist", "rqbit", "Linux_x86_64", rqbitBinaryName()),
		filepath.Join("..", "..", "..", "dist", "rqbit", "Linux_arm64", rqbitBinaryName()),
		filepath.Join("..", "..", "..", "dist", "rqbit", "Windows_x86_64", rqbitBinaryName()),
	}
	for _, c := range candidates {
		if isRegularExecutable(c) {
			abs, err := cleanAbs(c)
			require.NoError(t, err)
			return abs
		}
	}

	t.Fatalf("real rqbit binary not found for -tags rqbitsmoke: set %s or run `scripts/release/fetch-rqbit.sh %s %s`",
		envBinaryPath, runtime.GOOS, runtime.GOARCH)
	return ""
}

func smokePayload(size int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	buf := make([]byte, size)
	var word [8]byte
	for i := 0; i < len(buf); i += len(word) {
		binary.LittleEndian.PutUint64(word[:], rng.Uint64())
		copy(buf[i:], word[:])
	}
	return buf
}

func startLoopbackSeeder(t *testing.T, payload []byte, fileName, announceURL string) ([]byte, string, int) {
	t.Helper()

	seedDir := t.TempDir()
	filePath := filepath.Join(seedDir, fileName)
	require.NoError(t, os.WriteFile(filePath, payload, 0o600))

	info := metainfo.Info{PieceLength: 256 * 1024}
	require.NoError(t, info.BuildFromFilePath(filePath))
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)

	mi := &metainfo.MetaInfo{
		InfoBytes: infoBytes,
		Announce:  announceURL,
	}
	mi.SetDefaults()

	var rawBuf bytes.Buffer
	require.NoError(t, mi.Write(&rawBuf))

	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = seedDir
	cfg.Seed = true
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.DisablePEX = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	cfg.ListenPort = 0
	cfg.Slogger = slog.New(slog.DiscardHandler)
	cfg.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   seedDir,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})

	client, err := torrent.NewClient(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { client.Close() })

	tor, err := client.AddTorrent(mi)
	require.NoError(t, err)
	<-tor.GotInfo()
	require.NoError(t, tor.VerifyData())
	require.Zero(t, tor.BytesMissing())

	port := client.LocalPort()
	require.Positive(t, port)
	return rawBuf.Bytes(), mi.HashInfoBytes().HexString(), port
}

func TestSmokeRealRqbitLoopbackStreaming(t *testing.T) {
	binPath := resolveSmokeRqbitBinary(t)

	const payloadSize = 18*1024*1024 + 137 // >2 MiB start gate and >16 MiB Hash16M with unaligned tail
	payload1 := smokePayload(payloadSize, 42)
	payload2 := smokePayload(payloadSize, 99)

	var activeSeederPort atomic.Int32
	var announceHits atomic.Int32
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/announce" {
			http.NotFound(w, r)
			return
		}
		announceHits.Add(1)
		p := int(activeSeederPort.Load())
		var peers any
		if r.URL.Query().Get("compact") == "0" {
			peers = []map[string]any{{"ip": "127.0.0.1", "port": p}}
		} else {
			compact := make([]byte, 6)
			copy(compact[:4], net.IPv4(127, 0, 0, 1).To4())
			binary.BigEndian.PutUint16(compact[4:6], uint16(p))
			peers = compact
		}
		resp := map[string]any{
			"interval":   10,
			"complete":   1,
			"incomplete": 0,
			"peers":      peers,
		}
		encoded, err := bencode.Marshal(resp)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(tracker.Close)

	torrentBytes1, infohash1, port1 := startLoopbackSeeder(t, payload1, "[Smoke][Test Show][01][1080p].mkv", tracker.URL+"/announce")
	torrentBytes2, infohash2, port2 := startLoopbackSeeder(t, payload2, "[Smoke][Test Show][02][1080p].mp4", tracker.URL+"/announce")

	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache", "torrent")
	dhtDir := filepath.Join(root, "cache", "torrent-dht")
	runtimeDir := filepath.Join(root, "runtime")
	require.NoError(t, os.MkdirAll(dhtDir, 0o700))
	dhtSentinel := filepath.Join(dhtDir, "nodes.json")
	require.NoError(t, os.WriteFile(dhtSentinel, []byte(`{"nodes":[]}`), 0o600))

	rqbitListenPort, err := allocateLoopbackPort()
	require.NoError(t, err)

	b, err := New(Options{
		Options: torrentstream.Options{
			CacheDir:    cacheDir,
			DHTCacheDir: dhtDir,
			Version:     "smoke-test",
			StreamBase:  func() string { return "http://127.0.0.1:8590/stream/smokecap" },
			Config: torrentstream.Config{
				ListenPort:     rqbitListenPort,
				PortForwarding: false,
			},
		},
		BinaryPath: binPath,
		RuntimeDir: runtimeDir,
		ExtraArgs:  []string{"--disable-dht", "--disable-lsd", "--ipv4-only"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })

	var activeTorrentBytes atomic.Value
	b.fetchTorrent = func(context.Context, string) ([]byte, error) {
		return activeTorrentBytes.Load().([]byte), nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Playback #1 (.mkv)
	activeSeederPort.Store(int32(port1))
	activeTorrentBytes.Store(torrentBytes1)

	start := time.Now()
	res, err := b.Prepare(ctx, torrentstream.PrepareRequest{
		TorrentURL: "https://loopback.test/smoke1.torrent",
		FileIndex:  -1,
	})
	require.NoError(t, err)
	require.False(t, res.NeedSelection)
	require.NotNil(t, res.Source)
	prepareDur := time.Since(start)
	live := b.currentSession()
	live.mu.Lock()
	base, taskID := live.baseURL, live.torrentID
	live.mu.Unlock()
	bits, count, err := b.api.haves(ctx, base, taskID)
	require.NoError(t, err)
	require.EqualValues(t, 73, count)
	require.EqualValues(t, 255, bits[0])
	require.Positive(t, announceHits.Load(), "rqbit must discover seeder via loopback tracker")

	// Capture live sidecar PID before Stop/Close.
	pidBytes, err := os.ReadFile(filepath.Join(runtimeDir, pidFileName))
	require.NoError(t, err)
	pidFields := strings.Fields(string(pidBytes))
	require.NotEmpty(t, pidFields)
	sidecarPID, err := strconv.Atoi(pidFields[0])
	require.NoError(t, err)
	require.Positive(t, sidecarPID)

	require.NoError(t, res.Source.Probe(ctx))

	// HTTP 206 Partial Content: head range (0..65535) and mid-file range (9 MiB..9 MiB+65535).
	h := b.Handler()
	rangeCases := []struct {
		name  string
		start int
		end   int
	}{
		{name: "head", start: 0, end: 65535},
		{name: "mid", start: 9 * 1024 * 1024, end: 9*1024*1024 + 65535},
	}
	var first206Dur time.Duration
	for i, tc := range rangeCases {
		req := httptest.NewRequest(http.MethodGet, "/t/"+infohash1+"/0", nil).WithContext(ctx)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", tc.start, tc.end))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if i == 0 {
			first206Dur = time.Since(start)
		}
		require.Equal(t, http.StatusPartialContent, rec.Code, tc.name)
		assert.Equal(t, fmt.Sprintf("bytes %d-%d/%d", tc.start, tc.end, payloadSize),
			rec.Header().Get("Content-Range"), tc.name)
		assert.Equal(t, payload1[tc.start:tc.end+1], rec.Body.Bytes(), tc.name)
	}

	// Hash16M must match MD5 of the first 16 MiB of original payload.
	hashStart := time.Now()
	gotHash, err := res.Source.Hash16M(ctx)
	require.NoError(t, err)
	hashDur := time.Since(hashStart)

	wantHash, err := library.Hash16MFrom(bytes.NewReader(payload1[:library.Hash16MBytes]))
	require.NoError(t, err)
	assert.Equal(t, wantHash, gotHash)

	t.Logf("rqbit loopback smoke: prepare=%v first206=%v hash16m=%v total=%v",
		prepareDur.Round(time.Millisecond), first206Dur.Round(time.Millisecond),
		hashDur.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))

	// Stop #1 must delete torrent in rqbit, purge cacheDir children while preserving cacheDir inode, and keep torrent-dht intact.
	beforeCacheStat, err := os.Stat(cacheDir)
	require.NoError(t, err)
	b.Stop()
	afterCacheStat, err := os.Stat(cacheDir)
	require.NoError(t, err)
	assert.True(t, os.SameFile(beforeCacheStat, afterCacheStat), "cacheDir inode must be preserved while sidecar runs")

	entries, err := os.ReadDir(cacheDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "cacheDir must be purged on Stop")
	gotSentinel, err := os.ReadFile(dhtSentinel)
	require.NoError(t, err)
	assert.Equal(t, `{"nodes":[]}`, string(gotSentinel))
	assert.False(t, b.Status().Active)
	assert.Equal(t, torrentstream.PhaseIdle, b.Status().Phase)

	// Playback #2 (.mp4) on the SAME running rqbit sidecar after Stop().
	activeSeederPort.Store(int32(port2))
	activeTorrentBytes.Store(torrentBytes2)

	res2, err := b.Prepare(ctx, torrentstream.PrepareRequest{
		TorrentURL: "https://loopback.test/smoke2.torrent",
		FileIndex:  -1,
	})
	require.NoError(t, err, "second Prepare on the same sidecar must succeed")
	require.NotNil(t, res2.Source)
	require.NoError(t, res2.Source.Probe(ctx))

	for _, tc := range rangeCases {
		req := httptest.NewRequest(http.MethodGet, "/t/"+infohash2+"/0", nil).WithContext(ctx)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", tc.start, tc.end))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusPartialContent, rec.Code, "second/"+tc.name)
		assert.Equal(t, payload2[tc.start:tc.end+1], rec.Body.Bytes(), "second/"+tc.name)
	}
	gotHash2, err := res2.Source.Hash16M(ctx)
	require.NoError(t, err)
	wantHash2, err := library.Hash16MFrom(bytes.NewReader(payload2[:library.Hash16MBytes]))
	require.NoError(t, err)
	assert.Equal(t, wantHash2, gotHash2)

	// Final Stop & Close must terminate the real rqbit child process cleanly with no orphan PID.
	b.Stop()
	require.NoError(t, b.Close())
	_, err = os.Stat(filepath.Join(runtimeDir, pidFileName))
	assert.True(t, os.IsNotExist(err), "rqbit.pid must be removed on Close")

	if runtime.GOOS != "windows" {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(sidecarPID, 0); err != nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		// Check one final time after deadline.
		err = syscall.Kill(sidecarPID, 0)
		require.Error(t, err, "rqbit child process pid=%d still alive after Close", sidecarPID)
		if err == nil {
			_ = io.Discard
		}
	}
}
