# Account Health Badge Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show on each quota card when a credential is failing or slow on a model compared with its peers over the last hour.

**Architecture:** manager-server reads the last hour of `usage_events` (time index forced), a pure Go rules package turns them into per-credential, per-model verdicts, and a new GET endpoint under the existing monitoring handler returns them. The web quota page fetches that once per load/refresh, independently of the quota data, and the compact card renders a badge with a popover.

**Tech Stack:** Go (manager-server, `database/sql` + SQLite, std `encoding/json`), React + TypeScript (Vite, vitest, axios), i18n JSON locales.

**Spec:** `docs/superpowers/specs/2026-12-16-account-health-badge-design.md`

## Global Constraints

- Window: 1 hour (`window=1h` is the only accepted value; anything else is 400).
- Unit: (`auth_index`, analytics model) where the model is `usageidentity.AnalyticsModelForRequest(model, requested_model)`.
- Peers: same `provider`, same `auth_type`, same model, other `auth_index`, with `>= 5` counted requests.
- Failing: `failures >= 3` and `failure_rate >= 0.20` and `failure_rate >= peer_median_failure_rate + 0.15`, at least one peer.
- Slow: `>= 3` successful TTFT samples, at least one peer with a TTFT median, `median_ttft >= 2 * peer_median_ttft` and `median_ttft - peer_median_ttft >= 2000 ms`.
- No peers → verdict `ok`.
- Not counted (left out of both requests and failures): status 499 or `context canceled`; quota exhaustion codes/types `usage_limit_reached`, `insufficient_quota`, `subscription_sharing_usage_limit_exceeded`, `credit_balance_exhausted`; any other 4xx except 408 and 429.
- The one-hour query must use `idx_usage_events_timestamp` (a test pins the plan).
- No CLIProxyAPI change, no automatic action, no notification, no settings UI. Thresholds are named constants in one file.
- Quota page must render cards normally when the health request fails or is slow.
- Repo commit attribution: end commit messages with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

- Non-JSON `fail_body` (e.g. `context canceled`, `Post "https://…": EOF`, HTML 520 pages): classification must not fail; code falls back to `http_<status>`. → Task 1 test `TestClassifyNonJSONBody`.
- Credentials with an empty `auth_index` (older/imported events): skipped, never a unit or a peer. → Task 1 test `TestEvaluateSkipsEmptyAuthIndex`.
- Successful events with `ttft_ms = 0` (non-stream requests): not TTFT samples, still counted requests. → Task 1 test `TestEvaluateIgnoresZeroTTFT`.
- Health endpoint returns 404 on an older manager-server or times out: cards render without badges, no error toast. → Task 4 test `renders cards when account health fails`.
- A card whose `auth_index` has no health entry: no badge, chips row unchanged (no empty chips row on a card that had none). → Task 5 test `renders no badge without health`.

---

### Task 1: Health rules (pure Go)

**Files:**
- Create: `apps/manager-server/internal/service/accounthealth/rules.go`
- Create: `apps/manager-server/internal/service/accounthealth/classify.go`
- Test: `apps/manager-server/internal/service/accounthealth/rules_test.go`
- Test: `apps/manager-server/internal/service/accounthealth/classify_test.go`

**Interfaces:**
- Produces:
  ```go
  package accounthealth

  const (
      Window                    = time.Hour
      MinPeerRequests           = 5
      MinFailures               = 3
      MinFailureRate            = 0.20
      MinFailureRateAbovePeers  = 0.15
      MinTTFTSamples            = 3
      SlowTTFTRatio             = 2.0
      MinSlowTTFTGapMS          = 2000
      MaxErrorCodes             = 3
      VerdictOK, VerdictSlow, VerdictFailing = "ok", "slow", "failing"
  )

  type Event struct {
      AuthIndex, Provider, AuthType string
      Model, RequestedModel         string
      Failed                        bool
      StatusCode                    int
      HeaderErrorCode, FailBody     string
      TTFTMS                        int64
  }

  type ErrorCode struct {
      Code    string `json:"code"`
      Count   int    `json:"count"`
      Counted bool   `json:"counted"`
  }

  type ModelHealth struct {
      Model                 string      `json:"model"`
      Requests              int         `json:"requests"`
      Failures              int         `json:"failures"`
      FailureRate           float64     `json:"failure_rate"`
      MedianTTFTMS          int64       `json:"median_ttft_ms"`
      TTFTSamples           int         `json:"ttft_samples"`
      PeerCount             int         `json:"peer_count"`
      PeerMedianFailureRate float64     `json:"peer_median_failure_rate"`
      PeerMedianTTFTMS      int64       `json:"peer_median_ttft_ms"`
      Verdict               string      `json:"verdict"`
      ErrorCodes            []ErrorCode `json:"error_codes"`
  }

  type Account struct {
      AuthIndex    string        `json:"auth_index"`
      Provider     string        `json:"provider"`
      AuthType     string        `json:"auth_type"`
      Verdict      string        `json:"verdict"`
      VerdictModel string        `json:"verdict_model,omitempty"`
      Models       []ModelHealth `json:"models"`
  }

  // Classify returns the display code of a failed event and whether it counts.
  func Classify(statusCode int, headerErrorCode, failBody string) (code string, counted bool)

  // Evaluate groups events into accounts sorted by auth_index, models sorted by
  // verdict severity then requests desc.
  func Evaluate(events []Event) []Account
  ```

