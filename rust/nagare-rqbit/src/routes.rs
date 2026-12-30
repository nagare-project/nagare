use std::collections::HashSet;
use std::sync::Arc;

use axum::body::{Body, to_bytes};
use axum::extract::{Path, Request, State};
use axum::http::{HeaderMap, StatusCode};
use axum::middleware::{self, Next};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use librqbit::http_api::{HttpApi, HttpApiOptions, RestrictedApiScope};
use serde::{Deserialize, Serialize};
use tower::ServiceExt;

use crate::recovery::ReconcileRequest;
use crate::runtime::{MIN_RATE_LIMIT_BPS, NagareRuntime};

const MAX_TORRENT_UPLOAD_BYTES: usize = 10 * 1024 * 1024;
const MAX_MUTATION_BODY_BYTES: usize = 1024 * 1024;
const MAX_OP_ID_BYTES: usize = 128;
const MAX_JSON_REWRITE_BYTES: usize = 4 * 1024 * 1024;

pub const HEADER_TOKEN: &str = "x-nagare-token";
pub const HEADER_INSTANCE: &str = "x-nagare-instance";
pub const HEADER_EXPECTED_HASH: &str = "x-nagare-expected-hash";
pub const HEADER_GENERATION: &str = "x-nagare-generation";
pub const HEADER_OP_ID: &str = "x-nagare-op-id";
pub const HEADER_JOB_ID: &str = "x-nagare-job-id";

#[derive(Clone)]
pub struct AppState {
    pub runtime: Arc<NagareRuntime>,
    pub expected_host: Arc<str>,
}

#[derive(Serialize)]
struct ErrorBody<'a> {
    code: &'a str,
    error: &'a str,
}

fn json_error(status: StatusCode, code: &'static str, msg: &'static str) -> Response {
    (status, Json(ErrorBody { code, error: msg })).into_response()
}

/// Constant-time byte comparison for management token validation.
fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    let max_len = a.len().max(b.len());
    let mut diff = u8::from(a.len() != b.len());
    for i in 0..max_len {
        let x = a.get(i).copied().unwrap_or(0);
        let y = b.get(i).copied().unwrap_or(0);
        diff |= std::hint::black_box(x ^ y);
    }
    std::hint::black_box(diff) == 0
}

fn percent_decode(raw: &str) -> Vec<u8> {
    let bytes = raw.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            b'%' if i + 2 < bytes.len() => {
                if let (Some(hi), Some(lo)) = (hex_val(bytes[i + 1]), hex_val(bytes[i + 2])) {
                    out.push((hi << 4) | lo);
                    i += 3;
                } else {
                    out.push(bytes[i]);
                    i += 1;
                }
            }
            b => {
                out.push(b);
                i += 1;
            }
        }
    }
    out
}

fn hex_val(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn has_query_token(query: Option<&str>, secret_token: &str) -> bool {
    let Some(q) = query else {
        return false;
    };
    for pair in q.split(['&', ';']) {
        if pair.is_empty() {
            continue;
        }
        let (raw_key, raw_val) = match pair.split_once('=') {
            Some((k, v)) => (k, v),
            None => (pair, ""),
        };
        let key_bytes = percent_decode(raw_key);
        let key = String::from_utf8_lossy(&key_bytes)
            .trim()
            .to_ascii_lowercase();
        if matches!(key.as_str(), "token" | "x-nagare-token" | "auth") {
            return true;
        }
        if !secret_token.is_empty() && !raw_val.is_empty() {
            let val_bytes = percent_decode(raw_val);
            let val = String::from_utf8_lossy(&val_bytes);
            if val.contains(secret_token) {
                return true;
            }
        }
    }
    false
}

fn single_header_str<'a>(headers: &'a HeaderMap, name: &str) -> Result<Option<&'a str>, ()> {
    let mut iter = headers.get_all(name).iter();
    let Some(first) = iter.next() else {
        return Ok(None);
    };
    if iter.next().is_some() {
        return Err(());
    }
    first.to_str().map(Some).map_err(|_| ())
}

async fn security_middleware(State(state): State<AppState>, req: Request, next: Next) -> Response {
    // 1. Exact single loopback Host verification.
    let host = match single_header_str(req.headers(), http::header::HOST.as_str()) {
        Ok(Some(h)) => h,
        _ => return json_error(StatusCode::FORBIDDEN, "ERR_FORBIDDEN", "invalid host"),
    };
    if host != state.expected_host.as_ref() {
        return json_error(StatusCode::FORBIDDEN, "ERR_FORBIDDEN", "invalid host");
    }

    // 2. Reject cross-origin requests.
    if req.headers().contains_key(http::header::ORIGIN) {
        return json_error(
            StatusCode::FORBIDDEN,
            "ERR_FORBIDDEN",
            "cross-origin requests are forbidden",
        );
    }
    match single_header_str(req.headers(), "sec-fetch-site") {
        Ok(None) => {}
        Ok(Some(sfs)) if sfs.eq_ignore_ascii_case("none") => {}
        _ => {
            return json_error(
                StatusCode::FORBIDDEN,
                "ERR_FORBIDDEN",
                "cross-site requests are forbidden",
            );
        }
    }

    // 3. Reject credentials supplied via query string (including URL-encoded variants).
    if has_query_token(req.uri().query(), &state.runtime.token) {
        return json_error(
            StatusCode::UNAUTHORIZED,
            "ERR_UNAUTHORIZED",
            "query-string tokens are forbidden",
        );
    }

    // 4. Constant-time single-header token verification.
    let provided = match single_header_str(req.headers(), HEADER_TOKEN) {
        Ok(Some(t)) => t.as_bytes(),
        _ => {
            return json_error(
                StatusCode::UNAUTHORIZED,
                "ERR_UNAUTHORIZED",
                "missing or invalid token",
            );
        }
    };
    if !constant_time_eq(provided, state.runtime.token.as_bytes()) {
        return json_error(
            StatusCode::UNAUTHORIZED,
            "ERR_UNAUTHORIZED",
            "missing or invalid token",
        );
    }

    next.run(req).await
}

pub fn build_router(runtime: Arc<NagareRuntime>, bound_port: u16) -> Router {
    let expected_host: Arc<str> = Arc::from(format!("127.0.0.1:{bound_port}"));
    let state = AppState {
        runtime,
        expected_host,
    };

    Router::new()
        .route("/admin/health", get(h_admin_health))
        .route("/admin/download/reconcile", post(h_admin_reconcile))
        .route("/admin/download/ratelimit", post(h_admin_ratelimit))
        .route("/stream/torrents", get(h_stream_list).post(h_stream_add))
        .route(
            "/stream/torrents/{*rest}",
            get(h_stream_dispatch)
                .head(h_stream_dispatch)
                .post(h_stream_dispatch),
        )
        .route(
            "/download/torrents",
            get(h_download_list).post(h_download_add),
        )
        .route(
            "/download/torrents/{*rest}",
            get(h_download_dispatch).post(h_download_dispatch),
        )
        .fallback(h_not_found)
        .layer(middleware::from_fn_with_state(
            state.clone(),
            security_middleware,
        ))
        .with_state(state)
}

async fn h_not_found() -> Response {
    json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "route not found")
}

async fn h_admin_health(State(state): State<AppState>) -> impl IntoResponse {
    Json(state.runtime.health().await)
}

async fn h_admin_reconcile(
    State(state): State<AppState>,
    Json(req): Json<ReconcileRequest>,
) -> Response {
    if state.runtime.is_shutting_down() {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "ERR_SHUTTING_DOWN",
            "runtime is shutting down",
        );
    }
    if req.instance != state.runtime.instance {
        return json_error(StatusCode::CONFLICT, "ERR_CONFLICT", "instance mismatch");
    }
    let permitted_hashes: HashSet<String> = req
        .permits
        .iter()
        .map(|p| p.infohash.trim().to_ascii_lowercase())
        .collect();
    let permitted_for_runtime = permitted_hashes.clone();
    let rt = Arc::clone(&state.runtime);
    let inspect = tokio::task::spawn_blocking(move || {
        rt.ensure_download_state_locked()?;
        rt.inspect_quarantined_downloads(&permitted_hashes)
    })
    .await;
    let quarantined = match inspect {
        Ok(Ok(count)) => count,
        Ok(Err(err)) => {
            tracing::warn!("failed to inspect persisted download state: {err:#}");
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_PERSISTENCE",
                "persisted download state is unreadable or corrupt",
            );
        }
        Err(_) => {
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_INTERNAL",
                "quarantine inspection task failed",
            );
        }
    };
    let reconcile_res = {
        let mut rec = state.runtime.recovery.lock();
        let res = rec.apply_reconcile(req);
        if res.is_ok() {
            state.runtime.set_permitted_hashes(permitted_for_runtime);
            state.runtime.set_quarantined_count(quarantined);
        }
        res
    };
    match reconcile_res {
        Ok(resp) => (StatusCode::OK, Json(resp)).into_response(),
        Err(err) => {
            let code = err.code();
            let msg = match err {
                crate::recovery::RecoveryError::InstanceMismatch => "instance mismatch",
                crate::recovery::RecoveryError::InvalidPermit(_) => "invalid reconcile permit",
                crate::recovery::RecoveryError::Conflict(_) => "reconcile conflict",
                crate::recovery::RecoveryError::ReconcileRequired => "reconcile required",
                crate::recovery::RecoveryError::GenerationRegression => "generation regression",
                crate::recovery::RecoveryError::OpInFlight => "operation already in flight",
            };
            let status = if code == "ERR_BAD_REQUEST" {
                StatusCode::BAD_REQUEST
            } else {
                StatusCode::CONFLICT
            };
            json_error(status, code, msg)
        }
    }
}

