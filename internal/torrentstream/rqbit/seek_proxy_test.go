//go:build !android && !ios

package rqbit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

func seekTestHandler(t *testing.T, upstream string, id int, infohash string) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	api := newAPIClient()
	t.Cleanup(api.closeIdle)
	b := &Backend{api: api, sess: &session{
		ctx: ctx, hasTorrent: true, baseURL: upstream, torrentID: id, infohash: infohash,
		trace: playbackTrace{started: time.Now()},
	}}
	return b.Handler()
}

func TestSeekProxyForwardsHEAD(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 63-63/64")
		w.Header().Set("Content-Length", "1")
		if r.Method != http.MethodHead || r.Header.Get("Range") != "bytes=63-63" || r.Header.Get("X-Nagare-Stream-Role") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
	}))
	t.Cleanup(upstream.Close)
	handler := seekTestHandler(t, upstream.URL, 0, testInfohash)
	req := httptest.NewRequest(http.MethodHead, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=63-63")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	require.Equal(t, http.StatusPartialContent, response.Code, "HEAD must reach the sidecar as a HEAD request")
	require.Equal(t, "bytes 63-63/64", response.Header().Get("Content-Range"))
	require.Equal(t, "1", response.Header().Get("Content-Length"))
	require.Empty(t, response.Body.Bytes())
}

func TestSidecarSeparatesPlaybackAndAuxiliaryReads(t *testing.T) {
	const roleHeader = "X-Nagare-Stream-Role"
	roles := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roles <- r.Header.Get(roleHeader)
		w.WriteHeader(http.StatusPartialContent)
	}))
	t.Cleanup(upstream.Close)

	handler := seekTestHandler(t, upstream.URL, 0, testInfohash).(streamHandler)
	handler.backend.sess.retired = &retiredFile{index: 1}
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=512-")
	req.Header.Set(roleHeader, "auxiliary")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	require.Equal(t, http.StatusPartialContent, response.Code)
	require.Equal(t, "playback", <-roles)

	req = httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/1", nil)
	req.Header.Set("Range", "bytes=512-")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	require.Equal(t, http.StatusPartialContent, response.Code)
	require.Equal(t, "auxiliary", <-roles, "retired file cannot take playback priority")

	api := newAPIClient()
	t.Cleanup(api.closeIdle)
	resp, err := api.OpenStream(t.Context(), upstream.URL, 0, 0, "bytes=0-63")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "auxiliary", <-roles)

	resp, err = api.OpenStartupStream(t.Context(), upstream.URL, 0, 0, "bytes=0-63")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "startup", <-roles)
}

func TestSeekProxyDisconnectReleasesOnlyItsRange(t *testing.T) {
	type heldRange struct {
		serve chan struct{}
		done  chan struct{}
	}
	const oldRange = "bytes=0-"
	ranges := map[string]heldRange{}
	for _, value := range []string{oldRange, "bytes=1048576-", "bytes=0-15", "bytes=33554416-33554431"} {
		ranges[value] = heldRange{serve: make(chan struct{}), done: make(chan struct{})}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		held, ok := ranges[r.Header.Get("Range")]
		if !ok {
			http.Error(w, "unexpected Range", http.StatusBadRequest)
			return
		}
		defer close(held.done)
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusPartialContent)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-held.serve:
			_, _ = io.WriteString(w, "x")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(seekTestHandler(t, upstream.URL, 0, testInfohash))
	t.Cleanup(proxy.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	openRange := func(ctx context.Context, value string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/t/"+testInfohash+"/0", nil)
		require.NoError(t, err)
		req.Header.Set("Range", value)
		resp, err := proxy.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		require.Equal(t, http.StatusPartialContent, resp.StatusCode)
		return resp
	}
	old := openRange(ctx, oldRange)
	responses := map[string]*http.Response{}
	for _, value := range []string{"bytes=0-15", "bytes=33554416-33554431", "bytes=1048576-"} {
		responses[value] = openRange(ctx, value)
	}
	select {
	case <-ranges[oldRange].done:
		t.Fatal("a new Range closed the still-connected old reader")
	default:
	}

	require.NoError(t, old.Body.Close())
	select {
	case <-ranges[oldRange].done:
	case <-ctx.Done():
		t.Fatal("the sidecar kept the old Range after its downstream connection closed")
	}
	for value, response := range responses {
		close(ranges[value].serve)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err, value)
		require.Equal(t, "x", string(body), value)
	}
}

