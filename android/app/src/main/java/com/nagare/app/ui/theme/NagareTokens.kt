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
    /** 页面底色（Level 0） · #000000 */
    val bg: Color = Color(0xFF000000L)
    /** 卡片、面板、侧栏（Level 1） · #1c1c1e */
    val bgCard: Color = Color(0xFF1C1C1EL)
    /** 浮层、输入框、弹窗（Level 2 / 3） · #2c2c2e */
    val bgElevated: Color = Color(0xFF2C2C2EL)
    /** 次要填充：ghost 按钮、标签底、圆形图标按钮 · rgba(120, 120, 128, 0.12) */
    val bgFill: Color = Color(0x1F787880L)
    /** 次要填充的悬停态 · rgba(120, 120, 128, 0.2) */
    val bgFillHover: Color = Color(0x33787880L)
    /** 半透明分隔线、三级按钮描边（系统 separator 深色是 0.6，不一致，写固定值） · rgba(84, 84, 88, 0.65) */
    val separator: Color = Color(0xA6545458L)
    /** 不透明分隔线、卡片边框 · #38383a */
    val separatorOpaque: Color = Color(0xFF38383AL)
    /** 列表行之间的发丝线、顶栏玻璃底边 · rgba(255, 255, 255, 0.07) */
    val hairline: Color = Color(0x12FFFFFFL)
    /** 列表行悬停时浮起的面 · rgba(255, 255, 255, 0.045) */
    val rowHover: Color = Color(0x0BFFFFFFL)
    /** 模态遮罩 · rgba(0, 0, 0, 0.6) */
    val overlay: Color = Color(0x99000000L)
    /** 可点击色：链接、焦点环、进度条、选中态；实心按钮的底改用 accent-fill，浮层上的蓝字改用 accent-on-elevated · #0a84ff */
    val accent: Color = Color(0xFF0A84FFL)
    /** 链接与蓝字的悬停态 · #409cff */
    val accentHover: Color = Color(0xFF409CFFL)
    /** 浮层（bg-elevated：弹窗、菜单、弹层）上的蓝字与链接（4.92:1） · #409cff */
    val accentOnElevated: Color = Color(0xFF409CFFL)
    /** 实心主按钮的底（白字 4.90:1） · #0070d6 */
    val accentFill: Color = Color(0xFF0070D6L)
    /** 实心主按钮的悬停态（白字 4.61:1） · #0274de */
    val accentFillHover: Color = Color(0xFF0274DEL)
    /** 实心主按钮的按下态（白字 5.57:1） · #0066cc */
    val accentFillActive: Color = Color(0xFF0066CCL)
    /** 选中项的底、可点击色的轻填充 · rgba(10, 132, 255, 0.12) */
    val accentDim: Color = Color(0x1F0A84FFL)
    /** 焦点环：不透明的实线 outline，所有可交互元素共用这一个，不随海报色变 · #0a84ff */
    val focusRing: Color = Color(0xFF0A84FFL)
    /** 只读信息：信息标签、弹幕分区、只读高亮；不可点击 · #5ac8fa */
    val teal: Color = Color(0xFF5AC8FAL)
    /** teal 的底色填充 · rgba(90, 200, 250, 0.1) */
    val tealDim: Color = Color(0x1A5AC8FAL)
    /** 主文字 · #ffffff */
    val text: Color = Color(0xFFFFFFFFL)
    /** 要读的次要文字：说明、徽标、元信息、caption · rgba(235, 235, 245, 0.6) */
    val textSecondary: Color = Color(0x99EBEBF5L)
    /** 只用于占位符、禁用态、纯装饰；不写要读的字 · rgba(235, 235, 245, 0.3) */
    val textTertiary: Color = Color(0x4DEBEBF5L)
    /** 只用于禁用态 · rgba(235, 235, 245, 0.18) */
    val textQuaternary: Color = Color(0x2EEBEBF5L)
    /** 顶栏链接的安静态 · rgba(235, 235, 245, 0.66) */
    val navLink: Color = Color(0xA8EBEBF5L)
    /** 已看完、同步成功、已完结 · #30d158 */
    val success: Color = Color(0xFF30D158L)
    /** 成功徽标的底 · rgba(48, 209, 88, 0.12) */
    val successDim: Color = Color(0x1F30D158L)
    /** 连载中、待确认、需要注意 · #ff9f0a */
    val warning: Color = Color(0xFFFF9F0AL)
    /** 警示徽标的底 · rgba(255, 159, 10, 0.12) */
    val warningDim: Color = Color(0x1FFF9F0AL)
    /** 错误文字与图标；危险按钮的底改用 error-fill，浮层上的红字改用 error-on-elevated · #ff453a */
    val error: Color = Color(0xFFFF453AL)
    /** 浮层上的红字、全局提示里的失败图标（4.94:1） · #ff6961 */
    val errorOnElevated: Color = Color(0xFFFF6961L)
    /** 危险按钮的底（白字 4.87:1） · #d63027 */
    val errorFill: Color = Color(0xFFD63027L)
    /** 危险按钮的悬停态（白字 4.62:1） · #dc332a */
    val errorFillHover: Color = Color(0xFFDC332AL)
    /** 危险按钮的按下态（白字 5.56:1） · #c8281f */
    val errorFillActive: Color = Color(0xFFC8281FL)
    /** 错误徽标的底 · rgba(255, 69, 58, 0.12) */
    val errorDim: Color = Color(0x1FFF453AL)
    /** 信息提示（与 teal 同值） · #5ac8fa */
    val info: Color = Color(0xFF5AC8FAL)
    /** 顶栏毛玻璃（配 saturate(160%) blur(16px)） · rgba(9, 9, 11, 0.78) */
    val glassNav: Color = Color(0xC709090BL)
    /** 作品页 hero 的工具按钮（玻璃·轻） · rgba(255, 255, 255, 0.08) */
    val glassLight: Color = Color(0x14FFFFFFL)
    /** 玻璃·轻的描边 · rgba(255, 255, 255, 0.13) */
    val glassLightBorder: Color = Color(0x21FFFFFFL)
    /** 作品页 hero 的次级入口（玻璃·重） · rgba(255, 255, 255, 0.12) */
    val glassHeavy: Color = Color(0x1FFFFFFFL)
    /** 玻璃·重的描边 · rgba(255, 255, 255, 0.2) */
    val glassHeavyBorder: Color = Color(0x33FFFFFFL)
    /** 下拉菜单、弹层的底（配 blur） · rgba(24, 24, 28, 0.96) */
    val popover: Color = Color(0xF518181CL)
    /** 弹层描边 · rgba(255, 255, 255, 0.08) */
    val popoverBorder: Color = Color(0x14FFFFFFL)
    /** 全局提示胶囊的底（配 blur(20px) saturate(150%)） · rgba(18, 18, 22, 0.94) */
    val toast: Color = Color(0xF0121216L)
    /** 全局提示胶囊的描边 · rgba(255, 255, 255, 0.12) */
    val toastBorder: Color = Color(0x1FFFFFFFL)
    /** 压在封面上的徽标底（配 blur(8px)），只让文字带颜色；播放器进度条上的悬停时间也用它 · rgba(0, 0, 0, 0.75) */
    val badgeScrim: Color = Color(0xBF000000L)
}

