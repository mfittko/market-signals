// Settings page checks of the built console in WebKit. Each scenario starts its own api on a free port with its own
// database in a temporary directory and without an engine. The browser sends every /api/v1 request to that api, so
// the shared stack of the other tests is never changed. Only the console server reads it, to check that the address
// of an instrument page exists, so such a page must use the instrument of seed.sh.
//   E2E_BASE_URL  console origin (default http://127.0.0.1:13000)
//   E2E_API_BIN   the built api, go build -o <file> ./cmd/api (required)
//   E2E_OUT       screenshots of the card and of each failing scenario
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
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

// The provider is unset, and the model is stored only in the old flat key. One bot is on.
const GO_SETTINGS = {
  OPENAI_API_KEY: 'sk-e2e', OPENAI_BASE_URL: 'https://models.example/v1', model: 'old-model', port: 8787, GNEWS_MODE: 'off',
  watchers: 'WTICO/USD|M5, XAU/USD|H1', bot: { riskPct: 2, bots: { ...BOTS, 'WTICO/USD|M5': { ...BOTS['WTICO/USD|M5'], enabled: true } } },
};
const BOTS_OFF = { ...GO_SETTINGS, bot: { riskPct: 2, leverage: { 'XAU/USD': 5 }, bots: BOTS } };

// goSettings are the first settings that the api stores.
async function startStack(goSettings) {
  const dir = mkdtempSync(join(tmpdir(), 'settings-e2e-'));
  const db = join(dir, 'ms.db');
  const probe = createServer();
  const port = await listen(probe);
  await new Promise((done) => probe.close(done));
  const env = {
    PATH: process.env.PATH, HOME: dir, MS_API_ADDR: `127.0.0.1:${port}`, MS_DB_PATH: db,
    MS_ALLOWED_ORIGINS: new URL(BASE).host, MS_WORKER_TOKEN: 'e2e-w', MS_INGEST_TOKEN: 'e2e-i', MS_OPERATOR_TOKEN: 'e2e-o',
    HTTPS_PROXY: 'http://127.0.0.1:9', // a closed port, so no price or model provider is called
  };
  let log = '';
  // the api reads ../config/spreads.json; the other files stay missing, because their first content would change the scenarios
  for (const name of ['config', 'api']) mkdirSync(join(dir, name));
  copyFileSync(new URL('../../../config/spreads.json', import.meta.url), join(dir, 'config', 'spreads.json'));
  const child = spawn(resolve(BIN), [], { cwd: join(dir, 'api'), env, stdio: ['ignore', 'ignore', 'pipe'] });
  child.stderr.on('data', (d) => { log += d; });
  const url = `http://127.0.0.1:${port}/api/v1`;
  const call = async (method, path, body) => {
    const res = await fetch(url + path, { method, headers: { authorization: 'Bearer e2e-o', 'content-type': 'application/json' }, body: body && JSON.stringify(body) });
    if (!res.ok) throw new Error(`${method} ${path} answered ${res.status}: ${await res.text()}`);
    return res.json();
  };
  const stack = {
    url, call, log: () => log,
    stored: () => call('GET', '/settings'),
    holdPosition(instrument, granularity) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare(`INSERT INTO ledger_positions (instrument, granularity, side, notional, units, entry_price, entry_time, leverage, margin, stop, last_mark, last_mark_at)
        VALUES (?, ?, 'long', 200, 2, 100, '2026-01-02T12:01:00.000000Z', 2, 100, 95, 103, '2026-01-02T12:02:00.000000Z')`).run(instrument, granularity);
      store.close();
    },
    candles(instrument) { // 60 old M5 bars
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      const insert = store.prepare("INSERT INTO candles (instrument, granularity, time, open, high, low, close, volume) VALUES (?, 'M5', ?, 70, 71, 69, ?, 10)");
      for (let i = 0; i < 60; i++) insert.run(instrument, new Date(Date.UTC(2026, 0, 2, 12, 5 * i)).toISOString().replace('Z', '000Z'), 70 + Math.sin(i / 5));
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
    strategies(rows) { // [name, active, archived]
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      const insert = store.prepare(`INSERT INTO strategies (name, version, prompt, created_by, created_at, active, archived, dedicated)
        VALUES (?, 1, 'Buy.', 'e2e', '2026-01-02T12:00:00.000000Z', ?, ?, 0)`);
      for (const row of rows) insert.run(...row);
      store.close();
    },
    // The api refuses an enabled bot without its watched pair, so only the store can hold one.
    enableBot(combo) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare("UPDATE settings SET value = json_set(value, ?, json('true')) WHERE key = 'bot'").run(`$.bots."${combo}".enabled`);
      store.close();
    },
    watch(pair) { // only an older store can hold a pair that the api refuses
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare("UPDATE settings SET value = json_quote(json_extract(value, '$') || ', ' || ?) WHERE key = 'watchers'").run(pair);
      store.close();
    },
    addAlpaca(ticker, kind, name = ticker) { // as the routes of the card "Alpaca prices" store it, which need a key
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare("INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES ('ALP/' || ?1, ?4, ?2, 'alpaca', ?1, ?3)").run(ticker, kind === 'etf' ? 'funds' : 'stocks', kind, name);
      store.close();
    },
    halt(halted) {
      const store = new DatabaseSync(db);
      store.exec('PRAGMA busy_timeout = 5000');
      store.prepare('UPDATE ledger_account SET halted = ?').run(halted);
      store.close();
    },
    pauses: async () => Object.fromEntries((await call('GET', '/health')).bots.map((b) => [b.combo, b.pause?.id ?? null])),
    async stop() {
      if (child.exitCode === null) { child.kill(); await once(child, 'exit'); }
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
    await call('PATCH', '/settings', goSettings);
  } catch (e) { await stack.stop(); throw e; }
  return stack;
}

const OANDA_OK = { id: 'oanda', name: 'OANDA', state: 'ok', checkedAt: '2026-12-31T14:05:06.123456789Z', failing: [], stale: [], instruments: 18, instrumentUses: [], offSince: null, holding: [], alertRules: 0 };

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
async function scenario(name, width, run, goSettings = GO_SETTINGS, device = {}) {
  const stack = await startStack(goSettings);
  const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'en-US', ...device });
  context.setDefaultTimeout(10_000);
  // the event stream never ends, and no scenario needs it
  await context.route('**/api/v1/**', (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (pathname === '/api/v1/stream') return route.abort();
    return route.fetch({ url: stack.url + pathname.slice('/api/v1'.length) + search }).then((response) => route.fulfill({ response })).catch(() => {});
  });
  // The card Alpaca gets only prepared answers. A key request without one fails the scenario and never reaches the api.
  const unprepared = [];
  await context.route('**/api/v1/alpaca', (route) => route.fulfill({ json: { connected: false, numberEnd: '' } }));
  // the test api reaches no price provider, so the state in its own answer changes as soon as its first sweep ends
  await context.route('**/api/v1/sources/oanda', (route) => route.fulfill({ json: OANDA_OK }));
  await context.route('**/api/v1/operator/alpaca/key', (route) => { unprepared.push(route.request().method()); return route.abort(); });
  const engineCalls = [];
  context.on('request', (r) => { if (r.url().includes('/api/v1/engine')) engineCalls.push(`${r.method()} ${r.url()}`); });
  const pages = [];
  const open = async (path = '/bots') => { const page = await context.newPage(); pages.push(page); await page.goto(BASE + path); return page; };
  try {
    await run({ stack, open, context });
    assert.deepEqual(engineCalls, [], 'the page asked the engine');
    assert.deepEqual(unprepared, [], 'a key request has no prepared answer');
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
const signalsBox = (page, pair) => cardOf(page).getByRole('checkbox', { name: `Signal alerts ${pair}`, exact: true });
const botRows = (page) => cardOf(page).locator('.bot-table td > a').allInnerTexts();
const fieldOf = (page, name) => cardOf(page).getByRole('combobox', { name, exact: true });
const gateOf = (page) => page.getByRole('group', { name: 'No-trade gate', exact: true });
const says = (region, role, text) => region.getByRole(role).filter({ hasText: text }).waitFor();
const focused = (locator) => locator.evaluate((el) => el === document.activeElement);
const ticked = (locator, on) => locator.and(locator.page().locator(on ? ':checked' : ':not(:checked)')).waitFor();
const badge = (page, name) => page.locator('a.card.inst').filter({ hasText: name }).getByText('Bot on · M5', { exact: true });
// The tabs with their cards. A locator by role finds nothing in a hidden tab, so a check opens the tab of its card first.
const AREAS = {
  Notifications: ['Alerts and notifications'], Models: ['Chat and model', 'Model of the alert filter', 'Prediction model', 'Voice'],
  Providers: ['Alpaca', 'Alpaca prices', 'OANDA prices'], Theme: ['Theme'],
};
const tabNamed = (page, name) => page.getByRole('tab', { name, exact: true });
// the menu changes the page without a load, so the browser tab keeps its held settings
const toBots = (page) => page.getByRole('link', { name: 'Bots', exact: true }).click();
// the tab is the only selected one and the only one in the tab order, and the page shows exactly its cards
const showsArea = async (page, name) => {
  await tabNamed(page, name).and(page.locator('[aria-selected=true]')).waitFor();
  const seen = await page.evaluate(() => ({
    tabs: [...document.querySelectorAll('[role=tab]')].filter((el) => el.ariaSelected === 'true' || el.tabIndex === 0).map((el) => el.textContent),
    cards: [...document.querySelectorAll('main section.card')].filter((el) => el.checkVisibility()).map((el) => el.querySelector('h2').textContent.replace(/ \(.*/, '')),
  }));
  assert.deepEqual(seen, { tabs: [name], cards: AREAS[name] });
  await page.getByRole('tabpanel', { name, exact: true }).waitFor();
};
// the text of the page in each tab
const textOfTabs = async (page) => {
  const texts = [];
  for (const name of Object.keys(AREAS)) { await tabNamed(page, name).click(); await showsArea(page, name); texts.push(await page.locator('main').innerText()); }
  return texts.join('\n');
};

await scenario('a setting, a watcher toggle and a bot are saved in Go only', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
  const before = (await stack.stored()).settings;
  const pair = page.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true });
  const key = page.getByRole('group', { name: 'Chat and model', exact: true }).getByLabel('API key');
  const [values, own] = ['Signal values', 'Model of the alert filter'].map((name) => page.getByRole('group', { name, exact: true }));
  const [bars, limit] = [values.getByLabel('Fresh flip window'), own.getByLabel('Filter completion token limit')];
  await ticked(pair, false);
  await page.getByRole('link', { name: 'Settings', exact: true }).click();
  await limit.fill('600');
  await own.getByRole('button', { name: 'Save', exact: true }).click();
  await says(own, 'status', 'Saved.');
  await page.getByRole('link', { name: 'Alerts', exact: true }).click();
  await bars.fill('4');
  await values.getByRole('button', { name: 'Save', exact: true }).click();
  await says(values, 'status', 'Saved.');
  await pair.click();
  await says(page.getByRole('group', { name: 'Signal alerts per instrument', exact: true }), 'status', 'Signal alerts for BTC/USD M5 are on.');
  await toBots(page);
  await botBox(page, 'BTC/USD M5').click();
  await says(cardOf(page), 'status', 'The BTC/USD M5 paper bot is on.');

  await page.reload();
  await ticked(botBox(page, 'BTC/USD M5'), true);
  await ticked(botBox(page, 'XAU/USD H1'), false);
  await page.getByRole('link', { name: 'Alerts', exact: true }).click();
  await ticked(pair, true);
  assert.equal(await bars.inputValue(), '4');
  await page.getByRole('link', { name: 'Settings', exact: true }).click();
  assert.equal(await limit.inputValue(), '600');
  assert.deepEqual([await key.inputValue(), await key.getAttribute('placeholder')], ['', '•••'], 'the stored key is not masked');
  const want = structuredClone(before);
  Object.assign(want, { freshBars: 4, filterMaxCompletionTokens: 600, watchers: 'WTICO/USD|M5, XAU/USD|H1, BTC/USD|M5' });
  want.bot.bots['BTC/USD|M5'].enabled = true;
  assert.equal(want.OPENAI_API_KEY, '•••', 'the api shows the stored key');
  assert.deepEqual([want.NEWSAPI_AI_MODE, want.GNEWS_MODE, want.sentinelSourceFootnotes], ['shadow', 'auto', '0']);
  assert.deepEqual((await stack.stored()).settings, want, 'a save changed another field or bot');
}, { ...GO_SETTINGS, NEWSAPI_AI_MODE: 'shadow', GNEWS_MODE: 'auto', sentinelSourceFootnotes: '0' });

await scenario('a refusal below the bot switch scrolls into view', 390, async ({ open }) => {
  const page = await open();
  const box = botBox(page, 'BTC/USD M5');
  await ticked(box, false);

  // the refusal appears below the control, outside a short window, and must scroll into view
  await page.setViewportSize({ width: 390, height: 260 });
  await box.focus();
  await box.evaluate((el) => el.scrollIntoView({ block: 'end' }));
  await page.keyboard.press('Space');
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5. Tick "Signal alerts" in the row of each of these bots, then repeat your change.');
  const place = () => cardOf(page).getByRole('alert').first().evaluate((el) => { const r = el.getBoundingClientRect(); return [r.top, r.bottom, document.querySelector('.nav').getBoundingClientRect().bottom, innerHeight]; });
  const visible = async () => {
    const [top, bottom, nav, height] = await place();
    assert.ok(top >= nav && Math.floor(bottom) <= height, `the refusal at ${top} to ${bottom} is not between the navigation at ${nav} and the window end at ${height}`);
  };
  await visible();
  // from the end of the page, the refusal must not stay under the sticky navigation
  await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
  const [covered, , navigation] = await place();
  assert.ok(covered < navigation, `the refusal at ${covered} starts below the navigation at ${navigation}, so this check proves nothing`);
  await page.keyboard.press('Space');
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5.');
  await visible();

  const size = await box.locator('..').boundingBox();
  assert.ok(size.width >= 24 && size.height >= 24, `the hit area is ${size.width} x ${size.height} px`);
  await box.locator('..').click({ position: { x: 1, y: 1 } });
  await says(cardOf(page), 'alert', 'Not watched: BTC/USD M5.');
});

for (const width of [1280, 390]) {
  await scenario('a Go bot is switched by keyboard without the engine', width, async ({ stack, open }) => {
    const before = await stack.stored();
    const page = await open();
    const box = botBox(page, 'WTICO/USD M5');
    await ticked(box, false);
    const card = cardOf(page);
    assert.match(await card.innerText(), /A bot that is off opens nothing\. Its open position keeps its stop and target\. A strategy can exclude a pair, and then the bot opens nothing there\./);
    assert.doesNotMatch(await card.innerText(), /PATCH/);
    // of both saves and of a failed read of the settings, and the status of the search
    for (const [role, count] of [['status', 4], ['alert', 3]]) assert.equal(await card.getByRole(role).count(), count, `a region ${role} is not mounted before a save`);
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

    await page.reload();
    await ticked(box, true);
    const desk = await open('/');
    await badge(desk, 'WTI oil').waitFor();
    assert.equal(await badge(desk, 'Bitcoin').count(), 0);

    // a bot whose pair is not watched
    const refused = botBox(page, 'BTC/USD M5');
    await refused.focus();
    await page.keyboard.press('Space');
    await says(card, 'alert', 'Each bot that is on needs its watched pair. Not watched: BTC/USD M5. Tick "Signal alerts" in the row of each of these bots, then repeat your change.');
    assert.doesNotMatch(await card.innerText(), /bot_needs_pair|BTC\/USD\|M5/);
    assert.ok(await focused(refused), 'the checkbox keeps the focus after a refusal');
    await ticked(refused, false);
    assert.equal((await stack.stored()).revision, after.revision);

    await box.focus();
    await page.keyboard.press('Space');
    await says(card, 'status', 'The WTICO/USD M5 paper bot is off.');
    assert.deepEqual((await stack.stored()).settings, before.settings);
  }, BOTS_OFF);
}

for (const width of [1280, 390]) {
  await scenario('a stale save of the bot card conflicts', width, async ({ stack, open }) => {
    const [winner, loser] = [await open(), await open()];
    const box = botBox(loser, 'XAU/USD H1');
    await ticked(box, false);
    await botBox(winner, 'WTICO/USD M5').click();
    await says(cardOf(winner), 'status', 'paper bot is on.');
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
    // a repeated save stays refused
    await box.click();
    await says(cardOf(loser), 'alert', conflict);
    assert.equal(patches.length, 2);
    assert.equal(new Set(patches).size, 1, 'the tab took a fresh revision without a reload');
    assert.ok(patches[0] < before.revision);
    assert.deepEqual(await stack.stored(), before, 'a stale save stored something');

    // the page is shorter without the conflict messages, and its end must not limit the position
    await loser.addStyleTag({ content: 'body { padding-bottom: 100vh; }' });
    // WebKit scrolls to a focused control one frame after focus(), so the button comes into view first and the page must stand still for two frames
    await again.evaluate((el) => el.scrollIntoView({ block: 'nearest' }));
    await again.focus();
    await loser.waitForFunction(() => { const before = window.lastScroll; window.lastScroll = scrollY; return before === scrollY; });
    const scroll = await loser.evaluate(() => scrollY);
    await loser.keyboard.press('Enter');
    await says(cardOf(loser), 'status', 'Settings reloaded.');
    assert.ok(await focused(cardOf(loser)), 'Reload moves the focus to the card with the conflict');
    await ticked(botBox(loser, 'WTICO/USD M5'), true);
    assert.equal(await loser.evaluate(() => scrollY), scroll, 'Reload moved the page');
    await box.click();
    await says(cardOf(loser), 'status', 'The XAU/USD H1 paper bot is on.');
    const { settings } = await stack.stored();
    assert.deepEqual(['WTICO/USD|M5', 'XAU/USD|H1'].map((c) => settings.bot.bots[c].enabled), [true, true]);
  }, BOTS_OFF);
}

await scenario('a queued bot save keeps the refusal of the save before it', 1280, async ({ stack, open }) => {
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
  assert.equal(await cardOf(page).getByRole('alert').first().innerText(), '', 'a new click keeps a refusal that was visible');
});

await scenario('a queued bot save keeps the note of the unconfirmed save before it', 1280, async ({ stack, open }) => {
  const page = await open();
  const [lost, accepted] = [botBox(page, 'WTICO/USD M5'), botBox(page, 'XAU/USD H1')];
  await ticked(lost, true);
  let release;
  const held = new Promise((done) => { release = done; });
  let patches = 0;
  // a proxy answers the first save, and the api never gets it
  await page.route('**/api/v1/settings', async (route) => {
    if (route.request().method() !== 'PATCH') return route.fallback();
    const first = ++patches === 1;
    await held;
    return first ? route.fulfill({ status: 200, contentType: 'text/html', body: '<html><body>Bad gateway</body></html>' }) : route.fallback();
  });
  await lost.click();
  await accepted.click();
  release();
  await says(cardOf(page), 'alert', /The save was not confirmed\. Reload to see the stored settings\..*Saved\. The XAU\/USD H1 paper bot is on\./);
  const again = cardOf(page).getByRole('button', { name: 'Reload', exact: true });
  await again.waitFor();
  assert.equal(patches, 2);
  const { bots } = (await stack.stored()).settings.bot;
  assert.deepEqual([bots['WTICO/USD|M5'].enabled, bots['XAU/USD|H1'].enabled], [true, true]);
  await again.click();
  await says(cardOf(page), 'status', 'Settings reloaded.');
  assert.equal(await cardOf(page).getByRole('alert').first().innerText(), '', 'the note stays after Reload');
  await ticked(lost, true);
});

await scenario('a failed reload keeps the conflict', 1280, async ({ open }) => {
  const [winner, loser] = [await open('/settings#notifications'), await open('/settings#notifications')];
  const gate = gateOf(loser), llm = loser.getByRole('group', { name: 'Chat and model', exact: true });
  await ticked(gate.getByRole('checkbox'), true);
  await gateOf(winner).getByRole('checkbox').click();
  await says(gateOf(winner), 'status', 'Saved.');
  await gateOf(loser).getByRole('checkbox').click();
  const again = gate.getByRole('button', { name: 'Reload', exact: true });
  await again.waitFor();
  let down = true;
  await loser.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'down' } }) : route.fallback()));
  await again.click();
  const failure = 'The settings could not be read again.';
  await says(gate, 'alert', failure);
  // the other card shows the failed read too, and its own Reload fails
  await tabNamed(loser, 'Models').click();
  const other = llm.getByRole('button', { name: 'Reload', exact: true });
  await other.waitFor();
  await Promise.all([loser.waitForResponse((r) => r.url().endsWith('/api/v1/settings')), other.click()]);
  await llm.getByRole('button', { name: 'Save', exact: true }).and(loser.locator(':enabled')).waitFor();
  down = false;
  await tabNamed(loser, 'Notifications').click();
  await again.click();
  await says(gate, 'status', 'Settings reloaded.');
  assert.ok(await focused(gate));
  await ticked(gate.getByRole('checkbox'), false);
  await tabNamed(loser, 'Models').click();
  assert.equal(await llm.getByRole('alert').innerText(), '', 'the card of the model keeps a read failure after the Reload of the gate');

  // a new conflict of the gate, its failed Reload, then a successful Reload in the card of the model
  await gateOf(winner).getByRole('checkbox').click();
  await ticked(gateOf(winner).getByRole('checkbox'), true);
  await tabNamed(loser, 'Notifications').click();
  await gate.getByRole('checkbox').click();
  await again.waitFor();
  down = true;
  await again.click();
  await says(gate, 'alert', failure);
  down = false;
  await tabNamed(loser, 'Models').click();
  await llm.getByRole('button', { name: 'Reload', exact: true }).click();
  await says(llm, 'status', 'Settings reloaded.');
  await tabNamed(loser, 'Notifications').click();
  assert.equal(await gate.getByRole('alert').innerText(), '', 'the gate keeps a read failure after the Reload of the card of the model');
}, BOTS_OFF);

await scenario('the alerts box of an instrument page saves in turn with the page Bots', 1280, async ({ stack, open }) => {
  const page = await open('/instruments/smoke-test');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held; await route.fallback(); });
  await Promise.all([
    page.waitForRequest((r) => r.method() === 'PATCH' && r.url().endsWith('/api/v1/settings')),
    page.getByRole('checkbox', { name: 'Signal alerts M5', exact: true }).click(),
  ]);
  let reads = 0;
  page.on('request', (r) => { if (r.method() === 'GET' && r.url().endsWith('/api/v1/settings')) reads++; });
  await toBots(page);
  await page.waitForURL('**/bots');
  const box = botBox(page, 'XAU/USD H1');
  await page.locator('main').getByText('Loading…', { exact: true }).waitFor(); // the page waits for its first read, which waits for the save
  const early = reads;
  release();
  assert.equal(early, 0, 'the settings were read during the save');
  await ticked(box, false);
  await box.click();
  await says(cardOf(page), 'status', 'The XAU/USD H1 paper bot is on.');
  const { settings } = await stack.stored();
  assert.match(settings.watchers, /SMOKE\/TEST\|M5/);
  assert.equal(settings.bot.bots['XAU/USD|H1'].enabled, true);
});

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
  await scenario('each card reads and saves in Go', width, async ({ stack, open }) => {
    const page = await open('/settings#models');
    const sent = patchesOf(page);
    const [llm, alerts, prediction] = ['Chat and model', 'Alerts and notifications', 'Prediction model'].map((n) => cardNamed(page, n));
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
    const text = await textOfTabs(page);
    assert.doesNotMatch(text, /engine|settings\.json|sk-e2e|Chart indicators|Keep candle data|read-only/i);
    assert.doesNotMatch(text, /\bGo\b/);
    assert.doesNotMatch(text, /NewsAPI\.ai mode|GNews mode|source footnotes/i);
    for (const [tab, ...cards] of [['Notifications', alerts], ['Models', llm, prediction]]) {
      await tabNamed(page, tab).click();
      if (tab === 'Notifications') await gateOf(page).getByText('Alert rules are not muted.', { exact: true }).waitFor();
      for (const card of cards) assert.ok(await card.getByRole('status').count() && await card.getByRole('alert').count(), 'a region is not mounted before the save');
    }

    assert.deepEqual(await provider.locator('option').allInnerTexts(), ['openai-compatible', 'openai', 'claude-code', 'none'], 'the card offers a provider that Go cannot run');

    // only a save that changes the model or the provider moves the flat model
    await tokens.fill('2048');
    await saves(llm, saveIn(llm), { maxCompletionTokens: 2048 });
    await model.fill('new-model');
    await saves(llm, saveIn(llm), { model: null, models: { 'openai-compatible': 'new-model' } });
    // the browser stops a missing model and a missing base URL, and Go refuses another base URL
    const count = sent.length;
    for (const missing of ['', '  ']) {
      await model.fill(missing);
      await pressed(page, saveIn(llm));
      assert.equal(await model.evaluate((el) => el.validity.valid), false, `the model "${missing}" is accepted`);
    }
    await model.fill('new-model');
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

    const pushover = alerts.getByRole('checkbox', { name: /^Pushover/ });
    const reason = alerts.getByText('Save both keys below first. Then you can switch this on.', { exact: true });
    const stays = async (what) => {
      const blank = sent.length;
      await pressed(page, pushover);
      await reason.waitFor();
      await ticked(pushover, false);
      assert.equal(sent.length, blank, `Pushover was switched on with ${what}`);
    };
    await tabNamed(page, 'Notifications').click();
    await stays('no key');
    await alerts.getByLabel('Pushover user key').fill('user-1');
    await saves(alerts, saveIn(alerts, 'Save Pushover keys'), { PUSHOVER_USER: 'user-1' }, { PUSHOVER_USER: MASK });
    const blank = sent.length;
    await page.keyboard.press('Enter');
    assert.equal(sent.length, blank, 'a button without a typed key saved');
    await stays('one key');
    await alerts.getByLabel('Pushover app token').fill('token-1');
    await saves(alerts, saveIn(alerts, 'Save Pushover keys'), { PUSHOVER_TOKEN: 'token-1' }, { PUSHOVER_TOKEN: MASK });
    assert.equal(await reason.count(), 0, 'the reason stays with both keys');
    await saves(alerts, pushover, { PUSHOVER_ENABLED: '1' });

    await tabNamed(page, 'Models').click();
    await prediction.getByLabel('TypeSafe API key').fill('ts-1');
    await saves(prediction, saveIn(prediction, 'Save key'), { TYPESAFE_API_KEY: 'ts-1' }, { TYPESAFE_API_KEY: MASK });
    await saves(prediction, prediction.getByRole('checkbox'), { predictionEnabled: '1' });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');
    await page.screenshot({ path: join(OUT, `settings-go-only-${width}.png`), fullPage: true });

    await page.reload();
    await llm.waitFor();
    assert.deepEqual([await provider.inputValue(), await model.inputValue(), await base.inputValue(), await tokens.inputValue()],
      ['openai-compatible', 'new-model', 'https://models.example/v2', '2048'], 'the reload shows other model settings');
    await ticked(prediction.getByRole('checkbox'), true);
    await tabNamed(page, 'Notifications').click();
    await ticked(alerts.getByRole('checkbox', { name: /^Pushover/ }), true);
  }, GO_SETTINGS);
}

const watchersOf = (page) => cardNamed(page, 'Signal alerts per instrument');
const pairBox = (page, pair) => watchersOf(page).getByRole('checkbox', { name: `${pair} alerts`, exact: true });
const alertsOf = (page) => cardNamed(page, 'Signal alerts');
const alertsBox = (page) => alertsOf(page).getByRole('checkbox', { name: 'Signal alerts M5', exact: true });
const ready = (box) => box.and(box.page().locator(':enabled')).waitFor();
const fits = async (page) => assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');

const valuesOf = (page) => cardNamed(page, 'Signal values');
const valueFields = (page) => ['Fresh flip window', 'Impulse volume multiple', 'Impulse volume window', 'Impulse cooldown'].map((name) => valuesOf(page).getByLabel(name));
const shownValues = (page) => Promise.all(valueFields(page).map((field) => field.inputValue()));
const SIGNAL_VALUES = { freshBars: 2, impulseVolMult: 2.5, impulseVolWindow: 30, impulseCooldownBars: 4 };
const VALUES_SAVED = 'Saved. The next check uses these values.';
for (const width of [1280, 390]) {
  await scenario('the page Alerts shows the signal values and saves only the typed ones', width, async ({ stack, open }) => {
    const page = await open('/alerts');
    const sent = patchesOf(page), last = () => { const { baseRevision, ...patch } = sent.at(-1); return patch; };
    const [card, save, [bars, multiple, , cooldown]] = [valuesOf(page), saveIn(valuesOf(page)), valueFields(page)];
    const before = (await stack.stored()).settings;
    await card.getByText('These values apply to all pairs. The paper bots use them too. Alert rules and the checks of agent positions use the impulse values.', { exact: true }).waitFor();
    assert.deepEqual(await shownValues(page), ['2', '2.5', '30', '4']);
    await ready(pairBox(page, 'BTC/USD M5')); // the table has its rows
    for (const [w, height] of [[390, 844], [561, 900], [844, 340], [1440, 900], [1728, 1000]]) {
      await page.setViewportSize({ width: w, height });
      const [table, at] = [await watchersOf(page).boundingBox(), await card.boundingBox()];
      const gap = at.y - table.y - table.height;
      assert.ok(gap > 0 && gap <= 20 && at.x === table.x && at.width === table.width, `at ${w} px the card stands at ${JSON.stringify(at)} and the table at ${JSON.stringify(table)}`);
      const units = await card.locator('label > span.muted').evaluateAll((els) => els.map((el) => el.getBoundingClientRect().top - el.parentElement.getBoundingClientRect().top));
      assert.ok(units.length === 4 && units.every((top) => top < 8), `at ${w} px a unit stands below its label: ${units}`);
      await fits(page);
    }
    await page.setViewportSize({ width, height: 900 });

    await bars.fill('1.5');
    await pressed(page, save);
    await says(card, 'alert', 'Not saved. Fresh flip window: must be an integer from 0 to 2147483647. Correct the value, then save again.');
    assert.equal(await bars.inputValue(), '1.5');
    assert.deepEqual((await stack.stored()).settings, before);
    await bars.fill('3');
    await cooldown.fill(''); // returns to the default
    await pressed(page, save);
    await says(card, 'status', VALUES_SAVED);
    assert.ok(await focused(save), 'the button lost the focus');
    assert.deepEqual(last(), { freshBars: 3, impulseCooldownBars: null });
    const { impulseCooldownBars, ...rest } = before;
    assert.deepEqual((await stack.stored()).settings, { ...rest, freshBars: 3 });
    assert.deepEqual(await shownValues(page), ['3', '2.5', '30', '']);

    // text that is typed while a save runs stays, and only that text goes with the next save
    const held = Promise.withResolvers();
    await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held.promise; await route.fallback(); });
    await bars.fill('6');
    await save.click();
    await says(card, 'status', 'Saving…');
    await multiple.fill('3.5');
    held.resolve();
    await says(card, 'status', VALUES_SAVED);
    assert.deepEqual([last(), await shownValues(page)], [{ freshBars: 6 }, ['6', '3.5', '30', '']]);
    await Promise.all([page.waitForResponse((r) => r.request().method() === 'PATCH'), save.click()]);
    await says(card, 'status', VALUES_SAVED);
    assert.deepEqual(last(), { impulseVolMult: 3.5 });
  }, { ...GO_SETTINGS, ...SIGNAL_VALUES });

  await scenario('a stale save of the signal values conflicts, and a new read keeps the typed text', width, async ({ stack, open }) => {
    const [winner, loser] = [await open('/alerts'), await open('/alerts')];
    const [card, [bars, , , cooldown]] = [valuesOf(loser), valueFields(loser)];
    await bars.fill('9');
    await valueFields(winner)[0].fill('5');
    await saveIn(valuesOf(winner)).click();
    await says(valuesOf(winner), 'status', VALUES_SAVED);
    const before = await stack.stored();
    await pressed(loser, saveIn(card));
    await says(card, 'alert', 'Another tab or client changed the settings.');
    assert.deepEqual([await stack.stored(), await bars.inputValue()], [before, '9']);
    const reload = saveIn(card, 'Reload');
    let down = true;
    await loser.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'down' } }) : route.fallback()));
    await reload.click();
    await says(card, 'alert', 'The settings could not be read again. Try Reload again.');
    assert.equal(await bars.inputValue(), '9', 'a failed Reload dropped the typed text');
    down = false;
    await cooldown.evaluate((el) => { el.dataset.filled = ''; }); // as the copilot marks a field
    await reload.click();
    await says(card, 'status', 'Settings reloaded.');
    assert.ok(await focused(card), 'Reload moves the focus to the card');
    assert.deepEqual(await shownValues(loser), ['5', '2.5', '30', '4']);
    assert.equal(await card.locator('[data-filled]').count(), 0, 'a mark of the copilot stays after Reload');
    await bars.fill('9');
    await pressed(loser, saveIn(card));
    await says(card, 'status', VALUES_SAVED);
    assert.equal((await stack.stored()).settings.freshBars, 9);

    // the next visit shows the held values at once, and its later answer changes only the field without typed text
    await toBots(loser);
    await ready(botBox(loser, 'XAU/USD H1'));
    await stack.call('PATCH', '/settings', { freshBars: 7, impulseCooldownBars: 8, baseRevision: (await stack.stored()).revision });
    const held = Promise.withResolvers();
    await loser.route('**/api/v1/settings', async (route) => { await held.promise; await route.fallback(); });
    await loser.getByRole('link', { name: 'Alerts', exact: true }).click();
    await card.waitFor();
    assert.deepEqual(await shownValues(loser), ['9', '2.5', '30', '4']);
    await cooldown.fill('1');
    held.resolve();
    await ready(saveIn(card));
    assert.deepEqual(await shownValues(loser), ['7', '2.5', '30', '1']);
  }, { ...GO_SETTINGS, ...SIGNAL_VALUES });
}

await scenario('with a failed first read of the settings the other alert cards show, and Reload brings the signal values', 390, async ({ open, context }) => {
  let down = true;
  await context.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  const page = await open('/alerts');
  await says(watchersOf(page), 'alert', 'The settings could not be read: store down');
  for (const name of ['Recent', 'Alert rules', 'Follow-through watches']) await page.getByRole('heading', { name, exact: true }).waitFor();
  assert.equal(await valuesOf(page).count(), 0, 'the card shows without stored values');
  down = false;
  await saveIn(watchersOf(page), 'Reload').click();
  await valuesOf(page).waitFor();
  assert.deepEqual(await shownValues(page), ['2', '2.5', '30', '4']);
}, { ...GO_SETTINGS, ...SIGNAL_VALUES });

await scenario('the key of the voice provider is stored and cleared, and it is never shown', 390, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const card = cardNamed(page, 'Voice'), key = card.getByLabel('Inworld API key');
  const stored = async () => (await stack.stored()).settings.INWORLD_API_KEY;
  await card.getByText('Voice sends your speech, the conversation and the page data to Inworld in the USA, and to the language model that Inworld calls. The platform stores the text and no audio. The key needs the right for the Realtime API only.', { exact: true }).waitFor();
  const sent = patchesOf(page);
  for (const name of ['Save key', 'Clear key']) await pressed(page, saveIn(card, name));
  assert.deepEqual(sent, [], 'a button without a key saved');
  for (const value of ['voice-1', 'voice-1']) { // the same key again after it was cleared
    await key.fill(` ${value} `);
    await pressed(page, saveIn(card, 'Save key'));
    await says(card, 'status', /^Saved\./);
    assert.deepEqual([sent.at(-1).INWORLD_API_KEY, await stored(), await key.inputValue(), await key.getAttribute('placeholder')], [value, MASK, '', MASK]);
    await pressed(page, saveIn(card, 'Clear key'));
    await says(card, 'status', 'Key cleared. Voice does not start without a key.');
    assert.ok(await focused(saveIn(card, 'Clear key')), 'the button lost the focus');
    assert.deepEqual([sent.at(-1).INWORLD_API_KEY, await stored(), await key.getAttribute('placeholder')], [null, undefined, '']);
  }
  await key.fill('voice-2');
  await pressed(page, saveIn(card, 'Save key'));
  await says(card, 'status', /^Saved\./);
  await page.reload();
  await card.waitFor();
  assert.deepEqual([await key.inputValue(), await key.getAttribute('placeholder')], ['', MASK]);
  // the detection of speech has its own buttons, and no answer of the api holds the key
  const answers = [];
  page.on('response', (r) => { if (r.url().endsWith('/api/v1/settings')) answers.push(r.text()); });
  await card.getByLabel('Sensitivity (%)').fill('30');
  await pressed(page, saveIn(card));
  await says(card, 'status', /^Saved\./);
  assert.equal(await stored(), MASK);
  assert.ok(answers.length, 'no answer was read');
  assert.doesNotMatch((await Promise.all(answers)).join() + await page.content(), /voice-2/);
});

