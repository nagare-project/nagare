//go:build windows

package desktop

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 真 Windows 上的窗口（不建 WebView2、不起 mpv）：两层切换、全屏进出、mpv 的请求落到窗口上、关窗口只是藏起来。

// 起播先停在网页层并给隐藏的 videoHost 排好非零尺寸，子窗口接管后切到画面层；
// 会话结束换回网页层；过期会话（被新的顶掉的）结束时什么都不动。
func TestWindowSwapsLayersPerSession(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	var first, second sessionPrep
	l.onUI(t, func() { first = a.beginSession() })
	require.True(t, first.ok)
	assert.Equal(t, a.videoHost, first.host)
	l.onUI(t, func() {
		assert.Equal(t, modeWeb, a.mode, "beginSession 应停在网页层，等待子窗口就绪再切层")
		assert.True(t, boolCall(pIsWindowVisible, a.top), "起播把窗口显示出来")
		assert.True(t, boolCall(pIsWindowVisible, a.webHost), "子窗口就绪前网页层保持可见")
		assert.False(t, boolCall(pIsWindowVisible, a.videoHost), "子窗口就绪前画面层保持隐藏")
		vr := clientRect(a.videoHost)
		assert.Greater(t, vr.width(), int32(0), "隐藏的 videoHost 必须具备非零宽度")
		assert.Greater(t, vr.height(), int32(0), "隐藏的 videoHost 必须具备非零高度")

		s1 := newVideoSession(first.id, nil, first.host)
		a.attachSession(s1)
		a.attachChild(s1)
		assert.Equal(t, modeVideo, a.mode)
		assert.True(t, boolCall(pIsWindowVisible, a.videoHost), "画面层要露出来")
		assert.False(t, boolCall(pIsWindowVisible, a.webHost), "网页层要藏起来")

		second = a.beginSession() // 换片：新会话顶掉旧的
		a.endSession(first.id)    // 旧 mpv 迟到的退出
		assert.Equal(t, modeVideo, a.mode, "过期会话结束不能把新会话换回网页")
		a.endSession(second.id)
		assert.Equal(t, modeWeb, a.mode)
		assert.True(t, boolCall(pIsWindowVisible, a.webHost))
		assert.False(t, boolCall(pIsWindowVisible, a.videoHost))
	})
}

// 无边框全屏：铺满显示器、去掉标题栏；退出时样式与位置原样还回去。网页层时不响应 mpv 的全屏请求。
func TestWindowFullscreenRoundTrip(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	l.onUI(t, func() {
		prep := a.beginSession()
		s := newVideoSession(prep.id, nil, prep.host)
		a.attachSession(s)
		a.enterVideoMode(s)
		before := windowRect(a.top)
		style, _, _ := pGetWindowLongPtrW.Call(a.top, gwlStyle)
		a.apply([]winAction{winEnterFullscreen})
		assert.True(t, a.hostState().Fullscreen)
		fsStyle, _, _ := pGetWindowLongPtrW.Call(a.top, gwlStyle)
		assert.NotZero(t, fsStyle&wsPopup, "全屏时是弹出式窗口")
		assert.Zero(t, fsStyle&0x00C00000, "全屏时没有标题栏（WS_CAPTION）")
		a.apply([]winAction{winExitFullscreen})
		assert.False(t, a.hostState().Fullscreen)
		after, _, _ := pGetWindowLongPtrW.Call(a.top, gwlStyle)
		assert.Equal(t, style, after)
		assert.Equal(t, before, windowRect(a.top))

		a.endSession(a.sessionID)
		a.apply([]winAction{winEnterFullscreen})
		assert.False(t, a.hostState().Fullscreen, "网页层时 mpv 的全屏请求不算数")
	})
}

// mpv 的最大化、置顶请求落到窗口上；换回网页时置顶解除（只管播放的时候）。
func TestWindowAppliesMpvRequests(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	l.onUI(t, func() {
		prep := a.beginSession()
		a.apply([]winAction{winMaximize})
		assert.True(t, a.hostState().Maximized)
		a.apply([]winAction{winTopmostOn})
		ex, _, _ := pGetWindowLongPtrW.Call(a.top, ^uintptr(19)) // GWL_EXSTYLE = -20
		assert.NotZero(t, ex&0x8, "WS_EX_TOPMOST")
		a.endSession(prep.id)
		ex, _, _ = pGetWindowLongPtrW.Call(a.top, ^uintptr(19))
		assert.Zero(t, ex&0x8, "回到网页解除置顶")
	})
}

