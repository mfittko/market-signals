package marketdata

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// now is the fake clock of the keeper tests; bar(n) is n M5 bars after it.
var now = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

func bar(n int) time.Time { return now.Add(time.Duration(n) * 5 * time.Minute) }

// fakeStore keeps complete bars per "instrument|granularity" in memory and records every stored batch.
type fakeStore struct {
	vals    map[string]any
	bars    map[string][]time.Time
	batches map[string][][]string
	stored  chan struct{} // receives after each Upsert when set
	err     error         // the next Settings call returns it once
	pairErr error         // every Pairs call returns it
}

// newStore returns a store whose settings are vals with Go owning candles.
func newStore(vals map[string]any) *fakeStore {
	vals["jobOwner.candles"] = "go"
	return &fakeStore{vals: vals, bars: map[string][]time.Time{}, batches: map[string][][]string{}}
}

func stamps(ts []time.Time) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.UTC().Format(time.RFC3339)
	}
	return out
}

func (s *fakeStore) Settings(context.Context) (map[string]any, error) {
	err := s.err
	s.err = nil
	return s.vals, err
}

func (s *fakeStore) Pairs(context.Context) ([]string, error) {
	var out []string
	for k := range s.bars {
		out = append(out, k)
	}
	return out, s.pairErr
}

func (s *fakeStore) Newest(_ context.Context, inst, gran string) (time.Time, bool, error) {
	ts := s.bars[inst+"|"+gran]
	if len(ts) == 0 {
		return time.Time{}, false, nil
	}
	return ts[len(ts)-1], true, nil
}

func (s *fakeStore) Times(_ context.Context, inst, gran string, from time.Time) ([]time.Time, error) {
	return slices.DeleteFunc(slices.Clone(s.bars[inst+"|"+gran]), func(t time.Time) bool { return t.Before(from) }), nil
}

func (s *fakeStore) Upsert(_ context.Context, inst, gran string, cs []Candle) (int, error) {
	key := inst + "|" + gran
	var batch []time.Time
	for _, c := range cs {
		if c.Complete {
			batch = append(batch, c.Time)
			if !slices.ContainsFunc(s.bars[key], c.Time.Equal) {
				s.bars[key] = append(s.bars[key], c.Time)
			}
		}
	}
	slices.SortFunc(s.bars[key], time.Time.Compare)
	s.batches[key] = append(s.batches[key], stamps(batch))
	if s.stored != nil {
		s.stored <- struct{}{}
	}
	return len(batch), nil
}

// provider is a fake FXEmpire endpoint that records each query and answers with answer.
type provider struct {
	mu     sync.Mutex
	reqs   []url.Values
	answer func(url.Values) (int, string)
}

func (p *provider) queries() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.reqs)
}

// payload is a provider body with complete bars at times and, unless forming is zero, a forming bar opened at forming.
func payload(times []time.Time, forming time.Time) string {
	var rows []string
	row := func(t time.Time, complete bool) string {
		return fmt.Sprintf(`{"time":%q,"mid":{"o":"1","h":"1","l":"1","c":"1"},"volume":1,"complete":%t}`, t.Format(time.RFC3339), complete)
	}
	for _, t := range times {
		rows = append(rows, row(t, true))
	}
	if !forming.IsZero() {
		rows = append(rows, row(forming, false))
	}
	return `{"candles":[` + strings.Join(rows, ",") + `]}`
}

func bars(from, to int) []time.Time {
	var out []time.Time
	for n := from; n <= to; n++ {
		out = append(out, bar(n))
	}
	return out
}

