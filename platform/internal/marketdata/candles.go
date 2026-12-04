// Package marketdata turns provider candle payloads into stored bars.
package marketdata

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mfittko/market-signals/platform/internal/legacy"
)

// Candle is one provider bar. Complete is false for the bar that is still forming.
type Candle struct {
	Time                           time.Time
	Open, High, Low, Close, Volume float64
	Complete                       bool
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
	var p struct {
		Candles []row `json:"candles"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("candles payload: %w", err)
	}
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
		out = append(out, c)
	}
	return out, nil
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
// ends. A non-finite volume is stored as NULL, as the engine's SQLite store binds NaN. The batch is one
// statement, so a failure writes no row of it.
func Upsert(ctx context.Context, pool *pgxpool.Pool, instrument, granularity string, candles []Candle) (int, error) {
	// Postgres keeps microseconds, so two times inside one microsecond are the same row.
	key := func(c Candle) time.Time { return c.Time.UTC().Truncate(time.Microsecond) }
	last := map[time.Time]int{}
	for i, c := range candles {
		if c.Complete {
			last[key(c)] = i
		}
	}
	var ts []time.Time
	var o, h, l, cl []float64
	var v []*float64
	for i, c := range candles {
		if c.Complete && last[key(c)] == i {
			ts, o, h, l, cl = append(ts, c.Time), append(o, c.Open), append(h, c.High), append(l, c.Low), append(cl, c.Close)
			var vol *float64
			if finite(c.Volume) {
				vol = &c.Volume
			}
			v = append(v, vol)
		}
	}
	tag, err := pool.Exec(ctx, `INSERT INTO candles (instrument, granularity, time, open, high, low, close, volume)
		SELECT $1::text, $2::text, * FROM unnest($3::timestamptz[], $4::float8[], $5::float8[], $6::float8[], $7::float8[], $8::float8[])
		ON CONFLICT (instrument, granularity, time) DO UPDATE SET
		open = excluded.open, high = excluded.high, low = excluded.low, close = excluded.close, volume = excluded.volume`,
		instrument, granularity, ts, o, h, l, cl, v)
	if err != nil {
		return 0, fmt.Errorf("upsert candles: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Recent returns the newest n stored bars of a combo, oldest first, in UTC. Stored bars are complete, and a NULL
// volume reads as 0, as the engine's JSON null does.
func Recent(ctx context.Context, pool *pgxpool.Pool, instrument, granularity string, n int) ([]Candle, error) {
	rows, err := pool.Query(ctx, `SELECT time, open, high, low, close, COALESCE(volume, 0) FROM (SELECT * FROM candles
		WHERE instrument = $1 AND granularity = $2 ORDER BY time DESC LIMIT $3) newest ORDER BY time`, instrument, granularity, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Candle, error) {
		c := Candle{Complete: true}
		err := r.Scan(&c.Time, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume)
		c.Time = c.Time.UTC()
		return c, err
	})
}
