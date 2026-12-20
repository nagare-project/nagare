//go:build darwin && !ios

package netproxy

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resetDarwinProxyTestState(t *testing.T) {
	t.Helper()
	prevReader, prevNow, prevExec := darwinProxyReader, darwinProxyNow, darwinProxyExec
	t.Cleanup(func() {
		darwinProxyMu.Lock()
		darwinProxyReader, darwinProxyNow, darwinProxyExec = prevReader, prevNow, prevExec
		darwinProxyCached = darwinProxySnapshot{}
		darwinProxyFetchedAt = time.Time{}
		darwinProxyMu.Unlock()
	})
	darwinProxyMu.Lock()
	darwinProxyCached = darwinProxySnapshot{}
	darwinProxyFetchedAt = time.Time{}
	darwinProxyMu.Unlock()
}

func TestParseDarwinProxyOutput(t *testing.T) {
	raw := `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
    2 : localhost
    3 : fe80::/10
  }
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 8080
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7897
  HTTPSProxy : ::1
  ProxyAutoConfigEnable : 0
  SOCKSEnable : 1
  SOCKSPort : 1080
  SOCKSProxy : [fd00::1]
  Scoped : <dictionary> {
    HTTPEnable : 0
    HTTPProxy : 10.0.0.99
  }
}`

	snap := parseDarwinProxyOutput(raw)
	assert.True(t, snap.httpEnabled)
	assert.Equal(t, "127.0.0.1", snap.httpHost)
	assert.Equal(t, "8080", snap.httpPort)
	assert.True(t, snap.httpsEnabled)
	assert.Equal(t, "::1", snap.httpsHost)
	assert.Equal(t, "7897", snap.httpsPort)
	assert.True(t, snap.socksEnabled)
	assert.Equal(t, "[fd00::1]", snap.socksHost)
	assert.Equal(t, "1080", snap.socksPort)
	assert.Equal(t, []string{"*.local", "169.254/16", "localhost", "fe80::/10"}, snap.exceptions)
}

func TestParseDarwinProxyOutputDisabledAndMissingPort(t *testing.T) {
	raw := `<dictionary> {
  HTTPEnable : 0
  HTTPPort : 8080
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  SOCKSEnable : 1
  SOCKSPort : 0
  SOCKSProxy : 127.0.0.1
}`
	snap := parseDarwinProxyOutput(raw)
	assert.False(t, snap.httpEnabled)
	assert.True(t, snap.httpsEnabled)
	assert.Empty(t, snap.httpsPort)
	assert.True(t, snap.socksEnabled)
	assert.Equal(t, "0", snap.socksPort)

	assert.Nil(t, buildDarwinProxyURL("http", snap.httpsHost, snap.httpsPort))
	assert.Nil(t, buildDarwinProxyURL("socks5h", snap.socksHost, snap.socksPort))
	assert.Nil(t, buildDarwinProxyURL("http", "alice:secret@127.0.0.1", "7897"))
	assert.Nil(t, buildDarwinProxyURL("ftp", "127.0.0.1", "21"))
}

func TestMatchDarwinExceptions(t *testing.T) {
	exceptions := []string{
		"*.local",
		"169.254/16",
		"10/8",
		"192.168.0.0/16",
		"fe80::/10",
		"localhost",
		"intranet.corp",
		"[::1]",
	}

	cases := []struct {
		rawURL string
		want   bool
	}{
		{"https://nas.local/a.jpg", true},
		{"https://a.b.local/a.jpg", true},
		{"https://local.example.com/a.jpg", false},
		{"http://169.254.169.254/latest/meta-data", true},
		{"http://169.255.0.1/a", false},
		{"http://10.20.30.40/api", true},
		{"http://11.0.0.1/api", false},
		{"http://192.168.12.34:8080/x", true},
		{"http://192.169.12.34/x", false},
		{"http://[fe80::1]/x", true},
		{"http://[fe80::1%25en0]/x", true},
		{"http://[2001:db8::1]/x", false},
		{"http://localhost:8590/api", true},
		{"https://INTRANET.CORP/login", true},
		{"https://sub.intranet.corp/login", false},
		{"http://[::1]:8080/", true},
		{"https://s4.anilist.co/file/a.jpg", false},
	}

	for _, tc := range cases {
		t.Run(tc.rawURL, func(t *testing.T) {
			u, err := url.Parse(tc.rawURL)
			require.NoError(t, err)
			assert.Equal(t, tc.want, matchDarwinExceptions(u, exceptions))
		})
	}
}

