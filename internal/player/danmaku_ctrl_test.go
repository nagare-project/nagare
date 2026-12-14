package player

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/mpv/mpvtest"
	"github.com/nagare-project/nagare/internal/store"
)

// dandanFakeClient 实现 AnimegoClient + dandanClient，供弹幕控制全链路测试使用。
type dandanFakeClient struct {
	mu sync.Mutex

	matchRes   animego.MatchResult
	matchErr   error
	matchCalls atomic.Int32

	commentsFn    func(ctx context.Context, episodeID int64) ([]danmaku.Comment, error)
	commentsCalls atomic.Int32

	searchFn    func(ctx context.Context, keyword string) ([]animego.DandanSearchResult, error)
	searchCalls atomic.Int32

	episodesFn    func(ctx context.Context, dandanAnimeID int64, bgmID int) (animego.DandanEpisodeList, error)
	episodesCalls atomic.Int32
}

func (c *dandanFakeClient) Match(_ context.Context, _ animego.MatchInput) (animego.MatchResult, error) {
	c.matchCalls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.matchRes, c.matchErr
}

func (c *dandanFakeClient) Comments(ctx context.Context, episodeID int64) ([]danmaku.Comment, error) {
	c.commentsCalls.Add(1)
	c.mu.Lock()
	fn := c.commentsFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, episodeID)
	}
	return nil, nil
}

func (c *dandanFakeClient) EnsureSubscription(context.Context, int) error { return nil }
func (c *dandanFakeClient) MarkWatched(context.Context, int, int) error   { return nil }
func (c *dandanFakeClient) LoggedIn() bool                                { return false }

func (c *dandanFakeClient) DandanSearch(ctx context.Context, keyword string) ([]animego.DandanSearchResult, error) {
	c.searchCalls.Add(1)
	c.mu.Lock()
	fn := c.searchFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, keyword)
	}
	return nil, nil
}

func (c *dandanFakeClient) DandanEpisodes(ctx context.Context, dandanAnimeID int64, bgmID int) (animego.DandanEpisodeList, error) {
	c.episodesCalls.Add(1)
	c.mu.Lock()
	fn := c.episodesFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, dandanAnimeID, bgmID)
	}
	return animego.DandanEpisodeList{}, nil
}

func pushUIEvent(t *testing.T, f *mpvtest.Fake, args ...string) {
	t.Helper()
	all := make([]any, 0, len(args)+1)
	all = append(all, "nagare-event")
	for _, a := range args {
		all = append(all, a)
	}
	f.Push(t, map[string]any{"event": "client-message", "args": all})
}

func latestUIState(t *testing.T, f *mpvtest.Fake) (uiState, bool) {
	t.Helper()
	cmds := f.CommandsWith("script-message-to", "nagare", "state")
	if len(cmds) == 0 {
		return uiState{}, false
	}
	last := cmds[len(cmds)-1]
	if len(last) < 4 {
		return uiState{}, false
	}
	raw, ok := last[3].(string)
	if !ok {
		return uiState{}, false
	}
	var st uiState
	require.NoError(t, json.Unmarshal([]byte(raw), &st))
	return st, true
}

func sampleComments(tag string) []danmaku.Comment {
	return []danmaku.Comment{
		{CID: 1, P: "10.0,1,16777215", Text: tag + "-a"},
		{CID: 2, P: "120.0,1,16777215", Text: tag + "-b"},
		{CID: 3, P: "600.0,5,16777215", Text: tag + "-c"},
	}
}

func TestDanmakuStyleLocalHotReloadAndReset(t *testing.T) {
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			BgmID:         400602,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap: map[int]animego.EpisodeRef{
				3: {DandanEpisodeID: 184300003, Title: "第3话"},
			},
		},
		commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
			return sampleComments("orig"), nil
		},
	}

	h := newWindowHarness(t, client)
	// 同时存在对白字幕轨(id=1)与弹幕轨(id=2)：热重载必须只重载 id=2，绝不碰 id=1。
	h.fake.SetProp("track-list", []map[string]any{
		{"id": 1, "type": "sub", "title": "简体中文", "external": false},
		{"id": 2, "type": "sub", "title": danmakuTrackTitle, "external": true},
	})
	_, pb := h.play(t)
	h.fake.PushProperty(t, "duration", 1440.0)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})

	require.Eventually(t, func() bool {
		return len(h.fake.CommandsWith("set_property", "secondary-sid", 2)) == 1
	}, 3*time.Second, 10*time.Millisecond)

	sess := pb.episode()
	beforeASS, err := os.ReadFile(sess.assTarget)
	require.NoError(t, err)
	assert.Contains(t, string(beforeASS), "orig-a")
	assert.Equal(t, int32(1), client.commentsCalls.Load())

	// 发送样式微调：持久化、零网络本地重渲染 ASS、通过 sub-remove 2 + sub-add 替换弹幕轨并重选 secondary-sid。
	pushUIEvent(t, h.fake, "danmaku-style", "50", "0.5", "64", "8.5")

	require.Eventually(t, func() bool {
		return len(h.fake.CommandsWith("sub-remove", 2)) == 1 &&
			len(h.fake.CommandsWith("set_property", "secondary-sid", 2)) == 2
	}, 3*time.Second, 10*time.Millisecond, "样式微调必须通过移除并重挂弹幕轨 id=2 完成热重载")

	assert.Empty(t, h.fake.CommandsWith("sub-remove", 1), "绝不能移除对白字幕轨 id=1")
	assert.Empty(t, h.fake.CommandsWith("sub-reload", 1), "绝不能重载对白字幕轨 id=1")
	assert.Equal(t, int32(1), client.commentsCalls.Load(), "样式微调必须零网络请求")

	cfg := h.st.PlayerConfig()
	require.NotNil(t, cfg.Danmaku)
	require.NotNil(t, cfg.Danmaku.Opacity)
	assert.Equal(t, 50, *cfg.Danmaku.Opacity)
	assert.InDelta(t, 0.5, *cfg.Danmaku.DisplayRatio, 1e-6)
	assert.Equal(t, 64, *cfg.Danmaku.FontSize)
	assert.InDelta(t, 8.5, *cfg.Danmaku.ScrollDur, 1e-6)

	styledASS, err := os.ReadFile(sess.assTarget)
	require.NoError(t, err)
	assert.NotEqual(t, string(beforeASS), string(styledASS), "ASS 文件应按新样式重新生成")
	assert.Contains(t, string(styledASS), "YCbCr Matrix: None")
	assert.Contains(t, string(styledASS), fmt.Sprintf("Style: Danmaku,%s,%d,", defaultDanmakuFont(runtime.GOOS), danmakuFontSizeToCanvasPx(64)))
	assert.Contains(t, string(styledASS), ",-1,0,0,0,100,100,0,0,1,1.8,0,7,0,0,0,1")

	// 恢复默认：清空 Danmaku 配置、零网络重渲染并推回默认状态 + toast。
	pushUIEvent(t, h.fake, "danmaku-reset")

	require.Eventually(t, func() bool {
		return len(h.fake.CommandsWith("sub-remove", 2)) == 2 &&
			len(h.fake.CommandsWith("set_property", "secondary-sid", 2)) == 3
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), client.commentsCalls.Load(), "恢复默认必须零网络请求")
	assert.Nil(t, h.st.PlayerConfig().Danmaku)

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil &&
			st.Danmaku.Opacity == danmakuDefaultOpacity &&
			st.Danmaku.Area == danmakuDefaultArea &&
			st.Danmaku.FontSize == danmakuDefaultFontSize &&
			st.Danmaku.ScrollDur == danmakuDefaultScrollDur
	}, 3*time.Second, 10*time.Millisecond)

	toasts := h.fake.CommandsWith("script-message-to", "nagare", "toast", "弹幕显示已恢复默认")
	assert.NotEmpty(t, toasts)

	resetASS, err := os.ReadFile(sess.assTarget)
	require.NoError(t, err)
	assert.Equal(t, string(beforeASS), string(resetASS), "恢复默认后 ASS 应与默认生成一致")
}