- [ ] **Step 1: Write the failing classify tests** in `classify_test.go`:
  - `TestClassifyOverloaded`: `Classify(502, "", `{"error":{"code":"server_is_overloaded","type":"service_unavailable_error"}}`)` → `("server_is_overloaded", true)`.
  - `TestClassifyQuotaExhaustedNotCounted`: `Classify(429, "", `{"error":{"type":"usage_limit_reached"}}`)` → `("usage_limit_reached", false)`; same for `insufficient_quota`, `subscription_sharing_usage_limit_exceeded` (as `error.code`), `credit_balance_exhausted`.
  - `TestClassifyRateLimitCounted`: `Classify(429, "rate_limit", `{"error":{"type":"rate_limit_error"}}`)` → `("rate_limit", true)`.
  - `TestClassifyClientErrorsNotCounted`: `Classify(400, "", `{"error":{"code":"cyber_policy"}}`)` → `("cyber_policy", false)`; `Classify(404, "", "")` → `("http_404", false)`; `Classify(408, "", "stream error: stream disconnected")` → `("http_408", true)`.
  - `TestClassifyNonJSONBody`: `Classify(499, "", "context canceled")` → `("http_499", false)`; `Classify(500, "", `Post "https://chatgpt.com/backend-api/codex/responses": EOF`)` → `("http_500", true)`; `Classify(520, "", "<html>…")` → `("http_520", true)`.

- [ ] **Step 2: Run** `cd apps/manager-server && go test ./internal/service/accounthealth/ -run TestClassify -v` → FAIL (package/function missing).

- [ ] **Step 3: Implement `Classify`** in `classify.go`. Code = first non-empty of trimmed `headerErrorCode`, JSON `error.code`, JSON `error.type`, else `fmt.Sprintf("http_%d", statusCode)`. Parse `failBody` with `encoding/json` into a small struct; ignore parse errors. Not counted when: status 499, or body contains `context canceled`, or the code/type (either) is one of the four quota values, or `400 <= status < 500` and status not in {408, 429}.

- [ ] **Step 4: Run** the classify tests → PASS.

- [ ] **Step 5: Write the failing rules tests** in `rules_test.go`. Build events with a helper `ev(auth, model string, failed bool, status int, body string, ttft int64) Event` (provider `codex`, auth_type `oauth`, `RequestedModel` = model).
  - `TestEvaluateFlagsThrottledAccount` (the echegodaev case): account `bad` on `gpt-6.3-astra`: 2 successes (ttft 10300) + 4 failures `502 server_is_overloaded`; peers `a`, `b`, `c` each 50 successes (ttft 4000) and `a` has 1 failure 502. Expect `bad`: `Verdict == "failing"`, `VerdictModel == "gpt-6.3-astra"`, model `Requests 6, Failures 4`, `FailureRate ≈ 0.667`, `PeerCount 3`, `PeerMedianFailureRate == 0`, `ErrorCodes[0] == {server_is_overloaded, 4, true}`. Peers `a`, `b`, `c`: `ok`.
  - `TestEvaluateSmallSampleNotFlagged`: `bad` 1 success + 1 failure, peers healthy → `ok`.
  - `TestEvaluateModelWideIncidentNotFlagged`: four accounts each 10 requests with 5 failures → all `ok`.
  - `TestEvaluateNoPeersNotFlagged`: single account 10 requests, 8 failures → `ok`, `PeerCount 0`.
  - `TestEvaluatePeersSplitByAuthType`: same failing pattern as the first test but every peer has `AuthType "apikey"` → `bad` is `ok` (no peers).
  - `TestEvaluateSlow`: `bad` 5 successes ttft 9000; peers 3×20 successes ttft 3000 → `slow`; with only 2 successes → `ok`; with ttft 4500 vs 3000 (ratio 1.5) → `ok`.
  - `TestEvaluateExcludedFailuresNotCounted`: `bad` 6 events all `429 usage_limit_reached` + peers healthy → `Requests 0`, `Failures 0`, `ok`, and `ErrorCodes` contains `{usage_limit_reached, 6, false}`.
  - `TestEvaluateMergesReasoningSuffix`: events with model `gpt-6.3-astra(high)` and `gpt-6.3-astra` land in one model `gpt-6.3-astra`.
  - `TestEvaluateSkipsEmptyAuthIndex`: events with `AuthIndex ""` appear in no account and are not peers.
  - `TestEvaluateIgnoresZeroTTFT`: successes with `TTFTMS 0` raise `Requests` but not `TTFTSamples`.
  - `TestEvaluateTopThreeErrorCodes`: 5 distinct codes → 3 entries, sorted by count desc then code asc.

