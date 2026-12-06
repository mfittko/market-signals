-- The cycle runner's cursor and health record, one row per granularity. internal/scheduler is its only writer.
-- bucket is the last started n-minute bucket; a NULL finished_at means that cycle never finished and reruns.
CREATE TABLE cycle_cursor (
  granularity TEXT NOT NULL PRIMARY KEY,
  minutes     INTEGER NOT NULL,
  bucket      INTEGER NOT NULL,
  started_at  TIMESTAMP NOT NULL
    CHECK (started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  finished_at TIMESTAMP
    CHECK (finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  outcome     TEXT CHECK (outcome IN ('ok', 'hook_error', 'deadline')),
  detail      TEXT
);
