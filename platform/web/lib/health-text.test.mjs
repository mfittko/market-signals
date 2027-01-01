import { test } from 'node:test';
import assert from 'node:assert/strict';
import { priceStopped, systemStatus } from './health-text.ts';

const at = (h, m, day = 24) => new Date(2026, 11, day, h, m).toISOString();
const NOW = new Date(2026, 11, 24, 14, 0).getTime();
const gold = { symbol: 'XAU/USD', name: 'Gold', dataThrough: at(13, 5) };
const silver = { symbol: 'XAG/USD', name: 'Silver', dataThrough: at(12, 50) };
const rows = [gold, silver];
const health = (degraded = [], halted = false) => ({ degraded, halted });
const fault = (name, detail = 'raw detail') => ({ name, detail });
const lines = (degraded, halted, list = rows) => systemStatus(false, health(degraded, halted), list, NOW).lines;

test('each known fault reads as one plain sentence', () => {
  for (const [name, detail, want] of [
    ['worker_missing', 'no online worker offers runtime llm', 'Some agents cannot run, because no worker is online for them.'],
    ['model_cap_reached', 'model spend $5.00 of the $5.00 daily cap', 'The daily model budget is used up, so model calls stop until 00:00 UTC.'],
    ['feed_unreachable', 'the candle keeper could not fetch or store XAU/USD|M5', 'Gold gets no new prices since 13:05.'],
    ['feed_unreachable', 'the candle keeper has not finished a sweep for over 5 minutes', 'The price feed has stopped for all instruments.'],
    ['feed_unreachable', 'the candle keeper could not fetch or store XAU/USD|M5; the candle keeper has not finished a sweep for over 5 minutes', 'The price feed has stopped for all instruments.'],
    ['feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5, XAU/USD|H1, XAG/USD|M15', 'Gold gets no new prices since 13:05, Silver since 12:50.'],
    ['monitor_overdue', 'the position monitor has not judged', 'Open positions are not checked right now, so a stop or target can be missed.'],
    ['cycle_deadline', 'H1, M5: the last cycle passed its deadline', 'The last check of the instruments took too long for H1, M5.'],
    ['cycle_hook_error', 'M5: a cycle hook failed (alerts)', 'A step of the last check of the instruments failed for M5.'],
    ['cycle_overdue', 'M5: no cycle started or finished on time', 'The check of the instruments is late for M5.'],
    ['calendar_ends', 'the trading calendar of US funds and stocks ends on 2029-12-31; install a version with the next dates', 'The trading calendar of US funds and stocks needs its next dates, so install a newer version.'],
  ]) assert.deepEqual(lines([fault(name, detail)]), [want], name);
  assert.deepEqual(lines([], true), ['Paper trading is halted, so the bots open no new trades.']);
});

test('a changed price basis shows the sentence of the api and stops no other row', () => {
  const basis = 'The prices of ALP/USO M5 have changed their basis, for example after a split. Remove the instrument in Settings and add it again.';
  const pair = 'the candle keeper could not fetch or store XAU/USD|M5';
  const sweep = 'the candle keeper has not finished a sweep for over 5 minutes';
  for (const [detail, want, stopped] of [
    [basis, basis, false],
    [`${pair}; ${basis}`, `Gold gets no new prices since 13:05. ${basis}`, true],
    [`${sweep}; ${basis}`, `The price feed has stopped for all instruments. ${basis}`, true],
  ]) {
    assert.deepEqual(lines([fault('feed_unreachable', detail)]), [want]);
    assert.equal(priceStopped({ symbol: 'XAG/USD', stale: true }, [fault('feed_unreachable', detail)]), stopped, detail);
  }
});

test('a failing alert filter and an unknown fault show the detail of the api', () => {
  const filter = 'The alert filter gets no usable answer. The model provider is overloaded. Alerts go out unfiltered. The card "Model of the alert filter" in Settings, tab Models, shows and changes its model.';
  assert.deepEqual(lines([fault('filter_failing', filter)]), [filter]);
  assert.deepEqual(lines([fault('disk_full', 'the disk is full')]), ['the disk is full']);
  assert.deepEqual(lines([fault('constructor', 'an inherited name')]), ['an inherited name']);
});

test('the feed sentence names a day, a missing time and an unknown pair', () => {
  const feed = [fault('feed_age', 'behind for XAU/USD|M5')];
  assert.match(lines(feed, false, [{ ...gold, dataThrough: at(13, 5, 22) }])[0], /^Gold gets no new prices since .*22.*13:05\.$/);
  assert.deepEqual(lines(feed, false, [{ ...gold, dataThrough: undefined }]), ['Gold gets no new prices.']);
  assert.deepEqual(lines(feed, false, null), ['XAU/USD gets no new prices.']);
});

test('the faults keep the order of the api, halted trading is last and no sentence shows twice', () => {
  const same = 'behind for XAU/USD|M5';
  assert.deepEqual(lines([fault('monitor_overdue'), fault('feed_unreachable', same), fault('feed_age', same), fault('worker_missing')], true), [
    'Open positions are not checked right now, so a stop or target can be missed.',
    'Gold gets no new prices since 13:05.',
    'Some agents cannot run, because no worker is online for them.',
    'Paper trading is halted, so the bots open no new trades.',
  ]);
});

