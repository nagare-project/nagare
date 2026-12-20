package artcache

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsPrivateBlocksIPv4MappedIPv6AndCGNAT(t *testing.T) {
	blocked := []string{
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:10.0.0.1",
		"::ffff:192.168.1.1",
		"::ffff:100.64.0.1",
		"100.64.0.1",
		"100.127.255.254",
		"0.1.2.3",
		"127.0.0.1",
		"::1",
		"169.254.169.254",
		"255.255.255.255",
		"::ffff:255.255.255.255",
	}
	for _, s := range blocked {
		assert.Truef(t, isPrivate(net.ParseIP(s)), "%s 必须被识别为非公网地址", s)
	}
	allowed := []string{
		"1.1.1.1",
		"93.184.216.34",
		"100.63.255.255",
		"100.128.0.1",
		"2606:4700::1111",
	}
	for _, s := range allowed {
		assert.Falsef(t, isPrivate(net.ParseIP(s)), "%s 是公网地址，不应拦截", s)
	}

	_, err := guardedDial(context.Background(), "tcp", "[::ffff:127.0.0.1]:443")
	require.ErrorContains(t, err, "没有可用的公网地址")
	_, err = guardedDial(context.Background(), "tcp", "100.64.0.1:443")
	require.ErrorContains(t, err, "没有可用的公网地址")
}

func TestValidateProxyTargetSSRFDefense(t *testing.T) {
	allowed := []string{
		"https://s4.anilist.co/file/anilistcdn/media/a.jpg",
		"https://animegoclub.com/img/anilist/media/a.jpg",
		"https://1.1.1.1/a.jpg",
		"https://[2606:4700::1111]/a.jpg",
	}
	for _, raw := range allowed {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.NoError(t, validateProxyTarget(u), raw)
	}

	blocked := []string{
		"http://s4.anilist.co/a.jpg",
		"https://user:pass@s4.anilist.co/a.jpg",
		"https://localhost/a.jpg",
		"https://localhost./a.jpg",
		"https://sub.localhost/a.jpg",
		"https://nas.local/a.jpg",
		"https://127.0.0.1/a.jpg",
		"https://127.0.0.1:8443/a.jpg",
		"https://[::1]/a.jpg",
		"https://[::ffff:127.0.0.1]/a.jpg",
		"https://[::ffff:169.254.169.254]/a.jpg",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.1/a.jpg",
		"https://172.16.0.1/a.jpg",
		"https://192.168.1.1/a.jpg",
		"https://100.64.0.1/a.jpg",
		"https://0.0.0.0/a.jpg",
		"https://255.255.255.255/a.jpg",
		"https://[::ffff:255.255.255.255]/a.jpg",
		"https://0x7f000001/a.jpg",
		"https://2130706433/a.jpg",
		"https://0177.0.0.1/a.jpg",
		"https://127.1/a.jpg",
		"https://metadata/a.jpg",
		"https://intranet/a.jpg",
	}
	for _, raw := range blocked {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Error(t, validateProxyTarget(u), "目标 %s 必须被代理前 SSRF 校验拒绝", raw)
	}
}

// newConnectProxy 在本地回环启动一个最小 HTTP CONNECT 隧道代理：
// 记录收到的每一个 CONNECT 目标，并将允许的目标转发到给定的本地 TLS 测试服务。
func newConnectProxy(t *testing.T, tunnelTargetAddr string) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var connects []string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		connects = append(connects, r.Host)
		mu.Unlock()

		upstream, err := net.Dial("tcp", tunnelTargetAddr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, buf, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = buf.Flush()

		go func() {
			defer upstream.Close()
			defer clientConn.Close()
			_, _ = io.Copy(upstream, buf)
		}()
		go func() {
			defer upstream.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, upstream)
		}()
	}))
	t.Cleanup(proxySrv.Close)
	return proxySrv, &connects, &mu
}

