package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/runtime"
)

const paperSnapshot = `{"instrument":"WTICO/USD","granularity":"M5","event":"flip","envelopeVersion":1,"contextStatus":"missing"}`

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
		{"hold", text(`{"action":"hold","reasoning":"wait"}`), domain.Hold("wait")},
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
			res, err := (&runtime.LLM{GW: gw}).RunDecision(e.ctx, e.st, "bar", json.RawMessage(paperSnapshot), timeout)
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
			err = e.st.DB.QueryRowContext(e.ctx, `SELECT j.context->'proposal', (SELECT count(*) FROM ledger_trades)
				FROM ledger_journal j JOIN snapshots s ON s.id=j.context->>'snapshotId'
				JOIN runs r ON r.snapshot_id=s.id JOIN run_events e ON e.run_id=r.id
				WHERE j.action='decision' AND j.idempotency_key='bar' AND j.reason=$1
				AND s.id=$2 AND s.source='engine' AND s.payload->>'event'='flip'
				AND r.id=$3 AND r.status='queued' AND e.kind='queued' AND e.payload->>'snapshotId'=s.id`,
				c.want.Reasoning, res.SnapshotID, res.Runs[0].RunID).Scan(&raw, &trades)
			if err != nil {
				t.Fatal(err)
			}
			var got domain.Decision
			if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, c.want) || trades != 0 {
				t.Fatalf("proposal %s, want %+v, trades %d: %v", raw, c.want, trades, err)
			}
		})
	}
}

func TestRunDecisionPropagatesFailures(t *testing.T) {
	e := newEnv(t)
	srv, _ := fakeLLM(t, text("private text"))
	gw, _ := gateway(fixed(srv.URL), nil)
	llm := &runtime.LLM{GW: gw}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	gw.Record = func(context.Context, runtime.SpendCall) error { cancel(); return nil }
	if _, err := llm.RunDecision(ctx, e.st, "bar", json.RawMessage(paperSnapshot), time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation: %v", err)
	}
	if _, err := e.st.DB.ExecContext(e.ctx, `CREATE TRIGGER block BEFORE INSERT ON ledger_journal BEGIN SELECT RAISE(ABORT,'journal blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := llm.RunDecision(e.ctx, e.st, "bar", json.RawMessage(paperSnapshot), time.Second); err == nil || !strings.Contains(err.Error(), "journal blocked") {
		t.Fatalf("storage failure: %v", err)
	}
	var rows int
	if err := e.st.DB.QueryRowContext(e.ctx, `SELECT (SELECT count(*) FROM snapshots)+(SELECT count(*) FROM runs)+
		(SELECT count(*) FROM run_events)+(SELECT count(*) FROM ledger_journal)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("partial records: %d, %v", rows, err)
	}
}
