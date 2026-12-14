package com.nagare.app.player

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectHorizontalDragGestures
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowLeft
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import kotlin.math.abs
import kotlin.math.roundToInt

enum class DanmakuSheetView {
    TUNE,
    SOURCE,
    SEARCH,
}

data class DanmakuSheetEpisode(
    val id: Long,
    val num: String,
    val title: String,
)

data class DanmakuSheetSearchResult(
    val dandanAnimeId: Long,
    val bgmId: Int,
    val title: String,
    val episodes: Int,
)

data class DanmakuStyleParams(
    val opacity: Int = 75,        // 10..100
    val area: Float = 0.75f,      // 0.25, 0.50, 0.75, 0.95
    val fontSize: Int = 50,       // 1..100 (step 1)
    val scrollDur: Float = 11.0f, // 18, 14, 11, 8, 5.5
)

data class DanmakuSheetUiState(
    val hasTrack: Boolean = false,
    val loading: Boolean = false,
    val epLabel: String = "未匹配",
    val count: Int = 0,
    val animeTitle: String = "",
    val episodeId: Long = 0L,
    val style: DanmakuStyleParams = DanmakuStyleParams(),
    val episodes: List<DanmakuSheetEpisode> = emptyList(),
    val allLoaded: Boolean = false,
    val loadingAll: Boolean = false,
    val searching: Boolean = false,
    val searchQuery: String = "",
    val searchError: String? = null,
    val searchResults: List<DanmakuSheetSearchResult> = emptyList(),
)

private data class StopOption(val label: String, val value: Float)

private val AreaStops = listOf(
    StopOption("1/4屏", 0.25f),
    StopOption("半屏", 0.50f),
    StopOption("3/4屏", 0.75f),
    StopOption("满屏", 0.95f),
)

private val SpeedStops = listOf(
    StopOption("极慢", 18.0f),
    StopOption("较慢", 14.0f),
    StopOption("适中", 11.0f),
    StopOption("较快", 8.0f),
    StopOption("极快", 5.5f),
)

private fun nearestStopIndex(stops: List<StopOption>, value: Float): Int {
    var bestIdx = 0
    var bestDist = Float.MAX_VALUE
    stops.forEachIndexed { idx, opt ->
        val d = abs(value - opt.value)
        if (d < bestDist) {
            bestDist = d
            bestIdx = idx
        }
    }
    return bestIdx
}

/**
 * Minimalist single-card 3-view danmaku control sheet matching
 * `internal/mpv/ui/scripts/nagare/danmaku.lua` (tune / source / search).
 */
@Composable
fun DanmakuSettingsSheet(
    state: DanmakuSheetUiState,
    onStyleChange: (DanmakuStyleParams) -> Unit,
    onResetStyle: () -> Unit,
    onSelectEpisode: (Long) -> Unit,
    onLoadAllEpisodes: () -> Unit,
    onSearchAnime: (String) -> Unit,
    onPickAnime: (DanmakuSheetSearchResult) -> Unit,
    onAreaDragging: (Float?) -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    var currentView by remember { mutableStateOf(DanmakuSheetView.TUNE) }
    var searchInput by remember(state.searchQuery) { mutableStateOf(state.searchQuery) }

    Surface(
        modifier = modifier
            .widthIn(min = 310.dp, max = 360.dp)
            .clickable(enabled = false) {},
        shape = RoundedCornerShape(NagareRadius.lg),
        color = NagareColor.popover,
        border = BorderStroke(1.dp, NagareColor.popoverBorder),
    ) {
        Column(
            modifier = Modifier.padding(NagareSpacing.md),
        ) {
            when (currentView) {
                DanmakuSheetView.TUNE -> TuneView(
                    state = state,
                    onStyleChange = onStyleChange,
                    onResetStyle = onResetStyle,
                    onAreaDragging = onAreaDragging,
                    onOpenSource = { currentView = DanmakuSheetView.SOURCE },
                    onDismiss = onDismiss,
                )

                DanmakuSheetView.SOURCE -> SourceView(
                    state = state,
                    onBack = { currentView = DanmakuSheetView.TUNE },
                    onOpenSearch = { currentView = DanmakuSheetView.SEARCH },
                    onSelectEpisode = { epId ->
                        onSelectEpisode(epId)
                        currentView = DanmakuSheetView.TUNE
                    },
                    onLoadAll = onLoadAllEpisodes,
                )

                DanmakuSheetView.SEARCH -> SearchView(
                    state = state,
                    query = searchInput,
                    onQueryChange = { searchInput = it },
                    onSubmitSearch = {
                        val trimmed = searchInput.trim()
                        if (trimmed.isNotEmpty()) {
                            onSearchAnime(trimmed)
                        }
                    },
                    onBack = { currentView = DanmakuSheetView.SOURCE },
                    onPickAnime = { item ->
                        onPickAnime(item)
                        currentView = DanmakuSheetView.SOURCE
                    },
                )
            }
        }
    }
}

