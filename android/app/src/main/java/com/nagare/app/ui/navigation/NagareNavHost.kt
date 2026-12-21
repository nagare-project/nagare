package com.nagare.app.ui.navigation

import android.net.Uri
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.CalendarMonth
import androidx.compose.material.icons.rounded.Explore
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material.icons.rounded.VideoLibrary
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.NavigationBarItemDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.unit.dp
import androidx.navigation.NavDestination.Companion.hierarchy
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import androidx.navigation.navArgument
import com.nagare.app.data.NagareApiClient
import com.nagare.app.player.PlayerScreen
import com.nagare.app.ui.detail.DetailScreen
import com.nagare.app.ui.discover.DiscoverScreen
import com.nagare.app.ui.library.LibraryScreen
import com.nagare.app.ui.profile.ProfileScreen
import com.nagare.app.ui.schedule.ScheduleScreen
import com.nagare.app.ui.search.SearchScreen
import com.nagare.app.ui.settings.SettingsScreen
import com.nagare.app.ui.sources.SourcesExtensionsScreen
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareTextStyles
import com.nagare.app.ui.torrents.TorrentsScreen

enum class NagareTab(
    val route: String,
    val label: String,
    val icon: ImageVector,
) {
    DISCOVER("discover", "发现", Icons.Rounded.Explore),
    LIBRARY("library", "媒体库", Icons.Rounded.VideoLibrary),
    EXPLORE("explore", "探索", Icons.Rounded.CalendarMonth),
    PROFILE("profile", "我的", Icons.Rounded.Person),
}

object NagareRoutes {
    const val EXPLORE = "explore?mode={mode}&season={season}&year={year}&hue={hue}&genre={genre}"
    const val SEARCH = "search?q={q}&mode={mode}"
    const val TORRENTS = "torrents"
    const val SETTINGS = "settings"
    const val SOURCES = "sources"
    const val DETAIL = "detail/{anilistId}?clusterKey={clusterKey}"
    const val PLAYER = "player/{fileId}?title={title}&episode={episode}&startPosSec={startPosSec}"

    fun explore(
        mode: String = "",
        season: String = "",
        year: Int = 0,
        hue: String = "",
        genre: String = "",
    ): String = buildString {
        append("explore?mode=").append(Uri.encode(mode))
        append("&season=").append(Uri.encode(season))
        append("&year=").append(year)
        append("&hue=").append(Uri.encode(hue))
        append("&genre=").append(Uri.encode(genre))
    }

    fun search(q: String = "", mode: String = "catalog"): String {
        val encodedQuery = Uri.encode(q)
        val encodedMode = Uri.encode(mode)
        return "search?q=$encodedQuery&mode=$encodedMode"
    }

    fun torrents(): String = TORRENTS

    fun settings(): String = SETTINGS

    fun sources(): String = SOURCES

    fun detail(anilistId: Int, clusterKey: String = ""): String {
        val encodedCluster = Uri.encode(clusterKey)
        return "detail/$anilistId?clusterKey=$encodedCluster"
    }

    fun player(
        fileId: String,
        title: String = "",
        episode: Int = 0,
        startPosSec: Double = 0.0,
    ): String {
        val encodedId = Uri.encode(fileId)
        val encodedTitle = Uri.encode(title)
        return "player/$encodedId?title=$encodedTitle&episode=$episode&startPosSec=$startPosSec"
    }
}

