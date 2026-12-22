package com.nagare.app.core

import java.net.Proxy
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody

/**
 * Abstraction for querying and stopping active torrent work on the loopback Go core.
 */
interface TorrentActivityClient {
    /**
     * Queries the current torrent streaming/download activity.
     * Returns null when the endpoint cannot be reached transiently (e.g. during shutdown).
     */
    suspend fun fetchActivity(endpoint: CoreEndpoint): TorrentActivitySnapshot?

    /**
     * Requests the Go core to stop active torrent streaming and pause active downloads.
     */
    suspend fun stopActiveWork(endpoint: CoreEndpoint)
}

internal class HttpTorrentActivityClient(
    private val httpClient: OkHttpClient = defaultLoopbackClient(),
) : TorrentActivityClient {

    private val json = Json {
        ignoreUnknownKeys = true
    }

    override suspend fun fetchActivity(endpoint: CoreEndpoint): TorrentActivitySnapshot? =
        withContext(Dispatchers.IO) {
            if (!endpoint.running || endpoint.baseUrl.isBlank()) return@withContext null

            val activityResp = getJson(endpoint, "/api/mobile/torrent/activity")
            if (activityResp != null) {
                val (code, body) = activityResp
                if (code in 200..299) {
                    val decoded = runCatching {
                        json.decodeFromString(Envelope.serializer(MobileActivityPayload.serializer()), body)
                    }.getOrNull()
                    if (decoded?.success == true && decoded.data != null) {
                        val d = decoded.data
                        return@withContext TorrentActivitySnapshot(
                            streamingActive = d.streamingActive,
                            downloadingActive = d.downloadingActive,
                            activeTitle = d.activeTitle?.takeIf { it.isNotBlank() },
                            downloadCount = d.downloadCount,
                        )
                    }
                }
                if (code != 404) {
                    return@withContext null
                }
            }

            // Fallback for mocks or endpoints exposing standard /api/torrent/status + /api/downloads.
            val status = fetchLegacyTorrentStatus(endpoint)
            val downloads = fetchLegacyDownloads(endpoint)
            if (status == null && downloads == null) {
                return@withContext null
            }
            val activeDownloads = downloads.orEmpty().filter {
                it.state == "metadata" || it.state == "downloading"
            }
            val streamingActive = status?.active == true
            val streamTitle = status?.name?.takeIf { it.isNotBlank() }
                ?: status?.fileName?.takeIf { it.isNotBlank() }
            val dlTitle = activeDownloads.firstOrNull()?.let { task ->
                task.name?.takeIf { it.isNotBlank() } ?: task.title.takeIf { it.isNotBlank() }
            }
            TorrentActivitySnapshot(
                streamingActive = streamingActive,
                downloadingActive = activeDownloads.isNotEmpty(),
                activeTitle = if (streamingActive) (streamTitle ?: dlTitle) else dlTitle,
                downloadCount = activeDownloads.size,
            )
        }

    override suspend fun stopActiveWork(endpoint: CoreEndpoint) {
        withContext(Dispatchers.IO) {
            if (!endpoint.running || endpoint.baseUrl.isBlank()) return@withContext
            val pauseCode = postEmpty(endpoint, "/api/mobile/torrent/pause")
            if (pauseCode == 404) {
                postEmpty(endpoint, "/api/torrent/stop")
            }
        }
    }

    private fun fetchLegacyTorrentStatus(endpoint: CoreEndpoint): LegacyTorrentStatusPayload? {
        val (code, body) = getJson(endpoint, "/api/torrent/status") ?: return null
        if (code == 503) return LegacyTorrentStatusPayload(active = false)
        if (code !in 200..299) return null
        return runCatching {
            json.decodeFromString(Envelope.serializer(LegacyTorrentStatusPayload.serializer()), body)
        }.getOrNull()?.takeIf { it.success }?.data
    }

    private fun fetchLegacyDownloads(endpoint: CoreEndpoint): List<LegacyDownloadItemPayload>? {
        val (code, body) = getJson(endpoint, "/api/downloads") ?: return null
        if (code == 503) return emptyList()
        if (code !in 200..299) return null
        return runCatching {
            json.decodeFromString(Envelope.serializer(LegacyDownloadsPayload.serializer()), body)
        }.getOrNull()?.takeIf { it.success }?.data?.downloads
    }

    private fun getJson(endpoint: CoreEndpoint, path: String): Pair<Int, String>? {
        val url = "${endpoint.baseUrl.trimEnd('/')}$path"
        val req = Request.Builder()
            .url(url)
            .header("Accept", "application/json")
            .applyAuthHeaders(endpoint.token)
            .get()
            .build()
        return runCatching {
            httpClient.newCall(req).execute().use { resp ->
                resp.code to (resp.body?.string().orEmpty())
            }
        }.getOrNull()
    }

    private fun postEmpty(endpoint: CoreEndpoint, path: String): Int {
        val url = "${endpoint.baseUrl.trimEnd('/')}$path"
        val req = Request.Builder()
            .url(url)
            .header("Accept", "application/json")
            .applyAuthHeaders(endpoint.token)
            .post("{}".toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return runCatching {
            httpClient.newCall(req).execute().use { it.code }
        }.getOrDefault(0)
    }

    private fun Request.Builder.applyAuthHeaders(token: String): Request.Builder {
        if (token.isNotBlank()) {
            header(HEADER_AUTHORIZATION, "Bearer $token")
            header(HEADER_NAGARE_TOKEN, token)
        }
        return this
    }

    @Serializable
    private data class Envelope<T>(
        val success: Boolean = false,
        val data: T? = null,
    )

    @Serializable
    private data class MobileActivityPayload(
        val streamingActive: Boolean = false,
        val downloadingActive: Boolean = false,
        val activeTitle: String? = null,
        val downloadCount: Int = 0,
    )

    @Serializable
    private data class LegacyTorrentStatusPayload(
        val active: Boolean = false,
        val name: String? = null,
        val fileName: String? = null,
    )

    @Serializable
    private data class LegacyDownloadItemPayload(
        val title: String = "",
        val name: String? = null,
        val state: String = "",
    )

    @Serializable
    private data class LegacyDownloadsPayload(
        val downloads: List<LegacyDownloadItemPayload> = emptyList(),
    )

    companion object {
        private const val HEADER_AUTHORIZATION = "Authorization"
        private const val HEADER_NAGARE_TOKEN = "X-Nagare-Token"
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()

        private fun defaultLoopbackClient(): OkHttpClient = OkHttpClient.Builder()
            .proxy(Proxy.NO_PROXY)
            .connectTimeout(2, TimeUnit.SECONDS)
            .readTimeout(3, TimeUnit.SECONDS)
            .writeTimeout(3, TimeUnit.SECONDS)
            .build()
    }
}
