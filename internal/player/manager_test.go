package player

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/danmaku"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/mpv"
	"github.com/nagare-project/nagare/internal/store"
)

// fakeClient 是 AnimegoClient 的可编程替身。
type fakeClient struct {
	matchRes   animego.MatchResult
	matchByKw  map[string]animego.MatchResult // 非空时按 Keyword 分派，缺省回落 matchRes
	matchErr   error
	matchCalls atomic.Int32
	matchMu    sync.Mutex
	matchIn    []animego.MatchInput
	loggedIn   bool
	marked     []int
	ensured    int
}

func (f *fakeClient) Match(_ context.Context, in animego.MatchInput) (animego.MatchResult, error) {
	f.matchCalls.Add(1)
	f.matchMu.Lock()
	f.matchIn = append(f.matchIn, in)
	f.matchMu.Unlock()
	if r, ok := f.matchByKw[in.Keyword]; ok {
		return r, f.matchErr
	}
	return f.matchRes, f.matchErr
}
func (f *fakeClient) Comments(context.Context, int64) ([]danmaku.Comment, error) { return nil, nil }
func (f *fakeClient) EnsureSubscription(context.Context, int) error              { f.ensured++; return nil }
func (f *fakeClient) MarkWatched(_ context.Context, _ int, ep int) error {
	f.marked = append(f.marked, ep)
	return nil
}
func (f *fakeClient) LoggedIn() bool { return f.loggedIn }

func newTestManager(t *testing.T, client AnimegoClient) (*Manager, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.json"))
	require.NoError(t, err)
	m := New(Options{Store: st, Client: client, RuntimeDir: dir})
	waitResolving(t, m)
	return m, st, dir
}

// waitResolving 让测试收尾时先等后台弹幕解析做完，再删临时目录：关窗之后解析照样落盘，
// 与 t.TempDir 的清理撞上就是「directory not empty」。t.Cleanup 后进先出，所以要在 t.TempDir 之后调。
func waitResolving(t *testing.T, m *Manager) {
	t.Helper()
	t.Cleanup(func() {
		if !waitTimeout(&m.resolving, 10*time.Second) {
			t.Error("后台弹幕解析 10 秒内没有做完")
		}
	})
}

// testItem 造一个指向真实临时文件的条目（hash 计算要读它）。
func testItem(t *testing.T, dir string, episode int) library.Item {
	t.Helper()
	abs := filepath.Join(dir, "ep.mkv")
	require.NoError(t, os.WriteFile(abs, []byte("fake video content"), 0o644))
	title := "测试番剧"
	return library.Item{
		FileID:      "ep.mkv|18|1",
		FileName:    "ep.mkv",
		AbsPath:     abs,
		Size:        18,
		Episode:     &episode,
		ParsedTitle: &title,
		ParsedKind:  "main",
	}
}

// 匹配成功：绑定落库、hash 有缓存、弹幕链路 ok。
func TestEnsureBindingMatchSuccess(t *testing.T) {
	client := &fakeClient{matchRes: animego.MatchResult{
		Matched:      true,
		AnilistID:    9527,
		TitleChinese: "葬送的芙莉莲",
		EpisodeMap:   map[int]animego.EpisodeRef{7: {DandanEpisodeID: 184300007, Title: "第7话"}},
	}}
	m, st, dir := newTestManager(t, client)
	item := testItem(t, dir, 7)

	b, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "ok", dan.State)
	assert.Equal(t, int64(184300007), b.DandanEpisodeID)
	assert.Equal(t, 9527, b.AnilistID)
	assert.Equal(t, "葬送的芙莉莲", b.Title)

	// 绑定与 hash 都应已持久化；第二次不再打 Match。
	assert.NotEmpty(t, st.Hash(item.FileID))
	_, ok := st.Binding(item.FileID)
	assert.True(t, ok)
	_, dan2 := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "ok", dan2.State)
	assert.Equal(t, int32(1), client.matchCalls.Load(), "有缓存绑定时不应重复匹配")
}

