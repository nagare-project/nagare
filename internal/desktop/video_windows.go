//go:build windows

package desktop

// 画面层上的一次 mpv 会话：mpv.exe --wid=<画面层> 把自己的窗口挂进来。宿主这边要做的：
//
//   - 找到 mpv 的子窗口（窗口类 "mpv"、属于这个 mpv 进程），重新启用它（mpv 在 --wid 下把它建成 disabled），
//     给它焦点 —— 之后鼠标悬停、光标自动隐藏、按键、滚轮、双击、媒体键都由 mpv 自己处理，Lua 界面照旧；
//   - 另开一条 IPC 连接：告诉 Lua 嵌在宿主里（user-data/nagare/embedded），观察全屏 / 最大化 / 最小化 / 置顶 /
//     标题，落到顶层窗口上（winstate.go）；
//   - 看门狗：mpv 的窗口线程卡住超过几秒就结束 mpv 进程（跨进程父子窗口的输入队列是连着的，它卡住会拖住宿主的输入）；
//   - mpv 退出（q、返回、Esc、播完、崩溃、关窗）→ 换回网页。nagare 的收尾（进度落盘、OnSessionEnd）不经过这里，
//     它跟着 mpv 进程走（internal/player），与命令行下用户关掉 mpv 窗口是同一条路。
//
// user-data/nagare/hidpi 不发：--wid 下 mpv 自己读得到屏幕缩放（GetDpiForMonitor，display-hidpi-scale），
// Lua 优先用 mpv 的（embed.lua）。titlebar-inset 是 0：v1 保留系统的标题栏，左上角没有要让的东西。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nagare-project/nagare/internal/mpv"
)

const (
	// childSearchLimit 是等 mpv 建好子窗口的上限（mpv 在初始化 VO 时才建窗口，慢机器上要一两秒）。
	childSearchLimit = 30 * time.Second
	// hungStrikes：IsHungAppWindow 连续这么多秒为真（它自己要 5 秒没处理消息才算）就结束 mpv。宁可晚一点：
	// mpv 的窗口线程跨线程等我们的窗口时（系统菜单这类模态循环）也会被系统算作「没响应」，误杀等于用户的播放没了。
	hungStrikes  = 10
	watchdogStep = time.Second
	ipcDialLimit = 15 * time.Second
	ipcReplyWait = 5 * time.Second
	ipcOutQueue  = 128
)

// 宿主观察的属性。开关落到窗口上；标题给任务栏与 Alt+Tab；shown / capture 只给测试遥控看。
var (
	windowFlags   = []string{"fullscreen", "window-maximized", "window-minimized", "ontop"}
	observedOther = []string{"media-title", "user-data/nagare/shown", "user-data/nagare/capture", "pause"}
)

type sessionPrep struct {
	ok   bool
	id   uint64
	host uintptr
}

// beginSession（界面线程）：校验窗口与网页层、分配新会话号，保持当前层（首次播放停在网页层，
// 等 mpv 子窗口就绪或兜底超时再切入画面层，避免提前黑屏）。
// 网页层坏了就不在窗口里播（ok 为假，单独开 mpv 窗口）。
func (a *app) beginSession() sessionPrep {
	if a.top == 0 || a.quitting {
		return sessionPrep{}
	}
	a.ensureWeb() // 同步就能看出起不来的（没有配置目录、建不了用户数据目录）在这里就退回
	if a.webFailed != "" {
		return sessionPrep{}
	}
	if prev := a.session; prev != nil {
		prev.stopFallbackTimer()
	}
	a.seq++
	a.sessionID = a.seq
	a.session = nil // 上一个会话（若还在退出）的消息从此对不上号，忽略
	a.quitOnAttach = false
	a.layer.hasTopWindow = true
	a.layer.mode = a.mode
	a.layer.begin(a.seq)
	a.bringToFront()
	// 最小化/隐藏起播时 bringToFront 会还原窗口，显式排版一次确保隐藏的 videoHost 具备非零最新客户区尺寸。
	a.layout()
	return sessionPrep{ok: true, id: a.seq, host: a.videoHost}
}

