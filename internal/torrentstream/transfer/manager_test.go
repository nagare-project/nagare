package transfer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

type fakeLegacy struct {
	mu      sync.Mutex
	items   []torrentstream.DownloadView
	removed []string
}

func (f *fakeLegacy) Add(_ context.Context, req torrentstream.DownloadRequest) (torrentstream.DownloadView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := torrentstream.DownloadView{Download: torrentstream.DownloadView{}.Download}
	v.ID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	v.Title = req.Title
	v.State = "downloading"
	f.items = append(f.items, v)
	return v, nil
}
func (f *fakeLegacy) List() []torrentstream.DownloadView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]torrentstream.DownloadView(nil), f.items...)
}
func (f *fakeLegacy) Remove(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return true, nil
}
func (f *fakeLegacy) Resume()      {}
func (f *fakeLegacy) Close() error { return nil }

type fakeEngine struct {
	mu          sync.Mutex
	addCalls    atomic.Int32
	listCalls   atomic.Int32
	pauseCalls  atomic.Int32
	startCalls  atomic.Int32
	forgetCalls atomic.Int32
	files       []EngineFile
	infohash    string
}

func (e *fakeEngine) ListOnly(_ context.Context, _ []byte, _ bool) (*EngineAddResult, error) {
	e.listCalls.Add(1)
	return &EngineAddResult{InfoHash: e.infohash, Name: "Pack", Files: e.files}, nil
}
func (e *fakeEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, paused bool, _ string) (*EngineAddResult, error) {
	e.addCalls.Add(1)
	return &EngineAddResult{EngineID: 1, InfoHash: e.infohash, Name: "Pack", Files: e.files, Paused: paused}, nil
}
func (e *fakeEngine) Pause(_ context.Context, _ int, _ string, _ uint64) error {
	e.pauseCalls.Add(1)
	return nil
}
func (e *fakeEngine) Start(_ context.Context, _ int, _ string, _ uint64) error {
	e.startCalls.Add(1)
	return nil
}
func (e *fakeEngine) UpdateOnlyFiles(_ context.Context, _ int, _ []int, _ string, _ uint64) error {
	return nil
}
func (e *fakeEngine) Forget(_ context.Context, _ int, _ string, _ uint64) error {
	e.forgetCalls.Add(1)
	return nil
}
func (e *fakeEngine) Exists(_ context.Context, _ string) (int, bool, error) { return 1, true, nil }
func (e *fakeEngine) Stats(_ context.Context, _ int) (LiveProgress, bool, error) {
	return LiveProgress{}, true, nil
}

func TestManagerConcurrentAddSameHashCreatesSingleJob(t *testing.T) {
	const hash = "4444444444444444444444444444444444444444"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &fakeEngine{
		infohash: hash,
		files:    []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 4096}},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Legacy:          &fakeLegacy{},
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	var wg sync.WaitGroup
	errsCh := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, addErr := mgr.Add(context.Background(), torrentstream.DownloadRequest{
				Magnet: "magnet:?xt=urn:btih:" + hash,
				Title:  "Show",
			})
			errsCh <- addErr
		}()
	}
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		require.NoError(t, err)
	}

	assert.Equal(t, int32(1), eng.addCalls.Load(), "only one engine writer may be created")
	jobs, err := st.ListJobs(context.Background())
	require.NoError(t, err)
	assert.Len(t, jobs, 1)
}

func TestManagerPauseSuspendResumeAndDoneDeletePreservesFiles(t *testing.T) {
	const hash = "5555555555555555555555555555555555555555"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &fakeEngine{
		infohash: hash,
		files:    []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 4096}},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Legacy:          &fakeLegacy{},
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	v, err := mgr.Add(ctx, torrentstream.DownloadRequest{
		Magnet: "magnet:?xt=urn:btih:" + hash,
		Title:  "Show",
	})
	require.NoError(t, err)
	assert.Equal(t, PhaseDownloading, v.Phase)

	// User pause writes wanted='pause' so Resume() MUST NOT resurrect it.
	paused, err := mgr.PauseJob(ctx, hash)
	require.NoError(t, err)
	assert.Equal(t, PhasePaused, paused.Phase)
	assert.False(t, paused.Active())
	active, count, _ := mgr.ActiveSummary()
	assert.False(t, active)
	assert.Zero(t, count)

	mgr.Suspend()
	mgr.Resume()
	assert.Equal(t, int32(0), eng.startCalls.Load(), "user-paused job must not auto-resume")

	// Done delete removes only DB row and leaves published user files intact.
	dlDir := filepath.Join(tmp, "downloads")
	require.NoError(t, os.MkdirAll(dlDir, 0o700))
	published := filepath.Join(dlDir, "ep1.mkv")
	require.NoError(t, os.WriteFile(published, []byte("keep-me"), 0o600))

	j, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)
	comm, err := st.BeginCommit(ctx, j.ID, j.Generation, map[int]string{0: "abcd"}, []Delivery{
		{FileIdx: 0, TargetRef: published, PublishedRef: published, Step: DeliveryPublished},
	})
	require.NoError(t, err)
	// Removing a committing job must fail with 409 conflict.
	_, remErr := mgr.Remove(hash)
	assert.True(t, ErrConflictStatus(remErr))

	_, err = st.MarkDone(ctx, comm.ID, comm.Generation)
	require.NoError(t, err)
	ok, err = mgr.Remove(hash)
	require.NoError(t, err)
	assert.True(t, ok)
	got, readErr := os.ReadFile(published)
	require.NoError(t, readErr)
	assert.Equal(t, "keep-me", string(got))
}