// 在线媒体没有文件指纹：不能因此放弃弹幕，要以标题 + 集号走关键词匹配，
// 且不把空 hash 写进缓存。
func TestEnsureBindingRemoteSourceMatchesByKeyword(t *testing.T) {
	client := &fakeClient{matchRes: animego.MatchResult{
		Matched:    true,
		AnilistID:  9527,
		EpisodeMap: map[int]animego.EpisodeRef{5: {DandanEpisodeID: 184300005, Title: "第5话"}},
	}}
	m, st, _ := newTestManager(t, client)
	src := NewRemoteSource(RemoteSourceOptions{
		SourceID: "web-a", CandidateID: "c1", URL: "https://example.test/ep5.m3u8", Title: "幼女战记 第二季", Episode: 5,
	})

	b, dan := m.ensureBinding(context.Background(), src, src.Item())
	assert.Equal(t, "ok", dan.State)
	assert.Equal(t, int64(184300005), b.DandanEpisodeID)
	require.Len(t, client.matchIn, 1)
	assert.Empty(t, client.matchIn[0].FileHash, "在线媒体不该伪造指纹")
	assert.Equal(t, "幼女战记 第二季", client.matchIn[0].Keyword)
	assert.Equal(t, 5, client.matchIn[0].Episode)
	assert.Empty(t, st.Hash(src.Item().FileID), "空 hash 不该进缓存")
	_, ok := st.Binding(src.Item().FileID)
	assert.True(t, ok, "关键词命中的绑定同样要落库")
}

// 关键词命中了同名的另一部作品（2026 重制版 vs 1994 原作、系列的另一季）：
// 目录身份已知时必须拒绝，弹幕宁可没有也不能张冠李戴，进度更不能回写到错的作品。
// 主标题失手后要拿原名再试一次，试成了绑定要落到目录里的那部作品上。
func TestEnsureBindingRemoteRejectsStrayAnilistAndRetriesAltTitle(t *testing.T) {
	stray := animego.MatchResult{Matched: true, AnilistID: 435, EpisodeMap: map[int]animego.EpisodeRef{1: {DandanEpisodeID: 4350001}}}
	right := animego.MatchResult{Matched: true, AnilistID: 178868, EpisodeMap: map[int]animego.EpisodeRef{1: {DandanEpisodeID: 1788680001, Title: "第1话"}}}
	client := &fakeClient{matchByKw: map[string]animego.MatchResult{"魔法骑士雷阿斯": stray, "魔法騎士レイアース (2026)": right}}
	m, st, _ := newTestManager(t, client)
	src := NewRemoteSource(RemoteSourceOptions{
		SourceID: "web-a", CandidateID: "c1", URL: "https://example.test/ep1.m3u8", Title: "魔法骑士雷阿斯", Episode: 1,
		AnilistID: 178868, AltTitles: []string{"魔法騎士レイアース (2026)", "魔法骑士雷阿斯", ""},
	})

	b, dan := m.ensureBinding(context.Background(), src, src.Item())
	assert.Equal(t, "ok", dan.State)
	assert.Equal(t, int64(1788680001), b.DandanEpisodeID)
	assert.Equal(t, 178868, b.AnilistID)
	require.Len(t, client.matchIn, 2, "主标题命中别的作品后只该再试一个去重后的别名")
	assert.Equal(t, "魔法騎士レイアース (2026)", client.matchIn[1].Keyword)
	_, ok := st.Binding(src.Item().FileID)
	assert.True(t, ok)

	// 所有关键词都只命中别的作品：unmatched，理由说明命中了谁，且不落绑定。
	onlyStray := &fakeClient{matchRes: stray}
	m2, st2, _ := newTestManager(t, onlyStray)
	_, dan2 := m2.ensureBinding(context.Background(), src, src.Item())
	assert.Equal(t, "unmatched", dan2.State)
	assert.Contains(t, dan2.Reason, "435")
	_, ok = st2.Binding(src.Item().FileID)
	assert.False(t, ok)
}

