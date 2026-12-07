package desktop

import "time"

// viewMode 表示桌面窗口当前露出的子层。
type viewMode int

const (
	modeWeb viewMode = iota
	modeVideo
)

const (
	// videoFallbackDelay 是 mpv 子窗口迟迟未出现时，兜底切入画面层的时限。
	videoFallbackDelay = 1500 * time.Millisecond
	// childFastSearchStep / childFastSearchWindow / childSearchStep 是查找 mpv 子窗口的阶梯轮询步长。
	childFastSearchStep   = 20 * time.Millisecond
	childFastSearchWindow = 2 * time.Second
	childSearchStep       = 50 * time.Millisecond
)

// childSearchStepFor 返回查找 mpv 子窗口的当前轮询步长：前 2 秒 20ms，之后 50ms。
func childSearchStepFor(elapsed time.Duration) time.Duration {
	if elapsed < childFastSearchWindow {
		return childFastSearchStep
	}
	return childSearchStep
}

// shouldStartFindChildImmediately 报告已知精确 PID 时是否可跳过 ipcOnce 立即并行查找子窗口。
// pid == 0 时必须等待 ipcOnce（get_property pid），避免在切集时误抓上一个正在退出的 mpv 子窗口。
func shouldStartFindChildImmediately(pid uint32) bool {
	return pid > 0
}

// videoModeState 是延迟切层状态机在界面线程上的纯规则核心（各平台可测）：
//
//   - beginSession 保持网页层（modeWeb），避免 mpv 尚未画首帧就切到黑底画面层；
//     若原本已在播放（换集），保持 modeVideo 不闪回网页；
//   - attachSession 在未触发关窗/退出时安排 1.5s 兜底切层；若起播途中已关窗（quitOnAttach），
//     直接置 closing 并要求立即停播，不启动兜底定时器；
//   - enterVideoMode 统一校验会话号、已挂载、未关窗/未退出、存在顶层窗口且幂等（重复 attachChild 不重切）；
//   - 切层前收到的 mpv 全屏请求暂存在 pendingFullscreen，真正进入 modeVideo 时对账落地，
//     不会因 mode != modeVideo 被静默丢弃或反写回 mpv；
//   - endSession 若会话从未切入 modeVideo（如 mpv.Launch 失败），仅清理状态而不闪切 showWeb。
type videoModeState struct {
	mode              viewMode
	sessionID         uint64
	attachedID        uint64
	closing           bool
	quitOnAttach      bool
	quitting          bool
	hasTopWindow      bool
	pendingFullscreen *bool
}

func (m *videoModeState) begin(id uint64) {
	m.sessionID = id
	m.attachedID = 0
	m.closing = false
	m.quitOnAttach = false
	m.pendingFullscreen = nil
}

// attach 绑定起播成功的会话。返回：
//   - shouldQuit：起播期间已关窗或正在退出，调用方应立刻停播且不得启动兜底定时器；
//   - scheduleFallback：当前仍在 modeWeb，调用方应启动 1.5s 兜底定时器。
func (m *videoModeState) attach(id uint64) (shouldQuit bool, scheduleFallback bool) {
	if m.sessionID != id {
		return false, false
	}
	m.attachedID = id
	if m.quitOnAttach || m.quitting {
		m.quitOnAttach = false
		m.closing = true
		m.pendingFullscreen = nil
		return true, false
	}
	return false, m.mode != modeVideo
}

// closeRequested 记录用户关窗退后台：已挂载会话置 closing，未挂载会话置 quitOnAttach。
func (m *videoModeState) closeRequested() {
	if m.attachedID != 0 {
		m.closing = true
	} else if m.sessionID != 0 {
		m.quitOnAttach = true
	}
	m.pendingFullscreen = nil
}

// beginQuit 记录进程进入退出：彻底阻止后续切入画面层。
func (m *videoModeState) beginQuit() {
	m.quitting = true
	m.closing = true
	m.pendingFullscreen = nil
}

// handleFullscreenAction 在执行 winEnterFullscreen / winExitFullscreen 前判定应立即执行还是暂存。
// 返回 applyNow=true 表示当前处于 modeVideo 可直接落地；false 表示仍在 modeWeb（进入全屏意图已暂存）。
func (m *videoModeState) handleFullscreenAction(enter bool) (applyNow bool) {
	if m.mode == modeVideo {
		return true
	}
	if enter {
		if m.sessionID != 0 && !m.closing && !m.quitOnAttach && !m.quitting {
			v := true
			m.pendingFullscreen = &v
		}
		return false
	}
	m.pendingFullscreen = nil
	return false
}

// canEnterVideo 判定会话 id 此刻是否满足进入画面层的全部前置条件。
func (m *videoModeState) canEnterVideo(id uint64) bool {
	return id != 0 &&
		m.sessionID == id &&
		m.attachedID == id &&
		!m.closing &&
		!m.quitOnAttach &&
		!m.quitting &&
		m.hasTopWindow
}

// enterVideo 尝试为会话 id 切入 modeVideo（幂等）。
// 仅在首次由 modeWeb 跃迁到 modeVideo 时返回 entered=true 及此前暂存的全屏意图。
func (m *videoModeState) enterVideo(id uint64) (entered bool, pendingFS *bool) {
	if !m.canEnterVideo(id) || m.mode == modeVideo {
		return false, nil
	}
	m.mode = modeVideo
	fs := m.pendingFullscreen
	m.pendingFullscreen = nil
	return true, fs
}

// end 结束会话 id。返回 valid=false 表示会话已过期；needShowWeb=true 表示原本在画面层需要换回网页层。
func (m *videoModeState) end(id uint64) (valid bool, needShowWeb bool) {
	if m.sessionID != id {
		return false, false
	}
	needShowWeb = m.mode == modeVideo
	m.sessionID = 0
	m.attachedID = 0
	m.closing = false
	m.quitOnAttach = false
	m.pendingFullscreen = nil
	m.mode = modeWeb
	return true, needShowWeb
}
