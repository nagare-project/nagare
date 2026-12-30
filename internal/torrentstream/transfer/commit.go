package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/text/unicode/norm"

	"github.com/nagare-project/nagare/internal/library"
)

const (
	ErrCodeDiskFull          = "ERR_DISK_FULL"
	ErrCodeForgetPending     = "ERR_FORGET_PENDING"
	ErrCodeTargetConflict    = "ERR_TARGET_CONFLICT"
	ErrCodeRecoveryRequired  = "ERR_RECOVERY_REQUIRED"
	ErrCodeOwnershipConflict = "ERR_OWNERSHIP_CONFLICT"
	ErrCodeCommitFailed      = "ERR_COMMIT_FAILED"
	ErrCodeScanPending       = "ERR_SCAN_PENDING"
	ErrCodeExportAuthRevoked = "ERR_EXPORT_AUTH_REVOKED"
)

var (
	errTargetConflict = errors.New(ErrCodeTargetConflict)
	errDiskFull       = errors.New(ErrCodeDiskFull)
	errForgetPending  = errors.New(ErrCodeForgetPending)
	errRecoveryReq    = errors.New(ErrCodeRecoveryRequired)

	validJobIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

func isWindowsReservedJobID(s string) bool {
	switch s {
	case "con", "prn", "aux", "nul",
		"com0", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt0", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return true
	default:
		return false
	}
}

// isValidJobID restricts job IDs to a single safe lowercase path segment matching
// nagare-rqbit's validation rules across Unix and Windows.
func isValidJobID(id string) bool {
	return validJobIDRe.MatchString(id) && !isWindowsReservedJobID(id)
}

// DeliveryExporter abstracts final publication so local filesystem and Android SAF
// share the exact same pre-commit verification, SQLite state machine, and retry logic.
type DeliveryExporter interface {
	Export(ctx context.Context, job Job, files []JobFile, deliveries []Delivery, st *Store) ([]Delivery, error)
}

// CommitDeps supplies the collaborators needed by CommitJob and Reconcile.
type CommitDeps struct {
	Store                   *Store
	Engine                  EngineAdapter
	StagingBaseDir          string
	IncludeDownloadsAndWait func(ctx context.Context, root string) error
	VolumeSpace             func(dir string) (totalBytes, freeBytes int64, err error)
	ReservedBytes           func() int64
	Exporter                DeliveryExporter
	ForceCrossVolume        bool
	// SeedAfterDownload reports whether completed jobs should keep seeding.
	// nil defaults to false for standalone callers.
	SeedAfterDownload func() bool
	// IsSuspended reports whether the transfer manager is suspended.
	IsSuspended func() bool
	// CanStartSeeding checks the active seeding concurrency cap before calling Engine.Start.
	CanStartSeeding func(job Job) bool
	// OnSeedingStart is called when CommitJob prepares to start a seeding job (resets upload baseline).
	OnSeedingStart func(jobID string, engID int)
	// OnSeedingFailed rolls back active seeding bookkeeping if Engine.Start fails.
	OnSeedingFailed func(jobID string)
	// AfterStep is an optional fault-injection hook invoked after durable commit checkpoints.
	AfterStep func(step string, jobID string, fileIdx int) error
}

func (d CommitDeps) seedAfterDownload() bool {
	return d.SeedAfterDownload != nil && d.SeedAfterDownload()
}

func (d CommitDeps) isSuspended() bool {
	return d.IsSuspended != nil && d.IsSuspended()
}

func (d CommitDeps) canStartSeeding(job Job) bool {
	return d.CanStartSeeding == nil || d.CanStartSeeding(job)
}

func (d CommitDeps) volumeSpaceFn() func(string) (int64, int64, error) {
	if d.VolumeSpace != nil {
		return d.VolumeSpace
	}
	return VolumeSpace
}

func (d CommitDeps) reservedBytes() int64 {
	if d.ReservedBytes != nil {
		return max(d.ReservedBytes(), 0)
	}
	return 0
}

func (d CommitDeps) stagingBase() string {
	if d.StagingBaseDir != "" {
		return filepath.Clean(d.StagingBaseDir)
	}
	if d.Store != nil {
		return filepath.Join(filepath.Dir(d.Store.dbPath), "jobs")
	}
	return ""
}

func (d CommitDeps) checkStep(step, jobID string, fileIdx int) error {
	if d.AfterStep != nil {
		return d.AfterStep(step, jobID, fileIdx)
	}
	return nil
}

// checkRootRelNoSymlink verifies every path component of rel inside r is NOT a symlink
// (os.Root already blocks escapes outside r; this also rejects in-root symlinks).
func checkRootRelNoSymlink(r *os.Root, rel string) error {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return fmt.Errorf("invalid relative path segment")
		}
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		info, err := r.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if errors.Is(err, syscall.ENOTDIR) {
				return fmt.Errorf("%w: existing file blocks directory path", errTargetConflict)
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink entry")
		}
	}
	return nil
}

