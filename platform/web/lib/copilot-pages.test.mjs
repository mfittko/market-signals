import { test } from 'node:test';
import assert from 'node:assert/strict';
import { copilotPage } from './copilot-pages.ts';

test('each path gives the page name and the id that the api accepts', () => {
  for (const [path, strategy, page, id, title] of [
    ['/', undefined, 'desk', undefined, 'Desk'],
    ['/instruments/wtico-usd', undefined, 'instrument', undefined, 'Instrument'],
    ['/evaluation', undefined, 'evaluation', undefined, 'Evaluation'],
    ['/positions/7', undefined, 'position', undefined, 'Position'],
    ['/runs', undefined, 'runs', undefined, 'Runs'],
    ['/runs/coverage', undefined, 'coverage', undefined, 'Missed decisions'],
    ['/runs/12', 'trend-1', 'run', '12', 'Run 12'],
    ['/strategies', undefined, 'strategies', undefined, 'Strategies'],
    ['/strategies', 'Trend v2.1', 'strategies', 'Trend v2.1', 'Strategies, Trend v2.1'],
    ['/strategies', 'x'.repeat(64), 'strategies', 'x'.repeat(64), `Strategies, ${'x'.repeat(64)}`],
    // the api refuses these names and numbers, so the page counts without them
    ...['trend/2', 'Müller', 'ends with a space ', 'x'.repeat(65)].map((name) => ['/strategies', name, 'strategies', undefined, 'Strategies']),
    ...['/runs/0', '/runs/007', '/runs/x', '/runs/9223372036854775808', '/nowhere', '/constructor'].map((p) => [p, undefined, 'catalogue', undefined, 'This page']),
  ]) {
    const got = copilotPage(path, strategy);
    assert.deepEqual([got.page, got.id, got.title], [page, id, title], path);
    assert.equal(got.sees === undefined, page === 'catalogue', path);
  }
});