@Composable
fun NagareNavHost(
    apiClient: NagareApiClient,
    modifier: Modifier = Modifier,
) {
    val navController = rememberNavController()
    val navBackStackEntry by navController.currentBackStackEntryAsState()
    val currentDestination = navBackStackEntry?.destination
    val isTopLevelTab = NagareTab.entries.any { tab ->
        currentDestination?.hierarchy?.any { it.route?.substringBefore("?") == tab.route } == true
    }

    val navigateToTab: (NagareTab) -> Unit = { tab ->
        navController.navigate(tab.route) {
            popUpTo(navController.graph.findStartDestination().id) {
                saveState = true
            }
            launchSingleTop = true
            restoreState = true
        }
    }

    val openExplore: (String, String, Int, String, String) -> Unit = { mode, season, year, hue, genre ->
        navController.navigate(NagareRoutes.explore(mode, season, year, hue, genre)) {
            popUpTo(navController.graph.findStartDestination().id) {
                saveState = true
            }
            launchSingleTop = true
        }
    }

    val openSearch: (String, String) -> Unit = { query, mode ->
        navController.navigate(NagareRoutes.search(query, mode))
    }

    val openTorrents: () -> Unit = {
        navController.navigate(NagareRoutes.torrents())
    }

    val openSettings: () -> Unit = {
        navController.navigate(NagareRoutes.settings())
    }

    val openSources: () -> Unit = {
        navController.navigate(NagareRoutes.sources())
    }

    val openDetail: (Int, String) -> Unit = { anilistId, clusterKey ->
        navController.navigate(NagareRoutes.detail(anilistId, clusterKey))
    }

    val openPlayer: (String, String, Int, Double) -> Unit = { fileId, title, ep, posSec ->
        navController.navigate(NagareRoutes.player(fileId, title, ep, posSec))
    }

    Scaffold(
        modifier = modifier.fillMaxSize(),
        containerColor = NagareColor.bg,
        bottomBar = {
            if (isTopLevelTab) {
                androidx.compose.foundation.layout.Column {
                    HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)
                    NavigationBar(
                        containerColor = NagareColor.glassNav,
                        tonalElevation = 0.dp,
                    ) {
                        NagareTab.entries.forEach { tab ->
                            val selected = currentDestination?.hierarchy?.any {
                                it.route?.substringBefore("?") == tab.route
                            } == true
                            NavigationBarItem(
                                selected = selected,
                                onClick = { navigateToTab(tab) },
                                icon = {
                                    Icon(
                                        imageVector = tab.icon,
                                        contentDescription = tab.label,
                                    )
                                },
                                label = {
                                    Text(
                                        text = tab.label,
                                        style = NagareTextStyles.micro,
                                    )
                                },
                                colors = NavigationBarItemDefaults.colors(
                                    selectedIconColor = NagareColor.accent,
                                    selectedTextColor = NagareColor.accent,
                                    unselectedIconColor = NagareColor.textSecondary,
                                    unselectedTextColor = NagareColor.textSecondary,
                                    indicatorColor = Color.Transparent,
                                ),
                            )
                        }
                    }
                }
            }
        },
    ) { innerPadding ->
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(bottom = if (isTopLevelTab) innerPadding.calculateBottomPadding() else 0.dp),
        ) {
            NavHost(
                navController = navController,
                startDestination = NagareTab.DISCOVER.route,
            ) {
                composable(NagareTab.DISCOVER.route) {
                    DiscoverScreen(
                        apiClient = apiClient,
                        onOpenDetail = { anilistId -> openDetail(anilistId, "") },
                        onOpenSchedule = { navigateToTab(NagareTab.EXPLORE) },
                        onOpenLibrary = { navigateToTab(NagareTab.LIBRARY) },
                        onOpenProfile = { navigateToTab(NagareTab.PROFILE) },
                        onOpenSearch = { q, mode -> openSearch(q, mode) },
                        onOpenTorrents = openTorrents,
                        onOpenExplore = { mode, season, year, hue, genre ->
                            openExplore(mode, season, year, hue, genre)
                        },
                    )
                }

                composable(NagareTab.LIBRARY.route) {
                    LibraryScreen(
                        apiClient = apiClient,
                        onOpenDetail = { anilistId, clusterKey -> openDetail(anilistId, clusterKey) },
                        onPlayFile = { fileId, title, ep, posSec -> openPlayer(fileId, title, ep, posSec) },
                    )
                }

                composable(
                    route = NagareRoutes.EXPLORE,
                    arguments = listOf(
                        navArgument("mode") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                        navArgument("season") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                        navArgument("year") {
                            type = NavType.IntType
                            defaultValue = 0
                        },
                        navArgument("hue") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                        navArgument("genre") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                    ),
                ) { backStackEntry ->
                    val mode = backStackEntry.arguments?.getString("mode").orEmpty()
                    val season = backStackEntry.arguments?.getString("season").orEmpty()
                    val year = backStackEntry.arguments?.getInt("year") ?: 0
                    val hue = backStackEntry.arguments?.getString("hue").orEmpty()
                    val genre = backStackEntry.arguments?.getString("genre").orEmpty()
                    ScheduleScreen(
                        apiClient = apiClient,
                        onOpenDetail = { anilistId -> openDetail(anilistId, "") },
                        initialMode = mode,
                        initialSeason = season,
                        initialYear = year,
                        initialHue = hue,
                        initialGenre = genre,
                        onOpenSearch = { q, searchMode -> openSearch(q, searchMode) },
                    )
                }

                composable(NagareTab.PROFILE.route) {
                    ProfileScreen(
                        apiClient = apiClient,
                        onOpenDetail = { anilistId -> openDetail(anilistId, "") },
                        onOpenLibrary = { navigateToTab(NagareTab.LIBRARY) },
                        onOpenTorrents = openTorrents,
                        onOpenSources = openSources,
                        onOpenSettings = openSettings,
                    )
                }

                composable(
                    route = NagareRoutes.SEARCH,
                    arguments = listOf(
                        navArgument("q") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                        navArgument("mode") {
                            type = NavType.StringType
                            defaultValue = "catalog"
                        },
                    ),
                ) { backStackEntry ->
                    val query = backStackEntry.arguments?.getString("q").orEmpty()
                    val mode = backStackEntry.arguments?.getString("mode").orEmpty().ifBlank { "catalog" }
                    SearchScreen(
                        apiClient = apiClient,
                        initialQuery = query,
                        initialMode = mode,
                        onBack = { navController.popBackStack() },
                        onOpenDetail = { anilistId -> openDetail(anilistId, "") },
                        onOpenTorrents = openTorrents,
                        onOpenSources = openSources,
                        onPlayFile = { fileId, title, ep, posSec -> openPlayer(fileId, title, ep, posSec) },
                    )
                }

                composable(NagareRoutes.TORRENTS) {
                    TorrentsScreen(
                        apiClient = apiClient,
                        onBack = { navController.popBackStack() },
                        onPlayFile = { fileId, title, ep, posSec -> openPlayer(fileId, title, ep, posSec) },
                        onOpenSearchMagnet = { openSearch("", "magnet") },
                        onOpenDetail = { anilistId, clusterKey -> openDetail(anilistId, clusterKey) },
                    )
                }

                composable(NagareRoutes.SETTINGS) {
                    SettingsScreen(
                        apiClient = apiClient,
                        onBack = { navController.popBackStack() },
                        onOpenSources = openSources,
                        onOpenTorrents = openTorrents,
                    )
                }

                composable(NagareRoutes.SOURCES) {
                    SourcesExtensionsScreen(
                        apiClient = apiClient,
                        onBack = { navController.popBackStack() },
                    )
                }

                composable(
                    route = NagareRoutes.DETAIL,
                    arguments = listOf(
                        navArgument("anilistId") { type = NavType.IntType },
                        navArgument("clusterKey") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                    ),
                ) { backStackEntry ->
                    val anilistId = backStackEntry.arguments?.getInt("anilistId") ?: 0
                    val clusterKey = backStackEntry.arguments?.getString("clusterKey").orEmpty()
                    DetailScreen(
                        apiClient = apiClient,
                        anilistId = anilistId,
                        clusterKey = clusterKey,
                        onBack = { navController.popBackStack() },
                        onOpenDetail = { nextId -> openDetail(nextId, "") },
                        onPlayEpisode = { fileId, title, ep, posSec ->
                            openPlayer(fileId, title, ep, posSec)
                        },
                        onOpenSources = openSources,
                        onOpenTorrents = openTorrents,
                    )
                }

                composable(
                    route = NagareRoutes.PLAYER,
                    arguments = listOf(
                        navArgument("fileId") { type = NavType.StringType },
                        navArgument("title") {
                            type = NavType.StringType
                            defaultValue = ""
                        },
                        navArgument("episode") {
                            type = NavType.IntType
                            defaultValue = 0
                        },
                        navArgument("startPosSec") {
                            type = NavType.StringType
                            defaultValue = "0.0"
                        },
                    ),
                ) { backStackEntry ->
                    val fileId = backStackEntry.arguments?.getString("fileId").orEmpty()
                    val title = backStackEntry.arguments?.getString("title").orEmpty()
                    val episode = backStackEntry.arguments?.getInt("episode") ?: 0
                    val startPosSec = backStackEntry.arguments?.getString("startPosSec")?.toDoubleOrNull() ?: 0.0
                    PlayerScreen(
                        apiClient = apiClient,
                        initialFileId = fileId,
                        initialTitle = title,
                        initialEpisode = episode.takeIf { it > 0 },
                        initialStartPosSec = startPosSec,
                        onExit = { navController.popBackStack() },
                    )
                }
            }
        }
    }
}
