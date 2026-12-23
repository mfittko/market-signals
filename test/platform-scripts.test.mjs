import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFile, spawnSync } from 'node:child_process';
import { chmodSync, mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, existsSync, renameSync, rmSync, statSync, realpathSync, symlinkSync, utimesSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { DatabaseSync } from 'node:sqlite';
import { gunzipSync } from 'node:zlib';

const sh = (script, env) => spawnSync('bash', ['-c', script], { env: { ...process.env, ...env }, encoding: 'utf8' });

// Sources switch-launchd.sh (its dispatch only runs when executed directly) and calls edit_settings on a scratch file.
test('edit_settings replaces the file atomically, and a jq failure leaves the original and no temp file', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-settings-'));
  try {
    const file = join(dir, 'settings.json');
    writeFileSync(file, '{"a":1}');
    const bin = join(dir, 'bin');
    mkdirSync(bin);
    writeFileSync(join(bin, 'mv'), "#!/bin/sh\necho \"mv:$*\" >&2\nexec /bin/mv \"$@\"\n", { mode: 0o755 });
    const run = (body) => sh(`source platform/scripts/switch-launchd.sh; SETTINGS="$DIR/settings.json"; ${body}`, { DIR: dir, PATH: `${bin}:${process.env.PATH}` });

    let r = run(`
      edit_settings --arg u http://x '.consoleUrl = $u'`);
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stderr, new RegExp(`mv:-f ${dir}/settings\\.json\\.\\w+ ${dir}/settings\\.json`));
    assert.deepEqual(JSON.parse(readFileSync(file, 'utf8')), { a: 1, consoleUrl: 'http://x' });
    assert.deepEqual(readdirSync(dir).filter((f) => f.startsWith('settings')), ['settings.json']);

    writeFileSync(file, '{not json');
    r = run(`edit_settings '.b = 2'`);
    assert.notEqual(r.status, 0);
    assert.equal(readFileSync(file, 'utf8'), '{not json');
    assert.deepEqual(readdirSync(dir).filter((f) => f.startsWith('settings')), ['settings.json']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('backup marks a folder only after its copies verify and holds no console.pgdump, a failing run leaves no folder, and a run in a taken second leaves that folder', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-backup-'));
  try {
    const { main, run } = backupFixture(dir);
    const dest = join(dir, 'dest');
    // STUB_DATE pins the folder timestamp, so a second run in the same second can be staged
    writeFileSync(join(dir, 'bin', 'date'), '#!/bin/sh\nif [ -n "$STUB_DATE" ] && [ "$1" = +%Y%m%d-%H%M%S ]; then echo "$STUB_DATE"; else exec /bin/date "$@"; fi\n', { mode: 0o755 });
    writeFileSync(join(main, 'data', 'settings.json'), '{}');
    writeFileSync(join(main, 'data', 'notes.md'), 'notes');
    mkdirSync(join(main, 'platform', '.dev'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'ms.db'), 'console data');
    // the manual path creates the root first, as the dispatch does
    const backup = (extra = {}) => run('mkdir -p "$DEST"; backup "$DEST"', { DEST: dest, ...extra });

    let r = backup();
    assert.equal(r.status, 0, r.stderr);
    const [folder] = readdirSync(dest);
    assert.deepEqual(readdirSync(join(dest, folder)).sort(), ['.ms-backup', 'candles.db', 'ms.db', 'notes.md', 'settings.json', 'signals.db']);
    assert.equal(existsSync(join(dest, folder, 'console.pgdump')), false);

    rmSync(dest, { recursive: true });
    r = backup({ STUB_DATE: '20260101-000001', STUB_CORRUPT: join(dest, '20260101-000001', 'ms.db') });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /the SQLite copy failed its integrity check: .*\/ms\.db/);
    assert.deepEqual(readdirSync(dest), []);

    // another run already writes 20260101-000000: this run fails and leaves that folder as it is
    mkdirSync(join(dest, '20260101-000000'));
    writeFileSync(join(dest, '20260101-000000', 'ms.db'), 'other run');
    r = backup({ STUB_DATE: '20260101-000000' });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /already exists/);
    assert.deepEqual(readdirSync(join(dest, '20260101-000000')), ['ms.db']);
    assert.equal(readFileSync(join(dest, '20260101-000000', 'ms.db'), 'utf8'), 'other run');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Runs a copy of smoke.sh in a scratch tree with a stand-in curl first on PATH and a scratch SQLite file with the
// platform schema. No real service is contacted.
test('smoke.sh switches the private smoke agent off and deletes its shadow position and its events on exit, also when a step fails', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-smoke-'));
  try {
    const bin = join(dir, 'bin'), scripts = join(dir, 'scripts'), dbFile = join(dir, '.dev', 'dev', 'ms.db');
    mkdirSync(bin); mkdirSync(scripts); mkdirSync(join(dir, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(dir, '.dev', 'dev', 'env'), 'MS_INGEST_TOKEN=tok\n');
    writeFileSync(join(scripts, 'smoke.sh'), readFileSync('platform/scripts/smoke.sh'));
    // the schema of every SQLite migration; the rows skip their parent agent and run, so foreign keys are off here
    const db = new DatabaseSync(dbFile, { enableForeignKeyConstraints: false });
    const migrations = 'platform/migrations/sqlite';
    for (const f of readdirSync(migrations).filter((n) => n.endsWith('.sql')).sort()) db.exec(readFileSync(join(migrations, f), 'utf8'));
    const position = (agent, instrument, run) => {
      const { id } = db.prepare(`INSERT INTO shadow_positions (agent_id, run_id, instrument, granularity, side, notional, entry_price, entry_time, initial_stop, stop)
        VALUES (?, ?, ?, 'M5', 'short', 100, 93, '2026-12-14T10:00:00.000000Z', 94, 94) RETURNING id`).get(agent, run, instrument);
      db.prepare(`INSERT INTO position_events (position_id, kind) VALUES (?, 'opened')`).run(id);
    };
    position('smoke-mock', 'SMOKE/TEST', 1);
    position('real-agent', 'WTI/USD', 2);
    db.close();
    const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
    // the health check passes, the agent registers, and the demo proposal comes back invalid, so the run ends through fail()
    stub('curl', 'echo "$*" | tr "\\n" " " >>"$STUB_CURL"; echo >>"$STUB_CURL"; case "$*" in *"/agents"*) ;; *"/health"*) echo \'{"ok":true,"stats":{"workers":[{"online":true}]}}\';; *"-XPOST"*"/runs"*) echo \'{"runs":[{"runId":"r1"}]}\';; *"/runs/r1"*) echo \'{"run":{"status":"succeeded","validation":{"valid":false}}}\';; esac; exit 0');
    const env = { PATH: `${bin}:${process.env.PATH}`, STUB_CURL: join(dir, 'curl.log'), MS_RUN_DIR: '' };
    const r = spawnSync('bash', [join(scripts, 'smoke.sh')], { env: { ...process.env, ...env }, encoding: 'utf8' });
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /FAIL: demo proposal invalid/);
    const curls = readFileSync(env.STUB_CURL, 'utf8').trim().split('\n');
    const posts = curls.filter((l) => l.includes('/agents'));
    assert.equal(posts.length, 2, 'registered once, switched off once');
    assert.match(posts[0], /"enabled":true/);
    assert.match(posts[1], /"id":"smoke-mock"[\s\S]*"enabled":false/);
    // by default the smoke run targets the development stack: its API port and its SQLite file, never the live one
    assert.ok(curls.every((l) => !l.includes(':8080')), 'no call reaches the live API');
    assert.match(curls.find((l) => l.includes('/agents')), /127\.0\.0\.1:8081\/api\/v1\/agents/);
    const left = new DatabaseSync(dbFile);
    try {
      assert.deepEqual(left.prepare('SELECT agent_id FROM shadow_positions').all().map((p) => p.agent_id), ['real-agent']);
      assert.deepEqual(left.prepare('SELECT p.agent_id FROM position_events e LEFT JOIN shadow_positions p ON p.id = e.position_id').all().map((e) => e.agent_id), ['real-agent']);
    } finally {
      left.close();
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A stand-in sqlite3 starts with this line, so $1 is the database file and $2 the command.
const SKIP_SQLITE_OPTIONS = 'while :; do case "$1" in -cmd|-init) shift 2 ;; -*) shift ;; *) break ;; esac; done;';

// A scratch main checkout with data/, a backup root, and stand-in sqlite3, launchctl and lsof. The stand-in launchctl logs each call with the candles.db content at that moment, so the order of stop,
// copy and start is visible. The engine job counts as loaded while the STUB_LOADED file exists. The stand-in sqlite3
// reports the file named in STUB_CORRUPT as damaged, and the stand-in lsof reports a holder for STUB_HELD.
const backupFixture = (dir) => {
  const bin = join(dir, 'bin'), main = join(dir, 'main'), data = join(main, 'data');
  mkdirSync(bin); mkdirSync(data, { recursive: true });
  const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  // the leading options (-cmd and -init take a value) are skipped. STUB_BACKUP_RM: the rollback .backup also removes
  // that folder, like a prune landing during the rollback copy
  stub('sqlite3', `${SKIP_SQLITE_OPTIONS} case "$2" in .backup*) cp "$1" "$(echo "$2" | sed "s/^.backup '//; s/'$//")"; rm -rf "\${STUB_BACKUP_RM:-/nonexistent-ms-stub}" ;; pragma*) if [ "$1" = "$STUB_CORRUPT" ]; then echo corrupt; else echo ok; fi ;; esac`);
  // STUB_STUCK keeps the job loaded after bootout for that many print calls, like a slow engine shutdown; like
  // launchd, bootstrap fails while the job is loaded; sleep returns at once
  stub('sleep', 'exit 0');
  stub('launchctl', [
    'n=$(cat "$STUB_PRINTS" 2>/dev/null || echo 0)',
    'loaded() { [ -f "$STUB_LOADED" ] || [ "$n" -le "${STUB_STUCK:-0}" ]; }',
    'case "$1" in',
    '  print) n=$((n + 1)); echo "$n" >"$STUB_PRINTS"; loaded ;;',
    '  bootstrap) if loaded; then echo "bootstrap refused: already loaded" >>"$STUB_LAUNCHCTL"; exit 5; fi',
    '    echo "bootstrap $(cat "$DATA/candles.db")" >>"$STUB_LAUNCHCTL"; : >"$STUB_LOADED" ;;',
    // STUB_BOOTOUT_RM: bootout also removes that folder, like the scheduled prune running while the prompt waits
    '  *) echo "$1 $(cat "$DATA/candles.db")" >>"$STUB_LAUNCHCTL"; [ "$1" = bootout ] && rm -f "$STUB_LOADED" && rm -rf "${STUB_BOOTOUT_RM:-/nonexistent-ms-stub}" ;;',
    'esac',
  ].join('\n'));
  // STUB_LSOF_ERR: lsof fails with an error and lists no holder. STUB_LSOF_RM: lsof also removes that folder, like the
  // scheduled prune running while the restore prompt waits
  stub('lsof', 'rm -rf "${STUB_LSOF_RM:-/nonexistent-ms-stub}"; [ -z "$STUB_LSOF_ERR" ] || { echo "lsof: status error" >&2; exit 1; }; case "$*" in *"$STUB_HELD"*) [ -n "$STUB_HELD" ] && echo 4242 && exit 0 ;; esac; exit 1');
  writeFileSync(join(data, 'candles.db'), 'old candles');
  writeFileSync(join(data, 'signals.db'), 'old signals');
  const env = { PATH: `${bin}:${process.env.PATH}`, MAIN_DIR: main, DATA: data, HOME: dir, STUB_LAUNCHCTL: join(dir, 'launchctl.log'), STUB_LOADED: join(dir, 'loaded'), STUB_PRINTS: join(dir, 'prints') };
  const run = (body, extra = {}) => sh(`source platform/scripts/backup.sh; MAIN="$MAIN_DIR"; ${body}`, { ...env, ...extra });
  return { main, data, env, run };
};

// In Berlin, seven elapsed days before April 2 at noon is March 26 at 11:00 (spring forward).
const retentionFixture = (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-retention-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const { main, data, run } = backupFixture(dir);
  const root = join(dir, 'backup copies'), reads = join(dir, 'reads');
  mkdirSync(root);
  // the scheduled backup needs the live console file
  mkdirSync(join(main, 'platform', '.dev'), { recursive: true });
  writeFileSync(join(main, 'platform', '.dev', 'ms.db'), 'console data');
  writeFileSync(join(data, 'settings.json'), JSON.stringify({ backupDir: root }));
  writeFileSync(join(dir, 'bin', 'date'), `#!/bin/sh
case "$1" in
  +%s) echo read >> "$READS"; echo "$NOW"; exit "$CLOCK_STATUS" ;;
  +%Y%m%d-%H%M%S) echo 20260402-120000; exit 0 ;;
esac
case "$*" in
  *20250201*)
    case "$SYNC" in
      move) command mv -f "$ROOT/20250201-000000" "$HOME/moved" ;;
      replace) command mv -f "$ROOT/20250101-000000" "$HOME/moved" && mkdir "$ROOT/20250101-000000" && touch "$ROOT/20250101-000000/personal" ;;
    esac ;;
esac
exec /bin/date "$@"
`, { mode: 0o755 });
  const mark = (stamp, parent = root) => {
    const folder = join(parent, stamp);
    mkdirSync(folder);
    writeFileSync(join(folder, '.ms-backup'), '');
    return folder;
  };
  const invoke = (body, extra) => run(body, {
    ROOT: root, TZ: 'Europe/Berlin', NOW: Date.parse('2026-04-02T10:00:00Z') / 1000,
    READS: reads, CLOCK_STATUS: 0, SYNC: '', ...extra,
  });
  return { dir, root, mark, reads, invoke };
};

for (const mode of ['prune', 'backup', 'scheduled']) {
  test(`${mode} keeps every verified copy through seven elapsed days regardless of count or mtime`, (t) => {
    const { root, mark, reads, invoke } = retentionFixture(t);
    const recent = Array.from({ length: 15 }, (_, i) => `20260401-1200${String(i).padStart(2, '0')}`);
    for (const stamp of recent) mark(stamp);
    mark('20260326-105959');
    utimesSync(mark('20260326-110000'), 1, 1);
    mark('20260326-110001');
    if (mode === 'prune') mark('20260402-120000');
    const r = invoke(mode === 'scheduled' ? mode : `${mode} "$ROOT"`);
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(readdirSync(root).sort(), ['20260326-110000', '20260326-110001', ...recent, '20260402-120000']);
    assert.equal(readFileSync(reads, 'utf8'), 'read\n');
  });
}

test('prune preserves the last stale copy and skips future, invalid, nested, unmarked and linked entries', (t) => {
  const { dir, root, mark, invoke } = retentionFixture(t);
  mark('20260101-000000');
  assert.equal(invoke('prune "$ROOT"').status, 0);
  assert.deepEqual(readdirSync(root), ['20260101-000000']);
  const keep = ['20260201-000000', '20260402-120001', '20260230-120000', '20260210-240000',
    '20260329-023000', '20260101-000000 copy', 'notes'];
  for (const stamp of keep) mark(stamp);
  const nested = mark('20250101-000000', join(root, 'notes'));
  const target = mark('20241231-000000', dir);
  mark('20241230-000000', dir);
  symlinkSync(target, join(root, '20250101-000000'));
  mkdirSync(join(root, '20250102-000000'));
  symlinkSync(join(target, '.ms-backup'), join(root, '20250102-000000', '.ms-backup'));
  mkdirSync(join(root, '20250103-000000', '.ms-backup'), { recursive: true });
  mkdirSync(join(root, '20250104-000000'));
  writeFileSync(join(root, 'file'), '');
  const r = invoke('prune "$ROOT"');
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(readdirSync(root).sort(), ['20250101-000000', '20250102-000000', '20250103-000000', '20250104-000000', ...keep, 'file'].sort());
  for (const folder of [target, nested, join(dir, '20241230-000000')]) assert.ok(existsSync(join(folder, '.ms-backup')));
  assert.equal(realpathSync(join(root, '20250101-000000')), realpathSync(target));
  assert.equal(realpathSync(join(root, '20250102-000000', '.ms-backup')), realpathSync(join(target, '.ms-backup')));
});

for (const sync of ['move', 'replace']) {
  test(`prune stops if a sync changes either copy during date parsing (${sync})`, (t) => {
    const { dir, mark, invoke } = retentionFixture(t);
    const old = mark('20250101-000000');
    const newer = mark('20250201-000000');
    mark('20250301-000000');
    const r = invoke('prune "$ROOT"', { SYNC: sync });
    assert.equal(r.status, 0, r.stderr);
    assert.ok(existsSync(join(dir, 'moved', '.ms-backup')));
    assert.ok(existsSync(join(old, sync === 'move' ? '.ms-backup' : 'personal')));
    if (sync === 'replace') assert.ok(existsSync(join(newer, '.ms-backup')));
  });
}

test('clock failures and failed backup verification leave stale copies untouched', (t) => {
  const { root, dir, mark, invoke } = retentionFixture(t);
  const stale = Array.from({ length: 15 }, (_, i) => `20250101-1200${String(i).padStart(2, '0')}`);
  for (const stamp of stale) mark(stamp);
  for (const failure of [{ CLOCK_STATUS: 1 }, { NOW: 'invalid' }]) {
    assert.equal(invoke('prune "$ROOT"', failure).status, 0);
    assert.deepEqual(readdirSync(root).sort(), stale);
  }
  // the fixture clock names the new folder 20260402-120000
  const r = invoke('backup "$ROOT"', { STUB_CORRUPT: join(root, '20260402-120000', 'candles.db') });
  assert.equal(r.status, 1);
  assert.match(r.stderr, /failed its integrity check/);
  assert.deepEqual(readdirSync(root).sort(), stale);
});

// A marked backup folder with new copies of the three files.
const backupFolder = (dir) => {
  const bk = join(dir, 'bk');
  mkdirSync(bk);
  writeFileSync(join(bk, 'candles.db'), 'new candles');
  writeFileSync(join(bk, 'signals.db'), 'new signals');
  writeFileSync(join(bk, 'settings.json'), '{"new":true}');
  writeFileSync(join(bk, '.ms-backup'), '');
  return bk;
};

test('scheduled backup writes a marked folder into backupDir and refuses an unset, relative, in-checkout, missing or unwritable target and a missing ms.db', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-scheduled-'));
  try {
    const { main, data, run } = backupFixture(dir);
    const settings = (backupDir) => writeFileSync(join(data, 'settings.json'), JSON.stringify(backupDir ? { backupDir } : { a: 1 }));
    // accepted: a root on another disk (like /Volumes/Backup/ms), one whose name has a space (like /Volumes/Backup SSD/ms)
    // and a root beside the checkout (like /Users/me/Backups/ms)
    const target = join(dir, 'target'), spaced = join(dir, 'Backup SSD', 'ms'), beside = join(dir, 'Backups', 'ms');
    mkdirSync(target); mkdirSync(spaced, { recursive: true }); mkdirSync(beside, { recursive: true });
    // without the live console file the scheduled backup fails and writes nothing
    settings(target);
    let r = run('scheduled');
    assert.equal(r.status, 1);
    assert.match(r.stderr, /scheduled backup: the console file .*\/platform\/\.dev\/ms\.db is missing/);
    assert.deepEqual(readdirSync(target), []);
    mkdirSync(join(main, 'platform', '.dev'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'ms.db'), 'console data');
    for (const root of [target, spaced, beside]) {
      settings(root);
      r = run('scheduled');
      assert.equal(r.status, 0, `${root}: ${r.stderr}`);
      const [folder] = readdirSync(root);
      assert.deepEqual(readdirSync(join(root, folder)).sort(), ['.ms-backup', 'candles.db', 'ms.db', 'settings.json', 'signals.db']);
    }

    // refused: the checkout itself (like /Users/me/github/market-signals), a folder in it (like .../tmp/backups),
    // and that folder typed in another case (like /users/me/...), which a case-insensitive disk resolves to the same folder
    const inside = join(main, 'tmp', 'backups'), readonly = join(dir, 'readonly');
    mkdirSync(inside, { recursive: true }); mkdirSync(readonly, { mode: 0o500 });
    const caseVariant = join(dir, 'MAIN', 'tmp', 'backups');
    // a single quote would end the sqlite3 .backup argument early, so it is refused before any folder is touched
    const quoted = ["/Volumes/Mike's SSD/ms", "/tmp/a'b"];
    const refused = [[null, /backupDir is not set/], ['relative/ms', /must be an absolute path/], ...quoted.map((q) => [q, /must not contain a single quote/]), [main, /inside the checkout/], [inside, /inside the checkout/], [join(dir, 'missing'), /does not exist/], [readonly, /not writable/]];
    if (existsSync(caseVariant)) refused.push([caseVariant, /inside the checkout/]); // skipped on a case-sensitive disk
    for (const [value, reason] of refused) {
      settings(value);
      r = run('scheduled');
      assert.equal(r.status, 1, `${value}: ${r.stdout}`);
      assert.match(r.stderr, reason);
    }
    // a settings file that is not valid JSON, or no settings file, names that cause instead of an unset key
    writeFileSync(join(data, 'settings.json'), '{"backupDir": "/x",}');
    r = run('scheduled');
    assert.equal(r.status, 1);
    assert.match(r.stderr, /could not be read as JSON/);
    rmSync(join(data, 'settings.json'));
    r = run('scheduled');
    assert.equal(r.status, 1);
    assert.match(r.stderr, /settings\.json is missing/);
    // a root that vanishes after the checks (an unmounted disk) is not created by backup() itself
    r = run(`backup "${join(dir, 'gone')}"`);
    assert.equal(r.status, 1);
    assert.match(r.stderr, /root is missing/);
    assert.equal(existsSync(join(dir, 'gone')), false);

    for (const q of quoted) assert.equal(existsSync(q), false, q);
    assert.deepEqual(readdirSync(inside), []);
    assert.deepEqual(readdirSync(main).sort(), ['data', 'platform', 'tmp']);
    assert.equal(existsSync(join(dir, 'missing')), false);
    assert.deepEqual(readdirSync(readonly), []);
    assert.equal(readdirSync(target).length, 1);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('backup waits for a locked SQLite database, and a lock past the timeout fails it, names the file and leaves no folder', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-backup-lock-'));
  let writer;
  try {
    const { data, env } = backupFixture(dir);
    rmSync(join(dir, 'bin', 'sqlite3')); // the real sqlite3 makes the copy
    for (const f of ['candles.db', 'signals.db']) {
      rmSync(join(data, f));
      const db = new DatabaseSync(join(data, f));
      db.exec('CREATE TABLE t (x)');
      db.close();
    }
    const dest = join(dir, 'dest');
    mkdirSync(dest);
    // asynchronous, so this process can release its lock while the backup waits
    const backup = (setup = '') => new Promise((resolve) => {
      execFile('bash', ['-c', `source platform/scripts/backup.sh; MAIN="$MAIN_DIR"; ${setup} backup "${dest}"`], { env: { ...process.env, ...env }, timeout: 20000 },
        (error, stdout, stderr) => resolve({ status: error ? error.code : 0, stderr }));
    });
    // the second database is locked, so a failed run also has the finished copy of the first to remove
    writer = new DatabaseSync(join(data, 'signals.db'));

    writer.exec('BEGIN EXCLUSIVE');
    const waiting = backup();
    // sqlite3 creates the destination file before it first asks for the source lock, so the 1 s wait starts at the copy
    const copying = () => readdirSync(dest).some((f) => existsSync(join(dest, f, 'signals.db')));
    const deadline = Date.now() + 10000;
    let early = null;
    while (!early && !copying()) {
      assert.ok(Date.now() < deadline, 'the backup did not start the copy of the locked database');
      early = await Promise.race([waiting, delay(20, null)]);
    }
    early ??= await Promise.race([waiting, delay(1000, null)]);
    assert.equal(early, null, `the backup ended while the lock was held: ${early?.stderr}`);
    writer.exec('COMMIT');
    let r = await waiting;
    assert.equal(r.status, 0, r.stderr);
    const [folder] = readdirSync(dest);
    assert.deepEqual(readdirSync(join(dest, folder)).sort(), ['.ms-backup', 'candles.db', 'signals.db']);
    rmSync(join(dest, folder), { recursive: true });

    writer.exec('BEGIN EXCLUSIVE');
    r = await backup('BUSY_TIMEOUT_MS=200;');
    assert.equal(r.status, 1, r.stderr);
    assert.match(r.stderr, /database is locked/);
    assert.ok(r.stderr.includes(`the SQLite copy failed: ${join(data, 'signals.db')}`), r.stderr);
    assert.deepEqual(readdirSync(dest), []);
  } finally {
    writer?.close();
    rmSync(dir, { recursive: true, force: true });
  }
});

test('backup copies platform/.dev/ms.db and checks its integrity when the file exists, and leaves the folder as before without it', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-backup-msdb-'));
  try {
    const { main, run } = backupFixture(dir);
    // this stand-in sqlite3 logs each call and reports ms.db copies with STUB_MSDB_CHECK (ok by default)
    writeFileSync(join(dir, 'bin', 'sqlite3'), `#!/bin/sh\necho "$*" >>"$STUB_SQLITE_LOG"\n${SKIP_SQLITE_OPTIONS} case "$2" in .backup*) cp "$1" "$(echo "$2" | sed "s/^.backup '//; s/'$//")" ;; pragma*) case "$1" in */ms.db) echo "\${STUB_MSDB_CHECK:-ok}" ;; *) echo ok ;; esac ;; esac\n`, { mode: 0o755 });
    const log = join(dir, 'sqlite.log');
    const root = join(dir, 'root');
    mkdirSync(root);
    const folderOf = (stdout) => stdout.match(/backup written to (\S+)/)[1];

    // without the file: the folder holds the engine files only
    let r = run(`backup "${root}"`, { STUB_SQLITE_LOG: log });
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(readdirSync(folderOf(r.stdout)).sort(), ['.ms-backup', 'candles.db', 'signals.db']);
    assert.doesNotMatch(readFileSync(log, 'utf8'), /ms\.db/);
    rmSync(root, { recursive: true }); mkdirSync(root);

    mkdirSync(join(main, 'platform', '.dev'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'ms.db'), 'console data');
    r = run(`backup "${root}"`, { STUB_SQLITE_LOG: log });
    assert.equal(r.status, 0, r.stderr);
    const folder = folderOf(r.stdout);
    assert.deepEqual(readdirSync(folder).sort(), ['.ms-backup', 'candles.db', 'ms.db', 'signals.db']);
    assert.equal(readFileSync(join(folder, 'ms.db'), 'utf8'), 'console data');
    assert.ok(readFileSync(log, 'utf8').includes(`${join(folder, 'ms.db')} pragma integrity_check`));
    rmSync(root, { recursive: true }); mkdirSync(root);

    // a copy that fails its integrity check fails the run, names the file and leaves no folder
    r = run(`backup "${root}"`, { STUB_SQLITE_LOG: log, STUB_MSDB_CHECK: 'corrupt' });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /the SQLite copy failed its integrity check: .*\/ms\.db/);
    assert.deepEqual(readdirSync(root), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore-sqlite needs the marker, stops the engine for the copy, starts it again, and keeps a pre-restore copy', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-restore-sqlite-'));
  try {
    const { data, env, run } = backupFixture(dir);
    writeFileSync(join(data, 'settings.json'), '{"old":true}');
    writeFileSync(join(data, 'candles.db-wal'), 'wal');
    writeFileSync(env.STUB_LOADED, '');
    const bk = backupFolder(dir);
    rmSync(join(bk, '.ms-backup'));

    let r = run(`echo restore | restore_sqlite "${bk}"`);
    assert.notEqual(r.status, 0);
    assert.equal(existsSync(env.STUB_LAUNCHCTL), false);
    assert.equal(readFileSync(join(data, 'candles.db'), 'utf8'), 'old candles');

    writeFileSync(join(bk, '.ms-backup'), '');
    r = run(`echo restore | restore_sqlite "${bk}"`);
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(readFileSync(env.STUB_LAUNCHCTL, 'utf8').trim().split('\n'), ['bootout old candles', 'bootstrap new candles']);
    for (const f of ['candles.db', 'signals.db', 'settings.json']) assert.equal(readFileSync(join(data, f), 'utf8'), readFileSync(join(bk, f), 'utf8'));
    assert.equal(existsSync(join(data, 'candles.db-wal')), false);
    const [pre] = readdirSync(data).filter((f) => f.startsWith('.pre-restore-'));
    assert.equal(readFileSync(join(data, pre, 'candles.db'), 'utf8'), 'old candles');
    assert.equal(readFileSync(join(data, pre, 'settings.json'), 'utf8'), '{"old":true}');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore-sqlite refuses a damaged backup file and a held database with nothing changed, and starts the engine again after a failed copy', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-restore-fail-'));
  try {
    const live = (data) => ['candles.db', 'signals.db'].map((f) => readFileSync(join(data, f), 'utf8'));
    const preFolders = (data) => readdirSync(data).filter((f) => f.startsWith('.pre-restore-'));

    // the backup's signals.db is damaged: refused before the engine stops or a live file changes
    let case_ = join(dir, 'corrupt-backup'); mkdirSync(case_);
    let { data, env, run } = backupFixture(case_);
    writeFileSync(env.STUB_LOADED, '');
    let bk = backupFolder(case_);
    let r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_CORRUPT: join(bk, 'signals.db') });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /backup file failed its integrity check/);
    assert.equal(existsSync(env.STUB_LAUNCHCTL), false);
    assert.deepEqual(live(data), ['old candles', 'old signals']);
    assert.deepEqual(preFolders(data), []);

    // the restored candles.db fails the post-copy check: exit 1, the engine job starts again, the old files are kept
    case_ = join(dir, 'corrupt-copy'); mkdirSync(case_);
    ({ data, env, run } = backupFixture(case_));
    writeFileSync(env.STUB_LOADED, '');
    bk = backupFolder(case_);
    r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_CORRUPT: join(data, 'candles.db') });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /restored file failed its integrity check/);
    assert.deepEqual(readFileSync(env.STUB_LAUNCHCTL, 'utf8').trim().split('\n'), ['bootout old candles', 'bootstrap new candles']);
    const [pre] = preFolders(data);
    assert.equal(readFileSync(join(data, pre, 'candles.db'), 'utf8'), 'old candles');
    assert.equal(readFileSync(join(data, pre, 'signals.db'), 'utf8'), 'old signals');

    // an engine runs outside launchd and holds candles.db: refused, no job is stopped or started, the live files stay
    case_ = join(dir, 'held'); mkdirSync(case_);
    ({ data, env, run } = backupFixture(case_));
    bk = backupFolder(case_);
    r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_HELD: join(data, 'candles.db') });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /still holds .*candles\.db/);
    assert.equal(existsSync(env.STUB_LAUNCHCTL), false);
    assert.deepEqual(live(data), ['old candles', 'old signals']);
    assert.deepEqual(preFolders(data), []); // the rollback copy is taken only after the stop and the holder check

    // the engine job unloads only after the 10 s wait (21 print calls) gives up: exit 1, nothing changes, and the
    // restart waits for the unload, so the bootstrap succeeds and the job is loaded again
    case_ = join(dir, 'stuck'); mkdirSync(case_);
    ({ data, env, run } = backupFixture(case_));
    writeFileSync(env.STUB_LOADED, '');
    bk = backupFolder(case_);
    r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_STUCK: '25' });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /was asked to stop but did not stop/);
    assert.doesNotMatch(r.stderr, /could not start/);
    assert.equal(existsSync(env.STUB_LOADED), true);
    assert.deepEqual(readFileSync(env.STUB_LAUNCHCTL, 'utf8').trim().split('\n'), ['bootout old candles', 'bootstrap old candles']);
    assert.deepEqual(live(data), ['old candles', 'old signals']);
    assert.deepEqual(preFolders(data), []);

    // the backup folder vanishes after the confirmation (the prune ran while the prompt waited): exit 1, nothing is
    // restored, and the engine job starts again after the bootout
    case_ = join(dir, 'vanished'); mkdirSync(case_);
    ({ data, env, run } = backupFixture(case_));
    writeFileSync(env.STUB_LOADED, '');
    bk = backupFolder(case_);
    r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_BOOTOUT_RM: bk });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /backup folder changed after the check .*nothing was restored/);
    assert.doesNotMatch(r.stdout, /restored\./);
    assert.deepEqual(readFileSync(env.STUB_LAUNCHCTL, 'utf8').trim().split('\n'), ['bootout old candles', 'bootstrap old candles']);
    assert.deepEqual(live(data), ['old candles', 'old signals']);
    assert.deepEqual(preFolders(data), []);

    // the backup folder vanishes during the rollback copy, after the re-check: exit 1, no "restored.", the engine
    // job starts again, and the old files are kept in the pre-restore folder
    case_ = join(dir, 'vanished-late'); mkdirSync(case_);
    ({ data, env, run } = backupFixture(case_));
    writeFileSync(env.STUB_LOADED, '');
    bk = backupFolder(case_);
    r = run(`echo restore | restore_sqlite "${bk}"`, { STUB_BACKUP_RM: bk });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /backup folder changed during the restore .*restore incomplete/);
    assert.doesNotMatch(r.stdout, /restored\./);
    assert.deepEqual(readFileSync(env.STUB_LAUNCHCTL, 'utf8').trim().split('\n'), ['bootout old candles', 'bootstrap old candles']);
    assert.deepEqual(live(data), ['old candles', 'old signals']);
    const [late] = preFolders(data);
    assert.equal(readFileSync(join(data, late, 'candles.db'), 'utf8'), 'old candles');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore-sqlite rollback copy waits for a locked SQLite database, and a lock past the timeout fails it with nothing restored', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-restore-lock-'));
  const writers = [];
  try {
    const files = (folder) => ['candles.db', 'signals.db'].map((f) => readFileSync(join(folder, f)));
    // the real sqlite3 makes the rollback copy and checks integrity, so every file is a real database with its own row
    const fixture = (name) => {
      const case_ = join(dir, name); mkdirSync(case_);
      const { data, env } = backupFixture(case_);
      rmSync(join(case_, 'bin', 'sqlite3'));
      const bk = backupFolder(case_);
      for (const [folder, tag] of [[data, 'old'], [bk, 'new']]) for (const f of ['candles.db', 'signals.db']) {
        rmSync(join(folder, f));
        const db = new DatabaseSync(join(folder, f));
        db.exec(`CREATE TABLE t (x); INSERT INTO t VALUES ('${tag} ${f}')`);
        db.close();
      }
      // read before the lock: closing any descriptor on a file drops this process's POSIX locks on it
      const before = files(data);
      const writer = new DatabaseSync(join(data, 'signals.db'));
      writers.push(writer);
      writer.exec('BEGIN EXCLUSIVE');
      // asynchronous, so this process can release its lock while the restore waits
      const restore = (setup = '') => new Promise((resolve) => {
        execFile('bash', ['-c', `source platform/scripts/backup.sh; MAIN="$MAIN_DIR"; ${setup} echo restore | restore_sqlite "${bk}"`], { env: { ...process.env, ...env }, timeout: 20000 },
          (error, stdout, stderr) => resolve({ status: error ? error.code : 0, stdout, stderr }));
      });
      return { data, bk, before, writer, restore };
    };

    let { data, bk, before, writer, restore } = fixture('released');
    const waiting = restore();
    // sqlite3 creates the destination file before it first asks for the source lock, so the 1 s wait starts at the copy
    const copying = () => readdirSync(data).some((f) => f.startsWith('.pre-restore-') && existsSync(join(data, f, 'signals.db')));
    const deadline = Date.now() + 10000;
    let early = null;
    while (!early && !copying()) {
      assert.ok(Date.now() < deadline, 'the restore did not start the rollback copy of the locked database');
      early = await Promise.race([waiting, delay(20, null)]);
    }
    early ??= await Promise.race([waiting, delay(1000, null)]);
    assert.equal(early, null, `the restore ended while the lock was held: ${early?.stderr}`);
    writer.exec('COMMIT');
    let r = await waiting;
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(files(data), files(bk));

    // a fresh fixture, so the held lock is on a file no restore has overwritten
    ({ data, before, restore } = fixture('timeout'));
    r = await restore('BUSY_TIMEOUT_MS=200;');
    assert.equal(r.status, 1, r.stderr);
    assert.match(r.stderr, /database is locked/);
    assert.ok(r.stderr.includes(`the rollback copy failed: ${join(data, 'signals.db')}; nothing was restored`), r.stderr);
    assert.doesNotMatch(r.stdout, /restored\./);
    assert.deepEqual(files(data), before);
    assert.equal(existsSync(join(data, 'settings.json')), false);
  } finally {
    for (const w of writers) w.close();
    rmSync(dir, { recursive: true, force: true });
  }
});

