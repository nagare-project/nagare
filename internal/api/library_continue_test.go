package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/store"
)

func newContinueEnv(t *testing.T, files ...string) (*LibraryService, *store.Store, map[string]string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "anime")
	for _, rel := range files {
		writeGoldenMedia(t, root, rel, 2<<20)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)
	_, err = st.AddFolder(root)
	require.NoError(t, err)
	lib := NewLibraryService(st)
	lib.SetArtPrefix("/art/cap")
	lib.Rescan()

	byName := map[string]string{}
	for _, c := range lib.View().Clusters {
		for _, g := range c.Groups {
			for _, it := range g.Items {
				byName[it.FileName] = it.FileID
			}
		}
	}
	return lib, st, byName
}

func TestContinueWatchingPromotesNextEpisodeAfterCompletion(t *testing.T) {
	ep1 := "[SweetSub] Koori - 01 [1080p].mkv"
	ep2 := "[SweetSub] Koori - 02 [1080p].mkv"
	ep3 := "[SweetSub] Koori - 03 [1080p].mkv"
	lib, st, ids := newContinueEnv(t, "Koori/"+ep1, "Koori/"+ep2, "Koori/"+ep3)

	require.NoError(t, st.SetBinding(ids[ep1], store.Binding{
		AnilistID: 154587, Episode: 1, Title: "冰之城墙 第二季", EpisodeTitle: "第1话", CoverURL: frierenCover, MatchedAt: 10,
	}))
	// 第 1 集正常看到 92% 标记完成：应顺延推出尚未观看的第 2 集，并继承作品标题与封面但不借用第 1 集分集标题。
	require.NoError(t, st.SetProgress(ids[ep1], store.Progress{
		PositionSec: 1310, DurationSec: 1420, Completed: true, UpdatedAt: 2000,
	}))

	cw := lib.View().ContinueWatching
	require.Len(t, cw, 1)
	assert.Equal(t, ids[ep2], cw[0].FileID)
	require.NotNil(t, cw[0].Episode)
	assert.Equal(t, 2, *cw[0].Episode)
	assert.Equal(t, "冰之城墙 第二季", cw[0].Title)
	assert.Empty(t, cw[0].EpisodeTitle)
	assert.NotEmpty(t, cw[0].Cover)
	assert.Zero(t, cw[0].PositionSec)
	assert.Zero(t, cw[0].DurationSec)
	assert.Equal(t, int64(2000), cw[0].UpdatedAt)

	// 若看完最后一集（第 3 集），整部看完后不再挂在继续观看。
	require.NoError(t, st.SetProgress(ids[ep2], store.Progress{
		PositionSec: 1400, DurationSec: 1420, Completed: true, UpdatedAt: 3000,
	}))
	require.NoError(t, st.SetProgress(ids[ep3], store.Progress{
		PositionSec: 1400, DurationSec: 1420, Completed: true, UpdatedAt: 4000,
	}))
	assert.Empty(t, lib.View().ContinueWatching)
}

func TestContinueWatchingIncludesRewatchedCompletedEpisode(t *testing.T) {
	ep1 := "[SweetSub] Koori - 01 [1080p].mkv"
	ep2 := "[SweetSub] Koori - 02 [1080p].mkv"
	lib, st, ids := newContinueEnv(t, "Koori/"+ep1, "Koori/"+ep2)

	// 已标记看完的第 1 集重看到一半（203s / 1430s = 14.2% < 90%）：应重新出现在继续观看。
	require.NoError(t, st.SetProgress(ids[ep1], store.Progress{
		PositionSec: 203, DurationSec: 1430, Completed: true, UpdatedAt: 5000,
	}))

	cw := lib.View().ContinueWatching
	require.Len(t, cw, 1)
	assert.Equal(t, ids[ep1], cw[0].FileID)
	assert.InDelta(t, 203, cw[0].PositionSec, 1e-6)
	assert.InDelta(t, 1430, cw[0].DurationSec, 1e-6)

	// 同一集若停在 91%（>= 90% 且 Completed=true），视为已看完而非重看中，应推第 2 集。
	require.NoError(t, st.SetProgress(ids[ep1], store.Progress{
		PositionSec: 1302, DurationSec: 1430, Completed: true, UpdatedAt: 6000,
	}))
	cw = lib.View().ContinueWatching
	require.Len(t, cw, 1)
	assert.Equal(t, ids[ep2], cw[0].FileID)
}

func TestContinueWatchingSkipsDuplicateGroupFinishedEpisodeAndPrefersSameGroup(t *testing.T) {
	ep1a := "[SweetSub] Show - 01 [1080p].mkv"
	ep2a := "[SweetSub] Show - 02 [1080p].mkv"
	ep2b := "[LoliHouse] Show - 02 [1080p].mkv"
	ep3a := "[SweetSub] Show - 03 [1080p].mkv"
	ep3b := "[LoliHouse] Show - 03 [1080p].mkv"
	lib, st, ids := newContinueEnv(t, "Show/"+ep1a, "Show/"+ep2a, "Show/"+ep2b, "Show/"+ep3a, "Show/"+ep3b)

	// 看完 SweetSub 的第 1 集，且 LoliHouse 的第 2 集此前已看完：应跳过第 2 集并优先推荐同字幕组 SweetSub 的第 3 集。
	require.NoError(t, st.SetProgress(ids[ep2b], store.Progress{
		PositionSec: 1400, DurationSec: 1420, Completed: true, UpdatedAt: 1000,
	}))
	require.NoError(t, st.SetProgress(ids[ep1a], store.Progress{
		PositionSec: 1400, DurationSec: 1420, Completed: true, UpdatedAt: 2000,
	}))

	cw := lib.View().ContinueWatching
	require.Len(t, cw, 1)
	assert.Equal(t, ids[ep3a], cw[0].FileID)
}

