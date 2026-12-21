package strategy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// created is the created_at the tests bind for rows they store directly.
var created = db.TS(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC))

// dump renders every strategies row as text, sorted, so two dumps compare the whole table.
func dump(t *testing.T, d *sql.DB) string {
	t.Helper()
	rows, err := d.QueryContext(context.Background(), `SELECT * FROM strategies`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		lines = append(lines, fmt.Sprintf("%v", vals))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// engineDB writes a synthetic engine strategies table; rows are name, version, prompt, active.
func engineDB(t *testing.T, path string, rows ...[4]any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS strategies (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, version INTEGER NOT NULL,
		prompt TEXT NOT NULL, spec TEXT, instruments TEXT, instrument TEXT, granularity TEXT, dedicated INTEGER NOT NULL DEFAULT 0,
		created_by TEXT NOT NULL DEFAULT 'manual', created_at TEXT NOT NULL, active INTEGER NOT NULL DEFAULT 0, archived INTEGER NOT NULL DEFAULT 0, UNIQUE (name, version))`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO strategies (name, version, prompt, active, created_at, spec) VALUES (?,?,?,?,'2026-01-05T00:00:00.000Z','{"schema_version":1}')`, r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMirrorReadsEngineRowsWithIdsAndFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"alpha", 1, "alpha one", 0}, [4]any{"alpha", 2, "alpha two", 1})
	rows, err := legacy.ReadStrategies(context.Background(), path)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	if r := rows[1]; r.ID != 2 || r.Name != "alpha" || r.Version != 2 || !r.Active || r.Spec != `{"schema_version":1}` || r.Instrument != nil || r.CreatedAt.IsZero() {
		t.Fatalf("row: %+v", r)
	}
}

func TestMirrorImportsOnlyNewVersionsAndMapsJournalAttribution(t *testing.T) {
	testMirrorImportsOnlyNewVersionsAndMapsJournalAttribution(t, testutil.DB(t))
}

func testMirrorImportsOnlyNewVersionsAndMapsJournalAttribution(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	// beta v1 came in through the one-shot import without an engine id; gamma v1 and delta v1 were written in the console
	for _, r := range [][2]string{{"beta", "beta rules"}, {"gamma", "console rules"}, {"delta", "console delta"}} {
		if _, err := d.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES ($1,1,$2,'test',$3,true,false,false)`, r[0], r[1], created); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"alpha", 1, "alpha one", 0}, [4]any{"alpha", 2, "alpha two", 1}, [4]any{"beta", 1, "beta rules", 1}, [4]any{"gamma", 1, "engine rules", 1})

	want := MirrorReport{Source: 4, Inserted: 2, Skipped: 1, Clashes: []Clash{{"gamma", 1}}, Recreated: []Clash{}}
	for run := 1; run <= 2; run++ {
		rep, err := Mirror(ctx, d, path)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rep, want) {
			t.Fatalf("run %d: %+v, want %+v", run, rep, want)
		}
		want.Inserted, want.Skipped = 0, 3 // a rerun on unchanged input inserts nothing
	}
	var prompt string
	if err := d.QueryRowContext(ctx, `SELECT prompt FROM strategies WHERE name='gamma' AND version=1`).Scan(&prompt); err != nil || prompt != "console rules" {
		t.Fatalf("a clash overwrote the stored row: %q %v", prompt, err)
	}
	var active bool
	var spec string
	var decoded map[string]any
	if err := d.QueryRowContext(ctx, `SELECT active, spec FROM strategies WHERE name='alpha' AND version=2`).Scan(&active, &spec); err != nil || !active {
		t.Fatalf("engine flags: %v %v", active, err)
	}
	if err := json.Unmarshal([]byte(spec), &decoded); err != nil || !reflect.DeepEqual(decoded, map[string]any{"schema_version": 1.0}) {
		t.Fatalf("engine spec: %s %v", spec, err)
	}

	// new engine versions are the only rows the next run inserts; after the delta v1 clash, delta v2 is skipped too;
	// alpha v4 is saved inactive, so it must leave the stored active alpha v3 active
	engineDB(t, path, [4]any{"alpha", 3, "alpha three", 1}, [4]any{"beta", 2, "beta two", 1}, [4]any{"delta", 1, "engine delta", 1}, [4]any{"delta", 2, "engine delta two", 1},
		[4]any{"alpha", 4, "alpha four", 0})
	rep, err := Mirror(ctx, d, path)
	want = MirrorReport{Source: 9, Inserted: 3, Skipped: 3, Clashes: []Clash{{"gamma", 1}, {"delta", 1}, {"delta", 2}}, Recreated: []Clash{}}
	if err != nil || !reflect.DeepEqual(rep, want) {
		t.Fatalf("new version: %+v %v, want %+v", rep, err, want)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name='delta'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a clashing name got engine versions: %d %v", n, err)
	}
	// an inserted active version clears the stored active one: one active version per name
	for _, name := range []string{"alpha", "beta"} {
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name=$1 AND active`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("active %s versions: %d %v", name, n, err)
		}
	}

	// a journal row carries the engine id; each maps to the stored name
	st := Store{d}
	for id, want := range map[int64]string{1: "alpha", 2: "alpha", 3: "beta", 5: "alpha"} {
		name, ok, err := st.NameByEngineID(ctx, id)
		if err != nil || !ok || name != want {
			t.Fatalf("engine id %d: %q %v %v", id, name, ok, err)
		}
	}
	if _, ok, err := st.NameByEngineID(ctx, 4); ok || err != nil {
		t.Fatalf("a clashing engine version got an engine id: %v %v", ok, err)
	}
	// the newest inserted active version is the one active version
	for name, v := range map[string]int{"alpha": 3, "beta": 2} {
		if a, ok, err := st.ActiveByName(ctx, name); err != nil || !ok || a.Version != v {
			t.Fatalf("active %s: %+v %v %v", name, a, ok, err)
		}
	}
}

