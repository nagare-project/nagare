package animego_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/animego"
)

func intPtr(v int) *int { return &v }

func TestDandanSearchMixedResultsAndPublicRoute(t *testing.T) {
	rec := &recorder{}
	var gotKeyword string
	c := newTestClient(t, rec, func(w http.ResponseWriter, r *http.Request) {
		gotKeyword = r.URL.Query().Get("keyword")
		respond(w, http.StatusOK, `{
			"results": [
				{
					"source": "animeCache",
					"anilistId": 154587,
					"bgmId": 400602,
					"titleChinese": "  葬送的芙莉莲 ",
					"titleNative": "葬送のフリーレン",
					"titleRomaji": "Sousou no Frieren",
					"episodes": 28
				},
				{
					"source": "animeCache",
					"anilistId": 130003,
					"bgmId": null,
					"titleChinese": null,
					"titleNative": "ぼっち・ざ・ろっく！",
					"titleRomaji": "Bocchi the Rock!",
					"episodes": null
				},
				{
					"source": "animeCache",
					"anilistId": 200001,
					"titleChinese": null,
					"titleNative": null,
					"titleRomaji": "  Trigun Stampede  ",
					"episodes": 12
				},
				{
					"source": "dandanplay",
					"dandanAnimeId": 18430,
					"title": "  葬送的芙莉莲 (弹弹play)  ",
					"episodes": 28
				}
			]
		}`)
	})
	// 即使客户端持有登录会话，公开端点也不得携带 Authorization 头。
	c.RestoreSession(animego.Session{AccessToken: "must-stay-private"})

	got, err := c.DandanSearch(context.Background(), "  葬送的芙莉莲  ")
	require.NoError(t, err)
	assert.Equal(t, "葬送的芙莉莲", gotKeyword)
	assert.Equal(t, []animego.DandanSearchResult{
		{
			Source:       "animeCache",
			Title:        "葬送的芙莉莲",
			TitleChinese: "葬送的芙莉莲",
			AnilistID:    154587,
			BgmID:        400602,
			Episodes:     28,
		},
		{
			Source:    "animeCache",
			Title:     "ぼっち・ざ・ろっく！",
			AnilistID: 130003,
		},
		{
			Source:    "animeCache",
			Title:     "Trigun Stampede",
			AnilistID: 200001,
			Episodes:  12,
		},
		{
			Source:        "dandanplay",
			Title:         "葬送的芙莉莲 (弹弹play)",
			DandanAnimeID: 18430,
			Episodes:      28,
		},
	}, got)

	reqs := rec.all()
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodGet, reqs[0].Method)
	assert.Equal(t, "/api/dandanplay/search", reqs[0].Path)
	assert.Empty(t, reqs[0].Auth, "search 是公开端点，不该带鉴权头")
}

func TestDandanSearchEmptyKeywordNoHTTP(t *testing.T) {
	rec := &recorder{}
	c := newTestClient(t, rec, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{"results":[]}`)
	})

	for _, kw := range []string{"", "   ", "\t\n"} {
		got, err := c.DandanSearch(context.Background(), kw)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Empty(t, got)
	}
	assert.Empty(t, rec.all(), "空关键词本地返回空切片，不发 HTTP 请求")
}

func TestDandanSearchNullResultsAndErrors(t *testing.T) {
	// results 缺席或为 null 返回非 nil 空切片
	cNull := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{"results":null}`)
	})
	got, err := cNull.DandanSearch(context.Background(), "frieren")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Empty(t, got)

	// 500 → ErrUnavailable
	c500 := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusInternalServerError, `{"error":"upstream failed"}`)
	})
	_, err = c500.DandanSearch(context.Background(), "frieren")
	ae := assertKind(t, err, animego.ErrUnavailable)
	assert.Contains(t, ae.Error(), "upstream failed")

	// 畸形 JSON → ErrDecode
	cBad := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `not-json`)
	})
	_, err = cBad.DandanSearch(context.Background(), "frieren")
	assertKind(t, err, animego.ErrDecode)
}

