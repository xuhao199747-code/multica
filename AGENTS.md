# Repository Instructions

Multica is a task management platform where people and agents collaborate on issues. Architecture boundaries, icon imports, visual/radius/focus/motion/typography tokens, dependency catalogs, test cache inputs, and SQL migration safety rules (no foreign keys/cascades, `CREATE [UNIQUE] INDEX CONCURRENTLY` in single-statement files, cleanup registration, `gofmt`) are enforced by ESLint, Go tests, and CI check scripts—run the checks below rather than relying on memory.

## Scope and On-Demand References

- Before editing `apps/mobile/`, read [apps/mobile/AGENTS.md](apps/mobile/AGENTS.md).
- For naming, i18n glossary, or Chinese UI/docs copy, read [conventions.mdx](apps/docs/content/docs/developers/conventions.mdx) and [conventions.zh.mdx](apps/docs/content/docs/developers/conventions.zh.mdx).
- For layout-changing UI motion (overlays, expand/collapse, list rows, drag and drop, content switches, indicators, value feedback), read [packages/ui/docs/motion.md](packages/ui/docs/motion.md) and attach a GIF + `scripts/motion/capture.mjs` output to the PR.
- To draw a missing icon in `@multica/ui/icons`, follow `.agents/skills/multica-icons/SKILL.md`.

## Package Boundaries

Dependency direction is `views -> core + ui` (`core` and `ui` stay independent); `apps/web` and `apps/desktop` own framework/Electron wiring; `apps/mobile` is independent and imports only types and pure utility subpaths from `@multica/core`. ESLint enforces the `packages/core`, `packages/ui`, `packages/views`, and `apps/mobile` import/store/storage rules.

- Extract logic shared by web and desktop into `packages/core` or `packages/views`; inject platform UI through props/slots and wire shared features into both web routes and the desktop router/overlay.
- Keep `apps/docs/content/docs/developers/conventions*.mdx` (all locales) in sync when changing package boundaries.
- Pre-workspace routes use a single word or `/{noun}/{verb}` (no hyphenated root paths). When changing reserved slugs, update `server/internal/handler/reserved_slugs.json`, run `pnpm generate:reserved-slugs`, and commit `packages/core/paths/reserved-slugs.ts`.

## Verification

Run from repo root (`make up`/`make down` manage worktree environments via `.env.worktree`; run `make sqlc` after SQL changes):

- Frontend (excluding mobile): `pnpm typecheck`, `pnpm lint`, `pnpm test`, `pnpm check:ui-tokens`
- `.github/` or `scripts/`: `pnpm test:scripts` (plus `bash scripts/<name>.test.sh` for edited shell scripts)
- Go backend: `make test` (or `cd server && go test ./internal/migrations ./cmd/migrate` for migrations)
- Combined: `make check`; E2E: `pnpm exec playwright test`
- Mobile: `pnpm --filter @multica/mobile typecheck && pnpm --filter @multica/mobile lint && pnpm --filter @multica/mobile test`

## Non-Enforceable Invariants

### State, Mutations & API Compatibility
- TanStack Query owns server state; Zustand owns client state (filters, drafts, modals, tab layout). Persist only durable preferences/drafts/layout, never server data or ephemeral UI state.
- Desktop tabs in a window share one Zustand store set while mounting one tab at a time: navigation provenance (source list, selection, highlight) must be per-tab, never global single-page state.
- Workspace-scoped Query keys include `wsId`; account-level keys stay account-scoped. Zustand selectors must return stable references (use shallow comparison for allocated objects/arrays).
- WebSocket events patch or invalidate Query caches, never server payloads in Zustand.
- Optimistic field patches require snapshot + rollback on failure + settle invalidation. Never optimistically create, delete, or leave entities—await the server before navigation/cleanup (known debt: workspace leave in `packages/views/settings/components/workspace-tab.tsx` clears/navigates first to avoid a `member:removed` race; do not copy this pattern).
- Unmount-safe mutations: when the caller can unmount before settle (dialogs, menus, row actions), attach toasts and follow-up work to `useMutation`'s own callbacks or `mutateAsync().then(onSuccess, onError)`, not per-call `mutate(vars, { onSuccess, onError })`, which React Query skips once unmounted.
- Installed desktop clients may talk to newer backends: parse all UI-consumed JSON through lenient Zod schemas + `parseWithFallback` (`packages/core/api/schema.ts`), never `as T`; provide defaults for optional fields and fallbacks for unknown server enums, and update malformed-response tests with endpoint changes.

