//go:build rqbitv2smoke && !android && !ios

package transfer

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	peer "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
)

const (
	seedingSmokeChunkSize = 16 * 1024
	seedingSmokePieceLen  = 256 * 1024
	seedingSmokeNumPieces = 4 // 1 MiB (> 512 KiB uploadedPersistMinDeltaB for immediate SQLite flush)
)

func resolveSeedingSmokeBinary(t *testing.T) string {
	t.Helper()
	binName := "nagare-rqbit"
	if runtime.GOOS == "windows" {
		binName = "nagare-rqbit.exe"
	}
	if env := strings.TrimSpace(os.Getenv("NAGARE_RQBIT_V2_BIN")); env != "" {
		info, err := os.Stat(env)
		require.NoError(t, err, "NAGARE_RQBIT_V2_BIN=%q missing", env)
		require.True(t, info.Mode().IsRegular(), "NAGARE_RQBIT_V2_BIN=%q must be a regular file", env)
		abs, err := filepath.Abs(env)
		require.NoError(t, err)
		return abs
	}
	candidate := filepath.Join("..", "..", "..", "rust", "nagare-rqbit", "target", "release", binName)
	info, err := os.Stat(candidate)
	require.NoError(t, err, "set NAGARE_RQBIT_V2_BIN or build nagare-rqbit release binary")
	require.True(t, info.Mode().IsRegular())
	abs, err := filepath.Abs(candidate)
	require.NoError(t, err)
	return abs
}

func allocFreeDualStackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func makeSeedingSmokePayload(size int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	buf := make([]byte, size)
	var word [8]byte
	for i := 0; i < len(buf); i += len(word) {
		binary.LittleEndian.PutUint64(word[:], rng.Uint64())
		copy(buf[i:], word[:])
	}
	return buf
}

type seedingSmokeFixture struct {
	fileName string
	payload  []byte
	raw      []byte
	infohash metainfo.Hash
	hashHex  string
}

func makeSingleFileTorrentFixture(t *testing.T, fileName string, seed uint64, trackerURL string) seedingSmokeFixture {
	t.Helper()
	totalSize := seedingSmokePieceLen * seedingSmokeNumPieces
	payload := makeSeedingSmokePayload(totalSize, seed)

	pieces := make([]byte, 0, seedingSmokeNumPieces*metainfo.HashSize)
	for i := 0; i < seedingSmokeNumPieces; i++ {
		start := i * seedingSmokePieceLen
		end := start + seedingSmokePieceLen
		h := metainfo.HashBytes(payload[start:end])
		pieces = append(pieces, h[:]...)
	}

	infoBytes, err := bencode.Marshal(metainfo.Info{
		Name:        fileName,
		PieceLength: seedingSmokePieceLen,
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
	ih := mi.HashInfoBytes()
	return seedingSmokeFixture{
		fileName: fileName,
		payload:  payload,
		raw:      buf.Bytes(),
		infohash: ih,
		hashHex:  strings.ToLower(ih.HexString()),
	}
}

func startLocalSeeder(t *testing.T, rootDir string, fix seedingSmokeFixture) (port int, closeFn func()) {
	t.Helper()
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, fix.fileName), fix.payload, 0o600))

	mi, err := metainfo.Load(bytes.NewReader(fix.raw))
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

	tor, err := client.AddTorrent(mi)
	require.NoError(t, err)
	<-tor.GotInfo()
	require.NoError(t, tor.VerifyData())
	require.Zero(t, tor.BytesMissing())

	closed := false
	closeFn = func() {
		if !closed {
			closed = true
			client.Close()
		}
	}
	t.Cleanup(closeFn)
	return client.LocalPort(), closeFn
}

