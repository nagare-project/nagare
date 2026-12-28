package api

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/nagare-project/nagare/internal/library"
)

// IncludeDownloads 在一条下载完成后让它出现在媒体库里：下载目录已经是（或在）某个库目录里就重扫，
// 否则把它加成库目录（加的时候会扫一遍）。在下载器的后台 goroutine 里调。
//
// 它只碰媒体库，所以留在 api；磁力下载的端点在 api/sources（只有桌面版注册）。
func (s *LibraryService) IncludeDownloads(root string) {
	root = filepath.Clean(root)
	if library.IsExcludedDir(root) {
		return
	}
	for _, folder := range s.st.Snapshot().Folders {
		if within(root, filepath.Clean(folder.Path)) {
			s.Rescan()
			return
		}
	}
	if _, _, err := s.AddFolder(root); err != nil {
		log.Printf("library: 把下载目录加进媒体库失败：%v", err)
		s.Rescan()
	}
}

// IncludeDownloadsAndWait ensures root is registered in the library, runs a
// synchronous rescan, and returns nil ONLY when the covering folder is present
// in the latest scan result without error and ctx has not been canceled.
func (s *LibraryService) IncludeDownloadsAndWait(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clean := strings.TrimSpace(root)
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsRune(clean, '\x00') {
		return fmt.Errorf("download root must be a valid absolute path")
	}
	clean = filepath.Clean(clean)
	if library.IsExcludedDir(clean) {
		return fmt.Errorf("download root overlaps an excluded internal directory")
	}

	coverPath := ""
	for _, folder := range s.st.Snapshot().Folders {
		fp := filepath.Clean(folder.Path)
		if within(clean, fp) {
			coverPath = fp
			break
		}
	}
	if coverPath != "" {
		s.Rescan()
	} else {
		added, _, err := s.AddFolder(clean)
		if err != nil {
			return err
		}
		coverPath = filepath.Clean(added.Path)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	found := false
	var scanErr string
	for _, fv := range s.folders {
		if filepath.Clean(fv.Path) == coverPath {
			found = true
			scanErr = fv.Error
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return fmt.Errorf("library scan result missing covering folder")
	}
	if scanErr != "" {
		return fmt.Errorf("library scan failed: %s", scanErr)
	}
	return nil
}

// within 报告 path 是不是 base 本身或在 base 里面。
func within(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
