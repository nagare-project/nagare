package com.nagare.app.ui.profile

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.ListEntry
import com.nagare.app.data.NagareApiClient
import java.util.Collections
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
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
class ProfileViewModelTest {

    private lateinit var server: MockWebServer
    private lateinit var apiClient: NagareApiClient
    private lateinit var testDispatcher: TestDispatcher

    private val fixedNowMs = 1_792_100_000_000L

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
                token = "test-profile-token",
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
    fun playerPrefsConstantsArePreserved() {
        assertEquals("nagare_mobile_prefs", ProfileViewModel.PREFS_NAME)
        assertEquals("default_playback_speed", ProfileViewModel.KEY_DEFAULT_SPEED)
        assertEquals("default_danmaku_enabled", ProfileViewModel.KEY_DEFAULT_DANMAKU)
    }

    @Test
    fun fourStateFilterMatchesBackendEnumAndLegacyAliases() {
        val entries = listOf(
            entry(anilistId = 1, status = "watching"),
            entry(anilistId = 2, status = "current"),
            entry(anilistId = 3, status = "plan_to_watch"),
            entry(anilistId = 4, status = "planned"),
            entry(anilistId = 5, status = "planning"),
            entry(anilistId = 6, status = "completed"),
            entry(anilistId = 7, status = "dropped"),
            entry(anilistId = 8, status = "paused"),
        )

        assertEquals(2, ProfileViewModel.countEntriesForTab(entries, WatchlistTab.WATCHING))
        assertEquals(listOf(1, 2), ProfileViewModel.filterEntriesForTab(entries, WatchlistTab.WATCHING).map { it.anilistId })

        assertEquals(3, ProfileViewModel.countEntriesForTab(entries, WatchlistTab.PLANNED))
        assertEquals(listOf(3, 4, 5), ProfileViewModel.filterEntriesForTab(entries, WatchlistTab.PLANNED).map { it.anilistId })

        assertEquals(1, ProfileViewModel.countEntriesForTab(entries, WatchlistTab.COMPLETED))
        assertEquals(listOf(6), ProfileViewModel.filterEntriesForTab(entries, WatchlistTab.COMPLETED).map { it.anilistId })

        assertEquals(2, ProfileViewModel.countEntriesForTab(entries, WatchlistTab.DROPPED))
        assertEquals(listOf(7, 8), ProfileViewModel.filterEntriesForTab(entries, WatchlistTab.DROPPED).map { it.anilistId })

        assertEquals("plan_to_watch", WatchlistTab.PLANNED.status)
    }

