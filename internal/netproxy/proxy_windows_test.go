//go:build windows

package netproxy

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowsRegistryProxyCacheAndOverride(t *testing.T) {
	prevReader, prevNow := winProxyReader, winProxyNow
	t.Cleanup(func() {
		winProxyMu.Lock()
		winProxyReader, winProxyNow = prevReader, prevNow
		winProxyCached = winProxySnapshot{}
		winProxyFetchedAt = time.Time{}
		winProxyMu.Unlock()
	})

	var reads atomic.Int32
	cur := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	winProxyMu.Lock()
	winProxyCached = winProxySnapshot{}
	winProxyFetchedAt = time.Time{}
	winProxyNow = func() time.Time { return cur }
	winProxyReader = func() winProxySnapshot {
		reads.Add(1)
		return winProxySnapshot{
			enabled:  true,
			server:   "http=127.0.0.1:8080;https=127.0.0.1:7897",
			override: "*.local;<local>",
		}
	}
	winProxyMu.Unlock()

	req, err := http.NewRequest(http.MethodGet, "https://s4.anilist.co/a.jpg", nil)
	require.NoError(t, err)
	u, err := platformProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "http://127.0.0.1:7897", u.String())
	assert.EqualValues(t, 1, reads.Load())

	// 30s 缓存期内不重复读注册表，且绕过列表生效
	bypassReq, err := http.NewRequest(http.MethodGet, "https://nas.local/a.jpg", nil)
	require.NoError(t, err)
	u, err = platformProxyForRequest(bypassReq)
	require.NoError(t, err)
	assert.Nil(t, u)
	assert.EqualValues(t, 1, reads.Load())

	// 超过 30s 重新读取注册表
	cur = cur.Add(winProxyCacheTTL + time.Second)
	u, err = platformProxyForRequest(req)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.EqualValues(t, 2, reads.Load())
}
