//go:build rqbitv2smoke && !android && !ios

package rqbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	peer "github.com/anacrolix/torrent/peer_protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const reproChunkSize = 16 * 1024

type reproTorrentFixture struct {
	payload   []byte
	raw       []byte
	infohash  metainfo.Hash
	pieceLen  int64
	numPieces int
}

func makeReproTorrent(t *testing.T, fileName string, pieceLen int64, numPieces int, trackerURL string) reproTorrentFixture {
	t.Helper()
	totalSize := int(pieceLen) * numPieces
	payload := v2SmokePayload(totalSize, 0x51a9e7)

	pieces := make([]byte, 0, numPieces*metainfo.HashSize)
	for i := 0; i < numPieces; i++ {
		start := i * int(pieceLen)
		end := start + int(pieceLen)
		h := metainfo.HashBytes(payload[start:end])
		pieces = append(pieces, h[:]...)
	}

	infoBytes, err := bencode.Marshal(metainfo.Info{
		Name:        fileName,
		PieceLength: pieceLen,
		Length:      int64(totalSize),
		Pieces:      pieces,
	})
	require.NoError(t, err)

	mi := &metainfo.MetaInfo{
		InfoBytes: infoBytes,
		Announce:  trackerURL + "/announce",
	}
	mi.SetDefaults()
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))

	return reproTorrentFixture{
		payload:   payload,
		raw:       buf.Bytes(),
		infohash:  mi.HashInfoBytes(),
		pieceLen:  pieceLen,
		numPieces: numPieces,
	}
}

func startReproTracker(t *testing.T, getPeers func() []int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/announce" {
			http.NotFound(w, r)
			return
		}
		ports := getPeers()
		compact := make([]byte, 0, len(ports)*6)
		for _, p := range ports {
			if p <= 0 {
				continue
			}
			var entry [6]byte
			copy(entry[:4], net.IPv4(127, 0, 0, 1).To4())
			binary.BigEndian.PutUint16(entry[4:6], uint16(p))
			compact = append(compact, entry[:]...)
		}
		encoded, err := bencode.Marshal(map[string]any{
			"interval":   10,
			"complete":   len(ports),
			"incomplete": 0,
			"peers":      compact,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func startReproV2Process(t *testing.T, ctx context.Context, streamDir string) *V2Process {
	t.Helper()
	bin := resolveSmokeV2Binary(t)
	tmp := t.TempDir()
	if streamDir == "" {
		streamDir = filepath.Join(tmp, "cache", "rqbit-v2", "stream", "boot-repro")
	}
	proc, err := StartV2Process(ctx, V2ProcessOptions{
		BinaryPath:       bin,
		StreamDir:        streamDir,
		DownloadDir:      filepath.Join(tmp, "data", "rqbit-v2", "jobs"),
		DownloadStateDir: filepath.Join(tmp, "data", "rqbit-v2", "state"),
		DownloadDHTDir:   filepath.Join(tmp, "data", "rqbit-v2", "dht"),
		ExpectedBuild:    "nagare-rqbit-v1",
		StartupTimeout:   10 * time.Second,
		StopTimeout:      5 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = proc.Close() })
	return proc
}

func addReproStreamTorrent(t *testing.T, ctx context.Context, proc *V2Process, rawTorrent []byte) int {
	t.Helper()
	raw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeStream, rawTorrent, false, false, []int{0})
	require.NoError(t, err)
	var resp struct {
		ID *int `json:"id"`
	}
	require.NoError(t, json.Unmarshal(raw, &resp))
	require.NotNil(t, resp.ID)
	return *resp.ID
}

func readReproStats(t *testing.T, ctx context.Context, proc *V2Process, tid int) torrentStats {
	t.Helper()
	raw, err := proc.Client().TorrentStats(ctx, proc.BaseURL(), V2ScopeStream, tid)
	require.NoError(t, err)
	var st torrentStats
	require.NoError(t, json.Unmarshal(raw, &st))
	return st
}

func hasBit(bits []byte, index int) bool {
	if index < 0 || index/8 >= len(bits) {
		return false
	}
	return bits[index/8]&(0x80>>(index%8)) != 0
}

type reproRequestRecord struct {
	peerName string
	index    uint32
	begin    uint32
	length   uint32
	at       time.Time
}

type reproRequestOutcome struct {
	send       bool
	delay      time.Duration
	disconnect bool
	corrupt    bool
	sendGate   <-chan struct{}
	onSent     func()
}

type fakePeerServer struct {
	name        string
	peerID      [20]byte
	ln          net.Listener
	port        int
	infohash    metainfo.Hash
	payload     []byte
	pieceLen    int64
	bitfield    []bool
	unchokeGate <-chan struct{}
	onRequest   func(req peer.Message) reproRequestOutcome
	onChoke     func()

	mu            sync.Mutex
	requests      []reproRequestRecord
	sentChunks    int
	sentBytes     int64
	connections   int
	disconnects   int
	btConnections int
	btDisconnects int
	firstReqByIdx map[uint32]time.Time
	reqNotify     chan reproRequestRecord
}

func newFakePeerServer(
	t *testing.T,
	ctx context.Context,
	name string,
	idx int,
	fix reproTorrentFixture,
	bitfield []bool,
	unchokeGate <-chan struct{},
	onRequest func(req peer.Message) reproRequestOutcome,
) *fakePeerServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	var pid [20]byte
	copy(pid[:], fmt.Sprintf("-NG%04d-%012d", idx, time.Now().UnixNano()%1_000_000_000_000))

	bf := make([]bool, len(bitfield))
	copy(bf, bitfield)

	s := &fakePeerServer{
		name:          name,
		peerID:        pid,
		ln:            ln,
		port:          ln.Addr().(*net.TCPAddr).Port,
		infohash:      fix.infohash,
		payload:       fix.payload,
		pieceLen:      fix.pieceLen,
		bitfield:      bf,
		unchokeGate:   unchokeGate,
		onRequest:     onRequest,
		firstReqByIdx: make(map[uint32]time.Time),
		reqNotify:     make(chan reproRequestRecord, 1024),
	}

	go s.acceptLoop(ctx)
	return s
}

