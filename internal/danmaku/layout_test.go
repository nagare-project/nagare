package danmaku

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextWidth(t *testing.T) {
	assert.Equal(t, 24, textWidth("a", 48), "ASCII 半宽 = 0.5 × 字号")
	assert.Equal(t, 96, textWidth("字字", 48), "CJK 全宽 = 1.0 × 字号")
	assert.Equal(t, 72, textWidth("a字", 48), "混排逐 rune 累加")
	assert.Equal(t, 25, textWidth("a", 49), "奇数乘积向上取整")
	assert.Equal(t, 24, textWidth("ｱ", 48), "半角片假名按半宽")
	assert.Equal(t, 48, textWidth("！", 48), "全角标点按全宽")
}

func TestScrollSameTimeDifferentTracks(t *testing.T) {
	out, st := Convert([]Comment{
		{CID: 1, P: "0,1,16777215", Text: "同时出现一"},
		{CID: 2, P: "0,1,16777215", Text: "同时出现二"},
	}, Options{})
	require.Equal(t, 2, st.Converted)
	assert.Zero(t, st.Overlapped)
	lines := dialogueLines(t, out)
	// 默认字号 48 → 行高 round(48×1.2)=58：0 号轨 y=0，1 号轨 y=58。
	assert.Contains(t, lines[0], `\move(1920,0,`)
	assert.Contains(t, lines[1], `\move(1920,58,`)
}

func TestScrollChasePushedToNextTrack(t *testing.T) {
	// 单轨场景（FontSize=480 → 行高 576 → availableH=777 → 仅 1 条轨道）：
	// 验证第二趟无碰撞复用判据（含 10% 宽度余量与水平安全间距）：
	// 0 号轨先放一条短弹幕，0.5s 后来一条长弹幕（快车会追尾）→ 标记重叠；
	// 晚到满足离场安全间隔之后 → 无碰撞安全复用 0 号轨。
	long := strings.Repeat("追", 10)
	optsOneTrack := Options{FontSize: 480, DisplayRatio: 0.72, ScrollDuration: 12}

	_, stChase := Layout([]Comment{
		{CID: 1, P: "0,1,16777215", Text: "a"},
		{CID: 2, P: "0.5,1,16777215", Text: long},
	}, optsOneTrack)
	assert.Equal(t, 1, stChase.Overlapped, "快车会追尾慢车 → 不可安全复用该轨")

	// 计算安全间隔：effB = 4800 + 480 + 12 = 5292, gap = 480 → exit = 12 * 5772 / (1920 + 5292) ≈ 9.60s
	eventsSafe, stSafe := Layout([]Comment{
		{CID: 1, P: "0,1,16777215", Text: "a"},
		{CID: 2, P: "9.8,1,16777215", Text: long},
	}, optsOneTrack)
	require.Len(t, eventsSafe, 2)
	assert.Zero(t, stSafe.Overlapped, "满足带水平安全间距的防追尾判据后可安全复用 0 号轨")
	assert.Equal(t, 0, eventsSafe[1].Y)

	// 多轨场景：前车仍在屏内（4.1 < 12.0）时，空轨优先策略应铺到 1 号空轨而非急于回塞 0 号轨。
	outMulti, stMulti := Convert([]Comment{
		{CID: 1, P: "0,1,16777215", Text: "ab"},
		{CID: 2, P: "4.1,1,16777215", Text: strings.Repeat("追", 20)},
	}, Options{})
	assert.Zero(t, stMulti.Overlapped)
	linesMulti := dialogueLines(t, outMulti)
	assert.Contains(t, linesMulti[0], `\move(1920,0,`)
	assert.Contains(t, linesMulti[1], `\move(1920,58,`, "有空轨时优先铺开到下一条空轨")
}

func TestScrollSpreadsAcrossFullDisplayArea(t *testing.T) {
	// 满屏（DisplayRatio=0.95）、极小字号（FontSize=36，行高 43 → 23 条轨道）、慢速（ScrollDuration=18）：
	// 23 条每隔 0.6s 出现的弹幕必须自然铺满全部 23 条轨道（y 从 0 到 22*43=946），不得全部挤在上半屏。
	opts := Options{DisplayRatio: 0.95, FontSize: 36, ScrollDuration: 18}
	comments := make([]Comment, 23)
	for i := 0; i < 23; i++ {
		comments[i] = Comment{
			CID:  int64(i + 1),
			P:    formatTestSec(float64(i)*0.6) + ",1,16777215",
			Text: "测试弹幕",
		}
	}
	events, st := Layout(comments, opts)
	require.Len(t, events, 23)
	assert.Zero(t, st.Overlapped)

	seenY := make(map[int]bool, 23)
	maxY := 0
	for _, ev := range events {
		seenY[ev.Y] = true
		if ev.Y > maxY {
			maxY = ev.Y
		}
	}
	assert.Len(t, seenY, 23, "23 条在屏弹幕应铺满全部 23 条轨道")
	assert.Equal(t, 22*43, maxY, "最底一条应落到第 23 轨（y=946）")
}

