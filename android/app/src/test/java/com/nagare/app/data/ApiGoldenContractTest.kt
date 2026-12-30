package com.nagare.app.data

import java.io.File
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.KSerializer
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Deserializes the repository's real Go API golden fixtures under `testdata/api/`
 * using strict unknown-key rejection so Kotlin DTOs stay lockstep with the Go backend.
 */
class ApiGoldenContractTest {

    @OptIn(ExperimentalSerializationApi::class)
    private val strictJson = Json {
        ignoreUnknownKeys = false
        explicitNulls = false
    }

    private fun readGolden(fileName: String): String {
        val dir = resolveTestdataApiDir()
        val file = File(dir, fileName)
        assertTrue("Expected golden file to exist: ${file.absolutePath}", file.isFile)
        return file.readText(Charsets.UTF_8)
    }

    private fun resolveTestdataApiDir(): File {
        var current: File? = File(System.getProperty("user.dir") ?: ".").canonicalFile
        while (current != null) {
            val candidate = File(current, "testdata/api")
            if (File(candidate, "catalog-discover.json").isFile) {
                return candidate
            }
            current = current.parentFile
        }
        error("Could not locate testdata/api directory from user.dir=${System.getProperty("user.dir")}")
    }

    private fun <T> decodeStrict(fileName: String, serializer: KSerializer<T>): ApiEnvelope<T> {
        val raw = readGolden(fileName)
        return strictJson.decodeFromString(ApiEnvelope.serializer(serializer), raw)
    }

    @Test
    fun catalogDiscoverGoldenMatchesContract() {
        val env = decodeStrict("catalog-discover.json", DiscoverResponse.serializer())
        assertTrue(env.success)
        assertNull(env.error)

        val data = requireNotNull(env.data)
        assertEquals("FALL", data.season)
        assertEquals(2026, data.year)
        assertEquals(3, data.seasonTotal)
        assertEquals(3, data.seasonal.items.size)
        assertEquals(154587, data.seasonal.items.first().anilistId)
        assertEquals(2, data.trending.items.size)
        assertEquals(1, data.trending.items.first().rank)
        assertEquals(142, data.trending.items.first().watchers)
        assertTrue(data.gems.items.isEmpty())
        assertNotNull(data.gems.error)
        assertEquals(1, data.yearly.items.size)
        assertEquals(3, data.schedule.items.size)
        assertEquals(1792065600L, data.fetchedAt)
    }

