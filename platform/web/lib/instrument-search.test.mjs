import { afterEach, test } from 'node:test';
import assert from 'node:assert/strict';
import { askApi, mergeMatches, NO_SEARCH, startSearch, withoutShareKind } from './instrument-search.ts';

const settled = () => new Promise((done) => setImmediate(done)); // the promises of an answer have run
// A search with a clock that stands still. answer and fail end its request.
const begin = (t, query) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const shown = [], asked = [];
  let answer, fail, signal;
  const ask = (q, s) => { asked.push(q); signal = s; return new Promise((resolve, reject) => { answer = resolve; fail = reject; }); };
  const search = startSearch(query, (s) => shown.push(s), ask);
  return { ...search, shown, asked, tick: (ms) => t.mock.timers.tick(ms), answer: (symbols) => { answer(symbols); return settled(); }, fail: () => { fail(new Error('down')); return settled(); }, ended: () => signal.aborted };
};
const open = (query) => ({ ...NO_SEARCH, query, open: true });

test('an early answer changes the list once', async (t) => {
  const s = begin(t, 'oil');
  s.tick(199);
  assert.deepEqual(s.asked, []);
  s.tick(1);
  assert.deepEqual(s.asked, ['oil']);
  s.tick(299);
  assert.deepEqual(s.shown, []);
  await s.answer(['A', 'B']);
  s.tick(5000);
  assert.deepEqual(s.shown, [{ ...NO_SEARCH, query: 'oil', symbols: ['A', 'B'] }]);
});

test('a later answer is marked, and it ends the wait', async (t) => {
  const s = begin(t, 'oil');
  s.tick(200);
  s.tick(300);
  assert.deepEqual(s.shown, [open('oil')]);
  await s.answer(['A']);
  s.tick(5000);
  assert.deepEqual(s.shown, [open('oil'), { ...NO_SEARCH, query: 'oil', symbols: ['A'], late: true }]);
});

test('a failure and 2 seconds without an answer both count as a failure', async (t) => {
  const early = begin(t, 'oil');
  early.tick(200);
  await early.fail();
  assert.deepEqual(early.shown, [{ ...NO_SEARCH, query: 'oil', failed: true }]);
  t.mock.timers.reset();
  const held = begin(t, 'oil');
  held.tick(200);
  held.tick(1999);
  assert.deepEqual(held.shown, [open('oil')]);
  held.tick(1);
  assert.ok(held.ended(), 'the request goes on');
  await held.answer(['A']);
  assert.deepEqual(held.shown, [open('oil'), { ...NO_SEARCH, query: 'oil', late: true, failed: true }]);
});

test('a stopped search shows nothing more', async (t) => {
  const s = begin(t, 'oil');
  s.tick(200);
  s.stop();
  await s.answer(['A']);
  s.tick(5000);
  assert.ok(s.ended());
  assert.deepEqual(s.shown, []);
  s.now();
  assert.deepEqual(s.asked, ['oil']);
});

test('Enter sends the request at once and only once', (t) => {
  const s = begin(t, 'oil');
  s.now();
  s.now();
  s.tick(1000);
  assert.deepEqual(s.asked, ['oil']);
});

test('an empty text and one above 60 characters cause no request', (t) => {
  for (const [query, requests] of [['', 0], ['ö'.repeat(61), 0], ['🛢'.repeat(60), 1]]) {
    const s = begin(t, query);
    s.tick(200);
    assert.equal(s.asked.length, requests, query);
    assert.deepEqual(s.shown, requests ? [] : [{ ...NO_SEARCH, query }]);
    t.mock.timers.reset();
  }
});

test('the api comes first in an early answer and last in a late one', () => {
  const symbols = ['C', 'B', 'X'];
  assert.deepEqual(mergeMatches(['A', 'B'], { ...NO_SEARCH, symbols }), ['C', 'B', 'X', 'A']);
  assert.deepEqual(mergeMatches(['A', 'B'], { ...NO_SEARCH, symbols, late: true }), ['A', 'B', 'C', 'X']);
  assert.deepEqual(mergeMatches(['A', 'B'], NO_SEARCH), ['A', 'B']);
});

test('the kind of the share stands before the addition of a stored name and is left out', () => {
  const added = (name) => `${name} (BRK.B, Alpaca, one exchange)`;
  for (const [name, want] of [['Apple Inc. Common Stock', 'Apple Inc.'], ['Commerce Bancshares, Inc. - Common Stock', 'Commerce Bancshares, Inc.'], ['First Class Navigation Class A Ordinary Shares', 'First Class Navigation'],
    ['Park Trust Common Shares of Beneficial Interest', 'Park Trust'], ['Tea Ltd. American Depositary Shares, each representing one (1) Class A Ordinary Share', 'Tea Ltd.'],
    ['Common Stock', 'Common Stock'], ['Class A Cars', 'Class A Cars'], ['Park Trust Common Stock Warrants', 'Park Trust Common Stock Warrants']]) {
    assert.equal(withoutShareKind(added(name)), added(want));
  }
  assert.equal(withoutShareKind('Gold'), 'Gold');
});

const { fetch } = globalThis;
afterEach(() => { globalThis.fetch = fetch; });
test('the request carries the text, and an answer without a list is a failure', async () => {
  const asked = [], { signal } = new AbortController();
  let body = { symbols: ['A'] };
  globalThis.fetch = async (url) => { asked.push(url); return Response.json(body); };
  assert.deepEqual(await askApi('s&p öl', signal), ['A']);
  assert.deepEqual(asked, ['/api/v1/search?q=s%26p%20%C3%B6l']);
  body = {};
  await assert.rejects(askApi('oil', signal));
  await assert.rejects(askApi('\ud800', signal)); // half of a sign cannot stand in an address
});
