package com.nagare.app.ui.schedule

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.ScheduleAiringItem
import com.nagare.app.data.TopYearCount
import com.nagare.app.ui.components.Formatters
import java.text.Collator
import java.time.DayOfWeek
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import kotlin.math.max
import kotlin.math.roundToInt
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class BrowseMode(val label: String) {
    SCHEDULE("放送表"),
    SEASONAL("季度"),
    TOP("排行"),
}

enum class SeasonalViewMode {
    GRID,
    LIST,
}

enum class TopViewMode {
    LIST,
    GRID,
}

enum class SeasonalSortKey(val label: String) {
    SCORE("按评分"),
    TITLE("按标题"),
    FORMAT("按格式"),
}

/**
 * 7 hue families aligned 1:1 with `frontend/src/lib/home/hueFamilies.ts`.
 * Ranges are half-open `[lo, hi)`, with RED wrapping across 0°.
 */
enum class HueFamily(
    val key: String,
    val lo: Double,
    val hi: Double,
    val representativeHue: Double,
    val label: String,
) {
    RED("red", 345.0, 35.0, 20.0, "红调"),
    ORANGE("orange", 35.0, 75.0, 55.0, "橙调"),
    YELLOW("yellow", 75.0, 115.0, 95.0, "黄调"),
    GREEN("green", 115.0, 165.0, 145.0, "绿调"),
    CYAN("cyan", 165.0, 215.0, 195.0, "青调"),
    BLUE("blue", 215.0, 275.0, 245.0, "蓝调"),
    PURPLE("purple", 275.0, 345.0, 305.0, "紫调");

    fun containsHue(normalizedHue: Double): Boolean =
        if (lo > hi) {
            normalizedHue >= lo || normalizedHue < hi
        } else {
            normalizedHue >= lo && normalizedHue < hi
        }

    companion object {
        fun fromKey(key: String?): HueFamily? {
            if (key.isNullOrBlank()) return null
            val normalized = key.trim().lowercase(Locale.US)
            return entries.firstOrNull {
                it.key == normalized || it.label == key.trim() || it.label.removeSuffix("调") == key.trim()
            }
        }

        fun ofHue(hue: Double?): HueFamily? {
            if (hue == null || !hue.isFinite()) return null
            val normalized = ((hue % 360.0) + 360.0) % 360.0
            return entries.firstOrNull { it.containsHue(normalized) }
        }
    }
}

data class HueFacetOption(
    val family: HueFamily,
    val count: Int,
)

/**
 * Shared catalog constants & mappings aligned with `SeasonalPage.tsx`, `TopPage.tsx`,
 * `genres.ts`, `season.ts`, `media-format.ts`, and `BrowseCards.tsx`.
 */
object SeasonalCatalogConstants {
    const val MIN_SEASONAL_YEAR = 1990
    const val RECENT_TOP_YEAR_COUNT = 10

    val SEASONS: List<Pair<String, String>> = listOf(
        "WINTER" to "冬",
        "SPRING" to "春",
        "SUMMER" to "夏",
        "FALL" to "秋",
    )

    val FORMATS: List<Pair<String, String>> = listOf(
        "TV" to "TV",
        "TV_SHORT" to "短篇动画",
        "MOVIE" to "剧场版",
        "OVA" to "OVA",
        "ONA" to "网络动画",
        "SPECIAL" to "特别篇",
    )

    val TOP_FORMATS: List<Pair<String, String>> = listOf(
        "TV" to "TV",
        "MOVIE" to "剧场版",
        "OVA" to "OVA",
        "ONA" to "网络动画",
        "SPECIAL" to "特别篇",
    )

    val STATUSES: List<Pair<String, String>> = listOf(
        "RELEASING" to "连载中",
        "FINISHED" to "已完结",
        "NOT_YET_RELEASED" to "尚未播出",
    )

    val SOURCES: List<Pair<String, String>> = listOf(
        "ORIGINAL" to "原创",
        "MANGA" to "漫画改编",
        "LIGHT_NOVEL" to "轻小说",
        "VIDEO_GAME" to "游戏改编",
        "OTHER" to "其他",
    )

