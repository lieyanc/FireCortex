# AGENTS.md — FireCortex Engineering & Maintenance Guide

This file is the authoritative rulebook for AI coding agents working in **FireCortex**. The repository owner delegates Git hygiene, versioning, API contract regeneration, and verification to agents—follow these rules proactively on every task without waiting to be reminded.

---

## 1. Product Identity & Support Scope

FireCortex is an independently maintained, **server-first** self-hosted AI workspace and agent platform.

- **Supported deployment & client targets (default):**
  - **Server:** Single self-contained, pure-Go (`CGO_ENABLED=0`) server binary (`scripts/build-binary.sh` / `pnpm build:binary`) serving the statically exported Next.js web UI (`apps/web/out` embedded into `backend/internal/webui/dist`) backed by **PostgreSQL + pgvector** (with Redis or single-process memory cache).
  - **Desktop (`apps/desktop`):** Remote-only Tauri 2 desktop client connecting to a self-hosted FireCortex server (no bundled local server sidecar, no local SQLite mode, no Go/CGO build dependency). Stable server releases (`v*.*.*`) automatically dispatch `.github/workflows/desktop-release.yml` to build and attach desktop packages; manual `workflow_dispatch` is also supported.
- **Opt-in / unsupported by default:**
  - **SQLite** stays strictly behind the `sqlite` / `cgo` build tags (`FIRECORTEX_SQLITE=1` / `-tags sqlite`), and CGO-dependent SQLite backend tests carry `//go:build cgo`. Never introduce untagged `go-sqlite3`, `sqlite-vec`, or CGO imports into default builds, and **never run CGO compilation in CI**.
  - **Docker app images** are intentionally dropped. Do not add an application `Dockerfile`, root `docker-compose*.yml`, or main-application container image workflows. Optional extraction sidecars under `deploy/services/` stay as-is and publish prebuilt sidecar-only images via `.github/workflows/sidecar-images.yml` for FireCortex's built-in Docker infrastructure manager (`managedinfra`).
- **Configuration:** FireCortex uses `config.json` backed by embedded `backend/internal/infra/config/template.json`. Whenever adding or changing a config field, update `template.json` and `fileConfig` in matching field order (`TestTemplateMatchesFileConfig` enforces this) and update `config*.example.json` overlays if needed.
- **Branding & Licensing:** Runtime white-label branding is configured via `config.json` (`branding.*`; see `docs/BRANDING.md`). Never remove or alter `LICENSE` or `NOTICE`.

---

## 2. Repository Map & Code Boundaries

- `backend/` — Go 1.26 (`Gin`, `Gorm`, `Zap`). Layer direction: `cmd/server` → `internal/cli` → `internal/app` → `internal/transport/http` → `internal/application` → `internal/domain` / `internal/repository` / `internal/ports` → `internal/infra`.
- `apps/web/` — Next.js 16 (static export), React 19, TypeScript, Tailwind CSS, Biome. Follow `apps/web/scripts/check-architecture.mjs` naming/boundary rules.
- `packages/core/` — Shared client logic (auth state machine, API base URL resolution).
- `packages/api-contract/` — Auto-generated TypeScript API contract derived from `backend/docs/swagger.json`.
  - **Never hand-edit** `backend/docs/{docs.go,swagger.json,swagger.yaml}` or `packages/api-contract/src/types.generated.ts`. Always regenerate them with `pnpm api:generate`.

---

## 3. Git Hygiene, Versioning & Commit Rules (Agent-Owned)

### Branches, versions & tags
- **Versions:** `VERSION` uses standard SemVer (`X.Y.Z` or `X.Y.Z-prerelease`, e.g. `0.5.0`) and is synchronized across `package.json`, `Cargo.toml`, `Cargo.lock`, `tauri.conf.json`, and Swagger annotations via `pnpm api:generate` (which runs `scripts/sync-version.mjs`). Rolling `dev-latest` prereleases built from `dev` use `dev-{run}-{yyyymmdd}-{sha}` versions.
- `dev` — Primary integration branch. Pushing to `origin/dev` updates the rolling `dev-latest` prerelease.
- `main` — Stable release branch promoted from verified `dev`.
- **Tags:** Pushing `v*.*.*` release tags (matching `VERSION`) triggers `.github/workflows/release.yml` and dispatches `.github/workflows/desktop-release.yml`.

### Commit discipline
- **CI commit subject regex** (`.github/workflows/ci.yml`):
  ```text
  ^(build|chore|ci|docs|feat|fix|perf|refactor|revert|style|test): [[:print:]]+$
  ```
  - **English ASCII only.**
  - **No `(scope)` parentheses** (`feat: ...`, NOT `feat(chat): ...` — scopes fail CI!).
- **Atomic commits:** Split unrelated changes (e.g., build/CI, docs, distinct features, backend vs frontend when independently buildable) into logical, self-contained commits that each compile and pass checks.
- **Keep contracts synchronized per commit:** Any commit that changes Go HTTP handlers, routes, or Swagger DTOs must include regenerated `backend/docs/*` and `packages/api-contract/src/types.generated.ts` in the same commit so `pnpm api:check` passes.
- **Discard build noise:** Never commit `apps/web/next-env.d.ts` when `next build` flips `./.next/dev/types/*` ↔ `./.next/types/*`; restore it with `git checkout -- apps/web/next-env.d.ts`.

---

## 4. Verification Checklist (Run Before Reporting Done)

Run every check relevant to the files you touched:

- **Backend (Go, pure Go / zero CGO):**
  ```bash
  cd backend
  CGO_ENABLED=0 go build ./...                                                   # MUST pass (pure-Go default)
  CGO_ENABLED=0 go vet ./...
  CGO_ENABLED=0 go tool deadcode -tags sqlite ./...                              # all Go code must be reachable
  CGO_ENABLED=0 go test ./...
  make lint                                                                      # runs gofmt, vet, staticcheck, deadcode with CGO_ENABLED=0
  ```
- **API contracts & versions:**
  ```bash
  pnpm api:check       # regenerate first via `pnpm api:generate` if backend HTTP/Swagger or VERSION changed
  ```
- **Web frontend:**
  ```bash
  pnpm --filter @firecortex/web lint
  pnpm --filter @firecortex/web typecheck
  pnpm --filter @firecortex/web check:arch
  ```
- **Desktop & workflow tests** (when touching `.github/workflows/*`, `.github/actions/desktop-setup/*`, `scripts/sync-version.mjs`, or `apps/desktop/*`):
  ```bash
  node --test apps/desktop/scripts/*.test.mjs
  (cd apps/desktop/src-tauri && cargo fmt --check)
  # When platform WebView/GTK dev libraries are available:
  (cd apps/desktop/src-tauri && cargo clippy --all-targets -- -D warnings && cargo test --lib)
  ```
- **Commit compliance:**
  Verify every new commit subject matches `^(build|chore|ci|docs|feat|fix|perf|refactor|revert|style|test): [[:print:]]+$`.
