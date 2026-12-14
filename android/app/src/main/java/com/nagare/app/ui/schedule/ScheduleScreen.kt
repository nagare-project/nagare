package com.nagare.app.ui.schedule

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowLeft
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.CalendarMonth
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.ScheduleAiringItem
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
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

private val SeasonChoices = listOf(
    "WINTER" to "冬",
    "SPRING" to "春",
    "SUMMER" to "夏",
    "FALL" to "秋",
)

private val FormatChoices = listOf(
    null to "全部",
    "TV" to "TV",
    "MOVIE" to "剧场版",
    "OVA" to "OVA",
)

@Composable
fun ScheduleScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    modifier: Modifier = Modifier,
) {
    val vm: ScheduleViewModel = viewModel(factory = ScheduleViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()

    Column(
        modifier = modifier
            .fillMaxSize()
            .background(NagareColor.bg)
            .statusBarsPadding(),
    ) {
        // Search bar (pill shape per DESIGN.md)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = NagareSpacing.md, vertical = 10.dp)
                .height(NagareLayout.touchMin)
                .clip(RoundedCornerShape(NagareRadius.full))
                .background(NagareColor.bgElevated)
                .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.full))
                .padding(horizontal = 14.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.Rounded.Search,
                contentDescription = null,
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(10.dp))
            Box(modifier = Modifier.weight(1f)) {
                if (uiState.searchQuery.isEmpty()) {
                    Text(
                        text = "搜索番剧（中文 / 日文 / 罗马音）",
                        style = NagareTextStyles.bodySm,
                        color = NagareColor.textTertiary,
                    )
                }
                BasicTextField(
                    value = uiState.searchQuery,
                    onValueChange = { vm.onSearchQueryChange(it) },
                    singleLine = true,
                    textStyle = NagareTextStyles.body.copy(color = NagareColor.text),
                    cursorBrush = SolidColor(NagareColor.accent),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            if (uiState.searching) {
                CircularProgressIndicator(
                    modifier = Modifier.size(16.dp),
                    strokeWidth = 2.dp,
                    color = NagareColor.accent,
                )
            } else if (uiState.searchQuery.isNotEmpty()) {
                Box(
                    modifier = Modifier
                        .size(32.dp)
                        .clip(CircleShape)
                        .clickable { vm.clearSearch() },
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Close,
                        contentDescription = "清空搜索",
                        tint = NagareColor.textSecondary,
                        modifier = Modifier.size(18.dp),
                    )
                }
            }
        }

        // If user is searching, show search results view
        if (uiState.searchQuery.isNotBlank()) {
            SearchResultsBody(
                query = uiState.searchQuery.trim(),
                searching = uiState.searching,
                error = uiState.searchError,
                results = uiState.searchResults,
                apiClient = apiClient,
                onRetry = { vm.onSearchQueryChange(uiState.searchQuery) },
                onOpenDetail = onOpenDetail,
            )
            return
        }

        // Mode toggle: 放送表 / 本季 / 排行榜
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = NagareSpacing.md, vertical = 4.dp),
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        ) {
            BrowseMode.entries.forEach { mode ->
                val selected = uiState.mode == mode
                Box(
                    modifier = Modifier
                        .weight(1f)
                        .height(NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
                        .border(
                            width = 1.dp,
                            color = if (selected) NagareColor.accent.copy(alpha = 0.5f) else Color.Transparent,
                            shape = RoundedCornerShape(NagareRadius.sm),
                        )
                        .clickable { vm.selectMode(mode) },
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = mode.label,
                        style = NagareTextStyles.label,
                        color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                    )
                }
            }
        }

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
                modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 6.dp),
            )
        }

        when (uiState.mode) {
            BrowseMode.SCHEDULE -> ScheduleTabContent(
                uiState = uiState,
                apiClient = apiClient,
                onSelectDay = { vm.selectDay(it) },
                onRetry = { vm.loadSchedule() },
                onOpenDetail = onOpenDetail,
            )

            BrowseMode.SEASONAL -> SeasonalTabContent(
                uiState = uiState,
                apiClient = apiClient,
                onChangeSeason = { s, y -> vm.changeSeason(s, y) },
                onRetry = { vm.loadSeasonal() },
                onOpenDetail = onOpenDetail,
            )

            BrowseMode.TOP -> TopTabContent(
                uiState = uiState,
                apiClient = apiClient,
                onSelectFormat = { vm.selectTopFormat(it) },
                onRetry = { vm.loadTop() },
                onOpenDetail = onOpenDetail,
            )
        }
    }
}