// newKeeper returns a Go-owned keeper on st with a fake provider and the clock at *clock.
func newKeeper(t *testing.T, st *fakeStore, clock *time.Time, answer func(url.Values) (int, string)) (*Keeper, *provider, *bytes.Buffer) {
	t.Helper()
	p := &provider{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.reqs = append(p.reqs, r.URL.Query())
		p.mu.Unlock()
		code, body := p.answer(r.URL.Query())
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	var log bytes.Buffer
	return &Keeper{Store: st, Client: srv.Client(), BaseURL: srv.URL, Log: slog.New(slog.NewTextHandler(&log, nil)),
		Now: func() time.Time { return *clock }, Pause: time.Nanosecond}, p, &log
}

func tick(t *testing.T, k *Keeper) {
	t.Helper()
	if err := k.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func empty(url.Values) (int, string) { return http.StatusOK, `{"candles":[]}` }

func TestFetchMatchesNodeRequest(t *testing.T) {
	var got *http.Request
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(status)
		fmt.Fprint(w, payload([]time.Time{bar(0)}, now))
	}))
	defer srv.Close()
	from := time.Date(2026, 9, 30, 14, 5, 0, 123456789, time.FixedZone("CEST", 2*3600))
	rows, err := Fetch(context.Background(), srv.Client(), srv.URL+"/oanda/candles/latest", "WTICO_USD", "M5", 12, from)
	if err != nil || len(rows) != 2 {
		t.Fatalf("got %v, %v, want 2 rows", rows, err)
	}
	want := url.Values{"instrument": {"WTICO_USD"}, "granularity": {"M5"}, "count": {"12"},
		"from": {"2026-09-30T12:05:00.123Z"}, "alignmentTimezone": {"UTC"}}
	if got.URL.Path != "/oanda/candles/latest" || !reflect.DeepEqual(got.URL.Query(), want) {
		t.Errorf("request %s, want the path and query %v", got.URL, want)
	}
	if a, ua := got.Header.Get("accept"), got.Header.Get("user-agent"); a != "application/json,*/*" ||
		ua != "Mozilla/5.0 (market-signals; supertrend)" {
		t.Errorf("headers accept %q, user-agent %q", a, ua)
	}
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL, "WTICO_USD", "M5", 500, time.Time{}); err != nil ||
		got.URL.Query().Has("from") {
		t.Errorf("a zero from must send no from: %s, %v", got.URL, err)
	}
	status = http.StatusServiceUnavailable
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL, "WTICO_USD", "M5", 500, time.Time{}); err == nil ||
		!strings.Contains(err.Error(), "503") {
		t.Errorf("want an error naming 503, got %v", err)
	}
}

func TestKeeperRunsOnlyWhenGoOwnsCandles(t *testing.T) {
	for owner, want := range map[string]int{"": 0, "node": 0, "go": 1} {
		st := newStore(map[string]any{"watchers": "WTICO_USD|M5"})
		st.vals["jobOwner.candles"] = owner
		if owner == "" {
			delete(st.vals, "jobOwner.candles")
		}
		clock := now
		k, p, _ := newKeeper(t, st, &clock, empty)
		tick(t, k)
		if n := len(p.queries()); n != want {
			t.Errorf("owner %v: %d requests, want %d", owner, n, want)
		}
	}
}

func TestKeeperSizesTheTailLikeNode(t *testing.T) {
	st := newStore(map[string]any{"watchers": "SEED|M5"})
	st.bars["STALE|M5"] = []time.Time{bar(-10)}
	st.bars["OLD|M5"] = []time.Time{bar(-3000)}
	st.bars["FRESH|M5"] = []time.Time{bar(-2)}
	clock := now
	k, p, _ := newKeeper(t, st, &clock, empty)
	tick(t, k)
	got := map[string]string{}
	for _, q := range p.queries() {
		got[q.Get("instrument")] = q.Get("count")
	}
	if want := map[string]string{"SEED": "500", "STALE": "12", "OLD": "2500"}; !reflect.DeepEqual(got, want) {
		t.Errorf("counts %v, want %v (FRESH not fetched)", got, want)
	}
}

func TestKeeperBacksOffAfterZeroCompleteRows(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.bars["WTICO_USD|M5"] = []time.Time{bar(-10)}
	clock := now
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload(nil, now) })
	for i, step := range []struct {
		at   time.Duration
		want int
	}{{0, 1}, {29 * time.Minute, 1}, {31 * time.Minute, 2}} {
		clock = now.Add(step.at)
		tick(t, k)
		if n := len(p.queries()); n != step.want {
			t.Errorf("tick %d at +%s: %d requests in total, want %d", i, step.at, n, step.want)
		}
	}
	if len(st.batches) != 0 {
		t.Errorf("a forming bar was stored: %v", st.batches)
	}
}