func TestMirrorReportsAnEngineIDStoredOnAnotherVersionAsAClash(t *testing.T) {
	testMirrorReportsAnEngineIDStoredOnAnotherVersionAsAClash(t, testutil.DB(t))
}

func testMirrorReportsAnEngineIDStoredOnAnotherVersionAsAClash(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES (1,'alpha',1,'alpha one','test',$1,false,false,false)`, created); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"alpha-renamed", 1, "alpha one", 0}) // engine row id 1 under another name
	rep, err := Mirror(ctx, d, path)
	want := MirrorReport{Source: 1, Clashes: []Clash{{"alpha-renamed", 1}}, Recreated: []Clash{}}
	if err != nil || !reflect.DeepEqual(rep, want) {
		t.Fatalf("%+v %v, want %+v", rep, err, want)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM strategies`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows: %d %v", n, err)
	}
}

func TestMirrorReplacesARecreatedVersionAndKeepsImportingTheName(t *testing.T) {
	testMirrorReplacesARecreatedVersionAndKeepsImportingTheName(t, testutil.DB(t))
}

func testMirrorReplacesARecreatedVersionAndKeepsImportingTheName(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"alpha", 1, "alpha one", 0}, [4]any{"alpha", 2, "alpha two", 0}, [4]any{"beta", 1, "beta one", 0})
	if _, err := Mirror(ctx, d, path); err != nil {
		t.Fatal(err)
	}
	// the engine deletes alpha v2 (id 2) and beta v1 (id 3) and saves them again under ids 4 and 5,
	// alpha with another prompt and beta with the same one, then saves alpha v3 (id 6)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM strategies WHERE id IN (2,3)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	engineDB(t, path, [4]any{"alpha", 2, "alpha two b", 0}, [4]any{"beta", 1, "beta one", 0}, [4]any{"alpha", 3, "alpha three", 0})

	want := MirrorReport{Source: 4, Inserted: 1, Skipped: 1, Clashes: []Clash{}, Recreated: []Clash{{"alpha", 2}, {"beta", 1}}}
	rep, err := Mirror(ctx, d, path)
	if err != nil || !reflect.DeepEqual(rep, want) {
		t.Fatalf("%+v %v, want %+v", rep, err, want)
	}
	st := Store{d}
	for id, name := range map[int64]string{1: "alpha", 4: "alpha", 5: "beta", 6: "alpha"} {
		if n, ok, err := st.NameByEngineID(ctx, id); err != nil || !ok || n != name {
			t.Fatalf("engine id %d: %q %v %v", id, n, ok, err)
		}
	}
	for _, id := range []int64{2, 3, -2, -3} {
		if _, ok, err := st.NameByEngineID(ctx, id); ok || err != nil {
			t.Fatalf("engine id %d is mapped: %v %v", id, ok, err)
		}
	}
	var prompt string
	if err := d.QueryRow(`SELECT prompt FROM strategies WHERE engine_id=4`).Scan(&prompt); err != nil || prompt != "alpha two b" {
		t.Fatalf("recreated prompt: %q %v", prompt, err)
	}
	want = MirrorReport{Source: 4, Skipped: 4, Clashes: []Clash{}, Recreated: []Clash{}}
	if rep, err := Mirror(ctx, d, path); err != nil || !reflect.DeepEqual(rep, want) {
		t.Fatalf("rerun: %+v %v, want %+v", rep, err, want)
	}
}

