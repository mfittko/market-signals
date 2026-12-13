CREATE TABLE predictions (
    id INTEGER PRIMARY KEY,
    engine_id INTEGER UNIQUE,
    instrument TEXT NOT NULL,
    granularity TEXT NOT NULL,
    candle_time TEXT NOT NULL,
    forming INTEGER NOT NULL CHECK (forming IN (0,1)),
    price REAL NOT NULL,
    horizon_bars INTEGER NOT NULL,
    -- Both writers use millisecond UTC ISO strings, so request order survives a later import.
    asked_at TEXT NOT NULL,
    provider TEXT NOT NULL,
    model TEXT,
    action TEXT NOT NULL CHECK (action IN ('long','short','no_trade')),
    probabilities TEXT NOT NULL CHECK (typeof(probabilities) <> 'blob' AND json_valid(probabilities)),
    confidence REAL,
    quality REAL NOT NULL,
    trend_confirmed REAL NOT NULL,
    latency_ms INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (typeof(state) <> 'blob' AND json_valid(state))
);
CREATE INDEX predictions_pair ON predictions (instrument, granularity, asked_at, id);
