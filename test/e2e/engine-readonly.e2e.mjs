// Refused saves on the legacy dashboard: the engine is read-only for settings,
// strategies and memories, so each control that saves must show the refusal
// beside itself, put the stored value back and keep the keyboard focus.
// Same lane as walkthrough.e2e.mjs: `npm run test:e2e`, skipped without Playwright.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { EventEmitter, on } from 'node:events';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { buildServer } from '../../scripts/signal-server.mjs';
import { storeCandles, withDb } from '../../scripts/supertrend.mjs';
import { activateStrategy, saveStrategy } from '../../scripts/strategies.mjs';
import { listMemories, saveMemory } from '../../scripts/memories.mjs';
import { botConfig, markToMarket, openPosition, portfolioView } from '../../scripts/portfolio.mjs';

let webkit = null;
try { ({ webkit } = await import('playwright')); } catch { /* skips below */ }
const skip = webkit ? false : 'Playwright not installed (dev/e2e only)';

const WTI = 'WTICO/USD';
const CFG = botConfig({ bot: { riskPct: 100 } });
const PROMPT = 'Follow the flip with a stop beyond the line, hold when unclear.';

// A halted portfolio, one bot, one memory and two strategies, all synthetic.
async function withDashboard(storesReadOnly, fn) {
  const dir = mkdtempSync(join(tmpdir(), 'e2e-ro-'));
  const dbPath = join(dir, 'candles.db');
  const settingsPath = join(dir, 'settings.json');
  writeFileSync(settingsPath, JSON.stringify({ watchers: `${WTI}|M15`, bot: { bots: { [`${WTI}|M5`]: { enabled: true, riskPct: 2, strategyName: 'kept' } } } }));
  activateStrategy(dbPath, saveStrategy(dbPath, { name: 'kept', prompt: PROMPT }).id);
  saveStrategy(dbPath, { name: 'kept', prompt: `${PROMPT} Second version.` });
  activateStrategy(dbPath, saveStrategy(dbPath, { name: 'other', prompt: PROMPT }).id);
  saveStrategy(dbPath, { name: 'other', prompt: `${PROMPT} Second version.` });
  saveMemory(dbPath, { content: 'Kept rule.', weight: 4, source: 'manual' });
  openPosition(dbPath, CFG, { instrument: WTI, side: 'long', notional: 90000, price: 87 });
  markToMarket(dbPath, CFG, { [WTI]: 1 });
  const stores = () => ({
    file: readFileSync(settingsPath, 'utf8'),
    halted: portfolioView(dbPath, CFG).halted,
    ...withDb(dbPath, (db) => ({ strategies: db.prepare('SELECT * FROM strategies ORDER BY id').all(), memories: db.prepare('SELECT * FROM memories ORDER BY id').all() })),
  });
  const server = buildServer({ dbPath, settingsPath, fetcher: null, storesReadOnly });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  let browser;
  try {
    browser = await webkit.launch({ headless: true });
    await fn({ browser, base: `http://127.0.0.1:${server.address().port}`, dbPath, settingsPath, stores });
  } finally {
    if (browser) await browser.close();
    await new Promise((r) => server.close(r));
    rmSync(dir, { recursive: true, force: true });
  }
}

async function openPage(browser, base, [width, height] = [1440, 900]) {
  const p = await browser.newPage({ viewport: { width, height } });
  p.setDefaultTimeout(10000);
  p.on('dialog', (d) => d.accept());
  await p.goto(`${base}/?instrument=WTICO%2FUSD&granularity=M5`, { waitUntil: 'networkidle' });
  return p;
}
const openTab = async (p, tab) => {
  if (!await p.evaluate(() => document.getElementById('cfgdlg').open)) await p.click('#cfgbtn');
  await p.click(`#cfgTabs button[data-tab=${tab}]`);
};
const openBot = async (p, tab) => {
  await p.click('#rail .railcfg');
  await p.click(`#bmTabs button[data-tab=${tab}]`);
};
// previews a strategy that this bot does not use, so both assign buttons are available
const openOther = async (p) => {
  await openBot(p, 'strategy');
  await p.selectOption('#bmStratSel', 'other');
  await p.locator('#bmVersions .bmAssign').waitFor();
};
const closeDialog =(p) => p.evaluate(() => document.querySelector('dialog[open]')?.close());

