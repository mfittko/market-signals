// Command ledger-import copies the Node paper book into the Go paper ledger and prints the
// reconciliation report as JSON. It exits 3 when the report lists a difference. With --commit it
// writes even then, and the report's committed field shows the write. The api must be stopped, also for a
// dry run: the import takes the control-plane stack lock and exits 1 while an api holds it.
//
//	go run ./cmd/ledger-import --book ../data/candles.db           # dry run
//	go run ./cmd/ledger-import --book ../data/candles.db --commit  # write
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

func main() {
	book := flag.String("book", "", "Node paper book SQLite file (required; read once, read-only, into a private copy)")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	commit := flag.Bool("commit", false, "write the import. Without it the run rolls back.")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *book == "" {
		log.Error("--book is required")
		os.Exit(2)
	}
	if *dbPath == "" {
		log.Error("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The api holds the stack lock for its whole life, so the import never migrates or writes beside a running api.
	d, release, err := db.OpenStack(ctx, *dbPath, "ms-ledger-import")
	if err != nil {
		log.Error("refusing to import", "err", err)
		os.Exit(1)
	}
	defer release()
	rep, err := ledger.ImportNode(ctx, d, *book, *commit, time.Now())
	if err != nil {
		log.Error("import", "err", err)
		os.Exit(1)
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
	if !rep.OK() {
		os.Exit(3)
	}
}
