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
- **Chosen approach**: a new Go package `apps/manager-server/internal/service/alerting` with small, independently testable units:
  - `cpa` client and parser: credentials, quota signals, routing profiles.
  - `planweight` and the Claude plan probe.
  - `engine`: dedup and transitions, persisted state, history.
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
  - Forecast: unweighted pool; linear extrapolation ignoring resets inside the horizon.
  - Plan weights: every Claude credential weighted 1.
  - Forecast history: a new SQLite table; reusing `account_quota_snapshots`.
  - Fallback detection: treating every `apikey` event as fallback.
  - Engine: sending directly from detectors; periodic reminders for long-firing alerts.
  - Telegram: several recipients or chats.
  - Settings: environment variables or `config.json`; a section on the Config page.
  - Message language: English only.
- **Verified facts**:
  - No telegram/webhook/alert code exists in either repo. The only "notification" is the panel's update-check banner (`internal/service/updatecheck/service.go:315`).
  - Usage events reach workers through `collector.UsageEventHandler` (`internal/collector/collector.go:47-53`). The fanout is built at `cmd/cpa-manager-plus/main.go:235-240`. A handler that also implements `UsageRuntimeConfigHandler` receives the CPA URL and management key on every runtime config change (`collector.go:99-101`, `internal/worker/usage_event_fanout.go:37-50`). `RuntimeConfig` (`collector.go:36`) carries `CPAUpstreamURL`, `ManagementKey` and `TLSSkipVerify`. `RateLimitAutoDisableWorker` is the precedent: it is constructed with `cfg.CPAUpstreamURL`/`cfg.ManagementKey` (`main.go:193-200`) and updated through `UpdateRuntimeConfig` (`internal/worker/rate_limit_auto_disable.go:112-125`).
  - `usage.Event` (`internal/usage/event.go:19-99`) has `Provider`, `AuthType` (`oauth`/`apikey`), `AuthIndex`, `AccountSnapshot`, `AuthLabelSnapshot`, `RequestedModel`, `APIKeyHash`, `Failed`, `FailStatusCode`, `FailSummary`, `TimestampMS`. `FailBody` is sensitive and must never leave the DB (`event.go:86-88`). `APIKeyHash` is lowercase hex `sha256(strings.TrimSpace(clientKey))` (`hashString`, `event.go:1317`).
  - Local DB, last 7 days: every 401 on a subscription recovered within about 1 s (token refresh, next request 200), at times after two 401s in a row. Codex 502 appeared 1637 times on 6 accounts. A first-failure alert would be a steady stream of false positives.
  - CPA `GET /v8/management/credentials` exposes, per credential:
    - `status` (`active`/`error`), `disabled`, `unavailable`, `quota_blocked`, `next_retry_after`;
    - `quota.observed_at` and `quota.signals`: a map of the last upstream quota headers, canonical-cased.
    - CPA fork refs: `internal/api/handlers/management/auth_files.go:695-706`, `:760`, `:849`, `:937-948`.
    - Live sample (2026-12-10):
      - Claude signals: `Anthropic-Ratelimit-Unified-7d-Utilization` (`0.51`, a 0..1 fraction) and `Anthropic-Ratelimit-Unified-7d-Reset` (unix seconds), plus 5h variants when present.
      - Codex signals: `X-Codex-Primary-Used-Percent`, `X-Codex-Primary-Reset-At`, `X-Codex-Primary-Window-Minutes`, `X-Codex-Secondary-*`, `X-Codex-Plan-Type`, `X-Codex-Limit-Reached`.
      - Blocked credentials show `status: error`, `unavailable: true`, `quota_blocked: true` and a future `next_retry_after`.
  - CPA `GET /v8/management/routing/profiles` returns:
    - `api_credentials.{claude,codex}[]`: `auth_index`, `label`, `base_url`, `disabled`.
    - `shared.providers.<p>`: `mode`, `api-credential`, `fallback.target`.
    - `keys[]`: `{key, profile}`, where `key` is the RAW client API key (67 chars live). It must be hashed with sha256(trim) on read to match `usage.Event.APIKeyHash`, and never stored, logged or returned.
    - A key profile replaces the shared profile completely (CPA fork `docs/management-api-v8.md:284-300`).
  - The fallback leg is not marked in usage records. CPA only logs `Routing %s request to API key fallback` (CPA fork `sdk/cliproxy/auth/provider_fallback.go:240-249`). The Claude->Codex fallback rewrites the model and keeps the requested model (`provider_fallback.go:252-262`).
  - Live usage since 2026-12-09: 43 Claude and 1 Codex events with `auth_type=apikey` on auth indexes `0094aaba…` / `32b95b15…`. These are the fallback `api-credential`s of the shared profile.
  - `account_quota_snapshots` holds only `codex` rows with source `response_header`. Claude quota is never written server-side, because the browser fetches it. So a server-side forecast needs its own sample history.
  - Plan weights live in the panel only: `apps/web/src/features/quota/planWeight.ts:8-11`.
    - claude: pro 0.05, max_5x 0.25, max_20x 1.
    - codex: plus 0.05, pro_5x 0.25, business_premium_5x 0.25, pro_20x 1.
    - The Codex plan canonicalisation is in `apps/web/src/utils/plans/`.
    - The Claude tier comes from the OAuth profile `organization.rate_limit_tier` (`default_claude_max_20x` / `default_claude_max_5x`, commit `b996cd485`, `apps/web/src/utils/plans/providers/claude.ts`). The browser fetches the profile through CPA `POST /v8/management/requests/api-call` with `authIndex` (`apps/web/src/features/quota/providers/claude/data.ts:180-200`, constants `CLAUDE_PROFILE_URL`/`CLAUDE_REQUEST_HEADERS`).
  - Precedents for settings, secrets, loop, routes and page come from the usage export feature (`docs/plans/completed/20261130-usage-export-to-external-billing.md`):
    - Settings are JSON under versioned keys in the `settings` table (`internal/repository/setting/usage_export.go:14-15`, `upsertSetting` in `repository.go`).
    - Secrets go through `security.Protector`. `testutil.NewStore` has no protector, so values pass through as plaintext in tests.
    - Revision-checked saves come from `internal/service/usageexport/settings.go`.
    - The service is an `app.Context` field (`internal/app/context.go:66`, `:189`) started with `go …Run(ctx)` in the background-workers block (`main.go:276-291`).
    - Routes are registered directly on the mux (`internal/http/router/router.go:53-54`), and the controller is `internal/http/controller/usageexport`. Endpoint tests live in `internal/httpapi/usage_export_test.go`.
    - Panel: `apps/web/src/features/system/UsageExportPage.tsx`, `usageExportApi.ts`, `apps/web/src/pages/UsageExportPage`, route `apps/web/src/router/MainRoutes.tsx:276`, link `apps/web/src/features/system/SystemPage.tsx:368`, locales `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`.

