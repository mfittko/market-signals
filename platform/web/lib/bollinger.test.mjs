import test from 'node:test';
import assert from 'node:assert/strict';
import { bollingerBands } from './bollinger.ts';

// The expected bands equal the output of the Node indicator for the same closes.
test('bands match the recorded values from the twentieth close through sliding windows', () => {
  const closes = [91.22, 91.14, 91.32, 90.83, 91.02, 91.26, 91.92, 91.55, 92.15, 92.48,
    92.04, 92.87, 91.84, 92.17, 92.11, 92.04, 92.58, 92.04, 92.02, 92.55, 98.34, 92.48];
  const candles = closes.map(close => ({ close }));
  for (let n = 0; n < 20; n++) {
    assert.deepEqual(bollingerBands(candles.slice(0, n)), Array(n).fill(null));
  }
  assert.deepEqual(bollingerBands(candles), [...Array(19).fill(null),
    { mid: 91.85749999999997, upper: 92.97200213099839, lower: 90.74299786900156 },
    { mid: 92.21349999999998, upper: 95.22322606726922, lower: 89.20377393273074 },
    { mid: 92.28049999999999, upper: 95.25105870165865, lower: 89.30994129834133 },
  ]);
});

test('a flat window has zero band width', () => {
  for (const close of [10.5, 0.1]) {
    assert.deepEqual(bollingerBands(Array(20).fill({ close }))[19],
      { mid: close, upper: close, lower: close });
  }
});
