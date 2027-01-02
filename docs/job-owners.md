# Job owners

Go runs every job kind: `candles`, `alerts`, `bot` and `news`. No setting and no route gives a job to another owner. This
runbook lists, per kind, what the job does and how to verify it.

On the live setup, Go owns every kind since 2026-12-23. The [Node engine](engine.md) is removed. The [Alert handover](#alert-handover)
and the [live switch](#live-switch) stay as the record. Their steps name the [old flags](#old-job-owner-flags), which are
removed. The [settings handoff](#settings-handoff) is a record too, because its import commands are removed. There is no
rollback to Node. [Way back](#way-back) says how to undo a faulty change.

## A restored or copied store

A restored store with Pushover keys, watched pairs and a model provider sends messages and pays for the alert filter as
soon as the api starts. Its enabled bots also trade, and they pay for decisions while `botModelCalls` is on. The stored
keys also pay for these calls:

- News triage and news summaries, when the news of an instrument is read.
- Runs of enabled `llm` agents, while a worker runs.
- The strategy coach, autogrill, the console chat, speech input and price predictions, when they are used.
- The suggested questions of the copilot, while its panel is open.

To prevent this, run this command on the store file before the api and the worker start:

```sh
sqlite3 <store file> "UPDATE settings SET value = 'false' WHERE key IN ('PUSHOVER_ENABLED', 'botModelCalls');
  DELETE FROM settings WHERE key IN ('OPENAI_API_KEY', 'ANTHROPIC_API_KEY', 'TYPESAFE_API_KEY', 'sttOpenaiKey',
    'INWORLD_API_KEY', 'NEWSAPI_AI_KEY', 'GNEWS_KEY', 'PUSHOVER_TOKEN', 'PUSHOVER_USER', 'filterModel',
    'ALPACA_PAPER_KEY_ID', 'ALPACA_PAPER_SECRET', 'ALPACA_PAPER_ACCOUNT');
  INSERT INTO settings (key, value, revision) SELECT 'provider', '\"none\"', max(revision) FROM settings_revisions WHERE true
    ON CONFLICT (key) DO UPDATE SET value = excluded.value"
```

The command switches off new Pushover messages and the paid bot decisions. The provider `none` stops the alert filter
and the console chat, also when they used `claude-code`, which needs no key. The command also deletes `filterModel`,
because the filter with its own model runs with the provider `none` too. The provider `none` also stops the suggested
questions. The other callers also run with the provider `none`. They stop because their keys are deleted. `PUSHOVER_ENABLED` is read
only when a message is queued, so a message that was already queued stops only because the Pushover keys are deleted.
The command deletes the keys of NewsAPI.ai and GNews too, because both copies would otherwise share one news budget.
The command also disconnects the copy from the [Alpaca test account](../platform/README.md#alpaca-test-account), which
otherwise both copies would use. An order of one copy would then stop the other one, as
[Watch of the Alpaca account](../platform/README.md#watch-of-the-alpaca-account) describes.

To use these services in that copy later, enter the keys again, select the provider and, if the alert filter had its own
model, that model, and switch Pushover and the paid decisions on. The command does not stop agents with the runtime `claude-code`. They use the `claude` login of the
computer and run only while a worker runs. The enabled bots still settle their open positions.

A new store has no Pushover keys, no model provider and no `botModelCalls`, so it sends nothing and pays for nothing.

To move the live copy to a cluster, follow [Move the live copy to a cluster](../platform/deploy/move.md).

## Old job owner flags

Until the removal, the settings key `jobOwner.<kind>` named the owner of a job, `node` or `go`, and the route
`/api/v1/operator/job-owners` read and set it. The route now answers 404. An older store can still hold the keys. The
api ignores them, and no settings route returns or writes them.

## One api per store

One Go api runs per database file. At start the api takes a file lock next to the database, and a second api on
the same file refuses to start (`platform/cmd/api/main.go`, `platform/internal/db/stacklock.go`). This
lock is the single-instance guarantee for every Go job. No job kind needs its own lease.

## candles

Go reader: none. Go owns candles in every stack: the candle keeper always runs, and every Go candle, chart,
indicator and quote read uses the Go store, with the stale-store error when the store cannot answer. One read
differs: the live route of an instrument page reads the price provider when the store has no fresh bars.

Verify: wait two minutes after the api start, so the keeper finishes one sweep. It ticks 5 s after each whole
minute. Before that sweep the health route ignores the keeper. Then read `GET http://<api-host>/api/v1/health`.
The `degraded` list shows `feed_unreachable` when the keeper cannot fetch or store a combo, when a combo has no
usable [price source](../platform/README.md#price-sources), when the price basis of a pair has changed,
or when the keeper has not finished a sweep for over 5 minutes. It shows `feed_age` when stored candles are more than 3 bars behind. A list
without these two entries, read after that wait, means the keeper keeps the store fresh.

## alerts

Go reader: the Go signal reads. `/live`, the Desk row, the instrument page
(`GET /api/v1/instruments/{slug}`), the operator snapshot's flip, the event stream, the agent tool
`get_recent_signals` and the console signal feed (`GET /api/v1/signals`) read the Go `signals` table
(`platform/internal/alert/signals.go`). The Alerts page and the browser notifications of the console
use this feed. The old path `GET /api/v1/engine/signals` answers 404, so reload a
console tab that still uses it. The feed takes the watched pairs from the Go settings.

Go job: the flip hook of the api's cycle runner (`platform/internal/alert/flips.go`). It takes each
fresh supertrend flip of the watched pairs from the Go candle store and judges it with the LLM filter
(`platform/internal/api/flip_judge.go`). One transaction then commits the flip with its verdict, its snapshot, the
impulse and their delivery rows. The Go Pushover dispatcher delivers these rows. `PUSHOVER_ENABLED` decides at enqueue
time whether a row gets a Pushover delivery (`platform/internal/alert/store.go:37-49`). The flip and the impulse of a
pair in the setting `mutedPairs` get no delivery row. When one pair fails, the other pairs of the timeframe still run,
and the cycle reports the error with the name of the pair.

While Pushover is on, new fires of the [alert rules](../platform/README.md#alert-rules)
(`platform/internal/rules/evaluate.go`) also queue messages. These messages need no model call.

The [follow-through watches](../platform/README.md#follow-through-watches) and their Pushover messages
(`platform/internal/watch/hook.go`) need a watched M1 pair and no model call.

**The flip hook makes paid filter calls for the watched pairs, unless the table below turns the filter off.**
`botModelCalls` does not cover these calls. With the filter on, one new tradeable flip makes one filter decision, with at most one
fallback call. If the flip changes during the decision, the hook decides once more. Each billed call writes one `model_spend` row
with the call site `alert_filter`. When the spend of the day reaches `llmDailyCapUsd`, Go makes no OpenAI call.
For a flip of an Alpaca instrument, Go already stops at
[80% of this value](../platform/README.md#signal-alerts-of-alpaca), and the message goes out unfiltered unless `claude-code` answers.
`claude-code` calls cost 0, so the cap does not stop them. If a configured `claude-code` provider answers, its answer
decides the alert and can suppress it. Otherwise the alert goes out with a `filter error:` reason.

`filterModel`, `provider` and `llmFallbackProvider` in the Go settings store select the filter model:

| Value | Filter |
|---|---|
| `filterModel` set | Its `provider`, `openai` or `claude-code`, and its `model` replace `provider` and the model of the chat, also when `provider` is `none`. `openai` uses the stored key and counts as `openai-compatible` while `OPENAI_BASE_URL` is set. The other rows then describe only `llmFallbackProvider`. |
| `openai`, `openai-compatible` | The OpenAI-shaped endpoint of the settings. `openai` as `llmFallbackProvider` always uses the official OpenAI endpoint, also when `OPENAI_BASE_URL` is set. |
| `claude-code` | The local `claude` binary that the api found at its start. Another path in `claudeBin` fails the call. |
| `none` | Off. Go sends every flip unfiltered. |
| `pi`, `anthropic` | No Go backend. The call fails, and the fallback is tried. |
| `provider` unset | With `ANTHROPIC_API_KEY`, Go selects `anthropic`, which has no Go backend. Otherwise, with `OPENAI_API_KEY`, Go selects `openai`, or `openai-compatible` when `OPENAI_BASE_URL` is set. With neither key, the filter is off and Go sends every flip unfiltered. |

When every configured model fails, the alert goes out with a `filter error:` reason. The filter reads stored news only
and fetches none. The payload and the alert messages use the machine zone from `TZ`, else from the `/etc/localtime`
link. If `TZ` is set and names no known zone, the api logs a warning with the zone that it uses instead. Without a zone
name the api logs a warning and uses UTC.

The Go recheck route `POST /api/v1/recheck` (`platform/internal/api/recheck.go`) stores a new `rechecks` row. No console page calls the Go route yet, and the api start wires no recheck model,
so the route answers `no LLM provider configured`.

### Alert handover

This section is the record of the handover on 2026-12-23. Do not run its steps. They set and read the removed flag, and
Go now sends alerts as soon as the api starts.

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

- The operator token works. `GET` the [job owners](#old-job-owner-flags) and check that `owners.alerts` is `node`. An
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
- The console notifications are on, if you want them after the handover. Open Settings, tab Notifications, in each
  browser that you use. Under "Alerts and notifications", allow notifications and tick "Signals sent as alerts, new alert
  rule fires, and follow-through watches". The console raises a notification only while one of its tabs is open. On the
  page Alerts, tick the pairs that you want alerts for under "Signal alerts per instrument". The pair of a bot has the same box in its row on the page Bots. When no pair is stored, Go still watches the default pair, which is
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
  Then `GET` the [job owners](#old-job-owner-flags) and check that `owners.bot` is `go`. Keep every Node combo disabled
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

Keep the engine stopped. The next login loads its LaunchAgent again, which adds a second sender.
`launchctl disable gui/$(id -u)/com.market-signals.signal-server` blocks that. Then
[remove the LaunchAgent](launch-agents.md#remove-the-old-launchagents).

Health can also list `filter_failing` right after step 5, because failed flips that Node stored and the import copied
count too. While only such flips count, the condition says nothing about the filter calls of Go. Check the filter
provider with the two provider queries of the preparation list above. The condition clears when Go gets a verdict for a
new flip; the [alert delivery section](../platform/README.md#alert-delivery) lists the other cases.

`switch-launchd.sh up` deploys the api, the worker and the console. It never starts, stops or
changes the engine job.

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

These rules apply if a step before step 5 fails, or if `GET` still shows `node` after step 5. Until step 2 has stopped
the engine, Node still sends alerts. After that, no stack sends until `GET` shows `go`, so correct the cause without
delay and keep the engine stopped.

If the api is stopped, start it again with the `launchctl bootstrap` command of step 4 while you correct the cause. Then
stop it as in step 1. Repeat step 2 if it failed. Then run steps 3 to 6 in order, also when a later step than 3 failed.
Do not skip the import of step 3.

If `GET` gives no owners, read the flag from the store: `sqlite3 .dev/ms.db "SELECT value FROM settings WHERE key =
'jobOwner.alerts'"`. No row and `"node"` both mean `node`.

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

Go reader: the Go paper ledger. These reads use the Go paper account:
the Portfolio page and the alert feed (`GET /api/v1/portfolio`), the halt state of the position monitor, operator runs
and the agent tool `get_portfolio`. The indicators of monitor wakes and engine events come from the Go candle store
only. When the Go paper account is not seeded, the portfolio route returns 503 with `paper account not seeded`, and the
monitor judgments, the operator runs and the tool fail.

Two more reads use the Go store (`platform/internal/api/bot.go`). The instrument route
(`GET /api/v1/instruments/{slug}`) holds the chart bot header as `botState` and `botDecisions`. The health route holds
`bots`, `halted` and `llm`. Without a seeded account they show an empty book.

Go job: the `bot` hook of the api's cycle runner, which runs after the flip hook (`platform/internal/api/paper.go`,
`platform/cmd/api/main.go`). The hook `alpaca_bot` does the same for the Alpaca pairs as the last step of the cycle, with the
differences in [Paper bots of Alpaca](../platform/README.md#paper-bots-of-alpaca).

The hook returns at once for a catch-up bucket after an outage; the replay of the current bucket then judges every missed bar. Per watched pair of
the cycle granularity, it handles the last completed bar in this order:

1. The Go `bot.bots` entry of the combo is enabled, or the combo has an open position in the Go ledger.
2. The Go candle store holds the bar.
3. Settle the bar: replay the stops and targets, mark the combo, apply the drawdown kill switch and check the
   [loss limit of the bot](#bot-pause).
4. Stop when the combo is disabled, the Go paper account is halted or the bot is paused.
5. Detect the event: a fresh flip, else a volume impulse, else a review of an adverse open position.
6. Require an active strategy whose scope includes the combo.
7. Require `botModelCalls`.
8. Capture the decision snapshot, decide with one model call and book the decision with the sizing rule of the removed Node engine.

A disabled Go combo settles its open position and decides nothing: the position keeps its stop and target and counts
for the kill switch. This also holds after the `bot.bots` entry is removed or its strategy is archived. The pair must
stay watched.

Each skipped bar logs `bot skips the bar` with a `reason`: `disabled`, `not watched`, `no stored bar`, `halted`,
`paused`, `no event`, `no strategy assigned to this bot`, `combo not in active strategy scope` or `paid model calls are off`.
An Alpaca bot has three more reasons. With `last bar of the session`, it decides again in the next session. With
`The daily budget for Alpaca instruments is used up`, 80% of the daily model budget is spent, and it asks the model again on the next day.
With `no time left for the model call`, the cycle leaves less than 30 seconds for the call. The bot stores no decision, so
the next bar can still use the flip while it is fresh.
For the two strategy reasons, assign a strategy whose scope includes the combo; the next event decides. An enabled bot
whose strategy is archived or missing also logs `no strategy assigned to this bot`, with the name in `strategy`. Its
open position keeps its stop and target. A failed pair logs `bot pair failed`, and the health route
then lists `cycle_hook_error` with the hook name `bot` or `alpaca_bot`.

`GET /api/v1/health` shows `lastSkip` for each entry of `bots`, and the card **Paper bots** on the page Bots shows it as a
line. It holds the start of the last skipped bar in `bar` and the logged text in `reason`. Each reason counts except
`disabled`, `no stored bar`, `no event` and `last bar of the session`, which keep the earlier skip. `lastSkip` is null when
the bar has a decision. The api keeps it in memory only, so after a restart it is null until the next skip that counts.

```sh
curl -s http://<api-host>/api/v1/health | jq '.bots[] | {combo, lastSkip}'
```

Two settings control the Go bot:

- The `bot.bots` entries of the Go store select the Go combos. A combo trades only while its entry is enabled and its pair
  is watched.
- `botModelCalls`, set with `PUT /api/v1/operator/bot-model-calls`, allows the paid model calls. It reads as off when
  unset. With it off, an event bar writes no snapshot, no decision and no queue run.

The api also makes the [weekly strategy review](../platform/README.md#weekly-strategy-review). The first api start makes
the first review, also when no combo is enabled yet. That review is then empty, and the next one is due on the following
Saturday at 06:00 UTC.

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
route. It sets the peak equity to the current equity. A healthy account stays unchanged:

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

The **Paper bots** card on the console page Bots shows each paused bot with its reason, also while it is switched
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
whenever the Go paper account exists. The same reset as a command:

```sh
curl -s -X POST -H "Authorization: Bearer $MS_OPERATOR_TOKEN" http://<api-host>/api/v1/operator/paper/reset-balance
```

A success answers 200 with `{"ok": true}`. A refusal changes nothing:

| Answer | Cause | Recovery |
|---|---|---|
| 401 `unauthorized` | The token is wrong, or the api has none. | Send the `MS_OPERATOR_TOKEN` of the api. If the api has no token, add the line `MS_OPERATOR_TOKEN=<token>` to `platform/.dev/env` of the main checkout and restart the api. |
| 409 that names `platform/scripts/backup.sh` | `MS_BACKUP_DIR` holds no marked backup of the last 26 hours. | Run `platform/scripts/backup.sh scheduled` in the main checkout, then repeat the reset. |
| 503 `paper account not seeded` | The Go store has no paper account. | For a new copy without instruments, read the api log, repair `config/candle-symbols.json` and restart the api. For a copy that takes over a Node book, import that book with step 2 of the [live switch](#live-switch). |

`switch-launchd.sh up` sets `MS_BACKUP_DIR` from `backupDir` in `data/settings.json`. If `backupDir` was unset or has
changed since then, set it and run `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` from `platform/` first. A
backup in the default folder of a manual `backup.sh` run does not count.

### Live switch

This section is the record of the switch on 2026-12-23. For another copy that takes over a Node book, steps 1, 2, 4, 5
and 6 still apply. Leave out the `owners.bot` sentence of step 2, and the `PUT` and the `GET` of the removed flag in
step 3. What comes before step 2 depends on the Go store:

- [A new copy](../platform/README.md#start-a-new-copy) runs step 2 before its first api start, because that start creates
  a paper account and the import then cannot create one. Keep the api stopped until the import is committed, also after a
  failed dry run. A new store holds no `bot.bots` entry, so it needs no `PATCH`.
- If the store already holds `bot.bots` entries, set `enabled` to `false` in each one with the `PATCH` of step 4 before
  step 2, because the Go bot trades as soon as the api starts.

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

   If the dry run reports a difference or `"accountCreated": false`, do not commit.
   Start the api with the `launchctl bootstrap` command of step 3. Leave `owners.bot` at `node`. With a difference,
   correct the cause and repeat step 2. No paper bot runs until then, because step 1 disabled the Node combos. With
   `"accountCreated": false`, open a new issue for the Go store: it already holds a paper account from an
   earlier import or from the first api start of a new copy, and these steps do not change an existing account.
3. Start the api: `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist`.
   Read the Go settings as in step 4. If a `bot.bots` entry has `enabled` set to `true`, disable it with the `PATCH` of
   step 4, so no Go combo writes yet. Then `PUT` the body `{"bot": "go"}` to the [job owners](#old-job-owner-flags) and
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

## news

Go reader: none. Go owns news in every stack: the news poller always runs, and the instrument news route, the news
notice and the operator run's `sentinel` block read the Go store. To take over the archived Node news, import it into a
new store first, as the platform README describes under "News poll".

Verify: read `GET http://<api-host>/api/v1/instruments/<slug>/news` and check that it lists recent headlines.

## Settings, strategies and memories

Go is the only writer of settings, strategies and memories. The api and the launcher read no `data/settings.json`, and
`MS_SETTINGS` has no effect. No command copies engine settings, strategies or memories into the Go store. The daily
backup, the watchdog and `switch-launchd.sh up` still read `backupDir` from `data/settings.json`.

### Settings handoff

The final import ended on 2026-12-24 at 08:25. It changed no setting, no memory and no active strategy. It stored the
missing engine id of one gate prompt and changed no activation. Go kept its own rows of 20 strategy versions, whose
text equals the engine text. The handoff change (commit `62ce36d`) is deployed. The commands `settings-import`,
`strategies-import` and `memories-import` no longer exist on `main`.

An edit of the engine files does not reach Go. Make each edit here:

- Settings: the console Settings page or `PATCH /api/v1/settings`, as in step 4 of the [live switch](#live-switch). The
  value `null` removes a key.
- Strategies: the console Strategies page.
- Gate prompts: `POST /api/v1/gate-prompts`. The body `{"action": "save", "gate": "<gate>", "prompt": "<text>"}` stores
  a new draft. The body `{"action": "activate", "id": <id>}` or `{"action": "deactivate", "id": <id>}` changes the
  activation. Take the id from `GET /api/v1/gate-prompts`.
- Memories: the console chat adds one. `POST /api/v1/memories` changes one with the body
  `{"action": "edit", "id": <id>, "content": "<text>"}`, `{"action": "reweight", "id": <id>, "weight": <1 to 5>}` or
  `{"action": "archive", "id": <id>}`. Take the id from `GET /api/v1/memories`.

Do not revert the handoff change, and do not deploy a commit from before it. The api of such a commit imports
`data/settings.json` at each start and overwrites Go settings with the old values of that file.

### Settings limits

- `notesFile`, `piBin`, `claudeBin`, `notifierBin` and `sttBin` keep their stored values. No route changes them, because
  `PATCH /api/v1/settings` refuses file and executable paths.
- The **Paper bots** card on the page Bots changes the enabled state, the strategy and the allocation of a bot and the signal alerts
  of its pair, and its button **Add bot** adds a bot that is off. Change the risk and leverage of a bot with `PATCH /api/v1/settings`, as in step 4 of the
  [live switch](#live-switch). Send the whole `bot` block.
- No console field changes `consoleUrl`. Change it with `PATCH /api/v1/settings`. `switch-launchd.sh up` does not set it.

## Way back

Go keeps every job kind, and no setting gives a job to another stack. A revert to a commit that still reads the
[old flags](#old-job-owner-flags) stops the Go alerts and the Go bot, unless the store still holds `jobOwner.alerts` and
`jobOwner.bot` with the value `go`.

To undo a faulty change, revert its commit on `main` in a pull request and merge it. Pull `main` in the main checkout.
Then run `MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up` from `platform/`. The api, the worker and the console
then run the reverted code.

When several changes are merged, revert the newest change first, down to the faulty one, in one pull request.

If the change added a migration file in `platform/migrations/sqlite/`, keep that file in the revert. The live store has
already applied it, and the api applies only files with a higher number (`platform/internal/db/sqlite.go`). Undo the
schema change with a new migration file that has the next number.

Never go back past the handoff change. [Settings handoff](#settings-handoff) gives the reason.

After the [old LaunchAgents are removed](launch-agents.md#remove-the-old-launchagents), do not revert the change that made
`up` independent of the engine plist, and do not deploy a commit from before it. The older `up` refuses to run without
that plist.

## History

These two records are history only. There is no way back to Node. Do not run the commands of the drill.

### Rollback drill of 2026-12-24

The drill passed on 2026-12-24, from 08:58 to 09:02. It ran on copies of a fresh backup, changed no live store and used
no live job or port. `engine-export` was built from `62ce36d`. The engine ran from a clone at `ce1e98b`, the last commit
whose engine accepted settings writes.

The owner made the backup with `platform/scripts/backup.sh <folder>` and ran a script on it. The script worked in a
temporary folder `<work>` and deleted it at the end:

1. It copied `ms.db`, `candles.db` and `settings.json` from the backup to `<work>`.
2. It added four Go-only edits to the copy of `ms.db`: a setting, an active strategy, a memory and an active `filter`
   prompt.
3. It exported the Go data with
   `engine-export --db <work>/ms.db --sqlite <work>/candles.db --settings <work>/settings.json --out <work>/export`.
4. It removed the API keys, the notification settings and the provider URLs from the exported `settings.json`, set
   `provider` to `none` and set each cycle to one minute.
5. It started the engine as a temporary LaunchAgent with `MS_NO_NOTIFY=1` and the command
   `node scripts/signal-server.mjs --port 18787 --db <work>/export/candles.db --settings <work>/export/settings.json`.

| Check | Result |
|---|---|
| Go strategies, active versions, memories and gate prompts against the export | No row was missing or different |
| Go settings against the export, without the keys that only Go reads and the `bot` block | No key differed |
| Enabled Node bots in the export | 0 |
| The four Go-only edits, read from the running engine | All were present, the strategy and the prompt were active |
| Strategy versions that the engine served | 34, the number of unarchived versions in the export |
| API keys in the running engine | None |
| Paper cash that the engine served | Equal to the export |
| Signal cycle | One complete cycle ran without an error |
| Paper trades after the cycle | 125, the same number as before the engine start |

### Days without the engine, 2026-12-27 to 2026-12-29

The api ran without a restart from 2026-12-27 02:35:28 on commit `d4a142b`. The owner's check passed on 2026-12-29 at
09:33:34. The files and tables of Node were unchanged, and no request went to Node.

The owner made five kinds of saves in this window, and Go stored them:

- chart footnotes off and on
- the NATGAS M5 alerts off and on
- the silver paper bot off
- one strategy draft through the chat
- one memory through the chat

The revision of the Go settings went from 14 to 23.

The owner then [confirmed](https://github.com/mfittko/market-signals/issues/366#issuecomment-8179733442) that no job kind
returns to Node.
