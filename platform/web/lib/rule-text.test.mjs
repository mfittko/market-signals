import { test } from 'node:test';
import assert from 'node:assert/strict';
import { conditionText, localInput, modeText, ruleBody, ruleState } from './rule-text.ts';

test('every condition kind reads as plain words', () => {
  for (const [c, want] of [
    [{ kind: 'close_beyond', dir: 'below', level: 91.69 }, 'the bar closes below 91.69'],
    [{ kind: 'price_cross', dir: 'up', level: 90 }, 'the price reaches 90 from below'],
    [{ kind: 'price_cross', dir: 'down', level: 90 }, 'the price reaches 90 from above'],
    [{ kind: 'volume_ratio', threshold: 1.5 }, 'volume is at least 1.5 times the average of the 20 bars before'],
    [{ kind: 'rsi', comparator: '>=', threshold: 70 }, 'RSI is at least 70'],
    [{ kind: 'rsi', comparator: '<=', threshold: 0 }, 'RSI is at most 0'],
    [{ kind: 'ema_position', dir: 'above', reference: 'ema200' }, 'the bar closes above EMA 200'],
    [{ kind: 'extreme_distance', reference: 'high', threshold: 0.5 }, 'the bar closes at most 0.5 ATR below the 20-bar high'],
    [{ kind: 'extreme_distance', reference: 'low', threshold: 0.5 }, 'the bar closes at most 0.5 ATR above the 20-bar low'],
    [{ kind: 'extreme_distance', reference: 'high' }, 'the bar closes at the 20-bar high'],
    [{ kind: 'extreme_distance', reference: 'low' }, 'the bar closes at the 20-bar low'],
    [{ kind: 'fresh_flip' }, 'the supertrend flips'],
    [{ kind: 'fresh_flip', filter: 'any' }, 'the supertrend flips'],
    [{ kind: 'fresh_flip', filter: 'sell' }, 'the supertrend flips to sell'],
    [{ kind: 'impulse' }, 'a volume impulse appears'],
    [{ kind: 'impulse', filter: 'buy' }, 'a volume impulse up appears'],
    [{ kind: 'impulse', filter: 'sell' }, 'a volume impulse down appears'],
    [{ kind: 'news_escalation' }, 'news escalates'],
    [{ kind: 'later_kind' }, 'the condition later_kind matches'],
  ]) assert.equal(conditionText({ threshold: 0, ...c }), want);
});

test('a signed distance names the side of its reference', () => {
  const text = (comparator, threshold) => conditionText({ kind: 'atr_distance', reference: 'ema20', comparator, threshold });
  assert.equal(text('>=', 1), 'the bar closes at least 1 ATR above EMA 20');
  assert.equal(text('<=', 1), 'the bar closes at most 1 ATR above EMA 20, or below it');
  assert.equal(text('>=', -1), 'the bar closes at most 1 ATR below EMA 20, or above it');
  assert.equal(text('<=', -1), 'the bar closes at least 1 ATR below EMA 20');
  assert.equal(text('>=', 0), 'the bar closes at or above EMA 20');
  assert.equal(text('<=', 0), 'the bar closes at or below EMA 20');
  assert.equal(conditionText({ kind: 'atr_distance', reference: 'level', level: 90, comparator: '>=', threshold: 2 }), 'the bar closes at least 2 ATR above 90');
  assert.equal(conditionText({ kind: 'atr_distance', reference: 'vwap', comparator: '>=', threshold: 2 }), 'the bar closes at least 2 ATR above VWAP');
  assert.equal(conditionText({ kind: 'vwap_distance', comparator: '<=', threshold: -2 }), 'the bar closes at least 2 ATR below VWAP');
});

test('the mode names the cooldown of a repeating rule only', () => {
  assert.equal(modeText({ mode: 'once', cooldownBars: 5 }), 'Fires once');
  assert.equal(modeText({ mode: 'repeat', cooldownBars: 0 }), 'Fires on every match');
  assert.equal(modeText({ mode: 'repeat', cooldownBars: 1 }), 'Repeats, silent for 1 bar after a fire');
  assert.equal(modeText({ mode: 'repeat', cooldownBars: 5 }), 'Repeats, silent for 5 bars after a fire');
});

test('the state label follows the state first and then the reason', () => {
  const stateOf = (state, reason, kind = 'close_beyond') => ruleState({ state, reason, conditions: [{ kind: 'rsi' }, { kind }] });
  const label = (state, reason) => stateOf(state, reason).label;
  assert.equal(label('active', ''), 'Active');
  assert.equal(label('active', 'waiting for data'), 'Waiting for data');
  for (const reason of ['news_escalation disabled', 'pair not watched']) {
    for (const [state, want] of [['active', 'Disabled'], ['muted', 'Muted'], ['expired', 'Expired']]) {
      const { label, note } = stateOf(state, reason, 'news_escalation');
      assert.deepEqual([label, note], [want, 'News conditions are not available yet, so this rule never fires.']);
    }
  }
  assert.equal(label('active', 'pair not watched'), 'Not watched');
  assert.equal(label('muted', 'pair not watched'), 'Muted');
  assert.equal(label('expired', 'pair not watched'), 'Expired');
  assert.deepEqual(stateOf('fired', ''), { label: 'Fired', cls: '', note: undefined });
  assert.equal(label('fired', 'pair not watched'), 'Fired');
  for (const state of ['muted', 'fired']) assert.match(stateOf(state, 'pair not watched').note, /not watched/);
  // the hook leaves the last reason on an expired rule
  assert.deepEqual(stateOf('expired', 'waiting for data'), { label: 'Expired', cls: '', note: undefined });
  const other = stateOf('active', 'cooldownBars: must be at most 10000');
  assert.equal(other.label, 'Cannot fire');
  assert.match(other.note, /cooldownBars: must be at most 10000/);
});

const rule = {
  id: 3, version: 1, instrument: 'WTICO/USD', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: '2026-12-29T10:00:30.123456Z',
  conditions: [
    { kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 },
    { kind: 'atr_distance', reference: 'level', level: 90, comparator: '>=', threshold: 1.5 },
    { kind: 'fresh_flip', filter: 'sell', threshold: 0, later: 'x' },
  ],
  muted: true, state: 'muted', reason: '', lastFire: null,
};
const sent = (edits) => JSON.parse(JSON.stringify(ruleBody(rule, edits)));

test('a body without edits holds the stored rule and none of its read-only fields', () => {
  const { id, muted, state, reason, lastFire, ...stored } = rule;
  assert.deepEqual(sent({}), stored);
});

test('an edit changes its own field only', () => {
  const want = sent({});
  want.conditions[1].level = 92.5;
  want.conditions[1].threshold = 0;
  want.cooldownBars = 0;
  want.mode = 'repeat';
  want.expiresAt = new Date('2026-12-30T09:15').toISOString();
  assert.deepEqual(sent({ level1: '92.5', threshold1: '0', cooldown: '0', mode: 'repeat', expires: '2026-12-30T09:15' }), want);
});

test('a cleared number is sent as null and never as 0', () => {
  const body = sent({ level0: '', threshold1: '', cooldown: '' });
  assert.equal(body.conditions[0].level, null);
  assert.equal(body.conditions[1].threshold, null);
  assert.equal(body.cooldownBars, null);
});

test('the expiry field shows the local minute and reads back to the same minute', () => {
  const ms = Date.parse('2026-12-29T10:00:30Z');
  assert.equal(new Date(localInput(ms)).getTime(), ms - 30_000);
});
