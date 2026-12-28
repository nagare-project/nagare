//go:build rqbitv2smoke && !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

func resolveSmokeV2Binary(t *testing.T) string {
	t.Helper()
	if env := os.Getenv(envV2BinaryPath); env != "" {
		require.True(t, isRegularExecutable(env), "%s=%q is missing or not executable", envV2BinaryPath, env)
		abs, err := cleanAbs(env)
		require.NoError(t, err)
		return abs
	}
	candidate := filepath.Join("..", "..", "..", "rust", "nagare-rqbit", "target", "release", nagareRqbitBinaryName())
	require.True(t, isRegularExecutable(candidate), "set %s or build nagare-rqbit release binary", envV2BinaryPath)
	abs, err := cleanAbs(candidate)
	require.NoError(t, err)
	return abs
}

func makeSyntheticTorrent(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	dir := t.TempDir()
	fpath := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(fpath, payload, 0o600))
	info := metainfo.Info{PieceLength: 64 * 1024}
	require.NoError(t, info.BuildFromFilePath(fpath))
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	mi.SetDefaults()
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))
	return buf.Bytes()
}

func TestV2SmokeLifecycleAndScopeIsolation(t *testing.T) {
	bin := resolveSmokeV2Binary(t)
	tmp := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	proc, err := StartV2Process(ctx, V2ProcessOptions{
		BinaryPath:       bin,
		StreamDir:        filepath.Join(tmp, "cache", "rqbit-v2", "stream", "boot-1"),
		DownloadDir:      filepath.Join(tmp, "data", "rqbit-v2", "jobs"),
		DownloadStateDir: filepath.Join(tmp, "data", "rqbit-v2", "state"),
		DownloadDHTDir:   filepath.Join(tmp, "data", "rqbit-v2", "dht"),
		ExpectedBuild:    "nagare-rqbit-v1",
		StartupTimeout:   10 * time.Second,
		StopTimeout:      5 * time.Second,
	})
	require.NoError(t, err)
	defer func() { _ = proc.Close() }()

	// Idle health must not contain token or filesystem paths.
	health, err := proc.Client().Health(ctx, proc.BaseURL())
	require.NoError(t, err)
	assert.Equal(t, V2ProtocolVersion, health.Protocol)
	assert.Equal(t, proc.Instance(), health.Instance)
	assert.Equal(t, "idle", health.Stream.State)
	assert.Equal(t, "idle", health.Download.State)
	assert.Equal(t, "awaiting_reconcile", health.Recovery.State)

	// Unauthenticated request must be rejected.
	resp, err := http.Get(proc.BaseURL() + "/admin/health")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Bad Host and cross-origin Origin headers must be rejected with 403.
	badHostReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/admin/health", nil)
	require.NoError(t, err)
	badHostReq.Header.Set(V2TokenHeader, proc.token)
	badHostReq.Host = "evil.example:80"
	resp, err = http.DefaultClient.Do(badHostReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	originReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/admin/health", nil)
	require.NoError(t, err)
	originReq.Header.Set(V2TokenHeader, proc.token)
	originReq.Header.Set("Origin", "http://evil.example")
	resp, err = http.DefaultClient.Do(originReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Unlisted global route returns 404.
	statsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/stats", nil)
	require.NoError(t, err)
	statsReq.Header.Set(V2TokenHeader, proc.token)
	resp, err = http.DefaultClient.Do(statsReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Download scope requires reconcile first.
	_, err = proc.Client().ListTorrents(ctx, proc.BaseURL(), V2ScopeDownload)
	var statusErr *V2APIStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusConflict, statusErr.StatusCode)
	assert.Equal(t, "ERR_RECONCILE_REQUIRED", statusErr.Code)

	// Empty reconcile succeeds without deleting data.
	rec, err := proc.Client().Reconcile(ctx, proc.BaseURL(), V2ReconcileRequest{
		Instance: proc.Instance(),
		Permits:  []V2ReconcilePermit{},
	})
	require.NoError(t, err)
	assert.Equal(t, "reconciled", rec.State)
	assert.Equal(t, 0, rec.Accepted)

	// Download scope forbids /delete even after reconcile.
	delReq, err := http.NewRequestWithContext(ctx, http.MethodPost, proc.BaseURL()+"/download/torrents/0/delete", nil)
	require.NoError(t, err)
	delReq.Header.Set(V2TokenHeader, proc.token)
	resp, err = http.DefaultClient.Do(delReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Same numeric ID 0 in stream and download stay isolated.
	streamBytes := makeSyntheticTorrent(t, "stream-a.bin", bytes.Repeat([]byte("S"), 128*1024))
	dlBytes := makeSyntheticTorrent(t, "download-b.bin", bytes.Repeat([]byte("D"), 128*1024))

	sRaw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeStream, streamBytes, false, true, nil)
	require.NoError(t, err)
	dRaw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeDownload, dlBytes, false, true, nil)
	require.NoError(t, err)
	var sResp, dResp map[string]any
	require.NoError(t, json.Unmarshal(sRaw, &sResp))
	require.NoError(t, json.Unmarshal(dRaw, &dResp))
	assert.NotEqual(t, sResp["details"], dResp["details"])

	// Closing stdin must trigger graceful exit before timeout.
	require.NoError(t, proc.Close())
	select {
	case <-proc.Done():
	default:
		t.Fatal("process should have exited cleanly after Close()")
	}
}

func v2SmokePayload(size int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	buf := make([]byte, size)
	var word [8]byte
	for i := 0; i < len(buf); i += len(word) {
		binary.LittleEndian.PutUint64(word[:], rng.Uint64())
		copy(buf[i:], word[:])
	}
	return buf
}

func startLoopbackMultiFileSeeder(t *testing.T, rootDir string, rawTorrent []byte) int {
	t.Helper()
	mi, err := metainfo.Load(bytes.NewReader(rawTorrent))
	require.NoError(t, err)

	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = rootDir
	cfg.Seed = true
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.DisablePEX = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	cfg.ListenPort = 0
	cfg.Slogger = slog.New(slog.DiscardHandler)
	cfg.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   rootDir,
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
	return client.LocalPort()
}

func TestV2SmokeMultiEpisodeSwitchSubtitleAndDownloadIsolation(t *testing.T) {
	bin := resolveSmokeV2Binary(t)
	tmp := t.TempDir()

	// Build a 3-episode pack + matching .ass subtitle for ep 1.
	const epSize = 3*1024*1024 + 37 // >2 MiB buffer start gate
	ep1 := v2SmokePayload(epSize, 101)
	ep2 := v2SmokePayload(epSize, 202)
	ep3 := v2SmokePayload(epSize, 303)
	sub1 := []byte("[Script Info]\nTitle: Ep1\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,Hello\n")

	packFiles := map[string][]byte{
		"Show - 01.mkv": ep1,
		"Show - 01.ass": sub1,
		"Show - 02.mkv": ep2,
		"Show - 03.mkv": ep3,
	}

	var seederPort atomic.Int32
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/announce" {
			http.NotFound(w, r)
			return
		}
		p := int(seederPort.Load())
		compact := make([]byte, 6)
		copy(compact[:4], net.IPv4(127, 0, 0, 1).To4())
		binary.BigEndian.PutUint16(compact[4:6], uint16(p))
		encoded, err := bencode.Marshal(map[string]any{
			"interval":   10,
			"complete":   1,
			"incomplete": 0,
			"peers":      compact,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(tracker.Close)

	seedRoot := filepath.Join(tmp, "seed")
	packDir := filepath.Join(seedRoot, "ShowPack")
	require.NoError(t, os.MkdirAll(packDir, 0o700))
	for rel, data := range packFiles {
		require.NoError(t, os.WriteFile(filepath.Join(packDir, rel), data, 0o600))
	}
	info := metainfo.Info{PieceLength: 64 * 1024}
	require.NoError(t, info.BuildFromFilePath(packDir))
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes, Announce: tracker.URL + "/announce"}
	mi.SetDefaults()
	var rawBuf bytes.Buffer
	require.NoError(t, mi.Write(&rawBuf))
	rawTorrent := rawBuf.Bytes()
	infohash := mi.HashInfoBytes().HexString()

	seederPort.Store(int32(startLoopbackMultiFileSeeder(t, seedRoot, rawTorrent)))

	host, err := NewV2RuntimeHost(V2RuntimeOptions{
		BinaryPath:         bin,
		CacheDir:           filepath.Join(tmp, "cache"),
		DataDir:            filepath.Join(tmp, "data"),
		ExpectedBuild:      "nagare-rqbit-v1",
		AutoReconcileEmpty: true,
		StartupTimeout:     10 * time.Second,
		StopTimeout:        5 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Close() })

	var proxyURL atomic.Value
	proxyURL.Store("http://127.0.0.1:0/stream/cap")
	b, err := NewV2Stream(Options{
		Options: torrentstream.Options{
			CacheDir: filepath.Join(tmp, "cache"),
			StreamBase: func() string {
				return proxyURL.Load().(string)
			},
			Config: torrentstream.Config{
				AutoUpdateTrackers: false,
			},
		},
	}, host, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	b.fetchTorrent = func(ctx context.Context, rawURL string) ([]byte, error) {
		return rawTorrent, nil
	}

	proxySrv := httptest.NewServer(b.Handler())
	t.Cleanup(proxySrv.Close)
	proxyURL.Store(proxySrv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 1. Ambiguous multi-episode torrent returns NeedSelection (use a public synthetic URL
	//    because validateTorrentURL blocks loopback IPs; b.fetchTorrent serves rawTorrent).
	const syntheticTorrentURL = "https://example.test/pack.torrent"
	res, err := b.Prepare(ctx, torrentstream.PrepareRequest{
		TorrentURL: syntheticTorrentURL,
		FileIndex:  -1,
	})
	require.NoError(t, err)
	require.True(t, res.NeedSelection)
	require.Len(t, res.Files, 3)

	// Pick ep 1 by matching name.
	ep1Idx := -1
	for _, f := range res.Files {
		if strings.Contains(f.Name, "01") {
			ep1Idx = f.Index
			break
		}
	}
	require.GreaterOrEqual(t, ep1Idx, 0)

	// 2. Prepare ep 1 -> Ready -> verify GET 206, HEAD 206, 416, and .ass subtitle.
	res, err = b.Prepare(ctx, torrentstream.PrepareRequest{
		TorrentURL: syntheticTorrentURL,
		FileIndex:  ep1Idx,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)
	require.Equal(t, 1, len(res.Source.SubPaths()), "matching sidecar .ass subtitle must be downloaded")
	gotSub, err := os.ReadFile(res.Source.SubPaths()[0])
	require.NoError(t, err)
	assert.Equal(t, string(sub1), string(gotSub))

	streamURL := res.Source.MPVPath()
	// GET Range 206 byte-exact check.
	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	require.NoError(t, err)
	getReq.Header.Set("Range", "bytes=100-1123")
	getResp, err := http.DefaultClient.Do(getReq)
	require.NoError(t, err)
	body, err := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusPartialContent, getResp.StatusCode)
	assert.Equal(t, ep1[100:1124], body)

	// HEAD 206 empty body check.
	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, streamURL, nil)
	require.NoError(t, err)
	headReq.Header.Set("Range", "bytes=0-15")
	headResp, err := http.DefaultClient.Do(headReq)
	require.NoError(t, err)
	headBody, _ := io.ReadAll(headResp.Body)
	_ = headResp.Body.Close()
	require.Equal(t, http.StatusPartialContent, headResp.StatusCode)
	assert.Empty(t, headBody)

	// Out-of-bounds Range 416 check.
	oobReq, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	require.NoError(t, err)
	oobReq.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", epSize+10, epSize+20))
	oobResp, err := http.DefaultClient.Do(oobReq)
	require.NoError(t, err)
	_ = oobResp.Body.Close()
	require.Equal(t, http.StatusRequestedRangeNotSatisfiable, oobResp.StatusCode)

	// 3. Same-infohash episode switch ep1 -> ep2 -> ep3, stale Discard on ep2, then Discard on ep3.
	src2, err := res.Source.OpenSibling(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, src2)
	// Old ep 1 remains readable during handoff.
	oldCheckReq, err := http.NewRequestWithContext(ctx, http.MethodHead, streamURL, nil)
	require.NoError(t, err)
	oldCheckReq.Header.Set("Range", "bytes=0-15")
	oldCheckResp, err := http.DefaultClient.Do(oldCheckReq)
	require.NoError(t, err)
	_ = oldCheckResp.Body.Close()
	assert.Equal(t, http.StatusPartialContent, oldCheckResp.StatusCode)

	src3, err := src2.OpenSibling(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, src3)
	src2.Discard()
	assert.Contains(t, b.Status().FileName, "03")

	src3.Discard()
	assert.Contains(t, b.Status().FileName, "02")

	// Single torrent in /stream/torrents during switching.
	sListRaw, err := host.Client().ListTorrents(ctx, host.BaseURL(), V2ScopeStream)
	require.NoError(t, err)
	var sList struct {
		Torrents []json.RawMessage `json:"torrents"`
	}
	require.NoError(t, json.Unmarshal(sListRaw, &sList))
	assert.Len(t, sList.Torrents, 1)

	// 4. Add the SAME infohash to /download scope (list_only=false); stopping & clearing playback MUST NOT remove it!
	_, err = host.Client().AddDownloadTorrent(ctx, host.BaseURL(), rawTorrent, false, false, nil, "job-smoke-iso")
	require.NoError(t, err)

	b.Stop()
	require.NoError(t, b.ClearCache())

	sListAfterRaw, err := host.Client().ListTorrents(ctx, host.BaseURL(), V2ScopeStream)
	require.NoError(t, err)
	var sListAfter struct {
		Torrents []json.RawMessage `json:"torrents"`
	}
	require.NoError(t, json.Unmarshal(sListAfterRaw, &sListAfter))
	assert.Empty(t, sListAfter.Torrents, "stream stop must clear /stream torrent")

	dListAfterRaw, err := host.Client().ListTorrents(ctx, host.BaseURL(), V2ScopeDownload)
	require.NoError(t, err)
	var dListAfter struct {
		Torrents []struct {
			InfoHash string `json:"info_hash"`
		} `json:"torrents"`
	}
	require.NoError(t, json.Unmarshal(dListAfterRaw, &dListAfter))
	require.Len(t, dListAfter.Torrents, 1, "stream stop must NOT touch same-infohash /download torrent")
	assert.Equal(t, strings.ToLower(infohash), strings.ToLower(dListAfter.Torrents[0].InfoHash))

	// Active stream lock file inside host stream dir must survive ClearCache().
	host.mu.Lock()
	activeStreamDir := host.activeStream
	host.mu.Unlock()
	require.NotEmpty(t, activeStreamDir)
	_, lockErr := os.Stat(filepath.Join(activeStreamDir, ".nagare-stream.lock"))
	assert.NoError(t, lockErr, "ClearCache must preserve active .nagare-stream.lock")
}
