package com.nagare.app.player

import android.content.Context
import android.net.Uri
import android.view.View
import androidx.annotation.OptIn
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.PlaybackParameters
import androidx.media3.common.Player
import androidx.media3.common.TrackSelectionOverride
import androidx.media3.common.Tracks
import androidx.media3.common.util.UnstableApi
import androidx.media3.datasource.DefaultDataSource
import androidx.media3.datasource.DefaultHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.source.DefaultMediaSourceFactory
import androidx.media3.ui.PlayerView
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

/**
 * AndroidX Media3 ExoPlayer implementation of [PlayerEngine].
 * Supports local files (`file://`, `content://`) and authenticated loopback
 * HTTP streams (`/api/mobile/media?fileId=...`).
 */
@OptIn(UnstableApi::class)
class ExoPlayerEngine(
    private val appContext: Context,
) : PlayerEngine {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val httpFactory = DefaultHttpDataSource.Factory()
        .setAllowCrossProtocolRedirects(false)
    private val dataSourceFactory = DefaultDataSource.Factory(appContext, httpFactory)

    private val exoPlayer: ExoPlayer = ExoPlayer.Builder(appContext)
        .setMediaSourceFactory(DefaultMediaSourceFactory(dataSourceFactory))
        .build()

    private val _snapshot = MutableStateFlow(PlayerSnapshot())
    override val snapshot: StateFlow<PlayerSnapshot> = _snapshot.asStateFlow()

    private var positionTickerJob: Job? = null
    private var attachedView: PlayerView? = null

    private val listener = object : Player.Listener {
        override fun onIsPlayingChanged(isPlaying: Boolean) {
            publishSnapshot()
            if (isPlaying) startTicker() else stopTicker()
        }

        override fun onPlaybackStateChanged(playbackState: Int) {
            publishSnapshot()
            if (playbackState == Player.STATE_ENDED || playbackState == Player.STATE_IDLE) {
                stopTicker()
            }
        }

        override fun onPlaybackParametersChanged(playbackParameters: PlaybackParameters) {
            publishSnapshot()
        }

        override fun onTracksChanged(tracks: Tracks) {
            publishSnapshot()
        }

        override fun onPositionDiscontinuity(
            oldPosition: Player.PositionInfo,
            newPosition: Player.PositionInfo,
            reason: Int,
        ) {
            publishSnapshot()
        }

        override fun onPlayerError(error: PlaybackException) {
            _snapshot.value = _snapshot.value.copy(
                isPlaying = false,
                isBuffering = false,
                errorMessage = error.localizedMessage ?: "无法播放该视频文件",
            )
            stopTicker()
        }
    }

    init {
        exoPlayer.addListener(listener)
    }

    override fun open(
        uri: Uri,
        headers: Map<String, String>,
        startPositionMs: Long,
        autoPlay: Boolean,
    ) {
        val isLoopback = uri.scheme.equals("http", ignoreCase = true) &&
            (uri.host == "127.0.0.1" || uri.host == "localhost")
        httpFactory.setDefaultRequestProperties(if (isLoopback) headers else emptyMap())
        val item = MediaItem.fromUri(uri)
        _snapshot.value = _snapshot.value.copy(
            isEnded = false,
            errorMessage = null,
        )
        exoPlayer.setMediaItem(item, startPositionMs.coerceAtLeast(0L))
        exoPlayer.playWhenReady = autoPlay
        exoPlayer.prepare()
        publishSnapshot()
    }

    override fun play() {
        exoPlayer.playWhenReady = true
        exoPlayer.play()
        publishSnapshot()
    }

    override fun pause() {
        exoPlayer.pause()
        publishSnapshot()
    }

    override fun togglePlayPause() {
        if (exoPlayer.isPlaying) {
            pause()
        } else {
            if (exoPlayer.playbackState == Player.STATE_ENDED) {
                exoPlayer.seekTo(0L)
            }
            play()
        }
    }

    override fun seekTo(positionMs: Long) {
        val dur = exoPlayer.duration
        val clamped = if (dur != C.TIME_UNSET && dur > 0L) {
            positionMs.coerceIn(0L, dur)
        } else {
            positionMs.coerceAtLeast(0L)
        }
        exoPlayer.seekTo(clamped)
        publishSnapshot()
    }

    override fun seekBy(deltaMs: Long) {
        seekTo(exoPlayer.currentPosition + deltaMs)
    }

    override fun setSpeed(speed: Float) {
        val clamped = speed.coerceIn(0.5f, 2.0f)
        exoPlayer.playbackParameters = PlaybackParameters(clamped)
        publishSnapshot()
    }

    override fun selectAudioTrack(trackId: String) {
        val target = _snapshot.value.audioTracks.firstOrNull { it.id == trackId } ?: return
        val group = exoPlayer.currentTracks.groups.getOrNull(target.groupIndex) ?: return
        val builder = exoPlayer.trackSelectionParameters
            .buildUpon()
            .setTrackTypeDisabled(C.TRACK_TYPE_AUDIO, false)
            .setOverrideForType(TrackSelectionOverride(group.mediaTrackGroup, listOf(target.trackIndex)))
        exoPlayer.trackSelectionParameters = builder.build()
        publishSnapshot()
    }

    override fun selectSubtitleTrack(trackId: String?) {
        val builder = exoPlayer.trackSelectionParameters.buildUpon()
        if (trackId == null) {
            builder
                .clearOverridesOfType(C.TRACK_TYPE_TEXT)
                .setTrackTypeDisabled(C.TRACK_TYPE_TEXT, true)
        } else {
            val target = _snapshot.value.subtitleTracks.firstOrNull { it.id == trackId } ?: return
            val group = exoPlayer.currentTracks.groups.getOrNull(target.groupIndex) ?: return
            builder
                .setTrackTypeDisabled(C.TRACK_TYPE_TEXT, false)
                .setOverrideForType(TrackSelectionOverride(group.mediaTrackGroup, listOf(target.trackIndex)))
        }
        exoPlayer.trackSelectionParameters = builder.build()
        publishSnapshot()
    }

    override fun stop() {
        stopTicker()
        exoPlayer.stop()
        publishSnapshot()
    }

    override fun release() {
        stopTicker()
        attachedView?.player = null
        attachedView = null
        exoPlayer.removeListener(listener)
        exoPlayer.release()
        scope.cancel()
    }

    override fun createVideoView(context: Context): View {
        attachedView?.player = null
        val view = PlayerView(context).apply {
            useController = false
            keepScreenOn = false
            setShowBuffering(PlayerView.SHOW_BUFFERING_NEVER)
            player = exoPlayer
        }
        attachedView = view
        return view
    }

    private fun startTicker() {
        if (positionTickerJob?.isActive == true) return
        positionTickerJob = scope.launch {
            while (isActive) {
                publishSnapshot()
                delay(100L)
            }
        }
    }

    private fun stopTicker() {
        positionTickerJob?.cancel()
        positionTickerJob = null
    }

    private fun publishSnapshot() {
        val duration = exoPlayer.duration.takeIf { it != C.TIME_UNSET && it > 0L } ?: 0L
        val position = exoPlayer.currentPosition.coerceAtLeast(0L)
        val buffered = exoPlayer.bufferedPosition.coerceAtLeast(0L)
        val (audio, subs) = extractTracks(exoPlayer.currentTracks)

        _snapshot.value = PlayerSnapshot(
            isPlaying = exoPlayer.isPlaying,
            isBuffering = exoPlayer.playbackState == Player.STATE_BUFFERING,
            isEnded = exoPlayer.playbackState == Player.STATE_ENDED,
            positionMs = position,
            durationMs = duration,
            bufferedMs = buffered,
            speed = exoPlayer.playbackParameters.speed,
            audioTracks = audio,
            subtitleTracks = subs,
            errorMessage = _snapshot.value.errorMessage,
        )
    }

    private fun extractTracks(tracks: Tracks): Pair<List<PlayerTrackInfo>, List<PlayerTrackInfo>> {
        val audio = mutableListOf<PlayerTrackInfo>()
        val subs = mutableListOf<PlayerTrackInfo>()

        tracks.groups.forEachIndexed { groupIdx, group ->
            val type = group.type
            if (type != C.TRACK_TYPE_AUDIO && type != C.TRACK_TYPE_TEXT) return@forEachIndexed
            for (trackIdx in 0 until group.length) {
                if (!group.isTrackSupported(trackIdx)) continue
                val format = group.getTrackFormat(trackIdx)
                val lang = format.language?.takeIf { it.isNotBlank() && it != "und" }
                val baseLabel = format.label?.takeIf { it.isNotBlank() }
                    ?: lang
                    ?: if (type == C.TRACK_TYPE_AUDIO) "音轨 ${audio.size + 1}" else "字幕 ${subs.size + 1}"
                val info = PlayerTrackInfo(
                    id = "$type:$groupIdx:$trackIdx",
                    groupIndex = groupIdx,
                    trackIndex = trackIdx,
                    label = baseLabel,
                    language = lang,
                    selected = group.isTrackSelected(trackIdx),
                )
                if (type == C.TRACK_TYPE_AUDIO) audio.add(info) else subs.add(info)
            }
        }
        return audio to subs
    }
}