func TestDanmakuSourceSwitchPreservesProgressBindingAndRestoresVisibility(t *testing.T) {
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			BgmID:         400602,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap: map[int]animego.EpisodeRef{
				3: {DandanEpisodeID: 184300003, Title: "第3话"},
				4: {DandanEpisodeID: 184300004, Title: "第4话 魂眠之地"},
			},
		},
		commentsFn: func(_ context.Context, epID int64) ([]danmaku.Comment, error) {
			if epID == 184300004 {
				return []danmaku.Comment{
					{CID: 10, P: "100.0,1,16777215", Text: "ep4-danmaku-1"},
					{CID: 11, P: "105.0,1,16777215", Text: "ep4-danmaku-2"},
				}, nil
			}
			return sampleComments("ep3"), nil
		},
	}

	h := newWindowHarness(t, client)
	// 先模拟用户之前关掉了弹幕。
	_, err := h.st.UpdatePlayerConfig(func(c *store.PlayerConfig) { c.DanmakuHidden = true })
	require.NoError(t, err)
	h.fake.SetProp("track-list", []map[string]any{
		{"id": 1, "type": "sub", "title": "简体中文", "external": false},
		{"id": 2, "type": "sub", "title": danmakuTrackTitle, "external": true},
	})

	_, pb := h.play(t)
	h.fake.PushProperty(t, "duration", 1440.0)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	require.Eventually(t, func() bool {
		return len(h.fake.CommandsWith("set_property", "secondary-sub-visibility", false)) == 1
	}, 3*time.Second, 10*time.Millisecond)

	// 切换到第 4 集的弹幕源。
	pushUIEvent(t, h.fake, "danmaku-source", "184300004")

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && !st.Danmaku.Loading && st.Danmaku.EpisodeID == 184300004
	}, 3*time.Second, 10*time.Millisecond)

	// 必须只更新 DandanEpisodeID / EpisodeTitle，绝不改 AnilistID / Episode（保护看完回写）。
	sess := pb.episode()
	b := sess.bindingSnapshot()
	assert.Equal(t, 154587, b.AnilistID)
	assert.Equal(t, 3, b.Episode, "本地文件的集号绝不能被弹幕切源覆盖")
	assert.Equal(t, int64(184300004), b.DandanEpisodeID)
	assert.Equal(t, "第4话 魂眠之地", b.EpisodeTitle)

	persisted, ok := h.st.Binding(h.item.FileID)
	require.True(t, ok)
	assert.Equal(t, 154587, persisted.AnilistID)
	assert.Equal(t, 3, persisted.Episode)
	assert.Equal(t, int64(184300004), persisted.DandanEpisodeID)

	// 热重载弹幕轨 + 强制打开弹幕可见性。
	assert.NotEmpty(t, h.fake.CommandsWith("sub-remove", 2))
	assert.GreaterOrEqual(t, len(h.fake.CommandsWith("set_property", "secondary-sid", 2)), 2)
	assert.NotEmpty(t, h.fake.CommandsWith("set_property", "secondary-sub-visibility", true))
	assert.False(t, h.st.PlayerConfig().DanmakuHidden)

	st, ok := latestUIState(t, h.fake)
	require.True(t, ok)
	require.NotNil(t, st.Danmaku)
	assert.Equal(t, "第 4 集", st.Danmaku.EpLabel)
	assert.Equal(t, 2, st.Danmaku.Count)
	assert.Len(t, st.Danmaku.Heatmap, danmakuHeatmapBuckets)

	assData, err := os.ReadFile(sess.assTarget)
	require.NoError(t, err)
	assert.Contains(t, string(assData), "ep4-danmaku-1")
	assert.NotContains(t, string(assData), "ep3-a")
}

// 并发竞态回归测试：两次 danmaku-source 并发发起，第一个被通道卡住并在第二个完成后才返回；
// 验证过期的第一个响应绝不能覆盖较新的第二个响应（内存状态、磁盘 ASS、持久化 Binding 均保持第二个）。
func TestDanmakuSourceRaceStaleResponseDoesNotOverwriteNewer(t *testing.T) {
	ep1Started := make(chan struct{})
	ep1Release := make(chan struct{})
	ep1Done := make(chan struct{})

	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     100,
			DandanAnimeID: 1000,
			TitleChinese:  "竞态番",
			EpisodeMap: map[int]animego.EpisodeRef{
				3: {DandanEpisodeID: 100003, Title: "第3话"},
				4: {DandanEpisodeID: 100004, Title: "第4话"},
				5: {DandanEpisodeID: 100005, Title: "第5话"},
			},
		},
		commentsFn: func(_ context.Context, epID int64) ([]danmaku.Comment, error) {
			switch epID {
			case 100004:
				close(ep1Started)
				<-ep1Release
				defer close(ep1Done)
				return []danmaku.Comment{
					{CID: 41, P: "5.0,1,16777215", Text: "STALE-EP4"},
				}, nil
			case 100005:
				return []danmaku.Comment{
					{CID: 51, P: "5.0,1,16777215", Text: "FRESH-EP5-A"},
					{CID: 52, P: "15.0,1,16777215", Text: "FRESH-EP5-B"},
				}, nil
			default:
				return sampleComments("init"), nil
			}
		},
	}

	h := newWindowHarness(t, client)
	_, pb := h.play(t)
	h.fake.PushProperty(t, "duration", 1440.0)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	require.Eventually(t, func() bool {
		return h.m.Status().Danmaku.State == "ok"
	}, 3*time.Second, 10*time.Millisecond)

	// 1. 发起较早的 ep4 切源，并等待其真正进入 Comments 阻塞在通道上。
	pushUIEvent(t, h.fake, "danmaku-source", "100004")
	select {
	case <-ep1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("第一次 danmaku-source 未进入 Comments")
	}

	// 2. 在 ep4 仍在途时发起较新的 ep5 切源，等 ep5 彻底落定。
	pushUIEvent(t, h.fake, "danmaku-source", "100005")
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && !st.Danmaku.Loading && st.Danmaku.EpisodeID == 100005
	}, 3*time.Second, 10*time.Millisecond)

	// 3. 放行滞后的 ep4，并等待其 goroutine 完全退出。
	close(ep1Release)
	select {
	case <-ep1Done:
	case <-time.After(3 * time.Second):
		t.Fatal("滞后的 ep4 Comments 未返回")
	}
	require.True(t, waitTimeout(&h.m.resolving, 3*time.Second))

	// 4. 验证状态、磁盘 ASS 与 store Binding 全部保持 ep5，未被滞后的 ep4 覆盖。
	sess := pb.episode()
	assert.Equal(t, int64(100005), sess.bindingSnapshot().DandanEpisodeID)
	assert.Equal(t, 2, sess.danmakuInfo().Count)

	persisted, ok := h.st.Binding(h.item.FileID)
	require.True(t, ok)
	assert.Equal(t, int64(100005), persisted.DandanEpisodeID)

	assData, err := os.ReadFile(sess.assTarget)
	require.NoError(t, err)
	assert.Contains(t, string(assData), "FRESH-EP5-A")
	assert.NotContains(t, string(assData), "STALE-EP4")
}

