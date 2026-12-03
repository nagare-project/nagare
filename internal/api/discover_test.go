package api

import (
	"context"
	"errors"
	"github.com/nagare-project/nagare/internal/animego"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

type catalogStub struct {
	mu           sync.Mutex
	calls        map[string]int
	seasonalKeys []string
	failTrending bool
}

func (f *catalogStub) batch(key string) ([]animego.CatalogMedia, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[key]++
	if key == "trending" && f.failTrending {
		return nil, errors.New("upstream 502")
	}
	return []animego.CatalogMedia{{AnilistID: 1, TitleChinese: "作品", Format: "TV", Status: "RELEASING", CoverImageURL: "https://s4.anilist.co/a.jpg"}}, nil
}
func (f *catalogStub) Trending(context.Context) ([]animego.CatalogMedia, error) {
	return f.batch("trending")
}
func (f *catalogStub) Seasonal(_ context.Context, season string, year int) ([]animego.CatalogMedia, error) {
	return f.batch(season + time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Format("2006"))
}
func (f *catalogStub) Gems(context.Context) ([]animego.CatalogMedia, error) { return f.batch("gems") }
func (f *catalogStub) YearlyTop(context.Context, int) ([]animego.CatalogMedia, error) {
	return f.batch("yearly")
}
func (f *catalogStub) Detail(context.Context, int) (animego.CatalogMedia, error) {
	return animego.CatalogMedia{AnilistID: 1, TitleNative: "作品"}, nil
}
func (f *catalogStub) Schedule(context.Context) (animego.ScheduleData, error) {
	_, err := f.batch("schedule")
	item := animego.ScheduleItem{CatalogMedia: animego.CatalogMedia{AnilistID: 1, TitleNative: "作品"}, Episode: 3, AiringAt: 1788656400}
	return animego.ScheduleData{Groups: map[string][]animego.ScheduleItem{"server-date": {item, item}}}, err
}
func catalogService(f CatalogReader) *DiscoverService {
	a := NewRemoteArt("https://animego.example", 8)
	a.SetPrefix("/art/test")
	return NewDiscoverService(f, a)
}
func TestDiscoverPartialFailureCacheAndYearBoundary(t *testing.T) {
	f := &catalogStub{failTrending: true}
	s := catalogService(f)
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s.cache.now = func() time.Time { return now }
	for range 2 {
		view, err := s.View(context.Background())
		require.NoError(t, err)
		require.Equal(t, "WINTER", view.Season)
		require.Equal(t, 2027, view.Year)
		require.NotEmpty(t, view.Trending.Error)
		require.NotNil(t, view.Trending.Items, "出错的板块给空数组，不是 null")
		require.Empty(t, view.Trending.Items)
		require.Len(t, view.Seasonal.Items, 1)
		require.Equal(t, 1, view.SeasonTotal)
	}
	require.Equal(t, 2, f.calls["trending"], "失败不缓存")
	require.Equal(t, 1, f.calls["WINTER2027"])
	require.Zero(t, f.calls["FALL2026"], "不再读上季")
	require.Zero(t, f.calls["SPRING2027"], "不再读下季")
	now = now.Add(11 * time.Minute)
	_, err := s.View(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, f.calls["WINTER2027"])
	require.Equal(t, 1, f.calls["schedule"])
}

// 发现页的本季与季度页（/api/seasonal）是同一个缓存键：先开发现页、再翻到当季，不再请求一次。
func TestDiscoverSharesSeasonCacheWithSeasonalPage(t *testing.T) {
	f := &catalogStub{}
	s := catalogService(f)
	s.cache.now = func() time.Time { return time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC) }
	_, err := s.View(context.Background())
	require.NoError(t, err)
	_, err = s.Seasonal(context.Background(), "FALL", 2026)
	require.NoError(t, err)
	require.Equal(t, 1, f.calls["FALL2026"])
}

func TestSchedulePreservesUnixDeduplicatesAndSharesCache(t *testing.T) {
	f := &catalogStub{}
	s := catalogService(f)
	_, err := s.View(context.Background())
	require.NoError(t, err)
	v, err := s.ScheduleView(context.Background(), func(id int) bool { return id == 1 })
	require.NoError(t, err)
	require.Len(t, v.Airings, 1)
	require.Equal(t, int64(1788656400), v.Airings[0].AiringAt)
	require.True(t, v.Airings[0].InLibrary)
	require.Equal(t, 1, f.calls["schedule"])
}
func TestProjectionSanitizesAndFallsBack(t *testing.T) {
	s := catalogService(&catalogStub{})
	rows := []animego.CatalogMedia{
		{AnilistID: 1, TitleChinese: " 中文 ", TitleRomaji: "R", Description: `<script>bad()</script><b>A &amp; B</b>`, TrailerID: "abcdefghijk", TrailerSite: "youtube"},
		{AnilistID: 2, TitleRomaji: "R", TitleNative: "日"}, {AnilistID: 3, TitleNative: "日"}, {AnilistID: 4},
	}
	v := s.summaries(rows)
	require.Len(t, v, 3)
	require.Equal(t, "中文", v[0].Title)
	// 罗马音单独留着：nyaa 与不少字幕组只用罗马音登记发布，磁力搜索要拿它再搜一遍
	require.Equal(t, "R", v[0].TitleRomaji)
	require.Equal(t, "A & B", v[0].Description)
	require.Equal(t, "abcdefghijk", v[0].TrailerID)
	require.Equal(t, "R", v[1].Title)
	require.Equal(t, "日", v[2].Title)
}

