// 流端点：mpv 带 Range 头来拉字节。
//
// 挂载点是 /stream/{capability}/...，httpserver 校验完能力段后把路径改写成
// /t/{infohash}/{index} 再转进来。能力段因此从不流经本文件，也就不可能被写进
// 日志或错误信息。
package torrentstream

import (
	"context"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/torrent"
)

const (
	// readerReadahead 是种子 reader 的预读窗口。
	readerReadahead = 5 << 20
	// infohashHexLen 是 v1 infohash 的十六进制长度（v2 也截断到 20 字节）。
	infohashHexLen = 40
)

// streamTarget 是流处理器对「当前可服务的媒体」的全部需求。
type streamTarget struct {
	name string
	size int64
	open func(ctx context.Context, startAt int64) (io.ReadSeekCloser, error)
	// openHead 开一个只读文件头 n 字节的 reader（弹幕哈希用）：它的优先级窗口与预读
	// 都不越过 n，续播时不会拿 16MB 之后用不上的字节去和 mpv 的读位置抢带宽。
	// 流处理器用不到它，测试替身可以不填。
	openHead func(ctx context.Context, n int64) (io.ReadSeekCloser, error)
}

// streamSource 把「怎么找到文件与 reader」收成一个窄接口：
// handler 因此可以脱离真实种子做测试。
type streamSource interface {
	streamFor(infohash string, index int) *streamTarget
}

type streamHandler struct{ src streamSource }

func (h streamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	infohash, index, ok := parseStreamPath(r.URL.Path)
	if !ok {
		streamNotFound(w)
		return
	}
	target := h.src.streamFor(infohash, index)
	if target == nil {
		// 路径合法但对不上当前会话，同样 404 而不是 400：
		// 「这个种子存在过但现在没在播」对探测者也是信息。
		streamNotFound(w)
		return
	}

	w.Header().Set("Accept-Ranges", "bytes")
	// 按 Range 起点开 reader：优先级窗口在 ServeContent 解析请求之前就挪到
	// 请求区间，分片请求早一步发出去。
	body, err := target.open(r.Context(), rangeStart(r.Header.Get("Range"), target.size))
	if err != nil {
		streamNotFound(w)
		return
	}
	defer body.Close()

	// 显式指定 Content-Type，防止 http.ServeContent 在缺少系统 MIME 映射时
	// 回跳偏移 0 读 512 字节嗅探，污染 trackedReader 上报的读位置。
	w.Header().Set("Content-Type", streamContentType(target.name))

	// 206 / Range / 断点续传全部交给标准库，自己绝不解析 Range 语义。
	// 用 flushHeaderWriter 保证 WriteHeader 后立刻把响应头刷给客户端，避免在
	// io.CopyN -> body.Read() 阻塞期间卡住 FFmpeg 的 http_seek_internal（不收 206 头不关旧连接）。
	// modtime 传零值：种子内容不可变，没有条件请求可谈。
	// mpv 退出导致的读中断由 r.Context() 收敛，不是错误，不记日志。
	http.ServeContent(&flushHeaderWriter{ResponseWriter: w}, r, target.name, time.Time{}, body)
}

// flushHeaderWriter 在 WriteHeader 后立刻把响应头 flush 出去，同时保持 Unwrap 与 Flusher 兼容。
type flushHeaderWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *flushHeaderWriter) WriteHeader(code int) {
	if code >= 100 && code <= 199 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
	w.Flush()
}

func (w *flushHeaderWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *flushHeaderWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *flushHeaderWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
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

// streamContentType 按扩展名决定 Content-Type，始终返回非空值，
// 确保 http.ServeContent 绝不回跳偏移 0 嗅探。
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

// parseStreamPath 解析 /t/{infohash}/{index}。形状不对一律判失败（调用方回 404）。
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

// rangeStart 取出请求区间的起点，支持 "bytes=<start>-[end]" 与后缀式 "bytes=-<suffix>"。
// 取不到就当 0 —— 这只是给优先级窗口的提示，真正的区间语义由 ServeContent 决定。
func rangeStart(header string, fileLen int64) int64 {
	const prefix = "bytes="
	if !strings.HasPrefix(header, prefix) {
		return 0
	}
	spec := header[len(prefix):]
	if i := strings.IndexByte(spec, ','); i >= 0 {
		spec = spec[:i]
	}
	spec = strings.TrimSpace(spec)
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0
	}
	if dash == 0 {
		// 后缀式 "-65536"（最后 65536 字节）：按文件长度换算出尾部起点。
		if fileLen <= 0 {
			return 0
		}
		suffix, err := strconv.ParseUint(strings.TrimSpace(spec[1:]), 10, 63)
		if err != nil || suffix == 0 {
			return 0
		}
		return max(fileLen-int64(suffix), 0)
	}
	n, err := strconv.ParseUint(strings.TrimSpace(spec[:dash]), 10, 63)
	if err != nil {
		return 0
	}
	return int64(n)
}

