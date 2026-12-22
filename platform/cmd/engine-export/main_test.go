package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// TestMain runs the command itself when a test starts this binary again, so the test sees the real exit code.
func TestMain(m *testing.M) {
	if os.Getenv("ENGINE_EXPORT_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

const (
	perCombo = `{"enabled":true,"riskPct":1,"bots":{"EUR/USD|M5":{"enabled":true,"strategyName":"alpha"},"BCO/USD|H1":{"enabled":true,"strategyName":"beta"}}}`
	flat     = `{"enabled":true,"riskPct":1}`
)

// stores is one disposable pair of stacks. Every path is inside root.
type stores struct{ root, goDB, engine, settings string }

func (s stores) out(name string) string { return filepath.Join(s.root, name) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func node(t *testing.T, mode, path string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "testdata/read.mjs", mode, path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node read.mjs %s needs node:sqlite: %v %s", mode, err, stderr.String())
	}
	return out
}

// withGo opens the Go store as the api does and closes it cleanly, so no side file remains.
func (s stores) withGo(t *testing.T, fn func(*sql.DB)) {
	t.Helper()
	d, release, err := db.OpenStack(t.Context(), s.goDB, "test")
	must(t, err)
	defer release()
	fn(d)
}

func (s stores) sql(t *testing.T, path, query string) {
	t.Helper()
	d, err := sql.Open("sqlite", path)
	must(t, err)
	defer d.Close()
	_, err = d.Exec(query)
	must(t, err)
}

// seed mirrors an engine store to Go, then edits both sides.
func seed(t *testing.T, bot string) stores {
	t.Helper()
	root := t.TempDir()
	s := stores{root, filepath.Join(root, "ms.db"), filepath.Join(root, "candles.db"), filepath.Join(root, "settings.json")}
	t.Setenv("TMPDIR", t.TempDir())
	node(t, "seed", s.engine)
	must(t, os.WriteFile(s.settings, []byte(`{"backupDir":"/seed/backups?a&b","bigNumber":9007199254740993,"OPENAI_API_KEY":"seed-old-key","ANTHROPIC_API_KEY":"seed-removed-key",
		"model":"seed-old-model","watchers":"EUR/USD|M5,BCO/USD|H1","notesFile":"/seed/notes.md","noTradeGateEnabled":true,
		"jobOwner.alerts":"go","botModelCalls":true,"bot":`+bot+`}`), 0o644))
	s.withGo(t, func(d *sql.DB) {
		ctx := t.Context()
		mirror := func() {
			_, err := strategy.Mirror(ctx, d, s.engine)
			must(t, err)
			_, err = memory.Mirror(ctx, d, s.engine)
			must(t, err)
			_, err = prompt.Mirror(ctx, d, s.engine)
			must(t, err)
		}
		mirror()
		_, err := settings.Import(ctx, d, s.settings)
		must(t, err)
		node(t, "later", s.engine)
		// Go releases the version that the engine deleted.
		_, err = d.ExecContext(ctx, `UPDATE strategies SET engine_id=-engine_id WHERE name='gone'`)
		must(t, err)

		_, _, err = settings.Write(ctx, d, settings.FromAPI, map[string]any{"OPENAI_API_KEY": "seed-new-key", "ANTHROPIC_API_KEY": nil,
			"model": "seed-new-model", settings.NoTradeGate: true}, nil)
		must(t, err)
		_, _, err = settings.Write(ctx, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): "go", settings.BotModelCalls: true}, nil)
		must(t, err)

		_, err = d.ExecContext(ctx, `UPDATE strategies SET active=0 WHERE name='alpha';
			UPDATE strategies SET archived=1 WHERE name='alpha' AND version=1;
			INSERT INTO strategies (name,version,prompt,spec,instruments,created_by,created_at,active,archived,dedicated)
				VALUES ('alpha',3,'go alpha three strategy prompt','{"schema_version": 1}','EUR/USD|M5','console','2026-03-01T10:00:00.123456Z',1,0,0)`)
		must(t, err)

		_, err = memory.Edit(ctx, d, 1, "go memory one")
		must(t, err)
		must(t, memory.Archive(ctx, d, 2))
		must(t, memory.Reweight(ctx, d, 3, 5))
		_, err = memory.Save(ctx, d, "go memory local", nil, nil)
		must(t, err)
		// The engine does not hold this id, and it is the next id that the engine table assigns.
		_, err = d.ExecContext(ctx, `INSERT INTO standing_rules (source_key,content,weight,source,archived,created_at,updated_at)
			VALUES ('memory:5','go memory five',2,'chat',0,'2026-03-01T10:00:00.000000Z','2026-03-01T10:00:00.000000Z')`)
		must(t, err)

		p, err := prompt.Save(ctx, d, "filter", "go filter two", "manual")
		must(t, err)
		_, err = prompt.SetActive(ctx, d, p.ID, true)
		must(t, err)
		var id int64
		must(t, d.QueryRowContext(ctx, `SELECT id FROM prompt_versions WHERE gate='recheck'`).Scan(&id))
		_, err = prompt.SetActive(ctx, d, id, true)
		must(t, err)
	})
	return s
}

