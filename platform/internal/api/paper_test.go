package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func paperSetup(t *testing.T, fail bool) (*queue.Store, PaperEvent, *runtime.LLM, *atomic.Int32) {
	t.Helper()
	st := queue.NewDB(testutil.DB(t))
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	storeBars(t, st, 3, at.Add(5*time.Minute))
	e := PaperEvent{Instrument: "WTICO/USD", Granularity: "M5", Feed: "oanda", Event: "flip",
		ResolvedAt: at, Strategy: strategy.Active{Name: "trend", Version: 1, Prompt: "private rules"}}
	for _, id := range []string{"a", "b", "disabled"} {
		if err := st.UpsertAgent(t.Context(), queue.Agent{ID: id, Name: id, Instrument: e.Instrument,
			Granularity: e.Granularity, Runtime: "mock", AllowedTools: []string{}, Enabled: id != "disabled"}); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Messages   []struct{ Role, Content string }
			Tools      json.RawMessage
			ToolChoice json.RawMessage `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 ||
			req.Messages[0].Role != "system" || req.Messages[1].Role != "user" ||
			!strings.HasPrefix(req.Messages[1].Content, "strategy (version 0f0b251b):\nprivate rules\n\n"+runtime.Untrusted("portfolio", "{}")) ||
			req.Tools != nil || req.ToolChoice != nil {
			t.Errorf("unexpected paper request: %+v, %v", req, err)
		}
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"action\":\"close\",\"positionId\":42,\"reasoning\":\"exit\"}"}}]}`)
	}))
	t.Cleanup(srv.Close)
	gw := runtime.NewGateway(func(ctx context.Context) (runtime.ProviderConfig, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
			t.Error("model deadline missing")
		}
		return runtime.ProviderConfig{Configured: true, BaseURL: srv.URL, APIKey: "test", Model: "m"}, nil
	}, nil)
	gw.Record = func(context.Context, runtime.SpendCall) error { return nil }
	return st, e, &runtime.LLM{GW: gw}, &calls
}

func paperCounts(t *testing.T, st *queue.Store, n int) {
	t.Helper()
	for table, want := range map[string]int{"snapshots": n, "ledger_journal": n, "runs": 2 * n, "run_events": 2 * n,
		"ledger_positions": 0, "ledger_trades": 0} {
		var got int
		if err := st.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d want %d: %v", table, got, want, err)
		}
	}
}

func TestPaperHookReplay(t *testing.T) {
	for _, action := range []string{"close", "hold"} {
		t.Run(action, func(t *testing.T) {
			st, e, llm, calls := paperSetup(t, action == "hold")
			start := e.ResolvedAt
			e.AvailableAt = start.Add(3 * time.Minute)
			if _, _, err := settings.Write(t.Context(), st.DB, settings.FromAPI,
				map[string]any{"cycleMinutes": map[string]any{"M5": float64(1)}}, nil); err != nil {
				t.Fatal(err)
			}
			tick := func(minute, n int) {
				t.Helper()
				now := start.Add(time.Duration(minute) * time.Minute)
				r := scheduler.Runner{DB: st.DB, Log: slog.Default(), Hooks: []scheduler.Hook{PaperHook(st, llm, e, time.Second)}}
				if err := r.Tick(t.Context(), now); err != nil {
					t.Fatal(err)
				}
				r.Wait()
				var ok bool
				err := st.DB.QueryRow(`SELECT bucket=? AND finished_at IS NOT NULL AND outcome='ok'
					FROM cycle_cursor WHERE granularity='M5'`, scheduler.Bucket(now, 1)).Scan(&ok)
				if err != nil || !ok || calls.Load() != int32(n) {
					t.Fatalf("tick %d: ok=%v calls=%d err=%v", minute, ok, calls.Load(), err)
				}
				paperCounts(t, st, n)
			}
			records := func() string {
				t.Helper()
				var frozen string
				err := st.DB.QueryRow(`SELECT json_array(s.id,s.payload,j.id,json_group_array(json_array(r.id,v.id) ORDER BY r.id))
					FROM snapshots s JOIN ledger_journal j ON j.context->>'snapshotId'=s.id AND j.idempotency_key=s.idem_key
					JOIN runs r ON r.snapshot_id=s.id JOIN run_events v ON v.run_id=r.id
					WHERE j.action='decision' AND j.context->>'$.proposal.action'=? AND j.reason=?
					AND r.status='queued' AND v.kind='queued' AND v.payload->>'snapshotId'=s.id
					AND s.payload->>'asOf'='2026-01-02T11:55:00.000000000Z'
					AND s.payload->>'availableAt'='2026-01-02T12:03:00Z'
					AND s.payload->>'event'='flip' AND s.payload->>'feed'='oanda'
					AND s.payload->>'$.engineStrategy.name'='trend' AND s.payload->>'$.engineStrategy.dbVersion'=1
					AND s.payload->>'$.engineStrategy.version'='0f0b251b'
					GROUP BY s.id,j.id HAVING group_concat(r.agent_id ORDER BY r.agent_id)='a,b'`,
					action, map[string]string{"close": "exit", "hold": "provider error"}[action]).Scan(&frozen)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(frozen, e.Strategy.Prompt) {
					t.Fatal("snapshot includes private prompt")
				}
				return frozen
			}
			tick(0, 1)
			first := records()
			e.ResolvedAt = start.Add(time.Minute)
			e.AvailableAt = start.Add(4 * time.Minute)
			tick(1, 1)
			if records() != first {
				t.Fatal("later bucket changed the decision")
			}
			if _, err := st.DB.Exec("UPDATE cycle_cursor SET finished_at=NULL"); err != nil {
				t.Fatal(err)
			}
			var path string
			if err := st.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
				t.Fatal(err)
			}
			if err := st.DB.Close(); err != nil {
				t.Fatal(err)
			}
			d, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			st = queue.NewDB(d)
			changed := e
			changed.Event = "other"
			cycle := scheduler.Cycle{Granularity: e.Granularity, Start: start.Add(time.Minute)}
			if err := PaperHook(st, llm, changed, time.Second).Run(t.Context(), cycle); !errors.Is(err, queue.ErrDigestConflict) {
				t.Fatalf("restart missed conflict: %v", err)
			}
			tick(1, 1)
			if records() != first {
				t.Fatal("restart changed the decision")
			}
			e.AvailableAt = time.Time{}
			before := time.Now()
			tick(6, 2) // Catch up the 12:05 bucket without a caller observation.
			var raw string
			if err := d.QueryRow(`SELECT payload->>'availableAt' FROM snapshots
				WHERE payload->>'asOf'='2026-01-02T12:00:00.000000000Z'`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			observed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || observed.Before(before) || observed.After(time.Now()) {
				t.Fatalf("catch-up observation: %q, %v", raw, err)
			}
		})
	}
}