func TestKeeperProbesAClosedMarketEveryQuarterHour(t *testing.T) {
	fri := time.Date(2026, 10, 2, 20, 55, 0, 0, time.UTC)
	reopen := time.Date(2026, 10, 4, 22, 0, 0, 0, time.UTC)
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.bars["WTICO_USD|M5"] = []time.Time{fri.Add(-5 * time.Minute), fri}
	clock := time.Date(2026, 10, 4, 21, 2, 5, 0, time.UTC)
	k, p, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		switch {
		case q.Has("from"):
			return http.StatusOK, payload(nil, time.Time{})
		case clock.Before(reopen):
			// closed: only stored bars complete, and the forming bar opened days ago
			return http.StatusOK, payload([]time.Time{fri.Add(-5 * time.Minute), fri}, fri.Add(5*time.Minute))
		case clock.Before(reopen.Add(5 * time.Minute)):
			return http.StatusOK, payload([]time.Time{fri}, reopen)
		}
		return http.StatusOK, payload([]time.Time{fri, reopen}, reopen.Add(5*time.Minute))
	})
	var got []string
	for ; !clock.After(reopen.Add(5*time.Minute + 5*time.Second)); clock = clock.Add(time.Minute) {
		before := len(p.queries())
		tick(t, k)
		for _, q := range p.queries()[before:] {
			got = append(got, clock.Format("15:04")+" "+q.Get("count")+" "+q.Get("from"))
		}
	}
	// 21:02 marks the combo idle; an idle combo requests nothing but count 5 at minute 1, 16, 31 and 46; the
	// probes until 21:46 see only the days-old forming bar; the 22:01 probe sees the 22:00 bar and clears the
	// mark; the tails until 22:05 stay unmarked, and 22:05 stores the bar and repairs the gap
	want := []string{"21:02 580 ", "21:16 5 ", "21:31 5 ", "21:46 5 ", "22:01 5 ", "22:02 592 ", "22:03 592 ",
		"22:04 592 ", "22:05 593 ", "22:05 591 " + fri.Format("2006-01-02T15:04:05.000Z")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
	if !slices.ContainsFunc(st.bars["WTICO_USD|M5"], reopen.Equal) {
		t.Errorf("the 22:00 bar was not stored: %v", st.bars)
	}
}

func TestKeeperM1ProbeStoresTheBarThatClearsTheMark(t *testing.T) {
	fri := time.Date(2026, 10, 2, 20, 59, 0, 0, time.UTC)
	reopen := time.Date(2026, 10, 4, 21, 15, 0, 0, time.UTC)
	st := newStore(map[string]any{"watchers": "WTICO_USD|M1"})
	st.bars["WTICO_USD|M1"] = []time.Time{fri.Add(-time.Minute), fri}
	clock := time.Date(2026, 10, 4, 21, 2, 5, 0, time.UTC)
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) {
		if clock.Before(reopen) {
			return http.StatusOK, payload([]time.Time{fri.Add(-time.Minute), fri}, fri.Add(time.Minute))
		}
		// no tick yet in the 21:16 bar, so the response holds no forming bar
		return http.StatusOK, payload([]time.Time{fri, reopen}, time.Time{})
	})
	tick(t, k) // 21:02:05 marks the combo idle
	clock = time.Date(2026, 10, 4, 21, 16, 5, 0, time.UTC)
	before := len(p.queries())
	tick(t, k)
	qs := p.queries()[before:]
	if len(qs) != 2 || qs[0].Get("count") != "5" || qs[1].Get("from") != fri.Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("21:16:05 requests %v, want a probe with count 5, then the repair from the Friday bar", qs)
	}
	if k.idle["WTICO_USD|M1"] {
		t.Error("the 21:15 bar did not clear the mark")
	}
	if !slices.ContainsFunc(st.bars["WTICO_USD|M1"], reopen.Equal) {
		t.Errorf("the probe did not store the complete 21:15 bar: %v", st.bars)
	}
}

func TestKeeperKeepsAnOpenM1ComboWhoseNewBarIsStillForming(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD|M1"})
	st.bars["WTICO_USD|M1"] = []time.Time{now.Add(5 * time.Minute)}
	clock := now.Add(10*time.Minute + 5*time.Second)
	// the 12:09 bar has had no tick since it opened 65 s ago, so it is still forming and no bar is newer than 12:05
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) {
		return http.StatusOK, payload([]time.Time{now.Add(5 * time.Minute)}, now.Add(9*time.Minute))
	})
	tick(t, k)
	if k.idle["WTICO_USD|M1"] {
		t.Fatal("an open market with a forming bar 65 s old was marked idle")
	}
	clock = clock.Add(time.Minute)
	tick(t, k)
	if n := len(p.queries()); n != 2 {
		t.Errorf("%d requests after two ticks, want 2", n)
	}
}

