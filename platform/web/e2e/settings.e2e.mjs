// Settings page checks of the built console in WebKit. Each scenario starts its own api on a free port with its own
// database, engine fixture and engine settings file in a temporary directory. The browser sends every /api/v1 request
// to that api, so the shared stack of the other tests is never changed. Only the console server reads it, to check that
// the address of an instrument page exists, so such a page must use the instrument of seed.sh.
//   E2E_BASE_URL  console origin (default http://127.0.0.1:13000)
//   E2E_API_BIN   the built api, go build -o <file> ./cmd/api (required)
//   E2E_OUT       screenshots of the card and of each failing scenario
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { webkit } from 'playwright';

const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const BIN = process.env.E2E_API_BIN;
assert.ok(BIN, 'E2E_API_BIN must name the built api');
mkdirSync(OUT, { recursive: true });

const listen = async (server) => { server.listen(0, '127.0.0.1'); await once(server, 'listening'); return server.address().port; };
const BOTS = {
  'WTICO/USD|M5': { enabled: false, allocationPct: 40, riskPct: 1, strategyName: 'trend' },
  'XAU/USD|H1': { enabled: false, allocationPct: 60, strategyId: 7 },
  'BTC/USD|M5': { enabled: false },
};

// owner '' leaves the job owner flag unset. One Node bot is on while Node owns the bot.
async function startStack(owner) {
  const bots = { ...BOTS, 'WTICO/USD|M5': { ...BOTS['WTICO/USD|M5'], enabled: owner !== 'go' } };
  const dir = mkdtempSync(join(tmpdir(), 'settings-e2e-'));
  const file = join(dir, 'settings.json'), db = join(dir, 'ms.db');
  const read = () => JSON.parse(readFileSync(file, 'utf8'));
  writeFileSync(file, JSON.stringify({ provider: 'none', watchers: 'WTICO/USD|M5, XAU/USD|H1', GNEWS_MODE: 'off', bot: { riskPct: 2, leverage: { 'XAU/USD': 5 }, bots } }), { mode: 0o600 });
  const engine = createServer(async (req, res) => {
    const reply = (status, body) => { res.writeHead(status, { 'content-type': 'application/json' }); res.end(JSON.stringify(body)); };
    if (stack.engineDown) return reply(503, { error: 'engine down' });
    if (req.url !== '/api/settings') return reply(200, { portfolio: { positions: [], trades: [] }, signals: [] });
    if (req.method === 'GET') return reply(200, { activeProvider: 'none', models: {}, ...read() });
    let body = '';
    for await (const chunk of req) body += chunk;
    stack.enginePosts.push(JSON.parse(body));
    writeFileSync(file, JSON.stringify({ ...read(), ...JSON.parse(body) }));
    reply(200, { ok: true });
  });
  const probe = createServer();
  const port = await listen(probe);
  await new Promise((done) => probe.close(done));
  const env = {
    PATH: process.env.PATH, HOME: dir, MS_API_ADDR: `127.0.0.1:${port}`, MS_DB_PATH: db, MS_SETTINGS: file, MS_ENGINE_URL: `http://127.0.0.1:${await listen(engine)}`,
    MS_ALLOWED_ORIGINS: new URL(BASE).host, MS_WORKER_TOKEN: 'e2e-w', MS_INGEST_TOKEN: 'e2e-i', MS_OPERATOR_TOKEN: 'e2e-o',
  };
  let log = '';
  const child = spawn(BIN, [], { env, stdio: ['ignore', 'ignore', 'pipe'] });
  child.stderr.on('data', (d) => { log += d; });
  const url = `http://127.0.0.1:${port}/api/v1`;
  const call = async (method, path, body) => {
    const res = await fetch(url + path, { method, headers: { authorization: 'Bearer e2e-o', 'content-type': 'application/json' }, body: body && JSON.stringify(body) });
    if (!res.ok) throw new Error(`${method} ${path} answered ${res.status}: ${await res.text()}`);
    return res.json();
  };
  const stack = {
    url, call, engineDown: false, enginePosts: [], log: () => log,
    stored: () => call('GET', '/settings'),
    async stop() {
      if (child.exitCode === null) { child.kill(); await once(child, 'exit'); }
      engine.closeAllConnections();
      await new Promise((done) => engine.close(done));
      rmSync(dir, { recursive: true, force: true });
    },
  };
  try {
    for (let i = 0; ; i++) {
      if (await call('GET', '/settings').catch(() => null)) break;
      if (i === 100 || child.exitCode !== null) throw new Error(`the api did not start: ${log}`);
      await delay(100);
    }
    const store = new DatabaseSync(db);
    store.exec("PRAGMA busy_timeout = 5000; INSERT INTO instruments (symbol, name, market) VALUES ('WTICO/USD', 'WTI oil', 'test'), ('XAU/USD', 'Gold', 'test'), ('BTC/USD', 'Bitcoin', 'test'), ('SMOKE/TEST', 'Smoke test', 'test') ON CONFLICT DO NOTHING");
    store.close();
    if (owner) await call('PUT', '/operator/job-owners', { bot: owner });
  } catch (e) { await stack.stop(); throw e; }
  return stack;
}

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
async function scenario(name, owner, width, run) {
  const stack = await startStack(owner);
  const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'en-US' });
  context.setDefaultTimeout(10_000);
  // the event stream never ends, and no scenario needs it
  await context.route('**/api/v1/**', (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (pathname === '/api/v1/stream') return route.abort();
    return route.fetch({ url: stack.url + pathname.slice('/api/v1'.length) + search }).then((response) => route.fulfill({ response })).catch(() => {});
  });
  const pages = [];
  const open = async (path = '/settings') => { const page = await context.newPage(); pages.push(page); await page.goto(BASE + path); return page; };
  try {
    await run({ stack, open, context });
    console.log(`ok   ${name} (${width} px)`);
  } catch (e) {
    failed++;
    console.error(`FAIL ${name} (${width} px)\n`, e, `\napi log:\n${stack.log()}`);
    await Promise.all(pages.map((p, i) => p.screenshot({ path: join(OUT, `settings-${name.replace(/\W+/g, '-')}-${width}-${i}.png`), fullPage: true }).catch(() => {})));
  } finally {
    await context.close();
    await stack.stop();
  }
}

