# nagare-rqbit v2 Internal Protocol

This document defines the internal control protocol, directory layout, security boundary, error codes, and developer entry points for the `nagare-rqbit` runtime (`protocol = 1`).

## Architecture & Directory Layout

A single `nagare-rqbit` instance hosts two isolated `librqbit` sessions on one Tokio runtime behind one loopback-only HTTP listener (`127.0.0.1:0`):

- **Stream scope (`/stream/*`)**: ephemeral playback cache at `<cache>/rqbit-v2/stream/<bootId>`. Persistence and DHT persistence are disabled.
- **Download scope (`/download/*`)**: persistent download staging under `<data>/rqbit-v2/jobs/<jobId>/payload`, with state and DHT routing table stored outside `payload` (`download_state_dir`, `download_dht_dir`).

Idle instances do not initialize BT network listeners or DHT. The legacy `rqbit` CLI path remains unchanged when `NAGARE_BT_MODE=legacy` (the default).

## Startup & Handshake (Desktop Sidecar)

The Go host launches `nagare-rqbit` with `stdin` kept open and writes a single JSON line:

```json
{
  "protocol": 1,
  "instance": "<random-hex-instance-id>",
  "token": "<32-byte-random-hex-secret>",
  "stream_dir": "<cache>/rqbit-v2/stream/<bootId>",
  "download_dir": "<data>/rqbit-v2/jobs",
  "download_state_dir": "<data>/rqbit-v2/state",
  "download_dht_dir": "<data>/rqbit-v2/dht",
  "download_listen_port": 0,
  "port_forwarding": false,
  "build": "<optional-expected-build>"
}
```

The token is never passed via command-line arguments, URLs, logs, or diagnostics. Closing `stdin` (EOF) triggers graceful shutdown.

After binding `127.0.0.1:0`, `nagare-rqbit` writes a single handshake JSON line to `stdout` and flushes immediately:

```json
{"protocol":1,"instance":"<echo-instance>","port":43121,"build":"nagare-rqbit-v1"}
```

The Go host validates `protocol`, `instance`, and `build`, constructs `http://127.0.0.1:<port>` using only the reported port, and verifies readiness via `GET /admin/health` with `X-Nagare-Token`.

## Authentication & Security Boundary

Every HTTP route enforces:

1. Exact `Host` match against `127.0.0.1:<bound_port>` (otherwise `403`).
2. Rejection of query-string credentials (`token`, `x-nagare-token`, `auth`, case-insensitive; otherwise `401`).
3. Rejection of cross-origin browser requests (`Origin` header present, or `Sec-Fetch-Site` non-empty and not `none`; otherwise `403`).
4. Constant-time validation of the `X-Nagare-Token` header (otherwise `401`).
5. Responses and logs omit tokens, filesystem paths, and raw magnet URIs.

The Go host uses separate HTTP clients for control requests (timeout, no proxy, no redirects) and media streaming (no total timeout, cancellation-bound, compression disabled, no proxy, no redirects). External players continue to receive only Nagare capability URLs (`/stream/{capability}/t/{hash}/{index}`).

## Allowlisted HTTP Routes

### Admin

| Method & Path | Description |
| --- | --- |
| `GET /admin/health` | Returns `protocol`, `instance`, `build`, per-scope state (`idle`/`active`, `torrentCount`), and recovery state (`awaiting_reconcile`/`reconciled`). |
| `POST /admin/download/reconcile` | Supplies `{instance, permits: [{jobId, infohash, generation, wanted}]}`. Required before `/download/*` accepts requests. Rejects instance mismatch, duplicate/conflicting mappings, or generation regressions (`409`). Empty permits are valid for stream-only mode and do not delete download data. |
| `POST /admin/download/ratelimit` | Accepts `{download_bps: number\|null, upload_bps: number\|null}` in B/s for the download session only. `null` removes the limit. Rejects `0`, negative/overflow values, or values below `16384` B/s (`400`). |

Example `GET /admin/health` response:

```json
{
  "protocol": 1,
  "instance": "a1b2c3d4",
  "build": "nagare-rqbit-v1",
  "stream": { "state": "idle", "torrentCount": 0 },
  "download": { "state": "idle", "torrentCount": 0 },
  "recovery": { "state": "awaiting_reconcile" }
}
```

### Scoped Torrent Routes (`{scope}` = `stream` or `download`)