- [ ] **Step 6: Run** `go test ./internal/service/accounthealth/ -v` → FAIL.

- [ ] **Step 7: Implement `Evaluate`** in `rules.go`. Group key: (`AuthIndex`, analytics model); skip empty `AuthIndex`. Per unit: counted `Requests`/`Failures` via `Classify` on failed events, TTFT samples from successful events with `TTFTMS > 0`, median TTFT, error-code counts. Peer set per unit: units with same model, `Provider`, `AuthType`, different `AuthIndex`, `Requests >= MinPeerRequests`; `PeerMedianFailureRate` = median of peer failure rates; `PeerMedianTTFTMS` = median of peer median TTFTs over peers having samples. Apply the Global Constraints rules. Median of an even count = mean of the two middle values. Account verdict: worst model (`failing` > `slow` > `ok`); among failing models the highest failure rate wins `VerdictModel`, among slow the highest TTFT ratio.

- [ ] **Step 8: Run** `go test ./internal/service/accounthealth/ -v` → PASS. Run `gofmt -l internal/service/accounthealth` → no output.

- [ ] **Step 9: Commit**
  ```bash
  git add apps/manager-server/internal/service/accounthealth
  git commit -m "feat(manager): account health rules over usage events"
  ```

### Task 2: One-hour event read with forced time index

**Files:**
- Create: `apps/manager-server/internal/repository/accounthealth/repository.go`
- Test: `apps/manager-server/internal/repository/accounthealth/repository_test.go`
- Modify: `apps/manager-server/internal/store/store.go` (add field `AccountHealth accounthealthrepo.Repository` and `AccountHealth: accounthealthrepo.New(db)` in `New`)

**Interfaces:**
- Consumes: `accounthealth.Event` (Task 1).
- Produces:
  ```go
  package accounthealthrepo // directory accounthealth, import alias accounthealthrepo
  type Repository interface {
      LoadEvents(ctx context.Context, sinceMS, untilMS int64) ([]accounthealth.Event, error)
  }
  func New(db *sql.DB) Repository
  func eventsQuery() string // unexported, used by the plan test
  ```

- [ ] **Step 1: Write the failing tests** (open a temp DB with `sqliterepo.Open` + `sqliterepo.RunDerivedStartupMaintenance` as in `internal/repository/usagemonitoring/event_filter_plan_test.go`):
  - `TestEventsQueryUsesTimestampIndex`: `explain query plan` of `eventsQuery()` with args `(1, 2)` contains `idx_usage_events_timestamp (timestamp_ms>? AND timestamp_ms<=?)`.
  - `TestLoadEventsReadsWindow`: insert 3 rows into `usage_events` (one before the window, two inside, one of them failed with `fail_status_code 502`, `fail_body` JSON, `ttft_ms 0`) through the existing usage event insert path used by other repository tests (or a minimal `insert` with the required NOT NULL columns); `LoadEvents` returns exactly the two inside rows with fields mapped (`Failed`, `StatusCode`, `FailBody`, `AuthType`, `RequestedModel`).

- [ ] **Step 2: Run** `go test ./internal/repository/accounthealth/ -v` → FAIL.

