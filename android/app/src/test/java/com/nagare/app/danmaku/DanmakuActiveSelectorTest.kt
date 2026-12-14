package com.nagare.app.danmaku

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test

class DanmakuActiveSelectorTest {

    private fun event(
        start: Double,
        end: Double,
        mode: Int = DanmakuMode.SCROLL,
        overlapped: Boolean = false,
        y: Int = 0,
    ): DanmakuEvent = DanmakuEvent(
        start = start,
        end = end,
        mode = mode,
        color = 0xFFFFFF,
        text = "test",
        width = 192,
        y = y,
        overlapped = overlapped,
    )

    @Test
    fun selectActive_handlesEmptyAndNonFiniteQueries() {
        assertEquals(0, DanmakuActiveSelector.selectActive(emptyList(), null, 5.0).size)

        val events = listOf(event(1.0, 10.0))
        val prefix = DanmakuActiveSelector.preparePrefixMaxEnd(events)
        assertEquals(0, DanmakuActiveSelector.selectActive(events, prefix, Double.NaN).size)
        assertEquals(0, DanmakuActiveSelector.selectActive(events, prefix, Double.POSITIVE_INFINITY).size)
        assertEquals(0, DanmakuActiveSelector.selectActive(events, prefix, Double.NEGATIVE_INFINITY).size)
        assertEquals(0, DanmakuActiveSelector.selectActive(events, prefix, 5.0, cap = 0).size)
    }

    @Test
    fun selectActive_mixedDurationsAndHalfOpenBoundaries() {
        // Event 0 is a long [1, 13) scroll while event 1 is a short [2, 4) top event.
        // prefixMaxEnd must keep event 0 active after event 1 expires.
        val events = listOf(
            event(1.0, 13.0, mode = DanmakuMode.SCROLL),
            event(2.0, 4.0, mode = DanmakuMode.TOP),
            event(5.0, 10.0, mode = DanmakuMode.BOTTOM),
            event(5.0, 5.0, mode = DanmakuMode.SCROLL), // invalid end == start
            event(6.0, 3.0, mode = DanmakuMode.SCROLL), // invalid end < start
            event(10.0, 22.0, mode = DanmakuMode.SCROLL),
        )
        val prefix = DanmakuActiveSelector.preparePrefixMaxEnd(events)

        assertArrayEquals(intArrayOf(), DanmakuActiveSelector.selectActive(events, prefix, 0.999))
        assertArrayEquals(intArrayOf(0), DanmakuActiveSelector.selectActive(events, prefix, 1.0))
        assertArrayEquals(intArrayOf(0, 1), DanmakuActiveSelector.selectActive(events, prefix, 3.5))
        // Half-open [start, end): at t == 4.0 event 1 is expired, event 0 remains active.
        assertArrayEquals(intArrayOf(0), DanmakuActiveSelector.selectActive(events, prefix, 4.0))
        // At t == 5.0: events 0 and 2 active; event 3 (end == start) must be skipped.
        assertArrayEquals(intArrayOf(0, 2), DanmakuActiveSelector.selectActive(events, prefix, 5.0))
        // At t == 10.0: event 2 expired, events 0 and 5 active.
        assertArrayEquals(intArrayOf(0, 5), DanmakuActiveSelector.selectActive(events, prefix, 10.0))
        // At t == 22.0: all expired.
        assertArrayEquals(intArrayOf(), DanmakuActiveSelector.selectActive(events, prefix, 22.0))
    }

    @Test
    fun selectActive_tenThousandEventsBinarySearchAccuracy() {
        val total = 10_000
        val events = List(total) { i ->
            val s = i * 0.5
            event(start = s, end = s + 12.0)
        }
        val prefix = DanmakuActiveSelector.preparePrefixMaxEnd(events)

        // At t = 2500.0: active events satisfy 2488.0 < start <= 2500.0 => indices [4977..5000] (24 items).
        val active = DanmakuActiveSelector.selectActive(events, prefix, 2500.0, cap = 120)
        assertEquals(24, active.size)
        assertEquals(4977, active.first())
        assertEquals(5000, active.last())
        for (i in 1 until active.size) {
            assertEquals(active[i - 1] + 1, active[i])
        }
    }

    @Test
    fun selectActive_strictAntiOverlapAndCap120() {
        // 150 non-overlapped + 50 overlapped interleaved, all active at t = 5.0.
        val interleaved = List(200) { i ->
            event(start = i * 0.01, end = 20.0, overlapped = (i % 4 == 0))
        }
        val prefix1 = DanmakuActiveSelector.preparePrefixMaxEnd(interleaved)
        val capped = DanmakuActiveSelector.selectActive(interleaved, prefix1, 5.0, cap = 120)
        assertEquals(120, capped.size)
        for (idx in capped) {
            assertFalse("index $idx must not be overlapped", interleaved[idx].overlapped)
        }

        // Strict anti-overlap: 80 non-overlapped + 100 overlapped => MUST return only 80,
        // never stacking overlapped items even though active count < 120.
        val belowCap = List(180) { i ->
            event(start = i * 0.01, end = 20.0, overlapped = (i >= 80))
        }
        val prefix2 = DanmakuActiveSelector.preparePrefixMaxEnd(belowCap)
        val strict = DanmakuActiveSelector.selectActive(belowCap, prefix2, 5.0, cap = 120)
        assertEquals(80, strict.size)
        assertEquals(0, strict.first())
        assertEquals(79, strict.last())
        for (idx in strict) {
            assertFalse("strict anti-overlap must drop overlapped event $idx", belowCap[idx].overlapped)
        }
    }

