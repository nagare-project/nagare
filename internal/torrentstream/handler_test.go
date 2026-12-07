package torrentstream

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testInfohash = "0123456789abcdef0123456789abcdef01234567"

// nopSeekCloser 让内存里的字节能被 http.ServeContent 消费。
type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

// fakeStreamSource 把「怎么拿到文件与 reader」替换成内存实现，
// 于是 handler 的路由、404 判定与 Range 转交都能脱离真实种子测试。
type fakeStreamSource struct {
	infohash  string
	index     int
	name      string
	data      []byte
	opens     int
	lastStart int64
}

func (f *fakeStreamSource) streamFor(infohash string, index int) *streamTarget {
	if infohash != f.infohash || index != f.index {
		return nil
	}
	return &streamTarget{
		name: f.name,
		size: int64(len(f.data)),
		open: func(context.Context, int64) (io.ReadSeekCloser, error) {
			return nopSeekCloser{bytes.NewReader(f.data)}, nil
		},
	}
}

func newTestHandler() (http.Handler, *fakeStreamSource) {
	src := &fakeStreamSource{
		infohash: testInfohash,
		index:    3,
		name:     "[DBD-Raws][摇曳露营△][01][1080P][BDRip].mkv",
		data:     []byte("0123456789abcdefghij"),
	}
	// 用一层包装记录 open 的起点，验证 Range 起点确实被提前交给了优先级窗口。
	wrapped := &recordingSource{inner: src}
	return streamHandler{src: wrapped}, src
}

type recordingSource struct{ inner *fakeStreamSource }

func (r *recordingSource) streamFor(infohash string, index int) *streamTarget {
	target := r.inner.streamFor(infohash, index)
	if target == nil {
		return nil
	}
	open := target.open
	target.open = func(ctx context.Context, startAt int64) (io.ReadSeekCloser, error) {
		r.inner.opens++
		r.inner.lastStart = startAt
		return open(ctx, startAt)
	}
	return target
}

func doGet(h http.Handler, path, rangeHeader string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStreamHandlerServesFullBody(t *testing.T) {
	h, src := newTestHandler()
	rec := doGet(h, "/t/"+testInfohash+"/3", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, string(src.data), rec.Body.String())
	assert.Equal(t, "bytes", rec.Header().Get("Accept-Ranges"))
	assert.Equal(t, int64(0), src.lastStart, "无 Range 时窗口起点是 0")
}

func TestStreamHandlerServesRange(t *testing.T) {
	h, src := newTestHandler()
	rec := doGet(h, "/t/"+testInfohash+"/3", "bytes=4-9")

	require.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, "456789", rec.Body.String())
	assert.Equal(t, "bytes 4-9/20", rec.Header().Get("Content-Range"))
	assert.Equal(t, int64(4), src.lastStart, "Range 起点应在开 reader 时就交给优先级窗口")
}

func TestStreamHandlerServesOpenEndedRange(t *testing.T) {
	h, src := newTestHandler()
	rec := doGet(h, "/t/"+testInfohash+"/3", "bytes=10-")

	require.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, "abcdefghij", rec.Body.String())
	assert.Equal(t, int64(10), src.lastStart)
}

func TestStreamHandlerNotFound(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{"路径段数不对", "/t/" + testInfohash},
		{"多余的路径段", "/t/" + testInfohash + "/3/extra"},
		{"前缀不是 t", "/x/" + testInfohash + "/3"},
		{"infohash 不是十六进制", "/t/" + testInfohash[:39] + "z/3"},
		{"infohash 长度不对", "/t/abcdef/3"},
		{"下标不是数字", "/t/" + testInfohash + "/abc"},
		{"下标为负", "/t/" + testInfohash + "/-1"},
		{"infohash 与当前会话不符", "/t/" + "89abcdef0123456789abcdef0123456789abcdef" + "/3"},
		{"文件下标与当前会话不符", "/t/" + testInfohash + "/4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTestHandler()
			rec := doGet(h, tc.path, "")
			assert.Equal(t, http.StatusNotFound, rec.Code, "不合法请求一律 404，不泄露端点是否存在")
		})
	}
}

