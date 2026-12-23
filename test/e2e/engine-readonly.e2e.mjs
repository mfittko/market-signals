// Refused saves on the legacy dashboard: the engine is read-only for settings,
// strategies and memories, so each control that saves must show the refusal
// beside itself, put the stored value back and keep the keyboard focus.
// Same lane as walkthrough.e2e.mjs: `npm run test:e2e`, skipped without Playwright.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { buildServer } from '../../scripts/signal-server.mjs';
import { withDb } from '../../scripts/supertrend.mjs';
import { activateStrategy, saveStrategy } from '../../scripts/strategies.mjs';
import { listMemories, saveMemory } from '../../scripts/memories.mjs';
import { botConfig, markToMarket, openPosition, portfolioView } from '../../scripts/portfolio.mjs';

let webkit = null;
try { ({ webkit } = await import('playwright')); } catch { /* skips below */ }
const skip = webkit ? false : 'Playwright not installed (dev/e2e only)';

const WTI = 'WTICO/USD';
const CFG = botConfig({ bot: { riskPct: 100 } });
const PROMPT = 'Follow the flip with a stop beyond the line, hold when unclear.';

// A halted portfolio, one bot, one memory and two strategy versions, all synthetic.
async function withDashboard(storesReadOnly, fn) {
  const dir = mkdtempSync(join(tmpdir(), 'e2e-ro-'));
  const dbPath = join(dir, 'candles.db');
  const settingsPath = join(dir, 'settings.json');
  writeFileSync(settingsPath, JSON.stringify({ watchers: `${WTI}|M15`, bot: { bots: { [`${WTI}|M5`]: { enabled: true, riskPct: 2, strategyName: 'kept' } } } }));
  activateStrategy(dbPath, saveStrategy(dbPath, { name: 'kept', prompt: PROMPT }).id);
  saveStrategy(dbPath, { name: 'kept', prompt: `${PROMPT} Second version.` });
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
const closeDialog = (p) => p.evaluate(() => document.querySelector('dialog[open]')?.close());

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
  { name: 'halt reset', open: (p) => p.click('#pfBtn'), sel: '#haltReset', act: press('Enter') },
  { name: 'bot enabled', open: (p) => openBot(p, 'setup'), sel: '#bmEnabled', act: press('Space') },
  { name: 'bot risk', open: (p) => openBot(p, 'setup'), sel: '#bmRisk', act: type('9') },
  { name: 'instrument leverage', open: (p) => openBot(p, 'setup'), sel: '#bmLev', act: type('5') },
  { name: 'bot removal', open: (p) => openBot(p, 'setup'), sel: '#bmRemove', act: press('Enter') },
  { name: 'strategy activation', open: (p) => openBot(p, 'strategy'), sel: '#bmVersions .bmActivate', act: press('Enter') },
  { name: 'strategy draft', open: (p) => openBot(p, 'strategy'), sel: '#bmSaveVersion', act: press('Enter'), region: '#bmEditErr' },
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

test('a save without a server answer is shown as not saved', { skip }, async () => {
  await withDashboard(true, async ({ browser, base }) => {
    const p = await openPage(browser, base);
    await p.route('**/api/settings', (route) => route.abort());
    await p.focus('#watchBtn');
    await p.keyboard.press('Enter');
    await p.getByText('Not saved. The server did not answer.').waitFor();
    assert.match(await p.textContent('#watchBtn'), /muted/);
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
