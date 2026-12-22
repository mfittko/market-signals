package research

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/backtest"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// openLines renders the open trades of the last tick, one text per trade, or "failed" for a journal error.
func openLines(t *testing.T, o *OpenTrades) []string {
	t.Helper()
	trades, failed := o.Load()
	if failed {
		if len(trades) != 0 {
			t.Fatalf("a failed journal still lists %+v", trades)
		}
		return []string{"failed"}
	}
	var out []string
	for _, x := range trades {
		s := x.Instrument + " " + x.EntryTime.UTC().Format(time.RFC3339)
		if (x.EntryPrice == nil) != (x.Price == nil) {
			t.Fatalf("%s has only one price: %+v", s, x)
		}
		if x.Price != nil {
			s += fmt.Sprintf(" %v %v", *x.EntryPrice, *x.Price)
		}
		out = append(out, s)
	}
	return out
}

func wantOpen(t *testing.T, o *OpenTrades, want ...string) {
	t.Helper()
	if got := openLines(t, o); !slices.Equal(got, want) {
		t.Fatalf("open trades %q, want %q", got, want)
	}
}

func newOpenSwing(t *testing.T) *swing {
	t.Helper()
	s := newSwing(t, testutil.DB(t))
	s.Open = &OpenTrades{}
	return s
}

// forming is a bar at the open time that has not completed.
func forming(open time.Time, o, c float64) DailyCandle {
	return DailyCandle{backtest.Candle{Time: open, Open: o, High: max(o, c), Low: min(o, c), Close: c}, false}
}

