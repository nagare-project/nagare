package com.nagare.app.ui.search

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.MagnetSearchItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.NagareApiException
import com.nagare.app.data.SourceInfo
import com.nagare.app.data.SourceOutcome
import com.nagare.app.data.TorrentFile
import com.nagare.app.data.TorrentPlayRequest
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.OffsetDateTime
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import java.util.Locale
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class SearchMode(val key: String, val label: String) {
    CATALOG("catalog", "作品目录"),
    MAGNET("magnet", "磁力资源");

    companion object {
        fun fromKey(raw: String?): SearchMode =
            if (raw.equals("magnet", ignoreCase = true)) MAGNET else CATALOG
    }
}

enum class MagnetSortOrder(val label: String) {
    DEFAULT("默认排序"),
    TIME("按时间"),
    NAME("按名称"),
}

data class MagnetFilterState(
    val onlySimplifiedChinese: Boolean = false,
    val only1080p: Boolean = false,
    val sortOrder: MagnetSortOrder = MagnetSortOrder.DEFAULT,
)

data class TorrentSelectionState(
    val item: MagnetSearchItem,
    val files: List<TorrentFile>,
)

data class SearchSnackbarEvent(
    val id: Long,
    val message: String,
    val actionLabel: String? = null,
    val openTorrentsOnAction: Boolean = false,
)

data class SearchUiState(
    val query: String = "",
    val mode: SearchMode = SearchMode.CATALOG,

    // Catalog search
    val searchingCatalog: Boolean = false,
    val catalogResults: List<AnimeDetailResponse> = emptyList(),
    val catalogError: String? = null,
    val lastCatalogQuery: String = "",

    // Magnet search & sources
    val loadingSources: Boolean = false,
    val sources: List<SourceInfo> = emptyList(),
    val sourcesError: String? = null,
    val togglingSourceId: String? = null,
    val searchingMagnets: Boolean = false,
    val rawMagnetItems: List<MagnetSearchItem> = emptyList(),
    val filteredMagnetItems: List<MagnetSearchItem> = emptyList(),
    val sourceOutcomes: List<SourceOutcome> = emptyList(),
    val magnetError: String? = null,
    val lastMagnetQuery: String = "",
    val magnetFilter: MagnetFilterState = MagnetFilterState(),

    // Torrent & Download actions
    val torrentEngineUnavailable: Boolean = false,
    val startingMagnet: String? = null,
    val pendingSelection: TorrentSelectionState? = null,
    val downloadingMagnets: Set<String> = emptySet(),
    val downloadedMagnets: Set<String> = emptySet(),
    val snackbarEvent: SearchSnackbarEvent? = null,
)

