//go:build darwin && cgo && libmpv

#ifndef NAGARE_DESKTOP_DARWIN_H
#define NAGARE_DESKTOP_DARWIN_H

#include <stddef.h>
#include <stdint.h>

// 桌面窗口的 C 接口（desktop_darwin.go 调用）。任意线程可调：内部一律切到主线程做
// （AppKit 与 render API 都要求主线程；切换时连 NSTerminateLater 期间的模态 run loop 也算进去）。

enum { NAGARE_OPT_STRING = 0, NAGARE_OPT_LIST = 1, NAGARE_OPT_MAP = 2 };

// 一条 mpv 选项：mpv.LibmpvOption 的 C 形态。开关（yes / no）也走 STRING。
typedef struct {
  const char *name;
  int kind;
  const char *value;    // STRING
  const char **items;   // LIST 的各项；MAP 的键
  const char **values;  // MAP 的值
  int count;            // items / values 的个数
} nagare_mpv_opt;

// Go 侧回调（desktop_darwin.go 用 //export 提供）：写进 nagare 的日志。不得含 token 与媒体地址。
extern void nagareDesktopLog(char *msg);
// Go 侧回调：Spotlight 异步搜番、拉取剧集与结束通知。
extern void nagareSpotlightSearch(uint64_t token, uint64_t reqID, char *query);
extern void nagareSpotlightEpisodes(uint64_t token, uint64_t reqID, int64_t dandanAnimeID, int bgmID, char *title);
extern void nagareSpotlightFinish(uint64_t token, int ok, int64_t dandanAnimeID, int bgmID, char *title,
                                  int64_t episodeID);

// 记下界面地址与允许的源；不建窗口。
void nagare_desktop_init(const char *url, const char *origin);
// 把窗口提到前面；第一次调用时建窗口并载入 init 给的地址。
void nagare_desktop_show(void);
// 在窗口的网页层载入 url 并把窗口提到前面。
void nagare_desktop_open(const char *url);

// 窗口所在屏幕的缩放（backingScaleFactor；还没有窗口就先建好）。阻塞到主线程做完（有上限）。
// 返回 0 成功；失败时 *scale 为 1，*err 是 malloc 出来的中文说明（调用方 free）。
int nagare_desktop_backing_scale(double *scale, char **err);
// 起一个 mpv 会话：建句柄、设 opts（mpv_initialize 之前的选项）、初始化、发布 user-data、建渲染上下文、
// 换到画面层。阻塞到主线程做完（有上限）。返回 0 成功；失败时 *err 是 malloc 出来的中文说明（调用方 free）。
int nagare_desktop_start(const nagare_mpv_opt *opts, int n, char **err);
// 以属性设 opts（渲染上下文建好之后、第一个 loadfile 之前），再 loadfile media。用法同上。
int nagare_desktop_load(const nagare_mpv_opt *opts, int n, const char *media, char **err);
// 起播半路失败：收掉这个会话并换回网页。
void nagare_desktop_abort(void);

// 在桌面窗口的画面层之上展示 Spotlight 风格毛玻璃弹幕选番卡片（异步非阻塞；任意线程可调）。
// initialJSON 是包含 initialQuery / initialResults / currentEpisodeId 的 UTF-8 JSON 对象。
void nagare_desktop_spotlight_open(uint64_t token, const char *initialJSON);
// 回填搜番结果：errMsg 非空表示失败，否则 resultsJSON 为候选番剧 JSON 数组。
void nagare_desktop_spotlight_search_result(uint64_t token, uint64_t reqID, const char *resultsJSON,
                                            const char *errMsg);
// 回填指定番剧的剧集列表：errMsg 非空表示失败，否则 episodesJSON 为剧集 JSON 数组。
void nagare_desktop_spotlight_episodes_result(uint64_t token, uint64_t reqID, const char *episodesJSON,
                                              const char *errMsg);
// 取消并收起指定 token 对应的 Spotlight 卡片（任意线程可调；已关闭时为空操作）。
void nagare_desktop_spotlight_cancel(uint64_t token);
// 若已有打开的 Spotlight 卡片，将其所在窗口提到前面并把焦点放回搜索框（任意线程可调）。
void nagare_desktop_spotlight_focus(void);

