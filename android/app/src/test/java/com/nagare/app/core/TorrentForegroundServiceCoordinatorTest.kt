package com.nagare.app.core

import android.app.Notification
import android.content.ContextWrapper
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class TorrentForegroundServiceCoordinatorTest {

    @Test
    fun idleOnStopSuspendsImmediatelyWithoutStartingService() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onStop()

        val st = coordinator.currentState()
        assertTrue(st.inBackground)
        assertFalse(st.pendingSuspend)
        assertTrue(st.coreSuspended)
        assertFalse(st.serviceRunning)
        assertNull(st.activeMode)
        assertEquals(1, actions.suspendCalls)
        assertEquals(0, actions.startServiceCalls.size)
        assertEquals(0, actions.stopServiceCalls)
    }

    @Test
    fun activeStreamOnStopDefersSuspendAndStartsMediaPlaybackService() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(
            TorrentActivitySnapshot(
                streamingActive = true,
                activeTitle = "葬送的芙莉莲 第01集",
            ),
        )
        coordinator.onStop()

        val st = coordinator.currentState()
        assertTrue(st.inBackground)
        assertTrue(st.pendingSuspend)
        assertFalse(st.coreSuspended)
        assertTrue(st.serviceRunning)
        assertEquals(TorrentForegroundMode.MEDIA_PLAYBACK, st.activeMode)
        assertEquals(0, actions.suspendCalls)
        assertEquals(listOf(TorrentForegroundMode.MEDIA_PLAYBACK), actions.startServiceCalls)
    }

    @Test
    fun activeDownloadOnStopDefersSuspendAndStartsDataSyncService() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(
            TorrentActivitySnapshot(
                downloadingActive = true,
                activeTitle = "孤独摇滚 合集",
                downloadCount = 1,
            ),
        )
        coordinator.onStop()

        val st = coordinator.currentState()
        assertTrue(st.inBackground)
        assertTrue(st.pendingSuspend)
        assertFalse(st.coreSuspended)
        assertTrue(st.serviceRunning)
        assertEquals(TorrentForegroundMode.DATA_SYNC, st.activeMode)
        assertEquals(0, actions.suspendCalls)
        assertEquals(listOf(TorrentForegroundMode.DATA_SYNC), actions.startServiceCalls)
    }

    @Test
    fun combinedStreamAndDownloadTransitionsModeCleanly() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(
            TorrentActivitySnapshot(
                downloadingActive = true,
                activeTitle = "DL 1",
                downloadCount = 1,
            ),
        )
        assertEquals(TorrentForegroundMode.DATA_SYNC, coordinator.currentState().activeMode)

        coordinator.onActivityChanged(
            TorrentActivitySnapshot(
                streamingActive = true,
                downloadingActive = true,
                activeTitle = "Stream 1",
                downloadCount = 1,
            ),
        )
        assertEquals(
            TorrentForegroundMode.MEDIA_PLAYBACK_AND_DATA_SYNC,
            coordinator.currentState().activeMode,
        )
        assertEquals(
            listOf(
                TorrentForegroundMode.DATA_SYNC,
                TorrentForegroundMode.MEDIA_PLAYBACK_AND_DATA_SYNC,
            ),
            actions.startServiceCalls,
        )
    }

    @Test
    fun activityEndingWhileInBackgroundStopsServiceAndExecutesDeferredSuspendOnce() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP01"))
        coordinator.onStop()
        assertEquals(0, actions.suspendCalls)
        assertTrue(coordinator.currentState().serviceRunning)

        coordinator.onActivityChanged(TorrentActivitySnapshot())

        val st = coordinator.currentState()
        assertFalse(st.serviceRunning)
        assertNull(st.activeMode)
        assertFalse(st.pendingSuspend)
        assertTrue(st.coreSuspended)
        assertEquals(1, actions.stopServiceCalls)
        assertEquals(1, actions.suspendCalls)

        // Subsequent idle updates remain idempotent.
        coordinator.onActivityChanged(TorrentActivitySnapshot())
        assertEquals(1, actions.stopServiceCalls)
        assertEquals(1, actions.suspendCalls)
    }

    @Test
    fun returningToForegroundWhileActiveCancelsDeferredSuspendWithoutSpuriousCalls() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP02"))
        coordinator.onStop()
        assertTrue(coordinator.currentState().pendingSuspend)
        assertEquals(0, actions.suspendCalls)

        coordinator.onStart()

        val st = coordinator.currentState()
        assertFalse(st.inBackground)
        assertFalse(st.pendingSuspend)
        assertFalse(st.coreSuspended)
        assertTrue(st.serviceRunning)
        assertEquals(0, actions.suspendCalls)
        assertEquals(0, actions.resumeCalls)
        assertEquals(0, actions.stopServiceCalls)
    }

    @Test
    fun returningToForegroundAfterSuspendResumesCore() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onStop()
        assertTrue(coordinator.currentState().coreSuspended)
        assertEquals(1, actions.suspendCalls)

        coordinator.onStart()
        assertFalse(coordinator.currentState().coreSuspended)
        assertEquals(1, actions.resumeCalls)
    }

    @Test
    fun notificationStopActionWhileInBackgroundStopsWorkServiceAndSuspends() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP03"))
        coordinator.onStop()
        assertEquals(0, actions.suspendCalls)

        coordinator.onNotificationStopAction()

        val st = coordinator.currentState()
        assertFalse(st.activity.isActive)
        assertFalse(st.serviceRunning)
        assertFalse(st.pendingSuspend)
        assertTrue(st.coreSuspended)
        assertEquals(1, actions.stopWorkCalls)
        assertEquals(1, actions.stopServiceCalls)
        assertEquals(1, actions.suspendCalls)
    }

    @Test
    fun notificationStopActionWhileInForegroundStopsWorkAndServiceWithoutSuspending() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(TorrentActivitySnapshot(downloadingActive = true, activeTitle = "DL", downloadCount = 1))
        coordinator.onNotificationStopAction()

        val st = coordinator.currentState()
        assertFalse(st.activity.isActive)
        assertFalse(st.serviceRunning)
        assertFalse(st.coreSuspended)
        assertEquals(1, actions.stopWorkCalls)
        assertEquals(1, actions.stopServiceCalls)
        assertEquals(0, actions.suspendCalls)
    }

    @Test
    fun android15OnTimeoutWhileInBackgroundGracefullyStopsWorkServiceAndSuspends() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        coordinator.onActivityChanged(
            TorrentActivitySnapshot(
                downloadingActive = true,
                activeTitle = "Long Batch",
                downloadCount = 2,
            ),
        )
        coordinator.onStop()
        assertEquals(0, actions.suspendCalls)

        coordinator.onServiceTimeout(startId = 9, fgsType = 1)

        val st = coordinator.currentState()
        assertFalse(st.activity.isActive)
        assertFalse(st.serviceRunning)
        assertFalse(st.pendingSuspend)
        assertTrue(st.coreSuspended)
        assertEquals(1, actions.stopWorkCalls)
        assertEquals(1, actions.stopServiceCalls)
        assertEquals(1, actions.suspendCalls)
    }

    @Test
    fun repeatedLifecycleEventsAndDuplicateNotificationsAreIdempotent() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(actions)

        // Repeated onStop while idle -> single suspend.
        coordinator.onStop()
        coordinator.onStop()
        assertEquals(1, actions.suspendCalls)
        assertEquals(0, actions.startServiceCalls.size)

        // Repeated onStart -> single resume.
        coordinator.onStart()
        coordinator.onStart()
        assertEquals(1, actions.resumeCalls)

        // Duplicate identical active snapshots -> single startForegroundService, zero update calls.
        val snap = TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP04")
        coordinator.onActivityChanged(snap)
        coordinator.onActivityChanged(snap)
        coordinator.onStop()
        coordinator.onStop()
        assertEquals(1, actions.startServiceCalls.size)
        assertEquals(0, actions.updateServiceCalls.size)
        assertEquals(1, actions.suspendCalls)

        // Metadata change with same mode -> updates notification without restarting service.
        coordinator.onActivityChanged(TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP05"))
        assertEquals(1, actions.startServiceCalls.size)
        assertEquals(1, actions.updateServiceCalls.size)
    }

    @Test
    fun deniedNotificationPermissionSchedulesSoftPromptWithoutBlockingService() {
        val actions = RecordingLifecycleActions()
        val coordinator = TorrentForegroundCoordinator(
            actions = actions,
            initialNotificationPermissionGranted = false,
        )

        coordinator.onActivityChanged(TorrentActivitySnapshot(streamingActive = true, activeTitle = "EP06"))
        assertTrue(coordinator.currentState().serviceRunning)
        assertTrue(coordinator.currentState().notificationPermissionPromptNeeded)
        assertEquals(1, actions.startServiceCalls.size)

        coordinator.dismissNotificationPermissionPrompt()
        assertFalse(coordinator.currentState().notificationPermissionPromptNeeded)
        assertTrue(coordinator.currentState().serviceRunning)

        // Re-granting keeps prompt cleared.
        coordinator.onNotificationPermissionUpdated(true)
        assertFalse(coordinator.currentState().notificationPermissionPromptNeeded)
    }

    @Test
    fun nagareCoreManagerCoordinatesBridgeAndServiceLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridge = FakeCoreBridge()
        val activityClient = FakeTorrentActivityClient()
        val serviceController = FakeTorrentServiceController()

        val manager = NagareCoreManager(
            bridge = bridge,
            ioDispatcher = dispatcher,
            activityClient = activityClient,
            serviceControllerOverride = serviceController,
            activityPollIntervalMs = 0L,
        )

        manager.startBlocking(CoreStartConfig(dataDir = "/tmp/d", cacheDir = "/tmp/c"))
        assertTrue(manager.state.value is CoreState.Running)

        // 1. Background while idle -> suspends immediately without starting service.
        manager.suspendBlocking()
        assertEquals(1, bridge.suspendCalls.get())
        assertTrue(manager.state.value is CoreState.Suspended)
        assertEquals(0, serviceController.startedModes.size)

        // 2. Foreground -> resumes core.
        manager.resumeBlocking()
        assertEquals(1, bridge.resumeCalls.get())
        assertTrue(manager.state.value is CoreState.Running)

        // 3. Active stream -> background defers suspend and starts mediaPlayback service.
        activityClient.nextSnapshot = TorrentActivitySnapshot(
            streamingActive = true,
            activeTitle = "Stream Title",
        )
        manager.pollActivityOnce()
        manager.suspendBlocking()
        assertEquals(1, bridge.suspendCalls.get())
        assertTrue(manager.state.value is CoreState.Running)
        assertEquals(listOf(TorrentForegroundMode.MEDIA_PLAYBACK), serviceController.startedModes)

        // 4. Stream ends while in background -> stops service and runs deferred suspend.
        activityClient.nextSnapshot = TorrentActivitySnapshot()
        manager.pollActivityOnce()
        assertEquals(2, bridge.suspendCalls.get())
        assertTrue(manager.state.value is CoreState.Suspended)
        assertEquals(1, serviceController.stopCalls.get())

        // 5. Resume -> active download -> onForegroundServiceStopAction stops work, service, and suspends.
        manager.resumeBlocking()
        activityClient.nextSnapshot = TorrentActivitySnapshot(
            downloadingActive = true,
            activeTitle = "Batch DL",
            downloadCount = 1,
        )
        manager.pollActivityOnce()
        manager.suspendBlocking()
        assertEquals(2, bridge.suspendCalls.get())

        manager.onForegroundServiceStopAction()
        runCurrent()
        assertEquals(1, activityClient.stopWorkCalls.get())
        assertEquals(2, serviceController.stopCalls.get())
        assertEquals(3, bridge.suspendCalls.get())
        assertTrue(manager.state.value is CoreState.Suspended)

        manager.stopBlocking()
    }

    @Test
    fun staleActivitySnapshotFetchedBeforeNotificationStopActionIsDiscarded() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridge = FakeCoreBridge()
        val activityClient = FakeTorrentActivityClient()
        val serviceController = FakeTorrentServiceController()

        val manager = NagareCoreManager(
            bridge = bridge,
            ioDispatcher = dispatcher,
            activityClient = activityClient,
            serviceControllerOverride = serviceController,
            activityPollIntervalMs = 0L,
        )

        manager.startBlocking(CoreStartConfig(dataDir = "/tmp/d", cacheDir = "/tmp/c"))
        activityClient.nextSnapshot = TorrentActivitySnapshot(
            streamingActive = true,
            activeTitle = "Initial Stream",
        )
        manager.pollActivityOnce()
        manager.suspendBlocking()
        assertEquals(1, serviceController.startedModes.size)
        assertTrue(manager.torrentCoordinatorState.value.pendingSuspend)

        // Start a poll that stalls in fetchActivity() before ACTION_STOP fires.
        val deferredFetch = CompletableDeferred<TorrentActivitySnapshot?>()
        activityClient.pendingFetch = deferredFetch
        val pollJob = launch { manager.pollActivityOnce() }
        runCurrent()

        // User taps Stop on the notification while fetchActivity() is still in flight.
        manager.onForegroundServiceStopAction()
        runCurrent()
        assertEquals(1, serviceController.stopCalls.get())
        assertEquals(1, bridge.suspendCalls.get())
        assertFalse(manager.torrentCoordinatorState.value.serviceRunning)
        assertFalse(manager.torrentCoordinatorState.value.pendingSuspend)

        // Pre-stop snapshot arrives late: must be discarded and NOT restart FGS or re-arm pendingSuspend.
        deferredFetch.complete(
            TorrentActivitySnapshot(
                streamingActive = true,
                activeTitle = "Stale Stream",
            ),
        )
        pollJob.join()
        runCurrent()

        assertEquals(1, serviceController.startedModes.size)
        assertEquals(0, serviceController.updatedModes.size)
        assertFalse(manager.torrentCoordinatorState.value.serviceRunning)
        assertFalse(manager.torrentCoordinatorState.value.pendingSuspend)
        assertTrue(manager.torrentCoordinatorState.value.coreSuspended)

        manager.stopBlocking()
    }

    @Test
    fun staleActivitySnapshotFetchedBeforeTimeoutIsDiscarded() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridge = FakeCoreBridge()
        val activityClient = FakeTorrentActivityClient()
        val serviceController = FakeTorrentServiceController()

        val manager = NagareCoreManager(
            bridge = bridge,
            ioDispatcher = dispatcher,
            activityClient = activityClient,
            serviceControllerOverride = serviceController,
            activityPollIntervalMs = 0L,
        )

        manager.startBlocking(CoreStartConfig(dataDir = "/tmp/d", cacheDir = "/tmp/c"))
        activityClient.nextSnapshot = TorrentActivitySnapshot(
            downloadingActive = true,
            activeTitle = "Batch DL",
            downloadCount = 1,
        )
        manager.pollActivityOnce()
        manager.suspendBlocking()
        assertEquals(1, serviceController.startedModes.size)

        // Stall fetchActivity inside suspendBlocking() before onTimeout fires.
        val deferredFetch = CompletableDeferred<TorrentActivitySnapshot?>()
        activityClient.pendingFetch = deferredFetch
        val suspendJob = launch { manager.suspendBlocking() }
        runCurrent()

        manager.onForegroundServiceTimeout(startId = 7, fgsType = 1)
        runCurrent()
        assertEquals(1, serviceController.stopCalls.get())
        assertEquals(1, bridge.suspendCalls.get())

        deferredFetch.complete(
            TorrentActivitySnapshot(
                downloadingActive = true,
                activeTitle = "Stale Batch DL",
                downloadCount = 1,
            ),
        )
        suspendJob.join()
        runCurrent()

        assertEquals(1, serviceController.startedModes.size)
        assertFalse(manager.torrentCoordinatorState.value.serviceRunning)
        assertFalse(manager.torrentCoordinatorState.value.pendingSuspend)
        assertTrue(manager.torrentCoordinatorState.value.coreSuspended)

        manager.stopBlocking()
    }

    @Test
    fun updateNotificationIgnoredWhenForegroundServiceNotActive() {
        try {
            TorrentForegroundService.isForegroundActive.set(false)
            val ignored = TorrentForegroundService.updateNotification(
                context = ContextWrapper(null),
                mode = TorrentForegroundMode.MEDIA_PLAYBACK,
                activity = TorrentActivitySnapshot(streamingActive = true, activeTitle = "Ignored"),
                notificationBuilder = { _, _, _ -> error("must not build notification when inactive") },
                notifyAction = { _, _, _ -> error("must not notify when inactive") },
            )
            assertFalse(ignored)

            TorrentForegroundService.isForegroundActive.set(true)
            val notifiedIds = mutableListOf<Int>()
            val updated = TorrentForegroundService.updateNotification(
                context = ContextWrapper(null),
                mode = TorrentForegroundMode.MEDIA_PLAYBACK,
                activity = TorrentActivitySnapshot(streamingActive = true, activeTitle = "Active"),
                notificationBuilder = { _, _, _ -> Notification() },
                notifyAction = { _, id, _ -> notifiedIds.add(id) },
            )
            assertTrue(updated)
            assertEquals(listOf(TorrentForegroundService.NOTIFICATION_ID), notifiedIds)
        } finally {
            TorrentForegroundService.isForegroundActive.set(false)
        }
    }

    @Test
    fun controllerStopClearsForegroundActiveAndCancelsNotification() {
        try {
            TorrentForegroundService.isForegroundActive.set(true)
            val cancelledIds = mutableListOf<Int>()
            val controller = AndroidTorrentServiceController(
                appContext = ContextWrapper(null),
                stopServiceAction = { throw RuntimeException("simulated stopService failure") },
                cancelNotificationAction = { _, id -> cancelledIds.add(id) },
            )

            controller.stop()

            assertFalse(TorrentForegroundService.isForegroundActive.get())
            assertEquals(listOf(TorrentForegroundService.NOTIFICATION_ID), cancelledIds)

            val updatedAfterStop = TorrentForegroundService.updateNotification(
                context = ContextWrapper(null),
                mode = TorrentForegroundMode.DATA_SYNC,
                activity = TorrentActivitySnapshot(downloadingActive = true, activeTitle = "Orphan", downloadCount = 1),
                notificationBuilder = { _, _, _ -> error("must not build notification after stop") },
                notifyAction = { _, _, _ -> error("must not notify after stop") },
            )
            assertFalse(updatedAfterStop)
        } finally {
            TorrentForegroundService.isForegroundActive.set(false)
        }
    }

    @Test
    fun httpTorrentActivityClientUsesMobileEndpointAndFallsBackToLegacyEndpoints() = runTest {
        val server = MockWebServer()
        val useLegacyFallback = java.util.concurrent.atomic.AtomicBoolean(false)
        val stopCalls = CopyOnWriteArrayList<String>()

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    request.method == "GET" && path == "/api/mobile/torrent/activity" -> {
                        if (useLegacyFallback.get()) {
                            MockResponse().setResponseCode(404)
                        } else {
                            MockResponse()
                                .setResponseCode(200)
                                .setBody("""{"success":true,"data":{"streamingActive":true,"downloadingActive":true,"activeTitle":"Frieren","downloadCount":2}}""")
                        }
                    }
                    request.method == "GET" && path == "/api/torrent/status" -> {
                        MockResponse()
                            .setResponseCode(200)
                            .setBody("""{"success":true,"data":{"active":false,"phase":"idle"}}""")
                    }
                    request.method == "GET" && path == "/api/downloads" -> {
                        MockResponse()
                            .setResponseCode(200)
                            .setBody("""{"success":true,"data":{"dir":"/dl","downloads":[{"title":"Fallback DL","state":"downloading"},{"title":"Done DL","state":"done"}]}}""")
                    }
                    request.method == "POST" && path == "/api/mobile/torrent/pause" -> {
                        stopCalls.add(path)
                        if (useLegacyFallback.get()) {
                            MockResponse().setResponseCode(404)
                        } else {
                            MockResponse().setResponseCode(200).setBody("""{"success":true,"data":{"paused":true}}""")
                        }
                    }
                    request.method == "POST" && path == "/api/torrent/stop" -> {
                        stopCalls.add(path)
                        MockResponse().setResponseCode(200).setBody("""{"success":true,"data":{}}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }
        server.start()
        try {
            val endpoint = CoreEndpoint(
                baseUrl = server.url("/").toString().trimEnd('/'),
                port = server.port,
                token = "token-123",
                running = true,
            )
            val client = HttpTorrentActivityClient()

            val primary = client.fetchActivity(endpoint)
            assertEquals(
                TorrentActivitySnapshot(
                    streamingActive = true,
                    downloadingActive = true,
                    activeTitle = "Frieren",
                    downloadCount = 2,
                ),
                primary,
            )
            client.stopActiveWork(endpoint)
            assertEquals(listOf("/api/mobile/torrent/pause"), stopCalls)

            useLegacyFallback.set(true)
            val fallback = client.fetchActivity(endpoint)
            assertEquals(
                TorrentActivitySnapshot(
                    streamingActive = false,
                    downloadingActive = true,
                    activeTitle = "Fallback DL",
                    downloadCount = 1,
                ),
                fallback,
            )
            client.stopActiveWork(endpoint)
            assertEquals(
                listOf("/api/mobile/torrent/pause", "/api/mobile/torrent/pause", "/api/torrent/stop"),
                stopCalls,
            )
        } finally {
            server.shutdown()
        }
    }

    private class RecordingLifecycleActions : TorrentLifecycleActions {
        var suspendCalls = 0
        var resumeCalls = 0
        val startServiceCalls = mutableListOf<TorrentForegroundMode>()
        val updateServiceCalls = mutableListOf<TorrentForegroundMode>()
        var stopServiceCalls = 0
        var stopWorkCalls = 0

        override fun suspendCore(): Boolean {
            suspendCalls++
            return true
        }

        override fun resumeCore() {
            resumeCalls++
        }

        override fun startForegroundService(
            mode: TorrentForegroundMode,
            activity: TorrentActivitySnapshot,
        ) {
            startServiceCalls.add(mode)
        }

        override fun updateForegroundService(
            mode: TorrentForegroundMode,
            activity: TorrentActivitySnapshot,
        ) {
            updateServiceCalls.add(mode)
        }

        override fun stopForegroundService() {
            stopServiceCalls++
        }

        override fun stopActiveTorrentWork() {
            stopWorkCalls++
        }
    }

    private class FakeCoreBridge : CoreBridge {
        val startCalls = AtomicInteger(0)
        val suspendCalls = AtomicInteger(0)
        val resumeCalls = AtomicInteger(0)
        val stopCalls = AtomicInteger(0)

        private var running = false
        private var port = 18080

        override fun start(configJson: String): String {
            startCalls.incrementAndGet()
            running = true
            return runningJson()
        }

        override fun suspend(): String {
            suspendCalls.incrementAndGet()
            running = false
            return """{"ok":true,"endpoint":{"baseUrl":"","port":0,"token":"","running":false}}"""
        }

        override fun resume(): String {
            resumeCalls.incrementAndGet()
            running = true
            port++
            return runningJson()
        }

        override fun stop(): String {
            stopCalls.incrementAndGet()
            running = false
            return """{"ok":true,"endpoint":{"baseUrl":"","port":0,"token":"","running":false}}"""
        }

        override fun status(): String =
            if (running) runningJson()
            else """{"ok":true,"endpoint":{"baseUrl":"","port":0,"token":"","running":false}}"""

        private fun runningJson(): String =
            """{"ok":true,"endpoint":{"baseUrl":"http://127.0.0.1:$port","port":$port,"token":"tok","running":true}}"""
    }

    private class FakeTorrentActivityClient : TorrentActivityClient {
        @Volatile
        var nextSnapshot: TorrentActivitySnapshot? = TorrentActivitySnapshot()

        @Volatile
        var pendingFetch: CompletableDeferred<TorrentActivitySnapshot?>? = null
        val stopWorkCalls = AtomicInteger(0)

        override suspend fun fetchActivity(endpoint: CoreEndpoint): TorrentActivitySnapshot? {
            val deferred = pendingFetch
            if (deferred != null) {
                pendingFetch = null
                return deferred.await()
            }
            return nextSnapshot
        }

        override suspend fun stopActiveWork(endpoint: CoreEndpoint) {
            stopWorkCalls.incrementAndGet()
        }
    }

    private class FakeTorrentServiceController : TorrentServiceController {
        val startedModes = CopyOnWriteArrayList<TorrentForegroundMode>()
        val updatedModes = CopyOnWriteArrayList<TorrentForegroundMode>()
        val stopCalls = AtomicInteger(0)

        override fun startOrUpdate(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot) {
            startedModes.add(mode)
        }

        override fun updateNotification(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot) {
            updatedModes.add(mode)
        }

        override fun stop() {
            stopCalls.incrementAndGet()
        }
    }
}
