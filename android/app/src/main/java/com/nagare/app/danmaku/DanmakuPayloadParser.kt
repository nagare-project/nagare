package com.nagare.app.danmaku

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.intOrNull

/**
 * Safe parser for RenderPayload v1 JSON.
 *
 * Never throws on malformed input: returns `null` for invalid JSON, non-object roots,
 * unsupported protocol versions (`version != 0 && version != 1`), or non-array `events`.
 */
object DanmakuPayloadParser {
    private val jsonParser = Json {
        ignoreUnknownKeys = true
        isLenient = false
    }

    fun parse(json: String?): DanmakuRenderPayload? {
        if (json.isNullOrBlank()) return null

        val root = try {
            jsonParser.parseToJsonElement(json)
        } catch (_: Exception) {
            return null
        }
        if (root !is JsonObject) return null

        val versionElem = root["version"]
        val version = if (versionElem == null || versionElem is JsonNull) {
            DanmakuDefaults.VERSION
        } else {
            val v = readStrictInt(versionElem) ?: return null
            if (v != 0 && v != DanmakuDefaults.VERSION) return null
            v
        }

        val playResX = readPositiveInt(root["playResX"], DanmakuDefaults.PLAY_RES_X)
        val playResY = readPositiveInt(root["playResY"], DanmakuDefaults.PLAY_RES_Y)
        val style = parseStyle(root["style"])
        val visible = readBoolean(root["visible"], true)

        val eventsElem = root["events"]
        val eventsArray: JsonArray = when (eventsElem) {
            null, is JsonNull -> JsonArray(emptyList())
            is JsonArray -> eventsElem
            else -> return null
        }

        if (eventsArray.isEmpty()) {
            return DanmakuRenderPayload(
                version = version,
                playResX = playResX,
                playResY = playResY,
                style = style,
                visible = visible,
                events = emptyList(),
                prefixMaxEnd = DoubleArray(0),
            )
        }

        val parsed = ArrayList<DanmakuEvent>(eventsArray.size)
        var isSorted = true
        var prevStart = Double.NEGATIVE_INFINITY

        for (element in eventsArray) {
            val obj = element as? JsonObject ?: continue
            val text = readString(obj["text"]) ?: continue
            if (text.isEmpty()) continue

            val start = readFiniteDouble(obj["start"]) ?: continue
            val end = readFiniteDouble(obj["end"]) ?: continue
            if (end <= start) continue

            val rawMode = readCoercedInt(obj["mode"], DanmakuMode.SCROLL)
            val mode = when (rawMode) {
                DanmakuMode.BOTTOM, DanmakuMode.TOP -> rawMode
                else -> DanmakuMode.SCROLL
            }

            val rawColor = readCoercedInt(obj["color"], 0xFFFFFF)
            val color = if (rawColor in 0..0xFFFFFF) rawColor else 0xFFFFFF
            val width = readCoercedInt(obj["width"], 0).coerceAtLeast(0)
            val y = readCoercedInt(obj["y"], 0)
            val overlapped = readBoolean(obj["overlapped"], false)

            if (parsed.isNotEmpty() && start < prevStart) {
                isSorted = false
            }
            prevStart = start

            parsed.add(
                DanmakuEvent(
                    start = start,
                    end = end,
                    mode = mode,
                    color = color,
                    text = text,
                    width = width,
                    y = y,
                    overlapped = overlapped,
                ),
            )
        }

        if (parsed.isEmpty()) {
            return DanmakuRenderPayload(
                version = version,
                playResX = playResX,
                playResY = playResY,
                style = style,
                visible = visible,
                events = emptyList(),
                prefixMaxEnd = DoubleArray(0),
            )
        }

        // Preserve input order on ties via TimSort when input is unsorted so binary search precondition holds.
        if (!isSorted) {
            parsed.sortWith(compareBy { it.start })
        }

        val prefixMaxEnd = DanmakuActiveSelector.preparePrefixMaxEnd(parsed)
        return DanmakuRenderPayload(
            version = version,
            playResX = playResX,
            playResY = playResY,
            style = style,
            visible = visible,
            events = parsed,
            prefixMaxEnd = prefixMaxEnd,
        )
    }

    private fun parseStyle(element: JsonElement?): DanmakuStyle {
        val obj = element as? JsonObject ?: return DanmakuStyle()
        val rawFontName = readString(obj["fontName"])?.trim()
        val fontName = if (!rawFontName.isNullOrEmpty()) rawFontName else DanmakuDefaults.FONT_NAME
        val fontSize = readPositiveInt(obj["fontSize"], DanmakuDefaults.FONT_SIZE)
        val rawOpacity = readFiniteDouble(obj["opacity"])
        val opacity = if (rawOpacity != null && rawOpacity > 0.0) {
            minOf(rawOpacity, 1.0)
        } else {
            DanmakuDefaults.OPACITY
        }
        val rawDisplayRatio = readFiniteDouble(obj["displayRatio"])
        val displayRatio = if (rawDisplayRatio != null && rawDisplayRatio > 0.0) {
            minOf(rawDisplayRatio, 1.0)
        } else {
            DanmakuDefaults.DISPLAY_RATIO
        }
        val rawScrollDur = readFiniteDouble(obj["scrollDuration"])
        val scrollDuration = if (rawScrollDur != null && rawScrollDur > 0.0) {
            rawScrollDur
        } else {
            DanmakuDefaults.SCROLL_DURATION
        }
        val rawStillDur = readFiniteDouble(obj["stillDuration"])
        val stillDuration = if (rawStillDur != null && rawStillDur > 0.0) {
            rawStillDur
        } else {
            DanmakuDefaults.STILL_DURATION
        }
        return DanmakuStyle(
            fontName = fontName,
            fontSize = fontSize,
            opacity = opacity,
            displayRatio = displayRatio,
            scrollDuration = scrollDuration,
            stillDuration = stillDuration,
        )
    }

    private fun readString(element: JsonElement?): String? {
        val prim = element as? JsonPrimitive ?: return null
        return if (prim.isString) prim.content else null
    }

    private fun readBoolean(element: JsonElement?, fallback: Boolean): Boolean {
        val prim = element as? JsonPrimitive ?: return fallback
        if (prim.isString) return fallback
        return prim.booleanOrNull ?: fallback
    }

    private fun readFiniteDouble(element: JsonElement?): Double? {
        val prim = element as? JsonPrimitive ?: return null
        if (prim.isString) return null
        val value = prim.doubleOrNull ?: return null
        return if (value.isFinite()) value else null
    }

    private fun readStrictInt(element: JsonElement?): Int? {
        val prim = element as? JsonPrimitive ?: return null
        if (prim.isString) return null
        return prim.intOrNull
    }

    private fun readCoercedInt(element: JsonElement?, fallback: Int): Int {
        val prim = element as? JsonPrimitive ?: return fallback
        if (prim.isString) return fallback
        prim.intOrNull?.let { return it }
        val dbl = prim.doubleOrNull
        return if (dbl != null && dbl.isFinite()) dbl.toInt() else fallback
    }

    private fun readPositiveInt(element: JsonElement?, fallback: Int): Int {
        val value = readCoercedInt(element, fallback)
        return if (value > 0) value else fallback
    }
}
