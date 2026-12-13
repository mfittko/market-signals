package runtime_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
)

const paperSnapshot = `{"instrument":"WTICO/USD","granularity":"M5","asOf":"2026-01-02T03:00:00Z","event":"flip","envelopeVersion":1,"contextStatus":"missing","engineStrategy":{"version":"0f0b251b"}}`

func TestRunDecision(t *testing.T) {
	const open = `{"action":"open","side":"long","notional":200,"stop":95,"target":110,"reasoning":"flip"}`
	target := 110.0
	wantOpen := domain.Decision{Action: "open", Side: "long", Notional: 200, Stop: 95, Target: &target, Reasoning: "flip"}
	for _, c := range []struct {
		name  string
		reply map[string]any
		want  domain.Decision
	}{
		{"open", text(open), wantOpen},
		{"null tool calls", map[string]any{"content": open, "tool_calls": nil}, wantOpen},
		{"empty tool calls", map[string]any{"content": open, "tool_calls": []any{}}, wantOpen},
		{"unnamed tool", map[string]any{"content": open, "tool_calls": []any{map[string]any{}}}, domain.Hold("missing decision")},
		{"non-array tool calls", map[string]any{"content": open, "tool_calls": map[string]any{}}, domain.Hold("missing decision")},
		{"named tool", map[string]any{"content": open, "tool_calls": toolReply("get_snapshot")["tool_calls"]}, domain.Hold("missing decision")},
		{"close", map[string]any{"refusal": nil, "content": `{"action":"close","positionId":42,"reasoning":"exit"}`}, domain.Decision{Action: "close", PositionID: 42, Reasoning: "exit"}},
		{"hold", text(`{"action":"hold","reasoning":"provider error"}`), domain.Hold("provider error")},
		{"refusal", map[string]any{"refusal": "private text", "content": open}, domain.Hold("model refusal")},
		{"malformed refusal", map[string]any{"refusal": true, "content": open}, domain.Hold("malformed decision")},
		{"malformed", text(`{"action":"private text"}`), domain.Hold("malformed decision")},
		{"broken JSON", text(`{"action":}`), domain.Hold("malformed decision")},
		{"object content", map[string]any{"content": map[string]any{"action": "open"}}, domain.Hold("malformed decision")},
		{"absent content", map[string]any{}, domain.Hold("empty model reply")},
		{"null content", map[string]any{"content": nil}, domain.Hold("empty model reply")},
		{"empty", text(""), domain.Hold("empty model reply")},
		{"whitespace", text(" "), domain.Hold("empty model reply")},
		{"missing", toolReply("get_snapshot"), domain.Hold("missing decision")},
		{"wake only", text(`{"action":"tighten_stop","positionId":1,"newStop":100}`), domain.Hold("malformed decision")},
		{"provider", nil, domain.Hold("provider error")},
		{"timeout", nil, domain.Hold("model timeout")},
		{"gateway timeout", nil, domain.Hold("model timeout")},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			var srvURL string
			switch c.name {
			case "provider":
				srvURL = newStub(t, http.StatusBadGateway).URL
			case "timeout", "gateway timeout":
				srvURL = blockingStub(t).URL
			default:
				srv, _ := fakeLLM(t, c.reply)
				srvURL = srv.URL
			}
			gw, _ := gateway(fixed(srvURL), nil)
			timeout := time.Second
			switch c.name {
			case "open":
				gw.HTTP.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
					if _, err := e.st.DB.ExecContext(req.Context(), "UPDATE agents SET name='updated' WHERE id='a1'"); err != nil {
						return nil, err
					}
					return http.DefaultTransport.RoundTrip(req)
				})
			case "timeout":
				timeout = 100 * time.Millisecond
				gw.Source = func(ctx context.Context) (runtime.ProviderConfig, error) {
					if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > timeout {
						t.Error("model call lacks cycle deadline")
					}
					return fixed(srvURL)(ctx)
				}
				gw.Deadline = time.Second
			case "gateway timeout":
				gw.Deadline = 100 * time.Millisecond
			}
			res, err := (&runtime.LLM{GW: gw}).RunDecision(e.ctx, e.st, json.RawMessage(paperSnapshot), "private rules", timeout)
			if err != nil || len(res.Runs) != 1 || !res.NewSnap {
				t.Fatalf("record: %+v, %v", res, err)
			}
			if c.name == "open" {
				var name string
				if err := e.st.DB.QueryRowContext(e.ctx, "SELECT name FROM agents WHERE id='a1'").Scan(&name); err != nil || name != "updated" {
					t.Fatalf("provider-time write: %q, %v", name, err)
				}
			}
			var raw []byte
			var trades int
			var outcome string
			err = e.st.DB.QueryRowContext(e.ctx, `SELECT j.context->'proposal', (SELECT count(*) FROM ledger_trades), j.context->>'outcome'
				FROM ledger_journal j JOIN snapshots s ON s.id=j.context->>'snapshotId'
				JOIN runs r ON r.snapshot_id=s.id JOIN run_events e ON e.run_id=r.id
				WHERE j.action='decision' AND j.idempotency_key=s.idem_key AND j.reason=$1
				AND s.id=$2 AND s.source='engine' AND s.payload->>'event'='flip'
				AND r.id=$3 AND r.status='queued' AND e.kind='queued' AND e.payload->>'snapshotId'=s.id`,
				c.want.Reasoning, res.SnapshotID, res.Runs[0].RunID).Scan(&raw, &trades, &outcome)
			if err != nil {
				t.Fatal(err)
			}
			wantOutcome := "failed"
			if c.want.Action != "hold" || c.name == "hold" {
				wantOutcome = "successful"
			}
			if outcome != wantOutcome {
				t.Fatalf("outcome %q, want %q", outcome, wantOutcome)
			}
			var got domain.Decision
			if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, c.want) || trades != 0 {
				t.Fatalf("proposal %s, want %+v, trades %d: %v", raw, c.want, trades, err)
			}
		})
	}
}

