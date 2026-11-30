<!-- project-profile:start -->
## Project profile

Updated: 2026-11-30

### Commands

| Purpose | Command | Notes |
|---|---|---|
| Go unit tests | `go test ./...` | Requires built `web/` for root embed |
| Go static check | `go vet ./...` and `gofmt -l .` | Also `scripts/ci/check-api-deps.sh` |
| Frontend type check | `cd frontend && bun run typecheck` | `tsc -b` |
| Frontend unit tests | `cd frontend && bun run test` | `vitest run` (includes API golden contract checks) |
| Frontend production build | `cd frontend && bun run build` | Outputs into `web/` for `go:embed` |
| Corpus regeneration | `bun tools/gen-corpus/gen.mjs` | Requires sibling `~/animego` checkout |
| UI smoke e2e | `cd frontend && bun run test:e2e` | Playwright against `tools/uismoke` |

### Key user flows

- Library scan, identification, work association, and episode list → `frontend/e2e/library.spec.ts`
- Work detail page and local/online episode playback → `frontend/e2e/work.spec.ts`
- Catalog discovery, seasonal, top, and search → `frontend/e2e/catalog.spec.ts`
- Core navigation and playback flows → `frontend/e2e/flows.spec.ts`
- Settings (folders, account, player, sources, updates) → `frontend/e2e/settings.spec.ts`

### L-tier hotspots

- Persistent state & migrations: `internal/store/` (`state.json`, schema version, associations, bindings, progress, pending syncs)
- Background jobs & writes: `internal/api/identify.go`, `internal/player/sync.go`, `internal/player/sync_retry.go`, `internal/torrentstream/`
- Auth, sessions, trust boundaries: `internal/httpserver/` (token, Host allowlist, capability URLs), `internal/animego/auth.go`, `internal/api/remoteart.go`, `internal/library/scan.go` (symlink guard)
- Interface contracts: `internal/api/` JSON payloads ↔ `frontend/src/test/apiContracts.ts` & `internal/apigolden/`
- External API rate limits/quotas: `internal/animego/`, `internal/api/catalog_cache.go`, `internal/api/identify.go`
- Deployment & CI: `.github/workflows/`, `.goreleaser.yaml`, `packaging/`, `scripts/release/`

### Release confirmation

- Tagged releases build installers via `.github/workflows/release.yml` (`.goreleaser.yaml`); verify via GitHub Releases artifacts and `GET /api/settings` or `GET /api/health` version field.
<!-- project-profile:end -->
