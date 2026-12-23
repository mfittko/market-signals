// Settings page checks of the built console in WebKit. Each scenario starts its own api on a free port with its own
// database, engine fixture and engine settings file in a temporary directory. A scenario with stored settings has no
// engine and no engine file, like the shared stack of the other tests in CI. The browser sends every /api/v1 request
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
// goSettings are stored in Go, and the api then runs without an engine and an engine file.
async function startStack(owner, goSettings) {
  const bots = { ...BOTS, 'WTICO/USD|M5': { ...BOTS['WTICO/USD|M5'], enabled: owner !== 'go' } };
  const dir = mkdtempSync(join(tmpdir(), 'settings-e2e-'));
  const file = join(dir, 'settings.json'), db = join(dir, 'ms.db');
  const read = () => JSON.parse(readFileSync(file, 'utf8'));
  writeFileSync(file, JSON.stringify({ provider: 'none', watchers: 'WTICO/USD|M5, XAU/USD|H1', GNEWS_MODE: 'off', bot: { riskPct: 2, leverage: { 'XAU/USD': 5 }, bots } }), { mode: 0o600 });
  const engine = createServer(async (req, res) => {
    const reply = (status, body) => { res.writeHead(status, { 'content-type': 'application/json' }); res.end(JSON.stringify(body)); };
    if (stack.engineDown) return reply(503, { error: 'engine down' });
    if (req.url !== '/api/settings') return reply(200, { portfolio: { positions: [], trades: [] }, signals: [] });
    if (req.method === 'GET') return reply(200, { activeProvider: 'none', models: {}, ...read(), ...stack.engineValues });
    let body = '';
    for await (const chunk of req) body += chunk;
    if (stack.engineRefuses) return reply(400, { error: 'refused by the engine' });
    stack.enginePosts.push(JSON.parse(body));
    writeFileSync(file, JSON.stringify({ ...read(), ...JSON.parse(body) }));
    reply(200, { ok: true });
  });
  const probe = createServer();
  const port = await listen(probe);
  await new Promise((done) => probe.close(done));
  const env = {
    PATH: process.env.PATH, HOME: dir, MS_API_ADDR: `127.0.0.1:${port}`, MS_DB_PATH: db,
    ...(goSettings ? {} : { MS_SETTINGS: file, MS_ENGINE_URL: `http://127.0.0.1:${await listen(engine)}` }),
    MS_ALLOWED_ORIGINS: new URL(BASE).host, MS_WORKER_TOKEN: 'e2e-w', MS_INGEST_TOKEN: 'e2e-i', MS_OPERATOR_TOKEN: 'e2e-o',
    HTTPS_PROXY: 'http://127.0.0.1:9', // a closed port, so no price or model provider is called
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
    url, call, engineDown: false, engineRefuses: false, enginePosts: [], log: () => log,
    stored: () => call('GET', '/settings'),
    holdPosition(instrument, granularity) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare(`INSERT INTO ledger_positions (instrument, granularity, side, notional, units, entry_price, entry_time, leverage, margin, stop, last_mark, last_mark_at)
        VALUES (?, ?, 'long', 200, 2, 100, '2026-01-02T12:01:00.000000Z', 2, 100, 95, 103, '2026-01-02T12:02:00.000000Z')`).run(instrument, granularity);
      store.close();
    },
    journal(action, reason, context) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare("INSERT INTO ledger_journal (at, action, reason, context) VALUES ('2026-01-02T12:02:00.000000Z', ?, ?, ?)").run(action, reason, JSON.stringify(context));
      store.close();
    },
    pause: (instrument, granularity, loss = '690.00') => stack.journal('pause', `closed trades lost ${loss}, limit 666.67`,
      { instrument, granularity, loss: Number(loss), limit: 2000 / 3, startingBalance: 10000 }),
    halt(halted) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare('UPDATE ledger_account SET halted = ?').run(halted);
      store.close();
    },
    pauses: async () => Object.fromEntries((await call('GET', '/health')).bots.map((b) => [b.combo, b.pause?.id ?? null])),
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
    // the alert feed reads the paper account
    store.exec(`INSERT INTO ledger_account (id, starting_balance, cash, halted, created_at, peak_equity)
      VALUES (1, 10000, 10000, 0, '2026-01-02T12:00:00.000000Z', 10000)`);
    store.close();
    if (goSettings) await call('PATCH', '/settings', goSettings);
    if (owner) await call('PUT', '/operator/job-owners', { bot: owner });
  } catch (e) { await stack.stop(); throw e; }
  return stack;
}

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
async function scenario(name, owner, width, run, goSettings) {
  const stack = await startStack(owner, goSettings);
  const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'en-US' });
  context.setDefaultTimeout(10_000);
  // the event stream never ends, and no scenario needs it
  await context.route('**/api/v1/**', (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (pathname === '/api/v1/stream') return route.abort();
    return route.fetch({ url: stack.url + pathname.slice('/api/v1'.length) + search }).then((response) => route.fulfill({ response })).catch(() => {});
  });
  const engineCalls = [];
  context.on('request', (r) => { if (r.url().includes('/engine/settings')) engineCalls.push(`${r.method()} ${r.url()}`); });
  const pages = [];
  const open = async (path = '/settings') => { const page = await context.newPage(); pages.push(page); await page.goto(BASE + path); return page; };
  try {
    await run({ stack, open, context, engineCalls });
    if (goSettings) assert.deepEqual(engineCalls, [], 'the page asked the engine for settings');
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
  for (const label of ['Chart indicators', 'Keep candle data fresh in the background']) await page.getByLabel(label).waitFor();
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
  await page.waitForURL('**/settings');
  const box = botBox(page, 'XAU/USD H1');
  await box.and(page.locator(':disabled')).waitFor(); // the page waits for its first read, which waits for the save
  const early = reads;
  release();
  assert.equal(early, 0, 'the settings were read during the engine save');
  await page.getByLabel('GNews mode').waitFor();
  await ticked(box, false);
  await box.click();
  await says(cardOf(page), 'status', 'The XAU/USD H1 paper bot is on.');
  const { settings } = await stack.stored();
  assert.match(settings.watchers, /SMOKE\/TEST\|M5/);
  assert.equal(settings.bot.bots['XAU/USD|H1'].enabled, true);
});

await scenario('a refused engine save keeps the typed key', 'node', 1280, async ({ stack, open }) => {
  const page = await open();
  const card = page.locator('form').filter({ has: page.getByLabel('Max completion tokens') });
  const key = card.getByLabel('API key');
  const save = card.getByRole('button', { name: 'Save', exact: true });
  await card.getByLabel('Provider').selectOption('openai');
  await key.fill('sk-draft');
  stack.engineRefuses = true;
  await save.click();
  await says(page, 'alert', 'refused by the engine');
  assert.equal(await key.inputValue(), 'sk-draft');
  assert.equal(stack.enginePosts.length, 0);
  stack.engineRefuses = false;
  await save.click();
  await says(page, 'status', 'Saved. The engine uses the new provider');
  assert.equal(stack.enginePosts[0].OPENAI_API_KEY, 'sk-draft');
  await page.waitForFunction((el) => el.value === '', await key.elementHandle());
});

// Without an engine and an engine file. The provider is unset, and the model is stored only in the old flat key.
const GO_SETTINGS = {
  OPENAI_API_KEY: 'sk-e2e', OPENAI_BASE_URL: 'https://models.example/v1', model: 'old-model', port: 8787, GNEWS_MODE: 'off',
  watchers: 'WTICO/USD|M5, XAU/USD|H1', bot: { riskPct: 2, bots: { ...BOTS, 'WTICO/USD|M5': { ...BOTS['WTICO/USD|M5'], enabled: true } } },
};
const MASK = '•••';
const cardNamed = (page, name) => page.getByRole('group', { name, exact: true });
const pressed = async (page, control) => { await control.focus(); await page.keyboard.press(await control.evaluate((el) => (el.type === 'checkbox' ? 'Space' : 'Enter'))); };
const saveIn = (card, name = 'Save') => card.getByRole('button', { name, exact: true });
const patchesOf = (page) => {
  const sent = [];
  page.on('request', (r) => { if (r.method() === 'PATCH') sent.push(r.postDataJSON()); });
  return sent;
};

