package com.nagare.app.ui.sources

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material.icons.rounded.WarningAmber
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
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.PluginSource
import com.nagare.app.data.RulesInfo
import com.nagare.app.data.SourceInfo
import com.nagare.app.data.SourceOutcome
import com.nagare.app.data.SourcePluginResponse
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareEmptyState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagareOutlinedButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareShimmerBox
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.components.WarningBanner
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

private val RowMinHeight = 52.dp
private val SyncDateTimeFormatter: DateTimeFormatter =
    DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SourcesExtensionsScreen(
    apiClient: NagareApiClient,
    onBack: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val vm: SourcesExtensionsViewModel = viewModel(
        factory = SourcesExtensionsViewModel.factory(apiClient),
    )
    val uiState by vm.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }

    var showPluginSheet by remember { mutableStateOf(false) }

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
                        text = "来源与扩展",
                        style = NagareTextStyles.h2,
                        color = NagareColor.text,
                        modifier = Modifier.weight(1f),
                    )
                    NagareCircleIconButton(
                        icon = Icons.Rounded.Refresh,
                        contentDescription = "重新加载",
                        onClick = { vm.reloadAndRefresh() },
                    )
                }
                HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)
            }
        },
    ) { innerPadding ->
        if (uiState.loading && uiState.plugin == null && uiState.sourcesData == null) {
            SourcesLoadingSkeleton(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            )
        } else if (uiState.engineUnavailable) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                contentAlignment = Alignment.Center,
            ) {
                NagareEmptyState(
                    icon = Icons.Rounded.WarningAmber,
                    title = "来源与扩展引擎未启用",
                    description = uiState.engineUnavailableMessage
                        ?: "当前运行的核心未开启来源插件与磁力规则引擎（503），可稍后重试。",
                    primaryLabel = "重试",
                    onPrimaryClick = { vm.refresh() },
                )
            }
        } else if (uiState.error != null && uiState.plugin == null && uiState.sourcesData == null) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                contentAlignment = Alignment.Center,
            ) {
                NagareErrorState(
                    message = uiState.error ?: "读取来源与扩展失败",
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
                // 1. Nagare Source Plugin Card
                item(key = "nagare_source_plugin") {
                    SourcePluginSectionCard(
                        plugin = uiState.plugin,
                        unavailableMessage = uiState.pluginUnavailableMessage,
                        pluginError = uiState.pluginError,
                        saving = uiState.savingPlugin,
                        onToggleEnabled = { enabled -> vm.togglePluginEnabled(enabled) },
                        onUseBundled = { vm.useBundledPlugin() },
                        onOpenConfig = {
                            vm.clearPluginError()
                            showPluginSheet = true
                        },
                        onRetry = { vm.refresh() },
                    )
                }

                // 2. Declarative YAML Magnet Rules Card
                item(key = "declarative_yaml_rules") {
                    DeclarativeRulesSectionCard(
                        sourcesData = uiState.sourcesData,
                        unavailableMessage = uiState.rulesUnavailableMessage,
                        syncing = uiState.syncingRules,
                        reloading = uiState.reloadingRules,
                        actionMessage = uiState.rulesActionMessage,
                        actionError = uiState.rulesActionError,
                        togglingSourceId = uiState.togglingSourceId,
                        selfChecks = uiState.selfChecks,
                        onSaveAndSync = { remoteUrl, localDir ->
                            vm.saveAndSyncRules(remoteUrl, localDir)
                        },
                        onReloadRules = { vm.reloadSources() },
                        onToggleSource = { id, enabled -> vm.setSourceEnabled(id, enabled) },
                        onSelfCheck = { id -> vm.selfCheckSource(id) },
                        onRetry = { vm.refresh() },
                    )
                }
            }
        }
    }

    if (showPluginSheet) {
        val currentPlugin = uiState.plugin
        PluginConfigBottomSheet(
            initialEnabled = currentPlugin?.config?.enabled ?: false,
            initialExecutable = currentPlugin?.config?.executable.orEmpty(),
            initialRoot = currentPlugin?.config?.root.orEmpty(),
            saving = uiState.savingPlugin,
            error = uiState.pluginError,
            onDismiss = { showPluginSheet = false },
            onSave = { enabled, executable, root ->
                vm.savePluginConfig(
                    enabled = enabled,
                    executable = executable,
                    root = root,
                    onSuccess = { showPluginSheet = false },
                )
            },
        )
    }
}

