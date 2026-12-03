// Operator workflow checks of the built console, run after the route smoke against the same
// isolated Go stack: a console run request that fails at its model call, a queued run that
// cancels, stream recovery, and worker offline. Engine-backed routes are answered from
// fixtures/engine.json inside the browser. The CI worker has no provider key and no claude
// binary, so an llm run fails and a claude-code run stays queued.
//   E2E_BASE_URL         console origin (default http://127.0.0.1:13000)
//   E2E_OUT              failure artifacts: one screenshot per failing scenario and lines appended
//                        to failures.jsonl; nothing there is deleted, so the smoke's artifacts stay
//   E2E_WORKER_PID_FILE  pid of the worker; the last scenario stops it
// Exits non-zero on any failure. A missing browser is a failure, never a skip.
import { mkdirSync, readFileSync, appendFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';
import { webkit } from 'playwright';

const here = dirname(fileURLToPath(import.meta.url));
const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const WAIT_MS = 15000;
const fixture = JSON.parse(readFileSync(join(here, 'fixtures/engine.json'), 'utf8'));
// engine-backed paths below /api/v1, as in the smoke
const ENGINE = /^https?:\/\/[^/]+\/api\/v1\/(?:engine\/|instruments\/[^/]+\/(?:live|price|news)(?:\?|$))/;
const stubKey = (method, path) => `${method} ${path.replace(/^\/instruments\/[^/]+\//, '/instruments/*/')}`;
const STREAM = /\/api\/v1\/stream(?:\?|$)/;

const api = async (method, path, body) => {
  const res = await fetch(BASE + '/api/v1' + path, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`${method} ${path} answered ${res.status}: ${await res.text()}; read api.log in the failure artifact`);
  return res.json();
};

// every wait names the scenario, the expected text and the log to read
let current = '';
const see = async (locator, text, log, timeout = WAIT_MS) => {
  try {
    await locator.first().waitFor({ timeout });
  } catch {
    throw new Error(`${current}: "${text}" not shown within ${timeout} ms; read ${log} in the failure artifact`);
  }
};

mkdirSync(OUT, { recursive: true });
const browser = await webkit.launch();
let failed = 0;
const scenarios = [];
const scenario = (name, fn) => scenarios.push([name, fn]);

scenario('failed model run from the console', async (page) => {
  await api('POST', '/agents', { id: 'e2e-llm-fail', name: 'E2E failing model agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'llm', budgets: { maxAttempts: 1 }, enabled: false });
  // CI runs no engine, so the console's engine run request becomes a demo run
  await page.route(BASE + '/api/v1/runs', (route) => {
    const req = route.request();
    if (req.method() !== 'POST') return route.continue();
    return route.continue({ postData: JSON.stringify({ ...req.postDataJSON(), source: 'demo' }) });
  });
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  const row = page.locator('details.agent-row', { hasText: 'M5 · llm' });
  await see(row, 'M5 · llm', 'api.log');
  // open the row by its title; the summary also holds the on/off switch
  await row.locator('summary .agent-title').click();
  await row.getByRole('button', { name: 'Check this one now' }).click();
  await see(row.getByText('Run failed', { exact: true }), 'Run failed', 'worker.log', 30000);
  await see(row.getByText('Failed', { exact: true }), 'Failed', 'worker.log');
  await row.getByRole('link', { name: /^Open run #\d+$/ }).click();
  await see(page.getByText('Failed', { exact: true }), 'Failed', 'api.log');
  await see(page.getByText('fail-safe hold recorded; nothing to execute', { exact: true }), 'fail-safe hold recorded; nothing to execute', 'worker.log');
});

scenario('cancel a queued run', async (page) => {
  await api('POST', '/agents', { id: 'e2e-claude-queued', name: 'E2E queued agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'claude-code', enabled: false });
  const { runs } = await api('POST', '/runs', { agentId: 'e2e-claude-queued', source: 'demo' });
  await page.goto(BASE + `/runs/${runs[0].runId}`, { waitUntil: 'load' });
  // a worker with the claude binary would claim the run before this check
  await see(page.getByText('Queued', { exact: true }), 'Queued', 'worker.log (a worker that offers claude-code claimed the run)');
  await page.getByRole('button', { name: 'Cancel run' }).click();
  await see(page.getByText('Cancelled', { exact: true }), 'Cancelled', 'api.log');
});

scenario('stream recovery', async (page) => {
  let blocked = 0;
  await page.route(STREAM, (route) => { blocked++; return route.abort(); });
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  // the chip starts at Reconnecting, so a blocked stream request must also be seen
  await see(page.locator('.chip', { hasText: /^Reconnecting$/ }), 'Reconnecting', 'api.log');
  for (const end = Date.now() + WAIT_MS; !blocked; await new Promise((ok) => setTimeout(ok, 100))) {
    if (Date.now() > end) throw new Error(`${current}: no /api/v1/stream request within ${WAIT_MS} ms; read console.log in the failure artifact`);
  }
  await page.unroute(STREAM);
  await see(page.locator('.chip', { hasText: /^Live$/ }), 'Live', 'api.log');
});

// last: nothing restarts the worker
scenario('worker offline', async (page) => {
  const pidFile = process.env.E2E_WORKER_PID_FILE;
  if (!pidFile) throw new Error(`${current}: E2E_WORKER_PID_FILE is not set`);
  process.kill(Number(readFileSync(pidFile, 'utf8').trim()), 'SIGTERM');
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  await see(page.locator('.chip', { hasText: /^0 workers online$/ }), '0 workers online', 'worker.log', 30000);
});

try {
  for (const [name, fn] of scenarios) {
    current = name;
    const problems = [];
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    context.on('request', (r) => {
      const u = new URL(r.url());
      if (u.protocol.startsWith('http') && u.hostname !== '127.0.0.1') problems.push(`request outside 127.0.0.1: ${r.method()} ${r.url()}`);
    });
    await context.route(ENGINE, (route) => {
      const req = route.request();
      const key = stubKey(req.method(), new URL(req.url()).pathname.slice('/api/v1'.length));
      if (!(key in fixture)) {
        problems.push(`unstubbed engine route ${key}`);
        return route.fulfill({ status: 501, json: { error: `no fixture for ${key}` } });
      }
      return route.fulfill({ status: 200, json: fixture[key] });
    });
    const page = await context.newPage();
    try {
      await fn(page);
    } catch (e) {
      problems.push(e.message);
    }
    if (problems.length) {
      failed++;
      const shot = join(OUT, `workflow_${name.replace(/[^a-z0-9]+/gi, '_')}-desktop-light.png`);
      await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
      appendFileSync(join(OUT, 'failures.jsonl'), JSON.stringify({ scenario: name, path: page.url(), theme: 'light', viewport: 'desktop', width: 1440, problems, screenshot: shot }) + '\n');
      console.log(`FAIL ${name}`);
      for (const p of problems) console.log(`     ${p}`);
    } else {
      console.log(`ok   ${name}`);
    }
    await context.close();
  }
} finally {
  await browser.close();
}
console.log(failed ? `${failed} of ${scenarios.length} workflow scenarios failed; artifacts in ${OUT}` : `all ${scenarios.length} workflow scenarios passed`);
if (failed) process.exitCode = 1;
