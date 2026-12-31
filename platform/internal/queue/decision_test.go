package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

const decisionSnapshot = `{"instrument":"WTICO/USD","granularity":"M5","event":"flip","envelopeVersion":1,"contextStatus":"missing"}`

func TestLookupDecisionOriginalTargets(t *testing.T) {
	s, ctx := lite(t)
	for _, id := range []string{"a", "b"} {
		must(t, s.UpsertAgent(ctx, agent(id)))
	}
	in, err := PreparePaperDecision(json.RawMessage(strings.Replace(decisionSnapshot, "{", `{"asOf":"2026-01-02T03:00:00.123000Z",`, 1)))
	must(t, err)
	if !strings.Contains(string(in.Payload), `"asOf":"2026-01-02T03:00:00.123000000Z"`) {
		t.Fatalf("expected fixed-width engine time in %s", in.Payload)
	}
	want, err := s.RecordDecision(ctx, in.IdemKey, in.Payload, domain.Hold("wait"))
	must(t, err)
	exec(t, s, "UPDATE agents SET enabled=false")
	must(t, s.UpsertAgent(ctx, agent("c")))
	want.NewSnap = false
	for i := range want.Runs {
		want.Runs[i].Created = false
	}
	got, err := s.LookupDecision(ctx, in)
	must(t, err)
	if len(got.Runs) != 2 || !reflect.DeepEqual(got, want) || count(t, s, "SELECT count(*) FROM run_events") != 2 {
		t.Fatalf("replay %+v, want %+v", got, want)
	}
	exec(t, s, "DELETE FROM run_events")
	exec(t, s, "DELETE FROM runs")
	if got, err := s.LookupDecision(ctx, in); err != nil || got.SnapshotID != want.SnapshotID || len(got.Runs) != 0 {
		t.Fatalf("a run-less decision: %+v %v", got, err)
	}
	must(t, s.DB.Close())
	if _, err := s.LookupDecision(ctx, in); err == nil {
		t.Fatal("lookup failure treated as a miss")
	}
}