for (const width of [1280, 390]) {
  await scenario('without an engine file each card reads and saves in Go', '', width, async ({ stack, open }) => {
    const page = await open();
    const sent = patchesOf(page);
    const [llm, alerts, filter, prediction] = ['Chat and model', 'Alerts and notifications', 'Signal filter and news', 'Prediction model'].map((n) => cardNamed(page, n));
    const want = (await stack.stored()).settings;
    // one save by keyboard: the note beside the control, the focus, the sent fields and the stored values
    const saves = async (card, control, fields, stored = fields) => {
      await pressed(page, control);
      await says(card, 'status', /^Saved\./);
      assert.ok(await focused(control), 'the control keeps the focus after a save');
      const { baseRevision, ...patch } = sent.at(-1);
      assert.deepEqual(patch, fields, 'the save sent other fields');
      assert.ok(Number.isInteger(baseRevision));
      for (const [k, v] of Object.entries(stored)) { if (v === null) delete want[k]; else want[k] = v; }
      assert.deepEqual((await stack.stored()).settings, want, 'the save changed another field or bot');
    };

    const [provider, model, base, key, tokens] = ['Provider', 'Model', 'Base URL', 'API key', 'Max completion tokens'].map((l) => llm.getByLabel(l));
    await llm.waitFor();
    assert.equal(await provider.inputValue(), 'openai-compatible', 'the card shows another provider than Go uses');
    assert.equal(await model.inputValue(), 'old-model');
    assert.equal(await key.inputValue(), '');
    assert.equal(await key.getAttribute('placeholder'), MASK);
    const text = await page.locator('main').innerText();
    assert.doesNotMatch(text, /engine|settings\.json|sk-e2e|Chart indicators|Keep candle data/i);
    const bots = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Paper bots', exact: true }) });
    assert.match(await bots.innerText(), /1 of 3 on.*read-only until Go owns the paper bot/s);
    assert.equal(await bots.getByRole('checkbox').count(), 0);
    for (const card of [llm, alerts, filter, prediction]) assert.ok(await card.getByRole('status').count() && await card.getByRole('alert').count(), 'a region is not mounted before the save');

    assert.deepEqual(await provider.locator('option').allInnerTexts(), ['openai-compatible', 'openai', 'claude-code', 'none'], 'the card offers a provider that Go cannot run');

    // only a save that changes the model or the provider moves the flat model
    await tokens.fill('2048');
    await saves(llm, saveIn(llm), { maxCompletionTokens: 2048 });
    await model.fill('new-model');
    await saves(llm, saveIn(llm), { model: null, models: { 'openai-compatible': 'new-model' } });
    await model.fill('');
    await saves(llm, saveIn(llm), { models: { 'openai-compatible': null } });

    // the browser stops a missing base URL, and Go refuses another one
    const count = sent.length;
    await key.fill('sk-draft');
    for (const missing of ['', '  ', 'models.example']) {
      await base.fill(missing);
      await pressed(page, saveIn(llm));
      assert.equal(await base.evaluate((el) => el.validity.valid), false, `the base URL "${missing}" is accepted`);
    }
    assert.equal(sent.length, count);
    await base.fill('https://models.example/v2?key=1');
    await pressed(page, saveIn(llm));
    await says(llm, 'alert', 'Not saved. Base URL: must not carry a query, a fragment or credentials. Correct the value, then save again.');
    assert.ok(await focused(saveIn(llm)), 'the control keeps the focus after a refusal');
    assert.equal(await key.inputValue(), 'sk-draft', 'a refusal cleared the typed key');
    assert.deepEqual((await stack.stored()).settings, want);
    await base.fill('https://models.example/v2');
    await saves(llm, saveIn(llm), { OPENAI_BASE_URL: 'https://models.example/v2', OPENAI_API_KEY: 'sk-draft' }, { OPENAI_BASE_URL: 'https://models.example/v2' });
    assert.equal(await key.inputValue(), '');

    await saves(alerts, alerts.getByRole('checkbox', { name: /^Pushover/ }), { PUSHOVER_ENABLED: '1' });
    await alerts.getByLabel('Pushover user key').fill('user-1');
    await saves(alerts, saveIn(alerts, 'Save Pushover keys'), { PUSHOVER_USER: 'user-1' }, { PUSHOVER_USER: MASK });
    const blank = sent.length;
    await page.keyboard.press('Enter');
    assert.equal(sent.length, blank, 'a button without a typed key saved');

    const footnotes = filter.getByRole('checkbox', { name: 'Show source footnotes on breaking news' });
    await ticked(footnotes, true); // Go shows them while the key is unset
    await filter.getByLabel('Fresh flip window').fill('1.5');
    await pressed(page, saveIn(filter));
    await says(filter, 'alert', 'Not saved. Fresh flip window: must be an integer from 0 to 2147483647. Correct the value, then save again.');
    assert.equal(await filter.getByLabel('Fresh flip window').inputValue(), '1.5');
    await filter.getByLabel('Fresh flip window').fill('3');
    await footnotes.click();
    await filter.getByLabel('GNews mode').selectOption('shadow');
    await saves(filter, saveIn(filter), { freshBars: 3, sentinelSourceFootnotes: '0', GNEWS_MODE: 'shadow' });
    await says(filter, 'status', 'Saved. The next cycle and the next chat news call read these.');

    await prediction.getByLabel('TypeSafe API key').fill('ts-1');
    await saves(prediction, saveIn(prediction, 'Save key'), { TYPESAFE_API_KEY: 'ts-1' }, { TYPESAFE_API_KEY: MASK });
    await saves(prediction, prediction.getByRole('checkbox'), { predictionEnabled: '1' });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');
    await page.screenshot({ path: join(OUT, `settings-go-only-${width}.png`), fullPage: true });

    await page.reload();
    await llm.waitFor();
    assert.deepEqual([await provider.inputValue(), await model.inputValue(), await base.inputValue(), await tokens.inputValue()],
      ['openai-compatible', '', 'https://models.example/v2', '2048'], 'the reload shows other model settings');
    assert.equal(await filter.getByLabel('Fresh flip window').inputValue(), '3');
    await ticked(footnotes, false);
    await ticked(alerts.getByRole('checkbox', { name: /^Pushover/ }), true);
    await ticked(prediction.getByRole('checkbox'), true);
  }, GO_SETTINGS);
}

await scenario('a provider change keeps the old flat model at its provider', '', 1280, async ({ stack, open }) => {
  const page = await open();
  const llm = cardNamed(page, 'Chat and model');
  await llm.getByLabel('Provider').selectOption('claude-code');
  assert.equal(await llm.getByLabel('Model').inputValue(), '');
  await saveIn(llm).click();
  await says(llm, 'status', 'Saved.');
  const { settings } = await stack.stored();
  assert.deepEqual([settings.provider, settings.model, settings.models], ['claude-code', undefined, { 'openai-compatible': 'old-model' }]);
}, GO_SETTINGS);

await scenario('a provider that Go cannot run is named and can be replaced', '', 1280, async ({ stack, open }) => {
  const page = await open();
  const llm = cardNamed(page, 'Chat and model');
  const provider = llm.getByLabel('Provider');
  const line = llm.getByText('Go cannot run this provider. Choose another one.', { exact: true });
  await line.waitFor();
  const options = () => provider.locator('option').allInnerTexts();
  assert.equal(await provider.inputValue(), 'anthropic'); // derived from the stored key
  assert.deepEqual(await options(), ['openai-compatible', 'openai', 'anthropic', 'claude-code', 'none']);
  const sent = patchesOf(page);
  await llm.getByLabel('Max completion tokens').fill('64');
  await saveIn(llm).click();
  await says(llm, 'status', /^Saved\.$/);

  // a key typed under another provider stays out of the save
  await llm.getByLabel('API key').fill('sk-hidden');
  await provider.selectOption('none');
  assert.equal(await line.count(), 0);
  await saveIn(llm).click();
  await says(llm, 'status', 'Saved. Chat, the signal filter and the bot use these settings');
  assert.deepEqual(sent.map(({ baseRevision, ...patch }) => patch), [{ maxCompletionTokens: 64 }, { provider: 'none' }]);
  assert.equal((await stack.stored()).settings.provider, 'none');
  assert.deepEqual(await options(), ['openai-compatible', 'openai', 'claude-code', 'none']);

  // the save cannot clear a key that it did not send
  await provider.selectOption('openai');
  await llm.getByLabel('API key').fill('sk-later');
  await provider.selectOption('claude-code');
  await saveIn(llm).click();
  await llm.getByText('active: claude-code', { exact: true }).waitFor();
  await says(llm, 'status', /^Saved\./);
  await provider.selectOption('openai');
  assert.equal(await llm.getByLabel('API key').inputValue(), 'sk-later', 'a save cleared a key that it did not send');
  await saveIn(llm).click();
  await llm.getByText('active: openai', { exact: true }).waitFor();
  assert.equal(sent.at(-1).OPENAI_API_KEY, 'sk-later');
  await page.waitForFunction((el) => el.value === '', await llm.getByLabel('API key').elementHandle());
}, { ANTHROPIC_API_KEY: 'sk-a' });

