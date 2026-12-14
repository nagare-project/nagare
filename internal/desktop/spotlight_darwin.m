//go:build darwin && cgo && libmpv

// Spotlight 风格毛玻璃弹幕选番卡片（方案 A）：
// 直接作为子视图挂在 gWin.contentView 顶层（覆盖画面层），完整支持 macOS 原生中文拼音输入法、
// 键盘上下选择/回车/ESC 与窗口缩放/全屏，全程异步非阻塞主线程事件循环。
#import <QuartzCore/QuartzCore.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include "desktop_internal_darwin.h"
#include "desktop_darwin.h"

// activateIgnoringOtherApps: 在 macOS 14 标记废弃，13 上没有替代；与 window_darwin.m 保持一致。
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

static const CGFloat kCardMaxWidth = 480.0;
static const CGFloat kCardHorizontalMargin = 24.0;
static const CGFloat kCardTopRatio = 0.18;
static const CGFloat kCardMinTop = 56.0;
static const CGFloat kCardCornerRadius = 18.0;
static const CGFloat kInputRowHeight = 54.0;
static const CGFloat kBodyMaxHeight = 360.0;
static const CGFloat kBodyPadding = 8.0;
static const CGFloat kAnimeRowHeight = 44.0;
static const CGFloat kEpHeaderHeight = 34.0;
static const CGFloat kEpRowHeight = 40.0;
static const CGFloat kEpRowGap = 2.0;

static NSColor *colorRGBA(CGFloat r, CGFloat g, CGFloat b, CGFloat a) {
  return [NSColor colorWithSRGBRed:r green:g blue:b alpha:a];
}

static NSString *safeUTF8(const char *s) {
  if (!s) return @"";
  NSString *ns = [NSString stringWithUTF8String:s];
  return ns ?: @"";
}

// 兼容 macOS 11+ SF Symbol，并在旧运行时回退为手绘矢量放大镜图标。
static NSImage *makeSearchIcon(NSColor *tint) {
  if (@available(macOS 11.0, *)) {
    NSImage *sym = [NSImage imageWithSystemSymbolName:@"magnifyingglass" accessibilityDescription:@"搜索"];
    if (sym) {
      NSImageSymbolConfiguration *cfg = [NSImageSymbolConfiguration configurationWithPointSize:15
                                                                                        weight:NSFontWeightMedium];
      NSImage *configured = [sym imageWithSymbolConfiguration:cfg];
      NSImage *tinted = [NSImage imageWithSize:NSMakeSize(16, 16)
                                       flipped:NO
                                drawingHandler:^BOOL(NSRect dst) {
                                  [configured drawInRect:dst];
                                  [tint setFill];
                                  NSRectFillUsingOperation(dst, NSCompositingOperationSourceAtop);
                                  return YES;
                                }];
      return tinted;
    }
  }
  return [NSImage imageWithSize:NSMakeSize(16, 16)
                        flipped:NO
                 drawingHandler:^BOOL(NSRect dst) {
                   [tint setStroke];
                   NSBezierPath *circle = [NSBezierPath bezierPathWithOvalInRect:NSMakeRect(2.0, 5.0, 9.0, 9.0)];
                   circle.lineWidth = 1.7;
                   [circle stroke];
                   NSBezierPath *handle = [NSBezierPath bezierPath];
                   handle.lineWidth = 1.7;
                   handle.lineCapStyle = NSLineCapStyleRound;
                   [handle moveToPoint:NSMakePoint(10.0, 6.0)];
                   [handle lineToPoint:NSMakePoint(14.0, 2.0)];
                   [handle stroke];
                   return YES;
                 }];
}

static NSTextField *makeLabel(NSString *text, NSFont *font, NSColor *color) {
  NSTextField *lb = [[NSTextField alloc] initWithFrame:NSZeroRect];
  lb.stringValue = text ?: @"";
  lb.font = font;
  lb.textColor = color;
  lb.editable = NO;
  lb.selectable = NO;
  lb.bordered = NO;
  lb.drawsBackground = NO;
  lb.lineBreakMode = NSLineBreakByTruncatingTail;
  lb.usesSingleLineMode = YES;
  return lb;
}

static BOOL isAllDigits(NSString *s) {
  if (s.length == 0) return NO;
  NSCharacterSet *nonDigits = [[NSCharacterSet characterSetWithCharactersInString:@"0123456789"] invertedSet];
  return [s rangeOfCharacterFromSet:nonDigits].location == NSNotFound;
}

// 展示用集名：去掉与左侧集号重复的前导前缀（如「第1话 」「C1 」），避免左右重复；去完为空时保留原标题。
static NSString *displayEpisodeTitle(NSString *num, NSString *rawTitle) {
  NSCharacterSet *ws = [NSCharacterSet whitespaceAndNewlineCharacterSet];
  NSString *trimmedNum = [num stringByTrimmingCharactersInSet:ws] ?: @"";
  NSString *trimmedTitle = [rawTitle stringByTrimmingCharactersInSet:ws] ?: @"";
  BOOL numeric = isAllDigits(trimmedNum) && trimmedNum.integerValue > 0;

  if (trimmedTitle.length == 0) {
    if (numeric) {
      return [NSString stringWithFormat:@"第 %ld 集", (long)trimmedNum.integerValue];
    }
    return trimmedNum;
  }

  NSMutableArray<NSString *> *prefixes = [NSMutableArray array];
  if (numeric) {
    NSInteger n = trimmedNum.integerValue;
    NSString *plain = [NSString stringWithFormat:@"%ld", (long)n];
    NSString *padded = [NSString stringWithFormat:@"%02ld", (long)n];
    NSArray<NSString *> *nums = [plain isEqualToString:padded] ? @[ plain ] : @[ padded, plain ];
    for (NSString *ns in nums) {
      [prefixes addObject:[NSString stringWithFormat:@"第%@话", ns]];
      [prefixes addObject:[NSString stringWithFormat:@"第%@話", ns]];
      [prefixes addObject:[NSString stringWithFormat:@"第%@集", ns]];
      [prefixes addObject:[NSString stringWithFormat:@"EP%@", ns]];
    }
  } else if (trimmedNum.length > 0) {
    [prefixes addObject:trimmedNum];
  }

  NSCharacterSet *sepSet = [NSCharacterSet characterSetWithCharactersInString:@" \t:：·-–—"];
  for (NSString *p in prefixes) {
    if (trimmedTitle.length <= p.length) continue;
    NSRange r = [trimmedTitle rangeOfString:p options:NSCaseInsensitiveSearch | NSAnchoredSearch];
    if (r.location == 0 && r.length == p.length) {
      unichar next = [trimmedTitle characterAtIndex:p.length];
      if (![sepSet characterIsMember:next]) continue;
      NSString *rest = [[trimmedTitle substringFromIndex:p.length] stringByTrimmingCharactersInSet:sepSet];
      if (rest.length > 0) {
        return rest;
      }
    }
  }
  return trimmedTitle;
}

