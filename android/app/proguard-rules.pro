# Keep JNI entry points for native Go core and nagare-rqbit bridges
-keep class com.nagare.app.core.NativeCoreBridge {
    native <methods>;
}
-keep class com.nagare.app.core.NagareRqbitBridge {
    native <methods>;
}

# Keep kotlinx.serialization generated serializers and models
-keepattributes *Annotation*, InnerClasses
-dontnote kotlinx.serialization.AnnotationsKt
-keepclassmembers class kotlinx.serialization.json.** {
    *** Companion;
}
-keepclasseswithmembers class kotlinx.serialization.json.** {
    kotlinx.serialization.KSerializer serializer(...);
}
-keep,includedescriptorclasses class com.nagare.app.core.**$$serializer { *; }
-keep,includedescriptorclasses class com.nagare.app.data.**$$serializer { *; }
-keep,includedescriptorclasses class com.nagare.app.danmaku.**$$serializer { *; }
-keepclassmembers class com.nagare.app.core.** {
    *** Companion;
}
-keepclassmembers class com.nagare.app.data.** {
    *** Companion;
}
-keepclassmembers class com.nagare.app.danmaku.** {
    *** Companion;
}
