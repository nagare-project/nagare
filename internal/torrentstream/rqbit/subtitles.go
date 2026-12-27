//go:build !android && !ios

package rqbit

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const (
	maxSidecarSubtitleBytes int64       = 20 << 20
	sidecarSubtitleDir                  = "nagare-subs"
	sidecarSubtitleFilePerm fs.FileMode = 0o600
	cacheDirPerm            fs.FileMode = 0o700
	maxSubtitleStemBytes                = 180
)

var sidecarSubtitleTimeout = 5 * time.Second

func (s *session) downloadSubtitles(ctx context.Context, videoIndex int) []string {
	if ctx.Err() != nil || s.ctx.Err() != nil {
		return nil
	}
	s.mu.Lock()
	entries := s.entries
	tid := s.torrentID
	baseURL := s.baseURL
	infohash := s.infohash
	s.mu.Unlock()

	if len(entries) <= 1 || baseURL == "" {
		return nil
	}

	pickedIndices := torrentstream.PickSidecarSubtitles(entries, videoIndex)
	if len(pickedIndices) == 0 {
		return nil
	}

	// Include matched sidecar subtitle indices in rqbit's active download set.
	onlyFiles := make([]int, 0, 1+len(pickedIndices))
	onlyFiles = append(onlyFiles, videoIndex)
	onlyFiles = append(onlyFiles, pickedIndices...)

	subCtx, cancel := context.WithTimeout(ctx, sidecarSubtitleTimeout)
	defer cancel()
	stopWatch := context.AfterFunc(s.ctx, cancel)
	defer stopWatch()

	if err := updateOnlyFilesWithHash(subCtx, s.backend.api, baseURL, tid, onlyFiles, infohash); err != nil {
		log.Printf("torrent: 更新外挂字幕文件列表失败，已跳过：%v", err)
		return nil
	}

	entryByIndex := make(map[int]torrentstream.FileEntry, len(entries))
	for _, e := range entries {
		entryByIndex[e.Index] = e
	}

	safeHash := sanitizePathComponent(infohash)
	if safeHash == "" {
		safeHash = "torrent"
	}
	subDir := filepath.Join(s.backend.cacheDir, sidecarSubtitleDir, fmt.Sprintf("%s-%d", safeHash, videoIndex))

	usedNames := make(map[string]bool, len(pickedIndices))
	var paths []string
	var dirCreated bool

	for _, idx := range pickedIndices {
		if subCtx.Err() != nil {
			log.Printf("torrent: 外挂字幕下载超时或已取消，跳过剩余 %d 条", len(pickedIndices)-len(paths))
			break
		}
		entry, ok := entryByIndex[idx]
		if !ok || entry.Size <= 0 || entry.Size > maxSidecarSubtitleBytes {
			continue
		}
		data, err := s.fetchSubtitleBytes(subCtx, baseURL, tid, entry)
		if err != nil {
			log.Printf("torrent: 外挂字幕读取失败，已跳过：%v", err)
			continue
		}
		if s.ctx.Err() != nil {
			break
		}
		if !dirCreated {
			if err := os.MkdirAll(subDir, cacheDirPerm); err != nil {
				log.Printf("torrent: 创建外挂字幕缓存目录失败，已跳过：%v", err)
				break
			}
			dirCreated = true
		}
		safeName := sanitizeSubtitleFilename(entry.Path, entry.Index, usedNames)
		destPath, err := writeSubtitleAtomically(subDir, safeName, data)
		if err != nil {
			log.Printf("torrent: 外挂字幕落盘失败，已跳过：%v", err)
			continue
		}
		if s.ctx.Err() != nil {
			_ = os.RemoveAll(subDir)
			return nil
		}
		paths = append(paths, destPath)
	}
	if s.ctx.Err() != nil {
		if dirCreated {
			_ = os.RemoveAll(subDir)
		}
		return nil
	}
	return paths
}

func (s *session) fetchSubtitleBytes(ctx context.Context, baseURL string, tid int, entry torrentstream.FileEntry) ([]byte, error) {
	resp, err := s.backend.api.OpenStream(ctx, baseURL, tid, entry.Index, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		return nil, fmt.Errorf("subtitle stream returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSidecarSubtitleBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxSidecarSubtitleBytes {
		return nil, fmt.Errorf("subtitle exceeds %d bytes", maxSidecarSubtitleBytes)
	}
	if int64(len(data)) != entry.Size {
		return nil, fmt.Errorf("short read: got %d of %d bytes", len(data), entry.Size)
	}
	return data, nil
}

func sanitizeSubtitleFilename(rawPath string, index int, used map[string]bool) string {
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	base := path.Base(normalized)

	ext := library.SubtitleType(base)
	if ext == "" {
		ext = "ass"
	}
	stem := base
	if dot := strings.LastIndex(base, "."); dot > 0 {
		stem = base[:dot]
	}
	if strings.EqualFold(stem, "."+ext) || (strings.EqualFold(stem, base) && strings.HasPrefix(base, ".")) {
		stem = ""
	}

	stem = sanitizeStem(stem)
	if stem == "" {
		stem = fmt.Sprintf("sub-%d", index)
	}
	name := stem + "." + ext
	lower := strings.ToLower(name)
	if used != nil && used[lower] {
		name = fmt.Sprintf("%d_%s", index, name)
		lower = strings.ToLower(name)
		for suffix := 2; used[lower]; suffix++ {
			name = fmt.Sprintf("%d_%d_%s.%s", index, suffix, stem, ext)
			lower = strings.ToLower(name)
		}
	}
	if used != nil {
		used[lower] = true
	}
	return name
}

func sanitizeStem(stem string) string {
	var b strings.Builder
	b.Grow(min(len(stem), maxSubtitleStemBytes))
	byteCount := 0
	for _, r := range stem {
		if unicode.IsControl(r) {
			continue
		}
		outRune := r
		switch r {
		case '/', '\\', '<', '>', ':', '"', '|', '?', '*':
			outRune = '_'
		}
		n := utf8.RuneLen(outRune)
		if n < 0 {
			continue
		}
		if byteCount+n > maxSubtitleStemBytes {
			break
		}
		b.WriteRune(outRune)
		byteCount += n
	}
	cleaned := b.String()
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", "_")
	}
	cleaned = strings.Trim(cleaned, ". \t")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func sanitizePathComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func writeSubtitleAtomically(subDir, fileName string, data []byte) (string, error) {
	if fileName == "" || strings.ContainsAny(fileName, `/\`) || fileName == "." || fileName == ".." {
		return "", fmt.Errorf("invalid subtitle filename")
	}
	dest := filepath.Join(subDir, fileName)
	if filepath.Dir(dest) != filepath.Clean(subDir) || filepath.Base(dest) != fileName {
		return "", fmt.Errorf("subtitle path escapes cache dir")
	}

	tmp, err := os.CreateTemp(subDir, ".sub-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(sidecarSubtitleFilePerm); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return "", err
	}
	cleanup = false
	return dest, nil
}
