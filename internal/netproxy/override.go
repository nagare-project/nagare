package netproxy

import (
	"net"
	"net/url"
	"strings"
)

// matchProxyOverride 按 Windows Internet Settings 的 ProxyOverride 规则判断是否绕过代理。
// 规则项以分号分隔，支持 <local>（无点号单标签主机名）、通配符 *（如 *.local、192.168.*）、
// 显式端口（如 127.0.0.1:8080）、IPv6 字面量（如 [::1] 或 ::1）以及可选协议前缀。
func matchProxyOverride(u *url.URL, override string) bool {
	if u == nil || strings.TrimSpace(override) == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	var hostPort string
	if port != "" {
		hostPort = strings.ToLower(net.JoinHostPort(host, port))
	}

	for _, raw := range strings.Split(override, ";") {
		rule := strings.ToLower(strings.TrimSpace(raw))
		if rule == "" {
			continue
		}
		if rule == "<local>" {
			if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
				return true
			}
			continue
		}
		// 可选协议前缀，例如 http://*.local
		if ruleScheme, rest, ok := strings.Cut(rule, "://"); ok {
			if ruleScheme != scheme {
				continue
			}
			rule = rest
		}
		// 去掉可能误带的末尾路径
		if idx := strings.IndexByte(rule, '/'); idx >= 0 {
			rule = rule[:idx]
		}
		if rule == "" {
			continue
		}

		// 规则显式带端口时按 host:port 匹配（IPv6 形如 [::1]:8080）。
		if hasExplicitPort(rule) {
			if hostPort != "" && wildcardMatch(rule, hostPort) {
				return true
			}
			// 支持 [::1]:* 匹配没有显式端口的 https://[::1]/...
			if port == "" && strings.HasSuffix(rule, ":*") {
				base := stripBrackets(strings.TrimSuffix(rule, ":*"))
				if wildcardMatch(base, host) {
					return true
				}
			}
			continue
		}

		pattern := stripBrackets(rule)
		if wildcardMatch(pattern, host) {
			return true
		}
	}
	return false
}

func stripBrackets(s string) string {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return s[1 : len(s)-1]
	}
	return s
}

func hasExplicitPort(rule string) bool {
	if strings.HasPrefix(rule, "[") {
		idx := strings.IndexByte(rule, ']')
		return idx >= 0 && idx+1 < len(rule) && rule[idx+1] == ':'
	}
	// IPv6 无方括号（含多个冒号）不算带端口
	return strings.Count(rule, ":") == 1
}

// wildcardMatch 实现仅含 * 的线性通配匹配，避免正则编译与回溯开销。
func wildcardMatch(pattern, s string) bool {
	pIdx, sIdx := 0, 0
	starIdx, matchIdx := -1, 0
	for sIdx < len(s) {
		if pIdx < len(pattern) && pattern[pIdx] == s[sIdx] {
			pIdx++
			sIdx++
		} else if pIdx < len(pattern) && pattern[pIdx] == '*' {
			starIdx = pIdx
			matchIdx = sIdx
			pIdx++
		} else if starIdx != -1 {
			pIdx = starIdx + 1
			matchIdx++
			sIdx = matchIdx
		} else {
			return false
		}
	}
	for pIdx < len(pattern) && pattern[pIdx] == '*' {
		pIdx++
	}
	return pIdx == len(pattern)
}
