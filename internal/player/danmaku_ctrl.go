// 播放器内的弹幕控制：样式热更新（零网络重渲染 + 单轨替换重载）、
// 剧集切换与缓存、按需载入全集（含 OVA/SP）、搜番与原生输入弹窗。
package player

import (
	"context"
	"fmt"
	"log"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/mpv"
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

	danmakuHeatmapBuckets  = 48
	danmakuActionTimeout   = 40 * time.Second
	danmakuEpisodeCacheCap = 256
)

// uiDanmakuStyle 是夹紧后的弹幕显示参数（同时供 ASS 生成与界面回显）。
type uiDanmakuStyle struct {
	Opacity   int
	Area      float64
	FontSize  int
	ScrollDur float64
}

// dandanClient 是按需搜番与全集剧集列表查询的可选接口（由 *animego.Client 实现）。
// 独立于 AnimegoClient，避免破坏现有测试替身。
type dandanClient interface {
	DandanSearch(ctx context.Context, keyword string) ([]animego.DandanSearchResult, error)
	DandanEpisodes(ctx context.Context, dandanAnimeID int64, bgmID int) (animego.DandanEpisodeList, error)
}

var _ dandanClient = (*animego.Client)(nil)

func (m *Manager) dandanClient() (dandanClient, bool) {
	if m.opts.Client == nil {
		return nil, false
	}
	dc, ok := m.opts.Client.(dandanClient)
	return dc, ok
}

// defaultDanmakuFont 返回当前系统对应的默认中文字体，与 design/tokens.json 及 tokens.lua 保持一致。
func defaultDanmakuFont(goos string) string {
	switch goos {
	case "darwin", "ios":
		return "PingFang SC"
	case "windows":
		return "Microsoft YaHei UI"
	default:
		return "Noto Sans CJK SC"
	}
}

// danmakuFontSizeToCanvasPx 把用户侧 1..100 字号档位线性映射到 1920×1080 画布像素（10..50px）。
func danmakuFontSizeToCanvasPx(scale int) int {
	scale = clampInt(scale, danmakuMinFontSize, danmakuMaxFontSize)
	pxSpan := float64(danmakuMaxRenderFontPx - danmakuMinRenderFontPx)
	scaleSpan := float64(danmakuMaxFontSize - danmakuMinFontSize)
	return danmakuMinRenderFontPx + int(math.Round(float64(scale-danmakuMinFontSize)*pxSpan/scaleSpan))
}

// danmakuOptionsFromConfig 把持久化的弹幕配置补齐默认值并夹紧，
// 同时产出给 danmaku.WriteFile 用的 Options 与给界面回显的样式值。
func danmakuOptionsFromConfig(cfg store.PlayerConfig) (danmaku.Options, uiDanmakuStyle) {
	style := uiDanmakuStyle{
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
		FontName:       defaultDanmakuFont(runtime.GOOS),
		Opacity:        float64(style.Opacity) / 100.0,
		DisplayRatio:   style.Area,
		FontSize:       danmakuFontSizeToCanvasPx(style.FontSize),
		ScrollDuration: style.ScrollDur,
	}
	return opts, style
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

func parseIntArg(s string) (int, bool) {
	if v, err := strconv.Atoi(s); err == nil {
		return v, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || !isFinite(f) {
		return 0, false
	}
	return int(math.Round(f)), true
}

func parseFloatArg(s string) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || !isFinite(f) {
		return 0, false
	}
	return f, true
}

func cloneEpisodes(eps []uiDanmakuEpisode) []uiDanmakuEpisode {
	if len(eps) == 0 {
		return nil
	}
	out := make([]uiDanmakuEpisode, len(eps))
	copy(out, eps)
	return out
}

func cloneSearchItems(items []uiDanmakuSearchItem) []uiDanmakuSearchItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]uiDanmakuSearchItem, len(items))
	copy(out, items)
	return out
}

func cloneFloats(fs []float64) []float64 {
	if len(fs) == 0 {
		return nil
	}
	out := make([]float64, len(fs))
	copy(out, fs)
	return out
}

func dandanKey(dandanAnimeID int64) string {
	if dandanAnimeID <= 0 {
		return ""
	}
	return fmt.Sprintf("dan:%d", dandanAnimeID)
}

func bgmKey(bgmID int) string {
	if bgmID <= 0 {
		return ""
	}
	return fmt.Sprintf("bgm:%d", bgmID)
}

func fileEpisodeKey(fileID string) string {
	if fileID == "" {
		return ""
	}
	return "file:" + fileID
}

// putBoundedMap 按 FIFO 上限写入键值，避免长期运行内存无限增长。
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

func (m *Manager) putMatchEpisodes(anilistID int, dandanAnimeID int64, bgmID int, fileID string, eps []uiDanmakuEpisode) {
	if len(eps) == 0 {
		return
	}
	stored := cloneEpisodes(eps)
	m.dmCacheMu.Lock()
	defer m.dmCacheMu.Unlock()
	if anilistID > 0 {
		if m.dmMatchEpisodes == nil {
			m.dmMatchEpisodes = make(map[int][]uiDanmakuEpisode)
		}
		putBoundedMap(m.dmMatchEpisodes, &m.dmMatchOrder, anilistID, stored, danmakuEpisodeCacheCap)
	}
	if m.dmMatchByKey == nil {
		m.dmMatchByKey = make(map[string][]uiDanmakuEpisode)
	}
	for _, k := range []string{dandanKey(dandanAnimeID), bgmKey(bgmID), fileEpisodeKey(fileID)} {
		if k != "" {
			putBoundedMap(m.dmMatchByKey, &m.dmMatchKeyOrder, k, stored, danmakuEpisodeCacheCap)
		}
	}
}

