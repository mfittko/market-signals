// jevgate analysis: the preregistered comparisons (prereg.json next to this
// file) over the backfill lines. Run once, after the full backfill.
//
//   node docs/research/registry/campaigns/jevgate/analyze.mjs [--in P]
import { readFileSync } from 'node:fs';
import { parseArgs } from 'node:util';
import { CUT, SEED, mulberry32, outPath } from './backfill.mjs';
import { isMain } from '../../../../../scripts/lib/cli.mjs';

const HOLDOUT_FROM = Date.parse('2026-11-01T00:00:00Z');
const MIN_PASSED = 100;
const RESAMPLES = 10000;

const answered = (c) => Boolean(c && !c.error && c.action);
const matches = (c, dir) => c.action === (dir === 1 ? 'long' : 'short');
export const passes = (c, dir, T) => matches(c, dir) && (c.confidence == null ? T === 0 : c.confidence >= T);
const nearestRank = (sorted, p) => sorted[Math.ceil((p / 100) * sorted.length) - 1];

// Kahan summation limits rounding drift when thresholds pass different numbers of flips.
function mean(xs) {
  if (!xs.length) return null;
  if (xs.every((x) => x === xs[0])) return xs[0]; // avoid rounding the total before dividing
  let sum = 0, error = 0;
  for (const x of xs) {
    const adjusted = x - error;
    const next = sum + adjusted;
    error = (next - sum) - adjusted;
    sum = next;
  }
  return sum / xs.length;
}

export function prepare(l) {
  const closed = l.oppTime != null && Date.parse(l.oppTime) <= Date.parse(CUT);
  const exit = closed ? l.oppPrice : l.cutClose;
  const ret = (entry) => (l.dir * ((exit ?? NaN) - entry)) / entry * 100; // a null price gives a non-finite return
  const noRecheckTrade = Date.parse(l.nextTime) > Date.parse(CUT) || (l.oppTime != null && Date.parse(l.oppTime) <= Date.parse(l.nextTime));
  return {
    ...l,
    day: new Date(l.time).toISOString().slice(0, 10),
    dev: Date.parse(l.time) < HOLDOUT_FROM,
    open: !closed,
    failOpen: l.verdict === 'alert' && String(l.reason ?? '').startsWith('filter error'),
    ret: ret(l.price),
    recheckRet: noRecheckTrade ? null : ret(l.nextClose),
  };
}

export function thresholds(dev) {
  const c = dev.filter((f) => matches(f.flipCall, f.dir) && f.flipCall.confidence != null).map((f) => f.flipCall.confidence).sort((a, b) => a - b);
  return c.length ? [0, ...[25, 50, 75].map((p) => nearestRank(c, p))] : [0];
}

// Highest mean return of passed flips among thresholds passing MIN_PASSED; a tie keeps the lower T.
export function chooseT(dev, Ts) {
  let best = null;
  for (const T of [...Ts].sort((a, b) => a - b)) {
    const passed = dev.filter((f) => passes(f.flipCall, f.dir, T)).map((f) => f.ret);
    if (passed.length < MIN_PASSED) continue;
    const m = mean(passed);
    if (!best || m > best.mean) best = { T, n: passed.length, mean: m };
  }
  return best;
}

// Day-block bootstrap of mean(a) - mean(b); a resample with an empty group is redrawn.
function bootstrap(items, resamples) {
  const days = new Map();
  for (const x of items) {
    if (!days.has(x.day)) days.set(x.day, { sa: 0, na: 0, sb: 0, nb: 0 });
    const d = days.get(x.day);
    if (x.a) { d.sa += x.r; d.na++; }
    if (x.b) { d.sb += x.r; d.nb++; }
  }
  const list = [...days.entries()].sort(([p], [q]) => (p < q ? -1 : p > q ? 1 : 0)).map(([, d]) => d); // date order, not line order
  if (!list.some((d) => d.na) || !list.some((d) => d.nb)) return null;
  const rng = mulberry32(SEED);
  const diffs = [];
  while (diffs.length < resamples) {
    let sa = 0, na = 0, sb = 0, nb = 0;
    for (let i = 0; i < list.length; i++) {
      const d = list[Math.floor(rng() * list.length)];
      sa += d.sa; na += d.na; sb += d.sb; nb += d.nb;
    }
    if (na && nb) diffs.push(sa / na - sb / nb);
  }
  diffs.sort((p, q) => p - q);
  return [nearestRank(diffs, 2.5), nearestRank(diffs, 97.5)];
}