@Composable
private fun SourcePluginSectionCard(
    plugin: SourcePluginResponse?,
    unavailableMessage: String?,
    pluginError: String?,
    saving: Boolean,
    onToggleEnabled: (Boolean) -> Unit,
    onUseBundled: () -> Unit,
    onOpenConfig: () -> Unit,
    onRetry: () -> Unit,
) {
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(NagareRadius.lg),
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            // Top title row: Nagare Source + status capsule + Switch
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .defaultMinSize(minHeight = RowMinHeight)
                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    ) {
                        Text(
                            text = "Nagare Source",
                            style = NagareTextStyles.h3,
                            color = NagareColor.text,
                        )
                        val (phaseText, phaseTone) = pluginStatusBadge(plugin?.status?.phase)
                        NagareStatusBadge(text = phaseText, tone = phaseTone)
                    }
                    Spacer(Modifier.height(4.dp))
                    Text(
                        text = "统一查找在线与 BT 候选并自动换源",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                    )
                }
                Switch(
                    checked = plugin?.config?.enabled ?: false,
                    enabled = plugin != null && !saving,
                    onCheckedChange = onToggleEnabled,
                    colors = sourcesSwitchColors(),
                )
            }

            if (!unavailableMessage.isNullOrBlank()) {
                Box(modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm)) {
                    WarningBanner(
                        title = "来源插件暂不可用",
                        detail = unavailableMessage,
                        actionLabel = "重试",
                        onAction = onRetry,
                    )
                }
            }

            if (plugin != null) {
                // Bundled plugin hint + action
                plugin.bundled?.let { bundled ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = NagareSpacing.md)
                            .padding(bottom = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    ) {
                        Text(
                            text = if (bundled.active) {
                                "正在使用内置 Nagare Source（仅含 BT 来源）"
                            } else {
                                "安装包内置了 Nagare Source（仅含 BT 来源）"
                            },
                            style = NagareTextStyles.caption,
                            color = NagareColor.textSecondary,
                            modifier = Modifier.weight(1f),
                        )
                        if (!bundled.active) {
                            NagareGhostButton(
                                text = "使用内置插件",
                                enabled = !saving,
                                onClick = onUseBundled,
                            )
                        }
                    }
                }

                // Manifest / status error / path config row
                plugin.status.manifest?.let { manifest ->
                    Text(
                        text = "${manifest.name} · v${manifest.version}",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 2.dp),
                    )
                }
                plugin.status.error?.takeIf { it.isNotBlank() }?.let { err ->
                    Text(
                        text = err,
                        style = NagareTextStyles.caption,
                        color = NagareColor.error,
                        modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 4.dp),
                    )
                }
                plugin.sourcesError?.takeIf { it.isNotBlank() }?.let { err ->
                    Text(
                        text = err,
                        style = NagareTextStyles.caption,
                        color = NagareColor.error,
                        modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 4.dp),
                    )
                }
                if (!pluginError.isNullOrBlank()) {
                    Text(
                        text = pluginError,
                        style = NagareTextStyles.caption,
                        color = NagareColor.error,
                        modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 4.dp),
                    )
                }

                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    val pathSummary = plugin.config.executable?.takeIf { it.isNotBlank() } ?: "未配置自定义路径"
                    Text(
                        text = pathSummary,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier
                            .weight(1f)
                            .padding(end = 12.dp),
                    )
                    NagareOutlinedButton(
                        text = "配置路径",
                        leadingIcon = Icons.Rounded.Settings,
                        enabled = !saving,
                        onClick = onOpenConfig,
                    )
                }

                HorizontalDivider(color = NagareColor.hairline)

                // Published sources list
                Text(
                    text = "已公布来源 · ${plugin.sources.size}",
                    style = NagareTextStyles.label,
                    color = NagareColor.textSecondary,
                    modifier = Modifier.padding(
                        horizontal = NagareSpacing.md,
                        vertical = 10.dp,
                    ),
                )
                if (plugin.sources.isEmpty()) {
                    Text(
                        text = "插件尚未公布可用来源",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        modifier = Modifier
                            .padding(horizontal = NagareSpacing.md)
                            .padding(bottom = NagareSpacing.md),
                    )
                } else {
                    plugin.sources.forEachIndexed { index, source ->
                        if (index > 0) {
                            HorizontalDivider(color = NagareColor.hairline)
                        }
                        PluginSourceRow(source = source)
                    }
                }
            }
        }
    }
}

