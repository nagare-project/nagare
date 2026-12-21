package mobile

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/player"
	"github.com/nagare-project/nagare/internal/store"
)

const (
	danmakuDefaultOpacity   = 75
	danmakuMinOpacity       = 10
	danmakuMaxOpacity       = 100
	danmakuDefaultArea      = 0.75
	danmakuMinArea          = 0.25
	danmakuMaxArea          = 1.0
	danmakuDefaultFontSize  = 50
	danmakuMinFontSize      = 1
	danmakuMaxFontSize      = 100
	danmakuMinRenderFontPx  = 10
	danmakuMaxRenderFontPx  = 50
	danmakuDefaultScrollDur = 11.0
	danmakuMinScrollDur     = 4.0
	danmakuMaxScrollDur     = 24.0
	danmakuHeatmapBuckets   = 48

	commentsCacheCap = 32
	episodesCacheCap = 128
)

// MobileDanmakuEpisode is a single selectable danmaku episode item.
type MobileDanmakuEpisode struct {
	ID    int64  `json:"id"`
	Num   string `json:"num"`
	Title string `json:"title"`
}

// MobileDanmakuSearchItem is a single anime search candidate from DandanSearch.
type MobileDanmakuSearchItem struct {
	DandanAnimeID int64  `json:"dandanAnimeId"`
	BgmID         int    `json:"bgmId"`
	Title         string `json:"title"`
	Episodes      int    `json:"episodes"`
}

// MobileDanmakuSnapshot is the response envelope for danmaku state & RenderPayload v1.
type MobileDanmakuSnapshot struct {
	HasTrack   bool                   `json:"hasTrack"`
	Visible    bool                   `json:"visible"`
	EpLabel    string                 `json:"epLabel"`
	Count      int                    `json:"count"`
	AnimeTitle string                 `json:"animeTitle"`
	EpisodeID  int64                  `json:"episodeId"`
	Opacity    int                    `json:"opacity"`
	Area       float64                `json:"area"`
	FontSize   int                    `json:"fontSize"`
	ScrollDur  float64                `json:"scrollDur"`
	Heatmap    []float64              `json:"heatmap"`
	Episodes   []MobileDanmakuEpisode `json:"episodes"`
	AllLoaded  bool                   `json:"allLoaded"`
	Payload    *danmaku.RenderPayload `json:"payload"`
}

type mobileDanmakuStyle struct {
	Opacity   int
	Area      float64
	FontSize  int
	ScrollDur float64
}

type fileDanmakuMeta struct {
	episodeID     int64
	dandanAnimeID int64
	bgmID         int
	animeTitle    string
}

type mobileDanmakuService struct {
	store  *store.Store
	lib    *api.LibraryService
	client *animego.Client
	stream func(fileID string) (activeStream, bool)

	mu            sync.Mutex
	commentsByEp  map[int64][]danmaku.Comment
	commentsOrder []int64
	matchEpisodes map[string][]MobileDanmakuEpisode
	matchOrder    []string
	fullEpisodes  map[string][]MobileDanmakuEpisode
	fullOrder     []string
	fileMeta      map[string]fileDanmakuMeta
	fileMetaOrder []string
}

func newMobileDanmakuService(
	st *store.Store,
	lib *api.LibraryService,
	client *animego.Client,
	streamLookup func(fileID string) (activeStream, bool),
) *mobileDanmakuService {
	return &mobileDanmakuService{
		store:         st,
		lib:           lib,
		client:        client,
		stream:        streamLookup,
		commentsByEp:  make(map[int64][]danmaku.Comment),
		matchEpisodes: make(map[string][]MobileDanmakuEpisode),
		fullEpisodes:  make(map[string][]MobileDanmakuEpisode),
		fileMeta:      make(map[string]fileDanmakuMeta),
	}
}

func defaultMobileDanmakuFont(goos string) string {
	switch goos {
	case "darwin", "ios":
		return "PingFang SC"
	case "windows":
		return "Microsoft YaHei UI"
	default:
		return "Noto Sans CJK SC"
	}
}

// fontSizeScaleToCanvasPx maps user scale 1..100 linearly to 10..50px on a 1920x1080 canvas,
// matching internal/player/danmaku_ctrl.go.
func fontSizeScaleToCanvasPx(scale int) int {
	scale = clampInt(scale, danmakuMinFontSize, danmakuMaxFontSize)
	pxSpan := float64(danmakuMaxRenderFontPx - danmakuMinRenderFontPx)
	scaleSpan := float64(danmakuMaxFontSize - danmakuMinFontSize)
	return danmakuMinRenderFontPx + int(math.Round(float64(scale-danmakuMinFontSize)*pxSpan/scaleSpan))
}