func TestKeeperProbeThatClearsTheMarkRepairsTheHole(t *testing.T) {
	fri := time.Date(2026, 10, 2, 20, 59, 0, 0, time.UTC)
	at := func(m int) time.Time { return time.Date(2026, 10, 4, 22, m, 0, 0, time.UTC) }
	st := newStore(map[string]any{"watchers": "WTICO_USD|M1"})
	st.bars["WTICO_USD|M1"] = []time.Time{fri.Add(-time.Minute), fri}
	clock := time.Date(2026, 10, 4, 22, 16, 5, 0, time.UTC)
	k, p, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		if q.Has("from") {
			return http.StatusOK, payload([]time.Time{fri, at(10), at(11), at(12)}, time.Time{})
		}
		return http.StatusOK, payload([]time.Time{at(12), at(13), at(14), at(15)}, at(16))
	})
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"WTICO_USD|M1": true}
	tick(t, k)
	var got []string
	for _, q := range p.queries() {
		got = append(got, q.Get("count")+" "+q.Get("from"))
	}
	if want := []string{"5 ", "2500 " + fri.Format("2006-01-02T15:04:05.000Z")}; !reflect.DeepEqual(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
	if k.idle["WTICO_USD|M1"] {
		t.Error("the probe did not clear the mark")
	}
	want := []time.Time{fri.Add(-time.Minute), fri, at(10), at(11), at(12), at(13), at(14), at(15)}
	if got := st.bars["WTICO_USD|M1"]; !reflect.DeepEqual(stamps(got), stamps(want)) {
		t.Errorf("stored %v, want %v", stamps(got), stamps(want))
	}
}

func TestKeeperProbeThatStoresNewerOldBarsClearsTheMarkAndRepairsTheHole(t *testing.T) {
	at := func(m int) time.Time {
		return time.Date(2026, 10, 4, 20, 0, 0, 0, time.UTC).Add(time.Duration(m) * time.Minute)
	}
	span := func(from, to int) []time.Time {
		var out []time.Time
		for m := from; m <= to; m++ {
			out = append(out, at(m))
		}
		return out
	}
	st := newStore(map[string]any{"watchers": "WTICO_USD|M1"})
	st.bars["WTICO_USD|M1"] = []time.Time{at(49), at(50)}
	clock := at(76).Add(5 * time.Second)
	k, p, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		if q.Has("from") {
			return http.StatusOK, payload(span(51, 65), time.Time{})
		}
		// a thin feed: complete bars newer than the stored 20:50, none opened within two bars of 21:16:05
		return http.StatusOK, payload(span(65, 69), time.Time{})
	})
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"WTICO_USD|M1": true}
	tick(t, k)
	var got []string
	for _, q := range p.queries() {
		got = append(got, q.Get("count")+" "+q.Get("from"))
	}
	if want := []string{"5 ", "17 " + at(50).Format("2006-01-02T15:04:05.000Z")}; !reflect.DeepEqual(got, want) {
		t.Errorf("requests %q, want %q: the probe, then the repair from the pre-probe newest bar", got, want)
	}
	if k.idle["WTICO_USD|M1"] {
		t.Error("newer complete bars did not clear the mark")
	}
	if got := st.bars["WTICO_USD|M1"]; !reflect.DeepEqual(stamps(got), stamps(span(49, 69))) {
		t.Errorf("stored %v, want 20:49..21:09 with no hole", stamps(got))
	}
}

func TestKeeperProbeWithADaysOldFormingBarStoresAndRepairsNothing(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.bars["WTICO_USD|M5"] = []time.Time{bar(-1100), bar(-1000)} // a stored gap
	clock := now.Add(time.Minute + 5*time.Second)
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload(nil, bar(-999)) })
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"WTICO_USD|M5": true}
	tick(t, k)
	clock = clock.Add(15 * time.Minute)
	tick(t, k)
	var got []string
	for _, q := range p.queries() {
		got = append(got, q.Get("count")+" "+q.Get("from"))
	}
	if want := []string{"5 ", "5 "}; !reflect.DeepEqual(got, want) {
		t.Errorf("requests %q, want %q: no repair, and no backoff stops the next probe", got, want)
	}
	if len(st.batches) != 0 || !k.idle["WTICO_USD|M5"] {
		t.Errorf("stored %v, idle %v: want nothing stored and the mark kept", st.batches, k.idle)
	}
}

func TestKeeperKeepsAnIdleComboFailingUntilAProbeSucceeds(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.bars["WTICO_USD|M5"] = []time.Time{bar(-1000)}
	clock := now.Add(time.Minute + 5*time.Second)
	down := true
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) {
		if down {
			return http.StatusServiceUnavailable, ""
		}
		return http.StatusOK, payload(nil, bar(-999))
	})
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"WTICO_USD|M5": true}
	k.Health = &FeedHealth{}
	for _, step := range []struct {
		at      time.Duration // after 12:01:05
		up      bool
		failing []string
	}{
		{0, false, []string{"WTICO_USD|M5"}},           // the probe fails
		{time.Minute, false, []string{"WTICO_USD|M5"}}, // no probe, the mark holds
		{15 * time.Minute, true, nil},                  // the probe succeeds and keeps the combo idle
		{16 * time.Minute, true, nil},                  // no probe, nothing marked
	} {
		clock, down = now.Add(time.Minute+5*time.Second+step.at), !step.up
		tick(t, k)
		if got := k.Health.Load(); got == nil || !reflect.DeepEqual(got.Failing, step.failing) {
			t.Errorf("+%s: snapshot %+v, want failing %v", step.at, got, step.failing)
		}
	}
	if n := len(p.queries()); n != 2 {
		t.Errorf("%d requests, want the two probes only", n)
	}
}

