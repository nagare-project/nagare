package com.nagare.app.player

import kotlin.math.abs
import kotlin.math.hypot

/**
 * Pure Kotlin touch gesture state machine for fullscreen video playback.
 *
 * Strictly rejects touches starting within [edgeMarginPx] (20dp by design) of
 * any viewport edge so Android system back/home/status-bar gestures never clash.
 */
data class PlayerGestureConfig(
    val doubleTapSeekSec: Double = 10.0,
    val longPressSpeed: Float = 2.0f,
    val scrubFullWidthSec: Double = 120.0,
    val dragSlopPx: Float = 16f,
    val verticalFullSpanFraction: Float = 0.65f,
    val minBrightness: Float = 0.01f,
    val maxBrightness: Float = 1.0f,
)

enum class PlayerDragMode {
    NONE,
    HORIZONTAL_SCRUB,
    VERTICAL_BRIGHTNESS,
    VERTICAL_VOLUME,
}

sealed interface PlayerGestureAction {
    data object None : PlayerGestureAction
    data object IgnoredEdge : PlayerGestureAction
    data object ToggleHud : PlayerGestureAction
    data object ShowLockPrompt : PlayerGestureAction
    data class SeekDelta(val deltaSec: Double) : PlayerGestureAction
    data class SetLongPressSpeed(val speed: Float, val previousSpeed: Float) : PlayerGestureAction
    data class RestoreSpeed(val speed: Float) : PlayerGestureAction
    data class ScrubPreview(val targetSec: Double, val deltaSec: Double) : PlayerGestureAction
    data class ScrubCommit(val targetSec: Double) : PlayerGestureAction
    data object ScrubCancel : PlayerGestureAction
    data class SetBrightness(val value: Float) : PlayerGestureAction
    data class SetVolume(val value: Float) : PlayerGestureAction
    data object EndOverlayDrag : PlayerGestureAction
}

