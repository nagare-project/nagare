package com.nagare.app.ui.schedule

import android.provider.Settings
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.FormatListBulleted
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowLeft
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.CalendarMonth
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.GridView
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Tune
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.ScheduleAiringItem
import com.nagare.app.data.TopYearCount
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.HueTone
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagarePosterCard
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.OfflineFreshnessBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.time.LocalDate
import java.util.Locale
import kotlinx.coroutines.delay

private val RankGold = Color(0xFFFFD60AL)
private val CoverHairlineBorder = Color.White.copy(alpha = 0.06f)

@Composable
fun ScheduleScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    initialMode: String = "",
    initialSeason: String = "",
    initialYear: Int = 0,
    initialHue: String = "",
    initialGenre: String = "",
    onOpenSearch: (query: String, mode: String) -> Unit = { _, _ -> },
    modifier: Modifier = Modifier,
) {
    val vm: ScheduleViewModel = viewModel(factory = ScheduleViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current

    val reducedMotion = remember(context) {
        val scale = runCatching {
            Settings.Global.getFloat(context.contentResolver, Settings.Global.ANIMATOR_DURATION_SCALE, 1f)
        }.getOrDefault(1f)
        scale == 0f
    }

    LaunchedEffect(initialMode, initialSeason, initialYear, initialHue, initialGenre) {
        vm.applyInitialRoute(
            mode = initialMode,
            season = initialSeason,
            year = initialYear,
            hue = initialHue,
            genre = initialGenre,
        )
    }

    // Keep "现在 · HH:mm" and airing countdowns live every minute.
    LaunchedEffect(Unit) {
        while (true) {
            delay(60_000L)
            vm.updateNowMs()
        }
    }

    var showSeasonalFilterSheet by remember { mutableStateOf(false) }
    var showSeasonYearPicker by remember { mutableStateOf(false) }
    var showTopOlderYearPicker by remember { mutableStateOf(false) }
    var showTopGenrePicker by remember { mutableStateOf(false) }

    Column(
        modifier = modifier
            .fillMaxSize()
            .background(NagareColor.bg)
            .statusBarsPadding(),
    ) {
        // Unified Top Header: left 3-segment large title switcher + right circular action buttons
        UnifiedExploreTopBar(
            selectedMode = uiState.mode,
            seasonalViewMode = uiState.seasonalViewMode,
            topViewMode = uiState.topViewMode,
            onSelectMode = { vm.selectMode(it) },
            onToggleSeasonalView = { vm.toggleSeasonalViewMode() },
            onToggleTopView = { vm.toggleTopViewMode() },
            onOpenSearch = { onOpenSearch("", "catalog") },
        )

        uiState.freshnessBanner?.let { banner ->
            OfflineFreshnessBanner(
                message = banner,
                onRetry = {
                    when (uiState.mode) {
                        BrowseMode.SCHEDULE -> vm.loadSchedule()
                        BrowseMode.SEASONAL -> vm.loadSeasonal()
                        BrowseMode.TOP -> vm.loadTop()
                    }
                },
                modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 4.dp),
            )
        }

        when (uiState.mode) {
            BrowseMode.SCHEDULE -> ScheduleTabContent(
                uiState = uiState,
                apiClient = apiClient,
                reducedMotion = reducedMotion,
                onSelectDay = { vm.selectDay(it) },
                onRetry = { vm.loadSchedule() },
                onOpenDetail = onOpenDetail,
            )

            BrowseMode.SEASONAL -> SeasonalTabContent(
                uiState = uiState,
                apiClient = apiClient,
                onStepSeason = { vm.stepSeason(it) },
                onOpenSeasonPicker = { showSeasonYearPicker = true },
                onOpenFilterSheet = { showSeasonalFilterSheet = true },
                onUpdateFilter = { vm.updateSeasonalFilter(it) },
                onClearFilters = { vm.resetSeasonalFilter() },
                onRetry = { vm.loadSeasonal() },
                onOpenDetail = onOpenDetail,
            )

            BrowseMode.TOP -> TopTabContent(
                uiState = uiState,
                apiClient = apiClient,
                onSelectYear = { vm.selectTopYear(it) },
                onOpenOlderYears = { showTopOlderYearPicker = true },
                onSelectSeason = { vm.selectTopSeason(it) },
                onSelectFormat = { vm.selectTopFormat(it) },
                onOpenGenrePicker = { showTopGenrePicker = true },
                onClearFilters = { vm.clearTopFilters() },
                onRetry = { vm.loadTop() },
                onOpenDetail = onOpenDetail,
            )
        }
    }

    if (showSeasonalFilterSheet) {
        SeasonalFilterSheet(
            initialFilter = uiState.seasonalFilter,
            allItems = uiState.seasonalRawItems,
            hueOptions = uiState.seasonalHueOptions,
            onApply = { next ->
                vm.updateSeasonalFilter(next)
                showSeasonalFilterSheet = false
            },
            onDismiss = { showSeasonalFilterSheet = false },
        )
    }

    if (showSeasonYearPicker) {
        SeasonYearPickerSheet(
            currentSeason = uiState.season,
            currentYear = uiState.year,
            onSelect = { season, year ->
                vm.changeSeason(season, year)
                showSeasonYearPicker = false
            },
            onDismiss = { showSeasonYearPicker = false },
        )
    }

    if (showTopOlderYearPicker) {
        TopOlderYearSheet(
            years = uiState.topYears.drop(SeasonalCatalogConstants.RECENT_TOP_YEAR_COUNT),
            selectedYear = uiState.topYear,
            onSelectYear = { year ->
                vm.selectTopYear(year)
                showTopOlderYearPicker = false
            },
            onDismiss = { showTopOlderYearPicker = false },
        )
    }

    if (showTopGenrePicker) {
        TopGenrePickerSheet(
            selectedGenreApi = uiState.topGenre,
            onSelectGenre = { api ->
                vm.selectTopGenre(api)
                showTopGenrePicker = false
            },
            onDismiss = { showTopGenrePicker = false },
        )
    }
}