func TestProxyAllowsLoopbackProxyAndBlocksPrivateTargetsAndRedirects(t *testing.T) {
	// 本地 TLS 测试上游，模拟公网图床 public.example
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/redir-loopback":
			http.Redirect(w, r, "https://127.0.0.1:8443/secret.png", http.StatusFound)
		case "/redir-v4mapped":
			http.Redirect(w, r, "https://[::ffff:127.0.0.1]/secret.png", http.StatusFound)
		case "/redir-http":
			http.Redirect(w, r, "http://public.example/plain.png", http.StatusFound)
		case "/redir-bypass-loopback":
			http.Redirect(w, r, "https://127.0.0.1:8443/bypass-secret.png", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	upstreamAddr := strings.TrimPrefix(upstream.URL, "https://")
	proxySrv, connects, connMu := newConnectProxy(t, upstreamAddr)
	proxyURL, err := url.Parse(proxySrv.URL)
	require.NoError(t, err)

	// 保持真实 guardedDial（不替换 dialContext！），验证直连分支确实走 guardedDial 拦回环
	c, err := New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(c.toneWG.Wait)
	c.rt.tlsConfig = &tls.Config{InsecureSkipVerify: true}
	c.rt.proxyFunc = func(req *http.Request) (*url.URL, error) {
		// 模拟 ProxyOverride 命中 127.0.0.1 时返回 nil（强制切回 directTransport）
		if req.URL.Hostname() == "127.0.0.1" && req.URL.Path == "/bypass-secret.png" {
			return nil, nil
		}
		return proxyURL, nil
	}

	// 1. 本地回环代理放行公网目标
	f, err := c.Open(context.Background(), "https://public.example/ok.png")
	require.NoError(t, err)
	got, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, pngBytes, got)

	// 2. 代理目标为私网 / 回环 / IPv4-mapped IPv6 / localhost 直接被拒，不触碰代理
	connMu.Lock()
	beforeDirectTargets := len(*connects)
	connMu.Unlock()
	for _, target := range []string{
		"https://127.0.0.1/secret.png",
		"https://[::ffff:127.0.0.1]/secret.png",
		"https://localhost/secret.png",
		"https://100.64.0.1/secret.png",
	} {
		_, err := c.Open(context.Background(), target)
		require.Error(t, err, target)
	}
	connMu.Lock()
	assert.Equal(t, beforeDirectTargets, len(*connects), "被 SSRF 拦截的目标不得发往代理")
	connMu.Unlock()

	// 3. 302 重定向到 127.0.0.1 / [::ffff:127.0.0.1] / 明文 http 全部在第二跳被拒
	for _, path := range []string{"/redir-loopback", "/redir-v4mapped", "/redir-http"} {
		_, err := c.Open(context.Background(), "https://public.example"+path)
		require.Error(t, err, path)
	}
	connMu.Lock()
	for _, host := range *connects {
		assert.NotContains(t, host, "127.0.0.1", "代理绝不能收到对内网的重定向 CONNECT")
		assert.NotContains(t, host, "ffff", "代理绝不能收到对 IPv4-mapped IPv6 的重定向 CONNECT")
	}
	connMu.Unlock()

	// 4. 第一跳走代理 → 第二跳 302 命中 ProxyOverride 返回 nil → 必须切回 directTransport 走 guardedDial 拦下
	_, err = c.Open(context.Background(), "https://public.example/redir-bypass-loopback")
	require.Error(t, err)
	assert.ErrorContains(t, err, "没有可用的公网地址")
}

func TestProxyErrorSanitizesCredentials(t *testing.T) {
	// 1. 代理连接拒绝（监听后立刻关闭端口，保证确定性失败）
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closedAddr := ln.Addr().String()
	require.NoError(t, ln.Close())

	secretProxy, err := url.Parse("http://alice:supersecret999@" + closedAddr)
	require.NoError(t, err)

	c, err := New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(c.toneWG.Wait)
	c.rt.proxyFunc = func(*http.Request) (*url.URL, error) {
		return secretProxy, nil
	}

	_, err = c.Open(context.Background(), "https://s4.anilist.co/file/anilistcdn/media/cred-test.jpg")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "supersecret999")
	assert.NotContains(t, err.Error(), "alice")
	assert.NotContains(t, err.Error(), "cred-test.jpg")

	// 2. 代理返回 407 Proxy Authentication Required
	var hits atomic.Int32
	authProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "Proxy Authentication Required", http.StatusProxyAuthRequired)
	}))
	defer authProxy.Close()
	authURL, err := url.Parse(authProxy.URL)
	require.NoError(t, err)
	authURL.User = url.UserPassword("bob", "topsecret_pw")

	c2, err := New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(c2.toneWG.Wait)
	c2.rt.proxyFunc = func(*http.Request) (*url.URL, error) {
		return authURL, nil
	}

	_, err = c2.Open(context.Background(), "https://s4.anilist.co/file/anilistcdn/media/auth-test.jpg")
	require.Error(t, err)
	assert.EqualValues(t, 1, hits.Load())
	assert.NotContains(t, err.Error(), "topsecret_pw")
	assert.NotContains(t, err.Error(), "bob")
	assert.NotContains(t, err.Error(), "auth-test.jpg")

	// 确保缓存目录未残留半截文件
	entries, err := os.ReadDir(c2.dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), dlTempPrefix), "失败后不得残留临时文件: %s", e.Name())
	}
}

