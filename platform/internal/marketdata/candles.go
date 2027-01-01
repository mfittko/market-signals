// Package marketdata turns provider candle payloads into stored bars.
package marketdata

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
)

// Candle is one provider bar. Complete is false for the bar that is still forming.
type Candle struct {
	Time                           time.Time
	Open, High, Low, Close, Volume float64
	Complete                       bool
	Spread                         float64 `json:"-"` // positive closing ask minus bid, zero when unavailable
}

type row struct {
	Time string `json:"time"`
	Mid  struct {
		O json.RawMessage `json:"o"`
		H json.RawMessage `json:"h"`
		L json.RawMessage `json:"l"`
		C json.RawMessage `json:"c"`
	} `json:"mid"`
	Volume   json.RawMessage `json:"volume"`
	Bid      json.RawMessage `json:"bid"`
	Ask      json.RawMessage `json:"ask"`
	Complete bool            `json:"complete"`
}

// ParseCandles reads an FXEmpire OANDA candles payload the way the Node engine does: prices come from mid,
// a row without a time or with a non-finite price is dropped, and a missing, null or empty volume is 0.
// A body that does not decode into the expected shape (candles not an array, a row that is not an object,
// mid that is not an object, a time or complete flag of the wrong type) or a time the engine never writes
// fails the whole payload, where the engine would coerce or skip the value. A JSON null in those positions is
// treated as absent, as in the engine: null candles give no rows, a null row, time or mid drops the row, and a
// null complete flag reads as false.
func ParseCandles(body []byte) ([]Candle, error) {
	return parseCandles(body, "", "")
}