func TestManagerQuarantineRestartBackfillAndHTTPStatuses(t *testing.T) {
	const hash = "6666666666666666666666666666666666666666"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	_, err = st.CreateJob(ctx, Job{
		InfoHash:   hash,
		SourceKind: "magnet",
		SourceRef:  "magnet:?xt=urn:btih:" + hash,
		Title:      "Shared",
		Root:       filepath.Join(tmp, "downloads"),
		Staging:    filepath.Join(tmp, "rqbit-v2", "jobs", "j1", "payload"),
		Wanted:     WantedRun,
		Phase:      PhaseQueued,
	}, []JobFile{{FileIdx: 0, RelativePath: "ep1.mkv", ByteLength: 1024, Selected: true}})
	require.NoError(t, err)

	legacyView := torrentstream.DownloadView{}
	legacyView.ID = hash
	legacyView.State = "downloading"
	leg := &fakeLegacy{items: []torrentstream.DownloadView{legacyView}}
	eng := &fakeEngine{infohash: hash, files: []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 1024}}}

	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Legacy:          leg,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// Every mutating operation on a quarantined hash must fail with 409 conflict.
	for _, opErr := range []error{
		func() error { _, e := mgr.PauseJob(ctx, hash); return e }(),
		func() error { _, e := mgr.ResumeJob(ctx, hash); return e }(),
		func() error { _, e := mgr.UpdateSelection(ctx, hash, 0, []int{0}); return e }(),
		func() error { _, e := mgr.Remove(hash); return e }(),
	} {
		require.Error(t, opErr)
		assert.True(t, ErrConflictStatus(opErr))
		rec := httptest.NewRecorder()
		api.WriteErr(rec, opErr)
		assert.Equal(t, http.StatusConflict, rec.Code)
	}

	// Missing job maps to 404.
	_, missErr := mgr.PauseJob(ctx, "0000000000000000000000000000000000000000")
	rec := httptest.NewRecorder()
	api.WriteErr(rec, missErr)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Resume must skip quarantined hash.
	mgr.Resume()
	assert.Equal(t, int32(0), eng.startCalls.Load())

	// After legacy removes the conflict, a brand-new Manager (empty engineIDByJob)
	// must backfill engineID via Exists() and start the queued job in FIFO order.
	leg.mu.Lock()
	leg.items = nil
	leg.mu.Unlock()
	mgr.Resume()
	require.Eventually(t, func() bool {
		return eng.startCalls.Load() == 1
	}, 2*time.Second, 10*time.Millisecond)
}

type blockingAddEngine struct {
	fakeEngine
	entered chan struct{}
	release chan struct{}
}

func (e *blockingAddEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, paused bool, _ string) (*EngineAddResult, error) {
	if e.addCalls.Add(1) == 1 {
		close(e.entered)
		<-e.release
	}
	return &EngineAddResult{EngineID: int(e.addCalls.Load()), InfoHash: e.infohash, Name: "Pack", Files: e.files, Paused: paused}, nil
}

func TestManagerInFlightAddCapPreventsOvershoot(t *testing.T) {
	const hashA = "7777777777777777777777777777777777777777"
	const hashB = "8888888888888888888888888888888888888888"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &blockingAddEngine{
		fakeEngine: fakeEngine{files: []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 1024}}},
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   1,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	doneA := make(chan error, 1)
	go func() {
		_, e := mgr.Add(context.Background(), torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hashA, Title: "A"})
		doneA <- e
	}()
	<-eng.entered

	// While A is inside Engine.Add holding the single slot, B must be queued without calling Engine.Add.
	viewB, err := mgr.Add(context.Background(), torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hashB, Title: "B"})
	require.NoError(t, err)
	assert.Equal(t, PhaseQueued, viewB.Phase)
	assert.Equal(t, int32(1), eng.addCalls.Load())

	close(eng.release)
	require.NoError(t, <-doneA)
}

func TestSafeRemoveOwnedStagingDirRejectsEscapeAndSymlink(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	outside := filepath.Join(tmp, "outside")
	require.NoError(t, os.MkdirAll(outside, 0o700))
	sentinel := filepath.Join(outside, "keep.txt")
	require.NoError(t, os.WriteFile(sentinel, []byte("safe"), 0o600))

	mgr, err := NewManager(ManagerOptions{Store: st, Root: func() string { return filepath.Join(tmp, "downloads") }})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// Unexpected staging path outside <base>/<id>/payload must be rejected.
	err = mgr.safeRemoveOwnedStagingDir(Job{
		ID:      "job-1",
		Staging: filepath.Join(outside, "payload"),
		Root:    filepath.Join(tmp, "downloads"),
	})
	require.Error(t, err)
	_, statErr := os.Stat(sentinel)
	require.NoError(t, statErr)

	// Symlink job directory must be rejected.
	base := mgr.stagingBaseDir()
	require.NoError(t, os.MkdirAll(base, 0o700))
	linkDir := filepath.Join(base, "job-link")
	require.NoError(t, os.Symlink(outside, linkDir))
	err = mgr.safeRemoveOwnedStagingDir(Job{
		ID:      "job-link",
		Staging: filepath.Join(linkDir, "payload"),
		Root:    filepath.Join(tmp, "downloads"),
	})
	require.Error(t, err)
	_, statErr = os.Stat(sentinel)
	require.NoError(t, statErr)
}

func TestV2DownloadAdapterDecodeRequiresID(t *testing.T) {
	a := NewV2DownloadAdapter(nil)
	_, err := a.decodeAddResult(json.RawMessage(`{"details":{"info_hash":"abcd","name":"x","files":[]}}`), true)
	require.Error(t, err)

	res, err := a.decodeAddResult(json.RawMessage(`{"details":{"info_hash":"abcd","name":"x","files":[]}}`), false)
	require.NoError(t, err)
	assert.Equal(t, "abcd", res.InfoHash)
}

type pollAutoCommitFakeEngine struct {
	mu       sync.Mutex
	nextID   int
	idByHash map[string]int
	addedJob map[string]string
	stats    map[int]LiveProgress
	files    []EngineFile
	forgets  int
	pauses   int
}

func (e *pollAutoCommitFakeEngine) ListOnly(_ context.Context, body []byte, _ bool) (*EngineAddResult, error) {
	_, ih, _, _, err := torrentstream.SanitizeMagnetURI(string(body))
	if err != nil {
		return nil, err
	}
	return &EngineAddResult{InfoHash: strings.ToLower(ih), Name: "Show", Files: e.files}, nil
}

func (e *pollAutoCommitFakeEngine) Add(_ context.Context, body []byte, _ bool, _ []int, paused bool, jobID string) (*EngineAddResult, error) {
	_, ih, _, _, err := torrentstream.SanitizeMagnetURI(string(body))
	if err != nil {
		return nil, err
	}
	ih = strings.ToLower(ih)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.nextID++
	id := e.nextID
	if e.idByHash == nil {
		e.idByHash = map[string]int{}
		e.addedJob = map[string]string{}
	}
	e.idByHash[ih] = id
	e.addedJob[jobID] = ih
	return &EngineAddResult{EngineID: id, InfoHash: ih, Name: "Show", Files: e.files, Paused: paused}, nil
}

func (e *pollAutoCommitFakeEngine) Pause(_ context.Context, _ int, _ string, _ uint64) error {
	e.mu.Lock()
	e.pauses++
	e.mu.Unlock()
	return nil
}

