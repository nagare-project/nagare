package com.nagare.app.core

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import com.nagare.app.MainActivity
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Keeps the Android process and embedded Go torrent sockets alive while active torrent
 * streaming or downloading is running, with a persistent notification and Stop action.
 */
class TorrentForegroundService : Service() {

    override fun onCreate() {
        super.onCreate()
        ensureNotificationChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopForegroundCompat()
            stopSelf(startId)
            NagareCoreManager.shared.onForegroundServiceStopAction()
            return START_NOT_STICKY
        }

        ensureNotificationChannel(this)
        val mode = parseMode(intent?.getStringExtra(EXTRA_MODE))
        val streamingActive = intent?.getBooleanExtra(EXTRA_STREAMING_ACTIVE, false)
            ?: (mode != TorrentForegroundMode.DATA_SYNC)
        val downloadingActive = intent?.getBooleanExtra(EXTRA_DOWNLOADING_ACTIVE, false)
            ?: (mode != TorrentForegroundMode.MEDIA_PLAYBACK)
        val activeTitle = intent?.getStringExtra(EXTRA_TITLE)
        val downloadCount = intent?.getIntExtra(EXTRA_DOWNLOAD_COUNT, 0) ?: 0

        val notification = buildNotification(
            context = this,
            mode = mode,
            streamingActive = streamingActive,
            downloadingActive = downloadingActive,
            activeTitle = activeTitle,
            downloadCount = downloadCount,
        )
        startForegroundCompat(mode, notification)
        return START_NOT_STICKY
    }

    /**
     * Android 15 (API 35+) 6-hour `dataSync` foreground service timeout guard.
     * Immediately releases foreground and stops self to avoid `ForegroundServiceDidNotStopInTimeException`.
     */
    override fun onTimeout(startId: Int, fgsType: Int) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.VANILLA_ICE_CREAM) {
            super.onTimeout(startId, fgsType)
        }
        Log.w(TAG, "TorrentForegroundService timed out (startId=$startId, fgsType=$fgsType); stopping gracefully")
        stopForegroundCompat()
        stopSelf(startId)
        NagareCoreManager.shared.onForegroundServiceTimeout(startId, fgsType)
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        isForegroundActive.set(false)
        super.onDestroy()
    }

    private fun startForegroundCompat(mode: TorrentForegroundMode, notification: Notification) {
        try {
            ServiceCompat.startForeground(
                this,
                NOTIFICATION_ID,
                notification,
                foregroundServiceTypeFor(mode),
            )
            isForegroundActive.set(true)
        } catch (err: Exception) {
            isForegroundActive.set(false)
            // Catch ForegroundServiceStartNotAllowedException (API 31+) or SecurityException cleanly.
            Log.w(TAG, "Failed to enter foreground state for torrent service: ${err.message}", err)
            stopSelf()
        }
    }

    private fun stopForegroundCompat() {
        isForegroundActive.set(false)
        try {
            ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
        } catch (err: Exception) {
            Log.w(TAG, "Failed to stop foreground notification cleanly: ${err.message}")
        }
    }

    companion object {
        private const val TAG = "TorrentForegroundSvc"
        private const val REQUEST_CODE_OPEN_APP = 1001
        private const val REQUEST_CODE_STOP = 1002

        internal val isForegroundActive = AtomicBoolean(false)

        const val CHANNEL_ID = "nagare_torrent_active"
        const val NOTIFICATION_ID = 1041

        const val ACTION_START_OR_UPDATE = "com.nagare.app.core.action.TORRENT_FGS_START"
        const val ACTION_STOP = "com.nagare.app.core.action.TORRENT_FGS_STOP"

        const val EXTRA_MODE = "mode"
        const val EXTRA_TITLE = "title"
        const val EXTRA_DOWNLOAD_COUNT = "download_count"
        const val EXTRA_STREAMING_ACTIVE = "streaming_active"
        const val EXTRA_DOWNLOADING_ACTIVE = "downloading_active"

        fun createStartIntent(
            context: Context,
            mode: TorrentForegroundMode,
            activity: TorrentActivitySnapshot,
        ): Intent = Intent(context, TorrentForegroundService::class.java).apply {
            action = ACTION_START_OR_UPDATE
            putExtra(EXTRA_MODE, mode.name)
            putExtra(EXTRA_TITLE, activity.activeTitle)
            putExtra(EXTRA_DOWNLOAD_COUNT, activity.downloadCount)
            putExtra(EXTRA_STREAMING_ACTIVE, activity.streamingActive)
            putExtra(EXTRA_DOWNLOADING_ACTIVE, activity.downloadingActive)
        }

        fun ensureNotificationChannel(context: Context) {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
            val manager = context.getSystemService(NotificationManager::class.java) ?: return
            if (manager.getNotificationChannel(CHANNEL_ID) != null) return
            val channel = NotificationChannel(
                CHANNEL_ID,
                "磁力传输与播放",
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                description = "在后台保持边下边播与磁力下载连接"
                setShowBadge(false)
                enableLights(false)
                enableVibration(false)
            }
            manager.createNotificationChannel(channel)
        }

        internal fun updateNotification(
            context: Context,
            mode: TorrentForegroundMode,
            activity: TorrentActivitySnapshot,
            notificationBuilder: (Context, TorrentForegroundMode, TorrentActivitySnapshot) -> Notification = { ctx, m, act ->
                buildNotification(
                    context = ctx,
                    mode = m,
                    streamingActive = act.streamingActive,
                    downloadingActive = act.downloadingActive,
                    activeTitle = act.activeTitle,
                    downloadCount = act.downloadCount,
                )
            },
            notifyAction: (Context, Int, Notification) -> Unit = { ctx, id, notification ->
                ctx.getSystemService(NotificationManager::class.java)?.notify(id, notification)
            },
        ): Boolean {
            if (!isForegroundActive.get()) return false
            ensureNotificationChannel(context)
            val notification = notificationBuilder(context, mode, activity)
            if (!isForegroundActive.get()) return false
            return try {
                notifyAction(context, NOTIFICATION_ID, notification)
                true
            } catch (err: SecurityException) {
                Log.w(TAG, "Notification permission denied while updating torrent status: ${err.message}")
                false
            } catch (err: Exception) {
                Log.w(TAG, "Failed to update torrent notification: ${err.message}")
                false
            }
        }

        internal fun buildNotification(
            context: Context,
            mode: TorrentForegroundMode,
            streamingActive: Boolean,
            downloadingActive: Boolean,
            activeTitle: String?,
            downloadCount: Int,
        ): Notification {
            val contentTitle = when (mode) {
                TorrentForegroundMode.MEDIA_PLAYBACK -> "正在边下边播"
                TorrentForegroundMode.DATA_SYNC -> {
                    if (downloadCount > 1) "正在下载（$downloadCount 个磁力任务）" else "正在磁力下载"
                }
                TorrentForegroundMode.MEDIA_PLAYBACK_AND_DATA_SYNC -> "正在边下边播与下载"
            }
            val contentText = activeTitle?.takeIf { it.isNotBlank() } ?: "点击返回 tomoru"
            val smallIcon = if (streamingActive) {
                android.R.drawable.ic_media_play
            } else {
                android.R.drawable.stat_sys_download
            }

            val launchIntent = Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            val contentPendingIntent = PendingIntent.getActivity(
                context,
                REQUEST_CODE_OPEN_APP,
                launchIntent,
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
            )

            val stopIntent = Intent(context, TorrentForegroundService::class.java).apply {
                action = ACTION_STOP
            }
            val stopPendingIntent = PendingIntent.getService(
                context,
                REQUEST_CODE_STOP,
                stopIntent,
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
            )

            val category = if (streamingActive || !downloadingActive) {
                NotificationCompat.CATEGORY_TRANSPORT
            } else {
                NotificationCompat.CATEGORY_PROGRESS
            }

            return NotificationCompat.Builder(context, CHANNEL_ID)
                .setSmallIcon(smallIcon)
                .setContentTitle(contentTitle)
                .setContentText(contentText)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .setSilent(true)
                .setCategory(category)
                .setPriority(NotificationCompat.PRIORITY_LOW)
                .setContentIntent(contentPendingIntent)
                .addAction(android.R.drawable.ic_media_pause, "停止", stopPendingIntent)
                .build()
        }

        internal fun foregroundServiceTypeFor(mode: TorrentForegroundMode): Int {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return 0
            return when (mode) {
                TorrentForegroundMode.MEDIA_PLAYBACK ->
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK
                TorrentForegroundMode.DATA_SYNC ->
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
                TorrentForegroundMode.MEDIA_PLAYBACK_AND_DATA_SYNC ->
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK or
                        ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
            }
        }

        private fun parseMode(raw: String?): TorrentForegroundMode {
            if (raw.isNullOrBlank()) return TorrentForegroundMode.DATA_SYNC
            return runCatching { TorrentForegroundMode.valueOf(raw) }
                .getOrDefault(TorrentForegroundMode.DATA_SYNC)
        }
    }
}

