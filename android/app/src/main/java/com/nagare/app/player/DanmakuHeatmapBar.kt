package com.nagare.app.player

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.clipRect
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.nagare.app.ui.theme.NagareColor

/**
 * Smooth waveform density graph drawn directly above the player seekbar.
 * Automatically hides when danmaku is turned off or when no heatmap buckets exist.
 */
@Composable
fun DanmakuHeatmapBar(
    buckets: List<Double>,
    progressFraction: Float,
    visible: Boolean,
    modifier: Modifier = Modifier,
    height: Dp = 22.dp,
) {
    val hasData = buckets.size >= 2 && buckets.any { it > 0.0 }
    AnimatedVisibility(
        visible = visible && hasData,
        enter = fadeIn(),
        exit = fadeOut(),
        modifier = modifier,
    ) {
        Canvas(
            modifier = Modifier
                .fillMaxWidth()
                .height(height),
        ) {
            val w = size.width
            val h = size.height
            if (w <= 0f || h <= 0f || buckets.size < 2) return@Canvas

            val maxVal = buckets.maxOrNull()?.coerceAtLeast(1e-6) ?: 1.0
            val count = buckets.size
            val stepX = w / (count - 1).toFloat()
            val topPad = 2.dp.toPx()
            val usableH = (h - topPad).coerceAtLeast(1f)

            val points = Array(count) { i ->
                val norm = (buckets[i] / maxVal).coerceIn(0.0, 1.0).toFloat()
                val x = i * stepX
                val y = h - norm * usableH
                Offset(x, y)
            }

            val linePath = Path().apply {
                moveTo(points[0].x, points[0].y)
                for (i in 0 until count - 1) {
                    val p0 = points[i]
                    val p1 = points[i + 1]
                    val midX = (p0.x + p1.x) * 0.5f
                    cubicTo(midX, p0.y, midX, p1.y, p1.x, p1.y)
                }
            }

            val fillPath = Path().apply {
                addPath(linePath)
                lineTo(w, h)
                lineTo(0f, h)
                close()
            }

            // Unplayed portion (subtle neutral white wave)
            drawPath(
                path = fillPath,
                brush = Brush.verticalGradient(
                    colors = listOf(
                        Color.White.copy(alpha = 0.24f),
                        Color.White.copy(alpha = 0.04f),
                    ),
                ),
            )
            drawPath(
                path = linePath,
                color = Color.White.copy(alpha = 0.36f),
                style = Stroke(width = 1.25.dp.toPx(), cap = StrokeCap.Round),
            )

            // Played portion (clipped up to progressFraction, highlighted with NagareColor.accent)
            val splitX = (progressFraction.coerceIn(0f, 1f)) * w
            if (splitX > 0f) {
                clipRect(left = 0f, top = 0f, right = splitX, bottom = h) {
                    drawPath(
                        path = fillPath,
                        brush = Brush.verticalGradient(
                            colors = listOf(
                                NagareColor.accent.copy(alpha = 0.45f),
                                NagareColor.accent.copy(alpha = 0.08f),
                            ),
                        ),
                    )
                    drawPath(
                        path = linePath,
                        color = NagareColor.accent.copy(alpha = 0.90f),
                        style = Stroke(width = 1.4.dp.toPx(), cap = StrokeCap.Round),
                    )
                }
            }
        }
    }
}
