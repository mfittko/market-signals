package alert

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// flipWindow is the engine's candle window for flip detection.
const flipWindow = 500

// FlipHook records the fresh supertrend flips of the cycle's watched pairs in signals, as the engine's cycle does
// with notify off: verdict null, notified 0, and a duplicate mark for a re-detection. It idles unless Go owns
// alerts. It reads candles from the store only, so a pair whose last closed bar is not stored yet waits for a
// later cycle. Skips are logged and return nil; only a store error fails the hook.
func FlipHook(d *sql.DB, log *slog.Logger) scheduler.Hook {
	return scheduler.Hook{Name: "flips", Run: func(ctx context.Context, c scheduler.Cycle) error {
		snap, err := settings.Load(ctx, d)
		if err != nil {
			return err
		}
		if snap.Values[settings.JobOwnerKey("alerts")] != "go" {
			return nil
		}
		bar, err := domain.GranularityDuration(c.Granularity)
		if err != nil {
			log.Warn("flip hook skips an unknown granularity", "granularity", c.Granularity, "err", err)
			return nil
		}
		fresh := 1
		if v, ok := snap.Values["freshBars"].(float64); ok {
			fresh = int(v)
		}
		w, _ := snap.Values["watchers"].(string)
		for _, p := range slices.Sorted(maps.Keys(settings.PairSet(w))) {
			inst, rest, _ := strings.Cut(p, "|")
			gran, _, _ := strings.Cut(rest, "|") // the scheduler's Granularities reading
			if inst == "" || strings.TrimSpace(gran) != c.Granularity {
				continue
			}
			if err := recordFlip(ctx, d, log, inst, c.Granularity, bar, fresh, c.Start); err != nil {
				return err
			}
		}
		return nil
	}}
}

// recordFlip records the last flip of one pair when it is fresh at start.
func recordFlip(ctx context.Context, d *sql.DB, log *slog.Logger, inst, gran string, bar time.Duration, fresh int, start time.Time) error {
	// the last closed bar opened at or before start minus one bar; it must be the one that closed in the last bar
	cs, err := marketdata.Through(ctx, d, inst, gran, start.Add(-bar), flipWindow)
	if err != nil {
		return err
	}
	if len(cs) < flipWindow || !cs[len(cs)-1].Time.Add(2*bar).After(start) {
		log.Debug("flip hook skips a pair without its last closed bar or a full window", "instrument", inst, "granularity", gran, "bars", len(cs))
		return nil
	}
	candles := toIndicator(cs)
	st, err := indicator.Supertrend(candles, 10, 3)
	if err != nil {
		return nil // unreachable with a full window
	}
	flips := indicator.Flips(candles, st)
	if len(flips) == 0 {
		return nil
	}
	f := flips[len(flips)-1]
	if len(cs)-1-f.Index > fresh {
		return nil
	}
	at := cs[f.Index].Time
	inserted := false
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		// Ownership can change between pairs. Check again under the write lock.
		snap, err := settings.Load(ctx, tx)
		if err != nil || snap.Values[settings.JobOwnerKey("alerts")] != "go" {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, win_rate)
			VALUES ($1, $2, $3, 'supertrend-flip', $4, $5, $6) ON CONFLICT DO NOTHING`,
			inst, gran, db.TS(at), f.Signal, f.Price, indicator.WinRate(flips))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err // an existing row: already processed
		}
		inserted = true
		// the engine's newest 10 flips before its insert, so this row is left out
		rows, err := tx.QueryContext(ctx, `SELECT time, signal FROM signals WHERE instrument = $1 AND granularity = $2
			AND kind = 'supertrend-flip' AND time != $3 ORDER BY time DESC LIMIT 10`, inst, gran, db.TS(at))
		if err != nil {
			return err
		}
		var near *time.Time
		for rows.Next() {
			var t time.Time
			var sig string
			if err := rows.Scan(&t, &sig); err != nil {
				rows.Close()
				return err
			}
			if near == nil && sig == f.Signal && t.Sub(at).Abs() <= 3*bar {
				near = &t
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil || near == nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE signals SET verdict = 'duplicate', reason = $1, notified = 0
			WHERE instrument = $2 AND granularity = $3 AND time = $4 AND kind = 'supertrend-flip'`,
			"re-detection of "+near.UTC().Format(marketdata.EngineTime), inst, gran, db.TS(at))
		return err
	})
	if err == nil && inserted {
		log.Info("flip recorded", "instrument", inst, "granularity", gran, "time", at, "signal", f.Signal)
	}
	return err
}

// toIndicator converts stored bars for the indicator package.
func toIndicator(cs []marketdata.Candle) []indicator.Candle {
	out := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		out[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}
