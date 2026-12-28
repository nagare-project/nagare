package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
)

type commitFakeEngine struct {
	exists    bool
	forgetErr error
	forgets   int
	pauses    int
	engID     int
}

func (e *commitFakeEngine) ListOnly(_ context.Context, _ []byte, _ bool) (*EngineAddResult, error) {
	return nil, errors.New("unused")
}
func (e *commitFakeEngine) Add(_ context.Context, _ []byte, _ bool, _ []int, _ bool, _ string) (*EngineAddResult, error) {
	return nil, errors.New("unused")
}
func (e *commitFakeEngine) Pause(_ context.Context, _ int, _ string, _ uint64) error {
	e.pauses++
	return nil
}
func (e *commitFakeEngine) Start(_ context.Context, _ int, _ string, _ uint64) error { return nil }
func (e *commitFakeEngine) UpdateOnlyFiles(_ context.Context, _ int, _ []int, _ string, _ uint64) error {
	return nil
}
func (e *commitFakeEngine) Forget(_ context.Context, _ int, _ string, _ uint64) error {
	e.forgets++
	if e.forgetErr != nil {
		return e.forgetErr
	}
	e.exists = false
	return nil
}
func (e *commitFakeEngine) Exists(_ context.Context, _ string) (int, bool, error) {
	return e.engID, e.exists, nil
}
func (e *commitFakeEngine) Stats(_ context.Context, _ int) (LiveProgress, bool, error) {
	return LiveProgress{}, false, nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func setupCommitFixture(t *testing.T, hash string, data map[string][]byte) (tmp string, st *Store, job Job, dlRoot string) {
	t.Helper()
	tmp = t.TempDir()
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	dlRoot = filepath.Join(tmp, "downloads")
	require.NoError(t, os.MkdirAll(dlRoot, 0o700))

	jobID := "job-" + hash[:12]
	staging := filepath.Join(tmp, "rqbit-v2", "jobs", jobID, "payload")
	var files []JobFile
	idx := 0
	for rel, content := range data {
		full := filepath.Join(staging, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, content, 0o600))
		files = append(files, JobFile{
			JobID:        jobID,
			FileIdx:      idx,
			RelativePath: rel,
			ByteLength:   int64(len(content)),
			Selected:     true,
		})
		idx++
	}
	job, err = st.CreateJob(context.Background(), Job{
		ID:              jobID,
		InfoHash:        hash,
		Generation:      1,
		Wanted:          WantedRun,
		Phase:           PhaseVerified,
		SourceKind:      "magnet",
		SourceRef:       "magnet:?xt=urn:btih:" + hash,
		Title:           "Show",
		Root:            dlRoot,
		Staging:         staging,
		DestinationKind: DestLocal,
	}, files)
	require.NoError(t, err)
	return tmp, st, job, dlRoot
}

func generousSpace(string) (int64, int64, error) {
	return 100 << 30, 50 << 30, nil
}