for (const width of [1280, 390]) {
  await scenario('the detection of speech is saved, refused outside its limits and reset without the key', width, async ({ stack, open }) => {
    const page = await open('/settings#models');
    const card = cardNamed(page, 'Voice'), save = saveIn(card), reset = saveIn(card, 'Reset');
    const [sensitivity, silence] = ['Sensitivity (%)', 'Silence that ends a question (ms)'].map((l) => card.getByLabel(l, { exact: true }));
    const interrupt = card.getByRole('checkbox', { name: 'Speech can interrupt an answer', exact: true });
    const shows = async (...wanted) => { await ticked(interrupt, wanted.pop()); assert.deepEqual([await sensitivity.inputValue(), await silence.inputValue()], wanted); };
    const DONE = 'Saved. Voice uses this from the next answer, or after a new start of voice.';
    const sent = patchesOf(page), last = () => { const { baseRevision, ...patch } = sent.at(-1); return patch; };
    const stored = async () => { const { INWORLD_API_KEY: key, voiceSensitivity, voiceSilenceMs, voiceInterrupt } = (await stack.stored()).settings; return [key, voiceSensitivity, voiceSilenceMs, voiceInterrupt]; };
    await card.waitFor();
    await shows('25', '192', true);
    for (const hint of ['Lower ignores more noise and echo. Higher also hears a quiet voice.', 'Longer lets you pause within a question. The answer then starts later.',
      'When this is off, the copilot does not hear you while it thinks and speaks. Stop ends an answer.']) await card.getByText(hint, { exact: true }).waitFor();
    await sensitivity.focus();
    await page.keyboard.press('ArrowUp');
    await shows('30', '192', true);
    await sensitivity.fill('40');
    await silence.fill('480');
    await pressed(page, interrupt);
    await pressed(page, save);
    await says(card, 'status', DONE);
    assert.ok(await focused(save), 'the button lost the focus');
    assert.deepEqual(last(), { voiceSensitivity: 40, voiceSilenceMs: 480, voiceInterrupt: false });
    assert.deepEqual(await stored(), [MASK, 40, 480, false]);
    await page.reload();
    await card.waitFor();
    await shows('40', '480', false);

    const refused = async (field, value, text) => {
      const before = await field.inputValue();
      await field.fill(value);
      await pressed(page, save);
      await says(card, 'alert', `Not saved. ${text}. Correct the value, then save again.`);
      assert.equal(await field.inputValue(), value, 'the refusal dropped the typed value');
      assert.deepEqual(await stored(), [MASK, 40, 480, false]);
      await field.fill(before);
    };
    for (const value of ['9', '91', '25.5', '']) await refused(sensitivity, value, 'Sensitivity (%): must be an integer from 10 to 90');
    for (const value of ['95', '2881', '']) await refused(silence, value, 'Silence that ends a question (ms): must be an integer from 96 to 2880');

    await silence.fill('960'); // a typed value goes away with the reset
    await pressed(page, reset);
    await says(card, 'status', DONE);
    assert.deepEqual(last(), { voiceSensitivity: null, voiceSilenceMs: null, voiceInterrupt: null });
    assert.deepEqual(await stored(), [MASK, undefined, undefined, undefined]);
    await shows('25', '192', true);
    await page.reload();
    await card.waitFor();
    await shows('25', '192', true);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');
  }, { ...GO_SETTINGS, INWORLD_API_KEY: 'voice-1' });
}

for (const width of [1440, 390]) {
  await scenario('the address opens the notifications card, and Pushover without keys can only be switched off', width, async ({ stack, open, context }) => {
    // the rows of the instrument list arrive late
    const late = Promise.withResolvers();
    await context.route('**/api/v1/desk', async (route) => { await late.promise; await route.fallback(); });
    const page = await open('/settings#notifications');
    const alerts = cardNamed(page, 'Alerts and notifications');
    await alerts.waitFor();
    const inView = async (at, address) => {
      const [top, bottom, nav, height] = await at.getByRole('heading', { name: 'Alerts and notifications', exact: true }).evaluate((el) => {
        const box = el.getBoundingClientRect();
        return [box.top, box.bottom, document.querySelector('.nav').getBoundingClientRect().bottom, innerHeight];
      });
      assert.ok(top >= nav && bottom <= height, `${address}: the title is at ${top} to ${bottom}, with the menu end at ${nav} and the window end at ${height}`);
    };
    await inView(page, '#notifications');

    // the old address opens the same tab and card, and one tap from the card opens the table, also after the late rows
    const old = await open('/settings#alerts');
    const oldCard = cardNamed(old, 'Alerts and notifications');
    await oldCard.waitFor();
    await inView(old, '#alerts');
    await old.getByRole('link', { name: 'Signal alerts per instrument', exact: true }).click();
    await old.waitForURL(`${BASE}/alerts#signal-alerts`);
    const moved = old.getByRole('group', { name: 'Signal alerts per instrument', exact: true });
    await moved.waitFor();
    late.resolve();
    await old.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true }).waitFor();
    const shownTitle = await moved.getByRole('heading', { name: /^Signal alerts per instrument/ }).evaluate((el) => {
      const box = el.getBoundingClientRect(), menu = document.querySelector('.nav').getBoundingClientRect().bottom;
      return [box.top, box.bottom, menu, innerHeight];
    });
    assert.ok(shownTitle[0] >= Math.max(0, shownTitle[2]) && shownTitle[1] <= shownTitle[3], `the table title is at ${JSON.stringify(shownTitle)}, want between the menu and the window end`);
    await old.close();

    const sent = patchesOf(page);
    const pushover = alerts.getByRole('checkbox', { name: /^Pushover/ });
    await ticked(pushover, true);
    await alerts.getByText('No phone message is sent, because a key is missing. Save both keys below.', { exact: true }).waitFor();
    await pressed(page, pushover);
    await says(alerts, 'status', 'Saved.');
    await ticked(pushover, false);
    assert.ok(await focused(pushover), 'the box loses the focus when it is switched off');
    assert.equal((await stack.stored()).settings.PUSHOVER_ENABLED, '0');
    await pressed(page, pushover);
    await alerts.getByText('Save both keys below first. Then you can switch this on.', { exact: true }).waitFor();
    await ticked(pushover, false);
    assert.equal(sent.length, 1, 'Pushover was switched on without keys');
  }, { ...GO_SETTINGS, PUSHOVER_ENABLED: '1' }, { viewport: { width, height: 501 } }); // so low that the card can reach the top, and no landscape phone
}

await scenario('a provider change keeps the old flat model at its provider', 1280, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  const shared = llm.getByText('The chat, the paper bots, agents with the runtime llm, the strategy coach and the news use this model. The alert filter uses it too, unless it has its own.', { exact: true });
  const chatOnly = llm.getByText('Only the chat, and the alert filter without its own model, use Claude Code. The other parts need a stored API key.', { exact: true });
  await shared.waitFor();
  assert.equal(await chatOnly.count(), 0);
  await llm.getByLabel('Provider').selectOption('claude-code');
  await chatOnly.waitFor();
  assert.equal(await shared.count(), 0);
  assert.equal(await llm.getByLabel('Model').inputValue(), '');
  await saveIn(llm).click();
  await says(llm, 'status', 'Saved.');
  const { settings } = await stack.stored();
  assert.deepEqual([settings.provider, settings.model, settings.models], ['claude-code', undefined, { 'openai-compatible': 'old-model' }]);
}, GO_SETTINGS);

await scenario('a provider that Go cannot run is named and can be replaced', 1280, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  const provider = llm.getByLabel('Provider');
  const line = llm.getByText('This provider is not supported. Choose another one.', { exact: true });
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
  await says(llm, 'status', /^Saved\. The next calls use these settings\.$/);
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

const SHARED = 'Same as Chat and model';
for (const width of [1280, 390]) {
  await scenario('the alert filter gets its own model and gives it back', width, async ({ stack, open }) => {
    const page = await open('/settings#models');
    const own = cardNamed(page, 'Model of the alert filter');
    const [provider, model] = [own.getByLabel('Provider'), own.getByLabel('Model name')];
    const shared = own.getByText('The filter uses openai-compatible with the model old-model.', { exact: true });
    const before = (await stack.stored()).settings;
    await shared.waitFor();
    assert.equal(await provider.inputValue(), '');
    assert.deepEqual(await provider.locator('option').allInnerTexts(), [SHARED, 'Connection of Chat and model (openai-compatible)', 'claude-code']);

    const sent = patchesOf(page);
    await provider.selectOption('openai');
    for (const missing of ['', '  ']) {
      await model.fill(missing);
      await pressed(page, saveIn(own));
      assert.equal(await model.evaluate((el) => el.validity.valid), false, `the model "${missing}" is accepted`);
    }
    await model.fill(' own-model ');
    await pressed(page, saveIn(own));
    await says(own, 'status', 'Saved. The next flip uses this setting.');
    assert.ok(await focused(saveIn(own)), 'Save loses the focus');
    assert.equal(await model.inputValue(), 'own-model');
    assert.deepEqual((await stack.stored()).settings, { ...before, filterModel: { provider: 'openai', model: 'own-model' } });
    await page.reload();
    await model.waitFor();
    assert.deepEqual([await provider.inputValue(), await model.inputValue()], ['openai', 'own-model'], 'the stored choice is not shown after a reload');
    assert.equal(await cardNamed(page, 'Chat and model').getByLabel('Model').inputValue(), 'old-model');
    assert.doesNotMatch(await own.innerText(), /sk-e2e|models\.example/);
    assert.equal(await own.locator('[data-copilot]').count(), 0, 'the copilot can fill a field of the card');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');

    // the stored choice comes back with its provider, and another provider starts without a model
    await provider.selectOption('claude-code');
    assert.equal(await model.inputValue(), '');
    await own.getByText('Uses your local Claude Code login. No key is stored.', { exact: true }).waitFor();
    await provider.selectOption('openai');
    assert.equal(await model.inputValue(), 'own-model');

    await provider.selectOption(SHARED);
    await shared.waitFor();
    await saveIn(own).click();
    await says(own, 'status', 'Saved. The next flip uses this setting.');
    assert.deepEqual((await stack.stored()).settings, before);

    // a change of the model sends no limit, and a change of the limit sends no model
    const limit = own.getByLabel('Filter completion token limit');
    for (const [typed, stored] of [['600', { filterMaxCompletionTokens: 600 }], ['', {}]]) {
      await limit.fill(typed);
      const answered = page.waitForResponse((r) => r.request().method() === 'PATCH');
      await pressed(page, saveIn(own));
      await answered;
      await says(own, 'status', 'Saved. The next flip uses this setting.');
      assert.deepEqual((await stack.stored()).settings, { ...before, ...stored });
      await page.reload();
      assert.equal(await limit.inputValue(), typed, 'the stored limit is not shown after a reload');
    }
    assert.deepEqual(sent.map(({ baseRevision, ...patch }) => patch), [{ filterModel: { provider: 'openai', model: 'own-model' } }, { filterModel: null }, { filterMaxCompletionTokens: 600 }, { filterMaxCompletionTokens: null }]);
  }, GO_SETTINGS);
}

for (const [tab, name, button, typed, patch] of [
  ['models', 'Model of the alert filter', 'Save', { 'Filter completion token limit': '600' }, { filterMaxCompletionTokens: 600 }],
  ['notifications', 'Alerts and notifications', 'Save Pushover keys', { 'Pushover user key': 'user-1', 'Pushover app token': 'token-1' }, { PUSHOVER_USER: 'user-1', PUSHOVER_TOKEN: 'token-1' }],
]) {
  await scenario(`text entered when "${name}" appears stays, and Save sends it`, 1280, async ({ open, context }) => {
    // the observer runs in the browser step that adds the fields, before the first effects of the card
    await context.addInitScript((texts) => new MutationObserver((_, observer) => {
      const labels = [...document.querySelectorAll('label')];
      const fields = Object.keys(texts).map((text) => labels.find((el) => el.textContent.startsWith(text))?.querySelector('input'));
      if (!fields.every(Boolean)) return;
      observer.disconnect();
      const { set } = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value'); // React ignores an event after its own setter
      fields.forEach((el, i) => { set.call(el, Object.values(texts)[i]); el.dispatchEvent(new Event('input', { bubbles: true })); });
    }).observe(document, { childList: true, subtree: true }), typed);
    const page = await open(`/settings#${tab}`);
    const card = cardNamed(page, name);
    const sent = patchesOf(page);
    await card.waitFor();
    for (const [label, text] of Object.entries(typed)) assert.equal(await card.getByLabel(label).inputValue(), text, `the text in "${label}" is lost`);
    await pressed(page, saveIn(card, button));
    await says(card, 'status', 'Saved.');
    assert.deepEqual(sent.map(({ baseRevision, ...rest }) => rest), [patch]);
  }, GO_SETTINGS);
}

await scenario('the alert filter offers the connection only with a stored key', 1280, async ({ open }) => {
  const page = await open('/settings#models');
  const [own, llm] = [cardNamed(page, 'Model of the alert filter'), cardNamed(page, 'Chat and model')];
  const provider = own.getByLabel('Provider');
  const line = own.getByText('No API key is stored. To use the connection, select openai or openai-compatible under Chat and model and save its key.', { exact: true });
  await own.getByText('The filter is off, and alerts go out unfiltered.', { exact: true }).waitFor();
  await line.waitFor();
  assert.deepEqual(await provider.locator('option').allInnerTexts(), [SHARED, 'claude-code']);

  // a refusal of the api keeps the draft; the answer is prepared, because the test host can have the program
  const refusal = 'The platform found no usable Claude Code program at its start.';
  await page.route('**/api/v1/settings', (route) => (route.request().method() === 'PATCH'
    ? route.fulfill({ status: 409, json: { error: refusal, code: 'filter_model_unusable' } }) : route.fallback()), { times: 1 });
  await provider.selectOption('claude-code');
  await own.getByLabel('Model name').fill('sonnet');
  await saveIn(own).click();
  await says(own, 'alert', `Not saved. ${refusal}`);
  assert.deepEqual([await provider.inputValue(), await own.getByLabel('Model name').inputValue()], ['claude-code', 'sonnet']);

  await llm.getByLabel('Provider').selectOption('openai');
  await llm.getByLabel('API key').fill('sk-marked');
  await saveIn(llm).click();
  await says(llm, 'status', 'Saved. The next calls use these settings.');
  assert.equal(await line.count(), 0);
  assert.deepEqual(await provider.locator('option').allInnerTexts(), [SHARED, 'Connection of Chat and model (openai)', 'claude-code']);
  await provider.selectOption(SHARED);
  await own.getByText('The filter uses openai with the model gpt-5.4-mini.', { exact: true }).waitFor();
  assert.doesNotMatch(await own.innerText(), /sk-marked/);
}, { provider: 'none' });

const priceIn = (card) => card.getByText(/ per million tokens \(|^The price could not be read\.$/);
const saysPrice = (card, text) => card.getByText(text, { exact: true }).waitFor();
// longer than the delay of the line, so a late line is found
const noPrice = async (card) => { await delay(600); assert.equal(await priceIn(card).count(), 0, 'the card shows a price'); };
const LISTED = '0.30 USD input, 1.2345 USD output per million tokens (LiteLLM, highest of its providers)';
const ASSUMED = '1.00 USD input, 4.50 USD output per million tokens (assumed, because no price is known for this name)';
// Fixed answers for some names, because the list changes each day. The api answers the others.
const answerPrices = async (page, answers) => {
  const asked = [];
  const nameOf = (request) => new URL(request.url()).searchParams.get('model');
  page.on('request', (r) => { if (r.url().includes('/api/v1/model-price?')) asked.push({ name: nameOf(r), at: Date.now() }); });
  await page.route('**/api/v1/model-price?*', async (route) => {
    const answer = await answers[nameOf(route.request())];
    return answer ? route.fulfill(answer) : route.fallback();
  });
  return asked;
};
const listed = { json: { inputPerMTok: 0.3, outputPerMTok: 1.2345, source: 'litellm' } };

for (const width of [1280, 390]) {
  await scenario('both model cards show the price of the name and its source', width, async ({ open }) => {
    const page = await open('/settings#models');
    const [llm, own] = [cardNamed(page, 'Chat and model'), cardNamed(page, 'Model of the alert filter')];
    await saysPrice(llm, ASSUMED); // the stored old-model
    await noPrice(own);
    const asked = await answerPrices(page, { 'listed-model': listed, 'gpt-5.4-mini': listed });
    await own.getByLabel('Provider').selectOption('openai');
    await noPrice(own);
    for (const [card, field] of [[llm, 'Model'], [own, 'Model name']]) {
      for (const [name, line] of [['listed-model', LISTED], [' own/Model+1 &x ', '0.25 USD input, 0.00 USD output per million tokens (your own price)'], ['unknown-model', ASSUMED]]) {
        await card.getByLabel(field).fill(name);
        await saysPrice(card, line);
        assert.equal(await priceIn(card).count(), 1);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'the page scrolls sideways');
      }
    }

    await own.getByLabel('Provider').selectOption('claude-code');
    await own.getByLabel('Model name').fill('listed-model');
    await noPrice(own);
    await own.getByLabel('Provider').selectOption(SHARED);
    await noPrice(own);

    const [provider, model] = [llm.getByLabel('Provider'), llm.getByLabel('Model')];
    await model.fill('');
    await noPrice(llm);
    await provider.selectOption('claude-code');
    await model.fill('listed-model');
    await noPrice(llm);
    await provider.selectOption('none');
    await noPrice(llm);
    const before = asked.length;
    await provider.selectOption('openai');
    assert.equal(await model.inputValue(), '');
    await saysPrice(llm, LISTED);
    assert.deepEqual(asked.slice(before).map((a) => a.name), ['gpt-5.4-mini']);
  }, { ...GO_SETTINGS, llmModelPrices: { 'own/Model+1 &x': { inputPerMTok: 0.25, outputPerMTok: 0 } } });
}

await scenario('an unsupported provider shows no price', 1280, async ({ open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  assert.equal(await llm.getByLabel('Provider').inputValue(), 'anthropic');
  await llm.getByLabel('Model').fill('listed-model');
  await noPrice(llm);
}, { ANTHROPIC_API_KEY: 'sk-a' });

await scenario('the price follows the name, and an older answer never replaces a newer one', 1280, async ({ open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  const model = llm.getByLabel('Model');
  await saysPrice(llm, ASSUMED);
  let release;
  const held = new Promise((done) => { release = () => done({ json: { inputPerMTok: 9, outputPerMTok: 9, source: 'own' } }); });
  const asked = await answerPrices(page, { first: held, second: listed });
  const start = Date.now();
  const older = page.waitForRequest((r) => r.url().endsWith('model=first'));
  await model.fill('first');
  await older;
  assert.ok(asked[0].at - start >= 290, `the price was read ${asked[0].at - start} ms after the change`);
  assert.equal(await priceIn(llm).isVisible(), false, 'the price of the old name stands beside the new one');
  await model.fill('second');
  await saysPrice(llm, LISTED);
  const answered = page.waitForResponse((r) => r.url().endsWith('model=first'));
  release();
  await (await answered).finished();
  await delay(200);
  assert.equal(await priceIn(llm).innerText(), LISTED);
  assert.deepEqual(asked.map((a) => a.name), ['first', 'second']);
}, GO_SETTINGS);

await scenario('a failed read of the price shows its text, and both cards can be saved', 1280, async ({ stack, open, context }) => {
  await context.route('**/api/v1/model-price?*', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  const page = await open('/settings#models');
  const [llm, own] = [cardNamed(page, 'Chat and model'), cardNamed(page, 'Model of the alert filter')];
  await saysPrice(llm, 'The price could not be read.');
  await llm.getByLabel('Model').fill('new-model');
  await saveIn(llm).click();
  await says(llm, 'status', 'Saved. The next calls use these settings.');
  await saysPrice(llm, 'The price could not be read.');
  await own.getByLabel('Provider').selectOption('openai');
  await own.getByLabel('Model name').fill('own-model');
  await saysPrice(own, 'The price could not be read.');
  await saveIn(own).click();
  await says(own, 'status', 'Saved. The next flip uses this setting.');
  const { settings } = await stack.stored();
  assert.deepEqual([settings.models, settings.filterModel], [{ 'openai-compatible': 'new-model' }, { provider: 'openai', model: 'own-model' }]);
}, GO_SETTINGS);

await scenario('a failed first read offers Reload and shows no card', 1280, async ({ open, context }) => {
  let answer = { status: 500, json: { error: 'store down' } };
  await context.route('**/api/v1/settings', (route) => (answer ? route.fulfill(answer) : route.fallback()));
  const page = await open('/settings#models');
  const again = page.getByRole('button', { name: 'Reload', exact: true });
  const fails = async (reason) => {
    await says(page, 'alert', `The settings could not be read: ${reason}`);
    await again.waitFor();
    assert.equal(await page.locator('main section.card, main input, main select').count(), 0, 'the page shows a settings card without stored values');
  };
  await fails('store down');
  // an answer that is not JSON holds no settings either
  answer = { status: 200, body: 'not JSON' };
  await pressed(page, again);
  await fails('the answer holds no settings');
  assert.ok(await focused(again), 'the button loses the focus after a failed Reload');
  answer = null;
  await pressed(page, again);
  assert.equal(await cardNamed(page, 'Chat and model').getByLabel('Model').inputValue(), 'old-model');
  assert.equal(await page.getByRole('alert').filter({ hasText: 'could not be read' }).count(), 0);
  await page.waitForFunction(() => document.activeElement?.matches('main h1'));
  assert.equal(await page.evaluate(() => scrollY), 0, 'Reload moved the page');
}, GO_SETTINGS);

await scenario('a save with an answer that is not JSON is not confirmed and offers Reload', 1280, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  // presses the switch of the gate, waits for its note and goes back to the card of the model
  const pressGate = async (role, note) => {
    await tabNamed(page, 'Notifications').click();
    await pressed(page, gateOf(page).getByRole('checkbox'));
    await says(gateOf(page), role, note);
    await tabNamed(page, 'Models').click();
  };
  const gateAlert = async () => {
    await tabNamed(page, 'Notifications').click();
    const shown = await gateOf(page).getByRole('alert').innerText();
    await tabNamed(page, 'Models').click();
    return shown;
  };
  const tokens = llm.getByLabel('Max completion tokens');
  await llm.waitFor();
  const sent = patchesOf(page);
  // the api stores the change, and a proxy replaces its answer
  let lost = false;
  await page.route('**/api/v1/settings', async (route) => {
    if (lost || route.request().method() !== 'PATCH') return route.fallback();
    lost = true;
    await stack.call('PATCH', '/settings', route.request().postDataJSON());
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<html><body>Bad gateway</body></html>' });
  });
  await tokens.fill('9');
  await pressed(page, saveIn(llm));
  const text = 'The save was not confirmed. Reload to see the stored settings. If your change is missing, repeat it.';
  await says(llm, 'alert', text);
  assert.equal(await llm.getByRole('alert').innerText(), text);
  const again = saveIn(llm, 'Reload');
  await page.waitForFunction(() => document.activeElement?.textContent === 'Reload');
  assert.ok(await focused(again), 'the note moves the focus to Reload, as after a conflict');
  assert.equal(await tokens.inputValue(), '9', 'the unconfirmed save changed the draft');
  assert.equal(await llm.getByLabel('Model').inputValue(), 'old-model', 'the unconfirmed save changed a card');

  // the tab still holds the revision from before the save
  await pressGate('alert', 'Another tab or client changed the settings.');
  assert.equal(sent.length, 2);
  assert.equal(sent[1].baseRevision, sent[0].baseRevision, 'the unconfirmed save changed the held revision');

  await tokens.fill('4'); // a draft that Reload replaces with the stored value
  await pressed(page, again);
  await says(llm, 'status', 'Settings reloaded.');
  assert.ok(await focused(llm), 'Reload moves the focus to the card');
  assert.equal(await tokens.inputValue(), '9', 'Reload does not show the stored value');

  // the api never gets the next save of the card of the model, so its revision stays and a save of another control succeeds
  let down = true;
  let confirmed = false;
  await page.route('**/api/v1/settings', (route) => {
    if (route.request().method() === 'PATCH') return confirmed ? route.fallback() : route.fulfill({ status: 200, contentType: 'text/html', body: '<html><body>Bad gateway</body></html>' });
    return down ? route.fulfill({ status: 500, json: { error: 'down' } }) : route.fallback();
  });
  await tokens.fill('4');
  await pressed(page, saveIn(llm));
  await says(llm, 'alert', text);
  confirmed = true;
  await pressGate('status', 'Saved.');
  assert.equal(await llm.getByRole('alert').innerText(), text, 'a save of another control ended the note');
  assert.equal(await again.count(), 1, 'a save of another control removed Reload');
  assert.equal(await tokens.inputValue(), '4', 'a save of another control changed the draft');

  // the api does not get this save either, and one Reload must end both notes
  confirmed = false;
  const before = await stack.stored();
  await pressGate('alert', text);
  await pressed(page, again);
  await says(llm, 'alert', 'The settings could not be read again.');
  assert.equal(await gateAlert(), text, 'a failed Reload changed the note of the other card');
  down = false;
  await pressed(page, again);
  await says(llm, 'status', 'Settings reloaded.');
  assert.equal(await gateAlert(), '', 'the note of the other card stays after Reload');
  assert.equal(await tokens.inputValue(), '9', 'Reload does not show the stored value');
  assert.deepEqual(await stack.stored(), before, 'an unconfirmed save stored something');
}, GO_SETTINGS);

for (const width of [1280, 390]) {
  await scenario('a stale save of each card conflicts', width, async ({ stack, open }) => {
    const [winner, loser] = [await open('/settings#models'), await open('/settings#models')];
    const OWN = 'Model of the alert filter', LIMIT = 'Filter completion token limit';
    const [llm, alerts, own, prediction] = ['Chat and model', 'Alerts and notifications', OWN, 'Prediction model'].map((n) => cardNamed(loser, n));
    await own.waitFor();
    await cardNamed(winner, OWN).getByLabel(LIMIT).fill('5');
    await saveIn(cardNamed(winner, OWN)).click();
    await says(cardNamed(winner, OWN), 'status', 'Saved.');
    const before = await stack.stored();

    const sent = patchesOf(loser);
    // the last card is the first one of its tab, so the messages that go with Reload stand below it
    const drafted = [['Models', own, LIMIT, '9'], ['Notifications', alerts, 'Pushover user key', 'draft-user'], ['Models', prediction, 'TypeSafe API key', 'draft-key'], ['Models', llm, 'Max completion tokens', '99']];
    for (const [tab, card, field, value] of drafted) { await tabNamed(loser, tab).click(); await card.getByLabel(field).fill(value); }
    const conflict = 'Another tab or client changed the settings.';
    for (const [tab, card, button] of [['Models', own, 'Save'], ['Notifications', alerts, 'Save Pushover keys'], ['Models', prediction, 'Save key'], ['Models', llm, 'Save'], ['Models', llm, 'Save']]) {
      await tabNamed(loser, tab).click();
      await pressed(loser, saveIn(card, button));
      await says(card, 'alert', conflict);
      await loser.waitForFunction(() => document.activeElement?.textContent === 'Reload');
      assert.ok(await focused(saveIn(card, 'Reload')), 'the conflict moves the focus to Reload');
      assert.doesNotMatch(await card.innerText(), /stale_base_revision/);
    }
    assert.equal(sent.length, 5);
    assert.deepEqual(new Set(sent.map((p) => p.baseRevision)), new Set([before.revision - 1]), 'the tab took a fresh revision without a reload');
    assert.deepEqual(await stack.stored(), before, 'a stale save stored something');

    const drafts = async () => { // ends in the tab Models
      const values = [];
      for (const [tab, card, field] of drafted) { await tabNamed(loser, tab).click(); values.push(await card.getByLabel(field).inputValue()); }
      return values;
    };
    assert.deepEqual(await drafts(), ['9', 'draft-user', 'draft-key', '99'], 'a conflict changed a draft');
    let down = true;
    let release;
    const held = new Promise((done) => { release = done; });
    await loser.route('**/api/v1/settings', async (route) => {
      if (down) return route.fulfill({ status: 500, json: { error: 'down' } });
      await held;
      await route.fallback();
    });
    await pressed(loser, saveIn(llm, 'Reload'));
    await says(llm, 'alert', 'The settings could not be read again. Try Reload again.');
    assert.deepEqual(await drafts(), ['9', 'draft-user', 'draft-key', '99'], 'a failed reload changed a draft');

    down = false;
    const again = saveIn(llm, 'Reload');
    await again.focus();
    const scroll = await loser.evaluate(() => scrollY);
    const { y } = await llm.boundingBox();
    await loser.keyboard.press('Enter');
    // a Reload only reads, so no button says that a save runs
    await saveIn(llm).and(loser.locator(':disabled')).waitFor();
    assert.ok(await loser.getByText('Save Pushover keys', { exact: true }).isDisabled(), 'the hidden card can save during the Reload');
    release();
    await says(llm, 'status', 'Settings reloaded.');
    assert.ok(await focused(llm), 'Reload moves the focus to the card with the conflict');
    const [now, end] = await loser.evaluate(() => [scrollY, document.documentElement.scrollHeight - innerHeight]);
    // when the messages above the card go, the browser can move the scroll position to keep the card in place
    if (now !== Math.min(scroll, end)) assert.ok(Math.abs((await llm.boundingBox()).y - y) <= 2, `Reload moved the card from ${y} to ${(await llm.boundingBox()).y}`);
    assert.deepEqual(await drafts(), ['5', '', '', ''], 'Reload shows other values than the store');
    for (const [tab, card] of [['Models', own], ['Models', prediction], ['Notifications', alerts]]) {
      await tabNamed(loser, tab).click();
      await card.waitFor();
      assert.equal(await card.getByText(conflict).count(), 0, 'the conflict of another card stays after Reload');
    }

    await tabNamed(loser, 'Models').click();
    await own.getByLabel(LIMIT).fill('9');
    await pressed(loser, saveIn(own));
    await says(own, 'status', 'Saved.');
    assert.equal((await stack.stored()).settings.filterMaxCompletionTokens, 9);
  }, GO_SETTINGS);
}

await scenario('the saves of one tab do not conflict', 1280, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const [llm, own] = [cardNamed(page, 'Chat and model'), cardNamed(page, 'Model of the alert filter')];
  const limit = own.getByLabel('Filter completion token limit');
  await llm.getByLabel('Max completion tokens').fill('77');
  await llm.getByLabel('API key').fill('sk-first');
  let release;
  const held = new Promise((done) => { release = done; });
  await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held; await route.fallback(); });
  // all of these wait in one queue; the second save of the alert filter returns to the first value
  const [first] = await Promise.all([page.waitForRequest((r) => r.method() === 'PATCH'), saveIn(llm).click()]);
  assert.equal(first.postDataJSON().OPENAI_API_KEY, 'sk-first');
  await llm.getByLabel('API key').fill('sk-second');
  await tabNamed(page, 'Notifications').click();
  await gateOf(page).getByRole('checkbox').click();
  await tabNamed(page, 'Models').click();
  for (const value of ['64', '']) {
    await limit.fill(value);
    await saveIn(own).click();
  }
  release();
  for (const [tab, region] of [['Notifications', gateOf(page)], ['Models', own], ['Models', llm]]) {
    await tabNamed(page, tab).click();
    await says(region, 'status', 'Saved.');
  }
  assert.equal(await llm.getByLabel('API key').inputValue(), 'sk-second', 'a save cleared a key that was typed while it ran');
  assert.doesNotMatch(await textOfTabs(page), /engine|settings\.json|Another tab/i);
  await toBots(page);
  await botBox(page, 'XAU/USD H1').click();
  await botBox(page, 'BTC/USD M5').click();
  await says(cardOf(page), 'alert', /Not watched: BTC\/USD M5\. Tick "Signal alerts" in the row of each of these bots, then repeat your change\.$/);
  const { settings } = await stack.stored();
  assert.deepEqual([settings.maxCompletionTokens, settings.noTradeGateEnabled, settings.filterMaxCompletionTokens], [77, false, undefined]);
  assert.deepEqual(Object.values(settings.bot.bots).map((b) => b.enabled).sort(), [false, true, true]);

  // a later visit in the same tab: the tab still holds the settings from before the change of another client
  await page.getByRole('link', { name: 'Strategies', exact: true }).click();
  await page.waitForURL('**/strategies');
  await stack.call('PATCH', '/settings', { filterMaxCompletionTokens: 7, baseRevision: (await stack.stored()).revision });
  let answer;
  const read = new Promise((done) => { answer = done; });
  await page.route('**/api/v1/settings', async (route) => { await read; await route.fallback(); });
  await Promise.all([
    page.waitForRequest((r) => r.method() === 'GET' && r.url().endsWith('/api/v1/settings')),
    page.getByRole('link', { name: 'Settings', exact: true }).click(),
  ]);
  await page.locator('main').getByText('Loading…', { exact: true }).waitFor(); // no card starts before the new read answers
  answer();
  assert.equal(await limit.inputValue(), '7', 'the card starts with the settings of the earlier visit');

  // a visit whose read fails keeps the held values and shows the error in the card
  await page.getByRole('link', { name: 'Runs', exact: true }).click();
  await page.waitForURL('**/runs');
  await page.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  await page.getByRole('link', { name: 'Settings', exact: true }).click();
  await says(own, 'alert', 'The settings could not be read: store down');
  await saveIn(own, 'Reload').waitFor();
  assert.equal(await limit.inputValue(), '7', 'a failed read changed the held value');
}, GO_SETTINGS);

for (const width of [1280, 390]) {
  await scenario('both watcher toggles save in Go', width, async ({ stack, open }) => {
    const before = (await stack.stored()).settings;
    const page = await open('/alerts');
    const sent = patchesOf(page);
    const card = watchersOf(page);
    // one toggle by keyboard: the note beside the box, the focus and the stored values. No refusal may appear on the way.
    const saves = async (region, box, on, watchers, mutedPairs, pair = 'SMOKE/TEST M5') => {
      await ready(box);
      assert.equal(await region.getByRole('status').count() + await region.getByRole('alert').count(), 2, 'a region is not mounted before the save');
      await region.getByRole('alert').evaluate((el) => {
        window.refusals = [];
        window.watcher?.disconnect();
        window.watcher = new MutationObserver(() => window.refusals.push(el.textContent));
        window.watcher.observe(el, { childList: true, subtree: true, characterData: true });
      });
      await pressed(box.page(), box);
      await says(region, 'status', `Saved. Signal alerts for ${pair} are ${on ? 'on' : 'off'}.`);
      await ticked(box, on);
      assert.deepEqual(await box.page().evaluate(() => window.refusals.filter(Boolean)), [], 'a refusal appeared before the save');
      assert.ok(await focused(box), 'the box keeps the focus after a save');
      const want = { ...before, watchers, ...(mutedPairs && { mutedPairs }) };
      assert.deepEqual((await stack.stored()).settings, want, 'the toggle changed another field or bot');
      await fits(box.page());
    };
    const all = 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5';

    await saves(card, pairBox(page, 'SMOKE/TEST M5'), true, all);
    assert.deepEqual(Object.keys(sent[0]).sort(), ['baseRevision', 'watchers']);
    await card.getByText('Signal alerts per instrument (3 watched)', { exact: true }).waitFor();
    assert.match(await card.innerText(), /checked for flips/);
    assert.doesNotMatch(await page.locator('main').innerText(), /engine|settings\.json/i);
    await page.reload();
    await ticked(pairBox(page, 'SMOKE/TEST M5'), true);

    // the api keeps the pair of a bot that is on and of an open position, so the box mutes it
    const [wti, gold] = [pairBox(page, 'WTICO/USD M5'), pairBox(page, 'XAU/USD H1')];
    await saves(card, wti, false, all, 'WTICO/USD|M5', 'WTICO/USD M5');
    stack.holdPosition('XAU/USD', 'H1');
    await saves(card, gold, false, all, 'WTICO/USD|M5, XAU/USD|H1', 'XAU/USD H1');
    await page.reload();
    await ready(wti);
    await ticked(wti, false);
    await ticked(gold, false);
    await toBots(page);
    await ticked(botBox(page, 'WTICO/USD M5'), true);
    await page.getByRole('link', { name: 'Alerts', exact: true }).click();
    await card.getByText('Signal alerts per instrument (3 watched)', { exact: true }).waitFor();
    await page.screenshot({ path: join(OUT, `settings-watchers-${width}.png`), fullPage: true });
    await saves(card, wti, true, all, 'XAU/USD|H1', 'WTICO/USD M5');
    await saves(card, gold, true, all, undefined, 'XAU/USD H1');

    const chart = await open('/instruments/smoke-test');
    const [region, box] = [alertsOf(chart), alertsBox(chart)];
    const dot = chart.getByRole('button', { name: /^M5/ }).getByLabel('alerts on', { exact: true });
    await ticked(box, true);
    assert.doesNotMatch(await region.locator('label').getAttribute('title'), /stays on/);
    await saves(region, box, false, before.watchers);
    await saves(region, box, true, all);
    await chart.reload();
    await ticked(box, true);
    await dot.waitFor();
    stack.holdPosition('SMOKE/TEST', 'M5');
    await saves(region, box, false, all, 'SMOKE/TEST|M5');
    await chart.reload();
    await ready(box);
    await ticked(box, false);
    assert.equal(await dot.count(), 0, 'the timeframe button shows alerts for a muted pair');
    await chart.screenshot({ path: join(OUT, `instrument-watcher-${width}.png`) });
    await saves(region, box, true, all);
    await dot.waitFor();
  }, GO_SETTINGS);

  await scenario('a tap anywhere in an alert cell changes the box', width, async ({ open }) => {
    const page = await open('/alerts');
    const chart = await open('/instruments/smoke-test');
    for (const [box, area] of [
      [pairBox(page, 'BTC/USD M15'), pairBox(page, 'BTC/USD M15').locator('xpath=ancestor::td')],
      [alertsBox(chart), alertsBox(chart).locator('..')],
    ]) {
      await box.page().bringToFront();
      await box.page().reload(); // the save on the other page raised the revision
      await ready(box);
      await area.scrollIntoViewIfNeeded();
      const { width: w, height: h } = await area.boundingBox();
      assert.ok(w >= 40 && h >= 40, `the tap area is ${w} x ${h} px`);
      let on = await box.isChecked();
      // 2 px inside each corner, because the cell has a border line of 1 px and the chip has a rounded corner of 7 px
      const inset = await area.evaluate((el) => (el.tagName === 'TD' ? 2 : 14));
      for (const [x, y] of [[inset, 2], [w - inset, 2], [inset, h - 3], [w - inset, h - 3], [w / 2, h / 2]]) {
        await area.click({ position: { x, y } });
        await ticked(box, on = !on);
      }
    }
  }, GO_SETTINGS);
}

