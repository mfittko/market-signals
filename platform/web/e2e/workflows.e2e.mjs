// Operator workflow checks of the built console, run after the route smoke against the same
// isolated Go stack: a console run request that fails at its model call, a queued run that
// cancels, chat cancellation and errors, stream recovery, a failed live poll, a signal notification with the engine stopped, and worker offline. Engine-backed routes are answered from
// fixtures/engine.json inside the browser. The CI worker has no provider key and no claude
// binary, so an llm run fails and a claude-code run stays queued. A browser request to any host
// but 127.0.0.1 fails its scenario, so E2E_BASE_URL must use 127.0.0.1.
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
const press = async (locator, text, log) => {
  await see(locator, text, log);
  await locator.first().click();
};

mkdirSync(OUT, { recursive: true });
const browser = await webkit.launch();
let failed = 0;
const scenarios = [];
const scenario = (name, fn) => scenarios.push([name, fn]);

scenario('stop keeps the chat draft and late list errors preserve recovery guidance', async (page) => {
  const list = Promise.withResolvers();
  await page.route('**/chat/threads?*', async route => {
    await list.promise;
    await route.fulfill({ status: 500, json: { error: 'List unavailable' } });
  });
  let posts = 0;
  await page.route(BASE + '/api/v1/chat', route => {
    if (++posts === 1) return; // Hold the first reply until Stop aborts it.
    return route.fulfill({ status: 503, json: { error: 'Provider unavailable.' } });
  });
  await page.goto(BASE + '/instruments/smoke-test');
  const draft = page.getByLabel('Message', { exact: true });
  const send = page.getByRole('button', { name: 'Send', exact: true });
  await draft.fill('First turn');
  await Promise.all([page.waitForRequest(BASE + '/api/v1/chat'), send.click()]);
  await draft.fill('Follow-up');
  await page.getByRole('button', { name: 'Stop', exact: true }).click();
  await see(page.getByText('(stopped)'), '(stopped)', 'console.log');
  if (await draft.inputValue() !== 'Follow-up' || posts !== 1) throw new Error('Stop lost or sent the draft');
  await send.click();
  const guidance = page.getByRole('alert').filter({ hasText: 'Provider unavailable. Check Settings' });
  await see(guidance, 'Check Settings', 'console.log');
  list.resolve();
  await see(page.getByRole('alert').filter({ hasText: 'List unavailable' }), 'List unavailable', 'console.log');
  if (!await guidance.isVisible()) throw new Error('List error hid provider guidance');
});

