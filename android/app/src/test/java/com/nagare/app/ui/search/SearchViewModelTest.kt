package com.nagare.app.ui.search

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.MagnetSearchItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SourceInfo
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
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
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class SearchViewModelTest {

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
                token = "test-search-token",
                running = true,
            ),
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
        Dispatchers.resetMain()
    }

    @Test
    fun searchModeFromKeyParsesCatalogAndMagnet() {
        assertEquals(SearchMode.MAGNET, SearchMode.fromKey("magnet"))
        assertEquals(SearchMode.MAGNET, SearchMode.fromKey("MAGNET"))
        assertEquals(SearchMode.CATALOG, SearchMode.fromKey("catalog"))
        assertEquals(SearchMode.CATALOG, SearchMode.fromKey(""))
        assertEquals(SearchMode.CATALOG, SearchMode.fromKey(null))
    }

    @Test
    fun filterAndSortMagnetsFiltersChsAnd1080pAndSortsByTimeOrName() {
        val olderChs1080 = MagnetSearchItem(
            title = "[ANi] 葬送的芙莉莲 - 01 [1080P][简中]",
            magnet = "magnet:?xt=urn:btih:111",
            size = "620 MB",
            date = "2026-10-01T10:00:00Z",
            source = "mikan",
            resolution = "1080P",
        )
        val newerChs1080 = MagnetSearchItem(
            title = "[LoliHouse] 爱丽丝 [WebRip 1080p HEVC][CHS]",
            magnet = "magnet:?xt=urn:btih:222",
            size = "710 MB",
            date = "2026-10-03 12:30:00",
            source = "dmhy",
        )
        val cht720 = MagnetSearchItem(
            title = "[Group] 繁日测试 [720P][CHT]",
            magnet = "magnet:?xt=urn:btih:333",
            size = "320 MB",
            date = "2026-10-05T08:00:00Z",
            source = "mikan",
            resolution = "720P",
        )
        val noDateChs720 = MagnetSearchItem(
            title = "[Sub] 简日合集 [720P][GB]",
            magnet = "magnet:?xt=urn:btih:444",
            size = "4.2 GB",
            date = null,
            source = "dmhy",
            resolution = "720P",
        )
        val all = listOf(olderChs1080, newerChs1080, cht720, noDateChs720)

        // Filter Simplified Chinese only
        val chsOnly = SearchViewModel.filterAndSortMagnets(
            all,
            MagnetFilterState(onlySimplifiedChinese = true),
        )
        assertEquals(listOf(olderChs1080, newerChs1080, noDateChs720), chsOnly)

        // Filter 1080P only
        val p1080Only = SearchViewModel.filterAndSortMagnets(
            all,
            MagnetFilterState(only1080p = true),
        )
        assertEquals(listOf(olderChs1080, newerChs1080), p1080Only)

        // Filter Simplified Chinese + 1080P + Sort by TIME descending
        val sortedByTime = SearchViewModel.filterAndSortMagnets(
            all,
            MagnetFilterState(
                onlySimplifiedChinese = true,
                only1080p = true,
                sortOrder = MagnetSortOrder.TIME,
            ),
        )
        assertEquals(listOf(newerChs1080, olderChs1080), sortedByTime)

        // Sort all by TIME places null date at the end
        val allSortedTime = SearchViewModel.filterAndSortMagnets(
            all,
            MagnetFilterState(sortOrder = MagnetSortOrder.TIME),
        )
        assertEquals(listOf(cht720, newerChs1080, olderChs1080, noDateChs720), allSortedTime)

        // Sort by NAME ascending
        val sortedByName = SearchViewModel.filterAndSortMagnets(
            all,
            MagnetFilterState(
                onlySimplifiedChinese = true,
                only1080p = true,
                sortOrder = MagnetSortOrder.NAME,
            ),
        )
        assertEquals(listOf(olderChs1080, newerChs1080), sortedByName)
    }

    @Test
    fun toggleSourceInListUpdatesOnlyMatchingSource() {
        val initial = listOf(
            SourceInfo(id = "mikan", name = "蜜柑计划", enabled = true),
            SourceInfo(id = "dmhy", name = "动漫花园", enabled = false),
        )
        val updated = SearchViewModel.toggleSourceInList(initial, id = "dmhy", enabled = true)

        assertTrue(updated[0].enabled)
        assertTrue(updated[1].enabled)
        assertFalse(initial[1].enabled)
    }

    @Test
    fun modeSwitchCarriesQueryAndDebouncesCatalogSearch() = runTest(testDispatcher) {
        val recordedPaths = CopyOnWriteArrayList<String>()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                recordedPaths.add(path)
                return when {
                    path.startsWith("/api/catalog/search") -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "query": "frieren",
                            "items": [
                              {"anilistId": 154587, "title": "葬送的芙莉莲", "titleRomaji": "Sousou no Frieren"}
                            ]
                          }
                        }
                        """.trimIndent(),
                    )
                    path == "/api/sources" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "sources": [
                              {"id": "mikan", "name": "蜜柑计划", "enabled": true}
                            ],
                            "rules": {"loaded": 1}
                          }
                        }
                        """.trimIndent(),
                    )
                    path == "/api/torrent/status" -> jsonResponse(
                        """{"success": true, "data": {"active": false, "phase": "idle"}}""",
                    )
                    path.startsWith("/api/search") -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "query": "frieren",
                            "items": [
                              {
                                "title": "[ANi] 葬送的芙莉莲 - 01 [1080P][简中]",
                                "magnet": "magnet:?xt=urn:btih:abc",
                                "size": "500 MB",
                                "source": "mikan",
                                "resolution": "1080P"
                              }
                            ],
                            "sources": [
                              {"source": "mikan", "state": "ok", "count": 1}
                            ]
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SearchViewModel(apiClient = apiClient, debounceMs = 300L)
        vm.onQueryChange("frieren")

        // Debounce has not elapsed yet
        advanceTimeBy(299L)
        runCurrent()
        assertTrue(recordedPaths.none { it.startsWith("/api/catalog/search") })

        // At 300ms catalog search fires
        advanceTimeBy(1L)
        runCurrent()
        awaitCondition { !vm.uiState.value.searchingCatalog && vm.uiState.value.catalogResults.size == 1 }
        assertEquals("葬送的芙莉莲", vm.uiState.value.catalogResults.first().title)

        // Switch to MAGNET mode: carries "frieren", loads sources + engine check + searches magnets
        vm.switchMode(SearchMode.MAGNET)
        runCurrent()
        awaitCondition {
            !vm.uiState.value.searchingMagnets &&
                vm.uiState.value.sources.isNotEmpty() &&
                vm.uiState.value.filteredMagnetItems.size == 1
        }

        assertEquals(SearchMode.MAGNET, vm.uiState.value.mode)
        assertEquals("frieren", vm.uiState.value.lastMagnetQuery)
        assertEquals("蜜柑计划", vm.uiState.value.sources.first().name)
        assertEquals(1, vm.uiState.value.sourceOutcomes.first().count)
        assertFalse(vm.uiState.value.torrentEngineUnavailable)
    }

    @Test
    fun toggleSourceUpdatesEnabledStateAndRerunsMagnetSearch() = runTest(testDispatcher) {
        val dmhyEnabled = AtomicBoolean(false)
        val magnetSearchCount = AtomicInteger(0)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/sources" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "sources": [
                              {"id": "mikan", "name": "蜜柑计划", "enabled": true},
                              {"id": "dmhy", "name": "动漫花园", "enabled": ${dmhyEnabled.get()}}
                            ],
                            "rules": {"loaded": 2}
                          }
                        }
                        """.trimIndent(),
                    )
                    path == "/api/torrent/status" -> jsonResponse(
                        """{"success": true, "data": {"active": false, "phase": "idle"}}""",
                    )
                    path == "/api/sources/dmhy/enabled" && request.method == "POST" -> {
                        val body = request.body.readUtf8()
                        dmhyEnabled.set(body.contains("true"))
                        jsonResponse("""{"success": true, "data": {}}""")
                    }
                    path.startsWith("/api/search") -> {
                        magnetSearchCount.incrementAndGet()
                        val itemsJson = if (dmhyEnabled.get()) {
                            """
                            [
                              {"title": "Mikan Item", "magnet": "magnet:?xt=urn:btih:1", "size": "400 MB", "source": "mikan"},
                              {"title": "DMHY Item", "magnet": "magnet:?xt=urn:btih:2", "size": "450 MB", "source": "dmhy"}
                            ]
                            """.trimIndent()
                        } else {
                            """
                            [
                              {"title": "Mikan Item", "magnet": "magnet:?xt=urn:btih:1", "size": "400 MB", "source": "mikan"}
                            ]
                            """.trimIndent()
                        }
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "query": "test",
                                "items": $itemsJson,
                                "sources": []
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SearchViewModel(apiClient = apiClient, initialQuery = "test", initialMode = "magnet")
        runCurrent()
        awaitCondition {
            !vm.uiState.value.searchingMagnets &&
                vm.uiState.value.sources.size == 2 &&
                vm.uiState.value.filteredMagnetItems.size == 1
        }
        assertFalse(vm.uiState.value.sources.first { it.id == "dmhy" }.enabled)

        // Toggle dmhy on -> calls POST /api/sources/dmhy/enabled and reruns /api/search
        vm.toggleSource("dmhy")
        runCurrent()
        awaitCondition {
            vm.uiState.value.togglingSourceId == null &&
                !vm.uiState.value.searchingMagnets &&
                vm.uiState.value.filteredMagnetItems.size == 2
        }

        assertTrue(vm.uiState.value.sources.first { it.id == "dmhy" }.enabled)
        assertEquals(2, magnetSearchCount.get())
    }

    @Test
    fun torrentSelectionCancelCallsStopAnd503MarksEngineUnavailable() = runTest(testDispatcher) {
        var stopCalled = false
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/sources" -> jsonResponse("""{"success": true, "data": {"sources": [], "rules": {}}}""")
                    path == "/api/torrent/status" -> MockResponse().setResponseCode(503).setBody(
                        """{"success": false, "data": null, "error": "torrent engine disabled"}""",
                    )
                    path == "/api/torrent/play" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "needSelection": true,
                            "files": [
                              {"index": 0, "name": "Ep01.mkv", "sizeBytes": 500000000, "episode": 1},
                              {"index": 1, "name": "Ep02.mkv", "sizeBytes": 510000000, "episode": 2}
                            ]
                          }
                        }
                        """.trimIndent(),
                    )
                    path == "/api/torrent/stop" -> {
                        stopCalled = true
                        jsonResponse("""{"success": true, "data": {}}""")
                    }
                    path == "/api/downloads" && request.method == "POST" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "download": {
                              "id": "dl-1",
                              "title": "Test Pack",
                              "state": "downloading"
                            }
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SearchViewModel(apiClient = apiClient, initialQuery = "", initialMode = "magnet")
        runCurrent()
        awaitCondition { vm.uiState.value.torrentEngineUnavailable }

        val item = MagnetSearchItem(
            title = "Test Pack",
            magnet = "magnet:?xt=urn:btih:pack",
            size = "1.0 GB",
            source = "mikan",
        )
        vm.playMagnet(item) { _, _, _, _ -> }
        runCurrent()
        awaitCondition { vm.uiState.value.pendingSelection != null }
        assertEquals(2, vm.uiState.value.pendingSelection?.files?.size)

        vm.cancelTorrentSelection()
        runCurrent()
        awaitCondition { stopCalled }
        assertNull(vm.uiState.value.pendingSelection)

        vm.downloadMagnet(item)
        runCurrent()
        awaitCondition { item.magnet in vm.uiState.value.downloadedMagnets }
        assertNotNull(vm.uiState.value.snackbarEvent)
        assertTrue(vm.uiState.value.snackbarEvent?.openTorrentsOnAction == true)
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
