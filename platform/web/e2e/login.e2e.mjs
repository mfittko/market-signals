// Login checks of the built console in WebKit. Each scenario starts its own api on a free port with its own database in
// a temporary directory, and its own console server, whose address checks of the detail pages ask that api. The build
// fixes the forward address of the console, so the browser sends every /api/v1 request to the api of the scenario.
//   E2E_API_BIN   the built api, go build -o <file> ./cmd/api (required)
//   E2E_OUT       screenshots of each failing scenario
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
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

const WEB = fileURLToPath(new URL('..', import.meta.url));

// The browser cannot send a WebSocket to another api, so this copy of the built console forwards to the api of its scenario.
function consoleFor(api, dir) {
  const app = join(dir, 'console'), manifest = join(app, '.next/routes-manifest.json');
  cpSync(join(WEB, '.next'), join(app, '.next'), { recursive: true, filter: (path) => path !== join(WEB, '.next/cache') });
  for (const name of ['node_modules', 'package.json', 'next.config.ts']) symlinkSync(join(WEB, name), join(app, name));
  const text = readFileSync(manifest, 'utf8'), forward = /http:\/\/[^/"]+(?=\/api\/v1\/)/;
  assert.match(text, forward);
  writeFileSync(manifest, text.replace(forward, api));
  return app;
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
  const start = (bin, args, extra, cwd = WEB) => {
    const child = spawn(bin, args, { env: { ...env, ...extra }, cwd, stdio: ['ignore', 'pipe', 'pipe'] });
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
        VALUES (1, 10000, 10000, 0, '2026-01-02T12:00:00.000000Z', 10000);
      INSERT INTO chat_threads (source_key, title, created_at) VALUES ('go:thread:e2e', 'Earlier question', '2026-01-02T12:00:00.000000Z');
      INSERT INTO chat_messages (source_key, thread_key, role, content, created_at) VALUES ('go:message:e2e', 'go:thread:e2e', 'user', 'What did I ask?', '2026-01-02T12:00:00.000000Z')`);
    store.close();
    await answers(start(process.execPath, ['node_modules/next/dist/bin/next', 'start', '-p', String(webPort), '-H', '127.0.0.1'], {}, consoleFor(api, dir)), base);
  } catch (e) { await stack.stop(); throw e; }
  return stack;
}

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
async function scenario(name, login, width, run, device = {}) {
  const stack = await startStack(login);
  const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'en-US', ...device });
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

const form = (page) => page.getByRole('form', { name: 'Log in', exact: true });
const heading = (page, name) => page.getByRole('heading', { name, exact: true, level: 1 });
const focused = (locator) => locator.evaluate((el) => el === document.activeElement);
async function logIn(page) {
  await form(page).getByLabel('Name').fill(NAME);
  await form(page).getByLabel('Password').fill(PASSWORD);
  await form(page).getByRole('button', { name: 'Log in', exact: true }).click();
  await form(page).waitFor({ state: 'detached' });
}
async function onlyLogin(page) {
  await form(page).waitFor();
  assert.equal(await page.getByRole('navigation').count(), 0, 'the menu stands beside the form');
  assert.deepEqual(await page.getByRole('heading').allTextContents(), ['Log in'], 'a title of the page stands beside the form');
  assert.equal(await page.getByRole('main').count(), 1);
  assert.equal(await page.getByText('Cannot reach the control plane').count(), 0, 'the page reports an error of the connection');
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
  for (const path of ['/', INSTRUMENT, '/portfolio', '/evaluation', '/strategies', '/runs', '/runs/1', '/positions/1', '/alerts', '/settings']) {
    await page.goto(base + path);
    await onlyLogin(page);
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

await scenario('the settings page has no page error without a session or with the short health answer', `${NAME}:${PASSWORD}`, 1440, async ({ page, base }) => {
  const errors = [];
  // WebKit reports a request that a reload cancels as a page error
  page.on('pageerror', (e) => { if (!/^Fetch API cannot load .* due to access control checks/.test(String(e))) errors.push(String(e)); });
  await page.goto(`${base}/settings`);
  await onlyLogin(page);
  assert.deepEqual(errors, []);

  // the session ends after the settings answer and before the health answer
  await page.route('**/api/v1/health', (route) => route.fulfill({ json: { ok: true, build: { commit: 'e2e', dirty: false, builtAt: null } } }));
  await logIn(page);
  const bots = page.getByRole('group', { name: 'Paper bots', exact: true });
  await bots.getByText('0 of 0 on', { exact: true }).waitFor();
  assert.deepEqual(errors, []);
});

await scenario('the login page reads no data and replaces a page whose session ends', `${NAME}:${PASSWORD}`, 1440, async ({ page, context, base }) => {
  const sent = [];
  await page.goto(base + INSTRUMENT);
  await form(page).waitFor();
  page.on('request', (request) => { if (request.url().includes('/api/v1/')) sent.push(request.url()); });
  await delay(5000); // the open page asks for its price every 2 s
  assert.deepEqual(sent, [], 'the login page asks for data');

  await logIn(page);
  await heading(page, 'Smoke test').waitFor();
  await context.clearCookies();
  await onlyLogin(page);
  await logIn(page);
  await heading(page, 'Smoke test').waitFor();
  assert.equal(page.url(), base + INSTRUMENT);
});

for (const width of [1440, 390]) {
  await scenario('an ended session replaces the copilot, which is closed after the login and keeps its history', `${NAME}:${PASSWORD}`, width, async ({ page, context, base }) => {
    const copilot = page.getByRole('complementary', { name: 'Copilot', exact: true });
    const openEarlier = async () => {
      await page.getByRole('button', { name: 'Copilot', exact: true }).click();
      await copilot.getByRole('button', { name: 'History', exact: true }).click();
      await copilot.getByRole('button', { name: /^Earlier question/ }).click();
      await copilot.getByRole('log').getByText('What did I ask?', { exact: true }).waitFor();
    };
    await page.goto(base + INSTRUMENT);
    await logIn(page);
    await heading(page, 'Smoke test').waitFor();
    await openEarlier();
    await context.clearCookies();
    await onlyLogin(page);
    assert.equal(await page.locator('.copilot').count(), 0, 'the panel stands beside the form');
    await logIn(page);
    await heading(page, 'Smoke test').waitFor();
    assert.equal(page.url(), base + INSTRUMENT);
    assert.equal(await copilot.count(), 0, 'the panel is open after the login');
    await openEarlier();
  });
}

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
  await heading(page, 'Smoke test').waitFor(); // the page is ready for a click
  await page.getByRole('button', { name: 'Copilot', exact: true }).click();
  await page.getByLabel('Message', { exact: true }).fill('Hello');
  assert.equal(await form(page).count(), 0);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await form(page).waitFor();
});

await scenario('the console forwards the voice connection only with a login', `${NAME}:${PASSWORD}`, 1440, async ({ page, base }) => {
  // the api of this scenario has no key of the voice provider, so an open connection gets that error
  const voice = () => page.evaluate(() => new Promise((done) => {
    const socket = new WebSocket(`ws://${location.host}/api/v1/voice`), got = [];
    socket.onopen = () => socket.send(JSON.stringify({ type: 'start', sampleRate: 48000, page: 'portfolio', tz: 'Europe/Berlin' }));
    socket.onmessage = (e) => { got.push(JSON.parse(e.data)); socket.close(); };
    socket.onclose = () => done(got);
  }));
  await page.goto(`${base}/portfolio`);
  await form(page).waitFor();
  assert.deepEqual(await voice(), [], 'a connection without a login got a message');
  await logIn(page);
  const [refused, ...more] = await voice();
  assert.equal(refused?.type, 'error');
  assert.match(refused.error, /Store INWORLD_API_KEY in Settings/);
  assert.deepEqual(more, []);
});

