# 0002. The Go platform runs on SQLite

## Status

Accepted on 2026-12-04 (https://github.com/mfittko/market-signals/issues/467). It supersedes decision 1 of [0001](./0001-one-database-and-shared-agent-surfaces.md). Amended on 2026-12-26 for [a copy in a cluster](#a-copy-in-a-cluster).

## Context

ADR 0001 decision 1 set the end state as one database, PostgreSQL. The Go platform under `platform/` ran on a Docker Postgres until the live switch to SQLite on 2026-12-05.

The owner decided on 2026-12-04 that the stack is local and single-user. Running, backing up and guarding a Docker Postgres costs more than it gives. The epic is https://github.com/mfittko/market-signals/issues/467. Its first slice, https://github.com/mfittko/market-signals/issues/468, lays the SQLite foundation. `modernc.org/sqlite` is already a dependency, so the move adds no driver.

## Decision

1. The Go platform stores its data in one SQLite file per stack, through `modernc.org/sqlite` and `database/sql`. The file is separate from the Node engine's files, so each domain keeps one writer. There is no dual backend.
2. Every connection runs with `foreign_keys=ON`, `journal_mode=WAL`, `recursive_triggers=ON`, a 10 second busy timeout and the default `synchronous=FULL`. Every write transaction starts with `BEGIN IMMEDIATE`, so writes are serial and need no row or advisory locks.
3. The schema is one squashed file, `platform/migrations/sqlite/001_schema.sql`, in place of the Postgres migrations 001 to 015. Later changes are new numbered files. `PRAGMA user_version` records the applied number.
4. Times are UTC text in the form `2006-01-02T15:04:05.000000Z`. A CHECK on every time column refuses any other form.
5. One stack runs per database file. A `flock` on the symlink-resolved database path plus `.lock` enforces it and records the holder's pid, address and start time.

### Postgres-ready rule

SQLite is the only backend that ships and runs in CI. The port keeps a later Postgres return cheap, without code that nobody runs:

- every package uses `database/sql`;
- SQL that both engines accept is preferred where it costs nothing: `RETURNING`, `ON CONFLICT`, JSON `->>`, and times passed in from Go;
- the SQLite-only parts (the write transaction helper, the stack lock and the schema runner) live in `platform/internal/db`. The queue claim runs portable SQL in `platform/internal/queue` through `db.Write`.

### A copy in a cluster

The owner decided on 2026-12-26 (https://github.com/mfittko/market-signals/issues/123): a copy that runs in a Kubernetes cluster keeps SQLite. Each person has one copy, with one api and its own database file on a volume. Postgres comes with the multi-tenant system, in which several people share one system.

The lock of decision 5 works only between processes on one node. In a cluster, one replica, the strategy `Recreate` and a volume for one node keep a second api away. `platform/deploy/README.md` describes the operation.

### Revisit trigger

Revisit this decision when the multi-tenant system has a date. Postgres is then one bounded epic of about 3 to 4 lanes.

## Consequences

- The Postgres migrations, pgx and the Postgres stack lock are gone. Slice 7c (https://github.com/mfittko/market-signals/issues/490) deleted `cmd/pg2sqlite`, pgx, `platform/docker-compose.yml` and the `switch-launchd.sh up` guard after the soak.
- Tests need no database service. Each test gets a migrated file under its own temporary directory and may run in parallel.
- A long write transaction, such as a large import, holds the only write lock and stalls the api for its duration.
- Parallel paper bookings of several bots share one cash pool safely. Each booking is one serial write transaction. It checks the caps inside the transaction and debits the cash with one conditional UPDATE. The ledger rules run in Go in `platform/internal/ledger`. Two alternatives were rejected. A lock per portfolio adds nothing, because one account exists and SQLite allows one writer at a time. A version check with a retry needs retry code and gives no more safety.
- TEXT compares JSON by bytes, where `jsonb` compared by content. Plan and digest comparisons need a canonical form.
- The live data moved to the SQLite file once, through `cmd/pg2sqlite`, on 2026-12-05. `platform/scripts/backup.sh` copies `platform/.dev/ms.db` and the files `settings.json`, `notes.md` and `pb1.jsonl` from `data/`, and `platform/scripts/backup.sh restore` puts it back.
