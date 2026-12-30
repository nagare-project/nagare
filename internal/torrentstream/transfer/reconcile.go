package transfer

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/nagare-project/nagare/internal/library"
)

// ReconcileReport summarizes actions taken by Reconcile across all 7 crash rows
// defined in Plan Section 4.3.
type ReconcileReport struct {
	Quarantined      []string // Engine records missing from SQLite (never auto-started or deleted).
	NeedsRecheck     []string // SQLite non-committing active jobs whose engine record is missing.
	ResumedCommit    []string // Committing/verified jobs resumed/completed from verified manifest.
	MarkedDone       []string // Jobs whose published targets matched verified SHA-256 and were marked done.
	ScanRetried      []string // Done jobs with scan_pending=1 retried.
	Cleaned          []string // Done jobs whose leftover staging dirs were cleaned.
	RecoveryRequired []string // Jobs missing source/target or holding only partial corrupt copies.
	Conflicts        []string // Jobs whose existing target did not match verified manifest (never overwritten).
	Deferred         []string // Jobs whose retry failed transiently (forget/disk/scan/ctx).
}

// Reconcile inspects SQLite jobs against engine state (optional list of engine infohashes)
// and on-disk staging/temp/target files, enforcing every row of Plan Section 4.3.
func Reconcile(ctx context.Context, deps CommitDeps, engineHashes []string) (ReconcileReport, error) {
	return reconcileWithLock(ctx, deps, engineHashes, nil)
}

