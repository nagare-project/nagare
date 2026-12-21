package com.nagare.app.ui.detail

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
import androidx.compose.foundation.layout.fillMaxHeight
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
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Bookmark
import androidx.compose.material.icons.rounded.BookmarkBorder
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Link
import androidx.compose.material.icons.rounded.MoreHoriz
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.PlayCircle
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarDuration
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.SnackbarResult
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
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.CharacterRef
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.RelationRef
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCard
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagarePosterCard
import com.nagare.app.ui.components.NagareSectionHeader
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.OfflineFreshnessBanner
import com.nagare.app.ui.library.AssociateWorkSheet
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.util.Locale

private val YOUTUBE_ID_REGEX = Regex("^[\\w-]{11}$")
private const val SYNOPSIS_FOLD_CHARS = 140

@OptIn(ExperimentalLayoutApi::class, ExperimentalMaterial3Api::class)
@Composable
fun DetailScreen(
    apiClient: NagareApiClient,
    anilistId: Int,
    clusterKey: String,
    onBack: () -> Unit,
    onOpenDetail: (Int) -> Unit,
    onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    onOpenSources: () -> Unit = {},
    onOpenTorrents: () -> Unit = {},
    onRequestAssociate: ((clusterKey: String, clusterTitle: String, episodeCount: Int, currentAnilistId: Int?, currentMode: String?) -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val vm: DetailViewModel = viewModel(
        key = "detail_${anilistId}_$clusterKey",
        factory = DetailViewModel.factory(apiClient, anilistId, clusterKey),
    )
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val uriHandler = LocalUriHandler.current

    var synopsisExpanded by remember { mutableStateOf(false) }
    var showWatchlistSheet by remember { mutableStateOf(false) }
    var showMagnetSheet by remember { mutableStateOf(false) }
    var showAssociateSheet by remember { mutableStateOf(false) }
    var versionPickerRow by remember { mutableStateOf<DetailEpisodeRow?>(null) }

    LaunchedEffect(uiState.toastMessage) {
        val msg = uiState.toastMessage ?: return@LaunchedEffect
        val actionLabel = if (uiState.toastShowTorrentsAction) "查看下载" else null
        val result = snackbarHostState.showSnackbar(
            message = msg,
            actionLabel = actionLabel,
            duration = SnackbarDuration.Short,
        )
        if (result == SnackbarResult.ActionPerformed && uiState.toastShowTorrentsAction) {
            showMagnetSheet = false
            onOpenTorrents()
        }
        vm.clearToast()
    }

    Scaffold(
        modifier = modifier.fillMaxSize(),
        containerColor = NagareColor.bg,
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { innerPadding ->
        when {
            uiState.loading -> {
                Column(
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                        .statusBarsPadding()
                        .padding(NagareSpacing.md),
                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.md),
                ) {
                    NagareCircleIconButton(
                        icon = Icons.AutoMirrored.Rounded.ArrowBack,
                        contentDescription = "返回",
                        onClick = onBack,
                    )
                    NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(230.dp))
                    repeat(4) {
                        NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(54.dp))
                    }
                }
            }

            uiState.error != null -> {
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                        .statusBarsPadding(),
                ) {
                    NagareCircleIconButton(
                        icon = Icons.AutoMirrored.Rounded.ArrowBack,
                        contentDescription = "返回",
                        onClick = onBack,
                        modifier = Modifier.padding(NagareSpacing.md),
                    )
                    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        NagareErrorState(
                            message = uiState.error ?: "无法加载作品详情",
                            onRetry = { vm.refresh() },
                        )
                    }
                }
            }

            else -> {
                val detail = uiState.detail
                val cluster = uiState.cluster
                val displayTitle = detail?.title ?: cluster?.title ?: "未命名作品"
                val palette = Formatters.resolvePosterTone(
                    tones = detail?.posterTones ?: cluster?.posterTones,
                    fallbackHue = detail?.hue,
                )
                val coverUrl = (detail?.cover ?: cluster?.cover)?.let { apiClient.artUrl(it) }
                val bannerUrl = (detail?.banner ?: detail?.cover ?: cluster?.cover)?.let { apiClient.artUrl(it) }
                val hasValidTrailer = detail?.trailerId?.let { YOUTUBE_ID_REGEX.matches(it) } == true

                LazyColumn(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(NagareColor.bg),
                    contentPadding = PaddingValues(bottom = innerPadding.calculateBottomPadding() + NagareSpacing.xl),
                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
                ) {
                    // 1. Immersive Hero
                    item(key = "hero") {
                        Box(modifier = Modifier.fillMaxWidth()) {
                            if (!bannerUrl.isNullOrBlank()) {
                                AsyncImage(
                                    model = bannerUrl,
                                    contentDescription = null,
                                    contentScale = ContentScale.Crop,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .height(290.dp),
                                )
                            }
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .height(290.dp)
                                    .background(
                                        Brush.verticalGradient(
                                            colors = listOf(
                                                Color.Black.copy(alpha = 0.40f),
                                                Color.Black.copy(alpha = 0.80f),
                                                NagareColor.bg,
                                            ),
                                        ),
                                    ),
                            )

                            Column(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .statusBarsPadding()
                                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm),
                                verticalArrangement = Arrangement.spacedBy(NagareSpacing.md),
                            ) {
                                // Top bar: Back + Associate / More
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    NagareCircleIconButton(
                                        icon = Icons.AutoMirrored.Rounded.ArrowBack,
                                        contentDescription = "返回",
                                        onClick = onBack,
                                        containerColor = NagareColor.badgeScrim,
                                    )

                                    if (cluster != null) {
                                        NagareCircleIconButton(
                                            icon = Icons.Rounded.MoreHoriz,
                                            contentDescription = "更多 / 修正作品关联",
                                            onClick = {
                                                if (onRequestAssociate != null) {
                                                    onRequestAssociate(
                                                        cluster.clusterKey,
                                                        cluster.title,
                                                        cluster.episodeCount,
                                                        cluster.association?.anilistId ?: cluster.matched?.anilistId,
                                                        cluster.association?.mode,
                                                    )
                                                } else {
                                                    showAssociateSheet = true
                                                }
                                            },
                                            containerColor = NagareColor.badgeScrim,
                                        )
                                    }
                                }

                                // Mobile side-by-side bottom-aligned 7:10 poster + metadata
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                                    verticalAlignment = Alignment.Bottom,
                                ) {
                                    val posterShape = RoundedCornerShape(NagareRadius.md)
                                    Box(
                                        modifier = Modifier
                                            .width(110.dp)
                                            .aspectRatio(7f / 10f)
                                            .shadow(16.dp, shape = posterShape, clip = false)
                                            .clip(posterShape)
                                            .background(palette.toneFill)
                                            .border(
                                                1.dp,
                                                Color.White.copy(alpha = 0.12f),
                                                posterShape,
                                            ),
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
                                                tint = NagareColor.textTertiary,
                                                modifier = Modifier.size(32.dp),
                                            )
                                        }
                                    }

                                    Column(
                                        modifier = Modifier.weight(1f),
                                        verticalArrangement = Arrangement.spacedBy(6.dp),
                                    ) {
                                        detail?.titleRomaji?.takeIf { it.isNotBlank() }?.let { romaji ->
                                            Text(
                                                text = romaji.uppercase(Locale.US),
                                                style = NagareTextStyles.romaji,
                                                color = palette.toneQuiet,
                                                maxLines = 1,
                                                overflow = TextOverflow.Ellipsis,
                                            )
                                        }
                                        Text(
                                            text = displayTitle,
                                            style = NagareTextStyles.h1,
                                            color = NagareColor.text,
                                            maxLines = 3,
                                            overflow = TextOverflow.Ellipsis,
                                        )

                                        val metaLine = buildList {
                                            formatMediaFormat(detail?.format)?.let { add(it) }
                                            val epCount = detail?.episodes ?: cluster?.episodeCount
                                            if (epCount != null && epCount > 0) add("$epCount 集")
                                            detail?.studios?.firstOrNull()?.takeIf { it.isNotBlank() }?.let { add(it) }
                                        }
                                        val scoreStr = Formatters.formatScore(detail?.bangumiScore, detail?.score)
                                        if (scoreStr != null || metaLine.isNotEmpty()) {
                                            FlowRow(
                                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                                verticalArrangement = Arrangement.spacedBy(4.dp),
                                                itemVerticalAlignment = Alignment.CenterVertically,
                                            ) {
                                                if (scoreStr != null) {
                                                    Text(
                                                        text = "★ $scoreStr",
                                                        style = NagareTextStyles.monoLabel,
                                                        color = palette.tone,
                                                    )
                                                }
                                                if (metaLine.isNotEmpty()) {
                                                    Text(
                                                        text = metaLine.joinToString(" · "),
                                                        style = NagareTextStyles.caption,
                                                        color = NagareColor.textSecondary,
                                                        maxLines = 2,
                                                        overflow = TextOverflow.Ellipsis,
                                                    )
                                                }
                                            }
                                        }

                                        // Airing countdown pill with breathing dot
                                        val airingText = uiState.nextAiringLabel
                                        if (airingText != null) {
                                            AiringCountdownPill(
                                                text = airingText,
                                                dotColor = palette.tone,
                                                bgColor = palette.toneFill,
                                            )
                                        } else {
                                            Formatters.formatStatusLabel(detail?.status)?.let { statusLabel ->
                                                NagareStatusBadge(
                                                    text = statusLabel,
                                                    tone = if (detail?.status == "RELEASING") BadgeTone.WARNING else BadgeTone.SUCCESS,
                                                )
                                            }
                                        }
                                    }
                                }

                                // 2. Three-tier Action Row (>=46dp height)
                                HeroActionRow(
                                    anilistId = anilistId,
                                    primaryEpisode = uiState.primaryEpisode,
                                    paletteTone = palette.tone,
                                    paletteOnSolid = palette.onSolid,
                                    watchlistStatus = uiState.watchlistStatus,
                                    watchlistEpisode = uiState.watchlistEpisode,
                                    totalEpisodes = detail?.episodes,
                                    hasTrailer = hasValidTrailer,
                                    canAssociateLocal = cluster != null,
                                    onPlayPrimary = { row ->
                                        val version = row.primaryVersion ?: return@HeroActionRow
                                        onPlayEpisode(
                                            version.fileId,
                                            displayTitle,
                                            row.episode ?: 0,
                                            version.positionSec,
                                        )
                                    },
                                    onRequestAssociate = {
                                        if (cluster != null) {
                                            if (onRequestAssociate != null) {
                                                onRequestAssociate(
                                                    cluster.clusterKey,
                                                    cluster.title,
                                                    cluster.episodeCount,
                                                    cluster.association?.anilistId ?: cluster.matched?.anilistId,
                                                    cluster.association?.mode,
                                                )
                                            } else {
                                                showAssociateSheet = true
                                            }
                                        }
                                    },
                                    onOpenWatchlist = { showWatchlistSheet = true },
                                    onOpenMagnet = {
                                        vm.ensureMagnetSearchInitialized()
                                        showMagnetSheet = true
                                    },
                                    onOpenTrailer = {
                                        val tid = detail?.trailerId ?: return@HeroActionRow
                                        uriHandler.openUri("https://www.youtube.com/watch?v=$tid")
                                    },
                                )
                            }
                        }
                    }

                    // Offline freshness / degraded catalog notice
                    val bannerNote = uiState.freshnessBanner ?: uiState.catalogErrorNote
                    if (!bannerNote.isNullOrBlank()) {
                        item(key = "banner_note") {
                            OfflineFreshnessBanner(
                                message = bannerNote,
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                            )
                        }
                    }

                    // 3. Episode Section Header + 2-segment Switcher (only show Online tab when anilistId > 0)
                    item(key = "episodes_header") {
                        Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                            NagareSectionHeader(
                                title = "剧集",
                                subtitle = buildEpisodeSummarySubtitle(uiState.episodes),
                                accentBarColor = palette.tone,
                            )

                            if (anilistId > 0) {
                                EpisodeSourceSwitcher(
                                    selected = uiState.selectedTab,
                                    onSelect = { vm.selectEpisodeTab(it) },
                                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                )
                            }
                        }
                    }

                    // 4. Local Media Library Tab OR Online Sources Tab
                    if (anilistId == 0 || uiState.selectedTab == DetailEpisodeTab.LOCAL) {
                        if (uiState.episodes.isEmpty()) {
                            item(key = "no_local_episodes") {
                                NagareCard(
                                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                ) {
                                    Text(
                                        text = if (anilistId > 0) {
                                            "把这部番的文件放进媒体库就能播，也可以切换到「在线播放」或点击「磁力」找源。"
                                        } else {
                                            "该本地分组暂无可播放的正片文件。"
                                        },
                                        style = NagareTextStyles.bodySm,
                                        color = NagareColor.textSecondary,
                                    )
                                }
                            }
                        } else {
                            item(key = "episodes_list") {
                                Surface(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    shape = RoundedCornerShape(NagareRadius.lg),
                                    color = NagareColor.bgCard,
                                    border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                                ) {
                                    Column {
                                        uiState.episodes.forEachIndexed { idx, row ->
                                            if (idx > 0) {
                                                HorizontalDivider(color = NagareColor.hairline)
                                            }
                                            DetailEpisodeListItemRow(
                                                row = row,
                                                canFindOnline = anilistId > 0,
                                                onClickLocal = {
                                                    if (row.versionCount > 1) {
                                                        versionPickerRow = row
                                                    } else {
                                                        val v = row.primaryVersion ?: return@DetailEpisodeListItemRow
                                                        onPlayEpisode(
                                                            v.fileId,
                                                            displayTitle,
                                                            row.episode ?: 0,
                                                            v.positionSec,
                                                        )
                                                    }
                                                },
                                                onFindSource = {
                                                    row.episode?.let { ep -> vm.findOnlineSourceForEpisode(ep) }
                                                },
                                            )
                                        }
                                    }
                                }
                            }
                        }

                        if (uiState.extraFiles.isNotEmpty()) {
                            item(key = "extra_files") {
                                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                                    NagareSectionHeader(
                                        title = "特典与附加内容",
                                        subtitle = "${uiState.extraFiles.size} 项",
                                        accentBarColor = palette.toneQuiet,
                                    )
                                    Surface(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .padding(horizontal = NagareSpacing.md),
                                        shape = RoundedCornerShape(NagareRadius.lg),
                                        color = NagareColor.bgCard,
                                        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                                    ) {
                                        Column {
                                            uiState.extraFiles.forEachIndexed { idx, extra ->
                                                if (idx > 0) {
                                                    HorizontalDivider(color = NagareColor.hairline)
                                                }
                                                Row(
                                                    modifier = Modifier
                                                        .fillMaxWidth()
                                                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                                                        .clickable {
                                                            onPlayEpisode(
                                                                extra.fileId,
                                                                displayTitle,
                                                                0,
                                                                extra.positionSec,
                                                            )
                                                        }
                                                        .padding(horizontal = 14.dp, vertical = 10.dp),
                                                    verticalAlignment = Alignment.CenterVertically,
                                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                                ) {
                                                    Text(
                                                        text = "SP",
                                                        style = NagareTextStyles.monoCaption,
                                                        color = NagareColor.textSecondary,
                                                        modifier = Modifier.width(28.dp),
                                                        textAlign = TextAlign.End,
                                                    )
                                                    Column(modifier = Modifier.weight(1f)) {
                                                        Text(
                                                            text = extra.fileName,
                                                            style = NagareTextStyles.label,
                                                            color = NagareColor.text,
                                                            maxLines = 1,
                                                            overflow = TextOverflow.Ellipsis,
                                                        )
                                                        Text(
                                                            text = extra.subtitle,
                                                            style = NagareTextStyles.caption,
                                                            color = NagareColor.textSecondary,
                                                            maxLines = 1,
                                                            overflow = TextOverflow.Ellipsis,
                                                        )
                                                    }
                                                    Icon(
                                                        imageVector = Icons.Rounded.PlayArrow,
                                                        contentDescription = "播放",
                                                        tint = NagareColor.textSecondary,
                                                        modifier = Modifier.size(16.dp),
                                                    )
                                                }
                                            }
                                        }
                                    }
                                }
                            }
                        }
                    } else if (uiState.onlineTabVisited || uiState.selectedTab == DetailEpisodeTab.ONLINE) {
                        item(key = "online_sources_tab") {
                            OnlineSourcesTab(
                                state = uiState.onlineSources,
                                airedCount = uiState.airedEpisodeCount,
                                isMovie = detail?.format == "MOVIE",
                                episodeMetadata = uiState.episodeMetadata,
                                onToggleGridView = { vm.setOnlineGridView(it) },
                                onManualInputChange = { vm.setManualOnlineEpisodeInput(it) },
                                onResolveEpisode = { vm.resolveOnlineEpisode(it) },
                                onStopSearch = { vm.stopOnlineSearch() },
                                onPlayCandidate = { candidate ->
                                    vm.playOnlineCandidate(candidate, onPlayEpisode)
                                },
                                onSelectTorrentFile = { file ->
                                    vm.selectOnlineTorrentFile(file, onPlayEpisode)
                                },
                                onDismissTorrentSelection = { vm.dismissOnlineTorrentSelection() },
                                onOpenSources = onOpenSources,
                            )
                        }
                    }

                    // 5. Complete Work Info Section (synopsis + genres + compact 2-column fact table)
                    if (detail != null) {
                        item(key = "work_info") {
                            WorkInfoSection(
                                detail = detail,
                                accentColor = palette.tone,
                                synopsisExpanded = synopsisExpanded,
                                onToggleSynopsis = { synopsisExpanded = !synopsisExpanded },
                            )
                        }

                        // 6. Characters & Voice Actors
                        if (detail.characters.isNotEmpty()) {
                            item(key = "characters") {
                                CharactersShelf(
                                    characters = detail.characters,
                                    artUrl = { apiClient.artUrl(it) },
                                    accentColor = palette.tone,
                                )
                            }
                        }

                        // 7. Relations
                        if (detail.relations.isNotEmpty()) {
                            item(key = "relations") {
                                RelationsShelf(
                                    relations = detail.relations.take(10),
                                    artUrl = { apiClient.artUrl(it) },
                                    accentColor = palette.tone,
                                    onOpenDetail = onOpenDetail,
                                )
                            }
                        }

                        // 8. Recommendations
                        if (detail.recommendations.isNotEmpty()) {
                            item(key = "recommendations") {
                                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                    NagareSectionHeader(
                                        title = "相关推荐",
                                        accentBarColor = palette.tone,
                                    )
                                    LazyRow(
                                        contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                                    ) {
                                        items(detail.recommendations, key = { it.anilistId }) { rec ->
                                            val recTone = Formatters.resolvePosterTone(rec.posterTones, rec.hue)
                                            NagarePosterCard(
                                                title = rec.title,
                                                coverUrl = rec.cover?.let { apiClient.artUrl(it) },
                                                scoreText = Formatters.formatScore(rec.bangumiScore, rec.score),
                                                accentColor = recTone.tone,
                                                coverBackground = recTone.toneFill,
                                                onClick = { onOpenDetail(rec.anilistId) },
                                                modifier = Modifier.width(128.dp),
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

    // Multi-version local file picker sheet
    val pickerRow = versionPickerRow
    if (pickerRow != null) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
        val displayTitle = uiState.detail?.title ?: uiState.cluster?.title ?: "未命名作品"
        ModalBottomSheet(
            onDismissRequest = { versionPickerRow = null },
            sheetState = sheetState,
            containerColor = NagareColor.bgElevated,
            shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
            dragHandle = { BottomSheetDefaults.DragHandle(color = NagareColor.separator) },
        ) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .navigationBarsPadding()
                    .padding(horizontal = NagareSpacing.md)
                    .padding(bottom = NagareSpacing.lg),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            text = "选择本地版本",
                            style = NagareTextStyles.h3,
                            color = NagareColor.text,
                        )
                        Text(
                            text = "${pickerRow.episode?.let { "第 $it 集 · " }.orEmpty()}${pickerRow.title}",
                            style = NagareTextStyles.caption,
                            color = NagareColor.textSecondary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Close,
                        contentDescription = "关闭版本选择",
                        onClick = { versionPickerRow = null },
                    )
                }

                HorizontalDivider(color = NagareColor.hairline)

                Column {
                    pickerRow.versions.forEachIndexed { idx, version ->
                        if (idx > 0) {
                            HorizontalDivider(color = NagareColor.hairline)
                        }
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = 52.dp)
                                .clickable {
                                    versionPickerRow = null
                                    onPlayEpisode(
                                        version.fileId,
                                        displayTitle,
                                        pickerRow.episode ?: 0,
                                        version.positionSec,
                                    )
                                }
                                .padding(vertical = 10.dp, horizontal = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Column(
                                modifier = Modifier.weight(1f),
                                verticalArrangement = Arrangement.spacedBy(3.dp),
                            ) {
                                Text(
                                    text = version.fileName,
                                    style = NagareTextStyles.label,
                                    color = NagareColor.text,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = buildList {
                                        add(version.clusterTitle)
                                        if (version.subtitle != version.fileName) add(version.subtitle)
                                    }.distinct().joinToString(" · "),
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.textSecondary,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                            if (version.completed) {
                                NagareStatusBadge(text = "已看完", tone = BadgeTone.SUCCESS)
                            } else {
                                Icon(
                                    imageVector = Icons.Rounded.PlayArrow,
                                    contentDescription = "播放此版本",
                                    tint = NagareColor.accentOnElevated,
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    // 11 Watchlist Editor Sheet
    if (showWatchlistSheet && anilistId > 0) {
        val detail = uiState.detail
        val cluster = uiState.cluster
        val coverUrl = (detail?.cover ?: cluster?.cover)?.let { apiClient.artUrl(it) }
        val localWatchedCount = uiState.episodes.count { !it.isMissing && it.completed }
        val initialEpisode = if (uiState.watchlistEntry != null) {
            uiState.watchlistEpisode
        } else {
            localWatchedCount
        }
        WatchlistEditorSheet(
            title = detail?.title ?: cluster?.title ?: "未命名作品",
            coverUrl = coverUrl,
            totalEpisodes = detail?.episodes,
            initialStatus = uiState.watchlistStatus,
            initialEpisode = initialEpisode,
            initialScore = uiState.watchlistScore,
            isInList = uiState.watchlistEntry != null,
            saving = uiState.updatingWatchlist,
            onSave = { status, episode, score ->
                vm.saveWatchlistEntry(
                    status = status,
                    currentEpisode = episode,
                    score = score,
                    onSaved = { showWatchlistSheet = false },
                )
            },
            onRemove = {
                vm.removeWatchlistEntry(onRemoved = { showWatchlistSheet = false })
            },
            onDismiss = { showWatchlistSheet = false },
        )
    }

    // 10 Magnet Releases Sheet
    if (showMagnetSheet && anilistId > 0) {
        val detail = uiState.detail
        val cluster = uiState.cluster
        val workTitle = detail?.title ?: cluster?.title ?: "磁力资源"
        MagnetReleasesSheet(
            workTitle = workTitle,
            state = uiState.magnetSheet,
            titleVariants = vm.availableTitleVariants(),
            episodeOffset = uiState.episodeOffset,
            onQueryChange = { vm.updateMagnetQuery(it) },
            onSubmitQuery = { vm.submitMagnetQuery() },
            onRefresh = { vm.refreshMagnetSearch() },
            onPickTitleVariant = { vm.pickMagnetTitleVariant(it) },
            onSelectSubtitleFilter = { vm.selectMagnetSubtitleFilter(it) },
            onSelectFansub = { vm.selectMagnetFansub(it) },
            onPlayMagnet = { row ->
                vm.playMagnetItem(row) { fileId, title, ep, pos ->
                    showMagnetSheet = false
                    onPlayEpisode(fileId, title, ep, pos)
                }
            },
            onSelectTorrentFile = { file ->
                vm.selectMagnetTorrentFile(file) { fileId, title, ep, pos ->
                    showMagnetSheet = false
                    onPlayEpisode(fileId, title, ep, pos)
                }
            },
            onCancelTorrentSelection = { vm.cancelMagnetTorrentSelection() },
            onDownloadMagnet = { vm.downloadMagnetItem(it) },
            onCopyMagnet = { msg -> vm.showToast(msg) },
            onOpenTorrents = {
                if (uiState.magnetSheet.pendingTorrentItem != null) {
                    vm.cancelMagnetTorrentSelection()
                }
                showMagnetSheet = false
                onOpenTorrents()
            },
            onDismiss = {
                if (uiState.magnetSheet.pendingTorrentItem != null) {
                    vm.cancelMagnetTorrentSelection()
                }
                showMagnetSheet = false
            },
        )
    }

    // 07 Associate Work Sheet (built-in fallback when caller does not override onRequestAssociate)
    val associateCluster = uiState.cluster
    if (showAssociateSheet && associateCluster != null) {
        AssociateWorkSheet(
            apiClient = apiClient,
            clusterKey = associateCluster.clusterKey,
            clusterTitle = associateCluster.title,
            episodeCount = associateCluster.episodeCount,
            currentAnilistId = associateCluster.association?.anilistId ?: associateCluster.matched?.anilistId,
            currentAssociationMode = associateCluster.association?.mode,
            onAssociated = {
                showAssociateSheet = false
                vm.refresh()
            },
            onDismiss = { showAssociateSheet = false },
        )
    }
}

@Composable
private fun AiringCountdownPill(
    text: String,
    dotColor: Color,
    bgColor: Color,
) {
    val transition = rememberInfiniteTransition(label = "airingDot")
    val dotAlpha by transition.animateFloat(
        initialValue = 0.40f,
        targetValue = 1.0f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1200),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "airingDotAlpha",
    )

    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(NagareRadius.full))
            .background(bgColor)
            .padding(horizontal = 10.dp, vertical = 5.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Box(
            modifier = Modifier
                .size(7.dp)
                .clip(CircleShape)
                .background(dotColor.copy(alpha = dotAlpha)),
        )
        Text(
            text = text,
            style = NagareTextStyles.caption,
            color = NagareColor.text,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun HeroActionRow(
    anilistId: Int,
    primaryEpisode: DetailEpisodeRow?,
    paletteTone: Color,
    paletteOnSolid: Color,
    watchlistStatus: String?,
    watchlistEpisode: Int,
    totalEpisodes: Int?,
    hasTrailer: Boolean,
    canAssociateLocal: Boolean,
    onPlayPrimary: (DetailEpisodeRow) -> Unit,
    onRequestAssociate: () -> Unit,
    onOpenWatchlist: () -> Unit,
    onOpenMagnet: () -> Unit,
    onOpenTrailer: () -> Unit,
) {
    FlowRow(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
        itemVerticalAlignment = Alignment.CenterVertically,
    ) {
        if (anilistId == 0) {
            // Pure local unassociated work: primary solid button is "认作品" when available
            if (canAssociateLocal) {
                Button(
                    onClick = onRequestAssociate,
                    modifier = Modifier.defaultMinSize(minHeight = 46.dp),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = paletteTone,
                        contentColor = paletteOnSolid,
                    ),
                    contentPadding = PaddingValues(horizontal = 18.dp, vertical = 10.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Link,
                        contentDescription = null,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = "认作品",
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    )
                }
                if (primaryEpisode != null) {
                    val label = formatPrimaryPlayLabel(primaryEpisode)
                    HeroGlassActionButton(
                        text = label,
                        icon = Icons.Rounded.PlayArrow,
                        heavy = true,
                        onClick = { onPlayPrimary(primaryEpisode) },
                    )
                }
            } else if (primaryEpisode != null) {
                val label = formatPrimaryPlayLabel(primaryEpisode)
                Button(
                    onClick = { onPlayPrimary(primaryEpisode) },
                    modifier = Modifier.defaultMinSize(minHeight = 46.dp),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = paletteTone,
                        contentColor = paletteOnSolid,
                    ),
                    contentPadding = PaddingValues(horizontal = 18.dp, vertical = 10.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.PlayArrow,
                        contentDescription = null,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = label,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    )
                }
            }
            return@FlowRow
        }

        // 1. Unique solid primary button (Poster Tone + Dark Text)
        if (primaryEpisode != null) {
            val label = formatPrimaryPlayLabel(primaryEpisode)
            Button(
                onClick = { onPlayPrimary(primaryEpisode) },
                modifier = Modifier.defaultMinSize(minHeight = 46.dp),
                shape = RoundedCornerShape(NagareRadius.sm),
                colors = ButtonDefaults.buttonColors(
                    containerColor = paletteTone,
                    contentColor = paletteOnSolid,
                ),
                contentPadding = PaddingValues(horizontal = 18.dp, vertical = 10.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.PlayArrow,
                    contentDescription = null,
                    modifier = Modifier.size(18.dp),
                )
                Spacer(Modifier.width(6.dp))
                Text(
                    text = label,
                    style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    maxLines = 1,
                )
            }
        }

        // 2. Glass-heavy Watchlist button
        val inList = watchlistStatus != null
        val watchlistLabel = if (inList) {
            val statusName = DetailViewModel.formatWatchlistStatusLabel(watchlistStatus)
            val progressText = when {
                totalEpisodes != null && totalEpisodes > 0 -> " · $watchlistEpisode/$totalEpisodes"
                watchlistEpisode > 0 -> " · 第${watchlistEpisode}集"
                else -> ""
            }
            "$statusName$progressText ▾"
        } else {
            "加入追番"
        }
        HeroGlassActionButton(
            text = watchlistLabel,
            icon = if (inList) Icons.Rounded.Bookmark else Icons.Rounded.BookmarkBorder,
            heavy = true,
            onClick = onOpenWatchlist,
        )

        // 3. Glass-light tool buttons (Magnet + Trailer)
        HeroGlassActionButton(
            text = "磁力",
            icon = Icons.Rounded.Download,
            heavy = false,
            onClick = onOpenMagnet,
        )

        if (hasTrailer) {
            HeroGlassActionButton(
                text = "预告片",
                icon = Icons.Rounded.PlayCircle,
                heavy = false,
                onClick = onOpenTrailer,
            )
        }
    }
}

@Composable
private fun HeroGlassActionButton(
    text: String,
    icon: ImageVector,
    heavy: Boolean,
    onClick: () -> Unit,
) {
    val bg = if (heavy) NagareColor.glassHeavy else NagareColor.glassLight
    val stroke = if (heavy) NagareColor.glassHeavyBorder else NagareColor.glassLightBorder
    val fg = if (heavy) NagareColor.text else NagareColor.text.copy(alpha = 0.92f)
    val shape = RoundedCornerShape(NagareRadius.sm)

    Row(
        modifier = Modifier
            .defaultMinSize(minHeight = 46.dp)
            .clip(shape)
            .background(bg)
            .border(1.dp, stroke, shape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.Center,
    ) {
        Icon(
            imageVector = icon,
            contentDescription = null,
            tint = fg,
            modifier = Modifier.size(18.dp),
        )
        Spacer(Modifier.width(6.dp))
        Text(
            text = text,
            style = NagareTextStyles.label,
            color = fg,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun EpisodeSourceSwitcher(
    selected: DetailEpisodeTab,
    onSelect: (DetailEpisodeTab) -> Unit,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(NagareRadius.full)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.bgCard)
            .border(1.dp, NagareColor.separatorOpaque, shape)
            .padding(4.dp),
        horizontalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        DetailEpisodeTab.entries.forEach { tab ->
            val isSelected = selected == tab
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(if (isSelected) NagareColor.bgElevated else Color.Transparent)
                    .clickable(role = Role.Tab) { onSelect(tab) },
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = tab.label,
                    style = NagareTextStyles.label.copy(
                        fontWeight = if (isSelected) FontWeight.SemiBold else FontWeight.Normal,
                    ),
                    color = if (isSelected) NagareColor.text else NagareColor.textSecondary,
                )
            }
        }
    }
}

@Composable
private fun DetailEpisodeListItemRow(
    row: DetailEpisodeRow,
    canFindOnline: Boolean,
    onClickLocal: () -> Unit,
    onFindSource: () -> Unit,
) {
    val isMissing = row.isMissing
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .then(
                if (!isMissing) {
                    Modifier.clickable(onClick = onClickLocal)
                } else {
                    Modifier
                },
            )
            .padding(horizontal = 14.dp, vertical = 12.dp),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 38.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            // Right-aligned monospace episode number
            Text(
                text = Formatters.formatEpisodeNumber(row.episode),
                style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                color = if (isMissing || row.completed) NagareColor.textSecondary else NagareColor.text,
                textAlign = TextAlign.End,
                modifier = Modifier.width(30.dp),
            )

            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(3.dp),
            ) {
                Text(
                    text = row.title,
                    style = NagareTextStyles.label,
                    color = if (isMissing || row.completed) NagareColor.textSecondary else NagareColor.text,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = row.subtitle,
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    if (!isMissing && row.versionCount > 1) {
                        Row(
                            modifier = Modifier
                                .clip(RoundedCornerShape(NagareRadius.full))
                                .background(NagareColor.accentDim)
                                .padding(horizontal = 8.dp, vertical = 2.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            Text(
                                text = "${row.versionCount} 个本地版本",
                                style = NagareTextStyles.micro,
                                color = NagareColor.accent,
                            )
                            Icon(
                                imageVector = Icons.Rounded.ExpandMore,
                                contentDescription = null,
                                tint = NagareColor.accent,
                                modifier = Modifier.size(12.dp),
                            )
                        }
                    }
                }
            }

            if (isMissing) {
                if (canFindOnline && row.episode != null) {
                    Box(
                        modifier = Modifier
                            .defaultMinSize(minWidth = NagareLayout.touchMin, minHeight = NagareLayout.touchMin)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .clickable(role = Role.Button, onClick = onFindSource)
                            .padding(horizontal = 10.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = "找源",
                            style = NagareTextStyles.label,
                            color = NagareColor.accent,
                        )
                    }
                }
            } else if (row.completed) {
                Box(
                    modifier = Modifier
                        .size(22.dp)
                        .clip(CircleShape)
                        .background(NagareColor.successDim),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Check,
                        contentDescription = "已看完",
                        tint = NagareColor.success,
                        modifier = Modifier.size(14.dp),
                    )
                }
            } else {
                Box(
                    modifier = Modifier
                        .size(22.dp)
                        .clip(CircleShape)
                        .background(NagareColor.bgFill),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.PlayArrow,
                        contentDescription = "播放",
                        tint = NagareColor.textSecondary,
                        modifier = Modifier.size(14.dp),
                    )
                }
            }
        }

        if (!isMissing && row.progressFraction > 0.01f) {
            Spacer(Modifier.height(8.dp))
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(3.dp)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(Color.White.copy(alpha = 0.12f)),
            ) {
                Box(
                    modifier = Modifier
                        .fillMaxHeight()
                        .fillMaxWidth(row.progressFraction)
                        .background(NagareColor.accent),
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun WorkInfoSection(
    detail: AnimeDetailResponse,
    accentColor: Color,
    synopsisExpanded: Boolean,
    onToggleSynopsis: () -> Unit,
) {
    val description = detail.description?.trim().orEmpty()
    val foldable = description.length > SYNOPSIS_FOLD_CHARS
    val facts = remember(detail) {
        buildList {
            detail.startDate?.takeIf { it.isNotBlank() }?.let { add("首播日期" to it) }
            Formatters.formatSeasonLabel(detail.season, detail.year).takeIf { it.isNotBlank() }?.let { add("季番" to it) }
            if (detail.studios.isNotEmpty()) add("动画公司" to detail.studios.joinToString(" / "))
            formatSourceMaterial(detail.source)?.let { add("原作" to it) }
            detail.duration?.takeIf { it > 0 }?.let { add("单集时长" to "$it 分钟") }
            formatMediaFormat(detail.format)?.let { add("类型" to it) }
            detail.episodes?.takeIf { it > 0 }?.let { add("总集数" to "$it 集") }
            detail.titleNative?.takeIf { it.isNotBlank() }?.let { add("原名" to it) }
        }
    }

    if (description.isEmpty() && detail.genres.isEmpty() && facts.isEmpty()) return

    Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        NagareSectionHeader(
            title = "作品信息",
            accentBarColor = accentColor,
        )

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            if (description.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(
                        text = description,
                        style = NagareTextStyles.bodySm,
                        color = NagareColor.textSecondary,
                        maxLines = if (synopsisExpanded) Int.MAX_VALUE else 4,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (foldable) {
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(NagareRadius.sm))
                                .clickable(role = Role.Button, onClick = onToggleSynopsis)
                                .padding(vertical = 4.dp),
                        ) {
                            Text(
                                text = if (synopsisExpanded) "收起简介" else "展开简介",
                                style = NagareTextStyles.caption,
                                color = NagareColor.accent,
                            )
                        }
                    }
                }
            }

            if (detail.genres.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    detail.genres.forEach { genre ->
                        NagareStatusBadge(text = genre, tone = BadgeTone.NEUTRAL)
                    }
                }
            }

            if (facts.isNotEmpty()) {
                Surface(
                    shape = RoundedCornerShape(NagareRadius.lg),
                    color = NagareColor.bgCard,
                    border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                ) {
                    Column {
                        facts.chunked(2).forEachIndexed { rowIdx, pair ->
                            if (rowIdx > 0) {
                                HorizontalDivider(color = NagareColor.hairline)
                            }
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(horizontal = 14.dp, vertical = 10.dp),
                                horizontalArrangement = Arrangement.spacedBy(12.dp),
                            ) {
                                pair.forEach { (label, value) ->
                                    Column(
                                        modifier = Modifier.weight(1f),
                                        verticalArrangement = Arrangement.spacedBy(2.dp),
                                    ) {
                                        Text(
                                            text = label,
                                            style = NagareTextStyles.micro,
                                            color = NagareColor.textSecondary,
                                        )
                                        Text(
                                            text = value,
                                            style = NagareTextStyles.caption,
                                            color = NagareColor.text,
                                            maxLines = 2,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                    }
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
    }
}

@Composable
private fun CharactersShelf(
    characters: List<CharacterRef>,
    artUrl: (String) -> String,
    accentColor: Color,
) {
    Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        NagareSectionHeader(
            title = "角色与声优",
            subtitle = "${characters.size}",
            accentBarColor = accentColor,
        )
        LazyRow(
            contentPadding = PaddingValues(horizontal = NagareSpacing.md),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            items(
                items = characters,
                key = { "${it.name}_${it.actor.orEmpty()}_${it.role}" },
            ) { character ->
                CharacterPortraitCard(
                    character = character,
                    artUrl = artUrl,
                )
            }
        }
    }
}

@Composable
private fun CharacterPortraitCard(
    character: CharacterRef,
    artUrl: (String) -> String,
) {
    val cardShape = RoundedCornerShape(NagareRadius.md)
    Surface(
        modifier = Modifier.width(120.dp),
        shape = cardShape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(3f / 4f)
                    .background(NagareColor.bgElevated),
                contentAlignment = Alignment.Center,
            ) {
                val imgUrl = character.image.takeIf { it.isNotBlank() }?.let(artUrl)
                if (!imgUrl.isNullOrBlank()) {
                    AsyncImage(
                        model = imgUrl,
                        contentDescription = character.name,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize(),
                    )
                } else {
                    Icon(
                        imageVector = Icons.Rounded.Person,
                        contentDescription = null,
                        tint = NagareColor.textTertiary,
                        modifier = Modifier.size(28.dp),
                    )
                }

                val roleLabel = when (character.role.uppercase(Locale.US)) {
                    "MAIN" -> "主角"
                    "SUPPORTING" -> "配角"
                    else -> character.role
                }
                if (roleLabel.isNotBlank()) {
                    NagareStatusBadge(
                        text = roleLabel,
                        tone = if (character.role.equals("MAIN", ignoreCase = true)) BadgeTone.TEAL else BadgeTone.NEUTRAL,
                        onCover = true,
                        modifier = Modifier
                            .align(Alignment.TopStart)
                            .padding(6.dp),
                    )
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 8.dp, vertical = 8.dp),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                Text(
                    text = character.name,
                    style = NagareTextStyles.caption.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.text,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (!character.actor.isNullOrBlank()) {
                    Text(
                        text = "CV: ${character.actor}",
                        style = NagareTextStyles.micro,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

@Composable
private fun RelationsShelf(
    relations: List<RelationRef>,
    artUrl: (String) -> String,
    accentColor: Color,
    onOpenDetail: (Int) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        NagareSectionHeader(
            title = "关联作品",
            subtitle = "${relations.size}",
            accentBarColor = accentColor,
        )
        LazyRow(
            contentPadding = PaddingValues(horizontal = NagareSpacing.md),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            items(
                items = relations,
                key = { "${it.type}_${it.media.anilistId}" },
            ) { rel ->
                val relTone = Formatters.resolvePosterTone(rel.media.posterTones, rel.media.hue)
                val subtitle = buildList {
                    formatMediaFormat(rel.media.format)?.let { add(it) }
                    rel.media.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
                }.joinToString(" · ").ifBlank { null }

                NagarePosterCard(
                    title = rel.media.title,
                    coverUrl = rel.media.cover?.let(artUrl),
                    subtitle = subtitle,
                    badgeText = formatRelationType(rel.type),
                    badgeTone = BadgeTone.TEAL,
                    accentColor = relTone.tone,
                    coverBackground = relTone.toneFill,
                    onClick = { onOpenDetail(rel.media.anilistId) },
                    modifier = Modifier.width(128.dp),
                )
            }
        }
    }
}

private fun formatPrimaryPlayLabel(row: DetailEpisodeRow): String = when {
    row.positionSec > 1.0 && !row.completed ->
        row.episode?.let { "继续看第 $it 集" } ?: "继续播放"
    row.episode != null ->
        "播放第 ${row.episode} 集"
    else -> "开始播放"
}

private fun buildEpisodeSummarySubtitle(episodes: List<DetailEpisodeRow>): String? {
    if (episodes.isEmpty()) return null
    val localCount = episodes.count { !it.isMissing }
    val totalCount = episodes.size
    return if (totalCount > localCount) {
        "已入库 $localCount / $totalCount 集"
    } else {
        "$localCount 集"
    }
}

private fun formatMediaFormat(format: String?): String? = when (format?.uppercase(Locale.US)) {
    "TV" -> "TV"
    "TV_SHORT" -> "短篇动画"
    "MOVIE" -> "剧场版"
    "SPECIAL" -> "特别篇"
    "OVA" -> "OVA"
    "ONA" -> "网络动画"
    else -> format?.takeIf { it.isNotBlank() }
}

private fun formatSourceMaterial(source: String?): String? = when (source?.uppercase(Locale.US)) {
    "ORIGINAL" -> "原创"
    "MANGA" -> "漫画"
    "LIGHT_NOVEL" -> "轻小说"
    "NOVEL" -> "小说"
    "VIDEO_GAME" -> "游戏"
    "VISUAL_NOVEL" -> "视觉小说"
    "WEB_NOVEL" -> "网络小说"
    "OTHER" -> "其他"
    else -> source?.takeIf { it.isNotBlank() }
}

private fun formatRelationType(type: String): String = when (type.uppercase(Locale.US)) {
    "PREQUEL" -> "前作"
    "SEQUEL" -> "续作"
    "SIDE_STORY" -> "番外"
    "ALTERNATIVE" -> "其他版本"
    "SUMMARY" -> "总集篇"
    "PARENT" -> "本篇"
    "SPIN_OFF" -> "衍生"
    "OTHER" -> "相关"
    else -> type
}
