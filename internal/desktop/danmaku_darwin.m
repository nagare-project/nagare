//go:build darwin && cgo && libmpv

// macOS 原生 60/120Hz CoreAnimation + CoreText + CVDisplayLink 弹幕渲染叠层。
//
// 架构要点：
//   - 与 docs/player-ui.md「跨平台原生弹幕渲染协议（RenderPayload v1）」逐项对齐；
//   - 纯 C 算法核心（O(log N + K) 活跃窗口二分检索、120 条上限优先保留非重叠弹幕、
//     end <= start 防除零守卫、256 项 O(1) LRU 缓存、单调 uint64_t 代次栅栏）同时供生产与单测复用；
//   - CVDisplayLink 回调绝不调用 dispatch_sync，只做 stdatomic.h 原子合并后 dispatch_async 到主线程，
//     彻底避免 CVDisplayLinkStop 死锁；
//   - 空闲（暂停、缓冲、拖动、隐藏、空弹幕、窗口被遮挡或最小化）自动停 VSync，零后台耗电；
//   - CoreText 先黑色圆角描边（kCGTextStroke + kCGLineJoinRound）再彩色填充（kCGTextFill），
//     关闭字体亚像素平滑（CGContextSetShouldSmoothFonts(ctx, false)），按物理像素缩放光栅化；
//   - 每帧 VSync 仅在禁用隐式动画的 CATransaction 内更新像素对齐的 CALayer.position，零 setNeedsDisplay。
#import <Cocoa/Cocoa.h>
#import <CoreText/CoreText.h>
#import <CoreVideo/CoreVideo.h>
#import <QuartzCore/QuartzCore.h>
#include <mach/mach_time.h>
#include <math.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include "desktop_darwin.h"
#include "desktop_internal_darwin.h"

// CVDisplayLink 在 macOS 15 标记废弃，本地 CLT SDK 为 macOS 11.0（target 10.16），不能使用 macOS 14+ CAMetalDisplayLink。
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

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

static double nagareHostTimeToSeconds(uint64_t hostTime) {
  static mach_timebase_info_data_t tb;
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    mach_timebase_info(&tb);
  });
  if (tb.denom == 0) return CACurrentMediaTime();
  return ((double)hostTime * (double)tb.numer / (double)tb.denom) * 1e-9;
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
  // 第一趟：优先保留非强制重叠（overlapped == 0）的活跃弹幕。
  for (size_t i = lo; i < hi; i++) {
    const nagare_danmaku_event_meta *ev = &events[i];
    if (ev->overlapped) continue;
    if (!isfinite(ev->start) || !isfinite(ev->end) || ev->end <= ev->start) continue;
    if (ev->start <= t && t < ev->end) {
      out_indices[out_count++] = i;
      if (out_count >= cap) return out_count;
    }
  }

  // 第二趟：仍有余量时，按序补足强制重叠（overlapped != 0）弹幕直至上限。
  for (size_t i = lo; i < hi; i++) {
    const nagare_danmaku_event_meta *ev = &events[i];
    if (!ev->overlapped) continue;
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

// ───────────────────────── CVDisplayLink 安全桥接 ─────────────────────────

@class NagareDanmakuView;

@interface NagareDanmakuDLContext : NSObject {
 @public
  atomic_bool pending;
  atomic_uint_fast64_t targetHostTime;
}
@property(nonatomic, weak) NagareDanmakuView *view;
@end

@implementation NagareDanmakuDLContext
@end

// ───────────────────────── NagareDanmakuView ─────────────────────────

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
    };
  });
  return actions;
}

@interface NagareDanmakuView : NSView {
  CVDisplayLinkRef _displayLink;
  NagareDanmakuDLContext *_dlContext;
  nagare_danmaku_lru *_glyphCache;

  CFMutableDictionaryRef _activeMap;  // key: (uintptr_t)(eventIndex + 1), value: CALayer*
  size_t _activeKeys[NAGARE_DANMAKU_MAX_ACTIVE];
  size_t _activeKeyCount;
  NSMutableArray<CALayer *> *_layerPool;

  nagare_danmaku_clock _clock;