@Composable
private fun UnifiedExploreTopBar(
    selectedMode: BrowseMode,
    seasonalViewMode: SeasonalViewMode,
    topViewMode: TopViewMode,
    onSelectMode: (BrowseMode) -> Unit,
    onToggleSeasonalView: () -> Unit,
    onToggleTopView: () -> Unit,
    onOpenSearch: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            horizontalArrangement = Arrangement.spacedBy(18.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            BrowseMode.entries.forEach { mode ->
                val selected = mode == selectedMode
                Column(
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .clickable(role = Role.Tab) { onSelectMode(mode) }
                        .padding(horizontal = 4.dp, vertical = 6.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.Center,
                ) {
                    Text(
                        text = mode.label,
                        style = NagareTextStyles.h2.copy(
                            fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium,
                        ),
                        color = if (selected) NagareColor.text else NagareColor.textSecondary,
                        maxLines = 1,
                    )
                    Spacer(Modifier.height(4.dp))
                    Box(
                        modifier = Modifier
                            .width(22.dp)
                            .height(3.dp)
                            .clip(RoundedCornerShape(NagareRadius.full))
                            .background(if (selected) NagareColor.accent else Color.Transparent),
                    )
                }
            }
        }

        Row(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            when (selectedMode) {
                BrowseMode.SEASONAL -> {
                    val isGrid = seasonalViewMode == SeasonalViewMode.GRID
                    NagareCircleIconButton(
                        icon = if (isGrid) Icons.AutoMirrored.Rounded.FormatListBulleted else Icons.Rounded.GridView,
                        contentDescription = if (isGrid) "切换为列表视图" else "切换为封面网格",
                        onClick = onToggleSeasonalView,
                    )
                }

                BrowseMode.TOP -> {
                    val isList = topViewMode == TopViewMode.LIST
                    NagareCircleIconButton(
                        icon = if (isList) Icons.Rounded.GridView else Icons.AutoMirrored.Rounded.FormatListBulleted,
                        contentDescription = if (isList) "切换为封面网格" else "切换为名次列表",
                        onClick = onToggleTopView,
                    )
                }

                BrowseMode.SCHEDULE -> Unit
            }

            NagareCircleIconButton(
                icon = Icons.Rounded.Search,
                contentDescription = "搜索番剧或资源",
                onClick = onOpenSearch,
            )
        }
    }
}

// ---------- 03 Schedule ----------

