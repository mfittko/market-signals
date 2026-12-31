package marketdata

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// nodeData is testdata/node.json, frozen data that was recorded from the Node engine.
type nodeData struct {
	Payload json.RawMessage `json:"payload"`
	Rows    []struct {
		Time                           string
		Open, High, Low, Close, Volume float64
		Complete                       bool
	} `json:"rows"`
}

func readNode(t *testing.T) (nodeData, []Candle) {
	t.Helper()
	b, err := os.ReadFile("testdata/node.json")
	if err != nil {
		t.Fatal(err)
	}
	var d nodeData
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	want := make([]Candle, len(d.Rows))
	for i, r := range d.Rows {
		tm, err := time.Parse(time.RFC3339Nano, r.Time)
		if err != nil {
			t.Fatal(err)
		}
		want[i] = Candle{Time: tm, Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume, Complete: r.Complete}
	}
	return d, want
}

func sameCandles(t *testing.T, what string, got, want []Candle) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d rows, want %d:\n%+v\n%+v", what, len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if !g.Time.Equal(w.Time) || g.Open != w.Open || g.High != w.High || g.Low != w.Low || g.Close != w.Close ||
			g.Volume != w.Volume || g.Complete != w.Complete {
			t.Errorf("%s row %d: got %+v, want %+v", what, i, g, w)
		}
	}
}

func complete(cs []Candle) []Candle {
	var out []Candle
	for _, c := range cs {
		if c.Complete {
			out = append(out, c)
		}
	}
	return out
}

func TestParseMatchesNode(t *testing.T) {
	d, want := readNode(t)
	got, err := ParseCandles(d.Payload)
	if err != nil {
		t.Fatal(err)
	}
	sameCandles(t, "complete rows", complete(got), want)
	// eight provider rows: the time-less and non-finite rows are dropped, the forming row is kept
	if len(got) != 6 || got[5].Complete || !got[5].Time.Equal(time.Date(2026, 9, 30, 10, 25, 0, 0, time.UTC)) {
		t.Errorf("want 6 rows ending with the forming 10:25 bar, got %+v", got)
	}
}

