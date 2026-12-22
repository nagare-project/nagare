package com.nagare.app.core

import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Foreground service mode required while torrent streaming or downloading is active.
 */
enum class TorrentForegroundMode {
    MEDIA_PLAYBACK,
    DATA_SYNC,
    MEDIA_PLAYBACK_AND_DATA_SYNC,
}

/**
 * Snapshot of active torrent streaming and download work reported by the Go core.
 */
data class TorrentActivitySnapshot(
    val streamingActive: Boolean = false,
    val downloadingActive: Boolean = false,
    val activeTitle: String? = null,
    val downloadCount: Int = 0,
) {
    val isActive: Boolean
        get() = streamingActive || downloadingActive

    val mode: TorrentForegroundMode?
        get() = when {
            streamingActive && downloadingActive -> TorrentForegroundMode.MEDIA_PLAYBACK_AND_DATA_SYNC
            streamingActive -> TorrentForegroundMode.MEDIA_PLAYBACK
            downloadingActive -> TorrentForegroundMode.DATA_SYNC
            else -> null
        }
}

/**
 * Observable state of [TorrentForegroundCoordinator].
 */
data class TorrentCoordinatorState(
    val inBackground: Boolean = false,
    val pendingSuspend: Boolean = false,
    val coreSuspended: Boolean = false,
    val serviceRunning: Boolean = false,
    val activeMode: TorrentForegroundMode? = null,
    val activity: TorrentActivitySnapshot = TorrentActivitySnapshot(),
    val notificationPermissionGranted: Boolean = true,
    val notificationPermissionPromptNeeded: Boolean = false,
)

/**
 * Side-effect boundary invoked by [TorrentForegroundCoordinator] on lifecycle transitions.
 */
interface TorrentLifecycleActions {
    /** Suspends the embedded Go core listener (`bridge.suspend()`). Returns true when suspended. */
    fun suspendCore(): Boolean

    /** Resumes the embedded Go core listener (`bridge.resume()`). */
    fun resumeCore()

    /** Starts or re-types the foreground service for [mode]. */
    fun startForegroundService(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot)

    /** Updates notification text/progress while keeping the same foreground service [mode]. */
    fun updateForegroundService(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot)

    /** Stops the foreground service. */
    fun stopForegroundService()

    /** Stops or pauses active torrent streaming/downloading work (user Stop button or OS timeout). */
    fun stopActiveTorrentWork()
}

/**
 * Pure, JVM-testable state machine coordinating [TorrentForegroundService] with Go core suspend/resume.
 *
 * Invariant (D8):
 * - [TorrentForegroundService] runs ONLY while [TorrentActivitySnapshot.isActive] is true.
 * - Backgrounding while idle suspends the Go core immediately (no battery regression).
 * - Backgrounding while torrent work is active defers core suspend and keeps the FGS running.
 * - Returning to idle, tapping Stop, or hitting Android 15 `onTimeout` stops the FGS and executes
 *   any deferred suspend when in background.
 */
