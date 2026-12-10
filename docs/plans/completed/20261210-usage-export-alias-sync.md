# Sync client key aliases to the usage export receiver

## Overview
- The built-in usage export (`apps/manager-server/internal/service/usageexport`, merged in `2b4ce55f3`) uploads hourly per-key usage to a receiver. The standalone exporter it replaced has since learned to also send the client key aliases (the names shown instead of masked keys), so the receiver can label keys. Without this plan, moving to the built-in export silently stops alias updates on the receiver.
- This plan adds an **alias sync** step to every export run: after the usage uploads, Manager Server reads its alias table, removes anything that could be a credential, and sends the complete alias snapshot of its source to the receiver's separate alias endpoint with the same service key.
- The alias step is best effort and isolated: its failure never changes the usage run's outcome, `last_error`, `last_success_at`, the receiver cursor or the backfill state. It has its own status field (`alias_sync`) shown on the Usage export page.
- Naming stays neutral in this public repository: "receiver", "alias sync"; examples use `https://receiver.example`. No receiver product, host or organization is named in code, tests, fixtures, docs or commit messages.

## Decisions
- **Context**: the receiver contract is fixed (see Technical Details). Its alias body is a complete per-source snapshot, so a wrong or partial body deletes names on the receiver, and an alias that is really a pasted key would leak a credential. The open points were which aliases to send, where the raw key list comes from, how the step fits the run, and how it reports.
- **Direction (owner's answers)**:
  - export aliases for ALL keys, like usage (the export has no per-key allowlist; a separate unexecuted plan with an allowlist was dropped because this export already shipped without one);
  - alias sync runs after the usage uploads of a run, with its own error handling and status;
  - a credential filter runs before sending, even though the receiver repeats it; it includes "equals or contains a configured raw client key", so the raw key list is read from CPA;
  - `otherKeyHashes` carries the hashes of keys the sender knows but sends no alias for;
  - aliases are read in-process from the store behind `GET /v0/management/api-key-aliases`.
- **Chosen approach**:
  - *Which aliases*: every row of the local alias table that passes the filter, including aliases of keys no longer configured (the receiver keeps their usage history, and usage export also sends every key hash it saw). The snapshot is the receiver's whole picture of this source.
  - *otherKeyHashes*: the hashes of filtered-out alias rows plus the hashes of configured client keys without an alias row, minus sent hashes; sorted, deduplicated, capped at 2000 (the cap keeps the first 2000 in sorted order; it is a hint, so truncation is safe).
  - *Raw key list*: a new strict `cpa.FetchClientKeys` (one JSON object with a present, non-null `api-keys` array of strings; anything else is an error) behind the setup from `managerconfig.Service.ResolveSetup`. A missing setup, a CPA error or a malformed answer means **no snapshot is sent** (`skipped` / `client_keys_unavailable`): sending without the filter is never an option. An explicitly empty `api-keys` array is valid. The existing lenient `cpa.FetchAPIKeys` (model price discovery) is left as it is.
  - *Too many aliases*: more than 1000 sendable aliases, or a body over 1 MiB, sends nothing (a partial snapshot would delete the rest on the receiver): `skipped` / `too_many_aliases` or `body_too_large`.
  - *When it runs*: in `runOnce` after `export` returns, whatever the usage outcome. `syncAliases` builds its own receiver client with `newReceiverClient(settings.ReceiverBaseURL, settings.ServiceKey, settings.Source, s.httpClient)` and sets `client.sleep = s.sleep`, `client.now = s.now`; when that fails, when the run's context is done, when the alias sources are not set, or when the run's state request failed (the only check that the URL is the receiver, found in review), the sync does not run and the previous `alias_sync` is kept. A manual run syncs aliases too.
  - *HTTP*: a new `putAliases` on the existing `receiverClient`, reusing `call` (same timeout, redirect refusal, and the shared 429 / retryable-503 retries, so the alias step can lengthen a run by up to about 5 minutes and `last_finished_at` includes it). Its errors are reduced to a code; `call`'s error text, which can carry the receiver's `error`/`details` (`client.go:482-487`), is never returned, logged or stored, because it could echo an alias or a hash.
  - *Outcome*: `stale: true` → `stale`; otherwise `rejected > 0` → `warning` / `aliases_rejected`; otherwise `ok`.
  - *Status*: `alias_sync` in the stored state, written by `recordRun` together with the usage status. It carries an outcome, a code, a time, counts, and the normalized receiver base URL and source it was sent to (neither is a secret); it never carries an alias or a hash. `recordRun` drops the alias result when the stored receiver or source changed while the run was sending (as `receiverStillConfigured` already does for the backfill), and `Status` reports `alias_sync: null` when the stored one belongs to another receiver or source than the current settings.
  - *Wiring*: `New(store, analytics)` keeps its signature; a setter `WithAliasSync(aliases aliasSource, clientKeys func(context.Context) ([]string, error)) *Service` is called from `internal/app/context.go`. Without it, no alias sync runs, so existing callers and tests keep their behaviour.
  - *Logging*: one line per sync with outcome, code and counts. `stale` is logged as a normal outcome, not a failure.
- **Alternatives not taken** (decided from the code, not judged by the owner; open to critique):
  - a setting to turn alias sync off (YAGNI; the receiver already received aliases from the standalone exporter; can be added later);
  - only aliases of currently configured keys (would delete names of retired keys whose usage the receiver still shows);
  - running alias sync only after a successful usage run (alias freshness does not depend on usage hours; an auth failure simply fails both);
  - its own schedule or a hash of the last snapshot to skip unchanged sends (one small PUT per run is cheap; the receiver orders snapshots by `generatedAt`);
  - keeping the receiver's error text in the alias status (privacy, see above);
  - reading aliases over HTTP from Manager Server's own API;
  - tightening the shared `cpa.FetchAPIKeys` instead of adding a strict variant (would change model price discovery);
  - fewer retries for the alias PUT (one shared policy is simpler; the delay only moves `last_finished_at`).
- **Verified facts**:
  - Run flow: `runOnce` (`internal/service/usageexport/service.go:89`) calls `export` (`:130`), logs one summary line, then `recordRun` (`:403`) writes the status once under `settingsMu`. `export` builds its client internally (`:133-139`) and only returns a wrapped error when that fails, so `runOnce` cannot reuse it.
  - `New(store, analytics)` (`service.go:70`) is called at `internal/app/context.go:189` (with `st.Settings`), `service_test.go:207,760,1265,1692`, `schedule_test.go:571,628` and `internal/http/controller/usageexport/handler_test.go:97,451`.
  - Receiver client: `call` (`client.go:446`) does the retry policy and returns `*ReceiverError{Status}` (`client.go:167`); a 2xx with an unreadable body fails with that 2xx status (`:460-461`); transport failures carry `errRedirectRefused`, `context.DeadlineExceeded` or the run's `ctx.Err()` as cause (`:535-545`), so a cancelled run can also look like a deadline and must be checked first. `decodeMembers` (`:394`) decodes an answer by exact member names; `sanitizeError` (`:149`) redacts the service key. `receiverPath` is `/api/service/gateway-usage` (`:24`).
  - Status: `storedState` (`status.go:56`) is the persisted status; `Status` (`status.go:201`) flattens it into `GET /usage-service/usage-export` (`schedule.go:199`, `internal/http/controller/usageexport/handler.go:69`); `loadState` tolerates an unreadable blob. `SaveSettings` (`schedule.go:173`) does not touch the stored state.
  - Receiver identity: `sameReceiver` (`service.go:457`) compares normalized base URL and source; `receiverStillConfigured` (`service.go:442`) uses it at record time.
  - Aliases: `model.APIKeyAlias{APIKeyHash, Alias, UpdatedAtMS}` (`internal/model/api_key_alias.go`); `(*store.Store).LoadAPIKeyAliases` (`internal/store/store.go:316`, `store.APIKeyAlias` is an alias of the model type, `store.go:57`) → `LoadAll` (`internal/repository/apikeyalias/repository.go:27`), which returns `[]` for an empty table. `api_key_hash` is the primary key (`internal/repository/sqlite/migrate.go:776`), so rows are unique by hash. Stored aliases are trimmed with Go's `TrimSpace`, at most 120 **runes**, with a lowercase 64-hex hash (`repository.go:166-184`); old rows are not re-checked.
  - Raw client keys: `cpa.FetchAPIKeys` (`internal/service/cpa/client.go:198`) reads `GET /v0/management/api-keys` with a 30 s client, but accepts `{}`, `null` and `{"api-keys": null}` as an empty list (`:218-238`). Checked on the live v8 CPA on 2026-12-10: `/v0/management/api-keys` answers 200 with all 11 keys (`/v8/management/api-keys` is 404). `managerconfig.Service.ResolveSetup` (`internal/service/managerconfig/service.go:181`) returns `(store.Setup, bool, error)`; the setup carries `CPAUpstreamURL` and `ManagementKey`. `managerConfigService` is a local variable at `context.go:148`. The `cpa` package imports no service package, so `usageexport` may import it.
  - Credential detector: `usage.ContainsCredential` (`internal/usage/persistence_security.go:467`) with `strongTokenRegex` (`:63`) already recognizes `sk-proj-`, `sk-ant-`, `sk-` (24+ alphanumerics), `ghp_`, `AIza`, `cpamp_` and other formats.
  - Key hash: lowercase hex SHA-256 of the trimmed key (`internal/usage/event.go:1317`).
  - The receiver measures string lengths in UTF-16 code units (JavaScript); `mapping.go:70-88` already shortens model ids by UTF-16 units for the same reason. An alias of 120 runes can exceed 120 UTF-16 units (astral characters), and one such alias makes the strict receiver reject the whole snapshot. JavaScript `trim()` also removes U+FEFF and other characters Go's `strings.TrimSpace` keeps.
  - Tests: the service test receiver `fakeReceiver` answers 404 and calls `t.Errorf` for any path but `receiverPath` (`service_test.go:137-141`); the controller test receiver in `handler_test.go` treats every non-GET as a usage upload. `httpapi/usage_export_test.go` only checks auth and route registration; round-trip tests with a real store live in `internal/http/controller/usageexport/handler_test.go`.
  - Web: `UsageExportStatus` (`apps/web/src/features/system/usageExportApi.ts:38`), the status block of `UsageExportPage.tsx` (`:750-785`), tests `UsageExportPage.test.tsx`, `usageExportApi.test.ts`, and the locale parity test `usageExportLocales.test.ts`; locales in `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json` under `usage_export`.
  - Root scripts: `npm run test` (web + repo checks), `npm run lint`, `npm run type-check`, `npm run test:repo` (`package.json:37-42`).
  - Docs: `apps/docs/en/operations/usage-export.md` and `apps/docs/operations/usage-export.md` ("What Is Sent And To Whom" says nothing else leaves Manager Server); `README.md:122` and `README_CN.md` mention the export.

## Context (from discovery)
- Files/components involved:
  - `apps/manager-server/internal/service/usageexport/` (`service.go`, `client.go`, `status.go`, new `aliases.go`, new `clientkeys.go`, tests `service_test.go`, `client_test.go`, new `aliases_test.go`, `clientkeys_test.go`)
  - `apps/manager-server/internal/service/cpa/client.go` (new `FetchClientKeys`) and its test
  - `apps/manager-server/internal/app/context.go` (wiring), `internal/http/controller/usageexport/handler_test.go`
  - `apps/web/src/features/system/usageExportApi.ts`, `UsageExportPage.tsx`, their tests, four locale files
  - `apps/docs/{,en/}operations/usage-export.md`, `README.md`, `README_CN.md`
- Related patterns: test doubles for the settings store and analytics in `service_test.go`; `httptest` receivers in `client_test.go`; one-line `[usage-export]` logs; `receiverStillConfigured` for receiver identity.
- Dependencies: none new.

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
- Run tests after each change (`go test ./...` in `apps/manager-server`; `npm run test` at the repo root for web and repo checks)
- Maintain backward compatibility: the settings format does not change; the status gains one optional field; `New` keeps its signature

## Testing Strategy
- **Unit tests**: required for every task (see Development Approach above)
- **E2E tests**: the project has no browser e2e suite for this page; the web page is covered by its component tests

## Progress Tracking
- Mark completed items with `[x]` immediately when done
- Add newly discovered tasks with ➕ prefix
- Document issues/blockers with ⚠️ prefix
- Update plan if implementation deviates from original scope
- Keep plan in sync with actual work done

## What Goes Where
- **Implementation Steps** (`[ ]` checkboxes): tasks achievable within this codebase - code changes, tests, documentation updates
- **Post-Completion** (no checkboxes): items requiring external action - manual testing, changes in consuming projects, deployment configs, third-party verifications

## Decision Log
- 2026-12-10 grill: **accepted** - Task 6 (orchestration) builds its own receiver client with the service's `sleep`/`now` and decides "did not run" itself instead of reading `export`'s error - decided by grill: `export` builds the client internally and only returns a wrapped error (`service.go:133-139`)
- 2026-12-10 grill: **accepted** - `New` keeps its signature; alias sync is enabled by a `WithAliasSync` setter called in `context.go`, and the fake receivers learn the alias path (Task 6) - decided by grill: `New` has eight callers in three test files plus `context.go:189`, and `fakeReceiver` fails any unknown path (`service_test.go:137-141`)
- 2026-12-10 grill: **accepted** - the alias source is `*store.Store` (`LoadAPIKeyAliases`), not `st.Settings` (Decisions, Task 6) - decided by grill: `context.go:189` passes `st.Settings`; `LoadAPIKeyAliases` lives on `*store.Store` (`store.go:316`)
- 2026-12-10 grill: **accepted** - the old Task 4 (HTTP exposure) is folded into the status task (Task 4) and its test moves to `internal/http/controller/usageexport/handler_test.go` - decided by grill: `httpapi/usage_export_test.go` has no seeded store; the controller tests do
- 2026-12-10 grill: **accepted** - `putAliases` returns a code, never `call`'s error text; mapping order ctx → redirect → timeout → 2xx (`invalid_response`) → status table → `network`; tests for unreadable 2xx, timeout, redirect, closed server and cancellation added (Task 3) - decided by grill: `call` embeds receiver `details` (`client.go:482-487`), a 2xx with an unreadable body carries a 2xx status (`:460-461`), cancellation can surface as a deadline (`:535-545`)
- 2026-12-10 grill: **accepted** - Decisions record that the shared 429/503 retries can lengthen a run by ~5 minutes and `last_finished_at` includes the alias step - decided by grill: `maxRetries`/`maxRetryAfter` (`client.go:29-32`) and the running guard (`schedule.go:126-132`)
- 2026-12-10 grill: **accepted** - Task 1 drops the duplicate-hash handling (rows are unique) and uses one `filtered` count with "invalid checks first, then credential checks, each row counted once" - decided by grill: `api_key_hash text primary key` (`migrate.go:776`); the status and log only show one count
- 2026-12-10 grill: **accepted** - the credential filter also applies `usage.ContainsCredential` in addition to the owner's rules (Task 1) - decided by grill: the existing detector (`persistence_security.go:63,467`) covers formats the `sk-` rule misses
- 2026-12-10 grill: **accepted** - the raw key list comes from a new strict `cpa.FetchClientKeys` behind a tested `ClientKeysFromSetup` adapter (new Task 2); malformed CPA answers mean `client_keys_unavailable`, an explicit empty array is valid - decided by grill: `FetchAPIKeys` accepts `{}`, `null` and `{"api-keys": null}` as an empty list (`cpa/client.go:218-238`), which would silently disable the "contains a configured key" rule
- 2026-12-10 grill: **accepted** - outcome precedence `stale` → `aliases_rejected` warning (rejected > 0) → `ok` (Decisions, Tasks 3, 6, 7) - decided by grill: the contract returns `rejected`, and the plan had no outcome for a 200 with rejected aliases
- 2026-12-10 grill: **accepted** - `alias_sync` records the receiver base URL and source; `recordRun` drops a result whose receiver changed during the run, and `Status` hides a stored result of another receiver (Task 4) - decided by grill: the usage backfill already guards the same race (`receiverStillConfigured`, `sameReceiver` in `service.go`), and `SaveSettings` does not touch the status (`schedule.go:173`)
- 2026-12-10 grill: **accepted** - status codes reduced to `not_supported`, `unavailable`, `http_<status>`, `invalid_response`, `redirect`, `timeout`, `network`, `aliases_rejected` plus the skipped codes; Task 7 names the localized keys and a generic fallback - decided by grill: `ReceiverError.Status` already carries the status, so per-status names add strings without new information
- 2026-12-10 grill: **accepted** - the old Task 3 is split into status (Task 4), client keys (Task 2) and orchestration with wiring (Task 6); Task 6 adds request-order, unconfigured-receiver, runOnce-return and cancel-during-PUT tests - decided by grill: the old task touched five functions and two packages, with no gate between them
- 2026-12-10 grill: **accepted** - Task 3 adds the 1000/1001 and 1 MiB boundary tests and the cancellation contract; Task 1 adds uppercase-hash, U+FEFF inside/edge and count-invariant tests - decided by grill: the plan described these behaviours without tests
- 2026-12-10 grill: **accepted** - Task 8 names the exact commands (`npm run lint`, `npm run type-check`, `gofmt -l`, `go tool cover`) and a concrete naming search; Task 9 checks the docs list every status code - decided by grill: scripts at `package.json:37-42`; `test:repo` checks page parity only

## Implementation Steps

### Task 1: Build the alias snapshot with the credential filter
- [x] create `internal/service/usageexport/aliases.go` with `buildAliasSnapshot(aliases []appmodel.APIKeyAlias, rawKeys []string) aliasSnapshot`: `aliasSnapshot` holds the sendable entries (`keyHash`, `alias`, `updatedAtMs`), `otherKeyHashes`, and one `Filtered int`; no alias text or hash goes into any error or count label
- [x] invalid checks first: lowercase the hash; trim the alias with the JavaScript `trim()` character set (WhiteSpace and LineTerminator, including U+FEFF); drop a row with a hash that is not 64 lowercase hex, an empty alias, more than 120 UTF-16 code units, or `updatedAtMs <= 0`
- [x] then credential checks: drop an alias that equals or contains any trimmed raw client key, whose SHA-256 (of the trimmed alias) equals any known hash (configured keys' hashes plus alias rows' hashes), for which `usage.ContainsCredential` is true, that matches `sk-[A-Za-z0-9_-]{20,}`, or that contains a run of 32 or more `[A-Za-z0-9_-]`; every dropped row counts once in `Filtered`
- [x] sort entries by hash; build `otherKeyHashes` from filtered rows' hashes plus configured keys' hashes without an alias row, minus sent hashes, sorted, deduplicated, capped at 2000
- [x] write table tests for every rule: equal key, contained key, hash of a known key, a `ContainsCredential` hit, `sk-` tail of 19 and 20 chars, run of 31 and 32 chars, a 64-hex hash as alias, empty after JS trim, U+FEFF at the edges (trimmed) and inside (kept), 120 vs 121 UTF-16 units with an astral character, `updatedAtMs` 0 and negative, a bad hash, an uppercase hash (sent lowercased), a row failing both an invalid and a credential rule (counted once)
- [x] write tests for `otherKeyHashes` contents, ordering, deduplication and the 2000 cap, the invariant `len(entries) + Filtered == len(rows)`, and an empty alias table (empty entries, configured hashes in `otherKeyHashes`)
- [x] run `go test ./internal/service/usageexport/...` - must pass before task 2
- ➕ a second row with the same (lowercased) hash is counted as filtered instead of sent, so a snapshot never carries a duplicate `keyHash` (the receiver rejects the whole body for one); rows are unique in the table, so this is defensive only (`TestBuildAliasSnapshotDuplicateHashSentOnce`)

### Task 2: Read the configured client keys strictly
- [x] add `FetchClientKeys(ctx, baseURL, managementKey string) ([]string, error)` to `internal/service/cpa/client.go`: same request as `FetchAPIKeys`, but the answer must be one JSON object whose `api-keys` member is present, not null, and an array of strings (trailing data after the object is an error); keys are trimmed, empty ones skipped, duplicates removed; an explicit `[]` returns an empty slice without error
- [x] add `internal/service/usageexport/clientkeys.go` with a local `setupResolver` interface (`ResolveSetup(ctx) (appmodel.Setup, bool, error)`; `store.Setup` is an alias of it, `store.go:35`) and `ClientKeysFromSetup(resolver setupResolver) func(context.Context) ([]string, error)`: a resolver error, `ok == false`, or an empty `CPAUpstreamURL` / `ManagementKey` is an error
- [x] write `cpa` tests with `httptest`: valid list (trimmed, deduplicated), explicit `[]`, missing `api-keys`, `null` body, `{"api-keys": null}`, a null or number element, trailing JSON, non-2xx
- [x] write `ClientKeysFromSetup` tests with a fake resolver and an `httptest` CPA: success, resolver error, `ok == false`, empty URL, CPA 500, malformed JSON
- [x] run `go test ./internal/service/cpa/... ./internal/service/usageexport/...` - must pass before task 3

### Task 3: Send the snapshot to the receiver's alias endpoint
- [x] add `aliasPath = "/api/service/gateway-key-aliases"` and `func (c *receiverClient) putAliases(ctx, request aliasRequest) (aliasResult, aliasSyncCode, error)`: `PUT` with `{source, generatedAt, aliases, otherKeyHashes}`; `otherKeyHashes` omitted when empty; `aliases` always an array (`[]`, never `null`); the returned error is only the run's cancellation (`ctx.Err()`), never `call`'s error
- [x] validate the 200 body with `decodeMembers`: `stored`, `removed`, `rejected` present, non-negative integers; `stale` present, a boolean; anything else is `invalid_response`
- [x] map failures in this order: `ctx.Err() != nil` → cancellation (no code); `errors.Is(err, errRedirectRefused)` → `redirect`; `errors.Is(err, context.DeadlineExceeded)` → `timeout`; a 2xx `Status` → `invalid_response`; 404 → `not_supported`; 503 → `unavailable`; any other status → `http_<status>`; otherwise → `network`
- [x] before sending, refuse locally with `too_many_aliases` (more than 1000 entries) or `body_too_large` (encoded body over 1 MiB) without a request
- [x] write `httptest` tests: exact request (method, path, bearer key, JSON body for a known snapshot, `otherKeyHashes` omitted when empty, `aliases: []` for an empty snapshot); 404, 503 `retryable: false`, 503 `retryable: true` retried then `unavailable`, 500 → `http_500`, 401 → `http_401`; malformed 200 bodies (not an object, a missing field, a string count, a negative count, a non-boolean `stale`, an unreadable/oversized body) → `invalid_response`
- [x] write tests: 1000 entries are sent and 1001 give `too_many_aliases` with zero requests; a body at the 1 MiB limit is sent and one byte over gives `body_too_large` with zero requests; a redirect → `redirect`; a short per-attempt timeout against a blocking handler → `timeout`; a closed server → `network`; a cancelled ctx → `errors.Is(err, context.Canceled)` and no code; a receiver error body echoing an alias and a hash never appears in the returned values
- [x] run `go test ./internal/service/usageexport/...` - must pass before task 4

### Task 4: Record the alias sync status
- [x] add `AliasSyncStatus` (`outcome` `ok|stale|warning|skipped`, `code`, `at`, `sent`, `filtered`, `stored`, `removed`, `rejected`, `receiver_base_url`, `source`) and `AliasSync *AliasSyncStatus` (`json:"alias_sync"`) to `storedState` in `status.go`
- [x] give `recordRun` an `alias *AliasSyncStatus` parameter: nil keeps the stored value; a result whose receiver base URL or source no longer matches the stored settings (via `sameReceiver`) is dropped and the stored value kept; it never changes `last_error`, `last_success_at`, `last_run` or the backfill fields
- [x] in `Status` (`schedule.go:199`), report `alias_sync: null` when the stored value's receiver or source differs from the current settings
- [x] write service tests: a recorded value round-trips; nil keeps the previous value; a changed receiver drops the new value; `Status` hides a value of another receiver or source; the usage fields are unchanged by an alias result
- [x] write controller tests in `internal/http/controller/usageexport/handler_test.go`: a seeded state with `alias_sync` comes back under `status.alias_sync`; an old blob without it answers `alias_sync: null`
- [x] run `go test ./...` in `apps/manager-server` - must pass before task 5

### Task 5: Update the test receivers for the alias endpoint
- [x] extend `fakeReceiver` in `service_test.go` to serve `aliasPath` (record method, body and order of every request; configurable status and answer) and the controller test receiver in `handler_test.go` to answer the alias path
- [x] write a test that the fake receiver records the alias request and its configured answer
- [x] run `go test ./...` in `apps/manager-server` - the existing suite passes unchanged apart from the receivers - must pass before task 6

### Task 6: Run the alias sync after the usage uploads
- [x] add `aliasSource` (`LoadAPIKeyAliases(ctx) ([]appmodel.APIKeyAlias, error)`), the fields `aliases` and `clientKeys`, and `func (s *Service) WithAliasSync(aliases aliasSource, clientKeys func(context.Context) ([]string, error)) *Service`; without them no alias sync runs
- [x] add `syncAliases(ctx, settings) *AliasSyncStatus` and call it in `runOnce` after `export`: return nil (keep the previous status) when the alias sources are not set, `ctx.Err() != nil`, or `newReceiverClient(...)` fails; set `client.sleep = s.sleep`, `client.now = s.now`; read aliases (`skipped`/`aliases_unavailable` on error), take `generatedAt` with `formatGeneratedAt(s.now())` (`chunk.go:31`) right after the read, read raw keys (`skipped`/`client_keys_unavailable` on error, no request), build the snapshot, send it, and derive the outcome (`stale` → `aliases_rejected` warning → `ok`); pass the result to `recordRun`; `runOnce` returns the usage run's error only
- [x] log one line per sync: `[usage-export] alias sync: outcome=… code=… sent=… filtered=… stored=… removed=… rejected=…`; `stale` reads as a normal outcome
- [x] wire it in `internal/app/context.go:189`: `usageexportsvc.New(st.Settings, monitoringService).WithAliasSync(st, usageexportsvc.ClientKeysFromSetup(managerConfigService))`
- [x] write service tests: the request order is GET, POSTs, then PUT last; a successful run records `ok` with counts; 404, 503, 500 and a malformed 200 record `warning` with the code while the usage run stays ok, `runOnce` returns nil, and the cursor/backfill state is unchanged; `stale: true` records `stale`; `rejected > 0` records `aliases_rejected`; a failed raw key read records `skipped`/`client_keys_unavailable` and sends no PUT; a failed usage run still syncs aliases and keeps its own `last_error`; `TestRunOnceUnconfiguredReceiverRecordsError` (`service_test.go:1689`) also asserts no alias request and the previous `alias_sync` kept; a cancel during the alias PUT keeps the previous `alias_sync` and still records the usage status; a service built without `WithAliasSync` sends no PUT
- [x] write a test that captures `log` output over a full run with an alias, a filtered credential-like alias and a receiver error body echoing them, and asserts that no alias text, no key hash and no raw key appears in the log or the stored status
- [x] run `go test ./...` in `apps/manager-server` - must pass before task 7
- ➕ a cancellation while the alias sync reads its inputs or sends logs one line and keeps the previous `alias_sync` (`syncAliases` returns nil); the read errors are never logged, since a CPA answer could carry a raw key
- ➕ external review: the key reader returns `CPAKeys{ClientKeys, ManagementKey}` (`WithAliasSync` takes `func(ctx) (CPAKeys, error)`); an alias containing the Management Key or the receiver service key is filtered, and neither key's hash goes into `otherKeyHashes`
- ➕ external review: a scheduled run that refuses a `latestBucket` text that is not an hour counts as an unverified receiver, so no alias sync runs; a manual run with a start hour still syncs
- ➕ external review: `putAliases` reports a cancelled run before its local size checks; `cpa.FetchClientKeys` refuses redirects (`client_keys_unavailable`); the docs note that CPA may answer `"api-keys": null` with no client keys, which skips every sync
- ➕ external review: an alias that equals the Manager admin key is filtered (`aliasSource` also reads the admin credential; it is a salted hash, so only an exact match is found); a failed credential read skips with `aliases_unavailable`; a Management Key or service key that is also configured as a client key has its hash kept out of `otherKeyHashes` and its alias row filtered
- ➕ external review: `last_success_at` is the time the usage uploads finished, taken before the alias sync, so alias retries only move `last_finished_at`; the docs say the malformed-cursor gate applies to every run without a start hour, manual runs with a blank start hour included
- ➕ external review: `WithAdminKey(cfg.AdminKey)` gives the sync the configured plaintext admin key, a secret like the Management Key (an alias containing it is filtered, its hash never sent); a client key the stored admin credential verifies is treated as a secret too; the backfill is settled at the end of the usage uploads, so an hour that ages out during alias retries is not logged as lost; the docs name the remaining limit (a custom admin key known only by its hash is recognized only as an exact alias)
- ➕ external review: an alias the admin credential verifies is a plaintext secret for the whole snapshot (every alias containing it is filtered, whatever the row order, and its hash is never sent); the alias rows' hashes found to be the admin key's are remembered in the stored state (`admin_key_hashes`, only hashes the alias table holds, never returned by `Status`), so a reused admin key removed from CPA's client list still has its row filtered and its hash unsent; a failed state read skips with `aliases_unavailable`
- ➕ external review: every part of every alias is checked against the admin credential (a single HMAC, about 0.5 µs a check, at most 7260 checks for a 120-character alias), so an alias that contains a custom admin key is filtered without an alias that equals it; every hash found to be the admin key's is remembered, also without an alias row, as a fingerprint keyed by the admin credential (`admin_key_fingerprints`, replacing `admin_key_hashes`, so the state holds no unsalted digest of the admin key); a fingerprint whose write fails stays pending in memory, counts as remembered and is stored by the run's status write; a stored status that fails to decode keeps its fingerprints when they still decode on their own
- ➕ external review: each admin key fingerprint has its own random salt (`<salt>.<hmac>`) instead of being keyed by the admin credential, so a reset of the admin key, also to the same key, keeps it (a key that once was the admin key stays unsent); a secret the stored credential verifies (the admin key of the configuration) is remembered too, so its hash stays unsent after the configuration drops it; the admin key search stops at the next alias row when the run is cancelled (`buildAliasSnapshot` takes the context), so a large alias table cannot hold up a cancelled run's status write
- ➕ external review: every part of every alias is also checked against the remembered fingerprints, so an alias that contains a former admin key stays filtered after a reset to another key; the aliases are no longer searched for the admin key once a secret or a configured client key verified it; a build cancelled during the search still returns the admin key hashes verified before it, which the run's status write stores; a damaged stored status keeps each fingerprint entry that still reads as a string; the admin key scenario tests assert that every run sends one alias snapshot and inspect that request
- ➕ external review: the admin key search covers every alias the local table accepts (120 runes), also one over the receiver's 120 UTF-16 units, so the row of a retired client key that is the admin key does not send its hash in `otherKeyHashes`; a remembered fingerprint of a key a secret or a configured client key gives in plaintext is no longer searched for in the aliases (an alias that contains the key is filtered as one that contains a secret); `loadState` reads `alias_sync` and `admin_key_fingerprints` in a pass of their own, so damage confined to them keeps the usage fields and `backfill_from`. Not taken: encrypting the fingerprints with `data.key` (a replaced `data.key` would lose them, and the database already holds the current admin credential as an equally cheap salted HMAC)
- ➕ external review: the Management Key and the service key, stored encrypted with `data.key` and valid across an admin key reset, are remembered as the admin key only while an alias row holds their hash (the table then holds it unsalted anyway); otherwise no fingerprint is stored and a stored one is dropped, so a later database copy cannot test guesses of a live key (`unrememberedSecretHashes`). This narrows the earlier "not taken" note instead of encrypting: while configured, both keys filter as plaintext secrets, so a fingerprint only matters once a row could send their hash. The alias sync re-reads the settings after reading its inputs and sends nothing, keeping the previous `alias_sync`, when the receiver, source or service key changed during the run (the aliases are filtered with the run's service key). The credential checks and the admin key search look at the stored alias text (`strings.TrimSpace`, as keys, the admin key and key hashes are trimmed) as well as the text sent (`trimJSSpace`), so a key that starts or ends with U+FEFF is still found
- ➕ external review: replaces the row condition of the previous note: the admin key fingerprint of the Management Key or the service key is sealed with the data key protector (`WithProtector(st.Protector())`, the protector the keys are stored with) instead of being dropped when no alias row holds its hash, and a plain one stored for either key is replaced by a sealed one. A database copy without `data.key` cannot test guesses of the key, also after its alias row is deleted and before the next sync runs, while an alias that contains it stays filtered after an admin key reset and a move to another CPA or receiver. A sealed fingerprint that cannot be opened (a replaced `data.key`) matches nothing but stays stored; without a protector no fingerprint of either key is stored. The alias sync compares the settings revision read before the alias read with the one after the key lookup, so a save in between, also one a later save reverts (a switch to another receiver and back), sends nothing

### Task 7: Show the alias sync status on the Usage export page
- [x] add `UsageExportAliasSync` and `alias_sync: UsageExportAliasSync | null` to `apps/web/src/features/system/usageExportApi.ts`; if that module parses or normalizes the status, handle `alias_sync` there
- [x] in `UsageExportPage.tsx` add an "Aliases" row to the status list: last sync time and outcome; for `ok`/`stale` the counts; for `warning`/`skipped` the text of its code; no row when `alias_sync` is null
- [x] add under `usage_export.alias_sync` in `en`, `ru`, `zh-CN`, `zh-TW`: the row label, the outcomes `ok`, `stale`, `warning`, `skipped`, explanations for `not_supported`, `unavailable`, `aliases_rejected`, `client_keys_unavailable`, `too_many_aliases`, `http_status` (with the status interpolated) and a generic fallback naming the code
- [x] write component tests in `UsageExportPage.test.tsx`: null hides the row; `ok` and `stale` show counts; each explained code renders its own text, not the fallback; `http_502` renders the status text; an unknown code renders the fallback with the code; add an `alias_sync` case to `usageExportApi.test.ts` if the module touches the status; `usageExportLocales.test.ts` keeps the four locales in parity
- [x] run `npm run test` at the repo root - must pass before task 8
- ➕ `npm run lint` failed on a react-hooks/set-state-in-effect error that was already in `useUsageAnalytics.ts`; fixed by storing the routing keys together with the request they answer
- ➕ external review: the routing request is a memoized object compared by identity, so returning to an earlier server and key before the other answers does not reuse the earlier visit's routing keys (the pre-branch reset behaviour)

### Task 8: Verify acceptance criteria
- [x] verify all requirements from Overview are implemented: snapshot of all aliases after usage uploads, credential filter, isolated status, receiver identity guard
- [x] search the changed files for `https?://` hosts other than `receiver.example` and loopback, and confirm no receiver product or organization name appears in code, tests, docs or commit messages
- [x] confirm the edge cases are covered by the named tests of Tasks 1-6: empty alias table sends `aliases: []`, 1001 aliases send nothing, CPA unreachable sends nothing, receiver 404 leaves usage unaffected
- [x] run `go test -race ./...` in `apps/manager-server` and `npm run test` at the repo root
- [x] run `npm run lint`, `npm run type-check` and `gofmt -l internal/service/usageexport internal/service/cpa internal/app` (no output)
- [x] run `go test -coverprofile=c.out ./internal/service/usageexport/ && go tool cover -func=c.out` and confirm `buildAliasSnapshot`, `putAliases`, `syncAliases` and `ClientKeysFromSetup` are at least 80% covered

### Task 9: [Final] Update documentation
- [x] update `apps/docs/en/operations/usage-export.md` and `apps/docs/operations/usage-export.md`: "What Is Sent And To Whom" now includes key aliases (alias text, key hash, update time) and the hashes of keys without a sent alias; describe the credential filter, that the client key list is read from CPA and its absence sends nothing, the `alias_sync` status, its outcomes and every code from Technical Details, and that an older receiver (404) only produces a warning; keep both language versions in step
- [x] update the usage export lines in `README.md` and `README_CN.md` so they mention aliases
- [x] check that both docs pages name `alias_sync` and every code listed in Technical Details, then run `npm run test:repo` (docs page parity) - must pass

## Technical Details
- **Receiver contract** (separate endpoint, same service key and scope as the usage upload):
  - `PUT <baseUrl>/api/service/gateway-key-aliases`
  - body: `{ "source": "<same source as usage>", "generatedAt": "<ISO 8601, time the alias list was read; at most 10 min ahead of the receiver clock>", "aliases": [ { "keyHash": "<64 lowercase hex>", "alias": "<trimmed, 1..120 chars>", "updatedAtMs": <positive int> } ], "otherKeyHashes": [ "<64 lowercase hex>" ] }`; `otherKeyHashes` optional, at most 2000
  - the body is the complete alias snapshot of the source: missing rows are deleted, an empty list clears the source; at most 1000 entries, body at most 1 MiB; strict (unknown field or duplicate `keyHash` → 400)
  - snapshots are ordered by `generatedAt` per source: an older one answers `stale: true` and changes nothing
  - `200 { "stored": int, "removed": int, "rejected": int, "stale": bool }`
  - errors: 400, 401, 403, 413, 429, 500; `503 {retryable: false}` = receiver not migrated yet; 404 = older receiver without the endpoint
- **Run order**: GET cursor → read hours → usage uploads → alias read → raw keys read → snapshot → PUT → `recordRun` writes the usage status and `alias_sync` together.
- **Status example**: `"alias_sync": {"outcome": "warning", "code": "not_supported", "at": "2026-12-10T10:00:00Z", "sent": 0, "filtered": 1, "stored": 0, "removed": 0, "rejected": 0, "receiver_base_url": "https://receiver.example", "source": "cpa-main"}`
- **Outcomes and codes**: `ok`; `stale`; `warning` with `not_supported` (404), `unavailable` (503), `http_<status>` (any other non-2xx), `invalid_response` (2xx body not matching the contract), `redirect`, `timeout`, `network`, `aliases_rejected` (200 with `rejected > 0`); `skipped` with `too_many_aliases`, `body_too_large`, `client_keys_unavailable`, `aliases_unavailable`.

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- On the local CPAMP, after configuring the export, run "Send now" and check that `alias_sync` reads `ok` and the receiver lists the aliases for the source; rename an alias in Client keys and confirm the next run updates it; delete an alias and confirm it disappears on the receiver.
- Paste a raw key as an alias on a test instance and confirm it is counted as filtered and never reaches the receiver.

**External system updates**:
- Switch off the standalone exporter's alias sync for the same source once the built-in export is live, so two senders do not alternate snapshots (ordering by `generatedAt` keeps the newer, but they may disagree on filtering).
- The unexecuted `20261130-usage-export-to-receiver` plan on the other machine is superseded by the shipped export plus this plan; drop it there.
