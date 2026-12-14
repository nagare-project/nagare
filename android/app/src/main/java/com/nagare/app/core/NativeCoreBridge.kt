package com.nagare.app.core

/**
 * Abstraction over the native JNI bridge so lifecycle management can be tested on the JVM.
 */
interface CoreBridge {
    fun start(configJson: String): String
    fun suspend(): String
    fun resume(): String
    fun stop(): String
    fun status(): String
}

/**
 * JNI bindings to `libnagarejni.so`, which dynamically loads `libnagarecore.so` via `dlopen`.
 */
object NativeCoreBridge : CoreBridge {
    private const val JNI_LIB_NAME = "nagarejni"

    @Volatile
    private var loadError: String? = null

    private val isLoaded: Boolean by lazy {
        try {
            System.loadLibrary(JNI_LIB_NAME)
            true
        } catch (err: UnsatisfiedLinkError) {
            loadError = err.message ?: "failed to load native library $JNI_LIB_NAME"
            false
        }
    }

    external fun nativeStart(configJson: String): String
    external fun nativeSuspend(): String
    external fun nativeResume(): String
    external fun nativeStop(): String
    external fun nativeStatus(): String

    override fun start(configJson: String): String =
        if (isLoaded) nativeStart(configJson) else unavailableJson()

    override fun suspend(): String =
        if (isLoaded) nativeSuspend() else unavailableJson()

    override fun resume(): String =
        if (isLoaded) nativeResume() else unavailableJson()

    override fun stop(): String =
        if (isLoaded) nativeStop() else unavailableJson()

    override fun status(): String =
        if (isLoaded) nativeStatus() else unavailableJson()

    private fun unavailableJson(): String {
        val escaped = (loadError ?: "native library $JNI_LIB_NAME is not loaded")
            .replace("\\", "\\\\")
            .replace("\"", "\\\"")
            .replace("\n", "\\n")
        return """{"ok":false,"error":"$escaped"}"""
    }
}