/**
 * Abstracts Android `startForegroundService` / `stopService` so [NagareCoreManager] remains testable on JVM.
 */
interface TorrentServiceController {
    fun startOrUpdate(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot)
    fun updateNotification(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot)
    fun stop()
}

internal class AndroidTorrentServiceController(
    private val appContext: Context,
    private val stopServiceAction: (Context) -> Unit = { ctx ->
        ctx.stopService(Intent(ctx, TorrentForegroundService::class.java))
    },
    private val cancelNotificationAction: (Context, Int) -> Unit = { ctx, id ->
        NotificationManagerCompat.from(ctx).cancel(id)
    },
) : TorrentServiceController {
    override fun startOrUpdate(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot) {
        TorrentForegroundService.ensureNotificationChannel(appContext)
        val intent = TorrentForegroundService.createStartIntent(appContext, mode, activity)
        try {
            ContextCompat.startForegroundService(appContext, intent)
        } catch (err: Exception) {
            Log.w(TAG, "Unable to start TorrentForegroundService: ${err.message}")
        }
    }

    override fun updateNotification(mode: TorrentForegroundMode, activity: TorrentActivitySnapshot) {
        TorrentForegroundService.updateNotification(appContext, mode, activity)
    }

    override fun stop() {
        TorrentForegroundService.isForegroundActive.set(false)
        try {
            stopServiceAction(appContext)
        } catch (err: Exception) {
            Log.w(TAG, "Unable to stop TorrentForegroundService: ${err.message}")
        }
        try {
            cancelNotificationAction(appContext, TorrentForegroundService.NOTIFICATION_ID)
        } catch (err: Exception) {
            Log.w(TAG, "Unable to cancel torrent notification: ${err.message}")
        }
    }

    companion object {
        private const val TAG = "TorrentSvcController"
    }
}
