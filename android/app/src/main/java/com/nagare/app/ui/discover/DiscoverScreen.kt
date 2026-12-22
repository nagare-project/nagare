package com.nagare.app.ui.discover

import android.provider.Settings
import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.tween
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
import androidx.compose.foundation.layout.defaultMinSize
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
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.Bookmark
import androidx.compose.material.icons.rounded.BookmarkBorder
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.DiscoverMediaCard
import com.nagare.app.data.DiscoverScheduleSlot
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.HueTone
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagareGlassButton
import com.nagare.app.ui.components.NagarePosterCard
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareSectionHeader
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.OfflineFreshnessBanner
import com.nagare.app.ui.components.WorkTonePalette
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareDuration
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.util.Locale
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

@Composable
fun DiscoverScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    onOpenSchedule: () -> Unit,
    onOpenLibrary: () -> Unit,
    onOpenProfile: () -> Unit,
    onOpenSearch: (query: String, mode: String) -> Unit = { _, _ -> },
    onOpenTorrents: () -> Unit = {},
    onOpenExplore: (mode: String, season: String, year: Int, hue: String, genre: String) -> Unit = { _, _, _, _, _ -> onOpenSchedule() },
    modifier: Modifier = Modifier,
) {
    val vm: DiscoverViewModel = viewModel(factory = DiscoverViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()

    val reducedMotion = remember(context) {
        val scale = runCatching {
            Settings.Global.getFloat(context.contentResolver, Settings.Global.ANIMATOR_DURATION_SCALE, 1f)
        }.getOrDefault(1f)
        scale == 0f
    }

    LaunchedEffect(uiState.toastMessage) {
        val msg = uiState.toastMessage ?: return@LaunchedEffect
        snackbarHostState.showSnackbar(msg)
        vm.clearToast()
    }

    val heroItems = uiState.heroItems
    val pagerState = rememberPagerState(pageCount = { heroItems.size.coerceAtLeast(1) })
    var userPausedBanner by rememberSaveable { mutableStateOf(false) }

    // WCAG 2.2.2 auto-advance every 8s (NagareDuration.banner); pauses on drag, manual pause, or reduced motion.
    LaunchedEffect(heroItems.size, pagerState.currentPage, pagerState.isScrollInProgress, userPausedBanner, reducedMotion) {
        if (heroItems.size <= 1 || userPausedBanner || reducedMotion || pagerState.isScrollInProgress) {
            return@LaunchedEffect
        }
        delay(NagareDuration.banner.toLong())
        val next = (pagerState.currentPage + 1) % heroItems.size
        pagerState.animateScrollToPage(next)
    }

    val activeHero = heroItems.getOrNull(pagerState.currentPage)
    val targetPalette = remember(activeHero?.hue) { HueTone.forHue(activeHero?.hue) }
    val toneDuration = if (reducedMotion) 0 else NagareDuration.tone
    val pageGround by animateColorAsState(
        targetValue = targetPalette.ground,
        animationSpec = tween(durationMillis = toneDuration),
        label = "discoverGround",
    )
    val pageTone by animateColorAsState(
        targetValue = targetPalette.tone,
        animationSpec = tween(durationMillis = toneDuration),
        label = "discoverTone",
    )

    val scheduleRowState = rememberLazyListState()
    var didAutoScrollToday by rememberSaveable { mutableStateOf(false) }
    LaunchedEffect(uiState.todaySlots.size, didAutoScrollToday) {
        if (uiState.todaySlots.isNotEmpty() && !didAutoScrollToday) {
            val nowSec = System.currentTimeMillis() / 1000L
            val splitIndex = DiscoverViewModel.todayNowSplitIndex(uiState.todaySlots, nowSec)
            val target = (splitIndex - 1).coerceAtLeast(0)
            scheduleRowState.scrollToItem(target)
            didAutoScrollToday = true
        }
    }

    val currentSeason = uiState.response?.season.orEmpty()
    val currentYear = uiState.response?.year ?: 0

    Scaffold(
        modifier = modifier.fillMaxSize(),
        containerColor = pageGround,
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { innerPadding ->
        when {
            uiState.loading -> {
                DiscoverLoadingSkeleton(
                    reducedMotion = reducedMotion,
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                        .statusBarsPadding(),
                )
            }

            uiState.error != null && uiState.response == null -> {
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                        .statusBarsPadding(),
                    contentAlignment = Alignment.Center,
                ) {
                    NagareErrorState(
                        message = uiState.error ?: "连不上目录服务，媒体库照常可用",
                        onRetry = { vm.refresh() },
                        secondaryLabel = "去媒体库",
                        onSecondaryClick = onOpenLibrary,
                    )
                }
            }

            else -> {
                LazyColumn(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(pageGround),
                    contentPadding = PaddingValues(bottom = NagareSpacing.xl),
                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
                ) {
                    // Wordmark header + search / torrent quick actions + optional empty library strip
                    item(key = "top_header") {
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .statusBarsPadding()
                                .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm),
                            verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        ) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.SpaceBetween,
                            ) {
                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                ) {
                                    Text(
                                        text = "tomoru",
                                        style = NagareTextStyles.wordmark,
                                        color = NagareColor.text,
                                    )
                                    val seasonText = Formatters.formatSeasonLabel(
                                        uiState.response?.season,
                                        uiState.response?.year,
                                    )
                                    if (seasonText.isNotEmpty()) {
                                        Text(
                                            text = seasonText,
                                            style = NagareTextStyles.caption,
                                            color = pageTone,
                                        )
                                    }
                                }

                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    NagareCircleIconButton(
                                        icon = Icons.Rounded.Search,
                                        contentDescription = "搜索作品与磁力",
                                        onClick = { onOpenSearch("", "catalog") },
                                    )
                                    Box(contentAlignment = Alignment.TopEnd) {
                                        NagareCircleIconButton(
                                            icon = Icons.Rounded.Download,
                                            contentDescription = if (uiState.hasActiveTorrent) "磁力与下载（有活跃任务）" else "磁力与下载",
                                            onClick = onOpenTorrents,
                                        )
                                        if (uiState.hasActiveTorrent) {
                                            Box(
                                                modifier = Modifier
                                                    .padding(3.dp)
                                                    .size(9.dp)
                                                    .clip(CircleShape)
                                                    .background(NagareColor.accent)
                                                    .border(1.5.dp, pageGround, CircleShape),
                                            )
                                        }
                                    }
                                }
                            }

                            if (uiState.libraryEmpty && !uiState.emptyBannerDismissed) {
                                EmptyLibraryHintStrip(
                                    onGoLibrary = onOpenLibrary,
                                    onDismiss = { vm.dismissEmptyBanner() },
                                )
                            }

                            uiState.freshnessBanner?.let { msg ->
                                OfflineFreshnessBanner(
                                    message = msg,
                                    onRetry = { vm.refresh() },
                                )
                            }
                        }
                    }

                    // Featured Hero Pager
                    if (heroItems.isNotEmpty()) {
                        item(key = "hero_pager") {
                            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                                HorizontalPager(
                                    state = pagerState,
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    pageSpacing = 12.dp,
                                    modifier = Modifier.fillMaxWidth(),
                                ) { page ->
                                    val card = heroItems[page]
                                    val palette = HueTone.forHue(card.hue)
                                    val inWatchlist = card.anilistId in uiState.watchlistIds
                                    DiscoverHeroCard(
                                        card = card,
                                        apiClient = apiClient,
                                        palette = palette,
                                        inWatchlist = inWatchlist,
                                        onOpenDetail = { onOpenDetail(card.anilistId) },
                                        onToggleWatchlist = {
                                            vm.toggleWatchlist(card.anilistId, onOpenProfile)
                                        },
                                    )
                                }

                                // Pager indicator bars + WCAG pause/play control
                                if (heroItems.size > 1) {
                                    Row(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .padding(horizontal = NagareSpacing.md),
                                        verticalAlignment = Alignment.CenterVertically,
                                        horizontalArrangement = Arrangement.SpaceBetween,
                                    ) {
                                        Row(
                                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                        ) {
                                            heroItems.forEachIndexed { idx, heroCard ->
                                                val active = idx == pagerState.currentPage
                                                Box(
                                                    modifier = Modifier
                                                        .height(24.dp)
                                                        .clip(RoundedCornerShape(NagareRadius.full))
                                                        .clickable {
                                                            scope.launch { pagerState.animateScrollToPage(idx) }
                                                        }
                                                        .semantics {
                                                            contentDescription = "第 ${idx + 1} 部：${heroCard.title}"
                                                        },
                                                    contentAlignment = Alignment.Center,
                                                ) {
                                                    Box(
                                                        modifier = Modifier
                                                            .width(if (active) 28.dp else 12.dp)
                                                            .height(4.dp)
                                                            .clip(RoundedCornerShape(NagareRadius.full))
                                                            .background(
                                                                if (active) pageTone
                                                                else Color.White.copy(alpha = 0.24f),
                                                            ),
                                                    )
                                                }
                                            }
                                        }
                                        if (!reducedMotion) {
                                            NagareCircleIconButton(
                                                icon = if (userPausedBanner) Icons.Rounded.PlayArrow else Icons.Rounded.Pause,
                                                contentDescription = if (userPausedBanner) "继续自动切换焦点" else "暂停自动切换焦点",
                                                onClick = { userPausedBanner = !userPausedBanner },
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // Today's Schedule row with "now" vertical divider
                    if (uiState.todaySlots.isNotEmpty()) {
                        item(key = "today_schedule") {
                            val nowSec = System.currentTimeMillis() / 1000L
                            val splitIndex = DiscoverViewModel.todayNowSplitIndex(uiState.todaySlots, nowSec)
                            val airedSlots = uiState.todaySlots.subList(0, splitIndex)
                            val unairedSlots = uiState.todaySlots.subList(splitIndex, uiState.todaySlots.size)

                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "今日更新 · ${uiState.todayWeekdayLabel}",
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = "放送表 ›",
                                            onClick = { onOpenExplore("schedule", "", 0, "", "") },
                                        )
                                    },
                                )
                                LazyRow(
                                    state = scheduleRowState,
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    items(
                                        items = airedSlots,
                                        key = { "aired:${it.scheduleId}:${it.anilistId}:${it.episode}" },
                                    ) { slot ->
                                        TodayScheduleCard(
                                            slot = slot,
                                            aired = true,
                                            coverUrl = slot.cover?.let { apiClient.artUrl(it) },
                                            onClick = { onOpenDetail(slot.anilistId) },
                                        )
                                    }

                                    item(key = "now_ruler") {
                                        TodayNowRuler(nowLabel = Formatters.formatAiringTime(nowSec))
                                    }

                                    items(
                                        items = unairedSlots,
                                        key = { "unaired:${it.scheduleId}:${it.anilistId}:${it.episode}" },
                                    ) { slot ->
                                        TodayScheduleCard(
                                            slot = slot,
                                            aired = false,
                                            coverUrl = slot.cover?.let { apiClient.artUrl(it) },
                                            onClick = { onOpenDetail(slot.anilistId) },
                                        )
                                    }
                                }
                            }
                        }
                    }

                    // Seasonal high-score row
                    if (uiState.seasonalTop.isNotEmpty()) {
                        item(key = "seasonal_top") {
                            val total = uiState.response?.seasonTotal ?: uiState.seasonalTop.size
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "本季高分",
                                    subtitle = if (total > 0) "共 $total 部" else null,
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = "全部季度 ›",
                                            onClick = {
                                                onOpenExplore("seasonal", currentSeason, currentYear, "", "")
                                            },
                                        )
                                    },
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    items(uiState.seasonalTop, key = { it.anilistId }) { item ->
                                        val tone = HueTone.forHue(item.hue)
                                        NagarePosterCard(
                                            title = item.title,
                                            coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                            subtitle = buildCardSubtitle(item),
                                            scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                                            accentColor = tone.tone,
                                            coverBackground = tone.toneFill,
                                            onClick = { onOpenDetail(item.anilistId) },
                                            modifier = Modifier.width(136.dp),
                                        )
                                    }
                                }
                            }
                        }
                    }

                    // Browse by Hue chips + row
                    if (uiState.hueGroups.isNotEmpty()) {
                        item(key = "browse_by_hue") {
                            val selectedGroup = uiState.hueGroups.getOrNull(uiState.selectedHueIndex)
                            val selectedHueKey = DiscoverViewModel.hueKeyForGroup(selectedGroup)
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "按色调逛",
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = "在季度页查看 ›",
                                            onClick = {
                                                onOpenExplore(
                                                    "seasonal",
                                                    currentSeason,
                                                    currentYear,
                                                    selectedHueKey,
                                                    "",
                                                )
                                            },
                                        )
                                    },
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    itemsIndexed(uiState.hueGroups, key = { _, g -> g.name }) { idx, group ->
                                        val selected = idx == uiState.selectedHueIndex
                                        val chipHue = if (group.hueMin > group.hueMax) {
                                            ((group.hueMin + group.hueMax + 360.0) * 0.5) % 360.0
                                        } else {
                                            (group.hueMin + group.hueMax) * 0.5
                                        }
                                        val swatch = HueTone.forHue(chipHue)
                                        Row(
                                            modifier = Modifier
                                                .defaultMinSize(minHeight = NagareLayout.touchMin)
                                                .clip(RoundedCornerShape(NagareRadius.full))
                                                .background(if (selected) swatch.toneFill else NagareColor.bgFill)
                                                .border(
                                                    width = 1.dp,
                                                    color = if (selected) swatch.tone else Color.Transparent,
                                                    shape = RoundedCornerShape(NagareRadius.full),
                                                )
                                                .clickable { vm.selectHueGroup(idx) }
                                                .padding(horizontal = 14.dp, vertical = 10.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                                        ) {
                                            Box(
                                                modifier = Modifier
                                                    .size(10.dp)
                                                    .clip(CircleShape)
                                                    .background(swatch.tone),
                                            )
                                            Text(
                                                text = "${group.name} (${group.items.size})",
                                                style = NagareTextStyles.caption,
                                                color = if (selected) swatch.tone else NagareColor.textSecondary,
                                            )
                                        }
                                    }
                                }

                                if (selectedGroup != null && selectedGroup.items.isNotEmpty()) {
                                    LazyRow(
                                        contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                                    ) {
                                        items(selectedGroup.items, key = { it.anilistId }) { item ->
                                            val tone = HueTone.forHue(item.hue)
                                            NagarePosterCard(
                                                title = item.title,
                                                coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                                subtitle = buildCardSubtitle(item),
                                                scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                                                accentColor = tone.tone,
                                                coverBackground = tone.toneFill,
                                                onClick = { onOpenDetail(item.anilistId) },
                                                modifier = Modifier.width(132.dp),
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // Trending compact mobile rank list (01-05)
                    if (uiState.trending.isNotEmpty()) {
                        item(key = "trending") {
                            val topFive = uiState.trending.take(5)
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "大家都在追",
                                    accentBarColor = pageTone,
                                )
                                Surface(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    shape = RoundedCornerShape(NagareRadius.lg),
                                    color = NagareColor.bgCard,
                                    border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                                ) {
                                    Column(modifier = Modifier.fillMaxWidth()) {
                                        topFive.forEachIndexed { idx, item ->
                                            if (idx > 0) {
                                                HorizontalDivider(
                                                    color = NagareColor.hairline,
                                                    thickness = 1.dp,
                                                )
                                            }
                                            TrendingRankRow(
                                                rank = item.rank ?: (idx + 1),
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

                    // Completed Gems row with shuffle
                    if (uiState.gems.isNotEmpty()) {
                        item(key = "completed_gems") {
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "完结佳作",
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = if (uiState.refreshingGems) "加载中…" else "换一批",
                                            leadingIcon = Icons.Rounded.Refresh,
                                            enabled = !uiState.refreshingGems,
                                            onClick = { vm.shuffleGems() },
                                        )
                                    },
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    items(uiState.gems, key = { it.anilistId }) { item ->
                                        val tone = HueTone.forHue(item.hue)
                                        NagarePosterCard(
                                            title = item.title,
                                            coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                            subtitle = buildCardSubtitle(item),
                                            scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                                            accentColor = tone.tone,
                                            coverBackground = tone.toneFill,
                                            onClick = { onOpenDetail(item.anilistId) },
                                            modifier = Modifier.width(136.dp),
                                        )
                                    }
                                }
                            }
                        }
                    }

                    // Yearly Top 10 row with tail explore entry
                    if (uiState.yearly.isNotEmpty()) {
                        item(key = "yearly_top") {
                            val yearlyTitle = if (currentYear > 0) "${currentYear} 年度榜 Top 10" else "年度榜 Top 10"
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = yearlyTitle,
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = "完整榜单 ›",
                                            onClick = {
                                                onOpenExplore("top", "", currentYear, "", "")
                                            },
                                        )
                                    },
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    itemsIndexed(uiState.yearly.take(10), key = { _, it -> it.anilistId }) { idx, item ->
                                        val tone = HueTone.forHue(item.hue)
                                        NagarePosterCard(
                                            title = item.title,
                                            coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                            subtitle = buildCardSubtitle(item),
                                            scoreText = Formatters.formatScore(item.bangumiScore, item.score),
                                            rank = item.rank ?: (idx + 1),
                                            accentColor = tone.tone,
                                            coverBackground = tone.toneFill,
                                            onClick = { onOpenDetail(item.anilistId) },
                                            modifier = Modifier.width(136.dp),
                                        )
                                    }
                                    item(key = "yearly_top_more") {
                                        YearlyMoreEntryCard(
                                            year = currentYear,
                                            accentColor = pageTone,
                                            onClick = { onOpenExplore("top", "", currentYear, "", "") },
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun EmptyLibraryHintStrip(
    onGoLibrary: () -> Unit,
    onDismiss: () -> Unit,
) {
    val shape = RoundedCornerShape(NagareRadius.md)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.bgCard)
            .border(1.dp, NagareColor.separatorOpaque, shape)
            .padding(start = 12.dp, end = 4.dp, top = 4.dp, bottom = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = "tomoru 播放你自己的番剧文件",
            style = NagareTextStyles.caption,
            color = NagareColor.textSecondary,
            modifier = Modifier.weight(1f),
        )
        NagareGhostButton(
            text = "去添加",
            onClick = onGoLibrary,
        )
        Box(
            modifier = Modifier
                .size(NagareLayout.touchMin)
                .clip(CircleShape)
                .clickable(role = Role.Button, onClick = onDismiss)
                .semantics { contentDescription = "关闭提示" },
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Rounded.Close,
                contentDescription = null,
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(16.dp),
            )
        }
    }
}

@Composable
private fun DiscoverHeroCard(
    card: DiscoverMediaCard,
    apiClient: NagareApiClient,
    palette: WorkTonePalette,
    inWatchlist: Boolean,
    onOpenDetail: () -> Unit,
    onToggleWatchlist: () -> Unit,
) {
    val bannerUrl = (card.banner ?: card.cover)?.let { apiClient.artUrl(it) }
    val coverUrl = card.cover?.let { apiClient.artUrl(it) }
    val shape = RoundedCornerShape(NagareRadius.lg)

    Surface(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .clickable(onClick = onOpenDetail),
        shape = shape,
        color = palette.surface,
        border = BorderStroke(1.dp, palette.toneLine.copy(alpha = 0.45f)),
    ) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(302.dp),
        ) {
            if (!bannerUrl.isNullOrBlank()) {
                AsyncImage(
                    model = bannerUrl,
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.fillMaxSize(),
                )
            }
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .background(
                        Brush.verticalGradient(
                            colors = listOf(
                                palette.ground.copy(alpha = 0.35f),
                                palette.ground.copy(alpha = 0.80f),
                                palette.ground.copy(alpha = 0.97f),
                            ),
                        ),
                    ),
            )

            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(NagareSpacing.md),
                verticalArrangement = Arrangement.SpaceBetween,
            ) {
                // Top row: 7:10 vertical cover + score/status, title, romaji
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                    verticalAlignment = Alignment.Top,
                ) {
                    if (!coverUrl.isNullOrBlank()) {
                        AsyncImage(
                            model = coverUrl,
                            contentDescription = null,
                            contentScale = ContentScale.Crop,
                            modifier = Modifier
                                .width(86.dp)
                                .aspectRatio(7f / 10f)
                                .clip(RoundedCornerShape(NagareRadius.md))
                                .background(palette.toneFill),
                        )
                    }
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(5.dp),
                    ) {
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Formatters.formatScore(card.bangumiScore, card.score)?.let { s ->
                                Text(
                                    text = "★ $s",
                                    style = NagareTextStyles.monoLabel,
                                    color = palette.tone,
                                )
                            }
                            Formatters.formatStatusLabel(card.status)?.let { st ->
                                NagareStatusBadge(
                                    text = st,
                                    tone = if (card.status == "RELEASING") BadgeTone.WARNING else BadgeTone.SUCCESS,
                                    onCover = true,
                                )
                            }
                        }

                        Text(
                            text = card.title,
                            style = NagareTextStyles.h2.copy(fontWeight = FontWeight.Bold),
                            color = NagareColor.text,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )

                        val romaji = card.titleRomaji?.trim().takeIf { !it.isNullOrEmpty() }
                        if (romaji != null) {
                            Text(
                                text = romaji.uppercase(Locale.US),
                                style = NagareTextStyles.romaji,
                                color = palette.toneQuiet,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        } else if (card.genres.isNotEmpty()) {
                            Text(
                                text = card.genres.take(3).joinToString(" · "),
                                style = NagareTextStyles.caption,
                                color = palette.toneQuiet,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }

                // Two-line synopsis + dual CTA buttons (minHeight 44dp)
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    if (!card.description.isNullOrBlank()) {
                        Text(
                            text = card.description,
                            style = NagareTextStyles.caption,
                            color = NagareColor.textSecondary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    Row(
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        NagarePrimaryButton(
                            text = "查看详情",
                            onClick = onOpenDetail,
                            containerColor = palette.tone,
                            contentColor = palette.onSolid,
                            modifier = Modifier.weight(1f),
                        )
                        NagareGlassButton(
                            text = if (inWatchlist) "已在追番" else "追番",
                            leadingIcon = if (inWatchlist) Icons.Rounded.Bookmark else Icons.Rounded.BookmarkBorder,
                            heavy = true,
                            onClick = onToggleWatchlist,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun TodayScheduleCard(
    slot: DiscoverScheduleSlot,
    aired: Boolean,
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val tone = HueTone.forHue(slot.hue)
    val shape = RoundedCornerShape(NagareRadius.md)

    Surface(
        modifier = Modifier
            .width(196.dp)
            .clip(shape)
            .clickable(onClick = onClick),
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Row(
            modifier = Modifier.padding(10.dp),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            AsyncImage(
                model = coverUrl,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier
                    .width(48.dp)
                    .aspectRatio(3f / 4f)
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .background(tone.toneFill),
            )
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = Formatters.formatAiringTime(slot.airingAt),
                        style = NagareTextStyles.monoCaption,
                        color = if (aired) NagareColor.textSecondary else tone.tone,
                    )
                    if (!aired) {
                        NagareStatusBadge(text = "待播", tone = BadgeTone.TEAL)
                    }
                }
                Text(
                    text = slot.title,
                    style = NagareTextStyles.label,
                    color = NagareColor.text,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = "第 ${slot.episode} 集",
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                )
            }
        }
    }
}

@Composable
private fun TodayNowRuler(nowLabel: String) {
    Column(
        modifier = Modifier
            .height(84.dp)
            .padding(horizontal = 2.dp)
            .semantics { contentDescription = "现在时间标记 $nowLabel" },
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Box(
            modifier = Modifier
                .clip(RoundedCornerShape(NagareRadius.full))
                .background(NagareColor.accent)
                .padding(horizontal = 7.dp, vertical = 2.dp),
        ) {
            Text(
                text = "现在",
                style = NagareTextStyles.micro.copy(fontWeight = FontWeight.Bold),
                color = NagareColor.text,
                maxLines = 1,
            )
        }
        Box(
            modifier = Modifier
                .width(2.dp)
                .weight(1f)
                .background(NagareColor.accent),
        )
        Box(
            modifier = Modifier
                .size(6.dp)
                .clip(CircleShape)
                .background(NagareColor.accent),
        )
    }
}

@Composable
private fun TrendingRankRow(
    rank: Int,
    item: DiscoverMediaCard,
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val tone = HueTone.forHue(item.hue)
    val rankText = String.format(Locale.US, "%02d", rank)
    val scoreText = Formatters.formatScore(item.bangumiScore, item.score)
    val metaParts = buildList {
        item.format?.takeIf { it.isNotBlank() }?.let { add(formatMediaKind(it)) }
        item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 68.dp)
            .clickable(onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text(
            text = rankText,
            style = NagareTextStyles.h2.copy(
                fontFamily = NagareTextStyles.monoLabel.fontFamily,
                fontFeatureSettings = "tnum",
                fontWeight = FontWeight.Bold,
            ),
            color = tone.tone,
            modifier = Modifier.width(34.dp),
        )
        AsyncImage(
            model = coverUrl,
            contentDescription = null,
            contentScale = ContentScale.Crop,
            modifier = Modifier
                .width(44.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(tone.toneFill),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = item.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Row(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (scoreText != null) {
                    Text(
                        text = "★ $scoreText",
                        style = NagareTextStyles.monoCaption,
                        color = tone.tone,
                    )
                }
                if (metaParts.isNotEmpty()) {
                    Text(
                        text = metaParts.joinToString(" · "),
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
        Icon(
            imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
            contentDescription = null,
            tint = NagareColor.textSecondary,
            modifier = Modifier.size(20.dp),
        )
    }
}

@Composable
private fun YearlyMoreEntryCard(
    year: Int,
    accentColor: Color,
    onClick: () -> Unit,
) {
    val shape = RoundedCornerShape(NagareRadius.md)
    Surface(
        modifier = Modifier
            .width(136.dp)
            .aspectRatio(3f / 4f)
            .clip(shape)
            .clickable(onClick = onClick),
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(14.dp),
            verticalArrangement = Arrangement.Center,
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Box(
                modifier = Modifier
                    .size(NagareLayout.touchMin)
                    .clip(CircleShape)
                    .background(NagareColor.bgFill),
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
                    contentDescription = null,
                    tint = accentColor,
                    modifier = Modifier.size(24.dp),
                )
            }
            Spacer(Modifier.height(10.dp))
            Text(
                text = if (year > 0) "${year} Top 100" else "查看 Top 100",
                style = NagareTextStyles.label,
                color = NagareColor.text,
                maxLines = 1,
            )
            Spacer(Modifier.height(2.dp))
            Text(
                text = "完整年度榜单",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun DiscoverLoadingSkeleton(
    reducedMotion: Boolean,
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier.padding(NagareSpacing.md),
        verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
    ) {
        NagareShimmerBox(
            modifier = Modifier
                .fillMaxWidth()
                .height(280.dp),
            cornerRadius = NagareRadius.lg,
            reducedMotion = reducedMotion,
        )
        repeat(2) {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                NagareShimmerBox(
                    modifier = Modifier
                        .width(120.dp)
                        .height(20.dp),
                    cornerRadius = NagareRadius.sm,
                    reducedMotion = reducedMotion,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    repeat(3) {
                        NagareShimmerBox(
                            modifier = Modifier
                                .weight(1f)
                                .aspectRatio(3f / 4f),
                            cornerRadius = NagareRadius.md,
                            reducedMotion = reducedMotion,
                        )
                    }
                }
            }
        }
    }
}

private fun buildCardSubtitle(item: DiscoverMediaCard): String {
    val parts = mutableListOf<String>()
    item.episodes?.takeIf { it > 0 }?.let { parts.add("$it 集") }
    Formatters.formatStatusLabel(item.status)?.let { parts.add(it) }
    return parts.joinToString(" · ")
}

private fun formatMediaKind(format: String): String = when (format.uppercase(Locale.US)) {
    "TV" -> "TV"
    "TV_SHORT" -> "泡面番"
    "MOVIE" -> "剧场版"
    "OVA" -> "OVA"
    "ONA" -> "ONA"
    "SPECIAL" -> "特别篇"
    else -> format
}
