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
  - `monitoring.Service.Analytics(ctx, Request) (Response, error)` is at `apps/manager-server/internal/service/monitoring/service.go:943`. With `Include.APIKeyStats` it fetches per-key x per-model stats (`:1190`) and builds `Response.APIKeyStats []APIKeyStatRow` (`buildAPIKeyStats`, `:3593`; row type `:744`, model rows `AccountModelStatRow` `:725`). `Filters.IncludeFailed` is a `*bool` (`:147`).
  - One key hash can appear in several `APIKeyStatRow`s: `buildAPIKeyStats` groups by key hash + source hash + auth index + source + provider (`:3596`).
  - No table stores cost. Every read recomputes it from the current price table (`costForAPIKeyModelStat`, `:4813`), so the same hour can cost differently after a price sync. The receiver keeps a high-water mark for this reason.
  - No (key, hour, model) rollup exists. For a one-hour range the stats come from raw `usage_events` (`APIKeyModelStatsWithFilter`, `internal/repository/usageevent/analytics.go:2376`), which uses the index on `timestamp_ms` (`internal/repository/sqlite/derived_cleanup.go:130`).
  - When raw events of the range were deleted and the per-key stats are not served from a derived source, the response's `Coverage.FidelityLimitations` contains `identity_metrics_require_raw_events` (`service.go:1691`).
  - `api_key_hash` is lowercase hex `sha256(strings.TrimSpace(apiKey))`, unsalted (`hashString`, `internal/usage/event.go:1317`). It equals the receiver's `keyHash`.
  - `settings(key text primary key, value text not null, updated_at_ms integer not null)`; values are JSON under versioned keys. This feature needs no new table and no schema change.
  - `security.Protector` (AES-256-GCM, stored form `enc:v1:<nonce>:<ct>`) is held only by `setting.repository` (`internal/repository/setting/repository.go:36-46`); the existing use is `protectManagerConfig` / `unprotectManagerConfig` (`:400-422`). In production the protector always exists (`internal/app/app.go:38-42`). `testutil.NewStore` opens the store without one, and the protect helpers then pass values through as plaintext.
  - `ManagerConfig` is the wrong home: `managerconfig.Service.Update` re-validates the CPA connection (`internal/service/managerconfig/service.go:112`, `:128`, `:144`), `Get` calls CPA (`:58`, `:65`), and the leftover `ExternalUsageService` field is force-cleared on every merge (`:332-333`).
  - The update check is the structural precedent: `Run(ctx)` timer loop (`internal/service/updatecheck/service.go:327`), a mutex against overlap and status persisted as JSON in `settings` (`:226-256`), started with `go serverApp.AppContext().UpdateCheckService.Run(ctx)` (`cmd/cpa-manager-plus/main.go:268`). Other workers start in the "[startup] starting background workers" block (`main.go:276-291`).
  - Services are fields on `app.Context` (`internal/app/context.go:47-76`), built in the struct literal at `:167-203`.
  - `/usage-service/*` routes are registered directly on the mux (`internal/http/router/router.go:48-58`). Anything unmatched under `/v0/management/` is proxied to CPA (`:129`). Auth is called inside each controller (`middleware.AuthorizePanel`, `internal/http/middleware/auth.go:34`; used by `internal/http/controller/updatecheck/handler.go:16`).
  - Logging is plain `log.Printf` with a tag prefix. gofmt is not enforced by CI and some existing files fail it.
  - Web: Manager Server calls use axios with `Authorization: Bearer <key>`; the small-client precedent is `apps/web/src/features/system/managerUpdateApi.ts`. Base and key come from `usePanelFeatureAvailability()` and `useAuthStore(s => s.managementKey)` (`apps/web/src/features/system/ManagerUpdates.tsx:53-58`, with the demo guard at `:57`). Locales are flat JSON files `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`.
  - Collector status is in memory only; collection gaps are not recorded. Filed as `docs/backlog/collector-gaps-not-recorded.md`. Out of scope.

