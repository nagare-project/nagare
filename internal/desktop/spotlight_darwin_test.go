//go:build darwin && cgo && libmpv

package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withSpotlightHooks(
	t *testing.T,
	open func(uint64, string),
	searchRes func(uint64, uint64, string, string),
	epRes func(uint64, uint64, string, string),
	cancel func(uint64),
	focus func(),
) {
	t.Helper()
	origOpen := spotlightOpenFn
	origSearch := spotlightSearchResultFn
	origEp := spotlightEpisodesResultFn
	origCancel := spotlightCancelFn
	origFocus := spotlightFocusFn
	if open != nil {
		spotlightOpenFn = open
	}
	if searchRes != nil {
		spotlightSearchResultFn = searchRes
	}
	if epRes != nil {
		spotlightEpisodesResultFn = epRes
	}
	if cancel != nil {
		spotlightCancelFn = cancel
	}
	if focus != nil {
		spotlightFocusFn = focus
	}
	t.Cleanup(func() {
		spotlightOpenFn = origOpen
		spotlightSearchResultFn = origSearch
		spotlightEpisodesResultFn = origEp
		spotlightCancelFn = origCancel
		spotlightFocusFn = origFocus
	})
}

func TestDarwinSpotlightSupported(t *testing.T) {
	assert.True(t, SupportsDanmakuSpotlight())
}

func TestDarwinSpotlightPreCancelledContext(t *testing.T) {
	var opened atomic.Bool
	withSpotlightHooks(t,
		func(uint64, string) { opened.Store(true) },
		func(uint64, uint64, string, string) {},
		func(uint64, uint64, string, string) {},
		func(uint64) {},
		func() {},
	)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	pick, ok := PickDanmakuSource(ctx, DanmakuSpotlightRequest{})
	assert.False(t, ok)
	assert.Zero(t, pick.EpisodeID)
	assert.False(t, opened.Load())
}

func TestDarwinSpotlightFullSearchEpisodesAndPickFlow(t *testing.T) {
	openedTok := make(chan uint64, 1)
	searchGot := make(chan struct {
		reqID uint64
		json  string
		err   string
	}, 2)
	epGot := make(chan struct {
		reqID uint64
		json  string
		err   string
	}, 2)

	withSpotlightHooks(t,
		func(tok uint64, initialJSON string) {
			var p spotlightInitialPayload
			require.NoError(t, json.Unmarshal([]byte(initialJSON), &p))
			assert.Equal(t, "芙莉莲", p.InitialQuery)
			assert.Equal(t, int64(184300012), p.CurrentEpisodeID)
			openedTok <- tok
		},
		func(_ uint64, reqID uint64, raw, errMsg string) {
			searchGot <- struct {
				reqID uint64
				json  string
				err   string
			}{reqID: reqID, json: raw, err: errMsg}
		},
		func(_ uint64, reqID uint64, raw, errMsg string) {
			epGot <- struct {
				reqID uint64
				json  string
				err   string
			}{reqID: reqID, json: raw, err: errMsg}
		},
		func(uint64) {},
		func() {},
	)

	type result struct {
		pick DanmakuSpotlightPick
		ok   bool
	}
	done := make(chan result, 1)
	go func() {
		pick, ok := PickDanmakuSource(t.Context(), DanmakuSpotlightRequest{
			InitialQuery:     "  芙莉莲  ",
			CurrentEpisodeID: 184300012,
			Search: func(_ context.Context, kw string) ([]DanmakuSpotlightAnime, error) {
				if kw == "bad" {
					return nil, errors.New("网络异常")
				}
				return []DanmakuSpotlightAnime{
					{Title: "葬送的芙莉莲", DandanAnimeID: 18430, BgmID: 400602, Episodes: 28},
				}, nil
			},
			Episodes: func(_ context.Context, anime DanmakuSpotlightAnime) ([]DanmakuSpotlightEpisode, error) {
				assert.Equal(t, int64(18430), anime.DandanAnimeID)
				return []DanmakuSpotlightEpisode{
					{ID: 184300001, Num: "01", Title: "冒险的终点"},
					{ID: 184300012, Num: "12", Title: "真正的勇者"},
				}, nil
			},
		})
		done <- result{pick: pick, ok: ok}
	}()

	tok := <-openedTok

	// 1. 搜索失败返回中文错误信息
	handleSpotlightSearch(tok, 1, "bad")
	srErr := <-searchGot
	assert.Equal(t, uint64(1), srErr.reqID)
	assert.Equal(t, "网络异常", srErr.err)

	// 2. 搜索成功回填 JSON 数组
	handleSpotlightSearch(tok, 2, "芙莉莲")
	srOK := <-searchGot
	assert.Equal(t, uint64(2), srOK.reqID)
	assert.Empty(t, srOK.err)
	var animes []DanmakuSpotlightAnime
	require.NoError(t, json.Unmarshal([]byte(srOK.json), &animes))
	require.Len(t, animes, 1)
	assert.Equal(t, "葬送的芙莉莲", animes[0].Title)

	// 3. 选中番剧加载剧集列表
	handleSpotlightEpisodes(tok, 1, animes[0])
	erOK := <-epGot
	assert.Equal(t, uint64(1), erOK.reqID)
	assert.Empty(t, erOK.err)
	var eps []DanmakuSpotlightEpisode
	require.NoError(t, json.Unmarshal([]byte(erOK.json), &eps))
	require.Len(t, eps, 2)

	// 4. 点击第 1 集：返回最终选中结果并携带完整剧集缓存
	handleSpotlightFinish(tok, true, animes[0], 184300001)
	res := <-done
	require.True(t, res.ok)
	assert.Equal(t, int64(184300001), res.pick.EpisodeID)
	assert.Equal(t, int64(18430), res.pick.Anime.DandanAnimeID)
	require.Len(t, res.pick.Episodes, 2)
	assert.Equal(t, "01", res.pick.Episodes[0].Num)
}