await scenario('a failed first read offers Reload', '', 1280, async ({ open, context, engineCalls }) => {
  let down = true;
  await context.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  const page = await open();
  await says(page, 'alert', 'The settings could not be read: store down');
  const again = page.getByRole('button', { name: 'Reload', exact: true });
  await Promise.all([page.waitForResponse((r) => r.url().endsWith('/engine/settings')), again.click()]); // the last request of a load
  await says(page, 'alert', 'The settings could not be read: store down');
  // the page asks the engine only while it does not know its source
  assert.equal(engineCalls.splice(0).length, 2);
  down = false;
  await pressed(page, again);
  assert.equal(await cardNamed(page, 'Chat and model').getByLabel('Model').inputValue(), 'old-model');
  assert.equal(await page.getByRole('alert').filter({ hasText: 'could not be read' }).count(), 0);
  await page.waitForFunction(() => document.activeElement?.matches('main h1'));
  assert.equal(await page.evaluate(() => scrollY), 0, 'Reload moved the page');
}, GO_SETTINGS);

await scenario('a Reload after two failed first reads hides the old engine error', 'node', 1280, async ({ stack, open, context }) => {
  let down = true;
  await context.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  stack.engineDown = true;
  const page = await open();
  await says(page, 'alert', 'The settings could not be read: store down');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/engine/settings', async (route) => { await held; await route.fallback(); });
  down = false;
  stack.engineDown = false;
  await Promise.all([page.waitForRequest((r) => r.url().endsWith('/engine/settings')), pressed(page, page.getByRole('button', { name: 'Reload', exact: true }))]);
  await page.locator('main').getByText('Loading…', { exact: true }).waitFor();
  assert.equal(await page.locator('main').getByRole('alert').count(), 0, 'the old engine error shows during the new read');
  release();
  await page.getByLabel('GNews mode').waitFor();
  await page.waitForFunction(() => document.activeElement?.matches('main h1'));
});

for (const width of [1280, 390]) {
  await scenario('without an engine file a stale save of each card conflicts', '', width, async ({ stack, open }) => {
    const [winner, loser] = [await open(), await open()];
    const fresh = (page) => cardNamed(page, 'Signal filter and news').getByLabel('Fresh flip window');
    const [llm, alerts, filter, prediction] = ['Chat and model', 'Alerts and notifications', 'Signal filter and news', 'Prediction model'].map((n) => cardNamed(loser, n));
    await filter.waitFor();
    await fresh(winner).fill('5');
    await saveIn(cardNamed(winner, 'Signal filter and news')).click();
    await says(cardNamed(winner, 'Signal filter and news'), 'status', 'Saved.');
    const before = await stack.stored();

    const sent = patchesOf(loser);
    await llm.getByLabel('Max completion tokens').fill('99');
    await alerts.getByLabel('Pushover user key').fill('draft-user');
    await prediction.getByLabel('TypeSafe API key').fill('draft-key');
    await fresh(loser).fill('9');
    const conflict = 'Another tab or client changed the settings.';
    for (const [card, button] of [[llm, 'Save'], [alerts, 'Save Pushover keys'], [prediction, 'Save key'], [filter, 'Save'], [filter, 'Save']]) {
      await pressed(loser, saveIn(card, button));
      await says(card, 'alert', conflict);
      await loser.waitForFunction(() => document.activeElement?.textContent === 'Reload');
      assert.ok(await focused(saveIn(card, 'Reload')), 'the conflict moves the focus to Reload');
      assert.doesNotMatch(await card.innerText(), /stale_base_revision/);
    }
    assert.equal(sent.length, 5);
    assert.deepEqual(new Set(sent.map((p) => p.baseRevision)), new Set([before.revision - 1]), 'the tab took a fresh revision without a reload');
    assert.deepEqual(await stack.stored(), before, 'a stale save stored something');

    const drafts = async () => [await llm.getByLabel('Max completion tokens').inputValue(), await alerts.getByLabel('Pushover user key').inputValue(),
      await fresh(loser).inputValue(), await prediction.getByLabel('TypeSafe API key').inputValue()];
    assert.deepEqual(await drafts(), ['99', 'draft-user', '9', 'draft-key'], 'a conflict changed a draft');
    let down = true;
    let release;
    const held = new Promise((done) => { release = done; });
    await loser.route('**/api/v1/settings', async (route) => {
      if (down) return route.fulfill({ status: 500, json: { error: 'down' } });
      await held;
      await route.fallback();
    });
    await pressed(loser, saveIn(filter, 'Reload'));
    await says(filter, 'alert', 'The settings could not be read again. Try Reload again.');
    assert.deepEqual(await drafts(), ['99', 'draft-user', '9', 'draft-key'], 'a failed reload changed a draft');

    down = false;
    const again = saveIn(filter, 'Reload');
    await again.focus();
    const scroll = await loser.evaluate(() => scrollY);
    const { y } = await filter.boundingBox();
    await loser.keyboard.press('Enter');
    // a Reload only reads, so no button says that a save runs
    for (const card of [llm, filter]) await saveIn(card).and(loser.locator(':disabled')).waitFor();
    release();
    await says(filter, 'status', 'Settings reloaded.');
    assert.ok(await focused(filter), 'Reload moves the focus to the card with the conflict');
    const [now, end] = await loser.evaluate(() => [scrollY, document.documentElement.scrollHeight - innerHeight]);
    // when the messages above the card go, the browser can move the scroll position to keep the card in place
    if (now !== Math.min(scroll, end)) assert.ok(Math.abs((await filter.boundingBox()).y - y) <= 2, `Reload moved the card from ${y} to ${(await filter.boundingBox()).y}`);
    assert.deepEqual(await drafts(), ['', '', '5', ''], 'Reload shows other values than the store');
    for (const card of [llm, alerts, prediction]) assert.equal(await card.getByText(conflict).count(), 0, 'the conflict of another card stays after Reload');

    await fresh(loser).fill('9');
    await pressed(loser, saveIn(filter));
    await says(filter, 'status', 'Saved.');
    assert.equal((await stack.stored()).settings.freshBars, 9);
  }, GO_SETTINGS);
}