## Context (from discovery)
- Server files:
  - `apps/manager-server/internal/service/monitoring/service.go`: `Request` (`:117`), `Filters.IncludeFailed` (`:147`), `Include.APIKeyStats` (`:169`), `Response` (`:196`), `AnalyticsCoverage` (`:223`), `AccountModelStatRow` (`:725`), `APIKeyStatRow` (`:744`), `Analytics` (`:943`)
  - `apps/manager-server/internal/service/updatecheck/service.go`: the loop and status precedent
  - `apps/manager-server/internal/repository/setting/repository.go`: `Repository` interface (`:20-34`), `upsertSetting` (`:187`), protect helpers (`:375-422`)
  - `apps/manager-server/internal/repository/setting/update_check.go` and `internal/store/update_check.go`: plaintext JSON state precedent
  - `apps/manager-server/internal/store/store.go:165-176`: `Store.New` wiring of `Settings`
  - `apps/manager-server/internal/app/context.go`, `cmd/cpa-manager-plus/main.go`: wiring and worker start
  - `apps/manager-server/internal/http/router/router.go`, `internal/http/controller/updatecheck/handler.go`: route and controller precedent
  - `apps/manager-server/internal/testutil/`: `NewConfig`, `NewStore`, `EnsureAdminCredential`, `Request`, `DecodeJSON`, `RequireStatus`
  - `apps/manager-server/internal/service/monitoring/service_test.go`: how tests insert events (`db.InsertEvents(ctx, []usage.Event{...})`, e.g. `:164`, `:370`)
- Web files:
  - `apps/web/src/features/system/`: `ManagerUpdatePage.tsx` (status and action precedent, `:182-244`), `ManagerUpdates.tsx`, `managerUpdateApi.ts`, `SystemPage.tsx` (link to `/system/updates` at `:300-306`)
  - `apps/web/src/features/config/components/ManagerConfigPanel.tsx:125-201`: secret field with a "configured" badge, `ToggleSwitch` (`:219-225`)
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
- Take time, sleeping and the HTTP client as injected dependencies so no test waits on a real clock or the network

## Testing Strategy
- **Unit tests**: required for every task (see Development Approach above)
- **Go**: table tests for planning, mapping and chunking with the script's cases; the receiver client against `httptest`; an end-to-end run on a temp SQLite store with inserted usage events and a fake receiver
- **Web**: vitest tests for the page and its API client, next to the source files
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

## Implementation Steps

### Task 1: Hour-bucket math and window planning
- [ ] create package `apps/manager-server/internal/service/usageexport` with `window.go`: `floorToHour`, `formatBucket` (`2026-11-29T11:00:00Z`), `parseHourBucket` (hour-aligned ISO instant with `Z` or an offset; rejects anything else)
- [ ] add the constants from Technical Details (lookback 6 h, catch-up cap 14 days, 400-day receiver limit)
- [ ] implement `planBuckets(now, latestBucket, from)` returning the bucket list (oldest first, up to the current hour inclusive) and the first skipped bucket when the cap cut the range, per "Window" in Technical Details
- [ ] return a typed error for a `from` in the future, a `from` at or beyond 400 days, and a malformed `latestBucket`
- [ ] write table tests for the formatting and parsing helpers (valid forms, offsets, non-hour-aligned, garbage)
- [ ] write table tests for `planBuckets` with the script's cases: no cursor, recent cursor, older cursor, stale cursor capped with the first skipped hour, `from` override not capped, the three error cases
- [ ] run `cd apps/manager-server && go test ./internal/service/usageexport/...` - must pass before task 2

### Task 2: Map an analytics response to upload rows
- [ ] add `mapping.go` with `toUploadModelID(model string) string` per "Long model ids" in Technical Details (UTF-16 code-unit semantics, SHA-256 over the UTF-8 bytes of the whole id)
- [ ] add the upload row types (`uploadModelRow`, `uploadKeyEntry`, `uploadBucket`) with the exact JSON field names of the contract
- [ ] implement `toUploadBucket(bucket string, stats []monitoring.APIKeyStatRow, limitations []string)` per "Mapping" in Technical Details: merge rows of one key hash, sum a repeated model, the empty-model row for a key without models but with usage, skip and count keys without a 64-hex hash, drop and count invalid rows without bringing a dropped key+model back, set `incomplete`
- [ ] write tests for `toUploadModelID` against the golden values in Technical Details (unchanged at 200 units, ASCII, CJK, astral with the dropped high surrogate, mixed)
- [ ] write table tests for `toUploadBucket` with the script's cases: several models, key without models, repeated model summed, invalid hash skipped, no stats is an idle hour, incomplete flag kept with rows, invalid cost variants (NaN, Inf, negative, above 10000), invalid counter (negative, above 2^53-1), a sum that breaks the contract and is not brought back
- [ ] run the package tests - must pass before task 3

