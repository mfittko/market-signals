// Login checks of the built console in WebKit. Each scenario starts its own api on a free port with its own database in
// a temporary directory, and its own console server, whose address checks of the detail pages ask that api. The build
// fixes the forward address of the console, so the browser sends every /api/v1 request to the api of the scenario.
//   E2E_API_BIN   the built api, go build -o <file> ./cmd/api (required)
//   E2E_OUT       screenshots of each failing scenario
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdirSync, mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { webkit } from 'playwright';

const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const BIN = process.env.E2E_API_BIN;
assert.ok(BIN, 'E2E_API_BIN must name the built api');
mkdirSync(OUT, { recursive: true });

const NAME = 'e2e-owner';
const PASSWORD = 'e2e-only-password'; // of the test api alone
const INSTRUMENT = '/instruments/smoke-test?granularity=M5';

async function freePort() {
  const probe = createServer().listen(0, '127.0.0.1');
  await once(probe, 'listening');
  const { port } = probe.address();
  await new Promise((done) => probe.close(done));
  return port;
}

const running = (child) => child.exitCode === null && child.signalCode === null; // a signal leaves exitCode null

async function startStack(login) {
  const dir = mkdtempSync(join(tmpdir(), 'login-e2e-'));
  const [apiPort, webPort] = [await freePort(), await freePort()];
  const api = `http://127.0.0.1:${apiPort}`, base = `http://127.0.0.1:${webPort}`;
  const env = {
    PATH: process.env.PATH, HOME: dir, MS_API_ADDR: `127.0.0.1:${apiPort}`, MS_API_URL: api, MS_DB_PATH: join(dir, 'ms.db'),
    MS_ALLOWED_ORIGINS: new URL(base).host, MS_WORKER_TOKEN: 'e2e-w', MS_INGEST_TOKEN: 'e2e-i', MS_OPERATOR_TOKEN: 'e2e-o',
    HTTPS_PROXY: 'http://127.0.0.1:9', // a closed port, so no price or model provider is called
    NEXT_TELEMETRY_DISABLED: '1',
  };
  let log = '';
  const children = [];
  const start = (bin, args, extra) => {
    const child = spawn(bin, args, { env: { ...env, ...extra }, cwd: fileURLToPath(new URL('..', import.meta.url)), stdio: ['ignore', 'pipe', 'pipe'] });
    for (const out of [child.stdout, child.stderr]) out.on('data', (d) => { log += d; });
    children.push(child);
    return child;
  };
  const answers = async (child, url) => {
    for (let i = 0; ; i++) {
      if (await fetch(url).then((r) => r.ok, () => false)) return;
      if (i === 100 || !running(child)) throw new Error(`${url} did not answer: ${log}`);
      await delay(100);
    }
  };
  const stack = {
    api, base, log: () => log,
    async stop() {
      for (const child of children) if (running(child)) { child.kill(); await once(child, 'exit'); }
      rmSync(dir, { recursive: true, force: true });
    },
  };
  try {
    await answers(start(BIN, [], login && { MS_LOGIN: login }), `${api}/api/v1/health`);
    const store = new DatabaseSync(env.MS_DB_PATH);
    store.exec(`PRAGMA busy_timeout = 5000;
      INSERT INTO instruments (symbol, name, market) VALUES ('SMOKE/TEST', 'Smoke test', 'test') ON CONFLICT DO NOTHING;
      INSERT INTO ledger_account (id, starting_balance, cash, halted, created_at, peak_equity)
        VALUES (1, 10000, 10000, 0, '2026-01-02T12:00:00.000000Z', 10000)`);
    store.close();
    await answers(start(process.execPath, ['node_modules/next/dist/bin/next', 'start', '-p', String(webPort), '-H', '127.0.0.1']), base);
  } catch (e) { await stack.stop(); throw e; }
  return stack;
}

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
async function scenario(name, login, width, run) {
  const stack = await startStack(login);
  const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'en-US' });
  context.setDefaultTimeout(10_000);
  await context.route('**/api/v1/**', (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (pathname === '/api/v1/stream') return route.abort(); // the stream never ends, and no scenario needs it
    // the header of the console proxy: without it the api takes the request as local and gives the full health answer
    const headers = { ...route.request().headers(), 'x-forwarded-host': new URL(stack.base).host };
    return route.fetch({ url: stack.api + pathname + search, headers }).then((response) => route.fulfill({ response })).catch(() => {});
  });
  const page = await context.newPage();
  try {
    await run({ page, context, base: stack.base });
    console.log(`ok   ${name} (${width} px)`);
  } catch (e) {
    failed++;
    console.error(`FAIL ${name} (${width} px)\n`, e, `\nlog:\n${stack.log()}`);
    await page.screenshot({ path: join(OUT, `login-${name.replace(/\W+/g, '-')}-${width}.png`) }).catch(() => {});
  } finally {
    await context.close();
    await stack.stop();
  }
}

