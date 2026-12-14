package com.nagare.app.ui.components

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareLayout
import com.nagare.app.ui.theme.NagareRadius
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

/**
 * Solid primary action button using NagareColor.accentFill (WCAG >= 4.5:1 with white text).
 */
@Composable
fun NagarePrimaryButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    containerColor: Color = NagareColor.accentFill,
    contentColor: Color = NagareColor.text,
    leadingIcon: ImageVector? = null,
) {
    Button(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .alpha(if (enabled) 1f else 0.35f),
        shape = RoundedCornerShape(NagareRadius.sm),
        colors = ButtonDefaults.buttonColors(
            containerColor = containerColor,
            contentColor = contentColor,
            disabledContainerColor = containerColor,
            disabledContentColor = contentColor,
        ),
        contentPadding = PaddingValues(horizontal = 20.dp, vertical = 10.dp),
    ) {
        if (leadingIcon != null) {
            Icon(
                imageVector = leadingIcon,
                contentDescription = null,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(NagareSpacing.sm))
        }
        Text(
            text = text,
            style = NagareTextStyles.label,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Solid danger button using NagareColor.errorFill (WCAG >= 4.5:1 with white text).
 */
@Composable
fun NagareDangerButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
) {
    NagarePrimaryButton(
        text = text,
        onClick = onClick,
        modifier = modifier,
        enabled = enabled,
        containerColor = NagareColor.errorFill,
        contentColor = NagareColor.text,
    )
}

/**
 * Ghost secondary button on bg/bgCard (uses accent) or on bgElevated (uses accentOnElevated).
 */
@Composable
fun NagareGhostButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    onElevated: Boolean = false,
    leadingIcon: ImageVector? = null,
) {
    val fg = if (onElevated) NagareColor.accentOnElevated else NagareColor.accent
    Button(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .alpha(if (enabled) 1f else 0.35f),
        shape = RoundedCornerShape(NagareRadius.sm),
        colors = ButtonDefaults.buttonColors(
            containerColor = NagareColor.bgFill,
            contentColor = fg,
            disabledContainerColor = NagareColor.bgFill,
            disabledContentColor = fg,
        ),
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 10.dp),
    ) {
        if (leadingIcon != null) {
            Icon(
                imageVector = leadingIcon,
                contentDescription = null,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(6.dp))
        }
        Text(
            text = text,
            style = NagareTextStyles.label,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Tertiary outlined button with 1dp separator border.
 */
@Composable
fun NagareOutlinedButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    leadingIcon: ImageVector? = null,
) {
    OutlinedButton(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .alpha(if (enabled) 1f else 0.35f),
        shape = RoundedCornerShape(NagareRadius.sm),
        border = BorderStroke(1.dp, NagareColor.separator),
        colors = ButtonDefaults.outlinedButtonColors(
            contentColor = NagareColor.textSecondary,
        ),
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 10.dp),
    ) {
        if (leadingIcon != null) {
            Icon(
                imageVector = leadingIcon,
                contentDescription = null,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(6.dp))
        }
        Text(
            text = text,
            style = NagareTextStyles.label,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Hero glass action button (heavy for secondary CTA like Watchlist, light for tools).
 */
@Composable
fun NagareGlassButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    heavy: Boolean = true,
    leadingIcon: ImageVector? = null,
) {
    val bg = if (heavy) NagareColor.glassHeavy else NagareColor.glassLight
    val stroke = if (heavy) NagareColor.glassHeavyBorder else NagareColor.glassLightBorder
    val fg = if (heavy) NagareColor.text else NagareColor.text.copy(alpha = 0.9f)
    val shape = RoundedCornerShape(NagareRadius.sm)

    Row(
        modifier = modifier
            .defaultMinSize(minHeight = NagareLayout.touchMin)
            .clip(shape)
            .background(bg)
            .border(1.dp, stroke, shape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.Center,
    ) {
        if (leadingIcon != null) {
            Icon(
                imageVector = leadingIcon,
                contentDescription = null,
                tint = fg,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(6.dp))
        }
        Text(
            text = text,
            style = NagareTextStyles.label,
            color = fg,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Touch-friendly 44dp circular icon button.
 */
@Composable
fun NagareCircleIconButton(
    icon: ImageVector,
    contentDescription: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    containerColor: Color = NagareColor.bgFill,
    iconTint: Color = NagareColor.text,
) {
    Box(
        modifier = modifier
            .size(NagareLayout.touchMin)
            .clip(CircleShape)
            .background(containerColor)
            .clickable(role = Role.Button, onClick = onClick)
            .semantics { this.contentDescription = contentDescription },
        contentAlignment = Alignment.Center,
    ) {
        Icon(
            imageVector = icon,
            contentDescription = null,
            tint = iconTint,
            modifier = Modifier.size(20.dp),
        )
    }
}

enum class BadgeTone {
    NEUTRAL,
    ACCENT,
    TEAL,
    SUCCESS,
    WARNING,
    ERROR,
}

/**
 * Status / metadata pill badge following DESIGN.md Rule 6.
 * When [onCover] is true, uses badgeScrim so readability is guaranteed over any poster art.
 */
@Composable
fun NagareStatusBadge(
    text: String,
    tone: BadgeTone = BadgeTone.NEUTRAL,
    onCover: Boolean = false,
    modifier: Modifier = Modifier,
    mono: Boolean = false,
) {
    val fg = when (tone) {
        BadgeTone.NEUTRAL -> NagareColor.textSecondary
        BadgeTone.ACCENT -> NagareColor.accent
        BadgeTone.TEAL -> NagareColor.teal
        BadgeTone.SUCCESS -> NagareColor.success
        BadgeTone.WARNING -> NagareColor.warning
        BadgeTone.ERROR -> NagareColor.error
    }
    val bg = if (onCover) {
        NagareColor.badgeScrim
    } else {
        when (tone) {
            BadgeTone.NEUTRAL -> NagareColor.bgFill
            BadgeTone.ACCENT -> NagareColor.accentDim
            BadgeTone.TEAL -> NagareColor.tealDim
            BadgeTone.SUCCESS -> NagareColor.successDim
            BadgeTone.WARNING -> NagareColor.warningDim
            BadgeTone.ERROR -> NagareColor.errorDim
        }
    }

    Box(
        modifier = modifier
            .clip(RoundedCornerShape(NagareRadius.full))
            .background(bg)
            .padding(horizontal = 8.dp, vertical = 4.dp),
    ) {
        Text(
            text = text,
            style = if (mono) NagareTextStyles.monoCaption else NagareTextStyles.micro,
            color = fg,
            maxLines = 1,
        )
    }
}

/**
 * Section header with optional leading accent bar and trailing action slot.
 */
@Composable
fun NagareSectionHeader(
    title: String,
    modifier: Modifier = Modifier,
    subtitle: String? = null,
    accentBarColor: Color? = null,
    trailing: (@Composable RowScope.() -> Unit)? = null,
) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = NagareSpacing.md),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
            modifier = Modifier.weight(1f, fill = false),
        ) {
            if (accentBarColor != null) {
                Box(
                    modifier = Modifier
                        .width(3.dp)
                        .height(18.dp)
                        .clip(RoundedCornerShape(NagareRadius.full))
                        .background(accentBarColor),
                )
            }
            Text(
                text = title,
                style = NagareTextStyles.h2,
                color = NagareColor.text,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (!subtitle.isNullOrBlank()) {
                Text(
                    text = subtitle,
                    style = NagareTextStyles.caption,
                    color = NagareColor.textSecondary,
                    maxLines = 1,
                )
            }
        }
        if (trailing != null) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                content = trailing,
            )
        }
    }
}
