package desktop

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVideoModeDelayedTransitionAndIdempotency(t *testing.T) {
	m := videoModeState{hasTopWindow: true}

	// beginSession 保持在网页层，不提前黑屏
	m.begin(1)
	assert.Equal(t, modeWeb, m.mode)
	assert.False(t, m.canEnterVideo(1), "尚未 attachSession 前不得切入画面层")

	// attachSession 后安排 1.5s 兜底，但当前仍在网页层
	shouldQuit, scheduleFallback := m.attach(1)
	assert.False(t, shouldQuit)
	assert.True(t, scheduleFallback)
	assert.Equal(t, modeWeb, m.mode)

	// 首次 attachChild / 1.5s 兜底触发 enterVideo：切到 modeVideo
	entered, pendingFS := m.enterVideo(1)
	assert.True(t, entered)
	assert.Nil(t, pendingFS)
	assert.Equal(t, modeVideo, m.mode)

	// 重复 attachChild（如 enableAsync 回调）或迟到兜底定时器：严格幂等
	entered, pendingFS = m.enterVideo(1)
	assert.False(t, entered)
	assert.Nil(t, pendingFS)
	assert.Equal(t, modeVideo, m.mode)

	// 切集：已在 modeVideo 时新会话保持 modeVideo、不安排兜底，旧会话 end 忽略
	m.begin(2)
	assert.Equal(t, modeVideo, m.mode)
	valid, needShowWeb := m.end(1)
	assert.False(t, valid)
	assert.False(t, needShowWeb)
	assert.Equal(t, modeVideo, m.mode)

	shouldQuit, scheduleFallback = m.attach(2)
	assert.False(t, shouldQuit)
	assert.False(t, scheduleFallback, "换集已在画面层，无需兜底定时器")

	// 正常结束换回网页层
	valid, needShowWeb = m.end(2)
	assert.True(t, valid)
	assert.True(t, needShowWeb)
	assert.Equal(t, modeWeb, m.mode)
}

func TestVideoModeQuitOnAttachAndClosingPreventLayerSwap(t *testing.T) {
	t.Run("起播期间关窗（quitOnAttach）：attach 时立刻停播且不启兜底、禁止切层", func(t *testing.T) {
		m := videoModeState{hasTopWindow: true}
		m.begin(1)
		m.closeRequested()
		assert.True(t, m.quitOnAttach)

		shouldQuit, scheduleFallback := m.attach(1)
		assert.True(t, shouldQuit)
		assert.False(t, scheduleFallback, "quitOnAttach 时绝不能启动 1.5s 兜底定时器")
		assert.True(t, m.closing)

		entered, _ := m.enterVideo(1)
		assert.False(t, entered, "迟到的 attachChild 不得再切到画面层")
		assert.Equal(t, modeWeb, m.mode)

		// 结束时从未进入 modeVideo，不闪切 showWeb
		valid, needShowWeb := m.end(1)
		assert.True(t, valid)
		assert.False(t, needShowWeb)
	})

	t.Run("attach 之后、切层之前关窗（closing）：兜底定时器与 attachChild 均不得切层", func(t *testing.T) {
		m := videoModeState{hasTopWindow: true}
		m.begin(1)
		shouldQuit, scheduleFallback := m.attach(1)
		assert.False(t, shouldQuit)
		assert.True(t, scheduleFallback)

		m.closeRequested()
		assert.True(t, m.closing)

		entered, _ := m.enterVideo(1)
		assert.False(t, entered)
		assert.Equal(t, modeWeb, m.mode)
	})

	t.Run("进程退出（quitting）或无顶层窗口：禁止切层", func(t *testing.T) {
		m := videoModeState{hasTopWindow: true}
		m.begin(1)
		m.attach(1)
		m.beginQuit()
		entered, _ := m.enterVideo(1)
		assert.False(t, entered)

		m2 := videoModeState{hasTopWindow: false}
		m2.begin(1)
		m2.attach(1)
		entered, _ = m2.enterVideo(1)
		assert.False(t, entered)
	})

	t.Run("mpv.Launch 失败（仍在 modeWeb）：endSession 仅清理状态，不闪切 showWeb", func(t *testing.T) {
		m := videoModeState{hasTopWindow: true}
		m.begin(1)
		valid, needShowWeb := m.end(1)
		assert.True(t, valid)
		assert.False(t, needShowWeb)
		assert.Equal(t, modeWeb, m.mode)
	})
}

func TestVideoModePendingFullscreenReconcilesWithWindowSync(t *testing.T) {
	// 复现 B-4 场景 2：IPC 先于 attachChild 连上，mpv 提前报 fullscreen=true。
	// 若直接丢弃，windowSync.mpv["fullscreen"] 已为 true，进入 modeVideo 后会误反写 false。
	m := videoModeState{hasTopWindow: true}
	sync := newWindowSync()
	m.begin(1)
	m.attach(1)

	// 模拟 seedSession：宿主此时非全屏
	host := hostWindow{}
	sync.fromHost(host)

	// 仍在 modeWeb 时 mpv 报 fullscreen=true
	acts, writes := sync.fromMpv("fullscreen", true, host)
	require.Equal(t, []winAction{winEnterFullscreen}, acts)
	assert.Empty(t, writes)
	assert.False(t, m.handleFullscreenAction(true), "modeWeb 下不立即全屏，先暂存意图")

	// attachChild 到达进入 modeVideo：取出暂存全屏意图并落地
	entered, pendingFS := m.enterVideo(1)
	require.True(t, entered)
	require.NotNil(t, pendingFS)
	assert.True(t, *pendingFS)

	// 落地全屏后宿主 hostChanged()：宿主与 mpv 两边均为 true，不往回写错误状态
	host.Fullscreen = true
	assert.Empty(t, sync.fromHost(host))

	// 若切层前 mpv 又发了 fullscreen=false 取消全屏意图，则进入 modeVideo 不应全屏
	m2 := videoModeState{hasTopWindow: true}
	m2.begin(2)
	m2.attach(2)
	assert.False(t, m2.handleFullscreenAction(true))
	assert.False(t, m2.handleFullscreenAction(false))
	entered, pendingFS = m2.enterVideo(2)
	assert.True(t, entered)
	assert.Nil(t, pendingFS)
}

func TestFindChildStepAndPIDGuard(t *testing.T) {
	assert.Equal(t, childFastSearchStep, childSearchStepFor(0))
	assert.Equal(t, childFastSearchStep, childSearchStepFor(1999*time.Millisecond))
	assert.Equal(t, childSearchStep, childSearchStepFor(2*time.Second))
	assert.Equal(t, childSearchStep, childSearchStepFor(5*time.Second))

	assert.False(t, shouldStartFindChildImmediately(0), "pid == 0 严禁提前启动 findChild")
	assert.True(t, shouldStartFindChildImmediately(1234))
}
