package say

import (
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func checkCatalogue(cat map[string][]string, required []string) []string {
	var faults []string
	req := map[string]bool{}
	for _, key := range required {
		req[key] = true
		tr, ok := cat[key]
		if !ok {
			faults = append(faults, fmt.Sprintf("%q has no entry", key))
			continue
		}
		if len(tr) != 3 {
			faults = append(faults, fmt.Sprintf("%q has %d of 3 translations", key, len(tr)))
			continue
		}
		wantPieces, ok := parse(key)
		wantVerbs := tokensOf(wantPieces)
		for i, text := range tr {
			pieces, parsed := parse(text)
			if strings.TrimSpace(text) == "" {
				faults = append(faults, fmt.Sprintf("%q translation %d is empty", key, i))
			} else if !ok || !parsed || !slices.Equal(tokensOf(pieces), wantVerbs) {
				faults = append(faults, fmt.Sprintf("%q translation %d has other values in its format", key, i))
			}
		}
	}
	for key := range cat {
		if !req[key] {
			faults = append(faults, fmt.Sprintf("%q is unused", key))
		}
	}
	slices.Sort(faults)
	return faults
}

func TestFormat(t *testing.T) {
	key := "n=%d x=%.2f"
	added := map[string][]string{
		key:                      {"n=%d x=%.2f", "n=%d x=%.2f", "n=%d x=%.2f"},
		"plain":                  {"plain", "plain", "plain"},
		"%+.2f%%":                {"%+.2f%%", "%+.2f%%", "%+.2f%%"},
		"%.2f":                   {"%.2f", "%.2f", "%.2f"},
		"%d":                     {"%d", "%d", "%d"},
		"%s":                     {"%s", "%s", "%s"},
		"missing translation %s": {"solo %s"},
		"empty translation %s":   {"", "", ""},
		"different verbs %s":     {"mauvais %d", "falsch %d", "mal %d"},
		"%*d":                    {"%*d", "%*d", "%*d"},
		"%.2e":                   {"%.2e", "%.2e", "%.2e"},
		"%[1]s":                  {"%[1]s", "%[1]s", "%[1]s"},
		"trailing %":             {"trailing %", "trailing %", "trailing %"},
		"%@":                     {"%@", "%@", "%@"},
	}
	for k, v := range added {
		catalogue[k] = v
	}
	defer func() {
		for k := range added {
			delete(catalogue, k)
		}
	}()

	for _, c := range []struct {
		name, lang, format string
		args               []any
		want               string
	}{
		{"English empty", "", key, []any{1234, 12.3}, "n=1234 x=12.30"},
		{"English unknown", "it", key, []any{1234, 12.3}, "n=1234 x=12.30"},
		{"Spanish", "es", key, []any{1234, 12.3}, "n=1.234 x=12,30"},
		{"German", "de", key, []any{1234, 12.3}, "n=1.234 x=12,30"},
		{"French", "fr", key, []any{1234, 12.3}, "n=1\u202f234 x=12,30"},
		{"float sign and percent", "de", "%+.2f%%", []any{2.0}, "+2,00%"},
		{"negative float", "es", "%.2f", []any{-1234.5}, "-1.234,50"},
		{"integer grouping", "fr", "%d", []any{1234}, "1\u202f234"},
		{"six-digit Spanish grouping", "es", "%d", []any{123456}, "123.456"},
		{"six-digit German grouping", "de", "%d", []any{123456}, "123.456"},
		{"six-digit French grouping", "fr", "%d", []any{123456}, "123\u202f456"},
		{"exponent localization", "de", "%.2e", []any{1234.5}, "1,23e+03"},
		{"missing argument falls back", "de", "%d", nil, "%!d(MISSING)"},
		{"string argument to numeric verb falls back", "de", "%d", []any{"abc"}, "%!d(string=abc)"},
		{"text number keeps point", "de", "%s", []any{"12.30"}, "12.30"},
		{"no entry falls back", "de", "missing %s", []any{"x"}, "missing x"},
		{"incomplete falls back", "de", "missing translation %s", []any{"x"}, "missing translation x"},
		{"empty falls back", "de", "empty translation %s", []any{"x"}, "empty translation x"},
		{"other verbs fall back", "de", "different verbs %s", []any{"x"}, "different verbs x"},
		{"extra arg never panics", "de", "plain", []any{1}, "plain%!(EXTRA int=1)"},
		{"star width falls back", "de", "%*d", []any{4, 7}, "   7"},
		{"explicit index falls back", "de", "%[1]s", []any{"x"}, "x"},
		{"trailing percent falls back", "de", "trailing %", nil, "trailing %!(NOVERB)"},
		{"non-letter verb falls back", "de", "%@", []any{"x"}, "%!@(string=x)"},
	} {
		if got := Format(c.lang, c.format, c.args...); got != c.want {
			t.Errorf("%s: Format(%q, %q, %v) = %q, want %q", c.name, c.lang, c.format, c.args, got, c.want)
		}
	}
}

func TestLanguage(t *testing.T) {
	for _, c := range []struct {
		name   string
		values map[string]any
		want   string
	}{
		{"nil values", nil, ""},
		{"missing", map[string]any{}, ""},
		{"empty", map[string]any{"language": ""}, ""},
		{"Spanish", map[string]any{"language": "es"}, "es"},
		{"German", map[string]any{"language": "de"}, "de"},
		{"French", map[string]any{"language": "fr"}, "fr"},
		{"unknown", map[string]any{"language": "it"}, ""},
		{"upper case", map[string]any{"language": "DE"}, ""},
		{"not a string", map[string]any{"language": true}, ""},
	} {
		if got := Language(c.values); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestOptionalLanguage(t *testing.T) {
	for _, c := range []struct {
		name string
		lang []string
		want string
	}{
		{"none", nil, ""},
		{"one", []string{"de"}, "de"},
		{"first of several", []string{"fr", "de"}, "fr"},
	} {
		if got := OptionalLanguage(c.lang...); got != c.want {
			t.Errorf("%s: OptionalLanguage(%v) = %q, want %q", c.name, c.lang, got, c.want)
		}
	}
}

func TestCatalogueWrongExamples(t *testing.T) {
	good := []string{"uno %s", "eins %s", "un %s"}
	for _, c := range []struct {
		name string
		cat  map[string][]string
		want string
	}{
		{"missing entry", map[string][]string{}, `"key %s" has no entry`},
		{"changed key", map[string][]string{"changed %s": good}, `"key %s" has no entry`},
		{"incomplete", map[string][]string{"key %s": {"uno %s", "eins %s"}}, `"key %s" has 2 of 3 translations`},
		{"empty translation", map[string][]string{"key %s": {"uno %s", " ", "un %s"}}, `"key %s" translation 1 is empty`},
		{"different verbs", map[string][]string{"key %s": {"uno %d", "eins %s", "un %s"}}, `"key %s" translation 0 has other values in its format`},
		{"no fault", map[string][]string{"key %s": good}, ""},
	} {
		faults := checkCatalogue(c.cat, []string{"key %s"})
		if c.want == "" {
			if len(faults) != 0 {
				t.Errorf("%s: got %v, want no fault", c.name, faults)
			}
		} else if len(faults) == 0 || !strings.Contains(strings.Join(faults, "\n"), c.want) {
			t.Errorf("%s: got %v, want a fault that contains %q", c.name, faults, c.want)
		}
	}
}

func sayFormatAlias(f *ast.File) string {
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "github.com/mfittko/market-signals/platform/internal/say" {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "say"
	}
	return ""
}

func formatKeysOfFile(fset *gotoken.FileSet, f *ast.File) (keys, faults []string) {
	alias := sayFormatAlias(f)
	if alias == "" {
		return nil, nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Format" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != alias {
			return true
		}
		pos := fset.Position(call.Pos())
		if len(call.Args) < 2 {
			faults = append(faults, fmt.Sprintf("%v: say.Format has no format argument", pos))
			return true
		}
		lit, ok := call.Args[1].(*ast.BasicLit)
		if !ok || lit.Kind != gotoken.STRING {
			faults = append(faults, fmt.Sprintf("%v: say.Format format argument is not a string literal", pos))
			return true
		}
		key, err := strconv.Unquote(lit.Value)
		if err != nil {
			faults = append(faults, fmt.Sprintf("%v: say.Format format literal: %v", pos, err))
			return true
		}
		keys = append(keys, key)
		return true
	})
	return keys, faults
}

func formatKeysInSource(t *testing.T, name, src string) ([]string, []string) {
	t.Helper()
	fset := gotoken.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	keys, faults := formatKeysOfFile(fset, f)
	slices.Sort(keys)
	return slices.Compact(keys), faults
}

func sayFormatKeys(t *testing.T) ([]string, []string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate say_test.go")
	}
	root := filepath.Dir(filepath.Dir(file))
	var keys, faults []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := gotoken.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			faults = append(faults, fmt.Sprintf("%s: %v", path, err))
			return nil
		}
		fileKeys, fileFaults := formatKeysOfFile(fset, f)
		keys = append(keys, fileKeys...)
		faults = append(faults, fileFaults...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	slices.Sort(keys)
	slices.Sort(faults)
	return slices.Compact(keys), faults
}