func TestRunDecisionStrategyConflict(t *testing.T) {
	e := newEnv(t)
	srv, calls := fakeLLM(t, text(`{"action":"hold"}`))
	gw, _ := gateway(fixed(srv.URL), nil)
	llm := &runtime.LLM{GW: gw}
	const ref = `,"engineStrategy":{"version":"0f0b251b"}`
	for _, invalid := range []string{"", `,"engineStrategy":null`, `,"engineStrategy":{}`, `,"engineStrategy":{"version":42}`, `,"engineStrategy":{"version":"deadbeef"}`} {
		snap := json.RawMessage(strings.Replace(paperSnapshot, ref, invalid, 1))
		if _, err := llm.RunDecision(e.ctx, e.st, snap, "private rules", time.Second); !errors.Is(err, queue.ErrDigestConflict) || len(*calls) != 0 {
			t.Fatalf("invalid reference %q: %v, calls=%d", invalid, err, len(*calls))
		}
	}
	assertDecisionCounts(t, e, 0)
	for _, fresh := range []bool{true, false} {
		res, err := llm.RunDecision(e.ctx, e.st, json.RawMessage(paperSnapshot), "private rules", time.Second)
		if err != nil || res.NewSnap != fresh || len(*calls) != 1 {
			t.Fatalf("recovery: %+v, %v, calls=%d", res, err, len(*calls))
		}
		assertDecisionCounts(t, e, 1)
	}
}

func TestRunDecisionRejectsInvalidStrategyWithMatchingFingerprint(t *testing.T) {
	for name, strategy := range map[string]string{"empty": "", "blank": " \t\n", "invalid UTF-8": "rules\xff"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			srv, calls := fakeLLM(t, text(`{"action":"hold"}`))
			gw, _ := gateway(fixed(srv.URL), nil)
			sum := sha256.Sum256([]byte(strategy))
			raw := json.RawMessage(strings.Replace(paperSnapshot, "0f0b251b", hex.EncodeToString(sum[:4]), 1))
			if _, err := (&runtime.LLM{GW: gw}).RunDecision(e.ctx, e.st, raw, strategy, time.Second); err == nil || len(*calls) != 0 {
				t.Errorf("invalid strategy: %v, calls=%d", err, len(*calls))
			}
			assertDecisionCounts(t, e, 0)
		})
	}
}

