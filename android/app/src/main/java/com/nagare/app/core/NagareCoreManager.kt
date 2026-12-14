package com.nagare.app.core

import android.content.Context
import android.os.Handler
import android.os.Looper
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

        start(
            CoreStartConfig(
                dataDir = dataDir.absolutePath,
                cacheDir = cacheDir.absolutePath,
                animegoBaseUrl = animegoBaseUrl,
                version = version,
                memoryLimitMiB = memoryLimitMiB,
            ),
        )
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

    companion object {
        val shared: NagareCoreManager by lazy { NagareCoreManager() }
    }
}