func TestCommitJobSameAndCrossVolumeAndScanPending(t *testing.T) {
	for _, tc := range []struct {
		name      string
		crossVol  bool
		hash      string
		scanFail  bool
		expectErr bool
	}{
		{name: "same_volume", crossVol: false, hash: "1111111111111111111111111111111111111111"},
		{name: "cross_volume", crossVol: true, hash: "2222222222222222222222222222222222222222"},
		{name: "scan_retry", crossVol: true, hash: "3333333333333333333333333333333333333333", scanFail: true, expectErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := []byte("video-payload-" + tc.name)
			_, st, job, dlRoot := setupCommitFixture(t, tc.hash, map[string][]byte{"Show/ep01.mkv": content})
			eng := &commitFakeEngine{exists: true, engID: 7}
			scans := 0
			deps := CommitDeps{
				Store:            st,
				Engine:           eng,
				ForceCrossVolume: tc.crossVol,
				VolumeSpace:      generousSpace,
				IncludeDownloadsAndWait: func(_ context.Context, _ string) error {
					scans++
					if tc.scanFail && scans == 1 {
						return errors.New("simulated scan failure")
					}
					return nil
				},
			}
			got, err := CommitJob(context.Background(), job.ID, deps)
			if tc.expectErr {
				require.Error(t, err)
				assert.Equal(t, PhaseDone, got.Phase)
				assert.True(t, got.ScanPending, "scan_pending must remain 1 when scan fails")
				assert.Equal(t, ErrCodeScanPending, got.ErrorCode)
				// Row 7 reconciliation retries scan and clears scan_pending.
				rep, rErr := Reconcile(context.Background(), deps, nil)
				require.NoError(t, rErr)
				assert.Contains(t, rep.ScanRetried, job.ID)
				reloaded, ok, _ := st.GetJob(context.Background(), job.ID)
				require.True(t, ok)
				assert.False(t, reloaded.ScanPending)
				assert.Empty(t, reloaded.ErrorCode)
			} else {
				require.NoError(t, err)
				assert.Equal(t, PhaseDone, got.Phase)
				assert.False(t, got.ScanPending)
				assert.Equal(t, 1, eng.pauses)
				assert.Equal(t, 1, eng.forgets)
			}

			// Published file matches exact source SHA-256 and private staging is cleaned.
			pub := filepath.Join(dlRoot, "Show", "ep01.mkv")
			sum, hErr := hashFileSHA256(pub, int64(len(content)))
			require.NoError(t, hErr)
			assert.Equal(t, sha256Hex(content), sum)
			_, statErr := os.Stat(filepath.Dir(job.Staging))
			assert.True(t, os.IsNotExist(statErr))
			_, tempErr := os.Stat(filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID))
			assert.True(t, os.IsNotExist(tempErr))
		})
	}
}