await scenario('a failed settings read shows no watched count and keeps the boxes off', 390, async ({ open, context }) => {
  await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  const page = await open('/alerts#signal-alerts');
  const card = watchersOf(page);
  await says(card, 'alert', 'The settings could not be read: store down');
  const title = card.getByRole('heading', { name: 'Signal alerts per instrument', exact: true });
  await title.waitFor();
  assert.equal(await title.textContent(), 'Signal alerts per instrument', 'the card claims a watched count before the settings arrive');
  assert.doesNotMatch(await title.textContent(), /watched/);
  const first = card.getByRole('checkbox').first();
  await first.waitFor();
  assert.equal(await first.isDisabled(), true, 'a box is enabled without the settings');
}, GO_SETTINGS);

await scenario('a refusal that names only other pairs is shown and mutes nothing', 1280, async ({ stack, open }) => {
  stack.enableBot('BTC/USD|M5');
  const page = await open('/alerts');
  const chart = await open('/instruments/smoke-test');
  const before = await stack.stored();
  const bot = 'Not saved. Each bot that is on needs its watched pair. Not watched: BTC/USD M5. First switch each of these bots off, then repeat your change.';
  const refuses = async (region, box, text, was) => {
    await ready(box);
    const sent = patchesOf(box.page());
    await pressed(box.page(), box);
    await says(region, 'alert', text);
    assert.equal(await region.getByRole('alert').innerText(), text);
    assert.doesNotMatch(await region.innerText(), /PATCH|balance reset|_needs_pair|USD\|/);
    assert.ok(await focused(box), 'the box keeps the focus after a refusal');
    await ticked(box, was);
    assert.equal(sent.length, 1, 'a refusal for another pair sent a second save');
    assert.deepEqual(await stack.stored(), before);
    box.page().removeAllListeners('request');
  };
  await refuses(watchersOf(page), pairBox(page, 'XAU/USD H1'), bot, true);
  await refuses(alertsOf(chart), alertsBox(chart), bot, false);
  // the api names only removed pairs of a position, so a list without this pair needs a made answer
  await page.route('**/api/v1/settings', (route) => (route.request().method() === 'PATCH'
    ? route.fulfill({ status: 409, json: { error: 'x', code: 'position_needs_pair', pairs: ['WTICO/USD|M5'] } }) : route.fallback()));
  await refuses(watchersOf(page), pairBox(page, 'XAU/USD H1'),
    'Not saved. The paper bot holds an open position on WTICO/USD M5. Its stop and target are checked only while the pair is watched. Keep the pair ticked until the position closes, then repeat your change.', true);
}, GO_SETTINGS);

await scenario('a stale revision mutes nothing', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
  const box = pairBox(page, 'WTICO/USD M5');
  const change = async (freshBars) => stack.call('PATCH', '/settings', { freshBars, baseRevision: (await stack.stored()).revision });
  const conflicts = async () => {
    await box.click();
    await says(watchersOf(page), 'alert', 'Another tab or client changed the settings.');
    await ticked(box, true);
    const { settings } = await stack.stored();
    assert.deepEqual([settings.mutedPairs, settings.watchers], [undefined, GO_SETTINGS.watchers]);
    await saveIn(watchersOf(page), 'Reload').click();
    await says(watchersOf(page), 'status', 'Settings reloaded.');
  };
  await ready(box);
  await change(2);
  await conflicts();
  // another client saves between the refusal and the mute
  let patches = 0;
  await page.route('**/api/v1/settings', async (route) => {
    if (route.request().method() === 'PATCH' && ++patches === 2) await change(3);
    await route.fallback();
  });
  await conflicts();
  assert.equal(patches, 2);
}, GO_SETTINGS);

await scenario('a failed mute shows its error and mutes nothing', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
  const box = pairBox(page, 'WTICO/USD M5');
  await ready(box);
  const before = await stack.stored();
  let patches = 0;
  await page.route('**/api/v1/settings', (route) => (route.request().method() === 'PATCH' && ++patches === 2
    ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  await pressed(page, box);
  await says(watchersOf(page), 'alert', 'Not saved. store down');
  await ticked(box, true);
  assert.ok(await focused(box), 'the box keeps the focus after a failed mute');
  await delay(300); // a third request never comes, so only time can show that
  assert.equal(patches, 2);
  assert.deepEqual(await stack.stored(), before);
}, GO_SETTINGS);

await scenario('a stored mute list that is no string mutes nothing and can be replaced', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
  const { revision, settings } = await stack.stored();
  await page.route('**/api/v1/settings', (route) => (route.request().method() === 'GET'
    ? route.fulfill({ json: { revision, settings: { ...settings, mutedPairs: 5 } } }) : route.fallback()));
  await page.reload();
  const box = pairBox(page, 'WTICO/USD M5');
  await ready(box);
  await ticked(box, true);
  await box.click();
  await says(watchersOf(page), 'status', 'Signal alerts for WTICO/USD M5 are off.');
  await ticked(box, false);
  assert.equal((await stack.stored()).settings.mutedPairs, 'WTICO/USD|M5');
}, GO_SETTINGS);

await scenario('the bot switch saves and a needed pair is muted', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
  await ready(pairBox(page, 'SMOKE/TEST M5')); // not watched, so no late row of the list moves the table under a click
  await pairBox(page, 'WTICO/USD M5').click();
  await says(watchersOf(page), 'status', 'Signal alerts for WTICO/USD M5 are off.');
  stack.holdPosition('XAU/USD', 'H1');
  await pairBox(page, 'XAU/USD H1').click();
  await says(watchersOf(page), 'status', 'Signal alerts for XAU/USD H1 are off.');
  assert.equal((await stack.stored()).settings.mutedPairs, 'WTICO/USD|M5, XAU/USD|H1');
  await toBots(page);
  await cardOf(page).getByText('1 of 3 on', { exact: true }).waitFor();
  const desk = await open('/');
  await badge(desk, 'WTI oil').waitFor();
  await botBox(page, 'WTICO/USD M5').click();
  await says(cardOf(page), 'status', 'The WTICO/USD M5 paper bot is off.');
  assert.equal((await stack.stored()).settings.bot.bots['WTICO/USD|M5'].enabled, false);
}, GO_SETTINGS);

await scenario('the pair of a flat bot is muted, and a pair that nothing needs is unwatched with its mute', 1280, async ({ stack, open }) => {
  // the first settings remove the default pair, and an enabled flat bot would refuse that
  await stack.call('PATCH', '/settings', { bot: { enabled: true }, baseRevision: (await stack.stored()).revision });
  const page = await open('/alerts');
  await ready(pairBox(page, 'SMOKE/TEST M5')); // as above
  await pairBox(page, 'WTICO/USD M5').click();
  await says(watchersOf(page), 'status', 'Signal alerts for WTICO/USD M5 are off.');
  const lists = async () => { const { settings } = await stack.stored(); return [settings.watchers, settings.mutedPairs]; };
  assert.deepEqual(await lists(), [GO_SETTINGS.watchers, 'WTICO/USD|M5']);

  // the second click waits behind the first, so it still unticks a pair that is muted by then, and the bot is off
  await stack.call('PATCH', '/settings', { bot: { enabled: false }, mutedPairs: 'BTC/USD|H1', baseRevision: (await stack.stored()).revision });
  await page.reload();
  const gold = pairBox(page, 'XAU/USD H1');
  await ready(pairBox(page, 'SMOKE/TEST M5'));
  let release;
  const held = new Promise((done) => { release = done; });
  let patches = 0;
  await page.route('**/api/v1/settings', async (route) => {
    if (route.request().method() !== 'PATCH' || ++patches > 1) return route.fallback();
    await held;
    return route.fulfill({ status: 409, json: { error: 'x', code: 'position_needs_pair', pairs: ['XAU/USD|H1'] } }); // the position closes now
  });
  await gold.click();
  await gold.click();
  release();
  await says(watchersOf(page), 'status', 'Signal alerts for XAU/USD H1 are off.');
  // the page looks the same after the second save, so only the stored lists show the third
  for (let i = 0; String(await lists()) !== 'WTICO/USD|M5,BTC/USD|H1' && i < 50; i++) await delay(100);
  await ticked(gold, false);
  assert.deepEqual([patches, ...await lists()], [3, 'WTICO/USD|M5', 'BTC/USD|H1']);
}, GO_SETTINGS);

await scenario('two pairs and the bot of the first are saved in turn', 1280, async ({ stack, open }) => {
  const page = await open('/alerts');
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
  await toBots(page);
  release();
  await bot.click();
  await says(cardOf(page), 'status', 'The SMOKE/TEST M5 paper bot is on.');
  await page.getByRole('link', { name: 'Alerts', exact: true }).click();
  await ticked(pairBox(page, 'BTC/USD H1'), true);
  assert.equal((await stack.stored()).settings.watchers, 'WTICO/USD|M5, XAU/USD|H1, SMOKE/TEST|M5, BTC/USD|H1');

  // a row without another watched pair stays, so its box keeps the focus
  await pressed(page, pairBox(page, 'BTC/USD H1'));
  await says(watchersOf(page), 'status', 'Signal alerts for BTC/USD H1 are off.');
  assert.ok(await focused(pairBox(page, 'BTC/USD H1')));
}, GO_SETTINGS);

for (const width of [1280, 390]) {
  await scenario('a stale toggle conflicts', width, async ({ stack, open, context }) => {
    // the alert notifier polls the settings on every page while notifications are allowed
    await context.addInitScript(() => { window.Notification = class { static permission = 'granted'; }; });
    const loser = await context.newPage();
    await loser.clock.install();
    for (const [path, region, box, other] of [
      ['/alerts', watchersOf(loser), pairBox(loser, 'SMOKE/TEST M5'), 'BTC/USD M15'],
      ['/instruments/smoke-test', alertsOf(loser), alertsBox(loser), 'BTC/USD H1'],
    ]) {
      await loser.goto(BASE + path);
      await ready(box);
      const was = await box.isChecked();
      const winner = await open('/alerts');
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
      if (path === '/alerts') await ticked(pairBox(loser, other), true);
      await pressed(loser, box);
      await says(region, 'status', `Signal alerts for SMOKE/TEST M5 are ${was ? 'off' : 'on'}.`);
      const list = (await stack.stored()).settings.watchers.split(', ');
      assert.equal(list.includes('SMOKE/TEST|M5'), !was);
      assert.ok(list.includes(other.replace(' ', '|')), 'the new toggle dropped the pair of the other tab');
      loser.removeAllListeners('request');
    }
  }, GO_SETTINGS);
}

