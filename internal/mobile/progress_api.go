package mobile

import (
	"net/http"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/store"
)

// mobileCompletionRatio matches desktop player.completionRatio (90%).
const mobileCompletionRatio = 0.90

// MobileProgressRequest is the JSON payload for POST /api/mobile/progress.
type MobileProgressRequest struct {
	FileID      string  `json:"fileId"`
	PositionSec float64 `json:"positionSec"`
	DurationSec float64 `json:"durationSec"`
}

// MobileProgressResponse is the JSON payload returned by POST /api/mobile/progress.
type MobileProgressResponse struct {
	Saved     bool `json:"saved"`
	Completed bool `json:"completed"`
}

// handleMobileProgress handles POST /api/mobile/progress ({fileId, positionSec, durationSec}).
// Validates finite non-negative numbers, persists progress into store.Store, marks completed
// when durationSec > 0 && positionSec/durationSec >= 0.90 (preserving prior completed/synced flags),
// and triggers background watch-progress sync when completed & bound.
func (c *Core) handleMobileProgress(w http.ResponseWriter, r *http.Request) {
	var req MobileProgressRequest
	if !api.DecodeBody(w, r, &req) {
		return
	}

	fileID := strings.TrimSpace(req.FileID)
	if fileID == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少 fileId 参数")
		return
	}
	if !isFinite(req.PositionSec) || req.PositionSec < 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "positionSec 必须为非负有限数值")
		return
	}
	if !isFinite(req.DurationSec) || req.DurationSec < 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "durationSec 必须为非负有限数值")
		return
	}

	prev, hadPrev := c.store.Progress(fileID)
	completed := req.DurationSec > 0 && req.PositionSec/req.DurationSec >= mobileCompletionRatio
	if hadPrev && prev.Completed {
		completed = true
	}

	next := store.Progress{
		PositionSec: req.PositionSec,
		DurationSec: req.DurationSec,
		UpdatedAt:   time.Now().UnixMilli(),
		Completed:   completed,
		Synced:      hadPrev && prev.Synced,
	}
	if hadPrev && prev.Synced {
		next.SyncedEpisode = prev.SyncedEpisode
	}
	if hadPrev && !prev.Synced {
		next.SyncHold = prev.SyncHold
	}

	if err := c.store.SetProgress(fileID, next); err != nil {
		api.WriteErr(w, err)
		return
	}

	if completed && !next.Synced && c.player != nil {
		if b, ok := c.store.Binding(fileID); ok && b.AnilistID > 0 && b.Episode > 0 {
			c.player.KickPendingSyncs()
		}
	}

	httpserver.WriteJSON(w, http.StatusOK, MobileProgressResponse{
		Saved:     true,
		Completed: completed,
	})
}
