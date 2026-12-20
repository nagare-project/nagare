// Package artcache 缓存并转发番剧封面图。
//
// 为什么要自己转发，而不是让页面直接 <img src="https://…animego…/cover.jpg">：
//
//  1. CSP 是 `img-src 'self' data:`（见 httpserver/middleware.go）。放宽它去
//     容纳一个外部图床，等于在整条 XSS 防线上开一个洞，换来的只是省一次转发。
//  2. 隐私：直连意味着用户每看一次媒体库，浏览器就把 IP 送到 animego 的图床一次。
//     经本机转发之后，只有 nagare 进程知道那些地址。
//  3. 限速：animego 全局 1 req/s。缓存落盘之后每部番只下一次，之后永远命中本地。
//
// 调用方【不】把 URL 交给客户端 —— 客户端只给作品键，URL 由服务端从自己的
// store 里查出来。这样客户端侧压根没有「让 nagare 去请求任意地址」的入口。
//
// 缓存有总量上限（MaxBytes），超过时在后台按最近使用淘汰，媒体库与离线目录在用的封面最后才删
// （evict.go）；使用记录见 index.go。
package artcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nagare-project/nagare/internal/netproxy"
)

const (
	// maxImageBytes 是单张图的落盘上限。封面通常 50–300KB，8MB 已经极宽松。
	maxImageBytes = 8 << 20
	// fetchTimeout 是单次封面抓取（含镜像与回退）的整体超时预算。
	fetchTimeout = 18 * time.Second
	// dialTimeout 是 TCP 建连超时。
	dialTimeout = 8 * time.Second
	// tlsHandshakeTimeout 是 TLS 握手超时。
	tlsHandshakeTimeout = 10 * time.Second
	// responseHeaderTimeout 是等待上游响应头的超时。
	responseHeaderTimeout = 10 * time.Second
	// mirrorAttemptTimeout 是 AniList 镜像首跳的尝试上限（与原站回退共享 fetchTimeout 总预算）。
	mirrorAttemptTimeout = 10 * time.Second
	// happyEyeballsDelay 是并发交错拨号启动下一候选 IP 的间隔。
	happyEyeballsDelay = 300 * time.Millisecond
	// maxConcurrentFetches 是封面缓存出站下载的有界并发数。
	maxConcurrentFetches = 6
)

type fetchErrorKind int

const (
	fetchErrCanceled fetchErrorKind = iota
	fetchErrTransient
	fetchErrNotFound
	fetchErrClientOther
)

type flight struct {
	done chan struct{}
	path string
	err  error

	waiters   int
	finished  bool
	abandoned atomic.Bool
	cancel    context.CancelFunc
}

// Cache 是封面图的磁盘缓存。零值不可用，用 New 构造。
type Cache struct {
	dir string
	hc  *http.Client
	rt  *routingTransport

	fetchTimeout  time.Duration
	mirrorTimeout time.Duration
	fetchSem      chan struct{}
	backoff       *backoffState

	// inflight 让同一张图的并发请求只下载一次：媒体库一屏会同时请求
	// 十几张图，其中同一部番的多个条目共用一个 URL。
	// 同时保存 shutdownCtx、镜像前缀与测试可替换的 anilistPrefix。
	mu            sync.Mutex
	inflight      map[string]*flight
	shutdownCtx   context.Context
	mirrorBase    string
	anilistPrefix string

	// 海报取色（tone.go）：内存里的结果、排队中的封面、同时解码一张的信号量。
	// toneWG 让测试能等后台取色做完再收拾临时目录。
	toneMu      sync.Mutex
	toneMemo    map[string]toneResult
	tonePending map[string]bool
	toneSem     chan struct{}
	toneWG      sync.WaitGroup
	now         func() time.Time

	// 上限与淘汰（index.go / evict.go）。maxBytes / maxEntries 构造后不变（测试在用之前改小）。
	idx        coverIndex
	maxBytes   int64
	maxEntries int
	evictCh    chan struct{}
	pinMu      sync.Mutex
	pinned     func() []string
	pinGen     int             // SetPinned 一次加一，作废旧回调的缓存结果
	pinCache   map[string]bool // 上一次问到的在用封面（文件名），见 pinnedNames
	pinAt      time.Time
}

