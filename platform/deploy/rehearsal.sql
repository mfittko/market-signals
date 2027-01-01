-- Turns a copy of a backup into a rehearsal copy without keys, bots, enabled agents and login factors. See move.md.
-- It deletes data, so never run it on the database of a running copy or on the only backup:
--   sqlite3 -bail <copy of ms.db> <platform/deploy/rehearsal.sql
PRAGMA journal_mode = DELETE; -- gives one file without -wal, and fails here while another process uses the database
PRAGMA foreign_keys = ON; -- a deleted login factor takes its passkeys with it
-- An older database has no table login_factors. SQLite then finds this empty one, because it looks in the main database first.
ATTACH ':memory:' AS fallback;
CREATE TABLE fallback.login_factors (user);
BEGIN;
DELETE FROM settings WHERE key NOT IN ('watchers', 'cycleMinutes');
-- Without its key, a watched pair of another source than OANDA would be a fault in health. These are the prefixes of
-- settings.NoSignals. The value is one JSON string with commas between the pairs, so "," makes a JSON list of it.
UPDATE settings SET value = json_quote(coalesce((
  SELECT group_concat(pair.value, ',' ORDER BY pair.key) FROM json_each('[' || replace(settings.value, ',', '","') || ']') AS pair
  WHERE upper(substr(trim(pair.value), 1, 4)) NOT IN ('ALP/', 'ALA/', 'MAS/')), '')) WHERE key = 'watchers';
UPDATE agents SET enabled = 0;
DELETE FROM login_factors;
COMMIT;
VACUUM; -- writes the file again without the bytes of the deleted rows
SELECT 'done'; -- a run that ended before this line can leave the bytes of the keys in the file
