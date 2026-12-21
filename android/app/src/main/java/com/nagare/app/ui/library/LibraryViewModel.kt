package com.nagare.app.ui.library

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.ContinueWatchingItem
import com.nagare.app.data.DroppedEntry
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.LibraryIdentifyStatus
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SyncFailure
import com.nagare.app.data.SyncRetryResponse
import com.nagare.app.data.WorkCluster
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

data class DroppedWarningSummary(
    val folderPath: String,
    val total: Int,
    val groups: List<DroppedEntry>,
)

data class LibraryUiState(
    val loading: Boolean = true,
    val rescanning: Boolean = false,
    val addingFolder: Boolean = false,
    val retryingSync: Boolean = false,
    val dismissingSyncedKey: String? = null,
    val error: String? = null,
    val folders: List<LibraryFolder> = emptyList(),
    val continueWatching: List<ContinueWatchingItem> = emptyList(),
    val matchedClusters: List<WorkCluster> = emptyList(),
    val unmatchedClusters: List<WorkCluster> = emptyList(),
    val droppedWarnings: List<DroppedWarningSummary> = emptyList(),
    val folderErrors: List<LibraryFolder> = emptyList(),
    val identify: LibraryIdentifyStatus? = null,
    val syncFailure: SyncFailure? = null,
    val unmatchedExpanded: Boolean = false,
    val hasToggledUnmatched: Boolean = false,
    val toastMessage: String? = null,
)

