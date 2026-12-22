package com.nagare.app.ui.sources

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.NagareApiException
import com.nagare.app.data.SourceOutcome
import com.nagare.app.data.SourcePluginConfigRequest
import com.nagare.app.data.SourcePluginResponse
import com.nagare.app.data.SourcesResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

sealed interface SourceSelfCheckState {
    data object Checking : SourceSelfCheckState
    data class Done(val outcome: SourceOutcome) : SourceSelfCheckState
    data class Error(val message: String) : SourceSelfCheckState
}

data class SourcesExtensionsUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val engineUnavailable: Boolean = false,
    val engineUnavailableMessage: String? = null,
    val plugin: SourcePluginResponse? = null,
    val pluginUnavailableMessage: String? = null,
    val pluginError: String? = null,
    val savingPlugin: Boolean = false,
    val sourcesData: SourcesResponse? = null,
    val rulesUnavailableMessage: String? = null,
    val syncingRules: Boolean = false,
    val reloadingRules: Boolean = false,
    val rulesActionMessage: String? = null,
    val rulesActionError: String? = null,
    val togglingSourceId: String? = null,
    val selfChecks: Map<String, SourceSelfCheckState> = emptyMap(),
    val toastMessage: String? = null,
)

class SourcesExtensionsViewModel(
    private val apiClient: NagareApiClient,
) : ViewModel() {

    private val _uiState = MutableStateFlow(SourcesExtensionsUiState())
    val uiState: StateFlow<SourcesExtensionsUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update {
                it.copy(
                    loading = it.plugin == null && it.sourcesData == null,
                    error = null,
                    engineUnavailable = false,
                    engineUnavailableMessage = null,
                )
            }
            try {
                val (pluginRes, sourcesRes) = coroutineScope {
                    val pluginDef = async { runCatchingCancellable { apiClient.getSourcePlugin() } }
                    val sourcesDef = async { runCatchingCancellable { apiClient.getSources() } }
                    pluginDef.await() to sourcesDef.await()
                }

                val plugin = pluginRes.getOrNull()
                val sources = sourcesRes.getOrNull()
                val pluginErr = pluginRes.exceptionOrNull()
                val sourcesErr = sourcesRes.exceptionOrNull()

                val pluginIs503 = (pluginErr as? NagareApiException)?.statusCode == HTTP_SERVICE_UNAVAILABLE
                val sourcesIs503 = (sourcesErr as? NagareApiException)?.statusCode == HTTP_SERVICE_UNAVAILABLE

                if (plugin == null && sources == null) {
                    if (pluginIs503 || sourcesIs503) {
                        val msg = (sourcesErr?.message ?: pluginErr?.message)
                            ?.takeIf { it.isNotBlank() }
                            ?: "来源与扩展引擎未启用（503）"
                        _uiState.update {
                            it.copy(
                                loading = false,
                                engineUnavailable = true,
                                engineUnavailableMessage = msg,
                                error = null,
                            )
                        }
                    } else {
                        _uiState.update {
                            it.copy(
                                loading = false,
                                error = sourcesErr?.message ?: pluginErr?.message ?: "读取来源与扩展失败",
                            )
                        }
                    }
                    return@launch
                }

                _uiState.update { state ->
                    state.copy(
                        loading = false,
                        error = null,
                        engineUnavailable = false,
                        engineUnavailableMessage = null,
                        plugin = plugin ?: state.plugin,
                        pluginUnavailableMessage = if (plugin == null && pluginErr != null) {
                            pluginErr.message?.takeIf { it.isNotBlank() } ?: "Nagare Source 服务不可用"
                        } else {
                            null
                        },
                        sourcesData = sources ?: state.sourcesData,
                        rulesUnavailableMessage = if (sources == null && sourcesErr != null) {
                            sourcesErr.message?.takeIf { it.isNotBlank() } ?: "声明式规则引擎不可用"
                        } else {
                            null
                        },
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = err.message ?: "读取来源与扩展失败",
                    )
                }
            }
        }
    }

    fun togglePluginEnabled(enabled: Boolean) {
        if (_uiState.value.savingPlugin) return
        val currentConfig = _uiState.value.plugin?.config
        viewModelScope.launch {
            _uiState.update { it.copy(savingPlugin = true, pluginError = null) }
            try {
                val updated = apiClient.updateSourcePluginConfig(
                    SourcePluginConfigRequest(
                        enabled = enabled,
                        executable = currentConfig?.executable,
                        root = currentConfig?.root,
                    ),
                )
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        plugin = updated,
                        pluginError = null,
                        pluginUnavailableMessage = null,
                        toastMessage = if (updated.config.enabled) "已启用 Nagare Source" else "已停用 Nagare Source",
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val msg = err.message.ifBlank { "更新插件开关失败" }
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        pluginError = msg,
                        pluginUnavailableMessage = if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) msg else it.pluginUnavailableMessage,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        pluginError = err.message ?: "更新插件开关失败",
                    )
                }
            }
        }
    }

    fun useBundledPlugin() {
        if (_uiState.value.savingPlugin) return
        viewModelScope.launch {
            _uiState.update { it.copy(savingPlugin = true, pluginError = null) }
            try {
                val updated = apiClient.updateSourcePluginConfig(
                    SourcePluginConfigRequest(
                        enabled = true,
                        executable = null,
                        root = null,
                        useBundled = true,
                    ),
                )
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        plugin = updated,
                        pluginError = null,
                        toastMessage = "已切换为内置 Nagare Source",
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        pluginError = err.message ?: "启用内置插件失败",
                    )
                }
            }
        }
    }

    fun savePluginConfig(
        enabled: Boolean,
        executable: String,
        root: String,
        onSuccess: () -> Unit = {},
    ) {
        if (_uiState.value.savingPlugin) return
        val cleanExec = executable.trim()
        val cleanRoot = root.trim()
        if (enabled && (cleanExec.isEmpty() || cleanRoot.isEmpty())) {
            _uiState.update { it.copy(pluginError = "启用插件时请填写可执行文件与仓库目录的绝对路径") }
            return
        }
        if ((cleanExec.isNotEmpty() && !cleanExec.startsWith("/")) ||
            (cleanRoot.isNotEmpty() && !cleanRoot.startsWith("/"))
        ) {
            _uiState.update { it.copy(pluginError = "插件可执行文件与仓库目录必须是本机绝对路径") }
            return
        }

        viewModelScope.launch {
            _uiState.update { it.copy(savingPlugin = true, pluginError = null) }
            try {
                val updated = apiClient.updateSourcePluginConfig(
                    SourcePluginConfigRequest(
                        enabled = enabled,
                        executable = cleanExec,
                        root = cleanRoot,
                    ),
                )
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        plugin = updated,
                        pluginError = null,
                        toastMessage = if (updated.config.enabled) "已保存并应用 Nagare Source 配置" else "已保存 Nagare Source 配置",
                    )
                }
                onSuccess()
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val msg = err.message.ifBlank { "保存来源插件配置失败" }
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        pluginError = msg,
                        pluginUnavailableMessage = if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) msg else it.pluginUnavailableMessage,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        savingPlugin = false,
                        pluginError = err.message ?: "保存来源插件配置失败",
                    )
                }
            }
        }
    }

    fun saveAndSyncRules(remoteUrl: String, localDir: String) {
        if (_uiState.value.syncingRules || _uiState.value.reloadingRules) return
        val cleanRemote = remoteUrl.trim()
        val cleanLocal = localDir.trim()
        if (cleanRemote.isNotEmpty() && !cleanRemote.startsWith("https://", ignoreCase = true)) {
            _uiState.update {
                it.copy(
                    rulesActionError = "规则仓库地址必须以 https:// 开头",
                    rulesActionMessage = null,
                )
            }
            return
        }
        if (cleanLocal.isNotEmpty() && !cleanLocal.startsWith("/")) {
            _uiState.update {
                it.copy(
                    rulesActionError = "本地规则目录必须是本机绝对路径",
                    rulesActionMessage = null,
                )
            }
            return
        }

        viewModelScope.launch {
            _uiState.update {
                it.copy(
                    syncingRules = true,
                    rulesActionError = null,
                    rulesActionMessage = null,
                )
            }
            try {
                val updatedRules = apiClient.updateRulesConfig(
                    remoteUrl = cleanRemote,
                    localDir = cleanLocal,
                )
                if (cleanRemote.isNotEmpty()) {
                    val syncRes = apiClient.syncSources()
                    val latestSources = apiClient.getSources()
                    val msg = "同步完成 · 新增 ${syncRes.added} / 更新 ${syncRes.updated} / 移除 ${syncRes.removed}"
                    _uiState.update {
                        it.copy(
                            syncingRules = false,
                            sourcesData = latestSources,
                            rulesUnavailableMessage = null,
                            rulesActionMessage = msg,
                            rulesActionError = syncRes.errors.firstOrNull(),
                            toastMessage = msg,
                        )
                    }
                } else {
                    val latestSources = apiClient.getSources()
                    val msg = "已保存规则配置 · 当前加载 ${updatedRules.loaded} 条"
                    _uiState.update {
                        it.copy(
                            syncingRules = false,
                            sourcesData = latestSources,
                            rulesUnavailableMessage = null,
                            rulesActionMessage = msg,
                            rulesActionError = updatedRules.errors.firstOrNull(),
                            toastMessage = msg,
                        )
                    }
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val msg = err.message.ifBlank { "同步规则失败" }
                _uiState.update { state ->
                    val is503 = err.statusCode == HTTP_SERVICE_UNAVAILABLE
                    state.copy(
                        syncingRules = false,
                        rulesActionError = msg,
                        rulesUnavailableMessage = if (is503) msg else state.rulesUnavailableMessage,
                        engineUnavailable = is503 && state.plugin == null && state.sourcesData == null,
                        engineUnavailableMessage = if (is503 && state.plugin == null && state.sourcesData == null) msg else state.engineUnavailableMessage,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        syncingRules = false,
                        rulesActionError = err.message ?: "同步规则失败",
                    )
                }
            }
        }
    }

    fun reloadAndRefresh() {
        if (_uiState.value.reloadingRules || _uiState.value.syncingRules) return
        viewModelScope.launch {
            _uiState.update {
                it.copy(
                    reloadingRules = true,
                    rulesActionError = null,
                    rulesActionMessage = null,
                )
            }
            try {
                val reloadRes = runCatchingCancellable { apiClient.reloadSources() }
                val (pluginRes, sourcesRes) = coroutineScope {
                    val pluginDef = async { runCatchingCancellable { apiClient.getSourcePlugin() } }
                    val sourcesDef = async { runCatchingCancellable { apiClient.getSources() } }
                    pluginDef.await() to sourcesDef.await()
                }
                val plugin = pluginRes.getOrNull()
                val sources = sourcesRes.getOrNull()
                val reloaded = reloadRes.getOrNull()
                val reloadErr = reloadRes.exceptionOrNull()
                val pluginErr = pluginRes.exceptionOrNull()
                val sourcesErr = sourcesRes.exceptionOrNull()
                val msg = reloaded?.let { "已重新加载 ${it.loaded} 条规则" }

                val all503 = plugin == null &&
                    sources == null &&
                    ((pluginErr as? NagareApiException)?.statusCode == HTTP_SERVICE_UNAVAILABLE ||
                        (sourcesErr as? NagareApiException)?.statusCode == HTTP_SERVICE_UNAVAILABLE)

                _uiState.update { state ->
                    state.copy(
                        reloadingRules = false,
                        engineUnavailable = all503,
                        engineUnavailableMessage = if (all503) {
                            sourcesErr?.message ?: pluginErr?.message ?: "来源与扩展引擎未启用（503）"
                        } else {
                            null
                        },
                        plugin = plugin ?: state.plugin,
                        pluginUnavailableMessage = if (plugin == null && pluginErr != null && !all503) {
                            pluginErr.message?.takeIf { it.isNotBlank() } ?: "Nagare Source 服务不可用"
                        } else if (plugin != null) {
                            null
                        } else {
                            state.pluginUnavailableMessage
                        },
                        sourcesData = sources ?: state.sourcesData,
                        rulesUnavailableMessage = if (sources == null && sourcesErr != null && !all503) {
                            sourcesErr.message?.takeIf { it.isNotBlank() } ?: "声明式规则引擎不可用"
                        } else if (sources != null) {
                            null
                        } else {
                            state.rulesUnavailableMessage
                        },
                        rulesActionMessage = msg ?: state.rulesActionMessage,
                        rulesActionError = reloaded?.errors?.firstOrNull() ?: reloadErr?.message,
                        toastMessage = msg ?: reloadErr?.message ?: state.toastMessage,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        reloadingRules = false,
                        rulesActionError = err.message ?: "重新加载失败",
                    )
                }
            }
        }
    }

    fun reloadSources() {
        if (_uiState.value.reloadingRules || _uiState.value.syncingRules) return
        viewModelScope.launch {
            _uiState.update {
                it.copy(
                    reloadingRules = true,
                    rulesActionError = null,
                    rulesActionMessage = null,
                )
            }
            try {
                val reloadRes = apiClient.reloadSources()
                val latestSources = apiClient.getSources()
                val msg = "已重新加载 ${reloadRes.loaded} 条规则"
                _uiState.update {
                    it.copy(
                        reloadingRules = false,
                        sourcesData = latestSources,
                        rulesUnavailableMessage = null,
                        rulesActionMessage = msg,
                        rulesActionError = reloadRes.errors.firstOrNull(),
                        toastMessage = msg,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val msg = err.message.ifBlank { "重新加载规则失败" }
                _uiState.update {
                    it.copy(
                        reloadingRules = false,
                        rulesActionError = msg,
                        rulesUnavailableMessage = if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) msg else it.rulesUnavailableMessage,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        reloadingRules = false,
                        rulesActionError = err.message ?: "重新加载规则失败",
                    )
                }
            }
        }
    }

    fun setSourceEnabled(id: String, enabled: Boolean) {
        if (_uiState.value.togglingSourceId != null) return
        viewModelScope.launch {
            _uiState.update { it.copy(togglingSourceId = id) }
            try {
                apiClient.setSourceEnabled(id, enabled)
                val latestSources = apiClient.getSources()
                _uiState.update {
                    it.copy(
                        togglingSourceId = null,
                        sourcesData = latestSources,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        togglingSourceId = null,
                        toastMessage = err.message ?: "切换规则启用状态失败",
                    )
                }
            }
        }
    }

    fun selfCheckSource(id: String) {
        viewModelScope.launch {
            _uiState.update { state ->
                state.copy(selfChecks = state.selfChecks + (id to SourceSelfCheckState.Checking))
            }
            try {
                val outcome = apiClient.selfCheckSource(id)
                _uiState.update { state ->
                    state.copy(selfChecks = state.selfChecks + (id to SourceSelfCheckState.Done(outcome)))
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { state ->
                    state.copy(
                        selfChecks = state.selfChecks + (
                            id to SourceSelfCheckState.Error(err.message ?: "自检失败")
                        ),
                    )
                }
            }
        }
    }

    fun clearPluginError() {
        _uiState.update { it.copy(pluginError = null) }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    private suspend inline fun <T> runCatchingCancellable(crossinline block: suspend () -> T): Result<T> =
        try {
            Result.success(block())
        } catch (err: CancellationException) {
            throw err
        } catch (err: Exception) {
            Result.failure(err)
        }

    companion object {
        const val HTTP_SERVICE_UNAVAILABLE = 503

        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    SourcesExtensionsViewModel(apiClient) as T
            }
    }
}
