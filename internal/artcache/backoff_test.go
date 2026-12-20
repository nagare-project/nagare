package artcache

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestURLBackoffEscalationPermanent404AndBoundedEviction(t *testing.T) {
	b := newBackoffState()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	const u = "https://cdn.example/transient.jpg"
	for i, want := range []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		b.recordURLFailure(u, false, now)
		assert.False(t, b.checkURL(u, now.Add(want-time.Second)), "step %d should still be in cooldown", i)
		assert.True(t, b.checkURL(u, now.Add(want)), "step %d should expire at %v", i, want)
		now = now.Add(want)
	}
	b.recordURLSuccess(u)
	b.recordURLFailure(u, false, now)
	assert.True(t, b.checkURL(u, now.Add(2*time.Minute)), "after success backoff should reset to 2m")

	const gone = "https://cdn.example/missing.jpg"
	b.recordURLFailure(gone, true, now)
	assert.False(t, b.checkURL(gone, now.Add(29*time.Minute)))
	assert.True(t, b.checkURL(gone, now.Add(30*time.Minute)))

	// 容量上限淘汰最旧条目
	b2 := newBackoffState()
	for i := 0; i < maxNegativeEntries+10; i++ {
		b2.recordURLFailure(fmt.Sprintf("https://cdn.example/%d.jpg", i), true, now)
	}
	assert.Equal(t, maxNegativeEntries, len(b2.urls))
	assert.True(t, b2.checkURL("https://cdn.example/0.jpg", now), "最早条目应被淘汰")
	assert.False(t, b2.checkURL(fmt.Sprintf("https://cdn.example/%d.jpg", maxNegativeEntries+9), now), "最新条目应保留")
}

func TestHostCircuitBreakerThresholdAndSingleProbeCAS(t *testing.T) {
	var mode atomic.Int32 // 0=500, 1=block-then-200, 2=block-then-500, 3=block-until-cancel
	var hits atomic.Int32
	probeEntered := make(chan struct{}, 8)
	probeRelease := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch mode.Load() {
		case 0:
			http.Error(w, "boom", http.StatusInternalServerError)
		case 1:
			probeEntered <- struct{}{}
			<-probeRelease
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case 2:
			probeEntered <- struct{}{}
			<-probeRelease
			http.Error(w, "still down", http.StatusBadGateway)
		case 3:
			probeEntered <- struct{}{}
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curNow = curNow.Add(d)
		nowMu.Unlock()
	}

	// 连续 4 次不同 URL 的 500 触发主机 90s 熔断
	for i := 0; i < hostFailureThreshold; i++ {
		_, err := c.getUnvalidated(context.Background(), fmt.Sprintf("%s/fail-%d.png", srv.URL, i))
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrCooldown)
	}
	require.EqualValues(t, hostFailureThreshold, hits.Load())

	// 熔断期内新 URL 直接返回 ErrCooldown，不打上游
	_, err := c.getUnvalidated(context.Background(), srv.URL+"/blocked.png")
	require.ErrorIs(t, err, ErrCooldown)
	require.EqualValues(t, hostFailureThreshold, hits.Load())

	// 90s 到期：先验证半开探针被调用方取消时复位 halfOpenProbing
	advance(hostBreakDuration)
	mode.Store(3)
	cancelCtx, cancelProbe := context.WithCancel(context.Background())
	probeDone := make(chan error, 1)
	go func() {
		_, e := c.getUnvalidated(cancelCtx, srv.URL+"/probe-cancel.png")
		probeDone <- e
	}()
	<-probeEntered
	// 探针在途时，其他并发请求必须被拦下返回 ErrCooldown
	_, err = c.getUnvalidated(context.Background(), srv.URL+"/concurrent-while-cancel-probe.png")
	require.ErrorIs(t, err, ErrCooldown)
	cancelProbe()
	require.ErrorIs(t, <-probeDone, context.Canceled)
	// 等后台 flight 完成 finishHost(hostOutcomeCanceled)
	require.Eventually(t, func() bool {
		c.backoff.mu.Lock()
		defer c.backoff.mu.Unlock()
		hc := c.backoff.hosts[hostKey(srv.URL)]
		return hc != nil && !hc.halfOpenProbing
	}, time.Second, 5*time.Millisecond)

	// 再次半开探测且失败：并发 6 个请求只放行 1 个，失败后重新熔断 90s
	mode.Store(2)
	hitsBefore := hits.Load()
	const burst = 6
	errs := make([]error, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = c.getUnvalidated(context.Background(), fmt.Sprintf("%s/probe-fail-%d.png", srv.URL, i))
		}(i)
	}
	<-probeEntered
	// 等待其余 5 个都拿完 ErrCooldown
	time.Sleep(30 * time.Millisecond)
	close(probeRelease)
	wg.Wait()

	assert.EqualValues(t, hitsBefore+1, hits.Load(), "半开到期并发必须严格单飞 CAS 只放行 1 个探针")
	var cooldownCount, upstreamErrCount int
	for _, e := range errs {
		if e != nil && assert.Error(t, e) {
			if e == ErrCooldown {
				cooldownCount++
			} else {
				upstreamErrCount++
			}
		}
	}
	assert.Equal(t, burst-1, cooldownCount)
	assert.Equal(t, 1, upstreamErrCount)

	// 探针失败后重新进入 90s 熔断
	_, err = c.getUnvalidated(context.Background(), srv.URL+"/reopened.png")
	require.ErrorIs(t, err, ErrCooldown)

	// 再过 90s 探针成功：清除熔断，后续请求恢复正常
	advance(hostBreakDuration)
	probeRelease = make(chan struct{})
	mode.Store(1)
	probeOK := make(chan error, 1)
	go func() {
		_, e := c.getUnvalidated(context.Background(), srv.URL+"/probe-ok.png")
		probeOK <- e
	}()
	<-probeEntered
	// 探测中并发请求依然返回 ErrCooldown
	_, err = c.getUnvalidated(context.Background(), srv.URL+"/during-ok-probe.png")
	require.ErrorIs(t, err, ErrCooldown)
	close(probeRelease)
	require.NoError(t, <-probeOK)

	// 熔断已清除：新请求正常成功
	probeRelease = make(chan struct{})
	close(probeRelease)
	_, err = c.getUnvalidated(context.Background(), srv.URL+"/after-recovery.png")
	require.NoError(t, err)
}