// Each entry changes one control by keyboard. `region` finds the message when it is not right after the control.
const press = (key) => (p) => p.keyboard.press(key);
const type = (text) => async (p) => { await p.keyboard.press('ControlOrMeta+A'); await p.keyboard.type(text); await p.keyboard.press('Enter'); };
const CONTROLS = [
  { name: 'alert toggle', sel: '#watchBtn', act: press('Enter') },
  { name: 'indicator toggle', sel: '#indpanel input[data-ind=ema]', act: press('Space'), region: '#indpanel + .saveErr' },
  { name: 'info overlays', open: (p) => openTab(p, 'adv'), sel: '#f-infoToggle', act: press('Space') },
  { name: 'settings form', open: (p) => openTab(p, 'adv'), sel: '#cfg .cfgfoot button', act: press('Enter') },
  // a textarea reports its change when the focus leaves it
  { name: 'memory edit', open: (p) => openTab(p, 'global'), sel: '.memcontent', act: async (p) => { await p.keyboard.type('Changed. '); await p.keyboard.press('Tab'); }, focus: '.memweight' },
  { name: 'memory weight', open: (p) => openTab(p, 'global'), sel: '.memweight', act: type('1') },
  { name: 'memory archive', open: (p) => openTab(p, 'global'), sel: '.memarchive', act: press('Enter') },
  { name: 'memory add', open: (p) => openTab(p, 'global'), sel: '#memNewContent', act: type('New rule.'), region: '#memAddErr', keeps: 'New rule.' },
  { name: 'memory add button', open: async (p) => { await openTab(p, 'global'); await p.fill('#memNewContent', 'New rule.'); }, sel: '#memAddBtn', act: press('Enter'), region: '#memAddErr' },
  { name: 'halt reset', open: (p) => p.click('#pfBtn'), sel: '#haltReset', act: press('Enter') },
  { name: 'bot enabled', open: (p) => openBot(p, 'setup'), sel: '#bmEnabled', act: press('Space') },
  { name: 'bot risk', open: (p) => openBot(p, 'setup'), sel: '#bmRisk', act: type('9') },
  { name: 'bot kill switch', open: async (p) => { await openBot(p, 'setup'); await p.click('#bm-setup details summary'); }, sel: '#bmKill', act: type('30') },
  { name: 'instrument allocation', open: (p) => openBot(p, 'setup'), sel: '#bmAlloc', act: type('40') },
  { name: 'instrument leverage', open: (p) => openBot(p, 'setup'), sel: '#bmLev', act: type('5') },
  { name: 'bot removal', open: (p) => openBot(p, 'setup'), sel: '#bmRemove', act: press('Enter') },
  { name: 'strategy activation', open: (p) => openBot(p, 'strategy'), sel: '#bmVersions .bmActivate', act: press('Enter') },
  { name: 'strategy assignment', open: openOther, sel: '#bmAssignBtn', act: press('Enter') },
  { name: 'strategy version assignment', open: openOther, sel: '#bmVersions .bmAssign', act: press('Enter') },
  { name: 'strategy draft', open: (p) => openBot(p, 'strategy'), sel: '#bmSaveVersion', act: press('Enter'), region: '#bmEditErr' },
  { name: 'strategy draft with activation', open: (p) => openBot(p, 'strategy'), sel: '#bmSaveActivate', act: press('Enter'), region: '#bmEditErr' },
];