@Composable
private fun ScheduleTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
    reducedMotion: Boolean,
    onSelectDay: (Int) -> Unit,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    when {
        uiState.loading -> {
            Column(
                modifier = Modifier.padding(NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                NagareShimmerBox(
                    modifier = Modifier.fillMaxWidth().height(68.dp),
                    reducedMotion = reducedMotion,
                )
                repeat(5) {
                    NagareShimmerBox(
                        modifier = Modifier.fillMaxWidth().height(76.dp),
                        reducedMotion = reducedMotion,
                    )
                }
            }
        }

        uiState.error != null && uiState.days.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = uiState.error.orEmpty(), onRetry = onRetry)
            }
        }

        else -> {
            val dayStripState = rememberLazyListState()
            LaunchedEffect(uiState.days.size) {
                if (uiState.days.isNotEmpty() && uiState.selectedDayIndex == 0) {
                    dayStripState.animateScrollToItem(0)
                }
            }

            // 7-day horizontal pill strip (68dp height)
            LazyRow(
                state = dayStripState,
                contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 8.dp),
                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            ) {
                itemsIndexed(uiState.days, key = { _, b -> b.date.toString() }) { idx, bucket ->
                    val selected = idx == uiState.selectedDayIndex
                    Surface(
                        modifier = Modifier
                            .width(68.dp)
                            .height(68.dp)
                            .clip(RoundedCornerShape(NagareRadius.md))
                            .clickable(role = Role.Tab) { onSelectDay(idx) }
                            .semantics {
                                contentDescription = "${bucket.dayOfWeekLabel} ${bucket.dateLabel}，${bucket.items.size} 部"
                            },
                        shape = RoundedCornerShape(NagareRadius.md),
                        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                        border = BorderStroke(
                            width = 1.dp,
                            color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                        ),
                    ) {
                        Column(
                            modifier = Modifier.fillMaxSize().padding(vertical = 6.dp),
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.SpaceEvenly,
                        ) {
                            Text(
                                text = bucket.dayOfWeekLabel,
                                style = NagareTextStyles.micro,
                                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                                maxLines = 1,
                            )
                            Text(
                                text = bucket.dateLabel,
                                style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.Bold),
                                color = NagareColor.text,
                                maxLines = 1,
                            )
                            Text(
                                text = "${bucket.items.size} 部",
                                style = NagareTextStyles.micro,
                                color = if (selected) {
                                    NagareColor.text.copy(alpha = 0.88f)
                                } else {
                                    NagareColor.textSecondary
                                },
                                maxLines = 1,
                            )
                        }
                    }
                }
            }

            val selectedBucket = uiState.days.getOrNull(uiState.selectedDayIndex)
            val items = selectedBucket?.items.orEmpty()
            if (items.isEmpty()) {
                Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    NagareEmptyState(
                        icon = Icons.Rounded.CalendarMonth,
                        title = "这一天暂无放送安排",
                        description = "切换其他日期查看近七日新番更新。",
                    )
                }
            } else {
                val nowIndex = if (selectedBucket?.isToday == true) {
                    ScheduleViewModel.computeNowSplitIndex(items, uiState.nowMs)
                } else {
                    -1
                }

                LazyColumn(
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(top = 4.dp, bottom = NagareSpacing.xl),
                ) {
                    itemsIndexed(
                        items = items,
                        key = { _, it -> "${it.scheduleId ?: 0}:${it.anilistId}:${it.episode}:${it.airingAt}" },
                    ) { index, item ->
                        if (selectedBucket?.isToday == true && index == nowIndex) {
                            NowTimelineDivider(
                                nowMs = uiState.nowMs,
                                reducedMotion = reducedMotion,
                            )
                        }

                        ScheduleTimelineRow(
                            item = item,
                            listEntry = uiState.listsById[item.anilistId],
                            nowMs = uiState.nowMs,
                            coverUrl = item.cover?.let { apiClient.artUrl(it) },
                            onClick = { onOpenDetail(item.anilistId) },
                        )

                        val nextIsNow = selectedBucket?.isToday == true && index + 1 == nowIndex
                        if (index < items.lastIndex && !nextIsNow) {
                            HorizontalDivider(
                                color = NagareColor.hairline,
                                thickness = 1.dp,
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                            )
                        }
                    }

                    if (selectedBucket?.isToday == true && nowIndex == items.size) {
                        item(key = "now_divider_tail") {
                            NowTimelineDivider(
                                nowMs = uiState.nowMs,
                                reducedMotion = reducedMotion,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun NowTimelineDivider(
    nowMs: Long,
    reducedMotion: Boolean,
) {
    val pulseAlpha = if (reducedMotion) {
        0.4f
    } else {
        val transition = rememberInfiniteTransition(label = "nowPulse")
        val value by transition.animateFloat(
            initialValue = 0.2f,
            targetValue = 0.65f,
            animationSpec = infiniteRepeatable(
                animation = tween(durationMillis = 1200),
                repeatMode = RepeatMode.Reverse,
            ),
            label = "nowPulseAlpha",
        )
        value
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Box(
            modifier = Modifier.size(14.dp),
            contentAlignment = Alignment.Center,
        ) {
            Box(
                modifier = Modifier
                    .size(14.dp)
                    .clip(CircleShape)
                    .background(NagareColor.accent.copy(alpha = pulseAlpha)),
            )
            Box(
                modifier = Modifier
                    .size(7.dp)
                    .clip(CircleShape)
                    .background(NagareColor.accent),
            )
        }
        Text(
            text = "现在 · ${ScheduleViewModel.formatTimeHm(nowMs)}",
            style = NagareTextStyles.monoCaption.copy(fontWeight = FontWeight.SemiBold),
            color = NagareColor.accent,
        )
        HorizontalDivider(
            modifier = Modifier.weight(1f),
            color = NagareColor.accent.copy(alpha = 0.55f),
            thickness = 1.dp,
        )
    }
}

@Composable
private fun ScheduleTimelineRow(
    item: ScheduleAiringItem,
    listEntry: ListEntry?,
    nowMs: Long,
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val palette = Formatters.resolvePosterTone(item.posterTones, item.hue)
    val isAired = item.airingAt > 0L && item.airingAt * 1000L <= nowMs
    val countdown = ScheduleViewModel.formatAiringCountdown(item.airingAt, nowMs)

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 76.dp)
            .clickable(onClick = onClick)
            .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
        horizontalArrangement = Arrangement.spacedBy(12.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = Formatters.formatAiringTime(item.airingAt),
            style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
            color = if (isAired) NagareColor.textSecondary else palette.tone,
            modifier = Modifier.width(46.dp),
        )

        Box(
            modifier = Modifier
                .width(48.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(palette.toneFill)
                .border(1.dp, CoverHairlineBorder, RoundedCornerShape(NagareRadius.sm)),
            contentAlignment = Alignment.Center,
        ) {
            if (!coverUrl.isNullOrBlank()) {
                AsyncImage(
                    model = coverUrl,
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.fillMaxSize(),
                )
            } else {
                Icon(
                    imageVector = Icons.Rounded.Movie,
                    contentDescription = null,
                    tint = NagareColor.textSecondary,
                    modifier = Modifier.size(18.dp),
                )
            }
        }

        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = item.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )

            Row(
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = if (item.episodes != null && item.episodes > 0) {
                        "第 ${item.episode} / ${item.episodes} 集"
                    } else {
                        "第 ${item.episode} 集"
                    },
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                )
                Formatters.formatScore(null, item.score)?.let { sc ->
                    Text(
                        text = "★ $sc",
                        style = NagareTextStyles.monoCaption,
                        color = palette.toneQuiet,
                    )
                }
            }

            if (listEntry != null || item.inLibrary) {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (listEntry != null) {
                        val badgeLabel = if (listEntry.currentEpisode > 0) {
                            "看到第 ${listEntry.currentEpisode} 集"
                        } else {
                            Formatters.formatWatchlistStatus(listEntry.status)
                        }
                        NagareStatusBadge(text = badgeLabel, tone = BadgeTone.SUCCESS, mono = true)
                    }
                    if (item.inLibrary) {
                        NagareStatusBadge(text = "已在库", tone = BadgeTone.TEAL)
                    }
                }
            }
        }

        if (countdown.isNotBlank()) {
            Text(
                text = countdown,
                style = NagareTextStyles.monoCaption,
                color = if (isAired) NagareColor.textSecondary else NagareColor.accent,
                maxLines = 1,
            )
        }
    }
}