test('a switched off OANDA is named and is not healthy', () => {
  const state = (oandaOff) => systemStatus(false, { ...health(), oandaOff }, rows, NOW);
  assert.deepEqual(state(true), { ok: false, lines: ['OANDA is switched off, so its instruments get no new prices. Switch it on in Settings, tab Providers.'] });
  assert.equal(state(false).ok, true);
});

test('the first state that applies wins: lost, unknown, faults, healthy', () => {
  const faulty = health([fault('worker_missing')], true);
  for (const h of [undefined, null, faulty, health()]) {
    assert.deepEqual(systemStatus(true, h, rows, NOW), { ok: false, lines: ['No connection to the server. The data on this page can be old.'] });
  }
  assert.equal(systemStatus(false, undefined, rows, NOW), null, 'a status before the first answer');
  // a body without the fault list is no healthy answer
  for (const h of [null, {}]) assert.deepEqual(systemStatus(false, h, rows, NOW), { ok: false, lines: ['The system status could not be read.'] });
  assert.equal(systemStatus(false, faulty, rows, NOW).ok, false);
  assert.deepEqual(systemStatus(false, health(), rows, NOW), { ok: true, lines: ['All systems working'] });
  assert.equal(systemStatus(false, health([], null), rows, NOW).ok, true, 'an account without a state is not halted');
});

test('a failed read of the positions replaces the healthy text and is one more line beside the faults', () => {
  const failed = (lost, h) => systemStatus(lost, h, rows, NOW, true);
  const text = 'Positions could not be read';
  assert.deepEqual(failed(false, health()), { ok: false, lines: [text] });
  assert.deepEqual(failed(false, health([fault('worker_missing')], true)).lines, [
    'Some agents cannot run, because no worker is online for them.', 'Paper trading is halted, so the bots open no new trades.', text,
  ]);
  assert.deepEqual(failed(false, null).lines, ['The system status could not be read.', text]);
  assert.equal(failed(false, undefined), null, 'a status before the first health answer');
  assert.deepEqual(failed(true, health()).lines, ['No connection to the server. The data on this page can be old.']);
});

test('prices stopped for a named pair, and for a stale row while the keeper is stopped', () => {
  const named = (name) => [fault(name, 'could not fetch or store XAU/USD|M5')];
  const row = (symbol, stale) => ({ symbol, stale });
  for (const name of ['feed_unreachable', 'feed_age']) assert.equal(priceStopped(row('XAU/USD', false), named(name)), true, name);
  assert.equal(priceStopped(row('XAG/USD', true), named('feed_unreachable')), true);
  assert.equal(priceStopped(row('XAG/USD', false), named('feed_unreachable')), false);
  assert.equal(priceStopped(row('XAG/USD', true), named('feed_age')), false);
  assert.equal(priceStopped(row('AU/USD', false), named('feed_age')), false, 'part of a symbol matches');
  assert.equal(priceStopped(row('XAU/USD', true), []), false, 'a closed market');
  for (const none of [undefined, null]) assert.equal(priceStopped(row('XAU/USD', true), none), false, 'no fault list');
  assert.equal(priceStopped(row('XAU/USD', false), [fault('other', 'XAU/USD|M5')]), false);
});

test('a fault that names only other instruments stops a stale Alpaca row only during the trading hours of an unfinished sweep', () => {
  const night = Date.UTC(2026, 11, 30, 1), session = Date.UTC(2026, 11, 29, 16);
  const holiday = Date.UTC(2027, 0, 1, 16), afterEarlyClose = Date.UTC(2026, 11, 24, 19);
  const failing = (symbols) => fault('feed_unreachable', `the candle keeper could not fetch or store ${symbols.map((s) => `${s}|M5`).join(', ')}`);
  const sweep = fault('feed_unreachable', 'the candle keeper has not finished a sweep for over 5 minutes');
  const stopped = (symbol, faults, now, stale = true) => priceStopped({ symbol, stale }, faults, now);
  const others = [failing(['XAU/USD', 'ALP/QQQ'])];
  for (const [now, when] of [[night, 'at night'], [holiday, 'on a holiday'], [afterEarlyClose, 'after an early close'], [session, 'during the session']]) {
    assert.equal(stopped('ALP/SPY', others, now), false, when);
  }
  const unfinished = [fault('feed_unreachable', `${others[0].detail}; ${sweep.detail}`)];
  assert.equal(stopped('ALP/SPY', unfinished, session), true, 'an unfinished sweep during the session');
  assert.equal(stopped('ALP/SPY', unfinished, session, false), false, 'a row that is not stale');
  assert.equal(stopped('ALP/SPY', unfinished, night), false, 'an unfinished sweep at night');
  assert.equal(stopped('XAG/USD', others, night), true, 'an OANDA row');
  for (const stale of [true, false]) assert.equal(stopped('ALP/QQQ', others, night, stale), true, 'the fault names the row');
  assert.equal(stopped('ALP/SPY', [sweep], night), true, 'no fault names an instrument');
  assert.equal(stopped('ALP/SPY', [sweep, fault('feed_age', 'behind for XAU/USD|M5')], night), false, 'another fault names an instrument');
  assert.equal(stopped('ALP/SPY', [sweep, fault('filter_failing', 'XAU/USD|M5')], night), true, 'only a feed fault names instruments');
});
