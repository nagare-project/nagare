package com.nagare.app.data

import kotlinx.serialization.EncodeDefault
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.KSerializer
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.buildClassSerialDescriptor
import kotlinx.serialization.descriptors.element
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put

@OptIn(ExperimentalSerializationApi::class)
val NagareJson: Json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
}

// ---------- Envelope ----------

/**
 * Error payload inside [ApiEnvelope].
 *
 * Go's `internal/httpserver` encodes `error` as a plain JSON string (`"找不到该库目录"`),
 * while structured object errors (`{"message": "...", "code": "..."}`) are also accepted.
 */
@Serializable(with = ApiErrorSerializer::class)
data class ApiError(
    val message: String,
    val code: String? = null,
)

object ApiErrorSerializer : KSerializer<ApiError> {
    override val descriptor: SerialDescriptor = buildClassSerialDescriptor("ApiError") {
        element<String>("message")
        element<String?>("code", isOptional = true)
    }

    override fun deserialize(decoder: Decoder): ApiError {
        val jsonDecoder = decoder as? JsonDecoder
            ?: return ApiError(message = decoder.decodeString())
        return when (val element = jsonDecoder.decodeJsonElement()) {
            is JsonPrimitive -> ApiError(message = element.content)
            is JsonObject -> ApiError(
                message = element["message"]?.jsonPrimitive?.contentOrNull
                    ?: element["error"]?.jsonPrimitive?.contentOrNull
                    ?: element.toString(),
                code = element["code"]?.jsonPrimitive?.contentOrNull,
            )
            else -> ApiError(message = element.toString())
        }
    }

    override fun serialize(encoder: Encoder, value: ApiError) {
        val jsonEncoder = encoder as? JsonEncoder
        if (jsonEncoder == null) {
            encoder.encodeString(value.message)
            return
        }
        if (value.code == null) {
            jsonEncoder.encodeJsonElement(JsonPrimitive(value.message))
        } else {
            jsonEncoder.encodeJsonElement(
                buildJsonObject {
                    put("message", value.message)
                    put("code", value.code)
                },
            )
        }
    }
}

@Serializable
data class ApiEnvelope<T>(
    val success: Boolean = false,
    val data: T? = null,
    val error: ApiError? = null,
)

// ---------- Shared Catalog & Poster Tones ----------

@Serializable
data class PosterTones(
    val hue: Double,
    val tone: String,
    val quiet: String,
    val mid: String,
    val low: String,
    val onTone: String,
)

@Serializable
data class FreshnessInfo(
    val fetchedAt: String,
    val stale: Boolean = false,
    val offline: Boolean = false,
)

@Serializable
data class AiringInfo(
    val episode: Int,
    val at: Long,
)

// ---------- Discover ----------

@Serializable
data class DiscoverSection<T>(
    val items: List<T> = emptyList(),
    val error: String? = null,
)

@Serializable
data class DiscoverMediaCard(
    val anilistId: Int,
    val title: String,
    val titleNative: String? = null,
    val titleRomaji: String? = null,
    val titleEnglish: String? = null,
    val cover: String? = null,
    val banner: String? = null,
    val hue: Double? = null,
    val score: Int? = null,
    val bangumiScore: Double? = null,
    val episodes: Int? = null,
    val season: String? = null,
    val year: Int? = null,
    val status: String? = null,
    val format: String? = null,
    val genres: List<String> = emptyList(),
    val description: String? = null,
    val rank: Int? = null,
    val watchers: Int? = null,
)

typealias DiscoverHeroItem = DiscoverMediaCard

@Serializable
data class DiscoverScheduleSlot(
    val scheduleId: Int,
    val anilistId: Int,
    val episode: Int,
    val airingAt: Long,
    val title: String,
    val cover: String? = null,
    val hue: Double? = null,
)

@Serializable
data class HueGroup(
    val name: String,
    val hueMin: Double,
    val hueMax: Double,
    val items: List<DiscoverMediaCard> = emptyList(),
)

