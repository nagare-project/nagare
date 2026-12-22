package com.nagare.app.ui.sources

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.NagareApiClient
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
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
class SourcesExtensionsViewModelTest {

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
                token = "test-sources-token",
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
    fun pluginToggleBundledAndConfigValidation() = runTest(testDispatcher) {
        val pluginEnabled = AtomicBoolean(false)
        val useBundledCalled = AtomicBoolean(false)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/source-plugin" -> jsonResponse(
                        pluginPayload(enabled = pluginEnabled.get(), bundledActive = useBundledCalled.get()),
                    )
                    path == "/api/sources" -> jsonResponse(sourcesPayload(mikanEnabled = true))
                    path == "/api/source-plugin/config" && method == "POST" -> {
                        val body = request.body.readUtf8()
                        if (body.contains("\"useBundled\":true")) {
                            assertFalse(body.contains("\"executable\""))
                            assertFalse(body.contains("\"root\""))
                            useBundledCalled.set(true)
                            pluginEnabled.set(true)
                        } else if (body.contains("\"enabled\":true")) {
                            pluginEnabled.set(true)
                        } else {
                            pluginEnabled.set(false)
                        }
                        jsonResponse(
                            pluginPayload(enabled = pluginEnabled.get(), bundledActive = useBundledCalled.get()),
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SourcesExtensionsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertFalse(vm.uiState.value.plugin?.config?.enabled ?: true)

        // Toggle plugin ON.
        vm.togglePluginEnabled(true)
        runCurrent()
        awaitCondition { !vm.uiState.value.savingPlugin && vm.uiState.value.plugin?.config?.enabled == true }
        assertEquals("已启用 Nagare Source", vm.uiState.value.toastMessage)

        // Adopt bundled plugin.
        vm.useBundledPlugin()
        runCurrent()
        awaitCondition { !vm.uiState.value.savingPlugin && vm.uiState.value.plugin?.bundled?.active == true }
        assertTrue(useBundledCalled.get())

        // Invalid path rejected locally without network call.
        vm.savePluginConfig(enabled = true, executable = "relative/bin", root = "/opt/root")
        assertEquals("插件可执行文件与仓库目录必须是本机绝对路径", vm.uiState.value.pluginError)

        // Valid custom config saves and invokes callback.
        var saved = false
        vm.savePluginConfig(enabled = false, executable = "/usr/local/bin/ns", root = "/opt/ns") {
            saved = true
        }
        runCurrent()
        awaitCondition { saved && !vm.uiState.value.savingPlugin }
        assertFalse(vm.uiState.value.plugin?.config?.enabled ?: true)
    }

    @Test
    fun saveAndSyncRemoteRulesValidatesHttpsAndSyncs() = runTest(testDispatcher) {
        val callSequence = CopyOnWriteArrayList<String>()
        val syncedUrl = CopyOnWriteArrayList<String>()

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                callSequence.add("$method $path")
                return when {
                    path == "/api/source-plugin" -> jsonResponse(pluginPayload(enabled = false, bundledActive = false))
                    path == "/api/sources" -> jsonResponse(
                        sourcesPayload(
                            mikanEnabled = true,
                            remoteUrl = syncedUrl.lastOrNull().orEmpty(),
                            loadedCount = if (syncedUrl.isEmpty()) 0 else 2,
                        ),
                    )
                    path == "/api/sources/config" && method == "POST" -> {
                        val body = request.body.readUtf8()
                        syncedUrl.add("https://rules.example.com/index.yaml")
                        assertTrue(body.contains("https://rules.example.com/index.yaml"))
                        jsonResponse(
                            """
                            {
                              "success": true,
                              "data": {
                                "remoteUrl": "https://rules.example.com/index.yaml",
                                "localDir": "",
                                "dir": "/data/rules",
                                "loaded": 0,
                                "errors": []
                              }
                            }
                            """.trimIndent(),
                        )
                    }
                    path == "/api/sources/sync" && method == "POST" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "added": 2,
                            "updated": 0,
                            "unchanged": 0,
                            "removed": 0,
                            "errors": []
                          }
                        }
                        """.trimIndent(),
                    )
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SourcesExtensionsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        // Non-HTTPS remote URL rejected before network call.
        vm.saveAndSyncRules("http://insecure.example.com/rules.yaml", "")
        assertEquals("规则仓库地址必须以 https:// 开头", vm.uiState.value.rulesActionError)
        assertFalse(callSequence.any { it.contains("/api/sources/config") })

        vm.saveAndSyncRules("https://rules.example.com/index.yaml", "")
        runCurrent()
        awaitCondition { !vm.uiState.value.syncingRules && vm.uiState.value.sourcesData?.rules?.loaded == 2 }

        assertEquals("同步完成 · 新增 2 / 更新 0 / 移除 0", vm.uiState.value.rulesActionMessage)
        assertNull(vm.uiState.value.rulesActionError)
        assertTrue(callSequence.contains("POST /api/sources/config"))
        assertTrue(callSequence.contains("POST /api/sources/sync"))
    }

    @Test
    fun sourceToggleAndSelfCheckUpdateRowState() = runTest(testDispatcher) {
        val mikanEnabled = AtomicBoolean(true)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/source-plugin" -> jsonResponse(pluginPayload(enabled = false, bundledActive = false))
                    path == "/api/sources" -> jsonResponse(sourcesPayload(mikanEnabled = mikanEnabled.get()))
                    path == "/api/sources/mikan/enabled" && method == "POST" -> {
                        val body = request.body.readUtf8()
                        mikanEnabled.set(body.contains("\"enabled\":true"))
                        jsonResponse("""{"success":true,"data":{}}""")
                    }
                    path == "/api/sources/mikan/selfcheck" && method == "POST" -> jsonResponse(
                        """
                        {
                          "success": true,
                          "data": {
                            "source": "mikan",
                            "state": "ok",
                            "count": 8,
                            "rawCount": 8,
                            "dropped": 0,
                            "latencyMs": 145
                          }
                        }
                        """.trimIndent(),
                    )
                    path == "/api/sources/broken/selfcheck" && method == "POST" -> MockResponse()
                        .setResponseCode(502)
                        .setBody("""{"success":false,"error":"规则解析超时"}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SourcesExtensionsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertTrue(vm.uiState.value.sourcesData?.sources?.first()?.enabled == true)

        vm.setSourceEnabled("mikan", false)
        runCurrent()
        awaitCondition {
            vm.uiState.value.togglingSourceId == null &&
                vm.uiState.value.sourcesData?.sources?.first()?.enabled == false
        }

        vm.selfCheckSource("mikan")
        runCurrent()
        awaitCondition { vm.uiState.value.selfChecks["mikan"] is SourceSelfCheckState.Done }
        val done = vm.uiState.value.selfChecks["mikan"] as SourceSelfCheckState.Done
        assertEquals("ok", done.outcome.state)
        assertEquals(8, done.outcome.count)
        assertEquals(145L, done.outcome.latencyMs)

        vm.selfCheckSource("broken")
        runCurrent()
        awaitCondition { vm.uiState.value.selfChecks["broken"] is SourceSelfCheckState.Error }
        val err = vm.uiState.value.selfChecks["broken"] as SourceSelfCheckState.Error
        assertEquals("规则解析超时", err.message)
    }

