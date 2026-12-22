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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.Extension
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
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
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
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
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import coil.compose.AsyncImage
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
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.detail.WatchlistEditorSheet
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val ProgressTrackColor = Color.White.copy(alpha = 0.14f)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ProfileScreen(
    apiClient: NagareApiClient,
    onOpenDetail: (Int) -> Unit,
    onOpenLibrary: () -> Unit,
    onOpenTorrents: () -> Unit = {},
    onOpenSources: () -> Unit = {},
    onOpenSettings: () -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val vm: ProfileViewModel = viewModel(factory = ProfileViewModel.factory(apiClient, context))
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }

    var showLoginSheet by remember { mutableStateOf(false) }
    var showLogoutDialog by remember { mutableStateOf(false) }
    var editingEntry by remember { mutableStateOf<ListEntry?>(null) }
    var hasCompletedInitialResume by rememberSaveable { mutableStateOf(false) }

    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                if (hasCompletedInitialResume) {
                    vm.refresh()
                } else {
                    hasCompletedInitialResume = true
                }
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose {
            lifecycleOwner.lifecycle.removeObserver(observer)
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
        if (uiState.error != null && uiState.settings == null && uiState.watchlistEntries.isEmpty()) {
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
            ProfileViewModel.filterEntriesForTab(uiState.watchlistEntries, uiState.selectedTab)
        }

        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .statusBarsPadding(),
            contentPadding = PaddingValues(bottom = NagareSpacing.xl),
            verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
        ) {
            // Top bar: "我的" + downloads badge button + settings button
            item(key = "header") {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = "我的",
                        style = NagareTextStyles.h1,
                        color = NagareColor.text,
                    )
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        DownloadBadgeIconButton(
                            activeCount = uiState.totalActiveTransferCount,
                            onClick = onOpenTorrents,
                        )
                        NagareCircleIconButton(
                            icon = Icons.Rounded.Settings,
                            contentDescription = "应用设置",
                            onClick = onOpenSettings,
                        )
                    }
                }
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
                                .clip(CircleShape)
                                .background(if (uiState.loggedIn) NagareColor.accentDim else NagareColor.bgFill),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Person,
                                contentDescription = null,
                                tint = if (uiState.loggedIn) NagareColor.accent else NagareColor.textSecondary,
                            )
                        }
                        Column(
                            modifier = Modifier.weight(1f),
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            Text(
                                text = if (uiState.loggedIn) {
                                    uiState.userEmail?.takeIf { it.isNotBlank() } ?: "已登录账号"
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
                                    "未登录 · 登录后显示弹幕、同步进度"
                                },
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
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

            // Watchlist section header & segmented pills
            item(key = "watchlist_header") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(
                        title = "我的追番",
                        subtitle = if (uiState.loggedIn) "${uiState.watchlistEntries.size} 部" else null,
                    )

                    if (uiState.loading && uiState.settings == null) {
                        NagareShimmerBox(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = NagareSpacing.md)
                                .height(168.dp),
                            cornerRadius = NagareRadius.lg,
                        )
                    } else if (!uiState.loggedIn) {
                        NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                                Text(
                                    text = "登录账号后即可查看与同步你的追番清单。",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.textSecondary,
                                )
                                Row(horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm)) {
                                    NagarePrimaryButton(
                                        text = "立即登录",
                                        onClick = {
                                            vm.clearLoginError()
                                            showLoginSheet = true
                                        },
                                    )
                                    NagareGhostButton(
                                        text = "浏览媒体库",
                                        onClick = onOpenLibrary,
                                    )
                                }
                            }
                        }
                    } else {
                        // 4-state segmented pills with tabular counts
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = NagareSpacing.md),
                            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        ) {
                            WatchlistTab.entries.forEach { tab ->
                                val selected = uiState.selectedTab == tab
                                val count = ProfileViewModel.countEntriesForTab(uiState.watchlistEntries, tab)
                                Row(
                                    modifier = Modifier
                                        .weight(1f)
                                        .height(NagareLayout.touchMin)
                                        .clip(RoundedCornerShape(NagareRadius.full))
                                        .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
                                        .border(
                                            width = 1.dp,
                                            color = if (selected) NagareColor.accent else Color.Transparent,
                                            shape = RoundedCornerShape(NagareRadius.full),
                                        )
                                        .clickable(role = Role.Tab) { vm.selectTab(tab) },
                                    horizontalArrangement = Arrangement.Center,
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Text(
                                        text = tab.label,
                                        style = NagareTextStyles.label.copy(
                                            fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                                        ),
                                        color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                                        maxLines = 1,
                                    )
                                    Spacer(Modifier.width(4.dp))
                                    Text(
                                        text = count.toString(),
                                        style = NagareTextStyles.monoCaption,
                                        color = if (selected) NagareColor.accent else NagareColor.textSecondary,
                                        maxLines = 1,
                                    )
                                }
                            }
                        }

                        if (filteredEntries.isEmpty()) {
                            NagareCard(modifier = Modifier.padding(horizontal = NagareSpacing.md)) {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                ) {
                                    Text(
                                        text = "「${uiState.selectedTab.label}」列表里还没有作品",
                                        style = NagareTextStyles.bodySm,
                                        color = NagareColor.textSecondary,
                                        modifier = Modifier.weight(1f),
                                    )
                                    NagareGhostButton(
                                        text = "去媒体库",
                                        onClick = onOpenLibrary,
                                    )
                                }
                            }
                        }
                    }
                }
            }

            // Watchlist entries (Watching uses featured cards; others use compact cards)
            if (uiState.loggedIn && filteredEntries.isNotEmpty()) {
                if (uiState.selectedTab == WatchlistTab.WATCHING) {
                    items(
                        items = filteredEntries,
                        key = { "watching_${it.anilistId}" },
                    ) { entry ->
                        WatchingFeatureCard(
                            entry = entry,
                            apiClient = apiClient,
                            relativeWatchTime = vm.formatRelativeWatchTime(entry.lastWatchedAt),
                            stepping = entry.anilistId in uiState.steppingIds,
                            onOpenDetail = { onOpenDetail(entry.anilistId) },
                            onStepEpisode = { vm.stepEpisode(entry) },
                            onEdit = { editingEntry = entry },
                            modifier = Modifier.padding(horizontal = NagareSpacing.md),
                        )
                    }
                } else {
                    item(key = "compact_watchlist_group") {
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
                                    if (idx > 0) {
                                        HorizontalDivider(color = NagareColor.hairline)
                                    }
                                    WatchlistCompactCard(
                                        entry = entry,
                                        apiClient = apiClient,
                                        onOpenDetail = { onOpenDetail(entry.anilistId) },
                                        onEdit = { editingEntry = entry },
                                    )
                                }
                            }
                        }
                    }
                }
            }

            // Tools & management grouped card
            item(key = "tools_and_management") {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    NagareSectionHeader(title = "工具与管理")
                    Surface(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = NagareSpacing.md),
                        shape = RoundedCornerShape(NagareRadius.lg),
                        color = NagareColor.bgCard,
                        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                    ) {
                        Column {
                            val activeCount = uiState.totalActiveTransferCount
                            ToolManagementRow(
                                icon = Icons.Rounded.Download,
                                title = "磁力下载任务",
                                trailingText = if (activeCount > 0) "$activeCount 个下载中" else "查看任务",
                                trailingColor = if (activeCount > 0) NagareColor.accent else NagareColor.textSecondary,
                                onClick = onOpenTorrents,
                            )
                            HorizontalDivider(color = NagareColor.hairline)
                            ToolManagementRow(
                                icon = Icons.Rounded.Extension,
                                title = "来源插件与扩展规则",
                                trailingText = uiState.enabledSourcesCount?.let { "已启用 $it 个源" } ?: "管理来源",
                                trailingColor = NagareColor.textSecondary,
                                onClick = onOpenSources,
                            )
                            HorizontalDivider(color = NagareColor.hairline)
                            ToolManagementRow(
                                icon = Icons.Rounded.Settings,
                                title = "应用设置",
                                trailingText = "目录 / 播放 / 缓存 / 更新",
                                trailingColor = NagareColor.textSecondary,
                                onClick = onOpenSettings,
                            )
                        }
                    }
                }
            }
        }
    }

    // Reused WatchlistEditorSheet
    editingEntry?.let { target ->
        WatchlistEditorSheet(
            title = target.media.title,
            coverUrl = target.media.cover?.let { apiClient.artUrl(it) },
            totalEpisodes = target.media.episodes,
            initialStatus = target.status,
            initialEpisode = target.currentEpisode,
            initialScore = target.score,
            isInList = true,
            saving = uiState.savingWatchlistId == target.anilistId,
            onSave = { status, episode, score ->
                vm.saveWatchlistEntry(
                    anilistId = target.anilistId,
                    status = status,
                    currentEpisode = episode,
                    score = score,
                    onSaved = { editingEntry = null },
                )
            },
            onRemove = {
                vm.removeWatchlistEntry(
                    anilistId = target.anilistId,
                    onRemoved = { editingEntry = null },
                )
            },
            onDismiss = { editingEntry = null },
        )
    }

    // Login Bottom Sheet (uses if/else instead of return@ModalBottomSheet)
    if (showLoginSheet) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
        var email by remember { mutableStateOf("") }
        var password by remember { mutableStateOf("") }

        ModalBottomSheet(
            onDismissRequest = { if (!uiState.loggingIn) showLoginSheet = false },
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

                val loginErr = uiState.loginError
                if (!loginErr.isNullOrBlank()) {
                    Text(
                        text = loginErr,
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
                        enabled = !uiState.loggingIn,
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
}

@Composable
private fun DownloadBadgeIconButton(
    activeCount: Int,
    onClick: () -> Unit,
) {
    val desc = if (activeCount > 0) "磁力下载，$activeCount 个活跃任务" else "磁力下载"
    Box(
        modifier = Modifier
            .size(NagareLayout.touchMin)
            .semantics { contentDescription = desc },
        contentAlignment = Alignment.Center,
    ) {
        Box(
            modifier = Modifier
                .size(NagareLayout.touchMin)
                .clip(CircleShape)
                .background(NagareColor.bgFill)
                .clickable(role = Role.Button, onClick = onClick),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Rounded.Download,
                contentDescription = null,
                tint = NagareColor.text,
                modifier = Modifier.size(20.dp),
            )
        }
        if (activeCount > 0) {
            Box(
                modifier = Modifier
                    .align(Alignment.TopEnd)
                    .offset(x = 2.dp, y = (-2).dp)
                    .defaultMinSize(minWidth = 18.dp, minHeight = 18.dp)
                    .clip(CircleShape)
                    .background(NagareColor.accent)
                    .padding(horizontal = 4.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = if (activeCount > 99) "99+" else activeCount.toString(),
                    style = NagareTextStyles.micro.copy(fontWeight = FontWeight.Bold),
                    color = NagareColor.text,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun WatchingFeatureCard(
    entry: ListEntry,
    apiClient: NagareApiClient,
    relativeWatchTime: String?,
    stepping: Boolean,
    onOpenDetail: () -> Unit,
    onStepEpisode: () -> Unit,
    onEdit: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = Formatters.resolvePosterTone(entry.media.posterTones, entry.media.hue)
    val total = entry.media.episodes?.takeIf { it > 0 }
    val current = entry.currentEpisode
    val nextEp = if (total != null) (current + 1).coerceAtMost(total) else current + 1
    val canStep = total == null || current < total
    val progressFraction = if (total != null && total > 0) {
        (current.toFloat() / total.toFloat()).coerceIn(0f, 1f)
    } else {
        0f
    }
    val bannerPath = entry.media.banner?.takeIf { it.isNotBlank() } ?: entry.media.cover
    val seasonLabel = Formatters.formatSeasonLabel(entry.media.season, entry.media.year)
    val statusWord = if (entry.media.status == "RELEASING") "连载中" else "在追"
    val metaLine = listOfNotNull(
        statusWord,
        relativeWatchTime,
        seasonLabel.takeIf { it.isNotBlank() },
    ).joinToString(" · ")

    val cardShape = RoundedCornerShape(NagareRadius.lg)
    Surface(
        modifier = modifier
            .fillMaxWidth()
            .clip(cardShape),
        shape = cardShape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Box(modifier = Modifier.fillMaxWidth()) {
            // Subtle darkened banner background fade
            if (!bannerPath.isNullOrBlank()) {
                AsyncImage(
                    model = apiClient.artUrl(bannerPath),
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier
                        .matchParentSize()
                        .alpha(0.28f),
                )
            }
            Box(
                modifier = Modifier
                    .matchParentSize()
                    .background(
                        Brush.verticalGradient(
                            colors = listOf(
                                NagareColor.bgCard.copy(alpha = 0.72f),
                                NagareColor.bgCard.copy(alpha = 0.94f),
                                NagareColor.bgCard,
                            ),
                        ),
                    ),
            )

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable(onClick = onOpenDetail),
                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                    verticalAlignment = Alignment.Top,
                ) {
                    // Left 3:4 portrait cover
                    Box(
                        modifier = Modifier
                            .width(88.dp)
                            .aspectRatio(3f / 4f)
                            .clip(RoundedCornerShape(NagareRadius.md))
                            .background(palette.toneFill)
                            .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.md)),
                        contentAlignment = Alignment.Center,
                    ) {
                        val coverPath = entry.media.cover
                        if (!coverPath.isNullOrBlank()) {
                            AsyncImage(
                                model = apiClient.artUrl(coverPath),
                                contentDescription = null,
                                contentScale = ContentScale.Crop,
                                modifier = Modifier.fillMaxSize(),
                            )
                        } else {
                            Icon(
                                imageVector = Icons.Rounded.Movie,
                                contentDescription = null,
                                tint = NagareColor.textTertiary,
                                modifier = Modifier.size(28.dp),
                            )
                        }
                    }

                    // Right metadata & progress
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            Box(
                                modifier = Modifier
                                    .size(7.dp)
                                    .clip(CircleShape)
                                    .background(
                                        if (entry.media.status == "RELEASING") {
                                            NagareColor.success
                                        } else {
                                            NagareColor.accent
                                        },
                                    ),
                            )
                            Text(
                                text = metaLine,
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        Text(
                            text = entry.media.title,
                            style = NagareTextStyles.h3,
                            color = NagareColor.text,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )

                        val epText = if (current > 0) "看到第 $current 集" else "尚未开始"
                        val scoreText = entry.score?.takeIf { it > 0 }?.let { " · 我的评分 $it" }.orEmpty()
                        Text(
                            text = "$epText$scoreText",
                            style = NagareTextStyles.bodySm.copy(fontWeight = FontWeight.Medium),
                            color = NagareColor.text,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )

                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            if (total != null) {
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
                                            .fillMaxWidth(progressFraction)
                                            .clip(RoundedCornerShape(NagareRadius.full))
                                            .background(NagareColor.accent),
                                    )
                                }
                            }
                            Text(
                                text = if (total != null) "$current/$total 集" else "$current 集",
                                style = NagareTextStyles.monoCaption,
                                color = NagareColor.textSecondary,
                                maxLines = 1,
                            )
                        }
                    }
                }

                // Bottom touch action row (>= 44dp touch targets)
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    NagarePrimaryButton(
                        text = if (current > 0) "继续看第 $nextEp 集" else "开始观看",
                        leadingIcon = Icons.Rounded.PlayArrow,
                        onClick = onOpenDetail,
                        modifier = Modifier.weight(1f),
                    )
                    if (canStep) {
                        Button(
                            onClick = onStepEpisode,
                            enabled = !stepping,
                            modifier = Modifier
                                .defaultMinSize(minHeight = NagareLayout.touchMin)
                                .alpha(if (stepping) 0.6f else 1f),
                            shape = RoundedCornerShape(NagareRadius.sm),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = NagareColor.bgFill,
                                contentColor = NagareColor.accent,
                                disabledContainerColor = NagareColor.bgFill,
                                disabledContentColor = NagareColor.accent,
                            ),
                            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 10.dp),
                        ) {
                            if (stepping) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(14.dp),
                                    strokeWidth = 2.dp,
                                    color = NagareColor.accent,
                                )
                            } else {
                                Icon(
                                    imageVector = Icons.Rounded.Add,
                                    contentDescription = null,
                                    modifier = Modifier.size(16.dp),
                                )
                            }
                            Spacer(Modifier.width(4.dp))
                            Text(
                                text = if (stepping) "保存中…" else "+1 集",
                                style = NagareTextStyles.label,
                                maxLines = 1,
                            )
                        }
                    }
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Edit,
                        contentDescription = "编辑追番记录",
                        onClick = onEdit,
                    )
                }
            }
        }
    }
}

