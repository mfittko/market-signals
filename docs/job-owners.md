# Job owners

Each job kind (`candles`, `alerts`, `bot`, `news`) has one owner, `node` or `go`. This runbook lists, per kind, how to
switch the owner, what runs twice while both stacks run, how to verify the switch and how to revert it. No step
changes Node code.

## How the flags work

- The flag of a job kind is the settings key `jobOwner.<kind>`. The flags live in the Go settings store only. Only the
  operator route writes them (`platform/internal/settings/schema.go`).
- An unset flag reads as `node`, so a Go alerts or bot job ships disabled
  (`jobOwners` in `platform/internal/api/settings.go`). Candles and news ignore the flag; see [candles](#candles) and
  [news](#news).
- `GET` and `PUT /api/v1/operator/job-owners` read and set the flags. Both routes need the operator token
  (`platform/internal/api/server.go`). Read the current owners:

  ```sh
  curl -s -H "Authorization: Bearer $MS_OPERATOR_TOKEN" http://<api-host>/api/v1/operator/job-owners
  ```

  The response is `{"revision": <n>, "owners": {"candles": "node", "alerts": "node", "bot": "node", "news": "node"}}`.
  The `PUT` response also carries `owners`.

  Set one owner. The body names the job kind and its new owner. An unknown kind or a value other than `node` or
  `go` is refused. `null` or an empty string clears the flag, which then reads as `node`:

  ```sh
  curl -s -X PUT -H "Authorization: Bearer $MS_OPERATOR_TOKEN" -H "Content-Type: application/json" \
    -d '{"alerts": "go"}' http://<api-host>/api/v1/operator/job-owners
  ```

- One Go api runs per database file. At start the api takes a file lock next to the database, and a second api on
  the same file refuses to start (`platform/cmd/api/main.go`, `platform/internal/db/stacklock.go`). This
  lock is the single-instance guarantee for every Go job. No job kind needs its own lease.
- A new Go alerts or bot job must read its `jobOwner.<kind>` flag and idle unless the flag is `go`. The Go flip
  hook does this: it records flips only when `jobOwner.alerts` is `go` (`platform/internal/alert/flips.go`). The rules
  hook evaluates alert rules under both owners, because Node has none, and reads the flag only to queue a message.
- The Node and Go stores are separate SQLite files. Two stacks that run the same job write no shared row.
- Stopping the engine LaunchAgent stops every Node job at once. Alerts and news have no Node off switch, so their Node
  jobs stop only with the engine. Alerts move to Go with the engine stop of the [Alert handover](#alert-handover).

## candles

Go reader: none. Go owns candles in every stack: the candle keeper always runs, and every Go candle, chart,
indicator and quote read uses the Go store, with the stale-store error when the store cannot answer. The
`jobOwner.candles` key stays in the schema until the flag plumbing goes with the Node retirement in
https://github.com/mfittko/market-signals/issues/366.

1. Go flag: none needed. A `PUT` of `{"candles": ...}` is still accepted and changes no behavior.
2. Node switch: set `keepFresh` to `false` in the Node settings. This stops the Node keep-fresh sweep
   (`scripts/keep-fresh.mjs:279`).
3. Shadow overlap: the Node HTF refresh and the Node watcher cycle's own candle fetches still run. Both stacks may
   fetch the same candles upstream. The stores are separate, so the duplicate reads are accepted.
4. Verify: wait two minutes after the api start, so the keeper finishes one sweep. It ticks 5 s after each whole
   minute. Before that sweep the health route ignores the keeper. Then read `GET http://<api-host>/api/v1/health`.
   The `degraded` list shows `feed_unreachable` when the keeper cannot fetch or store a combo, or when it has not
   finished a sweep for over 5 minutes. It shows `feed_age` when stored candles are more than 3 bars behind. A list
   without these two entries, read after that wait, means the keeper keeps the store fresh.
5. Revert: none in Go. Setting `keepFresh` back to `true` in the Node settings restarts the Node sweep for the Node
   bot, watcher and alert filter.

## alerts

Go reader: the Go signal reads. For every value of the flag, `/live`, the Desk row, the instrument page
(`GET /api/v1/instruments/{slug}`), the operator snapshot's flip, the event stream, the agent tool
`get_recent_signals` and the console signal feed (`GET /api/v1/signals`) read the Go `signals` table and never ask
the engine (`platform/internal/alert/signals.go`). The Alerts page and the browser notifications of the console
use this feed. The old path `GET /api/v1/engine/signals` answers 404, so reload a
console tab that still uses it. The feed takes the watched pairs from the Go settings.

Go job: the flip hook of the api's cycle runner (`platform/internal/alert/flips.go`). With the flag `go`, it takes each
fresh supertrend flip of the watched pairs from the Go candle store and judges it with the LLM filter
(`platform/internal/api/flip_judge.go`). One transaction then commits the flip with its verdict, its snapshot, the
impulse and their delivery rows. The Go Pushover dispatcher delivers these rows. `PUSHOVER_ENABLED` decides at enqueue
time whether a row gets a Pushover delivery (`platform/internal/alert/store.go:37-49`). When one pair fails, the other
pairs of the timeframe still run, and the cycle reports the error with the name of the pair.

The flag `go` also enables Pushover messages for new fires of the [alert rules](../platform/README.md#alert-rules)
(`platform/internal/rules/evaluate.go`). These messages need no model call. A fire that was stored while the flag was
`node` or unset is never sent later. A message that is already queued when the flag returns to `node` is still sent.

The flag `go` also starts the [follow-through watches](../platform/README.md#follow-through-watches) and their Pushover
messages (`platform/internal/watch/hook.go`). They need a watched M1 pair and no model call. While the flag is not `go`,
no watch opens, no bar is decided and no watch message is queued.

**Setting `jobOwner.alerts` to `go` also starts the paid filter calls, unless the table below turns the filter off.**
`botModelCalls` does not cover these calls. While the flag is not `go`, the flip hook makes no model call and writes
no row. With the flag `go` and the filter on, one new tradeable flip makes one filter decision, with at most one
fallback call. If the flip changes during the decision, the hook decides once more. Each billed call writes one `model_spend` row
with the call site `alert_filter`. When the spend of the day reaches `llmDailyCapUsd`, Go makes no OpenAI call.
`claude-code` calls cost 0, so the cap does not stop them. If a configured `claude-code` provider answers, its answer
decides the alert and can suppress it. Otherwise the alert goes out with a `filter error:` reason.

`provider` and `llmFallbackProvider` in the Go settings store select the filter model:

| Value | Filter |
|---|---|
| `openai`, `openai-compatible` | The OpenAI-shaped endpoint of the settings. `openai` as `llmFallbackProvider` always uses the official OpenAI endpoint, also when `OPENAI_BASE_URL` is set. |
| `claude-code` | The local `claude` binary that the api found at its start. Another path in `claudeBin` fails the call. |
| `none` | Off. Go sends every flip unfiltered, as Node does. |
| `pi`, `anthropic` | No Go backend. The call fails, and the fallback is tried. |
| `provider` unset | With `ANTHROPIC_API_KEY`, Go selects `anthropic`, which has no Go backend. Otherwise, with `OPENAI_API_KEY`, Go selects `openai`, or `openai-compatible` when `OPENAI_BASE_URL` is set. With neither key, the filter is off and Go sends every flip unfiltered. |

When every configured model fails, the alert goes out with a `filter error:` reason. The filter reads stored news only
and fetches none. The payload and the alert messages use the machine zone from `TZ`, else from the `/etc/localtime`
link. If `TZ` is set and names no known zone, the api logs a warning with the zone that it uses instead. Without a zone
name the api logs a warning and uses UTC.

The Go recheck route `POST /api/v1/recheck` (`platform/internal/api/recheck.go`) stores a new `rechecks` row only
with the flag `go`. Unless the flag is `go`, including when it is unset, it answers 409 and writes nothing, so the
engine's `POST /api/recheck` stays the one writer of recheck history. No console page calls the Go route yet, and the api start wires no recheck model,
so the route answers `no LLM provider configured`.

1. Set the Go flag: `PUT` the body `{"alerts": "go"}`. This starts the alerts, the rule messages and the
   follow-through watches with their messages. It also starts the paid filter calls, unless the provider settings turn
   the filter off. Set it only as step 5 of the [Alert handover](#alert-handover).
2. Node switch: none. Do not empty the Node watcher list to stop Node alerts. An empty list falls back to the default
   combo. Node alerts stop with the engine stop.
3. Shadow overlap: none while the flag is `node`, because the flip hook idles. With the flag `go`, a running engine
   sends every alert a second time. Stop the engine before you set the flag.
4. Verify: `GET` the job owners and check that `owners.alerts` is `go`.
5. Revert: first revert three changes on `main` in this order: the change that removed the engine client, the change
   that moved the console settings to Go only, and the change that removed the engine signal reads. Deploy the
   reverts, as [Alert rollback](#alert-rollback) says. Then `PUT` the body `{"alerts": "node"}`. After a handover, follow
   all steps of that section.

### Alert handover

Run the live commands from `platform/` of the main checkout. Check these points before the start:

- This checkout contains https://github.com/mfittko/market-signals/issues/609. An api without that change records flips
  and sends nothing. Pull `main` first. Take the merge commit from the pull request that closes the issue. The second
  command must print `contained`:

  ```sh
  git switch main && git pull --ff-only
  git merge-base --is-ancestor <merge-commit> HEAD && echo contained
  ```

- This checkout contains https://github.com/mfittko/market-signals/issues/353. Without that change the position monitor
  skips every tick once the engine stops, so no stop or target of an advisory position is judged. Run the
  `git merge-base` check above with the merge commit of the pull request that closes that issue. It must print
  `contained`.
- The running api is built from this checkout. The import migrates the Go store even in a dry run, and an older api
  would then run on a newer schema. Both commands must print the same commit. Equal commits alone do not prove that the
  api contains issue 609, because the checkout may be old. If they differ, deploy with
  `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` before the handover:

  ```sh
  curl -s http://<api-host>/api/v1/health | jq -r .build.commit
  git rev-parse HEAD
  ```

- The operator token works. `GET` the [job owners](#how-the-flags-work) and check that `owners.alerts` is `node`. An
  `unauthorized` answer means that the token is wrong or that the api has none, and step 5 would fail.
- Pushover is on in the Go settings store, where Go reads it. The query prints no values. It must print three rows that
  end in `1`:

  ```sh
  sqlite3 -readonly .dev/ms.db "SELECT key, CASE key WHEN 'PUSHOVER_ENABLED' THEN value IN ('true', '\"1\"')
    ELSE json_extract(value, '\$') <> '' END FROM settings WHERE key LIKE 'PUSHOVER_%'"
  ```

  With Pushover off, Go records an alert with `notified` = 1 and sends nothing. A save on the console Settings page
  reaches this store at once. Node also reads the three values from its environment, and Go does not. The macOS alert
  of the Node engine ends at the handover. Pushover and the console notifications remain.
- The console notifications are on, if you want them after the handover. Open Settings in each browser that you use.
  Under "Alerts and notifications", allow notifications and tick "Signals sent as alerts, new alert rule fires, and
  follow-through watches". The console raises a notification only while one of its tabs is open. Tick the pairs that you
  want alerts for under "Signal alerts per market". When no pair is stored, Go still watches the default pair, which is
  `instrument` and `granularity` of the settings, else `BCO/USD` on M5 (`platform/internal/scheduler/cadence.go`), and
  the console shows its signals.
- The filter provider has a Go backend. This query prints `provider` and `llmFallbackProvider` from the Go store:

  ```sh
  sqlite3 -readonly .dev/ms.db "SELECT key, value FROM settings WHERE key IN ('provider', 'llmFallbackProvider')"
  ```

  Each value must be `openai`, `openai-compatible` or `claude-code`. A missing `llmFallbackProvider` row or the value
  `none` in it is allowed and means no fallback. The value `none` in `provider` is also allowed. The filter is off in
  two cases: `provider` is `none`, or `provider` has no row and neither `ANTHROPIC_API_KEY` nor `OPENAI_API_KEY` is
  stored. Go then sends every flip unfiltered and makes no filter call. When the filter is on, step 5 also starts the
  paid filter calls. If `provider` has no row, even when no API key is stored, or either key has another value, correct
  that key with `PATCH /api/v1/settings` before the handover.
- The filter provider is configured. The query above proves the provider names only. This query prints `1` for each
  setting that has a value in the Go store, and never the value. The `models` row covers only its `openai-compatible`
  entry:

  ```sh
  sqlite3 -readonly .dev/ms.db "SELECT key, coalesce(json_extract(value,
    CASE key WHEN 'models' THEN '\$.openai-compatible' ELSE '\$' END), '') <> '' FROM settings
    WHERE key IN ('OPENAI_API_KEY', 'OPENAI_BASE_URL', 'model', 'models')"
  ```

  `openai` needs `OPENAI_API_KEY` and has a default model. `openai-compatible` needs `OPENAI_API_KEY`,
  `OPENAI_BASE_URL` and a model: `models`, or `model` when it is the `provider`. A `provider` of `openai` counts as
  `openai-compatible` while `OPENAI_BASE_URL` is set. An `llmFallbackProvider` of `openai` always calls the official
  OpenAI endpoint. `OPENAI_API_KEY` must then be valid at that endpoint, because both providers use the same key. The
  query does not check this. A needed row that is missing or ends in `0` makes every call of
  that provider fail. `claude-code` fails the same way when the api found no `claude` binary at its start, or when
  `claudeBin` names another path than the binary it found. If no configured provider works, every flip goes out with a
  `filter error:` reason. Correct the values on the console Settings page or with `PATCH /api/v1/settings`.
- The Go paper bot runs. This check is required, because the engine stop in step 2 also stops the Node paper bot. Move
  the paper bot first with the [live switch](#live-switch) steps of the `bot` section, including its verification.
  Then `GET` the [job owners](#how-the-flags-work) and check that `owners.bot` is `go`. Keep every Node combo disabled
  while `owners.bot` is `go`.
- The Node paper book is flat. This check is required, because the import refuses to commit with an open position and
  has no signals-only mode. A disabled Node combo no longer closes its position, so let each position close before you
  disable its combo. This query must return 0:

  ```sh
  sqlite3 -readonly ../data/candles.db "SELECT count(*) FROM positions"
  ```

- The newest Node flip of each watched pair has a verdict. Node stores the flip before its filter answers. An imported
  flip without a verdict counts as processed, so Go never sends it. The last column must not be empty:

  ```sh
  sqlite3 -readonly ../data/candles.db "SELECT instrument, granularity, max(time), verdict FROM signals
    WHERE kind = 'supertrend-flip' GROUP BY 1, 2"
  ```

After step 2 stops the engine, the console Settings page still reads and saves the Go settings. For the values that it
does not offer, see [Settings limits](#settings-limits).

Then run this order. Keep the time between steps 2 and 5 short. Go sends an alert only while its bar opened at most
3 bars ago, which is 2 minutes after the close on M1 and 10 minutes after it on M5. An alert that waits longer is
recorded, and its delivery ends `failed` with `stale`.

1. Stop the api: `launchctl bootout gui/$(id -u)/com.market-signals.platform-api`. The import needs its stack lock.
2. Repeat the verdict check, then stop the engine:
   `launchctl bootout gui/$(id -u)/com.market-signals.signal-server`. This also stops the Node paper bot, which the Go
   paper bot has replaced by then. The command can return before the job is gone. Continue when
   `launchctl print gui/$(id -u)/com.market-signals.signal-server` reports that it finds no such service. Then run the
   verdict query once more. If the newest flip of a watched pair has no verdict now, neither stack sends that flip.
   Read it by hand.
3. Import as a dry run. Read the result as described below, then run the same command with `--commit`:

   ```sh
   go run ./cmd/import --sqlite ../data/candles.db --settings ../data/settings.json --db .dev/ms.db
   ```

4. Start the api right after second 50 of a minute:
   `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist`. The newest line of
   `grep 'control plane listening' .dev/api.launchd.log` must carry a time before the next second 5. The candle keeper
   then stores the missed bars at second 5, before the first cycle at second 50. If the line is late or missing, stop
   the api as in step 1 and repeat this step once. If it is late or missing again, follow the failure steps below.
5. `PUT` the body `{"alerts": "go"}` before that cycle. This also starts the paid filter calls, unless the provider
   settings turn the filter off. A cycle that runs while the flag is `node` finishes its bars without an alert.
6. `GET` the job owners and check that `owners.alerts` is `go`. The `curl` commands above exit with 0 on an error
   answer, so the `PUT` alone proves nothing. If it is not `go`, follow the failure steps below.

Keep the engine stopped while the flag is `go`. The next login loads its LaunchAgent again, which adds a second sender.
`launchctl disable gui/$(id -u)/com.market-signals.signal-server` blocks that until you run `launchctl enable` with the
same target.

Health can also list `filter_failing` right after step 5, because failed flips that Node stored and the import copied
count too. While only such flips count, the condition says nothing about the filter calls of Go. Check the filter
provider with the two provider queries of the preparation list above. The condition clears when Go gets a verdict for a
new flip; the [alert delivery section](../platform/README.md#alert-delivery) lists the other cases.

`switch-launchd.sh up` and `switch-launchd.sh rollback` read the flag from `.dev/ms.db` before they change anything.
While the flag is `go`, `up` deploys the api, the worker and the console, updates the engine plist and leaves the engine
stopped. `rollback` refuses while the flag is `go`, because it would start the engine without the bar wait of
[Alert rollback](#alert-rollback). That runbook sets the flag to `node`, after which `rollback` runs. When `.dev/ms.db`
exists and sqlite3 cannot read it, both commands stop with the sqlite3 error. Repair the store or the sqlite3 install,
then run the command again.

A failed check in the dry run prints `FAIL`. The import exits with code 3, but `go run` prints `exit status 3` and gives
the shell code 1. These failures are expected, and the commit keeps the Go row:

- `content:news` and `content:candles`, where both stacks stored the same headline or bar with different values.
- `content:chat_threads`, where Node changed a row after an earlier import.
- `content:signals`, only after an earlier period with Go as the owner and only on Node rows with the verdict
  `backfill`. The engine adds such a row for an older signal when a chart is opened, and Go may hold that signal with
  its own verdict. This query lists every other conflict and must print nothing. It opens the Go store without
  `-readonly`, because a read-only open can fail while the api is stopped:

  ```sh
  sqlite3 .dev/ms.db "ATTACH 'file:../data/candles.db?mode=ro' AS node;
    SELECT n.instrument, n.granularity, n.kind, n.time, n.verdict, g.verdict FROM node.signals n JOIN main.signals g
      ON g.instrument = n.instrument AND g.granularity = n.granularity AND g.kind = n.kind
        AND strftime('%s', g.time) = strftime('%s', n.time)
      WHERE n.verdict IS NOT 'backfill' AND (n.signal, n.price, n.win_rate, n.verdict, n.reason, coalesce(n.notified, 0))
        IS NOT (g.signal, g.price, g.win_rate, g.verdict, g.reason, g.notified)"
  ```

- `content:trades` and `content:prompt_versions`, only where the Go row has NULL in `trades.strategy_name` or in
  `prompt_versions.engine_id`. Older Go rows lack these values, and the import does not fill them. This query lists the
  table and the key of every other conflict and must print nothing. It compares times to the second. It leaves out
  `prompt_versions.active`, because the import keeps the Go value and the check accepts it:

  ```sh
  sqlite3 .dev/ms.db "ATTACH 'file:../data/candles.db?mode=ro' AS node;
    WITH opens AS (SELECT position_id AS pid, context ->> 'strategyVersion' AS hash, max(id) FROM node.bot_journal
        WHERE action = 'open' AND iif(json_valid(context), context ->> 'strategyVersion', '') > '' GROUP BY pid),
      decisions AS (SELECT context -> 'executed' ->> 'opened' AS pid, context ->> 'strategyName' AS name, max(id)
        FROM node.bot_journal
        WHERE action = 'decision' AND iif(json_valid(context), context ->> 'strategyName', '') > '' GROUP BY pid)
    SELECT 'trades', g.source_key FROM node.bot_trades n JOIN main.trades g ON g.source_key = 'trade:' || n.id
      LEFT JOIN opens o ON o.pid = n.position_id LEFT JOIN decisions d ON d.pid = n.position_id
      WHERE (n.position_id, n.instrument, n.granularity, n.side, n.notional, n.units, n.entry_price,
          strftime('%s', n.entry_time), n.close_price, strftime('%s', n.close_time), n.leverage, n.realized,
          n.close_reason, o.hash, d.name)
        IS NOT (g.position_id, g.instrument, g.granularity, g.side, g.notional, g.units, g.entry_price,
          strftime('%s', g.entry_time), g.close_price, strftime('%s', g.close_time), g.leverage, g.realized,
          g.close_reason, g.strategy_hash, coalesce(g.strategy_name, d.name));
    SELECT 'prompt_versions', g.gate, g.version FROM node.gate_prompts n JOIN main.prompt_versions g
      ON g.gate = n.gate AND g.version = n.version
      WHERE (n.prompt, n.created_by, strftime('%s', n.created_at), n.id)
        IS NOT (g.prompt, g.created_by, strftime('%s', g.created_at), coalesce(g.engine_id, n.id))"
  ```

The `differences` section of the dry run names the rows behind each failed `content:` check, for example
`different   WTICO/USD|M5|2026-07-22T07:45:00.000000Z`. It prints the first 20 rows per table and the total. The states
that stop the handover come first. If the total is above 20, add `--json` to the import command and read all rows. A key
holds the key columns of the table. The list never prints row content.

A news key holds the instrument, the time and a short hash of the URL. A short hash is the first 12 hex digits of the
SHA-256 of the text. Look the headline up by instrument and time. The key prints the time with six fraction digits and
Node stores three, so compare `strftime('%s', ...)` on both sides, as the queries above do. If a news key shows `none`,
the row has no time. Then hash the URLs of the instrument and compare them with the key. The item id in a
`news_provider_observations` key and the whole key of an `unexpected` row of `news_provider_state` are also short hashes.

Compare each listed row with the expected failures above. They list only `different` rows, which both stores hold with
different values. Two Node rows whose times are equal after the import normalizes them also show as `different`, because
the Go store keeps only one of them. Each other state stops the handover:

- `unreadable`: a time in the row cannot be read.
- `unexpected`: the Go store holds a row that neither the Node file nor the earlier Go store explains.
- `missing`: the Go store does not hold the row after the import.

`content:news_provider_state` can fail without a list, when a provider row cannot be read. This failure stops the
handover too.

The `content:` checks compare the JSON columns `context` and `snapshot` by content. Another key order, spacing or number
format is no difference. Another value, a missing key or another array order is one.

A failed `source columns` check names Node columns that the import does not know. Their values would be lost, so it stops
the handover too. The check ignores the column `predictions.detail` when only predictions of the provider `local` hold a
value in it.

The import leaves out every prediction of the provider `local`. They come from a dropped spike, and no Go code uses them.
A `note:` line of the report gives their number. They stay in the Node file and its backups. The import neither reads nor
writes strategies and memories, so it changes no Go edit of them.

Every other failure stops the handover. `content:signals` and `content:signal_snapshots` need this rule most, because
the commit does not repeat the comparison and would go through. The commit itself refuses on a failed `rows:` check,
`cash reconciles with realized profit`, `candles per instrument and granularity`, `content:news_provider_state` or
`every trade has a journal open entry`. An import creates each agent as disabled.

If a step before step 5 fails, or `GET` still shows `node` after step 5, start the engine again:
`launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.signal-server.plist`. Go has sent nothing
at that point, so Node continues as the one sender. The engine start also starts the Node paper bot for each combo that
is enabled in Node. The paper bot stays with Go, so keep the Node combos disabled. Keep the api running with the flag
`node`, or start it again. Check that `curl -fsS http://127.0.0.1:8787/api/health` answers. Until it does, no stack
sends.

If `GET` gives no owners, read the flag from the store: `sqlite3 .dev/ms.db "SELECT value FROM settings WHERE key =
'jobOwner.alerts'"`. No row and `"node"` both mean `node`. Once the flag is `go`, Go may have sent an alert. Keep the
engine stopped then and follow [Alert rollback](#alert-rollback).

### Alert rollback

The rollback needs a running api. The candle keeper inside the api writes the bars that step 1 below counts, and the api
serves the owner routes. Check that `curl -fsS http://<api-host>/api/v1/health` answers. If the api is down, no stack
sends. Start it with the `launchctl bootstrap` command of step 4 of the handover. If that fails, or the api still does
not answer, find the cause in `.dev/api.launchd.log` and repair it. Do not start the engine before step 5 below. The
stored flag is still `go`, so the next api start would add a second sender.

Then check `GET http://<api-host>/api/v1/engine/signals`. If it already answers 200, the revert is live, for example
after a bot rollback. Skip the revert and continue with the bar wait below.

Otherwise, before the flag returns to `node`, revert three changes on `main` and deploy the reverts: first the change that
removed the engine client, then the change that moved the console settings to Go only, then the change that removed the
engine signal reads. Without the reverts, the Desk, the instrument page, the signal feed, the event stream, operator
runs and `get_recent_signals` show only the signals in the Go store and miss each new Node signal. Do this while
`owners.alerts` is still `go`. Run these commands from the repository root. The first command prints the change that
removed the engine client. The newest commit that the second command lists moved the console settings to Go only. The
newest commit that the third command lists removed the engine signal reads:

```sh
git log --oneline --diff-filter=D -- platform/internal/api/proxy.go
git log --oneline -S'engineFile' -- platform/web/lib/settings.ts
git log --oneline -S'GET /api/v1/engine/signals' -- platform/internal/api/server.go
```

Revert the three commits in one pull request, in this order. Work in a separate worktree on a new branch from `main`:

```sh
git revert <engine client commit>
git revert <console settings commit>
git revert <engine signal reads commit>
```

If a revert conflicts, a later change edits the same lines. Run `git revert --abort`, revert that later change first and
try again.

Merge the pull request and run `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` from `platform/` of the main
checkout. The reverts are live when `GET http://<api-host>/api/v1/engine/signals` answers 200.

Node has no row for an alert that Go sent. If Node returns while that flip is still fresh, it sends the flip a second
time. Wait until the newest Go-sent flip is older than `freshBars`+1 bars, and apply the same check to the newest
Go-sent impulse. Go keeps ownership during the wait.

1. Count the complete bars after the newest sent alert of each watched pair and kind:

   ```sh
   sqlite3 -readonly .dev/ms.db "SELECT s.instrument, s.granularity, s.kind, s.newest, count(c.time) AS bars_after
     FROM (SELECT instrument, granularity, kind, max(time) AS newest FROM signals WHERE notified = 1 GROUP BY 1, 2, 3) s
     LEFT JOIN candles c ON c.instrument = s.instrument AND c.granularity = s.granularity AND c.time > s.newest
     GROUP BY 1, 2, 3, 4"
   ```

   Continue when `bars_after` is greater than `freshBars`+1 in every row of a watched pair. With the default
   `freshBars` of 1 that is 3 or more. A new alert during the wait restarts the count. Use the bar count and ignore the
   clock: `time` is the open of the bar, so a clock age ends the wait one bar early, and it keeps running while the
   market is closed.
2. `PUT` the body `{"alerts": "node"}`.
3. `GET` the job owners and check that `owners.alerts` is `node`. If it is not, keep the engine stopped and repeat
   step 2. An engine start at this point adds a second sender.
4. Run the query of step 1 again, because Go can send an alert between steps 1 and 2. If a count is too low now, wait
   until it is high enough. Neither stack sends during that wait. To avoid the gap, `PUT` the body `{"alerts": "go"}`
   and start again at step 1.
5. If the Go settings changed since the [settings handoff](#settings-handoff), do steps 1 to 3 of
   [Export to Node](#export-to-node) first. Without the export, Node uses the old watched pairs and Pushover values of
   `data/settings.json`. Neither stack sends during the export.

   Start the engine with the `launchctl bootstrap` command of the handover's failure steps. If you disabled its
   LaunchAgent, run `launchctl enable` first. This also starts the Node paper bot for each combo that is enabled in
   Node. The alert rollback leaves the paper bot with Go, so keep the Node combos disabled.
6. Check that `curl -fsS http://127.0.0.1:8787/api/health` answers within 30 seconds. If it does not, neither stack
   sends. Stop the engine job as in step 2 of the handover and check that it is gone. The engine may have sent an alert
   before it failed. Go does not know that alert and could repeat it. List the newest Node-sent alerts:

   ```sh
   sqlite3 -readonly ../data/candles.db "SELECT instrument, granularity, kind, max(time) FROM signals
     WHERE notified = 1 GROUP BY 1, 2, 3"
   ```

   Compare each time with `newest` of the same row in the last result of the step 1 query. Both times are UTC. Node
   stores nine decimals and Go stores six, so compare only the first 19 characters, through the seconds. If a Node time
   is newer, or step 1 has no such row, run the full [Alert handover](#alert-handover). Otherwise `PUT` the body
   `{"alerts": "go"}` and check it with `GET`, so Go sends again. Then repair the engine and start again at step 1.

After a rollback Node does not know the impulse cooldown of Go (`impulseCooldownBars`, default 10). A new impulse soon
after a Go-sent one can alert again.

### Alert delays

`TestFlipRecordDelayAtTheCycleOffset` measures the time from the bar close to the stored row on a fake clock with an
instant verdict. A filter reply adds its own time. The figures hold for the first judged pair of a timeframe. The cycle
judges its pairs one after another, so each later pair also waits for the replies before it.

| M1 case | Delay |
|---|---|
| Bar stored 5 s or 35 s after the close, two closes in a row | 50 s each |
| Slow sweep stores the bar 55 s after the close, after the tick | 1 min 50 s |

A pair that is ready 5 s after the close still waits for the cycle at second 50. M5 and longer pairs with the default
cadence run in the second minute after the close, so their delay is 1 min 50 s.

An M1 alert must be sent within 2 minutes of the close. The M1 cycle has a deadline of 45 s
(`platform/internal/scheduler/runner.go`). After a normal sweep, that deadline cuts a slow filter 1 min 35 s after the
close. The alert then goes out unfiltered, with a `filter error:` reason. A pair that the cycle did not reach waits for
the next one. There, as after a slow sweep, the filter and the send have 10 s, and a slower reply drops the alert as
`stale`. This M1 margin is accepted. If every sweep stores the M1 bar after second 50, no cycle finds its last closed
bar and the pair records no flip.

## bot

Go reader: the Go paper ledger. These reads use the Go paper account for every value of the flag and never ask Node:
the Portfolio page and the alert feed (`GET /api/v1/portfolio`), the halt state of the position monitor, operator runs
and the agent tool `get_portfolio`. The indicators of monitor wakes and engine events come from the Go candle store
only. When the Go paper account is not seeded, the portfolio route returns 503 with `paper account not seeded`, and the
monitor judgments, the operator runs and the tool fail.

With the flag `go`, two more reads use the Go store (`platform/internal/api/bot.go`). The instrument route
(`GET /api/v1/instruments/{slug}`) adds the chart bot header as `botState` and `botDecisions`. The health route adds
`bots`, `halted` and `llm`. Without a seeded account they show an empty book. Keep the flag `node` until the Node book
is imported into the Go ledger.

Before you set the flag back to `node`, follow the rollback of the [live switch](#live-switch). It exports the Go edits
and deploys a revert of five changes. The flag alone does not bring the Node book back to these reads.

Go job: the `bot` hook of the api's cycle runner, which runs after the flip hook (`platform/internal/api/paper.go`,
`platform/cmd/api/main.go`). Node stays the writer of its own book until the owner runs the [live switch](#live-switch).
Removing the Node bot code belongs to https://github.com/mfittko/market-signals/issues/366.

The hook reads `jobOwner.bot` at every cycle and returns at once unless it is `go`. It also returns at once for a
catch-up bucket after an outage; the replay of the current bucket then judges every missed bar. Per watched pair of
the cycle granularity, it handles the last completed bar in this order:

1. The Go `bot.bots` entry of the combo is enabled, or the combo has an open position in the Go ledger.
2. The Go candle store holds the bar.
3. Settle the bar: replay the stops and targets, mark the combo, apply the drawdown kill switch and check the
   [loss limit of the bot](#bot-pause).
4. Stop when the combo is disabled, the Go paper account is halted or the bot is paused.
5. Detect the event: a fresh flip, else a volume impulse, else a review of an adverse open position.
6. Require an active strategy whose scope includes the combo.
7. Require `botModelCalls`.
8. Capture the decision snapshot, decide with one model call and book the decision with the Node sizing rule.

A disabled Go combo settles its open position and decides nothing: the position keeps its stop and target and counts
for the kill switch. This also holds after the `bot.bots` entry is removed or its strategy is archived. The pair must
stay watched.

Each skipped bar logs `bot skips the bar` with a `reason`: `disabled`, `not watched`, `no stored bar`, `halted`,
`paused`, `no event`, `no strategy assigned to this bot`, `combo not in active strategy scope` or `paid model calls are off`.
For the two strategy reasons, assign a strategy whose scope includes the combo; the next event decides. An enabled bot
whose strategy is archived or missing also logs `no strategy assigned to this bot`, with the name in `strategy`. Its
open position keeps its stop and target. A failed pair logs `bot pair failed`, and the health route
then lists `cycle_hook_error` with the hook name `bot`.

Two switches control the Go bot:

- `jobOwner.bot`, set with `PUT /api/v1/operator/job-owners`, adds the chart header and the health fields above.
  It also lets the hook settle bars,
  write ledger rows and book stored decisions. The `bot.bots` entries of the Go store select the Go combos.
  While it is `go`, the api also makes the [weekly strategy review](../platform/README.md#weekly-strategy-review). After
  the change to `go`, the next hourly check makes the first review, also when no Go combo is enabled yet. That review is
  then empty, and the next one is due on the following Saturday at 06:00 UTC.
- `botModelCalls`, set with `PUT /api/v1/operator/bot-model-calls`, allows the paid model calls. It reads as off when
  unset. With it off, an event bar writes no snapshot, no decision and no queue run. The flag `go` alone allows no
  paid call.

```sh
curl -s -X PUT -H "Authorization: Bearer $MS_OPERATOR_TOKEN" -H "Content-Type: application/json" \
  -d '{"botModelCalls": true}' http://<api-host>/api/v1/operator/bot-model-calls
```

The response carries the stored value in `botModelCalls`.

Two stops halt the Go account when the bot marks a bar. The drawdown stop acts above `killSwitchDrawdownPct` and leaves
the positions open. This limit must be above 0 and below 100. At equity 0 or lower, the second stop closes all
positions, also after a drawdown stop. With `PUSHOVER_ENABLED` on, each stop sends one message with a link to the
Portfolio page. Equity 0 or lower sends no second message when the last open position already closed after a drawdown
stop, for example through its stop or a margin close.

A halted Go account skips every bar of an enabled combo with the reason `halted`. To clear the halt, call the halt reset
route. It sets the peak equity to the current equity, as the Node halt reset does. A healthy account stays unchanged:

```sh
curl -s -X POST -H "Authorization: Bearer $MS_OPERATOR_TOKEN" http://<api-host>/api/v1/operator/paper/reset-halt
```

A success answers 200 with `{"ok": true}`, also when the account was not halted. The route answers 503 with
`paper account not seeded` while the Go store has no paper account. After the call, the
health route field `halted` shows the result.

### Bot pause

One bot is one instrument and one timeframe. The sum of its closed trades starts at 0 after the newest balance reset or
the newest resume of the bot. Its loss is the distance from the highest sum so far, which is at least 0, to the current
sum. On the first run, the closed trades since the newest balance reset count. Open losses do not count.

When this loss is above `killSwitchDrawdownPct / maxPositions` percent of the starting balance, the bot is paused at
that bar. With the defaults 20 and 3 this is 6.7%. A `killSwitchDrawdownPct` in the `bot.bots` entry applies to that
bot.

A paused bot makes no model call and opens no position. Its open position keeps its stop and target. The other bots keep
trading. An enabled paused bot skips each stored bar with the reason `paused`. While the bot is switched off, the reason
is `disabled`. While the account is halted, the reason of an enabled bot is `halted`. With `PUSHOVER_ENABLED` on, each
pause sends one message. A pause does not end when you change a setting or a strategy, switch the bot off and on, or
reset a halt.

The **Paper bots** card on the console Settings page shows each paused bot with its reason, also while it is switched
off. Press `Resume` there to resume the bot. For a bot that is off the button is `Clear pause`, and the bot stays off.
The Desk and the chart header show the pause too.

`GET /api/v1/health` shows `pause` for each entry of `bots`. It is null, or it holds the `id`, the time, the reason and
the numbers. The same resume as a command uses that `id`:

```sh
curl -s http://<api-host>/api/v1/health | jq '.bots[] | {combo, pause}'
curl -s -X POST http://<api-host>/api/v1/bot-pauses/<id>/resume
```

A success answers 200 with `{"ok": true}`, also when the same resume is repeated. The bot decides again at the next bar,
and its older trades no longer count. An unknown ID answers 404. A 409 means that a balance reset ended this pause or
that a newer pause is active. Read the health route again and use the current `id`. A [balance reset](#balance-reset)
ends every pause and restarts the sum of each bot.

### Balance reset

A balance reset starts the Go paper account afresh. In one transaction it closes every open position with the reason
`reset`, sets cash and peak equity to the starting balance, clears a halt and ends every [bot pause](#bot-pause). A
position closes at the newest stored bar close of its instrument and granularity, or at its last mark when no such bar
is stored. The realized profit, trade statistics and equity curve on the Portfolio page and the scoreboard then count
from the reset. Older trades stay in the closed-trades table of that page with the label `before reset`. The Desk, the
instrument page and the strategy coach keep the trades from before the reset. The bots keep running on the new balance.
A reset has no undo, and each call is a new reset.

On the Portfolio page, press `Reset paper balance`. The dialog shows the number of open positions and the starting
balance and asks for the operator token. The console sends the token once and does not keep it. The button shows
whenever the Go paper account exists. While `jobOwner.bot` is not `go`, the reset is refused with 409. The same reset
as a command:

```sh
curl -s -X POST -H "Authorization: Bearer $MS_OPERATOR_TOKEN" http://<api-host>/api/v1/operator/paper/reset-balance
```

A success answers 200 with `{"ok": true}`. A refusal changes nothing:

| Answer | Cause | Recovery |
|---|---|---|
| 401 `unauthorized` | The token is wrong, or the api has none. | Send the `MS_OPERATOR_TOKEN` of the api. If the api has no token, add the line `MS_OPERATOR_TOKEN=<token>` to `platform/.dev/env` of the main checkout and restart the api. |
| 409 that names the live switch | `jobOwner.bot` is not `go`. | Complete the [live switch](#live-switch). |
| 409 that names `platform/scripts/backup.sh` | `MS_BACKUP_DIR` holds no marked backup of the last 26 hours. | Run `platform/scripts/backup.sh scheduled` in the main checkout, then repeat the reset. |
| 503 `paper account not seeded` | The Go store has no paper account. | Import the Node book with step 2 of the [live switch](#live-switch). |

`switch-launchd.sh up` sets `MS_BACKUP_DIR` from `backupDir` in `data/settings.json`. If `backupDir` was unset or has
changed since then, set it and run `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` from `platform/` first. A
backup in the default folder of a manual `backup.sh` run does not count.

### Live switch

These are owner steps. No writer runs during the transfer, and only the selected Go combos write after it. The
switch starts from a flat Node book: a disabled Node combo never closes its positions, and the
[Alert handover](#alert-handover) needs a flat Node book. Run the commands from `platform/` of the main checkout.

1. Wait until the Node book has no open position. This query must return 0:

   ```sh
   sqlite3 -readonly ../data/candles.db "SELECT count(*) FROM positions"
   ```

   Then disable every Node bot combo: set `enabled` to `false` in each `bot.bots` entry of `data/settings.json`.
   Run the query again. If a position opened in between, enable its combo again, wait until it closes and retry.
2. Stop the api: `launchctl bootout gui/$(id -u)/com.market-signals.platform-api`. The import needs its stack lock.
   Run the import as a dry run:

   ```sh
   go run ./cmd/ledger-import --book ../data/candles.db --db .dev/ms.db
   ```

   The report must show `"accountCreated": true` and an empty `differences` list. Then run the same command with
   `--commit`. The import carries the Node cash and the Node peak equity into the new Go account.

   If the dry run reports a difference or `"accountCreated": false`, do not commit, and keep Node as the writer.
   Start the api with the `launchctl bootstrap` command of step 3. Leave `owners.bot` at `node`. Enable the Node
   combos in `data/settings.json` again. Open a new issue for the Go store: it already holds a paper account from an
   earlier import, and these steps do not change an existing account.
3. Start the api: `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist`.
   Read the Go settings as in step 4. If a `bot.bots` entry has `enabled` set to `true`, disable it with the `PATCH` of
   step 4, so no Go combo writes yet. Then `PUT` the body `{"bot": "go"}` to the [job owners](#how-the-flags-work) and
   `GET` them. `owners.bot` must be `go`.
4. Enable the Go combos with `PATCH /api/v1/settings`. Read the current `revision` and `bot` block with
   `GET http://<api-host>/api/v1/settings`. Set `enabled` to `true` in the `bot.bots` entries of the selected combos
   and send the whole block back with that revision:

   ```sh
   curl -s -X PATCH -H "Content-Type: application/json" \
     -d '{"baseRevision": <revision>, "bot": <edited bot block>}' http://<api-host>/api/v1/settings
   ```

   A `409` answer names its cause in `code`. With `stale_base_revision`, read the settings again and repeat the step.
   With `bot_needs_pair`, the combo pair is missing from `watchers`, and `pairs` lists it. Add the pair to
   `watchers` first, then repeat the step.
5. Verify. `GET http://<api-host>/api/v1/portfolio` returns the Go book with the cash of the import report.
   `GET http://<api-host>/api/v1/health` lists each enabled combo under `bots`, shows `halted` as `false`, and its
   `degraded` list has no `cycle_hook_error` that names `bot`. After the next bar of each combo,
   `grep 'bot skips the bar' .dev/api.launchd.log` shows the combo. On an event bar of a combo with an active strategy
   whose scope includes the combo, the reason is `paid model calls are off`. If the reason is
   `no strategy assigned to this bot` or `combo not in active strategy scope`, assign a strategy whose scope includes
   the combo before step 6. If `halted` is `true`, the Node book was halted at the import. Clear the halt with the
   halt reset route above only if you would have reset it in Node.
6. Turn on paid calls: `PUT` the body `{"botModelCalls": true}` as shown above. After the next event bar, the health
   route shows a time in `llm.lastOkAt` and in `lastDecisionAt` of the combo. If `lastDecisionAt` moves and
   `llm.lastOkAt` stays empty, the model call failed. Turn paid calls off with `{"botModelCalls": false}` and read
   `.dev/api.launchd.log`.

Rollback:

Before the flag returns to `node`, deploy a revert of the change that removed the engine reads. Without the revert, the
Portfolio page, the alert feed, the position monitor, operator runs and `get_portfolio` keep the Go book while Node
trades its own. Four later changes edit the same lines: the change that removed the engine client, the change that moved
the console settings to Go only, the change that removed the engine signal reads and the
[settings handoff](#settings-handoff) change. Revert them first. Find the five commits from the repository root. The
first command prints the change that removed the engine client. The newest commit that the second command lists moved the
console settings to Go only. The newest commit that the third command lists removed the engine signal reads. The fourth
command prints the handoff change, and the fifth one prints the change that removed the engine reads:

```sh
git log --oneline --diff-filter=D -- platform/internal/api/proxy.go
git log --oneline -S'engineFile' -- platform/web/lib/settings.ts
git log --oneline -S'GET /api/v1/engine/signals' -- platform/internal/api/server.go
git log --oneline --diff-filter=D -- platform/cmd/settings-import/main.go
git log --oneline -S'GET /api/v1/portfolio' -- platform/internal/api/server.go
```

Revert the five in one pull request, the newest first. Leave out each revert that an [Alert rollback](#alert-rollback)
already made. These reverts do not change the owner of the alerts. Work in a separate worktree on a new branch from
`main`, so the main checkout stays on its commit:

```sh
git revert <engine client commit>
git revert <console settings commit>
git revert <engine signal reads commit>
git revert <handoff commit>
git revert <engine reads commit>
```

If a revert conflicts, a later change edits the same lines. Run `git revert --abort`, revert that later change first and
try again.

The deployed revert imports `data/settings.json` at each api start and overwrites the Go settings with it. The Go edits
must be in that file before the deploy. Therefore start with [Export to Node](#export-to-node). It says when to merge the
pull request and when to deploy it. The revert also restores the older text of this runbook, so keep a copy of this file
before you pull.

Deploy the revert while `owners.bot` is still `go` and every Node combo is disabled. Pull `main` and run
`MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` from `platform/` of the main checkout. The revert is live when
`GET http://<api-host>/api/v1/portfolio` answers 404. Reload each open console tab. Then:

1. Turn off paid calls: `PUT` the body `{"botModelCalls": false}`.
2. Disable the Go combos with `PATCH /api/v1/settings` as in step 4, with `enabled` set to `false`.
3. `PUT` the body `{"bot": "node"}` to the job owners and `GET` them. `owners.bot` must be `node`.
4. Enable the Node combos in `data/settings.json`.

While `owners.bot` is `node`, the console does not show the state of the Node bots. The Desk and the instrument page show
no bot badge, and the **Paper bots** card shows the Go entries. Read the state of the Node bots from `bot.bots` in
`data/settings.json`.

Node resumes its book as it was at the switch. The Go-era paper trades stay in the Go ledger only. A Go position that
is open at the rollback stays open in the Go ledger, and no hook settles it while the flag is `node`.

## news

Go reader: none. Go owns news in every stack: the news poller always runs, and the instrument news route, the news
notice and the operator run's `sentinel` block read the Go store. The `jobOwner.news` key stays in the schema until
the flag plumbing goes with the Node retirement in https://github.com/mfittko/market-signals/issues/366. Import the
Node news into a new store first, as the platform README describes under "News poll".

1. Go flag: none needed. A `PUT` of `{"news": ...}` is still accepted and changes no behavior.
2. Node switch: none for the whole job. `NEWSAPI_AI_BACKGROUND` and `GNEWS_BACKGROUND`, both off by default, gate
   only the background polls of the two metered providers (`scripts/news.mjs:299`, `:308-318`). The free sources
   still poll each cycle, and the decision-point refresh stays on. Node news stops with the engine stop.
3. Shadow overlap: both stacks poll the free sources until the engine stops. The stores are separate.
4. Verify: read `GET http://<api-host>/api/v1/instruments/<slug>/news` and check that it lists recent headlines.
5. Revert: none in Go. The Node bot and alert filter keep reading the Node news store.

## Settings, strategies and memories

Go is the only writer of settings, strategies and memories. The api and the launcher read no `data/settings.json`, and
`MS_SETTINGS` has no effect. No command copies engine settings, strategies or memories into the Go store. The daily
backup, the watchdog and `switch-launchd.sh up` still read `backupDir` from `data/settings.json`.

### Settings handoff

These are owner steps. They need the completed [live switch](#live-switch) and [Alert handover](#alert-handover): both
`owners.bot` and `owners.alerts` are `go`, and the engine is stopped. The import commands exist only up to the commit
before the handoff change. Run the commands from `platform/` of the main checkout.

1. Pause every edit of settings, strategies, memories and gate prompts in the console, through the api and in the engine
   files. The commands of step 2 overwrite some Go edits. While the api still runs, note these edits:

   - `GET /api/v1/settings` shows the Go settings. Compare them with `data/settings.json`, except for `backupDir`,
     which Go does not store, and the kept values that this section names below. Note the Go value of each key that
     differs, also when only one side holds the key. The response masks the secrets. The `changed` list of the first
     `settings-import` in step 2 names every overwritten key, a secret included.
   - `GET /api/v1/strategies` shows `activeVersion` and `archived` of each strategy.
   - `GET /api/v1/gate-prompts` shows the draft with `active` 1 of each gate. Without one, the gate uses its built-in
     prompt.
   - This command compares the imported memories. A line with `<` is the Go row, a line with `>` is the engine row:

     ```sh
     diff <(sqlite3 -cmd 'PRAGMA query_only=1' .dev/ms.db "SELECT source_key, source, weight, archived, content
         FROM standing_rules WHERE source_key LIKE 'memory:%' ORDER BY 1") \
       <(sqlite3 -cmd 'PRAGMA query_only=1' ../data/candles.db "SELECT 'memory:' || id, source, weight, archived, content
         FROM memories ORDER BY 1")
     ```

   Keep these first notes until step 5, also when you repeat a step. Then stop the api:
   `launchctl bootout gui/$(id -u)/com.market-signals.platform-api`. Keep the engine stopped. Back up both stores with
   `scripts/backup.sh`.
2. Keep the checkout on the commit before the handoff change. Run each command and read its report before the next one:

   ```sh
   go run ./cmd/settings-import --settings ../data/settings.json --db .dev/ms.db
   go run ./cmd/strategies-import --sqlite ../data/candles.db --db .dev/ms.db
   go run ./cmd/memories-import --sqlite ../data/candles.db --db .dev/ms.db
   go run ./cmd/memories-import -prompts --sqlite ../data/candles.db --db .dev/ms.db
   go run ./cmd/settings-import --settings ../data/settings.json --db .dev/ms.db
   ```

   Add the `changed` list of the first `settings-import` to your notes. Read the reason of each skipped key.
   The entry `backupDir: unknown settings key` is expected. `strategies-import` must exit with 0. For a clash, keep the
   api stopped, follow [Strategy store](../platform/README.md#strategy-store) and run the command again. If that recovery
   tells you to stop, the check failed. The last `settings-import` must print an empty `changed` list.

   If one of these checks fails, do not continue with step 3. While the api is stopped, no stack sends alerts or settles
   the stops and targets of open paper positions. Leave the checkout on the commit before the handoff change and start the
   api again: `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist`. Keep the
   edits paused and correct the cause. Then stop the api as in step 1 and repeat step 2 from its first command.

   `memories-import -prompts` exits with 0 also when its `clashes` list has entries, so read that list. The command left
   each gate in the list unchanged: Go keeps its own versions and its active prompt. This does not stop the handoff. If
   you want the engine prompt of such a gate, note its text from the table `gate_prompts` for step 5.
3. Merge the handoff change, pull `main` and deploy it with `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up`.
   While Go owns the alerts, `up` leaves the engine stopped.
4. Before the first edit, compare the Go side with `data/settings.json` and the tables of `data/candles.db`:

   - `GET /api/v1/settings` shows the settings and masks the secrets. The empty `changed` list of step 2 proves that the
     secrets match, except for a key that step 2 skipped.
   - `GET /api/v1/strategies` lists the names. `GET /api/v1/strategies/{name}` shows the versions of one name with their
     prompts and the active version. Compare them with the table `strategies`.
   - `GET /api/v1/gate-prompts` shows the prompt versions of each gate. Compare them with the table `gate_prompts`.
   - `GET /api/v1/memories` shows the active memories and only counts the archived ones. The `diff` command of step 1
     compares both kinds. It must print nothing now.

   These differences are allowed:

   - the kept values below and the keys that step 2 skipped
   - memories that were created in Go
   - strategy versions that exist only in Go, and released rows of versions that the engine deleted
   - prompt drafts that exist only in Go, and each gate in the `clashes` list of step 2

   If another value differs, keep the edits paused, deploy the previous commit and correct the source. Then stop
   the api and do steps 2 to 4 one more time. If a value still differs after that, do not repeat the steps. Keep the
   handoff change deployed and the edits paused, and open an issue that names the differing keys or rows without any
   secret value.
5. Make the edits that you noted in step 1 again. Until then the Go bot and the alert filter use the active versions of
   the engine. Set the noted settings in the console or with `PATCH /api/v1/settings`, as in step 4 of the
   [live switch](#live-switch). The value `null` removes a key. Enter a secret again if the noted `changed` list names it
   and the engine file does not hold the value that you want. Activate or archive strategies in the console. Use
   `POST /api/v1/gate-prompts` for a gate prompt: the body `{"action": "activate", "id": <id>}` or
   `{"action": "deactivate", "id": <id>}` changes the activation, and
   `{"action": "save", "gate": "<gate>", "prompt": "<text>"}` stores a new draft. Use `POST /api/v1/memories` for a
   memory, as [engine.md](engine.md) shows. Take each id from the Go `GET` routes. Then end the pause. Edit settings in
   the console or with `PATCH /api/v1/settings`, and strategies in the console. An edit of the engine files does not
   reach Go. Memories change through the console chat and `POST /api/v1/memories`.

The import keeps these Go values: the `bot` block while `jobOwner.bot` is `go`, the job owner flags, `botModelCalls` and
`noTradeGateEnabled`. The commands of step 2 overwrite these Go values with the values of the engine: every other
setting, the active and archived states of imported strategies, the activation of gate prompts, and edits of imported
memories, their archive state included.

Rollback rule: before you deploy a commit from before the handoff change, put the Go edits into the engine file and
tables with steps 1 to 3 of [Export to Node](#export-to-node). The restore leaves a stopped engine stopped. That commit
imports `data/settings.json` at each api start and overwrites the Go settings with the values of the file. Its
`strategies-import` and `memories-import` overwrite Go strategies and memories in the same way.

### Settings limits

- `notesFile`, `piBin`, `claudeBin`, `notifierBin` and `sttBin` keep their stored values. No route changes them, because
  `PATCH /api/v1/settings` refuses file and executable paths.
- The **Paper bots** card changes the enabled state, the strategy and the allocation of a bot. Change its risk and leverage
  with `PATCH /api/v1/settings`, as in step 4 of the [live switch](#live-switch). Send the whole `bot` block.
- No console field changes `consoleUrl`. Change it with `PATCH /api/v1/settings`. `switch-launchd.sh up` does not set it.
- The mirror cannot detect every restored engine database before step 2. See the known limit in
  [Strategy store](../platform/README.md#strategy-store).

## Export to Node

Use the export when Node returns and must keep the settings, strategies, memories and gate prompts that were edited in
Go. The command writes a new folder and changes neither store. Run the commands from `platform/` of the main checkout.
The api can run or be stopped. Do not deploy a commit from before the [settings handoff](#settings-handoff) until step 3 is
done. Its api start replaces the Go settings with the values of `data/settings.json`, and the export would then miss
the Go edits.

If Go owns the bot, prepare the revert before step 1. In one pull request, revert these changes in this order: the one
that removed the engine client, the one that moved the console settings to Go only, the one that removed the engine
signal reads, the settings handoff change, and the one that removed the engine reads. The rollback in
[Live switch](#live-switch) shows how to find the five commits. Leave out each revert that an
[Alert rollback](#alert-rollback) already made. Merge the pull request on `main`. Do not pull or
deploy the merged revert before step 4. While Node owns the alerts, no stack sends alerts from step 1 until the engine
runs again, so the review and the merge must be done before that time.

1. Stop the engine: `launchctl bootout gui/$(id -u)/com.market-signals.signal-server`. Wait until
   `launchctl print gui/$(id -u)/com.market-signals.signal-server` reports that it finds no such service. Until
   step 5 is done, make only the edits that these steps name, because the export does not hold a later edit.
2. Export into a new folder. Its parent folder must exist:

   ```sh
   go run ./cmd/engine-export --db .dev/ms.db --sqlite ../data/candles.db --settings ../data/settings.json \
     --out ../tmp/engine-export-1
   ```

   The report lists the row counts, the settings keys that were set, removed or kept, and the data that stays in Go:
   the paper book, signals, candles, news, chat, predictions and rechecks. If the command fails or stops early, run it
   again with another new folder. `restore-sqlite` refuses an incomplete folder. Each folder holds the API keys in
   `settings.json`, so delete the folders that you no longer need.
3. Restore: `scripts/backup.sh restore-sqlite ../tmp/engine-export-1`. This replaces the whole `candles.db` and
   `settings.json`. A Node row that was written after the export is lost. The script keeps the old files in
   `data/.pre-restore-<timestamp>/`.
4. If you disabled the LaunchAgent of the engine, the alert owner decides when you run
   `launchctl enable gui/$(id -u)/com.market-signals.signal-server`. If Node owns the alerts, run it now, because the
   deploy below cannot start a disabled job. If Go owns the alerts, keep the job disabled for now, because a login
   would start a second alert sender. If Go owns the bot, pull `main` with the merged revert, then deploy
   and check it as the rollback in [Live switch](#live-switch) says. While Go owns the alerts, that deploy leaves the
   engine stopped. Otherwise it starts the engine, which opens no trade, because the export disabled every Node bot.
   Next, if Go owns the alerts, follow [Alert rollback](#alert-rollback) through step 4. If Go owns the bot, follow
   steps 1 to 3 of the rollback in [Live switch](#live-switch). Both flags must now read `node`, else two stacks write.
   If the job is still disabled, run the `launchctl enable` command now. If the engine is not running, start it directly
   after that:
   `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.signal-server.plist`.
   If Go owned the alerts, do step 6 of [Alert rollback](#alert-rollback) now. If Go did not own the alerts, check only
   that `curl -fsS http://127.0.0.1:8787/api/health` answers.
5. Enable the Node combos in `data/settings.json`. The export disables every bot, so the engine start opens no trade.
   The console does not show the state of the Node bots, as the rollback in [Live switch](#live-switch) says.

The active versions follow Go. A strategy version or gate prompt that only Node holds stays in the file and is not
active. A memory that only Node holds stays in use.

The Go store does not learn the Node ids of the exported rows. The commands of the
[settings handoff](#settings-handoff) would then repeat them. After a return to Node, `memories-import` would add each
exported Go memory a second time. Go chat drafts would clash in `strategies-import` and in `memories-import -prompts`.
A second switch to Go after such a rollback therefore starts with a backup of the Go store (`scripts/backup.sh`) and
needs a review of these rows before any import runs.

### Rollback drill

The drill passed on 2026-12-24, from 08:58 to 09:02. It ran on copies of a fresh backup. It changed no live store and
used no live job or port. `engine-export` was built from `62ce36d`. The engine ran from a clone at `ce1e98b`, the last
commit whose engine accepts settings writes.

The owner made the backup with `platform/scripts/backup.sh <folder>` and then ran a script on it. The script did these
steps. `<work>` is a temporary folder that the script deleted at the end:

1. Copy `ms.db`, `candles.db` and `settings.json` from the backup to `<work>`.
2. Add one Go-only edit of each kind to the copy of `ms.db`: a setting, an active strategy, a memory and an active
   `filter` prompt.
3. Export: `engine-export --db <work>/ms.db --sqlite <work>/candles.db --settings <work>/settings.json --out <work>/export`.
4. Remove the API keys, the notification settings, the provider URLs, the fallback provider, the notes file and the
   background settings from the exported `settings.json`. Set `provider` to `none`, `predictionEnabled` to `false` and
   each cycle to one minute. Point `piBin` and `claudeBin` to `/usr/bin/false`.
5. Start the engine as a temporary LaunchAgent with `MS_NO_NOTIFY=1`:
   `node scripts/signal-server.mjs --port 18787 --db <work>/export/candles.db --settings <work>/export/settings.json`.

| Check | Result |
|---|---|
| Go strategies, active versions, memories and gate prompts against the export | No row missing or different |
| Go settings against the export, without the keys that only Go reads and the `bot` block | No key differs |
| Enabled Node bots in the export | 0 |
| The four Go-only edits, read from the running engine | All present, the strategy and the prompt active |
| Strategy versions that the engine serves | 34, the number of unarchived versions in the export |
| API keys in the running engine | None |
| Paper cash that the engine serves | Equal to the export |
| Signal cycle | One complete cycle without an error |
| Paper trades after the cycle | 125, the same number as before the engine start |
