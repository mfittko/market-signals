import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findItems, groupOf, isMine, keepOrder, marksOf, needCount, onlyStopped, rankItems, readText, sectionsOf, shortName, viewsOf } from './desk-order.ts';

const { markets } = JSON.parse(readFileSync(new URL('../../../config/candle-symbols.json', import.meta.url), 'utf8'));
const OANDA = Object.entries(markets).flatMap(([market, list]) => list.map((r) => ({ ...r, market })));
const row = (symbol, market = 'commodities', name = symbol) => ({ symbol, name, market });
const item = (symbol, more = {}, market, name) => ({ row: row(symbol, market, name), paper: false, attention: false, stopped: false, paused: false, signalAt: 0, favourite: -1, used: false, ...more });
const names = (list) => list.map((i) => i.row.symbol).join();
const shown = (sections) => sections.map((s) => `${s.name} ${s.count}${s.above ? `, ${s.above} above` : ''}: ${names(s.items)}`);

// each reason in the order of the sections, with the section that it leads to
const REASONS = [
  [{ paper: true }, 'Needs you'], [{ attention: true }, 'Needs you'], [{ stopped: true }, 'Needs you'], [{ paused: true }, 'Needs you'],
  [{ signalAt: 5 }, 'New signals, last hour'], [{ favourite: 0 }, 'Your instruments'], [{ used: true }, 'Your instruments'], [{}, 'Commodities'],
];

test('each reason leads to its section, and of two reasons the first one counts', () => {
  REASONS.forEach(([first, section], i) => {
    for (const [second] of REASONS.slice(i)) {
      const sections = sectionsOf(rankItems([item('A/USD', { ...second, ...first })]));
      assert.deepEqual(sections.map((s) => s.name), [section], JSON.stringify([first, second]));
      assert.equal(names(sections[0].items), 'A/USD');
    }
  });
});

test('the sections and their markets have the order of importance, each market shows once, and a heading counts those above', () => {
  const list = [...REASONS].reverse().map(([reason], i) => item(`${String.fromCharCode(65 + i)}/USD`, reason));
  assert.deepEqual(shown(sectionsOf(rankItems(list))), ['Needs you 4: H/USD,G/USD,F/USD,E/USD', 'New signals, last hour 1: D/USD', 'Your other instruments 2: C/USD,B/USD', 'Commodities 1, 7 above: A/USD']);
  assert.equal(needCount(rankItems(list)), 4);
});

test('new signals start with the newest, then with your instruments, and favourites keep their own order', () => {
  const list = [item('A/USD', { signalAt: 1 }), item('B/USD', { signalAt: 2 }), item('C/USD', { signalAt: 2, used: true }), item('D/USD', { favourite: 1 }), item('E/USD', { favourite: 0 })];
  assert.equal(names(rankItems(list)), 'C/USD,B/USD,A/USD,E/USD,D/USD');
});

test('the rest stands by category as in the answer of the api, and stocks from A to Z', () => {
  const list = [['MAS/TSLA', 'stocks'], ['ALP/SPY', 'funds'], ['ALP/AAPL', 'stocks'], ['X/USD', 'metals'], ['B/USD', 'commodities'], ['A/USD', 'commodities']].map(([symbol, market]) => item(symbol, {}, market));
  assert.deepEqual(shown(sectionsOf(rankItems(list))), ['Commodities 2: B/USD,A/USD', 'Funds 1: ALP/SPY', 'US stocks 2: ALP/AAPL,MAS/TSLA', 'Metals 1: X/USD']);
});

test('more than three markets that only have stopped prices stay in their sections and count as one', () => {
  const stopped = (n) => Array.from({ length: n }, (_, i) => item(`S${i}/USD`, { stopped: true, favourite: i ? -1 : 0 }));
  const others = [item('P/USD', { paper: true, stopped: true }), item('B/USD', { paused: true, stopped: true })];
  const three = rankItems([...stopped(3), ...others]), four = rankItems([...stopped(4), ...others]);
  assert.deepEqual(shown(sectionsOf(three)), ['Needs you 5: P/USD,S0/USD,S1/USD,S2/USD,B/USD']);
  assert.deepEqual(shown(sectionsOf(four)), ['Needs you 3: P/USD,B/USD', 'Your other instruments 1: S0/USD', 'Commodities 3, 3 above: S1/USD,S2/USD,S3/USD']);
  assert.deepEqual([needCount(three), needCount(four)], [5, 3]);
  assert.deepEqual(shown(sectionsOf(rankItems(stopped(4)))).slice(0, 2), ['Needs you 1: ', 'Your other instruments 1: S0/USD'], 'the line alone');
});

