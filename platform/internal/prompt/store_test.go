package prompt

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

func TestVersions(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	full := strings.Repeat("😀", 2000)
	for _, bad := range []struct {
		gate, text, by string
		want           error
	}{
		{"bot", "x", "manual", ErrGate},
		{"filter", " \ufeff", "manual", ErrPrompt},
		{"recheck", full + "x", "chat", ErrPrompt},
		{"filter", "x", "robot", ErrCreator},
	} {
		if _, err := Save(ctx, d, bad.gate, bad.text, bad.by); err != bad.want {
			t.Fatal(err)
		}
	}
	save := func(gate, text string) Saved {
		t.Helper()
		s, err := Save(ctx, d, gate, text, "chat")
		if err != nil || s.ID < 1 {
			t.Fatal(s, err)
		}
		return s
	}
	set := func(id int64, active bool) {
		t.Helper()
		if _, err := SetActive(ctx, d, id, active); err != nil {
			t.Fatal(err)
		}
	}
	a := save("filter", "\ufeffa  b\n")
	b := save("recheck", full)
	set(a.ID, true)
	set(b.ID, true)
	c := save("filter", "c")
	set(c.ID, false)
	for _, active := range []bool{true, false} {
		if _, err := SetActive(ctx, d, 99, active); err != ErrUnknown {
			t.Fatal(err)
		}
	}
	gates, err := List(ctx, d)
	if err != nil || gates["filter"].Prompt != "a  b"+filterSuffix || gates["filter"].Drafts[0].Saved != c ||
		c.Version != 2 || b.Version != 1 || gates["recheck"].Prompt != full+recheckSuffix {
		t.Fatal(gates, err)
	}
	done := make(chan error, 2)
	for _, id := range []int64{a.ID, c.ID} {
		go func() {
			_, err := SetActive(ctx, d, id, true)
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	gates, err = List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	rows := gates["filter"].Drafts
	if rows[0].Active+rows[1].Active != 1 {
		t.Fatal(rows)
	}
	set(rows[1-rows[0].Active].ID, false)
	gates, err = List(ctx, d)
	if err != nil || gates["filter"].Prompt != filterRules+filterSuffix || gates["filter"].PromptVersion != "builtin" ||
		gates["recheck"].PromptVersion != 1 {
		t.Fatal(gates, err)
	}
}

func TestMirror(t *testing.T) {
	ctx := t.Context()
	open := func(path string) *sql.DB {
		d, err := db.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return d
	}
	exec := func(d *sql.DB, q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "engine.db")
	src, d := open(path), open(filepath.Join(t.TempDir(), "platform.db"))
	for _, name := range []string{"001_schema.sql", "002_cycle_cursor.sql", "003_news.sql", "004_memories.sql"} {
		q, err := fs.ReadFile(migrations.SQLite, name)
		if err != nil {
			t.Fatal(err)
		}
		exec(d, string(q))
	}
	exec(d, `PRAGMA user_version=4;
		INSERT INTO prompt_versions VALUES('filter',1,'one','manual','2026-01-01T00:00:00.000000Z',1),
		('recheck',2,'old','manual','2026-01-01T00:00:00.000000Z',1),
		('recheck',3,'newer','chat','2026-01-01T00:00:00.000000Z',1)`)
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	g, err := List(ctx, d)
	if err != nil || len(g["recheck"].Drafts) != 2 || g["recheck"].PromptVersion != "builtin" || g["filter"].PromptVersion != 1 {
		t.Fatal(g, err)
	}
	exec(src, `CREATE TABLE gate_prompts(id INTEGER PRIMARY KEY,gate TEXT,version INTEGER,prompt TEXT,created_by TEXT,created_at TEXT,active INTEGER);
		INSERT INTO gate_prompts VALUES(9,'filter',1,'one','manual','2026-01-01T00:00:00Z',1),
		(10,'filter',2,'two','chat','2026-01-02T00:00:00Z',0)`)
	for _, invalid := range []struct {
		version int
		text    string
	}{
		{3, " padded "},
		{3, strings.Repeat(" ", 4000) + "x"},
		{2, "duplicate"},
	} {
		empty := testutil.DB(t)
		if _, err := src.Exec("INSERT INTO gate_prompts VALUES(11,'filter',?,?,'manual','2026-01-03T00:00:00Z',0)", invalid.version, invalid.text); err != nil {
			t.Fatal(err)
		}
		if _, err := Mirror(ctx, empty, path); err == nil {
			t.Errorf("accepted version %d with length %d", invalid.version, len(invalid.text))
		}
		if got, err := List(ctx, empty); err != nil || len(got["filter"].Drafts) != 0 {
			t.Error("invalid history left rows", err)
		}
		exec(src, "DELETE FROM gate_prompts WHERE id=11")
	}
	mirror := func(inserted, updated, skipped, clashes int) {
		t.Helper()
		r, err := Mirror(ctx, d, path)
		if err != nil || r.Inserted != inserted || r.Updated != updated || r.Skipped != skipped || len(r.Clashes) != clashes {
			t.Fatal(r, err)
		}
	}
	mirror(1, 1, 0, 0)
	exec(d, "VACUUM")
	exec(d, "CREATE TRIGGER unchanged BEFORE UPDATE ON prompt_versions BEGIN SELECT RAISE(ABORT,'unchanged'); END")
	mirror(0, 0, 2, 0)
	exec(d, "DROP TRIGGER unchanged")
	exec(src, "UPDATE gate_prompts SET active=version=2")
	mirror(0, 2, 0, 0)
	exec(src, "UPDATE gate_prompts SET active=version=1")
	mirror(0, 2, 0, 0)
	local, err := Save(ctx, d, "filter", "local", "manual")
	if err != nil {
		t.Fatal(err)
	}
	exec(src, `UPDATE gate_prompts SET active=0;
		INSERT INTO gate_prompts VALUES(11,'filter',3,'different','manual','2026-01-03T00:00:00Z',1),
		(12,'recheck',2,'old','manual','2026-01-01T00:00:00Z',0),
		(13,'recheck',3,'newer','chat','2026-01-01T00:00:00Z',1)`)
	mirror(0, 2, 0, 3)
	g, err = List(ctx, d)
	if err != nil || g["recheck"].PromptVersion != 3 || g["filter"].PromptVersion != 1 ||
		len(g["recheck"].Drafts) != 2 || g["recheck"].Drafts[1].Active != 0 ||
		g["filter"].Drafts[0].Saved != local || g["filter"].Drafts[0].Prompt != "local" {
		t.Fatal(g, err)
	}
	var id int64
	if err := d.QueryRow("SELECT id FROM prompt_versions WHERE engine_id=9").Scan(&id); err != nil || id != 1 {
		t.Fatal(id, err)
	}
	exec(src, "UPDATE gate_prompts SET active=2")
	if _, err := Mirror(ctx, d, path); err == nil {
		t.Fatal("invalid active accepted")
	}
}
