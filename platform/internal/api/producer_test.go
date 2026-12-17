package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

func TestPaperNewsWindow(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	at := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	seedNews(t, d, at, []storedRow{
		{"A", "s", "", "tie B", 0, "https://n.example/b", nil, 0},
		{"A", "s", "p", "tie A", 0, "https://n.example/a", nil, 0},
		{"A", "s", "", "third", time.Hour, "javascript:x", nil, 0},
		{"A", "s", "", "fourth", 2 * time.Hour, "local://four", nil, 0},
		{"A", "s", "", "boundary", 24 * time.Hour, "local://a", nil, 0},
		{"A", "s", "", "sixth", 24 * time.Hour, "local://b", nil, 1},
		{"A", "s", "", "stale", 24*time.Hour + time.Microsecond, "stale", nil, 1},
		{"A", "s", "", "undated", -1, "undated", nil, 1},
		{"B", "s", "", "other", 0, "other", nil, 1},
		{"A", "s", "", "future", 0, "future", nil, 1},
		{"A", "s", "", "late", time.Minute, "late", nil, 1},
	})
	later := db.TS(at.Add(time.Microsecond))
	for _, q := range []string{"UPDATE news SET time=? WHERE title='future'", "UPDATE news SET fetched_at=? WHERE title='late'"} {
		if _, err := d.Exec(q, later); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec("UPDATE news SET summary='excluded', provider=coalesce(provider,'')"); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []any{nil, true, "1", false, "0"} {
		if flag != nil {
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"sentinelSourceFootnotes": flag}, nil); err != nil {
				t.Fatal(err)
			}
		}
		want := []map[string]any{
			{"title": "tie A", "source": "s", "time": "2026-01-03T12:00:00.000Z", "url": "https://n.example/a"},
			{"title": "tie B", "source": "s", "time": "2026-01-03T12:00:00.000Z", "url": "https://n.example/b"},
			{"title": "third", "source": "s", "time": "2026-01-03T11:00:00.000Z"},
			{"title": "fourth", "source": "s", "time": "2026-01-03T10:00:00.000Z"},
			{"title": "boundary", "source": "s", "time": "2026-01-02T12:00:00.000Z"},
		}
		if flag == nil || flag == true || flag == "1" {
			want[0]["provider"] = "p"
		}
		got, err := paperNews(ctx, d, "A", at)
		if err != nil || !sameValue(got, map[string]any{"asOf": want[0]["time"], "escalation": false, "headlines": want}) {
			t.Fatalf("footnotes %v: %v %v", flag, got, err)
		}
	}
	if _, err := d.Exec("DELETE FROM news WHERE title NOT IN ('stale','undated','other')"); err != nil {
		t.Fatal(err)
	}
	if got, err := paperNews(ctx, d, "A", at); err != nil || got != nil {
		t.Fatalf("no eligible headlines: %v %v", got, err)
	}
}

func (r *ruleRig) activateTrend(version int, prompt string) strategy.Active {
	r.t.Helper()
	if _, err := r.st.DB.Exec("UPDATE strategies SET active=false WHERE name='trend'"); err != nil {
		r.t.Fatal(err)
	}
	r.strategy("trend", version, prompt)
	act, ok, err := (strategy.Store{Q: r.st.DB}).ActiveByName(r.ctx, "trend")
	if err != nil || !ok || act.Version != version {
		r.t.Fatalf("activate v%d: %v", version, err)
	}
	return act
}

