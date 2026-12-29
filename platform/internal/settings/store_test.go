package settings_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// writeFile writes a fake settings.json; no test reads the real one.
func writeFile(t *testing.T, path string, v map[string]any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, pool *sql.DB) settings.Snapshot {
	t.Helper()
	snap, err := settings.Load(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func revisionKeys(t *testing.T, pool *sql.DB) [][]string {
	t.Helper()
	rows, err := pool.Query(`SELECT keys FROM settings_revisions ORDER BY revision`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var raw []byte
		var k []string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func fileSettings() map[string]any {
	return map[string]any{
		"provider": "openai", "OPENAI_API_KEY": "sk-fake-1", "port": 8787, "piBin": "/fake/bin/pi",
		"watchers": "WTICO/USD|M5", "keepFresh": "1",
		"bot":          map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "flip"}}},
		"watcherOwner": "node", // a retired key: skipped, never stored
	}
}

func TestImportIsIdempotentAndImportsOnlyChanges(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.json")
	file := fileSettings()
	writeFile(t, path, file)

	first, err := settings.Import(ctx, pool, path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 1 || len(first.Changed) != 7 || !slices.Equal(first.Skipped, []string{"watcherOwner: unknown settings key"}) {
		t.Fatalf("first import: %+v", first)
	}
	before := load(t, pool)
	if before.Values["piBin"] != "/fake/bin/pi" || before.Values["port"] != float64(8787) {
		t.Fatalf("stored: %v", before.Values)
	}

	again, err := settings.Import(ctx, pool, path)
	if err != nil {
		t.Fatal(err)
	}
	after := load(t, pool)
	if again.Revision != 1 || len(again.Changed) != 0 || after.Revision != 1 {
		t.Fatalf("second import of the same file: %+v, revision %d", again, after.Revision)
	}
	if b1, _ := json.Marshal(before.Values); string(b1) != string(mustJSON(after.Values)) {
		t.Fatalf("rows changed: %s", mustJSON(after.Values))
	}
	if got := string(mustJSON(again)); !strings.Contains(got, `"changed":[]`) || !strings.Contains(got, `"notes":[]`) {
		t.Fatalf("empty lists must marshal as arrays: %s", got)
	}

	// One key changes and one disappears: the next revision names exactly those two.
	file["OPENAI_API_KEY"] = "sk-fake-2"
	delete(file, "keepFresh")
	writeFile(t, path, file)
	third, err := settings.Import(ctx, pool, path)
	if err != nil {
		t.Fatal(err)
	}
	if third.Revision != 2 || !slices.Equal(third.Changed, []string{"OPENAI_API_KEY", "keepFresh"}) {
		t.Fatalf("delta import: %+v", third)
	}
	keys := revisionKeys(t, pool)
	if len(keys) != 2 || !slices.Equal(keys[1], []string{"OPENAI_API_KEY", "keepFresh"}) {
		t.Fatalf("revisions: %v", keys)
	}
	if v := load(t, pool).Values; v["OPENAI_API_KEY"] != "sk-fake-2" || v["keepFresh"] != nil {
		t.Fatalf("stored after delta: %v", v)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestImportRefusesAFileThatIsNotAJSONObject(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, path, fileSettings())
	if _, err := settings.Import(ctx, pool, path); err != nil {
		t.Fatal(err)
	}
	before := load(t, pool)
	// null decodes to a nil map; without the guard every stored key would be deleted.
	for _, body := range []string{"null", "[]", "{"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.Import(ctx, pool, path); err == nil || !strings.Contains(err.Error(), "is not a JSON object") {
			t.Fatalf("%s: got %v", body, err)
		}
		after := load(t, pool)
		if after.Revision != before.Revision || string(mustJSON(after.Values)) != string(mustJSON(before.Values)) {
			t.Fatalf("%s: store changed: revision %d, %s", body, after.Revision, mustJSON(after.Values))
		}
	}
}

func TestImportReportsAWideFileMode(t *testing.T) {
	pool := testutil.DB(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, path, map[string]any{"port": 1})
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := settings.Import(context.Background(), pool, path)
	if err != nil || len(rep.Notes) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestRefusedWriteChangesNothing(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{
		{"port": float64(9000), "unknownKey": "x"}, // unknown key
		{"port": "9000"},                       // wrong type
		{"port": float64(9000), "piBin": "pi"}, // path key over HTTP
		{"model": "/usr/local/bin/model"},      // path value over HTTP
		{"jobOwner.bot": "go"},                 // operator-only key
	} {
		if _, _, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil); !errors.Is(err, settings.ErrInvalid) {
			t.Fatalf("%v: got %v, want ErrInvalid", patch, err)
		}
	}
	snap := load(t, pool)
	if snap.Revision != 1 || snap.Values["port"] != float64(8787) || len(snap.Values) != 1 {
		t.Fatalf("state changed: %+v", snap)
	}
}

func TestAStoredKeyWithoutASchemaSurvivesALoadAndAWrite(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO settings (key, value, revision) SELECT 'goneKey', 'true', max(revision) FROM settings_revisions`); err != nil {
		t.Fatal(err)
	}
	if snap := load(t, pool); snap.Values["goneKey"] != true {
		t.Fatalf("the load drops the key: %+v", snap)
	}
	if _, changed, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(9000)}, nil); err != nil || !slices.Equal(changed, []string{"port"}) {
		t.Fatalf("changed %v, %v", changed, err)
	}
	if snap := load(t, pool); snap.Revision != 2 || !reflect.DeepEqual(snap.Values, map[string]any{"port": float64(9000), "goneKey": true}) {
		t.Fatalf("after the write: %+v", snap)
	}
}

func TestTheValueColumnRefusesANonJSONValue(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE settings SET value = 'not json' WHERE key = 'port'`); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("got %v, want a CHECK error", err)
	}
	if snap := load(t, pool); snap.Values["port"] != float64(8787) {
		t.Fatalf("the stored value changed: %+v", snap)
	}
}

func TestMaskedSecretKeepsStoredValue(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"OPENAI_API_KEY": "sk-fake"}, nil); err != nil {
		t.Fatal(err)
	}
	snap, changed, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"OPENAI_API_KEY": settings.Mask}, nil)
	if err != nil || len(changed) != 0 || snap.Revision != 1 || snap.Values["OPENAI_API_KEY"] != "sk-fake" {
		t.Fatalf("%+v %v %v", snap, changed, err)
	}
}

