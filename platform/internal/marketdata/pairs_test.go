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
