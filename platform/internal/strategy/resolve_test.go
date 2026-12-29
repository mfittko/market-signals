package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/golden"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// created is the created_at the tests bind for rows they store directly.
var created = db.TS(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC))

type resolveInput struct {
	Instrument  string         `json:"instrument"`
	Granularity string         `json:"granularity"`
	Settings    map[string]any `json:"settings"`
	Rows        [][]any        `json:"rows"` // name, version, active, archived
}

type row struct {
	id               int64
	name             string
	version          int
	active, archived bool
}

func (in resolveInput) rows() []row {
	out := make([]row, len(in.Rows))
	for i, r := range in.Rows {
		out[i] = row{int64(i + 1), r[0].(string), int(r[1].(float64)), r[2] == 1.0, r[3] == 1.0}
	}
	return out
}

// memLookup answers like the engine's SQLite reads: the first active row in id order.
type memLookup []row

func (m memLookup) ActiveName(context.Context) (string, bool, error) {
	for _, r := range m {
		if r.active {
			return r.name, true, nil
		}
	}
	return "", false, nil
}

func (m memLookup) NameByEngineID(_ context.Context, id int64) (string, bool, error) {
	for _, r := range m {
		if r.id == id {
			return r.name, true, nil
		}
	}
	return "", false, nil
}

func (m memLookup) ActiveByName(_ context.Context, name string) (Active, bool, error) {
	for _, r := range m {
		if r.active && r.name == name {
			return Active{Name: r.name, Version: r.version}, true, nil
		}
	}
	return Active{}, false, nil
}

func replayResolve(t *testing.T, lookup func(*testing.T, []row) Lookup) {
	data, err := os.ReadFile("../../../test/golden/strategies.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := golden.Decode(data, "strategies")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, c := range f.Cases {
		var in resolveInput
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(c.Name, err)
		}
		lk := lookup(t, in.rows())
		b, err := ResolveBotFor(ctx, in.Settings, in.Instrument, in.Granularity, lk)
		if err != nil {
			t.Fatal(c.Name, err)
		}
		got := map[string]any{"botFor": b, "resolved": nil}
		if !b.Configured {
			got["botFor"] = map[string]any{"enabled": false, "configured": false}
		}
		if a, ok, err := ResolvedStrategy(ctx, lk, b); err != nil {
			t.Fatal(c.Name, err)
		} else if ok {
			got["resolved"] = map[string]any{"name": a.Name, "version": a.Version}
		}
		if err := golden.Match(got, c.Expected); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
}

func TestResolveDropsAStrategyIdBeyond2To53(t *testing.T) {
	for n, want := range map[float64]bool{1 << 53: true, -(1 << 53): true, 1<<53 + 2: false, 1e300: false} {
		settings := map[string]any{"bot": map[string]any{"bots": map[string]any{"X|M5": map[string]any{"strategyId": n}}}}
		b, err := ResolveBotFor(context.Background(), settings, "X", "M5", memLookup(nil))
		if err != nil || (b.StrategyID != nil) != want {
			t.Fatalf("strategyId %g: %v %v", n, b.StrategyID, err)
		}
	}
}

func TestGoldenResolve(t *testing.T) {
	replayResolve(t, func(_ *testing.T, rows []row) Lookup { return memLookup(rows) })
}

// The instruments CSV of the active version limits the combos it decides, as runBot in scripts/bot.mjs reads it.
func TestActiveScope(t *testing.T) {
	d := testutil.DB(t)
	ctx := context.Background()
	for _, c := range []struct {
		instruments any
		in          bool
	}{
		{nil, true},
		{"", true},
		{"WTICO/USD|M5", true},
		{" EUR/USD|H1 , WTICO/USD | M5 ", true},
		{"WTICO/USD|M1,EUR/USD|M5", false},
		{",|", false},
	} {
		if _, err := d.ExecContext(ctx, `DELETE FROM strategies; INSERT INTO strategies (name,version,prompt,instruments,created_by,created_at,active,archived,dedicated)
			VALUES ('trend',1,'rules',$1,'test',$2,true,false,false)`, c.instruments, created); err != nil {
			t.Fatal(err)
		}
		a, ok, err := Store{d}.ActiveByName(ctx, "trend")
		if err != nil || !ok || a.InScope("WTICO/USD", "M5") != c.in {
			t.Errorf("%v: %+v in scope %v, want %v (%v)", c.instruments, a, a.InScope("WTICO/USD", "M5"), c.in, err)
		}
	}
}

