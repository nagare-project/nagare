package transfer

import (
	"context"
	"strings"

	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// OwnerKind identifies which engine exclusively owns a given infohash.
type OwnerKind string

const (
	OwnerLegacy      OwnerKind = "legacy"
	OwnerV2          OwnerKind = "v2"
	OwnerQuarantined OwnerKind = "quarantined"
)

// LegacyDownloader is the narrow interface satisfied by *torrentstream.Downloader
// (and Android's managedDownloads wrapper) for retaining in-flight legacy jobs.
type LegacyDownloader interface {
	Add(ctx context.Context, req torrentstream.DownloadRequest) (torrentstream.DownloadView, error)
	List() []torrentstream.DownloadView
	Remove(id string) (bool, error)
	Resume()
	Close() error
}

var _ LegacyDownloader = (*torrentstream.Downloader)(nil)

// buildOwnershipMap classifies each canonical infohash across legacy and v2 stores.
// Any hash present in both stores is quarantined to forbid dual-writes or blind deletion.
func buildOwnershipMap(legacy []torrentstream.DownloadView, v2 []Job) map[string]OwnerKind {
	owners := make(map[string]OwnerKind, len(legacy)+len(v2))
	for _, lv := range legacy {
		h := strings.ToLower(strings.TrimSpace(lv.ID))
		if h == "" {
			continue
		}
		owners[h] = OwnerLegacy
	}
	for _, j := range v2 {
		h := strings.ToLower(strings.TrimSpace(j.InfoHash))
		if h == "" {
			continue
		}
		if prev, exists := owners[h]; exists && prev == OwnerLegacy {
			owners[h] = OwnerQuarantined
		} else if !exists {
			owners[h] = OwnerV2
		}
	}
	return owners
}

// LegacyStateForPhase maps the v2 lifecycle phase to the legacy 4-value DownloadState
// required by older UI clients while preserving Phase for new clients.
func LegacyStateForPhase(phase string) string {
	switch phase {
	case PhaseMetadata:
		return store.DownloadMetadata
	case PhaseDone:
		return store.DownloadDone
	case PhaseFailed:
		return store.DownloadFailed
	default:
		// queued, checking, downloading, paused, verified, committing, removing
		return store.DownloadDownloading
	}
}

// LiveProgress holds transient in-memory transfer metrics for a v2 job.
type LiveProgress struct {
	BytesDone       int64
	TotalBytes      int64
	Peers           int
	Seeders         int
	ConnectingPeers int
	QueuedPeers     int
	DownRate        int64
	UpRate          int64
	UploadedBytes   int64
	Finished        bool
	PendingAction   string
	Error           string
	EngineState     string
	zeroRateStreak  int
}

// ProjectJobView converts a persisted v2 Job and optional transient metrics into
// the shared DownloadView envelope consumed by both desktop and Android clients.
func ProjectJobView(j Job, live LiveProgress, quarantined bool) torrentstream.DownloadView {
	errorCode := j.ErrorCode
	phase := j.Phase
	if phase == PhaseDownloading && live.EngineState == "initializing" {
		phase = PhaseChecking
	}
	if quarantined && errorCode == "" {
		errorCode = "ERR_OWNERSHIP_CONFLICT"
	}
	canPause := !quarantined && (phase == PhaseMetadata || phase == PhaseQueued || phase == PhaseChecking || phase == PhaseDownloading)
	canResume := !quarantined && (phase == PhasePaused || phase == PhaseFailed || (phase == PhaseCommitting && errorCode != ""))
	canSelect := !quarantined && (phase == PhaseQueued || phase == PhasePaused)

	var completedAt int64
	if j.CompletedMS != nil {
		completedAt = *j.CompletedMS
	}
	totalBytes := live.TotalBytes
	if totalBytes <= 0 && j.TotalBytes > 0 {
		totalBytes = j.TotalBytes
	}
	bytesDone := live.BytesDone
	if bytesDone <= 0 && j.BytesDone > 0 {
		bytesDone = j.BytesDone
	}
	if phase == PhaseDone && totalBytes > 0 && bytesDone == 0 {
		bytesDone = totalBytes
	}
	isSeeding := phase == PhaseDone && j.Seeding
	uploadedBytes := j.UploadedBytes
	if live.UploadedBytes > uploadedBytes {
		uploadedBytes = live.UploadedBytes
	}
	var upRate int64
	if isSeeding && !quarantined {
		upRate = live.UpRate
	}

	return torrentstream.DownloadView{
		Download: store.Download{
			ID:          j.InfoHash,
			Title:       j.Title,
			Name:        j.Title,
			Root:        j.Root,
			State:       LegacyStateForPhase(phase),
			Error:       live.Error,
			Size:        totalBytes,
			AddedAt:     j.AddedMS,
			CompletedAt: completedAt,
		},
		BytesDone:      bytesDone,
		Peers:          live.Peers,
		Seeders:        live.Seeders,
		DownRate:       live.DownRate,
		Phase:          phase,
		ErrorCode:      errorCode,
		PendingAction:  live.PendingAction,
		CanPause:       canPause,
		CanResume:      canResume,
		CanSelect:      canSelect,
		SelectionRev:   j.SelectionRev,
		Exported:       j.DestinationKind == DestSAF && phase == PhaseDone,
		Seeding:        isSeeding,
		UpRate:         upRate,
		UploadedBytes:  uploadedBytes,
		CanStopSeeding: isSeeding && !quarantined,
	}
}

// mergeViews returns a deduplicated view list combining v2 jobs and legacy downloads.
// Quarantined hashes surface the v2 record with ERR_OWNERSHIP_CONFLICT so users see the issue.
func mergeViews(legacy []torrentstream.DownloadView, v2 []Job, live map[string]LiveProgress, owners map[string]OwnerKind) []torrentstream.DownloadView {
	out := make([]torrentstream.DownloadView, 0, len(legacy)+len(v2))
	seen := make(map[string]struct{}, len(legacy)+len(v2))

	for _, j := range v2 {
		h := strings.ToLower(strings.TrimSpace(j.InfoHash))
		seen[h] = struct{}{}
		lp := live[j.ID]
		out = append(out, ProjectJobView(j, lp, owners[h] == OwnerQuarantined))
	}
	for _, lv := range legacy {
		h := strings.ToLower(strings.TrimSpace(lv.ID))
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		// Legacy tasks intentionally report all v2 capability flags as false.
		lv.CanPause = false
		lv.CanResume = false
		lv.CanSelect = false
		lv.CanStopSeeding = false
		out = append(out, lv)
	}
	return out
}
