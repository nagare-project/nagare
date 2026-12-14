//go:build darwin && cgo && libmpv

// window_darwin.m 与 video_darwin.m 之间共用的东西。下面的全局量只在主线程读写。
#ifndef NAGARE_DESKTOP_INTERNAL_DARWIN_H
#define NAGARE_DESKTOP_INTERNAL_DARWIN_H

#import <Cocoa/Cocoa.h>
#include <mpv/client.h>
#include <mpv/render.h>
#include <mpv/render_gl.h>

extern mpv_handle *gMpv;           // 当前会话的 mpv 句柄；没有会话时为 NULL
extern NSWindow *gWin;
extern NSView *gVideo;              // 画面层（MPVView）
extern NSView *gDanmaku;            // 原生高帧率弹幕叠层（NagareDanmakuView，位于 gVideo 之上、Spotlight 之下）
extern BOOL gPlaying;               // 窗口正显示画面层
extern BOOL gCapture;               // Lua 说：光标下是界面上能点的东西，这一下按下归界面
extern BOOL gSpotlightActive;       // Spotlight 选番浮层正盖在画面上（暂停自动藏光标与底栏鼠标追踪）

// 写进 nagare 的日志（不得含 token 与媒体地址）。
void nagareLog(NSString *format, ...) NS_FORMAT_FUNCTION(1, 2);
// 在主线程执行 block：已在主线程就直接执行，否则排进主 run loop 的常用模式与模态模式
// （⌘Q 的 NSTerminateLater 期间主线程跑在 NSModalPanelRunLoopMode，普通的 dispatch_async 不一定被服务）。
void nagareOnMain(dispatch_block_t block);
// 发一条 mpv 命令（异步：主线程也是渲染线程，只能用 *_async）。
void nagareCommand(NSArray<NSString *> *args);

// ── video_darwin.m ──
// 画面层：CAOpenGLLayer 渲染 + 把鼠标键盘转成 mpv 的 mouse / keydown / keyup / keypress 命令。
NSView *nagareMakeVideoView(NSRect frame);
// 测试构建：0 只用硬件 OpenGL（正式构建恒为 0）、1 没有就退到软件渲染器、2 只用软件渲染器。
extern int gTestSoftwareGL;
// 渲染用的是不是软件渲染器（只在 gTestSoftwareGL 非 0 时可能为真；会先把 GL 建好）。
BOOL nagareUsesSoftwareGL(void);
// 给 h 建 OpenGL 渲染上下文；失败返回 NO 并写 *err。
BOOL nagareCreateRenderContext(mpv_handle *h, NSString **err);
// 释放渲染上下文（必须在 mpv_destroy 之前）。没有就什么都不做。
void nagareFreeRenderContext(void);
// 换到 / 离开画面层时复位输入状态（按下的键、拖窗、光标隐藏）。
void nagareVideoReset(void);

// ── media_darwin.m ──
// 媒体键（MPRemoteCommandCenter）：会话开始时注册，结束时撤掉；标题与暂停状态给「正在播放」。
void nagareMediaKeysStart(void);
void nagareMediaKeysUpdate(NSString *title, BOOL paused);
void nagareMediaKeysStop(void);

// ── nav_darwin.m ──
// 网页层的导航怎么处理：放行、在这个窗口里开（target=_blank 指向我们自己）、交给默认浏览器、拦下。
// newWindow：target=_blank / window.open；subframe：内嵌框架里的导航。
typedef NS_ENUM(int, NagareNav) { NagareNavAllow = 0, NagareNavLoadHere = 1, NagareNavExternal = 2, NagareNavCancel = 3 };
NagareNav nagareNavDecision(NSURL *u, BOOL newWindow, BOOL subframe, NSString *origin);

// ── window_darwin.m ──
// 把当前的屏幕缩放发给界面（user-data/nagare/hidpi）；换屏、改缩放时调。
void nagarePublishHidpi(void);
// 把主窗口提到前面（只在主线程调）。
void nagareBringToFront(void);
// 把焦点放回当前可见层（播放时为画面层，否则为网页层；只在主线程调）。
void nagareRestoreFocus(void);

// ── spotlight_darwin.m ──
// 切离播放层或会话结束时强制收起正在显示的 Spotlight 卡片（只在主线程调）。
void nagareSpotlightDismissActive(void);

// ── danmaku_darwin.m ──
// 创建原生弹幕叠层视图（wantsLayer=YES, isFlipped=YES, hitTest 返回 nil；只在主线程调）。
NSView *nagareMakeDanmakuView(NSRect frame);
// 播放会话生命周期同步（只在主线程调）。
void nagareDanmakuSessionStarted(void);
void nagareDanmakuOnStartFile(void);
void nagareDanmakuVideoShown(void);
void nagareDanmakuResetSession(void);
// mpv 播放时钟与状态同步（由 window_darwin.m 的 handleProperty 转发，只在主线程调）。
void nagareDanmakuUpdateTimePos(double seconds);
void nagareDanmakuUpdatePaused(BOOL paused);
void nagareDanmakuUpdateSpeed(double speed);
void nagareDanmakuUpdateSeeking(BOOL seeking);
void nagareDanmakuUpdatePausedForCache(BOOL pausedForCache);
// 窗口屏幕、缩放比与遮挡状态变更通知（只在主线程调）。
void nagareDanmakuScreenChanged(void);
void nagareDanmakuBackingPropertiesChanged(void);
void nagareDanmakuOcclusionChanged(void);

#endif