func mobileDanmakuOptions(cfg store.PlayerConfig) (danmaku.Options, mobileDanmakuStyle) {
	style := mobileDanmakuStyle{
		Opacity:   danmakuDefaultOpacity,
		Area:      danmakuDefaultArea,
		FontSize:  danmakuDefaultFontSize,
		ScrollDur: danmakuDefaultScrollDur,
	}
	if cfg.Danmaku != nil {
		if cfg.Danmaku.Opacity != nil {
			style.Opacity = clampInt(*cfg.Danmaku.Opacity, danmakuMinOpacity, danmakuMaxOpacity)
		}
		if cfg.Danmaku.DisplayRatio != nil && isFinite(*cfg.Danmaku.DisplayRatio) {
			style.Area = clampFloat(*cfg.Danmaku.DisplayRatio, danmakuMinArea, danmakuMaxArea)
		}
		if cfg.Danmaku.FontSize != nil {
			style.FontSize = clampInt(*cfg.Danmaku.FontSize, danmakuMinFontSize, danmakuMaxFontSize)
		}
		if cfg.Danmaku.ScrollDur != nil && isFinite(*cfg.Danmaku.ScrollDur) {
			style.ScrollDur = clampFloat(*cfg.Danmaku.ScrollDur, danmakuMinScrollDur, danmakuMaxScrollDur)
		}
	}
	opts := danmaku.Options{
		FontName:       defaultMobileDanmakuFont(runtime.GOOS),
		Opacity:        float64(style.Opacity) / 100.0,
		DisplayRatio:   style.Area,
		FontSize:       fontSizeScaleToCanvasPx(style.FontSize),
		ScrollDuration: style.ScrollDur,
	}
	return opts, style
}

// handleGetDanmaku handles GET /api/mobile/danmaku?fileId=<id>.
func (s *mobileDanmakuService) handleGetDanmaku(w http.ResponseWriter, r *http.Request) {
	fileID := strings.TrimSpace(r.URL.Query().Get("fileId"))
	if fileID == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少 fileId 参数")
		return
	}

	durationHint := 0.0
	if rawDur := strings.TrimSpace(r.URL.Query().Get("durationSec")); rawDur != "" {
		if d, err := strconv.ParseFloat(rawDur, 64); err == nil && isFinite(d) && d > 0 {
			durationHint = d
		}
	}

	item, inLib := s.lib.Item(fileID)
	var stream activeStream
	var inStream bool
	if !inLib && s.stream != nil {
		stream, inStream = s.stream(fileID)
		if inStream {
			item = stream.item
		}
	}
	binding, hasBinding := s.store.Binding(fileID)
	if !inLib && !hasBinding && !inStream {
		httpserver.WriteError(w, http.StatusNotFound, "文件不在当前库里，请先扫描媒体库")
		return
	}

	assoc, hasAssoc := s.lib.AssociationFor(fileID)
	if hasAssoc && assoc.Mode == store.AssociationNone {
		snap := s.buildSnapshot(fileID, item, store.Binding{}, nil, false, durationHint)
		httpserver.WriteJSON(w, http.StatusOK, snap)
		return
	}

	// If manually associated to a different work than the cached auto-binding, re-match.
	if hasAssoc && assoc.Mode == store.AssociationManual && binding.AnilistID > 0 && binding.AnilistID != assoc.AnilistID {
		binding = store.Binding{}
		hasBinding = false
	}
	if inStream && !inLib && stream.anilistID > 0 && binding.AnilistID > 0 && binding.AnilistID != stream.anilistID {
		binding = store.Binding{}
		hasBinding = false
	}

	if binding.DandanEpisodeID <= 0 {
		switch {
		case inLib:
			matched, ok, err := s.matchFile(r.Context(), item, assoc, hasAssoc)
			if err != nil {
				api.WriteErr(w, err)
				return
			}
			if ok {
				binding = matched
				hasBinding = true
			}
		case inStream:
			matched, ok, err := s.matchStream(r.Context(), stream)
			if err != nil {
				// Gracefully degrade temporary streams to no-danmaku state instead of 500/502.
				snap := s.buildSnapshot(fileID, item, binding, nil, false, durationHint)
				httpserver.WriteJSON(w, http.StatusOK, snap)
				return
			}
			if ok {
				binding = matched
				hasBinding = true
			}
		}
	}

	if binding.DandanEpisodeID <= 0 {
		snap := s.buildSnapshot(fileID, item, binding, nil, false, durationHint)
		httpserver.WriteJSON(w, http.StatusOK, snap)
		return
	}

	comments, err := s.fetchComments(r.Context(), binding.DandanEpisodeID)
	if err != nil {
		if inStream && !inLib {
			snap := s.buildSnapshot(fileID, item, binding, nil, false, durationHint)
			httpserver.WriteJSON(w, http.StatusOK, snap)
			return
		}
		api.WriteErr(w, err)
		return
	}

	s.putFileMeta(fileID, fileDanmakuMeta{
		episodeID:     binding.DandanEpisodeID,
		dandanAnimeID: binding.DandanAnimeID,
		bgmID:         binding.BgmID,
		animeTitle:    firstNonEmpty(binding.Title, parsedTitle(item)),
	})

	snap := s.buildSnapshot(fileID, item, binding, comments, true, durationHint)
	httpserver.WriteJSON(w, http.StatusOK, snap)
}

