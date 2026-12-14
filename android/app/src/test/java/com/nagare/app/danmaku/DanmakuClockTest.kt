package com.nagare.app.danmaku

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class DanmakuClockTest {

    @Test
    fun monotonicUnder24HzAnd30HzJitter() {
        val clk = DanmakuClock()
        assertFalse(clk.hasTime)
        assertEquals(0.0, clk.sample(100.0), 1e-9)

        // Initial sync hard-snaps.
        assertTrue(clk.updateTimePos(10.0, 100.0))

        // Simulate 60Hz Choreographer frames while player reports 23.976Hz quantized positions with 22ms lag.
        val vsync60 = 1.0 / 60.0
        val poll24 = 1.0 / 23.976
        var nextPoll = poll24
        var prevT = clk.sample(100.0 + vsync60)

        for (frame in 2..180) {
            val nowHost = 100.0 + (frame - 1) * vsync60
            if (nowHost - 100.0 >= nextPoll) {
                val laggedPos = 10.0 + (nowHost - 100.0) - 0.022
                val snapped = clk.updateTimePos(laggedPos, nowHost)
                assertFalse("24Hz deadband jitter must not hard-snap", snapped)
                nextPoll += poll24
            }
            val curT = clk.sample(nowHost + vsync60)
            val dt = curT - prevT
            assertTrue("frame $frame moved backwards: prev=$prevT cur=$curT", dt > 0.0)
            assertEquals("frame $frame step jittered", vsync60, dt, 1e-4)
            prevT = curT
        }

        // Simulate 120Hz Choreographer frames with 30Hz polling + +/-30ms alternating jitter.
        val clk120 = DanmakuClock()
        assertTrue(clk120.updateTimePos(50.0, 200.0))
        val vsync120 = 1.0 / 120.0
        val poll30 = 1.0 / 30.0
        var nextPoll30 = poll30
        var toggle = 1.0
        var prev120 = clk120.sample(200.0 + vsync120)

        for (frame in 2..240) {
            val nowHost = 200.0 + (frame - 1) * vsync120
            if (nowHost - 200.0 >= nextPoll30) {
                val jitteredPos = 50.0 + (nowHost - 200.0) + toggle * 0.030
                toggle = -toggle
                assertFalse("30Hz deadband jitter must not hard-snap", clk120.updateTimePos(jitteredPos, nowHost))
                nextPoll30 += poll30
            }
            val cur = clk120.sample(nowHost + vsync120)
            val dt = cur - prev120
            assertTrue("120Hz frame $frame must advance monotonically", dt > 0.0)
            assertEquals(vsync120, dt, 1e-4)
            prev120 = cur
        }
    }

    @Test
    fun softPullZonePullsWithinFivePercentAndRemainsContinuous() {
        val clk = DanmakuClock()
        val vsync = 1.0 / 60.0
        assertTrue(clk.updateTimePos(10.0, 100.0))

        // Positive drift (+100ms, within 45ms..250ms): soft pull up to +5%, no hard snap.
        val host1 = 100.1
        val tBefore = clk.sample(host1 + vsync)
        val snappedPos = clk.updateTimePos(tBefore - vsync + 0.10, host1)
        assertFalse(snappedPos)
        assertEquals(1.05, clk.rateAdjust, 1e-4)

        val tNext = clk.sample(host1 + 2.0 * vsync)
        val stepPos = tNext - tBefore
        assertTrue("soft pull must remain forward", stepPos > vsync)
        assertEquals(vsync * 1.05, stepPos, 1e-5)

        // Negative drift (-160ms -> raw 1 + (-0.16)*0.5 = 0.92, clamped to 0.95): still moves forward.
        val clkNeg = DanmakuClock()
        assertTrue(clkNeg.updateTimePos(20.0, 300.0))
        val host2 = 300.1
        val tNegBefore = clkNeg.sample(host2)
        assertFalse(clkNeg.updateTimePos(tNegBefore - 0.16, host2))
        assertEquals(0.95, clkNeg.rateAdjust, 1e-6)

        val tNegNext = clkNeg.sample(host2 + vsync)
        assertEquals(vsync * 0.95, tNegNext - tNegBefore, 1e-5)
    }

    @Test
    fun hardSnapOnSeekAndWakeFromSleepClamp() {
        val clk = DanmakuClock()
        assertTrue(clk.updateTimePos(10.0, 100.0))

        // Forward seek (+3.5s >= 250ms): immediate hard snap.
        assertTrue(clk.updateTimePos(20.0, 101.0))
        assertEquals(20.0 + 0.05, clk.sample(101.05), 1e-6)

        // Backward seek (-15s, |drift| >= 250ms): immediate hard snap.
        assertTrue(clk.updateTimePos(5.0, 102.0))
        assertEquals(5.0, clk.sample(102.0), 1e-6)

        // Wake-from-sleep guard: +10s host jump advances at most MAX_STEP_SEC (0.25s).
        val afterSleep = clk.sample(112.0)
        assertEquals(5.0 + DanmakuClock.MAX_STEP_SEC, afterSleep, 1e-6)
    }

    @Test
    fun pauseBufferingSeekingSpeedAndReset() {
        val clk = DanmakuClock()
        assertTrue(clk.updateTimePos(10.0, 100.0))

        // Pause freezes clock across host time (step 0.1s < MAX_STEP_SEC).
        clk.setPaused(true, 100.1)
        val frozenAtPause = clk.sample(100.1)
        assertEquals(10.1, frozenAtPause, 1e-6)
        assertEquals(frozenAtPause, clk.sample(105.0), 1e-6)
        clk.setPaused(false, 105.0)
        assertEquals(10.2, clk.sample(105.1), 1e-6)

        // Buffering freezes clock and resumes cleanly.
        clk.setBuffering(true, 105.1)
        assertEquals(10.2, clk.sample(108.0), 1e-6)
        clk.setBuffering(false, 108.0)
        assertEquals(10.3, clk.sample(108.1), 1e-6)

        // Seeking freezes clock and accepts hard snap while seeking.
        clk.setSeeking(true, 108.1)
        assertEquals(10.3, clk.sample(109.0), 1e-6)
        assertTrue(clk.updateTimePos(42.0, 109.0))
        assertEquals(42.0, clk.sample(109.5), 1e-6)
        clk.setSeeking(false, 109.5)
        assertEquals(42.1, clk.sample(109.6), 1e-6)

        // Speed change preserves continuity and scales slope.
        clk.setSpeed(2.0, 109.6)
        val t0 = clk.sample(109.6)
        val t1 = clk.sample(109.7)
        assertEquals(0.2, t1 - t0, 1e-6)

        // Invalid speeds are ignored.
        clk.setSpeed(0.0, 109.7)
        clk.setSpeed(-1.0, 109.7)
        clk.setSpeed(Double.NaN, 109.7)
        assertEquals(2.0, clk.speed, 1e-9)

        // onStartMedia clears mediaTime/hasTime while keeping speed/flags.
        clk.onStartMedia(110.0)
        assertFalse(clk.hasTime)
        assertEquals(0.0, clk.sample(110.5), 1e-9)
        assertEquals(2.0, clk.speed, 1e-9)

        // Full reset restores default state.
        clk.setPaused(true, 110.5)
        clk.reset()
        assertFalse(clk.hasTime)
        assertFalse(clk.paused)
        assertFalse(clk.buffering)
        assertFalse(clk.seeking)
        assertEquals(1.0, clk.speed, 1e-9)
        assertEquals(1.0, clk.rateAdjust, 1e-9)
        assertEquals(0.0, clk.sample(111.0), 1e-9)
    }
}