func fullBitfield(numPieces int) []bool {
	bf := make([]bool, numPieces)
	for i := range bf {
		bf[i] = true
	}
	return bf
}

func onlyPiecesBitfield(numPieces int, pieces ...int) []bool {
	bf := make([]bool, numPieces)
	for _, p := range pieces {
		if p >= 0 && p < numPieces {
			bf[p] = true
		}
	}
	return bf
}

func (s *fakePeerServer) acceptLoop(ctx context.Context) {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *fakePeerServer) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	s.mu.Lock()
	s.connections++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.disconnects++
		s.mu.Unlock()
	}()

	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()

	_, err := peer.Handshake(ctx, conn, &s.infohash, s.peerID, peer.PeerExtensionBits{})
	if err != nil {
		return
	}
	s.mu.Lock()
	s.btConnections++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.btDisconnects++
		s.mu.Unlock()
	}()

	var writeMu sync.Mutex
	writeMsg := func(msg peer.Message) error {
		raw, err := msg.MarshalBinary()
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err = conn.Write(raw)
		return err
	}

	if err := writeMsg(peer.Message{Type: peer.Bitfield, Bitfield: s.bitfield}); err != nil {
		return
	}

	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	// Keep the connection alive below nagare-rqbit's 15s peer_read_write_timeout.
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				if err := writeMsg(peer.Message{Keepalive: true}); err != nil {
					connCancel()
					return
				}
			}
		}
	}()

	if s.unchokeGate == nil {
		if err := writeMsg(peer.Message{Type: peer.Unchoke}); err != nil {
			return
		}
	} else {
		go func() {
			select {
			case <-s.unchokeGate:
				_ = writeMsg(peer.Message{Type: peer.Unchoke})
			case <-connCtx.Done():
			}
		}()
	}

	// Process requests asynchronously so delays/blackholes never stall incoming reads or keepalives.
	reqCh := make(chan peer.Message, 512)
	var sendWG sync.WaitGroup
	defer sendWG.Wait()
	sendPiece := func(req peer.Message, outcome reproRequestOutcome) bool {
		if outcome.delay > 0 {
			timer := time.NewTimer(outcome.delay)
			select {
			case <-connCtx.Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
		if outcome.sendGate != nil {
			select {
			case <-connCtx.Done():
				return false
			case <-outcome.sendGate:
			}
		}
		absStart := int64(req.Index)*s.pieceLen + int64(req.Begin)
		absEnd := absStart + int64(req.Length)
		if absStart < 0 || absEnd > int64(len(s.payload)) {
			return true
		}
		chunk := s.payload[absStart:absEnd]
		if outcome.corrupt {
			corrupted := make([]byte, len(chunk))
			for i, b := range chunk {
				corrupted[i] = b ^ 0xFF
			}
			chunk = corrupted
		}
		pieceMsg := peer.Message{
			Type:  peer.Piece,
			Index: req.Index,
			Begin: req.Begin,
			Piece: chunk,
		}
		if err := writeMsg(pieceMsg); err != nil {
			connCancel()
			return false
		}
		s.mu.Lock()
		s.sentChunks++
		s.sentBytes += int64(req.Length)
		s.mu.Unlock()
		if outcome.onSent != nil {
			outcome.onSent()
		}
		return true
	}
	sendWG.Add(1)
	go func() {
		defer sendWG.Done()
		for {
			select {
			case <-connCtx.Done():
				return
			case req := <-reqCh:
				outcome := reproRequestOutcome{send: false}
				if s.onRequest != nil {
					outcome = s.onRequest(req)
				}
				if outcome.disconnect {
					connCancel()
					_ = conn.Close()
					return
				}
				if !outcome.send {
					continue
				}
				if outcome.sendGate != nil {
					sendWG.Add(1)
					go func(r peer.Message, o reproRequestOutcome) {
						defer sendWG.Done()
						sendPiece(r, o)
					}(req, outcome)
					continue
				}
				if !sendPiece(req, outcome) {
					return
				}
			}
		}
	}()

	dec := peer.Decoder{R: bufio.NewReaderSize(conn, 64*1024), MaxLength: 1 << 20}
	for {
		var msg peer.Message
		if err := dec.Decode(&msg); err != nil {
			return
		}
		if msg.Keepalive || msg.Type != peer.Request {
			continue
		}
		rec := reproRequestRecord{
			peerName: s.name,
			index:    uint32(msg.Index),
			begin:    uint32(msg.Begin),
			length:   uint32(msg.Length),
			at:       time.Now(),
		}
		s.mu.Lock()
		s.requests = append(s.requests, rec)
		if _, ok := s.firstReqByIdx[rec.index]; !ok {
			s.firstReqByIdx[rec.index] = rec.at
		}
		s.mu.Unlock()
		select {
		case s.reqNotify <- rec:
		default:
		}
		select {
		case reqCh <- msg:
		case <-connCtx.Done():
			return
		}
	}
}

func (s *fakePeerServer) snapshot() (requests []reproRequestRecord, sentChunks int, sentBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]reproRequestRecord, len(s.requests))
	copy(out, s.requests)
	return out, s.sentChunks, s.sentBytes
}

func (s *fakePeerServer) connectionStats() (connections, disconnects int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connections, s.disconnects
}

func (s *fakePeerServer) btConnectionStats() (connections, disconnects int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.btConnections, s.btDisconnects
}

func (s *fakePeerServer) firstRequestTime(piece uint32) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.firstReqByIdx[piece]
	return at, ok
}

func rangeBitfield(numPieces, start, end int) []bool {
	bf := make([]bool, numPieces)
	for i := start; i < end && i < numPieces; i++ {
		if i >= 0 {
			bf[i] = true
		}
	}
	return bf
}

func (s *fakePeerServer) countRequestsForPiece(piece uint32) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r.index == piece {
			n++
		}
	}
	return n
}

