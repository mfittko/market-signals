import { test, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { api, describe, engineDecision } from './api.ts';
import { ContractError, alertRulesSchema, cancelSchema, deskSchema, evaluationSchema, reviewsSchema, runDetailSchema, shadowSchema, swingSchema, watchesSchema } from './contract.ts';
import report from '../e2e/fixtures/evaluation.json' with { type: 'json' };

const realFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = realFetch; });

// Answers every fetch with one response; version null sends no X-MS-Contract header.
function stub(body, { version = '1', status = 200 } = {}) {
  const headers = { 'content-type': 'application/json' };
  if (version != null) headers['x-ms-contract'] = version;
  globalThis.fetch = async () => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers });
}

// Required fields plus three optional run objects (validation, proposal, strategy); the attempt and the
// event hold only their required fields. The table test below removes each required field in turn.
const OPTIONAL_RUN = ['validation', 'proposal', 'strategy'];
const detail = () => ({
  run: {
    id: 7, agentId: 'a1', snapshotId: 3, trigger: 'event', status: 'succeeded', attemptsMade: 1, maxAttempts: 3,
    followupsUsed: 0, cancelRequested: false, comparison: 'agree', usage: { promptTokens: 10 },
    createdAt: '2026-12-03T10:00:00Z', updatedAt: '2026-12-03T10:01:00Z',
    validation: { valid: true, reasons: [], freshnessSeconds: 4, priceUsed: 70.1, committed: false },
    proposal: { action: 'hold' },
    strategy: { name: 'trend', version: 2 },
  },
  agent: {
    id: 'a1', name: 'WTI scout', instrument: 'WTICO/USD', granularity: 'M5', runtime: 'llm',
    allowedTools: ['get_snapshot'], budgets: { maxToolCalls: 8 }, enabled: true,
  },
  snapshot: { id: 3, idemKey: 'k1', source: 'engine', event: 'flip', digest: 'd', takenAt: '2026-12-03T10:00:00Z', payload: { close: 1 } },
  attempts: [{
    id: 11, runId: 7, attemptNo: 1, workerId: 'w1', status: 'succeeded', toolCalls: 2, startedAt: '2026-12-03T10:00:01Z',
    usage: { promptTokens: 10 },
  }],
  events: [{ id: 21, runId: 7, kind: 'tool_call', payload: { tool: 'get_snapshot' }, at: '2026-12-03T10:00:02Z' }],
});

async function contractError(promise) {
  const e = await promise.then(() => null, (err) => err);
  assert.ok(e instanceof ContractError, `expected a ContractError, got ${e}`);
  return e;
}

test('evaluation preserves unavailable metrics, zero and infinite profit factor', async () => {
  stub(report);
  const data = await api('/evaluation', undefined, evaluationSchema);
  assert.equal(data.scoreboard[0].profitFactor, 'inf');
  assert.equal(data.scoreboard[0].avgLoss, null);
  assert.equal(data.baselines.flipFollowing.totalReturnPct, 0);
  assert.equal(data.baselines.flipFollowing.winRatePct, null);
  for (const bad of [
    { scoreboard: [{ ...report.scoreboard[0], profitFactor: 'Infinity' }] },
    { audit: [{ ...report.audit[0], decision: { action: 1 } }] },
    { audit: [{ ...report.audit[0], at: 'invalid' }] },
    { audit: [{ ...report.audit[0], skip: 1 }] },
    { baselines: { ...report.baselines, window: { ...report.baselines.window, from: 'invalid' } } },
    { baselines: { ...report.baselines, window: { ...report.baselines.window, to: 'invalid' } } },
    { axisExpectancy: { trend: { agree: { signals: 4 } } } },
    { stale: 'false' },
  ]) {
    stub({ ...report, ...bad });
    await contractError(api('/evaluation', undefined, evaluationSchema));
  }
});