func TestV2StreamProxyInjectsTokenAndStripsSpoofedHeaders(t *testing.T) {
	const secretToken = "s3cr3t-v2-token-0123456789abcdef0123456789abcdef"
	const instanceID = "inst-proxy-test"
	fullPayload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_")

	type captured struct {
		method string
		path   string
		token  string
		role   string
		rng    string
	}
	var mu sync.Mutex
	var seen []captured

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, captured{
			method: r.Method,
			path:   r.URL.Path,
			token:  r.Header.Get(V2TokenHeader),
			role:   r.Header.Get("X-Nagare-Stream-Role"),
			rng:    r.Header.Get("Range"),
		})
		mu.Unlock()

		if r.Header.Get(V2TokenHeader) != secretToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		rng := r.Header.Get("Range")
		switch rng {
		case "bytes=-16":
			part := fullPayload[len(fullPayload)-16:]
			w.Header().Set("Content-Range", "bytes 48-63/64")
			w.Header().Set("Content-Length", "16")
			w.WriteHeader(http.StatusPartialContent)
			if r.Method == http.MethodGet {
				_, _ = w.Write(part)
			}
		case "bytes=999-1000":
			w.Header().Set("Content-Range", "bytes */64")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		case "bytes=63-63":
			w.Header().Set("Content-Range", "bytes 63-63/64")
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
		default:
			w.Header().Set("Content-Length", "64")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write(fullPayload)
			}
		}
	}))
	t.Cleanup(upstream.Close)

	v2c := NewV2Client(instanceID, secretToken)
	t.Cleanup(v2c.CloseIdle)
	api := newV2StreamAPI(func() *V2Client { return v2c })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := &Backend{
		api: api,
		sess: &session{
			ctx:        ctx,
			hasTorrent: true,
			baseURL:    upstream.URL,
			torrentID:  7,
			infohash:   testInfohash,
			trace:      playbackTrace{started: time.Now()},
		},
	}
	handler := b.Handler()

	// 1. Suffix Range GET with spoofed external token & role headers.
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=-16")
	req.Header.Set(V2TokenHeader, "evil-spoofed-token")
	req.Header.Set("X-Nagare-Stream-Role", "auxiliary")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, string(fullPayload[len(fullPayload)-16:]), rec.Body.String())

	// 2. HEAD must not send X-Nagare-Stream-Role and must return empty body.
	headReq := httptest.NewRequest(http.MethodHead, "/t/"+testInfohash+"/0", nil)
	headReq.Header.Set("Range", "bytes=63-63")
	headReq.Header.Set("X-Nagare-Stream-Role", "playback")
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	require.Equal(t, http.StatusPartialContent, headRec.Code)
	assert.Empty(t, headRec.Body.Bytes())

	// 3. 416 Range Not Satisfiable passthrough.
	oobReq := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
	oobReq.Header.Set("Range", "bytes=999-1000")
	oobRec := httptest.NewRecorder()
	handler.ServeHTTP(oobRec, oobReq)
	require.Equal(t, http.StatusRequestedRangeNotSatisfiable, oobRec.Code)
	assert.Equal(t, "bytes */64", oobRec.Header().Get("Content-Range"))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 3)
	assert.Equal(t, "/stream/torrents/7/stream/0", seen[0].path)
	assert.Equal(t, secretToken, seen[0].token)
	assert.Equal(t, "playback", seen[0].role)

	// Check token/role on all 3 requests including 416.
	assert.Equal(t, secretToken, seen[2].token)
	assert.Equal(t, "playback", seen[2].role)
	assert.Equal(t, http.MethodHead, seen[1].method)
	assert.Equal(t, "/stream/torrents/7/stream/0", seen[1].path)
	assert.Equal(t, secretToken, seen[1].token)
	assert.Empty(t, seen[1].role, "HEAD must not carry X-Nagare-Stream-Role")
}

