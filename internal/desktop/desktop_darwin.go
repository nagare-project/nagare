//go:build darwin && cgo && libmpv

package desktop

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework OpenGL -framework QuartzCore -framework MediaPlayer -framework CoreVideo -framework CoreText -lmpv.2
#include <stdlib.h>
#include "desktop_darwin.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/nagare-project/nagare/internal/mpv"
)

type spotlightInitialPayload struct {
	InitialQuery     string                  `json:"initialQuery"`
	InitialResults   []DanmakuSpotlightAnime `json:"initialResults"`
	CurrentEpisodeID int64                   `json:"currentEpisodeId"`
}

type spotlightResult struct {
	pick DanmakuSpotlightPick
	ok   bool
}

type spotlightSession struct {
	token  uint64
	ctx    context.Context
	cancel context.CancelFunc
	req    DanmakuSpotlightRequest
	done   chan spotlightResult
	closed atomic.Bool

	mu           sync.Mutex
	searchCancel context.CancelFunc
	epCancel     context.CancelFunc
	epReqID      uint64
	lastAnimeKey string
	lastEpisodes []DanmakuSpotlightEpisode
}

var (
	spotlightMu     sync.Mutex
	activeSpotlight *spotlightSession
	spotlightSeq    atomic.Uint64

	// 测试钩子：默认指向真实 cgo 调用，单测可替换以验证并发守卫、异步回填与取消路径。
	spotlightOpenFn           = cSpotlightOpen
	spotlightSearchResultFn   = cSpotlightSearchResult
	spotlightEpisodesResultFn = cSpotlightEpisodesResult
	spotlightCancelFn         = cSpotlightCancel
	spotlightFocusFn          = cSpotlightFocus
)

// Available 报告这个构建里有没有桌面窗口：带 libmpv 标签的 macOS cgo 构建恒为真。
// 能不能用还要看有没有 Cocoa 事件循环（托盘），由调用方判断。
func Available() bool { return true }

type darwinDanmakuRenderer struct {
	gen atomic.Uint64
}

var darwinDanmaku = &darwinDanmakuRenderer{}

// NativeDanmaku 返回 macOS 原生 60/120Hz CoreAnimation 弹幕渲染层。
func NativeDanmaku() DanmakuRenderer { return darwinDanmaku }

