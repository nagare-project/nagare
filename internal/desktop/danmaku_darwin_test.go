//go:build darwin && cgo && libmpv

package desktop

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nagare-project/nagare/internal/danmaku"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDarwinNativeDanmakuNonNil(t *testing.T) {
	r := NativeDanmaku()
	require.NotNil(t, r)
}

func TestDanmakuSelectActiveBinarySearchAndBoundaries(t *testing.T) {
	// 空列表
	assert.Empty(t, danmakuSelectActive(nil, 5.0, 120))

	// 混合时长：0 号是 12s 长滚动弹幕，1 号是 2s 短顶部弹幕（在 t=5 时已结束，但 0 号仍活跃），
	// 验证 prefix_max_end 二分下界不会误剪掉更早开始的长弹幕。
	events := []danmakuEventMeta{
		{Start: 1.0, End: 13.0, Mode: 1}, // [1, 13)
		{Start: 2.0, End: 4.0, Mode: 5},  // [2, 4)
		{Start: 5.0, End: 10.0, Mode: 4}, // [5, 10)
		{Start: 5.0, End: 5.0, Mode: 1},  // 非法 end == start，必须跳过
		{Start: 6.0, End: 3.0, Mode: 1},  // 非法 end < start，必须跳过
		{Start: 10.0, End: 22.0, Mode: 1},
	}

	assert.Empty(t, danmakuSelectActive(events, 0.999, 120))
	assert.Equal(t, []int{0}, danmakuSelectActive(events, 1.0, 120))
	assert.Equal(t, []int{0, 1}, danmakuSelectActive(events, 3.5, 120))
	// 半开区间 [start, end)：t == 4.0 时 1 号已结束，0 号仍活跃
	assert.Equal(t, []int{0}, danmakuSelectActive(events, 4.0, 120))
	// t == 5.0 时：0 号与 2 号活跃；3 号（end==start）必须被跳过
	assert.Equal(t, []int{0, 2}, danmakuSelectActive(events, 5.0, 120))
	// t == 10.0 时：2 号刚好结束，0 号与 5 号活跃
	assert.Equal(t, []int{0, 5}, danmakuSelectActive(events, 10.0, 120))
	// t == 22.0 时全部结束
	assert.Empty(t, danmakuSelectActive(events, 22.0, 120))

	// 10,000 条大数组二分定位验证
	const total = 10000
	big := make([]danmakuEventMeta, total)
	for i := 0; i < total; i++ {
		s := float64(i) * 0.5
		big[i] = danmakuEventMeta{Start: s, End: s + 12.0, Mode: 1}
	}
	// t = 2500.0：start 满足 2488.0 < start <= 2500.0 → i ∈ [4977, 5000] 共 24 条
	got := danmakuSelectActive(big, 2500.0, 120)
	require.Len(t, got, 24)
	assert.Equal(t, 4977, got[0])
	assert.Equal(t, 5000, got[len(got)-1])
}

func TestDanmakuSelectActiveStrictAntiOverlapAndCap120(t *testing.T) {
	t.Run("over 120 non-overlapped drops all overlapped and caps at 120", func(t *testing.T) {
		var events []danmakuEventMeta
		// 交错放入 150 条非重叠 + 50 条重叠，全部在 t=5 活跃
		for i := 0; i < 200; i++ {
			ov := i%4 == 0 // 50 条 overlapped=true，150 条 overlapped=false
			events = append(events, danmakuEventMeta{
				Start:      float64(i) * 0.01,
				End:        20.0,
				Mode:       1,
				Overlapped: ov,
			})
		}
		got := danmakuSelectActive(events, 5.0, 120)
		require.Len(t, got, 120)
		for _, idx := range got {
			assert.False(t, events[idx].Overlapped, "index %d should be non-overlapped", idx)
		}
	})

	t.Run("strict anti-overlap drops overlapped even below 120", func(t *testing.T) {
		var events []danmakuEventMeta
		// 80 条非重叠 + 100 条重叠：即使未满 120，也不得强行补绘重叠弹幕
		for i := 0; i < 180; i++ {
			ov := i >= 80
			events = append(events, danmakuEventMeta{
				Start:      float64(i) * 0.01,
				End:        20.0,
				Mode:       1,
				Overlapped: ov,
			})
		}
		got := danmakuSelectActive(events, 5.0, 120)
		require.Len(t, got, 80)
		for _, idx := range got {
			assert.False(t, events[idx].Overlapped, "strict anti-overlap must drop overlapped event %d", idx)
		}
		assert.Equal(t, 0, got[0])
		assert.Equal(t, 79, got[79])
	})
}

