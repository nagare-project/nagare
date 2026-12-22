package com.nagare.app.ui.search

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
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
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
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.MagnetSearchItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SourceInfo
import com.nagare.app.data.SourceOutcome
import com.nagare.app.data.TorrentFile
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.WarningBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.util.Locale

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SearchScreen(
    apiClient: NagareApiClient,
    initialQuery: String = "",
    initialMode: String = "catalog",
    onBack: () -> Unit,
    onOpenDetail: (Int) -> Unit,
    onOpenTorrents: () -> Unit = {},
    onOpenSources: () -> Unit = {},
    onPlayFile: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit = { _, _, _, _ -> },
    modifier: Modifier = Modifier,
) {
    val vm: SearchViewModel = viewModel(
        key = "search:$initialMode:$initialQuery",
        factory = SearchViewModel.factory(
            apiClient = apiClient,
            initialQuery = initialQuery,
            initialMode = initialMode,
        ),
    )
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val clipboardManager = LocalClipboardManager.current
    val focusManager = LocalFocusManager.current

    LaunchedEffect(uiState.snackbarEvent?.id) {
        val event = uiState.snackbarEvent ?: return@LaunchedEffect
        val result = snackbarHostState.showSnackbar(
            message = event.message,
            actionLabel = event.actionLabel,
            duration = SnackbarDuration.Short,
        )
        if (result == SnackbarResult.ActionPerformed && event.openTorrentsOnAction) {
            onOpenTorrents()
        }
        vm.clearSnackbar()
    }

    Scaffold(
        modifier = modifier.fillMaxSize(),
        containerColor = NagareColor.bg,
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { innerPadding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .background(NagareColor.bg)
                .padding(bottom = innerPadding.calculateBottomPadding())
                .statusBarsPadding(),
        ) {
            // Top bar: circular back button + pill search box
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                NagareCircleIconButton(
                    icon = Icons.AutoMirrored.Rounded.ArrowBack,
                    contentDescription = "返回",
                    onClick = onBack,
                )

                SearchPillInput(
                    query = uiState.query,
                    placeholder = if (uiState.mode == SearchMode.CATALOG) {
                        "搜索作品名、日文或罗马音"
                    } else {
                        "搜索番剧磁力资源"
                    },
                    isLoading = if (uiState.mode == SearchMode.CATALOG) {
                        uiState.searchingCatalog
                    } else {
                        uiState.searchingMagnets
                    },
                    onQueryChange = { vm.onQueryChange(it) },
                    onClear = { vm.clearQuery() },
                    onSubmit = {
                        focusManager.clearFocus()
                        vm.submitSearch()
                    },
                    modifier = Modifier.weight(1f),
                )
            }

            // Dual-mode segmented control (height >= 44dp)
            SearchModeSegmentedBar(
                activeMode = uiState.mode,
                onSelectMode = { vm.switchMode(it) },
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md)
                    .padding(bottom = 12.dp),
            )

            when (uiState.mode) {
                SearchMode.CATALOG -> {
                    CatalogSearchContent(
                        uiState = uiState,
                        apiClient = apiClient,
                        onOpenDetail = onOpenDetail,
                        onRetry = { vm.retryActiveSearch() },
                        onSwitchToMagnet = { vm.switchMode(SearchMode.MAGNET) },
                    )
                }

                SearchMode.MAGNET -> {
                    MagnetSearchContent(
                        uiState = uiState,
                        onToggleSource = { vm.toggleSource(it) },
                        onOpenSources = onOpenSources,
                        onRetrySources = { vm.loadSources() },
                        onToggleSimplifiedCn = { vm.toggleSimplifiedChineseFilter() },
                        onToggle1080p = { vm.toggle1080pFilter() },
                        onSelectSortOrder = { vm.selectSortOrder(it) },
                        onRetrySearch = { vm.retryActiveSearch() },
                        onOpenTorrents = onOpenTorrents,
                        onPlayMagnet = { item -> vm.playMagnet(item, onPlayFile) },
                        onCancelPlayMagnet = { vm.cancelMagnetPlay() },
                        onDownloadMagnet = { item -> vm.downloadMagnet(item) },
                        onCopyMagnet = { item ->
                            clipboardManager.setText(AnnotatedString(item.magnet))
                            vm.notifyCopiedMagnet()
                        },
                    )
                }
            }
        }
    }

    val pendingSelection = uiState.pendingSelection
    if (pendingSelection != null) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
        ModalBottomSheet(
            onDismissRequest = { vm.cancelTorrentSelection() },
            sheetState = sheetState,
            containerColor = NagareColor.bgElevated,
            shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        ) {
            TorrentFileSelectionSheetContent(
                selection = pendingSelection,
                starting = uiState.startingMagnet != null,
                onSelectFile = { file -> vm.selectTorrentFile(file, onPlayFile) },
                onCancel = { vm.cancelTorrentSelection() },
            )
        }
    }
}

