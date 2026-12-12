package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportProtectsEngineFile(t *testing.T) {
	for _, suffix := range []string{"", ".lock", "-wal", "-shm", "-journal"} {
		t.Run("platform.db"+suffix, func(t *testing.T) {
			dir := t.TempDir()
			src, dest := filepath.Join(dir, "engine.db"), filepath.Join(dir, "platform.db")
			if err := os.WriteFile(src, []byte("engine data"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(src, dest+suffix); err != nil {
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
			_, err := importMemories(t.Context(), src, link)
			if data, readErr := os.ReadFile(src); readErr != nil || string(data) != "engine data" {
				t.Fatalf("source changed (%d bytes, %v)", len(data), readErr)
			}
			if err == nil || !strings.Contains(err.Error(), "different files") {
				t.Fatalf("expected collision refusal, got %v", err)
			}
		})
	}
}
