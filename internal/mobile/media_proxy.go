package mobile

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/netproxy"
)

const (
	streamDialTimeout   = 15 * time.Second
	streamHeaderTimeout = 30 * time.Second
	maxStreamRedirects  = 10
)

var (
	streamCgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

	// remoteStreamDialContext is overridden in unit tests to connect simulated
	// remote hostnames to local httptest servers while still exercising URL &
	// redirect validation.
	remoteStreamDialContext = guardedStreamDial

	// streamProxyFunc is overridden in unit tests when verifying loopback bypass
	// or remote proxy routing without mutating process environment variables.
	streamProxyFunc = netproxy.ProxyForRequest
)

// hopByHopHeaders lists headers that must never be forwarded between HTTP hops.
var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func (c *Core) proxyActiveStream(w http.ResponseWriter, r *http.Request, stream activeStream) {
	targetURL, err := validateBasicStreamURL(stream.url)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadGateway, "无效的媒体流地址")
		return
	}

	isOwnLoopback := c.isOwnTorrentStream(stream, targetURL)
	if !isOwnLoopback {
		if err := validateRemoteStreamURL(targetURL); err != nil {
			httpserver.WriteError(w, http.StatusBadGateway, "媒体流地址被安全策略拒绝")
			return
		}
	}

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), nil)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadGateway, "构造上游媒体流请求失败")
		return
	}

	applyUpstreamStreamHeaders(outReq, stream.headers, r.Header)

	client := c.streamClient(stream, isOwnLoopback)
	resp, err := client.Do(outReq)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		httpserver.WriteError(w, http.StatusBadGateway, "上游媒体流请求失败")
		return
	}
	defer resp.Body.Close()

	copyStreamResponseHeaders(w.Header(), resp.Header, stream.item.FileName)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(resp.StatusCode)
	_ = http.NewResponseController(w).Flush()

	if r.Method == http.MethodHead {
		return
	}
	copyStreamWithFlush(w, resp.Body)
}

func copyStreamWithFlush(w http.ResponseWriter, src io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func (c *Core) streamClient(stream activeStream, ownLoopback bool) *http.Client {
	if ownLoopback {
		rt := c.loopbackStreamRT
		if rt == nil {
			rt = newLoopbackStreamTransport()
		}
		return &http.Client{
			Transport: rt,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= maxStreamRedirects {
					return errors.New("too many redirects")
				}
				u, err := validateBasicStreamURL(req.URL.String())
				if err != nil || !c.isOwnTorrentStream(stream, u) {
					return errors.New("loopback stream redirect blocked")
				}
				return nil
			},
		}
	}

	rt := c.remoteStreamRT
	if rt == nil {
		rt = newRemoteStreamTransport()
	}
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxStreamRedirects {
				return errors.New("too many redirects")
			}
			if err := validateRemoteStreamURL(req.URL); err != nil {
				return err
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				for key := range stream.headers {
					req.Header.Del(key)
				}
			}
			return nil
		},
	}
}

func streamIsRemote(stream activeStream) bool {
	return stream.redacted || strings.HasPrefix(stream.fileID, "remote|")
}

func (c *Core) isOwnTorrentStream(stream activeStream, u *url.URL) bool {
	if u == nil || streamIsRemote(stream) || !isLoopbackStreamURL(u) {
		return false
	}
	rawBase := strings.TrimRight(c.streamBase(), "/")
	if rawBase == "" {
		return false
	}
	baseURL, err := url.Parse(rawBase)
	if err != nil || baseURL.Host == "" || baseURL.Scheme == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, baseURL.Scheme) || !strings.EqualFold(u.Host, baseURL.Host) {
		return false
	}
	cleanPath := path.Clean(u.Path)
	basePath := strings.TrimRight(baseURL.Path, "/")
	return basePath != "" && strings.HasPrefix(cleanPath, basePath+"/")
}

func applyUpstreamStreamHeaders(outReq *http.Request, streamHeaders map[string]string, clientHeaders http.Header) {
	for name, val := range streamHeaders {
		canon := http.CanonicalHeaderKey(strings.TrimSpace(name))
		if canon == "" || hopByHopHeaders[canon] || canon == "Host" || canon == "Content-Length" {
			continue
		}
		if strings.ContainsAny(val, "\r\n") {
			continue
		}
		outReq.Header.Set(canon, val)
	}
	// Forward only safe byte-range negotiation headers from the mobile player;
	// never forward X-Nagare-Token or arbitrary client headers upstream.
	if rng := clientHeaders.Get("Range"); rng != "" {
		outReq.Header.Set("Range", rng)
	}
	if ifRng := clientHeaders.Get("If-Range"); ifRng != "" {
		outReq.Header.Set("If-Range", ifRng)
	}
}