func TestDanmakuScrollXAndDivByZeroGuard(t *testing.T) {
	// 非法区间与非有限数：防除零，一律拒绝返回 false
	for _, tc := range []struct {
		name           string
		tm, start, end float64
		canvasW, itemW float64
	}{
		{"end equals start", 5, 5, 5, 1920, 300},
		{"end less than start", 5, 10, 5, 1920, 300},
		{"NaN time", math.NaN(), 0, 12, 1920, 300},
		{"Inf end", 5, 0, math.Inf(1), 1920, 300},
		{"NaN start", 5, math.NaN(), 12, 1920, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := danmakuScrollX(tc.tm, tc.start, tc.end, tc.canvasW, tc.itemW)
			assert.False(t, ok)
		})
	}

	// 合法公式：x(t) = W - (W + width) * ((t - start) / (end - start))
	x0, ok := danmakuScrollX(10.0, 10.0, 22.0, 1920.0, 300.0)
	require.True(t, ok)
	assert.InDelta(t, 1920.0, x0, 1e-6)

	xMid, ok := danmakuScrollX(16.0, 10.0, 22.0, 1920.0, 300.0)
	require.True(t, ok)
	assert.InDelta(t, 1920.0-(1920.0+300.0)*0.5, xMid, 1e-6)

	xEnd, ok := danmakuScrollX(22.0, 10.0, 22.0, 1920.0, 300.0)
	require.True(t, ok)
	assert.InDelta(t, -300.0, xEnd, 1e-6)
}

func TestDanmakuCanvasRectLetterboxAndPillarbox(t *testing.T) {
	// 16:9 精确匹配（1920x1080）
	scale, ox, oy, cw, ch, ok := danmakuCanvasRect(1920, 1080, 1920, 1080)
	require.True(t, ok)
	assert.InDelta(t, 1.0, scale, 1e-6)
	assert.InDelta(t, 0.0, ox, 1e-6)
	assert.InDelta(t, 0.0, oy, 1e-6)
	assert.InDelta(t, 1920.0, cw, 1e-6)
	assert.InDelta(t, 1080.0, ch, 1e-6)

	// 16:10 MacBook 窗口（1280x800）：水平撑满 1280，16:9 画面高 720，上下各留 40pt 黑边偏移
	scale, ox, oy, cw, ch, ok = danmakuCanvasRect(1280, 800, 1920, 1080)
	require.True(t, ok)
	assert.InDelta(t, 1280.0/1920.0, scale, 1e-6)
	assert.InDelta(t, 0.0, ox, 1e-6)
	assert.InDelta(t, 40.0, oy, 1e-6)
	assert.InDelta(t, 1280.0, cw, 1e-6)
	assert.InDelta(t, 720.0, ch, 1e-6)

	// 21:9 超宽屏（2560x1080）：垂直撑满 1080，16:9 画面宽 1920，左右各留 320pt 偏移
	scale, ox, oy, cw, ch, ok = danmakuCanvasRect(2560, 1080, 1920, 1080)
	require.True(t, ok)
	assert.InDelta(t, 1.0, scale, 1e-6)
	assert.InDelta(t, 320.0, ox, 1e-6)
	assert.InDelta(t, 0.0, oy, 1e-6)
	assert.InDelta(t, 1920.0, cw, 1e-6)
	assert.InDelta(t, 1080.0, ch, 1e-6)

	// 非法维度安全拒绝
	_, _, _, _, _, ok = danmakuCanvasRect(0, 800, 1920, 1080)
	assert.False(t, ok)
	_, _, _, _, _, ok = danmakuCanvasRect(1280, -1, 1920, 1080)
	assert.False(t, ok)
	_, _, _, _, _, ok = danmakuCanvasRect(math.NaN(), 800, 1920, 1080)
	assert.False(t, ok)
}