### Task 3: Chunk buckets into upload requests
- [ ] add `chunk.go` with `chunkUploads(buckets []uploadBucket) []uploadRequest` per "Chunking" in Technical Details: at most 200 rows per request, an oversized hour split across requests, `checkpoint` only on a request that completes a bucket, idle hours complete immediately, `generatedAt` and `incomplete` copied onto every entry of the hour
- [ ] implement `requestGeneratedAt` (earliest read time among the request's buckets, the checkpoint's read time for a request without buckets, else a fallback) and `analyticsReadMs` (the response's `GeneratedAtMS` clamped into the window between starting and finishing the call)
- [ ] write tests: 450 rows in one hour become 200 + 200 + 50 with the checkpoint only on the last; many small hours packed with each request checkpointed at the last hour it completes; a run of idle hours only yields one request without buckets; consecutive rows of one key stay in one key entry
- [ ] write tests for `requestGeneratedAt` and `analyticsReadMs` (inside the window, clamped below and above, missing server time)
- [ ] write a test that marshals every produced request and asserts the contract limits: at most 200 rows, 200 bucket entries and 200 key entries, no duplicate (bucket, key, model), no unknown fields, `incomplete` absent when false
- [ ] run the package tests - must pass before task 4

### Task 4: Receiver HTTP client with the retry policy
- [ ] add `client.go`: validate and normalize the receiver base URL (HTTPS, HTTP only on `localhost`, `127.0.0.1`, `[::1]`; no query or fragment; trailing slashes trimmed) and the source slug (`^[a-z0-9][a-z0-9-]{0,31}$`)
- [ ] implement `fetchState(ctx)` (`GET /api/service/gateway-usage?source=`) and `upload(ctx, body)` (`POST /api/service/gateway-usage`) with `Authorization: Bearer`, a 60 s request timeout, and a bounded response read
- [ ] implement the retry policy per "Retries" in Technical Details with an injected sleep that honours context cancellation; implement `retryAfter` (seconds or HTTP date, clamped to 1..60 s, 60 s when absent)
- [ ] build errors from the status code plus the receiver's `error` string and at most 10 `details` strings, truncated; replace any occurrence of the service key in an error text with `[redacted]`
- [ ] write tests against `httptest.Server`: 200 state with and without a cursor, 200 upload, 429 with numeric and date `Retry-After`, retryable 503 with growing delay, non-retryable 503, 401, 400 with details, retry budget exhausted after 5, unreadable body, context cancelled during a retry wait
- [ ] write tests for URL and source validation, and a test that a key echoed by the server never appears in the returned error
- [ ] run the package tests - must pass before task 5

### Task 5: Settings and status persistence with an encrypted service key
- [ ] add `apps/manager-server/internal/model/usage_export.go` with `UsageExportSettings` (`Enabled`, `ReceiverBaseURL`, `ServiceKey`, `Source`, `IntervalMinutes`)
- [ ] add `SaveUsageExportSettings` / `LoadUsageExportSettings` to `setting.Repository` (key `usage_export_settings_v1`): protect `ServiceKey` with the repository's protector on save and unprotect on load, following `protectManagerConfig`; pass through when there is no protector
- [ ] add plaintext state functions for key `usage_export_state_v1` following `repository/setting/update_check.go`, and `Store` wrappers for settings and state in `internal/store/usage_export.go`
- [ ] in `usageexport/settings.go` implement the settings merge and validation per "Settings API" in Technical Details (empty submitted key keeps the stored one, `clear_service_key`, enabling requires URL + key + source, interval 1..60 with default 5) and the public view with `service_key_configured`
- [ ] write repository tests with a real `security.Protector`: the stored `settings.value` does not contain the key and carries the `enc:v1:` form; load returns the key; a repository without a protector round-trips plaintext
- [ ] write table tests for merge and validation (keep key, replace key, clear key, enable without key rejected, bad URL, bad source, interval out of range and default) and for the public view never carrying the key
- [ ] run `npm run manager-server:test` - must pass before task 6

### Task 6: One export run
- [ ] add `service.go` with `Service` and its dependencies as small interfaces: the store (settings and state), `Analytics(ctx, monitoring.Request) (monitoring.Response, error)`, `now`, `sleep`, `*http.Client`
- [ ] implement `runOnce(ctx, settings, trigger, from)`: fetch the cursor, plan buckets, call analytics per hour with the request from Technical Details, map each hour with its read time, chunk, upload oldest first, sum `rowsChanged`
- [ ] persist the run status per "Status" in Technical Details: before the run (started), after it (finished, counters, warnings, `last_success_at` or `last_error`); a failed status write must not mask the run's own error
- [ ] stop the run on context cancellation without recording a success; log one `[usage-export]` line per run (counts and outcome, never the key)
- [ ] write an end-to-end test on `testutil.NewStore` with events inserted for several keys and models across three hours and a fake receiver: assert the cursor request, the request bodies (buckets, key hashes, models, counters, cost, `generatedAt`), checkpoint movement and the persisted status
- [ ] write tests for: idle hours only, an hour marked incomplete (stub analytics returning the limitation), a dropped invalid row with the rest still sent, capped catch-up with the first skipped hour in the status, receiver 401 recorded as `last_error`, an analytics error uploads nothing, cancellation mid-run
- [ ] run the package tests with `-race` - must pass before task 7

### Task 7: Schedule loop, manual trigger and overlap guard
- [ ] implement `Run(ctx)`: keep the context for manual runs, wait an initial short delay, then loop on a timer of the configured interval; skip a tick when the export is disabled or not fully configured; reload settings every tick
- [ ] add a wake channel so `SaveSettings` applies a new interval or the enabled flag at once
- [ ] implement `Trigger(from)` for the manual run: reject with a typed error when a run is in progress or the receiver is not configured, validate `from`, start the run in the background on the loop's context and return at once; a manual run is allowed while the export is disabled
- [ ] guard runs with one mutex or atomic flag so a scheduled and a manual run never overlap; expose `running` in `Status`
- [ ] implement `Settings`, `SaveSettings` and `Status` service methods used by the controller
- [ ] write tests with an injected clock/timer seam: a disabled export never calls the receiver, an enabled one runs after the interval, saving settings wakes the loop, a second trigger during a run is rejected, a trigger while disabled runs, `Run` returns on context cancel and an in-flight run stops
- [ ] run the package tests with `-race` - must pass before task 8

### Task 8: HTTP endpoints and wiring
- [ ] add `UsageExportService` to `app.Context` and build it in `internal/app/context.go` from the store and the monitoring service (construct the monitoring service once and share it)
- [ ] add `internal/http/controller/usageexport/handler.go`: `AuthorizePanel`, `Cache-Control: no-store`, `GET ""` (settings + status), `PUT ""` (save settings, body limited with `MaxBytesReader`), `POST "/run"` (optional `from`), per "Settings API" in Technical Details; map validation errors to 400 and the trigger errors to 409
- [ ] register `/usage-service/usage-export` and `/usage-service/usage-export/` in `internal/http/router/router.go` next to the updates routes
- [ ] start the loop in `cmd/cpa-manager-plus/main.go` inside the "[startup] starting background workers" block with `go ...UsageExportService.Run(ctx)`
- [ ] write controller tests with `testutil.Request`: unauthenticated requests get 401, GET on a fresh instance returns disabled defaults and no key, PUT saves and never echoes the key, PUT with bad input is 400, POST /run without configuration is 409, POST /run with a malformed `from` is 400, unknown method is 405
- [ ] write a test that the route is served by Manager Server and not proxied to CPA
- [ ] run `npm run manager-server:test` - must pass before task 9

### Task 9: Panel page
- [ ] add `apps/web/src/features/system/usageExportApi.ts` (types and `getUsageExport`, `saveUsageExport`, `runUsageExport`) following `managerUpdateApi.ts`
- [ ] add `apps/web/src/features/system/UsageExportPage.tsx` with its SCSS module: the form (enabled toggle, receiver URL, service key as a password field with a "configured" badge and a clear action, source, interval), Save, the status block (last success, last error, warnings: skipped keys, dropped rows, incomplete hours, capped catch-up), "Send now" with an optional start hour shown as the UTC hour that will be sent
- [ ] poll the status while a run is in progress and stop when it finishes; wire `useHeaderRefresh`; render nothing network-bound when Manager Server is unavailable or in demo mode (the guard from `ManagerUpdates.tsx:57`)
- [ ] add `apps/web/src/pages/UsageExportPage.tsx`, the route `/system/usage-export` in `router/MainRoutes.tsx`, and a link on `SystemPage.tsx` shown when Manager Server is available
- [ ] add the `usage_export` strings to all four locale files (`en`, `ru`, `zh-CN`, `zh-TW`) with identical key sets
- [ ] write tests for the API client (URLs, methods, auth header, body shapes) and for the page: loads and shows settings without the key, saves, keeps the stored key when the field is left empty, shows the last error and warnings, triggers a run and polls until it ends, disabled state when Manager Server is unavailable
- [ ] write a test that the four locale files have the same `usage_export` keys
- [ ] run `npm run type-check`, `npm run lint`, `npm run test` - must pass before task 10

### Task 10: Verify acceptance criteria
- [ ] verify every item of "Success criteria" in Technical Details against the code and tests
- [ ] verify the service key cannot reach an API response, the status blob or a log line (grep the package for log calls and error construction)
- [ ] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/usageexport/...`
- [ ] run `npm run type-check`, `npm run lint`, `npm run test`
- [ ] run `npm run build` and `npm run check:demo-isolation`
- [ ] run `gofmt -l` on the new and touched Go files - no output

### Task 11: [Final] Update documentation
- [ ] add `apps/docs/en/operations/usage-export.md`: what the feature sends and to whom, the settings, the status and warnings, the manual run with a start hour, the receiver contract in brief, known limitations (events the collector never received are not exported; cost is an estimate from the current price table; all keys are exported)
- [ ] add the Chinese counterpart `apps/docs/operations/usage-export.md`
- [ ] add both pages to the sidebar in `apps/docs/.vitepress/config.ts` next to the update pages
- [ ] mention the feature in `README.md` and `README_CN.md` where Manager Server features are listed, if such a list exists

*Note: loopai automatically moves completed plans to `docs/plans/completed/`*

## Technical Details

### Success criteria
- With the export enabled and configured, Manager Server uploads hourly per-key x per-model totals of all keys to the configured receiver every N minutes, resuming from the receiver's cursor, with requests that satisfy the strict contract below.
- For the same data the Go sender produces the same rows the Node script would: key hashes, model ids including shortened ones, counters, cost, bucket strings, `incomplete` flags, chunking and checkpoints.
- The service key is encrypted at rest and never appears in an API response, the status blob or a log line.
- The panel page saves settings, shows last success, last error and warnings, and can trigger a run, optionally from a given hour.
- Disabled by default: an upgraded instance sends nothing until someone enables it.
- All validation commands pass.

### Non-goals
- Per-key selection or exclusion lists.
- Detecting or reporting lost proxy events or collector gaps (`docs/backlog/collector-gaps-not-recorded.md`; the upload contract has no field for it).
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
| Request timeout | 60 s |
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
`monitoring.Request{ FromMS: hour, ToMS: hour + 3600000, Filters: { IncludeFailed: &true }, Include: { APIKeyStats: true } }`. Read `Response.APIKeyStats`, `Response.GeneratedAtMS` and `Response.Coverage.FidelityLimitations` (Coverage may be nil).

### Mapping
- For each `APIKeyStatRow`: `keyHash = lowercase(trim(APIKeyHash))`. When it does not match `^[0-9a-f]{64}$`, skip the row and count it (traffic without a client key).
- Rows of the same key hash are merged into one key entry.
- With `Models`: one upload row per model under `toUploadModelID(model.Model)`. Fields: `Calls -> calls`, `FailureCalls -> failedCalls`, `InputTokens`, `OutputTokens`, `CachedTokens`, `CacheReadTokens`, `CacheCreationTokens`, `TotalTokens`, `Cost -> costUsd`.
- Without `Models`: one row with the empty model id built from the key-level fields, only when it has usage (cost above 0 or any counter above 0). An invalid key-level row is counted as invalid.
- A model that appears twice for one key is SUMMED (counters and cost).
- A row is invalid when a counter is negative or above 2^53-1, or the cost is NaN, infinite, negative or above 10 000, also after summing. An invalid row is dropped and counted, and a later report of the same key + model must not bring it back.
- A key left without rows is omitted.
- `incomplete = true` when the limitations contain `identity_metrics_require_raw_events`. The rows are still sent and the checkpoint still moves over the hour.
- The script's "malformed response" cases do not apply: the Go input is typed.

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
- Top-level `generatedAt` = the earliest read time among the request's buckets; for a request without buckets, the read time of its checkpoint bucket; else the current time.
- Read time of an hour = `clamp(Response.GeneratedAtMS, before, max(before, after))` where `before` and `after` are the clock around the analytics call; `before` when the response has no usable time.

### Retries
- 429: wait `Retry-After` (integer seconds or an HTTP date; clamp to 1 s..60 s; 60 s when absent or unparseable).
- 503 with `retryable: true` in the JSON body: wait 2 s x (attempt + 1).
- At most 5 retries per request, then the run fails.
- Any other non-2xx answer, a network error or an unreadable 2xx body fails the run at once.
- A failed run moves nothing locally; the next run starts from the receiver's cursor again.

### Settings API
`/usage-service/usage-export`, `AuthorizePanel`, `Cache-Control: no-store`, snake_case JSON like the update-check endpoints.

- `GET` answers:
  ```json
  {
    "settings": { "enabled": false, "receiver_base_url": "", "service_key_configured": false,
                  "source": "", "interval_minutes": 5 },
    "status": { "running": false, "last_started_at": null, "last_finished_at": null,
                "last_success_at": null, "last_error": "", "last_run": null }
  }
  ```
- `PUT` body: `{ "enabled", "receiver_base_url", "service_key", "clear_service_key", "source", "interval_minutes" }`. An empty or absent `service_key` keeps the stored key; `clear_service_key: true` removes it. Enabling requires a valid URL, a stored or submitted key and a valid source. A disabled export may be saved partially filled, but any non-empty field must be valid. Answers the same shape as `GET`. Saving wakes the loop.
- `POST /run` body: `{ "from": "2026-11-01T00:00:00Z" }` (optional). Answers 202 with the `GET` shape and `status.running: true`. 409 when a run is in progress or the receiver is not configured; 400 for a malformed, future or too old `from`. A manual run is allowed while the export is disabled.

### Status
Stored as JSON under `usage_export_state_v1`; `running` is in memory only.

`last_run`: `{ "trigger": "schedule" | "manual", "from_bucket", "to_bucket", "hours", "requests", "rows_sent", "rows_changed", "skipped_keys", "invalid_rows", "invalid_buckets": [up to 5], "incomplete_hours", "incomplete_buckets": [up to 5], "first_skipped_bucket", "receiver_latest_bucket" }`.

- `last_success_at` is set when every upload of the run succeeded, also when the run had warnings.
- `last_error` holds the failure text of the last failed run and is cleared by a successful one.
- Warnings are not errors: skipped keys, dropped rows, incomplete hours and a capped catch-up are shown from `last_run`.

### Secrets
- Settings key `usage_export_settings_v1` holds the settings JSON with `ServiceKey` in the `enc:v1:` form.
- The key is never logged, never placed in the status blob and never returned by the API.

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- Build and deploy the release to the local launchd service on this Mac.
- In the receiver, mint an admin service key with only the scope `gateway-usage:write`.
- On `/system/usage-export`: enter the receiver URL, the service key and a stable source name (for example `cpa-main`), press "Send now" while the export is still disabled, and check the status block.
- In the receiver's organization editor, compare the "unbound keys" list with Manager Server's own analytics for the same hours.
- Enable the export, bind the first project key in the receiver and watch the first settlements.
- Watch the run duration on the live database (about 5 GB): seven one-hour analytics reads every five minutes.

**External system updates**:
- The Node exporter script in the receiver's repository becomes redundant; remove it and its runbook section there in a separate change. It must not run in parallel under a different source name for long: the receiver raises `gateway_usage_source_changed` for one key served by two sources.
- Keep the CLIProxyAPI usage-queue retention at its maximum (3600 s): events the collector did not receive are never exported.
