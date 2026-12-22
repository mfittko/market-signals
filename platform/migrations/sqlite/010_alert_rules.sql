-- The operator's alert rules. internal/rules is the only writer. AUTOINCREMENT never gives a deleted rule's id to a
-- new rule, so an old page or an old alert id cannot address the wrong rule.
-- evaluated_to is a bar close time: only bars that close after it are evaluated.
CREATE TABLE alert_rules (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  version       INTEGER NOT NULL,
  instrument    TEXT NOT NULL,
  timeframe     TEXT NOT NULL,
  conditions    TEXT NOT NULL CHECK (typeof(conditions) <> 'blob' AND json_valid(conditions)),
  cooldown_bars INTEGER NOT NULL CHECK (cooldown_bars >= 0),
  mode          TEXT NOT NULL CHECK (mode IN ('once', 'repeat')),
  expires_at    TIMESTAMP NOT NULL
    CHECK (expires_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  muted         INTEGER NOT NULL DEFAULT 0 CHECK (muted IN (0, 1)),
  evaluated_to  TIMESTAMP NOT NULL
    CHECK (evaluated_to GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  reason        TEXT NOT NULL DEFAULT ''
);

-- bar_time is the open time of the matched bar, as in candles.
CREATE TABLE alert_rule_fires (
  rule_id  INTEGER NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
  bar_time TIMESTAMP NOT NULL
    CHECK (bar_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  close    REAL NOT NULL,
  PRIMARY KEY (rule_id, bar_time)
);