test('a refused save shows its reason beside every control, restores the value and keeps the focus', { skip }, async (t) => {
  await withDashboard(true, async ({ browser, base, stores }) => {
    const before = stores();
    for (const size of [[1440, 900], [390, 844]]) {
      const p = await openPage(browser, base, size);
      const errs = [];
      p.on('pageerror', (e) => errs.push(e.message));
      for (const c of CONTROLS) {
        await t.test(`${c.name} at ${size[0]} px`, async () => {
          await c.open?.(p);
          const el = p.locator(c.sel).first();
          await el.waitFor();
          const state = () => el.evaluate((n) => ({ text: n.tagName === 'BUTTON' ? n.textContent : null, value: n.value, checked: n.checked }));
          const stored = await state();
          await el.focus();
          await c.act(p);
          const region = c.region ? p.locator(c.region) : el.locator('xpath=following-sibling::*[1]');
          await region.filter({ hasText: 'Market Signals console' }).waitFor();
          assert.equal(await region.getAttribute('role'), 'alert');
          assert.match(await region.textContent(), /^Not saved\./);
          const box = await region.boundingBox();
          assert.ok(box.x >= 0 && box.x + box.width <= size[0], `the message fits the width: ${JSON.stringify(box)}`);
          assert.deepEqual(await state(), c.keeps ? { ...stored, value: c.keeps } : stored, 'the control shows the stored value again');
          assert.ok(await p.locator(c.focus ?? c.sel).first().evaluate((n) => n === document.activeElement), 'the keyboard focus stays');
          assert.equal(await p.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1), false, 'no horizontal overflow');
          await closeDialog(p);
        });
      }
      assert.equal(await p.evaluate(() => document.body.classList.contains('info-on')), false, 'refused info overlays stay off');
      assert.deepEqual(errs, []);
      await p.close();
    }
    assert.deepEqual(stores(), before, 'the file, both tables and the halt are unchanged');
  });
});

test('at 390 px the indicator refusal shows under the toggles and leaves the chart in place', { skip }, async () => {
  await withDashboard(true, async ({ browser, base, dbPath }) => {
    const now = Math.floor(Date.now() / 300e3) * 300e3;
    storeCandles(dbPath, WTI, 'M5', Array.from({ length: 80 }, (_, i) => {
      const open = 87 + Math.sin(i / 6);
      return { time: new Date(now - (80 - i) * 300e3).toISOString(), open, high: open + 0.2, low: open - 0.2, close: open + 0.1, volume: 100 };
    }));
    const p = await openPage(browser, base, [390, 844]);
    await p.locator('#quote').waitFor();
    // two frames: Chart.js applies a changed container size in the next frame
    const boxes = () => p.evaluate(async () => {
      for (let i = 0; i < 2; i++) await new Promise(requestAnimationFrame);
      return Object.fromEntries(['wrap', 'indpanel', 'chart', 'quote'].map((id) => {
        const { top, bottom } = document.getElementById(id).getBoundingClientRect();
        return [id, { top: top + scrollY, bottom: bottom + scrollY }];
      }));
    });
    const before = await boxes();
    assert.ok(before.chart.bottom - before.chart.top > 100, 'the chart is drawn');
    await p.focus('#indpanel input[data-ind=ema]');
    await p.keyboard.press('Space');
    const region = p.locator('#indpanel + .saveErr[role=alert]');
    await region.filter({ hasText: 'Not saved.' }).waitFor();
    assert.deepEqual(await boxes(), before, 'the refusal moves neither the chart nor the quote strip');
    const msg = await region.evaluate((n) => {
      const r = n.getBoundingClientRect();
      const inside = [r.top + 2, r.bottom - 2].map((y) => document.elementFromPoint(r.left + r.width / 2, y) === n);
      return { inside, top: r.top + scrollY, bottom: r.bottom + scrollY };
    });
    assert.ok(msg.top >= before.indpanel.bottom && msg.top - before.indpanel.bottom < 12, 'the message is right under the toggles');
    assert.ok(msg.bottom <= before.wrap.bottom, 'the message ends inside the chart box');
    assert.deepEqual(msg.inside, [true, true], 'nothing covers the message');
  });
});