const cardOf = (page) => page.getByRole('group', { name: 'Paper bots', exact: true });
const botBox = (page, pair) => cardOf(page).getByRole('checkbox', { name: `${pair} paper bot`, exact: true });
const gateOf = (page) => page.getByRole('group', { name: 'No-trade gate', exact: true });
const says = (region, role, text) => region.getByRole(role).filter({ hasText: text }).waitFor();
const focused = (locator) => locator.evaluate((el) => el === document.activeElement);
const ticked = (locator, on) => locator.and(locator.page().locator(on ? ':checked' : ':not(:checked)')).waitFor();
const badge = (page, name) => page.locator('a.card.inst').filter({ hasText: name }).getByText('Bot on · M5', { exact: true });

for (const owner of ['', 'node']) {
  await scenario(`the bot card is read-only while Node owns the bot, flag ${owner || 'unset'}`, owner, 1280, async ({ open }) => {
    const page = await open();
    const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Engine bots (paper)' }) });
    await card.getByText('1 of 3 on', { exact: true }).waitFor();
    await gateOf(page).getByRole('checkbox').and(page.locator(':enabled')).waitFor(); // the owner is known now
    assert.equal(await card.getByRole('checkbox').count(), 0);
    const text = await card.innerText();
    assert.match(text, /engine's own settings page/);
    assert.doesNotMatch(text, /stop and target/);
    assert.equal(await cardOf(page).count(), 0);
    const desk = await open('/');
    await badge(desk, 'WTI oil').waitFor();
    assert.equal(await badge(desk, 'Bitcoin').count(), 0);
  });
}

await scenario('the bot card and the badges read the engine when the Go settings cannot be read', 'node', 1280, async ({ open, context }) => {
  await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'down' } }));
  const page = await open();
  const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Engine bots (paper)' }) });
  await card.getByText('1 of 3 on', { exact: true }).waitFor();
  await badge(await open('/'), 'WTI oil').waitFor();
});

