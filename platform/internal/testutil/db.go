// Package testutil gives tests a migrated database. DB gives each test its own SQLite file; only the stack-lock
// test in internal/db still reads a Postgres URL.
package testutil

import (
	"errors"
	"os"
)

// Required reports whether a missing Postgres must fail the run. CI and
// MS_REQUIRE_DB=1 set it, so a broken service container cannot pass as a skip.
func Required() bool {
	return os.Getenv("CI") != "" || os.Getenv("MS_REQUIRE_DB") == "1"
}

// DatabaseURL returns MS_TEST_DATABASE_URL. No credential is committed: scripts/dev.sh
// writes the URL to platform/.dev/dev/env (development) and platform/.dev/env (live), and CI sets it for its service container.
func DatabaseURL() (string, error) {
	if u := os.Getenv("MS_TEST_DATABASE_URL"); u != "" {
		return u, nil
	}
	return "", errors.New("MS_TEST_DATABASE_URL is not set (scripts/dev.sh up writes it to platform/.dev/dev/env)")
}
