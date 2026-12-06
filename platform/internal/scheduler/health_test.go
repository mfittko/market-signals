package scheduler

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestHealthReadsOnlyServedGranularities(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": "A|M1",
		"cycleMinutes": map[string]any{"M1": 2.0}}, nil); err != nil {
		t.Fatal(err)
	}
	seed(t, d, "M1", 1, Bucket(tick(k), 1), false)
	seed(t, d, "M5", 5, k, true) // left from before M5 left the watchers

	got, err := Health(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	want := []CycleState{{Granularity: "M1", Minutes: 1, Cadence: 2, StartedAt: time.Unix(Bucket(tick(k), 1)*60, 0).UTC()}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("states %+v, want %+v", got, want)
	}
}

func TestHealthReportsTheLastOutcome(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	seed(t, d, "M5", 5, k, true)
	if _, err := d.Exec(`UPDATE cycle_cursor SET outcome = 'hook_error', detail = 'fail,crash'`); err != nil {
		t.Fatal(err)
	}
	got, err := Health(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Granularity != "M5" || !got[0].Finished || got[0].Outcome != "hook_error" || got[0].Detail != "fail,crash" {
		t.Fatalf("states %+v, want M5 finished with hook_error fail,crash", got)
	}
}

func TestHealthReturnsTheReadError(t *testing.T) {
	d := testutil.DB(t)
	seed(t, d, "M5", 5, k, true)
	if _, err := d.Exec(`UPDATE cycle_cursor SET minutes = 'x'`); err != nil {
		t.Fatal(err)
	}
	if got, err := Health(context.Background(), d); err == nil || got != nil {
		t.Fatalf("states %+v, err %v, want no states and an error", got, err)
	}
}
