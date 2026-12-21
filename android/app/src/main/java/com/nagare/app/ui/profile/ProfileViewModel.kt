package com.nagare.app.ui.profile

import android.content.Context
import android.content.SharedPreferences
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SettingsResponse
import com.nagare.app.ui.detail.DetailViewModel
import com.nagare.app.ui.detail.WATCHLIST_COMPLETED
import com.nagare.app.ui.detail.WATCHLIST_DROPPED
import com.nagare.app.ui.detail.WATCHLIST_PLAN_TO_WATCH
import com.nagare.app.ui.detail.WATCHLIST_WATCHING
import java.util.Locale
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class WatchlistTab(val status: String, val label: String) {
    WATCHING(WATCHLIST_WATCHING, "在看"),
    PLANNED(WATCHLIST_PLAN_TO_WATCH, "想看"),
    COMPLETED(WATCHLIST_COMPLETED, "看过"),
    DROPPED(WATCHLIST_DROPPED, "搁置"),
}

data class ProfileUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val settings: SettingsResponse? = null,
    val loggedIn: Boolean = false,
    val userEmail: String? = null,
    val watchlistEntries: List<ListEntry> = emptyList(),
    val selectedTab: WatchlistTab = WatchlistTab.WATCHING,
    val activeDownloadCount: Int = 0,
    val activeTorrentStreamCount: Int = 0,
    val enabledSourcesCount: Int? = null,
    val steppingIds: Set<Int> = emptySet(),
    val savingWatchlistId: Int? = null,
    val loggingIn: Boolean = false,
    val loginError: String? = null,
    val toastMessage: String? = null,
) {
    val totalActiveTransferCount: Int
        get() = activeDownloadCount + activeTorrentStreamCount
}