@Serializable
data class DiscoverResponse(
    val season: String,
    val year: Int,
    val seasonal: DiscoverSection<DiscoverMediaCard> = DiscoverSection(),
    val seasonTotal: Int = 0,
    val trending: DiscoverSection<DiscoverMediaCard> = DiscoverSection(),
    val gems: DiscoverSection<DiscoverMediaCard> = DiscoverSection(),
    val yearly: DiscoverSection<DiscoverMediaCard> = DiscoverSection(),
    val schedule: DiscoverSection<DiscoverScheduleSlot> = DiscoverSection(),
    val fetchedAt: Long = 0L,
    val freshness: FreshnessInfo? = null,
)

@Serializable
data class GemsResponse(
    val items: List<DiscoverMediaCard> = emptyList(),
)

// ---------- Seasonal / Schedule / Top / Search / Detail ----------

@Serializable
data class EpisodeRef(
    val episode: Int,
    val title: String,
)

@Serializable
data class CharacterRef(
    val name: String,
    val image: String = "",
    val role: String = "",
    val actor: String? = null,
    val actorImage: String? = null,
)

@Serializable
data class RelationRef(
    val type: String,
    val media: AnimeDetailResponse,
)

@Serializable
data class AnimeDetailResponse(
    val anilistId: Int,
    val bgmId: Int? = null,
    val title: String,
    val titleNative: String? = null,
    val titleRomaji: String? = null,
    val titleEnglish: String? = null,
    val cover: String? = null,
    val banner: String? = null,
    val hue: Double? = null,
    val trailerId: String? = null,
    val year: Int? = null,
    val season: String? = null,
    val episodes: Int? = null,
    val score: Int? = null,
    val bangumiScore: Double? = null,
    val popularity: Int? = null,
    val favourites: Int? = null,
    val sequel: Boolean? = null,
    val rank: Int? = null,
    val genres: List<String> = emptyList(),
    val description: String? = null,
    val status: String? = null,
    val format: String? = null,
    val duration: Int? = null,
    val source: String? = null,
    val studios: List<String> = emptyList(),
    val startDate: String? = null,
    val nextAiring: AiringInfo? = null,
    val recentAiring: AiringInfo? = null,
    val relations: List<RelationRef> = emptyList(),
    val recommendations: List<AnimeDetailResponse> = emptyList(),
    val characters: List<CharacterRef> = emptyList(),
    val episodeTitles: List<EpisodeRef> = emptyList(),
    val freshness: FreshnessInfo? = null,
    val posterTones: PosterTones? = null,
)

@Serializable
data class SeasonalResponse(
    val season: String,
    val year: Int,
    val items: List<AnimeDetailResponse> = emptyList(),
    val fetchedAt: Long = 0L,
    val freshness: FreshnessInfo? = null,
)

@Serializable
data class ScheduleAiringItem(
    val scheduleId: Int? = null,
    val anilistId: Int,
    val episode: Int,
    val airingAt: Long,
    val title: String,
    val cover: String? = null,
    val hue: Double? = null,
    val score: Int? = null,
    val genres: List<String> = emptyList(),
    val episodes: Int? = null,
    val format: String? = null,
    val inLibrary: Boolean = false,
    val posterTones: PosterTones? = null,
)

@Serializable
data class ScheduleResponse(
    val airings: List<ScheduleAiringItem> = emptyList(),
    val fetchedAt: Long = 0L,
    val freshness: FreshnessInfo? = null,
)

@Serializable
data class TopResponse(
    val year: Int? = null,
    val format: String? = null,
    val season: String? = null,
    val genre: String? = null,
    val items: List<AnimeDetailResponse> = emptyList(),
    val fetchedAt: Long = 0L,
    val freshness: FreshnessInfo? = null,
)

@Serializable
data class CatalogSearchResponse(
    val query: String,
    val items: List<AnimeDetailResponse> = emptyList(),
)

// ---------- Library ----------

@Serializable
data class DroppedEntry(
    val reason: String,
    val count: Int,
    val message: String,
    val recovery: String,
    val samples: List<String> = emptyList(),
)

@Serializable
data class LibraryDrops(
    val total: Int,
    val groups: List<DroppedEntry> = emptyList(),
)

