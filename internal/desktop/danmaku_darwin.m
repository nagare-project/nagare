//go:build darwin && cgo && libmpv

// macOS 原生 60/120Hz CoreAnimation（WindowServer GPU 合成端 CABasicAnimation）+ CoreText 弹幕渲染叠层。
//
// 架构要点：
//   - 与 docs/player-ui.md「跨平台原生弹幕渲染协议（RenderPayload v1）」逐项对齐；
//   - 纯 C 算法核心（O(log N + K) 活跃窗口二分检索、严格防重叠过滤与 120 条同屏上限、
//     end <= start 防除零守卫、256 项 O(1) LRU 缓存、单调 uint64_t 代次栅栏、单调 PLL 时钟）同时供生产与单测复用；
//   - 滚动弹幕挂线性 CABasicAnimation（position.x: viewW -> -pointW）交由 WindowServer 独立实时渲染进程
//     在 GPU 合成阶段按硬件 60Hz/120Hz 精确插值：即使主线程正在执行 mpv_render_context_render() 也不会掉帧或抖动；
//   - 通过专用子容器 _animContainer 的 CAMediaTiming（speed/beginTime/timeOffset）实现暂停即定格、倍速与温和锁相无缝连续；
//   - 主线程仅运行轻量 33ms dispatch_source 定时器负责 80ms 提前预生成入场与离场回收，空闲时自动停表零耗电；
//   - CoreText 先黑色圆角描边（kCGTextStroke + kCGLineJoinRound）再彩色填充（kCGTextFill），
//     关闭字体亚像素平滑（CGContextSetShouldSmoothFonts(ctx, false)），按物理像素缩放光栅化。
#import <Cocoa/Cocoa.h>
#import <CoreText/CoreText.h>
#import <QuartzCore/QuartzCore.h>
#include <math.h>
#include <stdlib.h>
#include <string.h>
#include "desktop_darwin.h"
#include "desktop_internal_darwin.h"

// ───────────────────────── 纯 C 算法核心 ─────────────────────────

int nagare_danmaku_fence_accept(nagare_danmaku_fence *fence, uint64_t generation) {
  if (!fence || generation == 0) return 0;
  if (generation <= fence->applied_gen) return 0;
  fence->applied_gen = generation;
  return 1;
}

// ── 单调平滑播放时钟（PLL + 死区，消除 24Hz time-pos 锯齿回跳）──

static const double kClockDeadbandSec = 0.045;  // 覆盖完整 23.976fps 帧周期（41.7ms）与轻微派发延迟
static const double kClockHardSnapSec = 0.250;  // 超过 250ms 视为 Seek / 章节跳转 / 严重卡顿，立即硬对齐
static const double kClockPullGain = 0.5;       // 45~250ms 温和锁相增益
static const double kClockMinRateAdj = 0.95;    // 柔和追齐速率下限（-5%）
static const double kClockMaxRateAdj = 1.05;    // 柔和追齐速率上限（+5%）
static const double kClockMaxStepSec = 0.25;    // 防休眠唤醒瞬跳

static double danmakuClockRate(const nagare_danmaku_clock *clk) {
  if (!clk || clk->paused || clk->paused_for_cache || clk->seeking || clk->speed <= 0) return 0.0;
  double adj = (isfinite(clk->rate_adjust) && clk->rate_adjust > 0) ? clk->rate_adjust : 1.0;
  return clk->speed * adj;
}

// 计算给定宿主机时刻（允许略早于上次未来 VSync 扫描时刻 anchor_host）对应的预测媒体时间，用于无偏差计算 drift。
static double danmakuClockEval(const nagare_danmaku_clock *clk, double host_time) {
  if (!clk || !clk->has_time) return 0.0;
  double rate = danmakuClockRate(clk);
  if (rate <= 0 || !isfinite(host_time)) return clk->media_time;
  double dt = host_time - clk->anchor_host;
  if (dt > kClockMaxStepSec) dt = kClockMaxStepSec;
  if (dt < -kClockMaxStepSec) dt = -kClockMaxStepSec;
  return clk->media_time + dt * rate;
}

static void danmakuClockSnapshotAt(nagare_danmaku_clock *clk, double snap_host) {
  if (!clk || !clk->has_time || !isfinite(snap_host)) return;
  if (clk->last_sample_host > snap_host) {
    snap_host = clk->last_sample_host;
  }
  clk->media_time = danmakuClockEval(clk, snap_host);
  clk->anchor_host = snap_host;
  clk->last_sample_host = snap_host;
}

void nagare_danmaku_clock_reset(nagare_danmaku_clock *clk) {
  if (!clk) return;
  memset(clk, 0, sizeof(*clk));
  clk->speed = 1.0;
  clk->rate_adjust = 1.0;
}

void nagare_danmaku_clock_on_start_file(nagare_danmaku_clock *clk, double now_host) {
  if (!clk) return;
  clk->has_time = 0;
  clk->media_time = 0.0;
  clk->anchor_host = isfinite(now_host) ? now_host : 0.0;
  clk->last_sample_host = clk->anchor_host;
  clk->rate_adjust = 1.0;
}

double nagare_danmaku_clock_sample(nagare_danmaku_clock *clk, double sample_host) {
  if (!clk || !clk->has_time) return 0.0;
  double rate = danmakuClockRate(clk);
  if (rate <= 0) {
    return clk->media_time;
  }
  if (!isfinite(sample_host)) {
    return clk->media_time;
  }
  if (clk->last_sample_host > 0 && sample_host < clk->last_sample_host) {
    sample_host = clk->last_sample_host;
  }
  double step = sample_host - clk->anchor_host;
  if (step > 0) {
    if (step > kClockMaxStepSec) step = kClockMaxStepSec;
    clk->media_time += step * rate;
    clk->anchor_host = sample_host;
  }
  clk->last_sample_host = sample_host;
  return clk->media_time;
}

int nagare_danmaku_clock_update_time_pos(nagare_danmaku_clock *clk, double mpv_seconds, double now_host) {
  if (!clk || !isfinite(mpv_seconds) || !isfinite(now_host)) return 0;
  if (!clk->has_time || clk->paused || clk->paused_for_cache || clk->seeking || clk->speed <= 0) {
    clk->has_time = 1;
    clk->media_time = mpv_seconds;
    clk->anchor_host = now_host;
    clk->last_sample_host = now_host;
    clk->rate_adjust = 1.0;
    return 1;
  }

  double predicted = danmakuClockEval(clk, now_host);
  double drift = mpv_seconds - predicted;
  if (fabs(drift) >= kClockHardSnapSec) {
    clk->media_time = mpv_seconds;
    clk->anchor_host = now_host;
    clk->last_sample_host = now_host;
    clk->rate_adjust = 1.0;
    return 1;
  }

  double next_adj = 1.0;
  if (fabs(drift) > kClockDeadbandSec) {
    next_adj = 1.0 + drift * kClockPullGain;
    if (next_adj < kClockMinRateAdj) next_adj = kClockMinRateAdj;
    if (next_adj > kClockMaxRateAdj) next_adj = kClockMaxRateAdj;
  }
  if (fabs(next_adj - clk->rate_adjust) > 1e-6) {
    // 在 max(now_host, last_sample_host) 处重锚，保证下一帧 VSync C0 连续无跳变。
    danmakuClockSnapshotAt(clk, now_host);
    clk->rate_adjust = next_adj;
  }
  return 0;
}

void nagare_danmaku_clock_set_paused(nagare_danmaku_clock *clk, int paused, double now_host) {
  if (!clk || !isfinite(now_host)) return;
  int next = paused ? 1 : 0;
  if (clk->paused == next) return;
  if (next) {
    danmakuClockSnapshotAt(clk, now_host);
  } else if (clk->has_time) {
    clk->anchor_host = now_host;
    clk->last_sample_host = now_host;
    clk->rate_adjust = 1.0;
  }
  clk->paused = next;
}

void nagare_danmaku_clock_set_paused_for_cache(nagare_danmaku_clock *clk, int paused_for_cache, double now_host) {
  if (!clk || !isfinite(now_host)) return;
  int next = paused_for_cache ? 1 : 0;
  if (clk->paused_for_cache == next) return;
  if (next) {
    danmakuClockSnapshotAt(clk, now_host);
  } else if (clk->has_time) {
    clk->anchor_host = now_host;
    clk->last_sample_host = now_host;
    clk->rate_adjust = 1.0;
  }
  clk->paused_for_cache = next;
}

void nagare_danmaku_clock_set_seeking(nagare_danmaku_clock *clk, int seeking, double now_host) {
  if (!clk || !isfinite(now_host)) return;
  int next = seeking ? 1 : 0;
  if (clk->seeking == next) return;
  if (next) {
    danmakuClockSnapshotAt(clk, now_host);
  } else if (clk->has_time) {
    clk->anchor_host = now_host;
    clk->last_sample_host = now_host;
    clk->rate_adjust = 1.0;
  }
  clk->seeking = next;
}

void nagare_danmaku_clock_set_speed(nagare_danmaku_clock *clk, double speed, double now_host) {
  if (!clk || !isfinite(speed) || speed <= 0 || !isfinite(now_host)) return;
  if (fabs(clk->speed - speed) <= 1e-9) return;
  danmakuClockSnapshotAt(clk, now_host);
  clk->speed = speed;
  clk->rate_adjust = 1.0;
}