    val WEEKDAYS: List<Pair<DayOfWeek, String>> = listOf(
        DayOfWeek.MONDAY to "周一",
        DayOfWeek.TUESDAY to "周二",
        DayOfWeek.WEDNESDAY to "周三",
        DayOfWeek.THURSDAY to "周四",
        DayOfWeek.FRIDAY to "周五",
        DayOfWeek.SATURDAY to "周六",
        DayOfWeek.SUNDAY to "周日",
    )

    /**
     * Exact Chinese label <-> AniList English genre mapping from `frontend/src/components/media/genres.ts`.
     */
    val GENRES: List<Pair<String, String>> = listOf(
        "动作" to "Action",
        "冒险" to "Adventure",
        "喜剧" to "Comedy",
        "剧情" to "Drama",
        "卖肉" to "Ecchi",
        "奇幻" to "Fantasy",
        "恐怖" to "Horror",
        "魔法少女" to "Mahou Shoujo",
        "机战" to "Mecha",
        "音乐" to "Music",
        "悬疑" to "Mystery",
        "心理" to "Psychological",
        "恋爱" to "Romance",
        "科幻" to "Sci-Fi",
        "日常" to "Slice of Life",
        "运动" to "Sports",
        "超自然" to "Supernatural",
        "惊悚" to "Thriller",
    )

    private val labelToApiMap: Map<String, String> = GENRES.toMap()
    private val apiToLabelMap: Map<String, String> =
        GENRES.associate { (label, api) -> api.lowercase(Locale.US) to label }
    private val formatLabelMap: Map<String, String> = FORMATS.toMap()
    private val statusLabelMap: Map<String, String> = STATUSES.toMap() + mapOf(
        "HIATUS" to "暂停放送",
        "CANCELLED" to "已取消",
    )
    private val sourceLabelMap: Map<String, String> = SOURCES.toMap() + mapOf(
        "NOVEL" to "小说",
        "VISUAL_NOVEL" to "视觉小说",
        "WEB_NOVEL" to "网文改编",
    )
    private val seasonLabelMap: Map<String, String> = SEASONS.toMap()
    private val coreSources: Set<String> = setOf("ORIGINAL", "MANGA", "LIGHT_NOVEL", "VIDEO_GAME")
    val formatOrder: List<String> = FORMATS.map { it.first }

    fun genreToApi(labelOrApi: String): String {
        val trimmed = labelOrApi.trim()
        if (trimmed.isEmpty()) return ""
        return labelToApiMap[trimmed]
            ?: GENRES.firstOrNull { it.second.equals(trimmed, ignoreCase = true) }?.second
            ?: trimmed
    }

    fun genreToLabel(apiOrLabel: String): String {
        val trimmed = apiOrLabel.trim()
        if (trimmed.isEmpty()) return ""
        if (labelToApiMap.containsKey(trimmed)) return trimmed
        return apiToLabelMap[trimmed.lowercase(Locale.US)] ?: trimmed
    }

    fun formatLabel(format: String?): String =
        format?.let { formatLabelMap[it] ?: it }.orEmpty()

    fun statusLabel(status: String?): String =
        status?.let { statusLabelMap[it] ?: it }.orEmpty()

    fun sourceLabel(source: String?): String =
        source?.let { sourceLabelMap[it] ?: it }.orEmpty()

    fun seasonLabel(season: String): String =
        seasonLabelMap[season.uppercase(Locale.US)] ?: season

    fun weekdayLabel(dayOfWeek: DayOfWeek): String =
        WEEKDAYS.firstOrNull { it.first == dayOfWeek }?.second ?: ""

    fun isCoreSource(source: String): Boolean = source in coreSources

    fun adjacentSeason(season: String, year: Int, dir: Int): Pair<String, Int> {
        val codes = SEASONS.map { it.first }
        val idx = codes.indexOf(season.uppercase(Locale.US)).takeIf { it >= 0 } ?: 0
        val next = idx + dir
        return when {
            next < 0 -> "FALL" to (year - 1)
            next >= codes.size -> "WINTER" to (year + 1)
            else -> codes[next] to year
        }
    }
}

