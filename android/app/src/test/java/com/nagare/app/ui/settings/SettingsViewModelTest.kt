package com.nagare.app.ui.settings

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.profile.ProfileViewModel
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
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
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class SettingsViewModelTest {

    private lateinit var server: MockWebServer
    private lateinit var apiClient: NagareApiClient
    private lateinit var testDispatcher: TestDispatcher
    private lateinit var fakePrefs: FakePlaybackPreferences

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
                token = "test-settings-token",
                running = true,
            ),
        )
        fakePrefs = FakePlaybackPreferences()
    }

    @After
    fun tearDown() {
        server.shutdown()
        Dispatchers.resetMain()
    }

    @Test
    fun loginAndLogoutUpdateAccountState() = runTest(testDispatcher) {
        val loggedInFlag = AtomicBoolean(false)
        val requests = CopyOnWriteArrayList<Pair<String, String>>()

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                requests.add(method to path)
                return when {
                    path == "/api/settings" -> jsonResponse(settingsPayload(loggedIn = loggedInFlag.get()))
                    path == "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    path == "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    path == "/api/sources" -> jsonResponse(sourcesPayload())
                    path == "/api/animego/login" && method == "POST" -> {
                        loggedInFlag.set(true)
                        jsonResponse("""{"success":true,"data":{"user":{"email":"otaku@nagare.moe"}}}""")
                    }
                    path == "/api/animego/logout" && method == "POST" -> {
                        loggedInFlag.set(false)
                        jsonResponse("""{"success":true,"data":{}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertFalse(vm.uiState.value.loggedIn)
        assertNull(vm.uiState.value.userEmail)

        // Blank credentials should fail locally without hitting server.
        var callbackCount = 0
        vm.login("   ", "") { callbackCount++ }
        assertEquals(0, callbackCount)
        assertEquals("请输入邮箱和密码", vm.uiState.value.loginError)

        vm.login("otaku@nagare.moe", "secret-pass") { callbackCount++ }
        runCurrent()
        awaitCondition { vm.uiState.value.loggedIn && !vm.uiState.value.loggingIn }

        assertEquals(1, callbackCount)
        assertEquals("otaku@nagare.moe", vm.uiState.value.userEmail)
        assertNull(vm.uiState.value.loginError)

        vm.logout()
        runCurrent()
        awaitCondition { !vm.uiState.value.loggedIn }

        assertNull(vm.uiState.value.userEmail)
        assertTrue(requests.any { it.first == "POST" && it.second == "/api/animego/login" })
        assertTrue(requests.any { it.first == "POST" && it.second == "/api/animego/logout" })
    }

    @Test
    fun torrentConfigValidatesPortAndDirAndSavesWithRestartNotice() = runTest(testDispatcher) {
        val postedBody = CopyOnWriteArrayList<String>()

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/settings" -> jsonResponse(settingsPayload(loggedIn = true))
                    path == "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    path == "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    path == "/api/sources" -> jsonResponse(sourcesPayload())
                    path == "/api/torrent/config" && method == "POST" -> {
                        postedBody.add(request.body.readUtf8())
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "enabled": true,
                                "seeding": true,
                                "seedAfterDownload": true,
                                "trackers": ["udp://tracker.opentrackr.org:1337/announce"],
                                "useDefaultTrackers": false,
                                "defaultTrackers": ["udp://default.example:6969"],
                                "portForwarding": true,
                                "listenPort": 51413,
                                "cacheDir": "/data/cache/torrent",
                                "cacheBytes": 1048576,
                                "downloadDir": "/storage/emulated/0/AnimeDownloads",
                                "downloadDirIsDefault": false,
                                "restartRequired": true,
                                "rejectedTrackers": []
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        // Out-of-range port rejected locally.
        vm.saveTorrentConfig(
            downloadDir = "/storage/emulated/0/AnimeDownloads",
            seedAfterDownload = true,
            useDefaultTrackers = false,
            portForwarding = true,
            trackersText = "udp://tracker.opentrackr.org:1337/announce",
            listenPortText = "70000",
        )
        assertEquals(SettingsViewModel.PORT_VALIDATION_HINT, vm.uiState.value.torrentActionError)
        assertTrue(postedBody.isEmpty())

        // Non-absolute download directory rejected locally.
        vm.saveTorrentConfig(
            downloadDir = "relative/downloads",
            seedAfterDownload = true,
            useDefaultTrackers = false,
            portForwarding = true,
            trackersText = "udp://tracker.opentrackr.org:1337/announce",
            listenPortText = "51413",
        )
        assertNotNull(vm.uiState.value.torrentActionError)
        assertTrue(postedBody.isEmpty())

        var savedCallback = false
        vm.saveTorrentConfig(
            downloadDir = "/storage/emulated/0/AnimeDownloads",
            seedAfterDownload = true,
            useDefaultTrackers = false,
            portForwarding = true,
            trackersText = "  udp://tracker.opentrackr.org:1337/announce \n\n ",
            listenPortText = "51413",
            onSaved = { savedCallback = true },
        )
        runCurrent()
        awaitCondition { savedCallback && !vm.uiState.value.savingTorrentConfig }

        assertEquals(1, postedBody.size)
        assertTrue(postedBody[0].contains("51413"))
        assertTrue(postedBody[0].contains("/storage/emulated/0/AnimeDownloads"))
        assertTrue(postedBody[0].contains(""""seedAfterDownload":true"""))
        assertFalse(postedBody[0].contains(""""seeding":"""))
        assertEquals(true, vm.uiState.value.settings?.torrent?.restartRequired)
        assertEquals(true, vm.uiState.value.settings?.torrent?.seedAfterDownload)
        assertEquals(51413, vm.uiState.value.settings?.torrent?.listenPort)
        assertEquals("磁力配置已保存，重启后生效", vm.uiState.value.toastMessage)
    }

    @Test
    fun disablingSeedAfterDownloadPostsFalseAndUpdatesSettingsState() = runTest(testDispatcher) {
        val postedBody = CopyOnWriteArrayList<String>()

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/settings" -> jsonResponse(settingsPayload(loggedIn = false))
                    path == "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    path == "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    path == "/api/sources" -> jsonResponse(sourcesPayload())
                    path == "/api/torrent/config" && method == "POST" -> {
                        postedBody.add(request.body.readUtf8())
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "enabled": true,
                                "seeding": false,
                                "seedAfterDownload": false,
                                "trackers": [],
                                "useDefaultTrackers": true,
                                "defaultTrackers": ["udp://default.example:6969"],
                                "portForwarding": false,
                                "listenPort": 0,
                                "cacheDir": "/data/cache/torrent",
                                "cacheBytes": 0,
                                "downloadDir": "/storage/emulated/0/Download/nagare",
                                "downloadDirIsDefault": true,
                                "restartRequired": false,
                                "rejectedTrackers": []
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }
        assertEquals(true, vm.uiState.value.settings?.torrent?.seedAfterDownload)

        vm.saveTorrentConfig(
            downloadDir = "",
            seedAfterDownload = false,
            useDefaultTrackers = true,
            portForwarding = false,
            trackersText = "",
            listenPortText = "0",
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.savingTorrentConfig && vm.uiState.value.settings?.torrent?.seedAfterDownload == false }

        assertEquals(1, postedBody.size)
        assertTrue(postedBody[0].contains(""""seedAfterDownload":false"""))
        assertEquals(false, vm.uiState.value.settings?.torrent?.seedAfterDownload)
    }

    @Test
    fun torrent503UnavailableUpdatesReasonAndActionError() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when (path) {
                    "/api/settings" -> jsonResponse(settingsPayload(loggedIn = false))
                    "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    "/api/sources" -> jsonResponse(sourcesPayload())
                    "/api/torrent/config" -> MockResponse()
                        .setResponseCode(503)
                        .setBody("""{"success":false,"error":"磁力引擎未启用：端口被占用"}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.saveTorrentConfig(
            downloadDir = "",
            seedAfterDownload = false,
            useDefaultTrackers = true,
            portForwarding = false,
            trackersText = "",
            listenPortText = "0",
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.savingTorrentConfig && vm.uiState.value.torrentActionError != null }

        assertEquals("磁力引擎未启用：端口被占用", vm.uiState.value.torrentActionError)
        assertEquals("磁力引擎未启用：端口被占用", vm.uiState.value.torrentUnavailableReason)
    }

    @Test
    fun clearCoverCacheAndTorrentCacheUpdateByteCounts() = runTest(testDispatcher) {
        val coverBytes = AtomicInteger(8_388_608)
        val coverCount = AtomicInteger(24)
        val torrentCacheBytes = AtomicInteger(2_097_152)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/settings" -> jsonResponse(
                        settingsPayload(
                            loggedIn = false,
                            coverBytes = coverBytes.get().toLong(),
                            coverCount = coverCount.get(),
                            torrentCacheBytes = torrentCacheBytes.get().toLong(),
                        ),
                    )
                    path == "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    path == "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    path == "/api/sources" -> jsonResponse(sourcesPayload())
                    path == "/api/cover-cache/clear" && method == "POST" -> {
                        coverBytes.set(0)
                        coverCount.set(0)
                        jsonResponse("""{"success":true,"data":{"bytes":0,"count":0,"maxBytes":104857600,"skipped":0}}""")
                    }
                    path == "/api/torrent/cache/clear" && method == "POST" -> {
                        torrentCacheBytes.set(0)
                        jsonResponse("""{"success":true,"data":{"cacheBytes":0}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertEquals(8_388_608L, vm.uiState.value.settings?.coverCache?.bytes)
        assertEquals(2_097_152L, vm.uiState.value.settings?.torrent?.cacheBytes)

        vm.clearCoverCache()
        runCurrent()
        awaitCondition { !vm.uiState.value.clearingCoverCache && vm.uiState.value.settings?.coverCache?.bytes == 0L }
        assertEquals(0, vm.uiState.value.settings?.coverCache?.count)

        vm.clearTorrentCache()
        runCurrent()
        awaitCondition { !vm.uiState.value.clearingTorrentCache && vm.uiState.value.settings?.torrent?.cacheBytes == 0L }
        assertTrue(vm.uiState.value.toastMessage?.contains("已清理磁力缓存") == true)
    }

    @Test
    fun addAndRemoveFolderRefreshLibraryFolders() = runTest(testDispatcher) {
        val hasAddedFolder = AtomicBoolean(false)
        val removedFolder = AtomicBoolean(false)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/settings" -> jsonResponse(settingsPayload(loggedIn = false))
                    path == "/api/library" -> {
                        val folders = when {
                            removedFolder.get() -> "[]"
                            hasAddedFolder.get() -> """[{"id":"f-2","path":"/storage/emulated/0/Anime","addedAt":1700000000000}]"""
                            else -> """[{"id":"f-1","path":"/storage/emulated/0/Movies","addedAt":1700000000000}]"""
                        }
                        jsonResponse(libraryPayload(foldersJson = folders))
                    }
                    path == "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    path == "/api/sources" -> jsonResponse(sourcesPayload())
                    path == "/api/library/folders" && method == "POST" -> {
                        hasAddedFolder.set(true)
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "folder": {"id":"f-2","path":"/storage/emulated/0/Anime","addedAt":1700000000000},
                                "stats": {"videos":12,"clusters":2}
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    path == "/api/library/folders/f-2" && method == "DELETE" -> {
                        removedFolder.set(true)
                        jsonResponse("""{"success":true,"data":{}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }
        assertEquals(1, vm.uiState.value.folders.size)
        assertEquals("f-1", vm.uiState.value.folders[0].id)

        vm.addFolder("/storage/emulated/0/Anime")
        runCurrent()
        awaitCondition { !vm.uiState.value.addingFolder && vm.uiState.value.folders.any { it.id == "f-2" } }
        assertEquals("已添加目录，扫描到 12 个视频", vm.uiState.value.toastMessage)

        vm.removeFolder("f-2")
        runCurrent()
        awaitCondition { vm.uiState.value.folders.isEmpty() }
        assertEquals("已移除媒体目录", vm.uiState.value.toastMessage)
    }

    @Test
    fun playbackPreferencesMatchProfileViewModelConstants() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when (path) {
                    "/api/settings" -> jsonResponse(settingsPayload(loggedIn = false))
                    "/api/library" -> jsonResponse(libraryPayload(foldersJson = "[]"))
                    "/api/source-plugin" -> jsonResponse(sourcePluginPayload())
                    "/api/sources" -> jsonResponse(sourcesPayload())
                    "/api/mobile/danmaku/visible" -> jsonResponse("""{"success":true,"data":{"visible":false}}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        assertEquals("nagare_mobile_prefs", ProfileViewModel.PREFS_NAME)
        assertEquals("default_danmaku_enabled", ProfileViewModel.KEY_DEFAULT_DANMAKU)
        assertEquals("default_playback_speed", ProfileViewModel.KEY_DEFAULT_SPEED)

        val vm = SettingsViewModel(apiClient, fakePrefs)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.setDefaultDanmakuEnabled(false)
        vm.setDefaultPlaybackSpeed(1.5f)
        runCurrent()

        assertFalse(vm.uiState.value.defaultDanmakuEnabled)
        assertFalse(fakePrefs.getDefaultDanmakuEnabled())
        assertEquals(1.5f, vm.uiState.value.defaultPlaybackSpeed, 0.001f)
        assertEquals(1.5f, fakePrefs.getDefaultPlaybackSpeed(), 0.001f)
    }

    private class FakePlaybackPreferences : PlaybackPreferences {
        private var danmaku = true
        private var speed = 1.0f

        override fun getDefaultDanmakuEnabled(): Boolean = danmaku
        override fun setDefaultDanmakuEnabled(enabled: Boolean) {
            danmaku = enabled
        }

        override fun getDefaultPlaybackSpeed(): Float = speed
        override fun setDefaultPlaybackSpeed(speed: Float) {
            this.speed = speed
        }
    }

    private fun jsonResponse(body: String): MockResponse =
        MockResponse().setResponseCode(200).setBody(body)

    private fun settingsPayload(
        loggedIn: Boolean,
        coverBytes: Long = 4_194_304L,
        coverCount: Int = 12,
        torrentCacheBytes: Long = 2_097_152L,
    ): String =
        """
        {
          "success": true,
          "data": {
            "version": "1.2.0",
            "platform": "android",
            "arch": "arm64",
            "dataDir": "/data/user/0/com.nagare.app/files/nagare",
            "logPath": "/data/user/0/com.nagare.app/files/nagare/nagare.log",
            "animego": {
              "loggedIn": $loggedIn,
              "baseUrl": "https://animego.me",
              "email": ${if (loggedIn) "\"otaku@nagare.moe\"" else "null"}
            },
            "player": {"anime4k": "off"},
            "background": {"mode": "none"},
            "coverCache": {"bytes": $coverBytes, "count": $coverCount, "maxBytes": 104857600},
            "torrent": {
              "enabled": true,
              "seeding": false,
              "seedAfterDownload": true,
              "trackers": [],
              "useDefaultTrackers": true,
              "defaultTrackers": ["udp://default.example:6969"],
              "portForwarding": false,
              "listenPort": 0,
              "cacheDir": "/data/cache/torrent",
              "cacheBytes": $torrentCacheBytes,
              "downloadDir": "/storage/emulated/0/Download/nagare",
              "downloadDirIsDefault": true,
              "restartRequired": false,
              "rejectedTrackers": []
            }
          }
        }
        """.trimIndent()

    private fun libraryPayload(foldersJson: String): String =
        """
        {
          "success": true,
          "data": {
            "folders": $foldersJson,
            "clusters": [],
            "continueWatching": []
          }
        }
        """.trimIndent()

    private fun sourcePluginPayload(): String =
        """
        {
          "success": true,
          "data": {
            "config": {"enabled": true},
            "status": {"phase": "ready"},
            "sources": []
          }
        }
        """.trimIndent()

    private fun sourcesPayload(): String =
        """
        {
          "success": true,
          "data": {
            "sources": [
              {"id":"mikan","name":"Mikan","enabled":true,"hasSelfTest":true}
            ],
            "rules": {"remoteUrl":"","localDir":"","dir":"/data/rules","loaded":1,"errors":[]}
          }
        }
        """.trimIndent()

    private fun TestScope.awaitCondition(
        timeoutMs: Long = 5_000L,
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
