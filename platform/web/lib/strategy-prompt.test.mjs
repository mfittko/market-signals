import { test } from 'node:test';
import assert from 'node:assert/strict';
import { STYLES, buildPrompt, withStyle } from './strategy-prompt.ts';

const style = (id) => STYLES.find((s) => s.id === id);
const answers = (id, more) => ({ name: 'Test', instrument: 'WTICO/USD', granularity: 'M5', direction: 'both', maxBars: 0, ...style(id), style: id, ...more });
const count = (text, part) => text.split(part).length - 1;
const VETO = 'Do not enter when the exhaustion axis vetoes the move.', TREND = 'Trade only with the higher-timeframe trend.';
const STALE = 'when the flip is stale', DISAGREES = 'when the higher-timeframe trend disagrees';

test('each style writes only the rules of its default options', () => {
  for (const [id, entryRules, hold] of [
    ['trend', ['Require ADX of at least 25.', 'Require a volume ratio of at least 1.', VETO, TREND], `Hold when any condition is unclear, ${STALE}, or ${DISAGREES}.`],
    ['breakout', ['Require ADX of at least 20.', 'Require a volume ratio of at least 1.3.', VETO, TREND], `Hold when any condition is unclear or ${DISAGREES}.`],
    ['reversion', [], 'Hold when any condition is unclear.'],
    ['blank', [VETO], 'Hold when any condition is unclear.'],
  ]) {
    const { entry, stop, rr } = style(id);
    assert.equal(buildPrompt(answers(id)), ['Strategy Test for WTICO/USD on M5. Trade long and short.', '', 'Entry:', ...[entry, ...entryRules].filter(Boolean).map((r) => `- ${r}`), '',
      'Risk:', `- Place the stop ${stop} ATR from the entry, and beyond the nearest 20-bar extreme when that is further.`, `- Set the target at ${rr} times the stop distance.`, '', hold].join('\n'), id);
  }
});

test('mean reversion states its entry and no rule that forbids it', () => {
  const prompt = buildPrompt(answers('reversion'));
  assert.ok(prompt.includes('- Enter against a stretched move when price is far from VWAP and RSI is above 70 for a short or below 30 for a long. An exhaustion veto confirms the stretched move and is not a reason to hold. Target a return toward VWAP.\n'));
  for (const rule of [VETO, STALE, TREND, 'higher-timeframe']) assert.equal(count(prompt, rule), 0, rule);
});

test('each option that is on adds its rule once', () => {
  for (const { id } of STYLES) for (const [option, off, on, rules] of [
    ['adx', 0, 30, ['Require ADX of at least 30.']],
    ['vol', 0, 1.5, ['Require a volume ratio of at least 1.5.']],
    ['exhaustion', false, true, [VETO]],
    ['htf', false, true, [TREND, DISAGREES]],
    ['maxBars', 0, 45, ['Close the trade after 45 one-minute bars (45 minutes) without progress.']],
  ]) for (const rule of rules) {
    assert.equal(count(buildPrompt(answers(id, { [option]: on })), rule), 1, `${id} with ${option}`);
    assert.equal(count(buildPrompt(answers(id, { [option]: off })), rule), 0, `${id} without ${option}`);
  }
});

test('a style keeps the entry rule that the user wrote', () => {
  const own = answers('reversion', { entry: 'MY OWN RULE', adx: 12 });
  assert.equal(withStyle(own, style('reversion')), own); // the selected style changes nothing
  const next = withStyle(own, style('trend'));
  assert.deepEqual([next.style, next.entry, next.adx], ['trend', 'MY OWN RULE', 25]);
  assert.equal(withStyle(answers('blank', { entry: 'MY OWN RULE' }), style('breakout')).entry, 'MY OWN RULE');
});

test('a new style replaces an untouched or empty entry rule and sets its options', () => {
  for (const entry of [style('trend').entry, '', '  ']) {
    const next = withStyle(answers('trend', { entry }), style('reversion'));
    assert.equal(next.entry, style('reversion').entry);
    assert.deepEqual([next.style, next.adx, next.vol, next.exhaustion, next.htf, next.stop, next.rr], ['reversion', 0, 0, false, false, 1, 1.5]);
  }
});
