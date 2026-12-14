package danmaku

import "math"

// Event 是一条完成排轨、可直接渲染的弹幕事件（ASS 与跨平台原生渲染共用）。
type Event struct {
	Start      float64 `json:"start"`                // 出现时间（秒）
	End        float64 `json:"end"`                  // 消失时间（秒）
	Mode       int     `json:"mode"`                 // ModeScroll / ModeBottom / ModeTop
	Color      int     `json:"color"`                // 0xRRGGBB
	Text       string  `json:"text"`                 // 已清洗正文
	Width      int     `json:"width"`                // 估算像素宽，滚动模式的 \move 终点与原生速度计算用
	Y          int     `json:"y"`                    // 纵坐标：滚动/顶部为文本上缘（\an7、\an8），底部为文本下缘（\an2）
	Overlapped bool    `json:"overlapped,omitempty"` // 无空闲轨道被强制重叠放置
}

// geometry 集中存放排轨需要的几何参数，全部由 Options 推导。
type geometry struct {
	// lineHeight 轨道行高 = round(FontSize × 1.2)。
	lineHeight int
	// availableH 弹幕可用垂直区域 = floor(PlayResY × DisplayRatio)。
	// 其下的空带留给正片内嵌字幕，弹幕不得越入。
	availableH int
	// trackCount 轨道数 = availableH / lineHeight，向下取整，至少 1（保底防除零）。
	trackCount int
}

func newGeometry(o Options) geometry {
	lh := int(math.Round(float64(o.FontSize) * 1.2))
	if lh < 1 {
		lh = 1
	}
	avail := int(float64(PlayResY) * o.DisplayRatio)
	n := avail / lh
	if n < 1 {
		n = 1
	}
	return geometry{lineHeight: lh, availableH: avail, trackCount: n}
}

// layout 对已按（时间升序、同刻按输入序）排好的弹幕逐条排轨，
// 返回同顺序的非 nil 事件列表和强制放置（允许重叠）的条数。
// 滚动、顶部、底部三类各用独立的轨道池，互不挤占。
func layout(items []parsed, o Options) ([]Event, int) {
	geo := newGeometry(o)
	scroll := newScrollTracks(geo.trackCount)
	top := newStillTracks(geo.trackCount)
	bottom := newStillTracks(geo.trackCount)

	events := make([]Event, 0, len(items))
	overlapped := 0
	for _, it := range items {
		w := textWidth(it.text, o.FontSize)
		ev := Event{Start: it.start, Mode: it.mode, Color: it.color, Text: it.text, Width: w}
		var track int
		var forced bool
		switch it.mode {
		case ModeTop:
			track, forced = top.place(it.start, o.StillDuration)
			// \an8 锚点在文本上缘：顶部第 i 条轨道的上缘 = i × 行高（自上而下排）。
			ev.Y = track * geo.lineHeight
			ev.End = it.start + o.StillDuration
		case ModeBottom:
			track, forced = bottom.place(it.start, o.StillDuration)
			// \an2 锚点在文本下缘：底部 0 号轨道的下缘贴住可用区域底边 availableH
			//（再往下是内嵌字幕保留区），自下而上每轨抬高一个行高。
			ev.Y = geo.availableH - track*geo.lineHeight
			ev.End = it.start + o.StillDuration
		default:
			track, forced = scroll.place(it.start, w, o.FontSize, o.ScrollDuration)
			ev.Y = track * geo.lineHeight
			ev.End = it.start + o.ScrollDuration
		}
		ev.Overlapped = forced
		if forced {
			overlapped++
		}
		events = append(events, ev)
	}
	return events, overlapped
}

// scrollSlot 记录一条滚动轨道上最后一条非重叠放置的弹幕。
// 只记最后一条非重叠弹幕即可：弹幕按时间升序放入，且溢出弹幕绝不覆盖槽位，
// 正常放置满足的水平安全间隔对更早的弹幕有严格传递性。
type scrollSlot struct {
	used  bool
	start float64 // tA：最后一条非重叠弹幕的出现时间
	width int     // LA：最后一条非重叠弹幕的估算像素宽
}

type scrollTracks struct{ slots []scrollSlot }

func newScrollTracks(n int) *scrollTracks {
	return &scrollTracks{slots: make([]scrollSlot, n)}
}

const (
	// minScrollGapPx 同轨前后滚动弹幕在 1920×1080 画布上的最小水平呼吸间距（像素）。
	minScrollGapPx = 48
	// scrollWidthPadPx 补偿字体描边与光栅化留白的固定宽度安全余量（像素）。
	scrollWidthPadPx = 12
)

// effectiveScrollWidth 在估算文本宽之上留出 10% 字体度量余量与描边留白，
// 避免实际渲染宽于估算值时同轨前后弹幕发生水平贴边或轻度重叠。
func effectiveScrollWidth(w int) int {
	if w < 0 {
		w = 0
	}
	return w + w/10 + scrollWidthPadPx
}