func copyStreamResponseHeaders(dst, src http.Header, fallbackName string) {
	for _, key := range []string{
		"Content-Type",
		"Content-Length",
		"Content-Range",
		"Accept-Ranges",
		"ETag",
		"Last-Modified",
	} {
		if vals := src.Values(key); len(vals) > 0 {
			for _, v := range vals {
				dst.Add(key, v)
			}
		}
	}
	if dst.Get("Content-Type") == "" {
		if ct, known := mobileMediaContentTypes[strings.ToLower(filepath.Ext(fallbackName))]; known {
			dst.Set("Content-Type", ct)
		} else {
			dst.Set("Content-Type", "application/octet-stream")
		}
	}
}

func newLoopbackStreamTransport() *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   streamDialTimeout,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: streamHeaderTimeout,
	}
}

type remoteStreamTransport struct {
	direct *http.Transport

	mu          sync.Mutex
	proxyKey    string
	proxyClient *http.Transport
}

func newRemoteStreamTransport() *remoteStreamTransport {
	return &remoteStreamTransport{
		direct: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return remoteStreamDialContext(ctx, network, addr)
			},
			DisableCompression:    true,
			ForceAttemptHTTP2:     false,
			TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: streamHeaderTimeout,
		},
	}
}

func (t *remoteStreamTransport) CloseIdleConnections() {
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

func (t *remoteStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := validateRemoteStreamURL(req.URL); err != nil {
		return nil, err
	}
	proxyFn := streamProxyFunc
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
	pt := t.proxyTransportFor(proxyURL)
	resp, err := pt.RoundTrip(req)
	if err != nil {
		return nil, netproxy.SanitizeError(err, proxyURL)
	}
	return resp, nil
}

func (t *remoteStreamTransport) proxyTransportFor(proxyURL *url.URL) *http.Transport {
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
		Proxy: func(*http.Request) (*url.URL, error) {
			u := fixed
			return &u, nil
		},
		DialContext: (&net.Dialer{
			Timeout:   streamDialTimeout,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: streamHeaderTimeout,
	}
	t.proxyKey = key
	t.proxyClient = tr
	return tr
}

func validateBasicStreamURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return nil, errors.New("invalid stream URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported stream scheme %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("stream URL must not contain userinfo")
	}
	host := strings.TrimSpace(u.Hostname())
	if u.Host == "" || host == "" || strings.Contains(host, "%") {
		return nil, errors.New("stream URL missing valid host")
	}
	u.Scheme = scheme
	return u, nil
}

func isLoopbackStreamURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

// validateRemoteStreamURL rejects non-http(s), userinfo, private/loopback/link-local/CGNAT IPs,
// local hostnames, numeric obfuscated hosts, and single-label internal hostnames.
func validateRemoteStreamURL(u *url.URL) error {
	if u == nil {
		return errors.New("empty stream URL")
	}
	parsed, err := validateBasicStreamURL(u.String())
	if err != nil {
		return err
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if addr, err := netip.ParseAddr(host); err == nil {
		if isPrivateStreamAddr(addr) {
			return errors.New("private or loopback IP address is blocked")
		}
		return nil
	}
	trimmed := strings.TrimRight(host, ".")
	if trimmed == "" ||
		trimmed == "localhost" || strings.HasSuffix(trimmed, ".localhost") ||
		trimmed == "local" || strings.HasSuffix(trimmed, ".local") {
		return errors.New("local hostname is blocked")
	}
	if isNumericStreamHost(trimmed) {
		return errors.New("numeric obfuscated host is blocked")
	}
	if !strings.Contains(trimmed, ".") {
		return errors.New("single-label internal hostname is blocked")
	}
	return nil
}

func isPrivateStreamAddr(addr netip.Addr) bool {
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
		if streamCgnatPrefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isNumericStreamHost(host string) bool {
	if host == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !isNumericStreamLabel(part) {
			return false
		}
	}
	return true
}

func isNumericStreamLabel(s string) bool {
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

func guardedStreamDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{
		Timeout:   streamDialTimeout,
		KeepAlive: 15 * time.Second,
	}
	var lastErr error
	for _, ip := range ips {
		ipAddr, ok := netip.AddrFromSlice(ip.IP)
		if !ok || isPrivateStreamAddr(ipAddr) {
			continue
		}
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ipAddr.Unmap().String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("stream host %s has no public IP address", host)
}
