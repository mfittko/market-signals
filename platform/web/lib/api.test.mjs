import { test } from 'node:test';
import assert from 'node:assert/strict';
import { isModelAgent, modeLabel, slugOf } from './api.ts';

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
