//go:build !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const testInfohash = "0123456789abcdef0123456789abcdef01234567"

type twinFile struct {
	path string
	data []byte
}

type rqbitTwin struct {
	server *httptest.Server

	mu              sync.Mutex
	infohash        string
	name            string
	files           []twinFile
	metadataBytes   []byte
	addedMagnets    []string
	addedOnlyFiles  [][]int
	updatedFiles    [][]int
	deletedIDs      []int
	streamDelay     time.Duration
	streamHangHead  bool
	streamHangAfter int64
	streamHeadCalls int
	streamRanges    []string
	fetchedBytes    *uint64
	zeroLivePeers   bool
	paused          bool
	pauseCalls      int
	startCalls      int
	listOnlyGate    chan struct{}
	listOnlyEntered chan struct{}
	nextID          int
	activeID        int
	activeOnlyFiles []int
	listOnlyCalls   int
}

func newRQBitTwin(t *testing.T, infohash, name string, files []twinFile) *rqbitTwin {
	t.Helper()
	tw := &rqbitTwin{
		infohash: infohash,
		name:     name,
		files:    files,
		nextID:   1,
	}
	tw.server = httptest.NewServer(http.HandlerFunc(tw.serveHTTP))
	t.Cleanup(tw.server.Close)
	return tw
}