// scrollHorizontalGap 返回同轨相邻滚动弹幕之间的安全水平间距（至少 minScrollGapPx，大字号按 1×字号放大）。
func scrollHorizontalGap(fontSize int) int {
	if fontSize > minScrollGapPx {
		return fontSize
	}
	return minScrollGapPx
}

// place 为出现于 tB、宽 widthB 的滚动弹幕选轨，返回（轨道号, 是否溢出重叠）。
//
// 采用两趟防碰撞排轨策略：
//  1. 空轨优先：先自上而下寻找当前屏幕内无任何可见弹幕的轨道（未使用或前车已完全离屏 tB ≥ tA + d），
//     使弹幕自然铺满整个 DisplayRatio 显示区域，而不是长期挤在顶部几行。
//  2. 无碰撞复用：仅当显示区域内所有轨道均已有可见弹幕时，再寻找满足水平安全间隔 G 的轨道：
//     - 入场安全：tB ≥ tA + d·(LA+G)/(W+LA)（前车尾端距右缘已至少留出 G）；
//     - 离场安全：tB ≥ tA + d·(LB+G)/(W+LB)（前车离屏瞬间后车头端距左缘仍至少留出 G）。
//     匀速直线运动下两车间距单调变化，校验两端即可覆盖全程。
//  3. 溢出不破坏槽位：所有轨道均会碰撞时返回最早释放轨并标记 overlapped=true，
//     但不覆盖 s.slots[bestIdx]，防止被丢弃的溢出弹幕破坏后续正常弹幕的防碰撞状态。
func (s *scrollTracks) place(tB float64, widthB, fontSize int, d float64) (int, bool) {
	// 第一趟：优先选择当前完全空闲（无可见弹幕）的轨道，铺满可用显示区域。
	for i, slot := range s.slots {
		if !slot.used || tB >= slot.start+d {
			s.slots[i] = scrollSlot{used: true, start: tB, width: widthB}
			return i, false
		}
	}

	// 第二趟：所有轨道均有可见弹幕，按带水平安全间距的防追尾判据寻找最早可复用轨道。
	gap := scrollHorizontalGap(fontSize)
	effB := effectiveScrollWidth(widthB)
	exit := d * float64(effB+gap) / float64(PlayResX+effB) // 条件 2：后车不追尾前车离屏

	bestIdx, bestFree := 0, math.Inf(1)
	for i, slot := range s.slots {
		effA := effectiveScrollWidth(slot.width)
		entry := d * float64(effA+gap) / float64(PlayResX+effA) // 条件 1：前车尾端留出安全间距
		freeAt := slot.start + math.Max(entry, exit)
		if tB >= freeAt {
			s.slots[i] = scrollSlot{used: true, start: tB, width: widthB}
			return i, false
		}
		if freeAt < bestFree {
			bestIdx, bestFree = i, freeAt
		}
	}
	// 所有轨道全忙：标记溢出重叠，但不覆盖原有非重叠占位记录。
	return bestIdx, true
}

// stillTracks 维护顶部/底部固定弹幕每条轨道的占用截止时刻（零值 0 表示从未占用）。
type stillTracks struct{ freeAt []float64 }

func newStillTracks(n int) *stillTracks {
	return &stillTracks{freeAt: make([]float64, n)}
}

// place 为固定弹幕选轨：一条弹幕占用其轨道 [tB, tB+still)。
// 从 0 号轨开始找第一条空闲的；全忙时返回最早空闲轨并标记重叠，不覆盖原有非重叠占位。
func (s *stillTracks) place(tB, still float64) (int, bool) {
	bestIdx, bestFree := 0, math.Inf(1)
	for i, free := range s.freeAt {
		if tB >= free {
			s.freeAt[i] = tB + still
			return i, false
		}
		if free < bestFree {
			bestIdx, bestFree = i, free
		}
	}
	return bestIdx, true
}

// textWidth 估算正文的渲染像素宽，用于滚动速度与 \move 终点计算。
// 逐 rune 简化判定（不引入完整 East Asian Width 数据表，够用即可）：
//   - ASCII 与 Unicode 半角形式区段 ≈ 0.5 × 字号；
//   - 其余（CJK、全角标点、Emoji 等）≈ 1.0 × 字号。
//
// 用整数“半宽单位”累加后一次性换算并向上取整，全程整数运算保证确定性。
func textWidth(text string, fontSize int) int {
	halfUnits := 0
	for _, r := range text {
		if isHalfWidthRune(r) {
			halfUnits++
		} else {
			halfUnits += 2
		}
	}
	return (halfUnits*fontSize + 1) / 2 // 等价 ceil(halfUnits × fontSize / 2)
}

// isHalfWidthRune 判定字符是否按半宽估算：ASCII，以及
// U+FF61..U+FFDC（半角片假名、半角谚文）、U+FFE8..U+FFEE（半角符号）。
func isHalfWidthRune(r rune) bool {
	if r < 0x80 {
		return true
	}
	return (r >= 0xFF61 && r <= 0xFFDC) || (r >= 0xFFE8 && r <= 0xFFEE)
}
