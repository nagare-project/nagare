#include <android/log.h>
#include <dlfcn.h>
#include <jni.h>
#include <pthread.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define LOG_TAG "NagareJNI"
#define CORE_LIB_NAME "libnagarecore.so"
#define ERROR_BUF_CAP 512

typedef char *(*fn_start_t)(const char *config_json);
typedef char *(*fn_noarg_t)(void);
typedef void (*fn_free_string_t)(char *s);

typedef struct {
    void *handle;
    fn_start_t start;
    fn_noarg_t suspend;
    fn_noarg_t resume;
    fn_noarg_t stop;
    fn_noarg_t status;
    fn_free_string_t free_string;
    bool loaded;
    char load_error[256];
} core_symbols_t;

static pthread_mutex_t g_core_mu = PTHREAD_MUTEX_INITIALIZER;
static core_symbols_t g_core = {0};

static void append_json_escaped(char *dst, size_t cap, size_t *pos, const char *src) {
    if (src == NULL) {
        return;
    }
    for (const unsigned char *p = (const unsigned char *)src; *p != '\0'; ++p) {
        char esc[8];
        const char *rep = NULL;
        size_t len = 0;
        switch (*p) {
            case '"':  rep = "\\\""; len = 2; break;
            case '\\': rep = "\\\\"; len = 2; break;
            case '\b': rep = "\\b";  len = 2; break;
            case '\f': rep = "\\f";  len = 2; break;
            case '\n': rep = "\\n";  len = 2; break;
            case '\r': rep = "\\r";  len = 2; break;
            case '\t': rep = "\\t";  len = 2; break;
            default:
                if (*p < 0x20) {
                    int n = snprintf(esc, sizeof(esc), "\\u%04x", (unsigned int)*p);
                    if (n > 0) {
                        rep = esc;
                        len = (size_t)n;
                    }
                } else {
                    esc[0] = (char)*p;
                    rep = esc;
                    len = 1;
                }
                break;
        }
        if (rep == NULL || *pos + len >= cap) {
            break;
        }
        memcpy(dst + *pos, rep, len);
        *pos += len;
    }
    if (*pos < cap) {
        dst[*pos] = '\0';
    }
}

static jstring make_error_jstring(JNIEnv *env, const char *msg) {
    char buf[ERROR_BUF_CAP];
    const char *prefix = "{\"ok\":false,\"error\":\"";
    const char *suffix = "\"}";
    size_t pos = strlen(prefix);
    memcpy(buf, prefix, pos);
    buf[pos] = '\0';

    append_json_escaped(buf, sizeof(buf) - strlen(suffix), &pos, msg ? msg : "unknown error");
    memcpy(buf + pos, suffix, strlen(suffix) + 1);
    return (*env)->NewStringUTF(env, buf);
}

static bool resolve_symbol(void *handle, const char *name, void **out, char *err_buf, size_t err_cap) {
    dlerror();
    void *sym = dlsym(handle, name);
    const char *dl_err = dlerror();
    if (sym == NULL || dl_err != NULL) {
        snprintf(err_buf, err_cap, "missing symbol %s in %s: %s",
                 name, CORE_LIB_NAME, dl_err ? dl_err : "not found");
        return false;
    }
    *out = sym;
    return true;
}

