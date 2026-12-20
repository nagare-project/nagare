package com.nagare.app.ui.library

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.NagareApiClient
import java.util.concurrent.TimeUnit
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
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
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
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":true,"done":1,"total":3,"waiting":false}""",
                ),
            ),
        )
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":3,"total":3,"waiting":false}""",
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

            assertEquals(1, server.requestCount)
            assertEquals(true, vm.uiState.value.identify?.running)
            assertEquals(1, vm.uiState.value.identify?.done)
            assertEquals(3, vm.uiState.value.identify?.total)

            // Before pollRunningMs elapses, no extra request is fired.
            advanceTimeBy(1_999L)
            runCurrent()
            assertEquals(1, server.requestCount)

            // At pollRunningMs, background poll fires and finishes once running == false.
            advanceTimeBy(1L)
            runCurrent()
            awaitCondition { server.requestCount == 2 && vm.uiState.value.identify?.running == false }

            assertFalse(vm.hasActivePollJob)
            assertEquals(3, vm.uiState.value.identify?.done)

            // Advancing further must not trigger additional polling.
            advanceTimeBy(30_000L)
            runCurrent()
            assertEquals(2, server.requestCount)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun waitingPollsAtWaitingIntervalAndHonorsPollingActiveFlag() = runTest(testDispatcher) {
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":0,"total":0,"waiting":true}""",
                ),
            ),
        )
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":0,"total":0,"waiting":false}""",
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
            assertEquals(1, server.requestCount)
            assertEquals(true, vm.uiState.value.identify?.waiting)

            // Pause polling while backgrounded; advancing past pollWaitingMs must not poll.
            vm.setPollingActive(false)
            assertFalse(vm.hasActivePollJob)
            advanceTimeBy(10_000L)
            runCurrent()
            assertEquals(1, server.requestCount)

            // Resume polling; it reschedules with pollWaitingMs and stops once waiting == false.
            vm.setPollingActive(true)
            assertTrue(vm.hasActivePollJob)
            advanceTimeBy(4_999L)
            runCurrent()
            assertEquals(1, server.requestCount)

            advanceTimeBy(1L)
            runCurrent()
            awaitCondition { server.requestCount == 2 && vm.uiState.value.identify?.waiting == false }
            assertFalse(vm.hasActivePollJob)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun errorStatusPreservedAndRescanRetries() = runTest(testDispatcher) {
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":1,"total":4,"error":"animego 暂时不可用","waiting":false}""",
                ),
            ),
        )
        server.enqueue(
            jsonResponse(
                """{"success":true,"data":{"stats":{"videos":4,"clusters":1}}}""",
            ),
        )
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":true,"done":0,"total":4,"waiting":false}""",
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
            assertEquals(1, server.requestCount)

            // User triggers retry via rescan().
            vm.rescan()
            runCurrent()
            awaitCondition { !vm.uiState.value.rescanning && vm.uiState.value.identify?.running == true }

            assertEquals(3, server.requestCount)
            assertNull(vm.uiState.value.identify?.error)
            assertTrue(vm.hasActivePollJob)

            val req1 = server.takeRequest(1, TimeUnit.SECONDS)
            val req2 = server.takeRequest(1, TimeUnit.SECONDS)
            val req3 = server.takeRequest(1, TimeUnit.SECONDS)
            assertEquals("GET", req1?.method)
            assertEquals("/api/library", req1?.path)
            assertEquals("POST", req2?.method)
            assertEquals("/api/library/rescan", req2?.path)
            assertEquals("GET", req3?.method)
            assertEquals("/api/library", req3?.path)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun silentPollFailurePreservesExistingListAndRecovers() = runTest(testDispatcher) {
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":true,"done":1,"total":2,"waiting":false}""",
                ),
            ),
        )
        server.enqueue(
            MockResponse()
                .setResponseCode(500)
                .setBody("""{"success":false,"data":null,"error":"temporary server error"}"""),
        )
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":2,"total":2,"waiting":false}""",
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
            awaitCondition { server.requestCount == 2 && vm.hasActivePollJob }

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
            awaitCondition { server.requestCount == 3 && vm.uiState.value.identify?.running == false }

            assertFalse(vm.hasActivePollJob)
            assertEquals(2, vm.uiState.value.identify?.done)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun foregroundRefreshFailureWithExistingDataKeepsPollingActive() = runTest(testDispatcher) {
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":true,"done":1,"total":2,"waiting":false}""",
                ),
            ),
        )
        server.enqueue(
            MockResponse()
                .setResponseCode(500)
                .setBody("""{"success":false,"data":null,"error":"temporary foreground error"}"""),
        )
        server.enqueue(
            jsonResponse(
                libraryPayload(
                    identifyJson = """{"running":false,"done":2,"total":2,"waiting":false}""",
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
            awaitCondition { server.requestCount == 2 && vm.uiState.value.error != null }

            assertTrue(vm.hasActivePollJob)
            assertEquals(1, vm.uiState.value.folders.size)
            assertEquals(true, vm.uiState.value.identify?.running)

            // Scheduled poll recovers and completes.
            advanceTimeBy(2_000L)
            runCurrent()
            awaitCondition { server.requestCount == 3 && vm.uiState.value.identify?.running == false }

            assertNull(vm.uiState.value.error)
            assertFalse(vm.hasActivePollJob)
            assertEquals(2, vm.uiState.value.identify?.done)
        } finally {
            vm.setPollingActive(false)
        }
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