func (s stores) command(ctx context.Context, out string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-db", s.goDB, "-sqlite", s.engine, "-settings", s.settings, "-out", out)
	cmd.Env = append(os.Environ(), "ENGINE_EXPORT_MAIN=1")
	return cmd
}

// export runs the command and returns all of its output.
func (s stores) export(t *testing.T, out string, wantCode int) string {
	t.Helper()
	cmd := s.command(t.Context(), out)
	b, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode {
		t.Fatalf("exit %v, want %d: %s", err, wantCode, b)
	}
	return string(b)
}

// files maps each file under dir to its bytes, mode and modification time.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		must(t, err)
		fi, err := e.Info()
		must(t, err)
		out[e.Name()] = fmt.Sprintf("%v %d %x", fi.Mode(), fi.ModTime().UnixNano(), sha256.Sum256(b))
	}
	return out
}

// unchanged compares the source files. SQLite may add its two side files next to a closed WAL store; the log is then empty.
func (s stores) unchanged(t *testing.T, before map[string]string) {
	t.Helper()
	after := files(t, s.root)
	if fi, err := os.Stat(s.goDB + "-wal"); err == nil && before["ms.db-wal"] == "" {
		same(t, "bytes in the new log", fi.Size(), int64(0))
		delete(after, "ms.db-wal")
		delete(after, "ms.db-shm")
	}
	same(t, "source files", after, before)
}

// dump returns every row of a query as text.
func dump(t *testing.T, path, query string) []string {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	must(t, err)
	defer d.Close()
	rows, err := d.Query(query)
	must(t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	must(t, err)
	out := []string{}
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		must(t, rows.Scan(ptrs...))
		out = append(out, fmt.Sprintf("%v", vals))
	}
	must(t, rows.Err())
	return out
}

func readSettings(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	must(t, err)
	var m map[string]any
	must(t, json.Unmarshal(b, &m))
	return m
}

type nodeView struct {
	Strategies []map[string]any
	Memories   []map[string]any
	Prompts    []map[string]any
	Active     map[string]int
	Bots       map[string]struct{ Enabled, Configured bool }
}

func readNode(t *testing.T, dir string) nodeView {
	t.Helper()
	var v nodeView
	must(t, json.Unmarshal(node(t, "read", dir), &v))
	return v
}

