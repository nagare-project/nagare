// Package animego 是 animegoclub.com 的 API 客户端。
//
// 项目红线：nagare 与 animego 之间只有三条允许的连线，全部是普通已认证 HTTPS ——
// 元数据（读）、弹幕（读）、观看进度（写）。本包只承载这三条；
// 磁力/资源相关的任何能力永远不进此包，也不得新增「按 anilistId 要资源」类接口。
//
// 关于限速：animego 全局限速 1 req/s（突发 60），登录端点另有 10 次/15 分钟。
// M1 的调用量极小（播放前一次 match + 一次弹幕拉取 + 零星进度写），
// 收藏的逐集撤销现在需要批量调用，由 lists.go 在每次请求前节流。
// 鉴权与写端点（login / refresh / progress / lists）绝不做自动重试 —— 尤其不能拿登录端点练手；
// 仅公开只读接口（弹幕、匹配、目录）在瞬态传输错误或 502/503/504 时最多退避重试一次。
//
// 所有失败以 *Error 返回，调用方用 errors.As 取 Kind 决定降级策略（决议 CQ3）：
// 弹幕/匹配拿不到时播放必须照常进行，那是调用方的责任，本包保证错误可分类。
package animego

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/netproxy"
)

// DefaultBaseURL 是生产环境地址；开发时用 Options.BaseURL 指向本地实例。
const DefaultBaseURL = "https://animegoclub.com"

const (
	// defaultTimeout 是未注入 Options.HTTPClient 时的整请求超时。
	// 服务端 /api/dandanplay/match 自身超时 20s，弹幕响应体也较大，30s 可覆盖慢链路与大响应读取；
	// 需要更短超时的调用方通过 context.WithTimeout 自行收紧。
	defaultTimeout = 30 * time.Second
	// defaultDialTimeout / defaultTLSHandshakeTimeout / defaultResponseHeaderTimeout
	// 为直连海外源站/Cloudflare 时的分阶段超时预算，避免默认 10s TLS 握手过早中断。
	defaultDialTimeout           = 10 * time.Second
	defaultTLSHandshakeTimeout   = 15 * time.Second
	defaultResponseHeaderTimeout = 15 * time.Second
	defaultIdleConnTimeout       = 30 * time.Second
	// defaultRetryBackoff 是公开只读接口遇到瞬态错误后重试前的退避时长。
	defaultRetryBackoff = 300 * time.Millisecond
	// minRetryBudget 是发起重试所需的最小剩余超时预算：剩余时间不足时直接放弃重试，
	// 避免拿极短预算发出注定超时的请求并白耗 animego 限速配额。
	minRetryBudget = time.Second
	// maxIdempotentAttempts 是公开只读接口的最大尝试次数（首次 + 最多重试 1 次）。
	maxIdempotentAttempts = 2
	// defaultUserAgent 是调用方未注入版本号时的兜底 UA。
	defaultUserAgent = "nagare/dev"
	// maxResponseBytes 是单个响应体的读取上限，防异常响应炸内存。
	maxResponseBytes = 8 << 20
)

// Options 是 New 的配置。零值可用（指向生产环境）。
type Options struct {
	// ListRequestInterval 控制批量收藏调用间隔；零值一秒，测试可设负数禁用。
	ListRequestInterval time.Duration
	// RetryBackoff 控制公开只读接口瞬态失败后的重试退避；零值 300ms，测试可设负数跳过等待。
	RetryBackoff time.Duration
	// BaseURL 形如 https://animegoclub.com；空则用 DefaultBaseURL，末尾斜杠会被剥掉。
	BaseURL string
	// HTTPClient 可注入自定义客户端（测试/代理）；空则用 defaultTimeout 的默认值。
	// 注意不要带 CookieJar：refresh cookie 由本包自行管理，Jar 会重复携带。
	HTTPClient *http.Client
	// UserAgent 形如 "nagare/1.2.3"，版本号由调用方注入；空则用 defaultUserAgent。
	UserAgent string
	// OnSessionChange 在会话【真的变了】之后调用（登录、刷新轮换、refresh 失效清空），
	// 由调用方落盘。RestoreSession 不触发 —— 那是把盘上的东西读回内存，不是新状态。
	//
	// 为什么由本包主动通知，而不是让调用方「在可能刷新过之后记得去取」：
	// 后者是照着记性写的契约，漏一个调用点就是一次静默掉线（曾经漏过一个：
	// 播放开始时的 match 会触发 401 刷新，而用户看一半停掉时那条路径不落盘，
	// 轮换后的 cookie 从没写进磁盘，下次启动拿着已作废的旧 cookie）。
	//
	// 回调在会话锁外串行执行，参数是快照；可读取 Session()，但不能再次变更会话，
	// 也不要做慢活儿：刷新链路上所有等着的 goroutine 都在它后面排队。
	OnSessionChange func(Session)
}

