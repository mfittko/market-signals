// Command pg2sqlite copies the live Postgres database into a new SQLite file, once, while the api is stopped.
// It reads the Postgres URL from MS_DATABASE_URL, never from argv, and refuses an existing target before it reads it.
//
//	MS_DATABASE_URL=... go run ./cmd/pg2sqlite -to <path>
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// opener opens the source database named by url and returns the query that reads its key sequences.
type opener func(url string) (*sql.DB, seqSQL, error)

func openPostgres(url string) (*sql.DB, seqSQL, error) {
	d, err := sql.Open("pgx", url)
	return d, pgSeq, err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, openPostgres, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, open opener, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pg2sqlite", flag.ContinueOnError)
	flags.SetOutput(stderr)
	to := flags.String("to", "", "new SQLite file to write; it and its .partial, -wal and -shm files must not exist")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *to == "" {
		fmt.Fprintln(stderr, "-to must name the new SQLite file")
		return 2
	}
	for _, p := range []string{*to, *to + ".partial"} {
		for _, f := range []string{p, p + "-wal", p + "-shm"} {
			if _, err := os.Lstat(f); err == nil {
				fmt.Fprintf(stderr, "refusing: %s exists; delete it first\n", f)
				return 1
			} else if !errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(stderr, "refusing: cannot check %s: %v\n", f, err)
				return 1
			}
		}
	}
	url := getenv("MS_DATABASE_URL")
	if url == "" {
		fmt.Fprintln(stderr, "MS_DATABASE_URL must name the Postgres database")
		return 2
	}
	src, seq, err := open(url)
	if err != nil {
		fmt.Fprintln(stderr, "open the source:", err)
		return 1
	}
	defer src.Close()
	if err := copyDB(ctx, src, seq, *to, stdout); err != nil {
		fmt.Fprintln(stderr, "pg2sqlite:", err)
		return 1
	}
	fmt.Fprintln(stdout, "copied into", *to)
	return 0
}
