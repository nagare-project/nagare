// 外挂字幕下载的端到端集成测试（同进程真实做种，完全不出网）。
//
// ⚠️ 与 integration_test.go 共用脚手架，绝不能用 t.Parallel()：要替换包级的 newClient /
// sidecarSubtitleTimeout。
package torrentstream

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type customTorrentFile struct {
	relPath string
	content []byte
}

func buildCustomMultiFileTorrent(t *testing.T, dir, root string, files ...customTorrentFile) (string, *metainfo.MetaInfo) {
	t.Helper()
	base := filepath.Join(dir, root)
	require.NoError(t, os.MkdirAll(base, 0o700))

	for _, f := range files {
		full := filepath.Join(base, filepath.FromSlash(f.relPath))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, f.content, 0o600))
	}

	info := metainfo.Info{PieceLength: testPieceLength}
	require.NoError(t, info.BuildFromFilePath(base))

	mi := &metainfo.MetaInfo{}
	mi.SetDefaults()
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi.InfoBytes = infoBytes

	magnet := metainfo.Magnet{InfoHash: mi.HashInfoBytes(), DisplayName: info.BestName()}.String()
	return magnet, mi
}

func TestIntegrationSidecarSubtitlesPrepareSwitchAndCleanup(t *testing.T) {
	const (
		root    = "[Grp] SubShow [1080p]"
		epBytes = 9 << 20 // 超过 8MB 起播门槛
	)
	ep1SC := []byte("[Script Info]\nTitle: Ep01 SC\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,简体字幕第一集\n")
	ep1TC := []byte("[Script Info]\nTitle: Ep01 TC\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,繁體字幕第一集\n")
	ep1EN := []byte("[Script Info]\nTitle: Ep01 EN\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,English subtitle\n")
	ep2SC := []byte("[Script Info]\nTitle: Ep02 SC\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,简体字幕第二集\n")
	ep2TC := []byte("[Script Info]\nTitle: Ep02 TC\n[Events]\nDialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,繁體字幕第二集\n")

	seedDir := t.TempDir()
	magnet, mi := buildCustomMultiFileTorrent(t, seedDir, root,
		customTorrentFile{relPath: "[Grp] SubShow - 01 [1080p].mkv", content: deterministicBytes(epBytes, 101)},
		customTorrentFile{relPath: "[Grp] SubShow - 01 [1080p].tc.ass", content: ep1TC},
		customTorrentFile{relPath: "[Grp] SubShow - 01 [1080p].sc.ass", content: ep1SC},
		customTorrentFile{relPath: "[Grp] SubShow - 01 [1080p].eng.ass", content: ep1EN},
		customTorrentFile{relPath: "[Grp] SubShow - 02 [1080p].mkv", content: deterministicBytes(epBytes+77, 102)},
		customTorrentFile{relPath: "Subs/[Grp] SubShow - 02 [CHS].ass", content: ep2SC},
		customTorrentFile{relPath: "Subs/[Grp] SubShow - 02 [CHT].ass", content: ep2TC},
	)

	cacheDir := filepath.Join(t.TempDir(), "torrent")
	engine := newIntegrationEngine(t, cacheDir)
	seedTor := startSeeder(t, seedDir, mi)
	linkSeeder(t, seedTor, engine)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := engine.Prepare(ctx, PrepareRequest{
		Magnet:      magnet,
		EpisodeHint: 1,
		FileIndex:   -1,
	})
	require.NoError(t, err)
	require.False(t, res.NeedSelection)
	require.NotNil(t, res.Source)

	// 1. 验证第一集下载了简体 + 繁体（简体优先），未下载英文。
	ep1Subs := res.Source.SubPaths()
	require.Len(t, ep1Subs, 2, "应下载简繁两条字幕并排除英文")
	assert.Contains(t, filepath.Base(ep1Subs[0]), ".sc.ass")
	assert.Contains(t, filepath.Base(ep1Subs[1]), ".tc.ass")

	subsRoot := filepath.Join(cacheDir, sidecarSubtitleDir)
	for i, p := range ep1Subs {
		assert.True(t, strings.HasPrefix(p, subsRoot+string(filepath.Separator)), "字幕应落在缓存目录内")
		if runtime.GOOS != "windows" {
			fi, statErr := os.Stat(p)
			require.NoError(t, statErr)
			assert.Equal(t, sidecarSubtitleFilePerm, fi.Mode().Perm())
		}
		got, readErr := os.ReadFile(p)
		require.NoError(t, readErr)
		if i == 0 {
			assert.Equal(t, ep1SC, got)
		} else {
			assert.Equal(t, ep1TC, got)
		}
	}

	// 2. 切到第二集，验证 OpenSibling 返回第二集位于 Subs/ 子目录下的简繁字幕。
	ep2Src, err := res.Source.OpenSibling(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, ep2Src)

	ep2Subs := ep2Src.SubPaths()
	require.Len(t, ep2Subs, 2, "切到第二集应下载第二集的简繁字幕")
	assert.NotEqual(t, ep1Subs[0], ep2Subs[0])
	assert.NotEqual(t, ep1Subs[1], ep2Subs[1])

	gotEp2SC, err := os.ReadFile(ep2Subs[0])
	require.NoError(t, err)
	assert.Equal(t, ep2SC, gotEp2SC)

	gotEp2TC, err := os.ReadFile(ep2Subs[1])
	require.NoError(t, err)
	assert.Equal(t, ep2TC, gotEp2TC)

	// 3. Stop() 后缓存目录清理，字幕目录和文件一并删除。
	engine.Stop()
	_, err = os.Stat(subsRoot)
	assert.True(t, os.IsNotExist(err), "Stop 后外挂字幕缓存目录应已清理")
}

