import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

const SCRIPT = 'platform/deploy/heartbeat.mjs';
const TOKEN = 'made-up-token';
const HEALTHY = { degraded: [], backup: { ageSeconds: 60 } };
// for a process that must end before its first request
const UNUSED = 'http://127.0.0.1:1/';

const serve = async (t, handler) => {
  const server = createServer(handler).listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => { server.closeAllConnections(); server.close(); });
  return `http://127.0.0.1:${server.address().port}`;
};
// an address that refuses the connection, because its server is closed again
const refusing = async () => {
  const server = createServer().listen(0, '127.0.0.1');
  await once(server, 'listening');
  const { port } = server.address();
  server.close();
  await once(server, 'close');
  return `http://127.0.0.1:${port}`;
};
const healthStub = (t, body, status = 200) => serve(t, (req, res) => res.writeHead(status).end(JSON.stringify(body)));

// Each call takes the next answer; the last one repeats.
const receiver = async (t, answers = [(res) => res.end()]) => {
  const calls = [];
  const url = await serve(t, (req, res) => {
    calls.push(req.url);
    answers[Math.min(calls.length, answers.length) - 1](res);
  });
  return { url, address: `${url}/${TOKEN}`, calls };
};

// A short interval also shortens the time limit of a request, which is a sixth of it.
const start = (t, address, health, ...interval) => {
  const child = spawn(process.execPath, [SCRIPT, health, ...interval], { env: { MS_HEARTBEAT_URL: address } });
  const run = { child, log: '' };
  for (const out of [child.stdout, child.stderr]) out.on('data', (d) => { run.log += d; });
  t.after(() => {
    child.kill('SIGKILL');
    assert.ok(!run.log.includes(TOKEN) && !run.log.includes(new URL(address).host), `the log holds the address: ${run.log}`);
  });
  return run;
};

const until = async (run, what, ok) => {
  for (const end = Date.now() + 20_000; !ok(); await sleep(20)) {
    assert.ok(Date.now() < end && run.child.exitCode === null, `${what}; log: ${run.log}`);
  }
};

for (const [name, body] of [
  ['without a condition', HEALTHY],
  ['with a backup of exactly 26 hours', { ...HEALTHY, backup: { ageSeconds: 93_600 } }],
  ['with calendar_ends and model_cap_reached only', { ...HEALTHY, degraded: [{ name: 'calendar_ends' }, { name: 'model_cap_reached' }] }],
]) {
  test(`the heartbeat calls the address of a healthy copy ${name}`, async (t) => {
    const outside = await receiver(t);
    const run = start(t, outside.address, await healthStub(t, body));
    await until(run, 'no call arrived', () => outside.calls.length > 0);
    assert.deepEqual(outside.calls, [`/${TOKEN}`]);
    assert.equal(run.log, '');
  });
}

for (const [name, health, reason] of [
  ['health does not answer', refusing, 'health does not answer (ECONNREFUSED)'],
  ['health hangs', (t) => serve(t, () => {}), 'health does not answer (TimeoutError)'],
  ['health answers with an error', (t) => healthStub(t, HEALTHY, 500), 'health answers with status 500'],
  ['the answer is null', (t) => healthStub(t, null), 'health holds no list of conditions'],
  ['degraded is missing', (t) => healthStub(t, { ok: true }), 'health holds no list of conditions'],
  ['degraded is no list', (t) => healthStub(t, { ...HEALTHY, degraded: { length: 0 } }), 'health holds no list of conditions'],
  ['degraded lists another condition', (t) => healthStub(t, { ...HEALTHY, degraded: [{ name: 'calendar_ends' }, { name: 'feed_age' }, { name: 'worker_missing' }] }),
    'health lists feed_age, worker_missing\n'],
  ['degraded lists an entry without a name', (t) => healthStub(t, { ...HEALTHY, degraded: [null] }), 'health lists an unknown condition'],
  ['there is no backup', (t) => healthStub(t, { ...HEALTHY, backup: { ageSeconds: null } }), 'health shows no age of a backup'],
  ['the age of the backup is a text', (t) => healthStub(t, { ...HEALTHY, backup: { ageSeconds: '60' } }), 'health shows no age of a backup'],
  ['the object backup is missing', (t) => healthStub(t, { degraded: [] }), 'health shows no age of a backup'],
  ['the backup is older than 26 hours', (t) => healthStub(t, { ...HEALTHY, backup: { ageSeconds: 93_601 } }), 'the newest backup is older than 26 hours'],
]) {
  test(`the heartbeat makes no call and logs the reason when ${name}`, async (t) => {
    const outside = await receiver(t);
    const run = start(t, outside.address, await health(t), '3000');
    await until(run, `the log does not say: ${reason}`, () => run.log.includes(`no call: ${reason}`));
    assert.deepEqual(outside.calls, []);
  });
}

test('the heartbeat tries again after an error answer, a redirect and a receiver that never answers', async (t) => {
  const outside = await receiver(t, [
    (res) => res.writeHead(500).end(),
    (res) => res.writeHead(302, { location: '/followed' }).end(),
    () => {},
    (res) => res.end(),
  ]);
  const run = start(t, outside.address, await healthStub(t, HEALTHY), '3000');
  await until(run, 'the fourth call did not arrive', () => outside.calls.length === 4);
  assert.deepEqual(outside.calls, Array(4).fill(`/${TOKEN}`));
  assert.deepEqual(run.log.match(/the call failed: .*/g), [
    'the call failed: the outside service answers with status 500',
    'the call failed: the outside service answers with status 302',
    'the call failed: the outside service does not answer (TimeoutError)',
  ]);
});

test('the heartbeat goes on while nothing listens at the address', async (t) => {
  const run = start(t, `${await refusing()}/${TOKEN}`, await healthStub(t, HEALTHY), '3000');
  await until(run, 'the heartbeat did not try twice', () => run.log.split('the outside service does not answer (ECONNREFUSED)').length > 2);
});

for (const [name, address] of [
  ['is missing', undefined],
  ['is empty', ''],
  ['is no address', TOKEN],
  ['has another protocol', `ftp://127.0.0.1/${TOKEN}`],
  ['holds a password', `http://user:${TOKEN}@127.0.0.1:1/`], // secret-scan:allow made-up value
]) {
  test(`the heartbeat ends with the recovery when MS_HEARTBEAT_URL ${name}`, () => {
    const env = address === undefined ? {} : { MS_HEARTBEAT_URL: address };
    const r = spawnSync(process.execPath, [SCRIPT, UNUSED], { env, encoding: 'utf8', timeout: 20_000 });
    assert.equal(r.status, 1);
    assert.match(r.stderr, /set the key MS_HEARTBEAT_URL in the secret/);
    assert.ok(!`${r.stdout}${r.stderr}`.includes(TOKEN), 'the log holds the address');
  });
}

test('a new heartbeat checks at once, and each one stops within 5 seconds after SIGTERM', async (t) => {
  const outside = await receiver(t);
  const health = await healthStub(t, HEALTHY);
  for (const calls of [1, 2]) {
    const run = start(t, outside.address, health); // the interval of one minute is longer than the wait for the call
    await until(run, 'the first check did not run at once', () => outside.calls.length === calls);
    const from = Date.now();
    run.child.kill('SIGTERM');
    const [code] = await once(run.child, 'exit');
    assert.equal(code, 143);
    assert.ok(Date.now() - from < 5000, 'the stop took too long');
  }
});
