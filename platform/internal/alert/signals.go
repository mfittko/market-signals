package alert

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// Signal is one stored signal row. The outcome fields are set only by WithOutcomes.
type Signal struct {
	Instrument, Granularity string
	Time                    time.Time
	Kind, Signal            string
	Price, WinRate          *float64
	Verdict, Reason         *string
	Notified                int // 0 or 1, as stored

	OutcomePct, AdverseOutcomePct *float64
	AdverseOpen                   bool
}

// FilterFailing reports whether every flip that the filter judged at the newest three bar close times of all pairs
// failed, with the newest close at most 24 hours before now. A flip sent with the filter off counts as judged. A
// failure whose stored reason names the daily model cap does not count, because health reports the cap itself. The match
// is "gateway: cap_", because the 90-unit limit cuts the reason of two failed providers inside "cap_reached".
// reason is the stored text at the newest of these close times, the first one in text order when several flips share it.
// It can hold a part of a provider's answer or an address, so it never leaves the api as it is.
func FilterFailing(ctx context.Context, d *sql.DB, now time.Time) (failing bool, reason string, err error) {
	// max() is the only min or max aggregate of the outer select, so SQLite takes first_reason from the row with the newest close
	err = d.QueryRowContext(ctx, `SELECT total(failed) = 3 AND max(closed) * 1000 >= $1, COALESCE(first_reason, '') FROM (
		SELECT unixepoch(time) + substr(granularity, 2) * CASE substr(granularity, 1, 1) WHEN 'H' THEN 3600 ELSE 60 END AS closed,
			min(COALESCE(reason, '') GLOB 'filter error:*') AS failed, min(COALESCE(reason, '')) AS first_reason
		FROM signals
		WHERE kind = 'supertrend-flip' AND verdict IN ('alert', 'suppress', 'unfiltered')
			AND instr(COALESCE(reason, ''), 'gateway: cap_') = 0
		GROUP BY closed ORDER BY closed DESC LIMIT 3)`, now.Add(-24*time.Hour).UnixMilli()).Scan(&failing, &reason)
	return failing, reason, err
}

// RecentSignals returns the newest limit stored signals of every kind for one pair, newest first. On one bar the
// kinds come in descending order, as the engine's read returns them.
func RecentSignals(ctx context.Context, d *sql.DB, instrument, granularity string, limit int) ([]Signal, error) {
	return recent(ctx, d, instrument, granularity, "", limit)
}

// RecentFlips is RecentSignals with only the supertrend flips.
func RecentFlips(ctx context.Context, d *sql.DB, instrument, granularity string, limit int) ([]Signal, error) {
	return recent(ctx, d, instrument, granularity, ` AND kind = 'supertrend-flip'`, limit)
}

func recent(ctx context.Context, d *sql.DB, instrument, granularity, filter string, limit int) ([]Signal, error) {
	rows, err := d.QueryContext(ctx, `SELECT time, kind, signal, price, win_rate, verdict, reason, notified FROM signals
		WHERE instrument = $1 AND granularity = $2`+filter+` ORDER BY time DESC, kind DESC LIMIT $3`, instrument, granularity, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		s := Signal{Instrument: instrument, Granularity: granularity}
		if err := rows.Scan(&s.Time, &s.Kind, &s.Signal, &s.Price, &s.WinRate, &s.Verdict, &s.Reason, &s.Notified); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// WithOutcomes sets the engine's outcome fields on each row from the stored signals and candles:
//   - OutcomePct: the direction-adjusted return to the close of the 6th stored bar after the signal;
//   - AdverseOutcomePct: the return to the price of the next opposite supertrend flip, whatever the row's kind,
//     or, without one, to the newest stored close with AdverseOpen set.
//
// Returns are percent, rounded to 3 decimals. A null or zero price gives null outcomes, and so does an adverse
// flip with a null price.
func WithOutcomes(ctx context.Context, d *sql.DB, rows []Signal) error {
	for i := range rows {
		s := &rows[i]
		if s.Price == nil || *s.Price == 0 {
			continue
		}
		dir := 1.0
		if s.Signal != "buy" {
			dir = -1
		}
		ret := func(p float64) *float64 {
			v := math.Round(dir*(p-*s.Price) / *s.Price * 100 * 1000) / 1000
			if v == 0 {
				v = 0 // JSON writes a negative zero as -0, the engine writes 0
			}
			return &v
		}
		var c float64
		err := d.QueryRowContext(ctx, `SELECT close FROM candles WHERE instrument = $1 AND granularity = $2 AND time > $3
			ORDER BY time LIMIT 1 OFFSET 5`, s.Instrument, s.Granularity, db.TS(s.Time)).Scan(&c)
		if err == nil {
			s.OutcomePct = ret(c)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var adv *float64
		err = d.QueryRowContext(ctx, `SELECT price FROM signals WHERE instrument = $1 AND granularity = $2 AND time > $3
			AND signal != $4 AND kind = 'supertrend-flip' ORDER BY time LIMIT 1`, s.Instrument, s.Granularity, db.TS(s.Time), s.Signal).Scan(&adv)
		if err == nil {
			if adv != nil {
				s.AdverseOutcomePct = ret(*adv)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = d.QueryRowContext(ctx, `SELECT close FROM candles WHERE instrument = $1 AND granularity = $2
			ORDER BY time DESC LIMIT 1`, s.Instrument, s.Granularity).Scan(&c)
		if err == nil {
			s.AdverseOutcomePct, s.AdverseOpen = ret(c), true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}