await scenario('the alert feed and the prediction panel read Go', 1280, async ({ stack, open, context }) => {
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

await scenario('the feed shows the signals of a muted pair as not sent and raises no browser notification', 1280, async ({ open, context }) => {
  await context.addInitScript(() => {
    localStorage['ms.notify.prefs'] = JSON.stringify({ signal: true });
    localStorage['ms.notify.seen'] ??= '[]'; // an earlier visit, so the first poll may notify
    window.raised = [];
    window.Notification = class { static permission = 'granted'; constructor(title) { window.raised.push(title); } close() {} };
  });
  const bar = Math.floor(Date.now() / 300e3) * 300e3;
  const row = (kind, price, verdict, reason, notified = 0) => ({ instrument: 'WTICO/USD', granularity: 'M5', time: new Date(bar - (price - 69) * 300e3).toISOString(), kind, signal: 'buy', price, verdict, reason, notified });
  const signals = [
    row('volume-impulse', 70, null, 'recorded (notify off)'), row('supertrend-flip', 71, 'alert', 'The trend agrees.'),
    row('volume-impulse', 72, null, 'impulse alert already sent on M1'), row('supertrend-flip', 73, 'alert', 'The trend agrees.', 1),
  ];
  await context.route('**/api/v1/signals?*', (route) => route.fulfill({ json: { signals: new URL(route.request().url()).searchParams.get('granularity') === 'M5' ? signals : [] } }));
  const page = await open('/alerts');
  const rows = page.locator('table.feed tbody tr');
  const shown = async () => (await rows.evaluateAll((all) => all.map((tr) => [tr.querySelector('a').textContent, tr.lastElementChild.textContent].join('|'))));
  const [impulse, flip, folded, sent] = ['Volume impulse WTICO/USD M5 at 70|not sent', 'Buy flip WTICO/USD M5 at 71|not sent', 'Volume impulse WTICO/USD M5 at 72|not alerted', 'Buy flip WTICO/USD M5 at 73|sent'];
  await rows.first().waitFor();
  assert.deepEqual(await shown(), [impulse, flip, sent]);
  await page.getByLabel('hide filtered-out signals').uncheck();
  await rows.nth(3).waitFor();
  assert.deepEqual(await shown(), [impulse, flip, folded, sent]);
  await page.waitForFunction(() => window.raised.length);
  assert.deepEqual(await page.evaluate(() => window.raised), ['Buy flip WTICO/USD M5 at 73'], 'an unsent signal raised a notification');
}, GO_SETTINGS);

await scenario('without a watched pair the console shows the default pair of Go', 1280, async ({ stack, open, context }) => {
  const page = await open('/alerts');
  const [sent, card] = [patchesOf(page), watchersOf(page)];
  const [usual, smoke] = [pairBox(page, 'BCO/USD M5'), pairBox(page, 'SMOKE/TEST M5')];
  const last = 'Not saved. One pair stays watched. Tick another pair first, then repeat your change.';
  await ready(usual);
  await ticked(usual, true);
  await card.getByText('Signal alerts per instrument (1 watched)', { exact: true }).waitFor();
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

await scenario('the alerts box of an instrument page recovers from a failed read', 1280, async ({ open, context }) => {
  let down = true;
  await context.route('**/api/v1/settings', (route) => (down ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  const page = await open('/instruments/smoke-test');
  const [region, box, predict] = [alertsOf(page), alertsBox(page), page.getByRole('button', { name: 'Predict now', exact: true })];
  const title = () => region.locator('label').getAttribute('title');
  await says(region, 'alert', 'The settings could not be read: store down');
  assert.equal(await region.getByRole('alert').locator('.msg').evaluate((el) => getComputedStyle(el).margin), '0px', 'the note adds a paragraph margin to the header');
  assert.ok(await box.isDisabled());
  assert.equal(await predict.count(), 0);
  assert.doesNotMatch(await title(), /engine/i);
  down = false;
  await pressed(page, saveIn(region, 'Reload'));
  await says(region, 'status', 'Settings reloaded.');
  await ready(box);
  assert.ok(await focused(region), 'Reload moves the focus to the control');
  assert.equal(await region.getByRole('alert').innerText(), '');
  assert.doesNotMatch(await title(), /engine/i);
  await predict.waitFor();
  await box.click();
  await ticked(box, true);
  assert.equal(await predict.count(), 1, 'a save hides the panel');

  // the panel reads the settings again after a save; when that read fails, it stays
  await page.route('**/api/v1/settings', (route) => (route.request().method() === 'GET' ? route.fulfill({ status: 500, json: { error: 'store down' } }) : route.fallback()));
  await Promise.all([page.waitForResponse((r) => r.url().endsWith('/api/v1/settings') && r.status() === 500), box.click()]);
  await ticked(box, false);
  await delay(200); // the panel must not go away, so only time can show that
  assert.equal(await predict.count(), 1, 'a failed settings read hides the panel');
}, { ...GO_SETTINGS, TYPESAFE_API_KEY: 'ts-1', predictionEnabled: '1' });

// One instrument with two timeframes, one of them under a padded key, and a bot that is switched off.
const PAUSE_SETTINGS = {
  ...GO_SETTINGS, watchers: 'SMOKE/TEST|M5, SMOKE/TEST|H1, XAU/USD|H1',
  bot: { bots: { 'SMOKE/TEST | M5': { enabled: true }, 'SMOKE/TEST|H1': { enabled: true }, 'XAU/USD|H1': { enabled: false } } },
};
const pausedBot = (page, pair) => cardOf(page).getByRole('group', { name: `${pair} pause`, exact: true });
const resumeOf = (page, pair) => cardOf(page).getByRole('button', { name: `Resume ${pair} paper bot`, exact: true });
const clearOf = (page, pair) => cardOf(page).getByRole('button', { name: `Clear pause of ${pair} paper bot`, exact: true });
const tile = (page, name) => page.locator('a.card.inst').filter({ has: page.getByRole('heading', { name, exact: true }) });
const chartBot = (page) => page.getByRole('group', { name: 'Paper bot', exact: true });
const shows = (region, text) => region.getByText(text, { exact: true }).waitFor();
const lacks = async (region, text) => assert.equal(await region.getByText(text).count(), 0, `the page shows ${text}`);

for (const width of [1280, 390]) {
  await scenario('a paused bot shows its reason and is resumed by keyboard', width, async ({ stack, open }) => {
    stack.pause('SMOKE/TEST', 'M5');
    stack.pause('XAU/USD', 'H1', '700.00');
    stack.pause('BTC/USD', 'M5', '710.00'); // a pair without a bot entry
    const before = [await stack.stored(), await stack.pauses()];
    const page = await open();
    const card = cardOf(page);
    const smoke = pausedBot(page, 'SMOKE/TEST M5');
    await shows(smoke, 'Paused');
    await shows(smoke, 'closed trades lost 690.00, limit 666.67');
    await shows(card, '1 of 4 on, 2 paused'); // without the bot that is off
    assert.equal(await pausedBot(page, 'SMOKE/TEST H1').count(), 0);
    await shows(pausedBot(page, 'XAU/USD H1'), 'Off, paused');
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
    await shows(card, '2 of 4 on, 1 paused');
    assert.deepEqual(posts, [`/api/v1/bot-pauses/${before[1]['SMOKE/TEST|M5']}/resume`], 'the second press sent a request');
    assert.deepEqual([await stack.stored(), await stack.pauses()], [before[0], { ...before[1], 'SMOKE/TEST|M5': null }], 'the resume changed another bot');

    await pressed(page, resumeOf(page, 'BTC/USD M5'));
    await says(pausedBot(page, 'BTC/USD M5'), 'status', 'Resumed. Earlier losses no longer count.');
    await shows(card, '2 of 4 on');
    assert.ok(await focused(pausedBot(page, 'BTC/USD M5')));
    await says(smoke, 'status', 'Resumed.');
    await shows(pausedBot(page, 'XAU/USD H1'), 'closed trades lost 700.00, limit 666.67');
    await fits(page);
    await card.screenshot({ path: join(OUT, `settings-resumed-${width}.png`) });

    await page.reload();
    await shows(card, '2 of 3 on');
    assert.equal(await smoke.count() + await pausedBot(page, 'BTC/USD M5').count(), 0);
    await desk.reload();
    await shows(tile(desk, 'Smoke test'), 'Bot on · M5 H1');
    await shows(tile(desk, 'Gold'), 'Bot paused · H1');
    await chart.goto(`${BASE}/instruments/smoke-test?granularity=M5`);
    await shows(chartBot(chart), 'Bot on · M5');
  }, PAUSE_SETTINGS);
}

await scenario('a failed resume says so beside the button', 390, async ({ stack, open, context }) => {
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
  await shows(card, 'state unknown');
  await says(bot, 'alert', 'Not resumed. database is locked. Try again.');
  assert.equal(await card.getByText('State unknown', { exact: true }).count(), 3, 'a row hides its unknown state');
  await shows(bot, 'closed trades lost 690.00, limit 666.67');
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

await scenario('a failed health read shows no bot as running', 390, async ({ stack, open, context }) => {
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

await scenario('a failed health read keeps a paused pair without a switched-on bot', 390, async ({ stack, open, context }) => {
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

await scenario('a late state, a lost resume answer and a newer pause are told apart', 390, async ({ stack, open, context }) => {
  stack.pause('SMOKE/TEST', 'M5');
  stack.pause('XAU/USD', 'H1', '700.00');
  const held = Promise.withResolvers();
  await context.route('**/api/v1/health', async (route) => { await held.promise; await route.fallback(); });
  const page = await open();
  const [card, smoke, gold] = [cardOf(page), pausedBot(page, 'SMOKE/TEST M5'), pausedBot(page, 'XAU/USD H1')];
  await shows(card, 'reading state…');
  held.resolve();
  await shows(card, '1 of 3 on, 1 paused');
  const order = await botRows(page);

  await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
  await says(smoke, 'status', 'Resumed.');
  stack.pause('SMOKE/TEST', 'M5', '800.00');
  stack.pause('SMOKE/TEST', 'H1');
  // the api stores the resume, and its answer never arrives
  let lose = (route) => route.abort();
  await page.route('**/api/v1/bot-pauses/*/resume', async (route) => { await stack.call('POST', new URL(route.request().url()).pathname.slice('/api/v1'.length)); await lose(route); });
  await pressed(page, clearOf(page, 'XAU/USD H1'));
  await says(gold, 'alert', 'The end of the pause was not confirmed. ');
  await clearOf(page, 'XAU/USD H1').waitFor({ state: 'detached' });
  assert.ok(await focused(gold), 'the focus is lost with the button');
  await shows(smoke, 'closed trades lost 800.00, limit 666.67');
  await lacks(smoke, /Resumed/);
  await shows(pausedBot(page, 'SMOKE/TEST H1'), 'Paused');
  assert.deepEqual([order, await botRows(page)], [order, ['SMOKE/TEST M5', 'XAU/USD H1', 'SMOKE/TEST H1']], 'a new pause moved a row');

  // the console server lost the api connection and answers itself
  lose = (route) => route.fulfill({ status: 500, contentType: 'text/plain', body: 'Internal Server Error' });
  await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
  await says(smoke, 'alert', 'The resume was not confirmed. ');
  await lacks(smoke, /Not resumed/);
  await resumeOf(page, 'SMOKE/TEST M5').waitFor({ state: 'detached' });
  await fits(page);
}, PAUSE_SETTINGS);

await scenario('the chart header shows a slow pause read and never an older one', 390, async ({ stack, open, context }) => {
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

await scenario('a failed settings read keeps the bots on the Desk with an unknown state', 390, async ({ stack, open, context }) => {
  stack.pause('BTC/USD', 'M5');
  await context.clock.install();
  const desk = await open('/');
  const nextRead = () => desk.clock.fastForward(60_000);
  await shows(tile(desk, 'WTI oil'), 'Bot on · M5');
  await shows(tile(desk, 'Bitcoin'), 'Bot paused · M5');

  const refuse = (route) => route.fulfill({ status: 500, json: { error: 'store down' } });
  await context.route('**/api/v1/settings', refuse);
  await nextRead();
  await shows(tile(desk, 'WTI oil'), 'Bot state unknown · M5');
  await shows(tile(desk, 'Bitcoin'), 'Bot state unknown · M5');
  await lacks(desk.locator('main'), /Bot (on|paused)/);
  await fits(desk);

  await context.unroute('**/api/v1/settings', refuse);
  await nextRead();
  await shows(tile(desk, 'WTI oil'), 'Bot on · M5');
});

for (const width of [1280, 390]) {
  await scenario('with a fresh store the Settings page shows its tabs and the Desk its status line, and a paused bot opens its timeframe', width, async ({ stack, open }) => {
    stack.pause('SMOKE/TEST', 'H1');
    const page = await open('/settings');
    await showsArea(page, 'Models');
    await fits(page);

    const desk = await open('/');
    await desk.locator('.system').getByRole('link').waitFor();
    await desk.getByRole('checkbox', { name: /^Only with a bot or agent \(/ }).waitFor();
    await shows(tile(desk, 'Smoke test'), 'No signals');
    await fits(desk);
    await shows(tile(desk, 'Smoke test'), 'Bot paused · H1');
    await tile(desk, 'Smoke test').getByRole('heading').click();
    await desk.waitForURL('**/instruments/smoke-test?granularity=H1');
    await shows(chartBot(desk), 'Bot paused · H1');
  }, PAUSE_SETTINGS);
}

const strategyOf = (page, pair) => cardOf(page).getByRole('combobox', { name: `${pair} strategy`, exact: true });
const allocationOf = (page, pair) => cardOf(page).getByRole('spinbutton', { name: `${pair} allocation %`, exact: true });
const saveAllocation = (page, pair) => cardOf(page).getByRole('button', { name: `Save ${pair} allocation`, exact: true });
// a stored key with spaces, and a bot whose stored strategy is archived
const TUNE_SETTINGS = {
  ...GO_SETTINGS, watchers: 'WTICO/USD|M5, SMOKE/TEST|H1',
  bot: { riskPct: 2, bots: { ...BOTS, 'SMOKE/TEST | H1': { enabled: true, allocationPct: 25, riskPct: 1.5, strategyName: 'old', killSwitchDrawdownPct: 9 } } },
};
const STRATEGIES = [['trend', 1, 0], ['swing-2', 1, 0], ['old', 0, 1], ['draft', 0, 0], ['Trend Big', 1, 0], ['x', 1, 0]];

for (const width of [1280, 390]) {
  await scenario('the strategy and the allocation of one bot are saved alone', width, async ({ stack, open }) => {
    stack.strategies(STRATEGIES);
    const want = (await stack.stored()).settings;
    const bot = want.bot.bots['SMOKE/TEST | H1'];
    const page = await open();
    const sent = patchesOf(page);
    const card = cardOf(page);
    const [strategy, allocation, button] = [strategyOf, allocationOf, saveAllocation].map((f) => f(page, 'SMOKE/TEST H1'));
    await ready(strategy);
    const options = (pair) => strategyOf(page, pair).locator('option').allInnerTexts();
    // each strategy with an active version
    assert.deepEqual(await options('SMOKE/TEST H1'), ['old', 'Trend Big', 'swing-2', 'trend', 'x']);
    assert.deepEqual(await options('WTICO/USD M5'), ['trend', 'Trend Big', 'swing-2', 'x']);
    assert.deepEqual(await options('BTC/USD M5'), ['Choose a strategy', 'Trend Big', 'swing-2', 'trend', 'x']);
    assert.equal(await strategyOf(page, 'BTC/USD M5').inputValue(), '');
    assert.ok(await strategyOf(page, 'BTC/USD M5').locator('option').first().isDisabled(), 'the missing strategy can be saved');

    await strategy.selectOption('swing-2');
    await says(card, 'status', 'Saved. The SMOKE/TEST H1 paper bot uses the strategy swing-2.');
    bot.strategyName = 'swing-2';
    assert.deepEqual((await stack.stored()).settings, want, 'the strategy changed another field or bot');

    for (const wrong of ['', '0', '101']) {
      await allocation.fill('');
      await allocation.pressSequentially(wrong);
      await allocation.press('Enter');
      await button.click();
      assert.equal(await allocation.evaluate((el) => el.validity.valid), false, `the allocation "${wrong}" is accepted`);
    }
    await allocation.fill('');
    await allocation.pressSequentially('12.5');
    await delay(300); // a save per keystroke never comes, so only time can show that
    assert.equal(sent.length, 1, 'typing or a wrong value sent a save');
    await allocation.press('Enter');
    await says(card, 'status', 'Saved. The allocation of the SMOKE/TEST H1 paper bot is 12.5%.');
    bot.allocationPct = 12.5;
    assert.deepEqual((await stack.stored()).settings, want, 'the allocation changed another field or bot');

    // a refused save keeps the draft
    const refuse = (route) => (route.request().method() === 'PATCH' ? route.fulfill({ status: 500, json: { error: 'database is locked' } }) : route.fallback());
    await page.route('**/api/v1/settings', refuse);
    await allocation.fill('100');
    await pressed(page, button);
    await says(card, 'alert', 'Not saved. database is locked');
    assert.equal(await allocation.inputValue(), '100', 'a refused save dropped the draft');
    assert.ok(await focused(button), 'the button loses the focus after a refusal');
    await fits(page);
    await page.unroute('**/api/v1/settings', refuse);
    await pressed(page, button);
    await says(card, 'status', 'The allocation of the SMOKE/TEST H1 paper bot is 100%.');
    bot.allocationPct = 100;

    await page.reload();
    await ready(strategy);
    assert.deepEqual([await strategy.inputValue(), await allocation.inputValue(), await allocationOf(page, 'WTICO/USD M5').inputValue()], ['swing-2', '100', '40']);
    assert.deepEqual((await stack.stored()).settings, want);

    // Reload after a conflict drops the draft
    await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
    await allocation.fill('50');
    await pressed(page, button);
    await says(card, 'alert', 'Another tab or client changed the settings.');
    assert.equal(await allocation.inputValue(), '50');
    await card.getByRole('button', { name: 'Reload', exact: true }).click();
    await says(card, 'status', 'Settings reloaded.');
    assert.equal(await allocation.inputValue(), '100', 'Reload keeps the draft');
  }, TUNE_SETTINGS);
}

await scenario('without the strategy list the allocation still saves', 390, async ({ stack, open, context }) => {
  await context.route('**/api/v1/strategies', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  stack.pause('BTC/USD', 'M5'); // a pair without a bot entry
  await stack.call('PATCH', '/settings', { bot: { bots: { 'SMOKE/TEST|H1': { enabled: true, strategyName: 'trend' } } }, baseRevision: (await stack.stored()).revision });
  const page = await open();
  await says(cardOf(page), 'alert', 'The strategies could not be read. Reload the page to try again.');
  const strategy = strategyOf(page, 'SMOKE/TEST H1');
  assert.ok(await strategy.isDisabled());
  assert.equal(await strategy.inputValue(), 'trend');
  await shows(pausedBot(page, 'BTC/USD M5'), 'Paused');
  assert.equal(await strategyOf(page, 'BTC/USD M5').count() + await allocationOf(page, 'BTC/USD M5').count(), 0, 'a pair without a bot entry has fields');
  await allocationOf(page, 'SMOKE/TEST H1').fill('30');
  await pressed(page, saveAllocation(page, 'SMOKE/TEST H1'));
  await says(cardOf(page), 'status', 'The allocation of the SMOKE/TEST H1 paper bot is 30%.');
  assert.deepEqual((await stack.stored()).settings.bot.bots, { 'SMOKE/TEST|H1': { enabled: true, strategyName: 'trend', allocationPct: 30 } });
  await fits(page);
}, TUNE_SETTINGS);

for (const width of [1440, 390]) {
  await scenario('a bot link opens its instrument with its timeframe', width, async ({ open }) => {
    const page = await open();
    await cardOf(page).getByRole('link', { name: 'SMOKE/TEST H1', exact: true }).click();
    await page.waitForURL('**/instruments/smoke-test?granularity=H1');
    await shows(chartBot(page), 'Bot on · H1');
  }, TUNE_SETTINGS);
}

await scenario('each bot links to its own decisions, and a bot with a strategy also to that strategy', 390, async ({ stack, open }) => {
  stack.strategies([...Array.from({ length: 12 }, (_, i) => [`Trend ${i}`, 1, 0]), ['Oil breakout M5', 1, 0]]); // the list is higher than the screen
  const page = await open();
  await cardOf(page).locator('.bot-links').nth(1).waitFor();
  const links = await cardOf(page).locator('.bot-links a').evaluateAll((all) => all.map((a) => [a.ariaLabel, a.textContent, a.getAttribute('href')]));
  assert.deepEqual(links, [
    ['Decisions of SMOKE/TEST M5', 'Decisions', '/evaluation?instrument=SMOKE%2FTEST&granularity=M5#bot-decisions'],
    ['Read and edit the strategy of SMOKE/TEST M5', 'Read and edit', '/strategies?name=Oil%20breakout%20M5'],
    ['Decisions of XAU/USD H1', 'Decisions', '/evaluation?instrument=XAU%2FUSD&granularity=H1#bot-decisions'],
  ]);
  const low = await cardOf(page).locator('.bot-links a').evaluateAll((all) => all.map((a) => a.getBoundingClientRect().height).filter((h) => h < 44));
  assert.deepEqual(low, [], 'a link is lower than 44 px');
  await fits(page);
  await cardOf(page).getByRole('link', { name: 'Read and edit the strategy of SMOKE/TEST M5', exact: true }).click();
  const title = page.getByRole('heading', { name: 'Oil breakout M5 · v1 active', exact: true });
  await title.waitFor();
  await page.getByRole('button', { name: /^Trend 0/ }).waitFor();
  await page.waitForTimeout(500);
  const { y } = await title.boundingBox();
  assert.ok(y >= 44 && y < 120, `the title of the strategy stands at ${y} px`);
}, { ...BOTS_OFF, bot: { bots: { 'SMOKE/TEST | M5': { enabled: false, strategyName: 'Oil breakout M5' }, 'XAU/USD|H1': { enabled: false } } } });

await scenario('openai needs a key and no model', 1280, async ({ stack, open }) => {
  const page = await open('/settings#models');
  const llm = cardNamed(page, 'Chat and model');
  const [provider, model, key] = ['Provider', 'Model', 'API key'].map((l) => llm.getByLabel(l));
  await llm.waitFor();
  const sent = patchesOf(page);
  await provider.selectOption('openai');
  assert.equal(await model.getAttribute('placeholder'), 'gpt-5.4-mini');
  for (const missing of ['', '  ']) {
    await key.fill(missing);
    await pressed(page, saveIn(llm));
    assert.equal(await key.evaluate((el) => el.validity.valid), false, `the key "${missing}" is accepted`);
  }
  assert.equal(sent.length, 0);
  await key.fill('sk-new');
  await pressed(page, saveIn(llm));
  await says(llm, 'status', 'Saved.');
  const { settings } = await stack.stored();
  assert.deepEqual([settings.provider, settings.OPENAI_API_KEY, settings.models], ['openai', MASK, undefined]);

  // with the stored key a model is saved and removed again
  await model.fill('gpt-x');
  await saveIn(llm).click();
  await llm.getByText('active: openai', { exact: true }).waitFor();
  await page.waitForFunction((el) => el.value === '', await key.elementHandle());
  for (let i = 0; (await stack.stored()).settings.models?.openai !== 'gpt-x'; i++) { assert.ok(i < 50, 'the model is not stored'); await delay(100); }
  await model.fill('');
  await saveIn(llm).click();
  for (let i = 0; (await stack.stored()).settings.models?.openai; i++) { assert.ok(i < 50, 'the model is not removed'); await delay(100); }
}, { watchers: 'WTICO/USD|M5' });

await scenario('the pause of a bot that is off is cleared, and the bot stays off', 390, async ({ stack, open }) => {
  stack.pause('XAU/USD', 'H1');
  const page = await open();
  const [card, bot, button] = [cardOf(page), pausedBot(page, 'XAU/USD H1'), clearOf(page, 'XAU/USD H1')];
  await shows(bot, 'Off, paused');
  await shows(card, '2 of 3 on');
  assert.equal(await resumeOf(page, 'XAU/USD H1').count(), 0);
  const refuse = (route) => route.fulfill({ status: 500, json: { error: 'database is locked' } });
  await page.route('**/api/v1/bot-pauses/*/resume', refuse);
  await pressed(page, button);
  await says(bot, 'alert', 'Not cleared. database is locked. Try again.');
  await page.unroute('**/api/v1/bot-pauses/*/resume', refuse);
  await pressed(page, button);
  await says(bot, 'status', 'Pause cleared. Earlier losses no longer count. The bot is still off.');
  await button.waitFor({ state: 'detached' });
  assert.ok(await focused(bot), 'the focus is lost with the button');
  await ticked(botBox(page, 'XAU/USD H1'), false);
  assert.equal((await stack.pauses())['XAU/USD|H1'], null);
  assert.equal((await stack.stored()).settings.bot.bots['XAU/USD|H1'].enabled, false);
  await botBox(page, 'XAU/USD H1').click();
  await says(card, 'status', 'The XAU/USD H1 paper bot is on.');
  await lacks(bot, /still off/);

  // a bot that was on at the press and is switched off later was not "still" off
  stack.pause('SMOKE/TEST', 'M5');
  await page.reload();
  const smoke = pausedBot(page, 'SMOKE/TEST M5');
  await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
  await says(smoke, 'status', 'Resumed. Earlier losses no longer count.');
  await botBox(page, 'SMOKE/TEST M5').click();
  await says(card, 'status', 'The SMOKE/TEST M5 paper bot is off.');
  await says(smoke, 'status', 'Resumed.');
  await lacks(smoke, /still off/);
}, PAUSE_SETTINGS);

const TAB = process.platform === 'darwin' ? 'Alt+Tab' : 'Tab'; // WebKit on macOS skips buttons on a plain Tab
const hashOf = (page) => page.evaluate(() => location.hash);
const belowMenu = async (locator) => {
  const [top, bottom, nav, height] = await locator.evaluate((el) => { const r = el.getBoundingClientRect(); return [r.top, r.bottom, document.querySelector('.nav').getBoundingClientRect().bottom, innerHeight]; });
  assert.ok(top >= nav && top < height, `the element starts at ${top}, with the menu end at ${nav} and the window end at ${height}`);
  return { top, bottom, height };
};

for (const width of [1280, 390]) {
  await scenario('each address opens its tab, in a new page and in an open one', width, async ({ open }) => {
    const page = await open('/settings');
    const addresses = [['', 'Models'], ...Object.keys(AREAS).map((name) => [`#${name.toLowerCase()}`, name]), ['#alerts', 'Notifications'], ['#filter', 'Models'], ['#nothing', 'Models']];
    const settled = async (at, hash, name) => {
      await showsArea(at, name);
      if (hash !== '#notifications' && hash !== '#alerts') return assert.equal(await at.evaluate(() => scrollY), 0, `${hash} does not open the top of the page`);
      const { top, bottom, height } = await belowMenu(at.getByRole('heading', { name: 'Alerts and notifications', exact: true }));
      assert.ok(top >= 0 && bottom <= height, `${hash} does not show the title of its card`);
    };
    await showsArea(page, 'Models');
    assert.deepEqual(await page.getByRole('tab').allTextContents(), ['Models', 'Providers', 'Notifications', 'Theme']);
    await page.setViewportSize({ width, height: 300 });
    for (const [hash, name] of addresses) {
      const direct = await open('/alerts');
      await direct.setViewportSize({ width, height: 300 });
      await direct.goto(`${BASE}/settings${hash}`);
      await settled(direct, hash, name);
      await direct.close();
      if (!hash) continue;
      await page.evaluate(() => scrollTo(0, 100));
      await page.evaluate((to) => { location.hash = to; }, hash);
      await settled(page, hash, name);
    }
    // from the top of its own tab
    await tabNamed(page, 'Notifications').click();
    await page.evaluate(() => { location.hash = '#alerts'; });
    await settled(page, '#alerts', 'Notifications');
    // the menu link has no hash
    await page.getByRole('link', { name: 'Settings', exact: true }).click();
    await showsArea(page, 'Models');
    assert.equal(await hashOf(page), '');

    // the router does not see a changed hash by itself, so the menu link and the steps of the history come after one
    const moved = await open('/alerts');
    const menu = moved.getByRole('link', { name: 'Settings', exact: true });
    await menu.click();
    await showsArea(moved, 'Models');
    await moved.evaluate(() => { location.hash = '#alerts'; });
    await showsArea(moved, 'Notifications');
    await menu.click();
    await showsArea(moved, 'Models');
    assert.equal(await hashOf(moved), '');
    await moved.goBack();
    await showsArea(moved, 'Notifications');
    assert.equal(await hashOf(moved), '#alerts');
    await moved.goBack();
    await showsArea(moved, 'Models');
    await moved.goForward();
    await showsArea(moved, 'Notifications');
    await moved.goBack();
    await showsArea(moved, 'Models');
    await moved.goBack();
    await moved.waitForURL(`${BASE}/alerts`);
    await moved.getByRole('heading', { name: 'Alerts', exact: true, level: 1 }).waitFor();
  }, PAUSE_SETTINGS);

  await scenario('a tab sets the address without a step in the history, and a draft and a running save survive the change', width, async ({ stack, open }) => {
    const page = await open('/alerts');
    await page.getByRole('link', { name: 'Settings', exact: true }).click();
    await showsArea(page, 'Models');
    const steps = await page.evaluate(() => history.length);
    const [key, own] = [page.getByLabel('Pushover user key'), cardNamed(page, 'Model of the alert filter')];
    await tabNamed(page, 'Notifications').click();
    await key.fill('draft');
    await tabNamed(page, 'Models').click();
    await showsArea(page, 'Models');
    await page.getByLabel('Max completion tokens').fill('99');
    assert.equal(await hashOf(page), '#models');
    await own.getByLabel('Filter completion token limit').fill('4');
    const held = Promise.withResolvers();
    await page.route('**/api/v1/settings', async (route) => { if (route.request().method() === 'PATCH') await held.promise; await route.fallback(); });
    await saveIn(own).click();
    await says(own, 'status', 'Saving…');
    await tabNamed(page, 'Notifications').click();
    await showsArea(page, 'Notifications');
    assert.equal(await key.inputValue(), 'draft', 'the change of the tab dropped a draft');
    const answered = page.waitForResponse((r) => r.request().method() === 'PATCH');
    held.resolve();
    await answered;
    await tabNamed(page, 'Models').click();
    assert.equal(await page.getByLabel('Max completion tokens').inputValue(), '99', 'the change of the tab dropped a draft');
    await says(own, 'status', 'Saved. The next flip');
    assert.equal((await stack.stored()).settings.filterMaxCompletionTokens, 4);

    await tabNamed(page, 'Theme').click();
    assert.equal(await page.evaluate(() => history.length), steps, 'a tab added a step to the history');
    await page.reload();
    await showsArea(page, 'Theme');
    await page.goBack();
    await page.waitForURL(`${BASE}/alerts`);
  }, PAUSE_SETTINGS);

  await scenario('a paused bot is resumed and tuned', width, async ({ stack, open }) => {
    stack.strategies(STRATEGIES);
    stack.pause('SMOKE/TEST', 'M5');
    const page = await open();
    const [card, bot] = [cardOf(page), pausedBot(page, 'SMOKE/TEST M5')];
    const [strategy, allocation, button] = [strategyOf, allocationOf, saveAllocation].map((f) => f(page, 'SMOKE/TEST M5'));
    await shows(bot, 'Paused');
    await ready(strategy);
    assert.equal(await card.getByRole('table').getByRole('row').count(), 7, 'the layout removes the table roles');
    const state = bot.getByText('Paused', { exact: true });
    for (const w of width > 720 ? [721, 768, width] : [320, 561, 720, width]) {
      await page.setViewportSize({ width: w, height: 900 });
      // the parts that share one line, from left to right
      const line = [...(w > 720 ? [card.getByRole('link', { name: 'SMOKE/TEST M5', exact: true }), botBox(page, 'SMOKE/TEST M5'), state, strategy] : []), allocation, button, ...(w > 359 && w <= 720 ? [signalsBox(page, 'SMOKE/TEST M5').locator('..')] : [])];
      const boxes = await Promise.all(line.map((part) => part.boundingBox()));
      const middle = boxes[0].y + boxes[0].height / 2;
      assert.ok(boxes.every((b, i) => b.y < middle && b.y + b.height > middle && (!i || b.x >= boxes[i - 1].x + boxes[i - 1].width)), `at ${w} px the parts of a bot stand at ${JSON.stringify(boxes)}`);
      const select = await strategy.boundingBox();
      if (w > 720) assert.ok(select.width >= 80, `at ${w} px the strategy is only ${select.width} px wide`);
      // the strategy stands above that line and is as wide as it
      else assert.ok(select.y + select.height <= boxes[0].y && Math.abs(select.x - boxes[0].x) < 1 && Math.abs(select.x + select.width - boxes.at(-1).x - boxes.at(-1).width) < 1, `at ${w} px the strategy stands at ${JSON.stringify(select)} and the line below it at ${JSON.stringify(boxes)}`);
    }
    // a narrow select cuts a long name, so its title holds the stored one
    const titled = (stored) => strategy.and(page.getByTitle(stored, { exact: true })).waitFor();
    await titled('trend');
    // a draft fills the button and moves nothing
    const places = () => Promise.all([strategy, allocation, button].map((part) => part.boundingBox()));
    const before = await places();
    await allocation.fill('33');
    await card.locator('button:not(.ghost)').and(button).waitFor();
    assert.deepEqual(await places(), before, 'a draft moves the fields');
    await pressed(page, resumeOf(page, 'SMOKE/TEST M5'));
    await says(bot, 'status', 'Resumed. Earlier losses no longer count.');
    assert.ok(await focused(bot), 'the focus is lost with the button');
    await strategy.selectOption('swing-2');
    await says(card, 'status', 'paper bot uses the strategy swing-2.');
    await titled('swing-2');
    await allocation.fill('12.5');
    await pressed(page, button);
    await says(card, 'status', 'The allocation of the SMOKE/TEST M5 paper bot is 12.5%.');
    assert.equal((await stack.pauses())['SMOKE/TEST|M5'], null);
    assert.deepEqual((await stack.stored()).settings.bot.bots['SMOKE/TEST | M5'], { enabled: true, strategyName: 'swing-2', allocationPct: 12.5 });
    await fits(page);
  }, { ...PAUSE_SETTINGS, bot: { bots: { ...PAUSE_SETTINGS.bot.bots, 'SMOKE/TEST | M5': { enabled: true, strategyName: 'trend' } } } });
}

await scenario('the old address of the bots opens the page Bots and leaves no step in the history, also when the settings cannot be read', 390, async ({ open, context }) => {
  const page = await open('/settings#theme');
  await showsArea(page, 'Theme');
  for (const change of [() => page.evaluate(() => { location.hash = '#bots'; }), async () => { await page.goto('about:blank'); await page.goto(`${BASE}/settings#bots`); }]) {
    await change();
    await cardOf(page).waitFor();
    assert.equal(page.url(), `${BASE}/bots`);
    await page.goBack();
    await page.waitForURL((url) => url.hash !== '#bots' && url.pathname !== '/bots');
  }
  await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  await page.goto(`${BASE}/settings#bots`);
  await says(page, 'alert', 'The settings could not be read: store down');
  await page.waitForURL(`${BASE}/bots`);
});

// 23 bots, with two timeframes of the instrument of seed.sh in the middle
const few = (letter, length) => Array.from({ length }, (_, i) => `${letter}${10 + i}/USD|M5`);
const MANY = [...few('A', 11), 'SMOKE/TEST|H1', 'SMOKE/TEST|M15', ...few('T', 10)];
const MANY_BOTS = { ...GO_SETTINGS, watchers: MANY.join(', '), bot: { bots: Object.fromEntries(MANY.map((pair) => [pair, { enabled: pair.startsWith('SMOKE'), strategyName: 'trend' }])) } };
const inView = async (item) => { const { bottom, height } = await belowMenu(item); assert.ok(bottom <= height, `the element ends at ${bottom} px`); };

await scenario('the paused ones of 23 bots stand first, no row moves, and the list stays usable without the state', 390, async ({ stack, open, context }) => {
  const paused = MANY.slice(-2), order = [...paused, ...MANY.slice(0, -2)].map((pair) => pair.replace('|', ' '));
  for (const pair of paused) stack.pause(...pair.split('|'));
  const held = Promise.withResolvers();
  let answer = async (route) => { await held.promise; await route.fallback(); };
  await context.route('**/api/v1/health', (route) => answer(route));
  const page = await open();
  const card = cardOf(page), box = botBox(page, order[0]);
  await shows(card, 'reading state…');
  await ready(fieldOf(page, 'Instrument'));
  assert.equal(await card.getByRole('checkbox').count(), 0, 'a row shows before the state');
  held.resolve();
  await box.waitFor();
  assert.deepEqual(await botRows(page), order);

  await box.click();
  const saved = card.getByText(`Saved. The ${order[0]} paper bot is on.`, { exact: true });
  for (const part of [saved, box]) await inView(part);
  assert.equal(await page.evaluate(() => scrollY), 0, 'the tap scrolls the page');
  // the read after Resume fails late
  const late = Promise.withResolvers(), rowTops = () => card.locator('.bot-table td > a').evaluateAll((all) => all.map((el) => [el.innerText, el.getBoundingClientRect().top]));
  const places = async () => { const all = {}; for (const width of [721, 1440, 1728, 390]) { await page.setViewportSize({ width, height: 844 }); all[width] = await rowTops(); } return all; };
  answer = async (route) => { await late.promise; await route.fulfill({ status: 500, json: { error: 'store down' } }); };
  await resumeOf(page, order[0]).click();
  await says(pausedBot(page, order[0]), 'status', 'Resumed.');
  const before = await places();
  late.resolve();
  const lost = await card.getByRole('alert').filter({ hasText: 'The state of the paper bots could not be read: store down. Reload the page to try again.' }).boundingBox();
  const list = await card.getByRole('table').boundingBox();
  assert.ok(lost.y >= list.y + list.height, 'the late alert stands above the end of the list');
  assert.deepEqual(await places(), before, 'the late failure moves a row');
  assert.deepEqual(await botRows(page), order, 'a row moved after Resume');
  answer = (route) => route.fallback();

  // on a phone that is held sideways, the first switch stands where the message appears
  await page.setViewportSize({ width: 844, height: 340 });
  await page.reload();
  const first = card.getByRole('checkbox').first(), note = card.getByRole('status').filter({ hasText: 'Saved.' });
  await first.click();
  await inView(note);
  assert.ok((await first.boundingBox()).y + 16 < (await note.boundingBox()).y, 'the message covers the switch');
  await page.setViewportSize({ width: 390, height: 844 });

  // the body of the stalled answer never ends, and its server ends with the suite
  const url = `http://127.0.0.1:${await listen(createServer((_, res) => { res.writeHead(200, { 'content-type': 'application/json' }); res.write('{"ok":true,'); }).unref())}/`;
  for (const [state, next] of [['failed', (route) => route.fulfill({ status: 500, json: { error: 'store down' } })], ['hanging', () => {}], ['stalled', (route) => route.continue({ url })], ['unreadable', (route) => route.fulfill({ status: 200, body: 'not JSON' })]]) {
    answer = next;
    await page.reload();
    const alert = card.getByRole('alert').filter({ hasText: 'The state of the paper bots could not be read' });
    await inView(alert);
    assert.equal(await card.getByRole('checkbox', { name: / paper bot$/ }).count(), MANY.length, `the ${state} read hides switches`);
    const tops = await Promise.all([alert, card.getByText('Paid decisions: state unknown', { exact: true }), card.getByRole('table')].map(async (part) => (await part.boundingBox()).y));
    assert.deepEqual(tops, tops.toSorted((a, b) => a - b), `the ${state} state stands below the list`);
  }
}, MANY_BOTS, { viewport: { width: 390, height: 844 } });

// The health answer of the api with the last skip of each pair in skips, which holds the reasons by pair.
const withSkips = async (route, stack, skips) => {
  const health = await stack.call('GET', '/health');
  for (const b of health.bots) if (skips[b.combo]) b.lastSkip = { bar: '2026-12-31T19:35:00Z', reason: skips[b.combo] };
  await route.fulfill({ json: health });
};
const fieldsRow = (page, pair) => cardOf(page).getByRole('row').filter({ has: page.getByRole('link', { name: pair.replace('|', ' '), exact: true }) }).locator('xpath=following-sibling::tr[1]');
const skipLine = (page, pair) => fieldsRow(page, pair).locator('.bot-skip');
const SKIP_WORDS = {
  'paid model calls are off': 'Paid decisions were off.',
  paused: 'The bot was paused after its loss limit.',
  halted: 'The paper account was halted.',
  'no strategy assigned to this bot': 'The bot had no strategy with an active version.',
  'combo not in active strategy scope': 'Its strategy did not cover this pair.',
  'not watched': 'The pair was not watched.',
  'The daily budget for Alpaca instruments is used up': 'The daily budget for Alpaca instruments was used up.',
  'no time left for the model call': 'No time was left for the model call.',
  'a reason of a later api': 'a reason of a later api',
};
await scenario('each bot shows its last skipped bar with the recorded reason', 390, async ({ stack, open, context }) => {
  const skips = Object.fromEntries(Object.keys(SKIP_WORDS).map((reason, i) => [MANY[i], reason]));
  stack.pause('GONE/USD', 'H1'); // a paused pair without an own entry
  skips['GONE/USD|H1'] = 'paused';
  await context.route('**/api/v1/health', (route) => withSkips(route, stack, skips));
  const page = await open();
  await skipLine(page, MANY[0]).waitFor();
  for (const [pair, reason] of Object.entries(skips)) {
    assert.equal((await skipLine(page, pair).innerText()).replace('Dec 31 at', 'Dec 31,'), `Last skipped bar: Dec 31, 19:35. ${SKIP_WORDS[reason]}`, pair);
  }
  assert.equal(await cardOf(page).getByText(/^Last skipped bar: /).count(), Object.keys(skips).length, 'a bot without a skip has a line');
  await cardOf(page).getByText('The last skipped bar shows until the api starts again. A bar without a signal is not shown.').waitFor();
  // on a wide page the line stands beside the name, also without fields; its smaller font moves its top by a part of a pixel
  await page.setViewportSize({ width: 1440, height: 900 });
  const textTop = (part) => part.evaluate((el) => { const text = document.createRange(); text.selectNodeContents(el); return text.getBoundingClientRect().top; });
  const [line, name] = [await textTop(skipLine(page, 'GONE/USD|H1')), await textTop(cardOf(page).getByRole('link', { name: 'GONE/USD H1', exact: true }))];
  assert.ok(line > name - 1, `the line starts at ${line} px, above the name at ${name} px`);
}, MANY_BOTS, { timezoneId: 'UTC' });

for (const [width, height] of [[390, 844], [844, 340], [1440, 900]]) {
  await scenario(`the longest line of a skipped bar hides no control, and a failed read empties it in its place at a height of ${height} px`, width, async ({ stack, open, context }) => {
    const pair = 'SMOKE/TEST M5';
    stack.pause('SMOKE/TEST', 'M5');
    let answer = (route) => withSkips(route, stack, { 'SMOKE/TEST|M5': 'The daily budget for Alpaca instruments is used up' });
    await context.route('**/api/v1/health', (route) => answer(route));
    const page = await open();
    const card = cardOf(page), line = skipLine(page, pair);
    await line.waitFor();
    await ready(strategyOf(page, pair));
    await fits(page);
    const at = await line.boundingBox(), table = await card.getByRole('table').boundingBox();
    assert.ok(at.x >= table.x && at.x + at.width <= table.x + table.width, `the line stands at ${JSON.stringify(at)} in ${JSON.stringify(table)}`);
    for (const control of [card.getByRole('link', { name: pair, exact: true }), card.getByRole('link', { name: `Decisions of ${pair}`, exact: true }), botBox(page, pair), resumeOf(page, pair), pausedBot(page, pair),
      strategyOf(page, pair), allocationOf(page, pair), saveAllocation(page, pair), signalsBox(page, pair)]) {
      const box = await control.boundingBox();
      assert.ok(box.x + box.width <= at.x || box.x >= at.x + at.width || box.y + box.height <= at.y || box.y >= at.y + at.height, `the line at ${JSON.stringify(at)} covers ${control} at ${JSON.stringify(box)}`);
    }

    const late = Promise.withResolvers();
    answer = async (route) => { await late.promise; await route.fulfill({ status: 500, json: { error: 'store down' } }); };
    await resumeOf(page, pair).click();
    await says(pausedBot(page, pair), 'status', 'Resumed.');
    const rowTops = () => card.locator('.bot-table td > a').evaluateAll((all) => all.map((el) => el.getBoundingClientRect().top + scrollY));
    const before = await rowTops();
    late.resolve();
    await says(card, 'alert', 'The state of the paper bots could not be read: store down.');
    await line.waitFor({ state: 'hidden' });
    assert.deepEqual(await rowTops(), before, 'the failed read moves a row');
  }, PAUSE_SETTINGS, { viewport: { width, height } });
}

const PREVIEW = /\/api\/v1\/paper-preview\?/;
const previewOf = (fields) => ({ at: '2027-01-02T12:00:00Z', equity: 10000, freeCash: 10000, openPositions: 0, maxPositions: 3, size: 1000, locked: 100, leverage: 10,
  limit: 'trade', limitPct: 1, lockedOnInstrument: 0, lossPerPercent: 10, refusal: null, plan: null, ...fields });
const refusedAs = (refusal, fields) => previewOf({ size: null, locked: null, limit: null, limitPct: null, lossPerPercent: null, refusal, ...fields });
const tradeOf = (page, pair) => fieldsRow(page, pair).locator('.bot-trade');
const saysTrade = async (page, pair, ...lines) => {
  for (const line of lines) await shows(tradeOf(page, pair), line);
  assert.equal((await tradeOf(page, pair).innerText()).trim(), lines.join('\n'), pair);
};
const UNREAD_TRADE = 'The largest trade could not be read. Reload the page to try again.';

await scenario('a failed preview leaves the switch and the allocation usable', 390, async ({ stack, open, context }) => {
  await context.route(PREVIEW, (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  const page = await open(), card = cardOf(page);
  await saysTrade(page, 'WTICO/USD M5', UNREAD_TRADE);
  await pressed(page, botBox(page, 'WTICO/USD M5'));
  await says(card, 'status', 'The WTICO/USD M5 paper bot is off.');
  await allocationOf(page, 'WTICO/USD M5').fill('30');
  await pressed(page, saveAllocation(page, 'WTICO/USD M5'));
  await says(card, 'status', 'The allocation of the WTICO/USD M5 paper bot is 30%.');
  const { enabled, allocationPct } = (await stack.stored()).settings.bot.bots['WTICO/USD|M5'];
  assert.deepEqual([enabled, allocationPct], [false, 30]);
  await saysTrade(page, 'WTICO/USD M5', UNREAD_TRADE);
});

await scenario('each bot shows its largest trade, also while it is off, and a saved allocation shows the new one', 390, async ({ stack, open }) => {
  const page = await open(), [wti, gold] = ['WTICO/USD M5', 'XAU/USD H1'];
  const saves = async (pct) => {
    await allocationOf(page, wti).fill(pct);
    await pressed(page, saveAllocation(page, wti));
  };
  await ticked(botBox(page, wti), true);
  await ticked(botBox(page, gold), false);
  await saysTrade(page, wti, 'Largest trade now: 1,000.00', 'It locks 100.00, 1% of the account.', 'Each 1% against it loses 10.00.');
  await saysTrade(page, gold, 'Largest trade now: 2,000.00', 'It locks 200.00, 2% of the account.', 'Each 1% against it loses 20.00.');
  stack.holdPosition('WTICO/USD', 'M5');
  await saves('1.5');
  await saysTrade(page, wti, 'Largest trade now: 515.90', 'It locks 51.59. This instrument may lock 1.50% of the account, and 100.00 is locked already.', 'Each 1% against it loses 5.16.');
  stack.halt(1);
  await saves('1.5'); // the same value also reads again
  await saysTrade(page, wti, 'No trade is possible now. The paper account is halted.');
});

await scenario('an older answer never replaces the largest trade after a saved allocation', 390, async ({ open, context }) => {
  const first = Promise.withResolvers(), sent = Promise.withResolvers();
  let reads = 0;
  await context.addInitScript(() => { AbortSignal.timeout = () => new AbortController().signal; }); // the page would abort a held answer on a slow machine
  await context.route(PREVIEW, async (route) => {
    if (!route.request().url().includes('WTICO')) return route.fallback();
    const older = !reads++;
    if (older) await first.promise;
    await route.fulfill({ json: previewOf({ size: older ? 111 : 222 }) });
    if (older) sent.resolve();
  });
  const page = await open(), pair = 'WTICO/USD M5';
  await allocationOf(page, pair).fill('30');
  await pressed(page, saveAllocation(page, pair));
  await shows(tradeOf(page, pair), 'Largest trade now: 222.00');
  first.resolve();
  await sent.promise;
  await delay(300); // only time can show that the older answer changes nothing
  await shows(tradeOf(page, pair), 'Largest trade now: 222.00');
  assert.equal(reads, 2);
});

// each form of the answer with its English lines
const TRADES = [
  [{ json: previewOf({ size: 123456.78, locked: 12345.68, lossPerPercent: 1234.57 }) }, 'Largest trade now: 123,456.78', 'It locks 12,345.68, 1% of the account.', 'Each 1% against it loses 1,234.57.'],
  [{ json: previewOf({ size: 123456.78, locked: 12345.68, limit: 'instrument', limitPct: 12.5, lockedOnInstrument: 12345.67, lossPerPercent: 1234.57 }) },
    'Largest trade now: 123,456.78', 'It locks 12,345.68. This instrument may lock 12.50% of the account, and 12,345.67 is locked already.', 'Each 1% against it loses 1,234.57.'],
  [{ json: refusedAs('halted') }, 'No trade is possible now. The paper account is halted.'],
  [{ json: refusedAs('positions', { openPositions: 3 }) }, 'No trade is possible now. 3 of 3 positions are open.'],
  [{ json: refusedAs('instrument') }, 'No trade is possible now. This instrument has used its share of the account.'],
  [{ json: refusedAs('trade') }, 'No trade is possible now. The account has no money left for a trade.'],
  [{ json: previewOf({ size: 123456.78, locked: 12345.68, freeCash: 1234.5, lossPerPercent: null, refusal: 'cash' }) },
    'The largest trade needs 12,345.68, and only 1,234.50 is free. The bot can still open a smaller one.'],
  [{ status: 500, json: { error: 'store down' } }, UNREAD_TRADE],
  [{ json: refusedAs('a refusal of a later api') }, UNREAD_TRADE],
  [{ body: 'no json' }, UNREAD_TRADE],
];
for (const [width, height] of [[390, 844], [844, 340], [1440, 900]]) {
  await scenario(`each answer about the largest trade has its own text and moves no row in four languages at a height of ${height} px`, width, async ({ open, context }) => {
    let held, english;
    await context.addInitScript(() => { AbortSignal.timeout = () => new AbortController().signal; }); // the page would abort a held answer on a slow machine
    await context.route(PREVIEW, async (route) => {
      const { searchParams } = new URL(route.request().url());
      const i = MANY.indexOf(`${searchParams.get('instrument')}|${searchParams.get('granularity')}`);
      await held.promise;
      await route.fulfill(TRADES[i % TRADES.length][0]);
    });
    for (const language of ['en', 'es', 'de', 'fr']) {
      await context.addInitScript((value) => localStorage.setItem('ms-language', value), language); // the last script wins
      held = Promise.withResolvers();
      const page = await open(), card = cardOf(page);
      await ready(strategyOf(page, 'SMOKE/TEST M15'));
      await page.addStyleTag({ content: "body { font-family: Arial, 'Liberation Sans' !important; }" }); // the same widths on macOS and in CI
      await tradeOf(page, 'SMOKE/TEST M15').waitFor({ state: 'attached' });
      const places = () => card.locator('.bot-table td > a, .bot-trade').evaluateAll((all) => all.map((el) => { const q = el.getBoundingClientRect(); return [q.top + scrollY, q.height]; }));
      const before = await places();
      held.resolve();
      await page.waitForFunction((n) => [...document.querySelectorAll('.bot-trade')].filter((el) => el.textContent).length === n, MANY.length);
      assert.deepEqual(await places(), before, `${language}: an answer moves a row`);
      assert.deepEqual(await card.locator('.bot-trade').evaluateAll((all) => all.filter((el) => el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight).map((el) => el.textContent)), [], `${language}: a text is cut`);
      await fits(page);
      const texts = await Promise.all(TRADES.map((_, i) => tradeOf(page, MANY[i].replace('|', ' ')).innerText()));
      if (language === 'en') { english = texts; assert.deepEqual(texts, TRADES.map(([, ...lines]) => lines.join('\n'))); }
      else assert.ok(texts.every((text, i) => text !== english[i] && !/\{|undefined/.test(text)), `${language}: ${texts}`);
      await page.close();
    }
  }, MANY_BOTS, { viewport: { width, height } });
}

for (const [width, height] of [[390, 844], [844, 340], [1440, 900]]) {
  await scenario(`each label of a bot opens the row of its own pair at a height of ${height} px`, width, async ({ open }) => {
    for (const [shown, label] of [['M5', 'H1'], ['M5', 'M15'], ['H1', 'H1']]) {
      const page = await open(`/instruments/smoke-test?granularity=${shown}`);
      await page.locator('.top').getByRole('link', { name: `Bot on · ${label}`, exact: true }).click({ position: { x: 20, y: -9 } }); // the tap area is higher than the label
      await page.waitForURL(`${BASE}/bots#smoke-test-${label.toLowerCase()}`);
      await ready(fieldOf(page, 'Instrument')); // the late parts of the card
      await delay(500);
      await inView(cardOf(page).getByRole('link', { name: `SMOKE/TEST ${label}`, exact: true }));
      await inView(botBox(page, `SMOKE/TEST ${label}`));
      await page.close();
    }
  }, MANY_BOTS, { viewport: { width, height } });
}

// a touch device, where each field has the larger font
await scenario('the strategy select shows a long name in full up to 720 px and on a landscape phone', 390, async ({ open }) => {
  const page = await open();
  // the default font of Linux is wider, and these two fonts have the same widths, so the check measures the same text on macOS and in CI
  await page.addStyleTag({ content: "select { font-family: Arial, 'Liberation Sans' !important; }" });
  for (const [pair, length, widths] of [['SMOKE/TEST H1', 32, [390, 561, 720]], ['SMOKE/TEST M5', 23, [320, 390, 561, 720]]]) {
    const strategy = strategyOf(page, pair);
    await ready(strategy);
    assert.equal((await strategy.inputValue()).length, length);
    for (const [w, height] of [...widths.map((w) => [w, 900]), [844, 340], [667, 320]]) {
      await page.setViewportSize({ width: w, height });
      // an empty copy of the select has only the borders, the padding and the arrow, and the name makes the copy wider by its text
      const { space, text, font } = await strategy.evaluate((el) => {
        const natural = (name) => {
          const copy = el.cloneNode();
          copy.style.cssText = 'position: absolute; width: max-content; max-width: none';
          copy.append(new Option(name));
          el.after(copy);
          const { width } = copy.getBoundingClientRect();
          copy.remove();
          return width;
        };
        const empty = natural('');
        return { space: el.getBoundingClientRect().width - empty, text: natural(el.value) - empty, font: getComputedStyle(el).fontSize };
      });
      assert.equal(font, '16px');
      assert.ok(text > length * 5 && text <= space, `at ${w} by ${height} px the name needs ${text} px and has ${space} px`);
    }
  }
}, { ...PAUSE_SETTINGS, bot: { bots: {
  'SMOKE/TEST|M5': { enabled: true, strategyName: 'de30-volume-ignition-m5' }, 'SMOKE/TEST|H1': { enabled: true, strategyName: 'de30-volume-ignition-m5-v2-tight' },
} } }, { hasTouch: true, isMobile: true });

await scenario('the keyboard moves between the tabs and never reaches a hidden area', 1280, async ({ open }) => {
  const page = await open('/settings');
  await showsArea(page, 'Models');
  await tabNamed(page, 'Models').focus();
  // both ends wrap, and a modified key changes nothing
  for (const [key, name] of [['ArrowRight', 'Providers'], ['ArrowLeft', 'Models'], ['ArrowLeft', 'Theme'], ['ArrowRight', 'Models'], ['End', 'Theme'], ['Home', 'Models'], ['Shift+ArrowRight', 'Models']]) {
    await page.keyboard.press(key);
    await showsArea(page, name);
    assert.ok(await focused(tabNamed(page, name)), `${key} does not move the focus to ${name}`);
  }
  // a held key moves one tab: WebKit throws after 100 changes of the address in 10 seconds
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.getByLabel('Max completion tokens').fill('33');
  await tabNamed(page, 'Models').focus();
  for (let i = 0; i < 124; i++) await page.keyboard.down('ArrowRight'); // the first is the press; one step for each would end at Theme
  await showsArea(page, 'Providers');
  assert.ok(await focused(tabNamed(page, 'Providers')), 'a held key moves the focus on');
  assert.equal(await hashOf(page), '#providers');
  await page.keyboard.up('ArrowRight');
  await page.keyboard.press('Home');
  await showsArea(page, 'Models');
  assert.equal(await page.getByLabel('Max completion tokens').inputValue(), '33', 'a held key dropped a draft');
  assert.deepEqual(errors, []);
  for (const name of Object.keys(AREAS)) {
    await tabNamed(page, name).click();
    await showsArea(page, name);
    await tabNamed(page, name).focus();
    // every control that takes the focus is in the open area, and the Tab key leaves the tabs at once
    const want = await page.evaluate(() => [...document.querySelectorAll('[role=tabpanel] :is(a[href], button, input, select)')].filter((el) => !el.disabled && el.checkVisibility()).length);
    const reached = [];
    for (let i = 0; i < want; i++) {
      await page.keyboard.press(TAB);
      reached.push(await page.evaluate(() => { const el = document.activeElement; return !!el.closest('[role=tabpanel]') && el.checkVisibility(); }));
    }
    assert.ok(want > 0 && reached.every(Boolean), `${name}: the Tab key left the ${want} controls of the area: ${reached}`);
    await page.evaluate(() => { for (const el of document.querySelectorAll('[role=tabpanel] [hidden] :is(a, button, input, select)')) { el.focus(); if (el === document.activeElement) throw new Error(`a hidden ${el.outerHTML} takes the focus`); } });
  }
}, PAUSE_SETTINGS);

const addButton = (page) => cardOf(page).getByRole('button', { name: 'Add bot', exact: true });
const foundIn = (page) => page.getByRole('listbox', { name: 'Instruments', exact: true }).getByRole('option'); // the list of the search
const addBot = async (page, instrument, timeframe) => {
  await ready(fieldOf(page, 'Instrument'));
  await fieldOf(page, 'Instrument').fill(instrument);
  await foundIn(page).click();
  await fieldOf(page, 'Timeframe').selectOption(timeframe);
  await pressed(page, addButton(page));
};
// the requests that could start a run or change a paid switch
const costsOf = (context) => {
  const sent = [];
  context.on('request', (r) => { if (/\/api\/v1\/(?:runs|operator)(?:[/?]|$)/.test(r.url())) sent.push(`${r.method()} ${r.url()}`); });
  return sent;
};

for (const width of [1280, 390]) {
  await scenario('the first bot is added, gets its strategy and its pair, and is switched on', width, async ({ stack, open, context }) => {
    stack.strategies([['Oil breakout M5', 1, 0], ['two  spaces', 1, 0]]);
    const costs = costsOf(context);
    const want = (await stack.stored()).settings;
    assert.ok(!('bot' in want), 'the store holds a bot setting');
    const page = await open();
    const card = cardOf(page);
    await shows(card, 'No bots configured.');
    await shows(card, 'A new bot starts switched off. Before you switch it on, choose its strategy and tick "Signal alerts" in its row.');
    assert.equal(await card.getByRole('link', { name: 'strategy', exact: true }).getAttribute('href'), '/strategies');
    await ready(fieldOf(page, 'Instrument'));
    assert.deepEqual(await fieldOf(page, 'Timeframe').locator('option').allInnerTexts(), ['M1', 'M5', 'M15', 'H1']);
    const sent = patchesOf(page);
    await pressed(page, addButton(page));
    assert.equal(await fieldOf(page, 'Instrument').evaluate((el) => el.validity.valid), false, 'a bot without an instrument is accepted');
    assert.equal(sent.length, 0);

    await addBot(page, 'WTICO/USD', 'M5');
    await says(card, 'status', 'Added. The WTICO/USD M5 paper bot is off.');
    assert.ok(await focused(addButton(page)), 'the button loses the focus');
    want.bot = { bots: { 'WTICO/USD|M5': { enabled: false } } };
    assert.deepEqual((await stack.stored()).settings, want);
    const box = botBox(page, 'WTICO/USD M5');
    await ticked(box, false);
    await fits(page);

    const strategy = strategyOf(page, 'WTICO/USD M5');
    const entry = async () => (await stack.stored()).settings.bot.bots['WTICO/USD|M5'];
    await strategy.selectOption('two  spaces');
    await says(card, 'status', 'paper bot uses the strategy');
    assert.deepEqual(await entry(), { enabled: false, strategyName: 'two  spaces' });
    await strategy.selectOption('Oil breakout M5');
    await says(card, 'status', 'Saved. The WTICO/USD M5 paper bot uses the strategy Oil breakout M5.');
    await box.click();
    await says(card, 'alert', 'Not watched: WTICO/USD M5.');
    await signalsBox(page, 'WTICO/USD M5').click();
    await says(card, 'status', 'Saved. Signal alerts for WTICO/USD M5 are on.');
    await box.click();
    await says(card, 'status', 'Saved. The WTICO/USD M5 paper bot is on.');
    assert.equal(page.url(), `${BASE}/bots`);
    assert.equal((await stack.stored()).settings.watchers, 'BTC/USD|M5, WTICO/USD|M5');
    assert.deepEqual(await entry(), { enabled: true, strategyName: 'Oil breakout M5' });
    assert.deepEqual(costs, []);
  }, { watchers: 'BTC/USD|M5' });
}

const M30_SETTINGS = {
  ...GO_SETTINGS, watchers: `${GO_SETTINGS.watchers}, SMOKE/TEST|M30`, bot: { bots: { ...GO_SETTINGS.bot.bots, 'SMOKE/TEST|M30': { enabled: false } } },
};
await scenario('the box in the row of a bot mutes a pair in use and ends any other watch, also on M30', 390, async ({ stack, open }) => {
  stack.holdPosition('XAU/USD', 'H1');
  const page = await open();
  const card = cardOf(page), m30 = signalsBox(page, 'SMOKE/TEST M30');
  const lists = async () => { const { watchers, mutedPairs } = (await stack.stored()).settings; return [watchers, mutedPairs]; };
  for (const pair of ['WTICO/USD M5', 'XAU/USD H1', 'SMOKE/TEST M30']) {
    await ticked(signalsBox(page, pair), true);
    await signalsBox(page, pair).click();
    await says(card, 'status', `Saved. Signal alerts for ${pair} are off.`);
  }
  for (const [pair, text] of [['WTICO/USD M5', 'Muted, still watched'], ['XAU/USD H1', 'Muted, still watched'], ['SMOKE/TEST M30', '']]) {
    await ticked(signalsBox(page, pair), false);
    assert.equal(await signalsBox(page, pair).evaluate((el) => el.ariaDescribedByElements.map((d) => d.innerText).join()), text, pair);
  }
  assert.deepEqual(await lists(), [GO_SETTINGS.watchers, 'WTICO/USD|M5, XAU/USD|H1']);

  const sent = patchesOf(page);
  await signalsBox(page, 'WTICO/USD M5').press('Enter'); // this bot has a stored allocation, so its form is valid
  await m30.click();
  await says(card, 'status', 'Saved. Signal alerts for SMOKE/TEST M30 are on.');
  assert.equal(sent.length, 1, 'Enter on the box saves the allocation');
  await botBox(page, 'SMOKE/TEST M30').click();
  await says(card, 'status', 'Saved. The SMOKE/TEST M30 paper bot is on.');
  await page.reload();
  for (const box of [m30, botBox(page, 'SMOKE/TEST M30')]) await ticked(box, true);
  assert.equal((await lists())[0], M30_SETTINGS.watchers);

  const gate = card.getByText(/^No-trade gate: /);
  assert.equal(await gate.innerText(), 'No-trade gate: on Change');
  await gate.getByRole('link').click();
  await gateOf(page).getByRole('checkbox').click();
  await says(gateOf(page), 'status', 'Saved.');
  await toBots(page);
  assert.equal(await gate.innerText(), 'No-trade gate: off Change');
}, M30_SETTINGS);

for (const [width, height] of [[390, 844], [844, 340]]) {
  await scenario(`the messages of both saves in a bot row are readable at a height of ${height} px, and a failed read shows once`, width, async ({ stack, open, context }) => {
    const page = await open();
    const card = cardOf(page), name = MANY[5].replace('|', ' '), bot = botBox(page, name), box = signalsBox(page, name), notes = card.locator('.save-notes');
    await bot.click();
    const refused = card.getByText(/^Not saved\. Each bot that is on needs its watched pair\./), saved = card.getByText(`Saved. Signal alerts for ${name} are on.`, { exact: true });
    await refused.waitFor();
    // at the lower edge of the window, where the messages appear
    await box.evaluate((el) => { el.focus({ preventScroll: true }); scrollBy(0, el.getBoundingClientRect().bottom + 4 - innerHeight); });
    await page.keyboard.press('Space');
    for (const part of [saved, refused, box]) await inView(part);
    for (const control of [bot, box]) {
      const { width: w, height: h } = await control.locator('..').boundingBox();
      assert.ok(w >= 44 && h >= 44, `the tap area is ${w} by ${h} px`);
    }
    const [control, message, bubble] = await Promise.all([box, notes, page.locator('.copilot-button')].map((part) => part.boundingBox()));
    assert.ok(control.y + control.height <= message.y, 'the message covers the box');
    assert.ok(message.x + message.width <= bubble.x, 'the message lies below the button of the copilot');
    // WebKit ignores the scroll margin of a number field
    const next = MANY[9].replace('|', ' '), allocation = card.getByLabel(`${next} allocation %`, { exact: true });
    await strategyOf(page, next).evaluate((el) => el.focus({ preventScroll: true }));
    await allocation.evaluate((el) => scrollBy(0, el.getBoundingClientRect().bottom + 4 - innerHeight));
    await page.keyboard.press('Tab');
    assert.ok(await focused(allocation), 'Tab does not reach the allocation');
    const [field, above] = await Promise.all([allocation, notes].map((part) => part.boundingBox()));
    assert.ok(field.y + field.height <= above.y, `the field ends at ${field.y + field.height} px, below the top of the messages at ${above.y} px`);

    // a conflict of the box, whose Reload fails, and then a new visit whose read fails
    await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
    await box.click();
    await says(card, 'alert', 'Another tab or client changed the settings.');
    await context.route('**/api/v1/settings', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
    await bot.click();
    const failed = card.getByText(/^The settings could not be read/), reload = card.getByRole('button', { name: 'Reload', exact: true });
    await card.getByText('Not saved. store down', { exact: true }).waitFor();
    await reload.click();
    await shows(card, 'The settings could not be read again. Try Reload again.');
    assert.deepEqual([await failed.count(), await reload.count()], [1, 1]);
    await page.getByRole('link', { name: 'Runs', exact: true }).click();
    await page.waitForURL('**/runs');
    await toBots(page);
    await shows(card, 'The settings could not be read: store down');
    assert.deepEqual([await failed.count(), await reload.count()], [1, 1]);
  }, { ...MANY_BOTS, watchers: MANY.toSpliced(5, 1).join(', ') }, { viewport: { width, height } });
}

await scenario('a pair with a bot is not added again, and a new bot changes no other one', 390, async ({ stack, open, context }) => {
  const costs = costsOf(context);
  const before = await stack.stored();
  const page = await open();
  const sent = patchesOf(page);
  await addBot(page, 'SMOKE/TEST', 'H1');
  await says(cardOf(page), 'alert', 'The SMOKE/TEST H1 paper bot exists already.');
  await ticked(botBox(page, 'SMOKE/TEST H1'), true);
  assert.equal(sent.length, 0);
  assert.deepEqual(await stack.stored(), before);

  await addBot(page, 'SMOKE/TEST', 'M1');
  await says(cardOf(page), 'status', 'Added. The SMOKE/TEST M1 paper bot is off.');
  assert.equal(await cardOf(page).getByText('exists already').count(), 0, 'the old message stays');
  before.settings.bot.bots['SMOKE/TEST|M1'] = { enabled: false };
  assert.deepEqual((await stack.stored()).settings, before.settings, 'the new bot changed another field or bot');
  assert.deepEqual(costs, []);
}, TUNE_SETTINGS);

await scenario('a stale page adds no bot and offers Reload', 390, async ({ stack, open, context }) => {
  const costs = costsOf(context);
  const page = await open();
  await ready(fieldOf(page, 'Instrument'));
  await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
  const before = await stack.stored();
  await addBot(page, 'SMOKE/TEST', 'M5');
  await says(cardOf(page), 'alert', 'Not saved. Another tab or client changed the settings.');
  assert.deepEqual(await stack.stored(), before);
  await cardOf(page).getByRole('button', { name: 'Reload', exact: true }).click();
  await says(cardOf(page), 'status', 'Settings reloaded.');
  await pressed(page, addButton(page)); // the fields keep the pair
  await says(cardOf(page), 'status', 'Added. The SMOKE/TEST M5 paper bot is off.');
  assert.deepEqual((await stack.stored()).settings.bot.bots, { ...before.settings.bot.bots, 'SMOKE/TEST|M5': { enabled: false } });
  assert.deepEqual(costs, []);
}, BOTS_OFF);

await scenario('without the list of instruments no bot is added and the switches still work', 390, async ({ stack, open, context }) => {
  await context.route('**/api/v1/desk', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  const page = await open();
  await says(cardOf(page), 'alert', 'The instruments could not be read. Reload the page to try again.');
  assert.equal(await addButton(page).count(), 0);
  await botBox(page, 'WTICO/USD M5').click();
  await says(cardOf(page), 'status', 'Saved. The WTICO/USD M5 paper bot is on.');
  assert.equal((await stack.stored()).settings.bot.bots['WTICO/USD|M5'].enabled, true);
}, BOTS_OFF);

const paidButton = (page, to) => cardOf(page).getByRole('button', { name: `Switch ${to} paid decisions`, exact: true });
const paidDialog = (page, to) => page.getByRole('dialog', { name: `Switch ${to} paid decisions?`, exact: true });
const sendToken = async (dialog, to, token) => {
  await dialog.getByLabel('Operator token').fill(token);
  await dialog.getByRole('button', { name: `Switch ${to}`, exact: true }).click();
};
const emptyToken = async (dialog) => assert.equal(await dialog.getByLabel('Operator token').inputValue(), '', 'the token is kept');
const UNCONFIRMED = /^The change was not confirmed\. Check the state shown on the card\.$/;

await scenario('a change of the paid decisions hides no change of another client, and an answer without a state is not confirmed', 390, async ({ stack, open, context }) => {
  const page = await open();
  const card = cardOf(page);
  await ready(botBox(page, 'WTICO/USD M5'));
  await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
  await paidButton(page, 'on').click();
  await sendToken(paidDialog(page, 'on'), 'on', 'e2e-o');
  await says(card, 'status', 'Paid decisions are on.');
  const { settings } = await stack.stored();
  await botBox(page, 'WTICO/USD M5').click();
  await says(card, 'alert', /^Not saved\. Another tab or client changed the settings\./);
  for (const to of ['off', 'on', 'off']) {
    await paidButton(page, to).click();
    await sendToken(paidDialog(page, to), to, 'e2e-o');
    await says(card, 'alert', new RegExp(`^Not saved\\. Another tab or client changed the settings\\..* then repeat your change\\. Paid decisions are ${to}\\.$`));
  }
  await card.getByRole('button', { name: 'Reload', exact: true }).waitFor();
  assert.equal(settings.freshBars, 7);
  assert.deepEqual((await stack.stored()).settings, settings);

  await context.route('**/api/v1/operator/bot-model-calls', (route) => route.fulfill({ contentType: 'text/html', body: '<p>proxy</p>' }));
  await paidButton(page, 'on').click();
  await sendToken(paidDialog(page, 'on'), 'on', 'e2e-o');
  await says(paidDialog(page, 'on'), 'alert', UNCONFIRMED);
  await emptyToken(paidDialog(page, 'on'));
  await shows(card, 'Paid decisions: off');
}, BOTS_OFF);

await scenario('a refusal that arrives behind the dialog of the paid decisions stays until the next dialog', 390, async ({ open, context }) => {
  const page = await open();
  const card = cardOf(page);
  await ready(botBox(page, 'BTC/USD M5'));
  const held = Promise.withResolvers();
  await context.route('**/api/v1/settings', async (route) => { await held.promise; await route.fallback(); }, { times: 1 });
  await botBox(page, 'BTC/USD M5').click();
  await says(card, 'status', 'Saving…');
  await paidButton(page, 'on').click();
  held.resolve();
  await sendToken(paidDialog(page, 'on'), 'on', 'e2e-o'); // waits in the page for the answer of the bot save
  await says(card, 'alert', /^Not saved\. Each bot that is on needs its watched pair\. Not watched: BTC\/USD M5\..* Paid decisions are on\.$/);
  await ticked(botBox(page, 'BTC/USD M5'), false);

  await paidButton(page, 'off').click();
  await sendToken(paidDialog(page, 'off'), 'off', 'e2e-o');
  await says(card, 'status', /^Paid decisions are off\.$/);
  await lacks(card, 'Not watched');
}, BOTS_OFF);

await scenario('a Reload that ends while the paid decisions change leaves only the result of the change', 390, async ({ stack, open, context }) => {
  const page = await open();
  const card = cardOf(page);
  const conflict = 'Another tab or client changed the settings.';
  await ready(botBox(page, 'WTICO/USD M5'));
  await stack.call('PATCH', '/settings', { freshBars: 7, baseRevision: (await stack.stored()).revision });
  await botBox(page, 'WTICO/USD M5').click();
  await says(card, 'alert', conflict);

  const held = Promise.withResolvers();
  await context.route('**/api/v1/settings', async (route) => { await held.promise; await route.fallback(); }, { times: 1 });
  await card.getByRole('button', { name: 'Reload', exact: true }).click();
  await paidButton(page, 'on').click();
  await says(card, 'alert', conflict);
  await sendToken(paidDialog(page, 'on'), 'on', 'e2e-o'); // waits in the page for the answer of the read
  held.resolve();
  await says(card, 'status', /^Paid decisions are on\.$/);
  await lacks(card, conflict);
}, BOTS_OFF);

for (const width of [390, 1280]) {
  await scenario('paid decisions change only with the operator token, and the next save needs no Reload', width, async ({ stack, open }) => {
    const paid = async () => (await stack.call('GET', '/health')).botModelCalls;
    const page = await open();
    const card = cardOf(page);
    for (const [to, from, text] of [['on', 'off', /^Each bot .* Calls stop at the daily limit of \$5\. Calls of Alpaca bots stop at 80% of it\.$/], ['off', 'on', /^The bots then make no new decision\. Open positions keep their stop and target\.$/]]) {
      await shows(card, `Paid decisions: ${from}`);
      const dialog = paidDialog(page, to);
      await pressed(page, paidButton(page, to));
      await dialog.getByText(text).waitFor();
      await dialog.getByLabel('Operator token').fill('e2e-o');
      await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
      await pressed(page, paidButton(page, to));
      await emptyToken(dialog);

      const { revision } = await stack.stored();
      await sendToken(dialog, to, 'wrong');
      await says(dialog, 'alert', /^Not changed\. The api did not accept the operator token\.$/);
      await emptyToken(dialog);
      assert.ok(await focused(dialog.getByLabel('Operator token')), 'the token field has no focus');
      assert.deepEqual([await paid(), (await stack.stored()).revision], [from === 'on', revision]);

      await sendToken(dialog, to, 'e2e-o');
      await says(card, 'status', `Paid decisions are ${to}.`);
      await shows(card, `Paid decisions: ${to}`);
      assert.equal(await paid(), to === 'on');
      assert.ok(await focused(paidButton(page, from)), 'the button loses the focus');
      assert.equal(await page.locator('dialog input[type=password]').evaluateAll((all) => all.map((el) => el.value).join('')), '', 'the closed dialog keeps the token');
      await ready(botBox(page, 'WTICO/USD M5'));
      await botBox(page, 'WTICO/USD M5').click();
      await says(card, 'status', `Saved. The WTICO/USD M5 paper bot is ${to}.`);
    }
    await fits(page);
  }, BOTS_OFF);
}

await scenario('a failed change of the paid decisions names its reason, and an old answer replaces no newer state', 390, async ({ stack, open, context }) => {
  let answer;
  await context.route('**/api/v1/operator/bot-model-calls', (route) => answer(route));
  const page = await open();
  const card = cardOf(page);
  await paidButton(page, 'on').click();
  const dialog = paidDialog(page, 'on');
  for (const [status, json] of [[500, { error: 'store down' }], [401, { error: 'log in first', code: 'other' }]]) {
    answer = (route) => route.fulfill({ status, json });
    await sendToken(dialog, 'on', 'e2e-o');
    await says(dialog, 'alert', `Not changed. ${json.error}.`);
    await emptyToken(dialog);
  }

  // the api stores the change, but its answer is lost; the page reads the state again
  const [old, landed] = [Promise.withResolvers(), Promise.withResolvers()];
  const late = async (route) => { const response = await route.fetch({ url: `${stack.url}/health` }); await old.promise; await route.fulfill({ response }); landed.resolve((await response.json()).botModelCalls); };
  answer = async (route) => { await route.fetch({ url: `${stack.url}/operator/bot-model-calls` }); await route.abort(); };
  await context.route('**/api/v1/health', late, { times: 1 });
  await sendToken(dialog, 'on', 'e2e-o');
  await says(dialog, 'alert', UNCONFIRMED);
  answer = (route) => route.fallback();
  await sendToken(dialog, 'on', 'e2e-o');
  await says(card, 'status', 'Paid decisions are on.');
  await paidButton(page, 'off').click();
  await sendToken(paidDialog(page, 'off'), 'off', 'e2e-o');
  await says(card, 'status', 'Paid decisions are off.');
  old.resolve();
  assert.equal(await landed.promise, true, 'the late answer holds the newer state');
  await page.evaluate(() => new Promise((done) => { setTimeout(done, 200); }));
  await shows(card, 'Paid decisions: off');
  await botBox(page, 'WTICO/USD M5').click(); // after the lost answer, the page cannot know who raised the revision
  await says(card, 'alert', 'Not saved. Another tab or client changed the settings.');

  await context.route('**/api/v1/health', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
  await page.reload();
  await says(card, 'alert', 'The state of the paper bots could not be read: store down.');
  await shows(card, 'Paid decisions: state unknown');
  assert.equal(await card.getByRole('button', { name: /paid decisions/ }).count(), 0);
}, BOTS_OFF);

const alpacaOf = (page) => page.getByRole('group', { name: 'Alpaca', exact: true });
const connectDialog = (page) => page.getByRole('dialog', { name: 'Connect this test account?', exact: true });
const removeDialog = (page) => page.getByRole('dialog', { name: 'Disconnect the test account?', exact: true });
const TEST_ACCOUNT = { id: '11111111-2222-3333-4444-555555555555', number: 'TEST12345', status: 'ACTIVE', currency: 'USD', value: '100000.12' };
const [CONNECTED, DISCONNECTED] = [{ connected: true, numberEnd: '2345' }, { connected: false, numberEnd: '' }];
const PLAIN = /^The program reads this account and sends only the test order that you confirm\. The key is stored as plain text in the database and its backups\.$/;
// The prepared answers of the card. state is the answer of the read, and undefined lets it fail. Each key request takes the
// next entry of answers, and one without an entry fails the scenario.
const prepareAlpaca = async (context, state = DISCONNECTED) => {
  const fake = { state, answers: [], sent: [] };
  await context.route('**/api/v1/alpaca', (route) => route.fulfill(fake.state ? { json: fake.state } : { status: 500, json: { error: 'store down' } }));
  await context.route('**/api/v1/operator/alpaca/key', (route) => {
    const request = route.request();
    fake.sent.push([request.method(), request.headers().authorization, request.postDataJSON()]);
    const next = fake.answers.shift();
    return next ? next(route) : route.fallback();
  });
  return fake;
};
const found = (account = TEST_ACCOUNT) => (route) => route.fulfill({ json: { account } });
const refuses = (status, code, error) => (route) => route.fulfill({ status, json: code ? { error, code } : { error } });
// stores as the api does: the change raises the revision of the real store, after `others` changes of another tab
const stores = (stack, fake, state, others = 0) => async (route) => {
  let revision;
  for (let i = 0; i <= others; i++) ({ revision } = await stack.call('PATCH', '/settings', { freshBars: 20 + i + (await stack.stored()).revision, baseRevision: (await stack.stored()).revision }));
  fake.state = state;
  await route.fulfill({ json: { ok: true, revision, changed: ['ALPACA_PAPER_ACCOUNT', 'ALPACA_PAPER_KEY_ID', 'ALPACA_PAPER_SECRET'] } });
};
const fillKey = async (page) => {
  for (const [label, value] of [['Key ID', 'invented-key-id'], ['Secret', 'invented-secret'], ['Operator token', 'invented-token']]) await alpacaOf(page).locator('form').getByLabel(label, { exact: true }).fill(value);
};
const checkKey = async (page) => { await fillKey(page); await alpacaOf(page).getByRole('button', { name: 'Check key', exact: true }).click(); };
const pressIn = (dialog, name) => dialog.getByRole('button', { name, exact: true }).click();
// every password field of the card and its dialogs is empty
const noSecret = async (page) => assert.equal(await page.locator('[role=group][aria-label=Alpaca] input[type=password]').evaluateAll((all) => all.map((el) => el.value).join('')), '', 'a secret or token is kept');
const KEY_BODY = { keyId: 'invented-key-id', secret: 'invented-secret' };

for (const width of [390, 1440]) {
  await scenario('the operator checks a key, confirms the test account and disconnects it', width, async ({ stack, open, context }) => {
    const fake = await prepareAlpaca(context);
    const page = await open('/settings#providers');
    const card = alpacaOf(page);
    await shows(card, 'No test account connected');
    await card.getByText(PLAIN).waitFor();
    assert.equal(await card.locator('[data-copilot]').count(), 0, 'the copilot can fill a field of the card');
    assert.deepEqual(await card.locator('form input').evaluateAll((all) => all.map((el) => [el.type, el.autocomplete])), [['text', 'off'], ['password', 'off'], ['password', 'off']]);

    // neither Cancel nor Escape sends a second request
    for (const leave of [() => pressIn(connectDialog(page), 'Cancel'), () => page.keyboard.press('Escape')]) {
      fake.answers.push(found());
      await checkKey(page);
      await connectDialog(page).waitFor();
      assert.deepEqual(await connectDialog(page).locator('dl > div').allInnerTexts().then((all) => all.map((text) => text.replace(/\s+/g, ' '))),
        ['Number TEST12345', 'Status ACTIVE', 'Currency USD', 'Value 100000.12', `Account ID ${TEST_ACCOUNT.id}`]);
      await leave();
      await connectDialog(page).waitFor({ state: 'hidden' });
      await page.waitForFunction(() => document.activeElement?.type === 'password'); // the close event empties the fields and moves the focus
      await noSecret(page);
      assert.equal(await card.getByLabel('Key ID', { exact: true }).inputValue(), 'invented-key-id');
    }
    const first = ['PUT', 'Bearer invented-token', KEY_BODY];
    assert.deepEqual(fake.sent, [first, first]);

    fake.answers.push(found(), stores(stack, fake, CONNECTED));
    await checkKey(page);
    await pressIn(connectDialog(page), 'Connect');
    await says(card, 'status', 'Saved. The program can now read the test account.');
    await card.getByText('Test account connected, number ends with 2345', { exact: true }).waitFor();
    await card.getByText(PLAIN).waitFor();
    assert.equal(await card.locator('form').count(), 0, 'the form stays after the connection');
    assert.equal(await connectDialog(page).count(), 0);
    await page.waitForFunction(() => document.activeElement?.textContent === 'Test account connected, number ends with 2345');
    await noSecret(page);
    assert.deepEqual(fake.sent.slice(2), [first, ['PUT', 'Bearer invented-token', { ...KEY_BODY, accountId: TEST_ACCOUNT.id }]]);
    await fits(page);
    // the revision of this tab follows, so the next save on another card works
    await tabNamed(page, 'Notifications').click();
    await gateOf(page).getByRole('checkbox').click();
    await says(gateOf(page), 'status', 'Saved.');

    await tabNamed(page, 'Providers').click();
    await card.getByRole('button', { name: 'Disconnect', exact: true }).click();
    await shows(removeDialog(page), 'Orders and positions stay at Alpaca, and the record stays here. This program no longer watches them.');
    await removeDialog(page).getByLabel('Operator token').fill('invented-token');
    await pressIn(removeDialog(page), 'Cancel');
    await card.getByRole('button', { name: 'Disconnect', exact: true }).click();
    await emptyToken(removeDialog(page));
    assert.equal(fake.sent.length, 4, 'Cancel sent a request');
    fake.answers.push(stores(stack, fake, DISCONNECTED));
    await removeDialog(page).getByLabel('Operator token').fill('invented-token');
    await pressIn(removeDialog(page), 'Disconnect');
    await says(card, 'status', 'Saved. The key is removed.');
    await shows(card, 'No test account connected');
    await noSecret(page);
    assert.deepEqual(fake.sent[4], ['DELETE', 'Bearer invented-token', null]);
    await tabNamed(page, 'Notifications').click();
    await gateOf(page).getByRole('checkbox').click();
    await ticked(gateOf(page).getByRole('checkbox'), true);
    assert.equal(await gateOf(page).getByRole('alert').innerText(), '');
  }, BOTS_OFF);
}

await scenario('a refused Alpaca key names its reason and empties the secret fields', 390, async ({ open, context }) => {
  const fake = await prepareAlpaca(context);
  const page = await open('/settings#providers');
  const card = alpacaOf(page);
  const cases = [
    [refuses(422, 'alpaca_key_refused', 'Alpaca refused the key. Create a key in the test account.'), 'Alpaca refused the key. Create a key in the test account.'],
    [refuses(502, 'alpaca_unreachable', 'Alpaca gave no usable answer. Try again later.'), 'Alpaca gave no usable answer. Try again later.'],
    [refuses(400, 'invalid_setting', 'The key has a wrong form. Copy the key again.'), 'The key has a wrong form. Copy the key again.'],
    [refuses(401, undefined, 'unauthorized'), 'The api did not accept the operator token. The token is wrong, or MS_OPERATOR_TOKEN is not set.'],
  ];
  const changed = 'The key now belongs to another account. Check the key again.';
  for (const [refusal, text] of cases) {
    fake.answers.push(refusal);
    await checkKey(page);
    await says(card, 'alert', text);
    await page.waitForFunction(() => document.activeElement?.type === 'password');
    await noSecret(page);
    assert.equal(await connectDialog(page).count(), 0, 'a refused key opens the dialog');
  }
  for (const [refusal, text] of [...cases, [refuses(409, 'alpaca_account_changed', changed), changed]]) {
    fake.answers.push(found({ id: TEST_ACCOUNT.id, number: '', status: 'PAPER_ONLY', currency: '', value: '' }), refusal);
    await checkKey(page);
    await connectDialog(page).getByText('not given', { exact: true }).nth(2).waitFor(); // number, currency and value
    await pressIn(connectDialog(page), 'Connect');
    await says(card, 'alert', text);
    await connectDialog(page).waitFor({ state: 'hidden' });
    await page.waitForFunction(() => document.activeElement?.type === 'password');
    await noSecret(page);
    await shows(card, 'No test account connected');
  }
  // another tab connected its account first
  fake.answers.push((route) => { fake.state = CONNECTED; return refuses(409, 'alpaca_connected', 'An Alpaca account is connected already. Disconnect first.')(route); });
  await checkKey(page);
  await says(card, 'alert', 'An Alpaca account is connected already. Disconnect first.');
  await card.getByText('Test account connected, number ends with 2345', { exact: true }).waitFor();
  fake.answers.push(refuses(401, undefined, 'unauthorized'));
  await card.getByRole('button', { name: 'Disconnect', exact: true }).click();
  await pressIn(removeDialog(page), 'Disconnect');
  await says(card, 'alert', 'The api did not accept the operator token.');
  await card.getByText('Test account connected, number ends with 2345', { exact: true }).waitFor();
});

await scenario('after a lost answer the card Alpaca shows the stored state', 390, async ({ open, context }) => {
  const LOST = 'The answer was lost. Check the state shown on this card.';
  const fake = await prepareAlpaca(context);
  const page = await open('/settings#providers');
  const card = alpacaOf(page);
  for (const lose of [(route) => route.abort(), (route) => route.fulfill({ contentType: 'text/html', body: '<p>proxy</p>' })]) {
    fake.answers.push(lose);
    await checkKey(page);
    await says(card, 'alert', LOST);
    await shows(card, 'No test account connected');
    await page.waitForFunction(() => document.activeElement?.type === 'password');
    await noSecret(page);
  }
  // the api stores the connection, and only its answer is lost; a number of 4 characters is not shown
  fake.answers.push(found(), (route) => { fake.state = { connected: true, numberEnd: '' }; return route.abort(); });
  await checkKey(page);
  await pressIn(connectDialog(page), 'Connect');
  await says(card, 'alert', LOST);
  await shows(card, 'Test account connected');
  await noSecret(page);

  fake.state = undefined;
  await page.reload();
  await shows(card, 'State unknown. Reload the page to try again.');
  assert.equal(await card.locator('form').count() + await card.getByRole('button', { name: 'Disconnect' }).count(), 0, 'an unknown state offers an action');
});

await scenario('leaving the tab Providers during a check opens no hidden dialog and empties the secret fields', 390, async ({ open, context }) => {
  const fake = await prepareAlpaca(context);
  const page = await open('/settings#providers');
  const card = alpacaOf(page);
  const answer = Promise.withResolvers();
  fake.answers.push(async (route) => { await answer.promise; await found()(route); });
  await checkKey(page);
  await card.getByRole('button', { name: 'Checking…', exact: true }).waitFor();
  await tabNamed(page, 'Theme').click();
  answer.resolve();
  await page.locator('[role=alert]').filter({ hasText: 'Nothing is connected, because you left this tab during the check.' }).waitFor({ state: 'attached' });
  await noSecret(page);
  assert.equal(await page.locator('dialog[open]').count(), 0, 'a hidden dialog is open');
  assert.equal(await page.evaluate(() => !!document.activeElement.closest('[aria-label=Alpaca]')), false, 'the hidden card has the focus');
  await page.getByRole('button', { name: 'Dark', exact: true }).click(); // a modal dialog would block this click
  await page.getByRole('button', { name: 'Dark', exact: true, pressed: true }).waitFor();
  await tabNamed(page, 'Providers').click();
  await says(card, 'alert', 'Enter the secret and the operator token, then check the key again.');
  fake.answers.push(found());
  await checkKey(page);
  await connectDialog(page).waitFor();
});

await scenario('a state read that hangs keeps no secret and no dialog, and ends as unknown', 390, async ({ open, context }) => {
  const fake = await prepareAlpaca(context);
  const page = await open('/settings#providers');
  const card = alpacaOf(page);
  await shows(card, 'No test account connected');
  await context.route('**/api/v1/alpaca', () => {}); // never answers
  fake.answers.push(found(), (route) => route.abort());
  await checkKey(page);
  await pressIn(connectDialog(page), 'Connect');
  await says(card, 'alert', 'The answer was lost.');
  await connectDialog(page).waitFor({ state: 'hidden', timeout: 3000 });
  await noSecret(page);
  await card.getByRole('button', { name: 'Checking…', exact: true }).waitFor(); // the read still runs
  await card.getByText('State unknown. Reload the page to try again.').waitFor({ timeout: 15_000 });
});

await scenario('a change of the Alpaca connection hides no change of another tab', 390, async ({ stack, open, context }) => {
  const fake = await prepareAlpaca(context);
  const page = await open('/settings#providers');
  fake.answers.push(found(), stores(stack, fake, CONNECTED, 1));
  await checkKey(page);
  await pressIn(connectDialog(page), 'Connect');
  await says(alpacaOf(page), 'status', 'Saved.');
  await tabNamed(page, 'Notifications').click();
  await gateOf(page).getByRole('checkbox').click();
  await says(gateOf(page), 'alert', 'Not saved. Another tab or client changed the settings.');
}, BOTS_OFF);

const pricesOf = (page) => page.getByRole('group', { name: 'Alpaca prices', exact: true });
const addFunds = (page) => pricesOf(page).getByRole('button', { name: 'Add first funds', exact: true });
const FUNDS = [['ALP/GLD', 'Gold fund (GLD, Alpaca, one exchange)'], ['ALP/QQQ', 'Nasdaq 100 fund (QQQ, Alpaca, one exchange)'],
  ['ALP/SPY', 'S&P 500 fund (SPY, Alpaca, one exchange)'], ['ALP/USO', 'Oil fund (USO, Alpaca, one exchange)']].map(([symbol, name]) => ({ symbol, name, ticker: symbol.slice(4) }));
const NO_KEY = ['off', 'no_key', 'No Alpaca key is connected.'];
const REFUSED = ['fault', 'key_refused', 'Alpaca refused the key. Connect a new key of the test account.'];
const WORKS = ['ok', null, 'Prices of one exchange (IEX), without delay. One exchange shows only a small part of the trades.'];
const SILENT = ['fault', 'timeout', 'Alpaca gives no usable answer right now. The program tries again within one minute.'];
const ADDED = 'Charts and prices work now. For signal alerts, tick "Signal alerts" on the page of an instrument.';
const NO_SIGNALS = 'This is not available yet for Alpaca instruments. Signal alerts, the chart and the price work.';
const stockOf = (ticker, name = 'Apple Inc. Common Stock') => ({ symbol: `ALP/${ticker.replace('.', '')}`, name: `${name} (${ticker}, Alpaca, one exchange)`, ticker });
// The answers of the search for names.
const named = (matches, loadedAt = new Date().toISOString()) => ({ json: { state: 'ready', matches, loadedAt } });
const noList = (state) => ({ json: { state, matches: [] } });
const COLA = [{ ticker: 'KO', name: 'Coca-Cola Company (The) Common Stock', exchange: 'NYSE' }, { ticker: 'COKE', name: 'Coca-Cola Consolidated, Inc. Common Stock', exchange: 'NASDAQ' }];
const [NAMES_LOAD, NAMES_NONE, NAMES_FAIL] = ['Loading the list of names…', 'No name matches. An exact ticker still works.', 'Names cannot be searched right now. An exact ticker still works.'];

// The prepared answers of the card "Alpaca prices". names answers a search for names, and asked holds its texts. add answers a click, and without it the click stores the funds. sent
// holds the requests for one ticker, and each one takes the next entry of answers, or else the change is stored.
const prepareSources = async (context, [state, reason]) => {
  const fake = { state, reason, instruments: [], clicks: 0, add: undefined, sent: [], answers: [], names: () => named([]), asked: [] };
  const change = (route, asset) => {
    if (!asset) return route.fulfill({ json: { ok: true, instruments: fake.instruments } });
    return route.fulfill({ json: { asset } });
  };
  await context.route('**/api/v1/sources/alpaca/instruments', (route) => {
    const { ticker, confirm } = route.request().postDataJSON();
    fake.sent.push(['POST', ticker, !!confirm]);
    const own = fake.answers.shift();
    if (own) return own(route);
    if (confirm) fake.instruments = [...fake.instruments, stockOf(ticker)];
    return change(route, confirm ? undefined : { ticker: ticker.trim().toUpperCase(), name: 'Apple Inc. Common Stock', exchange: 'NASDAQ' });
  });
  await context.route('**/api/v1/sources/alpaca/instruments/*', (route) => {
    const ticker = decodeURIComponent(new URL(route.request().url()).pathname.split('/').at(-1));
    fake.sent.push([route.request().method(), ticker]);
    const own = fake.answers.shift();
    if (own) return own(route);
    fake.instruments = fake.instruments.filter((m) => m.ticker !== ticker);
    return change(route);
  });
  await context.route('**/api/v1/sources', (route) => route.fulfill(fake.down ? { status: 500, json: { error: 'store down' } }
    : { json: { sources: [{ id: 'alpaca', name: 'Alpaca, one exchange', state: fake.state, reason: fake.reason, since: null, delay: 0, instruments: fake.instruments }] } }));
  await context.route('**/api/v1/sources/alpaca/names?*', async (route) => {
    const text = new URL(route.request().url()).searchParams.get('q');
    fake.asked.push({ text, at: Date.now() });
    return route.fulfill(await fake.names(text));
  });
  await context.route('**/api/v1/sources/alpaca/first-instruments', (route) => {
    fake.clicks++;
    if (fake.add) return fake.add(route);
    fake.instruments = FUNDS;
    return route.fulfill({ json: { ok: true, instruments: FUNDS } });
  });
  return fake;
};

await scenario('the card Alpaca prices names each state and follows a change of the key', 390, async ({ stack, open, context }) => {
  const key = await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, NO_KEY);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  for (const [state, reason, text] of [NO_KEY, REFUSED, SILENT, WORKS]) {
    Object.assign(fake, { state, reason });
    await page.reload();
    await shows(card, text);
    assert.equal(await addFunds(page).count(), state === 'ok' ? 1 : 0, `the button in the state ${state}`);
  }
  assert.equal(await card.getByRole('link').count(), 0, 'links to funds that nobody added');
  // no reload from here on
  await page.evaluate(() => { window.kept = true; });
  key.answers.push(stores(stack, key, DISCONNECTED));
  await alpacaOf(page).getByRole('button', { name: 'Disconnect', exact: true }).click();
  [fake.state, fake.reason] = NO_KEY;
  await pressIn(removeDialog(page), 'Disconnect');
  await shows(card, NO_KEY[2]);
  [fake.state, fake.reason] = WORKS;
  key.answers.push(found(), stores(stack, key, CONNECTED));
  await checkKey(page);
  await pressIn(connectDialog(page), 'Connect');
  await shows(card, WORKS[2]);
  assert.equal(await page.evaluate(() => window.kept), true, 'the page was loaded again');
  assert.equal(fake.clicks, 0, 'funds were added without a click');
  // a failed read during a fault does not end the reads
  [fake.state, fake.reason] = SILENT;
  await page.clock.install();
  await page.reload();
  await shows(card, SILENT[2]);
  fake.down = true;
  await page.clock.fastForward(31_000); // jumps over the 30 s interval
  await shows(card, 'State unknown. The page tries again every 30 seconds.');
  Object.assign(fake, { down: false, state: WORKS[0], reason: WORKS[1] });
  await page.clock.fastForward(31_000);
  await shows(card, WORKS[2]);
}, BOTS_OFF);

await scenario('one click adds the four funds, and the button goes away while the links stay', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  const links = () => card.getByRole('link').evaluateAll((all) => all.map((a) => [a.textContent, a.getAttribute('href')]));
  const want = FUNDS.map(({ symbol, name }) => [name, `/instruments/${symbol.toLowerCase().replace('/', '-')}`]);
  await addFunds(page).waitFor();
  assert.deepEqual(await links(), []);
  await addFunds(page).press('Enter');
  const allThere = async () => {
    await says(card, 'status', ADDED);
    assert.deepEqual(await links(), want);
    assert.equal(await addFunds(page).count(), 0, 'the button stays with all four funds');
  };
  await allThere();
  assert.ok(await focused(card.getByText(WORKS[2], { exact: true })), 'the focus is lost with the button');
  await page.reload();
  await allThere();
  assert.equal(fake.clicks, 1);

  // a part of the four keeps the button
  want.length = 3;
  fake.instruments = FUNDS.slice(0, 3);
  await page.clock.install();
  await page.reload();
  await addFunds(page).waitFor();
  assert.deepEqual(await links(), want);
  const later = 'Alpaca gives no usable answer right now. Try again later.';
  fake.add = (route) => { [fake.state, fake.reason] = SILENT; return refuses(409, 'source_not_working', later)(route); };
  await addFunds(page).click();
  await says(card, 'alert', `Not added. ${later}`);
  await shows(card, SILENT[2]);
  assert.equal(await addFunds(page).count(), 0, 'the button stays while the source does not work');
  assert.deepEqual(await links(), want, 'the links go away with a fault');
  // the refusal goes away when the source works again
  [fake.state, fake.reason] = WORKS;
  await page.clock.fastForward(31_000); // jumps over the 30 s interval
  await addFunds(page).waitFor();
  assert.equal(await card.getByRole('alert').textContent(), '', 'an old refusal stands beside a working source');
});

await scenario('after a lost answer to the click the card shows the added funds and does not deny them', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  for (const lose of [(route) => route.abort(), refuses(500, undefined, 'internal error')]) {
    fake.instruments = [];
    fake.add = (route) => { fake.instruments = FUNDS; return lose(route); };
    await page.reload();
    await addFunds(page).click();
    await says(card, 'status', ADDED);
    assert.equal(await card.getByRole('link').count(), 4);
    assert.equal(await card.getByRole('alert').textContent(), 'The answer was lost. Check the state shown on this card.');
  }
});

const ON_ITS_PAGE = 'To add an Alpaca instrument, open it on the Desk and tick "Signal alerts".';
await scenario('the table of the signal alerts holds a fund or a stock only while it is watched, and its bot is switched on in M5 but not in M1', 390, async ({ stack, open }) => {
  const page = await open('/alerts');
  await ready(pairBox(page, 'SMOKE/TEST M5')); // not watched, so its row comes from the list of all instruments
  await lacks(watchersOf(page), ON_ITS_PAGE);
  for (const { ticker } of FUNDS) stack.addAlpaca(ticker, 'etf');
  for (let i = 0; i < 16; i++) stack.addAlpaca(`T${i}`, 'stock');
  const rows = () => watchersOf(page).getByRole('row').filter({ hasText: 'ALP/' }).locator('td:first-child').allTextContents();
  await page.reload();
  await shows(watchersOf(page), ON_ITS_PAGE);
  await ready(pairBox(page, 'SMOKE/TEST M5'));
  assert.deepEqual(await rows(), [], 'the table offers an Alpaca instrument');
  const columns = () => watchersOf(page).getByRole('columnheader').allTextContents();
  assert.deepEqual(await columns(), ['Instrument', 'M1', 'M5', 'M15', 'H1']);

  stack.watch('ALP/SPY|M5, ALP/T3|M30');
  await page.reload();
  await ticked(pairBox(page, 'ALP/T3 M30'), true);
  assert.deepEqual(await rows(), ['ALP/SPY', 'ALP/T3']);
  assert.deepEqual(await columns(), ['Instrument', 'M1', 'M5', 'M15', 'M30', 'H1']);
  for (const [symbol, m30, h1] of [['ALP/SPY', 1, 0], ['ALP/T3', 1, 0], ['SMOKE/TEST', 0, 1]]) {
    assert.deepEqual([await pairBox(page, `${symbol} M30`).count(), await pairBox(page, `${symbol} H1`).count()], [m30, h1], `the boxes of ${symbol} for M30 and H1`);
  }
  for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
    await page.setViewportSize({ width, height });
    await pairBox(page, 'ALP/SPY M5').scrollIntoViewIfNeeded();
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await fits(page);
      assert.equal(await watchersOf(page).locator('.scroll').evaluate((el) => el.scrollWidth <= el.clientWidth), true, `the table scrolls sideways at ${width} px`);
      await page.screenshot({ path: join(OUT, `settings-alpaca-table-${width}-${colorScheme}.png`) });
    }
  }
  await page.setViewportSize({ width: 390, height: 900 });
  stack.watch('ALP/SPY|M1');
  for (const pair of ['ALP/SPY|M5', 'ALP/SPY|M1']) stack.enableBot(pair); // only an older store can hold the bot in M1
  await page.goto(BASE + '/bots');
  const bot = botBox(page, 'ALP/SPY M5'), old = botBox(page, 'ALP/SPY M1');
  for (const box of [bot, old]) {
    await ticked(box, true);
    await box.click();
    await says(cardOf(page), 'status', 'paper bot is off.');
  }
  await bot.click();
  await says(cardOf(page), 'status', 'Saved. The ALP/SPY M5 paper bot is on.');
  await old.click();
  await says(cardOf(page), 'alert', 'Not saved. This pair cannot have a paper bot. For an Alpaca instrument, choose M5, M15 or M30, or choose another instrument.');
  await ticked(old, false);
  await bot.click();
  await says(cardOf(page), 'status', 'Saved. The ALP/SPY M5 paper bot is off.');
  const { bots } = (await stack.stored()).settings.bot;
  assert.deepEqual([bots['ALP/SPY|M5'].enabled, bots['ALP/SPY|M1'].enabled], [false, false]);

  await page.goto(BASE + '/alerts');
  await ticked(pairBox(page, 'ALP/SPY M5'), true);
  for (const pair of ['ALP/SPY M1', 'ALP/SPY M5', 'ALP/T3 M30']) {
    await pairBox(page, pair).click();
    await says(watchersOf(page), 'status', `Signal alerts for ${pair} are off.`);
  }
  assert.equal((await stack.stored()).settings.watchers, BOTS_OFF.watchers);
  await fits(page);

  await toBots(page);
  await ticked(bot, false);
  await ticked(signalsBox(page, 'ALP/SPY M5'), false);
  assert.equal(await signalsBox(page, 'ALP/SPY M1').count(), 0, 'the row of the bot in M1 offers signals');
  stack.watch('ALP/SPY|M1');
  await page.reload();
  await ticked(signalsBox(page, 'ALP/SPY M1'), true);
  await pressed(page, signalsBox(page, 'ALP/SPY M1'));
  await says(cardOf(page), 'status', 'Signal alerts for ALP/SPY M1 are off.');
  assert.equal(await signalsBox(page, 'ALP/SPY M1').count(), 0, 'the box stays after the end of the watch');
  await cardOf(page).and(page.locator(':focus')).waitFor(); // the focus is not lost with the box
  assert.equal((await stack.stored()).settings.watchers, BOTS_OFF.watchers);
}, BOTS_OFF);

for (const [width, height] of [[390, 844], [844, 340]]) {
  await scenario(`"Add bot" and the strategy wizard find a fund, a stock and an instrument of OANDA at a height of ${height} px`, width, async ({ stack, open, context }) => {
    const COST = (share) => `The cost of a trade is an assumption: ${share}% of the price, at least 0.01 dollars. A stock with few trades can cost more.`;
    const SPY = 'SPY, S&P 500 fund', AAPL = 'AAPL, Apple', GOLD = 'Gold, XAU/USD';
    stack.addAlpaca('SPY', 'etf', FUNDS[2].name);
    stack.addAlpaca('AAPL', 'stock', stockOf('AAPL').name);
    stack.strategies([['Flips', 1, 0]]);
    await context.route('**/api/v1/desk', async (route) => { // with an instrument of a source that has no bots
      const body = await (await fetch(`${stack.url}/desk`)).json();
      await route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ...body, instruments: [...body.instruments, { ...body.instruments[0], symbol: 'MAS/AAPL', slug: 'mas-aapl', name: 'Apple (AAPL, Massive)', market: 'stocks' }] } });
    });
    const page = await open();
    const card = cardOf(page), box = fieldOf(page, 'Instrument'), options = foundIn(page), sent = patchesOf(page);
    const frames = () => fieldOf(page, 'Timeframe').locator('option').allInnerTexts();
    const before = Object.keys((await stack.stored()).settings.bot.bots).length;
    const added = async (pair) => { await pressed(page, addButton(page)); await says(card, 'status', `Added. The ${pair} paper bot is off.`); };
    const listFits = async (region) => {
      await fits(page);
      const list = region.getByRole('listbox', { name: 'Instruments', exact: true });
      for (const part of [box, list]) await inView(part);
      assert.ok((await list.boundingBox()).height < height / 2, 'the list is higher than half of the screen');
    };
    await ready(box);
    await box.click();
    assert.deepEqual([await options.count(), await box.getAttribute('aria-expanded')], [0, 'false'], 'a list shows before a text is typed');

    // the fund with the keyboard alone
    await page.keyboard.type('spy');
    await options.filter({ hasText: SPY }).waitFor();
    await listFits(card);
    await pressed(page, addButton(page));
    assert.equal(await box.evaluate((el) => el.validationMessage), 'Choose an instrument from the list.');
    assert.equal(sent.length, 0, 'a text without a choice adds a bot');
    await box.focus();
    await page.keyboard.press('ArrowDown');
    assert.equal(await box.evaluate((el) => el.ariaActiveDescendantElement?.textContent), SPY);
    assert.equal(await options.and(page.locator('[aria-selected=true]')).innerText(), SPY);
    await page.keyboard.press('Enter');
    assert.deepEqual([await box.inputValue(), await options.count(), await focused(box)], [SPY, 0, true]);
    assert.deepEqual(await frames(), ['M5', 'M15', 'M30']);
    await fieldOf(page, 'Timeframe').selectOption('M30');
    await added('ALP/SPY M30');

    // the stock with a tap; the typed text replaces the last choice, and the timeframe stays
    await box.click();
    await page.keyboard.type('apple');
    await options.first().waitFor();
    assert.deepEqual(await options.allInnerTexts(), [AAPL], 'an instrument without bots is offered');
    await options.click();
    assert.ok(await focused(box), 'the tap takes the focus away');
    assert.equal(await fieldOf(page, 'Timeframe').inputValue(), 'M30');
    await added('ALP/AAPL M30');

    // Enter directly after the text takes the first match, and M30 is not offered for OANDA
    await box.fill('xau');
    await box.press('Enter');
    await page.waitForFunction((want) => document.activeElement.value === want, GOLD);
    assert.deepEqual([await frames(), await fieldOf(page, 'Timeframe').inputValue()], [['M1', 'M5', 'M15', 'H1'], 'M5']);
    await added('XAU/USD M5');

    for (const [pair, share] of [['ALP/SPY M30', '0.03'], ['ALP/AAPL M30', '0.1']]) await shows(card.locator('.bot-fields').filter({ has: page.getByLabel(`${pair} strategy`, { exact: true }) }), COST(share));
    assert.equal(await card.getByText(/The cost of a trade/).count(), 2, 'the row of another bot names a cost');
    assert.equal(Object.keys((await stack.stored()).settings.bot.bots).length, before + 3);
    await strategyOf(page, 'ALP/AAPL M30').selectOption('Flips');
    await says(card, 'status', 'uses the strategy Flips.');
    await signalsBox(page, 'ALP/AAPL M30').click();
    await says(card, 'status', 'Saved. Signal alerts for ALP/AAPL M30 are on.');
    await botBox(page, 'ALP/AAPL M30').click();
    await says(card, 'status', 'Saved. The ALP/AAPL M30 paper bot is on.');

    // without the search of the api, the matches by symbol and name stay
    await context.route('**/api/v1/search?*', (route) => route.fulfill({ status: 500, json: { error: 'store down' } }));
    await box.fill('apple');
    await says(card, 'status', '1 match. Other words could not be searched.');
    assert.deepEqual(await options.allInnerTexts(), [AAPL]);
    await box.fill('qqqq');
    await says(card, 'status', 'No instrument matches. Add a US stock or fund in Settings, tab Providers. Other words could not be searched.');
    await box.press('Escape');
    assert.deepEqual([await box.inputValue(), await options.count()], ['', 0]);
    await context.unroute('**/api/v1/search?*');

    // Enter waits for the api, and the end of the wait takes no focus back from the next field
    await context.route('**/api/v1/search?*', () => {}); // no answer, so the wait ends after 2 s
    await box.fill('xau');
    await box.press('Enter');
    await fieldOf(page, 'Timeframe').focus();
    await says(card, 'status', '1 match. Other words could not be searched.');
    assert.deepEqual([await box.inputValue(), await focused(fieldOf(page, 'Timeframe'))], ['xau', true]);
    await context.unroute('**/api/v1/search?*');

    await page.goto(`${BASE}/strategies`);
    const wizard = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'New strategy', exact: true }) });
    const buttons = wizard.locator('.field').filter({ hasText: /^Timeframe/ }).getByRole('button'), field = wizard.getByRole('combobox', { name: 'Instrument', exact: true });
    const button = (name) => wizard.getByRole('button', { name, exact: true });
    const find = async (text, want) => { await field.fill(text); await wizard.getByRole('option', { name: want, exact: true }).click(); };
    const toReview = async () => { for (let i = 0; i < 4; i++) await button('Next').click(); };
    await page.getByRole('button', { name: 'New strategy', exact: true }).click();
    await ready(field);
    await wizard.getByRole('textbox', { name: 'Name', exact: true }).fill('Apple flips');
    await find('xau', GOLD);
    assert.deepEqual(await buttons.allInnerTexts(), ['M1', 'M5', 'M15', 'H1']);
    await button('H1').click();
    await field.fill('spy');
    await shows(wizard, 'Pick an instrument.');
    await wizard.getByRole('option', { name: SPY, exact: true }).waitFor();
    await fits(page);
    for (const part of [field, wizard.getByRole('listbox')]) await inView(part);
    for (const [text, want] of [['spy', SPY], ['apple', AAPL]]) {
      await find(text, want);
      assert.deepEqual(await buttons.allInnerTexts(), ['M5', 'M15', 'M30']);
      assert.equal(await buttons.and(page.locator('[aria-pressed=true]')).innerText(), 'M5');
    }
    await toReview();
    await shows(wizard, 'ALP/AAPL has no agents. You can choose this strategy later in the row of a bot on the page Bots.');
    await button('Create strategy').click();
    await page.getByText('Created Apple flips.', { exact: true }).waitFor();
    assert.match((await stack.call('GET', '/strategies/Apple%20flips')).versions[0].prompt, /^Strategy Apple flips for ALP\/AAPL on M5\./);
  }, BOTS_OFF, { viewport: { width, height } });
}

// 60 bars of a session that ended long before the answer
const FUND_BARS = Array.from({ length: 60 }, (_, i) => {
  const open = 500 + Math.sin(i / 6) * 4;
  return { time: new Date(Date.UTC(2026, 11, 29, 16, 5 * i)).toISOString(), open, high: open + 1, low: open - 1, close: open + (i % 3 ? 0.6 : -0.5), volume: 100, complete: true };
});
const FUND_PRICE = { ok: true, instrument: 'ALP/SPY', bid: 501, ask: 501.04, mid: 501.02, prevMid: null, spread: 0.04 };
const FUND_FRAMES = ['M1', 'M5', 'M15', 'M30'];
// The routes of a fund at the address of the seeded instrument, because the console server knows only that address. fund can
// name another instrument with its symbol, name and market.
const prepareFund = async (context, fund) => {
  const at = '**/api/v1/instruments/smoke-test';
  await context.route(`${at}?*`, (route) => {
    const granularity = new URL(route.request().url()).searchParams.get('granularity') ?? 'M5';
    return route.fulfill({ json: {
      symbol: fund.symbol ?? 'ALP/SPY', slug: 'smoke-test', name: fund.name ?? FUNDS[2].name, market: fund.market ?? 'funds', granularity, granularities: FUND_FRAMES.map((g) => ({ granularity: g, candles: 0, last: null })), candles: [], signals: [], trades: [], agents: [],
      botState: { configured: false, enabled: false, halted: false, strategyName: null, strategyRef: null, openPosition: null }, botDecisions: {} } });
  });
  await context.route(at, (route) => route.fallback({ url: `${route.request().url()}?granularity=M5` }));
  await prepareCandles(context, 'smoke-test', fund);
  await context.route(`${at}/news?*`, (route) => route.fulfill({ json: { items: [] } }));
};
// The live and price answers of the funds at the addresses that fit slug. fund.asked holds the asked timeframes, and
// while fund.loading is above 0, a live answer says that the first read goes on.
const prepareCandles = async (context, slug, fund) => {
  fund.asked = [];
  await context.route(`**/api/v1/instruments/${slug}/live?*`, (route) => {
    const granularity = new URL(route.request().url()).searchParams.get('granularity');
    fund.asked.push(granularity);
    if (fund.loading > 0) { fund.loading--; return refuses(503, 'candles_loading', 'the candles of ALP/SPY M5 are still loading')(route); }
    if (granularity === 'H1') return refuses(400, 'no_timeframe', 'the kind etf has no timeframe H1; choose M1, M5, M15 or M30')(route);
    return route.fulfill({ json: { source: 'provider', symbol: 'ALP/SPY', granularity, fetchedAt: '2026-12-30T01:00:00Z', candles: FUND_BARS, supertrend: [], signals: [], quote: { last: FUND_BARS.at(-1).close } } });
  });
  await context.route(`**/api/v1/instruments/${slug}/price`, (route) => route.fulfill(fund.open ? { json: { ...FUND_PRICE, time: new Date().toISOString() } } : { status: 502, json: { error: 'the market is closed', code: 'market_closed', last: { mid: FUND_BARS.at(-1).close, time: '2026-12-29T21:00:00Z' } } }));
};
const prepareDesk = async (context, funds) => {
  await context.route('**/api/v1/desk', (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: {
    realized: 0, trades: 0, wins: 0, instruments: funds.map((fund) => ({ market: 'funds', granularities: [], live: false, stale: false, signals: 0, trades: 0, wins: 0, realized: 0, agents: [], ...fund })) } }));
  // the test api reaches no price provider, so its own health answer names a feed fault as soon as its first sweep ends
  await context.route('**/api/v1/health', (route) => route.fulfill({ json: { ok: true, mode: 'shadow', degraded: [], halted: false, bots: [] } }));
};
const resolution = (page) => page.getByRole('combobox', { name: 'Candle resolution', exact: true });
const showAll = (page) => page.getByRole('button', { name: 'Show all instruments', exact: true }).click();
const NOT_OFFERED = 'Agents, predictions and alert rules are not available yet for this instrument.';

await scenario('the page of a fund offers signal alerts, but no agent and no prediction, and another page offers all three', 1280, async ({ open, context }) => {
  const asked = new Set();
  context.on('request', (r) => { const [, part] = /\/api\/v1\/(predictions|predict|strategies|agents|runs)\b/.exec(r.url()) ?? []; if (part) asked.add(part); });
  const page = await open('/instruments/smoke-test');
  const offers = [page.getByRole('button', { name: 'Predict now', exact: true }), page.getByRole('group', { name: 'Agents', exact: true })];
  for (const offer of [alertsBox(page), ...offers]) await offer.waitFor();
  await lacks(page.locator('main'), NOT_OFFERED);
  assert.deepEqual([...asked].sort(), ['predictions', 'strategies']);

  asked.clear();
  await prepareFund(context, { open: true });
  await page.reload();
  await shows(page.locator('main'), NOT_OFFERED);
  await page.getByTitle(/Clear the box to stop the alerts\. A paper bot that is on or holds a position here keeps working\.$/).waitFor();
  await page.locator('.chart-aside').getByText(/spread 0\.04$/).waitFor();
  await page.waitForLoadState('networkidle').catch(() => {}); // the price polls every 2 s, so a slow machine may never be idle
  await ready(alertsBox(page));
  for (const offer of offers) assert.equal(await offer.count(), 0, `the page of a fund offers ${offer}`);
  assert.deepEqual([...asked], [], 'the page of a fund asks for a part that it does not offer');
}, { ...BOTS_OFF, TYPESAFE_API_KEY: 'invented', predictionEnabled: '1' });

for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the signal alerts of a fund and of a stock are switched on and off on their pages at a height of ${height} px`, width, async ({ stack, open, context }) => {
    const fund = { open: true };
    await prepareFund(context, fund);
    for (const shown of [{}, { ...stockOf('AAPL'), market: 'stocks' }]) {
      Object.assign(fund, shown);
      const symbol = fund.symbol ?? 'ALP/SPY';
      const page = await open('/instruments/smoke-test');
      await page.setViewportSize({ width, height });
      // the tab is older than the removal of the instrument
      await ready(alertsBox(page));
      await alertsBox(page).click();
      await says(alertsOf(page), 'alert', 'Not saved. This Alpaca instrument does not exist or was removed. Add it again in Settings, tab Providers.');
      await ticked(alertsBox(page), false);
      await fits(page);
      stack.addAlpaca(symbol.slice(4), fund.symbol ? 'stock' : 'etf');
      for (const on of [true, false]) {
        await ready(alertsBox(page));
        await alertsBox(page).click();
        await says(alertsOf(page), 'status', `Saved. Signal alerts for ${symbol} M5 are ${on ? 'on' : 'off'}.`);
        await ticked(alertsBox(page), on);
        assert.equal((await stack.stored()).settings.watchers, BOTS_OFF.watchers + (on ? `, ${symbol}|M5` : ''));
        for (const colorScheme of ['light', 'dark']) {
          await page.emulateMedia({ colorScheme });
          await fits(page);
          if (on) await page.screenshot({ path: join(OUT, `settings-alpaca-alerts-${symbol.slice(4)}-${width}-${colorScheme}.png`) });
        }
      }
      await page.close();
    }
    stack.watch(['A', 'B', 'C', 'D', 'E'].flatMap((t) => FUND_FRAMES.map((g) => `ALP/${t}|${g}`)).join(', '));
    const page = await open('/instruments/smoke-test');
    await page.setViewportSize({ width, height });
    await ready(alertsBox(page));
    await alertsBox(page).click();
    await says(alertsOf(page), 'alert', 'Not saved. 20 pairs of Alpaca instruments are watched already, which is the limit. Stop watching another Alpaca pair first.');
    await ticked(alertsBox(page), false);
    await fits(page);
  }, BOTS_OFF);
}

await scenario('the Settings page and the page of a fund show why an alert rule is refused', 390, async ({ stack, open, context }) => {
  const rule = { version: 1, instrument: 'ALP/SPY', timeframe: 'M5', conditions: [{ kind: 'close_beyond', dir: 'below', level: 500, threshold: 0 }], cooldownBars: 5, mode: 'once', expiresAt: new Date(Date.now() + 86400_000).toISOString() };
  // the refusal of the real api
  const answer = await fetch(`${stack.url}/alert-rules`, { method: 'POST', body: JSON.stringify(rule) });
  const { error } = await answer.json();
  assert.equal(answer.status, 400);
  assert.equal(error, NO_SIGNALS);
  await prepareFund(context, { open: true });
  const frames = [{ type: 'turn', id: 'go:message:e2e' }, { type: 'card', id: 'card:e2e', action: 'draft_alert_rule', object: 'ALP/SPY M5', old: null, new: rule, notes: [], watched: false }, { type: 'done', reply: 'The card shows it.' }];
  await context.route('**/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: frames.map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
  await context.route('**/api/v1/chat/confirm', refuses(400, '', error));
  for (const path of ['/settings', '/instruments/smoke-test']) {
    const page = await open(path);
    await page.waitForLoadState('load');
    const copilot = page.getByRole('complementary', { name: 'Copilot', exact: true });
    await page.getByRole('button', { name: 'Copilot', exact: true }).click();
    await copilot.getByRole('textbox', { name: 'Message', exact: true }).fill('Tell me when it closes below 500');
    await copilot.getByRole('button', { name: 'Send', exact: true }).click();
    const card = page.getByRole('form', { name: 'Alert rule draft', exact: true });
    await card.getByRole('button', { name: 'Create', exact: true }).click();
    await shows(card.getByRole('alert'), error);
    await page.close();
  }
}, BOTS_OFF);
const noError = async (page) => assert.deepEqual(await page.locator('main :is(.msg.err, [role=alert])').filter({ hasText: /\S/ }).allInnerTexts(), [], 'the page shows an error');

for (const [width, height] of [[390, 844], [844, 340], [1440, 900]]) {
  await scenario(`the buttons change the timeframe of a fund at a height of ${height} px`, width, async ({ open, context }) => {
    const fund = { open: true };
    await prepareFund(context, fund);
    const page = await open('/instruments/smoke-test');
    await page.setViewportSize({ width, height });
    const frames = page.getByRole('group', { name: 'Granularity', exact: true });
    const charts = async (frame) => {
      await page.getByRole('heading', { name: `Chart · ${frame}`, exact: true }).waitFor();
      await page.locator('.chart-card svg[role=img]').waitFor();
      assert.deepEqual(await frames.getByRole('button').allTextContents(), FUND_FRAMES);
      assert.deepEqual(await frames.locator('[aria-pressed=true]').allTextContents(), [frame]);
    };
    await charts('M5');
    for (const frame of ['M1', 'M15', 'M30', 'M5', 'M15']) {
      fund.asked = [];
      await frames.getByRole('button', { name: frame, exact: true }).click();
      await charts(frame);
      assert.equal(new URL(page.url()).search, `?granularity=${frame}`);
      assert.deepEqual([...new Set(fund.asked)], [frame], 'the page asks for another timeframe');
    }
    await page.reload();
    await charts('M15');
    await noError(page);
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await fits(page);
      await page.screenshot({ path: join(OUT, `settings-fund-timeframes-${width}-${colorScheme}.png`) });
    }
  });

  await scenario(`the page and the tile of a fund look right in an open and a closed market at a height of ${height} px`, width, async ({ open, context }) => {
    const fund = { open: false };
    await prepareFund(context, fund);
    await prepareDesk(context, [{ ...FUNDS[2], slug: 'smoke-test' }]);
    const seen = async (page, part) => {
      await noError(page);
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-fund-${part}-${width}-${colorScheme}.png`) });
      }
    };
    const page = await open('/instruments/smoke-test');
    await page.setViewportSize({ width, height });
    await page.locator('.chart-card svg[role=img]').waitFor();
    await page.locator('.chart-aside').getByText(/^market closed · last candle /).waitFor();
    await page.getByRole('heading', { name: FUNDS[2].name, exact: true }).waitFor();
    await seen(page, 'page-closed');
    fund.open = true;
    await page.locator('.chart-aside').getByText(/spread 0\.04$/).waitFor();
    assert.equal(await page.locator('.chart-aside').getByText('market closed').count(), 0);
    await seen(page, 'page-open');
    if (height === 340) {
      const chart = page.locator('.chart-card svg[role=img]').first();
      await chart.evaluate((el) => el.scrollIntoView({ block: 'center' }));
      await seen(page, 'page-chart');
      const box = await chart.boundingBox();
      assert.ok(box.y >= 0 && box.y + box.height <= height, `the chart does not fit on the screen: ${JSON.stringify(box)}`);
    }

    fund.open = false;
    await page.goto(BASE);
    await showAll(page);
    const tile = page.locator('.tile').filter({ hasText: FUNDS[2].name });
    await shows(tile, 'Market closed');
    await tile.locator('svg[role=img]').waitFor();
    await tile.scrollIntoViewIfNeeded();
    await seen(page, 'tile-closed');
    fund.open = true;
    await shows(tile, '501.02');
    assert.equal(await tile.getByText('Market closed').count(), 0);
    await seen(page, 'tile-open');
  });

  await scenario(`the Desk shows the four funds beside today's markets in an open and a closed market at a height of ${height} px`, width, async ({ open, context }) => {
    const fund = { open: false };
    await prepareCandles(context, 'alp-*', fund);
    const today = [{ symbol: 'WTICO/USD', name: 'WTI oil', market: 'commodity', mid: 59.88 }, { symbol: 'BTC/USD', name: 'Bitcoin', market: 'crypto', mid: 64880.5 }];
    const rows = [...today, ...FUNDS].map((row) => ({ ...row, slug: row.symbol.toLowerCase().replace('/', '-') }));
    for (const { slug, mid } of rows.slice(0, today.length)) {
      const candles = FUND_BARS.map((b) => ({ ...b, ...Object.fromEntries(['open', 'high', 'low', 'close'].map((k) => [k, b[k] * mid / FUND_BARS.at(-1).close])) }));
      await context.route(`**/api/v1/instruments/${slug}/live?*`, (route) => route.fulfill({ json: { candles } }));
      await context.route(`**/api/v1/instruments/${slug}/price`, (route) => route.fulfill({ json: { mid } }));
    }
    await prepareDesk(context, rows);
    const page = await open('/');
    await page.setViewportSize({ width, height });
    await page.getByRole('checkbox', { name: /^Only with a bot or agent/ }).uncheck();
    const count = async (locator, n) => { await locator.nth(n - 1).waitFor(); assert.equal(await locator.count(), n); };
    const pictures = async (part) => {
      for (const { mid } of today) await shows(page.locator('.tile'), String(mid));
      await noError(page);
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-fund-desk-${part}-${width}-${colorScheme}.png`), fullPage: true });
      }
    };
    // only a tile near the screen asks, so each one comes into view and gets its new content before the next one
    const visit = async (fundText, strip) => {
      for (const { name, mid } of rows) {
        const tile = page.locator('.tile').filter({ has: page.getByRole('heading', { name, exact: true }) });
        await tile.scrollIntoViewIfNeeded();
        await shows(tile, mid ? String(mid) : fundText);
        if (mid || strip) await tile.getByRole('img', { name: strip ?? /^H1 candles, last / }).waitFor();
      }
    };
    for (const state of ['closed', 'open']) {
      fund.open = state === 'open';
      await visit(fund.open ? '501.02' : 'Market closed', /^M5 candles, last /);
      await count(page.locator('.tile').getByText(fund.open ? '501.02' : 'Market closed', { exact: true }), 4);
      await count(page.locator('.tile svg[role=img]'), 6);
      await pictures(state);
    }
    await resolution(page).selectOption('H1');
    await visit('This instrument has no H1 candles. M1 to M30 work.');
    await count(page.locator('.tile').getByText('This instrument has no H1 candles. M1 to M30 work.', { exact: true }), 4);
    await count(page.getByRole('img', { name: /^H1 candles, last / }), 2);
    await pictures('h1');
  });
}

await scenario('the tile and the page of a fund wait for the first read and ask again soon', 390, async ({ open, context }) => {
  const fund = { open: true, loading: 2 };
  await prepareFund(context, fund);
  await prepareDesk(context, [{ ...FUNDS[2], slug: 'smoke-test' }]);
  const page = await open('/');
  const first = page.waitForResponse((r) => r.url().includes('/live?'));
  await showAll(page);
  assert.equal((await first).status(), 503);
  const strip = page.getByRole('img', { name: /^M5 candles, last / });
  // the candles come 4 s after the first answer, so at the next price the tile has taken over that answer
  await page.waitForResponse('**/instruments/smoke-test/price');
  await page.getByRole('status', { name: 'Loading M5 candles', exact: true }).waitFor();
  await strip.waitFor(); // within 10 s, and the normal pace is 30 s
  assert.deepEqual(fund.asked, ['M5', 'M5', 'M5']);

  Object.assign(fund, { loading: 2, asked: [] });
  const second = page.waitForResponse((r) => r.url().includes('/live?'));
  await page.goto(`${BASE}/instruments/smoke-test`);
  assert.equal((await second).status(), 503);
  await page.waitForResponse('**/instruments/smoke-test/price');
  await page.getByText('connecting to live data…', { exact: true }).waitFor();
  await lacks(page.locator('main'), 'Live data unavailable');
  await page.locator('.chart-card svg[role=img]').waitFor();
  assert.deepEqual(fund.asked, ['M5', 'M5', 'M5']);
});

await scenario('a tile that was hidden during its first read asks again soon after the return', 390, async ({ open, context }) => {
  const fund = { open: true, loading: Infinity };
  await prepareFund(context, fund);
  await prepareDesk(context, [{ ...FUNDS[2], slug: 'smoke-test' }]);
  const page = await context.newPage();
  await page.clock.install();
  await page.goto(BASE);
  const first = page.waitForResponse((r) => r.url().includes('/live?'));
  await showAll(page);
  assert.equal((await first).status(), 503);
  await page.evaluate(() => Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' }));
  await page.clock.fastForward(2_100); // the retry falls into the hidden time
  const asked = fund.asked.length;
  await page.clock.fastForward(2_100);
  assert.equal(fund.asked.length, asked, 'a hidden tile asks');
  fund.loading = 0;
  await page.evaluate(() => { delete document.visibilityState; });
  await page.getByRole('img', { name: /^M5 candles, last / }).waitFor(); // within 10 s, and the normal pace is 30 s
});

const tickerField = (page) => pricesOf(page).getByRole('textbox', { name: 'Ticker or company name', exact: true });
const matchesOf = (page) => pricesOf(page).getByRole('list', { name: 'Matches', exact: true }).getByRole('button');
const addDialog = (page) => page.getByRole('dialog', { name: 'Add this instrument?', exact: true });
const leaveDialog = (page) => page.getByRole('dialog', { name: 'Remove this instrument?', exact: true });
const removeOf = (page, ticker) => pricesOf(page).getByRole('button', { name: `Remove ${ticker}`, exact: true });
const favourites = (page) => page.evaluate(() => localStorage.getItem('ms-desk-favs'));
const findTicker = async (page, ticker) => { await tickerField(page).fill(ticker); await tickerField(page).press('Enter'); };
// the part of the page that has the focus is on the screen with its focus ring of 4 px
const focusShows = async (locator) => {
  await locator.and(locator.page().locator(':focus')).waitFor();
  assert.ok(await locator.evaluate((el) => { const r = el.getBoundingClientRect(); return r.top >= 4 && r.bottom + 4 <= innerHeight; }), 'the focus is outside the screen');
};

await scenario('a stock is added by its ticker with the keyboard, shows on the Desk with default filters, and is removed again', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  await prepareCandles(context, 'alp-*', { open: true });
  const desk = async () => {
    await prepareDesk(context, fake.instruments.map((m) => ({ ...m, market: 'stocks', slug: m.symbol.toLowerCase().replace('/', '-') })));
    const page = await open('/');
    await page.getByRole('checkbox', { name: /^Only with a bot or agent/, checked: true }).waitFor();
    return page;
  };
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  await page.evaluate(() => localStorage.setItem('ms-desk-favs', '["WTICO/USD"]'));
  await tickerField(page).press('Enter');
  assert.deepEqual(fake.sent, [], 'an empty field sends a request');

  await findTicker(page, 'aapl');
  await addDialog(page).waitFor();
  assert.deepEqual(await addDialog(page).locator('dd').allTextContents(), ['AAPL', 'Apple Inc. Common Stock', 'NASDAQ']);
  await page.keyboard.press('Escape');
  await focusShows(tickerField(page));
  assert.deepEqual([fake.sent, fake.instruments, await favourites(page)], [[['POST', 'aapl', false]], [], '["WTICO/USD"]'], 'something is stored before the confirmation');

  await tickerField(page).press('Enter');
  await addDialog(page).getByRole('button', { name: 'Add', exact: true }).press('Enter');
  await says(card, 'status', 'AAPL is added. The Desk shows it with your favourites.');
  await focusShows(tickerField(page));
  assert.equal(await tickerField(page).inputValue(), '');
  assert.deepEqual(fake.sent.slice(1), [['POST', 'aapl', false], ['POST', 'AAPL', true]]);
  assert.equal(await card.getByRole('link', { name: stockOf('AAPL').name, exact: true }).getAttribute('href'), '/instruments/alp-aapl');
  assert.equal(await favourites(page), '["WTICO/USD","ALP/AAPL"]');
  const shown = await desk();
  await shown.getByRole('region', { name: 'Favourites', exact: true }).getByText(stockOf('AAPL').name, { exact: true }).waitFor();
  await shown.close();

  await findTicker(page, 'BRK.B');
  await pressIn(addDialog(page), 'Add');
  await says(card, 'status', 'BRK.B is added.');
  assert.equal(await favourites(page), '["WTICO/USD","ALP/AAPL","ALP/BRKB"]');
  fake.sent = [];
  await removeOf(page, 'BRK.B').press('Enter');
  await leaveDialog(page).getByText(`${stockOf('BRK.B').name}: its page, its chart and its price go away.`).waitFor();
  await page.keyboard.press('Escape');
  await focusShows(removeOf(page, 'BRK.B'));
  assert.deepEqual(fake.sent, [], 'a removal without its confirmation');
  await removeOf(page, 'BRK.B').press('Enter');
  await leaveDialog(page).getByRole('button', { name: 'Remove', exact: true }).press('Enter');
  await says(card, 'status', 'BRK.B is removed.');
  const state = card.getByText(WORKS[2], { exact: true });
  await focusShows(state);
  const ring = (locator) => locator.evaluate((el) => { const { outlineStyle, outlineWidth, outlineOffset, outlineColor } = getComputedStyle(el); return [outlineStyle, outlineWidth, outlineOffset, outlineColor]; });
  const stateRing = await ring(state);
  assert.deepEqual(stateRing.slice(0, 3), ['solid', '2px', '2px'], 'the focus ring of the state');
  await tickerField(page).focus();
  assert.deepEqual(stateRing, await ring(tickerField(page)), 'the focus ring of the state differs from the one of the field');
  assert.deepEqual(fake.sent, [['DELETE', 'BRK.B']]);
  assert.equal(await removeOf(page, 'BRK.B').count(), 0);
  assert.equal(await favourites(page), '["WTICO/USD","ALP/AAPL"]');
}, BOTS_OFF);

await scenario('the card names the way to a new market when the browser stores no favourite', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  await prepareSources(context, WORKS);
  await context.addInitScript(() => { Storage.prototype.setItem = () => { throw new DOMException('full', 'QuotaExceededError'); }; });
  const page = await open('/settings#providers');
  await findTicker(page, 'AAPL');
  await pressIn(addDialog(page), 'Add');
  await says(pricesOf(page), 'status', 'AAPL is added. To see it on the Desk, search for its ticker there.');
}, BOTS_OFF);

await scenario('leaving the tab Providers during a ticker search opens no hidden dialog', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  const answer = Promise.withResolvers();
  fake.answers = [async (route) => { await answer.promise; await route.fulfill({ json: { asset: { ticker: 'AAPL', name: 'Apple Inc. Common Stock', exchange: 'NASDAQ' } } }); }];
  await findTicker(page, 'AAPL');
  await card.getByRole('button', { name: 'Searching…', exact: true }).waitFor();
  await tickerField(page).press('X');
  assert.equal(await tickerField(page).inputValue(), 'AAPL', 'the field takes text that the end of the search deletes');
  await tabNamed(page, 'Theme').click();
  answer.resolve();
  const left = 'Not added, because you left this tab during the search. Press "Find" again.';
  await page.locator('[role=alert]').filter({ hasText: left }).waitFor({ state: 'attached' });
  assert.equal(await page.locator('dialog[open]').count(), 0, 'a hidden dialog is open');
  await page.getByRole('button', { name: 'Dark', exact: true }).click(); // a modal dialog would block this click
  await page.getByRole('button', { name: 'Dark', exact: true, pressed: true }).waitFor();
  await tabNamed(page, 'Providers').click();
  await says(card, 'alert', left);
  await findTicker(page, 'AAPL');
  await addDialog(page).waitFor();
}, BOTS_OFF);

await scenario('a refused ticker shows its reason, and a lost answer shows what the api stored', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  const alert = async (text) => { await says(card, 'alert', text); assert.equal(await card.getByRole('alert').textContent(), text); };
  const [unknown, later, limit] = ['Alpaca does not know this ticker. Check the spelling. Some tickers with a dot cannot be added.', 'Alpaca gave no usable answer. Try again later.', 'SPY, QQQ, GLD and USO do not count, and 16 other instruments are added already, which is the limit. Remove one of them first.'];
  fake.answers = [refuses(404, 'unknown_ticker', unknown), refuses(502, 'alpaca_unreachable', later), (route) => route.abort()];
  for (const text of [unknown, later, 'The answer was lost. Press "Find" again.']) {
    await findTicker(page, 'ZZZZZ');
    await alert(`Not added. ${text}`);
    assert.equal(await addDialog(page).count(), 0);
    await focusShows(tickerField(page));
  }
  await findTicker(page, 'AAPL');
  await addDialog(page).waitFor();
  fake.answers = [refuses(409, 'instrument_limit', limit)];
  await pressIn(addDialog(page), 'Add');
  await alert(`Not added. ${limit}`);
  assert.equal(await favourites(page), null);

  // the api stored the change, but its answer never came
  await findTicker(page, 'AAPL');
  await addDialog(page).waitFor();
  fake.answers = [(route) => { fake.instruments = [stockOf('AAPL')]; return route.abort(); }];
  await pressIn(addDialog(page), 'Add');
  await says(card, 'status', 'AAPL is added.');
  assert.equal(await favourites(page), '["ALP/AAPL"]');
  // here the request itself was lost
  const lost = 'The answer was lost. Check the state shown on this card.';
  fake.answers = [(route) => route.abort()];
  await removeOf(page, 'AAPL').click();
  await pressIn(leaveDialog(page), 'Remove');
  await alert(lost);
  await focusShows(card.getByText(WORKS[2], { exact: true }));
  assert.equal(await favourites(page), '["ALP/AAPL"]');
  fake.answers = [(route) => { fake.instruments = []; return refuses(500, undefined, 'internal error')(route); }];
  await removeOf(page, 'AAPL').click();
  await pressIn(leaveDialog(page), 'Remove');
  await says(card, 'status', 'AAPL is removed.');
  assert.equal(await favourites(page), '[]');
  // the api answered the change, and only the next read of the list fails
  await findTicker(page, 'BRK.B');
  await addDialog(page).waitFor();
  fake.answers = [(route) => { fake.down = true; return route.fulfill({ json: { ok: true, instruments: [stockOf('BRK.B')] } }); }];
  await pressIn(addDialog(page), 'Add');
  await says(card, 'status', 'BRK.B is added. The Desk shows it with your favourites.');
  assert.equal(await favourites(page), '["ALP/BRKB"]');
}, BOTS_OFF);

await scenario('the button for the first funds stays beside four stocks, and the list shows in each state', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const stocks = ['AAPL', 'BRK.B', 'F', 'T'].map((ticker) => stockOf(ticker));
  fake.instruments = stocks;
  const page = await open('/settings#providers');
  for (const [state, reason, text] of [NO_KEY, REFUSED, SILENT, WORKS]) {
    Object.assign(fake, { state, reason });
    await page.reload();
    await shows(pricesOf(page), text);
    const works = state === 'ok' ? 1 : 0;
    assert.deepEqual([await addFunds(page).count(), await tickerField(page).count(), await pricesOf(page).getByRole('link').count(), await pricesOf(page).getByRole('button', { name: /^Remove / }).count()], [works, works, 4, 4], `the card in the state ${reason}`);
  }
  // a stock can be removed during a fault
  Object.assign(fake, { state: SILENT[0], reason: SILENT[1] });
  await page.reload();
  await removeOf(page, 'T').click();
  await pressIn(leaveDialog(page), 'Remove');
  await says(pricesOf(page), 'status', 'T is removed.');
  Object.assign(fake, { state: 'ok', reason: null, instruments: [...stocks, ...FUNDS] });
  await page.reload();
  await shows(pricesOf(page), WORKS[2]);
  assert.equal(await addFunds(page).count(), 0, 'the button stays with all four funds');
  fake.down = true;
  await page.reload();
  await shows(pricesOf(page), 'State unknown. The page tries again every 30 seconds.');
  assert.equal(await pricesOf(page).getByRole('link').count(), 0);
}, BOTS_OFF);

const IN_USE = 'This instrument cannot be removed now. ALP/BRKB, Paper bot M5: Switch the bot off.';
for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the ticker field, the list and both dialogs are readable at a height of ${height} px`, width, async ({ open, context }) => {
    await prepareAlpaca(context, CONNECTED);
    const fake = await prepareSources(context, WORKS);
    const long = 'A company name that is as long as the api stores it and that needs more than one line on each phone, with a last word: end';
    fake.instruments = [...FUNDS, stockOf('AAPL'), stockOf('BRK.B', long)];
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const seen = async (part, dialog) => {
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        if (dialog) {
          const box = await dialog.boundingBox();
          assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= width && box.y + box.height <= height, `the dialog stands at ${JSON.stringify(box)}`);
          assert.ok(await dialog.evaluate((el) => el.scrollHeight <= el.clientHeight), 'the dialog scrolls');
        }
        await page.screenshot({ path: join(OUT, `settings-ticker-${part}-${width}-${colorScheme}.png`) });
      }
    };
    await tickerField(page).scrollIntoViewIfNeeded();
    await seen('field');
    await removeOf(page, 'BRK.B').scrollIntoViewIfNeeded();
    await seen('list');
    for (const control of [tickerField(page), removeOf(page, 'BRK.B')]) assert.ok((await control.boundingBox()).height >= 32, 'a control is too low');
    fake.answers = [(route) => route.fulfill({ json: { asset: { ticker: 'ABC.U', name: long, exchange: 'NYSEARCA' } } })];
    await findTicker(page, 'ABC.U');
    await addDialog(page).waitFor();
    await seen('add', addDialog(page));
    await page.keyboard.press('Escape');
    await focusShows(tickerField(page));
    await removeOf(page, 'BRK.B').press('Enter');
    await leaveDialog(page).waitFor();
    const gone = `${stockOf('BRK.B', long).name}: its page, its chart and its price go away. Its signals and candles are deleted. `;
    await shows(leaveDialog(page), `${gone}Decisions and trades stay. You can add it again at any time.`);
    await seen('remove', leaveDialog(page));
    await page.keyboard.press('Escape');
    await focusShows(removeOf(page, 'BRK.B'));
    // each position opens after the last read of the card, and the dialog names it all the same
    const stock = fake.instruments.at(-1);
    for (const [closing, text] of [[[187.2], 'The open paper position closes at 187.20, the last stored price.'], [[187.2, 1188.0625], 'The open paper positions close at 187.20 and 1188.0625, the last stored prices.']]) {
      stock.closing = closing;
      await removeOf(page, 'BRK.B').press('Enter');
      await shows(leaveDialog(page), `${gone}${text} Decisions and trades stay. You can add it again at any time.`);
      await seen(`remove-position-${closing.length}`, leaveDialog(page));
      await page.keyboard.press('Escape');
      await focusShows(removeOf(page, 'BRK.B'));
    }
    delete stock.closing;
    // the button is not on the screen when the click comes
    await removeOf(page, 'BRK.B').evaluate((el) => { el.blur(); scrollTo(0, 0); el.focus(); el.click(); });
    await leaveDialog(page).waitFor();
    await page.keyboard.press('Escape');
    await focusShows(removeOf(page, 'BRK.B'));
    // the result of the last row of the list is on the screen
    fake.answers = [refuses(500, undefined, 'internal error')];
    await removeOf(page, 'BRK.B').press('Enter');
    await pressIn(leaveDialog(page), 'Remove');
    await says(pricesOf(page), 'alert', 'The answer was lost.');
    await focusShows(pricesOf(page).getByText(WORKS[2], { exact: true }));
    const resultShows = async (text) => {
      const result = await pricesOf(page).getByText(text).boundingBox();
      assert.ok(result.y >= 0 && result.y + result.height <= height, `the result stands at ${JSON.stringify(result)}`);
      return result;
    };
    await resultShows('The answer was lost.');
    await seen('result');
    fake.answers = [refuses(409, 'instrument_in_use', IN_USE)];
    await removeOf(page, 'BRK.B').press('Enter');
    await pressIn(leaveDialog(page), 'Remove');
    await says(pricesOf(page), 'alert', `Not removed. ${IN_USE}`);
    await resultShows(IN_USE);
    assert.equal(await removeOf(page, 'BRK.B').count(), 1);
    await seen('in-use');
    // the results of "Find" and "Add" are on the screen, also when the field stands at its lower edge
    const fieldLow = () => tickerField(page).evaluate((el) => el.scrollIntoView({ block: 'end' }));
    const unknown = 'Alpaca does not know this ticker. Check the spelling. Some tickers with a dot cannot be added.';
    fake.answers = [refuses(404, 'unknown_ticker', unknown)];
    await tickerField(page).fill('ZZZZZ');
    await fieldLow();
    await tickerField(page).press('Enter');
    await says(pricesOf(page), 'alert', unknown);
    const refusal = await resultShows(unknown);
    assert.ok(refusal.y < (await pricesOf(page).getByText(ADDED, { exact: true }).boundingBox()).y, 'the refusal stands below the line of the list');
    await seen('refused');
    await findTicker(page, 'F');
    await addDialog(page).waitFor();
    await fieldLow();
    await pressIn(addDialog(page), 'Add');
    await says(pricesOf(page), 'status', 'F is added.');
    await resultShows('F is added.');
    await seen('added');
  });
}

await scenario('a stock is found by its company name, by mouse and by keyboard', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  fake.names = (text) => named(text === 'coca' ? COLA : []);
  const page = await open('/settings#providers');
  const findButton = pricesOf(page).getByRole('button', { name: 'Find', exact: true });
  const before = await findButton.boundingBox();
  await tickerField(page).fill('coca');
  await matchesOf(page).first().waitFor();
  assert.deepEqual(await matchesOf(page).allTextContents(), COLA.map((m) => `${m.ticker} ${m.name} ${m.exchange}`));
  assert.deepEqual(await findButton.boundingBox(), before, 'the matches move the button "Find"');
  await matchesOf(page).first().click();
  await addDialog(page).waitFor();
  assert.deepEqual(await addDialog(page).locator('dd').first().textContent(), 'KO');
  await page.keyboard.press('Escape');
  await focusShows(tickerField(page));
  assert.equal(await tickerField(page).inputValue(), 'KO');
  assert.deepEqual([fake.sent, fake.instruments, await matchesOf(page).count()], [[['POST', 'KO', false]], [], 0], 'something is stored before "Add"');

  await tickerField(page).fill('coca');
  await matchesOf(page).first().waitFor();
  for (const control of [findButton, matchesOf(page).first(), matchesOf(page).nth(1)]) {
    await page.keyboard.press(TAB);
    await focusShows(control);
  }
  await page.keyboard.press('Enter');
  await addDialog(page).getByRole('button', { name: 'Add', exact: true }).press('Enter');
  await says(pricesOf(page), 'status', 'COKE is added.');
  assert.deepEqual(fake.sent.slice(1), [['POST', 'COKE', false], ['POST', 'COKE', true]]);
  assert.equal(await tickerField(page).inputValue(), '');
  assert.equal(await matchesOf(page).count(), 0);

  // a refusal keeps the ticker in the field, so "Find" repeats the step
  await tickerField(page).fill('coca');
  fake.answers = [refuses(502, 'alpaca_unreachable', 'Alpaca gave no usable answer. Try again later.')];
  await matchesOf(page).first().click();
  await says(pricesOf(page), 'alert', 'Not added. Alpaca gave no usable answer. Try again later.');
  await focusShows(tickerField(page));
  await findButton.click();
  await addDialog(page).waitFor();
  assert.deepEqual(fake.sent.at(-1), ['POST', 'KO', false]);
}, BOTS_OFF);

