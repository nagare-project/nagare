package netproxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		reqScheme string
		want      string
		wantErr   bool
	}{
		{
			name:      "单地址默认补 http",
			raw:       "127.0.0.1:7897",
			reqScheme: "https",
			want:      "http://127.0.0.1:7897",
		},
		{
			name:      "单地址保留显式 socks5h",
			raw:       "socks5h://127.0.0.1:1080",
			reqScheme: "https",
			want:      "socks5h://127.0.0.1:1080",
		},
		{
			name:      "分协议精确匹配 https",
			raw:       "http=127.0.0.1:8080;https=127.0.0.1:8443",
			reqScheme: "https",
			want:      "http://127.0.0.1:8443",
		},
		{
			name:      "分协议保留显式 http 前缀",
			raw:       "http=http://127.0.0.1:8080; https=http://127.0.0.1:7897",
			reqScheme: "https",
			want:      "http://127.0.0.1:7897",
		},
		{
			name:      "分协议只有 http 时不得混当 https",
			raw:       "http=127.0.0.1:8080",
			reqScheme: "https",
			want:      "",
		},
		{
			name:      "分协议 socks 转 socks5h",
			raw:       "socks=127.0.0.1:1080",
			reqScheme: "https",
			want:      "socks5h://127.0.0.1:1080",
		},
		{
			name:      "分协议缺失 https 时回退 socks",
			raw:       "http=127.0.0.1:8080;socks=127.0.0.1:1080",
			reqScheme: "https",
			want:      "socks5h://127.0.0.1:1080",
		},
		{
			name:      "分协议 socks 显式 socks:// 归一为 socks5h://",
			raw:       "socks=socks://127.0.0.1:1080",
			reqScheme: "https",
			want:      "socks5h://127.0.0.1:1080",
		},
		{
			name:      "拒绝非法协议且不回显凭据",
			raw:       "ftp://alice:supersecret@127.0.0.1:21",
			reqScheme: "https",
			wantErr:   true,
		},
		{
			name:      "拒绝无主机名",
			raw:       "http://:7897",
			reqScheme: "https",
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := parseWindowsProxyServer(tc.raw, tc.reqScheme)
			if tc.wantErr {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "supersecret")
				assert.NotContains(t, err.Error(), "alice")
				return
			}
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

func TestMatchProxyOverride(t *testing.T) {
	const override = " ; <local> ; *.local ; 192.168.* ; 127.0.0.1 ; [::1] ; localhost ; 10.0.0.1:8443 ; http://*.internal ; "

	cases := []struct {
		rawURL string
		want   bool
	}{
		{"https://intranet/cover.jpg", true},
		{"https://localhost/cover.jpg", true},
		{"https://localhost:8590/cover.jpg", true},
		{"https://127.0.0.1/cover.jpg", true},
		{"https://127.0.0.1:8590/cover.jpg", true},
		{"https://[::1]/cover.jpg", true},
		{"https://[::1]:8443/cover.jpg", true},
		{"https://nas.local/cover.jpg", true},
		{"https://a.b.local/cover.jpg", true},
		{"https://192.168.1.50/cover.jpg", true},
		{"https://10.0.0.1:8443/cover.jpg", true},
		{"https://10.0.0.1:9443/cover.jpg", false},
		{"http://app.internal/cover.jpg", true},
		{"https://app.internal/cover.jpg", false},
		{"https://s4.anilist.co/file/anilistcdn/media/a.jpg", false},
		{"https://local.example.com/a.jpg", false},
		{"https://192.169.1.1/a.jpg", false},
	}

	for _, tc := range cases {
		t.Run(tc.rawURL, func(t *testing.T) {
			u, err := url.Parse(tc.rawURL)
			require.NoError(t, err)
			assert.Equal(t, tc.want, matchProxyOverride(u, override))
		})
	}
}

func TestProxyForRequestEnvironmentAndNoProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7897")
	t.Setenv("NO_PROXY", "bypass.example")

	req, err := http.NewRequest(http.MethodGet, "https://s4.anilist.co/a.jpg", nil)
	require.NoError(t, err)
	u, err := ProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "http://127.0.0.1:7897", u.String())

	bypassReq, err := http.NewRequest(http.MethodGet, "https://bypass.example/a.jpg", nil)
	require.NoError(t, err)
	u, err = ProxyForRequest(bypassReq)
	require.NoError(t, err)
	assert.Nil(t, u)

	// 验证不支持的代理 scheme 与环境变量解析错误均被拒绝且脱敏
	prev := envProxyFunc
	t.Cleanup(func() { envProxyFunc = prev })

	ftpURL, err := url.Parse("ftp://alice:supersecret@127.0.0.1:21")
	require.NoError(t, err)
	envProxyFunc = func(*http.Request) (*url.URL, error) { return ftpURL, nil }
	_, err = ProxyForRequest(req)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "supersecret")
	assert.NotContains(t, err.Error(), "alice")

	envProxyFunc = func(*http.Request) (*url.URL, error) {
		return nil, errors.New("invalid proxy http://bob:pw999@127.0.0.1:7897")
	}
	_, err = ProxyForRequest(req)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "pw999")
	assert.NotContains(t, err.Error(), "bob")
}

