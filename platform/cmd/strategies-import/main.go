// Command strategies-import mirrors the engine's strategy versions into the Go strategy store.
// It is one way and rerunnable: only versions the store does not hold are inserted, and the active and archived
// flags of versions taken from the engine follow the engine. The engine stays the writer.
//
//	go run ./cmd/strategies-import --sqlite ../data/candles.db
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

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

func main() {
	path := flag.String("sqlite", "../data/candles.db", "engine SQLite database to mirror (read only)")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *dbPath == "" {
		log.Error("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The api holds the stack lock for its whole life, so the import never migrates or writes beside a running api.
	d, release, err := db.OpenStack(ctx, *dbPath, "ms-strategies-import")
	if err != nil {
		log.Error("refusing to import", "err", err)
		os.Exit(1)
	}
	defer release()
	rep, err := strategy.Mirror(ctx, d, *path)
	if err != nil {
		log.Error("mirror", "err", err)
		os.Exit(1)
	}
	// The report names versions only, never a prompt.
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
}