func TestBotWithoutWatcherPairIsRefusedInTheTransaction(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	enable := map[string]any{"bot": map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}}}
	_, _, err := settings.Write(ctx, pool, settings.FromAPI, enable, nil)
	var pe settings.PairError
	if !errors.As(err, &pe) || !slices.Equal(pe.Pairs, []string{"XAU/USD|H1"}) {
		t.Fatalf("got %v", err)
	}
	if snap := load(t, pool); snap.Revision != 1 || snap.Values["bot"] != nil {
		t.Fatalf("state changed: %+v", snap)
	}
	// Dropping the pair under an enabled bot is refused the same way.
	enable["watchers"] = "WTICO/USD|M5,XAU/USD|H1"
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, enable, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); !errors.As(err, &pe) {
		t.Fatalf("removing the pair: got %v", err)
	}
}

func TestInstrumentChangeUnderAFallbackWatchedBotIsRefused(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	// No watchers: the engine watches instrument|granularity, so the bot's pair is XAU/USD|H1.
	seed := map[string]any{
		"instrument": "XAU/USD", "granularity": "H1",
		"bot": map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}},
	}
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, seed, nil); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{{"instrument": "BCO/USD"}, {"granularity": "M5"}} {
		var pe settings.PairError
		if _, _, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil); !errors.As(err, &pe) || !slices.Equal(pe.Pairs, []string{"XAU/USD|H1"}) {
			t.Fatalf("%v: got %v", patch, err)
		}
	}
	if snap := load(t, pool); snap.Revision != 1 || snap.Values["instrument"] != "XAU/USD" || snap.Values["granularity"] != "H1" {
		t.Fatalf("state changed: %+v", snap)
	}
}

