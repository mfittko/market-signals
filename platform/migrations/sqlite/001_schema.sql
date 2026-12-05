-- The squashed final state of the earlier Postgres migrations 001 to 015.
-- Times are UTC text 2006-01-02T15:04:05.000000Z, written with db.TS; each CHECK refuses any other form.
-- JSON values and arrays are TEXT holding valid JSON; each CHECK refuses a BLOB, which SQLite may read as binary
-- JSON, and any invalid text. Booleans are INTEGER 0 or 1.

CREATE TABLE agents (
  id            TEXT NOT NULL PRIMARY KEY,
  name          TEXT NOT NULL,
  instrument    TEXT NOT NULL,
  granularity   TEXT NOT NULL,
  runtime       TEXT NOT NULL CHECK (runtime IN ('mock', 'llm', 'claude-code')),
  model         TEXT,
  strategy_name TEXT,
  allowed_tools TEXT NOT NULL CHECK (typeof(allowed_tools) <> 'blob' AND json_valid(allowed_tools)),
  budgets       TEXT NOT NULL DEFAULT '{}' CHECK (typeof(budgets) <> 'blob' AND json_valid(budgets)),
  enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
  created_at    TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  legacy_bot    INTEGER NOT NULL DEFAULT 0 CHECK (legacy_bot IN (0, 1))
);

