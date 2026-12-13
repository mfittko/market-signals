package memory

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

func TestStandingRules(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	m, err := Save(ctx, d, " \ufeffA\n\tB\u0085\u00a0C ", nil, nil)
	if err != nil || m.ID <= 0 || m.Content != "A B\u0085 C" || m.Weight != 3 || m.Source != "chat" {
		t.Fatalf("%+v %v", m, err)
	}
	before, err := List(ctx, d)
	if err != nil || len(before.Active) != 1 {
		t.Fatal(before, err)
	}
	for _, bad := range []string{" \ufeff", strings.Repeat("😀", 250) + "x"} {
		if _, err := Save(ctx, d, bad, nil, nil); err != ErrContent {
			t.Fatal(err)
		}
		if _, err := Edit(ctx, d, m.ID, bad); err != ErrContent {
			t.Fatal(err)
		}
	}
	for _, bad := range []int{0, 6} {
		if _, err := Save(ctx, d, "x", &bad, nil); err != ErrWeight {
			t.Fatal(err)
		}
		if err := Reweight(ctx, d, m.ID, bad); err != ErrWeight {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "robot"} {
		if _, err := Save(ctx, d, "x", nil, &bad); err != ErrSource {
			t.Fatal(err)
		}
	}
	_, editErr := Edit(ctx, d, 99, "a")
	if editErr != ErrUnknown || Archive(ctx, d, 99) != ErrUnknown || Reweight(ctx, d, 99, 1) != ErrUnknown {
		t.Fatal("unknown id")
	}
	if got, err := List(ctx, d); err != nil || !reflect.DeepEqual(got, before) {
		t.Fatal(got, err)
	}
	if err := Archive(ctx, d, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := List(ctx, d); err != nil || len(got.Active) != 0 || got.ArchivedCount != 1 {
		t.Fatal(got, err)
	}
}

func TestNodeContextGolden(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	check := func(want string) {
		t.Helper()
		got, err := Context(ctx, d)
		if err != nil || got != want {
			t.Fatalf("context %q want %q err %v", got, want, err)
		}
	}
	check("")
	save := func(content string, weight int) int64 {
		t.Helper()
		m, err := Save(ctx, d, content, &weight, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	if err := Archive(ctx, d, save("hidden", 5)); err != nil {
		t.Fatal(err)
	}
	check("")
	save("short", 1)
	last := save(strings.Repeat("x", 177), 3)
	a, b := strings.Repeat("😀", 250), strings.Repeat("b", 500)
	first := save(a+"  ", 5)
	save(b, 5)
	if _, err := d.Exec("UPDATE standing_rules SET updated_at='2001-01-01T00:00:00.000000Z' WHERE id=?", first); err != nil {
		t.Fatal(err)
	}
	top := "- [w5] " + b + "\n- [w5] " + a
	check(top + "\n- [w3] " + strings.Repeat("x", 177))
	if _, err := Edit(ctx, d, last, strings.Repeat("x", 178)); err != nil {
		t.Fatal(err)
	}
	check(top)
	if _, err := d.Exec("UPDATE standing_rules SET updated_at='2001-01-01T00:00:00.000000Z'"); err != nil {
		t.Fatal(err)
	}
	check("- [w5] " + a + "\n- [w5] " + b)
}

func TestMirrorExistingRules(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "engine ?#%.db")
	src, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	exec := func(d *sql.DB, q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(src, `CREATE TABLE memories(id INTEGER PRIMARY KEY, content TEXT, weight INTEGER, source TEXT, archived INTEGER, created_at TEXT, updated_at TEXT);
		INSERT INTO memories VALUES(1,'old',2,'chat',0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "platform.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, file := range []string{"001_schema.sql", "002_cycle_cursor.sql", "003_news.sql"} {
		schema, err := fs.ReadFile(migrations.SQLite, file)
		if err != nil {
			t.Fatal(err)
		}
		exec(d, string(schema))
	}
	exec(d, `PRAGMA user_version=3;
		INSERT INTO standing_rules VALUES('memory:1','old',2,'chat',0,'2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z'),
		('memory:8','hidden',3,'manual',1,'2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`)
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	local, err := Save(ctx, d, "local", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mirror := func(want MirrorReport) {
		t.Helper()
		if got, err := Mirror(ctx, d, path); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	mirror(MirrorReport{Source: 1, Skipped: 1})
	if _, err := Edit(ctx, d, 1, "local edit"); err != nil {
		t.Fatal(err)
	}
	mirror(MirrorReport{Source: 1, Updated: 1})
	mirror(MirrorReport{Source: 1, Skipped: 1})
	exec(src, `UPDATE memories SET content='edited', weight=5, updated_at='2026-02-01T00:00:00Z', archived=1;
		INSERT INTO memories VALUES(2,'new',1,'manual',0,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`)
	mirror(MirrorReport{Source: 2, Inserted: 1, Updated: 1})
	exec(d, "VACUUM")
	exec(d, `CREATE TRIGGER no_updates BEFORE UPDATE ON standing_rules BEGIN SELECT RAISE(ABORT,'unchanged'); END`)
	mirror(MirrorReport{Source: 2, Skipped: 2})
	exec(d, "DROP TRIGGER no_updates")
	check := func() {
		t.Helper()
		got, err := List(ctx, d)
		if err != nil || got.ArchivedCount != 2 || len(got.Active) != 2 || got.Active[0].Saved != local || got.Active[1].Content != "new" {
			t.Fatal(got, err)
		}
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM standing_rules WHERE source_key='memory:8' AND id=2 AND archived=1
			AND content='hidden'`).Scan(&n); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if err := d.QueryRow(`SELECT count(*) FROM standing_rules WHERE source_key='memory:1' AND id=1 AND archived=1
			AND weight=5 AND content='edited' AND updated_at='2026-02-01T00:00:00.000000Z'`).Scan(&n); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	check()
	exec(src, "UPDATE memories SET content='rollback' WHERE id=1")
	for _, invalid := range []string{"weight=6", "content=' '", "archived=2", "source='robot'", "updated_at='bad'", "created_at='bad'", "id=0"} {
		exec(src, "UPDATE memories SET "+invalid+" WHERE id=2")
		if _, err := Mirror(ctx, d, path); err == nil {
			t.Fatal(invalid)
		}
		check()
		exec(src, `DELETE FROM memories WHERE id<>1;
			INSERT INTO memories VALUES(2,'new',1,'manual',0,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`)
	}
	exec(src, `CREATE TABLE duplicates AS SELECT * FROM memories;
		INSERT INTO duplicates SELECT * FROM memories WHERE id=2;
		DROP TABLE memories;
		ALTER TABLE duplicates RENAME TO memories`)
	if _, err := Mirror(ctx, d, path); err == nil {
		t.Fatal("duplicate engine id accepted")
	}
	check()
	if _, err := Mirror(ctx, d, path+".missing"); err == nil {
		t.Fatal("missing source")
	}
}