await scenario('a tap on Voice after the end of the session shows the login page', `${NAME}:${PASSWORD}`, 1440, async ({ page, context, base }) => {
  await page.addInitScript(() => {
    window.tracks = [];
    Object.defineProperty(navigator, 'mediaDevices', { value: { getUserMedia: async () => {
      const { stream } = new AudioContext().createMediaStreamDestination();
      window.tracks.push(...stream.getTracks());
      return stream;
    } } });
  });
  await page.goto(`${base}/portfolio`);
  await logIn(page);
  await page.getByRole('button', { name: 'Copilot', exact: true }).click();
  const voice = page.getByRole('button', { name: 'Voice', exact: true });
  await voice.click();
  await page.getByRole('alert').getByText(/Store INWORLD_API_KEY in Settings/).waitFor(); // with a login, the route answers
  // only the read of the session after the refused connection can show the form
  await page.route('**/api/v1/**', (route) => (route.request().url().endsWith('/session') ? route.fallback() : route.abort()));
  await context.clearCookies();
  await voice.click();
  await onlyLogin(page);
  assert.deepEqual(await page.evaluate(() => window.tracks.map((t) => t.readyState)), ['ended', 'ended'], 'the microphone stays on');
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

// a touch device, because its fields have a larger font and are higher
await scenario('the whole form fits on a phone without scrolling', `${NAME}:${PASSWORD}`, 390, async ({ page, base }) => {
  await page.goto(`${base}/settings`);
  await form(page).waitFor();
  assert.equal(await form(page).getByLabel('Name').evaluate((el) => getComputedStyle(el).fontSize), '16px');
  const fits = async (state) => {
    for (const [width, height] of [[390, 844], [844, 340], [667, 320]]) {
      await page.setViewportSize({ width, height });
      const parts = {
        logo: page.getByRole('main').locator('img'), name: form(page).getByLabel('Name'), password: form(page).getByLabel('Password'),
        button: form(page).getByRole('button', { name: 'Log in', exact: true }),
      };
      for (const [part, locator] of Object.entries(parts)) {
        const box = await locator.boundingBox();
        assert.ok(box && box.x >= 0 && box.y >= 0 && box.x + box.width <= width && box.y + box.height <= height,
          `${state}, ${width} by ${height} px: the ${part} is outside the screen: ${JSON.stringify(box)}`);
      }
      const content = await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.scrollHeight]);
      assert.deepEqual(content, [width, height], `${state}, ${width} by ${height} px: the page scrolls`);
    }
  };
  await fits('empty form');
  await form(page).getByLabel('Name').fill(NAME);
  await form(page).getByLabel('Password').fill('wrong');
  await form(page).getByRole('button', { name: 'Log in', exact: true }).click();
  await form(page).getByRole('alert').getByText('Wrong name or password.', { exact: true }).waitFor();
  await fits('wrong password');
}, { hasTouch: true, isMobile: true });

await browser.close();
if (failed) { console.error(`${failed} scenario(s) failed`); process.exitCode = 1; }