/** 海报色阶没有色相时的中性值。有色相时用服务端按 OKLCH 算好的 sRGB 值 */
object NagarePosterTone {
    /** oklch(76% 0.085 h)；作品页强调文字、图标、悬停态、主按钮的底 */
    val posterTone: Color = Color(0xFFB1B1B1L)
    /** oklch(68% 0.07 h)；压低一档的小标签；色阶里最后一档能写字的颜色 */
    val posterToneQuiet: Color = Color(0xFF989898L)
    /** oklch(52% 0.07 h)；边框、分隔线（非文字；只在 --bg 上 ≥3:1，卡片与浮层上要用就先在 contrast 里声明并换更亮一档） */
    val posterToneMid: Color = Color(0xFF696969L)
    /** oklch(24% 0.045 h)；tint 底、chip 填充（纯装饰） */
    val posterToneLow: Color = Color(0xFF1F1F1FL)
    /** oklch(15% 0.03 h)；以 poster-tone 为底的主按钮上的字 */
    val posterOnTone: Color = Color(0xFF0B0B0BL)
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
    /** 发现页横幅标题（手机 32px） · 48px / 800 */
    val display: NagareTextToken = NagareTextToken(sizeSp = 48f, weight = 800, trackingEm = -0.03f)
    /** 页面主标题（手机 24px） · 32px / 700 */
    val h1: NagareTextToken = NagareTextToken(sizeSp = 32f, weight = 700, trackingEm = -0.02f)
    /** 区块标题（手机 20px） · 24px / 600 */
    val h2: NagareTextToken = NagareTextToken(sizeSp = 24f, weight = 600, trackingEm = -0.02f)
    /** 子区块标题 · 18px / 600 */
    val h3: NagareTextToken = NagareTextToken(sizeSp = 18f, weight = 600, trackingEm = -0.02f)
    /** 正文 · 16px / 400 */
    val body: NagareTextToken = NagareTextToken(sizeSp = 16f, weight = 400, trackingEm = 0f)
    /** 辅助正文 · 15px / 400 */
    val bodySm: NagareTextToken = NagareTextToken(sizeSp = 15f, weight = 400, trackingEm = 0f)
    /** UI 标签、按钮 · 14px / 500 */
    val label: NagareTextToken = NagareTextToken(sizeSp = 14f, weight = 500, trackingEm = 0f)
    /** 次要说明（颜色用 text-secondary） · 13px / 400 */
    val caption: NagareTextToken = NagareTextToken(sizeSp = 13f, weight = 400, trackingEm = 0f)
    /** 徽标、角标 · 11px / 500 */
    val micro: NagareTextToken = NagareTextToken(sizeSp = 11f, weight = 500, trackingEm = 0f)
    /** 字标「tomoru」（iOS 也用打包的 Sora，固定字号） · 20px / 700 */
    val wordmark: NagareTextToken = NagareTextToken(sizeSp = 20f, weight = 700, trackingEm = -0.01f)
    /** 罗马音标题（大写）；iOS 用系统字体 · 12px / 500 */
    val romaji: NagareTextToken = NagareTextToken(sizeSp = 12f, weight = 500, trackingEm = 0.1f)
}