  BOOL _visible;
  CGFloat _lastBackingScale;
  CGFloat _lastCanvasScale;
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
- (void)onVSyncTickAtHostTime:(uint64_t)targetHostTime;
@end

// CVDisplayLink 硬件垂直同步线程回调：
// 绝不调用 dispatch_sync（否则与主线程 CVDisplayLinkStop 死锁）；
// 原子写入本次硬件扫描输出时间戳 outputTime->hostTime，用 atomic_exchange 合并积压帧后 dispatch_async 到主线程。
static CVReturn danmakuDisplayLinkCallback(CVDisplayLinkRef displayLink, const CVTimeStamp *now,
                                            const CVTimeStamp *outputTime, CVOptionFlags flagsIn,
                                            CVOptionFlags *flagsOut, void *ctx) {
  (void)displayLink;
  (void)now;
  (void)flagsIn;
  (void)flagsOut;
  NagareDanmakuDLContext *dlCtx = (__bridge NagareDanmakuDLContext *)ctx;
  if (!dlCtx) return kCVReturnSuccess;
  uint64_t targetHost = (outputTime && (outputTime->flags & kCVTimeStampHostTimeValid)) ? outputTime->hostTime : 0;
  atomic_store_explicit(&dlCtx->targetHostTime, targetHost, memory_order_relaxed);
  if (atomic_exchange_explicit(&dlCtx->pending, true, memory_order_acq_rel)) {
    return kCVReturnSuccess;
  }
  __weak NagareDanmakuView *weakView = dlCtx.view;
  dispatch_async(dispatch_get_main_queue(), ^{
    uint64_t hostTicks = atomic_load_explicit(&dlCtx->targetHostTime, memory_order_relaxed);
    atomic_store_explicit(&dlCtx->pending, false, memory_order_release);
    NagareDanmakuView *strongView = weakView;
    if (strongView) {
      [strongView onVSyncTickAtHostTime:hostTicks];
    }
  });
  return kCVReturnSuccess;
}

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

    CALayer *root = self.layer;
    root.geometryFlipped = YES;
    root.masksToBounds = YES;
    root.allowsGroupOpacity = NO;
    root.backgroundColor = NSColor.clearColor.CGColor;
    root.actions = disabledLayerActions();
  }
  return self;
}

