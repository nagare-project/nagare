use std::fs::{self, File, OpenOptions};
use std::path::{Component, Path, PathBuf};
use std::sync::Arc;

use anyhow::{Context, bail};
use librqbit::api::Api;
use librqbit::dht::DhtPersistenceConfig;
use librqbit::limits::LimitsConfig;
use librqbit::{
    DhtSessionConfig, ListenerMode, ListenerOptions, Session, SessionOptions,
    SessionPersistenceConfig,
};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tokio::sync::Mutex as AsyncMutex;
use tokio_util::sync::CancellationToken;
use tracing::{info, warn};

use crate::recovery::RecoveryState;
use crate::{BUILD_ID, PROTOCOL_VERSION};

pub const MIN_TOKEN_LEN: usize = 32;
pub const MIN_RATE_LIMIT_BPS: u32 = 16 * 1024;

const STREAM_DIR_LOCK_FILE: &str = ".nagare-stream.lock";

#[derive(Clone, Deserialize)]
pub struct StartupConfig {
    pub protocol: u32,
    pub instance: String,
    pub token: String,
    pub stream_dir: String,
    pub download_dir: String,
    #[serde(default)]
    pub download_state_dir: String,
    #[serde(default)]
    pub download_dht_dir: String,
    #[serde(default)]
    pub download_listen_port: u16,
    #[serde(default)]
    pub port_forwarding: bool,
    #[serde(default)]
    pub build: String,
    #[serde(default)]
    pub offline: bool,
}

