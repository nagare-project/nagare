package torrentstream

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/iplist"
	pp "github.com/anacrolix/torrent/peer_protocol"

	"github.com/nagare-project/nagare/internal/netproxy"
)

const (
	defaultBlocklistTTL        = 90 * time.Minute
	defaultBlocklistMaxEntries = 10_000
	blocklistGCInterval        = 10 * time.Minute

	peerCloseQueueCap    = 64
	maxRuleResponseBytes = 1 << 20
	maxRemoteFilterRules = 200
	maxRulePatternLen    = 256
	maxPeerIDPrefixLen   = 20
	maxFilterURLLen      = 2048
	maxFilterRedirects   = 3
	ruleCacheTTL         = 24 * time.Hour
	ruleFetchTimeout     = 15 * time.Second
	ruleCacheFileName    = "rules.json"
)

type blocklistItem struct {
	ip        netip.Addr
	reason    string
	addedAt   time.Time
	expiresAt time.Time
}

// TTLIPBlocklist is a thread-safe, bounded, expiring iplist.Ranger.
// IPv4-mapped IPv6 addresses are normalized via netip.Addr.Unmap.
type TTLIPBlocklist struct {
	ttl        time.Duration
	maxEntries int
	now        func() time.Time

	mu      sync.RWMutex
	entries map[netip.Addr]*list.Element
	order   *list.List

	gcDone chan struct{}
}

// NewTTLIPBlocklist constructs a blocklist whose background GC runs until ctx is canceled.
func NewTTLIPBlocklist(ctx context.Context, ttl time.Duration, maxEntries int) *TTLIPBlocklist {
	if ttl <= 0 {
		ttl = defaultBlocklistTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultBlocklistMaxEntries
	}
	b := &TTLIPBlocklist{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        time.Now,
		entries:    make(map[netip.Addr]*list.Element),
		order:      list.New(),
		gcDone:     make(chan struct{}),
	}
	if ctx != nil {
		go b.runGC(ctx)
	} else {
		close(b.gcDone)
	}
	return b
}

func (b *TTLIPBlocklist) runGC(ctx context.Context) {
	defer close(b.gcDone)
	ticker := time.NewTicker(blocklistGCInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.Prune()
		}
	}
}

func normalizeBlockIP(ip net.IP) (netip.Addr, bool) {
	if len(ip) == 0 {
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() {
		return netip.Addr{}, false
	}
	return addr, true
}

// Block records ip in the blocklist for TTL, evicting expired entries first and
// oldest entries if the capacity limit is reached.
func (b *TTLIPBlocklist) Block(ip net.IP, reason string) bool {
	addr, ok := normalizeBlockIP(ip)
	if !ok {
		return false
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	expiresAt := now.Add(b.ttl)
	if elem, exists := b.entries[addr]; exists {
		item := elem.Value.(*blocklistItem)
		item.reason = reason
		item.addedAt = now
		item.expiresAt = expiresAt
		b.order.MoveToBack(elem)
		return true
	}

	if len(b.entries) >= b.maxEntries {
		b.pruneLocked(now)
	}
	for len(b.entries) >= b.maxEntries {
		front := b.order.Front()
		if front == nil {
			break
		}
		item := front.Value.(*blocklistItem)
		b.order.Remove(front)
		delete(b.entries, item.ip)
	}

	item := &blocklistItem{
		ip:        addr,
		reason:    reason,
		addedAt:   now,
		expiresAt: expiresAt,
	}
	b.entries[addr] = b.order.PushBack(item)
	return true
}

// Lookup implements iplist.Ranger.
func (b *TTLIPBlocklist) Lookup(ip net.IP) (iplist.Range, bool) {
	if b == nil {
		return iplist.Range{}, false
	}
	addr, ok := normalizeBlockIP(ip)
	if !ok {
		return iplist.Range{}, false
	}
	b.mu.RLock()
	elem, exists := b.entries[addr]
	if !exists {
		b.mu.RUnlock()
		return iplist.Range{}, false
	}
	item := elem.Value.(*blocklistItem)
	now := b.now()
	expired := !now.Before(item.expiresAt)
	reason := item.reason
	b.mu.RUnlock()

	if expired {
		return iplist.Range{}, false
	}
	raw := addr.AsSlice()
	return iplist.Range{First: raw, Last: raw, Description: reason}, true
}

// NumRanges implements iplist.Ranger.
func (b *TTLIPBlocklist) NumRanges() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	now := b.now()
	count := 0
	for _, elem := range b.entries {
		if now.Before(elem.Value.(*blocklistItem).expiresAt) {
			count++
		}
	}
	return count
}

// Prune removes expired entries and returns the count evicted.
func (b *TTLIPBlocklist) Prune() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pruneLocked(b.now())
}

