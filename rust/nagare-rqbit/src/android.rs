//! Android JNI entrypoints for nagare-rqbit.
//!
//! Only exposes `start`, `health`, and `stop`, catching all panics so no Rust
//! unwind ever crosses the JNI boundary. Full Android integration is completed
//! in PR-07.

use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::{Arc, OnceLock};

use jni::JNIEnv;
use jni::objects::{JClass, JString};
use jni::sys::jstring;
use parking_lot::Mutex;
use tokio::net::TcpListener;
use tokio::runtime::Runtime;

use crate::routes::build_router;
use crate::runtime::{NagareRuntime, StartupConfig};

struct ActiveAndroidRuntime {
    tokio_rt: Runtime,
    runtime: Arc<NagareRuntime>,
    port: u16,
    server_task: tokio::task::JoinHandle<()>,
}

static STATE: OnceLock<Mutex<Option<ActiveAndroidRuntime>>> = OnceLock::new();

fn state_slot() -> &'static Mutex<Option<ActiveAndroidRuntime>> {
    STATE.get_or_init(|| Mutex::new(None))
}

const MAX_ANDROID_CONFIG_BYTES: usize = 64 * 1024;

fn clear_pending_exception(env: &mut JNIEnv) {
    if env.exception_check().unwrap_or(false) {
        let _ = env.exception_clear();
    }
}

fn ok_json(env: &mut JNIEnv, value: &serde_json::Value) -> jstring {
    clear_pending_exception(env);
    let s = serde_json::to_string(value).unwrap_or_else(|_| r#"{"ok":false}"#.to_owned());
    env.new_string(s)
        .map(|js| js.into_raw())
        .unwrap_or(std::ptr::null_mut())
}

fn err_json(env: &mut JNIEnv, msg: &str) -> jstring {
    ok_json(env, &serde_json::json!({ "ok": false, "error": msg }))
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_com_nagare_app_core_NagareRqbitBridge_nativeStart(
    mut env: JNIEnv,
    _class: JClass,
    config_json: JString,
) -> jstring {
    if config_json.is_null() {
        return err_json(&mut env, "missing startup config");
    }
    let result = catch_unwind(AssertUnwindSafe(
        || -> Result<serde_json::Value, &'static str> {
            let raw: String = env
                .get_string(&config_json)
                .map_err(|_| "invalid startup config string")?
                .into();
            if raw.len() > MAX_ANDROID_CONFIG_BYTES {
                return Err("startup config exceeded size limit");
            }
            let cfg: StartupConfig =
                serde_json::from_str(&raw).map_err(|_| "invalid startup config JSON")?;
            let existing = {
                let slot = state_slot().lock();
                slot.as_ref().map(|active| {
                    (
                        active.tokio_rt.handle().clone(),
                        Arc::clone(&active.runtime),
                        active.port,
                    )
                })
            };
            if let Some((handle, runtime, port)) = existing {
                if runtime.instance != cfg.instance.trim() {
                    return Err("runtime already running with a different instance");
                }
                let health = handle.block_on(runtime.health());
                let handshake = runtime.handshake(port);
                return Ok(serde_json::json!({
                    "ok": true,
                    "handshake": handshake,
                    "health": health
                }));
            }
            let runtime = NagareRuntime::new(cfg).map_err(|_| "failed to initialize runtime")?;
            let tokio_rt = tokio::runtime::Builder::new_multi_thread()
                .worker_threads(2)
                .enable_all()
                .build()
                .map_err(|_| "failed to create async runtime")?;
            let (addr, server_task) = tokio_rt
                .block_on(async {
                    let listener = TcpListener::bind("127.0.0.1:0").await?;
                    let addr = listener.local_addr()?;
                    let app = build_router(Arc::clone(&runtime), addr.port());
                    let handle = tokio::spawn(async move {
                        let _ = axum::serve(listener, app).await;
                    });
                    anyhow::Ok((addr, handle))
                })
                .map_err(|_| "failed to bind control listener")?;
            let handshake = runtime.handshake(addr.port());
            let mut slot = state_slot().lock();
            if slot.is_some() {
                server_task.abort();
                tokio_rt.block_on(runtime.shutdown());
                return Err("runtime concurrently initialized");
            }
            *slot = Some(ActiveAndroidRuntime {
                tokio_rt,
                runtime,
                port: addr.port(),
                server_task,
            });
            Ok(serde_json::json!({ "ok": true, "handshake": handshake }))
        },
    ));

    match result {
        Ok(Ok(val)) => ok_json(&mut env, &val),
        Ok(Err(msg)) => err_json(&mut env, msg),
        Err(_) => err_json(&mut env, "panic inside nativeStart"),
    }
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_com_nagare_app_core_NagareRqbitBridge_nativeHealth(
    mut env: JNIEnv,
    _class: JClass,
) -> jstring {
    let result = catch_unwind(AssertUnwindSafe(
        || -> Result<serde_json::Value, &'static str> {
            let (handle, runtime) = {
                let slot = state_slot().lock();
                let Some(active) = slot.as_ref() else {
                    return Ok(serde_json::json!({ "ok": false, "state": "stopped" }));
                };
                (
                    active.tokio_rt.handle().clone(),
                    Arc::clone(&active.runtime),
                )
            };
            let health = handle.block_on(runtime.health());
            Ok(serde_json::json!({ "ok": true, "health": health }))
        },
    ));

    match result {
        Ok(Ok(val)) => ok_json(&mut env, &val),
        Ok(Err(msg)) => err_json(&mut env, msg),
        Err(_) => err_json(&mut env, "panic inside nativeHealth"),
    }
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_com_nagare_app_core_NagareRqbitBridge_nativeStop(
    mut env: JNIEnv,
    _class: JClass,
) -> jstring {
    let result = catch_unwind(AssertUnwindSafe(|| {
        let active = state_slot().lock().take();
        if let Some(active) = active {
            // Stop accepting new loopback requests before flushing runtime state.
            active.server_task.abort();
            active.tokio_rt.block_on(active.runtime.shutdown());
            drop(active.tokio_rt);
        }
        serde_json::json!({ "ok": true, "stopped": true })
    }));

    match result {
        Ok(val) => ok_json(&mut env, &val),
        Err(_) => err_json(&mut env, "panic inside nativeStop"),
    }
}
