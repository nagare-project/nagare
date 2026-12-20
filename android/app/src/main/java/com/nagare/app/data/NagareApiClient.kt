package com.nagare.app.data

import android.content.Context
import coil.ImageLoader
import com.nagare.app.core.CoreEndpoint
import java.io.IOException
import java.net.Proxy
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.KSerializer
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response

/**
 * Thrown when the embedded Go HTTP API returns an error envelope or non-2xx HTTP status.
 */
class NagareApiException(
    val statusCode: Int,
    override val message: String,
    val code: String? = null,
) : IOException(message)

/**
 * Suspend-based typed OkHttp client for the embedded loopback Go API.
 *
 * Attaches both `Authorization: Bearer <token>` and `X-Nagare-Token: <token>` (required by
 * `internal/httpserver` auth and CSRF guards).
 */
class NagareApiClient(
    private val endpointProvider: () -> CoreEndpoint?,
    private val httpClient: OkHttpClient = defaultHttpClient(),
    private val json: Json = NagareJson,
) {
    constructor(
        endpoint: CoreEndpoint,
        httpClient: OkHttpClient = defaultHttpClient(),
        json: Json = NagareJson,
    ) : this(endpointProvider = { endpoint }, httpClient = httpClient, json = json)

    constructor(
        baseUrl: String,
        token: String,
        httpClient: OkHttpClient = defaultHttpClient(),
        json: Json = NagareJson,
    ) : this(
        endpoint = CoreEndpoint(baseUrl = baseUrl, port = 0, token = token, running = true),
        httpClient = httpClient,
        json = json,
    )

    // ---------- Catalog ----------

    suspend fun getDiscover(): DiscoverResponse =
        get("/api/discover", DiscoverResponse.serializer())

    suspend fun getMoreGems(): GemsResponse =
        get("/api/discover/gems", GemsResponse.serializer())

    suspend fun getSeasonal(season: String, year: Int): SeasonalResponse =
        get(
            path = "/api/seasonal",
            serializer = SeasonalResponse.serializer(),
            query = mapOf("season" to season, "year" to year.toString()),
        )

    suspend fun getSchedule(): ScheduleResponse =
        get("/api/schedule", ScheduleResponse.serializer())

    suspend fun getTop(
        year: Int? = null,
        format: String? = null,
        season: String? = null,
        genre: String? = null,
    ): TopResponse {
        val query = buildMap {
            if (year != null) put("year", year.toString())
            if (!format.isNullOrBlank()) put("format", format)
            if (!season.isNullOrBlank()) put("season", season)
            if (!genre.isNullOrBlank()) put("genre", genre)
        }
        return get("/api/top", TopResponse.serializer(), query)
    }

    suspend fun getDetail(anilistId: Int): AnimeDetailResponse =
        get("/api/anime/$anilistId", AnimeDetailResponse.serializer())

    suspend fun searchCatalog(query: String): CatalogSearchResponse =
        get(
            path = "/api/catalog/search",
            serializer = CatalogSearchResponse.serializer(),
            query = mapOf("q" to query),
        )

    // ---------- Library ----------

    suspend fun getLibrary(): LibraryResponse =
        get("/api/library", LibraryResponse.serializer())

    suspend fun addFolder(path: String): AddFolderResponse =
        post(
            path = "/api/library/folders",
            body = json.encodeToString(AddFolderRequest(path = path)),
            serializer = AddFolderResponse.serializer(),
        )

    suspend fun removeFolder(folderId: String) {
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/library/folders", emptyMap())
            .newBuilder()
            .addPathSegment(folderId)
            .build()
        val request = baseRequestBuilder(ep, url).delete().build()
        executeAndCheck(request)
    }

    suspend fun rescanLibrary(): RescanResponse =
        post(
            path = "/api/library/rescan",
            body = EMPTY_JSON_OBJECT,
            serializer = RescanResponse.serializer(),
        )

    // ---------- Lists & Auth ----------

    suspend fun getLists(): ListsResponse =
        get("/api/lists", ListsResponse.serializer())

    suspend fun saveListEntry(
        anilistId: Int,
        status: String,
        currentEpisode: Int = 0,
        score: Int? = null,
    ): ListEntry = post(
        path = "/api/lists/$anilistId",
        body = json.encodeToString(
            SaveListEntryRequest(
                status = status,
                currentEpisode = currentEpisode,
                score = score,
            ),
        ),
        serializer = ListEntry.serializer(),
    )

    suspend fun deleteListEntry(anilistId: Int) {
        deleteUnit("/api/lists/$anilistId")
    }

    suspend fun login(email: String, password: String): AuthUser {
        val response = post(
            path = "/api/animego/login",
            body = json.encodeToString(LoginRequest(email = email, password = password)),
            serializer = AuthLoginResponse.serializer(),
        )
        return response.user
    }

    suspend fun logout() {
        postUnit("/api/animego/logout", EMPTY_JSON_OBJECT)
    }

    // ---------- Settings & Cache ----------

    suspend fun getSettings(): SettingsResponse =
        get("/api/settings", SettingsResponse.serializer())

    suspend fun clearCoverCache(): CoverCacheClearResponse =
        post(
            path = "/api/cover-cache/clear",
            body = EMPTY_JSON_OBJECT,
            serializer = CoverCacheClearResponse.serializer(),
        )

    // ---------- Mobile Danmaku / Progress / Episode Nav ----------

    suspend fun getMobileDanmaku(fileId: String): MobileDanmakuResponse =
        get(
            path = "/api/mobile/danmaku",
            serializer = MobileDanmakuResponse.serializer(),
            query = mapOf("fileId" to fileId),
        )

    suspend fun updateDanmakuStyle(
        fileId: String,
        opacity: Int? = null,
        area: Double? = null,
        fontSize: Int? = null,
        scrollDur: Double? = null,
    ): MobileDanmakuResponse = post(
        path = "/api/mobile/danmaku/style",
        body = json.encodeToString(
            MobileDanmakuStyleRequest(
                fileId = fileId,
                opacity = opacity,
                area = area,
                fontSize = fontSize,
                scrollDur = scrollDur,
            ),
        ),
        serializer = MobileDanmakuResponse.serializer(),
    )

    suspend fun setDanmakuVisible(visible: Boolean): MobileDanmakuVisibleResponse = post(
        path = "/api/mobile/danmaku/visible",
        body = json.encodeToString(MobileDanmakuVisibleRequest(visible = visible)),
        serializer = MobileDanmakuVisibleResponse.serializer(),
    )

    suspend fun resetDanmakuStyle(fileId: String): MobileDanmakuResponse = post(
        path = "/api/mobile/danmaku/reset",
        body = json.encodeToString(MobileDanmakuResetRequest(fileId = fileId)),
        serializer = MobileDanmakuResponse.serializer(),
    )

    suspend fun switchDanmakuSource(
        fileId: String,
        episodeId: Long,
        dandanAnimeId: Long = 0L,
        bgmId: Int = 0,
        animeTitle: String = "",
    ): MobileDanmakuResponse = post(
        path = "/api/mobile/danmaku/source",
        body = json.encodeToString(
            MobileDanmakuSourceRequest(
                fileId = fileId,
                episodeId = episodeId,
                dandanAnimeId = dandanAnimeId,
                bgmId = bgmId,
                animeTitle = animeTitle,
            ),
        ),
        serializer = MobileDanmakuResponse.serializer(),
    )

    suspend fun searchDanmaku(query: String): MobileDanmakuSearchResponse =
        get(
            path = "/api/mobile/danmaku/search",
            serializer = MobileDanmakuSearchResponse.serializer(),
            query = mapOf("q" to query),
        )

    suspend fun getDanmakuEpisodes(
        dandanAnimeId: Long = 0L,
        bgmId: Int = 0,
    ): MobileDanmakuEpisodesResponse {
        val query = buildMap {
            if (dandanAnimeId > 0L) put("dandanAnimeId", dandanAnimeId.toString())
            if (bgmId > 0) put("bgmId", bgmId.toString())
        }
        return get(
            path = "/api/mobile/danmaku/episodes",
            serializer = MobileDanmakuEpisodesResponse.serializer(),
            query = query,
        )
    }

    suspend fun reportProgress(
        fileId: String,
        positionSec: Double,
        durationSec: Double,
    ): MobileProgressResponse = post(
        path = "/api/mobile/progress",
        body = json.encodeToString(
            MobileProgressRequest(
                fileId = fileId,
                positionSec = positionSec,
                durationSec = durationSec,
            ),
        ),
        serializer = MobileProgressResponse.serializer(),
    )

    suspend fun getEpisodeNav(fileId: String): MobileEpisodeNavResponse =
        get(
            path = "/api/mobile/episodes/nav",
            serializer = MobileEpisodeNavResponse.serializer(),
            query = mapOf("fileId" to fileId),
        )

    // ---------- URL & Coil Helpers ----------

    /**
     * Builds the loopback streaming URL for a library [fileId].
     * Callers must attach [authHeaders] on the HTTP player data source rather than passing tokens in query strings.
     */
    fun mediaStreamUrl(fileId: String): String {
        val ep = requireEndpoint()
        return buildUrl(ep.baseUrl, "/api/mobile/media", mapOf("fileId" to fileId)).toString()
    }

    /**
     * Resolves an artwork path (e.g., `/art/<cap>/remote/...`) against the active loopback base URL.
     */
    fun artUrl(path: String): String {
        if (path.isBlank()) return ""
        if (path.startsWith("http://") || path.startsWith("https://")) return path
        val ep = endpointProvider() ?: return path
        val base = ep.baseUrl.trimEnd('/')
        val normalized = if (path.startsWith("/")) path else "/$path"
        return "$base$normalized"
    }

    /**
     * Returns authentication headers for requests to the embedded loopback server.
     */
    fun authHeaders(): Map<String, String> {
        val token = endpointProvider()?.token.orEmpty()
        if (token.isBlank()) return emptyMap()
        return mapOf(
            HEADER_AUTHORIZATION to "$BEARER_PREFIX$token",
            HEADER_NAGARE_TOKEN to token,
        )
    }

    /**
     * Creates a Coil [ImageLoader] that attaches bearer credentials strictly to loopback requests.
     */
    fun createAuthImageLoader(context: Context): ImageLoader {
        val imageClient = httpClient.newBuilder()
            .addNetworkInterceptor { chain ->
                val original = chain.request()
                val host = original.url.host
                val token = endpointProvider()?.token.orEmpty()
                val req = if (token.isNotBlank() && isLoopbackHost(host)) {
                    original.newBuilder()
                        .header(HEADER_AUTHORIZATION, "$BEARER_PREFIX$token")
                        .header(HEADER_NAGARE_TOKEN, token)
                        .build()
                } else {
                    original.newBuilder()
                        .removeHeader(HEADER_AUTHORIZATION)
                        .removeHeader(HEADER_NAGARE_TOKEN)
                        .build()
                }
                chain.proceed(req)
            }
            .build()

        return ImageLoader.Builder(context.applicationContext)
            .okHttpClient(imageClient)
            .crossfade(true)
            .build()
    }

    // ---------- Internal HTTP Machinery ----------

    private suspend fun <T> get(
        path: String,
        serializer: KSerializer<T>,
        query: Map<String, String> = emptyMap(),
    ): T {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrl(ep.baseUrl, path, query))
            .get()
            .build()
        return executeAndDecode(request, serializer)
    }

    private suspend fun <T> post(
        path: String,
        body: String,
        serializer: KSerializer<T>,
    ): T {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrl(ep.baseUrl, path, emptyMap()))
            .post(body.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, serializer)
    }

    private suspend fun postUnit(path: String, body: String) {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrl(ep.baseUrl, path, emptyMap()))
            .post(body.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        executeAndCheck(request)
    }

    private suspend fun deleteUnit(path: String) {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrl(ep.baseUrl, path, emptyMap()))
            .delete()
            .build()
        executeAndCheck(request)
    }

    private fun baseRequestBuilder(endpoint: CoreEndpoint, url: HttpUrl): Request.Builder {
        val builder = Request.Builder()
            .url(url)
            .header("Accept", "application/json")
        if (endpoint.token.isNotBlank()) {
            builder
                .header(HEADER_AUTHORIZATION, "$BEARER_PREFIX${endpoint.token}")
                .header(HEADER_NAGARE_TOKEN, endpoint.token)
        }
        return builder
    }

    private suspend fun <T> executeAndDecode(
        request: Request,
        serializer: KSerializer<T>,
    ): T {
        val (statusCode, rawBody) = executeRaw(request)
        val envelopeSerializer = ApiEnvelope.serializer(serializer)
        val envelope = try {
            json.decodeFromString(envelopeSerializer, rawBody)
        } catch (err: Exception) {
            if (statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
                throw NagareApiException(
                    statusCode = statusCode,
                    message = extractFallbackError(rawBody, statusCode),
                )
            }
            throw NagareApiException(
                statusCode = statusCode,
                message = "failed to decode API response: ${err.message ?: "invalid JSON"}",
            )
        }

        if (!envelope.success || envelope.error != null || statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
            throw NagareApiException(
                statusCode = statusCode,
                message = envelope.error?.message ?: "HTTP $statusCode",
                code = envelope.error?.code,
            )
        }

        return envelope.data ?: throw NagareApiException(
            statusCode = statusCode,
            message = "API response missing data payload",
        )
    }

    private suspend fun executeAndCheck(request: Request) {
        val (statusCode, rawBody) = executeRaw(request)
        if (rawBody.isBlank()) {
            if (statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
                throw NagareApiException(statusCode = statusCode, message = "HTTP $statusCode")
            }
            return
        }
        val envelope = try {
            json.decodeFromString(ApiEnvelope.serializer(JsonElement.serializer()), rawBody)
        } catch (err: Exception) {
            if (statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
                throw NagareApiException(
                    statusCode = statusCode,
                    message = extractFallbackError(rawBody, statusCode),
                )
            }
            throw NagareApiException(
                statusCode = statusCode,
                message = "failed to decode API response: ${err.message ?: "invalid JSON"}",
            )
        }
        if (!envelope.success || envelope.error != null || statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
            throw NagareApiException(
                statusCode = statusCode,
                message = envelope.error?.message ?: "HTTP $statusCode",
                code = envelope.error?.code,
            )
        }
    }

    private suspend fun executeRaw(request: Request): Pair<Int, String> =
        suspendCancellableCoroutine { cont ->
            val call = httpClient.newCall(request)
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) {
                            cont.resumeWithException(e)
                        }
                    }

                    override fun onResponse(call: Call, response: Response) {
                        response.use { res ->
                            val body = try {
                                res.body?.string().orEmpty()
                            } catch (e: IOException) {
                                if (cont.isActive) cont.resumeWithException(e)
                                return
                            }
                            if (cont.isActive) {
                                cont.resume(res.code to body)
                            }
                        }
                    }
                },
            )
        }

    private fun extractFallbackError(rawBody: String, statusCode: Int): String {
        val parsed = runCatching {
            json.decodeFromString(ApiEnvelope.serializer(JsonElement.serializer()), rawBody)
        }.getOrNull()
        return parsed?.error?.message ?: "HTTP $statusCode"
    }

    private fun requireEndpoint(): CoreEndpoint {
        val ep = endpointProvider()
            ?: throw NagareApiException(statusCode = 0, message = "embedded core is not running")
        if (ep.baseUrl.isBlank()) {
            throw NagareApiException(statusCode = 0, message = "embedded core baseUrl is empty")
        }
        return ep
    }

    private fun buildUrl(baseUrl: String, path: String, query: Map<String, String>): HttpUrl {
        val trimmedBase = baseUrl.trimEnd('/')
        val normalizedPath = if (path.startsWith("/")) path else "/$path"
        val builder = "$trimmedBase$normalizedPath".toHttpUrl().newBuilder()
        for ((key, value) in query) {
            builder.addQueryParameter(key, value)
        }
        return builder.build()
    }

    private fun isLoopbackHost(host: String): Boolean =
        host == "127.0.0.1" || host == "localhost"

    companion object {
        const val HEADER_AUTHORIZATION = "Authorization"
        const val HEADER_NAGARE_TOKEN = "X-Nagare-Token"
        private const val BEARER_PREFIX = "Bearer "
        private const val EMPTY_JSON_OBJECT = "{}"
        private const val HTTP_OK_MIN = 200
        private const val HTTP_OK_MAX = 299
        private const val CONNECT_TIMEOUT_SEC = 10L
        private const val READ_TIMEOUT_SEC = 60L
        private const val WRITE_TIMEOUT_SEC = 30L

        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()

        fun defaultHttpClient(): OkHttpClient = OkHttpClient.Builder()
            .proxy(Proxy.NO_PROXY)
            .connectTimeout(CONNECT_TIMEOUT_SEC, TimeUnit.SECONDS)
            .readTimeout(READ_TIMEOUT_SEC, TimeUnit.SECONDS)
            .writeTimeout(WRITE_TIMEOUT_SEC, TimeUnit.SECONDS)
            .build()
    }
}