    @Test
    fun selectActiveInto_respectsBufferCapacity() {
        val events = List(50) { i -> event(start = i * 0.1, end = 20.0) }
        val prefix = DanmakuActiveSelector.preparePrefixMaxEnd(events)
        val out = IntArray(10)
        val count = DanmakuActiveSelector.selectActiveInto(events, prefix, 10.0, out, cap = 120)
        assertEquals(10, count)
        assertArrayEquals(IntArray(10) { it }, out)
    }

    @Test
    fun computeScrollX_formulaAndDivByZeroGuard() {
        // Invalid intervals and non-finite inputs must return null.
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, 5.0, 5.0, 1920.0, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, 10.0, 5.0, 1920.0, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(Double.NaN, 0.0, 12.0, 1920.0, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, Double.NaN, 12.0, 1920.0, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, 0.0, Double.POSITIVE_INFINITY, 1920.0, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, 0.0, 12.0, Double.NaN, 300.0))
        assertNull(DanmakuActiveSelector.computeScrollX(5.0, 0.0, 12.0, 1920.0, Double.POSITIVE_INFINITY))

        // Valid formula: x(t) = W - (W + itemW) * ((t - start) / (end - start)).
        val xStart = DanmakuActiveSelector.computeScrollX(10.0, 10.0, 22.0, 1920.0, 300.0)
        assertNotNull(xStart)
        assertEquals(1920.0, xStart!!, 1e-6)

        val xMid = DanmakuActiveSelector.computeScrollX(16.0, 10.0, 22.0, 1920.0, 300.0)
        assertNotNull(xMid)
        assertEquals(1920.0 - (1920.0 + 300.0) * 0.5, xMid!!, 1e-6)

        val xEnd = DanmakuActiveSelector.computeScrollX(22.0, 10.0, 22.0, 1920.0, 300.0)
        assertNotNull(xEnd)
        assertEquals(-300.0, xEnd!!, 1e-6)
    }

    @Test
    fun computeCanvasRect_exactLetterboxPillarboxAndInvalid() {
        // Exact 16:9 (1920x1080)
        val exact = DanmakuActiveSelector.computeCanvasRect(1920.0, 1080.0, 1920.0, 1080.0)
        assertNotNull(exact)
        assertEquals(1.0, exact!!.scale, 1e-6)
        assertEquals(0.0, exact.offsetX, 1e-6)
        assertEquals(0.0, exact.offsetY, 1e-6)
        assertEquals(1920.0, exact.width, 1e-6)
        assertEquals(1080.0, exact.height, 1e-6)

        // 16:10 letterbox (1280x800): width fills 1280, 16:9 height is 720, vertical offset is 40.
        val letterbox = DanmakuActiveSelector.computeCanvasRect(1280.0, 800.0, 1920.0, 1080.0)
        assertNotNull(letterbox)
        assertEquals(1280.0 / 1920.0, letterbox!!.scale, 1e-6)
        assertEquals(0.0, letterbox.offsetX, 1e-6)
        assertEquals(40.0, letterbox.offsetY, 1e-6)
        assertEquals(1280.0, letterbox.width, 1e-6)
        assertEquals(720.0, letterbox.height, 1e-6)

        // 21:9 pillarbox (2560x1080): height fills 1080, 16:9 width is 1920, horizontal offset is 320.
        val pillarbox = DanmakuActiveSelector.computeCanvasRect(2560.0, 1080.0, 1920.0, 1080.0)
        assertNotNull(pillarbox)
        assertEquals(1.0, pillarbox!!.scale, 1e-6)
        assertEquals(320.0, pillarbox.offsetX, 1e-6)
        assertEquals(0.0, pillarbox.offsetY, 1e-6)
        assertEquals(1920.0, pillarbox.width, 1e-6)
        assertEquals(1080.0, pillarbox.height, 1e-6)

        // Android 20:9 landscape phone (2400x1080): height fills 1080, horizontal offset is 240.
        val phoneWide = DanmakuActiveSelector.computeCanvasRect(2400.0, 1080.0, 1920.0, 1080.0)
        assertNotNull(phoneWide)
        assertEquals(1.0, phoneWide!!.scale, 1e-6)
        assertEquals(240.0, phoneWide.offsetX, 1e-6)
        assertEquals(0.0, phoneWide.offsetY, 1e-6)

        // Invalid dimensions rejected safely.
        assertNull(DanmakuActiveSelector.computeCanvasRect(0.0, 800.0, 1920.0, 1080.0))
        assertNull(DanmakuActiveSelector.computeCanvasRect(1280.0, -1.0, 1920.0, 1080.0))
        assertNull(DanmakuActiveSelector.computeCanvasRect(Double.NaN, 800.0, 1920.0, 1080.0))
        assertNull(DanmakuActiveSelector.computeCanvasRect(1280.0, 800.0, 0.0, 1080.0))
    }
}
