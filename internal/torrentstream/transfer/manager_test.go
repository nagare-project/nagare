package transfer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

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
func (e *fakeEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, paused bool) (*EngineAddResult, error) {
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
	assert.Equal(t, int32(1), eng.startCalls.Load())
}

type blockingAddEngine struct {
	fakeEngine
	entered chan struct{}
	release chan struct{}
}

func (e *blockingAddEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, paused bool) (*EngineAddResult, error) {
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