await scenario('without an engine file the saves of one tab do not conflict', 'go', 1280, async ({ stack, open }) => {
  const page = await open();
  const [llm, filter] = [cardNamed(page, 'Chat and model'), cardNamed(page, 'Signal filter and news')];
  await llm.getByLabel('Max completion tokens').fill('77');
  await llm.getByLabel('API key').fill('sk-first');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held; await route.fallback(); });
  // all of these wait in one queue; the second save of the filter card returns to the first value
  const [first] = await Promise.all([page.waitForRequest((r) => r.method() === 'PATCH'), saveIn(llm).click()]);
  assert.equal(first.postDataJSON().OPENAI_API_KEY, 'sk-first');
  await llm.getByLabel('API key').fill('sk-second');
  await gateOf(page).getByRole('checkbox').click();
  await filter.getByLabel('GNews mode').selectOption('auto');
  await saveIn(filter).click();
  await filter.getByLabel('GNews mode').selectOption('off');
  await saveIn(filter).click();
  await botBox(page, 'XAU/USD H1').click();
  await botBox(page, 'BTC/USD M5').click();
  release();
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5. Tick each of these pairs under "Signal alerts per market", then repeat your change. Add a pair without a box there to "watchers" with PATCH /api/v1/settings. Then reload this page and repeat your change.');
  for (const region of [llm, gateOf(page), filter]) await says(region, 'status', 'Saved.');
  assert.equal(await llm.getByLabel('API key').inputValue(), 'sk-second', 'a save cleared a key that was typed while it ran');
  assert.doesNotMatch(await page.locator('main').innerText(), /engine|settings\.json|Another tab/i);
  const { settings } = await stack.stored();
  assert.deepEqual([settings.maxCompletionTokens, settings.noTradeGateEnabled, settings.GNEWS_MODE], [77, false, 'off']);
  assert.deepEqual(Object.values(settings.bot.bots).map((b) => b.enabled).sort(), [false, true, true]);

  // a later visit in the same tab: the tab still holds the settings from before the change of another client
  await page.getByRole('link', { name: 'Strategies', exact: true }).click();
  await page.waitForURL('**/strategies');
  await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
  let answer;
  const read = new Promise((done) => { answer = done; });
  await page.route('**/api/v1/settings', async (route) => { await read; await route.fallback(); });
  await Promise.all([
    page.waitForRequest((r) => r.method() === 'GET' && r.url().endsWith('/api/v1/settings')),
    page.getByRole('link', { name: 'Settings', exact: true }).click(),
  ]);
  await page.locator('main').getByText('Loading…', { exact: true }).waitFor(); // no card starts before the new read answers
  answer();
  assert.equal(await filter.getByLabel('Fresh flip window').inputValue(), '7', 'the card starts with the settings of the earlier visit');
}, GO_SETTINGS);

const watchersOf = (page) => cardNamed(page, 'Signal alerts per market');
const pairBox = (page, pair) => watchersOf(page).getByRole('checkbox', { name: `${pair} alerts`, exact: true });
const alertsOf = (page) => cardNamed(page, 'Signal alerts');
const alertsBox = (page) => alertsOf(page).getByRole('checkbox', { name: 'Signal alerts M5', exact: true });
const ready = (box) => box.and(box.page().locator(':enabled')).waitFor();
const fits = async (page) => assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');

for (const width of [1280, 390]) {
  await scenario('without an engine file both watcher toggles save in Go', 'go', width, async ({ stack, open }) => {
    const before = (await stack.stored()).settings;
    const page = await open();
    const sent = patchesOf(page);
    const card = watchersOf(page);
    // one toggle by keyboard: the note beside the box, the focus and the stored values
    const saves = async (region, box, on, watchers) => {
      await ready(box);
      assert.equal(await region.getByRole('status').count() + await region.getByRole('alert').count(), 2, 'a region is not mounted before the save');
      await pressed(box.page(), box);
      await says(region, 'status', `Saved. Signal alerts for SMOKE/TEST M5 are ${on ? 'on' : 'off'}.`);
      await ticked(box, on);
      assert.ok(await focused(box), 'the box keeps the focus after a save');
      assert.deepEqual((await stack.stored()).settings, { ...before, watchers }, 'the toggle changed another field or bot');
    };
    const refuses = async (region, box, text) => {
      const { revision } = await stack.stored();
      await pressed(box.page(), box);
      await says(region, 'alert', text);
      assert.doesNotMatch(await region.innerText(), /_needs_pair|USD\|/);
      assert.ok(await focused(box), 'the box keeps the focus after a refusal');
      await ticked(box, true);
      assert.equal(await region.getByRole('alert').innerText(), text);
      assert.equal((await stack.stored()).revision, revision);
      await fits(box.page());
    };

    await saves(card, pairBox(page, 'SMOKE/TEST M5'), true, 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5');
    assert.deepEqual(Object.keys(sent[0]).sort(), ['baseRevision', 'watchers']);
    await card.getByText('Signal alerts per market (3 watched)', { exact: true }).waitFor();
    assert.match(await card.innerText(), /checked for flips/);
    assert.doesNotMatch(await page.locator('main').innerText(), /engine|settings\.json/i);
    await page.reload();
    await ticked(pairBox(page, 'SMOKE/TEST M5'), true);

    const bot = 'Not saved. Each bot that is on needs its watched pair. Not watched: WTICO/USD M5. First switch each of these bots off under "Paper bots" on the Settings page, then repeat your change.';
    await refuses(card, pairBox(page, 'WTICO/USD M5'), bot);
    stack.holdPosition('XAU/USD', 'H1');
    const position = (pair) => `Not saved. The paper bot holds an open position on ${pair}. Its stop and target are checked only while the pair is watched. Keep the pair ticked until the position closes, then repeat your change. A position without a timeframe closes only with a balance reset, which closes every open position and has no undo.`;
    await refuses(card, pairBox(page, 'XAU/USD H1'), position('XAU/USD H1'));
    await page.screenshot({ path: join(OUT, `settings-watchers-${width}.png`), fullPage: true });

    const chart = await open('/instruments/smoke-test');
    const [region, box] = [alertsOf(chart), alertsBox(chart)];
    await ticked(box, true);
    assert.equal(await region.locator('label').getAttribute('title'), 'This market is checked for flips, and you get an alert when the filter passes one. It stays on while the paper bot is on or holds a position here.');
    await saves(region, box, false, before.watchers);
    await saves(region, box, true, 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5');
    await fits(chart);
    await chart.reload();
    await ticked(box, true);
    stack.holdPosition('SMOKE/TEST', 'M5');
    await refuses(region, box, position('SMOKE/TEST M5'));
    await chart.screenshot({ path: join(OUT, `instrument-watcher-${width}.png`) });
  }, GO_SETTINGS);
}

await scenario('a toggle refusal while Node owns the bot names a way that works', '', 1280, async ({ stack, open }) => {
  const page = await open();
  await ready(pairBox(page, 'WTICO/USD M5'));
  await pairBox(page, 'WTICO/USD M5').click();
  await says(watchersOf(page), 'alert', 'Not watched: WTICO/USD M5. First switch each of these bots off in "bot" with PATCH /api/v1/settings and reload this page, then repeat your change.');
  stack.holdPosition('XAU/USD', 'H1');
  await pairBox(page, 'XAU/USD H1').click();
  await says(watchersOf(page), 'alert', 'then repeat your change. A position without a timeframe closes only with a balance reset, which closes every open position and has no undo. The position closes only while Go owns the paper bot.');
}, GO_SETTINGS);

await scenario('without an engine file a refusal at a toggle leads to the bot card', 'go', 1280, async ({ stack, open }) => {
  const page = await open();
  const pair = pairBox(page, 'SMOKE/TEST M5');
  await ready(pair);
  await stack.call('PATCH', '/settings', { bot: { bots: { 'SMOKE/TEST|M5': { enabled: false } } }, baseRevision: (await stack.stored()).revision });
  await page.reload();
  await ready(pair);
  const bot = botBox(page, 'SMOKE/TEST M5');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held; await route.fallback(); });
  // the second pair and the bot wait for the first save, and each list keeps the change before it
  await pair.focus();
  await page.keyboard.press('Space');
  await says(watchersOf(page), 'status', 'Saving…');
  assert.ok(await pair.isEnabled() && await focused(pair), 'the box keeps the focus while its toggle runs');
  await pairBox(page, 'BTC/USD H1').click();
  await bot.click();
  release();
  await says(cardOf(page), 'status', 'The SMOKE/TEST M5 paper bot is on.');
  await ticked(pairBox(page, 'BTC/USD H1'), true);
  assert.equal((await stack.stored()).settings.watchers, 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5, BTC/USD|H1');

  const text = 'Not watched: SMOKE/TEST M5. First switch each of these bots off under "Paper bots" on the Settings page, then repeat your change.';
  await pair.click();
  await says(watchersOf(page), 'alert', text);
  const chart = await open('/instruments/smoke-test');
  await ready(alertsBox(chart));
  await alertsBox(chart).click();
  await says(alertsOf(chart), 'alert', text);
  await bot.click();
  await says(cardOf(page), 'status', 'The SMOKE/TEST M5 paper bot is off.');
  stack.holdPosition('SMOKE/TEST', 'M5');
  await pair.click();
  await says(watchersOf(page), 'alert', /open position on SMOKE\/TEST M5\..*only with a balance reset, which closes every open position and has no undo\.$/);
  // a row without another watched pair stays, so its box keeps the focus
  await pressed(page, pairBox(page, 'BTC/USD H1'));
  await says(watchersOf(page), 'status', 'Signal alerts for BTC/USD H1 are off.');
  assert.ok(await focused(pairBox(page, 'BTC/USD H1')));
}, GO_SETTINGS);

for (const width of [1280, 390]) {
  await scenario('without an engine file a stale toggle conflicts', 'go', width, async ({ stack, open, context }) => {
    // the alert notifier polls the settings on every page while notifications are allowed
    await context.addInitScript(() => { window.Notification = class { static permission = 'granted'; }; });
    const loser = await context.newPage();
    await loser.clock.install();
    for (const [path, region, box, other] of [
      ['/settings', watchersOf(loser), pairBox(loser, 'SMOKE/TEST M5'), 'BTC/USD M15'],
      ['/instruments/smoke-test', alertsOf(loser), alertsBox(loser), 'BTC/USD H1'],
    ]) {
      await loser.goto(BASE + path);
      await ready(box);
      const was = await box.isChecked();
      const winner = await open();
      await ready(pairBox(winner, other));
      await pairBox(winner, other).click();
      await says(watchersOf(winner), 'status', 'Saved.');
      const before = await stack.stored();
      const sent = patchesOf(loser);
      await Promise.all([loser.waitForResponse((r) => r.url().endsWith('/api/v1/settings')), loser.clock.fastForward(31_000)]);

      const again = saveIn(region, 'Reload');
      for (let i = 0; i < 2; i++) {
        await pressed(loser, box);
        await says(region, 'alert', 'Another tab or client changed the settings.');
        await loser.waitForFunction(() => document.activeElement?.textContent === 'Reload');
        assert.ok(await focused(again), 'the conflict moves the focus to Reload');
      }
      assert.deepEqual(sent.map((p) => p.baseRevision), [before.revision - 1, before.revision - 1], 'the tab took a fresh revision without a reload');
      assert.deepEqual(await stack.stored(), before, 'a stale toggle stored something');
      await ticked(box, was);
      await fits(loser);

      await loser.keyboard.press('Enter');
      await says(region, 'status', 'Settings reloaded.');
      assert.ok(await focused(region), 'Reload moves the focus to the control with the conflict');
      if (path === '/settings') await ticked(pairBox(loser, other), true);
      await pressed(loser, box);
      await says(region, 'status', `Signal alerts for SMOKE/TEST M5 are ${was ? 'off' : 'on'}.`);
      const list = (await stack.stored()).settings.watchers.split(', ');
      assert.equal(list.includes('SMOKE/TEST|M5'), !was);
      assert.ok(list.includes(other.replace(' ', '|')), 'the new toggle dropped the pair of the other tab');
      loser.removeAllListeners('request');
    }
  }, GO_SETTINGS);
}

await scenario('without an engine file the alert feed and the prediction panel read Go', 'go', 1280, async ({ stack, open, context }) => {
  const pairs = [];
  await context.route('**/api/v1/signals?*', (route) => {
    const q = new URL(route.request().url()).searchParams;
    pairs.push(`${q.get('instrument')}|${q.get('granularity')}`);
    return route.fulfill({ json: { signals: [{ instrument: q.get('instrument'), granularity: q.get('granularity'), time: '2026-11-20T12:00:00Z', kind: 'supertrend-flip', signal: 'buy', price: 70, verdict: 'alert', reason: null, notified: 1 }] } });
  });
  const feed = await open('/alerts');
  await feed.getByRole('link', { name: 'Buy flip XAU/USD H1 at 70', exact: true }).waitFor();
  assert.deepEqual(pairs.sort(), ['WTICO/USD|M5', 'XAU/USD|H1']);
  assert.doesNotMatch(await feed.locator('.top').innerText(), /engine/i);

  const chart = await open('/instruments/smoke-test');
  await chart.getByRole('button', { name: 'Predict now', exact: true }).waitFor();
  await stack.call('PATCH', '/settings', { predictionEnabled: '0', baseRevision: (await stack.stored()).revision });
  await chart.reload();
  await ready(alertsBox(chart));
  await chart.waitForLoadState('load');
  await delay(500); // the panel never appears, so only time can show that
  assert.equal(await chart.getByRole('button', { name: 'Predict now', exact: true }).count(), 0);
}, { ...GO_SETTINGS, TYPESAFE_API_KEY: 'ts-1', predictionEnabled: '1' });

for (const goDown of [false, true]) {
  await scenario(`with an engine file the toggle, the feed and the panel use the engine${goDown ? ', also when the Go read fails' : ''}`, 'node', 1280, async ({ stack, open, context, engineCalls }) => {
    if (goDown) await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'down' } }));
    stack.engineValues = { TYPESAFE_API_KEY: MASK, predictionEnabled: '1' }; // only the engine allows predictions
    const chart = await open('/instruments/smoke-test');
    const box = alertsBox(chart);
    await ready(box);
    assert.match(await alertsOf(chart).locator('label').getAttribute('title'), /^The engine looks for flips on this market and alerts you when the filter passes one\./);
    assert.equal(await alertsOf(chart).getByRole('status').count(), 0);
    await box.click();
    await ticked(box, true);
    assert.deepEqual(stack.enginePosts, [{ watchers: 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5' }]);
    await box.and(chart.locator(':enabled')).click();
    await says(chart, 'alert', "Turn the bot off in the engine's own settings page first.");
    await ticked(box, true);
    await chart.getByRole('button', { name: 'Predict now', exact: true }).waitFor();

    engineCalls.length = 0;
    const signals = [];
    await context.route('**/api/v1/signals?*', (route) => { signals.push(route.request().url()); return route.fulfill({ json: { signals: [] } }); });
    const feed = await open('/alerts');
    await feed.getByText('Nothing to show.', { exact: true }).waitFor();
    assert.deepEqual([engineCalls.length, signals.length], [1, 3]);
  });
}