// phase1 命中可能不带 anilistId：目录身份已知时绑定要写目录里的 id，进度才回写得到正确作品。
func TestEnsureBindingRemoteInheritsCatalogAnilistWhenMatchLacksIt(t *testing.T) {
	client := &fakeClient{matchRes: animego.MatchResult{Matched: true, EpisodeMap: map[int]animego.EpisodeRef{5: {DandanEpisodeID: 5}}}}
	m, _, _ := newTestManager(t, client)
	src := NewRemoteSource(RemoteSourceOptions{SourceID: "s", CandidateID: "c", URL: "https://example.test/a.mp4", Title: "t", Episode: 5, AnilistID: 135865})
	b, dan := m.ensureBinding(context.Background(), src, src.Item())
	assert.Equal(t, "ok", dan.State)
	assert.Equal(t, 135865, b.AnilistID)
}

// 本地文件真的算不出指纹（文件不可读）仍然是 unavailable，不走关键词猜测。
func TestEnsureBindingLocalHashFailureStaysUnavailable(t *testing.T) {
	client := &fakeClient{matchRes: animego.MatchResult{Matched: true}}
	m, _, dir := newTestManager(t, client)
	item := testItem(t, dir, 7)
	item.AbsPath = filepath.Join(dir, "missing.mkv")
	_, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "unavailable", dan.State)
	assert.Contains(t, dan.Reason, "指纹")
	assert.Equal(t, int32(0), client.matchCalls.Load())
}

// 集号无法识别时不猜 1：跳过匹配，避免把剧场版/特典当第 1 集
// 污染用户的 animego 账号。
func TestEnsureBindingSkipsWhenEpisodeUnknown(t *testing.T) {
	client := &fakeClient{matchRes: animego.MatchResult{Matched: true}}
	m, _, dir := newTestManager(t, client)
	item := testItem(t, dir, 7)
	item.Episode = nil
	item.ParsedNumber = nil

	_, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "unmatched", dan.State)
	assert.Contains(t, dan.Reason, "无法识别集号")
	assert.Equal(t, int32(0), client.matchCalls.Load(), "集号未知时不该发起匹配")
}

// 完全 miss → unmatched；episodeMap 缺该集号 → unmatched。
func TestEnsureBindingUnmatched(t *testing.T) {
	m, _, dir := newTestManager(t, &fakeClient{matchRes: animego.MatchResult{Matched: false}})
	item := testItem(t, dir, 7)
	_, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "unmatched", dan.State)

	m2, _, dir2 := newTestManager(t, &fakeClient{matchRes: animego.MatchResult{
		Matched:    true,
		EpisodeMap: map[int]animego.EpisodeRef{1: {DandanEpisodeID: 1}},
	}})
	item2 := testItem(t, dir2, 7)
	_, dan2 := m2.ensureBinding(context.Background(), NewLocalSource(item2), item2)
	assert.Equal(t, "unmatched", dan2.State)
	assert.Contains(t, dan2.Reason, "第 7 集")
}

// 服务不可达 → unavailable，且理由是可读中文（本地播放不受影响的降级路径）。
func TestEnsureBindingUnavailable(t *testing.T) {
	client := &fakeClient{matchErr: &animego.Error{Kind: animego.ErrUnavailable, Op: "match"}}
	m, _, dir := newTestManager(t, client)
	item := testItem(t, dir, 7)
	_, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "unavailable", dan.State)
	assert.Contains(t, dan.Reason, "不可达")
}

// 无客户端（纯离线）→ none。
func TestEnsureBindingOffline(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	item := testItem(t, dir, 7)
	_, dan := m.ensureBinding(context.Background(), NewLocalSource(item), item)
	assert.Equal(t, "none", dan.State)
}

