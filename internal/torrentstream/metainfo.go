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
	maxTrackerURLLength     = 2048
	maxMagnetURILength      = 64 << 10
)

func fetchTorrentMetaInfo(ctx context.Context, rawURL string) (*metainfo.MetaInfo, error) {
	meta, _, err := fetchTorrentMetaInfoAndBytesWithProxy(ctx, rawURL, netproxy.ProxyForRequest)
	return meta, err
}

func fetchTorrentMetaInfoWithProxy(ctx context.Context, rawURL string, proxyFunc func(*http.Request) (*url.URL, error)) (*metainfo.MetaInfo, error) {
	meta, _, err := fetchTorrentMetaInfoAndBytesWithProxy(ctx, rawURL, proxyFunc)
	return meta, err
}

// FetchPublicTorrentBytes downloads a public (non-private) .torrent file using the
// SSRF/proxy/redirect/size-guarded client, merges deduplicated extraTrackers into
// announce-list without altering the info dictionary, and returns lowercase hex
// infohash, serialized .torrent bytes, and the display name.
func FetchPublicTorrentBytes(ctx context.Context, rawURL string, extraTrackers []string) (infoHash string, rawBytes []byte, name string, err error) {
	return fetchPublicTorrentBytesWithProxy(ctx, rawURL, netproxy.ProxyForRequest, extraTrackers)
}

func fetchPublicTorrentBytesWithProxy(ctx context.Context, rawURL string, proxyFunc func(*http.Request) (*url.URL, error), extraTrackers []string) (infoHash string, rawBytes []byte, name string, err error) {
	fetched, data, err := fetchTorrentMetaInfoAndBytesWithProxy(ctx, rawURL, proxyFunc)
	if err != nil {
		return "", nil, "", err
	}
	info, err := fetched.UnmarshalInfo()
	if err != nil {
		return "", nil, "", errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
			"种子文件内容无效", "换一条资源后重试", err)
	}
	if info.PieceLength <= 0 {
		return "", nil, "", errs.New(errs.CategoryInput, "torrentstream.metainfo",
			"种子文件内容无效", "换一条资源后重试")
	}
	if isPrivate(&info) {
		return "", nil, "", errPrivateDownload()
	}
	mergedBytes, err := mergeTorrentExtraTrackers(fetched, data, extraTrackers)
	if err != nil {
		return "", nil, "", errs.Wrap(errs.CategoryInternal, "torrentstream.metainfo",
			"种子文件编码失败", "换一条资源后重试", err)
	}
	return strings.ToLower(fetched.HashInfoBytes().HexString()), mergedBytes, strings.TrimSpace(info.BestName()), nil
}

func isSafePublicAnnounceURL(raw string) bool {
	addr := strings.TrimSpace(raw)
	if addr == "" || len(addr) > maxTrackerURLLength || !hasSupportedScheme(addr) {
		return false
	}
	for i := 0; i < len(addr); i++ {
		if addr[i] < 0x20 || addr[i] == 0x7f {
			return false
		}
	}
	parsed, err := url.Parse(addr)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	host := strings.ToLower(strings.TrimRight(parsed.Hostname(), "."))
	if host == "" || strings.Contains(host, "%") {
		return false
	}
	if host == "localhost" || host == "local" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !unsafeTorrentAddress(ip)
	}
	return strings.Contains(host, ".") && !isNumericLikeHost(host)
}