// Client 是 animego API 客户端。并发安全：会话状态由锁保护，可被多 goroutine 共用。
// token 的持久化由调用方负责（登录/刷新后取 Session() 落 config），这里只管内存态。
type Client struct {
	sessionGeneration   uint64
	listRateMu          sync.Mutex
	nextListRequest     time.Time
	listRequestInterval time.Duration
	retryBackoff        time.Duration
	baseURL             string
	hc                  *http.Client
	ownedTransport      *http.Transport
	ua                  string

	// sessionMu 保护 session 的读写（短持有，不跨网络请求）。
	sessionMu sync.Mutex
	notifyMu  sync.Mutex
	session   Session

	// refreshMu 串行化 token 刷新（持有期间会发网络请求）：多个 goroutine
	// 同时撞 401 时只有第一个真正打 refresh 端点，其余在锁上排队，醒来后
	// 发现 token 已换新就直接复用 —— 互斥锁在这里就是 singleflight。
	refreshMu sync.Mutex

	// onSessionChange 见 Options.OnSessionChange。构造后只读，无需加锁。
	onSessionChange func(Session)
}

// New 构造客户端。
func New(opts Options) *Client {
	base := opts.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	hc := opts.HTTPClient
	var ownedTransport *http.Transport
	if hc == nil {
		ownedTransport = defaultTransport()
		// 不跟随重定向：这些端点都不该重定向；一旦跟随，Bearer/refresh cookie
		// 有跟着跑到别的主机的风险。让 3xx 原样返回、按普通响应分类，fail closed。
		hc = &http.Client{
			Timeout:       defaultTimeout,
			Transport:     ownedTransport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = defaultUserAgent
	}
	interval := opts.ListRequestInterval
	if interval == 0 {
		interval = time.Second
	}
	retryBackoff := opts.RetryBackoff
	if retryBackoff == 0 {
		retryBackoff = defaultRetryBackoff
	} else if retryBackoff < 0 {
		retryBackoff = 0
	}
	return &Client{
		listRequestInterval: interval,
		retryBackoff:        retryBackoff,
		baseURL:             strings.TrimRight(base, "/"),
		hc:                  hc,
		ownedTransport:      ownedTransport,
		ua:                  ua,
		onSessionChange:     opts.OnSessionChange,
	}
}

// CloseIdleConnections 关闭客户端内部自建 Transport 的空闲连接。
// 若调用方注入了自定义 HTTPClient，则不干预其连接池生命周期。
func (c *Client) CloseIdleConnections() {
	if c != nil && c.ownedTransport != nil {
		c.ownedTransport.CloseIdleConnections()
	}
}

func defaultTransport() *http.Transport {
	return &http.Transport{
		Proxy: netproxy.ProxyForRequest,
		DialContext: (&net.Dialer{
			Timeout:   defaultDialTimeout,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          16,
		IdleConnTimeout:       defaultIdleConnTimeout,
		TLSHandshakeTimeout:   defaultTLSHandshakeTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: defaultResponseHeaderTimeout,
	}
}

// httpResult 是一次已完成请求的原始结果；HTTP 状态码的分类交给上层。
type httpResult struct {
	status int
	header http.Header
	body   []byte
}

// send 发出一次请求并读回响应（限读 maxResponseBytes）。
// 网络层失败归为 ErrUnavailable；body 传字节而非 io.Reader，
// 是为了 401 刷新后能原样重放同一份请求体。
func (c *Client) send(ctx context.Context, op, method, path string, body []byte, mod func(*http.Request)) (*httpResult, error) {
	res, _, err := c.sendRaw(ctx, op, method, path, body, mod)
	return res, err
}

func (c *Client) sendRaw(ctx context.Context, op, method, path string, body []byte, mod func(*http.Request)) (*httpResult, bool, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, false, &Error{Kind: ErrBadRequest, Op: op, Err: fmt.Errorf("构造请求: %w", err)}
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if mod != nil {
		mod(req)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, isRetryableTransportError(err), &Error{Kind: ErrUnavailable, Op: op, Err: netproxy.SanitizeError(err, nil)}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, isRetryableTransportError(err), &Error{Kind: ErrUnavailable, Op: op, Err: fmt.Errorf("读取响应: %w", netproxy.SanitizeError(err, nil))}
	}
	if len(data) > maxResponseBytes {
		return nil, false, &Error{Kind: ErrDecode, Op: op, Err: fmt.Errorf("响应体超过 %d MB 上限", maxResponseBytes>>20)}
	}
	return &httpResult{status: resp.StatusCode, header: resp.Header.Clone(), body: data}, false, nil
}

// sendIdempotent 用于公开只读接口（弹幕、匹配、目录）：遇到瞬态传输错误或边缘网关 502/503/504 时
// 退避重试一次（总计最多两次尝试）。
// 整次调用的总耗时受 c.hc.Timeout 与调用方 ctx 两者中更短者封顶；
// 整请求超时（Client.Timeout）、调用方 ctx 取消/截止、429 限速、4xx、500 与解码错误均不重试；
// 响应头超时（ResponseHeaderTimeout）等可重试传输错误在剩余预算充足时先清理空闲连接再重试一次。
func (c *Client) sendIdempotent(ctx context.Context, op, method, path string, body []byte, mod func(*http.Request)) (*httpResult, error) {
	callCtx := ctx
	var cancel context.CancelFunc
	if c.hc.Timeout > 0 {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > c.hc.Timeout {
			callCtx, cancel = context.WithTimeout(ctx, c.hc.Timeout)
			defer cancel()
		}
	}

	var (
		res       *httpResult
		retryable bool
		err       error
	)
	for attempt := 0; attempt < maxIdempotentAttempts; attempt++ {
		res, retryable, err = c.sendRaw(callCtx, op, method, path, body, mod)
		if attempt+1 >= maxIdempotentAttempts || callCtx.Err() != nil {
			return res, err
		}
		if err != nil {
			if !retryable {
				return nil, err
			}
		} else if !shouldRetryStatus(res.status) {
			return res, nil
		}
		if deadline, ok := callCtx.Deadline(); ok && time.Until(deadline) <= c.retryBackoff+minRetryBudget {
			return res, err
		}
		if err != nil {
			c.CloseIdleConnections()
		}
		if !c.waitRetryBackoff(callCtx) {
			if ctx.Err() != nil {
				return nil, &Error{Kind: ErrUnavailable, Op: op, Err: ctx.Err()}
			}
			return res, err
		}
	}
	return res, err
}

func isRetryableTransportError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	msg := err.Error()
	// Client.Timeout（整请求预算耗尽）不再触发二次重试，避免在总预算外继续阻塞。
	if strings.Contains(msg, "Client.Timeout") {
		return false
	}
	// net/http 的 ResponseHeaderTimeout 错误在标准库中实现了
	// Is(context.DeadlineExceeded) == true；先放行该错误，结合 sendIdempotent 中的
	// callCtx.Err() == nil 判定，仅在整请求预算未耗尽时清理空闲连接并重试一次。
	if strings.Contains(msg, "timeout awaiting response headers") {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return true
}

func shouldRetryStatus(status int) bool {
	return status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func (c *Client) waitRetryBackoff(ctx context.Context) bool {
	if c.retryBackoff <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(c.retryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// authedSend 在 send 之上叠加 Bearer 头与「401 → 刷新一次 → 重放一次」。
// access token 只有 15 分钟寿命，正常使用中撞 401 是常态而非异常。
// 返回的 httpResult 不含 401（都被翻译成刷新动作或 ErrAuthExpired），
// 其余状态码由调用方用 classifyStatus 分类。
func (c *Client) authedSend(ctx context.Context, op, method, path string, body []byte) (*httpResult, error) {
	ctx = c.accountContext(ctx)
	if err := c.checkAccount(ctx); err != nil {
		return nil, err
	}
	s := c.Session()
	if err := c.checkAccount(ctx); err != nil {
		return nil, err
	}
	if s.AccessToken == "" && s.RefreshCookie == "" {
		return nil, &Error{Kind: ErrAuthExpired, Op: op, Err: errors.New("尚未登录")}
	}
	token := s.AccessToken
	if token == "" {
		// 只剩 refresh cookie（比如上次存盘时 token 已被清）：先换新再发。
		t, err := c.refreshSession(ctx, op, "")
		if err != nil {
			return nil, err
		}
		token = t
	}

	if err := c.checkAccount(ctx); err != nil {
		return nil, err
	}
	res, err := c.send(ctx, op, method, path, body, withBearer(token))
	if accountErr := c.checkAccount(ctx); accountErr != nil {
		return nil, accountErr
	}
	if err != nil {
		return nil, err
	}
	if res.status != http.StatusUnauthorized {
		return res, nil
	}

	// 401：token 过期。刷新一次并重放原请求一次；再失败就交给用户重新登录。
	token, err = c.refreshSession(ctx, op, token)
	if err != nil {
		return nil, err
	}
	if err := c.checkAccount(ctx); err != nil {
		return nil, err
	}
	res, err = c.send(ctx, op, method, path, body, withBearer(token))
	if accountErr := c.checkAccount(ctx); accountErr != nil {
		return nil, accountErr
	}
	if err != nil {
		return nil, err
	}
	if res.status == http.StatusUnauthorized {
		return nil, &Error{Kind: ErrAuthExpired, Op: op, Err: errors.New("刷新 token 后服务端仍返回 401")}
	}
	return res, nil
}

// withBearer 返回给请求补 Authorization 头的修饰函数。
func withBearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

// classifyStatus 把非 2xx 状态码翻译成分类错误；2xx 返回 nil。
// authed 表示这是鉴权请求：401 应归为「会话过期」而不是「请求有误」
// （公开端点不该出现 401，出现了按 ErrBadRequest 处理）。
func classifyStatus(op string, res *httpResult, authed bool) error {
	if res.status >= 200 && res.status < 300 {
		return nil
	}
	cause := fmt.Errorf("HTTP %d", res.status)
	if msg := serverMessage(res.body); msg != "" {
		cause = fmt.Errorf("HTTP %d: %s", res.status, msg)
	}
	var kind ErrKind
	switch {
	case res.status == http.StatusTooManyRequests:
		kind = ErrRateLimited
	case res.status == http.StatusUnauthorized && authed:
		kind = ErrAuthExpired
	case res.status >= 400 && res.status < 500:
		kind = ErrBadRequest
	default:
		// 5xx 与其他意外状态码都按「暂时不可达」处理，稍后重试。
		kind = ErrUnavailable
	}
	return &Error{Kind: kind, Op: op, Err: cause, Status: res.status}
}

// serverMessage 尽力从响应体里捞出服务端错误信息。animego 有两种错误信封：
// 鉴权/业务错误是 {"error":{"code":"...","message":"..."}}；
// dandanplay 代理的错误是 {"error":"..."} 的纯字符串。捞不到就返回空串。
func serverMessage(body []byte) string {
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil || len(env.Error) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(env.Error, &s) == nil {
		return s
	}
	var obj struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(env.Error, &obj) == nil {
		switch {
		case obj.Code != "" && obj.Message != "":
			return obj.Code + ": " + obj.Message
		case obj.Message != "":
			return obj.Message
		default:
			return obj.Code
		}
	}
	return ""
}

// decodeJSON 解析响应体，失败归为 ErrDecode。
func decodeJSON(op string, body []byte, v any) error {
	if err := json.Unmarshal(body, v); err != nil {
		return &Error{Kind: ErrDecode, Op: op, Err: fmt.Errorf("解析响应 JSON: %w", err)}
	}
	return nil
}

// marshalJSON 序列化请求体。纯数据结构不该失败，但错误不静默。
func marshalJSON(op string, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, &Error{Kind: ErrBadRequest, Op: op, Err: fmt.Errorf("序列化请求 JSON: %w", err)}
	}
	return data, nil
}