// ---------- 04 Seasonal ----------

@Composable
private fun SeasonalTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
    onStepSeason: (Int) -> Unit,
    onOpenSeasonPicker: () -> Unit,
    onOpenFilterSheet: () -> Unit,
    onUpdateFilter: (SeasonalFilterState) -> Unit,
    onClearFilters: () -> Unit,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    val filter = uiState.seasonalFilter

    // Season switcher row: ‹ 2026 秋季 › + total count
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            NagareCircleIconButton(
                icon = Icons.AutoMirrored.Rounded.KeyboardArrowLeft,
                contentDescription = "上一季",
                onClick = { onStepSeason(-1) },
            )
            Surface(
                modifier = Modifier
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .clickable(role = Role.Button, onClick = onOpenSeasonPicker),
                shape = RoundedCornerShape(NagareRadius.full),
                color = NagareColor.bgCard,
                border = BorderStroke(1.dp, NagareColor.separatorOpaque),
            ) {
                Row(
                    modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        text = "${uiState.year} ${SeasonalCatalogConstants.seasonLabel(uiState.season)}季",
                        style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                    )
                    Icon(
                        imageVector = Icons.Rounded.ExpandMore,
                        contentDescription = "选择年份与季度",
                        tint = NagareColor.textSecondary,
                        modifier = Modifier.size(16.dp),
                    )
                }
            }
            NagareCircleIconButton(
                icon = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
                contentDescription = "下一季",
                onClick = { onStepSeason(1) },
            )
        }

        Text(
            text = if (filter.hasActiveFilters) {
                "${uiState.seasonalItems.size} / ${uiState.seasonalRawItems.size} 部"
            } else {
                "共 ${uiState.seasonalItems.size} 部"
            },
            style = NagareTextStyles.monoCaption,
            color = NagareColor.textSecondary,
        )
    }

    // Active filter capsules row + funnel button with badge
    SeasonalFilterBar(
        filter = filter,
        onOpenFilterSheet = onOpenFilterSheet,
        onUpdateFilter = onUpdateFilter,
        onClearFilters = onClearFilters,
    )

    when {
        uiState.loadingSeasonal && uiState.seasonalRawItems.isEmpty() -> {
            Column(
                modifier = Modifier.padding(NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                repeat(2) {
                    Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                        NagareShimmerBox(modifier = Modifier.weight(1f).aspectRatio(3f / 4f))
                        NagareShimmerBox(modifier = Modifier.weight(1f).aspectRatio(3f / 4f))
                    }
                }
            }
        }

        uiState.seasonalError != null && uiState.seasonalRawItems.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = uiState.seasonalError.orEmpty(), onRetry = onRetry)
            }
        }

        uiState.seasonalRawItems.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareEmptyState(
                    icon = Icons.Rounded.CalendarMonth,
                    title = "这一季暂无作品",
                    description = "切换年份或季度查看其他新番目录。",
                )
            }
        }

        uiState.seasonalItems.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareEmptyState(
                    icon = Icons.Rounded.Tune,
                    title = "没有符合筛选的作品",
                    description = "放宽类型、形式、色调或状态的条件再看看。",
                    primaryLabel = "清空筛选",
                    onPrimaryClick = onClearFilters,
                    secondaryLabel = "调整条件",
                    onSecondaryClick = onOpenFilterSheet,
                )
            }
        }

        uiState.seasonalViewMode == SeasonalViewMode.GRID -> {
            AnimeTwoColumnGrid(
                items = uiState.seasonalItems,
                showRank = false,
                nowMs = uiState.nowMs,
                apiClient = apiClient,
                onOpenDetail = onOpenDetail,
            )
        }

        else -> {
            SeasonalCompactList(
                items = uiState.seasonalItems,
                nowMs = uiState.nowMs,
                apiClient = apiClient,
                onOpenDetail = onOpenDetail,
            )
        }
    }
}