func (b *TTLIPBlocklist) pruneLocked(now time.Time) int {
	removed := 0
	for elem := b.order.Front(); elem != nil; {
		next := elem.Next()
		item := elem.Value.(*blocklistItem)
		if !now.Before(item.expiresAt) {
			b.order.Remove(elem)
			delete(b.entries, item.ip)
			removed++
		}
		elem = next
	}
	return removed
}

var (
	defaultBlockedPeerIDPrefixes = []string{
		"-XL",
		"-SD",
		"-XF",
		"-QD",
		"-BN",
		"-DL",
		"-GT0002-",
	}
	defaultBlockedClientNameRegexes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(xunlei|thunder|qqdownload|xuanfeng|baidu|bitspirit|^-?gt0002)`),
	}
)

type compiledFilterRules struct {
	prefixes []string
	regexes  []*regexp.Regexp
}

type cachedFilterRules struct {
	URL       string    `json:"url"`
	FetchedAt time.Time `json:"fetchedAt"`
	Lines     []string  `json:"lines"`
}

// PeerFilter inspects incoming peers against built-in and optional remote
// rules, records matched IPs into TTLIPBlocklist, and closes matched peers
// asynchronously via a bounded worker to avoid holding Client locks.
type PeerFilter struct {
	ctx       context.Context
	cancel    context.CancelFunc
	blocklist *TTLIPBlocklist
	cacheDir  string
	now       func() time.Time

	httpClient *http.Client
	closePeer  func(*torrent.PeerConn)

	closeCh     chan *torrent.PeerConn
	closeWorker sync.WaitGroup

	mu       sync.RWMutex
	closed   bool
	ruleURL  string
	fetching bool
	remote   compiledFilterRules
	fetchWg  sync.WaitGroup
}

// NewPeerFilter creates a PeerFilter bound to ctx. Callers should pass a
// cancelable root ctx so the close worker and any in-flight rule fetches exit
// cleanly on shutdown.
func NewPeerFilter(ctx context.Context, blocklist *TTLIPBlocklist, cacheDir string) *PeerFilter {
	if ctx == nil {
		ctx = context.Background()
	}
	childCtx, cancel := context.WithCancel(ctx)
	f := &PeerFilter{
		ctx:       childCtx,
		cancel:    cancel,
		blocklist: blocklist,
		cacheDir:  strings.TrimSpace(cacheDir),
		now:       time.Now,
		closePeer: func(pc *torrent.PeerConn) {
			if pc != nil && pc.Torrent() != nil {
				_ = pc.Close()
			}
		},
		closeCh: make(chan *torrent.PeerConn, peerCloseQueueCap),
	}
	f.closeWorker.Add(1)
	go f.runCloseWorker()
	return f
}

func (f *PeerFilter) runCloseWorker() {
	defer f.closeWorker.Done()
	for {
		select {
		case <-f.ctx.Done():
			return
		case pc := <-f.closeCh:
			if pc != nil && f.closePeer != nil {
				f.closePeer(pc)
			}
		}
	}
}

// Close marks the filter closed, cancels any background worker and rule fetch,
// and waits for them to exit. Safe to call concurrently with SetRuleURL.
func (f *PeerFilter) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	if f.cancel != nil {
		f.cancel()
	}
	f.Wait()
}

// Wait blocks until the bounded close worker and any background rule fetches exit
// after ctx cancellation or Close.
func (f *PeerFilter) Wait() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.closeWorker.Wait()
	f.fetchWg.Wait()
}

func (f *PeerFilter) enqueueClose(pc *torrent.PeerConn) {
	if pc == nil {
		return
	}
	select {
	case <-f.ctx.Done():
	case f.closeCh <- pc:
	default:
	}
}

// install chains PeerFilter onto tc.Callbacks without overwriting existing
// hooks (such as requestPacer's ReadExtendedHandshake).
func (f *PeerFilter) install(tc *torrent.ClientConfig) {
	if f == nil || tc == nil {
		return
	}
	cb := &tc.Callbacks
	prevCompleted := cb.CompletedHandshake
	cb.CompletedHandshake = func(pc *torrent.PeerConn, ih torrent.InfoHash) {
		if prevCompleted != nil {
			prevCompleted(pc, ih)
		}
		f.onCompletedHandshake(pc, ih)
	}

	cb.PeerConnAdded = append(cb.PeerConnAdded, f.onPeerConnAdded)

	prevExtended := cb.ReadExtendedHandshake
	cb.ReadExtendedHandshake = func(pc *torrent.PeerConn, msg *pp.ExtendedHandshakeMessage) {
		if prevExtended != nil {
			prevExtended(pc, msg)
		}
		f.onExtendedHandshake(pc, msg)
	}
}

func (f *PeerFilter) onCompletedHandshake(pc *torrent.PeerConn, _ torrent.InfoHash) {
	if pc == nil {
		return
	}
	if reason, blocked := f.matchPeer(pc.PeerID[:], ""); blocked {
		if f.blocklist != nil {
			if ip := peerIP(pc.RemoteAddr); ip != nil {
				f.blocklist.Block(ip, reason)
			}
		}
		// pc.Close() requires pc.Torrent() != nil; if CompletedHandshake fires before
		// anacrolix attaches pc to a Torrent, onPeerConnAdded closes it right after.
		if pc.Torrent() != nil {
			f.enqueueClose(pc)
		}
	}
}

func (f *PeerFilter) onPeerConnAdded(pc *torrent.PeerConn) {
	if pc == nil {
		return
	}
	if reason, blocked := f.matchPeer(pc.PeerID[:], ""); blocked {
		f.blockAndClose(pc, reason)
	}
}

func (f *PeerFilter) onExtendedHandshake(pc *torrent.PeerConn, msg *pp.ExtendedHandshakeMessage) {
	if pc == nil {
		return
	}
	clientName := ""
	if msg != nil {
		clientName = msg.V
	}
	if reason, blocked := f.matchPeer(pc.PeerID[:], clientName); blocked {
		f.blockAndClose(pc, reason)
	}
}

func (f *PeerFilter) blockAndClose(pc *torrent.PeerConn, reason string) {
	if f.blocklist != nil {
		if ip := peerIP(pc.RemoteAddr); ip != nil {
			f.blocklist.Block(ip, reason)
		}
	}
	f.enqueueClose(pc)
}

func (f *PeerFilter) matchPeer(peerID []byte, clientName string) (string, bool) {
	idStr := string(peerID)
	for _, prefix := range defaultBlockedPeerIDPrefixes {
		if strings.HasPrefix(idStr, prefix) {
			return "peerid:" + prefix, true
		}
	}
	trimmedClient := strings.TrimSpace(clientName)
	if trimmedClient != "" {
		for _, re := range defaultBlockedClientNameRegexes {
			if re.MatchString(trimmedClient) {
				return "client:" + re.String(), true
			}
		}
	}

	f.mu.RLock()
	remote := f.remote
	f.mu.RUnlock()

	for _, prefix := range remote.prefixes {
		if strings.HasPrefix(idStr, prefix) {
			return "remote-peerid:" + prefix, true
		}
	}
	if trimmedClient != "" {
		for _, re := range remote.regexes {
			if re.MatchString(trimmedClient) {
				return "remote-client:" + re.String(), true
			}
		}
	}
	return "", false
}

// SetRuleURL updates the remote peer filter rule URL dynamically without
// rebuilding the torrent client. Invalid URLs are rejected and clear active
// remote rules.
func (f *PeerFilter) SetRuleURL(raw string) error {
	clean, err := ValidatePeerFilterRuleURL(raw)
	if err != nil {
		f.mu.Lock()
		if !f.closed {
			f.ruleURL = ""
			f.remote = compiledFilterRules{}
		}
		f.mu.Unlock()
		return err
	}
	if clean == "" {
		f.mu.Lock()
		if !f.closed {
			f.ruleURL = ""
			f.remote = compiledFilterRules{}
		}
		f.mu.Unlock()
		return nil
	}

	f.mu.RLock()
	alreadyClosed := f.closed
	f.mu.RUnlock()
	if alreadyClosed {
		return nil
	}

	cached, fresh := f.loadCachedRules(clean)

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.ruleURL = clean
	if len(cached.prefixes) > 0 || len(cached.regexes) > 0 {
		f.remote = cached
	} else {
		f.remote = compiledFilterRules{}
	}
	shouldFetch := !fresh && !f.fetching && f.ctx.Err() == nil
	if shouldFetch {
		f.fetching = true
		f.fetchWg.Add(1)
	}
	f.mu.Unlock()

	if shouldFetch {
		go f.fetchAsync(clean)
	}
	return nil
}

func (f *PeerFilter) fetchAsync(targetURL string) {
	defer f.fetchWg.Done()

	for targetURL != "" && f.ctx.Err() == nil {
		lines, err := f.fetchRemoteRules(f.ctx, targetURL)
		if err != nil {
			if f.ctx.Err() == nil {
				log.Printf("torrent/peerfilter: 拉取远程规则失败，继续使用内置规则：%v", err)
			}
		} else {
			compiled := compileFilterRules(lines)
			f.mu.Lock()
			stillCurrent := f.ruleURL == targetURL
			if stillCurrent {
				f.remote = compiled
			}
			f.mu.Unlock()

			if stillCurrent {
				if err := f.saveCachedRules(targetURL, lines); err != nil {
					log.Printf("torrent/peerfilter: 缓存远程规则失败：%v", err)
				}
			}
		}

		f.mu.Lock()
		nextURL := f.ruleURL
		if nextURL == "" || nextURL == targetURL || f.ctx.Err() != nil {
			f.fetching = false
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()

		cached, fresh := f.loadCachedRules(nextURL)
		f.mu.Lock()
		if f.ruleURL != nextURL || f.ctx.Err() != nil {
			targetURL = f.ruleURL
			if targetURL == "" || targetURL == nextURL {
				f.fetching = false
				f.mu.Unlock()
				return
			}
			f.mu.Unlock()
			continue
		}
		if fresh {
			f.remote = cached
			f.fetching = false
			f.mu.Unlock()
			return
		}
		targetURL = nextURL
		f.mu.Unlock()
	}

	f.mu.Lock()
	f.fetching = false
	f.mu.Unlock()
}

func (f *PeerFilter) fetchRemoteRules(ctx context.Context, targetURL string) ([]string, error) {
	client := f.httpClient
	var cleanup func()
	if client == nil {
		client, cleanup = newSSRFGuardedHTTPClient(ruleFetchTimeout, validatePeerFilterURL)
		defer cleanup()
	}

	reqCtx, cancel := context.WithTimeout(ctx, ruleFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/plain")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRuleResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxRuleResponseBytes {
		return nil, fmt.Errorf("rule list exceeds %d bytes", maxRuleResponseBytes)
	}
	return normalizeRuleLines(string(body)), nil
}

func normalizeRuleLines(raw string) []string {
	rawLines := strings.Split(raw, "\n")
	out := make([]string, 0, min(len(rawLines), maxRemoteFilterRules))
	for _, line := range rawLines {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, _, ok := parseFilterRuleLine(line); !ok {
			continue
		}
		out = append(out, line)
		if len(out) >= maxRemoteFilterRules {
			break
		}
	}
	return out
}

func compileFilterRules(lines []string) compiledFilterRules {
	var compiled compiledFilterRules
	total := 0
	for _, line := range lines {
		if total >= maxRemoteFilterRules {
			break
		}
		prefix, re, ok := parseFilterRuleLine(line)
		if !ok {
			continue
		}
		if prefix != "" {
			compiled.prefixes = append(compiled.prefixes, prefix)
			total++
		} else if re != nil {
			compiled.regexes = append(compiled.regexes, re)
			total++
		}
	}
	return compiled
}

func parseFilterRuleLine(line string) (prefix string, re *regexp.Regexp, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil, false
	}

	lower := strings.ToLower(line)
	switch {
	case strings.HasPrefix(lower, "peerid:"):
		val := strings.TrimSpace(line[len("peerid:"):])
		if val == "" || len(val) > maxPeerIDPrefixLen {
			return "", nil, false
		}
		return val, nil, true
	case strings.HasPrefix(lower, "prefix:"):
		val := strings.TrimSpace(line[len("prefix:"):])
		if val == "" || len(val) > maxPeerIDPrefixLen {
			return "", nil, false
		}
		return val, nil, true
	case strings.HasPrefix(lower, "regex:"):
		pat := strings.TrimSpace(line[len("regex:"):])
		if pat == "" || len(pat) > maxRulePatternLen {
			return "", nil, false
		}
		compiled, err := regexp.Compile(pat)
		if err != nil {
			return "", nil, false
		}
		return "", compiled, true
	default:
		if strings.HasPrefix(line, "-") && len(line) <= maxPeerIDPrefixLen && isSimplePeerIDPrefix(line) {
			return line, nil, true
		}
		if len(line) > maxRulePatternLen {
			return "", nil, false
		}
		compiled, err := regexp.Compile(line)
		if err != nil {
			return "", nil, false
		}
		return "", compiled, true
	}
}

func isSimplePeerIDPrefix(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '-' && c != '_' && c != '~' {
			return false
		}
	}
	return true
}

func (f *PeerFilter) cacheFilePath(targetURL string) string {
	if f.cacheDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(targetURL))
	name := hex.EncodeToString(sum[:8]) + "-" + ruleCacheFileName
	return filepath.Join(f.cacheDir, name)
}

func (f *PeerFilter) loadCachedRules(targetURL string) (compiledFilterRules, bool) {
	path := f.cacheFilePath(targetURL)
	if path == "" {
		return compiledFilterRules{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("torrent/peerfilter: 读取规则缓存失败，已忽略：%v", err)
		}
		return compiledFilterRules{}, false
	}
	var payload cachedFilterRules
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("torrent/peerfilter: 规则缓存损坏，已忽略：%v", err)
		_ = os.Remove(path)
		return compiledFilterRules{}, false
	}
	if payload.URL != targetURL {
		return compiledFilterRules{}, false
	}
	fresh := !payload.FetchedAt.IsZero() && f.now().Sub(payload.FetchedAt) < ruleCacheTTL
	return compileFilterRules(payload.Lines), fresh
}

func (f *PeerFilter) saveCachedRules(targetURL string, lines []string) error {
	path := f.cacheFilePath(targetURL)
	if path == "" {
		return nil
	}
	payload := cachedFilterRules{
		URL:       targetURL,
		FetchedAt: f.now(),
		Lines:     lines,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.cacheDir, dhtDirPerm); err != nil {
		return err
	}
	return writeFileAtomic(f.cacheDir, path, data, dhtFilePerm)
}

// ValidatePeerFilterRuleURL trims raw and validates it as a public HTTPS
// remote peer filter rule URL. Empty input returns ("", nil).
func ValidatePeerFilterRuleURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if err := validatePeerFilterURL(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

func validatePeerFilterURL(rawURL string) error {
	if len(rawURL) > maxFilterURLLen {
		return fmt.Errorf("peer filter URL exceeds %d characters", maxFilterURLLen)
	}
	if strings.ContainsAny(rawURL, "\r\n") {
		return errors.New("peer filter URL cannot contain newlines")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil {
		return errors.New("peer filter URL must use https:// without credentials")
	}
	host := strings.ToLower(strings.TrimRight(parsed.Hostname(), "."))
	if host == "" || strings.Contains(host, "%") {
		return errors.New("peer filter URL has an invalid host")
	}
	if host == "localhost" || host == "local" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return errors.New("peer filter URL cannot target a local host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if unsafeTorrentAddress(ip) {
			return errors.New("peer filter URL cannot target a non-public IP")
		}
		return nil
	}
	if !strings.Contains(host, ".") || isNumericLikeHost(host) {
		return errors.New("peer filter URL has a non-public or malformed host")
	}
	return nil
}

func newSSRFGuardedHTTPClient(timeout time.Duration, checkURL func(string) error) (*http.Client, func()) {
	direct := &http.Transport{
		Proxy:                 nil,
		DialContext:           guardedTorrentDial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	rt := &perHopTorrentTransport{
		direct:          direct,
		proxyFunc:       netproxy.ProxyForRequest,
		proxyTransports: map[string]*http.Transport{},
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxFilterRedirects {
				return fmt.Errorf("redirect limit (%d) exceeded", maxFilterRedirects)
			}
			return checkURL(req.URL.String())
		},
	}
	cleanup := func() {
		direct.CloseIdleConnections()
		rt.CloseIdleConnections()
	}
	return client, cleanup
}

func peerIP(addr torrent.PeerRemoteAddr) net.IP {
	if addr == nil {
		return nil
	}
	switch a := addr.(type) {
	case *net.TCPAddr:
		return a.IP
	case *net.UDPAddr:
		return a.IP
	}
	s := strings.TrimSpace(addr.String())
	if s == "" {
		return nil
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().AsSlice()
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		if ip := net.ParseIP(host); ip != nil {
			return ip
		}
	}
	return net.ParseIP(s)
}