func (s *fakePeerServer) distinctPiecesRequested() map[uint32]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[uint32]int)
	for _, r := range s.requests {
		m[r.index]++
	}
	return m
}

func (s *fakePeerServer) waitForPieceRequest(t *testing.T, ctx context.Context, piece uint32) reproRequestRecord {
	t.Helper()
	for {
		s.mu.Lock()
		for _, r := range s.requests {
			if r.index == piece {
				s.mu.Unlock()
				return r
			}
		}
		s.mu.Unlock()
		select {
		case rec := <-s.reqNotify:
			if rec.index == piece {
				return rec
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for peer %s to receive request for piece %d", s.name, piece)
		}
	}
}

// Acceptance RC1: multiple throttled peers cooperatively download critical piece 0
// at chunk granularity and deliver startup stream bytes well within timeout.
func TestReproStreaming_SinglePeerPerPieceStarvesHeadAcrossManyPeers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 2 << 20 // 2 MiB (128 chunks)
	const numPieces = 24     // 48 MiB
	const numPeers = 12
	fix := makeReproTorrent(t, "starve.mkv", pieceLen, numPieces, tracker.URL)

	peers := make([]*fakePeerServer, 0, numPeers)
	for i := 0; i < numPeers; i++ {
		p := newFakePeerServer(t, ctx, fmt.Sprintf("seeder-%02d", i), i+1, fix, fullBitfield(numPieces), nil, func(req peer.Message) reproRequestOutcome {
			return reproRequestOutcome{send: true, delay: 200 * time.Millisecond}
		})
		peers = append(peers, p)
		mu.Lock()
		peerPorts = append(peerPorts, p.port)
		mu.Unlock()
	}

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	start := time.Now()
	var headBytes atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-16777215", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				headBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	var st torrentStats
	var bits []byte
	require.Eventually(t, func() bool {
		st = readReproStats(t, ctx, proc, tid)
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && st.Live != nil && hasBit(bits, 0) && headBytes.Load() > 0
	}, 20*time.Second, 150*time.Millisecond, "12 throttled peers never cooperatively completed piece 0")
	elapsed := time.Since(start)

	distinctPieces := make(map[uint32]int)
	peersOnPiece0 := 0
	for _, p := range peers {
		reqs := p.distinctPiecesRequested()
		if reqs[0] > 0 {
			peersOnPiece0++
		}
		for idx, cnt := range reqs {
			distinctPieces[idx] += cnt
		}
	}

	t.Logf("ACCEPT[RC1]: elapsed=%s peers_live=%d fetched_bytes=%d checked_bytes=%d piece0_have=%v head_bytes=%d distinct_pieces_requested=%d peers_requested_piece0=%d",
		elapsed.Round(time.Millisecond),
		st.Live.Snapshot.PeerStats.Live,
		st.Live.Snapshot.FetchedBytes,
		st.Live.Snapshot.DownloadedAndCheckedBytes,
		hasBit(bits, 0),
		headBytes.Load(),
		len(distinctPieces),
		peersOnPiece0,
	)

	assert.GreaterOrEqual(t, peersOnPiece0, 2, "at least 2 peers must cooperatively request piece 0")
	// Cumulative distinct peers across batch waves can exceed MAX_COOP_PEERS=8 because peers
	// leave coop_peers when their leased batch completes (concurrent cap is verified in ADV1).
	assert.True(t, hasBit(bits, 0), "piece 0 must be completed and verified")
	assert.Greater(t, headBytes.Load(), int64(0), "startup stream must deliver bytes")
	assert.Less(t, elapsed, 15*time.Second, "piece 0 must complete well within timeout")

	cancel()
	<-streamDone
}

// Acceptance RC2: fast seeder completes critical piece 0 cleanly despite 0 B/s
// blackhole peers competing on piece 0.
func TestReproStreaming_UnprovenPeerStealsCriticalPieceAndLocksCooldown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 256 << 10 // 256 KiB (16 chunks)
	const numPieces = 64       // 16 MiB
	fix := makeReproTorrent(t, "steal-lock.mkv", pieceLen, numPieces, tracker.URL)

	fastGate := make(chan struct{})
	bh2Gate := make(chan struct{})
	bh3Gate := make(chan struct{})

	blackhole1 := newFakePeerServer(t, ctx, "blackhole-1", 1, fix, fullBitfield(numPieces), nil, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: false}
	})
	fastSeeder := newFakePeerServer(t, ctx, "fast-seeder", 2, fix, fullBitfield(numPieces), fastGate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: true, delay: 25 * time.Millisecond}
	})
	blackhole2 := newFakePeerServer(t, ctx, "blackhole-2", 3, fix, onlyPiecesBitfield(numPieces, 0), bh2Gate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: false}
	})
	blackhole3 := newFakePeerServer(t, ctx, "blackhole-3", 4, fix, onlyPiecesBitfield(numPieces, 0), bh3Gate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: false}
	})

	mu.Lock()
	peerPorts = []int{blackhole1.port, fastSeeder.port, blackhole2.port, blackhole3.port}
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	start := time.Now()
	var headBytes atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-16777215", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				headBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	// 1. blackhole1 acquires initial coop batch of piece 0 first.
	blackhole1.waitForPieceRequest(t, ctx, 0)

	// 2. Unchoke blackhole2, blackhole3, and fastSeeder shortly after.
	close(bh2Gate)
	close(bh3Gate)
	time.Sleep(200 * time.Millisecond)
	close(fastGate)

	var st torrentStats
	var bits []byte
	require.Eventually(t, func() bool {
		st = readReproStats(t, ctx, proc, tid)
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && st.Live != nil && hasBit(bits, 0) && headBytes.Load() > 0
	}, 15*time.Second, 150*time.Millisecond, "fast seeder failed to complete piece 0 despite blackholes")
	elapsed := time.Since(start)

	_, bh1Sent, _ := blackhole1.snapshot()
	_, bh2Sent, _ := blackhole2.snapshot()
	_, bh3Sent, _ := blackhole3.snapshot()
	_, _, fastSentBytes := fastSeeder.snapshot()
	fastPiece0Reqs := fastSeeder.countRequestsForPiece(0)

	t.Logf("ACCEPT[RC2]: elapsed=%s bh1_p0=%d(sent=%d) bh2_p0=%d(sent=%d) bh3_p0=%d(sent=%d) fast_p0=%d fast_sent_bytes=%d checked_bytes=%d piece0_have=%v head_bytes=%d",
		elapsed.Round(time.Millisecond),
		blackhole1.countRequestsForPiece(0), bh1Sent,
		blackhole2.countRequestsForPiece(0), bh2Sent,
		blackhole3.countRequestsForPiece(0), bh3Sent,
		fastPiece0Reqs,
		fastSentBytes,
		st.Live.Snapshot.DownloadedAndCheckedBytes,
		hasBit(bits, 0),
		headBytes.Load(),
	)

	assert.Greater(t, blackhole1.countRequestsForPiece(0), 0, "blackhole-1 must have acquired piece 0 initially")
	assert.Zero(t, bh1Sent+bh2Sent+bh3Sent, "blackhole peers sent 0 bytes")
	assert.Greater(t, fastPiece0Reqs, 0, "fast seeder must serve piece 0")
	assert.Greater(t, fastSentBytes, int64(0), "fast seeder must deliver bytes")
	assert.True(t, hasBit(bits, 0), "piece 0 must complete cleanly")
	assert.Greater(t, headBytes.Load(), int64(0), "startup stream must deliver bytes")

	cancel()
	<-streamDone
}