// handleStyle handles POST /api/mobile/danmaku/style ({fileId, opacity, area, fontSize, scrollDur}).
// Persists style into store.PlayerConfig.Danmaku and re-renders cached comments with zero network calls.
func (s *mobileDanmakuService) handleStyle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID    string   `json:"fileId"`
		Opacity   *int     `json:"opacity"`
		Area      *float64 `json:"area"`
		FontSize  *int     `json:"fontSize"`
		ScrollDur *float64 `json:"scrollDur"`
	}
	if !api.DecodeBody(w, r, &req) {
		return
	}
	if req.Area != nil && !isFinite(*req.Area) {
		httpserver.WriteError(w, http.StatusBadRequest, "area 必须是有限数值")
		return
	}
	if req.ScrollDur != nil && !isFinite(*req.ScrollDur) {
		httpserver.WriteError(w, http.StatusBadRequest, "scrollDur 必须是有限数值")
		return
	}

	if _, err := s.store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
		_, cur := mobileDanmakuOptions(*c)
		if req.Opacity != nil {
			cur.Opacity = clampInt(*req.Opacity, danmakuMinOpacity, danmakuMaxOpacity)
		}
		if req.Area != nil {
			cur.Area = clampFloat(*req.Area, danmakuMinArea, danmakuMaxArea)
		}
		if req.FontSize != nil {
			cur.FontSize = clampInt(*req.FontSize, danmakuMinFontSize, danmakuMaxFontSize)
		}
		if req.ScrollDur != nil {
			cur.ScrollDur = clampFloat(*req.ScrollDur, danmakuMinScrollDur, danmakuMaxScrollDur)
		}
		op, ar, fs, sd := cur.Opacity, cur.Area, cur.FontSize, cur.ScrollDur
		c.Danmaku = &store.DanmakuConfig{
			Opacity:      &op,
			DisplayRatio: &ar,
			FontSize:     &fs,
			ScrollDur:    &sd,
		}
	}); err != nil {
		api.WriteErr(w, err)
		return
	}

	snap := s.rerenderCached(strings.TrimSpace(req.FileID))
	httpserver.WriteJSON(w, http.StatusOK, snap)
}

// handleVisible handles POST /api/mobile/danmaku/visible ({visible}).
func (s *mobileDanmakuService) handleVisible(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Visible *bool `json:"visible"`
	}
	if !api.DecodeBody(w, r, &req) {
		return
	}
	if req.Visible == nil {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少 visible 参数")
		return
	}
	visible := *req.Visible
	cfg, err := s.store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
		c.DanmakuHidden = !visible
	})
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]bool{
		"visible": !cfg.DanmakuHidden,
	})
}

// handleReset handles POST /api/mobile/danmaku/reset ({fileId}).
// Clears PlayerConfig.Danmaku override and re-renders cached comments locally.
func (s *mobileDanmakuService) handleReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID string `json:"fileId"`
	}
	if !api.DecodeBody(w, r, &req) {
		return
	}
	if _, err := s.store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
		c.Danmaku = nil
	}); err != nil {
		api.WriteErr(w, err)
		return
	}
	snap := s.rerenderCached(strings.TrimSpace(req.FileID))
	httpserver.WriteJSON(w, http.StatusOK, snap)
}

