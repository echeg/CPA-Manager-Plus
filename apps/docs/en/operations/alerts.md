---
title: Alerts
description: Telegram alerts from Manager Server for failing Claude and Codex subscriptions, low pool capacity, a forecast pool exhaustion and the API-key fallback.
---

# Alerts

Manager Server can send Telegram messages when a Claude or Codex subscription stops answering, when a provider's subscription pool runs low or is forecast to run out, and when requests go to the API-key fallback. No browser needs to be open. Every alert sends one message when it starts and one recovery message when it ends.

Alerts are part of Manager Server mode and are **off by default**. While they are off, Manager Server does not poll CPA for them and sends nothing.

Open them from **System Info → Alerts**, or directly at `#/system/alerts` in a Manager Server-hosted panel.

## Where The Data Comes From

- **Usage events** that the collector already receives: failures and successes of each credential, and requests served by an API-key fallback.
- **A poll of CPA every 60 seconds**: `GET /v8/management/credentials` (enabled, blocked and unavailable credentials, `next_retry_after`, the last quota headers) and `GET /v8/management/routing/profiles` (which API-key credential is the fallback of which profile).

The CPA connection is the one Manager Server uses for everything else: the environment first, then the connection saved in the panel. No CPA change is needed.

**API-key fallback** comes from usage events, and so does **Subscription down**, except for subscriptions CPA itself took out of rotation (see below). Both need usage collection to be running (Request Monitoring shows new requests). Without it, only pool capacity, pool forecast, CPA unreachable and the poll-based part of subscription down are reported.

## Alert Kinds

| Kind              | Fires when                                                                                                                                                                                       | Severity           | Ends when                                                                     |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------ | ----------------------------------------------------------------------------- |
| Subscription down | A Claude or Codex subscription (OAuth) credential has at least 3 counted failures (401, 403, 408, 5xx, network error) and no success for the **down after** time, or the CPA poll has shown it out of rotation for an auth failure for the **down after** time. | critical           | The next successful request (or, for an auth failure, a poll that no longer shows it), or the credential is removed or disabled in CPA. |
| Pool capacity     | The enabled subscriptions of a provider that are neither quota-blocked nor unavailable drop to the **capacity threshold** or fewer. The message has "N of M" and the soonest reset.               | warning; critical at 0 | More subscriptions than the threshold are available again, or the provider has no enabled subscriptions left. |
| Pool forecast     | The weekly limits of a provider's pool are forecast to run out within the **forecast horizon**.                                                                                                   | warning            | The forecast moves past the horizon plus a margin (a tenth of the horizon, at least 1 h). |
| API-key fallback  | A request is served by the API-key fallback of a routing profile, or a Claude request is moved to Codex.                                                                                          | warning            | The **fallback quiet window** passes without such requests; the message has the request count and duration. |
| CPA unreachable   | The CPA poll has failed for 5 minutes.                                                                                                                                                           | critical           | The next successful poll.                                                     |

Notes:

- An auth failure is what CPA reports for a subscription it no longer routes to: a refresh token that needs a new sign-in, a 401, 402 or 403 cooldown, or a ToS suspension (CPA disables the credential itself; it stays down rather than counting as disabled). After such a failure CPA sends few or no requests to the credential, so the 3-failure rule alone would report it late or never. The message ends with CPA's status, for example `CPA status: unauthorized (refresh token invalid)`.
- 429 and other 4xx answers never count as a failure. A single subscription hitting its own limit is not reported; limits show up only at pool level, through capacity, forecast and fallback.
- A capacity change between warning and critical sends a message in both directions.
- A long alert is not repeated. Each start, severity change and end is one message.
- While CPA cannot be polled, capacity and forecast keep their last state instead of resolving.
- A recovery message says why the alert ended: a down subscription that was disabled or removed in CPA is reported as disabled or removed, not as answering again, and a capacity alert of a provider with no enabled subscriptions left ends with "no enabled subscriptions left in the pool". A forecast message whose expected run-out time has already passed says the pool was forecast to run out by that time.

## Settings

