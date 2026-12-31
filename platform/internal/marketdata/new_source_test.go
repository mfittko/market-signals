package marketdata

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// fund is a test source of a fund with functions for its answers.
type fund struct {
	delay   time.Duration
	unknown bool          // the delay is not known
	every   time.Duration // QuoteEvery
	bars    func(ctx context.Context, count int, from time.Time) ([]Candle, error)
	quote   func(ctx context.Context) (Price, error)
}

func (f fund) Info() SourceInfo {
	return SourceInfo{ID: SourceAlpaca, Prefix: "ALP", QuoteEvery: f.every}
}
func (f fund) Delay(string) (time.Duration, bool) { return f.delay, !f.unknown }
func (f fund) Bars(ctx context.Context, _ Instrument, _ string, count int, from time.Time) ([]Candle, error) {
	return f.bars(ctx, count, from)
}
func (f fund) Quote(ctx context.Context, _ Instrument) (Price, error) { return f.quote(ctx) }

// fundFeeds holds only f, whose fund is ALP/SPY.
func fundFeeds(t *testing.T, f fund) *Feeds {
	d := testutil.RowDB(func(string, []driver.NamedValue) []driver.Value { return []driver.Value{SourceAlpaca, "SPY", "etf"} })
	t.Cleanup(func() { d.Close() })
	return NewFeeds(d, f)
}

func flat(at time.Time) Candle { return Candle{Time: at, Open: 500, High: 501, Low: 499, Close: 500} }

func TestABarOfANewSourceIsCompleteAfterItsEndAndTheDelay(t *testing.T) {
	open := utc(t, "2026-12-15 14:30:00")
	for _, f := range []fund{{}, {delay: 16 * time.Minute}, {delay: 16 * time.Minute, unknown: true}} {
		f.bars = func(context.Context, int, time.Time) ([]Candle, error) {
			return []Candle{flat(open), flat(open.Add(5 * time.Minute))}, nil
		}
		feeds := fundFeeds(t, f)
		end := open.Add(5*time.Minute + f.delay)
		for _, c := range []struct {
			now  time.Time
			want int
			due  time.Time
		}{{end.Add(-1), 0, end}, {end, 1, end.Add(5 * time.Minute)}, {end.Add(5*time.Minute - 1), 1, end.Add(5 * time.Minute)}, {end.Add(5 * time.Minute), 2, end.Add(10 * time.Minute)}} {
			bars, due, late, err := feeds.Window(t.Context(), c.now, "ALP/SPY", "M5", 10)
			// before the first bar, the newest one of the last session is missing
			if err != nil || len(bars) != c.want || !due.Equal(c.due) || late != (c.want == 0) || slices.ContainsFunc(bars, func(b Candle) bool { return !b.Complete }) {
				t.Errorf("delay %s, unknown %t, at %s: %v, due %s, late %t, %v", f.delay, f.unknown, c.now, bars, due, late, err)
			}
		}
	}
}

func TestOnlyUsableBarsOfTheSessionCount(t *testing.T) {
	open, now := utc(t, "2026-12-15 14:30:00"), utc(t, "2026-12-15 23:30:00")
	var asked time.Time
	var room int
	feeds := fundFeeds(t, fund{bars: func(_ context.Context, count int, from time.Time) (all []Candle, _ error) {
		asked, room = from, count
		// the session and more bars after the close than wanted
		for at := from; at.Before(now); at = at.Add(5 * time.Minute) {
			all = append(all, flat(at))
		}
		noPrice, offGrid := flat(open), flat(open.Add(7*time.Minute))
		noPrice.Low = 0
		return append([]Candle{noPrice, offGrid, flat(open.Add(-5 * time.Minute))}, all...), nil
	}})
	bars, err := feeds.Bars(t.Context(), now, "ALP/SPY", "M5", 12, time.Time{})
	if first := utc(t, "2026-12-15 20:00:00"); err != nil || !asked.Equal(first) || room < 42 || len(bars) != 12 ||
		!bars[0].Time.Equal(first) || !bars[11].Time.Equal(utc(t, "2026-12-15 20:55:00")) {
		t.Errorf("asked %d bars from %s, got %v, %v", room, asked, bars, err)
	}
	// from a given time on, all bars of the session come
	if bars, err := feeds.Bars(t.Context(), now, "ALP/SPY", "M5", 3, open); err != nil || len(bars) != 78 || !bars[0].Time.Equal(open) {
		t.Errorf("from the open: %d bars, %v", len(bars), err)
	}
	if _, err := feeds.Bars(t.Context(), now, "ALP/SPY", "H1", 3, open); err == nil || !strings.Contains(err.Error(), "choose M1, M5, M15 or M30") {
		t.Errorf("H1: %v", err)
	}
}

