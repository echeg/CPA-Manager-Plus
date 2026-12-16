# Account health badge on quota cards

Date: 2026-12-16
Status: draft, awaiting approval (builder check done)

## Intent

A Codex account (`codex-030e8e64`, echegodaev) looked perfect on its quota card
(99% weekly remaining, reserve level `normal`) while OpenAI rejected most of its
requests with `server_is_overloaded` and a ~5–6 minute `retry-after`, and its
successful responses had 3x the time to first token of its peers. The proxy
cooled it down after every rejection, so it got few requests and its quota never
moved. Finding this took the proxy log and manual probes.

The owner wants such an account to be visible at a glance on the quota card, so
they can decide what to do with it (disable it, lower its weight, contact
support). The panel only shows the problem; the decision stays with the owner.

## Goals

- On each quota card, show a badge when the credential is failing or slow on a
  model compared with the other credentials serving that model, over the last
  hour.
- Clicking the badge shows the per-model breakdown: requests, failures, failure
  rate, the most frequent error codes, median TTFT, and the same numbers for the
  peers.
- A model that is bad for everyone does not flag any single credential.

## Non-goals

- No automatic action: no disabling, weighting, cooldown or routing change.
- No Telegram or other notification. The existing alerting service is untouched.
- No change to CLIProxyAPI. All data already reaches CPAMP's `usage_events`.
- No settings UI for the thresholds in this iteration.
- No active probing of credentials.

## Anti-goals

- The badge must not flag a healthy credential on noise (one failure out of two
  requests, a short model-wide incident).
- The quota page must not get slower or break when the health endpoint is slow
  or fails: the cards render without badges in that case.

## Constraints

- `usage_events` is ~13 GB. SQLite's planner picks `idx_usage_events_auth_index`
  for a grouped one-hour query and scans the table. The query must force the
  time index (`INDEXED BY idx_usage_events_timestamp`, or an equivalent that the
  plan test proves); measured at ~50 ms for one hour.
- A throttled credential gets only 6–17 requests per hour, because every
  rejection cools it down for ~6 minutes. Rules must work on small samples.

## Approaches considered

- **A. Health aggregator inside CLIProxyAPI** with a new management endpoint.
  Rejected: the data would be lost on every proxy restart, and CPAMP already
  persists every usage event.
- **B2. Frontend only, on the existing monitoring APIs** behind the account
  Diagnostics tab. Rejected: those APIs aggregate per account, with no per-model
  split and no peer comparison, which the detection rules need.
- **B1. Aggregation in manager-server, badge in the web app.** Chosen. The data
  is already persisted, history survives restarts, and only CPAMP changes.

## Decided by the owner

- Panel only; the owner makes the decision.
- CPAMP is the panel in daily use.
- Window: 1 hour.
- Detection rules (below).

## Detection rules

Unit: one credential (`auth_index`) on one model, events with `timestamp_ms` in
the last hour. The model is the repo's analytics model identity
(`AnalyticsModelForRequest` in `internal/usageidentity/model.go`): requested
model with reasoning suffixes stripped, so effort levels are merged. Splitting by
effort would drop a throttled credential's 6–17 requests per hour below the
thresholds. (Designer's call.)

Peers of a unit: the other credentials with the same `provider` and the same
`auth_type` (OAuth subscriptions are compared only with OAuth subscriptions,
API keys only with API keys) on the same model in the same window that have at
least 5 counted requests. Events of credentials disabled later in the window
still count; they are real traffic. Peer medians are taken over the peers'
per-credential values, excluding the credential itself. (Designer's call.)

- **Failing** (warning badge): `failures >= 3` and `failure_rate >= 20%` and the
  failure rate is well above the peers: `failure_rate >= peer_median_failure_rate + 15pp`.
- **Slow** (weaker badge, no warning icon): at least 3 successful requests with
  TTFT, median TTFT `>= 2x` the peer median TTFT, and at least 2 s above it.
- A unit with no peers is never flagged (cannot tell a credential problem from a
  model problem); it still appears in the breakdown.
- A model-wide incident does not flag credentials, because the peer median rises
  with it.

Thresholds are constants in one place in manager-server (builder's call on the
exact location), named so they can move into settings later.

Counted failures: `failed = 1`, except failures the card already explains or
that belong to the client, which are left out of both the request and the
failure counts of the rule (designer's call):

- quota exhaustion (`usage_limit_reached`, insufficient quota, subscription
  sharing limit), already visible on the card and handled by the auto-disable
  worker;
- client errors: 4xx other than 408 and 429 (bad request, context too large,
  not found, auth refused by policy);
- client cancellations (499 / canceled).

5xx, 408, 429 rate limits, `server_is_overloaded` and stream truncation are
counted. Excluded failures still appear in the breakdown's error codes, marked
as not counted.

Error code for the breakdown and the exclusions: the first non-empty of
`header_error_code`, a code or type parsed from `fail_body` (`error.code`,
`error.type`), then `fail_status_code`. Builder's call on the exact parsing,
reusing existing helpers where they exist.

## Shape of the change

### manager-server

- New authenticated endpoint under the existing manager API (builder picks the
  path next to the other usage/monitoring endpoints), e.g.
  `GET /api/.../account-health?window=1h`. Only `1h` is supported now; the
  parameter exists so the window can grow later.
- One SQL query over the window with the time index forced, returning per event
  (or pre-grouped per `auth_index, model`) the fields the rules need. Medians are
  computed in Go; one hour is a few thousand rows.
- Response, per credential:
  - `auth_index`, `provider`, `verdict` (`failing` | `slow` | `ok`), and the
    worst model that produced the verdict;
  - per model: `requests`, `failures`, `failure_rate`, top error codes with
    counts (up to 3), `median_ttft_ms`, `peer_count`,
    `peer_median_failure_rate`, `peer_median_ttft_ms`, and the per-model verdict.
- Credentials with no events in the window are absent.

### web (quota page)

- `QuotaPage` fetches the health once on load and on each existing refresh, in
  parallel with the quota data and independent of it. Errors and timeouts leave
  the map empty.
- `QuotaCompactCardItem` receives the health for its `auth_index` and shows a
  badge in the chips row next to the reserve badge (`QuotaCompactCard.tsx`).
  Cards view only; the ledger and timeline views are out of scope for now:
  - failing: `⚠ 67% fail · astra · 4/6`
  - slow: `slow · astra · 10.3s vs 4.1s`
- Clicking the badge opens a popover with the per-model table (this credential
  vs peers) and the top error codes. No actions in the popover.
- English and zh-CN strings, matching the file's existing i18n.

## Left to the builder

- Endpoint path and handler placement, following manager-server conventions.
- Whether grouping happens in SQL or in Go, as long as the time index is used
  and a test pins the query plan.
- Badge and popover styling within the existing card design system.
- Model name shortening in the badge (`gpt-6.3-astra` -> `astra`) or full name.

## Testing

- Rule tests on synthetic events: the echegodaev case (6 requests, 4
  overloaded, peers at 0–1%) is failing; 1 failure of 2 requests is ok; a model
  where every credential fails ~50% flags none; no peers flags none; slow
  detection with and without enough samples.
- A query-plan test proving the time index is used.
- Web tests: badge renders for failing and slow, nothing for ok or missing data,
  the page renders when the endpoint fails.