@Composable
private fun SeasonalFilterBar(
    filter: SeasonalFilterState,
    onOpenFilterSheet: () -> Unit,
    onUpdateFilter: (SeasonalFilterState) -> Unit,
    onClearFilters: () -> Unit,
) {
    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        // Funnel trigger button with active filter count badge
        item(key = "funnel") {
            val activeCount = filter.activeFilterCount
            Surface(
                modifier = Modifier
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .clickable(role = Role.Button, onClick = onOpenFilterSheet),
                shape = RoundedCornerShape(NagareRadius.full),
                color = if (activeCount > 0) NagareColor.accentDim else NagareColor.bgFill,
                border = BorderStroke(
                    width = 1.dp,
                    color = if (activeCount > 0) NagareColor.accent.copy(alpha = 0.6f) else Color.Transparent,
                ),
            ) {
                Row(
                    modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Tune,
                        contentDescription = null,
                        tint = if (activeCount > 0) NagareColor.accent else NagareColor.text,
                        modifier = Modifier.size(16.dp),
                    )
                    Text(
                        text = "筛选",
                        style = NagareTextStyles.caption.copy(fontWeight = FontWeight.SemiBold),
                        color = if (activeCount > 0) NagareColor.accent else NagareColor.text,
                    )
                    if (activeCount > 0) {
                        Box(
                            modifier = Modifier
                                .defaultMinSize(minWidth = 18.dp, minHeight = 18.dp)
                                .clip(CircleShape)
                                .background(NagareColor.accentFill)
                                .padding(horizontal = 5.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "$activeCount",
                                style = NagareTextStyles.micro.copy(fontWeight = FontWeight.Bold),
                                color = NagareColor.text,
                            )
                        }
                    }
                }
            }
        }

        // Sort indicator pill
        item(key = "sort") {
            CapsuleChip(
                text = filter.sort.label,
                selected = filter.sort != SeasonalSortKey.SCORE,
                onClick = onOpenFilterSheet,
            )
        }

        if (filter.query.isNotBlank()) {
            item(key = "query") {
                RemovableFilterChip(
                    text = "搜索：${filter.query.trim()}",
                    onRemove = { onUpdateFilter(filter.copy(query = "")) },
                )
            }
        }

        filter.hue?.let { family ->
            item(key = "hue_${family.key}") {
                val dotColor = remember(family) {
                    HueTone.oklchToColor(l = 0.72, c = 0.13, hDeg = family.representativeHue)
                }
                RemovableFilterChip(
                    text = family.label,
                    leadingDotColor = dotColor,
                    onRemove = { onUpdateFilter(filter.copy(hue = null)) },
                )
            }
        }

        filter.format?.let { format ->
            item(key = "format_$format") {
                RemovableFilterChip(
                    text = SeasonalCatalogConstants.formatLabel(format),
                    onRemove = { onUpdateFilter(filter.copy(format = null)) },
                )
            }
        }

        filter.status?.let { status ->
            item(key = "status_$status") {
                RemovableFilterChip(
                    text = SeasonalCatalogConstants.statusLabel(status),
                    onRemove = { onUpdateFilter(filter.copy(status = null)) },
                )
            }
        }

        filter.source?.let { source ->
            item(key = "source_$source") {
                RemovableFilterChip(
                    text = SeasonalCatalogConstants.sourceLabel(source),
                    onRemove = { onUpdateFilter(filter.copy(source = null)) },
                )
            }
        }

        filter.weekday?.let { dow ->
            item(key = "wd_${dow.value}") {
                RemovableFilterChip(
                    text = "${SeasonalCatalogConstants.weekdayLabel(dow)}播出",
                    onRemove = { onUpdateFilter(filter.copy(weekday = null)) },
                )
            }
        }

        items(filter.genres.toList(), key = { "genre_$it" }) { genreLabel ->
            RemovableFilterChip(
                text = genreLabel,
                onRemove = { onUpdateFilter(filter.copy(genres = filter.genres - genreLabel)) },
            )
        }

        if (filter.hasActiveFilters) {
            item(key = "clear_all") {
                CapsuleChip(
                    text = "清除全部",
                    selected = false,
                    onClick = onClearFilters,
                )
            }
        }
    }
}

@Composable
private fun SeasonalCompactList(
    items: List<AnimeDetailResponse>,
    nowMs: Long,
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
) {
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(top = 4.dp, bottom = NagareSpacing.xl),
    ) {
        itemsIndexed(items, key = { _, item -> item.anilistId }) { idx, item ->
            val palette = Formatters.resolvePosterTone(item.posterTones, item.hue)
            val coverUrl = item.cover?.let { apiClient.artUrl(it) }
            val scoreText = Formatters.formatScore(item.bangumiScore, item.score)
            val statusLabel = SeasonalCatalogConstants.statusLabel(item.status)
            val statusTone = when (item.status) {
                "RELEASING" -> BadgeTone.WARNING
                "FINISHED" -> BadgeTone.SUCCESS
                else -> BadgeTone.NEUTRAL
            }
            val metaParts = buildList {
                item.format?.let { add(SeasonalCatalogConstants.formatLabel(it)) }
                item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
                item.nextAiring?.takeIf { it.at * 1000L > nowMs }?.let {
                    add("第 ${it.episode} 集 · ${ScheduleViewModel.formatAiringCountdown(it.at, nowMs)}")
                }
            }.joinToString(" · ")

            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable { onOpenDetail(item.anilistId) }
                    .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(12.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(
                    modifier = Modifier
                        .width(56.dp)
                        .aspectRatio(3f / 4f)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(palette.toneFill)
                        .border(1.dp, CoverHairlineBorder, RoundedCornerShape(NagareRadius.sm)),
                    contentAlignment = Alignment.Center,
                ) {
                    if (!coverUrl.isNullOrBlank()) {
                        AsyncImage(
                            model = coverUrl,
                            contentDescription = null,
                            contentScale = ContentScale.Crop,
                            modifier = Modifier.fillMaxSize(),
                        )
                    } else {
                        Icon(
                            imageVector = Icons.Rounded.Movie,
                            contentDescription = null,
                            tint = NagareColor.textSecondary,
                            modifier = Modifier.size(20.dp),
                        )
                    }
                }

                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        text = item.title,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )

                    if (metaParts.isNotBlank()) {
                        Text(
                            text = metaParts,
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.textSecondary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    Row(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        if (statusLabel.isNotBlank()) {
                            NagareStatusBadge(text = statusLabel, tone = statusTone)
                        }
                        item.genres.take(2).forEach { g ->
                            NagareStatusBadge(
                                text = SeasonalCatalogConstants.genreToLabel(g),
                                tone = BadgeTone.NEUTRAL,
                            )
                        }
                    }
                }

                if (scoreText != null) {
                    Text(
                        text = "★ $scoreText",
                        style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                        color = palette.tone,
                    )
                }
            }

            if (idx < items.lastIndex) {
                HorizontalDivider(
                    color = NagareColor.hairline,
                    thickness = 1.dp,
                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                )
            }
        }
    }
}

