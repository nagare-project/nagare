package com.nagare.app.ui.settings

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
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import com.nagare.app.BuildConfig
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SourcePluginResponse
import com.nagare.app.data.TorrentSettings
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareDangerButton
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagareOutlinedButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.WarningBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import kotlin.math.abs
import kotlinx.coroutines.launch

private val SpeedPresets = listOf(0.75f, 1.0f, 1.25f, 1.5f)
private val RowMinHeight = 52.dp

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsScreen(
    apiClient: NagareApiClient,
    onBack: () -> Unit,
    onOpenSources: () -> Unit = {},
    onOpenTorrents: () -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val vm: SettingsViewModel = viewModel(factory = SettingsViewModel.factory(apiClient, context))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val uiScope = rememberCoroutineScope()

    var showLoginSheet by remember { mutableStateOf(false) }
    var showLogoutDialog by remember { mutableStateOf(false) }
    var showAddFolderDialog by remember { mutableStateOf(false) }
    var folderPathInput by remember { mutableStateOf("/storage/emulated/0/Movies") }
    var folderPendingRemove by remember { mutableStateOf<LibraryFolder?>(null) }
    var showTorrentSheet by remember { mutableStateOf(false) }
    var showClearCacheDialog by remember { mutableStateOf(false) }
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
                showAddFolderDialog = true
                uiScope.launch {
                    snackbarHostState.showSnackbar("该目录提供者暂不支持直接路径映射，请手动输入本机存储路径")
                }
            }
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
        topBar = {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(NagareColor.bg)
                    .statusBarsPadding(),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = NagareSpacing.sm, vertical = NagareSpacing.xs),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.xs),
                ) {
                    IconButton(
                        onClick = onBack,
                        modifier = Modifier.size(NagareLayout.touchMin),
                    ) {
                        Icon(
                            imageVector = Icons.AutoMirrored.Rounded.ArrowBack,
                            contentDescription = "返回",
                            tint = NagareColor.text,
                        )
                    }
                    Text(
                        text = "设置",
                        style = NagareTextStyles.h2,
                        color = NagareColor.text,
                        modifier = Modifier.weight(1f),
                    )
                    Text(
                        text = "v${BuildConfig.VERSION_NAME}",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        modifier = Modifier.padding(end = NagareSpacing.sm),
                    )
                }
                HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)
            }
        },
    ) { innerPadding ->
        if (uiState.loading && uiState.settings == null) {
            SettingsLoadingSkeleton(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            )
        } else if (uiState.error != null && uiState.settings == null) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                contentAlignment = Alignment.Center,
            ) {
                NagareErrorState(
                    message = uiState.error ?: "读取设置失败",
                    onRetry = { vm.refresh() },
                )
            }
        } else {
            LazyColumn(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                contentPadding = PaddingValues(
                    horizontal = NagareSpacing.md,
                    vertical = NagareSpacing.md,
                ),
                verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
            ) {
                // 1. Account Group
                item(key = "group_account") {
                    SettingsGroup(title = "账号") {
                        AccountCardContent(
                            loggedIn = uiState.loggedIn,
                            email = uiState.userEmail,
                            onLogin = {
                                vm.clearLoginError()
                                showLoginSheet = true
                            },
                            onLogout = { showLogoutDialog = true },
                        )
                    }
                }

                // 2. Media Library Group
                item(key = "group_library") {
                    SettingsGroup(title = "媒体库") {
                        if (uiState.folders.isEmpty()) {
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .defaultMinSize(minHeight = RowMinHeight)
                                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                                contentAlignment = Alignment.CenterStart,
                            ) {
                                Text(
                                    text = "尚未添加本地媒体文件夹",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.textSecondary,
                                )
                            }
                        } else {
                            uiState.folders.forEachIndexed { index, folder ->
                                if (index > 0) {
                                    HorizontalDivider(color = NagareColor.hairline)
                                }
                                LibraryFolderRow(
                                    folder = folder,
                                    onRemove = { folderPendingRemove = folder },
                                )
                            }
                        }
                        HorizontalDivider(color = NagareColor.hairline)
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = RowMinHeight)
                                .clickable(enabled = !uiState.addingFolder) {
                                    showAddFolderDialog = true
                                }
                                .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Add,
                                contentDescription = null,
                                tint = NagareColor.accent,
                                modifier = Modifier.size(18.dp),
                            )
                            Text(
                                text = if (uiState.addingFolder) "正在添加目录…" else "添加本地文件夹",
                                style = NagareTextStyles.label,
                                color = NagareColor.accent,
                            )
                        }
                    }
                }

                // 3. Playback & Downloads Group
                item(key = "group_playback_download") {
                    SettingsGroup(title = "播放与下载") {
                        // Default danmaku toggle
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = RowMinHeight)
                                .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(
                                modifier = Modifier
                                    .weight(1f)
                                    .padding(end = 12.dp),
                            ) {
                                Text(
                                    text = "默认开启弹幕",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.text,
                                )
                                Text(
                                    text = "打开视频时自动加载弹幕层",
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.textSecondary,
                                )
                            }
                            Switch(
                                checked = uiState.defaultDanmakuEnabled,
                                onCheckedChange = { vm.setDefaultDanmakuEnabled(it) },
                                colors = nagareSwitchColors(),
                            )
                        }

                        HorizontalDivider(color = NagareColor.hairline)

                        // Default playback speed 4-segment selector
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = RowMinHeight)
                                .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Text(
                                text = "默认播放倍速",
                                style = NagareTextStyles.bodySm,
                                color = NagareColor.text,
                            )
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                            ) {
                                SpeedPresets.forEach { spd ->
                                    val selected = abs(uiState.defaultPlaybackSpeed - spd) < 0.01f
                                    Box(
                                        modifier = Modifier
                                            .weight(1f)
                                            .defaultMinSize(minHeight = 40.dp)
                                            .clip(RoundedCornerShape(NagareRadius.sm))
                                            .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
                                            .border(
                                                width = 1.dp,
                                                color = if (selected) NagareColor.accent else Color.Transparent,
                                                shape = RoundedCornerShape(NagareRadius.sm),
                                            )
                                            .clickable { vm.setDefaultPlaybackSpeed(spd) },
                                        contentAlignment = Alignment.Center,
                                    ) {
                                        Text(
                                            text = Formatters.formatSpeed(spd),
                                            style = NagareTextStyles.monoCaption,
                                            color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                                        )
                                    }
                                }
                            }
                        }

                        HorizontalDivider(color = NagareColor.hairline)

                        // Torrent playback & download entry
                        val torrent = uiState.settings?.torrent
                        val torrentSubtitle = buildTorrentSummary(torrent, uiState.torrentUnavailableReason)
                        SettingsNavigationRow(
                            title = "磁力播放与下载",
                            subtitle = torrentSubtitle,
                            subtitleMono = torrent != null && torrent.enabled,
                            onClick = {
                                vm.clearTorrentError()
                                showTorrentSheet = true
                            },
                        )

                        HorizontalDivider(color = NagareColor.hairline)

                        // Source plugins & declarative rules entry
                        val sourcesSubtitle = buildSourcesSummary(
                            plugin = uiState.sourcePlugin,
                            enabledRules = uiState.enabledRulesCount,
                            totalRules = uiState.totalRulesCount,
                        )
                        SettingsNavigationRow(
                            title = "来源插件与扩展规则",
                            subtitle = sourcesSubtitle,
                            onClick = onOpenSources,
                        )
                    }
                }

                // 4. Storage & About Group
                item(key = "group_about_storage") {
                    SettingsGroup(title = "关于与存储") {
                        val cache = uiState.settings?.coverCache
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = RowMinHeight)
                                .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = "封面缓存",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.text,
                                )
                                Text(
                                    text = if (cache != null) {
                                        "${Formatters.formatBytes(cache.bytes)} · ${cache.count} 张"
                                    } else {
                                        "本机封面图片缓存"
                                    },
                                    style = NagareTextStyles.monoCaption,
                                    color = NagareColor.textSecondary,
                                )
                            }
                            NagareOutlinedButton(
                                text = if (uiState.clearingCoverCache) "清理中…" else "清理",
                                enabled = !uiState.clearingCoverCache,
                                onClick = { showClearCacheDialog = true },
                            )
                        }

                        HorizontalDivider(color = NagareColor.hairline)

                        AboutTomoruSection(settings = uiState.settings)
                    }
                }
            }
        }
    }

    // Login BottomSheet
    if (showLoginSheet) {
        LoginBottomSheet(
            loggingIn = uiState.loggingIn,
            loginError = uiState.loginError,
            onDismiss = { showLoginSheet = false },
            onSubmit = { email, password ->
                vm.login(email, password) { showLoginSheet = false }
            },
        )
    }

    // Logout Confirm Dialog
    if (showLogoutDialog) {
        AlertDialog(
            onDismissRequest = { showLogoutDialog = false },
            containerColor = NagareColor.bgElevated,
            title = { Text("确认退出登录", style = NagareTextStyles.h3, color = NagareColor.text) },
            text = {
                Text(
                    "退出后将暂停在线弹幕与进度同步，本地媒体库不受影响。",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textSecondary,
                )
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = { showLogoutDialog = false },
                )
            },
            confirmButton = {
                NagareDangerButton(
                    text = "确认退出",
                    onClick = {
                        showLogoutDialog = false
                        vm.logout()
                    },
                )
            },
        )
    }

    // Add Folder Dialog (SAF + manual path + runtime permission)
    if (showAddFolderDialog) {
        AlertDialog(
            onDismissRequest = { showAddFolderDialog = false },
            containerColor = NagareColor.bgElevated,
            titleContentColor = NagareColor.text,
            textContentColor = NagareColor.textSecondary,
            title = {
                Text(text = "添加本地文件夹", style = NagareTextStyles.h3)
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
                            showAddFolderDialog = false
                            folderPickerLauncher.launch(null)
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = folderPathInput,
                        onValueChange = { folderPathInput = it },
                        singleLine = true,
                        placeholder = {
                            Text(
                                text = "/storage/emulated/0/Movies/Anime",
                                color = NagareColor.textTertiary,
                            )
                        },
                        colors = darkFieldColors(),
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            },
            confirmButton = {
                NagarePrimaryButton(
                    text = if (uiState.addingFolder) "添加中…" else "添加",
                    enabled = !uiState.addingFolder && folderPathInput.isNotBlank(),
                    onClick = {
                        val trimmed = folderPathInput.trim()
                        showAddFolderDialog = false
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
                    onClick = { showAddFolderDialog = false },
                )
            },
        )
    }

    // Remove Folder Confirm Dialog
    folderPendingRemove?.let { target ->
        AlertDialog(
            onDismissRequest = { folderPendingRemove = null },
            containerColor = NagareColor.bgElevated,
            title = { Text("移除媒体目录", style = NagareTextStyles.h3, color = NagareColor.text) },
            text = {
                Text(
                    "仅从 tomoru 媒体库移除「${target.path}」，不会删除设备上的视频文件。",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textSecondary,
                )
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = { folderPendingRemove = null },
                )
            },
            confirmButton = {
                NagareDangerButton(
                    text = "确认移除",
                    onClick = {
                        folderPendingRemove = null
                        vm.removeFolder(target.id)
                    },
                )
            },
        )
    }

    // Clear Cover Cache Confirm Dialog
    if (showClearCacheDialog) {
        AlertDialog(
            onDismissRequest = { showClearCacheDialog = false },
            containerColor = NagareColor.bgElevated,
            title = { Text("清理封面缓存", style = NagareTextStyles.h3, color = NagareColor.text) },
            text = {
                Text(
                    "清理后浏览时会重新按需下载封面图片。",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.textSecondary,
                )
            },
            dismissButton = {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = { showClearCacheDialog = false },
                )
            },
            confirmButton = {
                NagareDangerButton(
                    text = "确认清理",
                    onClick = {
                        showClearCacheDialog = false
                        vm.clearCoverCache()
                    },
                )
            },
        )
    }

    // Torrent Config BottomSheet
    if (showTorrentSheet) {
        TorrentConfigBottomSheet(
            torrent = uiState.settings?.torrent,
            unavailableReason = uiState.torrentUnavailableReason,
            actionError = uiState.torrentActionError,
            saving = uiState.savingTorrentConfig,
            clearingCache = uiState.clearingTorrentCache,
            onDismiss = { showTorrentSheet = false },
            onSave = { dir, seedAfterDownload, defaultTrackers, portFwd, trackers, port ->
                vm.saveTorrentConfig(
                    downloadDir = dir,
                    seedAfterDownload = seedAfterDownload,
                    useDefaultTrackers = defaultTrackers,
                    portForwarding = portFwd,
                    trackersText = trackers,
                    listenPortText = port,
                )
            },
            onClearCache = { vm.clearTorrentCache() },
            onOpenTorrents = {
                showTorrentSheet = false
                onOpenTorrents()
            },
        )
    }
}

