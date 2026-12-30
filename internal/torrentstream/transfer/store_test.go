package transfer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sqlOpenForTest(dsn string) (*sql.DB, error) {
	return sql.Open("sqlite", dsn)
}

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
	assert.Equal(t, 3, ver)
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

func TestStoreMigrateV1ToV2AndReadOnlyV1Compatibility(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	v2Dir := filepath.Join(tmp, "rqbit-v2")
	require.NoError(t, os.MkdirAll(v2Dir, 0o700))
	dbPath := filepath.Join(v2Dir, "tasks.sqlite")

	// Create a legacy v1 SQLite database without bytes_done / total_bytes columns.
	dsn, err := buildSQLiteDSN(dbPath, "_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	rawDB, err := OpenStore(tmp, false)
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())
	require.NoError(t, os.Remove(dbPath))
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	db, err := sqlOpenForTest(dsn)
	require.NoError(t, err)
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
			scan_pending INTEGER NOT NULL DEFAULT 0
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
		`INSERT INTO jobs (
			id, infohash, generation, wanted, phase, source_kind, source_ref,
			title, root, staging, destination_kind, selection_rev, error_code,
			added_ms, updated_ms, completed_ms, scan_pending
		) VALUES (
			'job-v1', '1111111111111111111111111111111111111111', 1, 'pause', 'paused', 'magnet',
			'magnet:?xt=urn:btih:1111111111111111111111111111111111111111', 'Legacy V1 Job',
			'/tmp/dl', '/tmp/staging/job-v1', 'local', 0, NULL, 1000, 1000, NULL, 0
		)`,
		`PRAGMA user_version = 1`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())

	// Read-only open against v1 schema must succeed and report 0/0 progress without column errors.
	ro, err := OpenStore(tmp, true)
	require.NoError(t, err)
	jobs, err := ro.ListJobs(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, "job-v1", jobs[0].ID)
	assert.Zero(t, jobs[0].BytesDone)
	assert.Zero(t, jobs[0].TotalBytes)
	require.NoError(t, ro.Close())

	// Writable open must take a VACUUM INTO backup and migrate to schema v3.
	rw, err := OpenStore(tmp, false)
	require.NoError(t, err)
	var ver int
	require.NoError(t, rw.db.QueryRow("PRAGMA user_version").Scan(&ver))
	assert.Equal(t, 3, ver)

	backups, err := filepath.Glob(filepath.Join(v2Dir, "tasks.sqlite.bak-v1-*"))
	require.NoError(t, err)
	require.NotEmpty(t, backups, "expected v1 backup before migration")

	require.NoError(t, rw.UpdateJobProgress(ctx, "job-v1", 123456, 987654))
	// Passing totalBytes=0 must preserve previous total_bytes.
	require.NoError(t, rw.UpdateJobProgress(ctx, "job-v1", 234567, 0))
	require.NoError(t, rw.Close())

	// Reopen and verify persisted values survive restart.
	rw2, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = rw2.Close() }()
	got, ok, err := rw2.GetJob(ctx, "job-v1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(234567), got.BytesDone)
	assert.Equal(t, int64(987654), got.TotalBytes)
}

func TestStoreReadOnlyToleratesV3SchemaPrecursor(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	rw, err := OpenStore(tmp, false)
	require.NoError(t, err)
	_, err = rw.CreateJob(ctx, Job{
		ID:            "job-v3-ro",
		InfoHash:      "2222222222222222222222222222222222222222",
		SourceKind:    "magnet",
		SourceRef:     "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
		Title:         "V3 Precursor Job",
		Root:          tmp,
		Staging:       filepath.Join(tmp, "staging", "job-v3-ro"),
		Phase:         PhaseDone,
		Wanted:        WantedRun,
		Seeding:       true,
		UploadedBytes: 4096,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, rw.Close())

	ro, err := OpenStore(tmp, true)
	require.NoError(t, err)
	assert.True(t, ro.hasSeedingCols)

	got, ok, err := ro.GetJob(ctx, "job-v3-ro")
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.Seeding)
	assert.Equal(t, int64(4096), got.UploadedBytes)
	require.NoError(t, ro.Close())

	// Writable precursor open must also tolerate user_version=3 without migrating/downgrading.
	rwV3, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = rwV3.Close() }()
	assert.True(t, rwV3.hasSeedingCols)
	var ver int
	require.NoError(t, rwV3.db.QueryRow("PRAGMA user_version").Scan(&ver))
	assert.Equal(t, 3, ver, "user_version must not be downgraded")

	gotRW, ok, err := rwV3.GetJob(ctx, "job-v3-ro")
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, gotRW.Seeding)
	assert.Equal(t, int64(4096), gotRW.UploadedBytes)

	created, err := rwV3.CreateJob(ctx, Job{
		ID:         "job-v3-new",
		InfoHash:   "3333333333333333333333333333333333333333",
		SourceKind: "magnet",
		SourceRef:  "magnet:?xt=urn:btih:3333333333333333333333333333333333333333",
		Title:      "New Job On V3 DB",
		Root:       tmp,
		Staging:    filepath.Join(tmp, "staging", "job-v3-new"),
		Phase:      PhasePaused,
		Wanted:     WantedPause,
	}, nil)
	require.NoError(t, err)
	assert.False(t, created.Seeding)
	assert.Zero(t, created.UploadedBytes)
}