    @Test
    fun backend503ShowsDegradedStateAndRetryRecovers() = runTest(testDispatcher) {
        val engineReady = AtomicBoolean(false)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                if (!engineReady.get()) {
                    return MockResponse()
                        .setResponseCode(503)
                        .setBody("""{"success":false,"error":"来源与扩展引擎未启用"}""")
                }
                return when (request.path) {
                    "/api/source-plugin" -> jsonResponse(pluginPayload(enabled = true, bundledActive = false))
                    "/api/sources" -> jsonResponse(sourcesPayload(mikanEnabled = true))
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SourcesExtensionsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertTrue(vm.uiState.value.engineUnavailable)
        assertEquals("来源与扩展引擎未启用", vm.uiState.value.engineUnavailableMessage)

        engineReady.set(true)
        vm.refresh()
        runCurrent()
        awaitCondition { !vm.uiState.value.engineUnavailable && vm.uiState.value.sourcesData != null }

        assertNull(vm.uiState.value.error)
        assertTrue(vm.uiState.value.plugin?.config?.enabled == true)
    }

    @Test
    fun reloadSourcesAndReloadAndRefreshUpdateLoadedCount() = runTest(testDispatcher) {
        val loadedCount = java.util.concurrent.atomic.AtomicInteger(1)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                val method = request.method.orEmpty()
                return when {
                    path == "/api/source-plugin" -> jsonResponse(pluginPayload(enabled = true, bundledActive = false))
                    path == "/api/sources" -> jsonResponse(
                        sourcesPayload(mikanEnabled = true, loadedCount = loadedCount.get()),
                    )
                    path == "/api/sources/reload" && method == "POST" -> {
                        val next = loadedCount.incrementAndGet()
                        jsonResponse("""{"success":true,"data":{"loaded":$next,"errors":[]}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val vm = SourcesExtensionsViewModel(apiClient)
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }
        assertEquals(1, vm.uiState.value.sourcesData?.rules?.loaded)

        vm.reloadSources()
        runCurrent()
        awaitCondition { !vm.uiState.value.reloadingRules && vm.uiState.value.sourcesData?.rules?.loaded == 2 }
        assertEquals("已重新加载 2 条规则", vm.uiState.value.rulesActionMessage)

        vm.reloadAndRefresh()
        runCurrent()
        awaitCondition { !vm.uiState.value.reloadingRules && vm.uiState.value.sourcesData?.rules?.loaded == 3 }
        assertEquals("已重新加载 3 条规则", vm.uiState.value.rulesActionMessage)
    }

    private fun jsonResponse(body: String): MockResponse =
        MockResponse().setResponseCode(200).setBody(body)

    private fun pluginPayload(enabled: Boolean, bundledActive: Boolean): String =
        """
        {
          "success": true,
          "data": {
            "config": {
              "enabled": $enabled,
              "executable": ${if (enabled && !bundledActive) "\"/usr/local/bin/ns\"" else "null"},
              "root": ${if (enabled && !bundledActive) "\"/opt/ns\"" else "null"}
            },
            "status": {
              "phase": ${if (enabled) "\"ready\"" else "\"disabled\""},
              "manifest": {
                "id": "nagare-source",
                "name": "Nagare Source",
                "version": "0.4.0"
              }
            },
            "sources": [
              {
                "id": "mikan-bt",
                "name": "蜜柑计划",
                "kind": "bt",
                "version": "1.0.0",
                "enabled": true,
                "status": "healthy"
              }
            ],
            "bundled": {
              "executable": "/data/app/ns",
              "root": "/data/app/ns-root",
              "active": $bundledActive
            }
          }
        }
        """.trimIndent()

    private fun sourcesPayload(
        mikanEnabled: Boolean,
        remoteUrl: String = "",
        loadedCount: Int = 1,
    ): String =
        """
        {
          "success": true,
          "data": {
            "sources": [
              {
                "id": "mikan",
                "name": "Mikan Project",
                "homepage": "https://mikanani.me",
                "enabled": $mikanEnabled,
                "capabilities": {"seeders": true, "priority": 1},
                "hasSelfTest": true
              }
            ],
            "rules": {
              "remoteUrl": "$remoteUrl",
              "localDir": "",
              "dir": "/data/user/0/com.nagare.app/files/nagare/rules",
              "loaded": $loadedCount,
              "errors": [],
              "lastLoadedAt": 1792065600000,
              "lastSyncAt": 1792065600000
            }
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