func (m *Manager) getMatchEpisodes(anilistID int, dandanAnimeID int64, bgmID int, fileID string) ([]uiDanmakuEpisode, bool) {
	m.dmCacheMu.Lock()
	defer m.dmCacheMu.Unlock()
	if anilistID > 0 {
		if eps, ok := m.dmMatchEpisodes[anilistID]; ok && len(eps) > 0 {
			return cloneEpisodes(eps), true
		}
	}
	for _, k := range []string{dandanKey(dandanAnimeID), bgmKey(bgmID), fileEpisodeKey(fileID)} {
		if k == "" {
			continue
		}
		if eps, ok := m.dmMatchByKey[k]; ok && len(eps) > 0 {
			return cloneEpisodes(eps), true
		}
	}
	return nil, false
}

func (m *Manager) putFullEpisodes(dandanAnimeID int64, bgmID int, eps []uiDanmakuEpisode) {
	if len(eps) == 0 {
		return
	}
	stored := cloneEpisodes(eps)
	m.dmCacheMu.Lock()
	defer m.dmCacheMu.Unlock()
	if m.dmFullEpisodes == nil {
		m.dmFullEpisodes = make(map[string][]uiDanmakuEpisode)
	}
	for _, k := range []string{dandanKey(dandanAnimeID), bgmKey(bgmID)} {
		if k != "" {
			putBoundedMap(m.dmFullEpisodes, &m.dmFullOrder, k, stored, danmakuEpisodeCacheCap)
		}
	}
}

func (m *Manager) getFullEpisodes(dandanAnimeID int64, bgmID int) ([]uiDanmakuEpisode, bool) {
	m.dmCacheMu.Lock()
	defer m.dmCacheMu.Unlock()
	for _, k := range []string{dandanKey(dandanAnimeID), bgmKey(bgmID)} {
		if k == "" {
			continue
		}
		if eps, ok := m.dmFullEpisodes[k]; ok && len(eps) > 0 {
			return cloneEpisodes(eps), true
		}
	}
	return nil, false
}

func (m *Manager) cachedEpisodesFor(b store.Binding, fileID string) ([]uiDanmakuEpisode, bool) {
	if eps, ok := m.getFullEpisodes(b.DandanAnimeID, b.BgmID); ok {
		return eps, true
	}
	if eps, ok := m.getMatchEpisodes(b.AnilistID, b.DandanAnimeID, b.BgmID, fileID); ok {
		return eps, false
	}
	return nil, false
}