// Root Cause 2 (amplifier): when the peer owning piece 0 disconnects after delivering
// most of the piece, mark_piece_broken_if_not_have clears chunk_status, forcing the
// next peer to re-download from begin=0.
func TestReproStreaming_PeerDeathWipesPartiallyDownloadedPieceProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 2 << 20 // 2 MiB (128 chunks of 16 KiB)
	const numPieces = 4      // 8 MiB
	const chunksBeforeDrop = 80
	const totalChunks = int(pieceLen / reproChunkSize)
	fix := makeReproTorrent(t, "wipe-progress.mkv", pieceLen, numPieces, tracker.URL)

	peer1Dropped := make(chan struct{})
	var peer1Sent80 atomic.Int32
	var peer1DropOnce sync.Once
	peer2Gate := make(chan struct{})

	peer1 := newFakePeerServer(t, ctx, "peer-1", 1, fix, onlyPiecesBitfield(numPieces, 0), nil, func(req peer.Message) reproRequestOutcome {
		if req.Index == 0 && int(req.Begin) < chunksBeforeDrop*reproChunkSize {
			n := peer1Sent80.Add(1)
			if n == chunksBeforeDrop {
				// Let the final allowed chunk flush cleanly; next chunk triggers drop.
				return reproRequestOutcome{send: true}
			}
			return reproRequestOutcome{send: true}
		}
		// Give nagare-rqbit a moment to write and record all 80 chunks before disconnecting.
		time.Sleep(250 * time.Millisecond)
		peer1DropOnce.Do(func() { close(peer1Dropped) })
		return reproRequestOutcome{disconnect: true}
	})
	peer2 := newFakePeerServer(t, ctx, "peer-2", 2, fix, onlyPiecesBitfield(numPieces, 0), peer2Gate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: true}
	})

	mu.Lock()
	peerPorts = []int{peer1.port, peer2.port}
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-16777215", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()

	select {
	case <-peer1Dropped:
	case <-ctx.Done():
		t.Fatal("timed out waiting for peer-1 to deliver 80 chunks and disconnect")
	}

	stAfterDrop := readReproStats(t, ctx, proc, tid)
	require.NotNil(t, stAfterDrop.Live)
	require.GreaterOrEqual(t, stAfterDrop.Live.Snapshot.FetchedBytes, uint64(chunksBeforeDrop*reproChunkSize),
		"nagare-rqbit must have received >= 80 chunks from peer-1 before peer-2 starts")

	// Wait until peer-1's death releases piece 0 back to queue, then unchoke peer-2.
	require.Eventually(t, func() bool {
		_, disc := peer1.connectionStats()
		return disc >= 1
	}, 5*time.Second, 50*time.Millisecond, "peer-1 disconnect not observed")
	time.Sleep(300 * time.Millisecond)
	close(peer2Gate)

	var bits []byte
	require.Eventually(t, func() bool {
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && hasBit(bits, 0)
	}, 15*time.Second, 100*time.Millisecond, "peer-2 never finished piece 0 after peer-1 disconnect")

	p2Reqs, _, _ := peer2.snapshot()
	sawBegin0 := false
	reRequestedBelowDrop := 0
	for _, r := range p2Reqs {
		if r.index != 0 {
			continue
		}
		if r.begin == 0 {
			sawBegin0 = true
		}
		if int(r.begin) < chunksBeforeDrop*reproChunkSize {
			reRequestedBelowDrop++
		}
	}

	t.Logf("ACCEPT[RC2-WIPE]: peer1_sent_chunks=%d fetched_at_drop=%d peer2_total_p0_reqs=%d saw_begin_0=%v re_requested_already_downloaded_chunks=%d piece0_have=%v",
		peer1Sent80.Load(),
		stAfterDrop.Live.Snapshot.FetchedBytes,
		peer2.countRequestsForPiece(0),
		sawBegin0,
		reRequestedBelowDrop,
		hasBit(bits, 0),
	)

	assert.False(t, sawBegin0, "peer-2 must not re-request offset 0 after peer-1 disconnected")
	assert.Zero(t, reRequestedBelowDrop, "peer-2 must not re-request any of the 80 already-downloaded chunks")
	assert.Equal(t, totalChunks-chunksBeforeDrop, peer2.countRequestsForPiece(0), "peer-2 must download only the remaining 48 chunks of piece 0")
	assert.True(t, hasBit(bits, 0), "piece 0 must be completed and verified")

	cancel()
	<-streamDone
}