func TestDarwinProxySchemeRoutingAndSOCKSFallback(t *testing.T) {
	resetDarwinProxyTestState(t)

	cases := []struct {
		name   string
		scutil string
		reqURL string
		want   string
	}{
		{
			name: "HTTPS 匹配 HTTPSProxy",
			scutil: `<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : 8080
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 7897
}`,
			reqURL: "https://s4.anilist.co/a.jpg",
			want:   "http://127.0.0.1:7897",
		},
		{
			name: "HTTP 匹配 HTTPProxy",
			scutil: `<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : 8080
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 7897
}`,
			reqURL: "http://example.com/a.jpg",
			want:   "http://127.0.0.1:8080",
		},
		{
			name: "仅启用 HTTP 时 HTTPS 不混用 HTTPProxy",
			scutil: `<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : 8080
  HTTPSEnable : 0
}`,
			reqURL: "https://s4.anilist.co/a.jpg",
			want:   "",
		},
		{
			name: "缺失 HTTPS 时回退 SOCKS",
			scutil: `<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : 8080
  HTTPSEnable : 0
  SOCKSEnable : 1
  SOCKSProxy : 127.0.0.1
  SOCKSPort : 1080
}`,
			reqURL: "https://s4.anilist.co/a.jpg",
			want:   "socks5h://127.0.0.1:1080",
		},
		{
			name: "HTTPS 端口缺失时回退 SOCKS",
			scutil: `<dictionary> {
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  SOCKSEnable : 1
  SOCKSProxy : ::1
  SOCKSPort : 1080
}`,
			reqURL: "https://s4.anilist.co/a.jpg",
			want:   "socks5h://[::1]:1080",
		},
		{
			name: "IPv6 HTTPS 代理主机通过 net.JoinHostPort 构造",
			scutil: `<dictionary> {
  HTTPSEnable : 1
  HTTPSProxy : ::1
  HTTPSPort : 7897
}`,
			reqURL: "https://s4.anilist.co/a.jpg",
			want:   "http://[::1]:7897",
		},
		{
			name: "命中 ExceptionsList 返回直连",
			scutil: `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
    2 : 10/8
    3 : intranet.example
  }
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 7897
}`,
			reqURL: "https://10.0.0.5/api",
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := parseDarwinProxyOutput(tc.scutil)
			darwinProxyMu.Lock()
			darwinProxyCached = darwinProxySnapshot{}
			darwinProxyFetchedAt = time.Time{}
			darwinProxyReader = func() darwinProxySnapshot { return snap }
			darwinProxyMu.Unlock()

			req, err := http.NewRequest(http.MethodGet, tc.reqURL, nil)
			require.NoError(t, err)
			u, err := platformProxyForRequest(req)
			require.NoError(t, err)
			if tc.want == "" {
				assert.Nil(t, u)
				return
			}
			require.NotNil(t, u)
			assert.Equal(t, tc.want, u.String())
		})
	}
}

func TestDarwinProxyCacheHitAndExpiration(t *testing.T) {
	resetDarwinProxyTestState(t)

	var reads atomic.Int32
	cur := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	darwinProxyMu.Lock()
	darwinProxyNow = func() time.Time { return cur }
	darwinProxyReader = func() darwinProxySnapshot {
		reads.Add(1)
		return parseDarwinProxyOutput(`<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 7897
}`)
	}
	darwinProxyMu.Unlock()

	req, err := http.NewRequest(http.MethodGet, "https://s4.anilist.co/a.jpg", nil)
	require.NoError(t, err)
	u, err := platformProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "http://127.0.0.1:7897", u.String())
	assert.EqualValues(t, 1, reads.Load())

	// 30s 缓存期内命中缓存且绕过列表生效
	cur = cur.Add(29 * time.Second)
	bypassReq, err := http.NewRequest(http.MethodGet, "https://nas.local/a.jpg", nil)
	require.NoError(t, err)
	u, err = platformProxyForRequest(bypassReq)
	require.NoError(t, err)
	assert.Nil(t, u)
	assert.EqualValues(t, 1, reads.Load())

	// 超过 30s 后过期刷新
	cur = cur.Add(2 * time.Second)
	u, err = platformProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.EqualValues(t, 2, reads.Load())
}

func TestDarwinProxyCommandFailureAndEmptyOutputFallbackDirect(t *testing.T) {
	resetDarwinProxyTestState(t)

	darwinProxyMu.Lock()
	darwinProxyReader = readDarwinSystemProxy
	darwinProxyExec = func(ctx context.Context) ([]byte, error) {
		_, hasDeadline := ctx.Deadline()
		assert.True(t, hasDeadline)
		return nil, errors.New("scutil failed: secret-token")
	}
	darwinProxyMu.Unlock()

	req, err := http.NewRequest(http.MethodGet, "https://s4.anilist.co/a.jpg", nil)
	require.NoError(t, err)
	u, err := platformProxyForRequest(req)
	require.NoError(t, err)
	assert.Nil(t, u)

	// 空输出同样静默回退直连
	darwinProxyMu.Lock()
	darwinProxyCached = darwinProxySnapshot{}
	darwinProxyFetchedAt = time.Time{}
	darwinProxyExec = func(context.Context) ([]byte, error) {
		return []byte("   \n"), nil
	}
	darwinProxyMu.Unlock()

	u, err = platformProxyForRequest(req)
	require.NoError(t, err)
	assert.Nil(t, u)
}