await scenario('with an engine file a Reload during a toggle shows the new box', 'go', 1280, async ({ stack, open }) => {
  const [winner, page] = [await open(), await open()];
  const pair = pairBox(page, 'BTC/USD M5');
  await ready(pair);
  await gateOf(winner).getByRole('checkbox').click();
  await says(gateOf(winner), 'status', 'Saved.');
  await gateOf(page).getByRole('checkbox').click();
  const again = gateOf(page).getByRole('button', { name: 'Reload', exact: true });
  await again.waitFor();
  // the first read belongs to the Reload; the toggle then runs until its save is released
  const [read, post] = [Promise.withResolvers(), Promise.withResolvers()];
  let reads = 0;
  await page.route('**/api/v1/engine/settings', async (route) => {
    if (route.request().method() === 'POST') await post.promise;
    else if (++reads === 1) await read.promise;
    await route.fallback();
  });
  const engineRequest = (method) => page.waitForRequest((r) => r.method() === method && r.url().endsWith('/engine/settings'));
  await Promise.all([engineRequest('GET'), again.click()]);
  await Promise.all([engineRequest('POST'), pair.click()]);
  read.resolve();
  await says(gateOf(page), 'status', 'Settings reloaded.');
  post.resolve();
  await ticked(pair, true);
  await ready(pair);
  assert.match((await stack.stored()).settings.watchers, /BTC\/USD\|M5/);
});

