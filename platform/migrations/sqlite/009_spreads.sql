CREATE TABLE candle_spreads (
    instrument TEXT NOT NULL,
    granularity TEXT NOT NULL,
    time TEXT NOT NULL,
    spread REAL NOT NULL CHECK (spread > 0),
    PRIMARY KEY (instrument, granularity, time),
    FOREIGN KEY (instrument, granularity, time) REFERENCES candles ON DELETE CASCADE
);

-- A replacement midpoint invalidates the old quote even when the writer has no sides.
CREATE TRIGGER candles_clear_spread AFTER UPDATE ON candles
BEGIN
    DELETE FROM candle_spreads WHERE instrument=OLD.instrument AND granularity=OLD.granularity AND time=OLD.time;
END;
