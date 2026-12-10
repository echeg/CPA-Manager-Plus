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
  - a credential filter runs before sending, even though the receiver repeats it;
  - aliases are read in-process from the store behind `GET /v0/management/api-key-aliases`.
- **Chosen approach**:
  - *Which aliases*: every row of the local alias table that passes the filter, including aliases of keys no longer configured (the receiver keeps their usage history, and usage export also sends every key hash it saw). The snapshot is the receiver's whole picture of this source.
  - *otherKeyHashes*: hashes the sender knows but sends no alias for: the hashes of filtered-out alias rows plus the hashes of configured client keys without an alias row. Hashes only, sorted, deduplicated, capped at 2000 (the cap keeps the first 2000 in sorted order; it is a hint, so truncation is safe).
  - *Raw key list*: `cpa.FetchAPIKeys` with the setup from `managerconfig.Service.ResolveSetup`, the same path model price discovery uses. Without it the "contains a configured key" rule cannot run, so **no snapshot is sent** and the status is `skipped` / `client_keys_unavailable`: sending without the filter is never an option.
  - *Too many aliases*: more than 1000 sendable aliases, or a body over 1 MiB, sends nothing (a partial snapshot would delete the rest on the receiver): `skipped` / `too_many_aliases` or `body_too_large`.
  - *When it runs*: in `runOnce` after `export` returns, whatever the usage outcome, except when the run was cancelled or the receiver settings did not build a client (then the previous `alias_sync` status is kept). A manual run syncs aliases too.
  - *HTTP*: a new `putAliases` on the existing `receiverClient`, reusing `call` (same timeout, redirect refusal, 429 / retryable-503 retries). Its errors are reduced to a status code; the receiver's `error`/`details` text is **not** kept, because it could echo an alias or a hash.
  - *Status*: `alias_sync` in the stored state, written by `recordRun` together with the usage status; it carries an outcome, a code, a time and counts, never an alias or a hash.
  - *Logging*: one line per sync with outcome, code and counts. `stale: true` is logged as a normal outcome, not a failure.
- **Alternatives not taken** (decided from the code, not judged by the owner; open to critique):
  - a setting to turn alias sync off (YAGNI; the receiver already received aliases from the standalone exporter; can be added later);
  - only aliases of currently configured keys (would delete names of retired keys whose usage the receiver still shows);
  - running alias sync only after a successful usage run (alias freshness does not depend on usage hours; an auth failure simply fails both);
  - its own schedule or a hash of the last snapshot to skip unchanged sends (one small PUT per run is cheap; the receiver orders snapshots by `generatedAt`);
  - keeping the receiver's error text in the alias status (privacy, see above);
  - reading aliases over HTTP from Manager Server's own API.
- **Verified facts**:
  - Run flow: `runOnce` (`internal/service/usageexport/service.go:89`) calls `export` (`:130`), logs one summary line, then `recordRun` (`:403`) writes the status once under `settingsMu`. `export` builds the client with `newReceiverClient` (`:133`, `client.go:207`).
  - Receiver client: `call` (`client.go:446`) does the retry policy and returns `*ReceiverError{Status}` (`client.go:167`); non-2xx messages include `describeReceiverError` text from the receiver body (`client.go:556`); `decodeMembers` (`client.go:394`) decodes an answer by exact member names; `sanitizeError` (`client.go:149`) redacts the service key. `receiverPath` is `/api/service/gateway-usage` (`client.go:24`).
  - Status: `storedState` (`status.go:56`) is the persisted status; `Status` (`status.go:201`) flattens it into the API answer; `loadState` tolerates an unreadable blob.
  - Aliases: `model.APIKeyAlias{APIKeyHash, Alias, UpdatedAtMS}` (`internal/model/api_key_alias.go`); `Store.LoadAPIKeyAliases` (`internal/store/store.go:316`) → `apikeyalias.repository.LoadAll` (`internal/repository/apikeyalias/repository.go:27`), ordered by alias. Stored aliases are trimmed, at most 120 **runes** (`repository.go:166-184`), with a lowercase 64-hex hash; `updated_at_ms` is set to now when not positive on save, but old rows are not re-checked.
  - Raw client keys: `cpa.FetchAPIKeys(ctx, baseURL, managementKey)` (`internal/service/cpa/client.go:198`) reads `GET /v0/management/api-keys`, trims and deduplicates. Checked on the live v8 CPA on 2026-12-10: the route answers 200 with all 11 keys (`/v8/management/api-keys` is 404). `modelprice.SetupResolver` (`internal/service/modelprice/service.go:89`) is the `ResolveSetup(ctx) (store.Setup, bool, error)` interface `managerconfig.Service` satisfies (`internal/service/managerconfig/service.go:181`); setup carries `CPAUpstreamURL` and `ManagementKey`.
  - Wiring: `usageexportsvc.New(st.Settings, monitoringService)` at `internal/app/context.go:189`; `managerConfigService` is a local variable there (`:148`).
  - Key hash: lowercase hex SHA-256 of the trimmed key (`internal/usage/event.go:1317`).
  - The receiver measures string lengths in UTF-16 code units (JavaScript); `mapping.go:70-88` already shortens model ids by UTF-16 units for the same reason. An alias of 120 runes can exceed 120 UTF-16 units (astral characters), and one such alias makes the strict receiver reject the whole snapshot.
  - JavaScript `trim()` removes U+FEFF and other characters Go's `strings.TrimSpace` keeps, so an alias stored by Go can still be "untrimmed" for the receiver.
  - Web: `UsageExportStatus` (`apps/web/src/features/system/usageExportApi.ts:38`) and the status block of `UsageExportPage.tsx` (`:750-785`); locales in `apps/web/src/i18n/locales/{en,ru,zh-CN,zh-TW}.json` under `usage_export`.
  - Docs: `apps/docs/en/operations/usage-export.md` and `apps/docs/operations/usage-export.md` ("What Is Sent And To Whom" says nothing else leaves Manager Server); `README.md:122`, `README_CN.md` mention the export.

