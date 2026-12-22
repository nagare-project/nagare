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
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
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
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.nagare.app.data.EpisodeOffsetResponse
import com.nagare.app.data.TorrentFile
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun MagnetReleasesSheet(
    workTitle: String,
    state: MagnetSheetUiState,
    titleVariants: List<MagnetTitleVariant>,
    episodeOffset: EpisodeOffsetResponse?,
    onQueryChange: (String) -> Unit,
    onSubmitQuery: () -> Unit,
    onRefresh: () -> Unit,
    onPickTitleVariant: (MagnetTitleVariantKind) -> Unit,
    onSelectSubtitleFilter: (MagnetSubtitleFilter) -> Unit,
    onSelectFansub: (String?) -> Unit,
    onPlayMagnet: (MagnetRowItem) -> Unit,
    onCancelPlayMagnet: () -> Unit = {},
    onSelectTorrentFile: (TorrentFile) -> Unit,
    onCancelTorrentSelection: () -> Unit,
    onDownloadMagnet: (MagnetRowItem) -> Unit,
    onCopyMagnet: (String) -> Unit,
    onOpenTorrents: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val clipboardManager = LocalClipboardManager.current
    val focusManager = LocalFocusManager.current

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgCard,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = {
            BottomSheetDefaults.DragHandle(color = NagareColor.separator)
        },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .fillMaxHeight(0.92f)
                .navigationBarsPadding(),
        ) {
            // Top bar: title + work subtitle + refresh + close
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.xs),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = "磁力资源",
                            style = NagareTextStyles.h2,
                            color = NagareColor.text,
                        )
                        if (state.allRows.isNotEmpty() || state.isSearching) {
                            Text(
                                text = buildString {
                                    append("${state.filteredRows.size} / ${state.allRows.size} 条")
                                    if (state.isSearching) append(" · 搜索中…")
                                },
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }
                    Text(
                        text = workTitle,
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }

                NagareCircleIconButton(
                    icon = Icons.Rounded.Refresh,
                    contentDescription = "刷新磁力搜索",
                    onClick = onRefresh,
                )
                NagareCircleIconButton(
                    icon = Icons.Rounded.Close,
                    contentDescription = "关闭磁力抽屉",
                    onClick = onDismiss,
                )
            }

            // Nested multi-file torrent selector panel when startTorrentPlay returns needSelection = true
            val pendingItem = state.pendingTorrentItem
            if (pendingItem != null) {
                MagnetTorrentFilePickerPanel(
                    torrentTitle = pendingItem.title,
                    files = state.pendingTorrentFiles,
                    starting = state.startingMagnetKey != null,
                    onBack = onCancelTorrentSelection,
                    onSelectFile = onSelectTorrentFile,
                    modifier = Modifier.weight(1f),
                )
            } else {
            // Search keyword input + title language variants + subtitle & fansub filters
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                // Keyword fine-tuning box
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
                            Icon(
                                imageVector = Icons.Rounded.Search,
                                contentDescription = null,
                                tint = NagareColor.textSecondary,
                                modifier = Modifier.size(18.dp),
                            )
                            Box(modifier = Modifier.weight(1f)) {
                                if (state.query.isEmpty()) {
                                    Text(
                                        text = workTitle.ifBlank { "输入关键词微调磁力搜索…" },
                                        style = NagareTextStyles.bodySm,
                                        color = NagareColor.textTertiary,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                                BasicTextField(
                                    value = state.query,
                                    onValueChange = onQueryChange,
                                    singleLine = true,
                                    textStyle = NagareTextStyles.bodySm.copy(color = NagareColor.text),
                                    cursorBrush = SolidColor(NagareColor.accent),
                                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                                    keyboardActions = KeyboardActions(
                                        onSearch = {
                                            focusManager.clearFocus()
                                            onSubmitQuery()
                                        },
                                    ),
                                    modifier = Modifier.fillMaxWidth(),
                                )
                            }
                            if (state.query.isNotEmpty()) {
                                Box(
                                    modifier = Modifier
                                        .size(24.dp)
                                        .clip(RoundedCornerShape(NagareRadius.full))
                                        .clickable {
                                            onQueryChange("")
                                            onPickTitleVariant(MagnetTitleVariantKind.ALL)
                                        },
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Icon(
                                        imageVector = Icons.Rounded.Close,
                                        contentDescription = "清除关键词",
                                        tint = NagareColor.textSecondary,
                                        modifier = Modifier.size(16.dp),
                                    )
                                }
                            }
                        }
                    }

                    Button(
                        onClick = {
                            focusManager.clearFocus()
                            onSubmitQuery()
                        },
                        modifier = Modifier.defaultMinSize(minHeight = NagareLayout.touchMin),
                        shape = RoundedCornerShape(NagareRadius.sm),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = NagareColor.accentFill,
                            contentColor = NagareColor.text,
                        ),
                        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 10.dp),
                    ) {
                        Text(
                            text = "搜索",
                            style = NagareTextStyles.label,
                        )
                    }
                }

                // Title language pills
                if (titleVariants.isNotEmpty()) {
                    LazyRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        item(key = "variant_all") {
                            FilterPillChip(
                                label = MagnetTitleVariantKind.ALL.label,
                                selected = state.activeVariant == MagnetTitleVariantKind.ALL,
                                onClick = { onPickTitleVariant(MagnetTitleVariantKind.ALL) },
                            )
                        }
                        items(titleVariants, key = { it.kind.name }) { variant ->
                            FilterPillChip(
                                label = variant.kind.label,
                                selected = state.activeVariant == variant.kind,
                                onClick = { onPickTitleVariant(variant.kind) },
                            )
                        }
                    }
                }

                // Subtitle script pills
                LazyRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    items(MagnetSubtitleFilter.entries, key = { it.name }) { filter ->
                        FilterPillChip(
                            label = filter.label,
                            selected = state.subtitleFilter == filter,
                            onClick = { onSelectSubtitleFilter(filter) },
                        )
                    }
                }

                // Dynamic fansub strip
                if (state.fansubOptions.size > 1) {
                    LazyRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        items(state.fansubOptions, key = { it.first ?: "__all__" }) { (fansub, count) ->
                            val label = "${DetailViewModel.fansubDisplayName(fansub)} · $count"
                            FilterPillChip(
                                label = label,
                                selected = state.selectedFansub == fansub,
                                onClick = { onSelectFansub(fansub) },
                            )
                        }
                    }
                }

                // Cross-season episode offset hint (teal tint)
                if (episodeOffset != null && episodeOffset.known && episodeOffset.offset > 0) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .background(NagareColor.tealDim)
                            .border(1.dp, NagareColor.teal.copy(alpha = 0.3f), RoundedCornerShape(NagareRadius.sm))
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "跨季集号换算：前作累计 ${episodeOffset.offset} 集，已自动对应本季集号",
                            style = NagareTextStyles.caption,
                            color = NagareColor.teal,
                        )
                    }
                }

                // Downloaded quick shortcut notice
                if (state.downloadedKeys.isNotEmpty()) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .background(NagareColor.successDim)
                            .border(1.dp, NagareColor.success.copy(alpha = 0.35f), RoundedCornerShape(NagareRadius.sm))
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "已加入 ${state.downloadedKeys.size} 项下载任务",
                            style = NagareTextStyles.caption,
                            color = NagareColor.success,
                        )
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(NagareRadius.sm))
                                .clickable(role = Role.Button, onClick = onOpenTorrents)
                                .padding(horizontal = 8.dp, vertical = 4.dp),
                        ) {
                            Text(
                                text = "查看下载 →",
                                style = NagareTextStyles.caption.copy(fontWeight = FontWeight.SemiBold),
                                color = NagareColor.accentOnElevated,
                            )
                        }
                    }
                }
            }

            HorizontalDivider(color = NagareColor.hairline)

            // Body list
            Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                when {
                    state.isSearching && state.allRows.isEmpty() -> {
                        LazyColumn(
                            contentPadding = PaddingValues(NagareSpacing.md),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            items(5) {
                                NagareShimmerBox(
                                    modifier = Modifier.fillMaxWidth().height(112.dp),
                                    cornerRadius = NagareRadius.md,
                                )
                            }
                        }
                    }

                    state.errorMessage != null && state.allRows.isEmpty() -> {
                        NagareErrorState(
                            message = state.errorMessage,
                            onRetry = onRefresh,
                        )
                    }

                    state.filteredRows.isEmpty() -> {
                        val hasFilter = state.subtitleFilter != MagnetSubtitleFilter.ALL || state.selectedFansub != null
                        NagareEmptyState(
                            title = if (hasFilter) "没有符合筛选条件的资源" else "未找到相关磁力资源",
                            description = if (hasFilter) "可以清空字幕或字幕组筛选条件查看全部结果。" else "可尝试切换标题语言或精简关键词后重新搜索。",
                            primaryLabel = if (hasFilter) "清空筛选" else "重试搜索",
                            onPrimaryClick = {
                                if (hasFilter) {
                                    onSelectSubtitleFilter(MagnetSubtitleFilter.ALL)
                                    onSelectFansub(null)
                                } else {
                                    onRefresh()
                                }
                            },
                        )
                    }

                    else -> {
                        LazyColumn(
                            contentPadding = PaddingValues(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            items(state.filteredRows, key = { it.key }) { row ->
                                val isStarting = state.startingMagnetKey == row.key
                                val isDownloading = row.key in state.downloadingKeys
                                val isDownloaded = row.key in state.downloadedKeys
                                MagnetReleaseCard(
                                    row = row,
                                    isStarting = isStarting,
                                    playEnabled = state.startingMagnetKey == null,
                                    isDownloading = isDownloading,
                                    isDownloaded = isDownloaded,
                                    onPlay = { onPlayMagnet(row) },
                                    onCancelPlay = onCancelPlayMagnet,
                                    onDownload = { onDownloadMagnet(row) },
                                    onCopy = {
                                        val link = row.item.magnet.ifBlank { row.item.torrentUrl.orEmpty() }
                                        if (link.isNotBlank()) {
                                            clipboardManager.setText(AnnotatedString(link))
                                            onCopyMagnet("已复制磁力链接")
                                        } else {
                                            onCopyMagnet("该条目没有可复制的磁力链接")
                                        }
                                    },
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

@Composable
private fun FilterPillChip(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .defaultMinSize(minHeight = 36.dp)
            .clip(RoundedCornerShape(NagareRadius.full))
            .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
            .border(
                width = 1.dp,
                color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                shape = RoundedCornerShape(NagareRadius.full),
            )
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 7.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = NagareTextStyles.caption.copy(
                fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal,
            ),
            color = if (selected) NagareColor.accentOnElevated else NagareColor.textSecondary,
            maxLines = 1,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun MagnetReleaseCard(
    row: MagnetRowItem,
    isStarting: Boolean,
    playEnabled: Boolean,
    isDownloading: Boolean,
    isDownloaded: Boolean,
    onPlay: () -> Unit,
    onCancelPlay: () -> Unit,
    onDownload: () -> Unit,
    onCopy: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(NagareRadius.md),
        color = NagareColor.bgElevated,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(12.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.Top,
            ) {
                row.episodeBadge?.let { badge ->
                    NagareStatusBadge(
                        text = badge,
                        tone = if (badge == "合集") BadgeTone.WARNING else BadgeTone.TEAL,
                        mono = badge != "合集",
                    )
                }
                Text(
                    text = row.displayTitle,
                    style = NagareTextStyles.label,
                    color = NagareColor.text,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
            }

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                NagareStatusBadge(text = row.sourceLabel, tone = BadgeTone.TEAL)
                if (row.fansub.isNotBlank()) {
                    NagareStatusBadge(text = row.fansub, tone = BadgeTone.NEUTRAL)
                }
                row.resolution?.let { res ->
                    NagareStatusBadge(text = res, tone = BadgeTone.NEUTRAL, mono = true)
                }
                row.subtitleTag?.let { sub ->
                    NagareStatusBadge(text = sub, tone = BadgeTone.ACCENT)
                }
                if (row.sizeText.isNotBlank()) {
                    Text(
                        text = row.sizeText,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
                row.item.seeders?.let { seeders ->
                    Text(
                        text = "$seeders 做种",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
                if (row.dateText.isNotBlank()) {
                    Text(
                        text = row.dateText,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
            }

            // Three touch action buttons (>=44dp)
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Button(
                    onClick = if (isStarting) onCancelPlay else onPlay,
                    enabled = isStarting || playEnabled,
                    modifier = Modifier
                        .weight(1f)
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .alpha(if (playEnabled || isStarting) 1f else 0.45f),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isStarting) NagareColor.bgFill else NagareColor.accentFill,
                        contentColor = if (isStarting) NagareColor.error else NagareColor.text,
                        disabledContainerColor = NagareColor.accentFill,
                        disabledContentColor = NagareColor.text,
                    ),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                ) {
                    if (isStarting) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(16.dp),
                            strokeWidth = 2.dp,
                            color = NagareColor.error,
                        )
                    } else {
                        Icon(
                            imageVector = Icons.Rounded.PlayArrow,
                            contentDescription = null,
                            modifier = Modifier.size(18.dp),
                        )
                    }
                    Spacer(Modifier.width(4.dp))
                    Text(
                        text = if (isStarting) "取消准备" else "边下边播",
                        style = NagareTextStyles.label,
                        maxLines = 1,
                    )
                }

                Button(
                    onClick = onDownload,
                    enabled = !isDownloading && !isDownloaded,
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .alpha(if (!isDownloading || isDownloaded) 1f else 0.5f),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isDownloaded) NagareColor.successDim else NagareColor.bgFill,
                        contentColor = if (isDownloaded) NagareColor.success else NagareColor.text,
                        disabledContainerColor = if (isDownloaded) NagareColor.successDim else NagareColor.bgFill,
                        disabledContentColor = if (isDownloaded) NagareColor.success else NagareColor.text,
                    ),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                ) {
                    Icon(
                        imageVector = if (isDownloaded) Icons.Rounded.Check else Icons.Rounded.Download,
                        contentDescription = null,
                        modifier = Modifier.size(17.dp),
                    )
                    Spacer(Modifier.width(4.dp))
                    Text(
                        text = when {
                            isDownloaded -> "✓ 已加入下载"
                            isDownloading -> "加入中…"
                            else -> "下载"
                        },
                        style = NagareTextStyles.label,
                        maxLines = 1,
                    )
                }

                NagareCircleIconButton(
                    icon = Icons.Rounded.ContentCopy,
                    contentDescription = "复制磁力",
                    onClick = onCopy,
                )
            }
        }
    }
}

@Composable
private fun MagnetTorrentFilePickerPanel(
    torrentTitle: String,
    files: List<TorrentFile>,
    starting: Boolean,
    onBack: () -> Unit,
    onSelectFile: (TorrentFile) -> Unit,
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            NagareCircleIconButton(
                icon = Icons.AutoMirrored.Rounded.ArrowBack,
                contentDescription = "返回磁力列表",
                onClick = onBack,
            )
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = "选择种子内的剧集文件",
                    style = NagareTextStyles.h3,
                    color = NagareColor.text,
                )
                Text(
                    text = torrentTitle,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        HorizontalDivider(color = NagareColor.hairline)

        if (files.isEmpty()) {
            NagareEmptyState(
                title = "没有可选视频文件",
                description = "该种子中没有识别到可播放的视频文件。",
            )
        } else {
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                items(files, key = { it.index }) { file ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .defaultMinSize(minHeight = 52.dp)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .clickable(enabled = !starting) { onSelectFile(file) }
                            .padding(horizontal = 8.dp, vertical = 10.dp),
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
