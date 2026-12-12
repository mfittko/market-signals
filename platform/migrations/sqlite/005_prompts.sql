-- Historical imports lack engine IDs. Distinguish those rows from Go drafts
-- even when a manual draft has exactly the same text in both databases.
ALTER TABLE prompt_versions RENAME TO old_prompts;
CREATE TABLE prompt_versions (
  id         INTEGER PRIMARY KEY CHECK (id > 0),
  gate       TEXT NOT NULL CHECK (gate IN ('filter', 'recheck')),
  version    INTEGER NOT NULL CHECK (version > 0),
  prompt     TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  active     INTEGER NOT NULL CHECK (active IN (0, 1)),
  engine_id  INTEGER UNIQUE CHECK (engine_id > 0),
  local      INTEGER NOT NULL DEFAULT 0 CHECK (local IN (0, 1)),
  UNIQUE (gate, version)
);
INSERT INTO prompt_versions (id, gate, version, prompt, created_by, created_at, active)
  SELECT rowid, gate, version, prompt, created_by, created_at, active FROM old_prompts;
DROP TABLE old_prompts;
-- Repeated bulk imports could leave several active versions. Fall back to
-- built-in rules until the next engine sync or explicit human activation.
UPDATE prompt_versions SET active=0 WHERE active=1 AND gate IN (
  SELECT gate FROM prompt_versions WHERE active=1 GROUP BY gate HAVING count(*) > 1
);
CREATE UNIQUE INDEX one_active_prompt ON prompt_versions(gate) WHERE active=1;