#[derive(Debug, Deserialize)]
struct RateLimitBody {
    download_bps: Option<u64>,
    upload_bps: Option<u64>,
}

fn validate_rate_bps(v: Option<u64>) -> Result<Option<u32>, &'static str> {
    let Some(bps) = v else {
        return Ok(None);
    };
    if bps == 0 {
        return Err("rate limit must be positive or null");
    }
    if bps < u64::from(MIN_RATE_LIMIT_BPS) {
        return Err("rate limit below minimum block quota");
    }
    u32::try_from(bps)
        .map(Some)
        .map_err(|_| "rate limit overflows supported range")
}

async fn h_admin_ratelimit(
    State(state): State<AppState>,
    Json(body): Json<RateLimitBody>,
) -> Response {
    if state.runtime.is_shutting_down() {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "ERR_SHUTTING_DOWN",
            "runtime is shutting down",
        );
    }
    let dl = match validate_rate_bps(body.download_bps) {
        Ok(v) => v,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, "ERR_BAD_REQUEST", msg),
    };
    let ul = match validate_rate_bps(body.upload_bps) {
        Ok(v) => v,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, "ERR_BAD_REQUEST", msg),
    };

    state.runtime.apply_download_ratelimit(dl, ul).await;
    (StatusCode::OK, Json(serde_json::json!({}))).into_response()
}

async fn h_stream_list(State(state): State<AppState>, req: Request) -> Response {
    let Some(api) = state.runtime.stream_api_if_ready().await else {
        return (StatusCode::OK, Json(serde_json::json!({"torrents": []}))).into_response();
    };
    forward_to_librqbit(api, RestrictedApiScope::Stream, "/torrents", req, true).await
}

async fn h_download_list(State(state): State<AppState>, req: Request) -> Response {
    if let Err(resp) = ensure_download_reconciled(&state) {
        return resp;
    }
    let Some(api) = state.runtime.download_api_if_ready().await else {
        return (StatusCode::OK, Json(serde_json::json!({"torrents": []}))).into_response();
    };
    forward_to_librqbit(api, RestrictedApiScope::Download, "/torrents", req, true).await
}

async fn h_stream_add(State(state): State<AppState>, req: Request) -> Response {
    if state.runtime.is_shutting_down() {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "ERR_SHUTTING_DOWN",
            "runtime is shutting down",
        );
    }
    let req = match validate_add_request(req).await {
        Ok(r) => r,
        Err(resp) => return resp,
    };
    let req = if !is_list_only_query(&req) {
        match append_internal_query_params(req, &[("overwrite", "true")]) {
            Ok(r) => r,
            Err(resp) => return resp,
        }
    } else {
        req
    };
    let api = match state.runtime.ensure_stream_api().await {
        Ok(a) => a,
        Err(_) => {
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_INTERNAL",
                "failed to start stream session",
            );
        }
    };
    forward_to_librqbit(api, RestrictedApiScope::Stream, "/torrents", req, true).await
}

async fn h_download_add(State(state): State<AppState>, req: Request) -> Response {
    if let Err(resp) = ensure_download_reconciled(&state) {
        return resp;
    }
    if state.runtime.is_shutting_down() {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "ERR_SHUTTING_DOWN",
            "runtime is shutting down",
        );
    }
    let req = match validate_add_request(req).await {
        Ok(r) => r,
        Err(resp) => return resp,
    };
    let req = if !is_list_only_query(&req) {
        let Some(jid) = (match validate_job_id_header(req.headers()) {
            Ok(v) => v,
            Err(resp) => return resp,
        }) else {
            return json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "missing job id header",
            );
        };
        let rt = Arc::clone(&state.runtime);
        let jid_check = jid.clone();
        let dir_res =
            tokio::task::spawn_blocking(move || rt.ensure_job_payload_dir(&jid_check)).await;
        match dir_res {
            Ok(Ok(_)) => {}
            Ok(Err(_)) | Err(_) => {
                return json_error(
                    StatusCode::BAD_REQUEST,
                    "ERR_BAD_REQUEST",
                    "invalid or unsafe staging directory",
                );
            }
        }
        match append_internal_query_params(
            req,
            &[
                ("sub_folder", &format!("{jid}/payload")),
                ("overwrite", "true"),
            ],
        ) {
            Ok(r) => r,
            Err(resp) => return resp,
        }
    } else {
        req
    };
    let api = match state.runtime.ensure_download_api().await {
        Ok(a) => a,
        Err(_) => {
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_INTERNAL",
                "failed to start download session",
            );
        }
    };
    forward_to_librqbit(api, RestrictedApiScope::Download, "/torrents", req, true).await
}

#[allow(clippy::result_large_err)]
fn validate_job_id_header(headers: &HeaderMap) -> Result<Option<String>, Response> {
    let val = match single_header_str(headers, HEADER_JOB_ID) {
        Ok(Some(v)) => v,
        Ok(None) => return Ok(None),
        Err(()) => {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "invalid job id header",
            ));
        }
    };
    if !crate::recovery::is_valid_job_id(val) {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "invalid job id header",
        ));
    }
    Ok(Some(val.to_string()))
}

fn is_list_only_query(req: &Request) -> bool {
    let Some(raw_q) = req.uri().query() else {
        return false;
    };
    for pair in raw_q.split('&') {
        if let Some((raw_k, raw_v)) = pair.split_once('=') {
            let k = String::from_utf8_lossy(&percent_decode(raw_k)).into_owned();
            if k == "list_only" {
                let v = String::from_utf8_lossy(&percent_decode(raw_v)).into_owned();
                return v == "true";
            }
        }
    }
    false
}

#[allow(clippy::result_large_err)]
fn append_internal_query_params(
    mut req: Request,
    params: &[(&str, &str)],
) -> Result<Request, Response> {
    if params.is_empty() {
        return Ok(req);
    }
    let path = req.uri().path().to_string();
    let extra = params
        .iter()
        .map(|(k, v)| format!("{k}={v}"))
        .collect::<Vec<_>>()
        .join("&");
    let new_pq = match req.uri().query() {
        Some(q) if !q.is_empty() => format!("{path}?{q}&{extra}"),
        _ => format!("{path}?{extra}"),
    };
    let uri = http::Uri::builder()
        .path_and_query(new_pq)
        .build()
        .map_err(|_| {
            json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_INTERNAL",
                "failed to build torrent add uri",
            )
        })?;
    *req.uri_mut() = uri;
    Ok(req)
}

fn parse_allowlisted_subpath(
    scope: &str,
    method: &http::Method,
    rest: &str,
) -> Option<&'static str> {
    let parts: Vec<&str> = rest.split('/').collect();
    let id = parts.first().copied()?;
    let valid_id = (!id.is_empty() && id.bytes().all(|b| b.is_ascii_digit()))
        || crate::recovery::is_valid_infohash(id);
    if !valid_id {
        return None;
    }

    match (parts.len(), method.as_str()) {
        (1, "GET") => Some("details"),
        (2, "GET") if matches!(parts[1], "metadata" | "haves") => Some("read"),
        (3, "GET") if parts[1] == "stats" && parts[2] == "v1" => Some("stats"),
        (2, "POST") if matches!(parts[1], "pause" | "start" | "update_only_files") => {
            Some(match parts[1] {
                "pause" => "pause",
                "start" => "start",
                _ => "update_only_files",
            })
        }
        (2, "POST") if scope == "stream" && parts[1] == "delete" => Some("delete"),
        (2, "POST") if scope == "download" && parts[1] == "forget" => Some("forget"),
        (3, "GET" | "HEAD")
            if scope == "stream"
                && parts[1] == "stream"
                && !parts[2].is_empty()
                && parts[2].bytes().all(|b| b.is_ascii_digit()) =>
        {
            Some("stream")
        }
        _ => None,
    }
}

