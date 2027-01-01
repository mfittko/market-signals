import { test } from 'node:test';
import assert from 'node:assert/strict';
import { withPrice } from './forming-bar.ts';

const bar = (time, open, high, low, close, complete = false) => ({ time: `2026-12-31T${time}:00.000000000Z`, open, high, low, close, volume: 2, complete });
const trade = (time, mid) => ({ mid, time: `2026-12-31T${time}Z` });

test('the unfinished bar of an Alpaca instrument moves with the live price and keeps its extremes over the next answer', () => {
  const range = { current: null }, done = bar('15:25', 155, 162, 153, 160, true), first = [done, bar('15:30', 160, 164, 158, 162)];
  assert.deepEqual(withPrice(first, trade('15:32:10.5', 170), 'M5', range), [done, bar('15:30', 160, 170, 158, 170)]);
  assert.deepEqual(withPrice(first, trade('15:32:20', 150), 'M5', range), [done, bar('15:30', 160, 170, 150, 150)]);
  // the api knows neither of the two trades any more
  const second = [done, bar('15:30', 160, 165, 158, 163)];
  assert.deepEqual(withPrice(second, trade('15:33:20', 161), 'M5', range), [done, bar('15:30', 160, 170, 150, 161)]);
});

test('beside a late bar, the live price moves only the running bar, which starts without the extremes of the late one', () => {
  const range = { current: null }, late = bar('15:30', 160, 167, 158, 165);
  withPrice([late], trade('15:34:50', 180), 'M5', range);
  assert.deepEqual(withPrice([late, bar('15:35', 165, 165, 165, 165)], trade('15:35:10', 171), 'M5', range), [late, bar('15:35', 165, 171, 165, 171)]);
});