// ───────────────────────── 基础交互视图 ─────────────────────────

@interface NagareFlippedView : NSView
@end

@implementation NagareFlippedView
- (BOOL)isFlipped {
  return YES;
}
@end

// 可点击、带悬停高亮的圆角块（供 ESC 胶囊、返回按钮、番剧行、剧集网格按钮共用）。
@interface NagareSpotlightHoverView : NSView
@property(nonatomic, assign) BOOL hovered;
@property(nonatomic, assign) BOOL highlighted;
@property(nonatomic, strong) NSColor *normalBg;
@property(nonatomic, strong) NSColor *hoverBg;
@property(nonatomic, strong) NSColor *highlightBg;
@property(nonatomic, copy) void (^onClick)(void);
@property(nonatomic, copy) void (^onHoverChange)(BOOL hovered);
@property(nonatomic, strong) NSTrackingArea *trackingAreaRef;
- (void)refreshAppearance;
@end

@implementation NagareSpotlightHoverView

- (BOOL)isFlipped {
  return YES;
}

- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (self) {
    self.wantsLayer = YES;
  }
  return self;
}

- (void)updateTrackingAreas {
  if (self.trackingAreaRef) {
    [self removeTrackingArea:self.trackingAreaRef];
  }
  self.trackingAreaRef = [[NSTrackingArea alloc]
      initWithRect:self.bounds
           options:NSTrackingActiveAlways | NSTrackingMouseEnteredAndExited | NSTrackingInVisibleRect
             owner:self
          userInfo:nil];
  [self addTrackingArea:self.trackingAreaRef];
  [super updateTrackingAreas];
}

- (void)refreshAppearance {
  NSColor *bg = self.normalBg;
  if (self.highlighted && self.highlightBg) {
    bg = self.highlightBg;
  } else if (self.hovered && self.hoverBg) {
    bg = self.hoverBg;
  }
  self.layer.backgroundColor = bg ? bg.CGColor : NSColor.clearColor.CGColor;
}

- (void)setHovered:(BOOL)hovered {
  if (_hovered == hovered) return;
  _hovered = hovered;
  [self refreshAppearance];
  if (self.onHoverChange) self.onHoverChange(hovered);
}

- (void)setHighlighted:(BOOL)highlighted {
  if (_highlighted == highlighted) return;
  _highlighted = highlighted;
  [self refreshAppearance];
}

- (void)mouseEntered:(NSEvent *)event {
  self.hovered = YES;
}

- (void)mouseExited:(NSEvent *)event {
  self.hovered = NO;
}

- (void)mouseDown:(NSEvent *)event {
  // 阻止冒泡到遮罩层关闭浮层
}

- (void)mouseUp:(NSEvent *)event {
  NSPoint pt = [self convertPoint:event.locationInWindow fromView:nil];
  if ([self mouse:pt inRect:self.bounds] && self.onClick) {
    self.onClick();
  }
}

@end

// 卡片外层拦截视图：卡片内部空白点击不穿透到遮罩关闭。
@interface NagareSpotlightCardContainer : NSView
@end

@implementation NagareSpotlightCardContainer
- (BOOL)isFlipped {
  return YES;
}
- (void)mouseDown:(NSEvent *)event {}
- (void)mouseUp:(NSEvent *)event {}
- (void)rightMouseDown:(NSEvent *)event {}
@end

// 全窗口半透明遮罩：点卡片外部收起 Spotlight，同时吞掉滚轮/右键防止穿透到画面层。
@interface NagareSpotlightBackdropView : NSView
@property(nonatomic, copy) void (^onOutsideClick)(void);
@property(nonatomic, copy) void (^onLayout)(void);
@end

@implementation NagareSpotlightBackdropView

- (BOOL)isFlipped {
  return YES;
}

- (void)layout {
  [super layout];
  if (self.onLayout) self.onLayout();
}

- (void)mouseDown:(NSEvent *)event {
  if (self.onOutsideClick) self.onOutsideClick();
}

- (void)mouseUp:(NSEvent *)event {}
- (void)mouseMoved:(NSEvent *)event {}
- (void)rightMouseDown:(NSEvent *)event {}
- (void)rightMouseUp:(NSEvent *)event {}
- (void)scrollWheel:(NSEvent *)event {}

- (void)cancelOperation:(id)sender {
  if (self.onOutsideClick) self.onOutsideClick();
}

@end

// ───────────────────────── Spotlight 控制器 ─────────────────────────

typedef NS_ENUM(NSInteger, NagareSpotlightMode) {
  NagareSpotlightModeIdle = 0,
  NagareSpotlightModeSearching,
  NagareSpotlightModeResults,
  NagareSpotlightModeLoadingEpisodes,
  NagareSpotlightModeEpisodes,
  NagareSpotlightModeError,
};

@interface NagareSpotlightController : NSObject <NSTextFieldDelegate>
@property(nonatomic, assign) uint64_t token;
@property(nonatomic, assign) BOOL dismissed;
@property(nonatomic, assign) NagareSpotlightMode mode;
@property(nonatomic, assign) uint64_t searchReqSeq;
@property(nonatomic, assign) uint64_t episodesReqSeq;
@property(nonatomic, copy) NSString *lastSearchedQuery;
@property(nonatomic, assign) int64_t currentEpisodeID;

@property(nonatomic, strong) NSArray<NSDictionary *> *animeResults;
@property(nonatomic, assign) NSInteger selectedIndex;
@property(nonatomic, strong) NSDictionary *pickedAnime;
@property(nonatomic, strong) NSArray<NSDictionary *> *episodes;
@property(nonatomic, assign) NSInteger episodeSelectedIndex;
@property(nonatomic, copy) NSString *errorMessage;
@property(nonatomic, assign) BOOL errorInEpisodes;