## Context (from discovery)
- Files/components involved:
  - `apps/manager-server/internal/service/usageexport/` (`service.go`, `client.go`, `status.go`, new `aliases.go`)
  - `apps/manager-server/internal/app/context.go` (wiring), `internal/httpapi/usage_export_test.go` (endpoint test)
  - `apps/web/src/features/system/usageExportApi.ts`, `UsageExportPage.tsx`, their tests, four locale files
  - `apps/docs/{,en/}operations/usage-export.md`, `README.md`, `README_CN.md`
- Related patterns: test doubles for the settings store and analytics in `service_test.go`; `httptest` receivers in `client_test.go`; one-line `[usage-export]` logs.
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
- Maintain backward compatibility: the settings format does not change; the status gains one optional field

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

## Implementation Steps

### Task 1: Build the alias snapshot with the credential filter
- [ ] create `internal/service/usageexport/aliases.go` with `buildAliasSnapshot(aliases []appmodel.APIKeyAlias, rawKeys []string) aliasSnapshot`: `aliasSnapshot` holds the sendable entries (`keyHash`, `alias`, `updatedAtMs`), `otherKeyHashes`, and counts `Filtered` per reason (`credential`, `invalid`); no alias text or hash goes into any error or count label
- [ ] trim each alias with the JavaScript `trim()` character set (WhiteSpace and LineTerminator, including U+FEFF) and normalize the hash to lowercase; drop rows with a hash that is not 64 lowercase hex, an empty alias, more than 120 UTF-16 code units, or `updatedAtMs <= 0`
- [ ] drop as `credential` an alias that equals or contains any trimmed raw client key, whose SHA-256 (of the trimmed alias) equals any known hash (configured keys' hashes plus alias rows' hashes), that matches `sk-[A-Za-z0-9_-]{20,}`, or that contains a run of 32 or more `[A-Za-z0-9_-]`
- [ ] keep one entry per hash (the alias table has one row per hash; a duplicate keeps the newest `updatedAtMs` and counts the other as `invalid`), sort entries by hash; build `otherKeyHashes` from filtered rows' hashes plus configured keys' hashes without an alias row, minus sent hashes, sorted, deduplicated, capped at 2000
- [ ] write table tests for every filter rule (equal key, contained key, hash of a known key, `sk-` tail of 19 and 20 chars, run of 31 and 32 chars, a 64-hex hash as alias, empty after JS trim, U+FEFF padding, 120 vs 121 UTF-16 units with an astral character, non-positive `updatedAtMs`, bad hash)
- [ ] write tests for `otherKeyHashes` contents, ordering, deduplication and the 2000 cap, and for an empty alias table (empty `aliases`, configured hashes in `otherKeyHashes`)
- [ ] run `go test ./internal/service/usageexport/...` - must pass before task 2