// attachSession（界面线程）：起播成功，记下这个会话。起播期间用户已经关了窗口（closeToBackground 那时还没有会话
// 可停）就马上停掉它、不启动兜底定时器；否则安排 1.5s 兜底切层。
func (a *app) attachSession(s *videoSession) {
	if a.sessionID != s.id {
		return
	}
	a.session = s
	a.layer.hasTopWindow = a.top != 0
	a.layer.quitting = a.quitting
	a.layer.quitOnAttach = a.quitOnAttach
	shouldQuit, scheduleFallback := a.layer.attach(s.id)
	if shouldQuit {
		a.quitOnAttach = false
		s.closing.Store(true)
		s.stopFallbackTimer()
		log.Print("desktop: 起播时窗口已经关了：停止播放")
		s.quit()
		return
	}
	if scheduleFallback {
		s.startFallbackTimer(videoFallbackDelay, func() {
			a.q.post(func() { a.enterVideoMode(s) })
		})
	}
}

// enterVideoMode（界面线程）：单一状态跃迁入口，将当前活跃会话切入画面层（幂等）。
// 关窗、退后台、进程退出或过期会话一律拦截；切层前暂存的 mpv 全屏意图在切层后统一对账落地。
func (a *app) enterVideoMode(s *videoSession) {
	if s == nil || a.sessionID != s.id || a.session != s || a.quitting || a.quitOnAttach || s.closing.Load() || a.top == 0 {
		return
	}
	a.layer.hasTopWindow = true
	a.layer.quitting = a.quitting
	a.layer.quitOnAttach = a.quitOnAttach
	a.layer.closing = s.closing.Load()
	entered, pendingFS := a.layer.enterVideo(s.id)
	if !entered {
		return
	}
	s.stopFallbackTimer()
	a.showVideo()
	if pendingFS != nil && *pendingFS {
		a.setFullscreen(true)
	} else if s.sync != nil {
		a.settleChild(s)
	}
}

// dropOrphanSession（界面线程）：Launch 等界面线程超时、改用单独的 mpv 窗口之后，把做了一半的会话收掉。
func (a *app) dropOrphanSession() {
	if a.sessionID != 0 && a.session == nil {
		a.endSession(a.sessionID)
	}
}

// endSession（界面线程）：会话结束（或起播失败），停止兜底定时器并按需换回网页。
// 若起播失败时仍停在 modeWeb，则仅清理会话状态，不闪切 showWeb。
func (a *app) endSession(id uint64) {
	if a.sessionID != id {
		return // 过期的：早被新的会话顶掉了
	}
	if s := a.session; s != nil {
		s.stopFallbackTimer()
	}
	_, needShowWeb := a.layer.end(id)
	a.sessionID = 0
	a.session = nil
	a.quitOnAttach = false
	if a.top == 0 {
		return
	}
	if needShowWeb {
		a.showWeb()
		return
	}
	if a.topmost {
		a.setTopmost(false)
	}
	setWindowText(a.top, windowTitle)
}

// seedSession（界面线程）：连上 IPC 之后先把宿主的状态写给 mpv、再开始观察 —— 观察报回来的初值与宿主一致，
// 不会反过来改窗口（比如换集时窗口正全屏）。
func (a *app) seedSession(s *videoSession) {
	c := s.ipc.Load()
	if a.sessionID != s.id || c == nil {
		return
	}
	s.sync = newWindowSync()
	c.send("set_property", "user-data/nagare/embedded", "yes")
	c.send("set_property", "user-data/nagare/titlebar-inset", 0)
	s.write(s.sync.fromHost(a.hostState()))
	id := 1
	for _, name := range append(append([]string{}, windowFlags...), observedOther...) {
		c.send("observe_property", id, name)
		id++
	}
	a.settleChild(s) // 子窗口建好、第一次显示时的 WM_SIZE 可能比这里写的晚到（窗口本来就最大化着时会被盖掉）
}

