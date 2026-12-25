import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mutedEntries, validPair, watcherEntries } from '../platform/web/lib/watcher-merge.ts';

// Go defaults the timeframe to M5 only when an entry has no separator.
test('a bare entry reads as M5, as Go reads it', () => {
  assert.deepEqual(watcherEntries('WTICO/USD, XAU/USD|H1'), ['WTICO/USD|M5', 'XAU/USD|H1']);
  assert.deepEqual(watcherEntries(' WTICO/USD | M5 '), ['WTICO/USD|M5']);
});
test('an empty timeframe after the separator is not M5, and case is kept', () => {
  assert.deepEqual(watcherEntries('WTICO/USD|, wtico/usd|M5'), ['WTICO/USD|', 'wtico/usd|M5']);
});
test('a missing or empty list, or a value that is no string, has no entry', () => {
  for (const list of [undefined, '', ' , ', null, 5, true, ['WTICO/USD|M5'], {}]) assert.deepEqual(watcherEntries(list), [], JSON.stringify(list));
});
test('a muted entry with more than one separator mutes no pair, as Go reads it', () => {
  for (const entry of ['WTICO/USD|M5', ' WTICO/USD | M5 ', 'WTICO/USD']) assert.deepEqual(mutedEntries(entry), ['WTICO/USD|M5'], entry);
  for (const entry of ['WTICO/USD|M5|x', 'WTICO/USD|M5|', undefined, 5]) assert.deepEqual(mutedEntries(entry), [], String(entry));
  assert.deepEqual(mutedEntries('WTICO/USD|M5|x, XAU/USD|H1'), ['XAU/USD|H1']);
});
test('only an instrument with a timeframe is a valid pair', () => {
  assert.equal(validPair('XAU/USD|M5'), true);
  for (const pair of ['XAU/USD|', '|M5', 'XAU/USD', 'XAU/USD|undefined,', 'A,B|M5']) assert.equal(validPair(pair), false, pair);
});