@Composable
private fun TuneView(
    state: DanmakuSheetUiState,
    onStyleChange: (DanmakuStyleParams) -> Unit,
    onResetStyle: () -> Unit,
    onAreaDragging: (Float?) -> Unit,
    onOpenSource: () -> Unit,
    onDismiss: () -> Unit,
) {
    // Header: episode + count on left, "更换 ›" on right
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Row(
            modifier = Modifier.weight(1f),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        ) {
            Text(
                text = state.epLabel.ifBlank { "未匹配" },
                style = NagareTextStyles.label,
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            val meta = when {
                state.loading -> "载入中…"
                state.hasTrack || state.count > 0 -> "${Formatters.formatCount(state.count)} 条"
                else -> ""
            }
            if (meta.isNotEmpty()) {
                Text(
                    text = meta,
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                )
            }
        }

        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onOpenSource)
                .padding(horizontal = 6.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = "更换",
                style = NagareTextStyles.caption,
                color = NagareColor.accentOnElevated,
            )
            Icon(
                imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
                contentDescription = "更换弹幕源",
                tint = NagareColor.accentOnElevated,
                modifier = Modifier.size(16.dp),
            )
        }
        Spacer(Modifier.width(4.dp))
        Box(
            modifier = Modifier
                .size(28.dp)
                .clip(RoundedCornerShape(NagareRadius.full))
                .clickable(onClick = onDismiss),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Rounded.Close,
                contentDescription = "关闭弹幕设置",
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(16.dp),
            )
        }
    }

    Spacer(Modifier.height(10.dp))

    val style = state.style

    // 1. Opacity 10..100%
    PillSliderRow(
        label = "不透明度",
        valueText = "${style.opacity}%",
        isMonoValue = true,
        fraction = ((style.opacity - 10) / 90f).coerceIn(0f, 1f),
        onFractionChange = { frac ->
            val next = (10 + frac * 90f).roundToInt().coerceIn(10, 100)
            if (next != style.opacity) {
                onStyleChange(style.copy(opacity = next))
            }
        },
        onDragStateChange = {},
    )
    Spacer(Modifier.height(NagareSpacing.sm))

    // 2. Display area (4 stops: 1/4, 1/2, 3/4, full)
    val areaIdx = nearestStopIndex(AreaStops, style.area)
    PillSliderRow(
        label = "显示区域",
        valueText = AreaStops[areaIdx].label,
        isMonoValue = false,
        fraction = (areaIdx + 1) / AreaStops.size.toFloat(),
        onFractionChange = { frac ->
            val idx = (frac * (AreaStops.size - 1)).roundToInt().coerceIn(0, AreaStops.lastIndex)
            val nextArea = AreaStops[idx].value
            onAreaDragging(nextArea)
            if (abs(nextArea - style.area) > 1e-4f) {
                onStyleChange(style.copy(area = nextArea))
            }
        },
        onDragStateChange = { dragging ->
            if (dragging) onAreaDragging(style.area) else onAreaDragging(null)
        },
    )
    Spacer(Modifier.height(NagareSpacing.sm))

    // 3. Font size 1..100 step 1
    PillSliderRow(
        label = "弹幕字号",
        valueText = "${style.fontSize}",
        isMonoValue = true,
        fraction = ((style.fontSize - 1) / 99f).coerceIn(0f, 1f),
        onFractionChange = { frac ->
            val next = (1 + frac * 99f).roundToInt().coerceIn(1, 100)
            if (next != style.fontSize) {
                onStyleChange(style.copy(fontSize = next))
            }
        },
        onDragStateChange = {},
    )
    Spacer(Modifier.height(NagareSpacing.sm))

    // 4. Scroll speed (5 stops)
    val speedIdx = nearestStopIndex(SpeedStops, style.scrollDur)
    PillSliderRow(
        label = "滚动速度",
        valueText = SpeedStops[speedIdx].label,
        isMonoValue = false,
        fraction = (speedIdx + 1) / SpeedStops.size.toFloat(),
        onFractionChange = { frac ->
            val idx = (frac * (SpeedStops.size - 1)).roundToInt().coerceIn(0, SpeedStops.lastIndex)
            val nextSpeed = SpeedStops[idx].value
            if (abs(nextSpeed - style.scrollDur) > 1e-4f) {
                onStyleChange(style.copy(scrollDur = nextSpeed))
            }
        },
        onDragStateChange = {},
    )

    Spacer(Modifier.height(10.dp))

    // Footer: "恢复默认"
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.End,
    ) {
        Text(
            text = "恢复默认",
            style = NagareTextStyles.caption,
            color = NagareColor.textSecondary,
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onResetStyle)
                .padding(horizontal = 8.dp, vertical = 4.dp),
        )
    }
}

