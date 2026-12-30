package com.nagare.app.ui.torrents

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.DownloadTask
import com.nagare.app.data.DownloadsResponse
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SettingsResponse
import com.nagare.app.data.TorrentConfigRequest
import com.nagare.app.data.TorrentSettings
import com.nagare.app.data.TorrentStatusResponse
import com.nagare.app.data.WorkCluster
import java.util.Locale
import kotlin.math.ceil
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

enum class DownloadFilter(val label: String) {
    ALL("全部"),
    ACTIVE("下载中"),
    DONE("已完成"),
}

data class MatchedWork(
    val cover: String?,
    val anilistId: Int,
    val clusterKey: String,
)

data class TorrentsUiState(
    val loading: Boolean = true,
    val torrentStatus: TorrentStatusResponse? = null,
    val torrentStatusError: String? = null,
    val downloads: List<DownloadTask> = emptyList(),
    val downloadsLoaded: Boolean = false,
    val downloadsError: String? = null,
    val downloadDir: String = "",
    val torrentSettings: TorrentSettings? = null,
    val filter: DownloadFilter = DownloadFilter.ALL,
    val clusters: List<WorkCluster> = emptyList(),
    val stoppingStream: Boolean = false,
    val removingIds: Set<String> = emptySet(),
    val stoppingSeedingIds: Set<String> = emptySet(),
    val clearingCompleted: Boolean = false,
    val savingDownloadDir: Boolean = false,
    val dirDialogError: String? = null,
    val toastMessage: String? = null,
) {
    val allCount: Int get() = downloads.size

    val activeCount: Int
        get() = downloads.count { it.isActive }

    val doneCount: Int
        get() = downloads.count { it.state == "done" }

    val clearableDoneCount: Int
        get() = downloads.count { it.state == "done" && !it.seeding }

    val filteredDownloads: List<DownloadTask>
        get() = when (filter) {
            DownloadFilter.ALL -> downloads
            DownloadFilter.ACTIVE -> downloads.filter { it.isActive }
            DownloadFilter.DONE -> downloads.filter { it.state == "done" }
        }
}

