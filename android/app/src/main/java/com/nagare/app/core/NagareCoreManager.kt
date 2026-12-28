package com.nagare.app.core

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.content.res.AssetManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.util.Log
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import com.nagare.app.BuildConfig
import java.io.File
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

/**
 * App-scoped manager for the embedded Go core lifecycle.
 *
 * Automatically hooks [ProcessLifecycleOwner] and coordinates [TorrentForegroundService] via
 * [TorrentForegroundCoordinator] so backgrounding suspends the loopback listener immediately
 * when idle, or keeps it alive via a foreground service while torrent streaming/downloading
 * is active.
 */
class NagareCoreManager(
    private val bridge: CoreBridge = NativeCoreBridge,
    private val rqbitBridge: RqbitV2Bridge = NagareRqbitBridge,
    ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val activityClient: TorrentActivityClient = HttpTorrentActivityClient(),
    private val serviceControllerOverride: TorrentServiceController? = null,
    private val activityPollIntervalMs: Long = DEFAULT_ACTIVITY_POLL_INTERVAL_MS,
) {
    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private val scope = CoroutineScope(SupervisorJob() + ioDispatcher)
    private val transitionMutex = Mutex()
    private val lifecycleAttached = AtomicBoolean(false)
    private val desiredForeground = AtomicBoolean(true)
    private val activityEpoch = AtomicLong(0L)

    @Volatile
    private var appContext: Context? = null

    @Volatile
    private var defaultServiceController: TorrentServiceController? = null

    @Volatile
    private var started = false

    @Volatile
    private var rqbitStarted = false

    @Volatile
    private var activeV2StreamDir: File? = null

    @Volatile
    private var skipNextStopWorkCallback = false

    private var activityMonitorJob: Job? = null

    val hasStartedOnce: Boolean
        get() = started

    @Volatile
    private var lastConfig: CoreStartConfig? = null

    private val _state = MutableStateFlow<CoreState>(CoreState.Starting)
    val state: StateFlow<CoreState> = _state.asStateFlow()

    val currentEndpoint: CoreEndpoint?
        get() = (_state.value as? CoreState.Running)?.endpoint

    private val coordinator = TorrentForegroundCoordinator(
        actions = object : TorrentLifecycleActions {
            override fun suspendCore(): Boolean = suspendCoreLocked()

            override fun resumeCore() {
                resumeCoreLocked()
            }

            override fun startForegroundService(
                mode: TorrentForegroundMode,
                activity: TorrentActivitySnapshot,
            ) {
                resolveServiceController()?.startOrUpdate(mode, activity)
            }

            override fun updateForegroundService(
                mode: TorrentForegroundMode,
                activity: TorrentActivitySnapshot,
            ) {
                resolveServiceController()?.updateNotification(mode, activity)
            }

            override fun stopForegroundService() {
                resolveServiceController()?.stop()
            }

            override fun stopActiveTorrentWork() {
                if (skipNextStopWorkCallback) return
                val ep = currentEndpoint ?: return
                scope.launch {
                    activityClient.stopActiveWork(ep)
                }
            }
        },
    )

    val torrentCoordinatorState: StateFlow<TorrentCoordinatorState> = coordinator.state

    private val processObserver = object : DefaultLifecycleObserver {
        override fun onStart(owner: LifecycleOwner) {
            desiredForeground.set(true)
            reconcileLifecycle()
        }

        override fun onStop(owner: LifecycleOwner) {
            desiredForeground.set(false)
            reconcileLifecycle()
        }
    }

    /**
     * Initializes directories under app-private storage, attaches the process lifecycle observer,
     * and starts the embedded Go core asynchronously.
     */
    fun initialize(
        context: Context,
        version: String = BuildConfig.VERSION_NAME,
        animegoBaseUrl: String = "",
        memoryLimitMiB: Long = CoreStartConfig.DEFAULT_MEMORY_LIMIT_MIB,
        attachProcessLifecycle: Boolean = true,
    ) {
        val resolvedAppContext = context.applicationContext
        appContext = resolvedAppContext
        coordinator.onNotificationPermissionUpdated(hasNotificationPermission(resolvedAppContext))

        val dataDir = File(resolvedAppContext.filesDir, "nagare").apply { mkdirs() }
        val cacheDir = File(resolvedAppContext.cacheDir, "nagare").apply { mkdirs() }

        if (attachProcessLifecycle) {
            attachToProcessLifecycle()
        }

        val baseConfig = CoreStartConfig(
            dataDir = dataDir.absolutePath,
            cacheDir = cacheDir.absolutePath,
            animegoBaseUrl = animegoBaseUrl,
            version = version,
            memoryLimitMiB = memoryLimitMiB,
        )
        scope.launch {
            transitionMutex.withLock {
                if (started) return@withLock
                val bundled = prepareBundledSource(resolvedAppContext, dataDir)
                val resolvedConfig = if (bundled != null) {
                    baseConfig.copy(
                        bundledSourceExecutable = bundled.first,
                        bundledSourceRoot = bundled.second,
                    )
                } else {
                    baseConfig
                }
                lastConfig = resolvedConfig
                startLocked(resolvedConfig)
            }
        }
    }

    /**
     * Starts (or restarts) the embedded Go core with the given [config].
     */
    fun start(config: CoreStartConfig) {
        lastConfig = config
        scope.launch {
            startBlocking(config)
        }
    }

    /**
     * Retries starting the core using the last supplied configuration.
     */
    fun retryStart() {
        val cfg = lastConfig ?: return
        start(cfg)
    }

    /**
     * Suspends the embedded HTTP listener while the app is in the background,
     * deferring suspension if torrent streaming or downloading is currently active.
     */
    fun suspendCore() {
        desiredForeground.set(false)
        scope.launch {
            suspendIfBackgroundedBlocking()
        }
    }

    /**
     * Resumes the embedded HTTP listener when the app returns to the foreground.
     */
    fun resumeCore() {
        desiredForeground.set(true)
        scope.launch {
            resumeIfForegroundedBlocking()
        }
    }

    /**
     * Triggers an immediate poll of torrent streaming/download activity.
     */
    fun refreshTorrentActivity() {
        scope.launch {
            pollActivityOnce()
        }
    }

    /**
     * Returns whether `POST_NOTIFICATIONS` is granted (always true below Android 13).
     */
    fun hasNotificationPermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return true
        return ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.POST_NOTIFICATIONS,
        ) == PackageManager.PERMISSION_GRANTED
    }

    /**
     * Returns true when a soft permission prompt is recommended on Android 13+ without blocking playback.
     */
    fun isNotificationPermissionPromptNeeded(): Boolean =
        coordinator.currentState().notificationPermissionPromptNeeded

    fun refreshNotificationPermission(context: Context) {
        coordinator.onNotificationPermissionUpdated(hasNotificationPermission(context))
    }

    fun onNotificationPermissionResult(granted: Boolean) {
        coordinator.onNotificationPermissionUpdated(granted)
    }

    fun dismissNotificationPermissionPrompt() {
        coordinator.dismissNotificationPermissionPrompt()
    }

    internal fun onForegroundServiceStopAction() {
        activityEpoch.incrementAndGet()
        scope.launch {
            transitionMutex.withLock {
                activityEpoch.incrementAndGet()
                stopActiveTorrentWorkSynchronouslyLocked()
                try {
                    skipNextStopWorkCallback = true
                    coordinator.onNotificationStopAction()
                } finally {
                    skipNextStopWorkCallback = false
                }
            }
        }
    }

    internal fun onForegroundServiceTimeout(startId: Int, fgsType: Int) {
        activityEpoch.incrementAndGet()
        scope.launch {
            transitionMutex.withLock {
                activityEpoch.incrementAndGet()
                stopActiveTorrentWorkSynchronouslyLocked()
                try {
                    skipNextStopWorkCallback = true
                    coordinator.onServiceTimeout(startId, fgsType)
                } finally {
                    skipNextStopWorkCallback = false
                }
            }
        }
    }

    private fun reconcileLifecycle() {
        scope.launch {
            reconcileBlocking()
        }
    }

    /**
     * Performs a full graceful shutdown of the embedded Go core.
     */
    fun stop() {
        activityEpoch.incrementAndGet()
        scope.launch {
            stopBlocking()
        }
    }

    /**
     * Queries the current endpoint status directly from the native bridge.
     */
    fun queryStatus(): CoreEndpoint? {
        val resp = parseResponse(bridge.status())
        return if (resp.ok) resp.endpoint else null
    }

    internal suspend fun startBlocking(config: CoreStartConfig) {
        transitionMutex.withLock {
            lastConfig = config
            startLocked(config)
        }
    }

    private suspend fun startLocked(config: CoreStartConfig) {
        _state.value = CoreState.Starting
        val wantDual = config.btMode.isBlank() || config.btMode.equals("dual", ignoreCase = true)
        var effectiveConfig = config
        var startedRqbitHere = false
        if (wantDual && config.v2Port == 0 && !rqbitStarted) {
            val v2 = startRqbitV2Locked(File(config.dataDir), File(config.cacheDir))
            if (v2 != null) {
                startedRqbitHere = true
                effectiveConfig = config.copy(
                    btMode = "dual",
                    v2Port = v2.port,
                    v2Instance = v2.instance,
                    v2Token = v2.token,
                )
            }
        }
        val payload = json.encodeToString(effectiveConfig)
        val resp = try {
            parseResponse(bridge.start(payload))
        } catch (err: Throwable) {
            if (startedRqbitHere) {
                stopRqbitV2Locked()
            }
            _state.value = CoreState.Error("embedded core failed to start")
            return
        }
        val endpoint = resp.endpoint
        if (resp.ok && endpoint != null && endpoint.running && endpoint.baseUrl.isNotBlank()) {
            started = true
            _state.value = CoreState.Running(endpoint)
            val epoch = activityEpoch.get()
            val initialActivity = activityClient.fetchActivity(endpoint) ?: TorrentActivitySnapshot()
            val resolvedActivity = if (activityEpoch.get() == epoch) {
                initialActivity
            } else {
                TorrentActivitySnapshot()
            }
            coordinator.onCoreStarted(resolvedActivity)
            startActivityMonitor()
            if (!desiredForeground.get()) {
                coordinator.onStop()
            }
        } else {
            if (startedRqbitHere) {
                stopRqbitV2Locked()
            }
            _state.value = CoreState.Error(resp.error ?: "embedded core failed to start")
        }
    }

    private data class RqbitV2StartResult(
        val port: Int,
        val instance: String,
        val token: String,
    )

    private fun isSafeDir(dir: File): Boolean {
        val path = dir.toPath()
        if (java.nio.file.Files.isSymbolicLink(path)) {
            return false
        }
        return !dir.exists() || dir.isDirectory
    }

    private fun redactToken(text: String, token: String): String {
        if (token.isEmpty()) return text
        return text.replace(token, "[REDACTED]")
    }

    private fun startRqbitV2Locked(dataDir: File, cacheDir: File): RqbitV2StartResult? {
        var token = ""
        var streamDir: File? = null
        var bridgeStartInvoked = false
        return try {
            val rng = java.security.SecureRandom()
            val instanceBytes = ByteArray(16)
            val tokenBytes = ByteArray(32)
            rng.nextBytes(instanceBytes)
            rng.nextBytes(tokenBytes)
            val instance = "android-" + instanceBytes.joinToString("") { "%02x".format(it) }
            token = tokenBytes.joinToString("") { "%02x".format(it) }

            val cacheV2Root = File(cacheDir, "rqbit-v2")
            val dataV2Root = File(dataDir, "rqbit-v2")
            val streamRoot = File(cacheV2Root, "stream")
            val downloadDir = File(dataV2Root, "jobs")
            val downloadStateDir = File(dataV2Root, "state")
            val downloadDhtDir = File(dataV2Root, "dht")
            for (d in listOf(cacheV2Root, dataV2Root, streamRoot, downloadDir, downloadStateDir, downloadDhtDir)) {
                if (!isSafeDir(d)) {
                    Log.w(TAG, "Refusing unsafe rqbit-v2 directory; falling back to legacy engine")
                    return null
                }
            }
            if (streamRoot.isDirectory) {
                val canonicalRoot = streamRoot.canonicalFile
                streamRoot.listFiles()?.forEach { child ->
                    try {
                        if (!java.nio.file.Files.isSymbolicLink(child.toPath()) &&
                            child.canonicalFile.parentFile == canonicalRoot
                        ) {
                            child.deleteRecursively()
                        }
                    } catch (_: Throwable) {
                        // Best-effort cleanup of stale stream cache directories.
                    }
                }
            }
            streamRoot.mkdirs()
            val createdStreamDir = File(streamRoot, instance)
            if (!isSafeDir(createdStreamDir)) {
                Log.w(TAG, "Refusing unsafe rqbit-v2 stream directory; falling back to legacy engine")
                return null
            }
            createdStreamDir.mkdirs()
            streamDir = createdStreamDir
            downloadDir.mkdirs()
            downloadStateDir.mkdirs()
            downloadDhtDir.mkdirs()

            val cfg = RqbitV2StartupConfig(
                protocol = 1,
                instance = instance,
                token = token,
                streamDir = createdStreamDir.absolutePath,
                downloadDir = downloadDir.absolutePath,
                downloadStateDir = downloadStateDir.absolutePath,
                downloadDhtDir = downloadDhtDir.absolutePath,
                fdLimit = 32,
                build = "nagare-rqbit-v1",
            )
            bridgeStartInvoked = true
            val raw = rqbitBridge.start(NagareRqbitBridge.encodeStartupConfig(json, cfg))
            val parsed = NagareRqbitBridge.parseResponse(json, raw)
            val hs = parsed.handshake
            if (parsed.ok && hs != null && hs.protocol == 1 && hs.port in 1..65535 && hs.instance == instance) {
                rqbitStarted = true
                activeV2StreamDir = createdStreamDir
                RqbitV2StartResult(
                    port = hs.port,
                    instance = hs.instance,
                    token = token,
                )
            } else {
                if (parsed.ok) {
                    try {
                        rqbitBridge.stop()
                    } catch (_: Throwable) {
                        // Best-effort teardown when handshake validation fails after start.
                    }
                }
                safeDeleteStreamDir(streamRoot, createdStreamDir)
                val safeErr = redactToken(parsed.error ?: "invalid handshake", token)
                Log.w(TAG, "nagare-rqbit unavailable ($safeErr); falling back to legacy engine")
                null
            }
        } catch (err: Throwable) {
            if (bridgeStartInvoked) {
                try {
                    rqbitBridge.stop()
                } catch (_: Throwable) {
                    // Best-effort cleanup if native startup partially succeeded before throwing.
                }
            }
            val dir = streamDir
            if (dir != null) {
                safeDeleteStreamDir(File(cacheDir, "rqbit-v2/stream"), dir)
            }
            val safeMsg = redactToken(err.message ?: err.javaClass.simpleName, token)
            Log.w(TAG, "Failed to start nagare-rqbit ($safeMsg); falling back to legacy engine")
            null
        }
    }

    private fun safeDeleteStreamDir(streamRoot: File, dir: File) {
        try {
            if (java.nio.file.Files.isSymbolicLink(streamRoot.toPath()) ||
                java.nio.file.Files.isSymbolicLink(dir.toPath())
            ) {
                return
            }
            if (dir.canonicalFile.parentFile == streamRoot.canonicalFile) {
                dir.deleteRecursively()
            }
        } catch (_: Throwable) {
            // Best-effort cleanup.
        }
    }

    private fun stopRqbitV2Locked() {
        if (rqbitStarted) {
            try {
                rqbitBridge.stop()
            } catch (_: Throwable) {
                // Keep shutdown resilient.
            }
            rqbitStarted = false
        }
        val dir = activeV2StreamDir
        activeV2StreamDir = null
        if (dir != null) {
            val root = dir.parentFile
            if (root != null) {
                safeDeleteStreamDir(root, dir)
            }
        }
    }

    internal suspend fun reconcileBlocking() {
        var capturedEpoch = 0L
        val runningEndpoint = transitionMutex.withLock {
            if (!started) return
            if (desiredForeground.get()) {
                coordinator.onStart()
                return
            }
            capturedEpoch = activityEpoch.get()
            (_state.value as? CoreState.Running)?.endpoint
        }

        val refreshedActivity = if (runningEndpoint != null) {
            activityClient.fetchActivity(runningEndpoint)
        } else {
            null
        }

        transitionMutex.withLock {
            if (!started) return
            if (desiredForeground.get()) {
                coordinator.onStart()
            } else {
                if (refreshedActivity != null &&
                    _state.value is CoreState.Running &&
                    activityEpoch.get() == capturedEpoch
                ) {
                    coordinator.onActivityChanged(refreshedActivity)
                }
                coordinator.onStop()
            }
        }
    }

    internal suspend fun suspendBlocking() {
        desiredForeground.set(false)
        suspendIfBackgroundedBlocking()
    }

    private suspend fun suspendIfBackgroundedBlocking() {
        var capturedEpoch = 0L
        val runningEndpoint = transitionMutex.withLock {
            if (!started || desiredForeground.get()) return
            capturedEpoch = activityEpoch.get()
            (_state.value as? CoreState.Running)?.endpoint
        }

        val refreshedActivity = if (runningEndpoint != null) {
            activityClient.fetchActivity(runningEndpoint)
        } else {
            null
        }

        transitionMutex.withLock {
            if (!started || desiredForeground.get()) return
            if (refreshedActivity != null &&
                _state.value is CoreState.Running &&
                activityEpoch.get() == capturedEpoch
            ) {
                coordinator.onActivityChanged(refreshedActivity)
            }
            coordinator.onStop()
        }
    }

    internal suspend fun resumeBlocking() {
        desiredForeground.set(true)
        resumeIfForegroundedBlocking()
    }

    private suspend fun resumeIfForegroundedBlocking() {
        transitionMutex.withLock {
            if (!started || !desiredForeground.get()) return
            coordinator.onStart()
        }
    }

    internal suspend fun stopBlocking() {
        transitionMutex.withLock {
            activityEpoch.incrementAndGet()
            if (!started && !rqbitStarted) return
            stopActivityMonitor()
            coordinator.onCoreStopped()
            // Always stop Go core BEFORE stopping the Rust nagare-rqbit runtime.
            try {
                if (started) {
                    bridge.stop()
                }
            } finally {
                stopRqbitV2Locked()
                started = false
                _state.value = CoreState.Suspended
            }
        }
    }

    internal suspend fun pollActivityOnce() {
        var capturedEpoch = 0L
        val ep = transitionMutex.withLock {
            if (!started) return
            capturedEpoch = activityEpoch.get()
            (_state.value as? CoreState.Running)?.endpoint
        } ?: return

        val snapshot = activityClient.fetchActivity(ep) ?: return
        transitionMutex.withLock {
            if (!started || _state.value !is CoreState.Running) return
            if (activityEpoch.get() != capturedEpoch) return
            coordinator.onActivityChanged(snapshot)
        }
    }

    private suspend fun stopActiveTorrentWorkSynchronouslyLocked() {
        val ep = (_state.value as? CoreState.Running)?.endpoint ?: return
        activityClient.stopActiveWork(ep)
    }

    private fun suspendCoreLocked(): Boolean {
        if (!started) return false
        if (_state.value is CoreState.Suspended) {
            stopActivityMonitor()
            return true
        }
        val resp = parseResponse(bridge.suspend())
        return if (resp.ok) {
            _state.value = CoreState.Suspended
            stopActivityMonitor()
            true
        } else {
            _state.value = CoreState.Error(resp.error ?: "embedded core failed to suspend")
            false
        }
    }

    private fun resumeCoreLocked() {
        if (!started) return
        if (_state.value is CoreState.Running) {
            startActivityMonitor()
            return
        }
        val resp = parseResponse(bridge.resume())
        val endpoint = resp.endpoint
        if (resp.ok && endpoint != null && endpoint.running && endpoint.baseUrl.isNotBlank()) {
            _state.value = CoreState.Running(endpoint)
            startActivityMonitor()
        } else {
            _state.value = CoreState.Error(resp.error ?: "embedded core failed to resume")
        }
    }

    private fun startActivityMonitor() {
        if (activityPollIntervalMs <= 0L) return
        if (activityMonitorJob?.isActive == true) return
        activityMonitorJob = scope.launch {
            while (isActive) {
                delay(activityPollIntervalMs)
                if (!started || _state.value !is CoreState.Running) break
                pollActivityOnce()
            }
        }
    }

    private fun stopActivityMonitor() {
        activityMonitorJob?.cancel()
        activityMonitorJob = null
    }

    private fun resolveServiceController(): TorrentServiceController? {
        if (serviceControllerOverride != null) return serviceControllerOverride
        val existing = defaultServiceController
        if (existing != null) return existing
        val ctx = appContext ?: return null
        return AndroidTorrentServiceController(ctx).also {
            defaultServiceController = it
        }
    }

    private fun attachToProcessLifecycle() {
        if (!lifecycleAttached.compareAndSet(false, true)) {
            return
        }
        val register = Runnable {
            ProcessLifecycleOwner.get().lifecycle.addObserver(processObserver)
        }
        if (Looper.myLooper() == Looper.getMainLooper()) {
            register.run()
        } else {
            Handler(Looper.getMainLooper()).post(register)
        }
    }

    private fun parseResponse(raw: String): CoreBridgeResponse {
        return try {
            json.decodeFromString<CoreBridgeResponse>(raw)
        } catch (err: Exception) {
            CoreBridgeResponse(
                ok = false,
                error = "invalid core bridge response: ${err.message ?: "parse error"}",
            )
        }
    }

    private fun prepareBundledSource(appContext: Context, dataDir: File): Pair<String, String>? {
        return try {
            val nativeLibDir = appContext.applicationInfo?.nativeLibraryDir
                ?.takeIf { it.isNotBlank() }
                ?: return null
            val executable = File(nativeLibDir, BUNDLED_SOURCE_BINARY_NAME)
            if (!executable.isFile) {
                return null
            }

            val assets = appContext.assets
            val assetVersion = readAssetText(assets, "$BUNDLED_ASSET_PREFIX/version.txt")
                ?.trim()
                ?.takeIf { it.isNotEmpty() }
                ?: return null

            val bundledDir = File(dataDir, "bundled-source")
            val repoDir = File(bundledDir, "repo")
            val versionFile = File(bundledDir, "version.txt")
            val schemaFile = File(repoDir, "schema/source-v1.schema.json")

            val installedVersion = if (versionFile.isFile) {
                versionFile.readText().trim()
            } else {
                ""
            }
            if (installedVersion != assetVersion || !schemaFile.isFile) {
                bundledDir.mkdirs()
                val stagingDir = File(bundledDir, "repo.tmp")
                if (stagingDir.exists()) {
                    stagingDir.deleteRecursively()
                }
                copyAssetDir(assets, "$BUNDLED_ASSET_PREFIX/repo", stagingDir)
                if (!File(stagingDir, "schema/source-v1.schema.json").isFile) {
                    stagingDir.deleteRecursively()
                    return null
                }
                if (repoDir.exists()) {
                    repoDir.deleteRecursively()
                }
                if (!stagingDir.renameTo(repoDir)) {
                    stagingDir.copyRecursively(repoDir, overwrite = true)
                    stagingDir.deleteRecursively()
                }
                versionFile.writeText("$assetVersion\n")
            }
            if (!schemaFile.isFile) {
                return null
            }
            executable.absolutePath to repoDir.absolutePath
        } catch (err: Exception) {
            Log.w(TAG, "Failed to prepare bundled Nagare Source assets; continuing without bundled plugin", err)
            null
        }
    }

    private fun readAssetText(assets: AssetManager, path: String): String? {
        return try {
            assets.open(path).bufferedReader().use { it.readText() }
        } catch (_: Exception) {
            null
        }
    }

    private fun copyAssetDir(assets: AssetManager, assetPath: String, destDir: File) {
        val entries = assets.list(assetPath) ?: return
        if (entries.isEmpty()) {
            try {
                assets.open(assetPath).use { input ->
                    destDir.parentFile?.mkdirs()
                    destDir.outputStream().use { output ->
                        input.copyTo(output)
                    }
                }
            } catch (_: java.io.FileNotFoundException) {
                // Empty asset directory: AssetManager.list() also returns empty for empty dirs.
                destDir.mkdirs()
            }
            return
        }
        destDir.mkdirs()
        for (entry in entries) {
            copyAssetDir(assets, "$assetPath/$entry", File(destDir, entry))
        }
    }

    companion object {
        private const val TAG = "NagareCoreManager"
        private const val BUNDLED_ASSET_PREFIX = "nagare-source"
        private const val BUNDLED_SOURCE_BINARY_NAME = "libnagare_source.so"
        const val DEFAULT_ACTIVITY_POLL_INTERVAL_MS = 2_000L

        val shared: NagareCoreManager by lazy { NagareCoreManager() }
    }
}