func (r *darwinDanmakuRenderer) SetDanmaku(payload danmaku.RenderPayload) {
	gen := r.gen.Add(1)
	if payload.Events == nil {
		payload.Events = []danmaku.Event{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		log.Printf("desktop: 序列化弹幕载荷失败：%v", err)
		C.nagare_desktop_danmaku_clear(C.uint64_t(gen))
		return
	}
	cJSON := C.CString(string(raw))
	defer C.free(unsafe.Pointer(cJSON))
	C.nagare_desktop_danmaku_set(cJSON, C.uint64_t(gen))
}

func (r *darwinDanmakuRenderer) SetVisible(visible bool) {
	gen := r.gen.Add(1)
	v := C.int(0)
	if visible {
		v = 1
	}
	C.nagare_desktop_danmaku_set_visible(v, C.uint64_t(gen))
}

func (r *darwinDanmakuRenderer) Clear() {
	gen := r.gen.Add(1)
	C.nagare_desktop_danmaku_clear(C.uint64_t(gen))
}

// SupportsDanmakuSpotlight 报告当前构建是否支持原生毛玻璃弹幕选番卡片（完整支持 macOS 原生中文输入法）。
func SupportsDanmakuSpotlight() bool { return true }

// PickDanmakuSource 在桌面窗口画面层上打开 Spotlight 风格毛玻璃弹幕选番卡片，
// 阻塞直到用户选中剧集、按 ESC/点遮罩取消、并发重入或 ctx 结束。
func PickDanmakuSource(ctx context.Context, req DanmakuSpotlightRequest) (DanmakuSpotlightPick, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return DanmakuSpotlightPick{}, false
	}

	spotlightMu.Lock()
	if activeSpotlight != nil {
		spotlightMu.Unlock()
		spotlightFocusFn()
		return DanmakuSpotlightPick{}, false
	}
	sessCtx, sessCancel := context.WithCancel(ctx)
	token := spotlightSeq.Add(1)
	sess := &spotlightSession{
		token:  token,
		ctx:    sessCtx,
		cancel: sessCancel,
		req:    req,
		done:   make(chan spotlightResult, 1),
	}
	activeSpotlight = sess
	spotlightMu.Unlock()

	defer func() {
		sess.closed.Store(true)
		sessCancel()
		sess.mu.Lock()
		if sess.searchCancel != nil {
			sess.searchCancel()
			sess.searchCancel = nil
		}
		if sess.epCancel != nil {
			sess.epCancel()
			sess.epCancel = nil
		}
		sess.mu.Unlock()

		spotlightMu.Lock()
		if activeSpotlight == sess {
			activeSpotlight = nil
		}
		spotlightMu.Unlock()
	}()

	initialResults := req.InitialResults
	if initialResults == nil {
		initialResults = []DanmakuSpotlightAnime{}
	}
	payload, err := json.Marshal(spotlightInitialPayload{
		InitialQuery:     strings.TrimSpace(req.InitialQuery),
		InitialResults:   initialResults,
		CurrentEpisodeID: req.CurrentEpisodeID,
	})
	if err != nil {
		log.Printf("desktop: 序列化 Spotlight 初始数据失败：%v", err)
		return DanmakuSpotlightPick{}, false
	}

	spotlightOpenFn(token, string(payload))

	select {
	case res := <-sess.done:
		if !res.ok || ctx.Err() != nil {
			spotlightCancelFn(token)
			return DanmakuSpotlightPick{}, false
		}
		return res.pick, true
	case <-ctx.Done():
		spotlightCancelFn(token)
		return DanmakuSpotlightPick{}, false
	}
}

func spotlightAnimeKey(dandanAnimeID int64, bgmID int) string {
	return fmt.Sprintf("%d:%d", dandanAnimeID, bgmID)
}

func getActiveSpotlight(token uint64) *spotlightSession {
	spotlightMu.Lock()
	defer spotlightMu.Unlock()
	if activeSpotlight == nil || activeSpotlight.token != token || activeSpotlight.closed.Load() {
		return nil
	}
	return activeSpotlight
}

func handleSpotlightSearch(token, reqID uint64, query string) {
	sess := getActiveSpotlight(token)
	if sess == nil {
		return
	}
	kw := strings.TrimSpace(query)
	if kw == "" {
		spotlightSearchResultFn(token, reqID, "[]", "")
		return
	}
	if sess.req.Search == nil {
		spotlightSearchResultFn(token, reqID, "", "未配置弹幕搜索服务")
		return
	}

	sess.mu.Lock()
	if sess.searchCancel != nil {
		sess.searchCancel()
	}
	sCtx, sCancel := context.WithCancel(sess.ctx)
	sess.searchCancel = sCancel
	sess.mu.Unlock()

	go func() {
		defer sCancel()
		items, err := sess.req.Search(sCtx, kw)
		if sCtx.Err() != nil || sess.closed.Load() {
			return
		}
		if err != nil {
			spotlightSearchResultFn(token, reqID, "", err.Error())
			return
		}
		if items == nil {
			items = []DanmakuSpotlightAnime{}
		}
		raw, merr := json.Marshal(items)
		if merr != nil {
			spotlightSearchResultFn(token, reqID, "", "解析搜索结果失败")
			return
		}
		if sCtx.Err() != nil || sess.closed.Load() {
			return
		}
		spotlightSearchResultFn(token, reqID, string(raw), "")
	}()
}

