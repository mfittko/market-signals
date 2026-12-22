// Command import copies the legacy SQLite history into the platform's SQLite file. The api must be stopped, also for a dry run:
// the import holds the stack lock and writes in one long transaction.
//
//	go run ./cmd/import --sqlite ../data/candles.db --settings ../data/settings.json           # dry run
//	go run ./cmd/import --sqlite ../data/candles.db --settings ../data/settings.json --commit  # write
//	go run ./cmd/import --sqlite ../data/candles.db --news --commit                            # write the news tables only
//
// --news copies only news, news_provider_observations and news_provider_state and checks their row counts.
// Dry runs also reconcile imported content before rollback and name each differing row. The text report prints the
// first 20 keys per table, --json prints all of them, and import_runs stores only the counts. The provider budgets and disable windows move
// with it; a re-run never lowers a stored budget count, and only a later Node disable window replaces a stored one.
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
)

func main() {
	sqlite := flag.String("sqlite", "../data/candles.db", "legacy SQLite file (read once, read-only, to make a private copy with VACUUM INTO; the import reads only that copy)")
	settings := flag.String("settings", "../data/settings.json", "legacy settings.json (only the bot map is read)")
	symbols := flag.String("symbols", "../config/candle-symbols.json", "validated candle symbols")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	commit := flag.Bool("commit", false, "write the import. Without it the run rolls back.")
	newsOnly := flag.Bool("news", false, "import only news tables, checking counts and, on dry runs, content and time ranges")
	asJSON := flag.Bool("json", false, "print the full report as JSON")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *dbPath == "" {
		log.Error("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The api holds the stack lock for its whole life, so the import never migrates or writes beside a running api.
	d, release, err := db.OpenStack(ctx, *dbPath, "ms-import")
	if err != nil {
		log.Error("refusing to import", "err", err)
		os.Exit(1)
	}
	defer release()
	rep, err := legacy.Run(ctx, d, legacy.Options{SQLitePath: *sqlite, SettingsPath: *settings, SymbolsPath: *symbols, DryRun: !*commit, NewsOnly: *newsOnly, Log: log})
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
	fmt.Printf("\n%-26s %10s %10s %12s\n", "table", "source", "inserted", "destination")
	for _, n := range names {
		t := r.Tables[n]
		fmt.Printf("%-26s %10d %10d %12d\n", n, t.Source, t.Inserted, t.Destination)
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
	const shown = 20
	if len(r.Differences) > 0 {
		fmt.Println("\ndifferences")
	}
	for _, n := range names {
		diffs := r.Differences[n]
		if len(diffs) == 0 {
			continue
		}
		fmt.Printf("  %s: %d rows, first %d shown\n", n, len(diffs), min(shown, len(diffs)))
		for _, d := range diffs[:min(shown, len(diffs))] {
			fmt.Printf("    %-11s %s\n", d.State, d.Key)
		}
	}
	for _, n := range r.Notes {
		fmt.Println("note:", n)
	}
}
