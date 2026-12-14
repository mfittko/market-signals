import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readChat } from './chat-stream.ts';

const memory = { type: 'memory', id: 'm', content: 'Keep £', weight: '2' };
const frame = event => `data: ${JSON.stringify(event)}\n\n`;

test('reports progress in order and releases memory only with a committed reply', async () => {
  const events = [
    { type: 'thread', id: 'go:thread:a/b', title: 'Market' },
    { type: 'turn', id: 'message:1' },
    { type: 'tool', name: 'save_memory', state: 'running' },
    { type: 'tool', name: 'save_memory', state: 'done' },
    { type: 'delta', text: '£' },
  ];
  const data = Buffer.from([...events, memory, { type: 'done', reply: 'Saved draft' }].map(frame).join(''));
  const split = data.indexOf('£') + 1;
  const stream = new ReadableStream({ start(c) { c.enqueue(data.subarray(0, split)); c.enqueue(data.subarray(split)); c.close(); } });
  const seen = [];
  const result = await readChat(stream, new AbortController().signal, e => seen.push(e));
  assert.deepEqual(seen, events);
  assert.deepEqual(result, { reply: 'Saved draft', memories: [memory] });
});

test('missing done, server errors and malformed frames never expose pending proposals', async () => {
  for (const [end, reason] of [['', /interrupted/], [frame({ type: 'error', error: 'failed' }), /failed/],
    [frame({ type: 'thread', id: 1, title: 'bad' }), /invalid/i], ['data: {\n\n', /invalid/i]]) {
    await assert.rejects(readChat(new Response(frame(memory) + end).body, new AbortController().signal, assert.fail), reason);
  }
});

test('an aborted read ignores late frames even when the stream still delivers data', async () => {
  const controller = new AbortController();
  const result = readChat(new Response(frame({ type: 'done', reply: 'stale' })).body, controller.signal, assert.fail);
  controller.abort();
  await assert.rejects(result, { name: 'AbortError' });
});
