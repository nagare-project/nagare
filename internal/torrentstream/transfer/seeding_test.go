package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
)

type seedingFakeEngine struct {
	mu                 sync.Mutex
	torrents           map[string]int
	nextID             int
	statsByID          map[int]LiveProgress
	dirtyBoot          bool
	dirtyBootErr       error
	forgetErr          error
	forgetPersistedErr error
	addErr             error
	startErr           error
	pauseErr           error

	addCalls             int
	startCalls           int
	pauseCalls           int
	forgetCalls          int
	forgetPersistedCalls int
	startedIDs           []string
	addedIDs             []string
	forgotten            []string
	forgottenPersisted   []string
	onStart              func(engID int, hash string)
	onAdd                func(jobID string)
}

func newSeedingFakeEngine() *seedingFakeEngine {
	return &seedingFakeEngine{
		torrents:  map[string]int{},
		nextID:    1,
		statsByID: map[int]LiveProgress{},
	}
}

func (e *seedingFakeEngine) ListOnly(_ context.Context, _ []byte, _ bool) (*EngineAddResult, error) {
	return nil, errors.New("unused")
}

func (e *seedingFakeEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, paused bool, jobID string) (*EngineAddResult, error) {
	e.mu.Lock()
	e.addCalls++
	e.addedIDs = append(e.addedIDs, jobID)
	cb := e.onAdd
	if e.addErr != nil {
		err := e.addErr
		e.mu.Unlock()
		return nil, err
	}
	id := e.nextID
	e.nextID++
	e.statsByID[id] = LiveProgress{EngineState: "live"}
	e.mu.Unlock()
	if cb != nil {
		cb(jobID)
	}
	return &EngineAddResult{EngineID: id, Paused: paused}, nil
}

func (e *seedingFakeEngine) register(hash string, lp LiveProgress) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := e.nextID
	e.nextID++
	e.torrents[hash] = id
	e.statsByID[id] = lp
	return id
}

func (e *seedingFakeEngine) Pause(_ context.Context, engID int, _ string, _ uint64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pauseCalls++
	if e.pauseErr != nil {
		return e.pauseErr
	}
	st := e.statsByID[engID]
	st.EngineState = "paused"
	e.statsByID[engID] = st
	return nil
}

func (e *seedingFakeEngine) Start(_ context.Context, engID int, hash string, _ uint64) error {
	e.mu.Lock()
	e.startCalls++
	e.startedIDs = append(e.startedIDs, hash)
	cb := e.onStart
	err := e.startErr
	if err == nil {
		st := e.statsByID[engID]
		st.EngineState = "live"
		e.statsByID[engID] = st
	}
	e.mu.Unlock()
	if err == nil && cb != nil {
		cb(engID, hash)
	}
	return err
}

func (e *seedingFakeEngine) UpdateOnlyFiles(_ context.Context, _ int, _ []int, _ string, _ uint64) error {
	return nil
}

func (e *seedingFakeEngine) Forget(_ context.Context, engID int, hash string, _ uint64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.forgetCalls++
	if e.forgetErr != nil {
		return e.forgetErr
	}
	delete(e.torrents, hash)
	delete(e.statsByID, engID)
	e.forgotten = append(e.forgotten, hash)
	return nil
}

func (e *seedingFakeEngine) ForgetPersisted(_ context.Context, hash string, _ uint64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.forgetPersistedCalls++
	if e.forgetPersistedErr != nil {
		return e.forgetPersistedErr
	}
	e.forgottenPersisted = append(e.forgottenPersisted, hash)
	return nil
}

func (e *seedingFakeEngine) Exists(_ context.Context, hash string) (int, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok := e.torrents[hash]
	return id, ok, nil
}

func (e *seedingFakeEngine) Stats(_ context.Context, engID int) (LiveProgress, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.statsByID[engID]
	return st, ok, nil
}

func (e *seedingFakeEngine) DirtyBoot(_ context.Context) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dirtyBoot, e.dirtyBootErr
}

type blockingExporter struct {
	inner     DeliveryExporter
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
}

func (b *blockingExporter) Export(ctx context.Context, job Job, files []JobFile, deliveries []Delivery, st *Store) ([]Delivery, error) {
	b.enterOnce.Do(func() { close(b.entered) })
	<-b.release
	return b.inner.Export(ctx, job, files, deliveries, st)
}

func TestDownloadViewActiveFalseForSeedingDoneAndProjection(t *testing.T) {
	v := ProjectJobView(Job{
		ID:            "job-seed",
		InfoHash:      "2222333344445555666677778888999900001111",
		Phase:         PhaseDone,
		Wanted:        WantedRun,
		Seeding:       true,
		UploadedBytes: 1000,
		TotalBytes:    5000,
	}, LiveProgress{
		UpRate:        256_000,
		UploadedBytes: 1500,
		Peers:         5,
	}, false)

	assert.Equal(t, store.DownloadDone, v.State)
	assert.Equal(t, PhaseDone, v.Phase)
	assert.False(t, v.Active(), "done+seeding must NOT keep Android foreground service active")
	assert.True(t, v.Seeding)
	assert.True(t, v.CanStopSeeding)
	assert.Equal(t, int64(256_000), v.UpRate)
	assert.Equal(t, int64(1500), v.UploadedBytes)
	assert.Equal(t, 5, v.Peers)

	// Non-seeding done preserves uploadedBytes and hides stop-seeding controls.
	stopped := ProjectJobView(Job{
		ID:            "job-done",
		InfoHash:      "3333444455556666777788889999000011112222",
		Phase:         PhaseDone,
		Seeding:       false,
		UploadedBytes: 2048,
	}, LiveProgress{UpRate: 999}, false)
	assert.False(t, stopped.Seeding)
	assert.False(t, stopped.CanStopSeeding)
	assert.Zero(t, stopped.UpRate)
	assert.Equal(t, int64(2048), stopped.UploadedBytes)

	// Quarantined seeding job hides CanStopSeeding and UpRate.
	q := ProjectJobView(Job{
		ID:            "job-q",
		InfoHash:      "4444555566667777888899990000111122223333",
		Phase:         PhaseDone,
		Seeding:       true,
		UploadedBytes: 512,
	}, LiveProgress{UpRate: 128}, true)
	assert.True(t, q.Seeding)
	assert.False(t, q.CanStopSeeding)
	assert.Zero(t, q.UpRate)
}