void nagare_danmaku_prepare_prefix_max_end(const nagare_danmaku_event_meta *events, size_t count,
                                           double *out_prefix_max_end) {
  if (!events || !out_prefix_max_end || count == 0) return;
  double running_max = -INFINITY;
  for (size_t i = 0; i < count; i++) {
    double s = events[i].start;
    double e = events[i].end;
    if (isfinite(s) && isfinite(e) && e > s && e > running_max) {
      running_max = e;
    }
    out_prefix_max_end[i] = running_max;
  }
}

size_t nagare_danmaku_select_active(const nagare_danmaku_event_meta *events, const double *prefix_max_end,
                                    size_t count, double t, size_t cap, size_t *out_indices) {
  if (!events || !out_indices || count == 0 || cap == 0 || !isfinite(t)) return 0;

  // 二分查找第一个 start > t 的位置 hi：所有可能活跃的事件都在 [0, hi) 内。
  size_t lo_hi = 0, hi = count;
  while (lo_hi < hi) {
    size_t mid = lo_hi + (hi - lo_hi) / 2;
    double s = events[mid].start;
    if (!isfinite(s) || s <= t) {
      lo_hi = mid + 1;
    } else {
      hi = mid;
    }
  }
  if (hi == 0) return 0;

  // 若已预计算单调不减的 prefix_max_end，二分查找第一个 prefix_max_end > t 的位置 lo，
  // 跳过所有结束时间早于等于 t 的前缀，实现 O(log N + K) 活跃窗口检索。
  size_t lo = 0;
  if (prefix_max_end) {
    size_t l = 0, r = hi;
    while (l < r) {
      size_t mid = l + (r - l) / 2;
      if (prefix_max_end[mid] <= t) {
        l = mid + 1;
      } else {
        r = mid;
      }
    }
    lo = l;
  }
  if (lo >= hi) return 0;

  size_t out_count = 0;
  // 严格防重叠：仅保留非溢出（overlapped == 0）的活跃弹幕，不在已有弹幕上强行堆叠。
  for (size_t i = lo; i < hi; i++) {
    const nagare_danmaku_event_meta *ev = &events[i];
    if (ev->overlapped) continue;
    if (!isfinite(ev->start) || !isfinite(ev->end) || ev->end <= ev->start) continue;
    if (ev->start <= t && t < ev->end) {
      out_indices[out_count++] = i;
      if (out_count >= cap) return out_count;
    }
  }

  return out_count;
}

int nagare_danmaku_scroll_x(double t, double start, double end, double canvas_w, double item_w, double *out_x) {
  if (!out_x) return 0;
  if (!isfinite(t) || !isfinite(start) || !isfinite(end) || !isfinite(canvas_w) || !isfinite(item_w)) return 0;
  if (end <= start) return 0;
  double progress = (t - start) / (end - start);
  *out_x = canvas_w - (canvas_w + item_w) * progress;
  return 1;
}

int nagare_danmaku_canvas_rect(double view_w, double view_h, double play_res_x, double play_res_y, double *out_scale,
                               double *out_offset_x, double *out_offset_y, double *out_canvas_w,
                               double *out_canvas_h) {
  if (!isfinite(view_w) || !isfinite(view_h) || !isfinite(play_res_x) || !isfinite(play_res_y)) return 0;
  if (view_w <= 0 || view_h <= 0 || play_res_x <= 0 || play_res_y <= 0) return 0;
  double sx = view_w / play_res_x;
  double sy = view_h / play_res_y;
  double scale = sx < sy ? sx : sy;
  if (scale <= 0 || !isfinite(scale)) return 0;
  double cw = play_res_x * scale;
  double ch = play_res_y * scale;
  double ox = (view_w - cw) * 0.5;
  double oy = (view_h - ch) * 0.5;
  if (ox < 0) ox = 0;
  if (oy < 0) oy = 0;
  if (out_scale) *out_scale = scale;
  if (out_offset_x) *out_offset_x = ox;
  if (out_offset_y) *out_offset_y = oy;
  if (out_canvas_w) *out_canvas_w = cw;
  if (out_canvas_h) *out_canvas_h = ch;
  return 1;
}

// ── 256 项有界 O(1) LRU 缓存（FNV-1a 哈希链 + 双向链表）──

typedef struct nagare_lru_node {
  char *key;
  uint64_t hash;
  void *value;
  double point_w;
  double point_h;
  struct nagare_lru_node *prev;
  struct nagare_lru_node *next;
  struct nagare_lru_node *hash_next;
} nagare_lru_node;

struct nagare_danmaku_lru {
  size_t capacity;
  size_t count;
  size_t bucket_count;
  nagare_lru_node **buckets;
  nagare_lru_node *head;  // MRU
  nagare_lru_node *tail;  // LRU
  nagare_danmaku_lru_release_fn release_fn;
  void *release_ctx;
};

static uint64_t fnv1a_hash(const char *s) {
  uint64_t h = 14695981039346656037ULL;
  const unsigned char *p = (const unsigned char *)s;
  while (*p) {
    h ^= (uint64_t)(*p++);
    h *= 1099511628211ULL;
  }
  return h;
}

static size_t next_pow2(size_t v) {
  size_t p = 16;
  while (p < v && p < ((size_t)1 << 20)) p <<= 1;
  return p;
}

static void lru_unlink_list(nagare_danmaku_lru *lru, nagare_lru_node *node) {
  if (node->prev) {
    node->prev->next = node->next;
  } else {
    lru->head = node->next;
  }
  if (node->next) {
    node->next->prev = node->prev;
  } else {
    lru->tail = node->prev;
  }
  node->prev = NULL;
  node->next = NULL;
}

static void lru_push_front(nagare_danmaku_lru *lru, nagare_lru_node *node) {
  node->prev = NULL;
  node->next = lru->head;
  if (lru->head) {
    lru->head->prev = node;
  } else {
    lru->tail = node;
  }
  lru->head = node;
}

static void lru_unlink_bucket(nagare_danmaku_lru *lru, nagare_lru_node *node) {
  size_t b = (size_t)(node->hash & (uint64_t)(lru->bucket_count - 1));
  nagare_lru_node **pp = &lru->buckets[b];
  while (*pp) {
    if (*pp == node) {
      *pp = node->hash_next;
      node->hash_next = NULL;
      return;
    }
    pp = &(*pp)->hash_next;
  }
}

static nagare_lru_node *lru_find(nagare_danmaku_lru *lru, const char *key, uint64_t hash) {
  size_t b = (size_t)(hash & (uint64_t)(lru->bucket_count - 1));
  nagare_lru_node *n = lru->buckets[b];
  while (n) {
    if (n->hash == hash && strcmp(n->key, key) == 0) return n;
    n = n->hash_next;
  }
  return NULL;
}

nagare_danmaku_lru *nagare_danmaku_lru_create(size_t capacity, nagare_danmaku_lru_release_fn release_fn,
                                              void *release_ctx) {
  if (capacity == 0) capacity = NAGARE_DANMAKU_CACHE_CAP;
  nagare_danmaku_lru *lru = calloc(1, sizeof(nagare_danmaku_lru));
  if (!lru) return NULL;
  lru->capacity = capacity;
  lru->bucket_count = next_pow2(capacity * 2);
  lru->buckets = calloc(lru->bucket_count, sizeof(nagare_lru_node *));
  if (!lru->buckets) {
    free(lru);
    return NULL;
  }
  lru->release_fn = release_fn;
  lru->release_ctx = release_ctx;
  return lru;
}

void nagare_danmaku_lru_clear(nagare_danmaku_lru *lru) {
  if (!lru) return;
  nagare_lru_node *n = lru->head;
  while (n) {
    nagare_lru_node *next = n->next;
    if (lru->release_fn && n->value) {
      lru->release_fn(n->value, lru->release_ctx);
    }
    free(n->key);
    free(n);
    n = next;
  }
  memset(lru->buckets, 0, lru->bucket_count * sizeof(nagare_lru_node *));
  lru->head = NULL;
  lru->tail = NULL;
  lru->count = 0;
}

void nagare_danmaku_lru_destroy(nagare_danmaku_lru *lru) {
  if (!lru) return;
  nagare_danmaku_lru_clear(lru);
  free(lru->buckets);
  free(lru);
}

size_t nagare_danmaku_lru_count(const nagare_danmaku_lru *lru) {
  return lru ? lru->count : 0;
}

int nagare_danmaku_lru_get(nagare_danmaku_lru *lru, const char *key, void **out_value, double *out_w, double *out_h) {
  if (!lru || !key) return 0;
  uint64_t h = fnv1a_hash(key);
  nagare_lru_node *n = lru_find(lru, key, h);
  if (!n) return 0;
  if (n != lru->head) {
    lru_unlink_list(lru, n);
    lru_push_front(lru, n);
  }
  if (out_value) *out_value = n->value;
  if (out_w) *out_w = n->point_w;
  if (out_h) *out_h = n->point_h;
  return 1;
}

