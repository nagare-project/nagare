//go:build !android && !ios

package rqbit

import (
	"context"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const infohashHexLen = 40
const startupStreamLimit = 8

type streamHandler struct {
	backend *Backend
}

func (h streamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	infohash, index, ok := parseStreamPath(r.URL.Path)
	if !ok {
		streamNotFound(w)
		return
	}

	s := h.backend.currentSession()
	if s == nil {
		streamNotFound(w)
		return
	}
	baseURL, tid, fileIdx, fileName, _, current, ok := s.target(infohash, index)
	if !ok || baseURL == "" {
		streamNotFound(w)
		return
	}

	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatch := context.AfterFunc(s.ctx, cancel)
	defer stopWatch()

	started := time.Now()
	var requestID uint64
	if r.Method == http.MethodGet {
		requestID = s.streams.Add(1)
	}
	diagnose := requestID > 0 && requestID <= startupStreamLimit
	if diagnose {
		s.trace.event("stream", "request=%d index=%d requested=%s", requestID, fileIdx, numericRange(r.Header.Get("Range"), false))
	}
	role := "auxiliary"
	if current {
		role = "playback"
	}
	resp, err := h.backend.api.openStream(streamCtx, r.Method, baseURL, tid, fileIdx, r.Header.Get("Range"), role)
	if err != nil {
		if diagnose {
			s.trace.event("stream_headers", "request=%d result=%s", requestID, diagnosticResult(err))
		}
		streamNotFound(w)
		return
	}
	defer resp.Body.Close()
	if diagnose {
		s.trace.event("stream_headers", "request=%d status=%d duration_ms=%d returned=%s", requestID, resp.StatusCode, time.Since(started).Milliseconds(), numericRange(resp.Header.Get("Content-Range"), true))
	}

	if resp.StatusCode == http.StatusNotFound {
		streamNotFound(w)
		return
	}

	copyStreamHeaders(w.Header(), resp.Header, fileName)
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	// Flush 206 Partial Content headers immediately so mpv/FFmpeg does not stall
	// waiting for the first body chunk before acknowledging seek responses.
	_ = rc.Flush()

	if r.Method == http.MethodHead {
		return
	}
	writer := &flushWriter{w: w, rc: rc}
	if diagnose {
		writer.onFirstChunk = func() {
			s.trace.event("stream_first_byte", "request=%d index=%d duration_ms=%d", requestID, fileIdx, time.Since(started).Milliseconds())
		}
	}
	written, copyErr := io.Copy(writer, resp.Body)
	if diagnose {
		s.trace.event("stream_end", "request=%d index=%d bytes=%d duration_ms=%d result=%s", requestID, fileIdx, written, time.Since(started).Milliseconds(), diagnosticResult(copyErr))
	}
}

type flushWriter struct {
	w            io.Writer
	rc           *http.ResponseController
	onFirstChunk func()
}

func (fw *flushWriter) Write(p []byte) (int, error) {
	if len(p) > 0 && fw.onFirstChunk != nil {
		fw.onFirstChunk()
		fw.onFirstChunk = nil
	}
	n, err := fw.w.Write(p)
	if n > 0 && fw.rc != nil {
		_ = fw.rc.Flush()
	}
	return n, err
}

func copyStreamHeaders(dst, src http.Header, fileName string) {
	if ar := src.Get("Accept-Ranges"); ar != "" {
		dst.Set("Accept-Ranges", ar)
	} else {
		dst.Set("Accept-Ranges", "bytes")
	}
	if cr := src.Get("Content-Range"); cr != "" {
		dst.Set("Content-Range", cr)
	}
	if cl := src.Get("Content-Length"); cl != "" {
		dst.Set("Content-Length", cl)
	}
	ct := src.Get("Content-Type")
	if ct == "" || strings.EqualFold(ct, "application/octet-stream") {
		ct = streamContentType(fileName)
	}
	dst.Set("Content-Type", ct)
}

var fallbackMediaTypes = map[string]string{
	".mkv":  "video/x-matroska",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".mov":  "video/quicktime",
	".avi":  "video/x-msvideo",
	".flv":  "video/x-flv",
}

func streamContentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if ct, ok := fallbackMediaTypes[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

func streamNotFound(w http.ResponseWriter) {
	http.Error(w, "未找到", http.StatusNotFound)
}

func parseStreamPath(p string) (infohash string, index int, ok bool) {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(segs) != 3 || segs[0] != "t" {
		return "", 0, false
	}
	infohash = strings.ToLower(segs[1])
	if len(infohash) != infohashHexLen || !isLowerHex(infohash) {
		return "", 0, false
	}
	index, err := strconv.Atoi(segs[2])
	if err != nil || index < 0 {
		return "", 0, false
	}
	return infohash, index, true
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func numericRange(header string, response bool) string {
	if header == "" {
		return "none"
	}
	prefix := "bytes="
	if response {
		prefix = "bytes "
	}
	if !strings.HasPrefix(header, prefix) {
		return "unknown"
	}
	span, size, hasSize := strings.Cut(header[len(prefix):], "/")
	left, right, ok := strings.Cut(span, "-")
	if !ok || response != hasSize || left == "" && right == "" {
		return "unknown"
	}
	start, startErr := strconv.ParseUint(left, 10, 63)
	end, endErr := strconv.ParseUint(right, 10, 63)
	if (response || left != "") && startErr != nil || (response || right != "") && endErr != nil || left != "" && right != "" && end < start {
		return "unknown"
	}
	if response {
		total, err := strconv.ParseUint(size, 10, 63)
		if err != nil || total <= end {
			return "unknown"
		}
		return header[len(prefix):]
	}
	return span
}