func ensureRootDirNoSymlink(r *os.Root, rootAbs string, rel string, perm os.FileMode) error {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return fmt.Errorf("invalid relative path segment")
		}
		parentRel := cur
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		info, err := r.Lstat(cur)
		created := false
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				if errors.Is(err, syscall.ENOTDIR) {
					return fmt.Errorf("%w: existing file blocks directory path", errTargetConflict)
				}
				return err
			}
			if mErr := r.Mkdir(cur, perm); mErr != nil && !errors.Is(mErr, fs.ErrExist) {
				if errors.Is(mErr, syscall.ENOTDIR) {
					return fmt.Errorf("%w: existing file blocks directory path", errTargetConflict)
				}
				return mErr
			} else if mErr == nil {
				created = true
			}
			// Re-verify newly created entry is a real directory.
			info, err = r.Lstat(cur)
			if err != nil {
				return err
			}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink directory")
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: existing non-directory blocks folder creation", errTargetConflict)
		}
		if created && rootAbs != "" {
			parentAbs := rootAbs
			if parentRel != "" {
				parentAbs = filepath.Join(rootAbs, filepath.FromSlash(parentRel))
			}
			if sErr := syncDir(parentAbs); sErr != nil {
				return sErr
			}
		}
	}
	return nil
}