// attachChild（界面线程）：mpv 的子窗口找到了。首次接管时由 enterVideoMode 切入画面层。
func (a *app) attachChild(s *videoSession) {
	if a.sessionID != s.id || a.session != s {
		return
	}
	a.enterVideoMode(s)
	a.layout()
	if s.sync != nil {
		a.settleChild(s) // 见 seedSession（还没连上 IPC 时由 seedSession 安排）
	}
	if a.mode == modeVideo {
		a.focusVideo()
	}
}

// onProperty（界面线程）：mpv 报来一次属性变化。
func (a *app) onProperty(s *videoSession, name string, data json.RawMessage) {
	s.remember(name, data)
	if a.sessionID != s.id || s.sync == nil {
		return
	}
	if name == "media-title" {
		var t string
		if json.Unmarshal(data, &t) == nil && t != "" {
			setWindowText(a.top, t) // 任务栏与 Alt+Tab 显示这一集
		}
		return
	}
	var v bool
	if json.Unmarshal(data, &v) != nil {
		return
	}
	host := a.hostState()
	acts, writes := s.sync.fromMpv(name, v, host)
	if testHooks.trace != nil {
		traceWin("mpv 报 %s=%v（宿主 %+v）→ 动作 %v、写回 %v", name, v, host, acts, writes)
	}
	s.write(writes)
	a.apply(acts)
	if len(writes) > 0 {
		a.settleChild(s) // 刚写过去的值同样可能与紧跟着的请求合并掉（winstate.go 开头）
	}
}

// ───────────────────────── 会话 ─────────────────────────

type videoSession struct {
	id     uint64
	player *mpv.Player
	host   uintptr

	ipc     atomic.Pointer[hostIPC] // run 里连上之后写一次
	ipcOnce chan struct{}           // 连上（或连不上）之后关闭
	pid     atomic.Uint32
	child   atomic.Uintptr
	enabled atomic.Bool
	// enabling：正有一个 goroutine 在等 EnableWindow 回来（见 enableAsync），同一时间只放一个
	enabling atomic.Bool
	killed   atomic.Bool
	closing  atomic.Bool // 关窗/退出标记：置位后禁止该会话切入 modeVideo

	timerMu       sync.Mutex
	fallbackTimer *time.Timer

	sync *windowSync    // 界面线程
	rec  reconcileState // 界面线程（winsync_windows.go）

	mu    sync.Mutex
	props map[string]json.RawMessage // 最近一次的属性值（给测试遥控看）
}

func newVideoSession(id uint64, p *mpv.Player, host uintptr) *videoSession {
	s := &videoSession{id: id, player: p, host: host, ipcOnce: make(chan struct{}), props: map[string]json.RawMessage{}}
	if p != nil {
		if pid := p.PID(); pid > 0 {
			s.pid.Store(uint32(pid))
		}
	}
	return s
}

func (s *videoSession) startFallbackTimer(d time.Duration, fn func()) {
	s.timerMu.Lock()
	if s.fallbackTimer != nil {
		s.fallbackTimer.Stop()
	}
	s.fallbackTimer = time.AfterFunc(d, fn)
	s.timerMu.Unlock()
}

func (s *videoSession) stopFallbackTimer() {
	s.timerMu.Lock()
	t := s.fallbackTimer
	s.fallbackTimer = nil
	s.timerMu.Unlock()
	if t != nil {
		t.Stop()
	}
}

