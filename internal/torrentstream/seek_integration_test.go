// 拖进度条（seek）的端到端集成测试（决议 T1：同进程限速做种，不出网）。
//
// 验证三条在真实 mpv + anacrolix 链路里互相咬合的关键行为：
//  1. 新 Range 请求的 206 响应头必须在目标分片下载完之前立刻 flush 出去，
//     这样 FFmpeg 的 http_seek_internal 才会立刻关闭旧 HTTP 连接；
//  2. 启动期尾部最末 1MB（MKV Cues）与后缀 Range 起点计算配合，能及时拿到文件尾字节；
//  3. 关闭旧连接后，新 seek 的单一片 Now 不被相邻分片饿死，及时返回精确的目标字节。
//
// ⚠️ 本文件的用例【绝不能】用 t.Parallel()：复用 integration_test.go 的包级注入。
package torrentstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

func TestSeekFlushesHeadersAndDeliversUnloadedRangePromptly(t *testing.T) {
	const (
		fileName   = "[Nekomoe kissaten][Some Show][11][1080p][JPSC].mkv"
		pieceLen   = 1 << 20      // 1MB 分片，24MB+ 文件共 25 片
		fileBytes  = 24<<20 + 137 // 超过 8MB 门槛与 16MB 头部，且尾部不对齐分片
		seeders    = 2
		seederRate = 300 << 10 // 每个做种方 300KB/s，合计 ~600KB/s（1MB 分片约 1.7s）
		tailRead   = int64(64 << 10)
		seekRead   = int64(64 << 10)
	)

	seedDir := t.TempDir()
	magnet, mi, data := buildTestTorrentWithPieceLength(t, seedDir, pieceLen,
		testFile{name: fileName, size: fileBytes})
	wantData := data[fileName]

	engine := newIntegrationEngine(t, filepath.Join(t.TempDir(), "torrent"))
	for range seeders {
		seedTor := startSeeder(t, seedDir, mi, func(cfg *torrent.ClientConfig) {
			cfg.UploadRateLimiter = rate.NewLimiter(rate.Limit(seederRate), 64<<10)
		})
		linkSeeder(t, seedTor, engine)
	}

	res, err := engine.Prepare(prepareCtx(t), PrepareRequest{Magnet: magnet, FileIndex: -1})
	require.NoError(t, err)
	require.NotNil(t, res.Source)

	tor, _ := currentFile(engine)
	require.NotNil(t, tor)

	srv := httptest.NewServer(engine.Handler())
	defer srv.Close()

	streamURL := fmt.Sprintf("%s/t/%s/0", srv.URL, mi.HashInfoBytes().HexString())
	httpClient := &http.Client{
		Transport: &http.Transport{
			DisableCompression: true,
		},
	}
	t.Cleanup(httpClient.CloseIdleConnections)

	// 1. 模拟 mpv 从字节 0 打开流并顺序读过 8MB 起播门槛。
	req0Ctx, cancelReq0 := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelReq0()
	req0, err := http.NewRequestWithContext(req0Ctx, http.MethodGet, streamURL, nil)
	require.NoError(t, err)
	req0.Header.Set("Range", "bytes=0-")

	resp0, err := httpClient.Do(req0)
	require.NoError(t, err)
	defer resp0.Body.Close()
	require.Equal(t, http.StatusPartialContent, resp0.StatusCode)

	headBuf := make([]byte, bufferStartBytes+64<<10)
	_, err = io.ReadFull(resp0.Body, headBuf)
	require.NoError(t, err, "应能顺序读过 8MB 起播门槛")
	require.True(t, bytes.Equal(wantData[:len(headBuf)], headBuf), "头部读取字节必须一致")

	// 2. 在旧连接仍打开的情况下，发后缀 Range 请求读取文件尾（模拟 MKV Cues 读取）。
	tailCtx, cancelTail := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelTail()
	reqTail, err := http.NewRequestWithContext(tailCtx, http.MethodGet, streamURL, nil)
	require.NoError(t, err)
	reqTail.Header.Set("Range", fmt.Sprintf("bytes=-%d", tailRead))

	tailStart := time.Now()
	respTail, err := httpClient.Do(reqTail)
	require.NoError(t, err)
	tailHeaderElapsed := time.Since(tailStart)
	require.Equal(t, http.StatusPartialContent, respTail.StatusCode)
	assert.Equal(t, fmt.Sprintf("bytes %d-%d/%d", fileBytes-tailRead, fileBytes-1, fileBytes),
		respTail.Header.Get("Content-Range"))
	assert.Less(t, tailHeaderElapsed, 2*time.Second, "尾部后缀 Range 的 206 头应立刻抵达")

	tailGot, err := io.ReadAll(respTail.Body)
	respTail.Body.Close()
	require.NoError(t, err)
	tailBodyElapsed := time.Since(tailStart)
	require.Len(t, tailGot, int(tailRead))
	assert.True(t, bytes.Equal(wantData[fileBytes-tailRead:], tailGot), "尾部 Cues 区间字节必须逐字节一致")
	t.Logf("尾部后缀 Range：206 头 %v，完整 64KB %v", tailHeaderElapsed.Round(time.Millisecond), tailBodyElapsed.Round(time.Millisecond))

	// 3. 找一个完全未开始下载的中段分片，模拟拖进度条到未缓冲区域。
	// 此时旧连接 resp0 仍然保持打开（模拟 FFmpeg http_seek_internal 在收到新 206 头前不关旧连接）。
	targetPiece := -1
	for idx := 14; idx <= 21; idx++ {
		if tor.PieceBytesMissing(idx) == pieceLen {
			targetPiece = idx
			break
		}
	}
	require.NotEqual(t, -1, targetPiece, "中段应仍有尚未下载的分片用于测试未缓冲 seek")

	seekOffset := int64(targetPiece)*pieceLen + 4096
	seekEnd := seekOffset + seekRead - 1

	seekCtx, cancelSeek := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSeek()
	reqSeek, err := http.NewRequestWithContext(seekCtx, http.MethodGet, streamURL, nil)
	require.NoError(t, err)
	reqSeek.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", seekOffset, seekEnd))

	seekStart := time.Now()
	respSeek, err := httpClient.Do(reqSeek)
	require.NoError(t, err)
	defer respSeek.Body.Close()
	seekHeaderElapsed := time.Since(seekStart)

	require.Equal(t, http.StatusPartialContent, respSeek.StatusCode)
	assert.Equal(t, fmt.Sprintf("bytes %d-%d/%d", seekOffset, seekEnd, fileBytes),
		respSeek.Header.Get("Content-Range"))
	assert.Equal(t, "video/x-matroska", respSeek.Header.Get("Content-Type"))
	assert.Less(t, seekHeaderElapsed, time.Second,
		"206 响应头必须在目标分片下载完成之前立刻 flush 出去")
	assert.Positive(t, tor.PieceBytesMissing(targetPiece),
		"收到 206 响应头时目标分片（第 %d 片）尚未下完，证明头不是等 Read 返回才发出的", targetPiece)

	// 收到 206 响应头后立刻关闭旧连接（模拟 FFmpeg 关掉旧 HTTP 流，释放旧 reader）。
	require.NoError(t, resp0.Body.Close())
	cancelReq0()

	seekGot, err := io.ReadAll(respSeek.Body)
	require.NoError(t, err)
	seekBodyElapsed := time.Since(seekStart)

	require.Len(t, seekGot, int(seekRead))
	assert.True(t, bytes.Equal(wantData[seekOffset:seekEnd+1], seekGot), "seek 目标区间字节必须逐字节一致")
	assert.Less(t, seekBodyElapsed, 15*time.Second,
		"关闭旧连接后单一片 Now 应在合理时间内交付目标分片，不被相邻分片饿死")
	t.Logf("中段未缓冲 seek（片 %d）：206 头 %v，完整 64KB %v",
		targetPiece, seekHeaderElapsed.Round(time.Millisecond), seekBodyElapsed.Round(time.Millisecond))
}