impl std::fmt::Debug for StartupConfig {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("StartupConfig")
            .field("protocol", &self.protocol)
            .field("instance", &self.instance)
            .field("token", &"[REDACTED]")
            .field("download_listen_port", &self.download_listen_port)
            .field("port_forwarding", &self.port_forwarding)
            .field("build", &self.build)
            .field("offline", &self.offline)
            .finish()
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct Handshake {
    pub protocol: u32,
    pub instance: String,
    pub port: u16,
    pub build: String,
}

#[derive(Debug, Clone, Copy, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum ScopeActivity {
    Idle,
    Active,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct ScopeHealth {
    pub state: ScopeActivity,
    pub torrent_count: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct RecoveryHealth {
    pub state: crate::recovery::RecoveryPhase,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct HealthResponse {
    pub protocol: u32,
    pub instance: String,
    pub build: String,
    pub stream: ScopeHealth,
    pub download: ScopeHealth,
    pub recovery: RecoveryHealth,
}

#[derive(Debug, Clone)]
pub struct ValidatedPaths {
    pub stream_dir: PathBuf,
    pub download_dir: PathBuf,
    pub download_state_dir: PathBuf,
    pub download_dht_dir: PathBuf,
}

impl StartupConfig {
    pub fn validate(&self) -> anyhow::Result<ValidatedPaths> {
        if self.protocol != PROTOCOL_VERSION {
            bail!(
                "unsupported protocol version {} (expected {})",
                self.protocol,
                PROTOCOL_VERSION
            );
        }
        let instance = self.instance.trim();
        if instance.is_empty() || instance.len() > 128 {
            bail!("invalid instance identifier");
        }
        if !instance
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        {
            bail!("instance identifier contains invalid characters");
        }
        if self.token.len() < MIN_TOKEN_LEN || self.token.bytes().any(|b| b <= 0x20 || b >= 0x7f) {
            bail!("invalid management token");
        }
        if !self.build.is_empty() && self.build != BUILD_ID {
            bail!(
                "build identifier mismatch (expected {}, got {})",
                BUILD_ID,
                self.build
            );
        }

        let stream_dir = validate_abs_dir_path(&self.stream_dir, "stream_dir")?;
        let download_dir = validate_abs_dir_path(&self.download_dir, "download_dir")?;
        let download_state_dir = if self.download_state_dir.trim().is_empty() {
            download_dir
                .parent()
                .context("download_dir has no parent for state dir")?
                .join("state")
        } else {
            validate_abs_dir_path(&self.download_state_dir, "download_state_dir")?
        };
        let download_dht_dir = if self.download_dht_dir.trim().is_empty() {
            download_dir
                .parent()
                .context("download_dir has no parent for dht dir")?
                .join("dht")
        } else {
            validate_abs_dir_path(&self.download_dht_dir, "download_dht_dir")?
        };

        if paths_overlap(&stream_dir, &download_dir)
            || paths_overlap(&stream_dir, &download_state_dir)
            || paths_overlap(&stream_dir, &download_dht_dir)
            || paths_overlap(&download_dir, &download_state_dir)
            || paths_overlap(&download_dir, &download_dht_dir)
            || paths_overlap(&download_state_dir, &download_dht_dir)
        {
            bail!("runtime directories must not overlap");
        }

        if let Some(name) = stream_dir.file_name().and_then(|n| n.to_str())
            && (name.starts_with('.') || name == STREAM_DIR_LOCK_FILE)
        {
            bail!("stream_dir leaf name is reserved");
        }

        Ok(ValidatedPaths {
            stream_dir,
            download_dir,
            download_state_dir,
            download_dht_dir,
        })
    }
}

fn validate_abs_dir_path(raw: &str, label: &str) -> anyhow::Result<PathBuf> {
    if raw.is_empty() || raw.contains('\0') {
        bail!("{label} is empty or contains NUL");
    }
    let p = Path::new(raw);
    if !p.is_absolute() {
        bail!("{label} must be an absolute path");
    }
    #[cfg(windows)]
    {
        for comp in p.components() {
            if let Component::Prefix(prefix) = comp {
                use std::path::Prefix;
                if matches!(
                    prefix.kind(),
                    Prefix::UNC(..)
                        | Prefix::VerbatimUNC(..)
                        | Prefix::DeviceNS(..)
                        | Prefix::Verbatim(..)
                ) {
                    bail!("{label} must not use UNC, verbatim, or device paths");
                }
            }
        }
    }
    for comp in p.components() {
        if matches!(comp, Component::ParentDir) {
            bail!("{label} must not contain parent traversal components");
        }
    }
    Ok(p.to_path_buf())
}

/// Resolve the deepest existing ancestor via `canonicalize` to catch symlink and
/// case-folding aliases even before leaf directories are created.
fn resolve_canonical_approx(path: &Path) -> PathBuf {
    let mut suffix = Vec::new();
    let mut cur = path;
    loop {
        if let Ok(canon) = fs::canonicalize(cur) {
            let mut out = canon;
            for part in suffix.into_iter().rev() {
                out.push(part);
            }
            return out;
        }
        let Some(name) = cur.file_name() else {
            return path.to_path_buf();
        };
        suffix.push(name.to_os_string());
        let Some(parent) = cur.parent() else {
            return path.to_path_buf();
        };
        cur = parent;
    }
}

fn normalize_for_overlap(path: &Path) -> PathBuf {
    let resolved = resolve_canonical_approx(path);
    #[cfg(any(target_os = "macos", target_os = "windows"))]
    {
        PathBuf::from(resolved.to_string_lossy().to_lowercase())
    }
    #[cfg(not(any(target_os = "macos", target_os = "windows")))]
    {
        resolved
    }
}

fn paths_overlap(a: &Path, b: &Path) -> bool {
    let na = normalize_for_overlap(a);
    let nb = normalize_for_overlap(b);
    na.starts_with(&nb) || nb.starts_with(&na)
}

fn open_lock_file_nofollow(path: &Path) -> std::io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create(true).read(true).write(true).truncate(false);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.custom_flags(libc_o_nofollow());
    }
    opts.open(path)
}

#[cfg(unix)]
fn libc_o_nofollow() -> i32 {
    #[cfg(any(
        target_os = "macos",
        target_os = "ios",
        target_os = "freebsd",
        target_os = "openbsd",
        target_os = "netbsd"
    ))]
    {
        0x0100
    }
    #[cfg(not(any(
        target_os = "macos",
        target_os = "ios",
        target_os = "freebsd",
        target_os = "openbsd",
        target_os = "netbsd"
    )))]
    {
        0o400000
    }
}

