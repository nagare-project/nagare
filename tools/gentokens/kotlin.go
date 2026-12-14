package main

import (
	"fmt"
	"math"
	"strings"
)

const kotlinHeader = `// 由 tools/gentokens 从 design/tokens.json 生成，不要手改。
// 改 token：编辑 design/tokens.json，再在仓库根目录运行 go generate ./...（CI 检查生成文件是最新的）。
// 规则与用法见仓库根目录的 DESIGN.md。
//
// 颜色：使用与 tokens.json 一致的固定 sRGB 值（Color(0xAARRGGBBL)）；App 固定暗色主题。
// 尺寸：间距、圆角、布局使用 dp；字号由 NagareTextToken 提供 sp / 字重 / 字距（em）。

package com.nagare.app.ui.theme

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
`

// renderKotlin 写 Android（Jetpack Compose）用的常量：Color、文字样式、间距、圆角、布局、时长、缓动。
func renderKotlin(f *tokenFile) []byte {
	w := &kotlinWriter{}
	w.b.WriteString(kotlinHeader)

	w.open("NagareColor", "颜色（Jetpack Compose）")
	for _, c := range f.Colors {
		if !hasKotlinTarget(c.Targets) {
			continue
		}
		w.doc(fmt.Sprintf("%s · %s", c.Use, c.Value))
		w.line("val %s: Color = %s", camelCase(c.Name), kotlinColorLiteral(c.rgba))
	}
	w.close()

	w.open("NagarePosterTone", "海报色阶没有色相时的中性值。有色相时用服务端按 OKLCH 算好的 sRGB 值")
	for _, t := range f.PosterTones {
		w.doc(fmt.Sprintf("%s；%s", oklchLabel(t), t.Use))
		w.line("val %s: Color = %s", camelCase(t.Name), kotlinColorLiteral(neutralTone(t.L)))
	}
	w.close()

	w.b.WriteString(`
/**
 * 一档文字样式。
 * sizeSp 为字号（sp），weight 为字重（100–900），trackingEm 为字距（em）。
 */
data class NagareTextToken(
    val sizeSp: Float,
    val weight: Int,
    val trackingEm: Float,
)
`)
	w.open("NagareType", "字号阶梯")
	for _, t := range f.Type {
		if !hasKotlinTarget(t.Targets) {
			continue
		}
		w.doc(fmt.Sprintf("%s · %spx / %d", t.Use, fmtNum(t.Size), t.Weight))
		w.line("val %s: NagareTextToken = NagareTextToken(sizeSp = %s, weight = %d, trackingEm = %s)",
			camelCase(t.Name), kotlinFloat(t.Size), t.Weight, kotlinFloat(t.Tracking))
	}
	w.close()

	w.dpNums("NagareSpacing", "间距（dp）", f.Spacing)
	w.dpNums("NagareRadius", "圆角（dp）", f.Radii)
	w.dpNums("NagareLayout", "布局（dp）", f.Layout)
	w.intNums("NagareDuration", "时长（毫秒）", f.Durations)

	w.b.WriteString(`
/** cubic-bezier 缓动的四个控制点，用于 Compose CubicBezierEasing(x1, y1, x2, y2) */
data class CubicBezier(
    val x1: Float,
    val y1: Float,
    val x2: Float,
    val y2: Float,
)
`)
	w.open("NagareEasing", "缓动")
	for _, e := range f.Easings {
		w.doc(e.Use)
		w.line("val %s: CubicBezier = CubicBezier(%s, %s, %s, %s)",
			camelCase(e.Name),
			kotlinFloat(e.Value[0]), kotlinFloat(e.Value[1]),
			kotlinFloat(e.Value[2]), kotlinFloat(e.Value[3]))
	}
	w.close()
	return []byte(w.b.String())
}

type kotlinWriter struct{ b strings.Builder }

func (w *kotlinWriter) open(name, doc string) {
	fmt.Fprintf(&w.b, "\n/** %s */\nobject %s {\n", doc, name)
}

func (w *kotlinWriter) close() { w.b.WriteString("}\n") }

func (w *kotlinWriter) doc(s string) { fmt.Fprintf(&w.b, "    /** %s */\n", s) }

func (w *kotlinWriter) line(format string, args ...any) {
	fmt.Fprintf(&w.b, "    "+format+"\n", args...)
}

// dpNums 写一组 dp 常量；整组都不输出到 Kotlin 时不写空 object。
func (w *kotlinWriter) dpNums(name, doc string, ts []numToken) {
	var kept []numToken
	for _, t := range ts {
		if hasKotlinTarget(t.Targets) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		return
	}
	w.open(name, doc)
	for _, t := range kept {
		w.doc(t.Use)
		w.line("val %s: Dp = %s.dp", camelCase(t.Name), fmtNum(t.Value))
	}
	w.close()
}

// intNums 写一组整数毫秒常量；整组都不输出到 Kotlin 时不写空 object。
func (w *kotlinWriter) intNums(name, doc string, ts []numToken) {
	var kept []numToken
	for _, t := range ts {
		if hasKotlinTarget(t.Targets) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		return
	}
	w.open(name, doc)
	for _, t := range kept {
		w.doc(t.Use)
		w.line("const val %s: Int = %d", camelCase(t.Name), int(math.Round(t.Value)))
	}
	w.close()
}

// hasKotlinTarget 报告 token 是否输出到 Android（Kotlin）。
// 省略 targets 时走 allTargets（含 kotlin）；显式写 targets 时，
// 既认 kotlin，也沿用 swift（移动端共用的 edge-gesture、banner 等）。
func hasKotlinTarget(ts []string) bool {
	return hasTarget(ts, allTargets, targetKotlin) || hasTarget(ts, allTargets, targetSwift)
}

// kotlinColorLiteral 输出 Jetpack Compose 的 Color(0xAARRGGBBL) 字面量。
func kotlinColorLiteral(c rgba) string {
	alpha := uint8(math.Round(c.A * 255))
	return fmt.Sprintf("Color(0x%02X%02X%02X%02XL)", alpha, c.R, c.G, c.B)
}

func kotlinFloat(v float64) string {
	if v == 0 {
		return "0f"
	}
	return fmtNum(v) + "f"
}