class LibraryViewModel(
    private val apiClient: NagareApiClient,
    private val pollRunningMs: Long = DEFAULT_POLL_RUNNING_MS,
    private val pollWaitingMs: Long = DEFAULT_POLL_WAITING_MS,
    private val pollErrorMs: Long = DEFAULT_POLL_ERROR_MS,
) : ViewModel() {

    private val _uiState = MutableStateFlow(LibraryUiState())
    val uiState: StateFlow<LibraryUiState> = _uiState.asStateFlow()

    private var pollJob: Job? = null
    private var fetchJob: Job? = null
    private var pollingActive: Boolean = true
    private var requestSeq: Long = 0L

    internal val hasActivePollJob: Boolean
        get() = pollJob?.isActive == true

    init {
        refresh()
    }

    fun refresh() {
        loadLibrary(background = false)
    }

    fun setPollingActive(active: Boolean) {
        if (pollingActive == active) return
        pollingActive = active
        if (!active) {
            pollJob?.cancel()
            pollJob = null
        } else {
            schedulePoll(_uiState.value.identify)
        }
    }

    private fun loadLibrary(background: Boolean) {
        pollJob?.cancel()
        pollJob = null
        fetchJob?.cancel()
        val seq = ++requestSeq
        fetchJob = viewModelScope.launch {
            if (!background) {
                _uiState.update {
                    it.copy(
                        loading = it.folders.isEmpty() &&
                            it.matchedClusters.isEmpty() &&
                            it.unmatchedClusters.isEmpty(),
                        error = null,
                    )
                }
            }
            try {
                val (res, playerStatus) = coroutineScope {
                    val libraryDeferred = async { apiClient.getLibrary() }
                    val statusDeferred = if (!background) {
                        async {
                            try {
                                apiClient.getPlayerStatus()
                            } catch (err: CancellationException) {
                                throw err
                            } catch (_: Exception) {
                                null
                            }
                        }
                    } else {
                        null
                    }
                    libraryDeferred.await() to statusDeferred?.await()
                }
                if (seq != requestSeq) return@launch

                val matched = mutableListOf<WorkCluster>()
                val unmatched = mutableListOf<WorkCluster>()
                res.clusters.forEach { cluster ->
                    val anilistId = cluster.association?.anilistId ?: cluster.matched?.anilistId
                    val isMatchedOrDecided = (anilistId != null && anilistId > 0) ||
                        cluster.association?.mode == "none"
                    if (isMatchedOrDecided) {
                        matched.add(cluster)
                    } else {
                        unmatched.add(cluster)
                    }
                }
                val drops = res.folders.mapNotNull { f ->
                    val d = f.dropped
                    if (d != null && d.total > 0) {
                        DroppedWarningSummary(folderPath = f.path, total = d.total, groups = d.groups)
                    } else {
                        null
                    }
                }
                val folderErrors = res.folders.filter { !it.error.isNullOrBlank() }

                _uiState.update { state ->
                    val nextUnmatchedExpanded = if (!state.hasToggledUnmatched) {
                        matched.isEmpty() && unmatched.isNotEmpty()
                    } else {
                        state.unmatchedExpanded
                    }
                    state.copy(
                        loading = false,
                        error = null,
                        folders = res.folders,
                        continueWatching = res.continueWatching,
                        matchedClusters = matched,
                        unmatchedClusters = unmatched,
                        droppedWarnings = drops,
                        folderErrors = folderErrors,
                        identify = res.identify,
                        syncFailure = if (!background && playerStatus != null) {
                            playerStatus.sync
                        } else {
                            state.syncFailure
                        },
                        unmatchedExpanded = nextUnmatchedExpanded,
                    )
                }
                schedulePoll(res.identify)
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                if (seq != requestSeq) return@launch
                if (!background) {
                    _uiState.update {
                        it.copy(
                            loading = false,
                            error = err.message ?: "读取媒体库失败",
                        )
                    }
                    val current = _uiState.value
                    val hasExistingData = current.folders.isNotEmpty() ||
                        current.matchedClusters.isNotEmpty() ||
                        current.unmatchedClusters.isNotEmpty()
                    if (hasExistingData) {
                        schedulePoll(current.identify)
                    }
                } else {
                    schedulePoll(_uiState.value.identify)
                }
            }
        }
    }

    private fun schedulePoll(identify: LibraryIdentifyStatus?) {
        pollJob?.cancel()
        pollJob = null
        if (!pollingActive) return
        val delayMs = nextPollDelayMs(identify) ?: return
        pollJob = viewModelScope.launch {
            delay(delayMs)
            pollJob = null
            loadLibrary(background = true)
        }
    }

    private fun nextPollDelayMs(identify: LibraryIdentifyStatus?): Long? {
        if (identify == null) return null
        return when {
            identify.running -> pollRunningMs
            identify.waiting == true && identify.error.isNullOrBlank() -> pollWaitingMs
            !identify.error.isNullOrBlank() -> pollErrorMs
            else -> null
        }
    }

    fun addFolder(path: String) {
        val trimmed = path.trim()
        if (trimmed.isEmpty()) return
        viewModelScope.launch {
            _uiState.update { it.copy(addingFolder = true) }
            try {
                val res = apiClient.addFolder(trimmed)
                _uiState.update {
                    it.copy(
                        addingFolder = false,
                        toastMessage = "已添加文件夹，找到 ${res.stats.videos} 个视频",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        addingFolder = false,
                        toastMessage = err.message ?: "添加文件夹失败",
                    )
                }
            }
        }
    }

    fun rescan() {
        if (_uiState.value.rescanning) return
        viewModelScope.launch {
            _uiState.update { it.copy(rescanning = true) }
            try {
                val res = apiClient.rescanLibrary()
                _uiState.update {
                    it.copy(
                        rescanning = false,
                        toastMessage = "扫描完成：${res.stats.videos} 个视频，${res.stats.clusters} 组作品",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        rescanning = false,
                        toastMessage = err.message ?: "扫描失败",
                    )
                }
            }
        }
    }

    fun retrySync() {
        if (_uiState.value.retryingSync) return
        viewModelScope.launch {
            _uiState.update { it.copy(retryingSync = true) }
            try {
                val res = apiClient.retrySync()
                _uiState.update { state ->
                    state.copy(
                        retryingSync = false,
                        syncFailure = if (res.remaining == 0 && res.reason.isNullOrBlank()) {
                            null
                        } else {
                            state.syncFailure
                        },
                        toastMessage = formatSyncRetryMessage(res),
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        retryingSync = false,
                        toastMessage = err.message ?: "补记观看进度失败",
                    )
                }
            }
        }
    }

    fun dismissSyncedElsewhere(clusterKey: String, anilistId: Int) {
        if (_uiState.value.dismissingSyncedKey != null) return
        viewModelScope.launch {
            _uiState.update { it.copy(dismissingSyncedKey = clusterKey) }
            try {
                apiClient.dismissSyncedElsewhere(clusterKey = clusterKey, anilistId = anilistId)
                _uiState.update {
                    it.copy(
                        dismissingSyncedKey = null,
                        toastMessage = "已忽略同步冲突提示",
                    )
                }
                refresh()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        dismissingSyncedKey = null,
                        toastMessage = err.message ?: "忽略同步提示失败",
                    )
                }
            }
        }
    }

    fun toggleUnmatchedExpanded() {
        _uiState.update {
            it.copy(
                unmatchedExpanded = !it.unmatchedExpanded,
                hasToggledUnmatched = true,
            )
        }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    companion object {
        const val DEFAULT_POLL_RUNNING_MS = 2_000L
        const val DEFAULT_POLL_WAITING_MS = 5_000L
        const val DEFAULT_POLL_ERROR_MS = 15_000L

        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    LibraryViewModel(apiClient) as T
            }

        fun countCompletedEpisodes(cluster: WorkCluster): Int =
            cluster.groups
                .flatMap { it.items }
                .count { it.progress?.completed == true }

        fun clusterProgressFraction(cluster: WorkCluster): Float? {
            val total = cluster.episodeCount
            if (total <= 0) return null
            val completed = countCompletedEpisodes(cluster)
            if (completed <= 0) return null
            return (completed.toFloat() / total.toFloat()).coerceIn(0f, 1f)
        }

        fun formatSyncRetryMessage(result: SyncRetryResponse): String {
            val reason = result.reason?.trim().orEmpty()
            if (reason.isNotEmpty()) {
                return if (result.synced > 0) {
                    "已补记 ${result.synced} 集，剩余 ${result.remaining} 集未同步：$reason"
                } else {
                    reason
                }
            }
            return if (result.synced > 0) {
                if (result.remaining > 0) {
                    "已补记 ${result.synced} 集，剩余 ${result.remaining} 集待同步"
                } else {
                    "已补记 ${result.synced} 集，已全部同步到账号"
                }
            } else {
                if (result.remaining > 0) {
                    "暂未补记成功，仍有 ${result.remaining} 集待同步"
                } else {
                    "没有待同步的观看进度"
                }
            }
        }
    }
}
