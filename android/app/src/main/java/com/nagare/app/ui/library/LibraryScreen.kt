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
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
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
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.CreateNewFolder
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Schedule
import androidx.compose.material.icons.rounded.VideoLibrary
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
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
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.data.ContinueWatchingItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SyncFailure
import com.nagare.app.data.WorkCluster
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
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
import kotlinx.coroutines.launch

private const val MAX_CONTINUE_WATCHING = 3
private const val LOW_CONFIDENCE_THRESHOLD = 0.7
private val ProgressTrackColor = Color.White.copy(alpha = 0.12f)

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
    var associatingCluster by remember { mutableStateOf<WorkCluster?>(null) }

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

                uiState.error != null &&
                    uiState.folders.isEmpty() &&
                    uiState.matchedClusters.isEmpty() &&
                    uiState.unmatchedClusters.isEmpty() -> {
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

                uiState.folders.isEmpty() &&
                    uiState.matchedClusters.isEmpty() &&
                    uiState.unmatchedClusters.isEmpty() -> {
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
                        // Sync failure retry banner
                        val syncFailure = uiState.syncFailure
                        if (syncFailure != null) {
                            item(key = "sync_alert") {
                                SyncRetryBanner(
                                    sync = syncFailure,
                                    retrying = uiState.retryingSync,
                                    onRetry = { vm.retrySync() },
                                    modifier = Modifier.padding(horizontal = NagareSpacing.md),
                                )
                            }
                        }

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

                        // Folder errors & expandable dropped-file warnings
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
                                        ExpandableDroppedWarning(warning = warning)
                                    }
                                }
                            }
                        }

                        // Section 1: Continue Watching (up to 3 items)
                        val visibleContinue = uiState.continueWatching.take(MAX_CONTINUE_WATCHING)
                        if (visibleContinue.isNotEmpty()) {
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
                                        items(visibleContinue, key = { it.fileId }) { item ->
                                            LibraryContinueCard(
                                                item = item,
                                                apiClient = apiClient,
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
                                            onOpenDetail = {
                                                val targetId = cluster.association?.anilistId
                                                    ?: cluster.matched?.anilistId
                                                    ?: 0
                                                onOpenDetail(targetId, cluster.clusterKey)
                                            },
                                            onRequestAssociate = { associatingCluster = cluster },
                                            onDismissSynced = { recordAnilistId ->
                                                vm.dismissSyncedElsewhere(cluster.clusterKey, recordAnilistId)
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

                        // Section 3: Unmatched Files (collapsed by default unless all clusters unmatched)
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
                                            .defaultMinSize(minHeight = NagareLayout.touchMin)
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
                                                contentDescription = if (uiState.unmatchedExpanded) "收起" else "展开",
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
                                                    UnmatchedClusterRow(
                                                        cluster = cluster,
                                                        onOpenDetail = { onOpenDetail(0, cluster.clusterKey) },
                                                        onAssociate = { associatingCluster = cluster },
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
        }
    }

    val activeAssociate = associatingCluster
    if (activeAssociate != null) {
        AssociateWorkSheet(
            apiClient = apiClient,
            clusterKey = activeAssociate.clusterKey,
            clusterTitle = activeAssociate.title,
            episodeCount = activeAssociate.episodeCount,
            currentAnilistId = activeAssociate.association?.anilistId ?: activeAssociate.matched?.anilistId,
            currentAssociationMode = activeAssociate.association?.mode,
            onAssociated = { vm.refresh() },
            onDismiss = { associatingCluster = null },
        )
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
private fun SyncRetryBanner(
    sync: SyncFailure,
    retrying: Boolean,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val pendingCount = sync.pending ?: 0
    val title = when {
        pendingCount > 0 -> "$pendingCount 集观看进度待同步到账号"
        !sync.title.isNullOrBlank() -> {
            val epSuffix = sync.episode?.takeIf { it > 0 }?.let { " 第${it}集" }.orEmpty()
            "「${sync.title}$epSuffix」观看进度待同步到账号"
        }
        else -> "有观看进度待同步到账号"
    }
    val detail = listOfNotNull(
        sync.reason?.takeIf { it.isNotBlank() },
        sync.recovery?.takeIf { it.isNotBlank() },
    ).joinToString(" · ")

    val shape = RoundedCornerShape(NagareRadius.md)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.warningDim)
            .border(1.dp, NagareColor.warning.copy(alpha = 0.4f), shape)
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
    ) {
        Icon(
            imageVector = Icons.Rounded.WarningAmber,
            contentDescription = null,
            tint = NagareColor.warning,
            modifier = Modifier.size(18.dp),
        )
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = title,
                style = NagareTextStyles.label,
                color = NagareColor.warning,
            )
            if (detail.isNotBlank()) {
                Spacer(Modifier.height(2.dp))
                Text(
                    text = detail,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            }
        }
        if ((sync.pending ?: 0) > 0) {
            NagareGhostButton(
                text = if (retrying) "重试中…" else "重试",
                enabled = !retrying,
                onClick = onRetry,
            )
        }
    }
}

@Composable
private fun ExpandableDroppedWarning(warning: DroppedWarningSummary) {
    var expanded by remember(warning.folderPath) { mutableStateOf(false) }
    val firstSummary = warning.groups.joinToString("；") { it.message }
    val shape = RoundedCornerShape(NagareRadius.md)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.warningDim)
            .border(1.dp, NagareColor.warning.copy(alpha = 0.4f), shape)
            .clickable { expanded = !expanded }
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = 28.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        ) {
            Icon(
                imageVector = Icons.Rounded.WarningAmber,
                contentDescription = null,
                tint = NagareColor.warning,
                modifier = Modifier.size(18.dp),
            )
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = "已跳过 ${warning.total} 个文件（${warning.folderPath}）",
                    style = NagareTextStyles.label,
                    color = NagareColor.warning,
                )
                if (firstSummary.isNotBlank()) {
                    Spacer(Modifier.height(2.dp))
                    Text(
                        text = firstSummary,
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        maxLines = if (expanded) 4 else 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Icon(
                imageVector = if (expanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                contentDescription = if (expanded) "收起详情" else "展开详情",
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(20.dp),
            )
        }

        if (expanded && warning.groups.isNotEmpty()) {
            HorizontalDivider(color = NagareColor.warning.copy(alpha = 0.25f))
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                warning.groups.forEach { group ->
                    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Text(
                            text = "${group.count} 项 · ${group.message}",
                            style = NagareTextStyles.caption.copy(fontWeight = FontWeight.Medium),
                            color = NagareColor.text,
                        )
                        if (group.recovery.isNotBlank()) {
                            Text(
                                text = "→ ${group.recovery}",
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                            )
                        }
                        group.samples.take(5).forEach { sample ->
                            Text(
                                text = sample,
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun LibraryContinueCard(
    item: ContinueWatchingItem,
    apiClient: NagareApiClient,
    onClick: () -> Unit,
) {
    val frac = if (item.durationSec > 0.0) {
        (item.positionSec / item.durationSec).toFloat().coerceIn(0f, 1f)
    } else {
        0f
    }
    val epText = item.episode?.let { "第 $it 集" } ?: "继续观看"
    val remain = Formatters.formatRemainingMinutes(item.positionSec, item.durationSec)
    val meta = if (remain.isNotEmpty()) "$epText · $remain" else epText
    val coverUrl = (item.banner ?: item.cover)?.let { apiClient.artUrl(it) }
    val shape = RoundedCornerShape(NagareRadius.md)

    Surface(
        modifier = Modifier
            .width(256.dp)
            .clip(shape)
            .clickable(onClick = onClick)
            .semantics { contentDescription = "${item.title} $meta" },
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(16f / 9f)
                    .background(NagareColor.bgElevated),
            ) {
                if (!coverUrl.isNullOrBlank()) {
                    AsyncImage(
                        model = coverUrl,
                        contentDescription = null,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize(),
                    )
                } else {
                    Box(
                        modifier = Modifier.fillMaxSize(),
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Movie,
                            contentDescription = null,
                            tint = NagareColor.textTertiary,
                            modifier = Modifier.size(28.dp),
                        )
                    }
                }

                // Bottom fade scrim
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(
                            Brush.verticalGradient(
                                colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.72f)),
                            ),
                        ),
                )

                // White circular play icon at bottom-right
                Box(
                    modifier = Modifier
                        .align(Alignment.BottomEnd)
                        .padding(end = 10.dp, bottom = 12.dp)
                        .size(38.dp)
                        .clip(CircleShape)
                        .background(Color.White.copy(alpha = 0.94f)),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.PlayArrow,
                        contentDescription = "继续播放",
                        tint = Color.Black,
                        modifier = Modifier.size(22.dp),
                    )
                }

                // Flush 3dp #0a84ff progress bar at bottom
                Box(
                    modifier = Modifier
                        .align(Alignment.BottomStart)
                        .fillMaxWidth()
                        .height(3.dp)
                        .background(ProgressTrackColor),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxHeight()
                            .fillMaxWidth(frac)
                            .background(NagareColor.accent),
                    )
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(3.dp),
            ) {
                Text(
                    text = item.title,
                    style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.text,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = meta,
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun LibraryClusterPoster(
    cluster: WorkCluster,
    apiClient: NagareApiClient,
    onOpenDetail: () -> Unit,
    onRequestAssociate: () -> Unit,
    onDismissSynced: (anilistId: Int) -> Unit,
    modifier: Modifier = Modifier,
) {
    val haptic = LocalHapticFeedback.current
    var showMenu by remember(cluster.clusterKey) { mutableStateOf(false) }

    val completed = LibraryViewModel.countCompletedEpisodes(cluster)
    val total = cluster.episodeCount
    val subtitle = if (completed > 0) "$total 集 · 已看 $completed" else "$total 集"

    val syncedRecords = cluster.association?.syncedElsewhere.orEmpty()
    val hasSyncedConflict = syncedRecords.isNotEmpty()
    val isNoneMode = cluster.association?.mode == "none"
    val needsConfirm = isNoneMode ||
        hasSyncedConflict ||
        (cluster.association == null && cluster.confidence < LOW_CONFIDENCE_THRESHOLD)
    val allWatched = total > 0 && completed >= total
    val hasNewEpisodes = total > 0 && completed in 1 until total

    val badgeText = when {
        needsConfirm -> "待确认"
        allWatched -> "已看完"
        hasNewEpisodes -> "有新集"
        else -> null
    }
    val badgeTone = when {
        needsConfirm -> BadgeTone.WARNING
        allWatched -> BadgeTone.SUCCESS
        else -> BadgeTone.ACCENT
    }

    val displayTitle = cluster.association?.title?.takeIf { it.isNotBlank() }
        ?: cluster.matched?.title?.takeIf { it.isNotBlank() }
        ?: cluster.title
    val coverUrl = cluster.cover?.let { apiClient.artUrl(it) }
    val progressFraction = LibraryViewModel.clusterProgressFraction(cluster)
    val palette = Formatters.resolvePosterTone(cluster.posterTones)
    val cardShape = RoundedCornerShape(NagareRadius.md)

    Box(modifier = modifier) {
        Surface(
            modifier = Modifier
                .fillMaxWidth()
                .clip(cardShape)
                .combinedClickable(
                    onClick = onOpenDetail,
                    onLongClick = {
                        haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                        showMenu = true
                    },
                )
                .semantics {
                    contentDescription = listOfNotNull(displayTitle, subtitle, badgeText)
                        .joinToString("，")
                },
            shape = cardShape,
            color = NagareColor.bgCard,
            border = BorderStroke(1.dp, NagareColor.separatorOpaque),
        ) {
            Column {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .aspectRatio(3f / 4f)
                        .background(palette.toneFill),
                ) {
                    if (!coverUrl.isNullOrBlank()) {
                        AsyncImage(
                            model = coverUrl,
                            contentDescription = null,
                            contentScale = ContentScale.Crop,
                            modifier = Modifier.fillMaxSize(),
                        )
                    } else {
                        Box(
                            modifier = Modifier.fillMaxSize(),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Movie,
                                contentDescription = null,
                                tint = NagareColor.textTertiary,
                                modifier = Modifier.size(28.dp),
                            )
                        }
                    }

                    // Top-left frosted scrim badge
                    if (!badgeText.isNullOrBlank()) {
                        val badgeModifier = Modifier
                            .align(Alignment.TopStart)
                            .padding(6.dp)
                        if (needsConfirm) {
                            NagareStatusBadge(
                                text = badgeText,
                                tone = badgeTone,
                                onCover = true,
                                modifier = badgeModifier.clickable {
                                    if (hasSyncedConflict) {
                                        showMenu = true
                                    } else {
                                        onRequestAssociate()
                                    }
                                },
                            )
                        } else {
                            NagareStatusBadge(
                                text = badgeText,
                                tone = badgeTone,
                                onCover = true,
                                modifier = badgeModifier,
                            )
                        }
                    }

                    // Bottom progress track or per-work hue hairline
                    if (progressFraction != null && progressFraction > 0f) {
                        Box(
                            modifier = Modifier
                                .align(Alignment.BottomStart)
                                .fillMaxWidth()
                                .height(3.dp)
                                .background(ProgressTrackColor),
                        ) {
                            Box(
                                modifier = Modifier
                                    .fillMaxHeight()
                                    .fillMaxWidth(progressFraction.coerceIn(0f, 1f))
                                    .background(NagareColor.accent),
                            )
                        }
                    } else {
                        Box(
                            modifier = Modifier
                                .align(Alignment.BottomStart)
                                .fillMaxWidth()
                                .height(2.dp)
                                .background(palette.tone.copy(alpha = 0.75f)),
                        )
                    }
                }

                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 10.dp, vertical = 9.dp),
                ) {
                    Text(
                        text = displayTitle,
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        color = NagareColor.text,
                        maxLines = 2,
                        minLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Spacer(Modifier.height(3.dp))
                    Text(
                        text = subtitle,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }

        DropdownMenu(
            expanded = showMenu,
            onDismissRequest = { showMenu = false },
            containerColor = NagareColor.bgElevated,
        ) {
            DropdownMenuItem(
                text = {
                    Text(
                        text = "修正作品关联",
                        style = NagareTextStyles.label,
                        color = NagareColor.text,
                    )
                },
                onClick = {
                    showMenu = false
                    onRequestAssociate()
                },
            )
            syncedRecords.forEach { record ->
                val targetName = record.title?.takeIf { it.isNotBlank() } ?: "作品 ${record.anilistId}"
                DropdownMenuItem(
                    text = {
                        Text(
                            text = "忽略同步冲突（$targetName）",
                            style = NagareTextStyles.label,
                            color = NagareColor.accentOnElevated,
                        )
                    },
                    onClick = {
                        showMenu = false
                        onDismissSynced(record.anilistId)
                    },
                )
            }
        }
    }
}

@Composable
private fun UnmatchedClusterRow(
    cluster: WorkCluster,
    onOpenDetail: () -> Unit,
    onAssociate: () -> Unit,
) {
    val metaText = buildString {
        if (cluster.season != null) {
            append("第 ${cluster.season} 季 · ")
        }
        append("${cluster.episodeCount} 个视频")
    }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 56.dp)
            .clickable(onClick = onOpenDetail)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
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
                text = metaText,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }

        val btnShape = RoundedCornerShape(NagareRadius.sm)
        Box(
            modifier = Modifier
                .defaultMinSize(minHeight = 40.dp)
                .clip(btnShape)
                .background(NagareColor.accentDim)
                .border(1.dp, NagareColor.accent.copy(alpha = 0.45f), btnShape)
                .clickable(role = Role.Button, onClick = onAssociate)
                .padding(horizontal = 14.dp, vertical = 9.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = "认作品",
                style = NagareTextStyles.label,
                color = NagareColor.accent,
                maxLines = 1,
            )
        }
    }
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
