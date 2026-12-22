package com.nagare.app.ui.detail

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.AiringInfo
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.EpisodeMetadata
import com.nagare.app.data.EpisodeOffsetResponse
import com.nagare.app.data.LibraryItem
import com.nagare.app.data.ListEntry
import com.nagare.app.data.MagnetSearchItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.NagareApiException
import com.nagare.app.data.PluginSearchEvent
import com.nagare.app.data.PluginSource
import com.nagare.app.data.SourceCandidate
import com.nagare.app.data.SourcePluginEvent
import com.nagare.app.data.SourceResolveEpisode
import com.nagare.app.data.SourceResolvePreferences
import com.nagare.app.data.SourceResolveRequest
import com.nagare.app.data.SourceResolveSubject
import com.nagare.app.data.TorrentFile
import com.nagare.app.data.TorrentPlayRequest
import com.nagare.app.data.WorkCluster
import com.nagare.app.ui.components.Formatters
import java.net.URLEncoder
import java.time.Instant
import java.time.LocalDate
import java.time.OffsetDateTime
import java.time.ZoneId
import java.util.Locale
import kotlin.math.abs
import kotlin.math.max
import kotlin.math.roundToInt
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

const val WATCHLIST_WATCHING = "watching"
const val WATCHLIST_PLAN_TO_WATCH = "plan_to_watch"
const val WATCHLIST_COMPLETED = "completed"
const val WATCHLIST_DROPPED = "dropped"

enum class DetailEpisodeTab(val label: String) {
    LOCAL("本地媒体库"),
    ONLINE("在线播放"),
}

enum class SubtitleScript {
    SIMP,
    TRAD,
    BOTH,
}

enum class MagnetSubtitleFilter(val label: String) {
    ALL("全部字幕"),
    SIMP("简中"),
    TRAD("繁中"),
}

enum class MagnetTitleVariantKind(val label: String) {
    ALL("全标题"),
    CHINESE("中文"),
    NATIVE("日文"),
    ROMAJI("罗马音"),
}

data class MagnetTitleVariant(
    val kind: MagnetTitleVariantKind,
    val query: String,
)

data class LocalEpisodeVersion(
    val fileId: String,
    val fileName: String,
    val clusterKey: String,
    val clusterTitle: String,
    val group: String?,
    val resolution: String?,
    val sizeBytes: Long,
    val positionSec: Double,
    val durationSec: Double,
    val completed: Boolean,
    val subtitle: String,
) {
    val progressFraction: Float
        get() = if (durationSec > 0.0 && !completed) {
            (positionSec / durationSec).toFloat().coerceIn(0f, 1f)
        } else {
            0f
        }
}

data class DetailEpisodeRow(
    val key: String,
    val episode: Int?,
    val title: String,
    val subtitle: String,
    val isMissing: Boolean,
    val airDate: String? = null,
    val durationMin: Int? = null,
    val description: String? = null,
    val primaryVersion: LocalEpisodeVersion? = null,
    val versions: List<LocalEpisodeVersion> = emptyList(),
) {
    val versionCount: Int get() = versions.size
    val completed: Boolean get() = versions.any { it.completed }
    val positionSec: Double get() = primaryVersion?.positionSec ?: 0.0
    val durationSec: Double get() = primaryVersion?.durationSec ?: 0.0
    val progressFraction: Float get() = primaryVersion?.progressFraction ?: 0f
}

data class OnlineSourcesUiState(
    val selectedEpisode: Int? = null,
    val manualEpisodeInput: String = "1",
    val gridView: Boolean = true,
    val searching: Boolean = false,
    val streamDone: Boolean = false,
    val pluginUnavailable: Boolean = false,
    val errorMessage: String? = null,
    val sourceErrors: List<String> = emptyList(),
    val candidates: List<SourceCandidate> = emptyList(),
    val pluginSources: List<PluginSource> = emptyList(),
    val startingCandidateId: String? = null,
    val pendingTorrentCandidate: SourceCandidate? = null,
    val pendingTorrentFiles: List<TorrentFile> = emptyList(),
)

data class MagnetRowItem(
    val key: String,
    val item: MagnetSearchItem,
    val fansub: String,
    val displayTitle: String,
    val episodeBadge: String?,
    val resolution: String?,
    val subtitleTag: String?,
    val script: SubtitleScript?,
    val sizeText: String,
    val dateText: String,
    val sourceLabel: String,
)

data class MagnetSheetUiState(
    val initialized: Boolean = false,
    val query: String = "",
    val activeVariant: MagnetTitleVariantKind = MagnetTitleVariantKind.ALL,
    val subtitleFilter: MagnetSubtitleFilter = MagnetSubtitleFilter.ALL,
    val selectedFansub: String? = null,
    val searchingLocal: Boolean = false,
    val searchingPlugin: Boolean = false,
    val rawLocalItems: List<MagnetSearchItem> = emptyList(),
    val rawPluginItems: List<MagnetSearchItem> = emptyList(),
    val allRows: List<MagnetRowItem> = emptyList(),
    val filteredRows: List<MagnetRowItem> = emptyList(),
    val fansubOptions: List<Pair<String?, Int>> = emptyList(),
    val sourceLabels: Map<String, String> = emptyMap(),
    val errorMessage: String? = null,
    val startingMagnetKey: String? = null,
    val pendingTorrentItem: MagnetSearchItem? = null,
    val pendingTorrentFiles: List<TorrentFile> = emptyList(),
    val downloadingKeys: Set<String> = emptySet(),
    val downloadedKeys: Set<String> = emptySet(),
) {
    val isSearching: Boolean get() = searchingLocal || searchingPlugin
}

data class DetailUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val catalogErrorNote: String? = null,
    val detail: AnimeDetailResponse? = null,
    val cluster: WorkCluster? = null,
    val matchedClusters: List<WorkCluster> = emptyList(),
    val episodeMetadata: List<EpisodeMetadata> = emptyList(),
    val episodeOffset: EpisodeOffsetResponse? = null,
    val episodes: List<DetailEpisodeRow> = emptyList(),
    val extraFiles: List<LocalEpisodeVersion> = emptyList(),
    val primaryEpisode: DetailEpisodeRow? = null,
    val nextAiring: AiringInfo? = null,
    val nextAiringLabel: String? = null,
    val airedEpisodeCount: Int = 0,
    val watchlistEntry: ListEntry? = null,
    val watchlistStatus: String? = null,
    val watchlistEpisode: Int = 0,
    val watchlistScore: Int? = null,
    val loggedIn: Boolean = false,
    val updatingWatchlist: Boolean = false,
    val selectedTab: DetailEpisodeTab = DetailEpisodeTab.LOCAL,
    val onlineTabVisited: Boolean = false,
    val onlineSources: OnlineSourcesUiState = OnlineSourcesUiState(),
    val magnetSheet: MagnetSheetUiState = MagnetSheetUiState(),
    val freshnessBanner: String? = null,
    val toastMessage: String? = null,
    val toastShowTorrentsAction: Boolean = false,
)

