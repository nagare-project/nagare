package com.nagare.app.ui.library

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.DocumentsContract
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.ContextCompat
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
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
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.CreateNewFolder
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Schedule
import androidx.compose.material.icons.rounded.VideoLibrary
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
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
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import kotlinx.coroutines.launch
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.WorkCluster
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.ContinueWatchingCard
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagarePosterCard
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareSectionHeader
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.WarningBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

@Composable
fun LibraryScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (anilistId: Int, clusterKey: String) -> Unit,
    onPlayFile: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    modifier: Modifier = Modifier,
) {
    val vm: LibraryViewModel = viewModel(factory = LibraryViewModel.factory(apiClient))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val snackbarHostState = remember { SnackbarHostState() }
    val uiScope = rememberCoroutineScope()

    var showPathDialog by remember { mutableStateOf(false) }
    var pathInput by remember { mutableStateOf("/storage/emulated/0/Movies") }
    var pendingAfterPermission by remember { mutableStateOf<(() -> Unit)?>(null) }

    val requiredStoragePermission = remember {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            Manifest.permission.READ_MEDIA_VIDEO
        } else {
            Manifest.permission.READ_EXTERNAL_STORAGE
        }
    }

    val permissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission(),
    ) { granted ->
        val action = pendingAfterPermission
        pendingAfterPermission = null
        if (granted) {
            action?.invoke()
        } else {
            uiScope.launch {
                snackbarHostState.showSnackbar("需要视频存储读取权限才能扫描本地番剧目录")
            }
        }
    }

    fun runWithStoragePermission(action: () -> Unit) {
        val granted = ContextCompat.checkSelfPermission(
            context,
            requiredStoragePermission,
        ) == PackageManager.PERMISSION_GRANTED
        if (granted) {
            action()
        } else {
            pendingAfterPermission = action
            permissionLauncher.launch(requiredStoragePermission)
        }
    }

    val folderPickerLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.OpenDocumentTree(),
    ) { treeUri: Uri? ->
        if (treeUri != null) {
            runCatching {
                context.contentResolver.takePersistableUriPermission(
                    treeUri,
                    Intent.FLAG_GRANT_READ_URI_PERMISSION,
                )
            }
            val resolved = resolveDocumentTreePath(treeUri)
            if (!resolved.isNullOrBlank()) {
                runWithStoragePermission { vm.addFolder(resolved) }
            } else {
                showPathDialog = true
                uiScope.launch {
                    snackbarHostState.showSnackbar("该目录提供者暂不支持直接路径映射，请手动输入本机存储路径")
                }
            }
        }
    }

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
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .statusBarsPadding(),
        ) {
            // Top bar: title + add folder + rescan
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "媒体库",
                    style = NagareTextStyles.h1,
                    color = NagareColor.text,
                )
                Row(
                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    NagareGhostButton(
                        text = "添加目录",
                        leadingIcon = Icons.Rounded.CreateNewFolder,
                        onClick = { showPathDialog = true },
                    )
                    if (uiState.rescanning) {
                        Box(
                            modifier = Modifier.size(NagareLayout.touchMin),
                            contentAlignment = Alignment.Center,
                        ) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = NagareColor.accent,
                            )
                        }
                    } else {
                        NagareCircleIconButton(
                            icon = Icons.Rounded.Refresh,
                            contentDescription = "重新扫描媒体库",
                            onClick = { vm.rescan() },
                        )
                    }
                }
            }

            when {
                uiState.loading -> {
                    LibraryLoadingSkeleton()
                }

                uiState.error != null && uiState.folders.isEmpty() && uiState.matchedClusters.isEmpty() -> {
                    Box(
                        modifier = Modifier.fillMaxSize(),
                        contentAlignment = Alignment.Center,
                    ) {
                        NagareErrorState(
                            message = uiState.error ?: "读取媒体库失败",
                            onRetry = { vm.refresh() },
                        )
                    }
                }

                uiState.folders.isEmpty() && uiState.matchedClusters.isEmpty() && uiState.unmatchedClusters.isEmpty() -> {
                    Box(
                        modifier = Modifier.fillMaxSize(),
                        contentAlignment = Alignment.Center,
                    ) {
                        NagareEmptyState(
                            icon = Icons.Rounded.VideoLibrary,
                            title = "把番剧放进来",
                            description = "选择设备上的番剧文件夹，tomoru 会自动整理集数、加载弹幕并记住观看进度。",
                            primaryLabel = "选择文件夹",
                            onPrimaryClick = { folderPickerLauncher.launch(null) },
                            secondaryLabel = "手动输入路径",
                            onSecondaryClick = { showPathDialog = true },
                        )
                    }
                }

                else -> {
                    LazyColumn(
                        modifier = Modifier.fillMaxSize(),
                        contentPadding = PaddingValues(bottom = NagareSpacing.xl),
                        verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
                    ) {
                        // Identify status strip (running / waiting / error)
                        val identify = uiState.identify
                        if (identify != null && identify.running) {
                            item(key = "identify_progress") {
                                Surface(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    shape = RoundedCornerShape(NagareRadius.md),
                                    color = NagareColor.accentDim,
                                    border = BorderStroke(1.dp, NagareColor.accent.copy(alpha = 0.4f)),
                                ) {
                                    Row(
                                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                        verticalAlignment = Alignment.CenterVertically,
                                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                                    ) {
                                        CircularProgressIndicator(
                                            modifier = Modifier.size(16.dp),
                                            strokeWidth = 2.dp,
                                            color = NagareColor.accent,
                                        )
                                        Text(
                                            text = if (identify.total > 0) {
                                                "正在识别作品 · ${identify.done} / ${identify.total}"
                                            } else {
                                                "正在识别作品…"
                                            },
                                            style = NagareTextStyles.monoCaption,
                                            color = NagareColor.text,
                                        )
                                    }
                                }
                            }
                        } else if (identify != null && identify.waiting == true && identify.error.isNullOrBlank()) {
                            item(key = "identify_waiting") {
                                Surface(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    shape = RoundedCornerShape(NagareRadius.md),
                                    color = NagareColor.tealDim,
                                    border = BorderStroke(1.dp, NagareColor.teal.copy(alpha = 0.35f)),
                                ) {
                                    Row(
                                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                        verticalAlignment = Alignment.CenterVertically,
                                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                                    ) {
                                        Icon(
                                            imageVector = Icons.Rounded.Schedule,
                                            contentDescription = null,
                                            tint = NagareColor.teal,
                                            modifier = Modifier.size(18.dp),
                                        )
                                        Text(
                                            text = "检测到刚写入的文件，稍候自动识别作品…",
                                            style = NagareTextStyles.caption,
                                            color = NagareColor.text,
                                        )
                                    }
                                }
                            }
                        } else if (identify != null && !identify.error.isNullOrBlank()) {
                            item(key = "identify_error") {
                                WarningBanner(
                                    title = "作品识别暂时暂停",
                                    detail = identify.error,
                                    actionLabel = "重试",
                                    onAction = { vm.rescan() },
                                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                )
                            }
                        }

                        // Folder errors & dropped-file warnings
                        if (uiState.folderErrors.isNotEmpty() || uiState.droppedWarnings.isNotEmpty()) {
                            item(key = "warnings") {
                                Column(
                                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    uiState.folderErrors.forEach { folder ->
                                        WarningBanner(
                                            title = "目录访问失败：${folder.path}",
                                            detail = folder.error,
                                            actionLabel = "重扫",
                                            onAction = { vm.rescan() },
                                        )
                                    }
                                    uiState.droppedWarnings.forEach { warning ->
                                        val firstGroup = warning.groups.firstOrNull()
                                        val detail = buildString {
                                            if (firstGroup != null) {
                                                append(firstGroup.message)
                                                if (firstGroup.recovery.isNotBlank()) {
                                                    append(" · ")
                                                    append(firstGroup.recovery)
                                                }
                                            }
                                        }
                                        WarningBanner(
                                            title = "已跳过 ${warning.total} 个文件（${warning.folderPath}）",
                                            detail = detail.ifBlank { null },
                                        )
                                    }
                                }
                            }
                        }

                        // Section 1: Continue Watching
                        if (uiState.continueWatching.isNotEmpty()) {
                            item(key = "continue_watching") {
                                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                                    NagareSectionHeader(
                                        title = "继续观看",
                                        accentBarColor = NagareColor.accent,
                                    )
                                    LazyRow(
                                        contentPadding = PaddingValues(horizontal = NagareSpacing.md),
                                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                                    ) {
                                        items(uiState.continueWatching, key = { it.fileId }) { item ->
                                            val frac = if (item.durationSec > 0.0) {
                                                (item.positionSec / item.durationSec).toFloat().coerceIn(0f, 1f)
                                            } else {
                                                0f
                                            }
                                            val epText = item.episode?.let { "第 $it 集" } ?: "继续观看"
                                            val remain = Formatters.formatRemainingMinutes(
                                                item.positionSec,
                                                item.durationSec,
                                            )
                                            val meta = if (remain.isNotEmpty()) "$epText · $remain" else epText
                                            ContinueWatchingCard(
                                                title = item.title,
                                                episodeMeta = meta,
                                                coverUrl = (item.banner ?: item.cover)?.let { apiClient.artUrl(it) },
                                                progressFraction = frac,
                                                onClick = {
                                                    onPlayFile(
                                                        item.fileId,
                                                        item.title,
                                                        item.episode ?: 0,
                                                        item.positionSec,
                                                    )
                                                },
                                            )
                                        }
                                    }
                                }
                            }
                        }

                        // Section 2: Matched Works 2-column 3:4 Poster Grid
                        if (uiState.matchedClusters.isNotEmpty()) {
                            item(key = "works_header") {
                                NagareSectionHeader(
                                    title = "全部作品",
                                    subtitle = "${uiState.matchedClusters.size} 部",
                                )
                            }

                            val rows = uiState.matchedClusters.chunked(2)
                            items(rows.size, key = { idx -> "row_$idx" }) { rowIdx ->
                                val pair = rows[rowIdx]
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    pair.forEach { cluster ->
                                        LibraryClusterPoster(
                                            cluster = cluster,
                                            apiClient = apiClient,
                                            onClick = {
                                                val targetId = cluster.association?.anilistId
                                                    ?: cluster.matched?.anilistId
                                                    ?: 0
                                                onOpenDetail(targetId, cluster.clusterKey)
                                            },
                                            modifier = Modifier.weight(1f),
                                        )
                                    }
                                    if (pair.size == 1) {
                                        Spacer(Modifier.weight(1f))
                                    }
                                }
                            }
                        }

                        // Section 3: Unmatched Files (collapsed by default per DESIGN.md)
                        if (uiState.unmatchedClusters.isNotEmpty()) {
                            item(key = "unmatched_section") {
                                Column(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(horizontal = NagareSpacing.md),
                                    verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                                ) {
                                    Surface(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(RoundedCornerShape(NagareRadius.md))
                                            .clickable { vm.toggleUnmatchedExpanded() },
                                        shape = RoundedCornerShape(NagareRadius.md),
                                        color = NagareColor.bgCard,
                                        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                                    ) {
                                        Row(
                                            modifier = Modifier
                                                .fillMaxWidth()
                                                .padding(horizontal = 14.dp, vertical = 12.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.SpaceBetween,
                                        ) {
                                            Row(
                                                verticalAlignment = Alignment.CenterVertically,
                                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                            ) {
                                                Text(
                                                    text = "还没认出的 ${uiState.unmatchedClusters.size} 组",
                                                    style = NagareTextStyles.h3,
                                                    color = NagareColor.text,
                                                )
                                                NagareStatusBadge(text = "本地分组", tone = BadgeTone.WARNING)
                                            }
                                            Icon(
                                                imageVector = if (uiState.unmatchedExpanded) {
                                                    Icons.Rounded.ExpandLess
                                                } else {
                                                    Icons.Rounded.ExpandMore
                                                },
                                                contentDescription = null,
                                                tint = NagareColor.textSecondary,
                                            )
                                        }
                                    }

                                    if (uiState.unmatchedExpanded) {
                                        Surface(
                                            modifier = Modifier.fillMaxWidth(),
                                            shape = RoundedCornerShape(NagareRadius.md),
                                            color = NagareColor.bgCard,
                                            border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                                        ) {
                                            Column {
                                                uiState.unmatchedClusters.forEachIndexed { idx, cluster ->
                                                    if (idx > 0) {
                                                        HorizontalDivider(color = NagareColor.hairline)
                                                    }
                                                    Row(
                                                        modifier = Modifier
                                                            .fillMaxWidth()
                                                            .clickable { onOpenDetail(0, cluster.clusterKey) }
                                                            .padding(horizontal = 14.dp, vertical = 12.dp),
                                                        verticalAlignment = Alignment.CenterVertically,
                                                        horizontalArrangement = Arrangement.SpaceBetween,
                                                    ) {
                                                        Column(modifier = Modifier.weight(1f)) {
                                                            Text(
                                                                text = cluster.title,
                                                                style = NagareTextStyles.label,
                                                                color = NagareColor.text,
                                                                maxLines = 1,
                                                                overflow = TextOverflow.Ellipsis,
                                                            )
                                                            Text(
                                                                text = "${cluster.episodeCount} 个视频",
                                                                style = NagareTextStyles.monoCaption,
                                                                color = NagareColor.textSecondary,
                                                            )
                                                        }
                                                        NagareStatusBadge(text = "查看", tone = BadgeTone.ACCENT)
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
            }
        }
    }

    if (showPathDialog) {
        AlertDialog(
            onDismissRequest = { showPathDialog = false },
            containerColor = NagareColor.bgElevated,
            titleContentColor = NagareColor.text,
            textContentColor = NagareColor.textSecondary,
            title = {
                Text(text = "添加媒体文件夹", style = NagareTextStyles.h3)
            },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    Text(
                        text = "可通过系统文件夹选择器选取，或直接输入本机存储路径。",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                    NagareGhostButton(
                        text = "使用系统选择器挑选文件夹",
                        leadingIcon = Icons.Rounded.FolderOpen,
                        onElevated = true,
                        onClick = {
                            showPathDialog = false
                            folderPickerLauncher.launch(null)
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = pathInput,
                        onValueChange = { pathInput = it },
                        singleLine = true,
                        placeholder = {
                            Text(
                                text = "/storage/emulated/0/Movies/Anime",
                                color = NagareColor.textTertiary,
                            )
                        },
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedBorderColor = NagareColor.accent,
                            unfocusedBorderColor = NagareColor.separatorOpaque,
                            focusedTextColor = NagareColor.text,
                            unfocusedTextColor = NagareColor.text,
                            cursorColor = NagareColor.accent,
                        ),
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            },
            confirmButton = {
                NagarePrimaryButton(
                    text = if (uiState.addingFolder) "添加中…" else "添加",
                    enabled = !uiState.addingFolder && pathInput.isNotBlank(),
                    onClick = {
                        val trimmed = pathInput.trim()
                        showPathDialog = false
                        if (trimmed.isNotBlank()) {
                            runWithStoragePermission { vm.addFolder(trimmed) }
                        }
                    },
                )
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = { showPathDialog = false },
                )
            },
        )
    }
}

@Composable
private fun LibraryClusterPoster(
    cluster: WorkCluster,
    apiClient: NagareApiClient,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val completed = LibraryViewModel.countCompletedEpisodes(cluster)
    val total = cluster.episodeCount
    val subtitle = if (completed > 0) "$total 集 · 已看 $completed" else "$total 集"
    val allWatched = total > 0 && completed >= total
    val needsConfirm = cluster.association == null && cluster.confidence < 0.75
    val badgeText = when {
        allWatched -> "已看完"
        needsConfirm -> "待确认"
        else -> null
    }
    val badgeTone = if (allWatched) BadgeTone.SUCCESS else BadgeTone.WARNING
    val palette = Formatters.resolvePosterTone(cluster.posterTones)

    NagarePosterCard(
        title = cluster.association?.title?.takeIf { it.isNotBlank() } ?: cluster.title,
        coverUrl = cluster.cover?.let { apiClient.artUrl(it) },
        subtitle = subtitle,
        badgeText = badgeText,
        badgeTone = badgeTone,
        progressFraction = LibraryViewModel.clusterProgressFraction(cluster),
        accentColor = palette.tone,
        coverBackground = palette.toneFill,
        onClick = onClick,
        modifier = modifier,
    )
}

@Composable
private fun LibraryLoadingSkeleton() {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(NagareSpacing.md),
        verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
    ) {
        Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            NagareShimmerBox(
                modifier = Modifier
                    .weight(1f)
                    .height(140.dp),
            )
            NagareShimmerBox(
                modifier = Modifier
                    .weight(0.6f)
                    .height(140.dp),
            )
        }
        repeat(2) {
            Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                NagareShimmerBox(
                    modifier = Modifier
                        .weight(1f)
                        .aspectRatio(3f / 4f),
                )
                NagareShimmerBox(
                    modifier = Modifier
                        .weight(1f)
                        .aspectRatio(3f / 4f),
                )
            }
        }
    }
}

private fun resolveDocumentTreePath(uri: Uri): String? {
    val docId = runCatching { DocumentsContract.getTreeDocumentId(uri) }.getOrNull() ?: return null
    val parts = docId.split(":", limit = 2)
    if (parts.isEmpty()) return null
    val volume = parts[0]
    val relative = parts.getOrNull(1)?.trimStart('/').orEmpty()
    return when {
        volume.equals("primary", ignoreCase = true) -> {
            val root = Environment.getExternalStorageDirectory().absolutePath
            if (relative.isEmpty()) root else "$root/$relative"
        }
        volume.isNotBlank() && !volume.contains("/") -> {
            if (relative.isEmpty()) "/storage/$volume" else "/storage/$volume/$relative"
        }
        else -> null
    }
}
