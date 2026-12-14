package com.nagare.app.danmaku

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.os.Build
import android.util.AttributeSet
import android.view.Choreographer
import android.view.MotionEvent
import android.view.View
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.roundToInt

/**
 * Native 60/120Hz Choreographer-driven danmaku overlay view implementing RenderPayload v1.
 *
 * Key properties:
 * - Touch pass-through: never consumes input events so player gestures below work uninterrupted.
 * - Stateless per-frame coordinate evaluation driven by [DanmakuClock] (monotonic PLL + deadband).
 * - Strict anti-overlap O(log N + K) active selection capped at 120 items per frame.
 * - Dual-bounded LRU [Bitmap] cache (max 256 entries AND max 16 MiB) with deterministic recycling.
 * - Zero idle battery drain: stops [Choreographer] immediately when paused, buffering, seeking,
 *   hidden, empty, detached, or window visibility != [View.VISIBLE].
 */
class DanmakuOverlayView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0,
) : View(context, attrs, defStyleAttr) {

    private val clock = DanmakuClock()
    private val activeIndices = IntArray(DanmakuDefaults.MAX_ACTIVE_PER_FRAME)
    private val glyphCanvas = Canvas()
    private val deferredRecycles = ArrayList<Bitmap>(16)

    private var isDrawing = false

    private val bitmapCache = DanmakuLruCache<Bitmap>(
        maxEntries = DanmakuDefaults.CACHE_MAX_ENTRIES,
        maxBytes = DanmakuDefaults.CACHE_MAX_BYTES,
        byteSizeOf = { bmp -> bmp.allocationByteCount.toLong() },
        onEvict = { bmp -> recycleOrDefer(bmp) },
    )

    private val strokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        color = Color.BLACK
        strokeJoin = Paint.Join.ROUND
        strokeCap = Paint.Cap.ROUND
        strokeMiter = 2f
        isSubpixelText = true
        isLinearText = true
    }

    private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = Color.WHITE
        isSubpixelText = true
        isLinearText = true
    }

    private val bitmapPaint = Paint(Paint.FILTER_BITMAP_FLAG).apply {
        isAntiAlias = true
    }

    private var payload: DanmakuRenderPayload? = null
    private var danmakuVisible: Boolean = true

    private var isAttached: Boolean = false
    private var isWindowVisible: Boolean = false
    private var isFrameCallbackPosted: Boolean = false
    private var hasFrameHostSec: Boolean = false
    private var lastFrameHostSec: Double = 0.0

    private var lastCanvasScale: Double = 0.0
    private var lastDensity: Float = 0f

    private var cachedFontName: String? = null
    private var cachedTypeface: Typeface = resolveTypeface(DanmakuDefaults.FONT_NAME)

    private val frameCallback = object : Choreographer.FrameCallback {
        override fun doFrame(frameTimeNanos: Long) {
            isFrameCallbackPosted = false
            if (!shouldRunChoreographer()) {
                return
            }
            lastFrameHostSec = frameTimeNanos * NANOS_TO_SECONDS
            hasFrameHostSec = true
            invalidate()
            if (shouldRunChoreographer()) {
                isFrameCallbackPosted = true
                Choreographer.getInstance().postFrameCallback(this)
            }
        }
    }

    init {
        isClickable = false
        isFocusable = false
        importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
        setWillNotDraw(false)
    }

    override fun onTouchEvent(event: MotionEvent?): Boolean = false

    fun setPayloadJson(json: String) {
        val parsed = DanmakuPayloadParser.parse(json)
        if (parsed == null) {
            clearDanmaku()
            return
        }
        val prev = payload
        if (prev != null &&
            (prev.style.fontSize != parsed.style.fontSize || prev.style.fontName != parsed.style.fontName)
        ) {
            bitmapCache.clear()
        }
        payload = parsed
        danmakuVisible = parsed.visible
        updateChoreographerState()
        invalidate()
    }

    fun setDanmakuVisible(visible: Boolean) {
        if (danmakuVisible == visible) return
        danmakuVisible = visible
        updateChoreographerState()
        invalidate()
    }

    fun clearDanmaku() {
        stopChoreographer()
        payload = null
        bitmapCache.clear()
        invalidate()
    }

    fun onStartMedia() {
        clock.onStartMedia(nowHostSec())
        hasFrameHostSec = false
        updateChoreographerState()
        invalidate()
    }

    fun updateTimePos(seconds: Double) {
        if (!seconds.isFinite()) return
        val snapped = clock.updateTimePos(seconds, nowHostSec())
        updateChoreographerState()
        if (snapped || !isFrameCallbackPosted) {
            hasFrameHostSec = false
            invalidate()
        }
    }

    fun updatePaused(paused: Boolean) {
        clock.setPaused(paused, nowHostSec())
        updateChoreographerState()
    }

    fun updateBuffering(buffering: Boolean) {
        clock.setBuffering(buffering, nowHostSec())
        updateChoreographerState()
    }

    fun updateSeeking(seeking: Boolean) {
        val wasSeeking = clock.seeking
        clock.setSeeking(seeking, nowHostSec())
        updateChoreographerState()
        if (wasSeeking && !seeking) {
            hasFrameHostSec = false
            invalidate()
        }
    }

    fun updateSpeed(speed: Double) {
        clock.setSpeed(speed, nowHostSec())
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        isAttached = true
        isWindowVisible = windowVisibility == VISIBLE
        updateChoreographerState()
        invalidate()
    }

    override fun onDetachedFromWindow() {
        isAttached = false
        isWindowVisible = false
        stopChoreographer()
        bitmapCache.clear()
        drainDeferredRecycles()
        super.onDetachedFromWindow()
    }

    override fun onWindowVisibilityChanged(visibility: Int) {
        super.onWindowVisibilityChanged(visibility)
        isWindowVisible = visibility == VISIBLE
        updateChoreographerState()
        if (isWindowVisible) {
            invalidate()
        }
    }

    override fun onVisibilityChanged(changedView: View, visibility: Int) {
        super.onVisibilityChanged(changedView, visibility)
        updateChoreographerState()
        if (visibility == VISIBLE) {
            invalidate()
        }
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        val p = payload
        if (w > 0 && h > 0 && p != null) {
            val rect = DanmakuActiveSelector.computeCanvasRect(
                viewW = w.toDouble(),
                viewH = h.toDouble(),
                playResX = p.playResX.toDouble(),
                playResY = p.playResY.toDouble(),
            )
            if (rect != null && lastCanvasScale > 0.0 && abs(rect.scale - lastCanvasScale) > SCALE_EPSILON) {
                bitmapCache.clear()
                lastCanvasScale = rect.scale
            }
        }
        updateChoreographerState()
        invalidate()
    }

    override fun onDraw(canvas: Canvas) {
        val p = payload ?: return
        if (!danmakuVisible || p.events.isEmpty() || !clock.hasTime) return

        val viewW = width.toDouble()
        val viewH = height.toDouble()
        val rect = DanmakuActiveSelector.computeCanvasRect(
            viewW = viewW,
            viewH = viewH,
            playResX = p.playResX.toDouble(),
            playResY = p.playResY.toDouble(),
        ) ?: return

        val density = resources.displayMetrics.density.coerceAtLeast(1f)
        if ((lastCanvasScale > 0.0 && abs(rect.scale - lastCanvasScale) > SCALE_EPSILON) ||
            (lastDensity > 0f && abs(density - lastDensity) > DENSITY_EPSILON)
        ) {
            bitmapCache.clear()
        }
        lastCanvasScale = rect.scale
        lastDensity = density

        val sampleHost = if (hasFrameHostSec) lastFrameHostSec else nowHostSec()
        hasFrameHostSec = false
        val t = clock.sample(sampleHost)

        val activeCount = DanmakuActiveSelector.selectActiveInto(
            events = p.events,
            prefixMaxEnd = p.prefixMaxEnd,
            t = t,
            outIndices = activeIndices,
            cap = DanmakuDefaults.MAX_ACTIVE_PER_FRAME,
        )
        if (activeCount == 0) return

        val scaledFontSizePx = maxOf(MIN_FONT_SIZE_DP * density, (p.style.fontSize * rect.scale).toFloat())
        val minOutlinePx = MIN_OUTLINE_DP * density
        val maxOutlinePx = (MAX_OUTLINE_BASE_PX * rect.scale).toFloat()
        val proportionalOutlinePx = (p.style.fontSize * OUTLINE_FONT_RATIO * rect.scale).toFloat()
        val outlinePx = minOf(proportionalOutlinePx, maxOutlinePx).coerceAtLeast(minOutlinePx)

        val typeface = getTypefaceFor(p.style.fontName)
        strokePaint.typeface = typeface
        strokePaint.textSize = scaledFontSizePx
        strokePaint.strokeWidth = outlinePx * 2f

        fillPaint.typeface = typeface
        fillPaint.textSize = scaledFontSizePx

        bitmapPaint.alpha = (p.style.opacity.coerceIn(0.0, 1.0) * 255.0).roundToInt().coerceIn(0, 255)

        isDrawing = true
        try {
            for (i in 0 until activeCount) {
                val ev = p.events[activeIndices[i]]
                val cacheKey = buildDanmakuGlyphKey(
                    color = ev.color,
                    fontSizePx = scaledFontSizePx,
                    outlinePx = outlinePx,
                    fontName = p.style.fontName,
                    text = ev.text,
                )

                var ownsUncachedBitmap = false
                var bmp = bitmapCache.get(cacheKey)
                if (bmp == null || bmp.isRecycled) {
                    bmp = rasterizeGlyph(ev.text, ev.color, outlinePx) ?: continue
                    if (!bitmapCache.put(cacheKey, bmp)) {
                        ownsUncachedBitmap = true
                    }
                }

                val drawX: Float
                val drawY: Float
                when (ev.mode) {
                    DanmakuMode.TOP -> {
                        drawX = (rect.offsetX + (rect.width - bmp.width) * 0.5).toFloat()
                        drawY = (rect.offsetY + ev.y * rect.scale).toFloat()
                    }
                    DanmakuMode.BOTTOM -> {
                        drawX = (rect.offsetX + (rect.width - bmp.width) * 0.5).toFloat()
                        drawY = (rect.offsetY + ev.y * rect.scale - bmp.height).toFloat()
                    }
                    else -> {
                        val x = DanmakuActiveSelector.computeScrollX(
                            t = t,
                            start = ev.start,
                            end = ev.end,
                            canvasW = viewW,
                            itemW = bmp.width.toDouble(),
                        )
                        if (x == null) {
                            if (ownsUncachedBitmap) {
                                deferredRecycles.add(bmp)
                            }
                            continue
                        }
                        drawX = x.toFloat()
                        drawY = (rect.offsetY + ev.y * rect.scale).toFloat()
                    }
                }

                canvas.drawBitmap(bmp, drawX, drawY, bitmapPaint)
                if (ownsUncachedBitmap) {
                    deferredRecycles.add(bmp)
                }
            }
        } finally {
            isDrawing = false
            drainDeferredRecycles()
        }
    }

    private fun rasterizeGlyph(text: String, colorRgb: Int, outlinePx: Float): Bitmap? {
        if (text.isEmpty()) return null
        val textWidth = fillPaint.measureText(text)
        if (!textWidth.isFinite() || textWidth <= 0f) return null

        val fm = fillPaint.fontMetrics
        val ascent = -fm.ascent
        val descent = fm.descent
        val textHeight = ascent + descent
        if (!textHeight.isFinite() || textHeight <= 0f) return null

        val pad = ceil(outlinePx + 2f).toInt().coerceAtLeast(2)
        val bmpW = (ceil(textWidth).toInt() + pad * 2).coerceIn(1, MAX_GLYPH_PIXEL_WIDTH)
        val bmpH = (ceil(textHeight).toInt() + pad * 2).coerceIn(1, MAX_GLYPH_PIXEL_HEIGHT)

        val bitmap = try {
            Bitmap.createBitmap(bmpW, bmpH, Bitmap.Config.ARGB_8888)
        } catch (_: OutOfMemoryError) {
            bitmapCache.clear()
            return null
        }

        val originX = pad.toFloat()
        val baselineY = pad.toFloat() + ascent

        fillPaint.color = (0xFF shl 24) or (colorRgb and 0xFFFFFF)

        glyphCanvas.setBitmap(bitmap)
        try {
            // Pass 1: black round-join stroke; inner half is covered by pass 2 fill.
            glyphCanvas.drawText(text, originX, baselineY, strokePaint)
            // Pass 2: opaque colored text fill on top of stroke.
            glyphCanvas.drawText(text, originX, baselineY, fillPaint)
        } finally {
            glyphCanvas.setBitmap(null)
        }
        return bitmap
    }

    private fun getTypefaceFor(fontName: String): Typeface {
        if (cachedFontName == fontName) return cachedTypeface
        val resolved = resolveTypeface(fontName)
        cachedFontName = fontName
        cachedTypeface = resolved
        return resolved
    }

    private fun resolveTypeface(fontName: String): Typeface {
        val base = if (fontName.isBlank() || fontName.equals(DanmakuDefaults.FONT_NAME, ignoreCase = true)) {
            Typeface.SANS_SERIF
        } else {
            Typeface.create(fontName, Typeface.NORMAL)
        }
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            Typeface.create(base, FONT_WEIGHT_MEDIUM, false)
        } else {
            Typeface.create(base, Typeface.BOLD)
        }
    }

    private fun shouldRunChoreographer(): Boolean {
        val p = payload ?: return false
        if (!danmakuVisible || !isShown) return false
        if (p.events.isEmpty() || !clock.hasTime) return false
        if (clock.paused || clock.buffering || clock.seeking) return false
        if (!isAttached || !isWindowVisible) return false
        if (width <= 0 || height <= 0) return false
        return true
    }

    private fun updateChoreographerState() {
        if (shouldRunChoreographer()) {
            startChoreographer()
        } else {
            stopChoreographer()
        }
    }

    private fun startChoreographer() {
        if (isFrameCallbackPosted) return
        isFrameCallbackPosted = true
        Choreographer.getInstance().postFrameCallback(frameCallback)
    }

    private fun stopChoreographer() {
        if (!isFrameCallbackPosted) return
        isFrameCallbackPosted = false
        Choreographer.getInstance().removeFrameCallback(frameCallback)
    }

    private fun recycleOrDefer(bitmap: Bitmap) {
        if (isDrawing) {
            deferredRecycles.add(bitmap)
        } else if (!bitmap.isRecycled) {
            bitmap.recycle()
        }
    }

    private fun drainDeferredRecycles() {
        if (deferredRecycles.isEmpty()) return
        for (i in 0 until deferredRecycles.size) {
            val bmp = deferredRecycles[i]
            if (!bmp.isRecycled) {
                bmp.recycle()
            }
        }
        deferredRecycles.clear()
    }

    // Matches Choreographer.FrameCallback frameTimeNanos (System.nanoTime monotonic clock domain).
    private fun nowHostSec(): Double = System.nanoTime() * NANOS_TO_SECONDS

    companion object {
        private const val NANOS_TO_SECONDS: Double = 1e-9
        private const val SCALE_EPSILON: Double = 0.001
        private const val DENSITY_EPSILON: Float = 0.01f
        private const val MIN_FONT_SIZE_DP: Float = 4f
        private const val MIN_OUTLINE_DP: Float = 0.6f
        private const val MAX_OUTLINE_BASE_PX: Double = 2.0
        private const val OUTLINE_FONT_RATIO: Double = 0.045
        private const val FONT_WEIGHT_MEDIUM: Int = 500
        private const val MAX_GLYPH_PIXEL_WIDTH: Int = 4096
        private const val MAX_GLYPH_PIXEL_HEIGHT: Int = 1024
    }
}