@Composable
private fun PillSliderRow(
    label: String,
    valueText: String,
    isMonoValue: Boolean,
    fraction: Float,
    onFractionChange: (Float) -> Unit,
    onDragStateChange: (Boolean) -> Unit,
) {
    var trackWidthPx by remember { mutableIntStateOf(1) }
    var dragging by remember { mutableStateOf(false) }
    var dragPosX by remember { mutableFloatStateOf(0f) }

    val currentOnFractionChange by rememberUpdatedState(onFractionChange)
    val currentOnDragStateChange by rememberUpdatedState(onDragStateChange)
    val shape = RoundedCornerShape(9.dp)
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(38.dp)
            .clip(shape)
            .background(NagareColor.glassLight)
            .then(
                if (dragging) Modifier.border(1.dp, NagareColor.glassLightBorder, shape)
                else Modifier
            )
            .onSizeChanged { trackWidthPx = it.width.coerceAtLeast(1) }
            .pointerInput(Unit) {
                detectTapGestures { offset ->
                    val f = (offset.x / trackWidthPx.toFloat()).coerceIn(0f, 1f)
                    currentOnFractionChange(f)
                }
            }
            .pointerInput(Unit) {
                detectHorizontalDragGestures(
                    onDragStart = { offset ->
                        dragging = true
                        dragPosX = offset.x
                        currentOnDragStateChange(true)
                        val f = (dragPosX / trackWidthPx.toFloat()).coerceIn(0f, 1f)
                        currentOnFractionChange(f)
                    },
                    onDragEnd = {
                        dragging = false
                        currentOnDragStateChange(false)
                    },
                    onDragCancel = {
                        dragging = false
                        currentOnDragStateChange(false)
                    },
                    onHorizontalDrag = { change, dragAmount ->
                        change.consume()
                        dragPosX = (dragPosX + dragAmount).coerceIn(0f, trackWidthPx.toFloat())
                        val f = (dragPosX / trackWidthPx.toFloat()).coerceIn(0f, 1f)
                        currentOnFractionChange(f)
                    },
                )
            }
            .semantics {
                contentDescription = "$label $valueText"
            },
    ) {
        // Fill bar
        Box(
            modifier = Modifier
                .fillMaxHeight()
                .fillMaxWidth(fraction.coerceIn(0.06f, 1f))
                .clip(shape)
                .background(Color.White.copy(alpha = 0.22f)),
        )

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .fillMaxHeight()
                .padding(horizontal = 12.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = label,
                style = NagareTextStyles.label,
                color = NagareColor.text,
            )
            Text(
                text = valueText,
                style = if (isMonoValue) NagareTextStyles.monoCaption else NagareTextStyles.caption,
                color = NagareColor.text,
            )
        }
    }
}

