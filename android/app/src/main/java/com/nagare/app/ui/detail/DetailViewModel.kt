package com.nagare.app.ui.detail

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.LibraryItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.WorkCluster
import com.nagare.app.ui.components.Formatters
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

data class LocalEpisodeRow(
    val fileId: String,
    val episode: Int?,
    val title: String,
    val subtitle: String,
    val positionSec: Double,
    val durationSec: Double,
    val completed: Boolean,
) {
    val progressFraction: Float
        get() = if (durationSec > 0.0 && !completed) {
            (positionSec / durationSec).toFloat().coerceIn(0f, 1f)
        } else {
            0f
        }
}

data class DetailUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val catalogErrorNote: String? = null,
    val detail: AnimeDetailResponse? = null,
    val cluster: WorkCluster? = null,
    val episodes: List<LocalEpisodeRow> = emptyList(),
    val primaryEpisode: LocalEpisodeRow? = null,
    val watchlistStatus: String? = null,
    val loggedIn: Boolean = false,
    val updatingWatchlist: Boolean = false,
    val freshnessBanner: String? = null,
    val toastMessage: String? = null,
)

class DetailViewModel(
    private val apiClient: NagareApiClient,
    private val anilistId: Int,
    private val clusterKey: String,
) : ViewModel() {

    private val _uiState = MutableStateFlow(DetailUiState())
    val uiState: StateFlow<DetailUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = true, error = null, catalogErrorNote = null) }

            val detailDeferred = async {
                if (anilistId > 0) runCatching { apiClient.getDetail(anilistId) } else null
            }
            val libraryDeferred = async { runCatching { apiClient.getLibrary() } }
            val listsDeferred = async { runCatching { apiClient.getLists() } }

            val detailResult = detailDeferred.await()
            val detail = detailResult?.getOrNull()
            val detailFailure = detailResult?.exceptionOrNull()

            val library = libraryDeferred.await().getOrNull()
            val cluster = library?.clusters?.firstOrNull { c ->
                (clusterKey.isNotBlank() && c.clusterKey == clusterKey) ||
                    (anilistId > 0 && (c.association?.anilistId == anilistId || c.matched?.anilistId == anilistId))
            }

            val lists = listsDeferred.await().getOrNull()
            val trackedEntry = if (anilistId > 0) {
                lists?.entries?.firstOrNull { it.anilistId == anilistId }
            } else {
                null
            }

            if (detail == null && cluster == null) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = detailFailure?.message ?: "找不到该作品信息",
                    )
                }
                return@launch
            }

            val epTitleMap = detail?.episodeTitles?.associate { it.episode to it.title }.orEmpty()
            val localRows = buildLocalEpisodeRows(cluster, epTitleMap)
            val resumeTarget = pickPrimaryEpisode(localRows)
            val freshness = Formatters.formatFreshnessMessage(detail?.freshness)

            _uiState.update {
                it.copy(
                    loading = false,
                    error = null,
                    catalogErrorNote = if (detail == null && detailFailure != null) {
                        "目录详情暂不可用，当前显示本地媒体库分组"
                    } else {
                        null
                    },
                    detail = detail,
                    cluster = cluster,
                    episodes = localRows,
                    primaryEpisode = resumeTarget,
                    watchlistStatus = trackedEntry?.status,
                    loggedIn = lists?.loggedIn ?: false,
                    freshnessBanner = freshness,
                )
            }
        }
    }

    fun setWatchlistStatus(status: String) {
        if (anilistId <= 0 || _uiState.value.updatingWatchlist) return
        val current = _uiState.value.watchlistStatus
        viewModelScope.launch {
            _uiState.update { it.copy(updatingWatchlist = true) }
            try {
                if (current.equals(status, ignoreCase = true)) {
                    apiClient.deleteListEntry(anilistId)
                    _uiState.update {
                        it.copy(
                            updatingWatchlist = false,
                            watchlistStatus = null,
                            toastMessage = "已移出追番",
                        )
                    }
                } else {
                    val watchedCount = _uiState.value.episodes.count { it.completed }
                    apiClient.saveListEntry(
                        anilistId = anilistId,
                        status = status,
                        currentEpisode = watchedCount,
                    )
                    _uiState.update {
                        it.copy(
                            updatingWatchlist = false,
                            watchlistStatus = status,
                            toastMessage = "已标记为「${Formatters.formatWatchlistStatus(status)}」",
                        )
                    }
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        updatingWatchlist = false,
                        toastMessage = err.message ?: "更新追番状态失败，请先登录账号",
                    )
                }
            }
        }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    companion object {
        fun factory(
            apiClient: NagareApiClient,
            anilistId: Int,
            clusterKey: String,
        ): ViewModelProvider.Factory = object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <T : ViewModel> create(modelClass: Class<T>): T =
                DetailViewModel(apiClient, anilistId, clusterKey) as T
        }

        private fun buildLocalEpisodeRows(
            cluster: WorkCluster?,
            epTitleMap: Map<Int, String>,
        ): List<LocalEpisodeRow> {
            if (cluster == null) return emptyList()
            val allItems = cluster.groups
                .flatMap { group -> group.items.map { item -> group.label to item } }
            val sorted = allItems.sortedWith(
                compareBy<Pair<String, LibraryItem>> { it.second.kind != "episode" }
                    .thenBy { it.second.episode ?: Int.MAX_VALUE }
                    .thenBy { it.second.fileName },
            )
            return sorted.map { (_, item) ->
                val ep = item.episode
                val catalogTitle = ep?.let { epTitleMap[it] }
                val title = catalogTitle?.takeIf { it.isNotBlank() }
                    ?: ep?.let { "第 $it 集" }
                    ?: item.fileName
                val metaParts = buildList {
                    item.resolution?.takeIf { it.isNotBlank() }?.let { add(it) }
                    item.group?.takeIf { it.isNotBlank() }?.let { add(it) }
                    if (item.sizeBytes > 0L) add(Formatters.formatBytes(item.sizeBytes))
                }
                LocalEpisodeRow(
                    fileId = item.fileId,
                    episode = ep,
                    title = title,
                    subtitle = metaParts.joinToString(" · ").ifBlank { item.fileName },
                    positionSec = item.progress?.positionSec ?: 0.0,
                    durationSec = item.progress?.durationSec ?: 0.0,
                    completed = item.progress?.completed == true,
                )
            }
        }

        private fun pickPrimaryEpisode(rows: List<LocalEpisodeRow>): LocalEpisodeRow? {
            if (rows.isEmpty()) return null
            // Prefer in-progress episode, then first unwatched episode, else first episode.
            return rows.firstOrNull { !it.completed && it.positionSec > 1.0 }
                ?: rows.firstOrNull { !it.completed }
                ?: rows.first()
        }
    }
}
