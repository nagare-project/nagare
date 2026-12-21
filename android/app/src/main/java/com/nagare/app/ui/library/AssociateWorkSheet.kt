package com.nagare.app.ui.library

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.compose.AsyncImage
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.components.BadgeTone
import com.nagare.app.ui.components.Formatters
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagareOutlinedButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.components.NagareStatusBadge
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.util.Locale
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

private const val MAX_SEARCH_RUNES = 64

private val BRACKET_TAG_REGEX = Regex("""\[[^\[\]]*]|【[^【】]*】""")
private val PAREN_NOISE_REGEX = Regex(
    """\((?:[^)]*(?:1080[pP]|720[pP]|2160[pP]|4[kK]|[bB][dD](?:[rR]ip)?|[wW]eb-?[dD][lL]|[wW]eb[rR]ip|[hH][eE][vV][cC]|[aA][vV][cC]|[xXhH]\.?26[45]|10-?bit|[aA][aA][cC]|[fF][lL][aA][cC]|[cC][hH][sStT]|[gG][bB]|[bB][iI][gG]5|简中|繁中|简繁|双语|字幕|合集)[^)]*)\)""",
)
private val TRAILING_EPISODE_REGEX = Regex(
    """(?i)(?:^|\s)(?:[-–—]\s*\d{1,4}(?:\s*[-~～]\s*\d{1,4})?|S\d{1,2}(?:E\d{1,3})?|E[Pp]?\d{1,4}(?:\s*[-~～]\s*\d{1,4})?|第\s*\d{1,4}(?:\s*[-~～]\s*\d{1,4})?\s*[集话話季期])\s*$""",
)
private val TECHNICAL_TOKEN_REGEX = Regex(
    """(?i)(?<!\p{L})(?:2160p|1080p|720p|480p|4k|bdrip|web-dl|webrip|bluray|blu-ray|hevc|avc|x264|x265|h264|h265|10bit|8bit|aac|flac|opus|chs|cht|baha|mp4|mkv)(?!\p{L})""",
)
private val MULTI_SPACE_REGEX = Regex("""\s+""")

/**
 * Cleans a local cluster folder/file title before pre-filling catalog search:
 * strips bracket fansub tags, episode suffixes, resolution/codec noise, and clamps to 64 code points.
 */
fun cleanClusterSearchQuery(raw: String): String {
    val trimmed = raw.trim()
    if (trimmed.isEmpty()) return ""

    var cleaned = BRACKET_TAG_REGEX.replace(trimmed, " ")
    cleaned = PAREN_NOISE_REGEX.replace(cleaned, " ")
    cleaned = cleaned.replace('_', ' ')
    if (!cleaned.contains(' ') && cleaned.count { it == '.' } >= 2) {
        cleaned = cleaned.replace('.', ' ')
    }
    cleaned = TECHNICAL_TOKEN_REGEX.replace(cleaned, " ")
    cleaned = MULTI_SPACE_REGEX.replace(cleaned, " ").trim()

    // Strip trailing episode/season indicators iteratively (e.g., "Frieren S01 - 01" -> "Frieren").
    var prev: String
    do {
        prev = cleaned
        cleaned = TRAILING_EPISODE_REGEX.replace(cleaned, "")
            .trim()
            .trimEnd('-', '–', '—', '_', '/', '·')
            .trim()
    } while (cleaned != prev && cleaned.isNotEmpty())

    cleaned = MULTI_SPACE_REGEX.replace(cleaned, " ").trim()
    val effective = cleaned.ifBlank { trimmed }
    return limitRunes(effective, MAX_SEARCH_RUNES)
}

