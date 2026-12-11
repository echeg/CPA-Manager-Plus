# Report: 2026 12 10 telegram subscription alerts
plan: /Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/docs/plans/20261210-telegram-subscription-alerts.md | branch: telegram-subscription-alerts | base: main | mode: full | executor: claude | task model: claude:opus:high | review model: claude:opus:xhigh | started: 2026-12-10T22:16:57Z | finished: 2026-12-11T04:55:24Z

## Summary
- task iterations: 17
- failed retries: 0
- external reviewers: 1
- post-review iterations: 3
| phase | duration_ms |
|---|---:|
| evaluation | 7780887 |
| external review | 5767063 |
| internal review | 5988734 |
| other | 0 |
| tasks | 4370906 |

## Change scope
- commits: 22
- files: 87
- additions: 18841
- deletions: 114
| status | path |
|---|---|
| M | README.md |
| M | README_CN.md |
| M | apps/docs/.vitepress/config.ts |
| M | apps/docs/en/manual/system.md |
| A | apps/docs/en/operations/alerts.md |
| M | apps/docs/en/operations/backup.md |
| M | apps/docs/en/operations/manager-server.md |
| M | apps/docs/en/reference/capability-matrix.md |
| M | apps/docs/en/reference/faq.md |
| M | apps/docs/manual/system.md |
| A | apps/docs/operations/alerts.md |
| M | apps/docs/operations/backup.md |
| M | apps/docs/operations/manager-server.md |
| M | apps/docs/reference/capability-matrix.md |
| M | apps/docs/reference/faq.md |
| M | apps/manager-server/cmd/cpa-manager-plus/main.go |
| M | apps/manager-server/cmd/cpa-manager-plus/main_test.go |
| M | apps/manager-server/internal/app/context.go |
| A | apps/manager-server/internal/app/context_alerting_test.go |
| M | apps/manager-server/internal/collector/collector.go |
| M | apps/manager-server/internal/collector/collector_test.go |
| M | apps/manager-server/internal/config/config.go |
| M | apps/manager-server/internal/config/config_test.go |
| A | apps/manager-server/internal/http/controller/alerts/handler.go |
| M | apps/manager-server/internal/http/router/router.go |
| A | apps/manager-server/internal/httpapi/alerts_test.go |
| A | apps/manager-server/internal/model/alerts.go |
| A | apps/manager-server/internal/repository/setting/alerts.go |
| A | apps/manager-server/internal/repository/setting/alerts_test.go |
| M | apps/manager-server/internal/repository/setting/repository.go |
| A | apps/manager-server/internal/service/alerting/cpa.go |
| A | apps/manager-server/internal/service/alerting/cpa_test.go |
| A | apps/manager-server/internal/service/alerting/detect_capacity.go |
| A | apps/manager-server/internal/service/alerting/detect_capacity_test.go |
| A | apps/manager-server/internal/service/alerting/detect_cpa.go |
| A | apps/manager-server/internal/service/alerting/detect_cpa_test.go |
| A | apps/manager-server/internal/service/alerting/detect_down.go |
| A | apps/manager-server/internal/service/alerting/detect_down_test.go |
| A | apps/manager-server/internal/service/alerting/detect_fallback.go |
| A | apps/manager-server/internal/service/alerting/detect_fallback_test.go |
| A | apps/manager-server/internal/service/alerting/engine.go |
| A | apps/manager-server/internal/service/alerting/engine_test.go |
| A | apps/manager-server/internal/service/alerting/forecast.go |
| A | apps/manager-server/internal/service/alerting/forecast_test.go |
| A | apps/manager-server/internal/service/alerting/loop.go |
| A | apps/manager-server/internal/service/alerting/loop_test.go |
| A | apps/manager-server/internal/service/alerting/messages.go |
| A | apps/manager-server/internal/service/alerting/messages_test.go |
| A | apps/manager-server/internal/service/alerting/notifier.go |
| A | apps/manager-server/internal/service/alerting/planweight.go |
| A | apps/manager-server/internal/service/alerting/planweight_test.go |
| A | apps/manager-server/internal/service/alerting/preread.go |
| A | apps/manager-server/internal/service/alerting/preread_test.go |
| A | apps/manager-server/internal/service/alerting/secrets_test.go |
| A | apps/manager-server/internal/service/alerting/service.go |
| A | apps/manager-server/internal/service/alerting/service_test.go |
| A | apps/manager-server/internal/service/alerting/settings.go |
| A | apps/manager-server/internal/service/alerting/settings_test.go |
| A | apps/manager-server/internal/service/alerting/telegram.go |
| A | apps/manager-server/internal/service/alerting/telegram_test.go |
| A | apps/manager-server/internal/service/alerting/testdata/credentials.json |
| A | apps/manager-server/internal/service/alerting/testdata/routing_profiles.json |
| A | apps/manager-server/internal/service/alerting/wiring_test.go |
| M | apps/manager-server/internal/service/collector/service.go |
| A | apps/manager-server/internal/testutil/secrets.go |
| A | apps/manager-server/internal/testutil/secrets_test.go |
| M | apps/manager-server/internal/usage/event.go |
| M | apps/manager-server/internal/worker/automation_runtime.go |
| M | apps/manager-server/internal/worker/automation_runtime_test.go |
| M | apps/manager-server/internal/worker/collector_worker.go |
| A | apps/web/src/features/system/AlertsPage.module.scss |
| A | apps/web/src/features/system/AlertsPage.test.tsx |
| A | apps/web/src/features/system/AlertsPage.tsx |
| M | apps/web/src/features/system/SystemPage.tsx |
| A | apps/web/src/features/system/alertsApi.test.ts |
| A | apps/web/src/features/system/alertsApi.ts |
| A | apps/web/src/features/system/alertsLocales.test.ts |
| M | apps/web/src/features/usage-analytics/useUsageAnalytics.test.tsx |
| M | apps/web/src/features/usage-analytics/useUsageAnalytics.ts |
| M | apps/web/src/i18n/locales/en.json |
| M | apps/web/src/i18n/locales/ru.json |
| M | apps/web/src/i18n/locales/zh-CN.json |
| M | apps/web/src/i18n/locales/zh-TW.json |
| A | apps/web/src/pages/AlertsPage.tsx |
| M | apps/web/src/router/MainRoutes.tsx |
| M | docs/personal-quota.md |
| M | docs/plans/20261210-telegram-subscription-alerts.md |

## Evidence
_assessment unavailable_

## Risk
_assessment unavailable_

## Merge danger
_assessment unavailable_

## Migrations and operational steps
_assessment unavailable_

