import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { held, inTradingHours, oldTrade, timeMs, when } from './time.ts';

test('the trading hours are 9:30 to 16:00 in New York from Monday to Friday, in winter and in summer', () => {
  for (const [at, want] of [
    ['2026-01-05T14:29:59Z', false], ['2026-01-05T14:30:00Z', true], ['2026-01-05T20:59:59Z', true], ['2026-01-05T21:00:00Z', false], ['2026-01-06T05:00:00Z', false],
    ['2026-07-06T13:29:59Z', false], ['2026-07-06T13:30:00Z', true], ['2026-07-06T20:00:00Z', false],
    ['2026-01-02T15:00:00Z', true], ['2026-01-03T15:00:00Z', false], ['2026-01-04T15:00:00Z', false],
  ]) assert.equal(inTradingHours(Date.parse(at)), want, at);
});

test('held names hours only from one hour on', () => {
  for (const [minutes, want] of [[0, '0 min'], [59, '59 min'], [60, '1 h 0 min'], [1515, '25 h 15 min']]) assert.equal(held(minutes), want);
});

test('timeMs trims nanoseconds to milliseconds', () => {
  assert.equal(timeMs('2026-12-24T12:08:01.123456789Z'), Date.UTC(2026, 11, 24, 12, 8, 1, 123));
});

test('when reads a text and a number as the same moment', () => {
  assert.equal(when('2026-12-24T12:08:01.123456789Z'), when(Date.UTC(2026, 11, 24, 12, 8, 1)));
});

test('oldTrade names the weekday and time only of an Alpaca trade that is older than 15 minutes', () => {
  const now = Date.UTC(2026, 11, 30, 21, 0), text = (at) => when(at, { month: undefined, day: undefined, weekday: 'short' });
  for (const [symbol, at, old] of [
    ['ALP/GLD', '2026-12-30T20:45:00Z', false], ['ALP/GLD', '2026-12-30T20:44:59.999999999Z', true],
    ['ALP/GLD', '2026-12-30T20:45:00.000000001Z', false], ['ALP/GLD', null, false], ['ALP/GLD', undefined, false],
    ['MAS/GLD', '2026-12-29T20:00:00Z', false], ['ALA/GLD', '2026-12-29T20:00:00Z', false], ['XAU/USD', '2026-12-29T20:00:00Z', false],
  ]) assert.equal(oldTrade(symbol, at, now), old ? text(at) : undefined, `${symbol} ${at}`);
});

// Node reads the language and the zone of the browser when it starts, and the module reads the language of the app once, so each case needs its own process
test('dates and times follow the language of the app and not of the browser, with 24 hours, midnight as 00, and the year only on request', () => {
  const script = `globalThis.document = { documentElement: { lang: process.argv[1] } };
    const { day, time, when } = await import(${JSON.stringify(new URL('./time.ts', import.meta.url).href)});
    console.log([when('2026-12-24T13:08:00Z'), when('2026-12-24T00:05:00Z'), when('2026-12-24T13:08:00Z', { year: 'numeric' }), day('2026-12-24T13:08:00Z'), time('2026-12-24T00:05:00Z')].join('|'));`;
  // browsers and Node versions put a comma or a word before the time
  for (const [lang, browser, want] of [
    ['en', 'de_DE', /^Dec 24\D+13:08\|Dec 24\D+00:05\|Dec 24, 2026\D+13:08\|Dec 24\|00:05$/],
    ['es', 'en_US', /^24 dic\D+13:08\|24 dic\D+00:05\|24 dic 2026\D+13:08\|24 dic\|00:05$/],
    ['de', 'en_US', /^24\. Dez\.\D+13:08\|24\. Dez\.\D+00:05\|24\. Dez\. 2026\D+13:08\|24\. Dez\.\|00:05$/],
    ['fr', 'en_US', /^24 déc\.\D+13:08\|24 déc\.\D+00:05\|24 déc\. 2026\D+13:08\|24 déc\.\|00:05$/],
  ]) {
    const out = execFileSync(process.execPath, ['--input-type=module', '-e', script, lang], { encoding: 'utf8', timeout: 30_000, env: { ...process.env, LC_ALL: `${browser}.UTF-8`, TZ: 'UTC' } });
    assert.match(out.trim(), want);
  }
});