await scenario('without an engine file and a watched pair the console shows the default pair of Go', 'go', 1280, async ({ stack, open, context }) => {
  const page = await open();
  const [sent, card] = [patchesOf(page), watchersOf(page)];
  const [usual, smoke] = [pairBox(page, 'BCO/USD M5'), pairBox(page, 'SMOKE/TEST M5')];
  const last = 'Not saved. One pair stays watched. Tick another pair first, then repeat your change.';
  await ready(usual);
  await ticked(usual, true);
  await card.getByText('Signal alerts per market (1 watched)', { exact: true }).waitFor();
  const { revision } = await stack.stored();
  await pressed(page, usual);
  await says(card, 'alert', last);
  assert.equal(await card.getByRole('alert').innerText(), last);
  assert.ok(await focused(usual), 'the box keeps the focus after the refusal');
  await ticked(usual, true);
  assert.deepEqual([sent.length, (await stack.stored()).revision], [0, revision], 'the last pair was sent or stored');
  await smoke.click();
  await says(card, 'status', 'Signal alerts for SMOKE/TEST M5 are on.');
  await usual.click();
  await says(card, 'status', 'Signal alerts for BCO/USD M5 are off.');
  assert.deepEqual(sent.map((p) => p.watchers), ['BCO/USD|M5, SMOKE/TEST|M5', 'SMOKE/TEST|M5']);

  const chart = await open('/instruments/smoke-test');
  await ready(alertsBox(chart));
  await alertsBox(chart).click();
  await says(alertsOf(chart), 'alert', last);
  await ticked(alertsBox(chart), true);
  assert.equal((await stack.stored()).settings.watchers, 'SMOKE/TEST|M5');

  // entries without an instrument name no pair, so the stored default counts
  await stack.call('PATCH', '/settings', { watchers: ' , |H1', instrument: 'XAU/USD', granularity: 'H1', baseRevision: (await stack.stored()).revision });
  const pairs = [];
  await context.route('**/api/v1/signals?*', (route) => {
    const q = new URL(route.request().url()).searchParams;
    pairs.push(`${q.get('instrument')}|${q.get('granularity')}`);
    return route.fulfill({ json: { signals: [] } });
  });
  await (await open('/alerts')).getByRole('heading', { name: 'Recent', exact: true }).waitFor();
  for (let i = 0; !pairs.length && i < 50; i++) await delay(100);
  assert.deepEqual(pairs, ['XAU/USD|H1']);
  await page.reload();
  await ticked(pairBox(page, 'XAU/USD H1'), true);
  await ready(smoke);
  await smoke.click();
  await says(card, 'status', 'Signal alerts for SMOKE/TEST M5 are on.');
  assert.equal(sent.at(-1).watchers, 'XAU/USD|H1, SMOKE/TEST|M5');
}, { ...GO_SETTINGS, watchers: undefined, bot: undefined });

for (const engineFile of [false, true]) {
  await scenario(`the alerts box of an instrument page recovers from two failed reads, engine file ${engineFile}`, 'node', 1280, async ({ stack, open, context, engineCalls }) => {
    let down = true;
    await context.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
    stack.engineDown = true;
    stack.engineValues = { TYPESAFE_API_KEY: MASK, predictionEnabled: '1' };
    const page = await open('/instruments/smoke-test');
    const [region, box, predict] = [alertsOf(page), alertsBox(page), page.getByRole('button', { name: 'Predict now', exact: true })];
    const again = saveIn(region, 'Reload');
    const title = () => region.locator('label').getAttribute('title');
    await says(region, 'alert', 'The settings could not be read: store down');
    assert.equal(await region.getByRole('alert').locator('.msg').evaluate((el) => getComputedStyle(el).margin), '0px', 'the note adds a paragraph margin to the header');
    assert.ok(await box.isDisabled());
    assert.equal(await predict.count(), 0);
    assert.doesNotMatch(await title(), /engine/i, 'the title names the engine before the source is known');
    down = false;
    if (engineFile) {
      // Go answers now and names the engine as the source, which still fails
      await pressed(page, again);
      await says(region, 'alert', /^The settings could not be read: (?!store down)/);
      assert.ok(await box.isDisabled() && await focused(again), 'Reload lost the focus after a failed read');
      stack.engineDown = false;
    }
    engineCalls.length = 0;
    await pressed(page, again);
    await says(region, 'status', 'Settings reloaded.');
    await ready(box);
    assert.ok(await focused(region), 'Reload moves the focus to the control');
    assert.equal(await region.getByRole('alert').innerText(), '');
    assert.equal(/engine/i.test(await title()), engineFile);
    await predict.waitFor();
    assert.equal(engineCalls.length > 0, engineFile); // the box and the panel both ask the source
    // a save makes the panel read again, and a failed read keeps it visible
    let posted = false;
    if (engineFile) await page.route('**/api/v1/engine/settings', (route) => {
      if (route.request().method() === 'POST') posted = true;
      else if (posted) return route.fulfill({ status: 503, json: { error: 'engine down' } });
      return route.fallback();
    });
    await Promise.all([engineFile && page.waitForResponse((r) => r.url().endsWith('/engine/settings') && r.status() === 503), box.click()]);
    await ticked(box, true);
    if (engineFile) await delay(500); // the panel must stay, so only time can show that
    assert.equal(await predict.count(), 1, 'a failed read hides the panel');
  }, engineFile ? undefined : { ...GO_SETTINGS, TYPESAFE_API_KEY: 'ts-1', predictionEnabled: '1' });
}

await scenario('with an engine file and a stopped engine the instrument page shows no settings note', 'node', 1280, async ({ stack, open, engineCalls }) => {
  stack.engineDown = true;
  const page = await open('/instruments/smoke-test');
  await alertsBox(page).waitFor();
  for (let i = 0; !engineCalls.length && i < 50; i++) await delay(100);
  assert.ok(engineCalls.length, 'the page never asked the engine');
  await delay(500); // the note must not appear, so only time can show that
  assert.ok(await alertsBox(page).isDisabled());
  assert.equal(await alertsOf(page).getByRole('alert').count(), 0);
  assert.equal(await page.getByRole('button', { name: 'Reload', exact: true }).count(), 0);
});

await scenario('with an engine file a held read of the watched pairs does not hold a Go save', 'go', 1280, async ({ open, context }) => {
  const read = Promise.withResolvers();
  let reads = 0;
  // the page reads first, then the watcher card
  await context.route('**/api/v1/engine/settings', async (route) => { if (++reads === 2) await read.promise; await route.fallback(); });
  const page = await open();
  const gate = gateOf(page).getByRole('checkbox');
  await ready(gate);
  for (let i = 0; reads < 2 && i < 50; i++) await delay(100);
  assert.equal(reads, 2);
  await gate.click();
  await says(gateOf(page), 'status', 'Saved.');
  assert.ok(await pairBox(page, 'BTC/USD M5').isDisabled(), 'the watched pairs were read before the save ended');
  read.resolve();
  await ready(pairBox(page, 'BTC/USD M5'));
});

await scenario('with an engine file and a stopped engine the alert feed asks Go once', 'go', 1280, async ({ stack, open, context }) => {
  const pairs = [];
  await context.route('**/api/v1/signals?*', (route) => {
    pairs.push(new URL(route.request().url()).searchParams.get('instrument'));
    return route.fulfill({ json: { signals: [] } });
  });
  stack.engineDown = true;
  let reads = 0;
  context.on('request', (r) => { if (r.url().endsWith('/api/v1/settings')) reads++; });
  await open('/alerts');
  for (let i = 0; pairs.length < 2 && i < 50; i++) await delay(100);
  assert.deepEqual([pairs.sort(), reads], [['WTICO/USD', 'XAU/USD'], 1]);
});

// One instrument with two timeframes, one of them under a padded key, and a bot that is switched off.
const PAUSE_SETTINGS = {
  ...GO_SETTINGS, watchers: 'SMOKE/TEST|M5, SMOKE/TEST|H1, XAU/USD|H1',
  bot: { bots: { 'SMOKE/TEST | M5': { enabled: true }, 'SMOKE/TEST|H1': { enabled: true }, 'XAU/USD|H1': { enabled: false } } },
};
const pausedBot = (page, pair) => cardOf(page).getByRole('group', { name: `${pair} pause`, exact: true });
const resumeOf = (page, pair) => cardOf(page).getByRole('button', { name: `Resume ${pair} paper bot`, exact: true });
const tile = (page, name) => page.locator('a.card.inst').filter({ has: page.getByRole('heading', { name, exact: true }) });
const chartBot = (page) => page.getByRole('group', { name: 'Paper bot', exact: true });
const shows = (region, text) => region.getByText(text, { exact: true }).waitFor();
const lacks = async (region, text) => assert.equal(await region.getByText(text).count(), 0, `the page shows ${text}`);

