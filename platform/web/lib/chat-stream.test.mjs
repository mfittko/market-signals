import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readChat, readSpoken } from './chat-stream.ts';

const rule = {
  version: 1, instrument: 'WTICO/USD', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: '2026-12-29T10:00:00Z',
  conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }],
};
const stored = { ...rule, muted: false, lastFire: null };
const memory = { type: 'card', id: 'm', action: 'save_memory', object: 'Memory, weight 2', old: null, new: 'Keep £', notes: [] };
const deletion = { type: 'card', id: 'x', action: 'delete_alert_rule', object: 'Alert rule 3, WTICO/USD M5', old: stored, new: 'deleted', notes: ['You cannot undo it.'] };
const draft = { type: 'card', id: 'd', action: 'draft_alert_rule', object: 'WTICO/USD M5', old: null, new: rule, notes: [], watched: false };
const edit = { ...draft, object: 'Alert rule 3, WTICO/USD M5', old: stored };
const bot = { type: 'card', id: 'b', action: 'switch_bot', object: 'WTICO/USD M5', old: 'on', new: 'off', notes: ['The bot has no open position.'] };
const messages = { ...bot, action: 'switch_pair_messages', old: 'off', new: 'on', notes: ['The pair stays watched.'] };
const activation = { type: 'card', id: 'a', action: 'activate_strategy', object: 'oil-trend', old: 'v3', new: 'v5', notes: ['No agent and no bot that is on uses it now.'] };
const check = { type: 'card', id: 'c', action: 'start_check', object: 'WTI agent, WTICO/USD M5', old: null, new: 'one run', notes: ['The check makes no paid model call. Nothing is executed.'] };
const change = { type: 'change', id: '5', label: 'Alert rule 3, WTICO/USD M5', state: 'off' };
const frame = event => `data: ${JSON.stringify(event)}\n\n`;

test('reports progress in order and releases the card only with a committed reply', async () => {
  const events = [
    { type: 'thread', id: 'go:thread:a/b', title: 'Market' },
    { type: 'turn', id: 'message:1' },
    { type: 'tool', name: 'save_memory', state: 'running' },
    { type: 'tool', name: 'save_memory', state: 'done' },
    { type: 'open', page: 'instrument', id: 'XAG/USD M5', label: 'Silver, M5' },
    change,
    { type: 'delta', text: '£' },
  ];
  for (const card of [memory, deletion, { ...deletion, old: { ...stored, lastFire: '2026-12-28T09:55:00Z' } }, draft, edit, bot, messages, activation, { ...activation, old: null }, check]) {
    const data = Buffer.from([...events, card, { type: 'done', reply: 'Saved draft' }].map(frame).join(''));
    const split = data.indexOf('£') + 1;
    const stream = new ReadableStream({ start(c) { c.enqueue(data.subarray(0, split)); c.enqueue(data.subarray(split)); c.close(); } });
    const seen = [];
    const result = await readChat(stream, new AbortController().signal, e => seen.push(e));
    assert.deepEqual(seen, events);
    assert.deepEqual(result, { reply: 'Saved draft', card });
  }
});

test('a card with an unknown, a missing or a wrong field is refused', async () => {
  const wrong = [];
  for (const card of [activation, check]) wrong.push({ ...card, old: stored }, { ...card, old: 'on' }, { ...card, new: 'all agents' }, { ...card, state: 'halted' });
  for (const card of [memory, deletion, draft, edit, bot, messages, activation, check]) {
    wrong.push({ ...card, level: 10 }, { ...card, action: 'reset_balance' }, { ...card, notes: [5] });
    for (const key of Object.keys(card)) wrong.push({ ...card, [key]: undefined });
  }
  for (const card of [bot, messages]) wrong.push({ ...card, new: 'deleted' }, { ...card, old: null }, { ...card, old: stored }, { ...card, state: 'halted' });
  wrong.push({ ...memory, watched: true }, { ...deletion, new: rule }, { ...deletion, old: rule }, { ...draft, new: stored }, { ...draft, new: { ...rule, side: 'buy' } }, { ...edit, old: 'off' }, { ...edit, old: rule }, ...[{ state: 'active' }, { lastFire: undefined }, { lastFire: '' }, { lastFire: { barTime: '2026-12-28T09:55:00Z' } }].flatMap((part) => [deletion, edit].map((card) => ({ ...card, old: { ...stored, ...part } }))));
  for (const card of wrong) {
    const body = new Response(frame(card) + frame({ type: 'done', reply: 'ok' })).body;
    await assert.rejects(readChat(body, new AbortController().signal, assert.fail), /invalid/i, JSON.stringify(card));
  }
});

