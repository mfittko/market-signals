package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const ownedInstrument = "TEST/OWNED"

// ownedDB stores 3 M5 bars of ownedInstrument, the newest opened age bars ago, and sets jobOwner.candles to owner
// ("" leaves it unset).
func ownedDB(t *testing.T, owner string, age int) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	ctx := context.Background()
	if owner != "" {
		if _, _, err := settings.Write(ctx, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): owner}, nil); err != nil {
			t.Fatal(err)
		}
	}
	newest := time.Now().UTC().Truncate(time.Minute).Add(-time.Duration(age) * 5 * time.Minute)
	var cs []Candle
	for i := 2; i >= 0; i-- {
		cs = append(cs, Candle{Time: newest.Add(-time.Duration(i) * 5 * time.Minute), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 3, Complete: true})
	}
	if _, err := Upsert(ctx, d, ownedInstrument, "M5", cs); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestOwnedReadsAFreshStoreWhateverTheCandleOwnerFlag(t *testing.T) {
	ctx := context.Background()
	for _, owner := range []string{"", "node", "go"} {
		d := ownedDB(t, owner, 1)
		if got := Owned(ctx, d, ownedInstrument, "M5", 2, 2); len(got) != 2 || !got[0].Time.Before(got[1].Time) {
			t.Fatalf("owner %q: the 2 newest bars, oldest first: %+v", owner, got)
		}
	}
	// a bar opened exactly 2 bars ago (plus the minute truncation) is fresh at window 3 and not at window 2
	d := ownedDB(t, "", 2)
	if got := Owned(ctx, d, ownedInstrument, "M5", 500, 3); len(got) != 3 {
		t.Fatalf("window 3 reads a bar opened 2 bars ago: %+v", got)
	}
	if got := Owned(ctx, d, ownedInstrument, "M5", 500, 2); got != nil {
		t.Fatalf("window 2 does not read a bar opened 2 bars ago: %+v", got)
	}
}

func TestOwnedIsNilWithoutAFreshStore(t *testing.T) {
	ctx := context.Background()
	closed := ownedDB(t, "", 1)
	closed.Close()
	for name, tc := range map[string]struct {
		d           *sql.DB
		instrument  string
		granularity string
	}{
		"older than window":   {ownedDB(t, "", 3), ownedInstrument, "M5"},
		"empty store":         {ownedDB(t, "", 1), "TEST/NONE", "M5"},
		"unknown granularity": {ownedDB(t, "", 1), ownedInstrument, "X7"},
		"nil db":              {nil, ownedInstrument, "M5"},
		"failed read":         {closed, ownedInstrument, "M5"},
	} {
		if got := Owned(ctx, tc.d, tc.instrument, tc.granularity, 500, 3); got != nil {
			t.Errorf("%s: want nil, got %+v", name, got)
		}
	}
}

func TestStaleNamesThePairAndWrapsErrStale(t *testing.T) {
	err := Stale("WTICO/USD", "M5")
	if !errors.Is(err, ErrStale) || err.Error() != "the candle store is stale for WTICO/USD M5" {
		t.Fatalf("got %v", err)
	}
}
