package com.nagare.app.ui.search

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import com.nagare.app.data.NagareApiClient
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles

@Composable
fun SearchScreen(
    apiClient: NagareApiClient,
    initialQuery: String = "",
    initialMode: String = "catalog",
    onBack: () -> Unit,
    onOpenDetail: (Int) -> Unit,
    onOpenTorrents: () -> Unit = {},
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier
            .fillMaxSize()
            .background(NagareColor.bg)
            .statusBarsPadding()
            .padding(NagareSpacing.md),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(NagareSpacing.sm),
        ) {
            IconButton(onClick = onBack) {
                Icon(
                    imageVector = Icons.AutoMirrored.Rounded.ArrowBack,
                    contentDescription = "返回",
                    tint = NagareColor.text,
                )
            }
            Text(
                text = "搜索",
                style = NagareTextStyles.h2,
                color = NagareColor.text,
            )
        }
        Spacer(Modifier.height(NagareSpacing.lg))
        Text(
            text = "模式：$initialMode${if (initialQuery.isNotBlank()) " · $initialQuery" else ""}",
            style = NagareTextStyles.bodySm,
            color = NagareColor.textSecondary,
        )
    }
}
