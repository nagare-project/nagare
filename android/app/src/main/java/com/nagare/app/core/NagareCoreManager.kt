package com.nagare.app.core

import android.content.Context
import android.content.res.AssetManager
import android.os.Handler
import android.os.Looper
import android.util.Log
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import com.nagare.app.BuildConfig
import java.io.File
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

/**
 * App-scoped manager for the embedded Go core lifecycle.
 *
 * Automatically hooks [ProcessLifecycleOwner] so backgrounding suspends the loopback listener
 * and returning to the foreground resumes it cleanly.
 */
class NagareCoreManager(
    private val bridge: CoreBridge = NativeCoreBridge,
    ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private val scope = CoroutineScope(SupervisorJob() + ioDispatcher)
    private val transitionMutex = Mutex()
    private val lifecycleAttached = AtomicBoolean(false)
    private val desiredForeground = AtomicBoolean(true)

    @Volatile
    private var started = false

    val hasStartedOnce: Boolean
        get() = started

    @Volatile
    private var lastConfig: CoreStartConfig? = null

    private val _state = MutableStateFlow<CoreState>(CoreState.Starting)
    val state: StateFlow<CoreState> = _state.asStateFlow()

    val currentEndpoint: CoreEndpoint?
        get() = (_state.value as? CoreState.Running)?.endpoint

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
        val appContext = context.applicationContext
        val dataDir = File(appContext.filesDir, "nagare").apply { mkdirs() }
        val cacheDir = File(appContext.cacheDir, "nagare").apply { mkdirs() }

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
                val bundled = prepareBundledSource(appContext, dataDir)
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
     * Suspends the embedded HTTP listener while the app is in the background.
     */
    fun suspendCore() {
        desiredForeground.set(false)
        scope.launch {
            suspendBlocking()
        }
    }

    /**
     * Resumes the embedded HTTP listener when the app returns to the foreground.
     */
    fun resumeCore() {
        desiredForeground.set(true)
        scope.launch {
            resumeBlocking()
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

    private fun startLocked(config: CoreStartConfig) {
        _state.value = CoreState.Starting
        val payload = json.encodeToString(config)
        val resp = parseResponse(bridge.start(payload))
        val endpoint = resp.endpoint
        if (resp.ok && endpoint != null && endpoint.running && endpoint.baseUrl.isNotBlank()) {
            started = true
            _state.value = CoreState.Running(endpoint)
            if (!desiredForeground.get()) {
                val suspResp = parseResponse(bridge.suspend())
                if (suspResp.ok) {
                    _state.value = CoreState.Suspended
                }
            }
        } else {
            _state.value = CoreState.Error(resp.error ?: "embedded core failed to start")
        }
    }

    internal suspend fun reconcileBlocking() {
        transitionMutex.withLock {
            if (!started) return
            val wantForeground = desiredForeground.get()
            val cur = _state.value
            if (wantForeground && cur is CoreState.Suspended) {
                val resp = parseResponse(bridge.resume())
                val endpoint = resp.endpoint
                if (resp.ok && endpoint != null && endpoint.running && endpoint.baseUrl.isNotBlank()) {
                    _state.value = CoreState.Running(endpoint)
                } else {
                    _state.value = CoreState.Error(resp.error ?: "embedded core failed to resume")
                }
            } else if (!wantForeground && cur is CoreState.Running) {
                val resp = parseResponse(bridge.suspend())
                if (resp.ok) {
                    _state.value = CoreState.Suspended
                } else {
                    _state.value = CoreState.Error(resp.error ?: "embedded core failed to suspend")
                }
            }
        }
    }

    internal suspend fun suspendBlocking() {
        transitionMutex.withLock {
            if (!started || desiredForeground.get()) return
            val resp = parseResponse(bridge.suspend())
            if (resp.ok) {
                _state.value = CoreState.Suspended
            } else {
                _state.value = CoreState.Error(resp.error ?: "embedded core failed to suspend")
            }
        }
    }

    internal suspend fun resumeBlocking() {
        transitionMutex.withLock {
            if (!started || !desiredForeground.get()) return
            val resp = parseResponse(bridge.resume())
            val endpoint = resp.endpoint
            if (resp.ok && endpoint != null && endpoint.running && endpoint.baseUrl.isNotBlank()) {
                _state.value = CoreState.Running(endpoint)
            } else {
                _state.value = CoreState.Error(resp.error ?: "embedded core failed to resume")
            }
        }
    }

    internal suspend fun stopBlocking() {
        transitionMutex.withLock {
            if (!started) return
            bridge.stop()
            started = false
            _state.value = CoreState.Suspended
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

        val shared: NagareCoreManager by lazy { NagareCoreManager() }
    }
}
