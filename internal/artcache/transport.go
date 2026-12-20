package artcache

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/netproxy"
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// isPrivateAddr 使用 netip.Addr.Unmap() 统一识别并拦截一切非公网地址：
// 回环、私网、链路本地（单播/组播）、未指定、组播、0.0.0.0/8、CGNAT 100.64.0.0/10，
// 以及 IPv4-mapped IPv6（如 ::ffff:127.0.0.1、::ffff:169.254.169.254）。
func isPrivateAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 0 || b == [4]byte{255, 255, 255, 255} {
			return true
		}
		if cgnatPrefix.Contains(addr) {
			return true
		}
	}
	return false
}

// isPrivate 判断 net.IP 是否为不该被访问的非公网地址段。
func isPrivate(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isPrivateAddr(addr)
}

// validateProxyTarget 在经代理发出任意一跳请求前（含 30x 重定向跳）校验目标 URL：
// 要求 https、无 userinfo，拒绝 localhost / *.localhost / *.local、单标签内网名、
// 非常规数字 IP 变形（十六进制/八进制/十进制整数）及任何非公网 IP 字面量（含 IPv4-mapped IPv6 与 CGNAT）。
func validateProxyTarget(u *url.URL) error {
	if u == nil {
		return errors.New("封面目标地址为空")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("封面目标必须是 https（收到 %q）", u.Scheme)
	}
	if u.User != nil {
		return errors.New("封面目标地址不得包含认证信息")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("封面目标缺少主机名")
	}
	if strings.Contains(host, "%") {
		return errors.New("封面目标主机名不合法")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if isPrivateAddr(addr) {
			return errors.New("封面目标地址为非公网 IP，已拒绝经代理访问")
		}
		return nil
	}
	trimmed := strings.TrimRight(host, ".")
	if trimmed == "" ||
		trimmed == "localhost" || strings.HasSuffix(trimmed, ".localhost") ||
		trimmed == "local" || strings.HasSuffix(trimmed, ".local") {
		return errors.New("封面目标为本地主机名，已拒绝经代理访问")
	}
	if isNumericHost(trimmed) {
		return errors.New("封面目标为非规范数字 IP，已拒绝经代理访问")
	}
	if !strings.Contains(trimmed, ".") {
		return errors.New("封面目标为单标签内部主机名，已拒绝经代理访问")
	}
	return nil
}

func isNumericHost(host string) bool {
	if host == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !isNumericLabel(part) {
			return false
		}
	}
	return true
}

func isNumericLabel(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		if len(s) == 2 {
			return false
		}
		for i := 2; i < len(s); i++ {
			b := s[i]
			if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// routingTransport 对每一跳 HTTP 请求（含 http.Client 自动跟随的每一次重定向）独立路由：
//   - 无代理或命中绕过列表 → 强制走 direct（Proxy: nil + guardedDial），绝不裸连内网；
//   - 命中代理 → 先对本跳目标执行 validateProxyTarget，再走锁定到该 proxyURL 的 proxyTransport，
//     并在返回前彻底脱敏代理凭据错误。
type routingTransport struct {
	proxyFunc      func(*http.Request) (*url.URL, error)
	direct         *http.Transport
	validateTarget func(*url.URL) error
	tlsConfig      *tls.Config

	mu          sync.Mutex
	proxyKey    string
	proxyClient *http.Transport
}

func newRoutingTransport(directDial func(context.Context, string, string) (net.Conn, error)) *routingTransport {
	return &routingTransport{
		proxyFunc: netproxy.ProxyForRequest,
		direct: &http.Transport{
			Proxy:                 nil,
			DialContext:           directDial,
			ForceAttemptHTTP2:     false,
			TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
		},
		validateTarget: validateProxyTarget,
	}
}

func (t *routingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyFn := t.proxyFunc
	if proxyFn == nil {
		return t.direct.RoundTrip(req)
	}
	proxyURL, err := proxyFn(req)
	if err != nil {
		return nil, netproxy.SanitizeError(err, nil)
	}
	if proxyURL == nil {
		return t.direct.RoundTrip(req)
	}

	validate := t.validateTarget
	if validate == nil {
		validate = validateProxyTarget
	}
	if err := validate(req.URL); err != nil {
		return nil, err
	}

	pt := t.proxyTransportFor(proxyURL)
	resp, err := pt.RoundTrip(req)
	if err != nil {
		return nil, netproxy.SanitizeError(err, proxyURL)
	}
	return resp, nil
}

func (t *routingTransport) proxyTransportFor(proxyURL *url.URL) *http.Transport {
	key := proxyURL.String()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.proxyClient != nil && t.proxyKey == key {
		return t.proxyClient
	}
	if t.proxyClient != nil {
		t.proxyClient.CloseIdleConnections()
	}
	fixed := *proxyURL
	tr := &http.Transport{
		// 固定返回本次解析到的代理，绝不返回 nil 退回无 guardedDial 的直连。
		Proxy: func(*http.Request) (*url.URL, error) {
			u := fixed
			return &u, nil
		},
		// 允许连接本机回环代理服务器（如 127.0.0.1:7897），仅保留超时配置。
		DialContext: (&net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		TLSClientConfig:       t.tlsConfig,
	}
	t.proxyKey = key
	t.proxyClient = tr
	return tr
}

// CloseIdleConnections 关闭直连与当前代理 Transport 的空闲连接。
func (t *routingTransport) CloseIdleConnections() {
	if t == nil {
		return
	}
	if t.direct != nil {
		t.direct.CloseIdleConnections()
	}
	t.mu.Lock()
	pc := t.proxyClient
	t.mu.Unlock()
	if pc != nil {
		pc.CloseIdleConnections()
	}
}