## Context (from discovery)
- Server files:
  - `apps/manager-server/cmd/cpa-manager-plus/main.go`: fanout (`:235`), background workers block (`:276-291`), shutdown (`:332+`)
  - `apps/manager-server/internal/collector/collector.go`: `RuntimeConfig`, handler interfaces
  - `apps/manager-server/internal/worker/usage_event_fanout.go`, `rate_limit_auto_disable.go`: handler and runtime-config precedent
  - `apps/manager-server/internal/service/cpaauthfiles/client.go`: an existing server-side CPA credential-list client (`Fetch`, `:205`) whose HTTP and TLS handling can be reused or mirrored
  - `apps/manager-server/internal/service/usageexport/`: settings, status, loop and HTTP client precedent
  - `apps/manager-server/internal/repository/setting/usage_export.go`, `repository.go`: settings keys and encryption
  - `apps/manager-server/internal/app/context.go`, `internal/http/router/router.go`, `internal/http/controller/usageexport/`
  - `apps/manager-server/internal/httpapi/usage_export_test.go`, `server_test.go`, `internal/testutil/`
- Web files:
  - `apps/web/src/features/system/UsageExportPage.tsx`, `usageExportApi.ts`, `SystemPage.tsx`
  - `apps/web/src/pages/UsageExportPage*`, `apps/web/src/router/MainRoutes.tsx`
  - `apps/web/src/features/quota/planWeight.ts` (weights to port)
  - `apps/web/src/i18n/locales/*.json`
