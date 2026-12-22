// Command engine-export writes the Go settings, strategies, memories and gate prompts into a copy of the engine files,
// so a rollback to the engine keeps the edits made in Go. It reads both stores through private copies and changes
// neither; SQLite can leave an empty -wal and a -shm next to the store of a stopped api. The new folder holds
// candles.db, settings.json and, only after both are complete, the marker that scripts/backup.sh restore-sqlite
// requires. Every bot in the exported settings is disabled.
//
//	go run ./cmd/engine-export --db .dev/ms.db --sqlite ../data/candles.db --settings ../data/settings.json --out <new folder>
//
// The report holds row counts and key names only.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// marker makes backup.sh accept the folder.
const marker = ".ms-backup"

type counts struct {
	Updated  int64 `json:"updated"`
	Inserted int64 `json:"inserted"`
}

type report struct {
	Rows map[string]counts `json:"rows"`
	// Set, Removed and Kept name top-level keys of settings.json. Kept keys are unknown to Go.
	Set         []string `json:"settingsSet"`
	Removed     []string `json:"settingsRemoved"`
	Kept        []string `json:"settingsKept"`
	NotExported []string `json:"notExported"`
}

func main() {
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "Go SQLite database file, read only (default $MS_DB_PATH)")
	sqlite := flag.String("sqlite", "../data/candles.db", "engine SQLite database, read only")
	settingsPath := flag.String("settings", "../data/settings.json", "engine settings.json, read only")
	out := flag.String("out", "", "new folder for the export; its parent must exist")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *dbPath == "" || *out == "" {
		log.Error("-out and MS_DB_PATH or -db are required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	rep, err := export(ctx, *dbPath, *sqlite, *settingsPath, *out)
	if err != nil {
		log.Error("export", "err", err)
		os.Exit(1)
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
}

func export(ctx context.Context, dbPath, sqlite, settingsPath, out string) (*report, error) {
	goCopy, cleanGo, err := legacy.OpenCopy(dbPath)
	if err != nil {
		return nil, err
	}
	defer cleanGo()
	engine, cleanEngine, err := legacy.OpenCopy(sqlite)
	if err != nil {
		return nil, err
	}
	defer cleanEngine()
	snap, err := settings.Load(ctx, goCopy)
	if err != nil {
		return nil, err
	}
	if snap.Revision == 0 {
		return nil, fmt.Errorf("%s holds no settings, so it is not a platform database in use", dbPath)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		return nil, err
	}
	rep := &report{Rows: map[string]counts{}, Set: []string{}, Removed: []string{}, Kept: []string{},
		NotExported: []string{"paper book", "signals", "candles", "news", "chat", "predictions", "rechecks"}}
	merged, err := rep.settings(raw, snap.Values)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", settingsPath, err)
	}

	if err := os.Mkdir(out, 0o700); errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("%s exists; run the export again with a new folder in -out", out)
	} else if err != nil {
		return nil, err
	}
	target := filepath.Join(out, "candles.db")
	if _, err := engine.ExecContext(ctx, `VACUUM INTO ?`, target); err != nil {
		return nil, err
	}
	if err := os.Chmod(target, 0o600); err != nil {
		return nil, err
	}
	var goPath string
	if err := goCopy.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&goPath); err != nil {
		return nil, err
	}
	if err := rep.rows(ctx, target, goPath); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, "settings.json"), merged, 0o600); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return rep, os.WriteFile(filepath.Join(out, marker), nil, 0o600)
}

// settings returns the old file with every key of the Go schema replaced by the Go value. The keys that only Go
// reads are left out, and every bot is disabled.
func (r *report) settings(old []byte, vals map[string]any) ([]byte, error) {
	var file map[string]json.RawMessage
	// The JSON error can quote the file, so it stays out of the message.
	if json.Unmarshal(old, &file) != nil || file == nil {
		return nil, errors.New("not a JSON object")
	}
	if bot, ok := vals["bot"].(map[string]any); ok {
		bot["enabled"] = false
		bots, _ := bot["bots"].(map[string]any)
		for _, b := range bots {
			if entry, ok := b.(map[string]any); ok {
				entry["enabled"] = false
			}
		}
	}
	merged := map[string]any{}
	for k, v := range vals {
		// A nil value passes Check for each key that the origin may write.
		if k != settings.NoTradeGate && settings.Check(settings.FromImport, k, nil) == nil {
			merged[k] = v
			r.Set = append(r.Set, k)
		}
	}
	for k, v := range file {
		known := settings.Check(settings.FromImport, k, nil) == nil || settings.Check(settings.FromOperator, k, nil) == nil
		if _, set := merged[k]; !known {
			merged[k] = v
			r.Kept = append(r.Kept, k)
		} else if !set {
			r.Removed = append(r.Removed, k)
		}
	}
	slices.Sort(r.Set)
	slices.Sort(r.Removed)
	slices.Sort(r.Kept)
	return json.MarshalIndent(merged, "", "  ")
}