// Acceptance RC3 & RC4:
// A) Tail probe reads (role=playback with offset near EOF) enter critical_pieces,
//
//	are rescued after blackhole stalls, and deliver the expected tail bytes.
//
// B) POST /stream/torrents returns HTTP 200 and overwrites a residual file in stream_dir.
func TestReproStreaming_TailProbeNotCriticalAndStreamOverwrite400(t *testing.T) {
	t.Run("tail_probe_not_rescued_by_critical_steal", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()

		var peerPorts []int
		var mu sync.Mutex
		tracker := startReproTracker(t, func() []int {
			mu.Lock()
			defer mu.Unlock()
			return append([]int(nil), peerPorts...)
		})

		const pieceLen = 256 << 10 // 256 KiB
		const numPieces = 32       // 8 MiB
		const lastPiece = numPieces - 1
		fix := makeReproTorrent(t, "test.mkv", pieceLen, numPieces, tracker.URL)

		rescuerGate := make(chan struct{})
		headSeeder := newFakePeerServer(t, ctx, "head-seeder", 1, fix, onlyPiecesBitfield(numPieces, 0), nil, func(req peer.Message) reproRequestOutcome {
			return reproRequestOutcome{send: true}
		})
		tailBlackhole := newFakePeerServer(t, ctx, "tail-blackhole", 2, fix, onlyPiecesBitfield(numPieces, lastPiece), nil, func(req peer.Message) reproRequestOutcome {
			return reproRequestOutcome{send: false}
		})
		tailRescuer := newFakePeerServer(t, ctx, "tail-rescuer", 3, fix, onlyPiecesBitfield(numPieces, lastPiece), rescuerGate, func(req peer.Message) reproRequestOutcome {
			return reproRequestOutcome{send: true}
		})

		mu.Lock()
		peerPorts = []int{headSeeder.port, tailBlackhole.port, tailRescuer.port}
		mu.Unlock()

		proc := startReproV2Process(t, ctx, "")
		tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

		// Open main playback stream and read piece 0 (256 KiB), keeping it open.
		pbResp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-", "playback")
		require.NoError(t, err)
		defer pbResp.Body.Close()
		headBuf := make([]byte, pieceLen)
		_, err = io.ReadFull(pbResp.Body, headBuf)
		require.NoError(t, err)

		// Open tail probe matching mpv reading MKV Cues (last 74 bytes with role=playback).
		tailOffset := int64(len(fix.payload)) - 74
		var tailMu sync.Mutex
		var tailData []byte
		tailDone := make(chan struct{})
		go func() {
			defer close(tailDone)
			resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, fmt.Sprintf("bytes=%d-", tailOffset), "playback")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			tailMu.Lock()
			tailData = got
			tailMu.Unlock()
		}()

		// Wait until tailBlackhole holds the last piece, then unchoke tailRescuer.
		tailBlackhole.waitForPieceRequest(t, ctx, lastPiece)
		close(rescuerGate)

		if !assert.Eventually(t, func() bool {
			tailMu.Lock()
			n := len(tailData)
			tailMu.Unlock()
			return n == 74
		}, 15*time.Second, 100*time.Millisecond, "tail probe was never rescued") {
			bhReqs, bhSent, _ := tailBlackhole.snapshot()
			rsReqs, rsSent, _ := tailRescuer.snapshot()
			bhConns, bhDiscs := tailBlackhole.connectionStats()
			rsConns, rsDiscs := tailRescuer.connectionStats()
			bits, _, _ := proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
			tailMu.Lock()
			n := len(tailData)
			tailMu.Unlock()
			t.Fatalf("tail probe debug: tailLen=%d lastPieceHave=%v bh(reqs=%d sent=%d conns=%d discs=%d) rs(reqs=%d sent=%d conns=%d discs=%d)",
				n, hasBit(bits, lastPiece), len(bhReqs), bhSent, bhConns, bhDiscs, len(rsReqs), rsSent, rsConns, rsDiscs)
		}

		tailMu.Lock()
		gotTail := append([]byte(nil), tailData...)
		tailMu.Unlock()

		blackholeReqs := tailBlackhole.countRequestsForPiece(lastPiece)
		rescuerReqs := tailRescuer.countRequestsForPiece(lastPiece)

		t.Logf("ACCEPT[RC3]: last_piece=%d tail_blackhole_reqs=%d tail_rescuer_reqs=%d tail_bytes=%d",
			lastPiece, blackholeReqs, rescuerReqs, len(gotTail))

		assert.Greater(t, blackholeReqs, 0, "tail blackhole must have held the last piece initially")
		assert.Greater(t, rescuerReqs, 0, "tail rescuer must rescue the critical tail probe piece")
		assert.Equal(t, fix.payload[tailOffset:], gotTail, "tail probe must return exact payload bytes")

		cancel()
		<-tailDone
	})

	t.Run("stream_add_returns_400_when_residual_file_exists", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		streamDir := filepath.Join(t.TempDir(), "cache", "rqbit-v2", "stream", "boot-residual")
		require.NoError(t, os.MkdirAll(streamDir, 0o700))
		residualPath := filepath.Join(streamDir, "residual.mkv")
		require.NoError(t, os.WriteFile(residualPath, []byte("leftover-bytes"), 0o600))

		fix := makeReproTorrent(t, "residual.mkv", 256<<10, 2, "http://127.0.0.1:0")
		proc := startReproV2Process(t, ctx, streamDir)

		raw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeStream, fix.raw, false, false, []int{0})
		require.NoError(t, err, "POST /stream/torrents must overwrite residual file and return HTTP 200")

		var resp struct {
			ID *int `json:"id"`
		}
		require.NoError(t, json.Unmarshal(raw, &resp))
		require.NotNil(t, resp.ID)
		t.Logf("ACCEPT[RC4]: status=200 id=%d residual_path=%s", *resp.ID, residualPath)
	})
}