@Composable
private fun ScheduleTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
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
                NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(56.dp))
                repeat(4) {
                    NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(84.dp))
                }
            }
        }

        uiState.error != null && uiState.days.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = uiState.error.orEmpty(), onRetry = onRetry)
            }
        }

        else -> {
            // 7-day horizontal strip
            LazyRow(
                contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            ) {
                itemsIndexed(uiState.days, key = { _, b -> b.date.toString() }) { idx, bucket ->
                    val selected = idx == uiState.selectedDayIndex
                    Surface(
                        modifier = Modifier
                            .width(64.dp)
                            .clip(RoundedCornerShape(NagareRadius.md))
                            .clickable { onSelectDay(idx) },
                        shape = RoundedCornerShape(NagareRadius.md),
                        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                        border = BorderStroke(
                            1.dp,
                            if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                        ),
                    ) {
                        Column(
                            modifier = Modifier.padding(vertical = 8.dp),
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            Text(
                                text = bucket.dayOfWeekLabel,
                                style = NagareTextStyles.micro,
                                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                            )
                            Text(
                                text = "${bucket.dayOfMonth}",
                                style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.Bold),
                                color = NagareColor.text,
                            )
                            Text(
                                text = "${bucket.items.size} 部",
                                style = NagareTextStyles.micro,
                                color = if (selected) NagareColor.text.copy(alpha = 0.85f) else NagareColor.textSecondary,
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
                LazyColumn(
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(
                        start = NagareSpacing.md,
                        end = NagareSpacing.md,
                        top = 4.dp,
                        bottom = NagareSpacing.xl,
                    ),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    items(items, key = { "${it.scheduleId ?: 0}:${it.anilistId}:${it.episode}" }) { item ->
                        ScheduleAiringRow(
                            item = item,
                            coverUrl = item.cover?.let { apiClient.artUrl(it) },
                            onClick = { onOpenDetail(item.anilistId) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun ScheduleAiringRow(
    item: ScheduleAiringItem,
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val palette = Formatters.resolvePosterTone(item.posterTones, item.hue)
    val shape = RoundedCornerShape(NagareRadius.md)
    Surface(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .clickable(onClick = onClick),
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Row(
            modifier = Modifier.padding(10.dp),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = Formatters.formatAiringTime(item.airingAt),
                style = NagareTextStyles.monoLabel,
                color = palette.tone,
                modifier = Modifier.width(46.dp),
            )
            AsyncImage(
                model = coverUrl,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier
                    .width(50.dp)
                    .aspectRatio(3f / 4f)
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .background(palette.toneFill),
            )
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
                        text = "第 ${item.episode} 集",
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
                    if (item.inLibrary) {
                        NagareStatusBadge(text = "已在库", tone = BadgeTone.TEAL)
                    }
                }
            }
        }
    }
}

@Composable
private fun SeasonalTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
    onChangeSeason: (String, Int) -> Unit,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            NagareCircleIconButton(
                icon = Icons.AutoMirrored.Rounded.KeyboardArrowLeft,
                contentDescription = "上一年",
                onClick = { onChangeSeason(uiState.season, uiState.year - 1) },
            )
            Text(
                text = "${uiState.year}",
                style = NagareTextStyles.monoLabel,
                color = NagareColor.text,
                modifier = Modifier.padding(horizontal = 6.dp),
            )
            NagareCircleIconButton(
                icon = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
                contentDescription = "下一年",
                onClick = { onChangeSeason(uiState.season, uiState.year + 1) },
            )
        }

        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            SeasonChoices.forEach { (code, label) ->
                val selected = uiState.season.equals(code, ignoreCase = true)
                Box(
                    modifier = Modifier
                        .height(36.dp)
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(if (selected) NagareColor.accentFill else NagareColor.bgFill)
                        .clickable { onChangeSeason(code, uiState.year) }
                        .padding(horizontal = 12.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = label,
                        style = NagareTextStyles.caption,
                        color = if (selected) NagareColor.text else NagareColor.textSecondary,
                    )
                }
            }
        }
    }

    AnimeTwoColumnGrid(
        loading = uiState.loadingSeasonal,
        error = uiState.error,
        items = uiState.seasonalItems,
        showRank = false,
        apiClient = apiClient,
        onRetry = onRetry,
        onOpenDetail = onOpenDetail,
    )
}

@Composable
private fun TopTabContent(
    uiState: ScheduleUiState,
    apiClient: NagareApiClient,
    onSelectFormat: (String?) -> Unit,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = 8.dp),
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
    ) {
        items(FormatChoices, key = { it.second }) { (code, label) ->
            val selected = uiState.topFormat == code
            Box(
                modifier = Modifier
                    .height(36.dp)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(if (selected) NagareColor.accentFill else NagareColor.bgFill)
                    .clickable { onSelectFormat(code) }
                    .padding(horizontal = 14.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = label,
                    style = NagareTextStyles.caption,
                    color = if (selected) NagareColor.text else NagareColor.textSecondary,
                )
            }
        }
    }

    AnimeTwoColumnGrid(
        loading = uiState.loadingTop,
        error = uiState.error,
        items = uiState.topItems,
        showRank = true,
        apiClient = apiClient,
        onRetry = onRetry,
        onOpenDetail = onOpenDetail,
    )
}