func texts(rows []map[string]any, keys ...string) []string {
	out := []string{}
	for _, r := range rows {
		parts := []string{}
		for _, k := range keys {
			parts = append(parts, fmt.Sprint(r[k]))
		}
		out = append(out, strings.Join(parts, "|"))
	}
	slices.Sort(out)
	return out
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func TestExportCarriesTheGoEditsToTheEngine(t *testing.T) {
	s := seed(t, perCombo)
	before, out := files(t, s.root), s.out("export")
	report := s.export(t, out, 0)

	s.unchanged(t, before)
	for _, secret := range []string{"seed-", "/seed/", "strategy prompt", "schema_version", "memory one", "memory local", "filter two"} {
		if strings.Contains(report, secret) {
			t.Errorf("the output holds the stored value %q: %s", secret, report)
		}
	}
	for _, want := range []string{"OPENAI_API_KEY", "backupDir", "paper book", "rechecks"} {
		if !strings.Contains(report, want) {
			t.Errorf("the output misses %q: %s", want, report)
		}
	}
	var rep struct{ Rows map[string]counts }
	must(t, json.Unmarshal([]byte(report), &rep))
	same(t, "row counts", rep.Rows, map[string]counts{"strategies": {3, 2}, "memories": {3, 2}, "gate_prompts": {2, 1}})
	for _, name := range []string{"settings.json", "candles.db"} {
		fi, err := os.Stat(filepath.Join(out, name))
		must(t, err)
		same(t, name+" mode", fi.Mode().Perm(), os.FileMode(0o600))
	}
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	must(t, err)
	same(t, "private copies left behind", len(left), 0)

	for _, table := range []string{"portfolio", "positions", "bot_trades", "bot_journal"} {
		book := dump(t, s.engine, "SELECT * FROM "+table)
		if len(book) == 0 && table != "bot_trades" {
			t.Errorf("the fixture holds no %s row", table)
		}
		same(t, table, dump(t, filepath.Join(out, "candles.db"), "SELECT * FROM "+table), book)
	}

	got := readSettings(t, out)
	same(t, "settings", got, map[string]any{
		"backupDir": "/seed/backups?a&b", "bigNumber": float64(9007199254740993), "OPENAI_API_KEY": "seed-new-key", "model": "seed-new-model",
		"watchers": "EUR/USD|M5,BCO/USD|H1", "notesFile": "/seed/notes.md",
		"bot": map[string]any{"enabled": false, "riskPct": 1.0, "bots": map[string]any{
			"EUR/USD|M5": map[string]any{"enabled": false, "strategyName": "alpha"},
			"BCO/USD|H1": map[string]any{"enabled": false, "strategyName": "beta"}}}})
	raw, err := os.ReadFile(filepath.Join(out, "settings.json"))
	must(t, err)
	if !bytes.Contains(raw, []byte("9007199254740993")) {
		t.Error("an unknown key must keep its exact value")
	}

	v := readNode(t, out)
	// Every Go row as stored, then the rows that only the engine holds.
	want := dump(t, s.goDB, `SELECT concat_ws('|', name, version, prompt, coalesce(spec,'<nil>'), coalesce(instruments,'<nil>'), coalesce(instrument,'<nil>'),
		coalesce(granularity,'<nil>'), dedicated, created_by, substr(created_at,1,23)||'Z', active, archived) FROM strategies`)
	nodeOnly := dump(t, s.engine, `SELECT concat_ws('|', name, version, prompt, '<nil>', '<nil>', '<nil>', '<nil>', dedicated, created_by, created_at, 0, archived)
		FROM strategies WHERE name='solo' OR (name='beta' AND version=2)`)
	same(t, "rows that only the engine holds", len(nodeOnly), 2)
	compare := func(what string, got, want []string) {
		t.Helper()
		for i := range want {
			want[i] = strings.TrimSuffix(strings.TrimPrefix(want[i], "["), "]")
		}
		slices.Sort(want)
		same(t, what, got, want)
	}
	compare("strategies", texts(v.Strategies, "name", "version", "prompt", "spec", "instruments", "instrument", "granularity", "dedicated",
		"created_by", "created_at", "active", "archived"), append(want, nodeOnly...))
	compare("memories", texts(v.Memories, "content", "weight", "source", "archived", "created_at", "updated_at"), append(
		dump(t, s.goDB, `SELECT concat_ws('|', content, weight, source, archived, substr(created_at,1,23)||'Z', substr(updated_at,1,23)||'Z') FROM standing_rules`),
		dump(t, s.engine, `SELECT concat_ws('|', content, weight, source, archived, created_at, updated_at) FROM memories WHERE id=4`)...))
	compare("gate prompts", texts(v.Prompts, "gate", "version", "prompt", "created_by", "created_at", "active"), append(
		dump(t, s.goDB, `SELECT concat_ws('|', gate, version, prompt, created_by, substr(created_at,1,23)||'Z', active) FROM prompt_versions`),
		dump(t, s.engine, `SELECT concat_ws('|', gate, version, prompt, created_by, created_at, 0) FROM gate_prompts WHERE gate='recheck' AND version=2`)...))
	same(t, "active versions", v.Active, map[string]int{"alpha": 3, "beta": 1, "gone": 0, "solo": 0, "filter": 2, "recheck": 1})
	active := map[any]int{}
	for _, r := range append(v.Strategies, v.Prompts...) {
		key := r["name"]
		if key == nil {
			key = r["gate"]
		}
		if r["active"] == 1.0 {
			active[key]++
		}
	}
	same(t, "active rows per name and gate", active, map[any]int{"alpha": 1, "beta": 1, "filter": 1, "recheck": 1})

	// A matched row keeps the engine id, which journal rows and old bot settings refer to.
	ids := func(path string) []string {
		return dump(t, path, `SELECT 's', id, name, version FROM strategies WHERE id<=3 UNION ALL SELECT 'g', id, gate, version FROM gate_prompts WHERE id<=3
			UNION ALL SELECT 'm', id, '', 0 FROM memories WHERE id<=4 ORDER BY 1, 2`)
	}
	same(t, "engine ids", ids(filepath.Join(out, "candles.db")), ids(s.engine))
}

func TestExportDisablesEveryBot(t *testing.T) {
	for name, bot := range map[string]string{"flat": flat, "per combo": perCombo} {
		t.Run(name, func(t *testing.T) {
			s := seed(t, bot)
			// The seed must trade before the export, else the check below proves nothing.
			b, err := os.ReadFile(s.settings)
			must(t, err)
			live := s.out("live")
			must(t, os.Mkdir(live, 0o700))
			must(t, os.WriteFile(filepath.Join(live, "settings.json"), b, 0o600))
			s.sql(t, s.engine, `VACUUM INTO '`+filepath.Join(live, "candles.db")+`'`)
			s.export(t, s.out("export"), 0)
			for dir, want := range map[string]bool{live: true, s.out("export"): false} {
				bots := readNode(t, dir).Bots
				if len(bots) != 2 {
					t.Fatalf("bots of %s: %v", dir, bots)
				}
				for combo, b := range bots {
					if b.Enabled != want {
						t.Errorf("%s in %s: enabled %t, want %t", combo, filepath.Base(dir), b.Enabled, want)
					}
				}
			}
		})
	}
}

func TestExportDropsAnEnabledBotThatGoDoesNotHold(t *testing.T) {
	s := seed(t, flat) // the old file keeps its enabled bot
	s.withGo(t, func(d *sql.DB) {
		_, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"bot": nil}, nil)
		must(t, err)
	})
	s.export(t, s.out("export"), 0)
	if bot, ok := readSettings(t, s.out("export"))["bot"]; ok {
		t.Errorf("the export holds the bot of the old file: %v", bot)
	}
}