func (e *pollAutoCommitFakeEngine) Start(_ context.Context, _ int, _ string, _ uint64) error {
	return nil
}

func (e *pollAutoCommitFakeEngine) UpdateOnlyFiles(_ context.Context, _ int, _ []int, _ string, _ uint64) error {
	return nil
}

func (e *pollAutoCommitFakeEngine) Forget(_ context.Context, _ int, expectedHash string, _ uint64) error {
	e.mu.Lock()
	e.forgets++
	delete(e.idByHash, strings.ToLower(expectedHash))
	e.mu.Unlock()
	return nil
}

func (e *pollAutoCommitFakeEngine) Exists(_ context.Context, infohash string) (int, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok := e.idByHash[strings.ToLower(infohash)]
	return id, ok, nil
}

func (e *pollAutoCommitFakeEngine) Stats(_ context.Context, engineID int) (LiveProgress, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	lp, ok := e.stats[engineID]
	return lp, ok, nil
}

func TestManagerPollAutoCommitsAndAdvancesQueueWithoutResumingPaused(t *testing.T) {
	const (
		hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		hashC = "cccccccccccccccccccccccccccccccccccccccc"
	)
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "downloads")
	stagingBase := filepath.Join(tmp, "rqbit-v2", "jobs")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(stagingBase, 0o700))

	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	payload := []byte("real-episode-bytes")
	eng := &pollAutoCommitFakeEngine{
		files: []EngineFile{{Index: 0, Path: "ep1.mkv", Length: int64(len(payload))}},
		stats: map[int]LiveProgress{},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return rootDir },
		StagingBaseDir:  stagingBase,
		VolumeSpace:     generousSpace,
		EnableNewV2Adds: true,
		MaxConcurrent:   1,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hashA})
	require.NoError(t, err)
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hashB})
	require.NoError(t, err)
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hashC})
	require.NoError(t, err)
	_, err = mgr.PauseJob(ctx, hashC)
	require.NoError(t, err)

	jobA, ok, err := st.GetJobByInfoHash(ctx, hashA)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, os.MkdirAll(jobA.Staging, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(jobA.Staging, "ep1.mkv"), payload, 0o600))

	eng.mu.Lock()
	engA := eng.idByHash[hashA]
	eng.stats[engA] = LiveProgress{BytesDone: int64(len(payload)), TotalBytes: int64(len(payload)), Finished: true}
	eng.mu.Unlock()

	mgr.Resume()

	require.Eventually(t, func() bool {
		a, okA, _ := st.GetJobByInfoHash(ctx, hashA)
		b, okB, _ := st.GetJobByInfoHash(ctx, hashB)
		return okA && a.Phase == PhaseDone && okB && b.Phase == PhaseDownloading
	}, 3*time.Second, 20*time.Millisecond)

	// Paused job C must remain paused and never registered in engine.
	c, okC, err := st.GetJobByInfoHash(ctx, hashC)
	require.NoError(t, err)
	require.True(t, okC)
	assert.Equal(t, WantedPause, c.Wanted)
	assert.Equal(t, PhasePaused, c.Phase)
	eng.mu.Lock()
	_, cExists := eng.idByHash[hashC]
	_, bAdded := eng.addedJob[mustGetJobID(t, st, hashB)]
	eng.mu.Unlock()
	assert.False(t, cExists, "paused job C must never start")
	assert.True(t, bAdded, "queued job B must be registered with its own jobID")

	published, err := os.ReadFile(filepath.Join(rootDir, "ep1.mkv", "ep1.mkv"))
	require.NoError(t, err)
	assert.Equal(t, payload, published)
}

func mustGetJobID(t *testing.T, st *Store, hash string) string {
	t.Helper()
	j, ok, err := st.GetJobByInfoHash(context.Background(), hash)
	require.NoError(t, err)
	require.True(t, ok)
	return j.ID
}

func TestManagerResumeRecoversCheckingJobAndResetEngineCache(t *testing.T) {
	const hash = "dddddddddddddddddddddddddddddddddddddddd"
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "downloads")
	stagingBase := filepath.Join(tmp, "rqbit-v2", "jobs")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(stagingBase, 0o700))

	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	payload := []byte("checking-resume-bytes")
	eng := &pollAutoCommitFakeEngine{
		files: []EngineFile{{Index: 0, Path: "check.mkv", Length: int64(len(payload))}},
		stats: map[int]LiveProgress{},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return rootDir },
		StagingBaseDir:  stagingBase,
		VolumeSpace:     generousSpace,
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
	require.NoError(t, err)
	job, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, os.MkdirAll(job.Staging, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(job.Staging, "check.mkv"), payload, 0o600))

	// Simulate post-reconcile missing-engine state (PhaseChecking + emptied engine).
	_, err = st.TransitionJob(ctx, job.ID, job.Generation, WantedRun, PhaseChecking, "", true)
	require.NoError(t, err)
	eng.mu.Lock()
	delete(eng.idByHash, hash)
	eng.mu.Unlock()
	mgr.ResetEngineCache()
	mgr.mu.Lock()
	assert.Empty(t, mgr.engineIDByJob)
	mgr.mu.Unlock()

	mgr.Resume()
	require.Eventually(t, func() bool {
		cur, okCur, _ := st.GetJobByInfoHash(ctx, hash)
		return okCur && cur.Phase == PhaseDownloading
	}, 2*time.Second, 15*time.Millisecond)

	eng.mu.Lock()
	engID := eng.idByHash[hash]
	eng.stats[engID] = LiveProgress{BytesDone: int64(len(payload)), TotalBytes: int64(len(payload)), Finished: true}
	eng.mu.Unlock()

	require.Eventually(t, func() bool {
		cur, okCur, _ := st.GetJobByInfoHash(ctx, hash)
		return okCur && cur.Phase == PhaseDone
	}, 3*time.Second, 20*time.Millisecond)
	published, err := os.ReadFile(filepath.Join(rootDir, "check.mkv", "check.mkv"))
	require.NoError(t, err)
	assert.Equal(t, payload, published)
}

type staleStatsEngine struct {
	pollAutoCommitFakeEngine
	entered chan struct{}
	release chan struct{}
}

func (e *staleStatsEngine) Stats(_ context.Context, _ int) (LiveProgress, bool, error) {
	select {
	case <-e.entered:
	default:
		close(e.entered)
	}
	<-e.release
	return LiveProgress{BytesDone: 100, TotalBytes: 200, DownRate: 999999, Peers: 5}, true, nil
}