@Composable
private fun SearchResultsBody(
    query: String,
    searching: Boolean,
    error: String?,
    results: List<AnimeDetailResponse>,
    apiClient: NagareApiClient,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    when {
        searching && results.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator(color = NagareColor.accent)
            }
        }

        error != null && results.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = error, onRetry = onRetry)
            }
        }

        results.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareEmptyState(
                    icon = Icons.Rounded.Search,
                    title = "没找到「$query」",
                    description = "试试换中文名、日文原名或罗马音搜索。",
                )
            }
        }

        else -> {
            AnimeTwoColumnGrid(
                loading = false,
                error = null,
                items = results,
                showRank = false,
                apiClient = apiClient,
                onRetry = onRetry,
                onOpenDetail = onOpenDetail,
            )
        }
    }
}

@Composable
private fun AnimeTwoColumnGrid(
    loading: Boolean,
    error: String?,
    items: List<AnimeDetailResponse>,
    showRank: Boolean,
    apiClient: NagareApiClient,
    onRetry: () -> Unit,
    onOpenDetail: (Int) -> Unit,
) {
    when {
        loading && items.isEmpty() -> {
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

        error != null && items.isEmpty() -> {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                NagareErrorState(message = error, onRetry = onRetry)
            }
        }

        else -> {
            val rows = items.chunked(2)
            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(
                    start = NagareSpacing.md,
                    end = NagareSpacing.md,
                    top = 4.dp,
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
                                item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
                                item.year?.let { add("$it") }
                            }.joinToString(" · ")
                            NagarePosterCard(
                                title = item.title,
                                coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                subtitle = sub.ifBlank { null },
                                scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                                rank = if (showRank) (item.rank ?: (rowIdx * 2 + colIdx + 1)) else null,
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
    }
}
