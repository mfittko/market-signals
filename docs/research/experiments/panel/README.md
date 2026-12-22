# PANEL: the console prediction panel against the bid and ask bars

The [spec](spec.json) is the preregistration. It fixes the population, the measures and the decisions, and it labels every value. In the published history, the first spec commit comes before any code that computes a result. Some rules were set later than that order suggests. The next section names them.

## Record of the rules

The local commits were rebuilt once before the first push. Code existed at that time. The rebuilt spec commit added these rules:

- the block form of the bootstrap
- the random stream
- one export only
- publication of the first completed run
- the wider rounding rule

At that time, an older owner export of the engine predictions up to 2026-12-07 existed on disk. It was made for another study. The agents of this study did not open it.

The orchestrator later counted the rows of that export per provider, action, pair and day, and computed no outcome. After that count, and before any outcome, the population was limited to runs with the provider `typesafe-jev` (2026-12-22). [Issue 429](https://github.com/mfittko/market-signals/issues/429) holds this rule and its reason.

## Start of the run

The slice `run` starts when the store holds runs of `typesafe-jev` on at least 20 UTC days. This read-only command counts these days. Run it from the root of the main checkout:

```sh
sqlite3 -readonly -header -csv platform/.dev/ms.db "
ATTACH 'file:data/candles.db?mode=ro' AS engine;
SELECT count(DISTINCT date(asked_at)) AS utc_days
FROM (
  SELECT asked_at FROM main.predictions WHERE provider = 'typesafe-jev'
  UNION ALL
  SELECT asked_at FROM engine.predictions WHERE provider = 'typesafe-jev'
);
"
```

## Exports

The owner makes both exports of this study once. A later export is a new study with its own spec. Both exports use only runs with the provider `typesafe-jev`. The files stay in the git-ignored folder `tmp/research-export/`. Run the check and both export commands from the root of the main checkout, in this order. All three open every database read-only.

The bars must reach past the window of the last run. The study counts a run whose window ends after the last bar as `censored`. Check this before the first export:

```sh
sqlite3 -readonly -header -csv data/research/history.db "
ATTACH 'file:platform/.dev/ms.db?mode=ro' AS platform;
ATTACH 'file:data/candles.db?mode=ro' AS engine;
WITH seconds(granularity, candle) AS (
  VALUES ('M1', 60), ('M5', 300), ('M15', 900), ('M30', 1800), ('H1', 3600), ('H4', 14400)
),
runs AS (
  SELECT instrument, granularity, horizon_bars, asked_at FROM platform.predictions
  WHERE provider = 'typesafe-jev'
  UNION ALL
  SELECT instrument, granularity, horizon_bars, asked_at FROM engine.predictions AS e
  WHERE provider = 'typesafe-jev'
    AND NOT EXISTS (SELECT 1 FROM platform.predictions AS p WHERE p.engine_id = e.id)
),
windows AS (
  SELECT instrument, strftime('%Y-%m-%dT%H:%M:%fZ', asked_at, (horizon_bars * candle) || ' seconds') AS window_end
  FROM runs LEFT JOIN seconds USING (granularity)
),
bars AS (
  SELECT instrument, strftime('%Y-%m-%dT%H:%M:%fZ', (
    SELECT max(time) FROM candles_ba AS c WHERE c.instrument = i.instrument AND c.granularity = 'M1'
  ), '60 seconds') AS last_bar_end
  FROM (SELECT DISTINCT instrument FROM runs) AS i
)
SELECT instrument, last_bar_end, max(window_end) AS last_window_end,
  count(*) FILTER (WHERE window_end > coalesce(last_bar_end, '')) AS runs_after_last_bar
FROM windows JOIN bars USING (instrument)
GROUP BY instrument
ORDER BY instrument;
"
```

It prints one row per instrument and no result of the study. The query writes all times in one format, so they compare as instants. An instrument is behind when it has a `last_bar_end` and `runs_after_last_bar` is above 0. Then wait for the daily top-up of `history.db` and run the check again. An empty `last_bar_end` means that the instrument has no bars. It needs no wait when `history.db` does not cover the instrument: a top-up adds no bars for it, and the study counts its runs as `no_candles`. Runs from the newest hours can stay after the last bar, because the panel can store new runs after each top-up. These runs count as `censored`.

The first command writes every platform row of `typesafe-jev`, plus every such engine row that the platform database did not import:

```sh
sqlite3 -readonly -header -csv platform/.dev/ms.db "
ATTACH 'file:data/candles.db?mode=ro' AS engine;
SELECT instrument, granularity, candle_time, forming, price, horizon_bars, asked_at, action, probabilities
FROM main.predictions
WHERE provider = 'typesafe-jev'
UNION ALL
SELECT instrument, granularity, candle_time, forming, price, horizon_bars, asked_at, action, probabilities
FROM engine.predictions AS e
WHERE provider = 'typesafe-jev'
  AND NOT EXISTS (SELECT 1 FROM main.predictions AS p WHERE p.engine_id = e.id)
ORDER BY 7, 1, 2, 3, 4, 5, 6, 8, 9;
" > tmp/research-export/predictions.csv
```

The second command writes the M1 bid and ask bars of every instrument in the predictions. The range starts one day before the first `candle_time` and ends one day after the last:

```sh
sqlite3 -readonly -header -csv data/research/history.db "
ATTACH 'file:platform/.dev/ms.db?mode=ro' AS platform;
ATTACH 'file:data/candles.db?mode=ro' AS engine;
WITH runs AS (
  SELECT instrument, candle_time FROM platform.predictions WHERE provider = 'typesafe-jev'
  UNION ALL
  SELECT instrument, candle_time FROM engine.predictions WHERE provider = 'typesafe-jev'
)
SELECT * FROM candles_ba
WHERE granularity = 'M1'
  AND instrument IN (SELECT instrument FROM runs)
  AND time BETWEEN (SELECT strftime('%Y-%m-%dT%H:%M:%S', min(julianday(candle_time)), '-1 day') FROM runs)
  AND (SELECT strftime('%Y-%m-%dT%H:%M:%S', max(julianday(candle_time)), '+1 day', '+1 second') FROM runs)
ORDER BY instrument, time;
" > tmp/research-export/candles-ba-m1-predictions.csv
```

The databases store times with different numbers of fractional digits. The second command therefore finds the first and the last `candle_time` as instants. It compares the bar times with bounds in whole seconds, and the bar exactly one day after the last `candle_time` is included.

Print the sha256 of both files. A reviewed commit then writes them into the spec, in place of the two `null` values:

```sh
shasum -a 256 tmp/research-export/predictions.csv tmp/research-export/candles-ba-m1-predictions.csv
```

## Run

The command refuses to run while a sha256 in the spec is `null` or different from the file. It stops at a malformed row and names its line. For a malformed value in the candle export it names the instrument, and the line number then counts only the header and the rows of that instrument. It finds the exports from the root of the checkout that holds the spec. From `platform/`:

```sh
go run ./cmd/research-panel --spec ../docs/research/experiments/panel/spec.json --out <existing output directory>
```

It writes `artifact.json` and `report.md` into the output directory and prints their sha256. It writes both under temporary names first, so a failed write leaves the old files in place. The first completed run is published whatever it shows. The report is not published yet.