func TestContinueWatchingIgnoresShortMisclickAndKeepsEarlierProgress(t *testing.T) {
	ep1 := "[SweetSub] Show - 01 [1080p].mkv"
	ep2 := "[SweetSub] Show - 02 [1080p].mkv"
	lib, st, ids := newContinueEnv(t, "Show/"+ep1, "Show/"+ep2)

	require.NoError(t, st.SetProgress(ids[ep1], store.Progress{
		PositionSec: 400, DurationSec: 1420, Completed: false, UpdatedAt: 1000,
	}))
	// 误点第 2 集只看了 10 秒就退：不应覆盖第 1 集的真实续播进度。
	require.NoError(t, st.SetProgress(ids[ep2], store.Progress{
		PositionSec: 10, DurationSec: 1420, Completed: false, UpdatedAt: 2000,
	}))

	cw := lib.View().ContinueWatching
	require.Len(t, cw, 1)
	assert.Equal(t, ids[ep1], cw[0].FileID)
	assert.InDelta(t, 400, cw[0].PositionSec, 1e-6)
}

type continueBannerCatalogStub struct {
	catalogStub
	detailFn func(context.Context, int) (animego.CatalogMedia, error)
}

func (s *continueBannerCatalogStub) Detail(ctx context.Context, id int) (animego.CatalogMedia, error) {
	return s.detailFn(ctx, id)
}

func TestGetLibraryEnrichesContinueWatchingBannerFromCacheWithoutNetwork(t *testing.T) {
	ep1 := "[SweetSub] Koori - 01 [1080p].mkv"
	lib, st, ids := newContinueEnv(t, "Koori/"+ep1)
	require.NoError(t, st.SetBinding(ids[ep1], store.Binding{
		AnilistID: 207329, Episode: 1, Title: "测试作品", CoverURL: frierenCover, MatchedAt: 10,
	}))
	require.NoError(t, st.SetProgress(ids[ep1], store.Progress{
		PositionSec: 400, DurationSec: 1420, Completed: false, UpdatedAt: 1000,
	}))

	detailCalls := 0
	stub := &continueBannerCatalogStub{detailFn: func(_ context.Context, id int) (animego.CatalogMedia, error) {
		detailCalls++
		return animego.CatalogMedia{
			AnilistID:      id,
			TitleChinese:   "测试作品",
			CoverImageURL:  frierenCover,
			BannerImageURL: "https://s4.anilist.co/file/anilistcdn/media/anime/banner/207329-banner.jpg",
		}, nil
	}}
	cacheDir := t.TempDir()
	art1 := NewRemoteArt("", 64)
	art1.SetPrefix("/art/cap/r/")
	mux := http.NewServeMux()
	h := New(Deps{Store: st, Lib: lib, Catalog: stub, CatalogCacheDir: cacheDir, RemoteArt: art1})
	h.Register(mux)

	getContinue := func() ViewContinue {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library", nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var env struct {
			Data LibraryView `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		require.Len(t, env.Data.ContinueWatching, 1)
		return env.Data.ContinueWatching[0]
	}

	// 未命中目录缓存时不发网络请求，banner 留空（前端退回 cover）
	first := getContinue()
	assert.Empty(t, first.Banner)
	assert.Zero(t, detailCalls, "GET /api/library 不应因补横幅发起上游网络请求")

	// 写入详情缓存后，GET /api/library 直接透出注册后的远程横幅路径
	_, err := h.catalog.Detail(context.Background(), 207329)
	require.NoError(t, err)
	assert.Equal(t, 1, detailCalls)

	second := getContinue()
	assert.NotEmpty(t, second.Banner)
	assert.Contains(t, second.Banner, "/art/cap/r/")
	assert.Equal(t, 1, detailCalls, "命中缓存后不重复请求上游")

	// 重启后仅靠磁盘缓存也能命中横幅
	art2 := NewRemoteArt("", 64)
	art2.SetPrefix("/art/cap/r/")
	mux2 := http.NewServeMux()
	h2 := New(Deps{Store: st, Lib: lib, Catalog: stub, CatalogCacheDir: cacheDir, RemoteArt: art2})
	h2.Register(mux2)
	rec := httptest.NewRecorder()
	mux2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var env2 struct {
		Data LibraryView `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env2))
	require.Len(t, env2.Data.ContinueWatching, 1)
	assert.Contains(t, env2.Data.ContinueWatching[0].Banner, "/art/cap/r/")
	assert.Equal(t, 1, detailCalls)
}
