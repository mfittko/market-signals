-- The log of the changes that the copilot made. internal/api is the only writer, and no row changes after its insert.
-- object is the number of the alert rule, or of the memory for save_memory. It is no foreign key, because the row outlives that object.
-- reverses names the row that an Undo reversed. It is unique, so an Undo works once, also after a restart.
CREATE TABLE copilot_actions (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  at        TIMESTAMP NOT NULL
    CHECK (at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  source    TEXT NOT NULL,
  action    TEXT NOT NULL,
  object    TEXT NOT NULL,
  old_value TEXT NOT NULL,
  new_value TEXT NOT NULL,
  reverses  INTEGER UNIQUE REFERENCES copilot_actions(id)
);
