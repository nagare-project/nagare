package com.nagare.app.ui.detail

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
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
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
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.PlayArrow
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
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCard
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagarePosterCard
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareSectionHeader
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.OfflineFreshnessBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val WatchlistStatuses = listOf(
    "watching" to "在看",
    "planned" to "想看",
    "completed" to "看过",
    "dropped" to "搁置",
)

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun DetailScreen(
    apiClient: NagareApiClient,
    anilistId: Int,
    clusterKey: String,
    onBack: () -> Unit,
    onOpenDetail: (Int) -> Unit,
    onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    modifier: Modifier = Modifier,
) {
    val vm: DetailViewModel = viewModel(
        key = "detail_${anilistId}_$clusterKey",
        factory = DetailViewModel.factory(apiClient, anilistId, clusterKey),
    )
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    var synopsisExpanded by remember { mutableStateOf(false) }

    LaunchedEffect(uiState.toastMessage) {
        val msg = uiState.toastMessage ?: return@LaunchedEffect
        snackbarHostState.showSnackbar(msg)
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
                    NagareShimmerBox(modifier = Modifier.fillMaxWidth().height(210.dp))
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

                LazyColumn(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(NagareColor.bg),
                    contentPadding = PaddingValues(bottom = NagareSpacing.xl),
                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
                ) {
                    // Hero backdrop + side-by-side 7:10 poster & title + primary play CTA
                    item(key = "hero") {
                        Box(modifier = Modifier.fillMaxWidth()) {
                            if (!bannerUrl.isNullOrBlank()) {
                                AsyncImage(
                                    model = bannerUrl,
                                    contentDescription = null,
                                    contentScale = ContentScale.Crop,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .height(270.dp),
                                )
                            }
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .height(270.dp)
                                    .background(
                                        Brush.verticalGradient(
                                            colors = listOf(
                                                Color.Black.copy(alpha = 0.45f),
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
                                NagareCircleIconButton(
                                    icon = Icons.AutoMirrored.Rounded.ArrowBack,
                                    contentDescription = "返回",
                                    onClick = onBack,
                                    containerColor = NagareColor.badgeScrim,
                                )

                                // Side-by-side 7:10 poster + metadata (DESIGN.md mobile rule)
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                                    verticalAlignment = Alignment.Bottom,
                                ) {
                                    Box(
                                        modifier = Modifier
                                            .width(108.dp)
                                            .aspectRatio(7f / 10f)
                                            .clip(RoundedCornerShape(NagareRadius.md))
                                            .background(palette.toneFill)
                                            .border(
                                                1.dp,
                                                Color.White.copy(alpha = 0.08f),
                                                RoundedCornerShape(NagareRadius.md),
                                            ),
                                    ) {
                                        if (!coverUrl.isNullOrBlank()) {
                                            AsyncImage(
                                                model = coverUrl,
                                                contentDescription = null,
                                                contentScale = ContentScale.Crop,
                                                modifier = Modifier.fillMaxSize(),
                                            )
                                        }
                                    }

                                    Column(
                                        modifier = Modifier.weight(1f),
                                        verticalArrangement = Arrangement.spacedBy(6.dp),
                                    ) {
                                        detail?.titleRomaji?.takeIf { it.isNotBlank() }?.let { romaji ->
                                            Text(
                                                text = romaji.uppercase(),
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
                                        Row(
                                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                        ) {
                                            Formatters.formatScore(detail?.bangumiScore, detail?.score)?.let { sc ->
                                                Text(
                                                    text = "★ $sc",
                                                    style = NagareTextStyles.monoLabel,
                                                    color = palette.tone,
                                                )
                                            }
                                            Formatters.formatStatusLabel(detail?.status)?.let { st ->
                                                NagareStatusBadge(
                                                    text = st,
                                                    tone = if (detail?.status == "RELEASING") BadgeTone.WARNING else BadgeTone.SUCCESS,
                                                )
                                            }
                                            val epCount = detail?.episodes ?: cluster?.episodeCount
                                            if (epCount != null && epCount > 0) {
                                                Text(
                                                    text = "$epCount 集",
                                                    style = NagareTextStyles.monoCaption,
                                                    color = NagareColor.textSecondary,
                                                )
                                            }
                                        }
                                        val seasonMeta = listOfNotNull(
                                            Formatters.formatSeasonLabel(detail?.season, detail?.year).takeIf { it.isNotBlank() },
                                            detail?.studios?.firstOrNull(),
                                        ).joinToString(" · ")
                                        if (seasonMeta.isNotBlank()) {
                                            Text(
                                                text = seasonMeta,
                                                style = NagareTextStyles.caption,
                                                color = NagareColor.textSecondary,
                                                maxLines = 1,
                                                overflow = TextOverflow.Ellipsis,
                                            )
                                        }
                                    }
                                }

                                // Primary Play CTA (unique solid button in posterTone per DESIGN.md)
                                val primaryEp = uiState.primaryEpisode
                                if (primaryEp != null) {
                                    val playLabel = when {
                                        primaryEp.positionSec > 1.0 && !primaryEp.completed ->
                                            primaryEp.episode?.let { "继续看第 $it 集" } ?: "继续播放"
                                        primaryEp.episode != null ->
                                            "播放第 ${primaryEp.episode} 集"
                                        else -> "开始播放"
                                    }
                                    NagarePrimaryButton(
                                        text = playLabel,
                                        leadingIcon = Icons.Rounded.PlayArrow,
                                        containerColor = palette.tone,
                                        contentColor = palette.onSolid,
                                        onClick = {
                                            onPlayEpisode(
                                                primaryEp.fileId,
                                                displayTitle,
                                                primaryEp.episode ?: 0,
                                                primaryEp.positionSec,
                                            )
                                        },
                                        modifier = Modifier.fillMaxWidth(),
                                    )
                                }
                            }
                        }
                    }

                    // Offline or degraded note
                    val bannerNote = uiState.freshnessBanner ?: uiState.catalogErrorNote
                    if (!bannerNote.isNullOrBlank()) {
                        item(key = "banner_note") {
                            OfflineFreshnessBanner(
                                message = bannerNote,
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                            )
                        }
                    }

                    // Watchlist status chips (for catalog items)
                    if (anilistId > 0) {
                        item(key = "watchlist_chips") {
                            Column(
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                verticalArrangement = Arrangement.spacedBy(8.dp),
                            ) {
                                Text(
                                    text = "追番状态",
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.textSecondary,
                                )
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    WatchlistStatuses.forEach { (code, label) ->
                                        val active = uiState.watchlistStatus.equals(code, ignoreCase = true)
                                        Box(
                                            modifier = Modifier
                                                .weight(1f)
                                                .height(NagareLayout.touchMin)
                                                .clip(RoundedCornerShape(NagareRadius.sm))
                                                .background(if (active) NagareColor.accentDim else NagareColor.bgFill)
                                                .border(
                                                    width = 1.dp,
                                                    color = if (active) NagareColor.accent else Color.Transparent,
                                                    shape = RoundedCornerShape(NagareRadius.sm),
                                                )
                                                .clickable(enabled = !uiState.updatingWatchlist) {
                                                    vm.setWatchlistStatus(code)
                                                },
                                            contentAlignment = Alignment.Center,
                                        ) {
                                            Text(
                                                text = label,
                                                style = NagareTextStyles.label,
                                                color = if (active) NagareColor.accent else NagareColor.textSecondary,
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // Synopsis + genres
                    if (!detail?.description.isNullOrBlank() || detail?.genres?.isNotEmpty() == true) {
                        item(key = "synopsis") {
                            Column(
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                verticalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                detail?.description?.takeIf { it.isNotBlank() }?.let { desc ->
                                    Text(
                                        text = desc,
                                        style = NagareTextStyles.bodySm,
                                        color = NagareColor.textSecondary,
                                        maxLines = if (synopsisExpanded) Int.MAX_VALUE else 4,
                                        overflow = TextOverflow.Ellipsis,
                                        modifier = Modifier.clickable { synopsisExpanded = !synopsisExpanded },
                                    )
                                }
                                if (detail?.genres?.isNotEmpty() == true) {
                                    FlowRow(
                                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                        verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                    ) {
                                        detail.genres.forEach { genre ->
                                            NagareStatusBadge(text = genre, tone = BadgeTone.NEUTRAL)
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // Local Episodes section
                    item(key = "episodes_header") {
                        NagareSectionHeader(
                            title = "本地剧集",
                            subtitle = if (uiState.episodes.isNotEmpty()) "${uiState.episodes.size} 集" else null,
                            accentBarColor = palette.tone,
                        )
                    }

                    if (uiState.episodes.isEmpty()) {
                        item(key = "no_local_episodes") {
                            NagareCard(
                                modifier = Modifier.padding(horizontal = NagareSpacing.md),
                            ) {
                                Text(
                                    text = "把这部番的文件放进媒体库就能播",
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
                                        EpisodeListItemRow(
                                            row = row,
                                            onClick = {
                                                onPlayEpisode(
                                                    row.fileId,
                                                    displayTitle,
                                                    row.episode ?: 0,
                                                    row.positionSec,
                                                )
                                            },
                                        )
                                    }
                                }
                            }
                        }
                    }

                    // Recommendations shelf
                    val recs = detail?.recommendations.orEmpty()
                    if (recs.isNotEmpty()) {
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
                                    items(recs, key = { it.anilistId }) { rec ->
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

@Composable
private fun EpisodeListItemRow(
    row: LocalEpisodeRow,
    onClick: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 12.dp),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 36.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            // Right-aligned monospace episode number per DESIGN.md
            Text(
                text = Formatters.formatEpisodeNumber(row.episode),
                style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                color = if (row.completed) NagareColor.textSecondary else NagareColor.text,
                textAlign = TextAlign.End,
                modifier = Modifier.width(28.dp),
            )

            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                Text(
                    text = row.title,
                    style = NagareTextStyles.label,
                    color = if (row.completed) NagareColor.textSecondary else NagareColor.text,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = row.subtitle,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            // Fixed 20x20 watched indicator so toggling watched never shifts row height
            if (row.completed) {
                Box(
                    modifier = Modifier
                        .size(20.dp)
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
                        .size(20.dp)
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

        if (row.progressFraction > 0.01f) {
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