async fn h_stream_dispatch(
    State(state): State<AppState>,
    Path(rest): Path<String>,
    req: Request,
) -> Response {
    let Some(op) = parse_allowlisted_subpath("stream", req.method(), &rest) else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "route not found");
    };
    let sub_path = format!("/torrents/{rest}");
    let id_str = rest.split('/').next().unwrap_or("");
    if req.method() == http::Method::POST {
        return dispatch_mutation(
            &state,
            "stream",
            RestrictedApiScope::Stream,
            id_str,
            op,
            req,
        )
        .await;
    }

    let Some(api) = state.runtime.stream_api_if_ready().await else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found");
    };
    let sanitize_json = op == "details";
    forward_to_librqbit(
        api,
        RestrictedApiScope::Stream,
        &sub_path,
        req,
        sanitize_json,
    )
    .await
}

async fn h_download_dispatch(
    State(state): State<AppState>,
    Path(rest): Path<String>,
    req: Request,
) -> Response {
    if let Err(resp) = ensure_download_reconciled(&state) {
        return resp;
    }
    let Some(op) = parse_allowlisted_subpath("download", req.method(), &rest) else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "route not found");
    };
    let sub_path = format!("/torrents/{rest}");
    let id_str = rest.split('/').next().unwrap_or("");
    if req.method() == http::Method::POST {
        return dispatch_mutation(
            &state,
            "download",
            RestrictedApiScope::Download,
            id_str,
            op,
            req,
        )
        .await;
    }

    let Some(api) = state.runtime.download_api_if_ready().await else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found");
    };
    let sanitize_json = op == "details";
    forward_to_librqbit(
        api,
        RestrictedApiScope::Download,
        &sub_path,
        req,
        sanitize_json,
    )
    .await
}

async fn dispatch_mutation(
    state: &AppState,
    scope: &str,
    api_scope: RestrictedApiScope,
    id_str: &str,
    operation: &str,
    req: Request,
) -> Response {
    if state.runtime.is_shutting_down() {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "ERR_SHUTTING_DOWN",
            "runtime is shutting down",
        );
    }
    let headers = req.headers();
    if let Err(resp) = validate_instance_header(headers, &state.runtime.instance) {
        return resp;
    }
    let expected_hash = match parse_optional_hash(headers) {
        Ok(h) => h,
        Err(resp) => return resp,
    };
    let generation = match parse_optional_generation(headers) {
        Ok(g) => g,
        Err(resp) => return resp,
    };
    let op_id = match parse_optional_op_id(headers) {
        Ok(o) => o,
        Err(resp) => return resp,
    };

    let (checked_req, selected_files) = if operation == "update_only_files" {
        match validate_update_only_files_body(req).await {
            Ok((r, files)) => (r, Some(files)),
            Err(resp) => return resp,
        }
    } else {
        (req, None)
    };

    let api = match api_scope {
        RestrictedApiScope::Stream => state.runtime.stream_api_if_ready().await,
        RestrictedApiScope::Download => state.runtime.download_api_if_ready().await,
    };
    let is_download_forget = api_scope == RestrictedApiScope::Download && operation == "forget";
    let loaded_details = api.as_ref().and_then(|a| {
        let tid = librqbit::api::TorrentIdOrHash::parse(id_str).ok()?;
        a.api_torrent_details(tid).ok()
    });

    // Unloaded download forget (including when the download session has not yet opened):
    // clean matching persisted entries directly by canonical 40-hex infohash so dirty-boot
    // clean_marker recovery and quarantined_count stay consistent.
    if is_download_forget && loaded_details.is_none() {
        if !crate::recovery::is_valid_infohash(id_str) {
            return if api.is_none() {
                json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found")
            } else if librqbit::api::TorrentIdOrHash::parse(id_str).is_err() {
                json_error(
                    StatusCode::BAD_REQUEST,
                    "ERR_BAD_REQUEST",
                    "invalid torrent id",
                )
            } else {
                json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found")
            };
        }
        let canonical_hash = id_str.to_ascii_lowercase();
        if let Some(expected) = expected_hash.as_deref()
            && canonical_hash != expected
        {
            return json_error(
                StatusCode::CONFLICT,
                "ERR_CONFLICT",
                "target torrent infohash does not match expected hash",
            );
        }
        let begin_res = state.runtime.recovery.lock().begin_mutation(
            scope,
            &canonical_hash,
            generation,
            op_id.as_deref(),
            operation,
        );
        match begin_res {
            Ok(true) => {
                return (StatusCode::OK, Json(serde_json::json!({}))).into_response();
            }
            Ok(false) => {}
            Err(err) => {
                let msg = match err {
                    crate::recovery::RecoveryError::OpInFlight => "operation already in flight",
                    _ => "stale generation",
                };
                return json_error(StatusCode::CONFLICT, err.code(), msg);
            }
        }
        let forget_res = state
            .runtime
            .forget_persisted_download_by_hash(&canonical_hash)
            .await;
        return match forget_res {
            Ok(n) if n > 0 => {
                state.runtime.recovery.lock().finish_mutation(
                    scope,
                    &canonical_hash,
                    generation,
                    op_id.as_deref(),
                    operation,
                    true,
                );
                (StatusCode::OK, Json(serde_json::json!({}))).into_response()
            }
            Ok(_) => {
                state.runtime.recovery.lock().finish_mutation(
                    scope,
                    &canonical_hash,
                    generation,
                    op_id.as_deref(),
                    operation,
                    false,
                );
                json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found")
            }
            Err(err) => {
                tracing::warn!(info_hash = %canonical_hash, "failed to forget persisted download: {err:#}");
                state.runtime.recovery.lock().finish_mutation(
                    scope,
                    &canonical_hash,
                    generation,
                    op_id.as_deref(),
                    operation,
                    false,
                );
                json_error(
                    StatusCode::INTERNAL_SERVER_ERROR,
                    "ERR_PERSISTENCE",
                    "failed to delete persisted download entry",
                )
            }
        };
    }

    let Some(api) = api else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found");
    };

    if librqbit::api::TorrentIdOrHash::parse(id_str).is_err() {
        return json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "invalid torrent id",
        );
    }
    let Some(details) = loaded_details else {
        return json_error(StatusCode::NOT_FOUND, "ERR_NOT_FOUND", "torrent not found");
    };
    let canonical_hash = details.info_hash.to_ascii_lowercase();
    if let Some(expected) = expected_hash.as_deref()
        && canonical_hash != expected
    {
        return json_error(
            StatusCode::CONFLICT,
            "ERR_CONFLICT",
            "target torrent infohash does not match expected hash",
        );
    }
    if let Some(indices) = selected_files.as_deref() {
        let Some(files) = details.files.as_ref() else {
            return json_error(
                StatusCode::CONFLICT,
                "ERR_CONFLICT",
                "torrent file list unavailable",
            );
        };
        if indices.iter().any(|&idx| idx >= files.len()) {
            return json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "file index out of range",
            );
        }
    }

    let begin_res = state.runtime.recovery.lock().begin_mutation(
        scope,
        &canonical_hash,
        generation,
        op_id.as_deref(),
        operation,
    );
    match begin_res {
        Ok(true) => {
            return (StatusCode::OK, Json(serde_json::json!({}))).into_response();
        }
        Ok(false) => {}
        Err(err) => {
            let msg = match err {
                crate::recovery::RecoveryError::OpInFlight => "operation already in flight",
                _ => "stale generation",
            };
            return json_error(StatusCode::CONFLICT, err.code(), msg);
        }
    }

    // Rewrite numeric ID to the verified canonical infohash to eliminate ID-reuse TOCTOU.
    let canonical_path = format!("/torrents/{canonical_hash}/{operation}");
    let resp = forward_to_librqbit(api, api_scope, &canonical_path, checked_req, true).await;
    let succeeded = resp.status().is_success();
    if succeeded && is_download_forget {
        // Also remove any duplicate orphaned persisted records for the same infohash.
        if let Err(err) = state
            .runtime
            .forget_persisted_download_by_hash(&canonical_hash)
            .await
        {
            tracing::warn!(info_hash = %canonical_hash, "failed to clean duplicate persisted download entries: {err:#}");
            state.runtime.recovery.lock().finish_mutation(
                scope,
                &canonical_hash,
                generation,
                op_id.as_deref(),
                operation,
                false,
            );
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_PERSISTENCE",
                "failed to delete persisted download entry",
            );
        }
    }
    state.runtime.recovery.lock().finish_mutation(
        scope,
        &canonical_hash,
        generation,
        op_id.as_deref(),
        operation,
        succeeded,
    );
    resp
}

#[allow(clippy::result_large_err)]
fn ensure_download_reconciled(state: &AppState) -> Result<(), Response> {
    if state.runtime.recovery.lock().is_reconciled() {
        return Ok(());
    }
    Err(json_error(
        StatusCode::CONFLICT,
        "ERR_RECONCILE_REQUIRED",
        "download reconcile required",
    ))
}

