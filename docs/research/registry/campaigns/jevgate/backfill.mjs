// jevgate backfill: two live Jev predictions per past flip (the closed flip
// bar and the next stored bar), one JSON line per flip. The protocol is
// prereg.json next to this file. Reads the Node database read-only; appends
// to its output file, so a stopped run resumes where it stopped. Requires
// Python 3 on Unix for the advisory output lock.
//
// Record only: this file and analyze.mjs last run at commit
// 1b6155d917335aaaa3a85b4bff0b9010d20c1f2a, because they need the removed Node
// engine. There, this file also has the hash that prereg.json names.
//
//   node docs/research/registry/campaigns/jevgate/backfill.mjs [--pilot] [--db P] [--settings P] [--out P]
import { DatabaseSync } from 'node:sqlite';
import { spawnSync } from 'node:child_process';
import { appendFileSync, closeSync, fstatSync, mkdirSync, openSync, readFileSync, statSync } from 'node:fs';
import { parseArgs } from 'node:util';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { jevPredict } from '../../../../../scripts/jev.mjs';
import { FLIP_KIND_PREDICATE, granularityMs, readSettings } from '../../../../../scripts/supertrend.mjs';
import { isMain } from '../../../../../scripts/lib/cli.mjs';

const ROOT = fileURLToPath(new URL('../../../../../', import.meta.url));
export const FROM = '2026-07-22';
export const CUT = '2026-12-07T23:59Z';
export const SEED = 541;
const PILOT_SIZE = 300;
const MAX_ERRORS_IN_A_ROW = 20;

export const outPath = (pilot) => join(ROOT, 'tmp/research-export', pilot ? 'jevgate-pilot.jsonl' : 'jevgate-backfill.jsonl');

// The live prediction window (predictionCandles in scripts/signal-server.mjs).
export const windowSize = (g) => Math.max(400, Math.ceil((13 * 3600000) / granularityMs(g)));

export function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// 300 flips: every H1 flip, the rest split evenly over M15, M5 and M1 (each
// capped at its count; the remainder of a short stratum goes to the next).
export function pilotDraw(flips) {
  const rng = mulberry32(SEED);
  const draw = (g, n) => {
    const a = flips.filter((f) => f.granularity === g);
    for (let i = a.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1));
      [a[i], a[j]] = [a[j], a[i]];
    }
    return a.slice(0, Math.max(0, n));
  };
  const picked = draw('H1', Infinity);
  let rest = PILOT_SIZE - picked.length;
  for (const [g, share] of [['M15', 3], ['M5', 2], ['M1', 1]]) {
    const got = draw(g, Math.floor(rest / share));
    picked.push(...got);
    rest -= got.length;
  }
  const set = new Set(picked);
  return flips.filter((f) => set.has(f));
}

const isDone = (l) => Boolean(l.dataReason) || [l.flipCall, l.nextCall].every((c) => c && !c.error && c.action);

const callFields = (p, error = null) => ({
  action: p?.action ?? null, probabilities: p?.probabilities ?? null, confidence: p?.confidence ?? null,
  quality: p?.quality ?? null, trendConfirmed: p?.trendConfirmed ?? null, model: p?.model ?? null,
  latencyMs: p?.latencyMs ?? null, supertrend: p?.state?.supertrend ?? null, error,
});