func TestV2DownloadAdapterStatsParsesUploadAndBuildReconcilePermits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/torrents/7/stats/v1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":          "live",
				"progress_bytes": 100,
				"total_bytes":    100,
				"uploaded_bytes": 65536,
				"finished":       true,
				"live": map[string]any{
					"download_speed": map[string]any{"mbps": 0.0},
					"upload_speed":   map[string]any{"mbps": 1.5},
					"snapshot": map[string]any{
						"peer_stats": map[string]any{"live": 4, "live_seeders": 1},
					},
				},
			})
		case "/admin/health":
			_ = json.NewEncoder(w).Encode(rqbit.V2HealthResponse{
				Protocol: rqbit.V2ProtocolVersion,
				Instance: "inst",
				Recovery: rqbit.V2RecoveryHealth{DirtyBoot: true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := rqbit.NewV2Client("inst", "tok")
	adapter := NewV2DownloadAdapter(func(context.Context) (string, *rqbit.V2Client, error) {
		return srv.URL, c, nil
	})
	lp, ok, err := adapter.Stats(context.Background(), 7)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(65536), lp.UploadedBytes)
	assert.Equal(t, int64(1.5*1024*1024), lp.UpRate)
	assert.Equal(t, 4, lp.Peers)

	dirty, err := adapter.DirtyBoot(context.Background())
	require.NoError(t, err)
	assert.True(t, dirty)

	permits := BuildReconcilePermits([]Job{
		{ID: "j-done-seed", InfoHash: "1111111111111111111111111111111111111111", Generation: 3, Phase: PhaseDone, Wanted: WantedRun, Seeding: true},
		{ID: "j-done-stop", InfoHash: "2222222222222222222222222222222222222222", Generation: 3, Phase: PhaseDone, Wanted: WantedRun, Seeding: false},
		{ID: "j-dl", InfoHash: "3333333333333333333333333333333333333333", Generation: 1, Phase: PhaseDownloading, Wanted: WantedRun},
		{ID: "j-rm", InfoHash: "4444444444445555666677778888999900001111", Generation: 2, Phase: PhaseRemoving, Wanted: WantedRemove},
		{ID: "j-dup", InfoHash: "5555555555555555555555555555555555555555", Generation: 1, Phase: PhaseDone, Wanted: WantedRun, Seeding: true},
	}, map[string]struct{}{
		"5555555555555555555555555555555555555555": {},
	})
	require.Len(t, permits, 2)
	assert.Equal(t, "j-done-seed", permits[0].JobID)
	assert.Equal(t, WantedRun, permits[0].Wanted)
	assert.Equal(t, "j-dl", permits[1].JobID)
	assert.Equal(t, WantedRun, permits[1].Wanted)
}

func TestCommitSeedingEnabledAndRaceDisabledDuringExport(t *testing.T) {
	ctx := context.Background()

	// 1. Enabled & not suspended -> skips Forget, keeps staging, cleans temp, calls Start.
	{
		content := []byte("seed-enabled-payload")
		const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		_, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "live", Finished: true})

		got, err := CommitJob(ctx, job.ID, CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return true },
			IsSuspended:       func() bool { return false },
		})
		require.NoError(t, err)
		assert.Equal(t, PhaseDone, got.Phase)
		assert.True(t, got.Seeding)
		assert.Equal(t, 0, eng.forgetCalls)
		assert.Equal(t, 1, eng.startCalls)
		_, stagingErr := os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, stagingErr, "staging must remain while seeding")
		_, tempErr := os.Stat(filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID))
		assert.True(t, os.IsNotExist(tempErr), ".nagare-incomplete must always be cleaned")
	}

	// 2. Enabled & suspended -> marks seeding=1, keeps staging, does NOT call Engine.Start.
	{
		content := []byte("seed-suspended-payload")
		const hash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		_, st, job, _ := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "live", Finished: true})

		got, err := CommitJob(ctx, job.ID, CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return true },
			IsSuspended:       func() bool { return true },
		})
		require.NoError(t, err)
		assert.True(t, got.Seeding)
		assert.Equal(t, 0, eng.startCalls)
		assert.Equal(t, 0, eng.forgetCalls)
	}

	// 3. Concurrency race: user turns SeedAfterDownload OFF while CommitJob is blocked inside Export.
	{
		content := []byte("seed-race-disable-during-export")
		const hash = "cccccccccccccccccccccccccccccccccccccccc"
		_, st, job, _ := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "live", Finished: true})

		var enabled atomic.Bool
		enabled.Store(true)
		blocker := &blockingExporter{
			inner:   &LocalExporter{VolumeSpace: generousSpace},
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		var (
			got CommitJobResult
			wg  sync.WaitGroup
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			got.job, got.err = CommitJob(ctx, job.ID, CommitDeps{
				Store:             st,
				Engine:            eng,
				VolumeSpace:       generousSpace,
				Exporter:          blocker,
				SeedAfterDownload: enabled.Load,
			})
		}()

		select {
		case <-blocker.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Export entry")
		}
		enabled.Store(false)
		close(blocker.release)
		wg.Wait()

		require.NoError(t, got.err)
		assert.Equal(t, PhaseDone, got.job.Phase)
		assert.False(t, got.job.Seeding, "post-Export re-check must disable seeding")
		assert.Equal(t, 1, eng.forgetCalls)
		assert.Equal(t, 0, eng.startCalls)
		_, stagingErr := os.Stat(filepath.Dir(job.Staging))
		assert.True(t, os.IsNotExist(stagingErr), "staging must be cleaned when seeding disabled mid-export")
	}
}

type CommitJobResult struct {
	job Job
	err error
}