// File 是 Open 交出去的封面文件：Close 之前它不会被淘汰或清空。
type File interface {
	io.ReadSeekCloser
	Stat() (fs.FileInfo, error)
}

// New 构造缓存；dir 会被创建（0700，与配置目录同权限）。已有的封面按目录与 index.json 对账后接着用
// （上次没写完的临时文件、没有主人的取色边车顺手删掉）。淘汰要等 Run 起来才做。
func New(dir string) (*Cache, error) {
	dir = filepath.Clean(dir) // coverName 按 filepath.Dir 比对目录，要与 Path 拼出来的一致
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建封面缓存目录: %w", err)
	}
	rt := newRoutingTransport(dialContext)
	c := &Cache{
		dir: dir,
		rt:  rt,
		hc: &http.Client{
			// 单次请求与镜像+回退总预算统一由每次下载的 context 截止时间控制。
			CheckRedirect: checkRedirect,
			Transport:     rt,
		},
		fetchTimeout:  fetchTimeout,
		mirrorTimeout: mirrorAttemptTimeout,
		fetchSem:      make(chan struct{}, maxConcurrentFetches),
		backoff:       newBackoffState(),
		inflight:      map[string]*flight{},
		anilistPrefix: defaultAnilistPrefix,
		toneMemo:      map[string]toneResult{},
		tonePending:   map[string]bool{},
		toneSem:       make(chan struct{}, 1),
		now:           time.Now,
		idx:           coverIndex{entries: map[string]coverEntry{}, inUse: map[string]int{}},
		maxBytes:      MaxBytes,
		maxEntries:    maxCacheEntries,
		evictCh:       make(chan struct{}, 1),
	}
	if err := c.loadIndex(); err != nil {
		return nil, err
	}
	return c, nil
}

// SetShutdownContext 绑定进程退出取消上下文：退出时立即取消所有在途单飞下载。
func (c *Cache) SetShutdownContext(ctx context.Context) {
	c.mu.Lock()
	c.shutdownCtx = ctx
	c.mu.Unlock()
}

// CloseIdleConnections 关闭直连与当前代理 Transport 的空闲连接。
func (c *Cache) CloseIdleConnections() {
	if c != nil && c.rt != nil {
		c.rt.CloseIdleConnections()
	}
}

// ResetBackoff 清空主机熔断与 URL 负缓存状态，允许立即重新发起请求。
func (c *Cache) ResetBackoff() {
	if c != nil && c.backoff != nil {
		c.backoff.clear()
	}
}

// SetAnilistMirror 配置 AniList 封面镜像前缀（仅接受 https URL，非法或空串则关闭镜像）。
// 仅改变出站拉取地址，磁盘缓存键始终保持原始 URL。
func (c *Cache) SetAnilistMirror(baseURL string) {
	normalized, ok := validateAnilistMirrorBase(baseURL)
	c.mu.Lock()
	if ok {
		c.mirrorBase = normalized
	} else {
		c.mirrorBase = ""
	}
	c.mu.Unlock()
}