func TestV2StreamAPIMutationHeadersAndDeleteScope(t *testing.T) {
	const secretToken = "tok-mutations-0123456789abcdef0123456789abcdef01"
	const instanceID = "inst-mutations"

	type mutReq struct {
		path     string
		query    string
		instance string
		hash     string
		gen      string
		opID     string
	}
	var mu sync.Mutex
	var muts []mutReq

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, secretToken, r.Header.Get(V2TokenHeader))
		if r.Method == http.MethodPost {
			mu.Lock()
			muts = append(muts, mutReq{
				path:     r.URL.Path,
				query:    r.URL.RawQuery,
				instance: r.Header.Get(V2InstanceHeader),
				hash:     r.Header.Get(V2ExpectedHashHeader),
				gen:      r.Header.Get(V2GenerationHeader),
				opID:     r.Header.Get(V2OpIDHeader),
			})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/stream/torrents" {
				_ = json.NewEncoder(w).Encode(addTorrentResponse{
					Details: torrentDetails{InfoHash: testInfohash},
				})
				return
			}
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	v2c := NewV2Client(instanceID, secretToken)
	t.Cleanup(v2c.CloseIdle)
	api := newV2StreamAPI(func() *V2Client { return v2c })
	ctx := context.Background()

	// AddTorrent must NEVER send overwrite=true to v2.
	_, err := api.AddTorrent(ctx, srv.URL, []byte("magnet:?xt=urn:btih:"+testInfohash), addTorrentOpts{
		IsURL:     true,
		Overwrite: true,
		OnlyFiles: []int{0},
	})
	require.NoError(t, err)

	require.NoError(t, pauseTorrentWithHash(ctx, api, srv.URL, 0, testInfohash))
	require.NoError(t, updateOnlyFilesWithHash(ctx, api, srv.URL, 0, []int{1}, testInfohash))
	require.NoError(t, startTorrentWithHash(ctx, api, srv.URL, 0, testInfohash))
	require.NoError(t, deleteTorrentWithHash(ctx, api, srv.URL, 0, testInfohash))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, muts, 5)
	assert.False(t, strings.Contains(muts[0].query, "overwrite="), "v2 AddTorrent must omit overwrite")
	assert.Equal(t, "/stream/torrents/0/pause", muts[1].path)
	assert.Equal(t, "/stream/torrents/0/update_only_files", muts[2].path)
	assert.Equal(t, "/stream/torrents/0/start", muts[3].path)
	assert.Equal(t, "/stream/torrents/0/delete", muts[4].path)

	seenOps := map[string]bool{}
	var prevGen int
	for _, m := range muts[1:] {
		assert.Equal(t, instanceID, m.instance)
		assert.Equal(t, testInfohash, m.hash)
		assert.NotEmpty(t, m.gen)
		var g int
		require.NoError(t, json.Unmarshal([]byte(m.gen), &g))
		assert.Greater(t, g, prevGen, "generation must strictly increase")
		prevGen = g
		assert.NotEmpty(t, m.opID)
		assert.False(t, seenOps[m.opID], "opID must be unique across sequential mutations")
		seenOps[m.opID] = true
	}
}