func TestDanmakuLRU256EvictionAndZeroLeak(t *testing.T) {
	const cap256 = 256
	lru := newDanmakuLRU(cap256)
	defer lru.destroy()

	// 填满 256 项：不触发淘汰
	for i := 1; i <= cap256; i++ {
		key := fmt.Sprintf("k-%d", i)
		require.True(t, lru.put(key, uintptr(i), float64(i), 48.0))
	}
	assert.Equal(t, cap256, lru.count())
	assert.Equal(t, 0, lru.releasedCount())

	// 访问最早插入的 k-1，将其提升为 MRU；此时真正的 LRU 变为 k-2
	val, w, h, ok := lru.get("k-1")
	require.True(t, ok)
	assert.Equal(t, uintptr(1), val)
	assert.Equal(t, 1.0, w)
	assert.Equal(t, 48.0, h)

	// 插入第 257 项：必须精确淘汰 k-2 并触发其释放回调，同时保留 k-1
	require.True(t, lru.put("k-257", uintptr(257), 257.0, 48.0))
	assert.Equal(t, cap256, lru.count())
	assert.Equal(t, 1, lru.releasedCount())
	assert.Equal(t, uintptr(2), lru.lastReleased())

	_, _, _, hit1 := lru.get("k-1")
	assert.True(t, hit1, "MRU-promoted k-1 must remain cached")
	_, _, _, hit2 := lru.get("k-2")
	assert.False(t, hit2, "LRU victim k-2 must be evicted")

	// 原地更新已有键：释放旧值、不涨条数
	require.True(t, lru.put("k-3", uintptr(999), 300.0, 50.0))
	assert.Equal(t, cap256, lru.count())
	assert.Equal(t, 2, lru.releasedCount())
	assert.Equal(t, uintptr(3), lru.lastReleased())
	val3, w3, h3, ok3 := lru.get("k-3")
	require.True(t, ok3)
	assert.Equal(t, uintptr(999), val3)
	assert.Equal(t, 300.0, w3)
	assert.Equal(t, 50.0, h3)

	// clear（对应屏幕 1x/2x 切换或 Clear）：释放全部剩余 256 项，零泄漏
	lru.clear()
	assert.Equal(t, 0, lru.count())
	assert.Equal(t, cap256+2, lru.releasedCount())
}

func TestDanmakuGenerationFence(t *testing.T) {
	var fence danmakuFence

	// generation == 0 无效
	assert.False(t, fence.accept(0))
	// 正常单调递增
	assert.True(t, fence.accept(1))
	assert.True(t, fence.accept(2))
	assert.True(t, fence.accept(5))
	// 重复与乱序旧代次必须被丢弃
	assert.False(t, fence.accept(5))
	assert.False(t, fence.accept(4))
	assert.False(t, fence.accept(3))
	assert.False(t, fence.accept(1))
	assert.False(t, fence.accept(0))
	// 后续更新代次继续放行
	assert.True(t, fence.accept(6))
}