func (c *Cache) lifecycleCtx() context.Context {
	c.mu.Lock()
	ctx := c.shutdownCtx
	c.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (c *Cache) mirrorURLFor(rawURL string) string {
	c.mu.Lock()
	mirrorBase := c.mirrorBase
	anilistPrefix := c.anilistPrefix
	c.mu.Unlock()
	mirrorURL, ok := rewriteAnilistMirror(rawURL, anilistPrefix, mirrorBase)
	if !ok {
		return ""
	}
	return mirrorURL
}

// Path 返回某个 URL 的缓存文件路径（不保证存在）。
func (c *Cache) Path(rawURL string) string {
	return filepath.Join(c.dir, coverFileName(rawURL))
}

// Open 取回封面（必要时先下载）并打开，供 /art 端点转发；记一次使用。
// 返回的文件在 Close 之前不会被淘汰或清空 —— 调用方必须 Close。
func (c *Cache) Open(ctx context.Context, rawURL string) (File, error) {
	if err := validateURL(rawURL); err != nil {
		return nil, err
	}
	return c.openUnvalidated(ctx, rawURL)
}

// openAttempts：下载完（或命中）到打开之间被淘汰 / 清空了就重新取，最多这么多次。
// 缓存塞满了在用的封面时，刚下好的不在用的那张最先被淘汰，一次重试可能不够。
const openAttempts = 3

// openUnvalidated 是 Open 去掉入口校验的那一半（理由同 getUnvalidated）。
func (c *Cache) openUnvalidated(ctx context.Context, rawURL string) (File, error) {
	var err error
	for attempt := 0; attempt < openAttempts; attempt++ {
		var path string
		if path, err = c.getUnvalidated(ctx, rawURL); err != nil {
			return nil, err
		}
		var f *coverFile
		if f, err = c.openTracked(path); err == nil {
			return f, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	return nil, fmt.Errorf("打开封面: %w", err)
}

// getUnvalidated 是 Open 的前一半去掉入口校验：命中缓存 / 负缓存 / 合并并发 / 下载，返回缓存文件路径。
// 拆出来是为了让并发合并这条路径可测 —— httptest 起的是 http://，
// 过不了 validateURL 的 https 门槛。生产路径只经 Open，不直接调它。
func (c *Cache) getUnvalidated(ctx context.Context, rawURL string) (string, error) {
	path := c.Path(rawURL)
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return path, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !c.backoff.checkURL(rawURL, c.now()) {
		return "", ErrCooldown
	}

	// 同一张图只下一次：单飞下载绑定 cache 生命周期 + fetchTimeout，并按等待者引用计数取消，
	// 避免首个 leader 提前切页取消时误伤仍在等待的 follower。
	c.mu.Lock()
	fl, busy := c.inflight[rawURL]
	if busy {
		fl.waiters++
		c.mu.Unlock()
	} else {
		baseCtx := c.shutdownCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		flightCtx, flightCancel := context.WithTimeout(baseCtx, c.fetchTimeout)
		fl = &flight{
			done:    make(chan struct{}),
			waiters: 1,
			cancel:  flightCancel,
		}
		c.inflight[rawURL] = fl
		c.mu.Unlock()

		go c.runFlight(flightCtx, fl, rawURL, path)
	}

	select {
	case <-fl.done:
		return fl.path, fl.err
	case <-ctx.Done():
		c.leaveFlight(rawURL, fl)
		return "", ctx.Err()
	}
}

func (c *Cache) leaveFlight(rawURL string, fl *flight) {
	c.mu.Lock()
	fl.waiters--
	shouldCancel := !fl.finished && fl.waiters == 0
	if shouldCancel {
		fl.abandoned.Store(true)
		if c.inflight[rawURL] == fl {
			delete(c.inflight, rawURL)
		}
	}
	cancel := fl.cancel
	c.mu.Unlock()
	if shouldCancel && cancel != nil {
		cancel()
	}
}

func (c *Cache) runFlight(flightCtx context.Context, fl *flight, rawURL, dest string) {
	err := c.fetch(flightCtx, fl, rawURL, dest)
	if err == nil {
		fl.path = dest
		// 新封面落盘就排队取色：等下一次拼目录响应时，颜色多半已经算好了
		c.scheduleTone(dest)
	} else {
		fl.err = err
	}

	c.mu.Lock()
	fl.finished = true
	if c.inflight[rawURL] == fl {
		delete(c.inflight, rawURL)
	}
	cancel := fl.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	close(fl.done)
}

func (c *Cache) isFlightCanceled(fl *flight) bool {
	if fl != nil && fl.abandoned.Load() {
		return true
	}
	return c.lifecycleCtx().Err() != nil
}

func (c *Cache) acquireSem(ctx context.Context) error {
	select {
	case c.fetchSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Cache) releaseSem() {
	<-c.fetchSem
}

// fetch 按「镜像优先 → 原站回退」执行单飞下载，两者共享 flightCtx 的 fetchTimeout 总预算。
func (c *Cache) fetch(flightCtx context.Context, fl *flight, rawURL, dest string) error {
	if mirrorURL := c.mirrorURLFor(rawURL); mirrorURL != "" {
		mirrorHost := hostKey(mirrorURL)
		if allowed, isProbe := c.backoff.allowHost(mirrorHost, c.now()); allowed {
			if err := c.acquireSem(flightCtx); err != nil {
				c.backoff.finishHost(mirrorHost, isProbe, hostOutcomeCanceled, c.now())
				return err
			}
			mirrorCtx, cancelMirror := context.WithTimeout(flightCtx, c.mirrorTimeout)
			kind, err := c.downloadOnce(mirrorCtx, fl, mirrorURL, dest)
			cancelMirror()
			c.releaseSem()

			if err == nil {
				c.backoff.finishHost(mirrorHost, isProbe, hostOutcomeSuccess, c.now())
				c.backoff.recordURLSuccess(rawURL)
				return nil
			}
			switch kind {
			case fetchErrCanceled:
				c.backoff.finishHost(mirrorHost, isProbe, hostOutcomeCanceled, c.now())
				return err
			case fetchErrNotFound, fetchErrClientOther:
				// 镜像 404（非白名单）不污染镜像主机熔断，也不记录原 URL 负缓存，直接回退原站。
				c.backoff.finishHost(mirrorHost, isProbe, hostOutcomeClientError, c.now())
			case fetchErrTransient:
				c.backoff.finishHost(mirrorHost, isProbe, hostOutcomeFailure, c.now())
			}
			// 若共享总预算已经耗尽（或期间退出），不再发第二跳回退。
			if flightCtx.Err() != nil {
				if c.isFlightCanceled(fl) {
					return flightCtx.Err()
				}
				c.backoff.recordURLFailure(rawURL, false, c.now())
				return err
			}
		}
	}

	if flightCtx.Err() != nil {
		if c.isFlightCanceled(fl) {
			return flightCtx.Err()
		}
		c.backoff.recordURLFailure(rawURL, false, c.now())
		return flightCtx.Err()
	}

	originHost := hostKey(rawURL)
	allowed, isProbe := c.backoff.allowHost(originHost, c.now())
	if !allowed {
		return ErrCooldown
	}
	if err := c.acquireSem(flightCtx); err != nil {
		c.backoff.finishHost(originHost, isProbe, hostOutcomeCanceled, c.now())
		return err
	}
	kind, err := c.downloadOnce(flightCtx, fl, rawURL, dest)
	c.releaseSem()
	if err == nil {
		c.backoff.finishHost(originHost, isProbe, hostOutcomeSuccess, c.now())
		c.backoff.recordURLSuccess(rawURL)
		return nil
	}
	switch kind {
	case fetchErrCanceled:
		c.backoff.finishHost(originHost, isProbe, hostOutcomeCanceled, c.now())
	case fetchErrNotFound:
		c.backoff.finishHost(originHost, isProbe, hostOutcomeClientError, c.now())
		c.backoff.recordURLFailure(rawURL, true, c.now())
	case fetchErrClientOther:
		c.backoff.finishHost(originHost, isProbe, hostOutcomeClientError, c.now())
		c.backoff.recordURLFailure(rawURL, false, c.now())
	case fetchErrTransient:
		c.backoff.finishHost(originHost, isProbe, hostOutcomeFailure, c.now())
		c.backoff.recordURLFailure(rawURL, false, c.now())
	}
	return err
}

// download 取回一张图并原子落盘（供单元测试直测单跳下载逻辑）。
func (c *Cache) download(ctx context.Context, rawURL, dest string) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.fetchTimeout)
		defer cancel()
	}
	_, err := c.downloadOnce(ctx, nil, rawURL, dest)
	return err
}

// downloadOnce 执行单次 HTTP 下载并按错误类别返回结果供负缓存与熔断器决策。
func (c *Cache) downloadOnce(ctx context.Context, fl *flight, targetURL, dest string) (fetchErrorKind, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fetchErrClientOther, fmt.Errorf("构造封面请求: %w", err)
	}
	// 优先要 JPEG / PNG：取色只用标准库的解码器，图床按 Accept 换成 WebP 就取不到颜色了。
	// 其他格式仍然收（界面照样能显示），只是没有海报色。
	req.Header.Set("Accept", "image/jpeg,image/png;q=0.9,image/*;q=0.1")

	resp, err := c.hc.Do(req)
	if err != nil {
		cleanErr := netproxy.SanitizeError(err, nil)
		if c.isFlightCanceled(fl) || errors.Is(cleanErr, context.Canceled) && ctx.Err() == context.Canceled {
			return fetchErrCanceled, fmt.Errorf("下载封面: %w", cleanErr)
		}
		return fetchErrTransient, fmt.Errorf("下载封面: %w", cleanErr)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		statusErr := fmt.Errorf("下载封面: HTTP %d", resp.StatusCode)
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			return fetchErrNotFound, statusErr
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
			return fetchErrTransient, statusErr
		default:
			return fetchErrClientOther, statusErr
		}
	}
	// 只收图片：否则一个被改过的响应就能让我们把 HTML/JS 当图片缓存下来，
	// 再由本机同源地址吐回给页面。
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
		return fetchErrClientOther, fmt.Errorf("封面响应不是图片：%q", ct)
	}

	tmp, err := os.CreateTemp(c.dir, dlTempPrefix+"*")
	if err != nil {
		return fetchErrTransient, fmt.Errorf("创建封面临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // 成功路径上已经 Rename 走了，这里是失败清理

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxImageBytes+1))
	closeErr := tmp.Close()
	if err != nil {
		if c.isFlightCanceled(fl) || errors.Is(err, context.Canceled) && ctx.Err() == context.Canceled {
			return fetchErrCanceled, fmt.Errorf("写入封面: %w", err)
		}
		return fetchErrTransient, fmt.Errorf("写入封面: %w", err)
	}
	if closeErr != nil {
		return fetchErrTransient, fmt.Errorf("写入封面: %w", closeErr)
	}
	if n > maxImageBytes {
		return fetchErrClientOther, fmt.Errorf("封面超过 %d MB 上限", maxImageBytes>>20)
	}
	if n == 0 {
		return fetchErrClientOther, errors.New("封面响应为空")
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fetchErrTransient, fmt.Errorf("设置封面权限: %w", err)
	}
	// 改名与记账在同一把锁里（见 index.go 的 coverIndex），超限时通知后台淘汰
	if err := c.commitFile(tmpName, dest, n); err != nil {
		return fetchErrTransient, fmt.Errorf("落盘封面: %w", err)
	}
	return fetchErrTransient, nil
}