data class SeasonalFilterState(
    val query: String = "",
    val sort: SeasonalSortKey = SeasonalSortKey.SCORE,
    val genres: Set<String> = emptySet(),
    val hue: HueFamily? = null,
    val format: String? = null,
    val status: String? = null,
    val source: String? = null,
    val weekday: DayOfWeek? = null,
) {
    val activeFilterCount: Int
        get() = genres.size +
            (if (query.isNotBlank()) 1 else 0) +
            (if (hue != null) 1 else 0) +
            (if (!format.isNullOrBlank()) 1 else 0) +
            (if (!status.isNullOrBlank()) 1 else 0) +
            (if (!source.isNullOrBlank()) 1 else 0) +
            (if (weekday != null) 1 else 0)

    val hasActiveFilters: Boolean
        get() = activeFilterCount > 0
}

data class ScheduleDayBucket(
    val date: LocalDate,
    val dayOfWeekLabel: String,
    val dayOfMonth: Int,
    val dateLabel: String,
    val isToday: Boolean,
    val items: List<ScheduleAiringItem>,
)

data class ScheduleUiState(
    val mode: BrowseMode = BrowseMode.SCHEDULE,
    val nowMs: Long = System.currentTimeMillis(),
    val loading: Boolean = true,
    val error: String? = null,
    val freshnessBanner: String? = null,

    // Schedule 7-day state
    val days: List<ScheduleDayBucket> = emptyList(),
    val selectedDayIndex: Int = 0,
    val listsById: Map<Int, ListEntry> = emptyMap(),
    val listsLoggedIn: Boolean = false,

    // Seasonal state
    val season: String = currentSeasonCode(),
    val year: Int = LocalDate.now().year,
    val seasonalRawItems: List<AnimeDetailResponse> = emptyList(),
    val seasonalItems: List<AnimeDetailResponse> = emptyList(),
    val seasonalHueOptions: List<HueFacetOption> = emptyList(),
    val seasonalFilter: SeasonalFilterState = SeasonalFilterState(),
    val seasonalViewMode: SeasonalViewMode = SeasonalViewMode.GRID,
    val loadingSeasonal: Boolean = false,
    val seasonalError: String? = null,

    // Top state
    val topYears: List<TopYearCount> = emptyList(),
    val topYear: Int? = null,
    val topSeason: String? = null,
    val topFormat: String? = null,
    val topGenre: String? = null,
    val topItems: List<AnimeDetailResponse> = emptyList(),
    val topViewMode: TopViewMode = TopViewMode.LIST,
    val loadingTop: Boolean = false,
    val loadingTopYears: Boolean = false,
    val topError: String? = null,
)