func handleSpotlightEpisodes(token, reqID uint64, anime DanmakuSpotlightAnime) {
	sess := getActiveSpotlight(token)
	if sess == nil {
		return
	}
	if sess.req.Episodes == nil {
		spotlightEpisodesResultFn(token, reqID, "", "未配置剧集查询服务")
		return
	}

	sess.mu.Lock()
	if sess.epCancel != nil {
		sess.epCancel()
	}
	eCtx, eCancel := context.WithCancel(sess.ctx)
	sess.epCancel = eCancel
	sess.epReqID = reqID
	sess.mu.Unlock()

	go func() {
		defer eCancel()
		eps, err := sess.req.Episodes(eCtx, anime)
		if eCtx.Err() != nil || sess.closed.Load() {
			return
		}
		if err != nil {
			spotlightEpisodesResultFn(token, reqID, "", err.Error())
			return
		}
		if eps == nil {
			eps = []DanmakuSpotlightEpisode{}
		}
		copied := make([]DanmakuSpotlightEpisode, len(eps))
		copy(copied, eps)
		sess.mu.Lock()
		if eCtx.Err() != nil || sess.closed.Load() || sess.epReqID != reqID {
			sess.mu.Unlock()
			return
		}
		sess.lastAnimeKey = spotlightAnimeKey(anime.DandanAnimeID, anime.BgmID)
		sess.lastEpisodes = copied
		sess.mu.Unlock()

		raw, merr := json.Marshal(copied)
		if merr != nil {
			spotlightEpisodesResultFn(token, reqID, "", "解析剧集列表失败")
			return
		}
		if eCtx.Err() != nil || sess.closed.Load() {
			return
		}
		spotlightEpisodesResultFn(token, reqID, string(raw), "")
	}()
}

func handleSpotlightFinish(token uint64, ok bool, anime DanmakuSpotlightAnime, episodeID int64) {
	spotlightMu.Lock()
	sess := activeSpotlight
	if sess == nil || sess.token != token {
		spotlightMu.Unlock()
		return
	}
	spotlightMu.Unlock()

	if !sess.closed.CompareAndSwap(false, true) {
		return
	}

	var res spotlightResult
	if ok && episodeID > 0 {
		var eps []DanmakuSpotlightEpisode
		sess.mu.Lock()
		if sess.lastAnimeKey == spotlightAnimeKey(anime.DandanAnimeID, anime.BgmID) && len(sess.lastEpisodes) > 0 {
			eps = make([]DanmakuSpotlightEpisode, len(sess.lastEpisodes))
			copy(eps, sess.lastEpisodes)
		}
		sess.mu.Unlock()
		res = spotlightResult{
			ok: true,
			pick: DanmakuSpotlightPick{
				Anime:     anime,
				Episodes:  eps,
				EpisodeID: episodeID,
			},
		}
	}
	select {
	case sess.done <- res:
	default:
	}
}

func cSpotlightOpen(token uint64, initialJSON string) {
	cj := C.CString(initialJSON)
	defer C.free(unsafe.Pointer(cj))
	C.nagare_desktop_spotlight_open(C.uint64_t(token), cj)
}

func cSpotlightSearchResult(token, reqID uint64, resultsJSON, errMsg string) {
	cr := C.CString(resultsJSON)
	ce := C.CString(errMsg)
	defer C.free(unsafe.Pointer(cr))
	defer C.free(unsafe.Pointer(ce))
	C.nagare_desktop_spotlight_search_result(C.uint64_t(token), C.uint64_t(reqID), cr, ce)
}

func cSpotlightEpisodesResult(token, reqID uint64, episodesJSON, errMsg string) {
	cr := C.CString(episodesJSON)
	ce := C.CString(errMsg)
	defer C.free(unsafe.Pointer(cr))
	defer C.free(unsafe.Pointer(ce))
	C.nagare_desktop_spotlight_episodes_result(C.uint64_t(token), C.uint64_t(reqID), cr, ce)
}

func cSpotlightCancel(token uint64) {
	C.nagare_desktop_spotlight_cancel(C.uint64_t(token))
}

