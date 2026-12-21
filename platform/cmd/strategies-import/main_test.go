package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// TestMain runs the command itself when a test starts this binary again, so the test sees the real exit code.
func TestMain(m *testing.M) {
	if os.Getenv("STRATEGIES_IMPORT_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestExitCodeFollowsTheClashes(t *testing.T) {
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "engine.db"), filepath.Join(dir, "platform.db")
	engine, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if _, err := engine.Exec(`CREATE TABLE strategies (id INTEGER PRIMARY KEY, name, version, prompt, spec, instruments, instrument, granularity,
		dedicated DEFAULT 0, created_by DEFAULT 'manual', created_at DEFAULT '2026-01-05T00:00:00.000Z', active DEFAULT 0, archived DEFAULT 0);
		INSERT INTO strategies (id, name, version, prompt) VALUES (1,'alpha',1,'engine alpha'), (2,'beta',1,'engine beta')`); err != nil {
		t.Fatal(err)
	}
	platform := func(query string, dst ...any) {
		t.Helper()
		d, release, err := db.OpenStack(t.Context(), dest, "test")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if len(dst) == 0 {
			_, err = d.Exec(query)
		} else {
			err = d.QueryRow(query).Scan(dst...)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	platform(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES ('alpha',1,'console alpha','console','2026-01-05T00:00:00.000000Z',1,0,0)`)
	check := func(wantCode int, want strategy.MirrorReport) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-sqlite", src, "-db", dest)
		cmd.Env = append(os.Environ(), "STRATEGIES_IMPORT_MAIN=1")
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode {
			t.Fatalf("exit: %v, want %d", err, wantCode)
		}
		var rep strategy.MirrorReport
		if err := json.Unmarshal(out, &rep); err != nil || !reflect.DeepEqual(rep, want) {
			t.Fatalf("report %s %v, want %+v", out, err, want)
		}
	}

	check(1, strategy.MirrorReport{Source: 2, Inserted: 1, Clashes: []strategy.Clash{{Name: "alpha", Version: 1}}, Recreated: []strategy.Clash{}})
	var prompts string
	platform(`SELECT string_agg(prompt, ', ' ORDER BY name) FROM strategies`, &prompts)
	if prompts != "console alpha, engine beta" {
		t.Fatalf("stored prompts: %s", prompts)
	}
	if _, err := engine.Exec(`DELETE FROM strategies WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	check(0, strategy.MirrorReport{Source: 1, Skipped: 1, Clashes: []strategy.Clash{}, Recreated: []strategy.Clash{}})
}