int nagare_danmaku_lru_put(nagare_danmaku_lru *lru, const char *key, void *value, double point_w, double point_h) {
  if (!lru || !key) return 0;
  uint64_t h = fnv1a_hash(key);
  nagare_lru_node *existing = lru_find(lru, key, h);
  if (existing) {
    if (lru->release_fn && existing->value && existing->value != value) {
      lru->release_fn(existing->value, lru->release_ctx);
    }
    existing->value = value;
    existing->point_w = point_w;
    existing->point_h = point_h;
    if (existing != lru->head) {
      lru_unlink_list(lru, existing);
      lru_push_front(lru, existing);
    }
    return 1;
  }

  nagare_lru_node *node = calloc(1, sizeof(nagare_lru_node));
  if (!node) return 0;
  node->key = strdup(key);
  if (!node->key) {
    free(node);
    return 0;
  }
  node->hash = h;
  node->value = value;
  node->point_w = point_w;
  node->point_h = point_h;

  // 达到容量上限时淘汰队尾（LRU）并释放其资源。
  while (lru->count >= lru->capacity && lru->tail) {
    nagare_lru_node *victim = lru->tail;
    lru_unlink_list(lru, victim);
    lru_unlink_bucket(lru, victim);
    if (lru->release_fn && victim->value) {
      lru->release_fn(victim->value, lru->release_ctx);
    }
    free(victim->key);
    free(victim);
    lru->count--;
  }

  size_t b = (size_t)(h & (uint64_t)(lru->bucket_count - 1));
  node->hash_next = lru->buckets[b];
  lru->buckets[b] = node;
  lru_push_front(lru, node);
  lru->count++;
  return 1;
}

// ───────────────────────── CoreText 描边 + 填充光栅化 ─────────────────────────

static const double kDefaultPlayResX = 1920.0;
static const double kDefaultPlayResY = 1080.0;
static const double kDefaultFontSize = 48.0;
static const double kDefaultOpacity = 0.75;
static const double kBaseOutlineWidth = 1.8;  // 对齐 internal/danmaku/ass.go 的 Outline=1.8（相对 1080p）
static const size_t kMaxGlyphPixelWidth = 8192;
static const size_t kMaxGlyphPixelHeight = 2048;

static CGColorSpaceRef sharedSRGBColorSpace(void) {
  static CGColorSpaceRef cs = NULL;
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    if (!cs) cs = CGColorSpaceCreateDeviceRGB();
  });
  return cs;
}

static CTFontRef createDanmakuFont(NSString *fontName, CGFloat fontSize) {
  NSString *name = fontName.length > 0 ? fontName : @"PingFang SC";
  // 优先按字体族 + Medium 字重匹配（与 ASS Style Bold=-1 保持观感一致）。
  NSDictionary *traits = @{(__bridge NSString *)kCTFontWeightTrait : @(0.23)};
  NSDictionary *attrs = @{
    (__bridge NSString *)kCTFontFamilyNameAttribute : name,
    (__bridge NSString *)kCTFontTraitsAttribute : traits,
  };
  CTFontDescriptorRef desc = CTFontDescriptorCreateWithAttributes((__bridge CFDictionaryRef)attrs);
  CTFontRef font = NULL;
  if (desc) {
    font = CTFontCreateWithFontDescriptor(desc, fontSize, NULL);
    CFRelease(desc);
  }
  if (font) {
    CFStringRef resolvedFamily = CTFontCopyFamilyName(font);
    BOOL matched = resolvedFamily &&
                   [(__bridge NSString *)resolvedFamily caseInsensitiveCompare:name] == NSOrderedSame;
    if (resolvedFamily) CFRelease(resolvedFamily);
    if (!matched) {
      CFRelease(font);
      font = NULL;
    }
  }
  if (!font) {
    font = CTFontCreateWithName((__bridge CFStringRef)name, fontSize, NULL);
  }
  if (!font) {
    font = CTFontCreateUIFontForLanguage(kCTFontUIFontSystem, fontSize, NULL);
  }
  return font;
}

// 将单条弹幕按物理像素缩放光栅化为 CGImageRef（调用方获得 +1 所有权）。
// 绘制顺序：先黑色圆角描边（kCGTextStroke + kCGLineJoinRound），再彩色填充（kCGTextFill）盖在描边内半侧之上。
static CGImageRef rasterizeDanmakuGlyph(NSString *text, NSString *fontName, CGFloat fontSize, int colorRGB,
                                        CGFloat outlinePt, CGFloat backingScale, double *outPointW, double *outPointH,
                                        size_t *outPixelW, size_t *outPixelH) {
  if (text.length == 0 || fontSize <= 0 || backingScale <= 0) return NULL;

  CTFontRef font = createDanmakuFont(fontName, fontSize);
  if (!font) return NULL;

  NSDictionary *attrDict = @{
    (__bridge NSString *)kCTFontAttributeName : (__bridge id)font,
    (__bridge NSString *)kCTForegroundColorFromContextAttributeName : @YES,
  };
  NSAttributedString *attrStr = [[NSAttributedString alloc] initWithString:text attributes:attrDict];
  CTLineRef line = CTLineCreateWithAttributedString((__bridge CFAttributedStringRef)attrStr);
  CFRelease(font);
  if (!line) return NULL;

  CGFloat ascent = 0, descent = 0, leading = 0;
  double typoW = CTLineGetTypographicBounds(line, &ascent, &descent, &leading);
  CGRect glyphBounds = CTLineGetBoundsWithOptions(line, kCTLineBoundsUseGlyphPathBounds);

  CGFloat pad = ceil(outlinePt + 2.0);
  CGFloat leftOverflow = glyphBounds.origin.x < 0 ? -glyphBounds.origin.x : 0;
  CGFloat maxX = MAX((CGFloat)typoW, CGRectGetMaxX(glyphBounds));
  CGFloat rawW = maxX + leftOverflow + pad * 2.0;

  CGFloat bottomExtent = MAX(descent, glyphBounds.origin.y < 0 ? -glyphBounds.origin.y : 0);
  CGFloat topExtent = MAX(ascent, CGRectGetMaxY(glyphBounds));
  CGFloat rawH = topExtent + bottomExtent + pad * 2.0;

  size_t pixW = (size_t)ceil(rawW * backingScale);
  size_t pixH = (size_t)ceil(rawH * backingScale);
  if (pixW == 0 || pixH == 0) {
    CFRelease(line);
    return NULL;
  }
  if (pixW > kMaxGlyphPixelWidth) pixW = kMaxGlyphPixelWidth;
  if (pixH > kMaxGlyphPixelHeight) pixH = kMaxGlyphPixelHeight;

  CGColorSpaceRef cs = sharedSRGBColorSpace();
  CGBitmapInfo bitmapInfo = kCGImageAlphaPremultipliedFirst | kCGBitmapByteOrder32Host;
  CGContextRef ctx = CGBitmapContextCreate(NULL, pixW, pixH, 8, pixW * 4, cs, bitmapInfo);
  if (!ctx) {
    CFRelease(line);
    return NULL;
  }

  CGContextScaleCTM(ctx, backingScale, backingScale);
  CGContextSetAllowsAntialiasing(ctx, true);
  CGContextSetShouldAntialias(ctx, true);
  CGContextSetAllowsFontSmoothing(ctx, false);
  CGContextSetShouldSmoothFonts(ctx, false);
  CGContextSetAllowsFontSubpixelPositioning(ctx, true);
  CGContextSetShouldSubpixelPositionFonts(ctx, true);
  CGContextSetTextMatrix(ctx, CGAffineTransformIdentity);

  CGFloat originX = pad + leftOverflow;
  CGFloat baselineY = pad + bottomExtent;

  // 第一遍：黑色圆角描边（线宽 2 * outlinePt，内半侧随后被正文填充覆盖，外缘净宽恰好为 outlinePt）。
  CGContextSetTextDrawingMode(ctx, kCGTextStroke);
  CGContextSetLineWidth(ctx, outlinePt * 2.0);
  CGContextSetLineJoin(ctx, kCGLineJoinRound);
  CGContextSetMiterLimit(ctx, 2.0);
  CGContextSetRGBStrokeColor(ctx, 0.0, 0.0, 0.0, 1.0);
  CGContextSetTextPosition(ctx, originX, baselineY);
  CTLineDraw(line, ctx);

  // 第二遍：正文彩色填充覆于描边之上。
  CGFloat r = ((colorRGB >> 16) & 0xFF) / 255.0;
  CGFloat g = ((colorRGB >> 8) & 0xFF) / 255.0;
  CGFloat b = (colorRGB & 0xFF) / 255.0;
  CGContextSetTextDrawingMode(ctx, kCGTextFill);
  CGContextSetRGBFillColor(ctx, r, g, b, 1.0);
  CGContextSetTextPosition(ctx, originX, baselineY);
  CTLineDraw(line, ctx);

  CGImageRef img = CGBitmapContextCreateImage(ctx);
  CGContextRelease(ctx);
  CFRelease(line);

  if (img) {
    if (outPointW) *outPointW = (double)pixW / (double)backingScale;
    if (outPointH) *outPointH = (double)pixH / (double)backingScale;
    if (outPixelW) *outPixelW = pixW;
    if (outPixelH) *outPixelH = pixH;
  }
  return img;
}

static void releaseCGImageFromLRU(void *value, void *ctx) {
  (void)ctx;
  if (value) {
    CGImageRelease((CGImageRef)value);
  }
}

// ───────────────────────── RenderPayload v1 JSON 解析 ─────────────────────────

