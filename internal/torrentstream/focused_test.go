package torrentstream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

func TestFocusedGate(t *testing.T) {
	in := fileInput(256<<10, 123, 308868594)
	in.focused = true
	in.startup, in.buffering = true, true
	window := computeWindow(in)
	require.Len(t, window, 9)
	require.Equal(t, torrent.PiecePriorityNow, window[in.firstPiece+8])
	require.NotContains(t, window, in.lastPiece)
}

func TestFocusedProbe(t *testing.T) {
	in := fileInput(2<<20, 0, 671601011)
	in.focused = true
	manager := newPriorityManager(in, func(int, torrent.PiecePriority) {}, time.Now)
	manager.openGate()
	manager.addReaderUpTo(0, startupHeadBytes)
	manager.addReader(in.fileLength - 142296)
	require.Equal(t, torrent.PiecePriorityNow, manager.applied[in.lastPiece])
	require.NotContains(t, manager.applied, 6)
}

func TestFocusedSlowPeerThenTail(t *testing.T) {
	const name = "Show - 01.mkv"
	const size = 18<<20 + 512371
	const tail = 142296
	dir := t.TempDir()
	_, meta, data := buildTestTorrentWithPieceLength(t, dir, 2<<20, testFile{name: name, size: size})
	engine := newIntegrationEngine(t, filepath.Join(t.TempDir(), "torrent"))
	engine.focused = true
	engine.fetchMetaInfo = func(context.Context, string) (*metainfo.MetaInfo, error) { return meta, nil }
	slow := startSeeder(t, dir, meta, func(cfg *torrent.ClientConfig) {
		cfg.UploadRateLimiter = rate.NewLimiter(32<<10, 32<<10)
	})
	fast := startSeeder(t, dir, meta)
	linkSeeder(t, slow, engine)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	type outcome struct {
		result PrepareResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := engine.Prepare(ctx, PrepareRequest{TorrentURL: "https://tracker.example/test.torrent", FileIndex: -1})
		done <- outcome{result, err}
	}()
	require.Eventually(t, func() bool {
		tor, _ := currentFile(engine)
		return tor != nil && usefulBytesRead(tor) > 0
	}, 5*time.Second, 20*time.Millisecond)
	start := time.Now()
	linkSeeder(t, fast, engine)
	ready := <-done
	require.NoError(t, ready.err)
	tor, file := currentFile(engine)
	require.True(t, tor.PieceState(0).Complete)
	t.Logf("gate after fast peer %v", time.Since(start))
	req := httptest.NewRequest(http.MethodGet, "/t/"+meta.HashInfoBytes().HexString()+"/0", nil).WithContext(ctx)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", size-tail))
	recorder := httptest.NewRecorder()
	start = time.Now()
	engine.Handler().ServeHTTP(recorder, req)
	require.Equal(t, http.StatusPartialContent, recorder.Code)
	require.Equal(t, data[name][size-tail:], recorder.Body.Bytes())
	t.Logf("tail %v", time.Since(start))
	require.Equal(t, torrent.PiecePriorityNone, file.Priority())
	ready.result.Source.TracePlayback(true)
	require.Equal(t, torrent.PiecePriorityNone, file.Priority())
	engine.Stop()
}

func TestFocusedUnpublishedReader(t *testing.T) {
	sess := &session{engine: &Engine{focused: true}, file: &torrent.File{}, infohash: "hash"}
	require.Nil(t, sess.target("hash", 0))
}

func TestFocusedSwitchDeadline(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errPrepareLimit)
	err := switchFailure(ctx, &session{ctx: context.Background()}, 1, preparationError(ctx))
	require.NotContains(t, err.Error(), "已取消")
}

func TestSessionCleanupBeforeReuse(t *testing.T) {
	engine := newIntegrationEngine(t, filepath.Join(t.TempDir(), "torrent"))
	old, err := engine.beginSession("one", "", nil)
	require.NoError(t, err)
	old.mu.Lock()
	stopped := make(chan struct{})
	go func() { engine.Stop(); close(stopped) }()
	detached := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		engine.mu.Lock()
		detached = engine.sess == nil
		engine.mu.Unlock()
		if detached {
			break
		}
	}
	result := make(chan error, 1)
	go func() { _, err := engine.beginSession("two", "", nil); result <- err }()
	var early bool
	select {
	case <-result:
		early = true
	case <-time.After(150 * time.Millisecond):
	}
	old.mu.Unlock()
	<-stopped
	require.True(t, detached)
	require.False(t, early)
	require.NoError(t, <-result)
}

func TestFocusedPlaybackLimitsBackgroundAndDropsOldSeek(t *testing.T) {
	in := fileInput(512<<10, 0, 900<<20)
	in.focused = true
	priorities := map[int]torrent.PiecePriority{}
	pm := newPriorityManager(in, func(idx int, p torrent.PiecePriority) { priorities[idx] = p }, time.Now)
	pm.openGate()
	pm.addReaderUpTo(0, 16<<20)
	pm.finishProbe()
	reader := pm.addReader(100 << 20)
	require.Equal(t, torrent.PiecePriorityNow, priorities[200])
	require.Equal(t, torrent.PiecePriorityNone, priorities[20])
	require.Equal(t, torrent.PiecePriorityNone, priorities[230])
	pm.report(reader, 200<<20)
	require.Equal(t, torrent.PiecePriorityNone, priorities[200])
	require.Equal(t, torrent.PiecePriorityNow, priorities[400])
}