func TestMirrorReleasesADeletedVersionAndTakesItsRecreation(t *testing.T) {
	for _, createdBy := range []string{"manual", "chat"} {
		t.Run(createdBy, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			st := Store{d}
			path := filepath.Join(t.TempDir(), "engine.db")
			engineDB(t, path, [4]any{"alpha", 1, "alpha one", 0}, [4]any{"alpha", 2, "alpha two", 1})
			engine, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			// mirror runs one engine statement and one import
			mirror := func(stmt string, want MirrorReport) {
				t.Helper()
				if _, err := engine.Exec(stmt); err != nil {
					t.Fatal(err)
				}
				want.Clashes = []Clash{}
				if want.Recreated == nil {
					want.Recreated = []Clash{}
				}
				if rep, err := Mirror(ctx, d, path); err != nil || !reflect.DeepEqual(rep, want) {
					t.Fatalf("%s: %+v %v, want %+v", stmt, rep, err, want)
				}
			}
			unmapped := func(ids ...int64) {
				t.Helper()
				for _, id := range ids {
					if n, ok, err := st.NameByEngineID(ctx, id); ok || err != nil {
						t.Fatalf("engine id %d resolves to %q: %v", id, n, err)
					}
				}
			}
			mirror(`UPDATE strategies SET created_by='`+createdBy+`'`, MirrorReport{Source: 2, Inserted: 2})
			if _, err := d.Exec(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
				VALUES ('local',1,'console only','console',$1,true,false,false)`, created); err != nil {
				t.Fatal(err)
			}

			// the second run also undoes a console activation of the released version
			for _, console := range []string{``, `UPDATE strategies SET active=(version=2) WHERE name='alpha'`} {
				if _, err := d.Exec(console); err != nil {
					t.Fatal(err)
				}
				mirror(`DELETE FROM strategies WHERE id=2`, MirrorReport{Source: 1, Skipped: 1})
				var prompt string
				var active bool
				if err := d.QueryRow(`SELECT prompt, active FROM strategies WHERE name='alpha' AND version=2`).Scan(&prompt, &active); err != nil || prompt != "alpha two" || active {
					t.Fatalf("released row: %q active %v %v", prompt, active, err)
				}
				unmapped(2, -2)
			}

			// the engine row returns with its original id
			mirror(`INSERT INTO strategies (id,name,version,prompt,active,created_by,created_at)
				VALUES (2,'alpha',2,'alpha two',1,'`+createdBy+`','2026-01-05T00:00:00.000Z')`,
				MirrorReport{Source: 2, Skipped: 1, Recreated: []Clash{{"alpha", 2}}})
			if n, ok, err := st.NameByEngineID(ctx, 2); err != nil || !ok || n != "alpha" {
				t.Fatalf("returned engine id: %q %v %v", n, ok, err)
			}
			if a, ok, err := st.ActiveByName(ctx, "alpha"); err != nil || !ok || a != (Active{"alpha", 2, "alpha two", ""}) {
				t.Fatalf("returned version: %+v %v %v", a, ok, err)
			}
			unmapped(-2)
			mirror(`DELETE FROM strategies WHERE id=2`, MirrorReport{Source: 1, Skipped: 1})
			unmapped(2, -2)

			engineDB(t, path, [4]any{"alpha", 2, "alpha two b", 0})
			mirror(`UPDATE strategies SET active=1, instruments='WTICO/USD|M5', created_by='`+createdBy+`' WHERE id=3`,
				MirrorReport{Source: 2, Skipped: 1, Recreated: []Clash{{"alpha", 2}}})
			before := dump(t, d)
			for range 2 {
				if a, ok, err := st.ActiveByName(ctx, "alpha"); err != nil || !ok || a != (Active{"alpha", 2, "alpha two b", "WTICO/USD|M5"}) {
					t.Fatalf("recreated version: %+v %v %v", a, ok, err)
				}
				if n, ok, err := st.NameByEngineID(ctx, 3); err != nil || !ok || n != "alpha" {
					t.Fatalf("new engine id: %q %v %v", n, ok, err)
				}
				unmapped(2, -2)
				mirror(``, MirrorReport{Source: 2, Skipped: 2})
			}
			if after := dump(t, d); after != before {
				t.Fatalf("a repeat import changed the store:\n%s\n%s", before, after)
			}

			// an engine without versions is a wrong file: the import fails and changes nothing
			if _, err := engine.Exec(`DELETE FROM strategies`); err != nil {
				t.Fatal(err)
			}
			if rep, err := Mirror(ctx, d, path); err == nil || !strings.Contains(err.Error(), "holds no strategies") {
				t.Fatalf("empty engine: %+v %v", rep, err)
			}
			if after := dump(t, d); after != before {
				t.Fatalf("an empty engine changed the store:\n%s\n%s", before, after)
			}
		})
	}
}

func TestMirrorRecreationOfAConsoleCreatedVersion(t *testing.T) {
	for _, released := range []bool{false, true} {
		for prompt, clash := range map[string]bool{"alpha one": false, "alpha one b": true} {
			t.Run(fmt.Sprintf("released %v, %s", released, prompt), func(t *testing.T) {
				ctx, d := t.Context(), testutil.DB(t)
				id := 1
				if released {
					id = -1
				}
				if _, err := d.Exec(`INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated)
					VALUES ($1,'alpha',1,'alpha one','console',$2,false,false,false)`, id, created); err != nil {
					t.Fatal(err)
				}
				before := dump(t, d)
				path := filepath.Join(t.TempDir(), "engine.db")
				engineDB(t, path, [4]any{"alpha", 1, prompt, 1})
				engine, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer engine.Close()
				if _, err := engine.Exec(`UPDATE strategies SET id=2`); err != nil {
					t.Fatal(err)
				}
				want := MirrorReport{Source: 1, Clashes: []Clash{}, Recreated: []Clash{{"alpha", 1}}}
				if clash {
					want.Clashes, want.Recreated = want.Recreated, want.Clashes
				}
				if rep, err := Mirror(ctx, d, path); err != nil || !reflect.DeepEqual(rep, want) {
					t.Fatalf("%+v %v, want %+v", rep, err, want)
				}
				if clash {
					if after := dump(t, d); after != before {
						t.Fatalf("a clashed name changed:\n%s\n%s", before, after)
					}
					return
				}
				var n int
				if err := d.QueryRow(`SELECT count(*) FROM strategies WHERE engine_id=2 AND active AND spec IS NOT NULL`).Scan(&n); err != nil || n != 1 {
					t.Fatalf("the engine content is not stored: %s %v", dump(t, d), err)
				}
			})
		}
	}
}

func TestMirrorFollowsEngineActivationRollbackAndArchive(t *testing.T) {
	testMirrorFollowsEngineActivationRollbackAndArchive(t, testutil.DB(t))
}

func testMirrorFollowsEngineActivationRollbackAndArchive(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	// alpha v5 and beta v2 exist only in the console; beta v1 is a console row with the engine's prompt; gamma v1 came in without an engine id
	if _, err := d.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		('alpha',5,'console five','console',$1,true,false,false),
		('beta',1,'beta one','console',$1,false,false,false),
		('beta',2,'beta two','console',$1,true,false,false),
		('gamma',1,'gamma one','manual',$1,true,false,false)`, created); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"alpha", 1, "alpha one", 0}, [4]any{"alpha", 2, "alpha two", 0}, [4]any{"beta", 1, "beta one", 0}, [4]any{"gamma", 1, "gamma one", 0})
	engine, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	for _, step := range []struct{ name, engine, console, active, archived string }{
		{name: "save", active: "alpha5 beta2"},
		{name: "activate", engine: `UPDATE strategies SET active=1 WHERE id IN (1,3)`, active: "alpha1 beta1"},
		{name: "activate a newer version", engine: `UPDATE strategies SET active=(id=2) WHERE name='alpha'`, active: "alpha2 beta1"},
		{name: "roll back", engine: `UPDATE strategies SET active=(id=1) WHERE name='alpha'`, active: "alpha1 beta1"},
		{name: "console activates its own version", console: `UPDATE strategies SET active=(version=5) WHERE name='alpha'`, active: "alpha1 beta1"},
		{name: "console activates an engine version", console: `UPDATE strategies SET active=(version=2) WHERE name='alpha'`, active: "alpha1 beta1"},
		{name: "archive", engine: `UPDATE strategies SET active=0, archived=1 WHERE id IN (1,3)`, archived: "alpha1 beta1"},
		{name: "console restores", console: `UPDATE strategies SET archived=false`, archived: "alpha1 beta1"},
		{name: "recreate and activate", engine: `UPDATE strategies SET id=5, active=1 WHERE id=2`, active: "alpha2", archived: "alpha1 beta1"},
	} {
		if step.engine != "" {
			if _, err := engine.Exec(step.engine); err != nil {
				t.Fatal(err)
			}
		}
		if step.console != "" {
			if _, err := d.ExecContext(ctx, step.console); err != nil {
				t.Fatal(err)
			}
		}
		if rep, err := Mirror(ctx, d, path); err != nil || len(rep.Clashes) != 0 {
			t.Fatalf("%s: %+v %v", step.name, rep, err)
		}
		var active, archived string
		if err := d.QueryRowContext(ctx, `SELECT COALESCE(string_agg(name||version, ' ' ORDER BY name, version) FILTER (WHERE active),''),
			COALESCE(string_agg(name||version, ' ' ORDER BY name, version) FILTER (WHERE archived),'') FROM strategies`).Scan(&active, &archived); err != nil || active != step.active || archived != step.archived {
			t.Fatalf("%s: active %q archived %q %v, want %q %q", step.name, active, archived, err, step.active, step.archived)
		}
	}
}