test('the shadow comparison keeps an agent without a sample, and a malformed field fails closed', async () => {
  const check = { name: 'Trading days', value: '1', limit: '10', minimum: true, passed: false };
  const none = {
    id: 'b', name: 'Moved', instrument: 'XAU/USD', granularity: 'M5', missing: 0, late: 0, pending: 0, otherViolations: 1, otherDuplicates: 0,
    invalid: 0, recovered: 0, recoveredOk: 0, freshness: null, latency: null, costUsd: 0, checks: [],
  };
  const agent = { ...none, from: '2026-12-24T00:05:00Z', freshness: { median: 21, maximum: 40 }, latency: { median: 7.5, maximum: 20 }, costUsd: 0.25, checks: [check] };
  const read = (body) => { stub({ ok: true, start: '2026-12-24T00:00:00Z', events: 5, agents: [], ...body }); return api('/evaluation/shadow', undefined, shadowSchema); };
  assert.deepEqual((await read({ agents: [agent, none] })).agents, [agent, none]);
  for (const [bad, field] of [
    [{ start: 'soon' }, 'start'], [{ events: null }, 'events'], [{ agents: null }, 'agents'],
    [{ agents: [{ ...agent, from: null }] }, 'agents.0.from'], [{ agents: [{ ...agent, latency: undefined }] }, 'agents.0.latency'],
    [{ agents: [{ ...agent, freshness: { median: 1 } }] }, 'agents.0.freshness.maximum'], [{ agents: [{ ...agent, missing: -1 }] }, 'agents.0.missing'],
    [{ agents: [{ ...agent, checks: null }] }, 'agents.0.checks'], [{ agents: [{ ...agent, checks: [{ ...check, passed: 'false' }] }] }, 'agents.0.checks.0.passed'],
    [{ agents: [{ ...agent, checks: [{ ...check, minimum: undefined }] }] }, 'agents.0.checks.0.minimum'],
  ]) assert.equal((await contractError(read(bad))).field, field);
});

test('strategy reviews keep null numbers and the decision, and a malformed field fails closed', async () => {
  const entry = { name: 'Trend', version: 3, pairs: ['WTICO/USD|M5'], verdict: 'too early', reason: 'r', trades: 0, days: 0, meanR: null, excessR: null, decision: null };
  const decision = { checkpoint: 60, days: 63, meanR: 0.1, excessR: -0.2, excessRInterval: [-0.5, 0.1] };
  const review = { dueAt: '2026-01-10T06:00:00Z', reviewedAt: '2026-01-10T06:20:00.5Z', balanceResetAt: null, entries: [entry, { ...entry, decision }] };
  const read = (r) => { stub({ ok: true, reviews: [r] }); return api('/strategy-reviews', undefined, reviewsSchema); };
  assert.deepEqual((await read(review)).reviews, [review]);
  for (const [bad, field] of [
    [{ reviewedAt: 'soon' }, 'reviewedAt'], [{ balanceResetAt: undefined }, 'balanceResetAt'], [{ entries: {} }, 'entries'],
    [{ entries: [{ ...entry, verdict: null }] }, 'entries.0.verdict'],
    [{ entries: [{ ...entry, decision: { ...decision, excessRInterval: [0.1] } }] }, 'entries.0.decision.excessRInterval'],
  ]) assert.equal((await contractError(read({ ...review, ...bad }))).field, `reviews.0.${field}`);
});

