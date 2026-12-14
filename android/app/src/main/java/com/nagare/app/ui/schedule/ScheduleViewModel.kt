package com.nagare.app.ui.schedule

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.ScheduleAiringItem
import com.nagare.app.ui.components.Formatters
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class BrowseMode(val label: String) {
    SCHEDULE("放送表"),
    SEASONAL("本季"),
    TOP("排行榜"),
}

data class ScheduleDayBucket(
    val date: LocalDate,
    val dayOfWeekLabel: String,
    val dayOfMonth: Int,
    val isToday: Boolean,
    val items: List<ScheduleAiringItem>,
)

data class ScheduleUiState(
    val mode: BrowseMode = BrowseMode.SCHEDULE,
    val loading: Boolean = true,
    val error: String? = null,
    val freshnessBanner: String? = null,

    // Schedule 7-day state
    val days: List<ScheduleDayBucket> = emptyList(),
    val selectedDayIndex: Int = 0,

    // Seasonal state
    val season: String = currentSeasonCode(),
    val year: Int = LocalDate.now().year,
    val seasonalItems: List<AnimeDetailResponse> = emptyList(),
    val loadingSeasonal: Boolean = false,

    // Top state
    val topFormat: String? = null,
    val topItems: List<AnimeDetailResponse> = emptyList(),
    val loadingTop: Boolean = false,

    // Search state
    val searchQuery: String = "",
    val searching: Boolean = false,
    val searchResults: List<AnimeDetailResponse> = emptyList(),
    val searchError: String? = null,
)

class ScheduleViewModel(
    private val apiClient: NagareApiClient,
) : ViewModel() {

    private val _uiState = MutableStateFlow(ScheduleUiState())
    val uiState: StateFlow<ScheduleUiState> = _uiState.asStateFlow()

    private var searchJob: Job? = null

    init {
        loadSchedule()
    }

    fun selectMode(mode: BrowseMode) {
        _uiState.update { it.copy(mode = mode) }
        when (mode) {
            BrowseMode.SCHEDULE -> if (_uiState.value.days.isEmpty()) loadSchedule()
            BrowseMode.SEASONAL -> if (_uiState.value.seasonalItems.isEmpty()) loadSeasonal()
            BrowseMode.TOP -> if (_uiState.value.topItems.isEmpty()) loadTop()
        }
    }

    fun selectDay(index: Int) {
        _uiState.update { state ->
            if (index in state.days.indices) state.copy(selectedDayIndex = index) else state
        }
    }

    fun loadSchedule() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = true, error = null) }
            try {
                val res = apiClient.getSchedule()
                val buckets = buildSevenDayBuckets(res.airings)
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = null,
                        days = buckets,
                        selectedDayIndex = it.selectedDayIndex.coerceIn(0, (buckets.size - 1).coerceAtLeast(0)),
                        freshnessBanner = freshness,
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
        _uiState.update { it.copy(season = season, year = year) }
        loadSeasonal()
    }

    fun loadSeasonal() {
        val s = _uiState.value.season
        val y = _uiState.value.year
        viewModelScope.launch {
            _uiState.update { it.copy(loadingSeasonal = true, error = null) }
            try {
                val res = apiClient.getSeasonal(season = s, year = y)
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                _uiState.update {
                    it.copy(
                        loadingSeasonal = false,
                        seasonalItems = res.items,
                        freshnessBanner = freshness ?: it.freshnessBanner,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(loadingSeasonal = false, error = err.message ?: "获取季度列表失败")
                }
            }
        }
    }

    fun selectTopFormat(format: String?) {
        _uiState.update { it.copy(topFormat = format) }
        loadTop()
    }

    fun loadTop() {
        val format = _uiState.value.topFormat
        viewModelScope.launch {
            _uiState.update { it.copy(loadingTop = true, error = null) }
            try {
                val res = apiClient.getTop(format = format)
                val freshness = Formatters.formatFreshnessMessage(res.freshness, res.fetchedAt)
                _uiState.update {
                    it.copy(
                        loadingTop = false,
                        topItems = res.items,
                        freshnessBanner = freshness ?: it.freshnessBanner,
                    )
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(loadingTop = false, error = err.message ?: "获取排行榜失败")
                }
            }
        }
    }

    fun onSearchQueryChange(query: String) {
        _uiState.update { it.copy(searchQuery = query, searchError = null) }
        searchJob?.cancel()
        val trimmed = query.trim()
        if (trimmed.isEmpty()) {
            _uiState.update { it.copy(searching = false, searchResults = emptyList(), searchError = null) }
            return
        }
        // DESIGN.md: debounce 300ms after typing pauses
        searchJob = viewModelScope.launch {
            delay(300L)
            _uiState.update { it.copy(searching = true, searchError = null) }
            try {
                val res = apiClient.searchCatalog(trimmed)
                _uiState.update {
                    it.copy(searching = false, searchResults = res.items, searchError = null)
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(searching = false, searchError = err.message ?: "搜索失败")
                }
            }
        }
    }

    fun clearSearch() {
        searchJob?.cancel()
        _uiState.update {
            it.copy(searchQuery = "", searching = false, searchResults = emptyList(), searchError = null)
        }
    }

    companion object {
        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    ScheduleViewModel(apiClient) as T
            }

        private fun buildSevenDayBuckets(airings: List<ScheduleAiringItem>): List<ScheduleDayBucket> {
            val zone = ZoneId.systemDefault()
            val today = LocalDate.now(zone)
            val grouped = airings.groupBy { item ->
                if (item.airingAt > 0L) {
                    Instant.ofEpochSecond(item.airingAt).atZone(zone).toLocalDate()
                } else {
                    today
                }
            }
            return (0L..6L).map { offset ->
                val date = today.plusDays(offset)
                val dowLabel = when (date.dayOfWeek.value) {
                    1 -> "周一"
                    2 -> "周二"
                    3 -> "周三"
                    4 -> "周四"
                    5 -> "周五"
                    6 -> "周六"
                    else -> "周日"
                }
                ScheduleDayBucket(
                    date = date,
                    dayOfWeekLabel = if (offset == 0L) "今天" else dowLabel,
                    dayOfMonth = date.dayOfMonth,
                    isToday = offset == 0L,
                    items = grouped[date].orEmpty().sortedBy { it.airingAt },
                )
            }
        }
    }
}

private fun currentSeasonCode(): String {
    return when (LocalDate.now().monthValue) {
        1, 2, 3 -> "WINTER"
        4, 5, 6 -> "SPRING"
        7, 8, 9 -> "SUMMER"
        else -> "FALL"
    }
}
