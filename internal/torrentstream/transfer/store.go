package transfer

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	errs "github.com/nagare-project/nagare/internal/errors"
	_ "modernc.org/sqlite"
)

const (
	sqliteSchemaVersion    = 3
	maxCompatSchemaVersion = 3
	sqliteBusyTimeoutMS    = 5000
	transferLockFile       = ".transfer.lock"

	// Job wanted intents.
	WantedRun    = "run"
	WantedPause  = "pause"
	WantedRemove = "remove"

	// Job lifecycle phases (exact SQLite CHECK enum).
	PhaseMetadata    = "metadata"
	PhaseQueued      = "queued"
	PhaseChecking    = "checking"
	PhaseDownloading = "downloading"
	PhasePaused      = "paused"
	PhaseVerified    = "verified"
	PhaseCommitting  = "committing"
	PhaseDone        = "done"
	PhaseFailed      = "failed"
	PhaseRemoving    = "removing"

	// Destination kinds.
	DestLocal = "local"
	DestSAF   = "saf"

	// Delivery steps.
	DeliveryPlanned   = "planned"
	DeliveryCopying   = "copying"
	DeliveryChecked   = "checked"
	DeliveryPublished = "published"
)

var (
	// ErrNotFound indicates the requested job does not exist in SQLite.
	ErrNotFound = errors.New("transfer job not found")
	// ErrConflict indicates a generation mismatch, selectionRev mismatch, or illegal phase transition.
	ErrConflict = errors.New("transfer conflict")
	// ErrReadOnly indicates the store was opened in rollback read-only compatibility mode.
	ErrReadOnly = errors.New("transfer store is read-only")
	// ErrClosed indicates the store has already been closed.
	ErrClosed = errors.New("transfer store is closed")
)

func conflictErr(op, msg, hint string) error {
	return errs.Wrap(errs.CategoryConflict, op, msg, hint, ErrConflict)
}

func readOnlyErr(op, msg string) error {
	return errs.Wrap(errs.CategoryConflict, op, msg, "", ErrReadOnly)
}

func notFoundErr(op string) error {
	return errs.Wrap(errs.CategoryFS, op, "找不到这条下载", "", ErrNotFound)
}

// Job mirrors a row in the SQLite `jobs` table.
type Job struct {
	ID              string
	InfoHash        string
	Generation      uint64
	Wanted          string
	Phase           string
	SourceKind      string
	SourceRef       string
	Title           string
	Root            string
	Staging         string
	DestinationKind string
	SelectionRev    int
	ErrorCode       string
	AddedMS         int64
	UpdatedMS       int64
	CompletedMS     *int64
	ScanPending     bool
	BytesDone       int64
	TotalBytes      int64
	Seeding         bool
	UploadedBytes   int64
}

// JobFile mirrors a row in `job_files`.
type JobFile struct {
	JobID        string
	FileIdx      int
	RelativePath string
	ByteLength   int64
	Selected     bool
	WorkID       string
	EpisodeKey   string
	SHA256       string
}

// Delivery mirrors a row in `deliveries`.
type Delivery struct {
	JobID        string
	FileIdx      int
	TempRef      string
	TargetRef    string
	PublishedRef string
	Step         string
}

// Store owns the single-connection SQLite database for v2 downloads.
type Store struct {
	dbPath          string
	lockPath        string
	readOnly        bool
	hasProgressCols bool
	hasSeedingCols  bool

	mu       sync.Mutex
	db       *sql.DB
	lockFile *os.File
	closed   bool
}

func newJobID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate transfer job id: %w", err)
	}
	return "job-" + hex.EncodeToString(b[:]), nil
}

func buildSQLiteDSN(dbPath string, rawQuery string) (string, error) {
	if strings.ContainsRune(dbPath, '\x00') {
		return "", fmt.Errorf("invalid NUL byte in sqlite path")
	}
	slashed := filepath.ToSlash(filepath.Clean(dbPath))
	// Windows drive paths like C:/foo need a leading slash in file: URIs.
	if len(slashed) >= 2 && ((slashed[0] >= 'a' && slashed[0] <= 'z') || (slashed[0] >= 'A' && slashed[0] <= 'Z')) && slashed[1] == ':' {
		slashed = "/" + slashed
	}
	u := url.URL{
		Scheme:   "file",
		Path:     slashed,
		RawQuery: rawQuery,
	}
	return u.String(), nil
}