@Composable
private fun SearchPillInput(
    query: String,
    placeholder: String,
    isLoading: Boolean,
    onQueryChange: (String) -> Unit,
    onClear: () -> Unit,
    onSubmit: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val pillShape = RoundedCornerShape(NagareRadius.full)
    Row(
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(pillShape)
            .background(NagareColor.bgElevated)
            .border(1.dp, NagareColor.separatorOpaque, pillShape)
            .padding(start = 14.dp, end = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            imageVector = Icons.Rounded.Search,
            contentDescription = null,
            tint = NagareColor.textSecondary,
            modifier = Modifier.size(18.dp),
        )
        Spacer(Modifier.width(10.dp))
        Box(
            modifier = Modifier.weight(1f),
            contentAlignment = Alignment.CenterStart,
        ) {
            if (query.isEmpty()) {
                Text(
                    text = placeholder,
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textTertiary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            BasicTextField(
                value = query,
                onValueChange = onQueryChange,
                singleLine = true,
                textStyle = NagareTextStyles.body.copy(color = NagareColor.text),
                cursorBrush = SolidColor(NagareColor.accent),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                keyboardActions = KeyboardActions(onSearch = { onSubmit() }),
                modifier = Modifier.fillMaxWidth(),
            )
        }

        if (isLoading) {
            Box(
                modifier = Modifier.size(NagareLayout.touchMin),
                contentAlignment = Alignment.Center,
            ) {
                CircularProgressIndicator(
                    modifier = Modifier.size(18.dp),
                    strokeWidth = 2.dp,
                    color = NagareColor.accent,
                )
            }
        } else if (query.isNotEmpty()) {
            Box(
                modifier = Modifier
                    .size(NagareLayout.touchMin)
                    .clip(CircleShape)
                    .clickable(role = Role.Button, onClick = onClear)
                    .semantics { contentDescription = "清空搜索" },
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    imageVector = Icons.Rounded.Close,
                    contentDescription = null,
                    tint = NagareColor.textSecondary,
                    modifier = Modifier.size(18.dp),
                )
            }
        }
    }
}

@Composable
private fun SearchModeSegmentedBar(
    activeMode: SearchMode,
    onSelectMode: (SearchMode) -> Unit,
    modifier: Modifier = Modifier,
) {
    val containerShape = RoundedCornerShape(NagareRadius.md)
    val itemShape = RoundedCornerShape(NagareRadius.sm)

    Row(
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(containerShape)
            .background(NagareColor.bgCard)
            .border(1.dp, NagareColor.separatorOpaque, containerShape)
            .padding(4.dp),
        horizontalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        SearchMode.entries.forEach { mode ->
            val selected = mode == activeMode
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(itemShape)
                    .background(if (selected) NagareColor.accentDim else Color.Transparent)
                    .border(
                        width = 1.dp,
                        color = if (selected) NagareColor.accent else Color.Transparent,
                        shape = itemShape,
                    )
                    .clickable(role = Role.Tab) { onSelectMode(mode) },
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = mode.label,
                    style = NagareTextStyles.label.copy(
                        fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                    ),
                    color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun CatalogSearchContent(
    uiState: SearchUiState,
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    onRetry: () -> Unit,
    onSwitchToMagnet: () -> Unit,
) {
    val trimmed = uiState.query.trim()
    when {
        trimmed.isEmpty() -> {
            Box(
                modifier = Modifier.fillMaxSize(),
                contentAlignment = Alignment.Center,
            ) {
                NagareEmptyState(
                    title = "搜索作品目录",
                    description = "输入中文名、日文原名或罗马音，停止输入后自动检索。",
                    icon = Icons.Rounded.Search,
                )
            }
        }

        uiState.searchingCatalog && uiState.catalogResults.isEmpty() -> {
            SearchSkeletonList(modifier = Modifier.fillMaxSize())
        }

        uiState.catalogError != null && uiState.catalogResults.isEmpty() -> {
            Box(
                modifier = Modifier.fillMaxSize(),
                contentAlignment = Alignment.Center,
            ) {
                NagareErrorState(
                    message = uiState.catalogError,
                    onRetry = onRetry,
                )
            }
        }

        uiState.catalogResults.isEmpty() && uiState.lastCatalogQuery == trimmed -> {
            Box(
                modifier = Modifier.fillMaxSize(),
                contentAlignment = Alignment.Center,
            ) {
                NagareEmptyState(
                    title = "没找到「$trimmed」",
                    description = "建议换用中文译名、日文原名或罗马音重试，也可切到磁力资源搜索。",
                    icon = Icons.Rounded.Search,
                    primaryLabel = "搜磁力资源",
                    onPrimaryClick = onSwitchToMagnet,
                )
            }
        }

        else -> {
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
                itemsIndexed(
                    items = uiState.catalogResults,
                    key = { idx, item -> "${item.anilistId}:$idx" },
                ) { _, item ->
                    CatalogResultCard(
                        item = item,
                        coverUrl = item.cover?.let { apiClient.artUrl(it) },
                        onClick = { onOpenDetail(item.anilistId) },
                    )
                }
            }
        }
    }
}

@Composable
private fun CatalogResultCard(
    item: AnimeDetailResponse,
    coverUrl: String?,
    onClick: () -> Unit,
) {
    val tone = Formatters.resolvePosterTone(item.posterTones, item.hue)
    val shape = RoundedCornerShape(NagareRadius.lg)
    val scoreText = Formatters.formatScore(item.bangumiScore, item.score)
    val statusText = Formatters.formatStatusLabel(item.status)
    val metaParts = buildList {
        item.year?.takeIf { it > 0 }?.let { add("${it}年") }
        item.format?.takeIf { it.isNotBlank() }?.let { add(formatMediaKind(it)) }
        item.episodes?.takeIf { it > 0 }?.let { add("$it 集") }
    }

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
            modifier = Modifier.padding(12.dp),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Box(
                modifier = Modifier
                    .width(68.dp)
                    .aspectRatio(3f / 4f)
                    .clip(RoundedCornerShape(NagareRadius.sm))
                    .background(tone.toneFill),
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
                        modifier = Modifier.size(22.dp),
                    )
                }
            }

            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Text(
                    text = item.title,
                    style = NagareTextStyles.body.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.text,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )

                val romaji = item.titleRomaji?.trim().takeIf { !it.isNullOrEmpty() }
                if (romaji != null) {
                    Text(
                        text = romaji.uppercase(Locale.US),
                        style = NagareTextStyles.romaji,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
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
                    if (statusText != null) {
                        NagareStatusBadge(
                            text = statusText,
                            tone = when (item.status?.uppercase(Locale.US)) {
                                "RELEASING" -> BadgeTone.WARNING
                                "FINISHED" -> BadgeTone.SUCCESS
                                else -> BadgeTone.NEUTRAL
                            },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun MagnetSearchContent(
    uiState: SearchUiState,
    onToggleSource: (String) -> Unit,
    onOpenSources: () -> Unit,
    onRetrySources: () -> Unit,
    onToggleSimplifiedCn: () -> Unit,
    onToggle1080p: () -> Unit,
    onSelectSortOrder: (MagnetSortOrder) -> Unit,
    onRetrySearch: () -> Unit,
    onOpenTorrents: () -> Unit,
    onPlayMagnet: (MagnetSearchItem) -> Unit,
    onCancelPlayMagnet: () -> Unit,
    onDownloadMagnet: (MagnetSearchItem) -> Unit,
    onCopyMagnet: (MagnetSearchItem) -> Unit,
) {
    val outcomesBySource = remember(uiState.sourceOutcomes) {
        uiState.sourceOutcomes.associateBy { it.source }
    }
    val sourceNamesById = remember(uiState.sources) {
        uiState.sources.associate { it.id to it.name }
    }
    val trimmed = uiState.query.trim()

    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = NagareSpacing.xl),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        if (uiState.torrentEngineUnavailable) {
            item(key = "engine_503_warning") {
                WarningBanner(
                    title = "磁力引擎不可用（503）",
                    detail = "边下边播与整部下载暂停使用，搜索与复制磁力不受影响。",
                    actionLabel = "查看下载",
                    onAction = onOpenTorrents,
                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                )
            }
        }

        // Scrollable magnet source status capsules + settings button
        item(key = "source_status_bar") {
            SourceStatusCapsuleBar(
                sources = uiState.sources,
                outcomesBySource = outcomesBySource,
                loadingSources = uiState.loadingSources,
                sourcesError = uiState.sourcesError,
                togglingSourceId = uiState.togglingSourceId,
                onToggleSource = onToggleSource,
                onRetrySources = onRetrySources,
                onOpenSources = onOpenSources,
            )
        }

        // Quick filter & count bar
        if (trimmed.isNotEmpty() && (uiState.rawMagnetItems.isNotEmpty() || !uiState.searchingMagnets)) {
            item(key = "magnet_filter_bar") {
                MagnetQuickFilterBar(
                    totalCount = uiState.rawMagnetItems.size,
                    filteredCount = uiState.filteredMagnetItems.size,
                    filter = uiState.magnetFilter,
                    onToggleSimplifiedCn = onToggleSimplifiedCn,
                    onToggle1080p = onToggle1080p,
                    onSelectSortOrder = onSelectSortOrder,
                )
            }
        }

        when {
            trimmed.isEmpty() -> {
                item(key = "magnet_idle") {
                    NagareEmptyState(
                        title = "搜索磁力资源",
                        description = "在上方输入番剧关键词并按键盘搜索，可一键边下边播、整部下载或复制磁力。",
                        icon = Icons.Rounded.Download,
                    )
                }
            }

            uiState.searchingMagnets && uiState.rawMagnetItems.isEmpty() -> {
                item(key = "magnet_loading") {
                    SearchSkeletonList(modifier = Modifier.fillMaxWidth())
                }
            }

            uiState.magnetError != null && uiState.rawMagnetItems.isEmpty() -> {
                item(key = "magnet_error") {
                    NagareErrorState(
                        message = uiState.magnetError,
                        onRetry = onRetrySearch,
                    )
                }
            }

            uiState.rawMagnetItems.isEmpty() && uiState.lastMagnetQuery == trimmed -> {
                item(key = "magnet_empty") {
                    NagareEmptyState(
                        title = "没有找到相关磁力",
                        description = "可以尝试精简关键词、启用更多规则源，或检查规则源连接状态。",
                        icon = Icons.Rounded.Search,
                        primaryLabel = "来源设置",
                        onPrimaryClick = onOpenSources,
                    )
                }
            }

            uiState.filteredMagnetItems.isEmpty() -> {
                item(key = "magnet_filtered_empty") {
                    NagareEmptyState(
                        title = "当前筛选条件下没有结果",
                        description = "共搜到 ${uiState.rawMagnetItems.size} 条结果，放宽「简中」或「1080P」条件即可查看。",
                        icon = Icons.Rounded.Search,
                    )
                }
            }

            else -> {
                itemsIndexed(
                    items = uiState.filteredMagnetItems,
                    key = { idx, item -> "$idx:${item.source}:${item.magnet}" },
                ) { _, item ->
                    val sourceName = sourceNamesById[item.source] ?: item.source
                    val isStartingThis = uiState.startingMagnet == item.magnet
                    val isAnyStarting = uiState.startingMagnet != null
                    val isDownloading = item.magnet in uiState.downloadingMagnets
                    val isDownloaded = item.magnet in uiState.downloadedMagnets

                    MagnetResultCard(
                        item = item,
                        sourceName = sourceName,
                        engineUnavailable = uiState.torrentEngineUnavailable,
                        isStartingThis = isStartingThis,
                        isAnyStarting = isAnyStarting,
                        isDownloading = isDownloading,
                        isDownloaded = isDownloaded,
                        onPlay = { onPlayMagnet(item) },
                        onCancelPlay = onCancelPlayMagnet,
                        onDownload = { onDownloadMagnet(item) },
                        onCopy = { onCopyMagnet(item) },
                        modifier = Modifier.padding(horizontal = NagareSpacing.md),
                    )
                }
            }
        }
    }
}

@Composable
private fun SourceStatusCapsuleBar(
    sources: List<SourceInfo>,
    outcomesBySource: Map<String, SourceOutcome>,
    loadingSources: Boolean,
    sourcesError: String?,
    togglingSourceId: String?,
    onToggleSource: (String) -> Unit,
    onRetrySources: () -> Unit,
    onOpenSources: () -> Unit,
) {
    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md),
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (loadingSources && sources.isEmpty()) {
            item(key = "sources_loading") {
                Box(
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(NagareColor.bgFill)
                        .padding(horizontal = 14.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "读取规则源…",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                }
            }
        } else if (sourcesError != null && sources.isEmpty()) {
            item(key = "sources_error") {
                Box(
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(NagareColor.errorDim)
                        .clickable(onClick = onRetrySources)
                        .padding(horizontal = 14.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "规则源读取失败 · 点此重试",
                        style = NagareTextStyles.caption,
                        color = NagareColor.error,
                    )
                }
            }
        } else {
            items(sources, key = { it.id }) { source ->
                val outcome = outcomesBySource[source.id]
                val hasError = outcome != null && (outcome.state == "dead" || outcome.state == "failed")
                val prefix = if (source.enabled) "✓ " else ""
                val countSuffix = if (outcome != null && source.enabled && !hasError) {
                    " · ${outcome.count}"
                } else if (hasError) {
                    " · 异常"
                } else {
                    ""
                }
                val bgColor = when {
                    !source.enabled -> NagareColor.bgFill
                    hasError -> NagareColor.errorDim
                    else -> NagareColor.accentDim
                }
                val borderColor = when {
                    !source.enabled -> Color.Transparent
                    hasError -> NagareColor.error.copy(alpha = 0.5f)
                    else -> NagareColor.accent
                }
                val textColor = when {
                    !source.enabled -> NagareColor.textSecondary
                    hasError -> NagareColor.error
                    else -> NagareColor.accent
                }

                Box(
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(bgColor)
                        .border(1.dp, borderColor, RoundedCornerShape(NagareRadius.full))
                        .alpha(if (togglingSourceId == null) 1f else 0.6f)
                        .clickable(enabled = togglingSourceId == null) { onToggleSource(source.id) }
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "$prefix${source.name}$countSuffix",
                        style = NagareTextStyles.caption,
                        color = textColor,
                        maxLines = 1,
                    )
                }
            }
        }

        item(key = "sources_settings") {
            Row(
                modifier = Modifier
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(NagareColor.bgFill)
                    .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.full))
                    .clickable(onClick = onOpenSources)
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.Settings,
                    contentDescription = null,
                    tint = NagareColor.textSecondary,
                    modifier = Modifier.size(16.dp),
                )
                Text(
                    text = "来源设置",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun MagnetQuickFilterBar(
    totalCount: Int,
    filteredCount: Int,
    filter: MagnetFilterState,
    onToggleSimplifiedCn: () -> Unit,
    onToggle1080p: () -> Unit,
    onSelectSortOrder: (MagnetSortOrder) -> Unit,
) {
    val countLabel = if (filteredCount == totalCount) {
        "共 $totalCount 条"
    } else {
        "$filteredCount / $totalCount 条"
    }

    LazyRow(
        contentPadding = PaddingValues(horizontal = NagareSpacing.md),
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        item(key = "result_count") {
            Text(
                text = countLabel,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                modifier = Modifier.padding(end = 4.dp),
            )
        }
        item(key = "filter_chs") {
            FilterCapsuleChip(
                label = "简中",
                selected = filter.onlySimplifiedChinese,
                onClick = onToggleSimplifiedCn,
            )
        }
        item(key = "filter_1080p") {
            FilterCapsuleChip(
                label = "1080P",
                selected = filter.only1080p,
                onClick = onToggle1080p,
            )
        }
        item(key = "sort_time") {
            FilterCapsuleChip(
                label = MagnetSortOrder.TIME.label,
                selected = filter.sortOrder == MagnetSortOrder.TIME,
                onClick = { onSelectSortOrder(MagnetSortOrder.TIME) },
            )
        }
        item(key = "sort_name") {
            FilterCapsuleChip(
                label = MagnetSortOrder.NAME.label,
                selected = filter.sortOrder == MagnetSortOrder.NAME,
                onClick = { onSelectSortOrder(MagnetSortOrder.NAME) },
            )
        }
    }
}

@Composable
private fun FilterCapsuleChip(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
) {
    val shape = RoundedCornerShape(NagareRadius.full)
    Box(
        modifier = Modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(shape)
            .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
            .border(
                width = 1.dp,
                color = if (selected) NagareColor.accent else Color.Transparent,
                shape = shape,
            )
            .clickable(onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = NagareTextStyles.caption,
            color = if (selected) NagareColor.accent else NagareColor.textSecondary,
            maxLines = 1,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun MagnetResultCard(
    item: MagnetSearchItem,
    sourceName: String,
    engineUnavailable: Boolean,
    isStartingThis: Boolean,
    isAnyStarting: Boolean,
    isDownloading: Boolean,
    isDownloaded: Boolean,
    onPlay: () -> Unit,
    onCancelPlay: () -> Unit,
    onDownload: () -> Unit,
    onCopy: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(NagareRadius.lg)
    val fansubText = item.fansub?.takeIf { it.isNotBlank() } ?: item.group?.takeIf { it.isNotBlank() }
    val playEnabled = !engineUnavailable && !isAnyStarting
    val downloadEnabled = !engineUnavailable && !isDownloading && !isDownloaded

    Surface(
        modifier = modifier.fillMaxWidth(),
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = item.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                NagareStatusBadge(text = sourceName, tone = BadgeTone.TEAL)
                if (fansubText != null) {
                    NagareStatusBadge(text = fansubText, tone = BadgeTone.NEUTRAL)
                }
                item.resolution?.takeIf { it.isNotBlank() }?.let { res ->
                    NagareStatusBadge(text = res, tone = BadgeTone.NEUTRAL, mono = true)
                }
                if (item.size.isNotBlank()) {
                    Text(
                        text = item.size,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
                item.date?.takeIf { it.isNotBlank() }?.let { dateStr ->
                    Text(
                        text = dateStr,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
                item.seeders?.let { seeders ->
                    Text(
                        text = "$seeders 做种",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
            }

            // Bottom 3 touch actions (>=44dp)
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Button(
                    onClick = if (isStartingThis) onCancelPlay else onPlay,
                    enabled = isStartingThis || playEnabled,
                    modifier = Modifier
                        .weight(1f)
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .alpha(if (isStartingThis || playEnabled) 1f else 0.35f),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isStartingThis) NagareColor.bgFill else NagareColor.accentFill,
                        contentColor = if (isStartingThis) NagareColor.error else NagareColor.text,
                        disabledContainerColor = NagareColor.accentFill,
                        disabledContentColor = NagareColor.text,
                    ),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                ) {
                    if (isStartingThis) {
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
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = if (isStartingThis) "取消准备" else "边下边播",
                        style = NagareTextStyles.label,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }

                Button(
                    onClick = onDownload,
                    enabled = downloadEnabled,
                    modifier = Modifier
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .alpha(if (downloadEnabled || isDownloaded) 1f else 0.35f),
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
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = when {
                            isDownloaded -> "已加入下载 ✓"
                            isDownloading -> "加入中…"
                            else -> "整部下载"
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
private fun TorrentFileSelectionSheetContent(
    selection: TorrentSelectionState,
    starting: Boolean,
    onSelectFile: (TorrentFile) -> Unit,
    onCancel: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.lg)
            .padding(bottom = NagareSpacing.lg),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "选择要播放的剧集",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            NagareCircleIconButton(
                icon = Icons.Rounded.Close,
                contentDescription = "取消选择",
                onClick = onCancel,
            )
        }

        Text(
            text = selection.item.title,
            style = NagareTextStyles.caption,
            color = NagareColor.textSecondary,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )

        if (selection.files.isEmpty()) {
            NagareEmptyState(
                title = "没有可选视频文件",
                description = "该种子中没有识别到视频文件。",
            )
        } else {
            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 360.dp),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                items(selection.files, key = { it.index }) { file ->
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
                        if (file.episode != null && file.episode > 0) {
                            NagareStatusBadge(
                                text = "第 ${Formatters.formatEpisodeNumber(file.episode)} 集",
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
                    HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)
                }
            }
        }
    }
}

@Composable
private fun SearchSkeletonList(modifier: Modifier = Modifier) {
    Column(
        modifier = modifier.padding(horizontal = NagareSpacing.md, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        repeat(4) {
            NagareShimmerBox(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(104.dp),
                cornerRadius = NagareRadius.lg,
            )
        }
    }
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