await scenario('a watcher toggle runs once and a waiting bot save says so', 'go', 390, async ({ stack, open }) => {
  const page = await open();
  await page.getByText('Most of these cards edit', { exact: false }).waitFor();
  const pair = page.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true });
  const box = botBox(page, 'BTC/USD M5');
  await ticked(pair, false);
  await ticked(box, false);

  // the refusal appears below the control, outside a short window, and must scroll into view
  await page.setViewportSize({ width: 390, height: 260 });
  await box.focus();
  await box.evaluate((el) => el.scrollIntoView({ block: 'end' }));
  await page.keyboard.press('Space');
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5. Tick each of these pairs under "Signal alerts per market", then repeat your change.');
  await says(cardOf(page), 'alert', 'A pair without a box there goes to "watchers" in data/settings.json. Then restart the api.');
  const place = () => cardOf(page).getByRole('alert').evaluate((el) => { const r = el.getBoundingClientRect(); return [r.top, r.bottom, document.querySelector('.nav').getBoundingClientRect().bottom, innerHeight]; });
  const visible = async () => {
    const [top, bottom, nav, height] = await place();
    assert.ok(top >= nav && bottom <= height, `the refusal at ${top} to ${bottom} is not between the navigation at ${nav} and the window end at ${height}`);
  };
  await visible();
  // from the end of the page, the refusal must not stay under the sticky navigation
  await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
  const [covered, , navigation] = await place();
  assert.ok(covered < navigation, `the refusal at ${covered} starts below the navigation at ${navigation}, so this check proves nothing`);
  await page.keyboard.press('Space');
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5.');
  await visible();

  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/engine/settings', async (route) => { if (route.request().method() === 'POST') await held; await route.fallback(); });
  const posted = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/engine/settings'));
  await pair.focus();
  await page.keyboard.press('Space');
  await page.keyboard.press('Space');
  await posted;
  await page.keyboard.press('Space');
  assert.ok(await focused(pair), 'the box keeps the focus while its toggle runs');
  assert.ok(await pair.isEnabled());
  const label = box.locator('..');
  const size = await label.boundingBox();
  assert.ok(size.width >= 24 && size.height >= 24, `the hit area is ${size.width} x ${size.height} px`);
  await label.click({ position: { x: 1, y: 1 } });
  await says(cardOf(page), 'status', 'Saving…');
  assert.ok(await box.isEnabled());
  release();
  await says(cardOf(page), 'status', 'The BTC/USD M5 paper bot is on.');
  await ticked(pair, true);
  assert.equal(stack.enginePosts.length, 1, 'a click during the toggle was queued');
});