@property(nonatomic, strong) NagareSpotlightBackdropView *backdrop;
@property(nonatomic, strong) NagareSpotlightCardContainer *shadowBox;
@property(nonatomic, strong) NSVisualEffectView *cardEffect;
@property(nonatomic, strong) NSView *cardTint;
@property(nonatomic, strong) NagareFlippedView *cardContent;
@property(nonatomic, strong) NSTextField *searchField;
@property(nonatomic, strong) NagareSpotlightHoverView *escPill;
@property(nonatomic, strong) NSView *hairline;
@property(nonatomic, strong) NSScrollView *scrollView;
@property(nonatomic, strong) NagareFlippedView *docView;
@property(nonatomic, strong) NSMutableArray<NagareSpotlightHoverView *> *animeRowViews;
@property(nonatomic, strong) NSMutableArray<NagareSpotlightHoverView *> *episodeRowViews;
@property(nonatomic, assign) CGFloat currentBodyHeight;

- (instancetype)initWithToken:(uint64_t)token initialJSON:(NSString *)json;
- (void)presentInWindow:(NSWindow *)win;
- (void)focusInput;
- (void)applySearchResult:(uint64_t)reqID json:(NSString *)json err:(NSString *)err;
- (void)applyEpisodesResult:(uint64_t)reqID json:(NSString *)json err:(NSString *)err;
- (void)dismissWithOK:(BOOL)ok anime:(NSDictionary *)anime episodeID:(int64_t)episodeID notifyGo:(BOOL)notifyGo;
@end

static pthread_mutex_t gSpotlightMu = PTHREAD_MUTEX_INITIALIZER;
static uint64_t gSpotlightMaxCancelled;       // 由 gSpotlightMu 保护
static NagareSpotlightController *gSpotlight; // 仅主线程读写

static BOOL isTokenCancelled(uint64_t token) {
  pthread_mutex_lock(&gSpotlightMu);
  BOOL c = (token > 0 && token <= gSpotlightMaxCancelled);
  pthread_mutex_unlock(&gSpotlightMu);
  return c;
}

@implementation NagareSpotlightController

- (instancetype)initWithToken:(uint64_t)token initialJSON:(NSString *)json {
  self = [super init];
  if (self) {
    _token = token;
    _mode = NagareSpotlightModeIdle;
    _selectedIndex = -1;
    _episodeSelectedIndex = -1;
    _animeResults = @[];
    _episodes = @[];
    _animeRowViews = [NSMutableArray array];
    _episodeRowViews = [NSMutableArray array];

    NSData *data = [json dataUsingEncoding:NSUTF8StringEncoding];
    if (data.length > 0) {
      id parsed = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
      if ([parsed isKindOfClass:[NSDictionary class]]) {
        NSDictionary *dict = parsed;
        NSString *q = [dict[@"initialQuery"] isKindOfClass:[NSString class]] ? dict[@"initialQuery"] : @"";
        _lastSearchedQuery = q;
        NSNumber *curEp = [dict[@"currentEpisodeId"] isKindOfClass:[NSNumber class]] ? dict[@"currentEpisodeId"] : nil;
        _currentEpisodeID = curEp ? curEp.longLongValue : 0;
        NSArray *res = [dict[@"initialResults"] isKindOfClass:[NSArray class]] ? dict[@"initialResults"] : nil;
        if (res.count > 0) {
          _animeResults = res;
          _mode = NagareSpotlightModeResults;
          _selectedIndex = 0;
        }
      }
    }
  }
  return self;
}