@Serializable
data class LibraryFolder(
    val id: String,
    val path: String,
    val addedAt: Long,
    val error: String? = null,
    val dropped: LibraryDrops? = null,
)

@Serializable
data class ItemProgress(
    val positionSec: Double,
    val durationSec: Double,
    val completed: Boolean = false,
)

@Serializable
data class LibraryItem(
    val fileId: String,
    val fileName: String,
    val episode: Int? = null,
    val kind: String,
    val resolution: String? = null,
    val group: String? = null,
    val sizeBytes: Long = 0L,
    val stream: String? = null,
    val progress: ItemProgress? = null,
)

@Serializable
data class LibraryGroup(
    val groupKey: String,
    val label: String,
    val sortMode: String,
    val items: List<LibraryItem> = emptyList(),
)

@Serializable
data class SyncedRecord(
    val anilistId: Int,
    val title: String? = null,
    val episodes: List<Int> = emptyList(),
)

@Serializable
data class WorkAssociation(
    val mode: String,
    val anilistId: Int? = null,
    val title: String? = null,
    val setAt: Long = 0L,
    val syncedElsewhere: List<SyncedRecord> = emptyList(),
)

@Serializable
data class WorkMatch(
    val anilistId: Int,
    val title: String? = null,
)

@Serializable
data class WorkCluster(
    val clusterKey: String,
    val title: String,
    val season: Int? = null,
    val confidence: Double = 0.0,
    val episodeCount: Int = 0,
    val latestMtimeMs: Long? = null,
    val cover: String? = null,
    val association: WorkAssociation? = null,
    val matched: WorkMatch? = null,
    val groups: List<LibraryGroup> = emptyList(),
    val posterTones: PosterTones? = null,
)

@Serializable
data class ContinueWatchingItem(
    val fileId: String,
    val title: String,
    val episodeTitle: String? = null,
    val episode: Int? = null,
    val episodeCount: Int = 0,
    val cover: String? = null,
    val banner: String? = null,
    val positionSec: Double = 0.0,
    val durationSec: Double = 0.0,
    val updatedAt: Long = 0L,
    val posterTones: PosterTones? = null,
)

@Serializable
data class LibraryIdentifyStatus(
    val running: Boolean = false,
    val done: Int = 0,
    val total: Int = 0,
    val error: String? = null,
    val waiting: Boolean? = null,
)

@Serializable
data class LibraryResponse(
    val folders: List<LibraryFolder> = emptyList(),
    val clusters: List<WorkCluster> = emptyList(),
    val continueWatching: List<ContinueWatchingItem> = emptyList(),
    val scannedAt: Long? = null,
    val identify: LibraryIdentifyStatus? = null,
)

@Serializable
data class ScanStats(
    val videos: Int = 0,
    val clusters: Int = 0,
)

@Serializable
data class AddFolderRequest(
    val path: String,
)

@Serializable
data class AddFolderResponse(
    val folder: LibraryFolder,
    val stats: ScanStats,
)

@Serializable
data class RescanResponse(
    val stats: ScanStats,
)

// ---------- Lists & Auth ----------

@Serializable
data class ListEntry(
    val anilistId: Int,
    val status: String,
    val currentEpisode: Int = 0,
    val score: Int? = null,
    val media: AnimeDetailResponse,
    val lastWatchedAt: Long? = null,
)

@Serializable
data class ListsResponse(
    val loggedIn: Boolean = false,
    val entries: List<ListEntry> = emptyList(),
)

@Serializable
data class SaveListEntryRequest(
    val status: String,
    val currentEpisode: Int,
    val score: Int? = null,
)

@Serializable
data class LoginRequest(
    val email: String,
    val password: String,
)

@Serializable
data class AuthUser(
    val email: String,
)

@Serializable
data class AuthLoginResponse(
    val user: AuthUser,
)

// ---------- Settings ----------

@Serializable
data class AnimegoSettings(
    val loggedIn: Boolean = false,
    val baseUrl: String = "",
    val email: String? = null,
)

@Serializable
data class PlayerSettings(
    val anime4k: String = "off",
)

@Serializable
data class BackgroundSettings(
    val mode: String = "none",
)