private fun limitRunes(text: String, maxRunes: Int): String {
    if (text.codePointCount(0, text.length) <= maxRunes) return text
    val endOffset = text.offsetByCodePoints(0, maxRunes)
    return text.substring(0, endOffset)
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AssociateWorkSheet(
    apiClient: NagareApiClient,
    clusterKey: String,
    clusterTitle: String,
    episodeCount: Int,
    currentAnilistId: Int? = null,
    currentAssociationMode: String? = null,
    onAssociated: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val scope = rememberCoroutineScope()
    val focusManager = LocalFocusManager.current

    val initialQuery = remember(clusterKey, clusterTitle) { cleanClusterSearchQuery(clusterTitle) }
    var query by remember(clusterKey, clusterTitle) { mutableStateOf(initialQuery) }
    var searching by remember { mutableStateOf(false) }
    var searchError by remember { mutableStateOf<String?>(null) }
    var results by remember { mutableStateOf<List<AnimeDetailResponse>>(emptyList()) }
    var hasSearched by remember { mutableStateOf(false) }
    var activeSearchJob by remember { mutableStateOf<Job?>(null) }
    var searchSeq by remember { mutableStateOf(0L) }

    var savingTarget by remember { mutableStateOf<String?>(null) }
    var saveError by remember { mutableStateOf<String?>(null) }

    fun runSearch(rawQuery: String) {
        val q = limitRunes(rawQuery.trim(), MAX_SEARCH_RUNES)
        activeSearchJob?.cancel()
        val seq = ++searchSeq
        if (q.isEmpty()) {
            searching = false
            searchError = null
            results = emptyList()
            hasSearched = false
            return
        }
        activeSearchJob = scope.launch {
            searching = true
            searchError = null
            try {
                val res = apiClient.searchCatalog(q)
                if (searchSeq == seq) {
                    results = res.items
                    hasSearched = true
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                if (searchSeq == seq) {
                    searchError = err.message ?: "搜索失败，请稍后重试"
                    hasSearched = true
                }
            } finally {
                if (searchSeq == seq) {
                    searching = false
                }
            }
        }
    }

    fun applyAssociation(mode: String, anilistId: Int? = null, targetTag: String) {
        if (savingTarget != null) return
        scope.launch {
            savingTarget = targetTag
            saveError = null
            try {
                apiClient.setAssociation(
                    clusterKey = clusterKey,
                    mode = mode,
                    anilistId = anilistId,
                )
                onAssociated()
                onDismiss()
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                saveError = err.message ?: "保存关联失败"
            } finally {
                savingTarget = null
            }
        }
    }

    LaunchedEffect(clusterKey, clusterTitle) {
        if (initialQuery.isNotBlank()) {
            runSearch(initialQuery)
        }
    }

    ModalBottomSheet(
        onDismissRequest = {
            activeSearchJob?.cancel()
            onDismiss()
        },
        sheetState = sheetState,
        containerColor = NagareColor.bgCard,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = { BottomSheetDefaults.DragHandle(color = NagareColor.separator) },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = NagareSpacing.md)
                .padding(bottom = NagareSpacing.md),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            // Header: title + close button
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "认作品",
                    style = NagareTextStyles.h2,
                    color = NagareColor.text,
                )
                NagareCircleIconButton(
                    icon = Icons.Rounded.Close,
                    contentDescription = "关闭",
                    onClick = {
                        activeSearchJob?.cancel()
                        onDismiss()
                    },
                )
            }

            // Local cluster info chip
            Surface(
                modifier = Modifier.fillMaxWidth(),
                shape = RoundedCornerShape(NagareRadius.sm),
                color = NagareColor.bgElevated,
                border = BorderStroke(1.dp, NagareColor.separatorOpaque),
            ) {
                Row(
                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.FolderOpen,
                        contentDescription = null,
                        tint = NagareColor.teal,
                        modifier = Modifier.size(16.dp),
                    )
                    Text(
                        text = "文件夹：$clusterTitle · $episodeCount 集",
                        style = NagareTextStyles.caption,
                        color = NagareColor.textSecondary,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }

            // Search input row + search action
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            ) {
                val inputShape = RoundedCornerShape(NagareRadius.sm)
                Row(
                    modifier = Modifier
                        .weight(1f)
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .clip(inputShape)
                        .background(NagareColor.bgElevated)
                        .border(1.dp, NagareColor.separatorOpaque, inputShape)
                        .padding(start = 12.dp, end = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Search,
                        contentDescription = null,
                        tint = NagareColor.textSecondary,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Box(
                        modifier = Modifier.weight(1f),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (query.isEmpty()) {
                            Text(
                                text = "输入作品名、日文原名或罗马音",
                                style = NagareTextStyles.bodySm,
                                color = NagareColor.textTertiary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        BasicTextField(
                            value = query,
                            onValueChange = { next ->
                                query = limitRunes(next, MAX_SEARCH_RUNES)
                            },
                            singleLine = true,
                            textStyle = NagareTextStyles.body.copy(color = NagareColor.text),
                            cursorBrush = SolidColor(NagareColor.accent),
                            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                            keyboardActions = KeyboardActions(
                                onSearch = {
                                    focusManager.clearFocus()
                                    runSearch(query)
                                },
                            ),
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }
                    if (query.isNotEmpty()) {
                        IconButton(
                            onClick = { query = "" },
                            modifier = Modifier.size(NagareLayout.touchMin),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Close,
                                contentDescription = "清空关键词",
                                tint = NagareColor.textSecondary,
                                modifier = Modifier.size(18.dp),
                            )
                        }
                    }
                }

                NagarePrimaryButton(
                    text = "搜索",
                    enabled = !searching && query.isNotBlank(),
                    onClick = {
                        focusManager.clearFocus()
                        runSearch(query)
                    },
                )
            }

            if (!saveError.isNullOrBlank()) {
                Text(
                    text = saveError.orEmpty(),
                    style = NagareTextStyles.caption,
                    color = NagareColor.error,
                )
            }

            // Candidate results area
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 120.dp, max = 340.dp),
            ) {
                when {
                    searching -> {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = NagareSpacing.lg),
                            horizontalArrangement = Arrangement.Center,
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = NagareColor.accent,
                            )
                            Spacer(Modifier.width(10.dp))
                            Text(
                                text = "正在搜索目录作品…",
                                style = NagareTextStyles.caption,
                                color = NagareColor.textSecondary,
                            )
                        }
                    }

                    searchError != null -> {
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = NagareSpacing.md),
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                        ) {
                            Text(
                                text = searchError.orEmpty(),
                                style = NagareTextStyles.caption,
                                color = NagareColor.error,
                            )
                            NagareGhostButton(
                                text = "重试搜索",
                                onClick = { runSearch(query) },
                            )
                        }
                    }

                    hasSearched && results.isEmpty() -> {
                        Text(
                            text = "没有找到匹配作品。试试去掉季数/字幕组标签，或改用日文原名、罗马音搜索。",
                            style = NagareTextStyles.caption,
                            color = NagareColor.textSecondary,
                            modifier = Modifier.padding(vertical = NagareSpacing.md),
                        )
                    }

                    !hasSearched -> {
                        Text(
                            text = "输入作品关键词并点击搜索，选择与本地文件对应的目录作品。",
                            style = NagareTextStyles.caption,
                            color = NagareColor.textSecondary,
                            modifier = Modifier.padding(vertical = NagareSpacing.md),
                        )
                    }

                    else -> {
                        LazyColumn(
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            itemsIndexed(
                                items = results,
                                key = { _, item -> item.anilistId },
                            ) { index, item ->
                                if (index > 0) {
                                    HorizontalDivider(color = NagareColor.hairline)
                                }
                                CandidateWorkRow(
                                    item = item,
                                    coverUrl = item.cover?.let { apiClient.artUrl(it) },
                                    isCurrent = currentAssociationMode == "manual" &&
                                        currentAnilistId == item.anilistId,
                                    isSaving = savingTarget == "manual:${item.anilistId}",
                                    anySaving = savingTarget != null,
                                    onBind = {
                                        applyAssociation(
                                            mode = "manual",
                                            anilistId = item.anilistId,
                                            targetTag = "manual:${item.anilistId}",
                                        )
                                    },
                                )
                            }
                        }
                    }
                }
            }

            HorizontalDivider(color = NagareColor.separatorOpaque)

            // Fixed bottom secondary action bar
            val hasExistingAssociation = !currentAssociationMode.isNullOrBlank()
            val isNoneSaving = savingTarget == "none"
            val isAutoSaving = savingTarget == "auto"

            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            ) {
                NagareOutlinedButton(
                    text = if (isNoneSaving) "正在标记…" else "标为非目录里的作品",
                    enabled = savingTarget == null && currentAssociationMode != "none",
                    onClick = { applyAssociation(mode = "none", anilistId = null, targetTag = "none") },
                    modifier = Modifier.fillMaxWidth(),
                )
                if (hasExistingAssociation) {
                    NagareGhostButton(
                        text = if (isAutoSaving) "正在解除关联…" else "解除当前关联",
                        enabled = savingTarget == null,
                        onClick = { applyAssociation(mode = "auto", anilistId = null, targetTag = "auto") },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
        }
    }
}