class PlayerGestureController(
    private val config: PlayerGestureConfig = PlayerGestureConfig(),
) {
    var isLocked: Boolean = false

    private var viewportWidthPx: Float = 0f
    private var viewportHeightPx: Float = 0f
    private var edgeMarginPx: Float = 0f

    private var isLongPressActive: Boolean = false
    private var savedSpeedBeforeLongPress: Float = 1.0f

    private var dragIgnored: Boolean = false
    private var dragMode: PlayerDragMode = PlayerDragMode.NONE
    private var dragStartX: Float = 0f
    private var dragStartY: Float = 0f
    private var dragStartPosSec: Double = 0.0
    private var dragDurationSec: Double = 0.0
    private var dragStartBrightness: Float = 0.5f
    private var dragStartVolume: Float = 0.5f
    private var lastScrubTargetSec: Double = 0.0

    val activeDragMode: PlayerDragMode
        get() = dragMode

    val longPressActive: Boolean
        get() = isLongPressActive

    fun updateViewport(widthPx: Float, heightPx: Float, edgeMarginPx: Float) {
        this.viewportWidthPx = widthPx
        this.viewportHeightPx = heightPx
        this.edgeMarginPx = edgeMarginPx.coerceAtLeast(0f)
    }

    /**
     * Returns true when the point lies inside the reserved edge exclusion band
     * or when viewport dimensions are not initialized.
     */
    fun isInEdgeExclusionZone(x: Float, y: Float): Boolean {
        if (viewportWidthPx <= 0f || viewportHeightPx <= 0f) return true
        if (!x.isFinite() || !y.isFinite()) return true
        val margin = edgeMarginPx
        return x < margin ||
            x > viewportWidthPx - margin ||
            y < margin ||
            y > viewportHeightPx - margin
    }

    fun onSingleTap(x: Float, y: Float): PlayerGestureAction {
        if (isInEdgeExclusionZone(x, y)) return PlayerGestureAction.IgnoredEdge
        if (isLocked) return PlayerGestureAction.ShowLockPrompt
        return PlayerGestureAction.ToggleHud
    }

    fun onDoubleTap(x: Float, y: Float): PlayerGestureAction {
        if (isInEdgeExclusionZone(x, y)) return PlayerGestureAction.IgnoredEdge
        if (isLocked) return PlayerGestureAction.ShowLockPrompt
        val isLeftHalf = x < viewportWidthPx * 0.5f
        val delta = if (isLeftHalf) -config.doubleTapSeekSec else config.doubleTapSeekSec
        return PlayerGestureAction.SeekDelta(delta)
    }

    fun onLongPressStart(x: Float, y: Float, currentSpeed: Float): PlayerGestureAction {
        if (isInEdgeExclusionZone(x, y)) return PlayerGestureAction.IgnoredEdge
        if (isLocked) return PlayerGestureAction.ShowLockPrompt
        if (isLongPressActive) return PlayerGestureAction.None
        savedSpeedBeforeLongPress = currentSpeed.coerceIn(0.25f, 4.0f)
        isLongPressActive = true
        return PlayerGestureAction.SetLongPressSpeed(
            speed = config.longPressSpeed,
            previousSpeed = savedSpeedBeforeLongPress,
        )
    }

    fun onLongPressEnd(): PlayerGestureAction {
        if (!isLongPressActive) return PlayerGestureAction.None
        isLongPressActive = false
        return PlayerGestureAction.RestoreSpeed(savedSpeedBeforeLongPress)
    }

    fun onDragStart(
        x: Float,
        y: Float,
        currentPositionSec: Double,
        durationSec: Double,
        currentBrightness: Float,
        currentVolume: Float,
    ): PlayerGestureAction {
        dragMode = PlayerDragMode.NONE
        if (isInEdgeExclusionZone(x, y)) {
            dragIgnored = true
            return PlayerGestureAction.IgnoredEdge
        }
        if (isLocked) {
            dragIgnored = true
            return PlayerGestureAction.ShowLockPrompt
        }
        dragIgnored = false
        dragStartX = x
        dragStartY = y
        dragStartPosSec = currentPositionSec.coerceAtLeast(0.0)
        dragDurationSec = durationSec.coerceAtLeast(0.0)
        dragStartBrightness = currentBrightness.coerceIn(config.minBrightness, config.maxBrightness)
        dragStartVolume = currentVolume.coerceIn(0f, 1f)
        lastScrubTargetSec = dragStartPosSec
        return PlayerGestureAction.None
    }

    fun onDragMove(totalDx: Float, totalDy: Float): PlayerGestureAction {
        if (dragIgnored || isLocked || isLongPressActive) return PlayerGestureAction.None
        if (viewportWidthPx <= 0f || viewportHeightPx <= 0f) return PlayerGestureAction.None

        if (dragMode == PlayerDragMode.NONE) {
            val dist = hypot(totalDx.toDouble(), totalDy.toDouble()).toFloat()
            if (dist < config.dragSlopPx) {
                return PlayerGestureAction.None
            }
            dragMode = if (abs(totalDx) >= abs(totalDy)) {
                PlayerDragMode.HORIZONTAL_SCRUB
            } else if (dragStartX < viewportWidthPx * 0.5f) {
                PlayerDragMode.VERTICAL_BRIGHTNESS
            } else {
                PlayerDragMode.VERTICAL_VOLUME
            }
        }

        return when (dragMode) {
            PlayerDragMode.HORIZONTAL_SCRUB -> {
                val fraction = (totalDx / viewportWidthPx).toDouble()
                val rawDelta = fraction * config.scrubFullWidthSec
                val unclampedTarget = dragStartPosSec + rawDelta
                val target = if (dragDurationSec > 0.0) {
                    unclampedTarget.coerceIn(0.0, dragDurationSec)
                } else {
                    unclampedTarget.coerceAtLeast(0.0)
                }
                lastScrubTargetSec = target
                PlayerGestureAction.ScrubPreview(
                    targetSec = target,
                    deltaSec = target - dragStartPosSec,
                )
            }
            PlayerDragMode.VERTICAL_BRIGHTNESS -> {
                val span = (viewportHeightPx * config.verticalFullSpanFraction).coerceAtLeast(1f)
                val delta = -totalDy / span
                val next = (dragStartBrightness + delta).coerceIn(config.minBrightness, config.maxBrightness)
                PlayerGestureAction.SetBrightness(next)
            }
            PlayerDragMode.VERTICAL_VOLUME -> {
                val span = (viewportHeightPx * config.verticalFullSpanFraction).coerceAtLeast(1f)
                val delta = -totalDy / span
                val next = (dragStartVolume + delta).coerceIn(0f, 1f)
                PlayerGestureAction.SetVolume(next)
            }
            PlayerDragMode.NONE -> PlayerGestureAction.None
        }
    }

    fun onDragEnd(): PlayerGestureAction {
        val mode = dragMode
        val target = lastScrubTargetSec
        resetDrag()
        return when (mode) {
            PlayerDragMode.HORIZONTAL_SCRUB -> PlayerGestureAction.ScrubCommit(target)
            PlayerDragMode.VERTICAL_BRIGHTNESS,
            PlayerDragMode.VERTICAL_VOLUME,
            -> PlayerGestureAction.EndOverlayDrag
            PlayerDragMode.NONE -> PlayerGestureAction.None
        }
    }

    fun onDragCancel(): PlayerGestureAction {
        val mode = dragMode
        resetDrag()
        return when (mode) {
            PlayerDragMode.HORIZONTAL_SCRUB -> PlayerGestureAction.ScrubCancel
            PlayerDragMode.VERTICAL_BRIGHTNESS,
            PlayerDragMode.VERTICAL_VOLUME,
            -> PlayerGestureAction.EndOverlayDrag
            PlayerDragMode.NONE -> PlayerGestureAction.None
        }
    }

    fun reset() {
        isLongPressActive = false
        savedSpeedBeforeLongPress = 1.0f
        resetDrag()
    }

    private fun resetDrag() {
        dragIgnored = false
        dragMode = PlayerDragMode.NONE
    }
}
