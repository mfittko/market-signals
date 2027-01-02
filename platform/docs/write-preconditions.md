# Write preconditions

A write to a versioned resource names the version it was based on. The control plane refuses a write whose base is stale, so two browser tabs or clients cannot silently overwrite each other's changes. Strategies use this convention first. Settings revisions (https://github.com/mfittko/market-signals/issues/282) reuse it.

## Field

- Name: `baseVersion`, an integer in the JSON request body.
- Value: the highest version number of the resource that the caller loaded.
- Token: the version number itself. There is no opaque etag.
- The server compares `baseVersion` with the current highest version inside the write's transaction. A strategy write and a settings write run inside db.Write, which makes the api's writes serial. A refused write stores nothing.

## Statuses and codes

| Case | Status | `code` |
|---|---|---|
| `baseVersion` equals the current highest version and any supplied `editedVersion` matches | `200` | none |
| A strategy save supplies an `editedVersion` that differs from the selected version | `409` | `stale_base_version` |
| `baseVersion` differs from the current highest version | `409` | `stale_base_version` |
| `baseVersion` is missing and the resource exists | `400` | `base_version_required` |
| `baseVersion` is missing (or `0`) and the resource has no rows yet | `200` (creates it) | none |

Only a create may omit `baseVersion`. A write that applies to an existing resource only (strategy activate and archive) returns `400` with `base_version_required` when the field is missing, before it reads the database. An empty request body counts as a missing field.

## Body shape

A refused write returns:

```json
{
  "error": "another tab or client changed this strategy",
  "hint": "reload to see the current version",
  "code": "stale_base_version",
  "currentVersion": 3
}
```

`base_version_required` returns `error`, `hint` and `code` without `currentVersion`.

A successful write returns `{"ok": true, "version": <n>}`, where `version` is the authoritative current highest version after the write. A strategy save also returns `name`.

## Strategy routes

| Route | Body |
|---|---|
| `POST /api/v1/strategies/{name}/versions` | `{"prompt": "...", "baseVersion": n, "editedVersion": m, "spec": {...}}`. Omit `baseVersion` only for a new name. Edits inherit scope (including nulls) and any omitted or `null` spec from the active, unarchived version, falling back to the latest version when none is active. An invalid spec returns `400` naming the field path. |
| `POST /api/v1/strategies/{name}/versions/{version}/activate` | `{"baseVersion": n}` |
| `POST /api/v1/strategies/{name}/archive` | `{"archived": true or false, "baseVersion": n}` |

The console sends the version it opened as `editedVersion`. The save transaction checks this against the version selected for inheritance. Older clients may omit it and get only the highest-version check. On conflict, `currentVersion` still reports the highest version.

Activate and archive do not raise the highest version. Two tabs that both activate or archive without a save in between do not conflict, and the last one wins.

The click on a copilot card for a strategy version sends no `baseVersion`. The api keeps the highest version that it read for the card and uses it as the base. The click is refused with `412` when a newer version exists, the strategy is archived or another version is active since then.

## Settings route

Settings are one resource with one revision counter, so the settings route uses the same rules with revision names. `GET /api/v1/settings` returns `revision`, the highest settings revision (`0` when nothing is stored). `PATCH /api/v1/settings` takes `baseRevision` next to the setting keys in the same JSON object, for example `{"port": 8787, "baseRevision": 4}`.

| Case | Status | `code` |
|---|---|---|
| `baseRevision` equals the current revision | `200` | none |
| `baseRevision` differs from the current revision | `409` | `stale_base_revision` |
| `baseRevision` is missing and the current revision is above 0 | `400` | `base_revision_required` |
| `baseRevision` is missing and the current revision is 0 | `200` (creates revision 1) | none |
| `baseRevision` is not an integer from 0 to 2^53-1 | `400` | `invalid_setting` |

The store compares the base inside db.Write, which makes settings writes serial, so of two saves with the same base that both change a value, exactly one succeeds. A save that changes nothing keeps the revision. A refused write stores nothing, even when its patch would change nothing. The `stale_base_revision` body names the current revision in `currentRevision`. The strategy route uses `currentVersion` for the same value. A successful write returns `{"ok": true, "revision": <n>, "changed": [...], "settings": {...}}`.

Three more rules protect the watched pairs. They compare `watchers`, or the default pair from `instrument` and `granularity` when no `watchers` entry has an instrument. A refusal returns `409`, names the pairs in `pairs` and stores nothing:

| Case | `code` | Recovery |
|---|---|---|
| The write removes the watched pair of an open Go paper position. A position without a timeframe needs every watched pair of its instrument. | `position_needs_pair` | Keep the pair watched until the position closes. The bot may be off: a disabled bot still settles its open position. The bot does not settle a position without a timeframe. A [balance reset](../../docs/job-owners.md#balance-reset) closes it together with every other open Go position. |
| The write leaves an enabled `bot.bots` entry without its watched pair. | `bot_needs_pair` | Add the pair to `watchers`, or disable the bot in the same write. |
| The write removes a watched pair of an enabled flat bot. A flat bot is a `bot` block with `enabled` set to `true` and no `bots` object. It trades the pairs in `bot.watchers`, or every watched pair when that list is empty. A write that enables a flat bot is refused only when it also removes such a pair. | `bot_needs_pair` | Keep the pair in `watchers`, or set `bot.enabled` to `false` in the same write. |

A write that makes an instrument of a [price source](../README.md#price-sources) other than `oanda` the default instrument answers `409` with `market_without_signals` and stores nothing. The same applies to a write that adds or enables a bot on such an instrument, except on a pair of Alpaca in M5, M15 or M30 ([Paper bots of Alpaca](../README.md#paper-bots-of-alpaca)). A flat bot with an empty `bot.watchers` counts as a bot on every watched pair. While any pair of Alpaca is watched, also in M5, M15 or M30, a write that enables such a bot or empties the list of an enabled one is refused with the same code. While such a bot is on, a new watched pair of Alpaca is refused in the same way. Name the pairs of the bot in `bot.watchers` or switch it off first. An enabled `bot.bots` entry of an older store on a pair that cannot have a bot can stay unchanged, be switched off or be removed. Every other change of it is refused with the same code. A new watched pair of Alpaca in another timeframe than M1, M5, M15 and M30 answers `400` with `alpaca_timeframe`, and one above the limit of 20 pairs answers `409` with `alpaca_pair_limit`. A new watched pair of an Alpaca instrument that is not stored, for example from a tab that is older than its removal, answers `409` with `alpaca_instrument_missing`. [Signal alerts of Alpaca](../README.md#signal-alerts-of-alpaca) names the recovery of all three. A write that only removes pairs is accepted, also above the limit.

A write that adds an instrument in use to `oandaHidden` answers `409` with `prices_in_use` and stores nothing. The body lists each use in `uses` with `symbol`, `use` and `recovery`, the step that ends the use. [Hidden instruments](../README.md#hidden-instruments) names all uses. The store checks the uses inside the write transaction and after the other changes of the same write, so one write can stop watching a pair and hide its instrument. Only a newly hidden instrument is checked. An instrument of the stored list that gets a use is shown again, and no write is refused for it. The box "OANDA prices" sends the loaded `oandaHidden` with one changed symbol and the loaded `baseRevision`.

A write that sets `oandaOff` to `true` answers `409` with the same code while a bot of an OANDA instrument is on or a paper or agent position of one is open. `uses` lists each of them. Switch the bot off, or wait until the stop or target closes the position. While `oandaOff` is `true`, a write that switches a bot on for an OANDA instrument is refused the same way. Set `oandaOff` to `false` first, or in the same write. A write that switches a bot off is accepted, also when another bot stays on. [Switch OANDA off](../README.md#switch-oanda-off) describes the effect.

`filterModel` gives the alert filter its own model: an object with exactly the fields `provider` (`openai` or `claude-code`) and `model`, or `null` to remove it. A missing, `null` or blank field, another field or another provider answers `400` with `invalid_setting`. A choice that cannot work answers `409` with `filter_model_unusable` and stores nothing. The text of the answer names the recovery:

| Case | Recovery |
|---|---|
| The write sets `openai`, and no `OPENAI_API_KEY` is stored after it. | Store the key first, or in the same write. |
| The write removes `OPENAI_API_KEY`, and the stored choice is `openai`. | Remove `filterModel` first, or in the same write. |
| The write sets `claude-code`, and the api found no `claude` program at its start, or `claudeBin` names another one. | Choose another model, or install the program and restart the api. |

The api checks the values first, then the base revision, and then whether the choice can work. A write that changes only `provider` or `OPENAI_BASE_URL` is not refused for the filter. The console card **Model of the alert filter** sends `filterModel` with the loaded `baseRevision`.

The operator route `PUT /api/v1/operator/bot-model-calls` takes no base revision. A change through it still raises the revision, so a console tab that loaded settings before it gets `409` on its next save. The tab that changes the paid decisions on the **Paper bots** card does not read the settings again. When the answer reports a change and its revision is the held revision plus 1, the tab takes this revision, so its next save works. In every other case, also after a lost answer, the tab keeps its old revision, and its next save gets `409` when the current revision differs.

The operator routes `PUT` and `DELETE /api/v1/operator/alpaca/key` connect and disconnect the [Alpaca test account](../README.md#alpaca-test-account). They also take no base revision, and each change is one revision. The tab that sends the change takes the new revision by the same rule. `PUT` has an own precondition: while an account is connected, it answers `409` with `alpaca_connected` and stores nothing. The write transaction checks this again, so two tabs cannot replace each other's account.

The operator route `POST /api/v1/operator/alpaca/test-order` stores the [test order](../README.md#test-order-at-alpaca). It reads neither a body nor a query, takes no base revision and changes no setting. One write transaction checks both preconditions and stores the order. Without a connected account, the route answers `409` with `alpaca_not_connected`. During an open stop, it answers `409` with `alpaca_stopped`. Both refusals store nothing. A repeated request while the order is `waiting` or `known` answers `200` and changes nothing. An order that is `refused` or `expired` waits again with the same ID.

The console checkbox in the card **Alerts and notifications** under **Settings → Notifications** sends `noTradeGateEnabled` and the loaded `baseRevision` to `PATCH /api/v1/settings`. A disabled gate stays off across restarts until you enable it again.

The switch, the strategy select and the allocation field of each bot on the **Paper bots** card send the loaded `bot` block with one changed field (`enabled`, `strategyName` or `allocationPct`) and the loaded `baseRevision`. The button **Add bot** on this card sends the loaded `bot` block with one new entry `{"enabled": false}` and the loaded `baseRevision`. One browser tab holds one settings revision for every control that saves to Go. On `stale_base_revision`, the control shows the conflict and a Reload button. After this refusal, the tab keeps its old revision until the operator presses Reload or opens the pages Bots, Alerts or Settings again, also when it changes the paid decisions, so it does not repeat a save against a fresh revision. The exceptions are the removal of an Alpaca instrument and a click on a copilot card for a paper bot or for the messages of a pair, which the next two paragraphs describe. Reload discards the drafts of every card, with one exception on the page Alerts: only the Reload button of the card "Signal values" discards the text typed in that card. The Reload button of the card "Signal alerts per instrument" keeps it.

The route `DELETE /api/v1/sources/alpaca/instruments/{ticker}` [removes an Alpaca instrument](../README.md#add-a-stock-or-fund-by-its-ticker) and takes no base revision. It raises the revision only when the removal changes a setting: `watchers`, `mutedPairs`, `instrument` or `bot`. When a bot of the instrument is on, no other pair is watched or a position was opened during the removal, it answers `409` with `instrument_in_use` and changes no setting. After a removal, also after a lost answer, the tab reads the settings again and holds the new revision. This read ends a shown conflict as Reload does, but it keeps the drafts of the cards. After a refused removal, the tab keeps its revision.

The click on a copilot card for a paper bot or for the messages of a pair takes no base revision. The api compares the state of that bot or pair with the card, so a save of another bot in between stays. The change raises the revision. After the click, also after a refused or an unanswered one, the tab reads the settings again and holds the new revision. This read ends a shown conflict as Reload does, but it keeps the drafts of the cards. The next Save of a draft changes only the fields that the operator edited, on the new revision. The **Paper bots** card sends the newly read `bot` block with the one changed field. The Save can replace a change that another tab made to the same field.

The console reads and saves every setting through this route. When the first read of a visit fails and the tab already holds settings, the pages Bots, Alerts and Settings show the cards with the held values, and each card shows the error. Without held settings, the pages Bots and Settings show the error and a Reload button and no card, and the page Alerts keeps the card "Signal alerts per instrument" and shows the read error and its Reload button in that card. The card "Signal values" on the page Alerts is not shown without held settings. The model, notification, filter and prediction cards of the Settings page and the card "Signal values" save their changed fields through `PATCH /api/v1/settings` with the loaded `baseRevision`, under the rules above. A refused save keeps the draft. The watcher card, the alert toggle on an instrument page and the box "Signal alerts" of each bot on the page Bots save `watchers` and `mutedPairs` the same way, and each of them shows its own refusal. `mutedPairs` is a list like `watchers`. It stops the flip and impulse messages of exactly its pairs and no other message. A box is ticked when its pair is watched and not muted. Ticking a box adds the pair to `watchers` when it is missing and removes its mute. Clearing a box removes the pair from both lists. When the api refuses that with `position_needs_pair` or `bot_needs_pair` and `pairs` names this pair, the control adds the pair to `mutedPairs` on the same `baseRevision`, so the pair stays watched without its alerts. Any other refusal is shown and mutes nothing. The default pair counts as watched while no `watchers` entry has an instrument. A toggle that would leave no pair sends no request and says that one pair stays watched. The alert feed and the prediction panel read the Go settings on their own. These reads do not change the revision that the tab holds.

Go uses the flat `model` value for the active provider when `models` has no entry for it. The model card shows that value. A save that changes the model or the provider moves the value into `models` and clears `model`. While no provider is active, such a save deletes the value, because no provider owns it. The card sends a typed key only when the provider of that key is selected. A key that was not sent stays in its field. The card lists `pi` or `anthropic` only while that provider is active, because Go cannot run them.

Go does not read `data/settings.json`. The settings route has no key that resets a halt. The paper account has its own reset route, `POST /api/v1/operator/paper/reset-halt` (see [Job owners](../../docs/job-owners.md#bot)).

## Console

`api()` in `platform/web/lib/api.ts` attaches `status`, `code` and the parsed `body` to the error it throws. On `stale_base_version`, the strategies page shows the server text with the current version and a Reload button. The draft text stays until the operator presses Reload. Reload fetches the strategy again. When the operator opened another strategy before the conflict arrives, the page shows the name of the refused strategy and the server text, without the current version number and without a Reload button. When that other strategy failed to open, its name and its error stand before this text. The console never merges a stale draft.