func TestDanmakuClockMonotonicUnder24HzJitter(t *testing.T) {
	clk := newDanmakuClock()

	// 首次 time-pos 硬对齐
	require.True(t, clk.updateTimePos(10.0, 100.0))

	// 模拟真实场景：60Hz CVDisplayLink（outputTime 提前 16.67ms），
	// 同时 mpv 每 41.7ms 推一次带 18~32ms 滞后抖动的离散 time-pos。
	// 旧实现每次 updateTimePos 硬回拉都会导致弹幕倒退抖动；新时钟必须严格单调且步长均匀。
	const vsyncStep = 1.0 / 60.0
	const mpvStep = 1.0 / 23.976
	nextMpv := mpvStep
	prevT := clk.sample(100.0 + vsyncStep)
	for frame := 2; frame <= 180; frame++ {
		nowHost := 100.0 + float64(frame-1)*vsyncStep
		if nowHost-100.0 >= nextMpv {
			// 模拟 mpv time-pos 比实时慢 22ms（在 ±45ms 死区内）
			laggedMpv := 10.0 + (nowHost - 100.0) - 0.022
			snapped := clk.updateTimePos(laggedMpv, nowHost)
			assert.False(t, snapped, "24Hz frame-quantized jitter must not hard-snap")
			nextMpv += mpvStep
		}
		outputHost := nowHost + vsyncStep
		curT := clk.sample(outputHost)
		dt := curT - prevT
		assert.Greater(t, dt, 0.0, "frame %d moved backwards: prev=%.6f cur=%.6f", frame, prevT, curT)
		assert.InDelta(t, vsyncStep, dt, 1e-4, "frame %d step jittered: dt=%.6f", frame, dt)
		prevT = curT
	}

	// 温和锁相区（drift = +100ms，在 45ms..250ms 之间）：不硬跳、以 <=+5% 柔和追齐且保持 C0 连续。
	pullStartHost := 103.0
	tBefore := clk.sample(pullStartHost + vsyncStep)
	assert.False(t, clk.updateTimePos(tBefore-vsyncStep+0.10, pullStartHost))
	tNext := clk.sample(pullStartHost + 2*vsyncStep)
	assert.Greater(t, tNext, tBefore)
	assert.Less(t, tNext-tBefore, vsyncStep*1.055)

	// 真实 Seek（跳 +3.5s >= 250ms）：立即硬对齐。
	assert.True(t, clk.updateTimePos(20.0, 104.0))
	assert.InDelta(t, 20.0+vsyncStep, clk.sample(104.0+vsyncStep), 1e-5)

	// 暂停冻结、倍速切换 C0 连续、start-file 复位。
	clk.setPaused(true, 105.0)
	frozen := clk.sample(105.0)
	assert.Equal(t, frozen, clk.sample(107.0))
	clk.setPaused(false, 107.0)
	clk.setSpeed(2.0, 107.5)
	tSpeed0 := clk.sample(107.5)
	tSpeed1 := clk.sample(107.5 + vsyncStep)
	assert.InDelta(t, 2.0*vsyncStep, tSpeed1-tSpeed0, 1e-5)

	clk.onStartFile(108.0)
	assert.Equal(t, 0.0, clk.sample(108.5))
}

func TestDanmakuJSONParsingAndInvalidJSONSafety(t *testing.T) {
	// 合法 RenderPayload v1（由 internal/danmaku.BuildRenderPayload 生成）
	payload, _ := danmaku.BuildRenderPayload([]danmaku.Comment{
		{CID: 1, P: "1.5,1,16777215", Text: "前方高能预警！"},
		{CID: 2, P: "3.0,5,16711680", Text: "顶部红字"},
		{CID: 3, P: "4.0,4,65280", Text: "底部绿字"},
	}, danmaku.Options{Opacity: 0.8}, true)

	raw, err := json.Marshal(payload)
	require.NoError(t, err)

	ok, cnt, vis, op := danmakuParseJSONForTest(string(raw))
	require.True(t, ok)
	assert.Equal(t, 3, cnt)
	assert.True(t, vis)
	assert.InDelta(t, 0.8, op, 1e-6)

	// 非法 JSON 与不支持的版本：返回 false 且绝不崩溃
	for _, bad := range []string{
		"",
		"{broken json",
		"null",
		"[]",
		`{"version": 99, "events": []}`,
		`{"version": "v1", "events": []}`,
		`{"version": 1, "events": "not-an-array"}`,
	} {
		ok, cnt, _, _ := danmakuParseJSONForTest(bad)
		assert.False(t, ok, "input %q should fail safely", bad)
		assert.Zero(t, cnt)
	}

	// 混入 end <= start 与乱序事件：安全过滤非法项并稳定排序
	mixed := `{"version":1,"visible":false,"style":{"opacity":0.6},"events":[
		{"start":10,"end":22,"mode":1,"color":16777215,"text":"后发先到","width":200,"y":0},
		{"start":5,"end":5,"mode":1,"color":16777215,"text":"零时长应忽略","width":200,"y":0},
		{"start":2,"end":14,"mode":1,"color":16777215,"text":"先发后到","width":200,"y":58}
	]}`
	ok, cnt, vis, op = danmakuParseJSONForTest(mixed)
	require.True(t, ok)
	assert.Equal(t, 2, cnt)
	assert.False(t, vis)
	assert.InDelta(t, 0.6, op, 1e-6)
}