## Plan deviation
_assessment unavailable_
### Added
- ➕ Review: key profiles are hashed with `usage.HashAPIKey` (exported from `usage.hashString`, the collector's own `APIKeyHash`), not `NormalizeOpaqueHashForPersistence`. The latter keeps a 64-char hex key as is, so a client key made with `openssl rand -hex 32` never matched its events and stayed raw in memory. A test feeds the event hash through `usage.NormalizeRaw`.
- ➕ Review 3: a credentials answer without a `files` list fails the poll, because read as an empty pool it would resolve every down and capacity alert. Review 6: so does a list with an entry that is not an object (`{"files":[null]}`); skipped, the entry would read as a credential that is gone. `{"files":[]}` is still an empty pool. A Codex window shorter than a day is never the weekly one, so the 5-hour window cannot stand in for missing weekly headers. Routing's `supported: false` (Home or a scheduler plugin routes; CPA fork `provider_fallback.go:17-19`) is kept as `RoutingState.Unsupported`. A routing answer without `shared.providers` (CPA always sends them, `routing_profiles.go`) fails the routing poll, so `null` or `{}` keeps the last good profiles.
- ➕ Review 3: a 2xx answer counts as delivered only when it decodes with `ok: true`; anything else is `TelegramErrorInvalidResponse` and is not retried within the send. A 429 that Send cannot wait out reports `TelegramError.RetryAfter`.
- ➕ Implemented as `Conditions(now, settings)` plus a separate `Prune(credentials)` that drops removed/disabled credentials; the service calls `Prune` only after a successful poll, so removal-based resolution is skipped while polls fail (Task 7). `Reset()` clears state on a CPA base URL change (Task 10). The state is stored under `State.Detectors["down"]`.
- ➕ Review 11: a subscription CPA takes out of rotation after an auth failure is down from the poll as well. CPA routes nothing to it, so the 3-failure rule would fire late or never. The cases are `requires_sign_in` with `unavailable`, a 401/402/403 cooldown (`status_message` `unauthorized`, `invalid_grant` or `payment_required`, not `quota_blocked`), and a ToS suspension that CPA disables itself (`tos_violation`). See CPA fork `conductor_cooldown.go` `applyAuthFailureState` and `conductor_refresh.go`. `Prune(now, credentials)` records the time of the first poll that showed the failure, and only a poll clears it. The alert fires after `down after` from that time, ends with "CPA status: …", and a ToS-disabled credential is not pruned as removed.
- ➕ above the threshold, emit `capacity:<provider>` with `SeverityNone` and the current N/M so the engine resolve message reads "2 of 7 available" (Task 3 engine: a `SeverityNone` condition resolves a firing key and lends it its data)
- ➕ `detect_cpa.go` is a `CPAReachability` tracker (`RecordPoll(now, err)`, `Failing()`, `LastSuccess()`, `LastError()`, `Conditions(now)`); it times the outage from the first failed poll when none succeeded since the start, and keeps only `CPAError` text (anything else becomes "CPA poll failed"). Skipping the poll-based kinds while `Failing()` is wired in the service (Task 10).
- ➕ Review 3: `CPAReachability.Pause()` is called while alerts are off or no connection is configured; the first failed poll after it times the outage from itself, so paused time does not count.
- ➕ Implemented as `ForecastSamples` (the buffer, keyed by auth_index), the pure `Forecast(now, credentials, samples, weights WeightFunc, horizon)`, `ForecastConditions(results) (conditions, ok)` and a `Forecaster` that keeps the latest results for status (`Latest()`) and clears on a base URL change (`Reset()`). Details:
- ➕ Review 2: a blocked credential's 6 h slope stays in the pool burn, so demand does not drop the moment a credential is blocked. `quota_blocked` also covers short-window and per-model 429 cooldowns (CPA fork `sdk/cliproxy/auth/types.go` `hasActiveQuotaBlock`), so a block that ends before the weekly reset gives back only `w·(100 - weekly used)` at `next_retry_after` and the rest at the weekly reset. A firing forecast resolves only once the ETA is past the horizon by `max(horizon/10, 1 h)` (`ForecastResult.HoldETAAtMS`, `Engine.IsFiring`), so it does not flap while the ETA crosses the horizon.
- ➕ Review: the forecast stays gated for the whole kind, as decided above. A non-blocked credential with no quota data yet keeps its provider at `insufficient_data` until it serves a request, and while any provider is insufficient neither provider's forecast fires or resolves; the docs state this limit. Per-provider gating would also need per-provider silent adoption, so it was left out.
- ➕ Review 12: a credential CPA took out of rotation for an auth failure (`CredentialState.AuthFailure`, the Review 11 cases) adds no remaining capacity within the horizon and needs no coverage; its recent slope stays in the pool burn, as for a block. Counted as a plain credential, a revoked one kept its last weekly used, and after its weekly reset passed it counted as a full idle subscription, so the forecast could report "not within horizon" while the pool CPA can route to runs out. This matches the capacity and down detectors, which already treat it as out of rotation. The next poll that shows it back in rotation restores its capacity.
- ➕ Implemented as `FallbackDetector` with `SetRouting(RoutingState)` (called after each successful routing poll; routing is never persisted), `Observe(now, settings, events) (opened bool)` for the Task 11 wake, `Conditions(now, settings)` and `Reset()`; state lives under `State.Detectors["fallback"]`. Details:
- ➕ Review 3: an episode keeps `OpenedAtMS` and reports it as `Condition.Episode`. The engine resolves a firing key whose episode changed before it fires the new one, so an episode that closes and is replaced between two evaluations keeps its end message and count. The replaced episode is kept as `Replaced` and reported as `Condition.Replaced`, so requests that joined it after the last evaluation still count in that end message. While routing is `Unsupported`, no event is a fallback.
- ➕ Implemented in `alerting/service.go` (`New(store, resolver, telegramBaseURL)`; tests use `newService` + `restore` to inject the notifier and clock). Details:
- ➕ Review 3:
- ➕ Review 4:
- ➕ Review 5:
- ➕ Review 6:
- ➕ Review 7:
- ➕ Review 8:
- ➕ Review 9:
- ➕ Review 10:
- ➕ Implemented in `alerting/loop.go`. Details:
- ➕ Implemented. Details:
- ➕ Implemented. Details:
- ➕ Implemented. Details:
- ➕ Implemented. Details:
- ➕ Review 3: kind toggles are edited per kind (`kindEdits`), so after a 409 a toggle that another operator saved meanwhile is shown and kept by the next save.
- ➕ Implemented. Details:
### Blocked
- ⚠️ `npm run lint` failed on a pre-existing `react-hooks/set-state-in-effect` error in `usage-analytics/useUsageAnalytics.ts` (routing keys reset inside the effect). Fixed by keeping the loaded keys tagged with the connection and refresh they answer and deriving `null` otherwise. Review 3: `main` fixed the same lint error with a request object compared by identity, which also refuses an earlier visit's answer after switching back to a server; the hook and its test now match `main` exactly.
### Skipped
- none

## Backlog
- none

## External review
### codex:gpt-6.2-astra:xhigh
- label: codex
- iterations: 10
- duration_ms: 13547899
- ended by: max_iterations
- had findings: true
#### Iteration 1
- truncated: true
Reviewer output:
```
### Delivery and persistence

- **[P1] A temporary startup read failure can erase the delivery queue.** If `LoadAlertState` fails because SQLite is busy, the service starts with an empty engine. Its next successful write replaces the existing pending messages, firing conditions, and history. Retry the read before allowing writes to that state. [service.go:215](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:215)
- **[P1] Telegram delivery proceeds after the pending-state write fails.** `tick` records `saveErr` and calls `deliver` unconditionally. A crash can then leave Telegram with an opening alert that the restored engine cannot match to a recovery. Return before delivery when the first write fails. [service.go:358](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:358)
- **[P2] A crash can replay an entire batch of accepted messages.** `MarkSent` removes each entry in memory, but the service saves those acknowledgements only after the delivery loop returns. If a later send stalls and the process exits, every earlier success in that batch is retried. Persist each acknowledgement before starting the next send. [service.go:498](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:498)
- **[P2] An invalid Telegram response is recorded as successful delivery.** An empty, truncated, or HTML `200` response reaches `return nil`, removes the alert from the queue, and makes **Send test** report success. Require a decoded Bot API response with `ok: true`. [telegram.go:251](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/telegram.go:251)
- **[P2] Long Telegram rate limits are discarded between rounds.** When `retry_after` exceeds the remaining send deadline, the notifier returns without retaining the retry time. A five-minute limit can therefore be retried on the next one-minute tick, or sooner on an event wake. [telegram.go:208](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/telegram.go:208)

### Settings and connection changes

- **[P2] Disabling a kind or switching CPA leaves obsolete messages queued.** The kind toggle clears firing keys, and the CPA switch clears detector caches. Neither discards the corresponding pending deliveries. When Telegram recovers, it can send a muted alert or report the old CPA’s outage as current. [service.go:458](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:458) · [service.go:389](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:389)
- **[P2] A saved disable or chat change does not stop a batch already draining.** The loop uses one settings snapshot and notifier for every queued message. After an operator changes the destina
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the external review findings with technical rigor.I'm reading the code at each finding's location and checking it against the plan. Next I'll compare this branch's useUsageAnalytics change with what main now has.Next I'm checking the CPA fork's routing profiles handler for the `supported` flag, the web Codex window logic, and the test stubs that the stricter Telegram check could break.I've checked every finding against the code, the plan, and the CPA fork. All 15 are valid, so I'm fixing them now, starting with the Go service tests and helpers I'll need to extend.Starting the engine changes: dropping queued messages for one kind, plus an episode identity so a new fallback episode resolves the old one before firing again.Cleaning up the `loadStateLocked` body I just wrote: a stray placeholder block and a `break` that no longer sits inside a switch.Now the tick, settings save, delivery and status edits.Now the reachability pause, the Telegram response check and retry_after, CPA snapshot validation, the Codex window floor, and the routing `supported` flag.A zero-value `RoutingState` would read as unsupported and break every direct construction, so I'm flipping the field to `Unsupported`. Then I'll fix the engine test call.That existing test case expected the 5-hour window to become the weekly one, which is the bug Codex reported. I'm updating it and adding a case that pins the new rule.Now the service tests. Checking `SettingsInput` first so the new tests can call `SaveSettings`.The tests pass. The second half of the load-failure test is clumsy (it toggles `stateLoaded` by hand), so I'm rewriting it to retry on the same service.Now the unit tests for the engine, Telegram, the CPA parser and the detectors. Reading the existing helpers first.My insertion point in the Telegram test file was off and left an empty duplicate function. Fixing that.Now the CPA parser tests: missing `files` list, an empty pool, and `supported: false`.All alerting tests pass under `-race`. Before moving on, a quick check that the new tests fail when each fix is backed out.Every new test fails when its fix is backed out, and the files are restored. Running the full manager-server suite in the background while I move to the web side.The page stores a toggle change as an edit of the whole `kinds` object. I'll track edits per switch, and first check every place that reads `model.edits`.The full manager-server suite and `go vet` pass. `gofmt -l` lists 9 files outside the alerting package, so I'm checking whether this branch touched them or they were already unformatted.These 9 files were already unformatted on main. Before deciding whether they count as pre-existing lint errors, I'm checking whether any CI or lint step enforces gofmt.Now a page test for the conflict case. Reading the existing conflict test and its fixtures.The usage-analytics files now match main exactly, so the merge will have no conflict there. Next I'm checking the docs for statements these fixes have made inaccurate.Updating the docs to match: en and zh alerts pages plus `docs/personal-quota.md`. Reading the zh lines first.Now the plan notes, following the earlier review rounds' `➕ Review` pattern.The Go side is don
[truncated]
```
#### Iteration 2
- truncated: true
Reviewer output:
```
- **[P2] Retrying a startup read can discard a recovery event.** If the saved state contains a firing `down` alert and the collector observes a success before the retry succeeds, restoration replaces the detector that recorded the success. The collector forwards each inserted event only once, so the alert can remain firing indefinitely on an idle credential. [service.go:303](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:303)

- **[P2] The state-read retry can block the usage collector.** `ensureStateLoaded` holds `detectorMu` across the SQLite read. A slow retry therefore stalls `HandleUsageEvents` on the synchronous collector goroutine. Read and decode the snapshot outside the detector lock, then reconcile events received during recovery. [service.go:261](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:261)

- **[P2] An in-flight poll can queue an alert under obsolete settings.** If an operator lowers the capacity threshold from 1 to 0 while CPA is answering, a result showing one available subscription still queues a warning under the old threshold. The generation check stops that round’s send, but the settings wake can drain the queued warning before another capacity evaluation. [service.go:430](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:430) · [service.go:581](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:581)

- **[P2] A quick off/on of one alert kind still delivers its old queue.** Disabling a kind drops pending messages only when an evaluation sees the switch off. Two saves during a slow poll or send can coalesce into one wake that sees the kind enabled, leaving its old messages eligible for delivery. [service.go:331](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:331) · [service.go:536](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:536)

- **[P2] A restart can undo global off/on queue suppression.** Saving alerts off records the change only in `enabledLastTick`. If alerts are re-enabled and the process restarts before the next enabled evaluation, startup initializes that flag to `true` from the saved settings and delivers the pre-disable queue. [service.go:333](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:333) · [service.go:250](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:250)

- **[P2] A replacement fallback episode can still lose the previous episode’s final count.** The recovery uses the engine’s last evaluated `current.Data`. Requests that joined the old episode after that evaluation update
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings with technical rigor.Reviewing the eight Codex findings against the code now; reading engine.go and the detectors next.Starting with the engine: persisted adoption marks and the replaced-episode end data.Now the Apply resolve data and the adoption methods.Now the fallback detector: keep the replaced episode and add the merge used after a late state read.Down detector merge next.Routing parse (finding 7):Now service.go: struct fields and lock doc.Now the state read: read outside the locks, then merge the live detectors in.Now SaveSettings: apply switches turned off at once, persisted, and wake a polling round.Now the tick: enable path and the stale-settings guard before evaluation.Updating the Tick doc, then building.Only the expected reason text changed in that test. Updating it and adding tests for each fix.Now the test hooks in the stubs, then the new tests.All tests pass. Checking that the new tests actually fail without each fix (temporary mutations, reverted after).Every new test fails under its mutation, and the files are restored. Running the same check for the lock-free read, then adding unit tests for the two merge functions.Race tests pass. gofmt lists some files outside the alerting package, so I'm checking whether those predate this branch and whether the project enforces gofmt.The project's checks are web lint and `go test ./...`; gofmt isn't enforced, and the gofmt drift also exists on main. Running the full manager-server suite while I update the docs.The filtered output was empty, which means no FAIL lines. To be certain I'm re-running with an explicit pass/fail count.Full Go suite passes: exit 0, 67 packages ok. Last step is recording the changes in the plan notes.I fixed seven of the eight findings and the eighth in part; nothing is committed, as the loop requires. I dismissed one half of finding 8, explained below. The full Go suite passes (go test ./... exits 0, 67 packages ok), and the alerting package passes go test -race. Each new regression test fails when its fix is temporarily removed and passes with it.

- Finding 1 (a recovery event lost when the startup state read is retried): valid, fixed. The events seen before the read succeeds are now merged into the restored detectors (new DownDetector.Absorb and FallbackDetector.Absorb) instead of being thrown away. For down: a success at or after the newest saved event restarts the failure count, and later failures add to it. For fallback: requests that arrive within the quiet window continue the saved episode; anything later replaces it and keeps the old episode's final data. Tests: TestServiceStateRetryKeepsEventsObservedMeanwhile, TestDownDetectorAbsorb, TestFallbackDetectorAbsorbJoinsOrReplaces.

- Finding 2 (the retried read blocks the collector): valid, fixed. ensureStateLoaded now reads the state with neither stateMu nor detectorMu held; tickMu still makes it the only reader. It takes the locks only to decode and install the result. Test: TestServiceStateRetryReadsWithoutLocks, where the read hangs while event intake and Status still return.

- Finding 3 (a poll in flight queues an alert under the old settings): valid, fixed. Under stateMu, the round now check
[truncated]
```
#### Iteration 3
- truncated: true
Reviewer output:
```
- **[P2] A delayed state read can produce a false critical down alert.** `DownDetector.Absorb` adds failures without checking their timestamps against the saved credential’s newest event. If the saved state records a success at 10:00 and the collector then delivers three failures timestamped 09:59, restoration counts all three. Normal event intake would discard them. [detect_down.go:140](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_down.go:140)

- **[P2] A successful settings response can leave the old queue on disk.** `SaveSettings` discards the state-write error. If the startup state read is still pending, suppression exists only in memory. In either case, an off/on sequence followed by a restart before a successful state write can deliver alerts the operator already disabled. [service.go:383](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:383) · [service.go:395](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:395)

- **[P2] Disabling alerts during a send can record a delivered message as failed.** Suppression removes the in-flight entry and marks it dropped. If Telegram then acknowledges the message, `MarkSent` ignores its now-unknown ID. The chat receives the alert while Recent alerts permanently shows a failed delivery. [service.go:406](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:406) · [engine.go:405](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/engine.go:405)

- **[P2] Fallback events can still use the old quiet window after a settings save returns.** The collector gets the new setting only when the next tick copies it. If an operator shortens the window from 15 minutes to 2, a request arriving after 3 quiet minutes can still join the old episode. The next evaluation then misses both the recovery and the new opening. [service.go:456](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:456) · [service.go:756](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:756)

- **[P2] Two fallback episode replacements can still lose the firing episode’s final count.** If episode A gains requests after evaluation and episodes B and C both open while delivery is busy, C retains only B. When the engine resolves A, it falls back to A’s last evaluated count and omits the later requests. The fix covers a single replacement. [detect_fallback.go:151](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_fallback.go:151) · [engine.go:568](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/intern
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the external review findings with technical rigor.Reviewing the six findings against the code now; findings 1, 4 and 5 look real so far, checking 2, 3 and 6 next.Verdicts so far: findings 1, 3, 4, 5 and the test-send half of 6 are real and I'll fix them; finding 2 and the restart half of 6 need a closer look. Reading the test harness next.Starting the edits: down-detector absorb first, then fallback chain, engine, service.Now the fallback detector: keep the episode the last evaluation saw as `Replaced` across several replacements, and report it once.Now the engine: MarkSent records a delivery for an entry dropped mid-send, and the state carries the settings revision.Now the service: settings-revision check on state install, immediate detector settings on save, and the test-send hold scope.Existing tests pass. Now adding regression tests for each fix; checking the settings input shape first.Adding the detector and engine tests.Detector and engine tests pass. Now the service-level tests.All pass. Checking that each new test actually fails without its fix, by temporarily reverting each fix in turn.Every new test fails without its fix and passes with it. Running the full package under the race detector plus vet and lint.Lint clean and the full server suite passes. Checking whether the operator docs or plan describe any behavior I changed.Docs and plan are updated. Prettier isn't part of the repo's checks for these docs, and the files already failed it at HEAD, so I left formatting alone. Doing a final read of the service changes.One comment reads backwards (the copy happens only when no save intervened). Fixing it.I fixed five of the six findings and part of the sixth, and added a regression test for each. I'm leaving the changes uncommitted for the next review pass.

Verification: each new test fails when its fix is temporarily reverted and passes with it. The alerting package passes under the race detector, the full manager-server Go suite passes, and golangci-lint reports 0 issues.

Fixed (in scope, this branch's own code):

- Finding 1 (P2), delayed state read can cause a false down alert. Valid. Absorb added the early failures to the count, while normal event intake ignores any event older than the credential's newest one. Each credential now keeps the times of up to 32 failures since its last success, in memory only. Absorb counts only the failures at or after the saved newest event, matching intake. Tests: the reviewer's case (success at 10:00, three failures at 09:59 give no alert) and a run that straddles the saved event (only the newer failures count). detect_down.go.

- Finding 2 (P2), the old queue can survive on disk after an off/on save. Valid in both forms: a failed state write, and a save made before the startup state read succeeded. Returning an error after the settings are already saved would be misleading, so the saved state now records the settings revision it reflects (State.SettingsRevision), and every save updates it.
  - On start, a saved state older than the stored settings means a save never reached it. That save may have turned something off and on, so the queue is dropped with the reason "superseded: a settings change was not save
[truncated]
```
#### Iteration 4
- truncated: true
Reviewer output:
```
- **[P2] A delayed state read can split one fallback episode and send a false recovery followed by a new opening.** Suppose the saved episode last saw traffic at 10:00. Before restoration, the collector receives a 09:50 event at 10:01, then a live event at 10:06. The temporary detector sees a 16-minute gap and splits them. `Absorb` joins the first event to the saved episode but keeps the split, even though only six minutes elapsed since the saved event, within the 15-minute quiet window. [detect_fallback.go:207](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_fallback.go:207)

- **[P2] The 32-timestamp cap can delay a critical down alert.** After a saved success at 10:00, consider a pre-read batch with one stale failure at 09:59, one valid failure at 10:01, and 32 more at 10:09. `failuresSince` returns 10:09 as the first valid failure because 10:01 fell out of the buffer. At 10:10 the credential has met the five-minute down threshold, but the restored detector suppresses the alert. [detect_down.go:55](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_down.go:55)

- **[P2] A settings save can make shutdown exceed its deadline.** `SaveSettings` holds `stateMu` during the database write using the HTTP request’s context. `StopAndWait` needs that mutex for its final write, and canceling the evaluation round cannot interrupt the HTTP request. A stalled save therefore blocks shutdown past its deadline. [service.go:430](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:430) · [loop.go:160](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:160)

- **[P3] A failed test send can still erase another chat’s `retry_after`.** If the new chat receives a 429 while a test to the old chat is in flight, a later 429 from that test overwrites the single stored hold. The next tick can then retry the new chat before its deadline. The recipient check on a successful test fixes only the success path. [service.go:758](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:758)

- **[P3] An active delivery round ignores a newly imposed `retry_after`.** `deliver` checks the hold once before iterating the queue. If a concurrent test to the same chat receives a long `retry_after` while the first queued send is in flight, the round can start the second send after the hold takes effect. [service.go:700](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:700)

The fixes address the original stale-failure example, off/on queue suppression, in-flight delivery history, immediate quiet-window changes, and the final count of the previously evaluated episode. The restart dismissal is consistent with Task 10’s explicit decision to obtain a fresh `retry_after` after restart. I review
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Now the down detector and loop.go.Still evaluating the five Codex findings: I've read the fallback/down detectors and service, and I'm checking shutdown wiring before deciding on fixes.Now remove the fallback Absorb/join and factor out the routing-independent candidate check.Now the down detector: drop Absorb and the failure-time bookkeeping it needed.The Absorb merge was itself added earlier in this review loop (HEAD's detect_down.go has none), so removing it returns that file exactly to HEAD. Now the service wiring.Now finding 3: make SaveSettings' state write give way to StopAndWait.Now findings 4 and 5: holds keyed per bot and chat, and the delivery round re-checks the hold after each send.Now update the hold test (covering finding 4) and add tests for findings 5 and 3.Remove the Absorb unit tests (the method is gone) and check what else this loop changed in those test files.Now service-level regression tests for Codex's two restart scenarios (findings 1 and 2), plus a unit test for the buffer bound.Targeted tests pass. Now a regression test for finding 3 (stalled settings-save write vs. StopAndWait).Checking that the new shutdown test really catches the bug by temporarily reverting that one fix:The test fails without the fix and passes with it. Now doc/comment touch-ups and the plan notes.Alerting tests pass under -race. gofmt flags some files outside alerting; checking whether CI enforces gofmt or golangci-lint before deciding.Full Go suite passes (67 packages, exit 0), and golangci-lint reports 0 issues on the alerting package. One last look at the new buffer file:Both new files are untracked, so a plain git diff would hide them from the next Codex pass. I'll mark them intent-to-add so they appear in the unstaged diff without staging their content.All five findings were real, and I fixed all five. The full Go suite passes (67 packages), the alerting package passes with -race, and golangci-lint reports 0 issues there. Nothing is committed and I didn't output the done signal, so Codex will run again.

1. Fallback episode split after a delayed state read (P2). This was real, and it came from how I merged events seen before the read. Those events went into a temporary detector that didn't have the saved episode, so it decided "the quiet window has passed" against the wrong last-seen time. The merge kept that split, which sent a false "fallback ended" followed by a new "fallback started". You can't fix this by merging the summaries better: the right outcome depends on the order of individual events, and the summaries throw that away.
   - Fix: I removed both merge methods (FallbackDetector.Absorb and DownDetector.Absorb) and the 32-entry list of failure times. Events that arrive before the state is read are now buffered (new preread.go) and replayed into the restored detectors in arrival order, each with the time it arrived. The result is exactly what the detectors would have done if the state had been loaded first.
   - The buffer keeps only events these two detectors use, stores just the fields they read, and holds at most 10,000. Past that it drops the oldest quarter and logs once. That only happens after a long unreada
[truncated]
```
#### Iteration 5
- truncated: true
Reviewer output:
```
- **[P2] Replay can split a fallback episode when the quiet window changes.** Suppose a saved episode last saw traffic at 10:00. A 10:03 request arrives under the 15-minute window, then the operator saves a 2-minute window before the state read succeeds at 10:04. Replay applies 2 minutes to the 10:03 request and sends a false recovery and opening. If the startup settings read also failed, replay can instead use the 15-minute default before the tick installs the recovered settings. Replay needs the quiet window that applied when each request arrived. [preread.go:108](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/preread.go:108) · [service.go:526](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:526)

- **[P2] Increasing the quiet window can announce an already-resolved fallback again.** If the last request was at 10:00 and the episode resolved at 10:02, increasing the window to 15 minutes at 10:03 makes `Conditions` report the same episode as firing. The chat receives another opening without a new request, then another recovery at 10:15. The detector needs to remember when it has reported an episode closed. [detect_fallback.go:187](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_fallback.go:187)

- **[P3] API-key traffic that replay always ignores can evict a real recovery.** The buffer admits ordinary Claude and Codex API-key events, but replay runs before the first routing poll, so neither detector uses those events. A buffered OAuth success followed by 10,000 such requests evicts the success and leaves a restored subscription-down alert firing. Filtering these requests at intake preserves the recovery within the existing buffer limit. [preread.go:69](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/preread.go:69) · [detect_fallback.go:237](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/detect_fallback.go:237)

- **[P3] Canceling a test send can discard an active Telegram rate limit.** If Telegram asks for a 40-second wait and the operator closes the request after 5 seconds, `contextFailure` preserves the HTTP 429 status but drops `RetryAfter`. `SendTest` consequently records no hold, and a queued alert can retry during the remaining 35 seconds. [telegram.go:220](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/telegram.go:220) · [telegram.go:293](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/telegram.go:293)

- **[P3] A hold installed between queued messages can still be missed.** If a test receives a 429 while the delivery round is saving the previous acknowledgment, it waits on `stateMu`. The round checks the hold before releasing that mutex. The test can then install the ho
[truncated]
```
Evaluator response:
```
Relevant skill: superpowers:receiving-code-review (evaluating external review findings with technical rigor).All five findings check out against the code, so I'm fixing them now, starting with the fallback detector (finding 2) and the pre-read replay (findings 1 and 3).Now preread.go: record the quiet window in force at intake (0 when the settings were unknown), and keep only events replay can actually use.Now service.go: track whether the detector settings are known, pass the right window into replay, and move the retry_after holds under their own mutex (finding 5).Now telegram.go (finding 4): a 429 wait cut short by the context keeps what's left of it, and a wait that was fully slept out is not carried forward.Production code builds. Now the tests: updating the call sites that changed signature, and adding a regression test per finding.All alerting tests pass under the race detector. Next I'm checking that each new test actually catches its bug, by temporarily reverting each fix one at a time and confirming the test fails.Every regression test fails without its fix. Now the full server suite and the linters.Tests and golangci-lint on the alerting package are clean. gofmt flagged a few files outside alerting, so I'm checking whether those are real or pre-existing.Lint and type-check pass. Last step: recording the behavior changes in the plan's review notes, as earlier review rounds did.Plan notes updated. One last check: running the alerting package repeatedly under the race detector, since one of the new tests is a concurrency test.I fixed all five Codex findings. The full server test suite passes under the race detector, and each new regression test fails when its fix is reverted. Nothing is committed, and I'm not sending the done signal, because there were fixes.

- Finding 1 (P2, replay used the wrong quiet window): Valid. Replay always used the newest settings. A request that joined an episode under the 15-minute window could then be replayed under a 2-minute window saved later. That sent a false recovery and a new opening.
  - Fix: each buffered event now records the quiet window in force when it arrived, and replay uses that window.
  - If no settings were known when the event arrived (the settings read at start had also failed), replay uses the window from the settings the state was read with, not the 15-minute default. A new flag, detectorSettingsKnown, is set at start, on save and on each tick.
  - Files: preread.go, service.go, plus a new internal observe(now, quiet, events) in detect_fallback.go.
  - Tests: TestPreReadBufferReplaysWithTheQuietWindowInForce covers both cases. TestServiceStateRetryReplaysWithTheQuietWindowOfItsTime replays Codex's exact timeline.

- Finding 2 (P2, a resolved fallback could be announced again): Valid. The engine doesn't remember episodes it has already resolved. After a resolve, a longer quiet window made Conditions report the same episode as firing again, and a new request would join the resolved episode.
  - Fix: once Conditions reports an episode ended, it is marked Closed (saved with the state). A closed episode always reports as ended, and a later request opens a new episode instead of joining it.
  - It also no longer records the closed episode as Replaced
[truncated]
```
#### Iteration 6
- truncated: true
Reviewer output:
```
- **[P2] A recovered settings read can still replay a fallback request under the wrong quiet window.** If the startup settings read fails, a later tick can read the 15-minute window successfully, then return on a state-read error before updating `detectorSettingsKnown`. A request three minutes into a firing episode is buffered with an unknown window. If the operator then saves a two-minute window, replay splits the episode and sends a false recovery and opening. Publish the successfully read settings before retrying the state read, with the existing generation check. [service.go:536](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:536) · [preread.go:124](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/preread.go:124)

- **[P2] A CPA connection change can erase buffered failures from the new CPA.** On restart, the collector can consume three failures from the new CPA while the saved state is unreadable. Once the read succeeds, the service replays those failures into the old CPA’s detectors and empties the buffer. It then resolves the new URL and resets both detectors. If the credential stays silent, its down alert never fires when the delay expires. The collector supplies the source URL for each batch, so replay can retain the new CPA’s events through the reset. [loop.go:28](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:28) · [service.go:374](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:374) · [service.go:630](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:630)

- **[P2] A malformed credential list can still generate false recoveries.** A `200` response containing `{"files":[null]}` passes the new list check. The parser silently skips the entry and reports a successful empty snapshot. The service then prunes firing down credentials and resolves capacity alerts. Reject malformed list entries before reconciling the snapshot, while continuing to accept a genuine `{"files":[]}`. [cpa.go:289](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/cpa.go:289) · [service.go:659](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:659)

- **[P3] An older delivery failure can reinstate a Telegram hold after a successful test.** A delivery that receives a 429 waits for `stateMu` before recording its hold. While a settings write holds that mutex, a later test to the same bot and chat can succeed and clear the hold. The older delivery then resumes and reinstates its deadline, delaying queued alerts despite the successful test. Apply hold changes in Telegram-result order for each recipient. [service.go:755](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/wor
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings with technical rigor.Evaluating the four Codex findings: I've read service.go, preread.go and loop.go; now tracing where the collector's CPA URL comes from (finding 2) before deciding fixes.Now checking the CPA credential parser (finding 3) and the down/fallback detector reset paths (finding 2).Findings 3 confirmed: `{"files":[null]}` yields an empty snapshot. Fixing that first (simplest).Finding 3 done (wrapped as the same `invalid JSON` CPAError as a missing list). Now finding 1: publish the round's settings to the detector copy before retrying the state read.Now let me look at the existing pre-read tests to model regression tests for findings 1 and 2.Now writing the preread.go changes: tag each kept event with its source CPA, and add the helpers that carry another CPA's events across the reset.Now the service.go side: fields, install, switch, and event intake.Findings 1–3 compile and vet clean. Now finding 4 (hold ordering). Let me read the existing hold tests first.Builds and vets clean. Running the existing alerting suite before adding regression tests.Existing suite passes. Now adding regression tests for each finding. Checking a few helpers first.Writing the regression tests now: one service-level test per finding, plus unit tests for the new buffer helpers and the hold ordering.All new tests pass under `-race`. Now a mutation check: revert each fix in turn to confirm its regression test actually fails without it.Every regression test fails with its fix reverted and passes with it; `service.go` is restored. Now the full suite with `-race`, plus the project's linters.`go vet` is clean across the module. `gofmt -l` lists nine files outside the alerting package; checking whether this branch touched them and whether CI enforces gofmt.Go suite and web lint both pass. Earlier iterations recorded each behavioral fix in the plan's Task notes, so I'll add these too. Reading that section.Proofreading the final versions of the changed service.go sections.Logic reads correctly. A last stability pass: run the new concurrency test repeatedly under `-race`, plus the whole package once more.All four Codex findings were real bugs, and I fixed all four. Nothing was filed to the backlog, nothing is committed, and no completion signal is sent because there were fixes to verify.

Finding 1 [P2], quiet window replayed wrong after a failed settings read: valid, fixed.
- The scenario is real. The round read the 15-minute window, then returned on the failed state read before it updated the detectors' copy of the settings. Events consumed after that were kept with an unknown window. A later 2-minute save stood in for it at replay, which split the episode.
- Fix: the round now publishes the settings it loaded to the detectors before it retries the state read. The existing generation check still applies (service.go:554).
- Regression test: TestServiceStateRetryAfterASettingsReadFailureKeepsTheQuietWindow (service_test.go:1603). To set up the scenario, memStore gained loadSettingsErr.

Finding 2 [P2], a CPA change erased the new CPA's buffered failures: valid, fixed.
- The bug was wider than the reported restart case. Even with a readable state, any new-C
[truncated]
```
#### Iteration 7
- truncated: true
Reviewer output:
```
- **[P2] A late batch from the old CPA can trigger an alert on the new CPA.** After the service switches from A to B, `observeEventsFrom` buffers a batch tagged A and then feeds it to B’s live detectors. A late Claude-on-Codex request from A can therefore open a fallback episode and send a Telegram alert for B. The regression test delivers the old batch *before* the switch. Keep mismatched batches out of the active detectors. [service.go:954](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:954)

- **[P2] A round that already resolved the old CPA can discard the new CPA’s buffered failures.** A tick can resolve A, then wait for `stateMu` while the collector switches to B and buffers three failures. When the tick resumes, `switchBaseURL(A)` clears `otherCPA` even though the URL did not change. The next tick switches to B with nothing to replay. If the credential stays silent, its down alert never fires. [service.go:566](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:566) · [service.go:662](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:662)

- **[P2] CPA’s disk-only credential response can still generate false recoveries.** When its auth manager is unavailable, CPA can return HTTP 200 with file objects containing `name` and `type` but no `auth_index` or `account_type`. Those objects pass the new parser check. The service then prunes firing down credentials and resolves capacity alerts as though the subscriptions had been removed. Treat this response as unavailable for reconciliation. [cpa.go:295](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/cpa.go:295) · [CPA’s disk-list handler](/Users/echeg/Projects/CPA/CLIProxyAPI-migration/internal/api/handlers/management/auth_files.go:425)

- **[P3] A canceled test send can reinstate a Telegram hold after a later test succeeds.** If the first test receives a 429 and sleeps, a second test can succeed for the same chat during that wait. Canceling the first test returns the remaining `retry_after`. `SendTest` timestamps it at cancellation, so it wins the ordering check and holds queued alerts again. Preserve the time Telegram returned the 429 when propagating an interrupted wait. [telegram.go:224](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/telegram.go:224) · [service.go:992](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:992)

- **[P3] A fresh installation buffers up to 10,000 duplicate events while alerts are disabled.** Disabled ticks return before setting `detectorBaseURL`. Every subscription batch with a source URL therefore enters `otherCPA` as well as the live detectors. This buffer can stay allocated for the lifetime of a default-disabled installation, and the first enabled round di
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Checking each Codex finding against the code. I've read service.go and preread.go so far. Next I'm reading the other-CPA tests.Findings 1, 2 and 5 hold up so far. I'm checking whether CPA can really return the disk-only credential list (finding 3) before I start editing.Findings 3 and 4 also check out. Next I'm reading the Telegram retry code for the canceled-test hold (finding 4), then I'll make all the fixes.I'm starting the edits with the shared fix for findings 1, 2 and 5 in preread.go.Now editing preread.go: each kept event gets an intake sequence number, events are split out instead of copied, and a single `settle` step replaces `keepOnly`.Next, service.go: the Service fields, the install path, the mark taken before resolving, switchBaseURL, and the event intake.Now updating the existing tests for the new `add` signature and the replaced helpers.Now rewriting the separation unit test to cover `takeOtherThan` and `settle`:The new tests pass. To show they aren't vacuous, I'll put each old behavior back briefly and confirm the matching test fails:The state-retry test goes through the install path, not the intake path, so I'll check it with a separate mutation of `takeOtherThan`:Each of the four tests fails against the old behavior. Now finding 3: rejecting CPA's disk-only credential list in `parseCredentials`.Now the tests for finding 4. First the existing telegram test for a canceled 429 wait:Now the service-level test for finding 4: a canceled test whose 429 came before a later success must not bring the hold back.Quick mutation check: with `holdSends` ordering by return time again, this test should fail.All five fixes are in and each has a test that fails against the old behavior. Now I'm updating the plan's design notes to match:The user docs list the poll edge cases under limitations. I'll add a matching note about the disk-only credential answer in both languages:Docs done. Now full verification: gofmt, vet, race tests on the alerting package, the whole manager-server suite, and the repo's lint scripts.The race tests pass. `gofmt -l` lists nine files outside the alerting package. Checking whether the repo's CI runs gofmt and whether this branch touched any of them:The output shows no failures, but the exit code didn't print (zsh has no `PIPESTATUS`). Re-running to capture it:All five Codex findings were real, and I fixed each one. Every fix has a regression test that I confirmed fails when the old behavior is put back. Nothing is committed and nothing went to the backlog; all five are in this branch's own code, so they're in scope.

Verification:
- go test ./... in apps/manager-server: exit 0, all 67 packages pass.
- go test -race on the alerting package passes, and go vet ./... is clean.
- npm run lint passes.
- gofmt -l lists 9 files outside the alerting package. All 9 are already unformatted on main, and the repo's lint doesn't run gofmt, so I left them alone.

Findings 1, 2 and 5 had one shared cause: events from another CPA were fed to the live detectors as well as buffered, and every round cleared the buffer. The fix is in service.go and preread.go:
- Events whose source URL is a different CPA from the one the
[truncated]
```
#### Iteration 8
- truncated: true
Reviewer output:
```
- **[P2] The first enabled round can attribute another CPA’s fallback traffic to the current CPA.** On a fresh installation, events from A enter the live detectors while alerts are off. If the first enabled round resolves B, the empty previous URL skips the reset. B silently adopts A’s open episode and can later send a fallback recovery even if B never served a fallback request. The duplicate-buffer fix works, but the detectors still need to retain the source of the events they observe. [preread.go:151](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/preread.go:151) · [service.go:656](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:656)

- **[P2] A settings save during a CPA switch can persist A’s detector state under B’s URL.** The switch resets the live detectors and updates the engine’s URL. The engine’s serialized detector snapshot is refreshed later, after polling. A settings save during that poll writes B’s URL alongside A’s snapshot. A crash before the next evaluation then restores A’s failures and fallback episodes as B’s. The URL and detector snapshot need to change together. [service.go:677](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:677) · [service.go:476](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:476)

- **[P2] An orderly shutdown can lose the new CPA’s buffered failures.** If the collector consumes three failures from B before the alert loop switches from A, those failures exist only in `otherCPA`. Shutdown saves the live detectors and omits that buffer. If the service restarts on B before the down threshold expires, a credential that stays silent will never raise its down alert. The collector forwards only newly inserted events. [service.go:975](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:975) · [loop.go:163](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:163) · [collector.go:439](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/collector/collector.go:439)

- **[P2] An empty disk-only credential list still produces false recoveries.** When CPA’s auth manager is unavailable and its auth directory contains no matching JSON files, the disk handler returns HTTP 200 with `files: []`. The per-entry `auth_index` check never runs. The service records a successful poll, prunes down credentials, and can resolve capacity alerts during the outage. A healthy empty pool has the same response shape, so this case needs an independent availability signal to distinguish the two. [cpa.go:287](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/cpa
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Still evaluating the six findings: checking the CPA backend's disk-list fallback (finding 4) and the engine API before deciding on fixes.Finding 4 looks unreachable in production (CPA's builder always creates an auth manager). Now reading the engine and loop code for findings 1, 2, 3 and 5.Verdicts so far: findings 1, 2, 3, 5 and 6 hold up; 4 does not (CPA always builds an auth manager). Now checking the engine state layout so I can persist the other-CPA buffer.Plan settled. Fixing 1, 2, 3, 5, 6; dismissing 4. Checking call sites before editing.Writing the failing tests first, then the fixes.Now the implementation, starting with the persisted form of the kept-event buffer.Now the service: field docs, decode/install, the switch, sync, intake and holds.All alerting tests pass under -race. Now checking that each new test actually fails without its fix (quick mutation checks), and fixing gofmt.All five new tests fail when their fix is reverted, and pass with it. gofmt -l also lists files outside this package; checking whether that's part of the project's lint.Adding one sentence to both doc languages about the switch clearing current alerts, then the plan note.Updating one stale test comment, then re-running the full server test suite with -race.Five of the six findings were real and are fixed. Finding 4 is dismissed. Nothing is committed and nothing was filed to the backlog. The full Go suite passes, the alerting package passes go vet and go test -race (the new tests also passed 5 runs under -race), and each new test fails when its fix is reverted.

Fixed:

- Finding 1 (fresh install gives one CPA's events to another): confirmed. With no CPA known, every event went into the detectors, and a first enabled round on CPA B kept CPA A's episode and failures. Now the detectors take the CPA of the first events they see as their own. After a failed state read, they take the CPA of the newest kept event. A first round that resolves another CPA resets them, even though the engine has no URL yet. The engine also saves that CPA with the detector state, so a restart keeps it. This replaces the plan's Review 7 rule that nothing is kept before the first round; an installation that only ever uses one CPA still keeps nothing. Tested with and without a restart in TestServiceFreshInstallKeepsTheFirstCPAsEventsFromAnother.
- Finding 2 (settings save during a switch saves A's detector state under B's URL): confirmed. The switch set the new URL but left the old detector snapshot in the engine until the evaluation. Now syncDetectorStateLocked is the only place that sets the engine's URL, and it sets the URL and the detector snapshot together. The switch calls it right after resetting the detectors. Test: TestServiceSettingsSaveDuringACPASwitchSavesNoOldDetectorState saves settings from inside B's poll, restarts, and checks nothing fires.
- Finding 3 (orderly stop loses B's kept failures): confirmed. The events kept from another CPA are now saved with the detector state under State.Detectors["other_cpa"], capped at 10,000 events. On restore they get sequence number 0, so a first round that resolves a different CPA drops them, and they are cleared from
[truncated]
```
#### Iteration 9
- truncated: true
Reviewer output:
```
- **[P2] A CPA switch can still drain the old CPA’s delivery queue.** If the collector switches to B while the first of several alerts about A is being sent, `UpdateRuntimeConfig` queues a wake. The delivery loop checks only the alert-settings generation and Telegram hold before sending the remaining messages. By the time the next round processes the switch, those alerts have already gone out. Invalidate the current delivery round when the CPA URL changes so the next round can discard A’s remaining messages. [loop.go:38](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:38) · [service.go:806](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:806)
- **[P2] The collector can deliver a batch after the final alert snapshot.** Saving manager configuration starts the collector with `context.Background()`, and shutdown stops alerting before it stops the collector. A newly inserted batch can therefore reach alerting after `syncDetectorStateLocked` copies the detectors and `otherCPA`. That batch is absent from the final write, and the collector forwards only newly inserted events, so three failures can disappear across an orderly restart. Drain committed collector batches before taking the final snapshot. [managerconfig/service.go:171](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/managerconfig/service.go:171) · [main.go:336](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/cmd/cpa-manager-plus/main.go:336) · [alerting/service.go:940](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:940)
- **[P2] Shutdown loses buffered events after a transient startup read failure.** If a firing credential recovers while the saved state is unreadable, its success goes into `preRead`. Even if storage recovers before shutdown, `StopAndWait` never retries the read, and `persistLocked` returns success while `stateLoaded` is false. The next process restores the old failures and can keep reporting the recovered credential as down indefinitely. A final bounded read could replay the buffered success before saving. [service.go:1010](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:1010) · [loop.go:163](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:163) · [service.go:964](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:964)
- **[P3] A settings save can persist events the round already discarded.** When a restored round stays on A, `settle` drops B’s buffered events from memory. Because the URL stayed the same, the engine still holds the serialized copy. A settings save during the poll writes that copy back, and the g
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the external findings rigorously.Status: evaluating the four Codex findings against the code; currently tracing the shutdown order and collector lifecycle for finding 2.Status: all four findings check out against the code. Now looking at the existing delivery tests so the CPA-switch fix follows the same pattern.Status: all four findings are valid. Implementing fixes now, starting with a bounded drain of the collector before alerting's final snapshot (finding 2).Now the main.go shutdown order: stop and drain the collector before alerting takes its final snapshot.Now a collector test proving StopAndWait waits for an in-flight batch to reach the handler, and that it stays bounded.Collector drain works. Next, finding 1: the delivery loop re-checks the CPA connection before each message.Now the test for finding 1, mirroring TestServiceSettingsSaveStopsSendRound:Confirming the test catches the bug by disabling the check temporarily:Finding 4 next. Checking how the engine marks detector-state writes dirty:Dirty is change-based, so syncing whenever settle ran costs nothing when the buffer is unchanged.Test for finding 4 — restored B events, first round stays on A, settings save during its poll, then a crash and restart on B:Finding 4 confirmed and fixed. Now finding 3: a final bounded state read in StopAndWait when the start read never succeeded.Now tests for finding 3: the recovered-credential scenario, plus the bound when a settings save holds settingsMu.Both pass. Fixing import order and confirming the recovery test fails without the late read:All four fixes verified to fail without the change. Now running the full Go test suite with race detection, plus vet and the linter:Tests and vet pass. gofmt flags some files; checking whether they're pre-existing and which linter the repo uses:The plan logs each review round under Task 10. Adding a Review 9 entry there:Plan updated. Running the repo's own test scripts (server suite, plus web lint and the touched web tests from earlier iterations) to confirm everything is green:Everything is green. A last look at the full set of files this iteration touched:All four findings were valid, and all four are fixed. Each new test fails when its fix is disabled and passes with it. Nothing is committed, and I'm not emitting the done signal because fixes were made.

Finding 1 (P2, a CPA switch can still drain the old CPA's queue) - valid, fixed.
- What was wrong: the delivery loop only stopped for a settings change or a Telegram hold. Alerts about CPA A already queued in a round kept going out after the operator switched to B. The plan says a CPA change drops those alerts (PendingCPAChangedError).
- Fix: before each message, deliver() resolves the connection again (new helpers connectionOf and connectionMoved in service.go). If it no longer resolves to the base URL the round evaluated, the round stops and wakes Run, and the next round drops A's queue.
- I chose to resolve again rather than count UpdateRuntimeConfig calls. That call never happens while the collector is disabled, but a manager-config save can still change the CPA then.
- Test: TestServiceCPAChangeStopsTheSendRound (switch during the first of two sends: one messa
[truncated]
```
#### Iteration 10
- truncated: true
Reviewer output:
```
- **[P2] A settings change can still send one alert to the old Telegram chat.** `deliver` checks the settings generation and Telegram hold before resolving the CPA connection. That lookup can wait on the database. If the operator changes the chat or disables alerts during the lookup, it can return the same CPA and the old notifier still sends. Recheck both guards after the lookup, immediately before sending. The new lookup correctly catches a CPA switch between messages. [service.go:886](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:886)

- **[P2] A configuration save can restart the collector after shutdown drains it.** `StopAndWait` drains existing runs, but the HTTP server still accepts requests. A manager-config save can call `Start(context.Background())` after the drain returns. That collector can store a batch after alerting’s final snapshot, and the batch will never be replayed. The shutdown drain needs to prevent subsequent starts. [collector.go:143](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/collector/collector.go:143) · [managerconfig/service.go:171](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/managerconfig/service.go:171) · [main.go:348](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/cmd/cpa-manager-plus/main.go:348)

- **[P3] Shutdown can report success after losing buffered events.** The final read correctly preserves events when the store recovers. If that read fails or the deadline expires waiting for `settingsMu`, `loadStateBeforeStop` only logs the failure. With `stateLoaded` still false, persistence skips the write and `StopAndWait` can return `nil`. Propagate the read or deadline error when buffered events could not be saved. [service.go:341](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:341) · [loop.go:163](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/loop.go:163)

The fourth prior finding is resolved. Settling buffered events now updates the engine before a concurrent settings save can persist discarded events. [service.go:767](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/telegram-subscription-alerts/apps/manager-server/internal/service/alerting/service.go:767)

```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Let me read the code at the reported locations.Now finding 2 — the collector.Status: findings 1–3 all check out as real; now applying fixes (reorder delivery guards, fence collector starts after shutdown, propagate the unread-state error from StopAndWait).Fix 1: resolve the connection first, then check generation and hold right before the send.Now a regression test for finding 1, modeled on the existing send-round tests.Confirming the new test fails against the old guard order:Now a collector test that Start after StopAndWait starts nothing.Fix 3: StopAndWait propagates a failed or abandoned final state read.Now updating the existing stop test (it asserted nil) and adding a read-failure case.Tests pass. Recording the three changes in the plan's review log (it tracks each review round's decisions).Now the full verification: race tests for the touched packages, full suite, and vet.Alerting passes under -race. Running the full manager-server suite:Full suite: exit 0, 67 packages ok, no failures. Quick check whether the operator docs describe shutdown behavior that these fixes change:I fixed all three findings. Each has a regression test, and I checked that the two new tests for findings 1 and 2 fail against the old code. The full manager-server suite passes (npm run manager-server:test, exit 0), and the alerting, collector and cmd packages pass under -race. go vet and gofmt are clean on the files I touched. Nothing is committed and nothing went to the backlog.