- Docs: `docs/personal-quota.md`, `README.md`; `tests/docsContentIntegrity.test.mjs` runs under `npm run test:repo`.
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
- Never log, persist or return: the bot token, the CPA management key, raw client keys from `routing/profiles`, or `FailBody`. Logs use `log.Printf` with an `[alerts]` prefix.

## Testing Strategy
- **Unit tests**: required for every task (see Development Approach above). Detectors and forecast are pure functions with table-driven scenarios.
- **HTTP tests**: endpoint tests in `internal/httpapi` like `usage_export_test.go`. CPA and Telegram are stubbed with `httptest.Server`.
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
- 2026-12-10 brainstorm: **accepted** - Plan weights source: Codex from the `X-Codex-Plan-Type` signal; Claude from a server-side OAuth profile probe through CPA `requests/api-call` once per 24 h per credential (`organization.rate_limit_tier`); unknown plan -> weight 1 - evidence: commit `b996cd485`, `apps/web/src/features/quota/providers/claude/data.ts:188`.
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
- 2026-12-10 brainstorm: **accepted** - Telegram: Bot API `sendMessage` with HTML parse mode and escaping; one bot token (encrypted with the data key) plus one chat id; bounded queue; retries honour `parameters.retry_after` and 5xx - evidence: `internal/repository/setting/usage_export.go` (encrypted secret precedent).
- 2026-12-10 brainstorm: **accepted** - Settings UI: a System -> Alerts page like Usage export; routes `/usage-service/alerts/{settings,test,status}` - evidence: `apps/web/src/features/system/UsageExportPage.tsx`, `internal/http/router/router.go:53`.
- 2026-12-10 brainstorm: **accepted** - Message language: ru and en templates selected in settings, default ru - evidence: `apps/web/src/i18n/locales/ru.json`, the user writes in Russian.

## Implementation Steps

### Task 1: CPA snapshot client and quota-signal parsing
- [ ] create `apps/manager-server/internal/service/alerting/cpa.go`:
  - types `CredentialState` (provider, auth_index, auth type, label/account, status, disabled, unavailable, quota_blocked, next_retry_after, observed_at, raw signals) and `RoutingState`;
  - fetch `GET /v8/management/credentials` and `GET /v8/management/routing/profiles` with the management key from `RuntimeConfig`, honouring `TLSSkipVerify` (reuse/mirror `service/cpaauthfiles/client.go`);
  - bounded response size and timeout.
- [ ] parse quota signals case-insensitively into `QuotaWindows` per credential:
  - Claude: 5h/7d utilization (fraction -> percent), reset (unix s).
  - Codex: primary/secondary used percent, reset at, window minutes, plan type, limit reached.
  - Expose a `WeeklyWindow()` helper: Claude 7d; the Codex window with the longest window minutes.
  - Missing or garbage values yield "unknown", never a panic.
- [ ] parse routing profiles into fallback targets:
  - per profile (shared + each key profile) and provider: `mode`, `api-credential`, `fallback.target`.
  - Key profiles are identified by sha256(trim(raw key)) hex computed on read. The raw key is dropped immediately and never stored in any struct that outlives the parse.
- [ ] write tests with JSON fixtures shaped like the live sample (synthetic values, no real keys): full parse, canonical/lower-case headers, missing quota, malformed numbers, codex weekly window selection, key hashing equals `usage` hashing of the same key
- [ ] write tests for HTTP errors: non-2xx, timeout, oversized body, invalid JSON. Assert the management key and raw client keys never appear in errors
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 2

