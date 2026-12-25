package sources

import (
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
)

func ipNet(cidr string) net.Addr {
	ip, network, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	return &net.IPNet{IP: ip, Mask: network.Mask}
}

func TestDiagnosticsIPv6Detection(t *testing.T) {
	cases := []struct {
		name  string
		addrs []net.Addr
		err   error
		want  bool
	}{
		{
			name:  "empty",
			addrs: nil,
			want:  false,
		},
		{
			name: "interface query error degrades to false",
			err:  errors.New("interface list unavailable"),
			want: false,
		},
		{
			name: "ipv4, loopback, link-local, unique-local and 4in6 are excluded",
			addrs: []net.Addr{
				ipNet("192.168.1.20/24"),
				ipNet("127.0.0.1/8"),
				ipNet("::1/128"),
				ipNet("fe80::1/64"),
				ipNet("fd12:3456:789a::1/64"),
				&net.IPAddr{IP: net.ParseIP("::ffff:203.0.113.10")},
			},
			want: false,
		},
		{
			name: "global unicast ipv6 is detected",
			addrs: []net.Addr{
				ipNet("192.168.1.20/24"),
				ipNet("fe80::1/64"),
				ipNet("2408:8207:1234:5678::1/64"),
			},
			want: true,
		},
		{
			name: "ipaddr global unicast ipv6 is detected",
			addrs: []net.Addr{
				&net.IPAddr{IP: net.ParseIP("2001:db8::42")},
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := diagnosticsProbe{
				interfaceAddrs: func() ([]net.Addr, error) { return tc.addrs, tc.err },
				getenv:         func(string) string { return "" },
			}
			got := probe.detect()
			assert.Equal(t, tc.want, got.IPv6Available)
			assert.False(t, got.ProxyDetected)
			assert.Empty(t, got.ProxyBypassHint)
		})
	}
}

func TestDiagnosticsProxyDetectionNeverLeaksCredentials(t *testing.T) {
	secretProxy := "http://alice:super-secret-password@127.0.0.1:7897"
	for _, key := range proxyEnvVars {
		t.Run(key, func(t *testing.T) {
			probe := diagnosticsProbe{
				interfaceAddrs: func() ([]net.Addr, error) { return nil, nil },
				getenv: func(name string) string {
					if name == key {
						return secretProxy
					}
					return ""
				},
			}
			got := probe.detect()
			assert.True(t, got.ProxyDetected)
			assert.NotEmpty(t, got.ProxyBypassHint)
			assert.NotContains(t, got.ProxyBypassHint, "alice")
			assert.NotContains(t, got.ProxyBypassHint, "super-secret-password")
			assert.NotContains(t, got.ProxyBypassHint, "127.0.0.1:7897")
			assert.NotContains(t, got.ProxyBypassHint, "http://")
		})
	}

	t.Run("whitespace proxy var is ignored", func(t *testing.T) {
		probe := diagnosticsProbe{
			interfaceAddrs: func() ([]net.Addr, error) { return nil, nil },
			getenv:         func(string) string { return "   " },
		}
		got := probe.detect()
		assert.False(t, got.ProxyDetected)
		assert.Empty(t, got.ProxyBypassHint)
	})
}