func cSpotlightFocus() {
	C.nagare_desktop_spotlight_focus()
}

//export nagareSpotlightSearch
func nagareSpotlightSearch(token C.uint64_t, reqID C.uint64_t, query *C.char) {
	var q string
	if query != nil {
		q = C.GoString(query)
	}
	handleSpotlightSearch(uint64(token), uint64(reqID), q)
}

//export nagareSpotlightEpisodes
func nagareSpotlightEpisodes(token C.uint64_t, reqID C.uint64_t, dandanAnimeID C.int64_t, bgmID C.int, title *C.char) {
	var t string
	if title != nil {
		t = C.GoString(title)
	}
	handleSpotlightEpisodes(uint64(token), uint64(reqID), DanmakuSpotlightAnime{
		Title:         t,
		DandanAnimeID: int64(dandanAnimeID),
		BgmID:         int(bgmID),
	})
}

//export nagareSpotlightFinish
func nagareSpotlightFinish(token C.uint64_t, ok C.int, dandanAnimeID C.int64_t, bgmID C.int, title *C.char, episodeID C.int64_t) {
	var t string
	if title != nil {
		t = C.GoString(title)
	}
	handleSpotlightFinish(uint64(token), ok != 0, DanmakuSpotlightAnime{
		Title:         t,
		DandanAnimeID: int64(dandanAnimeID),
		BgmID:         int(bgmID),
	}, int64(episodeID))
}

// Init 记下界面地址与允许的源，不建窗口（NSApp 那时可能还没跑起来）。
func Init(o Options) {
	url, origin := C.CString(o.URL), C.CString(o.Origin)
	defer C.free(unsafe.Pointer(url))
	defer C.free(unsafe.Pointer(origin))
	C.nagare_desktop_init(url, origin)
}

// Show 把窗口提到前面；第一次调用时建窗口。
func Show() { C.nagare_desktop_show() }

// Open 在窗口里载入 url 并把窗口提到前面。
func Open(url string) {
	c := C.CString(url)
	defer C.free(unsafe.Pointer(c))
	C.nagare_desktop_open(c)
}

// Launch 是交给 player.Options.Launch 的启动器：在桌面窗口里用进程内 libmpv 起播。
//
// 顺序：建句柄并设 Init 选项 → 初始化 → 渲染上下文（主线程）→ 连 IPC（mpv.AttachEndpoint）→
// 以属性设 BeforeLoad → loadfile。IPC 先连上再 loadfile：播放器从第一个事件开始都看得见。
// ctx 只约束起播阶段。
func Launch(ctx context.Context, opts mpv.LaunchOptions) (*mpv.Player, error) {
	if err := mpv.CheckMedia(opts.MediaPath); err != nil {
		return nil, err
	}
	endpoint, err := mpv.NewIPCEndpoint(opts.SocketDir)
	if err != nil {
		return nil, err
	}
	spec, err := libmpvSpec(opts, endpoint, backingScale())
	if err != nil {
		return nil, err
	}
	if err := call(spec.Init, func(o *C.nagare_mpv_opt, n C.int, e **C.char) C.int {
		return C.nagare_desktop_start(o, n, e)
	}); err != nil {
		return nil, fmt.Errorf("桌面窗口里的 mpv 没起来：%w", err)
	}
	p, err := mpv.AttachEndpoint(ctx, endpoint, opts.MediaPath)
	if err != nil {
		C.nagare_desktop_abort()
		return nil, fmt.Errorf("连不上桌面窗口里的 mpv：%w", err)
	}
	media := C.CString(spec.Media)
	defer C.free(unsafe.Pointer(media))
	if err := call(spec.BeforeLoad, func(o *C.nagare_mpv_opt, n C.int, e **C.char) C.int {
		return C.nagare_desktop_load(o, n, media, e)
	}); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("桌面窗口里的 mpv 没能打开这个文件：%w", err)
	}
	return p, nil
}

