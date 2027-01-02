// Command research-replay prints the earlier New York sessions on which a fixed
// plan can be checked at the same clock time. It reads local files and nothing else.
//
//	go run ./cmd/research-replay --spec ../docs/research/experiments/e0/spec.json --plan <plan.json> --data <export.csv>
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/mfittko/market-signals/platform/internal/research"
)

const usage = "usage: research-replay --spec <spec.json> --plan <plan.json> --data <export.csv>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("research-replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", "", "spec JSON path")
	planPath := fs.String("plan", "", "plan JSON path")
	dataPath := fs.String("data", "", "export CSV path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *specPath == "" || *planPath == "" || *dataPath == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "research-replay:", err)
		return 1
	}
	specJSON, err := os.ReadFile(*specPath)
	if err != nil {
		return fail(err)
	}
	planJSON, err := os.ReadFile(*planPath)
	if err != nil {
		return fail(err)
	}
	f, err := os.Open(*dataPath)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	res, err := research.Sessions(specJSON, planJSON, bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return fail(err)
	}
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return fail(err)
	}
	if _, err := stdout.Write(append(out, '\n')); err != nil {
		return fail(err)
	}
	return 0
}