### Task 2: Plan weights and the Claude plan probe
- [ ] create `alerting/planweight.go`: port the weights from `apps/web/src/features/quota/planWeight.ts:8-11` and the plan canonicalisation they rely on (Codex plan strings from `X-Codex-Plan-Type`; Claude `default_claude_max_20x`/`_5x`/pro). Unknown -> weight 1
- [ ] create `alerting/planprobe.go`:
  - for each Claude subscription credential, POST CPA `/v8/management/requests/api-call` with `authIndex`, GET to the Claude OAuth profile URL, and the same headers as `CLAUDE_PROFILE_URL`/`CLAUDE_REQUEST_HEADERS` in `apps/web/src/features/quota/providers/claude/data.ts`;
  - parse `organization.rate_limit_tier` / `has_claude_max` / `has_claude_pro`;
  - cache per auth_index for 24 h; at most one probe in flight; failures keep the old value and retry after 1 h.
- [ ] write tests for plan canonicalisation and weights (every listed plan, unknown, empty)
- [ ] write tests for the probe with an `httptest` CPA stub: success tiers, non-2xx, upstream non-2xx in the api-call envelope, cache hit within 24 h, retry after failure (injected now)
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 3

### Task 3: Alert engine, history and message templates
- [ ] create `alerting/engine.go`:
  - `Condition{Key, Kind, Severity, Firing bool, Data}`; `Engine.Apply(now, []Condition) []Transition` compares with stored state and emits only firing->resolved and resolved/absent->firing transitions.
  - Severity escalation (warning->critical) on a firing key is a transition too.
  - A detector can declare its keys "frozen" (no data) so absent keys are not resolved.
- [ ] keep state as a serialisable struct: firing conditions with first-fired time, history ring of the last 50 transitions with send outcome. Expose `Snapshot()` for status
- [ ] create `alerting/messages.go`:
  - ru and en templates for every kind and transition: down, capacity warning/critical, forecast, fallback opened/closed, cpa_unreachable, test.
  - HTML-escape every interpolated value; format times in the server's local zone with relative "in 6 h".
- [ ] write tests for engine transitions: first fire, repeated fire (no message), escalation, resolve, frozen keys survive, restore from serialised state then no duplicate
- [ ] write tests for templates: both languages for each kind, escaping of `<>&` in labels
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 4

### Task 4: Settings and state persistence with an encrypted bot token
- [ ] add `internal/repository/setting/alerts.go`:
  - `alerts_settings_v1` and `alerts_state_v1` keys;
  - `LoadAlertSettings`/`SaveAlertSettings`/`LoadAlertState`/`SaveAlertState`;
  - the bot token protected with the existing protector like the usage export service key; an unreadable token is logged without its value and treated as missing.
- [ ] add `model.AlertSettings` and `alerting/settings.go`:
  - fields: enabled, chat id, token set/clear semantics (empty keeps, `clear_bot_token` removes, both -> error), language (`ru`|`en`), capacity threshold (0..50, default 1), forecast horizon hours (1..72, default 12), down after minutes (1..60, default 5), fallback quiet minutes (1..240, default 15), per-kind toggles (down, capacity, forecast, fallback, cpa_unreachable; all on), revision.
  - validation with stable error codes like `usageexport.SettingsError`;
  - a revision check that refuses stale saves;
  - enabling requires a token and chat id.
- [ ] write tests for settings validation (every bound, token keep/clear/conflict, enabling without token/chat), revision conflict
- [ ] write repository tests: round trip, token encrypted at rest when a protector exists, plaintext passthrough in `testutil.NewStore`, state round trip
- [ ] run `npm run manager-server:test` - must pass before task 5

### Task 5: Telegram notifier
- [ ] create `alerting/notifier.go` with `type Notifier interface { Send(ctx, Message) error }`
- [ ] create `alerting/telegram.go`:
  - POST `https://api.telegram.org/bot<token>/sendMessage` with `chat_id`, `text`, `parse_mode: HTML`, `disable_web_page_preview`; base URL injectable for tests.
  - Bounded queue (e.g. 64, drop oldest with a log line); a single sender goroutine.
  - Retries: on 429 wait `parameters.retry_after`; on 5xx/transport errors exponential backoff, max 5 attempts; 4xx other than 429 is not retried.
  - Record the last result (time, ok, error description) for status.
  - The token never appears in logs or errors: redact the URL.
  - Text is capped at Telegram's 4096 limit.
