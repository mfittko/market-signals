-- The watch tables with the follow-through rules: a watch can conclude, a trigger keeps its signal and an audit row
-- keeps the inputs of its decision. No released code has written a watch, so no row is copied. The children go before
-- the parent and no other table refers to these three, so no row is left with a dangling reference and foreign keys
-- can stay on.
DROP TABLE watch_audit;
DROP TABLE watch_triggers;
DROP TABLE watches;

-- Count openings across all instruments from 00:00 UTC inclusive to the next
-- midnight exclusive. Joins and unmatched triggers do not consume the ten slots.
CREATE TABLE watches (
    id INTEGER PRIMARY KEY,
    instrument TEXT NOT NULL,
    opened_at TEXT NOT NULL CHECK (opened_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    deadline TEXT NOT NULL CHECK (deadline GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    hard_deadline TEXT NOT NULL CHECK (hard_deadline GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    state TEXT NOT NULL CHECK (state IN ('open','waiting for data','discarded','concluded')),
    outcome TEXT NOT NULL DEFAULT '',
    held_back INTEGER NOT NULL DEFAULT 0 CHECK (held_back IN (0,1)),
    CHECK (CASE state
        WHEN 'discarded' THEN outcome IN ('lifetime','retraced','unconfirmed')
        WHEN 'concluded' THEN outcome IN ('reversal','exhausted')
        ELSE outcome = '' END)
) STRICT;

CREATE UNIQUE INDEX one_active_watch ON watches(instrument) WHERE state NOT IN ('discarded','concluded');
CREATE INDEX watch_openings ON watches(opened_at);

-- A NULL watch_id retains a trigger declined at the daily limit across restarts.
CREATE TABLE watch_triggers (
    id INTEGER PRIMARY KEY,
    watch_id INTEGER REFERENCES watches(id),
    instrument TEXT NOT NULL,
    granularity TEXT NOT NULL,
    bar_time TEXT NOT NULL CHECK (bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    signal TEXT NOT NULL CHECK (signal IN ('buy','sell')),
    arrived_at TEXT NOT NULL CHECK (arrived_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    UNIQUE (instrument, granularity, bar_time)
) STRICT;

CREATE TABLE watch_audit (
    watch_id INTEGER NOT NULL REFERENCES watches(id),
    bar_time TEXT NOT NULL CHECK (bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    candle TEXT NOT NULL CHECK (typeof(candle) <> 'blob' AND json_valid(candle)),
    decision TEXT NOT NULL,
    inputs TEXT NOT NULL CHECK (typeof(inputs) <> 'blob' AND json_valid(inputs)),
    PRIMARY KEY (watch_id, bar_time)
) STRICT;
