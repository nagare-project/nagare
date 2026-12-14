package com.nagare.app.player

import android.content.Context
import android.net.Uri
import android.view.View
import kotlinx.coroutines.flow.StateFlow

data class PlayerTrackInfo(
    val id: String,
    val groupIndex: Int,
    val trackIndex: Int,
    val label: String,
    val language: String? = null,
    val selected: Boolean = false,
)

data class PlayerSnapshot(
    val isPlaying: Boolean = false,
    val isBuffering: Boolean = false,
    val isEnded: Boolean = false,
    val positionMs: Long = 0L,
    val durationMs: Long = 0L,
    val bufferedMs: Long = 0L,
    val speed: Float = 1.0f,
    val audioTracks: List<PlayerTrackInfo> = emptyList(),
    val subtitleTracks: List<PlayerTrackInfo> = emptyList(),
    val errorMessage: String? = null,
)

/**
 * Backend-agnostic playback engine interface so Media3 ExoPlayer can be
 * swapped with or complemented by a future libmpv-android backend without
 * modifying the Compose UI or PlayerViewModel.
 */
interface PlayerEngine {
    val snapshot: StateFlow<PlayerSnapshot>

    fun open(
        uri: Uri,
        headers: Map<String, String> = emptyMap(),
        startPositionMs: Long = 0L,
        autoPlay: Boolean = true,
    )

    fun play()
    fun pause()
    fun togglePlayPause()
    fun seekTo(positionMs: Long)
    fun seekBy(deltaMs: Long)
    fun setSpeed(speed: Float)
    fun selectAudioTrack(trackId: String)
    fun selectSubtitleTrack(trackId: String?)
    fun stop()
    fun release()

    /**
     * Creates a native View bound to this engine's video output (with built-in
     * transport controls disabled so the Compose HUD owns all controls).
     */
    fun createVideoView(context: Context): View
}
