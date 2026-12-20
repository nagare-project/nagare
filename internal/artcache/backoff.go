package artcache

import (
	"container/list"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrCooldown 表示该封面或目标主机正处于失败冷却 / 熔断期，本次直接跳过出站请求。
var ErrCooldown = errors.New("封面获取处于冷却期")

const (
	// maxNegativeEntries 是 URL 负缓存容量上限，超限时淘汰最早记录的条目。
	maxNegativeEntries = 4096
	// notFoundCooldown 是上游确定性 404/410 的冷却时长。
	notFoundCooldown = 30 * time.Minute
	// hostFailureThreshold 是同一主机触发熔断前的连续网络/超时/5xx 失败次数。
	hostFailureThreshold = 4
	// hostBreakDuration 是主机熔断持续时间，到期后进入半开单探针状态。
	hostBreakDuration = 90 * time.Second
	// defaultAnilistPrefix 是支持镜像加速的 AniList 原图前缀。
	defaultAnilistPrefix = "https://s4.anilist.co/file/anilistcdn/"
)

var transientBackoffs = [...]time.Duration{
	2 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

type hostOutcome int

const (
	hostOutcomeSuccess hostOutcome = iota
	hostOutcomeFailure
	hostOutcomeClientError
	hostOutcomeCanceled
)

type urlFailure struct {
	key      string
	until    time.Time
	failures int
	elem     *list.Element
}

type hostCircuit struct {
	consecutiveFailures int
	openUntil           time.Time
	halfOpenProbing     bool
}

type backoffState struct {
	mu    sync.Mutex
	urls  map[string]*urlFailure
	order *list.List
	hosts map[string]*hostCircuit
}

func newBackoffState() *backoffState {
	return &backoffState{
		urls:  map[string]*urlFailure{},
		order: list.New(),
		hosts: map[string]*hostCircuit{},
	}
}

// checkURL 返回 false 表示该 URL 仍在冷却期内，调用方应直接返回 ErrCooldown。
func (b *backoffState) checkURL(rawURL string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.urls[rawURL]
	if !ok {
		return true
	}
	return !now.Before(e.until)
}

func (b *backoffState) recordURLSuccess(rawURL string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.urls[rawURL]; ok {
		b.order.Remove(e.elem)
		delete(b.urls, rawURL)
	}
}

func (b *backoffState) recordURLFailure(rawURL string, permanent bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.urls[rawURL]
	if !ok {
		e = &urlFailure{key: rawURL}
		e.elem = b.order.PushBack(e)
		b.urls[rawURL] = e
	} else {
		b.order.MoveToBack(e.elem)
	}
	e.failures++
	if permanent {
		e.until = now.Add(notFoundCooldown)
	} else {
		idx := e.failures - 1
		if idx >= len(transientBackoffs) {
			idx = len(transientBackoffs) - 1
		}
		e.until = now.Add(transientBackoffs[idx])
	}
	for b.order.Len() > maxNegativeEntries {
		oldest := b.order.Front()
		if oldest == nil {
			break
		}
		b.order.Remove(oldest)
		delete(b.urls, oldest.Value.(*urlFailure).key)
	}
}

// allowHost 检查目标主机是否允许发起出站请求。
// 熔断到期后通过 halfOpenProbing 实现严格单飞 CAS 半开探测：仅放行一个请求，其余返回 false。
func (b *backoffState) allowHost(host string, now time.Time) (allowed bool, isProbe bool) {
	if host == "" {
		return true, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hc, ok := b.hosts[host]
	if !ok || hc.openUntil.IsZero() {
		return true, false
	}
	if now.Before(hc.openUntil) {
		return false, false
	}
	if hc.halfOpenProbing {
		return false, false
	}
	hc.halfOpenProbing = true
	return true, true
}

func (b *backoffState) finishHost(host string, isProbe bool, outcome hostOutcome, now time.Time) {
	if host == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch outcome {
	case hostOutcomeSuccess:
		delete(b.hosts, host)
	case hostOutcomeClientError:
		// 主机正常返回了 4xx/非图片响应，说明链路可达而非主机故障。
		if isProbe {
			delete(b.hosts, host)
		} else if hc, ok := b.hosts[host]; ok && hc.openUntil.IsZero() {
			hc.consecutiveFailures = 0
		}
	case hostOutcomeCanceled:
		// 调用方取消或等待信号量中断不计为故障；若占了半开探针位则复位。
		if isProbe {
			if hc, ok := b.hosts[host]; ok {
				hc.halfOpenProbing = false
			}
		}
	case hostOutcomeFailure:
		hc, ok := b.hosts[host]
		if !ok {
			hc = &hostCircuit{}
			b.hosts[host] = hc
		}
		if isProbe {
			hc.halfOpenProbing = false
			hc.consecutiveFailures = hostFailureThreshold
			hc.openUntil = now.Add(hostBreakDuration)
			return
		}
		hc.consecutiveFailures++
		if hc.consecutiveFailures >= hostFailureThreshold {
			hc.openUntil = now.Add(hostBreakDuration)
			hc.halfOpenProbing = false
		}
	}
}

func (b *backoffState) clear() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.urls = map[string]*urlFailure{}
	b.order.Init()
	b.hosts = map[string]*hostCircuit{}
}

func hostKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Host)
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	return host
}

func validateAnilistMirrorBase(baseURL string) (string, bool) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", false
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return strings.TrimRight(baseURL, "/") + "/", true
}

func rewriteAnilistMirror(rawURL, anilistPrefix, mirrorBase string) (string, bool) {
	if mirrorBase == "" || anilistPrefix == "" {
		return "", false
	}
	if strings.ContainsAny(rawURL, "?#\\") {
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return "", false
	}
	if !strings.HasPrefix(rawURL, anilistPrefix) {
		return "", false
	}
	rel := strings.TrimPrefix(rawURL, anilistPrefix)
	if !isSafeMirrorRelPath(rel) {
		return "", false
	}
	return mirrorBase + rel, true
}

func isSafeMirrorRelPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return false
	}
	if strings.Contains(rel, "..") {
		return false
	}
	for i := 0; i < len(rel); i++ {
		b := rel[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
		isDigit := b >= '0' && b <= '9'
		isAllowed := isAlpha || isDigit || b == '/' || b == '_' || b == '-' || b == '.'
		if !isAllowed {
			return false
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}