// CQ3 的核心承诺：animego 慢不得拖住本地播放。
// 匹配接口卡住时，Play 必须已经把 mpv 起起来并立即返回。
func TestPlayLaunchesBeforeAnimego(t *testing.T) {
	blocked := make(chan struct{})
	client := &slowClient{block: blocked}
	m, _, dir := newTestManager(t, client)
	item := testItem(t, dir, 7)

	launched := make(chan struct{})
	m.opts.Launch = func(context.Context, mpv.LaunchOptions) (*mpv.Player, error) {
		close(launched)
		return nil, errors.New("stub：本用例只验证启动时序")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.Play(context.Background(), NewLocalSource(item), "")
	}()

	select {
	case <-launched:
	case <-time.After(3 * time.Second):
		t.Fatal("匹配接口阻塞时 mpv 仍未启动 —— 本地播放被 animego 拖住了")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Play 未能在匹配阻塞时立即返回")
	}
	close(blocked)
}

// slowClient 的 Match 会一直阻塞到 block 关闭。
type slowClient struct {
	fakeClient
	block chan struct{}
}

func (s *slowClient) Match(ctx context.Context, _ animego.MatchInput) (animego.MatchResult, error) {
	select {
	case <-s.block:
	case <-ctx.Done():
	}
	return animego.MatchResult{}, ctx.Err()
}

// Play 对不存在的文件给出文件系统类错误（明确错误，非黑屏）。
func TestPlayMissingFile(t *testing.T) {
	m, _, _ := newTestManager(t, nil)
	item := library.Item{FileID: "x", FileName: "x.mkv", AbsPath: "/不存在/x.mkv"}
	_, err := m.Play(context.Background(), NewLocalSource(item), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "不存在或已被移动")
}

// progressUpdate 的规则表。
func TestProgressUpdate(t *testing.T) {
	cases := []struct {
		name       string
		prev       store.Progress
		hadPrev    bool
		st         mpv.State
		eof        bool
		wantWrite  bool
		wantDone   bool
		wantSynced bool
	}{
		{name: "开播不足5秒不写", st: mpv.State{TimePos: 3, Duration: 1400}, wantWrite: false},
		{name: "正常进度写入", st: mpv.State{TimePos: 100, Duration: 1400}, wantWrite: true},
		{name: "过九成算看完", st: mpv.State{TimePos: 1300, Duration: 1400}, wantWrite: true, wantDone: true},
		{name: "eof即看完", st: mpv.State{TimePos: 60, Duration: 0}, eof: true, wantWrite: true, wantDone: true},
		{
			name: "秒退不砸掉旧进度",
			prev: store.Progress{PositionSec: 300, DurationSec: 1400}, hadPrev: true,
			st: mpv.State{TimePos: 1, Duration: 0}, wantWrite: false,
		},
		{
			name: "看完标记保持",
			prev: store.Progress{PositionSec: 1400, DurationSec: 1400, Completed: true, Synced: true}, hadPrev: true,
			st: mpv.State{TimePos: 30, Duration: 1400}, wantWrite: true, wantDone: true, wantSynced: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, write := progressUpdate(tc.prev, tc.hadPrev, tc.st, tc.eof, 123)
			assert.Equal(t, tc.wantWrite, write)
			if write {
				assert.Equal(t, tc.wantDone, p.Completed)
				assert.Equal(t, tc.wantSynced, p.Synced)
				assert.Equal(t, tc.st.TimePos, p.PositionSec)
			}
		})
	}
}

