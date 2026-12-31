package marketdata_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestPGStorePairsCoverOpenPositions(t *testing.T) {
	const testInstrument = "TEST/MARKETDATA"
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
		got, err := marketdata.PGStore{DB: pool}.Pairs(ctx)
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

func TestPGStorePairsListEachStoredPairOnce(t *testing.T) {
	d := testutil.DB(t)
	exec := func(q string) {
		t.Helper()
		if _, err := d.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	check := func(step string, want ...string) {
		t.Helper()
		got, err := marketdata.PGStore{DB: d}.Pairs(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%s: pairs %q, want %q", step, got, want)
		}
	}
	const at, next = `'2026-01-05T10:00:00.000000Z'`, `'2026-01-05T10:05:00.000000Z'`
	check("an empty database")
	exec(`INSERT INTO candles VALUES ('B/USD', 'M5', ` + at + `, 1, 1, 1, 1, 1), ('B/USD', 'M5', ` + next + `, 1, 1, 1, 1, 1)`)
	check("one pair", "B/USD|M5")
	exec(`INSERT INTO candles VALUES ('C/USD', 'M5', ` + at + `, 1, 1, 1, 1, 1), ('A/USD', 'H1', ` + at + `, 1, 1, 1, 1, 1),
		('B/USD', 'M15', ` + at + `, 1, 1, 1, 1, 1), ('B/USD', 'H4', ` + at + `, 1, 1, 1, 1, 1)`)
	stored := []string{"A/USD|H1", "B/USD|H4", "B/USD|M15", "B/USD|M5", "C/USD|M5"}
	check("several pairs", stored...)

	exec(`INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a', 'a', 'C/USD', 'M5', 'mock', '[]');
		INSERT INTO sessions (id, agent_id) VALUES (1, 'a');
		INSERT INTO snapshots (id, idem_key, instrument, granularity, event, source, payload, digest) VALUES (1, 'k', 'C/USD', 'M5', 'flip', 'engine', '{}', 'x');
		INSERT INTO runs (id, agent_id, session_id, snapshot_id, trigger) VALUES (1, 'a', 1, 1, 'flip');
		INSERT INTO shadow_positions (agent_id, run_id, instrument, granularity, side, notional, entry_price, entry_time, initial_stop, stop)
			VALUES ('a', 1, 'C/USD', 'M5', 'long', 1, 1, ` + at + `, 1, 1)`)
	check("an open position", "A/USD|H1", "B/USD|H4", "B/USD|M15", "B/USD|M5", "C/USD|M1", "C/USD|M5")
	exec(`DELETE FROM candles`)
	check("an open position without candles", "C/USD|M1", "C/USD|M5")
}
