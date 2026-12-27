package transfer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStorePragmasMigrationAndSingleInstanceLock(t *testing.T) {
	tmp := t.TempDir()
	s, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = s.Close() }()

	// Second writer on the same data dir must fail due to exclusive .transfer.lock.
	_, lockErr := OpenStore(tmp, false)
	require.Error(t, lockErr)

	// Verify schema version and PRAGMA values were applied.
	var ver int
	require.NoError(t, s.db.QueryRow("PRAGMA user_version").Scan(&ver))
	assert.Equal(t, 1, ver)
	var fk int
	require.NoError(t, s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk))
	assert.Equal(t, 1, fk)
	var jm string
	require.NoError(t, s.db.QueryRow("PRAGMA journal_mode").Scan(&jm))
	assert.Equal(t, "wal", jm)
	var syncMode int
	require.NoError(t, s.db.QueryRow("PRAGMA synchronous").Scan(&syncMode))
	assert.Equal(t, 2, syncMode)
	var busy int
	require.NoError(t, s.db.QueryRow("PRAGMA busy_timeout").Scan(&busy))
	assert.Equal(t, 5000, busy)

	// Read-only rollback compatibility open must succeed concurrently without taking lock.
	ro, err := OpenStore(tmp, true)
	require.NoError(t, err)
	defer func() { _ = ro.Close() }()
	_, err = ro.CreateJob(context.Background(), Job{
		InfoHash:   "0123456789abcdef0123456789abcdef01234567",
		SourceKind: "magnet",
		SourceRef:  "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		Title:      "ro",
		Root:       tmp,
		Staging:    filepath.Join(tmp, "s"),
	}, nil)
	assert.ErrorIs(t, err, ErrReadOnly)
}

func TestStoreGenerationAndSelectionRevOptimisticLocking(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	s, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = s.Close() }()

	job, err := s.CreateJob(ctx, Job{
		InfoHash:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SourceKind: "magnet",
		SourceRef:  "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Title:      "Pack",
		Root:       tmp,
		Staging:    filepath.Join(tmp, "staging", "a"),
		Phase:      PhasePaused,
		Wanted:     WantedPause,
	}, []JobFile{
		{FileIdx: 0, RelativePath: "ep1.mkv", ByteLength: 1024, Selected: true},
		{FileIdx: 1, RelativePath: "ep2.mkv", ByteLength: 2048, Selected: false},
	})
	require.NoError(t, err)
	assert.Equal(t, uint64(1), job.Generation)
	assert.Equal(t, 0, job.SelectionRev)

	// Stale generation transition rejected with ErrConflict.
	_, err = s.TransitionJob(ctx, job.ID, 99, WantedRun, PhaseQueued, "", true)
	assert.ErrorIs(t, err, ErrConflict)

	// Valid selection update bumps both selectionRev and generation.
	updated, err := s.UpdateSelection(ctx, job.ID, 0, []int{1})
	require.NoError(t, err)
	assert.Equal(t, 1, updated.SelectionRev)
	assert.Equal(t, uint64(2), updated.Generation)

	// Replaying stale selectionRev=0 must return ErrConflict.
	_, err = s.UpdateSelection(ctx, job.ID, 0, []int{0})
	assert.ErrorIs(t, err, ErrConflict)

	// Empty or duplicate selection must fail.
	_, err = s.UpdateSelection(ctx, job.ID, 1, nil)
	require.Error(t, err)
	_, err = s.UpdateSelection(ctx, job.ID, 1, []int{1, 1})
	require.Error(t, err)

	// Committing phase rejects selection changes.
	comm, err := s.BeginCommit(ctx, job.ID, updated.Generation, map[int]string{1: "deadbeef"}, []Delivery{
		{FileIdx: 1, TargetRef: filepath.Join(tmp, "ep2.mkv"), Step: DeliveryPlanned},
	})
	require.NoError(t, err)
	assert.Equal(t, PhaseCommitting, comm.Phase)
	_, err = s.UpdateSelection(ctx, job.ID, comm.SelectionRev, []int{0})
	assert.ErrorIs(t, err, ErrConflict)
}

func TestStoreDSNEscapingReadOnlyQueryOnlyAndCloseSafety(t *testing.T) {
	// Directory containing URI metacharacters must open safely without DSN injection.
	tmp := filepath.Join(t.TempDir(), "dir with spaces ?#&_pragma=1")
	require.NoError(t, os.MkdirAll(tmp, 0o700))

	s, err := OpenStore(tmp, false)
	require.NoError(t, err)

	ro, err := OpenStore(tmp, true)
	require.NoError(t, err)
	var qo int
	require.NoError(t, ro.db.QueryRow("PRAGMA query_only").Scan(&qo))
	assert.Equal(t, 1, qo)

	// After Close(), store methods return ErrClosed instead of panicking on nil db.
	require.NoError(t, s.Close())
	_, err = s.ListJobs(context.Background())
	assert.ErrorIs(t, err, ErrClosed)
	_, _, err = s.GetJobByInfoHash(context.Background(), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	assert.ErrorIs(t, err, ErrClosed)
	_, err = ro.CreateJob(context.Background(), Job{InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, nil)
	assert.ErrorIs(t, err, ErrReadOnly)
	require.NoError(t, ro.Close())

	_, err = buildSQLiteDSN("/tmp/bad\x00.sqlite", "")
	require.Error(t, err)
}