await scenario('the search for names shows each of its states, and asks again only while the list loads', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  const quiet = async (why) => { const n = fake.asked.length; await delay(1300); assert.equal(fake.asked.length, n, why); };
  const asks = async (n) => { for (let i = 0; fake.asked.length < n; i++) { assert.ok(i < 100, `only ${fake.asked.length} of ${n} requests`); await delay(100); } };
  await tickerField(page).fill('c');
  await quiet('one character asks');

  fake.names = () => noList('loading');
  await tickerField(page).fill('coca');
  await shows(card, NAMES_LOAD);
  await asks(3);
  for (const [i, { text, at }] of fake.asked.entries()) assert.ok(text === 'coca' && (!i || at - fake.asked[i - 1].at >= 950), `the requests ${JSON.stringify(fake.asked)}`);
  await tickerField(page).fill('');
  await card.getByText(NAMES_LOAD).waitFor({ state: 'detached' });
  await quiet('an empty field asks');
  await tickerField(page).fill('coca');
  await shows(card, NAMES_LOAD);
  await tabNamed(page, 'Theme').click();
  await delay(300); // for a request that is under way
  await quiet('a hidden tab asks');
  fake.names = () => named(COLA);
  await tabNamed(page, 'Providers').click();
  await matchesOf(page).nth(1).waitFor();
  await quiet('a loaded list asks again');
  await lacks(card, 'Names from');

  const old = named(COLA, '2026-12-30T12:00:00.123456789Z');
  for (const [text, answer, line, matches] of [['zzzz', named([]), NAMES_NONE, 0], ['coca', noList('failed'), NAMES_FAIL, 0], ['coca c', { status: 500, json: { error: 'internal error' } }, NAMES_FAIL, 0],
    ['coca co', { status: 409, json: { error: 'No test account is connected. Connect a test account first.', code: 'alpaca_not_connected' } }, 'No test account is connected. Connect a test account first.', 0],
    ['coca col', old, 'Names from 30 Dec 2026.', 2], ['coca cola', { json: {} }, NAMES_FAIL, 0], ['coca cola x', named([], '2026-12-30T12:00:00Z'), `${NAMES_NONE} Names from 30 Dec 2026.`, 0]]) {
    fake.names = () => answer;
    await tickerField(page).fill(text);
    await shows(card, line);
    assert.equal(await matchesOf(page).count(), matches, line);
  }
  await quiet('a state without a load asks again');

  // the exact ticker works while names cannot be searched
  fake.names = () => noList('failed');
  await tickerField(page).fill('KO');
  await shows(card, NAMES_FAIL);
  await tickerField(page).press('Enter');
  await addDialog(page).waitFor();
  await page.keyboard.press('Escape');

  // the answer for an older text comes last
  const late = Promise.withResolvers();
  fake.names = async (text) => { if (text !== 'coca') return named([{ ticker: 'AAPL', name: 'Apple Inc. Common Stock', exchange: 'NASDAQ' }]); await late.promise; return named(COLA); };
  const n = fake.asked.length;
  await tickerField(page).fill('coca');
  await asks(n + 1);
  await tickerField(page).fill('apple');
  await matchesOf(page).filter({ hasText: 'AAPL' }).waitFor();
  const answered = page.waitForResponse((r) => r.url().endsWith('/names?q=coca'));
  late.resolve();
  await answered;
  await delay(200);
  assert.deepEqual(await matchesOf(page).allTextContents(), ['AAPL Apple Inc. Common Stock NASDAQ']);
}, BOTS_OFF);