// backupFixture with the real sqlite3. Every database holds one table t with one row, its tag; the live console file
// platform/.dev/ms.db holds 'old', and each also holds an empty agents table. The stand-in cp fails a copy onto the
// live file when STUB_CP_FAIL is set, after it wrote half a file, like a full disk, and fails the rollback copy into a
// pre-restore folder when STUB_CP_PRE_FAIL is set.
const restoreFixture = (dir) => {
  const { main, run } = backupFixture(dir);
  rmSync(join(dir, 'bin', 'sqlite3'));
  writeFileSync(join(dir, 'bin', 'cp'), '#!/bin/sh\nfor a; do last="$a"; done\ncase "$last" in */platform/.dev/ms.db) if [ -n "$STUB_CP_FAIL" ]; then echo half >"$last"; exit 1; fi ;; */.pre-restore-*) [ -z "$STUB_CP_PRE_FAIL" ] || exit 1 ;; esac\nexec /bin/cp "$@"\n', { mode: 0o755 });
  const dev = join(main, 'platform', '.dev'), live = join(dev, 'ms.db');
  mkdirSync(dev, { recursive: true });
  const db = (file, tag) => {
    const d = new DatabaseSync(file);
    d.exec(`CREATE TABLE agents (id); CREATE TABLE t (x); INSERT INTO t VALUES ('${tag}')`);
    d.close();
  };
  const rows = (file) => {
    const d = new DatabaseSync(file, { readOnly: true });
    try { return d.prepare('SELECT x FROM t').all().map((r) => r.x); } finally { d.close(); }
  };
  // a backup folder; tag null leaves out ms.db, marked false leaves out the marker
  const folder = (name, tag, { marked = true } = {}) => {
    const bk = join(dir, name);
    mkdirSync(bk);
    if (tag) db(join(bk, 'ms.db'), tag);
    if (marked) writeFileSync(join(bk, '.ms-backup'), '');
    return bk;
  };
  db(live, 'old');
  const pre = () => readdirSync(dev).filter((f) => f.startsWith('.pre-restore-')).sort();
  const restore = (bk, extra) => run(`echo restore | restore "${bk}"`, extra);
  const keptIn = (stdout) => stdout.match(/the current file is kept in (\S+)/)[1];
  return { dev, live, db, rows, folder, pre, run, restore, keptIn };
};

