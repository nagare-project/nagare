package com.nagare.app.danmaku

import kotlin.math.abs

/**
 * Monotonic PLL + deadband playback clock for smooth 60/120Hz danmaku interpolation.
 *
 * Absorbs discrete player position polling jitter (e.g. ExoPlayer `currentPosition` updates)
 * without backwards jumps:
 * - |drift| <= 45ms: deadband (no rate adjustment, no hard snap).
 * - 45ms < |drift| < 250ms: soft rate pull clamped to [0.95, 1.05] with C0-continuous re-anchor.
 * - |drift| >= 250ms: immediate hard snap (seek, chapter jump, or start).
 * - Step clamped to [MAX_STEP_SEC] to protect against sleep/wake spikes.
 */
class DanmakuClock {
    companion object {
        const val DEADBAND_SEC: Double = 0.045
        const val HARD_SNAP_SEC: Double = 0.250
        const val PULL_GAIN: Double = 0.5
        const val MIN_RATE_ADJ: Double = 0.95
        const val MAX_RATE_ADJ: Double = 1.05
        const val MAX_STEP_SEC: Double = 0.25
    }

    var hasTime: Boolean = false
        private set

    var mediaTime: Double = 0.0
        private set

    var paused: Boolean = false
        private set

    var buffering: Boolean = false
        private set

    var seeking: Boolean = false
        private set

    var speed: Double = 1.0
        private set

    var rateAdjust: Double = 1.0
        private set

    private var anchorHost: Double = 0.0
    private var lastSampleHost: Double = 0.0

    fun effectiveRate(): Double {
        if (paused || buffering || seeking || speed <= 0.0) return 0.0
        val adj = if (rateAdjust.isFinite() && rateAdjust > 0.0) rateAdjust else 1.0
        return speed * adj
    }

    fun reset() {
        hasTime = false
        mediaTime = 0.0
        anchorHost = 0.0
        lastSampleHost = 0.0
        paused = false
        buffering = false
        seeking = false
        speed = 1.0
        rateAdjust = 1.0
    }

    /**
     * Resets media timestamp anchor when switching episodes/files while keeping playback flags.
     */
    fun onStartMedia(nowHostSec: Double) {
        hasTime = false
        mediaTime = 0.0
        anchorHost = if (nowHostSec.isFinite()) nowHostSec else 0.0
        lastSampleHost = anchorHost
        rateAdjust = 1.0
    }

    /**
     * Samples the smoothed monotonic playback clock at [nowHostSec] (in monotonic host seconds).
     */
    fun sample(nowHostSec: Double): Double {
        if (!hasTime) return 0.0
        val rate = effectiveRate()
        if (rate <= 0.0 || !nowHostSec.isFinite()) return mediaTime

        var sampleHost = nowHostSec
        if (sampleHost < lastSampleHost) {
            sampleHost = lastSampleHost
        }
        val step = sampleHost - anchorHost
        if (step > 0.0) {
            val clampedStep = minOf(step, MAX_STEP_SEC)
            mediaTime += clampedStep * rate
            anchorHost = sampleHost
        }
        lastSampleHost = sampleHost
        return mediaTime
    }

    /**
     * Ingests a player position observation [mediaSec] observed at monotonic host time [nowHostSec].
     *
     * Returns `true` if a hard snap occurred (initial sync, paused/buffering/seeking sync, or
     * drift >= [HARD_SNAP_SEC]), or `false` if absorbed in the deadband / soft PLL zone.
     */
    fun updateTimePos(mediaSec: Double, nowHostSec: Double): Boolean {
        if (!mediaSec.isFinite() || !nowHostSec.isFinite()) return false
        if (!hasTime || paused || buffering || seeking || speed <= 0.0) {
            hasTime = true
            mediaTime = mediaSec
            anchorHost = nowHostSec
            lastSampleHost = nowHostSec
            rateAdjust = 1.0
            return true
        }

        val predicted = evalAt(nowHostSec)
        val drift = mediaSec - predicted
        if (abs(drift) >= HARD_SNAP_SEC) {
            mediaTime = mediaSec
            anchorHost = nowHostSec
            lastSampleHost = nowHostSec
            rateAdjust = 1.0
            return true
        }

        val nextAdj = if (abs(drift) > DEADBAND_SEC) {
            (1.0 + drift * PULL_GAIN).coerceIn(MIN_RATE_ADJ, MAX_RATE_ADJ)
        } else {
            1.0
        }

        if (abs(nextAdj - rateAdjust) > 1e-6) {
            snapshotAt(nowHostSec)
            rateAdjust = nextAdj
        }
        return false
    }

    fun setPaused(paused: Boolean, nowHostSec: Double) {
        if (!nowHostSec.isFinite() || this.paused == paused) return
        if (paused) {
            snapshotAt(nowHostSec)
        } else if (hasTime) {
            anchorHost = nowHostSec
            lastSampleHost = nowHostSec
            rateAdjust = 1.0
        }
        this.paused = paused
    }

    fun setBuffering(buffering: Boolean, nowHostSec: Double) {
        if (!nowHostSec.isFinite() || this.buffering == buffering) return
        if (buffering) {
            snapshotAt(nowHostSec)
        } else if (hasTime) {
            anchorHost = nowHostSec
            lastSampleHost = nowHostSec
            rateAdjust = 1.0
        }
        this.buffering = buffering
    }

    fun setSeeking(seeking: Boolean, nowHostSec: Double) {
        if (!nowHostSec.isFinite() || this.seeking == seeking) return
        if (seeking) {
            snapshotAt(nowHostSec)
        } else if (hasTime) {
            anchorHost = nowHostSec
            lastSampleHost = nowHostSec
            rateAdjust = 1.0
        }
        this.seeking = seeking
    }

    fun setSpeed(speed: Double, nowHostSec: Double) {
        if (!speed.isFinite() || speed <= 0.0 || !nowHostSec.isFinite()) return
        if (abs(this.speed - speed) <= 1e-9) return
        snapshotAt(nowHostSec)
        this.speed = speed
        rateAdjust = 1.0
    }

    private fun evalAt(hostTime: Double): Double {
        if (!hasTime) return 0.0
        val rate = effectiveRate()
        if (rate <= 0.0 || !hostTime.isFinite()) return mediaTime
        val dt = (hostTime - anchorHost).coerceIn(-MAX_STEP_SEC, MAX_STEP_SEC)
        return mediaTime + dt * rate
    }

    private fun snapshotAt(nowHostSec: Double) {
        if (!hasTime || !nowHostSec.isFinite()) return
        val snapHost = maxOf(nowHostSec, lastSampleHost)
        mediaTime = evalAt(snapHost)
        anchorHost = snapHost
        lastSampleHost = snapHost
    }
}