Finding 1 (P2, the old Telegram chat could still get one alert): valid.
- Cause: in deliver, the settings-generation check and the retry_after hold check came before connectionMoved, which can wait on the database. A settings save or hold that landed during that lookup did not stop the send.
- Fix (service.go:876): the connection is now resolved first, then the two in-memory checks run just before RenderTransition/Send. A CPA switch is still caught between messages. The doc comment says why the order matters.
- Test: TestServiceSendRoundStopsAtAChangeDuringItsConnectionLookup has two cases, a settings save and a retry_after hold, each injected during the resolve before the second message. With the old order both cases sent 2 messages; now 1 is sent and 1 stays pending.

Finding 2 (P2, a config save could restart the collector after the shutdown drain): valid.
- Cause: server.Shutdown runs after stopAlertingService, so the managerconfig and setup services can still call collector.Start(context.Background(), ...) after the drain.
- Fix (collector.go): Manager.StopAndWait now sets a shutDown flag, and any later Start logs and returns without starting a run. This matches how the codex inspection worker blocks new starts during shutdown. StopAndWait is only called at process shutdown, so making it permanent changes nothing else.
- Test: TestManagerStartAfterStopAndWaitStartsNothing. It failed with the fence disabled.

Finding 3 (P3, shutdown could report success after losing buffered events): valid, with a narrower condition than suggested.
- Fix: loadStateBeforeStop now returns an error, and StopAndWait returns it after waitErr and before persistErr. It is the read error
[truncated]
```

## Validation
- none
- duration_ms: 0
- runs: 0