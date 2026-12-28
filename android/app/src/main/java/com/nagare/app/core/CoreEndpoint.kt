package com.nagare.app.core

import kotlinx.serialization.Serializable

/**
 * Runtime loopback endpoint exposed by the embedded Go core (`internal/mobile`).
 */
@Serializable
data class CoreEndpoint(
    val baseUrl: String = "",
    val port: Int = 0,
    val token: String = "",
    val running: Boolean = false,
) {
    override fun toString(): String =
        "CoreEndpoint(baseUrl=$baseUrl, port=$port, token=[REDACTED], running=$running)"
}

/**
 * Startup configuration serialized to `nagare_mobile_start(config_json)`.
 */
@Serializable
data class CoreStartConfig(
    val dataDir: String,
    val cacheDir: String,
    val animegoBaseUrl: String = "",
    val version: String = "",
    val memoryLimitMiB: Long = DEFAULT_MEMORY_LIMIT_MIB,
    val bundledSourceExecutable: String = "",
    val bundledSourceRoot: String = "",
    val btMode: String = "",
    val v2Port: Int = 0,
    val v2Instance: String = "",
    val v2Token: String = "",
) {
    override fun toString(): String =
        "CoreStartConfig(version=$version, btMode=$btMode, v2Port=$v2Port, v2Token=[REDACTED])"

    companion object {
        const val DEFAULT_MEMORY_LIMIT_MIB: Long = 256L
    }
}

/**
 * Wire envelope returned by all C ABI calls (`nagare_mobile_*`).
 */
@Serializable
data class CoreBridgeResponse(
    val ok: Boolean = false,
    val endpoint: CoreEndpoint? = null,
    val error: String? = null,
)

/**
 * Observable lifecycle state of the embedded Go core.
 */
sealed interface CoreState {
    data object Starting : CoreState
    data class Running(val endpoint: CoreEndpoint) : CoreState
    data object Suspended : CoreState
    data class Error(val message: String) : CoreState
}