- [ ] write tests with `httptest`: success, 429 with retry_after honoured (injected sleeper), 5xx retry then success, 400 no retry, queue overflow, redaction of the token in every error path
- [ ] run `cd apps/manager-server && go test -race ./internal/service/alerting/...` - must pass before task 6

### Task 6: Down detector
- [ ] create `alerting/detect_down.go`:
  - per auth_index state: consecutive counted failures, first failure time, last status code, last fail summary, last success time, label/account snapshot.
  - `ObserveEvents([]usage.Event)` updates from events of subscription credentials (`AuthType` oauth, provider claude/codex). Counted failures: 401, 403, 408, 5xx, status 0. 429 and other 4xx neither count nor reset. A non-failed event resets the state.
  - `Evaluate(now, credentials)` yields a firing condition `down:<provider>:<auth_index>` when failures >= 3 and the first failure is older than `down after` with no success since.
  - The condition resolves on success, or when the poll shows the credential removed or disabled (resolved with that reason).
  - Never include `FailBody`; `FailSummary` is truncated.
- [ ] write table tests: token-expiry pattern (401 then 200 within 1 s) never fires; 3 failures over 5 min fires; 429 ignored; 400 ignored; success resolves; disabled credential resolves; apikey events ignored
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 7

### Task 7: Capacity and CPA-unreachable detectors
- [ ] create `alerting/detect_capacity.go`:
  - per provider (claude, codex) over subscription credentials that are not disabled: M = count, available = not `quota_blocked` and not `unavailable`.
  - `capacity:<provider>` warning when available <= threshold, critical when available == 0. No condition when M == 0.
  - Data: N, M, soonest future `next_retry_after` among blocked credentials.