// ---------- 05 Top 100 Charts ----------

@Composable
private fun TopTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
    onSelectYear: (Int?) -> Unit,
    onOpenOlderYears: () -> Unit,
    onSelectSeason: (String?) -> Unit,
    onSelectFormat: (String?) -> Unit,
    onOpenGenrePicker: () -> Unit,
    onClearFilters: () -> Unit,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    val allYears = uiState.topYears.map { it.year }
    val recentYears = allYears.take(SeasonalCatalogConstants.RECENT_TOP_YEAR_COUNT)
    val olderYears = allYears.drop(SeasonalCatalogConstants.RECENT_TOP_YEAR_COUNT)
    val isOlderSelected = uiState.topYear != null && uiState.topYear !in recentYears
    val hasOlder = olderYears.isNotEmpty() || isOlderSelected
    val selectedGenreLabel = uiState.topGenre?.let { SeasonalCatalogConstants.genreToLabel(it) }
    val heading = uiState.topYear?.let { "$it 年度 Top 100" } ?: "全站 Top 100"

    // Title + count row
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Text(
            text = heading,
            style = NagareTextStyles.h3.copy(fontWeight = FontWeight.Bold),
            color = NagareColor.text,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (!uiState.loadingTop || uiState.topItems.isNotEmpty()) {
            Text(
                text = "共 ${uiState.topItems.size} 部",
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
            )
        }
    }

    // Horizontal year strip: 全站总榜 + recent 10 years + 更早 ▾
    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        item(key = "all_time") {
            CapsuleChip(
                text = "全站总榜",
                selected = uiState.topYear == null,
                onClick = { onSelectYear(null) },
            )
        }
        items(recentYears, key = { "year_$it" }) { year ->
            CapsuleChip(
                text = "$year",
                selected = uiState.topYear == year,
                mono = true,
                onClick = { onSelectYear(year) },
            )
        }
        if (hasOlder) {
            item(key = "older_years") {
                CapsuleChip(
                    text = if (isOlderSelected) "${uiState.topYear} ▾" else "更早 ▾",
                    selected = isOlderSelected,
                    mono = isOlderSelected,
                    onClick = onOpenOlderYears,
                )
            }
        }
    }

    // Secondary horizontal filter strip: Season (when year selected) + Format + Genre ▾
    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 4.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (uiState.topYear != null) {
            item(key = "season_all") {
                CapsuleChip(
                    text = "全年",
                    selected = uiState.topSeason == null,
                    onClick = { onSelectSeason(null) },
                )
            }
            items(SeasonalCatalogConstants.SEASONS, key = { "top_season_${it.first}" }) { (code, label) ->
                CapsuleChip(
                    text = label,
                    selected = uiState.topSeason == code,
                    onClick = { onSelectSeason(code) },
                )
            }
            item(key = "sep_season") {
                Box(
                    modifier = Modifier
                        .width(1.dp)
                        .height(20.dp)
                        .background(NagareColor.separator),
                )
            }
        }

        item(key = "format_all") {
            CapsuleChip(
                text = "全部形式",
                selected = uiState.topFormat == null,
                onClick = { onSelectFormat(null) },
            )
        }
        items(SeasonalCatalogConstants.TOP_FORMATS, key = { "top_format_${it.first}" }) { (code, label) ->
            CapsuleChip(
                text = label,
                selected = uiState.topFormat == code,
                onClick = { onSelectFormat(code) },
            )
        }

        item(key = "sep_genre") {
            Box(
                modifier = Modifier
                    .width(1.dp)
                    .height(20.dp)
                    .background(NagareColor.separator),
            )
        }

        item(key = "top_genre") {
            CapsuleChip(
                text = if (selectedGenreLabel != null) "$selectedGenreLabel ▾" else "类型 ▾",
                selected = selectedGenreLabel != null,
                onClick = onOpenGenrePicker,
            )
        }
    }

    when {
        uiState.loadingTop && uiState.topItems.isEmpty() -> {
            Column(
                modifier = Modifier.padding(NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                repeat(5) {
                    NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(84.dp))
                }
            }
        }

        uiState.topError != null && uiState.topItems.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = uiState.topError.orEmpty(), onRetry = onRetry)
            }
        }

        uiState.topItems.isEmpty() -> {
            val hasFilters = uiState.topFormat != null || uiState.topSeason != null || uiState.topGenre != null
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareEmptyState(
                    icon = Icons.Rounded.CalendarMonth,
                    title = "当前条件下暂无上榜作品",
                    description = "换一个年份或放宽筛选条件再看看。",
                    primaryLabel = if (hasFilters) "清除筛选" else null,
                    onPrimaryClick = if (hasFilters) onClearFilters else null,
                )
            }
        }

        uiState.topViewMode == TopViewMode.GRID -> {
            AnimeTwoColumnGrid(
                items = uiState.topItems,
                showRank = true,
                nowMs = uiState.nowMs,
                apiClient = apiClient,
                onOpenDetail = onOpenDetail,
            )
        }

        else -> {
            TopRankedList(
                items = uiState.topItems,
                listsById = uiState.listsById,
                apiClient = apiClient,
                onOpenDetail = onOpenDetail,
            )
        }
    }
}

