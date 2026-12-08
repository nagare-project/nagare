//go:build darwin && cgo && libmpv

// 播放器内文本输入弹窗（NSAlert + NSTextField）：在桌面窗口可见时作为 sheet 挂在 gWin 上，
// 让 macOS 原生中文拼音输入法与编辑快捷键（⌘C/⌘V/⌘A）正常工作，同时主线程 run loop 不阻塞、画面继续播放。
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include "desktop_internal_darwin.h"
#include "desktop_darwin.h"

// activateIgnoringOtherApps: 在 macOS 14 标记废弃，13 上没有替代；与 window_darwin.m 保持一致。
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

@interface NagarePromptState : NSObject
@property(nonatomic, assign) uint64_t token;
@property(nonatomic, strong) dispatch_semaphore_t sem;
@property(nonatomic, assign) BOOL cancelled;
@property(nonatomic, assign) BOOL signaled;
@property(nonatomic, assign) BOOL ok;
@property(nonatomic, copy) NSString *result;

// 以下字段仅在主线程读写
@property(nonatomic, strong) NSAlert *alert;
@property(nonatomic, weak) NSWindow *parentWin;
@property(nonatomic, weak) NSTextField *field;
@property(nonatomic, assign) BOOL isSheet;
@property(nonatomic, assign) BOOL isModal;
@property(nonatomic, assign) BOOL dismissed;

- (void)finishWithOK:(BOOL)ok text:(NSString *)text;
- (void)dismissOnMain;
@end

static pthread_mutex_t gPromptMu = PTHREAD_MUTEX_INITIALIZER;
static NagarePromptState *gPendingPrompt;  // 由 gPromptMu 保护
static uint64_t gMaxCancelledToken;        // 由 gPromptMu 保护
static NagarePromptState *gActivePrompt;   // 仅主线程读写

@implementation NagarePromptState

- (void)finishWithOK:(BOOL)ok text:(NSString *)text {
  pthread_mutex_lock(&gPromptMu);
  if (!self.cancelled) {
    self.ok = ok;
    self.result = text;
  }
  if (gPendingPrompt == self) {
    gPendingPrompt = nil;
  }
  if (!self.signaled) {
    self.signaled = YES;
    dispatch_semaphore_signal(self.sem);
  }
  pthread_mutex_unlock(&gPromptMu);
}

- (void)dismissOnMain {
  if (self.dismissed || !self.alert) return;
  self.dismissed = YES;
  NSAlert *alert = self.alert;
  NSWindow *win = self.parentWin;
  BOOL isSheet = self.isSheet;
  BOOL isModal = self.isModal;
  if (gActivePrompt == self) {
    gActivePrompt = nil;
  }
  if (isSheet && win) {
    [win endSheet:alert.window returnCode:NSModalResponseCancel];
  } else if (isModal) {
    [NSApp abortModal];
  }
}

@end

static NSString *safeUTF8(const char *s) {
  if (!s) return @"";
  NSString *ns = [NSString stringWithUTF8String:s];
  return ns ?: @"";
}

static void focusActivePrompt(void) {
  NagarePromptState *active = gActivePrompt;
  if (!active || active.dismissed || !active.alert) return;
  if (active.isSheet && active.parentWin) {
    nagareBringToFront();
  } else {
    [NSApp activateIgnoringOtherApps:YES];
  }
  [active.alert.window makeKeyAndOrderFront:nil];
  if (active.field) {
    [active.alert.window makeFirstResponder:active.field];
  }
}