@interface NagareDanmakuPayload : NSObject {
 @public
  nagare_danmaku_event_meta *metas;
  double *prefixMaxEnd;
  size_t count;
}
@property(nonatomic, assign) double playResX;
@property(nonatomic, assign) double playResY;
@property(nonatomic, copy) NSString *fontName;
@property(nonatomic, assign) double fontSize;
@property(nonatomic, assign) double opacity;
@property(nonatomic, assign) BOOL visible;
@property(nonatomic, strong) NSArray<NSString *> *texts;
@end

@implementation NagareDanmakuPayload

- (void)dealloc {
  free(metas);
  free(prefixMaxEnd);
}

@end

static double readFiniteDouble(id obj, double fallback) {
  if (![obj isKindOfClass:[NSNumber class]]) return fallback;
  double v = [(NSNumber *)obj doubleValue];
  return isfinite(v) ? v : fallback;
}

static int readInt(id obj, int fallback) {
  if (![obj isKindOfClass:[NSNumber class]]) return fallback;
  return [(NSNumber *)obj intValue];
}

static BOOL readBool(id obj, BOOL fallback) {
  if (![obj isKindOfClass:[NSNumber class]]) return fallback;
  return [(NSNumber *)obj boolValue];
}

// 解析 RenderPayload v1 JSON；无效 JSON 或不支持的协议版本返回 nil 并写日志（绝不崩溃）。
static NagareDanmakuPayload *parseDanmakuPayloadJSON(NSData *data) {
  if (!data || data.length == 0) {
    nagareLog(@"弹幕载荷为空");
    return nil;
  }
  NSError *err = nil;
  id root = [NSJSONSerialization JSONObjectWithData:data options:0 error:&err];
  if (err || ![root isKindOfClass:[NSDictionary class]]) {
    nagareLog(@"弹幕载荷 JSON 解析失败：%@", err ? err.localizedDescription : @"根节点非对象");
    return nil;
  }
  NSDictionary *dict = root;

  id versionObj = dict[@"version"];
  if (versionObj && ![versionObj isKindOfClass:[NSNull class]]) {
    if (![versionObj isKindOfClass:[NSNumber class]]) {
      nagareLog(@"弹幕载荷 version 字段无效");
      return nil;
    }
    int ver = [(NSNumber *)versionObj intValue];
    if (ver != 0 && ver != 1) {
      nagareLog(@"弹幕载荷版本不支持：%d", ver);
      return nil;
    }
  }

  double playResX = readFiniteDouble(dict[@"playResX"], kDefaultPlayResX);
  double playResY = readFiniteDouble(dict[@"playResY"], kDefaultPlayResY);
  if (playResX <= 0) playResX = kDefaultPlayResX;
  if (playResY <= 0) playResY = kDefaultPlayResY;

  NSString *fontName = @"PingFang SC";
  double fontSize = kDefaultFontSize;
  double opacity = kDefaultOpacity;
  NSDictionary *styleDict = [dict[@"style"] isKindOfClass:[NSDictionary class]] ? dict[@"style"] : nil;
  if (styleDict) {
    if ([styleDict[@"fontName"] isKindOfClass:[NSString class]]) {
      NSString *fn = [(NSString *)styleDict[@"fontName"]
          stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
      if (fn.length > 0) fontName = fn;
    }
    double fs = readFiniteDouble(styleDict[@"fontSize"], kDefaultFontSize);
    if (fs > 0) fontSize = fs;
    double op = readFiniteDouble(styleDict[@"opacity"], kDefaultOpacity);
    if (op > 0) {
      opacity = op > 1.0 ? 1.0 : op;
    }
  }

  BOOL visible = readBool(dict[@"visible"], YES);

  id eventsObj = dict[@"events"];
  NSArray *eventsArr = nil;
  if (!eventsObj || [eventsObj isKindOfClass:[NSNull class]]) {
    eventsArr = @[];
  } else if ([eventsObj isKindOfClass:[NSArray class]]) {
    eventsArr = eventsObj;
  } else {
    nagareLog(@"弹幕载荷 events 字段非数组");
    return nil;
  }

  NagareDanmakuPayload *payload = [[NagareDanmakuPayload alloc] init];
  payload.playResX = playResX;
  payload.playResY = playResY;
  payload.fontName = fontName;
  payload.fontSize = fontSize;
  payload.opacity = opacity;
  payload.visible = visible;

  NSUInteger rawCount = eventsArr.count;
  if (rawCount == 0) {
    payload.texts = @[];
    return payload;
  }

  nagare_danmaku_event_meta *metas = calloc(rawCount, sizeof(nagare_danmaku_event_meta));
  NSMutableArray<NSString *> *texts = [NSMutableArray arrayWithCapacity:rawCount];
  if (!metas) {
    nagareLog(@"弹幕载荷内存分配失败");
    return nil;
  }

  size_t validCount = 0;
  BOOL isSorted = YES;
  double prevStart = -INFINITY;

  for (NSUInteger i = 0; i < rawCount; i++) {
    id item = eventsArr[i];
    if (![item isKindOfClass:[NSDictionary class]]) continue;
    NSDictionary *ev = item;

    NSString *text = [ev[@"text"] isKindOfClass:[NSString class]] ? ev[@"text"] : nil;
    if (text.length == 0) continue;

    double start = readFiniteDouble(ev[@"start"], NAN);
    double end = readFiniteDouble(ev[@"end"], NAN);
    if (!isfinite(start) || !isfinite(end) || end <= start) continue;

    int mode = readInt(ev[@"mode"], NAGARE_DANMAKU_MODE_SCROLL);
    if (mode != NAGARE_DANMAKU_MODE_BOTTOM && mode != NAGARE_DANMAKU_MODE_TOP) {
      mode = NAGARE_DANMAKU_MODE_SCROLL;
    }
    int color = readInt(ev[@"color"], 0xFFFFFF);
    if (color < 0 || color > 0xFFFFFF) color = 0xFFFFFF;
    int width = readInt(ev[@"width"], 0);
    int y = readInt(ev[@"y"], 0);
    int overlapped = readBool(ev[@"overlapped"], NO) ? 1 : 0;

    if (validCount > 0 && start < prevStart) {
      isSorted = NO;
    }
    prevStart = start;

    metas[validCount].start = start;
    metas[validCount].end = end;
    metas[validCount].mode = mode;
    metas[validCount].color = color;
    metas[validCount].width = width;
    metas[validCount].y = y;
    metas[validCount].overlapped = overlapped;
    [texts addObject:text];
    validCount++;
  }

  if (validCount == 0) {
    free(metas);
    payload.texts = @[];
    return payload;
  }

  // BuildRenderPayload 输出已按 start 升序；若外部输入乱序，做一次稳定排序确保二分查找前置条件恒成立。
  if (!isSorted) {
    NSMutableArray<NSNumber *> *order = [NSMutableArray arrayWithCapacity:validCount];
    for (size_t i = 0; i < validCount; i++) [order addObject:@(i)];
    [order sortWithOptions:NSSortStable
           usingComparator:^NSComparisonResult(NSNumber *a, NSNumber *b) {
             double sa = metas[a.unsignedLongValue].start;
             double sb = metas[b.unsignedLongValue].start;
             if (sa < sb) return NSOrderedAscending;
             if (sa > sb) return NSOrderedDescending;
             return NSOrderedSame;
           }];
    nagare_danmaku_event_meta *sortedMetas = calloc(validCount, sizeof(nagare_danmaku_event_meta));
    NSMutableArray<NSString *> *sortedTexts = [NSMutableArray arrayWithCapacity:validCount];
    if (sortedMetas) {
      for (size_t i = 0; i < validCount; i++) {
        size_t src = order[i].unsignedLongValue;
        sortedMetas[i] = metas[src];
        [sortedTexts addObject:texts[src]];
      }
      free(metas);
      metas = sortedMetas;
      texts = sortedTexts;
    }
  }

  double *prefixMaxEnd = calloc(validCount, sizeof(double));
  if (!prefixMaxEnd) {
    free(metas);
    nagareLog(@"弹幕载荷索引内存分配失败");
    return nil;
  }
  nagare_danmaku_prepare_prefix_max_end(metas, validCount, prefixMaxEnd);

  payload->metas = metas;
  payload->prefixMaxEnd = prefixMaxEnd;
  payload->count = validCount;
  payload.texts = texts;
  return payload;
}

// ───────────────────────── NagareDanmakuView（WindowServer GPU 合成端动画）─────────────────────────

static const uint64_t kSchedulerIntervalNs = 33ULL * NSEC_PER_MSEC;  // 轻量 30Hz 入场/回收调度，位移由 WindowServer 60/120Hz 驱动
static const uint64_t kSchedulerLeewayNs = 5ULL * NSEC_PER_MSEC;
static const double kScrollPreSpawnSec = 0.08;        // 提前 80ms 在右缘外预挂动画，确保严格在 ev->start 瞬时滑入视口
static const CFTimeInterval kContainerBaseTime = 10000.0;  // 保证所有 anim.beginTime 严格大于 0，避开 CA 哨兵值 0 / 负值陷阱
static NSString *const kScrollAnimKey = @"nagareScrollX";

static NSDictionary<NSString *, id<CAAction>> *disabledLayerActions(void) {
  static NSDictionary<NSString *, id<CAAction>> *actions = nil;
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    id nullAction = [NSNull null];
    actions = @{
      @"bounds" : nullAction,
      @"position" : nullAction,
      @"contents" : nullAction,
      @"contentsScale" : nullAction,
      @"opacity" : nullAction,
      @"hidden" : nullAction,
      @"sublayers" : nullAction,
      @"onOrderIn" : nullAction,
      @"onOrderOut" : nullAction,
      @"speed" : nullAction,
      @"beginTime" : nullAction,
      @"timeOffset" : nullAction,
    };
  });
  return actions;
}

