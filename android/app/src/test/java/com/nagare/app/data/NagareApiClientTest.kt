package com.nagare.app.data

import com.nagare.app.core.CoreEndpoint
import java.net.Proxy
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

class NagareApiClientTest {

    private lateinit var server: MockWebServer
    private lateinit var client: NagareApiClient

    private val testToken = "test-loopback-secret-token"

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val baseUrl = server.url("/").toString().trimEnd('/')
        client = NagareApiClient(
            CoreEndpoint(
                baseUrl = baseUrl,
                port = server.port,
                token = testToken,
                running = true,
            ),
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    @Test
    fun attachesBearerAndNagareTokenHeaders() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"loggedIn":true,"entries":[]}}"""),
        )

        val lists = client.getLists()
        assertTrue(lists.loggedIn)
        assertTrue(lists.entries.isEmpty())

        val req = server.takeRequest()
        assertEquals("GET", req.method)
        assertEquals("/api/lists", req.path)
        assertEquals("Bearer $testToken", req.getHeader(NagareApiClient.HEADER_AUTHORIZATION))
        assertEquals(testToken, req.getHeader(NagareApiClient.HEADER_NAGARE_TOKEN))
    }

    @Test
    fun handlesStringErrorEnvelopeFromGoServer() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(404)
                .setBody("""{"success":false,"data":null,"error":"找不到该库目录"}"""),
        )

        try {
            client.removeFolder("missing-id")
            fail("Expected NagareApiException")
        } catch (err: NagareApiException) {
            assertEquals(404, err.statusCode)
            assertEquals("找不到该库目录", err.message)
            assertNull(err.code)
        }

        val req = server.takeRequest()
        assertEquals("DELETE", req.method)
        assertEquals("/api/library/folders/missing-id", req.path)
        assertEquals("Bearer $testToken", req.getHeader(NagareApiClient.HEADER_AUTHORIZATION))
        assertEquals(testToken, req.getHeader(NagareApiClient.HEADER_NAGARE_TOKEN))
    }

    @Test
    fun handlesStructuredObjectErrorEnvelope() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(401)
                .setBody("""{"success":false,"data":null,"error":{"message":"session expired","code":"AUTH_EXPIRED"}}"""),
        )

        try {
            client.getSettings()
            fail("Expected NagareApiException")
        } catch (err: NagareApiException) {
            assertEquals(401, err.statusCode)
            assertEquals("session expired", err.message)
            assertEquals("AUTH_EXPIRED", err.code)
        }
    }

    @Test
    fun mobileDanmakuLifecycleEndpointsWorkEndToEnd() = runTest {
        val fileId = "[Sub] Frieren - 01 [1080p].mkv|3145728|1788249600000"
        val danmakuEnvelope = """
            {
              "success": true,
              "data": {
                "hasTrack": true,
                "visible": true,
                "epLabel": "第 1 集",
                "count": 1240,
                "animeTitle": "葬送的芙莉莲",
                "episodeId": 10001001,
                "opacity": 75,
                "area": 0.75,
                "fontSize": 50,
                "scrollDur": 11.0,
                "heatmap": [0.1, 0.5, 1.0],
                "episodes": [
                  {"id": 10001001, "num": "1", "title": "旅途的终点"}
                ],
                "allLoaded": true,
                "payload": {
                  "version": 1,
                  "playResX": 1920,
                  "playResY": 1080,
                  "visible": true,
                  "events": []
                }
              }
            }
        """.trimIndent()

        server.enqueue(MockResponse().setResponseCode(200).setBody(danmakuEnvelope))
        val snap = client.getMobileDanmaku(fileId)
        assertTrue(snap.hasTrack)
        assertTrue(snap.visible)
        assertEquals(1240, snap.count)
        assertEquals(10001001L, snap.episodeId)
        assertEquals(3, snap.heatmap.size)
        assertEquals(1, snap.episodes.size)
        assertNotNull(snap.payloadJson)
        assertTrue(snap.payloadJson!!.contains("\"playResX\":1920"))

        val getReq = server.takeRequest()
        assertEquals("GET", getReq.method)
        assertEquals("/api/mobile/danmaku", getReq.requestUrl?.encodedPath)
        assertEquals(fileId, getReq.requestUrl?.queryParameter("fileId"))

        server.enqueue(MockResponse().setResponseCode(200).setBody(danmakuEnvelope))
        client.updateDanmakuStyle(
            fileId = fileId,
            opacity = 60,
            area = 0.5,
            fontSize = 42,
            scrollDur = 10.0,
        )
        val styleReq = server.takeRequest()
        assertEquals("POST", styleReq.method)
        assertEquals("/api/mobile/danmaku/style", styleReq.path)
        val styleBody = styleReq.body.readUtf8()
        assertTrue(styleBody.contains("\"opacity\":60"))
        assertTrue(styleBody.contains("\"fontSize\":42"))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"visible":false}}"""),
        )
        val vis = client.setDanmakuVisible(false)
        assertFalse(vis.visible)
        val visReq = server.takeRequest()
        assertEquals("/api/mobile/danmaku/visible", visReq.path)
        assertTrue(visReq.body.readUtf8().contains("\"visible\":false"))

        server.enqueue(MockResponse().setResponseCode(200).setBody(danmakuEnvelope))
        client.resetDanmakuStyle(fileId)
        val resetReq = server.takeRequest()
        assertEquals("/api/mobile/danmaku/reset", resetReq.path)

        server.enqueue(MockResponse().setResponseCode(200).setBody(danmakuEnvelope))
        client.switchDanmakuSource(
            fileId = fileId,
            episodeId = 10001002L,
            dandanAnimeId = 10001L,
            bgmId = 400602,
            animeTitle = "葬送的芙莉莲",
        )
        val switchReq = server.takeRequest()
        assertEquals("/api/mobile/danmaku/source", switchReq.path)
        assertTrue(switchReq.body.readUtf8().contains("\"episodeId\":10001002"))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"results":[{"dandanAnimeId":10001,"bgmId":400602,"title":"葬送的芙莉莲","episodes":28}]}}"""),
        )
        val search = client.searchDanmaku("芙莉莲")
        assertEquals(1, search.results.size)
        assertEquals(10001L, search.results.first().dandanAnimeId)
        val searchReq = server.takeRequest()
        assertEquals("/api/mobile/danmaku/search", searchReq.requestUrl?.encodedPath)
        assertEquals("芙莉莲", searchReq.requestUrl?.queryParameter("q"))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"episodes":[{"id":10001001,"num":"1","title":"旅途的终点"}]}}"""),
        )
        val eps = client.getDanmakuEpisodes(dandanAnimeId = 10001L, bgmId = 400602)
        assertEquals(1, eps.episodes.size)
        val epsReq = server.takeRequest()
        assertEquals("10001", epsReq.requestUrl?.queryParameter("dandanAnimeId"))
        assertEquals("400602", epsReq.requestUrl?.queryParameter("bgmId"))
    }

    @Test
    fun mobileProgressAndEpisodeNavEndpointsWork() = runTest {
        val fileId = "ep02.mkv|100|200"

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"saved":true,"completed":true}}"""),
        )
        val prog = client.reportProgress(fileId = fileId, positionSec = 1350.0, durationSec = 1420.0)
        assertTrue(prog.saved)
        assertTrue(prog.completed)
        val progReq = server.takeRequest()
        assertEquals("POST", progReq.method)
        assertEquals("/api/mobile/progress", progReq.path)
        val progBody = progReq.body.readUtf8()
        assertTrue(progBody.contains("\"positionSec\":1350.0"))
        assertTrue(progBody.contains("\"durationSec\":1420.0"))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """
                    {
                      "success": true,
                      "data": {
                        "prev": {"fileId": "ep01.mkv|100|200", "path": "/media/ep01.mkv", "title": "葬送的芙莉莲", "episode": 1},
                        "next": {"fileId": "ep03.mkv|100|200", "path": "/media/ep03.mkv", "title": "葬送的芙莉莲", "episode": 3}
                      }
                    }
                    """.trimIndent(),
                ),
        )
        val nav = client.getEpisodeNav(fileId)
        assertEquals("ep01.mkv|100|200", nav.prev?.fileId)
        assertEquals(1, nav.prev?.episode)
        assertEquals("ep03.mkv|100|200", nav.next?.fileId)
        assertEquals(3, nav.next?.episode)
        val navReq = server.takeRequest()
        assertEquals("/api/mobile/episodes/nav", navReq.requestUrl?.encodedPath)
        assertEquals(fileId, navReq.requestUrl?.queryParameter("fileId"))
    }

    @Test
    fun buildsEncodedMediaStreamAndArtUrls() {
        val fileId = "[Sub] Frieren - 01 [1080p].mkv|3145728|1788249600000"
        val streamUrl = client.mediaStreamUrl(fileId)
        assertTrue(streamUrl.contains("/api/mobile/media?"))
        assertTrue(streamUrl.contains("fileId="))
        assertFalse(streamUrl.contains("token="))
        assertFalse(streamUrl.contains(" "))
        assertFalse(streamUrl.contains("|"))

        val baseUrl = server.url("/").toString().trimEnd('/')
        assertEquals("$baseUrl/art/cap/remote/abc", client.artUrl("/art/cap/remote/abc"))
        assertEquals("https://cdn.example.test/cover.jpg", client.artUrl("https://cdn.example.test/cover.jpg"))
        assertEquals("", client.artUrl(""))
    }

    @Test
    fun defaultHttpClientDisablesProxyAndUses60sReadTimeout() {
        val httpClient = NagareApiClient.defaultHttpClient()
        assertEquals(Proxy.NO_PROXY, httpClient.proxy)
        assertEquals(60_000, httpClient.readTimeoutMillis)
    }

    @Test
    fun throwsClearErrorWhenCoreNotRunning() = runTest {
        val stoppedClient = NagareApiClient(endpointProvider = { null })
        try {
            stoppedClient.getDiscover()
            fail("Expected NagareApiException when core is not running")
        } catch (err: NagareApiException) {
            assertEquals(0, err.statusCode)
            assertTrue(err.message.contains("not running"))
        }
    }

    @Test
    fun episodesOffsetTopYearsAndAssociationEndpointsWork() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":[{"episode":1,"title":"旅途的终点"}]}"""),
        )
        val eps = client.getEpisodeMetadata(154587)
        assertEquals(1, eps.size)
        assertEquals("旅途的终点", eps.first().title)
        val epsReq = server.takeRequest()
        assertEquals("GET", epsReq.method)
        assertEquals("/api/anime/154587/episodes", epsReq.path)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"known":true,"offset":28,"ruleOffsets":[12]}}"""),
        )
        val offset = client.getEpisodeOffset(180003)
        assertTrue(offset.known)
        assertEquals(28, offset.offset)
        assertEquals(listOf(12), offset.ruleOffsets)
        assertEquals("/api/anime/180003/episode-offset", server.takeRequest().path)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"years":[{"year":2026,"count":120}],"fetchedAt":1792065600}}"""),
        )
        val years = client.getTopYears()
        assertEquals(1, years.years.size)
        assertEquals("/api/top/years", server.takeRequest().path)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"association":{"mode":"manual","anilistId":130003,"title":"孤独摇滚！","setAt":1792065600000}}}"""),
        )
        val assoc = client.setAssociation(clusterKey = "ck-1", mode = "manual", anilistId = 130003)
        assertEquals("manual", assoc?.mode)
        assertEquals(130003, assoc?.anilistId)
        val putReq = server.takeRequest()
        assertEquals("PUT", putReq.method)
        assertEquals("/api/library/association", putReq.path)
        assertTrue(putReq.body.readUtf8().contains("\"clusterKey\":\"ck-1\""))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"association":null}}"""),
        )
        val dismissed = client.dismissSyncedElsewhere(clusterKey = "ck-1", anilistId = 22)
        assertNull(dismissed)
        val dismissReq = server.takeRequest()
        assertEquals("POST", dismissReq.method)
        assertEquals("/api/library/association/dismiss-synced", dismissReq.path)
    }

    @Test
    fun syncRetryMagnetSearchAndSourcesEndpointsWork() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"synced":2,"remaining":0}}"""),
        )
        val retry = client.retrySync()
        assertEquals(2, retry.synced)
        val retryReq = server.takeRequest()
        assertEquals("POST", retryReq.method)
        assertEquals("/api/player/sync/retry", retryReq.path)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """
                    {
                      "success": true,
                      "data": {
                        "query": "芙莉莲",
                        "items": [
                          {
                            "title": "[ANi] Frieren - 01 [1080p]",
                            "magnet": "magnet:?xt=urn:btih:0123",
                            "size": "600 MB",
                            "fansub": "ANi",
                            "date": "2026-10-03",
                            "source": "fake",
                            "kind": "main",
                            "episode": 1
                          }
                        ],
                        "sources": [
                          {"source":"fake","state":"ok","count":1,"rawCount":1,"dropped":0,"latencyMs":42}
                        ]
                      }
                    }
                    """.trimIndent(),
                ),
        )
        val search = client.searchMagnets(
            query = "芙莉莲",
            episode = 1,
            absolute = 29,
            anilistId = 180003,
            bgmId = 400602,
            year = 2026,
            altTitles = listOf("Sousou no Frieren", "Frieren"),
        )
        assertEquals(1, search.items.size)
        val searchReq = server.takeRequest()
        assertEquals("GET", searchReq.method)
        assertEquals("/api/search", searchReq.requestUrl?.encodedPath)
        assertEquals("芙莉莲", searchReq.requestUrl?.queryParameter("q"))
        assertEquals("1", searchReq.requestUrl?.queryParameter("episode"))
        assertEquals("29", searchReq.requestUrl?.queryParameter("absolute"))
        assertEquals("180003", searchReq.requestUrl?.queryParameter("anilist"))
        assertEquals("400602", searchReq.requestUrl?.queryParameter("bgm"))
        assertEquals(listOf("Sousou no Frieren", "Frieren"), searchReq.requestUrl?.queryParameterValues("title"))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{}}"""),
        )
        client.setSourceEnabled("fake/sub", true)
        val enableReq = server.takeRequest()
        assertEquals("POST", enableReq.method)
        assertEquals("/api/sources/fake%2Fsub/enabled", enableReq.requestUrl?.encodedPath)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"source":"fake","state":"ok","count":3,"rawCount":3,"dropped":0,"latencyMs":15}}"""),
        )
        val check = client.selfCheckSource("fake")
        assertEquals("ok", check.state)
        assertEquals("/api/sources/fake/selfcheck", server.takeRequest().path)
    }

    @Test
    fun streamPluginMagnetsAndSourceCandidatesParseNdjson() = runTest {
        val pluginNdjson = """
            {"event":"scope","scope":"all"}
            {"event":"item","item":{"title":"[ANi] Frieren - 01","magnet":"magnet:?xt=urn:btih:abc","size":"500 MB","fansub":null,"date":null,"source":"plugin:mikan","kind":"main","episode":1}}
            {"event":"item","outcome":{"source":"plugin:mikan","state":"ok","count":1,"rawCount":1,"dropped":0,"latencyMs":120}}
            {"event":"done"}
        """.trimIndent() + "\n"

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setHeader("Content-Type", "application/x-ndjson; charset=utf-8")
                .setBody(pluginNdjson),
        )
        val magnetEvents = client.streamPluginMagnets(
            query = "芙莉莲",
            episode = 1,
            anilistId = 154587,
            altTitles = listOf("Frieren"),
        ).toList()
        assertEquals(4, magnetEvents.size)
        assertTrue(magnetEvents[0] is PluginSearchEvent.Scope)
        assertEquals("all", (magnetEvents[0] as PluginSearchEvent.Scope).scope)
        assertTrue(magnetEvents[1] is PluginSearchEvent.Item)
        assertEquals("plugin:mikan", (magnetEvents[1] as PluginSearchEvent.Item).item.source)
        assertTrue(magnetEvents[2] is PluginSearchEvent.Outcome)
        assertEquals("ok", (magnetEvents[2] as PluginSearchEvent.Outcome).outcome.state)
        assertEquals(PluginSearchEvent.Done, magnetEvents[3])

        val streamReq = server.takeRequest()
        assertEquals("GET", streamReq.method)
        assertEquals("/api/search/plugin", streamReq.requestUrl?.encodedPath)
        assertEquals("Bearer $testToken", streamReq.getHeader(NagareApiClient.HEADER_AUTHORIZATION))

        val candidatesNdjson = """
            {"event":"candidate","candidate":{"schema":"nagare-candidate/v1","id":"c1","sourceId":"src1","tier":1,"matchConfidence":0.95,"match":{"basis":["id"],"episodeNumber":1},"transport":{"type":"hls","url":"https://stream.example.test/1.m3u8"},"metadata":{"resolution":"1080p","episode":1}}}
            {"event":"source_error","sourceId":"src2","category":"network","message":"timeout","retryable":true}
            {"event":"done","queried":2,"succeeded":1,"failed":1,"durationMs":340}
        """.trimIndent() + "\n"

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setHeader("Content-Type", "application/x-ndjson; charset=utf-8")
                .setBody(candidatesNdjson),
        )
        val candidateEvents = client.streamSourceCandidates(
            SourceResolveRequest(
                subject = SourceResolveSubject(
                    ids = mapOf("anilist" to "154587"),
                    titles = listOf("葬送的芙莉莲"),
                ),
                episode = SourceResolveEpisode(number = "1"),
            ),
        ).toList()
        assertEquals(3, candidateEvents.size)
        assertTrue(candidateEvents[0] is SourcePluginEvent.Candidate)
        assertEquals("c1", (candidateEvents[0] as SourcePluginEvent.Candidate).candidate.id)
        assertTrue(candidateEvents[1] is SourcePluginEvent.SourceError)
        assertTrue((candidateEvents[1] as SourcePluginEvent.SourceError).retryable)
        assertTrue(candidateEvents[2] is SourcePluginEvent.Done)
        assertEquals(340L, (candidateEvents[2] as SourcePluginEvent.Done).durationMs)

        val candReq = server.takeRequest()
        assertEquals("POST", candReq.method)
        assertEquals("/api/source-plugin/candidates", candReq.path)
        val candBody = candReq.body.readUtf8()
        assertTrue(candBody.contains("\"schema\":\"nagare-resolve-request/v1\""))

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"fileId":"remote|c1","title":"葬送的芙莉莲","danmaku":{"state":"none"}}}"""),
        )
        val candidate = (candidateEvents[0] as SourcePluginEvent.Candidate).candidate
        val played = client.playSourceCandidate(
            candidate = candidate,
            title = "葬送的芙莉莲",
            episode = 1,
            anilistId = 154587,
        )
        assertEquals("remote|c1", played.fileId)
        val playCandReq = server.takeRequest()
        assertEquals("POST", playCandReq.method)
        assertEquals("/api/source-plugin/play", playCandReq.path)
        assertTrue(playCandReq.body.readUtf8().contains("\"schema\":\"nagare-candidate/v1\""))
    }

    @Test
    fun torrentAndDownloadsEndpointsWork() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"needSelection":false,"fileId":"torrent:abc:0","playbackId":"pb-1","title":"Frieren","danmaku":{"state":"loading"}}}"""),
        )
        val play = client.startTorrentPlay(
            TorrentPlayRequest(
                magnet = "magnet:?xt=urn:btih:abc",
                episodeHint = 1,
                anilistId = 154587,
                titles = listOf("葬送的芙莉莲"),
            ),
        )
        assertFalse(play.needSelection)
        assertEquals("torrent:abc:0", play.fileId)
        val playReq = server.takeRequest()
        assertEquals("POST", playReq.method)
        assertEquals("/api/torrent/play", playReq.path)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"success":true,"data":{"download":{"id":"0123","title":"Frieren","root":"/dl","state":"metadata","addedAt":1,"bytesDone":0,"peers":0,"seeders":0,"downRate":0}}}"""),
        )
        val added = client.addDownload(magnet = "magnet:?xt=urn:btih:0123", title = "Frieren")
        assertEquals("0123", added.id)
        assertEquals("/api/downloads", server.takeRequest().path)

        server.enqueue(MockResponse().setResponseCode(200).setBody("""{"success":true,"data":{}}"""))
        client.removeDownload("0123/abc")
        val delReq = server.takeRequest()
        assertEquals("DELETE", delReq.method)
        assertEquals("/api/downloads/0123%2Fabc", delReq.requestUrl?.encodedPath)

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """{"success":true,"data":{"download":{"id":"0123/abc","title":"Frieren","root":"/dl","state":"done","phase":"done","addedAt":1,"bytesDone":100,"peers":0,"seeders":0,"downRate":0,"seeding":false,"upRate":0,"uploadedBytes":125829120,"canStopSeeding":false}}}""",
                ),
        )
        val stopped = client.stopDownloadSeeding("0123/abc")
        assertEquals("0123/abc", stopped.id)
        assertFalse(stopped.seeding)
        assertFalse(stopped.isActive)
        assertEquals(0L, stopped.upRate)
        assertEquals(125829120L, stopped.uploadedBytes)
        assertFalse(stopped.canStopSeeding)
        val stopReq = server.takeRequest()
        assertEquals("POST", stopReq.method)
        assertEquals("/api/downloads/0123%2Fabc/stop-seeding", stopReq.requestUrl?.encodedPath)
        assertEquals("Bearer $testToken", stopReq.getHeader(NagareApiClient.HEADER_AUTHORIZATION))
        assertEquals(testToken, stopReq.getHeader(NagareApiClient.HEADER_NAGARE_TOKEN))
    }

    @Test
    fun stableArtworkCacheKeyIgnoresLoopbackPortAndCapabilityRotation() {
        val key1 = client.stableArtworkCacheKey("http://127.0.0.1:41001/art/cap-aaa/remote/deadbeef")
        val key2 = client.stableArtworkCacheKey("http://127.0.0.1:49999/art/cap-bbb/remote/deadbeef")
        assertEquals("nagare-art:remote/deadbeef", key1)
        assertEquals(key1, key2)
        assertNull(client.stableArtworkCacheKey("https://s4.anilist.co/file/anilistcdn/media/anime/cover.jpg"))
        assertNull(client.stableArtworkCacheKey("http://127.0.0.1:41001/api/library"))
    }
}
