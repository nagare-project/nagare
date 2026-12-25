package sources

import (
	"net"
	"net/netip"
	"os"
	"strings"
)

const proxyBypassHintText = "检测到本地代理环境变量。BT/P2P 流量建议在代理工具中绕过（不要代理监听端口或 P2P 连接），以免影响连接速度或消耗代理流量。"

var proxyEnvVars = []string{
	"HTTP_PROXY",
	"http_proxy",
	"HTTPS_PROXY",
	"https_proxy",
	"ALL_PROXY",
	"all_proxy",
}

// TorrentDiagnostics 描述本机磁力网络环境的本地诊断结果（无外网请求、无阻塞）。
type TorrentDiagnostics struct {
	IPv6Available   bool   `json:"ipv6Available"`
	ProxyDetected   bool   `json:"proxyDetected"`
	ProxyBypassHint string `json:"proxyBypassHint"`
}

type diagnosticsProbe struct {
	interfaceAddrs func() ([]net.Addr, error)
	getenv         func(string) string
}

var defaultDiagnostics = detectDiagnostics

func defaultDiagnosticsProbe() diagnosticsProbe {
	return diagnosticsProbe{
		interfaceAddrs: upNonLoopbackAddrs,
		getenv:         os.Getenv,
	}
}

func detectDiagnostics() TorrentDiagnostics {
	return defaultDiagnosticsProbe().detect()
}

func (p diagnosticsProbe) detect() TorrentDiagnostics {
	var diag TorrentDiagnostics
	if p.interfaceAddrs != nil {
		if addrs, err := p.interfaceAddrs(); err == nil {
			diag.IPv6Available = hasPublicIPv6(addrs)
		}
	}
	if p.getenv != nil {
		for _, key := range proxyEnvVars {
			if strings.TrimSpace(p.getenv(key)) != "" {
				diag.ProxyDetected = true
				diag.ProxyBypassHint = proxyBypassHintText
				break
			}
		}
	}
	return diag
}

// upNonLoopbackAddrs 只收集已启用且非回环网卡上的地址，避免把 down 网卡上的残留地址误报为可用。
func upNonLoopbackAddrs() ([]net.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return net.InterfaceAddrs()
	}
	var out []net.Addr
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		out = append(out, addrs...)
	}
	return out, nil
}

func hasPublicIPv6(addrs []net.Addr) bool {
	for _, a := range addrs {
		ip := addrIP(a)
		if ip == nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		if addr.Is6() && !addr.Is4In6() && addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLinkLocalUnicast() && !addr.IsLoopback() {
			return true
		}
	}
	return false
}

func addrIP(a net.Addr) net.IP {
	switch v := a.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	default:
		return nil
	}
}
