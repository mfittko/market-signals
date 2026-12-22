// Command shadow-report compares the Go paper bot with each agent and judges the sample against the thresholds in
// docs/decisions/0003-shadow-comparison-thresholds.md. It opens the database read-only and exits 0 for a failed
// threshold, because the report shows the verdict.
//
//	go run ./cmd/shadow-report --db <file>
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/mfittko/market-signals/platform/internal/evaluation"
)

func main() {
	path := flag.String("db", "", "SQLite database file (required; opened read-only)")
	flag.Parse()
	if *path == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := evaluation.ReadShadow(ctx, *path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "shadow-report:", err)
		os.Exit(1)
	}
	fmt.Print(report)
}