@Composable
private fun SettingsGroup(
    title: String,
    content: @Composable ColumnScope.() -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm)) {
        Text(
            text = title,
            style = NagareTextStyles.label,
            color = NagareColor.textSecondary,
            modifier = Modifier.padding(horizontal = NagareSpacing.xs),
        )
        Surface(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(NagareRadius.lg),
            color = NagareColor.bgCard,
            border = BorderStroke(1.dp, NagareColor.separatorOpaque),
        ) {
            Column(content = content)
        }
    }
}

@Composable
private fun AccountCardContent(
    loggedIn: Boolean,
    email: String?,
    onLogin: () -> Unit,
    onLogout: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = RowMinHeight)
            .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Box(
            modifier = Modifier
                .size(40.dp)
                .clip(CircleShape)
                .background(if (loggedIn) NagareColor.accentDim else NagareColor.bgFill),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Rounded.Person,
                contentDescription = null,
                tint = if (loggedIn) NagareColor.accent else NagareColor.textSecondary,
                modifier = Modifier.size(20.dp),
            )
        }
        Column(modifier = Modifier.weight(1f)) {
            if (loggedIn) {
                Text(
                    text = email?.takeIf { it.isNotBlank() } ?: "已登录账号",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.text,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Spacer(Modifier.height(2.dp))
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Box(
                        modifier = Modifier
                            .size(7.dp)
                            .clip(CircleShape)
                            .background(NagareColor.success),
                    )
                    Text(
                        text = "已登录 · 弹幕与进度同步正常",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            } else {
                Text(
                    text = "未登录",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.text,
                )
                Spacer(Modifier.height(2.dp))
                Text(
                    text = "登录后显示弹幕、同步进度",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            }
        }
        if (loggedIn) {
            NagareOutlinedButton(
                text = "退出",
                onClick = onLogout,
            )
        } else {
            NagarePrimaryButton(
                text = "登录",
                onClick = onLogin,
            )
        }
    }
}

@Composable
private fun LibraryFolderRow(
    folder: LibraryFolder,
    onRemove: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = RowMinHeight)
            .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Icon(
            imageVector = Icons.Rounded.Folder,
            contentDescription = null,
            tint = if (folder.error != null) NagareColor.warning else NagareColor.textSecondary,
            modifier = Modifier.size(20.dp),
        )
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = folder.path,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.text,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            folder.error?.takeIf { it.isNotBlank() }?.let { err ->
                Spacer(Modifier.height(2.dp))
                Text(
                    text = err,
                    style = NagareTextStyles.caption,
                    color = NagareColor.warning,
                    maxLines = 2,
                )
            }
            val droppedTotal = folder.dropped?.total ?: 0
            if (droppedTotal > 0) {
                Spacer(Modifier.height(2.dp))
                Text(
                    text = "已跳过 $droppedTotal 个无法识别的文件",
                    style = NagareTextStyles.caption,
                    color = NagareColor.warning,
                )
            }
        }
        NagareCircleIconButton(
            icon = Icons.Rounded.DeleteOutline,
            contentDescription = "移除目录",
            iconTint = NagareColor.error,
            onClick = onRemove,
        )
    }
}

