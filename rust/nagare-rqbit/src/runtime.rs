use std::collections::HashSet;
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Write};
use std::path::{Component, Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::time::Duration;

use anyhow::{Context, bail};
use librqbit::api::Api;
use librqbit::dht::DhtPersistenceConfig;
use librqbit::limits::LimitsConfig;
use librqbit::storage::StorageFactoryExt;
use librqbit::storage::filesystem::{BoundedFdPool, FilesystemStorageFactory};
use librqbit::{
    ConnectionOptions, DhtSessionConfig, ListenerMode, ListenerOptions, MseMode,
    PeerConnectionOptions, PiecePicking, Session, SessionOptions, SessionPersistenceConfig,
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
pub const SCOPE_STREAM_ID: u64 = 1;
pub const SCOPE_DOWNLOAD_ID: u64 = 2;

#[cfg(target_os = "android")]
pub const DEFAULT_FD_POOL_LIMIT: usize = 32;
#[cfg(not(target_os = "android"))]
pub const DEFAULT_FD_POOL_LIMIT: usize = 64;

#[cfg(target_os = "android")]
pub const DEFAULT_STREAM_PEER_LIMIT: usize = 24;
#[cfg(not(target_os = "android"))]
pub const DEFAULT_STREAM_PEER_LIMIT: usize = 32;

#[cfg(target_os = "android")]
pub const DEFAULT_DOWNLOAD_PEER_LIMIT: usize = 128;
#[cfg(not(target_os = "android"))]
pub const DEFAULT_DOWNLOAD_PEER_LIMIT: usize = 256;

#[cfg(target_os = "android")]
const MAX_DOWNLOAD_GLOBAL_PEER_LIMIT: usize = 256;
#[cfg(not(target_os = "android"))]
const MAX_DOWNLOAD_GLOBAL_PEER_LIMIT: usize = 512;

const MIN_DOWNLOAD_GLOBAL_PEER_LIMIT: usize = 64;
const NOFILE_MISC_RESERVE: usize = 64;

fn compute_download_global_peer_limit(fd_pool_cap: usize, nofile_soft: Option<u64>) -> usize {
    match nofile_soft {
        Some(soft) => {
            let soft = usize::try_from(soft).unwrap_or(usize::MAX);
            let available = soft
                .saturating_sub(fd_pool_cap)
                .saturating_sub(NOFILE_MISC_RESERVE);
            available.clamp(
                MIN_DOWNLOAD_GLOBAL_PEER_LIMIT.min(available.max(16)),
                MAX_DOWNLOAD_GLOBAL_PEER_LIMIT,
            )
        }
        None => MAX_DOWNLOAD_GLOBAL_PEER_LIMIT,
    }
}

fn stream_session_peer_limit() -> Option<usize> {
    Some(DEFAULT_STREAM_PEER_LIMIT)
}

fn download_session_peer_limits(fd_pool_cap: usize, nofile_soft: Option<u64>) -> (usize, usize) {
    let global = compute_download_global_peer_limit(fd_pool_cap, nofile_soft);
    let per_torrent = DEFAULT_DOWNLOAD_PEER_LIMIT.min(global);
    (per_torrent, global)
}

#[cfg(all(unix, not(target_os = "android")))]
fn raise_nofile_soft_limit() -> Option<u64> {
    match librqbit::try_increase_nofile_limit() {
        Ok(limit) => {
            info!(
                nofile_soft = limit,
                "adjusted process RLIMIT_NOFILE soft limit"
            );
            Some(limit)
        }
        Err(err) => {
            warn!("failed to increase RLIMIT_NOFILE soft limit: {err:#}");
            current_unix_nofile_soft_limit()
        }
    }
}

#[cfg(all(unix, target_os = "android"))]
fn raise_nofile_soft_limit() -> Option<u64> {
    current_unix_nofile_soft_limit()
}

#[cfg(unix)]
fn current_unix_nofile_soft_limit() -> Option<u64> {
    let mut lim = libc::rlimit {
        rlim_cur: 0,
        rlim_max: 0,
    };
    let rc = unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &mut lim) };
    if rc == 0 {
        #[allow(clippy::useless_conversion)]
        Some(u64::from(lim.rlim_cur))
    } else {
        None
    }
}

#[cfg(not(unix))]
fn raise_nofile_soft_limit() -> Option<u64> {
    None
}