func startLocalSeederTracker(t *testing.T, port *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/announce" {
			http.NotFound(w, r)
			return
		}
		p := int(port.Load())
		var peers []byte
		if p > 0 {
			var entry [6]byte
			copy(entry[:4], net.IPv4(127, 0, 0, 1).To4())
			binary.BigEndian.PutUint16(entry[4:6], uint16(p))
			peers = entry[:]
		}
		encoded, err := bencode.Marshal(map[string]any{
			"interval":   10,
			"complete":   1,
			"incomplete": 0,
			"peers":      peers,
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

func startTorrentHTTPServer(t *testing.T, raw []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// seedLegacyV2Database writes a real SQLite user_version=2 schema (without seeding
// and uploaded_bytes columns) so OpenStore exercises the live v2->v3 migration path.
func seedLegacyV2Database(t *testing.T, dataDir string) {
	t.Helper()
	v2Dir := filepath.Join(dataDir, "rqbit-v2")
	require.NoError(t, os.MkdirAll(v2Dir, 0o700))
	dbPath := filepath.Join(v2Dir, "tasks.sqlite")
	dsn, err := buildSQLiteDSN(dbPath, "_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)

	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	for _, stmt := range []string{
		`CREATE TABLE jobs (
			id TEXT PRIMARY KEY,
			infohash TEXT NOT NULL UNIQUE,
			generation INTEGER NOT NULL DEFAULT 1,
			wanted TEXT NOT NULL CHECK(wanted IN ('run','pause','remove')),
			phase TEXT NOT NULL CHECK(phase IN
				('metadata','queued','checking','downloading','paused','verified',
				 'committing','done','failed','removing')),
			source_kind TEXT NOT NULL,
			source_ref TEXT NOT NULL,
			title TEXT NOT NULL,
			root TEXT NOT NULL,
			staging TEXT NOT NULL UNIQUE,
			destination_kind TEXT NOT NULL CHECK(destination_kind IN ('local','saf')),
			selection_rev INTEGER NOT NULL DEFAULT 0,
			error_code TEXT,
			added_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			completed_ms INTEGER,
			scan_pending INTEGER NOT NULL DEFAULT 0,
			bytes_done INTEGER NOT NULL DEFAULT 0,
			total_bytes INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX jobs_queue ON jobs(wanted, phase, added_ms)`,
		`CREATE TABLE job_files (
			job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
			file_idx INTEGER NOT NULL,
			relative_path TEXT NOT NULL,
			byte_length INTEGER NOT NULL CHECK(byte_length >= 0),
			selected INTEGER NOT NULL CHECK(selected IN (0,1)),
			work_id TEXT,
			episode_key TEXT,
			sha256 TEXT,
			PRIMARY KEY(job_id, file_idx),
			UNIQUE(job_id, relative_path)
		)`,
		`CREATE TABLE deliveries (
			job_id TEXT NOT NULL,
			file_idx INTEGER NOT NULL,
			temp_ref TEXT,
			target_ref TEXT NOT NULL,
			published_ref TEXT,
			step TEXT NOT NULL CHECK(step IN ('planned','copying','checked','published')),
			PRIMARY KEY(job_id, file_idx),
			UNIQUE(target_ref),
			FOREIGN KEY(job_id, file_idx) REFERENCES job_files(job_id, file_idx) ON DELETE CASCADE
		)`,
		`PRAGMA user_version = 2`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
}

// pullAllPiecesViaTCP connects directly to nagare-rqbit's download listen port as a
// real BitTorrent TCP leecher, sends Interested, waits for Unchoke from the upload
// Choker, requests every 16 KiB block, and returns the assembled payload.
func pullAllPiecesViaTCP(t *testing.T, ctx context.Context, listenPort int, infohash metainfo.Hash, totalLen int, peerTag string) []byte {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", listenPort)
	var pid [20]byte
	copy(pid[:], fmt.Sprintf("-NGLCH-%-13s", peerTag))

	attemptPull := func() ([]byte, error) {
		pCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()

		var dialer net.Dialer
		conn, err := dialer.DialContext(pCtx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("dial %s: %w", addr, err)
		}
		defer func() { _ = conn.Close() }()
		stopClose := context.AfterFunc(pCtx, func() { _ = conn.Close() })
		defer stopClose()

		if _, err := peer.Handshake(pCtx, conn, &infohash, pid, peer.PeerExtensionBits{}); err != nil {
			return nil, fmt.Errorf("bt handshake: %w", err)
		}

		writeMsg := func(msg peer.Message) error {
			raw, err := msg.MarshalBinary()
			if err != nil {
				return err
			}
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_, err = conn.Write(raw)
			return err
		}
		if err := writeMsg(peer.Message{Type: peer.Interested}); err != nil {
			return nil, fmt.Errorf("send interested: %w", err)
		}

		type reqSpec struct {
			index  peer.Integer
			begin  peer.Integer
			length peer.Integer
		}
		pending := make([]reqSpec, 0, totalLen/seedingSmokeChunkSize+1)
		for idx := 0; idx < totalLen/seedingSmokePieceLen; idx++ {
			for off := 0; off < seedingSmokePieceLen; off += seedingSmokeChunkSize {
				n := seedingSmokeChunkSize
				if off+n > seedingSmokePieceLen {
					n = seedingSmokePieceLen - off
				}
				pending = append(pending, reqSpec{
					index:  peer.Integer(idx),
					begin:  peer.Integer(off),
					length: peer.Integer(n),
				})
			}
		}

		assembled := make([]byte, totalLen)
		received := make(map[reqSpec]bool, len(pending))
		inflight := 0
		nextIdx := 0
		unchoked := false

		pump := func() error {
			for unchoked && inflight < 8 && nextIdx < len(pending) {
				r := pending[nextIdx]
				nextIdx++
				if err := writeMsg(peer.Message{
					Type:   peer.Request,
					Index:  r.index,
					Begin:  r.begin,
					Length: r.length,
				}); err != nil {
					return err
				}
				inflight++
			}
			return nil
		}

		dec := peer.Decoder{R: bufio.NewReaderSize(conn, 64*1024), MaxLength: 1 << 20}
		for len(received) < len(pending) {
			var msg peer.Message
			if err := dec.Decode(&msg); err != nil {
				return nil, fmt.Errorf("decode (got %d/%d chunks, unchoked=%v): %w", len(received), len(pending), unchoked, err)
			}
			if msg.Keepalive {
				continue
			}
			switch msg.Type {
			case peer.Unchoke:
				unchoked = true
				if err := pump(); err != nil {
					return nil, err
				}
			case peer.Choke:
				unchoked = false
				// Reset unreceived requests after choke so a later unchoke re-requests them.
				nextIdx = 0
				inflight = 0
				var remaining []reqSpec
				for _, r := range pending {
					if !received[r] {
						remaining = append(remaining, r)
					}
				}
				pending = remaining
			case peer.Piece:
				spec := reqSpec{index: msg.Index, begin: msg.Begin, length: peer.Integer(len(msg.Piece))}
				start := int(msg.Index)*seedingSmokePieceLen + int(msg.Begin)
				end := start + len(msg.Piece)
				if start < 0 || end > totalLen {
					return nil, fmt.Errorf("piece out of bounds: start=%d end=%d total=%d", start, end, totalLen)
				}
				copy(assembled[start:end], msg.Piece)
				if !received[spec] {
					received[spec] = true
					if inflight > 0 {
						inflight--
					}
				}
				if err := pump(); err != nil {
					return nil, err
				}
			}
		}
		return assembled, nil
	}

	var lastErr error
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		got, err := attemptPull()
		if err == nil {
			return got
		}
		lastErr = err
		select {
		case <-ctx.Done():
			t.Fatalf("context done while pulling pieces from %s: lastErr=%v", addr, lastErr)
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatalf("real TCP leecher failed to pull all pieces from %s: %v", addr, lastErr)
	return nil
}

type realStack struct {
	host    *rqbit.V2RuntimeHost
	store   *Store
	adapter *V2DownloadAdapter
	mgr     *Manager
}

func startRealStack(
	t *testing.T,
	bin, cacheDir, dataDir, libraryRoot string,
	listenPort int,
	seedEnabled *atomic.Bool,
	dirtyBootDropSeeding bool,
	torrentFetch func(ctx context.Context, rawURL string) (string, []byte, string, error),
) *realStack {
	t.Helper()
	st, err := OpenStore(dataDir, false)
	require.NoError(t, err)

	host, err := rqbit.NewV2RuntimeHost(rqbit.V2RuntimeOptions{
		BinaryPath:         bin,
		CacheDir:           cacheDir,
		DataDir:            dataDir,
		DownloadListenPort: listenPort,
		ExpectedBuild:      "nagare-rqbit-v1",
		StartupTimeout:     10 * time.Second,
		StopTimeout:        5 * time.Second,
	})
	require.NoError(t, err)

	adapter := NewV2DownloadAdapter(func(ctx context.Context) (string, *rqbit.V2Client, error) {
		u, c, _, err := host.EnsureStarted(ctx)
		return u, c, err
	})

	mgr, err := NewManager(ManagerOptions{
		Store:                st,
		Engine:               adapter,
		Root:                 func() string { return libraryRoot },
		StagingBaseDir:       host.DownloadDir(),
		Exporter:             &LocalExporter{VolumeSpace: VolumeSpace},
		EnableNewV2Adds:      true,
		MaxActiveSeeding:     DefaultDesktopMaxActiveSeeding,
		PollInterval:         150 * time.Millisecond,
		SeedAfterDownload:    func() bool { return seedEnabled.Load() },
		DirtyBootDropSeeding: dirtyBootDropSeeding,
		FetchTorrent:         torrentFetch,
		OnClose: func() {
			host.SetOnStartReconcile(nil)
		},
	})
	require.NoError(t, err)

	host.SetOnStartReconcile(func(ctx context.Context, baseURL string, client *rqbit.V2Client, instance string) error {
		if mgr.IsClosed() {
			return ErrClosed
		}
		mgr.ResetEngineCache()
		jobs, lErr := st.ListJobs(ctx)
		if lErr != nil {
			return lErr
		}
		permits := BuildReconcilePermits(jobs, nil)
		_, rErr := client.Reconcile(ctx, baseURL, rqbit.V2ReconcileRequest{
			Instance: instance,
			Permits:  permits,
		})
		return rErr
	})

	return &realStack{host: host, store: st, adapter: adapter, mgr: mgr}
}

func (s *realStack) closeAll() {
	if s.mgr != nil {
		_ = s.mgr.Close()
	}
	if s.host != nil {
		_ = s.host.Close()
	}
	if s.store != nil {
		_ = s.store.Close()
	}
}

func readCleanMarker(t *testing.T, stateDir string) (raw string, version int, clean bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, "clean.marker"))
	require.NoError(t, err)
	var m struct {
		Version int  `json:"version"`
		Clean   bool `json:"clean"`
	}
	require.NoError(t, json.Unmarshal(b, &m))
	return strings.TrimSpace(string(b)), m.Version, m.Clean
}

func sessionJSONContainsHash(t *testing.T, stateDir, infohash string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, "session.json"))
	if os.IsNotExist(err) {
		return false
	}
	require.NoError(t, err)
	var sj struct {
		Torrents map[string]struct {
			InfoHash string `json:"info_hash"`
		} `json:"torrents"`
	}
	require.NoError(t, json.Unmarshal(b, &sj))
	for _, entry := range sj.Torrents {
		if strings.EqualFold(entry.InfoHash, infohash) {
			return true
		}
	}
	return false
}

func fetchTorrentViaHTTP(ctx context.Context, rawURL string) (string, []byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, "", fmt.Errorf("fetch torrent status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, "", err
	}
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return "", nil, "", err
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return "", nil, "", err
	}
	return strings.ToLower(mi.HashInfoBytes().HexString()), raw, info.Name, nil
}

func findPublishedLibraryFile(t *testing.T, libraryRoot, fileName string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(libraryRoot, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			if d.Name() == library.IncompleteDirName {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == fileName {
			found = p
			return io.EOF
		}
		return nil
	})
	if err != nil && err != io.EOF {
		require.NoError(t, err)
	}
	require.NotEmpty(t, found, "expected published library file %q under %s", fileName, libraryRoot)
	return found
}

// TestSeedingV2SmokeEndToEndLifecycle runs the complete real-sidecar download and
// seeding lifecycle with NO mock engine:
// 1. SQLite v2->v3 migration + real download -> LocalExporter commit -> TCP leecher pulls real pieces -> uploaded_bytes > 0 in live view & SQLite
// 2. Suspend/Resume + clean restart recovers seeding without redownload (original seeder closed) with monotonic uploaded_bytes
// 3. Dirty restart (clean.marker clean:false) with Android policy (DirtyBootDropSeeding:true) calls real ForgetPersisted, cleans session.json + staging, and graceful shutdown writes clean:true
// 4. StopSeedingJob and global switch off stop seeding, remove staging, and leave library files intact
func TestSeedingV2SmokeEndToEndLifecycle(t *testing.T) {
	bin := resolveSeedingSmokeBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "cache")
	dataDir := filepath.Join(tmp, "data")
	libraryRoot := filepath.Join(tmp, "library")
	require.NoError(t, os.MkdirAll(cacheDir, 0o700))
	require.NoError(t, os.MkdirAll(dataDir, 0o700))
	require.NoError(t, os.MkdirAll(libraryRoot, 0o700))
	stateDir := filepath.Join(dataDir, "rqbit-v2", "state")

	// Seed a real v2 SQLite DB so OpenStore executes the live v2->v3 migration.
	seedLegacyV2Database(t, dataDir)

	var seederPort atomic.Int32
	tracker := startLocalSeederTracker(t, &seederPort)
	fix := makeSingleFileTorrentFixture(t, "seed-proof.mkv", 0x5eed2026, tracker.URL)
	sPort, closeSeeder := startLocalSeeder(t, filepath.Join(tmp, "seeder1"), fix)
	seederPort.Store(int32(sPort))
	torrentSrv := startTorrentHTTPServer(t, fix.raw)

	var seedEnabled atomic.Bool
	seedEnabled.Store(true)

	// --- Scenario 1: real v2->v3 migration, download, commit, real TCP leecher upload ---
	listenPort1 := allocFreeDualStackPort(t)
	s1 := startRealStack(t, bin, cacheDir, dataDir, libraryRoot, listenPort1, &seedEnabled, false, fetchTorrentViaHTTP)
	t.Cleanup(s1.closeAll)

	// Verify real v2->v3 migration completed with backup.
	var schemaVer int
	require.NoError(t, s1.store.db.QueryRow("PRAGMA user_version").Scan(&schemaVer))
	assert.Equal(t, 3, schemaVer)
	assert.True(t, s1.store.hasSeedingCols)
	backups, err := filepath.Glob(filepath.Join(dataDir, "rqbit-v2", "tasks.sqlite.bak-v2-*"))
	require.NoError(t, err)
	require.NotEmpty(t, backups, "expected v2->v3 VACUUM INTO backup")

	s1.mgr.Resume()
	_, err = s1.mgr.Add(ctx, torrentstream.DownloadRequest{
		TorrentURL: torrentSrv.URL + "/seed-proof.torrent",
		Title:      "Seed Proof",
	})
	require.NoError(t, err)

	var job Job
	var lastErrCode, lastPhase string
	var lastSeeding bool
	var lastBytes, lastTotal int64
	okWait := assert.Eventually(t, func() bool {
		j, ok, gErr := s1.store.GetJobByInfoHash(ctx, fix.hashHex)
		if gErr == nil && ok {
			lastPhase = j.Phase
			lastError := j.ErrorCode
			lastErrCode = lastError
			lastSeeding = j.Seeding
			lastBytes = j.BytesDone
			lastTotal = j.TotalBytes
			if j.Phase == PhaseDone && j.Seeding {
				job = j
				return true
			}
		}
		return false
	}, 20*time.Second, 150*time.Millisecond)
	if !okWait {
		j, _, _ := s1.store.GetJobByInfoHash(ctx, fix.hashHex)
		delivs, _ := s1.store.ListDeliveries(ctx, j.ID)
		_, commitErr := s1.mgr.CommitJob(ctx, j.ID)
		t.Fatalf("download did not complete and enter seeding=true: phase=%q error_code=%q seeding=%v bytes=%d/%d delivs=%+v commitErr=%v live=%+v staging=%s",
			lastPhase, lastErrCode, lastSeeding, lastBytes, lastTotal, delivs, commitErr, s1.mgr.List(), j.Staging)
	}

	libFile := findPublishedLibraryFile(t, libraryRoot, fix.fileName)
	libBytes, err := os.ReadFile(libFile)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(fix.payload, libBytes), "committed library file must match source payload")

	stagingFile := filepath.Join(job.Staging, fix.fileName)
	stagingInfo, err := os.Stat(stagingFile)
	require.NoError(t, err, "staging file must remain present while seeding")
	libInfo, err := os.Stat(libFile)
	require.NoError(t, err)
	sameFile := os.SameFile(stagingInfo, libInfo)
	_, tempErr := os.Stat(filepath.Join(libraryRoot, library.IncompleteDirName, "v2-"+job.ID))
	assert.True(t, os.IsNotExist(tempErr), ".nagare-incomplete temp dir must be cleaned")

	// Pull real piece bytes directly from nagare-rqbit's download listen port.
	pulled1 := pullAllPiecesViaTCP(t, ctx, listenPort1, fix.infohash, len(fix.payload), "0000000000001")
	assert.True(t, bytes.Equal(fix.payload, pulled1), "leecher #1 must receive exact verified piece bytes")

	var uploaded1 int64
	require.Eventually(t, func() bool {
		j, ok, gErr := s1.store.GetJob(ctx, job.ID)
		if gErr != nil || !ok {
			return false
		}
		if j.UploadedBytes <= 0 {
			return false
		}
		for _, v := range s1.mgr.List() {
			if strings.EqualFold(v.ID, fix.hashHex) && v.UploadedBytes > 0 {
				uploaded1 = j.UploadedBytes
				return true
			}
		}
		return false
	}, 15*time.Second, 150*time.Millisecond, "expected uploaded_bytes > 0 in both live view and SQLite")

	t.Logf("EMPIRICAL[S1]: job=%s same_inode_hardlink=%v uploaded_bytes_sqlite=%d", job.ID, sameFile, uploaded1)

	// --- Scenario 2: Suspend/Resume & clean restart recover seeding without redownload ---
	s1.mgr.Suspend()
	afterSuspend, ok, err := s1.store.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.GreaterOrEqual(t, afterSuspend.UploadedBytes, uploaded1, "uploaded_bytes must stay monotonic across Suspend")
	uploadedAfterSuspend := afterSuspend.UploadedBytes

	s1.mgr.Resume()
	afterResume, ok, err := s1.store.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.GreaterOrEqual(t, afterResume.UploadedBytes, uploadedAfterSuspend, "uploaded_bytes must stay monotonic across Resume")

	// Close gracefully, confirm clean.marker == true, and stop the original seeder.
	s1.closeAll()
	cleanRaw1, cleanVer1, isClean1 := readCleanMarker(t, stateDir)
	assert.Equal(t, 1, cleanVer1)
	assert.True(t, isClean1, "expected clean:true after graceful shutdown, got %s", cleanRaw1)
	assert.True(t, sessionJSONContainsHash(t, stateDir, fix.hashHex), "session.json should persist seeding torrent")

	closeSeeder()
	seederPort.Store(0)

	listenPort2 := allocFreeDualStackPort(t)
	s2 := startRealStack(t, bin, cacheDir, dataDir, libraryRoot, listenPort2, &seedEnabled, false, fetchTorrentViaHTTP)
	t.Cleanup(s2.closeAll)

	baseURL2, client2, _, err := s2.host.EnsureStarted(ctx)
	require.NoError(t, err)
	health2, err := client2.Health(ctx, baseURL2)
	require.NoError(t, err)
	assert.False(t, health2.Recovery.DirtyBoot, "clean restart must report dirtyBoot=false")

	s2.mgr.Resume()
	require.Eventually(t, func() bool {
		j, ok, gErr := s2.store.GetJob(ctx, job.ID)
		return gErr == nil && ok && j.Phase == PhaseDone && j.Seeding && j.UploadedBytes >= uploadedAfterSuspend
	}, 10*time.Second, 150*time.Millisecond)

	// Pull real piece bytes again with the original seeder CLOSED (proves no redownload).
	pulled2 := pullAllPiecesViaTCP(t, ctx, listenPort2, fix.infohash, len(fix.payload), "0000000000002")
	assert.True(t, bytes.Equal(fix.payload, pulled2), "leecher #2 must pull exact bytes after clean restart without original seeder")

	var uploaded2 int64
	require.Eventually(t, func() bool {
		j, ok, gErr := s2.store.GetJob(ctx, job.ID)
		if gErr == nil && ok && j.UploadedBytes > uploadedAfterSuspend {
			uploaded2 = j.UploadedBytes
			return true
		}
		return false
	}, 15*time.Second, 150*time.Millisecond, "uploaded_bytes must strictly increase monotonically after clean restart")

	t.Logf("EMPIRICAL[S2]: clean_marker=%s dirty_boot=%v uploaded_after_suspend=%d uploaded_after_restart_seed=%d",
		cleanRaw1, health2.Recovery.DirtyBoot, uploadedAfterSuspend, uploaded2)

	// --- Scenario 3: Dirty restart (clean:false) + Android policy (DirtyBootDropSeeding:true) ---
	s2.closeAll()
	require.True(t, sessionJSONContainsHash(t, stateDir, fix.hashHex), "session.json must hold torrent before dirty boot")
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "clean.marker"), []byte(`{"version":1,"clean":false}`), 0o600))

	listenPort3 := allocFreeDualStackPort(t)
	s3 := startRealStack(t, bin, cacheDir, dataDir, libraryRoot, listenPort3, &seedEnabled, true, fetchTorrentViaHTTP)
	t.Cleanup(s3.closeAll)

	baseURL3, client3, _, err := s3.host.EnsureStarted(ctx)
	require.NoError(t, err)
	health3, err := client3.Health(ctx, baseURL3)
	require.NoError(t, err)
	require.True(t, health3.Recovery.DirtyBoot, "rewritten clean:false marker must trigger dirtyBoot=true")

	s3.mgr.Resume()
	require.Eventually(t, func() bool {
		j, ok, gErr := s3.store.GetJob(ctx, job.ID)
		return gErr == nil && ok && j.Phase == PhaseDone && !j.Seeding
	}, 15*time.Second, 150*time.Millisecond, "Android dirty boot must drop persisted seeding via ForgetPersisted")

	afterDirtyDrop, ok, err := s3.store.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, afterDirtyDrop.Seeding)
	assert.GreaterOrEqual(t, afterDirtyDrop.UploadedBytes, uploaded2, "uploaded_bytes must stay monotonic after dirty-boot drop")
	assert.False(t, sessionJSONContainsHash(t, stateDir, fix.hashHex), "ForgetPersisted must remove hash from session.json")
	_, stagingErr := os.Stat(filepath.Dir(job.Staging))
	assert.True(t, os.IsNotExist(stagingErr), "staging dir must be removed after dirty-boot drop")
	libBytesAfterDirty, err := os.ReadFile(libFile)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(fix.payload, libBytesAfterDirty), "library file must stay intact after dirty-boot drop")

	s3.closeAll()
	cleanRaw3, cleanVer3, isClean3 := readCleanMarker(t, stateDir)
	assert.Equal(t, 1, cleanVer3)
	assert.True(t, isClean3, "expected graceful shutdown after Android ForgetPersisted to write clean:true, got %s", cleanRaw3)
	t.Logf("EMPIRICAL[S3]: dirty_boot=%v session_has_hash_after_forget=%v uploaded_preserved=%d clean_marker_after_shutdown=%s",
		health3.Recovery.DirtyBoot, sessionJSONContainsHash(t, stateDir, fix.hashHex), afterDirtyDrop.UploadedBytes, cleanRaw3)

	// --- Scenario 4: StopSeedingJob & global switch off preserve library files ---
	var seeder4Port atomic.Int32
	tracker4 := startLocalSeederTracker(t, &seeder4Port)
	fix4a := makeSingleFileTorrentFixture(t, "stop-one.mkv", 0x4a4a4a4a, tracker4.URL)
	s4aPort, closeSeeder4a := startLocalSeeder(t, filepath.Join(tmp, "seeder4a"), fix4a)
	seeder4Port.Store(int32(s4aPort))
	torrentSrv4a := startTorrentHTTPServer(t, fix4a.raw)

	listenPort4 := allocFreeDualStackPort(t)
	s4 := startRealStack(t, bin, cacheDir, dataDir, libraryRoot, listenPort4, &seedEnabled, false, fetchTorrentViaHTTP)
	t.Cleanup(s4.closeAll)
	s4.mgr.Resume()

	_, err = s4.mgr.Add(ctx, torrentstream.DownloadRequest{
		TorrentURL: torrentSrv4a.URL + "/stop-one.torrent",
		Title:      "Stop One",
	})
	require.NoError(t, err)

	var job4a Job
	require.Eventually(t, func() bool {
		j, ok, gErr := s4.store.GetJobByInfoHash(ctx, fix4a.hashHex)
		if gErr == nil && ok && j.Phase == PhaseDone && j.Seeding {
			job4a = j
			return true
		}
		return false
	}, 30*time.Second, 150*time.Millisecond)
	closeSeeder4a()

	libFile4a := findPublishedLibraryFile(t, libraryRoot, fix4a.fileName)
	view4a, err := s4.mgr.StopSeedingJob(ctx, fix4a.hashHex)
	require.NoError(t, err)
	assert.False(t, view4a.Seeding)
	_, stErr4a := os.Stat(filepath.Dir(job4a.Staging))
	assert.True(t, os.IsNotExist(stErr4a), "StopSeedingJob must remove staging")
	assert.False(t, sessionJSONContainsHash(t, stateDir, fix4a.hashHex))
	got4a, err := os.ReadFile(libFile4a)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(fix4a.payload, got4a), "library file must stay intact after StopSeedingJob")

	// Global switch off via SeedAfterDownload=false + StopAllSeeding.
	fix4b := makeSingleFileTorrentFixture(t, "stop-all.mkv", 0x4b4b4b4b, tracker4.URL)
	s4bPort, closeSeeder4b := startLocalSeeder(t, filepath.Join(tmp, "seeder4b"), fix4b)
	seeder4Port.Store(int32(s4bPort))
	torrentSrv4b := startTorrentHTTPServer(t, fix4b.raw)

	_, err = s4.mgr.Add(ctx, torrentstream.DownloadRequest{
		TorrentURL: torrentSrv4b.URL + "/stop-all.torrent",
		Title:      "Stop All",
	})
	require.NoError(t, err)

	var job4b Job
	require.Eventually(t, func() bool {
		j, ok, gErr := s4.store.GetJobByInfoHash(ctx, fix4b.hashHex)
		if gErr == nil && ok && j.Phase == PhaseDone && j.Seeding {
			job4b = j
			return true
		}
		return false
	}, 30*time.Second, 150*time.Millisecond)
	closeSeeder4b()

	libFile4b := findPublishedLibraryFile(t, libraryRoot, fix4b.fileName)
	seedEnabled.Store(false)
	require.NoError(t, s4.mgr.StopAllSeeding(ctx))

	after4b, ok, err := s4.store.GetJob(ctx, job4b.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, after4b.Seeding)
	_, stErr4b := os.Stat(filepath.Dir(job4b.Staging))
	assert.True(t, os.IsNotExist(stErr4b), "StopAllSeeding must remove staging")
	assert.False(t, sessionJSONContainsHash(t, stateDir, fix4b.hashHex))
	got4b, err := os.ReadFile(libFile4b)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(fix4b.payload, got4b), "library file must stay intact after global switch off")

	t.Logf("EMPIRICAL[S4]: stop_one_seeding=%v stop_all_seeding=%v lib4a_bytes=%d lib4b_bytes=%d",
		view4a.Seeding, after4b.Seeding, len(got4a), len(got4b))
}
