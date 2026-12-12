// Command memories-import copies new and changed engine memories into the platform.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/memory"
)

func main() {
	path := flag.String("sqlite", "../data/candles.db", "read-only engine database. Replaces Go edits to imported rules and keeps Go-created rules")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	flag.Parse()
	if *dbPath == "" {
		log.Print("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	source, err := os.Stat(*path)
	if err != nil {
		log.Fatal(err)
	}
	dest, err := os.Stat(*dbPath)
	if err != nil && !os.IsNotExist(err) {
		log.Fatal(err)
	}
	if os.SameFile(source, dest) {
		log.Fatal("engine and platform databases must be different files")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, release, err := db.OpenStack(ctx, *dbPath, "ms-memories-import")
	if err != nil {
		log.Fatal(err)
	}
	defer release()
	report, err := memory.Mirror(ctx, d, *path)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		log.Fatal(err)
	}
}