const STREAM_DIR_LOCK_FILE: &str = ".nagare-stream.lock";
const DOWNLOAD_STATE_LOCK_FILE: &str = ".download-state.lock";
const CLEAN_MARKER_FILE: &str = "clean.marker";
const CLEAN_MARKER_VERSION: u32 = 1;
const MAX_CLEAN_MARKER_BYTES: u64 = 4096;
const MAX_SESSION_JSON_BYTES: u64 = 16 * 1024 * 1024;
const PEER_CONNECT_TIMEOUT: Duration = Duration::from_secs(6);
const STREAM_PEER_READ_WRITE_TIMEOUT: Duration = Duration::from_secs(150);
const DOWNLOAD_PEER_READ_WRITE_TIMEOUT: Duration = Duration::from_secs(150);
const PEER_KEEP_ALIVE_INTERVAL: Duration = Duration::from_secs(60);

/// Compile-time MSE (Message Stream Encryption) policy per session.
/// Kept out of `StartupConfig` so `PROTOCOL_VERSION = 1` stays unchanged.
pub const STREAM_MSE_MODE: MseMode = MseMode::Enabled;
pub const DOWNLOAD_MSE_MODE: MseMode = MseMode::Enabled;

/// Stream sessions stay strictly sequential even during prefetch gaps between critical pieces.
fn stream_session_piece_picking() -> PiecePicking {
    PiecePicking {
        sequential: true,
        first_last_pieces_first: false,
    }
}

/// Download sessions default to rarest-first piece selection.
fn download_session_piece_picking() -> PiecePicking {
    PiecePicking::default()
}
static NEXT_MARKER_TMP_SEQ: AtomicU64 = AtomicU64::new(1);

fn listener_options(port: u16, port_forwarding: bool) -> ListenerOptions {
    ListenerOptions {
        mode: ListenerMode::TcpAndUtp,
        listen_addr: std::net::SocketAddr::from((std::net::Ipv6Addr::UNSPECIFIED, port)),
        enable_upnp_port_forwarding: port_forwarding,
        ipv4_only: false,
        ..Default::default()
    }
}

fn peer_connection_options(
    read_write_timeout: Duration,
    mse_mode: MseMode,
) -> PeerConnectionOptions {
    PeerConnectionOptions {
        connect_timeout: Some(PEER_CONNECT_TIMEOUT),
        read_write_timeout: Some(read_write_timeout),
        keep_alive_interval: Some(PEER_KEEP_ALIVE_INTERVAL),
        max_request_window: None,
        mse_mode,
    }
}

#[derive(Debug, Serialize, Deserialize)]
struct CleanMarker {
    version: u32,
    clean: bool,
}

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
    pub fd_limit: Option<usize>,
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
#[serde(rename_all = "camelCase")]
pub struct RecoveryHealth {
    pub state: crate::recovery::RecoveryPhase,
    #[serde(default)]
    pub dirty_boot: bool,
    #[serde(default)]
    pub quarantined_count: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct FdPoolHealth {
    pub cap: usize,
    pub open: usize,
    pub peak: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct HealthResponse {
    pub protocol: u32,
    pub instance: String,
    pub build: String,
    pub stream: ScopeHealth,
    pub download: ScopeHealth,
    pub recovery: RecoveryHealth,
    pub fd_pool: FdPoolHealth,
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
        if self.fd_limit == Some(0) {
            bail!("fd_limit must be greater than 0");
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
        opts.custom_flags(unix_o_nofollow() | libc::O_CLOEXEC);
    }
    opts.open(path)
}

#[cfg(unix)]
fn unix_o_nofollow() -> i32 {
    libc::O_NOFOLLOW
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

fn ensure_non_symlink_dir(dir: &Path, label: &str) -> anyhow::Result<()> {
    match fs::symlink_metadata(dir) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.is_dir() {
                bail!("{label} must be a real non-symlink directory");
            }
        }
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {}
        Err(err) => return Err(err).with_context(|| format!("inspect {label}")),
    }
    fs::create_dir_all(dir).with_context(|| format!("create {label}"))?;
    if !is_real_non_symlink_dir(dir) {
        bail!("{label} must not be a symlink");
    }
    Ok(())
}

fn ensure_single_child_dir_nofollow(
    parent: &Path,
    name: &str,
    label: &str,
) -> anyhow::Result<PathBuf> {
    let child = parent.join(name);
    match fs::symlink_metadata(&child) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.is_dir() {
                bail!("{label} must be a real non-symlink directory");
            }
        }
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => match fs::create_dir(&child) {
            Ok(()) => {}
            Err(create_err) if create_err.kind() == std::io::ErrorKind::AlreadyExists => {}
            Err(create_err) => return Err(create_err).with_context(|| format!("create {label}")),
        },
        Err(err) => return Err(err).with_context(|| format!("inspect {label}")),
    }
    verify_dir_nofollow(&child, label)?;
    Ok(child)
}

