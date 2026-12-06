package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTimedVideo(t *testing.T, root, rel string, mtime time.Time) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	f, err := os.Create(abs)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(2<<20))
	require.NoError(t, f.Close())
	require.NoError(t, os.Chtimes(abs, mtime, mtime))
}

func TestLibraryViewClusterLatestMtimeMsUsesNewestFileInCluster(t *testing.T) {
	env := newEnv(t)
	root := t.TempDir()

	tOld := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	tMid := time.Date(2026, 9, 15, 12, 30, 0, 0, time.UTC)
	tNewest := time.Date(2026, 10, 20, 18, 45, 0, 0, time.UTC)
	tOther := time.Date(2026, 7, 10, 8, 0, 0, 0, time.UTC)

	// 多文件簇：第 1 集最早、第 2 集中间、NCOP 最新，LatestMtimeMs 应取整簇所有文件中的最大值。
	writeTimedVideo(t, root, "葬送的芙莉莲/[Sub] Frieren - 01 [1080p].mkv", tOld)
	writeTimedVideo(t, root, "葬送的芙莉莲/[Sub] Frieren - 02 [1080p].mkv", tMid)
	writeTimedVideo(t, root, "葬送的芙莉莲/[Sub] Frieren - NCOP [1080p].mkv", tNewest)
	writeTimedVideo(t, root, "孤独摇滚/[ANi] Bocchi the Rock! - 01 [1080p].mp4", tOther)

	_, _, err := env.lib.AddFolder(root)
	require.NoError(t, err)

	rec := env.do(t, http.MethodGet, "/api/library", "")
	require.Equal(t, http.StatusOK, rec.Code)

	var view LibraryView
	require.NoError(t, json.Unmarshal(decode(t, rec).Data, &view))
	require.Len(t, view.Clusters, 2)

	byTitle := map[string]ViewCluster{}
	for _, c := range view.Clusters {
		byTitle[c.Title] = c
	}
	require.Contains(t, byTitle, "葬送的芙莉莲")
	require.Contains(t, byTitle, "孤独摇滚")
	assert.Equal(t, tNewest.UnixMilli(), byTitle["葬送的芙莉莲"].LatestMtimeMs)
	assert.Equal(t, tOther.UnixMilli(), byTitle["孤独摇滚"].LatestMtimeMs)
}