const form = (page) => page.getByRole('dialog', { name: 'Log in', exact: true });
const heading = (page, name) => page.getByRole('heading', { name, exact: true, level: 1 });
const focused = (locator) => locator.evaluate((el) => el === document.activeElement);
async function logIn(page) {
  await form(page).getByLabel('Name').fill(NAME);
  await form(page).getByLabel('Password').fill(PASSWORD);
  await form(page).getByRole('button', { name: 'Log in', exact: true }).click();
  await form(page).waitFor({ state: 'detached' });
}

for (const width of [1440, 390]) {
  await scenario('the form takes the keyboard and the same address then shows its data', `${NAME}:${PASSWORD}`, width, async ({ page, base }) => {
    await page.goto(base + INSTRUMENT);
    const user = form(page).getByLabel('Name'), password = form(page).getByLabel('Password');
    await form(page).waitFor();
    assert.equal(await heading(page, 'Smoke test').count(), 0, 'the page shows data without a session');
    assert.ok(await focused(user), 'the first field has no focus');
    assert.equal(await user.getAttribute('autocomplete'), 'username');
    assert.equal(await password.getAttribute('autocomplete'), 'current-password');
    assert.equal(await password.getAttribute('type'), 'password');
    await page.keyboard.press('Escape');
    await page.keyboard.press('Escape');
    assert.ok(await form(page).isVisible(), 'Escape closed the form');

    await user.focus();
    await page.keyboard.type(NAME);
    await page.keyboard.press('Tab');
    assert.ok(await focused(password), 'Tab does not reach the password');
    await page.keyboard.type('wrong');
    await page.keyboard.press('Enter');
    await form(page).getByRole('alert').getByText('Wrong name or password.', { exact: true }).waitFor();
    assert.equal(await user.inputValue(), NAME, 'the name was lost');
    assert.equal(await password.inputValue(), '', 'the wrong password stayed');
    assert.ok(await focused(password), 'the password has no focus after the refusal');

    await page.keyboard.type(PASSWORD);
    await page.keyboard.press('Enter');
    await heading(page, 'Smoke test').waitFor();
    assert.equal(page.url(), base + INSTRUMENT);
    assert.equal(await form(page).count(), 0);
  });
}

await scenario('every page asks for the login and a failed connection does not', `${NAME}:${PASSWORD}`, 1440, async ({ page, context, base }) => {
  for (const path of ['/', '/portfolio', '/evaluation', '/strategies', '/runs', '/runs/1', '/positions/1', '/alerts', '/settings']) {
    await page.goto(base + path);
    await form(page).waitFor();
  }
  await context.route('**/api/v1/**', (route) => route.abort());
  await form(page).getByLabel('Name').fill(NAME);
  await form(page).getByLabel('Password').fill(PASSWORD);
  await page.keyboard.press('Enter');
  await form(page).getByRole('alert').getByText(/^Not logged in\./).waitFor();
  assert.equal(await form(page).getByLabel('Password').inputValue(), PASSWORD, 'a failed connection cleared the password');
  await page.goto(`${base}/settings`);
  await page.getByText(/^The settings could not be read/).waitFor();
  assert.equal(await form(page).count(), 0, 'a failed connection opened the form');
});

