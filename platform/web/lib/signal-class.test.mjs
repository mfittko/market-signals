import { test } from 'node:test';
import assert from 'node:assert/strict';
import { alertAt, filterFailed, fmtPrice, isAlerted, isMutedImpulse, notifiesSignal, signalName, verdictLabel } from './signal-class.ts';

const MIN = 60_000, HOUR = 60 * MIN;

test('each verdict has one label, and only a judged flip reads as passed', () => {
  const failed = 'filter error: gateway: timeout after 120 s';
  for (const [kind, verdict, reason, want] of [
    ['supertrend-flip', 'alert', 'The trend agrees.', 'Passed filter'],
    [undefined, 'alert', null, 'Passed filter'],
    ['supertrend-flip', 'alert', failed, 'Not judged, filter failed'],
    ['volume-impulse', 'alert', 'The volume is high.', 'No filter'],
    ['supertrend-flip', 'unfiltered', null, 'No filter'],
    ['supertrend-flip', 'suppress', failed, 'Suppressed'],
    ['volume-impulse', 'muted', null, 'Muted'],
    ['supertrend-flip', 'duplicate', null, 'Duplicate'],
    ['supertrend-flip', 'backfill', null, 'Backfilled'],
    ['volume-impulse', null, null, 'Not alerted'],
    ['supertrend-flip', undefined, null, 'Not alerted'],
  ]) assert.equal(verdictLabel({ kind, verdict, reason }), want, `${kind} ${verdict} ${reason}`);
  assert.deepEqual([failed, 'A filter error: none', null].map((reason) => filterFailed({ verdict: 'alert', reason })), [true, false, false]);
});

test('a price has 5 decimals below 10, 3 below 1000 and 1 above, and a difference takes the decimals of its price', () => {
  assert.deepEqual([1.16846, 9.99999, 10, 69.74, 999.5, 1000, -1.5].map((v) => fmtPrice(v)), ['1.16846', '9.99999', '10.000', '69.740', '999.500', '1000.0', '-1.50000']);
  assert.equal(fmtPrice(0.00012, 1.168), '0.00012');
  assert.equal(fmtPrice(0.15, 69.74), '0.150');
  // the five axis labels of a EUR/USD M5 chart
  const axis = Array.from({ length: 5 }, (_, i) => fmtPrice(1.1679 + (0.0021 * i) / 4));
  assert.equal(new Set(axis).size, 5, axis.join());
});

test('a signal name holds the type and the side, and an absent kind is a flip', () => {
  assert.equal(signalName({ kind: 'volume-impulse', signal: 'sell' }), 'Volume impulse, sell');
  assert.equal(signalName({ kind: 'supertrend-flip', signal: 'buy' }), 'Buy flip');
  assert.equal(signalName({ signal: 'sell' }), 'Sell flip');
});

test('the alert line holds the signals of its bar, a passed one first, and the price then', () => {
  const candles = [{ time: '2026-12-24T08:45:00.000000000Z', close: 69 }, { time: '2026-12-24T08:50:00.000000000Z', close: 70 }];
  const flip = { time: '2026-12-24T08:50:00.000000000Z', signal: 'sell', price: 69.9, verdict: 'suppress' };
  const impulse = { ...flip, kind: 'volume-impulse', price: 69.95, verdict: 'alert' };
  const signals = [flip, impulse, { ...flip, time: candles[0].time }];
  const at = (kind, rows = signals, t = '2026-12-24T08:50:00Z') => alertAt(t, kind, rows, candles);
  assert.deepEqual(at(null), { signals: [impulse, flip], price: 69.95 });
  assert.deepEqual(at('volume-impulse'), { signals: [impulse], price: 69.95 });
  assert.deepEqual(at('supertrend-flip'), { signals: [flip], price: 69.9 }, 'an absent kind is a flip');
  assert.deepEqual(at('alert-rule'), { signals: [], price: 70 }, 'the close of the bar');
  assert.deepEqual(at(null, [{ ...flip, price: null }]).price, 70, 'a signal without a price');
  assert.equal(at(null, signals, '2026-12-24T08:40:00Z'), null, 'a bar outside the candles');
});

test('a recent sent row notifies and a recent unsent row does not', () => {
  assert.equal(notifiesSignal({ notified: 1, granularity: 'M5' }, 5 * MIN), true);
  assert.equal(notifiesSignal({ notified: 0, granularity: 'M5' }, 5 * MIN), false);
});

test('an unfiltered row counts as passed', () => {
  assert.equal(isAlerted({ verdict: 'unfiltered' }), true);
});

test('only an impulse with the reason of a mute counts as muted', () => {
  const reason = 'recorded (notify off)';
  assert.deepEqual([
    { kind: 'volume-impulse', reason }, { kind: 'supertrend-flip', reason }, { reason },
    { kind: 'volume-impulse', reason: 'flip alert already sent' }, { kind: 'volume-impulse', reason: null },
  ].map(isMutedImpulse), [true, false, false, false, false]);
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