func TestStreamHandlerAcceptsUppercaseInfohash(t *testing.T) {
	h, _ := newTestHandler()
	upper := "0123456789ABCDEF0123456789ABCDEF01234567"
	rec := doGet(h, "/t/"+upper+"/3", "")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestRangeStart(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		fileLen int64
		want    int64
	}{
		{"空头", "", 10000, 0},
		{"从头开放区间", "bytes=0-", 10000, 0},
		{"开放区间", "bytes=1234-", 10000, 1234},
		{"闭区间", "bytes=1234-5678", 10000, 1234},
		{"多区间取首段", "bytes=100-200,300-400", 10000, 100},
		{"后缀区间算出尾部起点", "bytes=-500", 10000, 9500},
		{"后缀区间带空白", "bytes= -65536", 1000000, 934464},
		{"后缀长度大于文件长夹回 0", "bytes=-500", 200, 0},
		{"后缀区间但文件长度未知", "bytes=-500", 0, 0},
		{"后缀为 0", "bytes=-0", 10000, 0},
		{"后缀非法负号", "bytes=--500", 10000, 0},
		{"后缀非法正号", "bytes=-+500", 10000, 0},
		{"后缀溢出", "bytes=-99999999999999999999999", 10000, 0},
		{"起点非法", "bytes=abc-", 10000, 0},
		{"起点无连字符", "bytes=1234", 10000, 0},
		{"单位不对", "items=1-2", 10000, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, rangeStart(tc.header, tc.fileLen))
		})
	}
}

func TestFlushHeaderWriterPreservesUnwrapAndFlusher(t *testing.T) {
	rec := httptest.NewRecorder()
	fw := &flushHeaderWriter{ResponseWriter: rec}

	assert.Same(t, rec, fw.Unwrap())
	fw.WriteHeader(http.StatusPartialContent)
	assert.True(t, rec.Flushed, "WriteHeader 后必须立刻 flush")
	assert.Equal(t, http.StatusPartialContent, rec.Code)

	// 重复 WriteHeader 无副作用。
	fw.WriteHeader(http.StatusInternalServerError)
	assert.Equal(t, http.StatusPartialContent, rec.Code)

	// ResponseController 可穿透 Unwrap 调用 Flush。
	require.NoError(t, http.NewResponseController(fw).Flush())
}

func TestStreamContentTypeFallback(t *testing.T) {
	assert.Equal(t, "application/octet-stream", streamContentType("video.unknownext"))
	assert.Equal(t, "application/octet-stream", streamContentType("noext"))
	for _, ext := range []string{".mkv", ".MKV", ".mp4", ".m4v", ".webm", ".ts", ".m2ts", ".mov", ".avi", ".flv"} {
		ct := streamContentType("sample" + ext)
		assert.NotEmpty(t, ct, "扩展名 %s 必须返回非空 Content-Type", ext)
		assert.NotEqual(t, "application/octet-stream", ct, "常见视频扩展名 %s 不应退化为 octet-stream", ext)
	}
}

// blockingReader 允许 Seek 立即完成，但首次 Read 在收到 release 信号前一直阻塞，
// 用来验证 206 响应头是否在 body.Read 阻塞之前就已经刷给客户端。
type blockingReader struct {
	*bytes.Reader
	ctx         context.Context
	readEntered chan struct{}
	enterOnce   sync.Once
	release     <-chan struct{}
}