@Composable
private fun CandidateWorkRow(
    item: AnimeDetailResponse,
    coverUrl: String?,
    isCurrent: Boolean,
    isSaving: Boolean,
    anySaving: Boolean,
    onBind: () -> Unit,
) {
    val metaParts = remember(item) {
        buildList {
            val seasonOrYear = Formatters.formatSeasonLabel(item.season, item.year)
            if (seasonOrYear.isNotBlank()) add(seasonOrYear)
            formatAnimeFormat(item.format)?.let { add(it) }
            item.episodes?.takeIf { it > 0 }?.let { add("${it} 集") }
            Formatters.formatScore(item.bangumiScore, item.score)?.let { add("★ $it") }
        }
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 64.dp)
            .padding(vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Box(
            modifier = Modifier
                .width(42.dp)
                .aspectRatio(3f / 4f)
                .clip(RoundedCornerShape(NagareRadius.sm))
                .background(NagareColor.bgElevated),
            contentAlignment = Alignment.Center,
        ) {
            if (!coverUrl.isNullOrBlank()) {
                AsyncImage(
                    model = coverUrl,
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.fillMaxSize(),
                )
            } else {
                Icon(
                    imageVector = Icons.Rounded.Movie,
                    contentDescription = null,
                    tint = NagareColor.textTertiary,
                    modifier = Modifier.size(18.dp),
                )
            }
        }

        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = item.title,
                style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                color = NagareColor.text,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (!item.titleNative.isNullOrBlank() && item.titleNative != item.title) {
                Text(
                    text = item.titleNative,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (metaParts.isNotEmpty()) {
                Text(
                    text = metaParts.joinToString(" · "),
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        if (isCurrent) {
            NagareStatusBadge(text = "当前关联", tone = BadgeTone.SUCCESS)
        } else {
            val enabled = !anySaving
            Button(
                onClick = onBind,
                enabled = enabled,
                shape = RoundedCornerShape(NagareRadius.full),
                colors = ButtonDefaults.buttonColors(
                    containerColor = NagareColor.accentFill,
                    contentColor = NagareColor.text,
                    disabledContainerColor = NagareColor.accentFill,
                    disabledContentColor = NagareColor.text,
                ),
                contentPadding = PaddingValues(horizontal = 14.dp, vertical = 8.dp),
                modifier = Modifier
                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                    .alpha(if (enabled || isSaving) 1f else 0.35f),
            ) {
                if (isSaving) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(16.dp),
                        strokeWidth = 2.dp,
                        color = NagareColor.text,
                    )
                } else {
                    Text(
                        text = "绑定",
                        style = NagareTextStyles.label,
                        maxLines = 1,
                    )
                }
            }
        }
    }
}

private fun formatAnimeFormat(raw: String?): String? = when (raw?.uppercase(Locale.US)) {
    "TV" -> "TV"
    "TV_SHORT" -> "泡面番"
    "MOVIE" -> "剧场版"
    "OVA" -> "OVA"
    "ONA" -> "ONA"
    "SPECIAL" -> "特别篇"
    "MUSIC" -> "音乐"
    else -> raw?.takeIf { it.isNotBlank() }
}
