import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';

// Node does not know the path alias of the console.
registerHooks({ resolve: (name, context, next) => next(name.startsWith('@/') ? new URL(`../${name.slice(2)}.ts`, import.meta.url).href : name, context) });
const { pairsOf } = await import('./alerts.ts');

// The Go test of the candle keeper and the scheduler reads the same cases.
const cases = JSON.parse(readFileSync(new URL('../../internal/marketdata/testdata/watched-pairs.json', import.meta.url), 'utf8'));
for (const { name, settings, pairs } of cases) {
  test(`the console watches the pairs of Go: ${name}`, () => assert.deepEqual(pairsOf(settings).map((p) => p.join('|')).sort(), pairs));
}
