package com.nagare.app.ui.settings

import android.content.Context
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.NagareApiException
import com.nagare.app.data.SettingsResponse
import com.nagare.app.data.SourcePluginResponse
import com.nagare.app.data.TorrentConfigRequest
import com.nagare.app.data.TorrentSettings
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.profile.ProfileViewModel
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

interface PlaybackPreferences {
    fun getDefaultDanmakuEnabled(): Boolean
    fun setDefaultDanmakuEnabled(enabled: Boolean)
    fun getDefaultPlaybackSpeed(): Float
    fun setDefaultPlaybackSpeed(speed: Float)
}

class AndroidPlaybackPreferences(appContext: Context) : PlaybackPreferences {
    private val prefs = appContext.applicationContext.getSharedPreferences(
        ProfileViewModel.PREFS_NAME,
        Context.MODE_PRIVATE,
    )

    override fun getDefaultDanmakuEnabled(): Boolean =
        prefs.getBoolean(ProfileViewModel.KEY_DEFAULT_DANMAKU, true)

    override fun setDefaultDanmakuEnabled(enabled: Boolean) {
        prefs.edit().putBoolean(ProfileViewModel.KEY_DEFAULT_DANMAKU, enabled).apply()
    }

    override fun getDefaultPlaybackSpeed(): Float =
        prefs.getFloat(ProfileViewModel.KEY_DEFAULT_SPEED, 1.0f)

    override fun setDefaultPlaybackSpeed(speed: Float) {
        prefs.edit().putFloat(ProfileViewModel.KEY_DEFAULT_SPEED, speed).apply()
    }
}

data class SettingsUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val settings: SettingsResponse? = null,
    val folders: List<LibraryFolder> = emptyList(),
    val loggedIn: Boolean = false,
    val userEmail: String? = null,
    val defaultDanmakuEnabled: Boolean = true,
    val defaultPlaybackSpeed: Float = 1.0f,
    val sourcePlugin: SourcePluginResponse? = null,
    val enabledRulesCount: Int = 0,
    val totalRulesCount: Int = 0,
    val loggingIn: Boolean = false,
    val loginError: String? = null,
    val addingFolder: Boolean = false,
    val clearingCoverCache: Boolean = false,
    val savingTorrentConfig: Boolean = false,
    val clearingTorrentCache: Boolean = false,
    val torrentActionError: String? = null,
    val torrentUnavailableReason: String? = null,
    val toastMessage: String? = null,
)

