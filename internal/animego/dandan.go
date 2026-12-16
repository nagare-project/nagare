// dandanplay 搜番与全集剧集列表（公开端点，无需登录）：
//   - GET /api/dandanplay/search?keyword=...
//   - GET /api/dandanplay/episodes/{dandanAnimeId}[?bgmId=...]
//
// 供播放器弹幕面板按需「载入全部剧集（含 OVA/SP）」与「搜其他番」使用。
package animego

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// DandanSearchResult 是 /api/dandanplay/search 返回的单条候选作品。
// 上游会混排站内缓存（animeCache）与 dandanplay 原生结果（dandanplay），
// 这里把两类行的标题与可空字段归一化成统一结构，Title 已优先选用中文名并回落到原名/罗马音。
type DandanSearchResult struct {
	Source        string `json:"source"` // "animeCache" | "dandanplay"
	Title         string `json:"title"`
	TitleChinese  string `json:"titleChinese,omitempty"`
	AnilistID     int    `json:"anilistId,omitempty"`
	BgmID         int    `json:"bgmId,omitempty"`
	DandanAnimeID int64  `json:"dandanAnimeId,omitempty"`
	Episodes      int    `json:"episodes,omitempty"`
}

// DandanEpisode 是 /api/dandanplay/episodes 返回的单集条目。
// 正片集号解析成功时 Number 非空；OVA/SP 等特殊编号保留在 RawEpisodeNumber，Number 为 nil。
type DandanEpisode struct {
	DandanEpisodeID  int64  `json:"dandanEpisodeId"`
	Title            string `json:"title"`
	RawEpisodeNumber string `json:"rawEpisodeNumber"`
	Number           *int   `json:"number,omitempty"`
}

// DandanEpisodeList 是 /api/dandanplay/episodes 返回的番剧全集列表。
type DandanEpisodeList struct {
	DandanAnimeID int64           `json:"dandanAnimeId"`
	Title         string          `json:"title"`
	AnilistID     int             `json:"anilistId,omitempty"`
	BgmID         int             `json:"bgmId,omitempty"`
	Episodes      []DandanEpisode `json:"episodes"`
}

type dandanSearchRowWire struct {
	Source        string `json:"source"`
	Title         string `json:"title"`
	TitleChinese  string `json:"titleChinese"`
	TitleNative   string `json:"titleNative"`
	TitleRomaji   string `json:"titleRomaji"`
	AnilistID     int    `json:"anilistId"`
	BgmID         int    `json:"bgmId"`
	DandanAnimeID int64  `json:"dandanAnimeId"`
	Episodes      int    `json:"episodes"`
}

// DandanSearch 调 GET /api/dandanplay/search?keyword=...（公开端点，不带登录凭证）。
// 关键词去除首尾空白后为空时直接返回空切片且不发网络请求。
func (c *Client) DandanSearch(ctx context.Context, keyword string) ([]DandanSearchResult, error) {
	const op = "dandan-search"
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return []DandanSearchResult{}, nil
	}

	q := url.Values{"keyword": {keyword}}
	path := "/api/dandanplay/search?" + q.Encode()
	res, err := c.sendIdempotent(ctx, op, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := classifyStatus(op, res, false); err != nil {
		return nil, err
	}

	var wire struct {
		Results []dandanSearchRowWire `json:"results"`
	}
	if err := decodeJSON(op, res.body, &wire); err != nil {
		return nil, err
	}

	out := make([]DandanSearchResult, 0, len(wire.Results))
	for _, r := range wire.Results {
		titleChinese := strings.TrimSpace(r.TitleChinese)
		title := firstNonEmpty(titleChinese, r.Title, r.TitleNative, r.TitleRomaji)
		out = append(out, DandanSearchResult{
			Source:        strings.TrimSpace(r.Source),
			Title:         title,
			TitleChinese:  titleChinese,
			AnilistID:     r.AnilistID,
			BgmID:         r.BgmID,
			DandanAnimeID: r.DandanAnimeID,
			Episodes:      r.Episodes,
		})
	}
	return out, nil
}

// DandanEpisodes 调 GET /api/dandanplay/episodes/{dandanAnimeId}[?bgmId=...]（公开端点，不带登录凭证）。
// 至少需要提供一个正数 ID（dandanAnimeID > 0 或 bgmID > 0），否则本地直接返回 ErrBadRequest。
// 服务端返回 404 时由 classifyStatus 归类为 ErrBadRequest 且 Status == http.StatusNotFound。
func (c *Client) DandanEpisodes(ctx context.Context, dandanAnimeID int64, bgmID int) (DandanEpisodeList, error) {
	const op = "dandan-episodes"
	if dandanAnimeID <= 0 && bgmID <= 0 {
		return DandanEpisodeList{}, &Error{Kind: ErrBadRequest, Op: op, Err: errors.New("dandanAnimeId 或 bgmId 至少需要提供一个正数")}
	}

	var path string
	if dandanAnimeID > 0 {
		path = fmt.Sprintf("/api/dandanplay/episodes/%d", dandanAnimeID)
		if bgmID > 0 {
			path += fmt.Sprintf("?bgmId=%d", bgmID)
		}
	} else {
		path = fmt.Sprintf("/api/dandanplay/episodes/0?bgmId=%d", bgmID)
	}

	res, err := c.sendIdempotent(ctx, op, http.MethodGet, path, nil, nil)
	if err != nil {
		return DandanEpisodeList{}, err
	}
	if err := classifyStatus(op, res, false); err != nil {
		return DandanEpisodeList{}, err
	}

	var out DandanEpisodeList
	if err := decodeJSON(op, res.body, &out); err != nil {
		return DandanEpisodeList{}, err
	}
	out.Title = strings.TrimSpace(out.Title)
	if out.Episodes == nil {
		out.Episodes = []DandanEpisode{}
	}
	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