for (const width of [1280, 390]) {
  await scenario('a Go bot is switched by keyboard without the engine', 'go', width, async ({ stack, open }) => {
    stack.engineDown = true;
    const before = await stack.stored();
    const page = await open();
    const box = botBox(page, 'WTICO/USD M5');
    await ticked(box, false);
    const card = cardOf(page);
    assert.match(await card.innerText(), /A bot that is off opens nothing\. Its open position keeps its stop and target\..*PATCH \/api\/v1\/settings/s);
    assert.equal(await card.getByRole('status').count(), 1, 'the status region is mounted before the save');
    assert.equal(await card.getByRole('alert').count(), 1, 'the alert region is mounted before the save');
    await box.focus();
    await page.keyboard.press('Space');
    await says(card, 'status', 'The WTICO/USD M5 paper bot is on.');
    assert.ok(await focused(box), 'the checkbox keeps the focus after a save');
    await ticked(box, true);
    await page.screenshot({ path: join(OUT, `settings-bot-card-${width}.png`), fullPage: true });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');

    const after = await stack.stored();
    const want = structuredClone(before.settings);
    want.bot.bots['WTICO/USD|M5'].enabled = true;
    assert.deepEqual(after.settings, want, 'the save changed another bot or field');
    assert.equal(stack.enginePosts.length, 0);

    await page.reload();
    await ticked(box, true);
    const desk = await open('/');
    await badge(desk, 'WTI oil').waitFor();
    assert.equal(await badge(desk, 'Bitcoin').count(), 0);

    // a bot whose pair is not watched
    const refused = botBox(page, 'BTC/USD M5');
    await refused.focus();
    await page.keyboard.press('Space');
    await says(card, 'alert', 'Each bot that is on needs its watched pair. Not watched: BTC/USD M5. Add each of these pairs to "watchers" in data/settings.json');
    assert.doesNotMatch(await card.innerText(), /bot_needs_pair|BTC\/USD\|M5/);
    assert.ok(await focused(refused), 'the checkbox keeps the focus after a refusal');
    await ticked(refused, false);
    assert.equal((await stack.stored()).revision, after.revision);

    await box.focus();
    await page.keyboard.press('Space');
    await says(card, 'status', 'The WTICO/USD M5 paper bot is off.');
    assert.deepEqual((await stack.stored()).settings, before.settings);
  });
}

await scenario('saves from the cards of one tab do not conflict', 'go', 1280, async ({ stack, open }) => {
  const page = await open();
  const gate = gateOf(page).getByRole('checkbox');
  const news = page.getByLabel('GNews mode');
  await ticked(botBox(page, 'WTICO/USD M5'), false);
  await news.waitFor();
  await botBox(page, 'WTICO/USD M5').click();
  await says(cardOf(page), 'status', 'paper bot is on.');
  await gate.click();
  await says(gateOf(page), 'status', 'Saved.');
  await news.selectOption('auto');
  await page.locator('form').filter({ has: news }).getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByText('Saved. The engine reads these on its next cycle.').waitFor();
  await botBox(page, 'XAU/USD H1').click();
  await says(cardOf(page), 'status', 'The XAU/USD H1 paper bot is on.');
  // the pair of the refused bot, then the bot, without waiting for the pair
  await page.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true }).click();
  await botBox(page, 'BTC/USD M5').click();
  await says(cardOf(page), 'status', 'The BTC/USD M5 paper bot is on.');
  await gate.click();
  await botBox(page, 'WTICO/USD M5').click();
  await says(cardOf(page), 'status', 'The WTICO/USD M5 paper bot is off.');
  await says(gateOf(page), 'status', 'Saved.');
  const { settings } = await stack.stored();
  assert.deepEqual(Object.values(settings.bot.bots).map((b) => b.enabled).sort(), [false, true, true]);
  assert.equal(settings.bot.bots['WTICO/USD|M5'].enabled, false);
  assert.equal(settings.noTradeGateEnabled, true);
  assert.equal(settings.GNEWS_MODE, 'auto');
  assert.match(settings.watchers, /BTC\/USD\|M5/);
});

