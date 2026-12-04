package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

// testPool is the Postgres test database, nil when Postgres is down and not required.
var testPool *pgxpool.Pool

// TestMain connects Postgres for the tests that still need it. Without it only those tests skip; the SQLite tests run.
func TestMain(m *testing.M) {
	ctx := context.Background()
	url, err := testutil.DatabaseURL()
	if err == nil {
		testPool, err = db.Connect(ctx, url)
	}
	switch {
	case err != nil && testutil.Required():
		fmt.Println("FAIL: postgres unavailable and required (CI or MS_REQUIRE_DB=1):", err)
		os.Exit(1)
	case err != nil:
		fmt.Println("SKIP Postgres tests: postgres unavailable (start it with scripts/dev.sh up, see platform/README.md):", err)
	default:
		if err := db.Migrate(ctx, testPool, migrations.FS); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

// fresh returns a Store on the cleared Postgres test database. It skips the test when Postgres is down.
func fresh(t *testing.T) (*Store, context.Context) {
	t.Helper()
	if testPool == nil {
		t.Skip("postgres unavailable")
	}
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `TRUNCATE run_events, attempts, runs, sessions, agents, workers RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	// snapshots are immutable by trigger; clear them by disabling it for the cleanup only
	if _, err := testPool.Exec(ctx, `ALTER TABLE snapshots DISABLE TRIGGER snapshots_no_update; TRUNCATE snapshots RESTART IDENTITY CASCADE; ALTER TABLE snapshots ENABLE TRIGGER snapshots_no_update`); err != nil {
		t.Fatal(err)
	}
	return New(testPool), ctx
}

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