func TestPlaybackFailureOnlyMarksAbnormalSessionEnd(t *testing.T) {
	remote := NewRemoteSource(RemoteSourceOptions{SourceID: "s", CandidateID: "c", URL: "https://example.test/a.mp4", Title: "t", Episode: 1})
	for _, reason := range []string{"", "eof", "stop", "quit", "redirect"} {
		assert.Nil(t, playbackFailureFor(remote, "remote|a", reason, nil, false, 123), reason)
	}
	failure := playbackFailureFor(remote, "remote|a", "error", nil, false, 123)
	require.NotNil(t, failure)
	assert.Equal(t, "remote|a", failure.FileID)
	assert.Equal(t, int64(123), failure.At)
	assert.NotEmpty(t, failure.Reason)
	assert.NotNil(t, playbackFailureFor(remote, "remote|b", "", errors.New("mpv died"), false, 124))

	// 在线流提前到达 eof 是来源故障，要进自动换源通道，而不是当成正常播完。
	premature := playbackFailureFor(remote, "remote|c", "eof", nil, true, 125)
	require.NotNil(t, premature)
	assert.Contains(t, premature.Reason, "提前结束")
}

func TestPrematureEOFOnlyForNetworkStreamsWithKnownDuration(t *testing.T) {
	remote := NewRemoteSource(RemoteSourceOptions{SourceID: "s", CandidateID: "c", URL: "https://example.test/a.mp4", Title: "t", Episode: 1})
	local := NewLocalSource(library.Item{FileID: "local|1", FileName: "a.mkv"})
	assert.True(t, prematureEOF(remote, mpv.State{TimePos: 20, Duration: 1400}, true))
	assert.False(t, prematureEOF(remote, mpv.State{TimePos: 1395, Duration: 1400}, true), "播到尾")
	assert.False(t, prematureEOF(remote, mpv.State{TimePos: 20, Duration: 0}, true), "时长未知无从判断")
	assert.False(t, prematureEOF(remote, mpv.State{TimePos: 20, Duration: 1400}, false), "不是 eof")
	assert.False(t, prematureEOF(local, mpv.State{TimePos: 20, Duration: 1400}, true), "本地文件不按此判定")
}

func TestPickTitle(t *testing.T) {
	ep := 7
	title := "标题"
	item := library.Item{FileName: "f.mkv", ParsedTitle: &title, Episode: &ep}
	assert.Equal(t, "芙莉莲 第7集", pickTitle(store.Binding{Title: "芙莉莲", Episode: 7}, item))
	assert.Equal(t, "标题", pickTitle(store.Binding{}, item))
	assert.Equal(t, "f.mkv", pickTitle(store.Binding{}, library.Item{FileName: "f.mkv"}))
}

// mpv 缺失：Play 直接返回带安装指引的播放类错误，不会去调 Launch。
func TestPlayWithoutMPVGivesGuidance(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	m.opts.MPV = mpv.NewRuntimeWith(func(string) (mpv.Info, error) {
		return mpv.Info{}, errors.New("未找到 mpv")
	}, "")
	m.opts.Launch = func(context.Context, mpv.LaunchOptions) (*mpv.Player, error) {
		t.Fatal("mpv 缺失时不应启动")
		return nil, nil
	}

	_, err := m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	var ce *errs.E
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, errs.CategoryPlayback, ce.Category)
	assert.Contains(t, ce.UserFacing(), "重新检测")
	assert.False(t, m.Status().Playing)
}

// 共享状态里的路径就是喂给 Launch 的路径；Redetect 后立刻生效（不必重启）。
func TestPlayUsesRuntimeMPVPath(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	path := "/first/mpv"
	m.opts.MPV = mpv.NewRuntimeWith(func(string) (mpv.Info, error) {
		return mpv.Info{Path: path, Version: "0.41.0"}, nil
	}, "")
	var got string
	m.opts.Launch = func(_ context.Context, o mpv.LaunchOptions) (*mpv.Player, error) {
		got = o.MPVPath
		return nil, errors.New("到此为止")
	}

	_, err := m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	require.Error(t, err)
	assert.Equal(t, "/first/mpv", got)

	path = "/second/mpv"
	_, err = m.opts.MPV.Redetect("")
	require.NoError(t, err)
	_, _ = m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	assert.Equal(t, "/second/mpv", got)
}