fn verify_dir_nofollow(dir: &Path, label: &str) -> anyhow::Result<()> {
    let meta = fs::symlink_metadata(dir).with_context(|| format!("stat {label}"))?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        bail!("{label} must be a real non-symlink directory");
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        let _fd = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_DIRECTORY | unix_o_nofollow() | libc::O_CLOEXEC)
            .open(dir)
            .with_context(|| format!("open {label} without following symlinks"))?;
    }
    Ok(())
}

impl NagareRuntime {
    /// Creates and validates `<download_dir>/<job_id>/payload` step-by-step without
    /// following any intermediate or leaf symbolic link.
    pub fn ensure_job_payload_dir(&self, job_id: &str) -> anyhow::Result<PathBuf> {
        if !crate::recovery::is_valid_job_id(job_id) {
            bail!("invalid job identifier");
        }
        ensure_non_symlink_dir(&self.paths.download_dir, "download_dir")?;
        verify_dir_nofollow(&self.paths.download_dir, "download_dir")?;
        let job_dir =
            ensure_single_child_dir_nofollow(&self.paths.download_dir, job_id, "job_dir")?;
        ensure_single_child_dir_nofollow(&job_dir, "payload", "payload_dir")
    }
}

fn read_regular_file_bounded(path: &Path, max_bytes: u64) -> anyhow::Result<Option<Vec<u8>>> {
    let mut opts = OpenOptions::new();
    opts.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        // O_NOFOLLOW prevents following symlinks; O_NONBLOCK avoids hanging on FIFOs.
        opts.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC);
    }
    let f = match opts.open(path) {
        Ok(f) => f,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(err) => return Err(err).context("open file for bounded read"),
    };
    let meta = f.metadata().context("stat file for bounded read")?;
    if !meta.is_file() {
        bail!("expected regular file");
    }
    if meta.len() > max_bytes {
        bail!("file exceeds maximum allowed size");
    }
    let mut buf = Vec::with_capacity(meta.len() as usize);
    f.take(max_bytes + 1)
        .read_to_end(&mut buf)
        .context("read bounded file")?;
    if buf.len() as u64 > max_bytes {
        bail!("file grew beyond maximum allowed size");
    }
    Ok(Some(buf))
}

fn write_clean_marker_atomic(state_dir: &Path, clean: bool) -> anyhow::Result<()> {
    ensure_non_symlink_dir(state_dir, "download_state_dir")?;
    let target = state_dir.join(CLEAN_MARKER_FILE);
    let seq = NEXT_MARKER_TMP_SEQ.fetch_add(1, Ordering::Relaxed);
    let tmp = state_dir.join(format!(
        "{CLEAN_MARKER_FILE}.tmp.{}.{seq}",
        std::process::id()
    ));
    let bytes = serde_json::to_vec(&CleanMarker {
        version: CLEAN_MARKER_VERSION,
        clean,
    })
    .context("encode clean marker")?;
    let mut opts = OpenOptions::new();
    opts.create_new(true).write(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC);
        opts.mode(0o600);
    }
    let mut f = opts.open(&tmp).context("open temp clean marker")?;
    if let Err(err) = f.write_all(&bytes).and_then(|_| f.sync_all()) {
        drop(f);
        let _ = fs::remove_file(&tmp);
        return Err(err).context("write/sync temp clean marker");
    }
    drop(f);
    if let Err(err) = fs::rename(&tmp, &target) {
        let _ = fs::remove_file(&tmp);
        return Err(err).context("rename clean marker");
    }
    #[cfg(unix)]
    if let Ok(dir) = File::open(state_dir) {
        let _ = dir.sync_all();
    }
    Ok(())
}