@Composable
private fun PluginSourceRow(source: PluginSource) {
    val (statusLabel, statusTone) = pluginSourceHealth(source)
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
                text = source.name,
                style = NagareTextStyles.bodySm,
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            val versionSuffix = source.version.takeIf { it.isNotBlank() }?.let { " · v$it" }.orEmpty()
            Text(
                text = "${source.id}$versionSuffix",
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        NagareStatusBadge(text = statusLabel, tone = statusTone)
    }
}

@Composable
private fun DeclarativeRulesSectionCard(
    sourcesData: com.nagare.app.data.SourcesResponse?,
    unavailableMessage: String?,
    syncing: Boolean,
    reloading: Boolean,
    actionMessage: String?,
    actionError: String?,
    togglingSourceId: String?,
    selfChecks: Map<String, SourceSelfCheckState>,
    onSaveAndSync: (remoteUrl: String, localDir: String) -> Unit,
    onReloadRules: () -> Unit,
    onToggleSource: (id: String, enabled: Boolean) -> Unit,
    onSelfCheck: (id: String) -> Unit,
    onRetry: () -> Unit,
) {
    val rules = sourcesData?.rules
    val sources = sourcesData?.sources.orEmpty()
    // Never prefill any default remote URL; mirror only what user previously saved.
    var remoteUrlInput by remember(rules?.remoteUrl) { mutableStateOf(rules?.remoteUrl.orEmpty()) }
    var localDirInput by remember(rules?.localDir) { mutableStateOf(rules?.localDir.orEmpty()) }
    val busy = syncing || reloading

    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(NagareRadius.lg),
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            // Header
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Text(
                    text = "规则来源 · ${rules?.loaded ?: 0} 条已加载",
                    style = NagareTextStyles.h3,
                    color = NagareColor.text,
                )
                Text(
                    text = "声明式 YAML 磁力规则，不预填、不内置任何来源",
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            }

            if (!unavailableMessage.isNullOrBlank()) {
                Box(modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.sm)) {
                    WarningBanner(
                        title = "磁力规则引擎暂不可用",
                        detail = unavailableMessage,
                        actionLabel = "重试",
                        onAction = onRetry,
                    )
                }
            }

            if (rules != null && rules.errors.isNotEmpty()) {
                Box(modifier = Modifier.padding(horizontal = NagareSpacing.md, vertical = 4.dp)) {
                    WarningBanner(
                        title = "${rules.errors.size} 条规则加载失败",
                        detail = rules.errors.joinToString("\n"),
                    )
                }
            }

            if (sourcesData != null) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = NagareSpacing.md, vertical = 8.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    // Remote URL input + solid blue Save & Sync button
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    ) {
                        OutlinedTextField(
                            value = remoteUrlInput,
                            onValueChange = { remoteUrlInput = it },
                            enabled = !busy,
                            singleLine = true,
                            label = { Text("远程规则订阅地址") },
                            placeholder = {
                                Text(
                                    text = "https://...",
                                    style = NagareTextStyles.monoCaption,
                                    color = NagareColor.textTertiary,
                                )
                            },
                            textStyle = NagareTextStyles.monoCaption,
                            shape = RoundedCornerShape(NagareRadius.sm),
                            colors = sourcesFieldColors(),
                            modifier = Modifier.weight(1f),
                        )
                        NagarePrimaryButton(
                            text = if (syncing) "同步中…" else "保存并同步",
                            enabled = !busy,
                            onClick = { onSaveAndSync(remoteUrlInput, localDirInput) },
                        )
                    }

                    // Local directory input + reload button
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                    ) {
                        OutlinedTextField(
                            value = localDirInput,
                            onValueChange = { localDirInput = it },
                            enabled = !busy,
                            singleLine = true,
                            label = { Text("本地规则目录") },
                            placeholder = {
                                Text(
                                    text = "本机规则目录绝对路径（可选）",
                                    style = NagareTextStyles.monoCaption,
                                    color = NagareColor.textTertiary,
                                )
                            },
                            textStyle = NagareTextStyles.monoCaption,
                            shape = RoundedCornerShape(NagareRadius.sm),
                            colors = sourcesFieldColors(),
                            modifier = Modifier.weight(1f),
                        )
                        NagareOutlinedButton(
                            text = if (reloading) "加载中…" else "重新加载",
                            enabled = !busy,
                            onClick = onReloadRules,
                        )
                    }

                    // Effective dir & last sync timestamp
                    RulesMetadataRow(rules = rules)

                    if (!actionMessage.isNullOrBlank()) {
                        Text(
                            text = actionMessage,
                            style = NagareTextStyles.caption,
                            color = NagareColor.success,
                        )
                    }
                    if (!actionError.isNullOrBlank()) {
                        Text(
                            text = actionError,
                            style = NagareTextStyles.caption,
                            color = NagareColor.error,
                        )
                    }
                }

                HorizontalDivider(color = NagareColor.hairline)

                Text(
                    text = "已加载规则 · ${sources.size}",
                    style = NagareTextStyles.label,
                    color = NagareColor.textSecondary,
                    modifier = Modifier.padding(
                        horizontal = NagareSpacing.md,
                        vertical = 10.dp,
                    ),
                )

                if (sources.isEmpty()) {
                    Text(
                        text = "还没有加载任何规则。填写规则地址或本地目录后点击同步或重新加载。",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        modifier = Modifier
                            .padding(horizontal = NagareSpacing.md)
                            .padding(bottom = NagareSpacing.md),
                    )
                } else {
                    sources.forEachIndexed { index, source ->
                        if (index > 0) {
                            HorizontalDivider(color = NagareColor.hairline)
                        }
                        LoadedRuleSourceRow(
                            source = source,
                            checkState = selfChecks[source.id],
                            toggling = togglingSourceId != null,
                            onToggle = { enabled -> onToggleSource(source.id, enabled) },
                            onSelfCheck = { onSelfCheck(source.id) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun RulesMetadataRow(rules: RulesInfo?) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "生效目录",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
            Text(
                text = rules?.dir?.takeIf { it.isNotBlank() } ?: "（未设置）",
                style = NagareTextStyles.monoCaption,
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "上次同步",
                style = NagareTextStyles.caption,
                color = NagareColor.textSecondary,
            )
            Text(
                text = formatSyncTime(rules?.lastSyncAt),
                style = NagareTextStyles.monoCaption,
                color = NagareColor.text,
            )
        }
    }
}

@Composable
private fun LoadedRuleSourceRow(
    source: SourceInfo,
    checkState: SourceSelfCheckState?,
    toggling: Boolean,
    onToggle: (Boolean) -> Unit,
    onSelfCheck: () -> Unit,
) {
    val isChecking = checkState is SourceSelfCheckState.Checking
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = RowMinHeight)
            .padding(horizontal = NagareSpacing.md, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(3.dp),
        ) {
            Text(
                text = source.name,
                style = NagareTextStyles.bodySm,
                color = if (source.enabled) NagareColor.text else NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = source.id,
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            SelfCheckSummary(checkState = checkState)
        }
        NagareOutlinedButton(
            text = if (isChecking) "自检中…" else "自检",
            enabled = source.hasSelfTest && !isChecking,
            onClick = onSelfCheck,
        )
        Switch(
            checked = source.enabled,
            enabled = !toggling,
            onCheckedChange = onToggle,
            colors = sourcesSwitchColors(),
        )
    }
}

