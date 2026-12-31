package marketdata

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const switchedOff, goldHidden = "oandaOff", "oandaHidden"

// choiceStore is a store with one setting and at most one row of a use. It counts the reads of the uses.
type choiceStore struct {
	key, value string
	use        []driver.Value // instrument, kind and detail
	uses       int
}

func (c *choiceStore) open(t *testing.T) *sql.DB {
	d := testutil.RowDB(func(q string, _ []driver.NamedValue) []driver.Value {
		switch {
		case strings.Contains(q, "FROM settings") && c.key != "":
			return []driver.Value{c.key, c.value, nil}
		case strings.Contains(q, "FROM ledger_positions"):
			c.uses++
			return c.use
		}
		return nil
	})
	t.Cleanup(func() { d.Close() })
	return d
}

func TestOnlyAPositionOrABotKeepsThePricesOfASwitchedOffInstrument(t *testing.T) {
	const on, gold = `true`, `["XAU/USD"]`
	paper, agentPosition, rule, agent := int64(0), int64(1), int64(5), int64(6)
	for _, c := range []struct {
		name, key, value string
		use              any // the kind of the use of gold, nil for none
		want             error
		uses             int
	}{
		{"nothing stored", "", "", nil, nil, 0},
		{"switched on again", switchedOff, `false`, nil, nil, 0},
		{"another instrument is hidden", goldHidden, `["BCO/USD"]`, nil, nil, 0},
		{"a switch of the wrong type", switchedOff, `"true"`, nil, nil, 0},
		{"a list of the wrong type", goldHidden, `"XAU/USD"`, nil, nil, 0},
		{"no JSON", goldHidden, `[`, nil, nil, 0},
		{"off", switchedOff, on, nil, OandaOff, 1},
		{"off with a paper position", switchedOff, on, paper, nil, 1},
		{"off with an agent position", switchedOff, on, agentPosition, nil, 1},
		{"off with an alert rule", switchedOff, on, rule, OandaOff, 1},
		{"off with an agent", switchedOff, on, agent, OandaOff, 1},
		{"hidden", goldHidden, gold, nil, InstrumentHidden, 1},
		{"hidden with a paper position", goldHidden, gold, paper, nil, 1},
		{"hidden with an agent position", goldHidden, gold, agentPosition, nil, 1},
		{"hidden with an alert rule", goldHidden, gold, rule, nil, 1},
	} {
		store := &choiceStore{key: c.key, value: c.value}
		if c.use != nil {
			store.use = []driver.Value{"XAU/USD", c.use, "M5"}
		}
		var asked []string
		f := NewFeeds(store.open(t), orderSource{SourceOanda, &asked})
		_, err := f.Bars(t.Context(), now, "XAU/USD", "M5", 5, time.Time{})
		if err != c.want || len(asked) != map[bool]int{true: 1}[c.want == nil] || store.uses != c.uses {
			t.Errorf("%s: %v, %d requests, %d reads of the uses; want %v and %d", c.name, err, len(asked), store.uses, c.want, c.uses)
		}
	}
}

// hangingDB is a database whose reads hang until their context ends. While choice is set, only the reads of the uses hang.
type hangingDB struct {
	driver.Conn
	choice bool
}

func (h hangingDB) Connect(context.Context) (driver.Conn, error) { return h, nil }
func (hangingDB) Driver() driver.Driver                          { return nil }
func (hangingDB) Close() error                                   { return nil }
func (h hangingDB) QueryContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if h.choice && strings.Contains(q, "FROM settings") {
		d := testutil.Answer(func(string, []driver.NamedValue) []driver.Value { return []driver.Value{switchedOff, "true", nil} })
		conn, err := d.Connect(ctx)
		if err != nil {
			return nil, err
		}
		return conn.(driver.QueryerContext).QueryContext(ctx, q, nil)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTheRequestLeavesWhenTheChoiceCannotBeRead(t *testing.T) {
	for name, store := range map[string]driver.Connector{"a failed read": brokenDB{}, "a read that hangs": hangingDB{}, "uses that hang": hangingDB{choice: true}} {
		synctest.Test(t, func(t *testing.T) {
			d := sql.OpenDB(store)
			defer d.Close()
			var asked []string
			f, start := NewFeeds(d, orderSource{SourceOanda, &asked}), time.Now()
			if err := f.Allowed(t.Context(), "XAU/USD"); err != nil || time.Since(start) > lookupTime {
				t.Errorf("%s: %v after %s", name, err, time.Since(start))
			}
			if _, err := f.Bars(t.Context(), now, "XAU/USD", "M5", 5, time.Time{}); err != nil || len(asked) != 1 {
				t.Errorf("%s: %v, %d requests", name, err, len(asked))
			}
		})
	}
}

// The operator hides an instrument while the keeper waits for the answer of another one, or after its own request failed.
func TestAnInstrumentHiddenDuringASweepIsNeitherFailingNorStale(t *testing.T) {
	for _, hidden := range []string{"AAA/USD", "BBB/USD"} {
		store, clock := &choiceStore{}, now
		st := newStore(map[string]any{"watchers": "CCC/USD|M5"})
		for _, inst := range []string{"AAA/USD", "BBB/USD"} {
			st.bars[inst+"|M5"] = []time.Time{bar(-10)}
		}
		k, p, _ := newKeeper(t, st, &clock, nil)
		p.answer = func(q url.Values) (int, string) {
			if q.Get("instrument") == map[string]string{"AAA/USD": "BBB/USD", "BBB/USD": "AAA/USD"}[hidden] {
				store.key, store.value = goldHidden, `["`+hidden+`"]`
			}
			return http.StatusInternalServerError, ""
		}
		k.Feeds.db, k.Health = store.open(t), &FeedHealth{}
		tick(t, k)
		got := k.Health.Load()
		if slices.Contains(got.Failing, hidden+"|M5") || len(got.Failing) != 2 || len(got.Stale) != 0 {
			t.Errorf("%s hidden during the sweep: %+v", hidden, got)
		}
	}
}

func TestTheEndOfASweepReadsTheChoiceOncePerInstrumentAndKeepsNothingOfACancelledRead(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		clock, answered, reads := now, 0, 0 // reads: those after the last answer
		k, _, _ := newKeeper(t, newStore(map[string]any{"watchers": "XAU/USD|M5,XAU/USD|H1"}), &clock, func(url.Values) (int, string) {
			answered++
			return http.StatusInternalServerError, ""
		})
		d := testutil.RowDB(func(q string, _ []driver.NamedValue) []driver.Value {
			if answered == 2 && strings.Contains(q, "FROM settings") {
				reads++
				if cancelled {
					cancel()
				}
			}
			return nil
		})
		defer d.Close()
		k.Feeds.db, k.Health = d, &FeedHealth{}
		err := k.Tick(ctx)
		if got := k.Health.Load(); reads != 1 || cancelled != errors.Is(err, context.Canceled) || cancelled != (got == nil) || got != nil && len(got.Failing) != 2 {
			t.Errorf("cancelled %v: %d reads, %v, %+v", cancelled, reads, err, got)
		}
	}
}