### Task 2: Send the snapshot to the receiver's alias endpoint
- [ ] add `aliasPath = "/api/service/gateway-key-aliases"` and `func (c *receiverClient) putAliases(ctx, body aliasRequest) (aliasResult, error)` in `client.go` (or `aliases.go`), sending `PUT` with `{source, generatedAt, aliases, otherKeyHashes}`; omit `otherKeyHashes` when empty; `aliases` is always an array (`[]`, never `null`)
- [ ] validate the 200 body with `decodeMembers`: `stored`, `removed`, `rejected` present, non-negative integers; `stale` present, a boolean; anything else is `invalid_response`
- [ ] map failures to an `aliasSyncCode` without keeping receiver text: 404 `not_supported`, 503 `unavailable`, 400 `rejected_request`, 401/403 `unauthorized`, 413 `body_too_large`, 429 `rate_limited` (after the shared retries), other status `http_<status>`, a refused redirect `redirect`, a timeout `timeout`, other transport errors `network`; a cancelled context is returned as cancellation, not as a code
- [ ] before sending, refuse locally with `too_many_aliases` (more than 1000 entries) or `body_too_large` (encoded body over 1 MiB) without a request
- [ ] write `httptest` tests: exact request (method, path, bearer key, JSON body for a known snapshot, `otherKeyHashes` omitted when empty, `aliases: []` for an empty snapshot); each status mapping; 503 `retryable: true` retried then `unavailable`; malformed 200 bodies (not an object, missing field, string count, negative count, non-boolean `stale`); a receiver error body that echoes an alias and a hash never appears in the returned error or code
- [ ] run `go test ./internal/service/usageexport/...` - must pass before task 3

### Task 3: Run the alias sync after the usage uploads and record its status
- [ ] add to `Service` an `aliases` source (`LoadAPIKeyAliases(ctx) ([]appmodel.APIKeyAlias, error)`, satisfied by `*store.Store`) and a `clientKeys func(ctx) ([]string, error)`; extend `New` and the wiring at `internal/app/context.go:189` so `clientKeys` uses `managerConfigService.ResolveSetup` + `cpa.FetchAPIKeys`; a missing setup is an error
- [ ] in `runOnce`, after `export` and before `recordRun`, call `syncAliases(ctx, settings)` unless the context is cancelled or the receiver settings do not build a client; read aliases (`aliases_unavailable` on error), then raw keys (`client_keys_unavailable` on error, nothing sent), take `generatedAt` from `s.now()` right after the alias read (`formatGeneratedAt`, `chunk.go:31`, the formatter usage uploads use), build the snapshot and send it
- [ ] add `AliasSync *AliasSyncStatus` (`json:"alias_sync"`) to `storedState`: `{outcome: "ok"|"stale"|"warning"|"skipped", code, at, sent, filtered, stored, removed, rejected}`; `recordRun` takes the result and writes it, keeping the previous value when the sync did not run; it never touches `last_error`, `last_success_at`, `last_run` or the backfill fields
- [ ] log one line per sync: `[usage-export] alias sync: outcome=… code=… sent=… filtered=… stored=… removed=… rejected=…`; `stale` is logged as a normal outcome ("an older snapshot; nothing changed")
- [ ] write service tests with the existing doubles: a successful run sends the snapshot after the last usage upload and records `ok` with counts; `404`, `503`, `500` and a malformed 200 record `warning` with the code while the usage run stays `ok` and the checkpoint/backfill state is unchanged; `stale: true` records `stale`; a failed raw key read records `skipped`/`client_keys_unavailable` and sends no alias request; a failed usage run still syncs aliases and keeps its own `last_error`; a cancelled run keeps the previous `alias_sync`
- [ ] write a test that captures `log` output over a full run with an alias, a filtered credential-like alias and a receiver error body echoing them, and asserts that no alias text, no key hash and no raw key appears in the log or the stored status
- [ ] run `go test ./...` in `apps/manager-server` - must pass before task 4

### Task 4: Expose the alias status over HTTP
- [ ] confirm `GET /usage-service/usage-export` returns `status.alias_sync` (it is part of the flattened `storedState`); no new route
- [ ] extend `internal/httpapi/usage_export_test.go`: a stored state with `alias_sync` round-trips through the endpoint, and an old stored blob without it answers `alias_sync: null`
- [ ] run `go test ./...` in `apps/manager-server` - must pass before task 5