func TestScrollOverflowDoesNotCorruptTrackSlot(t *testing.T) {
	// 仅 1 条轨道：长弹幕 A 在 t=0 入场，需约 4.7s 才完全清出入场安全区。
	// 短弹幕 B 在 t=0.5 溢出被标记 Overlapped=true；随后短弹幕 C 在 t=1.5 到达。
	// 若 B 错误覆盖了轨道槽位，C 会按短弹幕 B 的 0.8s 释放时间被误判为 Overlapped=false 并撞在 A 身上。
	// 正确行为：B 不覆盖槽位，C 仍被判定为 Overlapped=true；待 A 真正释放后的 D 才为 Overlapped=false。
	opts := Options{FontSize: 480, DisplayRatio: 0.72, ScrollDuration: 12}
	events, st := Layout([]Comment{
		{CID: 1, P: "0.0,1,16777215", Text: "很长很长的一条弹幕"},
		{CID: 2, P: "0.5,1,16777215", Text: "短"},
		{CID: 3, P: "1.5,1,16777215", Text: "短"},
		{CID: 4, P: "10.0,1,16777215", Text: "晚"},
	}, opts)
	require.Len(t, events, 4)
	assert.False(t, events[0].Overlapped)
	assert.True(t, events[1].Overlapped, "B 溢出应标记重叠")
	assert.True(t, events[2].Overlapped, "B 不得破坏槽位，C 仍与长弹幕 A 冲突")
	assert.False(t, events[3].Overlapped, "A 释放后 D 应正常放置")
	assert.Equal(t, 2, st.Overlapped)
}

func TestScrollNonOverlappedHorizontalGapInvariant(t *testing.T) {
	// 高密度 300 条混合中英文长短弹幕压测（满屏 23 轨）：
	// 任意同一轨道上所有 Overlapped==false 的弹幕，在任意时刻按保守实际渲染宽度（1.08*width + 10）计算
	// 均绝不允许发生水平重叠。
	opts := Options{DisplayRatio: 0.95, FontSize: 36, ScrollDuration: 18}
	samples := []string{
		"短",
		"前方高能预警！",
		"这段感情里她谁都没为啥镜头这么多啊",
		"1/3的时间全给mmk了真的看不懂啊",
		"npd是不是觉得自己没错这里主要是受挫之后的后悔",
	}
	comments := make([]Comment, 300)
	for i := 0; i < 300; i++ {
		comments[i] = Comment{
			CID:  int64(i + 1),
			P:    formatTestSec(float64(i)*0.08) + ",1,16777215",
			Text: samples[i%len(samples)],
		}
	}
	events, st := Layout(comments, opts)
	require.Len(t, events, 300)
	assert.Greater(t, st.Overlapped, 0, "高密度压测应触发溢出标记")

	byTrack := make(map[int][]Event)
	for _, ev := range events {
		if !ev.Overlapped && ev.Mode == ModeScroll {
			byTrack[ev.Y] = append(byTrack[ev.Y], ev)
		}
	}
	assert.Len(t, byTrack, 23, "高密度压测应铺满全部 23 条轨道")

	for y, track := range byTrack {
		for i := 1; i < len(track); i++ {
			a, b := track[i-1], track[i]
			wA := float64(a.Width)*1.08 + 10.0
			wB := float64(b.Width)*1.08 + 10.0
			// 检查重叠活跃区间 [b.Start, a.End] 的两端：线性运动下两端无重叠即全程无重叠。
			if b.Start < a.End {
				for _, tm := range []float64{b.Start, a.End} {
					xA := float64(PlayResX) - (float64(PlayResX)+wA)*((tm-a.Start)/(a.End-a.Start))
					xB := float64(PlayResX) - (float64(PlayResX)+wB)*((tm-b.Start)/(b.End-b.Start))
					assert.Greater(t, xB-(xA+wA), 0.0,
						"track y=%d t=%.2f 发生水平碰撞: A=[%.1f..%.1f] B=[%.1f..]", y, tm, xA, xA+wA, xB)
				}
			}
		}
	}
}