func TestExportReadsAStoreWithoutItsSideFiles(t *testing.T) {
	s := seed(t, flat)
	var mode string
	d, err := sql.Open("sqlite", s.goDB)
	must(t, err)
	must(t, d.QueryRow(`PRAGMA journal_mode`).Scan(&mode))
	must(t, d.Close())
	same(t, "journal mode", mode, "wal")
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(s.goDB + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s exists: %v", suffix, err)
		}
	}
	before := files(t, s.root)
	s.export(t, s.out("export"), 0)
	s.unchanged(t, before)
}

func TestExportRefusesWithoutWritingAFolder(t *testing.T) {
	s := seed(t, flat)
	taken := s.out("taken")
	must(t, os.Mkdir(taken, 0o700))
	must(t, os.WriteFile(filepath.Join(taken, "mine"), []byte("x"), 0o600))
	if got := s.export(t, taken, 1); !strings.Contains(got, "exists; run the export again with a new folder in -out") {
		t.Errorf("an existing folder: %s", got)
	}
	same(t, "files of the existing folder", len(files(t, taken)), 1)
	s.export(t, "", 2)

	refused := func(what string, s stores, want string) {
		t.Helper()
		got := s.export(t, s.out("refused"), 1)
		if !strings.Contains(got, want) || strings.Contains(got, "seed-") {
			t.Errorf("%s: %s", what, got)
		}
		if _, err := os.Stat(s.out("refused")); !os.IsNotExist(err) {
			t.Errorf("%s left a folder: %v", what, err)
		}
	}
	empty := s
	empty.goDB = s.out("empty.db")
	empty.withGo(t, func(*sql.DB) {})
	refused("a Go store without settings", empty, "holds no settings")
	broken := s
	broken.settings = s.out("broken.json")
	for _, text := range []string{`{"OPENAI_API_KEY":"seed-`, `null`} {
		must(t, os.WriteFile(broken.settings, []byte(text), 0o600))
		refused("a damaged settings file", broken, "not a JSON object")
	}
	for _, missing := range []stores{{s.root, s.out("none"), s.engine, s.settings}, {s.root, s.goDB, s.out("none"), s.settings}, {s.root, s.goDB, s.engine, s.out("none")}} {
		refused("a missing source", missing, "no such file")
	}
}

func TestExportKeepsOneActiveVersionWhenGoHoldsTwo(t *testing.T) {
	s := seed(t, flat)
	s.withGo(t, func(d *sql.DB) {
		_, err := d.Exec(`UPDATE strategies SET active=1 WHERE name='alpha'`)
		must(t, err)
	})
	s.export(t, s.out("export"), 0)
	same(t, "active alpha versions", dump(t, filepath.Join(s.out("export"), "candles.db"), `SELECT version FROM strategies WHERE name='alpha' AND active=1`), []string{"[3]"})
}

