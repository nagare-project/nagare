package com.nagare.app.ui.schedule

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.nagare.app.data.AnimeDetailResponse
import com.nagare.app.ui.components.HueTone
import com.nagare.app.ui.components.NagareGhostButton
import com.nagare.app.ui.components.NagarePrimaryButton
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import java.time.ZoneId

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun SeasonalFilterSheet(
    initialFilter: SeasonalFilterState,
    allItems: List<AnimeDetailResponse>,
    hueOptions: List<HueFacetOption>,
    onApply: (SeasonalFilterState) -> Unit,
    onDismiss: () -> Unit,
    zoneId: ZoneId = ZoneId.systemDefault(),
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var draft by remember(initialFilter) { mutableStateOf(initialFilter) }
    val previewCount = remember(allItems, draft, zoneId) {
        ScheduleViewModel.applySeasonalFilters(allItems, draft, zoneId).size
    }
    val hueCountMap = remember(hueOptions) {
        hueOptions.associate { it.family to it.count }
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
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
            // Header
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "筛选与排序",
                    style = NagareTextStyles.h2,
                    color = NagareColor.text,
                )
                Box(
                    modifier = Modifier
                        .defaultMinSize(minWidth = NagareLayout.touchMin, minHeight = NagareLayout.touchMin)
                        .clip(RoundedCornerShape(NagareRadius.sm))
                        .clickable(
                            enabled = draft != SeasonalFilterState(),
                            role = Role.Button,
                            onClick = { draft = SeasonalFilterState() },
                        )
                        .padding(horizontal = 10.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "重置",
                        style = NagareTextStyles.label,
                        color = if (draft != SeasonalFilterState()) {
                            NagareColor.accentOnElevated
                        } else {
                            NagareColor.textSecondary
                        },
                    )
                }
            }

            HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)

            // Scrollable sections
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .weight(1f, fill = false)
                    .heightIn(max = 520.dp)
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = NagareSpacing.md, vertical = NagareSpacing.md),
                verticalArrangement = Arrangement.spacedBy(18.dp),
            ) {
                // 1. Seasonal keyword filter
                SheetSection(title = "季内搜索") {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .defaultMinSize(minHeight = NagareLayout.touchMin)
                            .clip(RoundedCornerShape(NagareRadius.sm))
                            .background(NagareColor.bgCard)
                            .border(1.dp, NagareColor.separatorOpaque, RoundedCornerShape(NagareRadius.sm))
                            .padding(horizontal = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Search,
                            contentDescription = null,
                            tint = NagareColor.textSecondary,
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(Modifier.width(8.dp))
                        Box(modifier = Modifier.weight(1f)) {
                            if (draft.query.isEmpty()) {
                                Text(
                                    text = "匹配中文 / 日文 / 罗马音 / 英文名",
                                    style = NagareTextStyles.bodySm,
                                    color = NagareColor.textSecondary,
                                )
                            }
                            BasicTextField(
                                value = draft.query,
                                onValueChange = { draft = draft.copy(query = it) },
                                singleLine = true,
                                textStyle = NagareTextStyles.body.copy(color = NagareColor.text),
                                cursorBrush = SolidColor(NagareColor.accentOnElevated),
                                modifier = Modifier.fillMaxWidth(),
                            )
                        }
                        if (draft.query.isNotEmpty()) {
                            Box(
                                modifier = Modifier
                                    .size(NagareLayout.touchMin)
                                    .clip(CircleShape)
                                    .clickable { draft = draft.copy(query = "") },
                                contentAlignment = Alignment.Center,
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
                }

                // 2. Sort mode
                SheetSection(title = "排序方式") {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        SeasonalSortKey.entries.forEach { key ->
                            val selected = draft.sort == key
                            FilterPill(
                                label = key.label,
                                selected = selected,
                                onClick = { draft = draft.copy(sort = key) },
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }
                }

                // 3. Hue 7-family dots
                SheetSection(title = "封面色调") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        HueFamily.entries.forEach { family ->
                            val selected = draft.hue == family
                            val dotColor = remember(family) {
                                HueTone.oklchToColor(l = 0.72, c = 0.13, hDeg = family.representativeHue)
                            }
                            val count = hueCountMap[family] ?: 0
                            Surface(
                                modifier = Modifier
                                    .defaultMinSize(minHeight = NagareLayout.touchMin)
                                    .clip(RoundedCornerShape(NagareRadius.full))
                                    .clickable {
                                        draft = draft.copy(hue = if (selected) null else family)
                                    },
                                shape = RoundedCornerShape(NagareRadius.full),
                                color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
                                border = BorderStroke(
                                    width = 1.dp,
                                    color = if (selected) NagareColor.accent else NagareColor.separatorOpaque,
                                ),
                            ) {
                                Row(
                                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    Box(
                                        modifier = Modifier
                                            .size(12.dp)
                                            .clip(CircleShape)
                                            .background(dotColor),
                                    )
                                    Text(
                                        text = if (count > 0) "${family.label} $count" else family.label,
                                        style = NagareTextStyles.caption.copy(
                                            fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal,
                                        ),
                                        color = if (selected) NagareColor.text else NagareColor.textSecondary,
                                    )
                                }
                            }
                        }
                    }
                }

                // 4. Format
                SheetSection(title = "形式") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        FilterPill(
                            label = "全部",
                            selected = draft.format == null,
                            onClick = { draft = draft.copy(format = null) },
                        )
                        SeasonalCatalogConstants.FORMATS.forEach { (code, label) ->
                            val selected = draft.format == code
                            FilterPill(
                                label = label,
                                selected = selected,
                                onClick = {
                                    draft = draft.copy(format = if (selected) null else code)
                                },
                            )
                        }
                    }
                }

                // 5. Status
                SheetSection(title = "放送状态") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        FilterPill(
                            label = "全部",
                            selected = draft.status == null,
                            onClick = { draft = draft.copy(status = null) },
                        )
                        SeasonalCatalogConstants.STATUSES.forEach { (code, label) ->
                            val selected = draft.status == code
                            FilterPill(
                                label = label,
                                selected = selected,
                                onClick = {
                                    draft = draft.copy(status = if (selected) null else code)
                                },
                            )
                        }
                    }
                }

                // 6. Source
                SheetSection(title = "原作来源") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        FilterPill(
                            label = "全部",
                            selected = draft.source == null,
                            onClick = { draft = draft.copy(source = null) },
                        )
                        SeasonalCatalogConstants.SOURCES.forEach { (code, label) ->
                            val selected = draft.source == code
                            FilterPill(
                                label = label,
                                selected = selected,
                                onClick = {
                                    draft = draft.copy(source = if (selected) null else code)
                                },
                            )
                        }
                    }
                }

                // 7. Weekday (nextAiring local weekday)
                SheetSection(title = "星期") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        FilterPill(
                            label = "全部",
                            selected = draft.weekday == null,
                            onClick = { draft = draft.copy(weekday = null) },
                        )
                        SeasonalCatalogConstants.WEEKDAYS.forEach { (dow, label) ->
                            val selected = draft.weekday == dow
                            FilterPill(
                                label = label,
                                selected = selected,
                                onClick = {
                                    draft = draft.copy(weekday = if (selected) null else dow)
                                },
                            )
                        }
                    }
                }

                // 8. Genres (multi-select tag cloud)
                SheetSection(
                    title = if (draft.genres.isEmpty()) "类型" else "类型（已选 ${draft.genres.size}）",
                ) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        SeasonalCatalogConstants.GENRES.forEach { (label, _) ->
                            val selected = label in draft.genres
                            FilterPill(
                                label = label,
                                selected = selected,
                                onClick = {
                                    val next = if (selected) draft.genres - label else draft.genres + label
                                    draft = draft.copy(genres = next)
                                },
                            )
                        }
                    }
                }
            }

            HorizontalDivider(color = NagareColor.hairline, thickness = 1.dp)

            // Pinned bottom bar
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = NagareSpacing.md, vertical = 12.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                NagareGhostButton(
                    text = "清空条件",
                    onElevated = true,
                    enabled = draft.hasActiveFilters,
                    onClick = { draft = SeasonalFilterState() },
                    modifier = Modifier.weight(1f),
                )
                NagarePrimaryButton(
                    text = "查看 $previewCount 部作品",
                    onClick = { onApply(draft) },
                    modifier = Modifier.weight(1.4f),
                )
            }
        }
    }
}

@Composable
private fun SheetSection(
    title: String,
    content: @Composable () -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Text(
            text = title,
            style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
            color = NagareColor.text,
        )
        content()
    }
}

@Composable
private fun FilterPill(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Surface(
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(RoundedCornerShape(NagareRadius.full))
            .clickable(role = Role.Button, onClick = onClick),
        shape = RoundedCornerShape(NagareRadius.full),
        color = if (selected) NagareColor.accentFill else NagareColor.bgCard,
        border = BorderStroke(
            width = 1.dp,
            color = if (selected) NagareColor.accent else Color.Transparent,
        ),
    ) {
        Box(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = label,
                style = NagareTextStyles.caption.copy(
                    fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal,
                ),
                color = if (selected) NagareColor.text else NagareColor.textSecondary,
                maxLines = 1,
            )
        }
    }
}
