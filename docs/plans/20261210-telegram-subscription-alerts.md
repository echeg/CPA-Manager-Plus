# Telegram alerts for subscription health, pool capacity, forecast and fallback

## Overview
- Manager Server gets a general alerting mechanism that sends Telegram messages without an open browser. A message goes out when:
  - a Claude or Codex subscription stops answering;
  - a provider's pool of subscriptions drops to a few available ones;
  - the pool is forecast to run out within a horizon (default 12 h);
  - requests start going to the API-key fallback.
- Each condition also sends one recovery message.
- Today nothing tells the user that subscriptions are failing, that the pool is running dry, or that paid API-key fallback has taken over. They find out from client errors or the bill.
- The mechanism is generic: detectors report condition states, an engine deduplicates them and sends only transitions, and a `Notifier` interface delivers them. Telegram is the first and only notifier.
- Data comes from two sources, with no CPA backend change. The first is the usage events the collector already fans out to workers. The second is a 60 s poll of CPA `/v8/management/credentials` and `/v8/management/routing/profiles`.
- The panel gets a page at `/system/alerts` with settings, a "Send test" button, current and recent alerts, and the latest forecast per provider. Alerts are disabled by default.

## Decisions
- **Context**: the user asked for a separate, general alert mechanism that notifies in Telegram when a subscription falls off (401/429, "stops answering"), when subscriptions are forecast to run out (for example in 12 h), and when the fallback to API keys switches on. Providers: Claude and Codex.
- **Direction (user's answer)**: NO alerts for an individual subscription hitting its limit (429). Limits are reported only at pool level: capacity threshold, forecast and fallback. The user saw this data first: 487 Claude 429s over 7 days on 7 accounts, and at the time of the question 4/7 Claude and 3/6 Codex credentials were `quota_blocked` by the weekly limit.
- **Grill answers (user)**:
  - No server-side Claude plan probe: every Claude credential weighs 1 in the forecast. Codex keeps its plan weight from `X-Codex-Plan-Type`.
  - Keep all settings: thresholds and timings, per-kind toggles, ru/en language.
  - A capacity de-escalation (critical -> warning) sends a message.
- **Chosen approach**: a new Go package `apps/manager-server/internal/service/alerting` with small, independently testable units:
  - `cpa` client and parser: credentials, quota signals, routing profiles.
  - `planweight` for Codex plans.
  - `engine`: dedup and transitions, persisted state including pending deliveries and detector state, history.
  - `telegram` notifier.
  - Four detectors (`down`, `capacity`, `forecast`, `fallback`) plus `cpa_unreachable`.
  - A `Service` that owns settings, status and the run loop.
  - The service is also a `collector.UsageEventHandler` + `UsageRuntimeConfigHandler` added to the existing fanout.
  - HTTP under `/usage-service/alerts/*`, a panel page at `/system/alerts`, locales en/ru/zh-CN/zh-TW.
- **Alternatives not taken** (decided from the code, not judged by the user; open to critique):
  - Location: code or a plugin in the CPA fork (CLIProxyAPI-migration).
  - Data sources: usage events only (idle credentials and blocking state invisible); polling only (fallback and failures detected late).
  - Down rule: alert on the first 401/403.
  - Capacity: counting 429 events instead of reading CPA blocking state.
  - Forecast: unweighted pool; linear extrapolation ignoring resets inside the horizon; per-credential simulation where an exhausted credential's demand disappears. The chosen model keeps pool demand constant, because CPA moves an exhausted credential's traffic to the others.
  - Forecast history: a new SQLite table; reusing `account_quota_snapshots`.
  - Fallback detection: treating every `apikey` event as fallback.
  - Engine: sending directly from detectors; periodic reminders for long-firing alerts; a "frozen keys" flag (replaced by per-kind reconciliation).
  - Telegram: several recipients or chats; an asynchronous queue with a sender goroutine.
  - Settings: environment variables or `config.json`; a section on the Config page.
  - Message language: English only.
- **Verified facts**:
  - No telegram/webhook/alert code exists in either repo. The only "notification" is the panel's update-check banner (`internal/service/updatecheck/service.go:315`).
  - Usage events reach workers through `collector.UsageEventHandler` (`internal/collector/collector.go:47-53`). The fanout is built at `cmd/cpa-manager-plus/main.go:235-240` and calls handlers synchronously, in order, on the collector goroutine (`internal/worker/usage_event_fanout.go:24-34`).
    - Only newly inserted events are forwarded (`collector.go:435-444`, `:490-491`), in consumed order, not sorted by event time. A dropped event is never replayed.
    - `UpdateRuntimeConfig` reaches handlers only when the collector runtime starts (`collector.go:99-101`). It never runs when the collector is disabled (`internal/worker/collector_worker.go:42-47`).
  - The CPA connection must be resolved through `managerconfig.Service.ResolveSetup(ctx)` (`internal/service/managerconfig/service.go:181-200`): environment first, then the manager config stored in the DB, then the legacy setup. `cfg.CPAUpstreamURL`/`cfg.ManagementKey` are only the environment source. `TLSSkipVerify` is used only by the RESP event stream (`collector.go:178`); no management HTTP client honours it.
  - Existing server-side CPA HTTP clients use a plain `http.Client` with a timeout (`internal/worker/rate_limit_auto_disable.go:99`; `internal/service/cpaauthfiles/client.go:106-121`, which targets `/v0/management/auth-files`). `cpaauthfiles` puts up to 4 KB of the response body into errors (`client.go:238-243`). That pattern must NOT be copied, because `routing/profiles` returns raw client keys.
  - `usage.Event` (`internal/usage/event.go:19-99`) has `Provider`, `AuthType` (`oauth`/`apikey`), `AuthIndex`, `AccountSnapshot`, `AuthLabelSnapshot`, `RequestedModel`, `APIKeyHash`, `Failed`, `FailStatusCode`, `FailSummary`, `TimestampMS`. `FailBody` is sensitive and must never leave the DB (`event.go:86-88`).
    - `hashString` is unexported (`event.go:1341`). `usage.NormalizeOpaqueHashForPersistence` (`internal/usage/persistence_security.go:142-150`) keeps a 64-char SHA-256 hex as is, in either case, and hashes anything else to lowercase hex. So hashes must be compared with `strings.EqualFold`.
  - Codex quota headers already have a parser: `usage.ParseResponseHeaderMetadata(raw any, base time.Time)` (`internal/usage/response_headers.go:132-139`). It normalises header case and fills `HeaderQuotaMetadata{PlanType, Primary, Secondary}` with `UsedPercent`, `ResetAtMS`, `WindowMinutes` (`:25-48`, `parseQuotaHeaders` `:660-697`). It is used by `worker/rate_limit_auto_disable.go:1201-1282`. Only Claude `Anthropic-Ratelimit-Unified-7d-*` parsing is new.
  - Local DB, last 7 days: every 401 on a subscription recovered within about 1 s (token refresh, next request 200), at times after two 401s in a row. Codex 502 appeared 1637 times on 6 accounts. A first-failure alert would be a steady stream of false positives.
  - CPA `GET /v8/management/credentials` exposes, per credential:
    - `status` (`active`/`error`), `disabled`, `unavailable`, `quota_blocked`, `next_retry_after`;
    - `quota.observed_at` and `quota.signals`: a map of the last upstream quota headers, canonical-cased.
    - CPA fork refs: `internal/api/handlers/management/auth_files.go:695-706`, `:760`, `:849`, `:937-948`.
    - Live sample (2026-12-10):
      - Claude signals: `Anthropic-Ratelimit-Unified-7d-Utilization` (`0.51`, a 0..1 fraction) and `Anthropic-Ratelimit-Unified-7d-Reset` (unix seconds).
      - Codex signals: `X-Codex-Primary-*`, `X-Codex-Secondary-*`, `X-Codex-Plan-Type`.
      - Blocked credentials show `status: error`, `unavailable: true`, `quota_blocked: true` and a future `next_retry_after`.
    - `quota.observed_at` changes only when traffic passes through the credential. An idle credential keeps its last value.
  - CPA `GET /v8/management/routing/profiles` returns:
    - `api_credentials.{claude,codex}[]`: `auth_index`, `label`, `base_url`, `disabled`.
    - `shared.providers.<p>`: `mode`, `api-credential`, `fallback.target`.
    - `keys[]`: `{key, profile}`, where `key` is the RAW client API key (67 chars live). It must be hashed on read with `usage.NormalizeOpaqueHashForPersistence` to match `usage.Event.APIKeyHash`, and never stored, logged or returned.
    - A key profile replaces the shared profile completely (CPA fork `docs/management-api-v8.md:284-300`).
  - The fallback leg is not marked in usage records. CPA only logs `Routing %s request to API key fallback` (CPA fork `sdk/cliproxy/auth/provider_fallback.go:240-249`). The Claude->Codex fallback rewrites the model and keeps the requested model (`provider_fallback.go:252-262`).
  - Live usage since 2026-12-09: 43 Claude and 1 Codex events with `auth_type=apikey` on auth indexes `0094aaba…` / `32b95b15…`. These are the fallback `api-credential`s of the shared profile.
  - `account_quota_snapshots` holds only `codex` rows with source `response_header`. Claude quota is never written server-side, because the browser fetches it. So a server-side forecast needs its own sample history.
  - Plan weights live in the panel only (`apps/web/src/features/quota/planWeight.ts:8-17`, codex: plus 0.05, pro_5x 0.25, business_premium_5x 0.25, pro_20x 1).
    - Raw Codex plan aliases: `apps/web/src/utils/plans/providers/codex.ts:18-50`, for example `prolite`/`pro-lite`/`pro_lite` -> `pro_5x`, `pro` -> `pro_20x`, `self_serve_business_prolite` -> `business_premium_5x`.
    - Reference test cases: `planWeight.test.ts:6-22`.
    - An unknown plan (`null`) weighs 1 in totals (`apps/web/src/features/quota/quotaTotalsModel.ts:64`).
  - Precedents for settings, secrets, loop, routes and page come from the usage export feature (`docs/plans/completed/20261130-usage-export-to-external-billing.md`):
    - Settings are JSON under versioned keys in the `settings` table (`internal/repository/setting/usage_export.go:14-15`, `upsertSetting` in `repository.go`). The methods are on the `setting.Repository` interface (`repository.go:21-39`), used through `store.Settings` (`internal/store/store.go:148`).
    - The secret goes through `security.Protector`. A stored key that cannot be decrypted is kept as `UnreadableServiceKey` and written back on save, and a `ServiceKeyUnreadable` flag is set (`usage_export.go:18-30`, `:55-65`). It is logged once (`:94-103`). `testutil.NewStore` has no protector, so values pass through as plaintext in tests.
    - Revision-checked saves come from `internal/service/usageexport/settings.go`.
    - The service is an `app.Context` field (`internal/app/context.go:66`, `:189`), started with `go …Run(ctx)` in the background-workers block (`main.go:276-292`) and stopped with `stopUsageExportService(…, 10*time.Second)` (`main.go:334`, `:386-389`).
    - Routes are registered directly on the mux (`internal/http/router/router.go:53-54`), and the controller is `internal/http/controller/usageexport`.
    - Endpoint tests: `internal/httpapi/usage_export_test.go`, including the explicit snake_case decode at `:45-71` and the 405 checks at `:79-88`. They use `newTestHandlerWithConfig(t, cfg)` (`server_test.go:61`), which builds the whole app from a `config.Config` (`internal/config/config.go:32`).
    - Panel: `apps/web/src/features/system/UsageExportPage.tsx` (demo guard `:385-387`), `usageExportApi.ts`, `usageExportLocales.test.ts` (parity test for `usage_export` only), `apps/web/src/pages/UsageExportPage`, route `apps/web/src/router/MainRoutes.tsx:276`, link `apps/web/src/features/system/SystemPage.tsx:368`, locales `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`.
    - Docs: `apps/docs/en/operations/usage-export.md` and the zh mirror `apps/docs/operations/usage-export.md`; endpoint table in `apps/docs/{,en/}operations/manager-server.md`; `data.key` notes in `backup.md` / `manager-server.md`; System card in `apps/docs/{,en/}manual/system.md`.

## Context (from discovery)
- Server files:
  - `apps/manager-server/cmd/cpa-manager-plus/main.go`: fanout (`:235`), background workers block (`:276-292`), shutdown (`:332-340`, `stopUsageExportService` `:386`)
  - `apps/manager-server/internal/collector/collector.go`: `RuntimeConfig`, handler interfaces
  - `apps/manager-server/internal/service/managerconfig/service.go`: `ResolveSetup` (`:181`)
  - `apps/manager-server/internal/worker/usage_event_fanout.go`, `rate_limit_auto_disable.go`: handler precedent
  - `apps/manager-server/internal/usage/response_headers.go`, `persistence_security.go`: Codex header parser, hash normalisation
  - `apps/manager-server/internal/service/usageexport/`: settings, status, loop and HTTP client precedent
  - `apps/manager-server/internal/repository/setting/usage_export.go`, `repository.go`: settings keys, encryption, interface
  - `apps/manager-server/internal/config/config.go`, `internal/app/context.go`, `internal/http/router/router.go`, `internal/http/controller/usageexport/`
  - `apps/manager-server/internal/httpapi/usage_export_test.go`, `server_test.go`, `internal/testutil/`
- Web files:
  - `apps/web/src/features/system/UsageExportPage.tsx`, `usageExportApi.ts`, `usageExportLocales.test.ts`, `SystemPage.tsx`
  - `apps/web/src/pages/UsageExportPage*`, `apps/web/src/router/MainRoutes.tsx`
  - `apps/web/src/features/quota/planWeight.ts`, `apps/web/src/utils/plans/providers/codex.ts` (weights and aliases to port)
  - `apps/web/src/i18n/locales/*.json`
- Docs: `docs/personal-quota.md`, `README.md`, `apps/docs/` pages listed above; `tests/docsContentIntegrity.test.mjs` runs under `npm run test:repo`.
- Validation commands:
  - `npm run manager-server:test`
  - `cd apps/manager-server && go test -race ./internal/service/alerting/...`
  - `npm run type-check`, `npm run lint`, `npm run test`
  - `npm run build`, `npm run check:demo-isolation`
  - `npm run test:repo`, `npm run docs:build`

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
- Maintain backward compatibility
- Time is injected (`now func() time.Time`) in every unit that reasons about time. Tests never sleep on the wall clock.
- Never log, persist or return any of these: the bot token, the CPA management key, raw client keys from `routing/profiles`, `FailBody`, or upstream response bodies of CPA or Telegram.
  - Errors carry only allowlisted fields: method, path, status code, and the Telegram `description` after redaction.
  - Logs use `log.Printf` with an `[alerts]` prefix.
  - Task 1 adds one test helper, `assertNoSecrets(t, haystacks []string, secrets ...string)`, which captures `log.SetOutput`. Tasks 1, 5, 10 and 13 use it.

## Testing Strategy
- **Unit tests**: required for every task (see Development Approach above). Detectors and forecast are pure functions with table-driven scenarios.
- **HTTP tests**: endpoint tests in `internal/httpapi` like `usage_export_test.go`. CPA and Telegram are stubbed with `httptest.Server`; the Telegram base URL comes from `config.Config.AlertsTelegramBaseURL`.
- **Web tests**: vitest + Testing Library like `UsageExportPage.test.tsx` and `usageExportApi.test.ts`. The project has no browser e2e suite.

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
- 2026-12-10 brainstorm: **accepted** - Location: alerts live in Manager Server (`internal/service/alerting` + the existing worker wiring); the CPA fork is not changed - evidence: event fanout `cmd/cpa-manager-plus/main.go:235`; CPA already exposes quota and blocking state (CPA fork `auth_files.go:706`, `:849`).
- 2026-12-10 brainstorm: **accepted** - Data sources: usage event fanout for instant failure/fallback signals plus a 60 s poll of `/v8/management/credentials` and `/v8/management/routing/profiles` for state - evidence: live credentials sample with 7d utilization, reset and `quota_blocked` on every Claude/Codex credential.
- 2026-12-10 brainstorm: **accepted** - "Down" rule: >=3 counted failures (401, 403, 408, 5xx, transport/status 0; not 429 or other 4xx) with no success on that credential for 5 min (configurable); resolves on the first success - evidence: local DB, every 401 in 7 days recovered within about 1 s.
- 2026-12-10 brainstorm: **accepted** - Pool capacity: per provider, available = enabled subscription credentials not `quota_blocked`/`unavailable`. Warning at available <= threshold (default 1), critical at 0. Text includes "N of M" and the soonest `next_retry_after` - evidence: user's direction answer; CPA fields.
- 2026-12-10 brainstorm: **accepted** - Forecast:
  - weekly window only (Claude 7d; the Codex window with the longest window minutes);
  - per-credential burn = slope over the last 6 h;
  - plan-weighted pool remaining, simulated forward in 15-min steps;
  - a credential's capacity returns at its reset;
  - fires when the pool is predicted empty within the horizon (default 12 h).
  - evidence: `apps/web/src/features/quota/planWeight.ts:8`, commit `a3a43cef3` (weighted totals).
- 2026-12-10 brainstorm: **accepted** - Plan weights source: Codex from the `X-Codex-Plan-Type` signal; Claude from a server-side OAuth profile probe through CPA `requests/api-call` once per 24 h per credential (`organization.rate_limit_tier`); unknown plan -> weight 1 - evidence: commit `b996cd485`, `apps/web/src/features/quota/providers/claude/data.ts:188`. (Claude part reversed by the 2026-12-11 grill entry below.)
- 2026-12-10 brainstorm: **accepted** - Forecast history in memory (ring buffer, <= 24 h); about 1 h warm-up after a restart, reported as "insufficient data" - evidence: Claude rows are absent from `account_quota_snapshots`; `repository/quotasnapshot/lifecycle.go` is 2640 lines of lifecycle logic not worth coupling to.
- 2026-12-10 brainstorm: **accepted** - Fallback detection:
  - An episode per provider opens on the first event served by an API-key credential that a profile names as `api-credential` with `fallback.target: api`. The event's client key is matched to its key profile via `APIKeyHash`, with the shared profile as default.
  - Claude->Codex fallback: a `codex` event whose `RequestedModel` starts with `claude-`.
  - The episode closes after 15 min without such events, with the served count.
  - evidence: CPA fork `provider_fallback.go:240-262`; `/routing/profiles` shape.
- 2026-12-10 brainstorm: **accepted** - Engine:
  - generic conditions with dedup by key; only firing<->resolved transitions are sent;
  - state persisted in `settings` so restarts do not re-send; the last 50 alerts are kept as history;
  - a `Notifier` interface; no reminders.
  - evidence: the user asked for a general, separate mechanism.
- 2026-12-10 brainstorm: **accepted** - Telegram: Bot API `sendMessage` with HTML parse mode and escaping; one bot token (encrypted with the data key) plus one chat id; retries honour `parameters.retry_after` and 5xx - evidence: `internal/repository/setting/usage_export.go` (encrypted secret precedent).
- 2026-12-10 brainstorm: **accepted** - Settings UI: a System -> Alerts page like Usage export; routes `/usage-service/alerts/{settings,test,status}` - evidence: `apps/web/src/features/system/UsageExportPage.tsx`, `internal/http/router/router.go:53`.
- 2026-12-10 brainstorm: **accepted** - Message language: ru and en templates selected in settings, default ru - evidence: `apps/web/src/i18n/locales/ru.json`, the user writes in Russian.
- 2026-12-11 grill: **accepted** - The server-side Claude plan probe is removed and every Claude credential weighs 1; Codex keeps alias-mapped plan weights (Task 2, Decisions).
- 2026-12-11 grill: **accepted** - A capacity de-escalation (critical -> warning on a firing key) sends a message, the same as an escalation (Task 3 engine, Task 3 templates).
- 2026-12-11 grill: **deferred** - "Cut the settings to enabled, token, chat id, capacity threshold and horizon; make the 5/15-min timings constants, drop the per-kind toggles and the ru/en language" - not selected this round.
- 2026-12-11 grill: **accepted** - The CPA connection is resolved on every tick through `ManagerConfigService.ResolveSetup`, and `UpdateRuntimeConfig` is only a wake-up. A test covers a DB-configured connection with the collector disabled (Tasks 10, 12) - decided by grill: `managerconfig/service.go:181-200`; `worker/collector_worker.go:42-47`; `collector.go:99-101`.
- 2026-12-11 grill: **accepted** - While disabled, the service polls nothing. The first tick after enabling, and the first tick with no saved state, evaluate everything and adopt firing conditions silently, without notifying (Task 10) - decided by grill: the original "adopt on enable" contradicted "polls nothing while disabled".
- 2026-12-11 grill: **accepted** - An unreadable bot token is kept and written back on save, exposed as `bot_token_unreadable` and logged once. The four repository methods join the `setting.Repository` interface (Task 4) - decided by grill: `repository/setting/usage_export.go:18-30`, `:55-65`; `repository.go:21-39`.
- 2026-12-11 grill: **accepted** - `StopAndWait(ctx)` persists state and returns within the deadline, wired next to `stopUsageExportService` (Tasks 11, 12) - decided by grill: `main.go:334`, `:386-389`.
- 2026-12-11 grill: **accepted** - Concurrency: `HandleUsageEvents` updates detector state synchronously under the detector mutex, so no event is dropped, then does a non-blocking wake. The engine, the notifier and persistence run only on the `Run` goroutine. There is no event channel and no event buffering (Tasks 9, 11) - decided by grill: `usage_event_fanout.go:24-34` (synchronous fanout); `collector.go:435-444` (no replay of dropped events).
- 2026-12-11 grill: **accepted** - The CPA client is its own small `http.Client` with a 10 s timeout and no `TLSSkipVerify`. Errors carry only method, path and status, never response bodies. A test checks that a hostile response echoing secrets never surfaces (Task 1) - decided by grill: `collector.go:178`; `cpaauthfiles/client.go:106-121`, `:238-243`.
- 2026-12-11 grill: **accepted** - Key profiles are hashed with `usage.NormalizeOpaqueHashForPersistence` and compared with `strings.EqualFold`; an uppercase-hash case is tested (Tasks 1, 9) - decided by grill: `usage/event.go:1341` (unexported), `usage/persistence_security.go:142-150`.
- 2026-12-11 grill: **accepted** - Codex weights use a Go alias table copied from `codex.ts`, and the test cases are copied from `planWeight.test.ts`; unknown -> 1 (Task 2) - decided by grill: `utils/plans/providers/codex.ts:18-50`, `planWeight.test.ts:6-22`, `quotaTotalsModel.ts:64`.
- 2026-12-11 grill: **accepted** - Codex signals are parsed with `usage.ParseResponseHeaderMetadata`; only Claude 7d is parsed by hand. The 5h, "limit reached" and raw-signal fields are dropped (Task 1) - decided by grill: `usage/response_headers.go:132-139`, `:660-697`.
- 2026-12-11 grill: **accepted** - The engine reconciles per kind (`Apply(now, kind, conditions)`), and a kind whose data is missing is simply not applied. This replaces the "frozen keys" flag (Tasks 3, 7, 10) - decided by grill: a simpler equivalent of the same behaviour.
- 2026-12-11 grill: **accepted** - Telegram send is synchronous with a total deadline (no queue or sender goroutine). Each transition is persisted as pending before sending and retried on later ticks for up to 24 h, then marked failed. The crash window between a Telegram ack and the persistence is documented (Tasks 3, 5, 10) - decided by grill: the dedup would otherwise suppress a failed opening alert forever; `usage_export.go:70` stores only a state blob.
- 2026-12-11 grill: **accepted** - Down counters and fallback episodes are persisted in the state blob and restored before evaluation, so a restart neither falsely recovers nor re-opens (Tasks 3, 6, 9, 10) - decided by grill: events are not replayed after restart (`collector.go:435-444`).
- 2026-12-11 grill: **accepted** - The down and fallback detectors use `event.TimestampMS`. An event older than the credential's newest seen event neither counts nor resets, and a fallback episode does not open from events older than the quiet window (Tasks 6, 9) - decided by grill: `collector.go:413`, `:490` keep consumed order, not event time.
- 2026-12-11 grill: **accepted** - Forecast sampling: one sample per credential per successful poll (poll time, used, reset). Coverage = poll span within the current cycle. The forecast is "insufficient data" unless every non-blocked credential has >= 1 h of coverage; an insufficient result leaves the forecast kind unapplied. A test covers a flat idle credential (burn 0) (Task 8) - decided by grill: `quota.observed_at` changes only with traffic, so change-only sampling could not measure idle burn or coverage.
- 2026-12-11 grill: **accepted** - `config.Config.AlertsTelegramBaseURL` (default `https://api.telegram.org`) lets endpoint tests point at a stub (Tasks 5, 12, 13) - decided by grill: `newTestHandlerWithConfig` builds the whole app from config (`server_test.go:61`).
- 2026-12-11 grill: **accepted** - The old Task 10 is split into service core (Task 10), run loop and shutdown (Task 11) and wiring (Task 12). The acceptance scenarios become named tests in Task 10, and the verification task keeps only command runs - decided by grill: the old task held the loop, wiring and five test groups.
- 2026-12-11 grill: **accepted** - When the resolved CPA base URL changes, routing, samples and detector caches are cleared (Task 10) - decided by grill: `collector.go:88-100` replaces the connection at runtime.
- 2026-12-11 grill: **accepted** - Endpoint tests decode the exact snake_case status and settings fields and check 405 on wrong methods; the web fixtures use the same names (Tasks 13, 14) - decided by grill: `usage_export_test.go:45-71`, `:79-88`.
- 2026-12-11 grill: **accepted** - Locales get their own `alertsLocales.test.ts` mirroring `usageExportLocales.test.ts` (Task 14) - decided by grill: `usageExportLocales.test.ts:17-25` covers only `usage_export`.
- 2026-12-11 grill: **accepted** - Docs follow the usage export precedent in `apps/docs` (en + zh mirrors: operations page, endpoint table, `data.key` notes, System card) as well as `docs/personal-quota.md` (Task 17) - decided by grill: `apps/docs/en/operations/usage-export.md` and siblings.

## Implementation Steps

### Task 1: CPA snapshot client and quota-signal parsing
- [x] create `apps/manager-server/internal/service/alerting/cpa.go`:
  - types `CredentialState` (provider, auth_index, auth type, label/account, status, disabled, unavailable, quota_blocked, next_retry_after, observed_at, weekly window used percent + reset, Codex plan type) and `RoutingState`;
  - fetch `GET /v8/management/credentials` and `GET /v8/management/routing/profiles` for a given base URL + management key, with an injected `*http.Client` (10 s timeout) and the bounded-read pattern of `cpaauthfiles/client.go:187-201`;
  - errors carry only method, path and status code, never the response body.
- [x] parse the weekly window:
  - Claude: `Anthropic-Ratelimit-Unified-7d-Utilization` (fraction -> percent) and `-7d-Reset` (unix s), case-insensitive.
  - Codex: pass `quota.signals` to `usage.ParseResponseHeaderMetadata(signals, observedAt)`, take `.Quota`, pick the window with the longest `WindowMinutes` from Primary/Secondary, and take `PlanType`.
  - Missing or garbage values yield "unknown", never a panic.
- [x] parse routing profiles into fallback targets:
  - per profile (shared + each key profile) and provider: `mode`, `api-credential`, `fallback.target`.
  - Each key profile is identified by `usage.NormalizeOpaqueHashForPersistence(rawKey)`. The raw key is dropped immediately and never kept in any struct that outlives the parse.
- [x] add the `assertNoSecrets` test helper (`alerting/secrets_test.go` or `internal/testutil`)
- [x] write tests with JSON fixtures shaped like the live sample (synthetic values, no real keys):
  - full parse; canonical and lower-case headers; missing quota; malformed numbers;
  - Codex weekly window selection;
  - the key hash equals `usage.NormalizeOpaqueHashForPersistence` of the same key.
- [x] write error tests:
  - non-2xx, timeout, oversized body, invalid JSON;
  - a hostile body echoing the management key and a raw client key never reaches error text or logs (`assertNoSecrets`).
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 2
- ➕ Review: key profiles are hashed with `usage.HashAPIKey` (exported from `usage.hashString`, the collector's own `APIKeyHash`), not `NormalizeOpaqueHashForPersistence`. The latter keeps a 64-char hex key as is, so a client key made with `openssl rand -hex 32` never matched its events and stayed raw in memory. A test feeds the event hash through `usage.NormalizeRaw`.
- ➕ Review 3: a credentials answer without a `files` list fails the poll, because read as an empty pool it would resolve every down and capacity alert. Review 6: so does a list with an entry that is not an object (`{"files":[null]}`); skipped, the entry would read as a credential that is gone. `{"files":[]}` is still an empty pool. A Codex window shorter than a day is never the weekly one, so the 5-hour window cannot stand in for missing weekly headers. Routing's `supported: false` (Home or a scheduler plugin routes; CPA fork `provider_fallback.go:17-19`) is kept as `RoutingState.Unsupported`. A routing answer without `shared.providers` (CPA always sends them, `routing_profiles.go`) fails the routing poll, so `null` or `{}` keeps the last good profiles.

### Task 2: Codex plan weights
- [x] create `alerting/planweight.go`:
  - port the Codex raw-alias table from `apps/web/src/utils/plans/providers/codex.ts:18-50` (trimmed, lower-cased) and the weights from `planWeight.ts:8-11` (plus 0.05, pro_5x 0.25, business_premium_5x 0.25, pro_20x 1);
  - `Weight(provider, rawPlan)`: claude -> always 1; codex -> the alias-mapped weight; unknown or empty -> 1 (as `quotaTotalsModel.ts:64`).
- [x] write table tests copied from `planWeight.test.ts:6-22` plus every alias in `codex.ts` (`prolite`, `pro-lite`, `pro_lite` -> 0.25, `pro` -> 1, `self_serve_business_prolite` -> 0.25, `team`/`free`/unknown -> 1, case and whitespace), and claude -> 1; add a comment linking `planWeight.test.ts` as the reference
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 3

### Task 3: Alert engine, persisted state and message templates
- [x] create `alerting/engine.go`:
  - `Condition{Key, Kind, Severity, Data}`.
  - `Engine.Apply(now, kind, []Condition) []Transition` reconciles only keys of that kind:
    - a new key fires;
    - a missing key resolves;
    - a severity change on a firing key is an escalation or a de-escalation transition, and both are sent;
    - an unchanged key yields nothing.
  - A kind that is not applied on a tick keeps its keys untouched.
  - `AdoptSilently(kind, conditions)` records firing conditions without transitions (used on enable and first start).
- [x] define the persisted `State`:
  - firing conditions with first-fired time;
  - pending transitions `{id, created_at_ms, transition, attempts, last_error}`; transitions are queued here before sending, removed on success, and marked failed in history after 24 h;
  - a history ring of the last 50 transitions with send outcome;
  - opaque detector state (down counters, fallback episodes) serialised by the detectors.
  - Expose `Snapshot()` for status.
- [x] create `alerting/messages.go`:
  - ru and en templates for every kind and transition: down, capacity warning/critical/escalation/de-escalation/resolved, forecast, fallback opened/closed, cpa_unreachable, test;
  - HTML-escape every interpolated value; format times in the server's local zone with relative "in 6 h".
- [x] write engine tests:
  - first fire; a repeated fire gives no transition; resolve;
  - warning -> critical and critical -> warning transitions for `capacity:claude`;
  - a kind not applied keeps its keys; `AdoptSilently` gives no transitions;
  - pending retry bookkeeping and expiry after 24 h; history capped at 50;
  - a JSON round trip of `State` followed by the same conditions gives no transitions.
- [x] write template tests: both languages for each kind and transition, escaping of `<>&` in labels
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 4

### Task 4: Settings and state persistence with an encrypted bot token
- [x] add `internal/repository/setting/alerts.go`:
  - keys `alerts_settings_v1` and `alerts_state_v1`;
  - `LoadAlertSettings`/`SaveAlertSettings`/`LoadAlertState`/`SaveAlertState`, added to the `setting.Repository` interface (`repository.go:21-39`);
  - the bot token is protected like the usage export service key. An undecryptable token is kept in `UnreadableBotToken`, written back on save, flagged `BotTokenUnreadable`, and logged once without its value (own once-only log fields, as `usage_export.go:94-103`).
- [x] add `model.AlertSettings` and `alerting/settings.go`:
  - fields: enabled; chat id; language (`ru`|`en`, default ru); revision.
  - Token: empty keeps; `clear_bot_token` removes; both -> error.
  - Bounds: capacity threshold 0..50 (default 1); forecast horizon hours 1..72 (default 12); down after minutes 1..60 (default 5); fallback quiet minutes 1..240 (default 15).
  - Per-kind toggles: down, capacity, forecast, fallback, cpa_unreachable; all on by default.
  - Validation uses stable error codes like `usageexport.SettingsError`. The revision check refuses stale saves. Enabling requires a readable token and a chat id.
- [x] write tests for settings validation: every bound, token keep/clear/conflict, enabling without token/chat, enabling with an unreadable token, revision conflict
- [x] write repository tests: round trip, token encrypted at rest when a protector exists, unreadable token written back unchanged, plaintext passthrough in `testutil.NewStore`, state round trip
- [x] run `npm run manager-server:test` - must pass before task 5

### Task 5: Telegram notifier
- [x] create `alerting/notifier.go` with `type Notifier interface { Send(ctx, Message) error }`
- [x] create `alerting/telegram.go`:
  - a synchronous `Send` that POSTs `<baseURL>/bot<token>/sendMessage` with `chat_id`, `text`, `parse_mode: HTML` and `disable_web_page_preview`;
  - the base URL is a constructor argument (default `https://api.telegram.org`);
  - retries within a total deadline (60 s): wait `parameters.retry_after` on 429; exponential backoff on 5xx and transport errors, at most 5 attempts; no retry on other 4xx;
  - the returned error carries only the status and the redacted Telegram `description`, never the URL or token;
  - text capped at 4096 characters; an injected sleeper for tests.
- [x] write tests with `httptest`: success with the exact request body; 429 with `retry_after` honoured; 5xx retry then success; 400 no retry; deadline exceeded; `assertNoSecrets` on every error path including a description that echoes the token
- [x] run `cd apps/manager-server && go test -race ./internal/service/alerting/...` - must pass before task 6
- ➕ Review 3: a 2xx answer counts as delivered only when it decodes with `ok: true`; anything else is `TelegramErrorInvalidResponse` and is not retried within the send. A 429 that Send cannot wait out reports `TelegramError.RetryAfter`.

### Task 6: Down detector
- [x] create `alerting/detect_down.go`:
  - per auth_index state: consecutive counted failures, first failure time, last status code, last fail summary (truncated), last success time, newest event time, label/account snapshot. The state serialises into the engine `State`.
  - `Observe([]usage.Event)` takes events of subscription credentials only (`AuthType` oauth, provider claude/codex).
    - Counted failures: 401, 403, 408, 5xx, status 0.
    - 429 and other 4xx neither count nor reset.
    - A non-failed event resets the state.
    - All times use `event.TimestampMS`. An event older than the credential's newest seen event neither counts nor resets.
  - `Conditions(now, settings, credentials)` returns `down:<provider>:<auth_index>` when failures >= 3 and the first failure is older than `down after`, with no success since. A credential removed or disabled in the latest poll drops its state, so the engine resolves it.
  - Never use `FailBody`.
  - ➕ Implemented as `Conditions(now, settings)` plus a separate `Prune(credentials)` that drops removed/disabled credentials; the service calls `Prune` only after a successful poll, so removal-based resolution is skipped while polls fail (Task 7). `Reset()` clears state on a CPA base URL change (Task 10). The state is stored under `State.Detectors["down"]`.
  - ➕ Review 11: a subscription CPA takes out of rotation after an auth failure is down from the poll as well. CPA routes nothing to it, so the 3-failure rule would fire late or never. The cases are `requires_sign_in` with `unavailable`, a 401/402/403 cooldown (`status_message` `unauthorized`, `invalid_grant` or `payment_required`, not `quota_blocked`), and a ToS suspension that CPA disables itself (`tos_violation`). See CPA fork `conductor_cooldown.go` `applyAuthFailureState` and `conductor_refresh.go`. `Prune(now, credentials)` records the time of the first poll that showed the failure, and only a poll clears it. The alert fires after `down after` from that time, ends with "CPA status: …", and a ToS-disabled credential is not pruned as removed.
- [x] write table tests:
  - the token-expiry pattern (401 then 200 within 1 s) never fires;
  - 3 failures over 5 min fire; 3 failures replayed in one batch with 6-min-old timestamps fire;
  - 429 and 400 are ignored; `5xx, 429, 5xx, 5xx` counts 3;
  - a success resolves; a stale success older than the failures does not;
  - a disabled credential resolves; apikey events are ignored;
  - a state round trip keeps a firing condition.
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 7

### Task 7: Capacity and CPA-unreachable detectors
- [x] create `alerting/detect_capacity.go`:
  - per provider (claude, codex) over subscription credentials that are not disabled: M = count, available = not `quota_blocked` and not `unavailable`;
  - `capacity:<provider>` warning when available <= threshold, critical when available == 0; no condition when M == 0;
  - data: N, M, the soonest future `next_retry_after` among blocked credentials.
  - ➕ above the threshold, emit `capacity:<provider>` with `SeverityNone` and the current N/M so the engine resolve message reads "2 of 7 available" (Task 3 engine: a `SeverityNone` condition resolves a firing key and lends it its data)
- [x] create `alerting/detect_cpa.go`: from the last successful poll time, `cpa_unreachable` is present after 5 min of failed polls. While polls fail, the service does not apply the poll-based kinds (capacity, forecast) and down's removal-based resolution.
- ➕ `detect_cpa.go` is a `CPAReachability` tracker (`RecordPoll(now, err)`, `Failing()`, `LastSuccess()`, `LastError()`, `Conditions(now)`); it times the outage from the first failed poll when none succeeded since the start, and keeps only `CPAError` text (anything else becomes "CPA poll failed"). Skipping the poll-based kinds while `Failing()` is wired in the service (Task 10).
- ➕ Review 3: `CPAReachability.Pause()` is called while alerts are off or no connection is configured; the first failed poll after it times the outage from itself, so paused time does not count.
- [x] write table tests:
  - 7 credentials with 4 blocked and threshold 1 give nothing; 6 blocked give a warning; 7 blocked give severity critical;
  - disabled credentials are excluded from M; the soonest reset is selected;
  - unreachable timing at 4:59 and 5:01.
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 8

### Task 8: Forecast
- [x] create `alerting/forecast.go` with an in-memory sample buffer per credential:
  - one sample per successful poll: poll time, weekly used percent, reset time;
  - samples older than 24 h are dropped;
  - a new cycle (used drops or the reset time moves forward) discards earlier samples;
  - coverage = newest - oldest sample time in the current cycle.
- [x] implement `Forecast(now, credentials, samples, weights, horizon)` per provider:
  - per-credential burn = (last - first) / Δt over the samples of the last 6 h in the current cycle (a flat value gives 0);
  - a blocked credential counts as 100% used until its reset / `next_retry_after` and needs no coverage;
  - "insufficient data" unless every non-blocked credential has >= 1 h of coverage;
  - pool remaining `R = Σ w·(100 - used)`, pool burn `B = Σ w·burn`;
  - pool demand stays constant: an exhausted credential's traffic moves to the others;
  - step 15 min to the horizon: `R -= B·step`; at each credential reset inside the horizon add back `w·min(100, used + burn·(t_reset - now))`;
  - empty when `R <= 0`;
  - result: `ok` with ETA, `not_within_horizon`, or `insufficient_data`, plus remaining weighted percent and burn per hour.
- [x] produce the `forecast:<provider>` condition when ETA <= horizon. On `insufficient_data` for any provider, the service skips applying the forecast kind for that tick. The latest result per provider is kept for status
- ➕ Implemented as `ForecastSamples` (the buffer, keyed by auth_index), the pure `Forecast(now, credentials, samples, weights WeightFunc, horizon)`, `ForecastConditions(results) (conditions, ok)` and a `Forecaster` that keeps the latest results for status (`Latest()`) and clears on a base URL change (`Reset()`). Details:
  - `RemainingPercent`/`BurnPerHour` are normalised to the pool's weighted capacity (`100·R/Σw·100`), so 100% means every credential unused;
  - a new cycle needs used to drop by more than 1 point or the reset to move forward by more than 10 min, so rounding and `reset-after-seconds` jitter do not wipe the history;
  - "blocked" means `quota_blocked`; it returns at a future `next_retry_after`, else a future weekly reset, else stays exhausted for the horizon;
  - a non-blocked credential whose weekly reset already passed counts as unused; an unknown weekly window counts as no coverage (insufficient data);
  - `not_within_horizon` gives a `SeverityNone` condition carrying `horizon_hours`, so a firing forecast resolves with "lasts beyond N h".
- ➕ Review 2: a blocked credential's 6 h slope stays in the pool burn, so demand does not drop the moment a credential is blocked. `quota_blocked` also covers short-window and per-model 429 cooldowns (CPA fork `sdk/cliproxy/auth/types.go` `hasActiveQuotaBlock`), so a block that ends before the weekly reset gives back only `w·(100 - weekly used)` at `next_retry_after` and the rest at the weekly reset. A firing forecast resolves only once the ETA is past the horizon by `max(horizon/10, 1 h)` (`ForecastResult.HoldETAAtMS`, `Engine.IsFiring`), so it does not flap while the ETA crosses the horizon.
- ➕ Review: the forecast stays gated for the whole kind, as decided above. A non-blocked credential with no quota data yet keeps its provider at `insufficient_data` until it serves a request, and while any provider is insufficient neither provider's forecast fires or resolves; the docs state this limit. Per-provider gating would also need per-provider silent adoption, so it was left out.
- ➕ Review 12: a credential CPA took out of rotation for an auth failure (`CredentialState.AuthFailure`, the Review 11 cases) adds no remaining capacity within the horizon and needs no coverage; its recent slope stays in the pool burn, as for a block. Counted as a plain credential, a revoked one kept its last weekly used, and after its weekly reset passed it counted as a full idle subscription, so the forecast could report "not within horizon" while the pool CPA can route to runs out. This matches the capacity and down detectors, which already treat it as out of rotation. The next poll that shows it back in rotation restores its capacity.
- [x] write table tests:
  - a steady burn empties at the expected step; a reset inside the horizon postpones exhaustion;
  - weights change the ETA (one Codex pro_20x vs four plus);
  - a flat idle credential over 7 h gives burn 0 and `not_within_horizon`;
  - coverage of 59 min gives insufficient data, 61 min gives a result;
  - a cycle reset clears the slope; blocked credentials need no coverage.
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 9

### Task 9: Fallback detector
- [x] create `alerting/detect_fallback.go`:
  - From the latest `RoutingState`, resolve the profile of each event: the key profile whose hash equals `event.APIKeyHash` (`strings.EqualFold`), else shared.
  - An event is an API-key fallback when `AuthType` is apikey, the profile's provider has `fallback.target == "api"`, `mode != "api"`, and `api-credential == event.AuthIndex`.
  - An event is a Claude->Codex fallback when the provider is `codex` and `RequestedModel` starts with `claude-`.
  - Episodes are per provider (`fallback:<provider>`); the Codex leg counts under claude. Each holds the target label, the request count, the start time and the newest event time (`event.TimestampMS`), and serialises into the engine `State`.
  - An episode opens at the first matching event whose time is within the quiet window of now. It is present until `fallback quiet minutes` pass without events. The resolve message carries the count and duration.
  - Before the first successful routing poll, apikey events are ignored with one log line.
- ➕ Implemented as `FallbackDetector` with `SetRouting(RoutingState)` (called after each successful routing poll; routing is never persisted), `Observe(now, settings, events) (opened bool)` for the Task 11 wake, `Conditions(now, settings)` and `Reset()`; state lives under `State.Detectors["fallback"]`. Details:
  - the latest episode per provider is kept after it closes and yields a `SeverityNone` condition carrying the count and span, so `Conditions` stays pure and the engine resolves with the final data; a later matching event replaces it with a new episode;
  - a matching event joins an open episode even when it is older than the window (backlog of an ongoing fallback); event times in the future are clamped to now;
  - a provider marked `disabled` in the profile is never a fallback; the target label is the routing `api_credentials` label, else the event label snapshot (empty renders as "API key"); the Claude->Codex leg is labelled "Codex" and needs no routing data.
- ➕ Review 3: an episode keeps `OpenedAtMS` and reports it as `Condition.Episode`. The engine resolves a firing key whose episode changed before it fires the new one, so an episode that closes and is replaced between two evaluations keeps its end message and count. The replaced episode is kept as `Replaced` and reported as `Condition.Replaced`, so requests that joined it after the last evaluation still count in that end message. While routing is `Unsupported`, no event is a fallback.
- [x] write table tests:
  - a shared-profile fallback;
  - a key profile with fallback off and the same credential in `mode: api` (not counted);
  - an uppercase `APIKeyHash`; the Claude->Codex model;
  - the episode count and its close after the quiet time;
  - a stale backlog event does not open an episode; no routing data;
  - a state round trip keeps an open episode.
- [x] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 10

### Task 10: Alerting service core (one tick)
- [x] create `alerting/service.go`:
  - `Service` holding the settings store, the engine and its state, the detectors (under a mutex), the notifier factory, a `SetupResolver` interface (`ResolveSetup(ctx)`, satisfied by `managerconfig.Service`) and an injected clock.
  - Exported `Tick(ctx)`:
    1. load the settings; return if disabled or unconfigured;
    2. resolve the CPA connection; when the base URL changed since the last tick, clear routing, samples and detector caches;
    3. poll the credentials and routing profiles;
    4. update the forecast samples;
    5. build the conditions per kind;
    6. `Apply` only the kinds whose data is valid and whose toggle is on;
    7. on the first tick after enabling or with no saved state, `AdoptSilently` instead of `Apply`;
    8. send the pending transitions oldest first through the notifier;
    9. persist the state (including detector state) when it changed.
  - Restore the state and detector state from `LoadAlertState` at construction.
- [x] add `SendTest(ctx)` and `Status()`: firing conditions, the last 50 history entries, the latest forecast per provider, the last poll time/error, the last send result, and pending count
- [x] write named acceptance tests driving `Tick` with stub CPA (`httptest`), a recording notifier and an injected clock:
  - `TestAcceptance_DownOneAlertOneRecovery`
  - `TestAcceptance_CapacityAlertEscalateDeescalateRecover`
  - `TestAcceptance_ForecastFiresUnderHorizon`
  - `TestAcceptance_FallbackOpenAndCloseAfterQuiet`
  - `TestAcceptance_RestartNoDuplicate` (rebuild the service from the persisted state mid-firing)
  - `TestAcceptance_EnableAdoptsSilently`
  - `TestAcceptance_KindToggleOffSuppresses`
  - `TestAcceptance_SendFailureRetriedNextTick`
  - `TestAcceptance_DBConfiguredConnection`: no environment values, the connection comes from the resolver
  - `TestAcceptance_BaseURLChangeClearsCaches`
  - all of them run `assertNoSecrets` on logs and status
- ➕ Implemented in `alerting/service.go` (`New(store, resolver, telegramBaseURL)`; tests use `newService` + `restore` to inject the notifier and clock). Details:
  - adoption is tracked per kind: every kind is marked on a start without saved state, on the first tick after enabling (or at construction when settings are disabled) and on a CPA base URL change; each kind is adopted silently on its first valid evaluation, so capacity waits for a successful poll and forecast for coverage;
  - a kind whose toggle is off drops its firing keys silently and adopts again when turned back on;
  - a base URL change also adopts every kind, so the old CPA's alerts neither resolve nor repeat;
  - the routing poll runs only after a successful credentials poll; reachability follows the credentials poll, and a routing failure only keeps the last routing and shows in `last_poll_error`;
  - a send round stops at the first failure so order is kept; non-Telegram notifier errors are redacted with `redactDescription` and bounded;
  - `Settings`/`SaveSettings` wrap the Task 4 helpers for Task 13; `Status` already uses the Task 13 JSON field names (history newest first; a provider with no result reports `insufficient_data`);
  - `observeEvents` feeds the down and fallback detectors under the detector mutex; Task 11's `HandleUsageEvents` wraps it. `tick(ctx, poll=false)` is ready for Task 11's no-poll wake;
  - an entirely blocked pool also fires `forecast` ("empty now", Task 8 behaviour), so capacity-only tests switch the forecast kind off.
- ➕ Review 3:
  - a failed state read at construction is retried at the start of every enabled tick; until it succeeds nothing is evaluated or written, `StopAndWait` included. An unreadable (corrupt) state still starts empty. The retry reads without `stateMu`/`detectorMu`, and the detector events consumed meanwhile are kept (`preReadBuffer`, at most 10,000, oldest dropped past that) and replayed into the restored detectors in consumed order, each with its consume time, since the collector never sends them again (meanwhile intake does not wake `Run`: the next tick retries the read). Merging detectors fed without the saved state lost what the saved state changes about each event (a failure older than the saved newest event, an episode the saved one continues);
  - nothing is sent when the pending write of the round failed, and each ack is saved before the next send, so a crash repeats at most one message as documented;
  - a settings save bumps a generation counter that stops a round before it evaluates (so an in-flight poll cannot queue under old thresholds) and a send round before its next message, and wakes `Run` for a polling round;
  - saving alerts or a kind off drops the queue it covers and marks its kinds for silent adoption at once (`PendingAlertsDisabledError`, `PendingKindDisabledError`). The adoption marks live in the persisted engine state (`State.Adopt`), so an off/on between two rounds, or with a restart in between, still adopts silently instead of sending the old queue;
  - a kind turned off drops its pending entries (`PendingKindDisabledError`), and a CPA base URL change drops all of them (`PendingCPAChangedError`);
  - a Telegram `retry_after` longer than the send deadline holds deliveries to the same bot token and chat until it passes (`sendHolds`, one per bot and chat, so a test to another chat neither ends nor replaces it; a successful test send to the same bot and chat clears it, and a send round stops before its next message once one starts). A settings save's state write is cancelled once `StopAndWait` starts, so it never holds `stateMu` past the stop deadline. The hold is not persisted: after a restart the first send gets a fresh `retry_after`;
  - `Status.Firing` is a `StatusFiring` list, so the episode stays out of the public status.
- ➕ Review 4:
  - a fallback episode replaced before an evaluation passes the episode that evaluation saw on as `Replaced`, so two replacements between evaluations still resolve the firing episode with its final count; `FallbackDetector.Conditions` reports `Replaced` once;
  - the state records the settings revision it reflects (`State.SettingsRevision`); a state read at start that is older than the settings missed a save whose write failed (or that came before the state was read), so its queue is dropped (`PendingSettingsUnsavedError`) and every kind adopts silently. The state is installed only with a known settings revision, under `settingsMu` on a retried read;
  - a settings save installs the event-fed detectors' settings at once (a round that loaded older ones leaves them alone);
  - an entry dropped from the queue while it was being sent is marked delivered when Telegram accepts it.
- ➕ Review 5:
  - each event kept before the state read records the fallback quiet window in force when it was consumed, and the replay uses it; an event consumed while no settings were known (the settings read at start failed and nothing installed them yet) uses the window of the settings the state was read with. API-key events are not kept: the replay always runs before the first routing poll, so the fallback detector ignores them, and kept they could push a subscription recovery out of the buffer;
  - a fallback episode that `Conditions` reported ended is marked `Closed` (persisted): a longer quiet window saved later neither re-announces it nor lets a request join it, and the next request opens a new episode;
  - a 429 wait that the context cut short reports what was left of it as `TelegramError.RetryAfter` (a wait already slept out is not reported), so a cancelled test send still holds the deliveries;
  - the `retry_after` holds have their own mutex (`holdsMu`). A test send settles its hold without `stateMu`, so it does not wait for a delivery round's state write, and the round checks the hold before every message.
- ➕ Review 6:
  - an enabled round installs the settings it loaded for the event-fed detectors before it retries the state read, so the events kept while that read fails record the quiet window in force, not an unknown one a later save would stand in for;
  - the detectors track the CPA their state belongs to (`detectorBaseURL`); events the collector consumed from another CPA (`HandleUsageEvents` passes the collector's `CPAUpstreamURL`, normalised like the resolver's) are observed and also kept (`otherCPA`) until the next round resolves the connection. A round that switches to their CPA replays them into the reset detectors, so a new CPA's failures consumed before that round, or before a late state read, are not lost; events of any other CPA are dropped. The kept events go only as far as that round;
  - a delivery settles its `retry_after` hold right after Telegram answers, before `stateMu`, and each hold records when its Telegram result came back: a hold change applied after a newer one of the same bot and chat (a test send's success) is ignored.
- ➕ Review 7:
  - events of another CPA than `detectorBaseURL` are kept in `otherCPA` *instead of* observed (Review 6 observed them too): a late batch of the old CPA that arrives after the switch would otherwise open a fallback episode or count failures on the new one. The state-read replay also leaves them out of the restored detectors. With no known CPA yet (a fresh installation before its first enabled round) every event is the detectors' own and nothing is kept, so a default-disabled installation buffers nothing;
  - every consumed batch gets an intake sequence number, and a round reads it before resolving the connection. When the round records the connection it replays the kept events of that CPA (after the reset on a switch) and keeps those of another CPA consumed after its read, for the next round: the collector may have switched to a new CPA after this round resolved the old one. Older ones are dropped, so the buffer lives until the next enabled round at most (or, while alerts are off or unconfigured, until one, bounded at 10,000 events);
  - a credentials answer with an entry without `auth_index` fails the poll: CPA lists the auth files on disk (no `auth_index`, `account_type` or state) while its auth manager is unavailable, and read as the pool it would prune firing down credentials and resolve capacity alerts. The failed poll counts towards `cpa_unreachable`, since CPA cannot serve requests then;
  - a 429 wait that the context cut short also reports how long before the return Telegram answered (`TelegramError.RetryAfterAge`); the hold is ordered by that answer, so a test that succeeded during the wait is not overridden by the cancelled one.
- ➕ Review 8:
  - with no known CPA yet, the detectors take the CPA of the first events observed (after a state retry, that of the newest kept event) as theirs, instead of treating every event as their own: a fresh installation whose collector consumed from one CPA while alerts were off resets the detectors when its first enabled round resolves another. This replaces Review 7's "nothing is kept" for that case; a single-CPA installation still keeps nothing;
  - the engine saves the detectors' CPA with their state (`syncDetectorStateLocked` sets both), and the switch copies the reset detectors into the engine at once, so a settings save during the switching round's poll cannot write the old CPA's detector state under the new URL;
  - the events kept from another CPA are saved with the detector state (`State.Detectors["other_cpa"]`), so an orderly stop before the switching round keeps the new CPA's failures. Restored, they carry intake sequence 0, so a first round that resolves another CPA drops them;
  - the switch drops the old CPA's firing keys silently, keeping history and the adoption marks: the forecast may not be valid for an hour, and the old forecast must not stay under current alerts meanwhile;
  - a `retry_after` record of another bot or chat, including a success, is dropped only once no older result of it can still be applied (twice the send deadline), so a later result for another chat cannot let a stale 429 hold the first one again;
  - not changed: CPA answering an empty disk-only list. The disk list is served only while CPA's management handler has no auth manager, which the CPA server built by `sdk/cliproxy` always has, and an empty auth directory then means CPA has no credentials at all.
- ➕ Review 9:
  - a send round also stops before its next message once the CPA connection no longer resolves to the base URL the round evaluated (resolved again before every message), and wakes `Run`: the next round drops the old CPA's queue (`PendingCPAChangedError`) instead of this one sending it;
  - a round that settles kept events of another CPA copies what is left of them into the engine at once, so a settings save during its poll cannot write back events it dropped;
  - `StopAndWait` retries a state read that failed so far before its final write (`loadStateBeforeStop`), so the events kept since the start are replayed and saved instead of lost; it waits for a settings save holding `settingsMu` only until its deadline;
  - shutdown stops the collector and waits for the batch it was processing (`collector.Manager.StopAndWait`, `stopCollectorWorker`, 5 s at most) before alerting's final write: a batch stored after that write would never reach the alerts.
- ➕ Review 10:
  - a send round resolves the CPA connection before it checks the settings generation and the `retry_after` hold: the lookup may wait on the store, and a save or a hold that comes meanwhile still stops the message instead of it going to the old chat;
  - `collector.Manager.StopAndWait` fences later starts: a manager-config or setup save while the HTTP server still serves during shutdown starts no collector that could store a batch after alerting's final write;
  - `StopAndWait` returns the error of a state read that still failed, or the deadline when it gave up waiting for a settings save, when events were kept since the start: the final write is skipped then and they are lost. With none kept the saved state is still current, and the stop returns nil.
- [x] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/alerting/...` - must pass before task 11

### Task 11: Event intake, run loop and shutdown
- [x] implement `HandleUsageEvents(ctx, cfg, events)`: feeds the down and fallback detectors synchronously under the detector mutex (never blocks on I/O), then a non-blocking send on a wake channel (capacity 1) when a fallback episode opened. Implement `UpdateRuntimeConfig` as a wake only
- [x] implement `Run(ctx)`: a 60 s ticker plus the wake channel. Each wake runs `Tick`; a wake from events evaluates without a new poll when the last poll is under 60 s old. The engine, the notifier and persistence run only on this goroutine
- [x] implement `StopAndWait(ctx)`: stop `Run`, let an in-flight send finish or cancel at the deadline, persist the final state, and return within the deadline
- [x] write tests:
  - events arriving during a tick under `-race` give exactly one fallback-opened message;
  - `HandleUsageEvents` never blocks when the wake channel is full;
  - a wake triggers an evaluation;
  - `StopAndWait` persists the state and returns within the deadline while the notifier stub hangs.
- ➕ Implemented in `alerting/loop.go`. Details:
  - `Run` evaluates once at start; ticks run on a context detached from `Run`'s ctx (the process context is cancelled before the stop calls in `main.go`), so only the `StopAndWait` deadline cancels an in-flight send;
  - an event wake polls when the last poll attempt is `TickInterval` old; `UpdateRuntimeConfig` sets a poll request, so its wake always polls;
  - `StopAndWait` waits for `Run` until the deadline less a reserve (a quarter of the remaining time, at most 1 s), then cancels the round's I/O, copies the event-fed detector state into the engine and writes the final state. Later writes from an abandoned round are suppressed, and the round's transitions stay pending for after the restart. It returns `ctx.Err()` when the round had to be cut, and `ErrStopped` on a second call;
  - tests are in `loop_test.go` (a gate notifier holds `Send`; the `afterTick` hook signals finished rounds).
- [x] run `cd apps/manager-server && go test -race ./internal/service/alerting/...` - must pass before task 12

### Task 12: Wiring
- [x] add `AlertsTelegramBaseURL` to `config.Config` (`internal/config/config.go`), default `https://api.telegram.org`; empty means the default
- [x] add an `AlertingService` field to `app.Context` (`internal/app/context.go`), built from `st.Settings`, the `managerConfigService` resolver and `cfg.AlertsTelegramBaseURL`
- [x] in `cmd/cpa-manager-plus/main.go`:
  - add the service to `worker.NewUsageEventFanout(...)` (`:235`);
  - start `go …AlertingService.Run(ctx)` in the background-workers block;
  - call `stopAlertingService(…, 10*time.Second)` next to `stopUsageExportService` (`:334`).
- [x] write tests: the fanout passes `UpdateRuntimeConfig` and events through to the service; `app.Context` builds the service with the default Telegram base URL
- ➕ Implemented. Details:
  - `AlertsTelegramBaseURL` is read from `CPA_MANAGER_ALERTS_TELEGRAM_BASE_URL` or `alertsTelegramBaseUrl` in `config.json`; `config.DefaultAlertsTelegramBaseURL` mirrors `alerting.DefaultTelegramBaseURL` (config cannot import alerting: alerting -> collector -> config), and a test pins them equal;
  - `alerting.New` trims the base URL and exposes it as `TelegramBaseURL()` for the context test;
  - tests: `alerting/wiring_test.go` (fanout pass-through, base URL default), `app/context_alerting_test.go`, `config_test.go` (`TestLoadAlertsTelegramBaseURL`), `main_test.go` (`TestStopAlertingServiceIsBounded`).
- [x] run `npm run manager-server:test` - must pass before task 13

### Task 13: HTTP endpoints
- [x] create `internal/http/controller/alerts/handler.go` with `middleware.AuthorizePanel`:
  - `GET /usage-service/alerts/settings`: the settings without the token, plus `bot_token_set` and `bot_token_unreadable`.
  - `PUT /usage-service/alerts/settings`: 400 with a code on validation errors, 409 on a revision conflict.
  - `POST /usage-service/alerts/test`: sends synchronously within the notifier deadline and returns ok or a redacted error.
  - `GET /usage-service/alerts/status`.
  - 405 on other methods.
- [x] register the routes in `internal/http/router/router.go` next to usage export (`:53-54`)
- [x] write endpoint tests in `internal/httpapi/alerts_test.go` with `newTestHandlerWithConfig` and `AlertsTelegramBaseURL` pointing at an `httptest` stub:
  - auth required; 405s; settings round trip; the token is never returned;
  - validation and conflict codes;
  - the test send reaches the stub with the chat id, and the response holds no token (`assertNoSecrets`);
  - status decoded into a struct with exactly these fields: `firing[]{key,kind,severity,fired_at_ms,data}`, `history[]{at_ms,key,kind,severity,transition,sent,send_error}`, `forecast{claude,codex}{state,eta_ms,remaining_weighted_percent,burn_per_hour}`, `pending_count`, `last_poll_at_ms`, `last_poll_error`, `last_send{at_ms,ok,error}`.
- ➕ Implemented. Details:
  - the settings view field is renamed `bot_token_configured` -> `bot_token_set` (Go `BotTokenSet`) to match this task;
  - `GET`/`PUT settings` answer the settings view itself, `GET status` the `Status`, `POST test` `{"ok":true}`; errors are `{"error","code"}`: settings validation 400 with the service code, stale revision 409 `settings_changed`, malformed body 400 `invalid_request`, a failed delivery 502 `send_failed` (new `alerting.SendError` carries the redacted text), storage failures 503;
  - the test body is optional; when present it must be one JSON object;
  - status field tests seed `alerts_state_v1` before the app is built so `firing[]` and `history[]` have entries, then check the exact key sets and decode with `DisallowUnknownFields`.
- [x] run `npm run manager-server:test` - must pass before task 14

### Task 14: Panel API client and locale strings
- [x] create `apps/web/src/features/system/alertsApi.ts` (pattern `usageExportApi.ts`): typed settings, status and test calls using the field names pinned in Task 13
- [x] add an `alerts` object to `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`: page title, field labels and hints, kinds, severities, status labels, the forecast line ("Claude: pool runs out in ~{{eta}}" / "not within {{hours}} h" / "insufficient data"), error codes
- [x] write `alertsApi.test.ts` (request shapes, error mapping; fixtures use the Task 13 field names)
- [x] write `apps/web/src/features/system/alertsLocales.test.ts` mirroring `usageExportLocales.test.ts`: the same `alerts.*` key paths in all 4 locales, no empty strings
- [x] run `npm run type-check`, `npm run lint`, `npm run test:web` - must pass before task 15
- ➕ Implemented. Details:
  - `alertsApi.ts` exports `getAlertSettings`, `saveAlertSettings`, `getAlertStatus` and `sendAlertTest` (POST `{}`), `AlertsApiError` (message, status, code) and `ALERTS_ERROR_CODES` / `isAlertsErrorCode`; the test call waits 75 s (`TEST_TIMEOUT_MS`), longer than the server's 60 s Telegram send deadline, so the server's answer wins;
  - the `alerts` locale object sits after `usage_export` and already holds the Task 15 page strings (token set/replace/clear, thresholds, kind toggles and hints, firing/history columns, delivery states); `alertsLocales.test.ts` also checks that `errors`, `kinds`, `severities` and `transitions` name exactly the server values and that the forecast placeholders survive translation;
  - ⚠️ `npm run lint` failed on a pre-existing `react-hooks/set-state-in-effect` error in `usage-analytics/useUsageAnalytics.ts` (routing keys reset inside the effect). Fixed by keeping the loaded keys tagged with the connection and refresh they answer and deriving `null` otherwise. Review 3: `main` fixed the same lint error with a request object compared by identity, which also refuses an earlier visit's answer after switching back to a server; the hook and its test now match `main` exactly.

### Task 15: Panel page, route and System link
- [x] create `apps/web/src/features/system/AlertsPage.tsx` + `.module.scss` (pattern `UsageExportPage.tsx`):
  - a settings form: the write-only token field (set / replace / clear, unreadable warning), chat id, language, thresholds and timings, per-kind toggles;
  - Save with the revision; a "Send test" button;
  - status: CPA data freshness, the last send result, pending count, a forecast line per provider, the firing alerts table, the recent history table;
  - the demo mode guard like `UsageExportPage.tsx:385-387`.
- [x] add `apps/web/src/pages/AlertsPage`, route `/system/alerts` in `apps/web/src/router/MainRoutes.tsx`, and a link card in `apps/web/src/features/system/SystemPage.tsx` next to Usage export
- [x] write `AlertsPage.test.tsx`: renders settings and status, saves, conflict message, test button success/error, token never prefilled, unreadable token warning
- [x] run `npm run type-check`, `npm run lint`, `npm run test:web`, `npm run check:demo-isolation` - must pass before task 16
- ➕ Implemented. Details:
  - the form keeps the latest server settings plus the unsaved edits per field, so after a 409 `settings_changed` the re-read settings show under the edits and the next save carries the new revision; an empty number field is left out of the save (server default);
  - the status is re-read every 30 s (`ALERTS_STATUS_POLL_INTERVAL_MS`), after a save and after a test send; the header refresh re-reads settings and status;
  - validation codes and `send_failed` are shown through `alerts.errors.*`;
  - the forecast ETA is formatted locally with the `usage_stats.duration_unit_*` strings (two largest units), because `utils/usage.ts` pulls in the i18n bootstrap;
  - severity pills use their own `severityInfo/Warning/Critical` classes so they do not collide with the `.warning` banner style;
  - the System card uses `IconTriangleAlert` and the same `updates.available` guard as Usage export.
- ➕ Review 3: kind toggles are edited per kind (`kindEdits`), so after a 409 a toggle that another operator saved meanwhile is shown and kept by the next save.

### Task 16: Verify acceptance criteria
- [x] confirm the Task 10 acceptance tests and the Task 13 endpoint tests pass unchanged
- [x] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/alerting/...`
- [x] run `npm run type-check`, `npm run lint`, `npm run test`
- [x] run `npm run build` and `npm run check:demo-isolation`
- [x] run `gofmt -l apps/manager-server/internal/service/alerting apps/manager-server/internal/http/controller/alerts apps/manager-server/internal/repository/setting` - must print nothing

### Task 17: [Final] Update documentation
- [x] add an "Alerts" section to `docs/personal-quota.md`:
  - what each kind means and its defaults;
  - creating a bot with @BotFather and finding the chat id;
  - known limits:
    - forecast warm-up of about 1 h after a restart;
    - Claude credentials all weigh 1;
    - quota is observed only from traffic through CPA;
    - fallback detection depends on routing profiles;
    - no alerts for individual 429s;
    - a crash between a Telegram ack and the state save can repeat one message.
- [x] add `apps/docs/en/operations/alerts.md` and the zh mirror `apps/docs/operations/alerts.md`, following `usage-export.md`. Add the alerts endpoints to the endpoint tables in `apps/docs/{,en/}operations/manager-server.md`, the encrypted bot token to the `data.key` notes (`backup.md`, `manager-server.md`), the System card to `apps/docs/{,en/}manual/system.md`, and the sidebar entries
- [x] add the feature to the README feature list (and `README_CN.md` if it lists the usage export)
- [x] run `npm run test:repo` and `npm run docs:build` - must pass
- ➕ Implemented. Details:
  - `docs/personal-quota.md` gets an `## Alerts` section (kinds table with defaults, Telegram setup, known limits) linking the public page;
  - the new `alerts.md` pages also list `CPA_MANAGER_ALERTS_TELEGRAM_BASE_URL`, which is added to the environment tables of both `manager-server.md` pages next to the four alerts endpoints, the stored-data list and the `data.key` notes;
  - README and README_CN also name the bot token in the `data.key` backup and encryption lines and Telegram alerts among the external calls.

## Technical Details
- Condition keys: `down:<provider>:<auth_index>`, `capacity:<provider>`, `forecast:<provider>`, `fallback:<provider>`, `cpa_unreachable`. Severities: `warning`, `critical`. Transitions: `fired`, `escalated`, `deescalated`, `resolved`.
- Persisted settings `alerts_settings_v1`:
  ```json
  {"enabled": false, "chat_id": "", "bot_token": "enc:v1:…", "language": "ru",
   "capacity_threshold": 1, "forecast_horizon_hours": 12, "down_after_minutes": 5,
   "fallback_quiet_minutes": 15,
   "kinds": {"down": true, "capacity": true, "forecast": true, "fallback": true, "cpa_unreachable": true},
   "revision": 3, "updated_at_ms": 0}
  ```
- Persisted state `alerts_state_v1`:
  - firing conditions `{key, kind, severity, fired_at_ms, data}`;
  - pending `{id, created_at_ms, transition, attempts, last_error}`;
  - history `[{at_ms, key, kind, severity, transition, sent, send_error}]`, capped at 50;
  - detector state `{down: {credentials: {<auth_index>: …}}, fallback: {episodes: {<provider>: …}}}`;
  - the CPA base URL the state belongs to.
  - No secrets and no raw client keys anywhere in it.
- Loop: `Run` ticks every 60 s and on wake. Only the `Run` goroutine touches the engine, the notifier and persistence. `HandleUsageEvents` updates detector state under a mutex and wakes `Run` when a fallback episode opens, so the fallback alert is not delayed by up to 60 s.
- Delivery: at-least-once per transition within 24 h. A transition is persisted as pending before sending and removed after the Telegram ack. A crash between the ack and the persistence repeats that one message.
- Message example (ru): `🔴 <b>Claude</b>: доступно 0 из 7 подписок. Ближайший сброс 23:00 (через 6 ч).` De-escalation: `🟡 <b>Claude</b>: снова доступна 1 из 7.` Recovery: `✅ <b>Claude</b>: доступно 2 из 7 подписок.`
- Forecast: step 15 min; slope window 6 h; sample retention 24 h; minimum coverage 1 h per non-blocked credential; constant pool demand.

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- Create a bot with @BotFather, put the token and chat id on `/system/alerts`, and press "Send test".
- Watch one real day:
  - the capacity alert as weekly limits hit;
  - the fallback alert when the Claude API-key fallback (Mac mini) serves requests;
  - the forecast line vs the Quota page totals (Claude is unweighted here, so expect a difference for mixed Max 5x/20x pools).
- Adjust the thresholds if they are noisy.

**Deployment**:
- Deploy as a full binary (the server changes, so a panel-only `PANEL_PATH` deploy is not enough) following the local launchd procedure: build, back up, switch the symlink, kickstart, verify `/health` and `/usage-service/alerts/status`.
