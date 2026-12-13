CREATE TABLE predictions (
    id INTEGER PRIMARY KEY,
    engine_id INTEGER UNIQUE,
    instrument TEXT NOT NULL,
    granularity TEXT NOT NULL,
    candle_time TEXT NOT NULL CHECK (julianday(candle_time) IS NOT NULL),
    forming INTEGER NOT NULL CHECK (forming IN (0,1)),
    price REAL CHECK (abs(price) <= 1.7976931348623157e308),
    horizon_bars INTEGER NOT NULL CHECK (horizon_bars > 0),
    -- Both writers use millisecond UTC ISO strings, so request order survives a later import.
    asked_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', asked_at) IS asked_at
        AND substr(asked_at, 12, 2) BETWEEN '00' AND '23'),
    provider TEXT NOT NULL,
    model TEXT,
    action TEXT NOT NULL CHECK (action IN ('long','short','no_trade')),
    probabilities TEXT NOT NULL CHECK (typeof(probabilities) <> 'blob' AND json_valid(probabilities)),
    confidence REAL CHECK (abs(confidence) <= 1.7976931348623157e308),
    quality REAL CHECK (quality BETWEEN 0 AND 4),
    trend_confirmed REAL CHECK (trend_confirmed BETWEEN 0 AND 1),
    latency_ms INTEGER,
    state TEXT NOT NULL CHECK (typeof(state) <> 'blob' AND json_valid(state))
) STRICT;

-- A JSON null or an array is valid JSON but cannot be rendered as a prediction.
CREATE TRIGGER predictions_inputs BEFORE INSERT ON predictions
WHEN json_type(NEW.state) != 'object'
  OR EXISTS (SELECT 1 FROM json_each(NEW.state) WHERE type != 'text')
  OR json_type(NEW.probabilities) != 'object'
  OR (SELECT count(DISTINCT key) FROM json_each(NEW.probabilities) WHERE key IN ('long','short','no_trade')) != 3
  OR EXISTS (SELECT 1 FROM json_each(NEW.probabilities) WHERE type NOT IN ('integer','real') OR value NOT BETWEEN 0 AND 1)
BEGIN
    SELECT RAISE(ABORT, 'invalid prediction inputs or probabilities');
END;
CREATE INDEX predictions_pair ON predictions (instrument, granularity, asked_at, id);