@Composable
private fun SourceView(
    state: DanmakuSheetUiState,
    onBack: () -> Unit,
    onOpenSearch: () -> Unit,
    onSelectEpisode: (Long) -> Unit,
    onLoadAll: () -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onBack)
                .padding(vertical = 4.dp, horizontal = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowLeft,
                contentDescription = "返回弹幕调节",
                tint = NagareColor.accentOnElevated,
                modifier = Modifier.size(16.dp),
            )
            Text(
                text = "弹幕调节",
                style = NagareTextStyles.caption,
                color = NagareColor.accentOnElevated,
            )
        }

        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onOpenSearch)
                .padding(vertical = 4.dp, horizontal = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Icon(
                imageVector = Icons.Rounded.Search,
                contentDescription = null,
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(14.dp),
            )
            Text(
                text = "搜其他番",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
        }
    }

    Spacer(Modifier.height(10.dp))

    if (state.episodes.isEmpty()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(44.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "暂无缓存剧集",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
            Text(
                text = "搜其他番",
                style = NagareTextStyles.caption,
                color = NagareColor.accentOnElevated,
                modifier = Modifier
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .clickable(onClick = onOpenSearch)
                    .padding(horizontal = 8.dp, vertical = 6.dp),
            )
        }
    } else {
        LazyColumn(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(max = 200.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            items(state.episodes, key = { it.id }) { ep ->
                val active = ep.id != 0L && ep.id == state.episodeId
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(38.dp)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(if (active) NagareColor.accentDim else Color.Transparent)
                        .clickable { onSelectEpisode(ep.id) }
                        .padding(horizontal = 8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = ep.num,
                        style = NagareTextStyles.monoCaption,
                        color = if (active) NagareColor.accentOnElevated else NagareColor.textSecondary,
                        modifier = Modifier.width(34.dp),
                    )
                    Text(
                        text = ep.title.ifBlank { "第 ${ep.num} 集" },
                        style = NagareTextStyles.label,
                        color = NagareColor.text,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    if (active) {
                        Icon(
                            imageVector = Icons.Rounded.Check,
                            contentDescription = "当前弹幕源",
                            tint = NagareColor.accentOnElevated,
                            modifier = Modifier.size(16.dp),
                        )
                    }
                }
            }
        }
    }

    if (!state.allLoaded) {
        Spacer(Modifier.height(10.dp))
        HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)
        Spacer(Modifier.height(10.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "已缓存正片",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
            if (state.loadingAll) {
                Text(
                    text = "载入中…",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            } else {
                Text(
                    text = "载入全部剧集",
                    style = NagareTextStyles.caption,
                    color = NagareColor.accentOnElevated,
                    modifier = Modifier
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .clickable(onClick = onLoadAll)
                        .padding(horizontal = 6.dp, vertical = 4.dp),
                )
            }
        }
    }
}

@Composable
private fun SearchView(
    state: DanmakuSheetUiState,
    query: String,
    onQueryChange: (String) -> Unit,
    onSubmitSearch: () -> Unit,
    onBack: () -> Unit,
    onPickAnime: (DanmakuSheetSearchResult) -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onBack)
                .padding(vertical = 4.dp, horizontal = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowLeft,
                contentDescription = "返回选集",
                tint = NagareColor.accentOnElevated,
                modifier = Modifier.size(16.dp),
            )
            Text(
                text = "返回选集",
                style = NagareTextStyles.caption,
                color = NagareColor.accentOnElevated,
            )
        }
    }

    Spacer(Modifier.height(10.dp))

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .height(40.dp)
            .clip(RoundedCornerShape(9.dp))
            .background(NagareColor.glassLight)
            .border(1.dp, NagareColor.glassLightBorder, RoundedCornerShape(9.dp))
            .padding(horizontal = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            imageVector = Icons.Rounded.Search,
            contentDescription = null,
            tint = NagareColor.textSecondary,
            modifier = Modifier.size(16.dp),
        )
        Spacer(Modifier.width(8.dp))
        Box(modifier = Modifier.weight(1f)) {
            if (query.isEmpty()) {
                Text(
                    text = "输入番剧名搜索",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textTertiary,
                )
            }
            BasicTextField(
                value = query,
                onValueChange = onQueryChange,
                singleLine = true,
                textStyle = NagareTextStyles.label.copy(color = NagareColor.text),
                cursorBrush = SolidColor(NagareColor.accent),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                keyboardActions = KeyboardActions(onSearch = { onSubmitSearch() }),
                modifier = Modifier.fillMaxWidth(),
            )
        }
        Text(
            text = "搜索",
            style = NagareTextStyles.caption,
            color = NagareColor.accentOnElevated,
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.sm))
                .clickable(onClick = onSubmitSearch)
                .padding(horizontal = 6.dp, vertical = 4.dp),
        )
    }

    Spacer(Modifier.height(10.dp))

    when {
        state.searching -> {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                CircularProgressIndicator(
                    modifier = Modifier.size(16.dp),
                    strokeWidth = 2.dp,
                    color = NagareColor.accent,
                )
                Text(
                    text = "搜索中…",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            }
        }

        !state.searchError.isNullOrBlank() -> {
            Text(
                text = state.searchError.orEmpty(),
                style = NagareTextStyles.caption,
                color = NagareColor.errorOnElevated,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        state.searchResults.isNotEmpty() -> {
            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 190.dp),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                items(
                    state.searchResults,
                    key = { "${it.dandanAnimeId}:${it.bgmId}:${it.title}" },
                ) { item ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(38.dp)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .clickable { onPickAnime(item) }
                            .padding(horizontal = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = item.title,
                            style = NagareTextStyles.label,
                            color = NagareColor.text,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        if (item.episodes > 0) {
                            Spacer(Modifier.width(8.dp))
                            Text(
                                text = "${item.episodes} 集",
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }
                }
            }
        }
    }
}
