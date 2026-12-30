package com.nagare.app.ui.torrents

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
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Sync
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.DownloadTask
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.TorrentStatusResponse
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCard
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareDangerButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val ProgressTrackColor = Color.White.copy(alpha = 0.14f)

@Suppress("UNUSED_PARAMETER")
@Composable
fun TorrentsScreen(
    apiClient: NagareApiClient,
    onBack: () -> Unit,
    onPlayFile: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit = { _, _, _, _ -> },
    onOpenSearchMagnet: () -> Unit = {},
    onOpenDetail: (anilistId: Int, clusterKey: String) -> Unit = { _, _ -> },
    modifier: Modifier = Modifier,
) {
    val lifecycleOwner = LocalLifecycleOwner.current
    val vm: TorrentsViewModel = viewModel(factory = TorrentsViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }

    var showDirDialog by remember { mutableStateOf(false) }
    var dirInput by remember { mutableStateOf("") }
    var taskPendingRemove by remember { mutableStateOf<DownloadTask?>(null) }
    var hasCompletedInitialResume by rememberSaveable { mutableStateOf(false) }

    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            when (event) {
                Lifecycle.Event.ON_RESUME -> {
                    vm.setPollingActive(true)
                    if (hasCompletedInitialResume) {
                        vm.refresh()
                    } else {
                        hasCompletedInitialResume = true
                    }
                }
                Lifecycle.Event.ON_PAUSE -> {
                    vm.setPollingActive(false)
                }
                else -> Unit
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose {
            lifecycleOwner.lifecycle.removeObserver(observer)
            vm.setPollingActive(false)
        }
    }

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
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .statusBarsPadding(),
            contentPadding = PaddingValues(bottom = NagareSpacing.xl),
            verticalArrangement = Arrangement.spacedBy(NagareSpacing.md),
        ) {
            // Top bar: Back + "磁力下载" + Search Magnet button
            item(key = "topbar") {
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
                    Text(
                        text = "磁力下载",
                        style = NagareTextStyles.h2,
                        color = NagareColor.text,
                        modifier = Modifier.weight(1f),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Search,
                        contentDescription = "搜磁力",
                        onClick = onOpenSearchMagnet,
                    )
                }
            }

            // Download directory pill bar
            if (uiState.downloadDir.isNotBlank() || !uiState.loading) {
                item(key = "download_dir_pill") {
                    DownloadDirPillBar(
                        downloadDir = uiState.downloadDir.ifBlank { "默认下载目录" },
                        onChangeDir = {
                            dirInput = uiState.downloadDir
                            vm.clearDirDialogError()
                            showDirDialog = true
                        },
                        modifier = Modifier.padding(horizontal = NagareSpacing.md),
                    )
                }
            }

            // 503 / Engine unavailable error card
            val engineError = uiState.torrentStatusError ?: uiState.downloadsError
            if (engineError != null) {
                item(key = "engine_error") {
                    EngineUnavailableCard(
                        message = engineError,
                        onRetry = { vm.refresh() },
                        modifier = Modifier.padding(horizontal = NagareSpacing.md),
                    )
                }
            }

            // Active torrent streaming banner (shown only when active == true)
            val activeStatus = uiState.torrentStatus?.takeIf { it.active }
            if (activeStatus != null) {
                item(key = "streaming_banner") {
                    ActiveStreamBannerCard(
                        status = activeStatus,
                        stopping = uiState.stoppingStream,
                        onStop = { vm.stopTorrentStream() },
                        modifier = Modifier.padding(horizontal = NagareSpacing.md),
                    )
                }
            }

            // Loading skeleton on initial fetch
            if (uiState.loading && !uiState.downloadsLoaded) {
                item(key = "loading_skeleton") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = NagareSpacing.md),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        NagareShimmerBox(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(40.dp),
                            cornerRadius = NagareRadius.full,
                        )
                        NagareShimmerBox(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(104.dp),
                            cornerRadius = NagareRadius.lg,
                        )
                        NagareShimmerBox(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(104.dp),
                            cornerRadius = NagareRadius.lg,
                        )
                    }
                }
            } else {
                // Filter segmented bar (height = 40dp)
                item(key = "filter_tabs") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = NagareSpacing.md),
                        verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    ) {
                        DownloadFilterBar(
                            selected = uiState.filter,
                            allCount = uiState.allCount,
                            activeCount = uiState.activeCount,
                            doneCount = uiState.doneCount,
                            onSelect = { vm.selectFilter(it) },
                        )
                        if (uiState.filter != DownloadFilter.ACTIVE && uiState.clearableDoneCount > 0) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.End,
                            ) {
                                NagareGhostButton(
                                    text = if (uiState.clearingCompleted) "清空中…" else "清空已完成记录",
                                    enabled = !uiState.clearingCompleted,
                                    onClick = { vm.clearCompleted() },
                                )
                            }
                        }
                    }
                }

                // Task list or empty state
                val visible = uiState.filteredDownloads
                if (uiState.downloads.isEmpty() && uiState.downloadsError == null) {
                    item(key = "empty_all") {
                        NagareEmptyState(
                            title = "还没有下载任务",
                            description = "在作品详情或磁力搜索中点击「下载」，整部种子会保存到上方目录，完成后自动加入媒体库。",
                            icon = Icons.Rounded.Download,
                            primaryLabel = "搜磁力资源",
                            onPrimaryClick = onOpenSearchMagnet,
                        )
                    }
                } else if (visible.isEmpty() && uiState.downloads.isNotEmpty()) {
                    item(key = "empty_filtered") {
                        NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                            Text(
                                text = when (uiState.filter) {
                                    DownloadFilter.ACTIVE -> "当前没有下载中的任务"
                                    DownloadFilter.DONE -> "还没有已完成的下载"
                                    DownloadFilter.ALL -> "还没有下载任务"
                                },
                                style = NagareTextStyles.bodySm,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }
                } else {
                    items(
                        items = visible,
                        key = { it.id },
                    ) { task ->
                        val match = remember(task, uiState.clusters) {
                            TorrentsViewModel.matchCluster(task, uiState.clusters)
                        }
                        DownloadTaskCard(
                            task = task,
                            match = match,
                            apiClient = apiClient,
                            removing = task.id in uiState.removingIds,
                            stoppingSeeding = task.id in uiState.stoppingSeedingIds,
                            onOpenDetail = {
                                if (match != null) {
                                    onOpenDetail(match.anilistId, match.clusterKey)
                                }
                            },
                            onPause = { vm.pauseDownload(task.id) },
                            onResume = { vm.resumeDownload(task.id) },
                            onStopSeeding = { vm.stopDownloadSeeding(task.id) },
                            onRequestRemove = { taskPendingRemove = task },
                            modifier = Modifier.padding(horizontal = NagareSpacing.md),
                        )
                    }
                }
            }
        }
    }

    // Change Download Dir Dialog
    if (showDirDialog) {
        AlertDialog(
            onDismissRequest = { if (!uiState.savingDownloadDir) showDirDialog = false },
            containerColor = NagareColor.bgElevated,
            title = {
                Text(
                    text = "更改下载目录",
                    style = NagareTextStyles.h3,
                    color = NagareColor.text,
                )
            },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Text(
                        text = "请输入设备上的绝对路径，整部下载任务完成后会自动入库。",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                    OutlinedTextField(
                        value = dirInput,
                        onValueChange = {
                            dirInput = it
                            vm.clearDirDialogError()
                        },
                        singleLine = true,
                        label = { Text("下载目录路径") },
                        placeholder = { Text("/storage/emulated/0/Download/tomoru") },
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedBorderColor = NagareColor.accent,
                            unfocusedBorderColor = NagareColor.separatorOpaque,
                            focusedTextColor = NagareColor.text,
                            unfocusedTextColor = NagareColor.text,
                            focusedLabelColor = NagareColor.accentOnElevated,
                            unfocusedLabelColor = NagareColor.textSecondary,
                        ),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    val dirErr = uiState.dirDialogError
                    if (!dirErr.isNullOrBlank()) {
                        Text(
                            text = dirErr,
                            style = NagareTextStyles.caption,
                            color = NagareColor.errorOnElevated,
                        )
                    }
                }
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    enabled = !uiState.savingDownloadDir,
                    onClick = { showDirDialog = false },
                )
            },
            confirmButton = {
                NagarePrimaryButton(
                    text = if (uiState.savingDownloadDir) "保存中…" else "保存",
                    enabled = !uiState.savingDownloadDir,
                    onClick = {
                        vm.updateDownloadDir(dirInput) { showDirDialog = false }
                    },
                )
            },
        )
    }

    // Remove Download Confirmation Dialog
    taskPendingRemove?.let { target ->
        val displayName = target.name?.takeIf { it.isNotBlank() } ?: target.title
        val active = TorrentsViewModel.isTaskActive(target)
        val seeding = target.seeding
        AlertDialog(
            onDismissRequest = { taskPendingRemove = null },
            containerColor = NagareColor.bgElevated,
            title = {
                Text(
                    text = when {
                        active -> "取消并删除下载"
                        seeding -> "停止做种并移除"
                        else -> "移除下载任务"
                    },
                    style = NagareTextStyles.h3,
                    color = NagareColor.text,
                )
            },
            text = {
                Text(
                    text = when {
                        active -> "确认取消「$displayName」并删除已下载的临时数据？"
                        seeding -> "确认停止做种并从下载列表中移除「$displayName」？已入库的媒体文件不会被删除。"
                        else -> "确认从下载列表中移除「$displayName」？已入库的媒体文件不会被删除。"
                    },
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textSecondary,
                )
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = { taskPendingRemove = null },
                )
            },
            confirmButton = {
                NagareDangerButton(
                    text = when {
                        active -> "确认删除"
                        seeding -> "停止并移除"
                        else -> "确认移除"
                    },
                    onClick = {
                        taskPendingRemove = null
                        vm.removeDownload(target.id)
                    },
                )
            },
        )
    }
}