func episodesFromMatchMap(epMap map[int]animego.EpisodeRef) []uiDanmakuEpisode {
	if len(epMap) == 0 {
		return nil
	}
	nums := make([]int, 0, len(epMap))
	for n := range epMap {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	out := make([]uiDanmakuEpisode, 0, len(nums))
	for _, n := range nums {
		ref := epMap[n]
		if ref.DandanEpisodeID <= 0 {
			continue
		}
		out = append(out, uiDanmakuEpisode{
			ID:    ref.DandanEpisodeID,
			Num:   fmt.Sprintf("%02d", n),
			Title: strings.TrimSpace(ref.Title),
		})
	}
	return out
}

func episodesFromDandanList(list []animego.DandanEpisode) []uiDanmakuEpisode {
	if len(list) == 0 {
		return nil
	}
	out := make([]uiDanmakuEpisode, 0, len(list))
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
		out = append(out, uiDanmakuEpisode{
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

func episodeLabelForBinding(b store.Binding, item library.Item, eps []uiDanmakuEpisode) string {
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
	return ""
}

func episodeInfoFromList(eps []uiDanmakuEpisode, episodeID int64) (label, title string) {
	for _, ep := range eps {
		if ep.ID == episodeID {
			return formatEpisodeNumLabel(ep.Num, ep.Title, episodeID), ep.Title
		}
	}
	return formatEpisodeNumLabel("", "", episodeID), ""
}

// buildUIDanmaku 拼出推送给 Lua 弹幕浮层的完整状态快照。
func (m *Manager) buildUIDanmaku(sess *session, cfg store.PlayerConfig) *uiDanmaku {
	_, style := danmakuOptionsFromConfig(cfg)

	sess.mu.Lock()
	hasTrack := sess.danmaku.State == "ok" && (m.nativeDanmaku() || sess.assPath != "")
	loading := sess.dmLoading || sess.danmaku.State == "loading"
	epLabel := sess.dmEpisodeLabel
	count := sess.danmaku.Count
	animeTitle := firstNonEmpty(sess.dmAnimeTitle, sess.binding.Title, parsedTitle(sess.item))
	episodeID := sess.binding.DandanEpisodeID
	heatmap := cloneFloats(sess.heatmap)
	episodes := cloneEpisodes(sess.dmEpisodes)
	allLoaded := sess.dmAllLoaded
	loadingAll := sess.dmLoadingAll
	searching := sess.dmSearching
	searchQuery := sess.dmSearchQuery
	searchResults := cloneSearchItems(sess.dmSearchResults)
	searchError := sess.dmSearchError
	binding := sess.binding
	sess.mu.Unlock()

	if epLabel == "" && (hasTrack || episodeID > 0) {
		epLabel = episodeLabelForBinding(binding, sess.item, episodes)
	}

	return &uiDanmaku{
		HasTrack:      hasTrack,
		NativeRender:  m.nativeDanmaku(),
		Visible:       !cfg.DanmakuHidden,
		Loading:       loading,
		EpLabel:       epLabel,
		Count:         count,
		AnimeTitle:    animeTitle,
		EpisodeID:     episodeID,
		Opacity:       style.Opacity,
		Area:          style.Area,
		FontSize:      style.FontSize,
		ScrollDur:     style.ScrollDur,
		Heatmap:       heatmap,
		Episodes:      episodes,
		AllLoaded:     allLoaded,
		LoadingAll:    loadingAll,
		Searching:     searching,
		SearchQuery:   searchQuery,
		SearchResults: searchResults,
		SearchError:   searchError,
		NativePrompt:  m.opts.DanmakuSpotlight != nil,
	}
}

// recomputeHeatmapIfNeeded 在播放器报出真实 duration 后，重算此前按兜底跨度算出的热力图。
// 返回 true 表示热力图已更新，调用方应顺带推送一次界面状态。
func (s *session) recomputeHeatmapIfNeeded() bool {
	if s == nil || s.player == nil {
		return false
	}
	dur := s.player.State().Duration
	if dur <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.heatmapWithDuration || len(s.comments) == 0 || len(s.heatmap) == 0 {
		return false
	}
	s.heatmap = danmaku.Heatmap(s.comments, dur, danmakuHeatmapBuckets)
	s.heatmapWithDuration = true
	return true
}

func (s *session) uiContext() context.Context {
	if s == nil {
		return context.Background()
	}
	if s.uiCtx != nil {
		return s.uiCtx
	}
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func (s *session) commentsSnapshot() []danmaku.Comment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.comments) == 0 {
		return nil
	}
	out := make([]danmaku.Comment, len(s.comments))
	copy(out, s.comments)
	return out
}

func (s *session) isDanmakuSeq(seq uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dmSeq == seq
}

func (s *session) hasManualDanmaku() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dmSeq > 0
}

// findDanmakuTrack 在 mpv 的 track-list 里查找 nagare-danmaku 字幕轨，返回其 ID 与对白字幕轨数量。
func findDanmakuTrack(pl *mpv.Player) (danmakuID int, dialogueSubs int, err error) {
	var tracks []mpvTrack
	if err := pl.GetProperty("track-list", &tracks); err != nil {
		return 0, 0, err
	}
	for _, t := range tracks {
		if t.Type != "sub" {
			continue
		}
		if t.External && t.Title == danmakuTrackTitle {
			danmakuID = t.ID
			continue
		}
		dialogueSubs++
	}
	return danmakuID, dialogueSubs, nil
}

func cloneComments(cs []danmaku.Comment) []danmaku.Comment {
	if len(cs) == 0 {
		return nil
	}
	out := make([]danmaku.Comment, len(cs))
	copy(out, cs)
	return out
}

// clearSessionDanmaku 标记本集弹幕已结束并清空原生渲染层，避免切集或关窗后残留旧弹幕。
func (m *Manager) clearSessionDanmaku(sess *session) {
	m.dmRenderMu.Lock()
	defer m.dmRenderMu.Unlock()
	if sess != nil {
		sess.dmEnded = true
	}
	if m.opts.DanmakuRenderer != nil {
		m.opts.DanmakuRenderer.Clear()
	}
}

func (m *Manager) setNativeDanmakuVisible(sess *session, visible bool) {
	if !m.nativeDanmaku() {
		return
	}
	m.dmRenderMu.Lock()
	defer m.dmRenderMu.Unlock()
	if sess != nil && sess.dmEnded {
		return
	}
	m.opts.DanmakuRenderer.SetVisible(visible)
}

func (m *Manager) renderNativeDanmaku(sess *session, expectedSeq uint64, forceVisible bool) {
	m.renderNativeDanmakuWithConfig(sess, m.playerConfig(), expectedSeq, forceVisible, true)
}

func (m *Manager) renderNativeDanmakuWithConfig(sess *session, cfg store.PlayerConfig, expectedSeq uint64, forceVisible bool, clearIfEmpty bool) {
	if !m.nativeDanmaku() || sess == nil {
		return
	}
	opts, _ := danmakuOptionsFromConfig(cfg)
	visible := forceVisible || !cfg.DanmakuHidden

	m.dmRenderMu.Lock()
	defer m.dmRenderMu.Unlock()
	if sess.dmEnded {
		return
	}
	sess.mu.Lock()
	if expectedSeq > 0 && sess.dmSeq != expectedSeq {
		sess.mu.Unlock()
		return
	}
	comments := cloneComments(sess.comments)
	okState := sess.danmaku.State == "ok"
	sess.mu.Unlock()

	if !okState || len(comments) == 0 {
		if clearIfEmpty {
			m.opts.DanmakuRenderer.Clear()
		}
		return
	}
	payload, _ := danmaku.BuildRenderPayload(comments, opts, visible)
	if len(payload.Events) == 0 {
		m.opts.DanmakuRenderer.Clear()
		return
	}
	m.opts.DanmakuRenderer.SetDanmaku(payload)
}

// reloadDanmakuTrack 通过移除并重挂 nagare-danmaku 轨道实现热重载（不动对白字幕轨，保住轨道标题）。
func (m *Manager) reloadDanmakuTrack(sess *session) error {
	if sess == nil {
		return nil
	}
	if m.nativeDanmaku() {
		m.renderNativeDanmaku(sess, 0, false)
		return nil
	}
	if sess.player == nil {
		return nil
	}
	sess.trackMu.Lock()
	defer sess.trackMu.Unlock()
	return m.arrangeTracksLocked(sess, true, false)
}

// mountOrReloadDanmakuSource 切换弹幕源后把新弹幕推给原生渲染层或挂载/重载 ASS 轨，并确保弹幕可见打开。
func (m *Manager) mountOrReloadDanmakuSource(sess *session, seq uint64) {
	if m.opts.Store != nil && m.opts.Store.PlayerConfig().DanmakuHidden {
		if _, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) { c.DanmakuHidden = false }); err != nil {
			log.Printf("player: 恢复弹幕可见设置失败：%v", err)
		}
	}
	if sess == nil {
		return
	}
	if m.nativeDanmaku() {
		sess.trackMu.Lock()
		defer sess.trackMu.Unlock()
		sess.trackMounted = true
		m.renderNativeDanmaku(sess, seq, true)
		return
	}
	if sess.player == nil {
		return
	}
	sess.trackMu.Lock()
	defer sess.trackMu.Unlock()
	if err := m.arrangeTracksLocked(sess, true, true); err != nil {
		log.Printf("player: 挂载或热重载弹幕轨失败：%v", err)
	}
}