- (void)dealloc {
  [self teardownDisplayLink];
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

- (void)viewDidMoveToWindow {
  [super viewDidMoveToWindow];
  if (!self.window) {
    [self stopDisplayLink];
    return;
  }
  [self handleBackingPropertiesChange];
  [self handleScreenChange];
  [self updateDisplayLinkState];
}

- (void)viewDidChangeBackingProperties {
  [super viewDidChangeBackingProperties];
  [self handleBackingPropertiesChange];
}

- (void)setFrameSize:(NSSize)newSize {
  [super setFrameSize:newSize];
  CGFloat newCanvasScale = [self currentCanvasScale];
  if (newCanvasScale > 0 && fabs(newCanvasScale - _lastCanvasScale) > 0.001) {
    _lastCanvasScale = newCanvasScale;
    [self flushGlyphCacheAndActiveLayers];
  }
  if (_visible && !self.hidden && _payload && _payload->count > 0) {
    [self renderFrame];
  }
}

// ── 时钟插值（单调 PLL / 死区平滑）──

- (double)samplePlaybackTimeAtHost:(double)sampleHost {
  return nagare_danmaku_clock_sample(&_clock, sampleHost);
}

// ── CVDisplayLink 生命周期管理 ──

- (BOOL)shouldRunDisplayLink {
  if (!_visible || self.hidden) return NO;
  if (!_payload || _payload->count == 0) return NO;
  if (_clock.paused || _clock.paused_for_cache || _clock.seeking) return NO;
  NSWindow *win = self.window;
  if (!win || !win.isVisible || win.isMiniaturized) return NO;
  if ((win.occlusionState & NSWindowOcclusionStateVisible) == 0) return NO;
  return YES;
}

- (void)ensureDisplayLink {
  if (_displayLink) return;
  CVReturn r = CVDisplayLinkCreateWithActiveCGDisplays(&_displayLink);
  if (r != kCVReturnSuccess || !_displayLink) {
    nagareLog(@"弹幕 CVDisplayLink 创建失败：%d", (int)r);
    _displayLink = NULL;
    return;
  }
  _dlContext = [[NagareDanmakuDLContext alloc] init];
  _dlContext.view = self;
  atomic_store_explicit(&_dlContext->pending, false, memory_order_relaxed);
  atomic_store_explicit(&_dlContext->targetHostTime, 0, memory_order_relaxed);
  CVDisplayLinkSetOutputCallback(_displayLink, danmakuDisplayLinkCallback, (__bridge void *)_dlContext);
  [self syncDisplayLinkToWindowScreen];
}

- (void)syncDisplayLinkToWindowScreen {
  if (!_displayLink) return;
  NSScreen *screen = self.window.screen ?: [NSScreen mainScreen];
  NSNumber *screenNumber = screen.deviceDescription[@"NSScreenNumber"];
  if (screenNumber) {
    CGDirectDisplayID displayID = (CGDirectDisplayID)[screenNumber unsignedIntValue];
    CVDisplayLinkSetCurrentCGDisplay(_displayLink, displayID);
  }
}

- (void)stopDisplayLink {
  if (_displayLink && CVDisplayLinkIsRunning(_displayLink)) {
    CVDisplayLinkStop(_displayLink);
  }
  if (_dlContext) {
    atomic_store_explicit(&_dlContext->pending, false, memory_order_release);
  }
}

- (void)teardownDisplayLink {
  [self stopDisplayLink];
  if (_displayLink) {
    CVDisplayLinkRelease(_displayLink);
    _displayLink = NULL;
  }
  _dlContext.view = nil;
  _dlContext = nil;
}

- (void)updateDisplayLinkState {
  if ([self shouldRunDisplayLink]) {
    [self ensureDisplayLink];
    if (_displayLink && !CVDisplayLinkIsRunning(_displayLink)) {
      if (_dlContext) {
        atomic_store_explicit(&_dlContext->pending, false, memory_order_release);
      }
      CVDisplayLinkStart(_displayLink);
    }
  } else {
    [self stopDisplayLink];
    if (!_visible || self.hidden || !_payload || _payload->count == 0) {
      [self recycleAllActiveLayers];
    }
  }
}

// ── 图层池与缓存清理 ──

- (void)recycleLayer:(CALayer *)layer {
  if (!layer) return;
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

// ── 核心渲染循环（主线程 VSync 驱动）──

- (void)onVSyncTickAtHostTime:(uint64_t)targetHostTime {
  if (![self shouldRunDisplayLink]) {
    [self stopDisplayLink];
    return;
  }
  double sampleHost = targetHostTime > 0 ? nagareHostTimeToSeconds(targetHostTime) : CACurrentMediaTime();
  [self renderFrameAtHost:sampleHost];
}

- (void)renderFrame {
  [self renderFrameAtHost:CACurrentMediaTime()];
}

- (void)renderFrameAtHost:(double)sampleHost {
  if (!_visible || self.hidden || !_payload || _payload->count == 0 || !_clock.has_time) {
    [self recycleAllActiveLayers];
    return;
  }

  NSRect bounds = self.bounds;
  if (bounds.size.width <= 0 || bounds.size.height <= 0) return;

  CGFloat backingScale = [self currentBackingScale];
  if (fabs(backingScale - _lastBackingScale) > 0.01) {
    _lastBackingScale = backingScale;
    self.layer.contentsScale = backingScale;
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

  double t = [self samplePlaybackTimeAtHost:sampleHost];
  size_t newActive[NAGARE_DANMAKU_MAX_ACTIVE];
  size_t newCount = nagare_danmaku_select_active(_payload->metas, _payload->prefixMaxEnd, _payload->count, t,
                                                 NAGARE_DANMAKU_MAX_ACTIVE, newActive);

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

  CGFloat scaledFontSize = MAX(8.0, (CGFloat)_payload.fontSize * canvasScale);
  CGFloat outlinePt = MAX(0.8, (CGFloat)kBaseOutlineWidth * canvasScale);
  float layerOpacity = (float)_payload.opacity;
  double viewW = bounds.size.width;
  NSString *fontName = _payload.fontName;
  NSUInteger fontNameLen = fontName.length;

  [CATransaction begin];
  [CATransaction setDisableActions:YES];

  // 1. 回收本帧已离场的图层。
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

  // 2. 更新活跃图层位置；仅对新入场弹幕查 LRU 或光栅化，已入场弹幕只改 position。
  size_t nextCount = 0;
  for (size_t i = 0; i < newCount; i++) {
    size_t idx = newActive[i];
    const nagare_danmaku_event_meta *ev = &_payload->metas[idx];
    const void *key = (const void *)(uintptr_t)(idx + 1);
    CALayer *layer = (__bridge CALayer *)CFDictionaryGetValue(_activeMap, key);

    double pointW = 0, pointH = 0;
    if (!layer) {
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
        img = rasterizeDanmakuGlyph(text, fontName, scaledFontSize, ev->color, outlinePt, backingScale, &pointW,
                                    &pointH, NULL, NULL);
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

      [self.layer addSublayer:layer];
      CFDictionarySetValue(_activeMap, key, (__bridge const void *)layer);
    } else {
      pointW = layer.bounds.size.width;
      pointH = layer.bounds.size.height;
    }

    double left = 0;
    double top = canvasOffsetY + (double)ev->y * canvasScaleD;
    if (ev->mode == NAGARE_DANMAKU_MODE_TOP) {
      left = canvasOffsetX + (canvasW - pointW) * 0.5;
    } else if (ev->mode == NAGARE_DANMAKU_MODE_BOTTOM) {
      left = canvasOffsetX + (canvasW - pointW) * 0.5;
      top = canvasOffsetY + (double)ev->y * canvasScaleD - pointH;
    } else {
      if (!nagare_danmaku_scroll_x(t, ev->start, ev->end, viewW, pointW, &left)) {
        [self recycleLayer:layer];
        CFDictionaryRemoveValue(_activeMap, key);
        continue;
      }
    }

    // 纵坐标始终对齐物理像素行，避免水平笔画发虚；顶/底固定弹幕横坐标也对齐物理像素；
    // 滚动弹幕横坐标保持平滑亚像素浮点推进，避免 1.0x 屏整数取整导致的 2-2-3 步进抖动。
    CGFloat posX = (CGFloat)left;
    if (ev->mode != NAGARE_DANMAKU_MODE_SCROLL) {
      posX = round(posX * backingScale) / backingScale;
    }
    CGFloat posY = round((CGFloat)top * backingScale) / backingScale;
    CGPoint nextPos = CGPointMake(posX, posY);
    if (!CGPointEqualToPoint(layer.position, nextPos)) {
      layer.position = nextPos;
    }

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
  [self updateDisplayLinkState];
  if (_visible && !self.hidden && _payload->count > 0) {
    [self renderFrame];
  }
}

- (void)applyVisible:(BOOL)visible {
  if (_visible == visible) return;
  _visible = visible;
  [self updateDisplayLinkState];
  if (_visible && !self.hidden && _payload && _payload->count > 0) {
    [self renderFrame];
  }
}

- (void)clearDanmaku {
  [self stopDisplayLink];
  _payload = nil;
  [self flushGlyphCacheAndActiveLayers];
}

- (void)resetSession {
  [self stopDisplayLink];
  _payload = nil;
  nagare_danmaku_clock_reset(&_clock);
  [self flushGlyphCacheAndActiveLayers];
}

- (void)sessionStarted {
  nagare_danmaku_clock_reset(&_clock);
  [self updateDisplayLinkState];
}

// 窗口内切集（MPV_EVENT_START_FILE）：复位时钟锚点，避免新集弹幕在首个 time-pos 到来前误按上集末尾时间戳渲染。
- (void)onStartFile {
  nagare_danmaku_clock_on_start_file(&_clock, CACurrentMediaTime());
  [self recycleAllActiveLayers];
  [self updateDisplayLinkState];
}

- (void)videoShown {
  [self updateDisplayLinkState];
  if (_visible && !self.hidden && _payload && _payload->count > 0) {
    [self renderFrame];
  }
}

- (void)updateTimePos:(double)seconds {
  if (!isfinite(seconds)) return;
  int hardSnapped = nagare_danmaku_clock_update_time_pos(&_clock, seconds, CACurrentMediaTime());
  // 首次同步、Seek 硬对齐、或暂停/缓冲/拖动时立即刷新一帧；正常连续播放由 CVDisplayLink 匀速推进。
  if (hardSnapped && _visible && !self.hidden && _payload && _payload->count > 0) {
    [self renderFrame];
  }
}

- (void)updatePaused:(BOOL)paused {
  nagare_danmaku_clock_set_paused(&_clock, paused ? 1 : 0, CACurrentMediaTime());
  [self updateDisplayLinkState];
}

- (void)updateSpeed:(double)speed {
  nagare_danmaku_clock_set_speed(&_clock, speed, CACurrentMediaTime());
}

- (void)updateSeeking:(BOOL)seeking {
  BOOL wasSeeking = _clock.seeking != 0;
  nagare_danmaku_clock_set_seeking(&_clock, seeking ? 1 : 0, CACurrentMediaTime());
  [self updateDisplayLinkState];
  if (wasSeeking && !seeking && _visible && !self.hidden && _payload && _payload->count > 0) {
    [self renderFrame];
  }
}

- (void)updatePausedForCache:(BOOL)pausedForCache {
  nagare_danmaku_clock_set_paused_for_cache(&_clock, pausedForCache ? 1 : 0, CACurrentMediaTime());
  [self updateDisplayLinkState];
}

- (void)handleScreenChange {
  [self syncDisplayLinkToWindowScreen];
  [self handleBackingPropertiesChange];
}

- (void)handleBackingPropertiesChange {
  CGFloat scale = [self currentBackingScale];
  if (fabs(scale - _lastBackingScale) > 0.01) {
    _lastBackingScale = scale;
    self.layer.contentsScale = scale;
    // 屏幕 DPI 变化（1x <-> 2x）：清空整份 256 项 CGImage LRU 缓存，确保文字按新物理缩放清晰重绘。
    [self flushGlyphCacheAndActiveLayers];
    if (_visible && !self.hidden && _payload && _payload->count > 0) {
      [self renderFrame];
    }
  }
}

- (void)handleOcclusionChange {
  [self updateDisplayLinkState];
  if ([self shouldRunDisplayLink]) {
    [self renderFrame];
  }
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
