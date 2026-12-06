# Job owners

Each job kind (`candles`, `alerts`, `bot`, `news`) has one owner, `node` or `go`. This runbook lists, per kind, how to
switch the owner, what runs twice while both stacks run, how to verify the switch and how to revert it. No step
changes Node code.

## How the flags work

- The flag of a job kind is the settings key `jobOwner.<kind>`. The flags live in the Go settings store only. The
  settings import leaves them alone (`platform/internal/settings/schema.go:33-37`, `:98-99`).
- An unset flag reads as `node`, so a Go job ships disabled (`platform/internal/api/settings.go:159-169`).
- `GET` and `PUT /api/v1/operator/job-owners` read and set the flags. Both routes need the operator token
  (`platform/internal/api/server.go:230-231`). Read the current owners:

  ```sh
  curl -s -H "Authorization: Bearer $MS_OPERATOR_TOKEN" http://<api-host>/api/v1/operator/job-owners
  ```

  Set one owner. The body names the job kind and its new owner. An unknown kind or a value other than `node` or
  `go` is refused:

  ```sh
  curl -s -X PUT -H "Authorization: Bearer $MS_OPERATOR_TOKEN" -H "Content-Type: application/json" \
    -d '{"candles": "go"}' http://<api-host>/api/v1/operator/job-owners
  ```

- One Go api runs per database file. At start the api takes a file lock next to the database, and a second api on
  the same file refuses to start (`platform/cmd/api/main.go:71-76`, `platform/internal/db/stacklock.go:15-20`). This
  lock is the single-instance guarantee for every Go job. No job kind needs its own lease.
- A new Go job must read its `jobOwner.<kind>` flag and idle unless the flag is `go`. The candle keeper does this on
  every tick (`platform/internal/marketdata/keeper.go:95-98`).
- The Node and Go stores are separate SQLite files. Two stacks that run the same job write no shared row.
- Stopping the engine LaunchAgent stops every Node job at once. Alerts and news have no Node off switch and move to Go
  with the engine stop in https://github.com/mfittko/market-signals/issues/366.

## candles

Go reader: the candle keeper, `marketdata.Owned`, the position monitor's store branch and the Desk freshness.

1. Set the Go flag: `PUT` the body `{"candles": "go"}`.
2. Node switch: set `keepFresh` to `false` in the Node settings. This stops the Node keep-fresh sweep
   (`scripts/keep-fresh.mjs:279`).
3. Shadow overlap: the Node HTF refresh and the Node watcher cycle's own candle fetches still run. Both stacks may
   fetch the same candles upstream. The stores are separate, so the duplicate reads are accepted.
4. Verify: `GET` the job owners and check `"candles": "go"`. Then read `GET http://<api-host>/api/v1/health`. While
   Go owns candles, the `degraded` list shows `feed_unreachable` when the keeper cannot fetch or store a combo, and
   `feed_age` when stored candles are more than 3 bars behind. A list without these two entries means the keeper
   keeps the store fresh.
5. Revert: `PUT` the body `{"candles": "node"}`, then set `keepFresh` back to `true` in the Node settings. The keeper
   idles on its next tick.

## alerts

Go reader: none yet. No Go alert job exists. The Go Pushover dispatcher delivers only rows that Go enqueued, and
`PUSHOVER_ENABLED` gates it.

1. Set the Go flag: `PUT` the body `{"alerts": "go"}`. Until a Go alert job ships, this changes no behavior.
2. Node switch: none. Do not empty the Node watcher list to stop Node alerts. An empty list falls back to the default
   combo, and the Go candle keeper reads the same `watchers` key. Node alerts stop with the engine stop.
3. Shadow overlap: none today. Once a Go alert job ships, Node and Go both alert on the same flips until the engine
   stops.
4. Verify: `GET` the job owners and check `"alerts": "go"`.
5. Revert: `PUT` the body `{"alerts": "node"}`.

## bot

Go reader: none yet. No Go bot job exists.

1. Set the Go flag: `PUT` the body `{"bot": "go"}`. Until a Go bot job ships, this changes no behavior.
2. Node switch: the per-combo bot enable. Set `enabled` to `false` on each combo entry under `bot.bots` in the Node
   settings. A disabled combo skips its deliberation (`scripts/bot.mjs:339`).
3. Shadow overlap: none today. Once a Go bot job ships, a combo that is enabled in Node and owned by Go deliberates and
   trades in both stacks. Turn off the Node combo before you set the flag to `go`.
4. Verify: `GET` the job owners and check `"bot": "go"`. Check in the Node settings that each entry under
   `bot.bots` has `enabled` set to `false`.
5. Revert: `PUT` the body `{"bot": "node"}`, then set `enabled` back to `true` on each Node combo.

## news

Go reader: none yet. No Go news job exists.

1. Set the Go flag: `PUT` the body `{"news": "go"}`. Until a Go news job ships, this changes no behavior.
2. Node switch: none for the whole job. The `NEWSAPI_AI_BACKGROUND` setting stops only the paid background poll
   (`scripts/news.mjs:299`). The free sources still poll each cycle, and the decision-point refresh stays on. Node
   news stops with the engine stop.
3. Shadow overlap: none today. Once a Go news job ships, both stacks poll the free sources until the engine stops.
4. Verify: `GET` the job owners and check `"news": "go"`.
5. Revert: `PUT` the body `{"news": "node"}`.
