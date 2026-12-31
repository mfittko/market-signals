package api

import (
	"database/sql/driver"
	"log/slog"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestDegradedConditions(t *testing.T) {
	online := func(rts ...string) queue.WorkerInfo { return queue.WorkerInfo{Runtimes: rts, Online: true} }
	agent := func(rt string, enabled bool) queue.Agent { return queue.Agent{Runtime: rt, Enabled: enabled} }
	missing := func(d string) []degradedCondition { return []degradedCondition{{"worker_missing", d}} }
	cases := []struct {
		name    string
		workers []queue.WorkerInfo
		agents  []queue.Agent
		want    []degradedCondition
	}{
		{"clear", []queue.WorkerInfo{online("rules", "llm")}, []queue.Agent{agent("llm", true), agent("rules", true)}, []degradedCondition{}},
		{"disabled agent", nil, []queue.Agent{agent("llm", false)}, []degradedCondition{}},
		{"offline worker", []queue.WorkerInfo{{Runtimes: []string{"llm"}}}, []queue.Agent{agent("llm", true)}, missing("no online worker offers runtime llm")},
		{"sorted deduplicated runtimes", []queue.WorkerInfo{online("rules")},
			[]queue.Agent{agent("zeta", true), agent("llm", true), agent("zeta", true), agent("rules", true)}, missing("no online worker offers runtime llm, zeta")},
	}
	for _, c := range cases {
		if got := degradedConditions(c.workers, c.agents, 0, 5, nil, 0, 0, nil, time.Time{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDegradedModelCapReached(t *testing.T) {
	for _, c := range []struct {
		spent, capUSD float64
		want          []degradedCondition
	}{
		{4.999, 5, []degradedCondition{}},
		{5, 5, []degradedCondition{{"model_cap_reached", "model spend $5.00 of the $5.00 daily cap; model calls are refused until 00:00 UTC"}}},
		{7.5, 5, []degradedCondition{{"model_cap_reached", "model spend $7.50 of the $5.00 daily cap; model calls are refused until 00:00 UTC"}}},
	} {
		if got := degradedConditions(nil, nil, c.spent, c.capUSD, nil, 0, 0, nil, time.Time{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("spent %v of %v: got %v, want %v", c.spent, c.capUSD, got, c.want)
		}
	}
}

func TestDegradedFeed(t *testing.T) {
	failing := &marketdata.FeedSnapshot{Failing: []string{"BCO_USD|M5", "WTICO_USD|M1"}}
	clean := &marketdata.FeedSnapshot{}
	const fetch = "the candle keeper could not fetch or store BCO_USD|M5, WTICO_USD|M1"
	const sweep = "the candle keeper has not finished a sweep for over 5 minutes"
	for _, c := range []struct {
		name string
		feed *marketdata.FeedSnapshot
		age  time.Duration
		want []degradedCondition
	}{
		{"failing combos", failing, time.Minute, []degradedCondition{{"feed_unreachable", fetch}}},
		{"old snapshot", clean, 6 * time.Minute, []degradedCondition{{"feed_unreachable", sweep}}},
		{"both", failing, 6 * time.Minute, []degradedCondition{{"feed_unreachable", fetch + "; " + sweep}}},
		{"stale combos", &marketdata.FeedSnapshot{Stale: []string{"WTICO_USD|M5", "XAU_USD|H1"}}, time.Minute,
			[]degradedCondition{{"feed_age", "stored candles are more than 3 bars behind for WTICO_USD|M5, XAU_USD|H1"}}},
		{"no snapshot", nil, 0, []degradedCondition{}},
		{"clean", clean, time.Minute, []degradedCondition{}},
		{"snapshot exactly 5 minutes old", clean, 5 * time.Minute, []degradedCondition{}},
	} {
		if got := degradedConditions(nil, nil, 0, 5, c.feed, c.age, 0, nil, time.Time{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHealthReportsTheEndOfTheCalendar(t *testing.T) {
	soon := time.Date(2029, 11, 2, 4, 0, 0, 0, time.UTC)
	ends := []degradedCondition{{"calendar_ends", "the trading calendar of US funds and stocks ends on 2029-12-31; install a version with the next dates"}}
	for _, c := range []struct {
		name string
		now  time.Time
		row  []driver.Value // the answer whether a fund or a stock exists; nil fails the read
		want []degradedCondition
	}{
		{"the present date", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), []driver.Value{true}, nil},
		{"60 days before", soon, []driver.Value{true}, ends},
		{"a moment earlier", soon.Add(-1), []driver.Value{true}, nil},
		{"no fund", soon, []driver.Value{false}, nil},
		{"a failed read", soon, nil, nil},
	} {
		d := testutil.RowDB(func(string, []driver.NamedValue) []driver.Value { return c.row })
		defer d.Close()
		s := New(Config{}, queue.NewDB(d), slog.New(slog.DiscardHandler))
		if got := s.calendarEnds(t.Context(), c.now); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDegradedMonitorOverdue(t *testing.T) {
	overdue := []degradedCondition{{"monitor_overdue", "the position monitor has not judged every open position for over 2 minutes; stops and targets may be missed"}}
	for _, c := range []struct {
		age  time.Duration
		want []degradedCondition
	}{
		{0, []degradedCondition{}},
		{2 * time.Minute, []degradedCondition{}},
		{2*time.Minute + time.Millisecond, overdue},
	} {
		if got := degradedConditions(nil, nil, 0, 5, nil, 0, c.age, nil, time.Time{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("age %s: got %v, want %v", c.age, got, c.want)
		}
	}
}

func TestDegradedCycles(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	// row is a finished M5 cycle at the current cadence that started age ago.
	row := func(gran string, age time.Duration) scheduler.CycleState {
		return scheduler.CycleState{Granularity: gran, Minutes: 5, Cadence: 5, StartedAt: now.Add(-age), Finished: true, Outcome: "ok"}
	}
	with := func(s scheduler.CycleState, f func(*scheduler.CycleState)) scheduler.CycleState { f(&s); return s }
	deadline := func(s *scheduler.CycleState) { s.Outcome = "deadline" }
	unfinished := func(s *scheduler.CycleState) { s.Finished = false }
	const passed = "M5: the last cycle passed its deadline"
	const late = "M5: no cycle started or finished on time"
	for _, c := range []struct {
		name string
		rows []scheduler.CycleState
		want []degradedCondition
	}{
		{"deadline", []scheduler.CycleState{with(row("M5", time.Minute), deadline)}, []degradedCondition{{"cycle_deadline", passed}}},
		{"hook error with names", []scheduler.CycleState{with(row("M5", time.Minute), func(s *scheduler.CycleState) {
			s.Outcome, s.Detail = "hook_error", "fail,crash"
		})}, []degradedCondition{{"cycle_hook_error", "M5: a cycle hook failed (crash, fail)"}}},
		{"hook_error with no stored names", []scheduler.CycleState{with(row("M5", time.Minute), func(s *scheduler.CycleState) {
			s.Outcome, s.Detail = "hook_error", ","
		})}, []degradedCondition{{"cycle_hook_error", "M5: a cycle hook failed"}}},
		{"ok inside its window", []scheduler.CycleState{row("M5", 12*time.Minute+59*time.Second)}, []degradedCondition{}},
		{"31 minutes, 60 min 30 s after the start", []scheduler.CycleState{with(row("M31", 60*time.Minute+30*time.Second), func(s *scheduler.CycleState) {
			s.Minutes, s.Cadence = 31, 31
		})}, []degradedCondition{}},
		{"just over 2 x minutes + 2", []scheduler.CycleState{row("M5", 13*time.Minute)}, []degradedCondition{{"cycle_overdue", late}}},
		{"unfinished inside minutes + 1 after a deadline", []scheduler.CycleState{with(with(row("M5", 6*time.Minute+59*time.Second), deadline), unfinished)},
			[]degradedCondition{{"cycle_deadline", passed}}},
		{"unfinished past minutes + 1", []scheduler.CycleState{with(row("M5", 7*time.Minute), unfinished)}, []degradedCondition{{"cycle_overdue", late}}},
		{"stored 1, cadence 60, 30 min after the start", []scheduler.CycleState{with(row("M1", 30*time.Minute), func(s *scheduler.CycleState) {
			s.Minutes, s.Cadence = 1, 60
		})}, []degradedCondition{}},
		{"stored 1, cadence 60, past 2 x minutes + cadence + 2", []scheduler.CycleState{with(row("M1", 65*time.Minute), func(s *scheduler.CycleState) {
			s.Minutes, s.Cadence = 1, 60
		})}, []degradedCondition{{"cycle_overdue", "M1: no cycle started or finished on time"}}},
		{"started in the future", []scheduler.CycleState{with(row("M5", -time.Hour), unfinished)}, []degradedCondition{}},
		{"minutes at the schema maximum", []scheduler.CycleState{with(row("M5", 1000*time.Hour), func(s *scheduler.CycleState) {
			s.Minutes, s.Cadence = math.MaxInt32, math.MaxInt32-1
		})}, []degradedCondition{}},
		{"two granularities, one condition each, sorted", []scheduler.CycleState{
			with(with(row("M5", 20*time.Minute), deadline), func(s *scheduler.CycleState) { s.Outcome, s.Detail = "hook_error", "b,a" }),
			with(row("M1", 20*time.Minute), func(s *scheduler.CycleState) { s.Outcome, s.Detail = "hook_error", "a" }),
			with(row("H1", 2*time.Minute), deadline),
			with(row("M15", 2*time.Minute), deadline),
		}, []degradedCondition{
			{"cycle_deadline", "H1, M15: the last cycle passed its deadline"},
			{"cycle_hook_error", "M1, M5: a cycle hook failed (a, b)"},
			{"cycle_overdue", "M1, M5: no cycle started or finished on time"},
		}},
	} {
		if got := degradedConditions(nil, nil, 0, 5, nil, 0, 0, c.rows, now); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