func TestDanmakuCoreTextRasterizeScale1xAnd2x(t *testing.T) {
	ok1, w1, h1 := danmakuRasterizeForTest("前方高能 2333!", "PingFang SC", 32.0, 0xFFFFFF, 1.0)
	require.True(t, ok1)
	assert.Greater(t, w1, 20)
	assert.Greater(t, h1, 16)

	ok2, w2, h2 := danmakuRasterizeForTest("前方高能 2333!", "PingFang SC", 32.0, 0xFF3366, 2.0)
	require.True(t, ok2)
	// 2x Retina 物理像素宽高应约为 1x 的两倍
	assert.InDelta(t, float64(w1*2), float64(w2), 4.0)
	assert.InDelta(t, float64(h1*2), float64(h2), 4.0)

	// 空串安全拒绝
	okEmpty, _, _ := danmakuRasterizeForTest("", "PingFang SC", 32.0, 0xFFFFFF, 2.0)
	assert.False(t, okEmpty)
}

func TestDanmakuViewTopOriginNotDoubleFlipped(t *testing.T) {
	ok, topOK, contentsFlipped := danmakuViewCoordsForTest()
	require.True(t, ok)
	assert.True(t, topOK, "danmaku container must not double-flip Y origin back to bottom")
	assert.True(t, contentsFlipped, "danmaku sublayer must inherit flipped contents orientation")
}

func TestDanmakuViewFullAreaAndStrictAntiOverlapAfterResize(t *testing.T) {
	// 满屏（DisplayRatio=0.95）、FontSize=36（23 轨）、ScrollDuration=18，200 条密集弹幕在 10s 内涌入：
	// 从 1280×800 缩放到 1854×1044 后，_animContainer 必须同步满高，轨道覆盖到下半屏（y > 850），
	// 且严格不挂载任何 overlapped=true 的溢出弹幕。
	comments := make([]danmaku.Comment, 200)
	for i := 0; i < 200; i++ {
		comments[i] = danmaku.Comment{
			CID:  int64(i + 1),
			P:    fmt.Sprintf("%.2f,1,16777215", float64(i)*0.05),
			Text: "满屏高密度测试弹幕",
		}
	}
	payload, st := danmaku.BuildRenderPayload(comments, danmaku.Options{
		DisplayRatio:   0.95,
		FontSize:       36,
		ScrollDuration: 18,
	}, true)
	require.Greater(t, st.Overlapped, 0, "测试样本应包含溢出重叠弹幕")

	raw, err := json.Marshal(payload)
	require.NoError(t, err)

	ok, containerH, layerCount, maxY, overlappedMounted := danmakuViewFullAreaForTest(string(raw), 10.5, 1280, 800, 1854, 1044)
	require.True(t, ok)
	assert.InDelta(t, 1044.0, containerH, 0.5, "_animContainer 必须随视图同步到完整高度")
	assert.GreaterOrEqual(t, layerCount, 23, "满屏高密度场景至少应铺满全部 23 条轨道")
	assert.Greater(t, maxY, 850.0, "弹幕必须覆盖到满屏下半区而非停在半屏")
	assert.Zero(t, overlappedMounted, "严格防重叠模式下不得挂载 overlapped=true 弹幕")
}

func TestDanmakuConcurrentLifecycleNoRaceOrDeadlock(t *testing.T) {
	r := NativeDanmaku()
	require.NotNil(t, r)

	payload, _ := danmaku.BuildRenderPayload([]danmaku.Comment{
		{CID: 1, P: "0.5,1,16777215", Text: "并发压测弹幕 A"},
		{CID: 2, P: "1.0,5,16776960", Text: "并发压测弹幕 B"},
		{CID: 3, P: "1.5,4,65535", Text: "并发压测弹幕 C"},
	}, danmaku.Options{}, true)

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		const workers = 16
		const iters = 50
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					switch (id + i) % 3 {
					case 0:
						p := payload
						p.Visible = i%2 == 0
						r.SetDanmaku(p)
					case 1:
						r.SetVisible(i%2 == 0)
					case 2:
						r.Clear()
					}
				}
			}(w)
		}
		wg.Wait()
		r.Clear()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("并发调用 NativeDanmaku SetDanmaku/SetVisible/Clear 发生死锁或超时")
	}
}