func setDanmakuVisibility(pl *mpv.Player, dialogueSubs int, visible bool) {
	prop := "secondary-sub-visibility"
	if dialogueSubs == 0 {
		prop = "sub-visibility"
	}
	if err := pl.SetProperty(prop, visible); err != nil {
		log.Printf("player: 设置弹幕可见性（%s=%v）失败：%v", prop, visible, err)
	}
}

func (m *Manager) rerenderDanmakuLocal(sess *session, cfg store.PlayerConfig) error {
	if m.nativeDanmaku() {
		m.renderNativeDanmakuWithConfig(sess, cfg, 0, false, false)
		return nil
	}
	comments := sess.commentsSnapshot()
	if len(comments) == 0 || sess.assTarget == "" {
		return nil
	}
	opts, _ := danmakuOptionsFromConfig(cfg)
	sess.assWriteMu.Lock()
	_, err := danmaku.WriteFile(sess.assTarget, comments, opts)
	sess.assWriteMu.Unlock()
	if err != nil {
		return err
	}
	return m.reloadDanmakuTrack(sess)
}

// handleDanmakuStyle 处理 danmaku-style <opacity> <area> <fontSize> <scrollDur>：
// 持久化样式、从内存缓存评论零网络重生成 ASS，并只热重载弹幕字幕轨。
func (m *Manager) handleDanmakuStyle(sess *session, args []string) {
	if sess == nil || len(args) < 5 {
		return
	}
	opacity, ok1 := parseIntArg(args[1])
	area, ok2 := parseFloatArg(args[2])
	fontSize, ok3 := parseIntArg(args[3])
	scrollDur, ok4 := parseFloatArg(args[4])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return
	}
	opacity = clampInt(opacity, danmakuMinOpacity, danmakuMaxOpacity)
	area = clampFloat(area, danmakuMinArea, danmakuMaxArea)
	fontSize = clampInt(fontSize, danmakuMinFontSize, danmakuMaxFontSize)
	scrollDur = clampFloat(scrollDur, danmakuMinScrollDur, danmakuMaxScrollDur)

	cfg, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
		op, ar, fs, sd := opacity, area, fontSize, scrollDur
		c.Danmaku = &store.DanmakuConfig{
			Opacity:      &op,
			DisplayRatio: &ar,
			FontSize:     &fs,
			ScrollDur:    &sd,
		}
	})
	if err != nil {
		log.Printf("player: 保存弹幕样式设置失败：%v", err)
		m.uiToast(sess, "弹幕样式没能保存", "")
		m.pushUIState(sess)
		return
	}
	if err := m.rerenderDanmakuLocal(sess, cfg); err != nil {
		log.Printf("player: 本地更新弹幕样式失败：%v", err)
		m.uiToast(sess, "更新弹幕样式失败", err.Error())
	}
	m.pushUIState(sess)
}

// handleDanmakuReset 处理 danmaku-reset：清空弹幕样式覆盖、零网络重渲染并提示。
func (m *Manager) handleDanmakuReset(sess *session) {
	if sess == nil {
		return
	}
	cfg, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) {
		c.Danmaku = nil
	})
	if err != nil {
		log.Printf("player: 恢复弹幕默认样式失败：%v", err)
		m.uiToast(sess, "恢复默认失败", "")
		m.pushUIState(sess)
		return
	}
	if err := m.rerenderDanmakuLocal(sess, cfg); err != nil {
		log.Printf("player: 重置后重载弹幕失败：%v", err)
	}
	m.pushUIState(sess)
	m.uiToast(sess, "弹幕显示已恢复默认", "")
}

// handleDanmakuSource 处理 danmaku-source <episodeId>：拉取目标集弹幕、写入 ASS、
// 仅更新 DandanEpisodeID（不动 AnilistID/Episode 保护进度同步）并挂载/热重载。
func (m *Manager) handleDanmakuSource(sess *session, args []string) {
	if sess == nil || len(args) < 2 {
		return
	}
	episodeID, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || episodeID <= 0 {
		return
	}
	m.switchDanmakuEpisode(sess, episodeID)
}