test('restore replaces platform/.dev/ms.db from a marked backup folder, keeps the previous file and its WAL in a new pre-restore folder, and removes the old -wal and -shm', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-restore-msdb-')));
  try {
    const { dev, live, rows, folder, pre, run, restore, keptIn } = restoreFixture(dir);
    // a crashed api left a WAL that holds a committed row: the copy of the file, its WAL and its index, taken while
    // the writer still has them open
    const crashed = join(dir, 'crashed.db'), writer = new DatabaseSync(crashed);
    writer.exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (x); INSERT INTO t VALUES ('old'); INSERT INTO t VALUES ('in wal')`);
    for (const ext of ['', '-wal', '-shm']) writeFileSync(`${live}${ext}`, readFileSync(`${crashed}${ext}`));
    writer.close();
    const bk = folder('bk', 'restored');

    // a missing confirmation changes nothing
    let r = run(`echo no | restore "${bk}"`);
    assert.equal(r.status, 1);
    assert.match(r.stderr, /cancelled/);
    assert.deepEqual(pre(), []);

    r = restore(bk);
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stdout, /restored\.\n$/);
    assert.match(r.stdout, /This replaces .*platform\/\.dev\/ms\.db with the copy in/);
    assert.deepEqual(rows(live), ['restored']);
    for (const ext of ['-wal', '-shm']) assert.equal(existsSync(`${live}${ext}`), false, ext);
    const [kept] = pre();
    assert.match(kept, /^\.pre-restore-\d{8}-\d{6}\.\w{6}$/);
    assert.equal(keptIn(r.stdout), join(dev, kept));
    assert.deepEqual(rows(join(dev, kept, 'ms.db')), ['old', 'in wal']);
    assert.equal(spawnSync('sqlite3', ['-init', '/dev/null', '-batch', live, 'pragma integrity_check'], { encoding: 'utf8' }).stdout.trim(), 'ok');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore refuses an unmarked folder, a folder without ms.db, a damaged or empty backup file, a symlinked ms.db, a loaded api job, a held ms.db, an lsof error and a failed rollback copy with nothing changed', () => {
  const uid = spawnSync('id', ['-u'], { encoding: 'utf8' }).stdout.trim();
  const stop = `stop the api job with launchctl bootout gui/${uid}/com\\.market-signals\\.platform-api, run the restore again, then run MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd\\.sh up; nothing was restored`;
  const cases = [
    ['unmarked', (folder) => folder('bk', 'new', { marked: false }), {}, /usage: .* restore <backup-dir containing \.ms-backup and ms\.db>/],
    ['no ms.db', (folder) => folder('bk', null), {}, /usage: .* restore <backup-dir containing \.ms-backup and ms\.db>/],
    ['damaged', (folder) => { const bk = folder('bk', null); writeFileSync(join(bk, 'ms.db'), 'not a database'); return bk; }, {},
      /the backup file failed its integrity check: .*\/bk\/ms\.db; nothing was restored/],
    ['empty', (folder) => { const bk = folder('bk', null); writeFileSync(join(bk, 'ms.db'), ''); return bk; }, {},
      /the backup file is empty or holds no agents table: .*\/bk\/ms\.db; nothing was restored/],
    ['symlinked ms.db', (folder, live) => { renameSync(live, `${live}.real`); symlinkSync(`${live}.real`, live); return folder('bk', 'new'); }, {},
      /\/platform\/\.dev\/ms\.db is a symlink; replace it with the file it points to and run the restore again; nothing was restored/],
    // the stand-in launchctl counts the job as loaded while the STUB_LOADED file exists
    ['loaded job', (folder) => folder('bk', 'new'), (live) => ({ STUB_LOADED: live }),
      new RegExp(`the api job com\\.market-signals\\.platform-api is loaded; ${stop}`)],
    ['held', (folder) => folder('bk', 'new'), (live) => ({ STUB_HELD: live }),
      new RegExp(`a process still holds .*/platform/\\.dev/ms\\.db, or lsof could not check it \\(4242\\); ${stop}`)],
    ['lsof error', (folder) => folder('bk', 'new'), { STUB_LSOF_ERR: '1' },
      new RegExp(`a process still holds .*/platform/\\.dev/ms\\.db, or lsof could not check it \\(lsof: status error\\); ${stop}`)],
    ['rollback copy fails', (folder) => folder('bk', 'new'), { STUB_CP_PRE_FAIL: '1' },
      /the rollback copy failed: .*\/platform\/\.dev\/ms\.db; nothing changed/],
    // the lsof check runs after the prompt, so its stand-in removing the folder is a prune during the prompt
    ['backup folder pruned during the prompt', (folder) => folder('bk', 'new'), (live, bk) => ({ STUB_LSOF_RM: bk }),
      /the backup folder changed after the check \(.*\/bk\/ms\.db is gone\); nothing was restored/],
  ];
  for (const [name, make, extra, message] of cases) {
    const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-restore-refuse-')));
    try {
      const { live, rows, folder, pre, restore } = restoreFixture(dir);
      const bk = make(folder, live);
      const r = restore(bk, typeof extra === 'function' ? extra(live, bk) : extra);
      assert.equal(r.status, 1, name);
      assert.match(r.stderr, message, name);
      assert.doesNotMatch(r.stdout, /restored\./, name);
      assert.deepEqual(rows(live), ['old'], name);
      assert.deepEqual(pre(), [], name);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('restore with no live ms.db completes and does not claim it kept a previous file', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-restore-nolive-')));
  try {
    const { live, rows, folder, restore } = restoreFixture(dir);
    rmSync(live);
    const r = restore(folder('bk', 'new'));
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stdout, /restored\.\n$/);
    assert.deepEqual(rows(live), ['new']);
    assert.doesNotMatch(r.stdout, /the current file is kept in/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore that fails at the copy names the pre-restore folder that keeps the previous ms.db, and a second restore from the same folder completes', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-restore-crash-')));
  try {
    const { dev, live, rows, folder, pre, restore, keptIn } = restoreFixture(dir);
    const bk = folder('bk', 'new');
    let r = restore(bk, { STUB_CP_FAIL: '1' });
    assert.equal(r.status, 1);
    const [first] = pre();
    assert.ok(r.stderr.includes(`the copy failed: ${join(bk, 'ms.db')}; restore incomplete (old file in ${join(dev, first)})`), r.stderr);
    assert.doesNotMatch(r.stdout, /restored\./);
    assert.deepEqual(rows(join(dev, first, 'ms.db')), ['old']);

    // the live file is now half written; the second restore keeps that damaged file too and replaces it
    r = restore(bk);
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(rows(live), ['new']);
    assert.equal(pre().length, 2);
    assert.notEqual(keptIn(r.stdout), join(dev, first));
    assert.deepEqual(rows(join(dev, first, 'ms.db')), ['old']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('restore from folder A and then from folder B gives the rows of B and keeps both previous files in their own pre-restore folders', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-restore-twice-')));
  try {
    const { live, rows, folder, pre, restore, keptIn } = restoreFixture(dir);
    const a = folder('a', 'rows of A'), b = folder('b', 'rows of B');
    let r = restore(a);
    assert.equal(r.status, 0, r.stderr);
    const first = keptIn(r.stdout);
    r = restore(b);
    assert.equal(r.status, 0, r.stderr);
    const second = keptIn(r.stdout);
    assert.deepEqual(rows(live), ['rows of B']);
    assert.equal(pre().length, 2);
    assert.notEqual(first, second);
    assert.deepEqual(rows(join(first, 'ms.db')), ['old']);
    assert.deepEqual(rows(join(second, 'ms.db')), ['rows of A']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// sqlite3 finds the home directory through the password database before $HOME, so the rc file also goes into
// $XDG_CONFIG_HOME/sqlite3/sqliterc, which sqlite3 3.44 and later read first. With the headers on, a plain integrity
// check prints "integrity_check" above "ok".
test('backup, restore-sqlite and restore pass their integrity checks when the owner\'s sqlite3 rc file turns headers on', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-sqliterc-')));
  try {
    const { db, live, rows, run, restore } = restoreFixture(dir);
    const data = join(dir, 'main', 'data'), xdg = join(dir, 'xdg'), dest = join(dir, 'dest');
    for (const f of ['candles.db', 'signals.db']) {
      rmSync(join(data, f));
      db(join(data, f), f);
    }
    const rc = '.headers on\n.mode column\n';
    writeFileSync(join(dir, '.sqliterc'), rc);
    mkdirSync(join(xdg, 'sqlite3'), { recursive: true });
    writeFileSync(join(xdg, 'sqlite3', 'sqliterc'), rc);
    const rcEnv = { HOME: dir, XDG_CONFIG_HOME: xdg };
    // the rc file must reach a plain sqlite3 call, or the assertions below prove nothing
    const plain = spawnSync('sqlite3', [live, 'pragma integrity_check'], { env: { ...process.env, ...rcEnv }, encoding: 'utf8' });
    assert.notEqual(plain.stdout.trim(), 'ok');
    mkdirSync(dest);
    let r = run(`backup "${dest}"`, rcEnv);
    assert.equal(r.status, 0, r.stderr);
    const [folder] = readdirSync(dest);
    const bk = join(dest, folder);
    assert.deepEqual(readdirSync(bk).sort(), ['.ms-backup', 'candles.db', 'ms.db', 'signals.db']);
    r = run(`echo restore | restore_sqlite "${bk}"`, rcEnv);
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(rows(join(data, 'candles.db')), ['candles.db']);
    r = restore(bk, rcEnv);
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(rows(live), ['old']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('switch-launchd writes a daily backup plist without KeepAlive and passes backupDir to the api job', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-plist-'));
  try {
    // a legal absolute path with XML specials must still give a valid plist
    const r = sh('source platform/scripts/switch-launchd.sh; LA="$DIR"; BACKUP_DIR="/Volumes/Backup & Sync/<ms>"; write_backup_plist; write_rotate_plist; write_plist api', { DIR: dir });
    assert.equal(r.status, 0, r.stderr);
    const plist = readFileSync(join(dir, 'com.market-signals.platform-backup.plist'), 'utf8');
    assert.match(plist, /backup\.sh<\/string>\s*<string>scheduled</);
    assert.match(plist, /<key>Hour<\/key>\s*<integer>3<\/integer>\s*<key>Minute<\/key>\s*<integer>30</);
    assert.doesNotMatch(plist, /KeepAlive/);
    assert.match(plist, /\.dev\/backup\.launchd\.log/);
    assert.match(readFileSync(join(dir, 'com.market-signals.platform-rotate-logs.plist'), 'utf8'), /rotate-logs\.sh<\/string>\s*<\/array>[\s\S]*<key>Hour<\/key>\s*<integer>4</);
    assert.match(readFileSync(join(dir, 'com.market-signals.platform-api.plist'), 'utf8'), /<key>MS_BACKUP_DIR<\/key>\s*<string>\/Volumes\/Backup &amp; Sync\/&lt;ms&gt;<\/string>/);
    if (spawnSync('which', ['plutil']).status === 0) {
      for (const f of readdirSync(dir)) assert.equal(spawnSync('plutil', ['-lint', join(dir, f)]).status, 0, f);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Sources switch-launchd.sh with LA in a scratch dir and a stand-in launchctl that treats a job as loaded while
// its loaded-<label> file exists.
test('rollback removal unloads the backup job and deletes its plist and the watchdog plist', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-remove-'));
  try {
    const bin = join(dir, 'bin'), la = join(dir, 'la');
    mkdirSync(bin); mkdirSync(la);
    writeFileSync(join(bin, 'launchctl'), '#!/bin/sh\ncase "$1" in print) [ -f "$DIR/loaded-${2##*/}" ] ;; bootout) echo "bootout $2" >>"$DIR/launchctl.log"; rm -f "$DIR/loaded-${2##*/}" ;; esac\n', { mode: 0o755 });
    const label = 'com.market-signals.platform-backup';
    writeFileSync(join(dir, `loaded-${label}`), '');
    const r = sh(`source platform/scripts/switch-launchd.sh; LA="$DIR/la"; write_backup_plist; write_watchdog_plist; remove_console`, { DIR: dir, PATH: `${bin}:${process.env.PATH}` });
    assert.equal(r.status, 0, r.stderr);
    const uid = spawnSync('id', ['-u'], { encoding: 'utf8' }).stdout.trim();
    assert.deepEqual(readFileSync(join(dir, 'launchctl.log'), 'utf8').trim().split('\n'), [`bootout gui/${uid}/${label}`]);
    assert.equal(existsSync(join(la, 'com.market-signals.platform-watchdog.plist')), false);
    assert.deepEqual(readdirSync(la), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch live store <dir>/platform/.dev/ms.db (the script reads it under MAIN) built with the real sqlite3, holding
// the stored jobOwner.alerts value (null: no row, undefined: no file, a string starting with "!": that text as a
// non-database file).
const storeAlertOwner = (dir, value) => {
  const dev = join(dir, 'platform', '.dev');
  mkdirSync(dev, { recursive: true });
  const db = join(dev, 'ms.db');
  rmSync(db, { force: true });
  if (value === undefined) return;
  if (typeof value === 'string' && value.startsWith('!')) { writeFileSync(db, value.slice(1)); return; }
  const insert = value === null ? '' : `INSERT INTO settings VALUES ('jobOwner.alerts', '${value}');`;
  const r = spawnSync('sqlite3', ['-init', '/dev/null', db, `CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL); ${insert}`], { encoding: 'utf8' });
  assert.equal(r.status, 0, r.stderr);
};

test('alert_owner reads the live store under MAIN: go only for a stored JSON "go", node for "node", no row and no file, and fails on a store it cannot read', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-owner-'));
  try {
    // an owner rc file prints a line that the helper's flags do not override; it must not reach the answer
    const rc = join(dir, 'xdg', 'sqlite3');
    mkdirSync(rc, { recursive: true });
    writeFileSync(join(rc, 'sqliterc'), '.print rc\n');
    writeFileSync(join(dir, '.sqliterc'), '.print rc\n');
    const env = { DIR: dir, HOME: dir, XDG_CONFIG_HOME: join(dir, 'xdg') };
    const db = join(dir, 'platform', '.dev', 'ms.db');
    // PLAT points at a worktree without a store, so only the read under MAIN can see the stored value
    const owner = () => sh('source platform/scripts/switch-launchd.sh; PLAT="$DIR/worktree/platform"; MAIN="$DIR"; alert_owner', env);
    for (const [value, want] of [['"go"', 'go'], [' "go" ', 'go'], ['"node"', 'node'], [null, 'node'], [undefined, 'node'], ['"Go"', 'node']]) {
      storeAlertOwner(dir, value);
      if (value === '"go"') {
        const plain = sh('sqlite3 "$DB" "SELECT 1"', { ...env, DB: db });
        assert.match(plain.stdout, /^rc$/m, 'a plain sqlite3 call shows the rc output');
      }
      const r = owner();
      assert.equal(r.status, 0, `${value}: ${r.stderr}`);
      assert.equal(r.stdout, `${want}\n`, String(value));
    }
    const refuses = (label) => {
      const r = owner();
      assert.notEqual(r.status, 0, label);
      assert.equal(r.stdout, '', label);
      assert.ok(r.stderr.includes(`could not read jobOwner.alerts from ${db}; repair the store or the sqlite3 install`), r.stderr);
      return r.stderr;
    };
    storeAlertOwner(dir, '!not a database, just text that is long enough to fill the sqlite header bytes');
    assert.match(refuses('non-database file'), /not a database/);
    storeAlertOwner(dir, 'go');
    assert.match(refuses('non-JSON value'), /malformed JSON/);
    storeAlertOwner(dir, undefined);
    symlinkSync(join(dir, 'gone.db'), db);
    assert.match(refuses('dangling link'), /unable to open/);
    assert.equal(existsSync(join(dir, 'gone.db')), false, 'the read creates no file behind the link');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Stand-in launchctl and curl that log each call; a job counts as loaded while its loaded-<label> file exists.
const engineStubs = (dir) => {
  const bin = join(dir, 'bin');
  mkdirSync(bin, { recursive: true });
  writeFileSync(join(bin, 'launchctl'), '#!/bin/sh\necho "$*" >>"$DIR/launchctl.log"\ncase "$1" in print) [ -f "$DIR/loaded-${2##*/}" ] ;; bootout) rm -f "$DIR/loaded-${2##*/}" ;; esac\n', { mode: 0o755 });
  writeFileSync(join(bin, 'curl'), '#!/bin/sh\necho "$*" >>"$DIR/curl.log"\n', { mode: 0o755 });
  writeFileSync(join(bin, 'sleep'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  const read = (f) => (existsSync(join(dir, f)) ? readFileSync(join(dir, f), 'utf8') : '');
  return { PATH: `${bin}:${process.env.PATH}`, read };
};

test('reload_engine leaves the engine job alone and probes no health while Go owns alerts, and reloads it and waits for health while Node owns them', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-engine-'));
  try {
    const uid = spawnSync('id', ['-u'], { encoding: 'utf8' }).stdout.trim();
    for (const owner of ['go', 'node']) {
      const caseDir = join(dir, owner);
      mkdirSync(caseDir);
      const { PATH, read } = engineStubs(caseDir);
      writeFileSync(join(caseDir, 'loaded-com.market-signals.signal-server'), '');
      const r = sh(`source platform/scripts/switch-launchd.sh; LA="$DIR/la"; reload_engine ${owner}`, { DIR: caseDir, PATH });
      assert.equal(r.status, 0, `${owner}: ${r.stderr}`);
      if (owner === 'go') {
        assert.doesNotMatch(read('launchctl.log'), /signal-server/);
        assert.equal(read('curl.log'), '');
      } else {
        const log = read('launchctl.log');
        assert.ok(log.includes(`bootout gui/${uid}/com.market-signals.signal-server\n`), log);
        assert.ok(log.includes(`bootstrap gui/${uid} ${caseDir}/la/com.market-signals.signal-server.plist\n`), log);
        assert.match(read('curl.log'), /\/api\/health/);
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('rollback refuses before any change while Go owns alerts or the store cannot be read, and runs to the engine bootstrap while Node owns them', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-rollback-'));
  try {
    const uid = spawnSync('id', ['-u'], { encoding: 'utf8' }).stdout.trim();
    const cases = [
      ['"go"', /Go owns alerts \(jobOwner\.alerts is go in .*ms\.db\); follow docs\/job-owners\.md#alert-rollback, which sets the flag to node, then run rollback again; nothing changed/],
      ['!not a database, just text that is long enough to fill the sqlite header bytes', /not a database[\s\S]*could not read jobOwner\.alerts/],
      ['"node"', null],
    ];
    for (const [i, [value, refusal]] of cases.entries()) {
      const caseDir = join(dir, String(i));
      const la = join(caseDir, 'la'), bk = join(la, '.ms-backup');
      mkdirSync(bk, { recursive: true });
      const { PATH, read } = engineStubs(caseDir);
      const files = {
        [join(la, 'com.market-signals.signal-server.plist')]: 'engine plist',
        [join(bk, 'com.market-signals.signal-server.plist')]: 'original engine plist',
        [join(la, 'com.market-signals.platform-api.plist')]: 'api plist',
        [join(la, 'com.market-signals.platform-backup.plist')]: 'backup plist',
        [join(caseDir, 'settings.json')]: '{"consoleUrl":"http://127.0.0.1:3737"}',
      };
      for (const [f, body] of Object.entries(files)) writeFileSync(f, body);
      storeAlertOwner(caseDir, value);
      const r = sh('source platform/scripts/switch-launchd.sh; LA="$DIR/la"; BK="$LA/.ms-backup"; SETTINGS="$DIR/settings.json"; PLAT="$DIR/plat"; MAIN="$DIR"; rollback', { DIR: caseDir, PATH });
      if (refusal) {
        assert.notEqual(r.status, 0, value);
        assert.match(r.stderr, refusal);
        assert.equal(read('launchctl.log'), '', value);
        for (const [f, body] of Object.entries(files)) assert.equal(readFileSync(f, 'utf8'), body, `${value} ${f}`);
      } else {
        assert.equal(r.status, 0, r.stderr);
        assert.ok(read('launchctl.log').includes(`bootstrap gui/${uid} ${la}/com.market-signals.signal-server.plist\n`), read('launchctl.log'));
        assert.equal(readFileSync(join(la, 'com.market-signals.signal-server.plist'), 'utf8'), 'original engine plist');
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch platform tree with an old build, and stand-in go, pnpm, launchctl, curl, git and sleep first on PATH.
// go writes the api binary before it can fail, and pnpm writes a half build before it fails, like a real broken build.
// curl serves STUB_SERVED as the console's build.commit; git reports HEAD as "want".
const deployFixture = (dir) => {
  const bin = join(dir, 'bin'), plat = join(dir, 'plat');
  for (const d of [bin, join(dir, 'la'), join(plat, 'scripts'), join(plat, '.dev', 'bin'), join(plat, 'web', '.next'), join(plat, 'web', 'node_modules')]) mkdirSync(d, { recursive: true });
  const stub = (path, body) => writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  stub(join(plat, 'scripts', 'dev.sh'), 'exit 0');
  for (const f of ['api', 'worker']) writeFileSync(join(plat, '.dev', 'bin', f), 'old');
  writeFileSync(join(plat, 'web', '.next', 'BUILD'), 'old');
  stub(join(bin, 'go'), 'while [ "$1" != -o ]; do shift; done; mkdir -p "$2"; echo new >"$2/api"; [ -z "$STUB_GO_FAIL" ] || exit 1; echo new >"$2/worker"');
  stub(join(bin, 'pnpm'), '[ -z "$STUB_PNPM_TERM" ] || { echo half >.next/BUILD; kill -TERM "$DEPLOY_PID"; exit 1; }; [ -z "$STUB_PNPM_FAIL" ] || { echo half >.next/BUILD; exit 1; }; echo new >.next/BUILD');
  stub(join(bin, 'launchctl'), '[ "$1" = bootstrap ] && { [ -z "$STUB_BOOTSTRAP_FAIL" ] || exit 1; echo "bootstrap ${3##*/}" >>"$DIR/launchctl.log"; }; [ "$1" != print ]');
  // the engine answers /api/portfolio with STUB_CASH_BEFORE until a job is loaded, then with STUB_CASH_AFTER; unset: no answer
  stub(join(bin, 'curl'), `case "$*" in
  */api/portfolio) cash="$STUB_CASH_BEFORE"; [ ! -f "$DIR/launchctl.log" ] || cash="$STUB_CASH_AFTER"
    [ -n "$cash" ] || exit 7; echo "{\\"portfolio\\":{\\"equity\\":$cash,\\"cash\\":$cash,\\"trades\\":[],\\"positions\\":[]}}" ;;
  *) echo "{\\"build\\":{\\"commit\\":\\"$STUB_SERVED\\"}}" ;;