for (const width of [1280, 390]) {
  await scenario('a stale save conflicts, also after an engine save of the losing tab', 'go', width, async ({ stack, open }) => {
    const [winner, loser] = [await open(), await open()];
    const box = botBox(loser, 'XAU/USD H1');
    await ticked(box, false);
    await botBox(winner, 'WTICO/USD M5').click();
    await says(cardOf(winner), 'status', 'paper bot is on.');

    // the import of this engine save raises the revision again; it must not hide the change of the other tab
    const news = loser.getByLabel('GNews mode');
    await news.selectOption('shadow');
    await loser.locator('form').filter({ has: news }).getByRole('button', { name: 'Save', exact: true }).click();
    await loser.getByText('Saved. The engine reads these on its next cycle.').waitFor();
    const before = await stack.stored();

    const patches = [];
    loser.on('request', (r) => { if (r.method() === 'PATCH') patches.push(r.postDataJSON().baseRevision); });
    const conflict = 'Another tab or client changed the settings.';
    const again = cardOf(loser).getByRole('button', { name: 'Reload', exact: true });
    await box.focus();
    await loser.keyboard.press('Space');
    await says(cardOf(loser), 'alert', conflict);
    await again.waitFor();
    assert.ok(await focused(again), 'the conflict moves the focus to Reload');
    assert.doesNotMatch(await cardOf(loser).innerText(), /stale_base_revision/);
    // the gate of the same tab holds the same stale revision, and a repeated save stays refused
    await gateOf(loser).getByRole('checkbox').click();
    await says(gateOf(loser), 'alert', conflict);
    await box.click();
    await says(cardOf(loser), 'alert', conflict);
    assert.equal(patches.length, 3);
    assert.equal(new Set(patches).size, 1, 'the tab took a fresh revision without a reload');
    assert.ok(patches[0] < before.revision);
    assert.deepEqual(await stack.stored(), before, 'a stale save stored something');

    await news.selectOption('off'); // a draft that Reload discards
    await loser.getByLabel('Pushover user key').fill('draft');
    await again.focus();
    const scroll = await loser.evaluate(() => scrollY);
    await loser.keyboard.press('Enter');
    await says(cardOf(loser), 'status', 'Settings reloaded.');
    assert.ok(await focused(cardOf(loser)), 'Reload moves the focus to the card with the conflict');
    await loser.getByRole('checkbox', { name: 'WTICO/USD M5 alerts', exact: true }).and(loser.locator(':checked')).waitFor();
    // the page is shorter without the conflict messages, so its end can limit the position
    const [now, end] = await loser.evaluate(() => [scrollY, document.documentElement.scrollHeight - innerHeight]);
    assert.equal(now, Math.min(scroll, end), 'Reload moved the page');
    await ticked(botBox(loser, 'WTICO/USD M5'), true);
    assert.equal(await news.inputValue(), 'shadow');
    assert.equal(await loser.getByLabel('Pushover user key').inputValue(), '');
    assert.equal(await gateOf(loser).getByText(conflict).count(), 0, 'the conflict of the other card stays after Reload');

    await box.click();
    await says(cardOf(loser), 'status', 'The XAU/USD H1 paper bot is on.');
    const { settings } = await stack.stored();
    assert.deepEqual(['WTICO/USD|M5', 'XAU/USD|H1'].map((c) => settings.bot.bots[c].enabled), [true, true]);
  });
}

await scenario('a queued bot save keeps the refusal of the save before it', 'go', 1280, async ({ stack, open }) => {
  const page = await open();
  const [refused, accepted] = [botBox(page, 'BTC/USD M5'), botBox(page, 'XAU/USD H1')];
  await ticked(refused, false);
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held; await route.fallback(); });
  await refused.click();
  await accepted.click();
  release();
  await says(cardOf(page), 'alert', /Not watched: BTC\/USD M5\..*Saved\. The XAU\/USD H1 paper bot is on\./);
  await ticked(accepted, true);
  await ticked(refused, false);
  assert.equal((await stack.stored()).settings.bot.bots['XAU/USD|H1'].enabled, true);
  await accepted.click();
  await says(cardOf(page), 'status', 'Saved. The XAU/USD H1 paper bot is off.');
  assert.equal(await cardOf(page).getByRole('alert').innerText(), '', 'a new click keeps a refusal that was visible');
});

await scenario('a late reload result keeps the note and the focus of a newer save', 'go', 1280, async ({ open }) => {
  const [winner, loser] = [await open(), await open()];
  const box = botBox(loser, 'XAU/USD H1');
  const news = loser.getByLabel('GNews mode');
  await ticked(box, false);
  await news.selectOption('shadow'); // a draft; its reset shows that the reload ended
  await botBox(winner, 'WTICO/USD M5').click();
  await says(cardOf(winner), 'status', 'paper bot is on.');
  await box.click();
  let release;
  const held = new Promise((done) => { release = done; });
  await loser.route('**/api/v1/engine/settings', async (route) => { await held; await route.fallback(); });
  await cardOf(loser).getByRole('button', { name: 'Reload', exact: true }).click();
  await ticked(botBox(loser, 'WTICO/USD M5'), true);
  await box.focus();
  await loser.keyboard.press('Space');
  await says(cardOf(loser), 'status', 'The XAU/USD H1 paper bot is on.');
  release();
  await news.locator('option:checked', { hasText: 'off' }).waitFor({ state: 'attached' });
  await says(cardOf(loser), 'status', 'The XAU/USD H1 paper bot is on.');
  assert.ok(await focused(box), 'the late reload takes the focus');
});