### Backend, Row Lock Order & Migrations
- **Row lock order (MUL-9501)**: Task enqueue locks `agent` first, then `lock_task_owner_rows` takes `FOR KEY SHARE` on `workspace`, `issue`, and `agent_runtime`. Any path locking `agent_runtime` before `agent` must allow `FOR KEY SHARE` by using `FOR NO KEY UPDATE` (`LockAgentRuntimeForClaimDelivery`, `LockAgentRuntimeForAccessChange`); reserve `FOR UPDATE` (`LockAgentRuntime`) for runtime delete/teardown only. Ship an interleaving test (like `server/internal/handler/chat_send_claim_deadlock_test.go`) for any new reverse-order path. Known unfixed debt: runtime delete/teardown (`TeardownRuntime`, runtime delete handlers, runtime GC sweeper) still locks `agent_runtime` then `agent` via `ListUserAgentsByRuntimeForUpdate`.
- **Handler UUIDs (`server/internal/handler/`)**: resolve UUID-or-human-readable resource params via loaders (`loadIssueForUser`, `loadSkillForUser`, `loadAgentForUser`, `requireDaemonRuntimeAccess`) and write with `entity.ID`; validate pure UUID request input with `parseUUIDOrBadRequest(w, s, fieldName)` (return immediately when `!ok`); reserve `parseUUID(s)` (panics) for trusted sqlc/fixture round-trips; outside handlers use `util.ParseUUID(s)` and check the error.
- Filter workspace-scoped queries by `workspace_id` (`X-Workspace-ID`); interpret polymorphic assignees with both `assignee_id` and `assignee_type`.
- Conditionally skipped migrations are still recorded in `schema_migrations`: later DDL touching conditional objects must be idempotent (`IF EXISTS` / `IF NOT EXISTS`). Before merging any migration PR, fetch `origin/main` and run `node scripts/check-migration-numbers.mjs --head <PR head>`; renumber on collision.

### Desktop & UI
- Pre-workspace one-shot flows (create workspace, accept invite) use `WindowOverlay` (`apps/desktop/src/renderer/src/stores/window-overlay-store.ts`), not new routes.
- Workspace route layouts own `setCurrentWorkspace(slug, uuid)` (and `(null, null)` on exit). Cross-workspace navigation must use `switchWorkspace(slug, targetPath)`.
- Full-window views outside the dashboard shell mount `<DragStrip />` (`@multica/views/platform`) as the first flex child; interactive controls in the top 48px need `WebkitAppRegion: "no-drag"`.
- Issue links must use identifiers (`paths.issueDetail(issueRouteRef(issue))`, or `useIssueRouteRef`/`cachedIssueRouteRef` from a UUID); a raw UUID URL rewrites after load and double-mounts the issue page on web.
- UI descriptions are optional and omitted by default; add help text only for non-obvious choices, constraints, or consequences.

### Testing
- Colocate tests by layer (`core`, `views`, `apps`, `e2e/`, `server`). DOM-free `.test.ts` files start with `// @vitest-environment node` (unless it switches the code under test to an SSR path).
- DB-backed Go tests share one database across parallel packages: when code scans across workspaces (sweeps, outbox, GC), assert on your fixture's own rows/IDs, never on global totals or result length. Keep `cmd/migrate` tests in the bounded batch.
- Other packages write the same tables while your test runs: scope fault-injection triggers to your fixture's rows, never rename or drop shared tables, and don't put short wall-clock deadlines on DB-backed correctness flows (use `t.Context()`; `go test -timeout` bounds a hang) — a loaded CI runner can stall for a minute.
- Default tests must never resolve or execute user-installed agent CLIs (pass fake/missing paths; add new default CLI names to `scripts/agent-cli-command-names.txt`). Real-agent smoke tests require `-tags=agentintegration` and `MULTICA_RUN_REAL_AGENT_SMOKE=1` and explicit authorization.

