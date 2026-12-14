package com.nagare.app.danmaku

/**
 * Stateless active-window selection, scroll-position math, and 16:9 canvas mapping.
 *
 * All functions are pure Kotlin with zero Android framework dependencies so they can be
 * verified directly on the JVM.
 */
object DanmakuActiveSelector {
    const val DEFAULT_MAX_ACTIVE: Int = DanmakuDefaults.MAX_ACTIVE_PER_FRAME

    /**
     * Precomputes a monotonically non-decreasing prefix maximum of valid `end` timestamps.
     *
     * Invalid intervals (`!start.isFinite()`, `!end.isFinite()`, or `end <= start`) do not
     * advance the running maximum.
     */
    fun preparePrefixMaxEnd(events: List<DanmakuEvent>): DoubleArray {
        val count = events.size
        if (count == 0) return DoubleArray(0)
        val out = DoubleArray(count)
        var runningMax = Double.NEGATIVE_INFINITY
        for (i in 0 until count) {
            val ev = events[i]
            if (ev.start.isFinite() && ev.end.isFinite() && ev.end > ev.start && ev.end > runningMax) {
                runningMax = ev.end
            }
            out[i] = runningMax
        }
        return out
    }

    /**
     * Selects indices of active non-overlapped danmaku at playback timestamp [t] in O(log N + K).
     *
     * Precondition: [events] is sorted in non-decreasing order of `start`.
     * Enforces strict anti-overlap (skips `ev.overlapped == true` even when active count < [cap])
     * and caps output length at [cap].
     */
    fun selectActive(
        events: List<DanmakuEvent>,
        prefixMaxEnd: DoubleArray?,
        t: Double,
        cap: Int = DEFAULT_MAX_ACTIVE,
    ): IntArray {
        if (events.isEmpty() || cap <= 0 || !t.isFinite()) return IntArray(0)
        val buffer = IntArray(minOf(cap, events.size))
        val written = selectActiveInto(events, prefixMaxEnd, t, buffer, cap)
        return if (written == buffer.size) buffer else buffer.copyOf(written)
    }

    /**
     * Allocation-free variant of [selectActive] for hot 60/120Hz frame draws.
     *
     * Writes active indices into [outIndices] up to `min(cap, outIndices.size)` and returns
     * the number of indices written.
     */
    fun selectActiveInto(
        events: List<DanmakuEvent>,
        prefixMaxEnd: DoubleArray?,
        t: Double,
        outIndices: IntArray,
        cap: Int = outIndices.size,
    ): Int {
        val count = events.size
        val limit = minOf(cap, outIndices.size)
        if (count == 0 || limit <= 0 || !t.isFinite()) return 0

        // Binary search first index `hi` with `start > t`: all potentially active events lie in [0, hi).
        var loHi = 0
        var hi = count
        while (loHi < hi) {
            val mid = loHi + ((hi - loHi) ushr 1)
            val s = events[mid].start
            if (!s.isFinite() || s <= t) {
                loHi = mid + 1
            } else {
                hi = mid
            }
        }
        if (hi == 0) return 0

        // Binary search first index `lo` with `prefixMaxEnd > t` to skip already-expired prefix.
        var lo = 0
        if (prefixMaxEnd != null && prefixMaxEnd.size == count) {
            var l = 0
            var r = hi
            while (l < r) {
                val mid = l + ((r - l) ushr 1)
                if (prefixMaxEnd[mid] <= t) {
                    l = mid + 1
                } else {
                    r = mid
                }
            }
            lo = l
        }
        if (lo >= hi) return 0

        var outCount = 0
        for (i in lo until hi) {
            val ev = events[i]
            if (ev.overlapped) continue
            if (!ev.start.isFinite() || !ev.end.isFinite() || ev.end <= ev.start) continue
            if (ev.start <= t && t < ev.end) {
                outIndices[outCount++] = i
                if (outCount >= limit) return outCount
            }
        }
        return outCount
    }

    /**
     * Stateless horizontal scroll coordinate:
     * `x(t) = canvasW - (canvasW + itemW) * ((t - start) / (end - start))`.
     *
     * Returns `null` when any input is non-finite or `end <= start` (div-by-zero guard).
     */
    fun computeScrollX(
        t: Double,
        start: Double,
        end: Double,
        canvasW: Double,
        itemW: Double,
    ): Double? {
        if (!t.isFinite() || !start.isFinite() || !end.isFinite() || !canvasW.isFinite() || !itemW.isFinite()) {
            return null
        }
        if (end <= start) return null
        val progress = (t - start) / (end - start)
        return canvasW - (canvasW + itemW) * progress
    }

    /**
     * Computes uniform-scale centered letterbox/pillarbox canvas rectangle inside `(viewW, viewH)`.
     *
     * Returns `null` if any dimension is non-finite or non-positive.
     */
    fun computeCanvasRect(
        viewW: Double,
        viewH: Double,
        playResX: Double,
        playResY: Double,
    ): CanvasRect? {
        if (!viewW.isFinite() || !viewH.isFinite() || !playResX.isFinite() || !playResY.isFinite()) {
            return null
        }
        if (viewW <= 0.0 || viewH <= 0.0 || playResX <= 0.0 || playResY <= 0.0) {
            return null
        }
        val sx = viewW / playResX
        val sy = viewH / playResY
        val scale = minOf(sx, sy)
        if (!scale.isFinite() || scale <= 0.0) return null
        val cw = playResX * scale
        val ch = playResY * scale
        val ox = maxOf(0.0, (viewW - cw) * 0.5)
        val oy = maxOf(0.0, (viewH - ch) * 0.5)
        return CanvasRect(
            scale = scale,
            offsetX = ox,
            offsetY = oy,
            width = cw,
            height = ch,
        )
    }
}
