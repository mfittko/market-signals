# 0002. The Go platform runs on SQLite

## Status

Accepted on 2026-12-04 (https://github.com/mfittko/market-signals/issues/467). It supersedes decision 1 of [0001](./0001-one-database-and-shared-agent-surfaces.md).

## Context

ADR 0001 decision 1 set the end state as one database, PostgreSQL. The Go platform under `platform/` runs on a Docker Postgres today.

The owner decided on 2026-12-04 that the stack is local and single-user. Running, backing up and guarding a Docker Postgres costs more than it gives. The epic is https://github.com/mfittko/market-signals/issues/467. Its first slice, https://github.com/mfittko/market-signals/issues/468, lays the SQLite foundation. `modernc.org/sqlite` is already a dependency, so the move adds no driver.

## Decision

1. The Go platform stores its data in one SQLite file per stack, through `modernc.org/sqlite` and `database/sql`. The file is separate from the Node engine's files, so each domain keeps one writer. There is no dual backend.
2. Every connection runs with `foreign_keys=ON`, `journal_mode=WAL`, a 10 second busy timeout and the default `synchronous=FULL`. Every write transaction starts with `BEGIN IMMEDIATE`, so writes are serial and need no row or advisory locks.
3. The schema is one squashed file, `platform/migrations/sqlite/001_schema.sql`, in place of the Postgres migrations 001 to 013. Later changes are new numbered files. `PRAGMA user_version` records the applied number.
4. Times are UTC text in the form `2006-01-02T15:04:05.000000Z`. A CHECK on every time column refuses any other form.
5. One stack runs per database file. A `flock` on `<file>.lock` enforces it and records the holder's pid, address and start time.

### Postgres-ready rule

SQLite is the only backend that ships and runs in CI. The port keeps a later Postgres return cheap, without code that nobody runs:

- every package uses `database/sql`;
- SQL that both engines accept is preferred where it costs nothing: `RETURNING`, `ON CONFLICT`, JSON `->>`, and times passed in from Go;
- the SQLite-only parts (the write transaction helper, the queue claim, the stack lock and the schema runner) live in `platform/internal/db`.

### Revisit trigger

Revisit this decision when a server or multi-user deployment has a date. Opt-in Postgres is then one bounded epic of about 3 to 4 lanes.

## Consequences

- The Postgres migrations, pgx and the Postgres stack lock stay until the port's command wiring slice removes them.
- pgx returns for `platform/cmd/pg2sqlite` only, the one-time copy of the live Postgres data. Slice 7c deletes `cmd/pg2sqlite`, pgx and the `switch-launchd.sh up` guard after the soak.
- Tests need no database service. Each test gets a migrated file under its own temporary directory and may run in parallel.
- A long write transaction, such as a large import, holds the only write lock and stalls the api for its duration.
- TEXT compares JSON by bytes, where `jsonb` compared by content. Plan and digest comparisons need a canonical form.
- The live data moves to the SQLite file once, through `cmd/pg2sqlite`, before slice 7c.
