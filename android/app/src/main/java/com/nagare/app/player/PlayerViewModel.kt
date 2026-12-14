package com.nagare.app.player

import android.content.Context
import android.net.Uri
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.core.CoreState
import com.nagare.app.core.NagareCoreManager
import com.nagare.app.data.MobileDanmakuResponse
import com.nagare.app.data.MobileNavTarget
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.profile.ProfileViewModel
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

data class PlayerUiState(
    val fileId: String = "",
    val title: String = "",
    val episode: Int? = null,
    val prevEpisode: MobileNavTarget? = null,
    val nextEpisode: MobileNavTarget? = null,
    val danmakuVisible: Boolean = true,
    val danmakuPayloadJson: String? = null,
    val danmakuPayloadGeneration: Long = 0L,
    val danmakuClearCounter: Long = 0L,
    val heatmap: List<Double> = emptyList(),
    val danmakuSheet: DanmakuSheetUiState = DanmakuSheetUiState(),
    val isSeeking: Boolean = false,
    val nextCountdownSec: Int? = null,
    val statusNotice: String? = null,
)

class PlayerViewModel(
    private val apiClient: NagareApiClient,
    appContext: Context,
    initialFileId: String,
    initialTitle: String,
    initialEpisode: Int?,
    initialStartPosSec: Double,
    val engine: PlayerEngine = ExoPlayerEngine(appContext.applicationContext),
) : ViewModel() {

    private val prefs = appContext.applicationContext.getSharedPreferences(
        ProfileViewModel.PREFS_NAME,
        Context.MODE_PRIVATE,
    )

    // Independent scope for final progress persistence so exit/dispose never drops the HTTP call.
    private val persistScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    private val _uiState = MutableStateFlow(
        PlayerUiState(
            fileId = initialFileId,
            title = initialTitle,
            episode = initialEpisode,
            danmakuVisible = prefs.getBoolean(ProfileViewModel.KEY_DEFAULT_DANMAKU, true),
        ),
    )
    val uiState: StateFlow<PlayerUiState> = _uiState.asStateFlow()

    val playbackSnapshot: StateFlow<PlayerSnapshot> = engine.snapshot

    private var pickedDandanAnimeId: Long = 0L
    private var pickedBgmId: Int = 0
    private var pickedAnimeTitle: String = ""

    private var styleDebounceJob: Job? = null
    private var periodicSaveJob: Job? = null
    private var countdownJob: Job? = null
    private var openEpisodeJob: Job? = null
    private var lastSavedFileId: String = ""
    private var lastSavedPosSec: Double = -1.0
    private var activeBaseUrl: String? = null
    private var countdownDismissedForFileId: String? = null
    private var endedSavedForFileId: String? = null
    private val progressSaveMutex = Mutex()

    init {
        val defaultSpeed = prefs.getFloat(ProfileViewModel.KEY_DEFAULT_SPEED, 1.0f)
        engine.setSpeed(defaultSpeed)
        openEpisode(
            fileId = initialFileId,
            title = initialTitle,
            episode = initialEpisode,
            startPosSec = initialStartPosSec,
        )
        startPeriodicProgressSaver()
        observeEndForCountdown()
        observeCoreEndpointRebind()
    }

    fun openEpisode(
        fileId: String,
        title: String,
        episode: Int?,
        startPosSec: Double = 0.0,
    ) {
        if (fileId.isBlank()) return
        cancelCountdown()

        val prevId = _uiState.value.fileId
        if (prevId.isNotBlank() && prevId != fileId) {
            saveProgressNow(force = true)
        }

        lastSavedPosSec = -1.0
        countdownDismissedForFileId = null
        endedSavedForFileId = null
        pickedDandanAnimeId = 0L
        pickedBgmId = 0
        pickedAnimeTitle = ""

        _uiState.update { state ->
            state.copy(
                fileId = fileId,
                title = title.ifBlank { state.title },
                episode = episode,
                prevEpisode = null,
                nextEpisode = null,
                danmakuPayloadJson = null,
                danmakuClearCounter = state.danmakuClearCounter + 1L,
                heatmap = emptyList(),
                danmakuSheet = state.danmakuSheet.copy(loading = true, hasTrack = false, count = 0),
                nextCountdownSec = null,
            )
        }

        openEpisodeJob?.cancel()
        openEpisodeJob = viewModelScope.launch {
            val running = NagareCoreManager.shared.state
                .filterIsInstance<CoreState.Running>()
                .first()
            if (_uiState.value.fileId != fileId) return@launch
            activeBaseUrl = running.endpoint.baseUrl
            val streamUri = runCatching { Uri.parse(apiClient.mediaStreamUrl(fileId)) }.getOrNull()
                ?: return@launch
            engine.open(
                uri = streamUri,
                headers = apiClient.authHeaders(),
                startPositionMs = (startPosSec.coerceAtLeast(0.0) * 1000.0).toLong(),
                autoPlay = true,
            )
            loadEpisodeNav(fileId)
            loadDanmaku(fileId)
        }
    }

    fun playPrevEpisode() {
        val target = _uiState.value.prevEpisode ?: return
        openEpisode(
            fileId = target.fileId,
            title = target.title.ifBlank { _uiState.value.title },
            episode = target.episode,
            startPosSec = 0.0,
        )
    }

    fun playNextEpisode() {
        val target = _uiState.value.nextEpisode ?: return
        openEpisode(
            fileId = target.fileId,
            title = target.title.ifBlank { _uiState.value.title },
            episode = target.episode,
            startPosSec = 0.0,
        )
    }

    fun cancelCountdown() {
        countdownJob?.cancel()
        countdownJob = null
        val fid = _uiState.value.fileId
        if (fid.isNotBlank()) {
            countdownDismissedForFileId = fid
        }
        _uiState.update { it.copy(nextCountdownSec = null) }
    }

    fun setSeeking(seeking: Boolean) {
        _uiState.update { it.copy(isSeeking = seeking) }
    }

    fun toggleDanmakuVisible() {
        val next = !_uiState.value.danmakuVisible
        _uiState.update { it.copy(danmakuVisible = next) }
        prefs.edit().putBoolean(ProfileViewModel.KEY_DEFAULT_DANMAKU, next).apply()
        viewModelScope.launch {
            runCatching { apiClient.setDanmakuVisible(next) }
        }
    }

    fun updateDanmakuStyle(nextStyle: DanmakuStyleParams) {
        _uiState.update { state ->
            state.copy(danmakuSheet = state.danmakuSheet.copy(style = nextStyle))
        }
        styleDebounceJob?.cancel()
        val fileId = _uiState.value.fileId
        if (fileId.isBlank()) return
        styleDebounceJob = viewModelScope.launch {
            delay(150L)
            runCatching {
                apiClient.updateDanmakuStyle(
                    fileId = fileId,
                    opacity = nextStyle.opacity,
                    area = nextStyle.area.toDouble(),
                    fontSize = nextStyle.fontSize,
                    scrollDur = nextStyle.scrollDur.toDouble(),
                )
            }.onSuccess { resp ->
                applyDanmakuResponse(resp)
            }
        }
    }

    fun resetDanmakuStyle() {
        styleDebounceJob?.cancel()
        val fileId = _uiState.value.fileId
        if (fileId.isBlank()) return
        _uiState.update { state ->
            state.copy(danmakuSheet = state.danmakuSheet.copy(style = DanmakuStyleParams()))
        }
        viewModelScope.launch {
            runCatching { apiClient.resetDanmakuStyle(fileId) }
                .onSuccess { applyDanmakuResponse(it) }
        }
    }

    fun selectDanmakuEpisode(episodeId: Long) {
        val fileId = _uiState.value.fileId
        if (fileId.isBlank() || episodeId <= 0L) return
        _uiState.update { state ->
            state.copy(danmakuSheet = state.danmakuSheet.copy(loading = true))
        }
        viewModelScope.launch {
            runCatching {
                apiClient.switchDanmakuSource(
                    fileId = fileId,
                    episodeId = episodeId,
                    dandanAnimeId = pickedDandanAnimeId,
                    bgmId = pickedBgmId,
                    animeTitle = pickedAnimeTitle,
                )
            }.onSuccess { resp ->
                applyDanmakuResponse(resp)
            }.onFailure { err ->
                _uiState.update { state ->
                    state.copy(
                        danmakuSheet = state.danmakuSheet.copy(loading = false),
                        statusNotice = err.message ?: "切换弹幕源失败",
                    )
                }
            }
        }
    }

    fun loadAllDanmakuEpisodes() {
        if (_uiState.value.danmakuSheet.loadingAll) return
        _uiState.update { state ->
            state.copy(danmakuSheet = state.danmakuSheet.copy(loadingAll = true))
        }
        viewModelScope.launch {
            runCatching {
                apiClient.getDanmakuEpisodes(
                    dandanAnimeId = pickedDandanAnimeId,
                    bgmId = pickedBgmId,
                )
            }.onSuccess { resp ->
                val mapped = resp.episodes.map { ep ->
                    DanmakuSheetEpisode(id = ep.id, num = ep.num, title = ep.title)
                }
                _uiState.update { state ->
                    state.copy(
                        danmakuSheet = state.danmakuSheet.copy(
                            episodes = mapped,
                            allLoaded = true,
                            loadingAll = false,
                        ),
                    )
                }
            }.onFailure {
                _uiState.update { state ->
                    state.copy(danmakuSheet = state.danmakuSheet.copy(loadingAll = false))
                }
            }
        }
    }

    fun searchDanmakuAnime(query: String) {
        val trimmed = query.trim()
        if (trimmed.isEmpty()) return
        _uiState.update { state ->
            state.copy(
                danmakuSheet = state.danmakuSheet.copy(
                    searching = true,
                    searchQuery = trimmed,
                    searchError = null,
                ),
            )
        }
        viewModelScope.launch {
            runCatching { apiClient.searchDanmaku(trimmed) }
                .onSuccess { resp ->
                    val mapped = resp.results.map { item ->
                        DanmakuSheetSearchResult(
                            dandanAnimeId = item.dandanAnimeId,
                            bgmId = item.bgmId,
                            title = item.title,
                            episodes = item.episodes,
                        )
                    }
                    _uiState.update { state ->
                        state.copy(
                            danmakuSheet = state.danmakuSheet.copy(
                                searching = false,
                                searchError = if (mapped.isEmpty()) "未找到相关番剧" else null,
                                searchResults = mapped,
                            ),
                        )
                    }
                }
                .onFailure { err ->
                    _uiState.update { state ->
                        state.copy(
                            danmakuSheet = state.danmakuSheet.copy(
                                searching = false,
                                searchError = err.message ?: "搜索失败",
                            ),
                        )
                    }
                }
        }
    }

    fun pickDanmakuAnime(item: DanmakuSheetSearchResult) {
        pickedDandanAnimeId = item.dandanAnimeId
        pickedBgmId = item.bgmId
        pickedAnimeTitle = item.title
        _uiState.update { state ->
            state.copy(
                danmakuSheet = state.danmakuSheet.copy(
                    animeTitle = item.title,
                    loadingAll = true,
                    allLoaded = false,
                ),
            )
        }
        viewModelScope.launch {
            runCatching {
                apiClient.getDanmakuEpisodes(
                    dandanAnimeId = item.dandanAnimeId,
                    bgmId = item.bgmId,
                )
            }.onSuccess { resp ->
                val mapped = resp.episodes.map { ep ->
                    DanmakuSheetEpisode(id = ep.id, num = ep.num, title = ep.title)
                }
                _uiState.update { state ->
                    state.copy(
                        danmakuSheet = state.danmakuSheet.copy(
                            episodes = mapped,
                            allLoaded = true,
                            loadingAll = false,
                        ),
                    )
                }
            }.onFailure { err ->
                _uiState.update { state ->
                    state.copy(
                        danmakuSheet = state.danmakuSheet.copy(loadingAll = false),
                        statusNotice = err.message ?: "获取剧集列表失败",
                    )
                }
            }
        }
    }

    fun onPausePlayback() {
        engine.pause()
        saveProgressNow(force = true)
    }

    fun onExitPlayer() {
        saveProgressNow(force = true)
        engine.pause()
    }

    fun clearStatusNotice() {
        _uiState.update { it.copy(statusNotice = null) }
    }

    override fun onCleared() {
        cancelCountdown()
        periodicSaveJob?.cancel()
        styleDebounceJob?.cancel()
        saveProgressNow(force = true)
        engine.release()
        super.onCleared()
    }

    private fun loadEpisodeNav(fileId: String) {
        viewModelScope.launch {
            runCatching { apiClient.getEpisodeNav(fileId) }
                .onSuccess { nav ->
                    if (_uiState.value.fileId == fileId) {
                        _uiState.update {
                            it.copy(
                                prevEpisode = nav.prev,
                                nextEpisode = nav.next,
                            )
                        }
                    }
                }
        }
    }

    private fun loadDanmaku(fileId: String) {
        viewModelScope.launch {
            runCatching { apiClient.getMobileDanmaku(fileId) }
                .onSuccess { resp ->
                    if (_uiState.value.fileId == fileId) {
                        applyDanmakuResponse(resp)
                    }
                }
                .onFailure {
                    if (_uiState.value.fileId == fileId) {
                        _uiState.update { state ->
                            state.copy(
                                danmakuSheet = state.danmakuSheet.copy(loading = false, hasTrack = false),
                            )
                        }
                    }
                }
        }
    }

    private fun applyDanmakuResponse(resp: MobileDanmakuResponse) {
        val episodes = resp.episodes.map { ep ->
            DanmakuSheetEpisode(id = ep.id, num = ep.num, title = ep.title)
        }
        val nextStyle = DanmakuStyleParams(
            opacity = resp.opacity.coerceIn(10, 100),
            area = resp.area.toFloat().coerceIn(0.25f, 1.0f),
            fontSize = resp.fontSize.coerceIn(1, 100),
            scrollDur = resp.scrollDur.toFloat().coerceIn(3f, 24f),
        )
        _uiState.update { state ->
            state.copy(
                danmakuVisible = resp.visible,
                danmakuPayloadJson = resp.payloadJson,
                danmakuPayloadGeneration = state.danmakuPayloadGeneration + 1L,
                heatmap = resp.heatmap,
                danmakuSheet = state.danmakuSheet.copy(
                    hasTrack = resp.hasTrack,
                    loading = false,
                    epLabel = resp.epLabel.ifBlank { "未匹配" },
                    count = resp.count,
                    animeTitle = resp.animeTitle,
                    episodeId = resp.episodeId,
                    style = nextStyle,
                    episodes = episodes,
                    allLoaded = resp.allLoaded,
                    loadingAll = false,
                ),
            )
        }
    }

    private fun startPeriodicProgressSaver() {
        periodicSaveJob?.cancel()
        periodicSaveJob = viewModelScope.launch {
            while (isActive) {
                delay(PROGRESS_SAVE_INTERVAL_MS)
                if (playbackSnapshot.value.isPlaying) {
                    saveProgressNow(force = false)
                }
            }
        }
    }

    private fun observeCoreEndpointRebind() {
        viewModelScope.launch {
            NagareCoreManager.shared.state.collect { coreState ->
                if (coreState !is CoreState.Running) return@collect
                val newBase = coreState.endpoint.baseUrl
                val prevBase = activeBaseUrl
                if (prevBase == null || prevBase == newBase) return@collect
                activeBaseUrl = newBase
                val fileId = _uiState.value.fileId
                if (fileId.isBlank()) return@collect
                val resumePosMs = playbackSnapshot.value.positionMs.coerceAtLeast(0L)
                val streamUri = runCatching { Uri.parse(apiClient.mediaStreamUrl(fileId)) }.getOrNull()
                    ?: return@collect
                engine.open(
                    uri = streamUri,
                    headers = apiClient.authHeaders(),
                    startPositionMs = resumePosMs,
                    autoPlay = false,
                )
            }
        }
    }

    private fun observeEndForCountdown() {
        viewModelScope.launch {
            playbackSnapshot.collect { snap ->
                val curFileId = _uiState.value.fileId
                if (snap.isEnded && curFileId.isNotBlank()) {
                    if (endedSavedForFileId != curFileId) {
                        endedSavedForFileId = curFileId
                        saveProgressNow(force = true)
                    }
                    val next = _uiState.value.nextEpisode
                    if (next != null && countdownJob == null && countdownDismissedForFileId != curFileId) {
                        countdownJob = viewModelScope.launch {
                            for (sec in 5 downTo 1) {
                                _uiState.update { it.copy(nextCountdownSec = sec) }
                                delay(1000L)
                            }
                            _uiState.update { it.copy(nextCountdownSec = null) }
                            playNextEpisode()
                        }
                    }
                } else if (countdownJob != null) {
                    countdownJob?.cancel()
                    countdownJob = null
                    _uiState.update { it.copy(nextCountdownSec = null) }
                }
            }
        }
    }

    private fun saveProgressNow(force: Boolean) {
        val fileId = _uiState.value.fileId
        val snap = playbackSnapshot.value
        val posSec = snap.positionMs / 1000.0
        val durSec = snap.durationMs / 1000.0
        if (fileId.isBlank() || durSec <= 0.0) return
        if (!force && fileId == lastSavedFileId && kotlin.math.abs(posSec - lastSavedPosSec) < 1.0) return
        if (force && fileId == lastSavedFileId && kotlin.math.abs(posSec - lastSavedPosSec) < 0.05) return
        lastSavedFileId = fileId
        lastSavedPosSec = posSec

        persistScope.launch {
            progressSaveMutex.withLock {
                runCatching {
                    apiClient.reportProgress(
                        fileId = fileId,
                        positionSec = posSec,
                        durationSec = durSec,
                    )
                }
            }
        }
    }

    companion object {
        private const val PROGRESS_SAVE_INTERVAL_MS = 10_000L

        fun factory(
            apiClient: NagareApiClient,
            appContext: Context,
            initialFileId: String,
            initialTitle: String,
            initialEpisode: Int?,
            initialStartPosSec: Double,
        ): ViewModelProvider.Factory = object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <T : ViewModel> create(modelClass: Class<T>): T =
                PlayerViewModel(
                    apiClient = apiClient,
                    appContext = appContext,
                    initialFileId = initialFileId,
                    initialTitle = initialTitle,
                    initialEpisode = initialEpisode,
                    initialStartPosSec = initialStartPosSec,
                ) as T
        }
    }
}