// ActiveName still returns the archived name, so an old bot without a name does not move to another strategy.
func TestActiveByNameSkipsAnArchivedStrategy(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES ('trend',1,'rules','test',$1,true,true,false)`, created); err != nil {
		t.Fatal(err)
	}
	if a, ok, err := (Store{d}).ActiveByName(t.Context(), "trend"); err != nil || ok {
		t.Fatalf("archived strategy found: %+v %v %v", a, ok, err)
	}
	if n, ok, err := (Store{d}).ActiveName(t.Context()); err != nil || !ok || n != "trend" {
		t.Fatalf("active name %q %v %v, want trend", n, ok, err)
	}
	if _, err := d.Exec(`UPDATE strategies SET archived=false`); err != nil {
		t.Fatal(err)
	}
	if a, ok, err := (Store{d}).ActiveByName(t.Context(), "trend"); err != nil || !ok || a.Version != 1 {
		t.Fatalf("restored strategy: %+v %v %v", a, ok, err)
	}
}

func TestActiveNameSortsAReleasedVersionLikeOneWithoutEngineID(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		(-5,'gamma',1,'released','manual',$1,true,false,false),
		(NULL,'beta',1,'console','console',$1,true,false,false),
		(7,'zeta',1,'engine','manual',$1,true,false,false)`, created); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"zeta", "beta", "gamma"} {
		if n, ok, err := (Store{d}).ActiveName(t.Context()); err != nil || !ok || n != want {
			t.Fatalf("active name %q %v %v, want %q", n, ok, err, want)
		}
		if _, err := d.Exec(`UPDATE strategies SET active=false WHERE name=$1`, want); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivatedNamesTheStrategyThatIsFirstAfterTheActivation(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		(3,'trend',1,'engine','manual',$1,true,false,false),
		(NULL,'trend',2,'console','console',$1,false,false,false),
		(7,'zeta',1,'engine','manual',$1,true,false,false),
		(1,'off',1,'engine','manual',$1,false,false,false)`, created); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		version int
		want    string
	}{{"trend", 1, "trend"}, {"trend", 2, "zeta"}, {"off", 1, "off"}} {
		if n, ok, err := (Activated{Store{d}, c.name, c.version}).ActiveName(t.Context()); err != nil || !ok || n != c.want {
			t.Errorf("after v%d of %s: active name %q %v %v, want %q", c.version, c.name, n, ok, err, c.want)
		}
	}
}

func TestNameByEngineIDSkipsAReleasedVersion(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		(-5,'gamma',1,'released','manual',$1,false,false,false),
		(7,'zeta',1,'engine','manual',$1,false,true,false)`, created); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{7: "zeta", 5: "", -5: ""} {
		if n, ok, err := (Store{d}).NameByEngineID(t.Context(), id); err != nil || ok != (want != "") || n != want {
			t.Fatalf("engine id %d: %q %v %v, want %q", id, n, ok, err, want)
		}
	}
}

// TestGoldenResolveStore replays the same cases through the database Lookup.
func TestGoldenResolveStore(t *testing.T) {
	d := testutil.DB(t)
	ctx := context.Background()
	replayResolve(t, func(t *testing.T, rows []row) Lookup {
		if _, err := d.ExecContext(ctx, `DELETE FROM strategies`); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if _, err := d.ExecContext(ctx, `INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated)
				VALUES ($1,$2,$3,$4,'engine',$5,$6,$7,false)`, r.id, r.name, r.version, fmt.Sprintf("%s v%d rules", r.name, r.version), created, r.active, r.archived); err != nil {
				t.Fatal(err)
			}
		}
		return Store{d}
	})
}