func TestLeaderCancelDoesNotPoisonFollower(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		close(entered)
		select {
		case <-release:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	target := srv.URL + "/shared.png"

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := c.getUnvalidated(leaderCtx, target)
		leaderErr <- err
	}()
	<-entered

	followerPath := make(chan string, 1)
	followerErr := make(chan error, 1)
	go func() {
		p, err := c.getUnvalidated(context.Background(), target)
		followerPath <- p
		followerErr <- err
	}()

	// 精准等待 follower 进入同一个 inflight（waiters == 2）
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		fl := c.inflight[target]
		return fl != nil && fl.waiters == 2
	}, time.Second, 5*time.Millisecond)

	// leader 提前取消：不得中止下载，不得写负缓存
	cancelLeader()
	require.ErrorIs(t, <-leaderErr, context.Canceled)

	// 放行上游响应：follower 必须拿到完整落盘文件
	close(release)
	require.NoError(t, <-followerErr)
	got, err := os.ReadFile(<-followerPath)
	require.NoError(t, err)
	assert.Equal(t, pngBytes, got)
	assert.EqualValues(t, 1, hits.Load())
	assert.True(t, c.backoff.checkURL(target, c.now()), "leader 取消不得污染 URL 负缓存")
}

func TestAllWaitersCancelAbortsDownloadWithoutNegativeCache(t *testing.T) {
	entered := make(chan struct{})
	aborted := make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			close(entered)
			<-r.Context().Done()
			close(aborted)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	target := srv.URL + "/abort-me.png"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.getUnvalidated(ctx, target)
		done <- err
	}()

	<-entered
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	select {
	case <-aborted:
	case <-time.After(time.Second):
		t.Fatal("所有等待者退出后上游下载应及时中止")
	}

	// 立即重下同 URL：不得被负缓存或熔断拦下
	p, err := c.getUnvalidated(context.Background(), target)
	require.NoError(t, err)
	require.FileExists(t, p)
	assert.EqualValues(t, 2, hits.Load())
}

func TestBoundedFetchSemaphoreAndWaitCancelNoBackoff(t *testing.T) {
	var inFlight, peak atomic.Int32
	entered := make(chan struct{}, maxConcurrentFetches+2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cur := inFlight.Add(1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil

	var wg sync.WaitGroup
	for i := 0; i < maxConcurrentFetches; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := c.getUnvalidated(context.Background(), fmt.Sprintf("%s/slot-%d.png", srv.URL, i))
			assert.NoError(t, err)
		}(i)
	}
	for i := 0; i < maxConcurrentFetches; i++ {
		<-entered
	}

	// 信号量已满：第 7 个请求在等待信号量时取消，不计负缓存
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancelWait()
	blockedURL := srv.URL + "/queued-7.png"
	_, err := c.getUnvalidated(waitCtx, blockedURL)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.EqualValues(t, maxConcurrentFetches, peak.Load(), "并发出站不得超过信号量上限")
	assert.True(t, c.backoff.checkURL(blockedURL, c.now()), "等信号量取消不得记入负缓存")

	close(release)
	wg.Wait()

	// 信号量释放后第 7 个 URL 正常成功
	_, err = c.getUnvalidated(context.Background(), blockedURL)
	require.NoError(t, err)
}

