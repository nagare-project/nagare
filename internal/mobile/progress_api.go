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

	next, err := c.store.UpdateProgress(fileID, func(p *store.Progress, hadPrev bool) bool {
		completed := req.DurationSec > 0 && req.PositionSec/req.DurationSec >= mobileCompletionRatio
		if hadPrev && p.Completed {
			completed = true
		}

		updated := store.Progress{
			PositionSec: req.PositionSec,
			DurationSec: req.DurationSec,
			UpdatedAt:   time.Now().UnixMilli(),
			Completed:   completed,
			Synced:      hadPrev && p.Synced,
		}
		if hadPrev && p.Synced {
			updated.SyncedEpisode = p.SyncedEpisode
		}
		if hadPrev && !p.Synced {
			updated.SyncHold = p.SyncHold
		}
		*p = updated
		return true
	})
	if err != nil {
		api.WriteErr(w, err)
		return
	}

	if next.Completed && !next.Synced && c.player != nil {
		if b, ok := c.store.Binding(fileID); ok && b.AnilistID > 0 && b.Episode > 0 {
			c.player.KickPendingSyncs()
		}
	}

	httpserver.WriteJSON(w, http.StatusOK, MobileProgressResponse{
		Saved:     true,
		Completed: next.Completed,
	})
}
