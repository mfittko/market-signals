# Snapshot envelope

Every JSON-object snapshot the Go API stores carries an envelope. The envelope says which version of this document the snapshot follows and whether its context was knowable at the event. Version 1 covers both Go paper decision capture and receiver enrichment.

## Fields

| Field | Value |
|---|---|
| `envelopeVersion` | `1` |
| `contextStatus` | `complete` when the snapshot's indicators describe the moment of its event; `missing` when they are absent or were read after the event |
| `indicatorsSource` | `store`, `engine-current` or `missing` when the receiver added the indicators; absent, or the producer's own label, when the indicators came with the snapshot; an operator snapshot labels its store summary `store` |
| `indicatorsAsOf` | with `store`: the open time of the newest stored bar used |
| `indicatorsObservedAt` | with `engine-current`: the time the receiver read the engine's current indicators |

## Per source

| Source | Indicators | `contextStatus` |
|---|---|---|
| Engine event (`source = 'engine'`) | Sent by the engine, or added by the receiver: the summary of the 300 stored bars up to `asOf`, else the engine's current levels, else none. An event without a parsable `asOf` reads no store bar. While `jobOwner.bot` is `go`, the engine is not asked. | `complete` for indicators sent without a label, for a `store` label and for indicators sent with a producer `store` label. `missing` for `engine-current` (a read after the event), for `missing`, for null indicators (a `store` label included) and for any other producer label. |
| Monitor wake (`source = 'monitor'`) | Added by the receiver: the summary of the newest bars of a fresh store, else the engine's current levels, else none. While `jobOwner.bot` is `go`, the engine is not asked. | `complete` for `store` and `engine-current`: a wake reads at its own event time. `missing` for `missing`. |
| Operator trigger (`source = 'operator'`) | The store summary (labelled `store`). A store without a fresh window of 120 bars refuses the run with the stale-store error, so no snapshot is stored. | `complete` when it holds indicators, `missing` otherwise. |
| Demo run (`source = 'demo'`) | None. | `missing`. |

| Identity and timing | Go paper decision | Operator trigger |
|---|---|---|
| `instrument`, `granularity`, `event` | Caller’s instrument, timeframe and event kind | Agent’s instrument and timeframe, event `operator` |
| `asOf`, `close`, `candles` | Exact event bar and up to 30 bars ending there | Latest completed bar and 30 bars ending there |
| `feed`, `availableAt` | Feed and observed bar availability | Omitted |
| `capturedAt`, `engineStrategy` | UTC capture time and decision strategy reference | UTC capture time and bot reference if resolved |
| Decision link | The decision journal’s `idempotency_key` matches `snapshots.idem_key` and its `context.snapshotId` identifies the snapshot | The run’s `snapshot_id` identifies the snapshot. No paper decision is required. |

HTTP engine events use the producer’s `idempotencyKey` to link a later legacy decision. Go ignores incoming `late` and `lagMs`. It measures lag from bar close (`asOf` plus one bar) to receipt before enrichment. Only a lag strictly greater than two bars sets `late: true` and `lagMs` (whole milliseconds) and suppresses runs. The queue writes `taken_at` after enrichment.

A payload that is not a JSON object, or is `null`, is stored as received, without an envelope. If a number in an engine object exceeds the receiver’s floating-point range, ingest returns HTTP 400 without storing a snapshot or queuing runs. When the receiver cannot encode an enriched engine event or monitor wake (a NaN or an infinity in a store summary), it drops the indicators and their time and stores `indicatorsSource: missing` with `contextStatus: missing`.

The receiver takes an engine event's digest before adding receipt labels, indicators and envelope fields. A matching retry keeps the original payload, lag and runs even if the new enrichment would exceed the snapshot size limit. A conflicting digest returns 409. A new oversized snapshot returns 413. Later research must link to the original snapshot and record its own observation time.

## Go paper decision capture

`api.CapturePaperSnapshot` reads completed bars from SQLite. It fails if the exact event bar is absent. Pass the original bytes to `queue.PreparePaperDecision` on every attempt so the decision key, payload and digest survive later bars and strategy activations. Capture starts no scheduler or model call.

On a new bar, the offline paper hook reads the Go ledger at capture time, even during catch-up. The balance and marks can be newer than `asOf`. The prompt uses this frozen view. A ledger read error stops capture before any model call or decision write. Restore ledger access and retry the bar. Once a decision or safe hold commits, the hook reuses the stored bytes for that combo and bar without reading the account or positions again.

Standing rules and cached news also reflect capture time. Both can postdate the event bar. The prompt treats them as untrusted instrument context. Each block is omitted independently when empty. Neither changes the indicator cutoff or status.

If a rules, news or required settings read fails, or the snapshot exceeds `queue.MaxSnapshotBytes`, the hook stops before inference or decision writes. The limit applies both to the prepared snapshot and to each worker’s copy with its strategy included. The queue checks current targets again at commit because assignments can change during inference. Restore access or reduce the input and retry. A rollback before commit allows fresh capture. Replaying a committed decision or safe hold skips all advisory reads, even after restart or a later bar.

