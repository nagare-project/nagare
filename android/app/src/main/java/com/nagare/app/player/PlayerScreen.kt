package com.nagare.app.player

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.pm.ActivityInfo
import android.media.AudioManager
import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.detectDragGestures
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.automirrored.rounded.VolumeUp
import androidx.compose.material.icons.rounded.Brightness6
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.FastForward
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.LockOpen
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.SkipNext
import androidx.compose.material.icons.rounded.SkipPrevious
import androidx.compose.material.icons.rounded.Subtitles
import androidx.compose.material.icons.rounded.Tune
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.Slider
import androidx.compose.material3.SliderDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import androidx.media3.ui.PlayerView
import com.nagare.app.danmaku.DanmakuOverlayView
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareOutlinedButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import kotlin.math.abs
import kotlin.math.roundToInt
import kotlinx.coroutines.delay

private val PlayerSpeedOptions = listOf(0.5f, 0.75f, 1.0f, 1.25f, 1.5f, 2.0f)

private enum class ActivePlayerPanel {
    NONE,
    DANMAKU,
    SPEED,
    TRACKS,
}

@Composable
fun PlayerScreen(
    apiClient: NagareApiClient,
    initialFileId: String,
    initialTitle: String,
    initialEpisode: Int?,
    initialStartPosSec: Double,
    onExit: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val activity = remember(context) { context.findActivity() }
    val audioManager = remember(context) {
        context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager
    }
    val lifecycleOwner = LocalLifecycleOwner.current
    val density = LocalDensity.current

    val vm: PlayerViewModel = viewModel(
        key = "player_$initialFileId",
        factory = PlayerViewModel.factory(
            apiClient = apiClient,
            appContext = context,
            initialFileId = initialFileId,
            initialTitle = initialTitle,
            initialEpisode = initialEpisode,
            initialStartPosSec = initialStartPosSec,
        ),
    )

    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snap by vm.playbackSnapshot.collectAsStateWithLifecycle()

    val gestureController = remember { PlayerGestureController() }
    val edgeMarginPx = with(density) { NagareLayout.edgeGesture.toPx() }

    var hudVisible by remember { mutableStateOf(true) }
    var hudInteractionTick by remember { mutableIntStateOf(0) }
    var screenLocked by remember { mutableStateOf(false) }
    var activePanel by remember { mutableStateOf(ActivePlayerPanel.NONE) }
    var draggingAreaFraction by remember { mutableStateOf<Float?>(null) }

    // Gesture feedback overlay states
    var seekBadgeText by remember { mutableStateOf<String?>(null) }
    var seekBadgeTick by remember { mutableIntStateOf(0) }
    var longPressBoostActive by remember { mutableStateOf(false) }
    var scrubPreviewSec by remember { mutableStateOf<Double?>(null) }
    var scrubDeltaSec by remember { mutableStateOf(0.0) }
    var brightnessOverlay by remember { mutableStateOf<Float?>(null) }
    var volumeOverlay by remember { mutableStateOf<Float?>(null) }

    // Seekbar drag state
    var sliderDragging by remember { mutableStateOf(false) }
    var sliderDragMs by remember { mutableLongStateOf(0L) }

    // Track last applied payload generation & clear counter for DanmakuOverlayView
    var lastAppliedGen by remember { mutableLongStateOf(-1L) }
    var lastClearCounter by remember { mutableLongStateOf(0L) }
    var danmakuViewRef by remember { mutableStateOf<DanmakuOverlayView?>(null) }

    fun bumpHud() {
        hudInteractionTick++
    }

    // Lock landscape & immersive system bars for playback; restore on exit.
    DisposableEffect(activity) {
        val previousOrientation = activity?.requestedOrientation ?: ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
        activity?.requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
        val window = activity?.window
        val controller = window?.let { WindowCompat.getInsetsController(it, it.decorView) }
        controller?.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
        controller?.hide(WindowInsetsCompat.Type.systemBars())

        onDispose {
            danmakuViewRef?.clearDanmaku()
            activity?.requestedOrientation = previousOrientation
            controller?.show(WindowInsetsCompat.Type.systemBars())
        }
    }

    // Pause and save progress when backgrounded.
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_PAUSE) {
                vm.onPausePlayback()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // Auto-hide HUD 3.5s after last touch while playing with no open panels.
    LaunchedEffect(hudVisible, hudInteractionTick, snap.isPlaying, activePanel, sliderDragging) {
        if (hudVisible && snap.isPlaying && activePanel == ActivePlayerPanel.NONE && !sliderDragging) {
            delay(3500L)
            hudVisible = false
        }
    }

    // Auto-dismiss transient seek feedback badge.
    LaunchedEffect(seekBadgeTick) {
        if (seekBadgeText != null) {
            delay(900L)
            seekBadgeText = null
        }
    }

    BackHandler {
        if (activePanel != ActivePlayerPanel.NONE) {
            activePanel = ActivePlayerPanel.NONE
            draggingAreaFraction = null
        } else {
            vm.onExitPlayer()
            onExit()
        }
    }

    val readCurrentBrightness: () -> Float = {
        val raw = activity?.window?.attributes?.screenBrightness ?: -1f
        if (raw in 0f..1f) raw else 0.5f
    }

    val applyBrightness: (Float) -> Unit = { value ->
        val clamped = value.coerceIn(0.01f, 1.0f)
        activity?.window?.let { win ->
            val attrs = win.attributes
            attrs.screenBrightness = clamped
            win.attributes = attrs
        }
        brightnessOverlay = clamped
    }

    val readCurrentVolume: () -> Float = {
        val am = audioManager
        if (am != null) {
            val max = am.getStreamMaxVolume(AudioManager.STREAM_MUSIC).coerceAtLeast(1)
            val cur = am.getStreamVolume(AudioManager.STREAM_MUSIC)
            (cur.toFloat() / max.toFloat()).coerceIn(0f, 1f)
        } else {
            0.5f
        }
    }

    val applyVolume: (Float) -> Unit = { value ->
        val clamped = value.coerceIn(0f, 1f)
        audioManager?.let { am ->
            val max = am.getStreamMaxVolume(AudioManager.STREAM_MUSIC).coerceAtLeast(1)
            val idx = (clamped * max).roundToInt().coerceIn(0, max)
            am.setStreamVolume(AudioManager.STREAM_MUSIC, idx, 0)
        }
        volumeOverlay = clamped
    }

    val handleGestureAction: (PlayerGestureAction) -> Unit = { action ->
        when (action) {
            PlayerGestureAction.None,
            PlayerGestureAction.IgnoredEdge,
            -> Unit

            PlayerGestureAction.ToggleHud -> {
                if (activePanel != ActivePlayerPanel.NONE) {
                    activePanel = ActivePlayerPanel.NONE
                    draggingAreaFraction = null
                } else {
                    hudVisible = !hudVisible
                    if (hudVisible) bumpHud()
                }
            }

            PlayerGestureAction.ShowLockPrompt -> {
                hudVisible = true
                bumpHud()
            }

            is PlayerGestureAction.SeekDelta -> {
                vm.engine.seekBy((action.deltaSec * 1000.0).toLong())
                val sign = if (action.deltaSec >= 0) "+" else ""
                seekBadgeText = "${sign}${action.deltaSec.roundToInt()} 秒"
                seekBadgeTick++
            }

            is PlayerGestureAction.SetLongPressSpeed -> {
                vm.engine.setSpeed(action.speed)
                longPressBoostActive = true
            }

            is PlayerGestureAction.RestoreSpeed -> {
                vm.engine.setSpeed(action.speed)
                longPressBoostActive = false
            }

            is PlayerGestureAction.ScrubPreview -> {
                vm.setSeeking(true)
                scrubPreviewSec = action.targetSec
                scrubDeltaSec = action.deltaSec
            }

            is PlayerGestureAction.ScrubCommit -> {
                vm.engine.seekTo((action.targetSec * 1000.0).toLong())
                vm.setSeeking(false)
                scrubPreviewSec = null
            }

            PlayerGestureAction.ScrubCancel -> {
                vm.setSeeking(false)
                scrubPreviewSec = null
            }

            is PlayerGestureAction.SetBrightness -> applyBrightness(action.value)
            is PlayerGestureAction.SetVolume -> applyVolume(action.value)

            PlayerGestureAction.EndOverlayDrag -> {
                brightnessOverlay = null
                volumeOverlay = null
            }
        }
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .background(Color.Black)
            .onSizeChanged { size ->
                gestureController.updateViewport(
                    widthPx = size.width.toFloat(),
                    heightPx = size.height.toFloat(),
                    edgeMarginPx = edgeMarginPx,
                )
            },
    ) {
        // 1. Video surface (Media3 PlayerView with built-in controllers disabled)
        AndroidView(
            factory = { ctx -> vm.engine.createVideoView(ctx) },
            update = { view ->
                view.keepScreenOn = snap.isPlaying
            },
            onRelease = { view ->
                view.keepScreenOn = false
                (view as? PlayerView)?.player = null
            },
            modifier = Modifier.fillMaxSize(),
        )

        // 2. Native Choreographer 60/120Hz DanmakuOverlayView stacked directly on top
        AndroidView(
            factory = { ctx ->
                DanmakuOverlayView(ctx).also { view ->
                    danmakuViewRef = view
                }
            },
            update = { view ->
                if (uiState.danmakuClearCounter != lastClearCounter) {
                    lastClearCounter = uiState.danmakuClearCounter
                    view.clearDanmaku()
                    view.onStartMedia()
                }
                if (uiState.danmakuPayloadGeneration != lastAppliedGen) {
                    lastAppliedGen = uiState.danmakuPayloadGeneration
                    val payload = uiState.danmakuPayloadJson
                    if (!payload.isNullOrBlank()) {
                        view.setPayloadJson(payload)
                    } else {
                        view.clearDanmaku()
                    }
                }
                view.setDanmakuVisible(uiState.danmakuVisible)
                view.updateTimePos(snap.positionMs / 1000.0)
                view.updatePaused(!snap.isPlaying)
                view.updateBuffering(snap.isBuffering)
                view.updateSeeking(uiState.isSeeking || sliderDragging)
                view.updateSpeed(snap.speed.toDouble())
            },
            modifier = Modifier.fillMaxSize(),
        )

        // 3. Touch gesture capture surface (strictly ignoring 20dp screen edges)
        // Use rememberUpdatedState so 100ms playback ticks never cancel active drags or long-presses.
        val currentLocked by rememberUpdatedState(screenLocked)
        val currentSnap by rememberUpdatedState(snap)
        val currentHandleAction by rememberUpdatedState(handleGestureAction)
        var dragTotalX by remember { mutableFloatStateOf(0f) }
        var dragTotalY by remember { mutableFloatStateOf(0f) }

        Box(
            modifier = Modifier
                .fillMaxSize()
                .pointerInput(Unit) {
                    detectTapGestures(
                        onTap = { pos ->
                            gestureController.isLocked = currentLocked
                            currentHandleAction(gestureController.onSingleTap(pos.x, pos.y))
                        },
                        onDoubleTap = { pos ->
                            gestureController.isLocked = currentLocked
                            currentHandleAction(gestureController.onDoubleTap(pos.x, pos.y))
                        },
                        onLongPress = { pos ->
                            gestureController.isLocked = currentLocked
                            currentHandleAction(
                                gestureController.onLongPressStart(pos.x, pos.y, currentSnap.speed),
                            )
                        },
                    )
                }
                // Detect finger release after long-press to restore previous playback speed
                .pointerInput(Unit) {
                    awaitEachGesture {
                        awaitFirstDown(requireUnconsumed = false)
                        do {
                            val event = awaitPointerEvent()
                        } while (event.changes.any { it.pressed })
                        if (gestureController.longPressActive) {
                            currentHandleAction(gestureController.onLongPressEnd())
                        }
                    }
                }
                .pointerInput(Unit) {
                    detectDragGestures(
                        onDragStart = { startPos ->
                            dragTotalX = 0f
                            dragTotalY = 0f
                            gestureController.isLocked = currentLocked
                            currentHandleAction(
                                gestureController.onDragStart(
                                    x = startPos.x,
                                    y = startPos.y,
                                    currentPositionSec = currentSnap.positionMs / 1000.0,
                                    durationSec = currentSnap.durationMs / 1000.0,
                                    currentBrightness = readCurrentBrightness(),
                                    currentVolume = readCurrentVolume(),
                                ),
                            )
                        },
                        onDrag = { change, dragAmount ->
                            dragTotalX += dragAmount.x
                            dragTotalY += dragAmount.y
                            val act = gestureController.onDragMove(dragTotalX, dragTotalY)
                            if (act != PlayerGestureAction.None && act != PlayerGestureAction.IgnoredEdge) {
                                change.consume()
                                currentHandleAction(act)
                            }
                        },
                        onDragEnd = {
                            currentHandleAction(gestureController.onDragEnd())
                        },
                        onDragCancel = {
                            currentHandleAction(gestureController.onDragCancel())
                        },
                    )
                },
        )

        // 4. Danmaku display-area dashed guide line while dragging "显示区域" slider
        draggingAreaFraction?.let { areaFrac ->
            Canvas(modifier = Modifier.fillMaxSize()) {
                val y = size.height * areaFrac.coerceIn(0.2f, 0.98f)
                drawLine(
                    color = Color.White.copy(alpha = 0.55f),
                    start = Offset(32.dp.toPx(), y),
                    end = Offset(size.width - 32.dp.toPx(), y),
                    strokeWidth = 1.5.dp.toPx(),
                    pathEffect = PathEffect.dashPathEffect(floatArrayOf(18f, 12f)),
                )
            }
        }

        // 5. Center feedback overlays (buffering, 2x long-press, seek, scrub, brightness, volume)
        if (longPressBoostActive) {
            PlayerCenterPill(
                modifier = Modifier
                    .align(Alignment.TopCenter)
                    .safeDrawingPadding()
                    .padding(top = 18.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.FastForward,
                    contentDescription = null,
                    tint = NagareColor.accent,
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(6.dp))
                Text(
                    text = "2.0x 倍速播放中",
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.text,
                )
            }
        }

        when {
            scrubPreviewSec != null -> {
                val target = scrubPreviewSec ?: 0.0
                val deltaStr = if (scrubDeltaSec >= 0) {
                    "+${scrubDeltaSec.roundToInt()}s"
                } else {
                    "${scrubDeltaSec.roundToInt()}s"
                }
                PlayerCenterPill(modifier = Modifier.align(Alignment.Center)) {
                    Text(
                        text = "${Formatters.formatDurationSec(target)} / ${Formatters.formatDurationMs(snap.durationMs)}  ($deltaStr)",
                        style = NagareTextStyles.monoLabel,
                        color = NagareColor.text,
                    )
                }
            }

            brightnessOverlay != null -> {
                val pct = ((brightnessOverlay ?: 0f) * 100f).roundToInt()
                PlayerCenterPill(modifier = Modifier.align(Alignment.Center)) {
                    Icon(
                        imageVector = Icons.Rounded.Brightness6,
                        contentDescription = null,
                        tint = NagareColor.text,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text(
                        text = "亮度 $pct%",
                        style = NagareTextStyles.monoLabel,
                        color = NagareColor.text,
                    )
                }
            }

            volumeOverlay != null -> {
                val pct = ((volumeOverlay ?: 0f) * 100f).roundToInt()
                PlayerCenterPill(modifier = Modifier.align(Alignment.Center)) {
                    Icon(
                        imageVector = Icons.AutoMirrored.Rounded.VolumeUp,
                        contentDescription = null,
                        tint = NagareColor.text,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text(
                        text = "音量 $pct%",
                        style = NagareTextStyles.monoLabel,
                        color = NagareColor.text,
                    )
                }
            }

            seekBadgeText != null -> {
                PlayerCenterPill(modifier = Modifier.align(Alignment.Center)) {
                    Text(
                        text = seekBadgeText.orEmpty(),
                        style = NagareTextStyles.monoLabel,
                        color = NagareColor.text,
                    )
                }
            }

            snap.isBuffering -> {
                PlayerCenterPill(modifier = Modifier.align(Alignment.Center)) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(16.dp),
                        strokeWidth = 2.dp,
                        color = NagareColor.accent,
                    )
                    Spacer(Modifier.width(8.dp))
                    Text(
                        text = "缓冲中…",
                        style = NagareTextStyles.caption,
                        color = NagareColor.text,
                    )
                }
            }
        }

        // Playback error card
        if (!snap.errorMessage.isNullOrBlank()) {
            Surface(
                modifier = Modifier
                    .align(Alignment.Center)
                    .widthIn(max = 360.dp)
                    .padding(NagareSpacing.md),
                shape = RoundedCornerShape(NagareRadius.lg),
                color = NagareColor.bgElevated,
                border = BorderStroke(1.dp, NagareColor.popoverBorder),
            ) {
                Column(
                    modifier = Modifier.padding(NagareSpacing.md),
                    verticalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Text(
                        text = "播放中断",
                        style = NagareTextStyles.h3,
                        color = NagareColor.errorOnElevated,
                    )
                    Text(
                        text = snap.errorMessage.orEmpty(),
                        style = NagareTextStyles.bodySm,
                        color = NagareColor.textSecondary,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        NagareOutlinedButton(
                            text = "返回",
                            onClick = {
                                vm.onExitPlayer()
                                onExit()
                            },
                        )
                        NagarePrimaryButton(
                            text = "重试",
                            onClick = {
                                vm.openEpisode(
                                    fileId = uiState.fileId,
                                    title = uiState.title,
                                    episode = uiState.episode,
                                    startPosSec = snap.positionMs / 1000.0,
                                )
                            },
                        )
                    }
                }
            }
        }

        // Next episode 5s countdown card (DESIGN.md)
        val countdown = uiState.nextCountdownSec
        val nextEp = uiState.nextEpisode
        if (countdown != null && nextEp != null) {
            Surface(
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .safeDrawingPadding()
                    .padding(end = NagareSpacing.lg, bottom = 92.dp)
                    .widthIn(min = 240.dp, max = 300.dp),
                shape = RoundedCornerShape(NagareRadius.lg),
                color = NagareColor.bgElevated,
                border = BorderStroke(1.dp, NagareColor.popoverBorder),
            ) {
                Column(
                    modifier = Modifier.padding(NagareSpacing.md),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "下一集 · ${countdown}s 后自动播放",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.teal,
                    )
                    Text(
                        text = nextEp.episode?.let { "第 $it 集 ${nextEp.title}" } ?: nextEp.title,
                        style = NagareTextStyles.label,
                        color = NagareColor.text,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        NagareOutlinedButton(
                            text = "取消",
                            onClick = { vm.cancelCountdown() },
                            modifier = Modifier.weight(1f),
                        )
                        NagarePrimaryButton(
                            text = "立即播放",
                            onClick = { vm.playNextEpisode() },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }
        }

        // 6. Locked-screen minimal unlock button when locked
        AnimatedVisibility(
            visible = screenLocked && hudVisible,
            enter = fadeIn(),
            exit = fadeOut(),
            modifier = Modifier
                .align(Alignment.CenterStart)
                .safeDrawingPadding()
                .padding(start = NagareSpacing.md),
        ) {
            NagareCircleIconButton(
                icon = Icons.Rounded.Lock,
                contentDescription = "解锁屏幕",
                containerColor = NagareColor.badgeScrim,
                iconTint = NagareColor.accent,
                onClick = {
                    screenLocked = false
                    gestureController.isLocked = false
                    bumpHud()
                },
            )
        }

        // 7. Full HUD (Top Scrim + Bottom Scrim with DanmakuHeatmapBar & Controls)
        AnimatedVisibility(
            visible = hudVisible && !screenLocked,
            enter = fadeIn(),
            exit = fadeOut(),
            modifier = Modifier.fillMaxSize(),
        ) {
            Box(modifier = Modifier.fillMaxSize()) {
                // Top Scrim
                Row(
                    modifier = Modifier
                        .align(Alignment.TopCenter)
                        .fillMaxWidth()
                        .background(
                            Brush.verticalGradient(
                                colors = listOf(Color.Black.copy(alpha = 0.78f), Color.Transparent),
                            ),
                        )
                        .safeDrawingPadding()
                        .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    NagareCircleIconButton(
                        icon = Icons.AutoMirrored.Rounded.ArrowBack,
                        contentDescription = "退出播放",
                        containerColor = Color.Transparent,
                        iconTint = NagareColor.text,
                        onClick = {
                            vm.onExitPlayer()
                            onExit()
                        },
                    )
                    Column(modifier = Modifier.weight(1f)) {
                        val headerTitle = buildString {
                            append(uiState.title.ifBlank { "正在播放" })
                            uiState.episode?.takeIf { it > 0 }?.let { append(" · 第 $it 集") }
                        }
                        Text(
                            text = headerTitle,
                            style = NagareTextStyles.h3,
                            color = NagareColor.text,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Subtitles,
                        contentDescription = "音轨与字幕",
                        containerColor = Color.Transparent,
                        iconTint = if (activePanel == ActivePlayerPanel.TRACKS) NagareColor.accent else NagareColor.text,
                        onClick = {
                            activePanel = if (activePanel == ActivePlayerPanel.TRACKS) {
                                ActivePlayerPanel.NONE
                            } else {
                                ActivePlayerPanel.TRACKS
                            }
                            bumpHud()
                        },
                    )
                    NagareCircleIconButton(
                        icon = Icons.Rounded.LockOpen,
                        contentDescription = "锁定屏幕",
                        containerColor = Color.Transparent,
                        iconTint = NagareColor.text,
                        onClick = {
                            screenLocked = true
                            activePanel = ActivePlayerPanel.NONE
                            gestureController.isLocked = true
                            bumpHud()
                        },
                    )
                }

                // Bottom Scrim + Heatmap + Seekbar + Controls
                Column(
                    modifier = Modifier
                        .align(Alignment.BottomCenter)
                        .fillMaxWidth()
                        .background(
                            Brush.verticalGradient(
                                colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.88f)),
                            ),
                        )
                        .safeDrawingPadding()
                        .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                ) {
                    val effectivePosMs = if (sliderDragging) sliderDragMs else snap.positionMs
                    val durationMs = snap.durationMs.coerceAtLeast(1L)
                    val progressFraction = (effectivePosMs.toFloat() / durationMs.toFloat()).coerceIn(0f, 1f)

                    // Smooth Danmaku Heatmap directly above seekbar (hidden when danmaku hidden)
                    DanmakuHeatmapBar(
                        buckets = uiState.heatmap,
                        progressFraction = progressFraction,
                        visible = uiState.danmakuVisible,
                        modifier = Modifier.padding(horizontal = 6.dp),
                    )

                    // Seekbar + mono timestamps
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = Formatters.formatDurationMs(effectivePosMs),
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.text,
                        )
                        Slider(
                            value = progressFraction,
                            onValueChange = { frac ->
                                sliderDragging = true
                                vm.setSeeking(true)
                                sliderDragMs = (frac * durationMs).toLong()
                                bumpHud()
                            },
                            onValueChangeFinished = {
                                vm.engine.seekTo(sliderDragMs)
                                sliderDragging = false
                                vm.setSeeking(false)
                                bumpHud()
                            },
                            colors = SliderDefaults.colors(
                                thumbColor = NagareColor.text,
                                activeTrackColor = NagareColor.accent,
                                inactiveTrackColor = Color.White.copy(alpha = 0.22f),
                            ),
                            modifier = Modifier.weight(1f),
                        )
                        Text(
                            text = Formatters.formatDurationMs(snap.durationMs),
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.textSecondary,
                        )
                    }

                    // Transport + Danmaku + Speed control bar
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        // Left: Prev / Play-Pause / Next
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            NagareCircleIconButton(
                                icon = Icons.Rounded.SkipPrevious,
                                contentDescription = "上一集",
                                containerColor = Color.Transparent,
                                iconTint = if (uiState.prevEpisode != null) NagareColor.text else NagareColor.textTertiary,
                                onClick = {
                                    if (uiState.prevEpisode != null) {
                                        vm.playPrevEpisode()
                                        bumpHud()
                                    }
                                },
                            )

                            // Cinema scheme Play/Pause button: solid white circle + black icon (DESIGN.md)
                            Box(
                                modifier = Modifier
                                    .size(NagareLayout.touchMin)
                                    .clip(CircleShape)
                                    .background(Color.White)
                                    .clickable {
                                        vm.engine.togglePlayPause()
                                        bumpHud()
                                    },
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(
                                    imageVector = if (snap.isPlaying) Icons.Rounded.Pause else Icons.Rounded.PlayArrow,
                                    contentDescription = if (snap.isPlaying) "暂停" else "播放",
                                    tint = Color.Black,
                                    modifier = Modifier.size(26.dp),
                                )
                            }

                            NagareCircleIconButton(
                                icon = Icons.Rounded.SkipNext,
                                contentDescription = "下一集",
                                containerColor = Color.Transparent,
                                iconTint = if (uiState.nextEpisode != null) NagareColor.text else NagareColor.textTertiary,
                                onClick = {
                                    if (uiState.nextEpisode != null) {
                                        vm.playNextEpisode()
                                        bumpHud()
                                    }
                                },
                            )
                        }

                        // Right: Danmaku toggle pill + Danmaku tune pill + Speed pill
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            // Danmaku ON/OFF pill ("弹" button — accentFill when ON per DESIGN.md)
                            Box(
                                modifier = Modifier
                                    .height(36.dp)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(if (uiState.danmakuVisible) NagareColor.accentFill else NagareColor.bgFill)
                                    .clickable {
                                        vm.toggleDanmakuVisible()
                                        bumpHud()
                                    }
                                    .padding(horizontal = 14.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = if (uiState.danmakuVisible) "弹 · 开" else "弹 · 关",
                                    style = NagareTextStyles.caption.copy(fontWeight = FontWeight.Medium),
                                    color = if (uiState.danmakuVisible) NagareColor.text else NagareColor.textSecondary,
                                )
                            }

                            // Minimalist Danmaku Settings toggle
                            Row(
                                modifier = Modifier
                                    .height(36.dp)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(
                                        if (activePanel == ActivePlayerPanel.DANMAKU) NagareColor.accentDim
                                        else NagareColor.bgFill,
                                    )
                                    .clickable {
                                        activePanel = if (activePanel == ActivePlayerPanel.DANMAKU) {
                                            ActivePlayerPanel.NONE
                                        } else {
                                            ActivePlayerPanel.DANMAKU
                                        }
                                        bumpHud()
                                    }
                                    .padding(horizontal = 12.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Tune,
                                    contentDescription = "弹幕设置",
                                    tint = if (activePanel == ActivePlayerPanel.DANMAKU) NagareColor.accent else NagareColor.text,
                                    modifier = Modifier.size(16.dp),
                                )
                                Text(
                                    text = "弹幕",
                                    style = NagareTextStyles.caption,
                                    color = if (activePanel == ActivePlayerPanel.DANMAKU) NagareColor.accent else NagareColor.text,
                                )
                            }

                            // Playback speed pill
                            Box(
                                modifier = Modifier
                                    .height(36.dp)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(
                                        if (activePanel == ActivePlayerPanel.SPEED) NagareColor.accentDim
                                        else NagareColor.bgFill,
                                    )
                                    .clickable {
                                        activePanel = if (activePanel == ActivePlayerPanel.SPEED) {
                                            ActivePlayerPanel.NONE
                                        } else {
                                            ActivePlayerPanel.SPEED
                                        }
                                        bumpHud()
                                    }
                                    .padding(horizontal = 12.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = Formatters.formatSpeed(snap.speed),
                                    style = NagareTextStyles.monoCaption,
                                    color = if (abs(snap.speed - 1.0f) > 0.01f) NagareColor.accent else NagareColor.text,
                                )
                            }
                        }
                    }
                }
            }
        }

        // 8. Floating Panels (DanmakuSettingsSheet / Speed Picker / Audio & Subtitle Tracks)
        if (activePanel == ActivePlayerPanel.DANMAKU) {
            DanmakuSettingsSheet(
                state = uiState.danmakuSheet,
                onStyleChange = { vm.updateDanmakuStyle(it) },
                onResetStyle = { vm.resetDanmakuStyle() },
                onSelectEpisode = { vm.selectDanmakuEpisode(it) },
                onLoadAllEpisodes = { vm.loadAllDanmakuEpisodes() },
                onSearchAnime = { vm.searchDanmakuAnime(it) },
                onPickAnime = { vm.pickDanmakuAnime(it) },
                onAreaDragging = { draggingAreaFraction = it },
                onDismiss = {
                    activePanel = ActivePlayerPanel.NONE
                    draggingAreaFraction = null
                },
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .safeDrawingPadding()
                    .padding(end = NagareSpacing.md, bottom = 92.dp),
            )
        }

        if (activePanel == ActivePlayerPanel.SPEED) {
            Surface(
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .safeDrawingPadding()
                    .padding(end = NagareSpacing.md, bottom = 92.dp)
                    .width(160.dp),
                shape = RoundedCornerShape(NagareRadius.lg),
                color = NagareColor.popover,
                border = BorderStroke(1.dp, NagareColor.popoverBorder),
            ) {
                Column(modifier = Modifier.padding(NagareSpacing.sm)) {
                    Text(
                        text = "播放倍速",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        modifier = Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                    )
                    PlayerSpeedOptions.forEach { spd ->
                        val selected = abs(snap.speed - spd) < 0.01f
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(38.dp)
                                .clip(RoundedCornerShape(NagareRadius.sm))
                                .background(if (selected) NagareColor.accentDim else Color.Transparent)
                                .clickable {
                                    vm.engine.setSpeed(spd)
                                    activePanel = ActivePlayerPanel.NONE
                                    bumpHud()
                                }
                                .padding(horizontal = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Text(
                                text = Formatters.formatSpeed(spd),
                                style = NagareTextStyles.monoLabel,
                                color = if (selected) NagareColor.accentOnElevated else NagareColor.text,
                            )
                            if (selected) {
                                Icon(
                                    imageVector = Icons.Rounded.Check,
                                    contentDescription = null,
                                    tint = NagareColor.accentOnElevated,
                                    modifier = Modifier.size(16.dp),
                                )
                            }
                        }
                    }
                }
            }
        }

        if (activePanel == ActivePlayerPanel.TRACKS) {
            TracksPopover(
                audioTracks = snap.audioTracks,
                subtitleTracks = snap.subtitleTracks,
                onSelectAudio = {
                    vm.engine.selectAudioTrack(it)
                    activePanel = ActivePlayerPanel.NONE
                },
                onSelectSubtitle = {
                    vm.engine.selectSubtitleTrack(it)
                    activePanel = ActivePlayerPanel.NONE
                },
                onDismiss = { activePanel = ActivePlayerPanel.NONE },
                modifier = Modifier
                    .align(Alignment.TopEnd)
                    .safeDrawingPadding()
                    .padding(top = 60.dp, end = NagareSpacing.md),
            )
        }
    }
}

