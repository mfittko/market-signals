-- The source of the prices of each instrument, its name at that source (NULL is the same as symbol) and its kind.
-- The defaults describe the instruments that exist before this migration.
ALTER TABLE instruments ADD COLUMN source TEXT NOT NULL DEFAULT 'oanda';
ALTER TABLE instruments ADD COLUMN provider_symbol TEXT;
ALTER TABLE instruments ADD COLUMN kind TEXT NOT NULL DEFAULT 'cfd' CHECK (kind IN ('cfd','etf','stock','crypto'));

-- The stored bars belong to the source, and the bars of two sources never mix. The trigger refuses an update of source.
CREATE TRIGGER instruments_source_fixed BEFORE UPDATE OF source ON instruments WHEN NEW.source <> OLD.source
BEGIN
    SELECT RAISE(ABORT, 'the source of an instrument cannot change; add a new instrument');
END;