func TestThePairOfAnEnabledFlatBotStaysWatched(t *testing.T) {
	flat := func(watchers any) map[string]any { return map[string]any{"enabled": true, "watchers": watchers} }
	with := func(bots any) map[string]any { return map[string]any{"enabled": true, "bots": bots} }
	off := map[string]any{"enabled": false}
	unwatch := map[string]any{"watchers": "XAU/USD|H1"}
	for name, tc := range map[string]struct {
		bot, patch map[string]any
		origin     settings.Origin
		refused    []string // empty means the write is allowed
	}{
		"its named pair":              {flat("BTC/USD|M5, WTICO/USD | M5"), unwatch, settings.FromAPI, []string{"WTICO/USD|M5"}},
		"no bot.watchers":             {map[string]any{"enabled": true}, unwatch, settings.FromAPI, []string{"WTICO/USD|M5"}},
		"blank bot.watchers":          {flat(" "), unwatch, settings.FromAPI, []string{"WTICO/USD|M5"}},
		"every pair by a cleared key": {flat(nil), map[string]any{"watchers": ""}, settings.FromAPI, []string{"WTICO/USD|M5", "XAU/USD|H1"}},
		"null bots":                   {with(nil), unwatch, settings.FromAPI, []string{"WTICO/USD|M5"}},
		"another named pair":          {flat("XAU/USD|H1"), unwatch, settings.FromAPI, nil},
		"a name without a timeframe":  {flat("WTICO/USD"), unwatch, settings.FromAPI, nil}, // ResolveBotFor adds no default timeframe
		"only separators":             {flat(","), unwatch, settings.FromAPI, nil},
		"empty bots":                  {with(map[string]any{}), unwatch, settings.FromAPI, nil},
		"a disabled per-combo bot":    {with(map[string]any{"WTICO/USD|M5": off}), unwatch, settings.FromAPI, nil},
		"a disabled bot":              {off, unwatch, settings.FromAPI, nil},
		"switched off in the write":   {flat(nil), map[string]any{"watchers": "XAU/USD|H1", "bot": off}, settings.FromAPI, nil},
		"switched on in the write":    {off, map[string]any{"watchers": "XAU/USD|H1", "bot": flat(nil)}, settings.FromAPI, []string{"WTICO/USD|M5"}},
		"switched on, unwatched pair": {off, map[string]any{"bot": flat("BTC/USD|M5")}, settings.FromAPI, nil},
		"an unrelated edit":           {flat("BTC/USD|M5"), map[string]any{"port": float64(9000)}, settings.FromAPI, nil},
		"an added pair":               {flat(nil), map[string]any{"watchers": "WTICO/USD,XAU/USD|H1,BTC/USD|M5"}, settings.FromAPI, nil},
		"the import":                  {flat(nil), unwatch, settings.FromImport, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			// The list comes first, because it replaces the default pair, which an enabled flat bot would hold.
			for _, seed := range []map[string]any{{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, {"bot": tc.bot}} {
				if _, _, err := settings.Write(ctx, d, settings.FromAPI, seed, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := load(t, d)
			_, _, err := settings.Write(ctx, d, tc.origin, tc.patch, nil)
			if len(tc.refused) == 0 {
				if err != nil || load(t, d).Revision != before.Revision+1 {
					t.Fatalf("got %v, want the write stored", err)
				}
				return
			}
			var pe settings.PairError
			if !errors.As(err, &pe) || !slices.Equal(pe.Pairs, tc.refused) {
				t.Fatalf("got %v, want %v refused", err, tc.refused)
			}
			if after := load(t, d); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
			}
		})
	}
}

// openPosition books a paper position; an empty timeframe stores none.
func openPosition(t *testing.T, d *sql.DB, key, instrument, gran string) int64 {
	t.Helper()
	in := ledger.OpenInput{Instrument: instrument, Side: "long", Notional: 10, Price: 100, Leverage: 1, Stop: 90}
	if gran != "" {
		in.Granularity = &gran
	}
	at := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	if err := ledger.Seed(t.Context(), d, 1000, at); err != nil {
		t.Fatal(err)
	}
	id, err := ledger.Open(t.Context(), d, key, in, at)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestThePairOfAnOpenPositionStaysWatched(t *testing.T) {
	list := map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|H1,XAU/USD|H1"}
	fallback := map[string]any{"instrument": "XAU/USD", "granularity": "H1"}
	for name, tc := range map[string]struct {
		seed             map[string]any
		instrument, gran string
		patch            map[string]any
		held             []string // empty means the write is allowed
	}{
		"its pair":                   {list, "WTICO/USD", "M5", map[string]any{"watchers": "WTICO/USD|H1,XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"another timeframe":          {list, "WTICO/USD", "M5", map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, nil},
		"no timeframe, one pair":     {list, "WTICO/USD", "", map[string]any{"watchers": "WTICO/USD|H1,XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"no timeframe, both pairs":   {list, "WTICO/USD", "", map[string]any{"watchers": "XAU/USD|H1"}, []string{"WTICO/USD|H1", "WTICO/USD|M5"}},
		"no timeframe, other symbol": {list, "WTICO/USD", "", map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|H1"}, nil},
		"a cleared list":             {list, "WTICO/USD", "M5", map[string]any{"watchers": ""}, []string{"WTICO/USD|M5"}},
		"an added pair":              {list, "WTICO/USD", "M5", map[string]any{"watchers": "BTC/USD|M5,XAU/USD|H1,WTICO/USD|H1,WTICO/USD"}, nil},
		"an unrelated edit":          {list, "WTICO/USD", "M5", map[string]any{"port": float64(9000)}, nil},
		"a pair already unwatched":   {list, "NAS100/USD", "M5", map[string]any{"watchers": "WTICO/USD|M5"}, nil},
		"unused default pair":        {list, "WTICO/USD", "M5", map[string]any{"instrument": "BTC/USD"}, nil},
		"default instrument":         {fallback, "XAU/USD", "H1", map[string]any{"instrument": "BCO/USD"}, []string{"XAU/USD|H1"}},
		"default timeframe":          {fallback, "XAU/USD", "H1", map[string]any{"granularity": "M5"}, []string{"XAU/USD|H1"}},
		"a list without the default": {fallback, "XAU/USD", "H1", map[string]any{"watchers": "WTICO/USD|M5"}, []string{"XAU/USD|H1"}},
		"a list with the default":    {fallback, "XAU/USD", "H1", map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, nil},
		"default behind a list without an instrument": {map[string]any{"watchers": "|M5", "instrument": "XAU/USD", "granularity": "H1"}, "XAU/USD", "H1",
			map[string]any{"watchers": "WTICO/USD|M5"}, []string{"XAU/USD|H1"}},
		"an entry of three parts": {map[string]any{"watchers": "WTICO/USD|M5|x,XAU/USD|H1"}, "WTICO/USD", "M5",
			map[string]any{"watchers": "XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"a muted pair": {map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1", "mutedPairs": "WTICO/USD|M5"}, "WTICO/USD", "M5",
			map[string]any{"watchers": "XAU/USD|H1", "mutedPairs": nil}, []string{"WTICO/USD|M5"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, tc.seed, nil); err != nil {
				t.Fatal(err)
			}
			id := openPosition(t, d, "open", tc.instrument, tc.gran)
			before := load(t, d)
			_, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil)
			if len(tc.held) == 0 {
				if err != nil {
					t.Fatalf("got %v, want the write stored", err)
				}
				return
			}
			var held settings.PositionError
			if !errors.As(err, &held) || !slices.Equal(held.Pairs, tc.held) {
				t.Fatalf("got %v, want %v held", err, tc.held)
			}
			if after := load(t, d); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
			}
			if err := ledger.Close(ctx, d, "close", id, 101, "manual", time.Date(2026, 1, 5, 11, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil); err != nil {
				t.Fatalf("a closed position still holds its pair: %v", err)
			}
		})
	}
}

func TestAnOpenPositionIsReportedBeforeItsEnabledBot(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	seed := map[string]any{
		"watchers": "WTICO/USD|M5,XAU/USD|H1",
		"bot":      map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true}}},
	}
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, seed, nil); err != nil {
		t.Fatal(err)
	}
	openPosition(t, d, "open", "WTICO/USD", "M5")
	before := load(t, d)
	_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": "XAU/USD|H1"}, nil)
	var held settings.PositionError
	if !errors.As(err, &held) || !slices.Equal(held.Pairs, []string{"WTICO/USD|M5"}) {
		t.Fatalf("got %v, want the position error", err)
	}
	if after := load(t, d); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
	}
}