func TestManagerPollJobIgnoresStaleStatsAfterPause(t *testing.T) {
	const hash = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &staleStatsEngine{
		pollAutoCommitFakeEngine: pollAutoCommitFakeEngine{
			files: []EngineFile{{Index: 0, Path: "ep.mkv", Length: 200}},
			stats: map[int]LiveProgress{},
		},
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
	require.NoError(t, err)
	j, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)

	done := make(chan error, 1)
	go func() {
		done <- mgr.pollJob(ctx, j)
	}()
	<-eng.entered

	// Pause while Stats HTTP call is in flight.
	_, err = mgr.PauseJob(ctx, hash)
	require.NoError(t, err)
	close(eng.release)
	require.NoError(t, <-done)

	lp := mgr.liveSnapshot(j.ID)
	assert.Zero(t, lp.DownRate, "stale in-flight stats must not overwrite paused zero rate")
	assert.Zero(t, lp.Peers)
}

func TestManagerRequeueIfMissingSkipsRegisteredOrInFlightStart(t *testing.T) {
	const hash = "ffffffffffffffffffffffffffffffffffffffff"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &pollAutoCommitFakeEngine{
		files: []EngineFile{{Index: 0, Path: "ep.mkv", Length: 200}},
		stats: map[int]LiveProgress{},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		PollInterval:    20 * time.Millisecond,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
	require.NoError(t, err)
	j, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)

	// Already cached engineIDByJob must prevent requeueIfMissing from reverting to queued.
	mgr.requeueIfMissing(ctx, j)
	cur, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, PhaseDownloading, cur.Phase)

	// In-flight start reservation must also prevent requeueIfMissing.
	mgr.mu.Lock()
	delete(mgr.engineIDByJob, j.ID)
	mgr.mu.Unlock()
	require.True(t, mgr.poller.TryAcquire("start:"+j.ID))
	mgr.requeueIfMissing(ctx, j)
	mgr.poller.Release("start:"+j.ID, nil)
	cur, ok, err = st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, PhaseDownloading, cur.Phase)
}

type captureAddEngine struct {
	mu           sync.Mutex
	infohash     string
	files        []EngineFile
	listIsMagnet []bool
	listBodies   [][]byte
	addIsMagnet  []bool
	addBodies    [][]byte
}

func (e *captureAddEngine) ListOnly(_ context.Context, body []byte, isMagnet bool) (*EngineAddResult, error) {
	e.mu.Lock()
	e.listIsMagnet = append(e.listIsMagnet, isMagnet)
	e.listBodies = append(e.listBodies, append([]byte(nil), body...))
	e.mu.Unlock()
	return &EngineAddResult{InfoHash: e.infohash, Name: "BinaryTorrent", Files: e.files}, nil
}

func (e *captureAddEngine) Add(_ context.Context, body []byte, isMagnet bool, _ []int, paused bool, _ string) (*EngineAddResult, error) {
	e.mu.Lock()
	e.addIsMagnet = append(e.addIsMagnet, isMagnet)
	e.addBodies = append(e.addBodies, append([]byte(nil), body...))
	id := len(e.addBodies)
	e.mu.Unlock()
	return &EngineAddResult{EngineID: id, InfoHash: e.infohash, Name: "BinaryTorrent", Files: e.files, Paused: paused}, nil
}

func (e *captureAddEngine) Pause(context.Context, int, string, uint64) error { return nil }
func (e *captureAddEngine) Start(context.Context, int, string, uint64) error { return nil }
func (e *captureAddEngine) UpdateOnlyFiles(context.Context, int, []int, string, uint64) error {
	return nil
}
func (e *captureAddEngine) Forget(context.Context, int, string, uint64) error { return nil }
func (e *captureAddEngine) Exists(context.Context, string) (int, bool, error) { return 0, false, nil }
func (e *captureAddEngine) Stats(context.Context, int) (LiveProgress, bool, error) {
	return LiveProgress{}, false, nil
}

func TestManagerAddTorrentURLPersistsBase64AndRestoresExactBytes(t *testing.T) {
	info := metainfo.Info{
		Name:        "BinaryPack",
		PieceLength: 16384,
		Length:      2048,
		Pieces:      []byte{0x00, 0xff, 0xfe, 0x80, 0x00, 0xc0, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e},
	}
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := metainfo.MetaInfo{
		Announce:  "http://tracker.example.test/announce",
		InfoBytes: infoBytes,
	}
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))
	rawTorrent := buf.Bytes()
	wantHash := strings.ToLower(mi.HashInfoBytes().HexString())

	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &captureAddEngine{
		infohash: wantHash,
		files:    []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 2048}},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		FetchTorrent: func(_ context.Context, rawURL string) (string, []byte, string, error) {
			assert.Equal(t, "https://example.com/test.torrent", rawURL)
			return wantHash, rawTorrent, "BinaryPack", nil
		},
	})
	require.NoError(t, err)

	ctx := context.Background()
	view, err := mgr.Add(ctx, torrentstream.DownloadRequest{
		TorrentURL: "https://example.com/test.torrent",
	})
	require.NoError(t, err)
	assert.Equal(t, wantHash, view.ID)
	assert.Equal(t, "BinaryPack", view.Title)

	eng.mu.Lock()
	require.Len(t, eng.listIsMagnet, 1)
	assert.False(t, eng.listIsMagnet[0])
	assert.Equal(t, rawTorrent, eng.listBodies[0])
	require.Len(t, eng.addIsMagnet, 1)
	assert.False(t, eng.addIsMagnet[0])
	assert.Equal(t, rawTorrent, eng.addBodies[0])
	eng.mu.Unlock()

	stored, ok, err := st.GetJobByInfoHash(ctx, wantHash)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "torrent_b64", stored.SourceKind)
	assert.Equal(t, base64.StdEncoding.EncodeToString(rawTorrent), stored.SourceRef)
	require.True(t, mgr.hasValidSourceRef(stored))

	_, err = mgr.PauseJob(ctx, wantHash)
	require.NoError(t, err)
	require.NoError(t, mgr.Close())

	// Simulate process restart by reopening SQLite from disk with an empty engine.
	stAfter, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = stAfter.Close() }()
	engAfter := &captureAddEngine{
		infohash: wantHash,
		files:    []EngineFile{{Index: 0, Path: "ep1.mkv", Length: 2048}},
	}
	mgrAfter, err := NewManager(ManagerOptions{
		Store:           stAfter,
		Engine:          engAfter,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)
	defer func() { _ = mgrAfter.Close() }()

	_, err = mgrAfter.ResumeJob(ctx, wantHash)
	require.NoError(t, err)

	engAfter.mu.Lock()
	require.Len(t, engAfter.addIsMagnet, 1)
	assert.False(t, engAfter.addIsMagnet[0])
	assert.Equal(t, rawTorrent, engAfter.addBodies[0])
	engAfter.mu.Unlock()
}