class DetailViewModel(
    private val apiClient: NagareApiClient,
    private val anilistId: Int,
    private val clusterKey: String,
    private val clockMs: () -> Long = { System.currentTimeMillis() },
) : ViewModel() {

    private val _uiState = MutableStateFlow(DetailUiState())
    val uiState: StateFlow<DetailUiState> = _uiState.asStateFlow()

    private var onlineSearchJob: Job? = null
    private var magnetLocalJob: Job? = null
    private var magnetPluginJob: Job? = null
    private var onlinePlayJob: Job? = null
    private var magnetPlayJob: Job? = null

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
            val epMetaDeferred = async {
                if (anilistId > 0) runCatching { apiClient.getEpisodeMetadata(anilistId) } else null
            }
            val epOffsetDeferred = async {
                if (anilistId > 0) runCatching { apiClient.getEpisodeOffset(anilistId) } else null
            }

            val detailResult = detailDeferred.await()
            val detail = detailResult?.getOrNull()
            val detailFailure = detailResult?.exceptionOrNull()

            val library = libraryDeferred.await().getOrNull()
            val matchedClusters = findMatchingClusters(library?.clusters.orEmpty(), anilistId, clusterKey)
            val primaryCluster = matchedClusters.firstOrNull()

            val lists = listsDeferred.await().getOrNull()
            val trackedEntry = if (anilistId > 0) {
                lists?.entries?.firstOrNull { it.anilistId == anilistId }
            } else {
                null
            }

            // Degrade silently if episode metadata or offset fails.
            val epMeta = epMetaDeferred.await()?.getOrNull().orEmpty()
            val epOffset = epOffsetDeferred.await()?.getOrNull()

            if (detail == null && matchedClusters.isEmpty()) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = detailFailure?.message ?: "找不到该作品信息",
                    )
                }
                return@launch
            }

            val nowMs = clockMs()
            val merged = buildEpisodeDisplay(
                clusters = matchedClusters,
                detail = detail,
                episodeMetadata = epMeta,
                episodeOffset = epOffset,
                nowMs = nowMs,
            )
            val nextAiring = nextEpisodeAiring(detail, epMeta, nowMs)
            val nextAiringLabel = nextAiring?.let { formatAiringPill(it, detail?.status, nowMs) }
            val airedCount = computeAiredEpisodeCount(
                detail = detail,
                episodeMetadata = epMeta,
                watchedEpisode = trackedEntry?.currentEpisode ?: 0,
                nowMs = nowMs,
            )
            val defaultManualEp = max(1, (trackedEntry?.currentEpisode ?: 0) + 1)
                .let { ep -> if (airedCount > 0) ep.coerceAtMost(airedCount) else ep }
            val freshness = Formatters.formatFreshnessMessage(detail?.freshness)

            _uiState.update { prev ->
                prev.copy(
                    loading = false,
                    error = null,
                    catalogErrorNote = if (detail == null && detailFailure != null) {
                        "目录详情暂不可用，当前显示本地媒体库分组"
                    } else {
                        null
                    },
                    detail = detail,
                    cluster = primaryCluster,
                    matchedClusters = matchedClusters,
                    episodeMetadata = epMeta,
                    episodeOffset = epOffset,
                    episodes = merged.episodes,
                    extraFiles = merged.extras,
                    primaryEpisode = merged.primaryEpisode,
                    nextAiring = nextAiring,
                    nextAiringLabel = nextAiringLabel,
                    airedEpisodeCount = airedCount,
                    watchlistEntry = trackedEntry,
                    watchlistStatus = normalizeWatchlistStatus(trackedEntry?.status),
                    watchlistEpisode = trackedEntry?.currentEpisode ?: 0,
                    watchlistScore = trackedEntry?.score,
                    loggedIn = lists?.loggedIn ?: false,
                    onlineSources = if (prev.onlineSources.selectedEpisode == null) {
                        prev.onlineSources.copy(manualEpisodeInput = defaultManualEp.toString())
                    } else {
                        prev.onlineSources
                    },
                    freshnessBanner = freshness,
                )
            }
        }
    }

    // ---------- Tabs ----------

    fun selectEpisodeTab(tab: DetailEpisodeTab) {
        if (anilistId <= 0 && tab == DetailEpisodeTab.ONLINE) return
        _uiState.update {
            it.copy(
                selectedTab = tab,
                onlineTabVisited = it.onlineTabVisited || tab == DetailEpisodeTab.ONLINE,
            )
        }
    }

    fun findOnlineSourceForEpisode(episode: Int) {
        if (anilistId <= 0 || episode < 1) return
        _uiState.update {
            it.copy(
                selectedTab = DetailEpisodeTab.ONLINE,
                onlineTabVisited = true,
            )
        }
        resolveOnlineEpisode(episode)
    }

    // ---------- Watchlist ----------

    fun saveWatchlistEntry(
        status: String,
        currentEpisode: Int,
        score: Int?,
        onSaved: () -> Unit = {},
    ) {
        if (anilistId <= 0 || _uiState.value.updatingWatchlist) return
        val normalizedStatus = normalizeWatchlistStatus(status) ?: WATCHLIST_PLAN_TO_WATCH
        val safeEpisode = currentEpisode.coerceAtLeast(0)
        val safeScore = score?.takeIf { it in 1..10 }
        viewModelScope.launch {
            _uiState.update { it.copy(updatingWatchlist = true) }
            try {
                val saved = apiClient.saveListEntry(
                    anilistId = anilistId,
                    status = normalizedStatus,
                    currentEpisode = safeEpisode,
                    score = safeScore,
                )
                val normalizedSavedStatus = normalizeWatchlistStatus(saved.status) ?: normalizedStatus
                _uiState.update {
                    it.copy(
                        updatingWatchlist = false,
                        loggedIn = true,
                        watchlistEntry = saved,
                        watchlistStatus = normalizedSavedStatus,
                        watchlistEpisode = saved.currentEpisode,
                        watchlistScore = saved.score,
                        toastMessage = "已保存追番状态「${formatWatchlistStatusLabel(normalizedSavedStatus)}」",
                        toastShowTorrentsAction = false,
                    )
                }
                onSaved()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        updatingWatchlist = false,
                        toastMessage = err.message ?: "更新追番状态失败，请先登录账号",
                        toastShowTorrentsAction = false,
                    )
                }
            }
        }
    }

    fun removeWatchlistEntry(onRemoved: () -> Unit = {}) {
        if (anilistId <= 0 || _uiState.value.updatingWatchlist) return
        viewModelScope.launch {
            _uiState.update { it.copy(updatingWatchlist = true) }
            try {
                apiClient.deleteListEntry(anilistId)
                _uiState.update {
                    it.copy(
                        updatingWatchlist = false,
                        watchlistEntry = null,
                        watchlistStatus = null,
                        watchlistEpisode = 0,
                        watchlistScore = null,
                        toastMessage = "已移出追番清单",
                        toastShowTorrentsAction = false,
                    )
                }
                onRemoved()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        updatingWatchlist = false,
                        toastMessage = err.message ?: "移出追番失败",
                        toastShowTorrentsAction = false,
                    )
                }
            }
        }
    }

    // ---------- Online Sources (09) ----------

    fun setOnlineGridView(grid: Boolean) {
        _uiState.update {
            it.copy(onlineSources = it.onlineSources.copy(gridView = grid))
        }
    }

    fun setManualOnlineEpisodeInput(input: String) {
        val digitsOnly = input.filter { it.isDigit() }.take(4)
        _uiState.update {
            it.copy(onlineSources = it.onlineSources.copy(manualEpisodeInput = digitsOnly))
        }
    }

    fun resolveOnlineEpisode(episode: Int) {
        if (anilistId <= 0 || episode < 1) return
        onlineSearchJob?.cancel()
        if (_uiState.value.onlineSources.pendingTorrentCandidate != null) {
            viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
        }
        val state = _uiState.value
        val detail = state.detail
        val cluster = state.cluster
        val epTitle = state.episodes.firstOrNull { it.episode == episode }?.title
            ?: state.episodeMetadata.firstOrNull { it.episode == episode }?.title
            ?: detail?.episodeTitles?.firstOrNull { it.episode == episode }?.title

        val titles = buildList {
            detail?.title?.takeIf { it.isNotBlank() }?.let { add(it.trim()) }
            detail?.titleNative?.takeIf { it.isNotBlank() }?.let { add(it.trim()) }
            detail?.titleEnglish?.takeIf { it.isNotBlank() }?.let { add(it.trim()) }
            detail?.titleRomaji?.takeIf { it.isNotBlank() }?.let { add(it.trim()) }
            cluster?.title?.takeIf { it.isNotBlank() }?.let { add(it.trim()) }
        }.distinct()
        if (titles.isEmpty()) return

        val ids = buildMap {
            put("anilist", anilistId.toString())
            detail?.bgmId?.takeIf { it > 0 }?.let { put("bgm", it.toString()) }
        }
        val request = SourceResolveRequest(
            schema = "nagare-resolve-request/v1",
            subject = SourceResolveSubject(
                ids = ids,
                titles = titles,
                season = cluster?.season,
                year = detail?.year,
            ),
            episode = SourceResolveEpisode(
                number = episode.toString(),
                absolute = episode.toDouble(),
                title = epTitle?.takeIf { it.isNotBlank() },
            ),
            preferences = SourceResolvePreferences(
                preferredTransports = listOf("hls", "http", "torrent"),
            ),
        )

        _uiState.update {
            it.copy(
                onlineSources = it.onlineSources.copy(
                    selectedEpisode = episode,
                    manualEpisodeInput = episode.toString(),
                    searching = true,
                    streamDone = false,
                    pluginUnavailable = false,
                    errorMessage = null,
                    sourceErrors = emptyList(),
                    candidates = emptyList(),
                    pendingTorrentCandidate = null,
                    pendingTorrentFiles = emptyList(),
                ),
            )
        }

        onlineSearchJob = viewModelScope.launch {
            launch {
                val plugin = runCatching { apiClient.getSourcePlugin() }.getOrNull()
                if (plugin != null) {
                    _uiState.update {
                        it.copy(onlineSources = it.onlineSources.copy(pluginSources = plugin.sources))
                    }
                }
            }
            try {
                apiClient.streamSourceCandidates(request).collect { event ->
                    when (event) {
                        is SourcePluginEvent.Candidate -> {
                            _uiState.update { cur ->
                                val existing = cur.onlineSources.candidates
                                if (existing.any { it.id == event.candidate.id }) {
                                    cur
                                } else {
                                    val updated = sortSourceCandidates(existing + event.candidate)
                                    cur.copy(onlineSources = cur.onlineSources.copy(candidates = updated))
                                }
                            }
                        }
                        is SourcePluginEvent.SourceError -> {
                            val friendly = friendlySourceError(event.category, event.message)
                            val sourceName = _uiState.value.onlineSources.pluginSources
                                .firstOrNull { it.id == event.sourceId }?.name ?: event.sourceId
                            _uiState.update { cur ->
                                cur.copy(
                                    onlineSources = cur.onlineSources.copy(
                                        sourceErrors = cur.onlineSources.sourceErrors + "$sourceName：$friendly",
                                    ),
                                )
                            }
                        }
                        is SourcePluginEvent.HostError -> {
                            _uiState.update { cur ->
                                cur.copy(
                                    onlineSources = cur.onlineSources.copy(
                                        searching = false,
                                        streamDone = true,
                                        errorMessage = event.message.ifBlank { "来源插件服务异常" },
                                    ),
                                )
                            }
                        }
                        is SourcePluginEvent.Done -> {
                            _uiState.update { cur ->
                                cur.copy(
                                    onlineSources = cur.onlineSources.copy(
                                        searching = false,
                                        streamDone = true,
                                    ),
                                )
                            }
                        }
                    }
                }
                _uiState.update { cur ->
                    if (cur.onlineSources.searching) {
                        cur.copy(
                            onlineSources = cur.onlineSources.copy(
                                searching = false,
                                streamDone = true,
                            ),
                        )
                    } else {
                        cur
                    }
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update { cur ->
                    cur.copy(
                        onlineSources = cur.onlineSources.copy(
                            searching = false,
                            streamDone = true,
                            pluginUnavailable = unavailable,
                            errorMessage = err.message ?: "在线找源失败",
                        ),
                    )
                }
            }
        }
    }

    fun stopOnlineSearch() {
        onlineSearchJob?.cancel()
        onlineSearchJob = null
        _uiState.update {
            it.copy(
                onlineSources = it.onlineSources.copy(
                    searching = false,
                    streamDone = true,
                ),
            )
        }
    }

    fun playOnlineCandidate(
        candidate: SourceCandidate,
        onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        val online = _uiState.value.onlineSources
        if (online.startingCandidateId != null) return
        val episode = online.selectedEpisode ?: 1
        val detail = _uiState.value.detail
        val displayTitle = detail?.title ?: _uiState.value.cluster?.title ?: candidate.metadata.title ?: "第 $episode 集"
        val altTitles = listOfNotNull(detail?.titleNative, detail?.titleEnglish, detail?.titleRomaji)
            .map { it.trim() }
            .filter { it.isNotEmpty() && !it.equals(displayTitle, ignoreCase = true) }
            .distinct()

        onlinePlayJob?.cancel()
        onlinePlayJob = viewModelScope.launch {
            _uiState.update {
                it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = candidate.id))
            }
            try {
                if (candidate.transport.type.equals("torrent", ignoreCase = true)) {
                    val (magnet, torrentUrl) = resolveCandidateTorrentLocator(candidate.transport)
                    if (magnet == null && torrentUrl == null) {
                        throw IllegalStateException("该 BT 候选缺少磁力或种子地址")
                    }
                    val resp = apiClient.startTorrentPlay(
                        TorrentPlayRequest(
                            magnet = magnet,
                            torrentUrl = torrentUrl,
                            title = candidate.metadata.title ?: displayTitle,
                            episodeHint = episode,
                            suggestedFileIndex = candidate.transport.fileIndex,
                            anilistId = anilistId.takeIf { it > 0 },
                            titles = listOf(displayTitle) + altTitles,
                        ),
                    )
                    if (resp.needSelection) {
                        _uiState.update {
                            it.copy(
                                onlineSources = it.onlineSources.copy(
                                    startingCandidateId = null,
                                    pendingTorrentCandidate = candidate,
                                    pendingTorrentFiles = resp.files,
                                ),
                            )
                        }
                    } else {
                        val fileId = resp.fileId
                        _uiState.update {
                            it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = null))
                        }
                        if (!fileId.isNullOrBlank()) {
                            onPlayEpisode(fileId, displayTitle, episode, 0.0)
                        } else {
                            showToast("未找到可播放的视频文件")
                        }
                    }
                } else {
                    val playResp = apiClient.playSourceCandidate(
                        candidate = candidate,
                        title = displayTitle,
                        episode = episode,
                        anilistId = anilistId,
                        altTitles = altTitles,
                    )
                    _uiState.update {
                        it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = null))
                    }
                    if (playResp.fileId.isNotBlank()) {
                        onPlayEpisode(playResp.fileId, displayTitle, episode, 0.0)
                    } else {
                        showToast("后端未返回播放地址")
                    }
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = null))
                }
                showToast(err.message ?: "启动在线播放失败")
            }
        }
    }

    fun selectOnlineTorrentFile(
        file: TorrentFile,
        onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        val candidate = _uiState.value.onlineSources.pendingTorrentCandidate ?: return
        val episode = file.episode ?: _uiState.value.onlineSources.selectedEpisode ?: 1
        val detail = _uiState.value.detail
        val displayTitle = detail?.title ?: _uiState.value.cluster?.title ?: file.name
        val altTitles = listOfNotNull(detail?.titleNative, detail?.titleEnglish, detail?.titleRomaji)
            .map { it.trim() }
            .filter { it.isNotEmpty() && !it.equals(displayTitle, ignoreCase = true) }
            .distinct()

        onlinePlayJob?.cancel()
        onlinePlayJob = viewModelScope.launch {
            _uiState.update {
                it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = candidate.id))
            }
            try {
                val (magnet, torrentUrl) = resolveCandidateTorrentLocator(candidate.transport)
                if (magnet == null && torrentUrl == null) {
                    throw IllegalStateException("该 BT 候选缺少磁力或种子地址")
                }
                val resp = apiClient.startTorrentPlay(
                    TorrentPlayRequest(
                        magnet = magnet,
                        torrentUrl = torrentUrl,
                        title = candidate.metadata.title ?: displayTitle,
                        episodeHint = episode,
                        fileIndex = file.index,
                        anilistId = anilistId.takeIf { it > 0 },
                        titles = listOf(displayTitle) + altTitles,
                    ),
                )
                _uiState.update {
                    it.copy(
                        onlineSources = it.onlineSources.copy(
                            startingCandidateId = null,
                            pendingTorrentCandidate = null,
                            pendingTorrentFiles = emptyList(),
                        ),
                    )
                }
                val fileId = resp.fileId
                if (!fileId.isNullOrBlank()) {
                    onPlayEpisode(fileId, displayTitle, episode, 0.0)
                } else {
                    showToast("未找到可播放的视频文件")
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = null))
                }
                showToast(err.message ?: "起播所选文件失败")
            }
        }
    }

    fun cancelOnlinePlay() {
        onlinePlayJob?.cancel()
        onlinePlayJob = null
        _uiState.update {
            it.copy(onlineSources = it.onlineSources.copy(startingCandidateId = null))
        }
        viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
        showToast("已取消播放准备")
    }

    fun dismissOnlineTorrentSelection() {
        onlinePlayJob?.cancel()
        onlinePlayJob = null
        _uiState.update {
            it.copy(
                onlineSources = it.onlineSources.copy(
                    startingCandidateId = null,
                    pendingTorrentCandidate = null,
                    pendingTorrentFiles = emptyList(),
                ),
            )
        }
        viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
    }

    // ---------- Magnet Releases Sheet (10) ----------

    fun ensureMagnetSearchInitialized() {
        if (_uiState.value.magnetSheet.initialized) return
        val defaultQuery = defaultMagnetSearchTerm()
        searchMagnets(query = defaultQuery, variant = MagnetTitleVariantKind.ALL)
    }

    fun refreshMagnetSearch() {
        val ms = _uiState.value.magnetSheet
        val effectiveQuery = ms.query.trim().ifEmpty { defaultMagnetSearchTerm() }
        searchMagnets(query = effectiveQuery, variant = ms.activeVariant)
    }

    fun updateMagnetQuery(query: String) {
        _uiState.update {
            it.copy(magnetSheet = it.magnetSheet.copy(query = query))
        }
    }

    fun submitMagnetQuery() {
        val raw = _uiState.value.magnetSheet.query.trim()
        if (raw.isEmpty()) {
            searchMagnets(
                query = defaultMagnetSearchTerm(),
                variant = MagnetTitleVariantKind.ALL,
            )
        } else {
            searchMagnets(
                query = raw,
                variant = _uiState.value.magnetSheet.activeVariant,
            )
        }
    }

    fun pickMagnetTitleVariant(variant: MagnetTitleVariantKind) {
        val current = _uiState.value.magnetSheet.activeVariant
        if (variant == MagnetTitleVariantKind.ALL || current == variant) {
            _uiState.update {
                it.copy(
                    magnetSheet = it.magnetSheet.copy(
                        query = "",
                        activeVariant = MagnetTitleVariantKind.ALL,
                        selectedFansub = null,
                    ),
                )
            }
            searchMagnets(query = defaultMagnetSearchTerm(), variant = MagnetTitleVariantKind.ALL)
            return
        }
        val titleForKind = availableTitleVariants().firstOrNull { it.kind == variant }?.query ?: return
        _uiState.update {
            it.copy(
                magnetSheet = it.magnetSheet.copy(
                    query = titleForKind,
                    activeVariant = variant,
                    selectedFansub = null,
                ),
            )
        }
        searchMagnets(query = titleForKind, variant = variant)
    }

    fun selectMagnetSubtitleFilter(filter: MagnetSubtitleFilter) {
        _uiState.update { state ->
            val updatedSheet = rebuildMagnetView(
                sheet = state.magnetSheet.copy(subtitleFilter = filter),
                seasonEpisodes = state.detail?.episodes,
                episodeOffset = state.episodeOffset,
            )
            state.copy(magnetSheet = updatedSheet)
        }
    }

    fun selectMagnetFansub(fansub: String?) {
        _uiState.update { state ->
            val next = if (state.magnetSheet.selectedFansub == fansub) null else fansub
            val updatedSheet = rebuildMagnetView(
                sheet = state.magnetSheet.copy(selectedFansub = next),
                seasonEpisodes = state.detail?.episodes,
                episodeOffset = state.episodeOffset,
            )
            state.copy(magnetSheet = updatedSheet)
        }
    }

    fun availableTitleVariants(): List<MagnetTitleVariant> {
        val detail = _uiState.value.detail ?: return emptyList()
        val otherKeys = setOfNotNull(
            detail.titleRomaji?.trim()?.lowercase(Locale.US),
            detail.titleEnglish?.trim()?.lowercase(Locale.US),
            detail.titleNative?.trim()?.lowercase(Locale.US),
        ).filter { it.isNotEmpty() }.toSet()
        val mainTitle = detail.title.trim()
        val chineseTitle = mainTitle.takeIf { it.isNotEmpty() && it.lowercase(Locale.US) !in otherKeys }

        val candidates = listOf(
            MagnetTitleVariantKind.CHINESE to chineseTitle,
            MagnetTitleVariantKind.NATIVE to detail.titleNative,
            MagnetTitleVariantKind.ROMAJI to detail.titleRomaji,
        )
        val seen = mutableSetOf<String>()
        val out = mutableListOf<MagnetTitleVariant>()
        for ((kind, raw) in candidates) {
            val cleaned = raw?.trim().orEmpty()
            val key = cleaned.lowercase(Locale.US)
            if (cleaned.isEmpty() || !seen.add(key)) continue
            out.add(MagnetTitleVariant(kind, cleaned))
        }
        return out
    }

    private fun defaultMagnetSearchTerm(): String {
        val state = _uiState.value
        return state.detail?.title?.trim()?.takeIf { it.isNotEmpty() }
            ?: state.cluster?.title?.trim()?.takeIf { it.isNotEmpty() }
            ?: ""
    }

    fun searchMagnets(
        query: String,
        variant: MagnetTitleVariantKind = MagnetTitleVariantKind.ALL,
    ) {
        val trimmed = query.trim()
        if (trimmed.isEmpty()) return

        magnetLocalJob?.cancel()
        magnetPluginJob?.cancel()

        val state = _uiState.value
        val detail = state.detail
        val allTitles = if (variant == MagnetTitleVariantKind.ALL) {
            listOfNotNull(
                detail?.title,
                detail?.titleNative,
                detail?.titleRomaji,
                detail?.titleEnglish,
            ).map { it.trim() }
                .filter { it.isNotEmpty() && !it.equals(trimmed, ignoreCase = true) }
                .distinct()
        } else {
            emptyList()
        }
        val defaultEp = max(1, state.watchlistEpisode + 1).let { next ->
            if (state.airedEpisodeCount > 0) next.coerceAtMost(state.airedEpisodeCount) else next
        }

        if (_uiState.value.magnetSheet.pendingTorrentItem != null) {
            viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
        }

        _uiState.update { cur ->
            cur.copy(
                magnetSheet = cur.magnetSheet.copy(
                    initialized = true,
                    activeVariant = variant,
                    searchingLocal = true,
                    searchingPlugin = true,
                    rawLocalItems = emptyList(),
                    rawPluginItems = emptyList(),
                    allRows = emptyList(),
                    filteredRows = emptyList(),
                    fansubOptions = emptyList(),
                    errorMessage = null,
                    pendingTorrentItem = null,
                    pendingTorrentFiles = emptyList(),
                ),
            )
        }

        magnetLocalJob = viewModelScope.launch {
            val sourcesDeferred = async { runCatching { apiClient.getSources() }.getOrNull() }
            try {
                val res = apiClient.searchMagnets(
                    query = trimmed,
                    anilistId = anilistId.takeIf { it > 0 },
                    bgmId = detail?.bgmId?.takeIf { it > 0 },
                    year = detail?.year,
                    altTitles = allTitles,
                )
                val sources = sourcesDeferred.await()
                val sourceMap = sources?.sources?.associate { it.id to it.name }.orEmpty()
                _uiState.update { cur ->
                    val mergedSheet = rebuildMagnetView(
                        sheet = cur.magnetSheet.copy(
                            searchingLocal = false,
                            rawLocalItems = res.items,
                            sourceLabels = sourceMap.ifEmpty { cur.magnetSheet.sourceLabels },
                        ),
                        seasonEpisodes = cur.detail?.episodes,
                        episodeOffset = cur.episodeOffset,
                    )
                    cur.copy(magnetSheet = mergedSheet)
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { cur ->
                    val noResultsYet = cur.magnetSheet.rawPluginItems.isEmpty() && !cur.magnetSheet.searchingPlugin
                    cur.copy(
                        magnetSheet = cur.magnetSheet.copy(
                            searchingLocal = false,
                            errorMessage = if (noResultsYet) err.message ?: "搜索磁力资源失败" else cur.magnetSheet.errorMessage,
                        ),
                    )
                }
            }
        }

        magnetPluginJob = viewModelScope.launch {
            try {
                apiClient.streamPluginMagnets(
                    query = trimmed,
                    episode = defaultEp,
                    anilistId = anilistId.takeIf { it > 0 },
                    bgmId = detail?.bgmId?.takeIf { it > 0 },
                    year = detail?.year,
                    altTitles = allTitles,
                ).collect { event ->
                    when (event) {
                        is PluginSearchEvent.Item -> {
                            _uiState.update { cur ->
                                val nextPlugin = cur.magnetSheet.rawPluginItems + event.item
                                val mergedSheet = rebuildMagnetView(
                                    sheet = cur.magnetSheet.copy(rawPluginItems = nextPlugin),
                                    seasonEpisodes = cur.detail?.episodes,
                                    episodeOffset = cur.episodeOffset,
                                )
                                cur.copy(magnetSheet = mergedSheet)
                            }
                        }
                        is PluginSearchEvent.Done -> {
                            _uiState.update { cur ->
                                cur.copy(magnetSheet = cur.magnetSheet.copy(searchingPlugin = false))
                            }
                        }
                        is PluginSearchEvent.Scope, is PluginSearchEvent.Outcome -> Unit
                    }
                }
                _uiState.update { cur ->
                    if (cur.magnetSheet.searchingPlugin) {
                        cur.copy(magnetSheet = cur.magnetSheet.copy(searchingPlugin = false))
                    } else {
                        cur
                    }
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update { cur ->
                    val showErr = cur.magnetSheet.allRows.isEmpty() &&
                        !cur.magnetSheet.searchingLocal &&
                        cur.magnetSheet.errorMessage == null
                    val nextError = when {
                        !showErr -> cur.magnetSheet.errorMessage
                        err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE -> cur.magnetSheet.errorMessage
                        else -> err.message ?: "插件磁力搜索失败"
                    }
                    cur.copy(
                        magnetSheet = cur.magnetSheet.copy(
                            searchingPlugin = false,
                            errorMessage = nextError,
                        ),
                    )
                }
            }
        }
    }

    fun playMagnetItem(
        row: MagnetRowItem,
        onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        val ms = _uiState.value.magnetSheet
        if (ms.startingMagnetKey != null) return
        val item = row.item
        val detail = _uiState.value.detail
        val displayTitle = detail?.title ?: _uiState.value.cluster?.title ?: item.title
        val catalogTitles = listOfNotNull(
            detail?.title,
            detail?.titleRomaji,
            detail?.titleNative,
            detail?.titleEnglish,
        ).map { it.trim() }.filter { it.isNotEmpty() }.distinct()
        val episodeHint = if (item.kind == "batch") null else item.episode

        magnetPlayJob?.cancel()
        magnetPlayJob = viewModelScope.launch {
            _uiState.update {
                it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = row.key))
            }
            try {
                val res = apiClient.startTorrentPlay(
                    TorrentPlayRequest(
                        magnet = if (item.torrentUrl.isNullOrBlank()) item.magnet else null,
                        torrentUrl = item.torrentUrl?.takeIf { it.isNotBlank() },
                        title = item.title,
                        episodeHint = episodeHint,
                        suggestedFileIndex = item.fileIndex,
                        anilistId = anilistId.takeIf { it > 0 },
                        titles = catalogTitles.takeIf { it.isNotEmpty() },
                    ),
                )
                if (res.needSelection) {
                    _uiState.update {
                        it.copy(
                            magnetSheet = it.magnetSheet.copy(
                                startingMagnetKey = null,
                                pendingTorrentItem = item,
                                pendingTorrentFiles = res.files,
                            ),
                        )
                    }
                } else {
                    val fileId = res.fileId
                    _uiState.update {
                        it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = null))
                    }
                    if (!fileId.isNullOrBlank()) {
                        onPlayEpisode(fileId, displayTitle, episodeHint ?: 0, 0.0)
                    } else {
                        showToast("未找到可播放的视频文件")
                    }
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update {
                    it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = null))
                }
                showToast(
                    if (unavailable) "磁力引擎不可用（503），可先复制磁力链接"
                    else err.message ?: "边下边播启动失败",
                )
            }
        }
    }

    fun selectMagnetTorrentFile(
        file: TorrentFile,
        onPlayEpisode: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        val ms = _uiState.value.magnetSheet
        val item = ms.pendingTorrentItem ?: return
        if (ms.startingMagnetKey != null) return
        val detail = _uiState.value.detail
        val displayTitle = detail?.title ?: _uiState.value.cluster?.title ?: item.title
        val altTitles = listOfNotNull(detail?.titleNative, detail?.titleEnglish, detail?.titleRomaji)
            .map { it.trim() }
            .filter { it.isNotEmpty() && !it.equals(displayTitle, ignoreCase = true) }
            .distinct()
        val episodeHint = file.episode ?: item.episode

        magnetPlayJob?.cancel()
        magnetPlayJob = viewModelScope.launch {
            _uiState.update {
                it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = releaseKey(item)))
            }
            try {
                val res = apiClient.startTorrentPlay(
                    TorrentPlayRequest(
                        magnet = if (item.torrentUrl.isNullOrBlank()) item.magnet else null,
                        torrentUrl = item.torrentUrl?.takeIf { it.isNotBlank() },
                        title = item.title,
                        episodeHint = episodeHint,
                        fileIndex = file.index,
                        anilistId = anilistId.takeIf { it > 0 },
                        titles = listOf(displayTitle) + altTitles,
                    ),
                )
                val fileId = res.fileId
                _uiState.update {
                    it.copy(
                        magnetSheet = it.magnetSheet.copy(
                            startingMagnetKey = null,
                            pendingTorrentItem = null,
                            pendingTorrentFiles = emptyList(),
                        ),
                    )
                }
                if (!fileId.isNullOrBlank()) {
                    onPlayEpisode(fileId, displayTitle, episodeHint ?: 0, 0.0)
                } else {
                    showToast("未找到可播放的视频文件")
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = null))
                }
                showToast(err.message ?: "起播所选文件失败")
            }
        }
    }

    fun cancelMagnetPlay() {
        magnetPlayJob?.cancel()
        magnetPlayJob = null
        _uiState.update {
            it.copy(magnetSheet = it.magnetSheet.copy(startingMagnetKey = null))
        }
        viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
        showToast("已取消边下边播")
    }

    fun cancelMagnetTorrentSelection() {
        magnetPlayJob?.cancel()
        magnetPlayJob = null
        _uiState.update {
            it.copy(
                magnetSheet = it.magnetSheet.copy(
                    pendingTorrentItem = null,
                    pendingTorrentFiles = emptyList(),
                    startingMagnetKey = null,
                ),
            )
        }
        viewModelScope.launch { runCatching { apiClient.stopTorrent() } }
    }

    fun downloadMagnetItem(row: MagnetRowItem) {
        val ms = _uiState.value.magnetSheet
        if (row.key in ms.downloadingKeys || row.key in ms.downloadedKeys) return
        val item = row.item

        viewModelScope.launch {
            _uiState.update {
                it.copy(magnetSheet = it.magnetSheet.copy(downloadingKeys = it.magnetSheet.downloadingKeys + row.key))
            }
            try {
                apiClient.addDownload(
                    magnet = if (item.torrentUrl.isNullOrBlank()) item.magnet else null,
                    torrentUrl = item.torrentUrl?.takeIf { it.isNotBlank() },
                    title = item.title,
                )
                _uiState.update {
                    it.copy(
                        magnetSheet = it.magnetSheet.copy(
                            downloadingKeys = it.magnetSheet.downloadingKeys - row.key,
                            downloadedKeys = it.magnetSheet.downloadedKeys + row.key,
                        ),
                        toastMessage = "已加入下载：${item.title}",
                        toastShowTorrentsAction = true,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        magnetSheet = it.magnetSheet.copy(
                            downloadingKeys = it.magnetSheet.downloadingKeys - row.key,
                        ),
                        toastMessage = err.message ?: "加入下载失败",
                        toastShowTorrentsAction = false,
                    )
                }
            }
        }
    }

    fun showToast(message: String, showTorrentsAction: Boolean = false) {
        _uiState.update {
            it.copy(
                toastMessage = message,
                toastShowTorrentsAction = showTorrentsAction,
            )
        }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null, toastShowTorrentsAction = false) }
    }

    override fun onCleared() {
        super.onCleared()
        onlineSearchJob?.cancel()
        magnetLocalJob?.cancel()
        magnetPluginJob?.cancel()
    }

    companion object {
        private const val HTTP_SERVICE_UNAVAILABLE = 503
        private const val UNGROUPED_LABEL = "未分类"

        private val BTIH_REGEX = Regex("btih:([0-9a-zA-Z]{32,40})", RegexOption.IGNORE_CASE)
        private val RESOLUTION_REGEX = Regex("\\d+")
        private val ZERO_WIDTH_REGEX = Regex("[\\u200b-\\u200d\\u2060\\ufeff]")
        private val LEADING_BRACKET_REGEX = Regex("^\\s*[\\[【]([^\\]】]{1,60})[\\]】]\\s*")

        private val BOTH_SCRIPTS_REGEX = Regex(
            "简繁|簡繁|繁简|繁簡|(?:CHS|GB)\\s*[&+＆/／_、]\\s*(?:CHT|BIG5)|(?:CHT|BIG5)\\s*[&+＆/／_、]\\s*(?:CHS|GB)",
            RegexOption.IGNORE_CASE,
        )
        private val SIMP_CHINESE_TEXT_REGEX = Regex("简|簡体|簡體")
        private val TRAD_CHINESE_TEXT_REGEX = Regex("繁")
        private val SIMP_TAG_REGEX = Regex("(^|[^A-Za-z0-9])(CHS|GB|SC)(?![A-Za-z0-9])", RegexOption.IGNORE_CASE)
        private val TRAD_TAG_REGEX = Regex("(^|[^A-Za-z0-9])(CHT|BIG5|TC)(?![A-Za-z0-9])", RegexOption.IGNORE_CASE)
        private val SIZE_BEFORE_GB_REGEX = Regex("\\d\\s*$")

        private val CHINESE_LANG_REGEX = Regex("^(?:zh|chi|zho|chs|cht)(?:[-_]|$)|[简繁簡中]", RegexOption.IGNORE_CASE)
        private val CHINESE_MARK_REGEX = Regex(
            "简繁|簡繁|[简繁簡][体體日中英字]|中文|中字|双语|雙語|字幕[组組社]|\\b(?:CHS|CHT|BIG5|GB)\\b",
            RegexOption.IGNORE_CASE,
        )
        private val BATCH_WORD_REGEX = Regex("batch|合集|全集|全\\s*\\d{1,3}\\s*[话話集]|\\bcomplete\\b|BD-?(?:Rip|Box)|Blu-?ray", RegexOption.IGNORE_CASE)

        private val SOURCE_SCORE: Map<String, Int> = mapOf(
            "tosho" to 6,
            "garden" to 5,
            "anibt" to 5,
            "acg" to 4,
            "nyaa" to 3,
            "dmhy" to 2,
            "mikan" to 1,
        )

        private val SOURCE_LABELS: Map<String, String> = mapOf(
            "dmhy" to "动漫花园",
            "garden" to "Anime Garden",
            "anibt" to "AniBT",
            "nyaa" to "Nyaa",
            "mikan" to "蜜柑",
            "acg" to "ACG.RIP",
            "tosho" to "AnimeTosho",
        )

        fun factory(
            apiClient: NagareApiClient,
            anilistId: Int,
            clusterKey: String,
        ): ViewModelProvider.Factory = object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <T : ViewModel> create(modelClass: Class<T>): T =
                DetailViewModel(apiClient, anilistId, clusterKey) as T
        }

        // ---------- Watchlist Helpers ----------

        fun normalizeWatchlistStatus(raw: String?): String? = when (raw?.trim()?.lowercase(Locale.US)) {
            "watching", "current" -> WATCHLIST_WATCHING
            "plan_to_watch", "planned", "planning" -> WATCHLIST_PLAN_TO_WATCH
            "completed" -> WATCHLIST_COMPLETED
            "dropped" -> WATCHLIST_DROPPED
            else -> null
        }

        fun formatWatchlistStatusLabel(raw: String?): String = when (normalizeWatchlistStatus(raw)) {
            WATCHLIST_WATCHING -> "在看"
            WATCHLIST_PLAN_TO_WATCH -> "想看"
            WATCHLIST_COMPLETED -> "看过"
            WATCHLIST_DROPPED -> "搁置"
            else -> "未收藏"
        }

        // ---------- Cluster Matching & Episode Offset ----------

        fun findMatchingClusters(
            clusters: List<WorkCluster>,
            anilistId: Int,
            clusterKey: String,
        ): List<WorkCluster> {
            if (clusters.isEmpty()) return emptyList()
            val explicit = clusterKey.takeIf { it.isNotBlank() }?.let { key ->
                clusters.firstOrNull { it.clusterKey == key }
            }
            if (anilistId <= 0) {
                return listOfNotNull(explicit)
            }
            val associated = clusters.filter { c ->
                val assoc = c.association
                if (assoc != null) {
                    assoc.mode == "manual" && assoc.anilistId == anilistId
                } else {
                    c.matched?.anilistId == anilistId
                }
            }.filter { c ->
                // Guard against season conflicts when an explicit cluster was requested.
                explicit == null ||
                    c.clusterKey == explicit.clusterKey ||
                    explicit.season == null ||
                    c.season == null ||
                    c.season == explicit.season
            }
            val combined = buildList {
                if (explicit != null) add(explicit)
                addAll(associated)
            }.distinctBy { it.clusterKey }

            return combined.sortedWith(
                compareByDescending<WorkCluster> { it.association?.mode == "manual" }
                    .thenByDescending { it.clusterKey == clusterKey }
                    .thenByDescending { it.episodeCount },
            )
        }

        private fun isPlayableKind(kind: String): Boolean {
            val k = kind.lowercase(Locale.US)
            return k == "main" || k == "movie" || k == "" || k == "episode"
        }

        private fun isMainEpisodeKind(kind: String): Boolean {
            val k = kind.lowercase(Locale.US)
            return k == "main" || k == "" || k == "episode"
        }

        /**
         * Translates continuous multi-season episode numbers in local filenames into 1..total site episode numbers.
         * Ported directly from `frontend/src/lib/episodeOffset.ts`.
         */
        fun toSiteNumbers(
            numbers: List<Int>,
            total: Int?,
            episodeOffset: EpisodeOffsetResponse?,
        ): Map<Int, Int> {
            val distinct = numbers.filter { it >= 0 }.distinct()
            val out = distinct.associateWith { it }.toMutableMap()
            if (distinct.isEmpty() || episodeOffset == null) return out

            val usableOffset = if (episodeOffset.known && episodeOffset.offset > 0) episodeOffset.offset else null
            val rules = episodeOffset.ruleOffsets.filter { it != 0 }.distinct()

            if (total == null || total <= 0) {
                if (usableOffset != null && distinct.min() > usableOffset) {
                    for (n in distinct) out[n] = n - usableOffset
                }
                return out
            }

            for (shift in rules) {
                val anyOutside = distinct.any { it < 1 || it > total }
                val allInRange = distinct.all { (it - shift) in 1..total }
                if (anyOutside && allInRange) {
                    for (n in distinct) out[n] = n - shift
                    return out
                }
            }

            if (usableOffset != null) {
                val allInRange = distinct.all { (it - usableOffset) in 1..total }
                if (allInRange) {
                    for (n in distinct) out[n] = n - usableOffset
                    return out
                }
            }

            val mixedShifts = buildList {
                addAll(rules.filter { it > 0 })
                if (usableOffset != null && usableOffset !in rules) add(usableOffset)
            }
            if (mixedShifts.isEmpty()) return out

            val held = distinct.toSet()
            for (shift in mixedShifts) {
                var moved = false
                val next = out.toMutableMap()
                for (n in distinct) {
                    val site = n - shift
                    if (n > total && site in 1..total && site !in held) {
                        next[n] = site
                        moved = true
                    }
                }
                if (moved) return next
            }
            return out
        }

        // ---------- Airing & Episode Metadata ----------

        fun parseEpochMs(raw: String?): Long? {
            val text = raw?.trim().orEmpty()
            if (text.isEmpty()) return null
            runCatching { return Instant.parse(text).toEpochMilli() }
            runCatching { return OffsetDateTime.parse(text).toInstant().toEpochMilli() }
            runCatching {
                return LocalDate.parse(text)
                    .atStartOfDay(ZoneId.systemDefault())
                    .toInstant()
                    .toEpochMilli()
            }
            return null
        }

        fun episodeHasAired(
            meta: EpisodeMetadata,
            detail: AnimeDetailResponse?,
            nowMs: Long = System.currentTimeMillis(),
        ): Boolean {
            val epochMs = parseEpochMs(meta.airedAt) ?: parseEpochMs(meta.airDate)
            if (epochMs != null) return epochMs <= nowMs
            if (detail?.status == "NOT_YET_RELEASED") return false
            val next = detail?.nextAiring
            if (next != null && next.at * 1000L > nowMs) {
                return meta.episode < next.episode
            }
            return true
        }

        fun nextEpisodeAiring(
            detail: AnimeDetailResponse?,
            episodeMetadata: List<EpisodeMetadata>,
            nowMs: Long = System.currentTimeMillis(),
        ): AiringInfo? {
            val direct = detail?.nextAiring
            if (direct != null && direct.at * 1000L > nowMs) return direct
            return episodeMetadata
                .mapNotNull { ep ->
                    val ms = parseEpochMs(ep.airedAt) ?: return@mapNotNull null
                    if (ms > nowMs) AiringInfo(episode = ep.episode, at = ms / 1000L) else null
                }
                .minByOrNull { it.at }
        }

        fun formatAiringPill(
            airing: AiringInfo,
            status: String?,
            nowMs: Long = System.currentTimeMillis(),
        ): String {
            val diffSec = abs(airing.at * 1000L - nowMs) / 1000.0
            val amount = when {
                diffSec >= 86400.0 -> "${max(1, (diffSec / 86400.0).roundToInt())} 天"
                diffSec >= 3600.0 -> "${max(1, (diffSec / 3600.0).roundToInt())} 小时"
                else -> "${max(1, (diffSec / 60.0).roundToInt())} 分钟"
            }
            val prefix = if (status == "RELEASING") "放送中 · " else ""
            val suffix = if (airing.at * 1000L >= nowMs) "后播出" else "前播出"
            return "${prefix}第 ${airing.episode} 集 $amount$suffix"
        }

        fun computeAiredEpisodeCount(
            detail: AnimeDetailResponse?,
            episodeMetadata: List<EpisodeMetadata>,
            watchedEpisode: Int,
            nowMs: Long = System.currentTimeMillis(),
        ): Int {
            if (detail == null) return 0
            if (detail.format == "MOVIE") return 1
            val airedMeta = episodeMetadata.filter { episodeHasAired(it, detail, nowMs) }
            val hasDates = episodeMetadata.any { !it.airedAt.isNullOrBlank() || !it.airDate.isNullOrBlank() }
            if (hasDates && airedMeta.isNotEmpty()) {
                return airedMeta.maxOf { it.episode }
            }
            val knownAired = maxOf(
                watchedEpisode,
                detail.recentAiring?.episode ?: 0,
                (detail.nextAiring?.episode ?: 1) - 1,
            )
            return when {
                detail.status == "NOT_YET_RELEASED" -> knownAired
                detail.status == "RELEASING" || detail.episodes == null -> knownAired
                else -> max(knownAired, detail.episodes)
            }
        }

        data class EpisodeDisplayResult(
            val episodes: List<DetailEpisodeRow>,
            val extras: List<LocalEpisodeVersion>,
            val primaryEpisode: DetailEpisodeRow?,
        )

        private data class RemappedLocalItem(
            val cluster: WorkCluster,
            val item: LibraryItem,
            val mappedEpisode: Int?,
        )

        fun buildEpisodeDisplay(
            clusters: List<WorkCluster>,
            detail: AnimeDetailResponse?,
            episodeMetadata: List<EpisodeMetadata>,
            episodeOffset: EpisodeOffsetResponse?,
            nowMs: Long = System.currentTimeMillis(),
        ): EpisodeDisplayResult {
            // Merge detail.episodeTitles and /episodes metadata.
            val metaMap = linkedMapOf<Int, EpisodeMetadata>()
            detail?.episodeTitles.orEmpty().forEach { ref ->
                metaMap[ref.episode] = EpisodeMetadata(episode = ref.episode, title = ref.title)
            }
            episodeMetadata.forEach { ep ->
                val existing = metaMap[ep.episode]
                metaMap[ep.episode] = if (ep.title.isBlank() && existing != null) {
                    ep.copy(title = existing.title)
                } else {
                    ep
                }
            }

            val seenFileIds = HashSet<String>()
            val playableItems = mutableListOf<RemappedLocalItem>()
            val extraVersions = mutableListOf<LocalEpisodeVersion>()

            clusters.forEach { cluster ->
                val rawNumbers = cluster.groups
                    .flatMap { it.items }
                    .filter { isMainEpisodeKind(it.kind) && it.episode != null }
                    .mapNotNull { it.episode }
                val episodeMapping = if (episodeOffset != null && rawNumbers.isNotEmpty()) {
                    toSiteNumbers(rawNumbers, detail?.episodes, episodeOffset)
                } else {
                    emptyMap()
                }
                for (group in cluster.groups) {
                    for (item in group.items) {
                        if (!seenFileIds.add(item.fileId)) continue
                        val mappedEp = if (isMainEpisodeKind(item.kind) && item.episode != null) {
                            episodeMapping[item.episode] ?: item.episode
                        } else {
                            item.episode
                        }
                        if (isPlayableKind(item.kind)) {
                            playableItems.add(RemappedLocalItem(cluster, item, mappedEp))
                        } else {
                            extraVersions.add(toLocalVersion(cluster, item))
                        }
                    }
                }
            }

            val isSingleMovieAcrossClusters = clusters.isNotEmpty() && clusters.all { c ->
                val playable = c.groups.flatMap { it.items }.filter { isPlayableKind(it.kind) }
                playable.size <= 1 && playable.all { it.episode == null }
            }

            val groupedByLogicalKey = linkedMapOf<String, MutableList<RemappedLocalItem>>()
            for (entry in playableItems) {
                val key = when {
                    entry.mappedEpisode != null -> "ep:${entry.mappedEpisode}"
                    isSingleMovieAcrossClusters -> "single"
                    else -> "file:${entry.item.fileId}"
                }
                groupedByLogicalKey.getOrPut(key) { mutableListOf() }.add(entry)
            }

            val localEpNumbers = mutableSetOf<Int>()
            val rows = mutableListOf<DetailEpisodeRow>()

            for ((key, items) in groupedByLogicalKey) {
                val epNum = items.firstNotNullOfOrNull { it.mappedEpisode }
                if (epNum != null) localEpNumbers.add(epNum)

                val sortedVersions = items.sortedWith(
                    compareByDescending<RemappedLocalItem> {
                        val p = it.item.progress
                        p != null && p.positionSec > 0.0 && !p.completed
                    }
                        .thenByDescending { it.item.progress?.completed == true }
                        .thenByDescending { resolutionRank(it.item.resolution) }
                        .thenBy { it.item.fileName },
                ).map { toLocalVersion(it.cluster, it.item) }

                val primary = sortedVersions.first()
                val meta = epNum?.let { metaMap[it] }
                val title = meta?.title?.takeIf { it.isNotBlank() }
                    ?: epNum?.let { "第 $it 集" }
                    ?: primary.fileName
                val subtitle = buildList {
                    meta?.duration?.takeIf { it > 0 }?.let { add("${it} 分钟") }
                        ?: primary.durationSec.takeIf { it > 0.0 }?.let { add(Formatters.formatDurationSec(it)) }
                    if (sortedVersions.size > 1) {
                        add("${sortedVersions.size} 个本地版本")
                    } else if (primary.subtitle.isNotBlank()) {
                        add(primary.subtitle)
                    }
                }.joinToString(" · ").ifBlank { primary.fileName }

                rows.add(
                    DetailEpisodeRow(
                        key = key,
                        episode = epNum,
                        title = title,
                        subtitle = subtitle,
                        isMissing = false,
                        airDate = meta?.airDate ?: meta?.airedAt?.take(10),
                        durationMin = meta?.duration,
                        description = meta?.description,
                        primaryVersion = primary,
                        versions = sortedVersions,
                    ),
                )
            }

            // Fill missing catalog episodes (when detail is available)
            if (detail != null) {
                val catalogMetaList = if (metaMap.isNotEmpty()) {
                    metaMap.values.filter { episodeHasAired(it, detail, nowMs) }
                } else {
                    emptyList()
                }
                val hasDates = metaMap.values.any { !it.airedAt.isNullOrBlank() || !it.airDate.isNullOrBlank() }
                val candidateCatalogMeta = if (hasDates && catalogMetaList.isNotEmpty()) {
                    catalogMetaList
                } else {
                    val airedCount = computeAiredEpisodeCount(detail, metaMap.values.toList(), 0, nowMs)
                    val synthesized = (1..airedCount).map { ep ->
                        metaMap[ep] ?: EpisodeMetadata(episode = ep, title = "第 $ep 集")
                    }
                    synthesized.filter { episodeHasAired(it, detail, nowMs) }
                }

                for (meta in candidateCatalogMeta) {
                    if (meta.episode in localEpNumbers) continue
                    val airStr = meta.airDate?.takeIf { it.isNotBlank() }
                        ?: meta.airedAt?.take(10)?.takeIf { it.length == 10 }
                    val subtitle = if (airStr != null) "库里没有 · $airStr" else "库里没有"
                    rows.add(
                        DetailEpisodeRow(
                            key = "missing:${meta.episode}",
                            episode = meta.episode,
                            title = meta.title.takeIf { it.isNotBlank() } ?: "第 ${meta.episode} 集",
                            subtitle = subtitle,
                            isMissing = true,
                            airDate = airStr,
                            durationMin = meta.duration,
                            description = meta.description,
                            primaryVersion = null,
                            versions = emptyList(),
                        ),
                    )
                }
            }

            val sortedRows = rows.sortedWith(
                compareBy<DetailEpisodeRow> { it.episode ?: Int.MAX_VALUE }
                    .thenBy { it.isMissing }
                    .thenBy { it.title },
            )

            val localPlayableRows = sortedRows.filter { !it.isMissing && it.primaryVersion != null }
            val primaryRow = localPlayableRows.firstOrNull { !it.completed && it.positionSec > 1.0 }
                ?: localPlayableRows.firstOrNull { !it.completed }
                ?: localPlayableRows.firstOrNull()

            return EpisodeDisplayResult(
                episodes = sortedRows,
                extras = extraVersions.sortedBy { it.fileName },
                primaryEpisode = primaryRow,
            )
        }

        private fun toLocalVersion(cluster: WorkCluster, item: LibraryItem): LocalEpisodeVersion {
            val metaParts = buildList {
                item.resolution?.takeIf { it.isNotBlank() }?.let { add(it) }
                (item.group?.takeIf { it.isNotBlank() } ?: cluster.title.takeIf { it.isNotBlank() })?.let { add(it) }
                if (item.sizeBytes > 0L) add(Formatters.formatBytes(item.sizeBytes))
            }
            return LocalEpisodeVersion(
                fileId = item.fileId,
                fileName = item.fileName,
                clusterKey = cluster.clusterKey,
                clusterTitle = cluster.title,
                group = item.group,
                resolution = item.resolution,
                sizeBytes = item.sizeBytes,
                positionSec = item.progress?.positionSec ?: 0.0,
                durationSec = item.progress?.durationSec ?: 0.0,
                completed = item.progress?.completed == true,
                subtitle = metaParts.joinToString(" · ").ifBlank { item.fileName },
            )
        }

        private fun resolutionRank(resolution: String?): Int = when (resolution?.lowercase(Locale.US)) {
            "2160p", "4k" -> 4
            "1080p" -> 3
            "720p" -> 2
            "480p" -> 1
            else -> 0
        }

        // ---------- Online Source Candidates ----------

        fun candidateChineseScore(candidate: SourceCandidate): Int {
            val langs = candidate.metadata.subtitleLanguages
            if (langs.isNotEmpty()) {
                return if (langs.any { CHINESE_LANG_REGEX.containsMatchIn(it.trim()) }) 2 else 0
            }
            val texts = listOfNotNull(candidate.metadata.title, candidate.metadata.fansub)
            return if (texts.any { CHINESE_MARK_REGEX.containsMatchIn(it) }) 2 else 1
        }

        fun sortSourceCandidates(candidates: List<SourceCandidate>): List<SourceCandidate> {
            return candidates.sortedWith(
                compareBy<SourceCandidate> { it.tier }
                    .thenByDescending { candidateChineseScore(it) }
                    .thenBy { it.metadata.channelTier ?: 99 }
                    .thenByDescending { it.matchConfidence }
                    .thenBy { it.transport.type.equals("torrent", ignoreCase = true) }
                    .thenByDescending {
                        RESOLUTION_REGEX.find(it.metadata.resolution.orEmpty())?.value?.toIntOrNull() ?: 0
                    }
                    .thenByDescending { it.metadata.seeders ?: -1 },
            )
        }

        private fun friendlySourceError(category: String, fallback: String): String = when (category) {
            "source_disabled" -> "来源已停用"
            "interactive_required" -> "来源需要人工验证"
            "search_timeout" -> "搜索来源超时"
            "search_failed" -> "搜索来源失败"
            "no_subject_match" -> "没有找到可靠的作品匹配"
            "episode_not_found" -> "来源中没有这一集"
            "episode_ambiguous" -> "来源中的集号无法确定"
            "resolve_timeout" -> "解析播放地址超时"
            "resolve_failed" -> "解析播放地址失败"
            "browser_blocked" -> "浏览器解析被站点阻止"
            "unsafe_redirect" -> "跳转越过了来源的安全边界"
            "invalid_candidate" -> "来源返回的候选格式无效"
            "cancelled" -> "查找已取消"
            else -> fallback.ifBlank { "未知错误" }
        }

        private fun resolveCandidateTorrentLocator(
            transport: com.nagare.app.data.SourceCandidateTransport,
        ): Pair<String?, String?> {
            val magnet = transport.magnet?.trim()?.takeIf { it.isNotEmpty() }
                ?: transport.infoHash?.trim()?.takeIf { it.isNotEmpty() }?.let { hash ->
                    buildMagnetUri(hash, transport.trackers.orEmpty())
                }
            if (magnet != null) return magnet to null
            val torrentUrl = transport.torrentUrl?.trim()?.takeIf { it.isNotEmpty() }
            return null to torrentUrl
        }

        private fun buildMagnetUri(infoHash: String, trackers: List<String>): String = buildString {
            append("magnet:?xt=urn:btih:").append(infoHash.trim())
            for (tr in trackers) {
                val clean = tr.trim()
                if (clean.isNotEmpty()) {
                    append("&tr=").append(URLEncoder.encode(clean, "UTF-8"))
                }
            }
        }

        // ---------- Magnet Deduplication, Parsing & Filtering ----------

        private fun sourceIdOf(source: String): String = source.removePrefix("plugin:")

        private fun sourceScoreOf(source: String): Int = SOURCE_SCORE[sourceIdOf(source)] ?: 0

        fun releaseHash(item: MagnetSearchItem): String? {
            item.infohash?.trim()?.takeIf { it.isNotEmpty() }?.let { return it.lowercase(Locale.US) }
            return BTIH_REGEX.find(item.magnet)?.groupValues?.getOrNull(1)?.lowercase(Locale.US)
        }

        fun releaseKey(item: MagnetSearchItem): String =
            releaseHash(item)
                ?: (item.torrentUrl?.takeIf { it.isNotBlank() } ?: item.magnet.takeIf { it.isNotBlank() } ?: item.title)
                    .lowercase(Locale.US)

        private fun betterMagnetRelease(candidate: MagnetSearchItem, incumbent: MagnetSearchItem): Boolean {
            val a = candidate.seeders
            val b = incumbent.seeders
            if (a != null && b != null && a != b) return a > b
            if ((a != null) != (b != null)) return a != null
            val aHasHash = releaseHash(candidate) != null
            val bHasHash = releaseHash(incumbent) != null
            if (aHasHash != bHasHash) return aHasHash
            return sourceScoreOf(candidate.source) > sourceScoreOf(incumbent.source)
        }

        private fun mergeMagnetRelease(winner: MagnetSearchItem, loser: MagnetSearchItem): MagnetSearchItem {
            return winner.copy(
                fansub = winner.fansub?.takeIf { it.isNotBlank() }
                    ?: loser.fansub?.takeIf { it.isNotBlank() }
                    ?: winner.fansub
                    ?: loser.fansub,
                group = winner.group?.takeIf { it.isNotBlank() }
                    ?: loser.group?.takeIf { it.isNotBlank() },
                fileIndex = winner.fileIndex ?: loser.fileIndex,
                torrentUrl = winner.torrentUrl?.takeIf { it.isNotBlank() }
                    ?: loser.torrentUrl?.takeIf { it.isNotBlank() },
            )
        }

        fun dedupeMagnetItems(items: List<MagnetSearchItem>): List<MagnetSearchItem> {
            val byKey = mutableMapOf<String, Int>()
            val byTitle = mutableMapOf<String, Int>()
            val deduped = mutableListOf<MagnetSearchItem>()

            for (item in items) {
                val hash = releaseHash(item)
                val key = releaseKey(item)
                val titleKey = item.title.trim().replace(Regex("\\s+"), " ").lowercase(Locale.US)

                var index = byKey[key]
                if (index == null && titleKey.isNotEmpty()) {
                    val candidateIndex = byTitle[titleKey]
                    if (candidateIndex != null) {
                        val existingHash = releaseHash(deduped[candidateIndex])
                        if (hash == null || existingHash == null) {
                            index = candidateIndex
                        }
                    }
                }

                if (index == null) {
                    val nextIndex = deduped.size
                    byKey[key] = nextIndex
                    if (titleKey.isNotEmpty() && !byTitle.containsKey(titleKey)) {
                        byTitle[titleKey] = nextIndex
                    }
                    deduped.add(item)
                } else {
                    val existing = deduped[index]
                    val winner = if (betterMagnetRelease(item, existing)) item else existing
                    val loser = if (winner === item) existing else item
                    val merged = mergeMagnetRelease(winner, loser)
                    deduped[index] = merged
                    byKey[key] = index
                    byKey[releaseKey(merged)] = index
                }
            }
            return deduped
        }

        fun parseSubtitleScript(title: String): SubtitleScript? {
            if (BOTH_SCRIPTS_REGEX.containsMatchIn(title)) return SubtitleScript.BOTH
            val simp = SIMP_CHINESE_TEXT_REGEX.containsMatchIn(title) || hasScriptTag(title, SIMP_TAG_REGEX)
            val trad = TRAD_CHINESE_TEXT_REGEX.containsMatchIn(title) || hasScriptTag(title, TRAD_TAG_REGEX)
            return when {
                simp && trad -> SubtitleScript.BOTH
                simp -> SubtitleScript.SIMP
                trad -> SubtitleScript.TRAD
                else -> null
            }
        }

        private fun hasScriptTag(title: String, regex: Regex): Boolean {
            for (m in regex.findAll(title)) {
                val before = title.substring(0, m.range.first + m.groupValues[1].length)
                if (m.groupValues[2].equals("GB", ignoreCase = true) && SIZE_BEFORE_GB_REGEX.containsMatchIn(before)) {
                    continue
                }
                return true
            }
            return false
        }

        fun parseSubtitleTag(title: String): String? {
            val script = parseSubtitleScript(title) ?: return null
            val scriptLabel = when (script) {
                SubtitleScript.SIMP -> "简体"
                SubtitleScript.TRAD -> "繁体"
                SubtitleScript.BOTH -> "简繁"
            }
            val embedLabel = when {
                title.contains("内封") || title.contains("內封") -> "内封"
                title.contains("内嵌") || title.contains("內嵌") -> "内嵌"
                else -> ""
            }
            return "$scriptLabel$embedLabel"
        }

        fun parseResolutionTag(title: String): String? = when {
            Regex("2160[pP]|\\b4K\\b|3840\\s*[x×]\\s*2160", RegexOption.IGNORE_CASE).containsMatchIn(title) -> "2160P"
            Regex("1080[pPiI]|1920\\s*[x×]\\s*1080").containsMatchIn(title) -> "1080P"
            Regex("720[pP]|1280\\s*[x×]\\s*720", RegexOption.IGNORE_CASE).containsMatchIn(title) -> "720P"
            else -> null
        }

        private fun cleanFansub(raw: String?): String =
            raw.orEmpty().replace(ZERO_WIDTH_REGEX, "").trim()

        private fun stripLeadingGroup(rawTitle: String, fansub: String): String {
            if (fansub.isEmpty()) return rawTitle
            val m = LEADING_BRACKET_REGEX.find(rawTitle) ?: return rawTitle
            if (cleanFansub(m.groupValues[1]) != fansub) return rawTitle
            return rawTitle.substring(m.range.last + 1).trim().ifEmpty { rawTitle }
        }

        fun computeEpisodeBadge(
            item: MagnetSearchItem,
            seasonEpisodes: Int?,
            episodeOffset: EpisodeOffsetResponse?,
        ): String? {
            if (item.kind == "batch" || (item.episode == null && BATCH_WORD_REGEX.containsMatchIn(item.title))) {
                return "合集"
            }
            val ep = item.episode?.takeIf { it in 1..9999 } ?: return null
            val shift = if (episodeOffset?.known == true && episodeOffset.offset > 0) episodeOffset.offset else 0
            if (seasonEpisodes != null && seasonEpisodes > 0) {
                if (ep <= seasonEpisodes) return "第 $ep 集"
                val local = ep - shift
                return if (shift > 0 && local in 1..seasonEpisodes) "第 $local 集" else null
            }
            return if (shift > 0 && ep > shift) null else "第 $ep 集"
        }

        fun matchesSubtitleFilter(script: SubtitleScript?, filter: MagnetSubtitleFilter): Boolean = when (filter) {
            MagnetSubtitleFilter.ALL -> true
            MagnetSubtitleFilter.SIMP -> script == SubtitleScript.SIMP || script == SubtitleScript.BOTH
            MagnetSubtitleFilter.TRAD -> script == SubtitleScript.TRAD || script == SubtitleScript.BOTH
        }

        fun filterMagnetRows(
            rows: List<MagnetRowItem>,
            subtitleFilter: MagnetSubtitleFilter,
            selectedFansub: String?,
        ): List<MagnetRowItem> = rows.filter { row ->
            matchesSubtitleFilter(row.script, subtitleFilter) &&
                (selectedFansub == null || row.fansub == selectedFansub)
        }

        fun buildFansubOptions(
            rows: List<MagnetRowItem>,
            subtitleFilter: MagnetSubtitleFilter,
            selectedFansub: String?,
        ): List<Pair<String?, Int>> {
            val counts = linkedMapOf<String, Int>()
            var total = 0
            for (row in rows) {
                if (!matchesSubtitleFilter(row.script, subtitleFilter)) continue
                total += 1
                counts[row.fansub] = (counts[row.fansub] ?: 0) + 1
            }
            val sortedGroups = counts.entries
                .sortedByDescending { it.value }
                .map { it.key to it.value }
            val result = mutableListOf<Pair<String?, Int>>(null to total)
            result.addAll(sortedGroups)
            if (selectedFansub != null && !counts.containsKey(selectedFansub)) {
                result.add(selectedFansub to 0)
            }
            return result
        }

        fun fansubDisplayName(key: String?): String = when {
            key == null -> "全部字幕组"
            key.isEmpty() -> UNGROUPED_LABEL
            else -> key
        }

        private fun rebuildMagnetView(
            sheet: MagnetSheetUiState,
            seasonEpisodes: Int?,
            episodeOffset: EpisodeOffsetResponse?,
        ): MagnetSheetUiState {
            val deduped = dedupeMagnetItems(sheet.rawLocalItems + sheet.rawPluginItems)
                .sortedWith(
                    compareByDescending<MagnetSearchItem> { it.seeders ?: -1 }
                        .thenByDescending { it.date.orEmpty() }
                        .thenByDescending { sourceScoreOf(it.source) },
                )

            val seenKeys = mutableMapOf<String, Int>()
            val allRows = deduped.map { item ->
                val baseKey = releaseKey(item)
                val count = seenKeys[baseKey] ?: 0
                seenKeys[baseKey] = count + 1
                val uniqueKey = if (count == 0) baseKey else "$baseKey#$count"

                val fansub = cleanFansub(item.group).ifEmpty { cleanFansub(item.fansub) }
                val sourceId = sourceIdOf(item.source)
                val sourceLabel = SOURCE_LABELS[sourceId]
                    ?: sheet.sourceLabels[item.source]
                    ?: sheet.sourceLabels[sourceId]
                    ?: item.provider?.takeIf { it.isNotBlank() }
                    ?: sourceId

                MagnetRowItem(
                    key = uniqueKey,
                    item = item,
                    fansub = fansub,
                    displayTitle = stripLeadingGroup(item.title, fansub),
                    episodeBadge = computeEpisodeBadge(item, seasonEpisodes, episodeOffset),
                    resolution = item.resolution?.takeIf { it.isNotBlank() } ?: parseResolutionTag(item.title),
                    subtitleTag = parseSubtitleTag(item.title),
                    script = parseSubtitleScript(item.title),
                    sizeText = item.size.trim(),
                    dateText = item.date?.trim()?.take(10).orEmpty(),
                    sourceLabel = sourceLabel,
                )
            }

            val fansubOptions = buildFansubOptions(allRows, sheet.subtitleFilter, sheet.selectedFansub)
            val filtered = filterMagnetRows(allRows, sheet.subtitleFilter, sheet.selectedFansub)
            return sheet.copy(
                allRows = allRows,
                filteredRows = filtered,
                fansubOptions = fansubOptions,
            )
        }
    }
}