for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the matches of a name are readable at a height of ${height} px`, width, async ({ open, context }) => {
    await prepareAlpaca(context, CONNECTED);
    const fake = await prepareSources(context, WORKS);
    fake.instruments = [...FUNDS, stockOf('AAPL')];
    const long = 'A company name that is as long as the api stores it and that needs more than one line on each phone, with a last word: end';
    const eight = [...COLA, { ticker: 'ABCDE.ABC', name: long, exchange: 'NYSEARCA' }, ...['CCEP', 'KOF', 'CCA', 'CCB', 'CCC'].map((ticker) => ({ ticker, name: `Coca-Cola Bottling ${ticker} Common Stock`, exchange: 'NASDAQ' }))];
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    await tickerField(page).waitFor();
    for (const [state, text, answer, line] of [['empty', ''], ['loading', 'coca', noList('loading'), NAMES_LOAD], ['matches', 'coca-cola', named(eight)], ['none', 'zzzz', named([]), NAMES_NONE],
      ['failed', 'coca', noList('failed'), NAMES_FAIL], ['old', 'coca-cola', named(COLA, '2026-12-30T12:00:00Z'), 'Names from 30 Dec 2026.']]) {
      fake.names = () => answer;
      await tickerField(page).fill(text);
      if (line) await shows(pricesOf(page), line);
      if (state === 'matches') await matchesOf(page).nth(7).waitFor();
      await tickerField(page).evaluate((el) => scrollTo(0, el.getBoundingClientRect().top + scrollY - 90)); // below the main menu
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-names-${state}-${width}-${colorScheme}.png`) });
      }
      const field = await tickerField(page).boundingBox();
      for (const match of await matchesOf(page).all()) {
        const box = await match.boundingBox();
        assert.ok(box.y >= field.y + field.height && box.height >= 44 && await match.evaluate((el) => el.scrollWidth <= el.clientWidth), `a match stands at ${JSON.stringify(box)}`);
      }
      if (state !== 'matches') continue;
      await matchesOf(page).nth(7).focus();
      await focusShows(matchesOf(page).nth(7));
      await page.screenshot({ path: join(OUT, `settings-names-focus-${width}-dark.png`) });
    }
  }, BOTS_OFF);
}

