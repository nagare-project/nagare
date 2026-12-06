//go:build darwin && cgo && !ios

// macOS 进程内原生文件夹选择面板（NSOpenPanel）：
// 相比每次冷启 osascript 子进程编译 AppleScript，直接复用主线程已在跑的 Cocoa 事件循环，
// 几十毫秒内即可前置弹出系统访达选择框，且经 beginWithCompletionHandler: 不阻塞托盘/窗口响应。
#import <Cocoa/Cocoa.h>
#include "pickdir_darwin.h"

// activateIgnoringOtherApps: 在 macOS 14 标记废弃，13 上没有替代；与 desktop/window_darwin.m 保持一致。
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

// 以下字典仅在主线程（CFRunLoopGetMain）读写，无需额外加锁。
static NSMutableDictionary<NSNumber *, NSOpenPanel *> *gActivePickPanels;

// 排进主 run loop（含常用模式与模态模式）：保证即使在 NSTerminateLater 模态退出期间也能及时调度。
static void onPickDirMain(dispatch_block_t block) {
  NSArray *modes = @[
    NSDefaultRunLoopMode,
    NSModalPanelRunLoopMode,
    NSEventTrackingRunLoopMode,
    (__bridge NSString *)kCFRunLoopCommonModes,
  ];
  CFRunLoopPerformBlock(CFRunLoopGetMain(), (__bridge CFTypeRef)modes, block);
  CFRunLoopWakeUp(CFRunLoopGetMain());
}

void nagare_pick_dir_open(uint64_t token, const char *prompt, const char *initialDir) {
  @autoreleasepool {
    NSString *promptStr = (prompt != NULL && prompt[0] != '\0') ? [NSString stringWithUTF8String:prompt] : nil;
    NSString *initStr = (initialDir != NULL && initialDir[0] != '\0') ? [NSString stringWithUTF8String:initialDir] : nil;

    onPickDirMain(^{
      if (NSApp == nil || ![NSApp isRunning]) {
        nagarePickDirDone(token, NULL, false, false);
        return;
      }
      // 裸二进制菜单栏模式（ModeMenuBar）未设置 activationPolicy 时默认为 Prohibited，
      // AppKit 会拒绝激活或置前弹窗；提升为 Accessory 仍不显示 Dock 图标，但允许正常前置弹窗。
      if (NSApp.activationPolicy == NSApplicationActivationPolicyProhibited) {
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
      }
      if (gActivePickPanels == nil) {
        gActivePickPanels = [[NSMutableDictionary alloc] init];
      }
      NSOpenPanel *panel = [NSOpenPanel openPanel];
      panel.canChooseFiles = NO;
      panel.canChooseDirectories = YES;
      panel.allowsMultipleSelection = NO;
      panel.canCreateDirectories = YES;
      if (promptStr != nil) {
        panel.message = promptStr;
      }
      if (initStr != nil) {
        panel.directoryURL = [NSURL fileURLWithPath:initStr isDirectory:YES];
      }
      NSNumber *key = @(token);
      gActivePickPanels[key] = panel;

      __weak NSOpenPanel *weakPanel = panel;
      [NSApp activateIgnoringOtherApps:YES];
      [panel beginWithCompletionHandler:^(NSModalResponse resp) {
        NSOpenPanel *strongPanel = weakPanel;
        [gActivePickPanels removeObjectForKey:key];
        if (resp == NSModalResponseOK && strongPanel != nil && strongPanel.URL != nil && strongPanel.URL.isFileURL) {
          const char *utf8 = strongPanel.URL.path.UTF8String;
          if (utf8 != NULL && utf8[0] != '\0') {
            nagarePickDirDone(token, (char *)utf8, false, true);
            return;
          }
        }
        nagarePickDirDone(token, NULL, true, true);
      }];
      [panel makeKeyAndOrderFront:nil];
      // 从外部浏览器点击触发时，macOS 14+ 协同激活可能不抢前台；orderFrontRegardless 保证面板浮在浏览器上方。
      [panel orderFrontRegardless];
    });
  }
}

void nagare_pick_dir_cancel(uint64_t token) {
  // CFRunLoopPerformBlock 按 FIFO 顺序执行：open 必定先于 cancel 排入并执行，
  // 若面板仍在打开就关闭它，若已完成则查无此键直接空操作。
  onPickDirMain(^{
    NSOpenPanel *panel = gActivePickPanels[@(token)];
    if (panel != nil) {
      [panel cancel:nil];
    }
  });
}

void nagare_pick_dir_cancel_all(void) {
  onPickDirMain(^{
    NSArray<NSOpenPanel *> *panels = [gActivePickPanels allValues];
    for (NSOpenPanel *panel in panels) {
      [panel cancel:nil];
    }
  });
}
