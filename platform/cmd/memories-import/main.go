// Command memories-import copies engine memories or gate prompts into the platform.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prompt"
)

var prompts = flag.Bool("prompts", false, "mirror gate prompt versions and activation instead of memories, reporting conflicting gates")

func main() {
	path := flag.String("sqlite", "../data/candles.db", "read-only engine database. Replaces Go edits to imported rules and keeps Go-created rules")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	flag.Parse()
	if *dbPath == "" {
		log.Print("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := importMemories(ctx, *path, *dbPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		log.Fatal(err)
	}
}

func importMemories(ctx context.Context, path, dbPath string) (any, error) {
	engine, err := filepath.EvalSymlinks(path)
	if err != nil {
		return memory.MirrorReport{}, err
	}
	engineDir, err := os.Stat(filepath.Dir(engine))
	if err != nil {
		return memory.MirrorReport{}, err
	}
	sources := make(map[string]os.FileInfo)
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		source, err := os.Stat(engine + suffix)
		if err != nil && (suffix == "" || !os.IsNotExist(err)) {
			return memory.MirrorReport{}, err
		}
		// SQLite can create any of these sidecars on its next write.
		sources[filepath.Base(engine)+suffix] = source
	}
	// OpenStack writes the resolved database's lock and SQLite sidecars before the mirror runs.
	resolved, err := filepath.EvalSymlinks(dbPath)
	if os.IsNotExist(err) {
		// Keep a parent symlink switch from redirecting SQLite after we lock the new database.
		parent, name := filepath.Split(dbPath)
		resolved, err = filepath.EvalSymlinks(parent)
		resolved = filepath.Join(resolved, name)
	}
	if err != nil {
		return memory.MirrorReport{}, err
	}
	dir, base := filepath.Split(resolved)
	if dir == "" {
		dir = "."
	}
	destDir, err := os.Stat(dir)
	if err != nil {
		return memory.MirrorReport{}, err
	}
	sameDir := os.SameFile(engineDir, destDir)
	for _, suffix := range []string{"", ".lock", "-wal", "-shm", "-journal"} {
		dest, err := os.Stat(resolved + suffix)
		if err != nil && !os.IsNotExist(err) {
			return memory.MirrorReport{}, err
		}
		for name, source := range sources {
			// Reserve case variants too, since an absent file cannot reveal case aliases.
			if (sameDir && strings.EqualFold(name, base+suffix)) || os.SameFile(source, dest) {
				return memory.MirrorReport{}, errors.New("engine and platform database, lock and sidecars must be different files")
			}
		}
	}
	d, release, err := db.OpenStack(ctx, resolved, "ms-memories-import")
	if err != nil {
		return memory.MirrorReport{}, err
	}
	defer release()
	if *prompts {
		return prompt.Mirror(ctx, d, engine)
	}
	return memory.Mirror(ctx, d, engine)
}