await scenario('a failed reload keeps the conflict', 'go', 1280, async ({ open }) => {
  const [winner, loser] = [await open(), await open()];
  await ticked(botBox(loser, 'WTICO/USD M5'), false);
  await gateOf(winner).getByRole('checkbox').click();
  await says(gateOf(winner), 'status', 'Saved.');
  await gateOf(loser).getByRole('checkbox').click();
  const again = gateOf(loser).getByRole('button', { name: 'Reload', exact: true });
  await again.waitFor();
  let down = true;
  await loser.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'down' } }) : route.fallback()));
  await again.click();
  const failure = 'The settings could not be read again.';
  await says(gateOf(loser), 'alert', failure);
  // the other card shows the failed read too, and its own Reload fails
  const other = cardOf(loser).getByRole('button', { name: 'Reload', exact: true });
  const enabled = botBox(loser, 'WTICO/USD M5').and(loser.locator(':enabled'));
  const engineRead = loser.waitForResponse((r) => r.url().endsWith('/engine/settings'));
  await other.click();
  await engineRead; // the last request of a Reload
  await enabled.waitFor();
  down = false;
  await again.click();
  await says(gateOf(loser), 'status', 'Settings reloaded.');
  assert.ok(await focused(gateOf(loser)));
  await ticked(gateOf(loser).getByRole('checkbox'), false);
  assert.equal(await cardOf(loser).getByRole('alert').innerText(), '', 'the bot card keeps a read failure after the Reload of the gate');

  // a new conflict of the gate, its failed Reload, then a successful Reload in the bot card
  await botBox(winner, 'WTICO/USD M5').click();
  await says(cardOf(winner), 'status', 'paper bot is on.');
  await gateOf(loser).getByRole('checkbox').click();
  await again.waitFor();
  down = true;
  await again.click();
  await says(gateOf(loser), 'alert', failure);
  down = false;
  await other.click();
  await says(cardOf(loser), 'status', 'Settings reloaded.');
  assert.equal(await gateOf(loser).getByRole('alert').innerText(), '', 'the gate keeps a read failure after the Reload of the bot card');
});

await scenario('the alerts box of an instrument page saves in turn with the Settings page', 'go', 1280, async ({ stack, open }) => {
  const page = await open('/instruments/smoke-test');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/engine/settings', async (route) => { if (route.request().method() === 'POST') await held; await route.fallback(); });
  await Promise.all([
    page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/engine/settings')),
    page.getByRole('checkbox', { name: 'Signal alerts M5', exact: true }).click(),
  ]);
  let reads = 0;
  page.on('request', (r) => { if (r.method() === 'GET' && r.url().endsWith('/api/v1/settings')) reads++; });
  await page.getByRole('link', { name: 'Settings', exact: true }).click();
  await page.getByLabel('GNews mode').waitFor(); // the page has sent its first reads
  const early = reads;
  release();
  assert.equal(early, 0, 'the settings were read during the engine save');
  const box = botBox(page, 'XAU/USD H1');
  await ticked(box, false);
  await box.click();
  await says(cardOf(page), 'status', 'The XAU/USD H1 paper bot is on.');
  const { settings } = await stack.stored();
  assert.match(settings.watchers, /SMOKE\/TEST\|M5/);
  assert.equal(settings.bot.bots['XAU/USD|H1'].enabled, true);
});

await browser.close();
if (failed) { console.error(`${failed} scenario(s) failed`); process.exitCode = 1; }
