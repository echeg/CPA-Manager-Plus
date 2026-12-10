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

After the usage uploads, every run also sends the **key aliases**, the names Manager Server shows instead of masked client API keys, so the receiver can label the keys. For every alias it sends:

- the alias text;
- the `keyHash` of the key it names;
- the time the alias was last changed.

It also sends the key hashes of keys it knows but sends no alias for. Aliases that could be a credential are never sent; see [Key Aliases](#key-aliases).

The rows and the aliases go only to the receiver URL configured on the page. Every request to the receiver, including the position lookup and the alias list, carries the service key entered for that receiver as `Authorization: Bearer <key>`. Nothing else leaves Manager Server. The admin key is never sent as a credential, and an alias that holds it is dropped; see [Credential Filter](#credential-filter).

## Settings

| Field                    | Meaning                                                                                                                                                                                                                                             |
| ------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Send usage automatically | Runs the export on a schedule. When off, nothing is sent on schedule, but a manual run is still possible.                                                                                                                                           |
| Receiver URL             | Base address of the receiver, for example `https://billing.example.com`. HTTPS is required; plain HTTP is accepted only for `localhost`, `127.0.0.1` and `::1`. The address must not contain a user name or password, a query string or a fragment. The host must be a name of ASCII letters, digits, dots, dashes or underscores (enter an internationalized domain in its `xn--` form) or an IP address; an IPv6 zone such as `%25en0` is refused. |
| Service key              | The bearer key issued by the receiver. Leave the field empty to keep the stored key; **Remove key** deletes it.                                                                                                                                     |
| Source name              | A stable name of this instance at the receiver: lowercase letters, digits and dashes, starting with a letter or digit, up to 32 characters (for example `cpa-main`). Do not change it once data has been sent.                                      |
| Interval, minutes        | How often a scheduled run starts: 1 to 60, default 5.                                                                                                                                                                                               |

Notes:

- The service key is encrypted in SQLite with `data.key`, like the CPA Management Key. It is never returned by the API, never written to the status and never logged. Back up `data.key` together with the database; see [Backup And Restore](./backup.md).
- **A changed receiver address needs the key again.** When a key is stored and the scheme, host or port of the receiver URL changes, the save is rejected with `service_key_required_for_new_receiver` until you enter the key again or remove it. A changed path on the same origin keeps the key. This prevents the key from being sent to a server it was not issued for.
- If `data.key` is lost or replaced, the stored key can no longer be decrypted: the page warns that it is unreadable, shows it as not configured, and the export does not run until the key is entered again. Saving other settings with the key field empty keeps the encrypted key as it is, so restoring the original `data.key` makes it readable again; entering a new key or **Remove key** replaces it. An unreadable key still counts as stored when the receiver address changes.
- Enabling the export requires a valid receiver URL, a service key and a valid source name. A disabled export may be saved partially filled.
- **A save is refused when the settings were saved elsewhere meanwhile.** If another tab or operator saved the settings after the page loaded them, the save answers `settings_changed` instead of writing the old values back. The page then shows the latest settings with your unsaved edits; review them and save again. A field you changed to the value the latest settings already have, leading and trailing spaces aside, stops counting as edited and follows later changes again. A field that only writes the latest settings differently, such as the receiver URL with a trailing slash or an interval of `05` for `5`, keeps your text while they stay, and follows them once they change: saving it would put the previous value back. A pending **Remove key** ends once the page shows that no key is stored, for example because someone else removed it.
- When the page refreshes while you are typing a service key and the shown receiver address changes to another scheme, host or port, the typed key is discarded and the page asks for the key of the new address, because saving would otherwise pair your key with a receiver it was not entered for. A receiver address you typed yourself keeps your key; undoing that edit while the latest settings name a receiver on another origin discards the key the same way.
- Settings changes apply within 30 seconds; no restart is needed. The first scheduled run starts about 1 minute after Manager Server starts.

## Status And Warnings

The **Status** block shows:

- whether a run is in progress;
- **Last success**: when every upload of a run last succeeded, even if the run had warnings;
- **Last finished run** and **Last error**: the error of the last failed run, cleared by the next successful one. Error texts never contain the service key;
- **Last run**: scheduled or manual, hours read, rows sent and rows the receiver reported as changed;
- **Aliases**: the result of the last alias sync; see [Key Aliases](#key-aliases). A failed alias sync is not a failed run.

Warnings are not errors. A run with warnings still counts as a success:

| Warning          | Meaning                                                                                                                                                                |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Skipped keys     | Rows without a valid key hash, that is traffic that did not use a client API key.                                                                                      |
| Dropped rows     | Rows that broke the receiver's limits (a negative or too large counter, a cost below 0 or above 10 000 USD). They are not sent.                                        |
| Incomplete hours | Hours whose raw events were already removed and could not be fully read. They are sent as `incomplete`, so the figures are lower bounds.                               |
| Capped catch-up  | The receiver was more than 14 days behind; older hours were not sent automatically.                                                                                    |
| Expired hours    | Hours with usage that turned 400 days old while a long manual run was still reading or sending them. The receiver refuses them; they were not sent, or not completely. |

Dropped rows, incomplete hours and capped catch-up name the first affected hour; **Send from this hour** fills that hour into the manual run. Skipped keys and expired hours do not name an hour. Neither do dropped rows or incomplete hours whose first hour has since turned 400 days old: the receiver would refuse it as a start hour. Their counts stay. The page re-reads the status shortly after every full UTC hour, so an open page stops offering such an hour too.

Skipped keys, dropped rows, incomplete hours and expired hours describe the last run only. The capped catch-up warning stays through later runs until a manual run from that hour or an earlier one succeeds. A successful manual run from a later hour inside the gap sends the rest of it, so the gap then ends at that run's start hour. It is stored before the run's first upload, so it survives a crash in the middle of the run. Each capped run also writes the hour to the Manager Server log. Once hours of the gap are 400 days old the receiver refuses them: the warning then names the oldest hour that can still be sent and says that earlier hours are lost. Once every hour of the gap is that old, nothing of it can be sent any more: the warning disappears and the next run writes the lost hours to the Manager Server log. A manual run that clears the warning must send to the receiver and source name that are still configured when it finishes; if they were changed during the run, the warning stays for the new receiver.

## How A Run Works

1. Manager Server asks the receiver for the last hour it has for this source name.
2. It reads every hour from 6 hours before that point (or 6 hours before now if the receiver has nothing yet) up to the current hour, one hour at a time and oldest first. At most 14 days are read.
3. It uploads the totals in requests of up to 200 rows. Each request tells the receiver which hours are complete, so the receiver's position only moves after a whole hour was delivered.
4. It sends the key aliases, whatever the result of the uploads, once the receiver has answered step 1; see [Key Aliases](#key-aliases). This step never changes the result of the run.

Values are absolute totals of the hour, so sending the same hour again is always safe. A failed run changes nothing locally; the next run starts again from the receiver's position. On shutdown a running export is stopped and resumes on the next start.

An upload counts as delivered only when the receiver acknowledges it with `success: true`, the same source name and the number of rows sent, and, when the request marks hours complete, with a `latestBucket` at or after the last of them. Any other answer, also with status 200, fails the run. The position request likewise must answer for the same source name with `latestBucket` set to an hour or `null`. Only a manual run with a start hour accepts a `latestBucket` text that is not an hour, because it does not need the position: it sends its hours without marking them complete, so the position does not move, and scheduled runs keep failing until the receiver answers with an hour or `null`.

Requests that the receiver rejects for rate limits (`429`) or marks as retryable (`503` with `retryable: true`) are retried up to 5 times. Any other error, a redirect or a timeout (60 seconds per request) fails the run.

## Key Aliases

Every run, scheduled or manual, ends by sending the complete alias list of its source name to the receiver. The receiver treats the list as its whole picture of that source: an alias missing from the list is removed there, and an empty list clears them all. The list holds every stored alias that passes the checks below, also aliases of keys that are no longer configured in CPA, because the receiver still shows their usage.

### Credential Filter

An alias is a free text field, so someone may have pasted a key into it. Before sending, Manager Server drops every alias that could be a credential or that the receiver would refuse:

- an alias that equals or contains a configured client API key, the CPA Management Key or the receiver service key (the alias sync never sends the hashes of these two keys, also not when one of them is configured as a client key too: the alias of such a key is dropped);
- an alias that contains the Manager admin key. Manager Server stores the admin key only as a salted hash, so it checks every part of every alias against that hash; the admin key given in the configuration (`CPA_MANAGER_ADMIN_KEY` or its file, see [Admin Key](./configuration.md#admin-key)) is also looked for directly. Once a client API key, a part of an alias or the admin key of the configuration turns out to be the admin key, Manager Server treats the key like the Management Key above: its hash is never sent, and the alias of that key is dropped. Manager Server remembers that this hash is the admin key's, as a salted fingerprint rather than the hash itself, so the hash stays unsent after the key is removed from CPA's client list or from the configuration, also when the key gets its alias only later. A [Reset Admin Key](./reset-admin-key.md) keeps the remembered fingerprints: a key that once was the admin key stays unsent, also after a reset to another key: its hash is not sent, and an alias that contains the key is dropped, because every part of every alias is also checked against the remembered fingerprints. The CPA Management Key and the receiver service key are stored encrypted with `data.key` and may still work after an admin key reset or a move to another CPA or receiver, and a plain fingerprint would let a copy of the database test guesses of them. So when one of them is the admin key, its fingerprint is encrypted with `data.key` as well: it is remembered like any other admin key, while a copy of the database without `data.key` cannot test guesses of it;
- an alias that is itself a key whose hash Manager Server knows;
- an alias that looks like a token: a known secret format such as `sk-…`, `sk-ant-…`, `ghp_…` or `AIza…`, or any run of 32 or more letters, digits, `-` and `_` (a pasted key hash included);
- an empty alias, an alias longer than 120 characters as the receiver counts them (UTF-16 code units, so some emoji count twice), an invalid key hash or a missing change time.

Dropped aliases are counted as **filtered**. Their key hashes are sent without a name, together with the hashes of configured keys that have no alias.

The first rule needs the list of configured client API keys, which Manager Server reads from CPA (`GET /v0/management/api-keys`) over the CPA connection it uses (the one from the environment variables, or else the one saved in setup or the panel). **Without that list nothing is sent**: when no CPA connection is configured, CPA cannot be reached, rejects the Management Key or answers with a redirect, or its answer has no `api-keys` list, the alias sync is skipped with `client_keys_unavailable`, because the aliases cannot be checked. An empty key list (`"api-keys": []`) is valid. CPA, however, may answer `"api-keys": null` when it has no client keys, for example after the whole list was replaced with an empty one: that answer is not read as an empty list, so every alias sync is skipped with `client_keys_unavailable`, and the receiver keeps the aliases it last received until a client key is configured again.

Nothing is sent either when more than 1000 aliases pass the filter or the request would be larger than 1 MiB: a partial list would delete the rest at the receiver.

### Alias Sync Status

The alias step is best effort and kept apart from the usage export. Its failure does not fail the run, does not set **Last error**, and does not move **Last success**, the receiver's position or a capped catch-up. It uses the same service key, timeout, redirect refusal and `429`/`503` retries as the usage uploads, so retries can lengthen a run by a few minutes; **Last finished run** includes the alias step. When the run is stopped, the receiver URL, service key or source name is missing, or the position request fails or, on a run without a start hour (every scheduled run, and a manual run with the start hour left blank), answers a `latestBucket` text that is not an hour (the URL may not be the receiver at all, so it is sent no aliases), or when the receiver URL, service key or source name was saved anew while the run read the aliases (the aliases are filtered with the service key the run started with), no alias sync runs and the previous result stays.

The status API reports the last alias sync as `alias_sync`, for example:

```json
"alias_sync": {
  "outcome": "warning",
  "code": "not_supported",
  "at": "2026-12-10T10:00:00Z",
  "sent": 0,
  "filtered": 1,
  "stored": 0,
  "removed": 0,
  "rejected": 0,
  "receiver_base_url": "https://receiver.example",
  "source": "cpa-main"
}
```

`sent` and `filtered` count aliases on this side; `stored`, `removed` and `rejected` are the receiver's answer. The status never contains an alias, a key hash or the receiver's error text. It belongs to the receiver URL and source name it was sent to: after either one changes, `alias_sync` is `null` until the next run, and a result of a run during which they changed is not recorded. If the settings are saved while the alias sync reads the aliases and the client keys, that run sends no alias snapshot; the next run sends it. Each alias sync also writes one `[usage-export] alias sync:` line with the outcome, the code and the counts to the Manager Server log.

| Outcome   | Meaning                                                                                                                  |
| --------- | ------------------------------------------------------------------------------------------------------------------------ |
| `ok`      | The receiver stored the list.                                                                                            |
| `stale`   | The receiver already has a newer list for this source name, for example from another sender, and changed nothing. Not an error. |
| `warning` | The list was sent but not stored as a whole; see the code.                                                               |
| `skipped` | Nothing was sent; see the code.                                                                                          |

| Code                      | Outcome   | Meaning                                                                                                    |
| ------------------------- | --------- | ---------------------------------------------------------------------------------------------------------- |
| `not_supported`           | `warning` | The receiver answered `404`: an older receiver without the alias endpoint. Usage export is not affected. |
| `unavailable`             | `warning` | The receiver answered `503`: it cannot store aliases yet.                                                  |
| `http_<status>`           | `warning` | Any other error status, for example `http_401` or `http_413`.                                              |
| `invalid_response`        | `warning` | A success answer that does not match the receiver contract.                                                |
| `redirect`                | `warning` | The receiver answered with a redirect, which is never followed.                                            |
| `timeout`                 | `warning` | No answer within 60 seconds.                                                                               |
| `network`                 | `warning` | The connection to the receiver failed.                                                                     |
| `aliases_rejected`        | `warning` | The receiver stored the list but rejected some aliases; `rejected` counts them.                            |
| `too_many_aliases`        | `skipped` | More than 1000 aliases passed the filter.                                                                  |
| `body_too_large`          | `skipped` | The request would be larger than 1 MiB.                                                                    |
| `client_keys_unavailable` | `skipped` | The client key list could not be read from CPA, so the aliases could not be checked.                       |
| `aliases_unavailable`     | `skipped` | The local alias table, the admin credential or the stored export status could not be read.                 |

## Manual Run

**Send now** starts a run immediately, also while automatic sending is off. It does not move the schedule.

- Leave **Start hour** empty to continue from where the receiver left off.
- Enter a start hour to re-send from that hour. The hour is read as UTC and rounded down to the full hour. It may not be in the future and must be less than 400 days old; it is not limited to 14 days.
- A start hour later than 6 hours before the receiver's position skips hours that scheduled runs still send again, the receiver's last hour among them, which may have been read before it ended. Such a run sends its hours without marking them complete, so the receiver's position does not move and the next scheduled runs still send the hours before the start hour. When those 6 hours are already older than the receiver accepts, a start at the oldest accepted hour counts as covering them and moves the receiver's position.
- Reading and sending a long backfill, waits before a retry included, can take longer than the rest of the current hour. Hours that turn 400 days old meanwhile are not sent, or the rest of such an hour is not sent, because the receiver would refuse the whole request; the run reports them as expired hours, also when it fails or is stopped before sending them, and its other warnings do not name them. A start hour that turns 400 days old before the run starts reading moves to the oldest hour the receiver still accepts.

A manual run is refused while another run is in progress, while the receiver URL, service key or source name is missing, or while Manager Server is shutting down.

## Receiver Contract In Brief

- `GET {receiver}/api/service/gateway-usage?source=<source>` with `Authorization: Bearer <service key>` returns `{ source, latestBucket, lastUploadAt }`, with nulls for an unknown source.
- `POST {receiver}/api/service/gateway-usage` with `Authorization: Bearer <service key>` and a JSON body: `source`, `generatedAt`, an optional `checkpoint` (the last hour fully sent) and `buckets`, each with an hour, its read time, an optional `incomplete: true` and per-key, per-model rows.
- Hours are UTC hour starts such as `2026-11-29T11:00:00Z`. Model ids longer than 200 characters are shortened to a prefix plus a hash.
- The body is strict JSON: unknown fields, a duplicate key and model inside one hour, or more than 200 rows are rejected.
- `PUT {receiver}/api/service/gateway-key-aliases` with the same `Authorization: Bearer <service key>` and a JSON body: `source`, `generatedAt` (when the alias list was read), `aliases` (each with `keyHash`, `alias` and `updatedAtMs`, at most 1000) and an optional `otherKeyHashes` (at most 2000). The body is the complete alias list of the source. The receiver answers `{ stored, removed, rejected, stale }` and keeps the newest list per source by `generatedAt`.

## Known Limitations

- **All keys are exported.** There is no per-key selection; the receiver decides which keys it bills. The same holds for key aliases.
- **One alias sender per source name.** If another tool also sends aliases for the same source name, the receiver keeps whichever list is newer, and the two may disagree on which aliases to send.
- **Only collected events are exported.** Requests that Manager Server's collector never received from the CPA usage queue are missing from the totals. Keep CPA's usage-queue retention high enough to survive Manager Server restarts.
- **Late events need a manual run.** Each run re-reads only the last 6 hours before the receiver's position. Events imported from JSONL, or arriving later than that, are sent only by a manual run started from their hour.
- **Cost is an estimate from the current price table.** Each run recomputes cost from today's model prices. The receiver bills the highest cost it has seen for an hour, so a price increase within the 6-hour lookback is charged and a later price decrease is not refunded.
- **A model without a price is exported with cost 0.** Add a price or an override on the [Model Prices](../manual/model-prices.md) page; the receiver can flag rows with tokens and zero cost.
- **Incomplete hours are rare.** They appear only when an hour's raw events were already removed and the per-key projection was not available.