func TestStoreMigrateV2ToV3AndSeedingHelpers(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	v2Dir := filepath.Join(tmp, "rqbit-v2")
	require.NoError(t, os.MkdirAll(v2Dir, 0o700))
	dbPath := filepath.Join(v2Dir, "tasks.sqlite")

	dsn, err := buildSQLiteDSN(dbPath, "_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	db, err := sqlOpenForTest(dsn)
	require.NoError(t, err)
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
		`INSERT INTO jobs (
			id, infohash, generation, wanted, phase, source_kind, source_ref,
			title, root, staging, destination_kind, selection_rev, error_code,
			added_ms, updated_ms, completed_ms, scan_pending, bytes_done, total_bytes
		) VALUES (
			'job-v2', '3333333333333333333333333333333333333333', 1, 'run', 'committing', 'magnet',
			'magnet:?xt=urn:btih:3333333333333333333333333333333333333333', 'Legacy V2 Job',
			'/tmp/dl', '/tmp/staging/job-v2', 'local', 0, NULL, 1000, 1000, NULL, 0, 500, 500
		)`,
		`PRAGMA user_version = 2`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())

	// Read-only open against v2 must fall back to seeding=false, uploaded_bytes=0.
	ro, err := OpenStore(tmp, true)
	require.NoError(t, err)
	assert.False(t, ro.hasSeedingCols)
	v2Job, ok, err := ro.GetJob(ctx, "job-v2")
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, v2Job.Seeding)
	assert.Zero(t, v2Job.UploadedBytes)
	assert.Equal(t, int64(500), v2Job.BytesDone)
	require.NoError(t, ro.Close())

	// Writable open must take a v2 VACUUM INTO backup and migrate to v3.
	rw, err := OpenStore(tmp, false)
	require.NoError(t, err)
	defer func() { _ = rw.Close() }()
	var ver int
	require.NoError(t, rw.db.QueryRow("PRAGMA user_version").Scan(&ver))
	assert.Equal(t, 3, ver)
	backups, err := filepath.Glob(filepath.Join(v2Dir, "tasks.sqlite.bak-v2-*"))
	require.NoError(t, err)
	require.NotEmpty(t, backups, "expected v2 backup before v2->v3 migration")

	doneJob, err := rw.MarkDoneWithSeeding(ctx, "job-v2", 1, true)
	require.NoError(t, err)
	assert.Equal(t, PhaseDone, doneJob.Phase)
	assert.True(t, doneJob.Seeding)
	assert.True(t, doneJob.ScanPending)

	// Monotonic uploaded_bytes guard: 0 or lower value must never overwrite persisted count.
	require.NoError(t, rw.UpdateJobUploaded(ctx, "job-v2", 8192))
	require.NoError(t, rw.UpdateJobUploaded(ctx, "job-v2", 0))
	require.NoError(t, rw.UpdateJobUploaded(ctx, "job-v2", 4096))
	reloaded, ok, err := rw.GetJob(ctx, "job-v2")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(8192), reloaded.UploadedBytes)

	// ClearSeeding preserves phase=done and uploaded_bytes.
	require.NoError(t, rw.ClearSeeding(ctx, "job-v2"))
	cleared, ok, err := rw.GetJob(ctx, "job-v2")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, PhaseDone, cleared.Phase)
	assert.False(t, cleared.Seeding)
	assert.Equal(t, int64(8192), cleared.UploadedBytes)
}