// run：连 IPC、找子窗口、看门狗，等 mpv 退出后通知界面换回网页。
// 已知精确 PID 时立即并行启动 findChild（并跳过 get_property pid）；
// PID 为 0（如 attach 模式）时必须等 ipcOnce（查完 pid）后再找，避免误抓旧 mpv 子窗口。
func (s *videoSession) run() {
	hasPID := shouldStartFindChildImmediately(s.pid.Load())
	if hasPID {
		go s.findChild(false)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ipcDialLimit)
	go func() { // mpv 一起来就死了：不用等满 ipcDialLimit 才换回网页
		select {
		case <-s.player.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	conn, err := mpv.DialEndpoint(ctx, s.player.Endpoint())
	cancel()
	if err != nil {
		log.Printf("desktop: 连不上 mpv 的 IPC（全屏、置顶跟不上窗口，播放不受影响）：%v", err)
	} else {
		c := newHostIPC(conn, func(name string, data json.RawMessage) {
			ui.q.post(func() { ui.onProperty(s, name, data) })
		})
		s.ipc.Store(c)
		if !hasPID {
			if raw, err := c.request(ipcReplyWait, "get_property", "pid"); err == nil {
				var pid uint32
				if json.Unmarshal(raw, &pid) == nil && pid > 0 {
					s.pid.Store(pid)
				}
			}
		}
		ui.q.post(func() { ui.seedSession(s) })
	}
	close(s.ipcOnce)
	if !hasPID {
		go s.findChild(true)
	}
	go s.watchdog()
	<-s.player.Done()
	if c := s.ipc.Load(); c != nil {
		c.close()
	}
	ui.q.post(func() { ui.endSession(s.id) })
}

// write 把要写回 mpv 的开关发过去（IPC 没连上就算了）。
func (s *videoSession) write(ws []mpvWrite) {
	c := s.ipc.Load()
	if c == nil {
		return
	}
	for _, w := range ws {
		c.send("set_property", w.Name, w.Value)
	}
}

// quit 结束这次播放（关窗口时）。IPC 没连上就走 internal/player 那条连接（会等回复，放到后台）。
func (s *videoSession) quit() {
	if c := s.ipc.Load(); c != nil && c.send("quit") {
		return
	}
	if s.player == nil {
		return
	}
	go func() {
		if _, err := s.player.Command("quit"); err != nil {
			log.Printf("desktop: 让 mpv 退出失败：%v", err)
		}
	}()
}

func (s *videoSession) remember(name string, data json.RawMessage) {
	s.mu.Lock()
	s.props[name] = data
	s.mu.Unlock()
}

func (s *videoSession) snapshot() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]json.RawMessage, len(s.props))
	for k, v := range s.props {
		out[k] = v
	}
	return out
}

// findChild 等 mpv 建好子窗口：窗口类 "mpv"（w32_common.c 的 MPV_WINDOW_CLASS_NAME）、属于这个 mpv 进程
// （换集换片时画面层下面可能还挂着上一个正在退出的 mpv 的窗口）。找到就重新启用它 —— 在这个 goroutine 上做：
// EnableWindow 要等 mpv 的窗口线程处理 WM_ENABLE，不能让界面线程等。
func (s *videoSession) findChild(waitIPC bool) {
	if waitIPC {
		<-s.ipcOnce
	}
	started := time.Now()
	deadline := started.Add(childSearchLimit)
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for time.Now().Before(deadline) {
		select {
		case <-s.player.Done():
			return
		default:
		}
		if s.adoptChild() {
			return
		}
		step := childSearchStepFor(time.Since(started))
		if timer == nil {
			timer = time.NewTimer(step)
		} else {
			timer.Reset(step)
		}
		select {
		case <-s.player.Done():
			return
		case <-timer.C:
		}
	}
	log.Printf("desktop: %s 内没等到 mpv 的窗口（画面可能不在 nagare 的窗口里）", childSearchLimit)
}