func TestVerifySeedingStagingIntactSecurity(t *testing.T) {
	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	require.NoError(t, os.MkdirAll(dlRoot, 0o700))
	base := filepath.Join(tmp, "rqbit-v2", "jobs")
	staging := filepath.Join(base, "job-sec", "payload")
	require.NoError(t, os.MkdirAll(staging, 0o700))
	content := []byte("exact-bytes")
	require.NoError(t, os.WriteFile(filepath.Join(staging, "ep1.mkv"), content, 0o600))

	job := Job{ID: "job-sec", Root: dlRoot, Staging: staging}
	sel := []JobFile{{FileIdx: 0, RelativePath: "ep1.mkv", ByteLength: int64(len(content)), Selected: true}}
	assert.True(t, verifySeedingStagingIntact(base, job, sel))

	// Wrong byte length.
	assert.False(t, verifySeedingStagingIntact(base, job, []JobFile{{FileIdx: 0, RelativePath: "ep1.mkv", ByteLength: int64(len(content) + 1), Selected: true}}))
	// Missing file.
	assert.False(t, verifySeedingStagingIntact(base, job, []JobFile{{FileIdx: 0, RelativePath: "missing.mkv", ByteLength: 1, Selected: true}}))
	// Traversal rejected.
	assert.False(t, verifySeedingStagingIntact(base, job, []JobFile{{FileIdx: 0, RelativePath: "../escape.mkv", ByteLength: 1, Selected: true}}))
	// Symlink file rejected.
	outside := filepath.Join(tmp, "outside.mkv")
	require.NoError(t, os.WriteFile(outside, content, 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(staging, "link.mkv")))
	assert.False(t, verifySeedingStagingIntact(base, job, []JobFile{{FileIdx: 0, RelativePath: "link.mkv", ByteLength: int64(len(content)), Selected: true}}))

	// Intermediate <stagingBase>/<jobID> symlink rejected.
	extJobDir := filepath.Join(tmp, "external-job")
	require.NoError(t, os.MkdirAll(filepath.Join(extJobDir, "payload"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(extJobDir, "payload", "ep1.mkv"), content, 0o600))
	symJobID := "job-symdir"
	require.NoError(t, os.Symlink(extJobDir, filepath.Join(base, symJobID)))
	symJob := Job{ID: symJobID, Root: dlRoot, Staging: filepath.Join(base, symJobID, "payload")}
	assert.False(t, verifySeedingStagingIntact(base, symJob, sel))
}

func TestReconcileRow5AndRow7Seeding(t *testing.T) {
	ctx := context.Background()

	// Row 5 with seeding enabled & intact staging keeps staging and skips Forget.
	{
		content := []byte("row5-seed-intact")
		const hash = "1111111111111111111111111111111111111111"
		_, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})
		target := filepath.Join(dlRoot, "ep01.mkv")
		require.NoError(t, os.WriteFile(target, content, 0o600))
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, []Delivery{
			{FileIdx: 0, TempRef: filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv"), TargetRef: target, Step: DeliveryChecked},
		})
		require.NoError(t, err)
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "paused"})

		rep, err := Reconcile(ctx, CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return true },
		}, []string{hash})
		require.NoError(t, err)
		assert.Contains(t, rep.MarkedDone, job.ID)
		assert.Equal(t, 0, eng.forgetCalls)
		assert.Equal(t, 1, eng.startCalls)
		got, _, _ := st.GetJob(ctx, job.ID)
		assert.True(t, got.Seeding)
		_, stagingErr := os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, stagingErr)
	}

	// Row 7: intact seeding job keeps staging when enabled; Forget failure defers when disabled; then cleans when Forget succeeds.
	{
		content := []byte("row7-seed-keep")
		const hash = "2222222222222222222222222222222222222222"
		_, st, job, _ := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, nil)
		require.NoError(t, err)
		cur, _, _ := st.GetJob(ctx, job.ID)
		_, err = st.MarkDoneWithSeeding(ctx, cur.ID, cur.Generation, true)
		require.NoError(t, err)
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "live"})

		enabled := true
		deps := CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return enabled },
		}
		rep, err := Reconcile(ctx, deps, []string{hash})
		require.NoError(t, err)
		assert.Empty(t, rep.Cleaned)
		_, stagingErr := os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, stagingErr)

		// Now disable seeding and inject transient Forget error.
		enabled = false
		eng.forgetErr = errors.New("busy")
		rep, err = Reconcile(ctx, deps, []string{hash})
		require.NoError(t, err)
		assert.Contains(t, rep.Deferred, job.ID)
		got, _, _ := st.GetJob(ctx, job.ID)
		assert.True(t, got.Seeding)
		_, stagingErr = os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, stagingErr, "staging must NOT be deleted when Forget fails")

		// Clear Forget error -> Clears seeding & cleans staging.
		eng.forgetErr = nil
		rep, err = Reconcile(ctx, deps, []string{hash})
		require.NoError(t, err)
		assert.Contains(t, rep.Cleaned, job.ID)
		got, _, _ = st.GetJob(ctx, job.ID)
		assert.False(t, got.Seeding)
		_, stagingErr = os.Stat(filepath.Dir(job.Staging))
		assert.True(t, os.IsNotExist(stagingErr))
	}
}