func TestIntegrationSidecarSubtitleTimeoutDegradesGracefully(t *testing.T) {
	// 验证字幕下载超时时，已放行的视频播放不受影响（优雅降级返回空字幕列表）。
	origTimeout := sidecarSubtitleTimeout
	sidecarSubtitleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sidecarSubtitleTimeout = origTimeout })

	const (
		root    = "[Grp] SlowSub [1080p]"
		epBytes = 9 << 20
	)
	seedDir := t.TempDir()
	// 把字幕排在视频后面，且体积独立占多片；但这里直接用已取消的 subCtx 验证降级不够端到端，
	// 所以做一个真实种子，在起播门槛放行后立刻关闭做种方，或者设置极短超时让字幕读超时。
	// 更确定性的方式：在 0 字节超时窗口下跑一遍，确保 Prepare 依然成功返回 Source。
	sidecarSubtitleTimeout = 1 * time.Nanosecond

	magnet, mi := buildCustomMultiFileTorrent(t, seedDir, root,
		customTorrentFile{relPath: "[Grp] SlowSub - 01.mkv", content: deterministicBytes(epBytes, 201)},
		customTorrentFile{relPath: "[Grp] SlowSub - 01.sc.ass", content: deterministicBytes(512<<10, 202)},
	)

	cacheDir := filepath.Join(t.TempDir(), "torrent")
	engine := newIntegrationEngine(t, cacheDir)
	seedTor := startSeeder(t, seedDir, mi, func(cfg *torrent.ClientConfig) {
		cfg.DisableIPv6 = true
	})
	linkSeeder(t, seedTor, engine)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := engine.Prepare(ctx, PrepareRequest{
		Magnet:      magnet,
		EpisodeHint: 1,
		FileIndex:   -1,
	})
	require.NoError(t, err, "字幕超时绝不能导致 Prepare 失败")
	require.NotNil(t, res.Source)
	assert.NoError(t, res.Source.Probe(ctx))
	// 1ns 超时下字幕应当跳过，不会阻塞也不会报错。
	assert.Empty(t, res.Source.SubPaths())
}