// adoptChild 找 mpv 此刻的子窗口并接上（还没有返回假）。会被调不止一次：mpv 每试一种 GPU 上下文就重建一次窗口
// （d3d11 起不来退到 OpenGL，vo_w32_init 每次都新建一个、而且是 disabled 的），只认第一个的话，真正在画画面的那个
// 一直收不到输入、看门狗盯着的也是死句柄（见 childStale）。
func (s *videoSession) adoptChild() bool {
	h := s.scanChildren(utf16Ptr("mpv"))
	if h == 0 {
		return false
	}
	changed := s.child.Swap(h) != h
	if !ipcInput && !boolCall(pIsWindowEnabled, h) {
		s.enableAsync(h)
	}
	s.enabled.Store(boolCall(pIsWindowEnabled, h))
	if changed {
		ui.q.post(func() { ui.attachChild(s) })
	}
	return true
}

// enableAsync 重新启用 mpv 的子窗口。EnableWindow 是一次跨进程的 SendMessage（WM_ENABLE），mpv 的窗口线程卡住时
// 它就一直不回来 —— 放在一个短命的 goroutine 里，同一时间只有一个（enabling），调它的看门狗照常每秒走一圈、
// 照样走到 IsHungAppWindow 那一步（卡住的 mpv 由看门狗结束，这个 goroutine 随之返回）。启用之后再接一次：
// 焦点给 disabled 的窗口给不上。
func (s *videoSession) enableAsync(h uintptr) {
	if !s.enabling.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.enabling.Store(false)
		pEnableWindow.Call(h, 1)
		if s.child.Load() == h {
			s.enabled.Store(boolCall(pIsWindowEnabled, h))
		}
		ui.q.post(func() { ui.attachChild(s) })
	}()
}

// childStale：接上的子窗口已经没了（mpv 重建了窗口），或者（重新启用的模式下）又是 disabled 的了。
func (s *videoSession) childStale() bool {
	h := s.child.Load()
	return h == 0 || !boolCall(pIsWindow, h) || (!ipcInput && !boolCall(pIsWindowEnabled, h))
}

// scanChildren 是画面层下面属于这个 mpv 的「mpv」类窗口里最上面（最新建）的那个。
func (s *videoSession) scanChildren(class *uint16) uintptr {
	pid := s.pid.Load()
	var after uintptr
	for {
		h, _, _ := pFindWindowExW.Call(s.host, after, uintptr(unsafe.Pointer(class)), 0)
		if h == 0 {
			return 0
		}
		if pid == 0 || windowPID(h) == pid {
			return h
		}
		after = h
	}
}

// watchdog：mpv 的窗口线程卡住（IsHungAppWindow 连续 hungStrikes 秒为真）就结束 mpv 进程。之后 internal/player
// 照常看到 mpv 退出（异常），最后的进度已经在它手上；画面层换回网页。
func (s *videoSession) watchdog() {
	t := time.NewTicker(watchdogStep)
	defer t.Stop()
	strikes := 0
	for {
		select {
		case <-s.player.Done():
			return
		case <-t.C:
		}
		if s.childStale() {
			s.adoptChild() // mpv 重建过窗口：接上新的那个、重新启用，别盯着死句柄
			if !s.enabling.Load() {
				strikes = 0
				continue
			}
			// 还在等 mpv 处理 WM_ENABLE：照样看它是不是卡住了（卡住的 mpv 正是这个等待回不来的原因）
		}
		child := s.child.Load()
		if !boolCall(pIsHungAppWindow, child) {
			strikes = 0
			continue
		}
		strikes++
		if strikes < hungStrikes {
			continue
		}
		log.Printf("desktop: mpv 的窗口超过 %d 秒没响应，结束 mpv 进程", 5+hungStrikes)
		if err := killProcess(windowPID(child)); err != nil {
			log.Printf("desktop: 结束 mpv 失败：%v", err)
		} else {
			s.killed.Store(true)
		}
		return
	}
}