| Field | Value |
|---|---|
| `instrument`, `granularity` | Candle store key supplied by the caller |
| `portfolio` | One consistent read of cash, boolean `halted`, equity and all open positions in ID order. Equity adds locked margin and signed unrealized profit or loss at stored marks to cash. A flat account has `positions: []`. An unseeded ledger omits the field and the prompt uses `{}`. |
| `portfolio.positions[]` | Each open position includes `id`, `instrument`, `side`, `notional`, `units`, `entry_price`, `entry_time`, `leverage`, `margin`, `stop`, `target`, `last_mark`, `granularity` and `unrealized`. When unset, `target` and `granularity` remain present as JSON `null`. |
| `feed`, `event` | Caller’s feed identifier and event kind |
| `asOf`, `close`, `candles` | Event bar open time in UTC with nine fractional digits, its closing price and up to 30 completed bars ending there |
| `availableAt` | Caller’s observation of when the completed event bar became available, in UTC RFC3339 |
| `capturedAt` | Time Go assembled the snapshot, in UTC RFC3339 |
| `traderMemories` | Active rules formatted by `memory.Context` within 1,200 UTF-16 units. |
| `sentinel` | Up to five instrument headlines published in the 24 hours through `capturedAt` and fetched by then, inclusive. Newest first, ties by ascending URL. `asOf` is the newest publication time and `escalation` covers only those headlines. Each carries title, source, UTC time and a web URL if available. A nonempty provider appears only when `sentinelSourceFootnotes` is absent, `true` or `"1"`. Summaries stay out. |
| `indicators` | Summary of up to 300 completed bars through `asOf`, with `indicatorsSource: store`, `indicatorsAsOf` equal to `asOf` and `contextStatus: complete`. With fewer than 15 bars, both labels (`indicatorsSource` and `contextStatus`) are `missing` and the summary and its time are absent. |
| `engineStrategy` | Reference below, from the strategy and resolution time supplied for this decision. The queue reserves `strategy` for the claimed run. |

### Run the shadow cycle locally

Only the test fixture registers `api.PaperHook` with `scheduler.Runner`.
It uses synthetic inputs, a migrated SQLite file and a local stub behind
the gateway. The production scheduler leaves this hook disabled. Even an
open proposal records a decision without booking a trade.

From `platform/`, run the scheduled cycle, replay, recovery and coverage checks.

```sh
go test -count=1 -run '^Test(PaperCycleClosure|PaperHook.*|DecisionCoverage)$' ./internal/api
```

Full validation also requires `go test -p 1 ./...` from `platform/`,
`npm run verify` from the repository root and green CI.