function compare(items, resamples) {
  const row = (xs) => {
    const a = mean(xs.filter((x) => x.a).map((x) => x.r));
    const b = mean(xs.filter((x) => x.b).map((x) => x.r));
    return {
      a: { n: xs.filter((x) => x.a).length, mean: a },
      b: { n: xs.filter((x) => x.b).length, mean: b },
      open: xs.filter((x) => (x.a || x.b) && x.open).length,
      diff: a == null || b == null ? null : a - b,
      ci: bootstrap(xs, resamples),
    };
  };
  return { ...row(items), withoutOpen: row(items.filter((x) => !x.open)) };
}

export function analyze(lines, { resamples = RESAMPLES } = {}) {
  const prepared = lines.filter((l) => !l.dataReason && answered(l.flipCall) && answered(l.nextCall)).map(prepare);
  const usable = prepared.filter((f) => Number.isFinite(f.ret) && (f.recheckRet == null || Number.isFinite(f.recheckRet)));
  usable.sort((a, b) => a.key < b.key ? -1 : a.key > b.key ? 1 : 0); // fix summation order within each day
  const dev = usable.filter((f) => f.dev);
  const hold = usable.filter((f) => !f.dev);
  const judged = hold.filter((f) => !f.failOpen); // comparisons 1 and 3 drop the fail-open alerts
  const counts = {
    lines: lines.length, usable: usable.length, dev: dev.length, holdout: hold.length,
    dataReason: lines.filter((l) => l.dataReason).length,
    unanswered: lines.filter((l) => !l.dataReason && !(answered(l.flipCall) && answered(l.nextCall))).length,
    nonFinite: prepared.length - usable.length,
    failOpenHoldout: hold.length - judged.length,
  };
  const items = (xs, a, b, r = (f) => f.ret) => xs.map((f) => ({ day: f.day, r: r(f), open: f.open, a: a(f), b: b(f) }));
  const alert = (f) => f.verdict === 'alert';
  const comparisons = { llmFilter: compare(items(judged, alert, (f) => f.verdict === 'suppress'), resamples) };
  const Ts = thresholds(dev);
  const tStar = chooseT(dev, Ts);
  if (tStar) {
    const gate = (f) => passes(f.flipCall, f.dir, tStar.T);
    const recheck = (f) => passes(f.nextCall, f.dir, tStar.T);
    comparisons.gate = compare(items(hold, gate, (f) => !gate(f)), resamples);
    comparisons.gateVsFilter = compare(items(judged, gate, alert), resamples);
    const rejected = hold.filter((f) => !gate(f) && f.recheckRet != null);
    comparisons.recheck = compare(items(rejected, recheck, (f) => !recheck(f), (f) => f.recheckRet), resamples);
  }
  const above0 = (c) => Boolean(c?.ci && c.ci[0] > 0);
  const gateWins = above0(comparisons.gate) && above0(comparisons.gateVsFilter);
  return {
    counts, thresholds: Ts, tStar, comparisons,
    decision: { undecided: tStar == null, gate: gateWins, recheck: gateWins && above0(comparisons.recheck) },
  };
}

// The last line per flip wins (a rerun appends); a torn line from a crash is skipped.
export function readLines(text) {
  const byKey = new Map();
  for (const s of text.split('\n')) {
    try { const l = JSON.parse(s); byKey.set(l.key, l); } catch { /* empty or torn line */ }
  }
  return [...byKey.values()];
}

export function inputPath(args) {
  if (!args.length) return outPath(false);
  const { values } = parseArgs({ args, options: { in: { type: 'string' } } });
  if (!values.in) throw new Error('Expected a path for the --in option');
  return values.in;
}

if (isMain(import.meta.url)) {
  const result = analyze(readLines(readFileSync(inputPath(process.argv.slice(2)), 'utf8')));
  result.knownRisk = 'If Jev was trained on data that covers these weeks, the backfill overstates it; the holdout is the latest weeks.';
  console.log(JSON.stringify(result, null, 1));
}