await scenario('a removal reads the list first, which can fail or show that the instrument is gone', 390, async ({ open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  fake.instruments = [stockOf('AAPL'), stockOf('F')];
  const page = await open('/settings#providers');
  const card = pricesOf(page);
  await removeOf(page, 'AAPL').waitFor();
  const read = Promise.withResolvers();
  await context.route('**/api/v1/sources', async (route) => { await read.promise; await route.fallback(); }, { times: 1 });
  await removeOf(page, 'AAPL').click();
  await card.getByRole('button', { name: 'Reading… AAPL', exact: true }).waitFor();
  assert.equal(await removeOf(page, 'F').count(), 1, 'another button shows the read');
  assert.equal(await page.locator('dialog[open]').count(), 0, 'the dialog is open before the read ends');
  fake.instruments = [stockOf('F')]; // another tab removes it
  read.resolve();
  await says(card, 'status', 'AAPL is removed already.');
  assert.equal(await page.locator('dialog[open]').count(), 0, 'the dialog of a removed instrument is open');
  await focusShows(card.getByText(WORKS[2], { exact: true }));
  const failRead = async (closing) => {
    Object.assign(fake, { down: false, instruments: [{ ...stockOf('F'), closing }] });
    await page.reload();
    await removeOf(page, 'F').waitFor();
    fake.down = true;
    await removeOf(page, 'F').click();
  };
  await failRead([187.2]);
  await says(card, 'alert', 'Not removed, because the price of its open position could not be read. Try again.');
  assert.equal(await page.locator('dialog[open]').count(), 0, 'a dialog without a price is open');
  // no position is known, so a failed read does not stop the removal
  await failRead();
  await leaveDialog(page).getByText(`${stockOf('F').name}: its page, its chart and its price go away.`).waitFor();
  await page.keyboard.press('Escape');
  await focusShows(card.getByText('State unknown. The page tries again every 30 seconds.', { exact: true }));
  await failRead();
  await pressIn(leaveDialog(page), 'Remove');
  await says(card, 'status', 'F is removed.');
  assert.deepEqual(fake.sent, [['DELETE', 'F']]);
}, BOTS_OFF);

await scenario('after a removal that changes a setting, another card saves its draft on the new revision', 390, async ({ stack, open, context }) => {
  await prepareAlpaca(context, CONNECTED);
  const fake = await prepareSources(context, WORKS);
  fake.instruments = [stockOf('AAPL'), stockOf('F')];
  const page = await open('/settings#models');
  const sent = patchesOf(page);
  const own = cardNamed(page, 'Model of the alert filter');
  const lost = (route) => route.abort();
  for (const [ticker, mutedPairs, filterMaxCompletionTokens, answer] of [['AAPL', 'XAU/USD|H1', 4, (route) => route.fulfill({ json: { ok: true, instruments: fake.instruments } })], ['F', 'WTICO/USD|M5', 5, lost]]) {
    await own.getByLabel('Filter completion token limit').fill(String(filterMaxCompletionTokens));
    let revision;
    fake.answers = [async (route) => { // the change of the settings, as the api stores it with the removal
      ({ revision } = await stack.call('PATCH', '/settings', { mutedPairs, baseRevision: (await stack.stored()).revision }));
      fake.instruments = fake.instruments.filter((m) => m.ticker !== ticker);
      await answer(route);
    }];
    await tabNamed(page, 'Providers').click();
    await removeOf(page, ticker).click();
    await pressIn(leaveDialog(page), 'Remove');
    await says(pricesOf(page), 'status', `${ticker} is removed.`);
    await tabNamed(page, 'Models').click();
    const saved = page.waitForResponse((r) => r.request().method() === 'PATCH');
    await saveIn(own).click();
    assert.equal((await saved).status(), 200, `the save after the removal of ${ticker}`);
    assert.deepEqual(sent.at(-1), { filterMaxCompletionTokens, baseRevision: revision }, 'the save lost the draft or the new revision');
    const { settings } = await stack.stored();
    assert.deepEqual([settings.filterMaxCompletionTokens, settings.mutedPairs], [filterMaxCompletionTokens, mutedPairs]);
  }
}, BOTS_OFF);

await scenario('a tile asks no more for a timeframe that its market does not have', 390, async ({ open, context }) => {
  const fund = { open: true };
  await prepareFund(context, fund);
  await prepareDesk(context, [{ ...FUNDS[2], slug: 'smoke-test' }]);
  const page = await context.newPage();
  await page.clock.install();
  await page.goto(BASE);
  await showAll(page);
  await resolution(page).selectOption('H1');
  await shows(page.locator('.tile'), 'This instrument has no H1 candles. M1 to M30 work.');
  for (let i = 0; i < 2; i++) {
    await page.clock.fastForward(31_000); // jumps over the 30 s interval
    await page.waitForResponse('**/instruments/smoke-test/price');
  }
  assert.equal(fund.asked.filter((g) => g === 'H1').length, 1, 'the tile asks again');
  await resolution(page).selectOption('M15');
  await page.getByRole('img', { name: /^M15 candles, last / }).waitFor();
});

for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the card Alpaca prices is readable at a height of ${height} px`, width, async ({ open, context }) => {
    await prepareAlpaca(context, CONNECTED);
    const fake = await prepareSources(context, NO_KEY);
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const picture = async (part) => {
      await pricesOf(page).scrollIntoViewIfNeeded();
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-prices-${part}-${width}-${colorScheme}.png`) });
      }
    };
    for (const [part, [state, reason, text]] of Object.entries({ 'no-key': NO_KEY, refused: REFUSED, silent: SILENT, works: WORKS })) {
      Object.assign(fake, { state, reason });
      await page.reload();
      await shows(pricesOf(page), text);
      await picture(part);
    }
    assert.ok((await addFunds(page).boundingBox()).height >= 32, 'the button is too low');
    await addFunds(page).click();
    await says(pricesOf(page), 'status', ADDED);
    await picture('added');
    const [key, prices] = [await alpacaOf(page).boundingBox(), await pricesOf(page).boundingBox()];
    // a wide page has two columns
    assert.ok(key.y < prices.y || (key.y === prices.y && key.x < prices.x), 'the prices stand before the key');
  });
}

const oandaOf = (page) => page.getByRole('group', { name: 'OANDA prices', exact: true });
const oandaPair = (symbol, name, granularity) => ({ symbol, name, granularity });
const WTI = oandaPair('WTICO/USD', 'WTI', 'M1');
const GOLD = [oandaPair('XAU/USD', 'Gold', 'M5'), oandaPair('XAU/USD', 'Gold', 'H1')];
const OANDA_WORKS = 'OANDA prices were checked at 14:05. No problem was found.';
const OANDA_FAILS = 'At 14:05, the program could not load or store prices for WTI M1. It tries again by itself.';
const OANDA_LOST = 'State unknown. The page tries again every 30 seconds.';
const IN_UTC = { timezoneId: 'UTC' };
// The prepared answers of the card "OANDA prices" at 14:07 of its last check: fake.answer, or the failed read fake.lost without one.
const prepareOanda = async (context, change) => {
  const fake = { answer: { ...OANDA_OK, ...change }, lost: { status: 500, json: { error: 'internal error' } }, reads: 0 };
  await context.clock.install({ time: new Date('2026-12-31T14:07:00Z') });
  await context.route('**/api/v1/sources/oanda', (route) => {
    fake.reads++;
    return route.fulfill(fake.answer ? { json: fake.answer } : fake.lost);
  });
  return fake;
};

await scenario('the card OANDA prices names each state and the number of instruments, and reads again every 30 seconds', 390, async ({ stack, open, context }) => {
  const fake = await prepareOanda(context, { state: 'unknown', checkedAt: null });
  const page = await open('/settings#providers');
  const card = oandaOf(page);
  await shows(card, 'OANDA prices were not checked yet.');
  await shows(card, 'OANDA has 18 instruments.');
  for (const [change, text] of [
    [{}, OANDA_WORKS],
    [{ state: 'fault', failing: [WTI] }, OANDA_FAILS],
    [{ state: 'fault', stale: [WTI] }, 'At 14:05, the prices of WTI M1 were late.'],
    [{ state: 'fault', failing: [WTI], stale: GOLD }, `${OANDA_FAILS} At 14:05, the prices of Gold M5, Gold H1 were late.`],
    [{ state: 'fault', failing: [WTI], stale: GOLD, offSince: '2026-12-31T14:00:00Z' },
      `OANDA is switched off since 14:00. ${OANDA_FAILS} At 14:05, the prices of Gold M5, Gold H1 were late.`],
    [{ state: 'unknown', failing: [WTI] }, 'The last check ended at 14:05. No newer one has ended.'],
    [{ state: 'unknown', checkedAt: '2026-12-30T14:05:06Z' }, 'The last check ended at 14:05 on Dec 30. No newer one has ended.'],
  ]) {
    fake.answer = { ...OANDA_OK, ...change };
    await page.clock.fastForward(31_000); // jumps over the 30 s interval
    await shows(card, text);
    await shows(card, 'OANDA has 18 instruments.');
  }
  fake.answer = { ...OANDA_OK, instruments: 1 };
  await page.clock.fastForward(31_000);
  await shows(card, 'OANDA has 1 instrument.');

  // the answer of the real api, whose first sweep can end at any time
  const answer = await (await fetch(`${stack.url}/sources/oanda`)).json();
  assert.ok(answer.instruments > 3, `the api counts ${answer.instruments} instruments`);
  fake.answer = answer;
  await page.clock.fastForward(31_000);
  await shows(card, `OANDA has ${answer.instruments} instruments.`);
}, GO_SETTINGS, IN_UTC);

await scenario('after a failed read, the card OANDA prices shows no old state', 390, async ({ open, context }) => {
  const fake = await prepareOanda(context);
  const page = await open('/settings#providers');
  const card = oandaOf(page);
  await shows(card, OANDA_WORKS);
  for (const lost of [fake.lost, { contentType: 'text/html', body: '<p>proxy</p>' }]) {
    Object.assign(fake, { answer: undefined, lost });
    await page.clock.fastForward(31_000);
    await shows(card, OANDA_LOST);
    await lacks(card, 'No problem was found');
    await lacks(card, 'OANDA has');
    fake.answer = OANDA_OK;
    await page.clock.fastForward(31_000);
    await shows(card, OANDA_WORKS);
  }

  // a hidden tab asks nothing, and the return asks at once
  const turn = (to) => page.evaluate((state) => { Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state }); document.dispatchEvent(new Event('visibilitychange')); }, to);
  await turn('hidden');
  const { reads } = fake;
  await page.clock.fastForward(31_000);
  await page.clock.fastForward(31_000);
  assert.equal(fake.reads, reads, 'a hidden tab reads the state');
  fake.answer = { ...OANDA_OK, state: 'fault', failing: [WTI] };
  await turn('visible');
  await shows(card, OANDA_FAILS);

  // an answer that comes after a newer one changes nothing
  const late = Promise.withResolvers();
  await context.route('**/api/v1/sources/oanda', async (route) => { await late.promise; await route.fulfill({ json: OANDA_OK }); }, { times: 1 });
  const asked = page.waitForRequest('**/api/v1/sources/oanda');
  await turn('visible');
  const old = page.waitForResponse('**/api/v1/sources/oanda');
  await asked;
  fake.answer = undefined;
  await turn('visible');
  await shows(card, OANDA_LOST);
  await old;
  const oldEnds = page.waitForResponse('**/api/v1/sources/oanda');
  late.resolve();
  await (await oldEnds).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  await shows(card, OANDA_LOST);
}, GO_SETTINGS, IN_UTC);

const ALL_FAIL = ['Brent Oil', 'WTI Oil', 'Natural Gas', 'Gold', 'Silver', 'Platinum', 'S&P 500', 'US Tech 100', 'US Wall St 30', 'Germany 30', 'UK 100', 'Japan 225', 'France 40',
  'EUR/USD', 'USD/JPY', 'GBP/USD', 'Bitcoin', 'Ethereum'].map((name) => oandaPair(name, name, 'M15'));
for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the card OANDA prices is readable at a height of ${height} px`, width, async ({ open, context }) => {
    const fake = await prepareOanda(context);
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const card = oandaOf(page);
    for (const [part, change, text] of [
      ['ok', {}, OANDA_WORKS],
      ['fault', { state: 'fault', failing: [WTI], stale: GOLD }, `${OANDA_FAILS} At 14:05, the prices of Gold M5, Gold H1 were late.`],
      ['unknown', { state: 'unknown', checkedAt: null }, 'OANDA prices were not checked yet.'],
      ['lost', null, OANDA_LOST],
      ['all-fail', { state: 'fault', failing: ALL_FAIL }, `At 14:05, the program could not load or store prices for ${ALL_FAIL.map((p) => `${p.name} M15`).join(', ')}. It tries again by itself.`],
    ]) {
      fake.answer = change && { ...OANDA_OK, ...change };
      await page.reload();
      await shows(card, text);
      await card.scrollIntoViewIfNeeded();
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-oanda-${part}-${width}-${colorScheme}.png`) });
      }
      const cut = await card.evaluate((el) => [el, ...el.querySelectorAll('*')].filter((e) => e.scrollWidth > e.clientWidth || e.scrollHeight > e.clientHeight).map((e) => e.outerHTML));
      assert.deepEqual(cut, [], 'a text of the card is cut');
      const box = await card.boundingBox();
      if (part === 'all-fail') console.log(`     with ${ALL_FAIL.length} failing pairs, the card is ${Math.round(box.height)} px high at ${width} by ${height}`); // its height has no limit
      else assert.ok(box.height <= height, 'the card is higher than the screen');
    }
  }, GO_SETTINGS, IN_UTC);
}

const MISSING_CANDLES = 'The program loads missing candles when the prices come back. After more than 3 days, some M1 candles stay missing. After more than 17 days, some M5 candles too.';
const HIDDEN_NOTE = `A hidden instrument gets no prices. Its history stays. ${MISSING_CANDLES}`;
const shownBox = (page, name) => oandaOf(page).getByRole('checkbox', { name, exact: true });
const belowNav = (item) => item.evaluate((el) => scrollTo(0, el.getBoundingClientRect().top + scrollY - document.querySelector('.nav').getBoundingClientRect().height - 8));
const uncovered = (item) => item.evaluate((el) => { const q = el.getBoundingClientRect(); return el.contains(document.elementFromPoint(q.x + q.width / 2, q.y + q.height / 2)); });
// By keyboard, because the first state of the source moves this line down, and a click between press and release then misses it.
const openChoice = async (page) => {
  const line = oandaOf(page).locator('summary');
  await line.waitFor(); // a hidden tab takes no focus
  await line.press('Enter');
  await shows(oandaOf(page), HIDDEN_NOTE);
};

await scenario('the operator hides an instrument without a use on the Desk and in the lists, and shows it again', 390, async ({ stack, open, context }) => {
  await context.unroute('**/api/v1/sources/oanda'); // the choice needs the uses of the real api
  const { instrumentUses } = await stack.call('GET', '/sources/oanda');
  const [wti, bitcoin, smoke] = ['WTICO/USD', 'BTC/USD', 'SMOKE/TEST'].map((symbol) => instrumentUses.find((i) => i.symbol === symbol).name);
  const page = await open('/settings#providers');
  const card = oandaOf(page);
  await openChoice(page);
  await shownBox(page, wti).and(page.locator(':checked:disabled')).waitFor();
  await shows(card, 'Paper bot M5: Switch the bot off, then stop watching the pair.');
  await shows(card, 'Watched pair M5: Stop watching the pair.');
  await shows(card, 'Watched pair H1: Stop watching the pair.');

  const box = shownBox(page, bitcoin);
  const tile = (desk, name) => desk.locator('a.card.inst').filter({ hasText: name });
  for (const on of [false, true]) {
    await box.focus();
    await page.keyboard.press('Space');
    await says(card, 'status', `Saved. ${bitcoin} is ${on ? 'shown' : 'hidden'}.`);
    await ticked(box, on);
    assert.ok(await focused(box), 'the checkbox keeps the focus after a save');
    assert.deepEqual((await stack.stored()).settings.oandaHidden, on ? [] : ['BTC/USD']);
    const desk = await open('/');
    await desk.getByRole('checkbox', { name: /^Only with a bot or agent/ }).uncheck();
    await tile(desk, smoke).waitFor(); // like Bitcoin, it has no bot that is on
    assert.equal(await tile(desk, bitcoin).count(), on ? 1 : 0, 'the Desk');
    const lists = await open('/alerts');
    await lists.getByRole('checkbox', { name: 'WTICO/USD M5 alerts', exact: true }).waitFor();
    await lists.getByRole('checkbox', { name: 'SMOKE/TEST M5 alerts', exact: true }).waitFor();
    assert.equal(await lists.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true }).count(), on ? 1 : 0, 'the list of the signal alerts');
    await toBots(lists);
    const search = fieldOf(lists, 'Instrument');
    await search.fill('SMOKE/TEST');
    await foundIn(lists).filter({ hasText: 'SMOKE/TEST' }).waitFor();
    await search.fill('BTC/USD');
    if (on) await foundIn(lists).filter({ hasText: 'BTC/USD' }).waitFor();
    else await says(cardOf(lists), 'status', 'No instrument matches.');
  }

  // a position that opened after the last read: the api refuses, and the next read shows the use
  stack.holdPosition('SMOKE/TEST', 'M5');
  await shownBox(page, smoke).click();
  await says(card, 'alert', 'Not saved. An instrument in use cannot be hidden. SMOKE/TEST, Open paper position M5: Wait until its stop or target closes it.');
  await ticked(shownBox(page, smoke), true);
  assert.deepEqual((await stack.stored()).settings.oandaHidden, []);
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await shownBox(page, smoke).and(page.locator(':checked:disabled')).waitFor();
  await shows(card, 'Open paper position M5: Wait until its stop or target closes it.');

  // a change on the page Alerts is seen at once by the card on the page Settings
  const alerts = await open('/alerts');
  await alerts.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true }).waitFor();
  await alerts.getByRole('checkbox', { name: 'BTC/USD M5 alerts', exact: true }).click();
  await says(alerts.getByRole('group', { name: 'Signal alerts per instrument', exact: true }), 'status', 'Signal alerts for BTC/USD M5 are on.');
  await page.bringToFront();
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await box.and(page.locator(':checked:disabled')).waitFor();
});