export async function run({ db: dbPath, settings: settingsPath, out, pilot = false, fetchFn, predict = jevPredict, minIntervalMs = 500, now = Date.now(), log = () => {} }) {
  // the full run freezes the population and the outcome fields (oppTime, cutClose, open) at write time;
  // no_next_bar is final, so it waits until the next H1 bar after the cut (complete at 01:00Z) is stored
  const startAfter = Date.parse('2026-12-08T02:00Z');
  if (!pilot && now < startAfter) throw new Error(`the full run starts after the cut, at ${new Date(startAfter).toISOString()}; no call made`);
  const settings = readSettings(settingsPath);
  if (!String(settings.TYPESAFE_API_KEY ?? '').trim()) throw new Error(`TYPESAFE_API_KEY is empty in ${settingsPath}; no call made`);

  const stats = { flips: 0, skipped: 0, written: 0, calls: 0, errors: 0, dataReasons: {}, actions: {}, latencyMs: [] };
  let errorsInARow = 0;
  let lastCall = -Infinity;
  const ask = async (f, candles) => {
    const wait = lastCall + minIntervalMs - Date.now();
    if (wait > 0) await new Promise((r) => setTimeout(r, wait));
    lastCall = Date.now();
    stats.calls++;
    try {
      const p = await predict(settings, { instrument: f.instrument, granularity: f.granularity, candles }, { fetchFn });
      if (p.confidence !== null && !Number.isFinite(p.confidence)) throw new Error('invalid prediction confidence');
      errorsInARow = 0;
      stats.actions[p.action] = (stats.actions[p.action] ?? 0) + 1;
      stats.latencyMs.push(p.latencyMs);
      return callFields(p);
    } catch (err) {
      if (err.message.includes('(401)')) throw new Error(`stopped: ${err.message}`);
      errorsInARow++;
      stats.errors++;
      return callFields(null, err.message);
    } finally {
      lastCall = Date.now(); // a slow or retried call still paces the next one
    }
  };

  const db = new DatabaseSync(dbPath, { readOnly: true });
  let fd;
  try {
    // Keep using the checked descriptor even if a link changes during a prediction.
    mkdirSync(dirname(out), { recursive: true });
    fd = openSync(out, 'a+');
    const output = fstatSync(fd, { bigint: true });
    for (const path of [dbPath, settingsPath]) {
      const input = statSync(path, { bigint: true });
      if (input.dev === output.dev && input.ino === output.ino) throw new Error('output must differ from both inputs');
    }
    // flock belongs to the shared open file description. It survives the
    // helper's exit and releases on close or crash, including through aliases.
    const lock = spawnSync('python3', ['-IS', '-c', 'import fcntl; fcntl.flock(3, fcntl.LOCK_EX | fcntl.LOCK_NB)'], {
      stdio: ['ignore', 'ignore', 'pipe', fd], timeout: 5000, encoding: 'utf8',
    });
    if (lock.error) throw lock.error;
    if (lock.status !== 0) throw new Error(`output locked or unavailable: ${lock.stderr.trim().split('\n').at(-1) || lock.signal}`);
    const text = readFileSync(fd, 'utf8');
    const done = new Set();
    for (const s of text.split('\n')) {
      try {
        const l = JSON.parse(s);
        if (isDone(l)) done.add(l.key);
        else done.delete(l.key);
      } catch { /* empty or torn line */ }
    }
    if (text && !text.endsWith('\n')) appendFileSync(fd, '\n');

    db.exec('PRAGMA busy_timeout = 5000');
    const all = db.prepare(`SELECT instrument, granularity, time, signal, price, verdict, reason FROM signals
      WHERE ${FLIP_KIND_PREDICATE} AND verdict IN ('alert','suppress') AND time >= ? AND time <= ?
      ORDER BY instrument, granularity, time`).all(FROM, CUT);
    const flips = pilot ? pilotDraw(all) : all;
    const upTo = db.prepare('SELECT time, open, high, low, close, volume FROM candles WHERE instrument=? AND granularity=? AND time <= ? ORDER BY time DESC LIMIT ?');
    const after = db.prepare('SELECT time, close FROM candles WHERE instrument=? AND granularity=? AND time > ? ORDER BY time LIMIT 1');
    // scripts/supertrend.mjs signalOutcomes: next opposite flip, and the newest close (here bounded by the cut)
    const nextOpposite = db.prepare(`SELECT time, price FROM signals WHERE instrument=? AND granularity=? AND time > ? AND signal != ? AND ${FLIP_KIND_PREDICATE} ORDER BY time LIMIT 1`);
    const closeAtCut = db.prepare('SELECT close FROM candles WHERE instrument=? AND granularity=? AND time <= ? ORDER BY time DESC LIMIT 1');

    for (const f of flips) {
      stats.flips++;
      const key = `${f.instrument}|${f.granularity}|${f.time}`;
      if (done.has(key)) { stats.skipped++; continue; }
      const n = windowSize(f.granularity);
      const window = (time) => upTo.all(f.instrument, f.granularity, time, n).reverse();
      db.exec('BEGIN');
      const flipWindow = window(f.time);
      const next = after.get(f.instrument, f.granularity, f.time);
      const opp = nextOpposite.get(f.instrument, f.granularity, f.time, f.signal);
      // raw string compare: the flip's time text must equal a stored candle's time text
      const dataReason = flipWindow.at(-1)?.time !== f.time ? 'no_flip_bar'
        : flipWindow.length < n ? 'short_window'
          : !next ? 'no_next_bar' : null;
      const line = {
        key, instrument: f.instrument, granularity: f.granularity, time: f.time, signal: f.signal, dir: f.signal === 'buy' ? 1 : -1,
        verdict: f.verdict, reason: f.reason, price: f.price,
        nextTime: next?.time ?? null, nextClose: next?.close ?? null,
        oppTime: opp?.time ?? null, oppPrice: opp?.price ?? null,
        cutClose: closeAtCut.get(f.instrument, f.granularity, CUT)?.close ?? null,
        open: !(opp && Date.parse(opp.time) <= Date.parse(CUT)),
        dataReason, flipCall: null, nextCall: null,
      };
      const nextWindow = dataReason ? null : window(next.time);
      db.exec('COMMIT');
      if (dataReason) stats.dataReasons[dataReason] = (stats.dataReasons[dataReason] ?? 0) + 1;
      else {
        line.flipCall = await ask(f, flipWindow);
        if (errorsInARow < MAX_ERRORS_IN_A_ROW) line.nextCall = await ask(f, nextWindow);
      }
      appendFileSync(fd, JSON.stringify(line) + '\n');
      if (errorsInARow >= MAX_ERRORS_IN_A_ROW) throw new Error(`stopped: ${MAX_ERRORS_IN_A_ROW} service errors in a row`);
      if (++stats.written % 100 === 0) log(`${stats.written} lines written, ${stats.calls} calls, ${stats.errors} errors`);
    }
  } finally {
    try { if (fd !== undefined) closeSync(fd); } finally { db.close(); }
  }
  const lat = stats.latencyMs.sort((a, b) => a - b);
  return { ...stats, latencyMs: { n: lat.length, median: lat[Math.floor(lat.length / 2)] ?? null, max: lat.at(-1) ?? null } };
}

export async function cli(args, execute = run) {
  const { values } = parseArgs({ args, options: {
    pilot: { type: 'boolean', default: false }, help: { type: 'boolean' },
    db: { type: 'string' }, settings: { type: 'string' }, out: { type: 'string' },
  } });
  if (values.help) return 'Usage: node backfill.mjs [--pilot] [--db P] [--settings P] [--out P]';
  const { pilot } = values;
  return execute({
    pilot,
    db: values.db ?? join(ROOT, 'data/candles.db'),
    settings: values.settings ?? join(ROOT, 'data/settings.json'),
    out: values.out ?? outPath(pilot),
    log: (m) => console.error(m),
  });
}

if (isMain(import.meta.url)) {
  cli(process.argv.slice(2)).then((summary) => console.log(typeof summary === 'string' ? summary : JSON.stringify(summary, null, 1)), (err) => {
    console.error(err.message);
    process.exitCode = 1;
  });
}