func TestDanmakuLoadAllCachesFullEpisodesAcrossSessions(t *testing.T) {
	ep1, ep2 := 1, 2
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			BgmID:         400602,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap: map[int]animego.EpisodeRef{
				1: {DandanEpisodeID: 184300001, Title: "第1话"},
				3: {DandanEpisodeID: 184300003, Title: "第3话"},
			},
		},
		commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
			return sampleComments("ep3"), nil
		},
		episodesFn: func(_ context.Context, danID int64, bgmID int) (animego.DandanEpisodeList, error) {
			assert.Equal(t, int64(18430), danID)
			assert.Equal(t, 400602, bgmID)
			return animego.DandanEpisodeList{
				DandanAnimeID: 18430,
				BgmID:         400602,
				Title:         "葬送的芙莉莲",
				Episodes: []animego.DandanEpisode{
					{DandanEpisodeID: 184300001, Number: &ep1, RawEpisodeNumber: "1", Title: "冒险的终点"},
					{DandanEpisodeID: 184300002, Number: &ep2, RawEpisodeNumber: "2", Title: "哪怕不是魔法"},
					{DandanEpisodeID: 184309001, RawEpisodeNumber: "O1", Title: "OVA 特别篇"},
					{DandanEpisodeID: 184309002, RawEpisodeNumber: "S1", Title: "SP 短片"},
				},
			}, nil
		},
	}

	h := newWindowHarness(t, client)
	_, pb := h.play(t)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})

	// 初始匹配零额外请求就有正片剧集列表（排序并格式化为 "01", "03"）。
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && len(st.Danmaku.Episodes) == 2 && !st.Danmaku.AllLoaded
	}, 3*time.Second, 10*time.Millisecond)
	st, _ := latestUIState(t, h.fake)
	assert.Equal(t, []uiDanmakuEpisode{
		{ID: 184300001, Num: "01", Title: "第1话"},
		{ID: 184300003, Num: "03", Title: "第3话"},
	}, st.Danmaku.Episodes)
	assert.Equal(t, int32(0), client.episodesCalls.Load())

	// 点「载入全部剧集」：发起一次 DandanEpisodes 并缓存全集（含 O1 / S1）。
	pushUIEvent(t, h.fake, "danmaku-load-all")
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.AllLoaded && len(st.Danmaku.Episodes) == 4
	}, 3*time.Second, 10*time.Millisecond)
	st, _ = latestUIState(t, h.fake)
	assert.Equal(t, "O1", st.Danmaku.Episodes[2].Num)
	assert.Equal(t, "S1", st.Danmaku.Episodes[3].Num)
	assert.Equal(t, int32(1), client.episodesCalls.Load())

	// 再次在同一个会话点 load-all：直接 no-op，0 网络请求。
	pushUIEvent(t, h.fake, "danmaku-load-all")
	assert.Equal(t, int32(1), client.episodesCalls.Load())

	// 关掉窗口后用同一 Manager 重播该文件（走 store.Binding 缓存）：
	// Match 0 次，DandanEpisodes 0 次，且直接拿到全集缓存！
	h.fake.Quit(t)
	awaitWindowEnd(t, pb)

	h.fake = h.newFake(t)
	_, pb2 := h.play(t)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.AllLoaded && len(st.Danmaku.Episodes) == 4
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), client.matchCalls.Load(), "重播应命中 store.Binding 缓存")
	assert.Equal(t, int32(1), client.episodesCalls.Load(), "重播应命中 Manager 全集缓存，0 次 DandanEpisodes")

	// 新会话即使把 dmAllLoaded 设回 false 再点 load-all，也应命中 Manager.dmFullEpisodes，0 请求。
	sess2 := pb2.episode()
	sess2.mu.Lock()
	sess2.dmAllLoaded = false
	sess2.dmEpisodes = nil
	sess2.mu.Unlock()
	pushUIEvent(t, h.fake, "danmaku-load-all")
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.AllLoaded && len(st.Danmaku.Episodes) == 4
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), client.episodesCalls.Load())
}

func TestDanmakuSearchPromptAndPickAnimeEndToEnd(t *testing.T) {
	ep1 := 1
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{Matched: false},
		searchFn: func(_ context.Context, kw string) ([]animego.DandanSearchResult, error) {
			assert.Equal(t, "芙莉莲", kw)
			return []animego.DandanSearchResult{
				{Source: "animeCache", Title: "Sousou no Frieren", TitleChinese: "葬送的芙莉莲", DandanAnimeID: 18430, BgmID: 400602, Episodes: 28},
				{Source: "dandanplay", Title: "葬送的芙莉莲 小剧场", DandanAnimeID: 19999, Episodes: 11},
			}, nil
		},
		episodesFn: func(_ context.Context, danID int64, bgmID int) (animego.DandanEpisodeList, error) {
			assert.Equal(t, int64(18430), danID)
			assert.Equal(t, 400602, bgmID)
			return animego.DandanEpisodeList{
				DandanAnimeID: 18430,
				BgmID:         400602,
				Title:         "葬送的芙莉莲",
				Episodes: []animego.DandanEpisode{
					{DandanEpisodeID: 184300001, Number: &ep1, Title: "冒险的终点"},
				},
			}, nil
		},
		commentsFn: func(_ context.Context, epID int64) ([]danmaku.Comment, error) {
			assert.Equal(t, int64(184300001), epID)
			return sampleComments("picked"), nil
		},
	}

	h := newWindowHarness(t, client)
	// 未匹配成功时起初没有弹幕轨，之后由 Spotlight 选集挂载上去。
	h.fake.SetProp("track-list", []map[string]any{})
	h.fake.OnCommand("sub-add", func(_ []any) *mpvtest.Reply {
		h.fake.SetProp("track-list", []map[string]any{
			{"id": 1, "type": "sub", "title": danmakuTrackTitle, "external": true},
		})
		return nil
	})
	var spotlightCalled atomic.Int32
	h.m.opts.DanmakuSpotlight = func(ctx context.Context, req DanmakuSpotlightRequest) (DanmakuSpotlightPick, bool) {
		spotlightCalled.Add(1)
		// 1. 卡片内搜番：过滤无效条目并优先使用中文名
		animes, err := req.Search(ctx, "  芙莉莲  ")
		if err != nil || len(animes) != 2 {
			t.Errorf("Spotlight Search 预期 2 条有效结果，实际 err=%v len=%d", err, len(animes))
			return DanmakuSpotlightPick{}, false
		}
		assert.Equal(t, "葬送的芙莉莲", animes[0].Title, "应优先使用中文名 TitleChinese")
		assert.Equal(t, "葬送的芙莉莲 小剧场", animes[1].Title)

		// 2. 卡片内点选番剧加载剧集（第二次同番剧应命中内存全集缓存、零网络）
		eps, err := req.Episodes(ctx, animes[0])
		if err != nil || len(eps) != 1 {
			t.Errorf("Spotlight Episodes 预期 1 集，实际 err=%v len=%d", err, len(eps))
			return DanmakuSpotlightPick{}, false
		}
		epsCached, err := req.Episodes(ctx, animes[0])
		assert.NoError(t, err)
		assert.Equal(t, eps, epsCached)

		return DanmakuSpotlightPick{
			Anime:     animes[0],
			Episodes:  eps,
			EpisodeID: eps[0].ID,
		}, true
	}

	_, pb := h.play(t)
	h.fake.PushProperty(t, "duration", 1440.0)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.NativePrompt && !st.Danmaku.HasTrack
	}, 3*time.Second, 10*time.Millisecond)

	// 触发原生 Spotlight 选番：一次交互内完成搜番 → 选番 → 选集 → 挂载弹幕轨。
	pushUIEvent(t, h.fake, "danmaku-search-prompt")

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.HasTrack && st.Danmaku.EpisodeID == 184300001
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), spotlightCalled.Load())
	assert.Equal(t, int32(1), client.episodesCalls.Load(), "第二次查询同番剧应命中内存全集缓存")

	st, _ := latestUIState(t, h.fake)
	assert.Equal(t, "芙莉莲", st.Danmaku.SearchQuery)
	assert.Equal(t, "葬送的芙莉莲", st.Danmaku.AnimeTitle)
	assert.True(t, st.Danmaku.AllLoaded)
	assert.Len(t, st.Danmaku.Episodes, 1)
	assert.NotEmpty(t, h.fake.CommandsWith("sub-add", pb.episode().assTarget, "auto", danmakuTrackTitle))
	assert.NotEmpty(t, h.fake.CommandsWith("set_property", "sid", 1))
}