- (void)presentInWindow:(NSWindow *)win {
  NSView *root = win.contentView;
  if (!root) {
    [self dismissWithOK:NO anime:nil episodeID:0 notifyGo:YES];
    return;
  }

  nagareVideoReset();
  gSpotlightActive = YES;
  [NSCursor setHiddenUntilMouseMoves:NO];

  __weak typeof(self) weakSelf = self;

  self.backdrop = [[NagareSpotlightBackdropView alloc] initWithFrame:root.bounds];
  self.backdrop.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  self.backdrop.wantsLayer = YES;
  self.backdrop.layer.backgroundColor = colorRGBA(0, 0, 0, 0.28).CGColor;
  self.backdrop.onOutsideClick = ^{
    [weakSelf dismissWithOK:NO anime:nil episodeID:0 notifyGo:YES];
  };
  self.backdrop.onLayout = ^{
    [weakSelf layoutCard];
  };

  // 外层投影盒（cardEffect 开了 masksToBounds 切圆角，阴影挂在外层盒上才不被裁切）
  self.shadowBox = [[NagareSpotlightCardContainer alloc] initWithFrame:NSZeroRect];
  self.shadowBox.wantsLayer = YES;
  self.shadowBox.layer.backgroundColor = colorRGBA(0.08, 0.08, 0.10, 0.01).CGColor;
  self.shadowBox.layer.cornerRadius = kCardCornerRadius;
  self.shadowBox.layer.shadowColor = NSColor.blackColor.CGColor;
  self.shadowBox.layer.shadowOpacity = 0.72f;
  self.shadowBox.layer.shadowRadius = 32.0;
  self.shadowBox.layer.shadowOffset = CGSizeMake(0, -14);
  [self.backdrop addSubview:self.shadowBox];

  self.cardEffect = [[NSVisualEffectView alloc] initWithFrame:NSZeroRect];
  self.cardEffect.material = NSVisualEffectMaterialHUDWindow;
  self.cardEffect.blendingMode = NSVisualEffectBlendingModeWithinWindow;
  self.cardEffect.state = NSVisualEffectStateActive;
  self.cardEffect.appearance = [NSAppearance appearanceNamed:NSAppearanceNameVibrantDark];
  self.cardEffect.wantsLayer = YES;
  self.cardEffect.layer.cornerRadius = kCardCornerRadius;
  self.cardEffect.layer.masksToBounds = YES;
  self.cardEffect.layer.borderWidth = 1.0;
  self.cardEffect.layer.borderColor = colorRGBA(1, 1, 1, 0.14).CGColor;
  self.cardEffect.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  [self.shadowBox addSubview:self.cardEffect];

  self.cardTint = [[NSView alloc] initWithFrame:NSZeroRect];
  self.cardTint.wantsLayer = YES;
  self.cardTint.layer.backgroundColor = colorRGBA(24.0 / 255.0, 24.0 / 255.0, 28.0 / 255.0, 0.68).CGColor;
  self.cardTint.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  [self.cardEffect addSubview:self.cardTint];

  self.cardContent = [[NagareFlippedView alloc] initWithFrame:NSZeroRect];
  self.cardContent.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  [self.cardEffect addSubview:self.cardContent];

  // 顶部搜索栏
  NSImageView *iconView = [[NSImageView alloc] initWithFrame:NSMakeRect(18, 19, 16, 16)];
  iconView.image = makeSearchIcon(colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
  iconView.imageScaling = NSImageScaleProportionallyUpOrDown;
  [self.cardContent addSubview:iconView];

  self.searchField = [[NSTextField alloc] initWithFrame:NSMakeRect(46, 15, 368, 24)];
  self.searchField.bordered = NO;
  self.searchField.bezeled = NO;
  self.searchField.drawsBackground = NO;
  self.searchField.focusRingType = NSFocusRingTypeNone;
  self.searchField.font = [NSFont systemFontOfSize:16 weight:NSFontWeightRegular];
  self.searchField.textColor = NSColor.whiteColor;
  self.searchField.usesSingleLineMode = YES;
  self.searchField.cell.scrollable = YES;
  self.searchField.cell.wraps = NO;
  self.searchField.delegate = self;
  self.searchField.placeholderAttributedString = [[NSAttributedString alloc]
      initWithString:@"搜索番剧弹幕…"
          attributes:@{
            NSForegroundColorAttributeName : colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.34),
            NSFontAttributeName : [NSFont systemFontOfSize:16 weight:NSFontWeightRegular],
          }];
  if (self.lastSearchedQuery.length > 0) {
    self.searchField.stringValue = self.lastSearchedQuery;
  }
  [self.cardContent addSubview:self.searchField];

  self.escPill = [[NagareSpotlightHoverView alloc] initWithFrame:NSMakeRect(0, 16, 38, 22)];
  self.escPill.layer.cornerRadius = 6.0;
  self.escPill.layer.borderWidth = 1.0;
  self.escPill.layer.borderColor = colorRGBA(1, 1, 1, 0.10).CGColor;
  self.escPill.normalBg = colorRGBA(1, 1, 1, 0.08);
  self.escPill.hoverBg = colorRGBA(1, 1, 1, 0.16);
  [self.escPill refreshAppearance];
  NSTextField *escLabel = makeLabel(@"ESC", [NSFont monospacedSystemFontOfSize:11 weight:NSFontWeightRegular],
                                    colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
  escLabel.alignment = NSTextAlignmentCenter;
  escLabel.frame = NSMakeRect(0, 4, 38, 14);
  [self.escPill addSubview:escLabel];
  self.escPill.onClick = ^{
    [weakSelf dismissWithOK:NO anime:nil episodeID:0 notifyGo:YES];
  };
  [self.cardContent addSubview:self.escPill];

  self.hairline = [[NSView alloc] initWithFrame:NSMakeRect(0, kInputRowHeight, kCardMaxWidth, 1)];
  self.hairline.wantsLayer = YES;
  self.hairline.layer.backgroundColor = colorRGBA(1, 1, 1, 0.08).CGColor;
  [self.cardContent addSubview:self.hairline];

  self.scrollView = [[NSScrollView alloc] initWithFrame:NSZeroRect];
  self.scrollView.drawsBackground = NO;
  self.scrollView.hasVerticalScroller = YES;
  self.scrollView.hasHorizontalScroller = NO;
  self.scrollView.autohidesScrollers = YES;
  self.scrollView.scrollerStyle = NSScrollerStyleOverlay;
  self.scrollView.borderType = NSNoBorder;
  self.docView = [[NagareFlippedView alloc] initWithFrame:NSZeroRect];
  self.scrollView.documentView = self.docView;
  [self.cardContent addSubview:self.scrollView];

  [root addSubview:self.backdrop positioned:NSWindowAbove relativeTo:nil];
  [self rebuildBody];

  [NSApp activateIgnoringOtherApps:YES];
  [win makeKeyAndOrderFront:nil];
  [self focusInput];
  if (self.searchField.stringValue.length > 0) {
    [self.searchField selectText:nil];
  }
}

- (void)focusInput {
  if (self.dismissed || !gWin || !self.searchField) return;
  nagareBringToFront();
  [gWin makeFirstResponder:self.searchField];
  NSText *editor = [gWin fieldEditor:YES forObject:self.searchField];
  if ([editor isKindOfClass:[NSTextView class]]) {
    ((NSTextView *)editor).insertionPointColor = NSColor.whiteColor;
  }
}

- (CGFloat)cardWidthForBounds:(NSRect)bounds {
  CGFloat maxAvail = MAX(280.0, bounds.size.width - kCardHorizontalMargin * 2.0);
  return MIN(kCardMaxWidth, maxAvail);
}

- (void)layoutCard {
  if (!self.backdrop || !self.shadowBox) return;
  NSRect bounds = self.backdrop.bounds;
  CGFloat w = [self cardWidthForBounds:bounds];
  if (self.mode != NagareSpotlightModeIdle && fabs(self.docView.frame.size.width - w) > 0.5) {
    [self rebuildBodyContentForWidth:w];
  }
  CGFloat availBodyMax = MAX(80.0, MIN(kBodyMaxHeight, bounds.size.height - kCardMinTop * 2.0 - kInputRowHeight - 1.0));
  CGFloat bodyH = (self.currentBodyHeight > 0.5) ? MIN(self.currentBodyHeight, availBodyMax) : 0.0;
  BOOL hasBody = (bodyH > 0.5);
  CGFloat totalH = hasBody ? (kInputRowHeight + 1.0 + bodyH) : kInputRowHeight;

  CGFloat x = floor((bounds.size.width - w) * 0.5);
  CGFloat idealTop = floor(bounds.size.height * kCardTopRatio);
  CGFloat maxTop = MAX(kCardMinTop, bounds.size.height - totalH - kCardMinTop);
  CGFloat y = MAX(kCardMinTop, MIN(idealTop, maxTop));

  self.shadowBox.frame = NSMakeRect(x, y, w, totalH);
  self.cardEffect.frame = self.shadowBox.bounds;
  self.cardTint.frame = self.cardEffect.bounds;
  self.cardContent.frame = self.cardEffect.bounds;

  self.escPill.frame = NSMakeRect(w - 18.0 - 38.0, 16.0, 38.0, 22.0);
  self.searchField.frame = NSMakeRect(46.0, 15.0, MAX(120.0, w - 46.0 - 68.0), 24.0);
  self.hairline.hidden = !hasBody;
  self.hairline.frame = NSMakeRect(0, kInputRowHeight, w, 1.0);
  self.scrollView.hidden = !hasBody;
  if (hasBody) {
    self.scrollView.frame = NSMakeRect(0, kInputRowHeight + 1.0, w, bodyH);
  }
}

- (void)rebuildBody {
  CGFloat w = [self cardWidthForBounds:self.backdrop.bounds];
  [self rebuildBodyContentForWidth:w];
  [self layoutCard];
}

- (void)rebuildBodyContentForWidth:(CGFloat)cardW {
  for (NSView *sub in [self.docView.subviews copy]) {
    [sub removeFromSuperview];
  }
  [self.animeRowViews removeAllObjects];
  [self.episodeRowViews removeAllObjects];

  if (self.mode == NagareSpotlightModeIdle) {
    self.currentBodyHeight = 0;
    self.docView.frame = NSMakeRect(0, 0, cardW, 0);
    return;
  }

  CGFloat innerW = cardW - kBodyPadding * 2.0;
  CGFloat y = kBodyPadding;
  __weak typeof(self) weakSelf = self;

  if (self.mode == NagareSpotlightModeSearching) {
    NSTextField *lb = makeLabel(@"搜索中…", [NSFont systemFontOfSize:13.5 weight:NSFontWeightRegular],
                                colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
    lb.frame = NSMakeRect(kBodyPadding + 12, y + 12, innerW - 24, 20);
    [self.docView addSubview:lb];
    y += 44.0 + kBodyPadding;
  } else if (self.mode == NagareSpotlightModeError) {
    if (self.errorInEpisodes && self.pickedAnime) {
      y = [self addEpisodesHeaderAtY:y width:cardW];
    }
    NSTextField *lb = makeLabel(self.errorMessage.length ? self.errorMessage : @"请求失败",
                                [NSFont systemFontOfSize:13.5 weight:NSFontWeightRegular],
                                colorRGBA(1.0, 105.0 / 255.0, 97.0 / 255.0, 0.95));
    lb.frame = NSMakeRect(kBodyPadding + 12, y + 10, innerW - 24, 22);
    [self.docView addSubview:lb];
    y += 42.0 + kBodyPadding;
  } else if (self.mode == NagareSpotlightModeResults) {
    if (self.animeResults.count == 0) {
      NSTextField *lb = makeLabel(@"没有找到相关番剧", [NSFont systemFontOfSize:13.5 weight:NSFontWeightRegular],
                                  colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
      lb.frame = NSMakeRect(kBodyPadding + 12, y + 12, innerW - 24, 20);
      [self.docView addSubview:lb];
      y += 44.0 + kBodyPadding;
    } else {
      for (NSUInteger i = 0; i < self.animeResults.count; i++) {
        NSDictionary *item = self.animeResults[i];
        NSString *title = [item[@"title"] isKindOfClass:[NSString class]] ? item[@"title"] : @"";
        NSInteger epCount = [item[@"episodes"] isKindOfClass:[NSNumber class]] ? [item[@"episodes"] integerValue] : 0;

        NagareSpotlightHoverView *row =
            [[NagareSpotlightHoverView alloc] initWithFrame:NSMakeRect(kBodyPadding, y, innerW, kAnimeRowHeight)];
        row.layer.cornerRadius = 10.0;
        row.normalBg = NSColor.clearColor;
        row.hoverBg = colorRGBA(1, 1, 1, 0.09);
        row.highlightBg = colorRGBA(1, 1, 1, 0.09);
        row.highlighted = ((NSInteger)i == self.selectedIndex);
        [row refreshAppearance];

        CGFloat rightReserve = epCount > 0 ? 84.0 : 28.0;
        NSTextField *titleLb = makeLabel(title, [NSFont systemFontOfSize:14.5 weight:NSFontWeightMedium], NSColor.whiteColor);
        titleLb.frame = NSMakeRect(12, 12, MAX(80.0, innerW - 12 - rightReserve), 20);
        [row addSubview:titleLb];

        if (epCount > 0) {
          NSTextField *metaLb = makeLabel([NSString stringWithFormat:@"%ld 集", (long)epCount],
                                          [NSFont monospacedSystemFontOfSize:12 weight:NSFontWeightRegular],
                                          colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
          metaLb.alignment = NSTextAlignmentRight;
          metaLb.frame = NSMakeRect(innerW - 86, 14, 58, 16);
          [row addSubview:metaLb];
        }

        NSTextField *chevLb = makeLabel(@"›", [NSFont systemFontOfSize:16 weight:NSFontWeightRegular],
                                        colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.50));
        chevLb.alignment = NSTextAlignmentRight;
        chevLb.frame = NSMakeRect(innerW - 24, 11, 12, 20);
        [row addSubview:chevLb];

        NSInteger rowIdx = (NSInteger)i;
        row.onHoverChange = ^(BOOL hovered) {
          if (hovered) {
            [weakSelf selectAnimeRow:rowIdx scrollIntoView:NO];
          }
        };
        row.onClick = ^{
          [weakSelf openAnimeAtIndex:rowIdx];
        };

        [self.docView addSubview:row];
        [self.animeRowViews addObject:row];
        y += kAnimeRowHeight;
      }
      y += kBodyPadding;
    }
  } else if (self.mode == NagareSpotlightModeLoadingEpisodes) {
    y = [self addEpisodesHeaderAtY:y width:cardW];
    NSTextField *lb = makeLabel(@"载入剧集中…", [NSFont systemFontOfSize:13.5 weight:NSFontWeightRegular],
                                colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
    lb.frame = NSMakeRect(kBodyPadding + 12, y + 8, innerW - 24, 20);
    [self.docView addSubview:lb];
    y += 40.0 + kBodyPadding;
  } else if (self.mode == NagareSpotlightModeEpisodes) {
    y = [self addEpisodesHeaderAtY:y width:cardW];
    if (self.episodes.count == 0) {
      NSTextField *lb = makeLabel(@"该作品暂无可选剧集", [NSFont systemFontOfSize:13.5 weight:NSFontWeightRegular],
                                  colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62));
      lb.frame = NSMakeRect(kBodyPadding + 12, y + 8, innerW - 24, 20);
      [self.docView addSubview:lb];
      y += 40.0 + kBodyPadding;
    } else {
      NSUInteger count = self.episodes.count;
      NSColor *accentLight = colorRGBA(64.0 / 255.0, 156.0 / 255.0, 1.0, 1.0);
      NSColor *secText = colorRGBA(235.0 / 255.0, 235.0 / 255.0, 245.0 / 255.0, 0.62);
      for (NSUInteger i = 0; i < count; i++) {
        NSDictionary *ep = self.episodes[i];
        int64_t epID = [ep[@"id"] isKindOfClass:[NSNumber class]] ? [ep[@"id"] longLongValue] : 0;
        NSString *num = [ep[@"num"] isKindOfClass:[NSString class]] ? ep[@"num"] : @"";
        NSString *rawTitle = [ep[@"title"] isKindOfClass:[NSString class]] ? ep[@"title"] : @"";
        NSString *numText = num.length > 0 ? num : [NSString stringWithFormat:@"%02lu", (unsigned long)(i + 1)];
        NSString *shownTitle = displayEpisodeTitle(numText, rawTitle);

        BOOL isCurrent = (self.currentEpisodeID > 0 && epID == self.currentEpisodeID);
        NagareSpotlightHoverView *row =
            [[NagareSpotlightHoverView alloc] initWithFrame:NSMakeRect(kBodyPadding, y, innerW, kEpRowHeight)];
        row.layer.cornerRadius = 9.0;
        row.normalBg = isCurrent ? colorRGBA(10.0 / 255.0, 132.0 / 255.0, 1.0, 0.18) : NSColor.clearColor;
        row.hoverBg = isCurrent ? colorRGBA(10.0 / 255.0, 132.0 / 255.0, 1.0, 0.26) : colorRGBA(1, 1, 1, 0.09);
        row.highlightBg = row.hoverBg;
        row.highlighted = ((NSInteger)i == self.episodeSelectedIndex);
        [row refreshAppearance];
        if (rawTitle.length > 0) {
          row.toolTip = rawTitle;
        }

        NSTextField *numLb = makeLabel(numText, [NSFont monospacedSystemFontOfSize:13 weight:NSFontWeightSemibold],
                                       isCurrent ? accentLight : secText);
        numLb.frame = NSMakeRect(12, 12, 34, 16);
        [row addSubview:numLb];

        CGFloat rightPad = isCurrent ? 34.0 : 12.0;
        NSTextField *titleLb =
            makeLabel(shownTitle, [NSFont systemFontOfSize:14 weight:NSFontWeightMedium], NSColor.whiteColor);
        titleLb.frame = NSMakeRect(52, 11, MAX(80.0, innerW - 52 - rightPad), 18);
        [row addSubview:titleLb];

        if (isCurrent) {
          NSTextField *checkLb = makeLabel(@"✓", [NSFont systemFontOfSize:14 weight:NSFontWeightBold], accentLight);
          checkLb.alignment = NSTextAlignmentRight;
          checkLb.frame = NSMakeRect(innerW - 28, 11, 16, 18);
          [row addSubview:checkLb];
        }

        NSInteger rowIdx = (NSInteger)i;
        NSDictionary *animeSnapshot = self.pickedAnime;
        row.onHoverChange = ^(BOOL hovered) {
          if (hovered) {
            [weakSelf selectEpisodeRow:rowIdx scrollIntoView:NO];
          }
        };
        row.onClick = ^{
          [weakSelf dismissWithOK:YES anime:animeSnapshot episodeID:epID notifyGo:YES];
        };

        [self.docView addSubview:row];
        [self.episodeRowViews addObject:row];
        y += kEpRowHeight + kEpRowGap;
      }
      y += kBodyPadding - kEpRowGap;
    }
  }

  self.docView.frame = NSMakeRect(0, 0, cardW, y);
  self.currentBodyHeight = MIN(y, kBodyMaxHeight);
  [self.docView scrollPoint:NSZeroPoint];
}

- (CGFloat)addEpisodesHeaderAtY:(CGFloat)y width:(CGFloat)cardW {
  __weak typeof(self) weakSelf = self;
  CGFloat innerW = cardW - kBodyPadding * 2.0;

  NagareSpotlightHoverView *backBtn = [[NagareSpotlightHoverView alloc] initWithFrame:NSMakeRect(kBodyPadding + 4, y + 2, 86, 26)];
  backBtn.layer.cornerRadius = 6.0;
  backBtn.normalBg = NSColor.clearColor;
  backBtn.hoverBg = colorRGBA(1, 1, 1, 0.08);
  [backBtn refreshAppearance];
  NSTextField *backLb = makeLabel(@"‹ 全部结果", [NSFont systemFontOfSize:13 weight:NSFontWeightMedium],
                                  colorRGBA(64.0 / 255.0, 156.0 / 255.0, 1.0, 1.0));
  backLb.frame = NSMakeRect(6, 5, 76, 16);
  [backBtn addSubview:backLb];
  backBtn.onClick = ^{
    [weakSelf returnToResults];
  };
  [self.docView addSubview:backBtn];

  NSString *animeName = [self.pickedAnime[@"title"] isKindOfClass:[NSString class]] ? self.pickedAnime[@"title"] : @"";
  NSTextField *nameLb = makeLabel(animeName, [NSFont systemFontOfSize:13.5 weight:NSFontWeightSemibold], NSColor.whiteColor);
  nameLb.alignment = NSTextAlignmentRight;
  nameLb.frame = NSMakeRect(kBodyPadding + 98, y + 6, MAX(80.0, innerW - 106), 18);
  [self.docView addSubview:nameLb];

  return y + kEpHeaderHeight;
}

- (void)selectAnimeRow:(NSInteger)index scrollIntoView:(BOOL)scroll {
  if (self.animeRowViews.count == 0) return;
  if (index < 0) index = 0;
  if (index >= (NSInteger)self.animeRowViews.count) index = (NSInteger)self.animeRowViews.count - 1;
  self.selectedIndex = index;
  for (NSUInteger i = 0; i < self.animeRowViews.count; i++) {
    self.animeRowViews[i].highlighted = ((NSInteger)i == index);
  }
  if (scroll) {
    [self.docView scrollRectToVisible:self.animeRowViews[index].frame];
  }
}

- (void)selectEpisodeRow:(NSInteger)index scrollIntoView:(BOOL)scroll {
  if (self.episodeRowViews.count == 0) return;
  if (index < 0) index = 0;
  if (index >= (NSInteger)self.episodeRowViews.count) index = (NSInteger)self.episodeRowViews.count - 1;
  self.episodeSelectedIndex = index;
  for (NSUInteger i = 0; i < self.episodeRowViews.count; i++) {
    self.episodeRowViews[i].highlighted = ((NSInteger)i == index);
  }
  if (scroll) {
    [self.docView scrollRectToVisible:self.episodeRowViews[index].frame];
  }
}

- (void)pickEpisodeAtIndex:(NSInteger)index {
  if (index < 0 || index >= (NSInteger)self.episodes.count) return;
  NSDictionary *ep = self.episodes[index];
  int64_t epID = [ep[@"id"] isKindOfClass:[NSNumber class]] ? [ep[@"id"] longLongValue] : 0;
  if (epID <= 0) return;
  [self dismissWithOK:YES anime:self.pickedAnime episodeID:epID notifyGo:YES];
}

- (void)returnToResults {
  self.pickedAnime = nil;
  self.episodes = @[];
  self.episodeSelectedIndex = -1;
  self.errorInEpisodes = NO;
  self.episodesReqSeq++;  // 作废在途剧集请求
  if (self.animeResults.count > 0) {
    self.mode = NagareSpotlightModeResults;
    if (self.selectedIndex < 0 || self.selectedIndex >= (NSInteger)self.animeResults.count) {
      self.selectedIndex = 0;
    }
  } else {
    self.mode = NagareSpotlightModeIdle;
    self.selectedIndex = -1;
  }
  [self rebuildBody];
  [self focusInput];
}

- (void)triggerSearch {
  NSString *kw = [self.searchField.stringValue stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
  if (kw.length == 0) {
    self.lastSearchedQuery = @"";
    self.animeResults = @[];
    self.selectedIndex = -1;
    self.pickedAnime = nil;
    self.episodes = @[];
    self.mode = NagareSpotlightModeIdle;
    self.searchReqSeq++;
    [self rebuildBody];
    return;
  }
  self.lastSearchedQuery = kw;
  self.pickedAnime = nil;
  self.episodes = @[];
  self.errorMessage = nil;
  self.errorInEpisodes = NO;
  self.mode = NagareSpotlightModeSearching;
  uint64_t reqID = ++self.searchReqSeq;
  [self rebuildBody];
  nagareSpotlightSearch(self.token, reqID, (char *)kw.UTF8String);
}

- (void)openAnimeAtIndex:(NSInteger)index {
  if (index < 0 || index >= (NSInteger)self.animeResults.count) return;
  NSDictionary *item = self.animeResults[index];
  int64_t danID = [item[@"dandanAnimeId"] isKindOfClass:[NSNumber class]] ? [item[@"dandanAnimeId"] longLongValue] : 0;
  int bgmID = [item[@"bgmId"] isKindOfClass:[NSNumber class]] ? [item[@"bgmId"] intValue] : 0;
  NSString *title = [item[@"title"] isKindOfClass:[NSString class]] ? item[@"title"] : @"";
  if (danID <= 0 && bgmID <= 0) return;

  self.selectedIndex = index;
  self.pickedAnime = item;
  self.episodes = @[];
  self.errorMessage = nil;
  self.errorInEpisodes = YES;
  self.mode = NagareSpotlightModeLoadingEpisodes;
  uint64_t reqID = ++self.episodesReqSeq;
  [self rebuildBody];
  nagareSpotlightEpisodes(self.token, reqID, danID, bgmID, (char *)title.UTF8String);
}

- (void)applySearchResult:(uint64_t)reqID json:(NSString *)json err:(NSString *)err {
  if (self.dismissed || reqID != self.searchReqSeq) return;
  if (err.length > 0) {
    self.errorMessage = err;
    self.errorInEpisodes = NO;
    self.mode = NagareSpotlightModeError;
    [self rebuildBody];
    return;
  }
  NSArray *arr = @[];
  NSData *data = [json dataUsingEncoding:NSUTF8StringEncoding];
  if (data.length > 0) {
    id parsed = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
    if ([parsed isKindOfClass:[NSArray class]]) {
      arr = parsed;
    }
  }
  self.animeResults = arr;
  self.selectedIndex = arr.count > 0 ? 0 : -1;
  self.mode = NagareSpotlightModeResults;
  [self rebuildBody];
}

- (void)applyEpisodesResult:(uint64_t)reqID json:(NSString *)json err:(NSString *)err {
  if (self.dismissed || reqID != self.episodesReqSeq || !self.pickedAnime) return;
  if (err.length > 0) {
    self.errorMessage = err;
    self.errorInEpisodes = YES;
    self.mode = NagareSpotlightModeError;
    [self rebuildBody];
    return;
  }
  NSArray *arr = @[];
  NSData *data = [json dataUsingEncoding:NSUTF8StringEncoding];
  if (data.length > 0) {
    id parsed = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
    if ([parsed isKindOfClass:[NSArray class]]) {
      arr = parsed;
    }
  }
  self.episodes = arr;
  NSInteger initSel = arr.count > 0 ? 0 : -1;
  if (self.currentEpisodeID > 0) {
    for (NSUInteger i = 0; i < arr.count; i++) {
      NSDictionary *ep = arr[i];
      int64_t epID = [ep[@"id"] isKindOfClass:[NSNumber class]] ? [ep[@"id"] longLongValue] : 0;
      if (epID == self.currentEpisodeID) {
        initSel = (NSInteger)i;
        break;
      }
    }
  }
  self.episodeSelectedIndex = initSel;
  self.mode = NagareSpotlightModeEpisodes;
  [self rebuildBody];
  if (initSel > 0 && initSel < (NSInteger)self.episodeRowViews.count) {
    [self.docView scrollRectToVisible:self.episodeRowViews[initSel].frame];
  }
}

// 拦截输入框命令键（回车、ESC、上下箭头），绝不干扰中文拼音 IME 选词组合态。
- (BOOL)control:(NSControl *)control textView:(NSTextView *)textView doCommandBySelector:(SEL)sel {
  if ([textView hasMarkedText]) {
    return NO;
  }
  if (sel == @selector(insertTab:) || sel == @selector(insertBacktab:)) {
    return YES;
  }
  if (sel == @selector(cancelOperation:)) {
    [self dismissWithOK:NO anime:nil episodeID:0 notifyGo:YES];
    return YES;
  }
  if (sel == @selector(insertNewline:)) {
    NSString *cur = [self.searchField.stringValue stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if (self.mode == NagareSpotlightModeResults && self.selectedIndex >= 0 && cur.length > 0 &&
        [cur isEqualToString:self.lastSearchedQuery]) {
      [self openAnimeAtIndex:self.selectedIndex];
    } else if (self.mode == NagareSpotlightModeEpisodes && self.episodeSelectedIndex >= 0 && cur.length > 0 &&
               [cur isEqualToString:self.lastSearchedQuery]) {
      [self pickEpisodeAtIndex:self.episodeSelectedIndex];
    } else {
      [self triggerSearch];
    }
    return YES;
  }
  if (sel == @selector(moveDown:)) {
    if (self.mode == NagareSpotlightModeResults && self.animeResults.count > 0) {
      [self selectAnimeRow:self.selectedIndex + 1 scrollIntoView:YES];
      return YES;
    }
    if (self.mode == NagareSpotlightModeEpisodes && self.episodes.count > 0) {
      [self selectEpisodeRow:self.episodeSelectedIndex + 1 scrollIntoView:YES];
      return YES;
    }
  }
  if (sel == @selector(moveUp:)) {
    if (self.mode == NagareSpotlightModeResults && self.animeResults.count > 0) {
      [self selectAnimeRow:self.selectedIndex - 1 scrollIntoView:YES];
      return YES;
    }
    if (self.mode == NagareSpotlightModeEpisodes && self.episodes.count > 0) {
      [self selectEpisodeRow:self.episodeSelectedIndex - 1 scrollIntoView:YES];
      return YES;
    }
  }
  return NO;
}

- (void)dismissWithOK:(BOOL)ok anime:(NSDictionary *)anime episodeID:(int64_t)episodeID notifyGo:(BOOL)notifyGo {
  if (self.dismissed) return;
  self.dismissed = YES;
  self.searchField.delegate = nil;
  if (gSpotlight == self) {
    gSpotlight = nil;
  }
  gSpotlightActive = NO;
  [self.backdrop removeFromSuperview];
  self.backdrop = nil;
  self.shadowBox = nil;
  nagareRestoreFocus();

  if (notifyGo) {
    int64_t danID = 0;
    int bgmID = 0;
    NSString *title = @"";
    if (ok && anime) {
      danID = [anime[@"dandanAnimeId"] isKindOfClass:[NSNumber class]] ? [anime[@"dandanAnimeId"] longLongValue] : 0;
      bgmID = [anime[@"bgmId"] isKindOfClass:[NSNumber class]] ? [anime[@"bgmId"] intValue] : 0;
      title = [anime[@"title"] isKindOfClass:[NSString class]] ? anime[@"title"] : @"";
    }
    nagareSpotlightFinish(self.token, ok ? 1 : 0, danID, bgmID, (char *)title.UTF8String, ok ? episodeID : 0);
  }
}

@end

// ───────────────────────── 内部与 C 接口 ─────────────────────────

void nagareSpotlightDismissActive(void) {
  if (gSpotlight && !gSpotlight.dismissed) {
    [gSpotlight dismissWithOK:NO anime:nil episodeID:0 notifyGo:YES];
  }
  gSpotlightActive = NO;
}

void nagare_desktop_spotlight_open(uint64_t token, const char *initialJSON) {
  NSString *json = safeUTF8(initialJSON);
  nagareOnMain(^{
    if (isTokenCancelled(token)) {
      return;
    }
    if (NSApp == nil || ![NSApp isRunning] || gWin == nil || !gWin.isVisible || !gPlaying) {
      nagareSpotlightFinish(token, 0, 0, 0, "", 0);
      return;
    }
    if (gSpotlight != nil && !gSpotlight.dismissed) {
      [gSpotlight focusInput];
      nagareSpotlightFinish(token, 0, 0, 0, "", 0);
      return;
    }
    NagareSpotlightController *ctrl = [[NagareSpotlightController alloc] initWithToken:token initialJSON:json];
    gSpotlight = ctrl;
    [ctrl presentInWindow:gWin];
  });
}

void nagare_desktop_spotlight_search_result(uint64_t token, uint64_t reqID, const char *resultsJSON,
                                            const char *errMsg) {
  NSString *json = safeUTF8(resultsJSON);
  NSString *err = safeUTF8(errMsg);
  nagareOnMain(^{
    if (gSpotlight && !gSpotlight.dismissed && gSpotlight.token == token) {
      [gSpotlight applySearchResult:reqID json:json err:err];
    }
  });
}

void nagare_desktop_spotlight_episodes_result(uint64_t token, uint64_t reqID, const char *episodesJSON,
                                              const char *errMsg) {
  NSString *json = safeUTF8(episodesJSON);
  NSString *err = safeUTF8(errMsg);
  nagareOnMain(^{
    if (gSpotlight && !gSpotlight.dismissed && gSpotlight.token == token) {
      [gSpotlight applyEpisodesResult:reqID json:json err:err];
    }
  });
}

void nagare_desktop_spotlight_cancel(uint64_t token) {
  pthread_mutex_lock(&gSpotlightMu);
  if (token > gSpotlightMaxCancelled) {
    gSpotlightMaxCancelled = token;
  }
  pthread_mutex_unlock(&gSpotlightMu);

  nagareOnMain(^{
    if (gSpotlight && !gSpotlight.dismissed && gSpotlight.token == token) {
      [gSpotlight dismissWithOK:NO anime:nil episodeID:0 notifyGo:NO];
    }
  });
}

void nagare_desktop_spotlight_focus(void) {
  nagareOnMain(^{
    if (gSpotlight && !gSpotlight.dismissed) {
      [gSpotlight focusInput];
    }
  });
}
