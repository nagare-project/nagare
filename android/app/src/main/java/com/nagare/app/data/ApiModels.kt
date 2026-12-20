package com.nagare.app.data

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
