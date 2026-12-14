// 由 tools/gentokens 从 design/tokens.json 生成，不要手改。
// 改 token：编辑 design/tokens.json，再在仓库根目录运行 go generate ./...（CI 检查生成文件是最新的）。
// 规则与用法见仓库根目录的 DESIGN.md。
//
// 颜色：使用与 tokens.json 一致的固定 sRGB 值（Color(0xAARRGGBBL)）；App 固定暗色主题。
// 尺寸：间距、圆角、布局使用 dp；字号由 NagareTextToken 提供 sp / 字重 / 字距（em）。

package com.nagare.app.ui.theme

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp

/** 颜色（Jetpack Compose） */
object NagareColor {
    /** 页面底色 · #000000 */
    val bg: Color = Color(0xFF000000L)
    /** 次要文字 · rgba(235, 235, 245, 0.6) */
    val textSecondary: Color = Color(0x99EBEBF5L)
    /** 可点击（在 bg 上 5.76:1，写进 use 的对比度要与实算一致） · #0a84ff */
    val accent: Color = Color(0xFF0A84FFL)
    /** 占位符 · rgba(235, 235, 245, 0.3) */
    val textTertiary: Color = Color(0x4DEBEBF5L)
    /** 只读信息，固定值 · #5ac8fa */
    val teal: Color = Color(0xFF5AC8FAL)
}

/** 海报色阶没有色相时的中性值。有色相时用服务端按 OKLCH 算好的 sRGB 值 */
object NagarePosterTone {
    /** oklch(76% 0.085 h)；强调文字 */
    val posterTone: Color = Color(0xFFB1B1B1L)
    /** oklch(24% 0.045 h)；填充 */
    val posterToneLow: Color = Color(0xFF1F1F1FL)
}

/**
 * 一档文字样式。
 * sizeSp 为字号（sp），weight 为字重（100–900），trackingEm 为字距（em）。
 */
data class NagareTextToken(
    val sizeSp: Float,
    val weight: Int,
    val trackingEm: Float,
)

/** 字号阶梯 */
object NagareType {
    /** 正文 · 16px / 400 */
    val body: NagareTextToken = NagareTextToken(sizeSp = 16f, weight = 400, trackingEm = 0f)
    /** 字标 · 20px / 700 */
    val wordmark: NagareTextToken = NagareTextToken(sizeSp = 20f, weight = 700, trackingEm = -0.01f)
}

/** 间距（dp） */
object NagareSpacing {
    /** 基础单位 */
    val sm: Dp = 8.dp
}

/** 圆角（dp） */
object NagareRadius {
    /** 卡片 */
    val md: Dp = 12.dp
}

/** 布局（dp） */
object NagareLayout {
    /** 触控目标 */
    val touchMin: Dp = 44.dp
}

/** 时长（毫秒） */
object NagareDuration {
    /** 提示进场 */
    const val toastIn: Int = 260
}

/** cubic-bezier 缓动的四个控制点，用于 Compose CubicBezierEasing(x1, y1, x2, y2) */
data class CubicBezier(
    val x1: Float,
    val y1: Float,
    val x2: Float,
    val y2: Float,
)

/** 缓动 */
object NagareEasing {
    /** 默认缓动 */
    val standard: CubicBezier = CubicBezier(0.4f, 0f, 0.2f, 1f)
}