func TestV2SameHashSwitchStaleDiscardDoesNotRevertNewerEpisode(t *testing.T) {
	const fileSize = 64 * 1024
	const secretToken = "tok-switch-0123456789abcdef0123456789abcdef01234"
	var mu sync.Mutex
	var onlyFileUpdates [][]int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/stream/torrents/0/update_only_files":
			var body struct {
				OnlyFiles []int `json:"only_files"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			mu.Lock()
			onlyFileUpdates = append(onlyFileUpdates, body.OnlyFiles)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/stream/torrents/0/stats/v1":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(torrentStats{
				State:         "live",
				ProgressBytes: fileSize,
				TotalBytes:    fileSize * 3,
				FileProgress:  []uint64{fileSize, fileSize, fileSize},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/stream/torrents/0/stream/"):
			w.Header().Set("Content-Range", "bytes 0-65535/65536")
			w.Header().Set("Content-Length", "65536")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(make([]byte, fileSize))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	v2c := NewV2Client("inst-switch", secretToken)
	t.Cleanup(v2c.CloseIdle)
	api := newV2StreamAPI(func() *V2Client { return v2c })

	origGate := bufferStartBytes
	bufferStartBytes = 1024
	t.Cleanup(func() { bufferStartBytes = origGate })

	epInt := func(n int) *int { return &n }
	strPtr := func(s string) *string { return &s }
	cands := []torrentstream.Candidate{
		{Index: 0, Item: library.Item{FileName: "Show - 01.mkv", RelativePath: "Show/Show - 01.mkv", ParsedTitle: strPtr("Show"), ParsedKind: "main", Episode: epInt(1), Size: fileSize}},
		{Index: 1, Item: library.Item{FileName: "Show - 02.mkv", RelativePath: "Show/Show - 02.mkv", ParsedTitle: strPtr("Show"), ParsedKind: "main", Episode: epInt(2), Size: fileSize}},
		{Index: 2, Item: library.Item{FileName: "Show - 03.mkv", RelativePath: "Show/Show - 03.mkv", ParsedTitle: strPtr("Show"), ParsedKind: "main", Episode: epInt(3), Size: fileSize}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := &Backend{
		api:        api,
		cacheDir:   t.TempDir(),
		streamBase: func() string { return "http://127.0.0.1:0/stream/cap" },
	}
	s := &session{
		backend:    b,
		ctx:        ctx,
		cancel:     cancel,
		hasTorrent: true,
		baseURL:    srv.URL,
		torrentID:  0,
		infohash:   testInfohash,
		index:      0,
		item:       library.Item{FileID: torrentstream.TorrentFileID(testInfohash, 0), FileName: "Show - 01.mkv", RelativePath: "Show/Show - 01.mkv", ParsedTitle: strPtr("Show"), ParsedKind: "main", Episode: epInt(1), Size: fileSize},
		fileSize:   fileSize,
		cands:      cands,
		phase:      torrentstream.PhaseReady,
		trace:      playbackTrace{started: time.Now()},
	}
	b.sess = s

	srcA := s.newSource()
	// Ep 1 -> Ep 2
	srcB, err := b.switchFile(ctx, srcA, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, s.index)
	// During handoff, old ep 1 remains readable via retired slot.
	_, _, _, _, _, curA, okA := s.target(testInfohash, 0)
	assert.True(t, okA)
	assert.False(t, curA)

	// Ep 2 -> Ep 3
	srcC, err := b.switchFile(ctx, srcB, 1)
	require.NoError(t, err)
	assert.Equal(t, 2, s.index)

	// Delayed Discard on B must NOT revert C or emit any update_only_files call.
	mu.Lock()
	updatesBeforeStale := len(onlyFileUpdates)
	mu.Unlock()
	srcB.Discard()
	assert.Equal(t, 2, s.index, "stale Discard on B must not overwrite C")
	mu.Lock()
	assert.Equal(t, updatesBeforeStale, len(onlyFileUpdates), "stale Discard must not send update_only_files")
	mu.Unlock()

	// Discard on current C cleanly reverts to B.
	srcC.Discard()
	assert.Equal(t, 1, s.index, "Discard on active C must revert to B")

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, len(onlyFileUpdates), 3)
	assert.Equal(t, []int{1}, onlyFileUpdates[len(onlyFileUpdates)-1])
}