// handleSource handles POST /api/mobile/danmaku/source ({fileId, episodeId, dandanAnimeId, bgmId, animeTitle}).
// Fetches the chosen episode's comments, updates DandanEpisodeID while preserving AnilistID/Episode,
// and returns the updated snapshot.
func (s *mobileDanmakuService) handleSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID        string `json:"fileId"`
		EpisodeID     int64  `json:"episodeId"`
		DandanAnimeID int64  `json:"dandanAnimeId"`
		BgmID         int    `json:"bgmId"`
		AnimeTitle    string `json:"animeTitle"`
	}
	if !api.DecodeBody(w, r, &req) {
		return
	}
	if req.EpisodeID <= 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "episodeId 必须为正整数")
		return
	}

	comments, err := s.fetchComments(r.Context(), req.EpisodeID)
	if err != nil {
		api.WriteErr(w, err)
		return
	}

	fileID := strings.TrimSpace(req.FileID)
	animeTitle := strings.TrimSpace(req.AnimeTitle)

	var item library.Item
	if fileID != "" {
		var inLib bool
		item, inLib = s.lib.Item(fileID)
		if !inLib && s.stream != nil {
			if stream, ok := s.stream(fileID); ok {
				item = stream.item
			}
		}
	}

	var binding store.Binding
	if fileID != "" {
		assoc, hasAssoc := s.lib.AssociationFor(fileID)
		updated, err := s.store.UpdateBinding(fileID, func(b *store.Binding, _ bool) bool {
			// Only update danmaku source fields; NEVER overwrite existing AnilistID or Episode
			// so watch-progress sync integrity is preserved.
			b.DandanEpisodeID = req.EpisodeID
			if req.DandanAnimeID > 0 || req.BgmID > 0 {
				b.DandanAnimeID = req.DandanAnimeID
				b.BgmID = req.BgmID
			}
			// Backfill manual work association if no prior binding existed.
			if b.AnilistID == 0 && hasAssoc && assoc.Mode == store.AssociationManual && assoc.AnilistID > 0 {
				if ep := episodeNumber(item); ep > 0 {
					b.AnilistID = assoc.AnilistID
					b.Episode = ep
					if b.Title == "" && strings.TrimSpace(assoc.Title) != "" {
						b.Title = strings.TrimSpace(assoc.Title)
					}
				}
			}
			if b.Title == "" && animeTitle != "" {
				b.Title = animeTitle
			}
			if eps, _ := s.cachedEpisodesFor(*b, fileID); len(eps) > 0 {
				if _, epTitle := episodeInfoFromList(eps, req.EpisodeID); epTitle != "" {
					b.EpisodeTitle = epTitle
				}
			}
			b.MatchedAt = time.Now().UnixMilli()
			return true
		})
		if err != nil {
			api.WriteErr(w, err)
			return
		}
		binding = updated
		s.putFileMeta(fileID, fileDanmakuMeta{
			episodeID:     req.EpisodeID,
			dandanAnimeID: firstPositive64(req.DandanAnimeID, binding.DandanAnimeID),
			bgmID:         firstPositive(req.BgmID, binding.BgmID),
			animeTitle:    firstNonEmpty(animeTitle, binding.Title, parsedTitle(item)),
		})
	} else {
		binding = store.Binding{
			DandanEpisodeID: req.EpisodeID,
			DandanAnimeID:   req.DandanAnimeID,
			BgmID:           req.BgmID,
			Title:           animeTitle,
		}
	}

	if s.store.PlayerConfig().DanmakuHidden {
		if _, err := s.store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
			c.DanmakuHidden = false
		}); err != nil {
			log.Printf("mobile: unhide danmaku on source switch failed: %v", err)
		}
	}

	snap := s.buildSnapshot(fileID, item, binding, comments, true, 0)
	if animeTitle != "" {
		snap.AnimeTitle = animeTitle
	}
	httpserver.WriteJSON(w, http.StatusOK, snap)
}

// handleSearch handles GET /api/mobile/danmaku/search?q=<keyword>.
func (s *mobileDanmakuService) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = strings.TrimSpace(r.URL.Query().Get("keyword"))
	}
	if q == "" {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"results": []MobileDanmakuSearchItem{},
		})
		return
	}

	res, err := s.client.DandanSearch(r.Context(), q)
	if err != nil {
		api.WriteErr(w, err)
		return
	}

	out := make([]MobileDanmakuSearchItem, 0, len(res))
	for _, item := range res {
		if item.DandanAnimeID <= 0 && item.BgmID <= 0 {
			continue
		}
		out = append(out, MobileDanmakuSearchItem{
			DandanAnimeID: item.DandanAnimeID,
			BgmID:         item.BgmID,
			Title:         firstNonEmpty(item.TitleChinese, item.Title),
			Episodes:      item.Episodes,
		})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"results": out,
	})
}

