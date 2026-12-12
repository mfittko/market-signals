package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