### Docs Sync & Feature Flags
- When changing user-visible behavior, a setting, a default, a shortcut, or an entry point, `rg` `apps/docs/content/docs` for the feature name and old terms, and update every affected page across all locale siblings in the same PR.
- Exception (PR #11111): do **not** document features gated behind a default-off flag in `server/internal/featureflags/keys.go` (permanently enabled compat keys excluded) in `apps/docs/content/docs/` or `README*.md`; note why in the PR description, and add all-locale docs when flipping the flag default-on / GA.

## Formal Cloud Delivery Rules

These rules apply to the formal production self-host deployment, not to the
default local daemon, a named profile, a development Compose stack, or an
independent remote service.

- `/Users/mac/Documents/vibcoding/multica-source` is the development source
  checkout. `/opt/multica` is the production deployment and audit directory;
  it is the only checkout whose Compose state represents the formal serving
  deployment.
- Production must use versioned, paired OCI images from one GHCR owner: at
  minimum `ghcr.io/<owner>/multica-backend:<version>` and
  `ghcr.io/<owner>/multica-web:<version>`, with the same exact semantic
  version tag. Upstream releases use the `multica-ai` owner; a fork-built
  release is allowed only when its backend and web images share that fork's
  owner and the same version tag. `latest`, `dev`, untagged images, local
  images, source builds, `docker-compose.selfhost.build.yml`, and Compose
  overrides are prohibited in the production path. Optional `collab` uses the
  same owner and version tag.
- Before any backend or frontend recreation, record and review the source
  checkout commit, the `/opt/multica` audit checkout commit, the OCI revision
  labels, and immutable image digests. The paired images must agree on the
  intended revision and version; a tag alone is not release provenance.
- Immediately before recreation, query and record active tasks from the
  production database. Active means `queued`, `dispatched`, `running`,
  `waiting_local_directory`, or `deferred`; defer the release when any exist.
  Repeat the query immediately before a later service recreation because a
  task can start between checks.
- Protect the production PostgreSQL data and upload storage. The release path
  must retain the `pgdata` and `backend_uploads` volumes, must not use
  `down -v`, and must leave unrelated stacks/bridges untouched. A release
  check must confirm both volumes are present before mutation.
- Run [`scripts/multica-release-guard.sh`](scripts/multica-release-guard.sh)
  from the development source checkout as a read-only preflight. It does not
  pull, build, start, recreate, stop, migrate, or delete anything. A failed
  check is a release blocker, not a reason to bypass the guard.

The guard intentionally does not contain credentials or tokens. It may print
commit IDs, image names, OCI revisions, digests, volume names, and the active
task count; do not add connection strings, `.env` contents, or secret-bearing
logs to release evidence.

## Fork Upgrade and Feature Decisions

This checkout carries user-approved chat and project customizations on top of
Multica. "Upgrade Multica" means merge official updates, preserve those
customizations, and publish a new fork release; it does not mean replacing
production with upstream images. Read
[`docs/operations/multica-fork-upgrade.zh.md`](docs/operations/multica-fork-upgrade.zh.md)
before any upstream merge, release, or production deployment.

- Backend contracts, database schema, security fixes, and runtime behavior
  follow upstream. Product-specific UI defaults to the existing fork behavior.
- When upstream ships an equivalent user-facing feature, or a conflict changes
  interaction, storage, permissions, or existing data, stop and present the
  official option, the fork option, and a recommendation. Do not choose for the
  user and do not deploy while the decision is pending.
- Resolve only non-product conflicts automatically. Never delete a custom
  feature, its tests, or its data-compatibility path merely to make a merge
  clean.
- Use monotonically increasing tags of the form `vX.Y.Z-phase1.N`. Never move,
  overwrite, or force-push a tag that has already been released.
- Preserve production `pgdata`, `backend_uploads`, active tasks, and local
  directory bindings. Re-verify the custom-feature checklist after deployment.
- Production credentials and host secrets stay outside the repository.

## Public Repository Writing

This repository is public and history on `main` is permanent. Write PR titles/descriptions, commit messages, code comments (English only), tests, fixtures, docs, and screenshots strictly from what a reader can verify from the code and published product. Reference internal tracking issues by key (`MUL-xxx`) only; never include unpublished business details (pricing, plan limits, costs, vendor terms, customers, roadmap), production data, private repo internals, internal hosts/paths, or exploit steps for unpatched vulnerabilities (use [SECURITY.md](SECURITY.md)). Keep changes scoped without speculative complexity or unrequested internal compatibility shims; follow `.github/PULL_REQUEST_TEMPLATE.md` and attach screenshots/recordings for UI changes.