func TestManagerStopSeedingStopAllAndRemove(t *testing.T) {
	ctx := context.Background()
	content := []byte("manager-seeding-content")
	const hashA = "1111111111111111111111111111111111111111"
	tmp, st, jobA, dlRoot := setupCommitFixture(t, hashA, map[string][]byte{"ep1.mkv": content})
	libFile := filepath.Join(dlRoot, "ep1.mkv")
	require.NoError(t, os.WriteFile(libFile, content, 0o600))
	_, err := st.BeginCommit(ctx, jobA.ID, jobA.Generation, map[int]string{0: sha256Hex(content)}, nil)
	require.NoError(t, err)
	curA, _, _ := st.GetJob(ctx, jobA.ID)
	_, err = st.MarkDoneWithSeeding(ctx, curA.ID, curA.Generation, true)
	require.NoError(t, err)

	// Add a non-done job for 409 check.
	const hashDL = "9999999999999999999999999999999999999999"
	_, err = st.CreateJob(ctx, Job{
		ID: "job-dl", InfoHash: hashDL, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashDL,
		Title: "Downloading", Root: dlRoot, Staging: filepath.Join(tmp, "rqbit-v2", "jobs", "job-dl", "payload"),
		Phase: PhaseDownloading, Wanted: WantedRun,
	}, nil)
	require.NoError(t, err)

	eng := newSeedingFakeEngine()
	eng.register(hashA, LiveProgress{EngineState: "live", UploadedBytes: 4096, UpRate: 128})
	mgr, err := NewManager(ManagerOptions{
		Store:             st,
		Engine:            eng,
		Root:              func() string { return dlRoot },
		StagingBaseDir:    filepath.Join(tmp, "rqbit-v2", "jobs"),
		EnableNewV2Adds:   true,
		SeedAfterDownload: func() bool { return true },
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// Missing & non-done errors.
	_, err = mgr.StopSeedingJob(ctx, "fedcba9876543210fedcba9876543210fedcba98")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = mgr.StopSeedingJob(ctx, hashDL)
	assert.ErrorIs(t, err, ErrConflict)

	// Transient Forget failure preserves seeding=1 and staging.
	eng.forgetErr = errors.New("transient")
	_, err = mgr.StopSeedingJob(ctx, hashA)
	require.Error(t, err)
	still, _, _ := st.GetJob(ctx, jobA.ID)
	assert.True(t, still.Seeding)
	_, stagingErr := os.Stat(filepath.Join(jobA.Staging, "ep1.mkv"))
	require.NoError(t, stagingErr)

	// Succeeding StopSeedingJob flushes uploaded_bytes, clears seeding, cleans staging, preserves libFile.
	eng.forgetErr = nil
	v, err := mgr.StopSeedingJob(ctx, hashA)
	require.NoError(t, err)
	assert.False(t, v.Seeding)
	assert.Equal(t, int64(4096), v.UploadedBytes)
	_, stagingErr = os.Stat(filepath.Dir(jobA.Staging))
	assert.True(t, os.IsNotExist(stagingErr))
	_, libErr := os.Stat(libFile)
	require.NoError(t, libErr, "library file must never be deleted")

	// Second call is idempotent and preserves uploadedBytes.
	v2, err := mgr.StopSeedingJob(ctx, hashA)
	require.NoError(t, err)
	assert.False(t, v2.Seeding)
	assert.Equal(t, int64(4096), v2.UploadedBytes)

	// Remove on a seeding done job forgets + cleans staging + preserves library file.
	const hashB = "2222222222222222222222222222222222222222"
	stagingB := filepath.Join(tmp, "rqbit-v2", "jobs", "job-b", "payload")
	require.NoError(t, os.MkdirAll(stagingB, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingB, "ep2.mkv"), content, 0o600))
	libB := filepath.Join(dlRoot, "ep2.mkv")
	require.NoError(t, os.WriteFile(libB, content, 0o600))
	_, err = st.CreateJob(ctx, Job{
		ID: "job-b", InfoHash: hashB, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashB,
		Title: "B", Root: dlRoot, Staging: stagingB, Phase: PhaseDone, Wanted: WantedRun, Seeding: true,
	}, nil)
	require.NoError(t, err)
	eng.register(hashB, LiveProgress{EngineState: "live"})

	ok, err := mgr.Remove(hashB)
	require.NoError(t, err)
	assert.True(t, ok)
	_, stagingBErr := os.Stat(filepath.Dir(stagingB))
	assert.True(t, os.IsNotExist(stagingBErr))
	_, libBErr := os.Stat(libB)
	require.NoError(t, libBErr)
}

func TestManagerSuspendResumeUploadAccountingAndCaps(t *testing.T) {
	ctx := context.Background()
	content := []byte("upload-accounting-data")
	const hashA = "1111111111111111111111111111111111111111"
	const hashB = "2222222222222222222222222222222222222222"
	tmp, st, jobA, dlRoot := setupCommitFixture(t, hashA, map[string][]byte{"ep1.mkv": content})
	_, err := st.BeginCommit(ctx, jobA.ID, jobA.Generation, map[int]string{0: sha256Hex(content)}, nil)
	require.NoError(t, err)
	curA, _, _ := st.GetJob(ctx, jobA.ID)
	_, err = st.MarkDoneWithSeeding(ctx, curA.ID, curA.Generation, true)
	require.NoError(t, err)

	// Second seeding job to test MaxActiveSeeding=1 cap.
	stagingB := filepath.Join(tmp, "rqbit-v2", "jobs", "job-b", "payload")
	require.NoError(t, os.MkdirAll(stagingB, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingB, "ep2.mkv"), content, 0o600))
	_, err = st.CreateJob(ctx, Job{
		ID: "job-b", InfoHash: hashB, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashB,
		Title: "B", Root: dlRoot, Staging: stagingB, Phase: PhaseDone, Wanted: WantedRun, Seeding: true,
	}, []JobFile{{JobID: "job-b", FileIdx: 0, RelativePath: "ep2.mkv", ByteLength: int64(len(content)), Selected: true}})
	require.NoError(t, err)

	eng := newSeedingFakeEngine()
	engID := eng.register(hashA, LiveProgress{EngineState: "live", UploadedBytes: 1000, UpRate: 2048})
	arbiter := NewRateLimitArbiter(nil)
	mgr, err := NewManager(ManagerOptions{
		Store:             st,
		Engine:            eng,
		Root:              func() string { return dlRoot },
		StagingBaseDir:    filepath.Join(tmp, "rqbit-v2", "jobs"),
		EnableNewV2Adds:   true,
		MaxActiveSeeding:  1,
		SeedAfterDownload: func() bool { return true },
		RateLimitArbiter:  arbiter,
		PollInterval:      time.Hour,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// Poll 1: accumulates 1000 and records upload sample in RateLimitArbiter.
	jA, _, _ := st.GetJob(ctx, jobA.ID)
	require.NoError(t, mgr.pollSeedingJob(ctx, jA, false, false))
	assert.Equal(t, int64(1000), mgr.liveSnapshot(jobA.ID).UploadedBytes)
	// Poll 2: engine reports 0 temporarily -> must NOT overwrite persisted/live 1000.
	eng.mu.Lock()
	eng.statsByID[engID] = LiveProgress{EngineState: "live", UploadedBytes: 0, UpRate: 0}
	eng.mu.Unlock()
	require.NoError(t, mgr.pollSeedingJob(ctx, jA, false, false))
	assert.Equal(t, int64(1000), mgr.liveSnapshot(jobA.ID).UploadedBytes)

	// Poll 3: new cycle with cur=300 < last=1000 -> delta = 300 -> total = 1300.
	eng.mu.Lock()
	eng.statsByID[engID] = LiveProgress{EngineState: "live", UploadedBytes: 300, UpRate: 1024}
	eng.mu.Unlock()
	require.NoError(t, mgr.pollSeedingJob(ctx, jA, false, false))
	assert.Equal(t, int64(1300), mgr.liveSnapshot(jobA.ID).UploadedBytes)

	// Verify RateLimitArbiter received upload sample.
	arbiter.AcquirePlaybackLease(1)
	tgt := arbiter.CurrentTarget()
	assert.False(t, tgt.PauseDownload)

	// Suspend flushes uploaded_bytes and keeps seeding=1.
	mgr.Suspend()
	reloadedA, _, _ := st.GetJob(ctx, jobA.ID)
	assert.True(t, reloadedA.Seeding)
	assert.Equal(t, int64(1300), reloadedA.UploadedBytes)

	// Resume restarts only 1 job due to MaxActiveSeeding=1 cap.
	mgr.Resume()
	assert.Equal(t, 1, eng.startCalls)
	assert.Equal(t, 0, eng.addCalls)

	// Engine error during seeding clears seeding WITHOUT reverting phase to failed.
	eng.mu.Lock()
	eng.statsByID[engID] = LiveProgress{EngineState: "error", Error: "disk vanished"}
	eng.mu.Unlock()
	require.NoError(t, mgr.pollSeedingJob(ctx, reloadedA, false, false))
	afterErr, _, _ := st.GetJob(ctx, jobA.ID)
	assert.Equal(t, PhaseDone, afterErr.Phase)
	assert.False(t, afterErr.Seeding)
	assert.Equal(t, int64(1300), afterErr.UploadedBytes)
}

func TestManagerDirtyBootDesktopSerialVsAndroidDrop(t *testing.T) {
	ctx := context.Background()
	content := []byte("dirty-boot-payload")

	// Desktop: 2 seeding jobs + 1 checking download -> serial recheck 1-at-a-time after download checks.
	{
		const hashA = "1111111111111111111111111111111111111111"
		const hashB = "2222222222222222222222222222222222222222"
		const hashDL = "3333333333333333333333333333333333333333"
		tmp, st, jobA, dlRoot := setupCommitFixture(t, hashA, map[string][]byte{"a.mkv": content})
		_, err := st.BeginCommit(ctx, jobA.ID, jobA.Generation, map[int]string{0: sha256Hex(content)}, nil)
		require.NoError(t, err)
		curA, _, _ := st.GetJob(ctx, jobA.ID)
		_, err = st.MarkDoneWithSeeding(ctx, curA.ID, curA.Generation, true)
		require.NoError(t, err)

		stagingB := filepath.Join(tmp, "rqbit-v2", "jobs", "job-b", "payload")
		require.NoError(t, os.MkdirAll(stagingB, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(stagingB, "b.mkv"), content, 0o600))
		_, err = st.CreateJob(ctx, Job{
			ID: "job-b", InfoHash: hashB, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashB,
			Title: "B", Root: dlRoot, Staging: stagingB, Phase: PhaseDone, Wanted: WantedRun, Seeding: true,
		}, []JobFile{{JobID: "job-b", FileIdx: 0, RelativePath: "b.mkv", ByteLength: int64(len(content)), Selected: true}})
		require.NoError(t, err)

		_, err = st.CreateJob(ctx, Job{
			ID: "job-dl", InfoHash: hashDL, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashDL,
			Title: "DL", Root: dlRoot, Staging: filepath.Join(tmp, "rqbit-v2", "jobs", "job-dl", "payload"),
			Phase: PhaseChecking, Wanted: WantedRun,
		}, nil)
		require.NoError(t, err)

		eng := newSeedingFakeEngine()
		eng.dirtyBoot = true
		dlEngID := eng.register(hashDL, LiveProgress{EngineState: "initializing"})
		mgr, err := NewManager(ManagerOptions{
			Store:                st,
			Engine:               eng,
			Root:                 func() string { return dlRoot },
			StagingBaseDir:       filepath.Join(tmp, "rqbit-v2", "jobs"),
			EnableNewV2Adds:      true,
			SeedAfterDownload:    func() bool { return true },
			DirtyBootDropSeeding: false,
			PollInterval:         time.Hour,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		// Deterministic fake poller clock so synchronous pollOnce calls bypass PollInterval without sleeping.
		fakeNow := time.Now()
		mgr.poller.now = func() time.Time { return fakeNow }
		tick := func() {
			fakeNow = fakeNow.Add(2 * time.Hour)
			mgr.pollOnce(ctx)
		}

		// While download is checking, NO seeding job may be added.
		tick()
		assert.Equal(t, 0, eng.addCalls)

		// Finish download check -> exactly 1 seeding job re-added on this tick!
		dlJob, _, _ := st.GetJob(ctx, "job-dl")
		_, err = st.TransitionJob(ctx, dlJob.ID, dlJob.Generation, WantedRun, PhaseDownloading, "", true)
		require.NoError(t, err)
		eng.mu.Lock()
		eng.statsByID[dlEngID] = LiveProgress{EngineState: "live"}
		eng.onAdd = func(jobID string) {
			// Keep newly added seeding job in initializing state.
			eng.mu.Lock()
			for id := range eng.statsByID {
				if id != dlEngID {
					eng.statsByID[id] = LiveProgress{EngineState: "initializing"}
				}
			}
			eng.mu.Unlock()
		}
		eng.mu.Unlock()
		// First tick observes job-dl transitioning to live; next tick starts seeding job 1.
		tick()
		if eng.addCalls == 0 {
			tick()
		}
		assert.Equal(t, 1, eng.addCalls, "desktop dirty boot must recheck strictly 1 seeding job at a time")

		// While first seeding job is initializing, second must wait.
		tick()
		assert.Equal(t, 1, eng.addCalls)

		// Mark first seeding job live -> second starts on next tick.
		eng.mu.Lock()
		for id := range eng.statsByID {
			eng.statsByID[id] = LiveProgress{EngineState: "live"}
		}
		eng.onAdd = nil
		eng.mu.Unlock()
		tick()
		assert.Equal(t, 2, eng.addCalls)
		assert.ElementsMatch(t, []string{jobA.ID, "job-b"}, eng.addedIDs)
	}

	// Android: dirty boot directly Forgets + ClearSeeding + cleans staging without recheck.
	{
		const hashA = "4444444444444444444444444444444444444444"
		tmp, st, jobA, dlRoot := setupCommitFixture(t, hashA, map[string][]byte{"a.mkv": content})
		_, err := st.BeginCommit(ctx, jobA.ID, jobA.Generation, map[int]string{0: sha256Hex(content)}, nil)
		require.NoError(t, err)
		curA, _, _ := st.GetJob(ctx, jobA.ID)
		_, err = st.MarkDoneWithSeeding(ctx, curA.ID, curA.Generation, true)
		require.NoError(t, err)

		eng := newSeedingFakeEngine()
		eng.dirtyBoot = true
		eng.register(hashA, LiveProgress{EngineState: "paused"})
		mgr, err := NewManager(ManagerOptions{
			Store:                st,
			Engine:               eng,
			Root:                 func() string { return dlRoot },
			StagingBaseDir:       filepath.Join(tmp, "rqbit-v2", "jobs"),
			EnableNewV2Adds:      true,
			SeedAfterDownload:    func() bool { return true },
			DirtyBootDropSeeding: true,
			PollInterval:         time.Hour,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		mgr.Resume()
		assert.Equal(t, 0, eng.addCalls)
		assert.Equal(t, 0, eng.startCalls)
		assert.Equal(t, 1, eng.forgetCalls)
		after, _, _ := st.GetJob(ctx, jobA.ID)
		assert.False(t, after.Seeding)
		assert.Equal(t, PhaseDone, after.Phase)
		_, stagingErr := os.Stat(filepath.Dir(jobA.Staging))
		assert.True(t, os.IsNotExist(stagingErr))
	}
}

func TestManagerDirtyBootOrdersDownloadingBeforeOlderSeedingAndCapConverges(t *testing.T) {
	ctx := context.Background()
	content := []byte("dirty-boot-order-payload")

	const hashA = "1111111111111111111111111111111111111111"
	const hashB = "2222222222222222222222222222222222222222"
	const hashDL = "3333333333333333333333333333333333333333"
	tmp, st, jobA, dlRoot := setupCommitFixture(t, hashA, map[string][]byte{"a.mkv": content})
	_, err := st.BeginCommit(ctx, jobA.ID, jobA.Generation, map[int]string{0: sha256Hex(content)}, nil)
	require.NoError(t, err)
	curA, _, _ := st.GetJob(ctx, jobA.ID)
	_, err = st.MarkDoneWithSeeding(ctx, curA.ID, curA.Generation, true)
	require.NoError(t, err)

	stagingB := filepath.Join(tmp, "rqbit-v2", "jobs", "job-b", "payload")
	require.NoError(t, os.MkdirAll(stagingB, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingB, "b.mkv"), content, 0o600))
	_, err = st.CreateJob(ctx, Job{
		ID: "job-b", InfoHash: hashB, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashB,
		Title: "B", Root: dlRoot, Staging: stagingB, Phase: PhaseDone, Wanted: WantedRun, Seeding: true, AddedMS: 200,
	}, []JobFile{{JobID: "job-b", FileIdx: 0, RelativePath: "b.mkv", ByteLength: int64(len(content)), Selected: true}})
	require.NoError(t, err)

	// Newer downloading job still in PhaseDownloading (never polled live yet).
	_, err = st.CreateJob(ctx, Job{
		ID: "job-dl", InfoHash: hashDL, SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:" + hashDL,
		Title: "DL", Root: dlRoot, Staging: filepath.Join(tmp, "rqbit-v2", "jobs", "job-dl", "payload"),
		Phase: PhaseDownloading, Wanted: WantedRun, AddedMS: 900,
	}, nil)
	require.NoError(t, err)

	eng := newSeedingFakeEngine()
	eng.dirtyBoot = true
	dlEngID := eng.register(hashDL, LiveProgress{EngineState: "initializing"})
	mgr, err := NewManager(ManagerOptions{
		Store:                st,
		Engine:               eng,
		Root:                 func() string { return dlRoot },
		StagingBaseDir:       filepath.Join(tmp, "rqbit-v2", "jobs"),
		EnableNewV2Adds:      true,
		MaxActiveSeeding:     1, // less than 2 seeding jobs to verify dirtyBootActive converges
		SeedAfterDownload:    func() bool { return true },
		DirtyBootDropSeeding: false,
		PollInterval:         time.Hour,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	fakeNow := time.Now()
	mgr.poller.now = func() time.Time { return fakeNow }
	tick := func() {
		fakeNow = fakeNow.Add(2 * time.Hour)
		mgr.pollOnce(ctx)
	}

	// Older seeding jobs MUST wait for newer PhaseDownloading job until it reports live.
	mgr.Resume()
	require.Eventually(t, func() bool {
		return !mgr.poller.IsInFlight("start:job-dl")
	}, 2*time.Second, 5*time.Millisecond)
	eng.mu.Lock()
	eng.statsByID[dlEngID] = LiveProgress{EngineState: "initializing"}
	eng.mu.Unlock()
	tick()
	assert.Equal(t, 0, eng.addCalls, "seeding must wait while PhaseDownloading has not confirmed live")

	// Download confirms live -> pass 1 updates live state, pass 2 starts exactly 1 seeding job.
	eng.mu.Lock()
	eng.statsByID[dlEngID] = LiveProgress{EngineState: "live"}
	eng.mu.Unlock()
	tick()
	assert.Equal(t, 1, eng.addCalls)

	// That 1 seeding job becomes live (reaching MaxActiveSeeding=1) -> dirtyBootActive clears cleanly!
	eng.mu.Lock()
	for id := range eng.statsByID {
		eng.statsByID[id] = LiveProgress{EngineState: "live"}
	}
	eng.mu.Unlock()
	tick()
	mgr.mu.Lock()
	stillDirty := mgr.dirtyBootActive
	rechecking := mgr.recheckingSeedJob
	mgr.mu.Unlock()
	assert.False(t, stillDirty, "dirtyBootActive must clear once cap is filled with rechecked seeding jobs")
	assert.Empty(t, rechecking)
}

func TestCommitAndReconcileStartFailureRollsBackActiveSeedingAndSuspendPauseFailure(t *testing.T) {
	ctx := context.Background()
	content := []byte("rollback-active-seeding-payload")

	// 1. CommitJob Engine.Start failure rolls back activeSeedingJobs and recheckingSeedJob.
	{
		const hash = "5555555555555555555555555555555555555555"
		tmp, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep1.mkv": content})
		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "paused"})
		eng.startErr = errors.New("start failed")
		mgr, err := NewManager(ManagerOptions{
			Store:             st,
			Engine:            eng,
			Root:              func() string { return dlRoot },
			StagingBaseDir:    filepath.Join(tmp, "rqbit-v2", "jobs"),
			EnableNewV2Adds:   true,
			SeedAfterDownload: func() bool { return true },
			PollInterval:      time.Hour,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		got, cErr := mgr.CommitJob(ctx, job.ID)
		require.NoError(t, cErr)
		assert.True(t, got.Seeding)
		mgr.mu.Lock()
		assert.Empty(t, mgr.activeSeedingJobs, "failed Engine.Start must not leak activeSeedingJobs slot")
		mgr.mu.Unlock()
	}

	// 2. Suspend with failed Engine.Pause keeps lastEngineUploaded baseline intact (no double count).
	{
		const hash = "6666666666666666666666666666666666666666"
		tmp, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep1.mkv": content})
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, nil)
		require.NoError(t, err)
		cur, _, _ := st.GetJob(ctx, job.ID)
		_, err = st.MarkDoneWithSeeding(ctx, cur.ID, cur.Generation, true)
		require.NoError(t, err)

		eng := newSeedingFakeEngine()
		eng.register(hash, LiveProgress{EngineState: "live", UploadedBytes: 500, UpRate: 100})
		mgr, err := NewManager(ManagerOptions{
			Store:             st,
			Engine:            eng,
			Root:              func() string { return dlRoot },
			StagingBaseDir:    filepath.Join(tmp, "rqbit-v2", "jobs"),
			EnableNewV2Adds:   true,
			SeedAfterDownload: func() bool { return true },
			PollInterval:      time.Hour,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		j, _, _ := st.GetJob(ctx, job.ID)
		require.NoError(t, mgr.pollSeedingJob(ctx, j, false, false))
		assert.Equal(t, int64(500), mgr.liveSnapshot(job.ID).UploadedBytes)

		eng.pauseErr = errors.New("pause failed")
		mgr.Suspend()
		mgr.mu.Lock()
		assert.Equal(t, int64(500), mgr.lastEngineUploaded[job.ID], "failed Pause must keep upload baseline")
		mgr.mu.Unlock()
	}
}

func TestForgetDownloadByHashAndForgetPersisted(t *testing.T) {
	ctx := context.Background()
	const hash = "7777777777777777777777777777777777777777"

	// 1. V2Client.ForgetDownloadByHash: 200 ok, 404 -> nil, 409/500 -> error, invalid hash rejected.
	var (
		statusCode int
		seenPath   string
		seenHash   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenHash = r.Header.Get(rqbit.V2ExpectedHashHeader)
		w.WriteHeader(statusCode)
		if statusCode == http.StatusOK {
			_, _ = w.Write([]byte(`{}`))
		} else {
			_, _ = w.Write([]byte(`{"error":"err"}`))
		}
	}))
	defer srv.Close()

	c := rqbit.NewV2Client("inst", "tok")
	adapter := NewV2DownloadAdapter(func(context.Context) (string, *rqbit.V2Client, error) {
		return srv.URL, c, nil
	})

	statusCode = http.StatusOK
	require.NoError(t, adapter.ForgetPersisted(ctx, "7777777777777777777777777777777777777777", 3))
	assert.Equal(t, "/download/torrents/"+hash+"/forget", seenPath)
	assert.Equal(t, hash, seenHash)

	statusCode = http.StatusNotFound
	require.NoError(t, adapter.ForgetPersisted(ctx, hash, 3), "404 must be treated as already absent")

	statusCode = http.StatusConflict
	require.Error(t, adapter.ForgetPersisted(ctx, hash, 3))

	statusCode = http.StatusInternalServerError
	require.Error(t, adapter.ForgetPersisted(ctx, hash, 3))

	require.Error(t, c.ForgetDownloadByHash(ctx, srv.URL, "../bad", rqbit.V2MutationMeta{}))

	// 2. Android dirty boot when Exists == false: ForgetPersisted error preserves seeding & staging;
	//    once ForgetPersisted succeeds, seeding clears and staging is removed.
	content := []byte("persisted-forget-payload")
	tmp, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep1.mkv": content})
	_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, nil)
	require.NoError(t, err)
	cur, _, _ := st.GetJob(ctx, job.ID)
	_, err = st.MarkDoneWithSeeding(ctx, cur.ID, cur.Generation, true)
	require.NoError(t, err)

	eng := newSeedingFakeEngine()
	eng.dirtyBoot = true
	eng.forgetPersistedErr = errors.New("persisted forget 500")
	mgr, err := NewManager(ManagerOptions{
		Store:                st,
		Engine:               eng,
		Root:                 func() string { return dlRoot },
		StagingBaseDir:       filepath.Join(tmp, "rqbit-v2", "jobs"),
		EnableNewV2Adds:      true,
		SeedAfterDownload:    func() bool { return true },
		DirtyBootDropSeeding: true,
		PollInterval:         time.Hour,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// Exists == false, ForgetPersisted fails -> must keep seeding=1 and staging intact.
	mgr.Resume()
	assert.Equal(t, 0, eng.forgetCalls)
	assert.Equal(t, 1, eng.forgetPersistedCalls)
	still, _, _ := st.GetJob(ctx, job.ID)
	assert.True(t, still.Seeding, "seeding must stay 1 when ForgetPersisted fails")
	_, stagingErr := os.Stat(filepath.Join(job.Staging, "ep1.mkv"))
	require.NoError(t, stagingErr, "staging must stay intact when ForgetPersisted fails")

	// Clear ForgetPersisted error -> StopSeedingJob succeeds even with Exists == false.
	eng.forgetPersistedErr = nil
	v, sErr := mgr.StopSeedingJob(ctx, hash)
	require.NoError(t, sErr)
	assert.False(t, v.Seeding)
	assert.Equal(t, 2, eng.forgetPersistedCalls)
	_, stagingErr = os.Stat(filepath.Dir(job.Staging))
	assert.True(t, os.IsNotExist(stagingErr))

	// 3. Live Forget success STILL invokes ForgetPersisted and propagates error.
	eng.register(hash, LiveProgress{EngineState: "live"})
	eng.forgetPersistedErr = errors.New("orphan cleanup failed")
	jLive, _, _ := st.GetJob(ctx, job.ID)
	fErr := forgetAndConfirm(ctx, eng, jLive)
	require.ErrorIs(t, fErr, errForgetPending)
	assert.Equal(t, 1, eng.forgetCalls)
	assert.Equal(t, 3, eng.forgetPersistedCalls)
}

type strictPauseEngine struct {
	*seedingFakeEngine
}

func (e *strictPauseEngine) Pause(ctx context.Context, engID int, hash string, gen uint64) error {
	e.mu.Lock()
	cur := e.statsByID[engID]
	if cur.EngineState == "paused" {
		e.pauseCalls++
		e.mu.Unlock()
		return errors.New("torrent is already paused (HTTP 400)")
	}
	e.mu.Unlock()
	return e.seedingFakeEngine.Pause(ctx, engID, hash, gen)
}

func TestCommitJobSeedingAvoidsDoublePauseAndRetryOnPausedEngine(t *testing.T) {
	ctx := context.Background()
	content := []byte("strict-single-pause-payload")

	// 1. Normal commit (verified -> done) pauses exactly once even with SeedAfterDownload=true.
	{
		const hash = "8888888888888888888888888888888888888888"
		_, st, job, _ := setupCommitFixture(t, hash, map[string][]byte{"ep1.mkv": content})
		eng := &strictPauseEngine{seedingFakeEngine: newSeedingFakeEngine()}
		eng.register(hash, LiveProgress{EngineState: "live", Finished: true})

		got, err := CommitJob(ctx, job.ID, CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return true },
			IsSuspended:       func() bool { return false },
		})
		require.NoError(t, err)
		assert.Equal(t, PhaseDone, got.Phase)
		assert.True(t, got.Seeding)
		assert.Equal(t, 1, eng.pauseCalls, "Step 1 and Step 2 must not double-pause")
		assert.Equal(t, 1, eng.startCalls)
	}

	// 2. Retry while already in PhaseCommitting with engine already paused skips Pause entirely.
	{
		const hash = "9999999999999999999999999999999999999999"
		_, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep1.mkv": content})
		delivs := []Delivery{{
			JobID:     job.ID,
			FileIdx:   0,
			TempRef:   filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep1.mkv"),
			TargetRef: filepath.Join(dlRoot, "ep1.mkv", "ep1.mkv"),
			Step:      DeliveryPlanned,
		}}
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, delivs)
		require.NoError(t, err)

		eng := &strictPauseEngine{seedingFakeEngine: newSeedingFakeEngine()}
		eng.register(hash, LiveProgress{EngineState: "paused", Finished: true})

		got, err := CommitJob(ctx, job.ID, CommitDeps{
			Store:             st,
			Engine:            eng,
			VolumeSpace:       generousSpace,
			SeedAfterDownload: func() bool { return true },
			IsSuspended:       func() bool { return false },
		})
		require.NoError(t, err)
		assert.Equal(t, PhaseDone, got.Phase)
		assert.True(t, got.Seeding)
		assert.Equal(t, 0, eng.pauseCalls, "committing retry must skip Pause when engine reports paused")
		assert.Equal(t, 1, eng.startCalls)
	}
}

func TestV2DownloadAdapterPauseAndStartIdempotentOn400(t *testing.T) {
	ctx := context.Background()
	const hash = "abababababababababababababababababababab"

	var (
		actionStatus int
		statsStatus  int
		engineState  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/torrents/5/pause", "/download/torrents/5/start":
			w.WriteHeader(actionStatus)
			if actionStatus == http.StatusOK {
				_, _ = w.Write([]byte(`{}`))
			} else {
				_, _ = w.Write([]byte(`{"code":"ERR_BAD_REQUEST","error":"bad request"}`))
			}
		case "/download/torrents/5/stats/v1":
			w.WriteHeader(statsStatus)
			if statsStatus == http.StatusOK {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": engineState,
				})
			} else {
				_, _ = w.Write([]byte(`{"code":"ERR_NOT_FOUND","error":"not found"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := rqbit.NewV2Client("inst", "tok")
	adapter := NewV2DownloadAdapter(func(context.Context) (string, *rqbit.V2Client, error) {
		return srv.URL, c, nil
	})

	// Pause: 400 + Stats=="paused" -> idempotent nil.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "paused"
	require.NoError(t, adapter.Pause(ctx, 5, hash, 1))

	// Pause: 400 + Stats=="error" -> returns 400.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "error"
	var apiErr *rqbit.V2APIStatusError
	err := adapter.Pause(ctx, 5, hash, 1)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)

	// Pause: 400 + Stats=="live" -> returns 400.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "live"
	err = adapter.Pause(ctx, 5, hash, 1)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)

	// Pause: 400 + Stats 404 -> returns 400.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusNotFound, ""
	err = adapter.Pause(ctx, 5, hash, 1)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)

	// Start: 400 + Stats=="live" -> idempotent nil.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "live"
	require.NoError(t, adapter.Start(ctx, 5, hash, 1))

	// Start: 400 + Stats=="initializing" -> idempotent nil.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "initializing"
	require.NoError(t, adapter.Start(ctx, 5, hash, 1))

	// Start: 400 + Stats=="paused" -> returns 400.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "paused"
	err = adapter.Start(ctx, 5, hash, 1)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)

	// Start: 400 + Stats=="error" -> returns 400.
	actionStatus, statsStatus, engineState = http.StatusBadRequest, http.StatusOK, "error"
	err = adapter.Start(ctx, 5, hash, 1)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
}