test('a save without a server answer is shown as not saved', { skip }, async () => {
  await withDashboard(true, async ({ browser, base }) => {
    const p = await openPage(browser, base);
    await p.route('**/api/settings', (route) => route.abort());
    await p.focus('#watchBtn');
    await p.keyboard.press('Enter');
    await p.getByText('Not saved. The server did not answer.').waitFor();
    assert.match(await p.textContent('#watchBtn'), /muted/);

    await p.unroute('**/api/settings'); // the bot dialog reads the settings
    await openBot(p, 'strategy');
    const editErr = p.locator('#bmEditErr');
    const onPost = (answer) => (route) => (route.request().method() === 'POST' ? answer(route) : route.continue());
    await p.route('**/api/strategies', onPost((route) => route.abort()));
    await p.click('#bmSaveVersion');
    await editErr.filter({ hasText: 'Not saved. The server did not answer.' }).waitFor();

    // the version is stored, then the activation gets no answer
    await p.route('**/api/strategies', onPost((route) => route.fulfill({ json: { ok: true, strategy: { id: 2 } } })));
    await p.route('**/api/strategies/activate', (route) => route.abort());
    await p.click('#bmSaveActivate');
    await editErr.filter({ hasText: 'The version is saved but not activated. The server did not answer.' }).waitFor();
  });
});

// Holds every settings save until the test answers it, so the order of the answers is fixed.
async function holdSaves(p) {
  const bus = new EventEmitter();
  const saves = on(bus, 'save'); // buffers the saves that nobody waits for yet
  await p.route('**/api/settings', (route) => (route.request().method() === 'POST' ? bus.emit('save', route) : route.continue()));
  return async (body) => {
    const { value: [route] } = await saves.next();
    await route.fulfill({ json: body });
  };
}

test('two fast changes of one control end on the stored value', { skip, timeout: 60000 }, async () => {
  await withDashboard(false, async ({ browser, base }) => {
    const p = await openPage(browser, base);
    const answer = await holdSaves(p);
    const refuse = async (error) => { await answer({ ok: false, error }); await p.locator('.saveErr', { hasText: error }).waitFor(); };
    const twice = (sel) => p.locator(sel).evaluate((n) => { n.click(); n.click(); });

    const ema = '#indpanel input[data-ind=ema]';
    const stored = await p.isChecked(ema);
    await twice(ema);
    await refuse('first refusal');
    assert.equal(await p.isChecked(ema), stored);
    await refuse('second refusal');
    assert.equal(await p.isChecked(ema), stored, 'both toggles were refused');

    // the first change is stored, the second is refused
    await openTab(p, 'adv');
    await twice('#f-infoToggle');
    await answer({ ok: true });
    await p.waitForFunction(() => document.body.classList.contains('info-on'));
    await refuse('info refusal');
    assert.equal(await p.isChecked('#f-infoToggle'), true, 'the stored toggle stays on');
    await closeDialog(p);

    await openBot(p, 'setup');
    await p.locator('#bmLev').evaluate((n) => { for (const v of ['5', '7']) { n.value = v; n.dispatchEvent(new Event('change')); } });
    await answer({ ok: true });
    await p.locator('#bmSaved', { hasText: 'saved' }).waitFor();
    await refuse('leverage refusal');
    assert.equal(await p.inputValue('#bmLev'), '5', 'the stored value, and not the one typed during the save');
    assert.equal(await p.textContent('#bmSaved'), '', 'no earlier "saved" beside the refusal');
  });
});

test('a new attempt clears the status text of the earlier one', { skip, timeout: 60000 }, async () => {
  await withDashboard(false, async ({ browser, base }) => {
    const p = await openPage(browser, base);
    const answer = await holdSaves(p);
    await openTab(p, 'adv');
    await p.click('#cfg .cfgfoot button');
    await answer({ ok: false, error: 'form refusal' });
    const formErr = p.locator('#cfg .cfgfoot .saveErr');
    await formErr.filter({ hasText: 'form refusal' }).waitFor();
    await p.fill('#f-cycleMinutes', '{');
    await p.click('#cfg .cfgfoot button');
    await p.locator('#saved', { hasText: 'invalid JSON' }).waitFor();
    assert.equal(await formErr.textContent(), '', 'the old refusal is gone');
    await closeDialog(p);

    await openBot(p, 'setup');
    await p.click('#bmEnabled');
    await answer({ ok: true });
    await p.locator('#bmSaved', { hasText: 'saved' }).waitFor();
    await p.click('#bmEnabled');
    await answer({ ok: false, error: 'bot refusal' });
    await p.locator('.saveErr', { hasText: 'bot refusal' }).waitFor();
    assert.equal(await p.textContent('#bmSaved'), '');
  });
});

