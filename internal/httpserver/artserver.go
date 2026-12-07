package httpserver

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"sync"
)

// ListenArt 在 127.0.0.1 上随机分配空闲端口，供独立封面服务使用。
func ListenArt() (net.Listener, int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port < 1 || addr.Port > maxTCPPort {
		_ = ln.Close()
		return nil, 0, fmt.Errorf("无法确定封面服务监听端口")
	}
	return ln, addr.Port, nil
}

// ArtServerOptions 是构造独立封面服务的输入。
type ArtServerOptions struct {
	// Port 是实际监听端口，用于 Host 白名单精确匹配与 Origin 拼接。
	Port int
	// Capability 是封面端点的 128 位能力段，不能为空。
	Capability string
	// BaseContext 可选：绑定退出取消上下文，退出时立即取消所有在途封面下载。
	BaseContext context.Context
}

// ArtServer 在独立本地回环端口上仅承载 GET /art/{capability}/{path...}，
// 与主服务的 /api/* 隔离浏览器 HTTP/1.1 同源连接池。
type ArtServer struct {
	port       int
	capability string
	handler    http.Handler
	httpSrv    *http.Server

	artMu sync.RWMutex
	art   http.Handler
}

// NewArtServer 构造独立封面服务。Port 越界或 Capability 为空直接 panic。
func NewArtServer(opts ArtServerOptions) *ArtServer {
	if opts.Port < 1 || opts.Port > maxTCPPort {
		panic(fmt.Sprintf("httpserver: 非法封面服务端口 %d", opts.Port))
	}
	if opts.Capability == "" {
		panic("httpserver: 封面服务 capability 不能为空")
	}
	s := &ArtServer{
		port:       opts.Port,
		capability: opts.Capability,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /art/{capability}/{path...}", s.handleArt)

	s.handler = artSecurityHeaders(checkHost(opts.Port, mux))
	s.httpSrv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
	}
	if opts.BaseContext != nil {
		baseCtx := opts.BaseContext
		s.httpSrv.BaseContext = func(net.Listener) context.Context { return baseCtx }
	}
	return s
}

// Handler 暴露完整处理链，供测试直接调用。
func (s *ArtServer) Handler() http.Handler { return s.handler }

// Origin 返回独立封面服务的源（http://127.0.0.1:<port>）。
func (s *ArtServer) Origin() string { return fmt.Sprintf("http://127.0.0.1:%d", s.port) }

// Prefix 返回完整封面端点前缀（http://127.0.0.1:<port>/art/<capability>）。
func (s *ArtServer) Prefix() string {
	return fmt.Sprintf("http://127.0.0.1:%d/art/%s", s.port, s.capability)
}

// SetArtHandler 注册封面处理器；传 nil 即注销。
func (s *ArtServer) SetArtHandler(h http.Handler) {
	s.artMu.Lock()
	defer s.artMu.Unlock()
	s.art = h
}

func (s *ArtServer) artHandler() http.Handler {
	s.artMu.RLock()
	defer s.artMu.RUnlock()
	return s.art
}

// Serve 在给定 listener 上阻塞服务，直到出错或被 Close 关闭（返回 http.ErrServerClosed）。
func (s *ArtServer) Serve(ln net.Listener) error { return s.httpSrv.Serve(ln) }

// Close 立即关闭监听与所有活跃连接。
func (s *ArtServer) Close() error { return s.httpSrv.Close() }

func (s *ArtServer) handleArt(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("capability")), []byte(s.capability)) != 1 {
		writeError(w, http.StatusNotFound, "未找到")
		return
	}
	h := s.artHandler()
	if h == nil {
		writeError(w, http.StatusNotFound, "未找到")
		return
	}
	fwd := r.Clone(r.Context())
	fwd.URL.Path = "/" + r.PathValue("path")
	fwd.URL.RawPath = ""
	h.ServeHTTP(w, fwd)
}