// A period without the go flag drops the marks, so the combo is fetched on the next minute and not failing.
func TestKeeperDropsItsMarksWhenTheFlagIsNotGo(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.bars["WTICO_USD|M5"] = []time.Time{bar(-1000)}
	clock := now.Add(time.Minute + 5*time.Second)
	down := true
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) {
		if down {
			return http.StatusServiceUnavailable, ""
		}
		return http.StatusOK, payload([]time.Time{bar(-1)}, bar(0))
	})
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"WTICO_USD|M5": true}
	k.Health = &FeedHealth{}
	tick(t, k) // 12:01:05: the probe fails
	clock, st.vals["jobOwner.candles"] = clock.Add(time.Minute), "node"
	tick(t, k) // 12:02:05: the flag is not go
	clock, st.vals["jobOwner.candles"], down = clock.Add(time.Minute), "go", false
	tick(t, k) // 12:03:05: no probe minute
	if n := len(p.queries()); n < 2 {
		t.Errorf("%d requests, want the failed probe and a fetch at 12:03:05", n)
	}
	if got := k.Health.Load(); got == nil || len(got.Failing) != 0 {
		t.Errorf("snapshot %+v, want nothing failing", got)
	}
}

func TestKeeperReadsTheClockOncePerTick(t *testing.T) {
	st := newStore(map[string]any{"watchers": "FIRST,SECOND"})
	clock := now.Add(time.Minute + 5*time.Second)
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload(nil, bar(-999)) })
	k.Now = func() time.Time { clock = clock.Add(time.Minute); return clock.Add(-time.Minute) }
	k.backoff, k.idle = map[string]time.Time{}, map[string]bool{"FIRST|M5": true, "SECOND|M5": true}
	tick(t, k)
	if n := len(p.queries()); n != 2 {
		t.Errorf("%d requests, want a probe for both combos at minute 1", n)
	}
}

func TestNextTickIs5SecondsAfterAWholeMinute(t *testing.T) {
	at := func(m, s int) time.Time { return time.Date(2026, 9, 30, 12, m, s, 0, time.UTC) }
	for _, c := range []struct{ from, want time.Time }{
		{at(0, 0), at(0, 5)}, {at(0, 4), at(0, 5)}, {at(0, 5), at(1, 5)}, {at(0, 30), at(1, 5)}, {at(59, 58), at(60, 5)},
	} {
		if got := nextTick(c.from); !got.Equal(c.want) {
			t.Errorf("nextTick(%s) = %s, want %s", c.from.Format("15:04:05"), got.Format("15:04:05"), c.want.Format("15:04:05"))
		}
	}
}

func TestKeeperRepairsGapsInTheFetchedWindow(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD,SEED"})
	// the -40..-31 gap lies before the scan start, the pre-fetch newest minus one bar, so it is not repaired
	st.bars["WTICO_USD|M5"] = []time.Time{bar(-40), bar(-31), bar(-30)}
	clock := now
	// the tail opens five 5-bar gaps after the stored newest bar: -30..-25, -25..-20, -20..-15, -15..-10, -10..-5
	tail := []time.Time{bar(-25), bar(-20), bar(-15), bar(-10), bar(-5)}
	k, p, log := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		switch {
		case q.Get("instrument") == "SEED":
			return http.StatusOK, payload([]time.Time{bar(-20), bar(-10)}, now)
		case q.Get("from") == "":
			return http.StatusOK, payload(tail, now)
		case q.Get("from") == bar(-25).Format("2006-01-02T15:04:05.000Z"):
			return http.StatusInternalServerError, ""
		}
		from, _ := time.Parse(time.RFC3339, q.Get("from"))
		// four bars inside the gap and the gap end, which must not be stored again
		return http.StatusOK, payload([]time.Time{from.Add(5 * time.Minute), from.Add(10 * time.Minute),
			from.Add(15 * time.Minute), from.Add(20 * time.Minute), from.Add(25 * time.Minute)}, time.Time{})
	})
	tick(t, k)
	var repairs []string
	for _, q := range p.queries() {
		if q.Has("from") {
			repairs = append(repairs, q.Get("instrument")+" "+q.Get("from")+" "+q.Get("count"))
		}
	}
	f := func(n int) string { return "WTICO_USD " + bar(n).Format("2006-01-02T15:04:05.000Z") + " 7" }
	if want := []string{f(-30), f(-25), f(-20)}; !reflect.DeepEqual(repairs, want) {
		t.Errorf("repairs %q, want %q (three per combo, none for the seed)", repairs, want)
	}
	b := st.batches["WTICO_USD|M5"]
	if want := [][]string{stamps(tail), stamps(bars(-29, -26)), stamps(bars(-19, -16))}; !reflect.DeepEqual(b, want) {
		t.Errorf("stored batches %v, want %v", b, want)
	}
	if !strings.Contains(log.String(), "gap repair failed") {
		t.Errorf("the failed repair was not logged: %s", log)
	}
}

