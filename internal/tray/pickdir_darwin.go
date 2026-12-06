//go:build darwin && cgo && !ios

package tray

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa
#include <stdlib.h>
#include "pickdir_darwin.h"
*/
import "C"

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

type pickDirReply struct {
	path      string
	cancelled bool
	ok        bool
}

var (
	pickDirSeq         atomic.Uint64
	pickDirMu          sync.Mutex
	pickDirLoopRunning bool
	pickDirWaiters     = map[uint64]chan pickDirReply{}

	// 测试钩子：默认指向真实 cgo 调用，单测可替换以验证状态机与并发取消路径。
	pickDirOpenFn      = cPickDirOpen
	pickDirCancelFn    = cPickDirCancel
	pickDirCancelAllFn = cPickDirCancelAll
)

func cPickDirOpen(token uint64, prompt, initialDir string) {
	cPrompt := C.CString(prompt)
	cInit := C.CString(initialDir)
	C.nagare_pick_dir_open(C.uint64_t(token), cPrompt, cInit)
	C.free(unsafe.Pointer(cPrompt))
	C.free(unsafe.Pointer(cInit))
}

func cPickDirCancel(token uint64) {
	C.nagare_pick_dir_cancel(C.uint64_t(token))
}

func cPickDirCancelAll() {
	C.nagare_pick_dir_cancel_all()
}

// setPickDirLoopRunning 在托盘/Cocoa 主循环启动和退出时更新可用状态。
// 退出时立即唤醒所有在途 waiter（记为已取消以避免退出阶段再回退起 osascript）并关闭残留面板。
func setPickDirLoopRunning(running bool) {
	pickDirMu.Lock()
	wasRunning := pickDirLoopRunning
	pickDirLoopRunning = running
	var pending []chan pickDirReply
	if !running && len(pickDirWaiters) > 0 {
		pending = make([]chan pickDirReply, 0, len(pickDirWaiters))
		for token, ch := range pickDirWaiters {
			pending = append(pending, ch)
			delete(pickDirWaiters, token)
		}
	}
	cancelAll := pickDirCancelAllFn
	pickDirMu.Unlock()

	if !running {
		for _, ch := range pending {
			select {
			case ch <- pickDirReply{cancelled: true, ok: true}:
			default:
			}
		}
		if wasRunning || len(pending) > 0 {
			cancelAll()
		}
	}
}

// PickDir 在 macOS 托盘/桌面主循环就绪时直接经进程内 NSOpenPanel 选文件夹。
// ok=false 表示当前没有活动主循环（如 -no-tray 或单测），调用方应回退到 osascript。
func PickDir(ctx context.Context, prompt, initialDir string) (path string, cancelled bool, ok bool, err error) {
	pickDirMu.Lock()
	if !pickDirLoopRunning {
		pickDirMu.Unlock()
		return "", false, false, nil
	}
	if err := ctx.Err(); err != nil {
		pickDirMu.Unlock()
		return "", false, true, err
	}
	token := pickDirSeq.Add(1)
	ch := make(chan pickDirReply, 1)
	pickDirWaiters[token] = ch
	openFn := pickDirOpenFn
	cancelFn := pickDirCancelFn
	pickDirMu.Unlock()

	openFn(token, prompt, initialDir)

	// 若主循环恰好在入队期间退出，立刻补发一次针对该 token 的取消，避免留下孤立面板。
	pickDirMu.Lock()
	stopped := !pickDirLoopRunning
	if stopped {
		delete(pickDirWaiters, token)
	}
	pickDirMu.Unlock()
	if stopped {
		cancelFn(token)
		return "", true, true, nil
	}

	select {
	case rep := <-ch:
		if !rep.ok {
			return "", false, false, nil
		}
		return rep.path, rep.cancelled, true, nil
	case <-ctx.Done():
		pickDirMu.Lock()
		delete(pickDirWaiters, token)
		pickDirMu.Unlock()
		cancelFn(token)
		return "", false, true, ctx.Err()
	}
}

func completePickDir(token uint64, rawPath string, cancelled, ok bool) {
	rep := pickDirReply{cancelled: cancelled, ok: ok}
	if rep.ok && !rep.cancelled {
		p := rawPath
		for len(p) > 1 && strings.HasSuffix(p, "/") {
			p = p[:len(p)-1]
		}
		rep.path = p
		if p == "" {
			rep.cancelled = true
		}
	}
	pickDirMu.Lock()
	ch := pickDirWaiters[token]
	delete(pickDirWaiters, token)
	pickDirMu.Unlock()
	if ch != nil {
		select {
		case ch <- rep:
		default:
		}
	}
}

//export nagarePickDirDone
func nagarePickDirDone(token C.uint64_t, path *C.char, cancelled C.bool, ok C.bool) {
	var rawPath string
	if bool(ok) && !bool(cancelled) && path != nil {
		rawPath = C.GoString(path)
	}
	completePickDir(uint64(token), rawPath, bool(cancelled), bool(ok))
}