test('missing done, server errors and malformed frames never expose pending proposals', async () => {
  for (const [end, reason] of [['', /interrupted/], [frame({ type: 'error', error: 'failed' }), /failed/],
    [frame({ type: 'thread', id: 1, title: 'bad' }), /invalid/i], ['data: {\n\n', /invalid/i],
    [frame({ ...draft, new: { ...rule, conditions: [{ kind: 'rsi' }] } }) + frame({ type: 'done', reply: 'ok' }), /invalid/i]]) {
    await assert.rejects(readChat(new Response(frame(memory) + frame(draft) + end).body, new AbortController().signal, assert.fail), reason);
  }
});

test('a fill event holds a label and fields with a text, and one with another part is refused', async () => {
  const fill = { type: 'fill', label: 'Strategy text', fields: [{ field: 'Strategy prompt', value: '' }] }, done = frame({ type: 'done', reply: 'ok' });
  const seen = [];
  await readChat(new Response(frame(fill) + done).body, new AbortController().signal, e => seen.push(e));
  assert.deepEqual(seen, [fill]);
  for (const wrong of [{ save: true }, { label: '' }, { fields: [] }, { fields: undefined }, ...[{ value: 5 }, { value: undefined }, { field: '' }, { selector: 'input' }].map((part) => ({ fields: [{ ...fill.fields[0], ...part }] }))]) {
    await assert.rejects(readChat(new Response(frame({ ...fill, ...wrong }) + done).body, new AbortController().signal, assert.fail), /invalid/i, JSON.stringify(wrong));
  }
});

test('an open event with an unknown page or a malformed id is refused', async () => {
  for (const event of [{ page: 'orders' }, { page: 'https://example.com' }, { page: 'run', id: '../settings' }, { page: 'instrument', id: 'XAG/USD' }, { page: 'runs', label: '' }]) {
    const body = new Response(frame({ type: 'open', id: '', label: 'Page', ...event }) + frame({ type: 'done', reply: 'ok' })).body;
    await assert.rejects(readChat(body, new AbortController().signal, assert.fail), /invalid/i, JSON.stringify(event));
  }
});

test('a change event with a missing, wrong or unknown field is refused', async () => {
  for (const wrong of [{ id: undefined }, { id: 5 }, { id: '' }, { label: undefined }, { label: '' }, { state: undefined }, { state: 'deleted' }, { undo: '/api/v1/alert-rules/3' }]) {
    const body = new Response(frame({ ...change, ...wrong }) + frame({ type: 'done', reply: 'ok' })).body;
    await assert.rejects(readChat(body, new AbortController().signal, assert.fail), /invalid/i, JSON.stringify(wrong));
  }
});

test('voice reads the events of the chat and its own, and refuses each other message', () => {
  const question = { type: 'question', text: 'WTI?', page: 'desk', id: '', speechInterrupts: false };
  for (const event of [{ type: 'ready' }, { type: 'speech' }, { type: 'notice', text: 'Voice goes on.' }, question, { ...question, speechInterrupts: true }, { ...question, stopped: true }, change, activation, { type: 'delta', text: 'a' }, { type: 'done', reply: 'ok' }, { type: 'error', error: 'failed' }]) {
    assert.deepEqual(readSpoken(JSON.stringify(event)), event);
  }
  for (const wrong of [{ ...question, text: undefined }, { ...question, text: '' }, { ...question, page: undefined }, { ...question, id: undefined }, { ...question, speechInterrupts: undefined }, { ...question, speechInterrupts: 'on' }, { ...question, stopped: 'yes' },
    { type: 'notice' }, { type: 'notice', text: '' }, { type: 'ready', rate: 1 }, { type: 'other' }, { ...bot, new: 'deleted' }, { type: 'done' }]) {
    assert.throws(() => readSpoken(JSON.stringify(wrong)), JSON.stringify(wrong));
  }
  assert.throws(() => readSpoken('{'));
});

test('an aborted read ignores late frames even when the stream still delivers data', async () => {
  const controller = new AbortController();
  const result = readChat(new Response(frame({ type: 'done', reply: 'stale' })).body, controller.signal, assert.fail);
  controller.abort();
  await assert.rejects(result, { name: 'AbortError' });
});