func TestDandanEpisodesPathsAndDecode(t *testing.T) {
	var uris []string
	rec := &recorder{}
	c := newTestClient(t, rec, func(w http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.URL.RequestURI())
		respond(w, http.StatusOK, `{
			"dandanAnimeId": 18430,
			"title": "  葬送的芙莉莲  ",
			"anilistId": 154587,
			"bgmId": 400602,
			"episodes": [
				{"dandanEpisodeId": 184300001, "title": "第1话 冒险的终点", "rawEpisodeNumber": "1", "number": 1},
				{"dandanEpisodeId": 184300901, "title": "特别篇", "rawEpisodeNumber": "S1", "number": null}
			]
		}`)
	})
	c.RestoreSession(animego.Session{AccessToken: "must-stay-private"})

	// 1. 仅 dandanAnimeID
	got, err := c.DandanEpisodes(context.Background(), 18430, 0)
	require.NoError(t, err)
	assert.Equal(t, animego.DandanEpisodeList{
		DandanAnimeID: 18430,
		Title:         "葬送的芙莉莲",
		AnilistID:     154587,
		BgmID:         400602,
		Episodes: []animego.DandanEpisode{
			{DandanEpisodeID: 184300001, Title: "第1话 冒险的终点", RawEpisodeNumber: "1", Number: intPtr(1)},
			{DandanEpisodeID: 184300901, Title: "特别篇", RawEpisodeNumber: "S1", Number: nil},
		},
	}, got)

	// 2. 同时带 dandanAnimeID 和 bgmID
	_, err = c.DandanEpisodes(context.Background(), 18430, 400602)
	require.NoError(t, err)

	// 3. 仅 bgmID（dandanAnimeID == 0）
	_, err = c.DandanEpisodes(context.Background(), 0, 400602)
	require.NoError(t, err)

	assert.Equal(t, []string{
		"/api/dandanplay/episodes/18430",
		"/api/dandanplay/episodes/18430?bgmId=400602",
		"/api/dandanplay/episodes/0?bgmId=400602",
	}, uris)

	for _, r := range rec.all() {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Empty(t, r.Auth, "episodes 是公开端点，不该带鉴权头")
	}
}

func TestDandanEpisodesNullSliceAndErrors(t *testing.T) {
	// 无效参数本地即拒，不发请求
	rec := &recorder{}
	cOK := newTestClient(t, rec, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{"dandanAnimeId":1,"title":"x","episodes":null}`)
	})
	for _, tc := range []struct {
		animeID int64
		bgmID   int
	}{
		{0, 0},
		{-1, 0},
		{0, -2},
		{-1, -2},
	} {
		_, err := cOK.DandanEpisodes(context.Background(), tc.animeID, tc.bgmID)
		assertKind(t, err, animego.ErrBadRequest)
	}
	assert.Empty(t, rec.all(), "无效 ID 本地即拒，不发请求")

	// episodes 为 null 时返回非 nil 空切片
	got, err := cOK.DandanEpisodes(context.Background(), 1, 0)
	require.NoError(t, err)
	require.NotNil(t, got.Episodes)
	assert.Empty(t, got.Episodes)

	// 404 → ErrBadRequest 且 Status == 404
	c404 := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusNotFound, `{"error":"anime not found"}`)
	})
	_, err = c404.DandanEpisodes(context.Background(), 999999, 0)
	ae := assertKind(t, err, animego.ErrBadRequest)
	assert.Equal(t, http.StatusNotFound, ae.Status)
	assert.Contains(t, ae.Error(), "anime not found")

	// 500 → ErrUnavailable
	c500 := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusInternalServerError, `{"error":"dandanplay timeout"}`)
	})
	_, err = c500.DandanEpisodes(context.Background(), 18430, 0)
	ae = assertKind(t, err, animego.ErrUnavailable)
	assert.Contains(t, ae.Error(), "dandanplay timeout")

	// 畸形 JSON → ErrDecode
	cBad := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{broken`)
	})
	_, err = cBad.DandanEpisodes(context.Background(), 18430, 0)
	assertKind(t, err, animego.ErrDecode)
}