@Composable
private fun SettingsNavigationRow(
    title: String,
    subtitle: String,
    onClick: () -> Unit,
    subtitleMono: Boolean = false,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = RowMinHeight)
            .clickable(onClick = onClick)
            .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = title,
                style = NagareTextStyles.bodySm,
                color = NagareColor.text,
            )
            Spacer(Modifier.height(2.dp))
            Text(
                text = subtitle,
                style = if (subtitleMono) NagareTextStyles.monoCaption else NagareTextStyles.caption,
                color = NagareColor.textSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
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
private fun AboutTomoruSection(settings: com.nagare.app.data.SettingsResponse?) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = "关于 tomoru",
            style = NagareTextStyles.bodySm,
            color = NagareColor.text,
        )
        AboutKeyValueRow("应用版本", "v${BuildConfig.VERSION_NAME}", mono = true)
        if (settings != null) {
            AboutKeyValueRow(
                "核心引擎",
                "v${settings.version} (${settings.platform}/${settings.arch})",
                mono = true,
            )
            if (settings.dataDir.isNotBlank()) {
                AboutKeyValueRow("数据目录", settings.dataDir, mono = true)
            }
            if (settings.logPath.isNotBlank()) {
                AboutKeyValueRow("日志路径", settings.logPath, mono = true)
            }
        }
        AboutKeyValueRow("视频解码", "Media3 ExoPlayer", mono = true)
        AboutKeyValueRow("许可说明", "AGPL-3.0 开源 · 不上传任何遥测数据", mono = false)
    }
}