// 网页层导航规则（nav_darwin.m）的 C 入口，给测试用：返回 0 放行、1 在窗口里开、2 交给默认浏览器、3 拦下。
int nagare_nav_decision(const char *url, int newWindow, int subframe, const char *origin);

// ── 原生高帧率弹幕层（danmaku_darwin.m）──

enum {
  NAGARE_DANMAKU_MAX_ACTIVE = 120,
  NAGARE_DANMAKU_CACHE_CAP = 256,
  NAGARE_DANMAKU_MODE_SCROLL = 1,
  NAGARE_DANMAKU_MODE_BOTTOM = 4,
  NAGARE_DANMAKU_MODE_TOP = 5,
};

// 下发 RenderPayload v1 JSON 到 macOS 原生弹幕层（任意线程可调，带单调代次乱序保护）。
void nagare_desktop_danmaku_set(const char *json, uint64_t generation);
// 切换原生弹幕层可见性（任意线程可调，带单调代次乱序保护）。
void nagare_desktop_danmaku_set_visible(int visible, uint64_t generation);
// 清空原生弹幕层并停止 VSync（任意线程可调，带单调代次乱序保护）。
void nagare_desktop_danmaku_clear(uint64_t generation);

// ── 纯 C 弹幕算法核心（生产逻辑与单测共用）──

typedef struct {
  double start;
  double end;
  int mode;
  int color;
  int width;
  int y;
  int overlapped;
} nagare_danmaku_event_meta;

typedef struct {
  uint64_t applied_gen;
} nagare_danmaku_fence;

// 单调代次栅栏：仅当 generation > applied_gen 时接受并推进 applied_gen，返回 1；否则丢弃返回 0。
int nagare_danmaku_fence_accept(nagare_danmaku_fence *fence, uint64_t generation);

// 单调平滑播放时钟（纯 C 核心，供 60/120Hz VSync 渲染与回归测试共用）：
// 吸收 mpv 23.976fps 离散 time-pos 的 ±45ms 量化/派发抖动，45~250ms 漂移以 ±5% 柔和锁相追齐，
// 仅在首次同步、Seek（>=250ms）或暂停/缓冲/拖动时硬对齐，保证正常播放期间时间轴严格单调无回跳。
typedef struct {
  int has_time;
  double media_time;
  double anchor_host;
  double last_sample_host;
  double speed;
  double rate_adjust;
  int paused;
  int paused_for_cache;
  int seeking;
} nagare_danmaku_clock;

void nagare_danmaku_clock_reset(nagare_danmaku_clock *clk);
void nagare_danmaku_clock_on_start_file(nagare_danmaku_clock *clk, double now_host);
// 推进并采样给定宿主机时刻（如 CVDisplayLink outputTime）对应的平滑播放时间（秒）。
double nagare_danmaku_clock_sample(nagare_danmaku_clock *clk, double sample_host);
// 收到 mpv time-pos 通知；返回 1 表示触发了硬对齐（首次/Seek/暂停拖动），0 表示平滑跟踪。
int nagare_danmaku_clock_update_time_pos(nagare_danmaku_clock *clk, double mpv_seconds, double now_host);
void nagare_danmaku_clock_set_paused(nagare_danmaku_clock *clk, int paused, double now_host);
void nagare_danmaku_clock_set_paused_for_cache(nagare_danmaku_clock *clk, int paused_for_cache, double now_host);
void nagare_danmaku_clock_set_seeking(nagare_danmaku_clock *clk, int seeking, double now_host);
void nagare_danmaku_clock_set_speed(nagare_danmaku_clock *clk, double speed, double now_host);

// 预计算前缀最大结束时间（忽略 end <= start 或非有限值的非法事件），供 O(log N + K) 活跃窗口二分检索。
void nagare_danmaku_prepare_prefix_max_end(const nagare_danmaku_event_meta *events, size_t count,
                                           double *out_prefix_max_end);

