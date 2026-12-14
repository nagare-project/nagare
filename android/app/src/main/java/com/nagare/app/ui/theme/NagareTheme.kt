package com.nagare.app.ui.theme

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.em
import androidx.compose.ui.unit.sp

private val NagareDarkColorScheme = darkColorScheme(
    primary = NagareColor.accent,
    onPrimary = NagareColor.text,
    primaryContainer = NagareColor.accentFill,
    onPrimaryContainer = NagareColor.text,
    secondary = NagareColor.teal,
    onSecondary = NagareColor.bg,
    secondaryContainer = NagareColor.bgFill,
    onSecondaryContainer = NagareColor.text,
    tertiary = NagareColor.accentOnElevated,
    onTertiary = NagareColor.bg,
    background = NagareColor.bg,
    onBackground = NagareColor.text,
    surface = NagareColor.bgCard,
    onSurface = NagareColor.text,
    surfaceVariant = NagareColor.bgElevated,
    onSurfaceVariant = NagareColor.textSecondary,
    surfaceContainerLowest = NagareColor.bg,
    surfaceContainerLow = NagareColor.bgCard,
    surfaceContainer = NagareColor.bgCard,
    surfaceContainerHigh = NagareColor.bgElevated,
    surfaceContainerHighest = NagareColor.bgElevated,
    outline = NagareColor.separatorOpaque,
    outlineVariant = NagareColor.hairline,
    error = NagareColor.error,
    onError = NagareColor.text,
    errorContainer = NagareColor.errorFill,
    onErrorContainer = NagareColor.text,
)

fun NagareTextToken.toTextStyle(
    fontFamily: FontFamily = FontFamily.SansSerif,
    tabularNums: Boolean = false,
    mobileSizeSp: Float? = null,
): TextStyle {
    val spSize = mobileSizeSp ?: sizeSp
    return TextStyle(
        fontFamily = fontFamily,
        fontWeight = FontWeight(weight.coerceIn(100, 900)),
        fontSize = spSize.sp,
        letterSpacing = trackingEm.em,
        fontFeatureSettings = if (tabularNums) "tnum" else null,
    )
}

object NagareTextStyles {
    val display: TextStyle = NagareType.display.toTextStyle(mobileSizeSp = 32f)
    val h1: TextStyle = NagareType.h1.toTextStyle(mobileSizeSp = 24f)
    val h2: TextStyle = NagareType.h2.toTextStyle(mobileSizeSp = 20f)
    val h3: TextStyle = NagareType.h3.toTextStyle()
    val body: TextStyle = NagareType.body.toTextStyle()
    val bodySm: TextStyle = NagareType.bodySm.toTextStyle()
    val label: TextStyle = NagareType.label.toTextStyle()
    val caption: TextStyle = NagareType.caption.toTextStyle()
    val micro: TextStyle = NagareType.micro.toTextStyle()
    val wordmark: TextStyle = NagareType.wordmark.toTextStyle()
    val romaji: TextStyle = NagareType.romaji.toTextStyle()
    val monoCaption: TextStyle = NagareType.caption.toTextStyle(
        fontFamily = FontFamily.Monospace,
        tabularNums = true,
    )
    val monoLabel: TextStyle = NagareType.label.toTextStyle(
        fontFamily = FontFamily.Monospace,
        tabularNums = true,
    )
}

private val NagareTypography = Typography(
    displayLarge = NagareTextStyles.display,
    headlineLarge = NagareTextStyles.h1,
    headlineMedium = NagareTextStyles.h2,
    headlineSmall = NagareTextStyles.h3,
    titleLarge = NagareTextStyles.h2,
    titleMedium = NagareTextStyles.h3,
    titleSmall = NagareTextStyles.label,
    bodyLarge = NagareTextStyles.body,
    bodyMedium = NagareTextStyles.bodySm,
    bodySmall = NagareTextStyles.caption,
    labelLarge = NagareTextStyles.label,
    labelMedium = NagareTextStyles.caption,
    labelSmall = NagareTextStyles.micro,
)

/**
 * Fixed dark Cinematic theme for tomoru (DESIGN.md: #000 / #1c1c1e / #2c2c2e, #0a84ff).
 */
@Composable
fun NagareTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = NagareDarkColorScheme,
        typography = NagareTypography,
        content = content,
    )
}
