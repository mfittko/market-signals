package prediction

import (
	"net/http"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestStoredRunsSurviveReopenAndExpire(t *testing.T) {
	ctx, d, q := t.Context(), testutil.DB(t), sample()
	var path string
	if err := d.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r, err := Predict(ctx, transport(func(*http.Request) (*http.Response, error) { return response(200, answer) }), q)
		if err != nil {
			t.Fatal(err)
		}
		if err := save(ctx, d, r); err != nil || r.ID != int64(i+1) {
			t.Fatal(r, err)
		}
		q.Now = q.Now.Add(time.Minute)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	runs, err := List(ctx, d, q.Instrument, q.Granularity, 20, false, q.Now.Add(3*time.Minute))
	if err != nil || len(runs) != 2 || runs[0].ID != 2 || !runs[0].Valid || runs[1].Valid || runs[1].ID != 1 ||
		runs[1].Model == nil || *runs[1].Model != "jev-test" || runs[1].ExpiresAt != "2026-01-01T16:42:30.000Z" {
		t.Fatal(runs, err)
	}
}
