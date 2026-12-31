import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { copilotPage, pageAddress, PAGES } from './copilot-pages.ts';

const map = JSON.parse(readFileSync(new URL('../../internal/chat/pages.json', import.meta.url), 'utf8'));

test('the page map of the api and the pages of the console are the same', () => {
  const run = copilotPage('/runs/12'); // it has no path of its own in PAGES
  const known = [...Object.values(PAGES), { ...run, title: 'Run' }].filter(({ page }) => page !== 'position');
  const list = (pages) => pages.map(([name, title]) => `${name}: ${title}`).sort();
  assert.deepEqual(list(map.map((p) => [p.name, p.title])), list(known.map((p) => [p.page, p.title])));
  const ids = { instrument: 'XAG/USD M5', run: '12' };
  for (const { name } of map) {
    const address = pageAddress(name, ids[name]);
    assert.equal(address && copilotPage(address.split('?')[0]).page, name, `${name} opens ${address}`);
  }
});

test('each link of the menu is a page of the map with the same title', () => {
  const [, links] = /const LINKS.*= \[\n([\s\S]*?)\n\];/.exec(readFileSync(new URL('../components/MainNav.tsx', import.meta.url), 'utf8'));
  for (const link of links.split('\n')) {
    const [, address, label] = /^ {2}\['([^']+)', '([^']+)', /.exec(link) ?? assert.fail(`unread link: ${link}`);
    assert.equal(map.find(({ name }) => pageAddress(name) === address)?.title, label, address);
  }
});

test('an opened page gets an address only for a known name and an id of its form', () => {
  for (const [page, id, address] of [
    ['desk', '', '/'],
    ['coverage', '', '/runs/coverage'],
    ['instrument', 'XAG/USD M5', '/instruments/xag-usd?granularity=M5'],
    ['run', '12', '/runs/12'],
    ['strategies', '', '/strategies'],
    ['strategies', 'Trend v2.1', '/strategies?name=Trend%20v2.1'],
    ...['orders', 'position', 'constructor', '', '/runs', 'https://example.com'].map((name) => [name, '']),
    ...['', 'XAG/USD', 'XAG/USD M05', '//example.com M5', '../runs M5', 'XAG/USD M5&t=1', 'XAG/USD/X M5'].map((id) => ['instrument', id]),
    ...['', '0', '012', '1/..', '9223372036854775808'].map((id) => ['run', id]),
    ...['../runs', 'a?b', 'x'.repeat(65)].map((id) => ['strategies', id]),
    ['runs', '1'],
  ]) assert.equal(pageAddress(page, id), address, `${page} ${id}`);
});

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
    ...['/runs/0', '/runs/007', '/runs/x', '/runs/9223372036854775808', '/portfolio/alpaca', '/nowhere', '/constructor'].map((p) => [p, undefined, 'catalogue', undefined, 'This page']),
  ]) {
    const got = copilotPage(path, strategy);
    assert.deepEqual([got.page, got.id, got.title], [page, id, title], path);
    assert.equal(got.sees === undefined, page === 'catalogue', path);
  }
});