@Serializable
data class DesktopSettings(
    val window: Boolean = false,
    val fallback: String? = null,
)

@Serializable
data class CoverCacheInfo(
    val bytes: Long = 0L,
    val count: Int = 0,
    val maxBytes: Long = 0L,
)

@Serializable
data class CoverCacheClearResponse(
    val bytes: Long = 0L,
    val count: Int = 0,
    val maxBytes: Long = 0L,
    val skipped: Int = 0,
)

@Serializable
data class MpvCliInfo(
    val path: String = "",
    val version: String = "",
    val source: String = "",
)

@Serializable
data class MpvInstallGuide(
    val command: String = "",
    val url: String = "",
    val note: String = "",
)

@Serializable
data class MpvSettings(
    val found: Boolean = false,
    val embedded: Boolean? = null,
    val path: String? = null,
    val version: String? = null,
    val source: String? = null,
    val hint: String? = null,
    val cli: MpvCliInfo? = null,
    val install: MpvInstallGuide? = null,
)

@Serializable
data class SettingsResponse(
    val version: String,
    val platform: String,
    val arch: String,
    val dataDir: String,
    val logPath: String,
    val mpv: MpvSettings? = null,
    val animego: AnimegoSettings,
    val player: PlayerSettings,
    val background: BackgroundSettings,
    val desktop: DesktopSettings? = null,
    val coverCache: CoverCacheInfo? = null,
    val torrent: TorrentSettings? = null,
)

// ---------- Mobile Danmaku / Progress / Episode Navigation ----------

@Serializable
data class MobileDanmakuEpisode(
    val id: Long,
    val num: String = "",
    val title: String = "",
)

@Serializable
data class MobileDanmakuResponse(
    val hasTrack: Boolean = false,
    val visible: Boolean = true,
    val epLabel: String = "",
    val count: Int = 0,
    val animeTitle: String = "",
    val episodeId: Long = 0L,
    val opacity: Int = 75,
    val area: Double = 0.75,
    val fontSize: Int = 50,
    val scrollDur: Double = 11.0,
    val heatmap: List<Double> = emptyList(),
    val episodes: List<MobileDanmakuEpisode> = emptyList(),
    val allLoaded: Boolean = false,
    val payload: JsonElement? = null,
) {
    /**
     * Raw RenderPayload v1 JSON string ready for `DanmakuOverlayView.setPayloadJson(...)`.
     */
    val payloadJson: String?
        get() = payload?.toString()
}

@Serializable
data class MobileDanmakuStyleRequest(
    val fileId: String,
    val opacity: Int? = null,
    val area: Double? = null,
    val fontSize: Int? = null,
    val scrollDur: Double? = null,
)

@Serializable
data class MobileDanmakuVisibleRequest(
    val visible: Boolean,
)

@Serializable
data class MobileDanmakuVisibleResponse(
    val visible: Boolean,
)

@Serializable
data class MobileDanmakuResetRequest(
    val fileId: String,
)

@Serializable
data class MobileDanmakuSourceRequest(
    val fileId: String,
    val episodeId: Long,
    val dandanAnimeId: Long = 0L,
    val bgmId: Int = 0,
    val animeTitle: String = "",
)

@Serializable
data class MobileDanmakuSearchItem(
    val dandanAnimeId: Long = 0L,
    val bgmId: Int = 0,
    val title: String = "",
    val episodes: Int = 0,
)

@Serializable
data class MobileDanmakuSearchResponse(
    val results: List<MobileDanmakuSearchItem> = emptyList(),
)

@Serializable
data class MobileDanmakuEpisodesResponse(
    val episodes: List<MobileDanmakuEpisode> = emptyList(),
)

@Serializable
data class MobileProgressRequest(
    val fileId: String,
    val positionSec: Double,
    val durationSec: Double,
)

@Serializable
data class MobileProgressResponse(
    val saved: Boolean = false,
    val completed: Boolean = false,
)

@Serializable
data class MobileNavTarget(
    val fileId: String,
    val path: String = "",
    val title: String = "",
    val episode: Int? = null,
)

