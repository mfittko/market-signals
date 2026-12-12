package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type retargetContext struct {
	context.Context
	retarget func()
}

func (c retargetContext) Done() <-chan struct{} {
	// database/sql checks cancellation before opening the first connection.
	c.retarget()
	return c.Context.Done()
}

func TestImportDestination(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "engine.db")
	engine, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.Exec("CREATE TABLE memories(id, content, weight, source, archived, created_at, updated_at)")
	if closeErr := engine.Close(); closeErr != nil || err != nil {
		t.Fatalf("create engine: %v, close: %v", err, closeErr)
	}
	if err := os.Symlink(".", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, suffix := range []string{"-journal", "-wal", "-shm", "-WAL"} {
		t.Run(suffix, func(t *testing.T) {
			dest := filepath.Join("alias", "engine.db"+suffix)
			_, err := importMemories(t.Context(), src, dest)
			if err == nil || !strings.Contains(err.Error(), "different files") {
				t.Errorf("expected collision refusal, got %v", err)
			}
			for _, name := range []string{dest, dest + ".lock"} {
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Errorf("expected %s to remain absent, got %v", name, err)
				}
			}
		})
	}
	if _, err := importMemories(t.Context(), "engine.db", "platform.db"); err != nil {
		t.Fatal(err)
	}
	t.Run("missing parent", func(t *testing.T) {
		if _, err := importMemories(t.Context(), src, "missing/platform.db"); !os.IsNotExist(err) {
			t.Fatalf("expected missing parent failure, got %v", err)
		}
	})
	checkSwitch := func(t *testing.T, original, next, dest, targetPath string) {
		t.Helper()
		before, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(original, "current"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(next, "next"); err != nil {
			t.Fatal(err)
		}
		ctx := retargetContext{t.Context(), sync.OnceFunc(func() {
			if err := os.Rename("next", "current"); err != nil {
				t.Error(err)
			}
		})}
		if _, err := importMemories(ctx, src, dest); err != nil {
			t.Error(err)
		}
		if target, err := os.Readlink("current"); err != nil || target != next {
			t.Fatalf("destination did not switch: %q, %v", target, err)
		}
		after, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Error("import modified the engine")
		}
		if target, err := os.Stat(targetPath); err != nil || target.Size() == 0 {
			t.Error("import did not initialize the original target")
		}
	}
	t.Run("destination symlink changes before SQLite opens", func(t *testing.T) {
		target := "target.db"
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		checkSwitch(t, target, src, "current", target)
	})
	t.Run("parent symlink changes before SQLite creates the database", func(t *testing.T) {
		t.Chdir(t.TempDir())
		target := t.TempDir()
		checkSwitch(t, target, dir, "current/engine.db", filepath.Join(target, "engine.db"))
	})
}

func TestImportProtectsEngineFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := importMemories(t.Context(), filepath.Join(dir, "missing"), filepath.Join(dir, "platform.db")); !os.IsNotExist(err) {
		t.Fatalf("expected missing engine failure, got %v", err)
	}
	for _, engineSuffix := range []string{"", "-wal", "-shm", "-journal"} {
		for _, suffix := range []string{"", ".lock", "-wal", "-shm", "-journal"} {
			t.Run("engine.db"+engineSuffix+"/platform.db"+suffix, func(t *testing.T) {
				dir := t.TempDir()
				src, dest := filepath.Join(dir, "engine.db"), filepath.Join(dir, "platform.db")
				if err := os.WriteFile(src, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				alias := filepath.Join(dir, "engine-alias.db")
				if err := os.Symlink(src, alias); err != nil {
					t.Fatal(err)
				}
				protected := src + engineSuffix
				if err := os.WriteFile(protected, []byte("engine data"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(protected, dest+suffix); err != nil {
					t.Fatal(err)
				}
				if suffix != "" {
					if err := os.WriteFile(dest, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				link := filepath.Join(dir, "alias.db")
				if err := os.Symlink(dest, link); err != nil {
					t.Fatal(err)
				}
				_, err := importMemories(t.Context(), alias, link)
				if data, readErr := os.ReadFile(protected); readErr != nil || string(data) != "engine data" {
					t.Fatalf("source changed (%d bytes, %v)", len(data), readErr)
				}
				if err == nil || !strings.Contains(err.Error(), "different files") {
					t.Fatalf("expected collision refusal, got %v", err)
				}
			})
		}
	}
}