func (tw *rqbitTwin) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/torrents":
		writeJSON(w, http.StatusOK, map[string]any{"torrents": []any{}})
		return

	case r.Method == http.MethodPost && r.URL.Path == "/torrents":
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		listOnly := q.Get("list_only") == "true"
		isURL := q.Get("is_url") == "true"
		var onlyFiles []int
		if raw := q.Get("only_files"); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				idx, err := strconv.Atoi(strings.TrimSpace(part))
				if err == nil {
					onlyFiles = append(onlyFiles, idx)
				}
			}
		}

		tw.mu.Lock()
		defer tw.mu.Unlock()
		if isURL {
			tw.addedMagnets = append(tw.addedMagnets, string(body))
			gate := tw.listOnlyGate
			entered := tw.listOnlyEntered
			if gate != nil {
				tw.mu.Unlock()
				if entered != nil {
					select {
					case entered <- struct{}{}:
					default:
					}
				}
				select {
				case <-gate:
				case <-r.Context().Done():
					tw.mu.Lock()
					return
				}
				tw.mu.Lock()
			}
		}
		if listOnly {
			tw.listOnlyCalls++
			writeJSON(w, http.StatusOK, addTorrentResponse{
				ID:      nil,
				Details: tw.detailsLocked(nil, nil),
			})
			return
		}
		id := tw.nextID
		tw.nextID++
		tw.activeID = id
		tw.paused = false
		tw.activeOnlyFiles = append([]int(nil), onlyFiles...)
		tw.addedOnlyFiles = append(tw.addedOnlyFiles, append([]int(nil), onlyFiles...))
		writeJSON(w, http.StatusOK, addTorrentResponse{
			ID:      &id,
			Details: tw.detailsLocked(&id, onlyFiles),
		})
		return
	}

	// Routes under /torrents/{id}/...
	trimmed := strings.TrimPrefix(r.URL.Path, "/torrents/")
	if trimmed == r.URL.Path {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(trimmed, "/")
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}

	tw.mu.Lock()
	active := tw.activeID == id
	tw.mu.Unlock()
	if !active {
		http.NotFound(w, r)
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		tw.mu.Lock()
		det := tw.detailsLocked(&id, tw.activeOnlyFiles)
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, det)

	case len(parts) == 2 && parts[1] == "metadata" && r.Method == http.MethodGet:
		tw.mu.Lock()
		meta := append([]byte(nil), tw.metadataBytes...)
		tw.mu.Unlock()
		if len(meta) == 0 {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(meta)

	case len(parts) == 2 && parts[1] == "stats" && r.Method == http.MethodGet:
		http.NotFound(w, r)

	case len(parts) == 3 && parts[1] == "stats" && parts[2] == "v1" && r.Method == http.MethodGet:
		tw.mu.Lock()
		prog := make([]uint64, len(tw.files))
		var total uint64
		for i, f := range tw.files {
			prog[i] = uint64(len(f.data))
			total += uint64(len(f.data))
		}
		var fetched uint64
		if tw.fetchedBytes != nil {
			fetched = *tw.fetchedBytes
		}
		livePeers := uint32(5)
		liveSeeders := uint32(3)
		downMbps := 2.5
		if tw.zeroLivePeers {
			livePeers = 0
			liveSeeders = 0
			downMbps = 0
			for i := range prog {
				prog[i] = 0
			}
			total = 0
		}
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, torrentStats{
			State:         "live",
			FileProgress:  prog,
			ProgressBytes: total,
			TotalBytes:    total,
			Finished:      !tw.zeroLivePeers,
			Live: &liveStats{
				Snapshot: statsSnapshot{
					FetchedBytes: fetched,
					PeerStats:    aggregatePeerStats{Live: livePeers, LiveSeeders: liveSeeders},
				},
				DownloadSpeed: speedStat{Mbps: downMbps},
				UploadSpeed:   speedStat{Mbps: 0.5},
			},
		})

	case len(parts) == 2 && parts[1] == "pause" && r.Method == http.MethodPost:
		tw.mu.Lock()
		tw.paused = true
		tw.pauseCalls++
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})

	case len(parts) == 2 && parts[1] == "start" && r.Method == http.MethodPost:
		tw.mu.Lock()
		tw.paused = false
		tw.startCalls++
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})

	case len(parts) == 2 && parts[1] == "update_only_files" && r.Method == http.MethodPost:
		var req struct {
			OnlyFiles []int `json:"only_files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tw.mu.Lock()
		tw.activeOnlyFiles = append([]int(nil), req.OnlyFiles...)
		tw.updatedFiles = append(tw.updatedFiles, append([]int(nil), req.OnlyFiles...))
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})

	case len(parts) == 2 && parts[1] == "delete" && r.Method == http.MethodPost:
		tw.mu.Lock()
		tw.deletedIDs = append(tw.deletedIDs, id)
		if tw.activeID == id {
			tw.activeID = 0
		}
		tw.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})

	case len(parts) == 3 && parts[1] == "stream" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		idx, err := strconv.Atoi(parts[2])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		tw.mu.Lock()
		if idx < 0 || idx >= len(tw.files) {
			tw.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		data := tw.files[idx].data
		delay := tw.streamDelay
		rng := r.Header.Get("Range")
		if rng != "" {
			tw.streamRanges = append(tw.streamRanges, rng)
		}
		isHead := strings.HasPrefix(rng, "bytes=0-")
		if isHead {
			tw.streamHeadCalls++
		}
		hang := tw.streamHangHead && isHead
		hangAfter := int64(-1)
		if isHead && tw.streamHangAfter > 0 {
			hangAfter = tw.streamHangAfter
		}
		tw.mu.Unlock()

		if hang {
			<-r.Context().Done()
			return
		}
		if hangAfter > 0 && hangAfter < int64(len(data)) {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[:hangAfter])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}

		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, tw.files[idx].path, time.Time{}, bytes.NewReader(data))

	default:
		http.NotFound(w, r)
	}
}

func (tw *rqbitTwin) detailsLocked(id *int, onlyFiles []int) torrentDetails {
	files := make([]torrentFileDetail, len(tw.files))
	for i, f := range tw.files {
		inc := true
		if len(onlyFiles) > 0 {
			inc = false
			for _, idx := range onlyFiles {
				if idx == i {
					inc = true
					break
				}
			}
		}
		files[i] = torrentFileDetail{
			Name:       f.path,
			Components: strings.Split(f.path, "/"),
			Length:     int64(len(f.data)),
			Included:   inc,
		}
	}
	return torrentDetails{
		ID:       id,
		InfoHash: tw.infohash,
		Name:     tw.name,
		Files:    files,
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func newTestBackendWithTwin(t *testing.T, tw *rqbitTwin, cfg torrentstream.Config) (*Backend, string, string) {
	t.Helper()
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache", "torrent")
	dhtDir := filepath.Join(root, "cache", "torrent-dht")
	runtimeDir := filepath.Join(root, "runtime")
	require.NoError(t, os.MkdirAll(dhtDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dhtDir, "dht.dat"), []byte("keep"), 0o600))

	fakeBin := filepath.Join(root, "rqbit")
	if os.PathSeparator == '\\' {
		fakeBin += ".exe"
	}
	require.NoError(t, os.WriteFile(fakeBin, []byte("#!/bin/sh\necho 9.1.0\n"), 0o755))

	prevHealth := checkBinaryVersion
	checkBinaryVersion = func(context.Context, string) error { return nil }
	t.Cleanup(func() { checkBinaryVersion = prevHealth })

	b, err := New(Options{
		Options: torrentstream.Options{
			CacheDir:    cacheDir,
			DHTCacheDir: dhtDir,
			StreamBase:  func() string { return "http://127.0.0.1:8590/stream/cap123" },
			Config:      cfg,
		},
		BinaryPath: fakeBin,
		RuntimeDir: runtimeDir,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })

	parsed, err := url.Parse(tw.server.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(parsed.Port())
	require.NoError(t, err)

	b.proc.allocPort = func() (int, error) { return port, nil }
	b.proc.startProc = func(context.Context, string, []string) (*managedProc, error) {
		return &managedProc{
			pid:  999999,
			name: "rqbit",
			done: make(chan struct{}),
			stop: func() error { return nil },
		}, nil
	}
	return b, cacheDir, dhtDir
}

func deterministicBytes(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((int(seed) + i*31) & 0xff)
	}
	return out
}

func buildTestTorrentBytes(t *testing.T, private bool) ([]byte, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "Show - 01.mkv")
	require.NoError(t, os.WriteFile(p, deterministicBytes(64*1024, 7), 0o600))
	info := metainfo.Info{PieceLength: 32 * 1024}
	if private {
		flag := true
		info.Private = &flag
	}
	require.NoError(t, info.BuildFromFilePath(p))
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := &metainfo.MetaInfo{
		InfoBytes: infoBytes,
		Announce:  "https://private.tracker.example/announce?passkey=secret",
	}
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))
	return buf.Bytes(), mi.HashInfoBytes().HexString()
}

func TestContractSingleFileMagnetSSRFAndStreaming(t *testing.T) {
	videoData := deterministicBytes(17*1024*1024, 3) // > 16MB to test Hash16M head bound
	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: videoData},
	})
	b, cacheDir, dhtDir := newTestBackendWithTwin(t, tw, torrentstream.Config{
		Trackers: []string{"udp://tracker.example:1337/announce"},
	})

	hostile := "magnet:?xt=urn:btih:" + testInfohash +
		"&dn=Show+-+01" +
		"&ws=http://192.168.1.1/ws" +
		"&xs=http://10.0.0.1/xs.torrent" +
		"&as=http://127.0.0.1:9/as.torrent" +
		"&x.pe=192.168.1.2:6881"

	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{Magnet: hostile, FileIndex: -1})
	require.NoError(t, err)
	require.False(t, res.NeedSelection)
	require.NotNil(t, res.Source)

	// Verify SSRF parameters were stripped and configured public tracker was appended in one AddTorrent call.
	tw.mu.Lock()
	require.Len(t, tw.addedMagnets, 1)
	sentMagnet := tw.addedMagnets[0]
	tw.mu.Unlock()
	u, err := url.Parse(sentMagnet)
	require.NoError(t, err)
	q := u.Query()
	assert.Empty(t, q["ws"])
	assert.Empty(t, q["xs"])
	assert.Empty(t, q["as"])
	assert.Empty(t, q["x.pe"])
	assert.Contains(t, q["tr"], "udp://tracker.example:1337/announce")

	// Verify Source contract: MPVPath, Probe, Hash16M.
	assert.Equal(t, "http://127.0.0.1:8590/stream/cap123/t/"+testInfohash+"/0", res.Source.MPVPath())
	require.NoError(t, res.Source.Probe(context.Background()))

	gotHash, err := res.Source.Hash16M(context.Background())
	require.NoError(t, err)
	wantHash, err := library.Hash16MFrom(bytes.NewReader(videoData[:library.Hash16MBytes]))
	require.NoError(t, err)
	assert.Equal(t, wantHash, gotHash)

	// Verify HTTP 206 Range streaming + invalid path 404.
	h := b.Handler()
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=1024-2047")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusPartialContent, rec.Code)
	assert.True(t, rec.Flushed)
	assert.Equal(t, "bytes 1024-2047/"+strconv.Itoa(len(videoData)), rec.Header().Get("Content-Range"))
	assert.Equal(t, videoData[1024:2048], rec.Body.Bytes())

	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/t/invalid/0", nil))
	assert.Equal(t, http.StatusNotFound, badRec.Code)

	// Verify Status snapshot.
	st := b.Status()
	assert.True(t, st.Active)
	assert.Equal(t, torrentstream.PhaseReady, st.Phase)
	assert.Equal(t, 5, st.Peers)
	assert.Equal(t, 3, st.Seeders)
	assert.Equal(t, int64(2.5*1024*1024), st.DownRate)

	// Verify Stop deletes torrent in rqbit, purges cacheDir children, keeps cacheDir inode, and preserves sibling DHT dir.
	beforeInfo, err := os.Stat(cacheDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cacheDir, "part.tmp"), []byte("123"), 0o600))
	b.Stop()
	tw.mu.Lock()
	assert.Equal(t, []int{1}, tw.deletedIDs)
	tw.mu.Unlock()
	_, err = os.Stat(filepath.Join(cacheDir, "part.tmp"))
	assert.True(t, os.IsNotExist(err))
	afterInfo, err := os.Stat(cacheDir)
	require.NoError(t, err)
	assert.True(t, os.SameFile(beforeInfo, afterInfo), "Stop/purgeCache must preserve cacheDir inode while sidecar is alive")
	_, err = os.Stat(filepath.Join(dhtDir, "dht.dat"))
	assert.NoError(t, err, "Stop must NEVER touch sibling DHT directory")
}

func TestContractPrivateTorrentRejectedBeforeAndAfterMetadata(t *testing.T) {
	t.Run("torrent file rejected before contacting rqbit", func(t *testing.T) {
		privBytes, _ := buildTestTorrentBytes(t, true)
		tw := newRQBitTwin(t, testInfohash, "Private", []twinFile{{path: "Show - 01.mkv", data: []byte("abc")}})
		b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})
		b.fetchTorrent = func(context.Context, string) ([]byte, error) { return privBytes, nil }

		_, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
			TorrentURL: "https://tracker.example/priv.torrent",
			FileIndex:  -1,
		})
		require.Error(t, err)
		var ce *errs.E
		require.ErrorAs(t, err, &ce)
		assert.Equal(t, "torrentstream.private", ce.Op)

		tw.mu.Lock()
		assert.Empty(t, tw.addedOnlyFiles, "private .torrent must never be sent to rqbit")
		tw.mu.Unlock()
	})

	t.Run("magnet private metadata deleted immediately", func(t *testing.T) {
		privBytes, privHash := buildTestTorrentBytes(t, true)
		tw := newRQBitTwin(t, privHash, "Private", []twinFile{{path: "Show - 01.mkv", data: []byte("abc")}})
		tw.metadataBytes = privBytes
		b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

		_, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + privHash,
			FileIndex: -1,
		})
		require.Error(t, err)
		var ce *errs.E
		require.ErrorAs(t, err, &ce)
		assert.Equal(t, "torrentstream.private", ce.Op)

		tw.mu.Lock()
		assert.NotEmpty(t, tw.deletedIDs, "private magnet must be deleted from rqbit once detected")
		tw.mu.Unlock()
	})
}

func TestContractMultiFileSelectionSubtitlesAndEpisodeSwitching(t *testing.T) {
	ep1 := deterministicBytes(64*1024, 1)
	ep2 := deterministicBytes(64*1024, 2)
	subSC := []byte("[Script Info]\nTitle: SC\n")
	subTC := []byte("[Script Info]\nTitle: TC\n")
	sub2SC := []byte("[Script Info]\nTitle: Ep2 SC\n")

	tw := newRQBitTwin(t, testInfohash, "Show Batch", []twinFile{
		{path: "Show/Show - 02.mkv", data: ep2},
		{path: "Show/Show - 01.mkv", data: ep1},
		{path: "Show/Show - 01.sc.ass", data: subSC},
		{path: "Show/Show - 01.tc.ass", data: subTC},
		{path: "Show/Show - 02.chs.ass", data: sub2SC},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	magnet := "magnet:?xt=urn:btih:" + testInfohash
	// 1. First Prepare without FileIndex returns NeedSelection=true.
	selRes, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{Magnet: magnet, FileIndex: -1})
	require.NoError(t, err)
	require.True(t, selRes.NeedSelection)
	require.Len(t, selRes.Files, 2)
	assert.Equal(t, "Show - 01.mkv", selRes.Files[0].Name)
	assert.Equal(t, "Show - 02.mkv", selRes.Files[1].Name)

	// 2. Follow-up Prepare with FileIndex=1 (Show - 01.mkv) reuses cached list_only session.
	playRes, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    magnet,
		FileIndex: 1,
	})
	require.NoError(t, err)
	require.False(t, playRes.NeedSelection)
	require.NotNil(t, playRes.Source)

	tw.mu.Lock()
	assert.Len(t, tw.addedMagnets, 1, "second Prepare must reuse awaiting torrent without re-adding")
	assert.Equal(t, 1, tw.pauseCalls, "multi-file awaiting selection must pause torrent while waiting for user")
	assert.GreaterOrEqual(t, tw.startCalls, 1, "selecting a file must resume torrent")
	tw.mu.Unlock()

	// Verify sidecar subtitles downloaded with 0600 perms in SC->TC order.
	subs := playRes.Source.SubPaths()
	require.Len(t, subs, 2)
	assert.Contains(t, subs[0], ".sc.ass")
	assert.Contains(t, subs[1], ".tc.ass")
	info, err := os.Stat(subs[0])
	require.NoError(t, err)
	if os.PathSeparator == '/' {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// Verify Siblings + OpenSibling.
	prev, next := playRes.Source.Siblings()
	assert.Nil(t, prev)
	require.NotNil(t, next)
	assert.Equal(t, 0, next.Index)

	sibSrc, err := playRes.Source.OpenSibling(context.Background(), 1)
	require.NoError(t, err)
	require.NotNil(t, sibSrc)
	assert.Equal(t, "http://127.0.0.1:8590/stream/cap123/t/"+testInfohash+"/0", sibSrc.MPVPath())
	require.Len(t, sibSrc.SubPaths(), 1)

	// Retired episode (index 1) must still stream while mpv transitions!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/1", nil)
	req.Header.Set("Range", "bytes=0-127")
	b.Handler().ServeHTTP(rec, req)
	assert.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, ep1[:128], rec.Body.Bytes())

	// Discard reverts active file back to episode 1.
	sibSrc.Discard()
	tw.mu.Lock()
	lastUpdate := tw.updatedFiles[len(tw.updatedFiles)-1]
	tw.mu.Unlock()
	assert.Equal(t, []int{1}, lastUpdate)
}

func TestContractHash16MTimeoutFallback(t *testing.T) {
	prevGate := bufferStartBytes
	bufferStartBytes = 64 * 1024
	t.Cleanup(func() { bufferStartBytes = prevGate })

	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(256*1024, 9)},
	})
	tw.streamHangAfter = 64 * 1024

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = res.Source.Hash16M(ctx)
	require.Error(t, err)
	var ce *errs.E
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, errs.CategoryTorrent, ce.Category)
	assert.Contains(t, ce.Recovery, "弹幕")
}

func TestContractPreparePrefetchesHeadAndReusesHash16M(t *testing.T) {
	prevGate := bufferStartBytes
	bufferStartBytes = 64 * 1024
	t.Cleanup(func() { bufferStartBytes = prevGate })

	payload := deterministicBytes(256*1024, 11)
	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: payload},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	got, err := res.Source.Hash16M(context.Background())
	require.NoError(t, err)

	want, err := library.Hash16MFrom(bytes.NewReader(payload))
	require.NoError(t, err)
	assert.Equal(t, want, got)

	tw.mu.Lock()
	headCalls := tw.streamHeadCalls
	tw.mu.Unlock()
	assert.Equal(t, 1, headCalls, "Prepare head prefetch and Hash16M should share a single stream")
}

func TestContractStreamContextCancellationPropagates(t *testing.T) {
	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(128*1024, 4)},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})
	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	tw.mu.Lock()
	tw.streamDelay = 5 * time.Second
	tw.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	start := time.Now()
	b.Handler().ServeHTTP(rec, req)
	assert.Less(t, time.Since(start), time.Second, "client cancel must abort upstream stream immediately")
}

func TestContractPublicTorrentFileSelection(t *testing.T) {
	pubBytes, pubHash := buildTestTorrentBytes(t, false)
	tw := newRQBitTwin(t, pubHash, "Show", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(64*1024, 5)},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})
	b.fetchTorrent = func(context.Context, string) ([]byte, error) { return pubBytes, nil }

	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		TorrentURL: "https://tracker.example/pub.torrent",
		FileIndex:  -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)
	assert.Equal(t, fmt.Sprintf("t:%s/0", pubHash), res.Source.Item().FileID)
}

func TestContractStatusBufferedReflectsHeadPrefetchNotTotalFileProgress(t *testing.T) {
	prevGate := bufferStartBytes
	bufferStartBytes = 64 * 1024
	t.Cleanup(func() { bufferStartBytes = prevGate })

	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(256*1024, 6)},
	})
	// Deliver only half of the sequential start gate, even though stats/v1 reports finished=true.
	tw.streamHangAfter = 32 * 1024

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	prepCtx, prepCancel := context.WithCancel(context.Background())
	defer prepCancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := b.Prepare(prepCtx, torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
			FileIndex: -1,
		})
		errCh <- err
	}()

	require.Eventually(t, func() bool {
		st := b.Status()
		return st.Active && st.Phase == torrentstream.PhaseBuffering && st.Buffered >= 0.45
	}, 2*time.Second, 20*time.Millisecond)

	st := b.Status()
	assert.Less(t, st.Buffered, 1.0, "Status().Buffered must not report 100% before sequential head gate completes")

	prepCancel()
	err := <-errCh
	require.Error(t, err)
}

func TestContractPrepareWallTimeoutReturnsCleanBufferError(t *testing.T) {
	prevWall := prepareWallTimeout
	prepareWallTimeout = 120 * time.Millisecond
	t.Cleanup(func() { prepareWallTimeout = prevWall })

	tw := newRQBitTwin(t, testInfohash, "Show - 01", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(256*1024, 8)},
	})
	tw.streamHangHead = true
	tw.zeroLivePeers = true

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	_, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.Error(t, err)
	var ce *errs.E
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, errs.CategoryTorrent, ce.Category)
	assert.Contains(t, ce.UserMsg, "缓冲超时")
}

func TestContractPreparePrefetchesTailForLargeMedia(t *testing.T) {
	prevGate := bufferStartBytes
	bufferStartBytes = 64 * 1024
	t.Cleanup(func() { bufferStartBytes = prevGate })

	// 256 KiB > 2 * 64 KiB triggers tail prefetch for MP4 ONLY after head gate completes.
	tw := newRQBitTwin(t, testInfohash, "Show - 01.mp4", []twinFile{
		{path: "Show - 01.mp4", data: deterministicBytes(256*1024, 17)},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	require.Eventually(t, func() bool {
		tw.mu.Lock()
		defer tw.mu.Unlock()
		var hasHead, hasTail bool
		for _, r := range tw.streamRanges {
			if strings.HasPrefix(r, "bytes=0-") {
				hasHead = true
			}
			if strings.HasSuffix(r, "-262143") && !strings.HasPrefix(r, "bytes=0-") {
				hasTail = true
			}
		}
		return hasHead && hasTail
	}, 2*time.Second, 20*time.Millisecond)
}

func TestContractStopAbortsBlockedStreamImmediately(t *testing.T) {
	tw := newRQBitTwin(t, testInfohash, "Show - 01.mkv", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(128*1024, 4)},
	})
	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})
	res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	tw.mu.Lock()
	tw.streamDelay = 5 * time.Second
	tw.mu.Unlock()

	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
		rec := httptest.NewRecorder()
		b.Handler().ServeHTTP(rec, req)
	}()

	time.Sleep(50 * time.Millisecond)
	b.Stop()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("b.Stop() must immediately cancel in-flight upstream stream handlers")
	}
	assert.Less(t, time.Since(start), time.Second)
}

func TestContractWaitBufferedDoesNotHandoffWhenHeadUnverified(t *testing.T) {
	prevWall := prepareWallTimeout
	prepareWallTimeout = 150 * time.Millisecond
	t.Cleanup(func() { prepareWallTimeout = prevWall })

	tw := newRQBitTwin(t, testInfohash, "Show - 01.mkv", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(1024*1024, 17)},
	})
	// Even with live wire FetchedBytes > 0, never hand an unverified 0-byte head to mpv.
	tw.streamHangHead = true
	fetched := uint64(1024 * 1024)
	tw.fetchedBytes = &fetched

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	_, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
		Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
		FileIndex: -1,
	})
	require.Error(t, err)
	var ce *errs.E
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, errs.CategoryTorrent, ce.Category)
	assert.Contains(t, ce.UserMsg, "缓冲超时")
}

func TestContractStatusBufferedSurfacesLiveFetchedBytesForLargeMKVPiece(t *testing.T) {
	prevGate := bufferStartBytes
	bufferStartBytes = 64 * 1024
	t.Cleanup(func() { bufferStartBytes = prevGate })

	tw := newRQBitTwin(t, testInfohash, "Show - 01.mkv", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(256*1024, 12)},
	})
	// Sequential stream hasn't delivered byte 0 yet (simulating large piece-0 MKV download),
	// while live FetchedBytes reports wire progress across the swarm.
	tw.streamHangHead = true
	fetched := uint64(48 * 1024) // 75% of 64 KiB gate
	tw.fetchedBytes = &fetched

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	prepCtx, prepCancel := context.WithCancel(context.Background())
	defer prepCancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := b.Prepare(prepCtx, torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + testInfohash,
			FileIndex: -1,
		})
		errCh <- err
	}()

	require.Eventually(t, func() bool {
		st := b.Status()
		return st.Active && st.Phase == torrentstream.PhaseBuffering && st.Buffered >= 0.70
	}, 2*time.Second, 20*time.Millisecond)

	st := b.Status()
	assert.LessOrEqual(t, st.Buffered, 0.95, "unverified FetchedBytes estimate must cap below 100%")

	// Verify monotonicity and cap at 95% even if wire bytes exceed gate before verification.
	tw.mu.Lock()
	fetched = uint64(512 * 1024)
	tw.mu.Unlock()
	st2 := b.Status()
	assert.InDelta(t, 0.95, st2.Buffered, 0.001)

	prepCancel()
	<-errCh
}

func TestContractStatusShowsMetadataPhaseDuringListOnly(t *testing.T) {
	tw := newRQBitTwin(t, testInfohash, "Show - 01.mkv", []twinFile{
		{path: "Show - 01.mkv", data: deterministicBytes(64*1024, 15)},
	})
	tw.listOnlyGate = make(chan struct{})
	tw.listOnlyEntered = make(chan struct{}, 1)

	b, _, _ := newTestBackendWithTwin(t, tw, torrentstream.Config{})

	type prepResult struct {
		res torrentstream.PrepareResult
		err error
	}
	doneCh := make(chan prepResult, 1)
	go func() {
		res, err := b.Prepare(context.Background(), torrentstream.PrepareRequest{
			Magnet:    "magnet:?xt=urn:btih:" + testInfohash + "&dn=Show",
			FileIndex: -1,
		})
		doneCh <- prepResult{res: res, err: err}
	}()

	<-tw.listOnlyEntered
	st := b.Status()
	assert.True(t, st.Active)
	assert.Equal(t, torrentstream.PhaseMetadata, st.Phase)
	assert.Equal(t, "Show", st.Name)

	close(tw.listOnlyGate)
	got := <-doneCh
	require.NoError(t, got.err)
	require.NotNil(t, got.res.Source)
}