func TestPaperHookFailures(t *testing.T) {
	st, e, llm, calls := paperSetup(t, false)
	c := scheduler.Cycle{Granularity: "M5", Start: e.ResolvedAt}
	ctx := t.Context()
	run := func(event PaperEvent) error { return PaperHook(st, llm, event, time.Second).Run(ctx, c) }
	for _, cycle := range []scheduler.Cycle{{Granularity: "H1", Start: c.Start},
		{Granularity: "M5", Start: c.Start.Add(-time.Minute)}, {Granularity: "M5", Start: c.Start.Add(15 * time.Minute)}} {
		if err := PaperHook(st, llm, e, time.Second).Run(ctx, cycle); err != nil {
			t.Fatal(err)
		}
	}
	bad := e
	bad.AvailableAt = c.Start.Add(-time.Second)
	if err := run(bad); err == nil || calls.Load() != 0 {
		t.Fatalf("availability before close: %v calls=%d", err, calls.Load())
	}
	bad = e
	bad.Feed = ""
	if err := run(bad); err == nil || calls.Load() != 0 {
		t.Fatalf("capture: %v calls=%d", err, calls.Load())
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	llm.GW.(*runtime.Gateway).Record = func(context.Context, runtime.SpendCall) error { cancel(); return nil }
	if err := PaperHook(st, llm, e, time.Second).Run(cancelCtx, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	paperCounts(t, st, 0)
	if _, err := st.DB.Exec(`CREATE TRIGGER block BEFORE INSERT ON ledger_journal BEGIN SELECT RAISE(ABORT,'journal blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := run(e); err == nil || !strings.Contains(err.Error(), "journal blocked") {
		t.Fatalf("storage: %v", err)
	}
	paperCounts(t, st, 0)
	if _, err := st.DB.Exec("DROP TRIGGER block"); err != nil {
		t.Fatal(err)
	}
	if err := run(e); err != nil || calls.Load() != 3 {
		t.Fatalf("retry: %v calls=%d", err, calls.Load())
	}
	for name, change := range map[string]func(*PaperEvent){
		"feed":    func(p *PaperEvent) { p.Feed = "other" },
		"event":   func(p *PaperEvent) { p.Event = "other" },
		"name":    func(p *PaperEvent) { p.Strategy.Name = "other" },
		"version": func(p *PaperEvent) { p.Strategy.Version++ },
		"prompt":  func(p *PaperEvent) { p.Strategy.Prompt += "!" },
	} {
		changed := e
		change(&changed)
		if err := run(changed); !errors.Is(err, queue.ErrDigestConflict) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := run(e); err != nil || calls.Load() != 3 {
		t.Fatalf("restore: %v calls=%d", err, calls.Load())
	}
	paperCounts(t, st, 1)
	// Simulate damaged rows only on this disposable database.
	st.DB.SetMaxOpenConns(1)
	for _, damage := range []string{
		"UPDATE snapshots SET digest='wrong'",
		"UPDATE snapshots SET payload='[]'",
		"UPDATE snapshots SET payload=json_set(payload,'$.asOf','2026-01-02T11:50:00Z')",
		"DELETE FROM ledger_journal",
	} {
		if _, err := st.DB.Exec("SAVEPOINT damage; DROP TRIGGER snapshots_no_update; " + damage); err != nil {
			t.Fatal(err)
		}
		if err := run(e); !errors.Is(err, queue.ErrDigestConflict) || calls.Load() != 3 {
			t.Fatalf("%s: %v calls=%d", damage, err, calls.Load())
		}
		if _, err := st.DB.Exec("ROLLBACK TO damage; RELEASE damage"); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(e); err != nil || calls.Load() != 3 {
		t.Fatalf("repair: %v calls=%d", err, calls.Load())
	}
	paperCounts(t, st, 1)
}

func TestPaperHookReadErrors(t *testing.T) {
	st, e, llm, calls := paperSetup(t, false)
	run := func(ctx context.Context) error {
		return PaperHook(st, llm, e, time.Second).Run(ctx, scheduler.Cycle{Granularity: e.Granularity, Start: e.ResolvedAt})
	}
	e.Granularity = "M0"
	if err := run(t.Context()); err == nil {
		t.Fatal("invalid granularity")
	}
	e.Granularity = "M5"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("read: %v", err)
	}
	if _, err := st.DB.Exec("ALTER TABLE snapshots RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context()); err == nil || !strings.Contains(err.Error(), "snapshots") || calls.Load() != 0 {
		t.Fatalf("lookup: %v calls=%d", err, calls.Load())
	}
}
