package com.nagare.app

import android.graphics.Color
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.nagare.app.core.CoreState
import com.nagare.app.ui.components.NagareErrorState
import com.nagare.app.ui.navigation.NagareNavHost
import com.nagare.app.ui.theme.NagareColor
import com.nagare.app.ui.theme.NagareSpacing
import com.nagare.app.ui.theme.NagareTextStyles
import com.nagare.app.ui.theme.NagareTheme

class MainActivity : ComponentActivity() {

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.dark(Color.TRANSPARENT),
            navigationBarStyle = SystemBarStyle.dark(Color.TRANSPARENT),
        )

        val app = application as NagareApplication

        setContent {
            NagareTheme {
                val coreState by app.coreManager.state.collectAsStateWithLifecycle()
                var hasStartedOnce by rememberSaveable { mutableStateOf(false) }

                LaunchedEffect(coreState) {
                    if (coreState is CoreState.Running) {
                        hasStartedOnce = true
                    }
                }

                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(NagareColor.bg),
                ) {
                    if (hasStartedOnce && coreState !is CoreState.Error) {
                        NagareNavHost(apiClient = app.apiClient)
                    } else {
                        when (val state = coreState) {
                            is CoreState.Running -> {
                                NagareNavHost(apiClient = app.apiClient)
                            }

                            CoreState.Starting,
                            CoreState.Suspended,
                            -> {
                                CoreStartingSplash(
                                    message = if (state is CoreState.Suspended) {
                                        "正在恢复本地服务…"
                                    } else {
                                        "正在启动 tomoru…"
                                    },
                                )
                            }

                            is CoreState.Error -> {
                                Box(
                                    modifier = Modifier
                                        .fillMaxSize()
                                        .padding(NagareSpacing.lg),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    NagareErrorState(
                                        message = "本地核心启动失败：${state.message}",
                                        onRetry = { app.coreManager.retryStart() },
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun CoreStartingSplash(message: String) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(NagareColor.bg)
            .padding(NagareSpacing.xl),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text(
            text = "tomoru",
            style = NagareTextStyles.wordmark,
            color = NagareColor.text,
        )
        Spacer(Modifier.height(NagareSpacing.lg))
        CircularProgressIndicator(
            modifier = Modifier.size(24.dp),
            strokeWidth = 2.dp,
            color = NagareColor.accent,
        )
        Spacer(Modifier.height(NagareSpacing.md))
        Text(
            text = message,
            style = NagareTextStyles.caption,
            color = NagareColor.textSecondary,
        )
    }
}
