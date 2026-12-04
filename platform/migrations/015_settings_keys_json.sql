-- settings_revisions.keys becomes a JSON array, so the settings store binds the same JSON text on Postgres and
-- SQLite. The cardinality CHECK goes first: the type change would reparse it, and cardinality(jsonb) does not exist.
ALTER TABLE settings_revisions DROP CONSTRAINT settings_revisions_keys_check;
ALTER TABLE settings_revisions ALTER COLUMN keys TYPE jsonb USING to_jsonb(keys);
ALTER TABLE settings_revisions ADD CONSTRAINT settings_revisions_keys_check CHECK (jsonb_array_length(keys) > 0);