| Field                          | Meaning                                                                                                                                                       |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Send alerts                    | Turns alerts on. Enabling requires a readable bot token and a chat ID.                                                                                        |
| Bot token                      | The token of your Telegram bot, such as `123456:ABC-def_ghi`. Leave the field empty to keep the stored token; **Remove token** deletes it.                    |
| Chat ID                        | A numeric chat ID such as `-1001234567890`, or the `@channel` username of a public channel.                                                                   |
| Message language               | Russian (default) or English. Times in messages use the server's local time zone.                                                                              |
| Capacity threshold             | Warn when this many available subscriptions or fewer remain in a pool: 0 to 50, default 1. No available subscription is always critical.                        |
| Forecast horizon, hours        | Alert when the pool is forecast to run out within this many hours: 1 to 72, default 12.                                                                        |
| Down after, minutes            | How long a credential must fail without a success before it is down: 1 to 60, default 5.                                                                       |
| Fallback quiet window, minutes | A fallback episode ends after this many minutes without fallback requests: 1 to 240, default 15.                                                               |
| Alert kinds                    | One switch per kind, all on by default. A kind turned off sends nothing, and its open alerts are dropped without a message.                                   |

Notes:

- The bot token is encrypted in SQLite with `data.key`, like the CPA Management Key. It is never returned by the API, shown on the page or logged. Back up `data.key` together with the database; see [Backup And Restore](./backup.md).
- If `data.key` is lost or replaced, the stored token can no longer be decrypted: the page warns that it is unreadable and no alert is sent until the token is entered again. Saving other settings with the token field empty keeps the encrypted token, so restoring the original `data.key` makes it readable again.
- **A save is refused when the settings were saved elsewhere meanwhile** (`settings_changed`). The page then shows the latest settings with your unsaved edits; review them and save again.
- Turning alerts on, turning a kind back on, the first start without saved alert state, and a changed CPA address all take the current conditions over silently. You get messages for later changes, not a burst of alerts that were already true.

## Telegram Setup