    @Test
    fun stepEpisodeAdvancesAndMarksCompletedOnTotalEpisodes() = runTest(testDispatcher) {
        val saveCalls = AtomicInteger(0)
        val capturedBodies = Collections.synchronizedList(mutableListOf<String>())

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/settings" -> jsonOk(settingsJson(loggedIn = true))
                    request.method == "GET" && path == "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 101,
                              "status": "watching",
                              "currentEpisode": 10,
                              "score": 9,
                              "lastWatchedAt": 1792090000,
                              "media": {"anilistId": 101, "title": "某十二集番", "episodes": 12, "status": "RELEASING"}
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    request.method == "GET" && path == "/api/downloads" -> jsonOk("""{"downloads":[],"dir":"/dl"}""")
                    request.method == "GET" && path == "/api/torrent/status" -> jsonOk("""{"active":false,"phase":"idle"}""")
                    request.method == "GET" && path == "/api/sources" -> jsonOk("""{"sources":[],"rules":{}}""")
                    request.method == "POST" && path == "/api/lists/101" -> {
                        val count = saveCalls.incrementAndGet()
                        val body = request.body.readUtf8()
                        capturedBodies.add(body)
                        val ep = if (count == 1) 11 else 12
                        val status = if (count == 1) "watching" else "completed"
                        jsonOk(
                            """
                            {
                              "anilistId": 101,
                              "status": "$status",
                              "currentEpisode": $ep,
                              "score": 9,
                              "lastWatchedAt": 1792099999,
                              "media": {"anilistId": 101, "title": "某十二集番", "episodes": 12, "status": "RELEASING"}
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val initialEntry = vm.uiState.value.watchlistEntries.first()
        // First +1 ep -> 11/12, stays watching
        vm.stepEpisode(initialEntry)
        runCurrent()
        awaitCondition { vm.uiState.value.steppingIds.isEmpty() && vm.uiState.value.watchlistEntries.first().currentEpisode == 11 }

        assertTrue(capturedBodies[0].contains(""""status":"watching""""))
        assertTrue(capturedBodies[0].contains(""""currentEpisode":11"""))
        assertEquals("watching", vm.uiState.value.watchlistEntries.first().status)

        // Second +1 ep -> 12/12, auto-marked completed
        val updatedEntry = vm.uiState.value.watchlistEntries.first()
        vm.stepEpisode(updatedEntry)
        runCurrent()
        awaitCondition { vm.uiState.value.steppingIds.isEmpty() && vm.uiState.value.watchlistEntries.first().currentEpisode == 12 }

        assertEquals(2, saveCalls.get())
        assertTrue(capturedBodies[1].contains(""""status":"completed""""))
        assertTrue(capturedBodies[1].contains(""""currentEpisode":12"""))
        assertEquals("completed", vm.uiState.value.watchlistEntries.first().status)
        assertTrue(vm.uiState.value.toastMessage?.contains("标为看过") == true)
    }

    @Test
    fun stepEpisodeBlocksDuplicateClicksWhileInFlight() = runTest(testDispatcher) {
        val saveCalls = AtomicInteger(0)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/settings" -> jsonOk(settingsJson(loggedIn = true))
                    path == "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 102,
                              "status": "watching",
                              "currentEpisode": 3,
                              "media": {"anilistId": 102, "title": "防连点测试", "episodes": 12}
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    path == "/api/downloads" -> jsonOk("""{"downloads":[],"dir":"/dl"}""")
                    path == "/api/torrent/status" -> jsonOk("""{"active":false,"phase":"idle"}""")
                    path == "/api/sources" -> jsonOk("""{"sources":[],"rules":{}}""")
                    path == "/api/lists/102" -> {
                        saveCalls.incrementAndGet()
                        MockResponse()
                            .setResponseCode(200)
                            .setBodyDelay(150, TimeUnit.MILLISECONDS)
                            .setBody(
                                """
                                {
                                  "success": true,
                                  "data": {
                                    "anilistId": 102,
                                    "status": "watching",
                                    "currentEpisode": 4,
                                    "media": {"anilistId": 102, "title": "防连点测试", "episodes": 12}
                                  }
                                }
                                """.trimIndent(),
                            )
                    }
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val target = vm.uiState.value.watchlistEntries.first()
        vm.stepEpisode(target)
        // Second click immediately while in flight must be ignored.
        vm.stepEpisode(target)
        runCurrent()
        awaitCondition { vm.uiState.value.steppingIds.isEmpty() && vm.uiState.value.watchlistEntries.first().currentEpisode == 4 }

        assertEquals(1, saveCalls.get())
    }

    @Test
    fun watchlistEditorSaveAndDeleteUpdateListAndUseBackendStatus() = runTest(testDispatcher) {
        val requests = Collections.synchronizedList(mutableListOf<Pair<String, String>>())
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                val body = request.body.readUtf8()
                requests.add("${request.method} $path" to body)
                return when {
                    request.method == "GET" && path == "/api/settings" -> jsonOk(settingsJson(loggedIn = true))
                    request.method == "GET" && path == "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 300,
                              "status": "watching",
                              "currentEpisode": 2,
                              "score": 8,
                              "media": {"anilistId": 300, "title": "编辑器测试番", "episodes": 12}
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    request.method == "GET" && path == "/api/downloads" -> jsonOk("""{"downloads":[],"dir":"/dl"}""")
                    request.method == "GET" && path == "/api/torrent/status" -> jsonOk("""{"active":false,"phase":"idle"}""")
                    request.method == "GET" && path == "/api/sources" -> jsonOk("""{"sources":[],"rules":{}}""")
                    request.method == "POST" && path == "/api/lists/300" -> jsonOk(
                        """
                        {
                          "anilistId": 300,
                          "status": "plan_to_watch",
                          "currentEpisode": 5,
                          "score": 10,
                          "media": {"anilistId": 300, "title": "编辑器测试番", "episodes": 12}
                        }
                        """.trimIndent(),
                    )
                    request.method == "DELETE" && path == "/api/lists/300" -> jsonOk("""{"deleted":true}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        var savedCallback = false
        vm.saveWatchlistEntry(
            anilistId = 300,
            status = "plan_to_watch",
            currentEpisode = 5,
            score = 10,
            onSaved = { savedCallback = true },
        )
        runCurrent()
        awaitCondition { savedCallback && vm.uiState.value.savingWatchlistId == null }

        val saveReq = requests.first { it.first == "POST /api/lists/300" }
        assertTrue(saveReq.second.contains(""""status":"plan_to_watch""""))
        assertTrue(saveReq.second.contains(""""currentEpisode":5"""))
        assertTrue(saveReq.second.contains(""""score":10"""))
        assertEquals("plan_to_watch", vm.uiState.value.watchlistEntries.first().status)
        assertEquals(5, vm.uiState.value.watchlistEntries.first().currentEpisode)
        assertEquals(10, vm.uiState.value.watchlistEntries.first().score)

        var removedCallback = false
        vm.removeWatchlistEntry(300) { removedCallback = true }
        runCurrent()
        awaitCondition { removedCallback && vm.uiState.value.savingWatchlistId == null }

        assertTrue(requests.any { it.first == "DELETE /api/lists/300" })
        assertTrue(vm.uiState.value.watchlistEntries.isEmpty())
    }

    @Test
    fun probesReturning503DegradeSilentlyWithoutBlockingProfile() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/settings" -> jsonOk(settingsJson(loggedIn = true))
                    "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 500,
                              "status": "watching",
                              "currentEpisode": 1,
                              "media": {"anilistId": 500, "title": "降级测试番", "episodes": 12}
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    "/api/downloads" -> jsonError(503, "torrent engine unavailable")
                    "/api/torrent/status" -> jsonError(503, "torrent engine unavailable")
                    "/api/sources" -> jsonError(503, "sources unavailable")
                    else -> jsonError(404, "unexpected")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val state = vm.uiState.value
        assertNull(state.error)
        assertTrue(state.loggedIn)
        assertEquals("tester@nagare.app", state.userEmail)
        assertEquals(1, state.watchlistEntries.size)
        assertEquals(0, state.activeDownloadCount)
        assertEquals(0, state.activeTorrentStreamCount)
        assertEquals(0, state.totalActiveTransferCount)
        assertNull(state.enabledSourcesCount)
    }

    @Test
    fun activeTransfersAndEnabledSourcesPopulateBadgeCounts() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/settings" -> jsonOk(settingsJson(loggedIn = false))
                    "/api/lists" -> jsonOk("""{"loggedIn":false,"entries":[]}""")
                    "/api/downloads" -> jsonOk(
                        """
                        {
                          "dir": "/dl",
                          "downloads": [
                            {"id":"d1","title":"A","state":"downloading","bytesDone":10},
                            {"id":"d2","title":"B","state":"metadata","bytesDone":0},
                            {"id":"d3","title":"C","state":"done","bytesDone":100}
                          ]
                        }
                        """.trimIndent(),
                    )
                    "/api/torrent/status" -> jsonOk("""{"active":true,"phase":"streaming","name":"Stream"}""")
                    "/api/sources" -> jsonOk(
                        """
                        {
                          "sources": [
                            {"id":"s1","name":"Mikan","enabled":true},
                            {"id":"s2","name":"DMHY","enabled":false},
                            {"id":"s3","name":"Nyaa","enabled":true}
                          ],
                          "rules": {}
                        }
                        """.trimIndent(),
                    )
                    else -> jsonError(404, "unexpected")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val state = vm.uiState.value
        assertFalse(state.loggedIn)
        assertEquals(2, state.activeDownloadCount)
        assertEquals(1, state.activeTorrentStreamCount)
        assertEquals(3, state.totalActiveTransferCount)
        assertEquals(2, state.enabledSourcesCount)
    }

    @Test
    fun stepEpisodePreservesCoverAndMetadataWhenSaveResponseOmitsMediaDetails() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/settings" -> jsonOk(settingsJson(loggedIn = true))
                    request.method == "GET" && path == "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 202,
                              "status": "watching",
                              "currentEpisode": 3,
                              "score": 8,
                              "lastWatchedAt": 1792090000,
                              "media": {
                                "anilistId": 202,
                                "title": "葬送的芙莉莲",
                                "cover": "/api/art?src=cover202",
                                "banner": "/api/art?src=banner202",
                                "episodes": 28,
                                "season": "FALL",
                                "year": 2023,
                                "status": "FINISHED"
                              }
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    request.method == "GET" && path == "/api/downloads" -> jsonOk("""{"downloads":[],"dir":"/dl"}""")
                    request.method == "GET" && path == "/api/torrent/status" -> jsonOk("""{"active":false,"phase":"idle"}""")
                    request.method == "GET" && path == "/api/sources" -> jsonOk("""{"sources":[],"rules":{}}""")
                    request.method == "POST" && path == "/api/lists/202" -> jsonOk(
                        """
                        {
                          "anilistId": 202,
                          "status": "watching",
                          "currentEpisode": 4,
                          "score": 8,
                          "media": {
                            "anilistId": 202,
                            "title": ""
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = ProfileViewModel(apiClient = apiClient, prefs = null, clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.stepEpisode(vm.uiState.value.watchlistEntries.first())
        runCurrent()
        awaitCondition { vm.uiState.value.steppingIds.isEmpty() && vm.uiState.value.watchlistEntries.first().currentEpisode == 4 }

        val updated = vm.uiState.value.watchlistEntries.first()
        assertEquals(4, updated.currentEpisode)
        assertEquals("葬送的芙莉莲", updated.media.title)
        assertEquals("/api/art?src=cover202", updated.media.cover)
        assertEquals("/api/art?src=banner202", updated.media.banner)
        assertEquals(28, updated.media.episodes)
        assertEquals("FALL", updated.media.season)
        assertEquals(2023, updated.media.year)
        assertEquals("FINISHED", updated.media.status)
    }

    private fun entry(anilistId: Int, status: String) = ListEntry(
        anilistId = anilistId,
        status = status,
        currentEpisode = 1,
        media = AnimeDetailResponse(anilistId = anilistId, title = "Title $anilistId"),
    )

    private fun settingsJson(loggedIn: Boolean): String =
        """
        {
          "version": "1.0.0",
          "platform": "android",
          "arch": "arm64",
          "dataDir": "/data",
          "logPath": "/data/nagare.log",
          "animego": {
            "loggedIn": $loggedIn,
            "baseUrl": "https://example.test",
            "email": ${if (loggedIn) "\"tester@nagare.app\"" else "null"}
          },
          "player": {"anime4k": "off"},
          "background": {"mode": "none"}
        }
        """.trimIndent()

    private fun jsonOk(dataJson: String): MockResponse =
        MockResponse()
            .setResponseCode(200)
            .setBody("""{"success":true,"data":$dataJson}""")

    private fun jsonError(status: Int, message: String): MockResponse =
        MockResponse()
            .setResponseCode(status)
            .setBody("""{"success":false,"data":null,"error":"$message"}""")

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
