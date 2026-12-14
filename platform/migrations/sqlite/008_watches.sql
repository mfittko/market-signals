-- Count openings across all instruments from 00:00 UTC inclusive to the next
-- midnight exclusive. Joins and unmatched triggers do not consume the ten slots.
CREATE TABLE watches (
    id INTEGER PRIMARY KEY,
    instrument TEXT NOT NULL,
    opened_at TEXT NOT NULL CHECK (opened_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    deadline TEXT NOT NULL CHECK (deadline GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    hard_deadline TEXT NOT NULL CHECK (hard_deadline GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    state TEXT NOT NULL CHECK (state IN ('open','waiting for data','discarded')),
    outcome TEXT NOT NULL DEFAULT '',
    held_back INTEGER NOT NULL DEFAULT 0 CHECK (held_back IN (0,1)),
    CHECK (outcome = CASE state WHEN 'discarded' THEN 'lifetime' ELSE '' END)
) STRICT;

CREATE UNIQUE INDEX one_active_watch ON watches(instrument) WHERE state <> 'discarded';
CREATE INDEX watch_openings ON watches(opened_at);

-- A NULL watch_id retains a trigger declined at the daily limit across restarts.
CREATE TABLE watch_triggers (
    id INTEGER PRIMARY KEY,
    watch_id INTEGER REFERENCES watches(id),
    instrument TEXT NOT NULL,
    granularity TEXT NOT NULL,
    bar_time TEXT NOT NULL CHECK (bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    arrived_at TEXT NOT NULL CHECK (arrived_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    UNIQUE (instrument, granularity, bar_time)
) STRICT;

CREATE TABLE watch_audit (
    watch_id INTEGER NOT NULL REFERENCES watches(id),
    bar_time TEXT NOT NULL CHECK (bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    candle TEXT NOT NULL CHECK (typeof(candle) <> 'blob' AND json_valid(candle)),
    decision TEXT NOT NULL,
    PRIMARY KEY (watch_id, bar_time)
) STRICT;