// 本地文件不带流式缓存参数，HTTP 流才带（判定只看交给 mpv 的路径形状）。
func TestIsNetworkStream(t *testing.T) {
	assert.False(t, isNetworkStream("/Volumes/anime/ep01.mkv"))
	assert.False(t, isNetworkStream(`C:\anime\ep01.mkv`))
	assert.True(t, isNetworkStream("http://127.0.0.1:8823/stream/cap/t/hash/0"))
	assert.True(t, isNetworkStream("HTTPS://media.example/ep.m3u8"))
}

func TestPlayLocalFileIsNotANetworkStream(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	var got mpv.LaunchOptions
	m.opts.Launch = func(_ context.Context, o mpv.LaunchOptions) (*mpv.Player, error) {
		got = o
		return nil, errors.New("到此为止")
	}
	_, _ = m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	assert.False(t, got.NetworkStream)
}

// 画质增强（Anime4K）的着色器每次起播现取：改了设置，下一次起播就按新的来。
func TestPlayLoadsCurrentShaders(t *testing.T) {
	m, _, dir := newTestManager(t, nil)
	shaders := []string{"/rt/anime4k/a.glsl", "/rt/anime4k/b.glsl"}
	m.opts.Shaders = func() []string { return shaders }
	var got mpv.LaunchOptions
	m.opts.Launch = func(_ context.Context, o mpv.LaunchOptions) (*mpv.Player, error) {
		got = o
		return nil, errors.New("到此为止")
	}
	_, _ = m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	assert.Equal(t, []string{"/rt/anime4k/a.glsl", "/rt/anime4k/b.glsl"}, got.Shaders)

	shaders = nil
	_, _ = m.Play(context.Background(), NewLocalSource(testItem(t, dir, 1)), "")
	assert.Empty(t, got.Shaders)

	applied, err := m.RefreshShaders()
	require.NoError(t, err)
	assert.False(t, applied, "没有在播时只是等下次起播")
}

// ---------- 看完回写失败必须可见（CQ3：错误不静默） ----------

// syncFailClient 让 MarkWatched 按注入的错误失败。
type syncFailClient struct {
	fakeClient
	markErr error
}

func (c *syncFailClient) MarkWatched(context.Context, int, int) error { return c.markErr }
func (c *syncFailClient) LoggedIn() bool                              { return true }

// syncFixture 造一个「这一集已看完、还没同步」的收尾场景。
// 不起真 mpv：syncWatched 从 store 读进度、从 session 读绑定，两者都不碰播放器。
func syncFixture(t *testing.T, client AnimegoClient) (*Manager, *session, string) {
	t.Helper()
	m, st, dir := newTestManager(t, client)
	item := testItem(t, dir, 3)
	require.NoError(t, st.SetProgress(item.FileID, store.Progress{
		PositionSec: 1400, DurationSec: 1400, Completed: true, Synced: false,
	}))
	binding := store.Binding{AnilistID: 42, Episode: 3, Title: "测试番剧"}
	// 与真实流程一致：开播时的匹配既在会话里，也落了盘
	require.NoError(t, st.SetBinding(item.FileID, binding))
	sess := &session{
		item:    item,
		binding: binding,
	}
	return m, sess, dir
}

func TestSyncFailureIsVisibleInStatus(t *testing.T) {
	m, sess, _ := syncFixture(t, &syncFailClient{
		markErr: &animego.Error{Kind: animego.ErrUnavailable, Op: "markWatched"},
	})

	m.syncWatched(sess)

	// 只写日志等于没说：mpv 已经退出，用户面前什么都不会变。
	got := m.Status().Sync
	require.NotNil(t, got, "回写失败了，Status 里却没有任何痕迹")
	assert.Equal(t, "failed", got.State)
	// 说清是哪一集 —— 只说「同步失败」用户无从下手
	assert.Equal(t, "测试番剧", got.Title)
	assert.Equal(t, 3, got.Episode)
	assert.Contains(t, got.Reason, "暂不可达")
	assert.NotEmpty(t, got.Recovery, "必须给一个用户能做的动作")
	assert.NotZero(t, got.At)
}