func (m *Manager) switchDanmakuEpisode(sess *session, episodeID int64) {
	if sess == nil || episodeID <= 0 {
		return
	}
	if m.opts.Client == nil {
		m.uiToast(sess, "切换弹幕失败", "未配置弹幕服务")
		m.pushUIState(sess)
		return
	}

	sess.mu.Lock()
	sess.dmSeq++
	seq := sess.dmSeq
	sess.dmLoading = true
	epLabel, epTitle := episodeInfoFromList(sess.dmEpisodes, episodeID)
	animeID := sess.dmAnimeID
	bgmID := sess.dmBgmID
	animeTitle := sess.dmAnimeTitle
	sess.mu.Unlock()

	m.pushUIState(sess)

	m.resolving.Add(1)
	go func() {
		defer m.resolving.Done()
		baseCtx := sess.uiContext()
		ctx, cancel := context.WithTimeout(baseCtx, danmakuActionTimeout)
		defer cancel()

		comments, err := m.opts.Client.Comments(ctx, episodeID)
		if err != nil {
			stale := false
			sess.mu.Lock()
			if sess.dmSeq != seq {
				stale = true
			} else {
				sess.dmLoading = false
			}
			sess.mu.Unlock()
			if stale || baseCtx.Err() != nil {
				return
			}
			m.pushUIState(sess)
			m.uiToast(sess, "切换弹幕失败", classifyAnimegoErr(err))
			return
		}

		if !sess.isDanmakuSeq(seq) || baseCtx.Err() != nil {
			return
		}

		opts, _ := danmakuOptionsFromConfig(m.playerConfig())
		var stats danmaku.Stats
		if m.nativeDanmaku() {
			_, stats = danmaku.Layout(comments, opts)
		} else {
			sess.assWriteMu.Lock()
			if !sess.isDanmakuSeq(seq) || baseCtx.Err() != nil {
				sess.assWriteMu.Unlock()
				return
			}
			var writeErr error
			stats, writeErr = danmaku.WriteFile(sess.assTarget, comments, opts)
			sess.assWriteMu.Unlock()
			if writeErr != nil {
				stale := false
				sess.mu.Lock()
				if sess.dmSeq != seq {
					stale = true
				} else {
					sess.dmLoading = false
				}
				sess.mu.Unlock()
				if stale || baseCtx.Err() != nil {
					return
				}
				m.pushUIState(sess)
				m.uiToast(sess, "切换弹幕失败", writeErr.Error())
				return
			}
		}

		dur := 0.0
		if sess.player != nil {
			dur = sess.player.State().Duration
		}
		var hm []float64
		hmWithDur := false
		if stats.Converted > 0 {
			hm = danmaku.Heatmap(comments, dur, danmakuHeatmapBuckets)
			hmWithDur = dur > 0
		}

		// 若初始解析已落盘但尚未写回内存，落盘前先继承 Store 中已有的作品身份，防止覆盖丢失 AnilistID/Episode。
		var persisted store.Binding
		hasPersisted := false
		if sess.item.FileID != "" && m.opts.Store != nil {
			if cur, ok := m.opts.Store.Binding(sess.item.FileID); ok && m.agreesWithAssociation(sess.item.FileID, cur) {
				persisted = cur
				hasPersisted = true
			}
		}

		var updatedBinding store.Binding
		sess.mu.Lock()
		if sess.dmSeq != seq || baseCtx.Err() != nil {
			sess.mu.Unlock()
			return
		}
		if hasPersisted {
			if sess.binding.AnilistID == 0 && persisted.AnilistID > 0 {
				sess.binding.AnilistID = persisted.AnilistID
			}
			if sess.binding.Episode == 0 && persisted.Episode > 0 {
				sess.binding.Episode = persisted.Episode
			}
			if sess.binding.Title == "" && persisted.Title != "" {
				sess.binding.Title = persisted.Title
			}
			if sess.binding.CoverURL == "" && persisted.CoverURL != "" {
				sess.binding.CoverURL = persisted.CoverURL
			}
		}
		sess.comments = comments
		sess.heatmap = hm
		sess.heatmapWithDuration = hmWithDur
		if !m.nativeDanmaku() {
			sess.assPath = sess.assTarget
		}
		sess.danmaku = DanmakuInfo{State: "ok", Count: stats.Converted}
		sess.dmLoading = false
		if lbl, t := episodeInfoFromList(sess.dmEpisodes, episodeID); lbl != "" {
			epLabel = lbl
			if t != "" {
				epTitle = t
			}
		}
		sess.dmEpisodeLabel = epLabel
		// 只更新弹幕作品与剧集绑定，绝不改 AnilistID / Episode，避免污染「看完」回写。
		sess.binding.DandanEpisodeID = episodeID
		if epTitle != "" {
			sess.binding.EpisodeTitle = epTitle
		}
		if animeID > 0 || bgmID > 0 {
			sess.binding.DandanAnimeID = animeID
			sess.binding.BgmID = bgmID
		}
		if sess.binding.Title == "" && animeTitle != "" {
			sess.binding.Title = animeTitle
		}
		sess.binding.MatchedAt = time.Now().UnixMilli()
		updatedBinding = sess.binding
		sess.mu.Unlock()

		if sess.item.FileID != "" && m.opts.Store != nil {
			m.saveBinding(sess.item.FileID, updatedBinding)
		}
		m.mountOrReloadDanmakuSource(sess, seq)
		m.pushUIState(sess)
		toastTitle := "已切换弹幕"
		if epLabel != "" {
			toastTitle = "已切换弹幕：" + epLabel
		}
		m.uiToast(sess, toastTitle, fmt.Sprintf("%d 条弹幕", stats.Converted))
	}()
}

