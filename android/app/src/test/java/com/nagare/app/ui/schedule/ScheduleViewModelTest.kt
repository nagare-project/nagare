package com.nagare.app.ui.schedule

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.AiringInfo
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.PosterTones
import com.nagare.app.data.ScheduleAiringItem
import java.time.DayOfWeek
import java.time.Instant
import java.time.ZoneId
import java.time.ZonedDateTime
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class ScheduleViewModelTest {

    private lateinit var server: MockWebServer
    private lateinit var apiClient: NagareApiClient
    private lateinit var testDispatcher: TestDispatcher

    @Before
    fun setUp() {
        testDispatcher = StandardTestDispatcher()
        Dispatchers.setMain(testDispatcher)
        server = MockWebServer()
        server.start()
        val baseUrl = server.url("/").toString().trimEnd('/')
        apiClient = NagareApiClient(
            CoreEndpoint(
                baseUrl = baseUrl,
                port = server.port,
                token = "test-schedule-token",
                running = true,
            ),
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
        Dispatchers.resetMain()
    }

    // ---------- 1. Schedule bucketing, "Now" split index, countdown, concurrent lists ----------

    @Test
    fun buildSevenDayBucketsGroupsByLocalTimezoneAndSortsItems() {
        val tokyoZone = ZoneId.of("Asia/Tokyo")
        val utcZone = ZoneId.of("UTC")
        // 2026-10-15T15:30:00Z -> 2026-10-16T00:30:00+09:00 in Tokyo (already next day in Tokyo, still 15th in UTC)
        val boundarySec = Instant.parse("2026-10-15T15:30:00Z").epochSecond
        val nowMs = Instant.parse("2026-10-15T14:00:00Z").toEpochMilli()

        val airings = listOf(
            ScheduleAiringItem(
                scheduleId = 1,
                anilistId = 101,
                episode = 2,
                airingAt = boundarySec + 1800L, // 2026-10-15T16:00Z -> Oct 16 01:00 JST
                title = "深夜番 B",
            ),
            ScheduleAiringItem(
                scheduleId = 2,
                anilistId = 102,
                episode = 5,
                airingAt = boundarySec, // 2026-10-15T15:30Z -> Oct 16 00:30 JST
                title = "深夜番 A",
            ),
            ScheduleAiringItem(
                scheduleId = 3,
                anilistId = 103,
                episode = 1,
                airingAt = Instant.parse("2026-10-14T12:00:00Z").epochSecond, // Yesterday in both zones -> ignored
                title = "昨天番",
            ),
        )

        // In Tokyo: now is Oct 15 23:00 JST; both boundary airings fall in bucket[1] (Oct 16)
        val tokyoBuckets = ScheduleViewModel.buildSevenDayBuckets(airings, nowMs, tokyoZone)
        assertEquals(7, tokyoBuckets.size)
        assertTrue(tokyoBuckets[0].isToday)
        assertEquals("今天", tokyoBuckets[0].dayOfWeekLabel)
        assertEquals(0, tokyoBuckets[0].items.size)
        assertEquals(2, tokyoBuckets[1].items.size)
        assertEquals(listOf("深夜番 A", "深夜番 B"), tokyoBuckets[1].items.map { it.title })

        // In UTC: now is Oct 15 14:00 UTC; both boundary airings fall in bucket[0] (Oct 15)
        val utcBuckets = ScheduleViewModel.buildSevenDayBuckets(airings, nowMs, utcZone)
        assertEquals(2, utcBuckets[0].items.size)
        assertEquals(0, utcBuckets[1].items.size)
    }

    @Test
    fun computeNowSplitIndexAndCountdownCoverAllBoundaryPositions() {
        val baseSec = 1_792_065_600L
        val nowMs = baseSec * 1000L
        val items = listOf(
            ScheduleAiringItem(scheduleId = 1, anilistId = 1, episode = 1, airingAt = baseSec - 3600L, title = "已播 1"),
            ScheduleAiringItem(scheduleId = 2, anilistId = 2, episode = 1, airingAt = baseSec, title = "刚播 2"),
            ScheduleAiringItem(scheduleId = 3, anilistId = 3, episode = 1, airingAt = baseSec + 900L, title = "15分钟后 3"),
            ScheduleAiringItem(scheduleId = 4, anilistId = 4, episode = 1, airingAt = baseSec + 7200L, title = "2小时后 4"),
        )

        assertEquals(2, ScheduleViewModel.computeNowSplitIndex(items, nowMs))
        assertEquals(0, ScheduleViewModel.computeNowSplitIndex(items, (baseSec - 7200L) * 1000L))
        assertEquals(4, ScheduleViewModel.computeNowSplitIndex(items, (baseSec + 10_000L) * 1000L))
        assertEquals(0, ScheduleViewModel.computeNowSplitIndex(emptyList(), nowMs))

        assertEquals("已播出", ScheduleViewModel.formatAiringCountdown(baseSec - 60L, nowMs))
        assertEquals("15 分钟后", ScheduleViewModel.formatAiringCountdown(baseSec + 900L, nowMs))
        assertEquals("2 小时后", ScheduleViewModel.formatAiringCountdown(baseSec + 7200L, nowMs))
        assertEquals("2 天后", ScheduleViewModel.formatAiringCountdown(baseSec + 2 * 86_400L, nowMs))
    }

    @Test
    fun loadScheduleFetchesListsConcurrentlyAndSurvivesListsFailure() = runTest(testDispatcher) {
        val nowMs = Instant.parse("2026-10-15T12:00:00Z").toEpochMilli()
        val airingAtSec = Instant.parse("2026-10-15T14:00:00Z").epochSecond

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/schedule" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "airings": [
                              {
                                "scheduleId": 1,
                                "anilistId": 154587,
                                "episode": 8,
                                "airingAt": $airingAtSec,
                                "title": "葬送的芙莉莲",
                                "inLibrary": true
                              }
                            ],
                            "fetchedAt": 1792065600
                          }
                        }
                        """.trimIndent(),
                    )
                    "/api/lists" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "loggedIn": true,
                            "entries": [
                              {
                                "anilistId": 154587,
                                "status": "watching",
                                "currentEpisode": 7,
                                "media": {
                                  "anilistId": 154587,
                                  "title": "葬送的芙莉莲",
                                  "genres": []
                                }
                              }
                            ]
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = ScheduleViewModel(
            apiClient = apiClient,
            nowMsProvider = { nowMs },
            zoneId = ZoneId.of("UTC"),
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertNull(vm.uiState.value.error)
        assertTrue(vm.uiState.value.listsLoggedIn)
        assertEquals(7, vm.uiState.value.listsById[154587]?.currentEpisode)
        assertEquals(1, vm.uiState.value.days[0].items.size)

        // Now simulate /api/lists failing with 500 on reload -> schedule still loads cleanly
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/schedule" -> jsonResponse(
                        """{"success":true,"data":{"airings":[],"fetchedAt":1792065600}}""",
                    )
                    "/api/lists" -> MockResponse().setResponseCode(500).setBody("""{"success":false,"error":"down"}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }
        vm.loadSchedule()
        runCurrent()
        awaitCondition { vm.uiState.value.days.isNotEmpty() && vm.uiState.value.days[0].items.isEmpty() }

        assertNull(vm.uiState.value.error)
        assertEquals(0, vm.uiState.value.days[0].items.size)
    }

    // ---------- 2. Seasonal multi-dimensional client-side filtering & sorting ----------

    @Test
    fun applySeasonalFiltersCoversAllSevenDimensionsAndThreeSorts() {
        val utc = ZoneId.of("UTC")
        // Saturday 2026-10-17T12:00:00Z, Sunday 2026-10-18T12:00:00Z
        val saturdaySec = ZonedDateTime.of(2026, 10, 17, 12, 0, 0, 0, utc).toEpochSecond()
        val sundaySec = ZonedDateTime.of(2026, 10, 18, 12, 0, 0, 0, utc).toEpochSecond()

        val frieren = AnimeDetailResponse(
            anilistId = 1,
            title = "葬送的芙莉莲",
            titleNative = "葬送のフリーレン",
            titleRomaji = "Sousou no Frieren",
            titleEnglish = "Frieren: Beyond Journey's End",
            genres = listOf("Adventure", "Drama", "Fantasy"),
            format = "TV",
            status = "RELEASING",
            source = "MANGA",
            score = 91,
            hue = null,
            posterTones = PosterTones(152.4, "#88c197", "#77a583", "#497555", "#0c2514", "#020f06"), // GREEN
            nextAiring = AiringInfo(episode = 8, at = saturdaySec),
        )
        val bocchi = AnimeDetailResponse(
            anilistId = 2,
            title = "孤独摇滚！",
            titleRomaji = "Bocchi the Rock!",
            genres = listOf("Comedy", "Music"),
            format = "TV_SHORT",
            status = "FINISHED",
            source = "MANGA",
            score = 88,
            hue = 350.0, // RED (wraps 0°)
            nextAiring = AiringInfo(episode = 12, at = sundaySec),
        )
        val movieOriginal = AnimeDetailResponse(
            anilistId = 3,
            title = "阿基拉剧场版",
            titleEnglish = "Akira Movie",
            genres = listOf("Action", "Sci-Fi", "Fantasy"),
            format = "MOVIE",
            status = "FINISHED",
            source = "VISUAL_NOVEL", // Should match OTHER!
            score = 95,
            hue = 12.0, // RED (wraps 0°)
        )
        val unknownSourceNullHue = AnimeDetailResponse(
            anilistId = 4,
            title = "未知来源新作",
            genres = listOf("Slice of Life"),
            format = "OVA",
            status = "NOT_YET_RELEASED",
            source = null,
            score = 70,
            hue = null,
        )

        val all = listOf(frieren, bocchi, movieOriginal, unknownSourceNullHue)

        // Default sort: score descending
        val defaultSorted = ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(), utc)
        assertEquals(listOf(3, 1, 2, 4), defaultSorted.map { it.anilistId })

        // Format sort: TV -> TV_SHORT -> MOVIE -> OVA
        val formatSorted = ScheduleViewModel.applySeasonalFilters(
            all,
            SeasonalFilterState(sort = SeasonalSortKey.FORMAT),
            utc,
        )
        assertEquals(listOf(1, 2, 3, 4), formatSorted.map { it.anilistId })

        // Title sort (zh)
        val titleSorted = ScheduleViewModel.applySeasonalFilters(
            all,
            SeasonalFilterState(sort = SeasonalSortKey.TITLE),
            utc,
        )
        assertEquals(4, titleSorted.size)

        // Keyword matching native / romaji / english
        assertEquals(
            listOf(1),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(query = "フリーレン"), utc).map { it.anilistId },
        )
        assertEquals(
            listOf(2),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(query = "bocchi"), utc).map { it.anilistId },
        )
        assertEquals(
            listOf(3),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(query = "akira"), utc).map { it.anilistId },
        )

        // Genre mapping Chinese -> English (single & multi-select)
        assertEquals(
            listOf(4),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(genres = setOf("日常")), utc).map { it.anilistId },
        )
        assertEquals(
            listOf(3),
            ScheduleViewModel.applySeasonalFilters(
                all,
                SeasonalFilterState(genres = setOf("奇幻", "科幻")),
                utc,
            ).map { it.anilistId },
        )

        // Hue family: RED captures both 350° and 12°; GREEN captures fallback posterTones.hue 152.4°
        assertEquals(
            listOf(3, 2),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(hue = HueFamily.RED), utc).map { it.anilistId },
        )
        assertEquals(
            listOf(1),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(hue = HueFamily.GREEN), utc).map { it.anilistId },
        )

        // Source OTHER matches VISUAL_NOVEL and excludes null & MANGA
        assertEquals(
            listOf(3),
            ScheduleViewModel.applySeasonalFilters(all, SeasonalFilterState(source = "OTHER"), utc).map { it.anilistId },
        )

        // Format + Status + Weekday
        assertEquals(
            listOf(1),
            ScheduleViewModel.applySeasonalFilters(
                all,
                SeasonalFilterState(
                    format = "TV",
                    status = "RELEASING",
                    weekday = DayOfWeek.SATURDAY,
                ),
                utc,
            ).map { it.anilistId },
        )
    }

    @Test
    fun applyInitialRouteSwitchesToSeasonalWithHueAndGenre() = runTest(testDispatcher) {
        val requests = mutableListOf<String>()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                requests += path
                return when {
                    path.startsWith("/api/schedule") -> jsonResponse(
                        """{"success":true,"data":{"airings":[],"fetchedAt":1792065600}}""",
                    )
                    path.startsWith("/api/lists") -> jsonResponse(
                        """{"success":true,"data":{"loggedIn":false,"entries":[]}}""",
                    )
                    path.startsWith("/api/seasonal") -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "season": "FALL",
                            "year": 2026,
                            "items": [
                              {
                                "anilistId": 10,
                                "title": "蓝调动作番",
                                "genres": ["Action"],
                                "hue": 240.0,
                                "score": 85
                              },
                              {
                                "anilistId": 20,
                                "title": "红调喜剧番",
                                "genres": ["Comedy"],
                                "hue": 15.0,
                                "score": 90
                              }
                            ],
                            "fetchedAt": 1792065600
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = ScheduleViewModel(apiClient = apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.applyInitialRoute(
            mode = "seasonal",
            season = "fall",
            year = 2026,
            hue = "blue",
            genre = "Action",
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingSeasonal && vm.uiState.value.seasonalRawItems.isNotEmpty() }

        val state = vm.uiState.value
        assertEquals(BrowseMode.SEASONAL, state.mode)
        assertEquals("FALL", state.season)
        assertEquals(2026, state.year)
        assertEquals(HueFamily.BLUE, state.seasonalFilter.hue)
        assertEquals(setOf("动作"), state.seasonalFilter.genres)
        assertEquals(listOf(10), state.seasonalItems.map { it.anilistId })
        assertTrue(requests.any { it == "/api/seasonal?season=FALL&year=2026" })
    }

    // ---------- 3. Top 100 year / season / format / genre state transitions ----------

    @Test
    fun topFiltersTransitionAndResetSeasonWhenReturningToAllTime() = runTest(testDispatcher) {
        val topPaths = mutableListOf<String>()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                if (path.startsWith("/api/top") && !path.startsWith("/api/top/years")) {
                    topPaths += path
                }
                return when {
                    path.startsWith("/api/schedule") -> jsonResponse(
                        """{"success":true,"data":{"airings":[],"fetchedAt":1792065600}}""",
                    )
                    path.startsWith("/api/lists") -> jsonResponse(
                        """{"success":true,"data":{"loggedIn":false,"entries":[]}}""",
                    )
                    path == "/api/top/years" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "years": [
                              {"year": 2026, "count": 120},
                              {"year": 2025, "count": 310}
                            ],
                            "fetchedAt": 1792065600
                          }
                        }
                        """.trimIndent(),
                    )
                    path.startsWith("/api/top") -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "items": [
                              {
                                "anilistId": 154587,
                                "title": "葬送的芙莉莲",
                                "rank": 1,
                                "score": 91,
                                "genres": ["Adventure", "Fantasy"],
                                "format": "TV"
                              }
                            ],
                            "fetchedAt": 1792065600
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = ScheduleViewModel(apiClient = apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        // Switch to TOP -> fetches /api/top/years and /api/top
        vm.selectMode(BrowseMode.TOP)
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop && vm.uiState.value.topYears.isNotEmpty() }

        assertEquals(BrowseMode.TOP, vm.uiState.value.mode)
        assertEquals(TopViewMode.LIST, vm.uiState.value.topViewMode)
        assertEquals(listOf(2026, 2025), vm.uiState.value.topYears.map { it.year })
        assertEquals("/api/top", topPaths.last())

        // Select year 2026 + season FALL + format MOVIE + genre "动作" ("Action")
        vm.selectTopYear(2026)
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop }
        assertEquals("/api/top?year=2026", topPaths.last())

        vm.selectTopSeason("FALL")
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop }
        assertEquals("/api/top?year=2026&season=FALL", topPaths.last())

        vm.selectTopFormat("MOVIE")
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop }
        assertEquals("/api/top?year=2026&format=MOVIE&season=FALL", topPaths.last())

        vm.selectTopGenre("动作")
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop }
        assertEquals("Action", vm.uiState.value.topGenre)
        assertTrue(topPaths.last().contains("genre=Action"))

        // Switch back to 全站总榜 (year = null) -> clears topSeason while keeping format & genre
        vm.selectTopYear(null)
        runCurrent()
        awaitCondition { !vm.uiState.value.loadingTop }
        assertNull(vm.uiState.value.topYear)
        assertNull(vm.uiState.value.topSeason)
        assertFalse(topPaths.last().contains("season="))
        assertTrue(topPaths.last().contains("format=MOVIE"))
        assertTrue(topPaths.last().contains("genre=Action"))

        // View mode toggle
        vm.toggleTopViewMode()
        assertEquals(TopViewMode.GRID, vm.uiState.value.topViewMode)
    }

    private fun jsonResponse(body: String): MockResponse =
        MockResponse()
            .setResponseCode(200)
            .setBody(body)

    private fun TestScope.awaitCondition(
        timeoutMs: Long = 2_000L,
        condition: () -> Boolean,
    ) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (!condition()) {
            testScheduler.runCurrent()
            if (condition()) return
            if (System.currentTimeMillis() >= deadline) {
                fail("Timed out waiting for condition")
            }
            Thread.sleep(10)
        }
    }
}
