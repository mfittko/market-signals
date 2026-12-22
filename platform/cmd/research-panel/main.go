// Command research-panel scores the stored runs of the console prediction panel on the bid
// and ask bars and writes artifact.json and report.md into one directory. It reads the
// panel spec and the two exports the spec names, and nothing else. It refuses to run
// while an export sha256 in the spec is null or different from the file. Spec paths are
// relative to the repository root: the nearest ancestor of the spec file that holds
// platform/go.mod.
//
//	go run ./cmd/research-panel --spec ../docs/research/experiments/panel/spec.json --out <existing directory>
package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/mfittko/market-signals/platform/internal/research"
)

func main() {
	spec := flag.String("spec", "", "panel spec JSON path")
	out := flag.String("out", "", "existing directory for artifact.json and report.md")
	flag.Parse()
	if *spec == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*spec, *out); err != nil {
		fmt.Fprintln(os.Stderr, "research-panel:", err)
		os.Exit(1)
	}
}

// repoRoot finds the repository root above the spec, so the result does not depend on
// the working directory.
func repoRoot(specPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(specPath)
	if err != nil {
		return "", err
	}
	dir, err := filepath.Abs(filepath.Dir(resolved))
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "platform", "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no ancestor of %s holds platform/go.mod; keep the spec inside the repository", specPath)
		}
		dir = parent
	}
}

func run(specPath, outDir string) error {
	specJSON, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	root, err := repoRoot(specPath)
	if err != nil {
		return err
	}
	inputs := []string{specPath}
	report, artifact, err := research.RunPanel(research.PanelInputs{
		SpecJSON: specJSON,
		Read: func(p string) ([]byte, error) {
			if !filepath.IsLocal(p) {
				return nil, fmt.Errorf("spec path %q is not a relative path inside the repository; fix the spec in a reviewed commit", p)
			}
			inputs = append(inputs, filepath.Join(root, p))
			return os.ReadFile(filepath.Join(root, p))
		},
		Platform: runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH,
	})
	if err != nil {
		return err
	}
	outputs := []struct {
		path string
		b    []byte
	}{{filepath.Join(outDir, "artifact.json"), artifact}, {filepath.Join(outDir, "report.md"), report}}
	// a rename replaces its target, so no output may be an input
	for _, o := range outputs {
		if out, err := os.Stat(o.path); err == nil {
			for _, in := range inputs {
				if i, err := os.Stat(in); err == nil && os.SameFile(out, i) {
					return fmt.Errorf("output %s is the input %s; choose another --out directory", o.path, in)
				}
			}
		}
	}
	// both files are complete before the first rename, so a failed write leaves the old pair
	var temps []string
	for _, o := range outputs {
		f, err := os.CreateTemp(outDir, "."+filepath.Base(o.path)+".tmp-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name()) // after a rename there is nothing to remove
		_, writeErr := f.Write(o.b)
		if err := errors.Join(writeErr, f.Chmod(0o644), f.Close()); err != nil {
			return err
		}
		temps = append(temps, f.Name())
	}
	for i, o := range outputs {
		if err := os.Rename(temps[i], o.path); err != nil {
			return err
		}
		fmt.Printf("%x  %s\n", sha256.Sum256(o.b), o.path)
	}
	return nil
}
