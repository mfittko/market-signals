import { test } from 'node:test';
import assert from 'node:assert/strict';
import { validateSpec, entryDecision, EXAMPLE_SPECS } from '../scripts/strategy-spec.mjs';

const t = (i) => new Date(Date.parse('2026-07-23T00:00:00Z') + i * 300000).toISOString();

const goodAxes = {
  trendStrength: { adx: 30, verdict: 'trending' },
  direction: { emaRegime: 'bull', htfM15: 'up', htfH1: 'up', verdict: 'aligned' },
  impulse: { rangeAtr: 1.4, volumeRatio: 2, verdict: 'impulsive' },
  location: { vwapDistAtr: 0.4, verdict: 'aligned' },
  exhaustion: { rsi: 55, verdict: 'clear' },
};
const snap = (i, flip = 'buy', axes = goodAxes) => ({ time: t(i), snapshot: { schema_version: 1, at: t(i), flip, axes }, context: null });

test('validateSpec: examples pass; anonymization rejects dates and symbols at schema level', () => {
  for (const [name, spec] of Object.entries(EXAMPLE_SPECS)) {
    const v = validateSpec(spec);
    assert.deepEqual(v.errors, [], `${name} validates`);
  }
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 2, note: 'buy WTICO/USD' }, exit: { stopAtr: 1 } }).errors.join(' '), /symbols are forbidden/);
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 2, note: 'since 2026-07-01' }, exit: { stopAtr: 1 } }).errors.join(' '), /dates are forbidden/);
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 2, 'WTICO/USD-rule': true }, exit: { stopAtr: 1 } }).errors.join(' '), /symbols are forbidden/, 'keys are scanned too');
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 2 }, exit: { stopAtr: 1 }, risk: { riskPct: '1' } }).errors.join(' '), /must be a number/, 'string riskPct rejected');
  assert.match(validateSpec({ schema_version: 2, entry: { minAxesAligned: 2 }, exit: { stopAtr: 1 } }).errors.join(' '), /schema_version/);
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 9 }, exit: { stopAtr: 1 } }).errors.join(' '), /1-5/);
  assert.match(validateSpec({ schema_version: 1, entry: { minAxesAligned: 2, require: { impulse: ['huge'] } }, exit: { stopAtr: 1 } }).errors.join(' '), /not a valid impulse verdict/);
});

test('entryDecision: N-of-axes voting, exhaustion veto, required-verdict attribution', () => {
  const spec = EXAMPLE_SPECS['conservative-trend'];
  assert.deepEqual(entryDecision(spec, snap(0).snapshot), { enter: true, vetoedBy: null });
  const vetoed = snap(0, 'buy', { ...goodAxes, exhaustion: { rsi: 75, verdict: 'veto' } }).snapshot;
  assert.deepEqual(entryDecision(spec, vetoed), { enter: false, vetoedBy: 'exhaustion' });
  const ranging = snap(0, 'buy', { ...goodAxes, trendStrength: { adx: 15, verdict: 'ranging' } }).snapshot;
  assert.equal(entryDecision(spec, ranging).vetoedBy, 'trendStrength', 'required-verdict miss attributes the axis');
  // N-of-axes: a 4-of-5 spec with only impulse required — 3 positives fall short
  const fourOfFive = { schema_version: 1, entry: { minAxesAligned: 4, require: { impulse: ['impulsive'] } }, exit: { stopAtr: 1 } };
  const threePositives = snap(0, 'buy', { ...goodAxes, trendStrength: { adx: 15, verdict: 'ranging' }, location: { verdict: 'counter' } }).snapshot;
  assert.equal(entryDecision(fourOfFive, threePositives).enter, false, 'insufficient aligned axes');
  assert.equal(entryDecision(fourOfFive, snap(0).snapshot).enter, true, 'all five axes clear the 4-of-5 bar');
});

test('entryDecision: enforceExhaustionVeto false lets an exhausted flip enter', () => {
  const vetoOff = { schema_version: 1, entry: { minAxesAligned: 3, enforceExhaustionVeto: false }, exit: { stopAtr: 1 } };
  const vetoAxes = { ...goodAxes, trendStrength: { adx: 15, verdict: 'ranging' }, impulse: { verdict: 'thin' }, exhaustion: { rsi: 80, verdict: 'veto' } };
  assert.equal(entryDecision(vetoOff, snap(0, 'buy', vetoAxes).snapshot).enter, true, 'disabled veto is a uniform non-factor: direction+location+exhaustion(non-factor) = 3 aligned');
});
