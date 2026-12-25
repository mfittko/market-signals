import { test } from 'node:test';
import assert from 'node:assert/strict';
import { watcherEntries } from './watcher-merge.ts';

test('a pair list is read by the rule of Go, and a value that is no string has no entries', () => {
  assert.deepEqual(watcherEntries(' WTICO/USD , XAU/USD | H1 ,, '), ['WTICO/USD|M5', 'XAU/USD|H1']);
  for (const value of [undefined, null, '', 5, true, ['WTICO/USD|M5'], {}]) assert.deepEqual(watcherEntries(value), [], JSON.stringify(value));
});
