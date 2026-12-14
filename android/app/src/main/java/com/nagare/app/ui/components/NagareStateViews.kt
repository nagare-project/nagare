package com.nagare.app.ui.components

import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.CloudOff
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material3.Icon
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

/**
 * Standard Level 1 information panel card (#1c1c1e, 16dp radius, 1dp opaque separator border).
 */
@Composable
fun NagareCard(
    modifier: Modifier = Modifier,
    containerColor: Color = NagareColor.bgCard,
    contentPadding: Dp = NagareSpacing.md,
    content: @Composable ColumnScope.() -> Unit,
) {
    Surface(
        modifier = modifier.fillMaxWidth(),
        shape = RoundedCornerShape(NagareRadius.lg),
        color = containerColor,
        border = BorderStroke(1.dp, NagareColor.separatorOpaque),
    ) {
        Column(
            modifier = Modifier.padding(contentPadding),
            content = content,
        )
    }
}

/**
 * Slow pulsing skeleton block matching DESIGN.md (1.6s pulse; freezes when reduced motion is active).
 */
@Composable
fun NagareShimmerBox(
    modifier: Modifier = Modifier,
    cornerRadius: Dp = NagareRadius.md,
    reducedMotion: Boolean = false,
) {
    val alpha = if (reducedMotion) {
        0.10f
    } else {
        val transition = rememberInfiniteTransition(label = "shimmer")
        val value by transition.animateFloat(
            initialValue = 0.06f,
            targetValue = 0.14f,
            animationSpec = infiniteRepeatable(
                animation = tween(durationMillis = 1600),
                repeatMode = RepeatMode.Reverse,
            ),
            label = "shimmerAlpha",
        )
        value
    }

    Box(
        modifier = modifier
            .clip(RoundedCornerShape(cornerRadius))
            .background(Color.White.copy(alpha = alpha)),
    )
}

/**
 * Offline cache freshness strip (DESIGN.md: "离线 · 显示的是 X 小时前的内容").
 */
@Composable
fun OfflineFreshnessBanner(
    message: String,
    onRetry: (() -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(NagareRadius.md)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.warningDim)
            .border(1.dp, NagareColor.warning.copy(alpha = 0.4f), shape)
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
    ) {
        Icon(
            imageVector = Icons.Rounded.CloudOff,
            contentDescription = null,
            tint = NagareColor.warning,
            modifier = Modifier.size(18.dp),
        )
        Text(
            text = message,
            style = NagareTextStyles.caption,
            color = NagareColor.text,
            modifier = Modifier.weight(1f),
        )
        if (onRetry != null) {
            NagareGhostButton(
                text = "重试",
                onClick = onRetry,
            )
        }
    }
}

/**
 * Warning banner (e.g. skipped/dropped video files or folder access errors).
 */
@Composable
fun WarningBanner(
    title: String,
    detail: String? = null,
    actionLabel: String? = null,
    onAction: (() -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(NagareRadius.md)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(NagareColor.warningDim)
            .border(1.dp, NagareColor.warning.copy(alpha = 0.4f), shape)
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
    ) {
        Icon(
            imageVector = Icons.Rounded.WarningAmber,
            contentDescription = null,
            tint = NagareColor.warning,
            modifier = Modifier.size(18.dp),
        )
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = title,
                style = NagareTextStyles.label,
                color = NagareColor.warning,
            )
            if (!detail.isNullOrBlank()) {
                Spacer(Modifier.height(2.dp))
                Text(
                    text = detail,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                )
            }
        }
        if (actionLabel != null && onAction != null) {
            NagareGhostButton(
                text = actionLabel,
                onClick = onAction,
            )
        }
    }
}

/**
 * Centered empty state card with optional primary and secondary actions.
 */
@Composable
fun NagareEmptyState(
    title: String,
    description: String,
    modifier: Modifier = Modifier,
    icon: ImageVector? = null,
    primaryLabel: String? = null,
    onPrimaryClick: (() -> Unit)? = null,
    secondaryLabel: String? = null,
    onSecondaryClick: (() -> Unit)? = null,
) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.lg, vertical = NagareSpacing.xl),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        if (icon != null) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = NagareColor.textSecondary,
                modifier = Modifier.size(36.dp),
            )
            Spacer(Modifier.height(NagareSpacing.md))
        }
        Text(
            text = title,
            style = NagareTextStyles.h3,
            color = NagareColor.text,
            textAlign = TextAlign.Center,
        )
        Spacer(Modifier.height(NagareSpacing.sm))
        Text(
            text = description,
            style = NagareTextStyles.bodySm,
            color = NagareColor.textSecondary,
            textAlign = TextAlign.Center,
        )
        if (primaryLabel != null && onPrimaryClick != null) {
            Spacer(Modifier.height(NagareSpacing.lg))
            Row(
                horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                NagarePrimaryButton(
                    text = primaryLabel,
                    onClick = onPrimaryClick,
                )
                if (secondaryLabel != null && onSecondaryClick != null) {
                    NagareGhostButton(
                        text = secondaryLabel,
                        onClick = onSecondaryClick,
                    )
                }
            }
        }
    }
}

/**
 * Centered error state card with retry button.
 */
@Composable
fun NagareErrorState(
    message: String,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
    secondaryLabel: String? = null,
    onSecondaryClick: (() -> Unit)? = null,
) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.lg, vertical = NagareSpacing.xl),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Icon(
            imageVector = Icons.Rounded.ErrorOutline,
            contentDescription = null,
            tint = NagareColor.error,
            modifier = Modifier.size(36.dp),
        )
        Spacer(Modifier.height(NagareSpacing.md))
        Text(
            text = message,
            style = NagareTextStyles.bodySm,
            color = NagareColor.textSecondary,
            textAlign = TextAlign.Center,
        )
        Spacer(Modifier.height(NagareSpacing.lg))
        Row(
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            NagarePrimaryButton(
                text = "重试",
                onClick = onRetry,
            )
            if (secondaryLabel != null && onSecondaryClick != null) {
                NagareGhostButton(
                    text = secondaryLabel,
                    onClick = onSecondaryClick,
                )
            }
        }
    }
}