// 关窗口（WM_CLOSE：标题栏的 ×、Alt+F4）只是藏起来，窗口还在；nagare 照旧在后台。
func TestWindowCloseHidesInsteadOfDestroying(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	dir := t.TempDir()
	a.opts.DataDir = dir
	l.onUI(t, func() { a.bringToFront() })
	l.onUI(t, func() { topProc(a.top, wmClose, 0, 0) })
	l.onUI(t, func() {
		assert.True(t, boolCall(pIsWindow, a.top), "窗口不能被销毁")
		assert.False(t, boolCall(pIsWindowVisible, a.top))
	})
	_, err := os.Stat(dir + `\` + placementFile)
	assert.NoError(t, err, "关窗口时记下位置")
}

// 记下的位置下次放回去；位置不在任何显示器上就不用。
func TestWindowPlacementRoundTrip(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	a.opts.DataDir = t.TempDir()
	var saved rect
	l.onUI(t, func() {
		a.bringToFront()
		pSetWindowPos.Call(a.top, 0, 100, 120, 900, 600, swpNoZOrder|swpNoActivate)
		a.savePlacement()
		saved = windowRect(a.top)
		p, ok := a.loadPlacement()
		assert.True(t, ok)
		assert.Equal(t, saved.width(), p.Right-p.Left)
	})
	require.NoError(t, os.WriteFile(a.placementPath(), []byte(`{"Left":-90000,"Top":-90000,"Right":-89000,"Bottom":-89400}`), 0o600))
	l.onUI(t, func() {
		_, ok := a.loadPlacement()
		assert.False(t, ok, "不在任何显示器上的位置不用")
	})
}

// 播放时单按 Alt 不进「菜单模式」（会吃掉下一下按键，mpv 的窗口线程还会卡在跨线程的 SendMessage 里）；
// 网页层时、Alt+空格（系统菜单）照常交给系统。
func TestAltAloneIsSwallowedDuringPlayback(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	l.onUI(t, func() {
		prep := a.beginSession()
		_, handled := a.sysCommand(a.top, scKeyMenu, 0)
		assert.False(t, handled, "尚未切入画面层（modeWeb）时不吞单按 Alt")
		s := newVideoSession(prep.id, nil, prep.host)
		a.attachSession(s)
		a.enterVideoMode(s)
		_, handled = a.sysCommand(a.top, scKeyMenu, 0)
		assert.True(t, handled, "播放时单按 Alt")
		_, handled = a.sysCommand(a.top, scKeyMenu, uintptr(' '))
		assert.False(t, handled, "Alt+空格照常弹系统菜单（同线程发来的不用推迟）")
		a.endSession(prep.id)
		_, handled = a.sysCommand(a.top, scKeyMenu, 0)
		assert.False(t, handled, "网页层时照常")
		_, handled = a.sysCommand(a.top, scMinimize, 0)
		assert.False(t, handled, "别的系统命令不管")
	})
}

// 延迟切层边界：quitOnAttach / closing 禁止切层；切层前收到的全屏请求在 enterVideoMode 时落地。
func TestWindowDelayedVideoModeBoundaries(t *testing.T) {
	l := startLoop(t, true)
	a := l.a
	l.onUI(t, func() {
		// 1. 起播期间关窗（quitOnAttach）：attachSession 置 closing 且不启兜底，迟到的 enterVideoMode 拦截
		prep := a.beginSession()
		a.closeToBackground()
		assert.True(t, a.quitOnAttach)
		s1 := newVideoSession(prep.id, nil, prep.host)
		a.attachSession(s1)
		assert.True(t, s1.closing.Load())
		s1.timerMu.Lock()
		assert.Nil(t, s1.fallbackTimer, "quitOnAttach 绝不能启动兜底定时器")
		s1.timerMu.Unlock()
		a.enterVideoMode(s1)
		assert.Equal(t, modeWeb, a.mode)
		a.endSession(prep.id)

		// 2. 切层前收到全屏请求：modeWeb 下暂存，enterVideoMode 时落地全屏
		prep2 := a.beginSession()
		s2 := newVideoSession(prep2.id, nil, prep2.host)
		a.attachSession(s2)
		a.apply([]winAction{winEnterFullscreen})
		assert.False(t, a.hostState().Fullscreen, "modeWeb 期间不立即全屏")
		a.enterVideoMode(s2)
		assert.Equal(t, modeVideo, a.mode)
		assert.True(t, a.hostState().Fullscreen, "切入 modeVideo 后暂存全屏意图应落地")
		a.endSession(prep2.id)
		assert.False(t, a.hostState().Fullscreen)
	})
}