// hashRootFileSHA256 verifies every component of rel inside r is non-symlink,
// opens the regular file confined to r, verifies descriptor identity matches lstat,
// checks exact byte length, and computes its lowercase hex SHA-256 digest.
func hashRootFileSHA256(r *os.Root, rel string, expectedLen int64) (string, error) {
	if err := checkRootRelNoSymlink(r, rel); err != nil {
		return "", err
	}
	linfo, err := r.Lstat(rel)
	if err != nil {
		return "", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing symlink file")
	}
	if !linfo.Mode().IsRegular() {
		return "", fmt.Errorf("expected regular file")
	}
	f, err := r.Open(rel)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return "", fmt.Errorf("file changed during verification")
	}
	if expectedLen >= 0 && finfo.Size() != expectedLen {
		return "", fmt.Errorf("size mismatch: got %d want %d", finfo.Size(), expectedLen)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashFileSHA256 validates a standalone path (used by tests and callers with absolute paths).
func hashFileSHA256(path string, expectedLen int64) (string, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if err := checkNoSymlinkPath(dir); err != nil {
		return "", err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	return hashRootFileSHA256(r, base, expectedLen)
}

// checkDiskBudget enforces max(5% volume, 200 MiB) + pending + reserved + tempCopy.
func checkDiskBudget(spaceFn func(string) (int64, int64, error), dir string, pending, reserved, tempCopy int64) error {
	total, free, err := spaceFn(dir)
	if err != nil {
		return fmt.Errorf("check free space failed: %w", err)
	}
	need := RequiredFreeBytes(total, pending, reserved, tempCopy)
	if free < need {
		return fmt.Errorf("%w: free=%d need=%d", errDiskFull, free, need)
	}
	return nil
}

func validateJobStagingAndRoot(stagingBase string, j Job) error {
	if !isValidJobID(j.ID) {
		return fmt.Errorf("invalid job id")
	}
	if j.Root == "" || !filepath.IsAbs(j.Root) || strings.ContainsRune(j.Root, '\x00') {
		return fmt.Errorf("invalid job root")
	}
	if j.Staging == "" || !filepath.IsAbs(j.Staging) || strings.ContainsRune(j.Staging, '\x00') {
		return fmt.Errorf("invalid job staging")
	}
	if stagingBase != "" {
		expected := filepath.Join(filepath.Clean(stagingBase), j.ID, "payload")
		if filepath.Clean(j.Staging) != expected {
			return fmt.Errorf("staging path outside owned base")
		}
	}
	if pathsOverlap(j.Root, filepath.Dir(j.Staging)) {
		return fmt.Errorf("job root overlaps staging dir")
	}
	return nil
}

// validateDeliveryRefs ensures temp_ref is strictly under `<root>/.nagare-incomplete/v2-<jobId>/`
// and target_ref is strictly under `<root>/`, returning safe root-relative slash paths.
func validateDeliveryRefs(job Job, d Delivery) (tempRel string, targetRel string, err error) {
	if !isValidJobID(job.ID) {
		return "", "", fmt.Errorf("invalid job id")
	}
	if strings.ContainsRune(job.Root, '\x00') {
		return "", "", fmt.Errorf("invalid job root")
	}
	root := filepath.Clean(job.Root)
	tempBase := filepath.Join(root, library.IncompleteDirName, "v2-"+job.ID)
	if d.TempRef == "" || !filepath.IsAbs(d.TempRef) {
		return "", "", fmt.Errorf("invalid temp_ref")
	}
	if d.TargetRef == "" || !filepath.IsAbs(d.TargetRef) {
		return "", "", fmt.Errorf("invalid target_ref")
	}
	relFromTemp, err := filepath.Rel(tempBase, filepath.Clean(d.TempRef))
	if err != nil || relFromTemp == "." || relFromTemp == ".." || strings.HasPrefix(relFromTemp, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("temp_ref outside job temp dir")
	}
	relFromTempSlash := filepath.ToSlash(relFromTemp)
	cleanTempRel, err := SanitizeRelativePath(relFromTempSlash)
	if err != nil || cleanTempRel != relFromTempSlash {
		return "", "", fmt.Errorf("unsafe temp_ref relative path")
	}
	tempRel = filepath.ToSlash(filepath.Join(library.IncompleteDirName, "v2-"+job.ID, cleanTempRel))

	relTarget, err := filepath.Rel(root, filepath.Clean(d.TargetRef))
	if err != nil || relTarget == "." || relTarget == ".." || strings.HasPrefix(relTarget, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("target_ref outside job root")
	}
	relTargetSlash := filepath.ToSlash(relTarget)
	cleanTargetRel, err := SanitizeRelativePath(relTargetSlash)
	if err != nil || cleanTargetRel != relTargetSlash {
		return "", "", fmt.Errorf("unsafe target_ref relative path")
	}
	top := cleanTargetRel
	if idx := strings.IndexByte(cleanTargetRel, '/'); idx > 0 {
		top = cleanTargetRel[:idx]
	}
	if strings.HasPrefix(top, ".") || strings.EqualFold(top, library.IncompleteDirName) {
		return "", "", fmt.Errorf("target_ref cannot use hidden or incomplete directory")
	}
	targetRel = cleanTargetRel
	return tempRel, targetRel, nil
}

func selectedJobFiles(files []JobFile) []JobFile {
	out := make([]JobFile, 0, len(files))
	for _, f := range files {
		if f.Selected {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FileIdx < out[j].FileIdx })
	return out
}

func sanitizeSelectedFiles(selected []JobFile) error {
	for _, f := range selected {
		if _, err := SanitizeRelativePath(f.RelativePath); err != nil {
			return fmt.Errorf("invalid relative path for file %d", f.FileIdx)
		}
	}
	return nil
}

func pickUniqueJobFolder(ctx context.Context, st *Store, job Job, baseFolder string) string {
	used := map[string]struct{}{}
	if st != nil {
		if dbUsed, err := st.ListOtherJobTargetTopDirs(ctx, job.Root, job.ID); err == nil {
			for k := range dbUsed {
				used[k] = struct{}{}
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Clean(job.Root)); err == nil {
		for _, e := range entries {
			used[strings.ToLower(norm.NFC.String(e.Name()))] = struct{}{}
		}
	}
	for i := 1; i <= maxNumberedFolderTries; i++ {
		cand := NumberedFolderName(baseFolder, i)
		key := strings.ToLower(norm.NFC.String(cand))
		if _, taken := used[key]; !taken {
			return cand
		}
	}
	// Deterministic unique fallback if 1..999 are all occupied.
	suffix := job.ID
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-8:]
	}
	return fmt.Sprintf("%s-%s", baseFolder, suffix)
}

func planLocalDeliveries(ctx context.Context, st *Store, job Job, allFiles []JobFile, selected []JobFile) ([]Delivery, error) {
	relInputs := make([]string, len(selected))
	for i, f := range selected {
		relInputs[i] = f.RelativePath
	}
	resolvedTargets, err := ResolveUniqueTargetPaths(relInputs)
	if err != nil {
		return nil, err
	}
	folder := ResolveJobFolder(job, allFiles, selected, resolvedTargets)
	if folder != "" {
		folder = pickUniqueJobFolder(ctx, st, job, folder)
	}
	tempBase := filepath.Join(filepath.Clean(job.Root), library.IncompleteDirName, "v2-"+job.ID)
	deliveries := make([]Delivery, len(selected))
	for i, f := range selected {
		targetRel := resolvedTargets[i]
		if folder != "" {
			targetRel = filepath.Join(folder, targetRel)
		}
		deliveries[i] = Delivery{
			JobID:   job.ID,
			FileIdx: f.FileIdx,
			// TempRef stays directly under v2-<jobId>/ to keep staging paths short on Windows.
			TempRef:   filepath.Join(tempBase, resolvedTargets[i]),
			TargetRef: filepath.Join(filepath.Clean(job.Root), targetRel),
			Step:      DeliveryPlanned,
		}
	}
	return deliveries, nil
}

type persistedForgetter interface {
	ForgetPersisted(ctx context.Context, infohash string, gen uint64) error
}

func forgetAndConfirm(ctx context.Context, engine EngineAdapter, job Job) error {
	if engine == nil {
		return nil
	}
	engID, exists, err := engine.Exists(ctx, job.InfoHash)
	if err != nil {
		return fmt.Errorf("%w: %v", errForgetPending, err)
	}
	if exists {
		if err := engine.Forget(ctx, engID, job.InfoHash, job.Generation); err != nil {
			return fmt.Errorf("%w: %v", errForgetPending, err)
		}
		_, stillThere, err := engine.Exists(ctx, job.InfoHash)
		if err != nil || stillThere {
			return fmt.Errorf("%w: torrent still present after forget", errForgetPending)
		}
	}
	if pf, ok := engine.(persistedForgetter); ok {
		if err := pf.ForgetPersisted(ctx, job.InfoHash, job.Generation); err != nil {
			return fmt.Errorf("%w: %v", errForgetPending, err)
		}
	}
	return nil
}

// LocalExporter stages verified files inside `<root>/.nagare-incomplete/v2-<jobId>/`,
// then publishes them into final target paths without overwriting any existing file.
type LocalExporter struct {
	ForceCrossVolume bool
	VolumeSpace      func(dir string) (totalBytes, freeBytes int64, err error)
	ReservedBytes    func() int64
	AfterStep        func(step string, jobID string, fileIdx int) error
}

func (e *LocalExporter) Export(ctx context.Context, job Job, files []JobFile, deliveries []Delivery, st *Store) ([]Delivery, error) {
	if !isValidJobID(job.ID) {
		return deliveries, fmt.Errorf("invalid job id")
	}
	fileByIdx := make(map[int]JobFile, len(files))
	for _, f := range files {
		if _, err := SanitizeRelativePath(f.RelativePath); err != nil {
			return deliveries, fmt.Errorf("invalid relative path for file %d", f.FileIdx)
		}
		fileByIdx[f.FileIdx] = f
	}
	// Ensure deliveries cover every selected file.
	deliveryByIdx := make(map[int]Delivery, len(deliveries))
	for _, d := range deliveries {
		deliveryByIdx[d.FileIdx] = d
	}
	for _, f := range files {
		if f.Selected {
			if _, ok := deliveryByIdx[f.FileIdx]; !ok {
				return deliveries, fmt.Errorf("%w: missing delivery entry for file %d", errRecoveryReq, f.FileIdx)
			}
		}
	}

	rootDir := filepath.Clean(job.Root)
	if err := checkNoSymlinkPath(rootDir); err != nil {
		return deliveries, err
	}
	if err := checkNoSymlinkPath(job.Staging); err != nil {
		return deliveries, err
	}
	targetRoot, err := os.OpenRoot(rootDir)
	if err != nil {
		return deliveries, err
	}
	defer func() { _ = targetRoot.Close() }()

	stagingRoot, err := os.OpenRoot(job.Staging)
	if err != nil {
		return deliveries, err
	}
	defer func() { _ = stagingRoot.Close() }()

	tempPrefix := filepath.ToSlash(filepath.Join(library.IncompleteDirName, "v2-"+job.ID))
	if err := ensureRootDirNoSymlink(targetRoot, rootDir, tempPrefix, 0o700); err != nil {
		return deliveries, err
	}

	spaceFn := e.VolumeSpace
	if spaceFn == nil {
		spaceFn = VolumeSpace
	}
	reserved := int64(0)
	if e.ReservedBytes != nil {
		reserved = max(e.ReservedBytes(), 0)
	}

	out := append([]Delivery(nil), deliveries...)
	for i := range out {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		d := &out[i]
		f, ok := fileByIdx[d.FileIdx]
		if !ok {
			return out, fmt.Errorf("%w: missing file metadata for %d", errRecoveryReq, d.FileIdx)
		}
		if f.SHA256 == "" {
			return out, fmt.Errorf("%w: missing expected sha256 for file %d", errRecoveryReq, d.FileIdx)
		}
		tempRel, targetRel, err := validateDeliveryRefs(job, *d)
		if err != nil {
			return out, fmt.Errorf("%w: %v", errRecoveryReq, err)
		}
		srcRel := filepath.ToSlash(filepath.Clean(f.RelativePath))

		// Always verify target first: if present and matching, mark published idempotently;
		// if present and non-matching or symlink, NEVER overwrite.
		if err := checkRootRelNoSymlink(targetRoot, targetRel); err != nil {
			if errors.Is(err, errTargetConflict) {
				return out, err
			}
			return out, fmt.Errorf("%w: refusing symlink target %q", errTargetConflict, filepath.Base(targetRel))
		}
		if _, statErr := targetRoot.Lstat(targetRel); statErr == nil {
			gotSHA, hashErr := hashRootFileSHA256(targetRoot, targetRel, f.ByteLength)
			if hashErr != nil || !strings.EqualFold(gotSHA, f.SHA256) {
				return out, fmt.Errorf("%w: existing target %q does not match verified digest", errTargetConflict, filepath.Base(targetRel))
			}
			if d.Step != DeliveryPublished || d.PublishedRef != d.TargetRef {
				d.PublishedRef = d.TargetRef
				d.Step = DeliveryPublished
				if err := st.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, d.PublishedRef, d.Step); err != nil {
					return out, err
				}
			}
			continue
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return out, statErr
		}

		// Target is absent: regardless of prior recorded step (including stale DeliveryChecked
		// or DeliveryPublished), verify temp exists and matches expected SHA-256; otherwise
		// re-stage from intact source.
		if err := checkRootRelNoSymlink(targetRoot, tempRel); err != nil {
			return out, err
		}
		tempValid := false
		if _, statErr := targetRoot.Lstat(tempRel); statErr == nil {
			if gotSHA, hashErr := hashRootFileSHA256(targetRoot, tempRel, f.ByteLength); hashErr == nil && strings.EqualFold(gotSHA, f.SHA256) {
				tempValid = true
			} else {
				// Partial/corrupt temp owned by this job inside v2-<jobId>: remove before re-staging.
				if rmErr := targetRoot.Remove(tempRel); rmErr != nil {
					return out, rmErr
				}
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return out, statErr
		}

		if !tempValid {
			if err := checkRootRelNoSymlink(stagingRoot, srcRel); err != nil {
				return out, err
			}
			if _, statErr := stagingRoot.Lstat(srcRel); statErr != nil {
				return out, fmt.Errorf("%w: source missing for file %d", errRecoveryReq, d.FileIdx)
			}
			if err := st.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, "", DeliveryCopying); err != nil {
				return out, err
			}
			d.Step = DeliveryCopying
			d.PublishedRef = ""
			if err := ensureRootDirNoSymlink(targetRoot, rootDir, filepath.ToSlash(filepath.Dir(tempRel)), 0o700); err != nil {
				return out, err
			}
			if err := stageNoReplace(stagingRoot, srcRel, targetRoot, tempRel, job.Staging, rootDir, f.SHA256, f.ByteLength, e.ForceCrossVolume, spaceFn, reserved); err != nil {
				return out, err
			}
			if e.AfterStep != nil {
				if err := e.AfterStep("after_stage_file", job.ID, d.FileIdx); err != nil {
					return out, err
				}
			}
		}
		if d.Step != DeliveryChecked {
			if err := st.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, "", DeliveryChecked); err != nil {
				return out, err
			}
			d.Step = DeliveryChecked
			if e.AfterStep != nil {
				if err := e.AfterStep("after_checked_file", job.ID, d.FileIdx); err != nil {
					return out, err
				}
			}
		}

		// Re-verify temp SHA-256 right before publishing (defense against external tampering).
		if gotSHA, hashErr := hashRootFileSHA256(targetRoot, tempRel, f.ByteLength); hashErr != nil || !strings.EqualFold(gotSHA, f.SHA256) {
			return out, fmt.Errorf("%w: staged file verification failed for %q", errRecoveryReq, filepath.Base(targetRel))
		}

		// Publish tempRel -> targetRel inside targetRoot without overwriting existing files.
		if err := ensureRootDirNoSymlink(targetRoot, rootDir, filepath.ToSlash(filepath.Dir(targetRel)), 0o755); err != nil {
			return out, err
		}
		if err := publishNoReplace(targetRoot, tempRel, targetRel, rootDir, f.SHA256, f.ByteLength, e.ForceCrossVolume, spaceFn, reserved); err != nil {
			if errors.Is(err, os.ErrExist) {
				gotSHA, hashErr := hashRootFileSHA256(targetRoot, targetRel, f.ByteLength)
				if hashErr == nil && strings.EqualFold(gotSHA, f.SHA256) {
					d.PublishedRef = d.TargetRef
					d.Step = DeliveryPublished
					if uErr := st.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, d.PublishedRef, d.Step); uErr != nil {
						return out, uErr
					}
					continue
				}
				return out, fmt.Errorf("%w: target %q already exists", errTargetConflict, filepath.Base(targetRel))
			}
			return out, err
		}
		d.PublishedRef = d.TargetRef
		d.Step = DeliveryPublished
		if err := st.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, d.PublishedRef, d.Step); err != nil {
			return out, err
		}
		if e.AfterStep != nil {
			if err := e.AfterStep("after_publish_file", job.ID, d.FileIdx); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

func stageNoReplace(
	srcRoot *os.Root, srcRel string,
	dstRoot *os.Root, dstRel string,
	srcAbsRoot, dstAbsRoot string,
	expectedSHA string, expectedLen int64,
	forceCopy bool,
	spaceFn func(string) (int64, int64, error),
	reserved int64,
) error {
	if err := checkRootRelNoSymlink(srcRoot, srcRel); err != nil {
		return err
	}
	if err := checkRootRelNoSymlink(dstRoot, dstRel); err != nil {
		return err
	}
	dstFull := filepath.Join(dstAbsRoot, filepath.FromSlash(dstRel))
	srcFull := filepath.Join(srcAbsRoot, filepath.FromSlash(srcRel))
	if !forceCopy && sameDevice(srcAbsRoot, dstAbsRoot) {
		if err := os.Link(srcFull, dstFull); err == nil {
			if err := syncDir(filepath.Dir(dstFull)); err != nil {
				_ = dstRoot.Remove(dstRel)
				return err
			}
			got, err := hashRootFileSHA256(dstRoot, dstRel, expectedLen)
			if err != nil || !strings.EqualFold(got, expectedSHA) {
				_ = dstRoot.Remove(dstRel)
				return fmt.Errorf("staged link verification failed for %q", filepath.Base(dstRel))
			}
			return nil
		} else if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		// Fallback to copy on filesystems without hard-link support: check disk budget first.
		if err := checkDiskBudget(spaceFn, dstAbsRoot, 0, reserved, expectedLen); err != nil {
			return err
		}
	}
	return copyRootFileExclusiveVerify(srcRoot, srcRel, dstRoot, dstRel, dstAbsRoot, expectedSHA, expectedLen)
}

func publishNoReplace(
	root *os.Root, tempRel, targetRel, absRoot string,
	expectedSHA string, expectedLen int64,
	forceCopy bool,
	spaceFn func(string) (int64, int64, error),
	reserved int64,
) error {
	if err := checkRootRelNoSymlink(root, tempRel); err != nil {
		return err
	}
	if err := checkRootRelNoSymlink(root, targetRel); err != nil {
		return fmt.Errorf("%w: refusing symlink target %q", errTargetConflict, filepath.Base(targetRel))
	}
	if _, err := root.Lstat(targetRel); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !forceCopy {
		if err := root.Link(tempRel, targetRel); err == nil {
			targetFull := filepath.Join(absRoot, filepath.FromSlash(targetRel))
			if err := syncDir(filepath.Dir(targetFull)); err != nil {
				_ = root.Remove(targetRel)
				return err
			}
			return nil
		} else if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		// Fallback copy requires free space check.
		if err := checkDiskBudget(spaceFn, absRoot, 0, reserved, expectedLen); err != nil {
			return err
		}
	}
	return copyRootFileExclusiveVerify(root, tempRel, root, targetRel, absRoot, expectedSHA, expectedLen)
}

func copyRootFileExclusiveVerify(
	srcRoot *os.Root, srcRel string,
	dstRoot *os.Root, dstRel string,
	dstAbsRoot string,
	expectedSHA string, expectedLen int64,
) error {
	if err := checkRootRelNoSymlink(srcRoot, srcRel); err != nil {
		return err
	}
	linfo, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return fmt.Errorf("source is not a regular file")
	}
	in, err := srcRoot.Open(srcRel)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	finfo, err := in.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return fmt.Errorf("source file changed before copy")
	}

	out, err := dstRoot.OpenFile(dstRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = dstRoot.Remove(dstRel)
		return errors.Join(copyErr, syncErr, closeErr)
	}
	dstFull := filepath.Join(dstAbsRoot, filepath.FromSlash(dstRel))
	if err := syncDir(filepath.Dir(dstFull)); err != nil {
		_ = dstRoot.Remove(dstRel)
		return err
	}
	got, err := hashRootFileSHA256(dstRoot, dstRel, expectedLen)
	if err != nil {
		_ = dstRoot.Remove(dstRel)
		return err
	}
	if !strings.EqualFold(got, expectedSHA) {
		_ = dstRoot.Remove(dstRel)
		return fmt.Errorf("sha256 mismatch after copy for %q", filepath.Base(dstRel))
	}
	return nil
}

