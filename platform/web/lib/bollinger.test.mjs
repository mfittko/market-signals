import test from 'node:test';
import assert from 'node:assert/strict';
import { bollinger } from '../../../scripts/indicators.mjs';
import { bollingerBands } from './bollinger.ts';

test('bands match the Node indicator from the twentieth close through sliding windows', () => {
  const closes = [91.22, 91.14, 91.32, 90.83, 91.02, 91.26, 91.92, 91.55, 92.15, 92.48,
    92.04, 92.87, 91.84, 92.17, 92.11, 92.04, 92.58, 92.04, 92.02, 92.55, 98.34, 92.48];
  const candles = closes.map(close => ({ close }));
  for (let n = 0; n < 20; n++) {
    assert.deepEqual(bollingerBands(candles.slice(0, n)), Array(n).fill(null));
  }
  const { mid, upper, lower } = bollinger(closes);
  const bands = bollingerBands(candles);
  assert.equal(bands.length, closes.length);
  assert.deepEqual(bands.slice(0, 19), Array(19).fill(null));
  for (let i = 19; i < closes.length; i++) {
    assert.deepEqual(bands[i], { mid: mid[i], upper: upper[i], lower: lower[i] });
  }
});

test('a flat window has zero band width', () => {
  for (const close of [10.5, 0.1]) {
    assert.deepEqual(bollingerBands(Array(20).fill({ close }))[19],
      { mid: close, upper: close, lower: close });
  }
});