- [ ] **Step 3: Implement.** Query selects `coalesce(auth_index,'')`, `coalesce(provider,'')`, `coalesce(auth_type,'')`, `coalesce(model,'')`, `coalesce(requested_model,'')`, `failed`, `coalesce(fail_status_code,0)`, `coalesce(header_error_code,'')`, `case when failed=1 then substr(coalesce(fail_body,''),1,4096) else '' end`, `coalesce(ttft_ms,0)` `from usage_events indexed by idx_usage_events_timestamp where timestamp_ms > ? and timestamp_ms <= ?`. Read-only transaction is not needed; a plain `QueryContext` is enough.

- [ ] **Step 4: Run** tests → PASS; `go build ./...` → ok.

- [ ] **Step 5: Commit**
  ```bash
  git add apps/manager-server/internal/repository/accounthealth apps/manager-server/internal/store/store.go
  git commit -m "feat(manager): read last-hour usage events for account health"
  ```

### Task 3: Service and endpoint

**Files:**
- Create: `apps/manager-server/internal/service/accounthealth/service.go`
- Modify: `apps/manager-server/internal/app/context.go` (field `AccountHealthService *accounthealthsvc.Service`, constructed with `accounthealthsvc.New(st.AccountHealth, time.Now)`)
- Modify: `apps/manager-server/internal/http/controller/monitoring/handler.go` (route)
- Test: `apps/manager-server/internal/service/accounthealth/service_test.go`
- Test: `apps/manager-server/internal/http/controller/monitoring/account_health_test.go`

**Interfaces:**
- Consumes: `Evaluate`, `Window` (Task 1); `accounthealthrepo.Repository` (Task 2).
- Produces:
  ```go
  type Response struct {
      WindowMS      int64     `json:"window_ms"`
      GeneratedAtMS int64     `json:"generated_at_ms"`
      Accounts      []Account `json:"accounts"`
  }
  type EventSource interface { LoadEvents(ctx context.Context, sinceMS, untilMS int64) ([]Event, error) }
  func New(source EventSource, now func() time.Time) *Service
  func (s *Service) AccountHealth(ctx context.Context) (Response, error)
  ```
  HTTP: `GET /v0/management/monitoring/account-health?window=1h` → 200 `Response`; missing `window` means `1h`; other value → 400; non-GET → 405; panel auth as for the other monitoring routes. `Accounts` is `[]` (never `null`) when empty.

- [ ] **Step 1: Write the failing tests.**
  - `TestServiceAccountHealthUsesOneHourWindow`: fake source records `sinceMS/untilMS`; with `now = 2026-12-16T12:00:00Z` expect `untilMS - sinceMS == 3600000`, `WindowMS == 3600000`, `Accounts` non-nil.
  - Handler tests (follow how other controller tests build `app.Context` with an authorized panel request; if none exist for monitoring, construct `Handler{App: ...}` with a stub admin auth the same way `alerts` controller tests do): GET with `window=1h` → 200 and JSON has `accounts`; `window=24h` → 400; POST → 405.

- [ ] **Step 2: Run** `go test ./internal/service/accounthealth/ ./internal/http/controller/monitoring/ -v` → FAIL.

- [ ] **Step 3: Implement** the service and register the path in `Handler.Handle` before the analytics fallthrough: `if path == "/v0/management/monitoring/account-health" { h.handleAccountHealth(w, r); return }`. The router already forwards `/v0/management/monitoring/` to this handler; no router change.

- [ ] **Step 4: Run** `cd apps/manager-server && go test ./... ` → PASS; `gofmt -l .` → no output.

- [ ] **Step 5: Commit** (live verification happens in Task 6; do not open the live DB from tests)
  ```bash
  git add apps/manager-server
  git commit -m "feat(manager): account health endpoint"
  ```

### Task 4: Web API client and quota page loading

**Files:**
- Create: `apps/web/src/features/quota/accountHealth.ts`
- Modify: `apps/web/src/services/api/usageService.ts` (`monitoringAnalyticsApi.getAccountHealth`)
- Modify: `apps/web/src/features/quota/QuotaPage.tsx`
- Test: `apps/web/src/features/quota/accountHealth.test.ts`
- Test: `apps/web/src/features/quota/QuotaPage.lifecycle.test.tsx` (add cases)

