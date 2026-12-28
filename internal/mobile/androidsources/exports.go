package androidsources

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/httpserver"
)

const (
	defaultExportTicketTTL     = 10 * time.Minute
	completedTicketRetention   = 5 * time.Minute
	exportTicketBytes          = 16 // 128-bit random ticket
	maxExportQueueLen          = 512
	maxExportTickets           = 1024
	maxContentURILen           = 2048
	errExportAuthRevoked       = "ERR_EXPORT_AUTH_REVOKED"
	errExportCommitFailed      = "ERR_COMMIT_FAILED"
	errExportDiskFull          = "ERR_DISK_FULL"
	exportAuthRevokedBackoffMS = 5000
)

var allowedExportErrorCodes = map[string]struct{}{
	"":                    {},
	errExportAuthRevoked:  {},
	errExportCommitFailed: {},
	errExportDiskFull:     {},
}

// ExportItem describes one verified staged file queued for Android SAF export.
// StagingRoot and RelPath remain strictly server-side and are never returned over HTTP.
type ExportItem struct {
	Instance    string
	JobID       string
	Generation  uint64
	FileIdx     int
	FileName    string
	ByteLength  int64
	SHA256      string
	GrantKey    string
	StagingRoot string
	RelPath     string
}

// ExportReceipt is the idempotent completion or failure report submitted by Kotlin SAF exporter.
type ExportReceipt struct {
	TempURI      string `json:"tempUri,omitempty"`
	PublishedURI string `json:"publishedUri,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	ErrorCode    string `json:"errorCode,omitempty"`
}

func (r ExportReceipt) normalized() ExportReceipt {
	return ExportReceipt{
		TempURI:      strings.TrimSpace(r.TempURI),
		PublishedURI: strings.TrimSpace(r.PublishedURI),
		SHA256:       strings.ToLower(strings.TrimSpace(r.SHA256)),
		ErrorCode:    strings.TrimSpace(r.ErrorCode),
	}
}

type exportTicket struct {
	id          string
	item        ExportItem
	expiresAt   time.Time
	completedAt time.Time
	claimed     bool
	completed   bool
	lastResult  ExportReceipt
}

type exportKey struct {
	instance   string
	jobID      string
	generation uint64
	fileIdx    int
}

// SAFExportService manages short-lived, instance/job/generation-bound export tickets
// for Android Storage Access Framework delivery. It enforces fail-closed instance binding,
// never accepts arbitrary paths, and never logs tickets, URIs, or grant keys.
type SAFExportService struct {
	mu       sync.Mutex
	now      func() time.Time
	ttl      time.Duration
	instance string
	queue    []ExportItem
	tickets  map[string]*exportTicket
	onResult func(item ExportItem, receipt ExportReceipt)
}

func NewSAFExportService(instance string, onResult func(ExportItem, ExportReceipt)) *SAFExportService {
	return &SAFExportService{
		now:      time.Now,
		ttl:      defaultExportTicketTTL,
		instance: strings.TrimSpace(instance),
		tickets:  map[string]*exportTicket{},
		onResult: onResult,
	}
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isSafeSingleFileName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 200 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '\u202e' || r == '\u202d' || r == '\u2066' || r == '\u2067' || r == '\u2069' {
			return false
		}
	}
	return true
}

func isSafeExportRelPath(rel string) bool {
	if rel == "" || strings.ContainsRune(rel, '\x00') || strings.ContainsRune(rel, '\\') {
		return false
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return false
	}
	if len(rel) >= 2 && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) && rel[1] == ':' {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func isValidContentURI(u string) bool {
	if u == "" || len(u) > maxContentURILen {
		return false
	}
	return strings.HasPrefix(u, "content://") && !strings.ContainsAny(u, "\r\n\x00")
}

func checkNoSymlinkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("staging root must be a non-symlink directory")
	}
	return nil
}

func (s *SAFExportService) Enqueue(item ExportItem) error {
	item.Instance = strings.TrimSpace(item.Instance)
	if s.instance == "" {
		return errors.New("export service instance is not configured")
	}
	if item.Instance == "" {
		item.Instance = s.instance
	}
	if item.Instance != s.instance {
		return errors.New("export item instance mismatch")
	}
	if item.JobID == "" || item.FileIdx < 0 || item.ByteLength < 0 || !isSafeSingleFileName(item.FileName) {
		return errors.New("invalid export item metadata")
	}
	item.SHA256 = strings.ToLower(strings.TrimSpace(item.SHA256))
	if !isValidSHA256Hex(item.SHA256) {
		return errors.New("invalid export sha256")
	}
	if item.StagingRoot == "" || !filepath.IsAbs(item.StagingRoot) || !isSafeExportRelPath(item.RelPath) {
		return errors.New("unsafe export staging path")
	}
	if err := checkNoSymlinkDir(filepath.Clean(item.StagingRoot)); err != nil {
		return err
	}

	key := exportKey{instance: item.Instance, jobID: item.JobID, generation: item.Generation, fileIdx: item.FileIdx}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(s.now())
	for _, q := range s.queue {
		if (exportKey{q.Instance, q.JobID, q.Generation, q.FileIdx}) == key {
			return nil
		}
	}
	for _, tk := range s.tickets {
		if !tk.completed && (exportKey{tk.item.Instance, tk.item.JobID, tk.item.Generation, tk.item.FileIdx}) == key {
			return nil
		}
	}
	if len(s.queue) >= maxExportQueueLen {
		return errors.New("export queue is full")
	}
	s.queue = append(s.queue, item)
	return nil
}

func newExportTicketID() (string, error) {
	var b [exportTicketBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func isValidExportTicketID(id string) bool {
	if len(id) != exportTicketBytes*2 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (s *SAFExportService) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/mobile/exports/claim", s.handleClaim)
	mux.HandleFunc("GET /api/mobile/exports/{ticket}/content", s.handleContent)
	mux.HandleFunc("POST /api/mobile/exports/{ticket}/result", s.handleResult)
}

func (s *SAFExportService) pruneExpiredLocked(now time.Time) {
	for id, tk := range s.tickets {
		if tk.completed {
			if now.After(tk.completedAt.Add(completedTicketRetention)) {
				delete(s.tickets, id)
			}
			continue
		}
		if now.After(tk.expiresAt) {
			if tk.claimed && len(s.queue) < maxExportQueueLen {
				s.queue = append(s.queue, tk.item)
			}
			delete(s.tickets, id)
		}
	}
}

func (s *SAFExportService) handleClaim(w http.ResponseWriter, _ *http.Request) {
	if s.instance == "" {
		httpserver.WriteError(w, http.StatusServiceUnavailable, "导出服务未绑定运行实例")
		return
	}
	now := s.now()
	s.mu.Lock()
	s.pruneExpiredLocked(now)
	if len(s.queue) == 0 {
		s.mu.Unlock()
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"item": nil})
		return
	}
	if len(s.tickets) >= maxExportTickets {
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusTooManyRequests, "导出票据已达上限，请稍后重试")
		return
	}
	item := s.queue[0]
	s.queue = s.queue[1:]
	if item.Instance != s.instance {
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusForbidden, "导出项实例不匹配")
		return
	}
	id, err := newExportTicketID()
	if err != nil {
		s.queue = append([]ExportItem{item}, s.queue...)
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusInternalServerError, "无法签发导出票据")
		return
	}
	tk := &exportTicket{
		id:        id,
		item:      item,
		expiresAt: now.Add(s.ttl),
		claimed:   true,
	}
	s.tickets[id] = tk
	s.mu.Unlock()

	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"item": map[string]any{
			"ticket":      tk.id,
			"jobId":       item.JobID,
			"generation":  item.Generation,
			"fileIdx":     item.FileIdx,
			"fileName":    item.FileName,
			"byteLength":  item.ByteLength,
			"sha256":      item.SHA256,
			"grantKey":    item.GrantKey,
			"expiresAtMs": tk.expiresAt.UnixMilli(),
		},
	})
}

func (s *SAFExportService) handleContent(w http.ResponseWriter, r *http.Request) {
	if s.instance == "" {
		httpserver.WriteError(w, http.StatusServiceUnavailable, "导出服务未绑定运行实例")
		return
	}
	ticketID := strings.TrimSpace(r.PathValue("ticket"))
	if !isValidExportTicketID(ticketID) {
		httpserver.WriteError(w, http.StatusBadRequest, "导出票据格式无效")
		return
	}
	now := s.now()
	s.mu.Lock()
	tk, ok := s.tickets[ticketID]
	if !ok || tk.item.Instance != s.instance {
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusNotFound, "找不到导出票据")
		return
	}
	if tk.completed {
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusGone, "导出票据已完成")
		return
	}
	if now.After(tk.expiresAt) {
		delete(s.tickets, ticketID)
		if len(s.queue) < maxExportQueueLen {
			s.queue = append(s.queue, tk.item)
		}
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusGone, "导出票据已过期")
		return
	}
	item := tk.item
	s.mu.Unlock()

	if !filepath.IsAbs(item.StagingRoot) || !isSafeExportRelPath(item.RelPath) {
		httpserver.WriteError(w, http.StatusForbidden, "导出路径无效")
		return
	}
	cleanRoot := filepath.Clean(item.StagingRoot)
	if err := checkNoSymlinkDir(cleanRoot); err != nil {
		httpserver.WriteError(w, http.StatusForbidden, "拒绝访问异常目录")
		return
	}
	root, err := os.OpenRoot(cleanRoot)
	if err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "待导出文件不可用")
		return
	}
	defer func() { _ = root.Close() }()

	if err := rejectSymlinkComponents(root, item.RelPath); err != nil {
		httpserver.WriteError(w, http.StatusForbidden, "拒绝访问异常符号链接")
		return
	}
	linfo, err := root.Lstat(item.RelPath)
	if err != nil || !linfo.Mode().IsRegular() {
		httpserver.WriteError(w, http.StatusNotFound, "待导出文件不存在")
		return
	}
	f, err := root.Open(item.RelPath)
	if err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "无法打开待导出文件")
		return
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) || finfo.Size() != item.ByteLength {
		httpserver.WriteError(w, http.StatusConflict, "待导出文件已发生变化")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", itoa64(finfo.Size()))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func (s *SAFExportService) handleResult(w http.ResponseWriter, r *http.Request) {
	if s.instance == "" {
		httpserver.WriteError(w, http.StatusServiceUnavailable, "导出服务未绑定运行实例")
		return
	}
	ticketID := strings.TrimSpace(r.PathValue("ticket"))
	if !isValidExportTicketID(ticketID) {
		httpserver.WriteError(w, http.StatusBadRequest, "导出票据格式无效")
		return
	}
	var rawReceipt ExportReceipt
	if !api.DecodeBody(w, r, &rawReceipt) {
		return
	}
	receipt := rawReceipt.normalized()
	if _, ok := allowedExportErrorCodes[receipt.ErrorCode]; !ok {
		httpserver.WriteError(w, http.StatusBadRequest, "未知导出错误码")
		return
	}
	if receipt.TempURI != "" && !isValidContentURI(receipt.TempURI) {
		httpserver.WriteError(w, http.StatusBadRequest, "tempUri 必须是有效的 content:// URI")
		return
	}
	if receipt.PublishedURI != "" && !isValidContentURI(receipt.PublishedURI) {
		httpserver.WriteError(w, http.StatusBadRequest, "publishedUri 必须是有效的 content:// URI")
		return
	}

	now := s.now()
	s.mu.Lock()
	tk, ok := s.tickets[ticketID]
	if !ok || tk.item.Instance != s.instance {
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusNotFound, "找不到导出票据")
		return
	}
	if tk.completed {
		if tk.lastResult == receipt {
			s.mu.Unlock()
			httpserver.WriteJSON(w, http.StatusOK, map[string]any{"accepted": true, "duplicate": true})
			return
		}
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusConflict, "导出票据已提交不同结果")
		return
	}
	if now.After(tk.expiresAt) {
		delete(s.tickets, ticketID)
		if len(s.queue) < maxExportQueueLen {
			s.queue = append(s.queue, tk.item)
		}
		s.mu.Unlock()
		httpserver.WriteError(w, http.StatusGone, "导出票据已过期，请重新领取")
		return
	}
	if receipt.ErrorCode == "" {
		if receipt.PublishedURI == "" {
			s.mu.Unlock()
			httpserver.WriteError(w, http.StatusBadRequest, "缺少 publishedUri")
			return
		}
		if !strings.EqualFold(receipt.SHA256, tk.item.SHA256) {
			s.mu.Unlock()
			httpserver.WriteError(w, http.StatusConflict, "导出校验值不匹配")
			return
		}
	}

	tk.completed = true
	tk.completedAt = now
	tk.lastResult = receipt
	if receipt.ErrorCode == errExportAuthRevoked && len(s.queue) < maxExportQueueLen {
		// Re-queue for retry after user re-authorizes, while retaining completed ticket
		// briefly for idempotent duplicate receipts.
		s.queue = append(s.queue, tk.item)
	}
	cb := s.onResult
	item := tk.item
	if cb != nil {
		cb(item, receipt)
	}
	s.mu.Unlock()

	resp := map[string]any{"accepted": true, "sourcePreserved": receipt.ErrorCode != ""}
	if receipt.ErrorCode == errExportAuthRevoked {
		resp["retryAfterMs"] = exportAuthRevokedBackoffMS
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

func rejectSymlinkComponents(r *os.Root, rel string) error {
	cur := ""
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return errors.New("parent traversal rejected")
		}
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		info, err := r.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("symlink rejected")
		}
	}
	return nil
}
