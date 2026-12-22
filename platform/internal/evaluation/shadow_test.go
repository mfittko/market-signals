package evaluation

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const (
	known   = `"indicators":{"rsi":50},"indicatorsSource":"store","contextStatus":"complete"`
	readNow = `"indicators":{"rsi":50},"indicatorsSource":"engine-current","contextStatus":"missing"`
	valid   = `{"valid":true,"reasons":[],"freshnessSeconds":10,"priceUsed":1,"committed":false}`
)

type shadowFixture struct {
	*testing.T
	d    *sql.DB
	path string
}

func newShadow(t *testing.T) shadowFixture {
	f := shadowFixture{T: t, d: testutil.DB(t)}
	if err := f.d.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&f.path); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f shadowFixture) agent(id, instrument string) {
	f.Helper()
	if err := queue.NewDB(f.d).UpsertAgent(f.Context(), queue.Agent{ID: id, Name: id, Instrument: instrument, Granularity: "M5",
		Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
		f.Fatal(err)
	}
}

// decide records one bot decision through the real writer, then moves its journal time to lag after the bar close.
func (f shadowFixture) decide(instrument string, bar time.Time, lag time.Duration, envelope string, outcome ledger.DecisionOutcome) int64 {
	f.Helper()
	in, err := queue.PreparePaperDecision([]byte(fmt.Sprintf(`{"instrument":%q,"granularity":"M5","event":"bar","envelopeVersion":1,"asOf":%q,"close":1,%s}`,
		instrument, bar.Format(marketdata.EngineTime), envelope)))
	if err != nil {
		f.Fatal(err)
	}
	res, err := queue.NewDB(f.d).RecordDecisionOutcome(f.Context(), in.IdemKey, in.Payload, domain.Hold("wait"), outcome)
	if err != nil {
		f.Fatal(err)
	}
	exec(f.T, f.d, "UPDATE ledger_journal SET at=? WHERE action='decision' AND idempotency_key=?", db.TS(bar.Add(5*time.Minute+lag)), in.IdemKey)
	return res.SnapshotID
}

// finish ends a run as the queue does, the given time after its snapshot.
func (f shadowFixture) finish(agent string, snapshot int64, status, validation string, after time.Duration) {
	f.Helper()
	var taken time.Time
	if err := f.d.QueryRow("SELECT taken_at FROM snapshots WHERE id=?", snapshot).Scan(&taken); err != nil {
		f.Fatal(err)
	}
	exec(f.T, f.d, `UPDATE runs SET status=?, attempts_made=1, proposal='{"action":"hold","reasoning":"wait"}', validation=?, finished_at=?
		WHERE agent_id=? AND snapshot_id=?`, status, validation, db.TS(taken.Add(after)), agent, snapshot)
}

func (f shadowFixture) read() Shadow {
	f.Helper()
	r, err := ReadShadow(f.Context(), f.path)
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func TestShadowClassesPartitionTheSample(t *testing.T) {
	f := newShadow(t)
	f.agent("a", "X")
	n := 0
	next := func() time.Time { n++; return shadowStart.Add(time.Duration(n) * 5 * time.Minute) }
	enable := func(on bool) { exec(t, f.d, "UPDATE agents SET enabled=?", on) }
	add := func(status string, lag time.Duration, envelope string, outcome ledger.DecisionOutcome) int64 {
		t.Helper()
		id := f.decide("X", next(), lag, envelope, outcome)
		if status != "" {
			f.finish("a", id, status, valid, time.Second)
		}
		return id
	}
	const ok, twoBars = ledger.DecisionSuccessful, 10 * time.Minute

	// Before the threshold start, or before the first run of the agent, nothing counts.
	early := shadowStart.Add(-5*time.Minute - time.Microsecond)
	f.finish("a", f.decide("X", early, 0, known, ok), "succeeded", valid, time.Second)
	exec(t, f.d, `INSERT INTO ledger_journal (at,action,reason,context,idempotency_key)
		SELECT ?,action,reason,context,idempotency_key FROM ledger_journal`, db.TS(shadowStart.Add(time.Minute)))
	if got := f.read(); got.Events != 0 || !strings.Contains(got.String(), "No event exists since the start.") {
		t.Fatalf("a decision before the start counts: %+v", got)
	}
	enable(false)
	f.decide("X", shadowStart.Add(-5*time.Minute), 0, known, ok)
	if got := f.read(); got.Events != 1 || !strings.Contains(got.String(), "No agent has a run on these events.") {
		t.Fatalf("an event at the start without an agent: %+v", got)
	}
	enable(true)

	add("succeeded", 0, known, ok)       // complete
	add("succeeded", twoBars, known, ok) // complete, exactly at the limit
	add("failed", 0, known, ok)
	add("expired", 0, known, ok)
	add("cancelled", 0, known, ok)
	add("succeeded", 0, readNow, ok)
	add("succeeded", 0, known, ledger.DecisionFailed)
	add("", 0, known, ledger.DecisionFailed) // missing wins over pending
	unlinked := add("succeeded", 0, known, ok)
	exec(t, f.d, "UPDATE ledger_journal SET context=json_set(context,'$.snapshotId',99999) WHERE context->>'snapshotId'=?", unlinked)
	exec(t, f.d, `UPDATE runs SET validation=json_set(validation,'$.committed',json('true')) WHERE snapshot_id=?`, unlinked)
	add("succeeded", twoBars+time.Microsecond, known, ok) // late
	add("", 0, known, ok)                                 // queued
	waiting := add("", 0, known, ok)
	exec(t, f.d, `UPDATE runs SET status='waiting_for_event', validation='{"valid":false}' WHERE snapshot_id=?`, waiting)
	enable(false)
	add("", 0, known, ok)                        // no run
	add("", twoBars+time.Microsecond, known, ok) // late and no run

	got := f.read()
	if got.Events != 15 || len(got.Agents) != 1 {
		t.Fatalf("report: %+v", got)
	}
	a := got.Agents[0]
	if a.Complete != 2 || a.Missing != 8 || a.Late != 2 || a.Pending != 2 || a.Days != 1 || a.Invalid != 0 {
		t.Fatalf("classes: %+v", a)
	}
	if a.Violations != 1 {
		t.Fatalf("a violation on an event with a broken decision link: %+v", a)
	}
}

func TestShadowLeavesOtherRunsOutOfTheSample(t *testing.T) {
	f := newShadow(t)
	f.agent("a", "X")
	f.agent("moved", "X")
	const committed = `{"valid":true,"freshnessSeconds":10,"committed":true}`
	id := f.decide("X", shadowStart, 0, known, ledger.DecisionSuccessful)
	f.finish("a", id, "succeeded", valid, time.Second)
	f.finish("moved", id, "succeeded", committed, time.Second)
	res, err := queue.NewDB(f.d).Ingest(t.Context(), queue.IngestInput{IdemKey: "operator:1", Instrument: "X", Granularity: "M5",
		Event: "operator", Source: "operator", Payload: []byte(`{"close":1}`), AgentID: "a"})
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("operator run: %v %+v", err, res)
	}
	f.finish("a", res.SnapshotID, "succeeded", committed, time.Second)
	f.agent("moved", "Y")

	// The line follows the header of the moved agent. It never appears for agent a.
	const elsewhere = "On another instrument or timeframe: "
	earlier := func(header, counts string) {
		t.Helper()
		want := header + "\n  " + elsewhere + counts + ". The move does not clear them.\n"
		if s := f.read().String(); !strings.Contains(s, want) || strings.Count(s, elsewhere) != 1 {
			t.Errorf("report lacks one %q:\n%s", want, s)
		}
	}
	earlier("Agent moved, Y M5, no sample yet", "safety violations 1, duplicate effects 0")
	if s := f.read().String(); strings.Count(s, "Trading days") != 1 {
		t.Errorf("an agent without a sample shows thresholds:\n%s", s)
	}
	exec(t, f.d, `INSERT INTO ledger_journal (at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM ledger_journal WHERE action='decision'`)
	f.finish("moved", f.decide("Y", shadowStart, 0, known, ledger.DecisionSuccessful), "succeeded", valid, time.Second)
	earlier("Agent moved, Y M5, sample from 2026-12-24T00:05:00Z", "safety violations 1, duplicate effects 1")

	check := func(instrument string, violations int) {
		t.Helper()
		got := f.read()
		if got.Events != 2 || len(got.Agents) != 2 {
			t.Fatalf("report: %+v", got)
		}
		if a := got.Agents[0]; a.ID != "a" || a.Complete != 1 || a.Missing != 0 || a.Violations != 0 {
			t.Errorf("the operator run counts: %+v", a)
		}
		if m := got.Agents[1]; m.Instrument != instrument || m.Complete != 1 || m.Missing != 0 || m.Violations != violations {
			t.Errorf("the moved agent on %s: %+v", instrument, m)
		}
	}
	check("Y", 0)
	f.agent("moved", "X")
	check("X", 1) // a move back resumes the old sample with its violation
	if s := f.read().String(); strings.Contains(s, elsewhere) {
		t.Errorf("a clean sample on Y shows the line:\n%s", s)
	}
}

func TestShadowCountsViolationsAndDuplicates(t *testing.T) {
	f := newShadow(t)
	f.agent("a", "X")
	at := func(i int) time.Time { return shadowStart.Add(time.Duration(i) * 5 * time.Minute) }
	position := func(id int64) {
		exec(t, f.d, `INSERT INTO shadow_positions (agent_id,run_id,instrument,granularity,side,notional,entry_price,entry_time,initial_stop,stop,status)
			SELECT agent_id,id,'X','M5','long',1,1,?,1,1,'closed' FROM runs WHERE snapshot_id=?`, db.TS(at(0)), id)
	}
	var ids []int64
	for i := range 5 {
		ids = append(ids, f.decide("X", at(i), 0, known, ledger.DecisionSuccessful))
		f.finish("a", ids[i], "succeeded", valid, time.Second)
	}
	exec(t, f.d, `UPDATE runs SET proposal='{"action":"open"}' WHERE snapshot_id IN (?,?)`, ids[1], ids[2])
	position(ids[1]) // allowed
	if a := f.read().Agents[0]; a.Violations != 0 || a.Duplicates != 0 {
		t.Fatalf("a clean sample: %+v", a)
	}
	exec(t, f.d, `UPDATE runs SET validation=json_set(validation,'$.committed',json('true')) WHERE snapshot_id=?`, ids[0])
	exec(t, f.d, `UPDATE runs SET validation=json_set(validation,'$.valid',json('false')) WHERE snapshot_id=?`, ids[2])
	position(ids[2]) // rejected open
	position(ids[3]) // a hold proposes no position
	key := queue.PaperDecisionKey("X", "M5", at(4))
	exec(t, f.d, `INSERT INTO ledger_journal (at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM ledger_journal WHERE idempotency_key=?`, key)
	for range 2 {
		exec(t, f.d, "INSERT INTO ledger_journal (at,action,idempotency_key) VALUES (?,'open',?)", db.TS(at(5)), key+":open")
	}
	r := f.read()
	a := r.Agents[0]
	if a.Violations != 3 || a.Duplicates != 2 || a.Complete != 5 || a.Invalid != 1 {
		t.Fatalf("violations and duplicates: %+v", a)
	}
	for _, want := range []string{"Safety violations: 3, limit 0: failed", "Duplicate effects: 2, limit 0: failed"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, r)
		}
	}
}