@Serializable
data class MobileEpisodeNavResponse(
    val prev: MobileNavTarget? = null,
    val next: MobileNavTarget? = null,
)

// ---------- Episode Metadata & Offset ----------

@Serializable
data class EpisodeMetadata(
    val episode: Int,
    val title: String,
    val image: String? = null,
    val description: String? = null,
    val duration: Int? = null,
    val airDate: String? = null,
    val airedAt: String? = null,
)

@Serializable
data class EpisodeOffsetResponse(
    val known: Boolean = false,
    val offset: Int = 0,
    val ruleOffsets: List<Int> = emptyList(),
)

// ---------- Top Years ----------

@Serializable
data class TopYearCount(
    val year: Int,
    val count: Int,
)

@Serializable
data class TopYearsResponse(
    val years: List<TopYearCount> = emptyList(),
    val fetchedAt: Long = 0L,
    val freshness: FreshnessInfo? = null,
)

// ---------- Library Association ----------

@Serializable
data class SetAssociationRequest(
    val clusterKey: String,
    val mode: String,
    val anilistId: Int? = null,
)

@Serializable
data class DismissSyncedRequest(
    val clusterKey: String,
    val anilistId: Int,
)

@Serializable
data class AssociationResponse(
    val association: WorkAssociation? = null,
)

// ---------- Lists Delete & FS Browse ----------

@Serializable
data class DeleteListEntryResponse(
    val deleted: Boolean = false,
)

@Serializable
data class DirEntry(
    val name: String,
    val path: String,
)

@Serializable
data class DirListingResponse(
    val path: String = "",
    val parent: String = "",
    val dirs: List<DirEntry> = emptyList(),
    val truncated: Boolean = false,
)

// ---------- Player / Sync Retry / Config ----------

@Serializable
data class DanmakuStatus(
    val state: String,
    val count: Int? = null,
    val reason: String? = null,
)

@Serializable
data class PlayResponse(
    val fileId: String,
    val title: String,
    val danmaku: DanmakuStatus = DanmakuStatus(state = "none"),
    val playbackId: String? = null,
)

@Serializable
data class SyncFailure(
    val state: String = "failed",
    val fileId: String? = null,
    val title: String? = null,
    val episode: Int? = null,
    val reason: String? = null,
    val recovery: String? = null,
    val at: Long? = null,
    val pending: Int? = null,
)

@Serializable
data class PlaybackFailure(
    val fileId: String,
    val playbackId: String? = null,
    val reason: String,
    val at: Long,
)

@Serializable
data class PlayerStatusResponse(
    val playing: Boolean = false,
    val fileId: String? = null,
    val title: String? = null,
    val position: Double? = null,
    val duration: Double? = null,
    val paused: Boolean? = null,
    val danmaku: DanmakuStatus? = null,
    val playbackFailure: PlaybackFailure? = null,
    val sync: SyncFailure? = null,
)

@Serializable
data class SyncRetryResponse(
    val synced: Int = 0,
    val remaining: Int = 0,
    val reason: String? = null,
)

@Serializable
data class PlayerConfigRequest(
    val anime4k: String? = null,
)

@Serializable
data class PlayerConfigResponse(
    val anime4k: String = "off",
    val applied: Boolean = false,
    val applyError: String? = null,
)

// ---------- Torrent Settings & Streaming ----------

@Serializable
data class TorrentDiagnostics(
    val ipv6Available: Boolean = false,
    val proxyDetected: Boolean = false,
    val proxyBypassHint: String = "",
)

@Serializable
data class TorrentSettings(
    val enabled: Boolean = false,
    val seeding: Boolean = false,
    val seedAfterDownload: Boolean = true,
    val trackers: List<String> = emptyList(),
    val useDefaultTrackers: Boolean = true,
    val defaultTrackers: List<String> = emptyList(),
    val autoUpdateTrackers: Boolean = false,
    val diagnostics: TorrentDiagnostics? = null,
    val engine: String = "",
    val engineFallbackReason: String = "",
    val peerFilterRuleUrl: String = "",
    val portForwarding: Boolean = false,
    val listenPort: Int = 0,
    val cacheDir: String = "",
    val cacheBytes: Long = 0L,
    val downloadDir: String = "",
    val downloadDirIsDefault: Boolean = false,
    val restartRequired: Boolean = false,
    val rejectedTrackers: List<String> = emptyList(),
)

