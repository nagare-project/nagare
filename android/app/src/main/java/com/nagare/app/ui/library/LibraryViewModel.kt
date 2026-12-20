package com.nagare.app.ui.library

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.ContinueWatchingItem
import com.nagare.app.data.DroppedEntry
import com.nagare.app.data.LibraryFolder
import com.nagare.app.data.LibraryIdentifyStatus
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.WorkCluster
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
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
    val error: String? = null,
    val folders: List<LibraryFolder> = emptyList(),
    val continueWatching: List<ContinueWatchingItem> = emptyList(),
    val matchedClusters: List<WorkCluster> = emptyList(),
    val unmatchedClusters: List<WorkCluster> = emptyList(),
    val droppedWarnings: List<DroppedWarningSummary> = emptyList(),
    val folderErrors: List<LibraryFolder> = emptyList(),
    val identify: LibraryIdentifyStatus? = null,
    val unmatchedExpanded: Boolean = false,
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
                        loading = it.folders.isEmpty() && it.matchedClusters.isEmpty(),
                        error = null,
                    )
                }
            }
            try {
                val res = apiClient.getLibrary()
                if (seq != requestSeq) return@launch
                val matched = mutableListOf<WorkCluster>()
                val unmatched = mutableListOf<WorkCluster>()
                res.clusters.forEach { cluster ->
                    val anilistId = cluster.association?.anilistId ?: cluster.matched?.anilistId
                    if (anilistId != null && anilistId > 0) {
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

    fun toggleUnmatchedExpanded() {
        _uiState.update { it.copy(unmatchedExpanded = !it.unmatchedExpanded) }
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
    }
}
