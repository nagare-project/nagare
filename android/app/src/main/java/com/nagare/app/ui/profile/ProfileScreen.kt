package com.nagare.app.ui.profile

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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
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
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
import com.nagare.app.BuildConfig
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCard
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareDangerButton
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagareOutlinedButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareSectionHeader
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val SpeedPresets = listOf(0.75f, 1.0f, 1.25f, 1.5f)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ProfileScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    onOpenLibrary: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val vm: ProfileViewModel = viewModel(factory = ProfileViewModel.factory(apiClient, context))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }

    var showLoginSheet by remember { mutableStateOf(false) }
    var showLogoutDialog by remember { mutableStateOf(false) }
    var showClearCacheDialog by remember { mutableStateOf(false) }
    var folderPendingRemove by remember { mutableStateOf<LibraryFolder?>(null) }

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
        if (uiState.error != null && uiState.settings == null) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding)
                    .statusBarsPadding(),
                contentAlignment = Alignment.Center,
            ) {
                NagareErrorState(
                    message = uiState.error ?: "读取个人页面失败",
                    onRetry = { vm.refresh() },
                )
            }
            return@Scaffold
        }

        val filteredEntries = remember(uiState.watchlistEntries, uiState.selectedTab) {
            uiState.watchlistEntries.filter { entry ->
                when (uiState.selectedTab) {
                    WatchlistTab.WATCHING -> entry.status.equals("watching", true) || entry.status.equals("current", true)
                    WatchlistTab.PLANNED -> entry.status.equals("planned", true) || entry.status.equals("planning", true)
                    WatchlistTab.COMPLETED -> entry.status.equals("completed", true)
                    WatchlistTab.DROPPED -> entry.status.equals("dropped", true) || entry.status.equals("paused", true)
                }
            }
        }

        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .statusBarsPadding(),
            contentPadding = PaddingValues(bottom = NagareSpacing.xl),
            verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
        ) {
            // Header
            item(key = "header") {
                Text(
                    text = "我的",
                    style = NagareTextStyles.h1,
                    color = NagareColor.text,
                    modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                )
            }

            // Account card
            item(key = "account") {
                NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Box(
                            modifier = Modifier
                                .size(44.dp)
                                .clip(RoundedCornerShape(NagareRadius.full))
                                .background(if (uiState.loggedIn) NagareColor.accentDim else NagareColor.bgFill),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Person,
                                contentDescription = null,
                                tint = if (uiState.loggedIn) NagareColor.accent else NagareColor.textSecondary,
                            )
                        }
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = if (uiState.loggedIn) {
                                    uiState.userEmail ?: "已登录账号"
                                } else {
                                    "未登录"
                                },
                                style = NagareTextStyles.h3,
                                color = NagareColor.text,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = if (uiState.loggedIn) {
                                    "弹幕加载与追番进度同步已启用"
                                } else {
                                    "登录后显示弹幕、同步进度"
                                },
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                            )
                        }
                        if (uiState.loggedIn) {
                            NagareOutlinedButton(
                                text = "退出",
                                onClick = { showLogoutDialog = true },
                            )
                        } else {
                            NagarePrimaryButton(
                                text = "登录",
                                onClick = {
                                    vm.clearLoginError()
                                    showLoginSheet = true
                                },
                            )
                        }
                    }
                }
            }

            // My Watchlist (4 tabs)
            item(key = "watchlist_section") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(
                        title = "我的追番",
                        subtitle = if (uiState.loggedIn) "${uiState.watchlistEntries.size} 部" else null,
                    )

                    if (!uiState.loggedIn) {
                        NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                            Text(
                                text = "登录账号后即可查看与同步你的追番清单。",
                                style = NagareTextStyles.bodySm,
                                color = NagareColor.textSecondary,
                            )
                        }
                    } else {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = NagareSpacing.md),
                            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        ) {
                            WatchlistTab.entries.forEach { tab ->
                                val selected = uiState.selectedTab == tab
                                val count = uiState.watchlistEntries.count { e ->
                                    when (tab) {
                                        WatchlistTab.WATCHING -> e.status.equals("watching", true) || e.status.equals("current", true)
                                        WatchlistTab.PLANNED -> e.status.equals("planned", true) || e.status.equals("planning", true)
                                        WatchlistTab.COMPLETED -> e.status.equals("completed", true)
                                        WatchlistTab.DROPPED -> e.status.equals("dropped", true) || e.status.equals("paused", true)
                                    }
                                }
                                Box(
                                    modifier = Modifier
                                        .weight(1f)
                                        .height(NagareLayout.touchMin)
                                        .clip(RoundedCornerShape(NagareRadius.sm))
                                        .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
                                        .border(
                                            1.dp,
                                            if (selected) NagareColor.accent else Color.Transparent,
                                            RoundedCornerShape(NagareRadius.sm),
                                        )
                                        .clickable { vm.selectTab(tab) },
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = "${tab.label} $count",
                                        style = NagareTextStyles.caption,
                                        color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                                        maxLines = 1,
                                    )
                                }
                            }
                        }

                        if (filteredEntries.isEmpty()) {
                            NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                                Text(
                                    text = "「${uiState.selectedTab.label}」列表里还没有作品",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.textSecondary,
                                )
                            }
                        } else {
                            Surface(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(horizontal = NagareSpacing.md),
                                shape = RoundedCornerShape(NagareRadius.lg),
                                color = NagareColor.bgCard,
                                border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                            ) {
                                Column {
                                    filteredEntries.forEachIndexed { idx, entry ->
                                        if (idx > 0) HorizontalDivider(color = NagareColor.hairline)
                                        WatchlistEntryRow(
                                            entry = entry,
                                            apiClient = apiClient,
                                            onClick = { onOpenDetail(entry.anilistId) },
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // Library Folders list
            item(key = "folders_section") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(
                        title = "媒体库目录",
                        trailing = {
                            NagareGhostButton(text = "管理", onClick = onOpenLibrary)
                        },
                    )
                    NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                        if (uiState.folders.isEmpty()) {
                            Text(
                                text = "尚未添加媒体文件夹，可在「媒体库」页添加本地目录。",
                                style = NagareTextStyles.bodySm,
                                color = NagareColor.textSecondary,
                            )
                        } else {
                            uiState.folders.forEachIndexed { idx, folder ->
                                if (idx > 0) {
                                    HorizontalDivider(
                                        color = NagareColor.hairline,
                                        modifier = Modifier.padding(vertical = 8.dp),
                                    )
                                }
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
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
                                            style = NagareTextStyles.label,
                                            color = NagareColor.text,
                                            maxLines = 2,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                        folder.error?.takeIf { it.isNotBlank() }?.let { err ->
                                            Text(
                                                text = err,
                                                style = NagareTextStyles.caption,
                                                color = NagareColor.warning,
                                                maxLines = 2,
                                            )
                                        }
                                    }
                                    NagareCircleIconButton(
                                        icon = Icons.Rounded.DeleteOutline,
                                        contentDescription = "移除目录",
                                        iconTint = NagareColor.error,
                                        onClick = { folderPendingRemove = folder },
                                    )
                                }
                            }
                        }
                    }
                }
            }

            // Playback & Danmaku defaults
            item(key = "playback_defaults") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(title = "播放与弹幕默认")
                    NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = "默认开启弹幕",
                                    style = NagareTextStyles.label,
                                    color = NagareColor.text,
                                )
                                Text(
                                    text = "打开视频时自动叠加高帧率弹幕层",
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.textSecondary,
                                )
                            }
                            Switch(
                                checked = uiState.defaultDanmakuEnabled,
                                onCheckedChange = { vm.setDefaultDanmakuEnabled(it) },
                                colors = SwitchDefaults.colors(
                                    checkedThumbColor = NagareColor.text,
                                    checkedTrackColor = NagareColor.accent,
                                    uncheckedThumbColor = NagareColor.textSecondary,
                                    uncheckedTrackColor = NagareColor.bgElevated,
                                ),
                            )
                        }

                        HorizontalDivider(
                            color = NagareColor.hairline,
                            modifier = Modifier.padding(vertical = 12.dp),
                        )

                        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                            Text(
                                text = "默认播放倍速",
                                style = NagareTextStyles.label,
                                color = NagareColor.text,
                            )
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                            ) {
                                SpeedPresets.forEach { spd ->
                                    val active = kotlin.math.abs(uiState.defaultPlaybackSpeed - spd) < 0.01f
                                    Box(
                                        modifier = Modifier
                                            .weight(1f)
                                            .height(40.dp)
                                            .clip(RoundedCornerShape(NagareRadius.sm))
                                            .background(if (active) NagareColor.accentDim else NagareColor.bgFill)
                                            .border(
                                                1.dp,
                                                if (active) NagareColor.accent else Color.Transparent,
                                                RoundedCornerShape(NagareRadius.sm),
                                            )
                                            .clickable { vm.setDefaultPlaybackSpeed(spd) },
                                        contentAlignment = Alignment.Center,
                                    ) {
                                        Text(
                                            text = Formatters.formatSpeed(spd),
                                            style = NagareTextStyles.monoCaption,
                                            color = if (active) NagareColor.accent else NagareColor.textSecondary,
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // Cover cache & About
            item(key = "cache_and_about") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(title = "存储与关于")
                    NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                        val cache = uiState.settings?.coverCache
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = "封面缓存",
                                    style = NagareTextStyles.label,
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
                                text = if (uiState.clearingCache) "清理中…" else "清理缓存",
                                enabled = !uiState.clearingCache,
                                onClick = { showClearCacheDialog = true },
                            )
                        }

                        HorizontalDivider(
                            color = NagareColor.hairline,
                            modifier = Modifier.padding(vertical = 12.dp),
                        )

                        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                            ) {
                                Text("应用版本", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
                                Text(
                                    text = "tomoru ${BuildConfig.VERSION_NAME}",
                                    style = NagareTextStyles.monoCaption,
                                    color = NagareColor.text,
                                )
                            }
                            uiState.settings?.let { s ->
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                ) {
                                    Text("核心引擎", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
                                    Text(
                                        text = "v${s.version} (${s.platform}/${s.arch})",
                                        style = NagareTextStyles.monoCaption,
                                        color = NagareColor.text,
                                    )
                                }
                            }
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                            ) {
                                Text("视频解码", style = NagareTextStyles.caption, color = NagareColor.textSecondary)
                                Text(
                                    text = "Media3 ExoPlayer",
                                    style = NagareTextStyles.monoCaption,
                                    color = NagareColor.text,
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    // Login Bottom Sheet
    if (showLoginSheet) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
        var email by remember { mutableStateOf("") }
        var password by remember { mutableStateOf("") }

        ModalBottomSheet(
            onDismissRequest = { showLoginSheet = false },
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
                OutlinedTextField(
                    value = password,
                    onValueChange = { password = it },
                    singleLine = true,
                    label = { Text("密码") },
                    visualTransformation = PasswordVisualTransformation(),
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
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

                uiState.loginError?.takeIf { it.isNotBlank() }?.let { err ->
                    Text(
                        text = err,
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
                        onClick = { showLoginSheet = false },
                        modifier = Modifier.weight(1f),
                    )
                    NagarePrimaryButton(
                        text = if (uiState.loggingIn) "登录中…" else "登录",
                        enabled = !uiState.loggingIn,
                        onClick = {
                            vm.login(email, password) { showLoginSheet = false }
                        },
                        modifier = Modifier.weight(1f),
                    )
                }
                Spacer(Modifier.height(NagareSpacing.lg))
            }
        }
    }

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
}

@Composable
private fun WatchlistEntryRow(
    entry: ListEntry,
    apiClient: NagareApiClient,
    onClick: () -> Unit,
) {
    val palette = Formatters.resolvePosterTone(entry.media.posterTones, entry.media.hue)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 10.dp),
        horizontalArrangement = Arrangement.spacedBy(12.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        AsyncImage(
            model = entry.media.cover?.let { apiClient.artUrl(it) },
            contentDescription = null,
            contentScale = ContentScale.Crop,
            modifier = Modifier
                .width(46.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(palette.toneFill),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(3.dp),
        ) {
            Text(
                text = entry.media.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            val totalStr = entry.media.episodes?.takeIf { it > 0 }?.let { " / $it 集" } ?: " 集"
            Text(
                text = "已看 ${entry.currentEpisode}$totalStr",
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
            )
        }
        entry.score?.takeIf { it > 0 }?.let { sc ->
            NagareStatusBadge(text = "★ $sc", tone = BadgeTone.TEAL, mono = true)
        }
    }
}