const [WAIT, UNWATCH] = ['Wait until its stop or target closes it.', 'Stop watching the pair.'];
const USES = [
  ['BCO/USD', 'Brent Oil', [['Default pair M5', 'Watch another pair first.']]],
  ['WTICO/USD', 'WTI Oil', [['Open paper position M5', WAIT], ['Paper bot M5', 'Switch the bot off, then stop watching the pair.'], ['Watched pair M5', UNWATCH]]],
  ['XAU/USD', 'Gold', [['Open agent position H1', WAIT], ['Alert rule M15', 'Delete the rule or wait until it expires.'], ['Agent Gold trend with the news of the day', 'Switch the agent off.']]],
  ['BTC/USD', 'Bitcoin', []],
  ...ALL_FAIL.slice(4, 16).map(({ name }) => [name, name, []]),
].map(([symbol, name, uses]) => ({ symbol, name, uses: uses.map(([use, recovery]) => ({ symbol, use, recovery })) }));
for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the list of the OANDA instruments names each use at a height of ${height} px`, width, async ({ open, context }) => {
    const fake = await prepareOanda(context, { instruments: USES.length, instrumentUses: USES });
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const card = oandaOf(page);
    await openChoice(page);
    for (const { name, uses } of USES) {
      await shownBox(page, name).and(page.locator(uses.length ? ':checked:disabled' : name === 'Bitcoin' ? ':not(:checked):enabled' : ':checked:enabled')).waitFor();
      const row = card.getByRole('listitem').filter({ has: page.getByRole('checkbox', { name, exact: true }) });
      for (const { use, recovery } of uses) await shows(row, `${use}: ${recovery}`);
    }
    await belowNav(card.getByText('Choose instruments'));
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await fits(page);
      await page.screenshot({ path: join(OUT, `settings-oanda-choice-${width}-${colorScheme}.png`) });
    }
    fake.answer = undefined;
    await page.clock.fastForward(31_000);
    await shows(card, OANDA_LOST);
    assert.equal(await card.getByRole('checkbox').count(), 0, 'old uses stay after a failed read');
  }, { ...GO_SETTINGS, oandaHidden: ['BTC/USD'] }, IN_UTC);
}

const OFF_TEXT = 'OANDA is switched off. Switch it on in Settings, tab Providers.';
const turnOf = (page, name) => oandaOf(page).getByRole('button', { name, exact: true });
const offDialog = (page) => page.getByRole('dialog', { name: 'Switch OANDA off?', exact: true });

await scenario('the operator switches OANDA off after a dialog and on again without one', 390, async ({ stack, open, context }) => {
  await context.unroute('**/api/v1/sources/oanda'); // the switch needs the answers of the real api
  await stack.call('POST', '/alert-rules', { version: 1, instrument: 'BTC/USD', timeframe: 'M5', conditions: [{ kind: 'close_beyond', dir: 'above', level: 1 }],
    cooldownBars: 5, mode: 'once', expiresAt: new Date(Date.now() + 86400_000).toISOString() });
  await stack.call('POST', '/agents', { id: 'trend', name: 'Trend', instrument: 'WTICO/USD', granularity: 'M5', runtime: 'llm', allowedTools: [], enabled: true });
  const { instrumentUses } = await stack.call('GET', '/sources/oanda');
  const [wti, gold] = ['WTICO/USD', 'XAU/USD'].map((symbol) => instrumentUses.find((i) => i.symbol === symbol).name);
  const page = await open('/settings#providers');
  const card = oandaOf(page), dialog = offDialog(page);
  const stored = async () => (await stack.stored()).settings.oandaOff;
  await turnOf(page, 'Switch off').click();
  for (const text of [`Watched pairs: ${wti} M5, ${gold} H1.`, 'Alert rules that wait: 1.', 'Agents without new candles: Trend.',
    'While OANDA is off, you get no signal alerts for these instruments. Signals from this time are not sent later. Alert rules can expire meanwhile.',
    MISSING_CANDLES, 'The daily index test reads its own prices and goes on.']) await dialog.getByText(text).waitFor();
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await dialog.waitFor({ state: 'hidden' });
  assert.equal(await stored(), undefined, 'Cancel stores a value');

  await turnOf(page, 'Switch off').click();
  await dialog.getByRole('button', { name: 'Switch off', exact: true }).click();
  await says(card, 'status', 'Saved. OANDA is switched off.');
  await card.getByText(/^OANDA is switched off since \d\d:\d\d\.$/).waitFor();
  assert.equal(await stored(), true);
  assert.ok(await focused(card), 'the focus is lost with the button');

  // the api refuses a bot now
  const bots = await open();
  await botBox(bots, 'BTC/USD M5').click();
  await says(cardOf(bots), 'alert', /Not watched: BTC\/USD M5/);
  await botBox(bots, 'WTICO/USD M5').click();
  await says(cardOf(bots), 'alert', 'Not saved. OANDA is switched off, so the bot would get no prices. WTICO/USD, Paper bot M5: Switch OANDA on first.');
  assert.equal((await stack.stored()).settings.bot.bots['WTICO/USD|M5'].enabled, false);

  await turnOf(page, 'Switch on').click();
  await says(card, 'status', 'Saved. OANDA is switched on.');
  await turnOf(page, 'Switch off').waitFor();
  assert.equal(await stored(), false, 'the time of the switch needs a stored value');
}, BOTS_OFF, IN_UTC);

await scenario('the open dialog of the OANDA switch stays while the state cannot be read', 390, async ({ open, context }) => {
  const fake = await prepareOanda(context);
  const page = await open('/settings#providers');
  const card = oandaOf(page), dialog = offDialog(page);
  await turnOf(page, 'Switch off').click();
  await dialog.waitFor();
  const { reads } = fake;
  fake.answer = undefined;
  await page.clock.fastForward(31_000);
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(fake.reads, reads, 'the card reads the state behind the dialog');
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await dialog.waitFor({ state: 'hidden' });
  await page.clock.fastForward(31_000);
  await shows(card, OANDA_LOST);
}, GO_SETTINGS, IN_UTC);

await scenario('the dialog of the OANDA switch stays open when a read from before it fails', 390, async ({ open, context }) => {
  const fake = await prepareOanda(context);
  const page = await open('/settings#providers');
  const card = oandaOf(page), dialog = offDialog(page);
  await shows(card, OANDA_WORKS);
  const late = Promise.withResolvers();
  await context.route('**/api/v1/sources/oanda', async (route) => { await late.promise; await route.fulfill(fake.lost); }, { times: 1 });
  const asked = page.waitForRequest('**/api/v1/sources/oanda');
  await page.clock.fastForward(31_000);
  await asked;
  await turnOf(page, 'Switch off').click();
  await dialog.waitFor();
  const ends = page.waitForResponse('**/api/v1/sources/oanda');
  late.resolve();
  await (await ends).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.ok(await dialog.isVisible(), 'the failed read closes the dialog');
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await dialog.waitFor({ state: 'hidden' });
  fake.answer = undefined;
  await page.clock.fastForward(31_000);
  await shows(card, OANDA_LOST);
}, GO_SETTINGS, IN_UTC);

await scenario('a tile that shows fresh candles again no longer says that OANDA is off', 390, async ({ context }) => {
  const fund = { open: true };
  await prepareFund(context, fund);
  await prepareDesk(context, [{ ...FUNDS[2], slug: 'smoke-test' }]);
  const page = await context.newPage();
  await page.clock.install();
  await page.goto(BASE);
  await showAll(page);
  await page.getByRole('img', { name: /^M5 candles, last / }).waitFor();
  await context.route('**/api/v1/instruments/smoke-test/live?granularity=M15&*', refuses(503, 'prices_off', OFF_TEXT.slice(0, -1)));
  await resolution(page).selectOption('M15');
  await shows(page.locator('.tile'), OFF_TEXT);
  await resolution(page).selectOption('M5');
  await page.getByRole('img', { name: /^M5 candles, last / }).waitFor();
  assert.equal(fund.asked.filter((g) => g === 'M5').length, 1, 'the tile asked again, so this check proves nothing');
});

const HOLDING = [{ symbol: 'WTICO/USD', use: 'Open paper position M5', recovery: WAIT }, { symbol: 'WTICO/USD', use: 'Paper bot M5', recovery: 'Switch the bot off.' }];
for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [1728, 1000]]) {
  await scenario(`the switch of OANDA is readable at a height of ${height} px`, width, async ({ open, context }) => {
    const fake = await prepareOanda(context, { instruments: USES.length, instrumentUses: USES, holding: HOLDING, alertRules: 3 });
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const card = oandaOf(page), dialog = offDialog(page);
    const pictures = async (part) => {
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-oanda-switch-${part}-${width}-${colorScheme}.png`) });
      }
    };
    await turnOf(page, 'Switch off').and(page.locator(':disabled')).waitFor();
    await shows(card, `WTI Oil, Open paper position M5: ${WAIT}`);
    await shows(card, 'WTI Oil, Paper bot M5: Switch the bot off.');
    await belowNav(card);
    await pictures('held');

    fake.answer = { ...fake.answer, holding: [] };
    await page.clock.fastForward(31_000);
    await turnOf(page, 'Switch off').and(page.locator(':enabled')).waitFor();
    await belowNav(card);
    await pictures('on');
    await turnOf(page, 'Switch off').click();
    await dialog.getByText('Alert rules that wait: 3.').waitFor();
    const box = await dialog.boundingBox();
    assert.ok(box.y >= 0 && box.y + box.height <= height, `the dialog stands at ${JSON.stringify(box)}`);
    assert.equal(await dialog.evaluate((el) => el.scrollTop), 0, 'the start of the dialog is not on the screen');
    await pictures('dialog');
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();

    fake.answer = { ...fake.answer, offSince: '2026-12-31T14:05:00.000000Z' };
    await page.clock.fastForward(31_000);
    await shows(card, 'OANDA is switched off since 14:05.');
    await shows(card, 'Still loading prices for WTI Oil, Gold, because a position is open.');
    await turnOf(page, 'Switch on').waitFor();
    await belowNav(card);
    await pictures('off');
  }, GO_SETTINGS, IN_UTC);

  await scenario(`the Desk, a tile and the page of an instrument say that OANDA is off at a height of ${height} px`, width, async ({ stack, open, context }) => {
    await stack.call('PATCH', '/settings', { oandaOff: true, baseRevision: (await stack.stored()).revision });
    const page = await open('/');
    await page.setViewportSize({ width, height });
    await showAll(page);
    const pictures = async (part) => {
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-oanda-off-${part}-${width}-${colorScheme}.png`) });
      }
    };
    await shows(page.locator('.system'), 'OANDA is switched off, so its instruments get no new prices. Switch it on in Settings, tab Providers.');
    await lacks(page.locator('main'), 'All systems working');
    await page.locator('.system').getByRole('link', { name: 'Open Settings', exact: true }).waitFor();
    const tile = page.locator('.tile').filter({ hasText: 'SMOKE/TEST' });
    await tile.scrollIntoViewIfNeeded();
    await shows(tile, OFF_TEXT);
    await pictures('tile');
    await page.evaluate(() => scrollTo(0, 0));
    await pictures('desk');
    stack.candles('SMOKE/TEST');
    await page.goto(`${BASE}/instruments/smoke-test`);
    await shows(page.locator('.chart-card'), `${OFF_TEXT} The chart shows the stored candles.`);
    await page.locator('.chart-card svg[role=img]').waitFor();
    await lacks(page.locator('main'), 'Live data unavailable');
    await pictures('page');
    if (width !== 390) return;
    await stack.call('PATCH', '/settings', { oandaOff: false, oandaHidden: ['SMOKE/TEST'], baseRevision: (await stack.stored()).revision });
    await shows(page.locator('.chart-card'), 'This instrument is hidden and gets no prices. Show it in Settings, tab Providers. The chart shows the stored candles.');
  }, BOTS_OFF);
}

for (const [width, height] of [[390, 844], [844, 340]]) {
  await scenario(`a tick at the top of the OANDA list shows its message without a scroll at a height of ${height} px`, width, async ({ stack, open, context }) => {
    const long = [...USES, ...USES.slice(4).map((i) => ({ ...i, symbol: `${i.symbol} 2`, name: `${i.name} 2` }))]; // its end stays below the window
    await prepareOanda(context, { instruments: long.length, instrumentUses: long });
    const page = await open('/settings#providers');
    await page.setViewportSize({ width, height });
    const card = oandaOf(page);
    await openChoice(page);
    const box = shownBox(page, 'Bitcoin');
    await belowNav(box);
    const place = () => card.evaluate((el) => ({ scroll: scrollY, below: el.getBoundingClientRect().bottom - innerHeight }));
    const before = await place();
    assert.ok(before.below > 0, 'the end of the list is on the screen, so this check proves nothing');
    const bubble = await page.getByRole('button', { name: 'Copilot', exact: true }).boundingBox();
    const seen = async (part, ...items) => {
      assert.equal((await place()).scroll, before.scroll, `the page scrolls at ${part}`);
      for (const item of items) {
        const r = await item.boundingBox();
        assert.ok(r.y >= 0 && r.y + r.height <= height, `${part}: an item of the message stands at ${JSON.stringify(r)}`);
        assert.ok(r.x + r.width <= bubble.x || r.y + r.height <= bubble.y, `${part}: the button of the copilot covers an item of the message at ${JSON.stringify(r)}`);
        assert.ok(await uncovered(item),`${part}: another item covers the message`);
      }
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-oanda-${part}-${width}-${colorScheme}.png`) });
      }
    };
    await box.click();
    await says(card, 'status', 'Saved. Bitcoin is hidden.');
    await seen('saved', card.getByRole('status').locator('p'));

    // each checkbox that gets the focus by keyboard stands above the message
    for (const { name } of long.slice(4)) {
      await page.keyboard.press(TAB);
      const next = shownBox(page, name);
      assert.ok(await focused(next), `${name} has no focus`);
      assert.ok(await uncovered(next),`the message covers ${name}`);
    }
    await page.evaluate((y) => scrollTo(0, y), before.scroll);

    const { revision } = await stack.stored();
    await stack.call('PATCH', '/settings', { freshBars: 5, baseRevision: revision }); // another client
    await box.click();
    await says(card, 'alert', 'Not saved. Another tab or client changed the settings.');
    const reload = card.getByRole('button', { name: 'Reload', exact: true });
    assert.ok(await focused(reload), 'Reload has no focus');
    await seen('conflict', card.getByRole('alert').locator('p'), reload);
    await reload.click();
    await says(card, 'status', 'Settings reloaded.');
    await seen('reloaded', card.getByRole('status').locator('p'));
  }, GO_SETTINGS, IN_UTC);
}

for (const [width, height] of [[390, 844], [844, 340], [1440, 900], [320, 568]]) {
  await scenario(`the tabs, the card Alpaca and its dialogs fit at a height of ${height} px`, width, async ({ open, context }) => {
    const fake = await prepareAlpaca(context);
    const page = await open('/settings#theme');
    await page.setViewportSize({ width, height });
    for (const name of Object.keys(AREAS)) {
      await tabNamed(page, name).click();
      await showsArea(page, name);
      const cut = await tabNamed(page, name).evaluate((el) => { const r = el.getBoundingClientRect(); return r.left < 0 || r.right > innerWidth || el.scrollWidth > el.clientWidth || r.height < 44; });
      assert.ok(!cut, `the tab ${name} is cut or too low`);
      await fits(page);
    }
    const seen = async (dialog, part) => {
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        if (dialog) {
          const box = await dialog.boundingBox();
          assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= width && box.y + box.height <= height, `the dialog stands at ${JSON.stringify(box)}`);
          assert.ok(await dialog.evaluate((el) => el.scrollHeight <= el.clientHeight), 'the dialog scrolls');
        }
        await fits(page);
        await page.screenshot({ path: join(OUT, `settings-alpaca-${part}-${width}-${colorScheme}.png`) });
      }
    };
    await page.goto(`${BASE}/settings#providers`);
    await page.reload();
    await shows(alpacaOf(page), 'No test account connected');
    await seen(null, 'form');
    fake.answers.push(found(), (route) => { fake.state = CONNECTED; return route.fulfill({ json: { ok: true, revision: 99, changed: ['ALPACA_PAPER_SECRET'] } }); });
    await checkKey(page);
    await connectDialog(page).waitFor();
    await seen(connectDialog(page), 'confirm');
    await pressIn(connectDialog(page), 'Connect');
    await says(alpacaOf(page), 'status', 'Saved.');
    await seen(null, 'connected');
    await alpacaOf(page).getByRole('button', { name: 'Disconnect', exact: true }).click();
    await seen(removeDialog(page), 'disconnect');
  });
}

const CHOICE = { light: 'Light', dark: 'Dark' };
const otherOf = (mode) => (mode === 'light' ? 'dark' : 'light');
const DESIGNS = { Standard: null, Ledger: 'ledger', Grid: 'grid', Signpost: 'signpost' }; // each button with its stored value
const choices = (page, group = 'Colours') => page.getByRole('group', { name: group, exact: true });
const choose = (page, name, group) => choices(page, group).getByRole('button', { name, exact: true }).click();
const chosen = async (page, name, group) => {
  await choices(page, group).waitFor();
  assert.deepEqual(await choices(page, group).locator('[aria-pressed=true]').allTextContents(), [name]);
};
const storedTheme = (page) => page.evaluate(() => localStorage.getItem('ms-theme'));
const storedDesign = (page) => page.evaluate(() => localStorage.getItem('ms-design'));
// the colours that the mode decides: the page, a field, a control that the browser draws, a chart line and the open dialog
const look = (page) => page.evaluate(() => {
  const field = document.querySelector('main :is(input, select, textarea)');
  const drawn = field.parentElement.appendChild(document.createElement('i'));
  drawn.style.backgroundColor = 'Field'; // the browser takes this colour from the mode of its controls
  const colour = (el, property = 'backgroundColor') => el && getComputedStyle(el)[property];
  const seen = {
    page: colour(document.body), text: colour(document.body, 'color'), field: colour(field, 'color'), drawn: colour(drawn),
    chart: colour(document.querySelector('main svg line[stroke="var(--border)"]'), 'stroke'), dialog: colour(document.querySelector('dialog[open]')),
  };
  drawn.remove();
  return Object.fromEntries(Object.entries(seen).filter(([, value]) => value));
});
const differ = (a, b) => assert.ok(Object.keys(a).every((part) => a[part] !== b[part]), `the two modes share a colour: ${JSON.stringify([a, b])}`);
// the looks of a device in light and in dark on a page without a choice
const deviceLooks = async (page) => {
  const looks = {};
  for (const colorScheme of ['light', 'dark']) { await page.emulateMedia({ colorScheme }); looks[colorScheme] = await look(page); }
  differ(looks.light, looks.dark);
  return looks;
};
// WebKit also reports each request that a reload stops, which is no error of a script
const pageErrors = (page) => { const errors = []; page.on('pageerror', (e) => { if (!/^Fetch API cannot load .* due to access control checks/.test(String(e))) errors.push(String(e)); }); return errors; };

for (const [device, width] of [['light', 1280], ['dark', 390]]) {
  await scenario(`a choice of the colours wins over a device in ${device}`, width, async ({ open, context }) => {
    const market = JSON.parse(readFileSync(new URL('fixtures/market-data.json', import.meta.url)));
    for (const part of ['live', 'price']) await context.route(`**/api/v1/instruments/smoke-test/${part}*`, (route) => route.fulfill({ json: market[`GET /instruments/*/${part}`] }));
    const other = otherOf(device);
    const page = await open('/settings#theme');
    const errors = pageErrors(page);
    await chosen(page, 'As the device');
    // the text stands below each of the three groups
    assert.equal(await page.locator('section.card').filter({ has: choices(page) }).getByText('Applies to this browser only.', { exact: true }).count(), 3);
    const looks = await deviceLooks(page);
    await page.emulateMedia({ colorScheme: device });
    for (const mode of [other, device]) { // the second choice replaces the first
      await choose(page, CHOICE[mode]);
      await chosen(page, CHOICE[mode]);
      for (const colorScheme of [otherOf(mode), mode]) {
        await page.emulateMedia({ colorScheme });
        assert.deepEqual(await look(page), looks[mode], `${mode} on a device in ${colorScheme}`);
      }
      await page.reload();
      await chosen(page, CHOICE[mode]);
      assert.equal(await storedTheme(page), mode);
    }
    await choose(page, 'As the device');
    await chosen(page, 'As the device');
    assert.equal(await storedTheme(page), null);
    assert.deepEqual(await deviceLooks(page), looks, 'the page does not follow the device again');

    await page.emulateMedia({ colorScheme: device });
    await choose(page, CHOICE[other]);
    for (const [path, parts, prepare] of [
      ['/instruments/smoke-test?granularity=M5', ['chart'], async () => {
        await page.locator('main svg line[stroke="var(--border)"]').first().waitFor({ state: 'attached' });
        await ready(alertsBox(page)); // look() reads this box, which has other colours until the settings are read
      }],
      ['/catalogue', ['dialog'], async () => {
        await page.getByRole('button', { name: 'Open dialog', exact: true }).click();
        await page.locator('dialog[open]').waitFor();
      }],
    ]) {
      await page.goto(BASE + path);
      await prepare();
      const kept = await look(page);
      for (const part of parts) assert.ok(kept[part], `${path} shows no ${part}`);
      // the attribute is all that a tap changes, on /catalogue under the open dialog
      const change = (mode) => page.evaluate((value) => { if (value) document.documentElement.dataset.theme = value; else delete document.documentElement.dataset.theme; }, mode);
      await change(device);
      differ(await look(page), kept);
      await change();
      assert.deepEqual((await deviceLooks(page))[other], kept, `${path} does not keep the choice`);
      await page.emulateMedia({ colorScheme: device });
    }
    assert.deepEqual(errors, []);
  });
}

await scenario('a tap on a design changes the page at once, and each design stays after a reload and works with each choice of the colours', 390, async ({ open }) => {
  const page = await open('/settings#theme');
  const errors = pageErrors(page);
  const designs = choices(page, 'Design');
  await chosen(page, 'Standard', 'Design');
  assert.deepEqual(await designs.getByRole('button').allTextContents(), Object.keys(DESIGNS));
  await page.emulateMedia({ colorScheme: 'light' });
  await page.evaluate(() => { window.sameLoad = true; });
  const start = await look(page);
  const seen = {};
  for (const name of ['Ledger', 'Grid', 'Signpost', 'Standard']) {
    await choose(page, name, 'Design');
    seen[name] = await look(page);
    await chosen(page, name, 'Design');
    assert.equal(await storedDesign(page), DESIGNS[name]);
  }
  assert.equal(await page.evaluate(() => window.sameLoad), true, 'a tap loads the page again');
  assert.equal(new Set(Object.values(seen).map((s) => s.page)).size, 4, `two designs share the page colour: ${JSON.stringify(seen)}`);
  assert.deepEqual(seen.Standard, start);

  for (const name of ['Ledger', 'Grid', 'Signpost']) {
    await choose(page, name, 'Design');
    await page.reload();
    await chosen(page, name, 'Design');
    await chosen(page, 'As the device');
    const looks = await deviceLooks(page);
    assert.deepEqual(looks.light, seen[name], `${name} after a reload`);
    for (const mode of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme: otherOf(mode) });
      await choose(page, CHOICE[mode]);
      assert.deepEqual(await look(page), looks[mode], `${name} with the choice ${mode}`);
      await chosen(page, name, 'Design');
    }
    await choose(page, 'As the device');
    assert.deepEqual(await deviceLooks(page), looks, `${name} does not follow the device again`);
    assert.equal(await storedDesign(page), DESIGNS[name]);
  }
  assert.deepEqual(errors, []);
}, PAUSE_SETTINGS);

await scenario('Settings offers the Desk "Split", the choice stays after a reload, and without a known or readable value the present Desk shows', 1280, async ({ open, context }) => {
  const page = await open('/settings#theme');
  const errors = pageErrors(page), stored = () => page.evaluate(() => localStorage.getItem('ms-desk'));
  page.on('console', (m) => { if (m.type() === 'error' && /react|hydrat/i.test(m.text())) errors.push(m.text()); });
  const desk = async (split, when) => {
    await page.goto(BASE + '/');
    await page.locator(split ? '.split-title' : '.filters').waitFor();
    assert.equal(await page.locator(split ? '.filters' : '.split-desk').count(), 0, `${when}: both layouts show`);
    await page.goto(`${BASE}/settings#theme`);
  };
  await chosen(page, 'Standard', 'Desk');
  assert.deepEqual(await choices(page, 'Desk').getByRole('button').allTextContents(), ['Standard', 'Split (in test)']);
  assert.equal(await stored(), null);
  await desk(false, 'without a value');
  await choose(page, 'Split (in test)', 'Desk');
  await page.reload();
  await chosen(page, 'Split (in test)', 'Desk');
  assert.equal(await stored(), 'split');
  await desk(true, 'after the choice');
  await choose(page, 'Standard', 'Desk');
  assert.equal(await stored(), null);
  await desk(false, 'after Standard');
  for (const value of ['Split', '"split"', '', 'dark']) {
    await page.evaluate((v) => localStorage.setItem('ms-desk', v), value);
    await desk(false, `the stored value ${value}`);
    await chosen(page, 'Standard', 'Desk');
  }
  await page.evaluate(() => localStorage.setItem('ms-desk', 'split'));
  await context.addInitScript(() => Object.defineProperty(window, 'localStorage', { get() { throw new DOMException('blocked', 'SecurityError'); } }));
  await desk(false, 'with blocked storage');
  await chosen(page, 'Standard', 'Desk');
  assert.deepEqual(errors, []);
});

await scenario('no frame of a page load shows the other colours', 1280, async ({ open, context }) => {
  let scripts = Promise.resolve(); // React runs only after this
  await context.route('**/_next/static/**/*.js*', (route) => scripts.then(() => route.continue()).catch(() => {}));
  await context.addInitScript(() => {
    window.shown = [];
    const read = () => { if (document.body) window.shown.push(getComputedStyle(document.body).backgroundColor); requestAnimationFrame(read); };
    read();
  });
  const page = await open('/catalogue');
  const looks = { standard: await deviceLooks(page) };
  await page.evaluate(() => { document.documentElement.dataset.design = 'ledger'; });
  looks.ledger = await deviceLooks(page);
  for (const [device, choice, design = 'standard'] of [['light', 'dark'], ['dark', 'light'], ['dark', null], ['light', 'dark', 'ledger']]) {
    await page.emulateMedia({ colorScheme: device });
    await page.evaluate((value) => (value ? localStorage.setItem('ms-theme', value) : localStorage.removeItem('ms-theme')), choice);
    if (design !== 'standard') await page.evaluate((value) => localStorage.setItem('ms-design', value), design);
    for (const path of ['/catalogue', '/settings', '/instruments/smoke-test']) {
      const { promise, resolve } = Promise.withResolvers();
      scripts = promise;
      await page.goto(BASE + path, { waitUntil: 'commit' });
      const frames = (n) => page.waitForFunction((want) => window.shown.length >= want, n);
      await frames(3); // before React
      resolve();
      await page.waitForLoadState('load');
      await frames(await page.evaluate(() => window.shown.length) + 20);
      assert.deepEqual([...new Set(await page.evaluate(() => window.shown))], [looks[design][choice ?? device].page], `${path} with the choice ${choice} and the design ${design} on a device in ${device}`);
    }
  }
});

await scenario('an unknown stored choice of the colours or the design gives the colours of the device and Standard, and can be replaced', 390, async ({ open }) => {
  const page = await open('/settings#theme');
  const errors = pageErrors(page);
  await chosen(page, 'As the device');
  const looks = await deviceLooks(page);
  for (const values of [['Dark', 'Grid'], ['"dark"', '"grid"'], ['', ''], ['grid', 'dark']]) {
    await page.evaluate(([theme, design]) => { localStorage.setItem('ms-theme', theme); localStorage.setItem('ms-design', design); }, values);
    await page.reload();
    await chosen(page, 'As the device');
    await chosen(page, 'Standard', 'Design');
    assert.deepEqual(await deviceLooks(page), looks, `the stored values ${values}`);
  }
  await page.emulateMedia({ colorScheme: 'light' });
  await choose(page, 'Dark');
  assert.deepEqual(await look(page), looks.dark);
  assert.equal(await storedTheme(page), 'dark');
  await choose(page, 'Grid', 'Design');
  await chosen(page, 'Grid', 'Design');
  assert.equal(await storedDesign(page), 'grid');
  assert.deepEqual(errors, []);
});

await scenario('with blocked storage the console shows Standard in the colours of the device, and a choice lasts until the next load', 390, async ({ open, context }) => {
  await context.addInitScript(() => Object.defineProperty(window, 'localStorage', { get() { throw new DOMException('blocked', 'SecurityError'); } }));
  const page = await open('/settings#theme');
  const errors = pageErrors(page);
  await page.reload(); // with the error listener
  await chosen(page, 'As the device');
  await chosen(page, 'Standard', 'Design');
  const looks = await deviceLooks(page);
  await page.emulateMedia({ colorScheme: 'light' });
  await choose(page, 'Dark');
  await chosen(page, 'Dark');
  assert.deepEqual(await look(page), looks.dark);
  await choose(page, 'As the device');
  assert.deepEqual(await look(page), looks.light);
  await choose(page, 'Dark');
  await choose(page, 'Grid', 'Design');
  await chosen(page, 'Grid', 'Design');
  assert.notEqual((await look(page)).page, looks.dark.page, 'the choice of the design has no effect');
  await page.reload();
  await chosen(page, 'As the device');
  await chosen(page, 'Standard', 'Design');
  assert.deepEqual(await look(page), looks.light);
  assert.deepEqual(errors, []);
});

for (const [width, height] of [[390, 844], [1440, 900]]) {
  const size = { viewport: { width, height } };
  await scenario('a health answer that is not JSON shows a paused bot as unknown and never as on', width, async ({ stack, open, context }) => {
    stack.pause('SMOKE/TEST', 'M5');
    await context.clock.install();
    const views = [['/', (page) => tile(page, 'Smoke test')], ['/instruments/smoke-test?granularity=M5', chartBot]];
    const unknown = async (page, bot) => {
      await shows(bot(page), 'Bot state unknown · M5');
      await lacks(page.locator('main'), /Bot (on|paused)/);
      await fits(page);
    };
    const opened = [];
    for (const [path, bot] of views) { const page = await open(path); await shows(bot(page), 'Bot paused · M5'); opened.push([page, bot]); }
    const notJson = (route) => route.fulfill({ status: 200, contentType: 'text/html', body: '<html></html>' });
    await context.route('**/api/v1/health', notJson);
    for (const [page, bot] of opened) {
      await page.clock.fastForward(60_000);
      await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange'))); // the page of the instrument reads again
      await unknown(page, bot);
    }
    for (const [path, bot] of views) await unknown(await open(path), bot);

    const runs = await open('/runs');
    const alert = runs.locator('main [role=alert]').filter({ hasText: 'Cannot reach the control plane: the answer holds no state' });
    await alert.waitFor();
    const problems = runs.getByRole('checkbox', { name: 'Only failed or rejected', exact: true });
    await problems.click();
    await ticked(problems, true);
    await fits(runs);
    await context.unroute('**/api/v1/health', notJson);
    await runs.clock.fastForward(10_000);
    await alert.waitFor({ state: 'detached' });
  }, { ...PAUSE_SETTINGS, bot: { bots: { 'SMOKE/TEST|M5': { enabled: true } } } }, size);

  await scenario('the alert table shows all its rows at once, and no row moves afterwards', width, async ({ stack, open, context }) => {
    const held = Promise.withResolvers();
    await context.route('**/api/v1/desk', async (route) => { await held.promise; await route.fallback(); });
    const page = await open('/alerts#signal-alerts');
    const card = watchersOf(page);
    await shows(card, 'Loading…');
    assert.equal(await card.getByRole('checkbox').count(), 0, 'a row shows before the answer');
    const loading = await card.boundingBox();
    assert.ok(loading.height >= height, `the loading table card is ${loading.height} px high in a window of ${height} px`);
    await card.evaluate((el) => {
      const rows = () => [...el.querySelectorAll('td:first-child')].map((cell) => cell.textContent).join();
      window.orders = [];
      new MutationObserver(() => { if (rows() !== (window.orders.at(-1) ?? '')) window.orders.push(rows()); }).observe(el, { childList: true, subtree: true, characterData: true });
    });
    held.resolve();
    await ready(pairBox(page, 'BTC/USD M5'));
    const all = (await stack.call('GET', '/desk')).instruments.map((i) => i.symbol).sort().join();
    const orders = () => page.evaluate(() => window.orders);
    assert.deepEqual(await orders(), [all], 'the rows do not appear at once in their order');
    await pairBox(page, 'BTC/USD M5').click();
    await says(card, 'status', 'Saved. Signal alerts for BTC/USD M5 are on.');
    assert.deepEqual(await orders(), [all], 'a row moved after a tick');
    await fits(page);
  }, GO_SETTINGS, size);

  await scenario('without the list of instruments the alert table shows the watched ones with working boxes', width, async ({ open, context }) => {
    let answer = (route) => route.fallback();
    await context.route('**/api/v1/desk', (route) => answer(route));
    const page = await open('/settings#theme');
    for (const [gran, next] of [['M1', (route) => route.fulfill({ status: 500, json: { error: 'store down' } })], ['M15', () => {}], ['H1', (route) => route.fulfill({ status: 200, body: 'not JSON' })]]) {
      answer = next;
      await page.goto('about:blank');
      await page.goto(`${BASE}/alerts#signal-alerts`);
      const card = watchersOf(page), alert = card.getByRole('alert').filter({ hasText: 'The instruments could not be read. Reload the page to try again.' });
      await alert.waitFor();
      await ready(pairBox(page, `WTICO/USD ${gran}`)); // the page reads the settings on its own, so the rows and the boxes come after the list of the instruments
      assert.deepEqual(await card.locator('td:first-child').allTextContents(), ['WTICO/USD', 'XAU/USD']);
      const [message, table] = [await alert.boundingBox(), await card.getByRole('table').boundingBox()];
      assert.ok(message.y + message.height <= table.y, 'the message stands below the table');
      await pairBox(page, `WTICO/USD ${gran}`).click();
      await says(card, 'status', `Saved. Signal alerts for WTICO/USD ${gran} are on.`);
      await ticked(pairBox(page, `WTICO/USD ${gran}`), true);
      await fits(page);
    }
  }, GO_SETTINGS, size);

  await scenario('at night a fund has stopped prices only when a fault names it, in both layouts of the Desk', width, async ({ open, context }) => {
    await context.clock.install({ time: '2026-12-30T01:00:00Z' });
    const [spy, qqq] = [FUNDS[2], FUNDS[1]].map((fund) => ({ ...fund, slug: fund.symbol.toLowerCase().replace('/', '-') }));
    const rows = [['XAU/USD', 'Gold'], ['XAG/USD', 'Silver'], ['BCO/USD', 'Brent'], ['WTICO/USD', 'WTI oil']].map(([symbol, name]) => ({ symbol, name, market: 'commodities', slug: symbol.toLowerCase().replace('/', '-') }));
    rows.push(spy, qqq);
    await prepareCandles(context, '*', { open: false });
    await prepareDesk(context, rows);
    let named;
    await context.route('**/api/v1/health', (route) => route.fulfill({ json: { ok: true, mode: 'shadow', halted: false, bots: [],
      degraded: [{ name: 'feed_unreachable', detail: `the candle keeper could not fetch or store ${named.map((symbol) => `${symbol}|M5`).join(', ')}` }] } }));
    await context.addInitScript(() => localStorage.setItem('ms-desk-active', 'off'));
    const page = await open('/');
    for (const look of ['standard', 'split']) {
      await page.evaluate((v) => localStorage.setItem('ms-desk', v), look);
      // more than three stopped instruments share one line on the Desk "Split"
      for (const [stale, faulty, want] of [
        [['XAU/USD', 'XAG/USD', spy.symbol, qqq.symbol], ['XAU/USD'], ['Gold', 'Silver']],
        [['XAU/USD', 'XAG/USD', spy.symbol, qqq.symbol], ['XAU/USD', spy.symbol], ['Gold', 'Silver', look === 'split' ? 'SPY' : spy.name]],
        [rows.map((r) => r.symbol), ['XAU/USD'], 4],
        [rows.map((r) => r.symbol), ['XAU/USD', spy.symbol], 5],
      ]) {
        for (const row of rows) row.stale = stale.includes(row.symbol);
        named = faulty;
        await page.reload();
        await page.locator('.system .msg').waitFor();
        const when = `${look}, ${stale.length} stale, a fault for ${faulty}`;
        if (look === 'standard') {
          await page.locator('.tile').nth(rows.length - 1).waitFor();
          const names = await page.locator('.tile').filter({ has: page.getByText('Price data stopped', { exact: true }) }).getByRole('heading').allTextContents();
          assert.deepEqual(Array.isArray(want) ? names : names.length, want, when);
          continue;
        }
        const needs = page.getByRole('region', { name: 'Needs you', exact: true }).getByRole('listitem');
        await needs.first().waitFor();
        const texts = await needs.allInnerTexts();
        if (!Array.isArray(want)) { assert.deepEqual(texts, [`Price data stopped for ${want} instruments`], when); continue; }
        assert.deepEqual(texts.map((text) => want.find((name) => text.includes(name) && text.includes('Price data stopped')) ?? text), want, when);
      }
      await fits(page);
    }
  }, GO_SETTINGS, size);
}

await browser.close();
if (failed) { console.error(`${failed} scenario(s) failed`); process.exitCode = 1; }
