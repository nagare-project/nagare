package com.nagare.app.player

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

class PlayerGesturesTest {
    private lateinit var controller: PlayerGestureController

    // Simulate a 2400x1080 landscape phone screen at 3x density -> 20dp == 60px.
    private val widthPx = 2400f
    private val heightPx = 1080f
    private val edgeMarginPx = 60f

    @Before
    fun setUp() {
        controller = PlayerGestureController()
        controller.updateViewport(widthPx, heightPx, edgeMarginPx)
    }

    @Test
    fun rejectsTouchesInside20dpEdgeExclusionZones() {
        // Left edge
        assertTrue(controller.isInEdgeExclusionZone(0f, 540f))
        assertTrue(controller.isInEdgeExclusionZone(59.9f, 540f))
        assertEquals(PlayerGestureAction.IgnoredEdge, controller.onSingleTap(20f, 540f))
        assertEquals(PlayerGestureAction.IgnoredEdge, controller.onDoubleTap(20f, 540f))
        assertEquals(PlayerGestureAction.IgnoredEdge, controller.onLongPressStart(20f, 540f, 1.0f))

        // Right edge
        assertTrue(controller.isInEdgeExclusionZone(2340.1f, 540f))
        assertEquals(PlayerGestureAction.IgnoredEdge, controller.onDoubleTap(2380f, 540f))

        // Top and bottom edges
        assertTrue(controller.isInEdgeExclusionZone(1200f, 10f))
        assertTrue(controller.isInEdgeExclusionZone(1200f, 1070f))
        assertEquals(
            PlayerGestureAction.IgnoredEdge,
            controller.onDragStart(1200f, 15f, 100.0, 1400.0, 0.5f, 0.5f),
        )
        assertEquals(PlayerGestureAction.None, controller.onDragMove(0f, 200f))

        // Safely inside boundary
        assertFalse(controller.isInEdgeExclusionZone(60f, 60f))
        assertFalse(controller.isInEdgeExclusionZone(2340f, 1020f))
        assertEquals(PlayerGestureAction.ToggleHud, controller.onSingleTap(60f, 60f))
    }

    @Test
    fun doubleTapLeftAndRightSeeksByTenSeconds() {
        val left = controller.onDoubleTap(400f, 540f)
        assertTrue(left is PlayerGestureAction.SeekDelta)
        assertEquals(-10.0, (left as PlayerGestureAction.SeekDelta).deltaSec, 1e-6)

        val right = controller.onDoubleTap(1800f, 540f)
        assertTrue(right is PlayerGestureAction.SeekDelta)
        assertEquals(10.0, (right as PlayerGestureAction.SeekDelta).deltaSec, 1e-6)
    }

    @Test
    fun longPressBoostsTo2xAndRestoresPreviousSpeed() {
        val start = controller.onLongPressStart(1200f, 540f, currentSpeed = 1.25f)
        assertTrue(start is PlayerGestureAction.SetLongPressSpeed)
        val boost = start as PlayerGestureAction.SetLongPressSpeed
        assertEquals(2.0f, boost.speed, 1e-6f)
        assertEquals(1.25f, boost.previousSpeed, 1e-6f)
        assertTrue(controller.longPressActive)

        val end = controller.onLongPressEnd()
        assertTrue(end is PlayerGestureAction.RestoreSpeed)
        assertEquals(1.25f, (end as PlayerGestureAction.RestoreSpeed).speed, 1e-6f)
        assertFalse(controller.longPressActive)

        // Second release is a no-op
        assertEquals(PlayerGestureAction.None, controller.onLongPressEnd())
    }

    @Test
    fun verticalDragClassifiesLeftAsBrightnessAndRightAsVolume() {
        // Left half -> brightness increases on upward drag (negative dy)
        controller.onDragStart(
            x = 500f,
            y = 540f,
            currentPositionSec = 100.0,
            durationSec = 1440.0,
            currentBrightness = 0.5f,
            currentVolume = 0.5f,
        )
        val brightAction = controller.onDragMove(totalDx = 4f, totalDy = -140f)
        assertEquals(PlayerDragMode.VERTICAL_BRIGHTNESS, controller.activeDragMode)
        assertTrue(brightAction is PlayerGestureAction.SetBrightness)
        assertTrue((brightAction as PlayerGestureAction.SetBrightness).value > 0.5f)
        assertEquals(PlayerGestureAction.EndOverlayDrag, controller.onDragEnd())

        // Right half -> volume decreases on downward drag (positive dy)
        controller.onDragStart(
            x = 1900f,
            y = 540f,
            currentPositionSec = 100.0,
            durationSec = 1440.0,
            currentBrightness = 0.5f,
            currentVolume = 0.6f,
        )
        val volAction = controller.onDragMove(totalDx = -3f, totalDy = 140f)
        assertEquals(PlayerDragMode.VERTICAL_VOLUME, controller.activeDragMode)
        assertTrue(volAction is PlayerGestureAction.SetVolume)
        assertTrue((volAction as PlayerGestureAction.SetVolume).value < 0.6f)
        assertEquals(PlayerGestureAction.EndOverlayDrag, controller.onDragEnd())
    }

    @Test
    fun horizontalDragPreviewsAndCommitsClampedSeek() {
        controller.onDragStart(
            x = 1200f,
            y = 540f,
            currentPositionSec = 100.0,
            durationSec = 150.0,
            currentBrightness = 0.5f,
            currentVolume = 0.5f,
        )
        // Small movement below slop does nothing
        assertEquals(PlayerGestureAction.None, controller.onDragMove(totalDx = 8f, totalDy = 2f))
        assertEquals(PlayerDragMode.NONE, controller.activeDragMode)

        // Half viewport right => +60s, clamped to duration 150s
        val preview = controller.onDragMove(totalDx = 1200f, totalDy = 5f)
        assertEquals(PlayerDragMode.HORIZONTAL_SCRUB, controller.activeDragMode)
        assertTrue(preview is PlayerGestureAction.ScrubPreview)
        assertEquals(150.0, (preview as PlayerGestureAction.ScrubPreview).targetSec, 1e-6)
        assertEquals(50.0, preview.deltaSec, 1e-6)

        val commit = controller.onDragEnd()
        assertTrue(commit is PlayerGestureAction.ScrubCommit)
        assertEquals(150.0, (commit as PlayerGestureAction.ScrubCommit).targetSec, 1e-6)
    }

    @Test
    fun lockedModeBlocksSeekAndDragAndPromptsUnlock() {
        controller.isLocked = true
        assertEquals(PlayerGestureAction.ShowLockPrompt, controller.onSingleTap(1200f, 540f))
        assertEquals(PlayerGestureAction.ShowLockPrompt, controller.onDoubleTap(400f, 540f))
        assertEquals(PlayerGestureAction.ShowLockPrompt, controller.onLongPressStart(1200f, 540f, 1.0f))
        assertEquals(
            PlayerGestureAction.ShowLockPrompt,
            controller.onDragStart(1200f, 540f, 10.0, 100.0, 0.5f, 0.5f),
        )
        assertEquals(PlayerGestureAction.None, controller.onDragMove(200f, 0f))
    }
}
