package prompt

import (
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

func TestMigrationKeepsImportedVersions(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "platform.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"001_schema.sql", "002_cycle_cursor.sql", "003_news.sql", "004_memories.sql"} {
		q, err := fs.ReadFile(migrations.SQLite, name)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(q))
	}
	exec(`PRAGMA user_version=4;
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
	exec("VACUUM")
	local, err := Save(ctx, d, "filter", "local", "manual")
	if err != nil || local.Version != 2 {
		t.Fatal(local, err)
	}
	g, err = List(ctx, d)
	if err != nil || g["filter"].PromptVersion != 1 || g["filter"].Drafts[0].Saved != local ||
		g["filter"].Drafts[1].Saved != (Saved{ID: 1, Gate: "filter", Version: 1}) {
		t.Fatal(g, err)
	}
}
