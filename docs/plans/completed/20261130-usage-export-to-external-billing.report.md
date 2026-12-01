# Report: 2026 11 30 usage export to external billing
plan: /Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/docs/plans/20261130-usage-export-to-external-billing.md | branch: usage-export-to-external-billing | base: main | mode: full | executor: claude | task model: claude:opus:high | review model: claude:opus:xhigh | started: 2026-11-30T14:17:27Z | finished: 2026-11-30T18:55:08Z

## Summary
- task iterations: 12
- failed retries: 0
- external reviewers: 1
- post-review iterations: 1
- finalize: blocked: npm run test fails: tests/repoSourceIntegrity.test.mjs finds a raw U+FEFF at apps/web/src/features/system/UsageExportPage.test.tsx:670:46 (added by the branch's commit 99488b55c, not by origin/main)
| phase | duration_ms |
|---|---:|
| evaluation | 7813305 |
| external review | 2594734 |
| internal review | 3147845 |
| other | 214934 |
| tasks | 2890610 |

## Change scope
- commits: 15
- files: 59
- additions: 11515
- deletions: 100
| status | path |
|---|---|
| M | README.md |
| M | README_CN.md |
| M | apps/docs/.vitepress/config.ts |
| M | apps/docs/en/manual/model-prices.md |
| M | apps/docs/en/manual/system.md |
| M | apps/docs/en/operations/backup.md |
| M | apps/docs/en/operations/manager-server.md |
| A | apps/docs/en/operations/usage-export.md |
| M | apps/docs/en/reference/capability-matrix.md |
| M | apps/docs/en/reference/faq.md |
| M | apps/docs/manual/model-prices.md |
| M | apps/docs/manual/system.md |
| M | apps/docs/operations/backup.md |
| M | apps/docs/operations/manager-server.md |
| A | apps/docs/operations/usage-export.md |
| M | apps/docs/reference/capability-matrix.md |
| M | apps/docs/reference/faq.md |
| M | apps/manager-server/cmd/cpa-manager-plus/main.go |
| M | apps/manager-server/cmd/cpa-manager-plus/main_test.go |
| M | apps/manager-server/internal/app/context.go |
| A | apps/manager-server/internal/http/controller/usageexport/handler.go |
| A | apps/manager-server/internal/http/controller/usageexport/handler_test.go |
| M | apps/manager-server/internal/http/router/router.go |
| A | apps/manager-server/internal/httpapi/usage_export_test.go |
| A | apps/manager-server/internal/model/usage_export.go |
| M | apps/manager-server/internal/repository/setting/repository.go |
| A | apps/manager-server/internal/repository/setting/usage_export.go |
| A | apps/manager-server/internal/repository/setting/usage_export_test.go |
| A | apps/manager-server/internal/service/usageexport/chunk.go |
| A | apps/manager-server/internal/service/usageexport/chunk_test.go |
| A | apps/manager-server/internal/service/usageexport/client.go |
| A | apps/manager-server/internal/service/usageexport/client_test.go |
| A | apps/manager-server/internal/service/usageexport/mapping.go |
| A | apps/manager-server/internal/service/usageexport/mapping_test.go |
| A | apps/manager-server/internal/service/usageexport/schedule.go |
| A | apps/manager-server/internal/service/usageexport/schedule_test.go |
| A | apps/manager-server/internal/service/usageexport/service.go |
| A | apps/manager-server/internal/service/usageexport/service_test.go |
| A | apps/manager-server/internal/service/usageexport/settings.go |
| A | apps/manager-server/internal/service/usageexport/settings_test.go |
| A | apps/manager-server/internal/service/usageexport/status.go |
| A | apps/manager-server/internal/service/usageexport/window.go |
| A | apps/manager-server/internal/service/usageexport/window_test.go |
| M | apps/web/src/features/system/SystemPage.tsx |
| A | apps/web/src/features/system/UsageExportPage.module.scss |
| A | apps/web/src/features/system/UsageExportPage.test.tsx |
| A | apps/web/src/features/system/UsageExportPage.tsx |
| A | apps/web/src/features/system/usageExportApi.test.ts |
| A | apps/web/src/features/system/usageExportApi.ts |
| A | apps/web/src/features/system/usageExportHours.test.ts |
| A | apps/web/src/features/system/usageExportHours.ts |
| A | apps/web/src/features/system/usageExportLocales.test.ts |
| M | apps/web/src/i18n/locales/en.json |
| M | apps/web/src/i18n/locales/ru.json |
| M | apps/web/src/i18n/locales/zh-CN.json |
| M | apps/web/src/i18n/locales/zh-TW.json |
| A | apps/web/src/pages/UsageExportPage.tsx |
| M | apps/web/src/router/MainRoutes.tsx |
| M | docs/plans/20261130-usage-export-to-external-billing.md |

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
- ➕ added `usageexport/status.go` (`storedState`, `Status`, `RunSummary`, `loadState`) so the corrupt-state test has its target; Task 6 writes the status through it. Save errors are `*SettingsError{Code, Err}` with codes `receiver_url_invalid`, `source_invalid`, `interval_invalid`, `service_key_required`, `service_key_required_for_new_receiver`, `service_key_conflict` (key and clear together) for Task 8 to map to 400. A key stored without a receiver URL is not carried to a newly entered URL; removing the URL keeps the key. The `usageexport` package imports `model` as `appmodel` because `mapping_test.go` declares a `model` helper
- ➕ `New(store, analytics)` already sets the defaults (`time.Now`, `sleepContext`, `time.After`, a 1-minute initial delay, a 60 s per-attempt `requestTimeout` field); Task 7 adds the base context to it. `runOnce` reads every hour before the first upload, so an analytics error uploads nothing. A failed run keeps the previous `last_success_at`; a failed read of the previous status is logged and overwritten. The test `stateStore` stub gained `saveErr`
- ➕ the loop, trigger and service methods live in `usageexport/schedule.go`. The signature is `Trigger(ctx, from string) error`: ctx only bounds the settings read, and an empty `from` means "use the cursor". Errors for Task 8: `ErrFromMalformed`, `ErrFromInFuture`, `ErrFromTooOld` map to 400; `ErrRunInProgress`, `ErrNotConfigured`, `ErrStopping` map to 409. Scheduled runs also start in the background, so a tick during any run starts nothing. A tick refused because a manual run is in progress does not move the schedule. `SaveSettings` returns `*SettingsError` for 400s. The `Settings`, `SaveSettings` and `Status` methods are exported.
- ➕ errors answer `{"error","code"}`: 400 settings errors carry the service `SettingsError.Code`; `invalid_request` for an unreadable body; `/run` uses `run_in_progress`, `not_configured`, `stopping` (409) and `from_malformed`, `from_in_future`, `from_too_old` (400). An empty `/run` body is allowed. Storage failures answer 503 with a generic text. The 202 answer reports `status.running: true` even if the run already finished, so the page always polls at least once. Shutdown uses `stopUsageExportService` (10 s bound) right after the codex inspection worker stops.
- ➕ the start-hour helpers live in `features/system/usageExportHours.ts` (datetime-local value read as UTC, floored to the hour, tested in `usageExportHours.test.ts`). The page polls every 2 s (`USAGE_EXPORT_POLL_INTERVAL_MS`); the form is filled from the first answer and after a save, so polling and header refresh keep unsaved edits. A changed-address save error shows the server message plus a localized error on the key field. The System page link is a quick-link card shown when `useManagerUpdates().available` (same Manager Server and demo guard). The locale key `usage_export.open` is unused.
- ➕ verified: service key reaches no API response (`SettingsView` has no key field; `SettingsError` texts are fixed), no status blob (`last_error` is `sanitizeError` output) and no log line (run/outcome/status-save logs are sanitized; retry, settings, decrypt and storage logs carry no key; protector errors are fixed strings). A changed receiver origin needs the key again (`mergeSettings`), and redirects are refused (`newReceiverClient`). Go tests, `-race`, type-check, lint, test (5838 + 266), build, demo-isolation and gofmt all pass
### Blocked
- ⚠️ When a key is stored and the normalized receiver origin (scheme, host, port) differs from the stored one, the request must carry `service_key` or `clear_service_key: true`. Otherwise it is rejected with 400 and the error code `service_key_required_for_new_receiver`. A changed path on the same origin keeps the key.
### Skipped
- none

## Backlog
- none

## External review
### codex:gpt-6.2-astra:xhigh
- label: codex
- iterations: 10
- duration_ms: 10408001
- ended by: max_iterations
- had findings: true
#### Iteration 1
- truncated: true
Reviewer output:
```
1. **[P1] A manual run can advance the billing cursor past unsent usage.** If the receiver last acknowledged Monday and an operator sends only Thursday’s current hour, the exporter checkpoints Thursday. The next scheduled run looks back six hours from Thursday, leaving Tuesday and Wednesday unbilled with no backfill warning. A manual run that starts beyond the next unacknowledged hour should preserve the cursor or record the gap before advancing it. [window.go:96](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:96) · [chunk.go:89](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/chunk.go:89)

2. **[P2] The capped catch-up warning can still disappear.** The exporter logs and persists the first skipped hour only after all uploads return. If the process exits after the receiver accepts a checkpoint, the next run sees the advanced cursor and cannot reconstruct the original gap. A transient status-read failure can also erase an already-recorded gap because `recordRun` overwrites it with empty state. Persist the pending hour before sending a checkpoint across it, and preserve it when a status read fails. [service.go:107](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:107) · [service.go:208](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:208)

3. **[P2] A JSON error returned with HTTP 200 counts as a successful upload.** An object such as `{"success":false,"error":"maintenance"}` decodes with zero-valued counts. The exporter then adds every submitted row to `rows_sent`, records success, and can clear a pending backfill. The cursor lookup similarly treats a missing or wrongly typed `latestBucket` as a new source. Validate the receiver’s acknowledgement, including `success`, source, and `rowsReceived`, and distinguish an explicit null cursor from an invalid response. [client.go:273](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:273) · [client.go:289](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:289)

4. **[P2] A backfill sent to one receiver can clear another receiver’s gap.** `backfill_from` is global, and clearing it compares only the manual start hour. If receiver A has a pending gap and the operator switches to receiver B, the panel offers A’s backfill hour against B. A successful run to B then clears the warning even though A still lacks those hours. The pending state needs the receiver and source identity captured by the run. [status.go:55](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/status.go:55) · [usage_export.go:67](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usa
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the external review findings rigorously.Still reviewing findings: reading the reference script's receiver-response handling to judge findings 1 and 3.Analysis done for the backend findings; now checking the model struct, the web page, and the existing tests before making fixes.Findings evaluated. Plan: fix 1, 2, 3, 5, 6, 7, 8, 9, 10; dismiss 4 (single-receiver design). Checking the tests and docs these fixes touch.Implementing fixes now, starting with the window planner and backfill status logic (findings 1, 2, 5, 10).Now editing window.go.Rewriting the cursor parsing so a manual run tolerates a malformed cursor but then keeps it (sends no checkpoint).Now add keepCursor expectations to the window table test.Now status.go: backfill clamping for expired hours (finding 5).Now service.go: hours counted per read, gap persisted before uploads, cursor kept, chunks streamed, and no status overwrite after a failed read.Now chunk.go streaming (finding 6).Updating chunk tests to the callback form and adding a stop-on-error test.Now updating the status-read-failure test and adding tests for the pre-upload gap record and the kept cursor.Backend run logic passes. Now finding 3: validating the receiver's acknowledgement in client.go.Finding 7: keeping an undecryptable key's ciphertext through saves.Now mergeSettings: carry the unreadable ciphertext on "keep", and treat it as a stored key for the changed-origin rule.Finding 8: strict request-body decoding in the handler.Backend done. Now the panel: dirty-form tracking (9), expired-backfill notice (5), and the clear action for an unreadable key (7).Now the page itself.Adding page tests for the three panel changes.Panel tests pass. Updating the English and Chinese docs to match the new behavior.Now the full validation suite: Go tests with race, gofmt, vet, then web type-check, lint, tests, and repo/docs checks.All green. Running the docs build too since the docs pages changed.Adding a Decision Log entry to the plan so it reflects these behavior changes.I fixed 9 of the 10 findings and dismissed one (finding 4). Nothing is committed and no backlog entry was filed. The full validation suite passes: the Go tests (also under -race on the touched packages), gofmt, go vet, type-check, lint, all web and repo tests (5844 and 266), and the docs build.

Fixed:

- 1 (P1, manual run moves the cursor past unsent hours): valid; the reference script has the same flaw. Per the receiver's docs, the checkpoint alone moves latest_bucket, and only forward. planBuckets now sets keepCursor when the manual start hour is later than the hour after the cursor, or when the cursor is malformed. Such a run sends its rows with no checkpoint and skips requests that would carry nothing. The cursor stays put, so scheduled runs still fill the gap, and a gap over 14 days becomes backfill_from as usual. window.go, service.go; tests in window_test.go and TestRunOnceManualRunPastTheCursorKeepsIt.
- 2 (P2, the capped-run gap can be lost): valid.
  - A capped run now saves backfill_from before its first upload. If that save fails, the run fails without uploading.
  - recordRun no longer overwrites the status after a failed read of the previous status. It return
[truncated]
```
#### Iteration 2
- truncated: true
Reviewer output:
```
1. **[P1] A manual run can still skip billable usage in the last checkpointed hour.** Suppose Monday’s 10:05 run checkpoints the 10:00 hour, then more calls arrive at 10:30. On Thursday, a manual run starting Monday at 11:00 advances the cursor because it starts exactly one hour after the checkpoint. The next scheduled run looks back six hours from Thursday and never reads Monday’s final totals. Preserve the cursor when advancing it would skip the previous cursor’s lookback. [window.go:119](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:119)

2. **[P2] An in-flight backfill can clear the warning after a one-way receiver migration.** Finding 4 still applies when the receiver changes *during* a run. If the replacement starts from a copy that still contains the gap, the running export continues uploading to the old address. Its success then clears the shared warning, although the replacement still lacks those hours and its copied cursor is already past them. This requires only one configured receiver at a time. Check that the receiver configuration used by the run is still current before clearing the warning. [schedule.go:132](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/schedule.go:132) · [service.go:256](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:256)

3. **[P2] The offered recovery hour can expire before the first upload.** An aged-out backfill starts at the oldest hour accepted when the run begins. The exporter then reads 9,600 hourly analytics results before posting anything. If the UTC hour changes during those reads and the first bucket contains usage, the receiver rejects the first upload as too old. On a database where preparation takes over an hour, every retry from the offered hour can fail the same way. Recheck eligibility before sending and report any hours that expired during preparation. [window.go:68](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:68) · [service.go:184](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:184)

4. **[P2] A checkpoint-only upload can report success even when the receiver says its cursor did not advance.** The upload acknowledgement ignores `latestBucket`. For an idle window, the source and both zero row counts can match while `latestBucket` is null or older than the submitted checkpoint. The exporter records success and can repeatedly read the same window. When a request carries a checkpoint, require the returned cursor to be at least that hour. [client.go:308](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:308)

5. **[P3] A fully expired gap still prompts a 400-day backfill.** Only the start of the gap is stored. Once its *last* missin
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings with technical rigor.Checking each finding against the code now; next I'll look at how the backfill warning interacts with receiver changes (finding 2) and the page form logic (finding 6).Now checking which tests exercise the backfill helpers and `keepCursor`, since findings 1, 3 and 5 will change their signatures.Plan is clear. Before editing, checking other fake receivers that answer uploads (they must return a `latestBucket` once finding 4 is enforced) and the settings helpers I'll reuse for finding 2.Starting the fixes. Finding 1 first: the manual-run cursor rule in `window.go`.Now the window test cases for the new boundary (testNow's hour is 12:00; cursor 09:00 means scheduled runs re-read from 03:00).Finding 4: require the acknowledged cursor to reach the checkpoint in `client.go`.Adding the client test for the cursor acknowledgement:Now finding 5 (store the gap's end so a fully expired gap stops prompting a 400-day backfill). Rewriting the backfill helpers in `status.go`:Now `RunSummary` gets the count of hours that aged out during preparation (finding 3):Moving the warning fold-in after the drop, so a dropped hour is never offered as "send from this hour":Now `recordPendingBackfill` and `recordRun` (finding 2's receiver check lives here):Build passes. Checking the test `stateStore` stub, since `recordRun` now reads settings from it:Updating `TestNextBackfill` for the new signature and adding the gap-end cases:Package passes. Now tests for finding 3 (hours aging out while reading) and finding 5 (fully lost gap hidden from the status). Looking at the clock and analytics stubs first:Nothing was sent at all, so let me look at what the run did:The fake clock ticks one second per reading, and 9600 hourly reads add 2h40m, so three hours aged out instead of one. I'll give this test a static clock that only moves when the stub says so:Server side passes. Now the panel: the `expired_hours` warning (finding 3) and the dirty-form logic (finding 6).Now the page: the new warning, and the form's dirty flag compared against the values it was last filled from (finding 6).Now the page tests. Reading the rest of the refresh test and its helpers:Wrong vitest root; checking the repo's scripts for the right invocation:Web tests pass. Now the docs (English and Chinese) and the plan's decision log need to reflect the changed rules. Reading the relevant doc sections:Updating the plan's decision-log entry for this review loop:Now the full validation run: Go tests (with `-race` for the package), gofmt, and the web type-check, lint and tests.All green: type-check and lint are clean, 5845 web tests and 266 repo tests pass. The docs changed too, so running the docs build:I checked all six findings against the code, the plan and the receiver's source. All six are real defects in this branch's own code, so I fixed them all and filed nothing to the backlog. Nothing is committed and there are no new untracked files.

Verification: Go tests for the whole manager-server pass, the usage export package also passes with -race, and gofmt and go vet are clean. Web type-check and lint are clean, 5845 web tests and 266 repo tests pass, and the docs build succeeds.

- Fi
[truncated]
```
#### Iteration 3
- truncated: true
Reviewer output:
```
1. **[P2] An hour can expire between upload chunks and abort the remaining backfill.** The exporter checks age once after reading all hours. If the oldest hour has more than 200 rows, its first chunk can succeed before the UTC hour changes and its second chunk can start afterward. The receiver then rejects the second chunk, and every newer hour waits for another run. Recheck age when emitting each chunk and count a partially delivered hour once. [service.go:178](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:178) · [service.go:220](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:220)

2. **[P2] A complete manual backfill can leave a stale cursor and trigger a second 400-day export.** With a receiver cursor 401 days old, a manual run from the oldest accepted hour covers every recoverable hour. The comparison against `latest - lookback` still suppresses every checkpoint. The next scheduled run sees the old cursor, caps its window at 14 days, and records the already-delivered history as missing. Clamp the cursor’s lookback to the oldest accepted hour when deciding whether the manual run may checkpoint. [window.go:122](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:122)

3. **[P2] Undoing an edit can still re-enable an export another operator disabled.** If a refresh reports `enabled: false` *while* the interval is being edited, the page stores the response in `data` and preserves the form. Undoing the interval edit then marks the form clean but leaves its old `enabled: true` value in place. An immediate save writes that value back. The new test covers a refresh *after* undo. When the last edit is undone, refill the form from the latest settings already received. [UsageExportPage.tsx:208](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:208) · [UsageExportPage.tsx:265](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:265)

4. **[P3] A partial backfill leaves the stored gap end too late.** If 09:00 and 10:00 are missing and a successful manual run starts at 10:00, only 09:00 remains missing. The code keeps the original 11:00 exclusive end. Once 09:00 expires, the panel offers a backfill from the already-delivered 10:00 hour. Shorten `backfill_until` when a successful manual run covers the tail of a pending gap. [status.go:114](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/status.go:114)

5. **[P3] Expiry can erase every warning for an hour that contained usage.** If an hour’s only model row exceeds the receiver’s cost limit, mapping leaves `Keys` empty and increments `InvalidRows`. If that hour ages out during preparation, it contributes neither to `expired_hours` nor to `invalid_rows`. The run can clear the b
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Reviewing the five findings: I've read service.go, window.go, status.go and the page; now checking the client's ack logic and the receiver's age rules before fixing.All five findings hold up after tracing. Fixing them now, starting with the cursor clamp in window.go (finding 2).Now finding 4: shorten the pending gap's end when a manual run covers its tail.Now findings 1 and 5 in service.go. Checking the expired-hours locale text and docs first so the counted meaning stays accurate.Writing the per-chunk expiry recheck (finding 1) and counting invalid-only expired hours (finding 5).Now the docs (en + zh) for the changed behavior.Docs done. Now finding 3 in the page: an undone edit should refill from the latest settings received.Now the page test. Looking at the existing undo test to mirror it.Now Go tests for findings 1 and 5. Checking how existing tests produce an invalid row.Running gofmt, vet and the package tests.Package passes with -race. The gofmt hits are files this branch doesn't touch; confirming that, then a quick mutation check that the new sending test actually catches the bug.The mutation is caught and the file is restored. The gofmt hits are all outside this branch's diff. Now the full manager-server suite and the web checks.Type-check and lint are clean. The 6 vitest file failures come from running at the repo root, which lacks the web config's `@/` alias. Re-running inside the web workspace:System tests pass (96/96). Running the full web suite plus the repo/docs integrity checks, since locales and docs changed.Prettier only reformatted one line (from an earlier iteration of this loop). Re-running the page test, then recording these deviations in the plan's external-review note.I checked all five findings against the code and the plan, and all five were real bugs. The plan's earlier review note covered the cases these build on, but not these situations, so each one was fixed in the branch's own code. Nothing went to the backlog. The full manager-server suite, the usageexport package with -race, web tests (5847), test:repo (docs integrity and locale parity), type-check and lint all pass. Nothing is committed.

1. [P2] An hour expiring between upload chunks (service.go) - fixed. Age was checked only once, after reading. A request sent after the UTC hour changed could still carry rows of the expired hour, and the receiver would reject it.
- Each request is now rechecked just before it is sent, using a new dropExpired function. It removes rows of hours that have expired, fixes the row count to match (the receiver checks that count), and drops a checkpoint that names an expired hour. A request left with nothing to send is skipped.
- A partly delivered hour counts once in expired_hours.
- The expired-hours log line is now written after the upload and says "reading or sending".
- New test TestRunOnceDropsHoursThatAgeOutWhileSending: the oldest hour has 250 rows and the hour changes after the first request. The second request carries only the next hour and the current-hour checkpoint, rows_sent is 201 and expired_hours is 1. I broke the fix on purpose and this test failed, so it catches the bug.
- New unit test TestDrop
[truncated]
```
#### Iteration 4
- truncated: true
Reviewer output:
```
1. **[P2] An HTTP retry can still abort the remaining backfill.** The exporter filters expired hours once per chunk. If a `429` or retryable `503` delays a POST past the UTC hour boundary, the client resends the same serialized body. The receiver rejects the expired bucket, and newer hours never upload. Recheck eligibility before each retry and validate the acknowledgement against the rows actually sent. [service.go:214](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:214) · [client.go:382](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:382)

2. **[P2] Saving an interval edit can re-enable an export another operator disabled.** While the interval is being edited, a refresh that reports `enabled: false` updates `serverForm` but leaves the entire editable form untouched. Saving the new interval then submits the stale `enabled: true`. Preserve the fields the operator edited and take untouched fields from the latest settings, or reject a conflicting save. [UsageExportPage.tsx:213](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:213) · [UsageExportPage.tsx:290](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:290)

3. **[P3] Undoing the interval edit still reproduces the original bug in React Strict Mode.** The state updater mutates `loadedForm.current`. When React invokes it again, it compares the same edit against the baseline changed by the first invocation. I reproduced this with the actual page and a mocked API in memory. After editing `10 → 45`, receiving `enabled: false`, and undoing to `10`, Save submitted `enabled: true` under Strict Mode. The same sequence saved `false` without Strict Mode. Make the updater pure and cover the undo under the app’s Strict Mode wrapper. [UsageExportPage.tsx:266](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:266) · [main.tsx:11](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/main.tsx:11)

4. **[P3] An hour dropped during upload can still be offered as a recovery start.** Warnings are collected before uploading. If the oldest hour has 201 valid rows and one invalid row, then expires after its first 200 rows upload, the run records `expired_hours` but keeps that hour as `first_invalid_bucket`. The panel’s “Send from this hour” action then selects a start the server rejects. Reconcile the warning hours when dropping expired entries so the action points to a recoverable hour. [service.go:190](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:190) · [service.go:215](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/servic
[truncated]
```
Evaluator response:
```
I'll use the receiving-code-review skill, since this task is about weighing external review feedback carefully.Status: I've read the backend files and the plan for findings 1, 4 and 5. Next I'm reading the panel page for findings 2 and 3, then I'll fix the valid ones.Now editing client.go: `upload` takes a prepare function that runs before every attempt, and `call` rebuilds the body on each retry.Now a client test for re-preparing on retry, added after `TestContextCancelledDuringRetryWait`.Now service.go: clamp an admitted start hour that aged out (finding 5), re-prepare each attempt (finding 1), and drop warnings for hours dropped while sending (finding 4).Build passes. Next I'm adding a status-time guard so the page never offers a warning start hour that has since aged out, matching how `Status()` already handles the backfill notice.Now the service tests. Checking the helper signatures first:Now the page tests: `renderPage` gets an optional Strict Mode wrapper, two assertions move to per-field behavior, and two new tests cover findings 2 and 3.All 98 system tests pass. To confirm the Strict Mode test actually catches finding 3, I'll run it once against the previous ref-based updater, then restore.Both new tests fail on the old updater and pass on the new one; the new code is restored. Running the full checks now.Web checks are clean. Now the Go side: the full manager-server suite with `-race`, plus vet, gofmt and the linter.All Go tests pass under `-race` and vet is clean. gofmt flags nine files this branch didn't touch, so I'm checking whether CI enforces gofmt and what the diff is.The EN and zh docs describe the expiry behaviour, so I'm updating both: retry waits, the moved start hour, and aged warning hours. I'm also extending the plan's deviations line.Final read of the changed service.go section to double-check the logic:All five findings were valid and are fixed. Nothing is committed and nothing was filed to the backlog: every finding is in code this branch changed.

1. [P2] A retry could resend an expired hour. Valid: the body was built once per chunk, and a 429 or retryable 503 resent it unchanged.
- Fix (client.go): upload now takes a prepare function that runs before every attempt. The service drops hours that have aged out, then sets the checkpoint, source and generatedAt again.
- The acknowledgement is now checked against the request that attempt actually sent.
- If nothing is left after a retry's preparation, the upload stops without error.
- Expired hours are counted from the last preparation only, so a retried chunk is not counted twice.
- New tests: TestUploadPreparesEveryAttempt, TestUploadStopsWhenARetryHasNothingLeft, and TestRunOnceDropsHoursThatAgeOutWhileRetrying (a 429 moves the clock past the hour; the retry carries only the newer hour).

2. [P2] Saving an interval edit could re-enable an export another operator disabled. Valid: one edit froze the whole form, including enabled.
- Fix (UsageExportPage.tsx): the form now holds the latest server settings plus the operator's edits field by field. A field the operator didn't touch always shows the latest settings, so a save sends the server's current value for it.
- An edit back to its starting value, or to the current server value, r
[truncated]
```
#### Iteration 5
- truncated: true
Reviewer output:
```
1. **[P1] A refresh can pair a service key with the wrong receiver.** If an operator enters a key for receiver A and a refresh loads receiver B, the form keeps the typed key and adopts B’s URL. Save pairs them, and the next export sends A’s key to B. Bind a pending key edit to the receiver origin shown when it was entered and require re-entry if that origin changes. [UsageExportPage.tsx:228](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:228) · [settings.go:168](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/settings.go:168)

2. **[P2] An interval-only save can still re-enable an export if the disable happens after the last refresh.** The page polls only during a run and submits the entire settings snapshot. Two operators can open an enabled, idle export, then one disables it and the other saves an interval change. The second PUT writes `enabled: true` back. Apply only edited fields against the stored settings, or reject a stale settings revision. [UsageExportPage.tsx:271](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:271) · [UsageExportPage.tsx:297](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:297) · [settings.go:136](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/settings.go:136)

3. **[P3] A refresh that matches a local edit leaves that edit active.** I verified this with the page’s form updater in memory. Starting with export disabled, I enabled it locally, then applied two server responses reporting enabled and disabled in turn. The form still displayed enabled. Refresh should clear a field’s edit and baseline when the incoming value matches the edit, so subsequent changes reach the form. [UsageExportPage.tsx:228](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:228)

4. **[P3] A failed analytics read erases warnings from earlier successful reads.** Warning totals are calculated only after the entire read loop finishes. If the first hour contains invalid rows and the second read fails, the persisted summary reports one hour read and zero invalid rows. Preserve warnings from completed reads on the error and cancellation paths. [service.go:173](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:173) · [service.go:202](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:202)

5. **[P3] Expiry during upload can erase an invalid-row warning without counting its hour as expired.** Suppose the oldest hour has only invalid rows and the next hour spans many uploads. If both age out while the second hour is being sent, `dropExpired
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings with technical rigor.Still evaluating the six findings — reading the expiry/warning tests in the Go service before deciding on fixes.Decided on the backend approach for findings 4 and 5. Now reading the handler, model, repository and web API to plan the revision check for finding 2.Starting the backend changes: a settings revision for finding 2.Now the export() rework for findings 4 and 5: warnings come from every hour read, and expiry is computed from the mapped hours each request covers.Now update TestDropExpired and add tests for the new expiry/warning behaviour (finding 4 and 5 scenarios).Only one failure, an expected-view equality now missing the revision. Fixing it and adding revision tests.Backend tests pass. Formatting handler.go, then moving to the web page changes (findings 1, 2 client side, 3, 6).Adding the two new locale strings in all four locales (line 83 and 92 anchors are inside `usage_export`).Now the API client types.Now the page itself: key binding on refresh (1), revision + conflict handling (2), edit reconciliation on refresh (3), and the hour-turn refresh (6).Type error is only the test fixture missing `revision`. Updating the page tests: fixture, fixed fake clock for timer tests, and new tests per finding.Wrong vitest root; running through the web workspace's config.All new tests pass; two older tests assert the exact save body and just need the `revision` field.Type-check and lint are clean. Running the full web and Go suites.Web: 5854 + 266 pass; Go: no failures. Confirming the Go exit code with race on the touched packages, then checking whether the docs describe the PUT API.Docs need two small additions (stale-save refusal + typed-key discard, and the hourly status re-read). Checking the Chinese counterpart lines.Updating the plan's decision log with this round's changes.I fixed all six findings and haven't committed anything. All checks pass: web type-check, lint, the web and repo test suites, Go tests (including the race detector on the two changed packages), go vet, gofmt and prettier.

1. [P1] Typed key paired with the wrong receiver — valid, fixed. The page kept a key the operator typed while a refresh moved the shown receiver URL to another server, so a save would pair the key with that server. Now, when a refresh changes the shown receiver's scheme, host or port, the page drops the typed key (or a pending key removal) and asks for the key of the new address. A path-only change on the same server keeps the key, and so does a URL the operator typed themselves. I fixed this in the page, not on the server: the server cannot know which address the operator saw when typing the key. Tests cover all three cases.

2. [P2] An interval-only save re-enabling a disabled export — valid, fixed. The page sends the whole form, so a page that has not refreshed since another save writes the old values back.
- Settings now carry a revision number that goes up with every save. The page sends it back on save.
- The server refuses a save made on an older revision with 409 and code settings_changed.
- The page then re-reads the settings, keeps the operator's unsaved edits, and asks them to review and save again.
- A sav
[truncated]
```
#### Iteration 6
- truncated: true
Reviewer output:
```
1. **[P1] Undoing a receiver URL edit can still pair a typed key with the wrong receiver.** I verified this sequence in the form code. Start on receiver A, edit its path, and enter a key for A. A refresh reports receiver B while the local URL edit is active. Undoing the path edit then reveals B but retains A’s key. Save submits B, A’s key, and B’s current revision, so the server accepts the pairing. Apply the origin check when undoing an edit reveals a different server URL. [UsageExportPage.tsx:230](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:230)

2. **[P2] A pending key removal survives a refresh confirming the key is already gone.** If two operators remove the key, the first operator’s pending `clearKey` stays set after the second operator saves. The refresh hides the Undo button and leaves the key input disabled. If a replacement key is later saved and the page refreshes again, an unrelated settings save can clear that replacement using the current revision. Reconcile the pending removal when the server reports neither a configured nor an unreadable key. [UsageExportPage.tsx:198](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:198) · [UsageExportPage.tsx:501](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:501)

3. **[P2] An edit that matches the saved source after trimming can overwrite a later source change.** `followServer` compares raw strings, while Save trims the source. I verified that typing `cpa-east `, then receiving `cpa-east` and later `cpa-west` on refresh, leaves the next save sending `cpa-east` with the newest revision. An interval-only save can therefore switch the billing source back. Reconcile source edits using the same normalization as Save. [UsageExportPage.tsx:198](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:198) · [UsageExportPage.tsx:94](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:94)

4. **[P3] A failed analytics read can hide an hour of usage that expired during the run.** If a manual backfill reads valid usage from the oldest accepted hour and the next read fails after the UTC hour turns, the function returns before it marks expired hours. Nothing was uploaded, that first hour can no longer be sent, and the persisted summary reports `expired_hours: 0`. Account for already-read, unsent hours on the read-error and cancellation paths. [service.go:179](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:179) · [service.go:197](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:197)

5. **[P3] A refresh response crossing the UTC hour can postpone the expiry check for a full hour.** If the s
[truncated]
```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings rigorously.Checking the server's source/URL validation and the backend run loop before deciding on fixes.Frontend findings 1, 2, 3 and 5 look real so far. Now reading the backend run loop for finding 4.Now a regression test covering both the read-error and the cancellation paths:Confirming the new test fails without the fix (temporarily neutralizing the new branch):Backend fix verified: without it, both paths report `ExpiredHours:0`. Now the frontend. First, the shared helpers for normalized comparison and dropping a key edit:Now wire `keyStored` into `apply`, run the origin check in `update` when the operator's edit reveals a different server URL, and make the hour timer independent of `data`:Now the frontend regression tests, one per finding. Inserting them after the existing origin-change tests:All 32 pass. Now confirming each new test fails against its unfixed code path, using one temporary mutation per fix:Mutation 5 passed when it should have failed. Checking whether the substitution actually applied:All four frontend tests now fail without their fix. Running the full verification: web lint, type-check, prettier, the whole test suite, and backend vet/tests/lint.That locale is Chinese. Updating the English and Chinese docs to match the new behavior:Now appending this iteration's decisions to the plan log, in the same format earlier iterations used:I fixed all five Codex findings; none were dismissed and nothing was filed to the backlog. Changes are left uncommitted for the next review pass. Each fix has a regression test that fails when its fix is temporarily removed.

1. [P1] Undoing a receiver URL edit kept the typed key with the wrong receiver – fixed. Codex's sequence is right. editField drops an edit that returns to its base value, so the field then shows the latest server URL (receiver B). The origin check only ran in followServer, so A's key stayed and was saved with B. I moved the origin check into a shared helper, dropKeyEditIfReceiverMoved (UsageExportPage.tsx). followServer uses it, and update() now runs it after any receiverUrl edit. It compares the origin the operator typed with the origin the field shows afterwards, so the key is only dropped when the field jumps to a different server URL. A URL the operator typed still keeps their key (the existing test for that still passes). New test: "discards a typed key when undoing an address edit shows another receiver".

2. [P2] A pending key removal survived a refresh showing the key was already gone – fixed. The server form always has clearKey false, so the edit stayed, the Undo button disappeared (keyStored false), and the key input stayed disabled. apply() now passes keyStored (configured or unreadable) to followServer, which ends the pending removal when no key is stored. It shows no notice, because the removal has in effect happened. New test: "ends a pending key removal once a refresh reports no stored key". It also checks that a key saved later is not cleared by an unrelated interval save.

3. [P2] Source edits were compared untrimmed while Save trims them – fixed. A new sameValue() helper compares receiverUrl and source trimmed, in both followServer and editFi
[truncated]
```
#### Iteration 7
- truncated: true
Reviewer output:
```
The five fixes address the scenarios from the previous review. I found four remaining issues.

1. **[P2] An unrelated save can restore an old billing endpoint.** I verified that a local URL edit ending in `/v1/` stays active after a refresh reports the server-normalized `/v1`. If another operator then moves the receiver to `/v2` on the same origin, saving an interval change sends `/v1/` with the latest revision. The server accepts it and resumes exporting to `/v1`. Compare canonical URLs when reconciling a refresh while preserving the raw text during typing. The same comparison issue affects intervals: I verified that `05` stays active after the server reports `5` and later overwrites `20`. [UsageExportPage.tsx:189](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:189) · [UsageExportPage.tsx:224](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:224)

2. **[P3] Cancelling an upload retry can hide an expired hour of usage.** If the receiver returns `429` for the oldest accepted hour, the UTC hour turns during the retry wait, and shutdown cancels that wait, the upload exits before preparing another attempt. The summary uses the cutoff from before the `429` and records `expired_hours: 0`. The receiver rejected the upload, and the hour can no longer be sent. On failure, check the remaining unacknowledged hours against the cutoff at run completion. [service.go:265](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:265) · [client.go:443](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:443)

3. **[P3] The capped-run log can recommend a start hour the API rejects.** When the receiver cursor is over 400 days old, the panel correctly advances `backfill_from` to the oldest accepted hour. The run log still instructs the operator to backfill from the original `first_skipped_bucket`, and the status API still exposes that expired value as a manual start. Following the log returns `from_too_old`. Use the clamped hour in the recovery instruction and apply the expiry check to the public `first_skipped_bucket`. [service.go:104](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/service.go:104) · [status.go:43](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/status.go:43)

4. **[P3] An impossible `rowsChanged` count passes acknowledgement validation.** A checkpoint-only upload can acknowledge zero rows received and one row changed, and the exporter records a successful run with more rows changed than sent. The receiver defines `rowsChanged` as uploaded rows it inserted or updated. Validate `rowsChanged <= rowsReceived` before adding the count to the summary. [client.go:352](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-
[truncated]
```
Evaluator response:
```
I'll use the receiving-code-review skill to evaluate these findings with technical rigor.Let me read the relevant code and the plan.Status: I've read the four flagged locations and the plan. All four look like real defects so far. Now I'm checking the rest of the page and the server settings to decide on fixes.Still evaluating: all four findings check out against the code. I'm finding the existing tests to model new ones on before making the fixes.Now I'll make the server fixes. First, finding 4 (impossible rowsChanged):Now findings 2 and 3 in service.go: the failure-time expiry check and the clamped skipped hour.Now the tests for findings 2 and 3, placed next to the related existing tests.Server tests pass. Quick mutation check that the new tests actually catch the old behavior:Now the page changes: shared interval parsing, a canonical receiver form, and the "rewrote the old value" rule in `followServer`.Now page tests for the address and interval cases, including a check that a mid-typing trailing slash isn't snapped away:Web tests, type check, lint and prettier are all clean. Mutation check for the page rule:Both new page tests fail without the rule, and the file is restored. Now the full backend suite and linter:golangci-lint flags one errcheck issue in client.go. It predates this iteration but is in this branch's code, so I'll fix it. Checking how the rest of the repo handles it:The repo has no golangci-lint config and its CI doesn't run it; `go vet` passes. The hit is in this branch's own file, though, and the fix is trivial, so I'll make it:gofmt and golangci-lint both report hits beyond the usage-export code. Checking whether any of them are in files this branch touched:Every Go file this branch touched is gofmt-clean. The remaining hits are in files the branch never touched. Checking which linters the project actually runs:Everything passes: race tests, the Go suite, type-check, ESLint, and 5860 + 266 web/repo tests. Checking whether the user docs describe any behavior I changed:Now the plan's decision log entry recording these changes:Docs changed, so I'll run the repo doc-integrity tests and the docs build:All four findings were real, and I fixed each one. Every fix has a new test that fails when the fix is disabled. Nothing is committed and nothing went to the backlog, so there is no signal this round.

1. [P2] An unrelated save could write back an old endpoint (UsageExportPage.tsx): valid.
- I reproduced it from the code. The refresh comparison only trimmed spaces, so "/v1/" and "05" never counted as matching the server's "/v1" and "5". After another operator moved the receiver to "/v2", an interval save sent "/v1/" again with the latest revision.
- I didn't switch the refresh comparison to canonical values outright, because that breaks typing. A field reading "https://billing.example.com/" would snap back to "https://billing.example.com" whenever a 2 s poll landed mid-word.
- The fix adds two helpers. savedReceiver mirrors the server's normalizeReceiverBaseURL: lowercase scheme and host, no default port, no trailing slashes; anything with credentials or that doesn't parse is compared as typed. savesSame compares the address that way and the interval through the same intervalToSave that toSet
[truncated]
```
#### Iteration 8
- truncated: true
Reviewer output:
```
The three backend fixes address the previous findings. The page also handles the reported trailing-slash and `05` refresh cases. I found two remaining ways an unrelated save can restore stale settings, plus one documentation mismatch.

1. **[P2] A receiver URL with a Unicode path can still overwrite a newer endpoint.** Go stores `/café` as `/caf%C3%A9`, while `savedReceiver` compares the path as typed. I verified that after refreshes report `/caf%C3%A9` and then `/v2`, changing only the interval submits `/café` with the latest revision. The server accepts the save and restores the old billing endpoint. The comparison needs to match Go’s path escaping while preserving the text in the input. [UsageExportPage.tsx:209](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:209) · [client.go:123](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:123)

2. **[P2] Undoing an interval edit after a refresh can restore the old schedule.** With `5` stored, enter `05`, change it to `45`, let a refresh report `20`, then undo the last edit back to `05`. `editField` compares `05` with the original `5` as text and keeps the edit. I verified that a subsequent source-only save sends `interval_minutes: 5` with the current revision. When the server value has changed during editing, undo needs to compare the value that Save would send with the original setting. [UsageExportPage.tsx:283](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:283)

3. **[P3] The operations guide omits the manual-run exception for a malformed cursor.** Both guides say the receiver must return an hour or `null`. With an explicit start hour, the planner deliberately accepts a malformed cursor string and sends usage without advancing the cursor. A manual run can therefore succeed while scheduled runs continue to fail on the same response. [English guide:77](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/docs/en/operations/usage-export.md:77) · [Chinese guide:77](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/docs/operations/usage-export.md:77) · [window_test.go:231](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window_test.go:231)

```
Evaluator response:
```
Using receiving-code-review to evaluate the Codex findings. Let me read the relevant code.Status: all three findings check out against the code and the plan. Fixing them now: Go-style path escaping in savedReceiver, undo-to-base in editField when the server moved, and the docs exception.Now the savedReceiver fix (finding 1).Now let me cross-check the JS emulation against real Go output on a set of tricky paths.Go output captured. Now the same inputs through the JS emulation:Every address Go accepts maps identically; refused ones stay as typed. Now finding 2, the undo rule in editField:Now regression tests for both cases, modeled on the existing trailing-slash and `05` tests:Passing. Now confirming the new tests actually catch the bugs by temporarily disabling each fix:Both new tests fail without the fixes and pass with them; file restored. Now finding 3, the docs:Checking that the service doesn't use the cursor elsewhere in a way that contradicts the doc text:Docs are accurate: the cursor only feeds planBuckets and keepCursor. Now the full verification: lint, type-check, prettier, web tests, and the Go package tests.As expected, no-control-regex flags the control-character check. Replacing it with a char-code test:Web side is clean: lint, types, prettier, and all 5862 tests pass. A quick Go package run too, though no Go code changed this iteration:All three findings were real, and all three are fixed. Nothing is committed and I'm not emitting the done signal.

1. [P2] Unicode receiver path: valid, fixed.
I confirmed the mismatch with a small Go program. normalizeReceiverBaseURL rebuilds the address as url.URL{Path, RawPath}.String(). Go keeps a typed path only if every character may appear unescaped; otherwise it escapes the decoded path byte by byte. So /café is stored as /caf%C3%A9, but savedReceiver kept the path exactly as typed. The rule that drops an edit once the server moves therefore never matched, and a Save that only changed the interval wrote the old address back over /v2.
- Fix in UsageExportPage.tsx: a new goEscapedPath copies Go's escaping. If the path uses only characters Go leaves alone (including %XX sequences), it stays as typed. Otherwise it is decoded and every byte outside letters, digits and -_.~$&+,/:;=@ is percent-encoded in upper case. A stray %, a query, a fragment or any control character counts as refused, and the address is compared as typed, as before. It only affects the comparison; the input field still shows exactly what was typed.
- I ran 18 tricky addresses through real Go and through the JS version. They include café, mixed-case %xx, |[], quotes, backslash, ^{}, CJK text, a partly encoded path, and the set of reserved characters Go allows. Every address Go accepts produced the same result.
- Hosts were already handled correctly. The browser converts both a Unicode host and Go's percent-escaped form of it to the same punycode, so the comparison still matches.

2. [P2] Undoing an interval edit after a refresh: valid, fixed.
editField compared an undo with the original value as text, so 05 never counted as a return to 5. The fix: once a refresh has moved the setting away from what the field showed before the edit, an edit that would save as that old value counts as an u
[truncated]
```
#### Iteration 9
- truncated: true
Reviewer output:
```
The three reported cases are fixed. The page follows a newer receiver after a `/café` edit, undoing `05` follows the refreshed interval, and both operations guides explain the manual-run exception. Three findings remain.

1. **[P2] A refresh can pair a typed service key with a different billing host.** Go lowercases `İ.example` to `i.example`, while the browser maps it to `xn--i-9bb.example`. I verified that with `xn--i-9bb.example/v1` initially stored, entering `İ.example/v1` and a key, then refreshing after another operator changes the stored path to `/v2`, discards the typed address but keeps the key. Save then submits that key for `xn--i-9bb.example/v2`. Both the address comparison and the decision to retain the key need to use the server’s hostname rules. [UsageExportPage.tsx:184](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:184) · [client.go:104](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:104)

2. **[P2] A trailing-slash edit can restore a stale endpoint on scoped IPv6 receivers.** Go accepts `https://[fe80::1%25en0]/v1/` and stores it ending in `/v1`. The browser URL parser rejects the scoped host, so `savedReceiver` falls back to the original text. I verified that after a refresh reports `/v2`, changing only the interval still submits `/v1/` with the current revision. The server accepts that save and restores `/v1`. [UsageExportPage.tsx:250](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:250)

3. **[P2] A malformed UTC offset can acknowledge a checkpoint.** Go’s `time.Parse` accepts the invalid offset `+00:60` and normalizes it to `+01:00`. As a result, `cursorReaches` accepts `2026-11-29T13:00:00+00:60` as confirmation of a `12:00Z` checkpoint. The same parser lets a scheduled run proceed on that malformed cursor. Validate the offset’s minute component before using the parsed hour for either decision. [window.go:51](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:51) · [client.go:374](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:374)

```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate Codex's findings with technical rigor.Status: I've read all three findings' code paths; now checking the plan for receiver URL design intent and confirming Go's actual behavior on the reported inputs before deciding fixes.Now the offset fix in `parseHourBucket`:Now tests. Window and normalize tables first:Go tests pass. `gofmt -l` lists several files this branch never touched, so I'm checking whether they're pre-existing:Now panel tests for both scenarios. Checking test helpers first:I'll add the two regression tests right after the `/café` test:Recording the decision in the plan's log, next to the earlier external-review entries:Now the full verification: all Go tests with race, plus web lint, type-check and the full web and repo suites.The Go run printed no failure lines, but zsh doesn't populate `PIPESTATUS`, so I'm confirming the exit code directly:I fixed all three findings, which are uncommitted for the next review pass. All three reproduced on Go 1.26.5. Nothing was dismissed or filed to the backlog.

Finding 1 (İ.example pairs a typed key with another host) - fixed. This was also a server bug: strings.ToLower turns U+0130 into a plain "i", so saving https://İ.example/v1 would have stored https://i.example/v1 and sent the key to a different host than the one typed.
- Server (client.go, normalizeReceiverBaseURL): a host name must now match ^[A-Za-z0-9._-]+$, or be an IP literal without a zone. Otherwise the new ErrReceiverURLHost is returned, which surfaces as receiver_url_invalid. Non-ASCII names, percent-encoded names, the Kelvin sign, "<" and similar characters are refused. Internationalized domains must be entered in their xn-- form.
- Panel (UsageExportPage.tsx): savedReceiver and receiverOrigin no longer use the browser's URL parser. A new canonicalReceiver function rebuilds the server's canonical form for exactly that grammar: lowercase scheme and host, the port as a number with the default dropped, Go's path escaping, and trailing slashes trimmed. Anything else stays as typed. In the reported scenario the typed İ.example edit is now not taken for the stored host, so the edit and its key stay together and the save is refused, instead of the key silently moving to xn--i-9bb.example/v2.

Finding 2 (a trailing-slash edit restores a stale scoped-IPv6 endpoint) - fixed by the same change. Zone IDs are refused on the server, so a stored https://[fe80::1%25en0]/v1 can no longer exist. I fixed the whole class rather than only zones: the browser also rewrites addresses the server keeps as typed, for example it shortens [2001:db8:0:0::1] to [2001:db8::1]. Since the panel now derives the canonical form itself, a slash-only edit is recognised and follows the refreshed /v2. The server also stores the port as a plain number now (:0443 becomes the default port, :08443 becomes :8443), which the panel reproduces.

Finding 3 (+00:60 acknowledges a checkpoint) - fixed in window.go. parseHourBucket now uses a new validOffset check that requires the offset hour to be under 24 and the minute under 60. This replaces the old range check, which allowed +00:60. Because cursorReaches, planBuckets, the state validation and the status code all go through parseHourBu
[truncated]
```
#### Iteration 10
- truncated: true
Reviewer output:
```
The three previous findings are fixed, including the `İ.example` key mismatch, the scoped-IPv6 refresh case, and the `+00:60` checkpoint acknowledgement. Three findings remain.

1. **[P2] An explicit upload failure can still count as success.** Go matches JSON struct fields case-insensitively. If a 200 response contains `"success": false` followed by `"Success": true`, the second field overwrites the first. With matching counts, source, and checkpoint, the exporter records the upload as delivered. Read acknowledgement fields by their exact contract names so an unrelated field cannot override `success`. [client.go:356](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:356)

2. **[P2] A timestamp between hours can acknowledge a checkpoint.** Go truncates fractional seconds after nine digits, so `2026-11-29T12:00:00.0000000001Z` passes the hour-alignment check and acknowledges `12:00Z`. The parser also accepts a single-digit hour such as `T9:00:00Z`. Both forms reach scheduled planning through the same helper. Validate the hour spelling and all fractional digits before relying on the parsed time. [window.go:53](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/window.go:53) · [client.go:392](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:392)

3. **[P3] Pasted whitespace can restore an old receiver path after a refresh.** I verified that appending U+0085 to `/v1` makes the panel compare it as `/v1%C2%85`, while Go’s `strings.TrimSpace` removes that character. When a refresh reports `/v2`, the panel retains the edit. Saving an unrelated interval change then submits the current revision and restores `/v1`. Apply the server’s whitespace rules when comparing receiver edits. [UsageExportPage.tsx:247](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/web/src/features/system/UsageExportPage.tsx:247) · [client.go:97](/Users/echeg/Projects/CPA/CPA-Manager-Plus/.loopai/worktrees/usage-export-to-external-billing/apps/manager-server/internal/service/usageexport/client.go:97)

```
Evaluator response:
```
Using superpowers:receiving-code-review to evaluate the Codex findings with technical rigor.Let me read the code at each reported location.Let me empirically verify findings 1 and 2 with a scratch Go program.Both Go behaviors reproduce. Now let me look at the other JSON decode sites in client.go, since the case-folding issue likely applies to the state answer and error bodies too.Finding 1 also applies to the state answer (source, latestBucket) and to the 503 error body (retryable), so I'll fix all three decode sites together. Now finding 3: the page's receiver comparison.The page compares receiver/source edits after JS trim(), while Save's value is then trimmed again by Go's strings.TrimSpace. Let me check exactly which server fields are trimmed and how.Now I'll add failing tests first (TDD) for the Go findings, then implement.The single-digit-hour case uses its own checkpoint, so the assertion must use tc.checkpoint.Window parsing passes. Now finding 1 in client.go: decode receiver answers by exact member names.The usageexport package passes. gofmt lists some unrelated files; let me check whether that's a real pre-existing lint failure or a toolchain difference.The two remaining trim() calls are the interval (sent as a number, never Go-trimmed) and the manual-run hour input, so they stay. Now run the page tests, type-check and lint.Type-check, lint, go vet and the full Go suite are clean. Let me run the full web suite and the race detector on the changed Go package.All green: 5867 web tests, the full Go suite, and the race detector. Last step: record these decisions in the plan's decision log, as earlier review rounds did.I fixed all three findings. Nothing is committed and I'm not emitting the done signal, so Codex can re-check the fixes.

1. [P2] A case-variant field could overwrite "success" (client.go). Fixed. I reproduced it: Go's encoding/json matches field names regardless of case, so {"success":false,"Success":true} decoded as success true. The same flaw affected two other places: the state answer's source and latestBucket, and the "retryable" flag on a 503. A {"retryable":false,"Retryable":true} answer was retried even though the receiver had said not to. A new helper, decodeMembers, reads each answer into a map keyed by exact names and decodes only the contract's members. All three places now use it. Type errors, such as a fractional rowsReceived, still fail as an unreadable body. If a name appears twice, the last value wins, which matches what the Node receiver does.

2. [P2] Timestamps between hours could acknowledge a checkpoint (window.go). Fixed. I confirmed that time.Parse accepts "T9:00:00Z", drops fraction digits past the ninth (so 12:00:00.0000000001Z reads as 12:00Z), and also accepts a comma before the fraction. parseHourBucket now checks the spelling against a strict pattern before parsing:
- every field has two ASCII digits and minutes are required
- seconds are optional, and a fraction may only contain zeros, since an hour start has no other
- the ending is Z or a ±hh:mm offset below 24:00

The offset check is now part of that pattern, so the separate validOffset helper is gone. Every caller (scheduled planning, cursorReaches, status, schedule) goes through this one helper, so a
[truncated]
```

## Validation
- none
- duration_ms: 0
- runs: 0