- [ ] create `alerting/detect_cpa.go`:
  - track the last successful poll; `cpa_unreachable` fires after 5 min of failed polls and resolves on the next success.
  - While polls fail, poll-based detector keys (capacity, forecast, down's poll-driven resolution) are frozen, not resolved.
- [ ] write table tests: 7 credentials with 4 blocked and threshold 1 (no alert), 6 blocked (warning), 7 blocked (critical, escalation), disabled credentials excluded from M, soonest reset selection; unreachable timing and freeze
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 8

### Task 8: Forecast
- [ ] create `alerting/forecast.go`:
  - an in-memory sample buffer per credential: weekly-window used percent, reset time, observed time. Append only when the value or the reset changes. Drop samples older than 24 h and samples from before the latest reset (a drop in utilization or a new reset time starts a new cycle).
- [ ] implement `Forecast(now, credentials, samples, weights, horizon)` per provider:
  - per-credential burn = (last - first) / Δt over the samples of the last 6 h within the current cycle;
  - a blocked credential counts as 100% used until its reset / `next_retry_after`;
  - pool remaining `R = Σ w·(100 - used)`, pool burn `B = Σ w·burn`;
  - step 15 min to the horizon: `R -= B·step`; at each credential reset inside the horizon add back `w·min(100, used + burn·(t_reset - now))`;
  - empty when `R <= 0`.
  - Result: `ok` with ETA or "not within horizon", or "insufficient data" when the pool has under 1 h of samples in total.
- [ ] produce the `forecast:<provider>` condition when ETA <= horizon. Data: ETA, remaining weighted percent, burn per hour. The latest result per provider is kept for status even when not firing
- [ ] write table tests: steady burn empties at the expected step; a reset inside the horizon postpones exhaustion; weights change the ETA (one max_20x vs four pro); zero burn never fires; insufficient data; cycle reset clears the slope; blocked credentials
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 9

### Task 9: Fallback detector
- [ ] create `alerting/detect_fallback.go`:
  - from the latest `RoutingState`, resolve the profile of each event: the key profile whose hash equals `event.APIKeyHash`, else shared.
  - An event is an API-key fallback when `AuthType` is apikey, the profile's provider has `fallback.target == "api"`, `mode != "api"`, and `api-credential == event.AuthIndex`.
  - An event is a Claude->Codex fallback when the provider is `codex` and `RequestedModel` starts with `claude-`.
  - Per provider episode (`fallback:<provider>`, the Codex leg counts under claude): opened at the first event; data holds the target label, request count and start time. It resolves after `fallback quiet minutes` without events, and the resolve message carries the count and duration.
  - Without routing data yet, events are buffered for one poll cycle at most, then dropped with a log line.
- [ ] write table tests: shared-profile fallback; key profile with fallback off and the same credential in `mode: api` (not counted); Claude->Codex model; episode count and close after quiet time; no routing data
- [ ] run `cd apps/manager-server && go test ./internal/service/alerting/...` - must pass before task 10

### Task 10: Alerting service loop and wiring
- [ ] create `alerting/service.go`:
  - `Service` holding settings, the engine, the detectors, the notifier, runtime config (mutex) and an injected clock;
  - `HandleUsageEvents` (feeds down + fallback; non-blocking, events copied into a bounded channel) and `UpdateRuntimeConfig`;
  - `Run(ctx)`: every 60 s poll CPA, feed forecast samples, run the plan probe when due, evaluate all detectors, apply the engine, send transitions for kinds enabled in settings, persist state.
  - Disabled or unconfigured: the loop still polls nothing and sends nothing. State is kept so enabling later does not burst old alerts: on enable, current firing conditions are adopted silently.
- [ ] add `SendTest(ctx)` and `Status()`:
  - firing conditions; last 50 history entries;
  - latest forecast per provider; last poll time/error; last send result.
- [ ] wire: an `AlertingService` field on `app.Context` (`internal/app/context.go`), built from `st.Settings`. In `cmd/cpa-manager-plus/main.go`, construct it with `cfg.CPAUpstreamURL`/`cfg.ManagementKey`, add it to `worker.NewUsageEventFanout(...)`, and start `go …AlertingService.Run(ctx)` in the background-workers block.
- [ ] write service tests with stub CPA + stub notifier + injected clock: an end-to-end tick produces one message per transition; restart from persisted state sends nothing; disabled sends nothing; enabling adopts current conditions silently; a per-kind toggle off suppresses that kind
- [ ] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/alerting/...` - must pass before task 11

### Task 11: HTTP endpoints
- [ ] create `internal/http/controller/alerts/handler.go` with `middleware.AuthorizePanel`:
  - `GET /usage-service/alerts/settings`: settings without the token, `bot_token_set` bool.
  - `PUT /usage-service/alerts/settings`: 400 with code on validation errors, 409 on a revision conflict.
  - `POST /usage-service/alerts/test`: sends the test message synchronously with a timeout; returns ok/error description.
  - `GET /usage-service/alerts/status`.
- [ ] register the routes in `internal/http/router/router.go` next to usage export (`:53-54`)
- [ ] write endpoint tests in `internal/httpapi/alerts_test.go` (pattern `usage_export_test.go`): auth required, settings round trip, token never returned, validation and conflict codes, test send against a Telegram stub, status shape
- [ ] run `npm run manager-server:test` - must pass before task 12

### Task 12: Panel API client and locale strings
- [ ] create `apps/web/src/features/system/alertsApi.ts` (pattern `usageExportApi.ts`): typed settings, status, test calls
- [ ] add an `alerts` object to `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`: page title, field labels and hints, kinds, severities, status labels, forecast line ("Claude: pool runs out in ~{{eta}}" / "not within {{hours}} h" / "insufficient data"), error codes
- [ ] write `alertsApi.test.ts` (request shapes, error mapping) and extend the locale key-parity test if one covers features (pattern `usageExportLocales.test.ts`)
- [ ] run `npm run type-check`, `npm run lint`, `npm run test:web` - must pass before task 13

### Task 13: Panel page, route and System link
- [ ] create `apps/web/src/features/system/AlertsPage.tsx` + `.module.scss` (pattern `UsageExportPage.tsx`):
  - settings form with the write-only token field (set / replace / clear), chat id, language, thresholds, per-kind toggles;
  - Save with revision; a "Send test" button;
  - status: CPA data freshness, last send result, forecast line per provider, firing alerts table, recent history table.
  - Demo mode guard like the usage export page.
- [ ] add `apps/web/src/pages/AlertsPage`, route `/system/alerts` in `apps/web/src/router/MainRoutes.tsx`, and a link card in `apps/web/src/features/system/SystemPage.tsx` next to Usage export
- [ ] write `AlertsPage.test.tsx`: renders settings and status, saves, conflict message, test button success/error, token never prefilled
- [ ] run `npm run type-check`, `npm run lint`, `npm run test:web`, `npm run check:demo-isolation` - must pass before task 14

### Task 14: Verify acceptance criteria
- [ ] verify with service-level tests: the test message is sent; a credential failing >=3 times with no success for 5 min yields exactly one alert and one recovery; capacity <= threshold yields one alert and one recovery; a forecast under the horizon yields one alert; the first fallback request yields one alert and a closing message after the quiet time; a restart does not duplicate; per-kind toggles respected
- [ ] verify no secret leaks: grep logs/errors in tests for the token, the management key and raw client keys
- [ ] run `npm run manager-server:test` and `cd apps/manager-server && go test -race ./internal/service/alerting/...`
- [ ] run `npm run type-check`, `npm run lint`, `npm run test`
- [ ] run `npm run build` and `npm run check:demo-isolation`
- [ ] run `gofmt -l apps/manager-server/internal/service/alerting apps/manager-server/internal/http/controller/alerts` - must print nothing

### Task 15: [Final] Update documentation
- [ ] add an "Alerts" section to `docs/personal-quota.md`:
  - what each kind means and its default thresholds;
  - creating a bot with @BotFather and finding the chat id;
  - known limits: forecast warm-up after restart; idle credentials not observed; fallback detection depends on routing profiles; no alerts for individual 429s.
- [ ] add the feature to the README feature list (and `README_CN.md` if it lists the usage export)
- [ ] run `npm run test:repo` and `npm run docs:build` - must pass

## Technical Details
- Condition keys: `down:<provider>:<auth_index>`, `capacity:<provider>`, `forecast:<provider>`, `fallback:<provider>`, `cpa_unreachable`. Severities: `warning`, `critical`, `info` (fallback closed / test).
- Persisted settings `alerts_settings_v1`:
  ```json
  {"enabled": false, "chat_id": "", "bot_token": "enc:v1:…", "language": "ru",
   "capacity_threshold": 1, "forecast_horizon_hours": 12, "down_after_minutes": 5,
   "fallback_quiet_minutes": 15,
   "kinds": {"down": true, "capacity": true, "forecast": true, "fallback": true, "cpa_unreachable": true},
   "revision": 3, "updated_at_ms": 0}
  ```
- Persisted state `alerts_state_v1`: firing conditions `{key, kind, severity, fired_at_ms, data}` and history `[{at_ms, key, kind, severity, transition, sent, send_error}]` capped at 50. No secrets and no raw client keys in either.
- Loop: tick 60 s. Each tick:
  1. poll the credentials and routing profiles;
  2. update forecast samples;
  3. run the plan probe if due;
  4. evaluate the detectors;
  5. apply the engine;
  6. enqueue transitions to the notifier;
  7. persist the state when it changed.
  - Usage events arrive between ticks. Down and fallback state update immediately, and an opening fallback transition is evaluated right away, so the alert is not delayed by up to 60 s.
- Message example (ru): `🔴 <b>Claude</b>: доступно 0 из 7 подписок. Ближайший сброс 23:00 (через 6 ч).` Recovery: `✅ <b>Claude</b>: доступно 2 из 7 подписок.`
- Forecast step: 15 min; slope window: 6 h; sample retention: 24 h; minimum data: 1 h.

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- Create a bot with @BotFather, put the token and chat id on `/system/alerts`, and press "Send test".
- Watch one real day:
  - the capacity alert as weekly limits hit;
  - the fallback alert when the Claude API-key fallback (Mac mini) serves requests;
  - the forecast line vs the Quota page totals.
- Adjust the thresholds if they are noisy.

**Deployment**:
- Deploy as a full binary (the server changes, so a panel-only `PANEL_PATH` deploy is not enough) following the local launchd procedure: build, back up, switch the symlink, kickstart, verify `/health` and `/usage-service/alerts/status`.
