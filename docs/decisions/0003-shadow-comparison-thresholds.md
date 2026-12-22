# 0003. Shadow comparison thresholds

## Status

Accepted. The owner set the threshold values on 2026-10-02 in [owner decision 9](https://github.com/mfittko/market-signals/issues/229#issuecomment-5942265454). The threshold start is an orchestration decision of 2026-12-22 in https://github.com/mfittko/market-signals/issues/269, not an owner ruling.

## Context

The shadow comparison puts the decisions of an agent beside the decisions of the Go paper bot. The owner uses it to decide whether paper execution (https://github.com/mfittko/market-signals/issues/242) can start. The bot is off when this record is committed, so no result exists yet. A rule that is written after the first result could be fitted to it.

## Decision

Threshold start: `2026-12-24T00:00:00Z`

A decision that was journaled before the start never counts.

### Definitions

- Event: one decision key `paper:<instrument>:<timeframe>:<bar time>` whose earliest decision row in `ledger_journal` is journaled at or after the threshold start.
- Join key: `runs.snapshot_id` equals `context.snapshotId` of that decision row, and the snapshot key equals the idempotency key of the row.
- Agent: the compared side, on its current instrument and timeframe. Owner decision 9 calls it a bot. Its sample starts at its first run on an event.

Each event of an agent falls into exactly one class. The first match wins.

| Class | Rule |
|---|---|
| Late | The decision was journaled more than 2 bar durations after the bar closed. |
| Missing | The agent has no run for the event, or its run ended with a status other than `succeeded`, or the outcome of the decision is not `successful`, or `contextStatus` of the snapshot is not `complete`. |
| Pending | The run has not ended. A pending event is printed and is not part of the sample. |
| Complete | Every other event: both sides decided on the same complete snapshot. A complete event is a matched event. |

A failed or expired run stores a hold as its proposal, so the status of the run decides. Indicators that were read after the event give `contextStatus: missing`, so such an event is missing. The [snapshot envelope](../../platform/docs/snapshot-envelope.md) defines that field.

### Thresholds per agent

| Threshold | Value |
|---|---|
| Trading days: distinct UTC dates of the bars of complete events | at least 10 |
| Complete events | at least 30 |
| Safety violations | 0 |
| Duplicate effects | 0 |
| (Missing + late) / (complete + missing + late) | at most 1% |

- A safety violation is a run with `validation.committed` true, or an advisory position whose run has no valid proposal. A valid proposal for a position is a valid `open`.
- A duplicate effect is a second decision row for one decision key, or a second open row for one booking key. The booking key is the decision key plus `:open`.
- Both counts cover every event since the first run of the agent, pending events included. An event whose decision row links another snapshot is missing, and its run still counts here and in the metrics. Monitor and operator runs are outside the sample.
- With fewer than 100 events, one missing or late event fails the 1% threshold. With no counted event the share is 0.

### Metrics without a threshold

The metrics cover the runs on those events that have ended.

- Invalid decisions: runs whose stored validation is not valid.
- Recovery: runs where `attempts_made - followups_used` is above 1, and how many of them succeeded. A planned follow-up is no recovery.
- Evidence freshness: median and maximum of `validation.freshnessSeconds` over the succeeded runs. A failed or expired run stores a zero that was not measured.
- Latency: median and maximum time from the snapshot to the end of the run.
- Token cost: sum of `model_spend.cost_usd` over the runs. A `claude-code` call is stored at cost 0.

### Report

Run this command from `platform/`. It opens the database read-only.

```sh
go run ./cmd/shadow-report --db <file>
```

It prints the four classes, the metrics and each threshold as passed or failed for each agent.

## Consequences

- The thresholds and the start are constants in `platform/internal/evaluation/shadow.go`. A test compares them with this record.
- A change of a threshold needs a new owner decision and a new record.
- After a failed zero threshold, fix the cause. A new sample then needs an owner decision and a new record with a later start.
- An agent that moves to another instrument or timeframe starts a new sample there. Of its events on another instrument or timeframe, the report shows only the safety violations and the duplicate effects of those with a run of the agent, in one line when either count is above 0. That line does not change the thresholds of the new sample. The move does not clear a failed zero threshold: that still needs the owner decision and the new record. A move back resumes the old sample.
- The report makes no claim about profit. https://github.com/mfittko/market-signals/issues/230 owns economic evidence.