func TestRunDecisionReplaysBeforeCheckingStrategy(t *testing.T) {
	e := newEnv(t)
	raw := json.RawMessage(strings.Replace(paperSnapshot, `,"engineStrategy":{"version":"0f0b251b"}`, "", 1))
	in, err := queue.PreparePaperDecision(raw)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.st.RecordDecision(e.ctx, in.IdemKey, in.Payload, domain.Hold("legacy"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&runtime.LLM{}).RunDecision(e.ctx, e.st, raw, "", time.Second)
	if err != nil || got.NewSnap || got.SnapshotID != first.SnapshotID {
		t.Fatalf("legacy replay: %+v, %v", got, err)
	}
	assertDecisionCounts(t, e, 1)
}

func TestRunDecisionPropagatesFailures(t *testing.T) {
	e := newEnv(t)
	srv, calls := fakeLLM(t, text("private text"))
	gw, _ := gateway(fixed(srv.URL), nil)
	llm := &runtime.LLM{GW: gw}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	gw.Record = func(context.Context, runtime.SpendCall) error { cancel(); return nil }
	if _, err := llm.RunDecision(ctx, e.st, json.RawMessage(paperSnapshot), "private rules", time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation: %v", err)
	}
	if _, err := e.st.DB.ExecContext(e.ctx, `CREATE TRIGGER block BEFORE INSERT ON ledger_journal BEGIN SELECT RAISE(ABORT,'journal blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := llm.RunDecision(e.ctx, e.st, json.RawMessage(paperSnapshot), "private rules", time.Second); err == nil || !strings.Contains(err.Error(), "journal blocked") {
		t.Fatalf("storage failure: %v", err)
	}
	assertDecisionCounts(t, e, 0)
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	bars := []queue.ExpectedPaperBar{{Instrument: "WTICO/USD", Granularity: "M5", AsOf: at, Deadline: at.Add(time.Hour)}}
	if got, err := e.st.DecisionBacklog(e.ctx, bars); err != nil || got.Missing != 1 {
		t.Fatalf("after rollback: %+v, %v", got, err)
	}
	if _, err := e.st.DB.Exec("DROP TRIGGER block"); err != nil {
		t.Fatal(err)
	}
	reopenDecisionDB(t, e)
	if r, err := llm.RunDecision(e.ctx, e.st, json.RawMessage(paperSnapshot), "private rules", time.Second); err != nil || !r.NewSnap || len(*calls) != 3 {
		t.Fatalf("retry: %+v, %v, calls %d", r, err, len(*calls))
	}
	assertDecisionCounts(t, e, 1)
}

func reopenDecisionDB(t *testing.T, e *env) {
	t.Helper()
	var path string
	if err := e.st.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(e.ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	e.st = queue.NewDB(d)
}

func assertDecisionCounts(t *testing.T, e *env, want int) {
	t.Helper()
	for _, table := range []string{"snapshots", "runs", "run_events", "ledger_journal"} {
		var rows int
		if err := e.st.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&rows); err != nil || rows != want {
			t.Fatalf("%s: %d, want %d, %v", table, rows, want, err)
		}
	}
}

func TestRunDecisionIdentity(t *testing.T) {
	e := newEnv(t)
	srv, calls := fakeLLM(t, text("private text"), text(`{"action":"hold","reasoning":"later"}`))
	run := func(snap string) (queue.IngestResult, error) {
		gw, _ := gateway(fixed(srv.URL), nil)
		return (&runtime.LLM{GW: gw}).RunDecision(e.ctx, e.st, json.RawMessage(snap), "private rules", time.Second)
	}
	change := func(from, to string) string { return strings.Replace(paperSnapshot, from, to, 1) }
	for _, bad := range []string{"{}", paperSnapshot + "{}", change(":1,", ":2,"), change("missing", "complete"),
		change("WTICO/USD", " "), change("WTICO/USD", " WTICO/USD"), change("M5", "M0"),
		change("asOf", "time"), change("03:", "25:"), change("00Z", "00+24:00"),
		change("00Z", "00.0000000001Z"),
		change("2026-01-02T03:00:00Z", "9999-12-31T23:59:59-01:00"),
		change("2026-01-02T03:00:00Z", "0000-01-01T00:00:00+01:00")} {
		if _, err := run(bad); err == nil || len(*calls) != 0 {
			t.Fatalf("invalid %s: %v, calls %d", bad, err, len(*calls))
		}
	}
	assertDecisionCounts(t, e, 0)
	first, err := run(paperSnapshot)
	if err != nil || !first.NewSnap || len(first.Runs) != 1 || !first.Runs[0].Created {
		t.Fatalf("first: %+v, %v", first, err)
	}
	first.NewSnap, first.Runs[0].Created = false, false
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	bars := []queue.ExpectedPaperBar{{Instrument: "WTICO/USD", Granularity: "M5", AsOf: at, Deadline: at.Add(time.Hour)}}
	before, err := e.st.DecisionBacklog(e.ctx, bars)
	if err != nil || before.Failed != 1 || before.Rows[0].SnapshotID != first.SnapshotID {
		t.Fatalf("first backlog: %+v, %v", before, err)
	}
	replay := func(snap string, n int) {
		t.Helper()
		if got, err := run(snap); err != nil || !reflect.DeepEqual(got, first) || len(*calls) != n {
			t.Fatalf("replay: %+v, %v, calls %d", got, err, len(*calls))
		}
	}
	replay(change("03:00:00Z", "04:00:00.000+01:00"), 1)
	for _, changed := range []string{change("flip", "other"), change("{", `{"close":1,`)} {
		if _, err := run(changed); !errors.Is(err, queue.ErrDigestConflict) || len(*calls) != 1 {
			t.Fatalf("conflict: %v, calls %d", err, len(*calls))
		}
	}
	if _, err := e.st.DB.Exec("UPDATE agents SET enabled=false"); err != nil {
		t.Fatal(err)
	}
	reopenDecisionDB(t, e)
	replay(paperSnapshot, 1)
	assertDecisionCounts(t, e, 1)
	for i, combo := range []struct{ instrument, gran, snap string }{
		{"WTICO/USD", "M5", change("03:", "04:")},
		{"WTICO/USD", "H1", change("M5", "H1")},
		{"EUR/USD", "M5", change("WTICO/USD", "EUR/USD")},
	} {
		if err := e.st.UpsertAgent(e.ctx, queue.Agent{ID: combo.instrument + combo.gran, Name: "bot",
			Instrument: combo.instrument, Granularity: combo.gran, Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if res, err := run(combo.snap); err != nil || !res.NewSnap || len(*calls) != i+2 {
			t.Fatalf("distinct: %+v, %v, calls %d", res, err, len(*calls))
		}
	}
	replay(paperSnapshot, 4)
	if got, err := e.st.DecisionBacklog(e.ctx, bars); err != nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("later backlog: %+v, %v", got, err)
	}
	bars = append(bars, queue.ExpectedPaperBar{Instrument: "WTICO/USD", Granularity: "M5", AsOf: at.Add(time.Hour), Deadline: at.Add(2 * time.Hour)})
	both, err := e.st.DecisionBacklog(e.ctx, bars)
	if err != nil || both.Successful != 1 || both.Failed != 1 {
		t.Fatalf("both: %+v, %v", both, err)
	}
	reopenDecisionDB(t, e)
	if got, err := run(change("03:", "04:")); err != nil || got.NewSnap || got.SnapshotID != both.Rows[1].SnapshotID {
		t.Fatalf("success replay: %+v, %v", got, err)
	}
	replay(paperSnapshot, 4)
	if got, err := e.st.DecisionBacklog(e.ctx, bars); err != nil || !reflect.DeepEqual(got, both) {
		t.Fatalf("reopened backlog: %+v, %v", got, err)
	}
	assertDecisionCounts(t, e, 4)
	var reason string
	if err := e.st.DB.QueryRow("SELECT reason FROM ledger_journal WHERE context->>'snapshotId'=$1", first.SnapshotID).Scan(&reason); err != nil || reason != "malformed decision" {
		t.Fatalf("reason %q, %v", reason, err)
	}
	if _, err := e.st.DB.Exec("DELETE FROM ledger_journal"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(paperSnapshot); !errors.Is(err, queue.ErrDigestConflict) || len(*calls) != 4 {
		t.Fatalf("unlinked: %v, calls %d", err, len(*calls))
	}
}

func TestRunDecisionConcurrent(t *testing.T) {
	e := newEnv(t)
	srv, _ := fakeLLM(t, text(`{"action":"hold"}`))
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	type result struct {
		res queue.IngestResult
		err error
	}
	start := func(ctx context.Context, snap string) <-chan result {
		gw, _ := gateway(fixed(srv.URL), nil)
		gw.HTTP.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
			return http.DefaultTransport.RoundTrip(req)
		})
		done := make(chan result, 1)
		go func() {
			res, err := (&runtime.LLM{GW: gw}).RunDecision(ctx, queue.NewDB(e.st.DB), json.RawMessage(snap), "private rules", 5*time.Second)
			done <- result{res, err}
		}()
		return done
	}
	owner := start(e.ctx, paperSnapshot)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider never started")
	}
	same := start(e.ctx, paperSnapshot)
	other := start(e.ctx, strings.Replace(paperSnapshot, "flip", "changed", 1))
	ctx, cancel := context.WithTimeout(e.ctx, 100*time.Millisecond)
	defer cancel()
	select {
	case got := <-start(ctx, paperSnapshot):
		if !errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("waiter: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter blocked")
	}
	close(release)
	a, b, c := <-owner, <-same, <-other
	if a.err != nil || !a.res.NewSnap || b.err != nil || b.res.NewSnap || b.res.SnapshotID != a.res.SnapshotID ||
		!errors.Is(c.err, queue.ErrDigestConflict) || calls.Load() != 1 {
		t.Fatalf("owner %+v, same %+v, conflict %+v, calls %d", a, b, c, calls.Load())
	}
	assertDecisionCounts(t, e, 1)
}