func TestAiredEpisodesSurviveSeasonalAndDetailProjection(t *testing.T) {
	f := &catalogStub{}
	s := catalogService(f)
	s.cache.now = func() time.Time { return time.Unix(1788656401, 0) }
	_, err := s.View(context.Background()) // 顺带读好放送快照
	require.NoError(t, err)
	seasonal, err := s.Seasonal(context.Background(), "SUMMER", 2026)
	require.NoError(t, err)
	require.Equal(t, &Airing{Episode: 3, At: 1788656400}, seasonal.Items[0].RecentAiring)
	detail, err := s.Detail(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, &Airing{Episode: 3, At: 1788656400}, detail.RecentAiring)
	require.Nil(t, detail.NextAiring)
	require.Equal(t, 1, f.calls["schedule"], "复用放送快照")
}

func TestRecentAiringsIgnoreFutureAndInvalidEpisodes(t *testing.T) {
	schedule := animego.ScheduleData{Groups: map[string][]animego.ScheduleItem{"day": {
		{CatalogMedia: animego.CatalogMedia{AnilistID: 1}, Episode: 4, AiringAt: 99},
		{CatalogMedia: animego.CatalogMedia{AnilistID: 1}, Episode: 5, AiringAt: 101},
		{CatalogMedia: animego.CatalogMedia{AnilistID: 1}, Episode: 3, AiringAt: 90},
		{CatalogMedia: animego.CatalogMedia{AnilistID: 2}, Episode: 0, AiringAt: 99},
		{CatalogMedia: animego.CatalogMedia{AnilistID: 3}, Episode: 1, AiringAt: 0},
	}}}
	require.Equal(t, map[int]*Airing{1: {Episode: 4, At: 99}}, recentAirings(schedule, 100))
}
func TestReadCacheIndependentKeysAndCanceledWaiter(t *testing.T) {
	cache := newReadCache()
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := cachedRead(ctx, cache, "slow", time.Minute, func(context.Context) (int, error) { close(started); <-release; return 7, nil })
		done <- err
	}()
	<-started
	fast, err := cachedRead(context.Background(), cache, "fast", time.Minute, func(context.Context) (int, error) { return 9, nil })
	require.NoError(t, err)
	require.Equal(t, 9, fast)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	close(release)
	v, err := cachedRead(context.Background(), cache, "slow", time.Minute, func(context.Context) (int, error) { t.Error("duplicate load"); return 0, nil })
	require.NoError(t, err)
	require.Equal(t, 7, v)
}

// 季度浏览：任意年份季度可查、十分钟内同键不重复请求、参数不合法直接拒绝，
// 放送快照已在缓存时顺带补最近已播。
func TestSeasonalViewCachesAndValidates(t *testing.T) {
	f := &catalogStub{}
	s := catalogService(f)
	s.cache.now = func() time.Time { return time.Unix(1788656401, 0) }
	_, _, err := s.schedule(context.Background())
	require.NoError(t, err)

	view, err := s.Seasonal(context.Background(), "fall", 2024)
	require.NoError(t, err)
	require.Equal(t, "FALL", view.Season)
	require.Equal(t, 2024, view.Year)
	require.Len(t, view.Items, 1)
	require.Equal(t, &Airing{Episode: 3, At: 1788656400}, view.Items[0].RecentAiring)
	_, err = s.Seasonal(context.Background(), "FALL", 2024)
	require.NoError(t, err)
	require.Equal(t, 1, f.calls["FALL2024"], "十分钟内同季不重复请求")

	_, err = s.Seasonal(context.Background(), "AUTUMN", 2024)
	require.Error(t, err)
	_, err = s.Seasonal(context.Background(), "FALL", 1800)
	require.Error(t, err)
}

func TestSummaryProjectsPositiveBgmIDOnly(t *testing.T) {
	s := catalogService(&catalogStub{})
	pos, zero, neg := 665390, 0, -5
	require.Equal(t, 665390, s.summary(animego.CatalogMedia{AnilistID: 213805, BgmID: &pos, TitleChinese: "冰之城墙 第二季"}).BgmID)
	require.Equal(t, 0, s.summary(animego.CatalogMedia{AnilistID: 1, BgmID: nil, TitleChinese: "空"}).BgmID)
	require.Equal(t, 0, s.summary(animego.CatalogMedia{AnilistID: 2, BgmID: &zero, TitleChinese: "零"}).BgmID)
	require.Equal(t, 0, s.summary(animego.CatalogMedia{AnilistID: 3, BgmID: &neg, TitleChinese: "负"}).BgmID)
}