for (const width of [1280, 390]) {
  await scenario('a paused bot shows its reason and is resumed by keyboard', 'go', width, async ({ stack, open }) => {
    stack.pause('SMOKE/TEST', 'M5');
    stack.pause('XAU/USD', 'H1', '700.00');
    stack.pause('BTC/USD', 'M5', '710.00'); // a pair without a bot entry
    const before = [await stack.stored(), await stack.pauses()];
    const page = await open();
    const card = cardOf(page);
    const smoke = pausedBot(page, 'SMOKE/TEST M5');
    await shows(smoke, 'Paused');
    await shows(smoke, 'closed trades lost 690.00, limit 666.67');
    await shows(card, '1 of 4 on, 3 paused');
    assert.equal(await pausedBot(page, 'SMOKE/TEST H1').count(), 0);
    await shows(pausedBot(page, 'XAU/USD H1'), 'Paused');
    await ticked(botBox(page, 'XAU/USD H1'), false);
    await shows(pausedBot(page, 'BTC/USD M5'), 'closed trades lost 710.00, limit 666.67');
    assert.equal(await botBox(page, 'BTC/USD M5').count(), 0, 'a pair without a bot entry has a switch');
    await fits(page);
    await card.screenshot({ path: join(OUT, `settings-paused-${width}.png`) });

    const desk = await open('/');
    await shows(tile(desk, 'Smoke test'), 'Bot on · H1');
    await shows(tile(desk, 'Smoke test'), 'Bot paused · M5');
    await shows(tile(desk, 'Gold'), 'Bot paused · H1');
    await shows(tile(desk, 'Bitcoin'), 'Bot paused · M5');
    await fits(desk);
    await desk.screenshot({ path: join(OUT, `desk-paused-${width}.png`) });
    const chart = await open('/instruments/smoke-test?granularity=M5');
    await shows(chartBot(chart), 'Bot paused · M5');
    await fits(chart);
    await chart.screenshot({ path: join(OUT, `instrument-paused-${width}.png`) });
    stack.halt(1);
    await chart.evaluate(() => document.dispatchEvent(new Event('visibilitychange'))); // the page reads again
    await shows(chartBot(chart), 'Bot halted and paused · M5');
    await fits(chart);
    stack.halt(0);
    await chart.getByRole('button', { name: /^H1/ }).click();
    await shows(chartBot(chart), 'Bot on · H1');

    const posts = [];
    page.on('request', (r) => { if (r.method() === 'POST') posts.push(new URL(r.url()).pathname); });
    const held = Promise.withResolvers();
    await page.route('**/api/v1/bot-pauses/*/resume', async (route) => { await held.promise; await route.fallback(); });
    await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
    await says(smoke, 'status', 'Resuming…');
    await page.keyboard.press('Enter');
    assert.ok(await focused(resumeOf(page, 'SMOKE/TEST M5')), 'the button loses the focus while the resume runs');
    held.resolve();
    await says(smoke, 'status', 'Resumed. Earlier losses no longer count.');
    await resumeOf(page, 'SMOKE/TEST M5').waitFor({ state: 'detached' });
    assert.ok(await focused(smoke), 'the focus is lost with the button');
    await shows(card, '2 of 4 on, 2 paused');
    assert.deepEqual(posts, [`/api/v1/bot-pauses/${before[1]['SMOKE/TEST|M5']}/resume`], 'the second press sent a request');
    assert.deepEqual([await stack.stored(), await stack.pauses()], [before[0], { ...before[1], 'SMOKE/TEST|M5': null }], 'the resume changed another bot');

    await pressed(page, resumeOf(page, 'BTC/USD M5'));
    await says(pausedBot(page, 'BTC/USD M5'), 'status', 'Resumed. Earlier losses no longer count.');
    await shows(card, '2 of 4 on, 1 paused');
    assert.ok(await focused(pausedBot(page, 'BTC/USD M5')));
    await says(smoke, 'status', 'Resumed.');
    await shows(pausedBot(page, 'XAU/USD H1'), 'closed trades lost 700.00, limit 666.67');
    await fits(page);
    await card.screenshot({ path: join(OUT, `settings-resumed-${width}.png`) });

    await page.reload();
    await shows(card, '2 of 3 on, 1 paused');
    assert.equal(await smoke.count() + await pausedBot(page, 'BTC/USD M5').count(), 0);
    await desk.reload();
    await shows(tile(desk, 'Smoke test'), 'Bot on · M5 H1');
    await shows(tile(desk, 'Gold'), 'Bot paused · H1');
    await chart.goto(`${BASE}/instruments/smoke-test?granularity=M5`);
    await shows(chartBot(chart), 'Bot on · M5');
  }, PAUSE_SETTINGS);
}

await scenario('a failed resume says so beside the button', 'go', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5');
  let down = false;
  await context.route('**/api/v1/health', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  const page = await open();
  const [card, bot, button] = [cardOf(page), pausedBot(page, 'SMOKE/TEST M5'), resumeOf(page, 'SMOKE/TEST M5')];
  const press = () => pressed(page, button);
  await button.waitFor();

  const refuse = (route) => route.fulfill({ status: 500, json: { error: 'database is locked' } });
  await page.route('**/api/v1/bot-pauses/*/resume', refuse);
  await Promise.all([page.waitForResponse((r) => r.url().endsWith('/api/v1/health')), press()]); // a failed resume reads the state again
  await says(bot, 'alert', 'Not resumed. database is locked. Try again.');
  await shows(bot, 'Paused');
  await shows(card, '1 of 3 on, 1 paused');
  assert.ok(await focused(button), 'the button loses the focus after a failed resume');
  await fits(page);

  // the health read fails too: the last known pause and its button stay, and the bot is not shown as running
  down = true;
  await press();
  await says(card, 'alert', 'The state of the paper bots could not be read: store down.');
  await says(bot, 'alert', 'Not resumed. database is locked. Try again.');
  await shows(bot, 'State unknown');
  await shows(bot, 'Last known state: paused, closed trades lost 690.00, limit 666.67');
  assert.ok(await focused(button));
  await fits(page);
  await card.screenshot({ path: join(OUT, 'settings-resume-failed-390.png') });
  down = false;
  await page.unroute('**/api/v1/bot-pauses/*/resume', refuse);

  // another client resumed the pause, and the bot was paused again
  await stack.call('POST', `/bot-pauses/${(await stack.pauses())['SMOKE/TEST|M5']}/resume`);
  stack.pause('SMOKE/TEST', 'M5', '800.00');
  await press();
  await says(bot, 'alert', 'Not resumed. The pause changed. Check the state shown here.');
  await shows(bot, 'Paused');
  await shows(bot, 'closed trades lost 800.00, limit 666.67');
  assert.ok(await focused(button));

  // a balance reset ended the pause, so the button goes away
  stack.journal('reset', 'balance', { throughTradeId: 0 });
  await press();
  await button.waitFor({ state: 'detached' });
  await says(bot, 'alert', 'Not resumed. The pause changed. Check the state shown here.');
  assert.ok(await focused(bot), 'the focus is lost with the button');
  await shows(card, '2 of 3 on');
}, PAUSE_SETTINGS);

await scenario('a failed health read shows no bot as running', 'go', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5');
  const chart = await open('/instruments/smoke-test?granularity=H1');
  await shows(chartBot(chart), 'Bot on · H1');
  await context.route('**/api/v1/health', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  await chart.evaluate(() => document.dispatchEvent(new Event('visibilitychange'))); // the page reads again
  await shows(chartBot(chart), 'Bot state unknown · H1');
  await lacks(chart.locator('main'), /Bot on/);

  const page = await open();
  const card = cardOf(page);
  await says(card, 'alert', 'The state of the paper bots could not be read: store down. Reload the page to try again.');
  await shows(card, 'state unknown');
  assert.equal(await card.getByText('State unknown', { exact: true }).count(), 3);
  await lacks(card, /\d of \d on/);
  // the switch still works by keyboard
  await pressed(page, botBox(page, 'SMOKE/TEST H1'));
  await says(card, 'status', 'The SMOKE/TEST H1 paper bot is off.');
  await fits(page);
  await card.screenshot({ path: join(OUT, 'settings-state-unknown-390.png') });

  const desk = await open('/');
  await shows(tile(desk, 'Smoke test'), 'Bot state unknown · M5');
  await lacks(desk.locator('main'), /Bot on/);
  await fits(desk);
}, PAUSE_SETTINGS);

