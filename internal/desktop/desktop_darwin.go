//go:build darwin && cgo && libmpv

package desktop

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework OpenGL -framework QuartzCore -framework MediaPlayer -lmpv.2
#include <stdlib.h>
#include "desktop_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/nagare-project/nagare/internal/mpv"
)

var (
	promptBusy atomic.Bool
	promptSeq  atomic.Uint64

	// 测试钩子：默认指向真实 cgo 调用，单测可替换以验证并发守卫、裁剪与取消路径。
	promptRunFn    = cPromptRun
	promptCancelFn = cPromptCancel
	promptFocusFn  = cPromptFocus
)

// Available 报告这个构建里有没有桌面窗口：带 libmpv 标签的 macOS cgo 构建恒为真。
// 能不能用还要看有没有 Cocoa 事件循环（托盘），由调用方判断。
func Available() bool { return true }

// SupportsPrompt 报告当前构建是否支持原生文本输入弹窗（完整支持 macOS 原生中文输入法）。
func SupportsPrompt() bool { return true }

// PromptText 在桌面窗口上弹出原生文本输入框，阻塞直到用户确认、取消或 ctx 结束。
// 返回去除首尾空白后的输入文本；用户取消、并发重入或 ctx 取消时返回 "", false。
func PromptText(ctx context.Context, title, placeholder, initial string) (string, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return "", false
	}
	if !promptBusy.CompareAndSwap(false, true) {
		promptFocusFn()
		return "", false
	}
	defer promptBusy.Store(false)

	token := promptSeq.Add(1)
	stopCancel := context.AfterFunc(ctx, func() {
		promptCancelFn(token)
	})
	defer stopCancel()

	text, ok := promptRunFn(token, title, placeholder, initial)
	if !ok || ctx.Err() != nil {
		return "", false
	}
	return strings.TrimSpace(text), true
}

func cPromptRun(token uint64, title, placeholder, initial string) (string, bool) {
	ct := C.CString(title)
	cp := C.CString(placeholder)
	ci := C.CString(initial)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cp))
	defer C.free(unsafe.Pointer(ci))

	var out *C.char
	ok := C.nagare_desktop_prompt_text(C.uint64_t(token), ct, cp, ci, &out)
	if out != nil {
		defer C.free(unsafe.Pointer(out))
	}
	if ok == 0 {
		return "", false
	}
	return C.GoString(out), true
}

func cPromptCancel(token uint64) {
	C.nagare_desktop_prompt_cancel(C.uint64_t(token))
}

func cPromptFocus() {
	C.nagare_desktop_prompt_focus()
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
