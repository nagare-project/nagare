//go:build (darwin && cgo) || windows || linux

package tray

import (
	"context"
	"log"
	"runtime"
	"time"

	"fyne.io/systray"
)

// Run 在菜单栏 / 托盘放一个图标并阻塞，直到 ctx 取消或用户点「退出 nagare」。
// 用户点退出时先调 OnQuit 再返回；ctx 取消（信号 / API 退出）时直接收起图标返回。
//
// macOS .app 里还有第三条退出路径：⌘Q / Dock 退出 / 注销 / 关机。系统那时在等我们
// 答复，所以那条路不走「收起图标让 Run 返回」，而是等收尾完成后答复系统「可以终止」，
// 由系统结束进程（见 dispatch 的 terminateCh 分支与 dock_darwin.m）。
func Run(ctx context.Context, opts Options) {
	if !Available() {
		// Linux 没有会话总线时 systray 会在退出路径上对空连接解引用；
		// 与其赌，不如明确退回无托盘，行为与 --no-tray 一致。
		log.Print("tray: 当前环境没有托盘可用，退出请用界面里的按钮或信号")
		<-ctx.Done()
		return
	}
	onReady := func() {
		setPickDirLoopRunning(true)
		systray.SetTooltip("tomoru v" + opts.Version + " · " + opts.Address)
		applyIcon()
		if leftClickOpens(opts) {
			// Windows 的桌面窗口：左键点托盘图标打开窗口（同多数 Windows 应用），菜单在右键
			systray.SetOnTapped(opts.OnOpen)
		}
		items := buildMenu(opts)
		terminateCh, replyTerminate := platformReady(opts)
		go dispatch(ctx, opts, items, terminateCh, systray.Quit, replyTerminate)
		if opts.OnReady != nil {
			opts.OnReady()
		}
		if opts.Notice != nil {
			// 通知不是关键路径：弹不出来只记日志，不影响托盘本身。
			if err := showNotice(*opts.Notice); err != nil {
				log.Printf("tray: 首次启动提示弹不出来：%v", err)
			}
		}
	}
	onExit := func() {
		setPickDirLoopRunning(false)
	}
	if opts.Loop != nil {
		// 消息循环归调用方（Windows 桌面窗口）：Register 在这个线程上建好托盘的隐藏窗口，Loop 处理它的消息
		systray.Register(onReady, onExit)
		defer setPickDirLoopRunning(false)
		opts.Loop()
		return
	}
	defer setPickDirLoopRunning(false)
	systray.Run(onReady, onExit)
}

// menuChans 是菜单里会产生事件的那几项；不产生事件的（版本、地址）只是显示。
type menuChans struct {
	open, openBrowser, copyAddr, about, quit <-chan struct{}
}

// buildMenu 按固定顺序搭托盘菜单（三平台同一份）：
//
//	nagare v0.3.0            ← 禁用行，只看
//	http://127.0.0.1:8591/   ← 禁用行，只看
//	──────────
//	打开界面                 ← 桌面模式下叫「打开 nagare」，开的是窗口
//	在浏览器中打开           ← 只在桌面模式下有
//	复制登录链接
//	──────────
//	关于 nagare
//	──────────
//	退出 nagare
func buildMenu(opts Options) menuChans {
	systray.AddMenuItem("tomoru v"+opts.Version, "当前版本").Disable()
	systray.AddMenuItem(opts.Address, "界面地址（不含 token）").Disable()
	systray.AddSeparator()
	var m menuChans
	title, tip := openItem(opts.Desktop)
	m.open = systray.AddMenuItem(title, tip).ClickedCh
	if opts.OnOpenBrowser != nil {
		m.openBrowser = systray.AddMenuItem("在浏览器中打开", "在默认浏览器里打开 tomoru 的界面").ClickedCh
	}
	m.copyAddr = systray.AddMenuItem("复制登录链接", "把带登录凭证的界面链接复制到剪贴板，贴到任何浏览器都能打开").ClickedCh
	systray.AddSeparator()
	m.about = systray.AddMenuItem("关于 tomoru", "版本、数据目录、日志位置").ClickedCh
	systray.AddSeparator()
	m.quit = systray.AddMenuItem("退出 tomoru", "停止播放、回写进度并退出").ClickedCh
	return m
}

// leftClickOpens：只在 Windows 的桌面模式下，左键点托盘图标直接打开窗口（macOS 的菜单栏图标照旧左键出菜单）。
func leftClickOpens(opts Options) bool {
	return runtime.GOOS == "windows" && opts.Desktop && opts.OnOpen != nil
}

// openItem 是菜单里「打开」那一项的文字与悬停提示：桌面模式开的是窗口，否则开浏览器。
func openItem(desktop bool) (title, tooltip string) {
	if desktop {
		return "打开 tomoru", "打开 tomoru 的窗口"
	}
	return "打开界面", "在浏览器中打开 tomoru"
}

// dispatch 分发菜单事件。三条退出路径：
//   - quit（托盘菜单「退出 nagare」）：OnQuit → quit（收起图标，Run 返回，主进程收尾后退出）
//   - terminateCh（macOS ⌘Q / Dock / 注销 / 关机）：OnQuit → 等 Done → replyTerminate（系统结束进程）
//   - ctx 取消（信号 / API 退出）：主进程已在收尾，只收图标
//
// quit / replyTerminate 作为参数注入以便单测（真机实现是 systray.Quit 与 Cocoa 的 reply）。
func dispatch(ctx context.Context, opts Options, m menuChans, terminateCh <-chan struct{},
	quit, replyTerminate func()) {
	for {
		select {
		case <-m.open:
			if opts.OnOpen != nil {
				opts.OnOpen()
			}
		case <-m.openBrowser: // 没有这一项时是 nil 通道，永远不会选中
			if opts.OnOpenBrowser != nil {
				opts.OnOpenBrowser()
			}
		case <-m.copyAddr:
			if err := copyToClipboard(opts.URL); err != nil {
				log.Printf("tray: 复制登录链接失败：%v", err)
			}
		case <-m.about:
			if opts.OnAbout != nil {
				opts.OnAbout()
			}
		case <-m.quit:
			setPickDirLoopRunning(false)
			if opts.OnQuit != nil {
				opts.OnQuit()
			}
			quit()
			return
		case <-terminateCh:
			setPickDirLoopRunning(false)
			if opts.OnQuit != nil {
				opts.OnQuit()
			}
			waitTeardown(opts.Done)
			replyTerminate()
			return
		case <-ctx.Done():
			setPickDirLoopRunning(false)
			quit()
			return
		}
	}
}

// waitTeardown 等主进程收尾完成，最多 terminateGrace；超时也放行并记日志。
func waitTeardown(done <-chan struct{}) {
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(terminateGrace):
		log.Printf("tray: 收尾超过 %s 仍未完成，按系统要求先退出", terminateGrace)
	}
}
