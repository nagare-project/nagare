package com.nagare.app.ui.components

import androidx.compose.ui.graphics.Color
import com.nagare.app.data.FreshnessInfo
import com.nagare.app.data.PosterTones
import java.text.NumberFormat
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import kotlin.math.max
import kotlin.math.roundToInt

object Formatters {
    private val timeFormatter: DateTimeFormatter = DateTimeFormatter.ofPattern("HH:mm")

    fun formatDurationMs(ms: Long): String {
        val totalSec = (ms / 1000L).coerceAtLeast(0L)
        return formatDurationSec(totalSec.toDouble())
    }

    fun formatDurationSec(seconds: Double): String {
        if (!seconds.isFinite() || seconds < 0.0) return "00:00"
        val total = seconds.toLong()
        val hours = total / 3600L
        val mins = (total % 3600L) / 60L
        val secs = total % 60L
        return if (hours > 0L) {
            String.format(Locale.US, "%d:%02d:%02d", hours, mins, secs)
        } else {
            String.format(Locale.US, "%02d:%02d", mins, secs)
        }
    }

    fun formatRemainingMinutes(positionSec: Double, durationSec: Double): String {
        if (!durationSec.isFinite() || durationSec <= 0.0) return ""
        val remainingSec = (durationSec - positionSec).coerceAtLeast(0.0)
        val mins = max(1, (remainingSec / 60.0).roundToInt())
        return "还剩 $mins 分钟"
    }

    fun formatCount(n: Int): String =
        NumberFormat.getIntegerInstance(Locale.US).format(n.coerceAtLeast(0))

    fun formatBytes(bytes: Long): String {
        val b = bytes.coerceAtLeast(0L)
        return when {
            b >= 1024L * 1024L * 1024L -> String.format(Locale.US, "%.2f GB", b / (1024.0 * 1024.0 * 1024.0))
            b >= 1024L * 1024L -> String.format(Locale.US, "%.1f MB", b / (1024.0 * 1024.0))
            b >= 1024L -> String.format(Locale.US, "%.1f KB", b / 1024.0)
            else -> "$b B"
        }
    }

    fun formatScore(bangumiScore: Double?, anilistScore: Int?): String? {
        if (bangumiScore != null && bangumiScore > 0.0) {
            return String.format(Locale.US, "%.1f", bangumiScore)
        }
        if (anilistScore != null && anilistScore > 0) {
            return String.format(Locale.US, "%.1f", anilistScore / 10.0)
        }
        return null
    }

    fun formatEpisodeNumber(episode: Int?): String {
        if (episode == null || episode <= 0) return "--"
        return String.format(Locale.US, "%02d", episode)
    }

    fun formatAiringTime(epochSec: Long): String {
        if (epochSec <= 0L) return ""
        return Instant.ofEpochSecond(epochSec)
            .atZone(ZoneId.systemDefault())
            .format(timeFormatter)
    }

    fun formatSeasonLabel(season: String?, year: Int?): String {
        val cn = when (season?.uppercase(Locale.US)) {
            "WINTER", "冬" -> "冬季"
            "SPRING", "春" -> "春季"
            "SUMMER", "夏" -> "夏季"
            "FALL", "秋" -> "秋季"
            else -> season.orEmpty()
        }
        return when {
            year != null && cn.isNotEmpty() -> "${year}年 $cn"
            year != null -> "${year}年"
            cn.isNotEmpty() -> cn
            else -> ""
        }
    }

    fun formatStatusLabel(status: String?): String? = when (status?.uppercase(Locale.US)) {
        "RELEASING" -> "连载中"
        "FINISHED" -> "已完结"
        "NOT_YET_RELEASED" -> "待播"
        "CANCELLED" -> "已取消"
        "HIATUS" -> "停更"
        else -> null
    }

    fun formatWatchlistStatus(status: String?): String = when (status?.lowercase(Locale.US)) {
        "watching", "current" -> "在看"
        "plan_to_watch", "planned", "planning" -> "想看"
        "completed" -> "看过"
        "dropped" -> "搁置"
        "paused" -> "暂停"
        else -> "未收藏"
    }

    fun formatFreshnessMessage(freshness: FreshnessInfo?, fetchedAtSec: Long? = null): String? {
        if (freshness == null || (!freshness.offline && !freshness.stale)) return null
        val epochMs = parseIsoTimestampMs(freshness.fetchedAt)
            ?: fetchedAtSec?.takeIf { it > 0L }?.times(1000L)
        if (epochMs == null || epochMs <= 0L) {
            return "离线 · 显示的是上次缓存的内容"
        }
        val elapsedMin = ((System.currentTimeMillis() - epochMs) / 60_000L).coerceAtLeast(1L)
        return when {
            elapsedMin < 60L -> "离线 · 显示的是 $elapsedMin 分钟前的内容"
            elapsedMin < 1440L -> "离线 · 显示的是 ${elapsedMin / 60L} 小时前的内容"
            else -> "离线 · 显示的是 ${elapsedMin / 1440L} 天前的内容"
        }
    }

    fun formatSpeed(speed: Float): String {
        val rounded = (speed * 100f).roundToInt() / 100f
        return when {
            rounded % 1.0f == 0f -> "${rounded.toInt()}.0x"
            (rounded * 10f) % 1.0f == 0f -> String.format(Locale.US, "%.1fx", rounded)
            else -> String.format(Locale.US, "%.2fx", rounded)
        }
    }

    fun parseHexColor(hex: String?, fallback: Color): Color {
        if (hex.isNullOrBlank()) return fallback
        val cleaned = hex.trim().removePrefix("#")
        return try {
            when (cleaned.length) {
                6 -> Color(0xFF000000L or cleaned.toLong(16))
                8 -> Color(cleaned.toLong(16))
                else -> fallback
            }
        } catch (_: NumberFormatException) {
            fallback
        }
    }

    fun resolvePosterTone(tones: PosterTones?, fallbackHue: Double? = null): WorkTonePalette {
        if (tones != null) {
            val base = HueTone.forHue(tones.hue)
            return base.copy(
                tone = parseHexColor(tones.tone, base.tone),
                toneQuiet = parseHexColor(tones.quiet, base.toneQuiet),
                toneLine = parseHexColor(tones.mid, base.toneLine),
                toneFill = parseHexColor(tones.low, base.toneFill),
                onSolid = parseHexColor(tones.onTone, base.onSolid),
            )
        }
        return HueTone.forHue(fallbackHue)
    }

    private fun parseIsoTimestampMs(raw: String?): Long? {
        if (raw.isNullOrBlank()) return null
        return try {
            Instant.parse(raw).toEpochMilli()
        } catch (_: Exception) {
            raw.toLongOrNull()?.let { if (it < 10_000_000_000L) it * 1000L else it }
        }
    }
}
