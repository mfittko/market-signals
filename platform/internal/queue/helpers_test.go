package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// lite returns a Store on a fresh, migrated SQLite database.
func lite(t *testing.T) (*Store, context.Context) {
	t.Helper()
	return NewDB(testutil.DB(t)), context.Background()
}

// exec runs portable SQL through the store's database/sql handle.
func exec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

// ago is the stored form of the time d before now; a negative d is in the future.
func ago(d time.Duration) string { return db.TS(time.Now().Add(-d)) }

func agent(id string, tools ...string) Agent {
	if len(tools) == 0 {
		tools = []string{"get_snapshot", "get_portfolio"}
	}
	return Agent{ID: id, Name: id, Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: tools, Enabled: true}
}

var seq int

func payload() json.RawMessage {
	return json.RawMessage(`{"close":100,"quote":{"last":100},"portfolio":{"halted":false,"positions":[{"id":7,"instrument":"WTICO/USD"}]}}`)
}

func ingest(t *testing.T, s *Store, ctx context.Context) IngestResult {
	t.Helper()
	seq++
	r, err := s.Ingest(ctx, IngestInput{IdemKey: fmt.Sprintf("k-%d-%d", time.Now().UnixNano(), seq), Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: payload()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func claim(t *testing.T, s *Store, ctx context.Context, worker string) *Claim {
	t.Helper()
	c, err := s.Claim(ctx, worker, []string{"mock"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func expireLease(t *testing.T, s *Store, attemptID int64) {
	t.Helper()
	exec(t, s, `UPDATE attempts SET lease_expires_at=$2 WHERE id=$1`, attemptID, ago(time.Second))
}

func hold() *domain.Decision { d := domain.Hold("test"); return &d }

func runStatus(t *testing.T, s *Store, id int64) (status string, proposal *string) {
	t.Helper()
	if err := s.DB.QueryRowContext(context.Background(), `SELECT status, proposal FROM runs WHERE id=$1`, id).Scan(&status, &proposal); err != nil {
		t.Fatal(err)
	}
	return
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