// CommitJob executes the full safe commit protocol (Plan Section 4.3):
// budget check -> pause -> SHA-256 manifest -> BeginCommit tx -> Forget+confirm ->
// export (stage+publish no-replace) -> MarkDone(scan_pending=1) ->
// IncludeDownloadsAndWait -> ClearScanPending -> owned staging cleanup.
func CommitJob(ctx context.Context, jobID string, deps CommitDeps) (Job, error) {
	if deps.Store == nil {
		return Job{}, errors.New("transfer commit requires store")
	}
	job, ok, err := deps.Store.GetJob(ctx, jobID)
	if err != nil {
		return Job{}, err
	}
	if !ok {
		return Job{}, notFoundErr("transfer.commit")
	}
	if job.Phase == PhaseDone {
		return finalizeDoneJob(ctx, job, deps)
	}
	// Reject illegal starting phases (e.g. removing, failed, metadata, queued, paused).
	switch job.Phase {
	case PhaseVerified, PhaseCommitting, PhaseDownloading, PhaseChecking:
	default:
		return job, conflictErr("transfer.commit", "当前阶段不允许执行提交", "")
	}
	if err := validateJobStagingAndRoot(deps.stagingBase(), job); err != nil {
		return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
	}
	files, err := deps.Store.ListFiles(ctx, job.ID)
	if err != nil {
		return job, err
	}
	selected := selectedJobFiles(files)
	if len(selected) == 0 {
		return setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired), fmt.Errorf("%w: no selected files", errRecoveryReq)
	}
	if err := sanitizeSelectedFiles(selected); err != nil {
		return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
	}

	var deliveries []Delivery
	pausedInStep1 := false
	if job.Phase != PhaseCommitting {
		var totalSelectedBytes int64
		for _, f := range selected {
			totalSelectedBytes = satAddInt64(totalSelectedBytes, max(f.ByteLength, 0))
		}
		if err := checkNoSymlinkPath(job.Staging); err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
		}
		if err := checkNoSymlinkPath(job.Root); err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
		}
		tempCopy := totalSelectedBytes
		if !deps.ForceCrossVolume && sameDevice(job.Staging, job.Root) {
			tempCopy = 0
		}
		spaceFn := deps.volumeSpaceFn()
		if err := checkDiskBudget(spaceFn, job.Root, 0, deps.reservedBytes(), tempCopy); err != nil {
			code := ErrCodeCommitFailed
			if errors.Is(err, errDiskFull) {
				code = ErrCodeDiskFull
			}
			return setCommitError(ctx, deps.Store, job, code), err
		}
		if err := checkDiskBudget(spaceFn, job.Staging, 0, deps.reservedBytes(), 0); err != nil {
			code := ErrCodeCommitFailed
			if errors.Is(err, errDiskFull) {
				code = ErrCodeDiskFull
			}
			return setCommitError(ctx, deps.Store, job, code), err
		}

		// Pause engine before hashing so no writer mutates files while checksumming.
		if deps.Engine != nil {
			engID, exists, exErr := deps.Engine.Exists(ctx, job.InfoHash)
			if exErr != nil {
				return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), exErr
			}
			if exists {
				if err := deps.Engine.Pause(ctx, engID, job.InfoHash, job.Generation); err != nil {
					return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
				}
				pausedInStep1 = true
			}
		}

		// Verify byte lengths and compute full SHA-256 manifest confined to staging os.Root.
		stagingRoot, err := os.OpenRoot(job.Staging)
		if err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired), fmt.Errorf("%w: open staging root failed", errRecoveryReq)
		}
		hashes := make(map[int]string, len(selected))
		for i := range selected {
			f := &selected[i]
			srcRel := filepath.ToSlash(filepath.Clean(f.RelativePath))
			sum, hErr := hashRootFileSHA256(stagingRoot, srcRel, f.ByteLength)
			if hErr != nil {
				_ = stagingRoot.Close()
				return setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired), fmt.Errorf("%w: verify file %d failed", errRecoveryReq, f.FileIdx)
			}
			f.SHA256 = sum
			hashes[f.FileIdx] = sum
		}
		_ = stagingRoot.Close()

		deliveries, err = planLocalDeliveries(ctx, deps.Store, job, files, selected)
		if err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
		}
		job, err = deps.Store.BeginCommit(ctx, job.ID, job.Generation, hashes, deliveries)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return setCommitError(ctx, deps.Store, job, ErrCodeTargetConflict), fmt.Errorf("%w: delivery target already claimed by another job", errTargetConflict)
			}
			return job, err
		}
		if err := deps.checkStep("after_begin_commit", job.ID, -1); err != nil {
			return job, err
		}
	} else {
		deliveries, err = deps.Store.ListDeliveries(ctx, job.ID)
		if err != nil {
			return job, err
		}
		if len(deliveries) == 0 {
			if err := checkNoSymlinkPath(job.Staging); err != nil {
				return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
			}
			if err := checkNoSymlinkPath(job.Root); err != nil {
				return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
			}
			deliveries, err = planLocalDeliveries(ctx, deps.Store, job, files, selected)
			if err != nil {
				return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
			}
			hashes := make(map[int]string, len(selected))
			for _, f := range selected {
				if f.SHA256 == "" {
					return setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired), fmt.Errorf("%w: missing sha256 for file %d", errRecoveryReq, f.FileIdx)
				}
				hashes[f.FileIdx] = f.SHA256
			}
			job, err = deps.Store.BeginCommit(ctx, job.ID, job.Generation, hashes, deliveries)
			if err != nil {
				if isUniqueConstraintErr(err) {
					return setCommitError(ctx, deps.Store, job, ErrCodeTargetConflict), fmt.Errorf("%w: delivery target already claimed by another job", errTargetConflict)
				}
				return job, err
			}
		}
	}

	// Step 2: When seeding is disabled, Forget from engine before Export.
	// When seeding is enabled, keep the torrent registered and paused through Export.
	wantSeed := deps.seedAfterDownload()
	forgotten := false
	if !wantSeed {
		if err := forgetAndConfirm(ctx, deps.Engine, job); err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeForgetPending), err
		}
		forgotten = true
		if err := deps.checkStep("after_forget", job.ID, -1); err != nil {
			return job, err
		}
	} else if deps.Engine != nil && !pausedInStep1 {
		if engID, exists, exErr := deps.Engine.Exists(ctx, job.InfoHash); exErr != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), exErr
		} else if exists {
			st, stOK, stErr := deps.Engine.Stats(ctx, engID)
			if stErr != nil || !stOK || st.EngineState != "paused" {
				if err := deps.Engine.Pause(ctx, engID, job.InfoHash, job.Generation); err != nil {
					return setCommitError(ctx, deps.Store, job, ErrCodeCommitFailed), err
				}
			}
		}
	}

	// Step 3: Export (local no-replace or Android SAF exporter).
	exporter := deps.Exporter
	if exporter == nil {
		exporter = &LocalExporter{
			ForceCrossVolume: deps.ForceCrossVolume,
			VolumeSpace:      deps.volumeSpaceFn(),
			ReservedBytes:    deps.ReservedBytes,
			AfterStep:        deps.AfterStep,
		}
	}
	if _, err := exporter.Export(ctx, job, selected, deliveries, deps.Store); err != nil {
		code := ErrCodeCommitFailed
		switch {
		case errors.Is(err, errTargetConflict):
			code = ErrCodeTargetConflict
		case errors.Is(err, errDiskFull):
			code = ErrCodeDiskFull
		case errors.Is(err, errRecoveryReq):
			code = ErrCodeRecoveryRequired
		}
		return setCommitError(ctx, deps.Store, job, code), err
	}

	// Re-check SeedAfterDownload after Export so toggling it off mid-export never leaves a seeding job.
	commitSeed := wantSeed && deps.seedAfterDownload()
	if !commitSeed && !forgotten {
		if err := forgetAndConfirm(ctx, deps.Engine, job); err != nil {
			return setCommitError(ctx, deps.Store, job, ErrCodeForgetPending), err
		}
		if err := deps.checkStep("after_forget", job.ID, -1); err != nil {
			return job, err
		}
	}

	// Step 4: MarkDone atomically with scan_pending=1 BEFORE cleaning temp/staging.
	job, err = deps.Store.MarkDoneWithSeeding(ctx, job.ID, job.Generation, commitSeed)
	if err != nil {
		return job, err
	}
	if err := deps.checkStep("after_mark_done", job.ID, -1); err != nil {
		return job, err
	}

	job, fErr := finalizeDoneJob(ctx, job, deps)
	if job.Seeding && deps.Engine != nil && !deps.isSuspended() {
		if engID, exists, exErr := deps.Engine.Exists(ctx, job.InfoHash); exErr == nil && exists && deps.canStartSeeding(job) {
			if deps.OnSeedingStart != nil {
				deps.OnSeedingStart(job.ID, engID)
			}
			if sErr := deps.Engine.Start(ctx, engID, job.InfoHash, job.Generation); sErr != nil {
				if deps.OnSeedingFailed != nil {
					deps.OnSeedingFailed(job.ID)
				}
				log.Printf("transfer: start seeding failed for %s: %v", job.ID, sErr)
			}
		}
	}
	return job, fErr
}