func TestMirrorClashesWithLocalChatDraftButSyncsImportedChat(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	path := filepath.Join(t.TempDir(), "engine.db")
	engineDB(t, path, [4]any{"trend", 1, "original", 1}, [4]any{"other", 1, "imported", 0})
	engine, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if _, err := engine.Exec(`UPDATE strategies SET created_by='chat' WHERE name='other'`); err != nil {
		t.Fatal(err)
	}
	if _, err := Mirror(ctx, d, path); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated,instrument,granularity)
		VALUES ('trend',2,'Wait for a confirmed breakout','chat',$1,false,false,true,'EUR/USD','M5')`, created); err != nil {
		t.Fatal(err)
	}
	engineDB(t, path, [4]any{"trend", 2, "Wait for a confirmed breakout", 1})
	if _, err := engine.Exec(`UPDATE strategies SET active=(name='other' OR version=2), instrument='WTICO/USD', granularity='M5', dedicated=1`); err != nil {
		t.Fatal(err)
	}
	rep, err := Mirror(ctx, d, path)
	if err != nil || !reflect.DeepEqual(rep.Clashes, []Clash{{"trend", 1}, {"trend", 2}}) {
		t.Fatalf("clashes: %+v %v", rep, err)
	}
	var count int
	err = d.QueryRow(`SELECT count(*) FROM strategies WHERE (version=1 AND active)
		OR (name='trend' AND version=2 AND NOT active AND engine_id IS NULL)`).Scan(&count)
	if err != nil || count != 3 {
		t.Fatalf("expected both v1s active and draft untouched: %s %v", dump(t, d), err)
	}
}

func TestMirrorNeverTouchesAClashedName(t *testing.T) {
	testMirrorNeverTouchesAClashedName(t, testutil.DB(t))
}

func testMirrorNeverTouchesAClashedName(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	// alpha v1 is mirrored, alpha v2 clashes, alpha v4 lacks its engine id, the engine deleted alpha v5 and v6 and only v6
	// is released yet; Trend differs from the engine's trend only in case
	if _, err := d.ExecContext(ctx, `INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		(1,'alpha',1,'alpha one','manual',$1,false,false,false),
		(NULL,'alpha',2,'console two','console',$1,false,false,false),
		(NULL,'alpha',4,'alpha four','manual',$1,false,false,false),
		(50,'alpha',5,'alpha five','manual',$1,true,false,false),
		(-60,'alpha',6,'alpha six','manual',$1,false,false,false),
		(NULL,'Trend',1,'trend one','console',$1,true,false,false)`, created); err != nil {
		t.Fatal(err)
	}
	before := dump(t, d)
	path := filepath.Join(t.TempDir(), "engine.db")
	// the engine activated alpha v1, which comes before the clash
	engineDB(t, path, [4]any{"alpha", 1, "alpha one", 1}, [4]any{"alpha", 2, "engine two", 0}, [4]any{"alpha", 3, "alpha three", 0}, [4]any{"alpha", 4, "alpha four", 0},
		[4]any{"trend", 1, "trend one", 1}, [4]any{"trend", 2, "trend two", 0})
	rep, err := Mirror(ctx, d, path)
	want := MirrorReport{Source: 6, Clashes: []Clash{{"alpha", 1}, {"alpha", 2}, {"alpha", 3}, {"alpha", 4}, {"trend", 1}, {"trend", 2}}, Recreated: []Clash{}}
	if err != nil || !reflect.DeepEqual(rep, want) {
		t.Fatalf("%+v %v, want %+v", rep, err, want)
	}
	if after := dump(t, d); after != before {
		t.Fatalf("a clashed name changed:\n%s\n%s", before, after)
	}
}