func TestDarwinSpotlightConcurrentGuardFocusesExisting(t *testing.T) {
	openedTok := make(chan uint64, 1)
	var focused atomic.Int32

	withSpotlightHooks(t,
		func(tok uint64, _ string) { openedTok <- tok },
		func(uint64, uint64, string, string) {},
		func(uint64, uint64, string, string) {},
		func(uint64) {},
		func() { focused.Add(1) },
	)

	done := make(chan bool, 1)
	go func() {
		_, ok := PickDanmakuSource(t.Context(), DanmakuSpotlightRequest{})
		done <- ok
	}()

	tok := <-openedTok

	// 第二次并发打开直接聚焦已有卡片并立即返回 false
	_, ok := PickDanmakuSource(t.Context(), DanmakuSpotlightRequest{})
	assert.False(t, ok)
	assert.Equal(t, int32(1), focused.Load())

	handleSpotlightFinish(tok, false, DanmakuSpotlightAnime{}, 0)
	assert.False(t, <-done)
}

func TestDarwinSpotlightMidFlightCancelCancelsSearch(t *testing.T) {
	openedTok := make(chan uint64, 1)
	searchStarted := make(chan struct{})
	searchCtxDone := make(chan struct{})
	var cancelledTok atomic.Uint64

	withSpotlightHooks(t,
		func(tok uint64, _ string) { openedTok <- tok },
		func(uint64, uint64, string, string) {},
		func(uint64, uint64, string, string) {},
		func(tok uint64) { cancelledTok.Store(tok) },
		func() {},
	)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		_, ok := PickDanmakuSource(ctx, DanmakuSpotlightRequest{
			Search: func(sCtx context.Context, _ string) ([]DanmakuSpotlightAnime, error) {
				close(searchStarted)
				<-sCtx.Done()
				close(searchCtxDone)
				return nil, sCtx.Err()
			},
		})
		done <- ok
	}()

	tok := <-openedTok
	handleSpotlightSearch(tok, 1, "慢搜索")
	<-searchStarted

	// 外部会话结束取消 ctx：立即取消在途搜索并通知原生端收起卡片
	cancel()

	select {
	case ok := <-done:
		assert.False(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("PickDanmakuSource 未在 ctx 取消后及时返回")
	}
	select {
	case <-searchCtxDone:
	case <-time.After(2 * time.Second):
		t.Fatal("在途 Search ctx 未随 Spotlight 取消而释放")
	}
	assert.Equal(t, tok, cancelledTok.Load())
}

func TestDarwinSpotlightRealCGOCancelNoDeadlock(t *testing.T) {
	// 单测进程没有启动 NSApp run loop：真实 cgo 路径在 ctx 超时后必须立即返回，绝不死锁。
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		pick, ok := PickDanmakuSource(ctx, DanmakuSpotlightRequest{InitialQuery: "葬送的芙莉莲"})
		assert.Zero(t, pick.EpisodeID)
		done <- ok
	}()

	select {
	case ok := <-done:
		assert.False(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("真实 cgo PickDanmakuSource 在 ctx 取消后卡死")
	}
}
