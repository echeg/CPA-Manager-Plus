---
title: Usage Export
description: Send the hourly usage of every client API key from Manager Server to an external billing receiver.
---

# Usage Export

Manager Server can send the hourly usage of every client API key to an external billing receiver over HTTPS. The receiver decides which key belongs to which customer and how it is billed; Manager Server only reports the figures.

Usage export is part of Manager Server mode and is **off by default**. An upgraded instance sends nothing until someone configures and enables it.

Open it from **System Info → Usage export**, or directly at `#/system/usage-export` in a Manager Server-hosted panel.

## What Is Sent And To Whom

For every hour, every client API key and every model, Manager Server sends one row with:

- calls and failed calls (failed calls are included in the totals);
- input, output, cached, cache-read, cache-creation and total tokens;
- the estimated cost in USD, computed from the current [model price table](../manual/model-prices.md).

The key itself is never sent. A key is identified by `keyHash`, the lowercase hex SHA-256 of the trimmed key, which is the same value Manager Server stores as `api_key_hash`. Usage without a client API key (no valid hash) is skipped and counted as a warning.

The rows go only to the receiver URL configured on the page. Every request to the receiver, including the position lookup, carries the service key entered for that receiver as `Authorization: Bearer <key>`. Nothing else leaves Manager Server, and the admin key is never involved.

## Settings

| Field                    | Meaning                                                                                                                                                                                                                                             |
| ------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Send usage automatically | Runs the export on a schedule. When off, nothing is sent on schedule, but a manual run is still possible.                                                                                                                                           |
| Receiver URL             | Base address of the receiver, for example `https://billing.example.com`. HTTPS is required; plain HTTP is accepted only for `localhost`, `127.0.0.1` and `::1`. The address must not contain a user name or password, a query string or a fragment. |
| Service key              | The bearer key issued by the receiver. Leave the field empty to keep the stored key; **Remove key** deletes it.                                                                                                                                     |
| Source name              | A stable name of this instance at the receiver: lowercase letters, digits and dashes, starting with a letter or digit, up to 32 characters (for example `cpa-main`). Do not change it once data has been sent.                                      |
| Interval, minutes        | How often a scheduled run starts: 1 to 60, default 5.                                                                                                                                                                                               |

Notes:

- The service key is encrypted in SQLite with `data.key`, like the CPA Management Key. It is never returned by the API, never written to the status and never logged. Back up `data.key` together with the database; see [Backup And Restore](./backup.md).
- **A changed receiver address needs the key again.** When a key is stored and the scheme, host or port of the receiver URL changes, the save is rejected with `service_key_required_for_new_receiver` until you enter the key again or remove it. A changed path on the same origin keeps the key. This prevents the key from being sent to a server it was not issued for.
- If `data.key` is lost or replaced, the stored key can no longer be decrypted: the page warns that it is unreadable, shows it as not configured, and the export does not run until the key is entered again.
- Enabling the export requires a valid receiver URL, a service key and a valid source name. A disabled export may be saved partially filled.
- Settings changes apply within 30 seconds; no restart is needed. The first scheduled run starts about 1 minute after Manager Server starts.

## Status And Warnings

The **Status** block shows:

- whether a run is in progress;
- **Last success**: when every upload of a run last succeeded, even if the run had warnings;
- **Last finished run** and **Last error**: the error of the last failed run, cleared by the next successful one. Error texts never contain the service key;
- **Last run**: scheduled or manual, hours read, rows sent and rows the receiver reported as changed.

Warnings are not errors. A run with warnings still counts as a success:

| Warning          | Meaning                                                                                                                                  |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| Skipped keys     | Rows without a valid key hash, that is traffic that did not use a client API key.                                                        |
| Dropped rows     | Rows that broke the receiver's limits (a negative or too large counter, a cost below 0 or above 10 000 USD). They are not sent.          |
| Incomplete hours | Hours whose raw events were already removed and could not be fully read. They are sent as `incomplete`, so the figures are lower bounds. |
| Capped catch-up  | The receiver was more than 14 days behind; older hours were not sent automatically.                                                      |

Dropped rows, incomplete hours and capped catch-up name the first affected hour; **Send from this hour** fills that hour into the manual run. Skipped keys do not name an hour.

Skipped keys, dropped rows and incomplete hours describe the last run only. The capped catch-up warning stays through later runs until a manual run from that hour or an earlier one succeeds. Each capped run also writes the hour to the Manager Server log.

## How A Run Works

1. Manager Server asks the receiver for the last hour it has for this source name.
2. It reads every hour from 6 hours before that point (or 6 hours before now if the receiver has nothing yet) up to the current hour, one hour at a time and oldest first. At most 14 days are read.
3. It uploads the totals in requests of up to 200 rows. Each request tells the receiver which hours are complete, so the receiver's position only moves after a whole hour was delivered.

Values are absolute totals of the hour, so sending the same hour again is always safe. A failed run changes nothing locally; the next run starts again from the receiver's position. On shutdown a running export is stopped and resumes on the next start.

Requests that the receiver rejects for rate limits (`429`) or marks as retryable (`503` with `retryable: true`) are retried up to 5 times. Any other error, a redirect or a timeout (60 seconds per request) fails the run.

## Manual Run

**Send now** starts a run immediately, also while automatic sending is off. It does not move the schedule.

- Leave **Start hour** empty to continue from where the receiver left off.
- Enter a start hour to re-send from that hour. The hour is read as UTC and rounded down to the full hour. It may not be in the future and must be less than 400 days old; it is not limited to 14 days.

A manual run is refused while another run is in progress, while the receiver URL, service key or source name is missing, or while Manager Server is shutting down.

## Receiver Contract In Brief

- `GET {receiver}/api/service/gateway-usage?source=<source>` with `Authorization: Bearer <service key>` returns `{ source, latestBucket, lastUploadAt }`, with nulls for an unknown source.
- `POST {receiver}/api/service/gateway-usage` with `Authorization: Bearer <service key>` and a JSON body: `source`, `generatedAt`, an optional `checkpoint` (the last hour fully sent) and `buckets`, each with an hour, its read time, an optional `incomplete: true` and per-key, per-model rows.
- Hours are UTC hour starts such as `2026-11-29T11:00:00Z`. Model ids longer than 200 characters are shortened to a prefix plus a hash.
- The body is strict JSON: unknown fields, a duplicate key and model inside one hour, or more than 200 rows are rejected.

## Known Limitations

- **All keys are exported.** There is no per-key selection; the receiver decides which keys it bills.
- **Only collected events are exported.** Requests that Manager Server's collector never received from the CPA usage queue are missing from the totals. Keep CPA's usage-queue retention high enough to survive Manager Server restarts.
- **Late events need a manual run.** Each run re-reads only the last 6 hours before the receiver's position. Events imported from JSONL, or arriving later than that, are sent only by a manual run started from their hour.
- **Cost is an estimate from the current price table.** Each run recomputes cost from today's model prices. The receiver bills the highest cost it has seen for an hour, so a price increase within the 6-hour lookback is charged and a later price decrease is not refunded.
- **A model without a price is exported with cost 0.** Add a price or an override on the [Model Prices](../manual/model-prices.md) page; the receiver can flag rows with tokens and zero cost.
- **Incomplete hours are rare.** They appear only when an hour's raw events were already removed and the per-key projection was not available.
