package com.nagare.app.ui.detail

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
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
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.Remove
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.compose.AsyncImage
import com.nagare.app.ui.components.NagareCircleIconButton
import com.nagare.app.ui.components.NagareDangerButton
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val WATCHLIST_STATUS_OPTIONS: List<Pair<String, String>> = listOf(
    WATCHLIST_WATCHING to "在看",
    WATCHLIST_PLAN_TO_WATCH to "想看",
    WATCHLIST_COMPLETED to "看过",
    WATCHLIST_DROPPED to "搁置",
)

private const val MAX_FALLBACK_EPISODE = 5000

/**
 * 11 追番编辑底部面板（可复用 public Composable，供 DetailScreen 与 ProfileScreen 共用）。
 *
 * 状态码严格对齐 Go 后端 `internal/api/lists.go` 与 `internal/animego/lists.go`:
 * `watching` / `plan_to_watch` / `completed` / `dropped`。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun WatchlistEditorSheet(
    title: String,
    coverUrl: String?,
    totalEpisodes: Int?,
    initialStatus: String?,
    initialEpisode: Int,
    initialScore: Int?,
    isInList: Boolean,
    saving: Boolean,
    onSave: (status: String, currentEpisode: Int, score: Int?) -> Unit,
    onRemove: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val maxEp = totalEpisodes?.takeIf { it > 0 } ?: MAX_FALLBACK_EPISODE

    var status by remember(initialStatus, isInList) {
        mutableStateOf(
            DetailViewModel.normalizeWatchlistStatus(initialStatus)
                ?: WATCHLIST_PLAN_TO_WATCH,
        )
    }
    var currentEpisode by remember(initialEpisode, maxEp) {
        mutableIntStateOf(initialEpisode.coerceIn(0, maxEp))
    }
    var score by remember(initialScore) {
        mutableStateOf(initialScore?.takeIf { it in 1..10 })
    }

    ModalBottomSheet(
        onDismissRequest = { if (!saving) onDismiss() },
        sheetState = sheetState,
        containerColor = NagareColor.bgElevated,
        shape = RoundedCornerShape(topStart = NagareRadius.xl, topEnd = NagareRadius.xl),
        dragHandle = {
            BottomSheetDefaults.DragHandle(color = NagareColor.separator)
        },
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding(),
        ) {
            // Header: 3:4 small cover + title + total episodes + close button
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.xs),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Box(
                    modifier = Modifier
                        .width(48.dp)
                        .aspectRatio(3f / 4f)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .background(NagareColor.bgCard)
                        .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.sm)),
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
                            modifier = Modifier.size(20.dp),
                        )
                    }
                }

                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        text = title,
                        style = NagareTextStyles.h3,
                        color = NagareColor.text,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = if (totalEpisodes != null && totalEpisodes > 0) {
                            "共 $totalEpisodes 集"
                        } else {
                            "连载中 / 总集数未知"
                        },
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                    )
                }

                NagareCircleIconButton(
                    icon = Icons.Rounded.Close,
                    contentDescription = "关闭追番编辑",
                    onClick = { if (!saving) onDismiss() },
                )
            }

            HorizontalDivider(
                color = NagareColor.hairline,
                modifier = Modifier.padding(top = 12.dp),
            )

            // Scrollable form body
            Column(
                modifier = Modifier
                    .weight(1f, fill = false)
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(NagareSpacing.lg),
            ) {
                // 1. 4-state status pills (height >= 44dp)
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Text(
                        text = "观看状态",
                        style = NagareTextStyles.label,
                        color = NagareColor.text,
                    )
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        WATCHLIST_STATUS_OPTIONS.forEach { (code, label) ->
                            val selected = status == code
                            Box(
                                modifier = Modifier
                                    .weight(1f)
                                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(if (selected) NagareColor.accentDim else NagareColor.bgFill)
                                    .border(
                                        width = 1.dp,
                                        color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                                        shape = RoundedCornerShape(NagareRadius.full),
                                    )
                                    .clickable(enabled = !saving, role = Role.Button) {
                                        status = code
                                        if (code == WATCHLIST_COMPLETED && totalEpisodes != null && totalEpisodes > 0) {
                                            currentEpisode = totalEpisodes
                                        }
                                    },
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = label,
                                    style = NagareTextStyles.label.copy(
                                        fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                                    ),
                                    color = if (selected) NagareColor.accentOnElevated else NagareColor.textSecondary,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }

                // 2. Progress touch stepper
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = "观看进度",
                            style = NagareTextStyles.label,
                            color = NagareColor.text,
                        )
                        if (totalEpisodes != null && totalEpisodes > 0) {
                            Box(
                                modifier = Modifier
                                    .defaultMinSize(minHeight = 34.dp)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .background(NagareColor.bgFill)
                                    .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.full))
                                    .clickable(enabled = !saving, role = Role.Button) {
                                        status = WATCHLIST_COMPLETED
                                        currentEpisode = totalEpisodes
                                    }
                                    .padding(horizontal = 12.dp, vertical = 6.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = "标为看完",
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.accentOnElevated,
                                )
                            }
                        }
                    }

                    Surface(
                        shape = RoundedCornerShape(NagareRadius.md),
                        color = NagareColor.bgCard,
                        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
                    ) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(6.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            val canDecrement = !saving && currentEpisode > 0
                            Box(
                                modifier = Modifier
                                    .size(NagareLayout.touchMin)
                                    .clip(RoundedCornerShape(NagareRadius.sm))
                                    .background(NagareColor.bgFill)
                                    .alpha(if (canDecrement) 1f else 0.35f)
                                    .clickable(enabled = canDecrement, role = Role.Button) {
                                        currentEpisode = (currentEpisode - 1).coerceAtLeast(0)
                                    }
                                    .semantics { contentDescription = "减少一集" },
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Remove,
                                    contentDescription = null,
                                    tint = NagareColor.text,
                                    modifier = Modifier.size(20.dp),
                                )
                            }

                            Text(
                                text = if (totalEpisodes != null && totalEpisodes > 0) {
                                    "第 $currentEpisode / $totalEpisodes 集"
                                } else {
                                    "第 $currentEpisode 集"
                                },
                                style = NagareTextStyles.monoLabel.copy(fontWeight = FontWeight.SemiBold),
                                color = NagareColor.text,
                            )

                            val canIncrement = !saving && currentEpisode < maxEp
                            Box(
                                modifier = Modifier
                                    .size(NagareLayout.touchMin)
                                    .clip(RoundedCornerShape(NagareRadius.sm))
                                    .background(NagareColor.bgFill)
                                    .alpha(if (canIncrement) 1f else 0.35f)
                                    .clickable(enabled = canIncrement, role = Role.Button) {
                                        currentEpisode = (currentEpisode + 1).coerceAtMost(maxEp)
                                    }
                                    .semantics { contentDescription = "增加一集" },
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Add,
                                    contentDescription = null,
                                    tint = NagareColor.text,
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                    }
                }

                // 3. My score 2x5 grid (1..10) + clear score
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = score?.let { "我的评分 · $it 分" } ?: "我的评分",
                            style = NagareTextStyles.label,
                            color = NagareColor.text,
                        )
                        if (score != null) {
                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(NagareRadius.sm))
                                    .clickable(enabled = !saving, role = Role.Button) { score = null }
                                    .padding(horizontal = 8.dp, vertical = 4.dp),
                            ) {
                                Text(
                                    text = "清除评分",
                                    style = NagareTextStyles.caption,
                                    color = NagareColor.accentOnElevated,
                                )
                            }
                        }
                    }

                    val scoreRows = listOf(1..5, 6..10)
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        scoreRows.forEach { range ->
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                            ) {
                                range.forEach { value ->
                                    val selected = score == value
                                    Box(
                                        modifier = Modifier
                                            .weight(1f)
                                            .defaultMinSize(minHeight = NagareLayout.touchMin)
                                            .clip(RoundedCornerShape(NagareRadius.sm))
                                            .background(if (selected) NagareColor.accentDim else NagareColor.bgCard)
                                            .border(
                                                width = 1.dp,
                                                color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                                                shape = RoundedCornerShape(NagareRadius.sm),
                                            )
                                            .clickable(enabled = !saving, role = Role.Button) {
                                                score = if (selected) null else value
                                            },
                                        contentAlignment = Alignment.Center,
                                    ) {
                                        Text(
                                            text = value.toString(),
                                            style = NagareTextStyles.monoLabel.copy(
                                                fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium,
                                            ),
                                            color = if (selected) NagareColor.accentOnElevated else NagareColor.text,
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // Fixed bottom bar
            HorizontalDivider(color = NagareColor.hairline)
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (isInList) {
                    NagareDangerButton(
                        text = "移出清单",
                        enabled = !saving,
                        onClick = onRemove,
                        modifier = Modifier.weight(1f),
                    )
                }

                Button(
                    onClick = { onSave(status, currentEpisode, score) },
                    enabled = !saving,
                    modifier = Modifier
                        .weight(if (isInList) 2f else 1f)
                        .defaultMinSize(minHeight = NagareLayout.touchMin)
                        .alpha(if (!saving) 1f else 0.65f),
                    shape = RoundedCornerShape(NagareRadius.sm),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = NagareColor.accentFill,
                        contentColor = NagareColor.text,
                        disabledContainerColor = NagareColor.accentFill,
                        disabledContentColor = NagareColor.text,
                    ),
                    contentPadding = PaddingValues(horizontal = 20.dp, vertical = 10.dp),
                ) {
                    if (saving) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(16.dp),
                            strokeWidth = 2.dp,
                            color = NagareColor.text,
                        )
                        Spacer(Modifier.width(8.dp))
                    }
                    Text(
                        text = if (saving) "保存中…" else "保存更改",
                        style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