func TestParseFollowsNodeNumberRules(t *testing.T) {
	got, err := ParseCandles([]byte(`{"candles":[
		{"time":"2026-09-30T10:00:00Z","mid":{"o":88.5,"h":" 89 ","l":null,"c":""},"complete":true},
		{"time":"","mid":{"o":"1","h":"1","l":"1","c":"1"},"complete":true},
		{"time":"2026-09-30T10:05:00Z","mid":{"o":"1","h":"1","l":"1"},"complete":true},
		{"time":"2026-09-30T10:10:00Z","complete":true},
		{"time":"2026-09-30T10:15:00Z","mid":{"o":"1","h":"Infinity","l":"1","c":"1"},"complete":true},
		{"time":"2026-09-30T10:20:00Z","mid":{"o":true,"h":"1","l":"1","c":"1"},"complete":true}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	// a number, a padded string, null and "" read as 88.5, 89, 0 and 0; an empty time, a missing price,
	// an infinite price and a boolean price drop the row
	sameCandles(t, "parsed", got, []Candle{{Time: time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC), Open: 88.5, High: 89, Complete: true}})

	if got, err := ParseCandles([]byte(`{"instrument":"WTICO_USD"}`)); err != nil || len(got) != 0 {
		t.Errorf("no candles: got %v, %v, want no rows", got, err)
	}
	for name, body := range map[string]string{
		"invalid json":      `{"candles":[`,
		"unreadable time":   `{"candles":[{"time":"30.09.2026","mid":{"o":"1","h":"1","l":"1","c":"1"},"complete":true}]}`,
		"non-string time":   `{"candles":[{"time":5,"mid":{"o":"1","h":"1","l":"1","c":"1"},"complete":true}]}`,
		"non-boolean state": `{"candles":[{"time":"2026-09-30T10:00:00Z","mid":{"o":"1","h":"1","l":"1","c":"1"},"complete":"yes"}]}`,
		"candles object":    `{"candles":{}}`,
		"non-object row":    `{"candles":[5]}`,
	} {
		if _, err := ParseCandles([]byte(body)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

const (
	testInstrument  = "TEST/MARKETDATA"
	testGranularity = "M5"
)

func stored(t *testing.T, pool *sql.DB) []Candle {
	t.Helper()
	rows, err := pool.QueryContext(context.Background(), `SELECT time, open, high, low, close, volume FROM candles
		WHERE instrument = $1 AND granularity = $2 ORDER BY time`, testInstrument, testGranularity)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Candle
	for rows.Next() {
		c := Candle{Complete: true}
		if err := rows.Scan(&c.Time, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func upsert(t *testing.T, pool *sql.DB, cs []Candle) int {
	t.Helper()
	n, err := Upsert(context.Background(), pool, testInstrument, testGranularity, cs)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUpsertStoresNodeRows(t *testing.T) {
	pool := testutil.DB(t)
	d, want := readNode(t)
	parsed, err := ParseCandles(d.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if n := upsert(t, pool, parsed); n != 4 {
		t.Errorf("wrote %d rows, want 4", n)
	}
	// Node upserts row by row, so the repeated 10:20 bar ends with its later row; the forming bar is never stored
	sameCandles(t, "stored", stored(t, pool), append(want[:3:3], want[4]))
}

func TestUpsertIsIdempotentAndLastWins(t *testing.T) {
	pool := testutil.DB(t)
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	bars := []Candle{
		{Time: at(0), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10, Complete: true},
		{Time: at(5), Open: 1.5, High: 2, Low: 1, Close: 1.8, Volume: 11, Complete: true},
	}
	upsert(t, pool, bars)
	if n := upsert(t, pool, bars); n != 2 {
		t.Errorf("second store wrote %d rows, want 2", n)
	}
	sameCandles(t, "stored twice", stored(t, pool), bars)

	changed := bars[1]
	changed.Close = 1.9
	upsert(t, pool, []Candle{changed})
	sameCandles(t, "changed close", stored(t, pool), []Candle{bars[0], changed})

	last := changed
	last.Close, last.Volume = 1.7, 12
	if n := upsert(t, pool, []Candle{changed, bars[0], last}); n != 2 {
		t.Errorf("batch with a repeated time wrote %d rows, want 2", n)
	}
	sameCandles(t, "repeated time", stored(t, pool), []Candle{bars[0], last})

	// a batch with no complete bar writes nothing and returns no error
	forming := Candle{Time: at(10), Open: 1, High: 1, Low: 1, Close: 1, Complete: false}
	for name, batch := range map[string][]Candle{"forming only": {forming}, "empty": nil} {
		if n := upsert(t, pool, batch); n != 0 {
			t.Errorf("%s batch wrote %d rows, want 0", name, n)
		}
		sameCandles(t, name+" batch", stored(t, pool), []Candle{bars[0], last})
	}
}

func TestUpsertFailedBatchWritesNothing(t *testing.T) {
	pool := testutil.DB(t)
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	kept := Candle{Time: at(0), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10, Complete: true}
	upsert(t, pool, []Candle{kept})

	changed := kept
	changed.Close = 1.9
	// Go float fields cannot hold NULL, so the last row carries a time the store refuses (a negative year); the
	// refusal fails the one write transaction, so no row of the batch is written
	bad := Candle{Time: time.Date(-5000, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}
	if _, err := Upsert(context.Background(), pool, testInstrument, testGranularity,
		[]Candle{changed, {Time: at(5), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}, bad}); err == nil {
		t.Fatal("want the refused time to fail the batch")
	}
	sameCandles(t, "after the failed batch", stored(t, pool), []Candle{kept})
}

func TestABarOfANewSourceNeedsItsInstrument(t *testing.T) {
	pool, bar := testutil.DB(t), []Candle{{Time: time.Date(2026, 9, 30, 15, 0, 0, 0, time.UTC), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}}
	wrote := func(symbol string, want int) {
		t.Helper()
		if n, err := Upsert(t.Context(), pool, symbol, "M5", bar); err != nil || n != want {
			t.Errorf("%s: %d rows, %v, want %d", symbol, n, err, want)
		}
	}
	wrote("ALP/SPY", 0)
	wrote(testInstrument, 1) // oanda stores without a row, as before
	if _, err := pool.Exec(`INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES ('ALP/SPY', 'S&P 500 fund', 'funds', 'alpaca', 'SPY', 'etf')`); err != nil {
		t.Fatal(err)
	}
	wrote("ALP/SPY", 1)
}

func TestUpsertStoresNonFiniteVolumeAsNull(t *testing.T) {
	pool := testutil.DB(t)
	upsert(t, pool, []Candle{{Time: time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC), Open: 1, High: 1, Low: 1, Close: 1,
		Volume: math.NaN(), Complete: true}})
	var nulls int
	if err := pool.QueryRowContext(context.Background(), `SELECT count(*) FROM candles WHERE instrument = $1 AND volume IS NULL`,
		testInstrument).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if nulls != 1 {
		t.Errorf("want the NaN volume stored as NULL, got %d NULL rows", nulls)
	}
}

func TestThroughReturnsTheNewestBarsAtOrBeforeAsOf(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	var cs []Candle
	for m := 0; m < 25; m += 5 {
		cs = append(cs, Candle{Time: at(m), Close: float64(m), Complete: true})
	}
	upsert(t, pool, cs)
	for _, c := range []struct {
		asOf  time.Time
		n     int
		first time.Time
		last  time.Time
	}{
		{at(15), 3, at(5), at(15)}, // the bar at asOf is included, later bars are not
		{at(12), 3, at(0), at(10)}, // asOf between bars ends at the bar before it
		{at(5), 3, at(0), at(5)},   // fewer than n bars up to asOf
	} {
		got, err := Through(ctx, pool, testInstrument, testGranularity, c.asOf, c.n)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 || !got[0].Time.Equal(c.first) || !got[len(got)-1].Time.Equal(c.last) || !got[0].Complete {
			t.Errorf("through %s: %+v, want %s to %s oldest first", c.asOf.Format(time.Kitchen), got, c.first, c.last)
		}
	}
	if got, err := Through(ctx, pool, testInstrument, testGranularity, at(0).Add(-time.Second), 3); err != nil || len(got) != 0 {
		t.Errorf("before the first bar: %+v %v, want none", got, err)
	}
}

func TestNewestReturnsTheSpreadOfEachBar(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	bars := []Candle{
		{Time: at(0), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10, Complete: true, Spread: 0.25},
		{Time: at(5), Open: 1.5, High: 2, Low: 1, Close: 1.8, Volume: 11, Complete: true},
		{Time: at(10), Open: 1.8, High: 2, Low: 1, Close: 1.9, Volume: 12, Complete: true, Spread: 0.5},
	}
	upsert(t, pool, bars)
	check := func(what string, got []Candle, err error, want []Candle) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		sameCandles(t, what, got, want)
		for i := range want {
			if got[i].Spread != want[i].Spread {
				t.Errorf("%s row %d: spread %v, want %v", what, i, got[i].Spread, want[i].Spread)
			}
		}
	}
	got, err := Recent(ctx, pool, testInstrument, testGranularity, 2)
	check("recent", got, err, bars[1:])
	got, err = Through(ctx, pool, testInstrument, testGranularity, at(5), 3)
	check("through", got, err, bars[:2])
}

// queryRecorder keeps the last query that a candle read sends.
type queryRecorder struct {
	*sql.DB
	query string
	args  []any
}

func (r *queryRecorder) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.query, r.args = query, args
	return r.DB.QueryContext(ctx, query, args...)
}

func TestNewestUsesTheWholeKeyOfTheSpreads(t *testing.T) {
	ctx := context.Background()
	rec := &queryRecorder{DB: testutil.DB(t)}
	for name, read := range map[string]func() ([]Candle, error){
		"recent": func() ([]Candle, error) { return Recent(ctx, rec, testInstrument, testGranularity, 2) },
		"through": func() ([]Candle, error) {
			return Through(ctx, rec, testInstrument, testGranularity, time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC), 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := read(); err != nil {
				t.Fatal(err)
			}
			rows, err := rec.DB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+rec.query, rec.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan []string
			candles, spreads := false, false
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
				candles = candles || strings.Contains(detail, "SEARCH candles USING COVERING INDEX")
				spreads = spreads || strings.Contains(detail, "candle_spreads") && strings.Contains(detail, "time=?")
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !candles || !spreads {
				t.Errorf("want a search of candles in the covering index alone and the whole key of candle_spreads, got plan %q", plan)
			}
		})
	}
}