class SearchViewModel(
    private val apiClient: NagareApiClient,
    initialQuery: String = "",
    initialMode: String = "catalog",
    private val debounceMs: Long = DEFAULT_DEBOUNCE_MS,
) : ViewModel() {

    private val initialParsedMode = SearchMode.fromKey(initialMode)
    private val _uiState = MutableStateFlow(
        SearchUiState(
            query = initialQuery,
            mode = initialParsedMode,
        ),
    )
    val uiState: StateFlow<SearchUiState> = _uiState.asStateFlow()

    private var catalogSearchJob: Job? = null
    private var magnetSearchJob: Job? = null
    private var magnetPlayJob: Job? = null
    private var nextSnackbarId = 1L

    init {
        val trimmed = initialQuery.trim()
        if (initialParsedMode == SearchMode.MAGNET) {
            loadSources()
            checkTorrentEngineAvailability()
            if (trimmed.isNotEmpty()) {
                runMagnetSearch(trimmed)
            }
        } else if (trimmed.isNotEmpty()) {
            runCatalogSearch(trimmed)
        }
    }

    fun onQueryChange(newQuery: String) {
        _uiState.update {
            it.copy(
                query = newQuery,
                catalogError = null,
                magnetError = null,
            )
        }
        val trimmed = newQuery.trim()
        if (_uiState.value.mode == SearchMode.CATALOG) {
            catalogSearchJob?.cancel()
            if (trimmed.isEmpty()) {
                _uiState.update {
                    it.copy(
                        searchingCatalog = false,
                        catalogResults = emptyList(),
                        catalogError = null,
                        lastCatalogQuery = "",
                    )
                }
                return
            }
            catalogSearchJob = viewModelScope.launch {
                delay(debounceMs)
                executeCatalogSearch(trimmed)
            }
        } else if (trimmed.isEmpty()) {
            magnetSearchJob?.cancel()
            _uiState.update {
                it.copy(
                    searchingMagnets = false,
                    rawMagnetItems = emptyList(),
                    filteredMagnetItems = emptyList(),
                    sourceOutcomes = emptyList(),
                    magnetError = null,
                    lastMagnetQuery = "",
                )
            }
        }
    }

    fun clearQuery() {
        catalogSearchJob?.cancel()
        magnetSearchJob?.cancel()
        _uiState.update {
            it.copy(
                query = "",
                searchingCatalog = false,
                catalogResults = emptyList(),
                catalogError = null,
                lastCatalogQuery = "",
                searchingMagnets = false,
                rawMagnetItems = emptyList(),
                filteredMagnetItems = emptyList(),
                sourceOutcomes = emptyList(),
                magnetError = null,
                lastMagnetQuery = "",
            )
        }
    }

    fun submitSearch() {
        val trimmed = _uiState.value.query.trim()
        if (trimmed.isEmpty()) return
        when (_uiState.value.mode) {
            SearchMode.CATALOG -> {
                catalogSearchJob?.cancel()
                runCatalogSearch(trimmed)
            }
            SearchMode.MAGNET -> {
                runMagnetSearch(trimmed)
            }
        }
    }

    fun switchMode(nextMode: SearchMode) {
        if (_uiState.value.mode == nextMode) return
        catalogSearchJob?.cancel()
        _uiState.update { it.copy(mode = nextMode) }

        val trimmed = _uiState.value.query.trim()
        when (nextMode) {
            SearchMode.CATALOG -> {
                if (trimmed.isNotEmpty() &&
                    (_uiState.value.lastCatalogQuery != trimmed || _uiState.value.catalogError != null)
                ) {
                    runCatalogSearch(trimmed)
                }
            }
            SearchMode.MAGNET -> {
                if (_uiState.value.sources.isEmpty() && !_uiState.value.loadingSources) {
                    loadSources()
                }
                checkTorrentEngineAvailability()
                if (trimmed.isNotEmpty() &&
                    (_uiState.value.lastMagnetQuery != trimmed || _uiState.value.magnetError != null)
                ) {
                    runMagnetSearch(trimmed)
                }
            }
        }
    }

    fun retryActiveSearch() {
        val trimmed = _uiState.value.query.trim()
        if (trimmed.isEmpty()) return
        when (_uiState.value.mode) {
            SearchMode.CATALOG -> runCatalogSearch(trimmed)
            SearchMode.MAGNET -> runMagnetSearch(trimmed)
        }
    }

    fun loadSources() {
        viewModelScope.launch {
            _uiState.update { it.copy(loadingSources = true, sourcesError = null) }
            try {
                val response = apiClient.getSources()
                _uiState.update {
                    it.copy(
                        loadingSources = false,
                        sources = response.sources,
                        sourcesError = null,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loadingSources = false,
                        sourcesError = err.message ?: "读取磁力来源失败",
                    )
                }
            }
        }
    }

    fun toggleSource(sourceId: String) {
        if (_uiState.value.togglingSourceId != null) return
        val target = _uiState.value.sources.firstOrNull { it.id == sourceId } ?: return
        val nextEnabled = !target.enabled

        viewModelScope.launch {
            _uiState.update { it.copy(togglingSourceId = sourceId) }
            try {
                apiClient.setSourceEnabled(sourceId, nextEnabled)
                _uiState.update { state ->
                    state.copy(
                        togglingSourceId = null,
                        sources = toggleSourceInList(state.sources, sourceId, nextEnabled),
                    )
                }
                val trimmed = _uiState.value.query.trim()
                if (trimmed.isNotEmpty()) {
                    runMagnetSearch(trimmed)
                }
            } catch (err: Exception) {
                _uiState.update { it.copy(togglingSourceId = null) }
                emitSnackbar(err.message ?: "切换来源状态失败")
            }
        }
    }

    fun toggleSimplifiedChineseFilter() {
        updateFilter { it.copy(onlySimplifiedChinese = !it.onlySimplifiedChinese) }
    }

    fun toggle1080pFilter() {
        updateFilter { it.copy(only1080p = !it.only1080p) }
    }

    fun selectSortOrder(sortOrder: MagnetSortOrder) {
        updateFilter { current ->
            val next = if (current.sortOrder == sortOrder) MagnetSortOrder.DEFAULT else sortOrder
            current.copy(sortOrder = next)
        }
    }

    fun playMagnet(
        item: MagnetSearchItem,
        onPlayFile: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        if (_uiState.value.startingMagnet != null) return
        magnetPlayJob?.cancel()
        magnetPlayJob = viewModelScope.launch {
            _uiState.update { it.copy(startingMagnet = item.magnet) }
            try {
                val res = apiClient.startTorrentPlay(
                    TorrentPlayRequest(
                        magnet = item.magnet,
                        torrentUrl = item.torrentUrl,
                        title = item.title,
                        episodeHint = item.episode,
                        fileIndex = item.fileIndex,
                    ),
                )
                if (res.needSelection) {
                    _uiState.update {
                        it.copy(
                            startingMagnet = null,
                            pendingSelection = TorrentSelectionState(item = item, files = res.files),
                        )
                    }
                } else {
                    val fileId = res.fileId
                    _uiState.update { it.copy(startingMagnet = null) }
                    if (!fileId.isNullOrBlank()) {
                        onPlayFile(fileId, res.title ?: item.title, item.episode ?: 0, 0.0)
                    } else {
                        emitSnackbar("未找到可播放的视频文件")
                    }
                }
            } catch (err: kotlinx.coroutines.CancellationException) {
                throw err
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update {
                    it.copy(
                        startingMagnet = null,
                        torrentEngineUnavailable = it.torrentEngineUnavailable || unavailable,
                    )
                }
                emitSnackbar(
                    if (unavailable) "磁力引擎不可用（503），可先复制磁力链接"
                    else err.message ?: "边下边播启动失败",
                )
            }
        }
    }

    fun cancelMagnetPlay() {
        magnetPlayJob?.cancel()
        magnetPlayJob = null
        _uiState.update { it.copy(startingMagnet = null) }
        viewModelScope.launch {
            runCatching { apiClient.stopTorrent() }
        }
        emitSnackbar("已取消边下边播")
    }

    fun selectTorrentFile(
        file: TorrentFile,
        onPlayFile: (fileId: String, title: String, episode: Int, startPosSec: Double) -> Unit,
    ) {
        val selection = _uiState.value.pendingSelection ?: return
        if (_uiState.value.startingMagnet != null) return
        val item = selection.item

        viewModelScope.launch {
            _uiState.update { it.copy(startingMagnet = item.magnet) }
            try {
                val res = apiClient.startTorrentPlay(
                    TorrentPlayRequest(
                        magnet = item.magnet,
                        torrentUrl = item.torrentUrl,
                        title = item.title,
                        episodeHint = file.episode ?: item.episode,
                        fileIndex = file.index,
                    ),
                )
                val fileId = res.fileId
                _uiState.update {
                    it.copy(
                        startingMagnet = null,
                        pendingSelection = null,
                    )
                }
                if (!fileId.isNullOrBlank()) {
                    onPlayFile(fileId, res.title ?: item.title, file.episode ?: (item.episode ?: 0), 0.0)
                } else {
                    emitSnackbar("未找到可播放的视频文件")
                }
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update {
                    it.copy(
                        startingMagnet = null,
                        torrentEngineUnavailable = it.torrentEngineUnavailable || unavailable,
                    )
                }
                emitSnackbar(
                    if (unavailable) "磁力引擎不可用（503），可先复制磁力链接"
                    else err.message ?: "起播所选文件失败",
                )
            }
        }
    }

    fun cancelTorrentSelection() {
        magnetPlayJob?.cancel()
        magnetPlayJob = null
        _uiState.update { it.copy(pendingSelection = null, startingMagnet = null) }
        viewModelScope.launch {
            runCatching { apiClient.stopTorrent() }
        }
    }

    fun downloadMagnet(item: MagnetSearchItem) {
        val state = _uiState.value
        if (item.magnet in state.downloadingMagnets || item.magnet in state.downloadedMagnets) return

        viewModelScope.launch {
            _uiState.update { it.copy(downloadingMagnets = it.downloadingMagnets + item.magnet) }
            try {
                apiClient.addDownload(
                    magnet = item.magnet,
                    torrentUrl = item.torrentUrl,
                    title = item.title,
                )
                _uiState.update {
                    it.copy(
                        downloadingMagnets = it.downloadingMagnets - item.magnet,
                        downloadedMagnets = it.downloadedMagnets + item.magnet,
                    )
                }
                emitSnackbar(
                    message = "已加入下载：${item.title}",
                    actionLabel = "查看下载",
                    openTorrentsOnAction = true,
                )
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update {
                    it.copy(
                        downloadingMagnets = it.downloadingMagnets - item.magnet,
                        torrentEngineUnavailable = it.torrentEngineUnavailable || unavailable,
                    )
                }
                emitSnackbar(
                    if (unavailable) "磁力引擎不可用（503），无法加入下载"
                    else err.message ?: "加入下载失败",
                )
            }
        }
    }

    fun notifyCopiedMagnet() {
        emitSnackbar("已复制磁力链接")
    }

    fun clearSnackbar() {
        _uiState.update { it.copy(snackbarEvent = null) }
    }

    private fun updateFilter(transform: (MagnetFilterState) -> MagnetFilterState) {
        _uiState.update { state ->
            val nextFilter = transform(state.magnetFilter)
            state.copy(
                magnetFilter = nextFilter,
                filteredMagnetItems = filterAndSortMagnets(state.rawMagnetItems, nextFilter),
            )
        }
    }

    private fun runCatalogSearch(trimmedQuery: String) {
        catalogSearchJob?.cancel()
        catalogSearchJob = viewModelScope.launch {
            executeCatalogSearch(trimmedQuery)
        }
    }

    private suspend fun executeCatalogSearch(trimmedQuery: String) {
        _uiState.update { it.copy(searchingCatalog = true, catalogError = null) }
        try {
            val res = apiClient.searchCatalog(trimmedQuery)
            _uiState.update {
                it.copy(
                    searchingCatalog = false,
                    catalogResults = res.items,
                    catalogError = null,
                    lastCatalogQuery = trimmedQuery,
                )
            }
        } catch (err: Exception) {
            _uiState.update {
                it.copy(
                    searchingCatalog = false,
                    catalogError = err.message ?: "搜索作品失败",
                    lastCatalogQuery = trimmedQuery,
                )
            }
        }
    }

    private fun runMagnetSearch(trimmedQuery: String) {
        magnetSearchJob?.cancel()
        magnetSearchJob = viewModelScope.launch {
            _uiState.update { it.copy(searchingMagnets = true, magnetError = null) }
            try {
                val res = apiClient.searchMagnets(trimmedQuery)
                _uiState.update { state ->
                    state.copy(
                        searchingMagnets = false,
                        rawMagnetItems = res.items,
                        filteredMagnetItems = filterAndSortMagnets(res.items, state.magnetFilter),
                        sourceOutcomes = res.sources,
                        magnetError = null,
                        lastMagnetQuery = trimmedQuery,
                    )
                }
            } catch (err: Exception) {
                val unavailable = err is NagareApiException && err.statusCode == HTTP_SERVICE_UNAVAILABLE
                _uiState.update {
                    it.copy(
                        searchingMagnets = false,
                        magnetError = err.message ?: "搜索磁力失败",
                        lastMagnetQuery = trimmedQuery,
                        torrentEngineUnavailable = it.torrentEngineUnavailable || unavailable,
                    )
                }
            }
        }
    }

    private fun checkTorrentEngineAvailability() {
        viewModelScope.launch {
            try {
                apiClient.getTorrentStatus()
                _uiState.update { it.copy(torrentEngineUnavailable = false) }
            } catch (err: NagareApiException) {
                if (err.statusCode == HTTP_SERVICE_UNAVAILABLE) {
                    _uiState.update { it.copy(torrentEngineUnavailable = true) }
                }
            } catch (_: Exception) {
                // Ignore transient network errors for engine probe
            }
        }
    }

    private fun emitSnackbar(
        message: String,
        actionLabel: String? = null,
        openTorrentsOnAction: Boolean = false,
    ) {
        val id = nextSnackbarId++
        _uiState.update {
            it.copy(
                snackbarEvent = SearchSnackbarEvent(
                    id = id,
                    message = message,
                    actionLabel = actionLabel,
                    openTorrentsOnAction = openTorrentsOnAction,
                ),
            )
        }
    }

    companion object {
        const val DEFAULT_DEBOUNCE_MS = 300L
        private const val HTTP_SERVICE_UNAVAILABLE = 503

        private val SIMPLIFIED_CN_MARKERS = listOf("简中", "简体", "简日", "简繁")
        private val SIMPLIFIED_CN_ASCII_REGEX = Regex(
            pattern = """(?:^|[^A-Za-z0-9])(CHS|GB|SC|JPSC|CHS_JP|GB_BIG5)(?:$|[^A-Za-z0-9])""",
            option = RegexOption.IGNORE_CASE,
        )
        private val DATE_FORMATTERS = listOf(
            DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss", Locale.US),
            DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm", Locale.US),
            DateTimeFormatter.ofPattern("yyyy/MM/dd HH:mm:ss", Locale.US),
            DateTimeFormatter.ofPattern("yyyy/MM/dd HH:mm", Locale.US),
        )
        private val LOCAL_DATE_FORMATTERS = listOf(
            DateTimeFormatter.ISO_LOCAL_DATE,
            DateTimeFormatter.ofPattern("yyyy/MM/dd", Locale.US),
        )

        fun factory(
            apiClient: NagareApiClient,
            initialQuery: String = "",
            initialMode: String = "catalog",
        ): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    SearchViewModel(
                        apiClient = apiClient,
                        initialQuery = initialQuery,
                        initialMode = initialMode,
                    ) as T
            }

        fun toggleSourceInList(
            sources: List<SourceInfo>,
            id: String,
            enabled: Boolean,
        ): List<SourceInfo> = sources.map { source ->
            if (source.id == id) source.copy(enabled = enabled) else source
        }

        fun isSimplifiedChineseRelease(item: MagnetSearchItem): Boolean {
            val haystack = listOfNotNull(item.title, item.fansub, item.group).joinToString(" ")
            if (SIMPLIFIED_CN_MARKERS.any { haystack.contains(it) }) return true
            return SIMPLIFIED_CN_ASCII_REGEX.containsMatchIn(haystack)
        }

        fun is1080pRelease(item: MagnetSearchItem): Boolean =
            item.resolution?.contains("1080", ignoreCase = true) == true ||
                item.title.contains("1080", ignoreCase = true)

        fun parseMagnetDateMillis(raw: String?): Long? {
            val trimmed = raw?.trim().orEmpty()
            if (trimmed.isEmpty()) return null

            trimmed.toLongOrNull()?.let { num ->
                return if (num < 10_000_000_000L) num * 1000L else num
            }

            runCatching { return Instant.parse(trimmed).toEpochMilli() }
            runCatching { return OffsetDateTime.parse(trimmed).toInstant().toEpochMilli() }

            for (fmt in DATE_FORMATTERS) {
                runCatching {
                    return LocalDateTime.parse(trimmed, fmt).toInstant(ZoneOffset.UTC).toEpochMilli()
                }
            }
            for (fmt in LOCAL_DATE_FORMATTERS) {
                runCatching {
                    return LocalDate.parse(trimmed, fmt).atStartOfDay(ZoneOffset.UTC).toInstant().toEpochMilli()
                }
            }
            return null
        }

        fun filterAndSortMagnets(
            items: List<MagnetSearchItem>,
            filter: MagnetFilterState,
        ): List<MagnetSearchItem> {
            val filtered = items.filter { item ->
                (!filter.onlySimplifiedChinese || isSimplifiedChineseRelease(item)) &&
                    (!filter.only1080p || is1080pRelease(item))
            }
            return when (filter.sortOrder) {
                MagnetSortOrder.DEFAULT -> filtered
                MagnetSortOrder.TIME -> filtered.sortedWith(
                    compareByDescending<MagnetSearchItem> { parseMagnetDateMillis(it.date) ?: Long.MIN_VALUE },
                )
                MagnetSortOrder.NAME -> filtered.sortedBy { it.title.lowercase(Locale.ROOT) }
            }
        }
    }
}
