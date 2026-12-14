package queue

import (
	"bytes"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

func TestShadowDifferences(t *testing.T) {
	books := []*Store{bookingStore(t), bookingStore(t)}
	for i, s := range books {
		must(t, book(t, s, recordBar(t, s, 0, 100+i, 98, bookingOpen, ledger.DecisionSuccessful)))
		var path string
		must(t, s.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
		s = reopenBook(t, s) // Closing the last connection checkpoints the WAL.
		before, err := os.ReadFile(path)
		must(t, err)
		defer func() {
			s = reopenBook(t, s)
			after, err := os.ReadFile(path)
			must(t, err)
			if !bytes.Equal(before, after) {
				t.Errorf("book %d changed", i)
			}
			var sent haltStub
			dispatch := alert.Dispatcher{DB: s.DB, Adapters: []alert.Adapter{&sent}}
			must(t, dispatch.Tick(t.Context()))
			if len(sent) != 0 || count(t, s, "SELECT count(*) FROM alert_deliveries") != 0 {
				t.Errorf("book %d produced deliveries", i)
			}
		}()
	}

	a := ShadowBar{"WTICO/USD", "M5", bookingStart}
	b := ShadowBar{"WTICO/USD", "M5", bookingStart.Add(5 * time.Minute)}
	c := ShadowBar{"WTICO/USD", "H1", bookingStart}
	d := ShadowBar{"EUR/USD", "M5", bookingStart}
	match := ShadowBar{"EUR/USD", "M5", b.At}
	local := a
	local.At = a.At.In(time.FixedZone("east", 3600))
	node := []ShadowOutcome{{b, ""}, {local, "hold"}, {match, "hold"}, {d, "open"}}
	goBars := []ShadowOutcome{{match, "hold"}, {d, "close"}, {c, ""}, {a, "open"}}
	want := []ShadowDiff{
		{d, new("open"), new("close")},
		{c, nil, new("")},
		{a, new("hold"), new("open")},
		{b, new(""), nil},
	}
	for range 2 {
		got, err := CompareShadow(node, goBars)
		must(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		slices.Reverse(node)
		slices.Reverse(goBars)
	}
	for _, same := range [][]ShadowOutcome{nil, node} {
		got, err := CompareShadow(same, same)
		must(t, err)
		if len(got) != 0 {
			t.Fatalf("unexpected differences: %+v", got)
		}
	}
}

func TestShadowRejectsDuplicateBar(t *testing.T) {
	bar := ShadowBar{"WTICO/USD", "M5", bookingStart}
	local := bar
	local.At = bar.At.In(time.FixedZone("east", 3600))
	duplicates := []ShadowOutcome{{bar, "open"}, {local, "hold"}}
	for _, sides := range [][2][]ShadowOutcome{{duplicates, nil}, {nil, duplicates}} {
		if got, err := CompareShadow(sides[0], sides[1]); err == nil || got != nil {
			t.Fatalf("expected duplicate error without partial results, got %+v, %v", got, err)
		}
	}
}