// 按 start 升序数组在 O(log N + K) 内检索当前时刻 t 的活跃弹幕下标：
// 跳过 end <= start 的非法区间，严格过滤 overlapped != 0 的溢出弹幕，最多返回 cap（通常 120）条。
size_t nagare_danmaku_select_active(const nagare_danmaku_event_meta *events, const double *prefix_max_end,
                                    size_t count, double t, size_t cap, size_t *out_indices);

// 无状态滚动弹幕水平位置公式 x(t) = W - (W + itemW) * ((t - start) / (end - start))；
// 对 end <= start 或非有限输入做防除零保护，非法时返回 0，合法时写 *out_x 并返回 1。
int nagare_danmaku_scroll_x(double t, double start, double end, double canvas_w, double item_w, double *out_x);

// 将逻辑画布（play_res_x x play_res_y）等比居中映射到视口（view_w x view_h），计算缩放比与居中偏移
// （例如 16:10 屏幕上的上下黑边偏移 offset_y，确保弹幕落在 16:9 画面区内而非黑边中）。合法时返回 1。
int nagare_danmaku_canvas_rect(double view_w, double view_h, double play_res_x, double play_res_y, double *out_scale,
                               double *out_offset_x, double *out_offset_y, double *out_canvas_w,
                               double *out_canvas_h);

// 256 项有界 O(1) LRU 缓存（生产缓存 CGImageRef，单测可注入自定义释放回调验证淘汰与无泄漏）。
typedef void (*nagare_danmaku_lru_release_fn)(void *value, void *ctx);
typedef struct nagare_danmaku_lru nagare_danmaku_lru;

nagare_danmaku_lru *nagare_danmaku_lru_create(size_t capacity, nagare_danmaku_lru_release_fn release_fn,
                                              void *release_ctx);
void nagare_danmaku_lru_destroy(nagare_danmaku_lru *lru);
void nagare_danmaku_lru_clear(nagare_danmaku_lru *lru);
size_t nagare_danmaku_lru_count(const nagare_danmaku_lru *lru);
int nagare_danmaku_lru_get(nagare_danmaku_lru *lru, const char *key, void **out_value, double *out_w, double *out_h);
int nagare_danmaku_lru_put(nagare_danmaku_lru *lru, const char *key, void *value, double point_w, double point_h);

// 给单测用：LRU 淘汰统计回调。
typedef struct {
  size_t released_count;
  uintptr_t last_released;
} nagare_danmaku_lru_test_stats;

void nagare_danmaku_lru_test_release(void *value, void *ctx);
int nagare_danmaku_lru_test_put_id(nagare_danmaku_lru *lru, const char *key, uintptr_t id, double w, double h);
int nagare_danmaku_lru_test_get_id(nagare_danmaku_lru *lru, const char *key, uintptr_t *out_id, double *out_w,
                                   double *out_h);

// 给单测用：校验 RenderPayload v1 JSON 解析及非法 JSON 安全回落（返回 1 成功，0 失败且不崩溃）。
int nagare_danmaku_parse_json_for_test(const char *json, int *out_event_count, int *out_visible, double *out_opacity);
// 给单测用：使用与生产一致的 CoreText 先描边后填充路径光栅化单条弹幕，返回物理像素尺寸（成功返回 1）。
int nagare_danmaku_rasterize_for_test(const char *text, const char *font_name, double font_size, int color,
                                      double backing_scale, size_t *out_pixel_w, size_t *out_pixel_h);
// 给单测用：校验 NagareDanmakuView 不会发生双层 geometryFlipped 抵消（轨道 y=0 必须落在视图顶部且文字正向）。
int nagare_danmaku_view_coords_for_test(int *out_top_origin_ok, int *out_contents_flipped);
// 给单测用：模拟缩放后挂载高密度满屏弹幕，校验 _animContainer 尺寸同步、全屏轨道覆盖与零重叠挂载。
int nagare_danmaku_view_full_area_for_test(const char *json, double t, double init_w, double init_h, double resize_w,
                                           double resize_h, double *out_container_h, int *out_layer_count,
                                           double *out_max_y, int *out_overlapped_mounted);

#endif