| Cycle requirement (#359) | Evidence |
|---|---|
| One decision per combo and completed bar, no booking | `TestPaperCycleClosure` ticks twice, compares the journal proposal with the Node open fixture and checks the portfolio stays unchanged. |
| Frozen context and chart | `TestPaperCycleClosure` checks the active strategy, 300-bar indicator cutoff, ledger, memories and cached sentinel against the snapshot and gateway request. It excludes `backtestFlips` and `winRatePct` and reads the linked run’s frozen candles through the chart route. |
| Prompt, schema and untrusted text | `TestGoldenDecisionPrompts` and `TestGoldenDecisions` check Node parity. `TestPaperCycleClosure` checks hostile rules and headlines in a tool-free request. `TestUntrustedToolResultStaysWrapped` covers tool output separately. |
| Reasoned fallback holds | `TestRunDecision` checks journaled holds for provider errors, timeouts, refusals and invalid replies. |
| Atomic writes and receiver independence | `TestRecordDecision` and `TestRecordDecisionRollback` check linked snapshot, journal and run writes. `TestPaperHookReplay` allows another writer during inference and exercises a stalled receiver and an absent receiver. |
| Backlog and expiry | `TestDecisionBacklog` and `TestDecisionCoverage` check outcomes, missing bars and lateness, including a positive `afterClose` in the API. `TestQueuedExpiryClaimAndReap` checks the separate expiry rule. [Console coverage](../web/e2e/coverage.e2e.mjs) checks the Runs view. |

For recovery, reuse the original cycle starts, cutoff and `afterClose` with
`api.ExpectedPaperBars` and read `DecisionBacklog` with a fresh context.
An absent event bar, failed capture, cancellation before commit or rollback
leaves the key missing. Restore the input or storage and retry the original
cycle. A crash before commit can cost another model call (`TestPaperHookFailures`).
After commit, a matching retry reuses the decision or fallback hold even
after restart or a later bar (`TestPaperHookReplay`).

On a digest conflict, check the feed, event and strategy against the original
inputs. Restore any changed inputs. If the stored digest, snapshot payload
or journal link is damaged, repair the records before retrying. Never
overwrite the committed decision with a new one (`TestPaperHookFailures`).

## Operator and producer strategy reference

When Go resolves the active bot strategy for an operator snapshot, it records `engineStrategy` without the prompt. If no strategy resolves, Go omits the field. A later activation leaves the stored reference unchanged. The console strategy frozen separately on a run takes precedence when present.

| Field | Value |
|---|---|
| `engineStrategy.name` | Bot strategy name |
| `engineStrategy.dbVersion` | Numeric version in the strategy store |
| `engineStrategy.version` | First eight lowercase hex characters of the SHA-256 hash of the prompt |
| `engineStrategy.resolvedAt` | Time Go resolved the strategy, in UTC RFC3339 |

## Operator portfolio and trader memories

While `jobOwner.bot` is `go`, an operator snapshot takes `portfolio` from the Go paper account, with the fields of the Go paper decision above, and `traderMemories` from `memory.Context`. With any other value both come from the engine. An account that is not seeded or cannot be read fails the run, and no snapshot is stored. A failed memories read omits only `traderMemories`.

## Rows stored before version 1

A snapshot stored before the envelope has no `envelopeVersion`. Stored rows are never rewritten. A monitor started without an enricher stores its wakes without the envelope.

## Paper decision backlog

Call `queue.Store.DecisionBacklog` with the `[]queue.ExpectedPaperBar` already due.
Supply the instrument, granularity, bar open (`AsOf`) and deadline for each.
The query normalizes times to UTC. The deadline must be at or after bar close.
Equivalent `PaperDecisionKey` values share one row in first input order.
Correct conflicting deadlines or invalid inputs before retrying.

The query reads snapshots and decision journals together. It never discovers
expected bars, checks the clock or calls a model. Each row separately counts
linked runs with status `expired`. Neither fan-out nor receiver arrival labels
affect decision coverage. A valid
open, close or hold records `successful` in the journal context's `outcome`
field. A runtime fallback hold records `failed` in the same transaction.
Replay preserves the original record. Older untagged holds are `unknown`
because a model can give the same reason as a fallback. Older opens and
closes count as successful.

Only a key with neither record is `missing`. Its snapshot ID is zero and
its journal time and delay are absent. Otherwise delay is journal time
minus deadline. A positive delay also counts as late, regardless of outcome.
The report omits prompts, reasons and diagnostics. Inconsistent links,
duplicate decisions, invalid outcomes, unreadable times or database errors
invalidate the whole report. Restore consistent records or access and retry.

### Console decision backlog

From Runs, open Decision backlog. Supply the original regular schedule for
one instrument and granularity. `GET /api/v1/decision-coverage` accepts
`instrument`, `granularity`, `first` and `through` (inclusive UTC cycle starts
like `2026-01-02T03:05:00Z`), `cadence` (positive seconds between starts) and
`afterClose` (nonnegative seconds from bar close to deadline). Use at most
31 days and 2,000 starts per query. Split around gaps or schedule changes.
Only starts through the current time count. A missing decision can still be
within its deadline. Evidence reflects the current journal, even for an
earlier window. These are technical counts, with no qualification threshold.

The JSON response contains six counts and a `rows` array. The `expected`
count equals the number of distinct bars and the sum of `successful`,
`failed`, `missing` and `unknown`. The `late` count overlaps those outcomes.

Each row gives the bar start (`asOf`), `deadline`, `outcome`, a boolean
`late` flag and the separate count of linked expired runs (`expiredRuns`).
For a recorded decision, the row also includes the numeric `snapshotId`,
`journalAt` and `delay`. Timestamps use UTC RFC 3339. The delay is a signed
Go duration string such as `-1s`, `0s` or `1µs`. A row with outcome `missing`
omits all three decision fields and sets `late` to false.

## Counts by instrument and day

The query counts engine snapshots by instrument and UTC day of storage (`taken_at`). `complete` and `missing` count snapshots with that `contextStatus`, including late snapshots. `snapshots - complete - missing` counts rows without an envelope. `late` counts snapshots stored with `late: true`, as the health stats do. `failed_runs` counts the failed runs of these snapshots. The store is SQLite.

```sql
SELECT s.instrument,
       substr(s.taken_at, 1, 10) AS day,
       count(DISTINCT s.id) AS snapshots,
       count(DISTINCT CASE WHEN s.payload->>'contextStatus' = 'complete' THEN s.id END) AS complete,
       count(DISTINCT CASE WHEN s.payload->>'contextStatus' = 'missing' THEN s.id END) AS missing,
       count(DISTINCT CASE WHEN s.payload->'late' = 'true' THEN s.id END) AS late,
       count(CASE WHEN r.status = 'failed' THEN r.id END) AS failed_runs
FROM snapshots s
LEFT JOIN runs r ON r.snapshot_id = s.id
WHERE s.source = 'engine'
GROUP BY s.instrument, day
ORDER BY day, s.instrument
```

`TestSnapshotEnvelopeCountsQuery` in `platform/internal/api` runs this block on a test database.
