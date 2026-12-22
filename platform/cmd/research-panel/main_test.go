package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	predictionsPath = "tmp/research-export/predictions.csv"
	candlesPath     = "tmp/research-export/candles-ba-m1-predictions.csv"
	predictions     = "instrument,granularity,candle_time,forming,price,horizon_bars,asked_at,action,probabilities\n" +
		"WTICO/USD,M1,2026-12-01T10:00:00Z,1,10,1,2026-12-01T10:00:00.000Z,long,\"{\"\"long\"\":0.5,\"\"short\"\":0.2,\"\"no_trade\"\":0.3}\"\n"
	candles = "instrument,granularity,time,bid_o,bid_h,bid_l,bid_c,ask_o,ask_h,ask_l,ask_c,volume\n" +
		"WTICO/USD,M1,2026-12-01T10:00:00.000000000Z,10,10,10,10.02,10.02,10.02,10.02,10.04,1\n"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// layout writes a temporary repository with both exports and the frozen spec, whose null
// sha256 values are pinned to them when pin is set.
func layout(t *testing.T, pin bool) (root, spec string) {
	t.Helper()
	root = t.TempDir()
	b, err := os.ReadFile("../../../docs/research/experiments/panel/spec.json")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, f := range [][2]string{{predictionsPath, predictions}, {candlesPath, candles}} {
		write(t, filepath.Join(root, f[0]), f[1])
		if pin {
			text = strings.Replace(text, f[0]+"\",\n    \"sha256\": null", fmt.Sprintf("%s\",\n    \"sha256\": \"%x\"", f[0], sha256.Sum256([]byte(f[1]))), 1)
		}
	}
	write(t, filepath.Join(root, "platform", "go.mod"), "module x\n")
	spec = filepath.Join(root, "docs/research/experiments/panel/spec.json")
	write(t, spec, text)
	return root, spec
}

func TestRunWritesTheArtifactAndTheReport(t *testing.T) {
	_, spec := layout(t, true)
	out := t.TempDir()
	if err := run(spec, out); err != nil {
		t.Fatal(err)
	}
	artifact, err := os.ReadFile(filepath.Join(out, "artifact.json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Scored: 1 of 1 stored runs", fmt.Sprintf("| Artifact sha256 | `%x` |", sha256.Sum256(artifact))} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report does not hold %q", want)
		}
	}
}

func TestRunReplacesOldFilesAndAFailedWriteLeavesBoth(t *testing.T) {
	_, spec := layout(t, true)
	for _, name := range []string{"artifact.json", "report.md"} {
		out := t.TempDir()
		write(t, filepath.Join(out, "artifact.json"), "old")
		write(t, filepath.Join(out, "report.md"), "old")
		// a directory with a file in it blocks the temporary name
		block := filepath.Join(out, name+".tmp")
		write(t, filepath.Join(block, "x"), "")
		if err := run(spec, out); err == nil {
			t.Fatalf("%s: a blocked write must fail", name)
		}
		for _, old := range []string{"artifact.json", "report.md"} {
			if b, err := os.ReadFile(filepath.Join(out, old)); err != nil || string(b) != "old" {
				t.Errorf("%s blocked: %s = %q, %v; want the old file", name, old, b, err)
			}
		}
		if err := os.RemoveAll(block); err != nil {
			t.Fatal(err)
		}
		if err := run(spec, out); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(out)
		if err != nil || len(files) != 2 {
			t.Errorf("files %v, %v; want only the two outputs", files, err)
		}
		for _, f := range files {
			if b, err := os.ReadFile(filepath.Join(out, f.Name())); err != nil || string(b) == "old" {
				t.Errorf("%s was not replaced: %v", f.Name(), err)
			}
		}
	}
}

func TestRunRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		pin  bool
		edit func(t *testing.T, root, spec, out string)
		want string
	}{
		"null sha256": {false, func(*testing.T, string, string, string) {}, "the spec holds no sha256"},
		"different sha256": {true, func(t *testing.T, root, _, _ string) {
			write(t, filepath.Join(root, candlesPath), candles+"\n")
		}, candlesPath + ": sha256 "},
		"missing export": {true, func(t *testing.T, root, _, _ string) {
			if err := os.Remove(filepath.Join(root, predictionsPath)); err != nil {
				t.Fatal(err)
			}
		}, "predictions.csv"},
		"path outside the repository": {true, func(t *testing.T, _, spec, _ string) {
			b, err := os.ReadFile(spec)
			if err != nil {
				t.Fatal(err)
			}
			write(t, spec, strings.Replace(string(b), predictionsPath, "../predictions.csv", 1))
		}, "not a relative path inside the repository"},
		"spec outside a repository": {true, func(t *testing.T, root, _, _ string) {
			if err := os.Remove(filepath.Join(root, "platform", "go.mod")); err != nil {
				t.Fatal(err)
			}
		}, "platform/go.mod"},
		"output is an input": {true, func(t *testing.T, root, _, out string) {
			if err := os.Link(filepath.Join(root, candlesPath), filepath.Join(out, "report.md")); err != nil {
				t.Fatal(err)
			}
		}, "is the input"},
	} {
		root, spec := layout(t, c.pin)
		out := t.TempDir()
		c.edit(t, root, spec, out)
		if err := run(spec, out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error with %q, got %v", name, c.want, err)
		}
		if _, err := os.Stat(filepath.Join(out, "artifact.json")); err == nil {
			t.Errorf("%s: a refused run wrote an artifact", name)
		}
	}
	_, spec := layout(t, true)
	if err := run(spec, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing output directory must fail")
	}
}