func TestManagerAddMagnetTrackersAndSourceValidation(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	eng := &captureAddEngine{
		infohash: hash,
		files:    []EngineFile{{Index: 0, Path: "ep.mkv", Length: 100}},
	}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
		Trackers: func() []string {
			return []string{"udp://extra.example.test:1337/announce", "udp://dup.example.test:6969/announce"}
		},
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{})
	require.Error(t, err)
	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{
		Magnet:     "magnet:?xt=urn:btih:" + hash,
		TorrentURL: "https://example.com/a.torrent",
	})
	require.Error(t, err)

	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{
		Magnet: "magnet:?xt=urn:btih:" + hash + "&tr=udp%3A%2F%2Fdup.example.test%3A6969%2Fannounce",
	})
	require.NoError(t, err)

	eng.mu.Lock()
	require.Len(t, eng.addIsMagnet, 1)
	assert.True(t, eng.addIsMagnet[0])
	addedMagnet := string(eng.addBodies[0])
	eng.mu.Unlock()

	u, err := url.Parse(addedMagnet)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"udp://dup.example.test:6969/announce",
		"udp://extra.example.test:1337/announce",
	}, u.Query()["tr"])

	// decodeJobSource edge cases.
	_, _, err = decodeJobSource(Job{SourceKind: "torrent_b64", SourceRef: "!!!not-base64!!!"})
	require.ErrorIs(t, err, errCorruptJobSource)
	_, _, err = decodeJobSource(Job{SourceKind: "torrent_b64", SourceRef: ""})
	require.ErrorIs(t, err, errCorruptJobSource)
	oversized := strings.Repeat("A", (maxPersistedTorrentBytes/3+10)*4)
	_, _, err = decodeJobSource(Job{SourceKind: "torrent_b64", SourceRef: oversized})
	require.ErrorIs(t, err, errCorruptJobSource)
	b, isMag, err := decodeJobSource(Job{SourceKind: "torrent", SourceRef: "legacy-raw"})
	require.NoError(t, err)
	assert.False(t, isMag)
	assert.Equal(t, []byte("legacy-raw"), b)
	_, _, err = decodeJobSource(Job{SourceKind: "unknown", SourceRef: "abc"})
	require.ErrorIs(t, err, errCorruptJobSource)
}

type preloadedFakeLegacy struct {
	fakeLegacy
	withMetaCalls int
	gotHash       string
	gotBytes      []byte
}

func (f *preloadedFakeLegacy) AddWithMeta(_ context.Context, req torrentstream.DownloadRequest, infoHash string, rawTorrent []byte) (torrentstream.DownloadView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withMetaCalls++
	f.gotHash = infoHash
	f.gotBytes = append([]byte(nil), rawTorrent...)
	var v torrentstream.DownloadView
	v.ID = infoHash
	v.Title = req.Title
	v.State = "downloading"
	f.items = append(f.items, v)
	return v, nil
}

func TestManagerAddTorrentURLClosedStoreErrCorruptAndPreloadedRollback(t *testing.T) {
	const hash = "1122334455667788990011223344556677889900"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var fetchCalls atomic.Int32
	mgrErr, err := NewManager(ManagerOptions{
		StoreErr: assert.AnError,
		FetchTorrent: func(_ context.Context, _ string) (string, []byte, string, error) {
			fetchCalls.Add(1)
			return hash, []byte("x"), "x", nil
		},
	})
	require.NoError(t, err)
	_, err = mgrErr.Add(context.Background(), torrentstream.DownloadRequest{TorrentURL: "https://example.com/a.torrent"})
	require.Error(t, err)
	assert.Zero(t, fetchCalls.Load())
	require.NoError(t, mgrErr.Close())

	// Corrupt persisted torrent_b64 must transition to PhaseFailed (not spin in queued).
	ctx := context.Background()
	_, err = st.CreateJob(ctx, Job{
		ID:              "corrupt-job-01",
		InfoHash:        hash,
		Generation:      1,
		Wanted:          WantedPause,
		Phase:           PhasePaused,
		SourceKind:      "torrent_b64",
		SourceRef:       "!!!bad!!!",
		Title:           "Corrupt",
		Root:            filepath.Join(tmp, "downloads"),
		Staging:         filepath.Join(tmp, "jobs", "corrupt-job-01", "payload"),
		DestinationKind: DestLocal,
	}, nil)
	require.NoError(t, err)
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          &captureAddEngine{infohash: hash},
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()
	_, err = mgr.ResumeJob(ctx, hash)
	require.Error(t, err)
	gotCorrupt, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, PhaseFailed, gotCorrupt.Phase)
	assert.Equal(t, errCodeSourceCorrupt, gotCorrupt.ErrorCode)
	assert.Equal(t, WantedPause, gotCorrupt.Wanted)

	// Read-only rollback mode delegates via AddWithMeta without double-fetching.
	legacy := &preloadedFakeLegacy{}
	roBytes := []byte("preloaded-bytes")
	const roHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mgrRO, err := NewManager(ManagerOptions{
		Legacy:          legacy,
		EnableNewV2Adds: false,
		FetchTorrent: func(_ context.Context, _ string) (string, []byte, string, error) {
			return roHash, roBytes, "Rollback", nil
		},
	})
	require.NoError(t, err)
	defer func() { _ = mgrRO.Close() }()
	v, err := mgrRO.Add(ctx, torrentstream.DownloadRequest{TorrentURL: "https://example.com/rb.torrent"})
	require.NoError(t, err)
	assert.Equal(t, roHash, v.ID)
	assert.Equal(t, 1, legacy.withMetaCalls)
	assert.Equal(t, roBytes, legacy.gotBytes)
}

type statefulFakeEngine struct {
	fakeEngine
	mu       sync.Mutex
	stats    LiveProgress
	exists   bool
	statsErr error
	pauseErr error
	startErr error
}

func (e *statefulFakeEngine) setStats(lp LiveProgress) {
	e.mu.Lock()
	e.stats = lp
	e.exists = true
	e.mu.Unlock()
}