func finalizeDoneJob(ctx context.Context, job Job, deps CommitDeps) (Job, error) {
	if job.ScanPending && job.DestinationKind == DestLocal && deps.IncludeDownloadsAndWait != nil {
		if err := deps.IncludeDownloadsAndWait(ctx, job.Root); err != nil {
			// Keep scan_pending=1 so next restart retries scan confirmation.
			if updated, uErr := deps.Store.SetScanPendingError(ctx, job.ID); uErr == nil {
				return updated, err
			}
			job.ErrorCode = ErrCodeScanPending
			return job, err
		}
		if err := deps.Store.ClearScanPending(ctx, job.ID); err != nil {
			return job, err
		}
		job.ScanPending = false
		if job.ErrorCode == ErrCodeScanPending {
			job.ErrorCode = ""
		}
	}
	cleanupTempArtifacts(job)
	if !job.Seeding {
		cleanupStagingArtifacts(deps.stagingBase(), job)
	}
	return job, nil
}

func cleanupJobArtifacts(stagingBase string, job Job) {
	cleanupStagingArtifacts(stagingBase, job)
	cleanupTempArtifacts(job)
}

func cleanupStagingArtifacts(stagingBase string, job Job) {
	if !isValidJobID(job.ID) {
		return
	}
	// Remove owned private staging dir via confined parent check.
	if stagingBase != "" && job.Staging != "" && filepath.IsAbs(stagingBase) {
		cleanBase := filepath.Clean(stagingBase)
		expected := filepath.Join(cleanBase, job.ID, "payload")
		if filepath.Clean(job.Staging) == expected && !pathsOverlap(filepath.Dir(expected), job.Root) {
			if checkNoSymlinkPath(cleanBase) == nil {
				if baseRoot, err := os.OpenRoot(cleanBase); err == nil {
					if info, sErr := baseRoot.Lstat(job.ID); sErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
						_ = baseRoot.RemoveAll(job.ID)
					}
					_ = baseRoot.Close()
				}
			}
		}
	}
}