func TestFormatArgWrongExamples(t *testing.T) {
	for _, c := range []struct {
		name, src, want string
	}{
		{"literal", `package p
import "github.com/mfittko/market-signals/platform/internal/say"
func f(l string) string { return say.Format(l, "hello %s", "x") }`, ""},
		{"not a literal", `package p
import "github.com/mfittko/market-signals/platform/internal/say"
func f(l, format string) string { return say.Format(l, format) }`, "not a string literal"},
		{"missing format", `package p
import "github.com/mfittko/market-signals/platform/internal/say"
func f(l string) string { return say.Format(l) }`, "no format argument"},
		{"number instead of a literal", `package p
import "github.com/mfittko/market-signals/platform/internal/say"
func f(l string) string { return say.Format(l, 42) }`, "not a string literal"},
	} {
		keys, faults := formatKeysInSource(t, c.name+".go", c.src)
		if c.want == "" {
			if len(faults) != 0 || !slices.Equal(keys, []string{"hello %s"}) {
				t.Errorf("%s: keys %v faults %v, want [hello %%s] and no fault", c.name, keys, faults)
			}
			continue
		}
		if len(faults) == 0 || !strings.Contains(strings.Join(faults, "\n"), c.want) {
			t.Errorf("%s: faults %v, want a fault that contains %q", c.name, faults, c.want)
		}
	}
}

func TestCatalogueMatchesSayFormatCalls(t *testing.T) {
	keys, faults := sayFormatKeys(t)
	if len(faults) > 0 {
		t.Fatalf("say.Format format argument faults:\n%s", strings.Join(faults, "\n"))
	}
	if len(keys) == 0 {
		t.Fatal("no say.Format calls found under platform/internal")
	}
	if faults := checkCatalogue(catalogue, keys); len(faults) > 0 {
		t.Fatalf("catalogue faults:\n%s", strings.Join(faults, "\n"))
	}
}
