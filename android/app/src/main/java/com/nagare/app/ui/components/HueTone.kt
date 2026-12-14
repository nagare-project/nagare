package com.nagare.app.ui.components

import androidx.compose.ui.graphics.Color
import com.nagare.app.ui.theme.NagarePosterTone
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.pow
import kotlin.math.sin

/**
 * Per-work OKLCH tonal palette matching DESIGN.md ("发现页的页面染色" & "海报色").
 * When [hue] is null, falls back to neutral dark tones with zero chroma.
 */
data class WorkTonePalette(
    val ground: Color,
    val surface: Color,
    val pop: Color,
    val tone: Color,
    val toneQuiet: Color,
    val toneLine: Color,
    val toneFill: Color,
    val onSolid: Color,
)

object HueTone {
    val Neutral = WorkTonePalette(
        ground = Color(0xFF0A0A0B),
        surface = Color(0xFF141416),
        pop = Color(0xFF1C1C1E),
        tone = NagarePosterTone.posterTone,
        toneQuiet = NagarePosterTone.posterToneQuiet,
        toneLine = NagarePosterTone.posterToneMid,
        toneFill = NagarePosterTone.posterToneLow,
        onSolid = NagarePosterTone.posterOnTone,
    )

    fun forHue(hue: Double?): WorkTonePalette {
        if (hue == null || !hue.isFinite()) return Neutral
        val h = ((hue % 360.0) + 360.0) % 360.0
        return WorkTonePalette(
            ground = oklchToColor(l = 0.13, c = 0.012, hDeg = h),
            surface = oklchToColor(l = 0.18, c = 0.014, hDeg = h),
            pop = oklchToColor(l = 0.20, c = 0.016, hDeg = h),
            tone = oklchToColor(l = 0.76, c = 0.085, hDeg = h),
            toneQuiet = oklchToColor(l = 0.68, c = 0.070, hDeg = h),
            toneLine = oklchToColor(l = 0.52, c = 0.070, hDeg = h),
            toneFill = oklchToColor(l = 0.24, c = 0.045, hDeg = h),
            onSolid = oklchToColor(l = 0.15, c = 0.030, hDeg = h),
        )
    }

    /**
     * Converts OKLCH (L in 0..1, C >= 0, H in degrees) into sRGB [Color],
     * reducing chroma smoothly when out of sRGB gamut.
     */
    fun oklchToColor(l: Double, c: Double, hDeg: Double): Color {
        val hRad = hDeg * PI / 180.0
        val cosH = cos(hRad)
        val sinH = sin(hRad)

        val direct = oklchToLinearRgb(l, c, cosH, sinH)
        val rgb = if (inGamut(direct)) {
            direct
        } else {
            var lo = 0.0
            var hi = c
            var best = oklchToLinearRgb(l, 0.0, cosH, sinH)
            repeat(18) {
                val mid = (lo + hi) * 0.5
                val candidate = oklchToLinearRgb(l, mid, cosH, sinH)
                if (inGamut(candidate)) {
                    best = candidate
                    lo = mid
                } else {
                    hi = mid
                }
            }
            best
        }

        return Color(
            red = linearToSrgb(rgb[0]).coerceIn(0f, 1f),
            green = linearToSrgb(rgb[1]).coerceIn(0f, 1f),
            blue = linearToSrgb(rgb[2]).coerceIn(0f, 1f),
            alpha = 1f,
        )
    }

    private fun oklchToLinearRgb(l: Double, c: Double, cosH: Double, sinH: Double): DoubleArray {
        val a = c * cosH
        val b = c * sinH

        val lPrime = l + 0.3963377774 * a + 0.2158037573 * b
        val mPrime = l - 0.1055613458 * a - 0.0638541728 * b
        val sPrime = l - 0.0894841775 * a - 1.2914855480 * b

        val l3 = lPrime * lPrime * lPrime
        val m3 = mPrime * mPrime * mPrime
        val s3 = sPrime * sPrime * sPrime

        val r = +4.0767416621 * l3 - 3.3077115913 * m3 + 0.2309699292 * s3
        val g = -1.2684380046 * l3 + 2.6097574011 * m3 - 0.3413193965 * s3
        val bl = -0.0041960863 * l3 - 0.7034186147 * m3 + 1.7076147010 * s3
        return doubleArrayOf(r, g, bl)
    }

    private fun inGamut(rgb: DoubleArray): Boolean =
        rgb[0] in -1e-4..1.0001 && rgb[1] in -1e-4..1.0001 && rgb[2] in -1e-4..1.0001

    private fun linearToSrgb(v: Double): Float {
        val clamped = v.coerceIn(0.0, 1.0)
        val out = if (clamped <= 0.0031308) {
            12.92 * clamped
        } else {
            1.055 * clamped.pow(1.0 / 2.4) - 0.055
        }
        return out.toFloat()
    }
}
