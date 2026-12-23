# Write preconditions

A write to a versioned resource names the version it was based on. The control plane refuses a write whose base is stale, so two browser tabs or clients cannot silently overwrite each other's changes. Strategies use this convention first. Settings revisions (https://github.com/mfittko/market-signals/issues/282) reuse it.

## Field

- Name: `baseVersion`, an integer in the JSON request body.
- Value: the highest version number of the resource that the caller loaded.
- Token: the version number itself. There is no opaque etag.
- The server compares `baseVersion` with the current highest version inside the write's transaction. A strategy write and a settings write run inside db.Write, which makes the api's writes serial. The strategy and settings imports take the control-plane stack lock first, so they never write beside a running api. A refused write stores nothing.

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

Two more rules protect the watched pairs. They compare `watchers`, or the default pair from `instrument` and `granularity` when no `watchers` entry has an instrument. A refusal returns `409`, names the pairs in `pairs` and stores nothing:

| Case | `code` | Recovery |
|---|---|---|
| The write removes the watched pair of an open Go paper position. A position without a timeframe needs every watched pair of its instrument. | `position_needs_pair` | Keep the pair watched until the position closes. The bot may be off: a disabled bot still settles its open position. A Go position left open after a [rollback to Node](../../docs/job-owners.md#live-switch) closes only after `jobOwner.bot` is `go` again. Until then, only the settings import can remove its pair. The bot does not settle a position without a timeframe. While `jobOwner.bot` is `go`, a [balance reset](../../docs/job-owners.md#balance-reset) closes it together with every other open Go position. |
| The write leaves an enabled bot without its watched pair. | `bot_needs_pair` | Add the pair to `watchers`, or disable the bot in the same write. |

The settings import mirrors the engine file and is exempt from both rules.

The settings import and the operator routes `PUT /api/v1/operator/job-owners` and `PUT /api/v1/operator/bot-model-calls` take no base revision. A change through either operator route still raises the revision, so a console tab that loaded settings before it gets `409` on its next save.

The console checkbox under **Settings → Alerts and notifications** sends `noTradeGateEnabled` and the loaded `baseRevision` to `PATCH /api/v1/settings`. Startup and manual imports ignore this key. A disabled gate stays off across restarts until you enable it again.

While `jobOwner.bot` is `go`, each checkbox of the **Paper bots** card sends the loaded `bot` block with one changed `enabled` field and the loaded `baseRevision`. One browser tab holds one settings revision for every control that saves to Go. On `stale_base_revision`, the control shows the conflict and a Reload button. The tab keeps its old revision until the operator presses Reload, so it never repeats a save against a fresh revision. Reload discards the drafts of every card.

`POST /api/v1/engine/settings` imports the engine file after the engine accepts the save. The response then carries `X-MS-Settings-Revision: <before> <after>`, the store revisions before and after that import. A tab that holds `<before>` moves to `<after>`, so its own engine save causes no conflict. A tab that holds an older revision keeps it. Without the header, no import succeeded.

`GET /api/v1/settings` also returns `engineFile`, which is true while `MS_SETTINGS` names an engine settings file. When it is false, the model, notification, filter and prediction cards of the Settings page save their changed fields through `PATCH /api/v1/settings` with the loaded `baseRevision`, under the rules above. A refused save keeps the draft. The page then hides the fields `keepFresh` and `ind`. The watcher card and the alert toggle on an instrument page save `watchers` the same way, and a refusal appears beside the box. They show the default pair as ticked while no `watchers` entry has an instrument. A toggle that would leave no pair sends no request and says that one pair stays watched. The alert feed and the prediction panel read the Go settings on their own. These reads do not change the revision that the tab holds.

Go uses the flat `model` value for the active provider when `models` has no entry for it. Without an engine file, the model card shows that value. A save that changes the model or the provider moves the value into `models` and clears `model`. While no provider is active, such a save deletes the value, because no provider owns it. Without an engine file, the card sends a typed key only when the provider of that key is selected. A key that was not sent stays in its field. The card then lists `pi` or `anthropic` only while that provider is active, because Go cannot run them.

When `engineFile` is true, these cards, the watcher card and the alert toggle on an instrument page save through the Node engine route `POST /api/settings` without a revision. The legacy dashboard always uses that route. The running engine refuses all these saves with `409` and changes nothing (see [Read-only settings, strategies and memories](../../docs/engine.md#read-only-settings-strategies-and-memories)). Edit `data/settings.json` by hand until the console saves these settings to Go, which https://github.com/mfittko/market-signals/issues/365 covers. Go reads the edit at the next api start. `bot.resetHalt` is a Node engine action with no Go settings key, and the running engine refuses it with `409` too. The Go paper account has its own reset route, `POST /api/v1/operator/paper/reset-halt` (see [Job owners](../../docs/job-owners.md#bot)).

## Console

`api()` in `platform/web/lib/api.ts` attaches `status`, `code` and the parsed `body` to the error it throws. On `stale_base_version`, the strategies page shows the server text with the current version and a Reload button. The draft text stays until the operator presses Reload. Reload fetches the strategy again. The console never merges a stale draft.