// backingScale 是窗口所在屏幕的缩放（Retina 为 2），只用来算缩略图尺寸；取不到按 1 算（缩略图小一半，
// 不影响播放）。thumbfast 只在起播时读一次设置，播放中把窗口拖到另一块屏幕上，缩略图尺寸不跟着变。
func backingScale() float64 {
	var scale C.double
	var cerr *C.char
	if C.nagare_desktop_backing_scale(&scale, &cerr) != 0 {
		if cerr != nil {
			log.Printf("desktop: 取不到屏幕缩放（缩略图按 1 倍）：%s", C.GoString(cerr))
			C.free(unsafe.Pointer(cerr))
		}
		return 1
	}
	return float64(scale)
}

// call 把选项交给 C（marshal 出来的内存在 fn 返回后释放；C 那边先拷进自己的对象再切主线程）。
func call(opts []mpv.LibmpvOption, fn func(*C.nagare_mpv_opt, C.int, **C.char) C.int) error {
	arr, free := marshal(opts)
	defer free()
	var cerr *C.char
	if fn(arr, C.int(len(opts)), &cerr) == 0 {
		return nil
	}
	if cerr == nil {
		return errors.New("未知错误")
	}
	defer C.free(unsafe.Pointer(cerr))
	return errors.New(C.GoString(cerr))
}

// marshal 把 Go 的选项翻成 C 数组。返回的 free 释放全部 C 内存。
func marshal(opts []mpv.LibmpvOption) (*C.nagare_mpv_opt, func()) {
	var allocs []unsafe.Pointer
	cstr := func(s string) *C.char {
		p := C.CString(s)
		allocs = append(allocs, unsafe.Pointer(p))
		return p
	}
	cstrs := func(list []string) **C.char {
		if len(list) == 0 {
			return nil
		}
		p := (**C.char)(C.malloc(C.size_t(len(list)) * C.size_t(unsafe.Sizeof(uintptr(0)))))
		allocs = append(allocs, unsafe.Pointer(p))
		s := unsafe.Slice(p, len(list))
		for i, v := range list {
			s[i] = cstr(v)
		}
		return p
	}
	free := func() {
		for _, p := range allocs {
			C.free(p)
		}
	}
	if len(opts) == 0 {
		return nil, free
	}
	arr := (*C.nagare_mpv_opt)(C.malloc(C.size_t(len(opts)) * C.size_t(unsafe.Sizeof(C.nagare_mpv_opt{}))))
	allocs = append(allocs, unsafe.Pointer(arr))
	out := unsafe.Slice(arr, len(opts))
	for i, src := range opts {
		dst := &out[i]
		*dst = C.nagare_mpv_opt{name: cstr(src.Name), kind: C.NAGARE_OPT_STRING}
		switch src.Kind {
		case mpv.OptionList:
			dst.kind = C.NAGARE_OPT_LIST
			dst.items = cstrs(src.List)
			dst.count = C.int(len(src.List))
		case mpv.OptionMap:
			keys, values := make([]string, len(src.Map)), make([]string, len(src.Map))
			for j, kv := range src.Map {
				keys[j], values[j] = kv.Key, kv.Value
			}
			dst.kind = C.NAGARE_OPT_MAP
			dst.items = cstrs(keys)
			dst.values = cstrs(values)
			dst.count = C.int(len(src.Map))
		default:
			dst.value = cstr(src.String)
		}
	}
	return arr, free
}

// navDecision 是 nav_darwin.m 导航规则的 Go 入口（给测试用）：0 放行、1 在窗口里开、2 交给默认浏览器、3 拦下。
func navDecision(url string, newWindow, subframe bool, origin string) int {
	cu, co := C.CString(url), C.CString(origin)
	defer C.free(unsafe.Pointer(cu))
	defer C.free(unsafe.Pointer(co))
	b := func(v bool) C.int {
		if v {
			return 1
		}
		return 0
	}
	return int(C.nagare_nav_decision(cu, b(newWindow), b(subframe), co))
}