func (e *statefulFakeEngine) Stats(_ context.Context, _ int) (LiveProgress, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.statsErr != nil {
		return LiveProgress{}, false, e.statsErr
	}
	return e.stats, e.exists, nil
}

func (e *statefulFakeEngine) Pause(_ context.Context, _ int, _ string, _ uint64) error {
	e.pauseCalls.Add(1)
	e.mu.Lock()
	err := e.pauseErr
	e.mu.Unlock()
	return err
}

func (e *statefulFakeEngine) Start(_ context.Context, _ int, _ string, _ uint64) error {
	e.startCalls.Add(1)
	e.mu.Lock()
	err := e.startErr
	e.mu.Unlock()
	return err
}

func TestManagerPollJobEngineStatesAndEMASmoothing(t *testing.T) {
	ctx := context.Background()

	t.Run("error state transitions to failed with ERR_ENGINE_ERROR and ERR_DISK_FULL preserving BytesDone", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			errMsg   string
			wantCode string
			hash     string
		}{
			{name: "generic engine error", errMsg: "storage read failure", wantCode: ErrCodeEngineError, hash: "1000000000000000000000000000000000000001"},
			{name: "disk full error", errMsg: "no space left on device", wantCode: ErrCodeDiskFull, hash: "1000000000000000000000000000000000000002"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tmp := t.TempDir()
				st, err := OpenStore(tmp, false)
				require.NoError(t, err)
				defer func() { _ = st.Close() }()

				eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: tc.hash}}
				mgr, err := NewManager(ManagerOptions{
					Store:           st,
					Engine:          eng,
					Root:            func() string { return filepath.Join(tmp, "downloads") },
					EnableNewV2Adds: true,
					MaxConcurrent:   2,
				})
				require.NoError(t, err)
				defer func() { _ = mgr.Close() }()

				_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + tc.hash})
				require.NoError(t, err)
				j, ok, err := st.GetJobByInfoHash(ctx, tc.hash)
				require.NoError(t, err)
				require.True(t, ok)

				eng.setStats(LiveProgress{EngineState: "live", BytesDone: 4096, TotalBytes: 8192, DownRate: 20480, Peers: 3, Seeders: 2})
				require.NoError(t, mgr.pollJob(ctx, j))

				eng.setStats(LiveProgress{EngineState: "error", BytesDone: 0, TotalBytes: 8192, DownRate: 9999, Peers: 4, Seeders: 1, Error: tc.errMsg})
				require.NoError(t, mgr.pollJob(ctx, j))

				got, ok, err := st.GetJob(ctx, j.ID)
				require.NoError(t, err)
				require.True(t, ok)
				assert.Equal(t, WantedPause, got.Wanted)
				assert.Equal(t, PhaseFailed, got.Phase)
				assert.Equal(t, tc.wantCode, got.ErrorCode)

				lp := mgr.liveSnapshot(j.ID)
				assert.Equal(t, int64(4096), lp.BytesDone)
				assert.Zero(t, lp.DownRate)
				assert.Zero(t, lp.Peers)
				assert.Zero(t, lp.Seeders)
				assert.Zero(t, lp.zeroRateStreak)
				assert.Empty(t, lp.Error, "raw engine error must never be exposed in live snapshot")
			})
		}
	})

	t.Run("initializing state preserves BytesDone and never triggers ERR_NO_PEERS", func(t *testing.T) {
		const hash = "2000000000000000000000000000000000000001"
		tmp := t.TempDir()
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
		mgr, err := NewManager(ManagerOptions{
			Store:           st,
			Engine:          eng,
			Root:            func() string { return filepath.Join(tmp, "downloads") },
			EnableNewV2Adds: true,
			MaxConcurrent:   2,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		now := time.Now()
		mgr.Diagnostics().now = func() time.Time { return now }

		_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
		require.NoError(t, err)
		j, ok, err := st.GetJobByInfoHash(ctx, hash)
		require.NoError(t, err)
		require.True(t, ok)

		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 2048, TotalBytes: 8192, DownRate: 10000})
		require.NoError(t, mgr.pollJob(ctx, j))

		eng.setStats(LiveProgress{EngineState: "initializing", BytesDone: 0, TotalBytes: 8192, DownRate: 5000, Finished: true})
		require.NoError(t, mgr.pollJob(ctx, j))
		now = now.Add(StallNoPeersAfter + 10*time.Second)
		require.NoError(t, mgr.pollJob(ctx, j))

		lp := mgr.liveSnapshot(j.ID)
		assert.Equal(t, int64(2048), lp.BytesDone)
		assert.Zero(t, lp.DownRate)
		assert.Zero(t, lp.zeroRateStreak)
		assert.Empty(t, lp.Error)

		got, ok, err := st.GetJob(ctx, j.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, PhaseDownloading, got.Phase)
		proj := ProjectJobView(got, lp, false)
		assert.Equal(t, PhaseChecking, proj.Phase, "ProjectJobView must project initializing as checking")
	})

	t.Run("paused engine while wanted=run auto-starts engine", func(t *testing.T) {
		const hash = "3000000000000000000000000000000000000001"
		tmp := t.TempDir()
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
		mgr, err := NewManager(ManagerOptions{
			Store:           st,
			Engine:          eng,
			Root:            func() string { return filepath.Join(tmp, "downloads") },
			EnableNewV2Adds: true,
			MaxConcurrent:   2,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
		require.NoError(t, err)
		j, ok, err := st.GetJobByInfoHash(ctx, hash)
		require.NoError(t, err)
		require.True(t, ok)

		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 1024, TotalBytes: 8192, DownRate: 8192})
		require.NoError(t, mgr.pollJob(ctx, j))

		eng.setStats(LiveProgress{EngineState: "paused", BytesDone: 0, TotalBytes: 8192, DownRate: 4096})
		require.NoError(t, mgr.pollJob(ctx, j))

		assert.Equal(t, int32(1), eng.startCalls.Load())
		lp := mgr.liveSnapshot(j.ID)
		assert.Equal(t, int64(1024), lp.BytesDone)
		assert.Zero(t, lp.DownRate)
		assert.Zero(t, lp.zeroRateStreak)
	})

	t.Run("rolling window smoothing dampens drops and zeroes on sustained zero or pause", func(t *testing.T) {
		const hash = "4000000000000000000000000000000000000001"
		tmp := t.TempDir()
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		now := time.Unix(1_700_000_000, 0)
		eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
		mgr, err := NewManager(ManagerOptions{
			Store:           st,
			Engine:          eng,
			Root:            func() string { return filepath.Join(tmp, "downloads") },
			EnableNewV2Adds: true,
			MaxConcurrent:   2,
		})
		require.NoError(t, err)
		mgr.nowFn = func() time.Time { return now }
		defer func() { _ = mgr.Close() }()

		_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
		require.NoError(t, err)
		j, ok, err := st.GetJobByInfoHash(ctx, hash)
		require.NoError(t, err)
		require.True(t, ok)

		// Initial sample seeds DownRate.
		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 1000, TotalBytes: 100000, DownRate: 10000})
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Equal(t, int64(10000), mgr.liveSnapshot(j.ID).DownRate)

		// Non-zero drop is averaged across the 8s window ((10000 + 2000)/2 = 6000).
		now = now.Add(2 * time.Second)
		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 0, TotalBytes: 100000, DownRate: 2000})
		require.NoError(t, mgr.pollJob(ctx, j))
		lp := mgr.liveSnapshot(j.ID)
		assert.Equal(t, int64(6000), lp.DownRate)
		assert.Equal(t, int64(1000), lp.BytesDone, "progress high-water mark preserved while not finished")

		// Zero ticks stay smoothed while within idle window, then drop to 0 once idle window completes.
		now = now.Add(2 * time.Second)
		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 1200, TotalBytes: 100000, DownRate: 0})
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Equal(t, int64(4000), mgr.liveSnapshot(j.ID).DownRate)

		now = now.Add(2 * time.Second)
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Equal(t, int64(3000), mgr.liveSnapshot(j.ID).DownRate)

		now = now.Add(2 * time.Second)
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Equal(t, int64(2400), mgr.liveSnapshot(j.ID).DownRate)

		// At t=10s, all samples in the trailing 6s idle window [4s, 10s] are zero with no byte progress -> 0.
		now = now.Add(2 * time.Second)
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Zero(t, mgr.liveSnapshot(j.ID).DownRate)

		// Pause zeroes immediately even from a high live rate and clears window history.
		now = now.Add(2 * time.Second)
		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 2000, TotalBytes: 100000, DownRate: 16000, Peers: 3, Seeders: 1})
		require.NoError(t, mgr.pollJob(ctx, j))
		paused, err := mgr.PauseJob(ctx, hash)
		require.NoError(t, err)
		assert.Zero(t, paused.DownRate)
		assert.Zero(t, paused.Peers)
		assert.Zero(t, paused.Seeders)
		assert.Empty(t, paused.Error)
		assert.Equal(t, int64(2000), paused.BytesDone)
	})
}