test('an activation whose assign fails shows the version as active and offers the assign again', { skip }, async () => {
  await withDashboard(false, async ({ browser, base, dbPath, settingsPath }) => {
    const p = await openPage(browser, base);
    const before = readFileSync(settingsPath, 'utf8');
    await p.route('**/api/settings', (route) => (route.request().method() === 'POST' ? route.fulfill({ json: { ok: false, error: 'assign refusal' } }) : route.continue()));
    const active = () => withDb(dbPath, (db) => db.prepare("SELECT version FROM strategies WHERE name='other' AND active=1").all().map((r) => r.version));
    const showsActive = async (version) => {
      const row = p.locator('#bmVersions .botrow', { hasText: `v${version} ·` });
      const msg = row.locator('.saveErr');
      await msg.filter({ hasText: 'The version is active, but the bot change failed. assign refusal' }).waitFor();
      assert.match(await row.textContent(), /active/);
      assert.equal(await p.locator('#bmVersions b').count(), 1, 'one active version in the list');
      assert.ok(await row.locator('.bmAssign').evaluate((n) => n === document.activeElement), 'the focus is on the retry');
      assert.deepEqual(active(), [version]);
    };
    await openOther(p);
    await p.click('#bmVersions .bmActivate');
    await showsActive(2);
    await p.click('#bmSaveActivate');
    await showsActive(3);
    assert.equal(readFileSync(settingsPath, 'utf8'), before);
  });
});

test('with writes on, the same controls save and show no refusal', { skip }, async () => {
  await withDashboard(false, async ({ browser, base, dbPath, settingsPath, stores }) => {
    const p = await openPage(browser, base);
    const settings = () => JSON.parse(readFileSync(settingsPath, 'utf8'));
    // the response arrives after the write, so the stores are current then
    const saving = async (path, fn) => { await Promise.all([p.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith(path) && r.status() === 200), fn()]); };

    await saving('/api/settings', () => p.click('#watchBtn'));
    assert.match(settings().watchers, /WTICO\/USD\|M5/);
    await p.locator('#watchBtn', { hasText: 'alerts: on' }).waitFor();

    await openTab(p, 'adv');
    await saving('/api/settings', () => p.click('#f-infoToggle'));
    assert.equal(settings().info, true);
    await p.waitForFunction(() => document.body.classList.contains('info-on'));

    await openTab(p, 'global');
    await p.fill('.memcontent', 'Changed rule.');
    await saving('/api/memories', () => p.keyboard.press('Tab'));
    assert.equal(listMemories(dbPath)[0].content, 'Changed rule.');
    await closeDialog(p);

    await p.click('#pfBtn');
    await saving('/api/settings', () => p.click('#haltReset'));
    assert.equal(stores().halted, false);
    await p.locator('#haltBanner').waitFor({ state: 'hidden' });
    await closeDialog(p);

    await openBot(p, 'setup');
    await p.fill('#bmLev', '5');
    await saving('/api/settings', () => p.keyboard.press('Tab'));
    assert.equal(settings().bot.leverage[WTI], 5);
    await saving('/api/settings', () => p.click('#bmEnabled'));
    assert.equal(settings().bot.bots[`${WTI}|M5`].enabled, false);
    await p.locator('#bmSaved', { hasText: 'saved' }).waitFor();
    await saving('/api/settings', () => p.click('#bmRemove'));
    assert.deepEqual(settings().bot.bots, {});
    await p.locator('#botdlg').waitFor({ state: 'hidden' });

    assert.equal(await p.locator('.saveErr:not(:empty)').count(), 0);
  });
});