func TestTheFirstSweepAfterTheReturnAsksAtOnce(t *testing.T) {
	clock := now.Add(2 * time.Minute) // an idle or failed pair waits until minute 16
	store := &choiceStore{key: switchedOff, value: `true`}
	st := newStore(map[string]any{"watchers": "XAU/USD|M5"})
	st.bars["XAU/USD|M5"] = []time.Time{bar(-10)}
	k, p, _ := newKeeper(t, st, &clock, empty)
	k.Feeds.db, k.Health = store.open(t), &FeedHealth{}
	const pair = "XAU/USD|M5"
	k.idle, k.probeError, k.backoff = map[string]bool{pair: true}, map[string]bool{pair: true}, map[string]time.Time{pair: clock.Add(zeroBackoff)}
	tick(t, k)
	if got := k.Health.Load(); len(p.queries()) != 0 || len(got.Failing)+len(got.Stale) != 0 {
		t.Fatalf("switched off: %d requests, %+v", len(p.queries()), got)
	}
	store.value = `false`
	tick(t, k)
	if len(p.queries()) != 1 {
		t.Errorf("%d requests in the first sweep after the return, want 1", len(p.queries()))
	}
}

// The texts of the dialog name 3 days for M1.
func TestThePauseThatTheKeeperFills(t *testing.T) {
	for days, hole := range map[int]bool{3: false, 5: true} {
		store, clock := &choiceStore{key: switchedOff, value: `true`}, now
		st := newStore(map[string]any{"watchers": "XAU/USD|M1"})
		last := now.Add(-time.Minute)
		st.bars["XAU/USD|M1"] = []time.Time{last.Add(-time.Minute), last}
		k, p, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
			count, _ := strconv.Atoi(q.Get("count"))
			forming := clock.Truncate(time.Minute)
			from, err := time.Parse(time.RFC3339, q.Get("from"))
			if err != nil {
				from = forming.Add(-time.Duration(count-1) * time.Minute)
			}
			var times []time.Time
			for at := from; at.Before(forming) && len(times) < count; at = at.Add(time.Minute) {
				times = append(times, at)
			}
			return http.StatusOK, payload(times, forming)
		})
		k.Feeds.db = store.open(t)
		tick(t, k)
		clock = now.Add(time.Duration(days)*24*time.Hour + 5*time.Second)
		tick(t, k)
		if len(p.queries()) != 0 {
			t.Fatalf("%d requests while switched off", len(p.queries()))
		}
		store.value = `false`
		tick(t, k)
		var missing []time.Time
		kept := map[time.Time]bool{}
		for _, at := range st.bars["XAU/USD|M1"] {
			kept[at.UTC()] = true
		}
		for at := last; at.Before(clock.Truncate(time.Minute)); at = at.Add(time.Minute) {
			if !kept[at] {
				missing = append(missing, at)
			}
		}
		if len(p.queries()) != 2 || (len(missing) > 0) != hole {
			t.Fatalf("%d days: %d requests, %d bars missing", days, len(p.queries()), len(missing))
		}
		if !hole {
			continue
		}
		// the second request starts at the last bar before the pause, and the first one ends with the forming bar
		first, end := last.Add(maxBars*time.Minute), clock.Truncate(time.Minute).Add(-(maxBars-1)*time.Minute)
		if n := len(missing); !missing[0].Equal(first) || !missing[n-1].Equal(end.Add(-time.Minute)) || n != int(end.Sub(first)/time.Minute) {
			t.Errorf("%d days: %d bars missing from %s to %s, want all from %s before %s", days, n, missing[0], missing[n-1], first, end)
		}
		if asked := fmt.Sprint(p.queries()); strings.Count(asked, "count:[2500]") != 2 {
			t.Errorf("requests %s", asked)
		}
	}
}