// handleDanmakuLoadAll 处理 danmaku-load-all：优先命中 Manager 全集缓存（零网络），
// 未命中时按需拉取全集列表（含 OVA/SP）并缓存。
func (m *Manager) handleDanmakuLoadAll(sess *session) {
	if sess == nil {
		return
	}
	sess.mu.Lock()
	if sess.dmAllLoaded || sess.dmLoadingAll {
		sess.mu.Unlock()
		return
	}
	dandanAnimeID := firstPositive64(sess.dmAnimeID, sess.binding.DandanAnimeID)
	bgmID := firstPositive(sess.dmBgmID, sess.binding.BgmID)
	title := firstNonEmpty(sess.dmAnimeTitle, sess.binding.Title, parsedTitle(sess.item))
	sess.mu.Unlock()

	if cached, ok := m.getFullEpisodes(dandanAnimeID, bgmID); ok {
		sess.mu.Lock()
		sess.dmEpisodes = cached
		sess.dmAllLoaded = true
		sess.dmLoadingAll = false
		if dandanAnimeID > 0 && sess.dmAnimeID == 0 {
			sess.dmAnimeID = dandanAnimeID
		}
		if bgmID > 0 && sess.dmBgmID == 0 {
			sess.dmBgmID = bgmID
		}
		sess.mu.Unlock()
		m.pushUIState(sess)
		return
	}

	dc, ok := m.dandanClient()
	if !ok {
		m.uiToast(sess, "载入剧集失败", "未配置弹幕服务")
		m.pushUIState(sess)
		return
	}

	sess.mu.Lock()
	if sess.dmAllLoaded || sess.dmLoadingAll {
		sess.mu.Unlock()
		return
	}
	sess.dmEpSeq++
	epSeq := sess.dmEpSeq
	sess.dmLoadingAll = true
	sess.mu.Unlock()

	m.pushUIState(sess)

	m.resolving.Add(1)
	go func() {
		defer m.resolving.Done()
		baseCtx := sess.uiContext()
		ctx, cancel := context.WithTimeout(baseCtx, danmakuActionTimeout)
		defer cancel()

		targetDanID, targetBgmID := dandanAnimeID, bgmID
		if targetDanID <= 0 && targetBgmID <= 0 {
			if title == "" {
				m.failLoadAll(sess, epSeq, baseCtx, "缺少作品信息")
				return
			}
			results, err := dc.DandanSearch(ctx, title)
			if err != nil {
				m.failLoadAll(sess, epSeq, baseCtx, classifyAnimegoErr(err))
				return
			}
			best, found := pickBestSearchResult(results)
			if !found {
				m.failLoadAll(sess, epSeq, baseCtx, "未找到该作品的完整剧集")
				return
			}
			targetDanID, targetBgmID = best.DandanAnimeID, best.BgmID
			if cached, ok := m.getFullEpisodes(targetDanID, targetBgmID); ok {
				m.applyLoadedEpisodes(sess, epSeq, baseCtx, cached, targetDanID, targetBgmID, best.Title, false)
				return
			}
		}

		list, err := dc.DandanEpisodes(ctx, targetDanID, targetBgmID)
		if err != nil {
			m.failLoadAll(sess, epSeq, baseCtx, classifyAnimegoErr(err))
			return
		}
		eps := episodesFromDandanList(list.Episodes)
		finalDanID := firstPositive64(list.DandanAnimeID, targetDanID)
		finalBgmID := firstPositive(list.BgmID, targetBgmID)
		m.putFullEpisodes(finalDanID, finalBgmID, eps)
		m.applyLoadedEpisodes(sess, epSeq, baseCtx, eps, finalDanID, finalBgmID, list.Title, false)
	}()
}

func (m *Manager) failLoadAll(sess *session, epSeq uint64, baseCtx context.Context, reason string) {
	stale := false
	sess.mu.Lock()
	if sess.dmEpSeq != epSeq {
		stale = true
	} else {
		sess.dmLoadingAll = false
	}
	sess.mu.Unlock()
	if stale || baseCtx.Err() != nil {
		return
	}
	m.pushUIState(sess)
	m.uiToast(sess, "载入剧集失败", reason)
}

func (m *Manager) applyLoadedEpisodes(sess *session, epSeq uint64, baseCtx context.Context, eps []uiDanmakuEpisode, danID int64, bgmID int, title string, picked bool) {
	sess.mu.Lock()
	if sess.dmEpSeq != epSeq || baseCtx.Err() != nil {
		sess.mu.Unlock()
		return
	}
	sess.dmEpisodes = cloneEpisodes(eps)
	sess.dmAllLoaded = true
	sess.dmLoadingAll = false
	if danID > 0 {
		sess.dmAnimeID = danID
	}
	if bgmID > 0 {
		sess.dmBgmID = bgmID
	}
	if title != "" && (picked || sess.dmAnimeTitle == "") {
		sess.dmAnimeTitle = title
	}
	finalTitle := sess.dmAnimeTitle
	sess.mu.Unlock()

	m.pushUIState(sess)
	if picked {
		if sess.player != nil {
			if err := sess.player.SendUIDanmakuView("source"); err != nil {
				log.Printf("player: 切换弹幕视图失败：%v", err)
			}
		}
		toastTitle := "已切换作品"
		if finalTitle != "" {
			toastTitle = "已切换作品：" + finalTitle
		}
		m.uiToast(sess, toastTitle, fmt.Sprintf("共 %d 集", len(eps)))
		return
	}
	m.uiToast(sess, "已载入全部剧集", fmt.Sprintf("共 %d 集", len(eps)))
}

func pickBestSearchResult(results []animego.DandanSearchResult) (animego.DandanSearchResult, bool) {
	var fallback animego.DandanSearchResult
	hasFallback := false
	for _, r := range results {
		if r.DandanAnimeID > 0 {
			return r, true
		}
		if !hasFallback && r.BgmID > 0 {
			fallback = r
			hasFallback = true
		}
	}
	return fallback, hasFallback
}

// handleDanmakuSearch 处理 danmaku-search <keyword...>。
func (m *Manager) handleDanmakuSearch(sess *session, args []string) {
	if sess == nil || len(args) < 2 {
		return
	}
	kw := strings.TrimSpace(strings.Join(args[1:], " "))
	if kw == "" {
		return
	}
	m.startDanmakuSearch(sess, kw)
}