// maxRedirects 是允许的最大跳数。CDN 一般一跳，5 已经很宽松；
// 上限存在的意义是不让一个重定向环把请求拖到超时。
const maxRedirects = 5

// checkRedirect 校验每一跳：只允许 https，且跳数有上限。
// 内网地址由 guardedDial 在拨号时拦下，这里不重复判断 —— 在这里判会有
// TOCTOU：判断用的是域名，真正连接时再解析一次可能已经换了答案。
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("封面重定向超过 %d 跳", maxRedirects)
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("封面重定向到非 https 地址（%s）", req.URL.Scheme)
	}
	return nil
}

// validateURL 做请求【发出前】的检查。
// 与 guardedDial 是两道独立的闸：这一道挡明文与畸形地址，
// 那一道挡「域名解析到内网」——后者是前者看不见的。
func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("封面地址无法解析: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("封面地址必须是 https，收到 %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("封面地址缺少主机名")
	}
	return nil
}

// dialContext 是包级注入点：测试要连 httptest 起的本机服务，
// 而 guardedDial 的全部职责就是拦掉本机与内网。两者天然冲突，
// 所以把它做成变量，测试替换后再单独测 guardedDial 自己的判断。
var dialContext = guardedDial

var errNoPublicIP = errors.New("没有可用的公网地址")

