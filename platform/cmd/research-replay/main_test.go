package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayCommandIsDeterministicAndRefusesBadFiles(t *testing.T) {
	fixture, err := os.ReadFile("../../internal/research/testdata/fixture.csv")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile("../../internal/research/testdata/spec.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	specPath := write("spec.json", spec)
	planPath := write("plan.json", []byte(`{"instrument":"WTICO/USD","side":"long","entry":70,"stop":69.65,"target":70.7,"holdMinutes":120,"decision":"2024-03-11T14:00:00Z"}`))
	dataPath := write("export.csv", fixture)
	var runs [2][]byte
	for k := range runs {
		var out, errOut bytes.Buffer
		if code := run([]string{"--spec", specPath, "--plan", planPath, "--data", dataPath}, &out, &errOut); code != 0 {
			t.Fatalf("run %d exited %d: %s", k, code, errOut.String())
		}
		runs[k] = out.Bytes()
	}
	if !bytes.Equal(runs[0], runs[1]) {
		t.Fatal("two runs on the same temporary file gave different bytes")
	}
	var result map[string]any
	if err := json.Unmarshal(runs[0], &result); err != nil || result["mode"] != "retrospective" {
		t.Fatalf("stdout is not a retrospective JSON object: %v, %v", err, result)
	}
	changed := bytes.Replace(fixture, []byte(",80.000,"), []byte(",81.000,"), 1)
	if bytes.Equal(changed, fixture) {
		t.Fatal("test edit did not change the export")
	}
	for _, c := range []struct {
		name, want string
		data       []byte
	}{
		{"changed byte", "sha256", changed},
		{"instrument", "instrument and granularity", bytes.Replace(fixture, []byte("WTICO/USD"), []byte("BCO/USD"), 1)},
		{"granularity", "instrument and granularity", bytes.Replace(fixture, []byte(",M1,"), []byte(",M5,"), 1)},
	} {
		var out, errOut bytes.Buffer
		path := write(c.name+".csv", c.data)
		if code := run([]string{"--spec", specPath, "--plan", planPath, "--data", path}, &out, &errOut); code == 0 || out.Len() != 0 || !strings.Contains(errOut.String(), c.want) {
			t.Fatalf("%s: code %d, stdout %q, stderr %q", c.name, code, out.String(), errOut.String())
		}
	}
}

func TestReplayCommandErrorPaths(t *testing.T) {
	fixture, err := os.ReadFile("../../internal/research/testdata/fixture.csv")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile("../../internal/research/testdata/spec.json")
	if err != nil {
		t.Fatal(err)
	}
	plan := []byte(`{"instrument":"WTICO/USD","side":"long","entry":70,"stop":69.65,"target":70.7,"holdMinutes":120,"decision":"2024-03-11T14:00:00Z"}`)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	specPath := write("spec.json", spec)
	planPath := write("plan.json", plan)
	dataPath := write("export.csv", fixture)
	empty := write("empty", nil)
	missing := filepath.Join(dir, "missing")
	nonObject := write("non-object.json", []byte("null"))
	wrongType := write("wrong-type.json", []byte(`{"instrument":"WTICO/USD","side":"long","entry":"70","stop":69.65,"target":70.7,"holdMinutes":120,"decision":"2024-03-11T14:00:00Z"}`))
	args := func(spec, plan, data string) []string {
		return []string{"--spec", spec, "--plan", plan, "--data", data}
	}
	for _, c := range []struct {
		name string
		args []string
		code int
	}{
		{"missing required flag", []string{"--spec", specPath, "--plan", planPath}, 2},
		{"unknown flag", []string{"--bogus"}, 2},
		{"extra argument", append(args(specPath, planPath, dataPath), "extra"), 2},
		{"unreadable spec: missing path", args(missing, planPath, dataPath), 1},
		{"unreadable plan: missing path", args(specPath, missing, dataPath), 1},
		{"unreadable data: missing path", args(specPath, planPath, missing), 1},
		{"unreadable spec: directory path", args(dir, planPath, dataPath), 1},
		{"unreadable plan: directory path", args(specPath, dir, dataPath), 1},
		{"unreadable data: directory path", args(specPath, planPath, dir), 1},
		{"empty spec file", args(empty, planPath, dataPath), 1},
		{"empty plan file", args(specPath, empty, dataPath), 1},
		{"empty data file", args(specPath, planPath, empty), 1},
		{"non-object plan JSON", args(specPath, nonObject, dataPath), 1},
		{"wrong-type plan JSON", args(specPath, wrongType, dataPath), 1},
	} {
		var out, errOut bytes.Buffer
		if got := run(c.args, &out, &errOut); got != c.code || out.Len() != 0 || errOut.Len() == 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit %d with empty stdout and a message on stderr", c.name, got, out.String(), errOut.String(), c.code)
		}
	}
}