@Composable
private fun SelfCheckSummary(checkState: SourceSelfCheckState?) {
    when (checkState) {
        null -> Unit
        SourceSelfCheckState.Checking -> {
            Text(
                text = "正在自检…",
                style = NagareTextStyles.monoCaption,
                color = NagareColor.textSecondary,
            )
        }
        is SourceSelfCheckState.Error -> {
            Text(
                text = checkState.message,
                style = NagareTextStyles.caption,
                color = NagareColor.error,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        is SourceSelfCheckState.Done -> {
            val (badgeText, badgeTone) = outcomeBadge(checkState.outcome)
            val latencyText = if (checkState.outcome.latencyMs > 0L) {
                "${checkState.outcome.latencyMs} ms"
            } else {
                ""
            }
            val reasonText = checkState.outcome.reason?.takeIf { it.isNotBlank() }.orEmpty()
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                NagareStatusBadge(text = badgeText, tone = badgeTone, mono = true)
                if (latencyText.isNotEmpty()) {
                    Text(
                        text = latencyText,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }
            }
            if (reasonText.isNotEmpty()) {
                Text(
                    text = reasonText,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun PluginConfigBottomSheet(
    initialEnabled: Boolean,
    initialExecutable: String,
    initialRoot: String,
    saving: Boolean,
    error: String?,
    onDismiss: () -> Unit,
    onSave: (enabled: Boolean, executable: String, root: String) -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var enabled by remember(initialEnabled) { mutableStateOf(initialEnabled) }
    var executable by remember(initialExecutable) { mutableStateOf(initialExecutable) }
    var root by remember(initialRoot) { mutableStateOf(initialRoot) }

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
                text = "配置 Nagare Source",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .defaultMinSize(minHeight = RowMinHeight),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "启用来源插件",
                    style = NagareTextStyles.bodySm,
                    color = NagareColor.text,
                )
                Switch(
                    checked = enabled,
                    enabled = !saving,
                    onCheckedChange = { enabled = it },
                    colors = sourcesSwitchColors(),
                )
            }
            OutlinedTextField(
                value = executable,
                onValueChange = { executable = it },
                enabled = !saving,
                singleLine = true,
                label = { Text("插件可执行文件路径") },
                placeholder = {
                    Text(
                        text = "/absolute/path/to/nagare-source",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textTertiary,
                    )
                },
                textStyle = NagareTextStyles.monoCaption,
                colors = sourcesFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = root,
                onValueChange = { root = it },
                enabled = !saving,
                singleLine = true,
                label = { Text("Nagare Source 仓库目录") },
                placeholder = {
                    Text(
                        text = "/absolute/path/to/source-repository",
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textTertiary,
                    )
                },
                textStyle = NagareTextStyles.monoCaption,
                colors = sourcesFieldColors(),
                modifier = Modifier.fillMaxWidth(),
            )
            if (!error.isNullOrBlank()) {
                Text(
                    text = error,
                    style = NagareTextStyles.caption,
                    color = NagareColor.errorOnElevated,
                )
            }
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
                    text = if (saving) "应用中…" else "保存并应用",
                    enabled = !saving,
                    onClick = { onSave(enabled, executable, root) },
                    modifier = Modifier.weight(1f),
                )
            }
            Spacer(Modifier.height(NagareSpacing.lg))
        }
    }
}

@Composable
private fun SourcesLoadingSkeleton(modifier: Modifier = Modifier) {
    Column(
        modifier = modifier.padding(NagareSpacing.md),
        verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
    ) {
        NagareShimmerBox(
            modifier = Modifier
                .fillMaxWidth()
                .height(180.dp),
            cornerRadius = NagareRadius.lg,
        )
        NagareShimmerBox(
            modifier = Modifier
                .fillMaxWidth()
                .height(240.dp),
            cornerRadius = NagareRadius.lg,
        )
    }
}

@Composable
private fun sourcesSwitchColors() = SwitchDefaults.colors(
    checkedThumbColor = NagareColor.text,
    checkedTrackColor = NagareColor.accent,
    uncheckedThumbColor = NagareColor.textSecondary,
    uncheckedTrackColor = NagareColor.bgElevated,
)

@Composable
private fun sourcesFieldColors() = OutlinedTextFieldDefaults.colors(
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

private fun pluginStatusBadge(phase: String?): Pair<String, BadgeTone> = when (phase) {
    "ready" -> "已连接" to BadgeTone.SUCCESS
    "starting" -> "启动中" to BadgeTone.TEAL
    "failed" -> "错误" to BadgeTone.ERROR
    "stopped" -> "已停止" to BadgeTone.NEUTRAL
    else -> "未启用" to BadgeTone.NEUTRAL
}

private fun pluginSourceHealth(source: PluginSource): Pair<String, BadgeTone> {
    if (!source.enabled || source.status == "disabled") {
        return "已停用" to BadgeTone.NEUTRAL
    }
    return when (source.status) {
        "healthy" -> "正常" to BadgeTone.SUCCESS
        "degraded", "interactive_required" -> "可用" to BadgeTone.WARNING
        "unavailable" -> "不可用" to BadgeTone.ERROR
        else -> source.status to BadgeTone.NEUTRAL
    }
}

private fun outcomeBadge(outcome: SourceOutcome): Pair<String, BadgeTone> = when (outcome.state) {
    "ok" -> "正常 · ${outcome.count} 条" to BadgeTone.TEAL
    "zero" -> "无结果" to BadgeTone.NEUTRAL
    "dead" -> "源异常" to BadgeTone.ERROR
    "failed" -> "连接失败" to BadgeTone.WARNING
    "disabled" -> "已禁用" to BadgeTone.NEUTRAL
    else -> outcome.state to BadgeTone.NEUTRAL
}

private fun formatSyncTime(epoch: Long?): String {
    if (epoch == null || epoch <= 0L) return "—"
    val epochMs = if (epoch < 10_000_000_000L) epoch * 1000L else epoch
    return Instant.ofEpochMilli(epochMs)
        .atZone(ZoneId.systemDefault())
        .format(SyncDateTimeFormatter)
}