// handleEpisodes handles GET /api/mobile/danmaku/episodes?dandanAnimeId=<id>&bgmId=<id>.
func (s *mobileDanmakuService) handleEpisodes(w http.ResponseWriter, r *http.Request) {
	var dandanAnimeID int64
	var bgmID int

	if raw := strings.TrimSpace(r.URL.Query().Get("dandanAnimeId")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			httpserver.WriteError(w, http.StatusBadRequest, "dandanAnimeId 格式无效")
			return
		}
		dandanAnimeID = v
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("bgmId")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			httpserver.WriteError(w, http.StatusBadRequest, "bgmId 格式无效")
			return
		}
		bgmID = v
	}
	if dandanAnimeID <= 0 && bgmID <= 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "dandanAnimeId 或 bgmId 至少提供一个正整数")
		return
	}

	if cached, ok := s.getFullEpisodes(dandanAnimeID, bgmID); ok {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"episodes": cached,
		})
		return
	}

	list, err := s.client.DandanEpisodes(r.Context(), dandanAnimeID, bgmID)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	eps := episodesFromDandanList(list.Episodes)
	finalDanID := firstPositive64(list.DandanAnimeID, dandanAnimeID)
	finalBgmID := firstPositive(list.BgmID, bgmID)
	s.putFullEpisodes(finalDanID, finalBgmID, eps)

	if eps == nil {
		eps = []MobileDanmakuEpisode{}
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"episodes": eps,
	})
}

func (s *mobileDanmakuService) rerenderCached(fileID string) MobileDanmakuSnapshot {
	var item library.Item
	var binding store.Binding
	if fileID != "" {
		var inLib bool
		item, inLib = s.lib.Item(fileID)
		if !inLib && s.stream != nil {
			if stream, ok := s.stream(fileID); ok {
				item = stream.item
			}
		}
		if assoc, hasAssoc := s.lib.AssociationFor(fileID); hasAssoc && assoc.Mode == store.AssociationNone {
			return s.buildSnapshot(fileID, item, store.Binding{}, nil, false, 0)
		}
		binding, _ = s.store.Binding(fileID)
	}
	epID := binding.DandanEpisodeID
	if meta, ok := s.getFileMeta(fileID); ok {
		if epID <= 0 {
			epID = meta.episodeID
		}
		if binding.DandanAnimeID <= 0 {
			binding.DandanAnimeID = meta.dandanAnimeID
		}
		if binding.BgmID <= 0 {
			binding.BgmID = meta.bgmID
		}
		if binding.Title == "" {
			binding.Title = meta.animeTitle
		}
	}
	if epID <= 0 {
		return s.buildSnapshot(fileID, item, binding, nil, false, 0)
	}
	comments, hasCached := s.getCachedComments(epID)
	if !hasCached {
		return s.buildSnapshot(fileID, item, binding, nil, false, 0)
	}
	binding.DandanEpisodeID = epID
	return s.buildSnapshot(fileID, item, binding, comments, true, 0)
}

func (s *mobileDanmakuService) buildSnapshot(
	fileID string,
	item library.Item,
	binding store.Binding,
	comments []danmaku.Comment,
	loaded bool,
	durationHint float64,
) MobileDanmakuSnapshot {
	cfg := s.store.PlayerConfig()
	opts, style := mobileDanmakuOptions(cfg)
	visible := !cfg.DanmakuHidden

	episodes, allLoaded := s.cachedEpisodesFor(binding, fileID)
	if episodes == nil {
		episodes = []MobileDanmakuEpisode{}
	}

	animeTitle := firstNonEmpty(binding.Title, parsedTitle(item))
	if meta, ok := s.getFileMeta(fileID); ok && meta.animeTitle != "" {
		animeTitle = meta.animeTitle
	}
	epLabel := episodeLabelForBinding(binding, item, episodes)

	snap := MobileDanmakuSnapshot{
		HasTrack:   false,
		Visible:    visible,
		EpLabel:    epLabel,
		Count:      0,
		AnimeTitle: animeTitle,
		EpisodeID:  binding.DandanEpisodeID,
		Opacity:    style.Opacity,
		Area:       style.Area,
		FontSize:   style.FontSize,
		ScrollDur:  style.ScrollDur,
		Heatmap:    []float64{},
		Episodes:   episodes,
		AllLoaded:  allLoaded,
		Payload:    nil,
	}

	if !loaded || binding.DandanEpisodeID <= 0 {
		return snap
	}

	payload, stats := danmaku.BuildRenderPayload(comments, opts, visible)
	dur := durationHint
	if dur <= 0 && fileID != "" {
		if p, ok := s.store.Progress(fileID); ok && p.DurationSec > 0 {
			dur = p.DurationSec
		}
	}
	heatmap := danmaku.Heatmap(comments, dur, danmakuHeatmapBuckets)
	if heatmap == nil {
		heatmap = []float64{}
	}

	snap.HasTrack = true
	snap.Count = stats.Converted
	snap.Heatmap = heatmap
	snap.Payload = &payload
	return snap
}

const streamHashTimeout = 5 * time.Second