**Interfaces:**
- Consumes: HTTP contract from Task 3.
- Produces:
  ```ts
  export type AccountHealthVerdict = 'ok' | 'slow' | 'failing';
  export interface AccountHealthErrorCode { code: string; count: number; counted: boolean }
  export interface AccountHealthModel {
    model: string; requests: number; failures: number; failure_rate: number;
    median_ttft_ms: number; ttft_samples: number; peer_count: number;
    peer_median_failure_rate: number; peer_median_ttft_ms: number;
    verdict: AccountHealthVerdict; error_codes: AccountHealthErrorCode[];
  }
  export interface AccountHealth {
    auth_index: string; provider: string; auth_type: string;
    verdict: AccountHealthVerdict; verdict_model?: string; models: AccountHealthModel[];
  }
  export interface AccountHealthResponse { window_ms: number; generated_at_ms: number; accounts: AccountHealth[] }

  // features/quota/accountHealth.ts
  export function indexAccountHealth(response: AccountHealthResponse | null): Map<string, AccountHealth>; // key: normalized auth_index (same normalizeAuthIndex as cards)
  export function shortModelName(model: string): string; // 'gpt-6.3-astra' -> 'astra', 'claude-opus-5-5' -> 'opus-5-5', unknown -> model
  // usageService.ts
  monitoringAnalyticsApi.getAccountHealth(base: string, managementKey: string | undefined, signal?: AbortSignal): Promise<AccountHealthResponse>
  ```
  `QuotaPage` holds `accountHealth: Map<string, AccountHealth>` and passes `health={accountHealth.get(authIndex)}` to `QuotaCompactCardItem` (prop added in Task 5; in this task pass it through as an optional prop that the item ignores until Task 5, or add the prop type now).

- [ ] **Step 1: Write the failing tests.**
  - `accountHealth.test.ts`: `indexAccountHealth(null).size === 0`; keys are normalized auth indexes; `shortModelName('gpt-6.3-astra') === 'astra'`, `shortModelName('gpt-6-luna') === 'luna'`, `shortModelName('claude-opus-5-5') === 'opus-5-5'`, `shortModelName('custom') === 'custom'`.
  - `QuotaPage.lifecycle.test.tsx`: `loads account health once on mount and again on refresh all` (mock `monitoringAnalyticsApi.getAccountHealth`, assert call counts 1 then 2); `renders cards when account health fails` (mock rejects; cards render, no error notification is shown).

- [ ] **Step 2: Run** `cd apps/web && npx vitest run src/features/quota/accountHealth.test.ts src/features/quota/QuotaPage.lifecycle.test.tsx` → FAIL.

- [ ] **Step 3: Implement.** API method mirrors `getAccountWindowUsage` but `axios.get` on `/v0/management/monitoring/account-health?window=1h`; in demo mode return `{ window_ms: 3600000, generated_at_ms: Date.now(), accounts: [] }`. In `QuotaPage`, `reloadAccountHealth` uses `usePanelFeatureAvailability().managerServiceBase` and `useAuthStore` `managementKey`; skip when `!requestMonitoringAvailable` or not connected; guard against stale responses with a request counter like `verdictRequestRef`; on error keep the previous map. Call it from the mount effect and from `handleRefreshAll` with `void` (not awaited, so the quota refresh never waits on it).

- [ ] **Step 4: Run** the same vitest command → PASS; `npm run type-check` → ok.

- [ ] **Step 5: Commit**
  ```bash
  git add apps/web/src/features/quota/accountHealth.ts apps/web/src/features/quota/accountHealth.test.ts apps/web/src/services/api/usageService.ts apps/web/src/features/quota/QuotaPage.tsx apps/web/src/features/quota/QuotaPage.lifecycle.test.tsx
  git commit -m "feat(web): load account health on the quota page"
  ```

### Task 5: Badge and popover on the compact card

**Files:**
- Create: `apps/web/src/features/quota/components/AccountHealthBadge.tsx`
- Create: `apps/web/src/features/quota/components/AccountHealthBadge.module.scss`
- Modify: `apps/web/src/features/quota/components/QuotaCompactCardItem.tsx` (prop `health?: AccountHealth`, forwards a badge node)
- Modify: `apps/web/src/features/quota/components/QuotaCompactCard.tsx` (prop `healthBadge?: ReactNode`, rendered in `.chips` after the reserve badge; the chips row condition also renders when `healthBadge` is present)
- Modify: `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json`
- Test: `apps/web/src/features/quota/components/AccountHealthBadge.test.tsx`