func TestKeeperGoesOnAfterAFailedCombo(t *testing.T) {
	st := newStore(map[string]any{"watchers": "BAD,GOOD"})
	clock := now
	k, p, log := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		if q.Get("instrument") == "BAD" {
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, payload([]time.Time{bar(-1)}, now)
	})
	tick(t, k)
	if got := st.bars["GOOD|M5"]; len(got) != 1 {
		t.Errorf("GOOD stored %v, want one bar", got)
	}
	if !strings.Contains(log.String(), "BAD|M5") {
		t.Errorf("the failed combo was not logged: %s", log)
	}
	tick(t, k)
	if n := len(p.queries()); n != 3 {
		t.Errorf("%d requests after two ticks, want 3: an error sets no backoff", n)
	}
}

func TestKeeperRecordsItsSweep(t *testing.T) {
	for _, c := range []struct {
		name           string
		stored         time.Time // WTICO_USD's stored newest bar, none when zero; BAD has none and fails unless clean
		answer         string    // WTICO_USD's tail
		failing, stale []string
	}{
		{"clean", bar(-10), payload(bars(-9, -1), now), nil, nil},
		{"provider error", bar(-10), payload(bars(-9, -1), now), []string{"BAD|M5"}, nil},
		{"backoff", bar(-10), payload(nil, now), []string{"BAD|M5", "WTICO_USD|M5"}, nil},
		{"newer complete bars more than 3 bars old", bar(-20), payload(bars(-10, -5), time.Time{}), []string{"BAD|M5"}, []string{"WTICO_USD|M5"}},
		{"newest bar exactly 3 bars old", bar(-4), payload([]time.Time{bar(-3)}, time.Time{}), []string{"BAD|M5"}, nil},
		{"reopen with an old complete bar and a current forming bar", bar(-1000), payload([]time.Time{bar(-1000)}, now), []string{"BAD|M5"}, nil},
		{"idle", bar(-1000), payload([]time.Time{bar(-1000)}, bar(-999)), []string{"BAD|M5"}, nil},
		{"seed with only old complete bars", time.Time{}, payload(bars(-1010, -1000), time.Time{}), []string{"BAD|M5"}, nil},
	} {
		st := newStore(map[string]any{"watchers": "WTICO_USD,BAD"})
		if !c.stored.IsZero() {
			st.bars["WTICO_USD|M5"] = []time.Time{c.stored}
		}
		// an unknown granularity and an empty instrument are skipped: neither failing nor stale
		st.bars["WTICO_USD|X9"] = []time.Time{bar(-1000)}
		st.bars["|M5"] = []time.Time{bar(-1000)}
		clock := now
		k, _, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
			if q.Get("instrument") == "BAD" && c.name != "clean" {
				return http.StatusInternalServerError, ""
			}
			if q.Get("instrument") == "BAD" || q.Has("from") {
				return http.StatusOK, payload(bars(-9, -1), now)
			}
			return http.StatusOK, c.answer
		})
		k.Health = &FeedHealth{}
		tick(t, k)
		want := FeedSnapshot{At: now, Owned: true, Failing: c.failing, Stale: c.stale}
		if got := k.Health.Load(); got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: snapshot %+v, want %+v", c.name, got, want)
		}
	}
}

func TestKeeperHealthOnASettingsErrorAndWithoutTheFlag(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	clock := now
	k, _, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload(bars(-9, -1), now) })
	k.Health = &FeedHealth{}
	tick(t, k)
	first := k.Health.Load()
	clock = now.Add(time.Minute)
	st.err = errors.New("settings read failed")
	if err := k.Tick(context.Background()); err == nil || k.Health.Load() != first {
		t.Fatalf("a settings read error must keep the previous snapshot: %v, %+v", err, k.Health.Load())
	}
	st.pairErr = errors.New("pairs read failed")
	if err := k.Tick(context.Background()); err == nil || k.Health.Load() != first {
		t.Fatalf("a pairs read error must keep the previous snapshot: %v, %+v", err, k.Health.Load())
	}
	st.pairErr = nil
	delete(st.vals, "jobOwner.candles")
	tick(t, k)
	if got := k.Health.Load(); got == nil || !reflect.DeepEqual(*got, FeedSnapshot{At: clock}) {
		t.Errorf("flag unset: snapshot %+v, want not owned", got)
	}
	var none *FeedHealth
	none.Store(FeedSnapshot{Owned: true})
	if none.Load() != nil || (&FeedHealth{}).Load() != nil {
		t.Error("a nil or empty FeedHealth must report nothing")
	}
}

