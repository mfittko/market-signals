-- Public IDs survive VACUUM and stay independent of engine source keys.
ALTER TABLE standing_rules RENAME TO old_rules;
CREATE TABLE standing_rules (
  id         INTEGER PRIMARY KEY CHECK (id > 0),
  source_key TEXT NOT NULL UNIQUE,
  content    TEXT NOT NULL,
  weight     INTEGER NOT NULL,
  source     TEXT NOT NULL,
  archived   INTEGER NOT NULL CHECK (archived IN (0, 1)),
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  updated_at TIMESTAMP NOT NULL
    CHECK (updated_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);
INSERT INTO standing_rules (source_key, content, weight, source, archived, created_at, updated_at)
  SELECT source_key, content, weight, source, archived, created_at, updated_at FROM old_rules ORDER BY rowid;
DROP TABLE old_rules;