func (s *mobileDanmakuService) matchFile(ctx context.Context, item library.Item, assoc store.Association, hasAssoc bool) (store.Binding, bool, error) {
	ep := episodeNumber(item)
	if ep <= 0 || s.client == nil {
		return store.Binding{}, false, nil
	}

	hash := s.store.Hash(item.FileID)
	if hash == "" && item.AbsPath != "" {
		computed, err := library.Hash16M(item.AbsPath)
		if err != nil {
			log.Printf("mobile: hash file %q failed: %v", item.FileName, err)
		} else {
			hash = computed
			if err := s.store.SetHash(item.FileID, hash); err != nil {
				log.Printf("mobile: cache hash failed: %v", err)
			}
		}
	}

	wantAnilist := 0
	var keywords []string
	if hasAssoc && assoc.Mode == store.AssociationManual {
		wantAnilist = assoc.AnilistID
		if t := strings.TrimSpace(assoc.Title); t != "" {
			keywords = append(keywords, t)
		}
	}
	fileKw := library.BuildMatchKeyword(parsedTitle(item), item.ParsedSeason)
	if len(keywords) == 0 || (fileKw != "" && fileKw != keywords[0]) {
		keywords = append(keywords, fileKw)
	}

	return s.matchAndPersist(ctx, item, ep, hash, wantAnilist, keywords, true)
}

func (s *mobileDanmakuService) matchStream(ctx context.Context, stream activeStream) (store.Binding, bool, error) {
	item := stream.item
	ep := episodeNumber(item)
	if ep <= 0 || s.client == nil {
		return store.Binding{}, false, nil
	}

	hash := s.store.Hash(item.FileID)
	if hash == "" && stream.source != nil {
		hashCtx, cancel := context.WithTimeout(ctx, streamHashTimeout)
		computed, err := stream.source.Hash16M(hashCtx)
		cancel()
		if err == nil && computed != "" {
			hash = computed
			if err := s.store.SetHash(item.FileID, hash); err != nil {
				log.Printf("mobile: cache stream hash failed: %v", err)
			}
		} else if err != nil && !errors.Is(err, player.ErrNoFingerprint) {
			// Fall back to keyword matching without failing danmaku snapshot.
			log.Printf("mobile: stream hash skipped for %q: %v", item.FileName, err)
		}
	}

	keywords := appendUniqueStreamKeywords(
		library.BuildMatchKeyword(parsedTitle(item), item.ParsedSeason),
		stream.altTitles,
	)
	if len(keywords) == 0 {
		if hash == "" {
			return store.Binding{}, false, nil
		}
		keywords = []string{""}
	}

	return s.matchAndPersist(ctx, item, ep, hash, stream.anilistID, keywords, false)
}

func appendUniqueStreamKeywords(primary string, alts []string) []string {
	seen := make(map[string]bool, 1+len(alts))
	out := make([]string, 0, 1+len(alts))
	for _, kw := range append([]string{primary}, alts...) {
		kw = strings.TrimSpace(kw)
		if kw == "" || seen[kw] {
			continue
		}
		seen[kw] = true
		out = append(out, kw)
	}
	return out
}

func (s *mobileDanmakuService) matchAndPersist(
	ctx context.Context,
	item library.Item,
	ep int,
	hash string,
	wantAnilist int,
	keywords []string,
	checkLibAssoc bool,
) (store.Binding, bool, error) {
	for _, kw := range keywords {
		res, err := s.client.Match(ctx, animego.MatchInput{
			FileName: item.FileName,
			FileHash: hash,
			FileSize: item.Size,
			Episode:  ep,
			Keyword:  kw,
		})
		if err != nil {
			return store.Binding{}, false, err
		}
		if !res.Matched {
			continue
		}
		if wantAnilist > 0 && res.AnilistID > 0 && res.AnilistID != wantAnilist {
			continue
		}
		anilistID := res.AnilistID
		if anilistID == 0 {
			anilistID = wantAnilist
		}
		if eps := episodesFromMatchMap(res.EpisodeMap); len(eps) > 0 {
			s.putMatchEpisodes(anilistID, res.DandanAnimeID, res.BgmID, item.FileID, eps)
		}
		ref, ok := res.EpisodeMap[ep]
		if !ok || ref.DandanEpisodeID <= 0 {
			return store.Binding{}, false, nil
		}
		if checkLibAssoc {
			// Re-check association after network match to avoid writing stale binding over concurrent changes.
			if curAssoc, hasCur := s.lib.AssociationFor(item.FileID); hasCur {
				if curAssoc.Mode == store.AssociationNone {
					return store.Binding{}, false, nil
				}
				if curAssoc.Mode == store.AssociationManual && curAssoc.AnilistID > 0 && anilistID > 0 && curAssoc.AnilistID != anilistID {
					return store.Binding{}, false, nil
				}
			}
		}
		b := store.Binding{
			AnilistID:       anilistID,
			DandanAnimeID:   res.DandanAnimeID,
			BgmID:           res.BgmID,
			DandanEpisodeID: ref.DandanEpisodeID,
			Episode:         ep,
			Title:           firstNonEmpty(res.TitleChinese, res.TitleNative, parsedTitle(item)),
			EpisodeTitle:    ref.Title,
			CoverURL:        res.CoverImageURL,
			MatchedAt:       time.Now().UnixMilli(),
		}
		saved, err := s.store.UpdateBinding(item.FileID, func(cur *store.Binding, exists bool) bool {
			if exists && cur.DandanEpisodeID > 0 {
				return false
			}
			*cur = b
			return true
		})
		if err != nil {
			log.Printf("mobile: persist binding failed: %v", err)
			return b, true, nil
		}
		return saved, true, nil
	}
	return store.Binding{}, false, nil
}