@Composable
private fun AboutKeyValueRow(
    label: String,
    value: String,
    mono: Boolean,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.Top,
    ) {
        Text(
            text = label,
            style = NagareTextStyles.caption,
            color = NagareColor.textSecondary,
            modifier = Modifier.padding(end = 12.dp),
        )
        Text(
            text = value,
            style = if (mono) NagareTextStyles.monoCaption else NagareTextStyles.caption,
            color = NagareColor.text,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun LoginBottomSheet(
    loggingIn: Boolean,
    loginError: String?,
    onDismiss: () -> Unit,
    onSubmit: (email: String, password: String) -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var email by remember { mutableStateOf("") }
    var password by remember { mutableStateOf("") }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = NagareSpacing.lg, vertical = NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = "登录账号",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            Text(
                text = "登录后即可加载在线弹幕并同步追番观看进度。",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
            OutlinedTextField(
                value = email,
                onValueChange = { email = it },
                singleLine = true,
                label = { Text("邮箱") },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Email),
                colors = darkFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = password,
                onValueChange = { password = it },
                singleLine = true,
                label = { Text("密码") },
                visualTransformation = PasswordVisualTransformation(),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                colors = darkFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )
            if (!loginError.isNullOrBlank()) {
                Text(
                    text = loginError,
                    style = NagareTextStyles.caption,
                    color = NagareColor.errorOnElevated,
                )
            }
            Spacer(Modifier.height(4.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                NagareGhostButton(
                    text = "取消",
                    onElevated = true,
                    onClick = onDismiss,
                    modifier = Modifier.weight(1f),
                )
                NagarePrimaryButton(
                    text = if (loggingIn) "登录中…" else "登录",
                    enabled = !loggingIn,
                    onClick = { onSubmit(email, password) },
                    modifier = Modifier.weight(1f),
                )
            }
            Spacer(Modifier.height(NagareSpacing.lg))
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TorrentConfigBottomSheet(
    torrent: TorrentSettings?,
    unavailableReason: String?,
    actionError: String?,
    saving: Boolean,
    clearingCache: Boolean,
    onDismiss: () -> Unit,
    onSave: (
        downloadDir: String,
        seedAfterDownload: Boolean,
        useDefaultTrackers: Boolean,
        portForwarding: Boolean,
        trackersText: String,
        listenPortText: String,
    ) -> Unit,
    onClearCache: () -> Unit,
    onOpenTorrents: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val initialCustomDir = remember(torrent) {
        if (torrent == null || torrent.downloadDirIsDefault) "" else torrent.downloadDir
    }
    var downloadDir by remember(torrent) { mutableStateOf(initialCustomDir) }
    var pickerHint by remember { mutableStateOf<String?>(null) }
    var seedAfterDownload by remember(torrent) { mutableStateOf(torrent?.seedAfterDownload ?: true) }
    var useDefaultTrackers by remember(torrent) { mutableStateOf(torrent?.useDefaultTrackers ?: true) }
    var portForwarding by remember(torrent) { mutableStateOf(torrent?.portForwarding ?: false) }
    var trackersText by remember(torrent) { mutableStateOf(torrent?.trackers?.joinToString("\n").orEmpty()) }
    var listenPortText by remember(torrent) { mutableStateOf((torrent?.listenPort ?: 0).toString()) }

    val context = LocalContext.current
    val downloadDirPicker = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.OpenDocumentTree(),
    ) { treeUri: Uri? ->
        if (treeUri != null) {
            runCatching {
                context.contentResolver.takePersistableUriPermission(
                    treeUri,
                    Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION,
                )
            }
            val resolved = resolveDocumentTreePath(treeUri)
            if (!resolved.isNullOrBlank()) {
                downloadDir = resolved
                pickerHint = null
            } else {
                pickerHint = "该目录提供者暂不支持直接路径映射，请手动输入本机存储路径"
            }
        }
    }

    val engineEnabled = torrent?.enabled == true
    val controlsEnabled = engineEnabled && !saving && !clearingCache

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = NagareSpacing.lg, vertical = NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "磁力播放与下载配置",
                    style = NagareTextStyles.h2,
                    color = NagareColor.text,
                )
                NagareGhostButton(
                    text = "查看下载任务",
                    leadingIcon = Icons.Rounded.Download,
                    onElevated = true,
                    onClick = onOpenTorrents,
                )
            }

            if (!engineEnabled || !unavailableReason.isNullOrBlank()) {
                WarningBanner(
                    title = "磁力引擎不可用",
                    detail = unavailableReason ?: "当前核心未启用磁力引擎，相关设置暂不可修改。",
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(
                    value = downloadDir,
                    onValueChange = {
                        downloadDir = it
                        pickerHint = null
                    },
                    enabled = controlsEnabled,
                    singleLine = true,
                    label = { Text("下载目录（绝对路径）") },
                    placeholder = {
                        Text(
                            text = torrent?.downloadDir?.takeIf { it.isNotBlank() } ?: "留空使用默认下载目录",
                            style = NagareTextStyles.monoCaption,
                            color = NagareColor.textTertiary,
                        )
                    },
                    textStyle = NagareTextStyles.monoCaption,
                    colors = darkFieldColors(),
                    modifier = Modifier.weight(1f),
                )
                NagareOutlinedButton(
                    text = "选择",
                    leadingIcon = Icons.Rounded.FolderOpen,
                    enabled = controlsEnabled,
                    onClick = { downloadDirPicker.launch(null) },
                )
            }
            if (!pickerHint.isNullOrBlank()) {
                Text(
                    text = pickerHint!!,
                    style = NagareTextStyles.caption,
                    color = NagareColor.warning,
                )
            }
            Text(
                text = "留空使用默认目录；未完成的下载放在 .nagare-incomplete 子目录，完成后自动加入媒体库。",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )

            TorrentSwitchRow(
                title = "下载完成后持续做种",
                subtitle = "下载完成并加入媒体库后继续向其他节点分享；退至后台时将自动挂起以节省电量。关闭后会立即停止所有正在做种的任务（不影响已入库文件）。默认开启。",
                checked = seedAfterDownload,
                enabled = controlsEnabled,
                onCheckedChange = { seedAfterDownload = it },
            )
            TorrentSwitchRow(
                title = if ((torrent?.defaultTrackers?.size ?: 0) > 0) {
                    "使用默认 Tracker（${torrent?.defaultTrackers?.size ?: 0} 条）"
                } else {
                    "使用默认 Tracker"
                },
                subtitle = "为公开磁力补充公共 Tracker 以加快寻找节点",
                checked = useDefaultTrackers,
                enabled = controlsEnabled,
                onCheckedChange = { useDefaultTrackers = it },
            )
            TorrentSwitchRow(
                title = "端口转发（UPnP / NAT-PMP）",
                subtitle = "尝试将监听端口映射到外部网络",
                checked = portForwarding,
                enabled = controlsEnabled,
                onCheckedChange = { portForwarding = it },
            )

            OutlinedTextField(
                value = listenPortText,
                onValueChange = { listenPortText = it },
                enabled = controlsEnabled,
                singleLine = true,
                label = { Text("监听端口（0–65535，0 为随机）") },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                textStyle = NagareTextStyles.monoCaption,
                colors = darkFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )

            OutlinedTextField(
                value = trackersText,
                onValueChange = { trackersText = it },
                enabled = controlsEnabled,
                minLines = 3,
                maxLines = 5,
                label = { Text("自定义 Tracker（每行一条）") },
                placeholder = {
                    Text(
                        text = "udp://tracker.example.org:6969/announce",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textTertiary,
                    )
                },
                textStyle = NagareTextStyles.monoCaption,
                colors = darkFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )

            if (torrent?.restartRequired == true) {
                WarningBanner(
                    title = "需要重启生效",
                    detail = "端口或端口映射改动已保存，将在下次启动 tomoru 后生效。",
                )
            }

            if (!actionError.isNullOrBlank()) {
                Text(
                    text = actionError,
                    style = NagareTextStyles.caption,
                    color = NagareColor.errorOnElevated,
                )
            }

            HorizontalDivider(color = NagareColor.hairline)

            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .defaultMinSize(minHeight = RowMinHeight),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = "磁力分片缓存",
                        style = NagareTextStyles.bodySm,
                        color = NagareColor.text,
                    )
                    Text(
                        text = Formatters.formatBytes(torrent?.cacheBytes ?: 0L),
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
                NagareOutlinedButton(
                    text = if (clearingCache) "清理中…" else "清理磁力分片缓存",
                    enabled = engineEnabled && !clearingCache && !saving,
                    onClick = onClearCache,
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                NagareGhostButton(
                    text = "关闭",
                    onElevated = true,
                    onClick = onDismiss,
                    modifier = Modifier.weight(1f),
                )
                NagarePrimaryButton(
                    text = if (saving) "保存中…" else "保存配置",
                    enabled = controlsEnabled,
                    onClick = {
                        onSave(
                            downloadDir,
                            seedAfterDownload,
                            useDefaultTrackers,
                            portForwarding,
                            trackersText,
                            listenPortText,
                        )
                    },
                    modifier = Modifier.weight(1f),
                )
            }
            Spacer(Modifier.height(NagareSpacing.lg))
        }
    }
}