@interface NagareDanmakuView : NSView {
  dispatch_source_t _schedulerTimer;
  nagare_danmaku_lru *_glyphCache;

  CALayer *_animContainer;  // 独立持有 CAMediaTiming（speed/beginTime/timeOffset），不受 AppKit 布局干扰
  CFTimeInterval _containerBeginTime;
  CFTimeInterval _containerTimeOffset;
  float _containerSpeed;

  CFMutableDictionaryRef _activeMap;  // key: (uintptr_t)(eventIndex + 1), value: CALayer*
  size_t _activeKeys[NAGARE_DANMAKU_MAX_ACTIVE];
  size_t _activeKeyCount;
  NSMutableArray<CALayer *> *_layerPool;

  nagare_danmaku_clock _clock;

  BOOL _visible;
  CGFloat _lastBackingScale;
  CGFloat _lastCanvasScale;
  CGFloat _lastViewW;
  CGFloat _lastViewH;
  NagareDanmakuPayload *_payload;
}

- (void)applyPayloadJSONData:(NSData *)data;
- (void)applyVisible:(BOOL)visible;
- (void)clearDanmaku;
- (void)resetSession;
- (void)sessionStarted;
- (void)onStartFile;
- (void)videoShown;
- (void)updateTimePos:(double)seconds;
- (void)updatePaused:(BOOL)paused;
- (void)updateSpeed:(double)speed;
- (void)updateSeeking:(BOOL)seeking;
- (void)updatePausedForCache:(BOOL)pausedForCache;
- (void)handleScreenChange;
- (void)handleBackingPropertiesChange;
- (void)handleOcclusionChange;
@end

@implementation NagareDanmakuView

- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (self) {
    self.wantsLayer = YES;
    _glyphCache = nagare_danmaku_lru_create(NAGARE_DANMAKU_CACHE_CAP, releaseCGImageFromLRU, NULL);
    _activeMap = CFDictionaryCreateMutable(kCFAllocatorDefault, NAGARE_DANMAKU_MAX_ACTIVE, NULL,
                                           &kCFTypeDictionaryValueCallBacks);
    _layerPool = [NSMutableArray arrayWithCapacity:NAGARE_DANMAKU_MAX_ACTIVE];
    nagare_danmaku_clock_reset(&_clock);
    _visible = YES;
    _lastBackingScale = 1.0;
    _lastCanvasScale = 0;
    _lastViewW = frame.size.width;
    _lastViewH = frame.size.height;

    CALayer *root = self.layer;
    root.geometryFlipped = YES;
    root.masksToBounds = YES;
    root.allowsGroupOpacity = NO;
    root.backgroundColor = NSColor.clearColor.CGColor;
    root.actions = disabledLayerActions();

    _animContainer = [CALayer layer];
    // self.layer 已通过 isFlipped/geometryFlipped 设为左上角原点；子容器不得再设 geometryFlipped=YES，
    // 否则会二次翻转回左下角原点导致弹幕从底边向上排布。
    _animContainer.geometryFlipped = NO;
    _animContainer.masksToBounds = YES;
    _animContainer.allowsGroupOpacity = NO;
    _animContainer.backgroundColor = NSColor.clearColor.CGColor;
    _animContainer.actions = disabledLayerActions();
    _animContainer.frame = root.bounds;
    CFTimeInterval now = [self parentHostTime];
    _containerBeginTime = now;
    _containerTimeOffset = kContainerBaseTime;
    _containerSpeed = 0.0f;
    _animContainer.beginTime = now;
    _animContainer.timeOffset = kContainerBaseTime;
    _animContainer.speed = 0.0f;
    [root addSublayer:_animContainer];
  }
  return self;
}

- (void)dealloc {
  [self stopScheduler];
  [self recycleAllActiveLayers];
  if (_activeMap) {
    CFRelease(_activeMap);
    _activeMap = NULL;
  }
  if (_glyphCache) {
    nagare_danmaku_lru_destroy(_glyphCache);
    _glyphCache = NULL;
  }
}

- (CALayer *)makeBackingLayer {
  CALayer *layer = [CALayer layer];
  layer.geometryFlipped = YES;
  layer.masksToBounds = YES;
  layer.allowsGroupOpacity = NO;
  layer.backgroundColor = NSColor.clearColor.CGColor;
  layer.actions = disabledLayerActions();
  return layer;
}

// 翻转坐标系：Y=0 在顶边，与 1920x1080 弹幕逻辑坐标一致。
- (BOOL)isFlipped {
  return YES;
}

// 100% 穿透点击、拖动、悬停、右键与滚轮到下层 gVideo。
- (NSView *)hitTest:(NSPoint)point {
  (void)point;
  return nil;
}

- (BOOL)acceptsFirstResponder {
  return NO;
}

- (CGFloat)currentBackingScale {
  CGFloat s = self.window ? self.window.backingScaleFactor : 0;
  if (s <= 0) s = [NSScreen mainScreen].backingScaleFactor;
  return s > 0 ? s : 1.0;
}

- (CGFloat)currentCanvasScale {
  NSRect b = self.bounds;
  if (b.size.width <= 0 || b.size.height <= 0) return 0;
  double resX = _payload ? _payload.playResX : kDefaultPlayResX;
  double resY = _payload ? _payload.playResY : kDefaultPlayResY;
  CGFloat sx = b.size.width / (CGFloat)resX;
  CGFloat sy = b.size.height / (CGFloat)resY;
  return MIN(sx, sy);
}

// ── 容器 CAMediaTiming 管理（WindowServer 实时插值基准）──

- (CFTimeInterval)parentHostTime {
  CALayer *root = self.layer;
  if (root && root.superlayer) {
    return [root convertTime:CACurrentMediaTime() fromLayer:nil];
  }
  return CACurrentMediaTime();
}

- (CFTimeInterval)containerLocalTimeAtHost:(CFTimeInterval)hostNow {
  return (hostNow - _containerBeginTime) * (double)_containerSpeed + _containerTimeOffset;
}

- (void)resetContainerTimingAtHost:(CFTimeInterval)hostNow rate:(float)newRate {
  _containerBeginTime = hostNow;
  _containerTimeOffset = kContainerBaseTime;
  _containerSpeed = newRate;
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  _animContainer.beginTime = hostNow;
  _animContainer.timeOffset = kContainerBaseTime;
  _animContainer.speed = newRate;
  [CATransaction commit];
}

- (void)syncContainerRateAtHost:(CFTimeInterval)hostNow {
  float wantRate = [self shouldAnimate] ? (float)danmakuClockRate(&_clock) : 0.0f;
  if (fabsf(wantRate - _containerSpeed) <= 1e-4f) return;
  CFTimeInterval localNow = [self containerLocalTimeAtHost:hostNow];
  _containerTimeOffset = localNow;
  _containerBeginTime = hostNow;
  _containerSpeed = wantRate;
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  _animContainer.beginTime = hostNow;
  _animContainer.timeOffset = localNow;
  _animContainer.speed = wantRate;
  [CATransaction commit];
}

- (void)viewDidMoveToWindow {
  [super viewDidMoveToWindow];
  if (!self.window) {
    [self updatePlaybackRunState];
    return;
  }
  [self handleBackingPropertiesChange];
  [self updatePlaybackRunState];
}

- (void)viewDidChangeBackingProperties {
  [super viewDidChangeBackingProperties];
  [self handleBackingPropertiesChange];
}

- (void)layout {
  [super layout];
  NSRect bounds = self.bounds;
  if (!CGRectEqualToRect(_animContainer.frame, bounds)) {
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    _animContainer.frame = bounds;
    [CATransaction commit];
  }
}

- (void)setFrameSize:(NSSize)newSize {
  [super setFrameSize:newSize];
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  _animContainer.frame = self.bounds;
  [CATransaction commit];

  CGFloat newCanvasScale = [self currentCanvasScale];
  BOOL scaleChanged = newCanvasScale > 0 && fabs(newCanvasScale - _lastCanvasScale) > 0.001;
  BOOL sizeChanged = fabs(newSize.width - _lastViewW) > 0.5 || fabs(newSize.height - _lastViewH) > 0.5;
  _lastViewW = newSize.width;
  _lastViewH = newSize.height;
  if (scaleChanged) {
    _lastCanvasScale = newCanvasScale;
    [self flushGlyphCacheAndActiveLayers];
  } else if (sizeChanged) {
    // 视口宽度变化（例如切宽屏/全屏）：重建滚动动画的 fromValue/toValue 跨度。
    [self recycleAllActiveLayers];
  }
  if ((scaleChanged || sizeChanged) && _visible && !self.hidden && _payload && _payload->count > 0) {
    [self syncActiveLayers];
  }
}

// ── 轻量调度定时器生命周期（空闲时停表零耗电）──