func (s *mobileDanmakuService) fetchComments(ctx context.Context, episodeID int64) ([]danmaku.Comment, error) {
	if cached, ok := s.getCachedComments(episodeID); ok {
		return cached, nil
	}
	comments, err := s.client.Comments(ctx, episodeID)
	if err != nil {
		return nil, err
	}
	s.putCachedComments(episodeID, comments)
	return cloneComments(comments), nil
}

func (s *mobileDanmakuService) getCachedComments(episodeID int64) ([]danmaku.Comment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cs, ok := s.commentsByEp[episodeID]
	if !ok {
		return nil, false
	}
	return cloneComments(cs), true
}

func (s *mobileDanmakuService) putCachedComments(episodeID int64, comments []danmaku.Comment) {
	stored := cloneComments(comments)
	if stored == nil {
		stored = []danmaku.Comment{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	putBoundedMap(s.commentsByEp, &s.commentsOrder, episodeID, stored, commentsCacheCap)
}

func (s *mobileDanmakuService) putFileMeta(fileID string, meta fileDanmakuMeta) {
	if fileID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	putBoundedMap(s.fileMeta, &s.fileMetaOrder, fileID, meta, episodesCacheCap)
}

func (s *mobileDanmakuService) getFileMeta(fileID string) (fileDanmakuMeta, bool) {
	if fileID == "" {
		return fileDanmakuMeta{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.fileMeta[fileID]
	return meta, ok
}

func (s *mobileDanmakuService) putMatchEpisodes(anilistID int, dandanAnimeID int64, bgmID int, fileID string, eps []MobileDanmakuEpisode) {
	if len(eps) == 0 {
		return
	}
	stored := cloneMobileEpisodes(eps)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range episodeCacheKeys(anilistID, dandanAnimeID, bgmID, fileID) {
		putBoundedMap(s.matchEpisodes, &s.matchOrder, k, stored, episodesCacheCap)
	}
}

func (s *mobileDanmakuService) putFullEpisodes(dandanAnimeID int64, bgmID int, eps []MobileDanmakuEpisode) {
	if len(eps) == 0 {
		return
	}
	stored := cloneMobileEpisodes(eps)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range episodeCacheKeys(0, dandanAnimeID, bgmID, "") {
		putBoundedMap(s.fullEpisodes, &s.fullOrder, k, stored, episodesCacheCap)
	}
}

func (s *mobileDanmakuService) getFullEpisodes(dandanAnimeID int64, bgmID int) ([]MobileDanmakuEpisode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range episodeCacheKeys(0, dandanAnimeID, bgmID, "") {
		if eps, ok := s.fullEpisodes[k]; ok && len(eps) > 0 {
			return cloneMobileEpisodes(eps), true
		}
	}
	return nil, false
}

func (s *mobileDanmakuService) cachedEpisodesFor(b store.Binding, fileID string) ([]MobileDanmakuEpisode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range episodeCacheKeys(0, b.DandanAnimeID, b.BgmID, "") {
		if eps, ok := s.fullEpisodes[k]; ok && len(eps) > 0 {
			return cloneMobileEpisodes(eps), true
		}
	}
	for _, k := range episodeCacheKeys(b.AnilistID, b.DandanAnimeID, b.BgmID, fileID) {
		if eps, ok := s.matchEpisodes[k]; ok && len(eps) > 0 {
			return cloneMobileEpisodes(eps), false
		}
	}
	return nil, false
}

func episodeCacheKeys(anilistID int, dandanAnimeID int64, bgmID int, fileID string) []string {
	var keys []string
	if anilistID > 0 {
		keys = append(keys, fmt.Sprintf("ani:%d", anilistID))
	}
	if dandanAnimeID > 0 {
		keys = append(keys, fmt.Sprintf("dan:%d", dandanAnimeID))
	}
	if bgmID > 0 {
		keys = append(keys, fmt.Sprintf("bgm:%d", bgmID))
	}
	if fileID != "" {
		keys = append(keys, "file:"+fileID)
	}
	return keys
}

func putBoundedMap[K comparable, V any](m map[K]V, order *[]K, k K, v V, capLimit int) {
	if _, exists := m[k]; !exists {
		if len(*order) >= capLimit && len(*order) > 0 {
			oldest := (*order)[0]
			*order = (*order)[1:]
			delete(m, oldest)
		}
		*order = append(*order, k)
	}
	m[k] = v
}

func episodesFromMatchMap(epMap map[int]animego.EpisodeRef) []MobileDanmakuEpisode {
	if len(epMap) == 0 {
		return nil
	}
	nums := make([]int, 0, len(epMap))
	for n := range epMap {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	out := make([]MobileDanmakuEpisode, 0, len(nums))
	for _, n := range nums {
		ref := epMap[n]
		if ref.DandanEpisodeID <= 0 {
			continue
		}
		out = append(out, MobileDanmakuEpisode{
			ID:    ref.DandanEpisodeID,
			Num:   fmt.Sprintf("%02d", n),
			Title: strings.TrimSpace(ref.Title),
		})
	}
	return out
}

func episodesFromDandanList(list []animego.DandanEpisode) []MobileDanmakuEpisode {
	if len(list) == 0 {
		return nil
	}
	out := make([]MobileDanmakuEpisode, 0, len(list))
	for _, ep := range list {
		if ep.DandanEpisodeID <= 0 {
			continue
		}
		num := ""
		if raw := strings.TrimSpace(ep.RawEpisodeNumber); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				num = fmt.Sprintf("%02d", n)
			} else {
				num = raw
			}
		} else if ep.Number != nil && *ep.Number > 0 {
			num = fmt.Sprintf("%02d", *ep.Number)
		}
		out = append(out, MobileDanmakuEpisode{
			ID:    ep.DandanEpisodeID,
			Num:   num,
			Title: strings.TrimSpace(ep.Title),
		})
	}
	return out
}

func formatEpisodeNumLabel(num, title string, episodeID int64) string {
	num = strings.TrimSpace(num)
	if num != "" {
		if n, err := strconv.Atoi(num); err == nil && n > 0 {
			return fmt.Sprintf("第 %d 集", n)
		}
		return num
	}
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	if episodeID > 0 {
		return fmt.Sprintf("弹幕 #%d", episodeID)
	}
	return ""
}

func episodeLabelForBinding(b store.Binding, item library.Item, eps []MobileDanmakuEpisode) string {
	if b.DandanEpisodeID > 0 {
		for _, ep := range eps {
			if ep.ID == b.DandanEpisodeID {
				if lbl := formatEpisodeNumLabel(ep.Num, ep.Title, ep.ID); lbl != "" {
					return lbl
				}
			}
		}
	}
	if b.Episode > 0 {
		return fmt.Sprintf("第 %d 集", b.Episode)
	}
	if strings.TrimSpace(b.EpisodeTitle) != "" {
		return strings.TrimSpace(b.EpisodeTitle)
	}
	if ep := episodeNumber(item); ep > 0 {
		return fmt.Sprintf("第 %d 集", ep)
	}
	if b.DandanEpisodeID > 0 {
		return fmt.Sprintf("弹幕 #%d", b.DandanEpisodeID)
	}
	return ""
}

func episodeInfoFromList(eps []MobileDanmakuEpisode, episodeID int64) (label, title string) {
	for _, ep := range eps {
		if ep.ID == episodeID {
			return formatEpisodeNumLabel(ep.Num, ep.Title, episodeID), ep.Title
		}
	}
	return formatEpisodeNumLabel("", "", episodeID), ""
}

func cloneComments(cs []danmaku.Comment) []danmaku.Comment {
	if len(cs) == 0 {
		return []danmaku.Comment{}
	}
	out := make([]danmaku.Comment, len(cs))
	copy(out, cs)
	return out
}

func cloneMobileEpisodes(eps []MobileDanmakuEpisode) []MobileDanmakuEpisode {
	if len(eps) == 0 {
		return nil
	}
	out := make([]MobileDanmakuEpisode, len(eps))
	copy(out, eps)
	return out
}

func episodeNumber(item library.Item) int {
	if item.Episode != nil {
		return *item.Episode
	}
	if item.ParsedNumber != nil {
		return *item.ParsedNumber
	}
	return 0
}

func parsedTitle(item library.Item) string {
	if item.ParsedTitle != nil {
		return strings.TrimSpace(*item.ParsedTitle)
	}
	return ""
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositive64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
