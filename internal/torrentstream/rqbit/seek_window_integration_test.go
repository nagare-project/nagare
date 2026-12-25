//go:build rqbitsmoke && !android && !ios

package rqbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	peer "github.com/anacrolix/torrent/peer_protocol"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

// Inspect the first request made by the real scheduler. The only peer connects
// after both readers are waiting and the old reader has disconnected, so there
// are no pre-existing piece reservations. The new reader's first piece is
// deliberately unavailable. Piece 0 is available as ordinary download fallback.
func TestSmokeRealRqbitSeekWindow(t *testing.T) {
	testRqbitSeekWindow(t, false)
}

// The patched sidecar must cap a bounded probe and prefer the new playback
// location while another playback stream is still waiting for data.
func TestSmokeRealRqbitPlaybackPriority(t *testing.T) {
	if os.Getenv("NAGARE_RQBIT_PLAYBACK_TEST") != "1" {
		t.Skip("set NAGARE_RQBIT_PLAYBACK_TEST=1 with the patched sidecar")
	}
	testRqbitSeekWindow(t, true)
}

func testRqbitSeekWindow(t *testing.T, playback bool) {
	t.Helper()
	const pieceBytes = 1 << 20
	const pieceCount = 80
	const oldPiece = 12
	const seekPiece = 40
	const probePiece = pieceCount - 1
	const seekOffset = seekPiece * pieceBytes
	bin := resolveSmokeRqbitBinary(t)
	type seekCase struct {
		name          string
		mode          string
		rangeEnd      string
		available     []int
		wantRequested int
		keepOld       bool
	}
	tests := []seekCase{
		{name: "open range inside window", available: []int{0, seekPiece + 31}, wantRequested: seekPiece + 31},
		{name: "one-byte range inside window", rangeEnd: strconv.Itoa(seekOffset), available: []int{0, seekPiece + 31}, wantRequested: seekPiece + 31},
		{name: "one-byte range at window boundary", rangeEnd: strconv.Itoa(seekOffset), available: []int{0, seekPiece + 32}, wantRequested: 0},
	}
	if playback {
		tests = []seekCase{
			{name: "bounded probe does not prefetch beyond its range", rangeEnd: strconv.Itoa(seekOffset), available: []int{0, seekPiece + 31}, wantRequested: 0},
			{name: "playback does not prefetch past eight MiB", available: []int{0, seekPiece + 8}, wantRequested: 0},
			{name: "new playback jumps ahead of an active old reader", available: []int{0, oldPiece, seekPiece}, wantRequested: seekPiece, keepOld: true},
			{name: "old reader remains eligible when target is unavailable", available: []int{0, oldPiece, seekPiece + 8}, wantRequested: oldPiece, keepOld: true},
			{name: "demoted old playback yields to playback critical prefix", available: []int{0, oldPiece, seekPiece + 1}, wantRequested: seekPiece + 1, keepOld: true},
			{name: "bounded probe runs before playback critical prefix", mode: "bounded_probe", available: []int{0, probePiece, seekPiece + 1}, wantRequested: probePiece, keepOld: true},
			{name: "startup stream gets >2 MiB lookahead", mode: "startup_lookahead", available: []int{3, probePiece}, wantRequested: 3},
			{name: "startup stream yields to new playback stream", mode: "startup_yields", available: []int{0, 3, seekPiece}, wantRequested: seekPiece},
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			root := t.TempDir()
			logPath := filepath.Join(root, "sidecar.jsonl")
			pm := newProcessManager(bin, filepath.Join(root, "cache"), root, []string{
				"--disable-dht", "--disable-lsd", "--ipv4-only", "--listen-ip", "127.0.0.1",
				"--log-file", logPath, "--log-file-rust-log", "librqbit=debug", "--log-file-json",
			}, defaultStartupTimeout, defaultProbeReady)
			t.Cleanup(func() { require.NoError(t, pm.close()) })
			port, err := allocateLoopbackPort()
			require.NoError(t, err)
			base, err := pm.ensureRunning(ctx, torrentstream.Config{ListenPort: port})
			require.NoError(t, err)

			pieceHash := metainfo.HashBytes(make([]byte, pieceBytes))
			infoBytes, err := bencode.Marshal(metainfo.Info{
				Name: "window.mkv", PieceLength: pieceBytes, Length: pieceBytes * pieceCount,
				Pieces: bytes.Repeat(pieceHash[:], pieceCount),
			})
			require.NoError(t, err)
			meta := &metainfo.MetaInfo{InfoBytes: infoBytes}
			var raw bytes.Buffer
			require.NoError(t, meta.Write(&raw))
			api := newAPIClient()
			t.Cleanup(api.closeIdle)
			added, err := api.AddTorrent(ctx, base, raw.Bytes(), addTorrentOpts{})
			require.NoError(t, err)
			require.NotNil(t, added.ID)
			infohash := meta.HashInfoBytes()
			proxy := httptest.NewServer(seekTestHandler(t, base, *added.ID, infohash.HexString()))
			t.Cleanup(proxy.Close)
			streamURL := fmt.Sprintf("%s/torrents/%d/stream/0", base, *added.ID)
			if playback {
				streamURL = proxy.URL + "/t/" + infohash.HexString() + "/0"
			}
			open := func(method, rangeValue string) *http.Response {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, method, streamURL, nil)
				require.NoError(t, err)
				req.Header.Set("Range", rangeValue)
				resp, err := proxy.Client().Do(req)
				require.NoError(t, err)
				t.Cleanup(func() { _ = resp.Body.Close() })
				require.Equal(t, http.StatusPartialContent, resp.StatusCode)
				return resp
			}
			openStartup := func() {
				t.Helper()
				resp, err := api.OpenStartupStream(ctx, base, *added.ID, 0, fmt.Sprintf("bytes=0-%d", (16<<20)-1))
				require.NoError(t, err)
				t.Cleanup(func() { _ = resp.Body.Close() })
				require.Equal(t, http.StatusPartialContent, resp.StatusCode)
			}

			newRange := fmt.Sprintf("bytes=%d-%s", seekOffset, tc.rangeEnd)
			nextStreamID := 0
			switch tc.mode {
			case "startup_lookahead":
				newRange = fmt.Sprintf("bytes=0-%d", (16<<20)-1)
				openStartup()
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
			case "startup_yields":
				openStartup()
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
				open(http.MethodGet, newRange)
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
			case "bounded_probe":
				open(http.MethodGet, fmt.Sprintf("bytes=%d-", oldPiece*pieceBytes))
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
				open(http.MethodGet, newRange)
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
				probeOffset := probePiece * pieceBytes
				probeRange := fmt.Sprintf("bytes=%d-%d", probeOffset, probeOffset)
				open(http.MethodGet, probeRange)
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
			default:
				old := open(http.MethodGet, fmt.Sprintf("bytes=%d-", oldPiece*pieceBytes))
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
				open(http.MethodGet, newRange)
				waitForRqbitStreamEvent(t, logPath, nextStreamID, "poll pending, not have")
				nextStreamID++
				if !tc.keepOld {
					require.NoError(t, old.Body.Close())
					waitForRqbitStreamEvent(t, logPath, 0, "dropping stream")
				}
			}
			head := open(http.MethodHead, "bytes=0-0")
			require.Equal(t, int64(1), head.ContentLength)
			waitForRqbitStreamEvent(t, logPath, nextStreamID, "dropping stream")

			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			require.NoError(t, err)
			defer conn.Close()
			deadline, _ := ctx.Deadline()
			require.NoError(t, conn.SetDeadline(deadline))
			_, err = peer.Handshake(ctx, conn, &infohash, [20]byte{'n', 'a', 'g', 'a', 'r', 'e'}, peer.PeerExtensionBits{})
			require.NoError(t, err)
			bitfield := make([]bool, pieceCount)
			for _, available := range tc.available {
				bitfield[available] = true
			}
			for _, message := range []peer.Message{{Type: peer.Bitfield, Bitfield: bitfield}, {Type: peer.Unchoke}} {
				_, err := conn.Write(message.MustMarshalBinary())
				require.NoError(t, err)
			}
			decoder := peer.Decoder{R: bufio.NewReader(conn), MaxLength: 64 * 1024}
			for {
				var message peer.Message
				require.NoError(t, decoder.Decode(&message))
				if !message.Keepalive && message.Type == peer.Request {
					t.Logf("Range %s, peer has pieces %v, first requested piece %d", newRange, tc.available, message.Index)
					require.EqualValues(t, tc.wantRequested, message.Index)
					break
				}
			}
		})
	}
}

func waitForRqbitStreamEvent(t *testing.T, path string, streamID int, message string) {
	t.Helper()
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			var event struct {
				Fields struct {
					Message  string `json:"message"`
					StreamID *int   `json:"stream_id"`
				} `json:"fields"`
			}
			if json.Unmarshal(line, &event) == nil && event.Fields.StreamID != nil &&
				*event.Fields.StreamID == streamID && event.Fields.Message == message {
				return true
			}
		}
		return false
	}, 3*time.Second, 20*time.Millisecond, "stream %d never logged %q", streamID, message)
}