- (BOOL)shouldAnimate {
  if (!_visible || self.hidden) return NO;
  if (!_payload || _payload->count == 0 || !_clock.has_time) return NO;
  if (_clock.paused || _clock.paused_for_cache || _clock.seeking) return NO;
  NSWindow *win = self.window;
  if (!win || !win.isVisible || win.isMiniaturized) return NO;
  if ((win.occlusionState & NSWindowOcclusionStateVisible) == 0) return NO;
  return YES;
}

- (void)startScheduler {
  if (_schedulerTimer) return;
  dispatch_source_t timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, dispatch_get_main_queue());
  if (!timer) return;
  dispatch_source_set_timer(timer, dispatch_time(DISPATCH_TIME_NOW, (int64_t)kSchedulerIntervalNs),
                            kSchedulerIntervalNs, kSchedulerLeewayNs);
  __weak NagareDanmakuView *weakSelf = self;
  dispatch_source_set_event_handler(timer, ^{
    NagareDanmakuView *strongSelf = weakSelf;
    if (!strongSelf) return;
    if (![strongSelf shouldAnimate]) {
      [strongSelf updatePlaybackRunState];
      return;
    }
    [strongSelf syncActiveLayers];
  });
  _schedulerTimer = timer;
  dispatch_resume(timer);
}

- (void)stopScheduler {
  if (_schedulerTimer) {
    dispatch_source_cancel(_schedulerTimer);
    _schedulerTimer = nil;
  }
}

- (void)updatePlaybackRunState {
  CFTimeInterval hostNow = [self parentHostTime];
  [self syncContainerRateAtHost:hostNow];
  if ([self shouldAnimate]) {
    [self startScheduler];
  } else {
    [self stopScheduler];
    if (!_visible || self.hidden || !_payload || _payload->count == 0) {
      [self recycleAllActiveLayers];
    }
  }
}

// ── 图层池与缓存清理 ──

- (void)recycleLayer:(CALayer *)layer {
  if (!layer) return;
  [layer removeAllAnimations];
  [layer removeFromSuperlayer];
  layer.contents = nil;
  if (_layerPool.count < NAGARE_DANMAKU_MAX_ACTIVE) {
    [_layerPool addObject:layer];
  }
}

- (void)recycleAllActiveLayers {
  if (_activeKeyCount == 0 && (!_activeMap || CFDictionaryGetCount(_activeMap) == 0)) return;
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  for (size_t i = 0; i < _activeKeyCount; i++) {
    const void *key = (const void *)(uintptr_t)(_activeKeys[i] + 1);
    CALayer *layer = (__bridge CALayer *)CFDictionaryGetValue(_activeMap, key);
    if (layer) {
      [self recycleLayer:layer];
    }
  }
  if (_activeMap) CFDictionaryRemoveAllValues(_activeMap);
  _activeKeyCount = 0;
  [CATransaction commit];
}

- (void)flushGlyphCacheAndActiveLayers {
  [self recycleAllActiveLayers];
  if (_glyphCache) {
    nagare_danmaku_lru_clear(_glyphCache);
  }
}

- (CALayer *)acquireLayer {
  CALayer *layer = _layerPool.lastObject;
  if (layer) {
    [_layerPool removeLastObject];
    return layer;
  }
  layer = [CALayer layer];
  layer.anchorPoint = CGPointZero;
  layer.opaque = NO;
  layer.actions = disabledLayerActions();
  return layer;
}

// ── 核心入场/回收同步（已入场滚动层零改动，位移全程由 WindowServer GPU 60/120Hz 驱动）──

- (void)syncActiveLayers {
  if (!_visible || self.hidden || !_payload || _payload->count == 0 || !_clock.has_time) {
    [self recycleAllActiveLayers];
    return;
  }

  NSRect bounds = self.bounds;
  if (bounds.size.width <= 0 || bounds.size.height <= 0) return;

  if (!CGRectEqualToRect(_animContainer.frame, bounds)) {
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    _animContainer.frame = bounds;
    [CATransaction commit];
  }

  CGFloat backingScale = [self currentBackingScale];
  if (fabs(backingScale - _lastBackingScale) > 0.01) {
    _lastBackingScale = backingScale;
    self.layer.contentsScale = backingScale;
    _animContainer.contentsScale = backingScale;
    [self flushGlyphCacheAndActiveLayers];
  }

  double canvasScaleD = 0, canvasOffsetX = 0, canvasOffsetY = 0, canvasW = 0, canvasH = 0;
  if (!nagare_danmaku_canvas_rect(bounds.size.width, bounds.size.height, _payload.playResX, _payload.playResY,
                                  &canvasScaleD, &canvasOffsetX, &canvasOffsetY, &canvasW, &canvasH)) {
    return;
  }
  (void)canvasH;
  CGFloat canvasScale = (CGFloat)canvasScaleD;
  if (fabs(canvasScale - _lastCanvasScale) > 0.001) {
    _lastCanvasScale = canvasScale;
    [self flushGlyphCacheAndActiveLayers];
  }

  CFTimeInterval hostNow = [self parentHostTime];
  [self syncContainerRateAtHost:hostNow];
  double t = nagare_danmaku_clock_sample(&_clock, hostNow);
  CFTimeInterval localNow = [self containerLocalTimeAtHost:hostNow];

  size_t newActive[NAGARE_DANMAKU_MAX_ACTIVE];
  size_t newCount = nagare_danmaku_select_active(_payload->metas, _payload->prefixMaxEnd, _payload->count, t,
                                                 NAGARE_DANMAKU_MAX_ACTIVE, newActive);

  // 播放中提前 80ms 预生成即将入场的滚动弹幕（藏在 viewW 右缘外，由 masksToBounds 裁剪），
  // 让 WindowServer 在精确 ev->start 瞬时零延迟滑入屏幕。
  double clockRate = danmakuClockRate(&_clock);
  if (clockRate > 0 && newCount < NAGARE_DANMAKU_MAX_ACTIVE) {
    double lookaheadEnd = t + kScrollPreSpawnSec * clockRate;
    size_t lo = 0, hi = _payload->count;
    while (lo < hi) {
      size_t mid = lo + (hi - lo) / 2;
      if (_payload->metas[mid].start <= t) {
        lo = mid + 1;
      } else {
        hi = mid;
      }
    }
    for (size_t i = lo; i < _payload->count && newCount < NAGARE_DANMAKU_MAX_ACTIVE; i++) {
      const nagare_danmaku_event_meta *ev = &_payload->metas[i];
      if (ev->start > lookaheadEnd) break;
      if (ev->mode != NAGARE_DANMAKU_MODE_SCROLL) continue;
      if (ev->overlapped) continue;
      if (!isfinite(ev->end) || ev->end <= ev->start) continue;
      newActive[newCount++] = i;
    }
  }

  // 栈上 256 槽开放寻址集合：O(1) 判定旧活跃弹幕是否已离场，零堆分配。
  size_t setSlots[256];
  memset(setSlots, 0, sizeof(setSlots));
  for (size_t i = 0; i < newCount; i++) {
    size_t val = newActive[i] + 1;
    size_t slot = (val * 2654435761U) & 255U;
    while (setSlots[slot] != 0 && setSlots[slot] != val) {
      slot = (slot + 1) & 255U;
    }
    setSlots[slot] = val;
  }

  // 快速路径：若本轮既无新入场也无离场，直接返回，零 CATransaction 提交。
  BOOL hasWork = NO;
  for (size_t i = 0; i < _activeKeyCount; i++) {
    size_t val = _activeKeys[i] + 1;
    size_t slot = (val * 2654435761U) & 255U;
    BOOL present = NO;
    while (setSlots[slot] != 0) {
      if (setSlots[slot] == val) {
        present = YES;
        break;
      }
      slot = (slot + 1) & 255U;
    }
    if (!present) {
      hasWork = YES;
      break;
    }
  }
  if (!hasWork) {
    for (size_t i = 0; i < newCount; i++) {
      const void *key = (const void *)(uintptr_t)(newActive[i] + 1);
      if (!CFDictionaryGetValue(_activeMap, key)) {
        hasWork = YES;
        break;
      }
    }
  }
  if (!hasWork) return;

  CGFloat scaledFontSize = MAX(4.0, (CGFloat)_payload.fontSize * canvasScale);
  CGFloat baseOutline = MIN((CGFloat)kBaseOutlineWidth, (CGFloat)_payload.fontSize * 0.045);
  CGFloat outlinePt = MAX(0.6, baseOutline * canvasScale);
  float layerOpacity = (float)_payload.opacity;
  double viewW = bounds.size.width;
  NSString *fontName = _payload.fontName;
  NSUInteger fontNameLen = fontName.length;
  CAMediaTimingFunction *linearTiming = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionLinear];

  [CATransaction begin];
  [CATransaction setDisableActions:YES];

  // 1. 回收已离场的图层。
  for (size_t i = 0; i < _activeKeyCount; i++) {
    size_t idx = _activeKeys[i];
    size_t val = idx + 1;
    size_t slot = (val * 2654435761U) & 255U;
    BOOL present = NO;
    while (setSlots[slot] != 0) {
      if (setSlots[slot] == val) {
        present = YES;
        break;
      }
      slot = (slot + 1) & 255U;
    }
    if (!present) {
      const void *key = (const void *)(uintptr_t)val;
      CALayer *layer = (__bridge CALayer *)CFDictionaryGetValue(_activeMap, key);
      if (layer) {
        [self recycleLayer:layer];
        CFDictionaryRemoveValue(_activeMap, key);
      }
    }
  }

  // 2. 仅为新入场弹幕创建图层并挂 GPU 动画；已入场图层完全不动，交由 WindowServer 平滑推进。
  size_t nextCount = 0;
  for (size_t i = 0; i < newCount; i++) {
    size_t idx = newActive[i];
    const nagare_danmaku_event_meta *ev = &_payload->metas[idx];
    const void *key = (const void *)(uintptr_t)(idx + 1);
    CALayer *layer = (__bridge CALayer *)CFDictionaryGetValue(_activeMap, key);

    if (layer) {
      _activeKeys[nextCount++] = idx;
      continue;
    }

    double dur = ev->end - ev->start;
    if (!isfinite(dur) || dur <= 0) continue;

    double pointW = 0, pointH = 0;
    NSString *text = _payload.texts[idx];
    NSString *cacheKey = [NSString stringWithFormat:@"%06x|%.2f|%.2f|%lu:%@|%@", ev->color, (double)scaledFontSize,
                                                    (double)backingScale, (unsigned long)fontNameLen, fontName, text];
    const char *cKey = cacheKey.UTF8String;
    void *cachedVal = NULL;
    CGImageRef img = NULL;
    BOOL ownsImg = NO;

    if (cKey && nagare_danmaku_lru_get(_glyphCache, cKey, &cachedVal, &pointW, &pointH)) {
      img = (CGImageRef)cachedVal;
    } else {
      img = rasterizeDanmakuGlyph(text, fontName, scaledFontSize, ev->color, outlinePt, backingScale, &pointW, &pointH,
                                  NULL, NULL);
      if (!img) continue;
      if (!cKey || !nagare_danmaku_lru_put(_glyphCache, cKey, (void *)img, pointW, pointH)) {
        ownsImg = YES;
      }
    }

    layer = [self acquireLayer];
    layer.contents = (__bridge id)img;
    layer.contentsScale = backingScale;
    layer.bounds = CGRectMake(0, 0, (CGFloat)pointW, (CGFloat)pointH);
    layer.opacity = layerOpacity;
    if (ownsImg) {
      CGImageRelease(img);
    }

    double top = canvasOffsetY + (double)ev->y * canvasScaleD;
    if (ev->mode == NAGARE_DANMAKU_MODE_TOP) {
      double left = canvasOffsetX + (canvasW - pointW) * 0.5;
      layer.position =
          CGPointMake(round((CGFloat)left * backingScale) / backingScale, round((CGFloat)top * backingScale) / backingScale);
    } else if (ev->mode == NAGARE_DANMAKU_MODE_BOTTOM) {
      double left = canvasOffsetX + (canvasW - pointW) * 0.5;
      top = canvasOffsetY + (double)ev->y * canvasScaleD - pointH;
      layer.position =
          CGPointMake(round((CGFloat)left * backingScale) / backingScale, round((CGFloat)top * backingScale) / backingScale);
    } else {
      CGFloat posY = round((CGFloat)top * backingScale) / backingScale;
      double curX = viewW;
      nagare_danmaku_scroll_x(t, ev->start, ev->end, viewW, pointW, &curX);
      layer.position = CGPointMake((CGFloat)curX, posY);

      CABasicAnimation *anim = [CABasicAnimation animationWithKeyPath:@"position.x"];
      anim.fromValue = @(viewW);
      anim.toValue = @(-pointW);
      anim.duration = dur;
      anim.timingFunction = linearTiming;
      anim.fillMode = kCAFillModeBoth;
      anim.removedOnCompletion = NO;
      CFTimeInterval animBegin = localNow + (ev->start - t);
      if (animBegin < 1.0) animBegin = 1.0;
      anim.beginTime = animBegin;
      [layer addAnimation:anim forKey:kScrollAnimKey];
    }

    [_animContainer addSublayer:layer];
    CFDictionarySetValue(_activeMap, key, (__bridge const void *)layer);
    _activeKeys[nextCount++] = idx;
  }
  _activeKeyCount = nextCount;

  [CATransaction commit];
}

