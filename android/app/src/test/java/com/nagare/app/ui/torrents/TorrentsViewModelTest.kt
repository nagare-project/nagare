package com.nagare.app.ui.torrents

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.DownloadTask
import com.nagare.app.data.LibraryGroup
import com.nagare.app.data.LibraryItem
import com.nagare.app.data.NagareApiClient
import com.nagare.app.data.WorkAssociation
import com.nagare.app.data.WorkCluster
import com.nagare.app.data.WorkMatch
import java.util.Collections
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
class TorrentsViewModelTest {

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
                token = "test-torrents-token",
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
    fun etaFormattingCoversAllUnitsAndInvalidInputs() {
        assertEquals("", TorrentsViewModel.formatEta(0.0))
        assertEquals("", TorrentsViewModel.formatEta(-5.0))
        assertEquals("", TorrentsViewModel.formatEta(Double.NaN))
        assertEquals("", TorrentsViewModel.formatEta(Double.POSITIVE_INFINITY))
        assertEquals("剩余 45 秒", TorrentsViewModel.formatEta(44.2))
        assertEquals("剩余 2 分钟", TorrentsViewModel.formatEta(125.0))
        assertEquals("剩余 2 小时", TorrentsViewModel.formatEta(7200.0))
        assertEquals("剩余 2 小时 5 分", TorrentsViewModel.formatEta(7500.0))
        assertEquals("剩余 2 天", TorrentsViewModel.formatEta(172800.0))

        val activeTask = DownloadTask(
            id = "t1",
            title = "Test",
            state = "downloading",
            size = 1_000_000L,
            bytesDone = 400_000L,
            downRate = 100_000L,
        )
        assertEquals("剩余 6 秒", TorrentsViewModel.formatTaskEta(activeTask))

        val stalledTask = activeTask.copy(downRate = 0L)
        assertEquals("", TorrentsViewModel.formatTaskEta(stalledTask))
    }

    @Test
    fun matchClusterMatchesByFilePathAndNormalizedTitle() {
        val clusters = listOf(
            WorkCluster(
                clusterKey = "frieren-s1",
                title = "葬送的芙莉莲",
                cover = "/art/cap/frieren.jpg",
                matched = WorkMatch(anilistId = 154587, title = "葬送的芙莉莲"),
                groups = listOf(
                    LibraryGroup(
                        groupKey = "ani",
                        label = "ANi",
                        sortMode = "episode",
                        items = listOf(
                            LibraryItem(
                                fileId = "f1",
                                fileName = "[ANi] Sousou no Frieren - 01 [1080P].mp4",
                                kind = "main",
                            ),
                        ),
                    ),
                ),
            ),
            WorkCluster(
                clusterKey = "bocchi-s1",
                title = "孤独摇滚",
                cover = "/art/cap/bocchi.jpg",
                association = WorkAssociation(mode = "manual", anilistId = 130003, title = "孤独摇滚！"),
            ),
        )

        val fileMatched = TorrentsViewModel.matchCluster(
            task = DownloadTask(
                id = "d1",
                title = "unrelated-name",
                state = "done",
                paths = listOf("downloads/[ANi] Sousou no Frieren - 01 [1080P].mp4"),
            ),
            clusters = clusters,
        )
        assertNotNull(fileMatched)
        assertEquals("/art/cap/frieren.jpg", fileMatched?.cover)
        assertEquals(154587, fileMatched?.anilistId)
        assertEquals("frieren-s1", fileMatched?.clusterKey)

        val titleMatched = TorrentsViewModel.matchCluster(
            task = DownloadTask(
                id = "d2",
                title = "【喵萌奶茶屋】孤独摇滚！ [01-12][1080P]",
                state = "downloading",
            ),
            clusters = clusters,
        )
        assertNotNull(titleMatched)
        assertEquals("/art/cap/bocchi.jpg", titleMatched?.cover)
        assertEquals(130003, titleMatched?.anilistId)
        assertEquals("bocchi-s1", titleMatched?.clusterKey)

        val unmatched = TorrentsViewModel.matchCluster(
            task = DownloadTask(id = "d3", title = "完全不相关作品", state = "metadata"),
            clusters = clusters,
        )
        assertNull(unmatched)
    }