// The engine writes and sorts times with milliseconds.
const created = `substr(g.created_at,1,23)||'Z'`

// steps copies the Go rows, attached as go, over the engine rows. Each update runs before the insert of its table, so
// a new row never takes the id of a Go memory:<id> key before that key is matched.
var steps = []struct{ table, update, insert string }{
	{"strategies", `UPDATE main.strategies AS e SET prompt=g.prompt, spec=g.spec, instruments=g.instruments, instrument=g.instrument,
			granularity=g.granularity, dedicated=g.dedicated, created_by=g.created_by, created_at=` + created + `, active=g.active, archived=g.archived
			FROM go.strategies g WHERE g.name=e.name AND g.version=e.version`,
		`INSERT INTO main.strategies (name,version,prompt,spec,instruments,instrument,granularity,dedicated,created_by,created_at,active,archived)
			SELECT name,version,prompt,spec,instruments,instrument,granularity,dedicated,created_by,` + created + `,active,archived
			FROM go.strategies g WHERE NOT EXISTS (SELECT 1 FROM main.strategies e WHERE e.name=g.name AND e.version=g.version)
			ORDER BY name, version`},
	{"memories", `UPDATE main.memories AS e SET content=g.content, weight=g.weight, source=g.source, archived=g.archived,
			created_at=` + created + `, updated_at=substr(g.updated_at,1,23)||'Z'
			FROM go.standing_rules g WHERE g.source_key='memory:'||e.id`,
		`INSERT INTO main.memories (content,weight,source,archived,created_at,updated_at)
			SELECT content,weight,source,archived,` + created + `,substr(g.updated_at,1,23)||'Z'
			FROM go.standing_rules g WHERE NOT EXISTS (SELECT 1 FROM main.memories e WHERE g.source_key='memory:'||e.id) ORDER BY g.id`},
	{"gate_prompts", `UPDATE main.gate_prompts AS e SET prompt=g.prompt, created_by=g.created_by, created_at=` + created + `, active=g.active
			FROM go.prompt_versions g WHERE g.gate=e.gate AND g.version=e.version`,
		`INSERT INTO main.gate_prompts (gate,version,prompt,created_by,created_at,active)
			SELECT gate,version,prompt,created_by,` + created + `,active
			FROM go.prompt_versions g WHERE NOT EXISTS (SELECT 1 FROM main.gate_prompts e WHERE e.gate=g.gate AND e.version=g.version)
			ORDER BY gate, version`},
}

func (r *report) rows(ctx context.Context, target, goPath string) error {
	d, err := sql.Open("sqlite", "file:"+db.EscapePath(target))
	if err != nil {
		return err
	}
	defer d.Close()
	d.SetMaxOpenConns(1) // ATTACH holds for one connection
	if _, err := d.ExecContext(ctx, `ATTACH ? AS go`, goPath); err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	// Active follows Go, so a version that only the engine holds stays and is not active.
	if _, err := tx.ExecContext(ctx, `UPDATE main.strategies SET active=0; UPDATE main.gate_prompts SET active=0`); err != nil {
		return err
	}
	for _, s := range steps {
		var n [2]int64
		for i, q := range []string{s.update, s.insert} {
			res, err := tx.ExecContext(ctx, q)
			if err != nil {
				return fmt.Errorf("%s: %w", s.table, err)
			}
			if n[i], err = res.RowsAffected(); err != nil {
				return err
			}
		}
		r.Rows[s.table] = counts{n[0], n[1]}
	}
	// The Go schema allows two active versions of a name, and Go then follows the highest one.
	if _, err := tx.ExecContext(ctx, `UPDATE main.strategies AS e SET active=0 WHERE active=1 AND EXISTS (
		SELECT 1 FROM main.strategies h WHERE h.name=e.name AND h.active=1 AND h.version>e.version)`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Close()
}
