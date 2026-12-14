package com.nagare.app.danmaku

/**
 * Danmaku placement modes defined by the cross-platform RenderPayload v1 contract.
 */
object DanmakuMode {
    const val SCROLL: Int = 1
    const val BOTTOM: Int = 4
    const val TOP: Int = 5
}

/**
 * Protocol defaults and bounded-rendering limits aligned with RenderPayload v1.
 */
object DanmakuDefaults {
    const val VERSION: Int = 1
    const val PLAY_RES_X: Int = 1920
    const val PLAY_RES_Y: Int = 1080
    const val FONT_NAME: String = "PingFang SC"
    const val FONT_SIZE: Int = 48
    const val OPACITY: Double = 0.75
    const val DISPLAY_RATIO: Double = 0.72
    const val SCROLL_DURATION: Double = 12.0
    const val STILL_DURATION: Double = 5.0
    const val MAX_ACTIVE_PER_FRAME: Int = 120
    const val CACHE_MAX_ENTRIES: Int = 256
    const val CACHE_MAX_BYTES: Long = 16L * 1024L * 1024L
}

/**
 * Normalized presentation style from RenderPayload v1.
 */
data class DanmakuStyle(
    val fontName: String = DanmakuDefaults.FONT_NAME,
    val fontSize: Int = DanmakuDefaults.FONT_SIZE,
    val opacity: Double = DanmakuDefaults.OPACITY,
    val displayRatio: Double = DanmakuDefaults.DISPLAY_RATIO,
    val scrollDuration: Double = DanmakuDefaults.SCROLL_DURATION,
    val stillDuration: Double = DanmakuDefaults.STILL_DURATION,
)

/**
 * Single pre-laid-out danmaku event in logical 1920x1080 canvas coordinates.
 *
 * For [DanmakuMode.SCROLL] and [DanmakuMode.TOP], [y] is the top edge of the text.
 * For [DanmakuMode.BOTTOM], [y] is the bottom edge of the text.
 */
data class DanmakuEvent(
    val start: Double,
    val end: Double,
    val mode: Int,
    val color: Int,
    val text: String,
    val width: Int,
    val y: Int,
    val overlapped: Boolean = false,
)

/**
 * Immutable RenderPayload v1 snapshot with precomputed [prefixMaxEnd] for O(log N + K) active lookup.
 */
data class DanmakuRenderPayload(
    val version: Int = DanmakuDefaults.VERSION,
    val playResX: Int = DanmakuDefaults.PLAY_RES_X,
    val playResY: Int = DanmakuDefaults.PLAY_RES_Y,
    val style: DanmakuStyle = DanmakuStyle(),
    val visible: Boolean = true,
    val events: List<DanmakuEvent> = emptyList(),
    val prefixMaxEnd: DoubleArray = DoubleArray(0),
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is DanmakuRenderPayload) return false
        return version == other.version &&
            playResX == other.playResX &&
            playResY == other.playResY &&
            style == other.style &&
            visible == other.visible &&
            events == other.events &&
            prefixMaxEnd.contentEquals(other.prefixMaxEnd)
    }

    override fun hashCode(): Int {
        var result = version
        result = 31 * result + playResX
        result = 31 * result + playResY
        result = 31 * result + style.hashCode()
        result = 31 * result + visible.hashCode()
        result = 31 * result + events.hashCode()
        result = 31 * result + prefixMaxEnd.contentHashCode()
        return result
    }
}

/**
 * Centered aspect-preserving mapping of the logical 16:9 danmaku canvas into a viewport.
 */
data class CanvasRect(
    val scale: Double,
    val offsetX: Double,
    val offsetY: Double,
    val width: Double,
    val height: Double,
)