class ScheduleViewModel(
    private val apiClient: NagareApiClient,
    private val nowMsProvider: () -> Long = { System.currentTimeMillis() },
    private val zoneId: ZoneId = ZoneId.systemDefault(),
) : ViewModel() {

    private val _uiState = MutableStateFlow(
        ScheduleUiState(
            nowMs = nowMsProvider(),
            season = currentSeasonCode(nowMsProvider(), zoneId),
            year = Instant.ofEpochMilli(nowMsProvider()).atZone(zoneId).year,
        ),
    )
    val uiState: StateFlow<ScheduleUiState> = _uiState.asStateFlow()

    private var lastAppliedRouteKey: String? = null
    private var listsFetchedOnce: Boolean = false

    init {
        loadSchedule()
    }

    fun updateNowMs(nowMs: Long = nowMsProvider()) {
        _uiState.update { state ->
            state.copy(nowMs = nowMs)
        }
    }

    fun applyInitialRoute(
        mode: String,
        season: String,
        year: Int,
        hue: String,
        genre: String,
    ) {
        val routeKey = "$mode|$season|$year|$hue|$genre"
        if (lastAppliedRouteKey == routeKey) return
        val isInitialEmpty = lastAppliedRouteKey == null &&
            mode.isBlank() &&
            season.isBlank() &&
            year <= 0 &&
            hue.isBlank() &&
            genre.isBlank()
        lastAppliedRouteKey = routeKey
        if (isInitialEmpty) return

        val hasSeasonalArgs = season.isNotBlank() || year > 0 || hue.isNotBlank() || genre.isNotBlank()
        val targetMode = when (mode.trim().lowercase(Locale.US)) {
            "schedule" -> BrowseMode.SCHEDULE
            "seasonal" -> BrowseMode.SEASONAL
            "top" -> BrowseMode.TOP
            else -> if (hasSeasonalArgs) BrowseMode.SEASONAL else BrowseMode.SCHEDULE
        }

        when (targetMode) {
            BrowseMode.SCHEDULE -> {
                selectMode(BrowseMode.SCHEDULE)
            }

            BrowseMode.SEASONAL -> {
                val validSeasonCodes = SeasonalCatalogConstants.SEASONS.map { it.first }.toSet()
                val normalizedSeason = season.trim().uppercase(Locale.US)
                    .takeIf { it in validSeasonCodes }
                    ?: _uiState.value.season
                val targetYear = year.takeIf { it > 0 } ?: _uiState.value.year
                val targetHue = HueFamily.fromKey(hue)
                val targetGenres = genre.trim()
                    .takeIf { it.isNotEmpty() }
                    ?.let { setOf(SeasonalCatalogConstants.genreToLabel(it)) }
                    ?: emptySet()

                val prev = _uiState.value
                val seasonChanged = normalizedSeason != prev.season || targetYear != prev.year
                val nextFilter = prev.seasonalFilter.copy(
                    hue = targetHue,
                    genres = targetGenres,
                    weekday = if (seasonChanged) null else prev.seasonalFilter.weekday,
                )

                _uiState.update { state ->
                    state.copy(
                        mode = BrowseMode.SEASONAL,
                        season = normalizedSeason,
                        year = targetYear,
                        seasonalFilter = nextFilter,
                        seasonalItems = applySeasonalFilters(state.seasonalRawItems, nextFilter, zoneId),
                    )
                }
                if (seasonChanged || prev.seasonalRawItems.isEmpty()) {
                    loadSeasonal()
                }
            }

            BrowseMode.TOP -> {
                val validSeasonCodes = SeasonalCatalogConstants.SEASONS.map { it.first }.toSet()
                val targetYear = year.takeIf { it > 0 }
                val targetSeason = if (targetYear != null) {
                    season.trim().uppercase(Locale.US).takeIf { it in validSeasonCodes }
                } else {
                    null
                }
                val targetGenre = genre.trim()
                    .takeIf { it.isNotEmpty() }
                    ?.let { SeasonalCatalogConstants.genreToApi(it) }

                _uiState.update { state ->
                    state.copy(
                        mode = BrowseMode.TOP,
                        topYear = targetYear,
                        topSeason = targetSeason,
                        topGenre = targetGenre,
                    )
                }
                if (_uiState.value.topYears.isEmpty()) {
                    loadTopYears()
                }
                loadTop()
            }
        }
    }

    fun selectMode(mode: BrowseMode) {
        _uiState.update { it.copy(mode = mode) }
        when (mode) {
            BrowseMode.SCHEDULE -> if (_uiState.value.days.isEmpty()) loadSchedule()
            BrowseMode.SEASONAL -> if (_uiState.value.seasonalRawItems.isEmpty()) loadSeasonal()
            BrowseMode.TOP -> {
                if (_uiState.value.topYears.isEmpty()) loadTopYears()
                if (_uiState.value.topItems.isEmpty()) loadTop()
            }
        }
    }

    fun selectDay(index: Int) {
        _uiState.update { state ->
            if (index in state.days.indices) state.copy(selectedDayIndex = index) else state
        }
    }

    fun loadSchedule() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = it.days.isEmpty(), error = null) }
            try {
                val (res, listsRes) = coroutineScope {
                    val scheduleDeferred = async { apiClient.getSchedule() }
                    val listsDeferred = async { runCatching { apiClient.getLists() }.getOrNull() }
                    scheduleDeferred.await() to listsDeferred.await()
                }
                val now = nowMsProvider()
                val buckets = buildSevenDayBuckets(res.airings, now, zoneId)
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                if (listsRes != null) {
                    listsFetchedOnce = true
                }
                _uiState.update { state ->
                    val nextListsById = if (listsRes != null) {
                        if (listsRes.loggedIn) listsRes.entries.associateBy { it.anilistId } else emptyMap()
                    } else {
                        state.listsById
                    }
                    val nextLoggedIn = listsRes?.loggedIn ?: state.listsLoggedIn
                    state.copy(
                        nowMs = now,
                        loading = false,
                        error = null,
                        days = buckets,
                        selectedDayIndex = state.selectedDayIndex.coerceIn(0, (buckets.size - 1).coerceAtLeast(0)),
                        freshnessBanner = freshness,
                        listsById = nextListsById,
                        listsLoggedIn = nextLoggedIn,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(loading = false, error = err.message ?: "获取放送表失败")
                }
            }
        }
    }

    fun changeSeason(season: String, year: Int) {
        val normalized = season.uppercase(Locale.US)
        _uiState.update { state ->
            val nextFilter = state.seasonalFilter.copy(weekday = null)
            state.copy(
                season = normalized,
                year = year,
                seasonalFilter = nextFilter,
            )
        }
        loadSeasonal()
    }

    fun stepSeason(delta: Int) {
        val current = _uiState.value
        val (nextSeason, nextYear) = SeasonalCatalogConstants.adjacentSeason(
            current.season,
            current.year,
            delta,
        )
        if (nextYear < SeasonalCatalogConstants.MIN_SEASONAL_YEAR) return
        changeSeason(nextSeason, nextYear)
    }

    fun loadSeasonal() {
        val s = _uiState.value.season
        val y = _uiState.value.year
        viewModelScope.launch {
            _uiState.update { it.copy(loadingSeasonal = true, seasonalError = null) }
            try {
                val res = apiClient.getSeasonal(season = s, year = y)
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                _uiState.update { state ->
                    val filtered = applySeasonalFilters(res.items, state.seasonalFilter, zoneId)
                    val hueOptions = buildHueFacetOptions(res.items)
                    state.copy(
                        loadingSeasonal = false,
                        seasonalError = null,
                        seasonalRawItems = res.items,
                        seasonalItems = filtered,
                        seasonalHueOptions = hueOptions,
                        freshnessBanner = freshness ?: state.freshnessBanner,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loadingSeasonal = false,
                        seasonalError = err.message ?: "获取季度列表失败",
                    )
                }
            }
        }
    }

    fun updateSeasonalFilter(filter: SeasonalFilterState) {
        _uiState.update { state ->
            state.copy(
                seasonalFilter = filter,
                seasonalItems = applySeasonalFilters(state.seasonalRawItems, filter, zoneId),
            )
        }
    }

    fun resetSeasonalFilter() {
        updateSeasonalFilter(SeasonalFilterState())
    }

    fun toggleSeasonalViewMode() {
        _uiState.update { state ->
            state.copy(
                seasonalViewMode = if (state.seasonalViewMode == SeasonalViewMode.GRID) {
                    SeasonalViewMode.LIST
                } else {
                    SeasonalViewMode.GRID
                },
            )
        }
    }

    fun loadTopYears() {
        viewModelScope.launch {
            _uiState.update { it.copy(loadingTopYears = true) }
            runCatching { apiClient.getTopYears() }
                .onSuccess { res ->
                    _uiState.update {
                        it.copy(
                            loadingTopYears = false,
                            topYears = res.years.sortedByDescending { y -> y.year },
                        )
                    }
                }
                .onFailure {
                    _uiState.update { it.copy(loadingTopYears = false) }
                }
        }
    }

    fun selectTopYear(year: Int?) {
        _uiState.update { state ->
            state.copy(
                topYear = year,
                topSeason = if (year == null) null else state.topSeason,
            )
        }
        loadTop()
    }

    fun selectTopSeason(season: String?) {
        val current = _uiState.value
        if (current.topYear == null) return
        val next = if (season != null && current.topSeason == season) null else season
        _uiState.update { it.copy(topSeason = next) }
        loadTop()
    }

    fun selectTopFormat(format: String?) {
        val current = _uiState.value
        val next = if (format != null && current.topFormat == format) null else format
        _uiState.update { it.copy(topFormat = next) }
        loadTop()
    }

    fun selectTopGenre(genreApiOrLabel: String?) {
        val api = genreApiOrLabel?.trim()?.takeIf { it.isNotEmpty() }
            ?.let { SeasonalCatalogConstants.genreToApi(it) }
        val current = _uiState.value
        val next = if (api != null && current.topGenre == api) null else api
        _uiState.update { it.copy(topGenre = next) }
        loadTop()
    }

    fun clearTopFilters() {
        _uiState.update {
            it.copy(
                topSeason = null,
                topFormat = null,
                topGenre = null,
            )
        }
        loadTop()
    }

    fun toggleTopViewMode() {
        _uiState.update { state ->
            state.copy(
                topViewMode = if (state.topViewMode == TopViewMode.LIST) {
                    TopViewMode.GRID
                } else {
                    TopViewMode.LIST
                },
            )
        }
    }

    fun loadTop() {
        val state = _uiState.value
        val year = state.topYear
        val season = if (year != null) state.topSeason else null
        val format = state.topFormat
        val genre = state.topGenre
        viewModelScope.launch {
            _uiState.update { it.copy(loadingTop = true, topError = null) }
            try {
                val (res, listsRes) = coroutineScope {
                    val topDeferred = async {
                        apiClient.getTop(
                            year = year,
                            format = format,
                            season = season,
                            genre = genre,
                        )
                    }
                    val listsDeferred = async {
                        if (!listsFetchedOnce) runCatching { apiClient.getLists() }.getOrNull() else null
                    }
                    topDeferred.await() to listsDeferred.await()
                }
                if (listsRes != null) {
                    listsFetchedOnce = true
                }
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                _uiState.update { cur ->
                    val nextListsById = if (listsRes != null) {
                        if (listsRes.loggedIn) listsRes.entries.associateBy { it.anilistId } else emptyMap()
                    } else {
                        cur.listsById
                    }
                    val nextLoggedIn = listsRes?.loggedIn ?: cur.listsLoggedIn
                    cur.copy(
                        loadingTop = false,
                        topError = null,
                        topItems = res.items,
                        freshnessBanner = freshness ?: cur.freshnessBanner,
                        listsById = nextListsById,
                        listsLoggedIn = nextLoggedIn,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loadingTop = false,
                        topError = err.message ?: "获取排行榜失败",
                    )
                }
            }
        }
    }

    companion object {
        private val timeFormatter: DateTimeFormatter = DateTimeFormatter.ofPattern("HH:mm")

        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    ScheduleViewModel(apiClient) as T
            }

        /**
         * Groups `/api/schedule` airings into 7 consecutive calendar days starting from local today.
         * Items outside the 7-day window in [zoneId] are excluded, matching `board.ts` (`buildWeek`).
         */
        fun buildSevenDayBuckets(
            airings: List<ScheduleAiringItem>,
            nowMs: Long = System.currentTimeMillis(),
            zoneId: ZoneId = ZoneId.systemDefault(),
        ): List<ScheduleDayBucket> {
            val today = Instant.ofEpochMilli(nowMs).atZone(zoneId).toLocalDate()
            val grouped = airings
                .filter { it.airingAt > 0L }
                .groupBy { item ->
                    Instant.ofEpochSecond(item.airingAt).atZone(zoneId).toLocalDate()
                }
            return (0L..6L).map { offset ->
                val date = today.plusDays(offset)
                val dowLabel = when (date.dayOfWeek) {
                    DayOfWeek.MONDAY -> "周一"
                    DayOfWeek.TUESDAY -> "周二"
                    DayOfWeek.WEDNESDAY -> "周三"
                    DayOfWeek.THURSDAY -> "周四"
                    DayOfWeek.FRIDAY -> "周五"
                    DayOfWeek.SATURDAY -> "周六"
                    DayOfWeek.SUNDAY -> "周日"
                }
                ScheduleDayBucket(
                    date = date,
                    dayOfWeekLabel = if (offset == 0L) "今天" else dowLabel,
                    dayOfMonth = date.dayOfMonth,
                    dateLabel = "${date.monthValue}/${date.dayOfMonth}",
                    isToday = offset == 0L,
                    items = grouped[date].orEmpty().sortedBy { it.airingAt },
                )
            }
        }

        /**
         * Returns the split index in [sortedItems] where the "现在 · HH:mm" divider should be rendered.
         * Equals the count of items with `airingAt * 1000 <= nowMs`.
         */
        fun computeNowSplitIndex(
            sortedItems: List<ScheduleAiringItem>,
            nowMs: Long,
        ): Int = sortedItems.count { it.airingAt * 1000L <= nowMs }

        fun formatTimeHm(
            epochMs: Long,
            zoneId: ZoneId = ZoneId.systemDefault(),
        ): String = Instant.ofEpochMilli(epochMs).atZone(zoneId).format(timeFormatter)

        /**
         * Formats countdown distance aligned with `airingDistance` in `media-format.ts`.
         */
        fun formatAiringCountdown(airingAtSec: Long, nowMs: Long): String {
            if (airingAtSec <= 0L) return ""
            val diffMs = airingAtSec * 1000L - nowMs
            if (diffMs <= 0L) return "已播出"
            val seconds = diffMs / 1000.0
            return when {
                seconds >= 86_400.0 -> "${max(1, (seconds / 86_400.0).roundToInt())} 天后"
                seconds >= 3_600.0 -> "${max(1, (seconds / 3_600.0).roundToInt())} 小时后"
                else -> "${max(1, (seconds / 60.0).roundToInt())} 分钟后"
            }
        }

        fun buildHueFacetOptions(items: List<AnimeDetailResponse>): List<HueFacetOption> {
            val counts = mutableMapOf<HueFamily, Int>()
            for (item in items) {
                val family = HueFamily.ofHue(item.hue ?: item.posterTones?.hue) ?: continue
                counts[family] = (counts[family] ?: 0) + 1
            }
            return HueFamily.entries.mapNotNull { family ->
                val count = counts[family] ?: 0
                if (count > 0) HueFacetOption(family = family, count = count) else null
            }
        }

        /**
         * Pure client-side seasonal filtering & sorting aligned 1:1 with `applySeasonalFilters`
         * in `frontend/src/pages/SeasonalPage.tsx`.
         */
        fun applySeasonalFilters(
            items: List<AnimeDetailResponse>,
            filter: SeasonalFilterState,
            zoneId: ZoneId = ZoneId.systemDefault(),
        ): List<AnimeDetailResponse> {
            var list = items

            if (filter.genres.isNotEmpty()) {
                val requiredApiGenres = filter.genres
                    .map { SeasonalCatalogConstants.genreToApi(it) }
                    .filter { it.isNotBlank() }
                if (requiredApiGenres.isNotEmpty()) {
                    list = list.filter { item ->
                        requiredApiGenres.all { req ->
                            item.genres.any { g -> g.equals(req, ignoreCase = true) }
                        }
                    }
                }
            }

            if (!filter.format.isNullOrBlank()) {
                list = list.filter { it.format == filter.format }
            }

            if (!filter.status.isNullOrBlank()) {
                list = list.filter { it.status == filter.status }
            }

            if (!filter.source.isNullOrBlank()) {
                list = if (filter.source == "OTHER") {
                    list.filter { !it.source.isNullOrBlank() && !SeasonalCatalogConstants.isCoreSource(it.source) }
                } else {
                    list.filter { it.source == filter.source }
                }
            }

            if (filter.hue != null) {
                list = list.filter { item ->
                    HueFamily.ofHue(item.hue ?: item.posterTones?.hue) == filter.hue
                }
            }

            if (filter.weekday != null) {
                list = list.filter { item ->
                    val next = item.nextAiring ?: return@filter false
                    next.at > 0L && Instant.ofEpochSecond(next.at).atZone(zoneId).dayOfWeek == filter.weekday
                }
            }

            val q = filter.query.trim().lowercase(Locale.US)
            if (q.isNotEmpty()) {
                list = list.filter { item ->
                    listOfNotNull(
                        item.title,
                        item.titleNative,
                        item.titleRomaji,
                        item.titleEnglish,
                    ).any { it.lowercase(Locale.US).contains(q) }
                }
            }

            return when (filter.sort) {
                SeasonalSortKey.TITLE -> {
                    val collator = Collator.getInstance(Locale.SIMPLIFIED_CHINESE)
                    list.sortedWith { a, b -> collator.compare(a.title, b.title) }
                }

                SeasonalSortKey.FORMAT -> {
                    val order = SeasonalCatalogConstants.formatOrder
                    list.sortedWith(
                        compareBy<AnimeDetailResponse> { item ->
                            val idx = item.format?.let { order.indexOf(it) } ?: -1
                            if (idx >= 0) idx else order.size
                        }.thenByDescending { it.score ?: 0 },
                    )
                }

                SeasonalSortKey.SCORE -> {
                    list.sortedByDescending { it.score ?: 0 }
                }
            }
        }
    }
}

private fun currentSeasonCode(
    nowMs: Long = System.currentTimeMillis(),
    zoneId: ZoneId = ZoneId.systemDefault(),
): String {
    return when (Instant.ofEpochMilli(nowMs).atZone(zoneId).monthValue) {
        1, 2, 3 -> "WINTER"
        4, 5, 6 -> "SPRING"
        7, 8, 9 -> "SUMMER"
        else -> "FALL"
    }
}