/** 间距（dp） */
object NagareSpacing {
    /** 图标间距、极小 gap */
    val xs: Dp = 4.dp
    /** 基础单位、元素内间距 */
    val sm: Dp = 8.dp
    /** 组件内边距 */
    val md: Dp = 16.dp
    /** 区块间距、容器内边距 */
    val lg: Dp = 24.dp
    /** 大区块间距 */
    val xl: Dp = 32.dp
    /** 区块内部分隔 */
    val xxl: Dp = 48.dp
    /** 页面区块分隔 */
    val xxxl: Dp = 64.dp
}

/** 圆角（dp） */
object NagareRadius {
    /** 输入框、按钮 */
    val sm: Dp = 8.dp
    /** 卡片、封面 */
    val md: Dp = 12.dp
    /** 模块面板、大卡片（卡片的上限） */
    val lg: Dp = 16.dp
    /** 只用于大弹窗、底部面板 */
    val xl: Dp = 20.dp
    /** 徽标、头像、标签、胶囊 */
    val full: Dp = 9999.dp
}

/** 布局（dp） */
object NagareLayout {
    /** 触控目标最小尺寸 */
    val touchMin: Dp = 44.dp
    /** iOS 播放器屏幕边缘不接手势的宽度（pt） */
    val edgeGesture: Dp = 20.dp
}

/** 时长（毫秒） */
object NagareDuration {
    /** 图标状态切换（50–100ms 档） */
    const val micro: Int = 100
    /** 按钮悬停、颜色过渡（150–250ms 档） */
    const val short: Int = 150
    /** 卡片悬停与进场、模态框（250–400ms 档） */
    const val medium: Int = 250
    /** 页面转场（400–700ms 档） */
    const val long: Int = 500
    /** 提示进场 */
    const val toastIn: Int = 260
    /** 提示退场 */
    const val toastOut: Int = 180
    /** 整页随海报色相过渡 */
    const val tone: Int = 900
    /** 发现页横幅自动切换的间隔（有暂停规则） */
    const val banner: Int = 8000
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
    /** 所有状态转换的默认缓动 */
    val standard: CubicBezier = CubicBezier(0.4f, 0f, 0.2f, 1f)
    /** 元素进场（ease-out） */
    val enter: CubicBezier = CubicBezier(0f, 0f, 0.58f, 1f)
    /** 元素退场（ease-in） */
    val exit: CubicBezier = CubicBezier(0.42f, 0f, 1f, 1f)
    /** 提示进场 */
    val emphasized: CubicBezier = CubicBezier(0.16f, 1f, 0.3f, 1f)
}
