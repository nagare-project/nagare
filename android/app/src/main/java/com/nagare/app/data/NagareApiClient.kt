package com.nagare.app.data

import android.content.Context
import coil.ImageLoader
import coil.disk.DiskCache
import coil.key.Keyer
import coil.memory.MemoryCache
import coil.request.Options
import com.nagare.app.core.CoreEndpoint
import java.io.File
import java.io.IOException
import java.net.Proxy
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.KSerializer
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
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

    suspend fun getEpisodeMetadata(anilistId: Int): List<EpisodeMetadata> =
        get(
            path = "/api/anime/$anilistId/episodes",
            serializer = ListSerializer(EpisodeMetadata.serializer()),
        )

    suspend fun getEpisodeOffset(anilistId: Int): EpisodeOffsetResponse =
        get(
            path = "/api/anime/$anilistId/episode-offset",
            serializer = EpisodeOffsetResponse.serializer(),
        )

    suspend fun getTopYears(): TopYearsResponse =
        get(
            path = "/api/top/years",
            serializer = TopYearsResponse.serializer(),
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

    suspend fun setAssociation(
        clusterKey: String,
        mode: String,
        anilistId: Int? = null,
    ): WorkAssociation? = put(
        path = "/api/library/association",
        body = json.encodeToString(
            SetAssociationRequest(
                clusterKey = clusterKey,
                mode = mode,
                anilistId = anilistId,
            ),
        ),
        serializer = AssociationResponse.serializer(),
    ).association

    suspend fun dismissSyncedElsewhere(
        clusterKey: String,
        anilistId: Int,
    ): WorkAssociation? = post(
        path = "/api/library/association/dismiss-synced",
        body = json.encodeToString(
            DismissSyncedRequest(
                clusterKey = clusterKey,
                anilistId = anilistId,
            ),
        ),
        serializer = AssociationResponse.serializer(),
    ).association

    suspend fun browseDirs(path: String = ""): DirListingResponse =
        get(
            path = "/api/fs/dirs",
            serializer = DirListingResponse.serializer(),
            query = mapOf("path" to path),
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

    suspend fun getPlayerStatus(): PlayerStatusResponse =
        get("/api/player/status", PlayerStatusResponse.serializer())

    suspend fun retrySync(): SyncRetryResponse =
        post(
            path = "/api/player/sync/retry",
            body = EMPTY_JSON_OBJECT,
            serializer = SyncRetryResponse.serializer(),
        )

    suspend fun updatePlayerConfig(anime4k: String? = null): PlayerConfigResponse =
        post(
            path = "/api/player/config",
            body = json.encodeToString(PlayerConfigRequest(anime4k = anime4k)),
            serializer = PlayerConfigResponse.serializer(),
        )

    // ---------- Magnet Search & Declarative Sources ----------

    suspend fun searchMagnets(
        query: String,
        episode: Int? = null,
        absolute: Int? = null,
        anilistId: Int? = null,
        bgmId: Int? = null,
        year: Int? = null,
        altTitles: List<String> = emptyList(),
    ): MagnetSearchResponse {
        val params = buildMagnetQueryParams(
            query = query,
            episode = episode,
            absolute = absolute,
            anilistId = anilistId,
            bgmId = bgmId,
            year = year,
            altTitles = altTitles,
        )
        return getWithQueryPairs("/api/search", MagnetSearchResponse.serializer(), params)
    }

    fun streamPluginMagnets(
        query: String,
        episode: Int? = null,
        absolute: Int? = null,
        anilistId: Int? = null,
        bgmId: Int? = null,
        year: Int? = null,
        altTitles: List<String> = emptyList(),
    ): Flow<PluginSearchEvent> {
        val ep = requireEndpoint()
        val params = buildMagnetQueryParams(
            query = query,
            episode = episode,
            absolute = absolute,
            anilistId = anilistId,
            bgmId = bgmId,
            year = year,
            altTitles = altTitles,
        )
        val url = buildUrlPairs(ep.baseUrl, "/api/search/plugin", params)
        val request = baseRequestBuilder(ep, url, accept = NDJSON_MEDIA_TYPE_STR)
            .get()
            .build()
        return streamNdjson(request) { line, statusCode ->
            val raw = try {
                json.decodeFromString(PluginSearchRawEvent.serializer(), line)
            } catch (err: Exception) {
                throw NagareApiException(
                    statusCode = statusCode,
                    message = "invalid plugin search event: ${err.message ?: "invalid JSON"}",
                )
            }
            when {
                raw.event == "scope" -> PluginSearchEvent.Scope(raw.scope.orEmpty())
                raw.event == "item" && raw.item != null -> PluginSearchEvent.Item(raw.item)
                (raw.event == "item" || raw.event == "outcome") && raw.outcome != null ->
                    PluginSearchEvent.Outcome(raw.outcome)
                raw.event == "done" -> PluginSearchEvent.Done
                else -> throw NagareApiException(
                    statusCode = statusCode,
                    message = "unexpected plugin search event: ${raw.event}",
                )
            }
        }
    }

    suspend fun getSources(): SourcesResponse =
        get("/api/sources", SourcesResponse.serializer())

    suspend fun reloadSources(): SourcesReloadResponse =
        post(
            path = "/api/sources/reload",
            body = EMPTY_JSON_OBJECT,
            serializer = SourcesReloadResponse.serializer(),
        )

    suspend fun syncSources(): SourcesSyncResponse =
        post(
            path = "/api/sources/sync",
            body = EMPTY_JSON_OBJECT,
            serializer = SourcesSyncResponse.serializer(),
        )

    suspend fun updateRulesConfig(
        remoteUrl: String? = null,
        localDir: String? = null,
    ): RulesInfo = post(
        path = "/api/sources/config",
        body = json.encodeToString(RulesConfigRequest(remoteUrl = remoteUrl, localDir = localDir)),
        serializer = RulesInfo.serializer(),
    )

    suspend fun setSourceEnabled(id: String, enabled: Boolean) {
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/sources", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("enabled")
            .build()
        val body = json.encodeToString(SourceEnabledRequest(enabled = enabled))
        val request = baseRequestBuilder(ep, url)
            .post(body.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        executeAndCheck(request)
    }

    suspend fun selfCheckSource(id: String): SourceOutcome {
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/sources", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("selfcheck")
            .build()
        val request = baseRequestBuilder(ep, url)
            .post(EMPTY_JSON_OBJECT.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, SourceOutcome.serializer())
    }

    // ---------- Nagare Source Plugin ----------

    suspend fun getSourcePlugin(): SourcePluginResponse =
        get("/api/source-plugin", SourcePluginResponse.serializer())

    suspend fun updateSourcePluginConfig(
        request: SourcePluginConfigRequest,
    ): SourcePluginResponse = post(
        path = "/api/source-plugin/config",
        body = json.encodeToString(request),
        serializer = SourcePluginResponse.serializer(),
    )

    fun streamSourceCandidates(requestPayload: SourceResolveRequest): Flow<SourcePluginEvent> {
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/source-plugin/candidates", emptyMap())
        val body = json.encodeToString(requestPayload)
        val request = baseRequestBuilder(ep, url, accept = NDJSON_MEDIA_TYPE_STR)
            .post(body.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return streamNdjson(request) { line, statusCode ->
            val raw = try {
                json.decodeFromString(SourcePluginRawEvent.serializer(), line)
            } catch (err: Exception) {
                throw NagareApiException(
                    statusCode = statusCode,
                    message = "invalid source plugin event: ${err.message ?: "invalid JSON"}",
                )
            }
            when (raw.event) {
                "candidate" -> {
                    val candidate = raw.candidate ?: throw NagareApiException(
                        statusCode = statusCode,
                        message = "source plugin candidate event missing candidate",
                    )
                    SourcePluginEvent.Candidate(candidate)
                }
                "source_error" -> SourcePluginEvent.SourceError(
                    sourceId = raw.sourceId.orEmpty(),
                    category = raw.category.orEmpty(),
                    message = raw.message.orEmpty(),
                    retryable = raw.retryable,
                )
                "done" -> SourcePluginEvent.Done(
                    queried = raw.queried,
                    succeeded = raw.succeeded,
                    failed = raw.failed,
                    durationMs = raw.durationMs,
                )
                "host_error" -> SourcePluginEvent.HostError(
                    message = raw.message.orEmpty(),
                    afterEvents = raw.afterEvents,
                )
                else -> throw NagareApiException(
                    statusCode = statusCode,
                    message = "unexpected source plugin event: ${raw.event}",
                )
            }
        }
    }

    suspend fun playSourceCandidate(
        candidate: SourceCandidate,
        title: String,
        episode: Int,
        anilistId: Int = 0,
        altTitles: List<String> = emptyList(),
    ): PlayResponse = post(
        path = "/api/source-plugin/play",
        body = json.encodeToString(
            SourcePluginPlayRequest(
                candidate = candidate,
                title = title,
                episode = episode,
                anilistId = anilistId,
                altTitles = altTitles,
            ),
        ),
        serializer = PlayResponse.serializer(),
    )

    // ---------- Torrent Streaming & Downloads ----------

    suspend fun startTorrentPlay(request: TorrentPlayRequest): TorrentPlayResponse {
        val ep = requireEndpoint()
        val body = json.encodeToString(request)
        val httpReq = baseRequestBuilder(ep, buildUrl(ep.baseUrl, "/api/torrent/play", emptyMap()))
            .post(body.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        val longClient = httpClient.newBuilder()
            .readTimeout(TORRENT_PLAY_READ_TIMEOUT_SEC, TimeUnit.SECONDS)
            .build()
        return executeAndDecode(httpReq, TorrentPlayResponse.serializer(), longClient)
    }

    suspend fun getTorrentStatus(): TorrentStatusResponse =
        get("/api/torrent/status", TorrentStatusResponse.serializer())

    suspend fun stopTorrent() {
        postUnit("/api/torrent/stop", EMPTY_JSON_OBJECT)
    }

    suspend fun clearTorrentCache(): TorrentCacheClearResponse =
        post(
            path = "/api/torrent/cache/clear",
            body = EMPTY_JSON_OBJECT,
            serializer = TorrentCacheClearResponse.serializer(),
        )

    suspend fun updateTorrentConfig(request: TorrentConfigRequest): TorrentSettings =
        post(
            path = "/api/torrent/config",
            body = json.encodeToString(request),
            serializer = TorrentSettings.serializer(),
        )

    suspend fun getDownloads(): DownloadsResponse =
        get("/api/downloads", DownloadsResponse.serializer())

    suspend fun addDownload(
        magnet: String? = null,
        torrentUrl: String? = null,
        title: String,
    ): DownloadTask = post(
        path = "/api/downloads",
        body = json.encodeToString(
            AddDownloadRequest(
                magnet = magnet,
                torrentUrl = torrentUrl,
                title = title,
            ),
        ),
        serializer = AddDownloadResponse.serializer(),
    ).download

    suspend fun removeDownload(id: String) {
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .build()
        val request = baseRequestBuilder(ep, url).delete().build()
        executeAndCheck(request)
    }

    suspend fun getDownloadFiles(id: String): DownloadFilesResponse {
        require(id.isNotBlank()) { "download id must not be blank" }
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("files")
            .build()
        val request = baseRequestBuilder(ep, url).get().build()
        return executeAndDecode(request, DownloadFilesResponse.serializer())
    }

    suspend fun pauseDownload(id: String): DownloadTask {
        require(id.isNotBlank()) { "download id must not be blank" }
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("pause")
            .build()
        val request = baseRequestBuilder(ep, url)
            .post("{}".toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, AddDownloadResponse.serializer()).download
    }

    suspend fun resumeDownload(id: String): DownloadTask {
        require(id.isNotBlank()) { "download id must not be blank" }
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("resume")
            .build()
        val request = baseRequestBuilder(ep, url)
            .post("{}".toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, AddDownloadResponse.serializer()).download
    }

    suspend fun stopDownloadSeeding(id: String): DownloadTask {
        require(id.isNotBlank()) { "download id must not be blank" }
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("stop-seeding")
            .build()
        val request = baseRequestBuilder(ep, url)
            .post(EMPTY_JSON_OBJECT.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, AddDownloadResponse.serializer()).download
    }

    suspend fun updateDownloadSelection(id: String, selectionRev: Int, onlyFiles: List<Int>): DownloadTask {
        require(id.isNotBlank()) { "download id must not be blank" }
        val ep = requireEndpoint()
        val url = buildUrl(ep.baseUrl, "/api/downloads", emptyMap())
            .newBuilder()
            .addPathSegment(id)
            .addPathSegment("selection")
            .build()
        val payload = json.encodeToString(
            UpdateDownloadSelectionRequest.serializer(),
            UpdateDownloadSelectionRequest(selectionRev = selectionRev, onlyFiles = onlyFiles),
        )
        val request = baseRequestBuilder(ep, url)
            .put(payload.toRequestBody(JSON_MEDIA_TYPE))
            .build()
        return executeAndDecode(request, AddDownloadResponse.serializer()).download
    }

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

        val appContext = context.applicationContext
        val artKeyer = Keyer<String> { data, _: Options ->
            stableArtworkCacheKey(data)
        }

        return ImageLoader.Builder(appContext)
            .okHttpClient(imageClient)
            .components {
                add(artKeyer)
            }
            .memoryCache {
                MemoryCache.Builder(appContext)
                    .maxSizePercent(0.30)
                    .build()
            }
            .diskCache {
                DiskCache.Builder()
                    .directory(File(appContext.cacheDir, "coil_image_cache"))
                    .maxSizeBytes(150L * 1024 * 1024)
                    .build()
            }
            .respectCacheHeaders(false)
            .crossfade(150)
            .build()
    }

    internal fun stableArtworkCacheKey(url: String): String? {
        val parsed = url.toHttpUrlOrNull() ?: return null
        if (!isLoopbackHost(parsed.host)) return null
        val segments = parsed.pathSegments
        // /art/<capability>/<rest...> -> key solely on <rest...> so loopback port/capability
        // rotation across background suspend/resume still hits memory & disk caches.
        if (segments.size >= 3 && segments[0] == "art" && segments[1].isNotBlank()) {
            val rest = segments.drop(2).joinToString("/")
            val query = parsed.encodedQuery?.let { "?$it" }.orEmpty()
            return "nagare-art:$rest$query"
        }
        return null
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

    private suspend fun <T> getWithQueryPairs(
        path: String,
        serializer: KSerializer<T>,
        query: List<Pair<String, String>>,
    ): T {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrlPairs(ep.baseUrl, path, query))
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

    private suspend fun <T> put(
        path: String,
        body: String,
        serializer: KSerializer<T>,
    ): T {
        val ep = requireEndpoint()
        val request = baseRequestBuilder(ep, buildUrl(ep.baseUrl, path, emptyMap()))
            .put(body.toRequestBody(JSON_MEDIA_TYPE))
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

    private fun baseRequestBuilder(
        endpoint: CoreEndpoint,
        url: HttpUrl,
        accept: String = "application/json",
    ): Request.Builder {
        val builder = Request.Builder()
            .url(url)
            .header("Accept", accept)
        if (endpoint.token.isNotBlank()) {
            builder
                .header(HEADER_AUTHORIZATION, "$BEARER_PREFIX${endpoint.token}")
                .header(HEADER_NAGARE_TOKEN, endpoint.token)
        }
        return builder
    }

    private fun <T> streamNdjson(
        request: Request,
        decodeLine: (line: String, statusCode: Int) -> T,
    ): Flow<T> = callbackFlow {
        val streamClient = httpClient.newBuilder()
            .readTimeout(STREAM_READ_TIMEOUT_SEC, TimeUnit.SECONDS)
            .build()
        val call = streamClient.newCall(request)
        val job = launch(Dispatchers.IO) {
            try {
                call.execute().use { response ->
                    val statusCode = response.code
                    if (statusCode !in HTTP_OK_MIN..HTTP_OK_MAX) {
                        val rawBody = response.body?.string().orEmpty()
                        val parsed = runCatching {
                            json.decodeFromString(ApiEnvelope.serializer(JsonElement.serializer()), rawBody)
                        }.getOrNull()
                        throw NagareApiException(
                            statusCode = statusCode,
                            message = parsed?.error?.message ?: "HTTP $statusCode",
                            code = parsed?.error?.code,
                        )
                    }
                    val contentType = response.header("Content-Type").orEmpty().lowercase()
                    if (!contentType.contains(NDJSON_MEDIA_TYPE_STR)) {
                        throw NagareApiException(
                            statusCode = statusCode,
                            message = "unexpected stream content-type: $contentType",
                        )
                    }
                    val source = response.body?.source() ?: throw NagareApiException(
                        statusCode = statusCode,
                        message = "stream response missing body",
                    )
                    while (isActive) {
                        val line = source.readUtf8Line() ?: break
                        if (line.isBlank()) continue
                        if (line.length > MAX_STREAM_LINE_CHARS) {
                            throw NagareApiException(
                                statusCode = statusCode,
                                message = "stream event line exceeds limit",
                            )
                        }
                        send(decodeLine(line, statusCode))
                    }
                }
                close()
            } catch (err: Throwable) {
                if (isActive) {
                    close(err)
                } else {
                    close()
                }
            }
        }
        awaitClose {
            call.cancel()
            job.cancel()
        }
    }

    private suspend fun <T> executeAndDecode(
        request: Request,
        serializer: KSerializer<T>,
        client: OkHttpClient = httpClient,
    ): T {
        val (statusCode, rawBody) = executeRaw(request, client)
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

    private suspend fun executeRaw(
        request: Request,
        client: OkHttpClient = httpClient,
    ): Pair<Int, String> =
        suspendCancellableCoroutine { cont ->
            val call = client.newCall(request)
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

    private fun buildUrl(baseUrl: String, path: String, query: Map<String, String>): HttpUrl =
        buildUrlPairs(baseUrl, path, query.entries.map { it.key to it.value })

    private fun buildUrlPairs(
        baseUrl: String,
        path: String,
        query: List<Pair<String, String>>,
    ): HttpUrl {
        val trimmedBase = baseUrl.trimEnd('/')
        val normalizedPath = if (path.startsWith("/")) path else "/$path"
        val builder = "$trimmedBase$normalizedPath".toHttpUrl().newBuilder()
        for ((key, value) in query) {
            builder.addQueryParameter(key, value)
        }
        return builder.build()
    }

    private fun buildMagnetQueryParams(
        query: String,
        episode: Int?,
        absolute: Int?,
        anilistId: Int?,
        bgmId: Int?,
        year: Int?,
        altTitles: List<String>,
    ): List<Pair<String, String>> = buildList {
        add("q" to query)
        if (episode != null && episode > 0) {
            add("episode" to episode.toString())
            if (absolute != null && absolute > 0 && absolute != episode) {
                add("absolute" to absolute.toString())
            }
        }
        if (anilistId != null && anilistId > 0) {
            add("anilist" to anilistId.toString())
        }
        if (bgmId != null && bgmId > 0) {
            add("bgm" to bgmId.toString())
        }
        if (year != null && year > 0) {
            add("year" to year.toString())
        }
        for (title in altTitles) {
            if (title.isNotBlank()) {
                add("title" to title)
            }
        }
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
        private const val STREAM_READ_TIMEOUT_SEC = 180L
        private const val TORRENT_PLAY_READ_TIMEOUT_SEC = 180L
        private const val WRITE_TIMEOUT_SEC = 30L
        private const val MAX_STREAM_LINE_CHARS = 1024 * 1024
        private const val NDJSON_MEDIA_TYPE_STR = "application/x-ndjson"

        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()

        fun defaultHttpClient(): OkHttpClient = OkHttpClient.Builder()
            .proxy(Proxy.NO_PROXY)
            .connectTimeout(CONNECT_TIMEOUT_SEC, TimeUnit.SECONDS)
            .readTimeout(READ_TIMEOUT_SEC, TimeUnit.SECONDS)
            .writeTimeout(WRITE_TIMEOUT_SEC, TimeUnit.SECONDS)
            .build()
    }
}
