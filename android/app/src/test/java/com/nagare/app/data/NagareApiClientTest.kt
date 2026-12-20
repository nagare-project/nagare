package com.nagare.app.data

import com.nagare.app.core.CoreEndpoint
import java.net.Proxy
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
}
