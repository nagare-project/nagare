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
)

const infohashHexLen = 40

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
	baseURL, tid, fileIdx, fileName, _, ok := s.target(infohash, index)
	if !ok || baseURL == "" {
		streamNotFound(w)
		return
	}

	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatch := context.AfterFunc(s.ctx, cancel)
	defer stopWatch()

	resp, err := h.backend.api.OpenStream(streamCtx, baseURL, tid, fileIdx, r.Header.Get("Range"))
	if err != nil {
		streamNotFound(w)
		return
	}
	defer resp.Body.Close()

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
	_, _ = io.Copy(&flushWriter{w: w, rc: rc}, resp.Body)
}

type flushWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (fw *flushWriter) Write(p []byte) (int, error) {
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