func TestDanmakuHeatmapRecomputedWhenDurationArrives(t *testing.T) {
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap:    map[int]animego.EpisodeRef{3: {DandanEpisodeID: 184300003, Title: "第3话"}},
		},
		commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
			return []danmaku.Comment{
				{CID: 1, P: "100.0,1,16777215", Text: "early"},
				{CID: 2, P: "200.0,1,16777215", Text: "early2"},
			}, nil
		},
	}

	h := newWindowHarness(t, client)
	_, pb := h.play(t)

	// 先不推 duration，等弹幕解析完成：此时热力图按兜底跨度（maxStart=200s）算，最后一个桶有值。
	sess := pb.episode()
	select {
	case <-sess.danmakuReady:
	case <-time.After(3 * time.Second):
		t.Fatal("danmakuReady 未就绪")
	}
	sess.mu.Lock()
	fallbackHM := cloneFloats(sess.heatmap)
	withDurBefore := sess.heatmapWithDuration
	sess.mu.Unlock()
	require.Len(t, fallbackHM, danmakuHeatmapBuckets)
	assert.False(t, withDurBefore)
	assert.Greater(t, fallbackHM[danmakuHeatmapBuckets-1], 0.0, "兜底跨度下最后一条弹幕落入末尾桶")

	// 播放器报出真实时长 1440s 并触发 file-loaded：热力图应按 1440s 重算，末尾桶归零。
	h.fake.PushProperty(t, "duration", 1440.0)
	require.Eventually(t, func() bool {
		return pb.player.State().Duration == 1440.0
	}, 3*time.Second, 10*time.Millisecond)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && len(st.Danmaku.Heatmap) == danmakuHeatmapBuckets && st.Danmaku.Heatmap[danmakuHeatmapBuckets-1] == 0
	}, 3*time.Second, 10*time.Millisecond)
}

func TestDanmakuGracefulWithNilClientAndErrors(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	sess := &session{
		src:       NewLocalSource(testItem(t, dir, 1)),
		item:      testItem(t, dir, 1),
		assTarget: filepath.Join(dir, "danmaku-nil.ass"),
	}
	// 纯离线模式下触发所有弹幕控制消息都不能 panic。
	m.handleUIMessage(sess, []string{"danmaku-source", "12345"})
	m.handleUIMessage(sess, []string{"danmaku-load-all"})
	m.handleUIMessage(sess, []string{"danmaku-search", "芙莉莲"})
	m.handleUIMessage(sess, []string{"danmaku-search-prompt"})
	m.handleUIMessage(sess, []string{"danmaku-pick-anime", "18430", "0", "葬送的芙莉莲"})
	m.handleUIMessage(sess, []string{"danmaku-style", "bad", "0.5", "48", "11"})
	m.handleUIMessage(sess, []string{"danmaku-style", "50", "NaN", "48", "11"})

	// 搜索失败时如实记录 searchError 且停止 searching。
	errClient := &dandanFakeClient{
		searchFn: func(context.Context, string) ([]animego.DandanSearchResult, error) {
			return nil, errors.New("boom")
		},
	}
	m2, _, dir2 := newTestManager(t, errClient)
	sess2 := &session{
		src:       NewLocalSource(testItem(t, dir2, 1)),
		item:      testItem(t, dir2, 1),
		assTarget: filepath.Join(dir2, "danmaku-err.ass"),
	}
	m2.handleUIMessage(sess2, []string{"danmaku-search", "出错番"})
	require.True(t, waitTimeout(&m2.resolving, 3*time.Second))
	st := m2.uiStateFor(sess2)
	require.NotNil(t, st.Danmaku)
	assert.False(t, st.Danmaku.Searching)
	assert.NotEmpty(t, st.Danmaku.SearchError)
}

func TestDanmakuLoadAllFallbackSearchWhenIDsMissing(t *testing.T) {
	ep1 := 1
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:      true,
			AnilistID:    200,
			TitleChinese: "旧缓存番剧",
			EpisodeMap:   map[int]animego.EpisodeRef{3: {DandanEpisodeID: 200003, Title: "第3话"}},
		},
		commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
			return sampleComments("old"), nil
		},
		searchFn: func(_ context.Context, kw string) ([]animego.DandanSearchResult, error) {
			assert.Equal(t, "旧缓存番剧", kw)
			return []animego.DandanSearchResult{
				{Source: "dandanplay", Title: "旧缓存番剧", DandanAnimeID: 7777, Episodes: 12},
			}, nil
		},
		episodesFn: func(_ context.Context, danID int64, bgmID int) (animego.DandanEpisodeList, error) {
			assert.Equal(t, int64(7777), danID)
			assert.Equal(t, 0, bgmID)
			return animego.DandanEpisodeList{
				DandanAnimeID: 7777,
				Title:         "旧缓存番剧",
				Episodes: []animego.DandanEpisode{
					{DandanEpisodeID: 7777001, Number: &ep1, Title: "第1话"},
					{DandanEpisodeID: 7777901, RawEpisodeNumber: "O1", Title: "OVA"},
				},
			}, nil
		},
	}

	h := newWindowHarness(t, client)
	h.play(t)
	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	require.Eventually(t, func() bool {
		return h.m.Status().Danmaku.State == "ok"
	}, 3*time.Second, 10*time.Millisecond)

	pushUIEvent(t, h.fake, "danmaku-load-all")
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && st.Danmaku.AllLoaded && len(st.Danmaku.Episodes) == 2
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), client.searchCalls.Load())
	assert.Equal(t, int32(1), client.episodesCalls.Load())
}

func TestDanmakuSearchRaceStaleResultDropped(t *testing.T) {
	s1Started := make(chan struct{})
	s1Release := make(chan struct{})
	s1Done := make(chan struct{})

	client := &dandanFakeClient{
		searchFn: func(_ context.Context, kw string) ([]animego.DandanSearchResult, error) {
			if kw == "old" {
				close(s1Started)
				<-s1Release
				defer close(s1Done)
				return []animego.DandanSearchResult{{Source: "dandanplay", Title: "STALE-RESULT", DandanAnimeID: 1}}, nil
			}
			return []animego.DandanSearchResult{{Source: "dandanplay", Title: "NEW-RESULT", DandanAnimeID: 2}}, nil
		},
	}

	m, _, dir := newTestManager(t, client)
	sess := &session{
		src:       NewLocalSource(testItem(t, dir, 1)),
		item:      testItem(t, dir, 1),
		assTarget: filepath.Join(dir, "danmaku-search-race.ass"),
	}

	m.handleUIMessage(sess, []string{"danmaku-search", "old"})
	select {
	case <-s1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("第一次搜索未启动")
	}

	m.handleUIMessage(sess, []string{"danmaku-search", "new"})
	require.Eventually(t, func() bool {
		st := m.uiStateFor(sess)
		return st.Danmaku != nil && !st.Danmaku.Searching && len(st.Danmaku.SearchResults) == 1 && st.Danmaku.SearchResults[0].Title == "NEW-RESULT"
	}, 3*time.Second, 10*time.Millisecond)

	close(s1Release)
	<-s1Done
	require.True(t, waitTimeout(&m.resolving, 3*time.Second))

	st := m.uiStateFor(sess)
	require.Len(t, st.Danmaku.SearchResults, 1)
	assert.Equal(t, "NEW-RESULT", st.Danmaku.SearchResults[0].Title)
	assert.Equal(t, "new", st.Danmaku.SearchQuery)
}

