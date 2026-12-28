package com.nagare.app.core

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

@Serializable
data class RqbitV2Handshake(
    val protocol: Int = 0,
    val instance: String = "",
    val port: Int = 0,
    val build: String = "",
)

@Serializable
data class RqbitV2BridgeResponse(
    val ok: Boolean = false,
    val state: String? = null,
    val error: String? = null,
    val handshake: RqbitV2Handshake? = null,
)

@Serializable
data class RqbitV2StartupConfig(
    val protocol: Int = 1,
    val instance: String,
    val token: String,
    @SerialName("stream_dir") val streamDir: String,
    @SerialName("download_dir") val downloadDir: String,
    @SerialName("download_state_dir") val downloadStateDir: String = "",
    @SerialName("download_dht_dir") val downloadDhtDir: String = "",
    @SerialName("fd_limit") val fdLimit: Int = 32,
    val build: String = "",
    val offline: Boolean = false,
) {
    override fun toString(): String =
        "RqbitV2StartupConfig(protocol=$protocol, instance=$instance, token=[REDACTED], fdLimit=$fdLimit, offline=$offline)"
}

interface RqbitV2Bridge {
    fun start(configJson: String): String
    fun health(): String
    fun stop(): String
}

/**
 * Panic-safe JNI bridge to `libnagare_rqbit.so`.
 *
 * The Rust runtime enforces idempotent start/stop and catches all panics before
 * returning JSON envelopes over JNI. Management tokens are kept in memory only.
 */
object NagareRqbitBridge : RqbitV2Bridge {
    private const val LIB_NAME = "nagare_rqbit"
    private val supportedAbis = setOf("arm64-v8a", "x86_64")

    @Volatile
    private var loadError: String? = null

    private val isLoaded: Boolean by lazy {
        val abi = android.os.Build.SUPPORTED_ABIS.firstOrNull().orEmpty()
        if (abi.isNotEmpty() && abi !in supportedAbis) {
            loadError = "unsupported ABI for nagare_rqbit: $abi"
            return@lazy false
        }
        try {
            System.loadLibrary(LIB_NAME)
            true
        } catch (err: UnsatisfiedLinkError) {
            loadError = err.message ?: "failed to load native library $LIB_NAME"
            false
        }
    }

    external fun nativeStart(configJson: String): String
    external fun nativeHealth(): String
    external fun nativeStop(): String

    override fun start(configJson: String): String =
        if (isLoaded) nativeStart(configJson) else unavailableJson()

    override fun health(): String =
        if (isLoaded) nativeHealth() else unavailableJson()

    override fun stop(): String =
        if (isLoaded) nativeStop() else unavailableJson()

    fun parseResponse(json: Json, raw: String): RqbitV2BridgeResponse = try {
        json.decodeFromString(RqbitV2BridgeResponse.serializer(), raw)
    } catch (_: Exception) {
        RqbitV2BridgeResponse(ok = false, error = "invalid nagare_rqbit JNI response")
    }

    fun encodeStartupConfig(json: Json, config: RqbitV2StartupConfig): String =
        json.encodeToString(RqbitV2StartupConfig.serializer(), config)

    private fun unavailableJson(): String {
        val raw = loadError ?: "native library $LIB_NAME is not loaded"
        val escaped = buildString(raw.length) {
            for (ch in raw) {
                when (ch) {
                    '\\' -> append("\\\\")
                    '"' -> append("\\\"")
                    '\n' -> append("\\n")
                    '\r' -> append("\\r")
                    '\t' -> append("\\t")
                    else -> if (ch.code < 0x20) append(' ') else append(ch)
                }
            }
        }
        return """{"ok":false,"error":"$escaped"}"""
    }
}
