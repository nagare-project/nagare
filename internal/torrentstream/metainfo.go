package torrentstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/netproxy"
)

const (
	maximumTorrentBytes     = 4 << 20
	torrentFetchTimeout     = 20 * time.Second
	maximumTorrentRedirects = 3
)

func fetchTorrentMetaInfo(ctx context.Context, rawURL string) (*metainfo.MetaInfo, error) {
	return fetchTorrentMetaInfoWithProxy(ctx, rawURL, netproxy.ProxyForRequest)
}

func fetchTorrentMetaInfoWithProxy(ctx context.Context, rawURL string, proxyFunc func(*http.Request) (*url.URL, error)) (*metainfo.MetaInfo, error) {
	if err := validateTorrentURL(rawURL); err != nil {
		return nil, errs.Wrap(errs.CategoryInput, "torrentstream.torrent-url",
			"种子文件地址无效", "换一条资源后重试", err)
	}
	if proxyFunc == nil {
		proxyFunc = netproxy.ProxyForRequest
	}
	direct := &http.Transport{Proxy: nil, DialContext: guardedTorrentDial}
	defer direct.CloseIdleConnections()
	rt := &perHopTorrentTransport{
		direct:          direct,
		proxyFunc:       proxyFunc,
		proxyTransports: map[string]*http.Transport{},
	}
	defer rt.CloseIdleConnections()

	client := &http.Client{
		Timeout:   torrentFetchTimeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maximumTorrentRedirects {
				return fmt.Errorf("种子文件重定向超过 %d 跳", maximumTorrentRedirects)
			}
			return validateTorrentURL(req.URL.String())
		},
	}
	return fetchTorrentMetaInfoWithClient(ctx, rawURL, client)
}

type perHopTorrentTransport struct {
	direct    *http.Transport
	proxyFunc func(*http.Request) (*url.URL, error)

	mu              sync.Mutex
	proxyTransports map[string]*http.Transport
}

func (t *perHopTorrentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyURL, err := t.proxyFunc(req)
	if err != nil {
		return nil, netproxy.SanitizeError(err, nil)
	}
	if proxyURL == nil {
		resp, err := t.direct.RoundTrip(req)
		if err != nil {
			return nil, netproxy.SanitizeError(err, nil)
		}
		return resp, nil
	}
	resp, err := t.transportForProxy(proxyURL).RoundTrip(req)
	if err != nil {
		return nil, netproxy.SanitizeError(err, proxyURL)
	}
	return resp, nil
}

func (t *perHopTorrentTransport) transportForProxy(proxyURL *url.URL) *http.Transport {
	key := proxyURL.String()
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.proxyTransports[key]; ok {
		return existing
	}
	cloned := *proxyURL
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.Proxy = http.ProxyURL(&cloned)
	t.proxyTransports[key] = tr
	return tr
}

func (t *perHopTorrentTransport) CloseIdleConnections() {
	t.mu.Lock()
	transports := make([]*http.Transport, 0, len(t.proxyTransports))
	for _, tr := range t.proxyTransports {
		transports = append(transports, tr)
	}
	t.mu.Unlock()
	for _, tr := range transports {
		tr.CloseIdleConnections()
	}
}

func fetchTorrentMetaInfoWithClient(ctx context.Context, rawURL string, client *http.Client) (*metainfo.MetaInfo, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errs.Wrap(errs.CategoryInput, "torrentstream.torrent-url",
			"种子文件地址无效", "换一条资源后重试", err)
	}
	request.Header.Set("Accept", "application/x-bittorrent, application/octet-stream;q=0.9")
	response, err := client.Do(request)
	if err != nil {
		return nil, errs.Wrap(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			"无法下载种子文件", "换一条资源或稍后重试", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errs.New(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			fmt.Sprintf("种子文件下载失败（HTTP %d）", response.StatusCode), "换一条资源或稍后重试")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumTorrentBytes+1))
	if err != nil {
		return nil, errs.Wrap(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			"种子文件读取失败", "换一条资源或稍后重试", err)
	}
	if len(data) == 0 || len(data) > maximumTorrentBytes {
		return nil, errs.New(errs.CategoryInput, "torrentstream.torrent-fetch",
			"种子文件为空或超过 4 MiB 上限", "换一条资源后重试")
	}
	metadata, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
			"种子文件内容无效", "换一条资源后重试", err)
	}
	return metadata, nil
}

func validateTorrentURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return errors.New("torrent URL must be an HTTP(S) URL without credentials")
	}
	host := strings.ToLower(strings.TrimRight(parsed.Hostname(), "."))
	if host == "" || strings.Contains(host, "%") {
		return errors.New("torrent URL has an invalid host")
	}
	if host == "localhost" || host == "local" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return errors.New("torrent URL cannot target a local host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if unsafeTorrentAddress(ip) {
			return errors.New("torrent URL cannot target a non-public IP")
		}
		return nil
	}
	// 拒绝单标签主机名（如 metadata / intranet）与非规范数字 IP（如 2130706433 / 0x7f000001 / 127.1）
	if !strings.Contains(host, ".") || isNumericLikeHost(host) {
		return errors.New("torrent URL has a non-public or malformed host")
	}
	return nil
}

func isNumericLikeHost(host string) bool {
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return true
		}
		if strings.HasPrefix(label, "0x") {
			rest := label[2:]
			if rest == "" {
				return false
			}
			for i := 0; i < len(rest); i++ {
				c := rest[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					return false
				}
			}
			continue
		}
		for i := 0; i < len(label); i++ {
			if label[i] < '0' || label[i] > '9' {
				return false
			}
		}
	}
	return true
}

func guardedTorrentDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	for _, address := range addresses {
		if unsafeTorrentAddress(address.IP) {
			continue
		}
		connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
		if dialErr == nil {
			return connection, nil
		}
	}
	return nil, fmt.Errorf("种子文件主机 %s 没有可用的公网地址", host)
}

func unsafeTorrentAddress(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	value := ip.To4()
	if value == nil {
		return false
	}
	return value[0] == 0 || value[0] >= 240 || (value[0] == 100 && value[1]&0xc0 == 0x40)
}
