package queue

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

func expectedBar(i int) ExpectedPaperBar {
	at := time.Date(2026, 1, 2, 3, i*5, 0, 0, time.UTC)
	return ExpectedPaperBar{"WTICO/USD", "M5", at, at.Add(5 * time.Minute)}
}

func TestDecisionBacklog(t *testing.T) {
	s, ctx := lite(t)
	for _, id := range []string{"a", "b"} {
		must(t, s.UpsertAgent(ctx, agent(id)))
	}
	bars := []ExpectedPaperBar{expectedBar(2), expectedBar(1), expectedBar(0), expectedBar(3), expectedBar(4)}
	offset := time.FixedZone("east", 3600)
	dup := bars[0]
	dup.AsOf, dup.Deadline = dup.AsOf.In(offset), dup.Deadline.In(offset)
	bars = append(bars, dup)
	delays := []time.Duration{-time.Second, time.Microsecond, time.Minute, 0, 0}
	ids := make([]int64, len(bars))
	for i, d := range []domain.Decision{
		{Action: "open", Side: "long", Notional: 100, Stop: 95},
		{Action: "close", PositionID: 1}, domain.Hold("provider error"), {}, domain.Hold("legacy"),
	} {
		if d.Action == "" {
			continue
		}
		b := bars[i]
		key := PaperDecisionKey(b.Instrument, b.Granularity, b.AsOf)
		snap := json.RawMessage(strings.Replace(decisionSnapshot, "{", `{"asOf":"`+b.AsOf.Format(paperTime)+`",`, 1))
		outcome := ledger.DecisionSuccessful
		if i == 2 {
			outcome = ledger.DecisionFailed
		}
		res, err := s.RecordDecisionOutcome(ctx, key, snap, d, outcome)
		must(t, err)
		ids[i] = res.SnapshotID
		exec(t, s, "UPDATE ledger_journal SET at=$1 WHERE idempotency_key=$2", db.TS(b.Deadline.Add(delays[i])), key)
		if i != 2 {
			exec(t, s, "UPDATE ledger_journal SET context=json_remove(context,'$.outcome') WHERE idempotency_key=$1", key)
			_, err = s.RecordDecision(ctx, key, snap, d)
			must(t, err)
		} else if _, err := s.RecordDecision(ctx, key, snap, d); err == nil {
			t.Fatal("changed outcome replayed")
		}
	}
	exec(t, s, "UPDATE runs SET status='failed'")
	if got, err := s.DecisionBacklog(ctx, nil); err != nil || got.Expected != 0 || len(got.Rows) != 0 {
		t.Fatalf("empty: %+v, %v", got, err)
	}
	got, err := s.DecisionBacklog(ctx, bars)
	must(t, err)
	if got.Expected != 5 || got.Successful != 2 || got.Failed != 1 || got.Unknown != 1 || got.Missing != 1 || got.Late != 2 || len(got.Rows) != 5 {
		t.Fatalf("coverage: %+v", got)
	}
	for i, want := range []string{"successful", "successful", "failed", "missing", "unknown"} {
		r := got.Rows[i]
		if r.ExpectedPaperBar != bars[i] || string(r.Outcome) != want || r.SnapshotID != ids[i] {
			t.Fatalf("row %d: %+v", i, r)
		}
		if want == "missing" {
			if r.JournalAt != nil || r.Delay != nil {
				t.Fatalf("missing with time: %+v", r)
			}
		} else if r.Delay == nil || *r.Delay != delays[i] || r.JournalAt == nil || !r.JournalAt.Equal(bars[i].Deadline.Add(delays[i])) {
			t.Fatalf("row %d: %+v", i, r)
		}
	}
}

func TestDecisionBacklogInvalid(t *testing.T) {
	s, ctx := lite(t)
	b := expectedBar(0)
	for _, bad := range []ExpectedPaperBar{
		{"", "M5", b.AsOf, b.Deadline}, {" x", "M5", b.AsOf, b.Deadline},
		{"x", "M0", b.AsOf, b.Deadline}, {"x", "M5", time.Time{}, b.Deadline},
		{"x", "M5", b.AsOf, time.Time{}}, {"x", "M5", b.AsOf, b.Deadline.Add(-1)},
		{b.Instrument, b.Granularity, b.AsOf, b.Deadline.Add(1)},
	} {
		if _, err := s.DecisionBacklog(ctx, []ExpectedPaperBar{b, bad}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	must(t, s.UpsertAgent(ctx, agent("a")))
	key := PaperDecisionKey(b.Instrument, b.Granularity, b.AsOf)
	snap := json.RawMessage(decisionSnapshot)
	for _, outcome := range []ledger.DecisionOutcome{"unknown", ledger.DecisionFailed} {
		if _, err := s.RecordDecisionOutcome(ctx, key, snap, domain.Decision{Action: "close", PositionID: 1}, outcome); err == nil {
			t.Errorf("accepted close %q", outcome)
		}
	}
	_, err := s.RecordDecision(ctx, key, snap, domain.Hold("ok"))
	must(t, err)
	bars := []ExpectedPaperBar{expectedBar(1), b}
	checkError := func() {
		t.Helper()
		if got, err := s.DecisionBacklog(ctx, bars); err == nil || !reflect.DeepEqual(got, DecisionBacklog{}) {
			t.Fatalf("partial coverage: %+v, %v", got, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.DecisionBacklog(canceled, bars); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	exec(t, s, "CREATE TABLE saved AS SELECT * FROM ledger_journal")
	for _, q := range []string{
		"UPDATE ledger_journal SET context=json_set(context,'$.snapshotId',99)",
		"UPDATE ledger_journal SET context=json_set(context,'$.snapshotId',json('true'))",
		`UPDATE ledger_journal SET context='{"outcome":"failed",' || substr(context,2)`,
		"UPDATE ledger_journal SET context=json_set(context,'$.outcome','unknown')",
		"UPDATE ledger_journal SET context=json_set(context,'$.outcome',null)",
		"UPDATE ledger_journal SET context=json_set(context,'$.proposal.action','open','$.outcome','failed')",
		"UPDATE ledger_journal SET context=json_set(context,'$.proposal.action','bogus')",
		"UPDATE ledger_journal SET at='2026-99-99T00:00:00.000000Z'",
		"UPDATE ledger_journal SET at='9999-12-31T23:59:59.000000Z'",
		"INSERT INTO ledger_journal(at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM saved",
		"DELETE FROM ledger_journal",
	} {
		t.Log(q)
		exec(t, s, q)
		checkError()
		exec(t, s, "DELETE FROM ledger_journal")
		exec(t, s, "INSERT INTO ledger_journal SELECT * FROM saved")
	}
	if got, err := s.DecisionBacklog(ctx, bars); err != nil || got.Successful != 1 {
		t.Fatalf("recovery: %+v, %v", got, err)
	}
	exec(t, s, "UPDATE ledger_journal SET idempotency_key=$1", PaperDecisionKey(b.Instrument, b.Granularity, bars[0].AsOf))
	checkError()
	exec(t, s, "DROP TABLE ledger_journal")
	checkError()
}