func checkSQLiteSidecarsNoSymlink(dbPath string) error {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if err := checkNoSymlinkFile(p); err != nil {
			return err
		}
	}
	return nil
}

// OpenStore opens or creates `<dataDir>/rqbit-v2/tasks.sqlite` with an exclusive
// instance lock and strict PRAGMA verification. When readOnly is true (legacy
// rollback compatibility mode), no lock file or migration write is performed.
func OpenStore(dataDir string, readOnly bool) (*Store, error) {
	cleanData := strings.TrimSpace(dataDir)
	if cleanData == "" || !filepath.IsAbs(cleanData) || strings.ContainsRune(cleanData, '\x00') {
		return nil, errs.New(errs.CategoryInternal, "transfer.store.open",
			"下载任务数据库目录无效", "检查配置后重试")
	}
	v2Dir := filepath.Join(filepath.Clean(cleanData), "rqbit-v2")
	dbPath := filepath.Join(v2Dir, "tasks.sqlite")
	lockPath := filepath.Join(v2Dir, transferLockFile)

	if err := checkNoSymlinkPath(v2Dir); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.open",
			"下载任务目录异常", "检查目录权限或移除异常符号链接", err)
	}
	if err := checkSQLiteSidecarsNoSymlink(dbPath); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.open",
			"下载任务数据库文件异常", "检查目录权限或移除异常符号链接", err)
	}

	if readOnly {
		if _, err := os.Lstat(dbPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fs.ErrNotExist
			}
			return nil, err
		}
		dsn, err := buildSQLiteDSN(dbPath, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
		if err != nil {
			return nil, err
		}
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, fmt.Errorf("open readonly transfer sqlite: %w", err)
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		ver, err := verifyReadOnlyPragmas(db)
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		return &Store{
			dbPath:          dbPath,
			lockPath:        lockPath,
			readOnly:        true,
			hasProgressCols: ver >= 2,
			hasSeedingCols:  ver >= 3,
			db:              db,
		}, nil
	}

	if err := os.MkdirAll(v2Dir, 0o700); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.open",
			"无法创建下载任务目录", "检查磁盘空间与目录权限后重试", err)
	}
	if err := checkNoSymlinkPath(v2Dir); err != nil {
		return nil, err
	}
	if err := os.Chmod(v2Dir, 0o700); err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.open",
			"无法设置下载任务目录权限", "检查目录权限后重试", err)
	}
	lockFile, err := acquireTransferLock(lockPath)
	if err != nil {
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.lock",
			"下载任务数据库已被其他实例占用", "关闭其他正在运行的 nagare 实例后重试", err)
	}
	// Re-verify sidecars after acquiring the exclusive lock.
	if err := checkSQLiteSidecarsNoSymlink(dbPath); err != nil {
		releaseTransferLock(lockFile)
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.open",
			"下载任务数据库文件异常", "检查目录权限或移除异常符号链接", err)
	}

	dsn, err := buildSQLiteDSN(dbPath, "_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		releaseTransferLock(lockFile)
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		releaseTransferLock(lockFile)
		return nil, fmt.Errorf("open transfer sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := configureAndVerifyPragmas(db); err != nil {
		_ = db.Close()
		releaseTransferLock(lockFile)
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.pragma",
			"下载任务数据库校验失败", "检查磁盘状态后重启重试", err)
	}
	ver, err := migrateSchema(db, v2Dir)
	if err != nil {
		_ = db.Close()
		releaseTransferLock(lockFile)
		return nil, errs.Wrap(errs.CategoryStorage, "transfer.store.migrate",
			"下载任务数据库迁移失败", "保留数据目录并检查版本兼容性", err)
	}

	return &Store{
		dbPath:          dbPath,
		lockPath:        lockPath,
		readOnly:        false,
		hasProgressCols: ver >= 2,
		hasSeedingCols:  ver >= 3,
		db:              db,
		lockFile:        lockFile,
	}, nil
}