func TestMirrorRewriteValidation(t *testing.T) {
	const mirror = "https://animegoclub.com/img/anilist/"

	got, ok := rewriteAnilistMirror(
		"https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx154587-n1fmjQv4JHYl.jpg",
		defaultAnilistPrefix, mirror,
	)
	require.True(t, ok)
	assert.Equal(t, mirror+"media/anime/cover/large/bx154587-n1fmjQv4JHYl.jpg", got)

	for _, bad := range []string{
		"https://s4.anilist.co/file/anilistcdn/../secret.jpg",
		"https://s4.anilist.co/file/anilistcdn/media/a..b.jpg",
		"https://s4.anilist.co/file/anilistcdn/media/a.jpg?foo=1",
		"https://s4.anilist.co/file/anilistcdn/media/a.jpg#frag",
		"https://s4.anilist.co/file/anilistcdn/media/%2e%2e/a.jpg",
		"https://s4.anilist.co/file/anilistcdn//media/a.jpg",
		"https://s4.anilist.co/file/anilistcdn/media/a.jpg/",
		"https://s4.anilist.co/file/anilistcdn/media/a%20b.jpg",
		"https://s4.anilist.co/other/a.jpg",
		"https://artworks.thetvdb.com/banners/a.jpg",
	} {
		_, ok := rewriteAnilistMirror(bad, defaultAnilistPrefix, mirror)
		assert.False(t, ok, "非法或非白名单路径不得走镜像: %s", bad)
	}

	c := newTestCache(t)
	c.SetAnilistMirror("http://insecure.example/img/")
	assert.Empty(t, c.mirrorBase, "非 https 镜像前缀必须被忽略")
	c.SetAnilistMirror("https://animegoclub.com/img/anilist")
	assert.Equal(t, "https://animegoclub.com/img/anilist/", c.mirrorBase)
}

func TestMirror404FallsBackWithoutPollutingCircuitOrURLBackoff(t *testing.T) {
	var mirrorHits, originHits atomic.Int32
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		if r.URL.Path == "/img/anilist/media/hit.png" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer mirrorSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer originSrv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	c.anilistPrefix = originSrv.URL + "/file/anilistcdn/"
	c.mirrorBase = mirrorSrv.URL + "/img/anilist/"

	// 连续 5 张在镜像返回 404 的图都回退原站成功，且按原 URL 落盘
	for i := 0; i < hostFailureThreshold+1; i++ {
		rawURL := fmt.Sprintf("%s/file/anilistcdn/media/miss-%d.png", originSrv.URL, i)
		p, err := c.getUnvalidated(context.Background(), rawURL)
		require.NoError(t, err)
		assert.Equal(t, c.Path(rawURL), p, "缓存键必须始终保持原 URL")
		assert.True(t, c.backoff.checkURL(rawURL, c.now()))
	}
	assert.EqualValues(t, hostFailureThreshold+1, mirrorHits.Load())
	assert.EqualValues(t, hostFailureThreshold+1, originHits.Load())

	// 镜像未因 404 被熔断：第 6 张命中镜像的图直接由镜像返回，不打原站
	hitURL := originSrv.URL + "/file/anilistcdn/media/hit.png"
	p, err := c.getUnvalidated(context.Background(), hitURL)
	require.NoError(t, err)
	assert.Equal(t, c.Path(hitURL), p)
	assert.EqualValues(t, hostFailureThreshold+2, mirrorHits.Load())
	assert.EqualValues(t, hostFailureThreshold+1, originHits.Load())
}

