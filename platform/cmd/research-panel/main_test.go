package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// layout writes a temporary repository with both exports and the frozen spec, whose sha256
// values are pinned to them when pin is set and null otherwise.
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
		value := "null"
		if pin {
			value = fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(f[1])))
		}
		m := regexp.MustCompile(regexp.QuoteMeta(f[0]) + `",\s*"sha256": (null|"[0-9a-f]{64}")`).FindStringSubmatchIndex(text)
		if m == nil {
			t.Fatalf("the spec holds no sha256 value for %s", f[0])
		}
		text = text[:m[2]] + value + text[m[3]:]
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
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only directory")
	}
	_, spec := layout(t, true)
	out := t.TempDir()
	outputs := []string{"artifact.json", "report.md"}
	for _, name := range outputs {
		write(t, filepath.Join(out, name), "old")
	}
	if err := os.Chmod(out, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(out, 0o755) })
	if err := run(spec, out); err == nil {
		t.Fatal("a write into a read-only directory must fail")
	}
	for _, name := range outputs {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != "old" {
			t.Errorf("%s = %q, %v; want the old file", name, b, err)
		}
	}
	if err := os.Chmod(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := run(spec, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range outputs {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) == "old" {
			t.Errorf("%s was not replaced: %v", name, err)
		}
	}
}

func TestRunKeepsTheTemporaryFilesOfAnotherRun(t *testing.T) {
	_, spec := layout(t, true)
	out := t.TempDir()
	others := []string{"artifact.json.tmp", "report.md.tmp"}
	for _, name := range others {
		write(t, filepath.Join(out, name), "other run")
	}
	if err := run(spec, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range others {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != "other run" {
			t.Errorf("%s = %q, %v; want the file of the other run", name, b, err)
		}
	}
	files, err := os.ReadDir(out)
	if err != nil || len(files) != 4 {
		t.Errorf("files %v, %v; want the two outputs and the two files of the other run", files, err)
	}
	for _, name := range []string{"artifact.json", "report.md"} {
		if info, err := os.Stat(filepath.Join(out, name)); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v, %v; want mode 0644", name, info, err)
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