static void presentPrompt(NagarePromptState *state, NSString *titleStr, NSString *placeholderStr,
                          NSString *initialStr) {
  pthread_mutex_lock(&gPromptMu);
  BOOL cancelled = state.cancelled;
  pthread_mutex_unlock(&gPromptMu);
  if (cancelled) return;

  if (NSApp == nil || ![NSApp isRunning]) {
    [state finishWithOK:NO text:nil];
    return;
  }
  if (gActivePrompt != nil && !gActivePrompt.dismissed) {
    focusActivePrompt();
    [state finishWithOK:NO text:nil];
    return;
  }
  if (NSApp.activationPolicy == NSApplicationActivationPolicyProhibited) {
    [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
  }

  [NSCursor setHiddenUntilMouseMoves:NO];

  NSAlert *alert = [[NSAlert alloc] init];
  alert.alertStyle = NSAlertStyleInformational;
  alert.messageText = titleStr.length ? titleStr : @"搜其他番";
  [alert addButtonWithTitle:@"搜索"];
  [alert addButtonWithTitle:@"取消"];

  NSTextField *field = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 300, 24)];
  field.placeholderString = placeholderStr.length ? placeholderStr : @"";
  field.stringValue = initialStr.length ? initialStr : @"";
  field.usesSingleLineMode = YES;
  field.cell.scrollable = YES;
  field.cell.wraps = NO;
  alert.accessoryView = field;
  [alert layout];
  [alert.window setInitialFirstResponder:field];

  state.alert = alert;
  state.field = field;
  gActivePrompt = state;

  NSWindow *win = gWin;
  if (win != nil && win.isVisible) {
    state.parentWin = win;
    state.isSheet = YES;
    [NSApp activateIgnoringOtherApps:YES];
    [win makeKeyAndOrderFront:nil];
    [alert beginSheetModalForWindow:win
                  completionHandler:^(NSModalResponse resp) {
                    NSString *text = nil;
                    BOOL ok = NO;
                    if (resp == NSAlertFirstButtonReturn) {
                      text = [field.stringValue copy];
                      ok = YES;
                    }
                    state.dismissed = YES;
                    state.alert = nil;
                    state.parentWin = nil;
                    state.field = nil;
                    if (gActivePrompt == state) {
                      gActivePrompt = nil;
                    }
                    if (gActivePrompt == nil) {
                      nagareRestoreFocus();
                    }
                    [state finishWithOK:ok text:text];
                  }];
    [alert.window makeFirstResponder:field];
    return;
  }

  // 没有可见主窗口时的退路：独立模态弹窗。nagareOnMain 包含 NSModalPanelRunLoopMode，
  // 取消时派发到主线程的 abortModal 可以在模态循环内立即生效。
  state.isModal = YES;
  [NSApp activateIgnoringOtherApps:YES];
  NSModalResponse resp = [alert runModal];
  NSString *text = nil;
  BOOL ok = NO;
  if (resp == NSAlertFirstButtonReturn) {
    text = [field.stringValue copy];
    ok = YES;
  }
  state.dismissed = YES;
  state.alert = nil;
  state.field = nil;
  if (gActivePrompt == state) {
    gActivePrompt = nil;
  }
  [state finishWithOK:ok text:text];
}

int nagare_desktop_prompt_text(uint64_t token, const char *title, const char *placeholder, const char *initial,
                               char **outText) {
  if (outText) *outText = NULL;
  if ([NSThread isMainThread]) {
    nagareLog(@"prompt 不能在主线程同步调用");
    return 0;
  }
  @autoreleasepool {
    NSString *titleStr = safeUTF8(title);
    NSString *placeholderStr = safeUTF8(placeholder);
    NSString *initialStr = safeUTF8(initial);

    NagarePromptState *state = [[NagarePromptState alloc] init];
    state.token = token;
    state.sem = dispatch_semaphore_create(0);

    pthread_mutex_lock(&gPromptMu);
    if ((token > 0 && token <= gMaxCancelledToken) || gPendingPrompt != nil) {
      pthread_mutex_unlock(&gPromptMu);
      return 0;
    }
    gPendingPrompt = state;
    pthread_mutex_unlock(&gPromptMu);

    nagareOnMain(^{
      presentPrompt(state, titleStr, placeholderStr, initialStr);
    });

    dispatch_semaphore_wait(state.sem, DISPATCH_TIME_FOREVER);

    BOOL ok = NO;
    NSString *result = nil;
    pthread_mutex_lock(&gPromptMu);
    if (!state.cancelled && state.ok) {
      ok = YES;
      result = state.result;
    }
    if (gPendingPrompt == state) {
      gPendingPrompt = nil;
    }
    pthread_mutex_unlock(&gPromptMu);

    if (!ok) return 0;
    if (outText) {
      const char *utf8 = result ? result.UTF8String : "";
      char *dup = strdup(utf8 ? utf8 : "");
      if (!dup) return 0;
      *outText = dup;
    }
    return 1;
  }
}

void nagare_desktop_prompt_cancel(uint64_t token) {
  NagarePromptState *state = nil;
  BOOL shouldSignal = NO;
  pthread_mutex_lock(&gPromptMu);
  if (token > gMaxCancelledToken) {
    gMaxCancelledToken = token;
  }
  if (gPendingPrompt && gPendingPrompt.token == token) {
    state = gPendingPrompt;
    gPendingPrompt = nil;
    state.cancelled = YES;
    if (!state.signaled) {
      state.signaled = YES;
      shouldSignal = YES;
    }
  }
  pthread_mutex_unlock(&gPromptMu);
  if (!state) return;
  // 先把 dismissOnMain 排入主队列再唤醒 Go 信号量，确保后续重入的 presentPrompt 一定排在关闭动作之后。
  nagareOnMain(^{
    [state dismissOnMain];
  });
  if (shouldSignal) {
    dispatch_semaphore_signal(state.sem);
  }
}

void nagare_desktop_prompt_focus(void) {
  nagareOnMain(^{
    focusActivePrompt();
  });
}