esac`);
  stub(join(bin, 'plutil'), '[ -z "$STUB_PLUTIL_FAIL" ]');
  stub(join(bin, 'git'), 'case "$*" in *"rev-parse HEAD") echo want ;; *) exec /usr/bin/git "$@" ;; esac');
  stub(join(bin, 'sleep'), 'exit 0');
  // STUB_CP_TERM sends TERM while restore_build copies a .prev folder back
  stub(join(bin, 'cp'), 'case "$2" in *.prev) [ -z "$STUB_CP_TERM" ] || kill -TERM "$DEPLOY_PID" ;; esac; exec /bin/cp "$@"');
  const read = (...p) => readFileSync(join(plat, ...p), 'utf8').trim();
  const deploy = (extra) => sh('export DEPLOY_PID=$$; source platform/scripts/switch-launchd.sh; PLAT="$DIR/plat"; LA="$DIR/la"; install_console', { DIR: dir, PATH: `${bin}:${process.env.PATH}`, STUB_SERVED: 'want', ...extra });
  return { read, deploy, log: () => readFileSync(join(dir, 'launchctl.log'), 'utf8') };
};

test('install_console keeps the previous build, restores it after a failed build, a served commit mismatch or a failed reload after the swap, and reloads the jobs', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-deploy-'));
  try {
    const cases = [
      [{}, 0, null, 'new'],
      [{ STUB_GO_FAIL: '1' }, 1, /the Go build failed; restoring the previous build/, 'old'],
      [{ STUB_PNPM_FAIL: '1' }, 1, /the console build failed; restoring the previous build/, 'old'],
      // a TERM during next build, after it wrote into the live .next: the trap restores the previous build
      [{ STUB_PNPM_TERM: '1' }, 1, /restoring the previous build/, 'old'],
      // a second TERM during the restore copy: the restore still finishes and reloads the jobs
      [{ STUB_PNPM_FAIL: '1', STUB_CP_TERM: '1' }, 1, /the console build failed; restoring the previous build/, 'old'],
      [{ STUB_SERVED: 'other' }, 1, /serves commit other, but the build is want/, 'old'],
      [{ STUB_SERVED: '' }, 1, /did not answer on port/, 'old'],
      // launchctl bootstrap fails after the binary swap: load dies, and the exit trap restores the previous build
      [{ STUB_BOOTSTRAP_FAIL: '1' }, 1, /the deploy stopped before the new build was verified; restoring the previous build/, 'old'],
    ];
    for (const [i, [env, status, err, want]] of cases.entries()) {
      const caseDir = join(dir, String(i));
      mkdirSync(caseDir);
      const { read, deploy, log } = deployFixture(caseDir);
      const r = deploy(env);
      assert.equal(r.status, status, `${JSON.stringify(env)}: ${r.stderr}`);
      if (err) assert.match(r.stderr, err);
      for (const f of [['.dev', 'bin', 'api'], ['.dev', 'bin', 'worker'], ['web', '.next', 'BUILD']]) assert.equal(read(...f), want, `${JSON.stringify(env)} ${f.join('/')}`);
      assert.equal(read('.dev', 'bin.prev', 'api'), 'old');
      assert.equal(read('web', '.next.prev', 'BUILD'), 'old');
      if (!env.STUB_BOOTSTRAP_FAIL) for (const j of ['api', 'worker', 'web']) assert.match(log(),new RegExp(`bootstrap com\\.market-signals\\.platform-${j}\\.plist`));
      if (status === 0) assert.match(log(), /bootstrap com\.market-signals\.platform-rotate-logs\.plist/);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Runs up -y in a scratch checkout. The function named /usr/libexec/PlistBuddy replaces the macOS binary, also on Linux.
test('up names a recovery that works for the alert owner when a job does not load or the engine plist is invalid, and compares the portfolio only when both readings exist', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-up-'));
  try {
    const goHint = 'fix the cause, then run up again', nodeHint = 'run: .* rollback';
    const notCompared = 'portfolio not compared: the engine gave no reading', unchanged = 'portfolio unchanged: ok', differ = 'note: figures differ';
    const cases = [
      ['go', { STUB_BOOTSTRAP_FAIL: '1' }, 1, `platform-api did not load; ${goHint}`],
      ['go', { STUB_PLUTIL_FAIL: '1' }, 1, `plist is invalid; ${goHint}`],
      ['node', { STUB_BOOTSTRAP_FAIL: '1' }, 1, `signal-server did not load; ${nodeHint}`],
      ['node', { STUB_PLUTIL_FAIL: '1' }, 1, `plist is invalid; ${nodeHint}`],
      ['go', {}, 0, notCompared],
      ['node', { STUB_CASH_BEFORE: '1000' }, 0, notCompared],
      ['node', { STUB_CASH_AFTER: '1000' }, 0, notCompared],
      ['node', { STUB_CASH_BEFORE: '1000', STUB_CASH_AFTER: '1000' }, 0, unchanged],
      ['node', { STUB_CASH_BEFORE: '1000', STUB_CASH_AFTER: '1001' }, 0, differ],
    ];
    for (const [i, [owner, env, status, want]] of cases.entries()) {
      const label = `${owner} ${JSON.stringify(env)}`;
      const caseDir = join(dir, String(i));
      mkdirSync(join(caseDir, 'scripts'), { recursive: true });
      deployFixture(caseDir);
      writeFileSync(join(caseDir, 'scripts', 'signal-server.mjs'), '');
      writeFileSync(join(caseDir, 'settings.json'), '{}');
      for (const job of ['signal-server', 'supertrend']) writeFileSync(join(caseDir, 'la', `com.market-signals.${job}.plist`), 'plist');
      storeAlertOwner(caseDir, `"${owner}"`);
      const r = sh(`source platform/scripts/switch-launchd.sh
        /usr/libexec/PlistBuddy() { :; }
        WT="$DIR"; MAIN="$DIR"; PLAT="$DIR/plat"; LA="$DIR/la"; BK="$LA/.ms-backup"; SETTINGS="$DIR/settings.json"
        up -y`, { DIR: caseDir, HOME: caseDir, PATH: `${join(caseDir, 'bin')}:${process.env.PATH}`, MS_ALLOW_LIVE_SWITCH: '1', STUB_SERVED: 'want', ...env });
      assert.equal(r.status, status, `${label}: ${r.stderr}`);
      if (status) {
        assert.match(r.stderr, new RegExp(want), label);
        if (owner === 'go') assert.doesNotMatch(r.stdout + r.stderr, /rollback/, label);
      } else {
        assert.deepEqual([notCompared, unchanged, differ].filter((line) => r.stdout.includes(line)), [want], label);
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('rotate-logs gzips a log over 10 MB, truncates it in place, keeps 7 copies, and an append-mode writer keeps writing to the live file', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-rotate-'));
  try {
    const big = Buffer.alloc(10 * 1024 * 1024 + 1, 'a');
    writeFileSync(join(dir, 'api.launchd.log'), big);
    writeFileSync(join(dir, 'worker.launchd.log'), 'small\n');
    for (let i = 1; i <= 8; i++) writeFileSync(join(dir, `api.launchd.log.20250101-00000${i}.gz`), '');
    // the open descriptor stands in for launchd, which opens StandardOutPath in append mode
    const r = sh('exec 3>>"$DIR/api.launchd.log"; bash platform/scripts/rotate-logs.sh "$DIR"; echo after >&3', { DIR: dir });
    assert.equal(r.status, 0, r.stderr);
    assert.equal(readFileSync(join(dir, 'api.launchd.log'), 'utf8'), 'after\n');
    assert.equal(readFileSync(join(dir, 'worker.launchd.log'), 'utf8'), 'small\n');
    const kept = readdirSync(dir).filter((f) => f.startsWith('api.launchd.log.')).sort();
    assert.equal(kept.length, 7);
    assert.deepEqual(kept.slice(0, 2), ['api.launchd.log.20250101-000003.gz', 'api.launchd.log.20250101-000004.gz']);
    assert.deepEqual(gunzipSync(readFileSync(join(dir, kept[6]))), big);
    assert.equal(readdirSync(dir).some((f) => f.startsWith('worker.launchd.log.')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch main checkout with its own data/settings.json and two linked worktrees without one: one nested inside
// the main checkout, where ../../data is the main checkout's data, and one beside it.
test('settings_file finds only its own checkout settings: a worktree never falls back to the main checkout, MS_SETTINGS wins', () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-settings-file-')));
  try {
    const main = join(dir, 'main');
    mkdirSync(join(main, 'platform', 'scripts'), { recursive: true });
    for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(main, 'platform', 'scripts', f), readFileSync(join('platform/scripts', f)));
    // GIT_* variables from a calling hook would point git at the real repo, and user config could sign or prompt
    const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('GIT_')));
    Object.assign(env, { GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null' });
    const git = (...args) => {
      const r = spawnSync('git', ['-c', 'core.hooksPath=/dev/null', '-c', 'user.name=t', '-c', 'user.email=t@t', ...args], { cwd: main, env, encoding: 'utf8' });
      assert.equal(r.status, 0, r.stderr);
    };
    git('init', '-q');
    git('add', 'platform');
    git('commit', '-qm', 'init');
    git('worktree', 'add', '-q', join(main, 'nested'));
    git('worktree', 'add', '-q', join(dir, 'beside'));
    mkdirSync(join(main, 'data'));
    writeFileSync(join(main, 'data', 'settings.json'), '{"live":true}');
    writeFileSync(join(dir, 'fake.json'), '{}');
    const resolve = (checkout, extra = {}) => {
      const r = spawnSync('bash', ['-c', `source "$CHECKOUT/platform/scripts/dev.sh"; settings_file`], { env: { ...env, CHECKOUT: checkout, MS_SETTINGS: '', ...extra }, encoding: 'utf8' });
      assert.equal(r.status, 0, r.stderr);
      return r.stdout.trim();
    };
    assert.equal(resolve(main), `${main}/platform/../data/settings.json`);
    assert.equal(resolve(join(main, 'nested')), '');
    assert.equal(resolve(join(dir, 'beside')), '');
    assert.equal(resolve(join(dir, 'beside'), { MS_SETTINGS: join(dir, 'fake.json') }), join(dir, 'fake.json'));
    assert.equal(resolve(main, { MS_SETTINGS: join(dir, 'fake.json') }), join(dir, 'fake.json'));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('every line dev.sh prints for a launchd job carries a time and a level', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devlog-'));
  try {
    const r = sh('source platform/scripts/dev.sh; load_env; log INFO started; log WARN careful; die boom', { DIR: dir, MS_RUN_DIR: dir });
    assert.equal(r.status, 1);
    const lines = (r.stdout + r.stderr).trim().split('\n');
    assert.equal(lines.length, 3, lines.join('\n'));
    for (const l of lines) assert.match(l, /^time=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[+-]\d{4} level=(INFO|WARN|ERROR) msg="/);
    assert.match(r.stderr, /level=ERROR msg="boom"/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

const TOKENS = ['MS_INGEST_TOKEN', 'MS_OPERATOR_TOKEN', 'MS_WORKER_TOKEN'];
const SECRETS = ['MS_DB_PASSWORD', 'MS_DEV_DB_PASSWORD', 'MS_DATABASE_URL', 'MS_TEST_DATABASE_URL', ...TOKENS];
// shell text for a stand-in program: the sorted names, out of `names`, that its environment holds
const inherited = (names) => `$(env | grep -E '^(${names.join('|')})=' | cut -d= -f1 | sort | paste -sd ' ' -)`;

// A scratch platform tree for `dev.sh up` with stand-in go, pnpm and curl first on PATH. The built api and worker
// and the console record their address, API URL and token names, the console also its database variable names, and then
// stay up (at most 30 s) until stop() ends them, so up's post-start checks see them; the api logs the real api's
// listening line and the console next dev's ready line. No real service is contacted. `api` replaces the built api's
// script, `web` the console's, `curl` the curl stub and `path` the PATH after the stand-ins.
const devUpFixture = (dir, { api, web, curl, path = process.env.PATH } = {}) => {
  const bin = join(dir, 'bin'), plat = join(dir, 'plat'), out = join(dir, 'services.log');
  for (const d of [bin, join(plat, 'scripts'), join(plat, 'web', 'node_modules')]) mkdirSync(d, { recursive: true });
  for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
  writeFileSync(join(dir, 'none.json'), '{}');
  const stub = (path, body) => writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  const stay = 'for _ in $(seq 1 30); do sleep 1; done';
  const svc = `echo "$(basename "$0")|$MS_API_ADDR|$MS_API_URL|${inherited(TOKENS)}" >>"$STUB_OUT"; ${stay}`;
  stub(join(dir, 'svc'), svc);
  // the api also records its database path and its argument count, so a test sees the path arrive as an env var only
  stub(join(dir, 'api'), api ?? `echo 'level=INFO msg="control plane listening"'; echo "$MS_DB_PATH|$#" >"$STUB_API_DB"; ${svc}`);
  stub(join(bin, 'go'), 'while [ "$1" != -o ]; do shift; done; mkdir -p "$2"; cp "$STUB_API" "$2/api"; cp "$STUB_SVC" "$2/worker"');
  stub(join(bin, 'pnpm'), web ?? `echo ' ✓ Ready in 1s'; echo "web|$MS_API_ADDR|$MS_API_URL|${inherited(SECRETS)}" >>"$STUB_OUT"; ${stay}`);
  // by default a port answers only after the stubbed service on it started, so the preflight sees free ports
  stub(join(bin, 'curl'), curl ?? 'echo "$*" >>"$STUB_CURL"; case "$*" in *:8081/*) grep -q "^api|" "$STUB_OUT" 2>/dev/null ;; *:3000/*) grep -q "^web|" "$STUB_OUT" 2>/dev/null ;; esac');
  const run = join(plat, '.dev', 'dev');
  const env = { PATH: `${bin}:${path}`, STUB_OUT: out, STUB_SVC: join(dir, 'svc'), STUB_API: join(dir, 'api'), STUB_CURL: join(dir, 'curl.log'),
    STUB_API_PID: join(run, 'api.pid'), STUB_WEB_PID: join(run, 'web.pid'),
    STUB_API_DB: join(dir, 'api-db.log'), MS_DB_PATH: '', MS_RUN_DIR: '', MS_API_ADDR: '', MS_API_URL: '', MS_SETTINGS: join(dir, 'none.json'), MS_ENGINE_URL: 'http://engine.invalid' };
  const up = () => spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'up'], { env: { ...process.env, ...env }, encoding: 'utf8' });
  const stop = () => {
    for (const p of ['api', 'worker', 'web']) {
      try { process.kill(Number(readFileSync(join(run, `${p}.pid`), 'utf8'))); } catch { /* not started or already gone */ }
    }
  };
  return { bin, plat, out, env, up, stop };
};

// The env file still holds the database lines of the old stack. The PATH is one scratch directory that links every
// command of the real PATH except docker. The scratch path contains `=`, which env would read as an assignment if the
// worker's path were its operand.
test('dev.sh up runs the development stack on .dev/dev/ms.db with no docker, API 8081 and console 3000, the console inherits no database line or token from an old env file, the worker inherits only its own token, and a rerun does not refuse and dev.sh status then reports the worker as running', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devstack=-'));
  const path = join(dir, 'path'), linked = new Set(['docker']);
  mkdirSync(path);
  for (const d of process.env.PATH.split(':')) {
    let names = [];
    try { names = d.startsWith('/') ? readdirSync(d) : []; } catch { /* not a directory */ }
    for (const f of names) if (!linked.has(f)) { linked.add(f); symlinkSync(join(d, f), join(path, f)); }
  }
  const { plat, out, env, up, stop } = devUpFixture(dir, { path });
  try {
    const run = join(plat, '.dev', 'dev');
    mkdirSync(run, { recursive: true });
    writeFileSync(join(run, 'env'), 'MS_WORKER_TOKEN=w\nMS_INGEST_TOKEN=i\nMS_OPERATOR_TOKEN=o\nMS_DEV_DB_PASSWORD=pw\nMS_DATABASE_URL=postgres://ms_dev:pw@127.0.0.1:5544/ms_dev\nMS_TEST_DATABASE_URL=postgres://ms_dev:pw@127.0.0.1:5544/ms_dev_test\n', { mode: 0o600 });
    // the old live password reaches up from the caller's environment
    const r = spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'up'], { env: { ...process.env, ...env, MS_DB_PASSWORD: 'live' }, encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    assert.equal(spawnSync('bash', ['-c', 'command -v docker'], { env: { PATH: env.PATH } }).status, 1, 'docker is on PATH');
    assert.match(r.stdout, /Control plane: {2}http:\/\/127\.0\.0\.1:8081\/api\/v1\/health/);
    assert.ok(r.stdout.includes(`Database:       ${join(run, 'ms.db')}\n`), r.stdout);
    // the services start detached; give them a moment to write their line
    for (let i = 0; i < 50 && !(existsSync(out) && readFileSync(out, 'utf8').trim().split('\n').length >= 3); i++) Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 100);
    assert.deepEqual(readFileSync(out, 'utf8').trim().split('\n').sort(), [
      'api|127.0.0.1:8081|http://127.0.0.1:8081|MS_INGEST_TOKEN MS_OPERATOR_TOKEN MS_WORKER_TOKEN',
      'web|127.0.0.1:8081|http://127.0.0.1:8081|',
      'worker|127.0.0.1:8081|http://127.0.0.1:8081|MS_WORKER_TOKEN',
    ]);
    // the SQLite path reaches the api as an env var, never as an argument
    assert.equal(readFileSync(env.STUB_API_DB, 'utf8'), `${join(run, 'ms.db')}|0\n`);
    const curls = readFileSync(env.STUB_CURL, 'utf8');
    assert.match(curls, /http:\/\/127\.0\.0\.1:8081\/api\/v1\/health/);
    assert.match(curls, /http:\/\/127\.0\.0\.1:3000\/api\/v1\/health/);
    assert.doesNotMatch(curls, /:8080|:3737/);
    // the development build and pid files live in .dev/dev; the live run directory gets no env file or binary
    assert.ok(existsSync(join(plat, '.dev', 'dev', 'bin', 'api')));
    assert.ok(existsSync(join(plat, '.dev', 'dev', 'api.pid')));
    assert.equal(existsSync(join(plat, '.dev', 'env')), false);
    assert.deepEqual(readdirSync(join(plat, '.dev', 'bin')), []);
    // the finished run released its lock
    assert.equal(existsSync(join(plat, '.dev', 'dev', 'up.lock')), false);
    // this checkout's api and console are alive and answer on 8081 and 3000: a second up passes the port checks
    const again = up();
    assert.equal(again.status, 0, again.stderr);
    assert.match(again.stdout, /Control plane: {2}http:\/\/127\.0\.0\.1:8081\/api\/v1\/health/);
    const status = spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'status'], { env: { ...process.env, ...env }, encoding: 'utf8' });
    assert.match(status.stdout, /^worker: running/m, status.stderr);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// Another up runs in this checkout: its lock directory exists, and its api.pid must survive this run.
test('dev.sh up refuses while another up holds this checkout\'s lock, names the lock, builds nothing and keeps api.pid', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devlock-'));
  // nothing starts, and the pid in api.pid is not ours to kill, so this test never calls stop()
  const { plat, env, up } = devUpFixture(dir);
  try {
    const run = join(plat, '.dev', 'dev'), lock = join(run, 'up.lock');
    mkdirSync(lock, { recursive: true });
    writeFileSync(join(run, 'api.pid'), '4242\n');
    const r = up();
    assert.notEqual(r.status, 0);
    assert.ok(r.stderr.includes(`another scripts/dev.sh up runs in this checkout; if none runs, a killed run left ${lock}: remove it and run again`), r.stderr);
    assert.equal(existsSync(join(run, 'bin', 'api')), false);
    assert.equal(existsSync(env.STUB_CURL), false);
    assert.equal(readFileSync(join(run, 'api.pid'), 'utf8'), '4242\n');
    // the refused run leaves the other run's lock in place
    assert.ok(existsSync(lock));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Another checkout's stack already answers on a shared port: curl answers before this checkout starts anything.
test('dev.sh up refuses when another checkout serves port 8081 or 3000 and builds nothing', () => {
  const cases = [
    ['exit 0', /port 8081 already serves a control plane from another checkout; stop that stack with scripts\/dev\.sh down there/],
    ['case "$*" in *:3000/*) exit 0 ;; esac; exit 1', /port 3000 already serves a console from another checkout; stop that stack with scripts\/dev\.sh down there/],
  ];
  for (const [curl, message] of cases) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-devbusy-'));
    try {
      const bin = join(dir, 'bin'), plat = join(dir, 'plat'), log = join(dir, 'calls.log');
      for (const d of [bin, join(plat, 'scripts')]) mkdirSync(d, { recursive: true });
      for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
      const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
      stub('curl', curl);
      for (const name of ['go', 'pnpm']) stub(name, `echo "${name} $*" >>"$STUB_LOG"`);
      const env = { PATH: `${bin}:${process.env.PATH}`, STUB_LOG: log, MS_RUN_DIR: '', MS_API_ADDR: '', MS_API_URL: '' };
      const r = spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'up'], { env: { ...process.env, ...env }, encoding: 'utf8' });
      assert.notEqual(r.status, 0);
      assert.match(r.stderr, message);
      assert.equal(existsSync(log), false, 'go or pnpm ran');
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

// Two concurrent ups both pass the preflight. The slower one's api exits on the bound port or the stack lock, and the
// other checkout answers its health check: either after this api exited, or at once while this api still starts and
// exits a moment later.
test('dev.sh up fails with the port 8081 message when its started api exits while another checkout answers', () => {
  const cases = [
    ['exit 1', '[ -f "$STUB_API_PID" ] || exit 1; while kill -0 "$(cat "$STUB_API_PID")" 2>/dev/null; do sleep 0.1; done'],
    ['sleep 1; exit 1', '[ -f "$STUB_API_PID" ]'],
  ];
  for (const [api, curl] of cases) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-devrace-'));
    const { out, up, stop } = devUpFixture(dir, { api, curl });
    try {
      const r = up();
      assert.notEqual(r.status, 0);
      assert.match(r.stderr, /port 8081 already serves a control plane from another checkout; stop that stack with scripts\/dev\.sh down there/);
      assert.doesNotMatch(r.stdout, /Control plane:/);
      // up stops before the worker and the console start
      assert.equal(existsSync(out), false);
    } finally {
      stop();
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

// The started api exits before it listens and nothing answers on 8081: a startup failure of its own, not a taken port.
test('dev.sh up fails pointing at api.log when its started api exits and nothing answers on 8081', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devapifail-'));
  const { plat, out, up, stop } = devUpFixture(dir, { api: 'exit 1', curl: 'exit 1' });
  try {
    const r = up();
    assert.notEqual(r.status, 0);
    assert.ok(r.stderr.includes(`control plane exited before it listened (see ${join(plat, '.dev', 'dev', 'api.log')})`), r.stderr);
    assert.doesNotMatch(r.stderr, /another checkout/);
    assert.equal(existsSync(out), false);
    // a run that dies still releases its lock
    assert.equal(existsSync(join(plat, '.dev', 'dev', 'up.lock')), false);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// api.log still holds the listening line of a previous run. The new api exits without listening while another
// checkout answers on 8081, so that stale line must not count as this api's proof.
test('dev.sh up ignores a previous run\'s listening line in api.log', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devstale-'));
  const { plat, out, up, stop } = devUpFixture(dir, { api: 'sleep 1; exit 1', curl: '[ -f "$STUB_API_PID" ]' });
  try {
    mkdirSync(join(plat, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(plat, '.dev', 'dev', 'api.log'), 'level=INFO msg="control plane listening"\n');
    const r = up();
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /port 8081 already serves a control plane from another checkout/);
    assert.doesNotMatch(r.stdout, /Control plane:/);
    assert.equal(existsSync(out), false);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// alive() matches the command line, and right after the launch the started pid can still be the forked shell before
// its exec. The stand-in ps reports that shell for every pid, so only a gone pid may count as an exit.
test('dev.sh up waits for its started api and console while their pids live, even before alive() matches them', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devexec-'));
  const { bin, up, stop } = devUpFixture(dir);
  try {
    writeFileSync(join(bin, 'ps'), '#!/bin/sh\necho "bash scripts/dev.sh up"\n', { mode: 0o755 });
    const r = up();
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stdout, /Console: {8}http:\/\/127\.0\.0\.1:3000/);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// The slower up's console exits on the bound port 3000 four seconds after the other checkout's console answered at
// once, later than a fixed settle window would look.
test('dev.sh up fails with the port 3000 message when its started console exits after another checkout answers', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devrace-web-'));
  const curl = 'case "$*" in *:8081/*) grep -q "^api|" "$STUB_OUT" 2>/dev/null ;; *:3000/*) [ -f "$STUB_WEB_PID" ] ;; esac';
  const { up, stop } = devUpFixture(dir, { web: 'sleep 4; exit 1', curl });
  try {
    const r = up();
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /port 3000 already serves a console from another checkout; stop that stack with scripts\/dev\.sh down there/);
    assert.doesNotMatch(r.stdout, /Console:/);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// The started console exits before it is ready and nothing answers on 3000: a startup failure of its own.
test('dev.sh up fails pointing at web.log when its started console exits and nothing answers on 3000', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devwebfail-'));
  const { plat, up, stop } = devUpFixture(dir, { web: 'exit 1' });
  try {
    const r = up();
    assert.notEqual(r.status, 0);
    assert.ok(r.stderr.includes(`console exited before it listened (see ${join(plat, '.dev', 'dev', 'web.log')})`), r.stderr);
    assert.doesNotMatch(r.stderr, /another checkout/);
    assert.doesNotMatch(r.stdout, /Console:/);
  } finally {
    stop();
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch git repo with the platform scripts committed, and a linked worktree of it. The stand-in launchctl logs
// every call and fails. GIT_* variables from a calling hook would point git at the real repo, so they are dropped.
// The path contains `=`, so a start that passes a program path to env as its operand fails.
const liveCheckouts = () => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-livecheckout=-')));
  const bin = join(dir, 'bin'), main = join(dir, 'main'), wt = join(dir, 'wt');
  mkdirSync(bin); mkdirSync(join(main, 'platform', 'scripts'), { recursive: true });
  for (const f of ['dev.sh', 'api-origins.sh', 'main-root.sh', 'switch-launchd.sh']) writeFileSync(join(main, 'platform', 'scripts', f), readFileSync(join('platform/scripts', f)), { mode: 0o755 });
  writeFileSync(join(bin, 'launchctl'), '#!/bin/sh\necho "$*" >>"$STUB_LAUNCHCTL"; exit 1\n', { mode: 0o755 });
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('GIT_')));
  Object.assign(env, { PATH: `${bin}:${process.env.PATH}`, STUB_LAUNCHCTL: join(dir, 'launchctl.log'), MS_RUN_DIR: '', HOME: join(dir, 'home'), GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null' });
  const git = (...a) => assert.equal(spawnSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', ...a], { cwd: main, env, encoding: 'utf8' }).status, 0);
  git('init', '-q'); git('add', '.'); git('commit', '-qm', 'x'); git('worktree', 'add', '-q', wt);
  const run = (checkout, ...args) => spawnSync('bash', [join(checkout, 'platform', 'scripts', args[0]), ...args.slice(1)], { env: { ...env, ...(args[0] === 'switch-launchd.sh' && { MS_ALLOW_LIVE_SWITCH: '1' }) }, encoding: 'utf8' });
  return { dir, main, wt, run };
};

test('dev.sh run and switch-launchd.sh up refuse in a worktree before they write a file, and name the main checkout', () => {
  const { dir, main, wt, run } = liveCheckouts();
  try {
    const r = run(wt, 'dev.sh', 'run', 'api');
    assert.notEqual(r.status, 0);
    assert.ok(r.stderr.includes(`runs only in the main checkout ${main}`), r.stderr);
    assert.equal(existsSync(join(wt, 'platform', '.dev')), false);
    const s = run(wt, 'switch-launchd.sh', 'up', '-y');
    assert.notEqual(s.status, 0);
    assert.ok(s.stderr.includes(`up runs only in the main checkout ${main}`), s.stderr);
    assert.equal(existsSync(join(dir, 'home')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// KeepAlive runs this line with a prebuilt api, so the path arrives as an env var only, the way every api reads it.
test('dev.sh run api in the main checkout passes the live SQLite path as MS_DB_PATH and no argument', () => {
  const { dir, main, run } = liveCheckouts();
  try {
    const record = join(dir, 'api-db.log');
    mkdirSync(join(main, 'platform', '.dev', 'bin'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'bin', 'api'), `#!/bin/sh\necho "$MS_DB_PATH|$#" >'${record}'\n`, { mode: 0o755 });
    const r = run(main, 'dev.sh', 'run', 'api');
    assert.equal(r.status, 0, r.stderr);
    assert.equal(readFileSync(record, 'utf8'), `${join(main, 'platform', '.dev', 'ms.db')}|0\n`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('dev.sh run web starts the console without any token, and dev.sh run worker starts the worker with only its own token', () => {
  const { dir, main, run } = liveCheckouts();
  try {
    const plat = join(main, 'platform');
    for (const d of [join(plat, '.dev', 'bin'), join(plat, 'web')]) mkdirSync(d, { recursive: true });
    writeFileSync(join(plat, '.dev', 'env'), 'MS_WORKER_TOKEN=w\nMS_INGEST_TOKEN=i\nMS_OPERATOR_TOKEN=o\n', { mode: 0o600 });
    for (const [service, program, tokens] of [['web', join(dir, 'bin', 'pnpm'), ''], ['worker', join(plat, '.dev', 'bin', 'worker'), 'MS_WORKER_TOKEN']]) {
      writeFileSync(program, `#!/bin/sh\necho "tokens:${inherited(TOKENS)}"\n`, { mode: 0o755 });
      const r = run(main, 'dev.sh', 'run', service);
      assert.equal(r.status, 0, r.stderr);
      // only the stand-in's line: a start that prints its environment must not reach the test log
      assert.equal(/^tokens:.*$/m.exec(r.stdout)?.[0], `tokens:${tokens}`, service);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('switch-launchd.sh up accepts the main checkout by its physical path and through a symlink, and refuses a worktree', () => {
  const { dir, main, wt, run } = liveCheckouts();
  try {
    const link = join(dir, 'link');
    symlinkSync(main, link);
    for (const checkout of [main, link]) {
      const r = run(checkout, 'switch-launchd.sh', 'up', '-y');
      assert.notEqual(r.status, 0); // the scratch HOME has no server plist, so up stops at the next check
      assert.ok(!r.stderr.includes('runs only in the main checkout'), r.stderr);
      assert.match(r.stderr, /jq is required|plist found/);
    }
    assert.equal(existsSync(join(dir, 'launchctl.log')), false);
    const w = run(wt, 'switch-launchd.sh', 'up', '-y');
    assert.ok(w.stderr.includes(`up runs only in the main checkout ${main}`), w.stderr);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('dev.sh run in the main checkout refuses and names the git failure when git fails', () => {
  const { dir, main, run } = liveCheckouts();
  try {
    writeFileSync(join(dir, 'bin', 'git'), '#!/bin/sh\necho "fatal: stub git" >&2\nexit 1\n', { mode: 0o755 });
    const r = run(main, 'dev.sh', 'run', 'api');
    assert.notEqual(r.status, 0);
    assert.ok(r.stderr.includes('cannot find the main checkout: git rev-parse failed'), r.stderr);
    assert.equal(existsSync(join(main, 'platform', '.dev')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('the development and the live env file each hold only their own worker and ingest tokens, mode 600', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devenv-'));
  try {
    const plat = join(dir, 'plat');
    mkdirSync(join(plat, 'scripts'), { recursive: true });
    for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
    const r = sh('source "$PLAT/scripts/dev.sh"; load_env; use_stack dev; load_env', { PLAT: plat, MS_RUN_DIR: '' });
    assert.equal(r.status, 0, r.stderr);
    const read = (p) => Object.fromEntries(readFileSync(p, 'utf8').trim().split('\n').map((l) => l.split(/=(.*)/s).slice(0, 2)));
    const devFile = join(plat, '.dev', 'dev', 'env'), liveFile = join(plat, '.dev', 'env');
    const live = read(liveFile), dev = read(devFile);
    for (const f of [devFile, liveFile]) assert.equal(statSync(f).mode & 0o777, 0o600, f);
    for (const e of [live, dev]) assert.deepEqual(Object.keys(e).sort(), ['MS_INGEST_TOKEN', 'MS_WORKER_TOKEN']);
    assert.notEqual(dev.MS_WORKER_TOKEN, live.MS_WORKER_TOKEN);
    assert.notEqual(dev.MS_INGEST_TOKEN, live.MS_INGEST_TOKEN);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// The launchd jobs start together, so a second load_env can publish the env file while this one draws its tokens.
// The stand-in openssl plays that run: on its first call it writes a complete file with a known pair.
test('load_env keeps the env file a concurrent first run published, sources that pair and leaves no temp file', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-envrace-'));
  try {
    const bin = join(dir, 'bin'), run = join(dir, 'run');
    mkdirSync(bin); mkdirSync(run);
    const pair = 'MS_WORKER_TOKEN=known-worker\nMS_INGEST_TOKEN=known-ingest\n';
    writeFileSync(join(bin, 'openssl'), `#!/bin/sh\nif [ ! -f "$DIR/called" ]; then : >"$DIR/called"; (umask 077; printf '${pair.replace(/\n/g, '\\n')}' >"$MS_RUN_DIR/env"); fi\necho 00112233445566778899aabbccddeeff\n`, { mode: 0o755 });
    const r = sh('source platform/scripts/dev.sh; load_env; echo "$MS_WORKER_TOKEN $MS_INGEST_TOKEN"', { DIR: dir, MS_RUN_DIR: run, PATH: `${bin}:${process.env.PATH}` });
    assert.equal(r.status, 0, r.stderr);
    assert.equal(r.stdout.trim(), 'known-worker known-ingest');
    assert.equal(readFileSync(join(run, 'env'), 'utf8'), pair);
    assert.equal(statSync(join(run, 'env')).mode & 0o777, 0o600);
    assert.deepEqual(readdirSync(run).filter((f) => f.startsWith('.env.')), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('switch-launchd writes the live console port into the web plist: 3737 by default', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-webplist-'));
  try {
    const r = sh('source platform/scripts/switch-launchd.sh; LA="$DIR"; write_plist web', { DIR: dir, MS_CONSOLE_PORT: '' });
    assert.equal(r.status, 0, r.stderr);
    const plist = readFileSync(join(dir, 'com.market-signals.platform-web.plist'), 'utf8');
    assert.match(plist, /dev\.sh<\/string>\s*<string>run<\/string>\s*<string>web<\/string>/);
    assert.match(plist, /<key>MS_CONSOLE_PORT<\/key>\s*<string>3737<\/string>/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Sources watchdog.sh with a scratch settings file, Go store path (no file until a test writes one), backupDir and
// state folder, a fixed clock, and stand-in curl, osascript, jq and sqlite3 first on PATH. curl prints STUB_BODY and
// exits STUB_HEALTH for the health URL; osascript logs each notification to notify.log; jq and sqlite3 append their
// arguments to tool.args and then run the real tool.
const watchdogFixture = (dir) => {
  const bin = join(dir, 'bin'), backups = join(dir, 'backups');
  mkdirSync(bin); mkdirSync(backups);
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ backupDir: backups }));
  writeFileSync(join(bin, 'curl'), '#!/bin/sh\nfor a; do case "$a" in */api/v1/health) echo "$STUB_BODY"; exit "${STUB_HEALTH:-0}" ;; https://api.pushover.net/*) echo "$*" >"$DIR/push.args"; cat >"$DIR/push.body"; exit 0 ;; esac; done\necho "unexpected curl $*" >&2; exit 99\n', { mode: 0o755 });
  writeFileSync(join(bin, 'osascript'), '#!/bin/sh\nfor a; do last="$a"; done\necho "$last" >>"$DIR/notify.log"\n', { mode: 0o755 });
  for (const tool of ['jq', 'sqlite3']) {
    const real = spawnSync('which', [tool], { encoding: 'utf8' }).stdout.trim();
    writeFileSync(join(bin, tool), `#!/bin/sh\nprintf '%s\\n' "${tool} $*" >>"$DIR/tool.args"\nexec '${real}' "$@"\n`, { mode: 0o755 });
  }
  const marker = (ageHours) => {
    const d = join(backups, `20261120-0330${String(ageHours).padStart(2, '0')}`);
    mkdirSync(d);
    writeFileSync(join(d, '.ms-backup'), '');
    const t = (Date.now() - ageHours * 3600e3) / 1000;
    utimesSync(join(d, '.ms-backup'), t, t);
  };
  const run = (t, health = 0, body = '{"ok":true,"degraded":[]}') => sh('source platform/scripts/watchdog.sh; SETTINGS="$DIR/settings.json"; DB="$DIR/ms.db"; STATE="$DIR/state"; now() { echo "$T"; }; run', {
    DIR: dir, T: String(t), STUB_HEALTH: String(health), STUB_BODY: body, PATH: `${bin}:${process.env.PATH}`,
  });
  const notes = () => (existsSync(join(dir, 'notify.log')) ? readFileSync(join(dir, 'notify.log'), 'utf8').trim().split('\n') : []);
  return { marker, run, notes };
};

test('watchdog notifies once when the newest backup is older than 26 hours, then a fresh backup gives one recovery notification and no further notifications', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(30);
    for (const t of [1000, 1300]) assert.equal(run(t).status, 0);
    assert.equal(notes().length, 1);
    assert.match(notes()[0], /backup/i);
    assert.equal(existsSync(join(dir, 'push.body')), false, 'no Pushover settings means no push');
    marker(2);
    assert.equal(run(1600).status, 0);
    assert.equal(notes().length, 2);
    assert.match(notes()[1], /backup/i);
    assert.equal(run(1900).status, 0);
    assert.equal(notes().length, 2);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog notifies once when the health check fails for longer than 10 minutes', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    assert.equal(run(1000, 7).status, 0);
    assert.equal(run(1300, 7).status, 0);
    assert.deepEqual(notes(), []);
    for (const t of [1600, 1900, 2200]) assert.equal(run(t, 7).status, 0);
    assert.equal(notes().length, 1);
    assert.match(notes()[0], /health/i);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog failure, failure, recovery gives two notifications, and a short failure gives none', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    assert.equal(run(1000, 7).status, 0);
    assert.equal(run(1000 + 600, 7).status, 0);
    assert.equal(run(1900, 0).status, 0);
    assert.equal(run(2200, 0).status, 0);
    assert.equal(notes().length, 2);
    assert.match(notes()[1], /health/i);
    assert.notEqual(notes()[0], notes()[1]);
    assert.equal(run(3000, 7).status, 0);
    assert.equal(run(3300, 0).status, 0);
    assert.equal(notes().length, 2);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog survives an empty or malformed state file and restarts that check from now', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(30);
    mkdirSync(join(dir, 'state'));
    writeFileSync(join(dir, 'state', 'backup'), '');
    writeFileSync(join(dir, 'state', 'health'), '123');
    const r = run(5000, 7);
    assert.equal(r.status, 0, r.stderr);
    assert.equal(notes().length, 1);
    assert.match(notes()[0], /backup/i);
    assert.equal(readFileSync(join(dir, 'state', 'health'), 'utf8'), '5000 0\n');
    assert.equal(readFileSync(join(dir, 'state', 'backup'), 'utf8'), '5000 1\n');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog accepts only an epoch of at most 12 digits without a leading zero and a 0 or 1 alert flag in a state file', () => {
  const since = 1795420591, t = since + 600;
  const cases = [
    ['1795420591 0', 1, `${since} 1\n`],
    ['1795420591 1', 0, `${since} 1\n`],
    ['99999999999999999999 0', 0, `${t} 0\n`],
    ['0999 0', 0, `${t} 0\n`],
    ['0 0', 0, `${t} 0\n`],
    ['', 0, `${t} 0\n`],
    ['abc 1', 0, `${t} 0\n`],
  ];
  for (const [state, notified, after] of cases) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
    try {
      const { marker, run, notes } = watchdogFixture(dir);
      marker(1);
      mkdirSync(join(dir, 'state'));
      writeFileSync(join(dir, 'state', 'health'), state);
      const r = run(t, 7);
      assert.equal(r.status, 0, `${JSON.stringify(state)}: ${r.stderr}`);
      assert.equal(notes().length, notified, JSON.stringify(state));
      assert.equal(readFileSync(join(dir, 'state', 'health'), 'utf8'), after, JSON.stringify(state));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('watchdog restarts the health failure clock after a gap of more than 15 minutes since the last run and keeps the alert flag', () => {
  for (const alerted of [0, 1]) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
    try {
      const { marker, run, notes } = watchdogFixture(dir);
      marker(1);
      const t = Math.floor(Date.now() / 1000);
      mkdirSync(join(dir, 'state'));
      writeFileSync(join(dir, 'state', 'health'), `${t - 7200} ${alerted}\n`);
      utimesSync(join(dir, 'state', 'health'), t - 7200, t - 7200);
      const r = run(t, 7);
      assert.equal(r.status, 0, r.stderr);
      assert.deepEqual(notes(), [], `alert flag ${alerted}`);
      assert.equal(readFileSync(join(dir, 'state', 'health'), 'utf8'), `${t} ${alerted}\n`);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('watchdog resets a failing-since value in the future to now, so a backward clock change does not hold the alert back', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    const t = Math.floor(Date.now() / 1000);
    mkdirSync(join(dir, 'state'));
    writeFileSync(join(dir, 'state', 'health'), `${t + 3600} 0\n`);
    assert.equal(run(t, 7).status, 0);
    const [since, alerted] = readFileSync(join(dir, 'state', 'health'), 'utf8').trim().split(' ').map(Number);
    assert.ok(since <= t, `since ${since} is later than now ${t}`);
    assert.equal(alerted, 0);
    assert.deepEqual(notes(), []);
    assert.equal(run(t + 600, 7).status, 0);
    assert.equal(notes().length, 1);
    assert.match(notes()[0], /health/i);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog notifies once for the backup when backupDir is unset or names a missing folder', () => {
  for (const settings of [{}, { backupDir: '/nonexistent/ms-watchdog-backups' }]) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
    try {
      const { run, notes } = watchdogFixture(dir);
      writeFileSync(join(dir, 'settings.json'), JSON.stringify(settings));
      assert.equal(run(1000).status, 0);
      assert.equal(notes().length, 1, JSON.stringify(settings));
      assert.match(notes()[0], /backup/i);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('switch-launchd writes a watchdog plist that runs every 300 seconds without KeepAlive', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-plist-'));
  try {
    const r = sh('source platform/scripts/switch-launchd.sh; LA="$DIR"; write_watchdog_plist', { DIR: dir });
    assert.equal(r.status, 0, r.stderr);
    const plist = readFileSync(join(dir, 'com.market-signals.platform-watchdog.plist'), 'utf8');
    assert.match(plist, /watchdog\.sh<\/string>\s*<\/array>/);
    assert.match(plist, /<key>StartInterval<\/key>\s*<integer>300<\/integer>/);
    assert.doesNotMatch(plist, /KeepAlive|StartCalendarInterval/);
    if (spawnSync('which', ['plutil']).status === 0) assert.equal(spawnSync('plutil', ['-lint', join(dir, 'com.market-signals.platform-watchdog.plist')]).status, 0);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog sends the Pushover push with the token on stdin when Pushover is set in settings', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { run, notes } = watchdogFixture(dir);
    writeFileSync(join(dir, 'settings.json'), JSON.stringify({ backupDir: join(dir, 'backups'), PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'tok&1', PUSHOVER_USER: 'usr' }));
    assert.equal(run(1000).status, 0);
    assert.equal(notes().length, 1);
    const body = new URLSearchParams(readFileSync(join(dir, 'push.body'), 'utf8'));
    assert.equal(body.get('token'), 'tok&1');
    assert.equal(body.get('user'), 'usr');
    assert.match(body.get('message'), /backup/i);
    assert.doesNotMatch(readFileSync(join(dir, 'push.args'), 'utf8'), /tok|usr/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

const FILE_PUSH = { PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'file-tok', PUSHOVER_USER: 'file-usr' };
const STORE_PUSH = { PUSHOVER_ENABLED: true, PUSHOVER_TOKEN: 'store-tok&1', PUSHOVER_USER: 'store-usr' };

// A Go store at <dir>/ms.db in WAL mode, as the api keeps it. Returns the open connection; the watchdog reads the file
// with the real sqlite3.
const pushStore = (dir, values) => {
  const db = new DatabaseSync(join(dir, 'ms.db'));
  db.exec('PRAGMA journal_mode = WAL; CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, revision INTEGER NOT NULL)');
  const insert = db.prepare('INSERT INTO settings VALUES (?, ?, 1)');
  for (const [k, v] of Object.entries({ port: 8787, ...values })) insert.run(k, JSON.stringify(v));
  return db;
};

// Runs one failing backup check with Pushover on in the settings file. Returns the pushed token and user (null: no push)
// and stderr, after it checks that no token or user key reached the curl, jq or sqlite3 arguments, stdout or stderr.
const pushedFrom = (dir, { run, notes }) => {
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ backupDir: join(dir, 'backups'), ...FILE_PUSH }));
  const r = run(1000);
  assert.equal(r.status, 0, r.stderr);
  assert.equal(notes().length, 1);
  const pushed = existsSync(join(dir, 'push.body'));
  const toolArgs = readFileSync(join(dir, 'tool.args'), 'utf8');
  assert.match(toolArgs, /^jq /m);
  if (!r.stderr) assert.match(toolArgs, /^sqlite3 /m); // no warning: the store was read
  // the full values, because the random scratch folder name in the arguments could hold "-tok"
  assert.doesNotMatch(r.stdout + r.stderr + toolArgs + (pushed ? readFileSync(join(dir, 'push.args'), 'utf8') : ''), /(file|store|open)-(tok|usr)/);
  if (!pushed) return { push: null, stderr: r.stderr };
  const body = new URLSearchParams(readFileSync(join(dir, 'push.body'), 'utf8'));
  return { push: [body.get('token'), body.get('user')], stderr: r.stderr };
};

test('watchdog takes the Pushover values from a readable Go store alone, also when they are off or absent there, and changes no row', () => {
  const cases = [
    ['on', STORE_PUSH, ['store-tok&1', 'store-usr']],
    ['off', { ...STORE_PUSH, PUSHOVER_ENABLED: '0' }, null],
    ['no Pushover rows', {}, null],
  ];
  for (const [name, values, want] of cases) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
    try {
      const fixture = watchdogFixture(dir);
      const rows = (db) => db.prepare('SELECT * FROM settings ORDER BY key').all();
      const db = pushStore(dir, values);
      const before = rows(db);
      db.close();
      assert.equal(existsSync(join(dir, 'ms.db-wal')), false, 'the store is closed cleanly');
      assert.deepEqual(pushedFrom(dir, fixture), { push: want, stderr: '' }, name);
      const after = new DatabaseSync(join(dir, 'ms.db'));
      try { assert.deepEqual(rows(after), before, name); } finally { after.close(); }
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('watchdog reads the committed Pushover values while another connection holds a write transaction on the Go store', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  let db;
  try {
    const fixture = watchdogFixture(dir);
    db = pushStore(dir, STORE_PUSH);
    db.exec(`BEGIN IMMEDIATE; UPDATE settings SET value = '"open-tok"' WHERE key = 'PUSHOVER_TOKEN'`);
    assert.deepEqual(pushedFrom(dir, fixture), { push: ['store-tok&1', 'store-usr'], stderr: '' });
  } finally {
    db?.close();
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog warns and uses the settings file when the Go store cannot be read, and does not create a missing store', () => {
  const store = (dir) => join(dir, 'ms.db');
  const cases = {
    missing: () => {},
    unreadable: (dir) => { pushStore(dir, STORE_PUSH).close(); chmodSync(store(dir), 0o000); },
    garbage: (dir) => writeFileSync(store(dir), 'not a database '.repeat(100)),
    'no settings table': (dir) => writeFileSync(store(dir), ''),
    'bad JSON value': (dir) => {
      const db = pushStore(dir, STORE_PUSH);
      db.exec(`UPDATE settings SET value = '{store-tok' WHERE key = 'PUSHOVER_TOKEN'`);
      db.close();
    },
    'no working sqlite3': (dir) => {
      pushStore(dir, STORE_PUSH).close();
      writeFileSync(join(dir, 'bin', 'sqlite3'), '#!/bin/sh\nexit 127\n', { mode: 0o755 });
    },
  };
  for (const [name, prepare] of Object.entries(cases)) {
    const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
    try {
      const fixture = watchdogFixture(dir);
      prepare(dir);
      const { push, stderr } = pushedFrom(dir, fixture);
      assert.deepEqual(push, ['file-tok', 'file-usr'], name);
      assert.match(stderr, /^warning: [^\n]*Go store[^\n]*\n$/, name);
      if (name === 'missing') assert.equal(existsSync(store(dir)), false);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('watchdog still sends the backup, health and pipeline notifications when the Go store and the settings file are both bad', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { run, notes } = watchdogFixture(dir);
    writeFileSync(join(dir, 'ms.db'), 'not a database '.repeat(100));
    writeFileSync(join(dir, 'settings.json'), '{not json');
    for (const [t, health] of [[1000, 7], [1600, 7], [1900, 0], [2500, 0]]) {
      const r = run(t, health, degraded('worker_missing'));
      assert.equal(r.status, 0, r.stderr);
    }
    assert.equal(notes().length, 4);
    for (const [i, want] of [/No backup/, /health check has failed/, /health check passes/, /Pipeline degraded: worker_missing/].entries()) assert.match(notes()[i], want);
    assert.equal(existsSync(join(dir, 'push.body')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

const degraded = (...names) => JSON.stringify({ ok: true, degraded: names.map((name) => ({ name, detail: `${name} detail` })) });

test('watchdog sends one degraded notification per condition after 10 minutes, no repeat, and one recovery', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    for (const t of [1000, 1300]) assert.equal(run(t, 0, degraded('engine_unreachable')).status, 0);
    assert.deepEqual(notes(), []);
    // a second condition starts while the first holds
    assert.equal(run(1600, 0, degraded('engine_unreachable', 'worker_missing')).status, 0);
    assert.deepEqual(notes(), ['Pipeline degraded: engine_unreachable (engine_unreachable detail)']);
    assert.equal(run(1900, 0, degraded('engine_unreachable', 'worker_missing')).status, 0);
    assert.equal(notes().length, 1);
    assert.equal(run(2200, 0, degraded('engine_unreachable', 'worker_missing')).status, 0);
    assert.deepEqual(notes().slice(1), ['Pipeline degraded: worker_missing (worker_missing detail)']);
    assert.equal(run(2500, 0, degraded('worker_missing')).status, 0);
    assert.deepEqual(notes().slice(2), ['Pipeline recovered: engine_unreachable']);
    for (const t of [2800, 3100]) assert.equal(run(t).status, 0);
    assert.deepEqual(notes().slice(3), ['Pipeline recovered: worker_missing']);
    assert.deepEqual(readdirSync(join(dir, 'state')).filter((f) => f.startsWith('cond-')), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog keeps the condition state while the API is down or answers 2xx without a degraded array', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    for (const t of [1000, 1300, 1600]) assert.equal(run(t, 0, degraded('engine_unreachable')).status, 0);
    assert.equal(notes().length, 1);
    const cond = join(dir, 'state', 'cond-engine_unreachable');
    const before = readFileSync(cond, 'utf8');
    for (const [health, body] of [[7, ''], [0, '{"ok":true}'], [0, '{"ok":true,"degraded":null}'], [0, '<html>old binary</html>']]) {
      const r = run(1700, health, body);
      assert.equal(r.status, 0, `${body}: ${r.stderr}`);
      assert.equal(notes().length, 1, body);
      assert.equal(readFileSync(cond, 'utf8'), before, body);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('watchdog ignores an invalid condition name and a leftover .tmp state file', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    const { marker, run, notes } = watchdogFixture(dir);
    marker(1);
    mkdirSync(join(dir, 'state'));
    writeFileSync(join(dir, 'state', 'cond-engine_unreachable.tmp'), '1000 1\n');
    // an empty or null name whose detail looks like a valid name must not become that condition
    const blank = JSON.stringify({ ok: true, degraded: [{ name: '', detail: 'worker_missing' }, { name: null, detail: 'engine_unreachable' }] });
    for (const t of [1000, 1300, 1600, 1900]) {
      for (const body of [degraded('../x', 'Bad', 'a'.repeat(41), ''), blank]) {
        const r = run(t, 0, body);
        assert.equal(r.status, 0, r.stderr);
      }
    }
    assert.deepEqual(notes(), []);
    assert.deepEqual(readdirSync(join(dir, 'state')).filter((f) => f.startsWith('cond-')), ['cond-engine_unreachable.tmp']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// backup.sh writes the folder name and marker that watchdog.sh looks for; a change on one side alone fails here.
test('watchdog finds the folder a real backup run writes and sends no notification', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-watchdog-'));
  try {
    mkdirSync(join(dir, 'b'));
    const { run: backup } = backupFixture(join(dir, 'b'));
    const { run, notes } = watchdogFixture(dir);
    const r = backup('backup "$BACKUPS"', { BACKUPS: join(dir, 'backups') });
    assert.equal(r.status, 0, r.stderr);
    const w = run(1000);
    assert.equal(w.status, 0, w.stderr);
    assert.deepEqual(notes(), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
