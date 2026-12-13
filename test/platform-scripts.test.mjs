import { test, after } from 'node:test';
import assert from 'node:assert/strict';
import { execFile, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, existsSync, rmSync, statSync, realpathSync, symlinkSync, utimesSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { DatabaseSync } from 'node:sqlite';
import { gunzipSync } from 'node:zlib';

// dev.sh keeps the shared development database password under $XDG_CONFIG_HOME, so no test touches the real one.
// Each test that reaches dev_db_password also sets its own scratch XDG_CONFIG_HOME, so no test sees another's password.
process.env.XDG_CONFIG_HOME = mkdtempSync(join(tmpdir(), 'ms-xdg-'));
after(() => rmSync(process.env.XDG_CONFIG_HOME, { recursive: true, force: true }));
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

// Runs backup.sh against a scratch dir with stand-in docker, pg_dump, pg_restore and sqlite3 first on PATH.
test('backup marks a folder only after the dump verifies, a failing run leaves no folder, and restore needs the marker', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-backup-'));
  try {
    const bin = join(dir, 'bin'), dest = join(dir, 'dest');
    mkdirSync(bin);
    const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
    // docker exec [-i] <container> <cmd...> runs the stand-in command
    stub('docker', 'shift; [ "$1" = -i ] && shift; shift; exec "$@"');
    stub('pg_dump', 'echo dump');
    stub('pg_restore', 'if [ "$1" = --list ]; then [ -z "$STUB_BAD_DUMP" ]; else echo "$@" >>"$STUB_LOG"; fi');
    stub('sqlite3', 'exit 0');
    // STUB_DATE pins the folder timestamp, so a second run in the same second can be staged
    stub('date', 'if [ -n "$STUB_DATE" ] && [ "$1" = +%Y%m%d-%H%M%S ]; then echo "$STUB_DATE"; else exec /bin/date "$@"; fi');
    const env = { PATH: `${bin}:${process.env.PATH}`, STUB_LOG: join(dir, 'log') };
    // the manual path creates the root first, as the dispatch does
    const backup = (extra = {}) => sh(`source platform/scripts/backup.sh; MAIN="$DIR"; mkdir -p "$DIR/dest"; backup "$DIR/dest"`, { ...env, DIR: dir, ...extra });

    let r = backup();
    assert.equal(r.status, 0, r.stderr);
    const [folder] = readdirSync(dest);
    assert.ok(existsSync(join(dest, folder, '.ms-backup')));
    assert.ok(existsSync(join(dest, folder, 'console.pgdump')));

    rmSync(dest, { recursive: true });
    r = backup({ STUB_BAD_DUMP: '1' });
    assert.notEqual(r.status, 0);
    assert.deepEqual(readdirSync(dest), []);

    // another run already writes 20260101-000000: this run fails and leaves that folder as it is
    mkdirSync(join(dest, '20260101-000000'));
    writeFileSync(join(dest, '20260101-000000', 'console.pgdump'), 'other run');
    r = backup({ STUB_DATE: '20260101-000000', STUB_BAD_DUMP: '1' });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /already exists/);
    assert.deepEqual(readdirSync(join(dest, '20260101-000000')), ['console.pgdump']);
    assert.equal(readFileSync(join(dest, '20260101-000000', 'console.pgdump'), 'utf8'), 'other run');
    rmSync(join(dest, '20260101-000000'), { recursive: true });

    const restore = (d) => sh(`source platform/scripts/backup.sh; echo restore | restore "${d}"`, env);
    const unmarked = join(dir, 'unmarked');
    mkdirSync(unmarked);
    writeFileSync(join(unmarked, 'console.pgdump'), 'x');
    r = restore(unmarked);
    assert.notEqual(r.status, 0);
    assert.equal(existsSync(env.STUB_LOG), false);

    writeFileSync(join(unmarked, '.ms-backup'), '');
    r = restore(unmarked);
    assert.equal(r.status, 0, r.stderr);
    assert.match(readFileSync(env.STUB_LOG, 'utf8'), /--single-transaction/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Runs a copy of smoke.sh in a scratch tree with stand-in curl and docker first on PATH. No real service is contacted.
test('smoke.sh switches the private smoke agent off and deletes its shadow position on exit, also when a step fails', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-smoke-'));
  try {
    const bin = join(dir, 'bin'), scripts = join(dir, 'scripts');
    mkdirSync(bin); mkdirSync(scripts); mkdirSync(join(dir, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(dir, '.dev', 'dev', 'env'), 'MS_DEV_DB_PASSWORD=pw\nMS_INGEST_TOKEN=tok\nMS_DATABASE_URL=postgres://ms_dev:pw@127.0.0.1:5544/ms_dev\n');
    writeFileSync(join(scripts, 'smoke.sh'), readFileSync('platform/scripts/smoke.sh'));
    const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
    // the health check passes, the agent registers, and the demo proposal comes back invalid, so the run ends through fail()
    stub('curl', 'echo "$*" | tr "\\n" " " >>"$STUB_CURL"; echo >>"$STUB_CURL"; case "$*" in *"/agents"*) ;; *"/health"*) echo \'{"ok":true,"stats":{"workers":[{"online":true}]}}\';; *"-XPOST"*"/runs"*) echo \'{"runs":[{"runId":"r1"}]}\';; *"/runs/r1"*) echo \'{"run":{"status":"succeeded","validation":{"valid":false}}}\';; esac; exit 0');
    stub('docker', 'echo "$*" >>"$STUB_DOCKER"; cat >>"$STUB_DOCKER"');
    const env = { PATH: `${bin}:${process.env.PATH}`, STUB_CURL: join(dir, 'curl.log'), STUB_DOCKER: join(dir, 'docker.log') };
    const r = spawnSync('bash', [join(scripts, 'smoke.sh')], { env: { ...process.env, ...env }, encoding: 'utf8' });
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /FAIL: demo proposal invalid/);
    const curls = readFileSync(env.STUB_CURL, 'utf8').trim().split('\n');
    const posts = curls.filter((l) => l.includes('/agents'));
    assert.equal(posts.length, 2, 'registered once, switched off once');
    assert.match(posts[0], /"enabled":true/);
    assert.match(posts[1], /"id":"smoke-mock"[\s\S]*"enabled":false/);
    const docker = readFileSync(env.STUB_DOCKER, 'utf8');
    assert.match(docker, /DELETE FROM shadow_positions WHERE agent_id='smoke-mock' AND instrument='SMOKE\/TEST'/);
    // by default the smoke run targets the development stack: its API port and its database, never the live ms
    assert.ok(curls.every((l) => !l.includes(':8080')), 'no call reaches the live API');
    assert.match(curls.find((l) => l.includes('/agents')), /127\.0\.0\.1:8081\/api\/v1\/agents/);
    assert.match(docker, /psql -q -U ms -d ms_dev\n/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch main checkout with data/, a backup root, and stand-in docker, pg_dump, pg_restore, sqlite3, launchctl
// and lsof. The stand-in launchctl logs each call with the candles.db content at that moment, so the order of stop,
// copy and start is visible. The engine job counts as loaded while the STUB_LOADED file exists. The stand-in sqlite3
// reports the file named in STUB_CORRUPT as damaged, and the stand-in lsof reports a holder for STUB_HELD.
const backupFixture = (dir) => {
  const bin = join(dir, 'bin'), main = join(dir, 'main'), data = join(main, 'data');
  mkdirSync(bin); mkdirSync(data, { recursive: true });
  const stub = (name, body) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  stub('docker', 'shift; [ "$1" = -i ] && shift; shift; exec "$@"');
  stub('pg_dump', 'echo dump');
  stub('pg_restore', 'exit 0');
  // STUB_BACKUP_RM: the rollback .backup also removes that folder, like a prune landing during the rollback copy
  stub('sqlite3', `[ "$1" = -cmd ] && shift 2; case "$2" in .backup*) cp "$1" "$(echo "$2" | sed "s/^.backup '//; s/'$//")"; rm -rf "\${STUB_BACKUP_RM:-/nonexistent-ms-stub}" ;; pragma*) if [ "$1" = "$STUB_CORRUPT" ]; then echo corrupt; else echo ok; fi ;; esac`);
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
  stub('lsof', 'case "$*" in *"$STUB_HELD"*) [ -n "$STUB_HELD" ] && echo 4242 && exit 0 ;; esac; exit 1');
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
  const { data, run } = backupFixture(dir);
  const root = join(dir, 'backup copies'), reads = join(dir, 'reads');
  mkdirSync(root);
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
  writeFileSync(join(dir, 'bin', 'pg_restore'), '#!/bin/sh\nexit 1\n');
  const r = invoke('backup "$ROOT"');
  assert.equal(r.status, 1);
  assert.match(r.stderr, /dump is not readable/);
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

test('scheduled backup writes a marked folder into backupDir and refuses an unset, relative, in-checkout, missing or unwritable target', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-scheduled-'));
  try {
    const { main, data, run } = backupFixture(dir);
    const settings = (backupDir) => writeFileSync(join(data, 'settings.json'), JSON.stringify(backupDir ? { backupDir } : { a: 1 }));
    // accepted: a root on another disk (like /Volumes/Backup/ms), one whose name has a space (like /Volumes/Backup SSD/ms)
    // and a root beside the checkout (like /Users/me/Backups/ms)
    const target = join(dir, 'target'), spaced = join(dir, 'Backup SSD', 'ms'), beside = join(dir, 'Backups', 'ms');
    mkdirSync(target); mkdirSync(spaced, { recursive: true }); mkdirSync(beside, { recursive: true });
    for (const root of [target, spaced, beside]) {
      settings(root);
      const r = run('scheduled');
      assert.equal(r.status, 0, `${root}: ${r.stderr}`);
      const [folder] = readdirSync(root);
      assert.deepEqual(readdirSync(join(root, folder)).sort(), ['.ms-backup', 'candles.db', 'console.pgdump', 'settings.json', 'signals.db']);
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
      const r = run('scheduled');
      assert.equal(r.status, 1, `${value}: ${r.stdout}`);
      assert.match(r.stderr, reason);
    }
    // a settings file that is not valid JSON, or no settings file, names that cause instead of an unset key
    writeFileSync(join(data, 'settings.json'), '{"backupDir": "/x",}');
    let r = run('scheduled');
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
    assert.deepEqual(readdirSync(main).sort(), ['data', 'tmp']);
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
    assert.deepEqual(readdirSync(join(dest, folder)).sort(), ['.ms-backup', 'candles.db', 'console.pgdump', 'signals.db']);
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
    writeFileSync(join(dir, 'bin', 'sqlite3'), `#!/bin/sh\necho "$*" >>"$STUB_SQLITE_LOG"\n[ "$1" = -cmd ] && shift 2; case "$2" in .backup*) cp "$1" "$(echo "$2" | sed "s/^.backup '//; s/'$//")" ;; pragma*) case "$1" in */ms.db) echo "\${STUB_MSDB_CHECK:-ok}" ;; *) echo ok ;; esac ;; esac\n`, { mode: 0o755 });
    const log = join(dir, 'sqlite.log');
    const root = join(dir, 'root');
    mkdirSync(root);
    const folderOf = (stdout) => stdout.match(/backup written to (\S+)/)[1];

    // without the file: the folder holds what it held before this change
    let r = run(`backup "${root}"`, { STUB_SQLITE_LOG: log });
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(readdirSync(folderOf(r.stdout)).sort(), ['.ms-backup', 'candles.db', 'console.pgdump', 'signals.db']);
    assert.doesNotMatch(readFileSync(log, 'utf8'), /ms\.db/);
    rmSync(root, { recursive: true }); mkdirSync(root);

    mkdirSync(join(main, 'platform', '.dev'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'ms.db'), 'console data');
    r = run(`backup "${root}"`, { STUB_SQLITE_LOG: log });
    assert.equal(r.status, 0, r.stderr);
    const folder = folderOf(r.stdout);
    assert.deepEqual(readdirSync(folder).sort(), ['.ms-backup', 'candles.db', 'console.pgdump', 'ms.db', 'signals.db']);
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
  stub(join(bin, 'curl'), 'echo "{\\"build\\":{\\"commit\\":\\"$STUB_SERVED\\"}}"');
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

// A scratch platform tree for `dev.sh up` with stand-in docker, go, pnpm and curl first on PATH. The built api and
// worker and the console record their address, API URL and database name and then stay up (at most 30 s) until
// stop() ends them, so up's post-start checks see them; the api logs the real api's listening line and the console
// next dev's ready line. No real service is contacted. `api` replaces the built api's script, `web` the console's
// and `curl` the curl stub.
const devUpFixture = (dir, { api, web, curl } = {}) => {
  const bin = join(dir, 'bin'), plat = join(dir, 'plat'), out = join(dir, 'services.log');
  for (const d of [bin, join(plat, 'scripts'), join(plat, 'web', 'node_modules')]) mkdirSync(d, { recursive: true });
  for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
  writeFileSync(join(dir, 'none.json'), '{}');
  const stub = (path, body) => writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  const stay = 'for _ in $(seq 1 30); do sleep 1; done';
  const svc = `echo "$(basename "$0")|$MS_API_ADDR|$MS_API_URL|\${MS_DATABASE_URL##*/}" >>"$STUB_OUT"; ${stay}`;
  stub(join(dir, 'svc'), svc);
  // the api also records its database path and its argument count, so a test sees the path arrive as an env var only
  stub(join(dir, 'api'), api ?? `echo 'level=INFO msg="control plane listening"'; echo "$MS_DB_PATH|$#" >"$STUB_API_DB"; ${svc}`);
  stub(join(bin, 'go'), 'while [ "$1" != -o ]; do shift; done; mkdir -p "$2"; cp "$STUB_API" "$2/api"; cp "$STUB_SVC" "$2/worker"');
  // the last field holds every secret the console must not inherit, so it is empty for the web line
  stub(join(bin, 'pnpm'), web ?? `echo ' ✓ Ready in 1s'; echo "web|$MS_API_ADDR|$MS_API_URL|\${MS_DATABASE_URL##*/}|\${MS_DEV_DB_PASSWORD:-}\${MS_WORKER_TOKEN:-}\${MS_INGEST_TOKEN:-}" >>"$STUB_OUT"; ${stay}`);
  // by default a port answers only after the stubbed service on it started, so the preflight sees free ports
  stub(join(bin, 'curl'), curl ?? 'echo "$*" >>"$STUB_CURL"; case "$*" in *:8081/*) grep -q "^api|" "$STUB_OUT" 2>/dev/null ;; *:3000/*) grep -q "^web|" "$STUB_OUT" 2>/dev/null ;; esac');
  // Postgres reports running, so `compose up` must not run; psql stdin (the role SQL) goes to the log
  stub(join(bin, 'docker'), 'echo "$*" >>"$STUB_DOCKER"; case "$*" in *"ps --status"*) echo postgres ;; *"psql -q"*) cat >>"$STUB_DOCKER" ;; esac');
  const run = join(plat, '.dev', 'dev');
  const env = { PATH: `${bin}:${process.env.PATH}`, STUB_OUT: out, STUB_SVC: join(dir, 'svc'), STUB_API: join(dir, 'api'), STUB_CURL: join(dir, 'curl.log'),
    STUB_DOCKER: join(dir, 'docker.log'), STUB_API_PID: join(run, 'api.pid'), STUB_WEB_PID: join(run, 'web.pid'),
    STUB_API_DB: join(dir, 'api-db.log'), MS_DB_PATH: '', MS_RUN_DIR: '', MS_API_ADDR: '', MS_API_URL: '', MS_SETTINGS: join(dir, 'none.json'), MS_ENGINE_URL: 'http://engine.invalid', XDG_CONFIG_HOME: join(dir, 'xdg') };
  const up = () => spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'up'], { env: { ...process.env, ...env }, encoding: 'utf8' });
  const stop = () => {
    for (const p of ['api', 'worker', 'web']) {
      try { process.kill(Number(readFileSync(join(run, `${p}.pid`), 'utf8'))); } catch { /* not started or already gone */ }
    }
  };
  return { bin, plat, out, env, up, stop };
};

test('dev.sh up runs the development stack: run directory .dev/dev, role and database ms_dev, API 8081, console 3000; a rerun with that stack up does not refuse', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devstack-'));
  const { plat, out, env, up, stop } = devUpFixture(dir);
  try {
    const r = up();
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stdout, /Control plane: {2}http:\/\/127\.0\.0\.1:8081\/api\/v1\/health/);
    assert.match(r.stdout, /Database: {7}ms_dev\n/);
    // the services start detached; give them a moment to write their line
    for (let i = 0; i < 50 && !(existsSync(out) && readFileSync(out, 'utf8').trim().split('\n').length >= 3); i++) Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 100);
    assert.deepEqual(readFileSync(out, 'utf8').trim().split('\n').sort(), [
      'api|127.0.0.1:8081|http://127.0.0.1:8081|ms_dev',
      'web|127.0.0.1:8081|http://127.0.0.1:8081||',
      'worker|127.0.0.1:8081|http://127.0.0.1:8081|ms_dev',
    ]);
    // the SQLite path reaches the api as an env var, never as an argument
    assert.equal(readFileSync(env.STUB_API_DB, 'utf8'), `${join(plat, '.dev', 'dev', 'ms.db')}|0\n`);
    const curls = readFileSync(env.STUB_CURL, 'utf8');
    assert.match(curls, /http:\/\/127\.0\.0\.1:8081\/api\/v1\/health/);
    assert.match(curls, /http:\/\/127\.0\.0\.1:3000\/api\/v1\/health/);
    assert.doesNotMatch(curls, /:8080|:3737/);
    const docker = readFileSync(env.STUB_DOCKER, 'utf8');
    assert.match(docker, /pg_advisory_lock[\s\S]*CREATE ROLE ms_dev LOGIN/);
    assert.match(docker, /ALTER ROLE ms_dev PASSWORD '[0-9a-f]{48}'/);
    assert.match(docker, /'CREATE DATABASE ms_dev OWNER ms_dev' WHERE NOT EXISTS .*\\gexec\n/);
    assert.match(docker, /'CREATE DATABASE ms_dev_test OWNER ms_dev' WHERE NOT EXISTS .*\\gexec\n/);
    assert.doesNotMatch(docker, /ALTER ROLE ms PASSWORD|compose up/);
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
    assert.equal(existsSync(env.STUB_DOCKER), false);
    assert.equal(readFileSync(join(run, 'api.pid'), 'utf8'), '4242\n');
    // the refused run leaves the other run's lock in place
    assert.ok(existsSync(lock));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Another checkout's stack already answers on a shared port: curl answers before this checkout starts anything.
test('dev.sh up refuses when another checkout serves port 8081 or 3000 and builds nothing and sets no role password', () => {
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
      stub('docker', 'echo "docker $*" >>"$STUB_LOG"; cat >>"$STUB_LOG"');
      const env = { PATH: `${bin}:${process.env.PATH}`, STUB_LOG: log, MS_RUN_DIR: '', MS_API_ADDR: '', MS_API_URL: '', XDG_CONFIG_HOME: join(dir, 'xdg') };
      const r = spawnSync('bash', [join(plat, 'scripts', 'dev.sh'), 'up'], { env: { ...process.env, ...env }, encoding: 'utf8' });
      assert.notEqual(r.status, 0);
      assert.match(r.stderr, message);
      const calls = existsSync(log) ? readFileSync(log, 'utf8') : '';
      assert.doesNotMatch(calls, /go build|ALTER ROLE ms_dev/);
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

// Postgres reports stopped. The stand-in docker logs every call and the psql stdin; `ps -a -q` reports a container
// only when STUB_CONTAINER is set.
const devDbStopped = (container) => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devdb-'));
  const bin = join(dir, 'bin'), plat = join(dir, 'plat'), log = join(dir, 'docker.log');
  for (const d of [bin, join(plat, 'scripts')]) mkdirSync(d, { recursive: true });
  for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
  writeFileSync(join(bin, 'docker'), '#!/bin/sh\necho "$*" >>"$STUB_DOCKER"; case "$*" in *"ps -a -q"*) echo "$STUB_CONTAINER" ;; *"psql -q"*) cat >>"$STUB_DOCKER" ;; esac\n', { mode: 0o755 });
  const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db', { PLAT: plat, MS_RUN_DIR: '', PATH: `${bin}:${process.env.PATH}`, STUB_DOCKER: log, STUB_CONTAINER: container, XDG_CONFIG_HOME: join(dir, 'xdg') });
  return { dir, plat, r, docker: existsSync(log) ? readFileSync(log, 'utf8') : '' };
};

test('dev_db starts a stopped Postgres container as it is and never touches the live role or env file', () => {
  const { dir, plat, r, docker } = devDbStopped('abc123');
  try {
    assert.equal(r.status, 0, r.stderr);
    assert.match(docker, /^compose start postgres$/m);
    assert.doesNotMatch(docker, /compose up|ALTER ROLE ms PASSWORD/);
    assert.match(docker, /ALTER ROLE ms_dev PASSWORD/);
    assert.equal(existsSync(join(plat, '.dev', 'env')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('dev_db with no Postgres container refuses and names scripts/dev.sh db', () => {
  const { dir, plat, r, docker } = devDbStopped('');
  try {
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /run scripts\/dev\.sh db from the live checkout/);
    assert.doesNotMatch(docker, /compose up|compose start|ALTER ROLE/);
    assert.equal(existsSync(join(plat, '.dev', 'env')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// A scratch git repo with the platform scripts committed, and a linked worktree of it. The stand-in docker logs every
// call and launchctl fails; DOCKER_HOST points nowhere, so even a missed stand-in could not reach a real Docker daemon. GIT_* variables
// from a calling hook would point git at the real repo, so they are dropped.
const liveCheckouts = (extraEnv = {}) => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'ms-livecheckout-')));
  const bin = join(dir, 'bin'), main = join(dir, 'main'), wt = join(dir, 'wt'), log = join(dir, 'docker.log');
  mkdirSync(bin); mkdirSync(join(main, 'platform', 'scripts'), { recursive: true });
  for (const f of ['dev.sh', 'api-origins.sh', 'main-root.sh', 'switch-launchd.sh']) writeFileSync(join(main, 'platform', 'scripts', f), readFileSync(join('platform/scripts', f)), { mode: 0o755 });
  writeFileSync(join(bin, 'docker'), '#!/bin/sh\necho "$*" >>"$STUB_DOCKER"; case "$*" in *"psql -q"*) cat >>"$STUB_DOCKER" ;; esac\n', { mode: 0o755 });
  writeFileSync(join(bin, 'launchctl'), '#!/bin/sh\necho "$*" >>"$STUB_LAUNCHCTL"; exit 1\n', { mode: 0o755 });
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('GIT_')));
  Object.assign(env, { PATH: `${bin}:${process.env.PATH}`, STUB_DOCKER: log, STUB_LAUNCHCTL: join(dir, 'launchctl.log'), DOCKER_HOST: 'unix:///nonexistent', MS_RUN_DIR: '', HOME: join(dir, 'home'), GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null' }, extraEnv);
  const git = (...a) => assert.equal(spawnSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', ...a], { cwd: main, env, encoding: 'utf8' }).status, 0);
  git('init', '-q'); git('add', '.'); git('commit', '-qm', 'x'); git('worktree', 'add', '-q', wt);
  const run = (checkout, ...args) => spawnSync('bash', [join(checkout, 'platform', 'scripts', args[0]), ...args.slice(1)], { env: { ...env, ...(args[0] === 'switch-launchd.sh' && { MS_ALLOW_LIVE_SWITCH: '1' }) }, encoding: 'utf8' });
  return { dir, main, wt, run, docker: () => (existsSync(log) ? readFileSync(log, 'utf8') : '') };
};

test('dev.sh db and run refuse in a worktree before they write a file or call docker, and name the main checkout', () => {
  const { dir, main, wt, run, docker } = liveCheckouts();
  try {
    for (const args of [['dev.sh', 'db'], ['dev.sh', 'run', 'api']]) {
      const r = run(wt, ...args);
      assert.notEqual(r.status, 0);
      assert.ok(r.stderr.includes(`runs only in the main checkout ${main}`), r.stderr);
    }
    assert.equal(docker(), '');
    assert.equal(existsSync(join(wt, 'platform', '.dev')), false);
    const s = run(wt, 'switch-launchd.sh', 'up', '-y');
    assert.notEqual(s.status, 0);
    assert.ok(s.stderr.includes(`up runs only in the main checkout ${main}`), s.stderr);
    assert.equal(existsSync(join(dir, 'home')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('dev.sh db in the main checkout writes the live env file and sets the role ms password as before', () => {
  const { dir, main, run, docker } = liveCheckouts();
  try {
    const r = run(main, 'dev.sh', 'db');
    assert.equal(r.status, 0, r.stderr);
    const pw = readFileSync(join(main, 'platform', '.dev', 'env'), 'utf8').match(/^MS_DB_PASSWORD=(\w+)$/m)[1];
    assert.match(docker(), /^compose up -d postgres$/m);
    assert.ok(docker().includes(`ALTER ROLE ms PASSWORD '${pw}';`));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// KeepAlive runs this line with a prebuilt api that may predate the SQLite path, so the path must arrive as an env var
// only: an argument would reach an old binary as a database URL.
test('dev.sh run api in the main checkout passes the live SQLite path as MS_DB_PATH and no argument, and calls no docker', () => {
  const { dir, main, run, docker } = liveCheckouts();
  try {
    const record = join(dir, 'api-db.log');
    mkdirSync(join(main, 'platform', '.dev', 'bin'), { recursive: true });
    writeFileSync(join(main, 'platform', '.dev', 'bin', 'api'), `#!/bin/sh\necho "$MS_DB_PATH|$#" >'${record}'\n`, { mode: 0o755 });
    const r = run(main, 'dev.sh', 'run', 'api');
    assert.equal(r.status, 0, r.stderr);
    assert.equal(readFileSync(record, 'utf8'), `${join(main, 'platform', '.dev', 'ms.db')}|0\n`);
    assert.equal(docker(), '');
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
      assert.notEqual(r.status, 0); // the scratch main checkout has no SQLite file, so up stops at the next check
      assert.ok(!r.stderr.includes('runs only in the main checkout'), r.stderr);
      assert.match(r.stderr, /copy the live data first: stop the api and worker, load MS_DATABASE_URL from the platform env file, then run go run \.\/cmd\/pg2sqlite -to \.dev\/ms\.db from platform\//);
      assert.ok(!r.stderr.includes('<postgres url>'), r.stderr);
    }
    const w = run(wt, 'switch-launchd.sh', 'up', '-y');
    assert.ok(w.stderr.includes(`up runs only in the main checkout ${main}`), w.stderr);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('switch-launchd.sh up refuses until the live SQLite file holds agents, and calls no docker or launchctl and writes no plist', () => {
  const { dir, main, run, docker } = liveCheckouts();
  try {
    const dbFile = join(main, 'platform', '.dev', 'ms.db');
    const sqlite = (sql) => assert.equal(spawnSync('sqlite3', [dbFile, sql], { encoding: 'utf8' }).status, 0);
    const up = () => run(main, 'switch-launchd.sh', 'up', '-y');
    // no file, and a file without agents: refused before status or any change
    let r = up();
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /copy the live data first: stop the api and worker, load MS_DATABASE_URL from the platform env file, then run go run \.\/cmd\/pg2sqlite -to \.dev\/ms\.db from platform\//);
    assert.equal(existsSync(dbFile), false, 'the check must not create the file');
    mkdirSync(join(main, 'platform', '.dev'));
    sqlite('CREATE TABLE agents (id TEXT)');
    r = up();
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /copy the live data first: stop the api and worker, load MS_DATABASE_URL from the platform env file, then run go run \.\/cmd\/pg2sqlite -to \.dev\/ms\.db from platform\//);
    assert.equal(docker(), '');
    assert.equal(existsSync(join(dir, 'launchctl.log')), false);
    assert.equal(existsSync(join(dir, 'home')), false);
    // with an agent the check passes, and up stops at the next check: the scratch HOME has no server plist
    sqlite(`INSERT INTO agents VALUES ('a1')`);
    r = up();
    assert.notEqual(r.status, 0);
    assert.doesNotMatch(r.stderr, /copy the live data first/);
    assert.match(r.stderr, /jq is required|plist found/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// sqlite3 finds the home directory through the password database before $HOME, so the rc file also goes into
// $XDG_CONFIG_HOME/sqlite3/sqliterc, which sqlite3 3.44 and later read first; without -init the guard would see
// "count(*)" headers there.
test('switch-launchd.sh up accepts a SQLite file with agents when the owner\'s ~/.sqliterc turns headers on', () => {
  const xdg = mkdtempSync(join(tmpdir(), 'ms-sqliterc-'));
  const { dir, main, run } = liveCheckouts({ XDG_CONFIG_HOME: xdg });
  try {
    mkdirSync(join(main, 'platform', '.dev'));
    const db = new DatabaseSync(join(main, 'platform', '.dev', 'ms.db'));
    db.exec(`CREATE TABLE agents (id TEXT); INSERT INTO agents VALUES ('a1')`);
    db.close();
    const rc = '.headers on\n.mode column\n';
    mkdirSync(join(dir, 'home'));
    writeFileSync(join(dir, 'home', '.sqliterc'), rc);
    mkdirSync(join(xdg, 'sqlite3'));
    writeFileSync(join(xdg, 'sqlite3', 'sqliterc'), rc);
    // the rc file must reach a plain sqlite3 call, or the guard assertion below proves nothing
    const plain = spawnSync('sqlite3', [join(main, 'platform', '.dev', 'ms.db'), 'SELECT count(*) FROM agents'],
      { env: { ...process.env, HOME: join(dir, 'home'), XDG_CONFIG_HOME: xdg }, encoding: 'utf8' });
    assert.notEqual(plain.stdout.trim(), '1');
    const r = run(main, 'switch-launchd.sh', 'up', '-y');
    assert.notEqual(r.status, 0); // the scratch HOME has no server plist, so up stops at the next check
    assert.doesNotMatch(r.stderr, /copy the live data first/);
    assert.match(r.stderr, /jq is required|plist found/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
    rmSync(xdg, { recursive: true, force: true });
  }
});

test('dev.sh db and run in the main checkout refuse and name the git failure when git fails, and call no docker', () => {
  const { dir, main, run, docker } = liveCheckouts();
  try {
    writeFileSync(join(dir, 'bin', 'git'), '#!/bin/sh\necho "fatal: stub git" >&2\nexit 1\n', { mode: 0o755 });
    for (const args of [['dev.sh', 'db'], ['dev.sh', 'run', 'api']]) {
      const r = run(main, ...args);
      assert.notEqual(r.status, 0);
      assert.ok(r.stderr.includes('cannot find the main checkout: git rev-parse failed'), r.stderr);
    }
    assert.equal(docker(), '');
    assert.equal(existsSync(join(main, 'platform', '.dev')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Several scratch checkouts share one scratch $XDG_CONFIG_HOME and one stand-in docker: Postgres reports running and
// the psql stdin goes to the log.
const checkouts = (n) => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devshare-'));
  const bin = join(dir, 'bin'), xdg = join(dir, 'xdg'), log = join(dir, 'docker.log');
  mkdirSync(bin); mkdirSync(xdg);
  writeFileSync(join(bin, 'docker'), '#!/bin/sh\necho "$*" >>"$STUB_DOCKER"; case "$*" in *"ps --status"*) echo postgres ;; *"psql -q"*) cat >>"$STUB_DOCKER" ;; esac\n', { mode: 0o755 });
  const plats = Array.from({ length: n }, (_, i) => {
    const plat = join(dir, `plat${i}`);
    mkdirSync(join(plat, 'scripts'), { recursive: true });
    for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
    return plat;
  });
  const env = { MS_RUN_DIR: '', PATH: `${bin}:${process.env.PATH}`, STUB_DOCKER: log, XDG_CONFIG_HOME: xdg };
  const read = (plat) => Object.fromEntries(readFileSync(join(plat, '.dev', 'dev', 'env'), 'utf8').trim().split('\n').map((l) => l.split(/=(.*)/s).slice(0, 2)));
  const passwords = () => [...readFileSync(log, 'utf8').matchAll(/ALTER ROLE ms_dev PASSWORD '(\w+)'/g)].map((m) => m[1]);
  return { dir, xdg, plats, env, read, passwords };
};

test('a second checkout running dev_db keeps the ms_dev password of the first, and an older env file gets the shared one', () => {
  const { dir, xdg, plats: [first, second, older], env, read, passwords } = checkouts(3);
  try {
    const a = 'a'.repeat(48), b = 'b'.repeat(48);
    const envFile = (pw) => `MS_WORKER_TOKEN=w\nMS_INGEST_TOKEN=i\nMS_DEV_DB_PASSWORD=${pw}\nMS_DATABASE_URL=postgres://ms_dev:${pw}@127.0.0.1:5544/ms_dev\nMS_TEST_DATABASE_URL=postgres://ms_dev:${pw}@127.0.0.1:5544/ms_dev_test\n`;
    // the first checkout was set up before the shared password existed; its password becomes the shared one
    mkdirSync(join(first, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(first, '.dev', 'dev', 'env'), envFile(a), { mode: 0o600 });
    mkdirSync(join(older, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(older, '.dev', 'dev', 'env'), envFile(b), { mode: 0o600 });
    for (const plat of [first, second, older]) {
      const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db', { ...env, PLAT: plat });
      assert.equal(r.status, 0, r.stderr);
    }
    assert.deepEqual(passwords(), [a, a, a]);
    assert.equal(readFileSync(join(xdg, 'market-signals', 'dev-db-password'), 'utf8').trim(), a);
    assert.equal(statSync(join(xdg, 'market-signals', 'dev-db-password')).mode & 0o777, 0o600);
    for (const plat of [first, second, older]) {
      const e = read(plat);
      assert.equal(e.MS_DEV_DB_PASSWORD, a);
      assert.equal(e.MS_DATABASE_URL, `postgres://ms_dev:${a}@127.0.0.1:5544/ms_dev`);
      assert.equal(e.MS_TEST_DATABASE_URL, `postgres://ms_dev:${a}@127.0.0.1:5544/ms_dev_test`);
      assert.equal(statSync(join(plat, '.dev', 'dev', 'env')).mode & 0o777, 0o600);
      assert.equal(existsSync(join(plat, '.dev', 'env')), false);
    }
    // the rewritten env file keeps its own tokens and holds each database line once
    assert.equal(readFileSync(join(older, '.dev', 'dev', 'env'), 'utf8'), envFile(a));
    assert.doesNotMatch(readFileSync(env.STUB_DOCKER, 'utf8'), /ALTER ROLE ms PASSWORD|compose up/);

    writeFileSync(join(xdg, 'market-signals', 'dev-db-password'), "x'; DROP ROLE ms; --\n");
    const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db', { ...env, PLAT: second });
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /does not hold a development database password/);
    assert.equal(read(second).MS_DEV_DB_PASSWORD, a);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('a malformed password in an older env file does not seed the shared file', () => {
  const { dir, xdg, plats: [plat], env, read, passwords } = checkouts(1);
  try {
    mkdirSync(join(plat, '.dev', 'dev'), { recursive: true });
    writeFileSync(join(plat, '.dev', 'dev', 'env'), 'MS_WORKER_TOKEN=w\nMS_INGEST_TOKEN=i\nMS_DEV_DB_PASSWORD=short\n', { mode: 0o600 });
    const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db', { ...env, PLAT: plat });
    assert.equal(r.status, 0, r.stderr);
    const shared = readFileSync(join(xdg, 'market-signals', 'dev-db-password'), 'utf8').trim();
    assert.match(shared, /^[0-9a-f]{48}$/);
    assert.equal(read(plat).MS_DEV_DB_PASSWORD, shared);
    assert.deepEqual(passwords(), [shared]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('a failed password generation dies before it writes or links a shared file', () => {
  const { dir, xdg, plats: [plat], env } = checkouts(1);
  try {
    // openssl that prints nothing and succeeds; load_env calls dev_db_password in a command substitution
    writeFileSync(join(dir, 'bin', 'openssl'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
    const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; load_env; echo loaded', { ...env, PLAT: plat });
    assert.notEqual(r.status, 0);
    assert.doesNotMatch(r.stdout, /loaded/);
    assert.match(r.stderr, /could not generate a development database password/);
    assert.equal(existsSync(join(xdg, 'market-signals', 'dev-db-password')), false);
    assert.deepEqual(existsSync(join(xdg, 'market-signals')) ? readdirSync(join(xdg, 'market-signals')) : [], []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('a failed link of the shared password file dies naming the file and leaves no shared file', () => {
  const { dir, xdg, plats: [plat], env } = checkouts(1);
  try {
    // an ln that always fails, as on a config filesystem without hard links
    writeFileSync(join(dir, 'bin', 'ln'), '#!/bin/sh\nexit 1\n', { mode: 0o755 });
    const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; load_env; echo loaded', { ...env, PLAT: plat });
    assert.notEqual(r.status, 0);
    assert.doesNotMatch(r.stdout, /loaded/);
    assert.match(r.stderr, /cannot create .*market-signals\/dev-db-password/);
    assert.doesNotMatch(r.stderr, /delete it and run again/);
    assert.deepEqual(readdirSync(join(xdg, 'market-signals')), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('dev_config_home uses an absolute XDG_CONFIG_HOME and falls back to ~/.config for an unset or relative one', () => {
  const home = (xdg) => sh('source platform/scripts/dev.sh; dev_config_home', { XDG_CONFIG_HOME: xdg, HOME: '/home/h', MS_RUN_DIR: tmpdir() }).stdout.trim();
  for (const form of ['/tmp/xdg', '/Users/u/.config']) assert.equal(home(form), form);
  for (const form of ['', '.config', 'relative/dir']) assert.equal(home(form), '/home/h/.config', form);
  // a relative value would resolve inside each checkout; the password file lands under HOME instead
  const { dir, plats: [plat], env } = checkouts(1);
  try {
    const r = sh('source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db', { ...env, PLAT: plat, XDG_CONFIG_HOME: '.config', HOME: join(dir, 'home') });
    assert.equal(r.status, 0, r.stderr);
    assert.match(readFileSync(join(dir, 'home', '.config', 'market-signals', 'dev-db-password'), 'utf8'), /^[0-9a-f]{48}\n$/);
    assert.equal(existsSync(join(plat, '.config')), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('two concurrent first runs of dev_db from two checkouts both succeed with one shared password', () => {
  const { dir, xdg, plats: [one, two], env, read, passwords } = checkouts(2);
  try {
    // a stand-in ln waits until both runs reach it, so both always pass the missing-file check before either links
    const realLn = spawnSync('sh', ['-c', 'command -v ln'], { encoding: 'utf8' }).stdout.trim();
    const sync = join(dir, 'sync');
    mkdirSync(sync);
    writeFileSync(join(dir, 'bin', 'ln'), `#!/bin/sh\ntouch "$STUB_SYNC/$$"\ni=0\nwhile [ "$(ls "$STUB_SYNC" | wc -l)" -lt 2 ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done\nexec ${realLn} "$@"\n`, { mode: 0o755 });
    const run = `bash -c 'source "$PLAT/scripts/dev.sh"; use_stack dev; dev_db'`;
    const r = sh(`PLAT="$ONE" ${run} & a=$!; PLAT="$TWO" ${run} & b=$!; wait $a && wait $b`, { ...env, ONE: one, TWO: two, STUB_SYNC: sync });
    assert.equal(readdirSync(sync).length, 2);
    assert.equal(r.status, 0, r.stderr);
    assert.equal(read(one).MS_DEV_DB_PASSWORD, read(two).MS_DEV_DB_PASSWORD);
    assert.deepEqual(passwords(), [read(one).MS_DEV_DB_PASSWORD, read(one).MS_DEV_DB_PASSWORD]);
    assert.deepEqual(readdirSync(join(xdg, 'market-signals')), ['dev-db-password']);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('the development env file has its own tokens and password, mode 600, and the live env file keeps database ms', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-devenv-'));
  try {
    const plat = join(dir, 'plat');
    mkdirSync(join(plat, 'scripts'), { recursive: true });
    for (const f of ['dev.sh', 'api-origins.sh']) writeFileSync(join(plat, 'scripts', f), readFileSync(join('platform/scripts', f)));
    const r = sh('source "$PLAT/scripts/dev.sh"; load_env; use_stack dev; load_env', { PLAT: plat, MS_RUN_DIR: '', XDG_CONFIG_HOME: join(dir, 'xdg') });
    assert.equal(r.status, 0, r.stderr);
    const read = (p) => Object.fromEntries(readFileSync(p, 'utf8').trim().split('\n').map((l) => l.split(/=(.*)/s).slice(0, 2)));
    const devFile = join(plat, '.dev', 'dev', 'env');
    const live = read(join(plat, '.dev', 'env')), dev = read(devFile);
    assert.equal(statSync(devFile).mode & 0o777, 0o600);
    assert.match(live.MS_DATABASE_URL, /^postgres:\/\/ms:[0-9a-f]{48}@127\.0\.0\.1:5544\/ms$/);
    assert.equal(dev.MS_DATABASE_URL, `postgres://ms_dev:${dev.MS_DEV_DB_PASSWORD}@127.0.0.1:5544/ms_dev`);
    assert.equal(dev.MS_TEST_DATABASE_URL, `postgres://ms_dev:${dev.MS_DEV_DB_PASSWORD}@127.0.0.1:5544/ms_dev_test`);
    assert.equal(dev.MS_DB_PASSWORD, undefined);
    assert.notEqual(dev.MS_DEV_DB_PASSWORD, live.MS_DB_PASSWORD);
    assert.notEqual(dev.MS_WORKER_TOKEN, live.MS_WORKER_TOKEN);
    assert.notEqual(dev.MS_INGEST_TOKEN, live.MS_INGEST_TOKEN);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// MS_RUN_DIR points both stacks at one scratch env file: each stack refuses the other stack's file and appends nothing.
test('load_env refuses an env file that holds the other stack database password and leaves it unchanged', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ms-envmix-'));
  try {
    const file = join(dir, 'env');
    for (const [stack, line, owner] of [['dev', 'MS_DB_PASSWORD=live', 'live'], ['live', 'MS_DEV_DB_PASSWORD=dev', 'development']]) {
      writeFileSync(file, `MS_WORKER_TOKEN=w\nMS_INGEST_TOKEN=i\n${line}\n`, { mode: 0o600 });
      const before = readFileSync(file, 'utf8');
      const r = sh(`source platform/scripts/dev.sh; use_stack ${stack}; load_env`, { MS_RUN_DIR: dir });
      assert.notEqual(r.status, 0, stack);
      assert.match(r.stderr, new RegExp(`belongs to the ${owner} stack`));
      assert.equal(readFileSync(file, 'utf8'), before);
    }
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

// Sources watchdog.sh with a scratch settings file, backupDir and state folder, a fixed clock, and stand-in curl and
// osascript first on PATH. curl prints STUB_BODY and exits STUB_HEALTH for the health URL; osascript logs each
// notification to notify.log.
const watchdogFixture = (dir) => {
  const bin = join(dir, 'bin'), backups = join(dir, 'backups');
  mkdirSync(bin); mkdirSync(backups);
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ backupDir: backups }));
  writeFileSync(join(bin, 'curl'), '#!/bin/sh\nfor a; do case "$a" in */api/v1/health) echo "$STUB_BODY"; exit "${STUB_HEALTH:-0}" ;; https://api.pushover.net/*) echo "$*" >"$DIR/push.args"; cat >"$DIR/push.body"; exit 0 ;; esac; done\necho "unexpected curl $*" >&2; exit 99\n', { mode: 0o755 });
  writeFileSync(join(bin, 'osascript'), '#!/bin/sh\nfor a; do last="$a"; done\necho "$last" >>"$DIR/notify.log"\n', { mode: 0o755 });
  const marker = (ageHours) => {
    const d = join(backups, `20261120-0330${String(ageHours).padStart(2, '0')}`);
    mkdirSync(d);
    writeFileSync(join(d, '.ms-backup'), '');
    const t = (Date.now() - ageHours * 3600e3) / 1000;
    utimesSync(join(d, '.ms-backup'), t, t);
  };
  const run = (t, health = 0, body = '{"ok":true,"degraded":[]}') => sh('source platform/scripts/watchdog.sh; SETTINGS="$DIR/settings.json"; STATE="$DIR/state"; now() { echo "$T"; }; run', {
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