@Composable
private fun WatchlistCompactCard(
    entry: ListEntry,
    apiClient: NagareApiClient,
    onOpenDetail: () -> Unit,
    onEdit: () -> Unit,
) {
    val palette = Formatters.resolvePosterTone(entry.media.posterTones, entry.media.hue)
    val total = entry.media.episodes?.takeIf { it > 0 }
    val progressFraction = if (total != null && entry.currentEpisode > 0) {
        (entry.currentEpisode.toFloat() / total.toFloat()).coerceIn(0f, 1f)
    } else {
        0f
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 72.dp)
            .clickable(onClick = onOpenDetail)
            .padding(horizontal = 12.dp, vertical = 10.dp),
        horizontalArrangement = Arrangement.spacedBy(12.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(
            modifier = Modifier
                .width(48.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(palette.toneFill),
            contentAlignment = Alignment.Center,
        ) {
            val coverPath = entry.media.cover
            if (!coverPath.isNullOrBlank()) {
                AsyncImage(
                    model = apiClient.artUrl(coverPath),
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.fillMaxSize(),
                )
            } else {
                Icon(
                    imageVector = Icons.Rounded.Movie,
                    contentDescription = null,
                    tint = NagareColor.textTertiary,
                    modifier = Modifier.size(18.dp),
                )
            }
            if (progressFraction > 0f) {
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
                            .fillMaxWidth(progressFraction)
                            .background(NagareColor.accent),
                    )
                }
            }
        }

        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = entry.media.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            val progressText = when {
                total != null -> "${entry.currentEpisode}/$total 集"
                entry.currentEpisode > 0 -> "第 ${entry.currentEpisode} 集"
                else -> "尚未开始"
            }
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = progressText,
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                )
                entry.score?.takeIf { it > 0 }?.let { sc ->
                    NagareStatusBadge(text = "★ $sc", tone = BadgeTone.TEAL, mono = true)
                }
            }
        }

        NagareCircleIconButton(
            icon = Icons.Rounded.Edit,
            contentDescription = "编辑追番记录",
            onClick = onEdit,
        )
    }
}

@Composable
private fun ToolManagementRow(
    icon: ImageVector,
    title: String,
    trailingText: String,
    trailingColor: Color,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 56.dp)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Icon(
            imageVector = icon,
            contentDescription = null,
            tint = NagareColor.textSecondary,
            modifier = Modifier.size(20.dp),
        )
        Text(
            text = title,
            style = NagareTextStyles.label.copy(fontWeight = FontWeight.Medium),
            color = NagareColor.text,
            modifier = Modifier.weight(1f),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Text(
            text = trailingText,
            style = NagareTextStyles.caption,
            color = trailingColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Icon(
            imageVector = Icons.AutoMirrored.Rounded.KeyboardArrowRight,
            contentDescription = null,
            tint = NagareColor.textTertiary,
            modifier = Modifier.size(18.dp),
        )
    }
}