// ── 外部状态与生命周期更新（主线程）──

- (void)applyPayloadJSONData:(NSData *)data {
  NagareDanmakuPayload *parsed = parseDanmakuPayloadJSON(data);
  if (!parsed) {
    // 非法 JSON：安全清空，绝不崩溃。
    [self clearDanmaku];
    return;
  }
  [self recycleAllActiveLayers];
  _payload = parsed;
  _visible = parsed.visible;
  _lastCanvasScale = [self currentCanvasScale];
  [self updatePlaybackRunState];
  if (_visible && !self.hidden && _payload->count > 0) {
    [self syncActiveLayers];
  }
}

- (void)applyVisible:(BOOL)visible {
  if (_visible == visible) return;
  _visible = visible;
  [self updatePlaybackRunState];
  if (_visible && !self.hidden && _payload && _payload->count > 0) {
    [self syncActiveLayers];
  }
}

- (void)clearDanmaku {
  [self stopScheduler];
  _payload = nil;
  [self syncContainerRateAtHost:[self parentHostTime]];
  [self flushGlyphCacheAndActiveLayers];
}

- (void)resetSession {
  [self stopScheduler];
  _payload = nil;
  nagare_danmaku_clock_reset(&_clock);
  [self resetContainerTimingAtHost:[self parentHostTime] rate:0.0f];
  [self flushGlyphCacheAndActiveLayers];
}

- (void)sessionStarted {
  nagare_danmaku_clock_reset(&_clock);
  [self resetContainerTimingAtHost:[self parentHostTime] rate:0.0f];
  [self updatePlaybackRunState];
}

// 窗口内切集（MPV_EVENT_START_FILE）：复位时钟锚点，避免新集弹幕在首个 time-pos 到来前误按上集末尾时间戳渲染。
- (void)onStartFile {
  CFTimeInterval hostNow = [self parentHostTime];
  nagare_danmaku_clock_on_start_file(&_clock, hostNow);
  [self recycleAllActiveLayers];
  [self resetContainerTimingAtHost:hostNow rate:0.0f];
  [self updatePlaybackRunState];
}

- (void)videoShown {
  [self updatePlaybackRunState];
  if (_visible && !self.hidden && _payload && _payload->count > 0) {
    [self syncActiveLayers];
  }
}

- (void)updateTimePos:(double)seconds {
  if (!isfinite(seconds)) return;
  CFTimeInterval hostNow = [self parentHostTime];
  int hardSnapped = nagare_danmaku_clock_update_time_pos(&_clock, seconds, hostNow);
  if (hardSnapped) {
    // 首次同步、Seek 硬对齐、或暂停/缓冲/拖动：重建当前窗口内图层动画到精确位置。
    [self recycleAllActiveLayers];
    [self resetContainerTimingAtHost:hostNow rate:[self shouldAnimate] ? (float)danmakuClockRate(&_clock) : 0.0f];
    [self updatePlaybackRunState];
    if (_visible && !self.hidden && _payload && _payload->count > 0) {
      [self syncActiveLayers];
    }
  } else {
    // 正常播放中若有温和锁相微调（±5%），直接平滑同步容器 speed，零重排零跳动。
    [self syncContainerRateAtHost:hostNow];
  }
}

- (void)updatePaused:(BOOL)paused {
  nagare_danmaku_clock_set_paused(&_clock, paused ? 1 : 0, [self parentHostTime]);
  [self updatePlaybackRunState];
}

- (void)updateSpeed:(double)speed {
  CFTimeInterval hostNow = [self parentHostTime];
  nagare_danmaku_clock_set_speed(&_clock, speed, hostNow);
  [self syncContainerRateAtHost:hostNow];
}

- (void)updateSeeking:(BOOL)seeking {
  BOOL wasSeeking = _clock.seeking != 0;
  nagare_danmaku_clock_set_seeking(&_clock, seeking ? 1 : 0, [self parentHostTime]);
  [self updatePlaybackRunState];
  if (wasSeeking && !seeking && _visible && !self.hidden && _payload && _payload->count > 0) {
    [self recycleAllActiveLayers];
    [self syncActiveLayers];
  }
}

- (void)updatePausedForCache:(BOOL)pausedForCache {
  nagare_danmaku_clock_set_paused_for_cache(&_clock, pausedForCache ? 1 : 0, [self parentHostTime]);
  [self updatePlaybackRunState];
}

- (void)handleScreenChange {
  [self handleBackingPropertiesChange];
}

- (void)handleBackingPropertiesChange {
  CGFloat scale = [self currentBackingScale];
  if (fabs(scale - _lastBackingScale) > 0.01) {
    _lastBackingScale = scale;
    self.layer.contentsScale = scale;
    _animContainer.contentsScale = scale;
    // 屏幕 DPI 变化（1x <-> 2x）：清空整份 256 项 CGImage LRU 缓存，确保文字按新物理缩放清晰重绘。
    [self flushGlyphCacheAndActiveLayers];
    if (_visible && !self.hidden && _payload && _payload->count > 0) {
      [self syncActiveLayers];
    }
  }
}

- (void)handleOcclusionChange {
  [self updatePlaybackRunState];
  if ([self shouldAnimate]) {
    [self syncActiveLayers];
  }
}