    @Test
    fun filterGroupsCountsAndFiltersTasksCorrectly() = runTest(testDispatcher) {
        installStandardDispatcher(
            downloadsJson = """
            {
              "dir": "/storage/dl",
              "downloads": [
                {"id":"1","title":"下载中任务","state":"downloading","size":1000,"bytesDone":500,"downRate":100,"peers":12},
                {"id":"2","title":"元数据任务","state":"metadata","peers":3},
                {"id":"3","title":"已完成任务","state":"done","size":2000,"bytesDone":2000},
                {"id":"4","title":"失败任务","state":"failed","error":"超时"}
              ]
            }
            """.trimIndent(),
        )

        val vm = TorrentsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertEquals(4, vm.uiState.value.allCount)
        assertEquals(2, vm.uiState.value.activeCount)
        assertEquals(1, vm.uiState.value.doneCount)
        assertEquals(listOf("1", "2", "3", "4"), vm.uiState.value.filteredDownloads.map { it.id })

        vm.selectFilter(DownloadFilter.ACTIVE)
        assertEquals(listOf("1", "2"), vm.uiState.value.filteredDownloads.map { it.id })

        vm.selectFilter(DownloadFilter.DONE)
        assertEquals(listOf("3"), vm.uiState.value.filteredDownloads.map { it.id })

        vm.selectFilter(DownloadFilter.ALL)
        assertEquals(4, vm.uiState.value.filteredDownloads.size)
    }

    @Test
    fun stopTorrentStreamAndRemoveDownloadAndUpdateDirWorkEndToEnd() = runTest(testDispatcher) {
        val streamActive = AtomicBoolean(true)
        val removed = AtomicBoolean(false)
        val currentDir = Collections.synchronizedList(mutableListOf("/storage/old"))
        var lastConfigBody = ""
        val stopCalls = AtomicInteger(0)
        val deleteCalls = AtomicInteger(0)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/torrent/status" -> {
                        if (streamActive.get()) {
                            jsonOk("""{"active":true,"phase":"streaming","name":"边下边播种子","fileName":"ep01.mkv","progress":0.34,"downRate":4800000,"upRate":612000,"peers":28}""")
                        } else {
                            jsonOk("""{"active":false,"phase":"idle"}""")
                        }
                    }
                    request.method == "POST" && path == "/api/torrent/stop" -> {
                        stopCalls.incrementAndGet()
                        streamActive.set(false)
                        jsonOk("""{"stopped":true}""")
                    }
                    request.method == "GET" && path == "/api/downloads" -> {
                        val listJson = if (removed.get()) {
                            "[]"
                        } else {
                            """[{"id":"dl-1","title":"待删种子","state":"downloading","size":1000,"bytesDone":200,"downRate":50}]"""
                        }
                        jsonOk("""{"dir":"${currentDir.last()}","downloads":$listJson}""")
                    }
                    request.method == "DELETE" && path == "/api/downloads/dl-1" -> {
                        deleteCalls.incrementAndGet()
                        removed.set(true)
                        jsonOk("""{"deleted":true}""")
                    }
                    request.method == "GET" && path == "/api/settings" -> {
                        jsonOk(settingsJson(downloadDir = currentDir.last()))
                    }
                    request.method == "POST" && path == "/api/torrent/config" -> {
                        lastConfigBody = request.body.readUtf8()
                        currentDir.add("/storage/new-anime")
                        jsonOk("""{"enabled":true,"seeding":true,"seedAfterDownload":true,"trackers":["udp://t.example"],"useDefaultTrackers":true,"portForwarding":false,"listenPort":6881,"downloadDir":"/storage/new-anime"}""")
                    }
                    request.method == "GET" && path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = TorrentsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertEquals(true, vm.uiState.value.torrentStatus?.active)
        assertEquals("/storage/old", vm.uiState.value.downloadDir)
        assertEquals(1, vm.uiState.value.downloads.size)

        // 1. Stop torrent stream
        vm.stopTorrentStream()
        runCurrent()
        awaitCondition { stopCalls.get() == 1 && !vm.uiState.value.stoppingStream }
        assertEquals(false, vm.uiState.value.torrentStatus?.active)

        // 2. Remove download
        vm.removeDownload("dl-1")
        runCurrent()
        awaitCondition { deleteCalls.get() == 1 && vm.uiState.value.removingIds.isEmpty() }
        assertTrue(vm.uiState.value.downloads.isEmpty())

        // 3. Reject blank directory
        vm.updateDownloadDir("   ")
        assertNotNull(vm.uiState.value.dirDialogError)

        // 4. Update download directory preserving existing TorrentSettings
        var dirUpdated = false
        vm.updateDownloadDir("/storage/new-anime") { dirUpdated = true }
        runCurrent()
        awaitCondition { dirUpdated && !vm.uiState.value.savingDownloadDir }