func TestAnUnreadableLedgerRefusesOnlyARemoval(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	write := func(watchers string) error {
		_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": watchers}, nil)
		return err
	}
	if err := write("WTICO/USD|M5,XAU/USD|H1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("ALTER TABLE ledger_positions RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	if err := write("WTICO/USD|M5"); err == nil || load(t, d).Revision != 1 {
		t.Fatalf("a failed position check allowed the removal: %v", err)
	}
	if err := write("WTICO/USD|M5,XAU/USD|H1,BTC/USD|M5"); err != nil {
		t.Fatalf("an addition needs no position check: %v", err)
	}
}

func TestTheImportMayRemoveThePairOfAnOpenPosition(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, nil); err != nil {
		t.Fatal(err)
	}
	openPosition(t, d, "open", "XAU/USD", "H1")
	path := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, path, map[string]any{"watchers": "WTICO/USD|M5"})
	rep, err := settings.Import(ctx, d, path)
	if err != nil || !slices.Equal(rep.Changed, []string{"watchers"}) || load(t, d).Values["watchers"] != "WTICO/USD|M5" {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestImportKeepsTheStoredValueOfARefusedKey(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, path, map[string]any{"port": 8787})
	if _, err := settings.Import(ctx, pool, path); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, map[string]any{"port": "abc"})
	rep, err := settings.Import(ctx, pool, path)
	if err != nil || len(rep.Skipped) != 1 || !strings.HasPrefix(rep.Skipped[0], "port:") {
		t.Fatalf("%+v %v", rep, err)
	}
	if v := load(t, pool).Values["port"]; v != float64(8787) {
		t.Fatalf("refused key lost its stored value: %v", v)
	}
}