fn is_real_non_symlink_dir(path: &Path) -> bool {
    fs::symlink_metadata(path)
        .map(|m| m.is_dir() && !m.file_type().is_symlink())
        .unwrap_or(false)
}

/// Acquire a per-instance exclusive lock inside `stream_dir/.nagare-stream.lock`,
/// then opportunistically sweep sibling directories under `<cache>/rqbit-v2/stream/`
/// ONLY when they are real non-symlink directories whose own `.nagare-stream.lock`
/// can be locked exclusively without blocking.
fn acquire_stream_lock_and_sweep(stream_dir: &Path) -> anyhow::Result<Option<File>> {
    let Some(stream_root) = stream_dir.parent() else {
        return Ok(None);
    };
    let Some(rqbit_root) = stream_root.parent() else {
        return Ok(None);
    };
    let is_ephemeral_layout = stream_root.file_name().is_some_and(|n| n == "stream")
        && rqbit_root.file_name().is_some_and(|n| n == "rqbit-v2");
    if !is_ephemeral_layout {
        return Ok(None);
    }

    if rqbit_root.exists() && !is_real_non_symlink_dir(rqbit_root) {
        bail!("rqbit-v2 root must not be a symlink");
    }
    if stream_root.exists() && !is_real_non_symlink_dir(stream_root) {
        bail!("ephemeral stream root must not be a symlink");
    }
    if stream_dir.exists() && !is_real_non_symlink_dir(stream_dir) {
        bail!("stream_dir must not be a symlink");
    }

    fs::create_dir_all(stream_dir).context("create ephemeral stream dir")?;
    let own_lock_path = stream_dir.join(STREAM_DIR_LOCK_FILE);
    let own_lock = open_lock_file_nofollow(&own_lock_path).context("open own stream lock")?;
    own_lock
        .try_lock()
        .context("stream_dir is already locked by another instance")?;

    let current_name = stream_dir.file_name();
    if let Ok(entries) = fs::read_dir(stream_root) {
        for entry in entries.flatten() {
            let name = entry.file_name();
            if Some(name.as_os_str()) == current_name {
                continue;
            }
            if name.to_string_lossy().starts_with('.') {
                continue;
            }
            let path = entry.path();
            if !is_real_non_symlink_dir(&path) {
                continue;
            }
            let sibling_lock_path = path.join(STREAM_DIR_LOCK_FILE);
            if !sibling_lock_path.exists() {
                // Unknown directory without our ownership lock marker; never delete it.
                continue;
            }
            let Ok(meta) = fs::symlink_metadata(&sibling_lock_path) else {
                continue;
            };
            if meta.file_type().is_symlink() || !meta.is_file() {
                continue;
            }
            let Ok(sibling_lock) = open_lock_file_nofollow(&sibling_lock_path) else {
                continue;
            };
            if sibling_lock.try_lock().is_err() {
                // Sibling is still active in another instance; skip.
                continue;
            }
            if let Err(err) = fs::remove_dir_all(&path) {
                warn!("failed to remove stale stream dir: {err}");
            }
        }
    }

    Ok(Some(own_lock))
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct PendingLimits {
    pub download_bps: Option<u32>,
    pub upload_bps: Option<u32>,
}

pub struct ManagedSession {
    pub session: Arc<Session>,
    pub api: Api,
}

pub struct NagareRuntime {
    pub instance: String,
    pub token: String,
    pub paths: ValidatedPaths,
    pub download_listen_port: u16,
    pub port_forwarding: bool,
    pub offline: bool,

    pub cancel: CancellationToken,
    pub recovery: Mutex<RecoveryState>,
    pub pending_limits: Mutex<PendingLimits>,
    shutting_down: Mutex<bool>,

    stream_slot: AsyncMutex<Option<ManagedSession>>,
    download_slot: AsyncMutex<Option<ManagedSession>>,
    _stream_lock: Mutex<Option<File>>,
}

impl NagareRuntime {
    pub fn new(config: StartupConfig) -> anyhow::Result<Arc<Self>> {
        let paths = config.validate()?;
        let lock_file = acquire_stream_lock_and_sweep(&paths.stream_dir)?;
        let instance = config.instance.trim().to_owned();

        Ok(Arc::new(Self {
            instance,
            token: config.token,
            paths,
            download_listen_port: config.download_listen_port,
            port_forwarding: config.port_forwarding,
            offline: config.offline,
            cancel: CancellationToken::new(),
            recovery: Mutex::new(RecoveryState::new(String::new())),
            pending_limits: Mutex::new(PendingLimits::default()),
            shutting_down: Mutex::new(false),
            stream_slot: AsyncMutex::new(None),
            download_slot: AsyncMutex::new(None),
            _stream_lock: Mutex::new(lock_file),
        })
        .with_recovery_instance())
    }

    fn with_recovery_instance(self: Arc<Self>) -> Arc<Self> {
        *self.recovery.lock() = RecoveryState::new(self.instance.clone());
        self
    }

    pub fn is_shutting_down(&self) -> bool {
        *self.shutting_down.lock()
    }

    pub fn handshake(&self, port: u16) -> Handshake {
        Handshake {
            protocol: PROTOCOL_VERSION,
            instance: self.instance.clone(),
            port,
            build: BUILD_ID.to_owned(),
        }
    }

    pub async fn health(&self) -> HealthResponse {
        let stream_count = self
            .stream_slot
            .lock()
            .await
            .as_ref()
            .map(|m| m.session.with_torrents(|it| it.count()))
            .unwrap_or(0);
        let download_count = self
            .download_slot
            .lock()
            .await
            .as_ref()
            .map(|m| m.session.with_torrents(|it| it.count()))
            .unwrap_or(0);
        let recovery_phase = self.recovery.lock().phase();

        HealthResponse {
            protocol: PROTOCOL_VERSION,
            instance: self.instance.clone(),
            build: BUILD_ID.to_owned(),
            stream: ScopeHealth {
                state: if stream_count > 0 {
                    ScopeActivity::Active
                } else {
                    ScopeActivity::Idle
                },
                torrent_count: stream_count,
            },
            download: ScopeHealth {
                state: if download_count > 0 {
                    ScopeActivity::Active
                } else {
                    ScopeActivity::Idle
                },
                torrent_count: download_count,
            },
            recovery: RecoveryHealth {
                state: recovery_phase,
            },
        }
    }

    pub async fn stream_api_if_ready(&self) -> Option<Api> {
        self.stream_slot
            .lock()
            .await
            .as_ref()
            .map(|m| m.api.clone())
    }

    pub async fn download_api_if_ready(&self) -> Option<Api> {
        self.download_slot
            .lock()
            .await
            .as_ref()
            .map(|m| m.api.clone())
    }

    pub async fn ensure_stream_api(&self) -> anyhow::Result<Api> {
        let mut guard = self.stream_slot.lock().await;
        if self.is_shutting_down() {
            bail!("runtime is shutting down");
        }
        if let Some(m) = guard.as_ref() {
            return Ok(m.api.clone());
        }

        fs::create_dir_all(&self.paths.stream_dir).context("create stream dir")?;
        let opts = SessionOptions {
            dht: if self.offline {
                None
            } else {
                Some(DhtSessionConfig {
                    persistence: None,
                    ..Default::default()
                })
            },
            disable_trackers: self.offline,
            disable_local_service_discovery: true,
            fastresume: false,
            persistence: None,
            listen: if self.offline {
                None
            } else {
                Some(ListenerOptions {
                    mode: ListenerMode::TcpAndUtp,
                    listen_addr: "0.0.0.0:0".parse().unwrap(),
                    enable_upnp_port_forwarding: false,
                    ipv4_only: false,
                    ..Default::default()
                })
            },
            cancellation_token: Some(self.cancel.child_token()),
            ..Default::default()
        };

        let session = Session::new_with_opts(self.paths.stream_dir.clone(), opts)
            .await
            .context("start stream session")?;
        if self.is_shutting_down() {
            session.stop().await;
            bail!("runtime is shutting down");
        }
        let api = Api::new(session.clone(), None);
        *guard = Some(ManagedSession {
            session,
            api: api.clone(),
        });
        info!("stream session initialized");
        Ok(api)
    }

    pub async fn ensure_download_api(&self) -> anyhow::Result<Api> {
        let mut guard = self.download_slot.lock().await;
        if self.is_shutting_down() {
            bail!("runtime is shutting down");
        }
        if let Some(m) = guard.as_ref() {
            return Ok(m.api.clone());
        }

        fs::create_dir_all(&self.paths.download_dir).context("create download dir")?;
        fs::create_dir_all(&self.paths.download_state_dir).context("create download state dir")?;
        fs::create_dir_all(&self.paths.download_dht_dir).context("create download dht dir")?;

        let limits = *self.pending_limits.lock();
        let dht_file = self.paths.download_dht_dir.join("dht.json");
        let opts = SessionOptions {
            dht: if self.offline {
                None
            } else {
                Some(DhtSessionConfig {
                    persistence: Some(DhtPersistenceConfig {
                        config_filename: Some(dht_file),
                        ..Default::default()
                    }),
                    ..Default::default()
                })
            },
            disable_trackers: self.offline,
            disable_local_service_discovery: true,
            fastresume: true,
            persistence: Some(SessionPersistenceConfig::Json {
                folder: Some(self.paths.download_state_dir.clone()),
            }),
            listen: if self.offline {
                None
            } else {
                Some(ListenerOptions {
                    mode: ListenerMode::TcpAndUtp,
                    listen_addr: std::net::SocketAddr::from((
                        [0, 0, 0, 0],
                        self.download_listen_port,
                    )),
                    enable_upnp_port_forwarding: self.port_forwarding,
                    ipv4_only: false,
                    ..Default::default()
                })
            },
            ratelimits: LimitsConfig {
                download_bps: limits.download_bps.and_then(std::num::NonZeroU32::new),
                upload_bps: limits.upload_bps.and_then(std::num::NonZeroU32::new),
            },
            cancellation_token: Some(self.cancel.child_token()),
            ..Default::default()
        };

        let session = Session::new_with_opts(self.paths.download_dir.clone(), opts)
            .await
            .context("start download session")?;
        if self.is_shutting_down() {
            session.stop().await;
            bail!("runtime is shutting down");
        }
        let api = Api::new(session.clone(), None);
        *guard = Some(ManagedSession {
            session,
            api: api.clone(),
        });
        info!("download session initialized");
        Ok(api)
    }

    pub async fn apply_download_ratelimit(
        &self,
        download_bps: Option<u32>,
        upload_bps: Option<u32>,
    ) {
        *self.pending_limits.lock() = PendingLimits {
            download_bps,
            upload_bps,
        };
        let guard = self.download_slot.lock().await;
        if let Some(m) = guard.as_ref() {
            let latest = *self.pending_limits.lock();
            m.session
                .ratelimits
                .set_download_bps(latest.download_bps.and_then(std::num::NonZeroU32::new));
            m.session
                .ratelimits
                .set_upload_bps(latest.upload_bps.and_then(std::num::NonZeroU32::new));
        }
    }

    /// Graceful shutdown: reject new writes, cancel tasks, stop sessions, release locks.
    pub async fn shutdown(&self) {
        {
            let mut flag = self.shutting_down.lock();
            if *flag {
                return;
            }
            *flag = true;
        }
        self.cancel.cancel();

        let stream = self.stream_slot.lock().await.take();
        if let Some(m) = stream {
            m.session.stop().await;
        }
        let download = self.download_slot.lock().await.take();
        if let Some(m) = download {
            m.session.stop().await;
        }
        // Release stream directory lock only after the stream session stops.
        let _ = self._stream_lock.lock().take();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn test_config(tmp: &Path) -> StartupConfig {
        StartupConfig {
            protocol: PROTOCOL_VERSION,
            instance: "inst-test-01".to_owned(),
            token: "a".repeat(64),
            stream_dir: tmp
                .join("cache/rqbit-v2/stream/boot-current")
                .to_string_lossy()
                .into_owned(),
            download_dir: tmp
                .join("data/rqbit-v2/jobs")
                .to_string_lossy()
                .into_owned(),
            download_state_dir: tmp
                .join("data/rqbit-v2/state")
                .to_string_lossy()
                .into_owned(),
            download_dht_dir: tmp.join("data/rqbit-v2/dht").to_string_lossy().into_owned(),
            download_listen_port: 0,
            port_forwarding: false,
            build: String::new(),
            offline: true,
        }
    }

    #[test]
    fn startup_config_rejects_bad_protocol_token_and_paths() {
        let tmp = tempfile::tempdir().unwrap();
        let mut cfg = test_config(tmp.path());
        cfg.protocol = 2;
        assert!(cfg.validate().is_err());

        let mut cfg = test_config(tmp.path());
        cfg.token = "short".to_owned();
        assert!(cfg.validate().is_err());

        let mut cfg = test_config(tmp.path());
        cfg.stream_dir = "relative/path".to_owned();
        assert!(cfg.validate().is_err());

        let mut cfg = test_config(tmp.path());
        cfg.download_dir = format!("{}/../escape", tmp.path().display());
        assert!(cfg.validate().is_err());

        let mut cfg = test_config(tmp.path());
        cfg.download_dir = cfg.stream_dir.clone();
        assert!(cfg.validate().is_err());

        let mut cfg = test_config(tmp.path());
        cfg.download_state_dir = format!("{}/state", cfg.download_dir);
        assert!(cfg.validate().is_err());

        let cfg = test_config(tmp.path());
        assert!(!format!("{cfg:?}").contains(&cfg.token));
    }

    #[tokio::test]
    async fn idle_health_does_not_initialize_sessions_and_sweeps_only_unlocked_owned_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let stale = tmp.path().join("cache/rqbit-v2/stream/boot-old");
        let unknown = tmp.path().join("cache/rqbit-v2/stream/unknown-dir");
        let keep_data = tmp.path().join("data/rqbit-v2/jobs/sentinel");
        fs::create_dir_all(&stale).unwrap();
        fs::write(stale.join(STREAM_DIR_LOCK_FILE), b"").unwrap();
        fs::create_dir_all(&unknown).unwrap();
        fs::create_dir_all(&keep_data).unwrap();

        let rt = NagareRuntime::new(test_config(tmp.path())).unwrap();
        assert!(
            !stale.exists(),
            "unlocked owned stale stream dir must be swept"
        );
        assert!(
            unknown.exists(),
            "unknown dir without lock marker must be kept"
        );
        assert!(keep_data.exists(), "download dir must never be swept");

        let h = rt.health().await;
        assert_eq!(h.stream.state, ScopeActivity::Idle);
        assert_eq!(h.download.state, ScopeActivity::Idle);
        assert!(rt.stream_api_if_ready().await.is_none());
        assert!(rt.download_api_if_ready().await.is_none());

        rt.shutdown().await;
    }

    #[test]
    fn overlapping_three_instances_never_sweep_active_sibling() {
        let tmp = tempfile::tempdir().unwrap();
        let mk = |boot: &str| {
            let mut c = test_config(tmp.path());
            c.stream_dir = tmp
                .path()
                .join(format!("cache/rqbit-v2/stream/{boot}"))
                .to_string_lossy()
                .into_owned();
            c
        };

        let rt_a = NagareRuntime::new(mk("boot-a")).unwrap();
        let rt_b = NagareRuntime::new(mk("boot-b")).unwrap();
        let dir_b = rt_b.paths.stream_dir.clone();
        drop(rt_a);

        // Instance C starts after A exited while B is still alive.
        let rt_c = NagareRuntime::new(mk("boot-c")).unwrap();
        assert!(
            dir_b.exists(),
            "active instance B stream_dir must survive instance C startup"
        );
        assert!(rt_b.paths.stream_dir.join(STREAM_DIR_LOCK_FILE).exists());
        drop(rt_c);
        drop(rt_b);
    }
}
