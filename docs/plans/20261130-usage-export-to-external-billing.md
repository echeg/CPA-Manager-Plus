# Built-in usage export to an external billing receiver

## Overview
- Manager Server gets a built-in exporter that periodically uploads the hourly usage of every client API key (calls, tokens, estimated cost, per model) to an external billing receiver over HTTPS.
- The receiver already exists and is in production: `POST /api/service/gateway-usage` (absolute hourly totals per key x hour x model) and `GET /api/service/gateway-usage?source=<slug>` (resume cursor). The only sender today is a temporary Node script in the receiver's repository that was never installed. It reads Manager Server over HTTP with the full admin key, one analytics request per hour.
- This plan ports that script into Manager Server. No Node, no cron, no admin key leaving the process. The exporter is disabled by default.
- The panel gets a page at `/system/usage-export`: settings (enabled, receiver URL, service key, source name, interval), a status readout (last success, last error, warnings) and a "Send now" action with an optional start hour.
- Which key is billed is decided only on the receiver side, by its key-to-organization bindings. Manager Server knows nothing about organizations and exports all keys.

## Decisions
- **Context**: the sender had to move next to the data. The receiver contract is fixed and strict, so the sender must reproduce the script's behaviour exactly; the open points were where the figures come from, where settings and the secret live, and how the run is scheduled.
- **Direction (user's answer)**: export ALL client keys. No per-key selection or exclusion list.
- **Chosen approach**: a new Go package `apps/manager-server/internal/service/usageexport` with four independently testable parts (hour planning, mapping an analytics response to upload rows, chunking, the receiver HTTP client with retries) plus a service that owns settings, status and the run loop. One run: read the receiver's cursor, call `monitoring.Service.Analytics` in-process once per hour of the window, map and chunk, upload oldest first, persist status.
- **Alternatives not taken** (decided from the code, not judged by the user; open to critique):
  - Source of the figures: a new SQL query over `usage_events` grouped by key x hour x model (it would duplicate the pricing-band CTE and the cost computation); `APIKeyTimelineWithFilter` (returns nil without a key-hash filter).
  - Cursor: an own checkpoint table like `usage_rollup_checkpoints`.
  - Upload rules: a simplified sender instead of a one-to-one port.
  - Settings location: a field in `ManagerConfig`.
  - Service key storage: plaintext through the update-check style free functions; an environment variable.
  - Background run: a worker with a DB lease like codex inspection; a hard-coded interval.
  - Window: exposing lookback and the catch-up cap as settings.
  - Generality: generic webhooks with several receivers or formats.
  - UI placement: a section on the Config page.
  - Network: CPA's `proxy-url` as the model price sync does.
  - Authorization: `AuthorizeAdmin`.
- **Verified facts**:
  - `monitoring.Service.Analytics(ctx, Request) (Response, error)` is at `apps/manager-server/internal/service/monitoring/service.go:943`. With `Include.APIKeyStats` it fetches per-key x per-model stats (`:1190`) and builds `Response.APIKeyStats []APIKeyStatRow` (`buildAPIKeyStats`, `:3593`; row type `:744`, model rows `AccountModelStatRow` `:725`).
  - `Filters.IncludeFailed` is a `*bool` (`:147`); nil means true (`buildFilter`, `:2183-2187`). A request needs `FromMS > 0` and `FromMS < ToMS` (`:954`). `Response.GeneratedAtMS` is the real `time.Now()` taken in the same process (`:1042`).
  - One key hash can appear in several `APIKeyStatRow`s: `buildAPIKeyStats` groups by key hash + source hash + auth index + source + provider (`:3596`). Inside one row the models are unique, and `Models` is never empty: an empty model name is stored under `"-"` (`addAccountModelStat`, `:3951-3954`). So a model can repeat only across merged rows of one key hash, and the Node script received `"-"` for an empty model too.
  - The order of `APIKeyStats` rows is not deterministic for ties: rows are collected from a map and sorted only by last seen time, calls and cost (`:3652-3671`).
  - Per-key stats are served projection-first: `apiKeyModelStatsWithSource` asks the derived reader before the raw query (`:2377-2383`). For a one-hour range the reader goes to `mergeProjectedAPIKeyStats`, which reads the event projection plus the not yet projected raw tail (`internal/repository/usagemonitoring/stats_read.go:122-153`, `:239-243`). Raw `usage_events` alone (`APIKeyModelStatsWithFilter`, `internal/repository/usageevent/analytics.go:2376`) is read only when the projection is unavailable.
  - Consequently `Coverage.FidelityLimitations` contains `identity_metrics_require_raw_events` (`service.go:1687-1691`) only on that fallback, when raw events of the range were also deleted. The `incomplete` flag is therefore rare in production.
  - No table stores cost. Every read recomputes it from the current price table (`costForAPIKeyModelStat`, `:4813`); a model without a price costs 0 (`internal/service/pricing/cost.go:217`). The same hour can cost differently after a price sync. The receiver keeps a high-water mark for this reason and raises its own signal for rows with tokens and zero cost.
  - `api_key_hash` is lowercase hex `sha256(strings.TrimSpace(apiKey))`, unsalted (`hashString`, `internal/usage/event.go:1317`). It equals the receiver's `keyHash`.
  - `settings(key text primary key, value text not null, updated_at_ms integer not null)`; values are JSON under versioned keys. This feature needs no new table and no schema change. `setting.Repository` has one implementation and a shared `upsertSetting` helper (`internal/repository/setting/repository.go:187`); `Store.Settings` is exported (`internal/store/store.go:148`).
  - `security.Protector` (AES-256-GCM, stored form `enc:v1:<nonce>:<ct>`) is held only by `setting.repository` (`repository.go:36-46`); the existing use is `protectManagerConfig` / `unprotectManagerConfig` (`:400-422`). In production the protector always exists (`internal/app/app.go:38-42`). `testutil.NewStore` opens the store without one, and the protect helpers then pass values through as plaintext.
  - The startup guard refuses to start without the data key only when an encrypted CPA connection exists (`internal/repository/sqlite/data_key_guard.go:22-42`). Otherwise a new data key is created silently, and `UnprotectString` then fails on values encrypted with the old one (`internal/security/security.go:169`).
  - `ManagerConfig` is the wrong home: `managerconfig.Service.Update` re-validates the CPA connection (`internal/service/managerconfig/service.go:112`, `:128`, `:144`), `Get` calls CPA (`:58`, `:65`), and the leftover `ExternalUsageService` field is force-cleared on every merge (`:332-333`).
  - Loop precedents: the update check is a `Run(ctx)` timer loop with status persisted as JSON in `settings` (`internal/service/updatecheck/service.go:226-256`, `:327`), started with `go serverApp.AppContext().UpdateCheckService.Run(ctx)` (`cmd/cpa-manager-plus/main.go:268`). The codex inspection worker is the precedent for a user-set interval: a 30 s ticker that asks whether a run is due (`internal/worker/codex_inspection_worker.go:86-99`).
  - Startup and shutdown: the HTTP server serves from `main.go:267`; other workers start in the "[startup] starting background workers" block (`:276-291`), after `db.RunDerivedStartupMaintenance`, which can take long. On shutdown only selected workers are waited for (`:332-349`), through bounded helpers like `stopCodexInspectionWorker` (`:365-379`); `db.Close()` is deferred.
  - Services are fields on `app.Context` (`internal/app/context.go:47-76`), built in the struct literal at `:167-203`; `MonitoringService` is created inline at `:185`, while `managerConfigService` is hoisted into a local variable first (`:146`).
  - `/usage-service/*` routes are registered directly on the mux (`internal/http/router/router.go:48-58`); an unregistered `/usage-service/...` path answers 404. Auth is called inside each controller (`middleware.AuthorizePanel`, `internal/http/middleware/auth.go:34`; used by `internal/http/controller/updatecheck/handler.go:16`).
  - Endpoint tests live in `internal/httpapi` (`update_check_test.go:12-35`), built with `newTestHandler` (`server_test.go:27`), which builds the whole app and never calls any `Run`. A test in a controller package cannot import `httpapi` (import cycle), but it can build `&app.Context{...}` by hand.
  - Logging is plain `log.Printf` with a tag prefix. gofmt is not enforced by CI and some existing files fail it. The module is on Go 1.26, so `context.WithoutCancel` is available.
  - Web: Manager Server calls use axios with `Authorization: Bearer <key>`; the small-client precedent is `apps/web/src/features/system/managerUpdateApi.ts`. Base and key come from `usePanelFeatureAvailability()` and `useAuthStore(s => s.managementKey)` (`apps/web/src/features/system/ManagerUpdates.tsx:53-58`, with the demo guard at `:57`). Locales are nested JSON files `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json` with one top-level object per feature (for example `manager_updates`).
  - Docs: `tests/docsContentIntegrity.test.mjs:44-66` requires the Chinese and English page sets to match and every sidebar link to resolve; it runs under `npm run test:repo` (`package.json:35`). `npm run docs:build` exists (`package.json:26`).
  - Collector status is in memory only; collection gaps are not recorded. Filed as `docs/backlog/collector-gaps-not-recorded.md`. Out of scope.

## Context (from discovery)
- Server files:
  - `apps/manager-server/internal/service/monitoring/service.go`: `Request` (`:117`), `Filters.IncludeFailed` (`:147`), `Include.APIKeyStats` (`:169`), `Response` (`:196`), `AnalyticsCoverage` (`:223`), `AccountModelStatRow` (`:725`), `APIKeyStatRow` (`:744`), `Analytics` (`:943`)
  - `apps/manager-server/internal/service/updatecheck/service.go`: the loop and status precedent
  - `apps/manager-server/internal/worker/codex_inspection_worker.go`: tick-and-due precedent, `StopAndWait`
  - `apps/manager-server/internal/repository/setting/repository.go`: `Repository` interface (`:20-34`), `upsertSetting` (`:187`), protect helpers (`:375-422`)
  - `apps/manager-server/internal/store/store.go:148`, `:165-176`: `Store.Settings`
  - `apps/manager-server/internal/app/context.go`, `cmd/cpa-manager-plus/main.go`: wiring, worker start, shutdown
  - `apps/manager-server/internal/http/router/router.go`, `internal/http/controller/updatecheck/handler.go`: route and controller precedent
  - `apps/manager-server/internal/httpapi/update_check_test.go`, `server_test.go`: endpoint test precedent
  - `apps/manager-server/internal/testutil/`: `NewConfig`, `NewStore`, `EnsureAdminCredential`, `AdminKey`, `Request`, `DecodeJSON`, `RequireStatus`
  - `apps/manager-server/internal/service/monitoring/service_test.go`: how tests seed prices (`db.SaveModelPrices`, `:159`) and insert events (`db.InsertEvents(ctx, []usage.Event{...})`, `:164`, `:370`); its helpers are unexported, so the new package needs its own
- Web files:
  - `apps/web/src/features/system/`: `ManagerUpdatePage.tsx` (status and action precedent, `:182-244`), `ManagerUpdatePage.test.tsx` (mocks at `:19-22`), `ManagerUpdates.tsx`, `managerUpdateApi.ts`, `SystemPage.tsx` (link to `/system/updates` at `:300-306`)
  - `apps/web/src/features/config/components/ManagerConfigPanel.tsx:125-201`: secret field with a "configured" badge, `ToggleSwitch` (`:219-225`)
  - `apps/web/src/components/common/DatabaseMaintenanceBanner.test.tsx:5-8`: importing the four locale files in a test
  - `apps/web/src/pages/ManagerUpdatePage.tsx`, `apps/web/src/router/MainRoutes.tsx:273-274`
  - `apps/web/src/i18n/locales/*.json`
- Docs: `apps/docs/operations/` (Chinese) and `apps/docs/en/operations/` (English), sidebar in `apps/docs/.vitepress/config.ts` (`:48`, `:115`).
- Reference implementation and contract (another repository; the local checkout is 331 commits behind, do NOT pull or modify it): read with `cd /Users/echeg/Projects/LM/fluxgenenerator && git show origin/main:<path>`.
  - `scripts/lib/gatewayUsageExporter.mjs`: the behaviour to port
  - `tests/unit/gateway-usage-exporter.test.ts`: its test cases, to reuse as Go table tests
  - `docs/gateway-usage-billing.md`, `functions/services/gateway-usage/schemas.ts`: the contract
  - Everything a task needs from them is restated in Technical Details below, so a task must not fail when that repository is unreachable.
- Validation commands (repository root unless noted):
  - `npm run manager-server:test`
  - `cd apps/manager-server && go test -race ./internal/service/usageexport/...`
  - `npm run type-check`
  - `npm run lint`
  - `npm run test`
  - `npm run build`
  - `npm run check:demo-isolation`
  - `npm run docs:build`

## Development Approach
- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Make small, focused changes
- **CRITICAL: every task MUST include new/updated tests** for code changes in that task
  - tests are not optional - they are a required part of the checklist
  - write unit tests for new functions/methods
  - write unit tests for modified functions/methods
  - add new test cases for new code paths
  - update existing test cases if behavior changes
  - tests cover both success and error scenarios
- **CRITICAL: all tests must pass before starting next task** - no exceptions
- **CRITICAL: update this plan file when scope changes during implementation**
- Run tests after each change
- Maintain backward compatibility: the exporter is disabled by default and an upgraded instance sends nothing
- gofmt every new or touched Go file; do not reformat unrelated files
- Take the clock, the tick source, sleeping and the HTTP client as injected dependencies. No test may call `time.Sleep`, wait on a real timer or use the network

## Testing Strategy
- **Unit tests**: required for every task (see Development Approach above)
- **Go**: table tests for planning, mapping and chunking with the script's cases; the receiver client against `httptest`; an end-to-end run on a temp SQLite store with seeded prices, inserted usage events and a fake receiver
- **Web**: vitest tests for the API client and the page, next to the source files
- **E2E tests**: the project has no UI-based e2e suite; none are added

## Progress Tracking
- Mark completed items with `[x]` immediately when done
- Add newly discovered tasks with ➕ prefix
- Document issues/blockers with ⚠️ prefix
- Update plan if implementation deviates from original scope
- Keep plan in sync with actual work done

## What Goes Where
- **Implementation Steps** (`[ ]` checkboxes): tasks achievable within this codebase - code changes, tests, documentation updates
- **Post-Completion** (no checkboxes): items requiring external action - manual testing, changes in consuming projects, deployment configs, third-party verifications
- **Checkbox placement**: Checkboxes belong only in Task sections (`### Task N:` or `### Iteration N:`). Do not put checkboxes in Success criteria, Overview, Context, Decisions, or Decision Log — they cause extra loop iterations.

## Decision Log
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Source of the figures: in-process `monitoring.Service.Analytics`, one call per hour with `include.api_key_stats` and `include_failed`. Same figures the script sent, and the incomplete-hour marker comes for free. Evidence: `service/monitoring/service.go:943`, `:1190`, `:1691`, `:3593`, `:4813`; `repository/usageevent/analytics.go:764`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Cursor is kept by the receiver (`GET ?source=`); no local checkpoint is needed for correctness. Evidence: the contract's `latestBucket`; the script is stateless.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - ⚠️ Upload rules are a one-to-one port of the script: chunks of 200, checkpoint only after a completed hour, identical long-model-id shortening, skip keys without a hash, sum repeated models, drop invalid rows. Evidence: `scripts/lib/gatewayUsageExporter.mjs:183`, `:269`, `:354` in the receiver's `origin/main`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Settings live under an own `settings` key behind an own endpoint `/usage-service/usage-export`, not in `ManagerConfig`. Evidence: `service/managerconfig/service.go:112-152` (every update re-validates CPA), `:332-333` (`ExternalUsageService` is force-cleared).
- 2026-11-30 loopai-brainstorm-v2: **accepted** - ⚠️ The service key is encrypted with the same `security.Protector` as the CPA management key, through a new method on `setting.Repository`; the API returns only `service_key_configured`; an empty submitted key keeps the stored one. Evidence: `repository/setting/repository.go:36-46`, `:400-422`; `service/managerconfig/service.go:39-42`, `:315-317`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Background run is a `Run(ctx)` loop on the service like the update check: timer, overlap guard, status as JSON in `settings`; the interval comes from settings (default 5 minutes, 1 to 60). Evidence: `service/updatecheck/service.go:226-256`, `:327`; `cmd/cpa-manager-plus/main.go:268`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Window: lookback 6 hours and catch-up cap 14 days are constants; the manual run accepts a `from` hour. Evidence: the script's `DEFAULT_LOOKBACK_HOURS` and `DEFAULT_MAX_CATCHUP_DAYS`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Generality: one feature "usage export", one receiver, the gateway-usage format; the base URL is configurable and the path is fixed. Evidence: no webhook, sink or outbound mechanism exists in the repository.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - UI placement: an own page `/system/usage-export` linked from the System page. Evidence: `features/system/ManagerUpdatePage.tsx:182-244`, `features/config/components/ManagerConfigPanel.tsx:125-201`, `router/MainRoutes.tsx:274`, `features/system/managerUpdateApi.ts`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Network: an own `http.Client` with a 60 s timeout, HTTPS only (HTTP on loopback), the script's retry policy. Evidence: `gatewayUsageExporter.mjs:513` (the receiver call); `service/updatecheck/service.go:61-67`.
- 2026-11-30 loopai-brainstorm-v2: **accepted** - Authorization: `middleware.AuthorizePanel` for read and write, like the update-check controller. Evidence: `http/controller/updatecheck/handler.go:16`; `http/middleware/auth.go:34`.
- 2026-11-30 grill: **accepted** - Verified facts, Technical Details ("Incomplete hours"), the docs task and Post-Completion now say per-key stats are served projection-first and that `incomplete` is rare; the exporter trusts the monitoring service's limitation marker and tests the flag with a stub - decided by grill: `service/monitoring/service.go:2377-2383`, `:1687-1691`; `repository/usagemonitoring/stats_read.go:122-153`, `:239-243`.
- 2026-11-30 grill: **accepted** - Mapping (Task 2, Technical Details): removed the "key without models" branch, an empty model is exported as `"-"`, a model repeats only across merged rows of one key hash - decided by grill: `service/monitoring/service.go:3650`, `:3951-3954`.
- 2026-11-30 grill: **accepted** - Mapping sorts key entries by key hash and models by upload model id so request bodies are deterministic (Task 2) - decided by grill: `service/monitoring/service.go:3652-3671` (map iteration order for ties).
- 2026-11-30 grill: **accepted** - The service owns a base context created in `New`; `Trigger` no longer depends on `Run`; runs are tracked and `StopAndWait` joins them; the final status is written with a non-cancelled bounded context; `main.go` calls `StopAndWait` on shutdown (Tasks 6, 7, 8) - decided by grill: `cmd/cpa-manager-plus/main.go:267-291`, `:332-349`, `:365-379`; `internal/httpapi/server_test.go:27`.
- 2026-11-30 grill: **accepted** - The loop ticks every 30 s and runs when the interval is due; the wake channel is gone and settings apply at the next tick; the tick source is injected (Task 7, Settings API) - decided by grill: `worker/codex_inspection_worker.go:86-99`; `service/updatecheck/service.go:331` (a hard-wired timer is untestable).
- 2026-11-30 grill: **accepted** - Endpoint tests split: auth and route registration in `internal/httpapi/usage_export_test.go`, success paths in the controller package with a hand-built `app.Context`; the no-op "not proxied to CPA" test is replaced by a route-registration test (Task 8) - decided by grill: `internal/httpapi/update_check_test.go:12-35`; `http/router/router.go:129-131`, `:146`.
- 2026-11-30 grill: **accepted** - A stored key that can no longer be decrypted loads as "not configured" with `service_key_unreadable`, so the page can replace it (Task 5, Settings API) - decided by grill: `repository/sqlite/data_key_guard.go:22-42`; `security/security.go:169`.
- 2026-11-30 grill: **accepted** - The receiver client refuses every redirect and a URL with userinfo (Task 4) - decided by grill: `service/updatecheck/service.go:61-67` (the existing outbound client restricts redirects).
- 2026-11-30 grill: **accepted** - One sanitizer for every error text that is stored or logged, redacting with the run's own key before truncation (Tasks 4, 6) - decided by grill: `service/updatecheck/service.go:31`, `:245-249` (errors are persisted verbatim in the precedent).
- 2026-11-30 grill: **accepted** - Read time of an hour is the injected clock taken just before the analytics call; `analyticsReadMs` and its clamp are dropped (Task 3, Chunking) - decided by grill: `service/monitoring/service.go:1042` (same process, no clock skew).
- 2026-11-30 grill: **accepted** - The analytics request leaves `Filters.IncludeFailed` nil and a test asserts failed calls are exported (Technical Details, Task 6) - decided by grill: `service/monitoring/service.go:147`, `:2183-2187`, `:954`.
- 2026-11-30 grill: **accepted** - Persistence: settings and status are four methods on `setting.Repository` using `upsertSetting`; no free functions and no `Store` wrappers (Task 5) - decided by grill: `repository/setting/repository.go:187`; `store/store.go:148`.
- 2026-11-30 grill: **accepted** - Status trimmed to what the page shows and written once per run (Task 6, Status) - decided by grill: the Overview's readout (last success, last error, warnings).
- 2026-11-30 grill: **accepted** - Tests tightened: contract test decodes into an independent strict struct; per-attempt timeout is a client field; oversized response body; failing status write; corrupt stored status; end-to-end fixture with seeded prices, hour boundaries, failed calls, merged identities, the `"-"` model and a key-less event (Tasks 3, 4, 5, 6) - decided by grill: `service/monitoring/service_test.go:159`, `:5018-5030`; `repository/usageevent/analytics.go:2972`.
- 2026-11-30 grill: **accepted** - The panel task is split into "API client and locales" (Task 9) and "page, route and link" (Task 10); locale files are nested and the parity test compares flattened key paths (Tasks 9, 10) - decided by grill: `i18n/locales/en.json:2`; `components/common/DatabaseMaintenanceBanner.test.tsx:5-8`; `features/system/ManagerUpdatePage.test.tsx:19-22`.
- 2026-11-30 grill: **accepted** - The docs task runs `npm run test:repo` and `npm run docs:build`, and the docs name three more limitations: historical imports outside the lookback, price recomputation, unpriced models (Task 12, Validation commands) - decided by grill: `tests/docsContentIntegrity.test.mjs:44-66`; `package.json:26`, `:35`; `service/usage/service.go:92-115`; `service/pricing/cost.go:217`.
- 2026-11-30 grill: **accepted** - Wiring: hoist `monitoringsvc.New(...)` into a local variable and pass it to both services (Task 8) - decided by grill: `app/context.go:146`, `:185`.
- 2026-11-30 grill: **accepted** - Changing the receiver origin (scheme, host or port) requires the service key to be submitted again; a save that keeps the stored key for a new origin is rejected (Task 5, Settings API, Task 10).
- 2026-11-30 external review: **accepted** - Deviations from the one-to-one port, all on the safe side: a manual `from` after `latestBucket - lookback` (or with a malformed cursor) sends no checkpoint, so the cursor stays and scheduled runs still re-read the cursor's lookback hours, the cursor's own partly read hour included (`window.go` `keepCursor`); a capped run stores `backfill_from` before its first upload, and a failed read of the previous status skips the status write instead of overwriting it; a pending backfill hour the receiver has aged out (400 days) moves to the oldest accepted hour with `backfill_expired: true`, and the gap's end is stored as `backfill_until` so a gap whose every hour aged out is dropped (and logged) instead of offering a useless 400-day resend; a successful manual run clears the backfill only when the receiver URL and source it used are still the configured ones; hours that age out while a long run is still reading are not sent and are counted as `last_run.expired_hours`; a 2xx answer counts only as the contract's acknowledgement (`success: true`, same source, `rowsReceived` = rows sent, and `latestBucket` at or after the request's checkpoint; the state answer must echo the source and carry `latestBucket` as an hour or null); requests are chunked one at a time while uploading; `last_run.hours` counts hours actually read; an undecryptable stored key keeps its ciphertext through saves that do not replace or clear it and still counts as stored for the changed-origin rule; request bodies must be exactly one JSON object; the page refreshes an unedited form from the server, and an edit that is undone, or that matches the latest settings, counts as unedited and refills the form with the latest settings the server reported; hours that age out while a run is sending are dropped from each request before it is sent (with a checkpoint naming them), and a partly sent hour counts once in `expired_hours`; an aged hour whose only rows were invalid also counts there; a manual run from the oldest accepted hour moves a cursor whose lookback hours are older than the receiver accepts; a successful manual run that starts inside a pending gap ends the gap (`backfill_until`) at its start hour; a retry prepares its request again, so an hour that ages out during a retry wait is dropped the same way; hours dropped while sending, and older ones, leave the run's warnings; a manual start hour that ages out between admission and planning moves to the oldest accepted hour; the status names no warning hour the receiver has aged out; the page keeps unsaved edits field by field, and untouched fields follow the latest settings.
- 2026-11-30 external review: **accepted** - Settings carry a `revision` that grows with every save; `GET` reports it, the page sends it back with `PUT`, and a save based on an older revision answers 409 `settings_changed` (a save without `revision` is not checked), after which the page re-reads the settings and keeps the unsaved edits. A refresh clears an edit the latest settings now match, and discards a typed key or pending removal when the receiver shown changes origin under it, asking for the key again. The page re-reads the status shortly after every UTC hour turn. A run's warnings are those of every hour it read, also when a read or an upload fails; hours counted as expired leave them, and a warning names only an hour the receiver still accepts. Expiry while sending is judged per mapped hour each request carries (rows or only its completion), so an hour whose only rows were invalid counts as expired when it aged before the request completing it was sent, and keeps its count otherwise - decided by external review: `UsageExportPage.tsx` (`followServer`), `schedule.go` (`SaveSettings`), `service.go` (`export`, `setWarnings`).
- 2026-11-30 external review: **accepted** - The page compares the receiver address and the source trimmed, as Save sends them, when it decides that an edit matches the latest settings; a refresh that reports no stored key ends a pending key removal; undoing an address edit back to its base, when the latest settings name a receiver on another origin, discards the typed key or pending removal like a refresh does; the hour-turn re-read runs on its own timer that other reads do not re-arm. A run whose reading fails or is cancelled counts the hours it read that have aged past what the receiver accepts as `expired_hours` - decided by external review: `UsageExportPage.tsx` (`followServer`, `dropKeyEditIfReceiverMoved`, `sameValue`), `service.go` (`export`).
- 2026-11-30 external review: **accepted** - An edit that saves as the previous settings did (the receiver address in the server's canonical form, the interval as the whole number Save sends) keeps its text while they stay and follows them once a refresh reports a change, so an unrelated save never writes the old value back; the text is not canonicalized while typing. A run whose upload fails or is cancelled counts every hour it had not completed that aged past what the receiver accepts by the end of the run as `expired_hours`, not only those aged when the last attempt was prepared. A capped run's `first_skipped_bucket` and its log instruction name the oldest skipped hour the receiver still accepts, and the status drops `first_skipped_bucket` once it ages out (`backfill_from` keeps the pending start). An upload acknowledgement with `rowsChanged` above `rowsReceived` fails the run - decided by external review: `UsageExportPage.tsx` (`followServer`, `savesSame`), `service.go` (`export`, `runOnce`), `status.go` (`dropAgedStarts`), `client.go` (`upload`).
- 2026-11-30 external review: **accepted** - The receiver host must be a name of ASCII letters, digits, dots, dashes or underscores, or an IP literal without a zone (`ErrReceiverURLHost`), and the port is stored as a plain number: Go's lower casing turned İ.example into i.example, another host than the one typed. The page derives the canonical address and origin itself for exactly these forms instead of using the browser's URL parser, which maps hosts the server refuses or keeps as typed to other addresses, and keeps any other text as typed. A receiver hour whose offset has hour 24 or more or minute 60 or more is malformed, since time.Parse reads +00:60 as +01:00 - decided by external review: `client.go` (`normalizeReceiverBaseURL`), `window.go` (`parseHourBucket`), `UsageExportPage.tsx` (`canonicalReceiver`).
- 2026-11-30 external review: **accepted** - Receiver answers (state, upload acknowledgement, error body) are read by the contract's exact member names, since encoding/json matches struct fields case-insensitively and a `Success` member would overwrite `success` (`client.go` `decodeMembers`). A receiver hour must be spelled with two-digit fields, a fraction of zeros only and a `Z` or `±hh:mm` offset below 24:00 before time.Parse reads it, since time.Parse takes a one-digit hour and drops fraction digits past the ninth (`window.go` `hourBucketPattern`). The page trims the receiver address, the source and the key of the white space either the browser or Go's strings.TrimSpace counts (U+0085 included) when it saves and compares them (`UsageExportPage.tsx` `trimField`).

## Implementation Steps

### Task 1: Hour-bucket math and window planning
- [x] create package `apps/manager-server/internal/service/usageexport` with `window.go`: `floorToHour`, `formatBucket` (`2026-11-29T11:00:00Z`), `parseHourBucket` (hour-aligned ISO instant with `Z` or an offset; rejects anything else)
- [x] add the constants from Technical Details (lookback 6 h, catch-up cap 14 days, 400-day receiver limit)
- [x] implement `planBuckets(now, latestBucket, from)` returning the bucket list (oldest first, up to the current hour inclusive) and the first skipped bucket when the cap cut the range, per "Window" in Technical Details
- [x] return a typed error for a `from` in the future, a `from` at or beyond 400 days, and a malformed `latestBucket`
- [x] write table tests for the formatting and parsing helpers (valid forms, offsets, non-hour-aligned, garbage)
- [x] write table tests for `planBuckets` with the script's cases: no cursor, recent cursor, older cursor, stale cursor capped with the first skipped hour, `from` override not capped, the three error cases
- [x] run `cd apps/manager-server && go test ./internal/service/usageexport/...` - must pass before task 2

### Task 2: Map an analytics response to upload rows
- [x] add `mapping.go` with `toUploadModelID(model string) string` per "Long model ids" in Technical Details (UTF-16 code-unit semantics, SHA-256 over the UTF-8 bytes of the whole id)
- [x] add the upload row types (`uploadModelRow`, `uploadKeyEntry`, `uploadBucket`) with the exact JSON field names of the contract
- [x] implement `toUploadBucket(bucket string, stats []monitoring.APIKeyStatRow, limitations []string)` per "Mapping" in Technical Details: merge rows of one key hash, sum a model that repeats across the merged rows, skip and count keys without a 64-hex hash, drop and count invalid rows without bringing a dropped key+model back, set `incomplete`
- [x] sort the result: key entries by key hash, models by upload model id (byte order), so equal inputs give equal request bodies
- [x] write tests for `toUploadModelID` against the golden values in Technical Details (unchanged at 200 units, ASCII, CJK, astral with the dropped high surrogate, mixed)
- [x] write table tests for `toUploadBucket`: several models; two rows of one key hash sharing a model are summed; the `"-"` model is sent as is; invalid hash skipped; no stats is an idle hour; incomplete flag kept with rows; invalid cost variants (NaN, Inf, negative, above 10000); invalid counter (negative, above 2^53-1); a sum that breaks the contract and is not brought back; a key left without rows is omitted; input order does not change the output
- [x] run the package tests - must pass before task 3

### Task 3: Chunk buckets into upload requests
- [x] add `chunk.go` with `chunkUploads(buckets []uploadBucket) []uploadRequest` per "Chunking" in Technical Details: at most 200 rows per request, an oversized hour split across requests, `checkpoint` only on a request that completes a bucket, idle hours complete immediately, `generatedAt` and `incomplete` copied onto every entry of the hour
- [x] implement `requestGeneratedAt` (earliest read time among the request's buckets, the checkpoint's read time for a request without buckets, else a fallback)
- [x] write tests: 450 rows in one hour become 200 + 200 + 50 with the checkpoint only on the last; many small hours packed with each request checkpointed at the last hour it completes; a run of idle hours only yields one request without buckets; consecutive rows of one key stay in one key entry
- [x] write tests for `requestGeneratedAt` (several buckets, a checkpoint-only request, the fallback)
- [x] write a contract test: marshal every produced request, then decode it with `json.Decoder.DisallowUnknownFields()` into test-only structs written from "Upload contract" (not the production types); assert at most 200 rows, 200 bucket entries and 200 key entries, no duplicate (bucket, key, model), `incomplete` and `checkpoint` absent from the raw JSON when unset, and `generatedAt` matching `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`
- [x] run the package tests - must pass before task 4

### Task 4: Receiver HTTP client with the retry policy
- [x] add `client.go`: validate and normalize the receiver base URL (HTTPS, HTTP only on `localhost`, `127.0.0.1`, `[::1]`; no userinfo, query or fragment; trailing slashes trimmed) and the source slug (`^[a-z0-9][a-z0-9-]{0,31}$`)
- [x] implement `fetchState(ctx)` (`GET /api/service/gateway-usage?source=`) and `upload(ctx, body)` (`POST /api/service/gateway-usage`) with `Authorization: Bearer`; the timeout is a client field (default 60 s) applied per attempt with `context.WithTimeout`; read at most a bounded number of response bytes; refuse every redirect with `CheckRedirect`
- [x] implement the retry policy per "Retries" in Technical Details with an injected sleep that honours context cancellation; implement `retryAfter` (seconds or HTTP date, clamped to 1..60 s, 60 s when absent)
- [x] add one `sanitizeError(text, key)` used for every error the client returns: replace the service key with `[redacted]` first, then truncate; build receiver errors from the status code plus the receiver's `error` string and at most 10 `details` strings, never from a raw body or a header
- [x] write tests against `httptest.Server`: 200 state with and without a cursor, 200 upload, 429 with numeric and date `Retry-After`, retryable 503 with growing delay, non-retryable 503, 401, 400 with details, retry budget exhausted after 5, unreadable body, a 2xx body above the read limit, context cancelled during a retry wait, a 50 ms timeout against a handler that blocks until the request context is done (fails without retry)
- [x] write redirect tests: same-host, other-host and HTTPS-to-HTTP redirects all fail the request and the redirect target never receives a request
- [x] write tests for URL and source validation (including userinfo), and that a long key echoed by the server or carried by a transport error never appears in the returned error, also after truncation
- [x] run the package tests - must pass before task 5

### Task 5: Settings and status persistence with an encrypted service key
- [x] add `apps/manager-server/internal/model/usage_export.go` with `UsageExportSettings` (`Enabled`, `ReceiverBaseURL`, `ServiceKey`, `Source`, `IntervalMinutes`)
- [x] add `SaveUsageExportSettings` / `LoadUsageExportSettings` (key `usage_export_settings_v1`) and `SaveUsageExportState` / `LoadUsageExportState` (key `usage_export_state_v1`, raw JSON bytes) to `setting.Repository`, all writing through `upsertSetting`; no free functions and no `Store` wrappers: the service reaches them through `store.Settings`
- [x] protect `ServiceKey` with the repository's protector on save and unprotect on load, following `protectManagerConfig`; pass through when there is no protector; when unprotecting fails, return the settings with an empty key plus an "unreadable" marker and log one `[usage-export]` line without the value
- [x] in `usageexport/settings.go` implement the settings merge and validation per "Settings API" in Technical Details: empty submitted key keeps the stored one, `clear_service_key`, a changed receiver origin requires a submitted key, enabling requires URL + key + source, interval 1..60 with default 5; and the public view with `service_key_configured` and `service_key_unreadable`
- [x] write repository tests with a real `security.Protector`: the stored `settings.value` does not contain the key and carries the `enc:v1:` form; load returns the key; a repository without a protector round-trips plaintext; loading with a different protector yields an empty key and the unreadable marker, and a following save with a new key succeeds
- [x] write table tests for merge and validation: keep key, replace key, clear key, enable without key rejected, same origin with a changed path keeps the key, changed scheme / host / port without a key rejected with the specific error and accepted with a key, bad URL, bad source, interval out of range and default; the public view never carries the key
- [x] write a test that a corrupt `usage_export_state_v1` value is treated as "no status yet" and logged, not returned as an error
- [x] run `npm run manager-server:test` - must pass before task 6
- ➕ added `usageexport/status.go` (`storedState`, `Status`, `RunSummary`, `loadState`) so the corrupt-state test has its target; Task 6 writes the status through it. Save errors are `*SettingsError{Code, Err}` with codes `receiver_url_invalid`, `source_invalid`, `interval_invalid`, `service_key_required`, `service_key_required_for_new_receiver`, `service_key_conflict` (key and clear together) for Task 8 to map to 400. A key stored without a receiver URL is not carried to a newly entered URL; removing the URL keeps the key. The `usageexport` package imports `model` as `appmodel` because `mapping_test.go` declares a `model` helper

### Task 6: One export run
- [x] add `service.go` with `Service` and its dependencies as small interfaces: the settings store (settings and state), `Analytics(ctx, monitoring.Request) (monitoring.Response, error)`, `now func() time.Time`, `sleep`, `after func(time.Duration) <-chan time.Time` (default `time.After`), an initial-delay field, `*http.Client`
- [x] implement `runOnce(ctx, settings, trigger, from)`: fetch the cursor, plan buckets, call analytics per hour with the request from Technical Details, take each hour's read time from `now()` just before its call, map, chunk, upload oldest first, sum `rowsChanged`
- [x] persist the run status once, after the run, per "Status" in Technical Details, using `context.WithoutCancel(ctx)` with a 5 s timeout so a cancelled run still records its outcome; a failed status write must not mask the run's own error
- [x] pass every error through the sanitizer with the key the run started with before it is stored or logged; log one `[usage-export]` line per run (counts and outcome, never the key)
- [x] write an end-to-end test on `testutil.NewStore` with a local `exportEvent(...)` helper (64-hex `APIKeyHash` and `EventHash`), prices seeded with `db.SaveModelPrices` before the events, and a fake receiver: assert the cursor request, the request bodies (buckets, key hashes, models, counters, `costUsd` equal to the value computed from the seeded price, `generatedAt` from the fake clock), checkpoint movement and the persisted status
- [x] cover the boundaries in that fixture: events exactly at an hour start, 1 ms before the next hour and at the next hour start land in the right buckets; a failed call with tokens counts in `calls` and `failedCalls`; one key under two auth indices is one key entry; an event with an empty model is exported as `"-"`; an event without a key hash is skipped and counted
- [x] write tests for: idle hours only, an hour marked incomplete (stub analytics returning the limitation), a dropped invalid row with the rest still sent, capped catch-up with the first skipped hour in the status, receiver 401 recorded as `last_error`, an analytics error uploads nothing, cancellation mid-run still persists `last_error`, a store stub whose state save fails (a failed run still returns its own error; a successful run returns the save error)
- [x] run the package tests with `-race` - must pass before task 7
- ➕ `New(store, analytics)` already sets the defaults (`time.Now`, `sleepContext`, `time.After`, a 1-minute initial delay, a 60 s per-attempt `requestTimeout` field); Task 7 adds the base context to it. `runOnce` reads every hour before the first upload, so an analytics error uploads nothing. A failed run keeps the previous `last_success_at`; a failed read of the previous status is logged and overwritten. The test `stateStore` stub gained `saveErr`

### Task 7: Schedule loop, manual trigger and shutdown
- [x] `New` creates a base context owned by the service; every run uses it, so a manual run never depends on `Run` having started
- [x] implement `Run(ctx)`: wait the initial delay, then tick every 30 s through the injected `after`; on a tick reload settings and start a scheduled run when the export is enabled, fully configured, no run is in progress and the configured interval has passed since the last scheduled run started (the first tick after start is always due); return when `ctx` or the base context is done
- [x] implement `Trigger(from)` for the manual run: reject with typed errors when a run is in progress, the receiver is not configured or the service is stopping; validate `from`; start the run in the background and return at once; a manual run is allowed while the export is disabled
- [x] guard runs with one flag so a scheduled and a manual run never overlap; track them with a `sync.WaitGroup`; expose `running` in `Status`
- [x] implement `StopAndWait(ctx) error`: refuse new triggers, cancel the base context and wait for an in-flight run until `ctx` ends
- [x] implement the `Settings`, `SaveSettings` and `Status` service methods used by the controller
- [x] write tests driven by a fake `after` channel that records the requested durations (assert the initial delay, then 30 s ticks): a disabled export never calls the receiver; an enabled one runs on the first tick and again only after the interval; a changed interval or enabled flag applies at the next tick; a tick during a run starts nothing
- [x] write tests with the stub analytics blocked on a channel the test controls: a second trigger during a run is rejected; a trigger while disabled runs; a trigger before `Run` was ever called completes and records status; `StopAndWait` cancels an in-flight run, waits for it and a later trigger is rejected; `Run` returns on context cancel
- [x] run the package tests with `-race` - must pass before task 8
- ➕ the loop, trigger and service methods live in `usageexport/schedule.go`. The signature is `Trigger(ctx, from string) error`: ctx only bounds the settings read, and an empty `from` means "use the cursor". Errors for Task 8: `ErrFromMalformed`, `ErrFromInFuture`, `ErrFromTooOld` map to 400; `ErrRunInProgress`, `ErrNotConfigured`, `ErrStopping` map to 409. Scheduled runs also start in the background, so a tick during any run starts nothing. A tick refused because a manual run is in progress does not move the schedule. `SaveSettings` returns `*SettingsError` for 400s. The `Settings`, `SaveSettings` and `Status` methods are exported.

### Task 8: HTTP endpoints and wiring
- [x] in `internal/app/context.go` move `monitoringsvc.New(...)` into a local `monitoringService` before the struct literal (like `managerConfigService`), assign it to `MonitoringService`, add the `UsageExportService` field and build it from `st.Settings` and `monitoringService`
- [x] add `internal/http/controller/usageexport/handler.go`: `AuthorizePanel`, `Cache-Control: no-store`, `GET ""` (settings + status), `PUT ""` (save settings, body limited with `MaxBytesReader`), `POST "/run"` (optional `from`), per "Settings API" in Technical Details; map validation errors to 400 and the trigger errors to 409
- [x] register `/usage-service/usage-export` and `/usage-service/usage-export/` in `internal/http/router/router.go` next to the updates routes
- [x] in `cmd/cpa-manager-plus/main.go` start the loop inside the "[startup] starting background workers" block with `go ...UsageExportService.Run(ctx)`, and call `StopAndWait` in the shutdown sequence through a bounded helper like `stopCodexInspectionWorker`
- [x] write controller-package tests with a hand-built `&app.Context{AdminAuthService: ..., UsageExportService: ...}` (service on `testutil.NewStore`, a stub analytics and an `httptest` receiver): `PUT` with enable and a key then `GET` shows `service_key_configured: true` and no key; `PUT` with bad input is 400; `PUT` changing the receiver origin without a key is 400 with the specific error; `POST /run` answers 202 with `status.running: true`; a second `POST /run` while the first is blocked is 409; `POST /run` with a malformed `from` is 400
- [x] write `internal/httpapi/usage_export_test.go` with `newTestHandler`: every path answers 401 without the admin key; with it `GET /usage-service/usage-export` returns the disabled defaults with `Cache-Control: no-store`, `POST /usage-service/usage-export/run` returns 409 (not configured) and not 404, and an unknown method or suffix returns 405
- [x] run `npm run manager-server:test` - must pass before task 9
- ➕ errors answer `{"error","code"}`: 400 settings errors carry the service `SettingsError.Code`; `invalid_request` for an unreadable body; `/run` uses `run_in_progress`, `not_configured`, `stopping` (409) and `from_malformed`, `from_in_future`, `from_too_old` (400). An empty `/run` body is allowed. Storage failures answer 503 with a generic text. The 202 answer reports `status.running: true` even if the run already finished, so the page always polls at least once. Shutdown uses `stopUsageExportService` (10 s bound) right after the codex inspection worker stops.

### Task 9: Panel API client and locale strings
- [x] add `apps/web/src/features/system/usageExportApi.ts` (response and request types, `getUsageExport`, `saveUsageExport`, `runUsageExport`) following `managerUpdateApi.ts`
- [x] add a top-level `usage_export` object with the page's strings to all four locale files (`en`, `ru`, `zh-CN`, `zh-TW`)
- [x] write tests for the API client with `vi.mock('axios')`: URL, method, Bearer header and body for each call, and that an error response is surfaced with its server message
- [x] write a test that imports the four locale files (as `DatabaseMaintenanceBanner.test.tsx` does) and asserts the flattened key paths under `usage_export` are identical
- [x] run `npm run type-check`, `npm run lint`, `npm run test:web` - must pass before task 10

### Task 10: Panel page, route and link
- [x] add `apps/web/src/features/system/UsageExportPage.tsx` with its SCSS module: the form (enabled toggle, receiver URL, service key as a password field with a "configured" badge and a clear action, source, interval) and Save
- [x] show the status block (last success, last error, warnings: skipped keys, dropped rows, incomplete hours, capped catch-up, each with its first affected hour where the status has one), a notice when the stored key is unreadable, and the server's message when a changed receiver address needs the key again
- [x] add "Send now" with an optional start hour, shown as the UTC hour that will be sent; poll the status while a run is in progress and stop when it finishes; wire `useHeaderRefresh`
- [x] render nothing network-bound when Manager Server is unavailable or in demo mode (the guard from `ManagerUpdates.tsx:57`)
- [x] add `apps/web/src/pages/UsageExportPage.tsx`, the route `/system/usage-export` in `router/MainRoutes.tsx`, and a link on `SystemPage.tsx` shown when Manager Server is available
- [x] write page tests that mock `./usageExportApi` and `@/hooks/useHeaderRefresh` as `ManagerUpdatePage.test.tsx` does: loads and shows settings without the key; saves; keeps the stored key when the field is left empty; shows the last error and warnings; shows the unreadable-key notice; shows the server error for a changed address without a key; disabled state when Manager Server is unavailable
- [x] write a polling test with `vi.useFakeTimers()`: "Send now" triggers a run, the page polls until `running` is false and then stops
- [x] run `npm run type-check`, `npm run lint`, `npm run test:web` - must pass before task 11
- ➕ the start-hour helpers live in `features/system/usageExportHours.ts` (datetime-local value read as UTC, floored to the hour, tested in `usageExportHours.test.ts`). The page polls every 2 s (`USAGE_EXPORT_POLL_INTERVAL_MS`); the form is filled from the first answer and after a save, so polling and header refresh keep unsaved edits. A changed-address save error shows the server message plus a localized error on the key field. The System page link is a quick-link card shown when `useManagerUpdates().available` (same Manager Server and demo guard). The locale key `usage_export.open` is unused.

### Task 11: Verify acceptance criteria
- [x] verify every item of "Success criteria" in Technical Details against the code and tests
- [x] verify the service key cannot reach an API response, the status blob or a log line (grep the package for log calls and error construction)
- [x] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/usageexport/...`
- [x] run `npm run type-check`, `npm run lint`, `npm run test`
- [x] run `npm run build` and `npm run check:demo-isolation`
- [x] run `gofmt -l` on the new and touched Go files - no output
- ➕ verified: service key reaches no API response (`SettingsView` has no key field; `SettingsError` texts are fixed), no status blob (`last_error` is `sanitizeError` output) and no log line (run/outcome/status-save logs are sanitized; retry, settings, decrypt and storage logs carry no key; protector errors are fixed strings). A changed receiver origin needs the key again (`mergeSettings`), and redirects are refused (`newReceiverClient`). Go tests, `-race`, type-check, lint, test (5838 + 266), build, demo-isolation and gofmt all pass

### Task 12: [Final] Update documentation
- [x] add `apps/docs/en/operations/usage-export.md`: what the feature sends and to whom, the settings (including that a changed receiver address needs the key again), the status and warnings, the manual run with a start hour, the receiver contract in brief
- [x] list the known limitations there: all keys are exported; events the collector never received are not exported; events imported or arriving outside the 6-hour lookback need a manual run from their hour; cost is an estimate from the current price table, the receiver bills the highest cost it saw, so a later price increase inside the lookback is charged and a decrease is not refunded; a model without a price is exported with cost 0; `incomplete` hours are rare
- [x] add the Chinese counterpart `apps/docs/operations/usage-export.md`
- [x] add both pages to the sidebar in `apps/docs/.vitepress/config.ts` next to the update pages
- [x] mention the feature in `README.md` and `README_CN.md` where Manager Server features are listed, if such a list exists
- [x] run `npm run test:repo` and `npm run docs:build` - must pass

*Note: loopai automatically moves completed plans to `docs/plans/completed/`*

## Technical Details

### Success criteria
- With the export enabled and configured, Manager Server uploads hourly per-key x per-model totals of all keys to the configured receiver every N minutes, resuming from the receiver's cursor, with requests that satisfy the strict contract below.
- For the same data the Go sender produces the same rows the Node script would: key hashes, model ids including shortened ones, counters, cost, bucket strings, `incomplete` flags and checkpoints. Row order inside a request may differ; the contract does not depend on it.
- The service key is encrypted at rest and never appears in an API response, the status blob or a log line, and it is never sent to a receiver origin it was not entered for.
- The panel page saves settings, shows last success, last error and warnings, and can trigger a run, optionally from a given hour.
- Disabled by default: an upgraded instance sends nothing until someone enables it.
- All validation commands pass.

### Non-goals
- Per-key selection or exclusion lists.
- Detecting or reporting lost proxy events or collector gaps (`docs/backlog/collector-gaps-not-recorded.md`; the upload contract has no field for it).
- Replaying hours automatically after a historical import; a local warning for unpriced models (the receiver raises its own).
- Any change to the receiver's repository, including removing the Node script.
- Generic webhooks, multiple receivers, other formats.
- A local checkpoint table; configurable lookback or catch-up cap.
- Deploying to the local launchd service; minting the receiver's service key.

### Constants
| Name | Value |
|---|---|
| Rows per upload | 200 |
| Model id length limit | 200 UTF-16 code units |
| Row cost cap | 10 000 USD |
| Lookback | 6 hours |
| Catch-up cap | 14 days |
| Receiver age limit | 400 days |
| Retries per request | 5 |
| Retry-After clamp | 1 s to 60 s |
| Retryable 503 delay | 2 s x (attempt + 1) |
| Request timeout | 60 s per attempt |
| Loop tick | 30 s |
| Default interval | 5 minutes (allowed 1 to 60) |
| Counter upper bound | 2^53 - 1 |

### Upload contract
`POST {base}/api/service/gateway-usage`, `Authorization: Bearer <service key>`, JSON, STRICT (an unknown field is a 400), at most 1 MiB:

```json
{
  "source": "cpa-main",
  "generatedAt": "2026-11-29T12:05:00.000Z",
  "checkpoint": "2026-11-29T12:00:00Z",
  "buckets": [
    {
      "bucket": "2026-11-29T11:00:00Z",
      "generatedAt": "2026-11-29T12:04:10.000Z",
      "incomplete": true,
      "keys": [
        {
          "keyHash": "<64 lowercase hex>",
          "models": [
            { "model": "claude-fable-5-2", "calls": 12, "failedCalls": 1,
              "inputTokens": 1000, "outputTokens": 400, "cachedTokens": 0,
              "cacheReadTokens": 0, "cacheCreationTokens": 0, "totalTokens": 1400,
              "costUsd": 0.0421 }
          ]
        }
      ]
    }
  ]
}
```

- `source`: `^[a-z0-9][a-z0-9-]{0,31}$`.
- `bucket`, `checkpoint`: hour-aligned UTC, at most 1 hour in the future, not older than 400 days. Format buckets as `2006-01-02T15:00:00Z`.
- `generatedAt` (top level and per bucket): at most 10 minutes in the future. Format as JavaScript's `toISOString()` (`2006-01-02T15:04:05.000Z`).
- `incomplete`: send only when true. `checkpoint`: omit when the request completes no bucket.
- `model`: at most 200 UTF-16 code units; the empty string is allowed. Counters: integers 0 to 2^53-1. `costUsd`: finite, 0 to 10 000.
- At most 200 model rows, 200 bucket entries and 200 key entries per request. `buckets` and `keys` may be empty. A duplicate (key, model) inside one bucket is a 400.
- Values are ABSOLUTE totals of the hour as of its `generatedAt` (lower bounds when `incomplete`). Re-sending is always safe: the receiver charges only cost growth.
- `checkpoint` says every bucket up to and including it was fully sent.
- Responses: `200 { success, source, rowsReceived, rowsChanged, latestBucket }`; `400 { error, details }`; `413`; `503 { error, retryable: true }` (retry is safe); `503 { error }` without `retryable` (the receiver is not configured: stop); `401` / `403`; `429` with `Retry-After`.
- `GET {base}/api/service/gateway-usage?source=<slug>` answers `{ source, latestBucket, lastUploadAt }`, nulls for an unknown source.
- `keyHash` is the lowercase hex SHA-256 of the trimmed key = Manager Server's `api_key_hash`.

### Window
- `nowHour = floor(now)`.
- With `from`: reject when `from > nowHour` or `from <= nowHour - 400 days`; otherwise `start = from`, not capped.
- Without `from`: `byLookback = nowHour - 6 h`; `wanted = byLookback` without a cursor, else `min(byLookback, latestBucket - 6 h)`; `cap = nowHour - 14 days`; when `wanted < cap`, `start = cap` and the first skipped bucket is `wanted`; else `start = wanted`.
- Buckets run from `start` to `nowHour` inclusive, oldest first.

### Analytics request per hour
`monitoring.Request{ FromMS: hour, ToMS: hour + 3600000, Include: monitoring.Include{APIKeyStats: true} }`. Leave `Filters.IncludeFailed` nil: nil means failed calls are included. `FromMS` must be above 0, which the 400-day limit guarantees. Read `Response.APIKeyStats` and `Response.Coverage.FidelityLimitations` (Coverage may be nil). The range is `[hour, hour + 1h)`.

### Mapping
- For each `APIKeyStatRow`: `keyHash = lowercase(trim(APIKeyHash))`. When it does not match `^[0-9a-f]{64}$`, skip the row and count it (traffic without a client key).
- Rows of the same key hash are merged into one key entry.
- One upload row per entry of `Models` under `toUploadModelID(model.Model)`. Fields: `Calls -> calls`, `FailureCalls -> failedCalls`, `InputTokens`, `OutputTokens`, `CachedTokens`, `CacheReadTokens`, `CacheCreationTokens`, `TotalTokens`, `Cost -> costUsd`.
- `Models` is never empty in this repository and an empty model name arrives as `"-"`; it is sent as `"-"`. A row with no models yields no upload rows.
- A model that appears in several merged rows of one key hash is SUMMED (counters and cost).
- A row is invalid when a counter is negative or above 2^53-1, or the cost is NaN, infinite, negative or above 10 000, also after summing. An invalid row is dropped and counted, and a later report of the same key + model must not bring it back.
- A key left without rows is omitted.
- Output order: key entries by key hash, models by upload model id. The contract does not depend on order; sorting only makes requests reproducible.
- The script's "malformed response" and "key without models" cases do not apply: the Go input is typed and always carries models.

### Incomplete hours
- `incomplete = true` when the limitations contain `identity_metrics_require_raw_events`. The rows are still sent and the checkpoint still moves over the hour.
- This is rare: per-key stats are served from the event projection, which is kept when raw events are archived. The marker appears only when the projection is unavailable and raw events of the hour were deleted.
- The exporter trusts the marker; how the monitoring service derives it is tested in its own package.

### Long model ids
- Length is measured in UTF-16 code units (JavaScript `string.length`), not bytes or runes.
- At or below 200 units: unchanged.
- Above 200: `prefix` = the first 183 code units; when the last of them is a high surrogate (0xD800 to 0xDBFF), drop it; result = `prefix` + `~` + the first 16 hex characters of SHA-256 over the UTF-8 bytes of the WHOLE id.
- Golden values computed with the reference script (`toUploadModelId`):

| Input | Units in | Prefix units | Suffix | Units out |
|---|---|---|---|---|
| `"a"` x 200 | 200 | unchanged | none | 200 |
| `"a"` x 201 | 201 | 183 | `~a92efd82109373e5` | 200 |
| `"m"` + `"a"` x 250 | 251 | 183 | `~390cf2d51678c148` | 200 |
| `"模"` x 210 | 210 | 183 | `~c6c45459da0ed01b` | 200 |
| `"😀"` x 105 | 210 | 182 | `~c6d6e09ac8f42789` | 199 |
| `"a"` + `"😀"` x 105 | 211 | 183 | `~05cefc315241fe78` | 200 |
| `"claude-"` + `"é"` x 100 + `"😀"` x 60 | 227 | 183 | `~89c26e0558438902` | 200 |

  In every changed case the output's prefix equals the first `Prefix units` code units of the input.

### Chunking
- Process buckets oldest first, idle ones included. Flatten each bucket's rows in order (key by key, model by model).
- Fill the current request up to 200 rows; when full, flush and continue the same bucket in the next request.
- Within one request entry of a bucket, consecutive rows of one key share one key entry.
- After the last row of a bucket (or at once for an idle bucket) mark the bucket completed in the current request. On flush, a request carries `checkpoint` = the last bucket it completed, or no checkpoint.
- After the loop, flush when the request has rows or a completed bucket. So a run over idle hours only sends one request with `buckets: []` and a checkpoint.
- Read time of an hour = the injected clock taken just before that hour's analytics call. It becomes the bucket's `generatedAt`.
- Top-level `generatedAt` = the earliest read time among the request's buckets; for a request without buckets, the read time of its checkpoint bucket; else the current time.

### Retries
- 429: wait `Retry-After` (integer seconds or an HTTP date; clamp to 1 s..60 s; 60 s when absent or unparseable).
- 503 with `retryable: true` in the JSON body: wait 2 s x (attempt + 1).
- At most 5 retries per request, then the run fails.
- Any other non-2xx answer, a redirect, a network error, a timeout or an unreadable 2xx body fails the run at once.
- A failed run moves nothing locally; the next run starts from the receiver's cursor again.

### Scheduling
- The loop ticks every 30 s. A tick starts a scheduled run when the export is enabled and fully configured, no run is in progress, and the configured interval has passed since the last scheduled run started. The first tick after the initial delay is always due.
- Settings are reloaded on every tick, so a change applies within 30 s. There is no wake signal.
- A manual run does not move the schedule.
- Every run uses the service's base context. `StopAndWait` cancels it and joins the run; an interrupted run records `last_error` and the next start resumes from the receiver's cursor.

### Settings API
`/usage-service/usage-export`, `AuthorizePanel`, `Cache-Control: no-store`, snake_case JSON like the update-check endpoints.

- `GET` answers:
  ```json
  {
    "settings": { "enabled": false, "receiver_base_url": "", "service_key_configured": false,
                  "service_key_unreadable": false, "source": "", "interval_minutes": 5 },
    "status": { "running": false, "last_finished_at": null, "last_success_at": null,
                "last_error": "", "last_run": null, "backfill_from": null }
  }
  ```
- `PUT` body: `{ "enabled", "receiver_base_url", "service_key", "clear_service_key", "source", "interval_minutes" }`. Answers the same shape as `GET`.
  - An empty or absent `service_key` keeps the stored key; `clear_service_key: true` removes it.
  - ⚠️ When a key is stored and the normalized receiver origin (scheme, host, port) differs from the stored one, the request must carry `service_key` or `clear_service_key: true`. Otherwise it is rejected with 400 and the error code `service_key_required_for_new_receiver`. A changed path on the same origin keeps the key.
  - Enabling requires a valid URL, a stored or submitted key and a valid source. A disabled export may be saved partially filled, but any non-empty field must be valid.
  - A stored key that cannot be decrypted is reported as `service_key_configured: false`, `service_key_unreadable: true`; the export does not run until a new key is saved.
- `POST /run` body: `{ "from": "2026-11-01T00:00:00Z" }` (optional). Answers 202 with the `GET` shape and `status.running: true`. 409 when a run is in progress, the receiver is not configured or the service is stopping; 400 for a malformed, future or too old `from`. A manual run is allowed while the export is disabled.

### Status
Stored as JSON under `usage_export_state_v1`, written once per run, after it; `running` is in memory only. A stored value that cannot be parsed is treated as "no status yet".

`last_run`: `{ "trigger": "schedule" | "manual", "hours", "rows_sent", "rows_changed", "skipped_keys", "invalid_rows", "first_invalid_bucket", "incomplete_hours", "first_incomplete_bucket", "first_skipped_bucket" }`.

`backfill_from`: the oldest hour a capped catch-up left unsent, or null. A capped run moves the receiver's cursor past the gap, so the next `last_run` no longer names it; `backfill_from` keeps the oldest such hour across runs and is cleared only by a successful manual run whose `from` is at or before it.

- `last_success_at` is set when every upload of the run succeeded, also when the run had warnings.
- `last_error` holds the sanitized failure text of the last failed run and is cleared by a successful one.
- Warnings are not errors: skipped keys, dropped rows and incomplete hours are shown from `last_run`; a capped catch-up is shown from `backfill_from`. The `first_*_bucket` values and `backfill_from` name the hour to pass as `from` in a manual run. The run log line carries the first invalid, incomplete and skipped hours, and a capped run logs the hour to backfill from.

### Secrets
- Settings key `usage_export_settings_v1` holds the settings JSON with `ServiceKey` in the `enc:v1:` form.
- The key is never logged, never placed in the status blob and never returned by the API.
- Every error text that is stored or logged passes one sanitizer that replaces the run's key with `[redacted]` before truncating.
- The client follows no redirects, and the key is only ever sent to the origin it was saved for.

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- Build and deploy the release to the local launchd service on this Mac.
- In the receiver, mint an admin service key with only the scope `gateway-usage:write`.
- On `/system/usage-export`: enter the receiver URL, the service key and a stable source name (for example `cpa-main`), press "Send now" while the export is still disabled, and check the status block.
- In the receiver's organization editor, compare the "unbound keys" list with Manager Server's own analytics for the same hours.
- Enable the export, bind the first project key in the receiver and watch the first settlements.
- Watch the run duration on the live database (about 5 GB): seven one-hour reads of the event projection every five minutes should take well under a second each.

**External system updates**:
- The Node exporter script in the receiver's repository becomes redundant; remove it and its runbook section there in a separate change. It must not run in parallel under a different source name for long: the receiver raises `gateway_usage_source_changed` for one key served by two sources.
- Keep the CLIProxyAPI usage-queue retention at its maximum (3600 s): events the collector did not receive are never exported.