func (m *Manager) startDanmakuSearch(sess *session, kw string) {
	dc, ok := m.dandanClient()
	if !ok {
		sess.mu.Lock()
		sess.dmSearchSeq++
		sess.dmSearching = false
		sess.dmSearchQuery = kw
		sess.dmSearchResults = nil
		sess.dmSearchError = "未配置弹幕搜索服务"
		sess.mu.Unlock()
		m.pushUIState(sess)
		m.uiToast(sess, "搜索弹幕番剧失败", "未配置弹幕服务")
		return
	}

	sess.mu.Lock()
	sess.dmSearchSeq++
	seq := sess.dmSearchSeq
	sess.dmSearching = true
	sess.dmSearchQuery = kw
	sess.dmSearchError = ""
	sess.mu.Unlock()

	m.pushUIState(sess)

	m.resolving.Add(1)
	go func() {
		defer m.resolving.Done()
		baseCtx := sess.uiContext()
		ctx, cancel := context.WithTimeout(baseCtx, danmakuActionTimeout)
		defer cancel()

		res, err := dc.DandanSearch(ctx, kw)
		sess.mu.Lock()
		if sess.dmSearchSeq != seq || baseCtx.Err() != nil {
			sess.mu.Unlock()
			return
		}
		sess.dmSearching = false
		if err != nil {
			sess.dmSearchResults = nil
			sess.dmSearchError = classifyAnimegoErr(err)
		} else {
			items := make([]uiDanmakuSearchItem, 0, len(res))
			for _, r := range res {
				if r.DandanAnimeID <= 0 && r.BgmID <= 0 {
					continue
				}
				items = append(items, uiDanmakuSearchItem{
					Source:        r.Source,
					Title:         firstNonEmpty(r.TitleChinese, r.Title),
					DandanAnimeID: r.DandanAnimeID,
					BgmID:         r.BgmID,
					Episodes:      r.Episodes,
				})
			}
			sess.dmSearchResults = items
			sess.dmSearchError = ""
		}
		sess.mu.Unlock()

		m.pushUIState(sess)
	}()
}

// handleDanmakuSearchPrompt 处理 danmaku-search-prompt：打开桌面原生 Spotlight 毛玻璃选番卡片，
// 在卡片内完成搜番与选集，选中后复用切集链路拉取弹幕并热重载。
func (m *Manager) handleDanmakuSearchPrompt(sess *session) {
	if sess == nil || m.opts.DanmakuSpotlight == nil {
		return
	}
	sess.mu.Lock()
	initialQuery := sess.dmSearchQuery
	initialItems := cloneSearchItems(sess.dmSearchResults)
	currentEpisodeID := sess.binding.DandanEpisodeID
	sess.mu.Unlock()

	initialResults := make([]DanmakuSpotlightAnime, 0, len(initialItems))
	for _, it := range initialItems {
		initialResults = append(initialResults, DanmakuSpotlightAnime{
			Title:         it.Title,
			DandanAnimeID: it.DandanAnimeID,
			BgmID:         it.BgmID,
			Episodes:      it.Episodes,
		})
	}

	req := DanmakuSpotlightRequest{
		InitialQuery:     initialQuery,
		InitialResults:   initialResults,
		CurrentEpisodeID: currentEpisodeID,
		Search: func(ctx context.Context, keyword string) ([]DanmakuSpotlightAnime, error) {
			kw := strings.TrimSpace(keyword)
			if kw == "" {
				return nil, nil
			}
			dc, ok := m.dandanClient()
			if !ok {
				return nil, fmt.Errorf("未配置弹幕搜索服务")
			}
			callCtx, cancel := context.WithTimeout(ctx, danmakuActionTimeout)
			defer cancel()
			res, err := dc.DandanSearch(callCtx, kw)
			if err != nil {
				return nil, fmt.Errorf("%s", classifyAnimegoErr(err))
			}
			out := make([]DanmakuSpotlightAnime, 0, len(res))
			uiItems := make([]uiDanmakuSearchItem, 0, len(res))
			for _, r := range res {
				if r.DandanAnimeID <= 0 && r.BgmID <= 0 {
					continue
				}
				title := firstNonEmpty(r.TitleChinese, r.Title)
				out = append(out, DanmakuSpotlightAnime{
					Title:         title,
					DandanAnimeID: r.DandanAnimeID,
					BgmID:         r.BgmID,
					Episodes:      r.Episodes,
				})
				uiItems = append(uiItems, uiDanmakuSearchItem{
					Source:        r.Source,
					Title:         title,
					DandanAnimeID: r.DandanAnimeID,
					BgmID:         r.BgmID,
					Episodes:      r.Episodes,
				})
			}
			sess.mu.Lock()
			if ctx.Err() == nil {
				sess.dmSearchSeq++
				sess.dmSearching = false
				sess.dmSearchQuery = kw
				sess.dmSearchResults = uiItems
				sess.dmSearchError = ""
			}
			sess.mu.Unlock()
			return out, nil
		},
		Episodes: func(ctx context.Context, anime DanmakuSpotlightAnime) ([]DanmakuSpotlightEpisode, error) {
			if cached, ok := m.getFullEpisodes(anime.DandanAnimeID, anime.BgmID); ok {
				return spotlightEpisodesFromUI(cached), nil
			}
			dc, ok := m.dandanClient()
			if !ok {
				return nil, fmt.Errorf("未配置弹幕服务")
			}
			callCtx, cancel := context.WithTimeout(ctx, danmakuActionTimeout)
			defer cancel()
			list, err := dc.DandanEpisodes(callCtx, anime.DandanAnimeID, anime.BgmID)
			if err != nil {
				return nil, fmt.Errorf("%s", classifyAnimegoErr(err))
			}
			eps := episodesFromDandanList(list.Episodes)
			finalDanID := firstPositive64(list.DandanAnimeID, anime.DandanAnimeID)
			finalBgmID := firstPositive(list.BgmID, anime.BgmID)
			m.putFullEpisodes(finalDanID, finalBgmID, eps)
			return spotlightEpisodesFromUI(eps), nil
		},
	}

	m.resolving.Add(1)
	go func() {
		defer m.resolving.Done()
		baseCtx := sess.uiContext()
		pick, ok := m.opts.DanmakuSpotlight(baseCtx, req)
		if !ok || pick.EpisodeID <= 0 || baseCtx.Err() != nil {
			return
		}
		uiEps := make([]uiDanmakuEpisode, 0, len(pick.Episodes))
		for _, ep := range pick.Episodes {
			if ep.ID <= 0 {
				continue
			}
			uiEps = append(uiEps, uiDanmakuEpisode{
				ID:    ep.ID,
				Num:   ep.Num,
				Title: ep.Title,
			})
		}
		if len(uiEps) == 0 {
			if cached, ok := m.getFullEpisodes(pick.Anime.DandanAnimeID, pick.Anime.BgmID); ok {
				uiEps = cached
			}
		}

		sess.mu.Lock()
		sess.dmEpSeq++
		if pick.Anime.DandanAnimeID > 0 || pick.Anime.BgmID > 0 {
			sess.dmAnimeID = pick.Anime.DandanAnimeID
			sess.dmBgmID = pick.Anime.BgmID
		}
		if title := strings.TrimSpace(pick.Anime.Title); title != "" {
			sess.dmAnimeTitle = title
		}
		if len(uiEps) > 0 {
			sess.dmEpisodes = uiEps
			sess.dmAllLoaded = true
			sess.dmLoadingAll = false
		} else {
			sess.dmEpisodes = nil
			sess.dmAllLoaded = false
			sess.dmLoadingAll = false
		}
		sess.mu.Unlock()

		m.switchDanmakuEpisode(sess, pick.EpisodeID)
	}()
}

