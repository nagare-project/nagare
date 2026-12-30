//go:build rqbitv2smoke && !android && !ios

package rqbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	peer "github.com/anacrolix/torrent/peer_protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const empiricalChunkSize = 16 * 1024

var (
	btProtocolPrefix = []byte("\x13BitTorrent protocol")
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	nofileLogRe      = regexp.MustCompile(`nofile_soft=(?:Some\()?(\d+)\)?`)
)

func resolveEmpiricalV2Binary(t *testing.T) string {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv(envV2BinaryPath)); env != "" {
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

func makeEmpiricalPayload(size int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	buf := make([]byte, size)
	var word [8]byte
	for i := 0; i < len(buf); i += len(word) {
		binary.LittleEndian.PutUint64(word[:], rng.Uint64())
		copy(buf[i:], word[:])
	}
	return buf
}

func makeEmpiricalTorrent(t *testing.T, fileName string, pieceLen int64, numPieces int, trackerURL string) (payload, raw []byte, infohash metainfo.Hash) {
	t.Helper()
	totalSize := int(pieceLen) * numPieces
	payload = makeEmpiricalPayload(totalSize, 0x4d53455f54455354)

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
	return payload, buf.Bytes(), mi.HashInfoBytes()
}

func startEmpiricalTracker(t *testing.T, port int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/announce" {
			http.NotFound(w, r)
			return
		}
		var entry [6]byte
		copy(entry[:4], net.IPv4(127, 0, 0, 1).To4())
		binary.BigEndian.PutUint16(entry[4:6], uint16(port))
		encoded, err := bencode.Marshal(map[string]any{
			"interval":   10,
			"complete":   1,
			"incomplete": 0,
			"peers":      entry[:],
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

type mseWireCapture struct {
	mu               sync.Mutex
	attempts         int
	attempt1Bytes    []byte
	attempt1ClosedAt time.Time
	attempt2At       time.Time
	attempt2Prefix   []byte
	attempt2Done     chan struct{}
	servedChunks     int
	servedBytes      int64
}

func (c *mseWireCapture) servePlaintextOnlyPeer(ctx context.Context, ln net.Listener, infohash metainfo.Hash, payload []byte, pieceLen int64, numPieces int) {
	var pid [20]byte
	copy(pid[:], "-NGEMP1-000000000001")
	bitfield := make([]bool, numPieces)
	for i := range bitfield {
		bitfield[i] = true
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		c.mu.Lock()
		c.attempts++
		attempt := c.attempts
		c.mu.Unlock()

		if attempt == 1 {
			go func(conn net.Conn) {
				defer func() {
					_ = conn.Close()
					c.mu.Lock()
					if c.attempt1ClosedAt.IsZero() {
						c.attempt1ClosedAt = time.Now()
					}
					c.mu.Unlock()
				}()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 68)
				n, _ := io.ReadAtLeast(conn, buf, len(btProtocolPrefix))
				if n > 0 {
					c.mu.Lock()
					c.attempt1Bytes = append([]byte(nil), buf[:n]...)
					c.mu.Unlock()
				}
			}(conn)
			continue
		}

		go func(conn net.Conn, attempt int) {
			defer conn.Close()
			stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stopClose()

			if attempt == 2 {
				c.mu.Lock()
				c.attempt2At = time.Now()
				c.mu.Unlock()
			}

			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var prefix [20]byte
			if _, err := io.ReadFull(conn, prefix[:]); err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Time{})

			if attempt == 2 {
				c.mu.Lock()
				c.attempt2Prefix = append([]byte(nil), prefix[:]...)
				c.mu.Unlock()
				select {
				case <-c.attempt2Done:
				default:
					close(c.attempt2Done)
				}
			}

			if !bytes.Equal(prefix[:], btProtocolPrefix) {
				return
			}

			// Replay the 20-byte BT protocol prefix so peer.Handshake parses the full 68-byte handshake.
			reader := io.MultiReader(bytes.NewReader(prefix[:]), conn)
			rw := struct {
				io.Reader
				io.Writer
			}{Reader: reader, Writer: conn}
			if _, err := peer.Handshake(ctx, rw, &infohash, pid, peer.PeerExtensionBits{}); err != nil {
				return
			}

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
			if err := writeMsg(peer.Message{Type: peer.Bitfield, Bitfield: bitfield}); err != nil {
				return
			}
			if err := writeMsg(peer.Message{Type: peer.Unchoke}); err != nil {
				return
			}

			dec := peer.Decoder{R: bufio.NewReaderSize(conn, 64*1024), MaxLength: 1 << 20}
			for {
				var msg peer.Message
				if err := dec.Decode(&msg); err != nil {
					return
				}
				if msg.Keepalive || msg.Type != peer.Request {
					continue
				}
				start := int64(msg.Index)*pieceLen + int64(msg.Begin)
				end := start + int64(msg.Length)
				if start < 0 || end > int64(len(payload)) {
					continue
				}
				if err := writeMsg(peer.Message{
					Type:  peer.Piece,
					Index: msg.Index,
					Begin: msg.Begin,
					Piece: payload[start:end],
				}); err != nil {
					return
				}
				c.mu.Lock()
				c.servedChunks++
				c.servedBytes += int64(msg.Length)
				c.mu.Unlock()
			}
		}(conn, attempt)
	}
}

func empiricalHasBit(bits []byte, index int) bool {
	if index < 0 || index/8 >= len(bits) {
		return false
	}
	return bits[index/8]&(0x80>>(index%8)) != 0
}

// TestEmpiricalMSEWireProbeAndPlaintextFallback proves nagare-rqbit sends a real
// MSE DH768 probe (not "\x13BitTorrent protocol") on attempt #1 under default
// MseMode::Enabled, falls back cleanly to plaintext on attempt #2 after attempt #1
// is closed, and completes a real verified piece download over the fallback connection.
func TestEmpiricalMSEWireProbeAndPlaintextFallback(t *testing.T) {
	bin := resolveEmpiricalV2Binary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	peerPort := ln.Addr().(*net.TCPAddr).Port

	tracker := startEmpiricalTracker(t, peerPort)
	const pieceLen = 64 * 1024
	const numPieces = 2
	payload, rawTorrent, infohash := makeEmpiricalTorrent(t, "mse-probe.bin", pieceLen, numPieces, tracker.URL)

	capture := &mseWireCapture{attempt2Done: make(chan struct{})}
	go capture.servePlaintextOnlyPeer(ctx, ln, infohash, payload, pieceLen, numPieces)

	tmp := t.TempDir()
	proc, err := StartV2Process(ctx, V2ProcessOptions{
		BinaryPath:       bin,
		StreamDir:        filepath.Join(tmp, "cache", "rqbit-v2", "stream", "boot-mse"),
		DownloadDir:      filepath.Join(tmp, "data", "rqbit-v2", "jobs"),
		DownloadStateDir: filepath.Join(tmp, "data", "rqbit-v2", "state"),
		DownloadDHTDir:   filepath.Join(tmp, "data", "rqbit-v2", "dht"),
		ExpectedBuild:    "nagare-rqbit-v1",
		StartupTimeout:   10 * time.Second,
		StopTimeout:      5 * time.Second,
	})
	require.NoError(t, err)
	defer func() { _ = proc.Close() }()

	rawAdd, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeStream, rawTorrent, false, false, []int{0})
	require.NoError(t, err)
	var addResp struct {
		ID *int `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rawAdd, &addResp))
	require.NotNil(t, addResp.ID)
	tid := *addResp.ID

	select {
	case <-capture.attempt2Done:
	case <-ctx.Done():
		capture.mu.Lock()
		attempts := capture.attempts
		a1 := append([]byte(nil), capture.attempt1Bytes...)
		capture.mu.Unlock()
		t.Fatalf("timed out waiting for attempt #2 plaintext fallback (attempts=%d attempt1_len=%d attempt1_hex=%s)",
			attempts, len(a1), hex.EncodeToString(a1))
	}

	// Verify both pieces complete and stream exact payload bytes from the plaintext fallback peer.
	require.Eventually(t, func() bool {
		bits, _, hErr := proc.Client().Haves(ctx, proc.BaseURL(), V2ScopeStream, tid)
		return hErr == nil && empiricalHasBit(bits, 0) && empiricalHasBit(bits, 1)
	}, 15*time.Second, 100*time.Millisecond, "expected nagare-rqbit to download and verify all pieces after MSE fallback")

	resp, err := proc.Client().OpenStream(ctx, http.MethodGet, proc.BaseURL(), tid, 0, fmt.Sprintf("bytes=0-%d", len(payload)-1), "startup")
	require.NoError(t, err)
	got, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	assert.True(t, bytes.Equal(payload, got), "downloaded stream payload must match source bytes exactly")

	capture.mu.Lock()
	attempts := capture.attempts
	a1 := append([]byte(nil), capture.attempt1Bytes...)
	a1Closed := capture.attempt1ClosedAt
	a2At := capture.attempt2At
	a2Prefix := append([]byte(nil), capture.attempt2Prefix...)
	servedChunks := capture.servedChunks
	servedBytes := capture.servedBytes
	capture.mu.Unlock()

	require.GreaterOrEqual(t, len(a1), len(btProtocolPrefix), "attempt #1 must send at least 20 bytes on wire")
	assert.False(t, bytes.HasPrefix(a1, btProtocolPrefix),
		"attempt #1 must be MSE DH768 probe, NOT plaintext BitTorrent handshake; got hex=%s", hex.EncodeToString(a1))
	assert.Equal(t, btProtocolPrefix, a2Prefix, "attempt #2 must fall back to plaintext BitTorrent handshake")

	fallbackLatency := a2At.Sub(a1Closed)
	previewLen := min(len(a1), 32)
	t.Logf("EMPIRICAL[MSE]: attempts=%d attempt1_bytes=%d attempt1_prefix32_hex=%s attempt2_is_bt_plaintext=%v fallback_latency_ms=%.2f served_chunks=%d served_bytes=%d verified_bytes=%d",
		attempts,
		len(a1),
		hex.EncodeToString(a1[:previewLen]),
		bytes.Equal(btProtocolPrefix, a2Prefix),
		float64(fallbackLatency.Microseconds())/1000.0,
		servedChunks,
		servedBytes,
		len(got),
	)
	assert.Greater(t, servedChunks, 0)
	assert.GreaterOrEqual(t, servedBytes, int64(len(payload)))
	assert.Less(t, fallbackLatency, 10*time.Second, "fallback latency should be well under the 150s read/write timeout")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestEmpiricalNofileSoftLimitStartupLog captures real nagare-rqbit stderr output
// (with default tracing INFO level and download session initialization) and verifies
// the reported RLIMIT_NOFILE soft limit log (T2.4 empirical check).
func TestEmpiricalNofileSoftLimitStartupLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("RLIMIT_NOFILE adjustment is Unix-only")
	}
	bin := resolveEmpiricalV2Binary(t)
	tmp := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	instance, token, err := NewV2Credentials()
	require.NoError(t, err)

	cfgLine, err := json.Marshal(V2StartupConfig{
		Protocol:         V2ProtocolVersion,
		Instance:         instance,
		Token:            token,
		StreamDir:        filepath.Join(tmp, "cache", "rqbit-v2", "stream", "boot-nofile"),
		DownloadDir:      filepath.Join(tmp, "data", "rqbit-v2", "jobs"),
		DownloadStateDir: filepath.Join(tmp, "data", "rqbit-v2", "state"),
		DownloadDHTDir:   filepath.Join(tmp, "data", "rqbit-v2", "dht"),
		Build:            "nagare-rqbit-v1",
	})
	require.NoError(t, err)
	cfgLine = append(cfgLine, '\n')

	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(), "RUST_LOG=info", "NO_COLOR=1")

	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	var stderrBuf syncBuffer
	cmd.Stderr = &stderrBuf

	require.NoError(t, cmd.Start())
	_, err = stdin.Write(cfgLine)
	require.NoError(t, err)

	br := bufio.NewReaderSize(io.LimitReader(stdout, maxV2HandshakeBytes+1), 4096)
	hsLine, err := br.ReadBytes('\n')
	require.NoError(t, err)
	var hs V2Handshake
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(hsLine), &hs))
	require.Equal(t, V2ProtocolVersion, hs.Protocol)
	require.Equal(t, instance, hs.Instance)

	client := NewV2Client(instance, token)
	require.NoError(t, client.BindPort(hs.Port))
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", hs.Port)

	_, err = client.Health(ctx, baseURL)
	require.NoError(t, err)
	_, err = client.Reconcile(ctx, baseURL, V2ReconcileRequest{Instance: instance, Permits: []V2ReconcilePermit{}})
	require.NoError(t, err)
	// Trigger lazy download session initialization so download peer-limit log also emits.
	_, err = client.ListTorrents(ctx, baseURL, V2ScopeDownload)
	require.NoError(t, err)

	client.CloseIdle()
	require.NoError(t, stdin.Close())
	require.NoError(t, cmd.Wait())

	stderrText := stderrBuf.String()
	assert.NotContains(t, stderrText, token, "stderr must never leak management token")

	var nofileLines []string
	var reportedNofile uint64
	foundNofile := false
	for _, line := range strings.Split(stderrText, "\n") {
		trimmed := strings.TrimSpace(ansiEscapeRe.ReplaceAllString(line, ""))
		if strings.Contains(trimmed, "RLIMIT_NOFILE") || strings.Contains(trimmed, "nofile_soft") {
			nofileLines = append(nofileLines, trimmed)
			if m := nofileLogRe.FindStringSubmatch(trimmed); len(m) == 2 {
				if v, pErr := strconv.ParseUint(m[1], 10, 64); pErr == nil && v > 0 {
					reportedNofile = v
					foundNofile = true
				}
			}
		}
	}

	t.Logf("EMPIRICAL[NOFILE]: reported_nofile_soft=%d lines=%q", reportedNofile, nofileLines)

	require.True(t, foundNofile, "expected nagare-rqbit stderr to report numeric nofile_soft; stderr=%s", stderrText)
	assert.GreaterOrEqual(t, reportedNofile, uint64(256),
		"nagare-rqbit should report a valid RLIMIT_NOFILE soft limit")
}