func checkNoSymlinkPath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink directory %q", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory at %q", path)
	}
	return nil
}

func checkNoSymlinkFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink file %q", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected regular file at %q", path)
	}
	return nil
}

func verifyReadOnlyPragmas(db *sql.DB) (int, error) {
	var qo int
	if err := db.QueryRow("PRAGMA query_only").Scan(&qo); err != nil || qo != 1 {
		return 0, fmt.Errorf("verify query_only=1 failed: got %d err=%v", qo, err)
	}
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	if ver > maxCompatSchemaVersion {
		return 0, fmt.Errorf("unsupported transfer schema version %d (max %d)", ver, maxCompatSchemaVersion)
	}
	return ver, nil
}

func configureAndVerifyPragmas(db *sql.DB) error {
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("set foreign_keys: %w", err)
	}
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		return fmt.Errorf("verify foreign_keys failed: got %d err=%v", fk, err)
	}

	var jm string
	if err := db.QueryRow("PRAGMA journal_mode = WAL").Scan(&jm); err != nil || !strings.EqualFold(jm, "wal") {
		return fmt.Errorf("verify journal_mode=WAL failed: got %q err=%v", jm, err)
	}

	if _, err := db.Exec("PRAGMA synchronous = FULL"); err != nil {
		return fmt.Errorf("set synchronous=FULL: %w", err)
	}
	var syncMode int
	if err := db.QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		return fmt.Errorf("verify synchronous=FULL failed: got %d err=%v", syncMode, err)
	}

	var busy int
	if err := db.QueryRow(fmt.Sprintf("PRAGMA busy_timeout = %d", sqliteBusyTimeoutMS)).Scan(&busy); err != nil || busy != sqliteBusyTimeoutMS {
		return fmt.Errorf("verify busy_timeout failed: got %d err=%v", busy, err)
	}
	return nil
}