class SettingsViewModel(
    private val apiClient: NagareApiClient,
    private val prefs: PlaybackPreferences,
) : ViewModel() {

    private val _uiState = MutableStateFlow(
        SettingsUiState(
            defaultDanmakuEnabled = prefs.getDefaultDanmakuEnabled(),
            defaultPlaybackSpeed = prefs.getDefaultPlaybackSpeed(),
        ),
    )
    val uiState: StateFlow<SettingsUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = it.settings == null, error = null) }
            try {
                val (settingsRes, libraryRes, pluginRes, sourcesRes) = coroutineScope {
                    val settingsDef = async { runCatchingCancellable { apiClient.getSettings() } }
                    val libraryDef = async { runCatchingCancellable { apiClient.getLibrary() } }
                    val pluginDef = async { runCatchingCancellable { apiClient.getSourcePlugin() } }
                    val sourcesDef = async { runCatchingCancellable { apiClient.getSources() } }
                    RefreshQuad(
                        settings = settingsDef.await(),
                        library = libraryDef.await(),
                        plugin = pluginDef.await(),
                        sources = sourcesDef.await(),
                    )
                }

                val settings = settingsRes.getOrNull()
                val library = libraryRes.getOrNull()
                if (settings == null && library == null) {
                    _uiState.update {
                        it.copy(
                            loading = false,
                            error = settingsRes.exceptionOrNull()?.message ?: "读取设置失败",
                        )
                    }
                    return@launch
                }

                val plugin = pluginRes.getOrNull()
                val sources = sourcesRes.getOrNull()
                val torrent = settings?.torrent
                val unavailableReason = when {
                    torrent == null && settings != null -> "当前核心未启用磁力引擎"
                    torrent != null && !torrent.enabled -> "磁力引擎启动失败或未启用，边下边播不可用"
                    else -> null
                }

                _uiState.update { state ->
                    val nextSettings = settings ?: state.settings
                    state.copy(
                        loading = false,
                        error = null,
                        settings = nextSettings,
                        folders = library?.folders ?: state.folders,
                        loggedIn = nextSettings?.animego?.loggedIn ?: state.loggedIn,
                        userEmail = nextSettings?.animego?.email,
                        sourcePlugin = plugin ?: state.sourcePlugin,
                        enabledRulesCount = sources?.sources?.count { it.enabled } ?: state.enabledRulesCount,
                        totalRulesCount = sources?.sources?.size ?: state.totalRulesCount,
                        torrentUnavailableReason = unavailableReason,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = err.message ?: "读取设置失败",
                    )
                }
            }
        }
    }

    fun login(email: String, password: String, onSuccess: () -> Unit) {
        val cleanEmail = email.trim()
        if (cleanEmail.isEmpty() || password.isEmpty()) {
            _uiState.update { it.copy(loginError = "请输入邮箱和密码") }
            return
        }
        viewModelScope.launch {
            _uiState.update { it.copy(loggingIn = true, loginError = null) }
            try {
                val user = apiClient.login(cleanEmail, password)
                _uiState.update {
                    it.copy(
                        loggingIn = false,
                        loginError = null,
                        loggedIn = true,
                        userEmail = user.email,
                        toastMessage = "登录成功",
                    )
                }
                onSuccess()
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loggingIn = false,
                        loginError = err.message ?: "登录失败，请检查账号密码",
                    )
                }
            }
        }
    }

    fun logout() {
        viewModelScope.launch {
            try {
                apiClient.logout()
                _uiState.update {
                    it.copy(
                        loggedIn = false,
                        userEmail = null,
                        toastMessage = "已退出登录",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(toastMessage = err.message ?: "退出登录失败")
                }
            }
        }
    }

    fun addFolder(path: String) {
        val trimmed = path.trim()
        if (trimmed.isEmpty()) {
            _uiState.update { it.copy(toastMessage = "请输入文件夹路径") }
            return
        }
        if (_uiState.value.addingFolder) return
        viewModelScope.launch {
            _uiState.update { it.copy(addingFolder = true) }
            try {
                val res = apiClient.addFolder(trimmed)
                _uiState.update {
                    it.copy(
                        addingFolder = false,
                        toastMessage = "已添加目录，扫描到 ${res.stats.videos} 个视频",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        addingFolder = false,
                        toastMessage = err.message ?: "添加目录失败",
                    )
                }
            }
        }
    }

    fun removeFolder(folderId: String) {
        viewModelScope.launch {
            try {
                apiClient.removeFolder(folderId)
                _uiState.update { it.copy(toastMessage = "已移除媒体目录") }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { it.copy(toastMessage = err.message ?: "移除目录失败") }
            }
        }
    }

    fun setDefaultDanmakuEnabled(enabled: Boolean) {
        prefs.setDefaultDanmakuEnabled(enabled)
        _uiState.update { it.copy(defaultDanmakuEnabled = enabled) }
        viewModelScope.launch {
            try {
                apiClient.setDanmakuVisible(enabled)
            } catch (err: CancellationException) {
                throw err
            } catch (_: Exception) {
                // Local preference is saved; ignore transient backend sync failure.
            }
        }
    }

    fun setDefaultPlaybackSpeed(speed: Float) {
        val clamped = speed.coerceIn(0.5f, 2.0f)
        prefs.setDefaultPlaybackSpeed(clamped)
        _uiState.update { it.copy(defaultPlaybackSpeed = clamped) }
    }

    fun saveTorrentConfig(
        downloadDir: String,
        seedAfterDownload: Boolean,
        useDefaultTrackers: Boolean,
        portForwarding: Boolean,
        trackersText: String,
        listenPortText: String,
        seeding: Boolean? = null,
        onSaved: (TorrentSettings) -> Unit = {},
    ) {
        if (_uiState.value.savingTorrentConfig) return
        val port = parsePort(listenPortText)
        if (port == null) {
            _uiState.update { it.copy(torrentActionError = PORT_VALIDATION_HINT) }
            return
        }
        val trimmedDir = downloadDir.trim()
        if (trimmedDir.isNotEmpty() && !trimmedDir.startsWith("/")) {
            _uiState.update {
                it.copy(torrentActionError = "下载目录必须是本机绝对路径（以 / 开头），或留空使用默认目录")
            }
            return
        }
        val trackers = parseTrackers(trackersText)

        viewModelScope.launch {
            _uiState.update { it.copy(savingTorrentConfig = true, torrentActionError = null) }
            try {
                val updated = apiClient.updateTorrentConfig(
                    TorrentConfigRequest(
                        seeding = seeding,
                        seedAfterDownload = seedAfterDownload,
                        trackers = trackers,
                        useDefaultTrackers = useDefaultTrackers,
                        portForwarding = portForwarding,
                        listenPort = port,
                        downloadDir = trimmedDir,
                    ),
                )
                val toast = buildString {
                    append(if (updated.restartRequired) "磁力配置已保存，重启后生效" else "磁力配置已保存")
                    if (updated.rejectedTrackers.isNotEmpty()) {
                        append("（已忽略 ${updated.rejectedTrackers.size} 条无效 Tracker）")
                    }
                }
                _uiState.update { state ->
                    state.copy(
                        savingTorrentConfig = false,
                        torrentActionError = null,
                        torrentUnavailableReason = if (updated.enabled) null else state.torrentUnavailableReason,
                        settings = state.settings?.copy(torrent = updated),
                        toastMessage = toast,
                    )
                }
                onSaved(updated)
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val reason = err.message.ifBlank { "保存磁力配置失败" }
                _uiState.update { state ->
                    state.copy(
                        savingTorrentConfig = false,
                        torrentActionError = reason,
                        torrentUnavailableReason = if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) reason else state.torrentUnavailableReason,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        savingTorrentConfig = false,
                        torrentActionError = err.message ?: "保存磁力配置失败",
                    )
                }
            }
        }
    }

    fun clearTorrentCache() {
        if (_uiState.value.clearingTorrentCache) return
        viewModelScope.launch {
            _uiState.update { it.copy(clearingTorrentCache = true, torrentActionError = null) }
            try {
                val res = apiClient.clearTorrentCache()
                _uiState.update { state ->
                    val nextTorrent = state.settings?.torrent?.copy(cacheBytes = res.cacheBytes)
                    state.copy(
                        clearingTorrentCache = false,
                        settings = if (nextTorrent != null) state.settings?.copy(torrent = nextTorrent) else state.settings,
                        toastMessage = "已清理磁力缓存 · 当前占用 ${Formatters.formatBytes(res.cacheBytes)}",
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: NagareApiException) {
                val reason = err.message.ifBlank { "清理磁力缓存失败" }
                _uiState.update { state ->
                    state.copy(
                        clearingTorrentCache = false,
                        torrentActionError = reason,
                        torrentUnavailableReason = if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) reason else state.torrentUnavailableReason,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        clearingTorrentCache = false,
                        torrentActionError = err.message ?: "清理磁力缓存失败",
                    )
                }
            }
        }
    }

    fun clearCoverCache() {
        if (_uiState.value.clearingCoverCache) return
        viewModelScope.launch {
            _uiState.update { it.copy(clearingCoverCache = true) }
            try {
                val res = apiClient.clearCoverCache()
                _uiState.update { state ->
                    val currentCache = state.settings?.coverCache
                    val nextCache = currentCache?.copy(bytes = res.bytes, count = res.count, maxBytes = res.maxBytes)
                    state.copy(
                        clearingCoverCache = false,
                        settings = if (nextCache != null) state.settings?.copy(coverCache = nextCache) else state.settings,
                        toastMessage = "封面缓存已清理",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        clearingCoverCache = false,
                        toastMessage = err.message ?: "清理封面缓存失败",
                    )
                }
            }
        }
    }

    fun clearLoginError() {
        _uiState.update { it.copy(loginError = null) }
    }

    fun clearTorrentError() {
        _uiState.update { it.copy(torrentActionError = null) }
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

    private data class RefreshQuad(
        val settings: Result<SettingsResponse>,
        val library: Result<com.nagare.app.data.LibraryResponse>,
        val plugin: Result<SourcePluginResponse>,
        val sources: Result<com.nagare.app.data.SourcesResponse>,
    )

    companion object {
        const val HTTP_SERVICE_UNAVAILABLE = 503
        const val PORT_VALIDATION_HINT = "监听端口必须是 0–65535 的整数（0 表示由系统随机分配）"

        fun parsePort(raw: String): Int? {
            val trimmed = raw.trim()
            if (trimmed.isEmpty() || !trimmed.all { it.isDigit() }) return null
            val port = trimmed.toIntOrNull() ?: return null
            return if (port in 0..65535) port else null
        }

        fun parseTrackers(raw: String): List<String> =
            raw.lineSequence()
                .map { it.trim() }
                .filter { it.isNotEmpty() }
                .toList()

        fun factory(apiClient: NagareApiClient, appContext: Context): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    SettingsViewModel(apiClient, AndroidPlaybackPreferences(appContext)) as T
            }
    }
}