func TestManagerPauseResumeEngineDivergenceHardening(t *testing.T) {
	ctx := context.Background()

	t.Run("PauseJob rolls back SQLite on engine error unless engine is already paused", func(t *testing.T) {
		const hash = "5000000000000000000000000000000000000001"
		tmp := t.TempDir()
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
		mgr, err := NewManager(ManagerOptions{
			Store:           st,
			Engine:          eng,
			Root:            func() string { return filepath.Join(tmp, "downloads") },
			EnableNewV2Adds: true,
			MaxConcurrent:   2,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
		require.NoError(t, err)
		j, ok, err := st.GetJobByInfoHash(ctx, hash)
		require.NoError(t, err)
		require.True(t, ok)

		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 4096, TotalBytes: 16384, DownRate: 8192, Peers: 2, Seeders: 1})
		require.NoError(t, mgr.pollJob(ctx, j))

		// Engine still live when Pause fails -> rollback SQLite to downloading/run.
		eng.mu.Lock()
		eng.pauseErr = assert.AnError
		eng.mu.Unlock()
		_, err = mgr.PauseJob(ctx, hash)
		require.Error(t, err)

		got, ok, err := st.GetJob(ctx, j.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, WantedRun, got.Wanted)
		assert.Equal(t, PhaseDownloading, got.Phase)

		// Engine already paused when Pause returns error -> idempotent success.
		eng.setStats(LiveProgress{EngineState: "paused", BytesDone: 4096, TotalBytes: 16384})
		paused, err := mgr.PauseJob(ctx, hash)
		require.NoError(t, err)
		assert.Equal(t, PhasePaused, paused.Phase)
		assert.Equal(t, int64(4096), paused.BytesDone)
		assert.Equal(t, int64(16384), paused.Size)
		assert.Zero(t, paused.DownRate)
		assert.Zero(t, paused.Peers)
		assert.Zero(t, paused.Seeders)
	})

	t.Run("ResumeJob treats already-live engine as idempotent success and preserves BytesDone", func(t *testing.T) {
		const hash = "6000000000000000000000000000000000000001"
		tmp := t.TempDir()
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
		mgr, err := NewManager(ManagerOptions{
			Store:           st,
			Engine:          eng,
			Root:            func() string { return filepath.Join(tmp, "downloads") },
			EnableNewV2Adds: true,
			MaxConcurrent:   2,
		})
		require.NoError(t, err)
		defer func() { _ = mgr.Close() }()

		_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
		require.NoError(t, err)
		j, ok, err := st.GetJobByInfoHash(ctx, hash)
		require.NoError(t, err)
		require.True(t, ok)

		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 5120, TotalBytes: 20480, DownRate: 12000, Error: "stale err"})
		require.NoError(t, mgr.pollJob(ctx, j))
		assert.Empty(t, mgr.liveSnapshot(j.ID).Error, "raw engine error must be cleared after classification")
		_, err = mgr.PauseJob(ctx, hash)
		require.NoError(t, err)

		// Put a stale error back in live snapshot to verify ResumeJob clears it.
		mgr.mu.Lock()
		lp := mgr.live[j.ID]
		lp.DownRate = 999
		lp.zeroRateStreak = 2
		lp.Error = "old error"
		mgr.live[j.ID] = lp
		mgr.mu.Unlock()

		eng.mu.Lock()
		eng.startErr = assert.AnError
		eng.mu.Unlock()
		eng.setStats(LiveProgress{EngineState: "live", BytesDone: 5120, TotalBytes: 20480})

		resumed, err := mgr.ResumeJob(ctx, hash)
		require.NoError(t, err)
		assert.Equal(t, PhaseDownloading, resumed.Phase)
		assert.Equal(t, int64(5120), resumed.BytesDone)
		assert.Equal(t, int64(20480), resumed.Size)
		assert.Zero(t, resumed.DownRate)
		assert.Empty(t, resumed.Error)

		got, ok, err := st.GetJob(ctx, j.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, WantedRun, got.Wanted)
		assert.Equal(t, PhaseDownloading, got.Phase)
	})
}

func TestManagerPausedProgressPersistsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	const hash = "7000000000000000000000000000000000000001"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)

	eng := &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)

	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash})
	require.NoError(t, err)
	j, ok, err := st.GetJobByInfoHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, ok)

	eng.setStats(LiveProgress{EngineState: "live", BytesDone: 15_319_731, TotalBytes: 288_998_067, DownRate: 512_000})
	require.NoError(t, mgr.pollJob(ctx, j))
	_, err = mgr.PauseJob(ctx, hash)
	require.NoError(t, err)
	require.NoError(t, mgr.Close())

	// Reopen store and manager with an empty live map; List() must immediately show persisted progress.
	st2, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st2.Close() }()
	mgr2, err := NewManager(ManagerOptions{
		Store:           st2,
		Engine:          &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}},
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)
	defer func() { _ = mgr2.Close() }()

	views := mgr2.List()
	require.Len(t, views, 1)
	assert.Equal(t, PhasePaused, views[0].Phase)
	assert.Equal(t, int64(15_319_731), views[0].BytesDone)
	assert.Equal(t, int64(288_998_067), views[0].Size)
}

type failingExistsEngine struct {
	fakeEngine
	err error
}

func (e *failingExistsEngine) Exists(_ context.Context, _ string) (int, bool, error) {
	return 0, false, e.err
}

func TestManagerRemoveFailedJobCleansOwnedStagingEvenWhenEngineErrors(t *testing.T) {
	ctx := context.Background()
	const hash = "8000000000000000000000000000000000000001"
	tmp := t.TempDir()
	stagingBase := filepath.Join(tmp, "rqbit-v2", "jobs")
	jobStaging := filepath.Join(stagingBase, "job-failed-1", "payload")
	outsideFile := filepath.Join(tmp, "downloads", "keep.mkv")
	require.NoError(t, os.MkdirAll(jobStaging, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(jobStaging, "partial.mkv"), []byte("partial"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Dir(outsideFile), 0o700))
	require.NoError(t, os.WriteFile(outsideFile, []byte("keep"), 0o600))

	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	_, err = st.CreateJob(ctx, Job{
		ID:         "job-failed-1",
		InfoHash:   hash,
		Wanted:     WantedPause,
		Phase:      PhaseFailed,
		ErrorCode:  ErrCodeEngineError,
		SourceKind: "magnet",
		SourceRef:  "magnet:?xt=urn:btih:" + hash,
		Title:      "Failed Show",
		Root:       filepath.Join(tmp, "downloads"),
		Staging:    jobStaging,
	}, nil)
	require.NoError(t, err)

	eng := &failingExistsEngine{fakeEngine: fakeEngine{infohash: hash}, err: assert.AnError}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Engine:          eng,
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		StagingBaseDir:  stagingBase,
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	ok, err := mgr.Remove(hash)
	require.NoError(t, err)
	assert.True(t, ok)

	_, err = os.Stat(jobStaging)
	assert.True(t, os.IsNotExist(err), "failed job staging dir must be removed")
	_, err = os.Stat(outsideFile)
	assert.NoError(t, err, "files outside staging must remain untouched")
}

func TestManagerSmoothDownRateRollingWindowAndIdleZero(t *testing.T) {
	tmp := t.TempDir()
	mgr, err := NewManager(ManagerOptions{
		Root:          func() string { return tmp },
		MaxConcurrent: 2,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	t0 := time.Unix(1_700_000_000, 0)
	samples := []struct {
		offset time.Duration
		rate   int64
		bytes  int64
		want   int64
	}{
		{0 * time.Second, 800_000, 1_000_000, 800_000},
		{2 * time.Second, 0, 1_000_000, 400_000},
		{4 * time.Second, 400_000, 2_000_000, 400_000},
		{6 * time.Second, 0, 2_000_000, 300_000},
		{8 * time.Second, 600_000, 3_000_000, 360_000},
	}
	for _, s := range samples {
		got := mgr.smoothDownRate("job-1", t0.Add(s.offset), s.rate, s.bytes)
		assert.Equal(t, s.want, got, "at offset=%v", s.offset)
	}

	// Sustained zero rate with no byte progress for >= 6s must drop display rate to 0.
	_ = mgr.smoothDownRate("job-1", t0.Add(10*time.Second), 0, 3_000_000)
	_ = mgr.smoothDownRate("job-1", t0.Add(12*time.Second), 0, 3_000_000)
	_ = mgr.smoothDownRate("job-1", t0.Add(14*time.Second), 0, 3_000_000)
	gotIdle := mgr.smoothDownRate("job-1", t0.Add(16*time.Second), 0, 3_000_000)
	assert.Zero(t, gotIdle)

	// Resetting history clears prior samples cleanly.
	mgr.resetRateHistory("job-1")
	gotFresh := mgr.smoothDownRate("job-1", t0.Add(18*time.Second), 500_000, 3_500_000)
	assert.Equal(t, int64(500_000), gotFresh)
}

type suspendableFakeLegacy struct {
	fakeLegacy
	suspendCalls atomic.Int32
}

func (f *suspendableFakeLegacy) Suspend() {
	f.suspendCalls.Add(1)
}

func TestManagerActiveSummaryAndSuspendLegacy(t *testing.T) {
	ctx := context.Background()
	const hash = "9000000000000000000000000000000000000001"
	tmp := t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	leg := &suspendableFakeLegacy{}
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		Legacy:          leg,
		Engine:          &statefulFakeEngine{fakeEngine: fakeEngine{infohash: hash}},
		Root:            func() string { return filepath.Join(tmp, "downloads") },
		EnableNewV2Adds: true,
		MaxConcurrent:   2,
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	_, err = mgr.Add(ctx, torrentstream.DownloadRequest{Magnet: "magnet:?xt=urn:btih:" + hash, Title: "Show"})
	require.NoError(t, err)

	active, count, title := mgr.ActiveSummary()
	assert.True(t, active)
	assert.Equal(t, 1, count)
	assert.Equal(t, "Show", title)

	mgr.Suspend()
	assert.Equal(t, int32(1), leg.suspendCalls.Load())
	active, count, title = mgr.ActiveSummary()
	assert.False(t, active)
	assert.Zero(t, count)
	assert.Empty(t, title)
}