test('an order that rests keeps the places, the sections and the members of "Mine", and shows the new values', () => {
  const kept = rankItems([item('A/USD', { favourite: 0 }), item('B/USD'), item('C/USD'), item('GONE/USD')]);
  const now = rankItems([item('A/USD'), item('B/USD', { paper: true, used: true }), item('C/USD', { favourite: 0 }), item('NEW/USD', { paused: true })]), rests = keepOrder(kept, now);
  assert.deepEqual(shown(sectionsOf(rests)), ['Your instruments 1: A/USD', 'Commodities 3, 1 above: B/USD,C/USD,GONE/USD']);
  assert.deepEqual(rests.map((i) => [i.paper, i.favourite, i.mine]), [[false, -1, true], [true, -1, false], [false, 0, false], [false, -1, false]]);
  assert.equal(needCount(now), 2);
  // the line for the stopped prices stays too, and its number comes from the new values
  const stopped = (n) => rankItems(Array.from({ length: 5 }, (_, i) => item(`S${i}/USD`, { stopped: i < n }))), line = keepOrder(stopped(4), stopped(1));
  assert.deepEqual([needCount(line), line.filter((i) => i.folded).length, line.filter(onlyStopped).length], [1, 4, 1]);
});

test('a position without its market gives the section "Needs you"', () => {
  assert.deepEqual(shown(sectionsOf(rankItems([item('A/USD', { used: true })]), 2)), ['Needs you 2: ', 'Your other instruments 1: A/USD']);
  assert.equal(needCount(rankItems([]), 2), 2);
});

test('mine are favourites and used markets', () => {
  assert.deepEqual([{}, { favourite: 0 }, { used: true }].map((more) => isMine(item('A/USD', more))), [false, true, true]);
});

test('each commodity and index of the console has a group, and each category and group holds its markets', () => {
  const grouped = OANDA.filter((r) => ['commodities', 'indices'].includes(r.market));
  assert.equal(grouped.length, 14);
  assert.deepEqual(grouped.filter((r) => !groupOf(r)).map((r) => r.symbol), []);
  const rows = [...OANDA, row('ALP/AAPL', 'stocks'), row('ALP/SPY', 'funds'), row('SMOKE/TEST', 'test')];
  assert.deepEqual(viewsOf(rows).map((v) => `${v.name} ${rows.filter(v.has).length}`), ['All instruments 21', 'Commodities 6', 'Oil 2', 'Gas 1', 'Metals 3', 'Indices 8', 'US 3', 'Europe 3', 'Asia 2',
    'Currencies 3', 'Crypto 1', 'Funds 1', 'US stocks 1', 'Test 1']);
  assert.deepEqual(viewsOf([row('XAU/USD')]).map((v) => v.id), ['all', 'commodities', 'Metals'], 'an empty category or group shows');
});

test('the short names', () => {
  const short = (r) => { const { lead, second } = shortName(r); return `${lead}, ${second}`; };
  for (const r of OANDA) assert.equal(short(r), `${r.name}, ${r.symbol}`);
  for (const [symbol, name, want] of [
    ['ALP/SPY', 'S&P 500 fund (SPY, Alpaca, one exchange)', 'SPY, S&P 500 fund'], ['ALP/QQQ', 'Nasdaq 100 fund (QQQ, Alpaca, one exchange)', 'QQQ, Nasdaq 100 fund'],
    ['ALP/GLD', 'Gold fund (GLD, Alpaca, one exchange)', 'GLD, Gold fund'], ['ALP/USO', 'Oil fund (USO, Alpaca, one exchange)', 'USO, Oil fund'],
    ['ALP/AAPL', 'Apple Inc. Common Stock (AAPL, Alpaca, one exchange)', 'AAPL, Apple'], ['ALP/AMZN', 'Amazon.com, Inc. Common Stock (AMZN, Alpaca, one exchange)', 'AMZN, Amazon.com'],
    ['ALP/BRKB', 'Berkshire Hathaway Inc. Class B (BRK.B, Alpaca, one exchange)', 'BRK.B, Berkshire Hathaway Class B'],
    ['ALP/ABC', 'Alphabet (Holding) Corp. (ABC, Alpaca, one exchange)', 'ABC, Alphabet (Holding)'], ['ALP/F', 'Ford Motor', 'F, Ford Motor'],
  ]) assert.equal(short({ symbol, name }), want);
});