CREATE TABLE sessions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  agent_id   TEXT NOT NULL UNIQUE REFERENCES agents(id) ON DELETE CASCADE,
  notes      TEXT NOT NULL DEFAULT '[]' CHECK (typeof(notes) <> 'blob' AND json_valid(notes)),
  created_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE snapshots (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  idem_key    TEXT NOT NULL UNIQUE,
  instrument  TEXT NOT NULL,
  granularity TEXT NOT NULL,
  event       TEXT NOT NULL,
  source      TEXT NOT NULL CHECK (source IN ('engine', 'operator', 'demo', 'monitor')),
  payload     TEXT NOT NULL CHECK (typeof(payload) <> 'blob' AND json_valid(payload)),
  digest      TEXT NOT NULL,
  taken_at    TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (taken_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TRIGGER snapshots_no_update BEFORE UPDATE ON snapshots
BEGIN
  SELECT RAISE(ABORT, 'snapshots are immutable');
END;

CREATE TRIGGER snapshots_no_delete BEFORE DELETE ON snapshots
BEGIN
  SELECT RAISE(ABORT, 'snapshots are immutable');
END;

CREATE TABLE runs (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  agent_id         TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  session_id       INTEGER NOT NULL REFERENCES sessions(id),
  snapshot_id      INTEGER NOT NULL REFERENCES snapshots(id),
  trigger          TEXT NOT NULL,
  status           TEXT NOT NULL DEFAULT 'queued' CHECK (status IN
    ('queued', 'running', 'waiting_for_event', 'awaiting_approval',
     'succeeded', 'failed', 'cancelled', 'expired')),
  attempts_made    INTEGER NOT NULL DEFAULT 0,
  max_attempts     INTEGER NOT NULL DEFAULT 3,
  followups_used   INTEGER NOT NULL DEFAULT 0,
  cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
  run_after        TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (run_after GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  wait_reason      TEXT,
  wait_until       TIMESTAMP
    CHECK (wait_until GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  stop_reason      TEXT,
  proposal         TEXT CHECK (typeof(proposal) <> 'blob' AND json_valid(proposal)),
  validation       TEXT CHECK (typeof(validation) <> 'blob' AND json_valid(validation)),
  legacy_decision  TEXT CHECK (typeof(legacy_decision) <> 'blob' AND json_valid(legacy_decision)),
  comparison       TEXT NOT NULL DEFAULT 'pending' CHECK (comparison IN ('pending', 'agree', 'differ', 'no_legacy')),
  usage            TEXT NOT NULL DEFAULT '{}' CHECK (typeof(usage) <> 'blob' AND json_valid(usage)),
  created_at       TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  updated_at       TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (updated_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  finished_at      TIMESTAMP
    CHECK (finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  strategy         TEXT CHECK (typeof(strategy) <> 'blob' AND json_valid(strategy)),
  UNIQUE (agent_id, snapshot_id)
);
CREATE INDEX runs_claim_idx ON runs (status, run_after) WHERE status IN ('queued', 'waiting_for_event');
CREATE INDEX runs_recent_idx ON runs (id DESC);

CREATE TABLE attempts (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id           INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  attempt_no       INTEGER NOT NULL,
  worker_id        TEXT NOT NULL,
  fence            INTEGER NOT NULL,
  status           TEXT NOT NULL DEFAULT 'running' CHECK (status IN
    ('running', 'succeeded', 'waiting', 'failed', 'cancelled', 'expired')),
  lease_expires_at TIMESTAMP NOT NULL
    CHECK (lease_expires_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  pending_wait     TEXT CHECK (typeof(pending_wait) <> 'blob' AND json_valid(pending_wait)),
  tool_calls       INTEGER NOT NULL DEFAULT 0,
  started_at       TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  ended_at         TIMESTAMP
    CHECK (ended_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  error            TEXT,
  usage            TEXT NOT NULL DEFAULT '{}' CHECK (typeof(usage) <> 'blob' AND json_valid(usage)),
  UNIQUE (run_id, attempt_no)
);
CREATE INDEX attempts_lease_idx ON attempts (lease_expires_at) WHERE status = 'running';

CREATE TABLE run_events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id     INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  attempt_id INTEGER REFERENCES attempts(id) ON DELETE SET NULL,
  kind       TEXT NOT NULL,
  payload    TEXT NOT NULL DEFAULT '{}' CHECK (typeof(payload) <> 'blob' AND json_valid(payload)),
  at         TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);
CREATE INDEX run_events_run_idx ON run_events (run_id, id);

CREATE TABLE workers (
  id           TEXT NOT NULL PRIMARY KEY,
  runtimes     TEXT NOT NULL CHECK (typeof(runtimes) <> 'blob' AND json_valid(runtimes)),
  capabilities TEXT NOT NULL DEFAULT '{}' CHECK (typeof(capabilities) <> 'blob' AND json_valid(capabilities)),
  last_seen    TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (last_seen GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE instruments (
  symbol     TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  market     TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE candles (
  instrument  TEXT NOT NULL,
  granularity TEXT NOT NULL,
  time        TIMESTAMP NOT NULL
    CHECK (time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  open        REAL NOT NULL,
  high        REAL NOT NULL,
  low         REAL NOT NULL,
  close       REAL NOT NULL,
  volume      REAL,
  PRIMARY KEY (instrument, granularity, time)
);

CREATE TABLE signals (
  instrument  TEXT NOT NULL,
  granularity TEXT NOT NULL,
  time        TIMESTAMP NOT NULL
    CHECK (time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  kind        TEXT NOT NULL,
  signal      TEXT NOT NULL,
  price       REAL,
  win_rate    REAL,
  verdict     TEXT,
  reason      TEXT,
  notified    INTEGER NOT NULL DEFAULT 0 CHECK (notified IN (0, 1)),
  PRIMARY KEY (instrument, granularity, time, kind)
);

CREATE TABLE signal_snapshots (
  instrument            TEXT NOT NULL,
  granularity           TEXT NOT NULL,
  time                  TIMESTAMP NOT NULL
    CHECK (time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  schema_version        INTEGER NOT NULL,
  snapshot              TEXT NOT NULL CHECK (typeof(snapshot) <> 'blob' AND json_valid(snapshot)),
  filter_verdict        TEXT,
  filter_model          TEXT,
  filter_prompt_hash    TEXT,
  filter_prompt_version TEXT,
  context               TEXT CHECK (typeof(context) <> 'blob' AND json_valid(context)),
  PRIMARY KEY (instrument, granularity, time)
);

CREATE TABLE strategies (
  name        TEXT NOT NULL,
  version     INTEGER NOT NULL,
  prompt      TEXT NOT NULL,
  spec        TEXT CHECK (typeof(spec) <> 'blob' AND json_valid(spec)),
  instruments TEXT,
  created_by  TEXT NOT NULL,
  created_at  TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  active      INTEGER NOT NULL CHECK (active IN (0, 1)),
  archived    INTEGER NOT NULL CHECK (archived IN (0, 1)),
  instrument  TEXT,
  granularity TEXT,
  dedicated   INTEGER NOT NULL CHECK (dedicated IN (0, 1)),
  engine_id   INTEGER UNIQUE,
  PRIMARY KEY (name, version)
);

CREATE TABLE trades (
  source_key    TEXT NOT NULL PRIMARY KEY,
  position_id   INTEGER NOT NULL,
  instrument    TEXT NOT NULL,
  granularity   TEXT,
  side          TEXT NOT NULL CHECK (side IN ('long', 'short')),
  notional      REAL NOT NULL,
  units         REAL NOT NULL,
  entry_price   REAL NOT NULL,
  entry_time    TIMESTAMP NOT NULL
    CHECK (entry_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  close_price   REAL NOT NULL,
  close_time    TIMESTAMP NOT NULL
    CHECK (close_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  leverage      REAL NOT NULL,
  realized      REAL NOT NULL,
  close_reason  TEXT NOT NULL,
  strategy_hash TEXT,
  strategy_name TEXT
);
CREATE INDEX trades_instrument_idx ON trades (instrument, close_time);

CREATE TABLE bot_journal (
  source_key  TEXT NOT NULL PRIMARY KEY,
  at          TIMESTAMP NOT NULL
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  action      TEXT NOT NULL,
  position_id INTEGER,
  reason      TEXT,
  context     TEXT CHECK (typeof(context) <> 'blob' AND json_valid(context))
);
CREATE INDEX bot_journal_at_idx ON bot_journal (at);

CREATE TABLE portfolio_account (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  starting_balance REAL NOT NULL,
  cash             REAL NOT NULL,
  halted           INTEGER NOT NULL CHECK (halted IN (0, 1)),
  peak_equity      REAL,
  created_at       TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE chat_threads (
  source_key  TEXT NOT NULL PRIMARY KEY,
  title       TEXT NOT NULL,
  instrument  TEXT,
  granularity TEXT,
  created_at  TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE chat_messages (
  source_key TEXT NOT NULL PRIMARY KEY,
  thread_key TEXT NOT NULL REFERENCES chat_threads(source_key) ON DELETE CASCADE,
  role       TEXT NOT NULL,
  content    TEXT NOT NULL,
  context    TEXT CHECK (typeof(context) <> 'blob' AND json_valid(context)),
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);
CREATE INDEX chat_messages_thread_idx ON chat_messages (thread_key, created_at);

CREATE TABLE standing_rules (
  source_key TEXT NOT NULL PRIMARY KEY,
  content    TEXT NOT NULL,
  weight     INTEGER NOT NULL,
  source     TEXT NOT NULL,
  archived   INTEGER NOT NULL CHECK (archived IN (0, 1)),
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  updated_at TIMESTAMP NOT NULL
    CHECK (updated_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE prompt_versions (
  gate       TEXT NOT NULL,
  version    INTEGER NOT NULL,
  prompt     TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  active     INTEGER NOT NULL CHECK (active IN (0, 1)),
  PRIMARY KEY (gate, version)
);

CREATE TABLE rechecks (
  source_key     TEXT NOT NULL PRIMARY KEY,
  instrument     TEXT NOT NULL,
  granularity    TEXT NOT NULL,
  signal_time    TIMESTAMP NOT NULL
    CHECK (signal_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  at             TIMESTAMP NOT NULL
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  verdict        TEXT NOT NULL,
  reason         TEXT,
  prompt_version TEXT
);

CREATE TABLE import_runs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  started_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  source     TEXT NOT NULL,
  dry_run    INTEGER NOT NULL CHECK (dry_run IN (0, 1)),
  report     TEXT NOT NULL CHECK (typeof(report) <> 'blob' AND json_valid(report))
);

CREATE TABLE shadow_positions (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  agent_id        TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  run_id          INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  instrument      TEXT NOT NULL,
  granularity     TEXT NOT NULL,
  side            TEXT NOT NULL CHECK (side IN ('long', 'short')),
  notional        REAL NOT NULL,
  entry_price     REAL NOT NULL,
  entry_time      TIMESTAMP NOT NULL
    CHECK (entry_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  initial_stop    REAL NOT NULL,
  stop            REAL NOT NULL,
  target          REAL,
  plan            TEXT NOT NULL DEFAULT '{}' CHECK (typeof(plan) <> 'blob' AND json_valid(plan)),
  bars_held       INTEGER NOT NULL DEFAULT 0,
  best            REAL,
  last_close      REAL,
  last_bar_time   TIMESTAMP
    CHECK (last_bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  last_fired      TEXT NOT NULL DEFAULT '{}' CHECK (typeof(last_fired) <> 'blob' AND json_valid(last_fired)),
  status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
  exit_price      REAL,
  exit_time       TIMESTAMP
    CHECK (exit_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  exit_reason     TEXT,
  realized        REAL,
  wakes           INTEGER NOT NULL DEFAULT 0,
  failed_wakes    INTEGER NOT NULL DEFAULT 0,
  needs_attention INTEGER NOT NULL DEFAULT 0 CHECK (needs_attention IN (0, 1)),
  created_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);
CREATE UNIQUE INDEX shadow_positions_one_open ON shadow_positions (agent_id) WHERE status = 'open';
CREATE UNIQUE INDEX shadow_positions_run ON shadow_positions (run_id);
CREATE INDEX shadow_positions_status ON shadow_positions (status, instrument);

CREATE TABLE position_events (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  position_id INTEGER NOT NULL REFERENCES shadow_positions(id) ON DELETE CASCADE,
  at          TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  kind        TEXT NOT NULL, -- opened | trail | exit | wake | wake_skipped | wake_failed | wake_hold | wake_ignored | tighten | tripwires | attention | feed_gap | open_ignored
  payload     TEXT NOT NULL DEFAULT '{}' CHECK (typeof(payload) <> 'blob' AND json_valid(payload))
);
CREATE INDEX position_events_position ON position_events (position_id, id);

CREATE TABLE news_triage (
  instrument    TEXT NOT NULL,
  title         TEXT NOT NULL,
  title_en      TEXT NOT NULL DEFAULT '',
  relevant      INTEGER NOT NULL CHECK (relevant IN (0, 1)),
  url           TEXT,
  summary       TEXT NOT NULL DEFAULT '',
  summarized_at TIMESTAMP
    CHECK (summarized_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  created_at    TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  PRIMARY KEY (instrument, title)
);

CREATE TABLE settings_revisions (
  revision   INTEGER PRIMARY KEY AUTOINCREMENT,
  source     TEXT NOT NULL CHECK (source IN ('import', 'api', 'operator')),
  keys       TEXT NOT NULL CHECK (typeof(keys) <> 'blob' AND json_valid(keys)) CHECK (json_array_length(keys) > 0),
  created_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE settings (
  key      TEXT NOT NULL PRIMARY KEY,
  value    TEXT NOT NULL CHECK (typeof(value) <> 'blob' AND json_valid(value)),
  revision INTEGER NOT NULL REFERENCES settings_revisions (revision)
);

CREATE TABLE ledger_account (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  starting_balance REAL NOT NULL,
  cash             REAL NOT NULL,
  halted           INTEGER NOT NULL DEFAULT 0 CHECK (halted IN (0, 1)),
  created_at       TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE ledger_positions (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  instrument     TEXT NOT NULL,
  side           TEXT NOT NULL CHECK (side IN ('long', 'short')),
  notional       REAL NOT NULL,
  units          REAL NOT NULL,
  entry_price    REAL NOT NULL,
  entry_time     TIMESTAMP NOT NULL
    CHECK (entry_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  leverage       REAL NOT NULL,
  margin         REAL NOT NULL,
  stop           REAL NOT NULL,
  target         REAL,
  last_mark      REAL NOT NULL,
  last_mark_at   TIMESTAMP NOT NULL
    CHECK (last_mark_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  granularity    TEXT,
  parent_id      INTEGER REFERENCES ledger_positions (id),
  closed_at      TIMESTAMP
    CHECK (closed_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  last_judged_at TIMESTAMP
    CHECK (last_judged_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE ledger_trades (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  position_id  INTEGER NOT NULL UNIQUE REFERENCES ledger_positions (id),
  instrument   TEXT NOT NULL,
  side         TEXT NOT NULL,
  notional     REAL NOT NULL,
  units        REAL NOT NULL,
  entry_price  REAL NOT NULL,
  entry_time   TIMESTAMP NOT NULL
    CHECK (entry_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  close_price  REAL NOT NULL,
  close_time   TIMESTAMP NOT NULL
    CHECK (close_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  leverage     REAL NOT NULL,
  realized     REAL NOT NULL,
  close_reason TEXT NOT NULL,
  granularity  TEXT
);

CREATE TABLE ledger_journal (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  at              TIMESTAMP NOT NULL
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  action          TEXT NOT NULL,
  position_id     INTEGER,
  reason          TEXT,
  context         TEXT CHECK (typeof(context) <> 'blob' AND json_valid(context)),
  idempotency_key TEXT
);

CREATE TABLE ledger_requests (
  idempotency_key TEXT NOT NULL PRIMARY KEY,
  op              TEXT NOT NULL,
  target_id       INTEGER,
  position_id     INTEGER,
  created_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE TABLE model_spend (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  at                TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  call_site         TEXT NOT NULL CHECK (call_site <> ''),
  provider          TEXT NOT NULL,
  model             TEXT NOT NULL,
  priced_as         TEXT NOT NULL,
  prompt_tokens     INTEGER NOT NULL CHECK (prompt_tokens >= 0),
  completion_tokens INTEGER NOT NULL CHECK (completion_tokens >= 0),
  estimated         INTEGER NOT NULL DEFAULT 0 CHECK (estimated IN (0, 1)),
  cost_usd          REAL NOT NULL CHECK (cost_usd >= 0),
  run_id            INTEGER REFERENCES runs (id) ON DELETE SET NULL
);
CREATE INDEX model_spend_at_idx ON model_spend (at);

CREATE TABLE alert_deliveries (
  alert_id        TEXT NOT NULL CHECK (alert_id <> ''),
  adapter         TEXT NOT NULL CHECK (adapter <> ''),
  event           TEXT NOT NULL CHECK (typeof(event) <> 'blob' AND json_valid(event)),
  status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
  attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  next_attempt_at TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (next_attempt_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  last_error      TEXT,
  created_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  updated_at      TIMESTAMP NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now'))
    CHECK (updated_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  PRIMARY KEY (alert_id, adapter)
);