#[allow(clippy::result_large_err)]
async fn validate_add_request(req: Request) -> Result<Request, Response> {
    let mut seen_keys = HashSet::new();
    let mut is_url_true = false;
    if let Some(raw_q) = req.uri().query() {
        for pair in raw_q.split('&') {
            if pair.is_empty() {
                continue;
            }
            let (raw_k, raw_v) = match pair.split_once('=') {
                Some((k, v)) => (k, v),
                None => (pair, ""),
            };
            let key_bytes = percent_decode(raw_k);
            let key = String::from_utf8_lossy(&key_bytes).into_owned();
            if !matches!(key.as_str(), "is_url" | "list_only" | "only_files") {
                return Err(json_error(
                    StatusCode::BAD_REQUEST,
                    "ERR_BAD_REQUEST",
                    "unsupported torrent add query parameter",
                ));
            }
            if !seen_keys.insert(key.clone()) {
                return Err(json_error(
                    StatusCode::BAD_REQUEST,
                    "ERR_BAD_REQUEST",
                    "duplicate query parameter",
                ));
            }
            let val_bytes = percent_decode(raw_v);
            let val = String::from_utf8_lossy(&val_bytes);
            if key == "is_url" {
                match val.as_ref() {
                    "true" => is_url_true = true,
                    "false" => {}
                    _ => {
                        return Err(json_error(
                            StatusCode::BAD_REQUEST,
                            "ERR_BAD_REQUEST",
                            "invalid is_url value",
                        ));
                    }
                }
            } else if key == "list_only" && !matches!(val.as_ref(), "true" | "false") {
                return Err(json_error(
                    StatusCode::BAD_REQUEST,
                    "ERR_BAD_REQUEST",
                    "invalid list_only value",
                ));
            } else if key == "only_files" {
                let mut seen = HashSet::new();
                for part in val.split(',') {
                    let Ok(idx) = part.parse::<usize>() else {
                        return Err(json_error(
                            StatusCode::BAD_REQUEST,
                            "ERR_BAD_REQUEST",
                            "invalid only_files entry",
                        ));
                    };
                    if !seen.insert(idx) {
                        return Err(json_error(
                            StatusCode::BAD_REQUEST,
                            "ERR_BAD_REQUEST",
                            "duplicate file index in only_files",
                        ));
                    }
                }
                if seen.is_empty() {
                    return Err(json_error(
                        StatusCode::BAD_REQUEST,
                        "ERR_BAD_REQUEST",
                        "only_files must not be empty",
                    ));
                }
            }
        }
    }

    let (parts, body) = req.into_parts();
    let bytes = to_bytes(body, MAX_TORRENT_UPLOAD_BYTES)
        .await
        .map_err(|_| {
            json_error(
                StatusCode::PAYLOAD_TOO_LARGE,
                "ERR_PAYLOAD_TOO_LARGE",
                "torrent payload too large",
            )
        })?;
    if bytes.is_empty() {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "empty torrent payload",
        ));
    }

    // Disallow remote http/https fetching inside the Rust runtime; Go owns remote fetches.
    // Require strict lowercase `magnet:?` prefix without leading whitespace so librqbit
    // never falls through to `unsupported URL` errors that echo raw magnet text.
    if let Ok(text) = std::str::from_utf8(&bytes) {
        let lower_trimmed = text.trim_start().to_ascii_lowercase();
        if lower_trimmed.starts_with("http://") || lower_trimmed.starts_with("https://") {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "remote torrent URLs are forbidden; pass magnet or torrent bytes",
            ));
        }
        if is_url_true && !text.starts_with("magnet:?") {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "only canonical magnet URIs are permitted when is_url=true",
            ));
        }
    } else if is_url_true {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "invalid utf-8 magnet URI",
        ));
    }

    Ok(Request::from_parts(parts, Body::from(bytes)))
}

#[allow(clippy::result_large_err)]
fn validate_instance_header(headers: &HeaderMap, expected: &str) -> Result<(), Response> {
    let val = match single_header_str(headers, HEADER_INSTANCE) {
        Ok(Some(v)) => v,
        Ok(None) => return Ok(()),
        Err(()) => {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "invalid instance header",
            ));
        }
    };
    if val != expected {
        return Err(json_error(
            StatusCode::CONFLICT,
            "ERR_INSTANCE_MISMATCH",
            "instance mismatch",
        ));
    }
    Ok(())
}

#[allow(clippy::result_large_err)]
fn parse_optional_hash(headers: &HeaderMap) -> Result<Option<String>, Response> {
    let raw = match single_header_str(headers, HEADER_EXPECTED_HASH) {
        Ok(Some(v)) => v,
        Ok(None) => return Ok(None),
        Err(()) => {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "invalid expected hash header",
            ));
        }
    };
    let val = raw.trim().to_ascii_lowercase();
    if !crate::recovery::is_valid_infohash(&val) {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "invalid expected hash header",
        ));
    }
    Ok(Some(val))
}

#[allow(clippy::result_large_err)]
fn parse_optional_generation(headers: &HeaderMap) -> Result<Option<u64>, Response> {
    let raw = match single_header_str(headers, HEADER_GENERATION) {
        Ok(Some(v)) => v,
        Ok(None) => return Ok(None),
        Err(()) => {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "invalid generation header",
            ));
        }
    };
    let val = raw.trim();
    match val.parse::<u64>() {
        Ok(n) if n > 0 => Ok(Some(n)),
        _ => Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "generation header must be a positive integer",
        )),
    }
}

#[allow(clippy::result_large_err)]
fn parse_optional_op_id(headers: &HeaderMap) -> Result<Option<String>, Response> {
    let raw = match single_header_str(headers, HEADER_OP_ID) {
        Ok(Some(v)) => v,
        Ok(None) => return Ok(None),
        Err(()) => {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "invalid op-id header",
            ));
        }
    };
    let val = raw.trim();
    if val.len() > MAX_OP_ID_BYTES {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "op-id header too long",
        ));
    }
    if val.is_empty() {
        return Ok(None);
    }
    Ok(Some(val.to_owned()))
}

async fn validate_update_only_files_body(req: Request) -> Result<(Request, Vec<usize>), Response> {
    #[derive(Deserialize)]
    struct Payload {
        only_files: Vec<usize>,
    }

    let (parts, body) = req.into_parts();
    let bytes = to_bytes(body, MAX_MUTATION_BODY_BYTES).await.map_err(|_| {
        json_error(
            StatusCode::PAYLOAD_TOO_LARGE,
            "ERR_BAD_REQUEST",
            "request body too large",
        )
    })?;
    let parsed: Payload = serde_json::from_slice(&bytes).map_err(|_| {
        json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "invalid only_files payload",
        )
    })?;
    if parsed.only_files.is_empty() {
        return Err(json_error(
            StatusCode::BAD_REQUEST,
            "ERR_BAD_REQUEST",
            "only_files must not be empty",
        ));
    }
    let mut seen = HashSet::with_capacity(parsed.only_files.len());
    for &idx in &parsed.only_files {
        if !seen.insert(idx) {
            return Err(json_error(
                StatusCode::BAD_REQUEST,
                "ERR_BAD_REQUEST",
                "duplicate file index in only_files",
            ));
        }
    }
    Ok((
        Request::from_parts(parts, Body::from(bytes)),
        parsed.only_files,
    ))
}

fn strip_output_folders(value: &mut serde_json::Value) {
    match value {
        serde_json::Value::Object(map) => {
            map.remove("output_folder");
            for v in map.values_mut() {
                strip_output_folders(v);
            }
        }
        serde_json::Value::Array(arr) => {
            for v in arr {
                strip_output_folders(v);
            }
        }
        _ => {}
    }
}

fn static_error_for_status(status: StatusCode) -> (&'static str, &'static str) {
    match status {
        StatusCode::BAD_REQUEST => ("ERR_BAD_REQUEST", "bad request"),
        StatusCode::UNAUTHORIZED => ("ERR_UNAUTHORIZED", "unauthorized"),
        StatusCode::FORBIDDEN => ("ERR_FORBIDDEN", "forbidden"),
        StatusCode::NOT_FOUND => ("ERR_NOT_FOUND", "not found"),
        StatusCode::CONFLICT => ("ERR_CONFLICT", "conflict"),
        StatusCode::PAYLOAD_TOO_LARGE => ("ERR_PAYLOAD_TOO_LARGE", "payload too large"),
        StatusCode::SERVICE_UNAVAILABLE => ("ERR_SHUTTING_DOWN", "service unavailable"),
        _ => ("ERR_INTERNAL", "upstream request failed"),
    }
}

