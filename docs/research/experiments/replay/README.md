# Research replay: earlier sessions for a WTI plan

`research-replay` reads a fixed trade plan and an exported M1 bid and ask file. It lists the earlier New York sessions on which the plan can be checked at the same New York clock time, and counts each other date under one reason code. It reads local files only and needs no database, no credential and no network. The same inputs give the same bytes.

## Command

Run it from `platform/`:

```sh
go run ./cmd/research-replay --spec ../docs/research/experiments/e0/spec.json --plan <plan.json> --data <export.csv>
```

The three flags are required:

| Flag | Value |
|---|---|
| `--spec` | Experiment spec JSON. The replay reads the instrument, the bar length, the dataset digest and the decision delay. The [E0 spec](../e0/spec.json) pins the WTICO/USD M1 export and its delay. |
| `--plan` | Plan JSON. It has exactly the fields in [Plan file](#plan-file). |
| `--data` | Exported bid and ask CSV. It must match the spec's sha256, instrument, granularity, header and ascending times. |

On success the command prints one JSON object to standard output and exits 0. A refused plan, spec or export prints a message to standard error, prints nothing to standard output and exits 1. A missing flag or an extra argument prints the usage line to standard error and exits 2.

## Plan file

The plan has exactly seven fields:

| Field | Value |
|---|---|
| `instrument` | Must equal the instrument in the spec. |
| `side` | `long` or `short`. |
| `entry` | Positive finite number. |
| `stop` | Positive finite number, below `entry` for a long and above `entry` for a short. |
| `target` | Positive finite number, above `entry` for a long and below `entry` for a short. |
| `holdMinutes` | Whole number from 1 to 1,380. |
| `decision` | RFC 3339 time, such as `2026-10-01T14:00:00Z`. |

```json
{"instrument": "WTICO/USD", "side": "long", "entry": 70.00, "stop": 69.65, "target": 70.70, "holdMinutes": 120, "decision": "2026-10-01T14:00:00Z"}
```

A plan that the replay cannot judge is refused before any output. This covers a missing field, an unknown field such as a trailing stop, a value of the wrong type, a side other than `long` or `short`, a level that is not a positive finite number, a stop or target on the wrong side of the entry, a holding time outside 1 to 1,380, a missing or malformed decision time and another instrument than the spec. The message names the field and the recovery: the corrected value or the removed field.

## Result

The output object has these fields:

| Field | Meaning |
|---|---|
| `method` | `sessions/v1`. |
| `mode` | `retrospective`. |
| `specSha256` | sha256 of the spec file. |
| `dataSha256` | sha256 of the export. |
| `plan` | The checked plan. |
| `maxGapMinutes` | The missing-minute limit, `5`. |
| `examinedDates` | Number of New York dates examined. |
| `excluded` | Object with a count for each of the five reason codes. All five keys are present, with `0` where no date has that reason. |
| `sessions` | Array of usable sessions. It is empty when no date is usable. |

Each session in `sessions` has:

| Field | Meaning |
|---|---|
| `date` | New York calendar date, `YYYY-MM-DD`. |
| `entry` | UTC RFC 3339 open time of the entry bar. |
| `missingMinutes` | Total missing minutes in the accepted session at the start, middle and end of its horizon. |

## Rules

- **Cutoff.** A bar is used only when its end is at or before the decision time. A bar ends `barSeconds` after its open, which is 60 seconds for M1. The bars are cut at the decision time before any date is examined, so rows after the decision change no session and no count.
- **Days.** Each New York calendar date from the date of the first bar to the day before the decision date is examined once. The decision date itself is never examined.
- **Clock.** The decision time is converted to New York clock time on each date. The time zone data applies the summer time change.
- **Entry bar.** The expected bar opens at the New York clock time plus the decision delay of the spec, rounded up to the next bar. The entry bar is the first bar that opens at or after the expected bar, on the examined date or the next date, among the bars left by the cutoff. In the E0 spec the delay is 2,212 ms: without a missing bar, a decision at 10:00:00 New York enters at the open of the 10:01 bar. A session keeps the examined clock-time date, also when its entry bar opens on the next date.
- **Horizon.** The holding time is `holdMinutes`, counted from the open of the entry bar. It is a whole number from 1 to 1,380, so it does not reach the same clock time on the next day. On the day with 23 hours in March it can. A date whose horizon ends after the decision time gets the reason `short`.
- **Missing minutes.** A pause of up to 5 missing one-minute bars is allowed at the start before the entry bar, between two bars of the horizon and at the end of the horizon. A pause of 5 is accepted and one of 6 is refused. The missing minutes of each accepted session are counted and shown.
- **No look at the result.** A session is accepted or refused over its complete horizon, before any stop or target is applied. Two plans that differ only in stop and target give the same sessions and counts.

Each date that is not usable gets the first matching reason in this order:

| Code | Meaning |
|---|---|
| `closed` | No bar opens at or after the expected bar, on that date or the next date, within the bars left by the cutoff. Also a first bar that opens at or after the expected bar plus `holdMinutes` when more than 5 one-minute bars are missing before it: a weekend, a holiday or a halt. |
| `no_entry` | More than 5 one-minute bars are missing before the first bar. |
| `quote` | A bar in the session has a price that is not a positive finite number, a high below its open or close, a low above its open or close, or an ask below its bid. |
| `gap` | More than 5 one-minute bars are missing between two bars of the horizon, for example over the daily halt. |
| `short` | More than 5 one-minute bars are missing at the end of the horizon, for example on a day with an early close. |

The usable sessions plus the counts of all five excluded reasons add up to `examinedDates`. A bad price on one date gets the reason `quote` and does not stop the run.

## Limit of a retrospective study

The command studies an exported file of bid and ask bars. It does not show what the live program had received at a past moment. The export has no receipt time, so the replay assumes that each bar was available at its end. The export has no flag for a complete bar, so the replay also assumes that each bar is complete at its end. It keeps no receipt times and no versions of corrected bars.

The command has no holiday or session calendar. It reports what the file shows and does not say why the market had no bar. It follows the New York clock on each date, which is not the London session for a few weeks each year. The first release covers M1 bars of the WTICO/USD export described by the E0 spec. It computes no fill, share or return.