func TestRoutingTransportDisablesHTTP2AndSetsTimeouts(t *testing.T) {
	rt := newRoutingTransport(dialContext)
	assert.False(t, rt.direct.ForceAttemptHTTP2)
	assert.NotNil(t, rt.direct.TLSNextProto)
	assert.Empty(t, rt.direct.TLSNextProto)
	assert.Equal(t, 30*time.Second, rt.direct.IdleConnTimeout)
	assert.Equal(t, 10*time.Second, rt.direct.TLSHandshakeTimeout)
	assert.Equal(t, 10*time.Second, rt.direct.ResponseHeaderTimeout)

	proxyURL, err := url.Parse("http://127.0.0.1:7897")
	require.NoError(t, err)
	pt := rt.proxyTransportFor(proxyURL)
	assert.False(t, pt.ForceAttemptHTTP2)
	assert.NotNil(t, pt.TLSNextProto)
	assert.Empty(t, pt.TLSNextProto)
	assert.Equal(t, 30*time.Second, pt.IdleConnTimeout)
	assert.Equal(t, 10*time.Second, pt.TLSHandshakeTimeout)
	assert.Equal(t, 10*time.Second, pt.ResponseHeaderTimeout)
}

func TestCacheCloseIdleConnectionsClosesDirectAndProxy(t *testing.T) {
	// 1. 验证直连 Transport 空闲连接被关闭
	var (
		mu         sync.Mutex
		directIdle = make(chan struct{}, 1)
		directDown = make(chan struct{}, 1)
	)
	var directIdleOnce, directClosedOnce sync.Once
	directSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	directSrv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch state {
		case http.StateIdle:
			directIdleOnce.Do(func() { directIdle <- struct{}{} })
		case http.StateClosed:
			directClosedOnce.Do(func() { directDown <- struct{}{} })
		}
	}
	directSrv.Start()
	defer directSrv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	_, err := c.getUnvalidated(context.Background(), directSrv.URL+"/a.png")
	require.NoError(t, err)
	select {
	case <-directIdle:
	case <-time.After(2 * time.Second):
		t.Fatal("等待直连进入空闲连接池超时")
	}

	// 2. 验证代理 Transport 空闲连接也被关闭（与 direct 并发验证无竞态）
	var proxyIdleOnce, proxyClosedOnce sync.Once
	proxyIdle := make(chan struct{}, 1)
	proxyClosed := make(chan struct{}, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			proxyIdleOnce.Do(func() { proxyIdle <- struct{}{} })
		case http.StateClosed:
			proxyClosedOnce.Do(func() { proxyClosed <- struct{}{} })
		}
	}
	upstream.StartTLS()
	defer upstream.Close()

	upstreamAddr := strings.TrimPrefix(upstream.URL, "https://")
	proxySrv, _, _ := newConnectProxy(t, upstreamAddr)
	proxyURL, err := url.Parse(proxySrv.URL)
	require.NoError(t, err)

	cProxy, err := New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(cProxy.toneWG.Wait)
	cProxy.rt.tlsConfig = &tls.Config{InsecureSkipVerify: true}
	cProxy.rt.proxyFunc = func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	f, err := cProxy.Open(context.Background(), "https://public.example/proxy-idle.png")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	select {
	case <-proxyIdle:
	case <-time.After(2 * time.Second):
		t.Fatal("等待代理连接进入空闲连接池超时")
	}

	c.CloseIdleConnections()
	cProxy.CloseIdleConnections()

	select {
	case <-directDown:
	case <-time.After(2 * time.Second):
		t.Fatal("CloseIdleConnections 未关闭直连空闲连接")
	}
	select {
	case <-proxyClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("CloseIdleConnections 未关闭代理空闲连接")
	}
}
