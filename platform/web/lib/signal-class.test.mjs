import { test } from 'node:test';
import assert from 'node:assert/strict';
import { isAlerted, notifiesSignal } from './signal-class.ts';

const MIN = 60_000, HOUR = 60 * MIN;

test('a recent sent row notifies and a recent unsent row does not', () => {
  assert.equal(notifiesSignal({ notified: 1, granularity: 'M5' }, 5 * MIN), true);
  assert.equal(notifiesSignal({ notified: 0, granularity: 'M5' }, 5 * MIN), false);
});

test('an unfiltered row counts as passed', () => {
  assert.equal(isAlerted({ verdict: 'unfiltered' }), true);
});

test('a signal is new for 30 minutes or 3 bars after its bar opens, whichever is longer', () => {
  const sent = (granularity, age) => notifiesSignal({ notified: 1, granularity }, age);
  assert.equal(sent('H1', HOUR), true, 'an H1 bar that just closed');
  assert.equal(sent('H1', 3 * HOUR - 1), true);
  assert.equal(sent('H1', 3 * HOUR + 1), false);
  assert.equal(sent('M1', 30 * MIN - 1), true);
  assert.equal(sent('M1', 30 * MIN + 1), false);
  assert.equal(sent('unknown', 30 * MIN + 1), false, 'a timeframe without a fixed length keeps 30 minutes');
});
