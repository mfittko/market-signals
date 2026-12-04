// Command import copies the legacy SQLite history into Postgres. The api must be stopped, also for a dry run:
// the import holds the stack lock and writes in one long transaction.
//
//	go run ./cmd/import --sqlite ../data/candles.db --settings ../data/settings.json           # dry run
//	go run ./cmd/import --sqlite ../data/candles.db --settings ../data/settings.json --commit  # write
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"syscall"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/migrations"
)

func main() {
	sqlite := flag.String("sqlite", "../data/candles.db", "legacy SQLite file (read once, read-only, to make a private copy with VACUUM INTO; the import reads only that copy)")
	settings := flag.String("settings", "../data/settings.json", "legacy settings.json (only the bot map is read)")
	symbols := flag.String("symbols", "../config/candle-symbols.json", "validated candle symbols")
	dbURL := db.URLFlag(flag.CommandLine, "postgres URL (default $MS_DATABASE_URL; scripts/dev.sh writes it to .dev/env, or .dev/dev/env for the development stack)")
	commit := flag.Bool("commit", false, "write the import. Without it the run rolls back.")
	asJSON := flag.Bool("json", false, "print the full report as JSON")
	flag.Parse()
	dburl := dbURL()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if dburl == "" {
		log.Error("MS_DATABASE_URL or -db must be set (scripts/dev.sh writes it to .dev/env, or .dev/dev/env for the development stack)")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The api holds the stack lock for its whole life, so the import never migrates or writes beside a running api.
	lock, err := db.HoldStackLock(ctx, dburl, "ms-import")
	if err != nil {
		log.Error("refusing to import", "err", err)
		os.Exit(1)
	}
	defer lock.Close(context.Background())
	pool, err := db.Connect(ctx, dburl)
	if err != nil {
		log.Error("database", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		log.Error("migrate", "err", err)
		os.Exit(1)
	}
	rep, err := legacy.Run(ctx, queue.New(pool).DB, legacy.Options{SQLitePath: *sqlite, SettingsPath: *settings, SymbolsPath: *symbols, DryRun: !*commit, Log: log})
	if err != nil {
		log.Error("import", "err", err)
		os.Exit(1)
	}
	if *asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
	} else {
		print(rep)
	}
	if !rep.OK() {
		os.Exit(3)
	}
}

func print(r *legacy.Report) {
	mode := "DRY RUN (rolled back)"
	if r.Committed {
		mode = "COMMITTED"
	}
	fmt.Println(mode)
	names := make([]string, 0, len(r.Tables))
	for n := range r.Tables {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Printf("\n%-20s %10s %10s %12s\n", "table", "source", "inserted", "destination")
	for _, n := range names {
		t := r.Tables[n]
		fmt.Printf("%-20s %10d %10d %12d\n", n, t.Source, t.Inserted, t.Destination)
	}
	fmt.Printf("\ninstruments: %d, agents created: %d\n", len(r.Instruments), len(r.Agents))
	fmt.Println("\ninvariants")
	for _, c := range r.Invariants {
		mark := "ok  "
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("  %s %s: %s\n", mark, c.Name, c.Detail)
	}
	for _, n := range r.Notes {
		fmt.Println("note:", n)
	}
}