//export nagareDesktopLog
func nagareDesktopLog(msg *C.char) {
	log.Printf("desktop: %s", C.GoString(msg))
}

// ── 弹幕纯 C 算法核心的 Go 测试桥接（供 danmaku_darwin_test.go 使用）──

type danmakuEventMeta struct {
	Start      float64
	End        float64
	Mode       int
	Color      int
	Width      int
	Y          int
	Overlapped bool
}

func danmakuSelectActive(events []danmakuEventMeta, t float64, cap int) []int {
	if len(events) == 0 || cap <= 0 {
		return nil
	}
	cEvents := make([]C.nagare_danmaku_event_meta, len(events))
	for i, ev := range events {
		ov := C.int(0)
		if ev.Overlapped {
			ov = 1
		}
		cEvents[i] = C.nagare_danmaku_event_meta{
			start:      C.double(ev.Start),
			end:        C.double(ev.End),
			mode:       C.int(ev.Mode),
			color:      C.int(ev.Color),
			width:      C.int(ev.Width),
			y:          C.int(ev.Y),
			overlapped: ov,
		}
	}
	prefix := make([]C.double, len(events))
	C.nagare_danmaku_prepare_prefix_max_end(&cEvents[0], C.size_t(len(events)), &prefix[0])
	out := make([]C.size_t, cap)
	n := C.nagare_danmaku_select_active(&cEvents[0], &prefix[0], C.size_t(len(events)), C.double(t), C.size_t(cap), &out[0])
	res := make([]int, int(n))
	for i := 0; i < int(n); i++ {
		res[i] = int(out[i])
	}
	return res
}

func danmakuScrollX(t, start, end, canvasW, itemW float64) (float64, bool) {
	var out C.double
	ok := C.nagare_danmaku_scroll_x(C.double(t), C.double(start), C.double(end), C.double(canvasW), C.double(itemW), &out)
	return float64(out), ok != 0
}

func danmakuCanvasRect(viewW, viewH, playResX, playResY float64) (scale, offsetX, offsetY, canvasW, canvasH float64, ok bool) {
	var cs, ox, oy, cw, ch C.double
	r := C.nagare_danmaku_canvas_rect(C.double(viewW), C.double(viewH), C.double(playResX), C.double(playResY), &cs, &ox, &oy, &cw, &ch)
	return float64(cs), float64(ox), float64(oy), float64(cw), float64(ch), r != 0
}

type danmakuFence struct {
	raw C.nagare_danmaku_fence
}

func (f *danmakuFence) accept(gen uint64) bool {
	return C.nagare_danmaku_fence_accept(&f.raw, C.uint64_t(gen)) != 0
}

type danmakuClock struct {
	raw C.nagare_danmaku_clock
}

func newDanmakuClock() *danmakuClock {
	c := &danmakuClock{}
	C.nagare_danmaku_clock_reset(&c.raw)
	return c
}

func (c *danmakuClock) sample(hostSec float64) float64 {
	return float64(C.nagare_danmaku_clock_sample(&c.raw, C.double(hostSec)))
}

func (c *danmakuClock) updateTimePos(mpvSec, hostSec float64) bool {
	return C.nagare_danmaku_clock_update_time_pos(&c.raw, C.double(mpvSec), C.double(hostSec)) != 0
}

func (c *danmakuClock) setPaused(paused bool, hostSec float64) {
	v := C.int(0)
	if paused {
		v = 1
	}
	C.nagare_danmaku_clock_set_paused(&c.raw, v, C.double(hostSec))
}

func (c *danmakuClock) setSeeking(seeking bool, hostSec float64) {
	v := C.int(0)
	if seeking {
		v = 1
	}
	C.nagare_danmaku_clock_set_seeking(&c.raw, v, C.double(hostSec))
}

func (c *danmakuClock) setSpeed(speed, hostSec float64) {
	C.nagare_danmaku_clock_set_speed(&c.raw, C.double(speed), C.double(hostSec))
}

