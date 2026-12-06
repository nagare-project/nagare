#ifndef NAGARE_TRAY_PICKDIR_DARWIN_H
#define NAGARE_TRAY_PICKDIR_DARWIN_H

#include <stdbool.h>
#include <stdint.h>

// Go 侧回调（pickdir_darwin.go 用 //export 提供）。
// ok=false 表示主线程 Cocoa 事件循环未运行，由调用方回退到 osascript。
extern void nagarePickDirDone(uint64_t token, char *path, bool cancelled, bool ok);

// 在 macOS AppKit 主线程非阻塞弹出 NSOpenPanel 选择文件夹。
void nagare_pick_dir_open(uint64_t token, const char *prompt, const char *initialDir);

// 取消指定 token 对应的在途选择面板（HTTP 请求取消或超时时调用）。
void nagare_pick_dir_cancel(uint64_t token);

// 取消当前全部在途选择面板（应用退出或主循环收尾时调用）。
void nagare_pick_dir_cancel_all(void);

#endif