func cleanupTempArtifacts(job Job) {
	if !isValidJobID(job.ID) {
		return
	}
	// Remove `<root>/.nagare-incomplete/v2-<jobId>/` only after done, via confined os.Root.
	if job.Root != "" && filepath.IsAbs(job.Root) {
		cleanRoot := filepath.Clean(job.Root)
		if checkNoSymlinkPath(cleanRoot) == nil {
			if rootHandle, err := os.OpenRoot(cleanRoot); err == nil {
				if incInfo, iErr := rootHandle.Lstat(library.IncompleteDirName); iErr == nil && incInfo.IsDir() && incInfo.Mode()&os.ModeSymlink == 0 {
					tempRel := filepath.ToSlash(filepath.Join(library.IncompleteDirName, "v2-"+job.ID))
					if tInfo, tErr := rootHandle.Lstat(tempRel); tErr == nil && tInfo.IsDir() && tInfo.Mode()&os.ModeSymlink == 0 {
						_ = rootHandle.RemoveAll(tempRel)
					}
				}
				_ = rootHandle.Close()
			}
		}
	}
}

// verifySeedingStagingIntact confirms every selected file exists inside the confined
// `<stagingBase>/<jobID>/payload` root as a regular non-symlink file with exact byte
// length match, rejecting symlinks on `<stagingBase>`, `<jobID>`, `payload`, or any child.
func verifySeedingStagingIntact(stagingBase string, job Job, selected []JobFile) bool {
	if len(selected) == 0 {
		return false
	}
	if stagingBase == "" || !filepath.IsAbs(stagingBase) {
		return false
	}
	if err := validateJobStagingAndRoot(stagingBase, job); err != nil {
		return false
	}
	if err := sanitizeSelectedFiles(selected); err != nil {
		return false
	}
	cleanBase := filepath.Clean(stagingBase)
	if err := checkNoSymlinkPath(cleanBase); err != nil {
		return false
	}
	baseRoot, err := os.OpenRoot(cleanBase)
	if err != nil {
		return false
	}
	defer func() { _ = baseRoot.Close() }()

	relPayload := filepath.ToSlash(filepath.Join(job.ID, "payload"))
	if err := checkRootRelNoSymlink(baseRoot, relPayload); err != nil {
		return false
	}
	jobInfo, err := baseRoot.Lstat(job.ID)
	if err != nil || jobInfo.Mode()&os.ModeSymlink != 0 || !jobInfo.IsDir() {
		return false
	}
	payloadInfo, err := baseRoot.Lstat(relPayload)
	if err != nil || payloadInfo.Mode()&os.ModeSymlink != 0 || !payloadInfo.IsDir() {
		return false
	}
	stagingRoot, err := baseRoot.OpenRoot(relPayload)
	if err != nil {
		return false
	}
	defer func() { _ = stagingRoot.Close() }()
	for _, f := range selected {
		if f.ByteLength < 0 {
			return false
		}
		srcRel := filepath.ToSlash(filepath.Clean(f.RelativePath))
		if err := checkRootRelNoSymlink(stagingRoot, srcRel); err != nil {
			return false
		}
		linfo, err := stagingRoot.Lstat(srcRel)
		if err != nil {
			return false
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return false
		}
		if linfo.Size() != f.ByteLength {
			return false
		}
	}
	return true
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed: UNIQUE")
}

func setCommitError(ctx context.Context, st *Store, job Job, code string) Job {
	if updated, err := st.SetJobError(ctx, job.ID, job.Generation, code); err == nil {
		return updated
	}
	return job
}
