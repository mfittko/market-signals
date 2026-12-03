import { test } from 'node:test';
import assert from 'node:assert/strict';
import { isModelAgent, modeLabel } from './api.ts';

test('modeLabel names shadow mode', () => {
  assert.equal(modeLabel('shadow'), 'Shadow · agents advise, nothing is traded');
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