@Composable
private fun TorrentSwitchRow(
    title: String,
    subtitle: String,
    checked: Boolean,
    enabled: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = RowMinHeight),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Column(
            modifier = Modifier
                .weight(1f)
                .padding(end = 12.dp),
        ) {
            Text(
                text = title,
                style = NagareTextStyles.bodySm,
                color = if (enabled) NagareColor.text else NagareColor.textSecondary,
            )
            Text(
                text = subtitle,
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
        }
        Switch(
            checked = checked,
            enabled = enabled,
            onCheckedChange = onCheckedChange,
            colors = nagareSwitchColors(),
        )
    }
}

@Composable
private fun SettingsLoadingSkeleton(modifier: Modifier = Modifier) {
    Column(
        modifier = modifier.padding(NagareSpacing.md),
        verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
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

@Composable
private fun nagareSwitchColors() = SwitchDefaults.colors(
    checkedThumbColor = NagareColor.text,
    checkedTrackColor = NagareColor.accent,
    uncheckedThumbColor = NagareColor.textSecondary,
    uncheckedTrackColor = NagareColor.bgElevated,
)

@Composable
private fun darkFieldColors() = OutlinedTextFieldDefaults.colors(
    focusedBorderColor = NagareColor.accent,
    unfocusedBorderColor = NagareColor.separatorOpaque,
    disabledBorderColor = NagareColor.hairline,
    focusedTextColor = NagareColor.text,
    unfocusedTextColor = NagareColor.text,
    disabledTextColor = NagareColor.textSecondary,
    focusedLabelColor = NagareColor.accentOnElevated,
    unfocusedLabelColor = NagareColor.textSecondary,
    cursorColor = NagareColor.accent,
)

private fun buildTorrentSummary(
    torrent: TorrentSettings?,
    unavailableReason: String?,
): String {
    if (torrent == null) {
        return unavailableReason ?: "当前核心未启用磁力引擎"
    }
    if (!torrent.enabled) {
        return unavailableReason ?: "磁力引擎不可用"
    }
    val dirLabel = torrent.downloadDir.ifBlank { "默认目录" }
    val cacheLabel = Formatters.formatBytes(torrent.cacheBytes)
    val restartSuffix = if (torrent.restartRequired) " · 需重启生效" else ""
    return "$dirLabel · 缓存 $cacheLabel$restartSuffix"
}

private fun buildSourcesSummary(
    plugin: SourcePluginResponse?,
    enabledRules: Int,
    totalRules: Int,
): String {
    val pluginLabel = when (plugin?.status?.phase) {
        "ready" -> "Nagare Source 已连接"
        "starting" -> "Nagare Source 启动中"
        "failed" -> "Nagare Source 错误"
        "stopped" -> "Nagare Source 已停止"
        "disabled" -> "Nagare Source 未启用"
        else -> "Nagare Source 未读取"
    }
    val rulesLabel = if (totalRules > 0) {
        "已启用 $enabledRules/$totalRules 条规则"
    } else {
        "已启用 $enabledRules 条规则"
    }
    return "$pluginLabel · $rulesLabel"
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