func TestCapturePaperSnapshotFreezesEventWindowAndStrategy(t *testing.T) {
	ctx := t.Context()
	d := testutil.DB(t)
	st := queue.NewDB(d)
	r := ruleRig{t: t, ctx: ctx, st: st}
	newest := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	cs := storeBars(t, st, 302, newest)
	e := PaperEvent{
		Instrument: "WTICO/USD", Feed: "oanda", Granularity: "M5", Event: "supertrend-flip",
		AsOf: cs[300].Time, AvailableAt: newest, Strategy: r.activateTrend(1, "private rules"), ResolvedAt: time.Now(),
	}
	start := time.Now()
	raw, err := CapturePaperSnapshot(ctx, d, e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	captured, err := time.Parse(time.RFC3339Nano, m["capturedAt"].(string))
	if err != nil || captured.Location() != time.UTC || captured.Before(start) || captured.After(time.Now()) {
		t.Fatalf("capturedAt: %v", m["capturedAt"])
	}
	bars := indicatorBars(cs[1:301])
	last := bars[299]
	chart := chartFields(bars, e.Instrument, e.Granularity)
	want := map[string]any{
		"instrument": e.Instrument, "feed": e.Feed, "granularity": e.Granularity, "event": e.Event,
		"asOf": last.Time, "close": last.Close, "candles": bars[270:], "availableAt": newest, "capturedAt": captured,
		"envelopeVersion": 1, "contextStatus": "complete", "indicators": indicator.Summary(bars),
		"indicatorsSource": "store", "indicatorsAsOf": last.Time,
		"engineStrategy": map[string]any{"name": "trend", "dbVersion": 1, "version": "0f0b251b", "resolvedAt": e.ResolvedAt.UTC().Format(time.RFC3339)},
		// The chart fields shared with storeChart, with the closed-bar quote.
		"quote": map[string]any{"last": last.Close, "provisional": false}, "supertrend": chart.Supertrend, "trend": chart.Trend,
		"axisGate": chart.AxisGate,
	}
	if chart.Supertrend == nil || chart.Trend == nil || chart.AxisGate == nil {
		t.Fatalf("the window gives no chart fields: %+v", chart)
	}
	before, err := queue.PreparePaperDecision(raw)
	if err != nil || !sameValue(m, want) || bytes.Contains(raw, []byte(e.Strategy.Prompt)) {
		t.Fatalf("unexpected paper snapshot: %v", err)
	}
	storeBars(t, st, 1, newest.Add(5*time.Minute))
	e.Strategy = r.activateTrend(2, "new rules")
	after, err := queue.PreparePaperDecision(raw)
	if err != nil || !bytes.Equal(before.Payload, after.Payload) || before.IdemKey != after.IdemKey || before.Digest != after.Digest {
		t.Fatalf("decision changed on retry: %v", err)
	}
}

func TestCapturedEventSurvivesLostAcknowledgement(t *testing.T) {
	r := newRuleRig(t)
	url, calls, _ := countingIndicators(t)
	r.srv.eng = tools.NewEngine(url)
	r.agent("a", "")
	r.agent("b", "")
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-12 * time.Minute)
	storeBars(t, r.st, 30, at)
	e := PaperEvent{Instrument: "WTICO/USD", Feed: "oanda", Granularity: "M5", Event: "flip",
		AsOf: at, AvailableAt: at.Add(5 * time.Minute), Strategy: r.activateTrend(1, "private rules"), ResolvedAt: time.Now()}
	raw, err := CapturePaperSnapshot(t.Context(), r.st.DB, e)
	if err != nil {
		t.Fatal(err)
	}
	in, err := queue.PreparePaperDecision(raw)
	if err != nil {
		t.Fatal(err)
	}
	storeBars(t, r.st, 1, at.Add(5*time.Minute))
	r.activateTrend(2, "second")
	body := `{"idempotencyKey":"` + in.IdemKey + `","instrument":"WTICO/USD","granularity":"M5","event":"flip","payload":` + string(raw) + `}`
	req, err := http.NewRequestWithContext(t.Context(), "POST", r.hs.URL+"/api/v1/events", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer i")
	resp, err := r.hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close() // lose the acknowledgement without reading it
	records := func() string {
		t.Helper()
		var payload, digest, agents, ids string
		err := r.st.DB.QueryRow(`SELECT s.payload, s.digest, group_concat(r.agent_id ORDER BY r.agent_id),
			json_array(s.id,json_group_array(r.id ORDER BY r.id))
			FROM snapshots s JOIN runs r ON r.snapshot_id=s.id
			WHERE s.idem_key=? AND (SELECT count(*) FROM snapshots)=1 GROUP BY s.id`, in.IdemKey).Scan(&payload, &digest, &agents, &ids)
		if err != nil || payload != string(in.Payload) || digest != in.Digest || agents != "a,b" {
			t.Fatalf("unexpected stored capture or runs: %v %s %s", err, digest, agents)
		}
		return ids
	}
	first := records()
	storeBars(t, r.st, 1, at.Add(10*time.Minute))
	r.activateTrend(3, "third")
	if code, replay := postEvent(t, r.hs, in.IdemKey, string(raw)); code != 202 || replay["newSnapshot"] != false || records() != first {
		t.Fatalf("retry changed the decision: %d %v", code, replay)
	}
	changed := strings.Replace(string(raw), "oanda", "other", 1)
	if code, _ := postEvent(t, r.hs, in.IdemKey, changed); code != 409 || records() != first || calls.Load() != 0 {
		t.Fatalf("conflict: %d, engine reads: %d", code, calls.Load())
	}
}

func TestCapturePaperSnapshotRequiresExactBarButAllowsMissingIndicators(t *testing.T) {
	d := testutil.DB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	cs := storeBars(t, queue.NewDB(d), 20, now)
	e := PaperEvent{Instrument: "WTICO/USD", Feed: "oanda", Granularity: "M5", Event: "tick",
		AsOf: cs[0].Time, AvailableAt: cs[1].Time, Strategy: strategy.Active{Name: "s", Version: 1, Prompt: "rules"}, ResolvedAt: now}
	early := e
	early.AvailableAt = e.AvailableAt.Add(-time.Nanosecond)
	if raw, err := CapturePaperSnapshot(t.Context(), d, early); err == nil || raw != nil {
		t.Fatal("accepted availability before the M5 bar closed")
	}
	raw, err := CapturePaperSnapshot(t.Context(), d, e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["contextStatus"] != "missing" || m["indicatorsSource"] != "missing" ||
		m["indicators"] != nil || m["indicatorsAsOf"] != nil || m["close"] != cs[0].Close {
		t.Fatalf("missing indicators: %s", raw)
	}
	if _, err := queue.PreparePaperDecision(raw); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CapturePaperSnapshot(ctx, d, e); !errors.Is(err, context.Canceled) {
		t.Fatalf("store error: %v", err)
	}
	e.AsOf = e.AsOf.Add(time.Nanosecond)
	e.AvailableAt = now
	if raw, err := CapturePaperSnapshot(t.Context(), d, e); err == nil || raw != nil {
		t.Fatal("substituted another bar")
	}
	e.AsOf, e.Granularity = cs[0].Time, "bad"
	if _, err := CapturePaperSnapshot(t.Context(), d, e); err == nil || err.Error() == "missing completed event bar" {
		t.Fatal("invalid granularity")
	}
	e.Granularity, e.Feed = "M5", ""
	if _, err := CapturePaperSnapshot(t.Context(), d, e); err == nil {
		t.Fatal("missing feed")
	}
}