func TestKeeperStoresNoSnapshotWhenCancelledDuringTheLastCombo(t *testing.T) {
	st := newStore(map[string]any{"watchers": "FIRST,LAST"})
	clock := now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k, p, _ := newKeeper(t, st, &clock, func(q url.Values) (int, string) {
		if q.Get("instrument") == "LAST" {
			cancel()
		}
		return http.StatusOK, payload([]time.Time{bar(-1)}, now)
	})
	k.Health = &FeedHealth{}
	err := k.Tick(ctx)
	if !errors.Is(err, context.Canceled) || k.Health.Load() != nil {
		t.Errorf("Tick returned %v with snapshot %+v, want context.Canceled and no snapshot", err, k.Health.Load())
	}
	if n := len(p.queries()); n != 2 {
		t.Errorf("%d requests, want 2: the cancel came during the last combo", n)
	}
}

func TestKeeperCombosComeFromSettingsAndTheStore(t *testing.T) {
	st := newStore(map[string]any{
		"watchers": " WTICO_USD|M5, BCO_USD ,XAU_USD|H1,XAU_USD|D,WTICO_USD| M5",
		"bot":      map[string]any{"bots": map[string]any{"NAS100_USD| M15": map[string]any{}, "WTICO_USD|M5": map[string]any{}}},
	})
	st.bars["SPX500_USD|M1"] = []time.Time{bar(-100)}
	st.bars["XAU_USD|H1"] = []time.Time{bar(-100)}
	st.bars["SPX500_USD|D"] = []time.Time{bar(-100)}
	clock := now
	k, p, _ := newKeeper(t, st, &clock, empty)
	tick(t, k)
	var got []string
	for _, q := range p.queries() {
		got = append(got, q.Get("instrument")+"|"+q.Get("granularity"))
	}
	if want := []string{"BCO_USD|M5", "NAS100_USD|M15", "SPX500_USD|M1", "WTICO_USD|M5", "XAU_USD|H1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("combos %q, want %q", got, want)
	}
}

func TestWatchedPairsAreTheWatchersAndTheNormalisedBotKeys(t *testing.T) {
	got := WatchedPairs(map[string]any{
		"watchers": " WTICO/USD|M5, BCO/USD ,XAU/USD|H1",
		"bot":      map[string]any{"bots": map[string]any{"NAS100/USD| M15": map[string]any{}, "SPX500/USD": map[string]any{}}},
	})
	want := map[string]bool{"WTICO/USD|M5": true, "BCO/USD|M5": true, "XAU/USD|H1": true, "NAS100/USD|M15": true, "SPX500/USD|M5": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("watched %v, want %v", got, want)
	}
	if got := WatchedPairs(map[string]any{}); len(got) != 0 {
		t.Errorf("no settings watch nothing: %v", got)
	}
}

func TestKeeperTickReturnsASettingsErrorAndRunKeepsTicking(t *testing.T) {
	st := newStore(map[string]any{"watchers": "WTICO_USD"})
	st.stored = make(chan struct{}, 1)
	readErr := errors.New("settings read failed")
	st.err = readErr
	clock := now.Add(5*time.Second - time.Millisecond) // every tick is 1 ms away
	k, p, log := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload([]time.Time{bar(-1)}, now) })
	if err := k.Tick(context.Background()); !errors.Is(err, readErr) || len(p.queries()) != 0 {
		t.Fatalf("Tick returned %v with %d requests, want the settings error and no request", err, len(p.queries()))
	}
	st.err = readErr
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	select {
	case <-st.stored:
	case <-time.After(2 * time.Second):
		t.Fatal("Run made no request on the tick after the failed one")
	}
	cancel()
	<-done
	if n := len(p.queries()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	if !strings.Contains(log.String(), "candle keeper tick failed") {
		t.Errorf("the failed tick was not logged: %s", log)
	}
}

