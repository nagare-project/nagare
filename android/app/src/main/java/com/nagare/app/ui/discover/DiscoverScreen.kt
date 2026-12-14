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
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Bookmark
import androidx.compose.material.icons.rounded.BookmarkBorder
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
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
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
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
import kotlinx.coroutines.delay

@Composable
fun DiscoverScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    onOpenSchedule: () -> Unit,
    onOpenLibrary: () -> Unit,
    onOpenProfile: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val vm: DiscoverViewModel = viewModel(factory = DiscoverViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val snackbarHostState = remember { SnackbarHostState() }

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
                    // Wordmark header + optional empty library strip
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
                                            heroItems.forEachIndexed { idx, _ ->
                                                val active = idx == pagerState.currentPage
                                                Box(
                                                    modifier = Modifier
                                                        .width(if (active) 28.dp else 10.dp)
                                                        .height(4.dp)
                                                        .clip(RoundedCornerShape(NagareRadius.full))
                                                        .background(
                                                            if (active) pageTone
                                                            else Color.White.copy(alpha = 0.24f),
                                                        ),
                                                )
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

                    // Today's Schedule row
                    if (uiState.todaySlots.isNotEmpty()) {
                        item(key = "today_schedule") {
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "今日更新",
                                    accentBarColor = pageTone,
                                    trailing = {
                                        NagareGhostButton(
                                            text = "放送表",
                                            onClick = onOpenSchedule,
                                        )
                                    },
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                ) {
                                    items(uiState.todaySlots, key = { "${it.scheduleId}:${it.anilistId}:${it.episode}" }) { slot ->
                                        TodayScheduleCard(
                                            slot = slot,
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
                                            text = "全部季度",
                                            onClick = onOpenSchedule,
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
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "按色调逛",
                                    accentBarColor = pageTone,
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    itemsIndexed(uiState.hueGroups, key = { _, g -> g.name }) { idx, group ->
                                        val selected = idx == uiState.selectedHueIndex
                                        val chipHue = (group.hueMin + group.hueMax) * 0.5
                                        val swatch = HueTone.forHue(chipHue)
                                        Row(
                                            modifier = Modifier
                                                .height(NagareLayout.touchMin)
                                                .clip(RoundedCornerShape(NagareRadius.full))
                                                .background(if (selected) swatch.toneFill else NagareColor.bgFill)
                                                .border(
                                                    width = 1.dp,
                                                    color = if (selected) swatch.tone else Color.Transparent,
                                                    shape = RoundedCornerShape(NagareRadius.full),
                                                )
                                                .clickable { vm.selectHueGroup(idx) }
                                                .padding(horizontal = 14.dp),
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

                    // Trending row
                    if (uiState.trending.isNotEmpty()) {
                        item(key = "trending") {
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "大家都在追",
                                    accentBarColor = pageTone,
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    itemsIndexed(uiState.trending, key = { _, it -> it.anilistId }) { idx, item ->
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

                    // Yearly Top row
                    if (uiState.yearly.isNotEmpty()) {
                        item(key = "yearly_top") {
                            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                NagareSectionHeader(
                                    title = "年度榜",
                                    accentBarColor = pageTone,
                                )
                                LazyRow(
                                    contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    itemsIndexed(uiState.yearly, key = { _, it -> it.anilistId }) { idx, item ->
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
            .padding(start = 12.dp, end = 6.dp, top = 6.dp, bottom = 6.dp),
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
                .size(36.dp)
                .clip(CircleShape)
                .clickable(onClick = onDismiss)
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
                .height(286.dp),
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
                                palette.ground.copy(alpha = 0.78f),
                                palette.ground.copy(alpha = 0.96f),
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
                // Top row: cover + title & meta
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
                                .width(84.dp)
                                .aspectRatio(7f / 10f)
                                .clip(RoundedCornerShape(NagareRadius.md))
                                .background(palette.toneFill),
                        )
                    }
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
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

                        if (card.genres.isNotEmpty()) {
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

                // Synopsis + CTA buttons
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
                            text = if (inWatchlist) "已追番" else "追番",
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
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val nowSec = System.currentTimeMillis() / 1000L
    val aired = slot.airingAt in 1..nowSec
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
                .height(260.dp),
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