@Serializable
data class TorrentConfigRequest(
    val seeding: Boolean? = null,
    val seedAfterDownload: Boolean? = null,
    val trackers: List<String>? = null,
    val useDefaultTrackers: Boolean? = null,
    val portForwarding: Boolean? = null,
    val listenPort: Int? = null,
    val downloadDir: String? = null,
)

@Serializable
data class TorrentFile(
    val index: Int,
    val name: String,
    val path: String = "",
    val sizeBytes: Long = 0L,
    val episode: Int? = null,
)

@Serializable
data class TorrentPlayRequest(
    val magnet: String? = null,
    val torrentUrl: String? = null,
    val title: String? = null,
    val episodeHint: Int? = null,
    val altEpisodeHint: Int? = null,
    val fileIndex: Int? = null,
    val suggestedFileIndex: Int? = null,
    val anilistId: Int? = null,
    val titles: List<String>? = null,
)

@Serializable
data class TorrentPlayResponse(
    val needSelection: Boolean = false,
    val files: List<TorrentFile> = emptyList(),
    val fileId: String? = null,
    val playbackId: String? = null,
    val title: String? = null,
    val danmaku: DanmakuStatus? = null,
)

@Serializable
data class TorrentStatusResponse(
    val active: Boolean = false,
    val phase: String = "idle",
    val name: String? = null,
    val fileName: String? = null,
    val infohash: String? = null,
    val peers: Int = 0,
    val seeders: Int = 0,
    val downRate: Long = 0L,
    val upRate: Long = 0L,
    val buffered: Double = 0.0,
    val progress: Double = 0.0,
    val cacheBytes: Long = 0L,
    val seeding: Boolean = false,
    val error: String? = null,
)

@Serializable
data class TorrentCacheClearResponse(
    val cacheBytes: Long = 0L,
)

// ---------- Downloads ----------

@Serializable
data class DownloadTask(
    val id: String,
    val magnet: String? = null,
    val torrentUrl: String? = null,
    val title: String,
    val name: String? = null,
    val root: String = "",
    val state: String,
    val error: String? = null,
    val size: Long? = null,
    val paths: List<String> = emptyList(),
    val addedAt: Long = 0L,
    val completedAt: Long? = null,
    val bytesDone: Long = 0L,
    val peers: Int = 0,
    val seeders: Int = 0,
    val downRate: Long = 0L,
    val phase: String? = null,
    val errorCode: String? = null,
    val pendingAction: String? = null,
    val canPause: Boolean = false,
    val canResume: Boolean = false,
    val canSelect: Boolean = false,
    val selectionRev: Int = 0,
    val exported: Boolean = false,
    val seeding: Boolean = false,
    val upRate: Long = 0L,
    val uploadedBytes: Long = 0L,
    val canStopSeeding: Boolean = false,
) {
    val isActive: Boolean
        get() = when (phase) {
            "paused", "done", "failed" -> false
            null -> state == "metadata" || state == "downloading"
            else -> true
        }
}

@Serializable
data class DownloadFileItem(
    val fileIdx: Int,
    val name: String,
    val length: Long,
    val selected: Boolean,
)

@Serializable
data class DownloadFilesResponse(
    val selectionRev: Int = 0,
    val files: List<DownloadFileItem> = emptyList(),
)

@Serializable
data class UpdateDownloadSelectionRequest(
    val selectionRev: Int,
    val onlyFiles: List<Int>,
)

@Serializable
data class DownloadsResponse(
    val downloads: List<DownloadTask> = emptyList(),
    val dir: String = "",
)

@Serializable
data class AddDownloadRequest(
    val magnet: String? = null,
    val torrentUrl: String? = null,
    val title: String,
)

@Serializable
data class AddDownloadResponse(
    val download: DownloadTask,
)

// ---------- Magnet Search & Declarative Sources ----------