func TestAllProxyEnvDoesNotBlockPlatformProxyFallback(t *testing.T) {
	prevEnv, prevPlatform := envProxyFunc, platformProxyFunc
	t.Cleanup(func() {
		envProxyFunc = prevEnv
		platformProxyFunc = prevPlatform
	})

	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1080")

	fallbackURL, err := url.Parse("http://127.0.0.1:7897")
	require.NoError(t, err)
	envProxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	platformProxyFunc = func(*http.Request) (*url.URL, error) { return fallbackURL, nil }

	req, err := http.NewRequest(http.MethodGet, "https://s4.anilist.co/a.jpg", nil)
	require.NoError(t, err)

	// 仅设 ALL_PROXY（net/http.ProxyFromEnvironment 不读它）时，不得阻断平台代理回退
	u, err := ProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "http://127.0.0.1:7897", u.String())

	// 仅设 HTTP_PROXY 时，对 https 请求同样不阻断平台代理回退
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:8080")
	u, err = ProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "http://127.0.0.1:7897", u.String())

	// 当 HTTPS_PROXY 已设但命中 NO_PROXY（envProxyFunc 返回 nil）时，应尊重绕过，不回退平台代理
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8443")
	u, err = ProxyForRequest(req)
	require.NoError(t, err)
	assert.Nil(t, u)
}

func TestSanitizeErrorStripsNestedCredentialsAndPreservesContextSentinels(t *testing.T) {
	proxyURL, err := url.Parse("http://alice:super%40secret@127.0.0.1:7897")
	require.NoError(t, err)

	nested := &url.Error{
		Op:  "Get",
		URL: "https://s4.anilist.co/cover.jpg",
		Err: &url.Error{
			Op:  "proxyconnect",
			URL: proxyURL.String(),
			Err: fmt.Errorf("dial failed via %s (auth alice:super@secret)", proxyURL.String()),
		},
	}
	sanitized := SanitizeError(nested, proxyURL)
	require.Error(t, sanitized)
	assert.NotContains(t, sanitized.Error(), "alice")
	assert.NotContains(t, sanitized.Error(), "super@secret")
	assert.NotContains(t, sanitized.Error(), "super%40secret")
	assert.NotContains(t, sanitized.Error(), "s4.anilist.co")

	assert.ErrorIs(t, SanitizeError(&url.Error{Op: "Get", URL: "https://x", Err: context.Canceled}, proxyURL), context.Canceled)
	assert.ErrorIs(t, SanitizeError(&url.Error{Op: "Get", URL: "https://x", Err: context.DeadlineExceeded}, proxyURL), context.DeadlineExceeded)
	assert.Nil(t, SanitizeError(nil, proxyURL))
	assert.NotContains(t, SanitizeError(errors.New("connect http://bob:pw123@10.0.0.2:8080 failed"), nil).Error(), "pw123")
}