@Composable
private fun DownloadDirPillBar(
    downloadDir: String,
    onChangeDir: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Surface(
        modifier = modifier.fillMaxWidth(),
        shape = RoundedCornerShape(NagareRadius.full),
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(start = 14.dp, end = 6.dp, top = 4.dp, bottom = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Icon(
                imageVector = Icons.Rounded.Folder,
                contentDescription = null,
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(16.dp),
            )
            Text(
                text = downloadDir,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            Box(
                modifier = Modifier
                    .defaultMinSize(minHeight = 36.dp)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .clickable(role = Role.Button, onClick = onChangeDir)
                    .padding(horizontal = 12.dp, vertical = 6.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = "更改",
                    style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.accent,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun EngineUnavailableCard(
    message: String,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(NagareRadius.lg)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.errorDim)
            .border(1.dp, NagareColor.error.copy(alpha = 0.45f), shape)
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Icon(
            imageVector = Icons.Rounded.ErrorOutline,
            contentDescription = null,
            tint = NagareColor.error,
            modifier = Modifier.size(20.dp),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = "磁力引擎不可用",
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.error,
            )
            Text(
                text = message,
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
        NagareGhostButton(
            text = "重试",
            onClick = onRetry,
        )
    }
}

@Composable
private fun ActiveStreamBannerCard(
    status: TorrentStatusResponse,
    stopping: Boolean,
    onStop: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val transition = rememberInfiniteTransition(label = "streamDot")
    val dotAlpha by transition.animateFloat(
        initialValue = 0.35f,
        targetValue = 1.0f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 900),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "streamDotAlpha",
    )

    val pct = (status.progress.coerceIn(0.0, 1.0) * 100.0).toInt()
    val torrentName = status.name?.takeIf { it.isNotBlank() } ?: "正在连接磁力资源"
    val metricsText = buildList {
        add("$pct%")
        add("↓ ${Formatters.formatBytes(status.downRate)}/s")
        add("↑ ${Formatters.formatBytes(status.upRate)}/s")
        add("${status.peers} 节点")
    }.joinToString(" · ")

    val shape = RoundedCornerShape(NagareRadius.lg)
    Surface(
        modifier = modifier.fillMaxWidth(),
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.accent.copy(alpha = 0.45f)),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(NagareColor.accentDim.copy(alpha = 0.35f))
                .padding(NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Box(
                            modifier = Modifier
                                .size(8.dp)
                                .alpha(dotAlpha)
                                .clip(CircleShape)
                                .background(NagareColor.accent),
                        )
                        Text(
                            text = "边下边播中",
                            style = NagareTextStyles.caption.copy(fontWeight = FontWeight.SemiBold),
                            color = NagareColor.accent,
                        )
                    }
                    Text(
                        text = torrentName,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }

                NagareDangerButton(
                    text = if (stopping) "停止中…" else "停止",
                    enabled = !stopping,
                    onClick = onStop,
                )
            }

            status.fileName?.takeIf { it.isNotBlank() }?.let { fileName ->
                Text(
                    text = fileName,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            status.error?.takeIf { it.isNotBlank() }?.let { err ->
                Text(
                    text = err,
                    style = NagareTextStyles.caption,
                    color = NagareColor.error,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(5.dp)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(ProgressTrackColor),
            ) {
                Box(
                    modifier = Modifier
                        .fillMaxHeight()
                        .fillMaxWidth(status.progress.toFloat().coerceIn(0f, 1f))
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(NagareColor.accent),
                )
            }

            Text(
                text = metricsText,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun DownloadFilterBar(
    selected: DownloadFilter,
    allCount: Int,
    activeCount: Int,
    doneCount: Int,
    onSelect: (DownloadFilter) -> Unit,
    modifier: Modifier = Modifier,
) {
    val tabs = listOf(
        Triple(DownloadFilter.ALL, DownloadFilter.ALL.label, allCount),
        Triple(DownloadFilter.ACTIVE, DownloadFilter.ACTIVE.label, activeCount),
        Triple(DownloadFilter.DONE, DownloadFilter.DONE.label, doneCount),
    )
    Row(
        modifier = modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
    ) {
        tabs.forEach { (filter, label, count) ->
            val isSelected = selected == filter
            Row(
                modifier = Modifier
                    .weight(1f)
                    .height(40.dp)
                    .clip(RoundedCornerShape(NagareRadius.full))
                    .background(if (isSelected) NagareColor.accentDim else NagareColor.bgFill)
                    .border(
                        width = 1.dp,
                        color = if (isSelected) NagareColor.accent else Color.Transparent,
                        shape = RoundedCornerShape(NagareRadius.full),
                    )
                    .clickable(role = Role.Tab) { onSelect(filter) },
                horizontalArrangement = Arrangement.Center,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = label,
                    style = NagareTextStyles.label.copy(
                        fontWeight = if (isSelected) FontWeight.SemiBold else FontWeight.Medium,
                    ),
                    color = if (isSelected) NagareColor.accent else NagareColor.textSecondary,
                    maxLines = 1,
                )
                Spacer(Modifier.width(4.dp))
                Text(
                    text = count.toString(),
                    style = NagareTextStyles.monoCaption,
                    color = if (isSelected) NagareColor.accent else NagareColor.textSecondary,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun DownloadTaskCard(
    task: DownloadTask,
    match: MatchedWork?,
    apiClient: NagareApiClient,
    removing: Boolean,
    stoppingSeeding: Boolean = false,
    onOpenDetail: () -> Unit,
    onPause: () -> Unit = {},
    onResume: () -> Unit = {},
    onStopSeeding: () -> Unit = {},
    onRequestRemove: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val displayName = task.name?.takeIf { it.isNotBlank() } ?: task.title
    val totalSize = task.size?.takeIf { it > 0L }
    val pct = if (totalSize != null) {
        ((task.bytesDone.toDouble() / totalSize.toDouble()) * 100.0).toInt().coerceIn(0, 100)
    } else {
        0
    }
    val eta = TorrentsViewModel.formatTaskEta(task)

    NagareCard(modifier = modifier) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalAlignment = Alignment.Top,
        ) {
            // Cover thumbnail or state icon tile
            DownloadTaskLeadingVisual(
                state = task.state,
                coverUrl = match?.cover?.let { apiClient.artUrl(it) },
            )

            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.Top,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = displayName,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    NagareCircleIconButton(
                        icon = Icons.Rounded.DeleteOutline,
                        contentDescription = when {
                            TorrentsViewModel.isTaskActive(task) -> "取消并删除下载"
                            task.seeding -> "停止做种并从列表移除"
                            else -> "删除下载任务"
                        },
                        iconTint = if (removing || stoppingSeeding) NagareColor.textTertiary else NagareColor.error,
                        onClick = { if (!removing && !stoppingSeeding) onRequestRemove() },
                    )
                }

                val phase = task.phase
                if (phase == "paused" || phase == "committing" || task.canPause || task.canResume || !task.errorCode.isNullOrBlank()) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        if (phase == "paused") {
                            NagareStatusBadge(text = "已暂停", tone = BadgeTone.WARNING)
                        } else if (phase == "committing") {
                            NagareStatusBadge(
                                text = if (task.errorCode.isNullOrBlank()) "校验入库中" else "入库受阻",
                                tone = if (task.errorCode.isNullOrBlank()) BadgeTone.WARNING else BadgeTone.ERROR,
                            )
                        }
                        if (task.canPause) {
                            NagareGhostButton(text = "暂停", onClick = onPause)
                        }
                        if (task.canResume) {
                            NagareGhostButton(
                                text = if (phase == "committing") "重试入库" else "继续",
                                onClick = onResume,
                            )
                        }
                    }
                    val errCode = task.errorCode
                    if (!errCode.isNullOrBlank()) {
                        Text(
                            text = downloadErrorCodeLabel(errCode),
                            style = NagareTextStyles.caption,
                            color = NagareColor.error,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }

                when {
                    phase == "paused" -> {
                        if (totalSize != null) {
                            Text(
                                text = "${Formatters.formatBytes(task.bytesDone)} / ${Formatters.formatBytes(totalSize)}",
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }
                    phase == "committing" -> Unit
                    task.state == "downloading" -> {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Box(
                                modifier = Modifier
                                    .weight(1f)
                                    .height(5.dp)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(ProgressTrackColor),
                            ) {
                                Box(
                                    modifier = Modifier
                                        .fillMaxHeight()
                                        .fillMaxWidth((pct / 100f).coerceIn(0f, 1f))
                                        .clip(RoundedCornerShape(NagareRadius.full))
                                        .background(NagareColor.accent),
                                )
                            }
                            Text(
                                text = "$pct%",
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.accent,
                            )
                        }

                        val metrics = buildList {
                            if (totalSize != null) {
                                add("${Formatters.formatBytes(task.bytesDone)} / ${Formatters.formatBytes(totalSize)}")
                            } else if (task.bytesDone > 0L) {
                                add(Formatters.formatBytes(task.bytesDone))
                            }
                            add("↓ ${Formatters.formatBytes(task.downRate)}/s")
                            if (eta.isNotEmpty()) add(eta)
                            add("${task.peers} 节点")
                        }.joinToString(" · ")
                        Text(
                            text = metrics,
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.textSecondary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    task.state == "metadata" -> {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            NagareStatusBadge(text = "元数据", tone = BadgeTone.WARNING)
                            Text(
                                text = "正在获取种子元数据 · 连接 ${task.peers} 节点",
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }

                    task.state == "done" -> {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            NagareStatusBadge(text = "已完成 · 已自动入库", tone = BadgeTone.SUCCESS)
                            if (task.seeding) {
                                NagareStatusBadge(text = "做种中", tone = BadgeTone.ACCENT)
                            }
                        }
                        val doneMetrics = buildList {
                            if (totalSize != null) {
                                add(Formatters.formatBytes(totalSize))
                            }
                            if (task.seeding) {
                                add("↑ ${Formatters.formatBytes(task.upRate)}/s")
                                add("已上传 ${Formatters.formatBytes(task.uploadedBytes)}")
                                add("${task.peers} 节点")
                            } else if (task.uploadedBytes > 0L) {
                                add("已上传 ${Formatters.formatBytes(task.uploadedBytes)}")
                            }
                        }.joinToString(" · ")
                        if (doneMetrics.isNotEmpty()) {
                            Text(
                                text = doneMetrics,
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        val hasOpenDetail = match != null && (match.anilistId > 0 || match.clusterKey.isNotBlank())
                        if (task.canStopSeeding || hasOpenDetail) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                if (task.canStopSeeding) {
                                    NagareGhostButton(
                                        text = if (stoppingSeeding) "停止中…" else "停止做种",
                                        enabled = !stoppingSeeding && !removing,
                                        onClick = onStopSeeding,
                                    )
                                }
                                if (hasOpenDetail) {
                                    NagareGhostButton(
                                        text = "打开作品",
                                        onClick = onOpenDetail,
                                    )
                                }
                            }
                        }
                    }

                    else -> {
                        // failed or unknown error state
                        val errShape = RoundedCornerShape(NagareRadius.sm)
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(errShape)
                                .background(NagareColor.errorDim)
                                .border(1.dp, NagareColor.error.copy(alpha = 0.35f), errShape)
                                .padding(horizontal = 10.dp, vertical = 8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.WarningAmber,
                                contentDescription = null,
                                tint = NagareColor.error,
                                modifier = Modifier.size(16.dp),
                            )
                            Text(
                                text = task.error?.takeIf { it.isNotBlank() } ?: "下载失败",
                                style = NagareTextStyles.caption,
                                color = NagareColor.error,
                                maxLines = 3,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        }
    }
}

private fun downloadErrorCodeLabel(code: String): String = when (code) {
    "ERR_DISK_FULL" -> "磁盘空间不足，清理空间后可手动继续"
    "ERR_NO_PEERS" -> "长时间未连接到可用节点，建议更换其他资源"
    "ERR_TRACKER_UNREACHABLE" -> "Tracker 连接失败，可稍后重试"
    "ERR_TARGET_CONFLICT" -> "目标位置已存在同名文件，未覆盖；处理冲突后可重试入库"
    "ERR_RECOVERY_REQUIRED" -> "文件不完整或缺失，请修复或重新下载"
    "ERR_OWNERSHIP_CONFLICT" -> "任务与旧版记录冲突，已隔离保护"
    "ERR_FORGET_PENDING" -> "等待引擎释放任务句柄，请重试入库"
    "ERR_SCAN_PENDING" -> "文件已发布，等待媒体库重新扫描确认"
    "ERR_EXPORT_AUTH_REVOKED" -> "目录授权已失效，请重新授权后再重试导出"
    else -> code
}

@Composable
private fun DownloadTaskLeadingVisual(
    state: String,
    coverUrl: String?,
) {
    if (!coverUrl.isNullOrBlank()) {
        Box(
            modifier = Modifier
                .width(52.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(NagareColor.bgElevated)
                .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.sm)),
        ) {
            AsyncImage(
                model = coverUrl,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize(),
            )
            if (state == "done") {
                Box(
                    modifier = Modifier
                        .align(Alignment.BottomEnd)
                        .padding(3.dp)
                        .size(18.dp)
                        .clip(CircleShape)
                        .background(NagareColor.success),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Check,
                        contentDescription = null,
                        tint = NagareColor.bg,
                        modifier = Modifier.size(12.dp),
                    )
                }
            }
        }
    } else {
        val (icon, tint, bg) = when (state) {
            "downloading" -> Triple(Icons.Rounded.Download, NagareColor.accent, NagareColor.accentDim)
            "metadata" -> Triple(Icons.Rounded.Sync, NagareColor.warning, NagareColor.warningDim)
            "done" -> Triple(Icons.Rounded.Check, NagareColor.success, NagareColor.successDim)
            else -> Triple(Icons.Rounded.ErrorOutline, NagareColor.error, NagareColor.errorDim)
        }
        Box(
            modifier = Modifier
                .size(52.dp)
                .clip(RoundedCornerShape(NagareRadius.md))
                .background(bg),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = tint,
                modifier = Modifier.size(22.dp),
            )
        }
    }
}