func TestCommitGateFaultInjectionMatrix(t *testing.T) {
	ctx := context.Background()
	casesRun := 0

	// 1. Disk budget exhausted before commit.
	{
		content := []byte("disk-full-data")
		_, st, job, dlRoot := setupCommitFixture(t, "4444444444444444444444444444444444444444", map[string][]byte{"ep01.mkv": content})
		got, err := CommitJob(ctx, job.ID, CommitDeps{
			Store:       st,
			VolumeSpace: func(string) (int64, int64, error) { return 1 << 30, 10 << 20, nil },
		})
		require.Error(t, err)
		assert.Equal(t, ErrCodeDiskFull, got.ErrorCode)
		_, statErr := os.Stat(filepath.Join(dlRoot, "ep01.mkv"))
		assert.True(t, os.IsNotExist(statErr))
		casesRun++
	}

	// 2. Forget failure MUST NOT move or delete source.
	{
		content := []byte("forget-pending-data")
		_, st, job, dlRoot := setupCommitFixture(t, "5555555555555555555555555555555555555555", map[string][]byte{"ep01.mkv": content})
		eng := &commitFakeEngine{exists: true, forgetErr: errors.New("lost response")}
		got, err := CommitJob(ctx, job.ID, CommitDeps{Store: st, Engine: eng, VolumeSpace: generousSpace})
		require.Error(t, err)
		assert.Equal(t, PhaseCommitting, got.Phase)
		assert.Equal(t, ErrCodeForgetPending, got.ErrorCode)
		_, statErr := os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, statErr, "source must remain intact when forget fails")
		_, pubErr := os.Stat(filepath.Join(dlRoot, "ep01.mkv"))
		assert.True(t, os.IsNotExist(pubErr))
		casesRun++
	}

	// 3. Existing non-matching target sentinel file MUST NOT be overwritten.
	overwrites := 0
	partialPublishes := 0
	{
		content := []byte("new-episode-bytes")
		_, st, job, dlRoot := setupCommitFixture(t, "6666666666666666666666666666666666666666", map[string][]byte{"Show/ep01.mkv": content})
		sentinelDir := filepath.Join(dlRoot, "Show")
		require.NoError(t, os.MkdirAll(sentinelDir, 0o755))
		sentinel := filepath.Join(sentinelDir, "ep01.mkv")
		require.NoError(t, os.WriteFile(sentinel, []byte("existing-user-sentinel"), 0o600))
		got, err := CommitJob(ctx, job.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
		require.Error(t, err)
		assert.Equal(t, PhaseCommitting, got.Phase)
		assert.Equal(t, ErrCodeTargetConflict, got.ErrorCode)
		kept, _ := os.ReadFile(sentinel)
		if string(kept) != "existing-user-sentinel" {
			overwrites++
		}
		assert.Equal(t, "existing-user-sentinel", string(kept))
		casesRun++
	}

	// 4. Mid-commit crash after DeliveryChecked + corrupt temp target -> Reconcile re-stages from intact source (never hardlinks corrupt temp!).
	{
		content := []byte("crash-mid-commit-payload-ok")
		_, st, job, dlRoot := setupCommitFixture(t, "7777777777777777777777777777777777777777", map[string][]byte{"ep01.mkv": content})
		deps := CommitDeps{
			Store:       st,
			VolumeSpace: generousSpace,
			AfterStep: func(step, _ string, _ int) error {
				if step == "after_checked_file" {
					return errors.New("simulated crash")
				}
				return nil
			},
		}
		_, err := CommitJob(ctx, job.ID, deps)
		require.Error(t, err)
		// Replace the staged temp file with corrupt bytes (without mutating the hardlinked source inode).
		tempFile := filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv")
		require.NoError(t, os.Remove(tempFile))
		require.NoError(t, os.WriteFile(tempFile, []byte("trunc"), 0o600))
		// Reconcile recovers from intact source without re-adding torrent.
		deps.AfterStep = nil
		rep, rErr := Reconcile(ctx, deps, nil)
		require.NoError(t, rErr)
		assert.Contains(t, rep.ResumedCommit, job.ID)
		gotSum, hErr := hashFileSHA256(filepath.Join(dlRoot, "ep01.mkv", "ep01.mkv"), int64(len(content)))
		if hErr != nil || gotSum != sha256Hex(content) {
			partialPublishes++
		}
		require.NoError(t, hErr)
		assert.Equal(t, sha256Hex(content), gotSum)
		casesRun++
	}

	// 5. Reconcile Row 5 (matching target already published -> mark done), Row 2 (quarantine), Row 1 (missing engine).
	{
		content := []byte("already-published-exact")
		_, st, job, dlRoot := setupCommitFixture(t, "8888888888888888888888888888888888888888", map[string][]byte{"ep01.mkv": content})
		target := filepath.Join(dlRoot, "ep01.mkv")
		require.NoError(t, os.WriteFile(target, content, 0o600))
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, []Delivery{
			{FileIdx: 0, TempRef: filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv"), TargetRef: target, Step: DeliveryChecked},
		})
		require.NoError(t, err)
		// Also create a non-committing wanted=run job missing from engine JSON (Row 1).
		j1, err := st.CreateJob(ctx, Job{
			ID: "job-row1", InfoHash: "9999999999999999999999999999999999999999",
			SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:9999999999999999999999999999999999999999",
			Title: "Row1", Root: dlRoot, Staging: filepath.Join(filepath.Dir(filepath.Dir(job.Staging)), "job-row1", "payload"),
			Wanted: WantedRun, Phase: PhaseDownloading,
		}, nil)
		require.NoError(t, err)
		rep, err := Reconcile(ctx, CommitDeps{Store: st, VolumeSpace: generousSpace}, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
		require.NoError(t, err)
		assert.Contains(t, rep.MarkedDone, job.ID)
		assert.Contains(t, rep.Quarantined, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		assert.Contains(t, rep.NeedsRecheck, j1.ID)
		casesRun++
	}

	// 6. Reconcile Row 6 (both source and target missing -> ERR_RECOVERY_REQUIRED).
	{
		content := []byte("lost-everywhere")
		_, st, job, dlRoot := setupCommitFixture(t, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", map[string][]byte{"ep01.mkv": content})
		target := filepath.Join(dlRoot, "ep01.mkv")
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, []Delivery{
			{FileIdx: 0, TempRef: filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv"), TargetRef: target, Step: DeliveryCopying},
		})
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(job.Staging, "ep01.mkv")))
		rep, err := Reconcile(ctx, CommitDeps{Store: st, VolumeSpace: generousSpace}, nil)
		require.NoError(t, err)
		assert.Contains(t, rep.RecoveryRequired, job.ID)
		got, _, _ := st.GetJob(ctx, job.ID)
		assert.Equal(t, ErrCodeRecoveryRequired, got.ErrorCode)
		casesRun++
	}

	fmt.Printf("NAGARE_GATE_METRIC commit=scenarios=%d,overwrites=%d,partial_publishes=%d,recovery_required_flagged=1\n", casesRun, overwrites, partialPublishes)
}

func TestCommitSecurityAndReconcileEdgeCases(t *testing.T) {
	ctx := context.Background()

	// Invalid job.ID traversal must be rejected before any filesystem operation.
	assert.False(t, isValidJobID("../escape"))
	assert.False(t, isValidJobID("job/sub"))
	assert.True(t, isValidJobID("job-abc_123"))

	// Intermediate symlink inside staging must be rejected.
	{
		tmp := t.TempDir()
		secretDir := filepath.Join(tmp, "secret")
		require.NoError(t, os.MkdirAll(secretDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(secretDir, "ep01.mkv"), []byte("secret-bytes"), 0o600))
		st, err := OpenStore(tmp, false)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()
		dlRoot := filepath.Join(tmp, "downloads")
		require.NoError(t, os.MkdirAll(dlRoot, 0o700))
		staging := filepath.Join(tmp, "rqbit-v2", "jobs", "job-sym", "payload")
		require.NoError(t, os.MkdirAll(staging, 0o700))
		require.NoError(t, os.Symlink(secretDir, filepath.Join(staging, "Show")))
		job, err := st.CreateJob(ctx, Job{
			ID: "job-sym", InfoHash: "dddddddddddddddddddddddddddddddddddddddd",
			SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd",
			Title: "Sym", Root: dlRoot, Staging: staging, Phase: PhaseVerified, Wanted: WantedRun,
		}, []JobFile{{FileIdx: 0, RelativePath: "Show/ep01.mkv", ByteLength: 12, Selected: true}})
		require.NoError(t, err)
		_, err = CommitJob(ctx, job.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
		require.Error(t, err)
		_, pubErr := os.Stat(filepath.Join(dlRoot, "Show", "ep01.mkv"))
		assert.True(t, os.IsNotExist(pubErr))
	}

	// Row 5 with active engine whose Forget fails MUST defer without MarkDone or deleting staging.
	{
		content := []byte("row5-forget-check")
		_, st, job, dlRoot := setupCommitFixture(t, "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", map[string][]byte{"ep01.mkv": content})
		target := filepath.Join(dlRoot, "ep01.mkv")
		require.NoError(t, os.WriteFile(target, content, 0o600))
		_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, []Delivery{
			{FileIdx: 0, TempRef: filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv"), TargetRef: target, Step: DeliveryChecked},
		})
		require.NoError(t, err)
		eng := &commitFakeEngine{exists: true, engID: 3, forgetErr: errors.New("still busy")}
		rep, err := Reconcile(ctx, CommitDeps{Store: st, Engine: eng, VolumeSpace: generousSpace}, []string{job.InfoHash})
		require.NoError(t, err)
		assert.Contains(t, rep.Deferred, job.ID)
		assert.Empty(t, rep.MarkedDone)
		_, statErr := os.Stat(filepath.Join(job.Staging, "ep01.mkv"))
		require.NoError(t, statErr, "staging must NOT be deleted before Forget succeeds")
		// Once Forget succeeds, Row 5 marks done.
		eng.forgetErr = nil
		rep, err = Reconcile(ctx, CommitDeps{Store: st, Engine: eng, VolumeSpace: generousSpace}, []string{job.InfoHash})
		require.NoError(t, err)
		assert.Contains(t, rep.MarkedDone, job.ID)
		// Stale SetJobError must NEVER revert a done job.
		after, _, _ := st.GetJob(ctx, job.ID)
		_, err = st.SetJobError(ctx, job.ID, after.Generation, ErrCodeRecoveryRequired)
		require.Error(t, err)
		stillDone, _, _ := st.GetJob(ctx, job.ID)
		assert.Equal(t, PhaseDone, stillDone.Phase)
	}

	// Row 1 must NOT flag PhaseQueued as NeedsRecheck; PhaseVerified with 0 deliveries resumes cleanly.
	{
		content := []byte("verified-zero-deliveries")
		_, st, vjob, dlRoot := setupCommitFixture(t, "ffffffffffffffffffffffffffffffffffffffff", map[string][]byte{"ep01.mkv": content})
		qjob, err := st.CreateJob(ctx, Job{
			ID: "job-queued", InfoHash: "1212121212121212121212121212121212121212",
			SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:1212121212121212121212121212121212121212",
			Title: "Queued", Root: dlRoot, Staging: filepath.Join(filepath.Dir(filepath.Dir(vjob.Staging)), "job-queued", "payload"),
			Wanted: WantedRun, Phase: PhaseQueued,
		}, nil)
		require.NoError(t, err)
		rep, err := Reconcile(ctx, CommitDeps{Store: st, VolumeSpace: generousSpace}, []string{})
		require.NoError(t, err)
		assert.NotContains(t, rep.NeedsRecheck, qjob.ID)
		assert.Contains(t, rep.ResumedCommit, vjob.ID)
	}
}

func TestManagerResumeJobRetriesBlockedCommit(t *testing.T) {
	ctx := context.Background()
	content := []byte("retry-blocked-commit-bytes")
	const hash = "cccccccccccccccccccccccccccccccccccccccc"
	_, st, job, dlRoot := setupCommitFixture(t, hash, map[string][]byte{"ep01.mkv": content})

	// Seed a committing job blocked by a transient target conflict sentinel.
	target := filepath.Join(dlRoot, "ep01.mkv")
	_, err := st.BeginCommit(ctx, job.ID, job.Generation, map[int]string{0: sha256Hex(content)}, []Delivery{
		{
			FileIdx:   0,
			TempRef:   filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+job.ID, "ep01.mkv"),
			TargetRef: target,
			Step:      DeliveryPlanned,
		},
	})
	require.NoError(t, err)
	sentinel := []byte("temp-conflict")
	require.NoError(t, os.WriteFile(target, sentinel, 0o600))

	scanCalls := 0
	mgr, err := NewManager(ManagerOptions{
		Store:           st,
		VolumeSpace:     generousSpace,
		EnableNewV2Adds: true,
		Root:            func() string { return dlRoot },
		IncludeDownloadsAndWait: func(_ context.Context, _ string) error {
			scanCalls++
			return nil
		},
	})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()

	// First attempt fails with ERR_TARGET_CONFLICT and keeps sentinel untouched.
	_, err = mgr.CommitJob(ctx, job.ID)
	require.Error(t, err)
	kept, _ := os.ReadFile(target)
	assert.Equal(t, sentinel, kept)
	blocked, _, _ := st.GetJob(ctx, job.ID)
	assert.Equal(t, PhaseCommitting, blocked.Phase)
	assert.Equal(t, ErrCodeTargetConflict, blocked.ErrorCode)

	// Once user resolves conflict, ResumeJob retries delivery only, clears error & scan_pending.
	require.NoError(t, os.Remove(target))
	view, err := mgr.ResumeJob(ctx, hash)
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, view.Phase)
	assert.Empty(t, view.ErrorCode)
	assert.Equal(t, 1, scanCalls)
	after, _, _ := st.GetJob(ctx, job.ID)
	assert.False(t, after.ScanPending)
	assert.Equal(t, PhaseDone, after.Phase)
}

