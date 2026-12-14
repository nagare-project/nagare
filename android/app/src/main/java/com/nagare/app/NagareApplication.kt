package com.nagare.app

import android.app.Application
import coil.ImageLoader
import coil.ImageLoaderFactory
import com.nagare.app.core.NagareCoreManager
import com.nagare.app.data.NagareApiClient

class NagareApplication : Application(), ImageLoaderFactory {

    val coreManager: NagareCoreManager
        get() = NagareCoreManager.shared

    val apiClient: NagareApiClient by lazy {
        NagareApiClient(endpointProvider = { coreManager.currentEndpoint })
    }

    override fun onCreate() {
        super.onCreate()
        coreManager.initialize(context = this)
    }

    override fun newImageLoader(): ImageLoader =
        apiClient.createAuthImageLoader(this)
}
