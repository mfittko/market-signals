// Command settings-import mirrors the engine's settings.json into the Go settings store.
// It is one way and idempotent: an unchanged file adds no revision. settings.json stays live.
//
//	go run ./cmd/settings-import --settings ../data/settings.json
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
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func main() {
	path := flag.String("settings", "../data/settings.json", "legacy settings.json to mirror (read only)")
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
	d, release, err := db.OpenStack(ctx, *dbPath, "ms-settings-import")
	if err != nil {
		log.Error("refusing to import", "err", err)
		os.Exit(1)
	}
	defer release()
	rep, err := settings.Import(ctx, d, *path)
	if err != nil {
		log.Error("import", "err", err)
		os.Exit(1)
	}
	// The report lists each refused key with its reason, never a value, so it is safe to print.
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
}