func TestDanmakuSourceRaceWithResolvePreservesIdentityAndAvoidsDuplicateSubAdd(t *testing.T) {
	autoStarted := make(chan struct{})
	autoRelease := make(chan struct{})
	var autoOnce sync.Once

	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			BgmID:         400602,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap: map[int]animego.EpisodeRef{
				3: {DandanEpisodeID: 184300003, Title: "第3话"},
				4: {DandanEpisodeID: 184300004, Title: "第4话"},
			},
		},
		commentsFn: func(_ context.Context, episodeID int64) ([]danmaku.Comment, error) {
			if episodeID == 184300003 {
				autoOnce.Do(func() { close(autoStarted) })
				<-autoRelease
				return sampleComments("auto"), nil
			}
			return sampleComments("manual"), nil
		},
	}

	h := newWindowHarness(t, client)
	var tracksMu sync.Mutex
	tracks := []mpvTrack{
		{ID: 1, Type: "sub", Title: "简中", External: false},
	}
	nextID := 2
	h.fake.OnCommand("get_property", func(cmd []any) *mpvtest.Reply {
		if len(cmd) >= 2 && cmd[1] == "track-list" {
			tracksMu.Lock()
			cp := append([]mpvTrack(nil), tracks...)
			tracksMu.Unlock()
			return &mpvtest.Reply{Data: cp}
		}
		return nil
	})
	h.fake.OnCommand("sub-add", func(cmd []any) *mpvtest.Reply {
		if len(cmd) >= 4 && cmd[3] == danmakuTrackTitle {
			tracksMu.Lock()
			tracks = append(tracks, mpvTrack{ID: nextID, Type: "sub", Title: danmakuTrackTitle, External: true})
			nextID++
			tracksMu.Unlock()
		}
		return nil
	})

	_, pb := h.play(t)
	defer h.m.Stop()
	fileID := h.item.FileID

	// 等到 resolveDanmaku 已完成 ensureBinding 并卡在拉取自动匹配的评论处
	select {
	case <-autoStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("初始弹幕拉取未启动")
	}

	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	pushUIEvent(t, h.fake, "ready")

	// 在 resolveDanmaku 尚未结束前，用户提前手动切到第 4 集
	pushUIEvent(t, h.fake, "danmaku-source", "184300004")

	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && !st.Danmaku.Loading && st.Danmaku.EpisodeID == 184300004
	}, 3*time.Second, 10*time.Millisecond)

	// 此时 Store 里必须已经保住 AnilistID/Episode，同时记录手动弹幕剧集 ID
	bMid, ok := h.st.Binding(fileID)
	require.True(t, ok)
	assert.Equal(t, 154587, bMid.AnilistID, "切源落盘不得抹掉 Store 中已有的 AnilistID")
	assert.Equal(t, 3, bMid.Episode, "切源落盘不得抹掉 Store 中已有的 Episode")
	assert.Equal(t, int64(184300004), bMid.DandanEpisodeID)

	// 放行初始 resolveDanmaku，触发 maybeArrange(w)
	close(autoRelease)
	require.True(t, waitTimeout(&h.m.resolving, 3*time.Second))

	// 等待 watchWindow 消费完 danmakuReady
	require.Eventually(t, func() bool {
		select {
		case <-pb.episode().danmakuReady:
			return true
		default:
			return false
		}
	}, 3*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	// 绝不能重复 sub-add 两条 nagare-danmaku
	subAdds := h.fake.CommandsWith("sub-add")
	assert.Len(t, subAdds, 1, "并发手动换源后 maybeArrange 不得重复 sub-add 第二条弹幕轨")

	// 最终 Store 与内存都必须保留 AnilistID/Episode + 手动弹幕 ID
	bFinal, ok := h.st.Binding(fileID)
	require.True(t, ok)
	assert.Equal(t, 154587, bFinal.AnilistID)
	assert.Equal(t, 3, bFinal.Episode)
	assert.Equal(t, int64(184300004), bFinal.DandanEpisodeID)

	memFinal := pb.episode().bindingSnapshot()
	assert.Equal(t, 154587, memFinal.AnilistID)
	assert.Equal(t, 3, memFinal.Episode)
	assert.Equal(t, int64(184300004), memFinal.DandanEpisodeID)
}

func TestDanmakuSearchFiltersMissingIDsAndPickAnimeInvalidToasts(t *testing.T) {
	client := &dandanFakeClient{
		searchFn: func(_ context.Context, _ string) ([]animego.DandanSearchResult, error) {
			return []animego.DandanSearchResult{
				{Source: "animeCache", Title: "无弹幕ID缓存项", AnilistID: 999, DandanAnimeID: 0, BgmID: 0},
				{Source: "dandanplay", Title: "有效弹幕作品", DandanAnimeID: 18430, Episodes: 28},
			}, nil
		},
	}

	h := newWindowHarness(t, client)
	h.play(t)
	defer h.m.Stop()
	h.fake.Push(t, map[string]any{"event": "file-loaded"})
	pushUIEvent(t, h.fake, "ready")

	pushUIEvent(t, h.fake, "danmaku-search", "芙莉莲")
	require.Eventually(t, func() bool {
		st, ok := latestUIState(t, h.fake)
		return ok && st.Danmaku != nil && !st.Danmaku.Searching && st.Danmaku.SearchQuery == "芙莉莲"
	}, 3*time.Second, 10*time.Millisecond)

	st, ok := latestUIState(t, h.fake)
	require.True(t, ok)
	require.Len(t, st.Danmaku.SearchResults, 1, "同时缺 dandanAnimeId 和 bgmId 的不可选结果必须过滤")
	assert.Equal(t, "有效弹幕作品", st.Danmaku.SearchResults[0].Title)

	pushUIEvent(t, h.fake, "danmaku-pick-anime", "0", "0", "无效作品")
	require.Eventually(t, func() bool {
		for _, c := range h.fake.CommandsWith("script-message-to", "nagare", "toast") {
			if len(c) >= 4 && c[3] == "无法载入该作品剧集" {
				return true
			}
		}
		return false
	}, 3*time.Second, 10*time.Millisecond)
}

func TestDefaultDanmakuFont(t *testing.T) {
	cases := []struct {
		goos string
		want string
	}{
		{goos: "darwin", want: "PingFang SC"},
		{goos: "ios", want: "PingFang SC"},
		{goos: "windows", want: "Microsoft YaHei UI"},
		{goos: "linux", want: "Noto Sans CJK SC"},
		{goos: "android", want: "Noto Sans CJK SC"},
		{goos: "freebsd", want: "Noto Sans CJK SC"},
		{goos: "", want: "Noto Sans CJK SC"},
	}
	for _, tc := range cases {
		t.Run("os="+tc.goos, func(t *testing.T) {
			assert.Equal(t, tc.want, defaultDanmakuFont(tc.goos))
		})
	}
}

func TestDefaultDanmakuFontAndOptions(t *testing.T) {
	cases := []struct {
		goos string
		want string
	}{
		{goos: "darwin", want: "PingFang SC"},
		{goos: "ios", want: "PingFang SC"},
		{goos: "windows", want: "Microsoft YaHei UI"},
		{goos: "linux", want: "Noto Sans CJK SC"},
		{goos: "android", want: "Noto Sans CJK SC"},
		{goos: "freebsd", want: "Noto Sans CJK SC"},
		{goos: "", want: "Noto Sans CJK SC"},
	}
	for _, tc := range cases {
		t.Run("os="+tc.goos, func(t *testing.T) {
			assert.Equal(t, tc.want, defaultDanmakuFont(tc.goos))
		})
	}

	opts, _ := danmakuOptionsFromConfig(store.PlayerConfig{})
	wantFont := defaultDanmakuFont(runtime.GOOS)
	assert.Equal(t, wantFont, opts.FontName)

	assOut, _ := danmaku.Convert(sampleComments("font"), opts)
	assert.Contains(t, assOut, "YCbCr Matrix: None")
	assert.Contains(t, assOut, "Style: Danmaku,"+wantFont+",")
	assert.Contains(t, assOut, ",-1,0,0,0,100,100,0,0,1,1.8,0,7,0,0,0,1")
}