func TestExportRepeats(t *testing.T) {
	s := seed(t, perCombo)
	content := func(name string) []string {
		out := []string{fmt.Sprint(readSettings(t, s.out(name)))}
		path := filepath.Join(s.out(name), "candles.db")
		for _, row := range dump(t, path, `SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name`) {
			table := strings.Trim(row, "[]")
			out = append(out, table)
			out = append(out, dump(t, path, "SELECT rowid, * FROM "+table+" ORDER BY rowid")...)
		}
		return out
	}
	s.export(t, s.out("one"), 0)
	s.export(t, s.out("two"), 0)
	same(t, "a repeated export", content("two"), content("one"))

	first := files(t, s.out("one"))
	s.withGo(t, func(d *sql.DB) {
		_, err := memory.Edit(t.Context(), d, 1, "go memory later")
		must(t, err)
	})
	s.export(t, s.out("three"), 0)
	same(t, "the first folder", files(t, s.out("one")), first)
	if !slices.ContainsFunc(content("three"), func(r string) bool { return strings.Contains(r, "go memory later") }) {
		t.Error("the later export misses the later edit")
	}
}

// restore runs a copy of backup.sh inside a scratch repository, so the script resolves every path below that folder.
// The stand-in launchctl and lsof report no engine job and no holder, and the real ones are never called.
func restore(t *testing.T, from string) (data string, output string, err error) {
	t.Helper()
	root := t.TempDir()
	data = filepath.Join(root, "main", "data")
	scripts, bin := filepath.Join(root, "main", "platform", "scripts"), filepath.Join(root, "bin")
	for _, dir := range []string{data, scripts, bin} {
		must(t, os.MkdirAll(dir, 0o700))
	}
	for _, name := range []string{"backup.sh", "main-root.sh"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
		must(t, err)
		must(t, os.WriteFile(filepath.Join(scripts, name), b, 0o700))
	}
	for _, name := range []string{"launchctl", "lsof"} {
		must(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o700))
	}
	must(t, os.WriteFile(filepath.Join(data, "settings.json"), []byte(`{"old":true}`), 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	// A fresh environment: an inherited GIT_DIR would point the script at another checkout.
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root}
	run := func(stdin, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env, cmd.Dir, cmd.Stdin = env, root, strings.NewReader(stdin)
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	if out, err := run("", "git", "init", "-q", filepath.Join(root, "main")); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	output, err = run("restore\n", "bash", filepath.Join(scripts, "backup.sh"), "restore-sqlite", from)
	return data, output, err
}

func TestAnInterruptedExportCannotBeRestored(t *testing.T) {
	s := seed(t, perCombo)
	// The memory step never ends, so the test stops the command after candles.db exists and before the marker.
	s.sql(t, s.engine, `CREATE VIEW endless AS WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT i FROM n;
		CREATE TRIGGER halt BEFORE INSERT ON memories BEGIN SELECT count(*) FROM endless; END`)
	cut := s.out("cut")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := s.command(ctx, cut)
	must(t, cmd.Start())
	for ctx.Err() == nil {
		// The rollback journal exists only inside the write transaction.
		if _, err := os.Stat(filepath.Join(cut, "candles.db-journal")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, cmd.Process.Signal(syscall.SIGTERM))
	if err := cmd.Wait(); err == nil || ctx.Err() != nil {
		t.Fatalf("the interrupted command must fail in time: %v", err)
	}
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	must(t, err)
	same(t, "private copies left behind", len(left), 0)
	if _, ok := files(t, cut)["candles.db"]; !ok {
		t.Fatal("the command stopped before it wrote candles.db")
	}
	if _, ok := files(t, cut)[marker]; ok {
		t.Fatal("the interrupted export holds the marker")
	}
	data, output, err := restore(t, cut)
	if err == nil || !strings.Contains(output, "backup-dir containing "+marker) {
		t.Fatalf("restore-sqlite must refuse the folder: %v %s", err, output)
	}
	same(t, "files after the refusal", slices.Collect(maps.Keys(files(t, data))), []string{"settings.json"})

	s.sql(t, s.engine, `DROP TRIGGER halt; DROP VIEW endless`)
	again := s.out("again")
	s.export(t, again, 0)
	data, output, err = restore(t, again)
	if err != nil {
		t.Fatalf("restore-sqlite must accept the second export: %v %s", err, output)
	}
	same(t, "restored settings", readSettings(t, data), readSettings(t, again))
	same(t, "restored active versions", readNode(t, data).Active, map[string]int{"alpha": 3, "beta": 1, "gone": 0, "solo": 0, "filter": 2, "recheck": 1})
}