    @Test
    fun catalogDiscoverOfflineGoldenMatchesContract() {
        val env = decodeStrict("catalog-discover-offline.json", DiscoverResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        val freshness = requireNotNull(data.freshness)
        assertTrue(freshness.stale)
        assertTrue(freshness.offline)
        assertEquals("2026-10-15T12:00:00Z", freshness.fetchedAt)
        assertEquals(1, data.gems.items.size)
    }

    @Test
    fun catalogSeasonalGoldenMatchesContract() {
        val env = decodeStrict("catalog-seasonal.json", SeasonalResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals("FALL", data.season)
        assertEquals(2026, data.year)
        assertEquals(3, data.items.size)

        val first = data.items.first()
        assertEquals(154587, first.anilistId)
        assertEquals(8, first.nextAiring?.episode)
        assertEquals(7, first.recentAiring?.episode)
        assertEquals("#88c197", first.posterTones?.tone)
        assertNull(data.items[1].posterTones)
    }

    @Test
    fun catalogScheduleGoldenMatchesContract() {
        val env = decodeStrict("catalog-schedule.json", ScheduleResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals(3, data.airings.size)
        assertTrue(data.airings.first().inLibrary)
        assertEquals(7, data.airings.first().episode)
        assertEquals("#d79cc0", data.airings[1].posterTones?.tone)
    }

    @Test
    fun catalogTopGoldenMatchesContract() {
        val env = decodeStrict("catalog-top.json", TopResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals(2, data.items.size)
        assertEquals(1, data.items[0].rank)
        assertEquals(2, data.items[1].rank)
        assertEquals(8.92, data.items[0].bangumiScore ?: 0.0, 0.001)
    }

    @Test
    fun catalogDetailGoldenMatchesContract() {
        val env = decodeStrict("catalog-detail.json", AnimeDetailResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals(154587, data.anilistId)
        assertEquals(400602, data.bgmId)
        assertEquals(1, data.relations.size)
        assertEquals("SEQUEL", data.relations.first().type)
        assertEquals(180003, data.relations.first().media.anilistId)
        assertEquals(1, data.recommendations.size)
        assertEquals(1, data.characters.size)
        assertEquals("MAIN", data.characters.first().role)
        assertEquals(2, data.episodeTitles.size)
        assertEquals("#88c197", data.posterTones?.tone)
    }

    @Test
    fun catalogSearchGoldenMatchesContract() {
        val env = decodeStrict("catalog-search.json", CatalogSearchResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals("芙莉莲", data.query)
        assertEquals(2, data.items.size)
    }

    @Test
    fun libraryPopulatedGoldenMatchesContract() {
        val env = decodeStrict("library-populated.json", LibraryResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals(2, data.folders.size)
        assertEquals(1, data.folders[0].dropped?.total)
        assertEquals("too-small", data.folders[0].dropped?.groups?.first()?.reason)
        assertNotNull(data.folders[1].error)

        assertEquals(3, data.clusters.size)
        val firstCluster = data.clusters[0]
        assertEquals("manual", firstCluster.association?.mode)
        assertEquals(2, firstCluster.association?.syncedElsewhere?.size)
        assertEquals(3, firstCluster.groups.first().items.size)
        assertTrue(firstCluster.groups.first().items[0].progress?.completed == true)
        assertNull(firstCluster.groups.first().items[2].progress)

        assertEquals(130003, data.clusters[1].matched?.anilistId)
        assertEquals("none", data.clusters[2].association?.mode)

        assertEquals(2, data.continueWatching.size)
        assertNull(data.continueWatching[0].banner)
        assertNotNull(data.continueWatching[1].banner)
        assertEquals(1792065600000L, data.scannedAt)
        assertEquals(1, data.identify?.done)
        assertEquals(3, data.identify?.total)
    }

    @Test
    fun libraryMutationsGoldensMatchContract() {
        val addEnv = decodeStrict("library-folder-add.json", AddFolderResponse.serializer())
        assertTrue(addEnv.success)
        assertEquals("f-0a1b2c3d", addEnv.data?.folder?.id)
        assertEquals(1, addEnv.data?.stats?.videos)

        val rescanEnv = decodeStrict("library-rescan.json", RescanResponse.serializer())
        assertTrue(rescanEnv.success)
        assertEquals(5, rescanEnv.data?.stats?.videos)
        assertEquals(3, rescanEnv.data?.stats?.clusters)
    }

    @Test
    fun listsGoldenMatchesContract() {
        val env = decodeStrict("lists.json", ListsResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertTrue(data.loggedIn)
        assertEquals(2, data.entries.size)
        assertEquals("watching", data.entries[0].status)
        assertEquals(9, data.entries[0].score)
        assertEquals(1792009800L, data.entries[0].lastWatchedAt)
        assertNull(data.entries[1].score)

        val saveEnv = decodeStrict("lists-save.json", ListEntry.serializer())
        assertTrue(saveEnv.success)
        assertEquals(154587, saveEnv.data?.anilistId)
    }

    @Test
    fun settingsGoldenMatchesContract() {
        val env = decodeStrict("settings.json", SettingsResponse.serializer())
        assertTrue(env.success)
        val data = requireNotNull(env.data)
        assertEquals("0.7.0", data.version)
        assertEquals("linux", data.platform)
        assertEquals("amd64", data.arch)
        assertTrue(data.animego.loggedIn)
        assertEquals("viewer@example.test", data.animego.email)
        assertEquals(312, data.coverCache?.count)
        assertEquals("off", data.player.anime4k)
        assertEquals("tray", data.background.mode)
        assertEquals(true, data.mpv?.found)
    }

    @Test
    fun authLoginAndErrorEnvelopeGoldensMatchContract() {
        val loginEnv = decodeStrict("auth-login.json", AuthLoginResponse.serializer())
        assertTrue(loginEnv.success)
        assertEquals("viewer@example.test", loginEnv.data?.user?.email)

        val errEnv = decodeStrict("library-folder-remove-not-found.json", String.serializer())
        assertFalse(errEnv.success)
        assertNull(errEnv.data)
        assertEquals("找不到该库目录", errEnv.error?.message)
    }

    @Test
    fun episodesOffsetAndTopYearsGoldensMatchContract() {
        val epEnv = decodeStrict("catalog-episodes.json", ListSerializer(EpisodeMetadata.serializer()))
        assertTrue(epEnv.success)
        val episodes = requireNotNull(epEnv.data)
        assertEquals(2, episodes.size)
        assertEquals(1, episodes[0].episode)
        assertEquals("The Journey's End", episodes[0].title)
        assertEquals(24, episodes[0].duration)
        assertNull(episodes[1].image)

        val knownEnv = decodeStrict("catalog-episode-offset-known.json", EpisodeOffsetResponse.serializer())
        assertTrue(knownEnv.data?.known == true)
        assertEquals(28, knownEnv.data?.offset)
        assertEquals(listOf(12), knownEnv.data?.ruleOffsets)

        val unknownEnv = decodeStrict("catalog-episode-offset-unknown.json", EpisodeOffsetResponse.serializer())
        assertFalse(unknownEnv.data?.known ?: true)
        assertEquals(0, unknownEnv.data?.offset)

        val yearsEnv = decodeStrict("catalog-top-years.json", TopYearsResponse.serializer())
        assertEquals(2, yearsEnv.data?.years?.size)
        assertEquals(2026, yearsEnv.data?.years?.first()?.year)
        assertEquals(120, yearsEnv.data?.years?.first()?.count)
    }

    @Test
    fun associationAndFsBrowseGoldensMatchContract() {
        val manualEnv = decodeStrict("library-association-manual.json", AssociationResponse.serializer())
        assertEquals("manual", manualEnv.data?.association?.mode)
        assertEquals(130003, manualEnv.data?.association?.anilistId)

        val autoEnv = decodeStrict("library-association-auto.json", AssociationResponse.serializer())
        assertTrue(autoEnv.success)
        assertNull(autoEnv.data?.association)

        val dismissEnv = decodeStrict("library-association-dismiss-synced.json", AssociationResponse.serializer())
        assertEquals(154587, dismissEnv.data?.association?.anilistId)
        assertEquals(1, dismissEnv.data?.association?.syncedElsewhere?.size)
        assertEquals(listOf(1, 2), dismissEnv.data?.association?.syncedElsewhere?.first()?.episodes)

        val dirsEnv = decodeStrict("fs-dirs.json", DirListingResponse.serializer())
        assertEquals("/media/anime", dirsEnv.data?.path)
        assertEquals(2, dirsEnv.data?.dirs?.size)
        assertFalse(dirsEnv.data?.truncated ?: true)

        val deleteEnv = decodeStrict("lists-delete.json", DeleteListEntryResponse.serializer())
        assertTrue(deleteEnv.data?.deleted == true)
    }

    @Test
    fun playerStatusConfigAndSyncRetryGoldensMatchContract() {
        val playEnv = decodeStrict("play.json", PlayResponse.serializer())
        assertEquals("pb-0001", playEnv.data?.playbackId)
        assertEquals("unmatched", playEnv.data?.danmaku?.state)

        val playingEnv = decodeStrict("player-status-playing.json", PlayerStatusResponse.serializer())
        assertTrue(playingEnv.data?.playing == true)
        assertEquals(1834, playingEnv.data?.danmaku?.count)

        val failedEnv = decodeStrict("player-status-paused-with-failures.json", PlayerStatusResponse.serializer())
        assertTrue(failedEnv.data?.paused == true)
        assertEquals("pb-0001", failedEnv.data?.playbackFailure?.playbackId)
        assertEquals(2, failedEnv.data?.sync?.pending)

        val retryEnv = decodeStrict("player-sync-retry.json", SyncRetryResponse.serializer())
        assertEquals(1, retryEnv.data?.synced)
        assertEquals(1, retryEnv.data?.remaining)
        assertNotNull(retryEnv.data?.reason)

        val cfgEnv = decodeStrict("player-config-apply-error.json", PlayerConfigResponse.serializer())
        assertEquals("off", cfgEnv.data?.anime4k)
        assertTrue(cfgEnv.data?.applied == true)
        assertNotNull(cfgEnv.data?.applyError)
    }

    @Test
    fun desktopSettingsAndTorrentGoldensMatchContract() {
        val settingsEnv = decodeStrict("desktop-settings.json", SettingsResponse.serializer())
        val torrent = requireNotNull(settingsEnv.data?.torrent)
        assertTrue(torrent.enabled)
        assertTrue(torrent.autoUpdateTrackers)
        assertTrue(torrent.seedAfterDownload)
        assertEquals("anacrolix", torrent.engine)
        assertEquals(true, torrent.diagnostics?.ipv6Available)
        assertEquals(47850, torrent.listenPort)
        assertEquals(16, torrent.defaultTrackers.size)

        val legacyTorrent = strictJson.decodeFromString(
            TorrentSettings.serializer(),
            """{"enabled":true,"seeding":false}""",
        )
        assertTrue(legacyTorrent.seedAfterDownload)
        assertFalse(legacyTorrent.seeding)

        val windowEnv = decodeStrict("settings-desktop-window.json", SettingsResponse.serializer())
        assertEquals(true, windowEnv.data?.desktop?.window)
        assertEquals(true, windowEnv.data?.mpv?.embedded)

        val fallbackEnv = decodeStrict("settings-desktop-fallback.json", SettingsResponse.serializer())
        assertNotNull(fallbackEnv.data?.desktop?.fallback)

        val cfgEnv = decodeStrict("desktop-torrent-config.json", TorrentSettings.serializer())
        assertTrue(cfgEnv.data?.seeding == true)
        assertTrue(cfgEnv.data?.seedAfterDownload == true)
        assertEquals(listOf("udp://tracker.example.test:6969/announce"), cfgEnv.data?.trackers)

        val selectEnv = decodeStrict("desktop-torrent-play-select.json", TorrentPlayResponse.serializer())
        assertTrue(selectEnv.data?.needSelection == true)
        assertEquals(2, selectEnv.data?.files?.size)
        assertNull(selectEnv.data?.files?.get(1)?.episode)

        val startedEnv = decodeStrict("desktop-torrent-play-started.json", TorrentPlayResponse.serializer())
        assertFalse(startedEnv.data?.needSelection ?: true)
        assertEquals("pb-0002", startedEnv.data?.playbackId)
        assertEquals("loading", startedEnv.data?.danmaku?.state)

        val activeStatusEnv = decodeStrict("desktop-torrent-status-active.json", TorrentStatusResponse.serializer())
        assertTrue(activeStatusEnv.data?.active == true)
        assertEquals("buffering", activeStatusEnv.data?.phase)
        assertEquals(12, activeStatusEnv.data?.peers)
        assertNotNull(activeStatusEnv.data?.error)

        val idleStatusEnv = decodeStrict("desktop-torrent-status-idle.json", TorrentStatusResponse.serializer())
        assertFalse(idleStatusEnv.data?.active ?: true)
        assertEquals("idle", idleStatusEnv.data?.phase)

        val unavailableEnv = decodeStrict("desktop-torrent-unavailable.json", String.serializer())
        assertFalse(unavailableEnv.success)
        assertNotNull(unavailableEnv.error?.message)
    }

    @Test
    fun downloadsSourcesAndSourcePluginGoldensMatchContract() {
        val downloadsEnv = decodeStrict("desktop-downloads.json", DownloadsResponse.serializer())
        val downloads = requireNotNull(downloadsEnv.data)
        assertEquals("/home/you/Downloads/nagare", downloads.dir)
        assertEquals(5, downloads.downloads.size)
        assertEquals("downloading", downloads.downloads[0].state)
        assertEquals("done", downloads.downloads[1].state)
        assertFalse(downloads.downloads[1].seeding)
        assertEquals(0L, downloads.downloads[1].upRate)
        assertEquals(0L, downloads.downloads[1].uploadedBytes)
        assertFalse(downloads.downloads[1].canStopSeeding)
        assertEquals(1, downloads.downloads[1].paths.size)
        assertEquals("failed", downloads.downloads[2].state)
        val v2 = downloads.downloads[3]
        assertEquals("paused", v2.phase)
        assertEquals("ERR_DISK_FULL", v2.errorCode)
        assertEquals("pausing", v2.pendingAction)
        assertTrue(v2.canPause)
        assertTrue(v2.canResume)
        assertTrue(v2.canSelect)
        assertEquals(2, v2.selectionRev)
        assertTrue(v2.exported)
        val seedingTask = downloads.downloads[4]
        assertEquals("2222333344445555666677778888999900001111", seedingTask.id)
        assertEquals("done", seedingTask.state)
        assertEquals("done", seedingTask.phase)
        assertFalse(seedingTask.isActive)
        assertTrue(seedingTask.seeding)
        assertEquals(256000L, seedingTask.upRate)
        assertEquals(125829120L, seedingTask.uploadedBytes)
        assertTrue(seedingTask.canStopSeeding)
        assertEquals(5, seedingTask.peers)

        val sourcesEnv = decodeStrict("desktop-sources.json", SourcesResponse.serializer())
        assertEquals(1, sourcesEnv.data?.sources?.size)
        assertEquals("fake", sourcesEnv.data?.sources?.first()?.id)
        assertEquals(1, sourcesEnv.data?.rules?.loaded)

        val sourcesEmptyEnv = decodeStrict("desktop-sources-empty.json", SourcesResponse.serializer())
        assertTrue(sourcesEmptyEnv.data?.sources?.isEmpty() == true)

        val pluginDisabledEnv = decodeStrict("desktop-source-plugin.json", SourcePluginResponse.serializer())
        assertEquals("disabled", pluginDisabledEnv.data?.status?.phase)

        val pluginReadyEnv = decodeStrict("desktop-source-plugin-ready.json", SourcePluginResponse.serializer())
        assertEquals("ready", pluginReadyEnv.data?.status?.phase)
        assertEquals("org.example.source", pluginReadyEnv.data?.status?.manifest?.id)
        assertEquals(1, pluginReadyEnv.data?.sources?.size)
        assertTrue(pluginReadyEnv.data?.bundled?.active == true)

        val pluginFailedEnv = decodeStrict("desktop-source-plugin-failed.json", SourcePluginResponse.serializer())
        assertEquals("failed", pluginFailedEnv.data?.status?.phase)
        assertNotNull(pluginFailedEnv.data?.status?.error)

        val pluginErrEnv = decodeStrict("desktop-source-plugin-sources-error.json", SourcePluginResponse.serializer())
        assertNotNull(pluginErrEnv.data?.sourcesError)
    }
}
