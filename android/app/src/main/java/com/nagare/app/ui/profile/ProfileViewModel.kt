package com.nagare.app.ui.profile

import android.content.Context
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SettingsResponse
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class WatchlistTab(val status: String, val label: String) {
    WATCHING("watching", "在看"),
    PLANNED("planned", "想看"),
    COMPLETED("completed", "看过"),
    DROPPED("dropped", "搁置"),
}

data class ProfileUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val settings: SettingsResponse? = null,
    val loggedIn: Boolean = false,
    val userEmail: String? = null,
    val watchlistEntries: List<ListEntry> = emptyList(),
    val selectedTab: WatchlistTab = WatchlistTab.WATCHING,
    val folders: List<LibraryFolder> = emptyList(),
    val defaultPlaybackSpeed: Float = 1.0f,
    val defaultDanmakuEnabled: Boolean = true,
    val loggingIn: Boolean = false,
    val loginError: String? = null,
    val clearingCache: Boolean = false,
    val toastMessage: String? = null,
)

class ProfileViewModel(
    private val apiClient: NagareApiClient,
    appContext: Context,
) : ViewModel() {

    private val prefs = appContext.applicationContext.getSharedPreferences(
        PREFS_NAME,
        Context.MODE_PRIVATE,
    )

    private val _uiState = MutableStateFlow(
        ProfileUiState(
            defaultPlaybackSpeed = prefs.getFloat(KEY_DEFAULT_SPEED, 1.0f),
            defaultDanmakuEnabled = prefs.getBoolean(KEY_DEFAULT_DANMAKU, true),
        ),
    )
    val uiState: StateFlow<ProfileUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = it.settings == null, error = null) }
            val settingsDeferred = async { runCatching { apiClient.getSettings() } }
            val listsDeferred = async { runCatching { apiClient.getLists() } }
            val libraryDeferred = async { runCatching { apiClient.getLibrary() } }

            val settingsResult = settingsDeferred.await()
            val settings = settingsResult.getOrNull()
            val lists = listsDeferred.await().getOrNull()
            val library = libraryDeferred.await().getOrNull()

            if (settings == null && lists == null && library == null) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = settingsResult.exceptionOrNull()?.message ?: "读取设置失败",
                    )
                }
                return@launch
            }

            _uiState.update { state ->
                state.copy(
                    loading = false,
                    error = null,
                    settings = settings ?: state.settings,
                    loggedIn = settings?.animego?.loggedIn ?: lists?.loggedIn ?: false,
                    userEmail = settings?.animego?.email,
                    watchlistEntries = lists?.entries.orEmpty(),
                    folders = library?.folders.orEmpty(),
                )
            }
        }
    }

    fun selectTab(tab: WatchlistTab) {
        _uiState.update { it.copy(selectedTab = tab) }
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
            runCatching { apiClient.logout() }
                .onSuccess {
                    _uiState.update {
                        it.copy(
                            loggedIn = false,
                            userEmail = null,
                            watchlistEntries = emptyList(),
                            toastMessage = "已退出登录",
                        )
                    }
                    refresh()
                }
                .onFailure { err ->
                    _uiState.update { it.copy(toastMessage = err.message ?: "退出登录失败") }
                }
        }
    }

    fun removeFolder(folderId: String) {
        viewModelScope.launch {
            runCatching { apiClient.removeFolder(folderId) }
                .onSuccess {
                    _uiState.update { it.copy(toastMessage = "已移除媒体目录") }
                    refresh()
                }
                .onFailure { err ->
                    _uiState.update { it.copy(toastMessage = err.message ?: "移除目录失败") }
                }
        }
    }

    fun setDefaultPlaybackSpeed(speed: Float) {
        val clamped = speed.coerceIn(0.5f, 2.0f)
        prefs.edit().putFloat(KEY_DEFAULT_SPEED, clamped).apply()
        _uiState.update { it.copy(defaultPlaybackSpeed = clamped) }
    }

    fun setDefaultDanmakuEnabled(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_DEFAULT_DANMAKU, enabled).apply()
        _uiState.update { it.copy(defaultDanmakuEnabled = enabled) }
        viewModelScope.launch {
            runCatching { apiClient.setDanmakuVisible(enabled) }
        }
    }

    fun clearCoverCache() {
        if (_uiState.value.clearingCache) return
        viewModelScope.launch {
            _uiState.update { it.copy(clearingCache = true) }
            runCatching { apiClient.clearCoverCache() }
                .onSuccess {
                    _uiState.update {
                        it.copy(clearingCache = false, toastMessage = "封面缓存已清理")
                    }
                    refresh()
                }
                .onFailure { err ->
                    _uiState.update {
                        it.copy(
                            clearingCache = false,
                            toastMessage = err.message ?: "清理封面缓存失败",
                        )
                    }
                }
        }
    }

    fun clearLoginError() {
        _uiState.update { it.copy(loginError = null) }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    companion object {
        const val PREFS_NAME = "nagare_mobile_prefs"
        const val KEY_DEFAULT_SPEED = "default_playback_speed"
        const val KEY_DEFAULT_DANMAKU = "default_danmaku_enabled"

        fun factory(apiClient: NagareApiClient, appContext: Context): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    ProfileViewModel(apiClient, appContext) as T
            }
    }
}
