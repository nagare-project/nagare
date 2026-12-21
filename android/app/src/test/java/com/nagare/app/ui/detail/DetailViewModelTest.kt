package com.nagare.app.ui.detail

import com.nagare.app.core.CoreEndpoint
import com.nagare.app.data.MagnetSearchItem
import com.nagare.app.data.NagareApiClient
import java.time.Instant
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class DetailViewModelTest {

    private lateinit var server: MockWebServer
    private lateinit var apiClient: NagareApiClient
    private lateinit var testDispatcher: TestDispatcher

    private val fixedNowMs = Instant.parse("2026-11-15T12:00:00Z").toEpochMilli()

    @Before
    fun setUp() {
        testDispatcher = StandardTestDispatcher()
        Dispatchers.setMain(testDispatcher)
        server = MockWebServer()
        server.start()
        val baseUrl = server.url("/").toString().trimEnd('/')
        apiClient = NagareApiClient(
            CoreEndpoint(
                baseUrl = baseUrl,
                port = server.port,
                token = "test-detail-token",
                running = true,
            ),
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
        Dispatchers.resetMain()
    }

    // ---------- 1. Silent degradation when episode metadata & offset fail ----------

    @Test
    fun detailLoadsConcurrentlyAndDegradesSilentlyWhenMetadataAndOffsetFail() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/anime/154587" -> jsonOk(detailJson(episodes = 4))
                    path == "/api/anime/154587/episodes" -> jsonError(500, "metadata down")
                    path == "/api/anime/154587/episode-offset" -> jsonError(500, "offset down")
                    path == "/api/library" -> jsonOk(singleClusterLibraryJson())
                    path == "/api/lists" -> jsonOk("""{"loggedIn":true,"entries":[]}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = DetailViewModel(
            apiClient = apiClient,
            anilistId = 154587,
            clusterKey = "",
            clockMs = { fixedNowMs },
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val state = vm.uiState.value
        assertNull(state.error)
        assertNotNull(state.detail)
        assertEquals("葬送的芙莉莲 第2季", state.detail?.title)
        assertNull(state.episodeOffset)
        assertTrue(state.episodeMetadata.isEmpty())
        assertEquals(4, state.episodes.size)
        assertFalse(state.episodes[0].isMissing)
        assertTrue(state.episodes[1].isMissing)
    }

    // ---------- 2. Catalog + local merge: cross-season offset, multi-version, missing episodes ----------

    @Test
    fun catalogAndLocalEpisodesMergeWithOffsetMultiVersionAndMissingPlaceholders() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/anime/200" -> jsonOk(detailJson(id = 200, episodes = 12, status = "RELEASING"))
                    path == "/api/anime/200/episodes" -> jsonOk(
                        """
                        [
                          {"episode":1,"title":"出发","duration":24,"airedAt":"2026-10-01T15:00:00Z","airDate":"2026-10-01"},
                          {"episode":2,"title":"森林","duration":24,"airedAt":"2026-10-08T15:00:00Z","airDate":"2026-10-08"},
                          {"episode":3,"title":"迷宫","duration":24,"airedAt":"2026-10-15T15:00:00Z","airDate":"2026-10-15"},
                          {"episode":4,"title":"归途","duration":24,"airedAt":"2026-10-22T15:00:00Z","airDate":"2026-10-22"},
                          {"episode":5,"title":"未来之约","duration":24,"airedAt":"2026-11-29T15:00:00Z","airDate":"2026-11-29"}
                        ]
                        """.trimIndent(),
                    )
                    path == "/api/anime/200/episode-offset" -> jsonOk(
                        """{"known":true,"offset":12,"ruleOffsets":[12]}""",
                    )
                    path == "/api/library" -> jsonOk(multiVersionOffsetLibraryJson())
                    path == "/api/lists" -> jsonOk("""{"loggedIn":true,"entries":[]}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = DetailViewModel(
            apiClient = apiClient,
            anilistId = 200,
            clusterKey = "",
            clockMs = { fixedNowMs },
        )
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        val state = vm.uiState.value
        assertNull(state.error)
        // Episode 5 is future (2026-11-29 > 2026-11-15), so only aired episodes 1..4 are listed.
        assertEquals(4, state.episodes.size)
        assertEquals(listOf(1, 2, 3, 4), state.episodes.map { it.episode })

        // Ep 1 (raw ep 13 - offset 12 = 1): present in two clusters -> 2 versions, completed
        val ep1 = state.episodes[0]
        assertFalse(ep1.isMissing)
        assertEquals("出发", ep1.title)
        assertEquals(2, ep1.versionCount)
        assertTrue(ep1.completed)
        assertEquals("f1-ani", ep1.primaryVersion?.fileId)

        // Ep 2 (raw ep 14 - offset 12 = 2): in-progress (420s / 1440s)
        val ep2 = state.episodes[1]
        assertFalse(ep2.isMissing)
        assertEquals("森林", ep2.title)
        assertEquals(1, ep2.versionCount)
        assertFalse(ep2.completed)
        assertEquals(420.0, ep2.positionSec, 0.01)

        // Ep 3 & 4: missing from library with air date placeholder
        val ep3 = state.episodes[2]
        assertTrue(ep3.isMissing)
        assertEquals("迷宫", ep3.title)
        assertEquals("库里没有 · 2026-10-15", ep3.subtitle)
        assertEquals(0, ep3.versionCount)

        val ep4 = state.episodes[3]
        assertTrue(ep4.isMissing)
        assertEquals("库里没有 · 2026-10-22", ep4.subtitle)

        // Hero primary CTA should pick in-progress Ep 2
        assertEquals(2, state.primaryEpisode?.episode)
        assertEquals("f2-ani", state.primaryEpisode?.primaryVersion?.fileId)
    }

    // ---------- 3. Watchlist save / delete & backend status enum ----------

    @Test
    fun watchlistSaveAndDeleteUseBackendPlanToWatchStatus() = runTest(testDispatcher) {
        val requests = java.util.Collections.synchronizedList(mutableListOf<Pair<String, String>>())
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                val body = request.body.readUtf8()
                requests.add("${request.method} $path" to body)
                return when {
                    request.method == "GET" && path == "/api/anime/300" -> jsonOk(detailJson(id = 300, episodes = 12))
                    request.method == "GET" && path == "/api/anime/300/episodes" -> jsonOk("[]")
                    request.method == "GET" && path == "/api/anime/300/episode-offset" -> jsonOk("""{"known":false,"offset":0}""")
                    request.method == "GET" && path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    request.method == "GET" && path == "/api/lists" -> jsonOk(
                        """
                        {
                          "loggedIn": true,
                          "entries": [
                            {
                              "anilistId": 300,
                              "status": "plan_to_watch",
                              "currentEpisode": 3,
                              "score": 8,
                              "media": {"anilistId": 300, "title": "测试番剧"}
                            }
                          ]
                        }
                        """.trimIndent(),
                    )
                    request.method == "POST" && path == "/api/lists/300" -> jsonOk(
                        """
                        {
                          "anilistId": 300,
                          "status": "plan_to_watch",
                          "currentEpisode": 5,
                          "score": 9,
                          "media": {"anilistId": 300, "title": "测试番剧"}
                        }
                        """.trimIndent(),
                    )
                    request.method == "DELETE" && path == "/api/lists/300" -> jsonOk("""{"deleted":true}""")
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = DetailViewModel(apiClient, anilistId = 300, clusterKey = "", clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        assertEquals("plan_to_watch", vm.uiState.value.watchlistStatus)
        assertEquals(3, vm.uiState.value.watchlistEpisode)
        assertEquals(8, vm.uiState.value.watchlistScore)
        assertEquals("想看", DetailViewModel.formatWatchlistStatusLabel("plan_to_watch"))
        assertEquals("plan_to_watch", DetailViewModel.normalizeWatchlistStatus("planned"))

        var savedCallbackCount = 0
        vm.saveWatchlistEntry(status = "planned", currentEpisode = 5, score = 9) {
            savedCallbackCount += 1
        }
        runCurrent()
        awaitCondition { !vm.uiState.value.updatingWatchlist && savedCallbackCount == 1 }

        val postBody = requests.last { it.first == "POST /api/lists/300" }.second
        assertTrue("Expected plan_to_watch in request body: $postBody", postBody.contains(""""status":"plan_to_watch""""))
        assertTrue(postBody.contains(""""currentEpisode":5"""))
        assertTrue(postBody.contains(""""score":9"""))
        assertEquals("plan_to_watch", vm.uiState.value.watchlistStatus)
        assertEquals(5, vm.uiState.value.watchlistEpisode)
        assertEquals(9, vm.uiState.value.watchlistScore)

        var removedCallbackCount = 0
        vm.removeWatchlistEntry { removedCallbackCount += 1 }
        runCurrent()
        awaitCondition { !vm.uiState.value.updatingWatchlist && removedCallbackCount == 1 }

        assertTrue(requests.any { it.first == "DELETE /api/lists/300" })
        assertNull(vm.uiState.value.watchlistEntry)
        assertNull(vm.uiState.value.watchlistStatus)
        assertEquals(0, vm.uiState.value.watchlistEpisode)
        assertNull(vm.uiState.value.watchlistScore)
    }

    // ---------- 4. Magnet deduplication & subtitle / fansub filtering ----------

    @Test
    fun magnetSearchMergesStreamingResultsDeduplicatesAndFilters() = runTest(testDispatcher) {
        val hashDup = "0123456789abcdef0123456789abcdef01234567"
        val hashSimp = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        val hashTrad = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path.startsWith("/api/anime/400/episodes") -> jsonOk("[]")
                    path.startsWith("/api/anime/400/episode-offset") -> jsonOk("""{"known":true,"offset":12}""")
                    path.startsWith("/api/anime/400") -> jsonOk(detailJson(id = 400, episodes = 12))
                    path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    path == "/api/lists" -> jsonOk("""{"loggedIn":false,"entries":[]}""")
                    path == "/api/sources" -> jsonOk("""{"sources":[{"id":"dmhy","name":"动漫花园","enabled":true}],"rules":{"loaded":0}}""")
                    path.startsWith("/api/search/plugin") -> {
                        val ndjson = listOf(
                            """{"event":"item","item":{"title":"[ANi] 测试番剧 - 15 [1080P][Baha][WEB-DL][简繁内封]","magnet":"magnet:?xt=urn:btih:$hashDup","size":"520 MB","fansub":"ANi","source":"plugin:anibt","seeders":80,"episode":15,"group":"ANi","resolution":"1080P"}}""",
                            """{"event":"item","item":{"title":"[LoliHouse] 测试番剧 - 14 [WebRip 1080p HEVC][简体内嵌]","magnet":"magnet:?xt=urn:btih:$hashSimp","size":"410 MB","fansub":"LoliHouse","source":"plugin:garden","seeders":45,"episode":14,"group":"LoliHouse"}}""",
                            """{"event":"done"}""",
                        ).joinToString("\n") + "\n"
                        MockResponse()
                            .setResponseCode(200)
                            .setHeader("Content-Type", "application/x-ndjson; charset=utf-8")
                            .setBody(ndjson)
                    }
                    path.startsWith("/api/search") -> jsonOk(
                        """
                        {
                          "query": "测试番剧",
                          "items": [
                            {
                              "title": "[ANi] 测试番剧 - 15 [1080P][Baha][WEB-DL][简繁内封]",
                              "magnet": "magnet:?xt=urn:btih:$hashDup",
                              "size": "520 MB",
                              "fansub": "ANi",
                              "source": "dmhy",
                              "seeders": 12,
                              "infohash": "$hashDup",
                              "episode": 15,
                              "group": "ANi",
                              "resolution": "1080P"
                            },
                            {
                              "title": "[喵萌奶茶屋] 测试番剧 - 13 [1080p][繁體內嵌]",
                              "magnet": "magnet:?xt=urn:btih:$hashTrad",
                              "size": "480 MB",
                              "fansub": "喵萌奶茶屋",
                              "source": "dmhy",
                              "seeders": 25,
                              "infohash": "$hashTrad",
                              "episode": 13,
                              "group": "喵萌奶茶屋"
                            }
                          ],
                          "sources": []
                        }
                        """.trimIndent(),
                    )
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = DetailViewModel(apiClient, anilistId = 400, clusterKey = "", clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.ensureMagnetSearchInitialized()
        runCurrent()
        awaitCondition { !vm.uiState.value.magnetSheet.isSearching && vm.uiState.value.magnetSheet.allRows.size == 3 }

        val sheetAll = vm.uiState.value.magnetSheet
        // 4 raw items -> 3 deduplicated rows; ANi row kept higher seeders (80 > 12) and episode badge offset 15 - 12 = 第 3 集
        assertEquals(3, sheetAll.allRows.size)
        val aniRow = sheetAll.allRows.first { it.fansub == "ANi" }
        assertEquals(80, aniRow.item.seeders)
        assertEquals("第 3 集", aniRow.episodeBadge)
        assertEquals("简繁内封", aniRow.subtitleTag)

        // Filter Simplified Chinese: keeps ANi (简繁) and LoliHouse (简体), drops 喵萌奶茶屋 (繁体)
        vm.selectMagnetSubtitleFilter(MagnetSubtitleFilter.SIMP)
        val simpRows = vm.uiState.value.magnetSheet.filteredRows
        assertEquals(2, simpRows.size)
        assertTrue(simpRows.none { it.fansub == "喵萌奶茶屋" })

        // Filter Traditional Chinese: keeps ANi (简繁) and 喵萌奶茶屋 (繁体), drops LoliHouse (简体)
        vm.selectMagnetSubtitleFilter(MagnetSubtitleFilter.TRAD)
        val tradRows = vm.uiState.value.magnetSheet.filteredRows
        assertEquals(2, tradRows.size)
        assertTrue(tradRows.none { it.fansub == "LoliHouse" })

        // Further narrow by fansub
        vm.selectMagnetFansub("喵萌奶茶屋")
        val fansubRows = vm.uiState.value.magnetSheet.filteredRows
        assertEquals(1, fansubRows.size)
        assertEquals("喵萌奶茶屋", fansubRows.first().fansub)
        assertEquals("第 1 集", fansubRows.first().episodeBadge)
    }

    @Test
    fun dedupeMagnetItemsPureFunctionPrefersHigherSeedersAndMergesMissingFields() {
        val hash = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
        val low = MagnetSearchItem(
            title = "[Sub] Show - 01 [1080p]",
            magnet = "magnet:?xt=urn:btih:$hash",
            source = "dmhy",
            seeders = 5,
            fansub = "Sub",
            torrentUrl = "https://example.com/1.torrent",
        )
        val high = MagnetSearchItem(
            title = "[Sub] Show - 01 [1080p]",
            magnet = "magnet:?xt=urn:btih:$hash",
            source = "garden",
            seeders = 42,
            infohash = hash,
            fileIndex = 0,
        )
        val deduped = DetailViewModel.dedupeMagnetItems(listOf(low, high))
        assertEquals(1, deduped.size)
        assertEquals(42, deduped.first().seeders)
        assertEquals("Sub", deduped.first().fansub)
        assertEquals("https://example.com/1.torrent", deduped.first().torrentUrl)
        assertEquals(0, deduped.first().fileIndex)
    }

    // ---------- 5. Online source candidate streaming & priority sorting ----------

    @Test
    fun onlineSourceStreamingCollectsAndSortsCandidatesOnlineBeforeTorrent() = runTest(testDispatcher) {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                return when {
                    path == "/api/anime/500" -> jsonOk(detailJson(id = 500, episodes = 12))
                    path == "/api/anime/500/episodes" -> jsonOk("[]")
                    path == "/api/anime/500/episode-offset" -> jsonOk("""{"known":false,"offset":0}""")
                    path == "/api/library" -> jsonOk("""{"folders":[],"clusters":[],"continueWatching":[]}""")
                    path == "/api/lists" -> jsonOk("""{"loggedIn":false,"entries":[]}""")
                    path == "/api/source-plugin" -> jsonOk(
                        """
                        {
                          "config": {"enabled": true},
                          "status": {"phase": "ready"},
                          "sources": [
                            {"id": "web-a", "name": "樱花直连", "kind": "web", "enabled": true, "status": "ready"},
                            {"id": "bt-b", "name": "蜜柑 BT", "kind": "torrent", "enabled": true, "status": "ready"}
                          ]
                        }
                        """.trimIndent(),
                    )
                    path == "/api/source-plugin/candidates" -> {
                        val ndjson = listOf(
                            """{"event":"candidate","candidate":{"id":"c-bt","sourceId":"bt-b","tier":1,"matchConfidence":0.90,"transport":{"type":"torrent","magnet":"magnet:?xt=urn:btih:1234"},"metadata":{"resolution":"1080P","subtitleLanguages":["zh-Hans"],"seeders":50}}}""",
                            """{"event":"candidate","candidate":{"id":"c-hls","sourceId":"web-a","tier":1,"matchConfidence":0.90,"transport":{"type":"hls","url":"https://cdn.example.com/1.m3u8"},"metadata":{"resolution":"1080P","subtitleLanguages":["zh-Hans"],"channel":"主线"}}}""",
                            """{"event":"done","queried":2,"succeeded":2,"failed":0,"durationMs":120}""",
                        ).joinToString("\n") + "\n"
                        MockResponse()
                            .setResponseCode(200)
                            .setHeader("Content-Type", "application/x-ndjson; charset=utf-8")
                            .setBody(ndjson)
                    }
                    else -> jsonError(404, "unexpected $path")
                }
            }
        }

        val vm = DetailViewModel(apiClient, anilistId = 500, clusterKey = "", clockMs = { fixedNowMs })
        runCurrent()
        awaitCondition { !vm.uiState.value.loading }

        vm.findOnlineSourceForEpisode(3)
        runCurrent()
        awaitCondition { vm.uiState.value.onlineSources.streamDone && vm.uiState.value.onlineSources.candidates.size == 2 }

        val state = vm.uiState.value
        assertEquals(DetailEpisodeTab.ONLINE, state.selectedTab)
        assertTrue(state.onlineTabVisited)
        assertEquals(3, state.onlineSources.selectedEpisode)
        assertFalse(state.onlineSources.searching)
        // Online HLS candidate should be ranked before BT candidate
        assertEquals(listOf("c-hls", "c-bt"), state.onlineSources.candidates.map { it.id })
    }

    // ---------- Helpers ----------

    private fun jsonOk(dataJson: String): MockResponse =
        MockResponse()
            .setResponseCode(200)
            .setBody("""{"success":true,"data":$dataJson}""")

    private fun jsonError(code: Int, message: String): MockResponse =
        MockResponse()
            .setResponseCode(code)
            .setBody("""{"success":false,"data":null,"error":"$message"}""")

    private fun detailJson(
        id: Int = 154587,
        episodes: Int = 12,
        status: String = "FINISHED",
    ): String = """
        {
          "anilistId": $id,
          "title": "葬送的芙莉莲 第2季",
          "titleNative": "葬送のフリーレン",
          "titleRomaji": "Sousou no Frieren 2",
          "episodes": $episodes,
          "status": "$status",
          "format": "TV",
          "duration": 24,
          "studios": ["MADHOUSE"],
          "genres": ["冒险", "奇幻"],
          "episodeTitles": [
            {"episode": 1, "title": "第一话"},
            {"episode": 2, "title": "第二话"}
          ]
        }
    """.trimIndent()

    private fun singleClusterLibraryJson(): String = """
        {
          "folders": [],
          "clusters": [
            {
              "clusterKey": "frieren-local",
              "title": "葬送的芙莉莲",
              "episodeCount": 1,
              "association": {"mode": "manual", "anilistId": 154587},
              "groups": [
                {
                  "groupKey": "g1",
                  "label": "正片",
                  "sortMode": "episode",
                  "items": [
                    {
                      "fileId": "file-ep1",
                      "fileName": "[Sub] Frieren - 01.mkv",
                      "episode": 1,
                      "kind": "main",
                      "resolution": "1080P",
                      "sizeBytes": 500000000
                    }
                  ]
                }
              ]
            }
          ],
          "continueWatching": []
        }
    """.trimIndent()

    private fun multiVersionOffsetLibraryJson(): String = """
        {
          "folders": [],
          "clusters": [
            {
              "clusterKey": "cluster-ani",
              "title": "ANi 1080P",
              "episodeCount": 2,
              "association": {"mode": "manual", "anilistId": 200},
              "groups": [
                {
                  "groupKey": "g-ani",
                  "label": "正片",
                  "sortMode": "episode",
                  "items": [
                    {
                      "fileId": "f1-ani",
                      "fileName": "[ANi] Show - 13 [1080P].mp4",
                      "episode": 13,
                      "kind": "main",
                      "resolution": "1080P",
                      "group": "ANi",
                      "sizeBytes": 512000000,
                      "progress": {"positionSec": 1440.0, "durationSec": 1440.0, "completed": true}
                    },
                    {
                      "fileId": "f2-ani",
                      "fileName": "[ANi] Show - 14 [1080P].mp4",
                      "episode": 14,
                      "kind": "main",
                      "resolution": "1080P",
                      "group": "ANi",
                      "sizeBytes": 520000000,
                      "progress": {"positionSec": 420.0, "durationSec": 1440.0, "completed": false}
                    }
                  ]
                }
              ]
            },
            {
              "clusterKey": "cluster-loli",
              "title": "LoliHouse 720P",
              "episodeCount": 1,
              "matched": {"anilistId": 200},
              "groups": [
                {
                  "groupKey": "g-loli",
                  "label": "正片",
                  "sortMode": "episode",
                  "items": [
                    {
                      "fileId": "f1-loli",
                      "fileName": "[LoliHouse] Show - 13 [720P].mkv",
                      "episode": 13,
                      "kind": "main",
                      "resolution": "720P",
                      "group": "LoliHouse",
                      "sizeBytes": 310000000
                    }
                  ]
                }
              ]
            }
          ],
          "continueWatching": []
        }
    """.trimIndent()

    private fun TestScope.awaitCondition(
        timeoutMs: Long = 2_000L,
        condition: () -> Boolean,
    ) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (!condition()) {
            testScheduler.runCurrent()
            if (condition()) return
            if (System.currentTimeMillis() >= deadline) {
                fail("Timed out waiting for condition")
            }
            Thread.sleep(10)
        }
    }
}