await scenario('with a session only an answer that asks for a login opens the form', `${NAME}:${PASSWORD}`, 1440, async ({ page, base }) => {
  await page.goto(`${base}/runs/999999`);
  await form(page).waitFor();
  await logIn(page);
  await heading(page, 'Run not found').waitFor();

  await page.goto(`${base}/portfolio`);
  await page.getByRole('button', { name: 'Reset paper balance', exact: true }).click();
  const reset = page.getByRole('dialog', { name: 'Reset paper balance?', exact: true });
  await reset.getByLabel('Operator token').fill('wrong');
  const refused = page.waitForResponse('**/operator/paper/reset-balance');
  await reset.getByRole('button', { name: 'Reset balance', exact: true }).click();
  assert.equal((await refused).status(), 401);
  await reset.getByRole('alert').waitFor();
  assert.equal(await form(page).count(), 0, 'a wrong operator token opened the form');

  // only the chat request answers that the session has ended
  await page.goto(base + INSTRUMENT);
  await page.route('**/api/v1/chat', (route) => route.fulfill({ status: 401, json: { error: 'login required', code: 'login_required' } }));
  await page.getByLabel('Message', { exact: true }).fill('Hello');
  assert.equal(await form(page).count(), 0);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await form(page).waitFor();
});

await scenario('a logout ends the session of this browser', `${NAME}:${PASSWORD}`, 390, async ({ page, base }) => {
  await page.goto(`${base}/settings`);
  await form(page).waitFor();
  await logIn(page);
  await page.getByText(`Logged in as ${NAME}`, { exact: true }).waitFor();
  const button = page.getByRole('button', { name: 'Log out', exact: true });
  await page.route('**/api/v1/session', (route) => route.abort(), { times: 1 });
  await button.click();
  await page.getByRole('alert').getByText(/^Not logged out\./).waitFor();
  assert.ok(await focused(button), 'the button has no focus after the failed logout');
  await button.click();
  await form(page).waitFor();
  await page.reload();
  await form(page).waitFor();
  await page.getByText(/^The settings could not be read/).waitFor();
  assert.equal(await page.getByRole('group', { name: 'Paper bots', exact: true }).count(), 0, 'the page shows settings after the logout');
  assert.equal(await button.count(), 0);
});

await scenario('without a login no form and no logout appears', '', 1440, async ({ page, base }) => {
  const session = page.waitForResponse('**/api/v1/session');
  await page.goto(`${base}/settings`);
  assert.deepEqual(await (await session).json(), { user: 'local', login: false });
  const bots = page.getByRole('group', { name: 'Paper bots', exact: true });
  await bots.waitFor();
  await bots.getByText('reading state…', { exact: true }).waitFor({ state: 'detached' });
  assert.equal(await page.getByText(/Log out|Logged in/).count(), 0);
  assert.equal(await form(page).count(), 0);
});

await scenario('the form has the chosen colours', `${NAME}:${PASSWORD}`, 390, async ({ page, base }) => {
  await page.goto(`${base}/settings`);
  const shown = async (device, choice) => {
    await page.emulateMedia({ colorScheme: device });
    await page.evaluate((value) => (value ? localStorage.setItem('ms-theme', value) : localStorage.removeItem('ms-theme')), choice);
    await page.reload();
    await form(page).waitFor();
    return form(page).evaluate((el) => [el, el.querySelector('input')].flatMap((e) => [getComputedStyle(e).backgroundColor, getComputedStyle(e).color]));
  };
  const light = await shown('light'), dark = await shown('dark');
  assert.ok(light.every((colour, i) => colour !== dark[i]), `the two modes share a colour: ${light} and ${dark}`);
  assert.deepEqual(await shown('light', 'dark'), dark);
  assert.deepEqual(await shown('dark', 'light'), light);
});

await browser.close();
if (failed) { console.error(`${failed} scenario(s) failed`); process.exitCode = 1; }