class TorrentsViewModel(
    private val apiClient: NagareApiClient,
    private val statusPollMs: Long = DEFAULT_STATUS_POLL_MS,
    private val downloadsActivePollMs: Long = DEFAULT_DOWNLOADS_ACTIVE_POLL_MS,
    private val downloadsIdlePollMs: Long = DEFAULT_DOWNLOADS_IDLE_POLL_MS,
) : ViewModel() {

    private val _uiState = MutableStateFlow(TorrentsUiState())
    val uiState: StateFlow<TorrentsUiState> = _uiState.asStateFlow()

    private var pollingActive: Boolean = false
    private var statusPollJob: Job? = null
    private var downloadsPollJob: Job? = null
    private var lastLibraryTriggerKey: String = ""

    internal val hasActiveStatusPollJob: Boolean
        get() = statusPollJob?.isActive == true

    internal val hasActiveDownloadsPollJob: Boolean
        get() = downloadsPollJob?.isActive == true

    init {
        refresh()
    }

    fun setPollingActive(active: Boolean) {
        if (pollingActive == active) return
        pollingActive = active
        if (!active) {
            statusPollJob?.cancel()
            statusPollJob = null
            downloadsPollJob?.cancel()
            downloadsPollJob = null
        } else {
            scheduleStatusPoll()
            scheduleDownloadsPoll()
        }
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update {
                it.copy(
                    loading = !it.downloadsLoaded && it.torrentStatus == null,
                    downloadsError = null,
                    torrentStatusError = null,
                )
            }

            val bundle = coroutineScope {
                val statusDeferred = async { safeCall { apiClient.getTorrentStatus() } }
                val downloadsDeferred = async { safeCall { apiClient.getDownloads() } }
                val settingsDeferred = async { safeCall { apiClient.getSettings() } }
                val libraryDeferred = async { safeCall { apiClient.getLibrary() } }

                val (statusRes, statusErr) = statusDeferred.await()
                val (downloadsRes, downloadsErr) = downloadsDeferred.await()
                val (settingsRes, _) = settingsDeferred.await()
                val (libraryRes, _) = libraryDeferred.await()

                RefreshBundle(
                    status = statusRes,
                    statusError = statusErr,
                    downloads = downloadsRes,
                    downloadsError = downloadsErr,
                    settings = settingsRes,
                    clusters = libraryRes?.clusters,
                )
            }

            val downloadsRes = bundle.downloads
            val nextDownloads = downloadsRes?.downloads ?: _uiState.value.downloads
            if (downloadsRes != null) {
                lastLibraryTriggerKey = buildLibraryTriggerKey(downloadsRes.downloads)
            }

            val resolvedDir = bundle.settings?.torrent?.downloadDir?.takeIf { it.isNotBlank() }
                ?: downloadsRes?.dir?.takeIf { it.isNotBlank() }
                ?: _uiState.value.downloadDir

            _uiState.update { state ->
                state.copy(
                    loading = false,
                    torrentStatus = bundle.status,
                    torrentStatusError = bundle.statusError?.let { it.message ?: "读取磁力状态失败" },
                    downloads = nextDownloads,
                    downloadsLoaded = state.downloadsLoaded || downloadsRes != null,
                    downloadsError = if (downloadsRes == null) {
                        bundle.downloadsError?.message ?: "读取下载列表失败"
                    } else {
                        null
                    },
                    downloadDir = resolvedDir,
                    torrentSettings = bundle.settings?.torrent ?: state.torrentSettings,
                    clusters = bundle.clusters ?: state.clusters,
                )
            }

            if (pollingActive) {
                scheduleStatusPoll()
                scheduleDownloadsPoll()
            }
        }
    }

    fun selectFilter(filter: DownloadFilter) {
        _uiState.update { it.copy(filter = filter) }
    }

    fun stopTorrentStream() {
        if (_uiState.value.stoppingStream) return
        _uiState.update { it.copy(stoppingStream = true) }
        viewModelScope.launch {
            try {
                apiClient.stopTorrent()
                val updated = try {
                    apiClient.getTorrentStatus()
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    TorrentStatusResponse(active = false, phase = "idle")
                }
                _uiState.update {
                    it.copy(
                        stoppingStream = false,
                        torrentStatus = updated,
                        torrentStatusError = null,
                        toastMessage = "已停止边下边播",
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        stoppingStream = false,
                        toastMessage = err.message ?: "停止边下边播失败",
                    )
                }
            }
        }
    }

    fun pauseDownload(taskId: String) {
        if (taskId.isBlank() || taskId in _uiState.value.removingIds) return
        _uiState.update { it.copy(removingIds = it.removingIds + taskId) }
        viewModelScope.launch {
            try {
                apiClient.pauseDownload(taskId)
                pollDownloadsOnce()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { it.copy(toastMessage = err.message ?: "暂停下载失败") }
            } finally {
                _uiState.update { it.copy(removingIds = it.removingIds - taskId) }
            }
        }
    }

    fun resumeDownload(taskId: String) {
        if (taskId.isBlank() || taskId in _uiState.value.removingIds) return
        _uiState.update { it.copy(removingIds = it.removingIds + taskId) }
        viewModelScope.launch {
            try {
                apiClient.resumeDownload(taskId)
                pollDownloadsOnce()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { it.copy(toastMessage = err.message ?: "恢复下载失败") }
            } finally {
                _uiState.update { it.copy(removingIds = it.removingIds - taskId) }
            }
        }
    }

    fun stopDownloadSeeding(taskId: String) {
        if (taskId.isBlank() ||
            taskId in _uiState.value.stoppingSeedingIds ||
            taskId in _uiState.value.removingIds
        ) {
            return
        }
        _uiState.update { it.copy(stoppingSeedingIds = it.stoppingSeedingIds + taskId) }
        viewModelScope.launch {
            try {
                val updated = apiClient.stopDownloadSeeding(taskId)
                _uiState.update { state ->
                    state.copy(
                        downloads = state.downloads.map { if (it.id == taskId) updated else it },
                        downloadsError = null,
                        toastMessage = "已停止做种",
                    )
                }
                if (pollingActive) {
                    scheduleDownloadsPoll()
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { it.copy(toastMessage = err.message ?: "停止做种失败") }
            } finally {
                _uiState.update { it.copy(stoppingSeedingIds = it.stoppingSeedingIds - taskId) }
            }
        }
    }

    fun clearCompleted() {
        if (_uiState.value.clearingCompleted) return
        val targets = _uiState.value.downloads.filter {
            it.state == "done" &&
                !it.seeding &&
                it.id !in _uiState.value.removingIds &&
                it.id !in _uiState.value.stoppingSeedingIds
        }
        if (targets.isEmpty()) return
        val targetIds = targets.map { it.id }.toSet()
        _uiState.update {
            it.copy(
                clearingCompleted = true,
                removingIds = it.removingIds + targetIds,
            )
        }
        viewModelScope.launch {
            val succeededIds = mutableSetOf<String>()
            var failedCount = 0
            try {
                for (task in targets) {
                    try {
                        apiClient.removeDownload(task.id)
                        succeededIds.add(task.id)
                    } catch (err: CancellationException) {
                        throw err
                    } catch (_: Exception) {
                        failedCount++
                    }
                }
                val refreshed = try {
                    apiClient.getDownloads()
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    null
                }
                val toast = when {
                    succeededIds.isEmpty() && failedCount > 0 -> "清空已完成记录失败（$failedCount 条失败）"
                    failedCount > 0 -> "已清空 ${succeededIds.size} 条已完成记录，$failedCount 条失败"
                    else -> "已清空 ${succeededIds.size} 条已完成记录"
                }
                _uiState.update { state ->
                    val nextList = refreshed?.downloads ?: state.downloads.filterNot { it.id in succeededIds }
                    state.copy(
                        downloads = nextList,
                        downloadsError = if (refreshed != null) null else state.downloadsError,
                        toastMessage = toast,
                    )
                }
                if (pollingActive) {
                    scheduleDownloadsPoll()
                }
            } finally {
                _uiState.update { state ->
                    state.copy(
                        clearingCompleted = false,
                        removingIds = state.removingIds - targetIds,
                    )
                }
            }
        }
    }

    fun removeDownload(taskId: String) {
        if (taskId.isBlank() ||
            taskId in _uiState.value.removingIds ||
            taskId in _uiState.value.stoppingSeedingIds
        ) {
            return
        }
        _uiState.update { it.copy(removingIds = it.removingIds + taskId) }
        viewModelScope.launch {
            try {
                apiClient.removeDownload(taskId)
                val refreshed = try {
                    apiClient.getDownloads()
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    null
                }
                _uiState.update { state ->
                    val nextList = refreshed?.downloads ?: state.downloads.filterNot { it.id == taskId }
                    state.copy(
                        removingIds = state.removingIds - taskId,
                        downloads = nextList,
                        downloadsError = null,
                        toastMessage = "已移除下载任务",
                    )
                }
                if (pollingActive) {
                    scheduleDownloadsPoll()
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { state ->
                    state.copy(
                        removingIds = state.removingIds - taskId,
                        toastMessage = err.message ?: "删除下载任务失败",
                    )
                }
            }
        }
    }

    fun updateDownloadDir(rawDir: String, onSuccess: () -> Unit = {}) {
        val cleanDir = rawDir.trim()
        if (cleanDir.isEmpty()) {
            _uiState.update { it.copy(dirDialogError = "请输入下载目录路径") }
            return
        }
        if (!cleanDir.startsWith("/")) {
            _uiState.update { it.copy(dirDialogError = "下载目录请填写以 / 开头的绝对路径") }
            return
        }
        if (_uiState.value.savingDownloadDir) return
        _uiState.update { it.copy(savingDownloadDir = true, dirDialogError = null) }

        viewModelScope.launch {
            try {
                val latestSettings = try {
                    apiClient.getSettings().torrent
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    _uiState.value.torrentSettings
                }
                val req = if (latestSettings != null) {
                    TorrentConfigRequest(
                        seeding = latestSettings.seeding,
                        seedAfterDownload = latestSettings.seedAfterDownload,
                        trackers = latestSettings.trackers,
                        useDefaultTrackers = latestSettings.useDefaultTrackers,
                        portForwarding = latestSettings.portForwarding,
                        listenPort = latestSettings.listenPort,
                        downloadDir = cleanDir,
                    )
                } else {
                    TorrentConfigRequest(downloadDir = cleanDir)
                }
                val updatedTorrent = apiClient.updateTorrentConfig(req)
                val updatedDownloads = try {
                    apiClient.getDownloads()
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    null
                }
                _uiState.update { state ->
                    state.copy(
                        savingDownloadDir = false,
                        dirDialogError = null,
                        torrentSettings = updatedTorrent,
                        downloadDir = updatedTorrent.downloadDir.ifBlank { cleanDir },
                        downloads = updatedDownloads?.downloads ?: state.downloads,
                        toastMessage = "下载目录已更新",
                    )
                }
                onSuccess()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        savingDownloadDir = false,
                        dirDialogError = err.message ?: "修改下载目录失败",
                    )
                }
            }
        }
    }

    fun clearDirDialogError() {
        _uiState.update { it.copy(dirDialogError = null) }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    private fun scheduleStatusPoll() {
        statusPollJob?.cancel()
        statusPollJob = null
        if (!pollingActive) return
        statusPollJob = viewModelScope.launch {
            delay(statusPollMs)
            statusPollJob = null
            if (!pollingActive) return@launch
            pollTorrentStatusOnce()
            scheduleStatusPoll()
        }
    }

    private suspend fun pollTorrentStatusOnce() {
        try {
            val status = apiClient.getTorrentStatus()
            _uiState.update {
                it.copy(
                    torrentStatus = status,
                    torrentStatusError = null,
                )
            }
        } catch (err: CancellationException) {
            throw err
        } catch (err: Exception) {
            _uiState.update {
                it.copy(
                    torrentStatus = null,
                    torrentStatusError = err.message ?: "读取磁力状态失败",
                )
            }
        }
    }

    private fun scheduleDownloadsPoll() {
        downloadsPollJob?.cancel()
        downloadsPollJob = null
        if (!pollingActive) return
        val needsFastPoll = shouldFastPollDownloads(_uiState.value.downloads)
        val delayMs = if (needsFastPoll) downloadsActivePollMs else downloadsIdlePollMs
        downloadsPollJob = viewModelScope.launch {
            delay(delayMs)
            downloadsPollJob = null
            if (!pollingActive) return@launch
            pollDownloadsOnce()
            scheduleDownloadsPoll()
        }
    }

    private suspend fun pollDownloadsOnce() {
        try {
            val res = apiClient.getDownloads()
            val triggerKey = buildLibraryTriggerKey(res.downloads)
            val updatedClusters = if (triggerKey.isNotEmpty() && triggerKey != lastLibraryTriggerKey) {
                lastLibraryTriggerKey = triggerKey
                try {
                    apiClient.getLibrary().clusters
                } catch (err: CancellationException) {
                    throw err
                } catch (_: Exception) {
                    null
                }
            } else {
                null
            }
            _uiState.update { state ->
                state.copy(
                    downloads = res.downloads,
                    downloadsLoaded = true,
                    downloadsError = null,
                    downloadDir = state.downloadDir.ifBlank { res.dir },
                    clusters = updatedClusters ?: state.clusters,
                )
            }
        } catch (err: CancellationException) {
            throw err
        } catch (err: Exception) {
            _uiState.update { state ->
                state.copy(
                    downloadsError = err.message ?: "读取下载列表失败",
                )
            }
        }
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

    private data class RefreshBundle(
        val status: TorrentStatusResponse?,
        val statusError: Throwable?,
        val downloads: DownloadsResponse?,
        val downloadsError: Throwable?,
        val settings: SettingsResponse?,
        val clusters: List<WorkCluster>?,
    )

    companion object {
        const val DEFAULT_STATUS_POLL_MS = 1_500L
        const val DEFAULT_DOWNLOADS_ACTIVE_POLL_MS = 2_000L
        const val DEFAULT_DOWNLOADS_IDLE_POLL_MS = 10_000L

        private val BRACKET_TAG_REGEX = Regex("""(?:\[[^\]]*]|【[^】]*】|\([^)]*\)|（[^）]*）)""")
        private val SEPARATOR_REGEX = Regex("""[\s._-]+""")

        fun isTaskActive(task: DownloadTask): Boolean = task.isActive

        fun shouldFastPollDownloads(downloads: List<DownloadTask>): Boolean =
            downloads.any { isTaskActive(it) || it.seeding }

        fun formatEta(seconds: Double): String {
            if (!seconds.isFinite() || seconds <= 0.0) return ""
            val s = ceil(seconds).toLong()
            if (s < 60L) return "剩余 $s 秒"
            val m = s / 60L
            if (m < 60L) return "剩余 $m 分钟"
            val h = m / 60L
            val remM = m % 60L
            if (h < 24L) {
                return if (remM > 0L) "剩余 $h 小时 $remM 分" else "剩余 $h 小时"
            }
            val d = h / 24L
            return "剩余 $d 天"
        }

        fun formatTaskEta(task: DownloadTask): String {
            val total = task.size ?: return ""
            if (task.state != "downloading" || task.downRate <= 0L || total <= task.bytesDone) {
                return ""
            }
            val remainingSeconds = (total - task.bytesDone).toDouble() / task.downRate.toDouble()
            return formatEta(remainingSeconds)
        }

        fun baseName(path: String): String {
            val trimmed = path.trim()
            if (trimmed.isEmpty()) return ""
            val idx = maxOf(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
            val leaf = if (idx >= 0) trimmed.substring(idx + 1) else trimmed
            return leaf.trim().lowercase(Locale.US)
        }

        fun normalizeTitle(raw: String): String {
            return raw
                .replace(BRACKET_TAG_REGEX, " ")
                .replace(SEPARATOR_REGEX, " ")
                .trim()
                .lowercase(Locale.US)
        }

        fun matchCluster(task: DownloadTask, clusters: List<WorkCluster>): MatchedWork? {
            if (clusters.isEmpty()) return null

            if (task.paths.isNotEmpty()) {
                val targetNames = task.paths.map(::baseName).filter { it.isNotEmpty() }.toSet()
                if (targetNames.isNotEmpty()) {
                    for (cluster in clusters) {
                        val hit = cluster.groups.any { group ->
                            group.items.any { item -> baseName(item.fileName) in targetNames }
                        }
                        if (hit) {
                            return MatchedWork(
                                cover = cluster.cover?.takeIf { it.isNotBlank() },
                                anilistId = cluster.association?.anilistId ?: cluster.matched?.anilistId ?: 0,
                                clusterKey = cluster.clusterKey,
                            )
                        }
                    }
                }
            }

            val taskCandidates = listOfNotNull(task.name, task.title)
                .map(::normalizeTitle)
                .filter { it.length >= 2 }
            if (taskCandidates.isEmpty()) return null

            for (cluster in clusters) {
                val clusterNames = listOfNotNull(
                    cluster.association?.title,
                    cluster.matched?.title,
                    cluster.title,
                )
                    .map(::normalizeTitle)
                    .filter { it.length >= 2 }
                val matched = clusterNames.any { cn ->
                    taskCandidates.any { tn -> tn == cn || tn.contains(cn) || cn.contains(tn) }
                }
                if (matched) {
                    return MatchedWork(
                        cover = cluster.cover?.takeIf { it.isNotBlank() },
                        anilistId = cluster.association?.anilistId ?: cluster.matched?.anilistId ?: 0,
                        clusterKey = cluster.clusterKey,
                    )
                }
            }
            return null
        }

        private fun buildLibraryTriggerKey(downloads: List<DownloadTask>): String {
            if (downloads.isEmpty()) return ""
            return downloads.joinToString(",") { "${it.id}:${it.state}" }
        }

        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    TorrentsViewModel(apiClient) as T
            }
    }
}
