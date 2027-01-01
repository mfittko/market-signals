import { test } from 'node:test';
import assert from 'node:assert/strict';
import { botGrans, hiddenOf, isModelAgent, keptGran, modeLabel, noSignals, slugOf } from './api.ts';

test('noSignals knows the markets of the new sources by symbol and by slug', () => {
  for (const market of ['ALP/SPY', 'alp-spy', 'ALA/SPY', 'mas-spy']) assert.equal(noSignals(market), true, market);
  for (const market of ['XAU/USD', 'xau-usd', 'ALPHA/USD', 'alpha-usd', 'USD/ALP', '']) assert.equal(noSignals(market), false, market);
});

test('a fund or stock of Alpaca offers M5, M15 and M30 for a bot, and an instrument of ALA or MAS offers none', () => {
  for (const [symbol, grans] of [['ALP/SPY', 'M5,M15,M30'], ['ALP/AAPL', 'M5,M15,M30'], ['ALA/SPY', ''], ['MAS/SPY', ''], ['XAU/USD', 'M1,M5,M15,H1'], ['ALPHA/USD', 'M1,M5,M15,H1']]) assert.equal(botGrans(symbol).join(), grans, symbol);
});

test('a change of the instrument keeps an offered timeframe and replaces each other one with M5', () => {
  for (const [symbol, gran, want] of [['ALP/SPY', 'M15', 'M15'], ['ALP/SPY', 'H1', 'M5'], ['ALP/SPY', 'M1', 'M5'], ['XAU/USD', 'M30', 'M5'], ['XAU/USD', 'H1', 'H1'], ['', 'M30', 'M30']]) assert.equal(keptGran(symbol, gran), want, `${symbol} ${gran}`);
});

test('hiddenOf keeps a list that the api accepts and counts each other value as not stored', () => {
  for (const list of [[], ['XAU/USD'], Array(200).fill('XAU/USD')]) assert.deepEqual(hiddenOf(list), list);
  for (const wrong of [undefined, 'XAU/USD', ['XAU/USD', 5], ['ALP/SPY'], ['XAU/USD', '/etc/passwd'], Array(201).fill('XAU/USD')]) assert.deepEqual(hiddenOf(wrong), [], JSON.stringify(wrong));
});

test('slugOf gives each symbol form the address of its page', () => {
  for (const [symbol, slug] of [['WTICO/USD', 'wtico-usd'], ['ALP/BRKB', 'alp-brkb'], ['ALP/F', 'alp-f'], ['ALP/BTCUSD', 'alp-btcusd']]) {
    assert.equal(slugOf(symbol), slug);
  }
});

test('modeLabel names shadow mode', () => {
  assert.equal(modeLabel('shadow'), 'Paper trading only');
});

test('modeLabel never falls back to a positive label', () => {
  for (const mode of ['paper', '', undefined]) assert.equal(modeLabel(mode), 'Mode unknown');
});

test('isModelAgent is true for the model-backed runtimes', () => {
  assert.equal(isModelAgent({ runtime: 'llm' }), true);
  assert.equal(isModelAgent({ runtime: 'claude-code' }), true);
});

test('isModelAgent is false for the mock runtime', () => {
  assert.equal(isModelAgent({ runtime: 'mock' }), false);
});