func mergeTorrentExtraTrackers(meta *metainfo.MetaInfo, origBytes []byte, extraTrackers []string) ([]byte, error) {
	if meta == nil {
		return origBytes, nil
	}
	hasEffectiveAnnounceList := false
	for _, tier := range meta.AnnounceList {
		for _, tr := range tier {
			if strings.TrimSpace(tr) != "" {
				hasEffectiveAnnounceList = true
				break
			}
		}
		if hasEffectiveAnnounceList {
			break
		}
	}

	seen := make(map[string]struct{}, len(extraTrackers)+4)
	var baseList [][]string
	baseAnnounce := strings.TrimSpace(meta.Announce)
	modified := len(meta.UrlList) > 0 || len(meta.Nodes) > 0

	if hasEffectiveAnnounceList {
		for _, tier := range meta.AnnounceList {
			cleaned := make([]string, 0, len(tier))
			for _, raw := range tier {
				tr := strings.TrimSpace(raw)
				if tr == "" {
					modified = true
					continue
				}
				if !isSafePublicAnnounceURL(tr) {
					modified = true
					continue
				}
				if _, dup := seen[tr]; dup {
					continue
				}
				seen[tr] = struct{}{}
				cleaned = append(cleaned, tr)
			}
			if len(cleaned) > 0 {
				baseList = append(baseList, cleaned)
			} else if len(tier) > 0 {
				modified = true
			}
		}
		if !isSafePublicAnnounceURL(baseAnnounce) && baseAnnounce != "" {
			baseAnnounce = ""
			modified = true
		}
	} else {
		if baseAnnounce != "" {
			if isSafePublicAnnounceURL(baseAnnounce) {
				seen[baseAnnounce] = struct{}{}
				baseList = append(baseList, []string{baseAnnounce})
			} else {
				baseAnnounce = ""
				modified = true
			}
		}
		if len(meta.AnnounceList) > 0 {
			// Original announce-list had only empty/whitespace entries; strip them so announce isn't shadowed.
			modified = true
		}
	}

	kept, _ := NormalizeTrackers(extraTrackers)
	var toAdd []string
	for _, tr := range kept {
		if !isSafePublicAnnounceURL(tr) {
			continue
		}
		if _, dup := seen[tr]; dup {
			continue
		}
		seen[tr] = struct{}{}
		toAdd = append(toAdd, tr)
	}
	if len(toAdd) > 0 {
		modified = true
	}
	if !modified {
		return origBytes, nil
	}

	// Shallow copy so the caller's MetaInfo and InfoBytes (infohash source) stay untouched.
	encode := func(list [][]string) ([]byte, error) {
		merged := *meta
		merged.Announce = baseAnnounce
		if len(list) > 0 {
			merged.AnnounceList = list
		} else {
			merged.AnnounceList = nil
		}
		merged.UrlList = nil
		merged.Nodes = nil
		var buf bytes.Buffer
		if err := merged.Write(&buf); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	fullList := make([][]string, 0, len(baseList)+len(toAdd))
	for _, tier := range baseList {
		fullList = append(fullList, append([]string(nil), tier...))
	}
	for _, tr := range toAdd {
		fullList = append(fullList, []string{tr})
	}
	encoded, err := encode(fullList)
	if err != nil {
		return nil, err
	}
	if len(encoded) <= maximumTorrentBytes {
		return encoded, nil
	}
	if len(toAdd) > 0 {
		// Fall back to sanitized base trackers without extras so we stay within maximumTorrentBytes.
		fallback, err := encode(baseList)
		if err != nil {
			return nil, err
		}
		if len(fallback) <= maximumTorrentBytes {
			return fallback, nil
		}
	}
	return origBytes, nil
}

// AppendTrackersToMagnet appends deduplicated, normalized public extra trackers
// to a canonical magnet:? URI without reordering or removing existing parameters.
// Inputs that already exceed maxMagnetURILength or fail query parsing are returned unchanged.
func AppendTrackersToMagnet(magnet string, extraTrackers []string) string {
	if len(extraTrackers) == 0 {
		return magnet
	}
	trimmed := strings.TrimSpace(magnet)
	if len(trimmed) > maxMagnetURILength || !strings.HasPrefix(strings.ToLower(trimmed), "magnet:?") {
		return magnet
	}
	kept, _ := NormalizeTrackers(extraTrackers)
	if len(kept) == 0 {
		return magnet
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return magnet
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return magnet
	}
	seen := make(map[string]struct{}, len(query["tr"])+len(kept))
	for _, tr := range query["tr"] {
		if t := strings.TrimSpace(tr); t != "" {
			seen[t] = struct{}{}
		}
	}
	var b strings.Builder
	b.Grow(len(trimmed) + 128)
	b.WriteString(trimmed)
	changed := false
	for _, tr := range kept {
		if !isSafePublicAnnounceURL(tr) {
			continue
		}
		if _, dup := seen[tr]; dup {
			continue
		}
		sep := "&tr="
		if !changed && (strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "&")) {
			sep = "tr="
		}
		addition := sep + url.QueryEscape(tr)
		if b.Len()+len(addition) > maxMagnetURILength {
			break
		}
		seen[tr] = struct{}{}
		b.WriteString(addition)
		changed = true
	}
	if !changed {
		return magnet
	}
	return b.String()
}

func fetchTorrentMetaInfoAndBytesWithProxy(ctx context.Context, rawURL string, proxyFunc func(*http.Request) (*url.URL, error)) (*metainfo.MetaInfo, []byte, error) {
	if err := validateTorrentURL(rawURL); err != nil {
		return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.torrent-url",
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
	return fetchTorrentMetaInfoAndBytesWithClient(ctx, rawURL, client)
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
	meta, _, err := fetchTorrentMetaInfoAndBytesWithClient(ctx, rawURL, client)
	return meta, err
}

func fetchTorrentMetaInfoAndBytesWithClient(ctx context.Context, rawURL string, client *http.Client) (*metainfo.MetaInfo, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.torrent-url",
			"种子文件地址无效", "换一条资源后重试", err)
	}
	request.Header.Set("Accept", "application/x-bittorrent, application/octet-stream;q=0.9")
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, errs.Wrap(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			"无法下载种子文件", "换一条资源或稍后重试", netproxy.SanitizeError(err, nil))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil, errs.New(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			fmt.Sprintf("种子文件下载失败（HTTP %d）", response.StatusCode), "换一条资源或稍后重试")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumTorrentBytes+1))
	if err != nil {
		return nil, nil, errs.Wrap(errs.CategoryNetwork, "torrentstream.torrent-fetch",
			"种子文件读取失败", "换一条资源或稍后重试", err)
	}
	if len(data) == 0 || len(data) > maximumTorrentBytes {
		return nil, nil, errs.New(errs.CategoryInput, "torrentstream.torrent-fetch",
			"种子文件为空或超过 4 MiB 上限", "换一条资源后重试")
	}
	metadata, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
			"种子文件内容无效", "换一条资源后重试", err)
	}
	return metadata, data, nil
}

func validateTorrentURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("torrent URL could not be parsed")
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
