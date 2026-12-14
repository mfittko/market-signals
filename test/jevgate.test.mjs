import { test } from 'node:test';
import { fork } from 'node:child_process';
import { once } from 'node:events';
import assert from 'node:assert/strict';
import { existsSync, linkSync, mkdtempSync, readFileSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { jevPredict } from '../scripts/jev.mjs';
import { storeCandles, withDb } from '../scripts/supertrend.mjs';
import { cli, run, pilotDraw, outPath, windowSize } from '../docs/research/registry/campaigns/jevgate/backfill.mjs';
import { analyze, chooseT, inputPath, passes, prepare, readLines, thresholds } from '../docs/research/registry/campaigns/jevgate/analyze.mjs';

const I = 'WTICO/USD';
const T0 = Date.parse('2026-09-01T00:00:00Z');
const M5 = 300000;
// 460 M5 bars with a two-day gap before bar 450 (a weekend), OANDA-style nanosecond times
const barTime = (i) => new Date(T0 + i * M5 + (i >= 450 ? 2 * 86400000 : 0)).toISOString().replace('.000Z', '.000000000Z');
const bars = Array.from({ length: 460 }, (_, i) => {
  const close = 100 + Math.sin(i / 7);
  return { time: barTime(i), open: close - 0.02, high: close + 0.05, low: close - 0.05, close, volume: 100 };
});

const answer = { model: 'jev-test', answers: {
  action: { type: 'choice', choice: 'long', probabilities: { long: 0.7, short: 0.1, no_trade: 0.2 }, confidence: 0.6 },
  setup_quality: { type: 'score', score: 2.5, confidence: 0.8 },
  trend_confirmed: { type: 'noul', noul: 0.9 },
} };
const fakeFetch = (calls, status = 200) => async (url, init) => {
  calls.push(JSON.parse(init.body));
  return { status, ok: status === 200, json: async () => answer };
};

function fixture(flips, settings = { TYPESAFE_API_KEY: 'k' }) {
  const dir = mkdtempSync(join(tmpdir(), 'jevgate-'));
  const db = join(dir, 'candles.db');
  storeCandles(db, I, 'M5', bars);
  withDb(db, (d) => {
    const ins = d.prepare('INSERT INTO signals (instrument, granularity, time, signal, price, verdict, reason, kind) VALUES (?,?,?,?,?,?,?,?)');
    for (const f of flips) ins.run(I, 'M5', f.time, f.signal ?? 'buy', f.price ?? 100, 'verdict' in f ? f.verdict : 'alert', f.reason ?? 'ok', f.kind ?? 'supertrend-flip');
  });
  writeFileSync(join(dir, 'settings.json'), JSON.stringify(settings));
  return { db, settings: join(dir, 'settings.json'), out: join(dir, 'out.jsonl') };
}
const readOut = (out) => (existsSync(out) ? readFileSync(out, 'utf8') : '').split('\n').filter(Boolean).map((s) => { try { return JSON.parse(s); } catch { return null; } });
const AFTER_CUT = Date.parse('2026-12-08T03:00:00Z');
const opts = (fx, fetchFn, extra = {}) => ({ ...fx, fetchFn, minIntervalMs: 0, now: AFTER_CUT, ...extra });

// The child dies during the second flip, bypassing run's finally block.
if (process.send && process.argv[2] === '--crash-backfill') {
  const calls = [];
  await run(opts(JSON.parse(process.argv[3]), (...args) => {
    if (calls.length === 2) process.kill(process.pid, 'SIGKILL');
    return fakeFetch(calls)(...args);
  }));
  process.exit(1);
}

test('a killed writer releases the lock and only the interrupted flip is retried', async () => {
  const fx = fixture([bars[420], bars[421]]);
  const child = fork(import.meta.filename, ['--crash-backfill', JSON.stringify(fx)], { timeout: 10000, execArgv: [] });
  assert.deepEqual(await once(child, 'exit'), [null, 'SIGKILL']);
  assert.equal(readOut(fx.out).length, 1);
  const result = await run(opts(fx, fakeFetch([])));
  assert.equal(result.skipped, 1);
  assert.equal(result.calls, 2);
  assert.deepEqual(readOut(fx.out).map((l) => l.time), [barTime(420), barTime(421)]);
});

test('two calls per flip: the flip bar, then the next stored bar across a weekend gap, with the live window size', async () => {
  const fx = fixture([
    { time: bars[449].time, signal: 'buy', price: bars[449].close, verdict: 'suppress', reason: 'late' },
    { time: bars[455].time, signal: 'sell', verdict: null }, // next opposite flip, any verdict, outside the population
    { time: bars[452].time, signal: 'sell', kind: 'impulse' }, // impulse row: neither population nor opposite flip
    { time: '2026-07-21T23:55:00.000000000Z' }, // before the population start
    { time: '2026-12-08T00:00:00.000000000Z' }, // after the cut
  ]);
  const seen = [];
  const calls = [];
  const predict = (s, input, o) => { seen.push(input.candles); return jevPredict(s, input, o); };
  const summary = await run(opts(fx, fakeFetch(calls), { predict }));
  assert.equal(calls.length, 2);
  assert.equal(windowSize('M5'), 400);
  assert.equal(windowSize('M1'), 780);
  assert.equal(seen[0].length, 400);
  assert.equal(seen[0].at(-1).time, bars[449].time, 'first call ends on the flip bar');
  assert.equal(seen[1].length, 400);
  assert.equal(seen[1].at(-1).time, bars[450].time, 'second call ends on the next stored bar after the gap');
  assert.ok(seen.every((w) => !w.some((c) => 'partial' in c)), 'complete bars only');
  assert.equal(readOut(fx.out).length, 1, 'flips before 2026-07-22 or after the cut are outside the population');
  const [line] = readOut(fx.out);
  assert.deepEqual(Object.keys(line).sort(), ['cutClose', 'dataReason', 'dir', 'flipCall', 'granularity', 'instrument', 'key', 'nextCall', 'nextClose',
    'nextTime', 'open', 'oppPrice', 'oppTime', 'price', 'reason', 'signal', 'time', 'verdict'].sort());
  assert.equal(line.key, `${I}|M5|${bars[449].time}`);
  assert.equal(line.dir, 1);
  assert.equal(line.verdict, 'suppress');
  assert.equal(line.reason, 'late');
  assert.equal(line.nextTime, bars[450].time);
  assert.equal(line.nextClose, bars[450].close);
  assert.equal(line.oppTime, bars[455].time);
  assert.equal(line.cutClose, bars[459].close);
  assert.equal(line.open, false);
  assert.equal(line.dataReason, null);
  for (const c of [line.flipCall, line.nextCall]) {
    assert.deepEqual(Object.keys(c).sort(), ['action', 'confidence', 'error', 'latencyMs', 'model', 'probabilities', 'quality', 'supertrend', 'trendConfirmed'].sort());
    assert.equal(c.action, 'long');
    assert.equal(c.confidence, 0.6);
    assert.equal(c.error, null);
    assert.match(c.supertrend, /^(bullish|bearish), /);
  }
  assert.equal(summary.calls, 2);
  assert.deepEqual(summary.actions, { long: 2 });
});

test('data reasons are written and final; no call is made for them', async () => {
  const fx = fixture([
    { time: '2026-09-01T00:02:30.000000000Z' }, // no stored candle at that time
    { time: bars[100].time }, // fewer than 400 stored candles up to it
    { time: bars[459].time }, // the newest stored candle
  ]);
  const calls = [];
  await run(opts(fx, fakeFetch(calls)));
  assert.equal(calls.length, 0);
  assert.deepEqual(readOut(fx.out).map((l) => l.dataReason).sort(), ['no_flip_bar', 'no_next_bar', 'short_window']);
  await run(opts(fx, fakeFetch(calls)));
  assert.equal(readOut(fx.out).length, 3, 'a rerun skips lines with a data reason');
});

test('a service error is written, then retried on the next run', async () => {
  const fx = fixture([{ time: bars[420].time }]);
  const calls = [];
  await run(opts(fx, fakeFetch(calls, 500)));
  const [failed] = readOut(fx.out);
  assert.match(failed.flipCall.error, /HTTP 500/);
  assert.equal(failed.flipCall.action, null);
  await run(opts(fx, fakeFetch(calls)));
  assert.equal(calls.length, 4);
  assert.equal(readOut(fx.out).at(-1).nextCall.action, 'long');
  assert.equal((await run(opts(fx, fakeFetch(calls)))).calls, 0, 'success after failure is final');
  writeFileSync(fx.out, JSON.stringify(failed) + '\n', { flag: 'a' });
  writeFileSync(fx.out, '{"key":', { flag: 'a' });
  assert.deepEqual(readLines(readFileSync(fx.out, 'utf8')), [failed]);
  assert.equal((await run(opts(fx, fakeFetch(calls)))).calls, 2, 'failure after success needs a retry');
  assert.equal(readLines(readFileSync(fx.out, 'utf8'))[0].flipCall.action, 'long');
});

test('a paused backfill excludes other writers to the same file until its last append', async () => {
  const fx = fixture([bars[420]]);
  const calls = [];
  const paused = Promise.withResolvers();
  const resume = Promise.withResolvers();
  const first = run(opts(fx, async (...args) => {
    paused.resolve();
    await resume.promise;
    return fakeFetch(calls)(...args);
  }));
  await Promise.race([paused.promise, first]);
  try {
    linkSync(fx.out, fx.out + '.hard');
    symlinkSync(fx.out, fx.out + '.link');
    for (const out of [fx.out, fx.out + '.hard', fx.out + '.link']) {
      await assert.rejects(run(opts(fx, fakeFetch(calls), { out })), /output.*locked/);
    }
    assert.equal(calls.length, 0);
    assert.equal(readFileSync(fx.out, 'utf8'), '');
    assert.equal((await run(opts(fx, fakeFetch([]), { out: fx.out + '.other' }))).calls, 2);
  } finally {
    resume.resolve();
    await first;
  }
  assert.equal((await run(opts(fx, fakeFetch(calls)))).skipped, 1);
  assert.equal(calls.length, 2);
  assert.equal(readOut(fx.out).length, 1);
});

test('a missing lock helper prevents any prediction or append', async () => {
  const fx = fixture([bars[420]]);
  const calls = [];
  const path = process.env.PATH;
  try {
    process.env.PATH = mkdtempSync(join(tmpdir(), 'jevgate-empty-'));
    await assert.rejects(run(opts(fx, fakeFetch(calls))), { code: 'ENOENT', path: 'python3' });
  } finally {
    process.env.PATH = path;
  }
  assert.equal(calls.length, 0);
  assert.equal(readFileSync(fx.out, 'utf8'), '');
});

test('a 401 stops the run at once', async () => {
  const fx = fixture([{ time: bars[420].time }, { time: bars[421].time }]);
  const calls = [];
  await assert.rejects(run(opts(fx, fakeFetch(calls, 401))), /401/);
  assert.equal(calls.length, 1);
  assert.equal(readOut(fx.out).length, 0);
  assert.equal((await run(opts(fx, fakeFetch(calls)))).written, 2, 'the stopped writer released its lock');
});

test('19 consecutive failures still allow recovery', async () => {
  const fx = fixture(bars.slice(410, 420));
  const calls = [];
  const summary = await run(opts(fx, (...args) => fakeFetch(calls, calls.length < 19 ? 503 : 200)(...args)));
  assert.equal(summary.errors, 19);
  assert.equal(readOut(fx.out).at(-1).nextCall.action, 'long');
});

for (const n of [10, 11]) test(`error 20 stops even with ${n} flips and no call 21`, async () => {
  const fx = fixture(bars.slice(410, 410 + n));
  const calls = [];
  await assert.rejects(run(opts(fx, fakeFetch(calls, 503))), /20 service errors in a row/);
  assert.equal(calls.length, 20);
  assert.equal(readOut(fx.out).length, 10);
  assert.match(readOut(fx.out).at(-1).nextCall.error, /503/);
});

test('error 20 on the flip call is written and retried without a further call', async () => {
  const fx = fixture(Array.from({ length: 11 }, (_, k) => ({ time: bars[410 + k].time })));
  const calls = [];
  await assert.rejects(run(opts(fx, (...args) => fakeFetch(calls, calls.length ? 503 : 200)(...args))), /20 service errors in a row/);
  assert.equal(calls.length, 21);
  const last = readOut(fx.out).at(-1);
  assert.match(last.flipCall.error, /503/);
  assert.equal(last.nextCall, null);
  await run(opts(fx, fakeFetch([])));
  assert.equal(readOut(fx.out).at(-1).key, last.key);
  assert.equal(readOut(fx.out).at(-1).nextCall.action, 'long');
});

for (const confidence of [null, 0, 0.6, 'unknown', '0.6', true, Infinity]) test(`confidence ${typeof confidence} ${confidence}`, async () => {
  const fx = fixture([bars[420]]);
  const predict = () => ({ action: 'long', confidence });
  const summary = await run(opts(fx, fakeFetch([]), { predict }));
  const [row] = readOut(fx.out);
  const valid = [null, 0, 0.6].includes(confidence);
  assert.equal(summary.errors, valid ? 0 : 2);
  if (valid) assert.equal(row.flipCall.confidence, confidence);
  else assert.match(row.flipCall.error, /confidence/);
  assert.equal((await run(opts(fx, fakeFetch([])))).calls, valid ? 0 : 2);
});

for (const input of ['db', 'settings']) test(`output cannot alias ${input}`, async () => {
  const fx = fixture([bars[420]]);
  const bytes = readFileSync(fx[input]);
  const calls = [];
  symlinkSync(fx[input], fx.out);
  linkSync(fx[input], fx.out + '.hard');
  for (const out of [fx[input], fx.out, fx.out + '.hard']) {
    await assert.rejects(run(opts(fx, fakeFetch(calls), { out })), /output.*input/);
    assert.deepEqual(readFileSync(fx[input]), bytes);
    assert.equal(calls.length, 0);
  }
});

test('the recheck uses the recorded next close even when a writer updates it during prediction', async () => {
  const fx = fixture([bars[449]]);
  const seen = [];
  const predict = (_, { candles }) => {
    seen.push(candles.at(-1).close);
    if (seen.length === 1) storeCandles(fx.db, I, 'M5', [{ ...bars[450], close: 88 }]);
    return { action: 'long', confidence: 0 };
  };
  const summary = await run(opts(fx, fakeFetch([]), { predict }));
  assert.equal(summary.errors, 0);
  assert.equal(seen[1], bars[450].close);
  assert.equal(seen[1], readOut(fx.out)[0].nextClose);
});

test('an empty API key stops before the first call', async () => {
  const fx = fixture([{ time: bars[420].time }], { TYPESAFE_API_KEY: ' ' });
  const calls = [];
  await assert.rejects(run(opts(fx, fakeFetch(calls))), (err) => err.message.includes('TYPESAFE_API_KEY') && err.message.includes(fx.settings));
  assert.equal(calls.length, 0);
});

test('the full run refuses to start before the next H1 bar after the cut is stored; the pilot runs', async () => {
  const fx = fixture([{ time: bars[420].time }]);
  const calls = [];
  for (const now of ['2026-12-07T23:59:30Z', '2026-12-08T00:30:00Z', '2026-12-08T01:59:59Z']) {
    await assert.rejects(run(opts(fx, fakeFetch(calls), { now: Date.parse(now) })), /2026-12-08T02:00:00\.000Z/);
  }
  assert.equal(calls.length, 0);
  assert.equal(existsSync(fx.out), false);
  await run(opts(fx, fakeFetch(calls), { pilot: true, now: T0 }));
  assert.equal(calls.length, 2);
});

test('CLI defaults to full and only bare --pilot selects the pilot', async () => {
  const capture = (options) => options;
  assert.equal((await cli([], capture)).out, outPath(false));
  assert.equal((await cli(['--pilot'], capture)).out, outPath(true));
  const { db, settings, out } = await cli(['--db', 'D', '--settings', 'S', '--out', 'O'], capture);
  assert.deepEqual([db, settings, out], ['D', 'S', 'O']);
});

for (const args of [['--pilot=true'], ['--pilot', 'true'], ['--unknown'], ['--help']]) {
  test(`CLI ${args.join(' ')} never starts a backfill`, async () => {
    let runs = 0;
    const result = cli(args, () => { runs++; });
    if (args[0] === '--help') assert.match(await result, /Usage/);
    else await assert.rejects(result, /argument|option/i);
    assert.equal(runs, 0);
  });
}

test('the pilot writes only the drawn flips to the given out file', async () => {
  // 160 M5 flips: the draw takes 150; all have a short window, so no call is made
  const times = bars.slice(0, 160).map((b) => b.time);
  const fx = fixture(times.map((time) => ({ time })));
  const calls = [];
  await run(opts(fx, fakeFetch(calls), { pilot: true }));
  const drawn = pilotDraw(times.map((time) => ({ instrument: I, granularity: 'M5', time }))).map((f) => `${I}|M5|${f.time}`);
  assert.equal(drawn.length, 150);
  assert.deepEqual(readOut(fx.out).map((l) => l.key), drawn);
  assert.equal(calls.length, 0);
});

test('pacing: a call that settles late still delays the next call', async () => {
  const fx = fixture([{ time: bars[420].time }]);
  const starts = [];
  const predict = async (s, input, o) => {
    starts.push(Date.now());
    if (starts.length === 1) await new Promise((r) => setTimeout(r, 120)); // a slow first call (a retried 429)
    return jevPredict(s, input, o);
  };
  await run(opts(fx, fakeFetch([]), { predict, minIntervalMs: 100 }));
  assert.ok(starts[1] - starts[0] >= 120 + 90, `second call started ${starts[1] - starts[0]} ms after the first`);
});

test('a run stopped by a crash resumes: the torn line is redone, only missing flips are called', async () => {
  const fx = fixture([{ time: bars[420].time }, { time: bars[421].time }, { time: bars[422].time }]);
  const calls = [];
  await run(opts(fx, fakeFetch(calls)));
  const [first, second] = readFileSync(fx.out, 'utf8').split('\n');
  writeFileSync(fx.out, `${first}\n${second.slice(0, 40)}`); // crash while writing the second line
  calls.length = 0;
  await run(opts(fx, fakeFetch(calls)));
  assert.equal(calls.length, 4, 'two flips missing, two calls each');
  const lines = readOut(fx.out);
  assert.equal(lines.filter(Boolean).length, 3);
  assert.equal(new Set(lines.filter(Boolean).map((l) => l.key)).size, 3);
});

test('a rebuild at the same head gives the same population and windows', async () => {
  const fx = fixture([{ time: bars[420].time }, { time: bars[430].time, signal: 'sell' }]);
  const windows = [];
  for (const out of [fx.out, `${fx.out}.rebuild`]) {
    const seen = [];
    await run(opts({ ...fx, out }, fakeFetch([]), { predict: (s, input, o) => { seen.push(input.candles.map((c) => c.time)); return jevPredict(s, input, o); } }));
    windows.push(seen);
  }
  assert.equal(windows[0].length, 4);
  assert.deepEqual(windows[1], windows[0]);
  const strip = (ls) => ls.map((l) => ({ ...l, flipCall: null, nextCall: null }));
  assert.deepEqual(strip(readOut(`${fx.out}.rebuild`)), strip(readOut(fx.out)));
});

for (const [args, expected] of [
  [[], outPath(false)],
  [['--in', 'fixture.jsonl'], 'fixture.jsonl'],
  [['--in=fixture.jsonl'], 'fixture.jsonl'],
]) test(`analysis input for ${args.join(' ') || 'no arguments'}`, () => {
  assert.equal(inputPath(args), expected);
});

for (const arg of ['--help', '--in', '--in=', '--']) test(`analysis rejects ${arg} before reading input`, () => {
  assert.throws(() => inputPath([arg]), /argument|option/i);
});

test('readLines: the last line per flip wins and a torn line is skipped', () => {
  const a1 = { key: 'a', n: 1 };
  const a2 = { key: 'a', n: 2 };
  const b = { key: 'b', n: 1 };
  assert.deepEqual(readLines(`${JSON.stringify(a1)}\n{"key":"b","n\n${JSON.stringify(b)}\n${JSON.stringify(a2)}\n`), [a2, b]);
});

test('the pilot draw is stratified, seeded and the same on a rebuild; the pilot writes its own file', () => {
  const mk = (g, n) => Array.from({ length: n }, (_, k) => ({ instrument: I, granularity: g, time: String(k) }));
  const flips = [...mk('M1', 400), ...mk('M5', 400), ...mk('M15', 50), ...mk('H1', 57)];
  const draw = pilotDraw(flips);
  const n = (g) => draw.filter((f) => f.granularity === g).length;
  assert.equal(draw.length, 300);
  assert.deepEqual([n('H1'), n('M15'), n('M5'), n('M1')], [57, 50, 96, 97]);
  assert.deepEqual(pilotDraw(flips), draw);
  const even = pilotDraw([...mk('M1', 400), ...mk('M5', 400), ...mk('M15', 243), ...mk('H1', 57)]);
  assert.deepEqual(['M1', 'M5', 'M15'].map((g) => even.filter((f) => f.granularity === g).length), [81, 81, 81]);
  assert.match(outPath(true), /tmp\/research-export\/jevgate-pilot\.jsonl$/);
  assert.match(outPath(false), /tmp\/research-export\/jevgate-backfill\.jsonl$/);
});

// Analysis on synthetic lines
const call = (action, confidence = 0.9) => ({ action, confidence, probabilities: {}, quality: 2, trendConfirmed: 0.5, model: 'm', latencyMs: 1, supertrend: 'x', error: null });
const line = (o) => ({
  key: o.time, instrument: I, granularity: 'M5', signal: 'buy', dir: 1, verdict: 'alert', reason: 'ok', price: 100,
  nextTime: o.time.replace(':00:00Z', ':05:00Z'), nextClose: 100, oppTime: o.time.replace(':00:00Z', ':30:00Z'), oppPrice: 101, cutClose: 90,
  dataReason: null, flipCall: call('long'), nextCall: call('long'), ...o,
});
const approx = (a, b) => assert.ok(Math.abs(a - b) < 1e-9, `${a} != ${b}`);

test('passes: direction match and confidence; a null confidence passes T = 0 only', () => {
  assert.ok(passes(call('long', 0.5), 1, 0.5));
  assert.ok(!passes(call('long', 0.4), 1, 0.5));
  assert.ok(!passes(call('short', 0.9), 1, 0));
  assert.ok(passes(call('short', 0.9), -1, 0));
  assert.ok(passes(call('long', null), 1, 0));
  assert.ok(!passes(call('long', null), 1, 0.1));
});

test('thresholds: T = 0 and nearest-rank quartiles of matching confidences', () => {
  const dev = [...Array.from({ length: 10 }, (_, k) => prepare(line({ time: `2026-09-${String(k + 1).padStart(2, '0')}T10:00:00Z`, flipCall: call('long', (k + 1) / 10) }))),
    prepare(line({ time: '2026-09-20T10:00:00Z', flipCall: call('short', 0.01) })), // not matching
    prepare(line({ time: '2026-09-21T10:00:00Z', flipCall: call('long', null) }))];
  assert.deepEqual(thresholds(dev), [0, 0.3, 0.5, 0.8]);
});

test('T*: highest mean among thresholds with 100 passes, a tie goes to the lower T, too few passes is undecided', () => {
  const mk = (conf, oppPrice, k) => prepare(line({ time: new Date(T0 + k * 3600000).toISOString().replace('.000Z', 'Z'), flipCall: call('long', conf), oppPrice }));
  const tie = Array.from({ length: 200 }, (_, k) => mk(k < 100 ? 0.6 : 0.4, 101, k));
  assert.equal(chooseT(tie, [0, 0.5]).T, 0);
  const fractional = tie.map((f) => prepare({ ...f, price: 1000, oppPrice: 1003 }));
  assert.equal(chooseT(fractional, thresholds(fractional)).T, 0);
  const mixed = fractional.map((f, k) => prepare({ ...f, oppPrice: k % 2 ? 1001 : 1005 }));
  assert.equal(chooseT(mixed, thresholds(mixed)).T, 0);
  const better = [...Array.from({ length: 100 }, (_, k) => mk(0.6, 105, k)), ...tie.slice(100)];
  assert.equal(chooseT(better, [0, 0.5]).T, 0.5);
  const few = [...Array.from({ length: 50 }, (_, k) => mk(0.6, 105, k)), ...Array.from({ length: 150 }, (_, k) => mk(0.4, 101, 50 + k))];
  assert.equal(chooseT(few, [0, 0.5]).T, 0, 'T = 0.5 passes only 50 flips');
  assert.equal(chooseT(few.slice(0, 99), [0, 0.5]), null);
});

test('prepare: the split, the cut, the recheck entry and exclusion, the fail-open mark', () => {
  assert.equal(prepare(line({ time: '2026-10-31T23:00:00Z' })).dev, true);
  assert.equal(prepare(line({ time: '2026-11-01T00:00:00Z' })).dev, false);
  const closed = prepare(line({ time: '2026-12-07T20:00:00Z', oppTime: '2026-12-07T23:59:00.000000000Z', oppPrice: 102 }));
  assert.equal(closed.open, false);
  approx(closed.ret, 2);
  const open = prepare(line({ time: '2026-12-07T20:00:00Z', oppTime: '2026-12-08T00:00:00Z', oppPrice: 102, cutClose: 99 }));
  assert.equal(open.open, true);
  approx(open.ret, -1);
  approx(prepare(line({ time: '2026-11-02T10:00:00Z', signal: 'sell', dir: -1, oppPrice: 99, nextClose: 98 })).recheckRet, (99 - 98) / 98 * -100);
  assert.equal(prepare(line({ time: '2026-11-02T10:00:00Z', oppTime: '2026-11-02T10:05:00Z' })).recheckRet, null, 'opposite flip at the next bar');
  assert.equal(prepare(line({ time: '2026-12-07T23:55:00Z', nextTime: '2026-12-08T00:00:00Z', oppTime: null, oppPrice: null })).recheckRet, null, 'next bar after the cut');
  assert.equal(prepare(line({ time: '2026-11-02T10:00:00Z', reason: 'filter error: timeout' })).failOpen, true);
  assert.equal(prepare(line({ time: '2026-11-02T10:00:00Z', verdict: 'suppress', reason: 'filter error: x' })).failOpen, false);
});

test('analyze: the four holdout comparisons, the fail-open exclusion, open trades and the decision', () => {
  const dev = Array.from({ length: 120 }, (_, k) => line({ time: new Date(Date.parse('2026-10-01T00:00:00Z') + k * 3600000).toISOString().replace('.000Z', 'Z') }));
  const hold = [];
  for (const d of ['02', '03', '04', '05']) {
    const t = (h) => `2026-11-${d}T${h}:00:00Z`;
    hold.push(
      line({ time: t('01') }), // A: alert, passes, +1
      line({ time: t('02'), verdict: 'suppress', flipCall: call('short'), oppPrice: 99, nextClose: 98 }), // B: rejected, recheck adds
      line({ time: t('03'), verdict: 'suppress', flipCall: call('no_trade'), nextCall: call('no_trade'), oppPrice: 99 }), // C: recheck still rejects
      line({ time: t('04'), reason: 'filter error: timeout', oppPrice: 102 }), // D: fail-open alert, passes, +2
      line({ time: t('05'), verdict: 'suppress', flipCall: call('short'), oppTime: t('05').replace(':00:00Z', ':05:00Z'), oppPrice: 97 }), // E: no recheck trade
      line({ time: t('06'), verdict: 'suppress', flipCall: call('short'), nextCall: call('short'), oppTime: null, oppPrice: null, cutClose: 99 }), // F: open, -1
    );
  }
  const unanswered = line({ time: '2026-11-06T01:00:00Z', flipCall: { ...call(null), error: 'HTTP 500' } });
  const r = analyze([...dev, ...hold, unanswered, { ...line({ time: '2026-11-06T02:00:00Z' }), dataReason: 'no_next_bar' }]);
  assert.equal(r.counts.usable, 144);
  assert.equal(r.counts.dataReason, 1);
  assert.equal(r.counts.unanswered, 1);
  assert.equal(r.counts.failOpenHoldout, 4);
  assert.equal(r.tStar.T, 0);
  const c = r.comparisons;
  approx(c.llmFilter.a.mean, 1);
  approx(c.llmFilter.b.mean, -1.5);
  assert.equal(c.llmFilter.a.n + c.llmFilter.b.n, 20, 'fail-open alerts dropped');
  assert.equal(c.llmFilter.open, 4);
  approx(c.llmFilter.diff, 2.5);
  approx(c.llmFilter.ci[0], 2.5);
  approx(c.llmFilter.ci[1], 2.5);
  approx(c.llmFilter.withoutOpen.diff, 1 + 5 / 3);
  assert.equal(c.llmFilter.withoutOpen.open, 0);
  approx(c.gate.a.mean, 1.5);
  approx(c.gate.diff, 3);
  approx(c.gateVsFilter.diff, 0);
  assert.equal(c.gateVsFilter.a.n, 4, 'fail-open flips dropped from the passed group');
  approx(c.recheck.a.mean, 100 / 98);
  approx(c.recheck.b.mean, -1);
  assert.equal(c.recheck.a.n + c.recheck.b.n, 12, 'E has no recheck trade');
  assert.deepEqual(r.decision, { undecided: false, gate: false, recheck: false });
});

test('analyze: the gate replaces the filter when comparisons 2 and 3 win; the recheck joins when comparison 4 also wins', () => {
  const dev = Array.from({ length: 120 }, (_, k) => line({ time: new Date(Date.parse('2026-10-01T00:00:00Z') + k * 3600000).toISOString().replace('.000Z', 'Z') }));
  const holdout = (recheckWins) => ['02', '03', '04', '05'].flatMap((d) => {
    const t = (h) => `2026-11-${d}T${h}:00:00Z`;
    return [
      line({ time: t('01'), verdict: 'suppress', oppPrice: 102 }), // gate passes, not an alert, +2
      line({ time: t('02'), flipCall: call('short'), nextClose: recheckWins ? 98 : 100, oppPrice: 99 }), // alert, gate rejects, recheck adds
      line({ time: t('03'), flipCall: call('short'), nextCall: call('short'), oppPrice: 99 }), // alert, gate and recheck reject, -1
    ];
  });
  const both = analyze([...dev, ...holdout(true)], { resamples: 200 });
  assert.ok(both.comparisons.gate.ci[0] > 0 && both.comparisons.gateVsFilter.ci[0] > 0 && both.comparisons.recheck.ci[0] > 0);
  assert.deepEqual(both.decision, { undecided: false, gate: true, recheck: true });
  const gateOnly = analyze([...dev, ...holdout(false)], { resamples: 200 });
  assert.equal(gateOnly.comparisons.recheck.ci[0], 0, 'recheck adds nothing');
  assert.deepEqual(gateOnly.decision, { undecided: false, gate: true, recheck: false });
});

test('analyze: the bootstrap intervals do not depend on the line order', () => {
  const lines = ['02', '03', '04', '05', '06', '09', '10', '11'].flatMap((d, k) => [
    line({ time: `2026-11-${d}T01:00:00Z`, oppPrice: 100 + k * k }),
    ...Array.from({ length: 1 + (k % 3) }, (_, j) => line({ time: `2026-11-${d}T0${2 + j}:00:00Z`, verdict: 'suppress', oppPrice: 99 + (k % 2) })),
  ]);
  const ci = (ls) => analyze(ls, { resamples: 200 }).comparisons.llmFilter.ci;
  assert.ok(ci(lines)[0] < ci(lines)[1], 'the days differ, so the interval is not a point');
  assert.deepEqual(ci([...lines].reverse()), ci(lines));
});

test('analyze: fractional returns within a day accumulate in flip key order', () => {
  const lines = [1001, 1002, 997, 1000].map((oppPrice, i) => line({
    time: `2026-11-02T0${i}:00:00Z`, price: 1000, oppPrice, verdict: i === 3 ? 'suppress' : 'alert',
  }));
  assert.deepEqual(analyze(lines, { resamples: 200 }), analyze(lines.toReversed(), { resamples: 200 }));
});

test('analyze: no threshold with 100 passes leaves the gate undecided', () => {
  const r = analyze([line({ time: '2026-10-01T10:00:00Z' }), line({ time: '2026-11-02T10:00:00Z' }), line({ time: '2026-11-02T11:00:00Z', verdict: 'suppress' })]);
  assert.equal(r.tStar, null);
  assert.equal(r.comparisons.gate, undefined);
  assert.ok(r.comparisons.llmFilter);
  assert.deepEqual(r.decision, { undecided: true, gate: false, recheck: false });
});

test('analyze: a line with a null price or exit price is dropped and counted', () => {
  const r = analyze([
    line({ time: '2026-11-02T10:00:00Z' }),
    line({ time: '2026-11-02T11:00:00Z', price: null }),
    line({ time: '2026-11-02T12:00:00Z', oppPrice: null }),
    line({ time: '2026-11-02T13:00:00Z', nextClose: null }),
  ]);
  assert.equal(r.counts.nonFinite, 3);
  assert.equal(r.counts.usable, 1);
  assert.equal(r.comparisons.llmFilter.a.n, 1);
  assert.ok(Number.isFinite(r.comparisons.llmFilter.a.mean));
});