func TestPlaybackBudget(t *testing.T) {
	const bitrate = 600 << 10
	require.Less(t, playbackBudget(bitrate, 300<<10, 1), playbackBudget(bitrate, 900<<10, 1))
	require.Less(t, playbackBudget(bitrate, 900<<10, 1), playbackBudget(bitrate, 900<<10, 30))
	require.Positive(t, playbackBudget(0, 0, 0))
}

func TestPlaybackReserveAndRecovery(t *testing.T) {
	now := time.Now()
	in := fileInput(512<<10, 0, 900<<20)
	in.focused = true
	pm := newPriorityManager(in, func(int, torrent.PiecePriority) {}, func() time.Time { return now })
	pm.openGate()
	pm.finishProbe()
	pm.addReader(100 << 20)
	pm.addReaderUpTo(0, 16<<20)
	sample := func(seconds float64, paused bool) {
		now = now.Add(2 * time.Second)
		pm.observeCache(600<<10, pm.samples.bytes+2<<20, seconds, paused)
	}
	sample(1, false)
	require.NotContains(t, pm.applied, 1)
	sample(31, false)
	require.Contains(t, pm.applied, 1)
	sample(20, false)
	require.Contains(t, pm.applied, 1)
	sample(10, false)
	require.NotContains(t, pm.applied, 1)
	sample(0, true)
	sample(0, true)
	require.Equal(t, 1, pm.samples.stalls)
	sample(3, false)
	require.True(t, pm.samples.stalled.IsZero())
	pm.close()
	sample(45, false)
	require.Empty(t, pm.applied)
}

func TestFocusedRollbackKeepsFileRestricted(t *testing.T) {
	in := fileInput(512<<10, 0, 900<<20)
	in.focused = true
	pm := newPriorityManager(in, func(int, torrent.PiecePriority) {}, time.Now)
	pm.openGate()
	pm.close()
	before, ok := windowFile(fileState{index: 1, retired: &retiredFile{index: 0, pm: pm}}, 0)
	require.True(t, ok)
	require.Equal(t, torrent.PiecePriorityNone, before.prio)
}

func TestFocusedLargePieces(t *testing.T) {
	in := fileInput(2<<20, 0, 900<<20)
	in.focused = true
	in.budget = 1200 << 10
	in.readers = []readerSpan{{pos: 8 << 20}}
	got := computeWindow(in)
	require.Equal(t, torrent.PiecePriorityNow, got[4])
	require.NotContains(t, got, 5)
	in.parallelNext = true
	got = computeWindow(in)
	require.Equal(t, torrent.PiecePriorityReadahead, got[5])
	require.NotContains(t, got, 6)
}

func TestFocusedRollbackRestoresOnlyPlaybackWindow(t *testing.T) {
	for _, twice := range []bool{false, true} {
		t.Run(fmt.Sprintf("double=%t", twice), func(t *testing.T) {
			pack := seedSwitchPack(t)
			pack.engine.focused = true
			original, pm := pack.playFirst(t)
			original.TracePlayback(true)
			var rollback func()
			if twice {
				first, err := original.OpenSibling(prepareCtx(t), 1)
				require.NoError(t, err)
				second, err := original.OpenSibling(prepareCtx(t), 1)
				require.NoError(t, err)
				pack.setRate(slowSeederRate)
				rollback = func() { first.Discard(); second.Discard() }
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				switched := pack.startStuckSwitch(t, ctx, original)
				rollback = func() { cancel(); awaitSwitchError(t, switched, "已取消") }
			}
			require.True(t, pmClosed(pm))
			const offset = 9 << 20
			stop := pack.openStream(t, 1, offset)
			require.Eventually(t, func() bool { return readerCount(pm) == 1 }, 5*time.Second, 10*time.Millisecond)
			rollback()
			require.Same(t, pm, currentPM(pack.engine))
			require.False(t, pmClosed(pm))
			tor, file := currentFile(pack.engine)
			require.Equal(t, torrent.PiecePriorityNone, file.Priority())
			index := func(pos int64) int { return int((file.Offset() + pos) / tor.Info().PieceLength) }
			require.GreaterOrEqual(t, tor.PieceState(index(offset+1<<20)).Priority, torrent.PiecePriorityReadahead)
			require.Equal(t, torrent.PiecePriorityNone, tor.PieceState(index(offset+6<<20)).Priority)
			stop()
			require.Zero(t, readerCount(pm))
			pack.assertServes(t, 1, "恢复第 1 集")
			pack.assertNotServed(t, 2, "撤回第 2 集")
		})
	}
}
