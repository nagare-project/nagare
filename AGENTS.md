<!-- project-profile:start -->
## Project profile

Updated: 2026-12-29

### Commands

| Purpose | Command | Notes |
|---|---|---|
| Go unit tests | `go test ./...` | Requires built `web/` for root embed; several packages need loopback sockets |
| Go static check | `gofmt -l .`, `go vet ./...`, `GOOS=windows go vet ./...` | Also `scripts/ci/check-api-deps.sh`; `go generate ./...` must leave no diff |
| Mobile core (Go) | `CGO_ENABLED=0 go test ./internal/mobile/... ./tools/gentokens/...` | Same as `android.yml` |
| Go vulnerability scan | `go run golang.org/x/vuln/cmd/govulncheck@v1.7.0 ./...` | Run after adding or bumping dependencies |
| Frontend type check | `cd frontend && bun run typecheck` | `tsc -b` |
| Frontend unit tests | `cd frontend && bun run test` | `vitest run` (includes API golden contract checks) |
| Frontend production build | `cd frontend && bun run build` | Outputs into `web/` for `go:embed` |
| UI smoke e2e | `cd frontend && bun run test:e2e` | Playwright against `tools/uismoke` |
| nagare-rqbit (Rust) | `cd rust/nagare-rqbit && cargo fmt -- --check && cargo test --locked --all-targets && cargo clippy --locked --all-targets -- -D warnings` | Route tests need loopback |
| rqbit patches | `scripts/release/prepare-nagare-rqbit.sh --test-patches` | Patches upstream under `rust/nagare-rqbit/upstream` |
| rqbit v2 smoke | `NAGARE_RQBIT_V2_BIN=rust/nagare-rqbit/target/release/nagare-rqbit go test -count=1 -race -tags rqbitv2smoke ./internal/torrentstream/rqbit/...` | After `cargo build --locked --release --bin nagare-rqbit` |
| rqbit QA gate | `scripts/qa/rqbit-gate.sh --self-test` | Full gates: `fd`, `resume`, `commit`, `security`, `perf`, `package`, `all` |
| Android unit tests | `cd android && gradle :app:testDebugUnitTest` | Gradle 8.11.1, no wrapper; needs `scripts/android/build-go-core.sh arm64-v8a x86_64` first |
| Corpus regeneration | `bun tools/gen-corpus/gen.mjs` | Requires sibling `~/animego` checkout |

### Key user flows

- Library scan, identification, work association, and episode list → `frontend/e2e/library.spec.ts`
- Work detail page and local/online episode playback → `frontend/e2e/work.spec.ts`
- Catalog discovery, seasonal, top, and search → `frontend/e2e/catalog.spec.ts`
- Core navigation and playback flows → `frontend/e2e/flows.spec.ts`
- Settings (folders, account, player, sources, updates) → `frontend/e2e/settings.spec.ts`
- Torrent download, pause/resume, commit to library → rqbit v2 smoke + `scripts/qa/rqbit-gate.sh`; no UI e2e
- Android app → `android/app/src/test/` unit tests only; no device e2e

### L-tier hotspots

- Persistent state & migrations: `internal/store/` (`state.json`, schema version); `internal/torrentstream/transfer/` (SQLite transfer store, legacy import, file locks)
- Background jobs & writes: `internal/api/identify.go`, `internal/player/sync*.go`, `internal/torrentstream/transfer/` (`manager.go`, `commit.go`, `reconcile.go`), `rust/nagare-rqbit/src/recovery.rs`
- Concurrency & processes: `internal/torrentstream/rqbit/` (`v2_process.go`, `v2_runtime.go`, sidecar lifecycle), `internal/procutil/`
- Auth, sessions, trust boundaries: `internal/httpserver/` (token, Host allowlist, capability URLs), `rust/nagare-rqbit/src/routes.rs` (auth/Host/Origin middleware, sub-folder symlink guard), `internal/animego/auth.go`, `internal/api/remoteart.go`, `internal/library/scan.go` (symlink guard)
- Native bridges: `internal/mobile/` (C ABI), `rust/nagare-rqbit/src/android.rs`, `android/app/src/main/java/com/nagare/app/core/` (`NativeCoreBridge`, `NagareRqbitBridge`, `SafExportCoordinator`)
- Interface contracts: `internal/api/` JSON ↔ `frontend/src/test/apiContracts.ts`, `internal/apigolden/`, `android/.../data/ApiGoldenContractTest.kt`; Go ↔ sidecar protocol `internal/torrentstream/rqbit/v2_protocol.go` ↔ `rust/nagare-rqbit/tests/sidecar_protocol.rs`
- External API rate limits/quotas: `internal/animego/`, `internal/api/catalog_cache.go`, `internal/api/identify.go`
- Deployment & CI: `.github/workflows/` (`ci.yml`, `android.yml`, `release.yml`, `libmpv-*.yml`), `.goreleaser.yaml`, `packaging/`, `scripts/release/` (incl. `*.lock`, `patches/`), `scripts/android/`

### Release confirmation

- Tagged releases run `.github/workflows/release.yml`: desktop installers via `.goreleaser.yaml`, signed Android APK (`android-rqbit` → `android` jobs). Verify the GitHub Release artifacts and the version field from `GET /api/settings` or `GET /api/health`.
<!-- project-profile:end -->