// 登录过期与服务不可达的恢复动作必须不同：一个要去重新登录，一个只要等。
func TestSyncFailureRecoveryDependsOnCause(t *testing.T) {
	expired, sess, _ := syncFixture(t, &syncFailClient{
		markErr: &animego.Error{Kind: animego.ErrAuthExpired, Op: "markWatched"},
	})
	expired.syncWatched(sess)
	assert.Contains(t, expired.Status().Sync.Recovery, "重新登录")

	limited, sess2, _ := syncFixture(t, &syncFailClient{
		markErr: &animego.Error{Kind: animego.ErrRateLimited, Op: "markWatched"},
	})
	limited.syncWatched(sess2)
	assert.Contains(t, limited.Status().Sync.Reason, "限流")
	assert.NotContains(t, limited.Status().Sync.Recovery, "重新登录")
}

// 回写成功后横幅要自己消失，不用用户手动关。
func TestSyncSuccessClearsPreviousFailure(t *testing.T) {
	m, sess, _ := syncFixture(t, &syncFailClient{
		markErr: &animego.Error{Kind: animego.ErrUnavailable, Op: "markWatched"},
	})
	m.syncWatched(sess)
	require.NotNil(t, m.Status().Sync)

	// 同一个 Manager 换一个会成功的客户端，再收尾一次
	ok, sess2, _ := syncFixture(t, &fakeClient{loggedIn: true})
	m.opts.Client = ok.opts.Client
	m.opts.Store = ok.opts.Store
	m.syncWatched(sess2)

	assert.Nil(t, m.Status().Sync, "已经同步上去了，横幅还挂着就是在误导用户")
}

// 一切正常时 Status 里不该有这个字段 —— 每看完一集报一次「已同步」是噪音，
// 而噪音会让人学会忽略这块区域。
func TestSyncSilentWhenNothingWrong(t *testing.T) {
	m, sess, _ := syncFixture(t, &fakeClient{loggedIn: true})
	m.syncWatched(sess)
	assert.Nil(t, m.Status().Sync)
}

// 停止播放之后、收尾回写之前，用户在媒体库改了作品关联（匹配被作废）：不能再写到旧作品上。
func TestSyncSkipsWhenAssociationChangedBeforeWriteback(t *testing.T) {
	client := &fakeClient{loggedIn: true}
	m, sess, _ := syncFixture(t, client)
	_, err := m.opts.Store.ApplyAssociation("k", &store.Association{Mode: store.AssociationManual, AnilistID: 7}, []string{sess.item.FileID})
	require.NoError(t, err)

	m.syncWatched(sess)

	assert.Empty(t, client.marked, "匹配已作废，不能按开播时的快照回写")
	p, _ := m.opts.Store.Progress(sess.item.FileID)
	assert.False(t, p.Synced)
	assert.Nil(t, m.Status().Sync, "这不是回写失败，不该挂失败横幅")
}

// changingClient 在回写请求「途中」改掉作品关联。
type changingClient struct {
	fakeClient
	during func()
}

func (c *changingClient) MarkWatched(ctx context.Context, id int, ep int) error {
	c.during()
	return c.fakeClient.MarkWatched(ctx, id, ep)
}

// 回写途中关联被改：这一集已经写到了旧作品上，但不能标成「已回写」，重看看完时要按新关联再写一次。
func TestSyncDoesNotMarkSyncedWhenAssociationChangesMidway(t *testing.T) {
	client := &changingClient{fakeClient: fakeClient{loggedIn: true}}
	m, sess, _ := syncFixture(t, client)
	client.during = func() {
		_, err := m.opts.Store.ApplyAssociation("k", &store.Association{Mode: store.AssociationNone}, []string{sess.item.FileID})
		require.NoError(t, err)
	}

	m.syncWatched(sess)

	assert.Equal(t, []int{3}, client.marked)
	p, _ := m.opts.Store.Progress(sess.item.FileID)
	assert.True(t, p.Completed)
	assert.False(t, p.Synced)
}