func TestOpenTradesFollowATradeFromItsEntryToItsClose(t *testing.T) {
	s := newOpenSwing(t)
	wantOpen(t, s.Open) // no tick has finished
	s.mustTick(t, 205, time.Minute)
	if j := read(t, s.Journal); len(j.Attempts) != 1 {
		t.Fatalf("attempts %+v, want the setup", j.Attempts)
	}
	wantOpen(t, s.Open) // the setup has no entry bar yet

	// the forming bar is the entry bar and holds the newest price
	s.feed.bars["SPX500/USD"] = append(slices.Clone(s.bars[:206]), forming(s.bars[206].Time, 298, 299.5))
	if err := s.Tick(t.Context(), func() time.Time { return s.bars[206].Time.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z 298 299.5")

	s.mustTick(t, 206, time.Minute)
	wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z 298 298")
	s.mustTick(t, 207, time.Minute)
	wantOpen(t, s.Open)
}

// The first tick after a start journals the setup and already sees its entry bar, and another index has closed its trade.
func TestOpenTradesListATradeJournaledInTheSameTickBesideAClosedOne(t *testing.T) {
	s := newOpenSwing(t)
	s.Spec.Symbols = []string{"DE30/EUR", "SPX500/USD"}
	s.feed.bars["DE30/EUR"] = s.bars
	s.mustTick(t, 206, 25*time.Hour)
	if j := read(t, s.Journal); len(j.Outcomes) != 1 || j.Outcomes[0].Attempt != "PB1/DE30/EUR/2025-10-20" {
		t.Fatalf("outcomes %+v, want the DE30/EUR close", j.Outcomes)
	}
	wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z 298 298")
}

func TestOpenTradesKeepATradeWithoutPricesWhileItsIndexIsUnread(t *testing.T) {
	for name, unread := range map[string]func(*fakeFeed){
		"feed error":   func(f *fakeFeed) { f.errs = map[string]error{"SPX500/USD": errors.New("HTTP 503")} },
		"short window": func(f *fakeFeed) { f.bars["SPX500/USD"] = f.bars["SPX500/USD"][199:] },
	} {
		t.Run(name, func(t *testing.T) {
			s := newOpenSwing(t)
			s.mustTick(t, 206, time.Minute)
			unread(s.feed)
			now := s.bars[206].Time.Add(26 * time.Hour)
			if err := s.Tick(t.Context(), func() time.Time { return now }); err == nil {
				t.Fatal("want the error of the unread index")
			}
			wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z")
			s.feed.errs = nil
			s.mustTick(t, 206, 2*time.Hour)
			wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z 298 298")
		})
	}
}

// A setup of Friday 2025-10-31 enters on Sunday at 17:00 New York, after the clock change of that day.
func TestOpenTradesLeaveOutAFridaySetupUntilTheSundayOpen(t *testing.T) {
	s := newOpenSwing(t)
	bars := days(flat(append(rising(212), 310, 309, 308)...))
	_, decision := session(bars[214].Time)
	s.bars = bars
	s.mustTick(t, 214, time.Minute)

	stub := forming(decision, 308, 307)
	s.feed.bars["SPX500/USD"] = append(slices.Clone(bars), stub)
	if err := s.Tick(t.Context(), func() time.Time { return decision.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	wantOpen(t, s.Open) // a weekend stub is no entry bar

	s.feed.errs = map[string]error{"SPX500/USD": errors.New("HTTP 503")}
	open := time.Date(2025, 11, 2, 22, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		now  time.Time
		want []string
	}{{open.Add(-time.Second), nil}, {open, []string{"SPX500/USD 2025-11-02T22:00:00Z"}}} {
		if err := s.Tick(t.Context(), func() time.Time { return c.now }); err == nil {
			t.Fatal("want the feed error")
		}
		wantOpen(t, s.Open, c.want...)
	}

	s.feed.errs = nil
	s.feed.bars["SPX500/USD"] = append(slices.Clone(bars), stub, forming(open, 306, 307.5))
	if err := s.Tick(t.Context(), func() time.Time { return open.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	wantOpen(t, s.Open, "SPX500/USD 2025-11-02T22:00:00Z 306 307.5")
}

// The first bar of a window that starts after the setup is not the entry bar.
func TestOpenTradesGiveNoPricesToATradeOlderThanTheWindow(t *testing.T) {
	s := newOpenSwing(t)
	s.mustTick(t, 206, time.Minute)
	raw := days(flat(rising(420)...))[206:]
	_, closed := session(raw[len(raw)-1].Time)
	s.feed.bars["SPX500/USD"] = raw
	if err := s.Tick(t.Context(), func() time.Time { return closed }); err != nil {
		t.Fatal(err)
	}
	wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z")
}

func TestOpenTradesReportAJournalThatFails(t *testing.T) {
	const torn = `{"kind":"attempt","id":"PB1/SPX500/USD/2025-10-20"`
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		last  int // 204 has no setup to append, 206 has one
		spoil func(t *testing.T, s *swing)
	}{
		"unreadable": {204, func(t *testing.T, s *swing) { s.Journal = t.TempDir() }},
		"damaged":    {204, func(t *testing.T, s *swing) { write(t, s.Journal, torn+"\n") }},
		"no line end": {206, func(t *testing.T, s *swing) {
			s.mustTick(t, 206, time.Minute)
			b, err := os.ReadFile(s.Journal)
			if err != nil {
				t.Fatal(err)
			}
			write(t, s.Journal, string(b[:len(b)-1]))
		}},
		"no folder":     {204, func(t *testing.T, s *swing) { s.Journal = filepath.Join(t.TempDir(), "gone", "j.jsonl") }},
		"failed append": {206, func(t *testing.T, s *swing) { s.Journal = filepath.Join(t.TempDir(), "gone", "j.jsonl") }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newOpenSwing(t)
			s.mustTick(t, 206, time.Minute)
			good := s.Journal
			s.Journal = filepath.Join(t.TempDir(), "j.jsonl")
			c.spoil(t, s)
			if err := s.tick(c.last, time.Minute); err == nil {
				t.Fatal("want the journal error")
			}
			wantOpen(t, s.Open, "failed")
			s.Journal = good
			s.mustTick(t, 206, 2*time.Minute)
			wantOpen(t, s.Open, "SPX500/USD 2025-10-20T21:00:00Z 298 298")
		})
	}
}

func TestOpenTradesTakeAMissingFileInAnExistingFolderAsEmpty(t *testing.T) {
	s := newOpenSwing(t)
	s.mustTick(t, 204, time.Minute)
	if _, err := os.Stat(s.Journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want no journal file", err)
	}
	wantOpen(t, s.Open)
}

// A recorder without a holder, as in the other tests, still ticks.
func TestOpenTradesHolderIsOptional(t *testing.T) {
	s := newSwing(t, testutil.DB(t))
	if err := s.Tick(context.Background(), time.Now); err == nil {
		t.Fatal("want the error of the empty window")
	}
	wantOpen(t, s.Open)
}
