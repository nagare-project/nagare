package com.nagare.app.ui.discover

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.nagare.app.data.DiscoverMediaCard
import com.nagare.app.data.DiscoverResponse
import com.nagare.app.data.DiscoverScheduleSlot
import com.nagare.app.data.HueGroup
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.Formatters
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

data class DiscoverUiState(
    val loading: Boolean = true,
    val error: String? = null,
    val response: DiscoverResponse? = null,
    val heroItems: List<DiscoverMediaCard> = emptyList(),
    val todaySlots: List<DiscoverScheduleSlot> = emptyList(),
    val seasonalTop: List<DiscoverMediaCard> = emptyList(),
    val hueGroups: List<HueGroup> = emptyList(),
    val selectedHueIndex: Int = 0,
    val trending: List<DiscoverMediaCard> = emptyList(),
    val gems: List<DiscoverMediaCard> = emptyList(),
    val refreshingGems: Boolean = false,
    val yearly: List<DiscoverMediaCard> = emptyList(),
    val freshnessBanner: String? = null,
    val watchlistIds: Set<Int> = emptySet(),
    val libraryEmpty: Boolean = false,
    val emptyBannerDismissed: Boolean = false,
    val toastMessage: String? = null,
)

class DiscoverViewModel(
    private val apiClient: NagareApiClient,
) : ViewModel() {

    private val _uiState = MutableStateFlow(DiscoverUiState())
    val uiState: StateFlow<DiscoverUiState> = _uiState.asStateFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(loading = it.response == null, error = null) }
            try {
                val discover = apiClient.getDiscover()
                val seasonalItems = discover.seasonal.items
                val hero = pickHeroItems(seasonalItems)
                val todaySlots = filterTodaySchedule(discover.schedule.items)
                val hueGroups = buildHueGroups(seasonalItems)
                val freshness = Formatters.formatFreshnessMessage(
                    freshness = discover.freshness,
                    fetchedAtSec = discover.fetchedAt,
                )

                _uiState.update { state ->
                    state.copy(
                        loading = false,
                        error = null,
                        response = discover,
                        heroItems = hero,
                        todaySlots = todaySlots,
                        seasonalTop = seasonalItems.take(12),
                        hueGroups = hueGroups,
                        selectedHueIndex = state.selectedHueIndex.coerceIn(0, (hueGroups.size - 1).coerceAtLeast(0)),
                        trending = discover.trending.items.take(10),
                        gems = discover.gems.items,
                        yearly = discover.yearly.items.take(10),
                        freshnessBanner = freshness,
                    )
                }

                // Best-effort secondary calls for watchlist badges & empty-library prompt
                launch {
                    runCatching { apiClient.getLists() }.onSuccess { lists ->
                        if (lists.loggedIn) {
                            _uiState.update { s ->
                                s.copy(watchlistIds = lists.entries.map { it.anilistId }.toSet())
                            }
                        }
                    }
                }
                launch {
                    runCatching { apiClient.getLibrary() }.onSuccess { lib ->
                        _uiState.update { s ->
                            s.copy(libraryEmpty = lib.folders.isEmpty() && lib.clusters.isEmpty())
                        }
                    }
                }
            } catch (err: Exception) {
                _uiState.update {
                    it.copy(
                        loading = false,
                        error = err.message ?: "连不上目录服务，媒体库照常可用",
                    )
                }
            }
        }
    }

    fun selectHueGroup(index: Int) {
        _uiState.update { state ->
            if (index in state.hueGroups.indices) {
                state.copy(selectedHueIndex = index)
            } else {
                state
            }
        }
    }

    fun shuffleGems() {
        if (_uiState.value.refreshingGems) return
        viewModelScope.launch {
            _uiState.update { it.copy(refreshingGems = true) }
            runCatching { apiClient.getMoreGems() }
                .onSuccess { res ->
                    _uiState.update { state ->
                        state.copy(
                            refreshingGems = false,
                            gems = if (res.items.isNotEmpty()) res.items else state.gems,
                        )
                    }
                }
                .onFailure {
                    _uiState.update { it.copy(refreshingGems = false, toastMessage = "换一批失败，请稍后重试") }
                }
        }
    }

    fun toggleWatchlist(anilistId: Int, onNeedLogin: () -> Unit) {
        viewModelScope.launch {
            val currentlyTracked = anilistId in _uiState.value.watchlistIds
            try {
                if (currentlyTracked) {
                    apiClient.deleteListEntry(anilistId)
                    _uiState.update {
                        it.copy(
                            watchlistIds = it.watchlistIds - anilistId,
                            toastMessage = "已移出追番",
                        )
                    }
                } else {
                    apiClient.saveListEntry(anilistId = anilistId, status = "watching")
                    _uiState.update {
                        it.copy(
                            watchlistIds = it.watchlistIds + anilistId,
                            toastMessage = "已加入在看",
                        )
                    }
                }
            } catch (err: Exception) {
                if (err.message?.contains("登录") == true || err.message?.contains("401") == true) {
                    onNeedLogin()
                } else {
                    _uiState.update { it.copy(toastMessage = err.message ?: "操作失败，请先登录账号") }
                }
            }
        }
    }

    fun dismissEmptyBanner() {
        _uiState.update { it.copy(emptyBannerDismissed = true) }
    }

    fun clearToast() {
        _uiState.update { it.copy(toastMessage = null) }
    }

    companion object {
        fun factory(apiClient: NagareApiClient): ViewModelProvider.Factory =
            object : ViewModelProvider.Factory {
                @Suppress("UNCHECKED_CAST")
                override fun <T : ViewModel> create(modelClass: Class<T>): T =
                    DiscoverViewModel(apiClient) as T
            }

        private fun pickHeroItems(items: List<DiscoverMediaCard>): List<DiscoverMediaCard> {
            val top = items
                .filter { !it.cover.isNullOrBlank() || !it.banner.isNullOrBlank() }
                .ifEmpty { items }
                .sortedWith(
                    compareByDescending<DiscoverMediaCard> { it.bangumiScore ?: ((it.score ?: 0) / 10.0) }
                        .thenByDescending { it.hue != null },
                )
                .take(5)
            // DESIGN.md: always place an item with a cover hue first so Discover opens tinted.
            val firstWithHue = top.indexOfFirst { it.hue != null }
            return if (firstWithHue > 0) {
                val mutable = top.toMutableList()
                val chosen = mutable.removeAt(firstWithHue)
                mutable.add(0, chosen)
                mutable
            } else {
                top
            }
        }

        private fun filterTodaySchedule(slots: List<DiscoverScheduleSlot>): List<DiscoverScheduleSlot> {
            if (slots.isEmpty()) return emptyList()
            val zone = ZoneId.systemDefault()
            val today = LocalDate.now(zone)
            val todayOnly = slots.filter { slot ->
                if (slot.airingAt <= 0L) return@filter false
                Instant.ofEpochSecond(slot.airingAt).atZone(zone).toLocalDate() == today
            }.sortedBy { it.airingAt }
            return if (todayOnly.isNotEmpty()) todayOnly else slots.sortedBy { it.airingAt }.take(12)
        }

        private fun buildHueGroups(items: List<DiscoverMediaCard>): List<HueGroup> {
            data class BucketDef(val name: String, val min: Double, val max: Double)
            val defs = listOf(
                BucketDef("红", 0.0, 35.0),
                BucketDef("橙", 35.0, 75.0),
                BucketDef("黄", 75.0, 120.0),
                BucketDef("绿", 120.0, 175.0),
                BucketDef("青", 175.0, 225.0),
                BucketDef("蓝", 225.0, 285.0),
                BucketDef("紫", 285.0, 360.0),
            )
            return defs.mapNotNull { def ->
                val matched = items.filter { card ->
                    val h = card.hue ?: return@filter false
                    val norm = ((h % 360.0) + 360.0) % 360.0
                    if (def.min == 0.0) {
                        norm < def.max || norm >= 345.0
                    } else if (def.max == 360.0) {
                        norm >= def.min && norm < 345.0
                    } else {
                        norm >= def.min && norm < def.max
                    }
                }
                if (matched.isEmpty()) null else HueGroup(def.name, def.min, def.max, matched)
            }
        }
    }
}