// guardedDial 在真正连接前拒绝内网地址，并使用 Happy Eyeballs 交错并发拨号。
//
// 这道闸防的是：animego 的接口返回一个解析到 127.0.0.1 或 192.168.x 的域名，
// 让 nagare 替攻击者去探测用户的内网（SSRF）。地址是从上游响应里来的，
// 不是用户输入的，所以这是「上游被攻破」这一档的防御，但代价只有几行。
func guardedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 15 * time.Second,
	}
	conn, err := dialPublicIPs(ctx, network, port, ips, d.DialContext, happyEyeballsDelay)
	if err != nil {
		if errors.Is(err, errNoPublicIP) {
			return nil, fmt.Errorf("封面主机 %s %w", host, errNoPublicIP)
		}
		return nil, err
	}
	return conn, nil
}

// interleavePublicIPs 过滤掉一切非公网地址（防 SSRF），并按 IPv6/IPv4 交错排序。
func interleavePublicIPs(ips []net.IPAddr) []net.IPAddr {
	var v6, v4 []net.IPAddr
	seen := make(map[string]struct{}, len(ips))
	for _, ip := range ips {
		if isPrivate(ip.IP) {
			continue
		}
		key := ip.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if ip.IP.To4() == nil {
			v6 = append(v6, ip)
		} else {
			v4 = append(v4, ip)
		}
	}
	out := make([]net.IPAddr, 0, len(v6)+len(v4))
	for i := 0; i < len(v6) || i < len(v4); i++ {
		if i < len(v6) {
			out = append(out, v6[i])
		}
		if i < len(v4) {
			out = append(out, v4[i])
		}
	}
	return out
}