func formatTestSec(sec float64) string {
	// 简单保留两位小数构造 dandanplay p 字段时间戳。
	whole := int(sec)
	frac := int((sec-float64(whole))*100 + 0.5)
	if frac >= 100 {
		whole++
		frac -= 100
	}
	b := make([]byte, 0, 8)
	// 简单十进制拼串避免多余依赖
	if whole == 0 {
		b = append(b, '0')
	} else {
		var tmp [12]byte
		n := 0
		for w := whole; w > 0; w /= 10 {
			tmp[n] = byte('0' + w%10)
			n++
		}
		for i := n - 1; i >= 0; i-- {
			b = append(b, tmp[i])
		}
	}
	b = append(b, '.', byte('0'+frac/10), byte('0'+frac%10))
	return string(b)
}

func TestScrollOverflowForcesPlacement(t *testing.T) {
	// 默认几何：可用高 floor(1080×0.72)=777，行高 58 → 13 条滚动轨道。
	// 同一时刻塞 15 条 → 前 13 条各占一轨，后 2 条强制放置并计入 Overlapped，
	// 但输出一条不少。
	comments := make([]Comment, 0, 15)
	for i := 0; i < 15; i++ {
		comments = append(comments, Comment{CID: int64(i), P: "0,1,16777215", Text: "满屏弹幕"})
	}
	out, st := Convert(comments, Options{})
	assert.Equal(t, 15, st.Converted, "强制放置不丢弃任何弹幕")
	assert.Equal(t, 2, st.Overlapped)
	assert.Len(t, dialogueLines(t, out), 15)
}

func TestStillTracksAllocation(t *testing.T) {
	out, st := Convert([]Comment{
		{CID: 1, P: "0,5,16777215", Text: "顶一"},
		{CID: 2, P: "0,5,16777215", Text: "顶二"}, // 同刻 → 顶部第二轨
		{CID: 3, P: "6,5,16777215", Text: "顶三"}, // 0+5=5 ≤ 6 → 复用 0 号顶轨
		{CID: 4, P: "0,4,16777215", Text: "底一"},
		{CID: 5, P: "1,4,16777215", Text: "底二"}, // 0 号底轨占用到 5 → 上抬一轨
	}, Options{})
	require.Equal(t, 5, st.Converted)
	lines := dialogueLines(t, out)
	require.Len(t, lines, 5)
	// 排序后顺序：顶一(0) 顶二(0) 底一(0) 底二(1) 顶三(6)。
	assert.Contains(t, lines[0], `\an8\pos(960,0)`, "顶部自上而下：0 号轨 y=0")
	assert.Contains(t, lines[1], `\an8\pos(960,58)`, "顶部 1 号轨 y=58")
	assert.Contains(t, lines[2], `\an2\pos(960,777)`, "底部 0 号轨下缘贴可用区域底边 777")
	assert.Contains(t, lines[3], `\an2\pos(960,719)`, "底部 1 号轨上抬一个行高")
	assert.Contains(t, lines[4], `\an8\pos(960,0)`, "占用期满后复用 0 号顶轨")
}

func TestStillOverflowForcesPlacement(t *testing.T) {
	// 13 条顶轨全占后再来一条 → 无空轨，强制放置并计数。
	comments := make([]Comment, 0, 14)
	for i := 0; i < 14; i++ {
		comments = append(comments, Comment{CID: int64(i), P: "0,5,16777215", Text: "顶部"})
	}
	_, st := Convert(comments, Options{})
	assert.Equal(t, 14, st.Converted)
	assert.Equal(t, 1, st.Overlapped)
}

func TestForcedPlacementPicksEarliestFreeTrack(t *testing.T) {
	// FontSize 300 → 行高 360 → floor(777/360)=2 条轨。
	// t=0 占 0 号轨（空闲于 5），t=1 占 1 号轨（空闲于 6），t=2 全忙 →
	// 强制放置应选最早空闲的 0 号轨（y=0），而不是随便挑一条。
	out, st := Convert([]Comment{
		{CID: 1, P: "0,5,16777215", Text: "一"},
		{CID: 2, P: "1,5,16777215", Text: "二"},
		{CID: 3, P: "2,5,16777215", Text: "三"},
	}, Options{FontSize: 300})
	assert.Equal(t, 1, st.Overlapped)
	lines := dialogueLines(t, out)
	require.Len(t, lines, 3)
	assert.Contains(t, lines[2], `\an8\pos(960,0)`, "强制放置选最早空闲的轨道")
}
