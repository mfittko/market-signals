import { test, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { api } from './api.ts';
import { ContractError, deskSchema, runDetailSchema } from './contract.ts';

const realFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = realFetch; });

// Answers every fetch with one response; version null sends no X-MS-Contract header.
function stub(body, { version = '1', status = 200 } = {}) {
  const headers = { 'content-type': 'application/json' };
  if (version != null) headers['x-ms-contract'] = version;
  globalThis.fetch = async () => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers });
}

// Only required fields, so the table test below can remove each one in turn.
const detail = () => ({
  run: {
    id: 7, agentId: 'a1', snapshotId: 3, trigger: 'event', status: 'succeeded', attemptsMade: 1, maxAttempts: 3,
    followupsUsed: 0, cancelRequested: false, comparison: 'agree', usage: { promptTokens: 10 },
    createdAt: '2026-12-03T10:00:00Z', updatedAt: '2026-12-03T10:01:00Z',
  },
  agent: {
    id: 'a1', name: 'WTI scout', instrument: 'WTICO/USD', granularity: 'M5', runtime: 'llm',
    allowedTools: ['get_snapshot'], budgets: { maxToolCalls: 8 }, enabled: true,
  },
  snapshot: { id: 3, idemKey: 'k1', source: 'engine', event: 'flip', digest: 'd', takenAt: '2026-12-03T10:00:00Z', payload: { close: 1 } },
  attempts: [],
  events: [],
});

async function contractError(promise) {
  const e = await promise.then(() => null, (err) => err);
  assert.ok(e instanceof ContractError, `expected a ContractError, got ${e}`);
  return e;
}

test('a valid run detail parses', async () => {
  stub(detail());
  const d = await api('/runs/7', undefined, runDetailSchema);
  assert.equal(d.run.status, 'succeeded');
  assert.equal(d.agent.runtime, 'llm');
});

test('a non-JSON body on a pilot path is a ContractError', async () => {
  stub('<html>proxy error</html>');
  const e = await contractError(api('/runs/7', undefined, runDetailSchema));
  assert.equal(e.field, 'body');
});

test('each missing required run detail field is a ContractError that names the field', async () => {
  const fields = [
    ...Object.keys(detail()).map((k) => [k]),
    ...['run', 'agent', 'snapshot'].flatMap((part) => Object.keys(detail()[part]).map((k) => [part, k])),
  ];
  for (const path of fields) {
    const body = detail();
    if (path.length === 1) delete body[path[0]];
    else delete body[path[0]][path[1]];
    stub(body);
    const e = await contractError(api('/runs/7', undefined, runDetailSchema));
    assert.equal(e.field, path.join('.'));
    assert.match(e.message, new RegExp(`\\b${path.join('\\.')}\\b`));
  }
});

test('an unknown run status fails closed', async () => {
  const body = detail();
  body.run.status = 'half_done';
  stub(body);
  assert.equal((await contractError(api('/runs/7', undefined, runDetailSchema))).field, 'run.status');
});

test('an unknown agent runtime fails closed', async () => {
  const body = detail();
  body.agent.runtime = 'remote';
  stub(body);
  assert.equal((await contractError(api('/runs/7', undefined, runDetailSchema))).field, 'agent.runtime');
});

test('a malformed validation.committed fails closed', async () => {
  const body = detail();
  body.run.validation = { valid: true, reasons: [], freshnessSeconds: 1, priceUsed: 70, committed: 'yes' };
  stub(body);
  assert.equal((await contractError(api('/runs/7', undefined, runDetailSchema))).field, 'run.validation.committed');
});

test('an unknown comparison value parses', async () => {
  const body = detail();
  body.run.comparison = 'partly_agrees';
  stub(body);
  assert.equal((await api('/runs/7', undefined, runDetailSchema)).run.comparison, 'partly_agrees');
});

test('a proposal with an unknown action parses, so a rejected proposal still shows', async () => {
  const body = detail();
  body.run.proposal = { action: 'buy_everything', reasoning: 'r' };
  stub(body);
  assert.equal((await api('/runs/7', undefined, runDetailSchema)).run.proposal.action, 'buy_everything');
});

test('contract version 2 is a ContractError', async () => {
  stub(detail(), { version: '2' });
  const e = await contractError(api('/runs/7', undefined, runDetailSchema));
  assert.equal(e.field, 'X-MS-Contract');
  assert.match(e.message, /version 2/);
});

test('a response without a contract version is a ContractError', async () => {
  stub(detail(), { version: null });
  assert.equal((await contractError(api('/runs/7', undefined, runDetailSchema))).field, 'X-MS-Contract');
});

test('an additive unknown field with version 1 parses', async () => {
  const body = detail();
  body.run.newField = 'later';
  body.extra = { any: 1 };
  stub(body);
  assert.equal((await api('/runs/7', undefined, runDetailSchema)).run.id, 7);
});

test('the compatibility message names the path and the recovery', async () => {
  stub(detail(), { version: '2' });
  const e = await contractError(api('/runs/7', undefined, runDetailSchema));
  assert.match(e.message, /\/runs\/7/);
  assert.match(e.message, /Rebuild and restart the console and the api from one commit\./);
});

test('a desk response parses and an unknown desk agent status or runtime fails closed', async () => {
  const agent = { id: 'a1', name: 'WTI scout', granularity: 'M5', runtime: 'llm', enabled: true, legacy: false, lastRunId: 7, lastStatus: 'running', lastAt: '2026-12-03T10:00:00Z' };
  const row = { symbol: 'WTICO/USD', slug: 'wtico-usd', name: 'WTI', market: 'commodities', granularities: ['M5'], live: true, signals: 1, trades: 0, wins: 0, realized: 0, agents: [agent] };
  stub({ instruments: [row] });
  assert.equal((await api('/desk', undefined, deskSchema)).instruments[0].agents[0].runtime, 'llm');
  stub({ instruments: [{ ...row, agents: [{ ...agent, runtime: 'remote' }] }] });
  assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, 'instruments.0.agents.0.runtime');
  stub({ instruments: [{ ...row, agents: [{ ...agent, lastStatus: 'half_done' }] }] });
  assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, 'instruments.0.agents.0.lastStatus');
});

test('an error status keeps the api error, not a contract error', async () => {
  stub({ error: 'run not found' }, { status: 404, version: null });
  const e = await api('/runs/7', undefined, runDetailSchema).then(() => null, (err) => err);
  assert.ok(!(e instanceof ContractError));
  assert.equal(e.status, 404);
  assert.equal(e.message, 'run not found');
});

test('a call without a schema keeps returning the body unchecked', async () => {
  stub({ anything: true }, { version: null });
  assert.deepEqual(await api('/settings'), { anything: true });
});