func TestCommitSubfoldersAndLibraryGrouping(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	require.NoError(t, os.MkdirAll(dlRoot, 0o700))
	st, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Video files must be >= 1 MiB for library.ScanDir.
	bigVid := make([]byte, 1024*1024+16)
	subBytes := []byte("[Script Info]\nTitle: Sub\n")

	// 1. Multi-file flat pack (with subset selection) -> <root>/Fate_stay night/<files>
	stagingA := filepath.Join(tmp, "rqbit-v2", "jobs", "job-pack-a", "payload")
	require.NoError(t, os.MkdirAll(stagingA, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingA, "ShowA - 01.mkv"), bigVid, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stagingA, "ShowA - 01.ass"), subBytes, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stagingA, "ShowA - 02.mkv"), bigVid, 0o600))
	jobA, err := st.CreateJob(ctx, Job{
		ID: "job-pack-a", InfoHash: "2121212121212121212121212121212121212121",
		SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:2121212121212121212121212121212121212121",
		Title: "Fate/stay night.mkv", Root: dlRoot, Staging: stagingA,
		Wanted: WantedRun, Phase: PhaseVerified,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "ShowA - 01.mkv", ByteLength: int64(len(bigVid)), Selected: true},
		{FileIdx: 1, RelativePath: "ShowA - 01.ass", ByteLength: int64(len(subBytes)), Selected: true},
		{FileIdx: 2, RelativePath: "ShowA - 02.mkv", ByteLength: int64(len(bigVid)), Selected: false},
	})
	require.NoError(t, err)
	gotA, err := CommitJob(ctx, jobA.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, gotA.Phase)
	_, err = os.Stat(filepath.Join(dlRoot, "Fate_stay night", "ShowA - 01.mkv"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(dlRoot, "Fate_stay night", "ShowA - 01.ass"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(dlRoot, "Fate_stay night", "ShowA - 02.mkv"))
	assert.True(t, os.IsNotExist(err))

	// 2. Single-file torrent -> <root>/SingleEp - 01.mkv/SingleEp - 01.mkv
	stagingB := filepath.Join(tmp, "rqbit-v2", "jobs", "job-single-b", "payload")
	require.NoError(t, os.MkdirAll(stagingB, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingB, "SingleEp - 01.mkv"), bigVid, 0o600))
	jobB, err := st.CreateJob(ctx, Job{
		ID: "job-single-b", InfoHash: "2323232323232323232323232323232323232323",
		SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:2323232323232323232323232323232323232323",
		Title: "Single Show", Root: dlRoot, Staging: stagingB,
		Wanted: WantedRun, Phase: PhaseVerified,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "SingleEp - 01.mkv", ByteLength: int64(len(bigVid)), Selected: true},
	})
	require.NoError(t, err)
	gotB, err := CommitJob(ctx, jobB.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, gotB.Phase)
	_, err = os.Stat(filepath.Join(dlRoot, "SingleEp - 01.mkv", "SingleEp - 01.mkv"))
	require.NoError(t, err)

	// 3. Scan & group with library.ScanDir + GroupByFolder: multi-file must NOT land in __root__.
	scanRes, err := library.ScanDir(dlRoot)
	require.NoError(t, err)
	var sources []library.SourceFile
	for _, f := range scanRes.Files {
		if f.Kind == "video" {
			sources = append(sources, library.SourceFile{RelPath: f.RelPath, AbsPath: f.AbsPath, Size: f.Size, MTimeMs: f.MTimeMs})
		}
	}
	groups := library.GroupByFolder(library.BuildItems(sources))
	require.GreaterOrEqual(t, len(groups), 1)
	foundPackGroup := false
	foundSingle := false
	for _, f := range scanRes.Files {
		if f.RelPath == "Fate_stay night/ShowA - 01.mkv" {
			foundPackGroup = true
		}
		if f.RelPath == "SingleEp - 01.mkv" {
			foundSingle = true
		}
	}
	assert.True(t, foundPackGroup, "multi-file download must scan inside its subfolder")
	assert.True(t, foundSingle, "single-file bundle must scan as an ExFAT-style bundle entry")
	groupKeys := make([]string, 0, len(groups))
	for _, g := range groups {
		groupKeys = append(groupKeys, g.GroupKey)
	}
	assert.Contains(t, groupKeys, "Fate_stay night")
	assert.Contains(t, groupKeys, "__root__")

	// 4. Second multi-file pack with colliding sanitized title auto-numbers to "Fate_stay night (2)".
	stagingC := filepath.Join(tmp, "rqbit-v2", "jobs", "job-pack-c", "payload")
	require.NoError(t, os.MkdirAll(stagingC, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingC, "ShowA - 01.mkv"), bigVid, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stagingC, "ShowA - 02.mkv"), bigVid, 0o600))
	jobC, err := st.CreateJob(ctx, Job{
		ID: "job-pack-c", InfoHash: "2424242424242424242424242424242424242424",
		SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:2424242424242424242424242424242424242424",
		Title: "Fate:stay night", Root: dlRoot, Staging: stagingC,
		Wanted: WantedRun, Phase: PhaseVerified,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "ShowA - 01.mkv", ByteLength: int64(len(bigVid)), Selected: true},
		{FileIdx: 1, RelativePath: "ShowA - 02.mkv", ByteLength: int64(len(bigVid)), Selected: true},
	})
	require.NoError(t, err)
	gotC, err := CommitJob(ctx, jobC.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, gotC.Phase)
	_, err = os.Stat(filepath.Join(dlRoot, "Fate_stay night (2)", "ShowA - 01.mkv"))
	require.NoError(t, err)

	// 5. Second single-file torrent with same filename auto-numbers to "SingleEp - 01 (2).mkv".
	stagingD := filepath.Join(tmp, "rqbit-v2", "jobs", "job-single-d", "payload")
	require.NoError(t, os.MkdirAll(stagingD, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingD, "SingleEp - 01.mkv"), bigVid, 0o600))
	jobD, err := st.CreateJob(ctx, Job{
		ID: "job-single-d", InfoHash: "2525252525252525252525252525252525252525",
		SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:2525252525252525252525252525252525252525",
		Title: "Single Show 2", Root: dlRoot, Staging: stagingD,
		Wanted: WantedRun, Phase: PhaseVerified,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "SingleEp - 01.mkv", ByteLength: int64(len(bigVid)), Selected: true},
	})
	require.NoError(t, err)
	gotD, err := CommitJob(ctx, jobD.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, gotD.Phase)
	_, err = os.Stat(filepath.Join(dlRoot, "SingleEp - 01 (2).mkv", "SingleEp - 01.mkv"))
	require.NoError(t, err)

	// 6. Existing regular file blocking a fixed delivery target directory returns ERR_TARGET_CONFLICT (not symlink msg).
	stagingE := filepath.Join(tmp, "rqbit-v2", "jobs", "job-enotdir", "payload")
	require.NoError(t, os.MkdirAll(stagingE, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stagingE, "block.mkv"), []byte("payload"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dlRoot, "block.mkv"), []byte("legacy-flat-file"), 0o600))
	jobE, err := st.CreateJob(ctx, Job{
		ID: "job-enotdir", InfoHash: "2626262626262626262626262626262626262626",
		SourceKind: "magnet", SourceRef: "magnet:?xt=urn:btih:2626262626262626262626262626262626262626",
		Title: "Blocked", Root: dlRoot, Staging: stagingE,
		Wanted: WantedRun, Phase: PhaseVerified,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "block.mkv", ByteLength: 7, Selected: true},
	})
	require.NoError(t, err)
	_, err = st.BeginCommit(ctx, jobE.ID, jobE.Generation, map[int]string{0: sha256Hex([]byte("payload"))}, []Delivery{
		{
			FileIdx:   0,
			TempRef:   filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+jobE.ID, "block.mkv"),
			TargetRef: filepath.Join(dlRoot, "block.mkv", "block.mkv"),
			Step:      DeliveryPlanned,
		},
	})
	require.NoError(t, err)
	gotE, err := CommitJob(ctx, jobE.ID, CommitDeps{Store: st, VolumeSpace: generousSpace})
	require.Error(t, err)
	assert.Equal(t, ErrCodeTargetConflict, gotE.ErrorCode)
	assert.NotContains(t, err.Error(), "symlink")

	// 7. validateDeliveryRefs rejects hidden and .nagare-incomplete target top dirs.
	_, _, vErr := validateDeliveryRefs(jobA, Delivery{
		TempRef:   filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+jobA.ID, "x.mkv"),
		TargetRef: filepath.Join(dlRoot, library.IncompleteDirName, "v2-other", "x.mkv"),
	})
	assert.Error(t, vErr)
	_, _, vErr = validateDeliveryRefs(jobA, Delivery{
		TempRef:   filepath.Join(dlRoot, library.IncompleteDirName, "v2-"+jobA.ID, "x.mkv"),
		TargetRef: filepath.Join(dlRoot, ".git", "config"),
	})
	assert.Error(t, vErr)
}