async fn forward_to_librqbit(
    api: librqbit::api::Api,
    scope: RestrictedApiScope,
    sub_path: &str,
    req: Request,
    sanitize_json: bool,
) -> Response {
    let inner = HttpApi::new(
        api,
        Some(HttpApiOptions {
            max_upload_body_size: Some(MAX_TORRENT_UPLOAD_BYTES),
            ..Default::default()
        }),
    )
    .make_restricted_router(scope);

    let (mut parts, body) = req.into_parts();
    // Drop outer Axum path-matching extensions so inner librqbit extractors
    // only see the rewritten URI's route parameters.
    parts.extensions.clear();
    let new_pq = match parts.uri.query() {
        Some(q) => format!("{sub_path}?{q}"),
        None => sub_path.to_owned(),
    };
    let Ok(new_uri) = new_pq.parse::<http::Uri>() else {
        return json_error(StatusCode::BAD_REQUEST, "ERR_BAD_REQUEST", "invalid URI");
    };
    parts.uri = new_uri;
    let inner_req = Request::from_parts(parts, body);

    let resp = match inner.oneshot(inner_req).await {
        Ok(resp) => resp,
        Err(_) => {
            return json_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "ERR_INTERNAL",
                "internal router error",
            );
        }
    };

    let status = resp.status();
    if !status.is_success() && status != StatusCode::RANGE_NOT_SATISFIABLE {
        if let Ok(bytes) = to_bytes(resp.into_body(), MAX_JSON_REWRITE_BYTES).await
            && let Ok(json) = serde_json::from_slice::<serde_json::Value>(&bytes)
        {
            match json.get("error_kind").and_then(|v| v.as_str()) {
                Some("fd_limit") => {
                    return json_error(
                        StatusCode::SERVICE_UNAVAILABLE,
                        "ERR_FD_LIMIT",
                        "open file descriptor budget exhausted",
                    );
                }
                Some("disk_full") => {
                    return json_error(
                        StatusCode::INSUFFICIENT_STORAGE,
                        "ERR_DISK_FULL",
                        "storage space exhausted",
                    );
                }
                _ => {}
            }
        }
        let (code, msg) = static_error_for_status(status);
        return json_error(status, code, msg);
    }

    if sanitize_json
        && resp
            .headers()
            .get(http::header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|ct| ct.contains("application/json"))
    {
        let (resp_parts, resp_body) = resp.into_parts();
        if let Ok(bytes) = to_bytes(resp_body, MAX_JSON_REWRITE_BYTES).await
            && let Ok(mut json) = serde_json::from_slice::<serde_json::Value>(&bytes)
        {
            strip_output_folders(&mut json);
            let mut out = (resp_parts.status, Json(json)).into_response();
            if let Some(ct) = resp_parts.headers.get(http::header::CONTENT_TYPE) {
                out.headers_mut()
                    .insert(http::header::CONTENT_TYPE, ct.clone());
            }
            return out;
        }
        return json_error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "ERR_INTERNAL",
            "failed to sanitize response",
        );
    }

    resp
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::PROTOCOL_VERSION;
    use crate::runtime::StartupConfig;
    use tokio::net::TcpListener;

    fn test_runtime(tmp: &std::path::Path) -> Arc<NagareRuntime> {
        let cfg = StartupConfig {
            protocol: PROTOCOL_VERSION,
            instance: "inst-routes-test".to_owned(),
            token: "t".repeat(64),
            stream_dir: tmp
                .join("cache/rqbit-v2/stream/boot-1")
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
            fd_limit: None,
        };
        NagareRuntime::new(cfg).unwrap()
    }

    async fn spawn_server(
        tmp: &std::path::Path,
    ) -> (Arc<NagareRuntime>, String, tokio::task::JoinHandle<()>) {
        let rt = test_runtime(tmp);
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let app = build_router(Arc::clone(&rt), addr.port());
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (rt, format!("http://{addr}"), handle)
    }

    /// Minimal SHA-1 (FIPS 180-4) for generating synthetic `.torrent` fixtures in tests.
    fn sha1_digest(data: &[u8]) -> [u8; 20] {
        let mut h0: u32 = 0x6745_2301;
        let mut h1: u32 = 0xefcd_ab89;
        let mut h2: u32 = 0x98ba_dcfe;
        let mut h3: u32 = 0x1032_5476;
        let mut h4: u32 = 0xc3d2_e1f0;

        let bit_len = (data.len() as u64) * 8;
        let mut msg = data.to_vec();
        msg.push(0x80);
        while (msg.len() % 64) != 56 {
            msg.push(0);
        }
        msg.extend_from_slice(&bit_len.to_be_bytes());

        for chunk in msg.as_chunks::<64>().0 {
            let mut w = [0u32; 80];
            for (i, slot) in w[..16].iter_mut().enumerate() {
                *slot = u32::from_be_bytes([
                    chunk[i * 4],
                    chunk[i * 4 + 1],
                    chunk[i * 4 + 2],
                    chunk[i * 4 + 3],
                ]);
            }
            for i in 16..80 {
                w[i] = (w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16]).rotate_left(1);
            }
            let (mut a, mut b, mut c, mut d, mut e) = (h0, h1, h2, h3, h4);
            for (i, &wi) in w.iter().enumerate() {
                let (f, k) = match i {
                    0..=19 => ((b & c) | ((!b) & d), 0x5a82_7999u32),
                    20..=39 => (b ^ c ^ d, 0x6ed9_eba1u32),
                    40..=59 => ((b & c) | (b & d) | (c & d), 0x8f1b_bcdcu32),
                    _ => (b ^ c ^ d, 0xca62_c1d6u32),
                };
                let temp = a
                    .rotate_left(5)
                    .wrapping_add(f)
                    .wrapping_add(e)
                    .wrapping_add(k)
                    .wrapping_add(wi);
                e = d;
                d = c;
                c = b.rotate_left(30);
                b = a;
                a = temp;
            }
            h0 = h0.wrapping_add(a);
            h1 = h1.wrapping_add(b);
            h2 = h2.wrapping_add(c);
            h3 = h3.wrapping_add(d);
            h4 = h4.wrapping_add(e);
        }

        let mut out = [0u8; 20];
        out[0..4].copy_from_slice(&h0.to_be_bytes());
        out[4..8].copy_from_slice(&h1.to_be_bytes());
        out[8..12].copy_from_slice(&h2.to_be_bytes());
        out[12..16].copy_from_slice(&h3.to_be_bytes());
        out[16..20].copy_from_slice(&h4.to_be_bytes());
        out
    }

    /// Build a minimal valid single-file v1 `.torrent` payload in memory.
    fn make_torrent_bytes(name: &str, fill: u8) -> Vec<u8> {
        let piece_len: usize = 16 * 1024;
        let data = vec![fill; piece_len];
        let digest = sha1_digest(&data);

        let mut info = Vec::new();
        info.extend_from_slice(b"d6:lengthi16384e4:name");
        info.extend_from_slice(format!("{}:{name}", name.len()).as_bytes());
        info.extend_from_slice(b"12:piece lengthi16384e6:pieces20:");
        info.extend_from_slice(&digest);
        info.push(b'e');

        let mut out = Vec::new();
        out.extend_from_slice(b"d4:info");
        out.extend_from_slice(&info);
        out.push(b'e');
        out
    }

    #[tokio::test]
    async fn security_middleware_blocks_bad_auth_host_origin_and_query_token() {
        let tmp = tempfile::tempdir().unwrap();
        let (rt, base, task) = spawn_server(tmp.path()).await;
        let client = reqwest::Client::new();

        // Missing token -> 401
        let r = client
            .get(format!("{base}/admin/health"))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::UNAUTHORIZED);

        // Wrong token -> 401
        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, "wrong")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::UNAUTHORIZED);

        // Query token -> 401 even if header is valid
        let r = client
            .get(format!("{base}/admin/health?token={}", rt.token))
            .header(HEADER_TOKEN, &rt.token)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::UNAUTHORIZED);

        // Bad Host -> 403
        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &rt.token)
            .header(http::header::HOST, "evil.example:80")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::FORBIDDEN);

        // Origin header -> 403
        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &rt.token)
            .header(http::header::ORIGIN, "http://evil.example")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::FORBIDDEN);

        // Sec-Fetch-Site: cross-site or duplicate -> 403
        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &rt.token)
            .header("sec-fetch-site", "cross-site")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::FORBIDDEN);

        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &rt.token)
            .header("sec-fetch-site", "none")
            .header("sec-fetch-site", "cross-site")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::FORBIDDEN);

        // Encoded query token and raw secret in query value -> 401
        for bad_q in [
            format!("/admin/health?%74oken={}", rt.token),
            format!("/admin/health?x%2dnagare%2dtoken={}", rt.token),
            format!("/admin/health?foo={}", rt.token),
            format!("/admin/health?a=1;auth={}", rt.token),
        ] {
            let r = client
                .get(format!("{base}{bad_q}"))
                .header(HEADER_TOKEN, &rt.token)
                .send()
                .await
                .unwrap();
            assert_eq!(r.status(), StatusCode::UNAUTHORIZED, "must reject {bad_q}");
        }

        // Valid request -> 200 and no secrets/paths leaked
        let r = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &rt.token)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::OK);
        let text = r.text().await.unwrap();
        assert!(!text.contains(&rt.token));
        assert!(!text.contains(&tmp.path().to_string_lossy().to_string()));
        assert!(text.contains("\"idle\""));

        task.abort();
        rt.shutdown().await;
    }

    #[tokio::test]
    async fn allowlist_reconcile_ratelimit_and_scope_isolation() {
        let tmp = tempfile::tempdir().unwrap();
        let (rt, base, task) = spawn_server(tmp.path()).await;
        let client = reqwest::Client::new();
        let tok = rt.token.clone();

        // Unlisted routes return 404
        for (method, path) in [
            ("GET", "/"),
            ("GET", "/stats"),
            ("GET", "/web"),
            ("GET", "/metrics"),
            ("POST", "/torrents/create"),
            ("GET", "/stream/torrents/0/stats"),
            ("POST", "/stream/torrents/0/forget"),
            ("POST", "/download/torrents/0/delete"),
        ] {
            let req = match method {
                "POST" => client.post(format!("{base}{path}")),
                _ => client.get(format!("{base}{path}")),
            };
            let status = req
                .header(HEADER_TOKEN, &tok)
                .send()
                .await
                .unwrap()
                .status();
            // Download routes before reconcile return 409; after reconcile /download/.../delete returns 404.
            if path.starts_with("/download/") {
                assert_eq!(
                    status,
                    StatusCode::CONFLICT,
                    "{method} {path} should require reconcile"
                );
            } else {
                assert_eq!(status, StatusCode::NOT_FOUND, "{method} {path} must be 404");
            }
        }

        // Empty reconcile unlocks download scope
        let r = client
            .post(format!("{base}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({ "instance": rt.instance, "permits": [] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::OK);

        // Now download /delete is strictly 404
        let r = client
            .post(format!("{base}/download/torrents/0/delete"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::NOT_FOUND);

        // Rate limit validation
        for bad in [
            serde_json::json!({ "download_bps": 0, "upload_bps": null }),
            serde_json::json!({ "download_bps": 1024, "upload_bps": null }),
            serde_json::json!({ "download_bps": (u32::MAX as u64) + 1, "upload_bps": null }),
        ] {
            let r = client
                .post(format!("{base}/admin/download/ratelimit"))
                .header(HEADER_TOKEN, &tok)
                .json(&bad)
                .send()
                .await
                .unwrap();
            assert_eq!(
                r.status(),
                StatusCode::BAD_REQUEST,
                "expected 400 for {bad}"
            );
        }
        let r = client
            .post(format!("{base}/admin/download/ratelimit"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({ "download_bps": 65536, "upload_bps": null }))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::OK);

        // Reject non-allowlisted query params, uppercase magnets, and remote URLs on add
        for (qs, body) in [
            (
                "output_folder=/tmp",
                "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            ),
            (
                "initial_peers=127.0.0.1:9999",
                "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            ),
            (
                "only_files_regex=.*",
                "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            ),
            ("is_url=true", "https://example.com/a.torrent"),
            (
                "is_url=true",
                "MAGNET:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            ),
            (
                "is_url=true",
                " magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            ),
        ] {
            let r = client
                .post(format!("{base}/stream/torrents?{qs}"))
                .header(HEADER_TOKEN, &tok)
                .body(body)
                .send()
                .await
                .unwrap();
            assert_eq!(
                r.status(),
                StatusCode::BAD_REQUEST,
                "must reject {qs} / {body}"
            );
            let text = r.text().await.unwrap();
            assert!(
                !text.contains("0123456789abcdef"),
                "error must not echo raw magnet"
            );
        }

        // Reject empty and duplicate only_files
        for bad_body in [
            serde_json::json!({ "only_files": [] }),
            serde_json::json!({ "only_files": [0, 0] }),
        ] {
            let r = client
                .post(format!("{base}/stream/torrents/0/update_only_files"))
                .header(HEADER_TOKEN, &tok)
                .json(&bad_body)
                .send()
                .await
                .unwrap();
            assert_eq!(r.status(), StatusCode::BAD_REQUEST);
        }

        // Stale instance header rejected
        let r = client
            .post(format!("{base}/stream/torrents/0/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_INSTANCE, "stale-inst")
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::CONFLICT);

        // Add distinct torrents to stream and download scopes; both get numeric ID 0 without collision.
        let t_stream = make_torrent_bytes("stream_only.bin", 0x11);
        let t_dl = make_torrent_bytes("download_only.bin", 0x22);

        let s_add: serde_json::Value = client
            .post(format!("{base}/stream/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(t_stream)
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        let d_add: serde_json::Value = client
            .post(format!("{base}/download/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_JOB_ID, "job-scope-test")
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(t_dl)
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();

        assert_eq!(s_add["id"], 0);
        assert_eq!(d_add["id"], 0);
        assert_ne!(s_add["details"]["info_hash"], d_add["details"]["info_hash"]);

        let s_det_resp = client
            .get(format!("{base}/stream/torrents/0"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap();
        let s_det_status = s_det_resp.status();
        let s_det_text = s_det_resp.text().await.unwrap();
        assert_eq!(
            s_det_status,
            StatusCode::OK,
            "GET /stream/torrents/0 body={s_det_text:?}"
        );
        let s_det: serde_json::Value = serde_json::from_str(&s_det_text).unwrap();
        let d_det_resp = client
            .get(format!("{base}/download/torrents/0"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap();
        let d_det_status = d_det_resp.status();
        let d_det_text = d_det_resp.text().await.unwrap();
        assert_eq!(
            d_det_status,
            StatusCode::OK,
            "GET /download/torrents/0 body={d_det_text:?}"
        );
        let d_det: serde_json::Value = serde_json::from_str(&d_det_text).unwrap();
        assert_eq!(s_det["name"], "stream_only.bin");
        assert_eq!(d_det["name"], "download_only.bin");
        assert!(
            s_det.get("output_folder").is_none(),
            "response must omit output_folder"
        );
        assert!(
            d_det.get("output_folder").is_none(),
            "response must omit output_folder"
        );
        assert!(
            s_add["details"].get("output_folder").is_none(),
            "add response must omit output_folder"
        );

        // Failed mutation with an op-id must NOT be cached as idempotent success.
        let r_fail1 = client
            .post(format!("{base}/stream/torrents/99/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .header(HEADER_OP_ID, "op-missing")
            .send()
            .await
            .unwrap();
        assert_eq!(r_fail1.status(), StatusCode::NOT_FOUND);
        let r_fail2 = client
            .post(format!("{base}/stream/torrents/99/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .header(HEADER_OP_ID, "op-missing")
            .send()
            .await
            .unwrap();
        assert_eq!(r_fail2.status(), StatusCode::NOT_FOUND);

        // Expected hash mismatch returns 409 Conflict.
        let wrong_hash = d_add["details"]["info_hash"].as_str().unwrap();
        let r_hash = client
            .post(format!("{base}/stream/torrents/0/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_EXPECTED_HASH, wrong_hash)
            .send()
            .await
            .unwrap();
        assert_eq!(r_hash.status(), StatusCode::CONFLICT);

        // Out-of-range file index in update_only_files returns 400 Bad Request.
        let r_oob = client
            .post(format!("{base}/stream/torrents/0/update_only_files"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({ "only_files": [5] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_oob.status(), StatusCode::BAD_REQUEST);

        // Same op_id without X-Nagare-Expected-Hash targets canonical infohash per torrent.
        let s_pause1 = client
            .post(format!("{base}/stream/torrents/0/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .header(HEADER_OP_ID, "shared-op")
            .send()
            .await
            .unwrap();
        assert_eq!(s_pause1.status(), StatusCode::OK);
        let d_pause1 = client
            .post(format!("{base}/download/torrents/0/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .header(HEADER_OP_ID, "shared-op")
            .send()
            .await
            .unwrap();
        assert_eq!(d_pause1.status(), StatusCode::OK);
        // Generation regression without expected hash is still caught via canonical infohash.
        let s_pause_old = client
            .post(format!("{base}/stream/torrents/0/start"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .send()
            .await
            .unwrap();
        assert_eq!(s_pause_old.status(), StatusCode::OK);
        let s_pause2 = client
            .post(format!("{base}/stream/torrents/0/pause"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "2")
            .send()
            .await
            .unwrap();
        assert_eq!(s_pause2.status(), StatusCode::OK);
        let s_pause_regress = client
            .post(format!("{base}/stream/torrents/0/start"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_GENERATION, "1")
            .send()
            .await
            .unwrap();
        assert_eq!(s_pause_regress.status(), StatusCode::CONFLICT);

        task.abort();
        rt.shutdown().await;
    }

    #[tokio::test]
    async fn download_job_id_sub_folder_symlink_guard_and_restart() {
        let tmp = tempfile::tempdir().unwrap();
        let tok = "t".repeat(64);
        let inst = "inst-routes-test";
        let (rt, base, task) = spawn_server(tmp.path()).await;
        let client = reqwest::Client::new();

        // Empty reconcile leaves download session idle.
        let r_empty = client
            .post(format!("{base}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({ "instance": inst, "permits": [] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_empty.status(), StatusCode::OK);
        let h_idle: serde_json::Value = client
            .get(format!("{base}/admin/health"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(h_idle["download"]["state"], "idle");

        let torrent_bytes = make_torrent_bytes("job-sub.bin", 7);

        // Client-supplied sub_folder and overwrite are rejected.
        for qs in ["sub_folder=evil", "overwrite=true"] {
            let r_sub = client
                .post(format!("{base}/download/torrents?{qs}"))
                .header(HEADER_TOKEN, &tok)
                .header(HEADER_JOB_ID, "job-valid-1")
                .body(torrent_bytes.clone())
                .send()
                .await
                .unwrap();
            assert_eq!(r_sub.status(), StatusCode::BAD_REQUEST, "qs={qs}");
        }

        // Missing X-Nagare-Job-Id on non-list_only download add is rejected.
        let r_missing = client
            .post(format!("{base}/download/torrents"))
            .header(HEADER_TOKEN, &tok)
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r_missing.status(), StatusCode::BAD_REQUEST);

        // Invalid X-Nagare-Job-Id values (including leading dash & Windows reserved names) are rejected.
        for bad in [
            "../escape",
            "UPPER",
            "has space",
            "a/b",
            "-lead",
            "_lead",
            "con",
            "com1",
            "nul",
            "",
        ] {
            let r_bad = client
                .post(format!("{base}/download/torrents"))
                .header(HEADER_TOKEN, &tok)
                .header(HEADER_JOB_ID, bad)
                .body(torrent_bytes.clone())
                .send()
                .await
                .unwrap();
            assert_eq!(
                r_bad.status(),
                StatusCode::BAD_REQUEST,
                "expected 400 for bad job id {bad:?}"
            );
        }

        // Intermediate symlink at <download_dir>/<job_id> must be rejected with zero outside writes.
        #[cfg(unix)]
        {
            let outside = tempfile::tempdir().unwrap();
            let jobs_dir = tmp.path().join("data/rqbit-v2/jobs");
            std::fs::create_dir_all(&jobs_dir).unwrap();
            std::os::unix::fs::symlink(outside.path(), jobs_dir.join("job-symlink-1")).unwrap();
            let r_sym = client
                .post(format!("{base}/download/torrents"))
                .header(HEADER_TOKEN, &tok)
                .header(HEADER_JOB_ID, "job-symlink-1")
                .body(torrent_bytes.clone())
                .send()
                .await
                .unwrap();
            assert_eq!(r_sym.status(), StatusCode::BAD_REQUEST);
            assert!(!outside.path().join("payload").exists());
        }

        // Valid X-Nagare-Job-Id stages into <download_dir>/<jobId>/payload.
        let job_id = "job_0123abcd";
        let r_add = client
            .post(format!("{base}/download/torrents"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_JOB_ID, job_id)
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r_add.status(), StatusCode::OK);
        let added: serde_json::Value = r_add.json().await.unwrap();
        let infohash = added["details"]["info_hash"].as_str().unwrap().to_string();

        let expected_dir = tmp
            .path()
            .join("data/rqbit-v2/jobs")
            .join(job_id)
            .join("payload");
        assert!(
            expected_dir.is_dir(),
            "expected staging dir {}",
            expected_dir.display()
        );

        task.abort();
        rt.shutdown().await;

        // Restart keeps skip_persistence_auto_restore=true (download stays idle until Go re-adds),
        // and re-adding the same job_id succeeds with internal overwrite=true.
        let (rt2, base2, task2) = spawn_server(tmp.path()).await;
        let r_rec = client
            .post(format!("{base2}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({
                "instance": inst,
                "permits": [{
                    "jobId": job_id,
                    "infohash": infohash,
                    "generation": 1,
                    "wanted": "pause"
                }]
            }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_rec.status(), StatusCode::OK);

        let h_after_rec: serde_json::Value = client
            .get(format!("{base2}/admin/health"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(h_after_rec["download"]["state"], "idle");

        let r_readd = client
            .post(format!("{base2}/download/torrents"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_JOB_ID, job_id)
            .body(torrent_bytes)
            .send()
            .await
            .unwrap();
        assert_eq!(r_readd.status(), StatusCode::OK);

        task2.abort();
        let _ = task2.await;
        rt2.shutdown().await;
    }

    #[tokio::test]
    async fn stream_add_overwrites_residual_file_and_handles_readd() {
        let tmp = tempfile::tempdir().unwrap();
        let (rt, base, task) = spawn_server(tmp.path()).await;
        let client = reqwest::Client::new();
        let tok = rt.token.clone();

        // Pre-populate a residual file in stream_dir matching the torrent's target filename.
        let residual_name = "residual_stream.bin";
        let residual_path = rt.paths.stream_dir.join(residual_name);
        std::fs::create_dir_all(&rt.paths.stream_dir).unwrap();
        std::fs::write(&residual_path, b"stale partial data").unwrap();

        let torrent_bytes = make_torrent_bytes(residual_name, 0x33);
        let r_add = client
            .post(format!("{base}/stream/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        let add_status = r_add.status();
        let add_text = r_add.text().await.unwrap();
        assert_eq!(
            add_status,
            StatusCode::OK,
            "stream add must overwrite residual file, body={add_text:?}"
        );
        let added: serde_json::Value = serde_json::from_str(&add_text).unwrap();
        let info_hash = added["details"]["info_hash"].as_str().unwrap().to_string();

        // Re-adding the same infohash while active in memory must return 200 cleanly.
        let r_readd_active = client
            .post(format!("{base}/stream/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        let active_status = r_readd_active.status();
        let active_text = r_readd_active.text().await.unwrap();
        assert_eq!(
            active_status,
            StatusCode::OK,
            "re-adding active stream torrent must return 200, body={active_text:?}"
        );
        let readded_active: serde_json::Value = serde_json::from_str(&active_text).unwrap();
        assert_eq!(readded_active["details"]["info_hash"], info_hash);

        // Pause the managed torrent, then re-add again and verify 200 cleanly.
        let r_pause = client
            .post(format!("{base}/stream/torrents/{info_hash}/pause"))
            .header(HEADER_TOKEN, &tok)
            .send()
            .await
            .unwrap();
        assert_eq!(r_pause.status(), StatusCode::OK);

        let r_readd_paused = client
            .post(format!("{base}/stream/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes)
            .send()
            .await
            .unwrap();
        let paused_status = r_readd_paused.status();
        let paused_text = r_readd_paused.text().await.unwrap();
        assert_eq!(
            paused_status,
            StatusCode::OK,
            "re-adding paused stream torrent must return 200, body={paused_text:?}"
        );
        let readded_paused: serde_json::Value = serde_json::from_str(&paused_text).unwrap();
        assert_eq!(readded_paused["details"]["info_hash"], info_hash);

        task.abort();
        rt.shutdown().await;
    }

    #[tokio::test]
    async fn add_query_param_guards_and_list_only_behavior() {
        let tmp = tempfile::tempdir().unwrap();
        let (rt, base, task) = spawn_server(tmp.path()).await;
        let client = reqwest::Client::new();
        let tok = rt.token.clone();

        // Unlock download scope.
        let r_rec = client
            .post(format!("{base}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok)
            .json(&serde_json::json!({ "instance": rt.instance, "permits": [] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_rec.status(), StatusCode::OK);

        let torrent_bytes = make_torrent_bytes("query_guard.bin", 0x44);

        // External overwrite=true and sub_folder=foo must be rejected on BOTH scopes.
        for path in ["/stream/torrents", "/download/torrents"] {
            for qs in ["overwrite=true", "sub_folder=foo"] {
                let mut req = client
                    .post(format!("{base}{path}?{qs}"))
                    .header(HEADER_TOKEN, &tok)
                    .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
                    .body(torrent_bytes.clone());
                if path == "/download/torrents" {
                    req = req.header(HEADER_JOB_ID, "job-guard-test");
                }
                let r = req.send().await.unwrap();
                assert_eq!(
                    r.status(),
                    StatusCode::BAD_REQUEST,
                    "expected 400 for {path}?{qs}"
                );
            }
        }

        // Verify internal query helper appends params cleanly without touching empty param lists.
        let req_dl = Request::builder()
            .uri("/download/torrents?is_url=false")
            .body(Body::empty())
            .unwrap();
        let req_dl = append_internal_query_params(
            req_dl,
            &[("sub_folder", "job-1/payload"), ("overwrite", "true")],
        )
        .unwrap();
        assert_eq!(
            req_dl.uri().query(),
            Some("is_url=false&sub_folder=job-1/payload&overwrite=true")
        );

        let req_stream = Request::builder()
            .uri("/stream/torrents")
            .body(Body::empty())
            .unwrap();
        let req_stream =
            append_internal_query_params(req_stream, &[("overwrite", "true")]).unwrap();
        assert_eq!(req_stream.uri().query(), Some("overwrite=true"));

        let req_noop = Request::builder()
            .uri("/stream/torrents?list_only=true")
            .body(Body::empty())
            .unwrap();
        let req_noop = append_internal_query_params(req_noop, &[]).unwrap();
        assert_eq!(req_noop.uri().query(), Some("list_only=true"));

        // Verify is_list_only_query gates both scopes (neither overwrite nor sub_folder appended).
        let req_list_only = Request::builder()
            .uri("/stream/torrents?list_only=true")
            .body(Body::empty())
            .unwrap();
        assert!(is_list_only_query(&req_list_only));
        let req_not_list_only = Request::builder()
            .uri("/stream/torrents?is_url=false")
            .body(Body::empty())
            .unwrap();
        assert!(!is_list_only_query(&req_not_list_only));

        // list_only=true on /stream/torrents succeeds without materializing files in stream_dir.
        let r_s_list = client
            .post(format!("{base}/stream/torrents?list_only=true"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r_s_list.status(), StatusCode::OK);
        assert!(
            !rt.paths.stream_dir.join("query_guard.bin").exists(),
            "list_only=true on stream must not write payload files"
        );

        // list_only=true on /download/torrents succeeds without X-Nagare-Job-Id or job dir.
        let r_d_list = client
            .post(format!("{base}/download/torrents?list_only=true"))
            .header(HEADER_TOKEN, &tok)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r_d_list.status(), StatusCode::OK);
        assert!(
            !rt.paths.download_dir.join("query_guard.bin").exists(),
            "list_only=true on download must not write payload files"
        );

        // Non-list_only /download/torrents still enforces sub_folder={jid}/payload.
        let jid = "job-sub-enforce";
        let r_d_add = client
            .post(format!("{base}/download/torrents?is_url=false"))
            .header(HEADER_TOKEN, &tok)
            .header(HEADER_JOB_ID, jid)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes)
            .send()
            .await
            .unwrap();
        assert_eq!(r_d_add.status(), StatusCode::OK);
        assert!(rt.paths.download_dir.join(jid).join("payload").is_dir());

        task.abort();
        rt.shutdown().await;
    }

    #[tokio::test]
    async fn download_forget_cleans_unloaded_persisted_entries_and_resolves_dirty_boot() {
        use std::sync::atomic::Ordering;
        let tmp = tempfile::tempdir().unwrap();
        let client = reqwest::Client::new();
        let job_id = "job-forget-unloaded";

        let torrent_bytes = make_torrent_bytes("persisted_forget.bin", 0x44);
        let infohash: String;
        {
            let (rt1, base1, task1) = spawn_server(tmp.path()).await;
            let tok1 = rt1.token.clone();
            let inst1 = rt1.instance.clone();
            let r_rec = client
                .post(format!("{base1}/admin/download/reconcile"))
                .header(HEADER_TOKEN, &tok1)
                .json(&serde_json::json!({ "instance": inst1, "permits": [] }))
                .send()
                .await
                .unwrap();
            assert_eq!(r_rec.status(), StatusCode::OK);
            let r_add = client
                .post(format!("{base1}/download/torrents"))
                .header(HEADER_TOKEN, &tok1)
                .header(HEADER_JOB_ID, job_id)
                .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
                .body(torrent_bytes.clone())
                .send()
                .await
                .unwrap();
            assert_eq!(r_add.status(), StatusCode::OK);
            let added: serde_json::Value = r_add.json().await.unwrap();
            infohash = added["details"]["info_hash"]
                .as_str()
                .unwrap()
                .to_ascii_lowercase();
            // Simulate dirty crash (abort server task without graceful shutdown so clean.marker stays false).
            task1.abort();
            let _ = task1.await;
            drop(rt1);
        }

        // Restart: dirty boot leaves persisted entry unloaded in session.json.
        let (rt2, base2, task2) = spawn_server(tmp.path()).await;
        assert!(rt2.dirty_boot.load(Ordering::Acquire));
        let tok2 = rt2.token.clone();
        let inst2 = rt2.instance.clone();
        let r_rec2 = client
            .post(format!("{base2}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok2)
            .json(&serde_json::json!({ "instance": inst2, "permits": [] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_rec2.status(), StatusCode::OK);
        assert_eq!(rt2.quarantined_count.load(Ordering::Acquire), 1);

        // 1) Unknown 40-hex hash returns 404 WITHOUT lazily opening the download session.
        let unknown_hash = "0000000000000000000000000000000000000000";
        let r_unk = client
            .post(format!("{base2}/download/torrents/{unknown_hash}/forget"))
            .header(HEADER_TOKEN, &tok2)
            .header(HEADER_INSTANCE, &inst2)
            .send()
            .await
            .unwrap();
        assert_eq!(r_unk.status(), StatusCode::NOT_FOUND);
        assert!(!rt2.download_opened.load(Ordering::Acquire));

        // 2) expected_hash mismatch returns 409 without deleting.
        let r_mismatch = client
            .post(format!("{base2}/download/torrents/{infohash}/forget"))
            .header(HEADER_TOKEN, &tok2)
            .header(HEADER_INSTANCE, &inst2)
            .header(HEADER_EXPECTED_HASH, unknown_hash)
            .send()
            .await
            .unwrap();
        assert_eq!(r_mismatch.status(), StatusCode::CONFLICT);
        assert!(!rt2.download_opened.load(Ordering::Acquire));

        // 3) Matching unloaded hash deletes persisted entry, clears quarantined_count,
        //    and lets graceful shutdown write clean: true!
        let r_forget = client
            .post(format!("{base2}/download/torrents/{infohash}/forget"))
            .header(HEADER_TOKEN, &tok2)
            .header(HEADER_INSTANCE, &inst2)
            .header(HEADER_EXPECTED_HASH, &infohash)
            .send()
            .await
            .unwrap();
        assert_eq!(r_forget.status(), StatusCode::OK);
        assert_eq!(rt2.quarantined_count.load(Ordering::Acquire), 0);

        task2.abort();
        let _ = task2.await;
        rt2.shutdown().await;
        let marker =
            std::fs::read_to_string(rt2.paths.download_state_dir.join("clean.marker")).unwrap();
        assert!(
            marker.contains("\"clean\":true"),
            "expected clean:true marker after forgetting unloaded persisted entry, got {marker}"
        );

        // 4) Live forget also cleans duplicate orphaned persisted entries for the same infohash.
        let (rt3, base3, task3) = spawn_server(tmp.path()).await;
        let tok3 = rt3.token.clone();
        let inst3 = rt3.instance.clone();
        let r_rec3 = client
            .post(format!("{base3}/admin/download/reconcile"))
            .header(HEADER_TOKEN, &tok3)
            .json(&serde_json::json!({ "instance": inst3, "permits": [] }))
            .send()
            .await
            .unwrap();
        assert_eq!(r_rec3.status(), StatusCode::OK);
        let r_add3 = client
            .post(format!("{base3}/download/torrents"))
            .header(HEADER_TOKEN, &tok3)
            .header(HEADER_JOB_ID, job_id)
            .header(http::header::CONTENT_TYPE, "application/x-bittorrent")
            .body(torrent_bytes)
            .send()
            .await
            .unwrap();
        assert_eq!(r_add3.status(), StatusCode::OK);

        // Inject a duplicate orphan record (id=99) with the same infohash into session.json.
        let session_json_path = rt3.paths.download_state_dir.join("session.json");
        let mut sj: serde_json::Value =
            serde_json::from_slice(&std::fs::read(&session_json_path).unwrap()).unwrap();
        let sample = sj["torrents"]
            .as_object()
            .unwrap()
            .values()
            .next()
            .unwrap()
            .clone();
        sj["torrents"]
            .as_object_mut()
            .unwrap()
            .insert("99".to_string(), sample);
        std::fs::write(&session_json_path, serde_json::to_vec(&sj).unwrap()).unwrap();

        let r_live_forget = client
            .post(format!("{base3}/download/torrents/{infohash}/forget"))
            .header(HEADER_TOKEN, &tok3)
            .header(HEADER_INSTANCE, &inst3)
            .header(HEADER_EXPECTED_HASH, &infohash)
            .send()
            .await
            .unwrap();
        assert_eq!(r_live_forget.status(), StatusCode::OK);
        let remaining = rt3
            .ensure_download_api()
            .await
            .unwrap()
            .session()
            .persisted_torrents()
            .await
            .unwrap();
        assert!(
            remaining.is_empty(),
            "live forget must remove duplicate orphan persisted entries too, got {} remaining",
            remaining.len()
        );

        task3.abort();
        rt3.shutdown().await;
    }
}