1. In Telegram, open [@BotFather](https://t.me/BotFather), send `/newbot` and follow the prompts. BotFather answers with the bot token.
2. Send the new bot any message, or add it to a group or as an admin to a channel. A bot cannot write to a private chat that never talked to it.
3. Find the chat ID: open `https://api.telegram.org/bot<token>/getUpdates` in a browser and take `result[].message.chat.id`. A private chat has a positive number, a group a negative one such as `-1001234567890`. Keep this URL private: it contains the token.
4. On **System Info → Alerts**, enter the token and the chat ID, pick the language and save.
5. Press **Send test**. It uses the saved token and chat ID, also while alerts are still off. Then turn on **Send alerts** and save again.

## Status

The page shows:

- **CPA data**: the time of the last successful CPA poll and the latest poll error, or "CPA connection is not configured" while Manager Server has no CPA connection;
- **Last delivery**: when the last message was delivered or why it failed. Error texts never contain the token;
- **Waiting for delivery**: messages that Telegram has not accepted yet;
- **Forecast**: one line per provider: the expected time until the pool runs out, "not within N h", or "insufficient data";
- **Current alerts** and **Recent alerts** (the last 50, with their delivery state).

In **Recent alerts**, the delivery column shows **Pending** while a message is still being retried; its last error is visible under **Last delivery**. It shows **Failed** only once the message was given up: after 24 hours, when the delivery queue was full, when alerts or its kind were turned off, when a settings change could not be saved with the alert state before a restart, or when the CPA connection changed (see [Delivery](#delivery)). A message Telegram accepted while alerts were being turned off shows as delivered.

The status refreshes every 30 seconds.

## Delivery

Messages go only to the Telegram Bot API (`sendMessage` on `https://api.telegram.org`, or the address set in `CPA_MANAGER_ALERTS_TELEGRAM_BASE_URL`) for the configured chat. Telegram rate limits (`retry_after`) and server errors are retried within one minute; a longer `retry_after` holds the deliveries to that bot and chat back until it has passed (a successful **Send test** to that bot and chat ends it early). Only a Bot API answer with `ok: true` counts as delivered. A message that is still not accepted stays pending and is retried on later polls, in order, for up to 24 hours; after that it is marked as failed in the history. Saving the settings stops a polling round before it evaluates and a delivery round before its next message, and starts a new round with the saved settings, so a new chat, a changed threshold or **Send alerts** turned off applies at once.

At most 200 messages wait for delivery. Beyond that, the oldest are marked as failed ("dropped: delivery queue full"). Saving alerts off drops the messages still waiting for delivery (the history shows them as failed, "dropped: alerts were turned off"); when they are on again, the conditions that are true at that moment are taken over silently, without a message, also after a restart in between. If the alert state could not be saved after such a change, the next start finds it older than the settings and drops its waiting messages the same way ("superseded: a settings change was not saved with the alert state"). Saving one kind off drops its waiting messages in the same way ("dropped: the alert kind was turned off"). Alerts that stop for another reason, such as an unreadable bot token, drop their waiting messages when they resume ("superseded: alerts were re-enabled"), and a changed CPA connection drops the messages about the previous CPA ("superseded: the CPA connection changed"); its alerts leave **Current alerts** at once, without a message.

A message can contain provider names, credential labels (often account e-mails), HTTP status codes, a short failure summary from the usage event (truncated to 200 characters; the raw failure body is never sent), pool counts and forecast figures. API keys, tokens and request content are never sent.

Each message is saved as pending before it is sent and removed once Telegram accepts it; nothing is sent while that save fails, and each delivery is saved before the next message goes out. A crash between Telegram's answer and that save sends the same message once more after the restart. On shutdown Manager Server gives a message in flight up to 10 seconds to finish and saves the alert state; a message cut off there is sent after the restart.

## Forecast In Brief

- Only the weekly window is used: the Claude 7-day limit and the longest Codex window of at least one day (the 5-hour window never stands in for a missing weekly one).
- Each credential's burn rate is its usage change over the last 6 hours. Codex credentials are weighted by plan (plus 0.05, pro 5x and business premium 5x 0.25, pro 20x 1, unknown 1); every Claude credential weighs 1.
- Pool demand is assumed constant: CPA moves the traffic of an exhausted credential to the others, so a newly blocked credential's recent usage stays in the pool's burn rate. A credential's capacity comes back at its reset.
- A blocked credential counts as fully used until its block ends. A block that ends before the weekly reset (a 5-hour limit or a per-model cooldown) gives back only the weekly capacity the credential has left; the rest comes back at the weekly reset.
- A subscription CPA took out of rotation for an auth failure (a sign-in is required, or a 401, 402 or 403 cooldown) adds no capacity until a poll shows it back in rotation, even after its weekly reset. Its recent usage stays in the pool's burn rate.
- The pool is simulated forward in 15-minute steps up to the horizon. A pool whose every subscription is blocked is reported as empty now.
- A firing forecast alert ends only once the pool lasts past the horizon by a margin of a tenth of the horizon, at least 1 hour (1.2 h for the default 12 h). A burn rate that wobbles while the run-out time crosses the horizon therefore does not send a series of alert and recovery messages.

## Known Limitations

- **Forecast warm-up.** Forecast samples are kept in memory only. After a restart a provider's forecast shows "insufficient data" for about 1 hour, until every non-blocked credential of that provider has at least 1 hour of samples. A non-blocked subscription with no quota data yet (no request through CPA) keeps its provider at "insufficient data" until it serves a request. While either provider shows "insufficient data", forecast alerts neither fire nor resolve for both providers; the page still shows the other provider's forecast.
- **Claude credentials all weigh 1.** Manager Server does not look up Claude plans, so a mixed Max 5x / 20x pool is not weighted and the forecast can differ from the panel's quota totals.
- **Quota is observed only from traffic through CPA.** CPA updates a credential's quota headers only when a request passes through it. An idle credential keeps its last value, and usage from outside CPA is seen only after the next request.
- **Fallback detection depends on routing profiles.** Usage records do not mark the fallback. An API-key request counts as fallback only when the routing profile of its client key (or the shared profile) names that credential as its API fallback. Until the first successful routing poll, API-key requests are ignored. An answer without the shared profile's providers counts as a failed routing poll, so the last good profiles stay in use. While CPA reports routing profiles as unsupported (Home or a scheduler plugin routes the requests), no request counts as fallback.
- **A credentials list without auth indexes counts as a failed poll.** While its auth manager is unavailable, CPA lists only the auth files on disk, without their auth index or state. That answer says nothing about the pool, so it neither resolves down nor capacity alerts; it counts towards **CPA unreachable** like any other failed poll.
- **No alerts for individual 429s.** Only the pool kinds report limits.
- **A crash can repeat one message**, as described under [Delivery](#delivery).
- **One chat.** Alerts go to one Telegram chat; there are no other channels.