fn acquire_download_state_lock_and_mark_dirty(state_dir: &Path) -> anyhow::Result<(File, bool)> {
    ensure_non_symlink_dir(state_dir, "download_state_dir")?;
    let lock_path = state_dir.join(DOWNLOAD_STATE_LOCK_FILE);
    let lock = open_lock_file_nofollow(&lock_path).context("open download state lock")?;
    lock.try_lock()
        .context("download_state_dir is already locked by another instance")?;

    let marker_path = state_dir.join(CLEAN_MARKER_FILE);
    let session_path = state_dir.join("session.json");
    let marker_bytes = match read_regular_file_bounded(&marker_path, MAX_CLEAN_MARKER_BYTES) {
        Ok(b) => b,
        Err(_) => {
            // Corrupt/oversized/symlink marker is treated as dirty.
            write_clean_marker_atomic(state_dir, false)?;
            return Ok((lock, true));
        }
    };
    let dirty_boot = match marker_bytes {
        None => {
            // Brand-new state directory with neither marker nor session.json is clean.
            // Missing marker alongside an existing session.json forces full recheck.
            fs::symlink_metadata(&session_path).is_ok()
        }
        Some(buf) => {
            let was_clean = serde_json::from_slice::<CleanMarker>(&buf)
                .ok()
                .is_some_and(|m| m.version == CLEAN_MARKER_VERSION && m.clean);
            !was_clean
        }
    };

    // Must persist dirty marker before allowing any download writes.
    write_clean_marker_atomic(state_dir, false)?;
    Ok((lock, dirty_boot))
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

    pub fd_pool: Arc<BoundedFdPool>,
    pub nofile_soft_limit: Option<u64>,
    pub dirty_boot: AtomicBool,
    pub download_opened: AtomicBool,
    pub quarantined_count: AtomicUsize,

    pub cancel: CancellationToken,
    pub recovery: Mutex<RecoveryState>,
    pub pending_limits: Mutex<PendingLimits>,
    permitted_hashes: Mutex<Option<HashSet<String>>>,
    shutting_down: Mutex<bool>,

    stream_slot: AsyncMutex<Option<ManagedSession>>,
    download_slot: AsyncMutex<Option<ManagedSession>>,
    _stream_lock: Mutex<Option<File>>,
    _download_lock: Mutex<Option<File>>,
}

impl NagareRuntime {
    pub fn new(config: StartupConfig) -> anyhow::Result<Arc<Self>> {
        let paths = config.validate()?;
        let lock_file = acquire_stream_lock_and_sweep(&paths.stream_dir)?;
        let (download_lock, dirty_boot) = if paths.download_state_dir.exists() {
            let (l, d) = acquire_download_state_lock_and_mark_dirty(&paths.download_state_dir)?;
            (Some(l), d)
        } else {
            (None, false)
        };
        let nofile_soft_limit = raise_nofile_soft_limit();
        let requested_fd_limit = config.fd_limit.unwrap_or(DEFAULT_FD_POOL_LIMIT).max(1);
        let fd_pool = BoundedFdPool::new(requested_fd_limit);
        let instance = config.instance.trim().to_owned();

        Ok(Arc::new(Self {
            instance,
            token: config.token,
            paths,
            download_listen_port: config.download_listen_port,
            port_forwarding: config.port_forwarding,
            offline: config.offline,
            fd_pool,
            nofile_soft_limit,
            dirty_boot: AtomicBool::new(dirty_boot),
            download_opened: AtomicBool::new(false),
            quarantined_count: AtomicUsize::new(0),
            cancel: CancellationToken::new(),
            recovery: Mutex::new(RecoveryState::new(String::new())),
            pending_limits: Mutex::new(PendingLimits::default()),
            permitted_hashes: Mutex::new(None),
            shutting_down: Mutex::new(false),
            stream_slot: AsyncMutex::new(None),
            download_slot: AsyncMutex::new(None),
            _stream_lock: Mutex::new(lock_file),
            _download_lock: Mutex::new(download_lock),
        })
        .with_recovery_instance())
    }