**Interfaces:**
- Consumes: `AccountHealth`, `shortModelName` (Task 4).
- Produces: `export function AccountHealthBadge({ health }: { health: AccountHealth }): JSX.Element | null`.

Badge copy (en; ru/zh translated, numbers identical):
- failing: `⚠ {{rate}}% fail · {{model}} · {{failures}}/{{requests}}` (rate rounded to integer), `data-health="failing"`.
- slow: `slow · {{model}} · {{ttft}}s vs {{peer}}s` (one decimal), `data-health="slow"`.
- ok: no badge.

Popover (button `aria-expanded`, closes on outside click and Escape): a table with one row per model: model, requests, failures, failure rate, median TTFT, peer median failure rate, peer median TTFT, verdict; under it the error codes `code ×count`, with not-counted codes marked "(not counted)". Title: "Last hour vs other accounts on the same model". No action buttons.

i18n keys under `quota_management.compact.health`: `failing`, `slow`, `popover_title`, `col_model`, `col_requests`, `col_failures`, `col_failure_rate`, `col_ttft`, `col_peer_failure_rate`, `col_peer_ttft`, `col_verdict`, `not_counted`, `verdict_ok`, `verdict_slow`, `verdict_failing`.

- [ ] **Step 1: Write the failing tests** in `AccountHealthBadge.test.tsx`:
  - `renders failing badge`: health from the echegodaev case → text contains `67% fail`, `astra`, `4/6`; element has `data-health="failing"`.
  - `renders slow badge`: `median_ttft_ms 10300`, `peer_median_ttft_ms 4100` → `10.3s vs 4.1s`.
  - `renders nothing for ok`.
  - `opens popover with per-model table and codes`: click → row for `gpt-6.3-astra` and `server_is_overloaded ×4`; a not-counted code shows the not-counted label.
  - `renders no badge without health`: `QuotaCompactCardItem` without `health` renders no `[data-health]` and, for a card without chips/reserve, no chips row.

- [ ] **Step 2: Run** `cd apps/web && npx vitest run src/features/quota/components/AccountHealthBadge.test.tsx` → FAIL.

- [ ] **Step 3: Implement** the badge, popover, styles (reuse the chip/reserve badge tokens from `QuotaCompactCard.module.scss`; failing uses the existing warning color, slow uses the muted chip style), card wiring, and locale strings.

- [ ] **Step 4: Run** the test → PASS. Then `npm run type-check && npm run lint && npm test` → all pass.

- [ ] **Step 5: Commit**
  ```bash
  git add apps/web/src/features/quota/components apps/web/src/i18n/locales
  git commit -m "feat(web): account health badge on quota cards"
  ```

### Task 6: Full checks, package, deploy, live verification

**Files:** none (release and install).

- [ ] **Step 1: Run the full suite** from repo root: `npm run type-check && npm run lint && npm test && npm run build && (cd apps/manager-server && go test -race ./...)` → all pass.

- [ ] **Step 2: Package** `VERSION=v1.14.6-personal.4 bash bin/release/package-native.sh` → archive in `dist/native` for darwin-arm64.

- [ ] **Step 3: Install** following `docs/personal-quota.md` "Existing installations" and the layout of `~/Library/Application Support/CPA-Manager-Plus/releases/v1.14.6-personal.3` and `~/Library/LaunchAgents/local.cpa-manager-plus.plist`: unpack to `releases/v1.14.6-personal.4`, keep `personal.3` for rollback, point `bin/cpa-manager-plus` at the new executable the same way `personal.3` is installed, restart with `launchctl kickstart -k gui/$(id -u)/local.cpa-manager-plus`. This feature adds no migration, so the database is not copied (13 GB); `data.key` and the admin key stay in place.

- [ ] **Step 4: Verify live.** `curl -s -H "Authorization: Bearer $(cat ~/Library/Application\ Support/CPA-Manager-Plus/admin-key.txt)" "http://127.0.0.1:<manager port>/v0/management/monitoring/account-health?window=1h"` → 200 JSON; if `codex-030e8e64` still fails in the last hour, its `verdict` is `failing` on `gpt-6.3-astra`, the other Codex accounts are `ok`. Open the Quota page: the echegodaev card shows the `⚠ … fail · astra` badge, the popover opens. Record the response time of the endpoint (expect well under 1 s).

- [ ] **Step 5: Push** `git push` (main).