func TestRunStopsDuringTheInterRequestPause(t *testing.T) {
	st := newStore(map[string]any{"watchers": "FIRST,SECOND"})
	st.stored = make(chan struct{}, 1)
	clock := now.Add(5*time.Second - time.Millisecond) // the first tick is 1 ms away
	k, p, _ := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload([]time.Time{bar(-1)}, now) })
	k.Log, k.Pause = slog.New(slog.DiscardHandler), time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	select {
	case <-st.stored:
	case <-time.After(2 * time.Second):
		t.Fatal("the first combo was not stored")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return during the pause")
	}
	if n := len(p.queries()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestPGStoreReadsStoredBars(t *testing.T) { pgStoreReadsStoredBars(t, testutil.DB(t)) }

func pgStoreReadsStoredBars(t *testing.T, pool *sql.DB) {
	s := PGStore{DB: pool}
	ctx := context.Background()
	if _, ok, err := s.Newest(ctx, testInstrument, testGranularity); err != nil || ok {
		t.Fatalf("empty combo: ok %v, err %v", ok, err)
	}
	if vals, err := s.Settings(ctx); err != nil || vals == nil {
		t.Fatalf("settings: %v %v", vals, err)
	}
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	upsert(t, pool, []Candle{{Time: at(0), Complete: true}, {Time: at(5), Complete: true}, {Time: at(10), Complete: true}})
	if got, ok, err := s.Newest(ctx, testInstrument, testGranularity); err != nil || !ok || !got.Equal(at(10)) {
		t.Errorf("newest %v %v %v, want %v", got, ok, err, at(10))
	}
	if got, err := s.Times(ctx, testInstrument, testGranularity, at(5)); err != nil || len(got) != 2 || !got[0].Equal(at(5)) {
		t.Errorf("times from 10:05: %v %v", got, err)
	}
	if got, err := s.Pairs(ctx); err != nil || !slices.Contains(got, testInstrument+"|"+testGranularity) {
		t.Errorf("pairs %v %v", got, err)
	}
}

func TestRecentReturnsTheNewestBarsOldestFirst(t *testing.T) {
	recentReturnsTheNewestBars(t, testutil.DB(t))
}

func recentReturnsTheNewestBars(t *testing.T, pool *sql.DB) {
	at := func(m int) time.Time { return time.Date(2026, 9, 30, 10, m, 0, 0, time.UTC) }
	var cs []Candle
	for m := 0; m < 25; m += 5 {
		cs = append(cs, Candle{Time: at(m), Close: float64(m), Complete: true})
	}
	cs[3].Volume = math.NaN() // Upsert stores a NaN volume as NULL
	upsert(t, pool, cs)
	got, err := Recent(context.Background(), pool, testInstrument, testGranularity, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[0].Time.Equal(at(10)) || !got[2].Time.Equal(at(20)) || got[1].Close != 15 || !got[0].Complete {
		t.Fatalf("recent %+v, want 10:10, 10:15 and 10:20", got)
	}
	if got[1].Volume != 0 {
		t.Fatalf("a NULL volume reads back as 0, got %v", got[1].Volume)
	}
}

func TestPGStorePairsCoverOpenPositions(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	st := queue.NewDB(pool)
	if err := st.UpsertAgent(ctx, queue.Agent{ID: "k1", Name: "k1", Instrument: testInstrument, Granularity: "M5", Runtime: "mock",
		AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Ingest(ctx, queue.IngestInput{IdemKey: fmt.Sprintf("keeper-%d", time.Now().UnixNano()), Instrument: testInstrument, Granularity: "M5",
		Event: "flip", Source: "engine", Trigger: "flip", Payload: json.RawMessage(`{"close":100,"quote":{"last":100},"portfolio":{"halted":false,"positions":[]}}`)}); err != nil {
		t.Fatal(err)
	}
	c, err := st.Claim(ctx, "w", []string{"mock"})
	if err != nil || c == nil {
		t.Fatal("claim", err)
	}
	if _, err := st.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, queue.CompleteInput{Proposal: &domain.Decision{Action: "open", Side: "long", Notional: 1000, Stop: 98}}); err != nil {
		t.Fatal(err)
	}
	want := []string{testInstrument + "|M1", testInstrument + "|M5"}
	has := func(p string) bool {
		got, err := PGStore{DB: pool}.Pairs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(got, p)
	}
	for _, p := range want {
		if !has(p) {
			t.Errorf("an open position adds %s", p)
		}
	}
	if _, err := pool.ExecContext(ctx, `UPDATE shadow_positions SET status = 'closed' WHERE agent_id = 'k1'`); err != nil {
		t.Fatal(err)
	}
	for _, p := range want {
		if has(p) {
			t.Errorf("a closed position with no stored bars adds %s", p)
		}
	}
}