@Composable
private fun TopRankedList(
    items: List<AnimeDetailResponse>,
    listsById: Map<Int, ListEntry>,
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
) {
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(top = 4.dp, bottom = NagareSpacing.xl),
    ) {
        itemsIndexed(items, key = { idx, item -> "${item.anilistId}_$idx" }) { idx, item ->
            val rank = item.rank?.takeIf { it > 0 } ?: (idx + 1)
            val palette = Formatters.resolvePosterTone(item.posterTones, item.hue)
            val coverUrl = item.cover?.let { apiClient.artUrl(it) }
            val scoreText = Formatters.formatScore(item.bangumiScore, item.score)
            val listEntry = listsById[item.anilistId]

            val rankColor = when (rank) {
                1 -> RankGold
                2 -> NagareColor.teal
                3 -> NagareColor.warning
                else -> NagareColor.textSecondary
            }

            val metaParts = buildList {
                item.format?.let { add(SeasonalCatalogConstants.formatLabel(it)) }
                item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
                item.year?.let { add("$it") }
            }.joinToString(" · ")

            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable { onOpenDetail(item.anilistId) }
                    .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = "#$rank",
                    style = NagareTextStyles.monoLabel.copy(
                        fontSize = if (rank <= 3) 18.sp else 15.sp,
                        fontWeight = FontWeight.Bold,
                    ),
                    color = rankColor,
                    modifier = Modifier.width(42.dp),
                )

                Box(
                    modifier = Modifier
                        .width(54.dp)
                        .aspectRatio(3f / 4f)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(palette.toneFill)
                        .border(1.dp, CoverHairlineBorder, RoundedCornerShape(NagareRadius.sm)),
                    contentAlignment = Alignment.Center,
                ) {
                    if (!coverUrl.isNullOrBlank()) {
                        AsyncImage(
                            model = coverUrl,
                            contentDescription = null,
                            contentScale = ContentScale.Crop,
                            modifier = Modifier.fillMaxSize(),
                        )
                    } else {
                        Icon(
                            imageVector = Icons.Rounded.Movie,
                            contentDescription = null,
                            tint = NagareColor.textSecondary,
                            modifier = Modifier.size(18.dp),
                        )
                    }
                }

                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(3.dp),
                ) {
                    Text(
                        text = item.title,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    item.titleRomaji?.takeIf { it.isNotBlank() }?.let { romaji ->
                        Text(
                            text = romaji.uppercase(Locale.US),
                            style = NagareTextStyles.romaji,
                            color = NagareColor.textSecondary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (item.genres.isNotEmpty()) {
                        Row(horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                            item.genres.take(2).forEach { g ->
                                NagareStatusBadge(
                                    text = SeasonalCatalogConstants.genreToLabel(g),
                                    tone = BadgeTone.NEUTRAL,
                                )
                            }
                        }
                    }
                    if (metaParts.isNotBlank()) {
                        Text(
                            text = metaParts,
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.textSecondary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }

                Column(
                    horizontalAlignment = Alignment.End,
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (scoreText != null) {
                        Text(
                            text = "★ $scoreText",
                            style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.Bold),
                            color = palette.tone,
                        )
                    }
                    if (listEntry != null) {
                        val badgeLabel = if (listEntry.currentEpisode > 0) {
                            "看到第 ${listEntry.currentEpisode} 集"
                        } else {
                            Formatters.formatWatchlistStatus(listEntry.status)
                        }
                        NagareStatusBadge(
                            text = badgeLabel,
                            tone = BadgeTone.SUCCESS,
                            mono = true,
                        )
                    }
                }
            }

            if (idx < items.lastIndex) {
                HorizontalDivider(
                    color = NagareColor.hairline,
                    thickness = 1.dp,
                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                )
            }
        }
    }
}

// ---------- Shared Grid & Capsules & Picker Sheets ----------

@Composable
private fun AnimeTwoColumnGrid(
    items: List<AnimeDetailResponse>,
    showRank: Boolean,
    nowMs: Long,
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
) {
    val rows = items.chunked(2)
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(
            start = NagareSpacing.md,
            end = NagareSpacing.md,
            top = 6.dp,
            bottom = NagareSpacing.xl,
        ),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        items(rows.size, key = { idx -> "grid_$idx" }) { rowIdx ->
            val pair = rows[rowIdx]
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                pair.forEachIndexed { colIdx, item ->
                    val palette = Formatters.resolvePosterTone(item.posterTones, item.hue)
                    val sub = buildList {
                        item.format?.let { add(SeasonalCatalogConstants.formatLabel(it)) }
                        item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
                        if (showRank) {
                            item.year?.let { add("$it") }
                        } else {
                            item.nextAiring?.takeIf { it.at * 1000L > nowMs }?.let {
                                add(ScheduleViewModel.formatAiringCountdown(it.at, nowMs))
                            }
                        }
                    }.joinToString(" · ")
                    NagarePosterCard(
                        title = item.title,
                        coverUrl = item.cover?.let { apiClient.artUrl(it) },
                        subtitle = sub.ifBlank { null },
                        scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                        rank = if (showRank) (item.rank?.takeIf { it > 0 } ?: (rowIdx * 2 + colIdx + 1)) else null,
                        accentColor = palette.tone,
                        coverBackground = palette.toneFill,
                        onClick = { onOpenDetail(item.anilistId) },
                        modifier = Modifier.weight(1f),
                    )
                }
                if (pair.size == 1) {
                    Spacer(Modifier.weight(1f))
                }
            }
        }
    }
}