@Composable
private fun PlayerCenterPill(
    modifier: Modifier = Modifier,
    content: @Composable () -> Unit,
) {
    Row(
        modifier = modifier
            .clip(RoundedCornerShape(NagareRadius.full))
            .background(NagareColor.toast)
            .border(1.dp, NagareColor.toastBorder, RoundedCornerShape(NagareRadius.full))
            .padding(horizontal = 14.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        content()
    }
}

@Composable
private fun TracksPopover(
    audioTracks: List<PlayerTrackInfo>,
    subtitleTracks: List<PlayerTrackInfo>,
    onSelectAudio: (String) -> Unit,
    onSelectSubtitle: (String?) -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Surface(
        modifier = modifier.widthIn(min = 240.dp, max = 300.dp),
        shape = RoundedCornerShape(NagareRadius.lg),
        color = NagareColor.popover,
        border = BorderStroke(1.dp, NagareColor.popoverBorder),
    ) {
        Column(
            modifier = Modifier.padding(NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(text = "音轨与字幕", style = NagareTextStyles.label, color = NagareColor.text)
                Box(
                    modifier = Modifier
                        .size(28.dp)
                        .clip(CircleShape)
                        .clickable(onClick = onDismiss),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Close,
                        contentDescription = "关闭",
                        tint = NagareColor.textSecondary,
                        modifier = Modifier.size(16.dp),
                    )
                }
            }

            Text(text = "音轨", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
            if (audioTracks.isEmpty()) {
                Text(text = "默认音轨", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
            } else {
                audioTracks.forEach { track ->
                    TrackOptionRow(
                        label = track.label,
                        selected = track.selected,
                        onClick = { onSelectAudio(track.id) },
                    )
                }
            }

            HorizontalDivider(color = NagareColor.hairline)

            Text(text = "内封字幕", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
            val anySubSelected = subtitleTracks.any { it.selected }
            TrackOptionRow(
                label = "关闭字幕",
                selected = !anySubSelected,
                onClick = { onSelectSubtitle(null) },
            )
            subtitleTracks.forEach { track ->
                TrackOptionRow(
                    label = track.label,
                    selected = track.selected,
                    onClick = { onSelectSubtitle(track.id) },
                )
            }
        }
    }
}

@Composable
private fun TrackOptionRow(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .height(36.dp)
            .clip(RoundedCornerShape(NagareRadius.sm))
            .background(if (selected) NagareColor.accentDim else Color.Transparent)
            .clickable(onClick = onClick)
            .padding(horizontal = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Text(
            text = label,
            style = NagareTextStyles.label,
            color = if (selected) NagareColor.accentOnElevated else NagareColor.text,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (selected) {
            Icon(
                imageVector = Icons.Rounded.Check,
                contentDescription = null,
                tint = NagareColor.accentOnElevated,
                modifier = Modifier.size(16.dp),
            )
        }
    }
}

private tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}