func TestDanmakuSpotlightCrossAnimeClearsStaleAnimeID(t *testing.T) {
	ep1 := 1
	client := &dandanFakeClient{
		matchRes: animego.MatchResult{
			Matched:       true,
			AnilistID:     154587,
			DandanAnimeID: 18430,
			BgmID:         400602,
			TitleChinese:  "葬送的芙莉莲",
			EpisodeMap: map[int]animego.EpisodeRef{
				3: {DandanEpisodeID: 184300003, Title: "旧番第3集"},
			},
		},
		episodesFn: func(_ context.Context, danID int64, bgmID int) (animego.DandanEpisodeList, error) {
			assert.Zero(t, danID)
			assert.Equal(t, 555, bgmID)
			return animego.DandanEpisodeList{
				BgmID: 555,
				Title: "仅 BgmID 番剧",
				Episodes: []animego.DandanEpisode{
					{DandanEpisodeID: 9990001, Number: &ep1, Title: "新番第1集"},
				},
			}, nil
		},
		commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
			return sampleComments("ep-switched"), nil
		},
	}

	h := newWindowHarness(t, client)
	h.m.opts.DanmakuSpotlight = func(ctx context.Context, req DanmakuSpotlightRequest) (DanmakuSpotlightPick, bool) {
		anime := DanmakuSpotlightAnime{Title: "仅 BgmID 番剧", DandanAnimeID: 0, BgmID: 555}
		eps, err := req.Episodes(ctx, anime)
		if err != nil || len(eps) == 0 {
			return DanmakuSpotlightPick{}, false
		}
		return DanmakuSpotlightPick{Anime: anime, Episodes: eps, EpisodeID: eps[0].ID}, true
	}

	_, pb := h.play(t)
	sess := pb.episode()
	select {
	case <-sess.danmakuReady:
	case <-time.After(3 * time.Second):
		t.Fatal("danmakuReady 未就绪")
	}

	// 初始落盘确认有旧番双侧 ID 和作品身份。
	bBefore, ok := h.st.Binding(sess.item.FileID)
	require.True(t, ok)
	assert.Equal(t, int64(18430), bBefore.DandanAnimeID)
	assert.Equal(t, 400602, bBefore.BgmID)
	assert.Equal(t, 154587, bBefore.AnilistID)

	// 通过 Spotlight 切换到只有 BgmID=555（DandanAnimeID=0）的新番：必须清掉旧 DandanAnimeID，且保住 AnilistID/Episode。
	pushUIEvent(t, h.fake, "danmaku-search-prompt")

	require.Eventually(t, func() bool {
		b, ok := h.st.Binding(sess.item.FileID)
		return ok && b.DandanEpisodeID == 9990001
	}, 3*time.Second, 10*time.Millisecond)

	bAfter, ok := h.st.Binding(sess.item.FileID)
	require.True(t, ok)
	assert.Zero(t, bAfter.DandanAnimeID, "跨番切换后不得残留旧番剧的 DandanAnimeID")
	assert.Equal(t, 555, bAfter.BgmID)
	assert.Equal(t, 154587, bAfter.AnilistID, "不得破坏原作品 AnilistID")
	assert.Equal(t, bBefore.Episode, bAfter.Episode, "不得破坏原剧集号 Episode")
}

func TestEpisodesFromDandanListPrefersRawCode(t *testing.T) {
	n1, n2, n12 := 1, 2, 12
	got := episodesFromDandanList([]animego.DandanEpisode{
		{DandanEpisodeID: 163000001, Title: "第1话 我想说话", RawEpisodeNumber: "1", Number: &n1},
		{DandanEpisodeID: 163000012, Title: "第12话 文化节", RawEpisodeNumber: "12", Number: &n12},
		{DandanEpisodeID: 163009101, Title: "C1 Opening", RawEpisodeNumber: "C1", Number: nil},
		// 上游会把 "C2 Ending 1" / "C3 Ending 2" 里的数字误解析进 number=1/2，必须优先保留 rawEpisodeNumber。
		{DandanEpisodeID: 163009102, Title: "C2 Ending 1", RawEpisodeNumber: "C2", Number: &n1},
		{DandanEpisodeID: 163009103, Title: "C3 Ending 2", RawEpisodeNumber: "C3", Number: &n2},
		{DandanEpisodeID: 163000005, Title: "第5话", RawEpisodeNumber: "", Number: &n2},
	})
	require.Len(t, got, 6)
	assert.Equal(t, "01", got[0].Num)
	assert.Equal(t, "12", got[1].Num)
	assert.Equal(t, "C1", got[2].Num)
	assert.Equal(t, "C2", got[3].Num)
	assert.Equal(t, "C3", got[4].Num)
	assert.Equal(t, "02", got[5].Num)
}

type fakeDanmakuOp struct {
	kind    string // "set" / "visible" / "clear"
	payload danmaku.RenderPayload
	visible bool
}

type fakeDanmakuRenderer struct {
	mu       sync.Mutex
	ops      []fakeDanmakuOp
	payloads []danmaku.RenderPayload
	visibles []bool
	clears   int
}

func (r *fakeDanmakuRenderer) SetDanmaku(payload danmaku.RenderPayload) {
	cp := payload
	if payload.Events != nil {
		cp.Events = make([]danmaku.Event, len(payload.Events))
		copy(cp.Events, payload.Events)
	}
	r.mu.Lock()
	r.payloads = append(r.payloads, cp)
	r.ops = append(r.ops, fakeDanmakuOp{kind: "set", payload: cp})
	r.mu.Unlock()
}

func (r *fakeDanmakuRenderer) SetVisible(visible bool) {
	r.mu.Lock()
	r.visibles = append(r.visibles, visible)
	r.ops = append(r.ops, fakeDanmakuOp{kind: "visible", visible: visible})
	r.mu.Unlock()
}

func (r *fakeDanmakuRenderer) Clear() {
	r.mu.Lock()
	r.clears++
	r.ops = append(r.ops, fakeDanmakuOp{kind: "clear"})
	r.mu.Unlock()
}

func (r *fakeDanmakuRenderer) snapshot() (payloads []danmaku.RenderPayload, visibles []bool, clears int, ops []fakeDanmakuOp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	payloads = append([]danmaku.RenderPayload(nil), r.payloads...)
	visibles = append([]bool(nil), r.visibles...)
	clears = r.clears
	ops = append([]fakeDanmakuOp(nil), r.ops...)
	return payloads, visibles, clears, ops
}

func latestUIStateRaw(t *testing.T, f *mpvtest.Fake) (string, uiState, bool) {
	t.Helper()
	cmds := f.CommandsWith("script-message-to", "nagare", "state")
	if len(cmds) == 0 {
		return "", uiState{}, false
	}
	last := cmds[len(cmds)-1]
	if len(last) < 4 {
		return "", uiState{}, false
	}
	raw, ok := last[3].(string)
	if !ok {
		return "", uiState{}, false
	}
	var st uiState
	require.NoError(t, json.Unmarshal([]byte(raw), &st))
	return raw, st, true
}

func assertNoASSFilesInDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		name := e.Name()
		assert.False(t, strings.HasSuffix(name, ".ass") || strings.Contains(name, ".ass."),
			"原生弹幕模式绝不能在 RuntimeDir 写入任何 ASS 文件，但发现了 %s", name)
	}
}