| Method & Path | Scope | Notes |
| --- | --- | --- |
| `GET /{scope}/torrents` | both | Lists torrents in that scope only. |
| `POST /{scope}/torrents` | both | Rejects body > 10 MiB, remote URLs (`http:`/`https:`), and `output_folder`/`sub_folder`/`overwrite` query overrides. |
| `GET /{scope}/torrents/{id}` | both | Torrent details. |
| `GET /{scope}/torrents/{id}/metadata` | both | Raw `.torrent` bytes. |
| `GET /{scope}/torrents/{id}/stats/v1` | both | Per-torrent stats. |
| `GET /{scope}/torrents/{id}/haves` | both | Piece bitfield. |
| `POST /{scope}/torrents/{id}/pause` | both | Supports mutation headers below. |
| `POST /{scope}/torrents/{id}/start` | both | Supports mutation headers below. |
| `POST /{scope}/torrents/{id}/update_only_files` | both | Rejects empty, duplicate, or out-of-range `only_files` (`400`). |
| `GET, HEAD /stream/torrents/{id}/stream/{file_id}` | stream | Range/206/416 streaming with playback priority role headers. |
| `POST /stream/torrents/{id}/delete` | stream | Stops and deletes playback torrent data. Not mounted on `/download`. |
| `POST /download/torrents/{id}/forget` | download | Forgets torrent while preserving files. Not mounted on `/stream`. |

Mutation requests accept optional guard headers:

- `X-Nagare-Instance`: must match the current instance (`409 ERR_INSTANCE_MISMATCH`).
- `X-Nagare-Expected-Hash`: optional lowercase 40-char infohash guard.
- `X-Nagare-Generation`: positive integer generation guard (must not regress for the same key).
- `X-Nagare-Op-Id`: deduplicates retries scoped to `instance + scope + hash + generation + operation`.

Unlisted routes (including `/`, `/stats`, `/stream_logs`, `/rust_log`, `/dht/*`, `/torrents/create`, `/torrents/limits`, `/web`, `/metrics`) return `404`.

## Error Codes

| Code | HTTP Status | Meaning |
| --- | --- | --- |
| `ERR_UNAUTHORIZED` | 401 | Missing, invalid, or query-string token. |
| `ERR_FORBIDDEN` | 403 | Invalid `Host` header or cross-origin request. |
| `ERR_BAD_REQUEST` | 400 | Invalid input, rate limit, `only_files`, or forbidden add parameters. |
| `ERR_PAYLOAD_TOO_LARGE` | 413 | Request body exceeds maximum size (10 MiB for `.torrent`, 1 MiB for mutations). |
| `ERR_NOT_FOUND` | 404 | Route or torrent not found in the requested scope. |
| `ERR_RECONCILE_REQUIRED` | 409 | Download scope accessed before `POST /admin/download/reconcile`. |
| `ERR_INSTANCE_MISMATCH` | 409 | Request targets a stale or different runtime instance. |
| `ERR_CONFLICT` | 409 | Conflicting reconcile mapping, generation regression, operation in flight, or invalid state transition. |
| `ERR_SHUTTING_DOWN` | 503 | Runtime is shutting down and rejects new requests. |
| `ERR_INTERNAL` | 500 | Unexpected internal or upstream failure. |
| `ERR_FD_LIMIT` | 503 | Shared open-file descriptor budget exhausted (PR-02). |
| `ERR_NO_PEERS` | — | Diagnostic state after sustained stall with no live/connecting/queued peers (PR-06). |
| `ERR_TRACKER_UNREACHABLE` | — | Diagnostic state when trackers explicitly fail (PR-06). |
| `ERR_DISK_FULL` | — | Storage space exhausted / `ENOSPC` (PR-02/05). |
| `ERR_RECOVERY_REQUIRED` | — | Unrecoverable staging/target discrepancy requiring user action (PR-05). |

## Developer Commands

```sh
scripts/release/prepare-nagare-rqbit.sh
scripts/release/prepare-nagare-rqbit.sh --test-patches
(
  cd rust/nagare-rqbit
  cargo fmt -- --check
  cargo test --locked --all-targets
  cargo clippy --locked --all-targets -- -D warnings
  cargo build --locked --release --bin nagare-rqbit
)
NAGARE_RQBIT_V2_BIN="$PWD/rust/nagare-rqbit/target/release/nagare-rqbit" \
  go test -count=1 -race -v -tags rqbitv2smoke ./internal/torrentstream/rqbit/...
```