test('swing trades accept a start time with an offset and null prices, and a malformed field fails closed', async () => {
  const trade = { instrument: 'DE30/EUR', entryTime: '2025-12-01T17:00:00-05:00', entryPrice: null, price: null };
  const body = { ok: true, trades: [trade, { ...trade, entryTime: '2025-12-01T22:00:00Z', entryPrice: 24000, price: 24144 }], error: null };
  stub(body);
  assert.deepEqual((await api('/swing-trades', undefined, swingSchema)).trades, body.trades);
  for (const [field, bad] of [['instrument', 7], ['entryTime', undefined], ['entryTime', 'soon'], ['entryPrice', '24000'], ['price', undefined]]) {
    stub({ ...body, trades: [{ ...trade, [field]: bad }] });
    assert.equal((await contractError(api('/swing-trades', undefined, swingSchema))).field, `trades.0.${field}`);
  }
  stub({ ...body, error: 5 });
  assert.equal((await contractError(api('/swing-trades', undefined, swingSchema))).field, 'error');
});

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
    ...Object.keys(detail().run).filter((k) => !OPTIONAL_RUN.includes(k)).map((k) => ['run', k]),
    ...['agent', 'snapshot'].flatMap((part) => Object.keys(detail()[part]).map((k) => [part, k])),
    ...['id', 'runId', 'attemptNo', 'workerId', 'status', 'toolCalls', 'startedAt', 'usage'].map((k) => ['attempts', '0', k]),
    ...['id', 'runId', 'kind', 'payload', 'at'].map((k) => ['events', '0', k]),
    ...['valid', 'reasons', 'freshnessSeconds', 'priceUsed', 'committed'].map((k) => ['run', 'validation', k]),
    ['run', 'proposal', 'action'],
    ...['name', 'version'].map((k) => ['run', 'strategy', k]),
  ];
  for (const path of fields) {
    const body = detail();
    const parent = path.slice(0, -1).reduce((o, k) => o[k], body);
    delete parent[path.at(-1)];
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

test('a legacy decision with a malformed field parses as no engine decision', async () => {
  const malformed = [
    { action: 'open', side: 'long', notional: '120' },
    { decision: { action: 'open', notional: '120' }, executed: null, error: null },
    { decision: { action: 'hold', positionId: 'n/a', reasoning: 'wait' }, executed: null, error: null },
    { error: 5 },
  ];
  for (const legacy of malformed) {
    const body = detail();
    body.run.legacyDecision = legacy;
    stub(body);
    const { run } = await api('/runs/7', undefined, runDetailSchema);
    assert.equal(run.status, 'succeeded');
    assert.equal(run.legacyDecision, undefined);
    assert.equal(engineDecision(run), undefined);
  }
});

test('wrapped, bare and null-field legacy decisions parse into the engine decision', async () => {
  const cases = [
    [{ decision: { action: 'open', side: 'long', notional: 120, stop: 69, target: null }, executed: { id: 4 }, error: null }, 'open long 120.00'],
    [{ action: 'close', positionId: 4, reasoning: 'r' }, 'close #4'],
    [{ decision: { action: 'hold', side: null, notional: null, stop: null, target: null, positionId: null, reasoning: 'wait' }, executed: null, error: 'execution rejected: x' }, 'hold'],
    [{ decision: null, executed: null, error: 'malformed decision' }, ''],
  ];
  for (const [legacy, shown] of cases) {
    const body = detail();
    body.run.legacyDecision = legacy;
    stub(body);
    const { run } = await api('/runs/7', undefined, runDetailSchema);
    assert.equal(describe(engineDecision(run)), shown);
    assert.equal(run.legacyDecision.error, legacy.error ?? undefined);
  }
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

const SUMS = { realized: -50, trades: 2, wins: 1 };
test('a desk response keeps the sums of the closed trades, and a missing sum fails closed', async () => {
  stub({ ...SUMS, instruments: [] });
  assert.deepEqual(await api('/desk', undefined, deskSchema), { ...SUMS, instruments: [] });
  for (const field of Object.keys(SUMS)) {
    stub({ ...SUMS, instruments: [], [field]: undefined });
    assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, field);
  }
});

test('a desk response parses and an unknown desk agent status or runtime fails closed', async () => {
  const agent = { id: 'a1', name: 'WTI scout', granularity: 'M5', runtime: 'llm', enabled: true, legacy: false, lastRunId: 7, lastStatus: 'running', lastAt: '2026-12-03T10:00:00Z' };
  const row = { symbol: 'WTICO/USD', slug: 'wtico-usd', name: 'WTI', market: 'commodities', granularities: ['M5'], live: true, signals: 1, trades: 0, wins: 0, realized: 0, agents: [agent] };
  stub({ ...SUMS, instruments: [row] });
  assert.equal((await api('/desk', undefined, deskSchema)).instruments[0].agents[0].runtime, 'llm');
  stub({ ...SUMS, instruments: [{ ...row, agents: [{ ...agent, runtime: 'remote' }] }] });
  assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, 'instruments.0.agents.0.runtime');
  stub({ ...SUMS, instruments: [{ ...row, agents: [{ ...agent, lastStatus: 'half_done' }] }] });
  assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, 'instruments.0.agents.0.lastStatus');
});

test('a desk agent keeps the proposal and the validation of its last run, and null there fails closed', async () => {
  const last = { lastProposal: { action: 'open', side: 'long', stop: 99, reasoning: 'Trend is up.' }, lastValidation: { valid: false, reasons: ['the price is stale'], freshnessSeconds: 3, priceUsed: 93.02, committed: false } };
  const agent = { id: 'a1', name: 'WTI scout', granularity: 'M5', runtime: 'llm', enabled: true, legacy: false, lastRunId: 7, lastStatus: 'succeeded', lastAt: '2026-12-03T10:00:00Z', ...last };
  const row = { symbol: 'WTICO/USD', slug: 'wtico-usd', name: 'WTI', market: 'commodities', granularities: ['M5'], signals: 1, trades: 0, wins: 0, realized: 0, agents: [agent] };
  stub({ ...SUMS, instruments: [row] });
  const { lastProposal, lastValidation } = (await api('/desk', undefined, deskSchema)).instruments[0].agents[0];
  assert.deepEqual({ lastProposal, lastValidation }, last);
  for (const field of Object.keys(last)) {
    stub({ ...SUMS, instruments: [{ ...row, agents: [{ ...agent, [field]: null }] }] });
    assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, `instruments.0.agents.0.${field}`);
  }
});

test('a desk row keeps stale through parsing and a non-boolean stale fails closed', async () => {
  const row = { symbol: 'WTICO/USD', slug: 'wtico-usd', name: 'WTI', market: 'commodities', granularities: ['M5'], live: true, stale: true, signals: 1, trades: 0, wins: 0, realized: 0, agents: [] };
  stub({ ...SUMS, instruments: [row] });
  assert.equal((await api('/desk', undefined, deskSchema)).instruments[0].stale, true);
  stub({ ...SUMS, instruments: [{ ...row, stale: 'yes' }] });
  assert.equal((await contractError(api('/desk', undefined, deskSchema))).field, 'instruments.0.stale');
});