func TestRecordDecision(t *testing.T) {
	s, ctx := lite(t)
	exec(t, s, `INSERT INTO ledger_account(id,starting_balance,cash) VALUES(1,1000,900)`)
	exec(t, s, `INSERT INTO bot_journal(source_key,at,action) VALUES('import',$1,'hold')`, ago(0))
	off, other := agent("off"), agent("other")
	off.Enabled, other.Granularity = false, "M1"
	for _, a := range []Agent{agent("a"), agent("b"), off, other} {
		must(t, s.UpsertAgent(ctx, a))
	}
	snap := json.RawMessage(strings.Replace(decisionSnapshot, `"missing"`, `"complete","indicators":{"rsi":55}`, 1))
	d := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 95, Reasoning: "flip"}
	first, err := s.RecordDecision(ctx, "bar", snap, d)
	must(t, err)
	if !first.NewSnap || len(first.Runs) != 2 || first.Runs[0].AgentID != "a" || first.Runs[1].AgentID != "b" {
		t.Fatalf("wrong fan-out: %+v", first)
	}
	for i, r := range first.Runs {
		if !r.Created || count(t, s, `SELECT count(*) FROM runs r JOIN run_events e ON e.run_id=r.id
			JOIN snapshots s ON s.id=r.snapshot_id WHERE r.id=$1 AND r.agent_id=$2 AND s.id=$3
			AND s.payload->>'envelopeVersion'=1 AND s.payload->>'contextStatus'='complete' AND s.payload->>'indicators'->>'rsi'=55
			AND s.source='engine' AND r.status='queued' AND e.kind='queued' AND e.payload->>'snapshotId'=s.id`,
			r.RunID, r.AgentID, first.SnapshotID) != 1 {
			t.Fatalf("missing queued event for %+v", r)
		}
		first.Runs[i].Created = false
	}
	first.NewSnap = false
	off.Enabled = true
	must(t, s.UpsertAgent(ctx, off))
	exec(t, s, `UPDATE agents SET enabled=false WHERE id='a'`)
	replay, err := s.RecordDecision(ctx, "bar", snap, d)
	must(t, err)
	if !reflect.DeepEqual(replay, first) {
		t.Fatalf("replay %+v, want %+v", replay, first)
	}
	changed := d
	changed.Stop++
	if _, err := s.RecordDecision(ctx, "bar", snap, changed); err == nil {
		t.Fatal("accepted changed proposal")
	}
	if _, err := s.RecordDecision(ctx, "bar", json.RawMessage(decisionSnapshot), d); !errors.Is(err, ErrDigestConflict) {
		t.Fatalf("changed snapshot: %v", err)
	}
	var detail struct {
		SnapshotID int64
		Proposal   domain.Decision
	}
	var raw []byte
	must(t, s.DB.QueryRowContext(ctx, `SELECT context FROM ledger_journal WHERE action='decision'
		AND idempotency_key='bar' AND reason=$1 AND position_id IS NULL`, d.Reasoning).Scan(&raw))
	must(t, json.Unmarshal(raw, &detail))
	if detail.SnapshotID != first.SnapshotID || !reflect.DeepEqual(detail.Proposal, d) {
		t.Fatalf("wrong journal: %s", raw)
	}
	for q, want := range map[string]int{
		"SELECT count(*) FROM snapshots":      1,
		"SELECT count(*) FROM runs":           2,
		"SELECT count(*) FROM run_events":     2,
		"SELECT count(*) FROM ledger_journal": 1,

		"SELECT count(*) FROM ledger_account WHERE starting_balance=1000 AND cash=900 AND NOT halted": 1,
		"SELECT count(*) FROM ledger_positions":                                                       0,
		"SELECT count(*) FROM ledger_trades":                                                          0,
		"SELECT count(*) FROM bot_journal WHERE source_key='import' AND action='hold'":                1,
		"SELECT count(*) FROM bot_journal":                                                            1,
	} {
		if got := count(t, s, q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
}

func TestRecordDecisionStoresValidatedSnapshot(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a")))
	snap := strings.Replace(decisionSnapshot, "{", `{"late":true,"late":false,"instrument":"other","close":1.5,"barId":9007199254740993,`, 1)
	res, err := s.RecordDecision(ctx, "bar", json.RawMessage(snap), domain.Hold("wait"))
	must(t, err)
	if count(t, s, `SELECT count(*) FROM snapshots WHERE id=$1 AND payload->>'late'=0
		AND payload->>'instrument'=instrument AND payload->>'barId'=9007199254740993`, res.SnapshotID) != 1 {
		t.Fatal("SQLite did not see the validated snapshot")
	}
	changed := strings.Replace(snap, "9007199254740993", "9007199254740992", 1)
	if _, err := s.RecordDecision(ctx, "bar", json.RawMessage(changed), domain.Hold("wait")); !errors.Is(err, ErrDigestConflict) {
		t.Fatalf("changed bar ID: %v", err)
	}
}

func TestRecordDecisionWithoutMonitorWake(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a")))
	for _, snap := range []string{decisionSnapshot, strings.Replace(decisionSnapshot, "{", `{"wake":null,`, 1)} {
		res, err := s.RecordDecision(ctx, snap, json.RawMessage(snap), domain.Hold("wait"))
		must(t, err)
		if !res.NewSnap || len(res.Runs) != 1 {
			t.Fatalf("expected one engine run for %s, got %+v", snap, res)
		}
	}
}

func TestRecordDecisionRejectsUnsafeSnapshots(t *testing.T) {
	for _, field := range []string{`"close":1e400`, `"strategy":{"prompt":"override"}`, `"strategy":null`, `"wake":{"positionId":7}`} {
		t.Run(field, func(t *testing.T) {
			s, ctx := lite(t)
			must(t, s.UpsertAgent(ctx, agent("a")))
			snap := strings.Replace(decisionSnapshot, "{", "{"+field+",", 1)
			if _, err := s.RecordDecision(ctx, "bar", json.RawMessage(snap), domain.Hold("wait")); err == nil {
				t.Error("accepted unsafe snapshot")
			}
			for _, table := range []string{"snapshots", "runs", "run_events", "ledger_journal"} {
				if count(t, s, "SELECT count(*) FROM "+table) != 0 {
					t.Errorf("partial write in %s", table)
				}
			}
		})
	}
}

func TestRecordDecisionRollback(t *testing.T) {
	s, ctx := lite(t)
	snap, d := json.RawMessage(decisionSnapshot), domain.Hold("wait")
	must(t, s.UpsertAgent(ctx, agent("a")))
	for _, bad := range []string{"{", "null", "{}", decisionSnapshot + "{}", strings.Replace(decisionSnapshot, ":1", ":2", 1),
		strings.Replace(decisionSnapshot, "{", `{"late":true,`, 1),
		strings.Replace(decisionSnapshot, "missing", "complete", 1), strings.Replace(decisionSnapshot, "flip", "", 1)} {
		if _, err := s.RecordDecision(ctx, "bar", json.RawMessage(bad), d); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := s.RecordDecision(ctx, "", snap, d); err == nil {
		t.Fatal("accepted empty key")
	}
	if _, err := s.RecordDecision(ctx, "bar", json.RawMessage(strings.Repeat("[", MaxSnapshotBytes+1)), d); !errors.Is(err, ErrSnapshotTooLarge) {
		t.Fatalf("oversize: %v", err)
	}
	for _, bad := range []domain.Decision{{Action: "open"}, {Action: "set_tripwires", PositionID: 1}} {
		if _, err := s.RecordDecision(ctx, "bar", snap, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	exec(t, s, `CREATE TRIGGER fail_decision BEFORE INSERT ON ledger_journal
		WHEN EXISTS (SELECT 1 FROM run_events WHERE kind='queued')
		BEGIN SELECT RAISE(ABORT, 'journal failed'); END`)
	if _, err := s.RecordDecision(ctx, "bar", snap, d); err == nil || !strings.Contains(err.Error(), "journal failed") {
		t.Fatalf("expected journal failure after enqueue, got %v", err)
	}
	for _, table := range []string{"snapshots", "runs", "run_events", "ledger_journal"} {
		if count(t, s, "SELECT count(*) FROM "+table) != 0 {
			t.Errorf("partial write in %s", table)
		}
	}
}

// A paper decision needs no queue agent; an enabled agent still gets exactly one run.
func TestPaperDecisionWithoutAgent(t *testing.T) {
	for _, agents := range []int{0, 1} {
		t.Run(fmt.Sprint(agents, " agents"), func(t *testing.T) {
			s, ctx := lite(t)
			if agents == 1 {
				must(t, s.UpsertAgent(ctx, agent("bot")))
			}
			must(t, ledger.Seed(ctx, s.DB, 1000, bookingStart))
			watch(t, s, "WTICO/USD|M5")
			at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
			must(t, book(t, s, at))
			var raw []byte
			must(t, s.DB.QueryRow("SELECT payload FROM snapshots").Scan(&raw))
			in, err := PreparePaperDecision(raw)
			must(t, err)
			res, err := s.LookupDecision(ctx, in)
			if err != nil || res.SnapshotID == 0 || len(res.Runs) != agents {
				t.Fatalf("lookup: %+v %v", res, err)
			}
			for q, want := range map[string]int{
				"SELECT count(*) FROM ledger_journal WHERE action='decision'":   1,
				"SELECT count(*) FROM runs":                                     agents,
				"SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL": 1,
			} {
				if got := count(t, s, q); got != want {
					t.Errorf("%s = %d, want %d", q, got, want)
				}
			}
		})
	}
}

func TestRecordDecisionRefusesUnrelatedSnapshot(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a")))
	in := IngestInput{IdemKey: "bar", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: json.RawMessage(decisionSnapshot)}
	_, err := s.Ingest(ctx, in)
	must(t, err)
	if _, err := s.RecordDecision(ctx, in.IdemKey, in.Payload, domain.Hold("wait")); err == nil || count(t, s, "SELECT count(*) FROM ledger_journal") != 0 {
		t.Fatal("adopted an unrelated snapshot")
	}
}