func (c *danmakuClock) onStartFile(hostSec float64) {
	C.nagare_danmaku_clock_on_start_file(&c.raw, C.double(hostSec))
}

type danmakuLRU struct {
	raw   *C.nagare_danmaku_lru
	stats *C.nagare_danmaku_lru_test_stats
}

func newDanmakuLRU(capacity int) *danmakuLRU {
	st := (*C.nagare_danmaku_lru_test_stats)(C.calloc(1, C.size_t(unsafe.Sizeof(C.nagare_danmaku_lru_test_stats{}))))
	raw := C.nagare_danmaku_lru_create(C.size_t(capacity), C.nagare_danmaku_lru_release_fn(C.nagare_danmaku_lru_test_release), unsafe.Pointer(st))
	return &danmakuLRU{raw: raw, stats: st}
}

func (l *danmakuLRU) destroy() {
	if l.raw != nil {
		C.nagare_danmaku_lru_destroy(l.raw)
		l.raw = nil
	}
	if l.stats != nil {
		C.free(unsafe.Pointer(l.stats))
		l.stats = nil
	}
}

func (l *danmakuLRU) clear() {
	C.nagare_danmaku_lru_clear(l.raw)
}

func (l *danmakuLRU) count() int {
	return int(C.nagare_danmaku_lru_count(l.raw))
}

func (l *danmakuLRU) releasedCount() int {
	return int(l.stats.released_count)
}

func (l *danmakuLRU) lastReleased() uintptr {
	return uintptr(l.stats.last_released)
}

func (l *danmakuLRU) put(key string, val uintptr, w, h float64) bool {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	return C.nagare_danmaku_lru_test_put_id(l.raw, ck, C.uintptr_t(val), C.double(w), C.double(h)) != 0
}

func (l *danmakuLRU) get(key string) (val uintptr, w, h float64, ok bool) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	var id C.uintptr_t
	var cw, ch C.double
	hit := C.nagare_danmaku_lru_test_get_id(l.raw, ck, &id, &cw, &ch)
	return uintptr(id), float64(cw), float64(ch), hit != 0
}

func danmakuParseJSONForTest(raw string) (ok bool, count int, visible bool, opacity float64) {
	cj := C.CString(raw)
	defer C.free(unsafe.Pointer(cj))
	var cnt, vis C.int
	var op C.double
	r := C.nagare_danmaku_parse_json_for_test(cj, &cnt, &vis, &op)
	return r != 0, int(cnt), vis != 0, float64(op)
}

func danmakuRasterizeForTest(text, fontName string, fontSize float64, color int, backingScale float64) (ok bool, pixW, pixH int) {
	ct := C.CString(text)
	cf := C.CString(fontName)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cf))
	var pw, ph C.size_t
	r := C.nagare_danmaku_rasterize_for_test(ct, cf, C.double(fontSize), C.int(color), C.double(backingScale), &pw, &ph)
	return r != 0, int(pw), int(ph)
}

func danmakuViewCoordsForTest() (ok bool, topOriginOK bool, contentsFlipped bool) {
	var topOK, flipped C.int
	r := C.nagare_danmaku_view_coords_for_test(&topOK, &flipped)
	return r != 0, topOK != 0, flipped != 0
}

func danmakuViewFullAreaForTest(rawJSON string, t, initW, initH, resizeW, resizeH float64) (ok bool, containerH float64, layerCount int, maxY float64, overlappedMounted int) {
	cj := C.CString(rawJSON)
	defer C.free(unsafe.Pointer(cj))
	var ch, my C.double
	var cnt, ov C.int
	r := C.nagare_danmaku_view_full_area_for_test(cj, C.double(t), C.double(initW), C.double(initH),
		C.double(resizeW), C.double(resizeH), &ch, &cnt, &my, &ov)
	return r != 0, float64(ch), int(cnt), float64(my), int(ov)
}