test('an alert rule keeps unknown condition fields, and an unknown state or a missing threshold fails closed', async () => {
  const rule = {
    id: 3, version: 1, instrument: 'WTICO/USD', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: '2026-12-29T10:00:00Z',
    conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0, later: 'x' }], muted: false, state: 'active', reason: '', lastFire: null,
  };
  const read = (r) => { stub({ ok: true, rules: [r] }); return api('/alert-rules', undefined, alertRulesSchema); };
  for (const r of [rule, { ...rule, mutedByCopilot: true }]) assert.deepEqual((await read(r)).rules, [r]);
  assert.equal((await contractError(read({ ...rule, mutedByCopilot: 'yes' }))).field, 'rules.0.mutedByCopilot');
  assert.equal((await contractError(read({ ...rule, state: 'paused' }))).field, 'rules.0.state');
  assert.equal((await contractError(read({ ...rule, conditions: [{ kind: 'rsi' }] }))).field, 'rules.0.conditions.0.threshold');
});

test('a fired alert rule keeps the delivery of its last fire, and a fire without the field fails closed', async () => {
  const fire = { barTime: '2026-12-22T10:00:00Z', close: 91.5 };
  const read = (lastFire) => {
    stub({ ok: true, rules: [{ id: 3, version: 1, instrument: 'WTICO/USD', timeframe: 'M5', conditions: [], cooldownBars: 5, mode: 'once', expiresAt: '2026-12-22T10:05:00Z', muted: false, state: 'fired', reason: '', lastFire }] });
    return api('/alert-rules', undefined, alertRulesSchema);
  };
  for (const delivery of ['', 'pending', 'sent', 'failed']) {
    const [rule] = (await read({ ...fire, delivery })).rules;
    assert.equal(rule.state, 'fired');
    assert.deepEqual(rule.lastFire, { ...fire, delivery });
  }
  assert.equal((await contractError(read(fire))).field, 'rules.0.lastFire.delivery');
});

test('a watch keeps its events, and an unknown state, no impulse or an event without its delivery fails closed', async () => {
  const at = '2026-10-01T06:08:00.000000000Z';
  const event = { time: at, close: 92.182, decision: 'reversal', text: 'WTICO/USD UP again', delivery: 'sent', inputs: { judged: { signal: 'sell' }, impulseOpen: null } };
  const watch = {
    id: 1, instrument: 'WTICO/USD', openedAt: at, deadline: at, hardDeadline: at, state: 'concluded', outcome: 'reversal',
    triggers: [{ granularity: 'M1', barTime: at, signal: 'buy', arrivedAt: at }], events: [event, { ...event, delivery: '', inputs: { ...event.inputs, impulseOpen: 91.5, muted: 'thin hour' } }],
  };
  const read = (w) => { stub({ ok: true, watches: [w] }); return api('/watches', undefined, watchesSchema); };
  assert.deepEqual((await read(watch)).watches, [watch]);
  assert.equal((await contractError(read({ ...watch, state: 'paused' }))).field, 'watches.0.state');
  assert.equal((await contractError(read({ ...watch, triggers: [] }))).field, 'watches.0.triggers');
  assert.equal((await contractError(read({ ...watch, events: [{ ...event, delivery: undefined }] }))).field, 'watches.0.events.0.delivery');
});

test('an error status keeps the api error, not a contract error', async () => {
  stub({ error: 'run not found', code: 'run_not_found' }, { status: 404, version: null });
  const e = await api('/runs/7', undefined, runDetailSchema).then(() => null, (err) => err);
  assert.ok(!(e instanceof ContractError));
  assert.equal(e.status, 404);
  assert.equal(e.message, 'run not found');
  assert.equal(e.code, 'run_not_found');
  assert.deepEqual(e.body, { error: 'run not found', code: 'run_not_found' });
});

test('cancel with contract version 2 is a ContractError', async () => {
  stub({ ok: true }, { version: '2' });
  assert.equal((await contractError(api('/runs/7/cancel', { method: 'POST' }, cancelSchema))).field, 'X-MS-Contract');
});

test('a non-JSON 200 on cancel is a ContractError', async () => {
  stub('<html>proxy error</html>');
  assert.equal((await contractError(api('/runs/7/cancel', { method: 'POST' }, cancelSchema))).field, 'body');
});

test('a call without a schema keeps returning the body unchecked', async () => {
  stub({ anything: true }, { version: null });
  assert.deepEqual(await api('/settings'), { anything: true });
});