func TestImportRefusesNULAndKeepsTheFailClosedKeyRule(t *testing.T) {
	stored := map[string]any{"port": 8787, "model": "m1", "PUSHOVER_TOKEN": "p1", "OPENAI_BASE_URL": "https://one.example/v1", "OPENAI_API_KEY": "sk-one",
		"llmModelPrices": map[string]any{"m1": map[string]any{"inputPerMTok": 1, "outputPerMTok": 2}}}
	for key, tc := range map[string]struct {
		value   any
		dropKey bool // the refusal also removes the stored OPENAI_API_KEY
	}{
		"model":           {value: "m2\x00"},
		"PUSHOVER_TOKEN":  {value: "secret-two\x00"},
		"llmModelPrices":  {value: map[string]any{"m2\x00": map[string]any{"inputPerMTok": 1, "outputPerMTok": 2}}},
		"OPENAI_BASE_URL": {value: "https://two.example/\x00", dropKey: true},
		"OPENAI_API_KEY":  {value: "secret-two\x00", dropKey: true},
	} {
		t.Run(key, func(t *testing.T) {
			pool := testutil.DB(t)
			path := filepath.Join(t.TempDir(), "settings.json")
			writeFile(t, path, stored)
			if _, err := settings.Import(t.Context(), pool, path); err != nil {
				t.Fatal(err)
			}
			want := load(t, pool).Values
			next := maps.Clone(stored)
			next["port"], next[key] = 8788, tc.value
			writeFile(t, path, next)
			rep, err := settings.Import(t.Context(), pool, path)
			if err != nil || !slices.ContainsFunc(rep.Skipped, func(s string) bool { return strings.HasPrefix(s, key+": ") }) {
				t.Fatalf("%+v %v", rep, err)
			}
			if strings.Contains(string(mustJSON(rep)), "secret-two") {
				t.Fatalf("the report shows a secret: %+v", rep)
			}
			want["port"] = float64(8788)
			if tc.dropKey {
				delete(want, "OPENAI_API_KEY")
			}
			if got := load(t, pool).Values; !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestNoTradeGateSurvivesLegacyImport(t *testing.T) {
	d := testutil.DB(t)
	ctx := t.Context()
	const key = "noTradeGateEnabled"
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{key: "false"}, nil); err == nil {
		t.Fatal("accepted a string")
	}
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{key: false}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	for _, file := range []map[string]any{{}, {key: true}} {
		writeFile(t, path, file)
		if _, err := settings.Import(ctx, d, path); err != nil || settings.Masked(load(t, d).Values)[key] != false {
			t.Fatalf("lost console override: %v", err)
		}
	}
}

func TestImportKeepsOperatorOnlyKeys(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromOperator, map[string]any{"jobOwner.news": "go", "botModelCalls": true}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, path, map[string]any{"port": 1, "jobOwner.news": "node", "botModelCalls": false})
	rep, err := settings.Import(ctx, pool, path)
	if err != nil || len(rep.Skipped) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	if v := load(t, pool).Values; v["jobOwner.news"] != "go" || v["botModelCalls"] != true {
		t.Fatalf("operator key changed by the import: %v", v)
	}
	// A file without the keys deletes neither.
	writeFile(t, path, map[string]any{"port": 1})
	if _, err := settings.Import(ctx, pool, path); err != nil {
		t.Fatal(err)
	}
	if v := load(t, pool).Values; v["jobOwner.news"] != "go" || v["botModelCalls"] != true {
		t.Fatalf("operator key deleted by the import: %v", v)
	}
}

func TestImportKeepsTheStoredBotWhileGoOwnsTheBot(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.json")
	combo := func(on bool) map[string]any {
		return map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": on, "strategyName": "flip"}}}
	}
	enabled, disabled := combo(true), combo(false)
	importBot := func(bot map[string]any) {
		t.Helper()
		writeFile(t, path, map[string]any{"watchers": "WTICO/USD|M5", "bot": bot})
		if _, err := settings.Import(ctx, pool, path); err != nil {
			t.Fatal(err)
		}
	}
	setOwner := func(owner string) {
		t.Helper()
		if _, _, err := settings.Write(ctx, pool, settings.FromOperator, map[string]any{"jobOwner.bot": owner}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Flag unset: the import mirrors the file.
	importBot(enabled)
	if v := load(t, pool).Values["bot"]; string(mustJSON(v)) != string(mustJSON(enabled)) {
		t.Fatalf("unset flag: stored bot %s", mustJSON(v))
	}
	setOwner("go")
	importBot(disabled)
	if v := load(t, pool).Values["bot"]; string(mustJSON(v)) != string(mustJSON(enabled)) {
		t.Fatalf("flag go: the import changed the stored bot to %s", mustJSON(v))
	}
	// A file without a bot block deletes nothing either.
	writeFile(t, path, map[string]any{"watchers": "WTICO/USD|M5"})
	if _, err := settings.Import(ctx, pool, path); err != nil {
		t.Fatal(err)
	}
	if v := load(t, pool).Values["bot"]; string(mustJSON(v)) != string(mustJSON(enabled)) {
		t.Fatalf("flag go: the import deleted the stored bot: %v", v)
	}
	setOwner("node")
	importBot(disabled)
	if v := load(t, pool).Values["bot"]; string(mustJSON(v)) != string(mustJSON(disabled)) {
		t.Fatalf("flag node: stored bot %s, want the file value", mustJSON(v))
	}
	// Under node a file without a bot block deletes the stored bot.
	writeFile(t, path, map[string]any{"watchers": "WTICO/USD|M5"})
	if _, err := settings.Import(ctx, pool, path); err != nil {
		t.Fatal(err)
	}
	if v, ok := load(t, pool).Values["bot"]; ok {
		t.Fatalf("flag node: the import kept bot %s, want it deleted", mustJSON(v))
	}
}

func TestSameBaseConcurrentWritesGiveOneSuccess(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	snap, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := snap.Revision
	errs := make(chan error, 2)
	for _, port := range []float64{9001, 9002} {
		go func() {
			_, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": port}, &base)
			errs <- err
		}()
	}
	var ok, stale int
	for range 2 {
		var se settings.StaleError
		switch err := <-errs; {
		case err == nil:
			ok++
		case errors.As(err, &se) && se.Current == base+1:
			stale++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || stale != 1 || load(t, pool).Revision != base+1 {
		t.Fatalf("ok=%d stale=%d", ok, stale)
	}
}

// Load reads the revision and the values in one statement, so a load during a write never pairs an old
// revision with new values.
func TestLoadNeverPairsAnOldRevisionWithNewValues(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	done := make(chan struct{})
	errs := make(chan error, 1)
	go func() {
		defer close(done)
		for n := 1; n <= 50; n++ {
			snap, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(1000 + n)}, nil)
			if err == nil && snap.Revision != int64(n) {
				err = errors.New("a write did not add exactly one revision")
			}
			if err != nil {
				errs <- err
				return
			}
		}
	}()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var loads int
	var bad []string
	mid := map[int64]bool{} // revisions seen while the writer still ran, so the test proves loads overlapped writes
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				snap, err := settings.Load(ctx, pool)
				mu.Lock()
				loads++
				port, _ := snap.Values["port"].(float64)
				if err != nil {
					bad = append(bad, err.Error())
				} else if snap.Revision > 0 && port != float64(1000+snap.Revision) {
					bad = append(bad, string(mustJSON(snap)))
				} else if snap.Revision > 0 && snap.Revision < 50 {
					mid[snap.Revision] = true
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	if len(bad) > 0 {
		t.Fatalf("%d of %d loads were inconsistent, first: %s", len(bad), loads, bad[0])
	}
	if len(mid) < 2 {
		t.Fatalf("only %d of %d loads overlapped the writes", len(mid), loads)
	}
	if snap := load(t, pool); snap.Revision != 50 || snap.Values["port"] != float64(1050) {
		t.Fatalf("final state: %+v", snap)
	}
}
