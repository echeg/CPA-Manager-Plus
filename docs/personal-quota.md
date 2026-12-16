# Personal quota workbench

This fork combines CPA-Manager-Plus v1.14.6 with the quota workbench from
[echeg/Cli-Proxy-API-Management-Center](https://github.com/echeg/Cli-Proxy-API-Management-Center)
at `4f9ee96`. The ported MIT components retain their attribution in `LICENSE`.

## Features

The **Quota** navigation item (`#/quota`) includes compact cards, Ledger and timeline
views; provider totals; a default routing profile (sticky session and its TTL, pool
selection slots, and per provider a Subscription or API key mode, a preferred
subscription and a fallback to a Codex subscription (Claude only) or to the profile's
API key, or the legacy routing strategy on older backends); routing profiles per
client API key, each provider of which can be switched off to limit a key to one
provider;
adding and deleting client API keys; the Codex speed (Standard, Fast or Ultrafast)
of every routing profile, with a speed table for the Default profile and every key;
per-account soft/hard quota reserves; Codex reset credits and Claude reset grants
with expiry dates; inline reset confirmation; CPA cooldown clearing after a
confirmed reset; refresh on entry; and privacy masking.
Reserve editing is available directly on the quota cards.

A Claude account can hold several reset grants at once, for example a full limit
reset and a few model-launch resets. When there are at least two grants and at least
one can be used, the **Use a reset…** confirm step lists them as radio options under
**Reset to use**, soonest expiry first, each with its own count ("2 of 3 left ·
clears 5-hour + 7-day"). The grant Anthropic recommends carries a "recommended"
badge, even when it is disabled. It is preselected when it can be used; otherwise
the usable grant with the lowest id is. Confirming without a change spends the same
grant as before. Grants that cannot be used now are shown disabled with the reason
(paused, not usable right now, only usable at a limit, not started yet). The
confirmation text names the chosen grant; the "N resets will remain" note still
counts every grant on the account. The list locks while the claim runs. Each open
starts from that default grant again, after Cancel, Esc, a finished claim or a
refresh alike. With one grant, with no usable grant, or while a pending claim is
retried, the step has no list; a retry always stays on its original grant. Codex has
no such choice: OpenAI decides which reset credit is spent.

The **Guide** navigation item (`#/guide`, last sidebar block after System Info) shows
three interactive diagrams of this fork's routing: request routing by client key
(routing profile → sticky session → preferred account → pool selection → per-provider
fallback to a Codex subscription or an API key), credential selection inside the pool,
and routing with API keys (API key mode and the API-key fallback). They are static pages bundled into
the panel and never call the backend; the behaviour they describe needs the custom
backend (see [Routing profiles per API key](#routing-profiles-per-api-key)). The
diagrams are generated with archify from the JSON sources in
`apps/web/src/features/guide/diagrams/`.

The existing Accounts, Analytics, Monitoring, Usage Maintenance, OAuth, configuration,
plugin and account automation screens remain available. Usage Maintenance also gains
a read-only [CPA logs](#cpa-logs-storage) card. This is one CPAMP panel with
one CPAMP database connected to the existing CPA inference server.

## Connection and compatibility

Use the normal CPAMP setup flow to save the CPA endpoint and CPA management key.
Log into the panel with the **CPAMP admin key**. The Manager Server forwards
`/v8/management/*` to the saved CPA endpoint and substitutes the CPA management key
server-side. The browser never needs that upstream key.

The quota workbench requires the custom v8 API implemented by
[echeg/CLIProxyAPI](https://github.com/echeg/CLIProxyAPI), including nested config,
credential fields, subscription routing, per-key routing profiles and selection
slots, quota API calls and cooldown clearing. A backend without routing profiles
keeps the legacy Quota toolbar, without the Profiles and Keys buttons. Stock CPA installations
without these endpoints cannot provide the custom workbench. CPAMP's existing v0
client and screens remain unchanged; the Quota page only reads the v0 Claude and Codex
API-key lists to name upstream API keys (see
[Per-provider mode and API-key fallback](#per-provider-mode-and-api-key-fallback)).

Credential mutations through v8 reuse CPAMP's mutation locks and manual-action
ownership handling. A quota reserve, a CPA runtime cooldown, and an account disabled
by CPAMP automation are separate states; a reserve edit does not enable a disabled
account. Connection changes invalidate in-flight workbench reads and cached quotas.

## Staged soft reserves

Each Codex or Claude account can have up to three descending reserve thresholds.
For example, `soft1 = 30%`, `soft2 = 15%`, and `soft3 = 5%` produce these levels:

| Remaining quota | Level |
| --- | --- |
| At least 30% | Normal (0) |
| At least 15%, below 30% | soft1 |
| At least 5%, below 15% | soft2 |
| Below 5% | soft3 |

Soft levels rank the pool through the `reserves` selection slot, which is the
default primary slot: it keeps the eligible accounts at the lowest available level,
and the next slot chooses among them. A usable preferred subscription is taken
before the pool, even at soft levels 1-3; manual credential priority applies only
when `priority` is one of the slots. On an older backend without selection slots,
CPA picks the lowest available level first, then applies the manual preference,
credential priority and the legacy routing strategy. The level reflects the most
constrained usable subscription window. Window expiry or new observations
recalculate it; soft3 remains an available fallback. Existing session bindings
retain their account and cache. Disabled accounts and actual provider cooldowns
still take precedence.

Configure these thresholds in the inline reserve editor on the Quota page. The
backend advertises `quota_reserve_max_levels: 3` in its v8 credential response;
extra thresholds stay unavailable against older backends that would discard them.
The account badge displays the server's current level and configured thresholds.

The persisted policy is `{ "percent": 30, "mode": "soft", "steps": [15, 5] }`.
`percent` is soft1; `steps` contains zero to two additional thresholds, each an
integer from 1 to 99 and strictly lower than the previous one. An existing single
soft reserve remains a one-level policy; it never becomes soft2 or soft3 by itself.
Hard reserves keep their existing behavior and cannot have additional steps.

An explicit `steps: []` removes extra thresholds; `quota_reserve: null` removes
the whole reserve. A v8 client cannot silently replace a staged policy with a
legacy payload that omits its steps. This feature is maintained in CPAMP; the old
standalone management panel has no staged-reserve editor.

## Per-provider mode and API-key fallback

On a backend with per-provider routing (`routing.providers`), every routing profile
has one block per provider, Claude and Codex, below the shared stages (sticky
session and pool selection). Each block sets:

- **Mode.** **Subscription** routes through OAuth subscriptions only; API keys never
  join the pool. **API key** skips subscriptions: the chosen key serves every request
  of that provider and is billed for it.
- **Preferred subscription** (Subscription mode), as before.
- **Fallback** (Subscription mode). Claude: **Off**, **Codex** or **API key**; Codex:
  **Off** or **API key**. The Codex target keeps the **Automatic** / **Force Codex
  now** select and the model mapping table described in
  [Claude to Codex fallback](#claude-to-codex-fallback). The API-key target is tried
  only after a subscription round fails, does not bind the session (the next request
  tries subscriptions again), and is billed to that key.

Under **Fallback → API key**, choose an active key, turn on **Always use this API key**
and save the profile. This selects **API key** mode for that provider until you
change it, even after the panel closes. Turn off the same switch and save to restore
**Subscription** mode with the same key as the automatic fallback. The switch
works independently for Claude and Codex. Editing **Default** affects every client
key without its own profile.

Values hidden by the current mode or target, such as the mapping table, the chosen
key and the preferred subscription, stay in the profile, so switching back restores
them. API key mode is saved with `fallback.target: off`. A mapping table kept under
the API-key target makes CPA log a "mode and mappings are ignored" warning on each
config load; CPA still checks a table kept under target Off or in API key mode, so an
invalid hidden row blocks the save with a message in the block.

**Save is blocked** when API key mode or the API-key fallback has no key chosen, or
when the Codex target has an invalid mapping table. A provider without a configured
API key has its API key options disabled, with a link to AI Providers. A chosen key
that is disabled or no longer configured stays selected, marked `disabled` or
`unknown`, with a warning; such a profile can still be saved.

**API key labels.** CPA lists the keys it can route to in `api_credentials` of
`GET /v8/management/routing/profiles`, by `auth_index`. The panel names them from the
AI Providers key lists (`GET /claude-api-key` and `/codex-api-key` on the v0 API): a
key with a matching entry is shown as `<prefix or CPA label> · <masked key>`, plus
`· <host>` with a custom base URL; a key without one, or when those lists fail to
load, as `<CPA label> · <first 8 characters of auth_index>`. Raw upstream keys are
reduced to masks as soon as the lists load and never reach the rendered page.

**Codex speed.** On a backend that reports `speed` in the Codex block, the Codex
block of every profile editor has a **Speed** row below the fallback:

- **Standard**, **Fast** or **Ultrafast**, the service tier CPA requests for Codex
  subscription traffic of that profile. Ultrafast applies to models that offer it;
  models that offer only Fast use Fast, and other models get no speed tier.
- **Ignore the tier the client sends.** On: the profile's speed applies even when the
  client asks for its own tier. Off: the client's tier is used when one is left after
  CPA translates the request, and the profile's speed applies otherwise. The
  translation of a Responses request maps `fast` to `priority` and drops tiers it does
  not know, such as `flex` and `auto`, so such a request gets the profile's speed.

The row is disabled in API key mode, with an explanation: the profile neither sets
nor overrides the tier of requests billed to an API key. The stored values stay in
the profile and are shown, so switching back to Subscription restores them. The exception is a profile whose Claude
is enabled and falls back to Codex: CPA runs that fallback on Codex subscriptions with the profile's
Codex speed, so the row stays enabled in Codex API key mode, with a note that the
speed applies only to those Claude requests. A switched-off Claude sends nothing to
that fallback, so the row is disabled again. In Home mode or with a scheduler plugin
(`supported: false`) the Default profile's row stays enabled even with a stored API
key mode, because CPA ignores the mode there and keeps applying the default speed. Subscription mode with an API-key
fallback keeps the row enabled. The Claude block has no speed. Both fields are saved
as `speed` and `ignore-client-tier` in the Codex block, together with the rest of the
profile. A profile that does not set them runs Codex at Standard with the client's
tier respected; since a key profile replaces the default profile completely, a new
key profile starts with the default profile's speed and flag (see
[Routing profiles per API key](#routing-profiles-per-api-key)). On a backend without
`speed` the panel shows no speed controls and sends neither field.

**Enabled toggle.** On a backend that reports `disabled` in the provider blocks, each
provider block of every profile editor (Default and key profiles) has an **Enabled**
switch next to its title. Switching a provider off makes CPA refuse that provider's
requests for every key that uses the profile, so a key can be kept off Claude or off
Codex. The switches cover only Claude and Codex: requests to other providers, such as
Gemini, are not affected, so on a CPA that also serves other providers a key with
Claude off is not Codex-only. The rest of the block is disabled while the provider
is off, with a note that it is off for this profile, and the Speed row shows no mode
notes; the mode, API key, preferred subscription, fallback, mappings and Codex speed
stay in the profile, so switching it back on restores them unchanged. One exception:
the editor fills an empty Claude mapping list with the suggested rows, and every save
stores them, even one that only flips the switch. The flag is saved as `disabled` in
the provider block, together with the rest of the profile: `true` when off, and an
explicit `false` only for a provider that was off when the editor opened and was
switched back on in it. A provider that stays on gets no `disabled` in the save, so
CPA keeps the stored flag: a save from an editor opened before someone else switched
that provider off leaves it off, and the profile list then shows it off. A key that
owns no profile when the save is made (a new key profile, or one reset after its
editor opened) follows the Default profile, and a profile the save creates would
start with the provider on. So before a key save that leaves a flag out, the panel
reads the stored config (`GET /v8/management/config`): the file the save merges
into, which can be newer than the profiles CPA serves while a hand edit of it waits
for the hot reload. When the key owns no profile in that file, the save carries the
flag the Default holds there, read as CPA reads it: a hand-written `yes` or `on`
counts as `true`. The save is conditional on that read's `ETag` (`If-Match`), so CPA
refuses it when the config changed in between; the editor then says the
configuration changed, nothing is written, and the profiles reload. Behind a proxy
that drops or weakens the `ETag`, the save goes out unconditionally, as the other
editor saves do. Every key save, also a reset or one that sends both flags, first
reads the profiles again (at the same time as that config read) and writes nothing
when CPA no longer uses key profiles: Home mode or a scheduler plugin owns routing
now, or the backend no longer serves the route. A key profile save also writes
nothing when the backend offers the switch and the editor opened without it (CPA was
upgraded since, and a profile the save creates would start with both providers on),
or the other way round. When the upgrade lands between that read and the write, the
read after the write finds it: the editor says the profile was stored without the
switches, so a provider the Default profile has off may be on in it, and the profiles
reload with the switch. A Default profile save that sends a flag makes the same
check and writes nothing after Home mode or a scheduler plugin took over routing, or
on a backend without the switch; the editor then says the configuration changed and
the profiles reload, which locks the switches. When such a change is found by that reload, an open editor starts
over from the stored profile, so it never shows a switched-off provider that its next
save would leave out. When native routing becomes inactive between that check and the
write (Home mode or a scheduler plugin, both reported as `supported: false`), the read
after the write finds it: the editor then says CPA stored the change but does not
apply it until native routing is active again, and the profiles reload. For the
Default profile it names what CPA ignores there, the provider mode, fallback and
switches, since the rest of the Default profile, such as the Codex speed, still
applies. A save that fails without proof that CPA refused it (the write got no answer,
or the read after it failed or did not confirm it) may still have been stored. The
editor stays open and remembers the switch that save sent, in either direction, also
when the reload after the error failed and the editor still shows the stored value. A
provider that save switched off then counts as off: switching it back on and saving
writes it as on. One that save switched back on keeps Save available when it is
switched off again, so that can be saved too. A save that CPA refused, or that stopped
before its write, stored nothing, so the editor forgets the switch it sent: switching
it back and saving another field leaves the provider's flag out as before, and a
provider someone else switched off meanwhile stays off. CPA still checks every field
of a disabled provider, so an invalid field still blocks the save; the switch stays
usable, so the provider can be switched back on to fix it. Both providers may be
off; the editor then warns that CPA refuses every Claude and Codex request made with
the profile, and the profile still saves.

CPA answers a request to a disabled provider with 403 and the message `<provider> is
disabled by the routing profile of this API key` (a key profile) or `<provider> is
disabled by the routing profile` (the Default profile). The refusal covers streaming,
non-streaming and count-tokens requests, requests pinned to an account of that
provider, and Codex search and live sessions. A disabled Claude is refused even when
its block keeps a fallback to Codex; CPA does not translate its requests to Codex.
A disabled Codex stops the Claude to Codex fallback of the same profile in both
Automatic and Force Codex now, so while Claude is on and falls back to Codex, the
Claude block warns that this fallback will not run. A switch applies to new requests
and connections once CPA has reloaded the config. A Responses websocket that stays
open checks its pinned account at the start of every turn, so its next turn moves to
another account that can serve it or gets an `error` event with status 403, without a
reconnect. Only an open Codex duplex websocket, which forwards follow-up frames inside
its existing upstream stream, keeps running until it closes.

**Chain summary.** The profile list, the Keys modal and the editor footer show one
entry per provider: `Claude: <preferred or Automatic> → Codex`, `Claude: Codex
(forced)` (Force Codex now), `<Provider>: <preferred or Automatic> → API key`,
`<Provider>: API key <label>` (API key mode), `<Provider>: API key not chosen`, and
`<Provider>: <preferred or Automatic>` when the fallback is off, and `<Provider>: off`
for a provider switched off. A Claude block that falls back to a switched-off Codex
is shown without the fallback (`Claude: <preferred or Automatic>`), since CPA skips
it; the stored target is kept. In Subscription
mode a Codex speed of Fast or Ultrafast is added to the provider name, as in
`Codex (Fast): Automatic → API key`.

On a backend without per-provider routing the panel derives the blocks from
`claude-fallback` (Subscription mode, target Codex or Off), disables the mode control
and every API key option with "Requires an updated CPA backend", and saves
`claude-fallback` as before. Wherever routing profiles exist, the fallback is edited
in the profiles; the standalone toolbar fallback control appears only on a backend
without routing profiles.

## Claude to Codex fallback

On a backend with routing profiles, the fallback is part of each routing profile:
the Claude block of the default profile and of every key profile has the Codex
target (see [Per-provider mode and API-key fallback](#per-provider-mode-and-api-key-fallback)),
saved together with the rest of that profile. On a backend without routing profiles,
the legacy Quota toolbar includes **Claude → Codex fallback**; its switch applies immediately and preserves the mappings and selected mode when
turned off, and its settings button opens the model mapping editor. Initial suggestions
are `claude-opus-* → gpt-6-astra`, `claude-sonnet-* → gpt-6-sol`, and
`claude-fable-* → gpt-6-astra`; they are editable and are saved only on user action.

- **Automatic** tries the available Claude credentials first. After an unsuccessful
  credential round, respecting CPA's `max-retry-credentials` limit, CPA tries the
  configured Codex model instead of waiting for a Claude cooldown. Quota exhaustion,
  unavailable credentials, upstream 401/403/408/429/5xx errors, and transient transport
  failures qualify. Subsequent requests try Claude again; normal cooldowns still apply.
- **Force Codex now** sends matching requests directly to Codex, even when Claude
  is available. Unmapped requests keep their existing routing.

Source rules accept exact model IDs or a trailing `*`. Exact matches take precedence,
then the longest matching prefix. A target can include a reasoning suffix such as
`gpt-6-astra(high)`; an explicit target suffix overrides the source suffix. Account
suggestions are loaded from CPA, and fallback selects only Codex subscription credentials.
Conversation history, tools, session identity, and the client's protocol are preserved
by the existing CPA translators. Request monitoring retains the original requested model
and records the actual provider and model used for each upstream attempt.

Fallback is applied before a response starts. It never replays a partial response,
changes an explicitly pinned credential request, retries a malformed request, or ignores
client cancellation. It adds no response/idle timeout: a connection that stays open
without returning an error still depends on existing transport or client timeouts.
Home and scheduler plugins retain ownership of their routing.

This requires updating both this panel and the custom CPA backend. On an older
backend without the fallback endpoint the legacy toolbar control stays disabled.
Capability and model suggestions come from `GET /v8/management/routing/claude-fallback`.
Settings are saved through the v8 configuration API: on a backend with per-provider
routing under `routing.providers.claude.fallback` (the default profile) and
`routing.key-profiles.<key>.providers.claude.fallback`; on an older backend under
`routing.claude-fallback` and `routing.key-profiles.<key>.claude-fallback`, the
legacy block that `/routing/profiles` still reports with `enabled` true only for the
Codex target. The default is off.

```yaml
routing:
  claude-fallback:
    enabled: false
    mode: auto # auto or always; retained while disabled
    mappings:
      - from: claude-opus-*
        to: gpt-6-astra
      - from: claude-sonnet-*
        to: gpt-6-sol
      - from: claude-fable-*
        to: gpt-6-astra
```

## Routing profiles per API key

CPA routes each client API key through a profile: sticky session and pool selection,
then for Claude and Codex each whether it is enabled, the mode, the preferred
subscription and the fallback, plus the Codex speed and the ignore-client-tier flag
(see [Per-provider mode and API-key fallback](#per-provider-mode-and-api-key-fallback);
an older backend has a preferred subscription per provider and the Claude → Codex
fallback). A key without its own profile uses the default profile, which is the
global routing configuration. A key profile is a full copy: nothing is inherited
from the default.

**Toolbar.** On a backend that serves `GET /v8/management/routing/profiles`, the
Quota toolbar holds only the Codex speed button, the last-routed indicator for each
provider (the provider, the time of the latest selection, and the account in its
tooltip), and two buttons:

```text
[Codex speed: Fast] [Codex ● 10:52] [Claude ● 10:53] [Profiles] [Keys · 2]
```

**Codex speed: <speed>** names the default profile's Codex speed and opens the
[speed table](#codex-speed-table); a backend without `speed` has no such button.
**Profiles** opens the routing profiles modal. **Keys · N** opens the client keys
modal, where N is the number of client keys in `access.api-keys`. The
shared-profile controls (selection slots, session
affinity, TTL, preferred subscriptions, fallback switch and Save) are no longer in
the toolbar; the default profile is edited only in the Profiles modal, so it has a
single writer. **Profiles** and **Keys** are disabled until the first profiles load
finishes. If that load fails, they are enabled anyway, so the modal can show the
error and a retry button. The **Codex speed** button appears only once a load has
reported `speed`, so it is missing before the first load and after a failed one.
Opening any of the three modals reloads the profiles, and only one modal is open at
a time.

**Profiles modal.** The modal lists:

- **Default**, the profile of every key without its own. Its editor covers the whole
  profile and the sticky-session TTL, which is global: it applies to every profile and
  is shown, read-only, in the key editors. An empty or invalid TTL is rejected before
  any request. **Save** sends one `PATCH /v8/management/config` with
  `routing.selection`, `session-affinity`, `preferred-accounts` and `providers` (the
  complete block; a cleared `api-credential` is sent as `null`, and the Codex block
  carries `fallback.target` with `mode` and `mappings` as `null`, since CPA checks a
  stored Codex mode and mapping list under target off; an older backend gets
  `claude-fallback` instead),
  plus `session-affinity-ttl` only when it changed. It then reads
  `GET /v8/management/routing/profiles` back and compares the default profile, and
  when the TTL was sent also checks it in the config; it reports an error if CPA did
  not keep the same values. Every Save writes the complete `routing.selection`, even
  when only the TTL or sticky session changed. On a configuration with only the legacy
  `routing.strategy`, the first Save stores the derived selection (for example
  Reserves → Round-robin); `routing.strategy` stays in the file but is ignored from
  then on.
- One row per key with its own profile: its label, a one-line chain summary such as
  `Sticky session · Claude: work@example.com → Codex · Codex: API key team ·
  sk******yz · reserves → round-robin`, **Edit**, and **Reset to default**. Reset asks
  for confirmation, then deletes the key's profile with a `null` PATCH.
- **+ Profile for a key**, which picks a key that still uses the default and opens a
  new profile for it, started from a copy of the default profile. Sticky sessions,
  which providers are switched off, the provider modes, the fallbacks and the Codex
  speed and flag stay as they were until changed; an empty profile would silently turn them off and run Codex at
  Standard.

Only one editor is open at a time. In every editor, pool selection has two slots,
**Primary** and **On a tie**. Each accepts a narrowing criterion (Priority,
Reserves, Earliest reset, Most remaining) or a picker (Round-robin, Weighted
round-robin, Fill-first). A picker as primary chooses one account by itself, so the
tie-break slot is disabled, and an empty tie-break is sent as `null`. A
configuration without `routing.selection` shows its derived legacy selection, for
example `strategy: round-robin` appears as Reserves → Round-robin. Preferred
subscriptions list every account, including disabled and missing ones. A key
profile's **Save** writes the complete profile for that one key in a single
`PATCH /v8/management/config` and reads the profiles back; **Cancel** discards the
edit. A closed editor cannot be opened while the profiles reload.

**Keys modal.** Each client key row shows its label, a **Default** / **Own profile**
select, the chain summary, **Configure…** for a key with its own profile, and
**Delete**.

- Choosing **Own profile** switches to the Profiles modal with a new profile for that
  key; nothing is written until it is saved there. **Configure…** opens the key's
  existing profile the same way. The Profiles modal then shows **← Back to keys**.
- Choosing **Default** asks for confirmation and resets the key, as **Reset to
  default** does.
- **Delete** asks for confirmation, reads a fresh key list, and writes the list
  without the key. CPA then drops the key's profile, and the panel deletes its
  alias. The last client key cannot be deleted. A key is not deleted while the
  panel host is still being checked or cannot be confirmed, or, on a panel served by
  the Manager Server, while the alias list is loading or did not load. Such a refused
  delete, **Refresh**, and opening any of the three modals (Profiles, Keys, Codex
  speed) load an alias list that did not load again, so a retry passes once the
  Manager Server answers.
- The **Add a key** form at the bottom has a key field (hidden by default, with a
  show toggle), **Generate**, **Copy**, an optional **Alias**, and **Add**. A key may
  contain only visible ASCII characters without spaces, and a key already in the
  configuration is rejected. An alias must be non-empty, at most 120 characters and
  unique; it is checked before the key is written. Adding reads a fresh key list and
  writes the full list with the new key, then saves the alias. If the key was saved
  but its alias was not, the form clears and shows a separate warning; adding the
  same key again would fail the duplicate check. Aliases need the Manager Server;
  without it the alias field is unavailable.

Keys are written through the v8 configuration API: `GET /v8/management/config`,
then `PATCH /v8/management/config` with the complete `{"access": {"api-keys": [...]}}`
list. CPA's v8 API moves a legacy top-level list there and rejects the legacy field in
writes. The write starts from the stored entries, so an entry the panel cannot show
(an unquoted numeric key reads back as a number) is kept as it was. After each key
operation the panel reloads the config and the profiles, and updates the alias list
from the alias service's response.

**Errors.** If a key was removed on the Config page in the meantime (`400
unknown_api_key`), the panel says so and reloads the list. A rejected write (`422
invalid_config`) shows the backend's message with the raw key removed. A connection
change during a save discards the result, and a confirmation opened before a
connection change or before the toolbar unmounted sends nothing. A reload that fails keeps the last loaded
profiles and key list.

**How keys are shown.** A key is labeled by its alias from the Manager Server's
API key aliases, matched by SHA-256, when the panel is served by the Manager
Server. A key without an alias that is in the bridex CP format
`sk-bx-<instance name>-<32 base62>` is labeled with its instance name, whether or
not the Manager Server serves the panel. The name is the label in the Keys and
Profiles modals, monitoring and usage analytics; the modals and monitoring also show
the mask, while usage analytics shows the name alone. Every key of one instance has
the same name, so a name that another key's label also uses gets the key's mask, as
in `ecwowk (sk******yz)`; the modals and monitoring then do not show the mask a
second time. A name that contains `sk-`, `csk-` (Cerebras) or `sess-` followed by 6
or more characters (`sk-abcdef`, `team-sk-abcdef`) is shown masked, as an alias is.
The prefix counts only when no letter or digit comes before it, so words such as `task-runner`,
`risk-engine` or `assess-candidates` are shown as they are. The panel uses the same
rule wherever it masks text, such as failure summaries and account-action evidence;
there a prefix right after a JSON escape (`\n`), a hex or octal escape (`\x3d`,
`\075`), a percent-encoding (`%3D`) or a terminal color code (`ESC[31m`, also with
the ESC escaped or stripped) is still masked. A prefix that does follow a letter or
digit is masked too when a real key comes after it: 20 or more key characters with
at least 16 letters and digits in a row (`xsk-abcdef1234567890abcdef`). A long
hyphenated name (`task-runner-production-eu-west-1`, `task-<UUID>`) has no such run
and is shown as it is; an id such as `task-<32 hex digits>` has one and is masked. Any other key is shown as a mask such as `sk******yz`. The CP format is
produced by `bridex-cp`; if it changes, these labels fall back to the mask. Raw keys
stay in memory and in request bodies; they are never
rendered (except in the add form's key field before the key is added), logged,
placed in an error message, or placed in a request URL, because CPA writes request
paths to its log. Account names in the summaries follow the email privacy toggle.
Upstream API keys chosen in the provider blocks are named as described in
[API key labels](#per-provider-mode-and-api-key-fallback).

<a id="codex-speed-table"></a>**Codex speed table.** The table lists the
**Default profile** first, then every client key in configuration order, labeled
as in the Keys modal (alias, CP name or mask; never the raw key). Each row shows the
effective Codex speed and **Ignore client tier** flag: the key's own values, or the
default profile's when the key has no profile, and a **Default** / **Own profile**
badge on key rows. Each row has three speed buttons (Standard, Fast, Ultrafast) and
the flag switch; a click applies at once, without confirmation. A speed button is
activated only by a click, Enter or Space; arrow keys do nothing, so no keyboard
navigation writes.

- A change on the Default row saves the changed field of the default profile.
- A change on a key with its own profile saves the new value into that profile.
- A change on a key marked **Default** gives the key its own profile: a full copy of
  the default profile with the new value, because a key profile is a full copy and
  nothing is inherited from the default. The badge then reads **Own profile**. A
  key is returned to the default profile in the Keys modal.

Every save first reads the stored profiles again and decides on them, not on the
values the table was opened with. It writes nothing, and shows the stored values,
when the row's speed is no longer used (Codex switched off, or moved to API key mode
without an enabled Claude that falls back to Codex) or the row already gets the
clicked value, so a key marked
**Default** keeps the default profile when that already has the speed. Otherwise
the Default row sends only the changed field with one `PATCH /v8/management/config`;
PATCH merges objects, so every other field of the default profile, also one changed
in another tab, is kept, and the read-back checks that field. A key row write is
conditional: the panel reads the config (`GET /v8/management/config`) before it
reads the profiles again and sends its `ETag` as `If-Match`, so when the config
changed in between (another tab moved the key's preferred account or deleted its
profile), CPA answers 412, nothing is written, and the table shows the error and
the reloaded values. A key that owns a profile in that config gets only the changed
field, merged into its stored profile and checked on read-back: the `If-Match`
guarantees the profile still exists, so the merge cannot create a profile holding
only the speed, and no other field is sent. A key marked **Default** gets a complete
copy of the stored default profile with the new value, read back as the editors do.
The config read comes from the file and the profiles from the configuration CPA has
loaded; after an edit of the file they differ until CPA reloads it. When they
disagree on whether the key owns a profile, nothing is written and the table shows
the same error. A copy could still come from a default profile that such an edit has
changed, for example one edit that adds the key and moves the default profile to
another account, and would then route the key's requests to the old account. So
before a copy the panel sends an empty `PATCH`, conditional on the version it read:
a write makes CPA load the version it writes, so the profiles read after it show the
default profile of that version. When that is not the one copied, or that version no
longer uses key profiles (a scheduler plugin took over routing) or no longer serves the
speed, nothing else is written and the table shows the same error; otherwise the copy
is written,
conditional on the version the empty write produced. When the copy's read-back fails,
or shows another profile for the key or another default profile beside the copy, or
the copy's own write failed without proof that CPA refused it (a timeout, a proxy's
502 or 504, or CPA's 500 `write_failed`, which CPA also sends when the bytes reached
the file and only the sync failed), CPA may have kept the copy; the error then says
that the key may have its own profile, a copy that could not be confirmed, and the
reloaded table shows whether it has. The panel does not delete such a copy: CPA names
the version in its answer to a write by reading the file again, so an edit of the file
made right then could give a delete conditional on that version another writer's file,
and the delete would remove the profile that writer gave the key. **Reset to default**
in the Keys modal returns the key to the default profile. The same answer is why the
read-back also compares the default profile: in that race the copy can land beside a
default profile it did not copy. When the reload after a failed write fails too, the
table keeps the rows of the earlier load and the error adds that the values shown may
be out of date; the write's error stays shown until a reload succeeds, also when
**Refresh** fails again. A click on a key that the config read no longer
lists, because it was deleted elsewhere, writes nothing, shows that the key was
removed and reloads the key list, also when the click would change nothing. When the config read
carries no usable version (no `ETag`; a weak one, as a compressing proxy makes it,
while CPA matches `If-Match` strongly; or `*` or a list of tags, which CPA would
match against a newer config), a key row is not written at all and the table says
why: unconditional, the write could undo a change saved elsewhere after the reread
or bring back a deleted profile. Every CPA that serves the speed sends one strong
`ETag`, so this only happens when something between the panel and CPA changes it;
the key's profile editor still saves. A speed table save is refused, with the reason
and nothing written, while the default profile, or for a key that owns a profile also
that profile, keeps its Claude fallback in the old `claude-fallback` block beside an
empty `providers.claude.fallback` (a hand edit of the file can leave this shape). CPA
reads the fallback from the old block there, but drops that block on any write that
names the profile, the default profile on every routing write, and the fallback turns
off; a save of the whole profile in the editor sends the fallback and keeps it, so the
error asks to save that profile once in Profiles first. While a save runs,
every control is disabled. The rows always show the stored values: after a failed write the error is
shown above the table and the row keeps its stored speed. A row whose Codex mode is
API key is disabled with the reason, unless the profile's Claude falls back to Codex:
then the row stays editable, with a note that the speed applies only to that fallback.
A row whose profile has Codex switched off keeps its place, with the speed buttons and
the flag disabled and the reason that Codex is off and its requests are refused. A
switched-off Claude no longer counts as a fallback to Codex, so a row in Codex API key
mode whose Claude is off is disabled with the API key reason. A copy of the Default
profile written for a key marked **Default** keeps the stored `disabled` of both
providers.
In Home mode or with a scheduler plugin
(`supported: false`) the key rows are read-only and show the default profile's
speed and flag, which every request gets there, also for a key with its own profile;
the Default row stays editable, also with a stored API key mode, because CPA ignores
the mode there and keeps applying the default profile's speed. If a reload while the table is open
reports a backend without `speed`, the table shows a note in place of its rows and
offers no control, since a save there could not carry the speed.

**Read-only mode and older backends.** In Home mode or with a scheduler plugin, CPA
reports `supported: false`: per-key profiles are inactive. The toolbar is still the
slim one. In the Profiles modal the key rows are read-only and **Reset to default**
and **+ Profile for a key** are hidden. The Default row stays editable except the
mode and fallback of both provider blocks, which CPA ignores in this mode; the
preferred subscriptions and the Codex speed stay editable, and a Save keeps the
stored mode and fallback. The **Enabled** switch is locked like the mode, and a Save
sends no `disabled`, so CPA keeps the stored flags, even ones changed after the
editor opened. CPA does not enforce `disabled` in this mode, so a stored
off locks no other control and shows no off note or warning, and the speed table
ignores it; the chain summary still names it as off, as it names the stored mode. In the
Keys modal the profile select is read-only, while adding and deleting keys stay
available. A backend without `GET /v8/management/routing/profiles` (404) keeps
the legacy toolbar: the legacy strategy select, sticky-session
settings, preferred subscriptions, the fallback control and Save, with no
Profiles or Keys button. Keys on such a backend are managed on the Config page. A
backend with routing profiles but without per-provider routing keeps the slim
toolbar without the standalone fallback control; its provider blocks offer only
Subscription mode and the Codex target, and Save writes `claude-fallback`. A backend
whose provider blocks carry no `disabled` shows the **Enabled** switch on and locked,
with "Requires an updated CPA backend", and the panel never sends `disabled`.

This requires the custom CPA backend with per-key routing profiles
([echeg/CLIProxyAPI](https://github.com/echeg/CLIProxyAPI) `main` at `ced98b16`
or later); API key mode and the API-key fallback also need a build with
`routing.providers` and `api_credentials`, and the Codex speed needs a build with
`speed` in the provider blocks, which replaced the global
`oauth.providers.codex.fast-mode` flag (the panel no longer calls that path); the
**Enabled** switch needs a build with `disabled` in the provider blocks. The
Manager Server forwards the new
endpoint unchanged. Profiles are stored under `routing.key-profiles`, keyed by the
exact client key. A provider block without `mode` means `subscription`, without a
fallback `target` means `off`, without `disabled` means enabled, and a fallback
without `mode` means `auto`;
`api-credential` is a key's `auth_index`:

```yaml
routing:
  session-affinity: true
  selection: {primary: reserves, tiebreak: earliest-reset}
  providers:
    claude:
      mode: subscription
      fallback: {target: codex, mode: auto, mappings: [{from: claude-opus-*, to: gpt-6-astra}]}
    codex:
      mode: api
      api-credential: "codex-key-auth-index"
      fallback: {target: "off"}
      speed: fast # standard, fast or ultrafast; in API key mode it applies only to Claude's fallback to Codex
      ignore-client-tier: false
  key-profiles:
    "client-key-a":
      session-affinity: false
      preferred-accounts: {claude: "claude-account-index"}
      selection: {primary: priority, tiebreak: round-robin}
      providers:
        claude: {api-credential: "claude-key-auth-index", fallback: {target: api}}
        codex: {mode: subscription, speed: ultrafast, ignore-client-tier: true}
    "client-key-claude-off":
      providers:
        claude: {mode: subscription, fallback: {target: codex}, disabled: true} # refused with 403; settings kept
        codex: {mode: subscription, disabled: false}
```

An older backend stores the Claude fallback of a profile as
`claude-fallback: {enabled: false, mode: auto, mappings: []}` instead of
`providers`.

## Alerts

Manager Server can send Telegram messages about the Claude and Codex subscription
pools without an open browser. Configure it on **System → Alerts**
(`#/system/alerts`). Alerts are off by default; while they are off, CPA is not polled
and nothing is sent. The page also has a **Send test** button, the CPA data
freshness, the last delivery result, the current and the last 50 alerts, and the
latest forecast per provider. See also the public
[Alerts](../apps/docs/en/operations/alerts.md) page.

Data comes from two sources, with no CPA backend change: the usage events the
collector already receives, and a 60 s poll of CPA `/v8/management/credentials` and
`/v8/management/routing/profiles`. The CPA connection is the one Manager Server
uses (environment, then the connection saved in the panel). Every alert sends one
message when it starts and one when it ends; a long alert is not repeated.

| Kind | Fires when | Severity | Ends when | Default |
| --- | --- | --- | --- | --- |
| Subscription down (`down`) | an OAuth Claude or Codex credential has at least 3 failures counted (401, 403, 408, 5xx, network error) and no success for **5 min** (1..60) | critical | the next successful request, or the credential is removed or disabled in CPA | on |
| Pool capacity (`capacity`) | the enabled subscriptions of a provider that are neither `quota_blocked` nor `unavailable` drop to the **threshold 1** (0..50) or fewer; critical at 0. The text has "N of M" and the soonest `next_retry_after` | warning / critical | more subscriptions than the threshold are available | on |
| Pool forecast (`forecast`) | the weekly limits of a provider's pool are forecast to run out within **12 h** (1..72) | warning | the forecast moves past the horizon plus a margin (a tenth of it, at least 1 h) | on |
| API-key fallback (`fallback`) | a request is served by the API-key fallback of a routing profile, or a Claude request is moved to Codex | warning | **15 min** (1..240) pass without such requests; the message has the request count and duration | on |
| CPA unreachable (`cpa_unreachable`) | the CPA poll has failed for 5 min (time without polling, while alerts are off or no connection is set, does not count) | critical | the next successful poll | on |

- A capacity change between warning and critical sends a message both ways.
- 429 and other 4xx answers never count as "down". Single subscriptions hitting a
  limit are reported only through the pool kinds (capacity, forecast, fallback).
- Turning a kind off drops its open alerts and its undelivered messages silently.
  Turning it back on, enabling alerts (also when they were off only between two
  polls), the first start without saved state and a changed CPA address take the
  current conditions over silently, so no burst of old alerts is sent; enabling
  and a changed CPA address also drop the undelivered messages. A settings change
  whose alert state could not be saved drops them at the next start.
- Messages are in Russian (default) or English. Times are in the server's local
  time zone.
- A message that Telegram does not accept (only a Bot API answer with `ok: true`
  counts) is retried on the next polls for up to 24 h, then marked as failed in the
  history. A `retry_after` longer than one send holds deliveries back until it
  passes. Saving the settings stops a delivery round before its next message.

The forecast uses the weekly window only (Claude 7d; the longest Codex window of at
least a day, never the 5 h one). It
takes each credential's burn rate over the last 6 hours, weights Codex credentials by
plan (plus 0.05, pro 5x and business premium 5x 0.25, pro 20x 1, unknown 1),
assumes the pool demand stays constant (CPA moves an exhausted credential's traffic
to the others, so a newly blocked credential's recent burn stays in the pool), adds a
credential's capacity back at its reset, and steps forward in 15-minute steps. A
blocked credential counts as fully used until its block ends; a block that ends before
the weekly reset (5 h limit, per-model cooldown) gives back only the weekly capacity
left, the rest at the weekly reset. A pool whose every subscription is blocked fires
the forecast too ("empty now"). A firing forecast resolves only once the pool lasts
past the horizon by a tenth of it, at least 1 h, so it does not flap around the
horizon.

### Telegram setup

1. In Telegram, open [@BotFather](https://t.me/BotFather), send `/newbot` and follow
   the prompts. BotFather answers with a token like `123456789:AA...`.
2. Send your new bot any message (or add it to a group, or as an admin to a
   channel). A bot cannot write to a chat that never talked to it.
3. Find the chat id: open `https://api.telegram.org/bot<token>/getUpdates` in a
   browser and take `result[].message.chat.id`, for example `123456789` for a
   private chat or `-1001234567890` for a group. A public channel can use its
   `@channel` username instead. Keep this URL private: it contains the token.
4. On **System → Alerts**, paste the token and the chat id, pick the language and
   save. Press **Send test**; it uses the saved settings and works while alerts are
   still off. Then turn on **Send alerts** and save again.

The bot token is encrypted with `data.key`, like the CPA Management Key. It is never
returned by the API, shown on the page or logged. Leave the field empty to keep the
stored token; **Remove token** deletes it. If `data.key` is lost or replaced, the
page warns that the token is unreadable and nothing is sent until it is entered
again.

### Known limits

- **Forecast warm-up.** Forecast samples live in memory only. After a restart a
  provider's forecast shows "insufficient data" for about 1 hour, until every
  non-blocked credential of that provider has at least 1 hour of samples. A
  non-blocked subscription with no quota data yet (no request through CPA) keeps
  its provider at "insufficient data" until it serves a request. While either
  provider shows "insufficient data", forecast alerts neither fire nor resolve for
  both providers; the panel still shows the other provider's forecast.
- **Claude credentials all weigh 1.** There is no server-side Claude plan probe, so
  a mixed Max 5x / 20x pool is not weighted; the forecast can differ from the Quota
  page totals. Codex credentials use the plan from `X-Codex-Plan-Type`.
- **Quota is observed only from traffic through CPA.** CPA updates a credential's
  quota headers only when a request passes through it. An idle credential keeps its
  last value, and usage from outside CPA is seen only after the next request.
- **Fallback detection depends on routing profiles.** The fallback leg is not marked
  in usage records. An API-key request counts as fallback only when the routing
  profile of its client key (or the shared profile) names that credential as the
  `api-credential` with `fallback.target: api` and the provider is not in `api` mode.
  Until the first successful routing poll, API-key events are ignored, and while CPA
  reports the profiles as unsupported (Home or a scheduler plugin routes), nothing
  counts as fallback.
- **No alerts for individual 429s.** A subscription hitting its own limit is not
  reported; only the pool kinds are.
- **A crash can repeat one message.** Each message is saved as pending before it is
  sent (nothing is sent while that save fails) and removed after Telegram accepts
  it, before the next message is sent. A crash between Telegram's answer and that
  save sends the same message again after the restart.

## CPA logs storage

The Usage Maintenance overview (`#/usage-maintenance`) has a read-only **CPA logs**
card. It reads `GET /v8/management/observability/logs/storage` through the v8 quota
client and shows the total size of the CPA logs directory, the file count, the
`logs-max-total-size-mb` limit (or "no limit"), whether request logging is on, the
retention span and an approximate growth per day. The chip opens `/config`, where the
limit is edited.

`logs-max-total-size-mb` caps the **total** size of the top-level `*.log` and
`*.log.gz` files in the logs directory, not the size of each file. The card compares
those files (`capped_bytes`) with the limit. It warns when they reach 90% of the
limit, or when request logging is on and there is no limit. `total_bytes` also
counts nested and other files that the cleaner never removes.

The card loads separately from the page's usage and archive requests. A failing
call only changes the card; a failed refresh keeps the last size with an inline
error. A CPA build without the route answers 404, and the card then shows "—" with
a hint to update CPA. The route needs
[echeg/CLIProxyAPI](https://github.com/echeg/CLIProxyAPI) `main` at `84224e31`
or later. Demo mode serves a fixture
from `handleDemoRawRequest`, because the v8 client sends every call through
`requestRaw`.

## Build and verify

```sh
npm ci
npm run type-check
npm run lint
npm test
npm run build
npm run manager-server:test
(cd apps/manager-server && go test -race ./...)
VERSION=v1.14.6-personal.2 bash bin/release/package-native.sh
```

The native packaging script embeds the freshly built panel. Use the resulting
platform archive from `dist/native`, rather than downloading an upstream binary.
The upstream updater and installation commands refer to stock CPAMP; updates to this
fork should merge upstream changes, rerun checks, and build a new fork binary.

## Existing installations

Back up `usage.sqlite` using SQLite's online backup API, and preserve its adjacent
`data.key` and the admin-key file. Stop only the Manager Server, replace its executable,
and restart it with the same data directory and settings. This feature adds no
database migration and does not require reimporting usage history or moving CPA
credentials. Keep the previous executable for rollback.

For rehearsal, use a separate data directory and HTTP port. Do not run two Manager
Servers against the same database. Use fixtures for reset tests: redeeming a real
reset spends a provider credit.

When publishing through Tailscale, keep the inference routes pointing at CPA.
Forwarding all existing API traffic to Manager Server would break model requests.
A separate private Manager port is supported; the old panel page can redirect to it
without changing inference URLs.