func TestDanmakuNativeRendererDualMode(t *testing.T) {
	t.Run("NativeMode", func(t *testing.T) {
		ep6Started := make(chan struct{})
		ep6Release := make(chan struct{})
		var ep6Once sync.Once

		client := &dandanFakeClient{
			matchRes: animego.MatchResult{
				Matched:       true,
				AnilistID:     154587,
				DandanAnimeID: 18430,
				BgmID:         400602,
				TitleChinese:  "葬送的芙莉莲",
				EpisodeMap: map[int]animego.EpisodeRef{
					3: {DandanEpisodeID: 184300003, Title: "第3话"},
					4: {DandanEpisodeID: 184300004, Title: "第4话"},
					5: {DandanEpisodeID: 184300005, Title: "第5话 空弹幕"},
					6: {DandanEpisodeID: 184300006, Title: "第6话"},
				},
			},
			commentsFn: func(_ context.Context, epID int64) ([]danmaku.Comment, error) {
				switch epID {
				case 184300003:
					return sampleComments("ep3"), nil
				case 184300004:
					return []danmaku.Comment{
						{CID: 41, P: "12.5,1,16777215", Text: "ep4-danmaku-1"},
						{CID: 42, P: "45.0,5,16711680", Text: "ep4-danmaku-2"},
					}, nil
				case 184300005:
					return nil, nil
				case 184300006:
					ep6Once.Do(func() { close(ep6Started) })
					<-ep6Release
					return sampleComments("ep6"), nil
				default:
					return sampleComments("other"), nil
				}
			},
		}

		renderer := &fakeDanmakuRenderer{}
		h := newWindowHarness(t, client)
		h.m.opts.DanmakuRenderer = renderer

		ep3Item := h.item
		ep6Num := 6
		ep6Title := "测试番剧"
		ep6Path := filepath.Join(h.m.opts.RuntimeDir, "ep6.mkv")
		require.NoError(t, os.WriteFile(ep6Path, []byte("fake video ep6"), 0o644))
		ep6Item := library.Item{
			FileID:      "ep6.mkv|14|6",
			FileName:    "ep6.mkv",
			AbsPath:     ep6Path,
			Size:        14,
			Episode:     &ep6Num,
			ParsedTitle: &ep6Title,
			ParsedKind:  "main",
		}
		var ep6ReleaseOnce sync.Once
		releaseEp6 := func() { ep6ReleaseOnce.Do(func() { close(ep6Release) }) }
		t.Cleanup(releaseEp6)
		nav := &fakeNav{eps: []library.Item{ep3Item, ep6Item}}
		h.m.opts.Navigator = nav

		// 1. 初始起播加载：零 ASS 落盘、零 sub-add/sub-remove，向渲染层推送 RenderPayload v1。
		_, pb := h.playSource(t, NewLocalSource(ep3Item))
		h.fake.PushProperty(t, "duration", 1440.0)
		h.fake.Push(t, map[string]any{"event": "file-loaded"})

		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) == 1
		}, 3*time.Second, 10*time.Millisecond)

		payloads, _, _, _ := renderer.snapshot()
		p0 := payloads[0]
		assert.Equal(t, danmaku.RenderPayloadVersion, p0.Version)
		assert.Equal(t, danmaku.PlayResX, p0.PlayResX)
		assert.Equal(t, danmaku.PlayResY, p0.PlayResY)
		assert.Equal(t, defaultDanmakuFont(runtime.GOOS), p0.Style.FontName)
		assert.Equal(t, danmakuFontSizeToCanvasPx(danmakuDefaultFontSize), p0.Style.FontSize)
		assert.InDelta(t, float64(danmakuDefaultOpacity)/100.0, p0.Style.Opacity, 1e-6)
		assert.InDelta(t, danmakuDefaultArea, p0.Style.DisplayRatio, 1e-6)
		assert.InDelta(t, danmakuDefaultScrollDur, p0.Style.ScrollDuration, 1e-6)
		assert.True(t, p0.Visible)
		require.Len(t, p0.Events, 3)
		assert.Equal(t, "ep3-a", p0.Events[0].Text)
		assert.Empty(t, pb.episode().assTarget)
		assert.Empty(t, pb.episode().assPathSnapshot())
		assert.Empty(t, h.launch.SubPath)
		assertNoASSFilesInDir(t, h.m.opts.RuntimeDir)
		assert.Empty(t, h.fake.CommandsWith("sub-add"))
		assert.Empty(t, h.fake.CommandsWith("sub-remove"))
		assert.Empty(t, h.fake.CommandsWith("set_property", "secondary-sid"))

		require.Eventually(t, func() bool {
			raw, st, ok := latestUIStateRaw(t, h.fake)
			return ok && st.Danmaku != nil && st.Danmaku.NativeRender && st.Danmaku.Visible &&
				st.Danmaku.HasTrack && st.Danmaku.Count == 3 && strings.Contains(raw, `"nativeRender":true`)
		}, 3*time.Second, 10*time.Millisecond)

		// 2. 四滑块样式微调与恢复默认：零网络、零 ASS 落盘、向渲染层推送更新后的 RenderPayload。
		pushUIEvent(t, h.fake, "danmaku-style", "50", "0.5", "64", "8.5")
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) == 2
		}, 3*time.Second, 10*time.Millisecond)
		payloads, _, _, _ = renderer.snapshot()
		pStyled := payloads[1]
		assert.Equal(t, danmaku.RenderPayloadVersion, pStyled.Version)
		assert.Equal(t, danmakuFontSizeToCanvasPx(64), pStyled.Style.FontSize)
		assert.InDelta(t, 0.5, pStyled.Style.Opacity, 1e-6)
		assert.InDelta(t, 0.5, pStyled.Style.DisplayRatio, 1e-6)
		assert.InDelta(t, 8.5, pStyled.Style.ScrollDuration, 1e-6)
		assert.True(t, pStyled.Visible)
		assert.Len(t, pStyled.Events, 3)
		assert.Equal(t, int32(1), client.commentsCalls.Load(), "样式微调必须零网络请求")
		assertNoASSFilesInDir(t, h.m.opts.RuntimeDir)
		assert.Empty(t, h.fake.CommandsWith("sub-add"))
		assert.Empty(t, h.fake.CommandsWith("sub-remove"))

		pushUIEvent(t, h.fake, "danmaku-reset")
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) == 3
		}, 3*time.Second, 10*time.Millisecond)
		payloads, _, _, _ = renderer.snapshot()
		assert.Equal(t, danmakuFontSizeToCanvasPx(danmakuDefaultFontSize), payloads[2].Style.FontSize)
		assert.InDelta(t, danmakuDefaultScrollDur, payloads[2].Style.ScrollDuration, 1e-6)

		// 3. Lua 发送 danmaku hidden / shown：更新 Store、调用 SetVisible 并推送最新 UI state。
		pushUIEvent(t, h.fake, "danmaku", "hidden")
		require.Eventually(t, func() bool {
			_, visibles, _, _ := renderer.snapshot()
			raw, st, ok := latestUIStateRaw(t, h.fake)
			return len(visibles) == 1 && !visibles[0] &&
				ok && st.Danmaku != nil && st.Danmaku.NativeRender && !st.Danmaku.Visible &&
				strings.Contains(raw, `"visible":false`)
		}, 3*time.Second, 10*time.Millisecond)
		assert.True(t, h.st.PlayerConfig().DanmakuHidden)

		pushUIEvent(t, h.fake, "danmaku", "shown")
		require.Eventually(t, func() bool {
			_, visibles, _, _ := renderer.snapshot()
			raw, st, ok := latestUIStateRaw(t, h.fake)
			return len(visibles) == 2 && visibles[1] &&
				ok && st.Danmaku != nil && st.Danmaku.NativeRender && st.Danmaku.Visible &&
				strings.Contains(raw, `"visible":true`)
		}, 3*time.Second, 10*time.Millisecond)
		assert.False(t, h.st.PlayerConfig().DanmakuHidden)

		// 先隐藏，验证切换弹幕源会自动恢复可见。
		pushUIEvent(t, h.fake, "danmaku", "hidden")
		require.Eventually(t, func() bool {
			_, visibles, _, _ := renderer.snapshot()
			return len(visibles) == 3 && !visibles[2]
		}, 3*time.Second, 10*time.Millisecond)

		// 4. 切换弹幕源（ep4）：更新 RenderPayload、恢复 visible=true、保留本地文件 Episode 绑定。
		pushUIEvent(t, h.fake, "danmaku-source", "184300004")
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			st, ok := latestUIState(t, h.fake)
			return len(payloads) == 4 && ok && st.Danmaku != nil &&
				!st.Danmaku.Loading && st.Danmaku.EpisodeID == 184300004 && st.Danmaku.Visible && st.Danmaku.Count == 2
		}, 3*time.Second, 10*time.Millisecond)
		payloads, _, _, _ = renderer.snapshot()
		pSwitch := payloads[3]
		assert.True(t, pSwitch.Visible)
		require.Len(t, pSwitch.Events, 2)
		assert.Equal(t, "ep4-danmaku-1", pSwitch.Events[0].Text)
		assert.False(t, h.st.PlayerConfig().DanmakuHidden)
		assert.Equal(t, 3, pb.episode().bindingSnapshot().Episode)

		// 5. 切到空弹幕源（ep5）：必须调用 Clear() 清空残留弹幕，且不推送空 SetDanmaku。
		_, _, clearsBeforeEmpty, _ := renderer.snapshot()
		pushUIEvent(t, h.fake, "danmaku-source", "184300005")
		require.Eventually(t, func() bool {
			_, _, clears, _ := renderer.snapshot()
			st, ok := latestUIState(t, h.fake)
			return clears == clearsBeforeEmpty+1 &&
				ok && st.Danmaku != nil && !st.Danmaku.Loading &&
				st.Danmaku.EpisodeID == 184300005 && st.Danmaku.Count == 0
		}, 3*time.Second, 10*time.Millisecond)
		payloads, _, _, _ = renderer.snapshot()
		assert.Len(t, payloads, 4, "空弹幕源应走 Clear()，不应再调用 SetDanmaku")

		// 先切回 ep4 让渲染层有弹幕，再测试同窗切集（ep3 -> ep6）。
		pushUIEvent(t, h.fake, "danmaku-source", "184300004")
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) == 5
		}, 3*time.Second, 10*time.Millisecond)

		// 6. 窗口内切到下一集（ep6）：新集弹幕还在拉取前必须先调用 Clear()，绝不跨集残留。
		_, _, clearsBeforeSwitch, _ := renderer.snapshot()
		pushUIEvent(t, h.fake, "next")
		select {
		case <-ep6Started:
		case <-time.After(3 * time.Second):
			t.Fatal("切集后下一集弹幕拉取未启动")
		}
		_, _, clearsDuringSwitch, _ := renderer.snapshot()
		assert.Equal(t, clearsBeforeSwitch+1, clearsDuringSwitch, "切集后必须在下一集弹幕拉完之前先 Clear()")

		releaseEp6()
		h.fake.Push(t, map[string]any{"event": "file-loaded"})
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) == 6
		}, 3*time.Second, 10*time.Millisecond)
		payloads, _, _, _ = renderer.snapshot()
		require.Len(t, payloads[5].Events, 3)
		assert.Equal(t, "ep6-a", payloads[5].Events[0].Text)

		// 7. 会话停止（Stop）：必须调用 Clear() 清场，全程零 ASS、零 sub-add/sub-remove。
		_, _, clearsBeforeStop, _ := renderer.snapshot()
		h.m.Stop()
		_, _, clearsAfterStop, ops := renderer.snapshot()
		assert.Equal(t, clearsBeforeStop+1, clearsAfterStop, "Stop 必须调用 Clear()")
		require.NotEmpty(t, ops)
		assert.Equal(t, "clear", ops[len(ops)-1].kind)
		assertNoASSFilesInDir(t, h.m.opts.RuntimeDir)
		assert.Empty(t, h.fake.CommandsWith("sub-add"))
		assert.Empty(t, h.fake.CommandsWith("sub-remove"))
	})

	t.Run("NativeModeFetchFailureClears", func(t *testing.T) {
		client := &dandanFakeClient{
			matchRes: animego.MatchResult{
				Matched:       true,
				AnilistID:     154587,
				DandanAnimeID: 18430,
				TitleChinese:  "拉取失败测试",
				EpisodeMap:    map[int]animego.EpisodeRef{3: {DandanEpisodeID: 184300003}},
			},
			commentsFn: func(context.Context, int64) ([]danmaku.Comment, error) {
				return nil, errors.New("network down")
			},
		}
		renderer := &fakeDanmakuRenderer{}
		h := newWindowHarness(t, client)
		h.m.opts.DanmakuRenderer = renderer

		h.play(t)
		h.fake.Push(t, map[string]any{"event": "file-loaded"})

		require.Eventually(t, func() bool {
			_, _, clears, _ := renderer.snapshot()
			return clears >= 1
		}, 3*time.Second, 10*time.Millisecond)

		payloads, _, _, _ := renderer.snapshot()
		assert.Empty(t, payloads)
		assertNoASSFilesInDir(t, h.m.opts.RuntimeDir)
		assert.Empty(t, h.fake.CommandsWith("sub-add"))
		assert.Empty(t, h.fake.CommandsWith("sub-remove"))
	})

	t.Run("ASSFallbackMode", func(t *testing.T) {
		client := &dandanFakeClient{
			matchRes: animego.MatchResult{
				Matched:       true,
				AnilistID:     154587,
				DandanAnimeID: 18430,
				TitleChinese:  "ASS 回退测试",
				EpisodeMap:    map[int]animego.EpisodeRef{3: {DandanEpisodeID: 184300003, Title: "第3话"}},
			},
			commentsFn: func(_ context.Context, _ int64) ([]danmaku.Comment, error) {
				return sampleComments("ass"), nil
			},
		}
		h := newWindowHarness(t, client)
		require.Nil(t, h.m.opts.DanmakuRenderer)
		h.fake.SetProp("track-list", []map[string]any{
			{"id": 1, "type": "sub", "title": "简体中文", "external": false},
			{"id": 2, "type": "sub", "title": danmakuTrackTitle, "external": true},
		})

		_, pb := h.play(t)
		h.fake.PushProperty(t, "duration", 1440.0)
		h.fake.Push(t, map[string]any{"event": "file-loaded"})

		require.Eventually(t, func() bool {
			return len(h.fake.CommandsWith("set_property", "secondary-sid", 2)) == 1
		}, 3*time.Second, 10*time.Millisecond)

		raw, st, ok := latestUIStateRaw(t, h.fake)
		require.True(t, ok)
		require.NotNil(t, st.Danmaku)
		assert.False(t, st.Danmaku.NativeRender)
		assert.True(t, st.Danmaku.Visible)
		assert.NotContains(t, raw, `"nativeRender":true`)
		assert.Contains(t, raw, `"visible":true`)

		sess := pb.episode()
		assData, err := os.ReadFile(sess.assTarget)
		require.NoError(t, err)
		assert.Contains(t, string(assData), "ass-a")
		assert.NotEmpty(t, h.fake.CommandsWith("sub-add", sess.assTarget, "auto", danmakuTrackTitle))

		pushUIEvent(t, h.fake, "danmaku-style", "55", "0.5", "60", "9.0")
		require.Eventually(t, func() bool {
			return len(h.fake.CommandsWith("sub-remove", 2)) == 1 &&
				len(h.fake.CommandsWith("set_property", "secondary-sid", 2)) == 2
		}, 3*time.Second, 10*time.Millisecond)
	})

	t.Run("ConcurrentRaceStress", func(t *testing.T) {
		client := &dandanFakeClient{
			matchRes: animego.MatchResult{
				Matched:       true,
				AnilistID:     154587,
				DandanAnimeID: 18430,
				TitleChinese:  "并发压力测试",
				EpisodeMap: map[int]animego.EpisodeRef{
					3: {DandanEpisodeID: 184300003, Title: "第3话"},
					4: {DandanEpisodeID: 184300004, Title: "第4话"},
					5: {DandanEpisodeID: 184300005, Title: "第5话"},
				},
			},
			commentsFn: func(_ context.Context, epID int64) ([]danmaku.Comment, error) {
				switch epID {
				case 184300004:
					return sampleComments("ep4"), nil
				case 184300005:
					return nil, nil
				default:
					return sampleComments("ep3"), nil
				}
			},
		}

		renderer := &fakeDanmakuRenderer{}
		h := newWindowHarness(t, client)
		h.m.opts.DanmakuRenderer = renderer

		_, pb := h.play(t)
		h.fake.PushProperty(t, "duration", 1440.0)
		h.fake.Push(t, map[string]any{"event": "file-loaded"})
		require.Eventually(t, func() bool {
			payloads, _, _, _ := renderer.snapshot()
			return len(payloads) >= 1
		}, 3*time.Second, 10*time.Millisecond)

		sess := pb.episode()
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				op := fmt.Sprintf("%d", 30+(i%60))
				h.m.handleUIMessage(sess, []string{"danmaku-style", op, "0.5", "56", "9.5"})
				if i%7 == 0 {
					h.m.handleUIMessage(sess, []string{"danmaku-reset"})
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if i%2 == 0 {
					h.m.handleUIMessage(sess, []string{"danmaku", "hidden"})
				} else {
					h.m.handleUIMessage(sess, []string{"danmaku", "shown"})
				}
			}
		}()
		go func() {
			defer wg.Done()
			ids := []string{"184300003", "184300004", "184300005"}
			for i := 0; i < 15; i++ {
				h.m.handleUIMessage(sess, []string{"danmaku-source", ids[i%len(ids)]})
			}
		}()
		go func() {
			defer wg.Done()
			time.Sleep(15 * time.Millisecond)
			h.m.Stop()
		}()

		wg.Wait()
		require.True(t, waitTimeout(&h.m.resolving, 5*time.Second))

		_, _, clears, ops := renderer.snapshot()
		assert.GreaterOrEqual(t, clears, 1, "Stop 必须至少触发一次 Clear()")
		require.NotEmpty(t, ops)
		assert.Equal(t, "clear", ops[len(ops)-1].kind, "Stop 之后的滞后并发调用不得再向渲染层写入弹幕或可见性")
		assertNoASSFilesInDir(t, h.m.opts.RuntimeDir)
		assert.Empty(t, h.fake.CommandsWith("sub-add"))
		assert.Empty(t, h.fake.CommandsWith("sub-remove"))
	})
}