// A fault never holds a text of the provider, also not in the log of the keeper.
func TestAFaultOfANewSourceIsOnlyItsReason(t *testing.T) {
	const secret = "provider-text"
	retry := time.Unix(1, 0)
	open := func() time.Time { return utc(t, "2026-12-15 15:00:00") }
	for _, c := range []struct {
		err  error
		want SourceError
	}{
		{fmt.Errorf("%s: %w", secret, SourceError{"limit_reached", retry}), SourceError{"limit_reached", retry}},
		{SourceError{secret, retry}, SourceError{Reason: "bad_answer"}},
		{errors.New(secret), SourceError{Reason: "bad_answer"}},
	} {
		f := fund{bars: func(context.Context, int, time.Time) ([]Candle, error) { return nil, c.err },
			quote: func(context.Context) (Price, error) { return Price{}, c.err }}
		feeds := fundFeeds(t, f)
		if _, err := feeds.Bars(t.Context(), open(), "ALP/SPY", "M5", 1, time.Time{}); err != c.want {
			t.Errorf("bars after %v: %v", c.err, err)
		}
		if _, _, err := feeds.Quote(t.Context(), open, "ALP/SPY"); err != c.want {
			t.Errorf("quote after %v: %v", c.err, err)
		}
		clock := open()
		k, _, log := newKeeper(t, newStore(map[string]any{"watchers": "ALP/SPY|M5"}), &clock, empty)
		k.Feeds, k.NewSources = feeds, true
		if tick(t, k); strings.Contains(log.String(), secret) || !strings.Contains(log.String(), c.want.Reason) {
			t.Errorf("log %s", log)
		}
	}
	for name, p := range map[string]Price{"no time": {Mid: 500}, "no price": {Time: "2026-12-15T15:00:00Z"}} {
		feeds := fundFeeds(t, fund{quote: func(context.Context) (Price, error) { return p, nil }})
		if _, _, err := feeds.Quote(t.Context(), open, "ALP/SPY"); err != (SourceError{Reason: "bad_answer"}) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARequestToANewSourceEndsAfterTenSeconds(t *testing.T) {
	for _, c := range []struct {
		name          string
		limit, cancel time.Duration // of the caller; 0 is none
		took          time.Duration
		want          error
	}{
		{"no limit of the caller", 0, 0, 10 * time.Second, SourceError{Reason: "timeout"}},
		{"a shorter limit of the caller", 5 * time.Second, 0, 5 * time.Second, SourceError{Reason: "timeout"}},
		{"a cancelled caller", 0, time.Second, time.Second, context.Canceled},
	} {
		synctest.Test(t, func(t *testing.T) {
			feeds := fundFeeds(t, fund{bars: func(ctx context.Context, _ int, _ time.Time) ([]Candle, error) {
				<-ctx.Done()
				return nil, io.ErrUnexpectedEOF
			}})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.limit > 0 {
				ctx, cancel = context.WithTimeout(ctx, c.limit)
				defer cancel()
			}
			if c.cancel > 0 {
				time.AfterFunc(c.cancel, cancel)
			}
			start := time.Now()
			if _, err := feeds.Bars(ctx, start, "ALP/SPY", "M5", 1, time.Time{}); err != c.want || time.Since(start) != c.took {
				t.Errorf("%s: %v after %s", c.name, err, time.Since(start))
			}
		})
	}
}

func TestAForgottenPriceNeverComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mid, wait, calls := 500.0, time.Duration(0), 0
		src := &PriceSource{Feeds: fundFeeds(t, fund{every: 10 * time.Second, quote: func(context.Context) (Price, error) {
			calls++
			p := Price{Mid: mid, Time: time.Now().Format(time.RFC3339)}
			time.Sleep(wait)
			return p, nil
		}})}
		want := func(price float64, asked int, prev ...float64) {
			t.Helper()
			p, err := src.Price(t.Context(), "ALP/SPY")
			if err != nil || p.Mid != price || calls != asked || (p.PrevMid != nil) != (len(prev) == 1) || p.PrevMid != nil && *p.PrevMid != prev[0] {
				t.Errorf("%+v with the last change %v, %v after %d requests, want %v %v after %d", p, p.PrevMid, err, calls, price, prev, asked)
			}
		}
		time.Sleep(time.Until(time.Date(2000, 1, 3, 15, 0, 0, 0, time.UTC))) // a session
		want(500, 1)
		mid = 510
		time.Sleep(10 * time.Second)
		want(510, 2, 500)
		src.Forget("ALP/SPY")
		mid = 20
		want(20, 3)

		// a price of the old market that still loads
		time.Sleep(10 * time.Second)
		mid, wait = 21, 3*time.Second
		go src.Price(t.Context(), "ALP/SPY")
		synctest.Wait()
		src.Forget("ALP/SPY")
		mid, wait = 70, 0
		want(70, 5)
		time.Sleep(3 * time.Second)
		want(70, 5)
		mid = 71
		time.Sleep(7 * time.Second)
		want(71, 6, 70)
	})
}

func TestAPriceOfANewSourceIsAskedOncePerQuoteEvery(t *testing.T) {
	calls, fails := 0, false
	clock := utc(t, "2026-12-15 20:59:30")
	src := &PriceSource{Now: func() time.Time { return clock }, Feeds: fundFeeds(t, fund{every: 15 * time.Second, quote: func(context.Context) (Price, error) {
		if calls++; fails {
			return Price{}, io.ErrUnexpectedEOF
		}
		return Price{Mid: 500, Time: clock.Format(time.RFC3339)}, nil
	}})}
	for _, c := range []struct {
		at    string
		fails bool
		calls int
		want  error
	}{
		{"20:59:00", true, 1, SourceError{Reason: "bad_answer"}},
		{"20:59:14", false, 1, SourceError{Reason: "bad_answer"}}, // a failed price is kept as well
		{"20:59:15", false, 2, nil},
		{"20:59:29", false, 2, nil},
		{"20:59:55", false, 3, nil},
		{"20:59:59", false, 3, nil},
		{"21:00:00", false, 3, ErrClosed}, // the price of 20:59:55 ends with the session
		{"21:00:30", false, 3, ErrClosed},
	} {
		clock, fails = utc(t, "2026-12-15 "+c.at), c.fails
		p, err := src.Price(t.Context(), "ALP/SPY")
		if err != c.want || calls != c.calls || err == nil && (p.Mid != 500 || p.Instrument != "ALP/SPY" || !p.OK || p.Spread != nil) {
			t.Errorf("%s: %+v, %v after %d requests, want %v after %d", c.at, p, err, calls, c.want, c.calls)
		}
	}
}