static bool ensure_core_loaded(char *err_out, size_t err_cap) {
    pthread_mutex_lock(&g_core_mu);
    if (g_core.loaded) {
        pthread_mutex_unlock(&g_core_mu);
        return true;
    }

    dlerror();
    void *handle = dlopen(CORE_LIB_NAME, RTLD_NOW | RTLD_LOCAL);
    if (handle == NULL) {
        const char *dl_err = dlerror();
        snprintf(g_core.load_error, sizeof(g_core.load_error),
                 "failed to load %s: %s", CORE_LIB_NAME, dl_err ? dl_err : "dlopen returned NULL");
        __android_log_print(ANDROID_LOG_ERROR, LOG_TAG, "%s", g_core.load_error);
        snprintf(err_out, err_cap, "%s", g_core.load_error);
        pthread_mutex_unlock(&g_core_mu);
        return false;
    }

    void *sym_start = NULL;
    void *sym_suspend = NULL;
    void *sym_resume = NULL;
    void *sym_stop = NULL;
    void *sym_status = NULL;
    void *sym_free = NULL;

    bool ok = resolve_symbol(handle, "nagare_mobile_start", &sym_start, g_core.load_error, sizeof(g_core.load_error))
        && resolve_symbol(handle, "nagare_mobile_suspend", &sym_suspend, g_core.load_error, sizeof(g_core.load_error))
        && resolve_symbol(handle, "nagare_mobile_resume", &sym_resume, g_core.load_error, sizeof(g_core.load_error))
        && resolve_symbol(handle, "nagare_mobile_stop", &sym_stop, g_core.load_error, sizeof(g_core.load_error))
        && resolve_symbol(handle, "nagare_mobile_status", &sym_status, g_core.load_error, sizeof(g_core.load_error))
        && resolve_symbol(handle, "nagare_mobile_free_string", &sym_free, g_core.load_error, sizeof(g_core.load_error));

    if (!ok) {
        __android_log_print(ANDROID_LOG_ERROR, LOG_TAG, "%s", g_core.load_error);
        dlclose(handle);
        snprintf(err_out, err_cap, "%s", g_core.load_error);
        pthread_mutex_unlock(&g_core_mu);
        return false;
    }

    g_core.handle = handle;
    g_core.start = (fn_start_t)sym_start;
    g_core.suspend = (fn_noarg_t)sym_suspend;
    g_core.resume = (fn_noarg_t)sym_resume;
    g_core.stop = (fn_noarg_t)sym_stop;
    g_core.status = (fn_noarg_t)sym_status;
    g_core.free_string = (fn_free_string_t)sym_free;
    g_core.loaded = true;
    g_core.load_error[0] = '\0';

    pthread_mutex_unlock(&g_core_mu);
    return true;
}

static jstring consume_go_string(JNIEnv *env, char *raw) {
    if (raw == NULL) {
        return make_error_jstring(env, "embedded core returned null response");
    }
    jstring result = (*env)->NewStringUTF(env, raw);
    g_core.free_string(raw);
    if (result == NULL) {
        if ((*env)->ExceptionCheck(env)) {
            return NULL;
        }
        return make_error_jstring(env, "failed to allocate JVM string");
    }
    return result;
}

static jstring invoke_noarg(JNIEnv *env, fn_noarg_t (*selector)(void)) {
    char err_buf[256];
    if (!ensure_core_loaded(err_buf, sizeof(err_buf))) {
        return make_error_jstring(env, err_buf);
    }
    fn_noarg_t fn = selector();
    if (fn == NULL) {
        return make_error_jstring(env, "embedded core function unavailable");
    }
    return consume_go_string(env, fn());
}

static fn_noarg_t pick_suspend(void) { return g_core.suspend; }
static fn_noarg_t pick_resume(void)  { return g_core.resume; }
static fn_noarg_t pick_stop(void)    { return g_core.stop; }
static fn_noarg_t pick_status(void)  { return g_core.status; }

JNIEXPORT jstring JNICALL
Java_com_nagare_app_core_NativeCoreBridge_nativeStart(
    JNIEnv *env,
    jobject thiz,
    jstring config_json
) {
    (void)thiz;
    char err_buf[256];
    if (!ensure_core_loaded(err_buf, sizeof(err_buf))) {
        return make_error_jstring(env, err_buf);
    }

    const char *cfg = "{}";
    const char *utf = NULL;
    if (config_json != NULL) {
        utf = (*env)->GetStringUTFChars(env, config_json, NULL);
        if (utf == NULL) {
            if ((*env)->ExceptionCheck(env)) {
                return NULL;
            }
            return make_error_jstring(env, "failed to read config JSON string");
        }
        cfg = utf;
    }

    char *raw = g_core.start(cfg);
    if (utf != NULL) {
        (*env)->ReleaseStringUTFChars(env, config_json, utf);
    }
    return consume_go_string(env, raw);
}

JNIEXPORT jstring JNICALL
Java_com_nagare_app_core_NativeCoreBridge_nativeSuspend(JNIEnv *env, jobject thiz) {
    (void)thiz;
    return invoke_noarg(env, pick_suspend);
}

JNIEXPORT jstring JNICALL
Java_com_nagare_app_core_NativeCoreBridge_nativeResume(JNIEnv *env, jobject thiz) {
    (void)thiz;
    return invoke_noarg(env, pick_resume);
}

JNIEXPORT jstring JNICALL
Java_com_nagare_app_core_NativeCoreBridge_nativeStop(JNIEnv *env, jobject thiz) {
    (void)thiz;
    return invoke_noarg(env, pick_stop);
}

JNIEXPORT jstring JNICALL
Java_com_nagare_app_core_NativeCoreBridge_nativeStatus(JNIEnv *env, jobject thiz) {
    (void)thiz;
    return invoke_noarg(env, pick_status);
}