func parseCandles(body []byte, instrument, granularity string) ([]Candle, error) {
	var p struct {
		Instrument, Granularity any
		Candles                 []row `json:"candles"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("candles payload: %w", err)
	}
	matches := instrument == "" || ((p.Instrument == nil || p.Instrument == instrument ||
		p.Instrument == strings.ReplaceAll(instrument, "/", "_")) && (p.Granularity == nil || p.Granularity == granularity))
	var out []Candle
	for _, r := range p.Candles {
		c := Candle{Open: num(r.Mid.O), High: num(r.Mid.H), Low: num(r.Mid.L), Close: num(r.Mid.C), Complete: r.Complete}
		if r.Time == "" || !finite(c.Open, c.High, c.Low, c.Close) {
			continue
		}
		if len(r.Volume) > 0 {
			c.Volume = num(r.Volume)
		}
		t, err := legacy.ParseTime(r.Time)
		if err != nil {
			return nil, fmt.Errorf("candles payload: %w", err)
		}
		c.Time = t
		if matches && c.Complete && len(r.Bid) > 0 && len(r.Ask) > 0 {
			bid, ask := closingPrice(r.Bid), closingPrice(r.Ask)
			if bid != nil && ask != nil && ask.Cmp(bid) > 0 {
				c.Spread, _ = ask.Sub(ask, bid).Float64()
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// Subtract provider decimals before rounding to float64 so cancellation cannot widen an equal spread.
func closingPrice(raw json.RawMessage) *big.Rat {
	var side struct{ C *json.Number }
	if json.Unmarshal(raw, &side) != nil || side.C == nil || len(*side.C) > 64 {
		return nil
	}
	n, err := side.C.Float64()
	if err != nil || !finite(n) || n <= 0 {
		return nil
	}
	price, _ := new(big.Rat).SetString(side.C.String())
	return price
}

// num follows JavaScript Number() for the JSON values a provider sends: a missing value is NaN, null and a
// blank string are 0, and a string is read as a padded decimal. Other forms follow Go syntax (no hex without
// an exponent, underscores accepted, a boolean or array is NaN); the provider sends none of them.
func num(raw json.RawMessage) float64 {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return math.NaN()
	}
	switch v := v.(type) {
	case nil:
		return 0
	case float64:
		return v
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return math.NaN()
}

func finite(fs ...float64) bool {
	for _, f := range fs {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

// Upsert writes the complete bars to candles and returns the number of rows written. A stored bar with the
// same time is replaced. A time repeated in the batch keeps its last row, as the Node engine's per-row upsert
// ends. A non-finite volume is stored as NULL, as the engine's SQLite store binds NaN. The batch is one write
// transaction, so a failure writes no row of it. A bar of a new source is stored only while its instrument exists.
func Upsert(ctx context.Context, d *sql.DB, instrument, granularity string, candles []Candle) (int, error) {
	// The store keeps microseconds, so two times inside one microsecond are the same row.
	key := func(c Candle) time.Time { return c.Time.UTC().Truncate(time.Microsecond) }
	last := map[time.Time]int{}
	for i, c := range candles {
		if c.Complete {
			last[key(c)] = i
		}
	}
	if len(last) == 0 {
		return 0, nil
	}
	n := 0
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		if IsNewSource(instrument) { // a sweep that still runs brings nothing of a removed instrument back
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM instruments WHERE symbol = $1)`, instrument).Scan(&exists); err != nil || !exists {
				return err
			}
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO candles (instrument, granularity, time, open, high, low, close, volume)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (instrument, granularity, time) DO UPDATE SET
			open = excluded.open, high = excluded.high, low = excluded.low, close = excluded.close, volume = excluded.volume`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i, c := range candles {
			if !c.Complete || last[key(c)] != i {
				continue
			}
			var vol *float64
			if finite(c.Volume) {
				vol = &c.Volume
			}
			res, err := stmt.ExecContext(ctx, instrument, granularity, db.TS(c.Time), c.Open, c.High, c.Low, c.Close, vol)
			if err != nil {
				return err
			}
			k, err := res.RowsAffected()
			if err != nil {
				return err
			}
			n += int(k)
			if c.Spread > 0 && finite(c.Spread) {
				if _, err := tx.ExecContext(ctx, `INSERT INTO candle_spreads VALUES (?, ?, ?, ?)`,
					instrument, granularity, db.TS(c.Time), c.Spread); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("upsert candles: %w", err)
	}
	return n, nil
}

type candleReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Recent returns the newest n stored bars of a combo, oldest first, in UTC. Stored bars are complete, and a NULL
// volume reads as 0, as the engine's JSON null does.
func Recent(ctx context.Context, d candleReader, instrument, granularity string, n int) ([]Candle, error) {
	return newest(ctx, d, instrument, granularity, nil, n)
}

// Through returns the newest n stored bars of a combo that opened at or before asOf, oldest first, as Recent does.
func Through(ctx context.Context, d candleReader, instrument, granularity string, asOf time.Time, n int) ([]Candle, error) {
	return newest(ctx, d, instrument, granularity, &asOf, n)
}

// newest is the one query behind Recent and Through; a nil asOf leaves the time unbounded. Stored times are
// fixed-width text, so the text bound is a time bound.
func newest(ctx context.Context, d candleReader, instrument, granularity string, asOf *time.Time, n int) ([]Candle, error) {
	// The two time columns have different affinities; without the cast SQLite reads every spread of the pair for each bar.
	q, args := `SELECT candles.time, open, high, low, close, COALESCE(volume, 0), COALESCE(spread, 0)
		FROM candles LEFT JOIN candle_spreads ON candle_spreads.instrument = candles.instrument
			AND candle_spreads.granularity = candles.granularity AND candle_spreads.time = CAST(candles.time AS TEXT)
		WHERE candles.instrument = $1 AND candles.granularity = $2`, []any{instrument, granularity}
	if asOf != nil {
		q, args = q+` AND candles.time <= $3`, append(args, db.TS(*asOf))
	}
	rows, err := d.QueryContext(ctx, q+fmt.Sprintf(` ORDER BY candles.time DESC LIMIT $%d`, len(args)+1), append(args, n)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Candle
	for rows.Next() {
		c := Candle{Complete: true}
		if err := rows.Scan(&c.Time, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume, &c.Spread); err != nil {
			return nil, err
		}
		c.Time = c.Time.UTC()
		out = append(out, c)
	}
	slices.Reverse(out)
	return out, rows.Err()
}