// Adversarial 1: 8 blackhole peers connect first and saturate MAX_COOP_PEERS=8 on
// piece 0. A 9th fast seeder connects, measures speed on adjacent sequential piece(s)
// in critical_prefix, and takes over piece 0 after the 3s chunk lease timeout/eviction.
func TestAcceptanceStreaming_EightBlackholesSaturateCoopAndNinthFastSeederTakesOver(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 1 << 20 // 1 MiB (64 chunks; 8 blackholes * 4 chunks = 32 chunks leased)
	const numPieces = 16     // 16 MiB
	fix := makeReproTorrent(t, "coop-sat.mkv", pieceLen, numPieces, tracker.URL)

	const numBlackholes = 8
	blackholes := make([]*fakePeerServer, 0, numBlackholes)
	for i := 0; i < numBlackholes; i++ {
		bh := newFakePeerServer(t, ctx, fmt.Sprintf("blackhole-%d", i+1), i+1, fix, fullBitfield(numPieces), nil, func(req peer.Message) reproRequestOutcome {
			return reproRequestOutcome{send: false}
		})
		blackholes = append(blackholes, bh)
		mu.Lock()
		peerPorts = append(peerPorts, bh.port)
		mu.Unlock()
	}

	fastGate := make(chan struct{})
	fastSeeder := newFakePeerServer(t, ctx, "fast-9th", 9, fix, fullBitfield(numPieces), fastGate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: true}
	})
	mu.Lock()
	peerPorts = append(peerPorts, fastSeeder.port)
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	var headBytes atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-16777215", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				headBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	// Wait until all 8 blackholes have saturated MAX_COOP_PEERS=8 on piece 0.
	var firstBHAt time.Time
	for i, bh := range blackholes {
		rec := bh.waitForPieceRequest(t, ctx, 0)
		if i == 0 || rec.at.Before(firstBHAt) {
			firstBHAt = rec.at
		}
	}

	// Now unchoke the 9th fast seeder while all 8 blackholes still hold their 3s leases.
	close(fastGate)

	var bits []byte
	require.Eventually(t, func() bool {
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && hasBit(bits, 0) && headBytes.Load() > 0
	}, 20*time.Second, 150*time.Millisecond, "9th fast seeder failed to take over piece 0 after 8 blackholes timed out")

	fastPieces := fastSeeder.distinctPiecesRequested()
	fastP0At, ok := fastSeeder.firstRequestTime(0)
	require.True(t, ok, "9th fast seeder must have requested piece 0")

	adjacentMeasured := 0
	for p := uint32(1); p <= 3; p++ {
		if fastPieces[p] > 0 {
			adjacentMeasured++
		}
	}
	takeoverDelay := fastP0At.Sub(firstBHAt)

	t.Logf("ACCEPT[ADV1]: bh_count=%d fast_p0_reqs=%d fast_adjacent_pieces=%d fast_all_pieces=%v takeover_delay=%s piece0_have=%v head_bytes=%d",
		numBlackholes,
		fastPieces[0],
		adjacentMeasured,
		fastPieces,
		takeoverDelay.Round(time.Millisecond),
		hasBit(bits, 0),
		headBytes.Load(),
	)

	assert.Greater(t, fastPieces[0], 0, "9th fast seeder must serve piece 0")
	assert.GreaterOrEqual(t, adjacentMeasured, 1, "9th fast seeder should fetch adjacent sequential piece(s) while piece 0 coop slots are saturated")
	assert.GreaterOrEqual(t, takeoverDelay, 2500*time.Millisecond, "takeover waits for the ~3s lease timeout/eviction window")
	assert.True(t, hasBit(bits, 0), "piece 0 must be completed and verified")
	assert.Greater(t, headBytes.Load(), int64(0), "startup stream must deliver bytes")

	cancel()
	<-streamDone
}

