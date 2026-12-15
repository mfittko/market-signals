# Job owners

Each job kind (`candles`, `alerts`, `bot`, `news`) has one owner, `node` or `go`. This runbook lists, per kind, how to
switch the owner, what runs twice while both stacks run, how to verify the switch and how to revert it. No step
changes Node code.

## How the flags work

- The flag of a job kind is the settings key `jobOwner.<kind>`. The flags live in the Go settings store only. The
  settings import leaves them alone (`platform/internal/settings/schema.go:33-37`, `:98-99`,
  `platform/internal/settings/store.go:219-224`).
- An unset flag reads as `node`, so a Go alerts or bot job ships disabled
  (`platform/internal/api/settings.go:159-169`). Candles and news ignore the flag; see [candles](#candles) and
  [news](#news).
- `GET` and `PUT /api/v1/operator/job-owners` read and set the flags. Both routes need the operator token
  (`platform/internal/api/server.go:230-231`). Read the current owners:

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
  the same file refuses to start (`platform/cmd/api/main.go:72-77`, `platform/internal/db/stacklock.go:15-20`). This
  lock is the single-instance guarantee for every Go job. No job kind needs its own lease.
- A new Go alerts or bot job must read its `jobOwner.<kind>` flag and idle unless the flag is `go`. The Go flip
  hook does this: it records flips only when `jobOwner.alerts` is `go` (`platform/internal/alert/flips.go`).
- The Node and Go stores are separate SQLite files. Two stacks that run the same job write no shared row.
- Stopping the engine LaunchAgent stops every Node job at once. Alerts and news have no Node off switch and move to Go
  with the engine stop in https://github.com/mfittko/market-signals/issues/366.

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

Go reader: the Go signal reads. With the flag `go`, `/live`, the Desk row, the instrument page
(`GET /api/v1/instruments/{slug}`), the operator snapshot's flip, the event stream and the agent tool
`get_recent_signals` read the Go `signals` table and stop asking the engine
(`platform/internal/alert/signals.go`). Go job: the flip hook of the api's cycle runner
(`platform/internal/alert/flips.go`). With the flag `go`, it records each fresh supertrend flip of the watched pairs
from the Go candle store in that table, with the win rate and the re-detection mark, as the Node cycle does with
notify off: no filter verdict and no push. The hook has a notify path that judges each new flip outside the write
lock and commits the flip, its snapshot, the impulse and their delivery rows in one transaction. The api start wires
no judge, so the hook enqueues no flip or impulse alert. The Go Pushover dispatcher delivers only rows that Go
enqueued; today only the paper ledger's drawdown halt notice enqueues one. `PUSHOVER_ENABLED` decides at enqueue time
whether a row gets a Pushover delivery (`platform/internal/alert/store.go:37-49`).
The Go recheck route `POST /api/v1/recheck` (`platform/internal/api/recheck.go`) stores a new `rechecks` row only
with the flag `go`. Unless the flag is `go`, including when it is unset, it answers 409 and writes nothing, so the
engine's `POST /api/recheck` stays the one writer of recheck history. No console page calls the Go route yet, and the api start wires no recheck model,
so the route answers `no LLM provider configured`.

1. Set the Go flag: `PUT` the body `{"alerts": "go"}`. Go then records flips but sends no push, and the Go signal
   reads show the Go rows. Keep the flag `node` until the Go filter and push ship.
2. Node switch: none. Do not empty the Node watcher list to stop Node alerts. An empty list falls back to the default
   combo, and the Go candle keeper reads the same `watchers` key. Node alerts stop with the engine stop.
3. Shadow overlap: none today. The flip hook idles while the flag is `node`. Once the Go push ships, Node and Go both
   alert on the same flips until the engine stops.
4. Verify: `GET` the job owners and check that `owners.alerts` is `go`.
5. Revert: `PUT` the body `{"alerts": "node"}`.

## bot

Go reader: the Go paper ledger. With the flag `go`, three reads use the Go store and never fall back to Node
(`platform/internal/api/bot.go`). `GET /api/v1/engine/portfolio` serves the Go book in place of the engine
proxy. The instrument route (`GET /api/v1/instruments/{slug}`) adds the chart bot header as `botState` and
`botDecisions`. The health route adds `bots`, `halted` and `llm`. When the Go paper account is not seeded, the
portfolio route returns 503 with `paper account not seeded`, and the chart header and the health fields show an
empty book. Keep the flag `node` until the Node book is imported into the Go ledger. To revert the reads, `PUT`
the body `{"bot": "node"}`.

Node remains the production writer. No Go bot job runs yet. The job-wide `jobOwner.bot` flag defaults to
`node`. It moves only the reads above. It cannot stop Node, select a combo or move the book. Node checks
`bot.bots` per combo. Leave live settings unchanged. Production cutover belongs to #366.

### Offline paper handoff

From `platform/`, with Node supporting `node:sqlite`, run `go test -count=1 -v -run '^TestPaperSwitch$' ./internal/queue`.
The test uses synthetic inputs and separate disposable Node and Go SQLite files. It runs without a scheduler,
live data or notifications. Expect refusal messages followed by a passing test.

1. **Switch.** Start with matching books. After Node opens a `WTICO/USD|M5` position, stop the outgoing writer
   first. Both stacks must have every combo disabled because the bots share one paper account. The rehearsal
   imports the selected combo’s new entries. For positions open in both copies at the baseline it also
   imports fresh marks with their timestamps and replays closes against the original position, releasing
   margin and booking the realized profit or loss once. Go compares open positions, trades, starting balance,
   cash, peak equity and halt state before changing owner. Only M5 resumes on Go.
2. **Refusal and retry.** In either direction, an enabled writer (including M15) or a reconciliation difference
   leaves both books and ownership unchanged. Inspect the reported writer or first differing field. Stop all
   writers, correct the fixture discrepancy and retry. Repeating a stopped transfer adds no duplicate trade.
   A stale flag, a changed mark without a newer timestamp or a close before the last successful mark blocks
   transfer. The rehearsal checks each Node operation, including multiple marks between transfers.
   Node marks all positions in a quoted instrument. A change to another combo also blocks transfer.
   If Node opened and closed a position between transfers, the trade lacks the original stop. Restart
   from matching copies with the position still open instead of reconstructing it from the trade.
3. **Rollback.** After Go closes and reopens M5, stop Go and check both stacks again. Transfer the current
   M5 positions, trades and shared account state back to Node. Verify the Go profit survives, M15 stays
   unchanged and only M5 can write on Node.

The single-threaded test checks explicit combo settings and tracks successful operations in memory.
It cannot fence external writers. The book and settings commit separately. If interrupted, discard both
copies and rerun the test from scratch.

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
