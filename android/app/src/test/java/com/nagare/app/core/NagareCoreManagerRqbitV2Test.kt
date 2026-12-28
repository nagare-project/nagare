package com.nagare.app.core

import java.nio.file.Files
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class NagareCoreManagerRqbitV2Test {
    private val json = Json { ignoreUnknownKeys = true }

    @Test
    fun startsRqbitV2InjectsLoopbackConfigAndStopsGoBeforeRust() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val events = CopyOnWriteArrayList<String>()
        var capturedCoreStartJson = ""
        var capturedRqbitStartJson = ""

        val fakeCore = object : CoreBridge {
            override fun start(configJson: String): String {
                events.add("core.start")
                capturedCoreStartJson = configJson
                return """{"ok":true,"endpoint":{"running":true,"baseUrl":"http://127.0.0.1:18080","token":"core-tok"}}"""
            }

            override fun suspend(): String = """{"ok":true}"""
            override fun resume(): String = """{"ok":true}"""
            override fun stop(): String {
                events.add("core.stop")
                return """{"ok":true}"""
            }

            override fun status(): String = """{"ok":true}"""
        }
        val fakeRqbit = object : RqbitV2Bridge {
            override fun start(configJson: String): String {
                events.add("rqbit.start")
                capturedRqbitStartJson = configJson
                val parsed = json.decodeFromString(RqbitV2StartupConfig.serializer(), configJson)
                return """{"ok":true,"handshake":{"protocol":1,"instance":"${parsed.instance}","port":43210,"build":"nagare-rqbit-v1"}}"""
            }

            override fun health(): String = """{"ok":true}"""
            override fun stop(): String {
                events.add("rqbit.stop")
                return """{"ok":true}"""
            }
        }
        val manager = NagareCoreManager(
            bridge = fakeCore,
            rqbitBridge = fakeRqbit,
            ioDispatcher = dispatcher,
            activityClient = object : TorrentActivityClient {
                override suspend fun fetchActivity(endpoint: CoreEndpoint): TorrentActivitySnapshot? = TorrentActivitySnapshot()
                override suspend fun stopActiveWork(endpoint: CoreEndpoint) = Unit
            },
            activityPollIntervalMs = 0L,
        )

        val dataDir = Files.createTempDirectory("nagare-data-").toFile()
        val cacheDir = Files.createTempDirectory("nagare-cache-").toFile()
        try {
            manager.startBlocking(
                CoreStartConfig(
                    dataDir = dataDir.absolutePath,
                    cacheDir = cacheDir.absolutePath,
                    version = "0.12.0",
                ),
            )
            runCurrent()

            val rqbitCfg = json.decodeFromString(RqbitV2StartupConfig.serializer(), capturedRqbitStartJson)
            val coreCfg = json.decodeFromString(CoreStartConfig.serializer(), capturedCoreStartJson)
            assertEquals("dual", coreCfg.btMode)
            assertEquals(43210, coreCfg.v2Port)
            assertEquals(rqbitCfg.instance, coreCfg.v2Instance)
            assertEquals(rqbitCfg.token, coreCfg.v2Token)
            assertTrue(coreCfg.v2Token.length >= 32)
            assertEquals(listOf("rqbit.start", "core.start"), events.toList())

            manager.stopBlocking()
            assertEquals(listOf("rqbit.start", "core.start", "core.stop", "rqbit.stop"), events.toList())
        } finally {
            dataDir.deleteRecursively()
            cacheDir.deleteRecursively()
        }
    }

    @Test
    fun fallsBackGracefullyWhenRqbitV2Unavailable() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        var capturedCoreStartJson = ""
        var rqbitStopCalled = false

        val fakeCore = object : CoreBridge {
            override fun start(configJson: String): String {
                capturedCoreStartJson = configJson
                return """{"ok":true,"endpoint":{"running":true,"baseUrl":"http://127.0.0.1:18080","token":"core-tok"}}"""
            }

            override fun suspend(): String = """{"ok":true}"""
            override fun resume(): String = """{"ok":true}"""
            override fun stop(): String = """{"ok":true}"""
            override fun status(): String = """{"ok":true}"""
        }
        val fakeRqbit = object : RqbitV2Bridge {
            override fun start(configJson: String): String = """{"ok":false,"error":"lib missing"}"""
            override fun health(): String = """{"ok":false}"""
            override fun stop(): String {
                rqbitStopCalled = true
                return """{"ok":true}"""
            }
        }
        val manager = NagareCoreManager(
            bridge = fakeCore,
            rqbitBridge = fakeRqbit,
            ioDispatcher = dispatcher,
            activityClient = object : TorrentActivityClient {
                override suspend fun fetchActivity(endpoint: CoreEndpoint): TorrentActivitySnapshot? = TorrentActivitySnapshot()
                override suspend fun stopActiveWork(endpoint: CoreEndpoint) = Unit
            },
            activityPollIntervalMs = 0L,
        )

        val dataDir = Files.createTempDirectory("nagare-data-").toFile()
        val cacheDir = Files.createTempDirectory("nagare-cache-").toFile()
        try {
            manager.startBlocking(
                CoreStartConfig(
                    dataDir = dataDir.absolutePath,
                    cacheDir = cacheDir.absolutePath,
                    version = "0.12.0",
                ),
            )
            runCurrent()

            val coreCfg = json.decodeFromString(CoreStartConfig.serializer(), capturedCoreStartJson)
            assertEquals(0, coreCfg.v2Port)
            assertEquals("", coreCfg.v2Token)
            assertTrue(manager.state.value is CoreState.Running)

            manager.stopBlocking()
            assertEquals(false, rqbitStopCalled)
        } finally {
            dataDir.deleteRecursively()
            cacheDir.deleteRecursively()
        }
    }
}