scenario('failed model run from the console', async (page, problems) => {
  await api('POST', '/agents', { id: 'e2e-llm-fail', name: 'E2E failing model agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'llm', budgets: { maxAttempts: 1 }, enabled: false });
  // CI runs no engine, so the console's engine run request becomes a demo run
  await page.route(BASE + '/api/v1/runs', (route) => {
    const req = route.request();
    if (req.method() !== 'POST') return route.continue();
    let body = null;
    try { body = req.postDataJSON(); } catch { /* reported below */ }
    if (!body?.agentId) {
      problems.push(`${current}: the console sent a run request without an agentId: ${req.postData()}`);
      return route.continue();
    }
    return route.continue({ postData: JSON.stringify({ ...body, source: 'demo' }) });
  });
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  const row = page.locator('details.agent-row', { hasText: 'M5 · llm' });
  // open the row by its title; the summary also holds the on/off switch
  await press(row.locator('summary .agent-title'), 'M5 · llm', 'api.log');
  await press(row.getByRole('button', { name: 'Check this one now' }), 'Check this one now', 'console.log');
  await see(row.getByText('Run failed', { exact: true }), 'Run failed', 'worker.log', 30000);
  await see(row.getByText('Failed', { exact: true }), 'Failed', 'worker.log');
  await press(row.getByRole('link', { name: /^Open run #\d+$/ }), 'Open run #N', 'api.log');
  // the panel also shows "Failed", so the check waits for the run detail page first
  await page.waitForURL(/\/runs\/\d+$/, { timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: run detail not opened within ${WAIT_MS} ms; read console.log in the failure artifact`); });
  await see(page.getByText('Failed', { exact: true }), 'Failed', 'api.log');
  await see(page.getByText('fail-safe hold recorded; nothing to execute', { exact: true }), 'fail-safe hold recorded; nothing to execute', 'worker.log');
});

scenario('reset the paper balance from the Portfolio page', async (page) => {
  const trade = (id, realized, more) => ({ id, instrument: 'SMOKE/TEST', side: 'long', notional: 100, entry_price: 100, entry_time: '2026-01-05T10:00:00Z', close_price: 100 + realized, close_time: `2026-01-05T1${id}:00:00Z`, leverage: 2, realized, close_reason: 'decision', granularity: 'M5', ...more });
  const book = { startingBalance: 10000, cash: 9900, marginLocked: 100, unrealized: 3, equity: 10010, halted: true, dayPnl: 10, realizedTotal: 7, positions: [{ id: 3, instrument: 'SMOKE/TEST', side: 'long', entry_price: 100, notional: 100, unrealized: 3 }] };
  let portfolio = { ...book, trades: [trade(1, 7)] };
  let held; // a held read fails once it is released
  await page.route('**/api/v1/engine/portfolio', async (route) => {
    if (!held) return route.fulfill({ status: 200, json: { ok: true, portfolio } });
    await held.promise;
    return route.fulfill({ status: 500, json: { error: 'read failed' } });
  });
  const answers = [[409, { error: 'no backup newer than 26 hours in MS_BACKUP_DIR' }], [200, { ok: true }]];
  const sent = [];
  let release;
  await page.route('**/api/v1/operator/paper/reset-balance', async (route) => {
    sent.push(route.request().headers().authorization);
    await new Promise((ok) => { release = ok; });
    const [status, json] = answers.shift();
    await route.fulfill({ status, json });
  });
  const want = (ok, text) => { if (!ok) throw new Error(`${current}: ${text}`); };
  const opener = page.getByRole('button', { name: 'Reset paper balance', exact: true });
  const realized = (hint) => see(page.locator('.stat', { hasText: 'Realized' }).getByText(hint, { exact: true }), hint, 'console.log');

  // the Node book sends no resetAt
  await page.clock.install(); // time still runs; the poll checks below jump over the 15 s interval
  await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
  await realized('1 of 1 trades won');
  want(await opener.count() === 0, 'the reset button shows for a Node book');

  portfolio = { ...portfolio, resetAt: null };
  await page.reload({ waitUntil: 'load' });
  await press(opener, 'Reset paper balance', 'console.log');
  const dialog = page.getByRole('dialog', { name: 'Reset paper balance?' });
  await see(dialog.getByText(/^This closes 1 open position and sets the cash to the starting balance of 10.000.00\. It also turns off the kill switch\./), 'This closes 1 open position', 'console.log');
  const token = dialog.getByLabel('Operator token');
  want(await token.getAttribute('type') === 'password', 'the token field shows its text');
  await token.fill('typed');
  await page.keyboard.press('Escape');
  want(await opener.evaluate((el) => el === document.activeElement), 'Escape did not return the focus to the button');
  await opener.click();
  want(await token.inputValue() === '', 'a cancelled dialog kept the token');

  // a poll that began before the dialog opened fails, and the next one updates the open dialog
  const cancel = dialog.getByRole('button', { name: 'Cancel', exact: true });
  await cancel.click();
  held = Promise.withResolvers();
  await Promise.all([page.waitForRequest('**/api/v1/engine/portfolio'), page.clock.fastForward(16000)]);
  await opener.click();
  await token.fill('typed');
  const failedRead = page.waitForResponse('**/api/v1/engine/portfolio');
  held.resolve();
  await (await failedRead).finished();
  held = undefined;
  // this read ends after the page has handled the failed one
  await page.evaluate(() => fetch('/api/v1/engine/portfolio').then((r) => r.text()));
  want(await token.isVisible() && await token.inputValue() === 'typed', 'a failed poll closed the dialog or lost the token');
  portfolio = { ...portfolio, halted: false, positions: [...book.positions, { ...book.positions[0], id: 4 }] };
  await page.clock.fastForward(16000);
  await see(dialog.getByText(/^This closes 2 open positions /), 'This closes 2 open positions', 'console.log');
  want(await dialog.getByText('kill switch').count() === 0, 'the open dialog still names the kill switch after it turned off');
  want(await token.inputValue() === 'typed', 'a poll lost the typed token');

  const submit = dialog.getByRole('button', { name: 'Reset balance', exact: true });
  const send = async (value) => {
    await token.fill(value);
    await Promise.all([page.waitForRequest('**/api/v1/operator/paper/reset-balance'), submit.click()]);
    want(await submit.isDisabled(), 'the submit button stays enabled while the request runs');
    want(await token.inputValue() === '', 'the page kept the token after the request');
    want(await cancel.isDisabled(), 'Cancel stays enabled while the request runs');
    for (let i = 0; i < 2; i++) await page.keyboard.press('Escape');
    want(await dialog.isVisible(), 'Escape closed the dialog while the request runs');
    release();
  };
  await send('first');
  await see(dialog.getByRole('alert').getByText('no backup newer than 26 hours'), 'no backup newer than 26 hours', 'console.log');
  want(await token.evaluate((el) => el === document.activeElement), 'the token field has no focus after a refusal');
  await cancel.click();
  await opener.click();
  want(await dialog.isVisible() && await dialog.getByRole('alert').count() === 0, 'a reopened dialog still shows the last refusal');

  // the reset closed the position as trade 2, and trade 3 closed after it
  portfolio = { ...book, cash: 9998, marginLocked: 0, unrealized: 0, equity: 9998, halted: false, dayPnl: -2, realizedTotal: -2, positions: [], resetAt: '2026-01-05T12:00:00Z', trades: [trade(3, -2), trade(2, 3, { close_reason: 'reset', beforeReset: true }), trade(1, 7, { beforeReset: true })] };
  await send('second');
  await dialog.waitFor({ state: 'hidden', timeout: WAIT_MS });
  await realized('0 of 1 trades won');
  await realized('-2.00');
  want(sent.join() === 'Bearer first,Bearer second', `the page sent ${sent.length} requests with unexpected tokens`);
  const rows = page.locator('section.card', { has: page.getByRole('heading', { name: /^Closed trades/ }) }).locator('tbody tr');
  const labels = await rows.evaluateAll((all) => all.map((r) => r.textContent.includes('before reset')).join());
  want(labels === 'false,true,true', `before reset labels: ${labels}`);
  // the curve starts at the starting balance: the older results are not in it
  await page.getByRole('img', { name: /Equity from/ }).hover({ position: { x: 1, y: 20 } });
  await see(page.locator('strong').filter({ hasText: /^10.000.00$/ }), '10,000.00 at the start of the curve', 'console.log');
});

scenario('cancel a queued run', async (page) => {
  await api('POST', '/agents', { id: 'e2e-claude-queued', name: 'E2E queued agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'claude-code', enabled: false });
  const { runs } = await api('POST', '/runs', { agentId: 'e2e-claude-queued', source: 'demo' });
  await page.goto(BASE + `/runs/${runs[0].runId}`, { waitUntil: 'load' });
  // a worker with the claude binary would claim the run before this check
  await see(page.getByText('Queued', { exact: true }), 'Queued', 'worker.log (a worker that offers claude-code claimed the run)');
  await press(page.getByRole('button', { name: 'Cancel run' }), 'Cancel run', 'console.log');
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

scenario('failed live poll', async (page) => {
  const LIVE = /\/api\/v1\/instruments\/[^/]+\/live(?:\?|$)/;
  // the page polls at once on visibilitychange, so no 15 s wait
  const poll = () => page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  const label = page.locator('.chart-aside');
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  await see(label.filter({ hasText: 'live · updated' }), 'live · updated', 'console.log');
  // a page route wins over the context's engine fixture
  await page.route(LIVE, (route) => route.fulfill({ status: 502, json: { error: 'engine request failed' } }));
  await poll();
  // 30 s: an interval poll already in flight before the route may still succeed; the next one fails
  await see(label.filter({ hasText: 'engine not answering · last update' }), 'engine not answering · last update', 'console.log', 30000);
  await see(page.locator('.chart-card svg[role="img"]'), 'the chart', 'console.log');
  if (await page.getByText('Live data unavailable').count()) throw new Error(`${current}: "Live data unavailable" shown while the chart keeps the last live data`);
  await page.unroute(LIVE);
  await poll();
  await see(label.filter({ hasText: 'live · updated' }), 'live · updated', 'console.log');
});

scenario('a sent signal raises one browser notification while the engine is stopped', async (page) => {
  // the H1 bar that closed last: its open is already more than 30 minutes ago
  const time = new Date(Math.floor(Date.now() / 3600e3 - 1) * 3600e3).toISOString();
  await page.route('**/api/v1/engine/settings', (route) => route.fulfill({ status: 502, json: { error: 'engine unreachable' } }));
  await page.route('**/api/v1/settings', (route) => route.fulfill({ status: 200, json: { revision: 1, settings: { watchers: 'SMOKE/TEST|H1' } } }));
  let sent = false; // the owner stores the row first and marks it as sent later
  await page.route('**/api/v1/engine/signals?*', (route) => {
    const q = new URL(route.request().url()).searchParams;
    const row = { instrument: 'SMOKE/TEST', granularity: 'H1', time, kind: 'supertrend-flip', signal: 'buy', price: 70, verdict: sent ? 'unfiltered' : null, reason: null, notified: sent ? 1 : 0 };
    return route.fulfill({ status: 200, json: { signals: q.get('instrument') === 'SMOKE/TEST' && q.get('granularity') === 'H1' ? [row] : [] } });
  });
  await page.addInitScript(() => {
    localStorage.setItem('ms.notify.prefs', JSON.stringify({ signal: true, proposal: false, trade: false }));
    localStorage['ms.notify.seen'] ??= '[]'; // an earlier visit, so the first poll may notify
    window.raised = [];
    window.Notification = class { static permission = 'granted'; constructor(title) { this.title = title; window.raised.push(this); } close() {} };
    // the notifier saves the ids it has seen after it raised its notifications, so this save ends a poll
    const set = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) { set.call(this, key, value); if (key === 'ms.notify.seen') window.polled = true; };
  });
  const raised = async () => {
    await page.waitForFunction(() => window.polled, null, { timeout: WAIT_MS });
    return page.evaluate(() => window.raised.map((n) => n.title).join());
  };
  const title = 'Buy flip SMOKE/TEST H1 at 70';
  const row = page.locator('tr', { hasText: title });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.getByLabel('hide filtered-out signals').uncheck();
  await see(row.getByText('not alerted', { exact: true }), 'not alerted', 'console.log');
  const unsent = await raised();
  if (unsent) throw new Error(`${current}: raised "${unsent}" for an unsent signal`);
  sent = true;
  await page.reload({ waitUntil: 'load' });
  await see(row.getByText('sent', { exact: true }), 'sent', 'console.log');
  await see(row.getByText('Unfiltered', { exact: true }), 'Unfiltered', 'console.log');
  const first = await raised();
  if (first !== title) throw new Error(`${current}: raised "${first}", want one "${title}"`);
  await page.evaluate(() => window.raised[0].onclick());
  await page.waitForURL(BASE + '/instruments/smoke-test?granularity=H1', { timeout: WAIT_MS });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.reload({ waitUntil: 'load' });
  const again = await raised();
  if (again) throw new Error(`${current}: raised "${again}" again after a reload`);
});

// last: nothing restarts the worker
scenario('worker offline', async (page) => {
  const pidFile = process.env.E2E_WORKER_PID_FILE;
  if (!pidFile) throw new Error(`${current}: E2E_WORKER_PID_FILE is not set`);
  const pid = Number(readFileSync(pidFile, 'utf8').trim());
  // 0, 1 and negative values would signal a process group or init, never the worker
  if (!Number.isInteger(pid) || pid <= 1) throw new Error(`${current}: no worker pid in ${pidFile}`);
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  // the chip reads 0 before /health loads, so the worker must first be seen online
  await see(page.locator('.chip', { hasText: /^1 worker online$/ }), '1 worker online', 'worker.log');
  process.kill(pid, 'SIGTERM');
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
      await fn(page, problems);
    } catch (e) {
      // a raw error (a missing pid file, a stale pid, a Playwright call) gets the scenario and the logs
      problems.push(e.message.startsWith(`${name}:`) ? e.message : `${name}: ${e.message}; read api.log, worker.log and console.log in the failure artifact`);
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