func reconcileWithLock(ctx context.Context, deps CommitDeps, engineHashes []string, lockFn func(infohash string) func()) (ReconcileReport, error) {
	var rep ReconcileReport
	if deps.Store == nil {
		return rep, errors.New("reconcile requires store")
	}
	jobs, err := deps.Store.ListJobs(ctx)
	if err != nil {
		return rep, err
	}

	sqlByHash := make(map[string]Job, len(jobs))
	for _, j := range jobs {
		sqlByHash[strings.ToLower(j.InfoHash)] = j
	}
	engSet := make(map[string]struct{}, len(engineHashes))
	for _, raw := range engineHashes {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h == "" {
			continue
		}
		engSet[h] = struct{}{}
		// Row 2: Engine JSON has record, SQLite has no record -> quarantine only.
		if _, ok := sqlByHash[h]; !ok {
			rep.Quarantined = append(rep.Quarantined, h)
		}
	}

	for _, snap := range jobs {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		unlock := func() {}
		if lockFn != nil {
			unlock = lockFn(snap.InfoHash)
		}
		job, ok, gErr := deps.Store.GetJob(ctx, snap.ID)
		if gErr != nil || !ok {
			unlock()
			continue
		}
		h := strings.ToLower(job.InfoHash)
		_, inEngine := engSet[h]

		// Row 7: done with scan_pending=1 or leftover staging -> only scan/cleanup (preserving valid seeding staging).
		if job.Phase == PhaseDone {
			hadScan := job.ScanPending
			hadStaging := hasLeftoverStaging(deps.stagingBase(), job)
			updated, fErr := finalizeDoneJob(ctx, job, deps)
			if hadScan && fErr == nil && !updated.ScanPending {
				rep.ScanRetried = append(rep.ScanRetried, job.ID)
			} else if hadScan && fErr != nil {
				rep.Deferred = append(rep.Deferred, job.ID)
			}
			if updated.Seeding {
				shouldStop := deps.SeedAfterDownload != nil && !deps.SeedAfterDownload()
				if !shouldStop {
					files, lErr := deps.Store.ListFiles(ctx, updated.ID)
					if lErr != nil || !verifySeedingStagingIntact(deps.stagingBase(), updated, selectedJobFiles(files)) {
						shouldStop = true
					}
				}
				if shouldStop {
					if err := forgetAndConfirm(ctx, deps.Engine, updated); err != nil {
						rep.Deferred = append(rep.Deferred, job.ID)
					} else if err := deps.Store.ClearSeeding(ctx, updated.ID); err != nil {
						rep.Deferred = append(rep.Deferred, job.ID)
					} else {
						cleanupStagingArtifacts(deps.stagingBase(), updated)
						if hadStaging && !hasLeftoverStaging(deps.stagingBase(), updated) {
							rep.Cleaned = append(rep.Cleaned, job.ID)
						}
					}
				}
			} else if hadStaging && !hasLeftoverStaging(deps.stagingBase(), updated) {
				rep.Cleaned = append(rep.Cleaned, job.ID)
			}
			unlock()
			continue
		}

		// Row 1: SQLite has non-committing active job, engine JSON missing.
		// PhaseQueued jobs intentionally have no engine entry until a concurrency slot opens.
		if job.Phase != PhaseCommitting && job.Phase != PhaseVerified {
			if !inEngine && engineHashes != nil && job.Wanted == WantedRun &&
				(job.Phase == PhaseDownloading || job.Phase == PhaseChecking) {
				if _, tErr := deps.Store.TransitionJob(ctx, job.ID, job.Generation, WantedRun, PhaseChecking, "", true); tErr == nil {
					rep.NeedsRecheck = append(rep.NeedsRecheck, job.ID)
				} else {
					rep.Deferred = append(rep.Deferred, job.ID)
				}
			}
			unlock()
			continue
		}

		// PhaseVerified without deliveries yet: delegate directly to CommitJob to verify & plan.
		if job.Phase == PhaseVerified {
			existingDeliv, dErr := deps.Store.ListDeliveries(ctx, job.ID)
			if dErr != nil {
				rep.Deferred = append(rep.Deferred, job.ID)
				unlock()
				continue
			}
			if len(existingDeliv) == 0 {
				if _, cErr := CommitJob(ctx, job.ID, deps); cErr == nil {
					rep.ResumedCommit = append(rep.ResumedCommit, job.ID)
				} else {
					classifyReconcileErr(&rep, job.ID, cErr)
				}
				unlock()
				continue
			}
		}

		// Rows 3, 4, 5, 6: committing / verified state reconciliation with deliveries.
		if err := validateJobStagingAndRoot(deps.stagingBase(), job); err != nil {
			setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired)
			rep.RecoveryRequired = append(rep.RecoveryRequired, job.ID)
			unlock()
			continue
		}
		files, err := deps.Store.ListFiles(ctx, job.ID)
		if err != nil {
			unlock()
			return rep, err
		}
		selected := selectedJobFiles(files)
		deliveries, err := deps.Store.ListDeliveries(ctx, job.ID)
		if err != nil {
			unlock()
			return rep, err
		}
		if len(selected) == 0 || len(deliveries) == 0 {
			setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired)
			rep.RecoveryRequired = append(rep.RecoveryRequired, job.ID)
			unlock()
			continue
		}
		if err := sanitizeSelectedFiles(selected); err != nil {
			setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired)
			rep.RecoveryRequired = append(rep.RecoveryRequired, job.ID)
			unlock()
			continue
		}

		// Verify deliveries cover every selected file completely.
		fileByIdx := make(map[int]JobFile, len(selected))
		for _, f := range selected {
			fileByIdx[f.FileIdx] = f
		}
		delivByIdx := make(map[int]Delivery, len(deliveries))
		for _, d := range deliveries {
			delivByIdx[d.FileIdx] = d
		}

		rootHandle, rootErr := os.OpenRoot(filepath.Clean(job.Root))
		if rootErr != nil {
			rep.Deferred = append(rep.Deferred, job.ID)
			unlock()
			continue
		}
		stagingHandle, _ := os.OpenRoot(job.Staging)

		allTargetsMatch := true
		anyConflict := false
		anyMissingMeta := false
		anyUnrecoverable := false

		for _, f := range selected {
			d, ok := delivByIdx[f.FileIdx]
			if !ok || f.SHA256 == "" {
				anyMissingMeta = true
				allTargetsMatch = false
				continue
			}
			tempRel, targetRel, vErr := validateDeliveryRefs(job, d)
			if vErr != nil {
				anyConflict = true
				allTargetsMatch = false
				continue
			}
			if err := checkRootRelNoSymlink(rootHandle, targetRel); err != nil {
				anyConflict = true
				allTargetsMatch = false
				continue
			}

			targetOK := false
			if _, statErr := rootHandle.Lstat(targetRel); statErr == nil {
				got, hErr := hashRootFileSHA256(rootHandle, targetRel, f.ByteLength)
				if hErr == nil && strings.EqualFold(got, f.SHA256) {
					targetOK = true
				} else {
					// Row 5 (uncertain ownership/mismatch): conflict, NEVER overwrite.
					anyConflict = true
					allTargetsMatch = false
				}
			} else if !errors.Is(statErr, fs.ErrNotExist) {
				anyConflict = true
				allTargetsMatch = false
			}

			if !targetOK {
				allTargetsMatch = false
				// Row 3 / 4: check intact temp or intact source (never break early so conflict wins).
				tempOK := false
				if checkRootRelNoSymlink(rootHandle, tempRel) == nil {
					if got, hErr := hashRootFileSHA256(rootHandle, tempRel, f.ByteLength); hErr == nil && strings.EqualFold(got, f.SHA256) {
						tempOK = true
					}
				}
				srcOK := false
				if stagingHandle != nil {
					srcRel := filepath.ToSlash(filepath.Clean(f.RelativePath))
					if got, hErr := hashRootFileSHA256(stagingHandle, srcRel, f.ByteLength); hErr == nil && strings.EqualFold(got, f.SHA256) {
						srcOK = true
					}
				}
				if !tempOK && !srcOK {
					anyUnrecoverable = true
				}
			}
		}
		_ = rootHandle.Close()
		if stagingHandle != nil {
			_ = stagingHandle.Close()
		}

		// Conflict always takes priority over recovery-required.
		if anyConflict {
			setCommitError(ctx, deps.Store, job, ErrCodeTargetConflict)
			rep.Conflicts = append(rep.Conflicts, job.ID)
			unlock()
			continue
		}

		if anyMissingMeta || anyUnrecoverable {
			setCommitError(ctx, deps.Store, job, ErrCodeRecoveryRequired)
			rep.RecoveryRequired = append(rep.RecoveryRequired, job.ID)
			unlock()
			continue
		}

		// Row 5 (exact match): respect seeding flag and staging integrity before MarkDone.
		if allTargetsMatch {
			wantSeed := deps.seedAfterDownload() && verifySeedingStagingIntact(deps.stagingBase(), job, selected)
			if !wantSeed {
				if err := forgetAndConfirm(ctx, deps.Engine, job); err != nil {
					setCommitError(ctx, deps.Store, job, ErrCodeForgetPending)
					rep.Deferred = append(rep.Deferred, job.ID)
					unlock()
					continue
				}
			}
			updateErr := error(nil)
			for _, f := range selected {
				d := delivByIdx[f.FileIdx]
				if err := deps.Store.UpdateDeliveryStep(ctx, job.ID, d.FileIdx, d.TempRef, d.TargetRef, DeliveryPublished); err != nil {
					updateErr = err
					break
				}
			}
			if updateErr != nil {
				rep.Deferred = append(rep.Deferred, job.ID)
				unlock()
				continue
			}
			doneJob, mErr := deps.Store.MarkDoneWithSeeding(ctx, job.ID, job.Generation, wantSeed)
			if mErr != nil {
				rep.Deferred = append(rep.Deferred, job.ID)
				unlock()
				continue
			}
			if _, fErr := finalizeDoneJob(ctx, doneJob, deps); fErr != nil {
				rep.Deferred = append(rep.Deferred, job.ID)
			}
			if doneJob.Seeding && deps.Engine != nil && !deps.isSuspended() && inEngine {
				if engID, exists, exErr := deps.Engine.Exists(ctx, doneJob.InfoHash); exErr == nil && exists && deps.canStartSeeding(doneJob) {
					if deps.OnSeedingStart != nil {
						deps.OnSeedingStart(doneJob.ID, engID)
					}
					if sErr := deps.Engine.Start(ctx, engID, doneJob.InfoHash, doneJob.Generation); sErr != nil {
						if deps.OnSeedingFailed != nil {
							deps.OnSeedingFailed(doneJob.ID)
						}
						log.Printf("transfer: reconcile start seeding failed for %s: %v", doneJob.ID, sErr)
					}
				}
			}
			rep.MarkedDone = append(rep.MarkedDone, job.ID)
			unlock()
			continue
		}

		// Rows 3 & 4: resume commit from verified source/temp manifest without re-adding torrent.
		if _, cErr := CommitJob(ctx, job.ID, deps); cErr == nil {
			rep.ResumedCommit = append(rep.ResumedCommit, job.ID)
		} else {
			classifyReconcileErr(&rep, job.ID, cErr)
		}
		unlock()
	}
	return rep, nil
}

func classifyReconcileErr(rep *ReconcileReport, jobID string, err error) {
	switch {
	case errors.Is(err, errTargetConflict):
		rep.Conflicts = append(rep.Conflicts, jobID)
	case errors.Is(err, errRecoveryReq):
		rep.RecoveryRequired = append(rep.RecoveryRequired, jobID)
	default:
		// Forget pending, disk full, scan pending, or ctx cancellation remain deferred for retry.
		rep.Deferred = append(rep.Deferred, jobID)
	}
}

func hasLeftoverStaging(stagingBase string, job Job) bool {
	if !isValidJobID(job.ID) {
		return false
	}
	if stagingBase != "" && job.Staging != "" {
		jobDir := filepath.Dir(filepath.Join(filepath.Clean(stagingBase), job.ID, "payload"))
		if _, err := os.Lstat(jobDir); err == nil {
			return true
		}
	}
	if job.Root != "" {
		tempDir := filepath.Join(filepath.Clean(job.Root), library.IncompleteDirName, "v2-"+job.ID)
		if _, err := os.Lstat(tempDir); err == nil {
			return true
		}
	}
	return false
}