        assertTrue(lastConfigBody.contains(""""downloadDir":"/storage/new-anime""""))
        assertTrue(lastConfigBody.contains(""""seeding":true"""))
        assertTrue(lastConfigBody.contains(""""seedAfterDownload":true"""))
        assertTrue(lastConfigBody.contains(""""listenPort":6881"""))
        assertEquals("/storage/new-anime", vm.uiState.value.downloadDir)
        assertNull(vm.uiState.value.dirDialogError)
    }

    @Test
    fun lifecyclePollingHonorsActiveStateAndReports503Errors() = runTest(testDispatcher) {
        val statusCalls = AtomicInteger(0)
        val downloadsCalls = AtomicInteger(0)
        val fail503 = AtomicBoolean(false)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/torrent/status" -> {
                        statusCalls.incrementAndGet()
                        if (fail503.get()) {
                            jsonError(503, "磁力引擎未启动")
                        } else {
                            jsonOk("""{"active":false,"phase":"idle"}""")
                        }
                    }
                    "/api/downloads" -> {
                        downloadsCalls.incrementAndGet()
                        if (fail503.get()) {
                            jsonError(503, "磁力引擎未启动")
                        } else {
                            jsonOk("""{"dir":"/dl","downloads":[]}""")
                        }
                    }
                    "/api/settings" -> jsonOk(settingsJson(downloadDir = "/dl"))
                    "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    else -> jsonError(404, "unexpected")
                }
            }
        }

        val vm = TorrentsViewModel(
            apiClient = apiClient,
            statusPollMs = 1_500L,
            downloadsActivePollMs = 2_000L,
            downloadsIdlePollMs = 10_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading }
            assertEquals(1, statusCalls.get())
            assertEquals(1, downloadsCalls.get())

            // Start lifecycle polling
            vm.setPollingActive(true)
            assertTrue(vm.hasActiveStatusPollJob)
            assertTrue(vm.hasActiveDownloadsPollJob)

            // Status polls at 1.5s; idle downloads does not poll yet at 1.5s
            advanceTimeBy(1_500L)
            runCurrent()
            awaitCondition { statusCalls.get() == 2 }
            assertEquals(1, downloadsCalls.get())

            // Idle downloads polls at 10s
            advanceTimeBy(8_500L)
            runCurrent()
            awaitCondition { downloadsCalls.get() == 2 }

            // Pause stops polling
            vm.setPollingActive(false)
            assertFalse(vm.hasActiveStatusPollJob)
            assertFalse(vm.hasActiveDownloadsPollJob)
            val prevStatus = statusCalls.get()
            val prevDl = downloadsCalls.get()
            advanceTimeBy(15_000L)
            runCurrent()
            assertEquals(prevStatus, statusCalls.get())
            assertEquals(prevDl, downloadsCalls.get())

            // 503 engine error is surfaced on refresh
            fail503.set(true)
            vm.refresh()
            runCurrent()
            awaitCondition { statusCalls.get() > prevStatus && vm.uiState.value.torrentStatusError != null }
            assertTrue(vm.uiState.value.torrentStatusError?.contains("磁力引擎") == true)
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun seedingTaskUsesFastPollingAndStopSeedingReturnsToIdlePolling() = runTest(testDispatcher) {
        val seedingFlag = AtomicBoolean(true)
        val downloadsCalls = AtomicInteger(0)
        val stopSeedingCalls = AtomicInteger(0)
        val taskId = "2222333344445555666677778888999900001111"

        fun taskJson(): String = if (seedingFlag.get()) {
            """{"id":"$taskId","title":"Show 02","state":"done","phase":"done","size":524288000,"bytesDone":524288000,"peers":5,"seeding":true,"upRate":256000,"uploadedBytes":125829120,"canStopSeeding":true}"""
        } else {
            """{"id":"$taskId","title":"Show 02","state":"done","phase":"done","size":524288000,"bytesDone":524288000,"peers":0,"seeding":false,"upRate":0,"uploadedBytes":125829120,"canStopSeeding":false}"""
        }

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/torrent/status" ->
                        jsonOk("""{"active":false,"phase":"idle"}""")
                    request.method == "GET" && path == "/api/downloads" -> {
                        downloadsCalls.incrementAndGet()
                        jsonOk("""{"dir":"/dl","downloads":[${taskJson()}]}""")
                    }
                    request.method == "POST" && path == "/api/downloads/$taskId/stop-seeding" -> {
                        stopSeedingCalls.incrementAndGet()
                        seedingFlag.set(false)
                        jsonOk("""{"download":${taskJson()}}""")
                    }
                    request.method == "GET" && path == "/api/settings" -> jsonOk(settingsJson(downloadDir = "/dl"))
                    request.method == "GET" && path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = TorrentsViewModel(
            apiClient = apiClient,
            statusPollMs = 1_500L,
            downloadsActivePollMs = 2_000L,
            downloadsIdlePollMs = 10_000L,
        )
        try {
            runCurrent()
            awaitCondition { !vm.uiState.value.loading }
            assertEquals(1, downloadsCalls.get())
            assertEquals(0, vm.uiState.value.activeCount)
            assertEquals(1, vm.uiState.value.doneCount)
            assertEquals(0, vm.uiState.value.clearableDoneCount)
            assertFalse(TorrentsViewModel.isTaskActive(vm.uiState.value.downloads.single()))
            assertTrue(TorrentsViewModel.shouldFastPollDownloads(vm.uiState.value.downloads))

            vm.setPollingActive(true)
            advanceTimeBy(2_000L)
            runCurrent()
            awaitCondition { downloadsCalls.get() == 2 }

            vm.stopDownloadSeeding(taskId)
            runCurrent()
            awaitCondition { stopSeedingCalls.get() == 1 && vm.uiState.value.stoppingSeedingIds.isEmpty() }

            val stoppedTask = vm.uiState.value.downloads.single()
            assertFalse(stoppedTask.seeding)
            assertFalse(stoppedTask.canStopSeeding)
            assertEquals(0L, stoppedTask.upRate)
            assertEquals(125829120L, stoppedTask.uploadedBytes)
            assertEquals(1, vm.uiState.value.clearableDoneCount)
            assertFalse(TorrentsViewModel.shouldFastPollDownloads(vm.uiState.value.downloads))

            val callsAfterStop = downloadsCalls.get()
            advanceTimeBy(2_000L)
            runCurrent()
            assertEquals(callsAfterStop, downloadsCalls.get())

            advanceTimeBy(8_000L)
            runCurrent()
            awaitCondition { downloadsCalls.get() == callsAfterStop + 1 }
        } finally {
            vm.setPollingActive(false)
        }
    }

    @Test
    fun clearCompletedSkipsSeedingTasksAndRetainsFailedDeletes() = runTest(testDispatcher) {
        val deletedIds = Collections.synchronizedList(mutableListOf<String>())
        val deletedDone1 = AtomicBoolean(false)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/torrent/status" ->
                        jsonOk("""{"active":false,"phase":"idle"}""")
                    request.method == "GET" && path == "/api/downloads" -> {
                        val done1Json = if (deletedDone1.get()) {
                            ""
                        } else {
                            """{"id":"done-1","title":"Done 1","state":"done","phase":"done","seeding":false},"""
                        }
                        jsonOk(
                            """
                            {
                              "dir": "/dl",
                              "downloads": [
                                {"id":"done-seeding","title":"Seeding","state":"done","phase":"done","seeding":true,"canStopSeeding":true},
                                $done1Json
                                {"id":"done-2","title":"Done 2","state":"done","phase":"done","seeding":false},
                                {"id":"active-1","title":"Active","state":"downloading","phase":"downloading"}
                              ]
                            }
                            """.trimIndent(),
                        )
                    }
                    request.method == "DELETE" && path == "/api/downloads/done-1" -> {
                        deletedIds.add("done-1")
                        deletedDone1.set(true)
                        jsonOk("""{"deleted":true}""")
                    }
                    request.method == "DELETE" && path == "/api/downloads/done-2" -> {
                        deletedIds.add("done-2")
                        jsonError(500, "模拟删除失败")
                    }
                    request.method == "DELETE" -> {
                        deletedIds.add(path)
                        jsonError(500, "unexpected delete $path")
                    }
                    request.method == "GET" && path == "/api/settings" -> jsonOk(settingsJson(downloadDir = "/dl"))
                    request.method == "GET" && path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = TorrentsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }
        assertEquals(2, vm.uiState.value.clearableDoneCount)

        vm.clearCompleted()
        runCurrent()
        awaitCondition { !vm.uiState.value.clearingCompleted && vm.uiState.value.removingIds.isEmpty() }

        assertEquals(listOf("done-1", "done-2"), deletedIds)
        assertEquals(
            listOf("done-seeding", "done-2", "active-1"),
            vm.uiState.value.downloads.map { it.id },
        )
        assertEquals("已清空 1 条已完成记录，1 条失败", vm.uiState.value.toastMessage)
    }

    private fun installStandardDispatcher(downloadsJson: String) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/torrent/status" -> jsonOk("""{"active":false,"phase":"idle"}""")
                    "/api/downloads" -> jsonOk(downloadsJson)
                    "/api/settings" -> jsonOk(settingsJson(downloadDir = "/storage/dl"))
                    "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    else -> jsonError(404, "unexpected")
                }
            }
        }
    }

    private fun settingsJson(downloadDir: String): String =
        """
        {
          "version": "1.0.0",
          "platform": "android",
          "arch": "arm64",
          "dataDir": "/data",
          "logPath": "/data/nagare.log",
          "animego": {"loggedIn": false, "baseUrl": ""},
          "player": {"anime4k": "off"},
          "background": {"mode": "none"},
          "torrent": {
            "enabled": true,
            "seeding": true,
            "seedAfterDownload": true,
            "trackers": ["udp://t.example"],
            "useDefaultTrackers": true,
            "portForwarding": false,
            "listenPort": 6881,
            "downloadDir": "$downloadDir"
          }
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
