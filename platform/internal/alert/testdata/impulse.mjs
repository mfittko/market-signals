// From the repo root, compare with node platform/internal/alert/testdata/impulse.mjs | diff - platform/internal/alert/testdata/impulse.json
import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

process.env.TZ = 'Europe/Berlin';
const { detectVolumeImpulse, impulseSettings, processImpulseAlert, withDb } = await import('../../../../scripts/supertrend.mjs');
const instrument = 'WTICO/USD';
const granularity = 'M5';
const kind = 'volume-impulse';
const time = barsAgo => new Date(Date.parse('2026-10-01T07:05:00Z') - barsAgo * 300000).toISOString().replace('.000Z', 'Z');
const prior = (ago, overrides) => ({ instrument, granularity, kind, time: time(ago), notified: 0, ...overrides });
const flip = prior(0, { kind: 'supertrend-flip' });
const cases = [
  ['equality'],
  ['down and round', { bodies: [-1, -2.25], volumes: [20, 23.75] }],
  ['short', { count: 19 }],
  ['zero mean', { mean: 0 }],
  ['first below', { volumes: [19, 20] }],
  ['second below', { volumes: [20, 19] }],
  ['mixed', { bodies: [-1, 1] }],
  ['flat first', { bodies: [0, 1] }],
  ['flat last', { bodies: [1, 0] }],
  ['override', { settings: { impulseVolMult: 1.5, impulseVolWindow: 2, impulseCooldownBars: 1 },
    baseline: [500, 8, 12], volumes: [15, 15], history: [prior(2)] }],
  ['invalid multiplier', { settings: { impulseVolMult: 0, impulseVolWindow: 1 }, count: 1 }],
  ['invalid period', { settings: { impulseVolMult: 3, impulseVolWindow: 1.5, impulseCooldownBars: 0 } }],
  ['invalid cooldown', { settings: { impulseVolWindow: 2, impulseCooldownBars: 'x' }, history: [prior(10)] }],
  ['negative values', { settings: { impulseVolWindow: -1, impulseCooldownBars: -1, impulseVolMult: 'bad' } }],
  ['inclusive cooldown', { history: [prior(15, { notified: 1 }), flip, prior(10)] }],
  ['expired', { history: [prior(11), prior(1, { instrument: 'XAU/USD' }), prior(2, { granularity: 'M1' })] }],
  ['zero cooldown', { settings: { impulseCooldownBars: 0 }, history: [prior(1)] }],
  ['empty array cooldown', { settings: { impulseCooldownBars: [] }, history: [prior(1)] }],
  ['multi-value cooldown', { settings: { impulseCooldownBars: [1, 2] }, history: [prior(1)] }],
  ['array window', { settings: { impulseVolWindow: [2] }, count: 2 }],
  ['array multiplier', { settings: { impulseVolMult: [3] } }],
  ['array boolean', { settings: { impulseVolWindow: [true] }, count: 1 }],
  ['nested arrays', { settings: { impulseVolWindow: [['2']], impulseCooldownBars: [null] }, count: 2 }],
  ['sent flip', { history: [{ ...flip, notified: 1 }], flipSent: true }],
  ['unsent flip', { history: [flip] }],
  ['notify off', { notify: false }],
  ['numeric strings', { settings: { impulseVolWindow: ' 2 ', impulseVolMult: '1.25', impulseCooldownBars: '3' }, count: 2 }],
  ['fractional cooldown', { settings: { impulseCooldownBars: 0.5 }, history: [prior(1)] }],
  ['inside cooldown', { history: [prior(1), prior(12)] }],
  ['flip before notify off', { flipSent: true, notify: false }],
  ['null cooldown', { settings: { impulseCooldownBars: null }, history: [prior(1)] }],
  ['coerced scalars', { settings: { impulseCooldownBars: ' ', impulseVolWindow: true, impulseVolMult: false } }],
  ['digit separator', { settings: { impulseVolWindow: '1_0' }, count: 10 }],
  ['prefixed integers', { settings: { impulseVolWindow: '0x2', impulseVolMult: '0B10', impulseCooldownBars: '0o3' }, count: 2 }],
  ['Go hex floats', { settings: { impulseVolWindow: '0x1p1', impulseVolMult: '+0x1p2', impulseCooldownBars: '0x_2' }, count: 2 }],
  ['decimal grammar', { settings: { impulseVolWindow: '\uFEFF010 ', impulseVolMult: '+.15e1', impulseCooldownBars: '0.' }, count: 10 }],
  ['large prefix', { settings: { impulseVolWindow: '0X10000000000000000', impulseVolMult: '0b2', impulseCooldownBars: '0o8' } }],
];

const dir = mkdtempSync(join(tmpdir(), 'impulse-'));
try {
  const fixtures = [];
  for (const [name, input = {}] of cases) {
    const { baseline = Array(input.count ?? 20).fill(input.mean ?? 10), volumes = [20, 20], bodies = [1, 2],
      history = [], flipSent = false, notify = true } = input;
    const candles = baseline.map((volume, i) => ({ time: time(baseline.length + 1 - i), volume }));
    bodies.forEach((body, i) => candles.push({ time: time(1 - i), open: 80, close: 80 + body, volume: volumes[i] }));
    const settings = { consoleUrl: 'https://desk.example/', ...input.settings };
    const opts = { instrument, granularity, notify, settings: join(dir, 'settings.json'), db: join(dir, fixtures.length + '.sqlite') };
    writeFileSync(opts.settings, JSON.stringify(settings));
    withDb(opts.db, db => {
      for (const h of history) db.prepare("INSERT INTO signals (instrument, granularity, kind, time, notified, signal, price) VALUES (?,?,?,?,?,'buy',80)")
        .run(h.instrument, h.granularity, h.kind, h.time, h.notified);
    });
    const knobs = impulseSettings(settings);
    const detection = detectVolumeImpulse(candles, knobs);
    let event = null;
    const result = await processImpulseAlert(opts, candles, {
      suppressReason: flipSent ? 'flip alert already sent' : null,
      sendFn(message, deepLink) { event = { instrument, timeframe: granularity, kind, barTime: time(0), message, deepLink }; },
    });
    assert.deepEqual(result.impulse ?? null, detection);
    const row = withDb(opts.db, db => db.prepare('SELECT instrument, granularity, kind, time, signal, price, verdict, reason, notified FROM signals WHERE time=? AND kind=?')
      .get(time(0), kind)) ?? null;
    fixtures.push({ name, settings, baseline, pair: candles.slice(-2), history, flipSent, notify, knobs,
      want: { reason: result.reason ?? '', row, event } });
  }
  console.log('[\n' + fixtures.map(f => JSON.stringify(f)).join(',\n') + '\n]');
} finally {
  rmSync(dir, { recursive: true, force: true });
}
