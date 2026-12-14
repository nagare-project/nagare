package com.nagare.app.ui.components

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Movie
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material3.Icon
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import coil.compose.AsyncImage
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

private val ProgressTrackColor = Color.White.copy(alpha = 0.12f)

/**
 * Standard 3:4 poster card for anime grids and horizontal shelves (DESIGN.md).
 */
@Composable
fun NagarePosterCard(
    title: String,
    coverUrl: String?,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    subtitle: String? = null,
    scoreText: String? = null,
    badgeText: String? = null,
    badgeTone: BadgeTone = BadgeTone.TEAL,
    rank: Int? = null,
    progressFraction: Float? = null,
    accentColor: Color? = null,
    coverBackground: Color = NagareColor.bgElevated,
) {
    val cardShape = RoundedCornerShape(NagareRadius.md)
    Surface(
        modifier = modifier
            .clip(cardShape)
            .clickable(onClick = onClick)
            .semantics {
                contentDescription = listOfNotNull(title, subtitle, scoreText?.let { "评分 $it" })
                    .joinToString("，")
            },
        shape = cardShape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(3f / 4f)
                    .background(coverBackground),
            ) {
                if (!coverUrl.isNullOrBlank()) {
                    AsyncImage(
                        model = coverUrl,
                        contentDescription = null,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize(),
                    )
                } else {
                    Box(
                        modifier = Modifier.fillMaxSize(),
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Movie,
                            contentDescription = null,
                            tint = NagareColor.textTertiary,
                            modifier = Modifier.size(28.dp),
                        )
                    }
                }

                // Optional top-left rank badge
                if (rank != null && rank > 0) {
                    Box(
                        modifier = Modifier
                            .align(Alignment.TopStart)
                            .padding(6.dp)
                            .clip(RoundedCornerShape(NagareRadius.full))
                            .background(NagareColor.badgeScrim)
                            .padding(horizontal = 8.dp, vertical = 3.dp),
                    ) {
                        Text(
                            text = "#$rank",
                            style = NagareTextStyles.monoCaption.copy(fontWeight = FontWeight.Bold),
                            color = accentColor ?: NagareColor.text,
                        )
                    }
                }

                // Optional top-right status / score badge on scrim
                if (!badgeText.isNullOrBlank()) {
                    NagareStatusBadge(
                        text = badgeText,
                        tone = badgeTone,
                        onCover = true,
                        modifier = Modifier
                            .align(Alignment.TopEnd)
                            .padding(6.dp),
                    )
                } else if (!scoreText.isNullOrBlank()) {
                    Box(
                        modifier = Modifier
                            .align(Alignment.TopEnd)
                            .padding(6.dp)
                            .clip(RoundedCornerShape(NagareRadius.full))
                            .background(NagareColor.badgeScrim)
                            .padding(horizontal = 7.dp, vertical = 3.dp),
                    ) {
                        Text(
                            text = scoreText,
                            style = NagareTextStyles.monoCaption,
                            color = accentColor ?: NagareColor.text,
                        )
                    }
                }

                // Optional bottom progress track or per-work hue hairline
                if (progressFraction != null && progressFraction > 0f) {
                    Box(
                        modifier = Modifier
                            .align(Alignment.BottomStart)
                            .fillMaxWidth()
                            .height(3.dp)
                            .background(ProgressTrackColor),
                    ) {
                        Box(
                            modifier = Modifier
                                .fillMaxHeight()
                                .fillMaxWidth(progressFraction.coerceIn(0f, 1f))
                                .background(NagareColor.accent),
                        )
                    }
                } else if (accentColor != null) {
                    Box(
                        modifier = Modifier
                            .align(Alignment.BottomStart)
                            .fillMaxWidth()
                            .height(2.dp)
                            .background(accentColor.copy(alpha = 0.75f)),
                    )
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 10.dp, vertical = 9.dp),
            ) {
                Text(
                    text = title,
                    style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.text,
                    maxLines = 2,
                    minLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                if (!subtitle.isNullOrBlank()) {
                    Spacer(Modifier.height(3.dp))
                    Text(
                        text = subtitle,
                        style = NagareTextStyles.monoCaption,
                        color = NagareColor.textSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/**
 * 16:9 Continue Watching card for the Library screen (DESIGN.md).
 */
@Composable
fun ContinueWatchingCard(
    title: String,
    episodeMeta: String,
    coverUrl: String?,
    progressFraction: Float,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    width: Dp = 248.dp,
) {
    val shape = RoundedCornerShape(NagareRadius.md)
    Surface(
        modifier = modifier
            .width(width)
            .clip(shape)
            .clickable(onClick = onClick)
            .semantics { contentDescription = "$title $episodeMeta" },
        shape = shape,
        color = NagareColor.bgCard,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(16f / 9f)
                    .background(NagareColor.bgElevated),
            ) {
                if (!coverUrl.isNullOrBlank()) {
                    AsyncImage(
                        model = coverUrl,
                        contentDescription = null,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize(),
                    )
                }
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(
                            Brush.verticalGradient(
                                colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.65f)),
                            ),
                        ),
                )
                Box(
                    modifier = Modifier
                        .align(Alignment.Center)
                        .size(44.dp)
                        .clip(CircleShape)
                        .background(Color.White.copy(alpha = 0.92f)),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Rounded.PlayArrow,
                        contentDescription = "继续播放",
                        tint = Color.Black,
                        modifier = Modifier.size(26.dp),
                    )
                }
                // Progress track at bottom edge
                Box(
                    modifier = Modifier
                        .align(Alignment.BottomStart)
                        .fillMaxWidth()
                        .height(3.dp)
                        .background(ProgressTrackColor),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxHeight()
                            .fillMaxWidth(progressFraction.coerceIn(0f, 1f))
                            .background(NagareColor.accent),
                    )
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(3.dp),
            ) {
                Text(
                    text = title,
                    style = NagareTextStyles.label.copy(fontWeight = FontWeight.SemiBold),
                    color = NagareColor.text,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = episodeMeta,
                    style = NagareTextStyles.monoCaption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}
