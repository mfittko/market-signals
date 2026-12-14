package marketdata

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestNoTradeDecimalThreshold(t *testing.T) {
	for _, tc := range []struct{ ask, reason string }{
		{"100.064999999999999", ""},
		{"100.065", ""},
		{"100.065000000000001", "spread wide"},
	} {
		payload := fmt.Sprintf(`{"candles":[{"time":"2026-01-02T12:00:00Z","mid":{"o":100,"h":100.1,"l":100,"c":100.05},"bid":{"c":"100.035"},"ask":{"c":%q},"complete":true}]}`, tc.ask)
		cs, err := ParseCandles([]byte(payload))
		if err != nil || len(cs) != 1 {
			t.Fatal(cs, err)
		}
		at := cs[0].Time
		history := slices.Repeat(cs, 12)
		for i := range history {
			history[i].Time = at.Add(time.Duration(i-11) * 5 * time.Minute)
		}
		for n := 11; n <= 12; n++ {
			if got := NoTradeReason(nil, "WTICO/USD", "M5", at, history[len(history)-n:]); got != tc.reason {
				t.Errorf("ask %s, %d bars: got %q, want %q", tc.ask, n, got, tc.reason)
			}
		}
	}
}

func TestNoTradeCloseHours(t *testing.T) {
	for inst, hours := range map[string][]int{
		"WTICO/USD": {4, 5, 22, 23}, "XAU/USD": {4, 21, 22, 23}, "XAG/USD": {0, 21, 22, 23},
		"NATGAS/USD": {3, 4, 22, 23}, "SPX500/USD": {3, 4, 5, 6}, "EUR/USD": {4, 21, 22, 23}, "OTHER": {},
	} {
		for hour := range 24 {
			at := time.Date(2026, 1, 2, hour, -15, 0, 0, time.UTC).In(time.FixedZone("local", 3600))
			for _, high := range []float64{0, math.NaN(), math.Inf(1)} {
				cs := make([]Candle, 11)
				cs[10] = Candle{Time: at, High: high, Spread: 2, Complete: true}
				want := ""
				if slices.Contains(hours, hour) {
					want = "thin hour"
				}
				if got := NoTradeReason(nil, inst, "M15", at, cs); got != want {
					t.Fatalf("%s %d: %q, want %q", inst, hour, got, want)
				}
			}
		}
	}
}

func TestNoTradeQuoteIdentityAndReplacement(t *testing.T) {
	const inst = "WTICO/USD"
	ctx, d := t.Context(), testutil.DB(t)
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"instrument":"WTICO_USD","granularity":"M15","candles":[{"time":"2026-01-02T12:00:00Z","mid":{"o":100,"h":101,"l":99,"c":100},"bid":{"c":"99.7"},"ask":{"c":100.3},"complete":true}]}`)
	}))
	defer srv.Close()
	for _, pair := range [][2]string{{"XAG/USD", "M15"}, {inst, "M5"}, {inst, "M15"}} {
		cs, err := Fetch(ctx, srv.Client(), srv.URL, pair[0], pair[1], 1, time.Time{})
		if err != nil || len(cs) != 1 {
			t.Fatalf("fetch %v: %v %v", pair, cs, err)
		}
		if _, err := Upsert(ctx, d, pair[0], pair[1], cs); err != nil {
			t.Fatal(err)
		}
		got, err := Through(ctx, d, pair[0], pair[1], at, 1)
		want := 0.0
		if pair == [2]string{inst, "M15"} {
			want = .6
		}
		if err != nil || len(got) != 1 || got[0].Spread != want {
			t.Fatalf("stored %v: %v %v", pair, got, err)
		}
	}
	cs, err := Through(ctx, d, inst, "M15", at, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{`null`, `{}`, `{"c":null}`, `{"c":1,"c":null}`, `{"c":" "}`, `{"c":"NaN"}`, `"bad"`} {
		body := fmt.Sprintf(`{"candles":[{"time":"2026-01-02T12:00:00Z","complete":true,"mid":{"o":1,"h":1,"l":1,"c":1},"bid":%s,"ask":{"c":2}}]}`, side)
		rows, err := ParseCandles([]byte(body))
		if err != nil || len(rows) != 1 || rows[0].Spread != 0 {
			t.Fatalf("bad side %s: %v %v", side, rows, err)
		}
	}
	clear := cs[0]
	clear.Spread = 0
	if _, err := d.Exec("CREATE TRIGGER interrupt BEFORE INSERT ON candle_spreads BEGIN SELECT RAISE(ABORT,'interrupt'); END"); err != nil {
		t.Fatal(err)
	}
	next := cs[0]
	next.Time = at.Add(15 * time.Minute)
	if _, err := Upsert(ctx, d, inst, "M15", []Candle{clear, next}); err == nil {
		t.Fatal("expected interrupted batch")
	}
	before, err := Recent(ctx, d, inst, "M15", 2)
	if err != nil || len(before) != 1 || before[0].Spread != .6 {
		t.Fatalf("partial quote write: %v %v", before, err)
	}
	if _, err := d.Exec("DROP TRIGGER interrupt"); err != nil {
		t.Fatal(err)
	}
	if _, err := Upsert(ctx, d, inst, "M15", append(cs, clear)); err != nil {
		t.Fatal(err)
	}
	got, err := Recent(ctx, d, inst, "M15", 1)
	if err != nil || len(got) != 1 || got[0].Spread != 0 {
		t.Fatalf("stale quote: %v %v", got, err)
	}
}
