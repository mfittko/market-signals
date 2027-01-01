import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';

const MIGRATIONS = 'platform/migrations/sqlite';
const SECRET = 'made-up-secret';
const KEYS = ['OPENAI_API_KEY', 'NEWSAPI_AI_KEY', 'GNEWS_KEY', 'PUSHOVER_TOKEN', 'INWORLD_API_KEY', 'ALPACA_PAPER_SECRET', 'a_key_of_a_later_version'];

// A store in WAL mode, as the api leaves it, with made-up keys, a bot, an enabled agent and an authenticator.
const fixture = (t, { factors = true, watchers = 'XAU/USD|H1,ALP/SPY|M5,BCO/USD|M5,ALA/AAPL|M5, alp/QQQ|M15,MAS/MSFT|M1,EUR/USD|M15' } = {}) => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-rehearsal-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const file = join(dir, 'ms.db');
  const db = new DatabaseSync(file);
  db.exec('PRAGMA journal_mode = WAL');
  for (const f of readdirSync(MIGRATIONS).filter((n) => n.endsWith('.sql')).sort()) db.exec(readFileSync(join(MIGRATIONS, f), 'utf8'));
  db.exec(`INSERT INTO settings_revisions (source, keys) VALUES ('api', '["watchers"]')`);
  const set = db.prepare('INSERT INTO settings (key, value, revision) VALUES (?, ?, 1)');
  const values = { watchers, cycleMinutes: { M5: 5 }, bot: { bots: [{ enabled: true }] }, provider: 'openai', consoleUrl: 'https://console.example.com' };
  for (const [key, value] of Object.entries(values)) set.run(key, JSON.stringify(value));
  // a long value uses pages of its own, and the replaced one leaves its bytes in free space
  for (const key of KEYS) set.run(key, JSON.stringify(`${SECRET}-old-${key}-`.repeat(300)));
  for (const key of KEYS) db.prepare('UPDATE settings SET value = ? WHERE key = ?').run(JSON.stringify(`${SECRET}-${key}`), key);
  db.exec(`INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a', 'A', 'BCO/USD', 'M5', 'llm', '[]')`);
  if (factors) {
    db.exec(`INSERT INTO login_factors (user, secret, session_key, recovery_hash) VALUES ('owner', '${SECRET}-factor', '${SECRET}-session', '${SECRET}-hash');
      INSERT INTO login_passkeys VALUES ('p', 'owner', 'console.example.com', '${SECRET}-passkey', '2026-01-01T00:00:00.000000Z')`);
  } else db.exec('DROP TABLE login_passkeys; DROP TABLE login_factors');
  db.close();
  assert.ok(readFileSync(file).includes(SECRET), 'the fixture holds the made-up keys');
  return { dir, file };
};

// the command of move.md
const rehearse = (file) => spawnSync('sqlite3', ['-bail', file], { input: readFileSync('platform/deploy/rehearsal.sql'), encoding: 'utf8', timeout: 20000 });
const read = (file, sql) => {
  const db = new DatabaseSync(file, { readOnly: true });
  try { return db.prepare(sql).all().map((r) => ({ ...r })); } finally { db.close(); }
};

for (const factors of [true, false]) {
  test(`rehearsal.sql keeps two settings with only the pairs of OANDA, switches the agents off and leaves no byte of a key, ${factors ? 'with' : 'without'} the table login_factors`, (t) => {
    const { dir, file } = fixture(t, { factors });
    const r = rehearse(file);
    assert.equal(r.status, 0, r.stderr);
    assert.equal(r.stderr, '');
    assert.equal(r.stdout, 'delete\ndone\n', 'the output that move.md names');
    // the sqlite3 of macOS can leave the index file ms.db-shm, which holds no rows
    assert.equal(existsSync(`${file}-wal`), false, 'ms.db alone is the complete database');
    for (const f of readdirSync(dir)) {
      const bytes = readFileSync(join(dir, f));
      for (const text of [SECRET, 'console.example.com']) assert.equal(bytes.includes(text), false, `${text} in ${f}`);
    }
    assert.deepEqual(read(file, 'SELECT key, value FROM settings ORDER BY key'),
      [{ key: 'cycleMinutes', value: '{"M5":5}' }, { key: 'watchers', value: '"XAU/USD|H1,BCO/USD|M5,EUR/USD|M15"' }]);
    assert.deepEqual(read(file, 'SELECT id, enabled FROM agents'), [{ id: 'a', enabled: 0 }]);
    // without the table, the script must not add one, because the migration of the api could then not create it
    assert.equal(read(file, `SELECT name FROM sqlite_master WHERE name = 'login_factors'`).length, factors ? 1 : 0);
    if (factors) for (const table of ['login_factors', 'login_passkeys']) assert.deepEqual(read(file, `SELECT * FROM ${table}`), [], table);
  });
}

test('rehearsal.sql keeps watchers as an empty list when no pair of OANDA is left', (t) => {
  const { file } = fixture(t, { watchers: 'ALP/SPY|M5,MAS/MSFT|M1' });
  const r = rehearse(file);
  assert.equal(r.status, 0, r.stderr);
  assert.equal(r.stdout, 'delete\ndone\n');
  assert.deepEqual(read(file, `SELECT value FROM settings WHERE key = 'watchers'`), [{ value: '""' }]);
});

test('rehearsal.sql stops before its first change while another process uses the database', (t) => {
  const { file } = fixture(t);
  const api = new DatabaseSync(file);
  try {
    api.prepare('SELECT count(*) FROM settings').all();
    const r = rehearse(file);
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /locked/);
    assert.doesNotMatch(r.stdout, /done/);
    assert.equal(api.prepare('SELECT count(*) AS n FROM settings').get().n, 5 + KEYS.length);
    assert.equal(api.prepare('SELECT enabled FROM agents').get().enabled, 1);
  } finally {
    api.close();
  }
});