func migrateSchema(db *sql.DB, v2Dir string) (int, error) {
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	if ver > maxCompatSchemaVersion {
		return 0, fmt.Errorf("unsupported transfer schema version %d (max %d)", ver, maxCompatSchemaVersion)
	}
	if ver == sqliteSchemaVersion {
		return ver, nil
	}

	// If upgrading an existing non-zero schema in the future, take a consistent VACUUM INTO backup first.
	if ver > 0 {
		var rnd [6]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return 0, fmt.Errorf("generate backup suffix: %w", err)
		}
		backupPath := filepath.Join(v2Dir, fmt.Sprintf("tasks.sqlite.bak-v%d-%d-%s", ver, time.Now().Unix(), hex.EncodeToString(rnd[:])))
		if err := checkNoSymlinkFile(backupPath); err != nil {
			return 0, fmt.Errorf("backup path rejected: %w", err)
		}
		if _, err := db.Exec("VACUUM INTO ?", backupPath); err != nil {
			return 0, fmt.Errorf("backup transfer sqlite before migration: %w", err)
		}
		if err := os.Chmod(backupPath, 0o600); err != nil {
			_ = os.Remove(backupPath)
			return 0, fmt.Errorf("restrict backup file permissions: %w", err)
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var stmts []string
	switch ver {
	case 0:
		stmts = []string{
			`CREATE TABLE IF NOT EXISTS jobs (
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
				total_bytes INTEGER NOT NULL DEFAULT 0,
				seeding INTEGER NOT NULL DEFAULT 0,
				uploaded_bytes INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE INDEX IF NOT EXISTS jobs_queue ON jobs(wanted, phase, added_ms)`,
			`CREATE TABLE IF NOT EXISTS job_files (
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
			`CREATE TABLE IF NOT EXISTS deliveries (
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
			fmt.Sprintf("PRAGMA user_version = %d", sqliteSchemaVersion),
		}
	case 1:
		// ver == 1 -> 3: persist last observed transfer progress bytes and seeding state.
		stmts = []string{
			`ALTER TABLE jobs ADD COLUMN bytes_done INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE jobs ADD COLUMN total_bytes INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE jobs ADD COLUMN seeding INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE jobs ADD COLUMN uploaded_bytes INTEGER NOT NULL DEFAULT 0`,
			fmt.Sprintf("PRAGMA user_version = %d", sqliteSchemaVersion),
		}
	default:
		// ver == 2 -> 3: persist seed-after-download flag and cumulative uploaded bytes.
		stmts = []string{
			`ALTER TABLE jobs ADD COLUMN seeding INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE jobs ADD COLUMN uploaded_bytes INTEGER NOT NULL DEFAULT 0`,
			fmt.Sprintf("PRAGMA user_version = %d", sqliteSchemaVersion),
		}
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return 0, fmt.Errorf("migrate transfer sqlite: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return sqliteSchemaVersion, nil
}

// Close closes the SQLite connection and releases the single-instance lock.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	if s.db != nil {
		err = s.db.Close()
		s.db = nil
	}
	if s.lockFile != nil {
		releaseTransferLock(s.lockFile)
		s.lockFile = nil
	}
	return err
}

func (s *Store) ensureWritable() error {
	if s.readOnly {
		return readOnlyErr("transfer.store", "当前处于只读兼容模式，无法修改任务")
	}
	return nil
}

func (s *Store) dbLocked() (*sql.DB, error) {
	if s.closed || s.db == nil {
		return nil, ErrClosed
	}
	return s.db, nil
}

// CreateJob inserts a new job and its optional initial file list in a single transaction.
func (s *Store) CreateJob(ctx context.Context, j Job, files []JobFile) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	if j.ID == "" {
		id, err := newJobID()
		if err != nil {
			return Job{}, err
		}
		j.ID = id
	}
	j.InfoHash = strings.ToLower(strings.TrimSpace(j.InfoHash))
	if j.Generation == 0 {
		j.Generation = 1
	}
	if j.Wanted == "" {
		j.Wanted = WantedRun
	}
	if j.Phase == "" {
		j.Phase = PhaseMetadata
	}
	if j.DestinationKind == "" {
		j.DestinationKind = DestLocal
	}
	now := time.Now().UnixMilli()
	if j.AddedMS == 0 {
		j.AddedMS = now
	}
	j.UpdatedMS = now

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var errCode sql.NullString
	if j.ErrorCode != "" {
		errCode = sql.NullString{String: j.ErrorCode, Valid: true}
	}
	var compMS sql.NullInt64
	if j.CompletedMS != nil {
		compMS = sql.NullInt64{Int64: *j.CompletedMS, Valid: true}
	}
	if j.BytesDone < 0 {
		j.BytesDone = 0
	}
	if j.TotalBytes < 0 {
		j.TotalBytes = 0
	}
	if j.UploadedBytes < 0 {
		j.UploadedBytes = 0
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO jobs (
			id, infohash, generation, wanted, phase, source_kind, source_ref,
			title, root, staging, destination_kind, selection_rev, error_code,
			added_ms, updated_ms, completed_ms, scan_pending, bytes_done, total_bytes,
			seeding, uploaded_bytes
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.ID, j.InfoHash, j.Generation, j.Wanted, j.Phase, j.SourceKind, j.SourceRef,
		j.Title, j.Root, j.Staging, j.DestinationKind, j.SelectionRev, errCode,
		j.AddedMS, j.UpdatedMS, compMS, boolToInt(j.ScanPending), j.BytesDone, j.TotalBytes,
		boolToInt(j.Seeding), j.UploadedBytes,
	)
	if err != nil {
		return Job{}, err
	}
	for _, f := range files {
		if err := insertJobFileTx(ctx, tx, j.ID, f); err != nil {
			return Job{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return j, nil
}

func insertJobFileTx(ctx context.Context, tx *sql.Tx, jobID string, f JobFile) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO job_files (job_id, file_idx, relative_path, byte_length, selected, work_id, episode_key, sha256)
		VALUES (?,?,?,?,?,?,?,?)`,
		jobID, f.FileIdx, f.RelativePath, f.ByteLength, boolToInt(f.Selected),
		nullStr(f.WorkID), nullStr(f.EpisodeKey), nullStr(f.SHA256),
	)
	return err
}

func (s *Store) jobSelectColumns() string {
	progressExpr := "0 AS bytes_done, 0 AS total_bytes"
	if s.hasProgressCols {
		progressExpr = "bytes_done, total_bytes"
	}
	seedingExpr := "0 AS seeding, 0 AS uploaded_bytes"
	if s.hasSeedingCols {
		seedingExpr = "seeding, uploaded_bytes"
	}
	return `id, infohash, generation, wanted, phase, source_kind, source_ref,
		       title, root, staging, destination_kind, selection_rev, error_code,
		       added_ms, updated_ms, completed_ms, scan_pending, ` + progressExpr + `, ` + seedingExpr
}

// UpdateJobProgress persists the latest observed downloaded/total byte counts
// without bumping generation or mutating phase/wanted.
func (s *Store) UpdateJobProgress(ctx context.Context, id string, bytesDone, totalBytes int64) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if bytesDone < 0 {
		bytesDone = 0
	}
	if totalBytes < 0 {
		totalBytes = 0
	}
	if totalBytes > 0 && bytesDone > totalBytes {
		bytesDone = totalBytes
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE jobs
		SET bytes_done = ?, total_bytes = CASE WHEN ? > 0 THEN ? ELSE total_bytes END
		WHERE id = ? AND phase != 'done'`,
		bytesDone, totalBytes, totalBytes, id,
	)
	return err
}

func (s *Store) GetJobByInfoHash(ctx context.Context, infohash string) (Job, bool, error) {
	h := strings.ToLower(strings.TrimSpace(infohash))
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, false, err
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE infohash = ?`, h)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

func (s *Store) GetJob(ctx context.Context, id string) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, false, err
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

// ListJobs returns all jobs ordered newest first.
func (s *Store) ListJobs(ctx context.Context) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs ORDER BY added_ms DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ListQueuedFIFO returns runnable queued jobs in FIFO order.
func (s *Store) ListQueuedFIFO(ctx context.Context) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE wanted = 'run' AND phase = 'queued' ORDER BY added_ms ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ListFiles returns all files for a job ordered by original file_idx.
func (s *Store) ListFiles(ctx context.Context, jobID string) ([]JobFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT job_id, file_idx, relative_path, byte_length, selected, work_id, episode_key, sha256
		FROM job_files WHERE job_id = ? ORDER BY file_idx ASC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobFile
	for rows.Next() {
		var f JobFile
		var sel int
		var workID, epKey, sha sql.NullString
		if err := rows.Scan(&f.JobID, &f.FileIdx, &f.RelativePath, &f.ByteLength, &sel, &workID, &epKey, &sha); err != nil {
			return nil, err
		}
		f.Selected = sel == 1
		f.WorkID = workID.String
		f.EpisodeKey = epKey.String
		f.SHA256 = sha.String
		out = append(out, f)
	}
	return out, rows.Err()
}

// TransitionJob updates wanted/phase/error_code/generation strictly when current generation matches.
func (s *Store) TransitionJob(ctx context.Context, id string, expectedGen uint64, wanted, phase, errorCode string, bumpGen bool) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	newGen := expectedGen
	if bumpGen {
		newGen++
	}
	now := time.Now().UnixMilli()
	res, err := db.ExecContext(ctx, `
		UPDATE jobs
		SET generation = ?, wanted = ?, phase = ?, error_code = ?, updated_ms = ?
		WHERE id = ? AND generation = ?`,
		newGen, wanted, phase, nullStr(errorCode), now, id, expectedGen,
	)
	if err != nil {
		return Job{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var exists int
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE id = ?`, id).Scan(&exists)
		if exists == 0 {
			return Job{}, notFoundErr("transfer.store.transition")
		}
		return Job{}, conflictErr("transfer.store.transition", "任务状态已变化，请刷新后重试", "")
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, id)
	return scanJob(row)
}

// ReplaceJobFiles stores resolved torrent metadata files (e.g. after metadata fetch).
func (s *Store) ReplaceJobFiles(ctx context.Context, jobID string, expectedGen uint64, title string, files []JobFile) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE jobs SET title = CASE WHEN ? <> '' THEN ? ELSE title END, updated_ms = ?
		WHERE id = ? AND generation = ?`,
		title, title, time.Now().UnixMilli(), jobID, expectedGen,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return conflictErr("transfer.store.files", "任务代次已过期", "")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM job_files WHERE job_id = ?`, jobID); err != nil {
		return err
	}
	for _, f := range files {
		if err := insertJobFileTx(ctx, tx, jobID, f); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateSelection atomically updates selected file indices when phase is queued or paused
// and selection_rev matches expectedRev, bumping both generation and selection_rev.
func (s *Store) UpdateSelection(ctx context.Context, jobID string, expectedRev int, onlyFiles []int) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	if len(onlyFiles) == 0 {
		return Job{}, errs.New(errs.CategoryInput, "transfer.selection", "至少需要选择一个有效视频文件", "")
	}
	wantedSet := make(map[int]struct{}, len(onlyFiles))
	for _, idx := range onlyFiles {
		if idx < 0 {
			return Job{}, errs.New(errs.CategoryInput, "transfer.selection", "文件下标无效", "")
		}
		if _, dup := wantedSet[idx]; dup {
			return Job{}, errs.New(errs.CategoryInput, "transfer.selection", "文件列表包含重复项", "")
		}
		wantedSet[idx] = struct{}{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var phase string
	var curRev int
	var curGen uint64
	err = tx.QueryRowContext(ctx, `SELECT phase, selection_rev, generation FROM jobs WHERE id = ?`, jobID).Scan(&phase, &curRev, &curGen)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, notFoundErr("transfer.selection")
	}
	if err != nil {
		return Job{}, err
	}
	if phase != PhaseQueued && phase != PhasePaused {
		return Job{}, conflictErr("transfer.selection", "当前阶段不允许修改选集", "请先暂停任务后再修改选集")
	}
	if curRev != expectedRev {
		return Job{}, conflictErr("transfer.selection", "选集版本已过期，请刷新后重试", "")
	}

	// Verify every requested index exists for this job.
	rows, err := tx.QueryContext(ctx, `SELECT file_idx FROM job_files WHERE job_id = ?`, jobID)
	if err != nil {
		return Job{}, err
	}
	existing := map[int]struct{}{}
	for rows.Next() {
		var idx int
		if err := rows.Scan(&idx); err != nil {
			_ = rows.Close()
			return Job{}, err
		}
		existing[idx] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return Job{}, err
	}
	_ = rows.Close()
	for idx := range wantedSet {
		if _, ok := existing[idx]; !ok {
			return Job{}, errs.New(errs.CategoryInput, "transfer.selection", "选中的文件下标不存在", "")
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE job_files SET selected = 0 WHERE job_id = ?`, jobID); err != nil {
		return Job{}, err
	}
	for idx := range wantedSet {
		if _, err := tx.ExecContext(ctx, `UPDATE job_files SET selected = 1 WHERE job_id = ? AND file_idx = ?`, jobID, idx); err != nil {
			return Job{}, err
		}
	}
	newRev := curRev + 1
	newGen := curGen + 1
	res, err := tx.ExecContext(ctx, `
		UPDATE jobs SET selection_rev = ?, generation = ?, updated_ms = ?
		WHERE id = ? AND generation = ? AND selection_rev = ?`,
		newRev, newGen, time.Now().UnixMilli(), jobID, curGen, expectedRev,
	)
	if err != nil {
		return Job{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Job{}, conflictErr("transfer.selection", "选集更新冲突，请刷新后重试", "")
	}
	row := tx.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, jobID)
	updated, err := scanJob(row)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return updated, nil
}

// BeginCommit atomically persists verified SHA-256 digests, planned deliveries,
// transitions eligible jobs into phase='committing', and increments generation.
func (s *Store) BeginCommit(ctx context.Context, jobID string, expectedGen uint64, fileHashes map[int]string, deliveries []Delivery) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE jobs SET phase = ?, generation = generation + 1, error_code = NULL, updated_ms = ?
		WHERE id = ? AND generation = ?
		  AND phase IN ('verified','committing','downloading','checking','paused','queued')`,
		PhaseCommitting, time.Now().UnixMilli(), jobID, expectedGen,
	)
	if err != nil {
		return Job{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Job{}, conflictErr("transfer.commit", "任务代次或阶段已变化，无法开始提交", "")
	}
	for idx, hash := range fileHashes {
		if _, err := tx.ExecContext(ctx, `UPDATE job_files SET sha256 = ? WHERE job_id = ? AND file_idx = ?`, hash, jobID, idx); err != nil {
			return Job{}, err
		}
	}
	for _, d := range deliveries {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO deliveries (job_id, file_idx, temp_ref, target_ref, published_ref, step)
			VALUES (?,?,?,?,?,?)
			ON CONFLICT(job_id, file_idx) DO UPDATE SET
				temp_ref = excluded.temp_ref,
				target_ref = excluded.target_ref,
				published_ref = COALESCE(excluded.published_ref, deliveries.published_ref),
				step = excluded.step`,
			jobID, d.FileIdx, nullStr(d.TempRef), d.TargetRef, nullStr(d.PublishedRef), d.Step,
		)
		if err != nil {
			return Job{}, err
		}
	}
	row := tx.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, jobID)
	j, err := scanJob(row)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return j, nil
}

// ListDeliveries returns all deliveries for a job ordered by file_idx.
func (s *Store) ListDeliveries(ctx context.Context, jobID string) ([]Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT job_id, file_idx, temp_ref, target_ref, published_ref, step
		FROM deliveries WHERE job_id = ? ORDER BY file_idx ASC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var tempRef, pubRef sql.NullString
		if err := rows.Scan(&d.JobID, &d.FileIdx, &tempRef, &d.TargetRef, &pubRef, &d.Step); err != nil {
			return nil, err
		}
		d.TempRef = tempRef.String
		d.PublishedRef = pubRef.String
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpdateDeliveryStep advances a single file delivery row.
func (s *Store) UpdateDeliveryStep(ctx context.Context, jobID string, fileIdx int, tempRef, publishedRef, step string) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE deliveries SET temp_ref = ?, published_ref = ?, step = ?
		WHERE job_id = ? AND file_idx = ?`,
		nullStr(tempRef), nullStr(publishedRef), step, jobID, fileIdx,
	)
	return err
}

// MarkDone atomically transitions a committing job to done (seeding=0) with scan_pending=1.
func (s *Store) MarkDone(ctx context.Context, jobID string, expectedGen uint64) (Job, error) {
	return s.MarkDoneWithSeeding(ctx, jobID, expectedGen, false)
}

// MarkDoneWithSeeding atomically transitions a committing job to done with scan_pending=1,
// sets seeding flag, and increments generation so stale workers can never revert a finished job.
func (s *Store) MarkDoneWithSeeding(ctx context.Context, jobID string, expectedGen uint64, seeding bool) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	now := time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	res, err := db.ExecContext(ctx, `
		UPDATE jobs SET phase = ?, generation = generation + 1, error_code = NULL, updated_ms = ?, completed_ms = ?, scan_pending = 1, seeding = ?
		WHERE id = ? AND generation = ? AND phase = 'committing'`,
		PhaseDone, now, now, boolToInt(seeding), jobID, expectedGen,
	)
	if err != nil {
		return Job{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Job{}, conflictErr("transfer.done", "任务代次或阶段已变化", "")
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, jobID)
	return scanJob(row)
}

// ClearSeeding clears the seeding flag on a job without altering its done phase or uploaded_bytes.
func (s *Store) ClearSeeding(ctx context.Context, jobID string) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE jobs SET seeding = 0, updated_ms = ? WHERE id = ? AND seeding = 1`, time.Now().UnixMilli(), jobID)
	return err
}

// UpdateJobUploaded monotonically persists cumulative uploaded_bytes.
// Non-positive values never overwrite a persisted count.
func (s *Store) UpdateJobUploaded(ctx context.Context, jobID string, uploadedBytes int64) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if uploadedBytes <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE jobs SET uploaded_bytes = ?
		WHERE id = ? AND uploaded_bytes < ?`,
		uploadedBytes, jobID, uploadedBytes,
	)
	return err
}

// SetJobError records error_code only if the job is still at expectedGen and NOT in done/removing.
func (s *Store) SetJobError(ctx context.Context, jobID string, expectedGen uint64, errorCode string) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	res, err := db.ExecContext(ctx, `
		UPDATE jobs SET error_code = ?, updated_ms = ?
		WHERE id = ? AND generation = ? AND phase NOT IN ('done','removing')`,
		nullStr(errorCode), time.Now().UnixMilli(), jobID, expectedGen,
	)
	if err != nil {
		return Job{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Job{}, conflictErr("transfer.error", "任务状态已变化", "")
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, jobID)
	return scanJob(row)
}

// ClearScanPending clears scan_pending ONLY after the library confirms visibility.
func (s *Store) ClearScanPending(ctx context.Context, jobID string) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE jobs SET scan_pending = 0, error_code = CASE WHEN error_code = ? THEN NULL ELSE error_code END, updated_ms = ? WHERE id = ?`, ErrCodeScanPending, time.Now().UnixMilli(), jobID)
	return err
}

// SetScanPendingError records ERR_SCAN_PENDING on a done job whose scan_pending=1
// without affecting its done phase or generation.
func (s *Store) SetScanPendingError(ctx context.Context, jobID string) (Job, error) {
	if err := s.ensureWritable(); err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Job{}, err
	}
	if _, err := db.ExecContext(ctx, `UPDATE jobs SET error_code = ?, updated_ms = ? WHERE id = ? AND phase = 'done' AND scan_pending = 1`, ErrCodeScanPending, time.Now().UnixMilli(), jobID); err != nil {
		return Job{}, err
	}
	row := db.QueryRowContext(ctx, `SELECT `+s.jobSelectColumns()+` FROM jobs WHERE id = ?`, jobID)
	return scanJob(row)
}

// ListOtherJobTargetTopDirs returns NFC- and lowercase-normalized top-level
// entry names under root already claimed by other jobs' persisted deliveries.
func (s *Store) ListOtherJobTargetTopDirs(ctx context.Context, root, excludeJobID string) (map[string]struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	cleanRoot := filepath.Clean(root)
	rows, err := db.QueryContext(ctx, `
		SELECT d.target_ref
		FROM deliveries d
		JOIN jobs j ON j.id = d.job_id
		WHERE d.job_id != ? AND j.root = ?
	`, excludeJobID, cleanRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[string]struct{}{}
	for rows.Next() {
		var targetRef string
		if err := rows.Scan(&targetRef); err != nil {
			return nil, err
		}
		rel, rErr := filepath.Rel(cleanRoot, filepath.Clean(targetRef))
		if rErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		slash := filepath.ToSlash(rel)
		top := slash
		if idx := strings.IndexByte(slash, '/'); idx > 0 {
			top = slash[:idx]
		}
		used[strings.ToLower(norm.NFC.String(top))] = struct{}{}
	}
	return used, rows.Err()
}

// DeleteJob removes a job row (cascading to job_files and deliveries).
func (s *Store) DeleteJob(ctx context.Context, jobID string) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, jobID)
	return err
}

func scanJob(scanner interface{ Scan(dest ...any) error }) (Job, error) {
	var j Job
	var errCode sql.NullString
	var compMS sql.NullInt64
	var scanPending int
	var seeding int
	err := scanner.Scan(
		&j.ID, &j.InfoHash, &j.Generation, &j.Wanted, &j.Phase, &j.SourceKind, &j.SourceRef,
		&j.Title, &j.Root, &j.Staging, &j.DestinationKind, &j.SelectionRev, &errCode,
		&j.AddedMS, &j.UpdatedMS, &compMS, &scanPending, &j.BytesDone, &j.TotalBytes,
		&seeding, &j.UploadedBytes,
	)
	if err != nil {
		return Job{}, err
	}
	j.ErrorCode = errCode.String
	if compMS.Valid {
		v := compMS.Int64
		j.CompletedMS = &v
	}
	j.ScanPending = scanPending == 1
	j.Seeding = seeding == 1
	return j, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