class ProfileViewModel internal constructor(
    private val apiClient: NagareApiClient,
    private val prefs: SharedPreferences?,
    private val clockMs: () -> Long = { System.currentTimeMillis() },
) : ViewModel() {

    constructor(
        apiClient: NagareApiClient,
        appContext: Context,
    ) : this(
        apiClient = apiClient,
        prefs = appContext.applicationContext.getSharedPreferences(
            PREFS_NAME,
            Context.MODE_PRIVATE,
        ),
    )

    private val _uiState = MutableStateFlow(ProfileUiState())
    val uiState: StateFlow<ProfileUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = it.settings == null && it.watchlistEntries.isEmpty(), error = null) }

            val bundle = coroutineScope {
                val settingsDeferred = async { safeCall { apiClient.getSettings() } }
                val listsDeferred = async { safeCall { apiClient.getLists() } }
                val downloadsDeferred = async { safeCall { apiClient.getDownloads() } }
                val torrentStatusDeferred = async { safeCall { apiClient.getTorrentStatus() } }
                val sourcesDeferred = async { safeCall { apiClient.getSources() } }

                ProbeBundle(
                    settings = settingsDeferred.await().first,
                    settingsError = settingsDeferred.await().second,
                    lists = listsDeferred.await().first,
                    listsError = listsDeferred.await().second,
                    downloads = downloadsDeferred.await().first,
                    torrentStatus = torrentStatusDeferred.await().first,
                    sources = sourcesDeferred.await().first,
                )
            }

            val settings = bundle.settings
            val lists = bundle.lists
            if (settings == null && lists == null) {
                val errMsg = bundle.settingsError?.message
                    ?: bundle.listsError?.message
                    ?: "读取个人页面失败"
                _uiState.update { state ->
                    state.copy(
                        loading = false,
                        error = if (state.settings == null && state.watchlistEntries.isEmpty()) errMsg else state.error,
                    )
                }
                return@launch
            }

            val activeDownloads = bundle.downloads?.downloads?.count {
                it.state == "metadata" || it.state == "downloading"
            } ?: 0
            val activeStream = if (bundle.torrentStatus?.active == true) 1 else 0
            val enabledSources = bundle.sources?.sources?.count { it.enabled }

            _uiState.update { state ->
                state.copy(
                    loading = false,
                    error = null,
                    settings = settings ?: state.settings,
                    loggedIn = settings?.animego?.loggedIn ?: lists?.loggedIn ?: state.loggedIn,
                    userEmail = settings?.animego?.email ?: if (lists?.loggedIn == false) null else state.userEmail,
                    watchlistEntries = lists?.entries ?: state.watchlistEntries,
                    activeDownloadCount = activeDownloads,
                    activeTorrentStreamCount = activeStream,
                    enabledSourcesCount = enabledSources ?: state.enabledSourcesCount,
                )
            }
        }
    }

    fun selectTab(tab: WatchlistTab) {
        _uiState.update { it.copy(selectedTab = tab) }
    }

    fun stepEpisode(entry: ListEntry) {
        val total = entry.media.episodes?.takeIf { it > 0 }
        if (total != null && entry.currentEpisode >= total) return
        if (entry.anilistId in _uiState.value.steppingIds) return

        val nextEp = if (total != null) {
            (entry.currentEpisode + 1).coerceAtMost(total)
        } else {
            entry.currentEpisode + 1
        }
        val currentStatus = normalizeStatus(entry.status) ?: WATCHLIST_WATCHING
        val targetStatus = if (total != null && nextEp >= total) {
            WATCHLIST_COMPLETED
        } else {
            currentStatus
        }

        _uiState.update { it.copy(steppingIds = it.steppingIds + entry.anilistId) }

        viewModelScope.launch {
            try {
                val saved = apiClient.saveListEntry(
                    anilistId = entry.anilistId,
                    status = targetStatus,
                    currentEpisode = nextEp,
                    score = entry.score,
                )
                val normalizedSavedStatus = normalizeStatus(saved.status) ?: targetStatus
                _uiState.update { state ->
                    val updatedList = state.watchlistEntries.map { existing ->
                        if (existing.anilistId == entry.anilistId) {
                            mergeSavedEntry(
                                existing = existing,
                                saved = saved,
                                normalizedStatus = normalizedSavedStatus,
                                fallbackLastWatchedAt = clockMs() / 1000L,
                            )
                        } else {
                            existing
                        }
                    }
                    val toast = if (normalizedSavedStatus == WATCHLIST_COMPLETED) {
                        "已将「${entry.media.title}」标为看过"
                    } else {
                        "已更新「${entry.media.title}」至第 ${saved.currentEpisode} 集"
                    }
                    state.copy(
                        watchlistEntries = updatedList,
                        steppingIds = state.steppingIds - entry.anilistId,
                        toastMessage = toast,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { state ->
                    state.copy(
                        steppingIds = state.steppingIds - entry.anilistId,
                        toastMessage = err.message ?: "更新追番进度失败",
                    )
                }
            }
        }
    }

    fun saveWatchlistEntry(
        anilistId: Int,
        status: String,
        currentEpisode: Int,
        score: Int?,
        onSaved: () -> Unit = {},
    ) {
        if (anilistId <= 0 || _uiState.value.savingWatchlistId != null) return
        val normalizedStatus = normalizeStatus(status) ?: WATCHLIST_PLAN_TO_WATCH
        val safeEpisode = currentEpisode.coerceAtLeast(0)
        val safeScore = score?.takeIf { it in 1..10 }

        _uiState.update { it.copy(savingWatchlistId = anilistId) }

        viewModelScope.launch {
            try {
                val saved = apiClient.saveListEntry(
                    anilistId = anilistId,
                    status = normalizedStatus,
                    currentEpisode = safeEpisode,
                    score = safeScore,
                )
                val normalizedSavedStatus = normalizeStatus(saved.status) ?: normalizedStatus
                _uiState.update { state ->
                    val exists = state.watchlistEntries.any { it.anilistId == anilistId }
                    val updatedList = if (exists) {
                        state.watchlistEntries.map { existing ->
                            if (existing.anilistId == anilistId) {
                                mergeSavedEntry(
                                    existing = existing,
                                    saved = saved,
                                    normalizedStatus = normalizedSavedStatus,
                                )
                            } else {
                                existing
                            }
                        }
                    } else {
                        listOf(saved.copy(status = normalizedSavedStatus)) + state.watchlistEntries
                    }
                    state.copy(
                        savingWatchlistId = null,
                        loggedIn = true,
                        watchlistEntries = updatedList,
                        toastMessage = "已保存追番状态「${DetailViewModel.formatWatchlistStatusLabel(normalizedSavedStatus)}」",
                    )
                }
                onSaved()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { state ->
                    state.copy(
                        savingWatchlistId = null,
                        toastMessage = err.message ?: "保存追番记录失败",
                    )
                }
            }
        }
    }

    fun removeWatchlistEntry(
        anilistId: Int,
        onRemoved: () -> Unit = {},
    ) {
        if (anilistId <= 0 || _uiState.value.savingWatchlistId != null) return
        _uiState.update { it.copy(savingWatchlistId = anilistId) }

        viewModelScope.launch {
            try {
                apiClient.deleteListEntry(anilistId)
                _uiState.update { state ->
                    state.copy(
                        savingWatchlistId = null,
                        watchlistEntries = state.watchlistEntries.filterNot { it.anilistId == anilistId },
                        toastMessage = "已移出追番清单",
                    )
                }
                onRemoved()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { state ->
                    state.copy(
                        savingWatchlistId = null,
                        toastMessage = err.message ?: "移出追番失败",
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
                        watchlistEntries = emptyList(),
                        toastMessage = "已退出登录",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { it.copy(toastMessage = err.message ?: "退出登录失败") }
            }
        }
    }

    fun defaultDanmakuEnabled(): Boolean = prefs?.getBoolean(KEY_DEFAULT_DANMAKU, true) ?: true

    fun defaultPlaybackSpeed(): Float = prefs?.getFloat(KEY_DEFAULT_SPEED, 1.0f) ?: 1.0f

    fun clearLoginError() {
        _uiState.update { it.copy(loginError = null) }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    fun formatRelativeWatchTime(sec: Long?): String? {
        if (sec == null || sec <= 0L) return null
        val nowSec = clockMs() / 1000L
        val deltaSec = (nowSec - sec).coerceAtLeast(0L)
        if (deltaSec < 60L) return "刚刚看过"
        val min = deltaSec / 60L
        if (min < 60L) return "$min 分钟前看过"
        val hours = min / 60L
        if (hours < 24L) return "$hours 小时前看过"
        val days = hours / 24L
        if (days < 30L) return "$days 天前看过"
        val months = days / 30L
        return "$months 个月前看过"
    }

    private suspend fun <T> safeCall(block: suspend () -> T): Pair<T?, Throwable?> {
        return try {
            block() to null
        } catch (err: CancellationException) {
            throw err
        } catch (err: Exception) {
            null to err
        }
    }

    private data class ProbeBundle(
        val settings: SettingsResponse?,
        val settingsError: Throwable?,
        val lists: com.nagare.app.data.ListsResponse?,
        val listsError: Throwable?,
        val downloads: com.nagare.app.data.DownloadsResponse?,
        val torrentStatus: com.nagare.app.data.TorrentStatusResponse?,
        val sources: com.nagare.app.data.SourcesResponse?,
    )

    companion object {
        const val PREFS_NAME = "nagare_mobile_prefs"
        const val KEY_DEFAULT_SPEED = "default_playback_speed"
        const val KEY_DEFAULT_DANMAKU = "default_danmaku_enabled"

        fun normalizeStatus(raw: String?): String? {
            DetailViewModel.normalizeWatchlistStatus(raw)?.let { return it }
            return when (raw?.trim()?.lowercase(Locale.US)) {
                "paused" -> WATCHLIST_DROPPED
                else -> null
            }
        }

        fun filterEntriesForTab(entries: List<ListEntry>, tab: WatchlistTab): List<ListEntry> {
            return entries.filter { matchesTab(it, tab) }
        }

        fun countEntriesForTab(entries: List<ListEntry>, tab: WatchlistTab): Int {
            return entries.count { matchesTab(it, tab) }
        }

        fun matchesTab(entry: ListEntry, tab: WatchlistTab): Boolean {
            return normalizeStatus(entry.status) == tab.status
        }

        internal fun mergeSavedEntry(
            existing: ListEntry,
            saved: ListEntry,
            normalizedStatus: String,
            fallbackLastWatchedAt: Long? = null,
        ): ListEntry {
            val prevMedia = existing.media
            val nextMedia = saved.media
            val mergedMedia = prevMedia.copy(
                title = nextMedia.title.takeIf { it.isNotBlank() } ?: prevMedia.title,
                titleNative = nextMedia.titleNative?.takeIf { it.isNotBlank() } ?: prevMedia.titleNative,
                titleRomaji = nextMedia.titleRomaji?.takeIf { it.isNotBlank() } ?: prevMedia.titleRomaji,
                titleEnglish = nextMedia.titleEnglish?.takeIf { it.isNotBlank() } ?: prevMedia.titleEnglish,
                cover = nextMedia.cover?.takeIf { it.isNotBlank() } ?: prevMedia.cover,
                banner = nextMedia.banner?.takeIf { it.isNotBlank() } ?: prevMedia.banner,
                hue = nextMedia.hue ?: prevMedia.hue,
                year = nextMedia.year ?: prevMedia.year,
                season = nextMedia.season?.takeIf { it.isNotBlank() } ?: prevMedia.season,
                episodes = nextMedia.episodes ?: prevMedia.episodes,
                status = nextMedia.status?.takeIf { it.isNotBlank() } ?: prevMedia.status,
                posterTones = nextMedia.posterTones ?: prevMedia.posterTones,
            )
            return saved.copy(
                status = normalizedStatus,
                media = mergedMedia,
                lastWatchedAt = saved.lastWatchedAt ?: existing.lastWatchedAt ?: fallbackLastWatchedAt,
            )
        }

        fun factory(apiClient: NagareApiClient, appContext: Context): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    ProfileViewModel(apiClient, appContext) as T
            }
    }
}