// streamFor 实现 streamSource：只有与当前会话完全对上的 infohash + index 才给流。
func (e *Engine) streamFor(infohash string, index int) *streamTarget {
	e.mu.Lock()
	sess := e.sess
	e.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.target(infohash, index)
}

// target 返回当前会话可服务的流；对不上返回 nil。
//
// 合集里刚被换走的那一集（retired）也照常服务：换集准备期间旧的一集还在播，这时拖一下进度条
// mpv 就会带着旧地址重新请求，回 404 会让 mpv 直接结束这一集。它的 reader 登记在它停用了的
// 管理器上：只记账、不改分片优先级（读多少由 anacrolix 自己的 reader 预读决定），换集没成、
// 换回这一集时窗口按这些 reader 的位置重画（见 retiredFile）。
func (s *session) target(infohash string, index int) *streamTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !strings.EqualFold(s.infohash, infohash) {
		return nil
	}
	var (
		file *torrent.File
		pm   *priorityManager
		name string
	)
	switch {
	case s.file != nil && s.index == index:
		file, pm, name = s.file, s.pm, s.item.FileName
	case s.retired != nil && s.retired.index == index:
		file, pm, name = s.retired.file, s.retired.pm, s.retired.item.FileName
	default:
		return nil
	}
	return &streamTarget{
		name: name,
		size: file.Length(),
		open: func(ctx context.Context, startAt int64) (io.ReadSeekCloser, error) {
			return openReader(ctx, file, pm, startAt, 0), nil
		},
		openHead: func(ctx context.Context, n int64) (io.ReadSeekCloser, error) {
			return openReader(ctx, file, pm, 0, n), nil
		},
	}
}

// openReader 开一个跟随优先级窗口的种子 reader。end > 0 时它最多读到 end（不含）。
func openReader(ctx context.Context, file *torrent.File, pm *priorityManager, startAt, end int64) io.ReadSeekCloser {
	r := file.NewReader()
	r.SetContext(ctx)
	r.SetResponsive()
	if end > 0 {
		// anacrolix 自己也会按预读把读位置之后的分片抬到 Readahead；有上界的 reader
		// 预读到上界为止，否则读到 16MB 附近时还会去要后面 5MB 用不上的数据。
		r.SetReadaheadFunc(func(rc torrent.ReadaheadContext) int64 {
			return max(min(readerReadahead, end-rc.CurrentPos), 1)
		})
	} else {
		r.SetReadahead(readerReadahead)
	}
	tracked := &trackedReader{inner: r, pm: pm}
	if pm != nil {
		tracked.id = pm.addReaderUpTo(startAt, end)
	}
	return tracked
}

// trackedReader 把 reader 的实际读位置喂给优先级管理器。
//
// 只在 Read 之后上报、不在 Seek 时上报：http.ServeContent 会先 Seek 到文件尾取
// 长度、再 Seek 回开头，跟着那两跳挪窗口只会让优先级来回抖动。真正决定该先下
// 哪些分片的是字节被消费的位置。
type trackedReader struct {
	inner  torrent.Reader
	pm     *priorityManager
	id     int
	pos    int64
	closed bool
}

func (t *trackedReader) Read(p []byte) (int, error) {
	n, err := t.inner.Read(p)
	if n > 0 {
		t.pos += int64(n)
		if t.pm != nil {
			t.pm.report(t.id, t.pos)
		}
	}
	return n, err
}

func (t *trackedReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := t.inner.Seek(offset, whence)
	if err == nil {
		t.pos = pos
	}
	return pos, err
}

func (t *trackedReader) Close() error {
	if t.closed {
		return nil
	}
	t.closed = true
	if t.pm != nil {
		t.pm.removeReader(t.id)
	}
	return t.inner.Close()
}