test('a search covers name, symbol, category and group, with a matching start of a ticker first', () => {
  const list = rankItems([...OANDA.map((r) => item(r.symbol, {}, r.market, r.name)), item('ALP/GLD', { favourite: 0 }, 'funds', 'Gold fund (GLD, Alpaca, one exchange)'),
    item('ALP/AAPL', {}, 'stocks', 'Apple Inc. Common Stock (AAPL, Alpaca, one exchange)'), item('ALP/PLTR', {}, 'stocks', 'Palantir (PLTR, Alpaca, one exchange)'),
    // as the api stores an added stock and an added fund
    item('ALP/BRKB', {}, 'stocks', 'Berkshire Hathaway Inc. Class B (BRK.B, Alpaca, one exchange)'), item('ALP/VOO', {}, 'funds', 'Vanguard S&P 500 ETF (VOO, Alpaca, one exchange)')]);
  for (const [query, want] of [['oil', 'BCO/USD,WTICO/USD'], ['gold', 'XAU/USD,ALP/GLD'], ['us stocks', 'ALP/AAPL,ALP/BRKB,ALP/PLTR'], ['pl', 'ALP/PLTR,XPT/USD,ALP/AAPL'], ['crypto btc', 'BTC/USD'], ['nothing', ''],
    ['aapl', 'ALP/AAPL'], ['brk.b', 'ALP/BRKB'], ['voo', 'ALP/VOO'], ['funds', 'ALP/GLD,ALP/VOO'], ['common', ''], ['class', '']]) {
    assert.equal(names(findItems(list, query)), want, query);
  }
  assert.deepEqual(viewsOf(list.map((i) => i.row)).slice(-2).map((v) => `${v.name}: ${names(list.filter((i) => v.has(i.row)))}`), ['Funds: ALP/GLD,ALP/VOO', 'US stocks: ALP/AAPL,ALP/BRKB,ALP/PLTR']);
});

test('a small tile shows each state of "Needs you" that is true, or else one mark, and its title names each other fact', () => {
  const texts = { signal: 'Sell', bot: 'Bot on', agents: 'Agents', trades: 'Closed trades' }, all = Object.values(texts).join();
  const tile = (state, facts = texts) => { const { marks, hidden } = marksOf(item('A/USD', state), facts); return `${marks}|${hidden}`; };
  for (const state of ['paper', 'attention', 'stopped', 'paused']) assert.equal(tile({ [state]: true, signalAt: 5 }), `${state}|${all}`);
  assert.equal(tile({ paused: true, stopped: true, attention: true, paper: true, signalAt: 5 }), `paper,attention,stopped,paused|${all}`);
  assert.equal(tile({ paused: true, paper: true }, { bot: undefined }), 'paper,paused|');
  assert.equal(tile({ signalAt: 5 }), 'signal|Bot on,Agents,Closed trades');
  assert.equal(tile({}), 'bot|Sell,Agents,Closed trades');
  assert.equal(tile({}, { ...texts, bot: undefined }), 'signal|Agents,Closed trades');
  assert.equal(tile({}, { agents: 'Agents' }), '|Agents');
  assert.equal(tile({}, {}), '|');
});

test('the text above the list names the first case that applies', () => {
  const reads = (...oks) => oks.map((ok, i) => [['instruments', 'positions', 'positions', 'bots'][i], ok]);
  assert.equal(readText(reads(true, true, true, true), true), 'Nothing needs you.');
  assert.equal(readText(reads(true, true, true, true), false), '');
  assert.equal(readText(reads(true, true, undefined, true), true), 'Checking positions, faults and bots.');
  assert.equal(readText(reads(true, false, undefined, true), true), 'Positions could not be read. This list can be incomplete.');
  assert.equal(readText(reads(true, false, false, false), true), 'Positions, bots could not be read. This list can be incomplete.');
});