func spotlightEpisodesFromUI(eps []uiDanmakuEpisode) []DanmakuSpotlightEpisode {
	out := make([]DanmakuSpotlightEpisode, 0, len(eps))
	for _, ep := range eps {
		out = append(out, DanmakuSpotlightEpisode{
			ID:    ep.ID,
			Num:   ep.Num,
			Title: ep.Title,
		})
	}
	return out
}

// handleDanmakuPickAnime 处理 danmaku-pick-anime <dandanAnimeId> <bgmId> <title...>：
// 切换当前作品并载入其全集列表（优先走缓存），随后切回选集视图。
func (m *Manager) handleDanmakuPickAnime(sess *session, args []string) {
	if sess == nil || len(args) < 3 {
		return
	}
	dandanAnimeID, err1 := strconv.ParseInt(args[1], 10, 64)
	bgmID, err2 := strconv.Atoi(args[2])
	if err1 != nil || err2 != nil || (dandanAnimeID <= 0 && bgmID <= 0) {
		m.uiToast(sess, "无法载入该作品剧集", "缺少弹幕来源标识")
		return
	}
	title := strings.TrimSpace(strings.Join(args[3:], " "))

	sess.mu.Lock()
	sess.dmEpSeq++
	epSeq := sess.dmEpSeq
	sess.dmAnimeID = dandanAnimeID
	sess.dmBgmID = bgmID
	if title != "" {
		sess.dmAnimeTitle = title
	}
	sess.dmAllLoaded = false
	sess.mu.Unlock()

	if cached, ok := m.getFullEpisodes(dandanAnimeID, bgmID); ok {
		m.applyLoadedEpisodes(sess, epSeq, sess.uiContext(), cached, dandanAnimeID, bgmID, title, true)
		return
	}

	dc, ok := m.dandanClient()
	if !ok {
		m.uiToast(sess, "载入剧集失败", "未配置弹幕服务")
		m.pushUIState(sess)
		return
	}

	sess.mu.Lock()
	if sess.dmEpSeq != epSeq {
		sess.mu.Unlock()
		return
	}
	sess.dmLoadingAll = true
	sess.dmEpisodes = nil
	sess.mu.Unlock()

	m.pushUIState(sess)
	if sess.player != nil {
		if err := sess.player.SendUIDanmakuView("source"); err != nil {
			log.Printf("player: 切换弹幕选集视图失败：%v", err)
		}
	}

	m.resolving.Add(1)
	go func() {
		defer m.resolving.Done()
		baseCtx := sess.uiContext()
		ctx, cancel := context.WithTimeout(baseCtx, danmakuActionTimeout)
		defer cancel()

		list, err := dc.DandanEpisodes(ctx, dandanAnimeID, bgmID)
		if err != nil {
			m.failLoadAll(sess, epSeq, baseCtx, classifyAnimegoErr(err))
			return
		}
		eps := episodesFromDandanList(list.Episodes)
		finalDanID := firstPositive64(list.DandanAnimeID, dandanAnimeID)
		finalBgmID := firstPositive(list.BgmID, bgmID)
		m.putFullEpisodes(finalDanID, finalBgmID, eps)
		m.applyLoadedEpisodes(sess, epSeq, baseCtx, eps, finalDanID, finalBgmID, firstNonEmpty(title, list.Title), true)
	}()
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
