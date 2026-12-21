package com.nagare.app.ui.library

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.SyncRetryResponse
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.ConcurrentLinkedQueue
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
class LibraryViewModelTest {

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
                token = "test-library-token",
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
    fun runningPollsUntilCompleteAndStops() = runTest(testDispatcher) {
        val tracker = installQueuedDispatcher(
            libraryResponses = listOf(
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":true,"done":1,"total":3,"waiting":false}""",
                    ),
                ),
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":3,"total":3,"waiting":false}""",
                    ),
                ),
            ),
        )

        val vm = LibraryViewModel(
            apiClient = apiClient,
            pollRunningMs = 2_000L,
            pollWaitingMs = 5_000L,
            pollErrorMs = 15_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.hasActivePollJob }

            assertEquals(1, tracker.libraryRequestCount.get())
            assertEquals(true, vm.uiState.value.identify?.running)
            assertEquals(1, vm.uiState.value.identify?.done)
            assertEquals(3, vm.uiState.value.identify?.total)

            // Before pollRunningMs elapses, no extra request is fired.
            advanceTimeBy(1_999L)
            runCurrent()
            assertEquals(1, tracker.libraryRequestCount.get())

            // At pollRunningMs, background poll fires and finishes once running == false.
            advanceTimeBy(1L)
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 2 && vm.uiState.value.identify?.running == false }

            assertFalse(vm.hasActivePollJob)
            assertEquals(3, vm.uiState.value.identify?.done)

            // Advancing further must not trigger additional polling.
            advanceTimeBy(30_000L)
            runCurrent()
            assertEquals(2, tracker.libraryRequestCount.get())
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun waitingPollsAtWaitingIntervalAndHonorsPollingActiveFlag() = runTest(testDispatcher) {
        val tracker = installQueuedDispatcher(
            libraryResponses = listOf(
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":0,"total":0,"waiting":true}""",
                    ),
                ),
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":0,"total":0,"waiting":false}""",
                    ),
                ),
            ),
        )

        val vm = LibraryViewModel(
            apiClient = apiClient,
            pollRunningMs = 2_000L,
            pollWaitingMs = 5_000L,
            pollErrorMs = 15_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.hasActivePollJob }
            assertEquals(1, tracker.libraryRequestCount.get())
            assertEquals(true, vm.uiState.value.identify?.waiting)

            // Pause polling while backgrounded; advancing past pollWaitingMs must not poll.
            vm.setPollingActive(false)
            assertFalse(vm.hasActivePollJob)
            advanceTimeBy(10_000L)
            runCurrent()
            assertEquals(1, tracker.libraryRequestCount.get())

            // Resume polling; it reschedules with pollWaitingMs and stops once waiting == false.
            vm.setPollingActive(true)
            assertTrue(vm.hasActivePollJob)
            advanceTimeBy(4_999L)
            runCurrent()
            assertEquals(1, tracker.libraryRequestCount.get())

            advanceTimeBy(1L)
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 2 && vm.uiState.value.identify?.waiting == false }
            assertFalse(vm.hasActivePollJob)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun errorStatusPreservedAndRescanRetries() = runTest(testDispatcher) {
        val tracker = installQueuedDispatcher(
            libraryResponses = listOf(
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":1,"total":4,"error":"animego 暂时不可用","waiting":false}""",
                    ),
                ),
                jsonResponse(
                    """{"success":true,"data":{"stats":{"videos":4,"clusters":1}}}""",
                ),
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":true,"done":0,"total":4,"waiting":false}""",
                    ),
                ),
            ),
        )

        val vm = LibraryViewModel(
            apiClient = apiClient,
            pollRunningMs = 2_000L,
            pollWaitingMs = 5_000L,
            pollErrorMs = 15_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.hasActivePollJob }

            assertNull(vm.uiState.value.error)
            assertEquals("animego 暂时不可用", vm.uiState.value.identify?.error)
            assertFalse(vm.uiState.value.identify?.running == true)

            // Error polling interval is 15_000ms, not 2_000ms or 5_000ms.
            advanceTimeBy(14_999L)
            runCurrent()
            assertEquals(1, tracker.libraryRequestCount.get())

            // User triggers retry via rescan().
            vm.rescan()
            runCurrent()
            awaitCondition { !vm.uiState.value.rescanning && vm.uiState.value.identify?.running == true }

            assertEquals(3, tracker.libraryRequestCount.get())
            assertNull(vm.uiState.value.identify?.error)
            assertTrue(vm.hasActivePollJob)

            assertEquals("GET" to "/api/library", tracker.nonStatusRequests[0])
            assertEquals("POST" to "/api/library/rescan", tracker.nonStatusRequests[1])
            assertEquals("GET" to "/api/library", tracker.nonStatusRequests[2])
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun silentPollFailurePreservesExistingListAndRecovers() = runTest(testDispatcher) {
        val tracker = installQueuedDispatcher(
            libraryResponses = listOf(
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":true,"done":1,"total":2,"waiting":false}""",
                    ),
                ),
                MockResponse()
                    .setResponseCode(500)
                    .setBody("""{"success":false,"data":null,"error":"temporary server error"}"""),
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":2,"total":2,"waiting":false}""",
                    ),
                ),
            ),
        )

        val vm = LibraryViewModel(
            apiClient = apiClient,
            pollRunningMs = 2_000L,
            pollWaitingMs = 5_000L,
            pollErrorMs = 15_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.hasActivePollJob }

            assertEquals(1, vm.uiState.value.folders.size)
            assertEquals(1, vm.uiState.value.matchedClusters.size)
            assertEquals("葬送的芙莉莲", vm.uiState.value.matchedClusters.first().title)

            // Trigger silent background poll that fails with HTTP 500.
            advanceTimeBy(2_000L)
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 2 && vm.hasActivePollJob }

            val stateAfterFailure = vm.uiState.value
            assertFalse(stateAfterFailure.loading)
            assertNull(stateAfterFailure.error)
            assertEquals(1, stateAfterFailure.folders.size)
            assertEquals(1, stateAfterFailure.matchedClusters.size)
            assertEquals("葬送的芙莉莲", stateAfterFailure.matchedClusters.first().title)
            assertEquals(true, stateAfterFailure.identify?.running)
            assertEquals(1, stateAfterFailure.identify?.done)

            // Next silent poll succeeds and stops polling.
            advanceTimeBy(2_000L)
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 3 && vm.uiState.value.identify?.running == false }

            assertFalse(vm.hasActivePollJob)
            assertEquals(2, vm.uiState.value.identify?.done)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun foregroundRefreshFailureWithExistingDataKeepsPollingActive() = runTest(testDispatcher) {
        val tracker = installQueuedDispatcher(
            libraryResponses = listOf(
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":true,"done":1,"total":2,"waiting":false}""",
                    ),
                ),
                MockResponse()
                    .setResponseCode(500)
                    .setBody("""{"success":false,"data":null,"error":"temporary foreground error"}"""),
                jsonResponse(
                    libraryPayload(
                        identifyJson = """{"running":false,"done":2,"total":2,"waiting":false}""",
                    ),
                ),
            ),
        )

        val vm = LibraryViewModel(
            apiClient = apiClient,
            pollRunningMs = 2_000L,
            pollWaitingMs = 5_000L,
            pollErrorMs = 15_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.hasActivePollJob }

            // Trigger foreground refresh that fails while existing data and identify are present.
            vm.refresh()
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 2 && vm.uiState.value.error != null }

            assertTrue(vm.hasActivePollJob)
            assertEquals(1, vm.uiState.value.folders.size)
            assertEquals(true, vm.uiState.value.identify?.running)

            // Scheduled poll recovers and completes.
            advanceTimeBy(2_000L)
            runCurrent()
            awaitCondition { tracker.libraryRequestCount.get() == 3 && vm.uiState.value.identify?.running == false }

            assertNull(vm.uiState.value.error)
            assertFalse(vm.hasActivePollJob)
            assertEquals(2, vm.uiState.value.identify?.done)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun syncFailureBannerLoadsConcurrentlyAndRetrySyncRefreshesState() = runTest(testDispatcher) {
        val statusCalls = AtomicInteger(0)
        val retryCalls = AtomicInteger(0)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/library" -> jsonResponse(
                        libraryPayload(
                            identifyJson = """{"running":false,"done":1,"total":1,"waiting":false}""",
                        ),
                    )
                    "/api/player/status" -> {
                        val callNum = statusCalls.incrementAndGet()
                        if (callNum == 1) {
                            jsonResponse(
                                """
                                {
                                  "success": true,
                                  "data": {
                                    "playing": false,
                                    "sync": {
                                      "state": "failed",
                                      "title": "葬送的芙莉莲",
                                      "episode": 1,
                                      "reason": "账号服务暂时连不上",
                                      "recovery": "点「重试」现在补记",
                                      "pending": 2
                                    }
                                  }
                                }
                                """.trimIndent(),
                            )
                        } else {
                            jsonResponse("""{"success":true,"data":{"playing":false}}""")
                        }
                    }
                    "/api/player/sync/retry" -> {
                        retryCalls.incrementAndGet()
                        jsonResponse("""{"success":true,"data":{"synced":2,"remaining":0}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = LibraryViewModel(apiClient = apiClient)
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading && vm.uiState.value.syncFailure != null }

            assertEquals(2, vm.uiState.value.syncFailure?.pending)
            assertEquals("账号服务暂时连不上", vm.uiState.value.syncFailure?.reason)

            vm.retrySync()
            runCurrent()
            awaitCondition {
                retryCalls.get() == 1 &&
                    statusCalls.get() >= 2 &&
                    !vm.uiState.value.retryingSync &&
                    vm.uiState.value.syncFailure == null &&
                    vm.uiState.value.toastMessage != null
            }

            assertTrue(vm.uiState.value.toastMessage!!.contains("2"))
            assertTrue(statusCalls.get() >= 2)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun playerStatusFailureDoesNotBlockLibraryLoading() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/library" -> jsonResponse(
                        libraryPayload(
                            identifyJson = """{"running":false,"done":1,"total":1,"waiting":false}""",
                        ),
                    )
                    "/api/player/status" -> MockResponse()
                        .setResponseCode(500)
                        .setBody("""{"success":false,"data":null,"error":"player status unavailable"}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = LibraryViewModel(apiClient = apiClient)
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading }

            assertNull(vm.uiState.value.error)
            assertNull(vm.uiState.value.syncFailure)
            assertEquals(1, vm.uiState.value.matchedClusters.size)
            assertEquals("葬送的芙莉莲", vm.uiState.value.matchedClusters.first().title)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun unmatchedClustersAutoExpandWhenAllUnmatchedAndRefreshAfterAssociation() = runTest(testDispatcher) {
        val associated = AtomicInteger(0)
        var lastAssocBody: String? = null
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/player/status" -> jsonResponse("""{"success":true,"data":{"playing":false}}""")
                    "/api/library/association" -> {
                        lastAssocBody = request.body.readUtf8()
                        associated.incrementAndGet()
                        jsonResponse(
                            """{"success":true,"data":{"association":{"mode":"manual","anilistId":130003,"title":"孤独摇滚！","setAt":1792065600000}}}""",
                        )
                    }
                    "/api/library" -> {
                        val clustersJson = if (associated.get() == 0) {
                            """
                            [
                              {
                                "clusterKey": "bocchi-raw",
                                "title": "[ANi] 孤独摇滚！ - 01-12 [1080P]",
                                "confidence": 0.42,
                                "episodeCount": 12,
                                "groups": []
                              }
                            ]
                            """.trimIndent()
                        } else {
                            """
                            [
                              {
                                "clusterKey": "bocchi-raw",
                                "title": "[ANi] 孤独摇滚！ - 01-12 [1080P]",
                                "confidence": 0.42,
                                "episodeCount": 12,
                                "association": {
                                  "mode": "manual",
                                  "anilistId": 130003,
                                  "title": "孤独摇滚！",
                                  "setAt": 1792065600000
                                },
                                "groups": []
                              }
                            ]
                            """.trimIndent()
                        }
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "folders": [{"id":"folder-1","path":"/anime","addedAt":1700000000000}],
                                "clusters": $clustersJson,
                                "continueWatching": [],
                                "scannedAt": 1700000001000
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = LibraryViewModel(apiClient = apiClient)
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading }

            // All clusters unmatched -> unmatched section defaults to expanded.
            assertTrue(vm.uiState.value.matchedClusters.isEmpty())
            assertEquals(1, vm.uiState.value.unmatchedClusters.size)
            assertTrue(vm.uiState.value.unmatchedExpanded)

            // User manually binds via AssociateWorkSheet -> LibraryViewModel refreshes.
            val assoc = apiClient.setAssociation(
                clusterKey = "bocchi-raw",
                mode = "manual",
                anilistId = 130003,
            )
            assertEquals("manual", assoc?.mode)
            assertNotNull(lastAssocBody)
            assertTrue(lastAssocBody!!.contains("\"clusterKey\":\"bocchi-raw\""))

            vm.refresh()
            runCurrent()
            awaitCondition { vm.uiState.value.matchedClusters.size == 1 }

            assertEquals(1, vm.uiState.value.matchedClusters.size)
            assertTrue(vm.uiState.value.unmatchedClusters.isEmpty())
            assertEquals(130003, vm.uiState.value.matchedClusters.first().association?.anilistId)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun noneAssociationRemainsInGridAndDismissSyncedElsewhereRefreshes() = runTest(testDispatcher) {
        val dismissed = AtomicInteger(0)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/player/status" -> jsonResponse("""{"success":true,"data":{"playing":false}}""")
                    "/api/library/association/dismiss-synced" -> {
                        dismissed.incrementAndGet()
                        jsonResponse("""{"success":true,"data":{"association":{"mode":"manual","anilistId":154587,"title":"葬送的芙莉莲","setAt":1}}}""")
                    }
                    "/api/library" -> {
                        val syncedJson = if (dismissed.get() == 0) {
                            """[{"anilistId":22,"title":"误认作品","episodes":[1,2]}]"""
                        } else {
                            """[]"""
                        }
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "folders": [{"id":"folder-1","path":"/anime","addedAt":1700000000000}],
                                "clusters": [
                                  {
                                    "clusterKey": "personal-clip",
                                    "title": "个人录像",
                                    "confidence": 0.2,
                                    "episodeCount": 2,
                                    "association": {"mode": "none", "setAt": 100},
                                    "groups": []
                                  },
                                  {
                                    "clusterKey": "frieren-s1",
                                    "title": "葬送的芙莉莲",
                                    "confidence": 0.95,
                                    "episodeCount": 28,
                                    "association": {
                                      "mode": "manual",
                                      "anilistId": 154587,
                                      "title": "葬送的芙莉莲",
                                      "setAt": 100,
                                      "syncedElsewhere": $syncedJson
                                    },
                                    "groups": []
                                  },
                                  {
                                    "clusterKey": "unknown-raw",
                                    "title": "未知番剧",
                                    "confidence": 0.5,
                                    "episodeCount": 3,
                                    "groups": []
                                  }
                                ],
                                "continueWatching": []
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = LibraryViewModel(apiClient = apiClient)
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading }

            // mode == "none" counts as decided and stays in matchedClusters; matched is non-empty so unmatched collapses.
            assertEquals(2, vm.uiState.value.matchedClusters.size)
            assertEquals(1, vm.uiState.value.unmatchedClusters.size)
            assertFalse(vm.uiState.value.unmatchedExpanded)

            vm.toggleUnmatchedExpanded()
            assertTrue(vm.uiState.value.unmatchedExpanded)

            vm.dismissSyncedElsewhere("frieren-s1", 22)
            runCurrent()
            awaitCondition {
                dismissed.get() == 1 &&
                    vm.uiState.value.dismissingSyncedKey == null &&
                    vm.uiState.value.matchedClusters[1].association?.syncedElsewhere?.isEmpty() == true
            }

            // Explicit user expansion preference preserved across refresh.
            assertTrue(vm.uiState.value.unmatchedExpanded)
            assertEquals("已忽略同步冲突提示", vm.uiState.value.toastMessage)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun cleanClusterSearchQueryStripsFansubTagsEpisodesAndTechnicalNoise() {
        assertEquals(
            "葬送的芙莉莲",
            cleanClusterSearchQuery("[ANi] 葬送的芙莉莲 - 01 [1080P][Baha][WEB-DL][CHT]"),
        )
        assertEquals(
            "孤独摇滚！",
            cleanClusterSearchQuery("【喵萌奶茶屋】孤独摇滚！ [1080p][简繁内封]"),
        )
        assertEquals(
            "Sousou no Frieren",
            cleanClusterSearchQuery("Sousou.no.Frieren.S01.1080p.WEB-DL.x265"),
        )
        assertEquals(
            "某科学的超电磁炮",
            cleanClusterSearchQuery("某科学的超电磁炮 第01-24集 (BDRip 1080p HEVC)"),
        )
        assertEquals(
            "[1080p]",
            cleanClusterSearchQuery("[1080p]"),
        )
        val overlong = "番".repeat(80)
        assertEquals(64, cleanClusterSearchQuery(overlong).codePointCount(0, cleanClusterSearchQuery(overlong).length))
    }

    @Test
    fun formatSyncRetryMessageFormatsCountsAndReason() {
        assertEquals(
            "已补记 2 集，已全部同步到账号",
            LibraryViewModel.formatSyncRetryMessage(SyncRetryResponse(synced = 2, remaining = 0)),
        )
        assertEquals(
            "已补记 1 集，剩余 3 集待同步",
            LibraryViewModel.formatSyncRetryMessage(SyncRetryResponse(synced = 1, remaining = 3)),
        )
        assertEquals(
            "已补记 1 集，剩余 1 集未同步：账号服务限流中",
            LibraryViewModel.formatSyncRetryMessage(
                SyncRetryResponse(synced = 1, remaining = 1, reason = "账号服务限流中"),
            ),
        )
    }

    private class RequestTracker {
        val libraryRequestCount = AtomicInteger(0)
        val nonStatusRequests = CopyOnWriteArrayList<Pair<String, String>>()
    }

    private fun installQueuedDispatcher(
        libraryResponses: List<MockResponse>,
        playerStatusResponse: MockResponse = jsonResponse("""{"success":true,"data":{"playing":false}}"""),
    ): RequestTracker {
        val queue = ConcurrentLinkedQueue(libraryResponses)
        val tracker = RequestTracker()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                if (path == "/api/player/status") {
                    return playerStatusResponse.clone()
                }
                tracker.nonStatusRequests.add(request.method.orEmpty() to path)
                if (path == "/api/library" || path == "/api/library/rescan") {
                    tracker.libraryRequestCount.incrementAndGet()
                }
                return queue.poll() ?: MockResponse().setResponseCode(500)
            }
        }
        return tracker
    }

    private fun jsonResponse(body: String): MockResponse =
        MockResponse()
            .setResponseCode(200)
            .setBody(body)

    private fun libraryPayload(identifyJson: String): String =
        """
        {
          "success": true,
          "data": {
            "folders": [
              {
                "id": "folder-1",
                "path": "/storage/emulated/0/Movies/Anime",
                "addedAt": 1700000000000
              }
            ],
            "clusters": [
              {
                "clusterKey": "frieren-s1",
                "title": "葬送的芙莉莲",
                "confidence": 0.98,
                "episodeCount": 28,
                "matched": {
                  "anilistId": 154587,
                  "title": "葬送的芙莉莲"
                },
                "groups": []
              }
            ],
            "continueWatching": [],
            "scannedAt": 1700000001000,
            "identify": $identifyJson
          }
        }
        """.trimIndent()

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