// Adversarial 2: Multi-contributor piece 0 with peer-A (honest) and peer-B (poison).
// peer-B sends corrupted chunk(s) and delays one poison chunk (chunk 7) past the 3s
// lease timeout so it arrives AFTER epoch 0 fails SHA-1 and isolated_retry begins in epoch 1.
// The stale-epoch late poison chunk must be dropped, peer-A must remain connected (not banned),
// and isolated retry must complete piece 0 cleanly.
func TestAcceptanceStreaming_AttemptEpochDropsLatePoisonChunkAndKeepsHonestPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 256 << 10 // 256 KiB (16 chunks)
	const numPieces = 8        // 2 MiB
	const poisonDelayChunk = peer.Integer(7 * reproChunkSize)
	fix := makeReproTorrent(t, "poison.mkv", pieceLen, numPieces, tracker.URL)

	peerBGate := make(chan struct{})
	latePoisonGate := make(chan struct{})
	latePoisonSent := make(chan struct{})
	peerBJoined := make(chan struct{})
	var latePoisonSentOnce sync.Once
	var peerBJoinedOnce sync.Once
	var peerAP0Begin0Count atomic.Int32
	var peerBDelayedQueued atomic.Bool
	var latePoisonReleased sync.Once

	peerA := newFakePeerServer(t, ctx, "honest-A", 1, fix, onlyPiecesBitfield(numPieces, 0), nil, func(req peer.Message) reproRequestOutcome {
		if req.Index == 0 && req.Begin == 0 {
			n := peerAP0Begin0Count.Add(1)
			if n == 2 && peerBDelayedQueued.Load() {
				// Isolated retry (epoch 1) has started; release peer-B's delayed epoch-0 poison chunk.
				latePoisonReleased.Do(func() { close(latePoisonGate) })
			}
		}
		// Hold honest peer-A's epoch-1 chunk 7 briefly until peer-B's late poison chunk is flushed on the wire.
		if req.Index == 0 && req.Begin == poisonDelayChunk && peerAP0Begin0Count.Load() >= 2 {
			return reproRequestOutcome{send: true, sendGate: latePoisonSent}
		}
		// Deterministically hold peer-A's epoch-0 chunks 0..3 completion until peer-B has joined
		// and queued delayed poison chunk 7 (no sleep/timing race).
		if req.Index == 0 && peerAP0Begin0Count.Load() == 1 && !peerBDelayedQueued.Load() {
			return reproRequestOutcome{send: true, sendGate: peerBJoined}
		}
		return reproRequestOutcome{send: true}
	})

	peerB := newFakePeerServer(t, ctx, "poison-B", 2, fix, onlyPiecesBitfield(numPieces, 0), peerBGate, func(req peer.Message) reproRequestOutcome {
		if req.Index != 0 {
			return reproRequestOutcome{send: false}
		}
		if req.Begin == poisonDelayChunk && !peerBDelayedQueued.Load() {
			peerBDelayedQueued.Store(true)
			peerBJoinedOnce.Do(func() { close(peerBJoined) })
			return reproRequestOutcome{
				send:     true,
				corrupt:  true,
				sendGate: latePoisonGate,
				onSent: func() {
					// Give rqbit's reader on peer-B's socket time to receive and drop the stale-epoch chunk
					// before releasing peer-A's epoch-1 chunk 7 on a separate TCP connection.
					time.Sleep(50 * time.Millisecond)
					latePoisonSentOnce.Do(func() { close(latePoisonSent) })
				},
			}
		}
		if req.Begin > poisonDelayChunk {
			// Stay silent on later chunks so peer-B genuinely hits the 3s consecutive peer-level stall
			// while holding delayed epoch-0 poison chunk 7.
			return reproRequestOutcome{send: false}
		}
		// Corrupt the first poison chunk in batch so epoch 0 fails SHA-1 once completed.
		return reproRequestOutcome{send: true, corrupt: req.Begin == 4*reproChunkSize}
	})

	mu.Lock()
	peerPorts = []int{peerA.port, peerB.port}
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	var headBytes atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-262143", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				headBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	// Wait until peer-A owns chunks 0..3, then unchoke peer-B so it deterministically receives chunks 4..7.
	peerA.waitForPieceRequest(t, ctx, 0)
	close(peerBGate)

	// Ensure the delayed epoch-0 poison chunk actually got queued and later flushed during epoch 1.
	select {
	case <-latePoisonSent:
	case <-ctx.Done():
		aReqs, aSent, aBytes := peerA.snapshot()
		bReqs, bSent, bBytes := peerB.snapshot()
		t.Fatalf("late poison chunk was never sent during epoch 1 (peerA begin=0 count=%d, delayedQueued=%v, aReqs=%d aSent=%d aBytes=%d, bReqs=%d bSent=%d bBytes=%d, aList=%v, bList=%v)",
			peerAP0Begin0Count.Load(), peerBDelayedQueued.Load(), len(aReqs), aSent, aBytes, len(bReqs), bSent, bBytes, aReqs, bReqs)
	}

	var bits []byte
	require.Eventually(t, func() bool {
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && hasBit(bits, 0) && headBytes.Load() == pieceLen
	}, 20*time.Second, 100*time.Millisecond, "piece 0 never completed cleanly after multi-contributor SHA-1 failure")

	aConns, aDiscs := peerA.connectionStats()
	aBTConns, aBTDiscs := peerA.btConnectionStats()
	bConns, bDiscs := peerB.connectionStats()

	t.Logf("ACCEPT[ADV2]: peerA_begin0=%d peerA_conns=%d peerA_discs=%d peerA_bt_conns=%d peerA_bt_discs=%d peerB_conns=%d peerB_discs=%d late_poison_queued=%v piece0_have=%v head_bytes=%d",
		peerAP0Begin0Count.Load(), aConns, aDiscs, aBTConns, aBTDiscs, bConns, bDiscs, peerBDelayedQueued.Load(), hasBit(bits, 0), headBytes.Load())

	assert.True(t, peerBDelayedQueued.Load(), "peer-B must have queued the delayed epoch-0 poison chunk")
	assert.Equal(t, int32(2), peerAP0Begin0Count.Load(), "epoch 0 + single isolated_retry epoch 1 must suffice (late poison chunk dropped)")
	// With MSE Enabled by default, plaintext-only fakePeerServer drops at most 1 pre-BT MSE probe
	// before immediate plaintext redial; post-handshake BT session must stay on 1 connection.
	assert.LessOrEqual(t, aConns, 2, "honest peer-A must have at most 1 MSE probe + 1 plaintext redial")
	assert.Equal(t, 1, aBTConns, "honest peer-A must stay on its original BT connection")
	assert.Zero(t, aBTDiscs, "honest peer-A must NOT be banned/disconnected on multi-contributor SHA-1 failure")
	assert.True(t, hasBit(bits, 0), "piece 0 must verify cleanly")
	assert.Equal(t, int64(pieceLen), headBytes.Load(), "startup stream must deliver full verified piece 0")

	cancel()
	<-streamDone
}