func TestMirrorCircuitOpenSkipsMirrorToOrigin(t *testing.T) {
	var mirrorHits, originHits atomic.Int32
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mirrorHits.Add(1)
		http.Error(w, "mirror 502", http.StatusBadGateway)
	}))
	defer mirrorSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer originSrv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	c.anilistPrefix = originSrv.URL + "/file/anilistcdn/"
	c.mirrorBase = mirrorSrv.URL + "/img/anilist/"

	for i := 0; i < hostFailureThreshold; i++ {
		rawURL := fmt.Sprintf("%s/file/anilistcdn/media/m502-%d.png", originSrv.URL, i)
		_, err := c.getUnvalidated(context.Background(), rawURL)
		require.NoError(t, err)
	}
	assert.EqualValues(t, hostFailureThreshold, mirrorHits.Load())
	assert.EqualValues(t, hostFailureThreshold, originHits.Load())

	// 镜像已熔断：下一张直接跳过镜像直连原站
	rawURL := originSrv.URL + "/file/anilistcdn/media/after-mirror-break.png"
	_, err := c.getUnvalidated(context.Background(), rawURL)
	require.NoError(t, err)
	assert.EqualValues(t, hostFailureThreshold, mirrorHits.Load(), "镜像熔断期间应跳过镜像")
	assert.EqualValues(t, hostFailureThreshold+1, originHits.Load())
}

func TestMirrorAndFallbackShareTotalFetchTimeout(t *testing.T) {
	var mirrorHits, originHits atomic.Int32
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		<-r.Context().Done()
	}))
	defer mirrorSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		<-r.Context().Done()
	}))
	defer originSrv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	c.fetchTimeout = 250 * time.Millisecond
	c.mirrorTimeout = 100 * time.Millisecond
	c.anilistPrefix = originSrv.URL + "/file/anilistcdn/"
	c.mirrorBase = mirrorSrv.URL + "/img/anilist/"

	start := time.Now()
	_, err := c.getUnvalidated(context.Background(), originSrv.URL+"/file/anilistcdn/media/slow.png")
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.EqualValues(t, 1, mirrorHits.Load())
	assert.EqualValues(t, 1, originHits.Load())
	assert.GreaterOrEqual(t, elapsed, 220*time.Millisecond)
	assert.Less(t, elapsed, 450*time.Millisecond, "镜像与回退必须共享单次 fetchTimeout 总预算")
}

func TestClearResetsNegativeCacheAndCircuitBreaker(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil
	target := srv.URL + "/item.png"

	_, err := c.getUnvalidated(context.Background(), target)
	require.Error(t, err)
	_, err = c.getUnvalidated(context.Background(), target)
	require.ErrorIs(t, err, ErrCooldown)

	// 同时写入一条主机熔断记录
	c.backoff.hosts[hostKey(srv.URL)] = &hostCircuit{
		consecutiveFailures: hostFailureThreshold,
		openUntil:           c.now().Add(hostBreakDuration),
	}

	fail.Store(false)
	c.Clear()

	p, err := c.getUnvalidated(context.Background(), target)
	require.NoError(t, err)
	require.FileExists(t, p)
}

func TestResetBackoffRecoversCircuitBreakerAndNegativeCache(t *testing.T) {
	var failMode atomic.Bool
	failMode.Store(true)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/cached.png" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
			return
		}
		if failMode.Load() {
			if r.URL.Path == "/notfound.png" {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "upstream down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	c := newTestCache(t)
	c.hc.CheckRedirect = nil

	// 先落盘一张缓存文件，确认 ResetBackoff 不删除已有磁盘缓存
	cachedURL := srv.URL + "/cached.png"
	cachedPath, err := c.getUnvalidated(context.Background(), cachedURL)
	require.NoError(t, err)
	require.FileExists(t, cachedPath)

	// 404 记录 URL 负缓存
	notFoundURL := srv.URL + "/notfound.png"
	_, err = c.getUnvalidated(context.Background(), notFoundURL)
	require.Error(t, err)
	_, err = c.getUnvalidated(context.Background(), notFoundURL)
	require.ErrorIs(t, err, ErrCooldown)

	// 连续 502 触发主机熔断
	for i := 0; i < hostFailureThreshold; i++ {
		_, err = c.getUnvalidated(context.Background(), fmt.Sprintf("%s/502-%d.png", srv.URL, i))
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrCooldown)
	}
	// 新 URL 被主机熔断直接拦截
	blockedURL := srv.URL + "/blocked.png"
	_, err = c.getUnvalidated(context.Background(), blockedURL)
	require.ErrorIs(t, err, ErrCooldown)

	// 恢复上游并调用 ResetBackoff：主机熔断与 URL 负缓存立即恢复，磁盘缓存保留
	failMode.Store(false)
	c.ResetBackoff()

	require.FileExists(t, cachedPath)
	p1, err := c.getUnvalidated(context.Background(), blockedURL)
	require.NoError(t, err)
	require.FileExists(t, p1)

	p2, err := c.getUnvalidated(context.Background(), notFoundURL)
	require.NoError(t, err)
	require.FileExists(t, p2)
}
