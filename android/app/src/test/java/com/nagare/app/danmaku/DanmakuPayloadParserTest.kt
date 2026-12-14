package com.nagare.app.danmaku

import java.io.File
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DanmakuPayloadParserTest {

    @Test
    fun malformedJsonAndUnsupportedVersionsReturnNullSafely() {
        val badInputs = listOf(
            null,
            "",
            "   ",
            "{broken json",
            "null",
            "[]",
            "42",
            "\"hello\"",
            """{"version": 2, "events": []}""",
            """{"version": 99, "events": []}""",
            """{"version": -1, "events": []}""",
            """{"version": "1", "events": []}""",
            """{"version": "v1", "events": []}""",
            """{"version": true, "events": []}""",
            """{"version": 1.5, "events": []}""",
            """{"version": 1, "events": "not-an-array"}""",
            """{"version": 1, "events": {}}""",
        )
        for (input in badInputs) {
            assertNull("Expected null for invalid input: $input", DanmakuPayloadParser.parse(input))
        }
    }

    @Test
    fun acceptsVersion0And1AndOmittedVersionWithSafeDefaults() {
        val v0 = DanmakuPayloadParser.parse("""{"version": 0, "events": []}""")
        assertNotNull(v0)
        assertEquals(0, v0!!.version)
        assertEquals(1920, v0.playResX)
        assertEquals(1080, v0.playResY)
        assertTrue(v0.visible)
        assertEquals(DanmakuDefaults.FONT_NAME, v0.style.fontName)
        assertEquals(DanmakuDefaults.FONT_SIZE, v0.style.fontSize)
        assertEquals(DanmakuDefaults.OPACITY, v0.style.opacity, 1e-6)
        assertTrue(v0.events.isEmpty())
        assertEquals(0, v0.prefixMaxEnd.size)

        val omitted = DanmakuPayloadParser.parse("""{}""")
        assertNotNull(omitted)
        assertEquals(1, omitted!!.version)
        assertTrue(omitted.events.isEmpty())
    }

    @Test
    fun filtersInvalidEventsAndStableSortsUnsortedInput() {
        val raw = """
            {
              "version": 1,
              "visible": false,
              "style": {
                "fontName": "  ",
                "fontSize": 36,
                "opacity": 1.5
              },
              "events": [
                {"start": 10.0, "end": 22.0, "mode": 1, "color": 16777215, "text": "late", "width": 200, "y": 0},
                {"start": 5.0, "end": 5.0, "mode": 1, "color": 16777215, "text": "zero-duration", "width": 200, "y": 0},
                {"start": 6.0, "end": 2.0, "mode": 1, "color": 16777215, "text": "reversed", "width": 200, "y": 0},
                {"start": 1.0, "end": 5.0, "mode": 1, "color": 16777215, "text": "", "width": 100, "y": 0},
                {"start": 2.0, "end": 14.0, "mode": 2, "color": 99999999, "text": "tie-first", "width": 150, "y": 58},
                {"start": 2.0, "end": 7.0, "mode": 5, "color": 65280, "text": "tie-second", "width": 150, "y": 0, "overlapped": true}
              ]
            }
        """.trimIndent()

        val payload = DanmakuPayloadParser.parse(raw)
        assertNotNull(payload)
        payload!!

        assertFalse(payload.visible)
        assertEquals(DanmakuDefaults.FONT_NAME, payload.style.fontName)
        assertEquals(36, payload.style.fontSize)
        assertEquals(1.0, payload.style.opacity, 1e-6)

        // 3 valid events remain, stably sorted by start: tie-first (2.0), tie-second (2.0), late (10.0).
        assertEquals(3, payload.events.size)
        assertEquals("tie-first", payload.events[0].text)
        assertEquals(DanmakuMode.SCROLL, payload.events[0].mode)
        assertEquals(0xFFFFFF, payload.events[0].color)
        assertFalse(payload.events[0].overlapped)

        assertEquals("tie-second", payload.events[1].text)
        assertEquals(DanmakuMode.TOP, payload.events[1].mode)
        assertEquals(0x00FF00, payload.events[1].color)
        assertTrue(payload.events[1].overlapped)

        assertEquals("late", payload.events[2].text)

        // prefixMaxEnd must be monotonic: [14.0, 14.0, 22.0].
        assertEquals(3, payload.prefixMaxEnd.size)
        assertEquals(14.0, payload.prefixMaxEnd[0], 1e-6)
        assertEquals(14.0, payload.prefixMaxEnd[1], 1e-6)
        assertEquals(22.0, payload.prefixMaxEnd[2], 1e-6)
    }

    @Test
    fun parsesGoldenRenderPayloadFromRepository() {
        val goldenFile = locateGoldenPayloadFile()
        assertTrue("Golden file must exist at ${goldenFile.absolutePath}", goldenFile.isFile)

        val payload = DanmakuPayloadParser.parse(goldenFile.readText(Charsets.UTF_8))
        assertNotNull("Golden RenderPayload v1 must parse cleanly", payload)
        payload!!

        assertEquals(1, payload.version)
        assertEquals(1920, payload.playResX)
        assertEquals(1080, payload.playResY)
        assertTrue(payload.visible)

        assertEquals("PingFang SC", payload.style.fontName)
        assertEquals(48, payload.style.fontSize)
        assertEquals(0.75, payload.style.opacity, 1e-6)
        assertEquals(0.72, payload.style.displayRatio, 1e-6)
        assertEquals(12.0, payload.style.scrollDuration, 1e-6)
        assertEquals(5.0, payload.style.stillDuration, 1e-6)

        assertEquals(14, payload.events.size)
        assertEquals(14, payload.prefixMaxEnd.size)

        // Verify representative events across scroll, top, and bottom modes.
        val first = payload.events[0]
        assertEquals(0.0, first.start, 1e-6)
        assertEquals(12.0, first.end, 1e-6)
        assertEquals(DanmakuMode.SCROLL, first.mode)
        assertEquals(0xFFFFFF, first.color)
        assertEquals("前方高能预警！", first.text)
        assertEquals(336, first.width)
        assertEquals(0, first.y)
        assertFalse(first.overlapped)

        val topEvent = payload.events[2]
        assertEquals(1.2, topEvent.start, 1e-6)
        assertEquals(6.2, topEvent.end, 1e-6)
        assertEquals(DanmakuMode.TOP, topEvent.mode)
        assertEquals("顶部白字", topEvent.text)
        assertEquals(0, topEvent.y)

        val bottomEvent = payload.events[4]
        assertEquals(2.0, bottomEvent.start, 1e-6)
        assertEquals(7.0, bottomEvent.end, 1e-6)
        assertEquals(DanmakuMode.BOTTOM, bottomEvent.mode)
        assertEquals(0x00FF00, bottomEvent.color)
        assertEquals("底部绿字", bottomEvent.text)
        assertEquals(777, bottomEvent.y)

        val mode2Normalized = payload.events[7]
        assertEquals(DanmakuMode.SCROLL, mode2Normalized.mode)
        assertEquals("mode=2 也按滚动处理", mode2Normalized.text)

        val last = payload.events[13]
        assertEquals(3600.0, last.start, 1e-6)
        assertEquals(3605.0, last.end, 1e-6)
        assertEquals(DanmakuMode.BOTTOM, last.mode)
        assertEquals("Bottom at exactly one hour", last.text)
        assertEquals(777, last.y)

        // prefixMaxEnd is monotonically non-decreasing; event 12 ends at 3612.0 > event 13's 3605.0.
        for (i in 1 until payload.prefixMaxEnd.size) {
            assertTrue(
                "prefixMaxEnd[$i] must be >= prefixMaxEnd[${i - 1}]",
                payload.prefixMaxEnd[i] >= payload.prefixMaxEnd[i - 1],
            )
        }
        assertEquals(3612.0, payload.prefixMaxEnd[13], 1e-6)

        // End-to-end active selection on golden payload.
        assertArrayEquals(
            intArrayOf(0, 1, 2, 3, 4, 5, 6, 7),
            DanmakuActiveSelector.selectActive(payload.events, payload.prefixMaxEnd, 3.0),
        )
        assertArrayEquals(
            intArrayOf(12),
            DanmakuActiveSelector.selectActive(payload.events, payload.prefixMaxEnd, 3606.0),
        )
    }

    private fun locateGoldenPayloadFile(): File {
        val relative = "internal/danmaku/testdata/golden_render_payload.json"
        var dir: File? = File(System.getProperty("user.dir") ?: ".").absoluteFile
        while (dir != null) {
            val candidate = File(dir, relative)
            if (candidate.isFile) return candidate
            dir = dir.parentFile
        }
        return File(relative)
    }
}