- (int)overlappedActiveCountForTest {
  int count = 0;
  if (_payload) {
    for (size_t i = 0; i < _activeKeyCount; i++) {
      size_t idx = _activeKeys[i];
      if (idx < _payload->count && _payload->metas[idx].overlapped) {
        count++;
      }
    }
  }
  return count;
}

@end

// ───────────────────────── 主线程全局实例与 C 桥接 ─────────────────────────

static NagareDanmakuView *gDanmakuView;        // 仅主线程读写
static nagare_danmaku_fence gDanmakuFence;    // 仅主线程读写
static NSData *gPendingDanmakuJSON;           // 窗口尚未创建时暂存的载荷（仅主线程读写）
static BOOL gHasPendingVisible;               // 仅主线程读写
static BOOL gPendingVisible;                  // 仅主线程读写

NSView *nagareMakeDanmakuView(NSRect frame) {
  gDanmakuView = [[NagareDanmakuView alloc] initWithFrame:frame];
  if (gPendingDanmakuJSON) {
    [gDanmakuView applyPayloadJSONData:gPendingDanmakuJSON];
    gPendingDanmakuJSON = nil;
  }
  if (gHasPendingVisible) {
    [gDanmakuView applyVisible:gPendingVisible];
    gHasPendingVisible = NO;
  }
  return gDanmakuView;
}

void nagareDanmakuSessionStarted(void) {
  [gDanmakuView sessionStarted];
}

void nagareDanmakuOnStartFile(void) {
  [gDanmakuView onStartFile];
}

void nagareDanmakuVideoShown(void) {
  [gDanmakuView videoShown];
}

void nagareDanmakuResetSession(void) {
  gPendingDanmakuJSON = nil;
  gHasPendingVisible = NO;
  [gDanmakuView resetSession];
}

void nagareDanmakuUpdateTimePos(double seconds) {
  [gDanmakuView updateTimePos:seconds];
}

void nagareDanmakuUpdatePaused(BOOL paused) {
  [gDanmakuView updatePaused:paused];
}

void nagareDanmakuUpdateSpeed(double speed) {
  [gDanmakuView updateSpeed:speed];
}

void nagareDanmakuUpdateSeeking(BOOL seeking) {
  [gDanmakuView updateSeeking:seeking];
}

void nagareDanmakuUpdatePausedForCache(BOOL pausedForCache) {
  [gDanmakuView updatePausedForCache:pausedForCache];
}

void nagareDanmakuScreenChanged(void) {
  [gDanmakuView handleScreenChange];
}

void nagareDanmakuBackingPropertiesChanged(void) {
  [gDanmakuView handleBackingPropertiesChange];
}

void nagareDanmakuOcclusionChanged(void) {
  [gDanmakuView handleOcclusionChange];
}

void nagare_desktop_danmaku_set(const char *json, uint64_t generation) {
  @autoreleasepool {
    NSData *data = json ? [[NSData alloc] initWithBytes:json length:strlen(json)] : nil;
    nagareOnMain(^{
      if (!nagare_danmaku_fence_accept(&gDanmakuFence, generation)) return;
      if (gDanmakuView) {
        [gDanmakuView applyPayloadJSONData:data];
      } else {
        gPendingDanmakuJSON = data;
        gHasPendingVisible = NO;
      }
    });
  }
}

void nagare_desktop_danmaku_set_visible(int visible, uint64_t generation) {
  @autoreleasepool {
    BOOL vis = visible != 0;
    nagareOnMain(^{
      if (!nagare_danmaku_fence_accept(&gDanmakuFence, generation)) return;
      if (gDanmakuView) {
        [gDanmakuView applyVisible:vis];
      } else {
        gHasPendingVisible = YES;
        gPendingVisible = vis;
      }
    });
  }
}

void nagare_desktop_danmaku_clear(uint64_t generation) {
  @autoreleasepool {
    nagareOnMain(^{
      if (!nagare_danmaku_fence_accept(&gDanmakuFence, generation)) return;
      gPendingDanmakuJSON = nil;
      gHasPendingVisible = NO;
      if (gDanmakuView) {
        [gDanmakuView clearDanmaku];
      }
    });
  }
}

// ───────────────────────── 单测桥接辅助函数 ─────────────────────────

void nagare_danmaku_lru_test_release(void *value, void *ctx) {
  nagare_danmaku_lru_test_stats *st = (nagare_danmaku_lru_test_stats *)ctx;
  if (!st) return;
  st->released_count++;
  st->last_released = (uintptr_t)value;
}

int nagare_danmaku_lru_test_put_id(nagare_danmaku_lru *lru, const char *key, uintptr_t id, double w, double h) {
  return nagare_danmaku_lru_put(lru, key, (void *)id, w, h);
}

int nagare_danmaku_lru_test_get_id(nagare_danmaku_lru *lru, const char *key, uintptr_t *out_id, double *out_w,
                                   double *out_h) {
  void *v = NULL;
  int ok = nagare_danmaku_lru_get(lru, key, &v, out_w, out_h);
  if (ok && out_id) *out_id = (uintptr_t)v;
  return ok;
}

int nagare_danmaku_parse_json_for_test(const char *json, int *out_event_count, int *out_visible, double *out_opacity) {
  @autoreleasepool {
    NSData *data = json ? [NSData dataWithBytes:json length:strlen(json)] : nil;
    NagareDanmakuPayload *p = parseDanmakuPayloadJSON(data);
    if (!p) {
      if (out_event_count) *out_event_count = 0;
      if (out_visible) *out_visible = 0;
      if (out_opacity) *out_opacity = 0;
      return 0;
    }
    if (out_event_count) *out_event_count = (int)p->count;
    if (out_visible) *out_visible = p.visible ? 1 : 0;
    if (out_opacity) *out_opacity = p.opacity;
    return 1;
  }
}

int nagare_danmaku_rasterize_for_test(const char *text, const char *font_name, double font_size, int color,
                                      double backing_scale, size_t *out_pixel_w, size_t *out_pixel_h) {
  @autoreleasepool {
    NSString *nsText = text ? [NSString stringWithUTF8String:text] : nil;
    NSString *nsFont = font_name ? [NSString stringWithUTF8String:font_name] : @"PingFang SC";
    size_t pw = 0, ph = 0;
    CGImageRef img = rasterizeDanmakuGlyph(nsText, nsFont, (CGFloat)font_size, color, (CGFloat)kBaseOutlineWidth,
                                           (CGFloat)backing_scale, NULL, NULL, &pw, &ph);
    if (!img) return 0;
    if (out_pixel_w) *out_pixel_w = pw;
    if (out_pixel_h) *out_pixel_h = ph;
    CGImageRelease(img);
    return 1;
  }
}

int nagare_danmaku_view_coords_for_test(int *out_top_origin_ok, int *out_contents_flipped) {
  @autoreleasepool {
    NagareDanmakuView *view = [[NagareDanmakuView alloc] initWithFrame:NSMakeRect(0, 0, 1280, 800)];
    if (!view || !view.layer || view.layer.sublayers.count == 0) return 0;
    CALayer *container = view.layer.sublayers[0];
    CALayer *probe = [CALayer layer];
    probe.anchorPoint = CGPointZero;
    probe.bounds = CGRectMake(0, 0, 100, 40);
    probe.position = CGPointMake(10, 20);
    [container addSublayer:probe];

    // 将 probe 的局部原点 (0,0) 映射到 view.layer（已 geometryFlipped=YES，y=0 在视图顶部）：
    // 若未二次翻转，mapped.y 必须等于 20（接近顶部），而非 800 - 20 = 780（底部）！
    CGPoint mapped = [probe convertPoint:CGPointZero toLayer:view.layer];
    int topOK = (view.layer.geometryFlipped && !container.geometryFlipped && fabs(mapped.y - 20.0) < 0.01) ? 1 : 0;
    int flipped = probe.contentsAreFlipped ? 1 : 0;
    [probe removeFromSuperlayer];
    if (out_top_origin_ok) *out_top_origin_ok = topOK;
    if (out_contents_flipped) *out_contents_flipped = flipped;
    return 1;
  }
}

int nagare_danmaku_view_full_area_for_test(const char *json, double t, double init_w, double init_h, double resize_w,
                                           double resize_h, double *out_container_h, int *out_layer_count,
                                           double *out_max_y, int *out_overlapped_mounted) {
  @autoreleasepool {
    if (!json) return 0;
    NagareDanmakuView *view = [[NagareDanmakuView alloc] initWithFrame:NSMakeRect(0, 0, init_w, init_h)];
    if (!view || !view.layer || view.layer.sublayers.count == 0) return 0;
    [view setFrameSize:NSMakeSize(resize_w, resize_h)];
    NSData *data = [NSData dataWithBytes:json length:strlen(json)];
    [view applyPayloadJSONData:data];
    [view updateTimePos:t];

    CALayer *container = view.layer.sublayers[0];
    double maxY = -1.0;
    for (CALayer *sub in container.sublayers) {
      if (sub.position.y > maxY) {
        maxY = sub.position.y;
      }
    }
    int overlappedMounted = [view overlappedActiveCountForTest];
    if (out_container_h) *out_container_h = container.frame.size.height;
    if (out_layer_count) *out_layer_count = (int)container.sublayers.count;
    if (out_max_y) *out_max_y = maxY;
    if (out_overlapped_mounted) *out_overlapped_mounted = overlappedMounted;
    [view clearDanmaku];
    return 1;
  }
}