func (b *blockingReader) Read(p []byte) (int, error) {
	b.enterOnce.Do(func() { close(b.readEntered) })
	select {
	case <-b.release:
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
	return b.Reader.Read(p)
}

func (b *blockingReader) Close() error { return nil }

type customTargetSource struct {
	target func() *streamTarget
}

func (c customTargetSource) streamFor(infohash string, index int) *streamTarget {
	if infohash != testInfohash || index != 3 {
		return nil
	}
	return c.target()
}

// 回归测试：http.ServeContent 在 WriteHeader(206) 后紧接着阻塞在 body.Read()，
// 响应头必须在此之前就 flush 出去，否则 FFmpeg 的 http_seek_internal 不会关闭旧连接。
func TestStreamHandlerFlushes206HeadersBeforeBlockingRead(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	readEntered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	h := streamHandler{src: customTargetSource{target: func() *streamTarget {
		return &streamTarget{
			name: "episode.mkv",
			open: func(ctx context.Context, _ int64) (io.ReadSeekCloser, error) {
				return &blockingReader{
					Reader:      bytes.NewReader(data),
					ctx:         ctx,
					readEntered: readEntered,
					release:     release,
				}, nil
			},
		}
	}}}

	srv := httptest.NewServer(h)
	// 先注册 srv.Close，再注册 unblock：LIFO 确保就算测试失败也会先放行阻塞的 Read，再关 server。
	defer srv.Close()
	defer unblock()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/t/"+testInfohash+"/3", nil)
	require.NoError(t, err)
	req.Header.Set("Range", "bytes=4-9")

	type respResult struct {
		resp *http.Response
		err  error
	}
	respCh := make(chan respResult, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		respCh <- respResult{resp: resp, err: err}
	}()

	select {
	case <-readEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler 未进入 body.Read()")
	}

	// 此时 release 尚未关闭，body.Read() 仍在阻塞；206 响应头必须已经抵达客户端。
	var resp *http.Response
	select {
	case res := <-respCh:
		require.NoError(t, res.err)
		resp = res.resp
	case <-time.After(1 * time.Second):
		t.Fatal("206 响应头在 body.Read() 阻塞期间没有被 flush 出去")
	}
	defer resp.Body.Close()

	assert.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Equal(t, "bytes 4-9/20", resp.Header.Get("Content-Range"))
	assert.Equal(t, "video/x-matroska", resp.Header.Get("Content-Type"))

	// 放行 Read，确认响应体字节完整无损。
	unblock()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "456789", string(body))
}

// spyReader 记录每一次 Read 发生时的文件偏移，用于断言 ServeContent 从不回跳 0 嗅探。
type spyReader struct {
	*bytes.Reader
	pos         int64
	readOffsets []int64
}

func (s *spyReader) Read(p []byte) (int, error) {
	s.readOffsets = append(s.readOffsets, s.pos)
	n, err := s.Reader.Read(p)
	s.pos += int64(n)
	return n, err
}

func (s *spyReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := s.Reader.Seek(offset, whence)
	if err == nil {
		s.pos = pos
	}
	return pos, err
}

func (s *spyReader) Close() error { return nil }

// 回归测试：未知扩展名（或系统缺少 mime 表项的 .mkv/.ts）绝不能触发 ServeContent
// 回跳偏移 0 读 512 字节嗅探 Content-Type，否则会污染 trackedReader 上报位置。
func TestStreamHandlerNeverSniffsOffsetZero(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	tests := []struct {
		name     string
		fileName string
		wantCT   string
	}{
		{"未知扩展名", "episode.unknownext", "application/octet-stream"},
		{"无扩展名", "episode", "application/octet-stream"},
		{"MKV 兜底", "episode.mkv", "video/x-matroska"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var spy *spyReader
			h := streamHandler{src: customTargetSource{target: func() *streamTarget {
				return &streamTarget{
					name: tc.fileName,
					open: func(context.Context, int64) (io.ReadSeekCloser, error) {
						spy = &spyReader{Reader: bytes.NewReader(data)}
						return spy, nil
					},
				}
			}}}

			rec := doGet(h, "/t/"+testInfohash+"/3", "bytes=10-15")
			require.Equal(t, http.StatusPartialContent, rec.Code)
			assert.Equal(t, "abcdef", rec.Body.String())
			assert.Equal(t, tc.wantCT, rec.Header().Get("Content-Type"))
			require.NotNil(t, spy)
			require.NotEmpty(t, spy.readOffsets)
			for _, off := range spy.readOffsets {
				assert.GreaterOrEqual(t, off, int64(10), "绝不能在偏移 0 读字节嗅探 Content-Type")
			}
		})
	}
}

// 回归测试：后缀 Range（bytes=-6）应按文件长度算出尾部起点传给 open，而不是 0。
func TestStreamHandlerSuffixRangePassesTailStart(t *testing.T) {
	h, src := newTestHandler()
	rec := doGet(h, "/t/"+testInfohash+"/3", "bytes=-6")

	require.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, "efghij", rec.Body.String())
	assert.Equal(t, "bytes 14-19/20", rec.Header().Get("Content-Range"))
	assert.Equal(t, int64(14), src.lastStart, "后缀 Range 应把计算出的尾部起点传给优先级窗口")
}
