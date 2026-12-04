-- The two list columns become JSON arrays, so the queue binds the same JSON text on Postgres and SQLite.
-- pgx readers keep scanning them into []string through the JSON codec.
ALTER TABLE agents ALTER COLUMN allowed_tools TYPE jsonb USING to_jsonb(allowed_tools);
ALTER TABLE workers ALTER COLUMN runtimes TYPE jsonb USING to_jsonb(runtimes);