class TorrentForegroundCoordinator(
    private val actions: TorrentLifecycleActions,
    initialNotificationPermissionGranted: Boolean = true,
) {
    private val lock = ReentrantLock()

    private var coreStarted = true
    private var inBackground = false
    private var pendingSuspend = false
    private var coreSuspended = false
    private var serviceRunning = false
    private var activeMode: TorrentForegroundMode? = null
    private var activity = TorrentActivitySnapshot()
    private var lastDispatchedSnapshot: TorrentActivitySnapshot? = null
    private var notificationPermissionGranted = initialNotificationPermissionGranted
    private var notificationPromptDismissed = false
    private var notificationPermissionPromptNeeded = false

    private val _state = MutableStateFlow(snapshotLocked())
    val state: StateFlow<TorrentCoordinatorState> = _state.asStateFlow()

    fun currentState(): TorrentCoordinatorState = lock.withLock { snapshotLocked() }

    /**
     * Marks the embedded core as started and reconciles against current foreground/background state.
     */
    fun onCoreStarted(initialActivity: TorrentActivitySnapshot = TorrentActivitySnapshot()) {
        lock.withLock {
            coreStarted = true
            coreSuspended = false
            pendingSuspend = false
            activity = initialActivity
            if (initialActivity.isActive) {
                ensureServiceRunningLocked()
                maybeSchedulePermissionPromptLocked()
            } else {
                stopServiceIfRunningLocked()
            }
            if (inBackground) {
                reconcileBackgroundLocked()
            }
            publishLocked()
        }
    }

    /**
     * Marks the embedded core as fully stopped and tears down any running foreground service.
     */
    fun onCoreStopped() {
        lock.withLock {
            coreStarted = false
            pendingSuspend = false
            coreSuspended = false
            activity = TorrentActivitySnapshot()
            stopServiceIfRunningLocked()
            notificationPermissionPromptNeeded = false
            publishLocked()
        }
    }

    /**
     * Handles `ProcessLifecycleOwner.onStart` (app returned to foreground).
     */
    fun onStart() {
        lock.withLock {
            inBackground = false
            pendingSuspend = false
            if (coreStarted && coreSuspended) {
                coreSuspended = false
                actions.resumeCore()
            }
            if (activity.isActive) {
                ensureServiceRunningLocked()
                maybeSchedulePermissionPromptLocked()
            }
            publishLocked()
        }
    }

    /**
     * Handles `ProcessLifecycleOwner.onStop` (app moved to background).
     */
    fun onStop() {
        lock.withLock {
            inBackground = true
            if (coreStarted) {
                reconcileBackgroundLocked()
            }
            publishLocked()
        }
    }

    /**
     * Updates active torrent streaming/download status observed from the Go core.
     */
    fun onActivityChanged(snapshot: TorrentActivitySnapshot) {
        lock.withLock {
            val normalized = if (snapshot.isActive) {
                snapshot
            } else {
                TorrentActivitySnapshot()
            }
            activity = normalized
            if (normalized.isActive) {
                ensureServiceRunningLocked()
                maybeSchedulePermissionPromptLocked()
                if (inBackground) {
                    pendingSuspend = true
                }
            } else {
                stopServiceIfRunningLocked()
                if (inBackground && coreStarted && !coreSuspended) {
                    executeSuspendLocked()
                } else {
                    pendingSuspend = false
                }
            }
            publishLocked()
        }
    }

    /**
     * Handles the persistent notification's `ACTION_STOP` button.
     */
    fun onNotificationStopAction() {
        lock.withLock {
            handleForcedStopLocked()
            publishLocked()
        }
    }

    /**
     * Handles Android 15 `Service.onTimeout(startId, fgsType)` for `dataSync` foreground services.
     */
    fun onServiceTimeout(
        @Suppress("UNUSED_PARAMETER") startId: Int = 0,
        @Suppress("UNUSED_PARAMETER") fgsType: Int = 0,
    ) {
        lock.withLock {
            handleForcedStopLocked()
            publishLocked()
        }
    }

    /**
     * Updates whether `POST_NOTIFICATIONS` permission is currently granted.
     */
    fun onNotificationPermissionUpdated(granted: Boolean) {
        lock.withLock {
            notificationPermissionGranted = granted
            if (granted) {
                notificationPermissionPromptNeeded = false
            } else if (activity.isActive && !notificationPromptDismissed) {
                notificationPermissionPromptNeeded = true
            }
            publishLocked()
        }
    }

    /**
     * Dismisses the soft notification permission prompt for the current session without blocking playback.
     */
    fun dismissNotificationPermissionPrompt() {
        lock.withLock {
            notificationPromptDismissed = true
            notificationPermissionPromptNeeded = false
            publishLocked()
        }
    }

    private fun handleForcedStopLocked() {
        val hadActiveWork = activity.isActive || serviceRunning
        activity = TorrentActivitySnapshot()
        if (hadActiveWork) {
            actions.stopActiveTorrentWork()
        }
        stopServiceIfRunningLocked()
        if (inBackground && coreStarted && !coreSuspended) {
            executeSuspendLocked()
        } else {
            pendingSuspend = false
        }
    }

    private fun reconcileBackgroundLocked() {
        if (activity.isActive) {
            pendingSuspend = true
            ensureServiceRunningLocked()
        } else {
            stopServiceIfRunningLocked()
            if (!coreSuspended) {
                executeSuspendLocked()
            } else {
                pendingSuspend = false
            }
        }
    }

    private fun executeSuspendLocked() {
        pendingSuspend = false
        if (actions.suspendCore()) {
            coreSuspended = true
        }
    }

    private fun ensureServiceRunningLocked() {
        val mode = activity.mode ?: return
        if (!serviceRunning || activeMode != mode) {
            serviceRunning = true
            activeMode = mode
            lastDispatchedSnapshot = activity
            actions.startForegroundService(mode, activity)
        } else if (lastDispatchedSnapshot != activity) {
            lastDispatchedSnapshot = activity
            actions.updateForegroundService(mode, activity)
        }
    }

    private fun stopServiceIfRunningLocked() {
        if (!serviceRunning) return
        serviceRunning = false
        activeMode = null
        lastDispatchedSnapshot = null
        actions.stopForegroundService()
    }

    private fun maybeSchedulePermissionPromptLocked() {
        if (!notificationPermissionGranted && !notificationPromptDismissed) {
            notificationPermissionPromptNeeded = true
        }
    }

    private fun publishLocked() {
        _state.value = snapshotLocked()
    }

    private fun snapshotLocked(): TorrentCoordinatorState =
        TorrentCoordinatorState(
            inBackground = inBackground,
            pendingSuspend = pendingSuspend,
            coreSuspended = coreSuspended,
            serviceRunning = serviceRunning,
            activeMode = activeMode,
            activity = activity,
            notificationPermissionGranted = notificationPermissionGranted,
            notificationPermissionPromptNeeded = notificationPermissionPromptNeeded,
        )
}