@Serializable
data class SourceOutcome(
    val source: String,
    val state: String,
    val count: Int = 0,
    val rawCount: Int = 0,
    val dropped: Int = 0,
    val fieldGaps: List<String> = emptyList(),
    val reason: String? = null,
    val detail: String? = null,
    val latencyMs: Long = 0L,
)

@Serializable
data class EpisodeRange(
    val low: Int,
    val high: Int,
)

@Serializable
data class MagnetSearchItem(
    val title: String,
    val magnet: String,
    val size: String = "",
    val fansub: String? = null,
    val date: String? = null,
    val source: String,
    val provider: String? = null,
    val seeders: Int? = null,
    val infohash: String? = null,
    val episode: Int? = null,
    val group: String? = null,
    val resolution: String? = null,
    val kind: String = "main",
    val torrentUrl: String? = null,
    val season: Int? = null,
    val episodeRange: EpisodeRange? = null,
    val fileIndex: Int? = null,
)

@Serializable
data class MagnetSearchResponse(
    val query: String = "",
    val items: List<MagnetSearchItem> = emptyList(),
    val sources: List<SourceOutcome> = emptyList(),
)

@Serializable
internal data class PluginSearchRawEvent(
    val event: String,
    val item: MagnetSearchItem? = null,
    val outcome: SourceOutcome? = null,
    val scope: String? = null,
)

sealed interface PluginSearchEvent {
    data class Scope(val scope: String) : PluginSearchEvent
    data class Item(val item: MagnetSearchItem) : PluginSearchEvent
    data class Outcome(val outcome: SourceOutcome) : PluginSearchEvent
    data object Done : PluginSearchEvent
}

@Serializable
data class SourceCapabilities(
    val seeders: Boolean = false,
    val priority: Int = 0,
)

@Serializable
data class SourceInfo(
    val id: String,
    val name: String,
    val homepage: String = "",
    val enabled: Boolean = false,
    val capabilities: SourceCapabilities = SourceCapabilities(),
    val hasSelfTest: Boolean = false,
)

@Serializable
data class RulesInfo(
    val remoteUrl: String = "",
    val localDir: String = "",
    val dir: String = "",
    val loaded: Int = 0,
    val errors: List<String> = emptyList(),
    val lastLoadedAt: Long? = null,
    val lastSyncAt: Long? = null,
)

@Serializable
data class SourcesResponse(
    val sources: List<SourceInfo> = emptyList(),
    val rules: RulesInfo = RulesInfo(),
)

@Serializable
data class SourcesReloadResponse(
    val loaded: Int = 0,
    val errors: List<String> = emptyList(),
)

@Serializable
data class SourcesSyncResponse(
    val added: Int = 0,
    val updated: Int = 0,
    val unchanged: Int = 0,
    val removed: Int = 0,
    val errors: List<String> = emptyList(),
)

@Serializable
data class RulesConfigRequest(
    val remoteUrl: String? = null,
    val localDir: String? = null,
)

@Serializable
data class SourceEnabledRequest(
    val enabled: Boolean,
)

// ---------- Nagare Source Plugin ----------

@Serializable
data class SourcePluginConfigView(
    val enabled: Boolean = false,
    val executable: String? = null,
    val root: String? = null,
)

@Serializable
data class SourcePluginConfigRequest(
    val enabled: Boolean? = null,
    val executable: String? = null,
    val root: String? = null,
    val useBundled: Boolean = false,
)

@Serializable
data class SourcePluginManifest(
    val id: String,
    val name: String,
    val version: String,
    val protocolVersions: List<Int> = emptyList(),
    val sourceSchemaVersions: List<Int> = emptyList(),
    val capabilities: List<String> = emptyList(),
)

@Serializable
data class SourcePluginStatus(
    val phase: String = "disabled",
    val url: String? = null,
    val manifest: SourcePluginManifest? = null,
    val error: String? = null,
    val startedAt: Long? = null,
)

@Serializable
data class PluginSource(
    val id: String,
    val name: String,
    val kind: String,
    val tier: Int = 0,
    val version: String = "",
    val enabled: Boolean = false,
    val status: String = "disabled",
    val capabilities: List<String> = emptyList(),
)

