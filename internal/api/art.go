package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/nagare-project/nagare/internal/artcache"
	"github.com/nagare-project/nagare/internal/store"
)

type artOpener interface {
	Open(ctx context.Context, rawURL string) (artcache.File, error)
}

// ArtHandler 按 fileId 提供番剧封面。
//
// 挂在能力 URL 下（/art/<能力段>/<fileId>），能力段在转发前已被剥掉，
// 处理器只看得到 /<fileId>。另有两种键：remote/<键>（目录图片登记表）与
// assoc/<clusterKey>（用户手动认定的作品封面）。
//
// 客户端给的是 fileId，不是图片地址 —— 真实地址从本机 store 的匹配结果里查。
// 这条设计是有意的：它让「让 nagare 去请求任意 URL」这个入口在客户端侧根本不存在。
type ArtHandler struct {
	st          *store.Store
	cache       artOpener
	remote      RemoteArtSource
	shutdownCtx context.Context
}

// NewArtHandler 构造封面处理器。
func NewArtHandler(st *store.Store, cache *artcache.Cache, remote RemoteArtSource) *ArtHandler {
	var opener artOpener
	if cache != nil {
		opener = cache
	}
	return &ArtHandler{st: st, cache: opener, remote: remote}
}

// WithShutdownContext 绑定进程退出取消上下文（须在开始服务前调用）：
// 退出时立即取消在途封面下载，同源降级模式下也不阻塞主服务优雅停机。
func (h *ArtHandler) WithShutdownContext(ctx context.Context) *ArtHandler {
	h.shutdownCtx = ctx
	return h
}

func (h *ArtHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fileID := strings.TrimPrefix(r.URL.Path, "/")
	if fileID == "" {
		http.NotFound(w, r)
		return
	}
	var source string
	var ok bool
	switch {
	case strings.HasPrefix(fileID, "remote/"):
		if h.remote != nil {
			source, ok = h.remote.Source(strings.TrimPrefix(fileID, "remote/"))
		}
	case strings.HasPrefix(fileID, assocCoverPrefix):
		// 手动认定的作品封面：键是 clusterKey，地址从本机关联记录里查
		a, found := h.st.Association(strings.TrimPrefix(fileID, assocCoverPrefix))
		source, ok = a.CoverURL, found && a.Mode == store.AssociationManual
	default:
		b, found := h.st.Binding(fileID)
		source, ok = b.CoverURL, found
	}

	if !ok || source == "" || h.cache == nil {
		// 没匹配过、或匹配结果里没有图 —— 都是常态，界面走无图版式。
		http.NotFound(w, r)
		return
	}
	if h.shutdownCtx != nil && h.shutdownCtx.Err() != nil {
		http.NotFound(w, r)
		return
	}

	openCtx := r.Context()
	if h.shutdownCtx != nil {
		var cancel context.CancelFunc
		openCtx, cancel = context.WithCancel(openCtx)
		stop := context.AfterFunc(h.shutdownCtx, cancel)
		defer func() {
			stop()
			cancel()
		}()
	}

	// Open 而不是 Get + os.Open：文件在转发完（Close）之前不会被后台淘汰或清空删掉
	f, err := h.cache.Open(openCtx, source)
	if err != nil {
		canceled := openCtx.Err() != nil && errors.Is(err, openCtx.Err())
		if !canceled {
			// 非取消的上游失败或冷却期：短缓存 60s，避免浏览器切页反复打同一个坏图。
			w.Header().Set("Cache-Control", "private, max-age=60")
			if !errors.Is(err, artcache.ErrCooldown) {
				// 不记录 URL：请求 URL 与上游地址都不进日志（见 middleware.go 的约束），
				// 这里只说哪个 fileId 失败了。
				log.Printf("art: 取封面失败（%q）：%v", fileID, withoutURL(err))
			}
		}
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// 封面按 URL 的 sha256 落盘，内容与路径一一对应，可以长期缓存。
	// private：这是本机地址，不该被任何中间层缓存（虽然本来也没有中间层）。
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	// 图片是外部来源，禁止浏览器嗅探成别的类型。
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "cover", st.ModTime(), f)
}

// withoutURL 去掉 *url.Error 里带着的上游图片地址：日志里不记任何 URL。
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