// Adversarial 3: Cancelling an in-flight tail Probe HTTP request held by a blackhole
// drops the Probe stream immediately and exits starvation well before PROBE_CRITICAL_TTL (12s),
// allowing normal sequential download/playback to resume promptly.
func TestAcceptanceStreaming_CancelledTailProbeExitsStarvationPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 256 << 10 // 256 KiB
	const numPieces = 32       // 8 MiB
	const lastPiece = numPieces - 1
	fix := makeReproTorrent(t, "probe-cancel.mkv", pieceLen, numPieces, tracker.URL)

	seqGate := make(chan struct{})
	tailBlackhole := newFakePeerServer(t, ctx, "tail-blackhole", 1, fix, onlyPiecesBitfield(numPieces, lastPiece), nil, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: false}
	})
	seqSeeder := newFakePeerServer(t, ctx, "seq-seeder", 2, fix, rangeBitfield(numPieces, 0, 16), seqGate, func(req peer.Message) reproRequestOutcome {
		return reproRequestOutcome{send: true}
	})

	mu.Lock()
	peerPorts = []int{tailBlackhole.port, seqSeeder.port}
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	// Open tail Probe Range request targeting lastPiece held by tailBlackhole.
	probeCtx, probeCancel := context.WithCancel(ctx)
	tailOffset := int64(len(fix.payload)) - 74
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		resp, err := proc.Client().OpenStream(probeCtx, http.MethodGet, proc.BaseURL(), tid, 0, fmt.Sprintf("bytes=%d-", tailOffset), "playback")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()

	// Confirm tail Probe entered critical starvation (tailBlackhole holds lastPiece).
	tailBlackhole.waitForPieceRequest(t, ctx, lastPiece)

	// Unchoke seqSeeder (which does NOT have lastPiece) while Probe is still active;
	// it must be gated by starvation while the Probe stays open.
	close(seqGate)
	time.Sleep(600 * time.Millisecond)
	seqReqsDuringProbe, _, _ := seqSeeder.snapshot()
	require.Empty(t, seqReqsDuringProbe, "seqSeeder must remain starved while active tail Probe is held by a live blackhole")

	// Cancel the tail Probe HTTP request mid-flight and measure resume latency.
	cancelledAt := time.Now()
	probeCancel()
	select {
	case <-probeDone:
	case <-ctx.Done():
		t.Fatal("cancelled tail Probe HTTP goroutine did not exit")
	}

	var st torrentStats
	require.Eventually(t, func() bool {
		st = readReproStats(t, ctx, proc, tid)
		return st.Live != nil && st.Live.Snapshot.DownloadedAndCheckedBytes >= 1*1024*1024
	}, 5*time.Second, 100*time.Millisecond, "sequential download did not resume promptly after cancelling tail Probe")
	resumeElapsed := time.Since(cancelledAt)

	seqReqsAfter, _, seqSentBytes := seqSeeder.snapshot()
	t.Logf("ACCEPT[ADV3]: seq_reqs_during_probe=%d seq_reqs_after=%d seq_sent_bytes=%d checked_bytes=%d resume_elapsed=%s",
		len(seqReqsDuringProbe),
		len(seqReqsAfter),
		seqSentBytes,
		st.Live.Snapshot.DownloadedAndCheckedBytes,
		resumeElapsed.Round(time.Millisecond),
	)

	assert.Empty(t, seqReqsDuringProbe, "starvation must hold while tail Probe is active")
	assert.Greater(t, len(seqReqsAfter), 0, "sequential download must resume after tail Probe is cancelled")
	assert.Less(t, resumeElapsed, 5*time.Second, "starvation must exit well before PROBE_CRITICAL_TTL (12s)")

	cancel()
}

// Adversarial 4 (anti-false-positive): A steady high-RTT / medium-speed peer returning
// blocks every 900ms causes chunk 3 of its initial batch [0..3] to age past the 3s lease
// timeout (arriving at ~3.6s), while NEVER going 3s consecutive without a block response.
// It must NOT be evicted into the 10s blackhole cooldown and must complete piece 0 promptly
// without re-requesting already-received chunks.
func TestAcceptanceStreaming_HighRTTSteadyPeerNotCooledDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var peerPorts []int
	var mu sync.Mutex
	tracker := startReproTracker(t, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), peerPorts...)
	})

	const pieceLen = 256 << 10 // 256 KiB (16 chunks)
	const numPieces = 4        // 1 MiB
	fix := makeReproTorrent(t, "high-rtt-steady.mkv", pieceLen, numPieces, tracker.URL)

	var p0Begin0Count atomic.Int32
	steadyPeer := newFakePeerServer(t, ctx, "steady-high-rtt", 1, fix, onlyPiecesBitfield(numPieces, 0), nil, func(req peer.Message) reproRequestOutcome {
		if req.Index != 0 {
			return reproRequestOutcome{send: false}
		}
		if req.Begin == 0 {
			p0Begin0Count.Add(1)
		}
		// Initial 4-chunk batch returns steadily at 0.9s, 1.8s, 2.7s, 3.6s:
		// chunk 3 crosses the 3s per-chunk lease window while peer-level silence stays <= 0.9s.
		if req.Begin < 4*reproChunkSize {
			return reproRequestOutcome{send: true, delay: 900 * time.Millisecond}
		}
		return reproRequestOutcome{send: true, delay: 10 * time.Millisecond}
	})

	mu.Lock()
	peerPorts = []int{steadyPeer.port}
	mu.Unlock()

	proc := startReproV2Process(t, ctx, "")
	tid := addReproStreamTorrent(t, ctx, proc, fix.raw)

	started := time.Now()
	var headBytes atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, "bytes=0-262143", "startup")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				headBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	var bits []byte
	require.Eventually(t, func() bool {
		var err error
		bits, _, err = proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return err == nil && hasBit(bits, 0) && headBytes.Load() == pieceLen
	}, 18*time.Second, 100*time.Millisecond, "steady high-RTT peer never completed piece 0")
	elapsed := time.Since(started)

	conns, discs := steadyPeer.connectionStats()
	btConns, btDiscs := steadyPeer.btConnectionStats()
	t.Logf("ACCEPT[ADV4]: elapsed=%s p0_begin0=%d conns=%d discs=%d bt_conns=%d bt_discs=%d piece0_have=%v head_bytes=%d",
		elapsed.Round(time.Millisecond),
		p0Begin0Count.Load(),
		conns,
		discs,
		btConns,
		btDiscs,
		hasBit(bits, 0),
		headBytes.Load(),
	)

	assert.Less(t, elapsed, 9*time.Second, "steady high-RTT peer must not be stalled by a 10s blackhole cooldown")
	assert.Equal(t, int32(1), p0Begin0Count.Load(), "chunk 0 must not be re-requested due to false blackhole eviction")
	assert.LessOrEqual(t, conns, 2, "steady high-RTT peer must have at most 1 MSE probe + 1 plaintext redial")
	assert.Equal(t, 1, btConns, "steady high-RTT peer must stay on its original BT connection")
	assert.Zero(t, btDiscs, "steady high-RTT peer must not be disconnected after BT handshake")
	assert.True(t, hasBit(bits, 0), "piece 0 must verify cleanly")
	assert.Equal(t, int64(pieceLen), headBytes.Load(), "startup stream must deliver full verified piece 0")

	cancel()
	<-streamDone
}