// dialPublicIPs 对候选公网 IP 执行 Happy Eyeballs 交错并发拨号：
// 首个地址立即发起拨号，之后每隔 stagger 启动下一个候选 IP（当前尝试失败时提前启动下一个）；
// 任一建连成功立即取消其余拨号并关闭多余已建立的连接，避免 goroutine 或 socket 泄漏。
func dialPublicIPs(
	ctx context.Context,
	network, port string,
	ips []net.IPAddr,
	dial func(context.Context, string, string) (net.Conn, error),
	stagger time.Duration,
) (net.Conn, error) {
	candidates := interleavePublicIPs(ips)
	if len(candidates) == 0 {
		return nil, errNoPublicIP
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	dialCtx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()

	var (
		mu   sync.Mutex
		done bool
	)
	winCh := make(chan net.Conn, 1)
	errCh := make(chan error, len(candidates))

	startAttempt := func(ip net.IPAddr) {
		// 直接连已判定过的那个 IP，不再走一次域名解析 —— 否则两次解析之间
		// 上游可以换答案（DNS rebinding），判断就白做了。
		target := net.JoinHostPort(ip.String(), port)
		go func() {
			conn, err := dial(dialCtx, network, target)
			mu.Lock()
			if done {
				mu.Unlock()
				if conn != nil {
					_ = conn.Close()
				}
				return
			}
			if err == nil && conn != nil {
				done = true
				mu.Unlock()
				cancelAll()
				winCh <- conn
				return
			}
			mu.Unlock()
			if err == nil {
				err = errors.New("dial returned nil connection without error")
			}
			errCh <- err
		}()
	}

	nextIdx := 0
	failed := 0
	errs := make([]error, 0, len(candidates))

	startAttempt(candidates[nextIdx])
	nextIdx++

	var timer *time.Timer
	var timerC <-chan time.Time
	if nextIdx < len(candidates) {
		timer = time.NewTimer(stagger)
		defer timer.Stop()
		timerC = timer.C
	}

	stopAndDrainTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}

	for failed < len(candidates) {
		select {
		case conn := <-winCh:
			return conn, nil

		case err := <-errCh:
			select {
			case conn := <-winCh:
				return conn, nil
			default:
			}
			errs = append(errs, err)
			failed++
			if nextIdx < len(candidates) {
				startAttempt(candidates[nextIdx])
				nextIdx++
				if nextIdx < len(candidates) {
					stopAndDrainTimer()
					timer.Reset(stagger)
				} else {
					stopAndDrainTimer()
					timerC = nil
				}
			}

		case <-timerC:
			select {
			case conn := <-winCh:
				return conn, nil
			default:
			}
			if nextIdx < len(candidates) {
				startAttempt(candidates[nextIdx])
				nextIdx++
				if nextIdx < len(candidates) {
					timer.Reset(stagger)
				} else {
					timerC = nil
				}
			} else {
				timerC = nil
			}

		case <-ctx.Done():
			mu.Lock()
			if done {
				mu.Unlock()
				return <-winCh, nil
			}
			done = true
			mu.Unlock()
			cancelAll()
			return nil, ctx.Err()
		}
	}

	return nil, errors.Join(errs...)
}