    pub fn ensure_download_state_locked(&self) -> anyhow::Result<()> {
        let mut guard = self._download_lock.lock();
        if guard.is_some() {
            return Ok(());
        }
        let (lock, dirty_boot) =
            acquire_download_state_lock_and_mark_dirty(&self.paths.download_state_dir)?;
        self.dirty_boot.store(dirty_boot, Ordering::Release);
        *guard = Some(lock);
        Ok(())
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
        let fd_stats = self.fd_pool.stats();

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
                dirty_boot: self.dirty_boot.load(Ordering::Acquire),
                quarantined_count: self.quarantined_count.load(Ordering::Acquire),
            },
            fd_pool: FdPoolHealth {
                cap: fd_stats.cap,
                open: fd_stats.open_now,
                peak: fd_stats.peak_open,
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
            default_storage_factory: Some(
                FilesystemStorageFactory::with_fd_pool(Arc::clone(&self.fd_pool), SCOPE_STREAM_ID)
                    .boxed(),
            ),
            listen: if self.offline {
                None
            } else {
                Some(listener_options(0, false))
            },
            connect: Some(ConnectionOptions {
                enable_tcp: true,
                proxy_url: None,
                peer_opts: Some(peer_connection_options(
                    STREAM_PEER_READ_WRITE_TIMEOUT,
                    STREAM_MSE_MODE,
                )),
            }),
            cancellation_token: Some(self.cancel.child_token()),
            peer_limit: stream_session_peer_limit(),
            piece_picking: stream_session_piece_picking(),
            mse_mode: STREAM_MSE_MODE,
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

        self.ensure_download_state_locked()?;
        ensure_non_symlink_dir(&self.paths.download_dir, "download_dir")?;
        ensure_non_symlink_dir(&self.paths.download_state_dir, "download_state_dir")?;
        ensure_non_symlink_dir(&self.paths.download_dht_dir, "download_dht_dir")?;

        let dirty_boot = self.dirty_boot.load(Ordering::Acquire);
        let limits = *self.pending_limits.lock();
        let (dl_peer_limit, dl_global_peer_limit) =
            download_session_peer_limits(self.fd_pool.stats().cap, self.nofile_soft_limit);
        info!(
            nofile_soft = ?self.nofile_soft_limit,
            fd_pool_cap = self.fd_pool.stats().cap,
            download_peer_limit = dl_peer_limit,
            download_global_peer_limit = dl_global_peer_limit,
            "configured download session peer limits"
        );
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
            // Keep fastresume enabled so .bitv persistence stays active for the session;
            // dirty boots force a one-time full SHA-1 recheck per hash without disabling writes.
            fastresume: true,
            force_initial_recheck_once: dirty_boot,
            persistence: Some(SessionPersistenceConfig::Json {
                folder: Some(self.paths.download_state_dir.clone()),
            }),
            skip_persistence_auto_restore: true,
            propagate_persistence_errors: true,
            default_storage_factory: Some(
                FilesystemStorageFactory::with_fd_pool(
                    Arc::clone(&self.fd_pool),
                    SCOPE_DOWNLOAD_ID,
                )
                .boxed(),
            ),
            listen: if self.offline {
                None
            } else {
                Some(listener_options(
                    self.download_listen_port,
                    self.port_forwarding,
                ))
            },
            connect: Some(ConnectionOptions {
                enable_tcp: true,
                proxy_url: None,
                peer_opts: Some(peer_connection_options(
                    DOWNLOAD_PEER_READ_WRITE_TIMEOUT,
                    DOWNLOAD_MSE_MODE,
                )),
            }),
            ratelimits: LimitsConfig {
                download_bps: limits.download_bps.and_then(std::num::NonZeroU32::new),
                upload_bps: limits.upload_bps.and_then(std::num::NonZeroU32::new),
            },
            cancellation_token: Some(self.cancel.child_token()),
            peer_limit: Some(dl_peer_limit),
            global_peer_limit: Some(dl_global_peer_limit),
            piece_picking: download_session_piece_picking(),
            mse_mode: DOWNLOAD_MSE_MODE,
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
        self.download_opened.store(true, Ordering::Release);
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

    /// Inspect persisted download snapshots after reconcile and count any
    /// unpermitted residual entries as quarantined without restoring or deleting them.
    pub fn inspect_quarantined_downloads(
        &self,
        permitted_hashes: &HashSet<String>,
    ) -> anyhow::Result<usize> {
        let session_json = self.paths.download_state_dir.join("session.json");
        let Some(bytes) = read_regular_file_bounded(&session_json, MAX_SESSION_JSON_BYTES)
            .context("read session.json for quarantine inspection")?
        else {
            return Ok(0);
        };
        let val: serde_json::Value = serde_json::from_slice(&bytes)
            .context("parse session.json for quarantine inspection")?;
        let Some(torrents) = val.get("torrents").and_then(|v| v.as_object()) else {
            bail!("session.json missing 'torrents' object");
        };
        let mut quarantined = 0usize;
        for item in torrents.values() {
            if let Some(hash) = item.get("info_hash").and_then(|v| v.as_str()) {
                if !permitted_hashes.contains(&hash.to_ascii_lowercase()) {
                    quarantined += 1;
                }
            } else {
                quarantined += 1;
            }
        }
        Ok(quarantined)
    }

    pub fn set_quarantined_count(&self, count: usize) {
        self.quarantined_count.store(count, Ordering::Release);
    }

    pub fn set_permitted_hashes(&self, hashes: HashSet<String>) {
        *self.permitted_hashes.lock() = Some(hashes);
    }

    /// Remove persisted download entries matching `canonical_hash` that are NOT currently
    /// loaded in memory. Inspects `session.json` read-only first so missing hashes never
    /// lazily initialize the download session.
    pub async fn forget_persisted_download_by_hash(
        &self,
        canonical_hash: &str,
    ) -> anyhow::Result<usize> {
        let target = canonical_hash.trim().to_ascii_lowercase();
        let session_json = self.paths.download_state_dir.join("session.json");
        let has_match = {
            let bytes_opt = read_regular_file_bounded(&session_json, MAX_SESSION_JSON_BYTES)
                .context("read session.json before forget persisted")?;
            match bytes_opt {
                None => false,
                Some(bytes) => {
                    let val: serde_json::Value = serde_json::from_slice(&bytes)
                        .context("parse session.json before forget persisted")?;
                    val.get("torrents")
                        .and_then(|v| v.as_object())
                        .is_some_and(|torrents| {
                            torrents.values().any(|item| {
                                item.get("info_hash")
                                    .and_then(|v| v.as_str())
                                    .is_some_and(|h| h.eq_ignore_ascii_case(&target))
                            })
                        })
                }
            }
        };
        if !has_match {
            return Ok(0);
        }

        let api = self.ensure_download_api().await?;
        let session = api.session();
        let persisted = session
            .persisted_torrents()
            .await
            .context("enumerate persisted downloads")?;

        let mut deleted = 0usize;
        for (id, st) in persisted {
            if !st.info_hash().as_string().eq_ignore_ascii_case(&target) {
                continue;
            }
            if session.get(id.into()).is_some() {
                continue;
            }
            session
                .delete_persisted_only(id)
                .await
                .with_context(|| format!("delete persisted download id={id}"))?;
            deleted += 1;
        }

        let permitted_opt = self.permitted_hashes.lock().clone();
        if let Some(permitted) = permitted_opt
            && let Ok(count) = self.inspect_quarantined_downloads(&permitted)
        {
            self.set_quarantined_count(count);
        }
        Ok(deleted)
    }

    fn all_persisted_hashes_rechecked(&self, rechecked: &HashSet<String>) -> bool {
        let session_json = self.paths.download_state_dir.join("session.json");
        let Ok(opt) = read_regular_file_bounded(&session_json, MAX_SESSION_JSON_BYTES) else {
            return false;
        };
        let Some(bytes) = opt else {
            return true;
        };
        let Ok(val) = serde_json::from_slice::<serde_json::Value>(&bytes) else {
            return false;
        };
        let Some(torrents) = val.get("torrents").and_then(|v| v.as_object()) else {
            return false;
        };
        for item in torrents.values() {
            let Some(hash) = item.get("info_hash").and_then(|v| v.as_str()) else {
                return false;
            };
            if !rechecked.contains(&hash.to_ascii_lowercase()) {
                return false;
            }
        }
        true
    }

    /// Graceful shutdown: reject new writes, pause & flush downloads, stop sessions,
    /// write clean marker only if every download pause+flush succeeded and any prior
    /// dirty boot has been opened and all persisted torrents rechecked, then release locks.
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

        let mut all_clean = true;
        let mut rechecked_set = HashSet::new();
        let download = self.download_slot.lock().await.take();
        if let Some(m) = download {
            let handles: Vec<_> = m
                .session
                .with_torrents(|it| it.map(|(_, h)| h.clone()).collect());
            for handle in handles {
                if handle.is_initializing() || handle.is_error() {
                    // Unfinished initial check or error state cannot be considered cleanly persisted.
                    all_clean = false;
                    continue;
                }
                if !handle.is_paused() {
                    if let Err(err) = m.session.pause(&handle).await {
                        warn!(
                            id = handle.id(),
                            "failed to pause and flush download on shutdown: {err}"
                        );
                        all_clean = false;
                    }
                } else if let Err(err) = handle.flush_bitv_sync().await {
                    // Even already-paused handles may have failed a prior flush.
                    warn!(
                        id = handle.id(),
                        "failed to flush paused download bitfield on shutdown: {err}"
                    );
                    all_clean = false;
                }
            }
            rechecked_set.extend(m.session.rechecked_hash_hexes());
            m.session.stop().await;
        }

        let has_download_lock = self._download_lock.lock().is_some();
        let dirty_resolved = !self.dirty_boot.load(Ordering::Acquire)
            || (self.download_opened.load(Ordering::Acquire)
                && self.all_persisted_hashes_rechecked(&rechecked_set));
        if has_download_lock
            && all_clean
            && dirty_resolved
            && let Err(err) = write_clean_marker_atomic(&self.paths.download_state_dir, true)
        {
            warn!("failed to write clean shutdown marker: {err}");
        }

        // Release directory locks only after sessions stop.
        let _ = self._download_lock.lock().take();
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
            fd_limit: None,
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

    #[test]
    fn listener_and_peer_connection_options_use_dualstack_and_keepalive_safe_timeouts() {
        let dl_listen = listener_options(47850, true);
        assert_eq!(
            dl_listen.listen_addr,
            std::net::SocketAddr::from((std::net::Ipv6Addr::UNSPECIFIED, 47850))
        );
        assert!(!dl_listen.ipv4_only);
        assert!(dl_listen.enable_upnp_port_forwarding);
        assert!(matches!(dl_listen.mode, ListenerMode::TcpAndUtp));

        let stream_listen = listener_options(0, false);
        assert_eq!(
            stream_listen.listen_addr,
            std::net::SocketAddr::from((std::net::Ipv6Addr::UNSPECIFIED, 0))
        );
        assert!(!stream_listen.ipv4_only);
        assert!(!stream_listen.enable_upnp_port_forwarding);

        for rw in [
            STREAM_PEER_READ_WRITE_TIMEOUT,
            DOWNLOAD_PEER_READ_WRITE_TIMEOUT,
        ] {
            let opts = peer_connection_options(rw, MseMode::Enabled);
            assert_eq!(opts.connect_timeout, Some(Duration::from_secs(6)));
            assert_eq!(opts.read_write_timeout, Some(Duration::from_secs(150)));
            assert_eq!(opts.keep_alive_interval, Some(Duration::from_secs(60)));
            assert!(
                opts.read_write_timeout.unwrap() > opts.keep_alive_interval.unwrap(),
                "read_write_timeout must exceed keep_alive_interval"
            );
        }
    }

    #[test]
    fn stream_and_download_peer_limits_are_isolated() {
        #[cfg(target_os = "android")]
        {
            assert_eq!(stream_session_peer_limit(), Some(24));
            assert_eq!(download_session_peer_limits(32, Some(1024)), (128, 256));
            assert_eq!(download_session_peer_limits(32, Some(256)), (128, 160));
        }
        #[cfg(not(target_os = "android"))]
        {
            assert_eq!(stream_session_peer_limit(), Some(32));
            assert_eq!(download_session_peer_limits(64, Some(1024)), (256, 512));
            // macOS default soft limit 256 must NOT hardcode 512.
            assert_eq!(download_session_peer_limits(64, Some(256)), (128, 128));
            assert_eq!(download_session_peer_limits(64, Some(160)), (32, 32));
        }
    }

    #[test]
    fn stream_and_download_piece_picking_and_mse_modes() {
        let stream_picking = stream_session_piece_picking();
        assert!(stream_picking.sequential);
        assert!(!stream_picking.first_last_pieces_first);

        let download_picking = download_session_piece_picking();
        assert!(!download_picking.sequential);
        assert!(!download_picking.first_last_pieces_first);

        assert_eq!(STREAM_MSE_MODE, MseMode::Enabled);
        assert_eq!(DOWNLOAD_MSE_MODE, MseMode::Enabled);
        assert_eq!(
            peer_connection_options(STREAM_PEER_READ_WRITE_TIMEOUT, STREAM_MSE_MODE).mse_mode,
            MseMode::Enabled
        );
        assert_eq!(
            peer_connection_options(DOWNLOAD_PEER_READ_WRITE_TIMEOUT, DOWNLOAD_MSE_MODE).mse_mode,
            MseMode::Enabled
        );
    }
}
