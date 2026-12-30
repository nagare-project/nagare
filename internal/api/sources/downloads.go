package sources

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

// DownloadsAPI 是磁力下载（*torrentstream.Downloader 实现）：完整下到下载目录，下完进媒体库。
type DownloadsAPI interface {
	Add(ctx context.Context, req torrentstream.DownloadRequest) (torrentstream.DownloadView, error)
	List() []torrentstream.DownloadView
	Remove(id string) (bool, error)
}

// DownloadsControlAPI is an optional extension implemented by the v2 transfer manager.
// Legacy downloaders and test fakes continue to satisfy DownloadsAPI alone.
type DownloadsControlAPI interface {
	DownloadFiles(ctx context.Context, id string) (selectionRev int, files []torrentstream.DownloadFileView, err error)
	PauseJob(ctx context.Context, id string) (torrentstream.DownloadView, error)
	ResumeJob(ctx context.Context, id string) (torrentstream.DownloadView, error)
	UpdateSelection(ctx context.Context, id string, expectedRev int, onlyFiles []int) (torrentstream.DownloadView, error)
}

// DownloadsSeedingAPI is an optional extension for stopping completed seeding jobs.
type DownloadsSeedingAPI interface {
	StopSeedingJob(ctx context.Context, id string) (torrentstream.DownloadView, error)
	StopAllSeeding(ctx context.Context) error
}

// DownloadDir 是实际生效的下载目录：设置里填了就用它，否则用默认目录。
func DownloadDir(c store.TorrentConfig, fallback string) string {
	if dir := strings.TrimSpace(c.DownloadDir); dir != "" {
		return dir
	}
	return fallback
}

// DefaultDownloadDir 是没设置时的下载目录：用户的「下载」文件夹下的 nagare；取不到家目录就放在数据目录里。
func DefaultDownloadDir(dataDir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "Downloads", "nagare")
	}
	return filepath.Join(dataDir, "downloads")
}

func (h *Handler) downloadsUnavailable(w http.ResponseWriter) bool {
	if h.deps.Downloads != nil {
		return false
	}
	httpserver.WriteError(w, http.StatusServiceUnavailable, "磁力下载未启用，请查看日志里的启动错误")
	return true
}

func (h *Handler) downloadsList(w http.ResponseWriter, _ *http.Request) {
	if h.downloadsUnavailable(w) {
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"downloads": h.deps.Downloads.List(),
		"dir":       DownloadDir(h.deps.Store.TorrentConfig(), h.deps.DefaultDownloadDir),
	})
}

func (h *Handler) downloadsAdd(w http.ResponseWriter, r *http.Request) {
	if h.downloadsUnavailable(w) {
		return
	}
	var req struct {
		Magnet     string `json:"magnet"`
		TorrentURL string `json:"torrentUrl"`
		Title      string `json:"title"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	view, err := h.deps.Downloads.Add(r.Context(), torrentstream.DownloadRequest{
		Magnet: req.Magnet, TorrentURL: req.TorrentURL, Title: req.Title,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"download": view})
}

func (h *Handler) downloadsRemove(w http.ResponseWriter, r *http.Request) {
	if h.downloadsUnavailable(w) {
		return
	}
	ok, err := h.deps.Downloads.Remove(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "找不到这条下载")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{})
}

func (h *Handler) downloadsControl(w http.ResponseWriter) (DownloadsControlAPI, bool) {
	if h.downloadsUnavailable(w) {
		return nil, false
	}
	ctrl, ok := h.deps.Downloads.(DownloadsControlAPI)
	if !ok {
		httpserver.WriteError(w, http.StatusConflict, "当前下载引擎不支持此操作")
		return nil, false
	}
	return ctrl, true
}

const maxSelectionFiles = 10000

func isValidInfoHashHex(id string) bool {
	n := len(id)
	if n != 40 && n != 64 {
		return false
	}
	for i := 0; i < n; i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func (h *Handler) downloadsControlID(w http.ResponseWriter, r *http.Request) (DownloadsControlAPI, string, bool) {
	ctrl, ok := h.downloadsControl(w)
	if !ok {
		return nil, "", false
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if !isValidInfoHashHex(id) {
		httpserver.WriteError(w, http.StatusBadRequest, "下载任务 ID 格式无效")
		return nil, "", false
	}
	return ctrl, id, true
}

func (h *Handler) downloadsFiles(w http.ResponseWriter, r *http.Request) {
	ctrl, id, ok := h.downloadsControlID(w, r)
	if !ok {
		return
	}
	rev, files, err := ctrl.DownloadFiles(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if files == nil {
		files = []torrentstream.DownloadFileView{}
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"selectionRev": rev,
		"files":        files,
	})
}

func (h *Handler) downloadsPause(w http.ResponseWriter, r *http.Request) {
	ctrl, id, ok := h.downloadsControlID(w, r)
	if !ok {
		return
	}
	view, err := ctrl.PauseJob(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"download": view})
}

func (h *Handler) downloadsResume(w http.ResponseWriter, r *http.Request) {
	ctrl, id, ok := h.downloadsControlID(w, r)
	if !ok {
		return
	}
	view, err := ctrl.ResumeJob(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"download": view})
}

func (h *Handler) downloadsSelection(w http.ResponseWriter, r *http.Request) {
	ctrl, id, ok := h.downloadsControlID(w, r)
	if !ok {
		return
	}
	var req struct {
		SelectionRev *int  `json:"selectionRev"`
		OnlyFiles    []int `json:"onlyFiles"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.SelectionRev == nil || *req.SelectionRev < 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少有效的 selectionRev")
		return
	}
	if len(req.OnlyFiles) == 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "至少需要选择一个有效视频文件")
		return
	}
	if len(req.OnlyFiles) > maxSelectionFiles {
		httpserver.WriteError(w, http.StatusBadRequest, "选中的文件数量超出上限")
		return
	}
	view, err := ctrl.UpdateSelection(r.Context(), id, *req.SelectionRev, req.OnlyFiles)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"download": view})
}

func (h *Handler) downloadsStopSeeding(w http.ResponseWriter, r *http.Request) {
	if h.downloadsUnavailable(w) {
		return
	}
	seeding, ok := h.deps.Downloads.(DownloadsSeedingAPI)
	if !ok {
		httpserver.WriteError(w, http.StatusConflict, "当前下载引擎不支持此操作")
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if !isValidInfoHashHex(id) {
		httpserver.WriteError(w, http.StatusBadRequest, "下载任务 ID 格式无效")
		return
	}
	view, err := seeding.StopSeedingJob(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"download": view})
}