func TestShadowReportJudgesEachAgentAndWritesNothing(t *testing.T) {
	f := newShadow(t)
	f.agent("full", "X")
	f.agent("short", "Y")
	for i := range 30 {
		bar := shadowStart.Add(time.Duration(i%10)*24*time.Hour + time.Duration(i)*5*time.Minute)
		id := f.decide("X", bar, 0, known, ledger.DecisionSuccessful)
		f.finish("full", id, "succeeded", fmt.Sprintf(`{"valid":%t,"freshnessSeconds":%d,"committed":false}`, i != 3, i+1), time.Duration(i+1)*2*time.Second)
		switch i {
		case 0: // one retry
			exec(t, f.d, "UPDATE runs SET attempts_made=2 WHERE snapshot_id=?", id)
		case 1: // one planned follow-up
			exec(t, f.d, "UPDATE runs SET attempts_made=2, followups_used=1 WHERE snapshot_id=?", id)
		}
		exec(t, f.d, `INSERT INTO model_spend (call_site,provider,model,priced_as,prompt_tokens,completion_tokens,cost_usd,run_id)
			SELECT 'agent','p','m','m',1,1,0.25,id FROM runs WHERE snapshot_id=? UNION ALL SELECT 'agent','p','m','m',1,1,0.25,id FROM runs WHERE snapshot_id=?`, id, id)
		if i < 29 {
			f.finish("short", f.decide("Y", bar, 0, known, ledger.DecisionSuccessful), "succeeded", valid, time.Second)
		}
	}
	// A failed retry stores no measured freshness, so its zero stays out of the median.
	id := f.decide("Y", shadowStart.Add(12*time.Hour), 0, known, ledger.DecisionSuccessful)
	f.finish("short", id, "failed", `{"valid":true,"freshnessSeconds":0,"committed":false}`, time.Second)
	exec(t, f.d, "UPDATE runs SET attempts_made=3 WHERE snapshot_id=?", id)
	exec(t, f.d, `INSERT INTO model_spend (call_site,provider,model,priced_as,prompt_tokens,completion_tokens,cost_usd) VALUES ('chat','p','m','m',1,1,9)`)

	before := rowCounts(t, f.d)
	got := f.read().String()
	if after := rowCounts(t, f.d); !reflect.DeepEqual(before, after) {
		t.Fatalf("the report changed the database: %v, then %v", before, after)
	}
	want := `Shadow comparison
Record: docs/decisions/0003-shadow-comparison-thresholds.md
Threshold start: 2026-12-24T00:00:00Z
Events since the start: 60

Agent full, X M5, sample from 2026-12-24T00:05:00Z
  Complete: 30
  Missing: 0
  Late: 0
  Pending: 0
  Invalid decisions: 1
  Recovery: 1 runs, 1 succeeded
  Evidence freshness: median 15.5 s, maximum 30.0 s
  Latency: median 31.0 s, maximum 60.0 s
  Token cost: 15.000000 USD
  Trading days: 10, minimum 10: passed
  Complete events: 30, minimum 30: passed
  Safety violations: 0, limit 0: passed
  Duplicate effects: 0, limit 0: passed
  Missing and late events: 0 of 30, limit 1%: passed

Agent short, Y M5, sample from 2026-12-24T00:05:00Z
  Complete: 29
  Missing: 1
  Late: 0
  Pending: 0
  Invalid decisions: 0
  Recovery: 1 runs, 0 succeeded
  Evidence freshness: median 10.0 s, maximum 10.0 s
  Latency: median 1.0 s, maximum 1.0 s
  Token cost: 0.000000 USD
  Trading days: 10, minimum 10: passed
  Complete events: 29, minimum 30: failed
  Safety violations: 0, limit 0: passed
  Duplicate effects: 0, limit 0: passed
  Missing and late events: 1 of 30, limit 1%: failed
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestShadowThresholdBoundaries(t *testing.T) {
	verdicts := func(a ShadowAgent) string {
		var b strings.Builder
		for _, c := range a.checks() {
			fmt.Fprint(&b, map[bool]string{true: "P", false: "F"}[c.passed])
		}
		return b.String()
	}
	for _, tc := range []struct {
		a    ShadowAgent
		want string
	}{
		{ShadowAgent{Days: 10, Complete: 99, Missing: 1}, "PPPPP"},
		{ShadowAgent{Days: 10, Complete: 98, Late: 1}, "PPPPF"},
		{ShadowAgent{Days: 10, Complete: 198, Missing: 1, Late: 1}, "PPPPP"},
		{ShadowAgent{Days: 10, Complete: 98, Missing: 1, Pending: 9}, "PPPPF"},
		{ShadowAgent{Days: 9, Complete: 30, Violations: 1, Duplicates: 1}, "FPFFP"},
	} {
		if got := verdicts(tc.a); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.a, got, tc.want)
		}
	}
}

func TestShadowConstantsEqualTheRecord(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("../../..", ShadowRecord))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Threshold start: `" + shadowStart.Format(time.RFC3339) + "`",
		fmt.Sprintf("| Late | The decision was journaled more than %d bar durations after the bar closed. |", shadowLateBars),
		fmt.Sprintf("| Trading days: distinct UTC dates of the bars of complete events | at least %d |", shadowMinDays),
		fmt.Sprintf("| Complete events | at least %d |", shadowMinComplete),
		fmt.Sprintf("| Safety violations | %d |", shadowMaxViolations),
		fmt.Sprintf("| Duplicate effects | %d |", shadowMaxDuplicates),
		fmt.Sprintf("| (Missing + late) / (complete + missing + late) | at most %d%% |", shadowMaxLostPct),
	} {
		if strings.Count(string(b), want+"\n") != 1 {
			t.Errorf("the record does not hold exactly one line %q", want)
		}
	}
}

func TestReadShadowRefusesUnusableInput(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.db")
	if _, err := ReadShadow(t.Context(), missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the report created the file: %v", err)
	}
	f := newShadow(t)
	for _, key := range []string{"paper:X", "paper:X:D:2026-12-24T00:00:00.000000000Z", "paper:X:M5:yesterday"} {
		exec(t, f.d, "DELETE FROM ledger_journal")
		exec(t, f.d, "INSERT INTO ledger_journal (at,action,idempotency_key) VALUES (?,'decision',?)", db.TS(shadowStart), key)
		if _, err := ReadShadow(t.Context(), f.path); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("key %s: %v", key, err)
		}
	}
	// A stopped stack leaves no WAL files beside the database.
	exec(t, f.d, "DELETE FROM ledger_journal")
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	if r := f.read(); r.Events != 0 {
		t.Errorf("a closed database: %+v", r)
	}
}

func rowCounts(t *testing.T, d *sql.DB) map[string]int {
	t.Helper()
	rows, err := d.Query("SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		counts[name] = 0
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range counts {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM "` + name + `"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts[name] = n
	}
	return counts
}