func killProcess(pid uint32) error {
	if pid == 0 {
		return errors.New("不知道 mpv 的进程号")
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

// ───────────────────────── 宿主自己的 IPC 连接 ─────────────────────────

// hostIPC 是宿主自己的一条 mpv IPC 连接（mpv 的命名管道允许多个客户端；internal/player 那条不动）。写走一个
// 有界队列、由后台 goroutine 发：界面线程只往队列里放，mpv 卡住时不会把界面线程拖住（满了就丢并记日志）。
type hostIPC struct {
	conn    net.Conn
	out     chan []byte
	onEvent func(name string, data json.RawMessage)

	mu      sync.Mutex
	nextID  int64
	pending map[int64]ipcPending
	closed  bool
	done    chan struct{}
}

type ipcPending struct {
	name  string
	reply chan ipcReply // nil：不等回复，出错只记日志
}

type ipcReply struct {
	data json.RawMessage
	err  error
}

func newHostIPC(conn net.Conn, onEvent func(string, json.RawMessage)) *hostIPC {
	c := &hostIPC{conn: conn, out: make(chan []byte, ipcOutQueue), onEvent: onEvent,
		pending: map[int64]ipcPending{}, done: make(chan struct{})}
	go c.writeLoop()
	go c.readLoop()
	return c
}

// send 发一条命令、不等回复（失败只记日志，不记参数：里面可能有地址）。队列满或已关返回假。
func (c *hostIPC) send(cmd ...any) bool {
	_, ok := c.enqueue(nil, cmd)
	return ok
}

// request 发一条命令并等回复，最多 timeout。
func (c *hostIPC) request(timeout time.Duration, cmd ...any) (json.RawMessage, error) {
	reply := make(chan ipcReply, 1)
	id, ok := c.enqueue(reply, cmd)
	if !ok {
		return nil, errors.New("IPC 连接已经断开或太忙")
	}
	select {
	case r := <-reply:
		return r.data, r.err
	case <-time.After(timeout):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("mpv 在 %s 内没有回复", timeout)
	case <-c.done:
		return nil, errors.New("IPC 连接断开了")
	}
}

func (c *hostIPC) enqueue(reply chan ipcReply, cmd []any) (int64, bool) {
	name := fmt.Sprint(cmd[0])
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, false
	}
	c.nextID++
	id := c.nextID
	b, err := json.Marshal(map[string]any{"command": cmd, "request_id": id})
	if err != nil {
		c.mu.Unlock()
		log.Printf("desktop: 发给 mpv 的 %s 编不成 JSON：%v", name, err)
		return 0, false
	}
	c.pending[id] = ipcPending{name: name, reply: reply}
	select {
	case c.out <- append(b, '\n'):
		c.mu.Unlock()
		return id, true
	default:
		delete(c.pending, id)
		c.mu.Unlock()
		log.Printf("desktop: 发给 mpv 的命令排满了，丢掉 %s", name)
		return 0, false
	}
}

func (c *hostIPC) writeLoop() {
	for {
		select {
		case b := <-c.out:
			if _, err := c.conn.Write(b); err != nil {
				c.close()
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *hostIPC) readLoop() {
	defer c.close()
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	defer func() {
		if err := sc.Err(); err != nil {
			log.Printf("desktop: mpv 的 IPC 读不下去了（全屏、置顶不再跟着窗口）：%v", err)
		}
	}()
	for sc.Scan() {
		var m struct {
			Event     string          `json:"event"`
			Name      string          `json:"name"`
			Data      json.RawMessage `json:"data"`
			RequestID *int64          `json:"request_id"`
			Error     string          `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Event == "property-change":
			c.onEvent(m.Name, m.Data)
		case m.Event == "" && m.RequestID != nil:
			c.deliver(*m.RequestID, m.Data, m.Error)
		}
	}
}

func (c *hostIPC) deliver(id int64, data json.RawMessage, status string) {
	c.mu.Lock()
	p, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		return
	}
	var err error
	if status != "success" {
		err = fmt.Errorf("mpv 没接受 %s：%s", p.name, status)
	}
	if p.reply != nil {
		p.reply <- ipcReply{data: data, err: err}
		return
	}
	if err != nil {
		log.Printf("desktop: %v", err)
	}
}

func (c *hostIPC) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.done)
	c.mu.Unlock()
	_ = c.conn.Close()
}