@Serializable
data class BundledPluginView(
    val executable: String,
    val root: String,
    val active: Boolean = false,
)

@Serializable
data class SourcePluginResponse(
    val config: SourcePluginConfigView = SourcePluginConfigView(),
    val status: SourcePluginStatus = SourcePluginStatus(),
    val sources: List<PluginSource> = emptyList(),
    val sourcesError: String? = null,
    val bundled: BundledPluginView? = null,
)

@Serializable
data class SourceResolveSubject(
    val ids: Map<String, String>,
    val titles: List<String>,
    val season: Int? = null,
    val year: Int? = null,
)

@Serializable
data class SourceResolveEpisode(
    val id: String? = null,
    val number: String,
    val absolute: Double? = null,
    val airDate: String? = null,
    val title: String? = null,
)

@Serializable
data class SourceResolvePreferences(
    val subtitleLanguages: List<String>? = null,
    val maxResolution: String? = null,
    val preferredTransports: List<String>? = null,
    val transports: List<String>? = null,
)

@OptIn(ExperimentalSerializationApi::class)
@Serializable
data class SourceResolveRequest(
    @EncodeDefault(EncodeDefault.Mode.ALWAYS)
    val schema: String = "nagare-resolve-request/v1",
    val subject: SourceResolveSubject,
    val episode: SourceResolveEpisode,
    val preferences: SourceResolvePreferences? = null,
)

@Serializable
data class SourceCandidateMatch(
    val basis: List<String> = emptyList(),
    val subjectTitle: String? = null,
    val episodeNumber: Double? = null,
    val evidence: String? = null,
)

@Serializable
data class SourceCandidateTransport(
    val type: String,
    val url: String? = null,
    val headers: Map<String, String>? = null,
    val expiresAt: Long? = null,
    val magnet: String? = null,
    val infoHash: String? = null,
    val torrentUrl: String? = null,
    val fileIndex: Int? = null,
    val trackers: List<String>? = null,
)

@Serializable
data class SourceCandidateMetadata(
    val resolution: String? = null,
    val subtitleLanguages: List<String> = emptyList(),
    val channel: String? = null,
    val channelTier: Int? = null,
    val episode: Double? = null,
    val fansub: String? = null,
    val sizeBytes: Long? = null,
    val seeders: Int? = null,
    val publishedAt: String? = null,
    val title: String? = null,
)

@OptIn(ExperimentalSerializationApi::class)
@Serializable
data class SourceCandidate(
    @EncodeDefault(EncodeDefault.Mode.ALWAYS)
    val schema: String = "nagare-candidate/v1",
    val id: String,
    val sourceId: String,
    val tier: Int = 0,
    val matchConfidence: Double = 0.0,
    val match: SourceCandidateMatch = SourceCandidateMatch(),
    val transport: SourceCandidateTransport,
    val metadata: SourceCandidateMetadata = SourceCandidateMetadata(),
)

@Serializable
internal data class SourcePluginRawEvent(
    val event: String,
    val candidate: SourceCandidate? = null,
    val sourceId: String? = null,
    val category: String? = null,
    val message: String? = null,
    val retryable: Boolean = false,
    val queried: Int = 0,
    val succeeded: Int = 0,
    val failed: Int = 0,
    val durationMs: Long = 0L,
    val afterEvents: Int = 0,
)

sealed interface SourcePluginEvent {
    data class Candidate(val candidate: SourceCandidate) : SourcePluginEvent
    data class SourceError(
        val sourceId: String,
        val category: String,
        val message: String,
        val retryable: Boolean,
    ) : SourcePluginEvent
    data class Done(
        val queried: Int,
        val succeeded: Int,
        val failed: Int,
        val durationMs: Long,
    ) : SourcePluginEvent
    data class HostError(
        val message: String,
        val afterEvents: Int,
    ) : SourcePluginEvent
}

@Serializable
data class SourcePluginPlayRequest(
    val candidate: SourceCandidate,
    val title: String,
    val episode: Int,
    val anilistId: Int = 0,
    val altTitles: List<String> = emptyList(),
)