await scenario('a failed health read keeps a paused pair without a switched-on bot', 'go', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5'); // a pair without a bot entry
  stack.pause('XAU/USD', 'H1', '700.00'); // a bot that is switched off
  await context.clock.install();
  const desk = await open('/');
  const chart = await open('/instruments/smoke-test?granularity=M5');
  const nextRead = async () => {
    await desk.clock.fastForward(60_000);
    await chart.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  };
  await shows(tile(desk, 'Smoke test'), 'Bot paused · M5');
  await shows(tile(desk, 'Gold'), 'Bot paused · H1');
  await shows(chartBot(chart), 'Bot paused · M5');

  const refuse = (route) => route.fulfill({ status: 500, json: { error: 'store down' } });
  await context.route('**/api/v1/health', refuse);
  await nextRead();
  // the tiles stay in the default filter
  await shows(tile(desk, 'Smoke test'), 'Bot state unknown · M5');
  await shows(tile(desk, 'Gold'), 'Bot state unknown · H1');
  await shows(chartBot(chart), 'Bot state unknown · M5');
  for (const page of [desk, chart]) {
    await lacks(page.locator('main'), /Bot (on|paused)/);
    await fits(page);
  }

  // an ended pause goes away with the next good read, and a later failed read does not bring it back
  await stack.call('POST', `/bot-pauses/${(await stack.pauses())['SMOKE/TEST|M5']}/resume`);
  await context.unroute('**/api/v1/health', refuse);
  await nextRead();
  await shows(tile(desk, 'Gold'), 'Bot paused · H1');
  await tile(desk, 'Smoke test').waitFor({ state: 'detached' });
  await chartBot(chart).waitFor({ state: 'detached' });
  await context.route('**/api/v1/health', refuse);
  await Promise.all([chart.waitForResponse((r) => r.url().endsWith('/api/v1/health') && r.status() === 500), nextRead()]);
  await shows(tile(desk, 'Gold'), 'Bot state unknown · H1');
  await delay(200);
  assert.deepEqual([await tile(desk, 'Smoke test').count(), await chartBot(chart).count()], [0, 0], 'the ended pause came back');
}, { ...PAUSE_SETTINGS, bot: { bots: { 'XAU/USD|H1': { enabled: false } } } });

await scenario('a late state, a lost resume answer and a newer pause are told apart', 'go', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5');
  stack.pause('XAU/USD', 'H1', '700.00');
  const held = Promise.withResolvers();
  await context.route('**/api/v1/health', async (route) => { await held.promise; await route.fallback(); });
  const page = await open();
  const [card, smoke, gold] = [cardOf(page), pausedBot(page, 'SMOKE/TEST M5'), pausedBot(page, 'XAU/USD H1')];
  await shows(card, 'reading state…');
  held.resolve();
  await shows(card, '1 of 3 on, 2 paused');

  await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
  await says(smoke, 'status', 'Resumed.');
  stack.pause('SMOKE/TEST', 'M5', '800.00');
  // the api stores the resume, and its answer never arrives
  let lose = (route) => route.abort();
  await page.route('**/api/v1/bot-pauses/*/resume', async (route) => { await stack.call('POST', new URL(route.request().url()).pathname.slice('/api/v1'.length)); await lose(route); });
  await pressed(page, resumeOf(page, 'XAU/USD H1'));
  await says(gold, 'alert', 'The resume was not confirmed. ');
  await resumeOf(page, 'XAU/USD H1').waitFor({ state: 'detached' });
  assert.ok(await focused(gold), 'the focus is lost with the button');
  await shows(smoke, 'closed trades lost 800.00, limit 666.67');
  await lacks(smoke, /Resumed/);

  // the console server lost the api connection and answers itself
  lose = (route) => route.fulfill({ status: 500, contentType: 'text/plain', body: 'Internal Server Error' });
  await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
  await says(smoke, 'alert', 'The resume was not confirmed. ');
  await lacks(smoke, /Not resumed/);
  await resumeOf(page, 'SMOKE/TEST M5').waitFor({ state: 'detached' });
  await fits(page);
}, PAUSE_SETTINGS);

await scenario('the chart header shows a slow pause read and never an older one', 'go', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5');
  const reads = [];
  await context.route('**/api/v1/health', async (route) => {
    const read = Promise.withResolvers();
    reads.push(read);
    if (await read.promise === 'fail') await route.fulfill({ status: 500, json: { error: 'store down' } });
    else await route.fallback();
  });
  const chart = await open('/instruments/smoke-test?granularity=M5');
  const waiting = async (n) => { for (let i = 0; reads.length < n; i++) { assert.ok(i < 100, `the page sent ${reads.length} of ${n} reads`); await delay(50); } };
  const again = () => chart.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await waiting(1);
  await again();
  await waiting(2);
  reads[0].resolve();
  await shows(chartBot(chart), 'Bot paused · M5'); // while the second read still runs

  await stack.call('POST', `/bot-pauses/${(await stack.pauses())['SMOKE/TEST|M5']}/resume`);
  await again();
  await waiting(3);
  reads[2].resolve();
  await shows(chartBot(chart), 'Bot on · M5');
  await Promise.all([chart.waitForResponse((r) => r.url().endsWith('/api/v1/health') && r.status() === 500), reads[1].resolve('fail')]);
  await delay(200);
  await shows(chartBot(chart), 'Bot on · M5');
}, PAUSE_SETTINGS);

await scenario('a failed settings read keeps the bots on the Desk with an unknown state', 'go', 390, async ({ stack, open, context }) => {
  const { revision, settings: { bot } } = await stack.stored();
  const bots = { ...bot.bots, 'WTICO/USD|M5': { ...bot.bots['WTICO/USD|M5'], enabled: true } };
  await stack.call('PATCH', '/settings', { bot: { ...bot, bots }, baseRevision: revision });
  stack.engineValues = { bot: { bots } };
  stack.pause('BTC/USD', 'M5');
  await context.clock.install();
  const desk = await open('/');
  const nextRead = () => desk.clock.fastForward(60_000);
  await shows(tile(desk, 'WTI oil'), 'Bot on · M5');
  await shows(tile(desk, 'Bitcoin'), 'Bot paused · M5');

  // neither settings source answers
  const refuse = (route) => route.fulfill({ status: 500, json: { error: 'store down' } });
  await context.route('**/api/v1/settings', refuse);
  stack.engineDown = true;
  await nextRead();
  await shows(tile(desk, 'WTI oil'), 'Bot state unknown · M5');
  await shows(tile(desk, 'Bitcoin'), 'Bot state unknown · M5');
  await lacks(desk.locator('main'), /Bot (on|paused)/);
  await fits(desk);

  // the engine answers, but the health route says that Go owns the bot
  stack.engineDown = false;
  await nextRead();
  await shows(tile(desk, 'Bitcoin'), 'Bot paused · M5');
  await shows(tile(desk, 'WTI oil'), 'Bot state unknown · M5');
  await lacks(desk.locator('main'), /Bot on/);

  await context.unroute('**/api/v1/settings', refuse);
  await nextRead();
  await shows(tile(desk, 'WTI oil'), 'Bot on · M5');
});

await scenario('a Go bot shows an unknown state when only the Go settings cannot be read', 'go', 390, async ({ stack, open, context }) => {
  stack.engineValues = { bot: { bots: { ...BOTS, 'WTICO/USD|M5': { ...BOTS['WTICO/USD|M5'], enabled: true } } } };
  stack.pause('WTICO/USD', 'M5');
  await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  const held = Promise.withResolvers();
  let healthDown = false;
  await context.route('**/api/v1/health', async (route) => {
    await held.promise;
    await (healthDown ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback());
  });
  const page = await open();
  const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Paper bots', exact: true }) });
  const noneOn = async () => assert.equal(await card.getByText(/^on$|\d on/).count(), 0, 'the card shows a bot as on');
  const plainNote = async () => {
    await shows(card, 'Paper trading only. Agents on this console only advise. They never place orders on the paper portfolio.');
    await lacks(card, /own settings page/);
  };
  await shows(card, 'reading state…');
  await noneOn();
  await plainNote();
  held.resolve();
  for (healthDown of [false, true]) {
    if (healthDown) await page.reload();
    await says(card, 'alert', 'The Go settings could not be read, so the state of the paper bots is unknown: store down.');
    await shows(card, 'state unknown');
    assert.equal(await card.getByText('State unknown', { exact: true }).count(), 3);
    await noneOn();
    await plainNote();
    await fits(page);
  }
  await card.screenshot({ path: join(OUT, 'settings-go-settings-unread-390.png') });
});

await browser.close();
if (failed) { console.error(`${failed} scenario(s) failed`); process.exitCode = 1; }