type commentsErrClient struct {
	fakeClient
	commentsErr error
}

func (c *commentsErrClient) Comments(context.Context, int64) ([]danmaku.Comment, error) {
	return nil, c.commentsErr
}

// resolveDanmaku 在匹配未完成或弹幕拉取失败时记录清晰的后台日志；会话被主动取消时不刷噪音。
func TestResolveDanmakuLogsFailuresWithoutNoise(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	// 1. ensureBinding 返回非 ok（如无客户端 state=none 且有 Reason）
	mOffline, _, dir := newTestManager(t, nil)
	item := testItem(t, dir, 7)
	sess1 := &session{
		src:          NewLocalSource(item),
		item:         item,
		ctx:          context.Background(),
		danmakuReady: make(chan struct{}),
		assTarget:    filepath.Join(dir, "d1.ass"),
	}
	mOffline.resolveDanmaku(sess1)
	<-sess1.danmakuReady
	assert.Contains(t, buf.String(), "player: 弹幕匹配未完成（ep.mkv，state=none）：未配置 animego 服务")

	// 2. fetchAndPrepareDanmaku 拉取弹幕失败
	buf.Reset()
	client := &commentsErrClient{
		fakeClient: fakeClient{matchRes: animego.MatchResult{
			Matched:    true,
			AnilistID:  9527,
			EpisodeMap: map[int]animego.EpisodeRef{7: {DandanEpisodeID: 184300007, Title: "第7话"}},
		}},
		commentsErr: &animego.Error{Kind: animego.ErrUnavailable, Op: "comments"},
	}
	mErr, _, dir2 := newTestManager(t, client)
	item2 := testItem(t, dir2, 7)
	sess2 := &session{
		src:          NewLocalSource(item2),
		item:         item2,
		ctx:          context.Background(),
		danmakuReady: make(chan struct{}),
		assTarget:    filepath.Join(dir2, "d2.ass"),
	}
	mErr.resolveDanmaku(sess2)
	<-sess2.danmakuReady
	assert.Contains(t, buf.String(), "player: 弹幕拉取或准备失败（ep.mkv，ep=184300007）：")
	assert.Contains(t, buf.String(), "animego 服务暂不可达")

	// 3. 会话 ctx 已取消（如切集）时不记录取消噪音
	buf.Reset()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sess3 := &session{
		src:          NewLocalSource(item2),
		item:         item2,
		ctx:          canceledCtx,
		danmakuReady: make(chan struct{}),
		assTarget:    filepath.Join(dir2, "d3.ass"),
	}
	mErr.resolveDanmaku(sess3)
	<-sess3.danmakuReady
	assert.Empty(t, buf.String())
}

type bufferedStream struct{ *streamSource }

func (bufferedStream) CacheWaitSeconds() int { return 16 }

func TestStreamCacheWaitLaunch(t *testing.T) {
	m, _, _ := newTestManager(t, &fakeClient{})
	var launched []int
	m.opts.Launch = func(_ context.Context, opts mpv.LaunchOptions) (*mpv.Player, error) {
		assert.True(t, opts.NetworkStream)
		assert.Equal(t, len(launched) == 0, opts.TorrentStream)
		launched = append(launched, opts.CacheWaitSeconds)
		return nil, errors.New("stub launch")
	}
	src := torrentLike(1, "Show", 1, nil)
	_, err := m.Play(context.Background(), bufferedStream{src}, "")
	require.Error(t, err)
	_, err = m.Play(context.Background(), src, "")
	require.Error(t, err)
	assert.Equal(t, []int{16, 0}, launched)
}