### Task 5: Show the alias sync status on the Usage export page
- [ ] add `UsageExportAliasSync` and `alias_sync: UsageExportAliasSync | null` to `apps/web/src/features/system/usageExportApi.ts`
- [ ] in `UsageExportPage.tsx` add an "Aliases" row to the status list: last sync time and outcome; for `ok`/`stale` the counts; for `warning`/`skipped` a localized explanation per code (e.g. `not_supported`: "the receiver does not accept aliases yet", `unavailable`, `client_keys_unavailable`: "could not read the client keys from CPA, so no aliases were sent"); no row when `alias_sync` is null
- [ ] add the strings to `en`, `ru`, `zh-CN`, `zh-TW` under `usage_export`
- [ ] write component tests: null hides the row; `ok`, `stale`, a `warning` code and a `skipped` code render their texts; an unknown code falls back to a generic warning with the code
- [ ] run `npm run test` at the repo root - must pass before task 6

### Task 6: Verify acceptance criteria
- [ ] verify all requirements from Overview are implemented: snapshot of all aliases after usage uploads, credential filter, isolated status, neutral naming (grep the diff for receiver product names and real hosts)
- [ ] verify edge cases: empty alias table clears the source (`aliases: []`), more than 1000 aliases sends nothing, CPA unreachable sends nothing, receiver 404 leaves usage unaffected
- [ ] run the full test suites (`go test -race ./...` in `apps/manager-server`, `npm run test`)
- [ ] run linters and type-check (`npm run lint`, `npm run type-check` or the project equivalents; `gofmt -l` on changed Go files)
- [ ] verify test coverage of `aliases.go` and the new client and service paths is at least 80%

### Task 7: [Final] Update documentation
- [ ] update `apps/docs/en/operations/usage-export.md` and `apps/docs/operations/usage-export.md`: "What Is Sent And To Whom" now includes key aliases (alias text, key hash, update time) and the hashes of keys without a sent alias; describe the credential filter, the `alias_sync` status and its codes, and that an older receiver (404) only produces a warning; keep both language versions in step
- [ ] update the usage export lines in `README.md` and `README_CN.md` so they mention aliases
- [ ] run `npm run test:repo` (docs page parity) - must pass

## Technical Details
- **Receiver contract** (separate endpoint, same service key and scope as the usage upload):
  - `PUT <baseUrl>/api/service/gateway-key-aliases`
  - body: `{ "source": "<same source as usage>", "generatedAt": "<ISO 8601, time the alias list was read; at most 10 min ahead of the receiver clock>", "aliases": [ { "keyHash": "<64 lowercase hex>", "alias": "<trimmed, 1..120 chars>", "updatedAtMs": <positive int> } ], "otherKeyHashes": [ "<64 lowercase hex>" ] }`; `otherKeyHashes` optional, at most 2000
  - the body is the complete alias snapshot of the source: missing rows are deleted, an empty list clears the source; at most 1000 entries, body at most 1 MiB; strict (unknown field or duplicate `keyHash` → 400)
  - snapshots are ordered by `generatedAt` per source: an older one answers `stale: true` and changes nothing
  - `200 { "stored": int, "removed": int, "rejected": int, "stale": bool }`
  - errors: 400, 401, 403, 413, 429, 500; `503 {retryable: false}` = receiver not migrated yet; 404 = older receiver without the endpoint
- **Run order**: GET cursor → read hours → usage uploads → (record nothing yet) → alias read → raw keys read → snapshot → PUT → `recordRun` writes usage status and `alias_sync` together.
- **Status example**: `"alias_sync": {"outcome": "warning", "code": "not_supported", "at": "2026-12-10T10:00:00Z", "sent": 0, "filtered": 1, "stored": 0, "removed": 0, "rejected": 0}`
- **Codes**: `not_supported`, `unavailable`, `rejected_request`, `unauthorized`, `body_too_large`, `rate_limited`, `http_<status>`, `redirect`, `timeout`, `network`, `invalid_response` (warning); `too_many_aliases`, `client_keys_unavailable`, `aliases_unavailable` (skipped).

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

**Manual verification**:
- On the local CPAMP, after configuring the export, run "Send now" and check that `alias_sync` reads `ok` and the receiver lists the aliases for the source; rename an alias in Client keys and confirm the next run updates it; delete an alias and confirm it disappears on the receiver.
- Paste a raw key as an alias on a test instance and confirm it is counted as filtered and never reaches the receiver.

**External system updates**:
- Switch off the standalone exporter's alias sync for the same source once the built-in export is live, so two senders do not alternate snapshots (ordering by `generatedAt` keeps the newer, but they may disagree on filtering).
- The unexecuted `20261130-usage-export-to-receiver` plan on the other machine is superseded by the shipped export plus this plan; drop it there.