@Composable
private fun CapsuleChip(
    text: String,
    selected: Boolean,
    onClick: () -> Unit,
    mono: Boolean = false,
) {
    Surface(
        modifier = Modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(RoundedCornerShape(NagareRadius.full))
            .clickable(role = Role.Button, onClick = onClick),
        shape = RoundedCornerShape(NagareRadius.full),
        color = if (selected) NagareColor.accentFill else NagareColor.bgFill,
        border = BorderStroke(
            width = 1.dp,
            color = if (selected) NagareColor.accent else Color.Transparent,
        ),
    ) {
        Box(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = text,
                style = (if (mono) NagareTextStyles.monoCaption else NagareTextStyles.caption).copy(
                    fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal,
                ),
                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun RemovableFilterChip(
    text: String,
    onRemove: () -> Unit,
    leadingDotColor: Color? = null,
) {
    Surface(
        modifier = Modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(RoundedCornerShape(NagareRadius.full))
            .clickable(role = Role.Button, onClick = onRemove),
        shape = RoundedCornerShape(NagareRadius.full),
        color = NagareColor.accentDim,
        border = BorderStroke(1.dp, NagareColor.accent.copy(alpha = 0.55f)),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            if (leadingDotColor != null) {
                Box(
                    modifier = Modifier
                        .size(10.dp)
                        .clip(CircleShape)
                        .background(leadingDotColor),
                )
            }
            Text(
                text = text,
                style = NagareTextStyles.caption.copy(fontWeight = FontWeight.Medium),
                color = NagareColor.accent,
                maxLines = 1,
            )
            Icon(
                imageVector = Icons.Rounded.Close,
                contentDescription = "移除 $text",
                tint = NagareColor.accent,
                modifier = Modifier.size(14.dp),
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun SeasonYearPickerSheet(
    currentSeason: String,
    currentYear: Int,
    onSelect: (season: String, year: Int) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var pickedSeason by remember(currentSeason) { mutableStateOf(currentSeason) }
    val maxYear = remember { LocalDate.now().year + 1 }
    val years = remember(maxYear) {
        (maxYear downTo SeasonalCatalogConstants.MIN_SEASONAL_YEAR).toList()
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = { BottomSheetDefaults.DragHandle(color = NagareColor.separator) },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Text(
                text = "选择年份与季度",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                SeasonalCatalogConstants.SEASONS.forEach { (code, label) ->
                    val selected = pickedSeason.equals(code, ignoreCase = true)
                    Surface(
                        modifier = Modifier
                            .weight(1f)
                            .defaultMinSize(minHeight = NagareLayout.touchMin)
                            .clip(RoundedCornerShape(NagareRadius.full))
                            .clickable(role = Role.Button) { pickedSeason = code },
                        shape = RoundedCornerShape(NagareRadius.full),
                        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                        border = BorderStroke(
                            1.dp,
                            if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                        ),
                    ) {
                        Box(contentAlignment = Alignment.Center) {
                            Text(
                                text = "${label}季",
                                style = NagareTextStyles.label,
                                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                            )
                        }
                    }
                }
            }

            HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)

            FlowRow(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 320.dp)
                    .verticalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                years.forEach { year ->
                    val selected = year == currentYear
                    Surface(
                        modifier = Modifier
                            .defaultMinSize(minWidth = 76.dp, minHeight = NagareLayout.touchMin)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .clickable(role = Role.Button) { onSelect(pickedSeason, year) },
                        shape = RoundedCornerShape(NagareRadius.sm),
                        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                        border = BorderStroke(
                            1.dp,
                            if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                        ),
                    ) {
                        Box(
                            modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "$year",
                                style = NagareTextStyles.monoLabel,
                                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                            )
                        }
                    }
                }
            }
            Spacer(Modifier.height(8.dp))
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun TopOlderYearSheet(
    years: List<TopYearCount>,
    selectedYear: Int?,
    onSelectYear: (Int) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = { BottomSheetDefaults.DragHandle(color = NagareColor.separator) },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = "选择更早年份",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            FlowRow(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 360.dp)
                    .verticalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                years.forEach { entry ->
                    val selected = entry.year == selectedYear
                    Surface(
                        modifier = Modifier
                            .defaultMinSize(minWidth = 82.dp, minHeight = NagareLayout.touchMin)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .clickable(role = Role.Button) { onSelectYear(entry.year) },
                        shape = RoundedCornerShape(NagareRadius.sm),
                        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                        border = BorderStroke(
                            1.dp,
                            if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                        ),
                    ) {
                        Box(
                            modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "${entry.year}",
                                style = NagareTextStyles.monoLabel,
                                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                            )
                        }
                    }
                }
            }
            Spacer(Modifier.height(8.dp))
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun TopGenrePickerSheet(
    selectedGenreApi: String?,
    onSelectGenre: (String?) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = { BottomSheetDefaults.DragHandle(color = NagareColor.separator) },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = "按类型筛选",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            FlowRow(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 380.dp)
                    .verticalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                CapsuleChip(
                    text = "全部类型",
                    selected = selectedGenreApi == null,
                    onClick = { onSelectGenre(null) },
                )
                SeasonalCatalogConstants.GENRES.forEach { (label, api) ->
                    val selected = selectedGenreApi.equals(api, ignoreCase = true)
                    CapsuleChip(
                        text = label,
                        selected = selected,
                        onClick = { onSelectGenre(api) },
                    )
                }
            }
            Spacer(Modifier.height(8.dp))
        }
    }
}
