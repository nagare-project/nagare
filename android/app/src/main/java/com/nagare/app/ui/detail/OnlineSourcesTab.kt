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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.FormatListBulleted
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.GridView
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.nagare.app.data.EpisodeMetadata
import com.nagare.app.data.PluginSource
import com.nagare.app.data.SourceCandidate
import com.nagare.app.data.TorrentFile
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCard
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import kotlin.math.roundToInt

private const val MAX_INLINE_EPISODE_BUTTONS = 120
private const val GRID_COLUMNS = 5

@OptIn(ExperimentalLayoutApi::class, ExperimentalMaterial3Api::class)
@Composable
fun OnlineSourcesTab(
    state: OnlineSourcesUiState,
    airedCount: Int,
    isMovie: Boolean,
    episodeMetadata: List<EpisodeMetadata>,
    onToggleGridView: (Boolean) -> Unit,
    onManualInputChange: (String) -> Unit,
    onResolveEpisode: (Int) -> Unit,
    onStopSearch: () -> Unit,
    onPlayCandidate: (SourceCandidate) -> Unit,
    onCancelPlay: () -> Unit = {},
    onSelectTorrentFile: (TorrentFile) -> Unit,
    onDismissTorrentSelection: () -> Unit,
    onOpenSources: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val focusManager = LocalFocusManager.current
    val metaMap = remember(episodeMetadata) { episodeMetadata.associateBy { it.episode } }
    val episodeNumbers = remember(airedCount, isMovie) {
        if (isMovie) {
            listOf(1)
        } else {
            (1..airedCount.coerceAtMost(MAX_INLINE_EPISODE_BUTTONS)).toList()
        }
    }

    var errorsExpanded by remember { mutableStateOf(false) }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md),
        verticalArrangement = Arrangement.spacedBy(NagareSpacing.md),
    ) {
        // 1. Top toolbar
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            NagareStatusBadge(
                text = "自动匹配来源",
                tone = BadgeTone.TEAL,
            )

            Row(
                modifier = Modifier
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .background(NagareColor.bgFill)
                    .clickable(role = Role.Button, onClick = onOpenSources)
                    .padding(horizontal = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.Settings,
                    contentDescription = null,
                    tint = NagareColor.accent,
                    modifier = Modifier.size(16.dp),
                )
                Text(
                    text = "来源设置",
                    style = NagareTextStyles.caption,
                    color = NagareColor.accent,
                )
            }

            if (airedCount > 0) {
                Text(
                    text = "已播出 $airedCount 集",
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                )
            }

            Spacer(Modifier.width(4.dp))

            // Grid / List toggle
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .background(NagareColor.bgCard)
                    .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.sm)),
            ) {
                Box(
                    modifier = Modifier
                        .size(NagareLayout.touchMin)
                        .background(if (state.gridView) NagareColor.accentDim else Color.Transparent)
                        .clickable { onToggleGridView(true) },
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.GridView,
                        contentDescription = "网格视图",
                        tint = if (state.gridView) NagareColor.accent else NagareColor.textSecondary,
                        modifier = Modifier.size(18.dp),
                    )
                }
                Box(
                    modifier = Modifier
                        .size(NagareLayout.touchMin)
                        .background(if (!state.gridView) NagareColor.accentDim else Color.Transparent)
                        .clickable { onToggleGridView(false) },
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.AutoMirrored.Rounded.FormatListBulleted,
                        contentDescription = "列表视图",
                        tint = if (!state.gridView) NagareColor.accent else NagareColor.textSecondary,
                        modifier = Modifier.size(18.dp),
                    )
                }
            }
        }

        // 2. Manual episode input + Lookup + Stop
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Surface(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = NagareLayout.touchMin),
                shape = RoundedCornerShape(NagareRadius.sm),
                color = NagareColor.bgElevated,
                border = BorderStroke(1.dp, NagareColor.separatorOpaque),
            ) {
                Row(
                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "指定其他集",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                    BasicTextField(
                        value = state.manualEpisodeInput,
                        onValueChange = onManualInputChange,
                        singleLine = true,
                        textStyle = NagareTextStyles.monoLabel.copy(color = NagareColor.text),
                        cursorBrush = SolidColor(NagareColor.accent),
                        keyboardOptions = KeyboardOptions(
                            keyboardType = KeyboardType.Number,
                            imeAction = ImeAction.Search,
                        ),
                        keyboardActions = KeyboardActions(
                            onSearch = {
                                focusManager.clearFocus()
                                state.manualEpisodeInput.toIntOrNull()?.takeIf { it > 0 }?.let(onResolveEpisode)
                            },
                        ),
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            NagarePrimaryButton(
                text = "查找",
                enabled = (state.manualEpisodeInput.toIntOrNull() ?: 0) > 0,
                onClick = {
                    focusManager.clearFocus()
                    state.manualEpisodeInput.toIntOrNull()?.takeIf { it > 0 }?.let(onResolveEpisode)
                },
            )

            if (state.searching) {
                NagareGhostButton(
                    text = "停止",
                    leadingIcon = Icons.Rounded.Stop,
                    onClick = onStopSearch,
                )
            }
        }

        // 3. Streaming results section (shown once a resolve has been triggered)
        if (state.selectedEpisode != null) {
            OnlineCandidateResultsCard(
                selectedEpisode = state.selectedEpisode,
                episodeTitle = metaMap[state.selectedEpisode]?.title,
                state = state,
                errorsExpanded = errorsExpanded,
                onToggleErrors = { errorsExpanded = !errorsExpanded },
                onStopSearch = onStopSearch,
                onPlayCandidate = onPlayCandidate,
                onCancelPlay = onCancelPlay,
                onOpenSources = onOpenSources,
            )
        }

        // 4. Episode selection grid / list
        if (episodeNumbers.isNotEmpty()) {
            if (state.gridView) {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    episodeNumbers.chunked(GRID_COLUMNS).forEach { rowEps ->
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            rowEps.forEach { ep ->
                                val selected = state.selectedEpisode == ep
                                Box(
                                    modifier = Modifier
                                        .weight(1f)
                                        .defaultMinSize(minWidth = 48.dp, minHeight = NagareLayout.touchMin)
                                        .clip(RoundedCornerShape(NagareRadius.sm))
                                        .background(if (selected) NagareColor.accentFill else NagareColor.bgCard)
                                        .border(
                                            width = 1.dp,
                                            color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                                            shape = RoundedCornerShape(NagareRadius.sm),
                                        )
                                        .clickable(role = Role.Button) { onResolveEpisode(ep) },
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = if (isMovie) "正片" else Formatters.formatEpisodeNumber(ep),
                                        style = NagareTextStyles.monoLabel.copy(
                                            fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium,
                                        ),
                                        color = if (selected) NagareColor.text else NagareColor.textSecondary,
                                        textAlign = TextAlign.Center,
                                    )
                                }
                            }
                            repeat(GRID_COLUMNS - rowEps.size) {
                                Spacer(Modifier.weight(1f))
                            }
                        }
                    }
                }
            } else {
                Surface(
                    shape = RoundedCornerShape(NagareRadius.lg),
                    color = NagareColor.bgCard,
                    border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                ) {
                    Column {
                        episodeNumbers.forEachIndexed { idx, ep ->
                            if (idx > 0) {
                                HorizontalDivider(color = NagareColor.hairline)
                            }
                            val meta = metaMap[ep]
                            val selected = state.selectedEpisode == ep
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                                    .background(if (selected) NagareColor.accentDim else Color.Transparent)
                                    .clickable(role = Role.Button) { onResolveEpisode(ep) }
                                    .padding(horizontal = 14.dp, vertical = 10.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(12.dp),
                            ) {
                                Text(
                                    text = if (isMovie) "正片" else Formatters.formatEpisodeNumber(ep),
                                    style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                                    color = if (selected) NagareColor.accent else NagareColor.text,
                                    textAlign = TextAlign.End,
                                    modifier = Modifier.width(32.dp),
                                )
                                Column(modifier = Modifier.weight(1f)) {
                                    Text(
                                        text = meta?.title?.takeIf { it.isNotBlank() } ?: "第 $ep 集",
                                        style = NagareTextStyles.label,
                                        color = NagareColor.text,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    meta?.duration?.takeIf { it > 0 }?.let { dur ->
                                        Text(
                                            text = "$dur 分钟",
                                            style = NagareTextStyles.caption,
                                            color = NagareColor.textSecondary,
                                        )
                                    }
                                }
                                Icon(
                                    imageVector = Icons.Rounded.PlayArrow,
                                    contentDescription = "查找第 $ep 集",
                                    tint = if (selected) NagareColor.accent else NagareColor.textSecondary,
                                    modifier = Modifier.size(18.dp),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    // Multi-file BT selection sheet when clicking a torrent candidate returns needSelection = true
    if (state.pendingTorrentCandidate != null) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
        ModalBottomSheet(
            onDismissRequest = onDismissTorrentSelection,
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
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = "选择种子内的视频文件",
                        style = NagareTextStyles.h3,
                        color = NagareColor.text,
                    )
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Close,
                        contentDescription = "取消",
                        onClick = onDismissTorrentSelection,
                    )
                }

                if (state.pendingTorrentFiles.isEmpty()) {
                    NagareEmptyState(
                        title = "没有可选视频文件",
                        description = "该 BT 候选内没有可播放的视频文件。",
                    )
                } else {
                    LazyColumn(
                        modifier = Modifier
                            .fillMaxWidth()
                            .heightIn(max = 320.dp),
                    ) {
                        items(state.pendingTorrentFiles, key = { it.index }) { file ->
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .defaultMinSize(minHeight = 48.dp)
                                    .clickable(enabled = state.startingCandidateId == null) {
                                        onSelectTorrentFile(file)
                                    }
                                    .padding(vertical = 10.dp, horizontal = 6.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                file.episode?.takeIf { it > 0 }?.let { ep ->
                                    NagareStatusBadge(
                                        text = "第 ${Formatters.formatEpisodeNumber(ep)} 集",
                                        tone = BadgeTone.TEAL,
                                        mono = true,
                                    )
                                }
                                Text(
                                    text = file.name,
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.text,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                    modifier = Modifier.weight(1f),
                                )
                                if (file.sizeBytes > 0L) {
                                    Text(
                                        text = Formatters.formatBytes(file.sizeBytes),
                                        style = NagareTextStyles.monoCaption,
                                        color = NagareColor.textSecondary,
                                    )
                                }
                            }
                            HorizontalDivider(color = NagareColor.hairline)
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OnlineCandidateResultsCard(
    selectedEpisode: Int,
    episodeTitle: String?,
    state: OnlineSourcesUiState,
    errorsExpanded: Boolean,
    onToggleErrors: () -> Unit,
    onStopSearch: () -> Unit,
    onPlayCandidate: (SourceCandidate) -> Unit,
    onCancelPlay: () -> Unit,
    onOpenSources: () -> Unit,
) {
    NagareCard {
        Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = buildString {
                            append("第 $selectedEpisode 集")
                            if (!episodeTitle.isNullOrBlank()) append(" · $episodeTitle")
                        },
                        style = NagareTextStyles.h3,
                        color = NagareColor.text,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = when {
                            state.searching -> "正在查找候选 · 已收到 ${state.candidates.size} 条"
                            state.pluginUnavailable -> "来源插件尚未启用或未就绪"
                            state.candidates.isEmpty() -> "未找到可播放候选"
                            else -> "共 ${state.candidates.size} 条候选（按优先级排序）"
                        },
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                }

                if (state.searching) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(16.dp),
                            strokeWidth = 2.dp,
                            color = NagareColor.accent,
                        )
                        Box(
                            modifier = Modifier
                                .defaultMinSize(minHeight = 36.dp)
                                .clip(RoundedCornerShape(NagareRadius.sm))
                                .background(NagareColor.bgFill)
                                .clickable(role = Role.Button, onClick = onStopSearch)
                                .padding(horizontal = 10.dp, vertical = 6.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "停止",
                                style = NagareTextStyles.caption,
                                color = NagareColor.accent,
                            )
                        }
                    }
                }
            }

            // 503 / Error prompt with "前往来源设置" button
            if (state.pluginUnavailable || (!state.errorMessage.isNullOrBlank() && state.candidates.isEmpty())) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(NagareRadius.md))
                        .background(NagareColor.errorDim)
                        .border(1.dp, NagareColor.error.copy(alpha = 0.35f), RoundedCornerShape(NagareRadius.md))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = state.errorMessage ?: "来源插件尚未启用（503），请先到来源设置配置并启用插件。",
                        style = NagareTextStyles.bodySm,
                        color = NagareColor.error,
                    )
                    NagareGhostButton(
                        text = "前往来源设置",
                        leadingIcon = Icons.Rounded.Settings,
                        onClick = onOpenSources,
                    )
                }
            }

            // Collapsible per-source error list
            if (state.sourceErrors.isNotEmpty()) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(NagareColor.bgFill)
                        .clickable { onToggleErrors() }
                        .padding(horizontal = 10.dp, vertical = 8.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "${state.sourceErrors.size} 个来源查找失败",
                            style = NagareTextStyles.caption,
                            color = NagareColor.warning,
                        )
                        Icon(
                            imageVector = if (errorsExpanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                            contentDescription = null,
                            tint = NagareColor.textSecondary,
                            modifier = Modifier.size(16.dp),
                        )
                    }
                    if (errorsExpanded) {
                        Spacer(Modifier.height(6.dp))
                        state.sourceErrors.forEach { errText ->
                            Text(
                                text = errText,
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }
                }
            }

            // Candidate list
            if (state.candidates.isNotEmpty()) {
                Column {
                    state.candidates.forEachIndexed { idx, candidate ->
                        if (idx > 0) {
                            HorizontalDivider(color = NagareColor.hairline)
                        }
                        OnlineCandidateRow(
                            candidate = candidate,
                            pluginSources = state.pluginSources,
                            starting = state.startingCandidateId == candidate.id,
                            busyAny = state.startingCandidateId != null,
                            onPlay = { onPlayCandidate(candidate) },
                            onCancelPlay = onCancelPlay,
                        )
                    }
                }
            } else if (!state.searching && !state.pluginUnavailable && state.errorMessage == null) {
                Text(
                    text = "没有找到该集的在线或 BT 候选，可尝试调整「来源设置」或打开「磁力资源」。",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textSecondary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OnlineCandidateRow(
    candidate: SourceCandidate,
    pluginSources: List<PluginSource>,
    starting: Boolean,
    busyAny: Boolean,
    onPlay: () -> Unit,
    onCancelPlay: () -> Unit,
) {
    val isTorrent = candidate.transport.type.equals("torrent", ignoreCase = true)
    val sourceName = pluginSources.firstOrNull { it.id == candidate.sourceId }?.name ?: candidate.sourceId
    val primaryLabel = if (isTorrent) {
        candidate.metadata.fansub?.takeIf { it.isNotBlank() } ?: sourceName
    } else {
        listOfNotNull(
            sourceName,
            candidate.metadata.channel?.takeIf { it.isNotBlank() },
        ).joinToString(" · ")
    }
    val hasChineseSub = DetailViewModel.candidateChineseScore(candidate) == 2

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                NagareStatusBadge(
                    text = if (isTorrent) "BT 候选" else "在线直连",
                    tone = if (isTorrent) BadgeTone.WARNING else BadgeTone.TEAL,
                )
                candidate.metadata.resolution?.takeIf { it.isNotBlank() }?.let { res ->
                    NagareStatusBadge(
                        text = res,
                        tone = BadgeTone.NEUTRAL,
                        mono = true,
                    )
                }
                if (hasChineseSub) {
                    NagareStatusBadge(
                        text = "中字",
                        tone = BadgeTone.ACCENT,
                    )
                }
            }

            Text(
                text = primaryLabel,
                style = NagareTextStyles.label,
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )

            val metaParts = buildList {
                if (isTorrent && !candidate.metadata.fansub.isNullOrBlank()) {
                    add(sourceName)
                }
                if (candidate.metadata.subtitleLanguages.isNotEmpty()) {
                    add(candidate.metadata.subtitleLanguages.joinToString("/"))
                }
                candidate.metadata.sizeBytes?.takeIf { it > 0L }?.let { size ->
                    add(Formatters.formatBytes(size))
                }
                candidate.metadata.seeders?.let { seeders ->
                    add("$seeders 做种")
                }
                add("${(candidate.matchConfidence * 100.0).roundToInt()}% 匹配")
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

        Button(
            onClick = if (starting) onCancelPlay else onPlay,
            enabled = starting || !busyAny,
            modifier = Modifier
                .defaultMinSize(minHeight = NagareLayout.touchMin)
                .alpha(if (!busyAny || starting) 1f else 0.45f),
            shape = RoundedCornerShape(NagareRadius.sm),
            colors = ButtonDefaults.buttonColors(
                containerColor = if (starting) NagareColor.bgFill else NagareColor.accentFill,
                contentColor = if (starting) NagareColor.error else NagareColor.text,
                disabledContainerColor = NagareColor.accentFill,
                disabledContentColor = NagareColor.text,
            ),
            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 10.dp),
        ) {
            if (starting) {
                CircularProgressIndicator(
                    modifier = Modifier.size(15.dp),
                    strokeWidth = 2.dp,
                    color = NagareColor.error,
                )
            } else {
                Icon(
                    imageVector = Icons.Rounded.PlayArrow,
                    contentDescription = null,
                    modifier = Modifier.size(16.dp),
                )
            }
            Spacer(Modifier.width(4.dp))
            Text(
                text = if (starting) "取消" else "播放",
                style = NagareTextStyles.label,
            )
        }
    }
}
