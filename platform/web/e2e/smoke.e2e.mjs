// Route-family smoke of the built console. It drives every page under app/ in WebKit at a
// desktop and a phone width, in light and dark, reads the height of each control, and measures the layout of each page at
// nine widths and two sizes of a phone in landscape, against a running console (next start) that proxies /api/v1 to an isolated Go API.
// No engine runs, and no page may name one as a live source. The two routes
// that need the market data provider are answered from fixtures/market-data.json inside the browser. Label checks read the mode chip
// on / and /runs and the execution text, snapshot source and proposal text on the run page. One more check answers one
// run detail with a malformed body and expects the compatibility error on the run page. The catalogue checks read
// focus outlines, running animations and api requests; the archive checks drive the confirmation
// dialog of /strategies with the keyboard against stubbed strategy routes. The bot use check reads the filters, the
// row and the Archive button of a strategy that only a paper bot uses. Two more checks of that page read the results in the
// list, the verdicts on a phone and the words of the coach. The tab check drives the history tabs of the
// instrument page, and three layout checks measure the run chart labels, the card gap on /runs and the version buttons.
// The monitor check answers the health route and reads the Last position check stat and the condition chips on /runs.
// The alert rule checks read the rule states on /alerts and change one rule through the isolated Go API.
// The last checks read the menu, the phone layout, colours and filter of a stubbed alert feed, the 24-hour times, the
// held times, the field size on a touch device, the focus below the sticky menu, the position of both
// chart tooltips and a long tool argument, then runs without a decision, rejected runs, the place of the health card,
// the reasons on the position page, the last run of each agent, the size of the filter label of /runs, the timeframe of
// the chart links of a position, the contrast of the copilot placeholder, the alert line and the bar mark of an alert
// link, the names of the verdicts, the signals table on a phone and the bot label of the instrument page. The stream
// checks replace EventSource and refuse the event stream of a page. The Desk checks answer the routes of the Desk with
// six markets and read the header, the status line, the marks, the order and the height of the tiles, the controls and
// the market filter on a phone, the colours of the results, the messages, the next step without a bot or agent, the search and the list.
// Two more Desk checks open 64 instruments and count the requests of those near the screen, away from it and after a return. The
// checks of the Desk "Split" open 64 instruments with prepared answers and read its sections, categories, texts, parts, prices, search and requests
// in each of the four views, and compare the size of the rows and tiles before and after the answers, then the choice, the heights, the candles and the timeframe of the views, and the marks, facts and places of the tiles,
// the end and the columns of the lines of "Slim" after each change of the width, the tap area of the stars on a phone,
// and at last the order that rests, its button, and the way back from an instrument. The
// landscape checks measure the charts, the menu, the editor of /strategies and the rows above the content, and read
// the text size declarations of the served styles. One check reads the columns and the line lengths on wide screens. One
// check measures the page Bots and each tab of the Settings page, one follows the links to a tab, and one
// measures the Desk and the instrument page in every design. One check measures the timeframe buttons with and without the dot of the
// signal alerts. One check compares the headings of number columns with their
// figures in the design Ledger, and one reads the sizes of headings and footnote marks in a Markdown answer. The checks of failed reads
// read what the Desk, the instrument page and the position page keep and say. The copilot checks measure its panel and its button
// at twelve sizes on nine pages, and the bar and the strip of a voice conversation on two, and compare the layout of a page beside it with the one of a narrower window.
// The search checks hold the answers of the api and read both layouts of the Desk before and after them.
// One check opens four unknown addresses in English and in German.
//   E2E_BASE_URL  console origin (default http://127.0.0.1:13000)
//   E2E_OUT       failure artifacts: one screenshot per failing page and failures.jsonl; each run
//                 deletes the failures.jsonl and *.png files there and nothing else
//   PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH  another WebKit build (default: the one Playwright pins)
// Exits non-zero on any failure. A missing browser is a failure, never a skip.
import { mkdirSync, readFileSync, readdirSync, appendFileSync, rmSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';
import { webkit } from 'playwright';
import { LOOKS } from '../lib/theme.ts';
import { replaceVoice } from './fixtures/voice.mjs';

const here = dirname(fileURLToPath(import.meta.url));
const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
// the checks run once no /api/v1 request (the long-lived stream aside) has been in flight for QUIET_MS
const QUIET_MS = 500;
const SETTLE_CAP_MS = 15000;
const VIEWPORTS = { desktop: { width: 1440, height: 900 }, phone: { width: 390, height: 844 } };
const LANDSCAPE = { 'a landscape phone': { width: 844, height: 340 }, 'a small landscape phone': { width: 667, height: 320 } };
const THEMES = ['light', 'dark'];
// each range between two layout limits of globals.css, the narrowest phone, and the phones in landscape
const LAYOUT_SIZES = [...[320, 390, 559, 768, 901, 1001, 1440, 1600, 2200].map((width) => ({ ...VIEWPORTS.desktop, width })), ...Object.values(LANDSCAPE)];
// phones, tablets and a portrait screen, laptops and wide screens
const COPILOT_SIZES = [[320, 568], [390, 844], [844, 340], [667, 320], [768, 1024], [1024, 768], [1080, 1920], [1280, 800], [1440, 900], [1728, 1000], [2560, 1300], [3440, 1440]].map(([width, height]) => ({ width, height }));
// the recovery line of every contract error; an unstubbed page that shows it failed to parse an api response
const CONTRACT_RECOVERY = 'Rebuild and restart the console and the api from one commit.';
const fixture = JSON.parse(readFileSync(join(here, 'fixtures/market-data.json'), 'utf8'));
const evaluation = JSON.parse(readFileSync(join(here, 'fixtures/evaluation.json'), 'utf8'));

const getJSON = async (path) => {
  const res = await fetch(BASE + path);
  if (!res.ok) throw new Error(`GET ${path} answered ${res.status}`);
  return res.json();
};

// Every route family under app/ with a page.tsx, mapped to a concrete URL from the seeded data.
const ROUTES = {
  '/': async () => '/',
  '/alerts': async () => '/alerts',
  '/bots': async () => '/bots',
  '/catalogue': async () => '/catalogue',
  '/evaluation': async () => '/evaluation',
  '/instruments/[slug]': async () => '/instruments/smoke-test',
  '/portfolio': async () => '/portfolio',
  '/portfolio/alpaca': async () => '/portfolio/alpaca', // without an account; alpaca.e2e.mjs checks the other states
  '/positions/[id]': async () => {
    const { positions } = await getJSON('/api/v1/positions?limit=50');
    const p = positions.find((x) => x.instrument === 'SMOKE/TEST');
    if (!p) throw new Error('no seeded SMOKE/TEST position; run e2e/seed.sh first');
    return `/positions/${p.id}`;
  },
  '/runs': async () => '/runs',
  '/runs/coverage': async () => '/runs/coverage',
  '/runs/[id]': async () => {
    const { runs } = await getJSON('/api/v1/runs?limit=50');
    const r = runs.find((x) => x.agentId === 'smoke-mock' && x.event === 'flip');
    if (!r) throw new Error('no seeded smoke-mock flip run; run e2e/seed.sh first');
    return `/runs/${r.id}`;
  },
  '/settings': async () => '/settings',
  '/strategies': async () => '/strategies',
};

const appRoutes = readdirSync(join(here, '../app'), { recursive: true })
  .filter((f) => f === 'page.tsx' || f.endsWith('/page.tsx'))
  .map((f) => '/' + dirname(f).replace(/^\.$/, ''))
  .sort();
const missing = appRoutes.filter((r) => !(r in ROUTES));
const stale = Object.keys(ROUTES).filter((r) => !appRoutes.includes(r));
if (missing.length || stale.length) {
  throw new Error(`route list out of date: add ${JSON.stringify(missing)}, remove ${JSON.stringify(stale)}`);
}

// Preconditions: the built console answers and its proxy reaches the API with an online worker.
const home = await fetch(BASE + '/');
if (home.status !== 200) throw new Error(`console ${BASE}/ answered ${home.status}`);
const health = await getJSON('/api/v1/health');
if (!health.stats?.workers?.some((w) => w.online)) throw new Error('no online worker via the console proxy');
if (health.halted !== false) throw new Error('the paper account is missing or halted; start the api on a new database and run e2e/seed.sh first');
console.log(`console ${BASE} answered 200; /api/v1/health reports an online worker and a seeded paper account`);

const targets = Object.fromEntries(await Promise.all(Object.entries(ROUTES).map(async ([k, f]) => [k, await f()])));

// The labels of stored engine records, the only texts that may name an engine.
const STORED_ENGINE = /engine decision|(?:agrees with|differs from) engine|agreed with the engine|engine (?:stop|target|opened|decided)\b|queued by engine/gi;
// only the run page has the card "Market data at the time", whose Taken line ends with the source
const SNAPSHOT_SOURCE = /· engine$/i;
// stubbed paths below /api/v1
const STUBBED = /^https?:\/\/[^/]+\/api\/v1\/instruments\/[^/]+\/(?:live|price)(?:\?|$)/;
const stubKey = (method, path) => `${method} ${path.replace(/^\/instruments\/[^/]+\//, '/instruments/*/')}`;

const runPath = targets['/runs/[id]'];
// the seeded flip run succeeded, so its detail page has a validation, an engine snapshot and the mock proposal
const TEXT_CHECKS = [
  { path: '/', text: 'Paper trading only', exact: true },
  { path: '/runs', text: 'Paper trading only', exact: true },
  { path: runPath, text: 'not executed', exact: false },
  // "engine" shows in many places; the card "Market data at the time" ends its Taken line with the source
  { path: runPath, text: /· engine$/, exact: false },
  { path: runPath, text: 'follow the sell flip; stop beyond the supertrend line, target 1.5R', exact: false },
  { path: '/evaluation', text: 'All instruments · paper account', exact: true },
  { path: '/strategies', text: 'Agents and paper bots judge entries with the active version of their strategy. Saving adds a new version and makes it active. Older versions stay, so any change can be rolled back.', exact: true },
];

// WebKit on macOS skips buttons on a plain Tab unless the system setting for keyboard navigation is on
const TAB = process.platform === 'darwin' ? 'Alt+Tab' : 'Tab';
const expect = (ok, msg) => { if (!ok) throw new Error(msg); };
const focused = (locator) => locator.evaluate((el) => el === document.activeElement);
const tabTo = async (page, locator) => {
  await locator.waitFor({ timeout: SETTLE_CAP_MS });
  for (let i = 0; i < 80; i++) {
    if (await focused(locator)) return;
    await page.keyboard.press(TAB);
  }
  throw new Error(`Tab never reached ${locator}`);
};
// Runs in the page and returns one text for each layout fault: a page that scrolls sideways, a control whose text is wider than
// its box, a control that a parent with hidden overflow cuts off, two controls that overlap, and a chart that is higher than
// the screen together with its toolbar, which stands above it in the same box. A box that can scroll, and an ellipsis
// from left to right, only limit what is visible. One pixel is for the rounding of the positions. The bubble of the copilot
// and the strip of a voice conversation stand over the page on purpose. A copilot that covers the page leaves only its own controls, and it never scrolls sideways.
const layoutFaults = async () => {
  for (let i = 0; i < 2; i++) await new Promise(requestAnimationFrame); // the charts follow a new width one frame later
  const faults = new Set();
  const { scrollWidth } = document.documentElement;
  if (scrollWidth > innerWidth) faults.add(`the page is ${scrollWidth} px wide`);
  for (const chart of document.querySelectorAll('svg[role="img"]')) {
    const high = chart.getBoundingClientRect().bottom - chart.parentElement.getBoundingClientRect().top;
    if (high > innerHeight) faults.add(`the chart with its toolbar is ${Math.round(high)} px high on a screen of ${innerHeight} px`);
  }
  const name = (el) => `${el.tagName.toLowerCase()} "${(el.getAttribute('aria-label') ?? el.textContent).replace(/\s+/g, ' ').trim().slice(0, 60)}"`;
  // Limits the box to what the parents from `el` up to `end` show of it. `cut` gets each parent that hides a part for good.
  const visible = ({ left, right, top, bottom }, el, end, cut) => {
    const box = { left, right, top, bottom };
    for (; el && el !== end; el = el.parentElement) {
      const style = getComputedStyle(el), r = el.getBoundingClientRect();
      for (const [from, to, overflow] of [['left', 'right', style.overflowX], ['top', 'bottom', style.overflowY]]) {
        if (overflow === 'visible') continue;
        const over = Math.max(r[from] - box[from], box[to] - r[to]);
        if (over > 1 && /hidden|clip/.test(overflow) && !(from === 'left' && style.textOverflow === 'ellipsis')) cut(el, over);
        box[from] = Math.max(box[from], r[from]);
        box[to] = Math.min(box[to], r[to]);
      }
    }
    return box;
  };
  const parts = (node) => [...node.getClientRects()].filter((r) => r.width > 1 && r.height > 1);
  const copilot = document.querySelector('.copilot:not([hidden])');
  for (const el of copilot ? [copilot, ...copilot.querySelectorAll('.copilot-body, .chat-log')] : []) if (el.scrollWidth > el.clientWidth) faults.add(`${el.className} is ${el.scrollWidth - el.clientWidth} px wider than its box`);
  const controls = [...(document.querySelector('.page[inert]') ? copilot : document).querySelectorAll('button, a[href], summary, input, select, textarea, .chip, .pill, .tool, .bot-on')]
    .filter((el) => el.checkVisibility({ visibilityProperty: true }) && !el.closest('.sr-only') && !(el.matches('.copilot-button') && getComputedStyle(el).position === 'fixed'));
  const boxes = controls.map((el) => {
    const texts = document.createTreeWalker(el, NodeFilter.SHOW_TEXT), own = el.getBoundingClientRect();
    while (texts.nextNode()) {
      const range = document.createRange();
      range.selectNodeContents(texts.currentNode);
      if (texts.currentNode.parentElement.closest('.sr-only')) continue;
      const second = texts.currentNode.parentElement.closest(':is(.slim, .wall) .split-name > .muted');
      if (second && second.getBoundingClientRect().top >= second.parentElement.getBoundingClientRect().bottom) continue; // a second name without room goes away as a whole
      const large = (by) => faults.add(`the text of ${name(el)} is ${by.toFixed(1)} px larger than its box`);
      for (const part of parts(range)) {
        const box = visible(part, texts.currentNode.parentElement, el.parentElement, (_, over) => large(over));
        const over = Math.max(own.left - box.left, box.right - own.right);
        if (over > 1) large(over);
      }
    }
    return parts(el).map((part) => visible(part, el.parentElement, document.body, (parent, over) => faults.add(`${name(el)} is cut off by ${over.toFixed(1)} px in ${parent.tagName.toLowerCase()}.${parent.className}`)))
      .filter((b) => b.right - b.left > 1 && b.bottom - b.top > 1);
  });
  controls.forEach((a, i) => controls.slice(i + 1).forEach((b, j) => {
    if (a.matches('.wall .fav') && b === a.nextElementSibling) return; // the star stands over its own tile on purpose, but over no control in it
    if (a.contains(b) || !a.closest('.voice-strip') !== !b.closest('.voice-strip')) return;
    const over = boxes[i].some((p) => boxes[i + 1 + j].some((q) => Math.min(p.right, q.right) - Math.max(p.left, q.left) > 1 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 1));
    if (over) faults.add(`${name(a)} and ${name(b)} overlap`);
  }));
  return [...faults];
};
// the layout faults of the open page at each size
const measureLayout = async (page, sizes = LAYOUT_SIZES) => {
  const faults = [];
  for (const size of sizes) {
    await page.setViewportSize(size);
    let found = await page.evaluate(layoutFaults);
    // on a loaded machine a chart can render its new width after the first measurement
    if (found.length) found = await page.evaluate(layoutFaults);
    faults.push(...found.map((fault) => `layout at ${size.width} by ${size.height} px: ${fault}`));
  }
  return faults;
};
// runs in the page: the start of the markup of each visible control without an accessible name
const unnamedControls = () => {
  const t = (s) => (s ?? '').replace(/\s+/g, ' ').trim();
  // shortcut: a name heuristic (aria-label, labelledby, label, title, text, alt), not the full accname algorithm; switch to an axe run if it misses real cases
  const named = (el) => {
    if (t(el.getAttribute('aria-label')) || t(el.getAttribute('title'))) return true;
    const by = el.getAttribute('aria-labelledby');
    if (by && by.split(/\s+/).some((id) => t(document.getElementById(id)?.textContent))) return true;
    if (el.labels && [...el.labels].some((l) => t(l.textContent))) return true;
    if (el.tagName === 'INPUT') return ['submit', 'button', 'reset'].includes(el.type) ? t(el.value) !== '' : t(el.placeholder) !== '';
    if (el.tagName === 'SELECT' || el.tagName === 'TEXTAREA') return t(el.placeholder) !== '';
    return t(el.textContent) !== '' || [...el.querySelectorAll('img[alt]')].some((i) => t(i.alt));
  };
  return [...document.querySelectorAll('a[href], button, input:not([type=hidden]), select, textarea, [role=button], [role=link]')]
    .filter((el) => el.checkVisibility() && !named(el))
    .map((el) => el.outerHTML.slice(0, 120));
};
// Runs in the page: each visible control that is too low, with its height and the start of its markup. Buttons that look like
// a link and the row buttons in the table of versions have no smallest height. The star keeps its own smallest size of
// 28 by 28 px, which this check does not read.
const lowControls = () => [...document.querySelectorAll('button, select, input:not([type=checkbox]), summary, .seg, :is(.nav, .settings-tabs) a')]
  .filter((el) => el.checkVisibility() && !el.matches('.linkish, .fav, .versions button'))
  .map((el) => ({ el, height: el.getBoundingClientRect().height, want: el.matches('.desk-page :is(.seg, select), .settings-tabs > *, .nav a') ? 44 : el.matches('.json summary') ? 24 : 40 }))
  .filter(({ height, want }) => height < want)
  .map(({ el, height, want }) => `${height} px, want ${want}: ${el.outerHTML.slice(0, 120)}`);
// the texts of a chart that touch another text or a mark of a signal
const labelOverlaps = (chart) => chart.evaluate((svg) => {
  const parts = [...svg.querySelectorAll('text, polygon')].map((el) => ({ name: el.textContent || 'mark', text: el.tagName === 'text', box: el.getBoundingClientRect() }));
  return parts.flatMap((a, i) => parts.slice(i + 1).filter((b) => (a.text || b.text) && Math.min(a.box.right, b.box.right) - Math.max(a.box.left, b.box.left) > 1 && Math.min(a.box.bottom, b.box.bottom) - Math.max(a.box.top, b.box.top) > 1).map((b) => `${a.name} and ${b.name}`));
});
// the level labels of a run chart touch nothing and read in the order of their prices
const checkLevels = async (chart, want) => {
  const overlaps = await labelOverlaps(chart);
  expect(!overlaps.length, `labels overlap: ${overlaps.join('; ')}`);
  const order = await chart.getByText(/^(?:agent|engine|price) /).evaluateAll((els) => els.sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top).map((el) => el.textContent.split(' ').pop()));
  expect(order.join() === want, `from top to bottom the labels read ${order}`);
};
const runningAnimations = (page) => page.evaluate(() => document.getAnimations().filter((a) => a.playState === 'running').length);

// Opens /strategies with one unused strategy. Its newest version is 3 and its active version is 2. `archive` answers
// the archive request; the returned `sent` holds the body of each one.
const openStrategies = async (page, archive) => {
  const sent = [];
  let archived = false;
  const version = (v) => ({ version: v, kind: 'prompt-only', prompt: `Prompt ${v}`, active: v === 2, createdBy: 'console', createdAt: '2026-11-20T11:40:00Z' });
  await page.route(/\/api\/v1\/strategies(?:\/|$)/, async (route) => {
    const req = route.request();
    const key = `${req.method()} ${new URL(req.url()).pathname.slice('/api/v1'.length)}`;
    if (key === 'GET /strategies') return route.fulfill({ json: { strategies: [{ name: 'alpha', activeVersion: 2, versions: 3, agents: 0, bots: 0, updatedAt: '2026-11-20T11:40:00Z', archived }] } });
    if (key === 'GET /strategies/alpha') return route.fulfill({ json: { versions: [3, 2, 1].map(version), scopes: [] } });
    if (key !== 'POST /strategies/alpha/archive') return route.fulfill({ status: 501, json: { error: `no stub for ${key}` } });
    const body = req.postDataJSON();
    sent.push(body);
    if (archive.status === 200) archived = body.archived;
    // an instant answer hides that a button disabled for a rendered frame loses the focus
    await new Promise((ok) => setTimeout(ok, 300));
    return route.fulfill(archive);
  });
  await page.goto(BASE + '/strategies', { waitUntil: 'load' });
  const opener = page.getByRole('button', { name: 'Archive', exact: true });
  await tabTo(page, opener);
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'Archive alpha?' });
  await dialog.waitFor({ timeout: SETTLE_CAP_MS });
  return { sent, opener, dialog };
};
const confirmArchive = async (page, dialog) => {
  await tabTo(page, dialog.getByRole('button', { name: 'Archive', exact: true }));
  await page.keyboard.press('Enter');
  await dialog.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
};
const focusOn = (page, name) => page.locator('button:focus', { hasText: name }).waitFor({ timeout: SETTLE_CAP_MS });
// one row of the scoreboard, and an /evaluation answer that holds only such rows
const EVALUATION = BASE + '/api/v1/evaluation';
const scored = (strategyName, strategyDbVersion, more) => ({ ...evaluation.scoreboard[0], strategyId: 1, strategyName, strategyDbVersion, meanR: null, ...more });
const stubScoreboard = (page, scoreboard) => page.route(EVALUATION, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ...evaluation, scoreboard } }));
const expectOneArchive = (sent) => expect(JSON.stringify(sent) === '[{"archived":true,"baseVersion":3}]', `archive requests: ${JSON.stringify(sent)}`);

const PAGE_CHECKS = {
  'catalogue shows every card and the loading, empty, error and stale states': async (page) => {
    await page.goto(BASE + '/catalogue', { waitUntil: 'load' });
    for (const name of ['Buttons', 'Fields', 'Table', 'Pills', 'Chips', 'Messages', 'Dialog', 'Loading state', 'Empty state', 'Error state', 'Stale state']) await page.getByRole('heading', { name, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    for (const text of ['Loading…', 'No signals.', 'Cannot reach the control plane', 'Stale candles']) await page.getByText(text).waitFor({ timeout: SETTLE_CAP_MS });
  },
  'catalogue text fields show the focus outline': async (page) => {
    await page.goto(BASE + '/catalogue', { waitUntil: 'load' });
    for (const name of ['Text', 'Text area']) {
      const field = page.getByRole('textbox', { name, exact: true });
      await tabTo(page, field);
      const outline = await field.evaluate((el) => { const s = getComputedStyle(el); return `${s.outlineStyle} ${s.outlineWidth}`; });
      expect(outline === 'solid 2px', `${name} has the outline ${outline}`);
    }
  },
  'catalogue runs no animation with reduced motion': async (page) => {
    await page.goto(BASE + '/catalogue', { waitUntil: 'load' });
    // the same page without the preference proves that the check can see an animation
    expect(await runningAnimations(page) > 0, 'no animation runs without reduced motion');
    await page.emulateMedia({ reducedMotion: 'reduce' });
    const running = await runningAnimations(page);
    expect(running === 0, `${running} animations run`);
  },
  'archive dialog keeps the focus, and Escape and Cancel send nothing and return it': async (page) => {
    const { sent, opener, dialog } = await openStrategies(page, { status: 200, json: {} });
    expect(await focused(dialog.getByRole('button', { name: 'Cancel' })), 'the dialog did not focus Cancel');
    for (let i = 0; i < 6; i++) {
      await page.keyboard.press(TAB);
      const outside = await page.evaluate(() => {
        const el = document.activeElement;
        return el && el !== document.body && !el.closest('dialog[open]') ? el.outerHTML.slice(0, 120) : null;
      });
      expect(!outside, `Tab ${i + 1} moved the focus to ${outside}`);
    }
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
    expect(await focused(opener), 'the focus did not return to Archive');
    await opener.click();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await dialog.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
    expect(await focused(opener), 'the focus did not return to Archive after a click');
    expect(sent.length === 0, `Escape or Cancel sent ${JSON.stringify(sent)}`);
  },
  'archive dialog confirms once with the loaded base version': async (page) => {
    const { sent, dialog } = await openStrategies(page, { status: 200, json: {} });
    await confirmArchive(page, dialog);
    await page.getByRole('status').filter({ hasText: 'Archived. Find it under the Archived filter.' }).waitFor({ timeout: SETTLE_CAP_MS });
    expectOneArchive(sent);
    await focusOn(page, /^Restore$/);
    await page.keyboard.press('Enter');
    await page.getByRole('status').filter({ hasText: 'Restored.' }).waitFor({ timeout: SETTLE_CAP_MS });
    await focusOn(page, /^Archive$/);
    // a control the operator reaches while the request runs keeps the focus
    await page.keyboard.press('Enter');
    await confirmArchive(page, dialog);
    const search = page.getByRole('textbox', { name: 'Search strategies' });
    await search.focus();
    expect(await page.getByRole('button', { name: 'Archive', exact: true, disabled: true }).isVisible(), 'the archive request ended before Search strategies got the focus');
    await page.getByRole('status').filter({ hasText: 'Archived.' }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByRole('button', { name: 'Restore', exact: true, disabled: false }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await focused(search), 'the focus left Search strategies after the archive');
  },
  'refused archive shows the conflict with Reload': async (page) => {
    const { sent, dialog } = await openStrategies(page, { status: 409, json: { error: 'strategy changed', hint: 'reload it', code: 'stale_base_version', currentVersion: 4 } });
    await confirmArchive(page, dialog);
    const alert = page.getByRole('alert').filter({ hasText: 'The current version is v4.' });
    await alert.getByRole('button', { name: 'Reload' }).waitFor({ timeout: SETTLE_CAP_MS });
    expectOneArchive(sent);
    await focusOn(page, /^Archive$/);
  },
  'a strategy that only a paper bot uses is in use and cannot be archived': async (page) => {
    const summary = (name, bots) => ({ name, activeVersion: 1, versions: 1, agents: 0, bots, updatedAt: '2026-11-20T11:40:00Z', archived: false });
    await page.route(/\/api\/v1\/strategies(?:\/|$)/, (route) => route.fulfill({ json: new URL(route.request().url()).pathname.endsWith('/strategies')
      ? { strategies: [summary('free', 0), summary('traded', 1)] }
      : { versions: [{ version: 1, kind: 'prompt-only', prompt: 'Prompt', active: true, createdBy: 'console', createdAt: '2026-11-20T11:40:00Z' }], scopes: [] } }));
    // free has a result of its active version, traded only one of another version
    await stubScoreboard(page, [scored('free', 1, { trades: 3, meanR: -0.214 }), scored('traded', 2)]);
    await page.goto(BASE + '/strategies', { waitUntil: 'load' });
    const row = (name) => page.getByRole('listitem').getByRole('button', { name });
    await row(/^traded.* 0 agents · 1 bot no trades$/).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await row('free').count() === 0, 'the strategy without a bot is under In use');
    // the page opens the first strategy in use
    await page.getByText('Used by 1 bot. A saved text is active there at once. Archive unlocks when none use it. Switch each bot off or change its strategy under Paper bots.', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const target = await page.locator('main p').getByRole('link', { name: 'Paper bots', exact: true }).getAttribute('href');
    expect(target === '/bots', `the link opens ${target}`);
    expect(await page.getByRole('button', { name: 'Archive', exact: true }).isDisabled(), 'Archive is enabled while a bot uses the strategy');
    await page.getByRole('button', { name: /^Unused/ }).click();
    await row(/^free.* 0 agents · 0 bots Mean R after costs -0\.21 · 3 trades$/).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await row('traded').count() === 0, 'the strategy of the bot is under Unused');
  },
  'a strategy row shows a dash without a mean, and no result without an active version or a scoreboard': async (page) => {
    const summary = (name, activeVersion) => ({ name, activeVersion, versions: 1, agents: 0, bots: 0, updatedAt: '2026-11-20T11:40:00Z', archived: false });
    await page.route(/\/api\/v1\/strategies(?:\/|$)/, (route) => route.fulfill({ json: new URL(route.request().url()).pathname.endsWith('/strategies')
      ? { strategies: [summary('unmeasured', 1), summary('inactive', null)] }
      : { versions: [{ version: 1, kind: 'prompt-only', prompt: 'Prompt', active: false, createdBy: 'console', createdAt: '2026-11-20T11:40:00Z' }], scopes: [] } }));
    await stubScoreboard(page, [scored('unmeasured', 1), scored('inactive', 1)]);
    const rows = async () => {
      await page.goto(BASE + '/strategies', { waitUntil: 'load' });
      await page.getByRole('button', { name: /^Unused/ }).click();
      return (name) => page.getByRole('listitem').getByRole('button', { name }).waitFor({ timeout: SETTLE_CAP_MS });
    };
    let row = await rows();
    await row(/^unmeasured.* 0 bots Mean R after costs — · 1 trade$/);
    await row(/^inactive.* 0 bots$/);
    await page.unroute(EVALUATION);
    await page.route(EVALUATION, (route) => route.fulfill({ status: 500, json: { error: 'private' } }));
    row = await rows();
    await page.getByRole('alert').filter({ hasText: 'Scorecard unavailable.' }).waitFor({ timeout: SETTLE_CAP_MS });
    await row(/^unmeasured.* 0 bots$/);
  },
  'the Strategies page shows both verdicts on a phone without a sideways scroll and says coach instead of grill': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    await page.route(/\/api\/v1\/strategies(?:\/|$)/, (route) => {
      const path = new URL(route.request().url()).pathname;
      if (path.endsWith('/strategies')) return route.fulfill({ json: { strategies: [{ name: 'alpha', activeVersion: 1, versions: 1, agents: 1, bots: 1, updatedAt: '2026-11-20T11:40:00Z', archived: false }] } });
      if (path.endsWith('/grill')) return route.fulfill({ json: { reply: 'A rewrite.', turn: { prompt: 'Proposed text.' } } });
      if (!path.endsWith('/autogrill')) return route.fulfill({ json: { versions: [{ version: 1, kind: 'prompt-only', prompt: 'Prompt', active: true, createdBy: 'console', createdAt: '2026-11-20T11:40:00Z' }], scopes: [{ instrument: 'SMOKE/TEST', granularity: 'M5' }] } });
      const stats = { trades: 1234, winRate: 0.5, expectancy: -0.21, profitFactor: 1.44, maxDrawdownR: 2 }, params = { stopAtr: 1.5, rr: 2, maxBars: 120, minAdx: 25, minVolume: 1.3 };
      const candidate = (holds) => ({ params, train: stats, test: stats, holds });
      return route.fulfill({ json: { backtest: { instrument: 'SMOKE/TEST', granularity: 'M5', from: '2026-11-01T00:00:00Z', to: '2026-11-20T00:00:00Z', candles: 5000, flips: 40, tried: 192,
        baseline: candidate(undefined), candidates: [candidate(true), candidate(false)], caveats: ['Stubbed caveat'] }, turn: null } });
    });
    await stubScoreboard(page, [scored('alpha', 1, { trades: 812, days: 251, meanR: -0.11, meanRInterval: [-0.4, 0.05], baseline: { meanR: 0.1, excessR: -0.21, excessRInterval: [-0.4, -0.05], tradesNeeded: 900 } })]);
    const words = async (what) => {
      const found = await page.evaluate(() => [document.body.innerText, ...[...document.querySelectorAll('[aria-label], [title], [placeholder]')].flatMap((el) => [el.ariaLabel, el.title, el.placeholder])]
        .filter((t) => /grill|\bPATCH\b/i.test(t ?? '')));
      expect(!found.length, `${what} shows an internal word: ${JSON.stringify(found).slice(0, 300)}`);
    };
    const visible = async (locator, what) => {
      await locator.waitFor({ timeout: SETTLE_CAP_MS });
      const over = await locator.evaluate((el) => { const r = document.createRange(); r.selectNodeContents(el); return r.getBoundingClientRect().right - el.closest('.scroll').getBoundingClientRect().right; });
      expect(over <= 0, `${what} is ${over} px past the right edge`);
    };
    await page.goto(BASE + '/strategies', { waitUntil: 'load' });
    await visible(page.getByRole('columnheader', { name: 'Excess R', exact: true }), 'the heading Excess R');
    await visible(page.getByRole('cell', { name: '-0.21 (-0.40 to -0.05)', exact: true }), 'Excess R');
    await page.getByRole('button', { name: 'Start the coach', exact: true }).click();
    await page.getByRole('button', { name: 'Undo the proposal', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await words('the guided coach');
    await page.getByRole('button', { name: 'Auto (backtest)', exact: true }).click();
    await page.getByRole('button', { name: 'Test settings automatically', exact: true }).click();
    for (const badge of ['Holds', 'Does not hold']) await visible(page.locator('.pill').getByText(badge, { exact: true }), badge);
    await words('the automatic test');
  },
  'history tabs move with Left, Right, Home and End': async (page) => {
    await page.route(STUBBED, (route) => {
      const req = route.request();
      return route.fulfill({ json: fixture[stubKey(req.method(), new URL(req.url()).pathname.slice('/api/v1'.length))] });
    });
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    const tabs = page.getByRole('tablist', { name: 'History' }).getByRole('tab');
    const names = ['Signals', 'Paper trades'];
    const expectTab = async (key, at) => {
      await page.keyboard.press(key);
      const state = await tabs.evaluateAll((els) => els.map((el) => `${el.getAttribute('aria-selected')} ${el.tabIndex} ${el === document.activeElement}`));
      expect(state[at] === 'true 0 true' && state[1 - at] === 'false -1 false', `${key}: selected, tabIndex and focus of the tabs are ${JSON.stringify(state)}`);
      expect(await page.getByRole('tabpanel', { name: names[at] }).isVisible(), `${key}: the panel ${names[at]} is not visible`);
      expect(await page.getByText('closed paper trades').isVisible() === (at === 1), `${key}: the panel shows the content of the other tab`);
    };
    await tabTo(page, tabs.first());
    // both ends wrap, and a modified key changes nothing
    for (const [key, at] of [['ArrowRight', 1], ['ArrowRight', 0], ['ArrowLeft', 1], ['ArrowLeft', 0], ['End', 1], ['Home', 0], ['Shift+ArrowRight', 0]]) await expectTab(key, at);
  },
  ...Object.fromEntries(Object.entries({ 'phone width': VIEWPORTS.phone, 'the narrowest phone': { width: 320, height: 844 }, ...LANDSCAPE }).map(([vp, viewport]) => [`run chart labels with long prices fit at ${vp}`, async (page) => {
    const detail = await getJSON('/api/v1' + runPath);
    detail.run.proposal = { action: 'open', side: 'short', stop: 25120.4, target: 24780.6 };
    detail.run.legacyDecision = { action: 'open', side: 'short', stop: 25190.4, target: 24650.6 };
    detail.snapshot.payload.quote = { last: 25010.5 };
    // the levels stand close together at the top, and the mark of the flip stands below the lowest bar
    detail.snapshot.payload.flip = { signal: 'buy', time: detail.snapshot.payload.candles[2].time };
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
    const upright = viewport.height > viewport.width;
    // more bars than an upright phone shows, so a plot with room for it has a second time label
    const candles = Array.from({ length: 40 }, (_, i) => ({ time: new Date(Date.UTC(2026, 10, 20, 11, i)).toISOString(), open: 93.4, high: 93.7, low: 92.9, close: 93.1, volume: 100 }));
    if (upright) await page.route(BASE + '/api/v1' + runPath + '/chart', (route) => route.fulfill({ json: { candles, source: 'snapshot' } }));
    await page.setViewportSize(viewport);
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    const chart = page.locator('.chart-card svg[role="img"]');
    for (const text of ['agent stop 25120.4', 'agent target 24780.6', 'engine stop 25190.4', 'engine target 24650.6', 'price 25010.5']) await chart.getByText(text, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const card = await page.locator('.chart-card').innerText();
    expect(card.includes('price at the time') && !/entry/i.test(card), `the chart card reads ${card}`);
    const expectInside = async () => {
      const cut = await chart.evaluate((svg) => {
        const right = svg.getBoundingClientRect().right;
        return [...svg.querySelectorAll('text')].map((t) => [t.textContent, t.getBoundingClientRect().right - right]).filter(([, over]) => over > 0);
      });
      expect(!cut.length, `labels past the right edge, in px: ${JSON.stringify(cut)}`);
    };
    await expectInside();
    await checkLevels(chart, '25190.4,25120.4,25010.5,24780.6,24650.6');
    if (upright) {
      // the drawing has the width of its box, so the browser does not scale the 12px text
      const { drawn, shown, times } = await chart.evaluate((svg) => ({
        drawn: svg.viewBox.baseVal.width, shown: svg.getBoundingClientRect().width,
        times: [...svg.querySelectorAll('text')].filter((t) => /^(?:\d\d:\d\d|[A-Z][a-z]{2} \d+)$/.test(t.textContent)).map((t) => t.getBoundingClientRect()).map(({ left, right }) => ({ left, right })),
      }));
      expect(Math.abs(drawn - shown) <= 1, `the drawing is ${drawn} px wide and shows ${shown} px wide`);
      expect(times.length === (viewport.width === 320 ? 1 : 2) && times.every((t, i) => !i || t.left > times[i - 1].right), `the time labels are at ${JSON.stringify(times)}`);
      // the text of the snapshot mark is wider than the bars to its right, beside the label of the highest level, and an axis
      // value stands just below the label of the engine stop
      detail.run.proposal = { action: 'open', side: 'long', stop: 60000, target: 100020 };
      detail.run.legacyDecision = { action: 'open', side: 'long', stop: 86460, target: 45000 };
      detail.snapshot.payload.asOf = candles[35].time;
      await page.reload({ waitUntil: 'load' });
      for (const text of ['agent target 100020.0', 'snapshot']) await chart.getByText(text, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await expectInside();
      await checkLevels(chart, '100020.0,86460.0,60000.0,45000.0,25010.5');
    } else expect(await chart.locator('polygon').count() === 1, 'the chart shows no mark of the flip');
  }])),
  ...Object.fromEntries(Object.entries(LANDSCAPE).map(([vp, viewport]) => [`run chart labels below the candles and a sell mark on the highest bar near the snapshot fit at ${vp}`, async (page) => {
    const detail = await getJSON('/api/v1' + runPath);
    const candles = Array.from({ length: 40 }, (_, i) => ({ time: new Date(Date.UTC(2026, 10, 20, 11, i)).toISOString(), open: 93.4, high: i === 35 ? 94 : 93.7, low: 92.9, close: 93.1, volume: 100 }));
    detail.run.proposal = { action: 'open', side: 'long', stop: 91.05, target: 91.15 };
    detail.run.legacyDecision = { action: 'open', side: 'long', stop: 91, target: 91.2 };
    // the text of the snapshot mark ends at bar 37 and is wider than the two bars back to the flip
    Object.assign(detail.snapshot.payload, { quote: { last: 91.1 }, flip: { signal: 'sell', time: candles[35].time }, asOf: candles[37].time });
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
    await page.route(BASE + '/api/v1' + runPath + '/chart', (route) => route.fulfill({ json: { candles, source: 'snapshot' } }));
    await page.setViewportSize(viewport);
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    const chart = page.locator('.chart-card svg[role="img"]');
    const snapshot = chart.getByText('snapshot', { exact: true });
    await snapshot.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await chart.locator('polygon').count() === 1, 'the chart shows no mark of the flip');
    await checkLevels(chart, '91.200,91.150,91.100,91.050,91.000');
    const over = await snapshot.evaluate((el) => el.ownerSVGElement.getBoundingClientRect().top - el.getBoundingClientRect().top);
    expect(over <= 0, `the text of the snapshot mark starts ${over} px above the chart`);
    const lowest = +await chart.getByText('engine stop 91.000', { exact: true }).getAttribute('y'), end = +await snapshot.locator('xpath=../*[local-name()="line"]').getAttribute('y2');
    expect(lowest <= end, `the lowest label stands at ${lowest}, and the plot ends at ${end}`);
  }])),
  'runs page keeps the gap under the pipeline health card': async (page) => {
    // the card stands above the runs only while a fault exists
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, degraded: [{ name: 'feed_age', detail: 'stored candles are behind' }] } }));
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Pipeline health' }) });
    await card.waitFor({ timeout: SETTLE_CAP_MS });
    const gap = await card.evaluate((el) => el.nextElementSibling.getBoundingClientRect().top - el.getBoundingClientRect().bottom);
    expect(Math.abs(gap - 16) < 0.5, `the gap is ${gap} px`);
  },
  'last position check is red exactly while the monitor_overdue chip shows': async (page) => {
    let answer;
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, ...answer } }));
    const overdue = [{ name: 'monitor_overdue', detail: 'the position monitor has not judged every open position for over 2 minutes; stops and targets may be missed' }];
    const unseeded = { bots: [], halted: null };
    const seeded = { bots: [], halted: false };
    for (const [state, degraded, lastPassAgeSeconds, want] of [
      [unseeded, overdue, 300, 'stat bad|5 min ago|paper account not seeded|monitor overdue'],
      [seeded, overdue, null, 'stat bad|none yet|open positions not judged|monitor overdue'],
      [seeded, overdue, 300, 'stat bad|5 min ago|open positions not judged|monitor overdue'],
      [unseeded, [], 5, 'stat|5 s ago|runs every 15 s|All working'],
      [seeded, [], 45, 'stat|45 s ago|runs every 15 s|All working'],
    ]) {
      answer = { ...state, degraded, monitor: { intervalSeconds: 15, lastPassAgeSeconds } };
      await page.goto(BASE + '/runs', { waitUntil: 'load' });
      const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Pipeline health' }) });
      const stat = card.locator('.stat').filter({ hasText: 'Last position check' });
      await stat.waitFor({ timeout: SETTLE_CAP_MS });
      const read = await stat.evaluate((el) => [el.className.trim(), ...['.stat-v', '.stat-h'].map((c) => el.querySelector(c).textContent)]);
      const got = [...read, ...await card.locator('.chip').allTextContents()].join('|');
      expect(got === want, `the stat and the chips read ${got}, want ${want}`);
    }
  },
  'runs page has no engine chip and counts the stored comparisons in the past tense': async (page) => {
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, stats: { ...health.stats, shadow: { agree: 2, differ: 1 } } } }));
    await page.route(BASE + '/api/v1/runs?limit=50', (route) => route.fulfill({ json: { runs: [] } }));
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    await page.getByText('No runs yet. Start one from “New research run”.', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByText(/· 2 of 3 agreed with the engine(?: ·|$)/).waitFor({ timeout: SETTLE_CAP_MS });
    const chips = await page.locator('.top .chip').allTextContents();
    expect(chips.includes('Control plane') && !chips.some((c) => /engine/i.test(c)), `the chips are ${JSON.stringify(chips)}`);
    const title = await page.locator('.chip.mode').getAttribute('title');
    expect(title.includes('next to the paper bot.'), `the mode chip says ${title}`);
  },
  'run page shows a stored engine decision, or that none was recorded, and the governing strategy': async (page) => {
    const detail = await getJSON('/api/v1' + runPath);
    const decision = { action: 'open', side: 'short', stop: 95.5, reasoning: 'Stored engine reasoning' };
    const none = 'No engine decision was recorded for this run.';
    const frozen = { name: 'Trend', version: 3 }, bot = { name: 'st-follow' };
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
    for (const [comparison, legacyDecision, strategy, engineStrategy, pill, text, governed] of [
      ['no_legacy', undefined, frozen, undefined, 'No engine decision', none, 'Governed by console strategy Trend, version 3. Paper bot strategy: none recorded.'],
      ['pending', undefined, frozen, bot, 'Not compared', none, 'Governed by console strategy Trend, version 3. Paper bot strategy: st-follow.'],
      // an old run can stay pending although it holds a decision
      ['pending', decision, undefined, bot, 'Not compared', decision.reasoning, "Governed by the paper bot's strategy st-follow."],
      ['agree', { decision, executed: true }, undefined, bot, 'Agrees with engine', decision.reasoning, "Governed by the paper bot's strategy st-follow."],
      ['differ', { decision, error: 'order refused' }, undefined, bot, 'Differs from engine', 'Engine error: order refused', "Governed by the paper bot's strategy st-follow."],
    ]) {
      Object.assign(detail.run, { comparison, legacyDecision, strategy });
      detail.snapshot.payload.engineStrategy = engineStrategy;
      await page.goto(BASE + runPath, { waitUntil: 'load' });
      const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Engine decision', exact: true }) });
      await card.getByText(text, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await card.getByText(pill, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.getByText(governed, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await card.getByText(none).count() === (legacyDecision ? 0 : 1), `${comparison}: the card contradicts the stored decision`);
    }
  },
  'version buttons are fully visible at phone width': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    const { dialog } = await openStrategies(page, { status: 200, json: {} });
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
    const buttons = page.getByRole('button', { name: /^(?:Load|Activate)$/ });
    expect(await buttons.count() === 5, `${await buttons.count()} version buttons`);
    const cut = await buttons.evaluateAll((els) => els.map((el) => el.getBoundingClientRect().right - el.closest('.scroll').getBoundingClientRect().right).filter((over) => over > 0));
    expect(!cut.length, `version buttons past the right edge, in px: ${JSON.stringify(cut)}`);
  },
  // a malformed run detail for this one page shows the compatibility error, never the run
  'malformed run detail shows the compatibility error': async (page) => {
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ status: 200, headers: { 'X-MS-Contract': '1' }, json: { run: { id: 'not a number' } } }));
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    await page.getByRole('alert').filter({ hasText: CONTRACT_RECOVERY }).waitFor({ timeout: SETTLE_CAP_MS });
  },
};

// Alert rules card of /alerts. The last check uses the isolated Go API. The other checks answer the list in the browser,
// because the states depend on the cycle runner and an unreadable rule cannot be created through the api.
const RULES = BASE + '/api/v1/alert-rules';
const rulesCard = (page) => page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Alert rules' }) });
const ruleRow = (page, id) => rulesCard(page).getByRole('listitem').filter({ has: page.getByRole('button', { name: new RegExp(`^(Edit|Use again) rule ${id}$`) }) });
const seeRule = (page, id, text) => ruleRow(page, id).getByText(text).first().waitFor({ timeout: SETTLE_CAP_MS });
const seeFeed = (page) => page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Recent' }) }).locator('.feed tbody tr').first().waitFor({ timeout: SETTLE_CAP_MS });
const callRules = async (method, path, body) => {
  const res = await fetch(RULES + path, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`${method} /alert-rules${path} answered ${res.status}: ${await res.text()}`);
  return res.json();
};
const storedRule = async (id) => (await getJSON('/api/v1/alert-rules')).rules.find((r) => r.id === id);

Object.assign(PAGE_CHECKS, {
  'alert rules show their state in plain words below the feed, and the cards stand in their order': async (page) => {
    const base = {
      version: 1, instrument: 'SMOKE/TEST', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: '2026-12-29T10:00:00.123456Z', muted: false, state: 'active', reason: '', lastFire: null,
      conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }, { kind: 'volume_ratio', threshold: 1.5 }],
    };
    const fire = { barTime: '2026-12-22T10:00:00Z', close: 91.5 };
    const rules = [
      { ...base, id: 1, mode: 'repeat', lastFire: { ...fire, delivery: 'sent' } },
      { ...base, id: 2, reason: 'waiting for data' },
      { ...base, id: 3, reason: 'news_escalation disabled', conditions: [{ kind: 'news_escalation', threshold: 0 }] },
      { ...base, id: 4, reason: 'pair not watched' },
      { ...base, id: 5, state: 'muted', muted: true },
      { ...base, id: 6, state: 'expired', lastFire: { ...fire, delivery: 'failed' } },
      { ...base, id: 7, state: 'fired', lastFire: { ...fire, delivery: '' } },
    ];
    let answer = [];
    await page.route(RULES, async (route) => {
      await new Promise((ok) => setTimeout(ok, 800)); // Loading stays blank for 200 ms
      return route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, rules: answer } });
    });
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    await rulesCard(page).getByText('Loading…').waitFor({ timeout: SETTLE_CAP_MS });
    await rulesCard(page).getByText('No alert rules.').waitFor({ timeout: SETTLE_CAP_MS });
    answer = rules;
    await page.setViewportSize(VIEWPORTS.phone);
    await page.reload({ waitUntil: 'load' });
    await seeRule(page, 1, 'Fires when the bar closes below 91.69 and volume is at least 1.5 times the average of the 20 bars before.');
    await seeRule(page, 1, /Repeats, silent for 5 bars after a fire · Last fire: bar of .+, close 91\.5, message sent · Expires /);
    for (const [id, label, text] of [
      [1, 'Active', 'Rule 1'], [2, 'Waiting for data', 'missing or not usable yet'], [3, 'Disabled', 'News conditions are not available yet, so this rule never fires.'], [4, 'Not watched', 'not watched, so the rule is not evaluated'],
      [5, 'Muted', 'No fire yet'], [6, 'Expired', /message failed · Expired .*\d/], [7, 'Fired', /message not sent · Ended .*\d/],
    ]) {
      const pill = await ruleRow(page, id).locator('.pill').textContent();
      expect(pill === label, `rule ${id} shows ${pill}, want ${label}`);
      await seeRule(page, id, text);
    }
    expect(await ruleRow(page, 7).locator('.pill').evaluate((el) => el.classList.length) === 1, 'the pill of a fired rule is not neutral');
    await rulesCard(page).getByText('Browser notifications follow the signal preference in Settings.').waitFor({ timeout: SETTLE_CAP_MS });
    await rulesCard(page).getByText('Phone messages: off').waitFor({ timeout: SETTLE_CAP_MS }); // the seed stores no Pushover key
    await rulesCard(page).getByText('a bar that opened more than three bars before the check is never evaluated').waitFor({ timeout: SETTLE_CAP_MS });
    await seeFeed(page);
    const order = await page.locator('main section.card').evaluateAll((cards) => cards.map((card) => card.querySelector('h2')?.textContent.replace(/ \(.*/, '')));
    expect(order.join() === 'Recent,Alert rules,Follow-through watches,Signal alerts per instrument,Signal values', `the cards are in the order ${order}`);
    await page.getByRole('button', { name: 'Edit rule 1', exact: true }).click();
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= VIEWPORTS.phone.width, `the page is ${width} px wide at phone width`);
  },
  'a failed rules load names a possible cause and keeps the feed': async (page) => {
    // the console proxy answers a plain-text 500 while the api is down
    for (const [answer, text] of [
      [{ json: { error: 'internal error' } }, 'A stored rule that the api cannot read is a possible cause. The api log holds the error. The other alerts still load.'],
      [{ contentType: 'text/plain', body: 'Internal Server Error' }, 'The rules cannot be loaded: request failed (500)'],
    ]) {
      await page.route(RULES, (route) => route.fulfill({ status: 500, ...answer }));
      await page.goto(BASE + '/alerts', { waitUntil: 'load' });
      await rulesCard(page).getByRole('alert').filter({ hasText: text }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await rulesCard(page).getByText('No alert rules.').count() === 0, 'the failed load also shows the empty state');
      await seeFeed(page);
    }
  },
  // the browser answers the api, because the check holds a change open and fails the reload after it
  ...Object.fromEntries(Object.entries(VIEWPORTS).map(([vp, viewport]) => [`a running, refused or not reloaded rule change keeps the form and shows its current message on ${vp}`, async (page) => {
    const rule = {
      id: 1, version: 1, instrument: 'SMOKE/TEST', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: '2026-12-29T10:00:00Z', muted: false, state: 'active', reason: '', lastFire: null,
      conditions: [90, 91, 92, 93].map((level) => ({ kind: 'atr_distance', reference: 'level', level, comparator: '>=', threshold: 1 })),
    };
    const changes = [];
    let listed = true, refused = true, held, release;
    const hold = () => { held = new Promise((ok) => { release = ok; }); };
    hold();
    await page.route(RULES, (route) => route.fulfill(listed ? { headers: { 'X-MS-Contract': '1' }, json: { ok: true, rules: [rule] } } : { status: 502, json: { error: 'down' } }));
    await page.route(RULES + '/1', async (route) => {
      changes.push(route.request().method());
      await held;
      return route.fulfill(refused ? { status: 400, json: { error: 'conditions[0].level: expected positive price' } } : { json: { ok: true, id: 1 } });
    });
    await page.setViewportSize(viewport);
    await page.clock.install();
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const button = (name) => page.getByRole('button', { name: `${name} rule 1`, exact: true });
    const form = page.getByRole('form', { name: 'Edit rule 1' });
    const save = form.getByRole('button', { name: 'Save' });
    const level = form.getByLabel('Price level').first();
    const formAlert = (text) => form.getByRole('alert').filter({ hasText: text });
    const rowAlert = (text) => ruleRow(page, 1).getByRole('alert').filter({ hasText: text });
    const RUNNING = 'Another change of this rule was still running';
    await button('Edit').click();
    await level.fill('-5');

    await save.click();
    for (const name of ['Edit', 'Mute']) {
      // Cancel moves the message into the form, so the row shows only the message of this step
      await form.getByRole('button', { name: 'Cancel' }).click();
      await formAlert(RUNNING).waitFor({ timeout: SETTLE_CAP_MS });
      await button(name).click();
      await formAlert(RUNNING).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
      await rowAlert(RUNNING).waitFor({ timeout: SETTLE_CAP_MS });
    }
    expect(await level.inputValue() === '-5', 'an action during the save changed the form');
    expect(changes.join() === 'PUT', `the row sent ${changes}`);
    release();
    await formAlert('expected positive price').waitFor({ timeout: SETTLE_CAP_MS });

    // Save at the bottom edge leaves no room for the message
    await level.fill('-6');
    await button('Mute').click();
    await formAlert('expected positive price').waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    await rowAlert('expected positive price').waitFor({ timeout: SETTLE_CAP_MS });
    await save.evaluate((el) => el.scrollIntoView({ block: 'end' }));
    await save.click();
    await formAlert('expected positive price').waitFor({ timeout: SETTLE_CAP_MS });
    for (const part of [save, formAlert('expected positive price')]) {
      const box = await part.boundingBox();
      expect(box.y >= -1 && box.y + box.height <= viewport.height + 1,`${part} is out of view: ${JSON.stringify(box)}`);
    }

    refused = false; listed = false;
    await save.click();
    await formAlert('The change is saved, but the list did not reload.').waitFor({ timeout: SETTLE_CAP_MS });
    expect(await level.inputValue() === '-6', 'the failed reload changed the form');
    listed = true;
    await page.clock.fastForward(31_000);
    await formAlert('did not reload').waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    expect(await level.inputValue() === '-6', 'the next list changed the form');
    await save.click();
    await form.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
    expect(await ruleRow(page, 1).getByRole('alert').count() === 0, 'the message stays after the save');

    hold();
    await button('Mute').click();
    await button('Edit').click();
    await rowAlert(RUNNING).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await form.count() === 0, 'Edit opened the form during the mute');
    release();
    await rowAlert(RUNNING).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });

    refused = true;
    await button('Mute').click();
    await rowAlert('expected positive price').waitFor({ timeout: SETTLE_CAP_MS });
    await button('Edit').click();
    await form.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await ruleRow(page, 1).getByRole('alert').count() === 0, 'the message stays after Edit opened the form');

    refused = false; listed = false;
    await button('Delete').click();
    await page.getByRole('dialog', { name: 'Delete rule 1?' }).getByRole('button', { name: 'Delete', exact: true }).click();
    const done = rulesCard(page).getByRole('status').filter({ hasText: 'Rule 1 is deleted.' });
    await done.waitFor({ timeout: SETTLE_CAP_MS });
    await rulesCard(page).getByRole('alert').filter({ hasText: 'The rules cannot be loaded' }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await focused(done), 'the focus did not move to the result of the deletion');
    expect(await button('Delete').count() === 0, 'the deleted rule can be deleted again');
  }])),
  'an alert rule is edited, muted, unmuted and deleted through the api': async (page) => {
    const { id } = await callRules('POST', '', {
      version: 1, instrument: 'SMOKE/TEST', timeframe: 'H1', mode: 'repeat', cooldownBars: 3, expiresAt: new Date(Date.now() + 7 * 86400_000).toISOString(), // the seed watches only M5
      conditions: [
        { kind: 'close_beyond', dir: 'below', level: 91.69 }, { kind: 'atr_distance', reference: 'level', level: 90, comparator: '>=', threshold: -1.5 },
        { kind: 'fresh_flip', filter: 'sell' }, { kind: 'extreme_distance', reference: 'high', threshold: 0.5 },
      ],
    });
    try {
      const puts = [];
      page.on('request', (r) => { if (r.method() === 'PUT') puts.push(r.postData()); });
      const before = await storedRule(id);
      await page.clock.install();
      await page.goto(BASE + '/alerts', { waitUntil: 'load' });
      const button = (name) => page.getByRole('button', { name: `${name} rule ${id}`, exact: true });
      const reload = async (pill) => {
        await page.reload({ waitUntil: 'load' });
        await seeRule(page, id, pill);
      };
      await button('Edit').click();
      const form = page.getByRole('form', { name: `Edit rule ${id}` });
      const level = form.getByLabel('Price level: the bar closes below 91.69');
      const threshold = form.getByLabel('Distance threshold in ATR, negative is below');
      const save = form.getByRole('button', { name: 'Save' });

      // a refresh while the form is open changes the row and no field
      await level.fill('-5');
      await callRules('PATCH', `/${id}`, { muted: true });
      await page.clock.fastForward(31_000);
      await seeRule(page, id, /^Muted$/);
      expect(await level.inputValue() === '-5', `the refresh changed the level to ${await level.inputValue()}`);
      await callRules('PATCH', `/${id}`, { muted: false });

      await threshold.fill('');
      await save.click();
      expect(await threshold.evaluate((el) => el.validity.valueMissing && el === document.activeElement), 'the cleared threshold does not ask for a value');
      expect(!puts.length, `a cleared threshold sent ${puts}`);

      await threshold.fill('0');
      await save.click();
      await form.getByRole('alert').filter({ hasText: 'conditions[0].level: expected positive price' }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await level.inputValue() === '-5' && await threshold.inputValue() === '0', 'the refused edit changed the entered values');

      await level.fill('92.5');
      await form.getByLabel('Mode').selectOption('once');
      await form.getByLabel('Cooldown in bars, for Repeat only').fill('0');
      await save.click();
      await form.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
      expect(await focused(button('Edit')), 'the focus did not return to Edit after the save');
      await reload(/the bar closes below 92\.5 and the bar closes at or above 90 and/);
      const want = structuredClone(before);
      want.conditions[0].level = 92.5;
      want.conditions[1].threshold = 0;
      Object.assign(want, { mode: 'once', cooldownBars: 0 });
      const got = await storedRule(id);
      expect(JSON.stringify(got) === JSON.stringify(want), `the edit stored ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);

      // the expiry edit reads the field in the time zone of the browser
      await button('Edit').click();
      const expiry = await page.evaluate(() => { const d = new Date(Date.now() + 86400_000); return new Date(d - d.getTimezoneOffset() * 60_000).toISOString().slice(0, 16); });
      await form.getByLabel('Expiry, at most 30 days ahead').fill(expiry);
      await save.click();
      await form.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
      const expires = await page.evaluate((v) => new Date(v).getTime(), expiry);
      expect(Date.parse((await storedRule(id)).expiresAt) === expires, `the expiry is ${(await storedRule(id)).expiresAt}, want ${expiry} local`);

      await button('Mute').click();
      await button('Unmute').waitFor({ timeout: SETTLE_CAP_MS });
      await reload(/^Muted$/);
      await button('Unmute').click();
      await button('Mute').waitFor({ timeout: SETTLE_CAP_MS });
      await reload(/^Not watched$/);

      const dialog = page.getByRole('dialog', { name: `Delete rule ${id}?` });
      await button('Delete').click();
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await dialog.waitFor({ state: 'hidden', timeout: SETTLE_CAP_MS });
      expect(await focused(button('Delete')), 'the focus did not return to Delete');
      expect(await storedRule(id), 'Cancel deleted the rule');
      await button('Delete').click();
      await dialog.getByRole('button', { name: 'Delete', exact: true }).click();
      const done = rulesCard(page).getByRole('status').filter({ hasText: `Rule ${id} is deleted.` });
      await done.waitFor({ timeout: SETTLE_CAP_MS });
      expect(await focused(done), 'the focus did not move to the result of the deletion');
      await page.reload({ waitUntil: 'load' });
      await rulesCard(page).getByText('No alert rules.').waitFor({ timeout: SETTLE_CAP_MS });
      expect(!await storedRule(id), 'the deleted rule is still stored');
    } finally {
      if (await storedRule(id)) await callRules('DELETE', `/${id}`);
    }
  },
});

// The seed has one instrument and almost no feed, so these checks answer the reads of the alert feed in the browser:
// 60 rows with one long reason, a failed and a sent rule fire, one expired rule, and signals that the filter held back.
const LONG_REASON = `The flip follows a volume impulse and a higher low. ${'The spread is normal and the trend of the higher timeframe agrees. '.repeat(8)}${'x'.repeat(120)} End of the reason.`;
const DAY = '2026-12-24T';
const minute = (i) => `${DAY}${String(13 + Math.floor(i / 60)).padStart(2, '0')}:${String(i % 60).padStart(2, '0')}:00.123456789Z`;
const signal = (i, verdict, notified = 0) => ({ kind: 'supertrend-flip', instrument: 'SMOKE/TEST', granularity: 'M5', time: minute(100 + i), signal: i % 2 ? 'sell' : 'buy', price: 90 + i, verdict, reason: i ? 'Short reason' : LONG_REASON, notified });
const PASSED = ['Buy flip SMOKE/TEST M5 at 90', 'Sell flip SMOKE/TEST M5 at 91'];
const HELD_BACK = ['Buy flip SMOKE/TEST M5 at 92', 'Sell flip SMOKE/TEST M5 at 93', 'Buy flip SMOKE/TEST M5 at 94'];
const feedRule = (id, state, delivery) => ({
  id, version: 1, instrument: 'SMOKE/TEST', timeframe: 'M5', cooldownBars: 5, mode: 'repeat', expiresAt: '2026-12-29T15:00:00Z', muted: false, state, reason: '',
  conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }], lastFire: { barTime: minute(90 + id), close: 91.5, delivery },
});
const FEED = {
  settings: { revision: 1, settings: { watchers: 'SMOKE/TEST|M5' } },
  signals: { signals: [signal(0, 'alert', 1), signal(1, 'unfiltered'), signal(2, 'suppress'), signal(3, 'duplicate'), signal(4, null)] },
  runs: { runs: Array.from({ length: 40 }, (_, i) => ({ id: i + 1, status: 'succeeded', agentName: 'Trend agent', finishedAt: minute(i), proposal: { action: 'open', side: 'long', reasoning: 'Trend and volume agree.' } })) },
  portfolio: { portfolio: {
    startingBalance: 10000, cash: 9000, marginLocked: 500, unrealized: 5, equity: 10020, halted: false, dayPnl: 15, realizedTotal: 15, tradeCount: 15, winCount: 15,
    positions: [{ id: 1, instrument: 'SMOKE/TEST', side: 'long', entry_price: 90, entry_time: minute(80), notional: 500, unrealized: 5, granularity: 'M5' }],
    trades: Array.from({ length: 15 }, (_, i) => ({ id: i + 1, instrument: 'SMOKE/TEST', side: 'short', notional: 500, entry_price: 91, entry_time: `${DAY}12:30:00Z`, close_price: 90, close_time: minute(40 + i), leverage: 1, realized: 1, close_reason: 'target', granularity: i === 14 ? 'M5' : null })),
  } },
  'alert-rules': { ok: true, rules: [feedRule(1, 'active', 'failed'), feedRule(2, 'active', 'sent'), feedRule(3, 'expired', 'sent')] },
  watches: { ok: true, watches: [{
    id: 1, instrument: 'SMOKE/TEST', openedAt: `${DAY}13:00:00Z`, deadline: `${DAY}14:30:00Z`, hardDeadline: `${DAY}17:00:00Z`, state: 'open', outcome: '',
    triggers: [{ granularity: 'M1', barTime: `${DAY}12:59:00Z`, signal: 'buy', arrivedAt: `${DAY}13:00:00Z` }],
    events: [{ time: minute(5), close: 90, decision: 'confirmed', text: 'SMOKE/TEST UP confirmed @ 90', delivery: 'failed', inputs: { judged: { signal: 'buy' }, impulseOpen: 89 } }],
  }] },
};
const stubFeed = (page) => page.route(/\/api\/v1\/(?:settings|signals|runs|portfolio|alert-rules|watches)(?:\?|$)/, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: FEED[new URL(route.request().url()).pathname.slice('/api/v1/'.length)] }));
const stubMarket = (page) => page.route(STUBBED, (route) => route.fulfill({ json: fixture[stubKey('GET', new URL(route.request().url()).pathname.slice('/api/v1'.length))] }));
// the instrument page with two timeframes, signals and one trade, and with the live routes from the fixture
const stubInstrument = async (page, more) => {
  const detail = await getJSON('/api/v1/instruments/smoke-test');
  const [trade] = FEED.portfolio.portfolio.trades;
  Object.assign(detail, {
    granularity: 'M5', granularities: ['M5', 'H1'].map((granularity) => ({ granularity, candles: 3, last: null })), signals: FEED.signals.signals,
    trades: [{ positionId: 1, side: 'short', entryPrice: 91, entryTime: trade.entry_time, closePrice: 90, closeTime: trade.close_time, realized: 1, closeReason: 'target' }],
  }, more);
  await stubMarket(page);
  await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => route.fulfill({ json: detail }));
};
const openFeed = async (page, viewport) => {
  await stubFeed(page);
  if (viewport) await page.setViewportSize(viewport);
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.locator('.feed').waitFor({ timeout: SETTLE_CAP_MS });
  await page.locator('.timeline').waitFor({ timeout: SETTLE_CAP_MS });
};
const feedRow = (page, title) => page.locator('.feed tbody tr').filter({ has: page.getByRole('link', { name: title, exact: true }) });
const copilotButton = (page) => page.getByRole('button', { name: 'Copilot', exact: true });
// without a model the copilot keeps its fixed questions
const noSuggestions = (context) => context.route(BASE + '/api/v1/chat/suggestions', (route) => route.fulfill({ status: 503, json: { error: 'no suggestions' } }));
// The button works only after hydration, so the click repeats until it shows the panel.
const openCopilot = async (page) => {
  const field = page.getByLabel('Message', { exact: true });
  for (const end = Date.now() + SETTLE_CAP_MS; ;) {
    if (await copilotButton(page).getAttribute('aria-expanded') === 'false') await copilotButton(page).click();
    if (await field.waitFor({ timeout: 1000 }).then(() => true, () => false)) return field;
    expect(Date.now() < end, 'the button does not open the copilot');
  }
};
const colorOf = (locator) => locator.evaluate((el) => getComputedStyle(el).color);
// the colours that the variables of globals.css give on this page
const colorVars = (page) => page.evaluate(() => Object.fromEntries(['good', 'bad', 'warn', 'accent', 'text', 'muted'].map((name) => {
  const el = document.body.appendChild(document.createElement('i'));
  el.style.color = `var(--${name})`;
  const { color } = getComputedStyle(el);
  el.remove();
  return [name, color];
})));
const positionStub = async (page, status) => {
  const { position, events } = await getJSON('/api/v1' + targets['/positions/[id]']);
  Object.assign(position, { status, barsHeld: 1515, exitReason: 'stop' });
  await page.route(/\/api\/v1\/positions(?:[/?]|$)/, (route) => route.fulfill({ json: new URL(route.request().url()).pathname.endsWith('/positions') ? { positions: [position] } : { position, events } }));
};

Object.assign(PAGE_CHECKS, {
  // the menu has its phone form below 560 px
  ...Object.fromEntries([320, 390, 559, 560, 1440].map((width) => [`the menu shows its links and marks the section of each page at ${width} px`, async (page) => {
    const phone = width < 560;
    const names = [...(phone ? [] : ['Market Signals']), 'Desk', 'Portfolio', 'Bots', 'Runs', 'Alerts', 'Settings'];
    await stubMarket(page);
    await page.setViewportSize({ width, height: 844 });
    for (const [route, label, href] of [
      ['/', 'Desk', '/'], ['/instruments/[slug]', 'Desk', '/'], ['/portfolio', 'Portfolio', '/portfolio'], ['/evaluation', 'Portfolio', '/portfolio'], ['/positions/[id]', 'Portfolio', '/portfolio'],
      ['/bots', 'Bots', '/bots'], ['/strategies', 'Bots', '/bots'], ['/runs', 'Runs', '/runs'], ['/runs/[id]', 'Runs', '/runs'], ['/runs/coverage', 'Runs', '/runs'], ['/alerts', 'Alerts', '/alerts'], ['/settings', 'Settings', '/settings'],
    ]) {
      await page.goto(BASE + targets[route], { waitUntil: 'load' });
      const links = await page.locator('.nav a').evaluateAll((els) => els.map((el) => {
        const { top, left, right, height } = el.getBoundingClientRect();
        return { text: el.textContent, href: el.getAttribute('href'), current: el.getAttribute('aria-current'), visible: el.checkVisibility(), underlined: getComputedStyle(el).textDecorationLine === 'underline', top, left, right, height };
      }));
      const shown = links.filter((l) => l.visible);
      expect(shown.map((l) => l.text).join() === names.join(), `${route} shows the links ${shown.map((l) => l.text)}`);
      const underlined = shown.filter((l) => l.underlined).map((l) => l.text).join();
      expect(underlined === label, `${route} underlines ${underlined}`);
      const current = links.filter((l) => l.current).map((l) => `${l.text} ${l.current} ${l.href}`).join();
      expect(current === (href === '/' ? 'Market Signals page /,Desk page /' : `${label} page ${href}`), `${route} marks ${current} as the current page`);
      // the half pixel is for the rounding of the positions
      const wrong = shown.filter((l, i) => l.height < 44 || Math.abs(l.top - shown[0].top) > 0.5 || l.left < (shown[i - 1]?.right ?? 0) - 0.5 || l.right > width + 0.5);
      expect(!phone || !wrong.length, `menu links that are low, outside the row or the window, or overlap: ${JSON.stringify(wrong)}`);
      if (label !== 'Bots') continue;
      const parts = await page.locator('main > .settings-tabs:first-child a').evaluateAll((els) => els.map((el) => `${el.textContent} ${el.getAttribute('href')} ${el.getAttribute('aria-current')} ${el.getBoundingClientRect().height >= 44}`));
      expect(parts.join() === [['Paper bots', '/bots'], ['Strategies', '/strategies']].map(([text, to]) => `${text} ${to} ${to === route ? 'page' : null} true`).join(), `${route} starts with the row ${parts}`);
    }
    await page.goto(BASE + targets['/instruments/[slug]'], { waitUntil: 'load' });
    const reached = [];
    for (const _ of names) {
      await page.keyboard.press(TAB);
      reached.push(await page.evaluate(() => document.activeElement.textContent));
    }
    expect(reached.join() === names.join(), `the Tab key reaches ${reached}`);
    await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Desk', exact: true }).click();
    await page.waitForURL(BASE + '/', { timeout: SETTLE_CAP_MS });
  }])),
  ...Object.fromEntries([320, 390, 559, 560, 1440].map((width) => [`the menu shows ${width < 560 ? 'the logo in place of the word Desk and marks it on the pages of the Desk' : 'the word Desk with no logo in its link'} at ${width} px`, async (page) => {
    await stubMarket(page);
    await page.setViewportSize({ width, height: 844 });
    const desk = page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Desk', exact: true });
    for (const [route, marked] of [['/', true], ['/instruments/[slug]', true], ['/alerts', false]]) {
      await page.goto(BASE + targets[route], { waitUntil: 'load' });
      expect(!/\bimg\b/.test(await page.locator('.nav').ariaSnapshot()), 'a screen reader finds the logo beside the link name');
      const at = await desk.evaluate((link) => {
        const img = link.querySelector('img'), word = link.querySelector('span'), style = getComputedStyle(img);
        const range = document.createRange();
        range.selectNodeContents(word);
        const text = range.getBoundingClientRect(), box = link.getBoundingClientRect(), logo = img.getBoundingClientRect();
        // the bottom of an empty inline block stands on the baseline of the text beside it
        const other = link.nextElementSibling, base = other.appendChild(document.createElement('i'));
        base.style.display = 'inline-block';
        const underline = base.getBoundingClientRect().bottom + parseFloat(getComputedStyle(link.parentElement.querySelector('[aria-current]:not(.brand)')).textUnderlineOffset);
        base.remove();
        return {
          word: document.elementFromPoint((text.left + text.right) / 2, (text.top + text.bottom) / 2) === word,
          logo: img.checkVisibility(), loaded: img.complete && img.naturalWidth > 0, size: [style.width, style.height].join(),
          mark: parseFloat(style.borderBottomWidth), sameColor: style.borderBottomColor === getComputedStyle(link).textDecorationColor,
          offUnderline: logo.bottom - parseFloat(style.borderBottomWidth) - underline, link: { width: box.width, height: box.height },
        };
      });
      const said = `${route}: ${JSON.stringify(at)}`;
      if (width >= 560) {
        expect(at.word && !at.logo, said);
        continue;
      }
      expect(!at.word && at.logo && at.loaded && at.size === '28px,28px', said);
      expect(at.link.width >= 40 && at.link.height >= 44, said);
      expect(marked ? at.mark === 2 && at.sameColor && Math.abs(at.offUnderline) <= 1 : at.mark === 0, said);
    }
    await (width < 560 ? desk.locator('img') : desk).click();
    await page.waitForURL(BASE + '/', { timeout: SETTLE_CAP_MS });
  }])),
  ...Object.fromEntries([560, 1440].map((width) => [`the menu shows the logo at the left of the name Market Signals in one row at ${width} px`, async (page) => {
    await stubMarket(page);
    await page.setViewportSize({ width, height: 844 });
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const brand = page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Market Signals', exact: true });
    const at = await brand.evaluate((link) => {
      const img = link.querySelector('img'), range = document.createRange();
      range.selectNodeContents(link.lastChild);
      const text = range.getBoundingClientRect(), logo = img.getBoundingClientRect(), box = link.getBoundingClientRect();
      const middle = (r) => (r.top + r.bottom) / 2;
      return {
        logo: img.checkVisibility(), loaded: img.complete && img.naturalWidth > 0, size: [logo.width, logo.height].join(), gap: text.left - logo.right,
        logoOff: middle(logo) - middle(box), textOff: middle(text) - middle(box),
        menu: link.parentElement.getBoundingClientRect().height, rows: new Set([...link.parentElement.querySelectorAll('a')].map((el) => el.getBoundingClientRect().top)).size,
      };
    });
    const said = JSON.stringify(at);
    expect(at.logo && at.loaded && at.size === '28,28' && Math.abs(at.gap - 8) <= 0.5, said);
    expect(Math.abs(at.logoOff) <= 1 && Math.abs(at.textOff) <= 1, said);
    // one row of 44 px and the border below it
    expect(at.rows === 1 && at.menu === 45, said);
    await brand.locator('img').click();
    await page.waitForURL(BASE + '/', { timeout: SETTLE_CAP_MS });
  }])),
  'a feed row on a phone shows time and delivery above the full text over the card width': async (page) => {
    await openFeed(page, VIEWPORTS.phone);
    expect(await page.locator('.feed tbody tr').count() === 10, 'the feed does not start with 10 rows');
    await page.getByRole('button', { name: 'Show all 60', exact: true }).click();
    await page.locator('.feed tbody tr').nth(59).waitFor({ timeout: SETTLE_CAP_MS });
    const { rows, scroll, view } = await page.locator('.feed').evaluate((feed) => ({
      scroll: feed.parentElement.scrollWidth, view: feed.parentElement.clientWidth,
      rows: [...feed.tBodies[0].rows].map((r) => {
        const [time, , text, delivery] = [...r.cells].map((c) => c.getBoundingClientRect());
        return { width: text.width, firstLine: Math.abs(time.top - delivery.top) < 1, below: text.top >= Math.max(time.bottom, delivery.bottom), cut: [...r.querySelectorAll('td, a, div')].some((el) => el.scrollWidth > el.clientWidth && el.clientWidth > 0 || el.scrollHeight > el.clientHeight && el.clientHeight > 0) };
      }),
    }));
    expect(rows.length === 60, `the feed has ${rows.length} rows`);
    expect(scroll <= view, `the feed is ${scroll} px wide in ${view} px`);
    const wrong = rows.filter((r) => Math.abs(r.width - view) > 1 || !r.firstLine || !r.below || r.cut);
    expect(!wrong.length, `${wrong.length} rows are laid out wrong in ${view} px, the first is ${JSON.stringify(wrong[0])}`);
    const reason = await feedRow(page, PASSED[0]).locator('td').nth(2).locator('div').innerText();
    expect(reason === `Passed filter: ${LONG_REASON}`, `the reason reads ${reason}`);
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= VIEWPORTS.phone.width, `the page is ${width} px wide`);
    // the changed display must not remove the table roles
    const feed = page.getByRole('table').filter({ has: page.getByRole('columnheader', { name: 'Delivered' }) });
    expect(await feed.getByRole('row').count() === 61, `the feed has ${await feed.getByRole('row').count()} rows for a screen reader`);
    expect(await feed.getByRole('cell').count() === 180, `the feed has ${await feed.getByRole('cell').count()} cells for a screen reader`);
  },
  'red marks a failed delivery, and normal states have a neutral colour': async (page) => {
    await openFeed(page);
    await page.getByRole('button', { name: 'Show all 60', exact: true }).click();
    const { bad, warn, accent, muted } = await colorVars(page);
    const delivery = (id) => colorOf(feedRow(page, `SMOKE/TEST M5 alert rule ${id} fired at close 91.5`).locator('td').last());
    expect(await delivery(1) === bad, `the failed delivery has the colour ${await delivery(1)}`);
    expect(await delivery(2) !== bad, 'a sent delivery is red');
    expect(await colorOf(feedRow(page, 'SMOKE/TEST UP confirmed @ 90').locator('td').last()) === bad, 'the failed watch message is not red in the feed');
    expect(await colorOf(page.locator('.timeline').getByText('Message failed', { exact: true })) === bad, 'the failed message is not red in its watch');
    const line = (id, text) => colorOf(ruleRow(page, id).getByText(text, { exact: true }));
    expect(await line(1, 'message failed') === bad, `the failed message of the rule has the colour ${await line(1, 'message failed')}`);
    expect(await line(2, 'message sent') === muted, 'a sent message of a rule is not neutral');
    expect(await colorOf(ruleRow(page, 3).locator('.pill')) === muted, 'the pill of an expired rule is not neutral');
    for (const title of ['Trend agent proposes to open long', 'Paper long opened on SMOKE/TEST at 90']) {
      const color = await colorOf(page.getByRole('link', { name: title, exact: true }).first());
      expect(color === accent && color !== warn, `${title} has the colour ${color}`);
    }
    const { runs } = await getJSON('/api/v1/runs?limit=50');
    await page.unrouteAll();
    await page.route(BASE + '/api/v1/runs?limit=50', (route) => route.fulfill({ json: { runs: runs.map((r) => ({ ...r, comparison: 'differ' })) } }));
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    const pill = page.locator('.pill').filter({ hasText: /^Differs from engine$/ }).first();
    await pill.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await colorOf(pill) === muted, `Differs from engine has the colour ${await colorOf(pill)}`);
  },
  'hide filtered-out signals hides exactly the signals that the filter held back': async (page) => {
    await openFeed(page);
    await page.getByRole('button', { name: 'Show all 60', exact: true }).click();
    const filter = page.getByRole('checkbox', { name: 'hide filtered-out signals' });
    const titles = () => page.locator('.feed tbody a').allTextContents();
    const expectTitles = async (state, shown, hidden) => {
      const got = await titles();
      expect(shown.every((t) => got.includes(t)) && !hidden.some((t) => got.includes(t)), `${state}: the feed shows ${JSON.stringify(got.slice(0, 8))}`);
    };
    const others = ['Trend agent proposes to open long', 'Paper long opened on SMOKE/TEST at 90', 'Paper short on SMOKE/TEST closed +1.00', 'SMOKE/TEST M5 alert rule 1 fired at close 91.5', 'SMOKE/TEST UP confirmed @ 90'];
    expect(await filter.isChecked(), 'the filter is off at the start');
    await expectTitles('on', [...PASSED, ...others], HELD_BACK);
    await filter.uncheck();
    await feedRow(page, HELD_BACK[0]).waitFor({ timeout: SETTLE_CAP_MS });
    // the feed stops at 60 rows, so the oldest rows can go
    await expectTitles('off', [...PASSED, ...HELD_BACK, 'SMOKE/TEST M5 alert rule 1 fired at close 91.5'], []);
    await filter.check();
    await expectTitles('on again', PASSED, HELD_BACK);
  },
  'the feed shows 10 alerts first, all after a press, and keeps the choice on the next read': async (page) => {
    const alerts = Array.from({ length: 12 }, (_, i) => ({ ...signal(0, 'alert', 1), time: minute(200 + i), price: 100 + i }));
    const answers = {
      desk: { instruments: [{ symbol: 'SMOKE/TEST', name: 'Smoke test' }] }, settings: { revision: 1, settings: { watchers: 'SMOKE/TEST|M5' } },
      signals: { signals: alerts }, runs: { runs: [] }, portfolio: { portfolio: { trades: [], positions: [] } }, 'alert-rules': { ok: true, rules: [] }, watches: { ok: true, watches: [] },
    };
    let reads = 0;
    await page.clock.install();
    await page.route(/\/api\/v1\/(?:desk|settings|signals|runs|portfolio|alert-rules|watches)(?:\?|$)/, (route) => {
      const path = new URL(route.request().url()).pathname.slice('/api/v1/'.length);
      if (path === 'signals') reads++;
      return route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: answers[path] });
    });
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const rows = page.locator('.feed tbody tr');
    await rows.first().waitFor({ timeout: SETTLE_CAP_MS });
    expect(await rows.count() === 10, `the feed shows ${await rows.count()} rows before the press`);
    const titles = await page.locator('.feed tbody a').allTextContents();
    expect(titles[0] === 'Buy flip SMOKE/TEST M5 at 111' && titles[9] === 'Buy flip SMOKE/TEST M5 at 102', `the newest first rows are ${titles.join(' | ')}`);
    await page.getByRole('button', { name: 'Show all 12', exact: true }).click();
    await rows.nth(11).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await rows.count() === 12, `the feed shows ${await rows.count()} rows after the press`);
    const before = reads, next = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/signals');
    await page.clock.fastForward(31_000);
    await next;
    await rows.nth(11).waitFor({ timeout: SETTLE_CAP_MS });
    expect(reads > before && await rows.count() === 12, `after the next read the feed shows ${await rows.count()} rows, with ${reads - before} reads`);
    await page.getByRole('button', { name: 'Show fewer', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByRole('button', { name: 'Show fewer', exact: true }).click();
    await rows.nth(11).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    expect(await rows.count() === 10, `the feed shows ${await rows.count()} rows after Show fewer`);
    expect(await page.getByRole('button', { name: 'Show all 12', exact: true }).count() === 1, 'the button after Show fewer is not Show all 12');
    // a feed of 10 rows or fewer shows no Show all button
    answers.signals = { signals: alerts.slice(0, 10) };
    const ten = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/signals');
    await page.clock.fastForward(31_000);
    await ten;
    await page.locator('.feed tbody a').filter({ hasText: 'Buy flip SMOKE/TEST M5 at 109' }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await page.locator('.feed tbody a').filter({ hasText: 'Buy flip SMOKE/TEST M5 at 111' }).count() === 0, 'the 10-row feed still shows the newest alert of the 12-row read');
    expect(await page.getByRole('button', { name: /^Show (?:all|fewer)/ }).count() === 0, 'a feed of 10 rows shows a Show all button');
    expect(await rows.count() === 10, `a feed of 10 rows shows ${await rows.count()} rows`);
  },
  'no page shows AM or PM in an en-US browser': async (page) => {
    await stubFeed(page);
    await positionStub(page, 'open');
    await page.route(BASE + '/api/v1/evaluation', (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: evaluation }));
    await stubInstrument(page);
    const read = async (what) => {
      const text = await page.evaluate(() => [document.body.innerText, ...[...document.querySelectorAll('[title]')].map((el) => el.title)].join('\n'));
      const found = text.match(/.*\b[AP]\.?M\b.*/);
      expect(!found, `${what} shows ${found?.[0]}`);
      expect(/\b\d\d:\d\d\b/.test(text), `${what} shows no time, so this check proves nothing`);
    };
    // the times that show only under the pointer
    const hover = async (chart) => { await chart.waitFor({ timeout: SETTLE_CAP_MS }); await chart.hover(); };
    const opened = {
      '/': async () => { await page.getByRole('checkbox', { name: /^Only with/ }).uncheck({ timeout: SETTLE_CAP_MS }); await hover(page.getByRole('img', { name: /M5 candles, last/ }).first()); },
      '/alerts': async () => { await page.locator('.feed').waitFor({ timeout: SETTLE_CAP_MS }); await page.locator('.timeline').waitFor({ timeout: SETTLE_CAP_MS }); await seeRule(page, 1, /Last fire/); },
      '/portfolio': async () => { await page.getByRole('cell', { name: '25 h 15 min' }).waitFor({ timeout: SETTLE_CAP_MS }); await hover(page.getByRole('img', { name: /Equity from/ })); },
      '/evaluation': () => page.getByText(/candles · .*20\d\d.* – .*20\d\d/).waitFor({ timeout: SETTLE_CAP_MS }), // the baseline window keeps its year
      '/positions/[id]': () => page.getByRole('heading', { name: /^Audit trail/ }).waitFor({ timeout: SETTLE_CAP_MS }),
      '/instruments/[slug]': async () => { await page.getByText('Short reason').first().waitFor({ timeout: SETTLE_CAP_MS }); await hover(page.locator('.chart-card svg[role="img"]')); },
    };
    for (const [route, ready] of Object.entries(opened)) {
      await page.goto(BASE + targets[route], { waitUntil: 'load' });
      expect(await page.evaluate(() => navigator.language) === 'en-US', 'the browser is not en-US');
      await ready();
      await read(route);
    }
    // the runs list and a run show their times only in the tooltips
    await page.unrouteAll();
    for (const route of ['/runs', '/runs/[id]']) {
      await page.goto(BASE + targets[route], { waitUntil: 'load' });
      await page.locator('time[title]').first().waitFor({ timeout: SETTLE_CAP_MS });
      await read(route);
    }
  },
  'a held time reads in hours and minutes on Portfolio and on the position page': async (page) => {
    await positionStub(page, 'open');
    await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
    const table = page.locator('section.card').filter({ has: page.getByRole('heading', { name: /^Agent positions/ }) }).getByRole('table');
    await table.getByRole('columnheader', { name: 'Held', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await table.getByRole('cell', { name: '25 h 15 min', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.goto(BASE + targets['/positions/[id]'], { waitUntil: 'load' });
    await page.getByText('25 h 15 min held', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.unrouteAll();
    await positionStub(page, 'closed');
    await page.reload({ waitUntil: 'load' });
    await page.getByText('stop, after 25 h 15 min', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
  },
  'every field has a font of at least 16 px on a touch device': async (desktop) => {
    const context = await desktop.context().browser().newContext({ viewport: VIEWPORTS.phone, hasTouch: true, isMobile: true });
    try {
      await noSuggestions(context);
      const page = await context.newPage();
      await stubMarket(page);
      const measure = async (what) => {
        const sizes = await page.locator('input:not([type=checkbox]), select, textarea').evaluateAll((els) => els.map((el) => [el.outerHTML.slice(0, 100), parseFloat(getComputedStyle(el).fontSize)]));
        expect(sizes.length, `${what} has no field, so this check proves nothing`);
        const small = sizes.filter(([, size]) => size < 16);
        expect(!small.length, `${what} has fields below 16 px: ${JSON.stringify(small)}`);
      };
      for (const [route, field] of [['/', '.controls.below select'], ['/instruments/[slug]', '.copilot textarea'], ['/catalogue', 'main textarea'], ['/settings', 'select'], ['/runs', 'select'], ['/runs/coverage', 'input']]) {
        await page.goto(BASE + targets[route], { waitUntil: 'load' });
        if (field.startsWith('.copilot')) await openCopilot(page);
        await page.locator(field).first().waitFor({ timeout: SETTLE_CAP_MS });
        await measure(route);
      }
      const { dialog } = await openStrategies(page, { status: 200, json: {} });
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await page.getByRole('textbox', { name: 'Strategy prompt', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await measure('/strategies');
      await openFeed(page);
      await page.getByRole('button', { name: 'Edit rule 1', exact: true }).click();
      await page.getByRole('form', { name: 'Edit rule 1' }).waitFor({ timeout: SETTLE_CAP_MS });
      await measure('/alerts');
    } finally { await context.close(); }
  },
  'the menu covers no item that the keyboard reaches backwards on a phone, and the ring of a feed link is inside the link': async (page) => {
    await openFeed(page, VIEWPORTS.phone);
    await page.getByRole('button', { name: 'Show all 60', exact: true }).click();
    await page.locator('.feed a').last().focus();
    const covered = [];
    const feedRings = [];
    let steps = 0;
    for (; steps < 120; steps++) {
      await page.keyboard.press(`Shift+${TAB}`);
      const at = await page.evaluate(async () => {
        const el = document.activeElement;
        if (!el || el === document.body || el.closest('.nav')) return null;
        const item = { item: el.outerHTML.slice(0, 100), feedRing: el.matches('.feed a') ? getComputedStyle(el).outlineOffset : null };
        const read = () => ({ top: el.getBoundingClientRect().top, menu: document.querySelector('.nav').getBoundingClientRect().bottom });
        let place = read();
        // the browser can scroll the item into view some frames after the key
        for (const end = performance.now() + 500; place.top < place.menu && performance.now() < end; place = read()) await new Promise(requestAnimationFrame);
        return { ...place, ...item };
      });
      if (!at) break;
      if (at.top < at.menu) covered.push(at);
      if (at.feedRing) feedRings.push(at.feedRing);
    }
    expect(steps > 60 && steps < 120, `the focus made ${steps} steps before the menu`);
    expect(!covered.length, `${covered.length} of ${steps} items are behind the menu, the first is ${JSON.stringify(covered[0])}`);
    expect(feedRings.length && feedRings.every((offset) => offset === '-2px'), `the feed links have the outline offsets ${JSON.stringify(feedRings)}, want -2px`);
  },
  'the focused menu link, chart and timeframe button show their ring': async (page) => {
    await stubInstrument(page);
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    const ring = (el) => { const s = getComputedStyle(el); return `${s.outlineStyle} ${s.outlineWidth} ${s.outlineOffset}`; };
    for (const [name, item, want] of [
      ['menu link', page.locator('.nav .brand'), 'solid 2px -2px'],
      ['timeframe button', page.getByRole('group', { name: 'Granularity' }).getByRole('button').first(), 'solid 2px -4px'],
      ['chart', page.locator('.chart-card svg[role="img"]'), 'solid 2px -2px'],
    ]) {
      await tabTo(page, item);
      const got = await item.evaluate(ring);
      expect(got === want, `the ${name} has the outline ${got}, want ${want}`);
    }
  },
  'the equity tooltip stays inside the chart on a phone and has the fill of a card in every design':async (page) => {
    await stubFeed(page);
    await page.setViewportSize(VIEWPORTS.phone);
    await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
    const chart = page.getByRole('img', { name: /^Equity from/ });
    await chart.waitFor({ timeout: SETTLE_CAP_MS });
    const { width } = await chart.boundingBox();
    for (const x of [1, width / 4, width / 2, width * 3 / 4, width - 1]) {
      await chart.hover({ position: { x, y: 100 } });
      const at = await chart.evaluate((svg) => {
        const box = svg.parentElement.getBoundingClientRect(), tip = svg.nextElementSibling.getBoundingClientRect();
        return { left: tip.left - box.left, right: box.right - tip.right, page: document.documentElement.scrollWidth };
      });
      expect(at.left >= -0.5 && at.right >= -0.5 && at.page <= VIEWPORTS.phone.width, `at ${x} px the tooltip is at ${JSON.stringify(at)}`);
    }
    for (const design of ['', ...LOOKS.design]) {
      await page.evaluate((name) => { document.documentElement.dataset.design = name; }, design);
      await chart.hover({ position: { x: width / 2, y: 100 } }); // a design can move the edge of the chart away from the pointer
      const tip = page.locator('svg + .tip');
      await tip.waitFor({ timeout: SETTLE_CAP_MS });
      const [fill, card] = await tip.evaluate((el) => {
        const surface = Object.assign(document.createElement('i'), { style: 'background: var(--surface)' });
        document.body.append(surface);
        return [el, surface].map((e) => getComputedStyle(e).backgroundColor);
      });
      expect(fill === card, `in the design "${design}" the tooltip has the fill ${fill}, want ${card}`);
    }
  },
  ...Object.fromEntries(Object.entries(VIEWPORTS).map(([vp, viewport]) => [`the chart box keeps its width and stays off the focus ring at every bar on ${vp}`, async (page) => {
    await stubInstrument(page);
    const live = structuredClone(fixture['GET /instruments/*/live']);
    live.candles = Array.from({ length: 20 }, (_, i) => ({ ...live.candles[0], time: minute(i * 5) }));
    // the reason makes the box wider than its limit at each bar
    live.signals = live.candles.map((c) => ({ ...FEED.signals.signals[0], time: c.time }));
    await page.route(/\/api\/v1\/instruments\/smoke-test\/live/, (route) => route.fulfill({ json: live }));
    await page.setViewportSize(viewport);
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    const chart = page.getByRole('img', { name: /^Candle chart of 20 bars/ });
    await chart.waitFor({ timeout: SETTLE_CAP_MS });
    await chart.focus();
    await page.keyboard.press('ArrowRight'); // the last bar
    const tip = page.locator('.chart-card .chart-tip');
    for (let bar = 20; bar > 0; bar--) {
      const at = await tip.evaluate((el) => {
        const box = el.parentElement.getBoundingClientRect(), r = el.getBoundingClientRect();
        return { left: r.left - box.left, right: box.right - r.right, width: r.width, want: Math.min(420, box.width * 0.8) };
      });
      expect(at.left >= 3.5 && at.right >= 3.5 && Math.abs(at.width - at.want) < 1, `at bar ${bar} the box is at ${JSON.stringify(at)}`);
      await page.keyboard.press('ArrowLeft');
    }
  }])),
  'a long tool argument does not widen the run page at 320 px': async (page) => {
    const detail = await getJSON('/api/v1' + runPath);
    const call = detail.events.find((e) => e.kind === 'tool_call');
    call.payload.args = { reason: 'x'.repeat(200) };
    call.at = new Date(new Date(call.at).setHours(0, 5, 12, 0)).toISOString();
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
    await page.setViewportSize({ width: 320, height: 700 });
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    await page.getByText('x'.repeat(200)).waitFor({ timeout: SETTLE_CAP_MS });
    await page.locator('.chart-card svg[role="img"]').waitFor({ timeout: SETTLE_CAP_MS });
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= 320, `the page is ${width} px wide`);
    const times = await page.locator('.timeline .t').allTextContents();
    expect(times.includes('00:05:12'), `the tool call just after midnight is not 00:05:12 in ${times.join(', ')}`);
  },
});

const FAILED_RUN = { status: 'failed', comparison: 'agree', stopReason: 'model gateway: not_configured',
  proposal: { action: 'hold', reasoning: 'fail-safe hold: model gateway: not_configured' }, validation: { valid: true, reasons: ['fail-safe hold recorded; nothing to execute'], freshnessSeconds: 0, priceUsed: 0, committed: false } };
const EXPIRED_RUN = { ...FAILED_RUN, status: 'expired', stopReason: 'expired in queue' };
const FAIL_SAFE_RUN = { ...FAILED_RUN, status: 'succeeded', stopReason: 'malformed decision', proposal: { action: 'hold', reasoning: 'fail-safe hold: malformed decision' } };
// a hold without a usable answer that the safety checks also refused still counts only as no decision
const FAIL_SAFE_INVALID_RUN = { ...FAIL_SAFE_RUN, validation: { ...FAILED_RUN.validation, valid: false, reasons: ['the price is stale'] } };
// an accepted trade whose model repeats the fail-safe text is still a decision
const ECHO_RUN = { status: 'succeeded', comparison: 'differ', stopReason: 'completed', proposal: { action: 'open', side: 'long', stop: 90, reasoning: 'fail-safe hold: x' },
  validation: { valid: true, reasons: [], freshnessSeconds: 3, priceUsed: 93.02, committed: true } };
const REJECTED_RUN = { status: 'succeeded', comparison: 'differ', stopReason: 'completed', proposal: { action: 'open', side: 'long', stop: 99, reasoning: 'Trend is up.' },
  validation: { valid: false, reasons: ['stop 99 is not below the price 93.02', 'the price is stale'], freshnessSeconds: 3, priceUsed: 93.02, committed: false } };
const ENGINE_HOLD = { legacyDecision: { action: 'hold', reasoning: 'Stored engine reasoning' } };
const cardOf = (page, name) => page.locator('section.card').filter({ has: page.getByRole('heading', { name, exact: true }) });
const openRun = async (page, run) => {
  const detail = await getJSON('/api/v1' + runPath);
  Object.assign(detail.run, ENGINE_HOLD, run);
  await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
  await page.goto(BASE + runPath, { waitUntil: 'load' });
  await cardOf(page, 'Engine decision').waitFor({ timeout: SETTLE_CAP_MS });
};
// opens /runs with one row for each given change of the seeded run, numbered from 1
const openRuns = async (page, changes, degraded = []) => {
  const { runs } = await getJSON('/api/v1/runs?limit=50');
  const seeded = runs.find((r) => runPath.endsWith(`/${r.id}`));
  await page.route(BASE + '/api/v1/runs?limit=50', (route) => route.fulfill({ json: { runs: changes.map((c, i) => ({ ...seeded, ...ENGINE_HOLD, ...c, id: i + 1 })) } }));
  await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, degraded } }));
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  await page.locator('tbody tr').first().waitFor({ timeout: SETTLE_CAP_MS });
};
// the element lies inside the window and inside its table before any scroll
const expectInFirstView = async (locator, what) => {
  await locator.waitFor({ timeout: SETTLE_CAP_MS });
  const at = await locator.evaluate((el) => {
    const r = el.getBoundingClientRect(), right = Math.min(innerWidth, el.closest('.scroll')?.getBoundingClientRect().right ?? innerWidth);
    return { scrolled: scrollY, top: r.top, bottom: r.bottom, left: r.left, right: r.right, maxRight: right, maxBottom: innerHeight };
  });
  expect(at.scrolled === 0 && at.top >= 0 && at.left >= 0 && at.bottom <= at.maxBottom && at.right <= at.maxRight, `${what} is outside the first view: ${JSON.stringify(at)}`);
};
const openPosition = async (page, events) => {
  const answer = await getJSON('/api/v1' + targets['/positions/[id]']);
  answer.position.needsAttention = true;
  answer.events = events.map(([kind, payload], i) => ({ id: i + 1, at: `2026-01-02T12:0${i}:00Z`, kind, payload }));
  await page.unrouteAll();
  await page.route(BASE + '/api/v1' + targets['/positions/[id]'], (route) => route.fulfill({ json: answer }));
  await page.goto(BASE + targets['/positions/[id]'], { waitUntil: 'load' });
  await page.locator('.msg.err').waitFor({ timeout: SETTLE_CAP_MS });
};

Object.assign(PAGE_CHECKS, {
  'the runs list shows no proposal and no result for a run without a decision': async (page) => {
    await openRuns(page, [FAILED_RUN, EXPIRED_RUN, FAIL_SAFE_RUN, FAIL_SAFE_INVALID_RUN, REJECTED_RUN, {}]);
    const heads = await page.locator('thead th').allTextContents();
    expect(heads.slice(0, 2).join() === 'Run,Status', `the columns are ${heads.join()}`);
    const cells = async (row) => (await page.locator('tbody tr').nth(row).locator('td').allTextContents()).filter((_, i) => [1, 3, 4, 5].includes(i)).join('|');
    for (const [row, want] of ['Failed|–|hold|–', 'Expired|–|hold|–', 'No decision|–|hold|–', 'No decision|–|hold|–', 'Rejected|open longrejected by checks|hold|Differs from engine'].entries()) {
      expect(await cells(row) === want, `row ${row + 1} reads ${await cells(row)}, want ${want}`);
    }
    expect((await cells(5)).startsWith('Done|open short'), `a normal run reads ${await cells(5)}`);
  },
  'a run without a decision shows the cause first and keeps the engine decision': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    for (const [run, pill] of [[FAILED_RUN, 'Failed'], [EXPIRED_RUN, 'Expired'], [FAIL_SAFE_RUN, 'No decision'], [FAIL_SAFE_INVALID_RUN, 'No decision']]) {
      await page.unrouteAll();
      await openRun(page, run);
      expect(await page.locator('.msg.err').count() === 1, `${pill}: the page has ${await page.locator('.msg.err').count()} red boxes`);
      await expectInFirstView(page.getByText('No decision, nothing was traded', { exact: true }), 'the headline');
      await expectInFirstView(page.locator('.msg.err').getByText(run.stopReason), 'the cause');
      expect(await page.locator('.top .pill').allTextContents().then((t) => t.join()) === pill, `${pill}: the header has other badges`);
      const proposal = await cardOf(page, 'Agent proposal').innerText();
      expect(!/hold|safety checks|engine/i.test(proposal), `${pill}: the proposal card reads ${proposal}`);
      expect(await cardOf(page, 'Engine decision').getByText('Stored engine reasoning', { exact: true }).isVisible(), `${pill}: the engine decision is hidden`);
      expect(await cardOf(page, 'Engine decision').locator('.pill').count() === 0, `${pill}: the engine card compares`);
      const settings = page.locator('.msg.err').getByRole('link', { name: 'Open Settings' });
      expect(await settings.count() === (run === FAILED_RUN ? 1 : 0), `${pill}: ${await settings.count()} links to Settings`);
    }
  },
  'an accepted trade with the fail-safe text in its reasoning shows its proposal and Done': async (page) => {
    await openRun(page, ECHO_RUN);
    expect(await page.locator('.top').getByText('Done', { exact: true }).isVisible(), 'the header does not show Done');
    expect(await page.getByText('No decision, nothing was traded', { exact: true }).count() === 0, 'the page denies the trade');
    const proposal = await cardOf(page, 'Agent proposal').innerText();
    expect(proposal.includes('open long') && proposal.includes(ECHO_RUN.proposal.reasoning), `the proposal card reads ${proposal}`);
  },
  'a rejected run shows the first reason in the first view and no green Done': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    await openRun(page, REJECTED_RUN);
    await expectInFirstView(page.locator('.top').getByText('Rejected', { exact: true }), 'Rejected');
    const reason = page.getByText(REJECTED_RUN.validation.reasons[0], { exact: true });
    await expectInFirstView(reason, 'the first reason');
    expect((await reason.boundingBox()).y < (await page.locator('.chart-card').boundingBox()).y, 'the chart stands above the reasons');
    expect(await page.getByText('Done', { exact: true }).count() === 0, 'the page shows Done');
    expect(await cardOf(page, 'Agent proposal').getByText('Rejected by the safety checks', { exact: true }).isVisible(), 'the proposal card has no check badge');
    await cardOf(page, 'Market data at the time').waitFor({ timeout: SETTLE_CAP_MS });
  },
  'Rejected is readable in the runs list at phone width': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    await openRuns(page, [REJECTED_RUN]);
    await expectInFirstView(page.locator('tbody').getByText('Rejected', { exact: true }), 'Rejected');
    expect(await page.locator('tbody').getByText('Done', { exact: true }).count() === 0, 'the list shows Done');
  },
  'only an unfinished run has a Cancel button': async (page) => {
    for (const [status, want] of [['running', 1], ['queued', 1], ['waiting_for_event', 1], ['succeeded', 0], ['failed', 0], ['cancelled', 0], ['expired', 0]]) {
      await page.unrouteAll();
      await openRun(page, { status, cancelRequested: false });
      const count = await page.getByRole('button', { name: 'Cancel run', exact: true }).count();
      expect(count === want, `a ${status} run has ${count} Cancel buttons`);
    }
  },
  'the health card stands below the runs while all is well and above them with a fault': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    const order = async () => {
      await cardOf(page, 'Pipeline health').waitFor({ timeout: SETTLE_CAP_MS });
      const top = async (name) => (await cardOf(page, name).boundingBox()).y;
      return await top('Pipeline health') < await top('Runs') ? 'health first' : 'runs first';
    };
    await openRuns(page, [{}, {}]);
    await expectInFirstView(page.locator('tbody tr').first().getByRole('link', { name: '#1', exact: true }), 'the first run');
    expect(await order() === 'runs first', 'the health card stands above the runs');
    await cardOf(page, 'Pipeline health').getByText('Runs in progress', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await cardOf(page, 'Runs').getByText(/ · model spend today \$\d+\.\d\d of \$\d+\.\d\d$/).waitFor({ timeout: SETTLE_CAP_MS });
    await page.unrouteAll();
    await openRuns(page, [{}, {}], [{ name: 'feed_age', detail: 'stored candles are behind' }]);
    expect(await order() === 'health first', 'the health card stands below the runs despite a fault');
    await expectInFirstView(page.getByText('feed age', { exact: true }), 'the fault');
  },
  'the red box on a position shows the newest stored cause': async (page) => {
    const why = ['attention', { why: '3 wakes in a row got no answer' }];
    const gap = ['feed_gap', { from: '2026-01-02T12:00:00Z', to: '2026-01-02T12:09:00Z', note: 'bars in this span were not judged' }];
    // these kinds never fill the box
    const later = ['wake_failed', { note: 'no answer; the stop stays in force' }], skip = ['wake_skipped', { why: 'an earlier wake has not finished' }];
    const general = 'a failed agent wake, a gap in the price feed';
    for (const [events, want] of [
      [[gap, why, later], why[1].why], [[why, gap, later], gap[1].note], [[why, ['wake_refused', { why: 'over the size limit', note: 'unused' }]], 'over the size limit'],
      [[why, skip], why[1].why], [[skip], general], [[why, ['attention', {}]], general], [[later], general],
    ]) {
      await openPosition(page, events);
      const text = await page.locator('.msg.err').innerText();
      expect(text.startsWith(`This position needs attention: ${want}`), `the box reads ${text}, want ${want}`);
    }
  },
  'the audit trail shows each reason without a click': async (page) => {
    await openPosition(page, [
      ['attention', { why: 'why text', note: 'hidden' }], ['feed_gap', { note: 'note text', reason: 'hidden' }], ['wake_hold', { rejected: ['first rule', 'second rule'] }],
      ['exit', { reason: 'stop' }], ['wake_hold', { rejected: null, reasoning: 'reasoning text' }], ['trail', { stop: 95 }],
    ]);
    const rows = await page.locator('tbody tr').evaluateAll((trs) => trs.map((tr) => {
      const [, kind, detail] = tr.cells;
      return `${kind.innerText}|${[...detail.childNodes].filter((n) => n.nodeType === Node.TEXT_NODE).map((n) => n.data).join('')}|${detail.querySelector('details').open}`;
    }));
    const want = ['trail||false', 'wake hold|reasoning text|false', 'exit|stop|false', 'wake hold|first rule; second rule|false', 'feed gap|note text|false', 'attention|why text|false'];
    expect(JSON.stringify(rows) === JSON.stringify(want), `the rows read ${JSON.stringify(rows)}`);
  },
  'the agent list and the agents panel name a rejected last run and one without a decision, and the panel a rejected check': async (page) => {
    const wanted = [['Rejected', REJECTED_RUN], ['No decision', FAIL_SAFE_RUN], ['Done', ECHO_RUN]];
    const agents = wanted.map(([name, { status, proposal, validation }], i) => ({
      id: `last-${i}`, name: `Agent ${name}`, instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'llm', enabled: true, legacy: false, strategy: 'Trend', strategyName: 'Trend', allowedTools: [],
      lastRunId: i + 1, lastStatus: status, lastAt: '2026-01-02T12:00:00Z', lastProposal: proposal, lastValidation: validation,
    }));
    const row = (name) => page.locator('.agent-row').filter({ hasText: `Agent ${name}` });
    const expectPills = async () => {
      for (const [name] of wanted) {
        await row(name).locator('.agent-title').click();
        const last = row(name).locator('div').filter({ has: page.getByRole('link', { name: /^Last run #/ }) }).last();
        await last.waitFor({ timeout: SETTLE_CAP_MS });
        const pills = (await last.locator('.pill').allTextContents()).join();
        expect(pills === name, `the last run shows ${pills}, want ${name}`);
      }
    };
    await page.route(BASE + '/api/v1/agents', (route) => route.fulfill({ json: { agents } }));
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    await expectPills();
    await openAlert(page, 'granularity=M5', [], { agents });
    await expectPills();
    await page.route(BASE + '/api/v1/runs', (route) => route.fulfill({ json: { runs: [{ runId: 77 }] } }));
    await page.route(BASE + '/api/v1/runs/77', (route) => route.fulfill({ json: { run: { ...REJECTED_RUN, id: 77 } } }));
    await row('Done').getByRole('button', { name: 'Check this one now', exact: true }).click();
    await row('Done').getByText('Rejected by checks (open long)').waitFor({ timeout: SETTLE_CAP_MS });
    const pills = (await row('Done').locator('.pill').allTextContents()).join();
    expect(pills === 'Rejected,Done', `the check and the last run show ${pills}`);
  },
  'the label of the filter Only failed or rejected is at least 44 px high on a phone': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    await openRuns(page, [{}]);
    const { height } = await page.locator('label').filter({ hasText: 'Only failed or rejected' }).boundingBox();
    expect(height >= 44, `the label is ${height} px high`);
  },
  'the chart link of a position on M15 opens M15 from the position page and from the Portfolio': async (page) => {
    const { position } = await getJSON('/api/v1' + targets['/positions/[id]']);
    const { portfolio } = structuredClone(FEED.portfolio);
    portfolio.positions[0].granularity = portfolio.trades[0].granularity = 'M15';
    await stubMarket(page);
    await page.route(BASE + '/api/v1' + targets['/positions/[id]'], (route) => route.fulfill({ json: { position: { ...position, granularity: 'M15' }, events: [] } }));
    await page.route(BASE + '/api/v1/portfolio', (route) => route.fulfill({ json: { portfolio } }));
    const detail = await getJSON('/api/v1/instruments/smoke-test');
    await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => {
      const granularity = new URL(route.request().url()).searchParams.get('granularity') ?? 'M5';
      return route.fulfill({ json: { ...detail, granularity, granularities: ['M5', 'M15'].map((g) => ({ granularity: g, candles: 3, last: null })) } });
    });
    const link = (within) => within.getByRole('link', { name: 'SMOKE/TEST', exact: true }).first();
    for (const [what, path, find] of [
      ['the position page', targets['/positions/[id]'], () => link(page.getByRole('heading', { level: 1 }))],
      ['an open position', '/portfolio', () => link(cardOf(page, 'Open positions (1)'))],
      ['a closed trade', '/portfolio', () => link(cardOf(page, 'Closed trades (15)'))],
    ]) {
      await page.goto(BASE + path, { waitUntil: 'load' });
      await find().click({ timeout: SETTLE_CAP_MS });
      await page.getByRole('heading', { name: 'Chart · M15', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(new URL(page.url()).search === '?granularity=M15', `${what} opens ${page.url()}`);
    }
  },
  'the placeholder of the copilot field has a contrast of at least 4.5 in light and dark': async (page) => {
    await stubMarket(page);
    for (const colorScheme of THEMES) {
      await page.emulateMedia({ colorScheme });
      await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
      const field = page.getByLabel('Message', { exact: true });
      await openCopilot(page);
      const at = await field.evaluate((el) => {
        const { color, opacity } = getComputedStyle(el, '::placeholder'), { backgroundColor } = getComputedStyle(el);
        const luminance = (rgb) => {
          const [r, g, b] = rgb.match(/[\d.]+/g).map((c) => (c /= 255) <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
          return 0.2126 * r + 0.7152 * g + 0.0722 * b;
        };
        const [hi, lo] = [luminance(color), luminance(backgroundColor)].sort((x, y) => y - x);
        return { color, backgroundColor, opacity, ratio: (hi + 0.05) / (lo + 0.05) };
      });
      expect(at.color === (await colorVars(page)).muted && at.opacity === '1' && at.ratio >= 4.5, `${colorScheme}: the placeholder is ${JSON.stringify(at)}`);
    }
  },
  'the link and the title read Missed decisions': async (page) => {
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    await page.getByRole('link', { name: 'Missed decisions', exact: true }).click();
    await page.getByRole('heading', { name: 'Missed decisions', exact: true, level: 1 }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(new URL(page.url()).pathname === '/runs/coverage', `the link opened ${page.url()}`);
    await page.getByRole('button', { name: 'Check', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
  },
});

// The instrument page of an alert link: 80 M5 candles and signals on the bar of 4 hours before the last one. The fixture
// price of 93.02 is the price now. The browser answers the page, because the seeded instrument has no candle and no bot.
const bar = (i) => minute(i * 5).replace('.123456789', '.000000000');
const ALERT_BAR = 31;
const IMPULSE_REASON = 'The volume is 3.1 times the average of the 20 bars before. The close is above the 20-bar high, and the next resistance is 2.4 ATR away, which leaves room for the move. The spread is normal, and the higher timeframe points in the same direction. End of the reason.';
const barSignal = (kind, signal, verdict, price, reason) => ({ kind, signal, verdict, price, reason, granularity: 'M5', time: bar(ALERT_BAR) });
const ALERT_SIGNALS = [barSignal('supertrend-flip', 'sell', 'suppress', 69.7, 'The trend of the higher timeframe is up.'), barSignal('volume-impulse', 'buy', 'alert', 69.74, IMPULSE_REASON)];
const candle = (i) => ({ time: bar(i), open: 69.5, high: 69.9, low: 69.1, close: i % 2 ? 69.6 : 69.4, volume: 100 + i, complete: true });
// opens the page with this query; a later push to `live.candles` is a new bar for the next poll
// with a `history`, the first live read fails and the chart draws the history until the next poll
const openAlert = async (page, query, signals = ALERT_SIGNALS, { history = [], halted = false, agents = [], botDecisions = {} } = {}) => {
  let liveFails = history.length > 0;
  const live = { source: 'store', symbol: 'SMOKE/TEST', fetchedAt: bar(80), candles: Array.from({ length: 80 }, (_, i) => candle(i)), supertrend: Array.from({ length: 80 }, (_, i) => ({ time: bar(i), value: 66, trend: 'up' })), signals, quote: { last: 93.02 } };
  const detail = await getJSON('/api/v1/instruments/smoke-test');
  await stubMarket(page);
  await page.route(/\/api\/v1\/instruments\/smoke-test\/live/, (route) => {
    if (!liveFails) return route.fulfill({ json: live });
    liveFails = false;
    return route.fulfill({ status: 502, json: { error: 'no live data' } });
  });
  await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => {
    const granularity = new URL(route.request().url()).searchParams.get('granularity') ?? 'M5';
    const on = granularity === 'M5'; // the only pair with a bot
    return route.fulfill({ json: { ...detail, botState: { configured: on, enabled: on, halted, strategyName: null, strategyRef: null, openPosition: null }, granularity, granularities: ['M1', 'M5'].map((g) => ({ granularity: g, candles: 80, last: null })), candles: history, signals, trades: [], agents, botDecisions } });
  });
  await page.goto(`${BASE}/instruments/smoke-test?${query}`, { waitUntil: 'load' });
  await alertChart(page).waitFor({ timeout: SETTLE_CAP_MS });
  return live;
};
const alertChart = (page) => page.locator('.chart-card svg[role="img"]');
const alertLine = (page) => page.getByRole('note', { name: 'Alert', exact: true });
const alertMark = (page) => alertChart(page).getByText('alert', { exact: true });
const barsShown = async (page) => Number(/of (\d+) bars/.exec(await alertChart(page).getAttribute('aria-label'))[1]);
const localTime = (page, i) => page.evaluate((t) => new Date(t).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), bar(i).replace('000000000', '000'));
const linkTo = (i) => encodeURIComponent(bar(i).replace('.000000000', ''));
// each page with a full chart; the chart of the page is the svg image directly in the box of the chart
const pageChart = (page) => page.locator('.card div > svg[role="img"]');
const CHART_PAGES = {
  instrument: (page) => openAlert(page, 'granularity=M5'),
  run: async (page) => { await openRun(page, {}); await pageChart(page).waitFor({ timeout: SETTLE_CAP_MS }); },
  portfolio: async (page) => { await stubFeed(page); await page.goto(BASE + '/portfolio', { waitUntil: 'load' }); await pageChart(page).waitFor({ timeout: SETTLE_CAP_MS }); },
};

Object.assign(PAGE_CHECKS, {
  ...Object.fromEntries(Object.entries(VIEWPORTS).map(([vp, viewport]) => [`an impulse link shows the alert, its price, reason and bar in the first view on ${vp}`, async (page) => {
    await page.setViewportSize(viewport);
    await openAlert(page, `granularity=M5&t=${linkTo(ALERT_BAR)}&kind=volume-impulse`);
    const text = await alertLine(page).innerText();
    const head = `Volume impulse, buy · ${await localTime(page, ALERT_BAR)} · price then 69.740 · +23.280 since\n`;
    expect(text.startsWith(head) && text.endsWith(IMPULSE_REASON) && !text.includes('higher timeframe is up'), `the alert line reads ${text}`);
    const line = await alertLine(page).boundingBox();
    expect(line.y >= 0 && line.y + line.height <= viewport.height, `the alert line is at ${JSON.stringify(line)}`);
    const [mark, chart] = [await alertMark(page).boundingBox(), await alertChart(page).boundingBox()];
    expect(mark.x >= chart.x && mark.x + mark.width <= chart.x + chart.width, `the mark is at ${JSON.stringify(mark)} in ${JSON.stringify(chart)}`);
    expect(await barsShown(page) >= 80 - ALERT_BAR, `the chart shows ${await barsShown(page)} bars`);
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= viewport.width, `the page is ${width} px wide`);
  }])),
  'a rule link names no signal as the cause and marks its bar': async (page) => {
    await openAlert(page, `granularity=M5&t=${linkTo(40)}`);
    const plain = await alertLine(page).innerText();
    expect(plain === `Alert · ${await localTime(page, 40)} · price then 69.400 · +23.620 since`, `without a signal the line reads ${plain}`);
    await alertMark(page).waitFor({ timeout: SETTLE_CAP_MS });
    await openAlert(page, `granularity=M5&t=${linkTo(ALERT_BAR)}`);
    const text = await alertLine(page).innerText();
    expect(text.startsWith(`Alert · ${await localTime(page, ALERT_BAR)} · price then 69.740 · `) && text.includes('\nVolume impulse, buy on this bar') && text.includes('\nSell flip on this bar'), `with signals the line reads ${text}`);
    await alertMark(page).waitFor({ timeout: SETTLE_CAP_MS });
  },
  'the alert bar stays in the chart when live data replaces the history after a failed first read': async (page) => {
    await page.setViewportSize(VIEWPORTS.phone);
    const markInChart = async (state) => {
      const [mark, chart] = [await alertMark(page).boundingBox({ timeout: SETTLE_CAP_MS }), await alertChart(page).boundingBox()];
      expect(mark.x >= chart.x && mark.x + mark.width <= chart.x + chart.width, `${state}: the mark is at ${JSON.stringify(mark)} in ${JSON.stringify(chart)}`);
    };
    await openAlert(page, `granularity=M5&t=${linkTo(ALERT_BAR)}&kind=volume-impulse`, ALERT_SIGNALS, { history: Array.from({ length: 50 }, (_, i) => candle(i)) });
    await page.getByText('Live data unavailable: no live data. Showing imported history.').waitFor({ timeout: SETTLE_CAP_MS });
    await markInChart('history');
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await page.getByRole('img', { name: new RegExp(`to ${(await localTime(page, 79)).slice(-5)}\\.`) }).waitFor({ timeout: SETTLE_CAP_MS });
    await markInChart('live data');
  },
  'without an alert link the zoom and the focus of the chart stay when live data replaces the history': async (page) => {
    await openAlert(page, 'granularity=M5', ALERT_SIGNALS, { history: Array.from({ length: 50 }, (_, i) => candle(i)) });
    await page.getByText('Live data unavailable: no live data. Showing imported history.').waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByRole('button', { name: 'Show fewer candles' }).click();
    const zoomed = await barsShown(page);
    expect(zoomed < 50, `the zoomed history shows ${zoomed} bars`);
    await alertChart(page).focus();
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await page.getByRole('img', { name: new RegExp(`to ${(await localTime(page, 79)).slice(-5)}\\.`) }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await barsShown(page) === zoomed, `the live data changed the zoom from ${zoomed} to ${await barsShown(page)} bars`);
    expect(await alertChart(page).evaluate((el) => el === document.activeElement), 'the chart lost the focus');
  },
  'an alert outside the loaded candles shows its time and no change': async (page) => {
    await openAlert(page, `granularity=M5&t=${linkTo(-60)}&kind=volume-impulse`);
    const text = await alertLine(page).innerText();
    expect(text === `Alert · ${await localTime(page, -60)} · This bar is not in the chart.`, `the line reads ${text}`);
    expect(await alertMark(page).count() === 0, 'the chart marks a bar');
  },
  'the alert goes away with the timeframe, and zoom, live updates and a reload do not bring it back': async (page) => {
    for (const query of ['granularity=M5', 'granularity=M5&t=soon']) {
      await openAlert(page, query);
      expect(await alertLine(page).count() + await alertMark(page).count() === 0, `${query} shows an alert`);
    }
    await page.setViewportSize(VIEWPORTS.phone);
    const live = await openAlert(page, `granularity=M5&t=${linkTo(ALERT_BAR)}&kind=volume-impulse`);
    const first = await barsShown(page);
    await page.getByRole('button', { name: 'Show fewer candles' }).click();
    const zoomed = await barsShown(page);
    expect(zoomed < first && await alertMark(page).count() === 0, `the zoom from ${first} to ${zoomed} bars still shows the alert bar`);
    live.candles.push({ ...candle(80), close: 69.8 });
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await page.getByRole('img', { name: new RegExp(`to ${(await localTime(page, 80)).slice(-5)}\\.`) }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await barsShown(page) === zoomed && await alertMark(page).count() === 0, 'the live update moved the view back to the alert');
    const pressed = page.getByRole('button', { name: 'M1', exact: true, pressed: true });
    await page.getByRole('button', { name: 'M1', exact: true }).click();
    for (const step of ['the click', 'the reload']) {
      await pressed.waitFor({ timeout: SETTLE_CAP_MS });
      await page.getByRole('heading', { name: 'Chart · M1' }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(new URL(page.url()).search === '?granularity=M1', `after ${step} the address is ${page.url()}`);
      expect(await alertLine(page).count() === 0, `after ${step} the alert line stays`);
      if (step === 'the click') await page.reload({ waitUntil: 'load' });
    }
  },
  ...Object.fromEntries(Object.entries({ ...VIEWPORTS, ...LANDSCAPE }).map(([vp, viewport]) => [`a bar with a held back flip and a sent impulse shows the impulse, and the Supertrend stays in the plot on ${vp}`, async (page) => {
    await page.setViewportSize(viewport);
    await openAlert(page, `granularity=M5&t=${linkTo(ALERT_BAR)}`);
    const chart = alertChart(page);
    const fills = await chart.locator('polygon').evaluateAll((els) => els.map((el) => getComputedStyle(el).fill));
    expect(fills.join() === (await colorVars(page)).good, `the marks have the fills ${fills}`);
    const mark = await chart.locator('polygon').boundingBox(), box = await chart.boundingBox();
    await chart.hover({ position: { x: mark.x + mark.width / 2 - box.x, y: 100 } });
    const tip = await page.locator('.chart-tip').innerText();
    expect(tip.includes('Volume impulse, buy · No filter @ 69.74') && tip.includes(IMPULSE_REASON) && tip.includes('Sell flip · Suppressed @ 69.7'), `the chart box reads ${tip}`);
    const line = await chart.locator('path[stroke="var(--good)"]').first().boundingBox();
    const labels = Math.min(...await chart.getByText(/^(?:\d\d:\d\d|[A-Z][a-z]{2} \d+)$/).evaluateAll((els) => els.map((el) => el.getBoundingClientRect().top)));
    expect(line.y + line.height < labels, `the Supertrend ends at ${line.y + line.height}, and the time labels start at ${labels}`);
    await page.mouse.move(0, 0); // the price of the pointer covers a label on purpose
    await page.locator('.chart-tip').waitFor({ state: 'detached' }); // it leaves the page together with that price
    const overlaps = await labelOverlaps(chart);
    expect(!overlaps.length, `labels overlap: ${overlaps.join('; ')}`);
  }])),
  ...Object.fromEntries(Object.entries(LANDSCAPE).map(([vp, viewport]) => [`the candle chart with its toolbar and the equity chart fit on the screen of ${vp}`, async (page) => {
    await page.setViewportSize(viewport);
    for (const [name, open] of Object.entries(CHART_PAGES)) {
      await open(page);
      const at = await pageChart(page).evaluate((svg) => {
        svg.parentElement.scrollIntoView({ block: 'start' });
        const box = svg.getBoundingClientRect();
        return { height: box.height, top: svg.parentElement.getBoundingClientRect().top, bottom: box.bottom, screen: innerHeight };
      });
      expect(Math.abs(at.height - Math.max(180, viewport.height * 0.6)) <= 1 && at.top >= 0 && at.bottom <= at.screen, `the chart of the ${name} page is at ${JSON.stringify(at)}`);
      await page.unrouteAll();
    }
  }])),
  'a turn of the phone and a new size of a wide window change the height of an open chart and keep its zoom': async (page) => {
    const wide = [[1728, 1000, 500], [1728, 1200, 600], [1728, 700, 380], [2560, 1300, 640], [1440, 900, 380]].map(([width, height, want]) => [{ width, height }, want]);
    for (const [name, height, more] of [['portfolio', 220, []], ['instrument', 300, wide]]) {
      await page.setViewportSize(VIEWPORTS.phone);
      await CHART_PAGES[name](page);
      if (name === 'instrument') await page.getByRole('button', { name: 'Show fewer candles' }).click();
      const bars = await pageChart(page).getAttribute('aria-label');
      await page.evaluate(() => { window.sameDocument = true; });
      // at 844 by 390 px only the height changes, as when a browser toolbar hides during a scroll
      for (const [viewport, want] of [[LANDSCAPE['a landscape phone'], 204], [{ width: 844, height: 390 }, 204], [VIEWPORTS.phone, height], ...more]) {
        await page.setViewportSize(viewport);
        await page.evaluate(async () => { for (let i = 0; i < 2; i++) await new Promise(requestAnimationFrame); });
        await page.waitForFunction((px) => Math.abs(document.querySelector('.card div > svg[role="img"]').getBoundingClientRect().height - px) <= 1, want, { timeout: SETTLE_CAP_MS })
          .catch(async () => { throw new Error(`the ${name} chart is ${(await pageChart(page).boundingBox()).height} px high at ${viewport.width} by ${viewport.height} px, want ${want}`); });
        expect(await pageChart(page).getAttribute('aria-label') === bars, `the ${name} chart changed from ${bars} to ${await pageChart(page).getAttribute('aria-label')}`);
      }
      expect(await page.evaluate(() => window.sameDocument), `the ${name} page loaded again`);
      if (name === 'portfolio') await page.unrouteAll();
    }
    // the placeholder and the chart of another timeframe
    await page.setViewportSize(wide[0][0]);
    let answer;
    const held = new Promise((ok) => { answer = ok; });
    await page.route(/\/instruments\/smoke-test\/live/, async (route) => { await held; await route.fallback(); });
    await page.getByRole('button', { name: 'M1', exact: true }).click();
    const waiting = await page.locator('.chart-wait').boundingBox({ timeout: SETTLE_CAP_MS });
    answer();
    const chart = await pageChart(page).locator('..').boundingBox({ timeout: SETTLE_CAP_MS });
    expect(Math.abs(waiting.height - chart.height) <= 1, `the placeholder is ${waiting.height} px high and the chart ${chart.height} px`);
  },
  ...Object.fromEntries(Object.entries(VIEWPORTS).map(([vp, viewport]) => [`a click on another timeframe moves nothing below the chart on ${vp}, and the card keeps no old height`, async (page) => {
    const choose = (name) => page.getByRole('button', { name: new RegExp(`^${name}`) }).evaluate((button) => button.click()); // a click of Playwright would scroll to the button
    // the chart is drawn and the card has no limit
    const drawn = async () => { await alertChart(page).waitFor({ timeout: SETTLE_CAP_MS }); await page.waitForFunction(() => !document.querySelector('.chart-card').style.minHeight, null, { timeout: SETTLE_CAP_MS }); };
    const place = () => page.evaluate(() => [scrollY, document.querySelector('.chart-card + .card').getBoundingClientRect().top]);
    for (const fails of [false, true]) {
      await page.setViewportSize(viewport);
      // both timeframes show the same live candles, or the same stored candles with the same message
      const signals = Array.from({ length: 10 }, (_, i) => ({ ...ALERT_SIGNALS[1], granularity: 'H1', time: bar(i) })); // they make the page longer and are not in the chart
      const live = await openAlert(page, 'granularity=M5', signals, { history: fails ? Array.from({ length: 80 }, (_, i) => candle(i)) : [] });
      const held = await holdFirst(page, /\/instruments\/smoke-test\/live\?granularity=M1$/);
      await page.getByRole('link', { name: 'Bot on · M5', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
      let before = await place();
      expect(before[0] > 0, 'the page does not scroll');
      const stays = async (when) => { const now = await place(); expect(now.every((at, i) => Math.abs(at - before[i]) <= 1), `${when}, the scroll position and the top of the next card are ${now}, before the click ${before}`); };
      await choose('M1');
      await page.getByRole('heading', { name: 'Chart · M1', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.locator('.chart-wait').waitFor({ timeout: SETTLE_CAP_MS });
      await stays('while the live candles load');
      await (await held()).fulfill(fails ? { status: 502, json: { error: 'no live data' } } : { json: { ...live, fetchedAt: bar(79) } }); // so the M1 candles are live too
      await drawn();
      expect(await page.getByText('Live data unavailable: no live data. Showing imported history.', { exact: true }).count() === Number(fails), 'the message below the chart');
      await stays('after the new chart');
      // a failed read goes back to the shown timeframe, whose candles are live again
      await page.route(/\/instruments\/smoke-test\/live\?granularity=M1$/, (route) => route.fulfill({ json: { ...live, fetchedAt: bar(79) } }));
      const read = await holdFirst(page, /\/instruments\/smoke-test\?granularity=M5$/);
      await choose('M5');
      await (await read()).fulfill({ status: 500, json: { error: READ_ERROR } });
      await oldData(page).waitFor({ timeout: SETTLE_CAP_MS });
      await drawn();
      // one more click while the error line still shows, and the page answers before the live candles
      const late = await holdFirst(page, /\/instruments\/smoke-test\/live\?granularity=M5$/);
      await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
      before = await place();
      before[0] -= await oldData(page).evaluate((line) => line.nextElementSibling.getBoundingClientRect().top - line.getBoundingClientRect().top); // the line above the chart leaves with the answer
      await choose('M5');
      await page.getByRole('heading', { name: 'Chart · M5', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.locator('.chart-wait').waitFor({ timeout: SETTLE_CAP_MS });
      await stays('while the live candles load after an error');
      await (await late()).fallback();
      await drawn();
      await stays('after the new chart that follows an error');
      // the live read of M1 fails before its page answers, and the operator goes back to M5
      await page.route(/\/instruments\/smoke-test\/live\?granularity=M1$/, (route) => route.fulfill({ status: 502, json: { error: 'no live data' } }));
      await holdFirst(page, /\/instruments\/smoke-test\?granularity=M1$/);
      const back = await holdFirst(page, /\/instruments\/smoke-test\/live\?granularity=M5$/);
      const twoFrames = () => page.evaluate(async () => { for (let i = 0; i < 2; i++) await new Promise(requestAnimationFrame); });
      await choose('M1');
      await page.getByText('Live data unavailable: no live data.').waitFor({ timeout: SETTLE_CAP_MS });
      await twoFrames();
      before = await place(); // with the message, the card can be higher than before
      await choose('M5');
      await page.locator('.chart-wait').waitFor({ timeout: SETTLE_CAP_MS });
      await twoFrames();
      await stays('while the live candles load after a failed live read and the way back');
      await (await back()).fallback();
      await drawn();
      for (const size of [...Object.values(VIEWPORTS).filter((v) => v !== viewport), viewport]) {
        await page.setViewportSize(size);
        await page.waitForFunction((height) => {
          const card = document.querySelector('.chart-card'), last = card.lastElementChild, px = (el, side) => parseFloat(getComputedStyle(el)[side]);
          const content = last.getBoundingClientRect().bottom + px(last, 'marginBottom') + px(card, 'paddingBottom') + px(card, 'borderBottomWidth');
          return Math.round(card.querySelector('svg').getBoundingClientRect().height) === height && Math.abs(content - card.getBoundingClientRect().bottom) <= 1;
        }, size === VIEWPORTS.phone ? 300 : 380, { timeout: SETTLE_CAP_MS }).catch(() => { throw new Error(`the card is not as high as its content at ${size.width} px`); });
      }
      await page.unrouteAll();
    }
  }])),
  'wide screens put the parts of a page side by side and limit the length of a line': async (page) => {
    const settings = (path) => () => openSettings(page, path);
    const portfolio = async () => {
      const book = FEED.portfolio.portfolio;
      await page.route(/\/api\/v1\/portfolio$/, (route) => route.fulfill({ json: { portfolio: { ...book, trades: book.trades.slice(0, 1) } } })); // so low that all three lists start beside the chart
      await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
    };
    const instrument = async () => {
      await page.route(/\/api\/v1\/settings$/, (route) => route.fulfill({ json: { revision: 1, settings: { TYPESAFE_API_KEY: '•••', predictionEnabled: '1' } } })); // shows the panel Prediction
      await openAlert(page, 'granularity=M5');
    };
    const card = (name) => cardOf(page, name), bot = (name) => page.locator('.bot-table').getByRole('link', { name, exact: true });
    const laptop = { width: 1728, height: 1000 }, desktop = { width: 2560, height: 1300 };
    for (const [viewport, open, part, pairs] of [
      [laptop, settings('/bots'), bot, [['NAS100/USD M15', 'EUR/USD H1'], ['WTICO/USD M5', 'XAG/USD M15']]], // the paused ones first
      [laptop, settings('/settings#models'), card, [['Chat and model', 'Model of the alert filter']]],
      [laptop, portfolio, card, [['Equity', 'Open positions (1)'], ['Equity', 'Closed trades (1)'], ['Equity', /^Agent positions/]]],
      [laptop, () => openFeed(page), card, [['Alert rules', 'Recent'], ['Follow-through watches', 'Recent']]],
      [desktop, instrument, card, [['Prediction', 'Agents']]],
    ]) {
      await page.setViewportSize(viewport);
      await open();
      for (const names of pairs) {
        for (const name of names) await part(name).waitFor({ timeout: SETTLE_CAP_MS });
        const [left, right] = await Promise.all(names.map((name) => part(name).boundingBox()));
        expect(left.x + left.width <= right.x && left.y < right.y + right.height && right.y < left.y + left.height, `${names.join(' and ')} stand at ${JSON.stringify([left, right])}`);
        if (viewport === desktop) expect(Math.max(left.y, right.y) < viewport.height, `${names.join(' or ')} starts below the first screen`);
        if (part !== bot) continue;
        const gap = await page.locator('.bot-table td').evaluateAll((cells, name) => { // the cell before the right bot is the last one of the left bot
          const first = cells.findIndex((cell) => cell.querySelector('a')?.textContent === name);
          return cells[first].getBoundingClientRect().left - cells[first - 1].getBoundingClientRect().right;
        }, names[1]);
        expect(gap >= 40, `${names.join(' and ')} are ${gap} px apart`);
      }
      await page.unrouteAll();
    }

    await page.setViewportSize(laptop);
    const expectWidth = async (locator, want) => {
      await locator.waitFor({ timeout: SETTLE_CAP_MS });
      const { got, max } = await locator.evaluate((el, width) => {
        const probe = document.createElement('div');
        probe.style.cssText = `position: absolute; width: ${width}; font: ${getComputedStyle(el).font}`;
        document.body.append(probe);
        const max = probe.getBoundingClientRect().width;
        probe.remove();
        return { got: el.getBoundingClientRect().width, max };
      }, want);
      expect(Math.abs(got - max) <= 1, `${locator} is ${got} px wide, want ${want}, which is ${max} px`);
    };
    await openFeed(page);
    await expectWidth(cardOf(page, 'Alert rules').locator('p').first(), '95ch');
    await expectWidth(page.locator('.agent > .small').first(), '95ch');
    await page.unrouteAll();
    await openStrategies(page, {});
    await expectWidth(page.getByLabel('Strategy prompt', { exact: true }), '120ch');
  },
  'the menu scrolls away on a landscape phone only, and a link to a card shows its title': async (page) => {
    const title = page.getByRole('heading', { name: 'Alerts and notifications', exact: true });
    // 501 px is the lowest screen that keeps the menu, and the card of the Notifications tab is higher than it by more than the scroll below
    for (const viewport of [...Object.values(LANDSCAPE), ...[VIEWPORTS.phone.width, 768, VIEWPORTS.desktop.width].map((width) => ({ width, height: 501 }))]) {
      await page.setViewportSize(viewport);
      const away = viewport.height <= 500, size = `at ${viewport.width} by ${viewport.height} px`;
      // both addresses open the Notifications tab with the title of its card in view
      for (const hash of ['#alerts', '#notifications']) {
        await page.goto('about:blank'); // a change of the hash alone loads no page
        await page.goto(`${BASE}/settings${hash}`, { waitUntil: 'load' });
        await title.waitFor({ timeout: SETTLE_CAP_MS });
        const menu = await page.locator('.nav').boundingBox();
        const box = await title.boundingBox();
        expect(box.y >= Math.max(0, menu.y + menu.height) && box.y + box.height <= viewport.height, `${size} ${hash}: the title is at ${JSON.stringify(box)}, the menu at ${JSON.stringify(menu)}`);
        if (hash === '#notifications') continue;
        await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
        await page.waitForFunction(() => scrollY > 100, null, { timeout: SETTLE_CAP_MS });
        const scrolled = await page.locator('.nav').boundingBox();
        expect(away ? scrolled.y + scrolled.height <= 0 : scrolled.y === 0, `${size} the menu is at ${JSON.stringify(scrolled)}`);
      }
    }
  },
  'a flip whose filter failed reads as not judged in the feed and in the table': async (page) => {
    const failed = 'filter error: gateway: timeout after 120 s';
    const rows = [{ ...signal(0, 'alert', 1), reason: failed }, { ...signal(1, 'alert', 1), kind: 'volume-impulse', reason: IMPULSE_REASON }, { ...signal(2, null, 1), reason: null }];
    await stubFeed(page);
    await page.route(/\/api\/v1\/signals\?/, (route) => route.fulfill({ json: { signals: rows } }));
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    expect(await page.getByRole('checkbox', { name: 'hide filtered-out signals' }).isChecked(), 'the filtered-out signals are not hidden');
    const { accent, bad } = await colorVars(page);
    for (const [i, title, detail, color] of [
      [0, 'Buy flip SMOKE/TEST M5 at 90', `Not judged, filter failed: ${failed}`, accent],
      [1, 'Volume impulse SMOKE/TEST M5 at 91', `No filter: ${IMPULSE_REASON}`, bad],
      [2, 'Buy flip SMOKE/TEST M5 at 92', 'Not alerted', accent],
    ]) {
      const row = feedRow(page, title), link = row.getByRole('link');
      await row.waitFor({ timeout: SETTLE_CAP_MS });
      const got = [await row.locator('td').nth(2).locator('div').innerText(), await row.locator('td').last().innerText(), await colorOf(link), await link.getAttribute('href')];
      const want = [detail, 'sent', color, `/instruments/smoke-test?granularity=M5&t=${encodeURIComponent(rows[i].time)}${i === 1 ? '&kind=volume-impulse' : ''}`];
      expect(got.join('|') === want.join('|'), `the row ${title} reads ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
    }

    await page.setViewportSize(VIEWPORTS.phone);
    await openAlert(page, 'granularity=M5', [barSignal('supertrend-flip', 'buy', 'alert', 69.7, failed), ...ALERT_SIGNALS.slice(1), { ...barSignal('volume-impulse', 'sell', null, 69.6, null), granularity: 'M15' }].map((s, i) => ({ ...s, time: bar(ALERT_BAR - i) })));
    const table = page.getByRole('table').filter({ has: page.getByRole('columnheader', { name: 'Verdict' }) });
    const verdicts = await table.locator('tbody td:nth-child(3)').allInnerTexts();
    expect(verdicts.join('|') === 'Not judged, filter failed|No filter|Not alerted', `the verdicts read ${verdicts}`);
    for (const width of [VIEWPORTS.phone.width, 320]) {
      await page.setViewportSize({ ...VIEWPORTS.phone, width });
      // on a phone the time takes one line and its cell at most three, and the reason has the width of the table
      const layout = await table.locator('tbody tr').evaluateAll((els) => els.map((tr) => {
        const lines = (node) => { const r = document.createRange(); r.selectNodeContents(node); return new Set([...r.getClientRects()].map((b) => Math.round(b.top))).size; };
        const [time, kind] = tr.cells[0].childNodes; // the time, and below it the timeframe with the kind
        return { time: lines(time), kind: lines(kind), reason: tr.cells[3].clientWidth, row: tr.clientWidth, shown: [...tr.cells].every((c) => c.checkVisibility()), over: tr.closest('.scroll').scrollWidth - tr.closest('.scroll').clientWidth };
      }));
      expect(layout.length === 3 && layout.every((r) => r.time === 1 && r.time + r.kind <= 3 && r.reason === r.row && r.shown && r.over <= 0), `at ${width} px the rows are laid out as ${JSON.stringify(layout)}`);
      // the text of a cell can be wider than its cell, so the text is measured
      const overlaps = await table.locator('tr').evaluateAll((els) => els.flatMap((tr) => {
        const text = [...tr.cells].slice(0, 3).map((c) => { const r = document.createRange(); r.selectNodeContents(c); return { text: c.innerText, box: r.getBoundingClientRect() }; });
        return text.slice(1).flatMap((next, i) => (text[i].box.right > next.box.left ? [`${text[i].text} ends at ${text[i].box.right}, ${next.text} starts at ${next.box.left}`] : []));
      }));
      expect(!overlaps.length && await table.getByText('M15 · volume-impulse', { exact: true }).isVisible(), `at ${width} px cells overlap: ${overlaps.join('; ')}`);
      expect(await table.getByRole('columnheader').filter({ visible: true }).count() === 4, `at ${width} px a column header is hidden`);
    }
  },
  'the header names the bot of another timeframe and links to the paper bots': async (page) => {
    await page.route(BASE + '/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: { bot: { bots: { 'SMOKE/TEST|M5': { enabled: true } } } } } }));
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, bots: [] } }));
    for (const granularity of ['M1', 'M5']) {
      await openAlert(page, `granularity=${granularity}`);
      const link = page.locator('.top').getByRole('link', { name: 'Bot on · M5', exact: true });
      await link.waitFor({ timeout: SETTLE_CAP_MS });
      expect(await link.getAttribute('href') === '/bots#smoke-test-m5', `${granularity}: the label links to ${await link.getAttribute('href')}`);
      expect(await page.locator('.top').getByText(/^Bot /).count() === 1, `${granularity}: the header shows more than one bot state`);
    }
    await openAlert(page, 'granularity=M5', ALERT_SIGNALS, { halted: true });
    await page.locator('.top').getByRole('link', { name: 'Bot halted · M5', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    for (const [halted, account] of [[true, 'a halted account'], [null, 'a missing account']]) {
      const pauses = page.waitForResponse(BASE + '/api/v1/health');
      await openAlert(page, 'granularity=M1', ALERT_SIGNALS, { halted });
      await pauses;
      await page.waitForTimeout(QUIET_MS); // the settings read of a wrong badge would follow the health read
      expect(await page.locator('.top').getByText(/^Bot /).count() === 0, `${account} shows a bot state on M1`);
    }
  },
  'the last decision of the shown pair links to its bot decisions, and a bot of another timeframe has no such link': async (page) => {
    await page.route(BASE + '/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: { bot: { bots: { 'SMOKE/TEST|M5': { enabled: true } } } } } }));
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, bots: [] } }));
    await page.route(/\/api\/v1\/evaluation\?/, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: evaluation }));
    const link = page.locator('.top').getByRole('link', { name: /decision/i }), href = '/evaluation?instrument=SMOKE%2FTEST&granularity=M5#bot-decisions';
    await openAlert(page, 'granularity=M1');
    await page.locator('.top').getByRole('link', { name: 'Bot on · M5', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await link.count() === 0, 'M1 has a link to decisions');
    for (const [botDecisions, name] of [[{}, 'Decisions'], [{ [bar(1)]: { outcome: 'successful', action: 'open' }, [bar(2)]: { outcome: 'successful', action: 'hold' } }, 'Last decision · hold']]) {
      await openAlert(page, 'granularity=M5', ALERT_SIGNALS, { botDecisions });
      await link.waitFor({ timeout: SETTLE_CAP_MS });
      const got = [await link.innerText(), await link.getAttribute('href')];
      expect(got.join() === [name, href].join(), `the link is ${got}`);
    }
    await link.click();
    await page.waitForURL(BASE + href, { timeout: SETTLE_CAP_MS });
    await page.locator('#bot-decisions').getByRole('heading', { name: 'Bot decisions', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const picked = await page.getByRole('combobox', { name: 'Instrument and timeframe', exact: true }).inputValue();
    expect(picked === 'SMOKE/TEST|M5', `the page shows ${picked}`);
  },
  'the bot link and the label Signal alerts of the instrument page have the corner of a button, with a bot that is on and one that is paused': async (page) => {
    await page.route(BASE + '/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: { bot: { bots: { 'SMOKE/TEST|M5': { enabled: true } } } } } }));
    for (const [state, bots] of [['on', []], ['paused', [{ combo: 'SMOKE/TEST|M5', pause: { id: 1, reason: 'loss' } }]]]) {
      await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, bots } }));
      for (const granularity of ['M1', 'M5']) { // M1 shows the bot of another timeframe, whose mark stands inside its link
        await openAlert(page, `granularity=${granularity}`);
        await page.locator('.top').getByRole('link', { name: `Bot ${state} · M5`, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        const corners = await page.locator('.top :is(.bot-on, .chip)').evaluateAll((els) => els.map((el) => `${el.textContent.trim()} ${getComputedStyle(el).borderRadius}`));
        expect(corners.join() === `Bot ${state} · M5 7px,Signal alerts ${granularity} 7px`, `${granularity}: the corners are ${corners}`);
      }
    }
  },
  'a paper trade and an open position link to the timeframe of their bot': async (page) => {
    await openFeed(page);
    const hrefs = async (name) => (await page.locator('.feed').getByRole('link', { name, exact: true }).evaluateAll((els) => els.map((el) => el.getAttribute('href')))).sort().reverse();
    const plain = '/instruments/smoke-test';
    const closed = await hrefs('Paper short on SMOKE/TEST closed +1.00'), opened = await hrefs('Paper long opened on SMOKE/TEST at 90');
    expect(closed[0] === `${plain}?granularity=M5` && closed.length > 1 && closed.slice(1).every((h) => h === plain), `the closed trades link to ${closed}`);
    expect(opened.join() === `${plain}?granularity=M5`, `the open position links to ${opened}`);
  },
});

// The event stream of a page. The stub keeps every stream, and the check opens, drops or refuses the newest one:
// readyState 0 is a drop that the browser repairs itself, 1 is open and 2 is a stream that the browser gave up.
// closedByPage is true only after the page itself closed the stream.
const stubStreams = async (page) => {
  await page.clock.install();
  await page.addInitScript(() => {
    window.streams = [];
    window.EventSource = class extends EventTarget {
      readyState = 0;
      constructor(url) { super(); this.url = url; window.streams.push(this); }
      close() { this.readyState = 2; this.closedByPage = true; }
    };
  });
};
const setStream = (page, readyState) => page.evaluate((state) => {
  const stream = window.streams.at(-1);
  stream.readyState = state;
  stream[state === 1 ? 'onopen' : 'onerror']();
}, readyState);
const expectStreams = async (page, count, when) => {
  const urls = await page.evaluate(() => window.streams.map((s) => s.url));
  expect(urls.length === count && new Set(urls).size === 1, `${when}: the page asked for the streams ${urls.join(', ')}, want ${count}`);
};
// refuses the newest stream, the count-th of the page, and waits until the page opens the next one
const refuseStream = async (page, count) => {
  await setStream(page, 2);
  await page.clock.fastForward(3000);
  await expectStreams(page, count, '3 s after a refused stream');
  await page.clock.fastForward(3000);
  await expectStreams(page, count + 1, '6 s after a refused stream');
};

Object.assign(PAGE_CHECKS, {
  'a refused stream opens again without a reload and the page reads its data and the news again': async (page) => {
    await stubStreams(page);
    await stubInstrument(page);
    let news = 0;
    await page.route(/\/api\/v1\/instruments\/smoke-test\/news\?/, (route) => { news++; return route.fulfill({ json: { items: [] } }); });
    const isData = (r) => new URL(r.url()).pathname === '/api/v1/instruments/smoke-test';
    const REFETCH_MS = 3000; // ends before the next 15 s read of the page, which must not pass for the refetch
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    await page.locator('.chart-card svg[role="img"]').waitFor({ timeout: SETTLE_CAP_MS });
    await setStream(page, 1);
    await page.waitForTimeout(500); // longer than the wait before a refetch
    expect(news === 1, `the first open of the stream led to ${news} reads of the news`);

    // the browser repairs this drop itself
    await setStream(page, 0);
    await page.clock.fastForward(6000);
    await expectStreams(page, 1, '6 s after a drop that the browser repairs');
    await Promise.all([page.waitForRequest(isData, { timeout: REFETCH_MS }), setStream(page, 1)]);
    expect(news === 2, `after a repaired drop the page has read the news ${news} times`);

    await setStream(page, 0);
    await refuseStream(page, 1);
    await refuseStream(page, 2);
    expect(news === 2, 'the page read the news before a stream was open');
    await Promise.all([page.waitForRequest(isData, { timeout: REFETCH_MS }), setStream(page, 1)]);
    expect(news === 3, `after a refused stream the page has read the news ${news} times`);
    await page.clock.fastForward(10_000);
    await expectStreams(page, 3, '10 s after the stream opened again');
  },
  'the page of one run loads after a refused first stream, and leaving a page ends its stream and its attempts': async (page) => {
    await stubStreams(page);
    let down = true;
    for (const path of [runPath, runPath + '/chart']) {
      await page.route(BASE + '/api/v1' + path, (route) => (down ? route.fulfill({ status: 500, json: { error: 'down' } }) : route.fallback()));
    }
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    await page.getByRole('alert').filter({ hasText: 'down' }).waitFor({ timeout: SETTLE_CAP_MS });
    await refuseStream(page, 1);
    down = false;
    await setStream(page, 1);
    await cardOf(page, 'Agent proposal').waitFor({ timeout: SETTLE_CAP_MS });
    expect(await page.locator('main [role="alert"]').count() === 0, 'the page keeps the error of its first read');
    await cardOf(page, 'Chart').locator('svg[role="img"]').waitFor({ timeout: SETTLE_CAP_MS });

    // Portfolio opens no stream, so a later stream can only come from the page that was left
    const openPortfolio = async () => {
      await page.getByRole('link', { name: 'Portfolio', exact: true }).first().click();
      await page.getByRole('heading', { name: 'Portfolio', exact: true }).first().waitFor({ timeout: SETTLE_CAP_MS });
      // React shows the next page before it runs the effect cleanup of the page that was left. The cleanup closes the stream
      // and clears the timer of the next attempt in one step, so the clock may move only after the close.
      await page.waitForFunction(() => window.streams.at(-1).closedByPage, null, { timeout: SETTLE_CAP_MS })
        .catch((e) => { throw new Error('the page that was left did not close its stream', { cause: e }); });
    };
    await openPortfolio();
    await page.goBack();
    await cardOf(page, 'Agent proposal').waitFor({ timeout: SETTLE_CAP_MS });
    await expectStreams(page, 3, 'after the return to the run');
    await setStream(page, 2);
    await openPortfolio();
    await page.clock.fastForward(20_000);
    await expectStreams(page, 3, '20 s after the page with a refused stream was left');
  },
  'a Desk that opens without the api gets its status and its bots when a later stream opens, and then reads the settings and a good health no more': async (page) => {
    await stubStreams(page);
    const state = { ...deskState(), down: true };
    state['/settings'].settings.bot.bots['EUR/USD|M5'] = { enabled: true }; // the Euro tile shows only because of this bot
    await stubDesk(page, state);
    const reads = { settings: 0, health: 0 };
    page.on('request', (r) => { const route = new URL(r.url()).pathname.slice('/api/v1/'.length); if (route in reads) reads[route]++; });
    const healthy = page.getByRole('link', { name: HEALTHY, exact: true });
    const unknown = page.getByText(/^(?:Mode unknown|Bot state unknown.*|The system status could not be read\.)$/);
    await page.goto(BASE + '/', { waitUntil: 'load' });
    await page.getByRole('alert').filter({ hasText: 'Cannot reach the control plane: down' }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByText('Mode unknown', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await refuseStream(page, 1);
    state.down = false;
    await setStream(page, 1);
    await deskTile(page, 'Silver').waitFor({ timeout: SETTLE_CAP_MS });
    await deskTile(page, 'Euro').getByText('Bot on · M5').waitFor({ timeout: SETTLE_CAP_MS }); // before the next one-minute refresh
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByText('Paper trading only', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await unknown.count() === 0, `the page still shows ${JSON.stringify(await unknown.allInnerTexts())}`);

    const before = JSON.stringify(reads);
    const openAgain = async () => {
      await setStream(page, 0);
      await Promise.all([page.waitForRequest((r) => new URL(r.url()).pathname === '/api/v1/desk', { timeout: 3000 }), setStream(page, 1)]);
    };
    await openAgain();
    await page.waitForTimeout(500); // these reads would start with the read of the tiles
    expect(JSON.stringify(reads) === before, `a later open of the stream changed the reads from ${before} to ${JSON.stringify(reads)}`);

    // only the health read fails, at the one-minute refresh
    const health = state['/health'];
    delete state['/health'];
    await page.clock.fastForward(60_000);
    await deskTile(page, 'Euro').getByText('Bot state unknown · M5', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByText('The system status could not be read.', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    state['/health'] = health;
    await openAgain();
    await deskTile(page, 'Euro').getByText('Bot on · M5', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await unknown.count() === 0, `after a failed health read the page still shows ${JSON.stringify(await unknown.allInnerTexts())}`);
  },
  'an instrument page that opens without the settings enables its signal alerts when a later stream opens': async (page) => {
    await stubStreams(page);
    await stubInstrument(page);
    let down = true;
    await page.route(BASE + '/api/v1/settings', (route) => route.fulfill(down ? { status: 500, json: { error: 'down' } } : { json: FEED.settings }));
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    const box = page.getByRole('checkbox', { name: 'Signal alerts M5', exact: true });
    await box.waitFor({ timeout: SETTLE_CAP_MS });
    await refuseStream(page, 1);
    expect(await box.isDisabled(), 'the signal alerts are enabled without the settings');
    down = false;
    await setStream(page, 1);
    await page.getByRole('checkbox', { name: 'Signal alerts M5', exact: true, disabled: false, checked: true }).waitFor({ timeout: SETTLE_CAP_MS });
  },
});

// Six markets for the Desk. Silver is stale and has a paused M15 bot, WTI and gold hold a paper position, and EUR/USD
// has no bot and no agent.
const hourAgo = new Date(Date.now() - 3600_000);
const deskRow = (symbol, name, market, agents = []) => ({
  symbol, slug: symbol.toLowerCase().replace('/', '-'), name, market, granularities: ['M5', 'M15'], dataThrough: hourAgo.toISOString(), live: true, stale: false,
  signals: 1, lastSignal: 'sell', lastSignalAt: hourAgo.toISOString(), trades: 4, wins: 1, realized: -10, agents,
});
const deskAgent = (id, name, granularity, enabled = true) => ({ id, name, granularity, runtime: 'llm', enabled, legacy: false });
const DESK_ROWS = [
  deskRow('NAS100/USD', 'US Nasdaq 100', 'indices', [deskAgent('nas', 'Index agent', 'H1')]), deskRow('WTICO/USD', 'WTI Crude Oil', 'commodities'), deskRow('XAU/USD', 'Gold', 'metals'),
  { ...deskRow('XAG/USD', 'Silver', 'metals', [deskAgent('xag', 'Silver swing agent', 'M15', false)]), stale: true },
  deskRow('DE30/EUR', 'Germany 40', 'indices', [deskAgent('de', 'Index agent', 'M15')]), deskRow('EUR/USD', 'Euro', 'forex'),
];
const THREE_AGENTS = ['opening', 'midday', 'closing'].map((part) => deskAgent(part, `Index agent for the ${part} hours`, 'H1'));
const agentPosition = (id, instrument, status, needsAttention) => ({ id, instrument, granularity: 'M15', side: 'long', status, needsAttention });
const deskState = () => ({
  down: false, // true: every route of the Desk fails
  hang: false, // true: no route of the Desk answers; a path: only that route does not answer
  '/desk': { instruments: DESK_ROWS },
  '/settings': { revision: 1, settings: { bot: { bots: Object.fromEntries(['NAS100/USD|M5', 'WTICO/USD|M5', 'XAU/USD|M5', 'XAG/USD|M15'].map((pair) => [pair, { enabled: true }])) } } },
  '/health': { ok: true, mode: 'shadow', degraded: [], halted: false, bots: [{ combo: 'XAG/USD|M15', pause: { id: 1, reason: 'loss' } }] },
  '/positions': { positions: [agentPosition(7, 'XAG/USD', 'open', true), agentPosition(8, 'XAU/USD', 'open', false), agentPosition(9, 'NAS100/USD', 'closed', true)] },
  '/portfolio': { portfolio: { positions: [{ id: 1, instrument: 'WTICO/USD', side: 'short', unrealized: 49.3 }, { id: 2, instrument: 'XAU/USD', side: 'long', unrealized: -66.63 }] } },
  '/swing-trades': { ok: true, trades: [], error: null },
  '/search': { symbols: [] },
  '/alpaca': { connected: false, numberEnd: '' },
  '/sources': { sources: [{ id: 'alpaca', name: 'Alpaca, one exchange', state: 'off', reason: 'no_key', since: null, delay: 0, instruments: [] }] },
});
// state[path] is the answer of a route, and a missing one fails
const stubDesk = async (page, state) => {
  await stubMarket(page);
  await page.route(/\/api\/v1\/(?:desk|settings|health|positions|portfolio|search|swing-trades|alpaca|sources)(?:\?|$)/, (route) => {
    const { pathname, searchParams } = new URL(route.request().url());
    const path = pathname.slice('/api/v1'.length);
    let json = state[path];
    if (state.hang === true || state.hang === path) return;
    if (state.down || !json) return route.fulfill({ status: 500, json: { error: 'down' } });
    if (path === '/desk') json = { ...Object.fromEntries(['realized', 'trades', 'wins'].map((key) => [key, json.instruments.reduce((sum, r) => sum + r[key], 0)])), ...json };
    const status = searchParams.get('status');
    if (json.positions && status) json = { positions: json.positions.filter((p) => p.status === status) };
    return route.fulfill({ headers: { 'X-MS-Contract': '1' }, json });
  });
};
const openDesk = async (page, state, viewport) => {
  await stubDesk(page, state);
  if (viewport) await page.setViewportSize(viewport);
  await page.goto(BASE + '/', { waitUntil: 'load' });
  await deskTile(page, 'Silver').getByText('Bot paused · M15', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
};
// the Settings page or the page Bots with a paused bot, a paused pair without a bot entry and long strategy names, once the
// late rows of its cards are there
const openSettings = async (page, path = '/settings') => {
  const bot = (enabled) => ({ enabled, allocationPct: 40, strategyName: 'a-strategy-with-a-very-long-name-of-48-characters' });
  const state = deskState();
  state['/settings'].settings.bot = { bots: { 'WTICO/USD|M5': bot(true), 'NAS100/USD|M15': bot(true), 'XAG/USD|M15': bot(false) } };
  state['/health'].bots = ['NAS100/USD|M15', 'EUR/USD|H1'].map((combo, i) => ({ combo, pause: { id: i + 1, reason: 'closed trades lost 690.00, limit 666.67' } }));
  await stubDesk(page, state);
  await page.goto('about:blank'); // a change of the hash alone loads no page
  await page.goto(BASE + path, { waitUntil: 'load' });
  // attached, because the tabs hide the cards of the other areas
  const waits = path === '/bots' ? ['[aria-label="Resume NAS100/USD M15 paper bot"]', '[aria-label="Resume EUR/USD H1 paper bot"]'] : ['section.card h2'];
  for (const selector of waits) await page.locator(selector).first().waitFor({ state: 'attached', timeout: SETTLE_CAP_MS });
};
const deskTile = (page, name) => page.locator('.tile').filter({ has: page.getByRole('heading', { name, exact: true }) });
const tileNames = (page) => page.locator('a.card.inst h3').allInnerTexts();
const expectNames = async (page, want) => { const names = (await tileNames(page)).join(); expect(names === want.join(), `the tiles are ${names}`); };
const SPY_ROW = deskRow('ALP/SPY', 'S&P 500 fund (SPY, Alpaca, one exchange)', 'funds');
const searchBox = (page) => page.getByRole('textbox', { name: 'Find an instrument', exact: true });
const searchLine = (page) => page.locator('.found').getByRole('status');
const addLink = (page) => page.getByRole('link', { name: 'Add a US stock or fund by its ticker', exact: true });
const showList = async (page) => {
  await page.getByRole('group', { name: 'Tile size' }).getByRole('button', { name: 'List', exact: true }).click();
  await page.locator('.lines li').first().waitFor({ timeout: SETTLE_CAP_MS });
};
const DESK_FAULT = (name, detail) => ({ name, detail });
const stoppedOn = async (page) => {
  const names = [];
  for (const tile of await page.locator('.tile').all()) if (await tile.getByText('Price data stopped', { exact: true }).count()) names.push(await tile.locator('h3').innerText());
  return names.join();
};
const HEALTHY = 'All systems working', POSITIONS_FAILED = 'Positions could not be read';

Object.assign(PAGE_CHECKS, {
  'the Desk says that all systems work and links to Runs': async (page) => {
    await openDesk(page, deskState());
    const link = page.getByRole('link', { name: HEALTHY, exact: true });
    await link.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await link.getAttribute('href') === '/runs', 'the status does not link to Runs');
    expect(await page.locator('main [role="alert"], main .msg').count() === 0, 'a healthy Desk shows a message');
  },
  'the Desk names a stopped feed in one sentence with a link to Runs': async (page) => {
    const state = deskState();
    state['/health'].degraded = [DESK_FAULT('feed_unreachable', 'the candle keeper could not fetch or store XAU/USD|M5')];
    state['/health'].halted = true;
    await openDesk(page, state);
    const block = page.locator('.system .msg');
    await block.waitFor({ timeout: SETTLE_CAP_MS });
    const lines = await block.locator('div div').allInnerTexts();
    expect(lines.length === 2 && /^Gold gets no new prices since .*\d\d:\d\d\.$/.test(lines[0]) && lines[1] === 'Paper trading is halted, so the bots open no new trades.', `the faults read ${JSON.stringify(lines)}`);
    const link = block.getByRole('link', { name: 'Open Runs', exact: true });
    expect(await link.getAttribute('href') === '/runs', 'the faults do not link to Runs');
    const last = await block.locator('div div').last().boundingBox();
    expect((await link.boundingBox()).y >= last.y + last.height, 'the link stands beside the sentences');
    expect(await page.getByText(HEALTHY).count() === 0, 'a Desk with faults shows the healthy text');
  },
  'the Desk shows one message for a lost connection and never flashes it on a page load': async (page) => {
    // the page keeps each text that it showed; the stream opens after one second
    await page.addInitScript(() => {
      window.EventSource = class extends EventTarget {
        constructor() { super(); window.stream = this; setTimeout(() => this.onopen?.(), 1000); }
        close() {}
      };
      window.shown = [];
      new MutationObserver(() => {
        const now = [...document.querySelectorAll('main .msg')].map((el) => el.innerText).join(' | ');
        if (now !== window.shown.at(-1)) window.shown.push(now);
      }).observe(document, { childList: true, subtree: true, characterData: true });
    });
    const state = deskState();
    await openDesk(page, state);
    const healthy = page.getByRole('link', { name: HEALTHY, exact: true });
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    await page.waitForTimeout(6000); // longer than the wait before the message
    const early = (await page.evaluate(() => window.shown)).filter(Boolean);
    expect(!early.length, `the page load showed ${JSON.stringify(early)}`);

    state.down = true;
    await page.evaluate(() => window.stream.onerror());
    const lost = page.locator('main .msg').filter({ hasText: 'No connection to the server.' });
    await lost.waitFor({ timeout: 10_000 });
    await deskTile(page, 'Silver').getByText('Bot state unknown · M15', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS }); // the reads after the drop have failed
    await page.waitForTimeout(500);
    const messages = await page.locator('main .msg, main [role="alert"]').allInnerTexts();
    expect(messages.length === 1 && await lost.count() === 1, `the messages are ${JSON.stringify(messages)}`);
    expect(await page.getByText(HEALTHY).count() === 0, 'a lost connection shows the healthy text');
    const nasdaq = deskTile(page, 'US Nasdaq 100');
    const chip = await nasdaq.getByText('Bot state unknown · M5', { exact: true }).boundingBox();
    const star = await nasdaq.getByRole('button').boundingBox();
    expect(star.x >= chip.x + chip.width && star.y < chip.y + chip.height, `the star stands at ${JSON.stringify(star)}, the chip at ${JSON.stringify(chip)}`);

    // the server answers again, although the browser gave up on the stream
    state.down = false;
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    await page.waitForTimeout(6000); // longer than the time between two reads
    expect(await page.locator('main .msg').count() === 0, 'a closed stream shows a message while the server answers');

    // the server stops answering while the stream is still closed; at the end the stream opens again
    state.hang = true;
    await lost.waitFor({ timeout: 10_000 });
    state.hang = false;
    await page.evaluate(() => window.stream.onopen());
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    const shown = await page.evaluate(() => window.shown);
    const text = 'No connection to the server. The data on this page can be old.\nOpen Runs';
    expect(JSON.stringify(shown.map((s) => s.replace(/\n+/g, '\n'))) === JSON.stringify(['', text, '', text, '']), `the page showed ${JSON.stringify(shown)}`);
  },
  'the Desk links an open agent position that needs attention': async (page) => {
    await openDesk(page, deskState());
    const links = page.getByRole('link', { name: 'Agent position needs attention: open it', exact: true });
    await links.first().waitFor({ timeout: SETTLE_CAP_MS });
    const hrefs = await links.evaluateAll((els) => els.map((el) => `${el.closest('.tile').querySelector('h3').textContent} ${el.getAttribute('href')} ${!!el.parentElement.closest('a')}`));
    expect(hrefs.join() === 'Silver /positions/7 false', `the links are ${hrefs}`);
  },
  'the filter of the Desk keeps a market with an open position and no bot or agent': async (page) => {
    const filtered = async (count) => {
      const filter = page.getByRole('checkbox', { name: new RegExp(`^Only .*\\(${count} of 6\\)$`) });
      await filter.waitFor({ timeout: SETTLE_CAP_MS });
      expect(await filter.isChecked(), 'the filter is off, so this check proves nothing');
    };
    const state = deskState();
    state['/positions'].positions = [agentPosition(10, 'EUR/USD', 'open', true)];
    await openDesk(page, state);
    const link = deskTile(page, 'Euro').getByRole('link', { name: 'Agent position needs attention: open it', exact: true });
    await link.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await link.getAttribute('href') === '/positions/10', 'the link is wrong');
    await filtered(6);
    await page.unrouteAll();
    state['/positions'].positions = [];
    state['/portfolio'].portfolio.positions = [{ id: 3, instrument: 'EUR/USD', side: 'long', unrealized: 1 }];
    await openDesk(page, state);
    await deskTile(page, 'Euro').getByText('Open paper position', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await filtered(6);
  },
  'the Desk puts a paused bot first and keeps the favourites above it': async (page) => {
    await page.addInitScript(() => localStorage.setItem('ms-desk-favs', '["WTICO_USD"]')); // a market that is gone
    await openDesk(page, deskState());
    await expectNames(page, ['Silver', 'US Nasdaq 100', 'WTI Crude Oil', 'Gold', 'Germany 40']);
    await deskTile(page, 'Germany 40').getByRole('button', { name: 'Add Germany 40 to favourites' }).click();
    await page.getByRole('region', { name: 'Favourites' }).waitFor({ timeout: SETTLE_CAP_MS });
    await expectNames(page, ['Germany 40', 'Silver', 'US Nasdaq 100', 'WTI Crude Oil', 'Gold']);
  },
  'a failed health read keeps the place and the link of a paused bot until a read reports no pause, and the tile then opens the chosen timeframe': async (page) => {
    await page.clock.install();
    const state = deskState();
    const health = state['/health'];
    await openDesk(page, state);
    await page.getByRole('combobox', { name: 'Candle resolution', exact: true }).selectOption('H1');
    const reads = async (label, names, href) => {
      await page.clock.fastForward(60_000);
      await deskTile(page, 'Silver').getByText(label, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await expectNames(page, names);
      const got = await deskTile(page, 'Silver').locator('a.card.inst').getAttribute('href');
      expect(got === href, `${label}: the silver tile links to ${got}`);
    };
    delete state['/health'];
    await reads('Bot state unknown · M15', ['Silver', 'US Nasdaq 100', 'WTI Crude Oil', 'Gold', 'Germany 40'], '/instruments/xag-usd?granularity=M15');
    state['/health'] = { ...health, bots: [{ combo: 'XAG/USD|M15', pause: null }] };
    await reads('Bot on · M15', ['US Nasdaq 100', 'WTI Crude Oil', 'Gold', 'Silver', 'Germany 40'], '/instruments/xag-usd?granularity=H1');
  },
  'the Desk shows its tiles while the first settings read hangs': async (page) => {
    await stubDesk(page, { ...deskState(), hang: '/settings' });
    await page.goto(BASE + '/', { waitUntil: 'load' });
    await deskTile(page, 'US Nasdaq 100').waitFor({ timeout: 10_000 });
    expect(await page.getByText('Loading').count() === 0, 'the page still loads');
  },
  'the Desk keeps its positions after a failed read and names the failure until the next good one': async (page) => {
    await page.clock.install();
    const state = deskState();
    await openDesk(page, state);
    const row = (name) => deskTile(page, name).locator('.row').filter({ hasText: 'Open paper position' });
    await row('Gold').waitFor({ timeout: SETTLE_CAP_MS });
    for (const [name, want, tone] of [['WTI Crude Oil', 'short +49.30', 'good-t'], ['Gold', 'long −66.63', 'bad-t']]) {
      const text = await row(name).locator('strong').innerText();
      expect(text === want && await row(name).locator(`.${tone}`).count() === 1, `${name} shows ${text}`);
    }
    const kept = async (when) => {
      expect(await page.getByText('Open paper position').count() === 2, `${when}: not exactly two tiles show a paper position`);
      expect(await page.getByRole('link', { name: 'Agent position needs attention: open it', exact: true }).count() === 1, `${when}: not exactly one link to an agent position shows`);
    };
    const healthy = page.getByRole('link', { name: HEALTHY, exact: true });
    await healthy.waitFor({ timeout: SETTLE_CAP_MS });
    await kept('at first');
    // a failed read of each route, and an answer without a list
    for (const [path, answer] of [['/portfolio'], ['/positions'], ['/portfolio', { portfolio: null }]]) {
      const good = state[path];
      state[path] = answer;
      await page.clock.fastForward(60_000);
      await page.locator('.system').getByText(POSITIONS_FAILED, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await healthy.count() === 0, `${path}: the failure shows beside the healthy text`);
      await kept(`${path} failed`);
      state[path] = good;
      await page.clock.fastForward(60_000);
      await healthy.waitFor({ timeout: SETTLE_CAP_MS });
      expect(await page.getByText(POSITIONS_FAILED).count() === 0, `${path}: the failure stays after a good read`);
      await kept(`${path} read again`);
    }
  },
  'the Desk marks stopped price data only with a feed fault': async (page) => {
    const state = deskState();
    for (const [name, detail, want] of [
      [null, null, ''], // Silver is stale, as on a closed market
      ['monitor_overdue', 'positions not judged', ''],
      ['feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5', 'Gold'],
      ['feed_unreachable', 'the candle keeper has not finished a sweep for over 5 minutes', 'Silver'],
      ['feed_unreachable', 'the candle keeper could not fetch or store WTICO/USD|M5', 'Silver,WTI Crude Oil'],
    ]) {
      state['/health'].degraded = name ? [DESK_FAULT(name, detail)] : [];
      await openDesk(page, state);
      const got = await stoppedOn(page);
      expect(got === want, `with ${name} the chip stands on "${got}"`);
      expect(await page.locator('main').getByText('stale').count() === 0, 'the word stale shows');
      await page.unrouteAll();
    }
  },
  'the Desk on a phone has the size and candle controls below the tiles': async (page) => {
    await openDesk(page, deskState(), VIEWPORTS.phone);
    const controls = page.locator('main [aria-label="Tile size"], main [aria-label="Candle resolution"]');
    const tiles = page.locator('.tile');
    const visible = async () => (await Promise.all((await controls.all()).map(async (c) => (await c.isVisible() ? c.boundingBox() : null)))).filter(Boolean);
    const last = await tiles.last().boundingBox();
    const below = await visible();
    expect(below.length === 2 && below.every((b) => b.y >= last.y + last.height), `the controls stand at ${JSON.stringify(below)}, the last tile at ${JSON.stringify(last)}`);
    const filter = await page.locator('.filters .switch').boundingBox();
    expect(filter.height >= 44, `the filter row is ${filter.height} px high`);
    await tiles.last().getByRole('button').focus();
    await page.keyboard.press(TAB);
    expect(await focused(page.getByRole('group', { name: 'Tile size' }).getByRole('button', { name: 'S', exact: true })), 'Tab does not go from the last tile to the size control');
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= VIEWPORTS.phone.width, `the page is ${width} px wide`);
    await page.setViewportSize(VIEWPORTS.desktop);
    const first = await tiles.first().boundingBox();
    const above = await visible();
    expect(above.length === 2 && above.every((b) => b.y < first.y), 'the desktop has the controls below the tiles');
  },
  'the tiles of one row of the Desk end at one line and keep their content at the top': async (page) => {
    const state = deskState();
    // three agents make the Nasdaq tile the highest one, and without paper positions each tile has the same lines above 'Last signal'
    state['/desk'] = { instruments: DESK_ROWS.map((r) => (r.symbol === 'NAS100/USD' ? { ...r, agents: THREE_AGENTS } : r)) };
    state['/portfolio'].portfolio.positions = [];
    await openDesk(page, state);
    await deskTile(page, 'Silver').locator('.attention').waitFor({ timeout: SETTLE_CAP_MS });
    const row = await page.locator('.tile').evaluateAll((tiles) => tiles.slice(0, 4).map((tile) => {
      const card = tile.querySelector('.inst'), footer = tile.querySelector('.attention')?.getBoundingClientRect();
      const { top, bottom } = tile.getBoundingClientRect(), box = card.getBoundingClientRect();
      const signal = [...card.children].find((el) => el.textContent.startsWith('Last signal')).getBoundingClientRect();
      return { name: card.querySelector('h3').textContent, top, bottom, cardBottom: box.bottom, signal: signal.top - box.top,
        free: box.bottom - card.lastElementChild.getBoundingClientRect().bottom, footer: footer && { top: footer.top, bottom: footer.bottom } };
    }));
    const near = (a, b) => Math.abs(a - b) <= 1; // subpixels
    const seen = JSON.stringify(row);
    const [silver, nasdaq] = row;
    expect(row.map((t) => t.name).join() === 'Silver,US Nasdaq 100,WTI Crude Oil,Gold', `the first row is ${seen}`);
    expect(row.every((t) => near(t.top, nasdaq.top) && near(t.bottom, nasdaq.bottom)), `the tiles have different edges: ${seen}`);
    expect(row.every((t) => near(t.signal, nasdaq.signal)), `the gaps between the lines differ: ${seen}`);
    expect(row.every((t) => t === nasdaq || t.free > nasdaq.free + 1), `the free space is not at the bottom of the lower cards: ${seen}`);
    expect(near(silver.footer.top, silver.cardBottom) && near(silver.footer.bottom, nasdaq.bottom), `the attention footer is not between its card and the bottom line: ${seen}`);
  },
  'the market filter of the Desk shows each name in full on a phone': async (page) => {
    const markets = ['commodities', 'crypto', 'currencies', 'indices', 'unknown'];
    const state = deskState();
    state['/desk'] = { instruments: DESK_ROWS.map((r, i) => ({ ...r, market: markets[i % markets.length] })) };
    await openDesk(page, state, VIEWPORTS.phone);
    const { group, buttons } = await page.getByRole('group', { name: 'Market', exact: true }).evaluate((el) => {
      const box = (n) => { const { left, right, top, bottom } = n.getBoundingClientRect(); return { left, right, top, bottom }; };
      return { group: box(el), buttons: [...el.children].map((b) => ({ name: b.textContent, text: b.scrollWidth, width: b.clientWidth, ...box(b) })) };
    });
    const seen = `the group is ${JSON.stringify(group)}, the buttons are ${JSON.stringify(buttons)}`;
    expect(buttons.map((b) => b.name).join() === ['all', ...markets].join(), `wrong markets, ${seen}`);
    expect(buttons.every((b) => b.text <= b.width), `a name is wider than its button, ${seen}`);
    expect(buttons.every((a, i) => buttons.slice(i + 1).every((b) => a.right <= b.left + 1 || b.right <= a.left + 1 || a.bottom <= b.top + 1 || b.bottom <= a.top + 1)), `two buttons overlap, ${seen}`);
    expect(buttons.every((b) => b.left >= group.left - 1 && b.right <= group.right + 1 && b.top >= group.top - 1 && b.bottom <= group.bottom + 1), `a button stands outside the group, ${seen}`);
  },
  'the layout measurement reports a wide page, a cut name, an overlap, a cut control and a high chart, and no ellipsis and no box that can scroll': async (page) => {
    // each example stands in its own row; the last row has the cases that are no fault
    const measure = async (html) => {
      await page.setContent(`<style>* { box-sizing: border-box; } body { margin: 0; } div { height: 40px; } button { width: 80px; padding: 0; white-space: nowrap; }</style>${html}`);
      return page.evaluate(layoutFaults);
    };
    const long = 'A name that is much longer than its button';
    for (const [html, want] of [
      ['<div style="width: 2000px"></div>', [/^the page is 2000 px wide$/]],
      [`<div><button>${long}</button></div>`, [/^the text of button "A name .+" is [\d.]+ px larger than its box$/]],
      [`<div><button style="overflow: hidden">${long}</button></div>`, [/^the text of button "A name .+" is [\d.]+ px larger than its box$/]],
      ['<div role="group"><button>One</button><button style="margin-left: -20px">Two</button></div>', [/^button "One" and button "Two" overlap$/]],
      ['<div class="seg" style="width: 100px; overflow: hidden; white-space: nowrap"><button>One</button><button>Two</button></div>', [/^button "Two" is cut off by [\d.]+ px in div\.seg$/]],
      ['<div class="low" style="height: 10px; overflow: hidden"><button style="height: 30px">One</button></div>', [/^button "One" is cut off by 20\.0 px in div\.low$/]],
      ['<div class="low" style="height: 10px; overflow: hidden; text-overflow: ellipsis"><button style="height: 30px">One</button></div>', [/^button "One" is cut off by 20\.0 px in div\.low$/]],
      // on the desktop screen of 900 px, with a toolbar of 40 px
      ['<section><div></div><svg role="img" style="display: block; height: 861px"></svg></section>', [/^the chart with its toolbar is 901 px high on a screen of 900 px$/]],
      ['<section><div></div><svg role="img" style="display: block; height: 860px"></svg></section>', []],
      [`<div><button style="overflow: hidden; text-overflow: ellipsis">${long}</button></div>
        <div><button><span style="display: block; overflow: hidden; text-overflow: ellipsis">${long}</span></button></div>
        <div style="width: 100px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap"><a href="/">${long}</a></div>
        <div><span style="display: inline-block; width: 100px; overflow-x: auto; white-space: nowrap"><button>One</button><button>Two</button></span><button>Three</button></div>
        <div><button>Four</button><button>Five</button></div>`, []],
    ]) {
      const got = await measure(html);
      expect(got.length === want.length && got.every((fault, i) => want[i].test(fault)), `${html} gives ${JSON.stringify(got)}`);
    }
  },
  'on a landscape phone the strategies stand beside the editor, whose text box is at most 60% of the screen high, and a tap shows the details': async (page) => {
    // the second name has no place for a line break, and the others make the list longer than the screen
    const names = ['de30-volume-ignition-m5-v2-tight', 'trend_pullback_indices_m15_v2_with_a_long_suffix', ...Array.from({ length: 9 }, (_, i) => `strategy-${i + 1}`)];
    await page.route(/\/api\/v1\/strategies(?:\/|$)/, (route) => route.fulfill({ json: new URL(route.request().url()).pathname.endsWith('/strategies')
      ? { strategies: names.map((n) => ({ name: n, activeVersion: 2, versions: 2, agents: 0, bots: 1, updatedAt: '2026-11-20T11:40:00Z', archived: false })) }
      : { versions: [2, 1].map((version) => ({ version, kind: 'prompt-only', prompt: 'Buy.\n'.repeat(60), active: version === 2, createdBy: 'console', createdAt: '2026-11-20T11:40:00Z' })), scopes: [] } }));
    await page.goto(BASE + '/strategies', { waitUntil: 'load' });
    const editor = page.getByRole('textbox', { name: 'Strategy prompt' });
    await editor.waitFor({ timeout: SETTLE_CAP_MS });
    // the row of a version that is not active holds two buttons and is the widest one
    await page.getByRole('button', { name: 'Activate' }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByRole('button', { name: names[1] }).waitFor({ timeout: SETTLE_CAP_MS });
    for (const viewport of Object.values(LANDSCAPE)) {
      await page.setViewportSize(viewport);
      const [list, details] = await page.locator('.strat > *').evaluateAll((els) => els.map((el) => { const { top, left, right } = el.getBoundingClientRect(); return { top, left, right }; }));
      const { height } = await editor.boundingBox();
      // the small phone can need a scroll inside the table of the versions, because its text is wider on Linux
      if (viewport.width === 844) expect(await page.locator('.scroll').evaluateAll((els) => els.every((el) => el.scrollWidth <= el.clientWidth)), 'a table scrolls sideways');
      expect(list.top === details.top && list.right < details.left && height <= viewport.height * 0.6 + 1, `at ${viewport.width} px the list is at ${JSON.stringify(list)}, the details at ${JSON.stringify(details)}, the text box is ${height} px high`);
    }
    // this also reports a name that is wider than its button
    const faults = await measureLayout(page, Object.values(LANDSCAPE));
    expect(!faults.length, faults.join('; '));
    // a landscape phone that is wider than 900 px
    await page.setViewportSize({ width: 915, height: 340 });
    await page.getByRole('button', { name: names.at(-1) }).click();
    const title = page.getByRole('heading', { name: `${names.at(-1)} · v2 active`, exact: true });
    await title.waitFor({ timeout: SETTLE_CAP_MS });
    const inView = (el) => { const { top, bottom } = el.getBoundingClientRect(); return top >= 0 && bottom <= innerHeight; };
    await page.waitForFunction(inView, await title.elementHandle(), { timeout: SETTLE_CAP_MS })
      .catch(async () => { throw new Error(`after the tap the title of the details is at ${JSON.stringify(await title.boundingBox())}`); });
  },
  'the served styles keep the text size of a landscape phone at 100% on the root element, with both declarations': async (page) => {
    await page.setViewportSize(LANDSCAPE['a landscape phone']);
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    // WebKit on a computer knows neither declaration and drops both, so the check reads the served text. Custom properties
    // take their place there, and the browser applies its own rules for selectors, media and order to them.
    const got = await page.evaluate(async () => {
      const css = await Promise.all([...document.styleSheets].map(async (s) => (s.href ? (await fetch(s.href)).text() : s.ownerNode.textContent)));
      const sheet = new CSSStyleSheet();
      sheet.replaceSync(css.join('\n').replace(/(?<![\w-])(-webkit-)?text-size-adjust(?=\s*:)/g, (_, prefix) => (prefix ? '--seen-webkit' : '--seen-plain')));
      document.adoptedStyleSheets = [sheet];
      const root = getComputedStyle(document.documentElement);
      return ['--seen-webkit', '--seen-plain'].map((name) => root.getPropertyValue(name).trim());
    });
    expect(got.every((value) => value === '100%'), `-webkit-text-size-adjust is "${got[0]}" and text-size-adjust is "${got[1]}"`);
  },
  'the first tiles of the Desk start at most 150 px below the top on a landscape phone': async (page) => {
    const markets = ['commodities', 'crypto', 'currencies', 'indices', 'metals'], state = deskState();
    state['/desk'] = { instruments: DESK_ROWS.map((r, i) => ({ ...r, market: markets[i % markets.length], realized: i ? -10 : -12345.67 })) };
    await openDesk(page, state, LANDSCAPE['a landscape phone']);
    await page.getByText(HEALTHY, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByRole('link', { name: 'Realized −12395.67', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const box = await searchBox(page).boundingBox(), title = await page.getByRole('heading', { name: 'Desk', exact: true }).boundingBox();
    expect(box.width >= 200 && box.y < title.y + title.height && title.y < box.y + box.height, `the search box is at ${JSON.stringify(box)}, the title at ${JSON.stringify(title)}`);
    const { y } = await page.locator('.tile').first().boundingBox();
    expect(y <= 150, `the first tile starts at ${y} px`);
    const sizes = await page.locator('main [aria-label="Tile size"]').filter({ visible: true }).all();
    expect(sizes.length === 1 && (await sizes[0].boundingBox()).y > y, 'the size control is missing or above the tiles');
    await showList(page);
    const { y: row } = await page.locator('.lines li').first().boundingBox();
    expect(row <= 150, `the first row starts at ${row} px`);
  },
  'the five figures of the Portfolio share one row on a landscape phone, and so do the alerts switch and the timeframes': async (page) => {
    await page.setViewportSize(LANDSCAPE['a landscape phone']);
    await CHART_PAGES.portfolio(page);
    const tops = await page.locator('.stats .stat').evaluateAll((els) => els.map((el) => el.getBoundingClientRect().top));
    expect(tops.length === 5 && tops.every((top) => top === tops[0]), `the figures start at ${tops} px`);
    await page.unrouteAll();
    const detail = await getJSON('/api/v1/instruments/smoke-test');
    await stubMarket(page);
    await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => route.fulfill({ json: { ...detail, granularity: 'M5', granularities: ['M1', 'M5', 'M15', 'M30', 'H1', 'H4'].map((granularity) => ({ granularity, candles: 3, last: null })) } }));
    await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
    const boxOf = async (locator) => { await locator.waitFor({ timeout: SETTLE_CAP_MS }); return locator.boundingBox(); };
    const alerts = await boxOf(page.getByRole('group', { name: 'Signal alerts' }).locator('.chip')), frames = await boxOf(page.getByRole('group', { name: 'Granularity' }));
    // 40 px is the height of the switch with its text in one line
    expect(alerts.height <= 41 && Math.abs(alerts.y + alerts.height / 2 - frames.y - frames.height / 2) <= 1 && alerts.x + alerts.width <= frames.x, `the switch is at ${JSON.stringify(alerts)}, the timeframes are at ${JSON.stringify(frames)}`);
  },
  'in every design the dot of the signal alerts stands below the name of its timeframe and moves and resizes no button': async (page) => {
    let watchers;
    await stubInstrument(page, { granularities: ['M1', 'M5', 'M15', 'M30', 'H1', 'H4'].map((granularity) => ({ granularity, candles: 3, last: null })) });
    await page.route(/\/api\/v1\/settings(?:\?|$)/, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { revision: 1, settings: { watchers } } }));
    const plain = {};
    for (const [pairs, count] of [['SMOKE/TEST|H8', 0], ['SMOKE/TEST|M1, SMOKE/TEST|M5, SMOKE/TEST|M15', 3]]) { // the page has no button for H8
      watchers = pairs;
      await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
      await page.locator('[aria-label="Signal alerts"] input:enabled').waitFor({ timeout: SETTLE_CAP_MS });
      for (const viewport of [...Object.values(VIEWPORTS), LANDSCAPE['a landscape phone']]) for (const design of ['standard', ...LOOKS.design]) {
        await page.setViewportSize(viewport);
        const { row, buttons, dots, wide } = await page.getByRole('group', { name: 'Granularity' }).evaluate((group, value) => {
          document.documentElement.dataset.design = value;
          const { x, y, height } = group.getBoundingClientRect(), range = document.createRange();
          const box = (r) => ({ left: r.left - x, right: r.right - x, top: r.top - y, bottom: r.bottom - y });
          const parts = [...group.children].map((button) => { range.selectNodeContents(button.firstChild); return { button: box(button.getBoundingClientRect()), name: box(range.getBoundingClientRect()) }; });
          return { row: height, buttons: parts, dots: [...group.children].map((b) => b.querySelector('[title="Signal alerts on"][aria-label="alerts on"]')).map((d) => d && box(d.getBoundingClientRect())), wide: document.documentElement.scrollWidth - innerWidth };
        }, design);
        const at = `${design}, ${viewport.width} px, ${count} dots`, got = JSON.stringify({ row, buttons });
        expect(got === (plain[design + viewport.width] ??= got), `${at}: the row is ${got}, without a dot ${plain[design + viewport.width]}`);
        expect(buttons.every(({ button: b, name }) => b.bottom - b.top >= 44 && b.top === buttons[0].button.top && b.bottom === buttons[0].button.bottom && Math.abs(name.top - buttons[0].name.top) < 0.5) && wide <= 0, `${at}: ${got}, and the page is ${wide} px too wide`);
        expect(dots.filter(Boolean).length === count && dots.every((d, i) => !d || (d.top >= buttons[i].name.bottom && d.bottom <= buttons[i].button.bottom && d.left >= buttons[i].button.left && d.right <= buttons[i].button.right)), `${at}: the dots are ${JSON.stringify(dots)} in ${got}`);
      }
    }
  },
  'a link to a card of the Settings page and to the page Bots shows its title on a landscape phone': async (page) => {
    for (const viewport of Object.values(LANDSCAPE)) {
      await page.setViewportSize(viewport);
      for (const [path, name] of [['/bots', 'Paper bots'], ['/settings#notifications', 'Alerts and notifications'], ['/settings#alerts', 'Alerts and notifications']]) {
        await openSettings(page, path);
        const { top, bottom, menu, screen } = await page.getByRole('heading', { name, exact: true }).evaluate((el) => {
          const box = el.getBoundingClientRect();
          return { top: box.top, bottom: box.bottom, menu: document.querySelector('.nav').getBoundingClientRect().bottom, screen: innerHeight };
        });
        expect(top >= Math.max(0, menu) && bottom > top && bottom <= screen, `${path}: the title is from ${top} to ${bottom} px, the menu ends at ${menu} px, the screen at ${screen} px`);
        await page.unrouteAll();
      }
    }
  },
  'the page Bots and each tab of the Settings page have no layout fault at any size, keep their space above the title, name each control and give it its height, and the four tabs take at most two rows at 390 px': async (page) => {
    await openSettings(page);
    const tabs = page.getByRole('tab');
    const names = await tabs.allTextContents();
    expect(names.join() === 'Models,Providers,Notifications,Theme', `the tabs are ${names}`);
    for (const name of [...names, 'Bots']) {
      await (name === 'Bots' ? openSettings(page, '/bots') : page.getByRole('tab', { name, exact: true }).click());
      if (name !== 'Bots') await page.getByRole('tabpanel', { name, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      if (name === 'Notifications') await page.getByRole('link', { name: 'Signal alerts per instrument', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      // at 721 px, the smallest width with one row for each bot, the row has the least space
      const faults = await measureLayout(page, name === 'Bots' ? [...LAYOUT_SIZES, ...[561, 720, 721].map((width) => ({ ...VIEWPORTS.desktop, width }))] : undefined);
      expect(!faults.length, `${name}: ${faults.join('; ')}`);
      await page.setViewportSize(LANDSCAPE['a landscape phone']);
      const space = await page.locator('main').evaluate((el) => getComputedStyle(el).paddingTop);
      expect(space === '20px', `${name}: the space above the title is ${space}`);
      for (const viewport of [VIEWPORTS.desktop, VIEWPORTS.phone]) {
        await page.setViewportSize(viewport);
        const unnamed = await page.evaluate(unnamedControls);
        expect(!unnamed.length, `${name}, ${viewport.width} px: controls without an accessible name: ${unnamed.join('; ')}`);
        const low = await page.evaluate(lowControls);
        expect(!low.length, `${name}, ${viewport.width} px: controls too low: ${low.join('; ')}`);
      }
      const boxes = await tabs.evaluateAll((els) => els.map((el) => { const { top, height } = el.getBoundingClientRect(); return { top, height }; }));
      expect(new Set(boxes.map((b) => b.top)).size <= 2 && boxes.every((b) => b.height >= 44),`${name}: the tabs stand at ${JSON.stringify(boxes)}`);
    }
  },
  'in every design the Desk and the instrument page have no layout fault and one row of menu links on a phone, upright and in landscape': async (page) => {
    for (const [name, open] of [['the Desk', () => openDesk(page, deskState())], ['the instrument page', () => CHART_PAGES.instrument(page)]]) {
      await open();
      for (const design of ['standard', ...LOOKS.design]) {
        await page.evaluate((value) => { document.documentElement.dataset.design = value; }, design); // no rule names standard
        for (const size of [VIEWPORTS.phone, LANDSCAPE['a landscape phone']]) {
          const faults = await measureLayout(page, [size]);
          expect(!faults.length, `${design}, ${name}: ${faults.join('; ')}`);
          const tops = await page.locator('.nav a').filter({ visible: true }).evaluateAll((els) => els.map((el) => el.getBoundingClientRect().top));
          expect(tops.length >= 6 && tops.every((top) => top === tops[0]), `${design}, ${name}, ${size.width} px: the menu links start at ${tops} px`);
        }
      }
      await page.unrouteAll();
    }
  },
  'in every design the text size of a figure on the Portfolio page and on the position page keeps to its share of the width of the box': async (page) => {
    // not the width of the text: it depends on the installed fonts, and a machine without the fonts of a design takes a wider one
    const shares = { standard: 17, ledger: 19, grid: 20.7, signpost: 23 }; // percent, as in globals.css and designs.css
    for (const [name, open] of [['the Portfolio page', () => CHART_PAGES.portfolio(page)], ['the position page', () => page.goto(BASE + targets['/positions/[id]'], { waitUntil: 'load' })]]) {
      await open();
      for (const design of ['standard', ...LOOKS.design]) for (const width of [320, 360, 390, 667, 844, 960]) {
        await page.setViewportSize({ ...LANDSCAPE['a landscape phone'], width });
        const { size, box } = await page.locator('.stats .stat-v').first().evaluate((el, value) => {
          document.documentElement.dataset.design = value;
          return { size: parseFloat(getComputedStyle(el).fontSize), box: el.getBoundingClientRect().width };
        }, design);
        expect(size <= box * shares[design] / 100 + 0.1, `${name}, ${design}, ${width} px: the text size is ${size} px in a box of ${box} px, want at most ${shares[design]} percent`);
      }
    }
  },
  'in each design the headings and footnote marks inside a Markdown answer have 12 to 15 px': async (page) => {
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    for (const design of ['standard', ...LOOKS.design]) {
      const sizes = await page.evaluate((name) => {
        document.documentElement.dataset.design = name;
        const answer = document.body.appendChild(document.createElement('div'));
        answer.className = 'bubble-t md';
        const px = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'sup'].map((tag) => [tag, parseFloat(getComputedStyle(answer.appendChild(document.createElement(tag))).fontSize)]);
        answer.remove();
        return px;
      }, design);
      for (const [tag, size] of sizes) expect(size >= 12 && size <= 15, `${design}: ${tag} has ${size} px, want 12 to 15 px`);
    }
  },
  'in the design Ledger each heading of a number column stands at the same edge as its figures': async (page) => {
    for (const path of ['/catalogue', runPath]) {
      await page.goto(BASE + path, { waitUntil: 'load' });
      await page.locator('td.num:not(:first-child)').first().waitFor({ timeout: SETTLE_CAP_MS });
      const columns = await page.locator('tbody tr:first-child td.num:not(:first-child)').evaluateAll((cells) => {
        document.documentElement.dataset.design = 'ledger';
        return cells.map((td) => {
          const th = td.closest('table').tHead.rows[0].cells[td.cellIndex];
          return { name: th.textContent, heading: getComputedStyle(th).textAlign, figures: getComputedStyle(td).textAlign };
        });
      });
      expect(columns.length && columns.every((c) => c.heading === 'right' && c.figures === 'right'), `${path}: the columns are aligned as ${JSON.stringify(columns)}`);
    }
  },
  'the links on the Alerts page and on a failed run open their tab of Settings': async (page) => {
    for (const [link, tab, card, other] of [
      ['Choose channels in Settings.', 'Notifications', 'Alerts and notifications', 'Chat and model'],
      ['Open Settings', 'Models', 'Chat and model', 'Alerts and notifications'],
    ]) {
      await stubDesk(page, deskState());
      if (tab === 'Models') await openRun(page, FAILED_RUN);
      else await page.goto(BASE + '/alerts', { waitUntil: 'load' });
      await page.getByRole('link', { name: link, exact: true }).click();
      await page.waitForURL(`${BASE}/settings#${tab.toLowerCase()}`);
      await page.getByRole('heading', { name: card }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.getByRole('tabpanel', { name: tab, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(!await page.getByRole('heading', { name: other }).isVisible(), `the link "${link}" shows the wrong cards`);
      await page.unrouteAll();
    }
  },
  'a tile without a trade shows its text in the muted colour, and a gain and a loss keep theirs': async (page) => {
    const state = deskState();
    const results = { 'WTICO/USD': { trades: 0, wins: 0, realized: 0 }, 'XAU/USD': { realized: 10 } };
    state['/desk'] = { instruments: DESK_ROWS.map((r) => ({ ...r, ...results[r.symbol] })) };
    await openDesk(page, state);
    for (const [name, text, token] of [['WTI Crude Oil', 'no trades yet', '--muted'], ['Gold', '+10.00 · 1/4 won', '--good'], ['Silver', '−10.00 · 1/4 won', '--bad']]) {
      const [colour, want] = await deskTile(page, name).getByText(text, { exact: true }).evaluate((el, variable) => {
        const probe = el.parentElement.appendChild(document.createElement('span'));
        probe.style.color = `var(${variable})`;
        const colours = [getComputedStyle(el).color, getComputedStyle(probe).color];
        probe.remove();
        return colours;
      }, token);
      expect(colour === want, `"${text}" has the colour ${colour}, want ${want}`);
    }
  },
  'the Desk with full data has no layout fault at any width': async (page) => {
    const markets = ['commodities', 'crypto', 'currencies', 'indices', 'metals', 'unknown'];
    const state = deskState();
    state['/desk'] = { instruments: DESK_ROWS.map((r, i) => ({ ...r, market: markets[i], ...(r.symbol === 'NAS100/USD' ? { name: 'US Nasdaq 100 Technology Index Future', agents: THREE_AGENTS } : {}) })) };
    await openDesk(page, state);
    await page.getByRole('checkbox', { name: /^Only / }).uncheck();
    await deskTile(page, 'Euro').getByTitle('Live price').waitFor({ timeout: SETTLE_CAP_MS });
    await page.getByText('Open paper position', { exact: true }).nth(1).waitFor({ timeout: SETTLE_CAP_MS });
    await deskTile(page, 'Silver').getByRole('link', { name: 'Agent position needs attention: open it', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect((await tileNames(page)).length === 6, 'not every market has a tile');
    const faults = await measureLayout(page);
    expect(!faults.length, faults.join('; '));

    // the longest name with every mark, in a search that finds all instruments, as tiles and as a list
    const pair = 'ALP/SPY|M5';
    state['/desk'].instruments.push({ ...SPY_ROW, agents: THREE_AGENTS });
    state['/settings'].settings.bot.bots[pair] = { enabled: true };
    state['/health'].degraded = [DESK_FAULT('feed_age', `stored candles are more than 3 bars behind for ${pair}`)];
    state['/positions'].positions.push(agentPosition(11, 'ALP/SPY', 'open', true));
    await page.setViewportSize(VIEWPORTS.desktop);
    await page.reload({ waitUntil: 'load' });
    await searchBox(page).fill('/');
    for (const [view, item] of [['tiles', '.tile'], ['list', '.lines li']]) {
      if (view === 'list') await showList(page);
      const spy = page.locator(item).filter({ hasText: SPY_ROW.name });
      for (const text of ['Bot on · M5', 'Price data stopped', 'Agent position needs attention: open it']) await spy.getByText(text, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await searchLine(page).getByText('7 matches', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await page.locator(item).count() === 7, `the ${view} does not show every instrument`);
      const found = await measureLayout(page, [...LAYOUT_SIZES, ...(view === 'list' ? [1120, 1240] : []).map((width) => ({ ...VIEWPORTS.desktop, width })), { width: 1728, height: 1000 }]);
      expect(!found.length, `${view} with a search: ${found.join('; ')}`);
      await page.setViewportSize(VIEWPORTS.desktop);
    }
    // beside the copilot and in a narrow window, the warning starts below the name and takes no space from the marks
    for (const width of [1000, 1120, 1240]) {
      await page.setViewportSize({ ...VIEWPORTS.desktop, width });
      const [name, marks, notice] = await page.locator('.lines li').filter({ hasText: SPY_ROW.name }).evaluate((el) => ['.line > strong', '.marks', '.notice'].map((part) => el.querySelector(part).getBoundingClientRect().toJSON()));
      expect(notice.left === name.left && notice.top >= marks.bottom && notice.height >= 44, `${width} px: the warning is at ${JSON.stringify(notice)}, the name at ${JSON.stringify(name)}, the marks at ${JSON.stringify(marks)}`);
    }
  },
  'the search box of the Desk finds instruments by name and symbol, ignores the filters and is no typed text for the copilot': async (page) => {
    const filters = () => page.locator('.filters :is(button, input)').evaluateAll((els) => els.map((el) => ({ locked: el.hasAttribute('disabled'), chosen: el.checked ?? el.getAttribute('aria-pressed') === 'true' })));
    const box = searchBox(page), line = searchLine(page), add = addLink(page);
    // waits for the instruments and the line, then reads the filters
    const shows = async (names, text, when) => {
      await page.waitForFunction(([want, said]) => [...document.querySelectorAll('a.card.inst h3')].map((el) => el.textContent).join() === want && document.querySelector('.found [role=status]').textContent === said,
        [names.join(), text], { timeout: SETTLE_CAP_MS }).catch(async () => { throw new Error(`${when}: the tiles are ${await tileNames(page)}, the line is "${await line.textContent()}"`); });
      const now = await filters();
      expect(now.every((f) => f.locked === !!text), `${when}: the filters are ${JSON.stringify(now)}`);
      if (text) expect(await page.getByText('instruments match these filters').count() === 0, `${when}: the card about the filters shows`);
      expect(await add.count() === (text === 'No instrument matches.' ? 1 : 0), `${when}: the link to add a ticker is there ${await add.count()} times`);
      return JSON.stringify(now.map((f) => f.chosen));
    };
    const state = deskState();
    state['/desk'] = { instruments: [...DESK_ROWS, SPY_ROW] };
    await page.addInitScript(() => localStorage.setItem('ms-desk-favs', '["XAU/USD","DE30/EUR"]'));
    await page.clock.install();
    await openDesk(page, state);
    expect(await line.count() === 1, 'the status region is missing before the first letter');
    await page.getByRole('button', { name: 'metals', exact: true }).click();
    const before = ['Gold', 'Germany 40', 'Silver'], choice = await shows(before, '', 'before the search');
    for (const [typed, names, text] of [['ilve', ['Silver'], '1 match'], ['XAU', ['Gold'], '1 match'], ['spy', [SPY_ROW.name], '1 match'], ['  xau usd ', ['Gold'], '1 match'], ['Euro', ['Euro'], '1 match'],
      ['0', ['Germany 40', 'US Nasdaq 100', SPY_ROW.name], '3 matches'], ['tesla', [], 'No instrument matches.']]) {
      await box.fill(typed);
      expect(await shows(names, text, `"${typed}"`) === choice, `"${typed}" changes the choice of the filters`);
    }
    const clear = page.getByRole('button', { name: 'Clear search', exact: true });
    expect(await line.locator('a, button').count() === 0, 'the status region holds the link or the button');
    for (const [way, press] of [['Clear search', () => clear.click()], ['Escape', () => box.press('Escape')]]) {
      await box.fill('gold');
      await shows(['Gold'], '1 match', way);
      await press();
      expect(await box.inputValue() === '' && await focused(box), `${way}: the box has the text "${await box.inputValue()}" or no focus`);
      expect(await shows(before, '', way) === choice, `${way} changes the choice of the filters`);
      expect(await clear.count() === 0, `${way}: the button stays`);
    }

    // with a clock that stands still, the instruments change once and only when 200 ms have passed since the last change
    await page.evaluate(() => {
      const names = () => [...document.querySelectorAll('a.card.inst h3')].map((el) => el.textContent).join();
      window.changes = [names()];
      new MutationObserver(() => { if (names() !== window.changes.at(-1)) window.changes.push(names()); }).observe(document.querySelector('main'), { childList: true, subtree: true });
    });
    const changes = async (want, when) => {
      await page.waitForTimeout(100); // time for a change that must not come
      const read = () => page.evaluate(() => window.changes);
      for (const end = Date.now() + SETTLE_CAP_MS; Date.now() < end && (await read()).length < want.length;) await page.waitForTimeout(100);
      const got = await read();
      expect(JSON.stringify(got) === JSON.stringify(want), `${when}: the instruments were ${JSON.stringify(got)}`);
    };
    await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
    for (const letter of 'silver') { await page.clock.runFor(150); await box.press(letter); }
    await page.clock.runFor(199);
    await changes([before.join()], '199 ms after the last letter');
    await page.clock.runFor(1);
    await changes([before.join(), 'Silver'], '200 ms after the last letter');
    await box.fill('');
    await page.clock.runFor(199);
    await changes([before.join(), 'Silver'], '199 ms after the box is emptied');
    await page.clock.runFor(1);
    await changes([before.join(), 'Silver', before.join()], '200 ms after the box is emptied');
    await page.clock.resume();

    await page.setViewportSize(VIEWPORTS.phone);
    await box.fill('x'.repeat(200));
    await shows([], 'No instrument matches.', '200 letters');
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width <= VIEWPORTS.phone.width, `with 200 letters the page is ${width} px wide`);
    const { height } = await add.boundingBox();
    expect(height >= 44, `the link to add a ticker is ${height} px high`);
    expect(await add.getAttribute('href') === '/settings#providers', `the link to add a ticker opens ${await add.getAttribute('href')}`);
    await page.setViewportSize(VIEWPORTS.desktop);
    await page.reload({ waitUntil: 'load' });
    await shows(['Gold', 'Germany 40', 'Silver', 'US Nasdaq 100', 'WTI Crude Oil'], '', 'after a reload');
    expect(await box.inputValue() === '', 'the box keeps its text after a reload');

    await box.pressSequentially('gold');
    const events = [{ type: 'open', page: 'portfolio', id: '', label: 'Portfolio' }, { type: 'done', reply: 'Here it is.' }];
    await page.route(BASE + '/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: events.map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
    await (await openCopilot(page)).fill('Open the portfolio');
    await page.getByRole('button', { name: 'Send', exact: true }).click();
    await page.waitForURL(BASE + '/portfolio', { timeout: SETTLE_CAP_MS }).catch(async () => {
      throw new Error(`the copilot does not open the page; the question about typed text shows: ${await page.getByText('This page has text that is perhaps not saved.').isVisible()}`);
    });
  },
  'the list of the Desk shows a row for each instrument with the links, marks and order of the tiles': async (page) => {
    const state = deskState(), rows = page.locator('.lines li');
    state['/desk'] = { instruments: DESK_ROWS.map((r) => (r.symbol === 'NAS100/USD' ? { ...r, agents: [...THREE_AGENTS, deskAgent('off', 'Old agent', 'H1', false)] } : r)) };
    state['/health'].degraded = [DESK_FAULT('feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5')];
    await page.addInitScript(() => { localStorage.setItem('ms-desk-active', 'off'); if (!localStorage.getItem('ms-desk-favs')) localStorage.setItem('ms-desk-favs', '["XAU/USD"]'); });
    await stubDesk(page, state);
    await page.route(/\/instruments\/(?:de30-eur|eur-usd)\/price$/, (route) => route.fulfill(route.request().url().includes('de30') ? { status: 409, json: { error: 'closed', code: 'market_closed' } } : { status: 502, json: { error: 'down' } }));
    await page.goto(BASE + '/', { waitUntil: 'load' });
    const candles = page.getByRole('combobox', { name: 'Candle resolution', exact: true });
    const view = (name) => page.getByRole('group', { name: 'Tile size' }).getByRole('button', { name, exact: true });
    const see = async (item) => {
      await page.locator(item).filter({ hasText: 'Silver' }).getByText('Bot paused · M15', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.locator(item).filter({ hasText: 'Silver' }).getByText('Agent position needs attention: open it', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      return JSON.stringify(await page.locator(item).evaluateAll((els) => els.map((el) => [el.querySelector('h3, .line > strong').textContent, ...[...el.querySelectorAll('a')].map((a) => a.getAttribute('href')), el.textContent.includes('Price data stopped')])));
    };
    // with the page as wide as beside the copilot, the choice of the view moves no control of the header
    const header = async () => JSON.stringify([await searchBox(page).boundingBox(), await view('M').boundingBox(), await view('List').boundingBox()]);
    await page.setViewportSize({ ...VIEWPORTS.desktop, width: 1000 });
    const place = await header();
    await showList(page);
    expect(await header() === place, `the list moves the controls of the header from ${place} to ${await header()}`);
    await view('M').click();
    await page.setViewportSize(VIEWPORTS.desktop);
    const tiles = await see('.tile');
    expect(await view('M').getAttribute('aria-pressed') === 'true' && await candles.isVisible(), 'without a saved choice M is not chosen, or Candles is hidden');
    await showList(page);
    const list = await see('.lines li');
    // only a tile shows a timeframe, so only its link names one
    expect(tiles.includes('"/instruments/xau-usd?granularity=M5"') && list === tiles.replaceAll('?granularity=M5', '') && list.includes('["Gold","/instruments/xau-usd",true]') && list.includes('["Silver","/instruments/xag-usd?granularity=M15","/positions/7",false]'), `the rows are ${list}, the tiles are ${tiles}`);
    expect(await candles.count() === 0 && await page.locator('.tile').count() === 0, 'the list shows Candles or a tile');
    const texts = async () => (await rows.allInnerTexts()).map((t) => t.replace(/\s+/g, ' ').trim());
    const want = ['★ Gold XAU/USD 93.02 Last signal sell 1h ago Bot on · M5 Price data stopped', '☆ Silver XAG/USD 93.02 Last signal sell 1h ago Bot paused · M15 Agent position needs attention: open it',
      '☆ US Nasdaq 100 NAS100/USD 93.02 Last signal sell 1h ago Bot on · M5 3 agents', '☆ WTI Crude Oil WTICO/USD 93.02 Last signal sell 1h ago Bot on · M5',
      '☆ Germany 40 DE30/EUR Market closed Last signal sell 1h ago 1 agent', '☆ Euro EUR/USD – Last signal sell 1h ago'];
    await rows.filter({ hasText: 'Market closed' }).waitFor({ timeout: SETTLE_CAP_MS });
    for (const end = Date.now() + SETTLE_CAP_MS; Date.now() < end && JSON.stringify(await texts()) !== JSON.stringify(want);) await page.waitForTimeout(100);
    expect(JSON.stringify(await texts()) === JSON.stringify(want), `the rows read ${JSON.stringify(await texts())}`);

    await rows.filter({ hasText: 'Silver' }).getByRole('button', { name: 'Add Silver to favourites', exact: true }).focus();
    await page.keyboard.press('Enter');
    const silver = page.getByRole('region', { name: 'Favourites' }).getByRole('button', { name: 'Remove Silver from favourites', exact: true });
    await silver.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await focused(silver) && page.url() === `${BASE}/`, `after the star the page is ${page.url()}, or the star has no focus`);

    // the saved list: no candles, and in the first 5 seconds at most three prices for each instrument
    const asked = [];
    page.on('request', (r) => { const [, slug, what] = /\/instruments\/([^/]+)\/(live|price)/.exec(r.url()) ?? []; if (slug) asked.push({ slug, what, at: Date.now() }); });
    page.once('framenavigated', () => { asked.length = 0; }); // the old page asks for prices until the new one replaces it
    await page.reload({ waitUntil: 'load' });
    await see('.lines li');
    await page.waitForTimeout(5500);
    expect(await view('List').getAttribute('aria-pressed') === 'true' && await candles.count() === 0, 'the list is not kept after a reload');
    const prices = Object.groupBy(asked.filter((r) => r.what === 'price'), (r) => r.slug);
    const counts = Object.entries(prices).map(([slug, all]) => [slug, all.filter((r) => r.at < all[0].at + 5000).length]);
    expect(!asked.some((r) => r.what === 'live') && counts.length === 6 && counts.every(([, n]) => n <= 3), `the list asked for ${asked.filter((r) => r.what === 'live').length} candles and for the prices ${JSON.stringify(counts)}`);

    await searchBox(page).fill('usd');
    const clear = page.getByRole('button', { name: 'Clear search', exact: true });
    await clear.waitFor({ timeout: SETTLE_CAP_MS });
    for (const viewport of [VIEWPORTS.desktop, VIEWPORTS.phone]) {
      await page.setViewportSize(viewport);
      const box = await searchBox(page).boundingBox(), title = await page.getByRole('heading', { name: 'Desk', exact: true }).boundingBox();
      const heights = [(await clear.boundingBox()).height, ...await page.locator('.lines :is(li, .line, .fav)').evaluateAll((els) => els.map((el) => el.getBoundingClientRect().height))];
      expect(box.height === 44 && heights.every((h) => h >= 44), `${viewport.width} px: the box is ${box.height} px high, the button, the rows and the stars are ${heights}`);
      if (viewport === VIEWPORTS.phone) {
        const { left, right } = await page.locator('main').evaluate((el) => { const s = getComputedStyle(el), b = el.getBoundingClientRect(); return { left: b.left + parseFloat(s.paddingLeft), right: b.right - parseFloat(s.paddingRight) }; });
        const gap = box.y - title.y - title.height;
        expect(box.x === left && box.x + box.width === right && gap >= 0 && gap <= 16, `on a phone the box is at ${JSON.stringify(box)}, the title at ${JSON.stringify(title)}`);
      } else {
        const label = await page.getByText('Tiles', { exact: true }).filter({ visible: true }).boundingBox();
        expect(box.width === 240 && box.x + box.width <= label.x && box.y <= label.y && label.y + label.height <= box.y + box.height, `the box is at ${JSON.stringify(box)}, "Tiles" at ${JSON.stringify(label)}`);
      }
    }
    await page.setViewportSize(VIEWPORTS.desktop);
    await page.evaluate(() => localStorage.setItem('ms-desk-size', 'toString'));
    await page.reload({ waitUntil: 'load' });
    await see('.tile');
    expect(await view('M').getAttribute('aria-pressed') === 'true' && await candles.isVisible() && await rows.count() === 0, 'with an unknown saved choice M is not chosen, or Candles is hidden');
  },
  'a Desk that opens without the api shows one error and no loading text': async (page) => {
    await stubDesk(page, { ...deskState(), down: true });
    await page.goto(BASE + '/', { waitUntil: 'load' });
    await page.getByRole('alert').filter({ hasText: 'Cannot reach the control plane: down' }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.waitForTimeout(500); // the loading text waits for 200 ms, and the other reads may still fail
    const messages = await page.locator('main .msg, main [role="alert"]').allInnerTexts();
    expect(messages.length === 1 && !messages[0].includes('Signals and closed trades are from'), `the messages are ${JSON.stringify(messages)}`);
    expect(await page.getByText('Loading').count() === 0, 'the page still loads');
  },
  'both forms of the Desk keep their instruments after failed reads and name the time of the last good read until the next one': async (page) => {
    // each form starts with a new minute, so its first read does not cross one
    const start = Math.floor(Date.now() / 60_000) * 60_000, alert = page.locator('main [role="alert"]');
    await page.clock.install({ time: start });
    const nextMinute = () => Promise.all([page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/desk'), page.clock.fastForward(60_000)]);
    for (const [form, open, state] of [['Standard', openDesk, deskState()], ['Split', openSplit, splitState()]]) {
      await page.unrouteAll();
      await page.clock.setSystemTime(start);
      await open(page, state);
      const instruments = page.locator('main a[href^="/instruments/"]'), good = state['/desk'];
      await instruments.first().waitFor({ timeout: SETTLE_CAP_MS });
      const count = await instruments.count();
      const time = await page.evaluate((t) => new Date(t).toLocaleString('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), start);
      const want = `Cannot reach the control plane: down\nSignals and closed trades are from ${time}.`;
      delete state['/desk'];
      for (const when of ['a failed read', 'a second failed read']) {
        await nextMinute();
        await alert.waitFor({ timeout: SETTLE_CAP_MS });
        await still(page);
        const text = await alert.innerText(), left = await instruments.count();
        expect(text === want && left === count, `${form}, ${when}: the alert is ${JSON.stringify(text)}, ${left} of ${count} instruments show`);
        // the second read must find the same element, so the line did not go away in between
        const kept = await alert.evaluate((el) => { const line = window.line ?? el.lastElementChild; window.line = line; return line === el.lastElementChild; });
        expect(kept, `${form}: the line went away during ${when}`);
      }
      state['/desk'] = good;
      await nextMinute();
      await alert.waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
      expect(await page.getByText('Signals and closed trades are from').count() === 0 && await instruments.count() === count, `${form}: the line stays or an instrument is missing after a good read`);
    }
  },
  'an empty filter offers all instruments and keeps the focus': async (page) => {
    await openDesk(page, deskState(), VIEWPORTS.phone);
    await deskTile(page, 'Gold').getByRole('button', { name: 'Add Gold to favourites' }).click();
    await page.getByRole('button', { name: 'forex', exact: true }).click();
    await page.getByText('No other instruments match these filters.').waitFor({ timeout: SETTLE_CAP_MS });
    const all = page.getByRole('button', { name: 'Show all instruments', exact: true });
    const { height } = await all.boundingBox();
    expect(height >= 44, `the button is ${height} px high`);
    await all.focus();
    await page.keyboard.press('Enter');
    await deskTile(page, 'Euro').getByText('EUR/USD', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect((await tileNames(page)).length === 6, 'not every instrument shows');
    expect(await focused(page.getByRole('button', { name: 'all', exact: true })), 'the focus is lost with the button');
  },
  'the Desk keeps the choice of its bot filter': async (page) => {
    const box = page.getByRole('checkbox', { name: 'Only with a bot or agent (5 of 6)', exact: true });
    const expectFilter = async (on, when) => {
      await box.waitFor({ timeout: SETTLE_CAP_MS }); // the count is complete after the read of the bots
      const checked = await box.isChecked(), names = await tileNames(page);
      expect(checked === on && names.length === (on ? 5 : 6) && names.includes('Euro') === !on, `${when}: the checkbox is ${checked ? 'on' : 'off'}, the tiles are ${names.join()}`);
    };
    const reload = async (on, when) => { await page.reload({ waitUntil: 'load' }); await expectFilter(on, `${when} and a reload`); };
    const state = deskState();
    state['/health'].stats = health.stats; // the Runs page needs them
    await openDesk(page, state);
    await expectFilter(true, 'first load');
    for (const on of [false, true]) {
      const when = `switched ${on ? 'on' : 'off'}`;
      await box.setChecked(on);
      await expectFilter(on, when);
      await reload(on, when);
      await page.getByRole('link', { name: 'Runs', exact: true }).click();
      await page.getByRole('heading', { name: 'Runs', exact: true, level: 1 }).waitFor({ timeout: SETTLE_CAP_MS });
      await page.getByRole('link', { name: 'Desk', exact: true }).click();
      await expectFilter(on, `${when} and a visit to Runs`);
    }
    await page.getByRole('button', { name: 'forex', exact: true }).click();
    await page.getByRole('button', { name: 'Show all instruments', exact: true }).click();
    await expectFilter(false, 'Show all instruments');
    await reload(false, 'Show all instruments');
    await page.evaluate(() => localStorage.setItem('ms-desk-active', 'unknown'));
    await reload(true, 'an unknown stored value');
  },
  'the Desk names the next step only while no bot or agent is on': async (page) => {
    const step = page.locator('.empty').filter({ hasText: /^No bot or agent is on\. Create a strategy\. Then add a bot, or switch one on, under Bots\. You can also add an agent on the page of an instrument\./ });
    const none = page.locator('.empty').filter({ hasText: /^No instruments match these filters\./ });
    const noStep = async (why) => {
      await none.waitFor({ timeout: SETTLE_CAP_MS });
      await page.waitForTimeout(500); // the other reads end
      expect(await step.count() === 0 && await none.count() === 1, `the next step shows ${why}`);
    };
    await openDesk(page, deskState(), VIEWPORTS.phone);
    await page.getByRole('button', { name: 'forex', exact: true }).click();
    await noStep('while the market filter hides the instruments');
    await page.unrouteAll();

    const state = deskState();
    state['/desk'] = { instruments: DESK_ROWS.map((r) => ({ ...r, agents: r.agents.map((a) => ({ ...a, enabled: false })) })) };
    state['/settings'].settings.bot = { bots: { 'WTICO/USD|M5': { enabled: false } } };
    state['/health'].bots = [];
    state['/positions'] = { positions: [] };
    state['/portfolio'] = { portfolio: { positions: [] } };
    await stubDesk(page, state);
    state.hang = '/health'; // the read of the bots needs its answer
    await page.goto(BASE + '/', { waitUntil: 'load' });
    await noStep('before the first read of the bots');
    await page.getByRole('heading', { name: 'Desk', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await page.getByText('Mode unknown', { exact: true }).count() === 0, 'the header reports an unknown mode before the first health answer');
    state.hang = false;
    const { '/settings': settings } = state;
    delete state['/settings'];
    await page.goto(BASE + '/', { waitUntil: 'load' });
    await noStep('after a failed first read of the bots');
    state['/settings'] = settings;

    await page.goto(BASE + '/', { waitUntil: 'load' });
    await step.waitFor({ timeout: SETTLE_CAP_MS });
    expect(await none.count() === 0, 'the text about the filters shows too');
    for (const [name, href] of [['Create a strategy', '/strategies'], ['Bots', '/bots']]) {
      const got = await step.getByRole('link', { name, exact: true }).getAttribute('href');
      expect(got === href, `"${name}" links to ${got}`);
    }
    await page.getByRole('button', { name: 'Show all instruments', exact: true }).click();
    await deskTile(page, 'Euro').waitFor({ timeout: SETTLE_CAP_MS });
    expect(await step.count() === 0 && (await tileNames(page)).length === 6, 'not every instrument shows');
  },
  'the Desk on a phone shows the text of its header, its filter and a tile, one pair of controls and no empty Favourites section': async (page) => {
    const state = deskState();
    Object.assign(state['/desk'], { realized: -70, trades: 28, wins: 7 }); // the sums also count a hidden instrument
    await openDesk(page, state, VIEWPORTS.phone);
    await page.getByRole('link', { name: HEALTHY, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const header= (await page.locator('.top').innerText()).replace(/\s+/g, ' ').trim();
    expect(header === `Desk Paper trading only Realized −70.00 · 7 of 28 trades won ${HEALTHY}`, `the header reads ${header}`);
    for (const name of ['Tile size', 'Candle resolution']) {
      const shown = await page.locator(`[aria-label="${name}"]`).filter({ visible: true }).count();
      expect(shown === 1, `the control ${name} shows ${shown} times`);
    }
    await page.getByRole('checkbox', { name: 'Only with a bot or agent (5 of 6)', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await deskTile(page, 'Gold').getByText('Open paper position', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const gold = (await deskTile(page, 'Gold').innerText()).replace(/\s+/g, ' ').trim();
    expect(/^Gold Bot on · M5 ☆ XAU\/USD .*Open paper position long −66\.63 Closed trades −10\.00 · 1\/4 won Last signal sell 1h ago No agents$/.test(gold), `the gold tile reads ${gold}`);
    expect(await page.getByRole('region', { name: 'Favourites' }).count() === 0, 'the empty Favourites section shows');
  },
});

// 64 instruments on the Desk without the bot filter. The last three have an agent, a paper position and a paused bot.
const MANY = Array.from({ length: 64 }, (_, i) => {
  const n = String(i + 1).padStart(2, '0');
  return deskRow(`I${n}/USD`, `${i % 2 ? 'Zinc' : 'Nickel'} ${n}`, i ? 'commodities' : 'metals', i === 61 ? [deskAgent('late', 'Late agent', 'H1')] : []);
});
const slugOf = (n) => MANY[n - 1].slug;
const itemOf = (page, n) => page.locator('.tile, .lines li').filter({ hasText: MANY[n - 1].symbol });
// Opens them and returns the list of their requests for a price or candles, which grows. `reply` returns true for a request that it takes over.
const openMany = async (page, { size = 'M', design = '', favs = [], viewport = VIEWPORTS.desktop, reply = () => false } = {}) => {
  const asked = [], state = deskState();
  state['/desk'] = { instruments: MANY };
  state['/settings'].settings.bot.bots = { 'I64/USD|M15': { enabled: true } };
  state['/health'].bots = [{ combo: 'I64/USD|M15', pause: { id: 1, reason: 'loss' } }];
  state['/positions'].positions = [];
  state['/portfolio'].portfolio.positions = [{ id: 1, instrument: 'I63/USD', side: 'long', unrealized: 5 }];
  await page.goto('about:blank'); // the old page asks no more
  await page.unrouteAll();
  await stubDesk(page, state);
  await page.route(STUBBED, (route) => {
    const { pathname, searchParams } = new URL(route.request().url());
    const [slug, what] = pathname.split('/').slice(-2);
    const ask = { slug, what, gran: searchParams.get('granularity'), at: Date.now() };
    asked.push(ask);
    return reply(route, ask) || route.fulfill({ json: fixture[`GET /instruments/*/${what}`] });
  });
  await page.setViewportSize(viewport);
  const script = await page.addInitScript((stored) => { for (const [k, v] of Object.entries(stored)) localStorage.setItem(k, v); },
    { 'ms-desk-active': 'off', 'ms-desk-size': size, 'ms-design': design, 'ms-desk-favs': JSON.stringify(favs) });
  await page.goto(BASE + '/', { waitUntil: 'load' });
  await script.dispose(); // Playwright does not define the order of several init scripts, so each load has only one of this function
  await itemOf(page, 64).getByText('Bot paused · M15', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
  if (size !== 'List') await itemOf(page, 63).getByText('Open paper position', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
  await still(page);
  return asked;
};
// the page has read the new positions, and the requests that follow from them have left
const still = async (page, ms = 250) => {
  await page.evaluate(() => new Promise((ok) => { new IntersectionObserver((_, seen) => { seen.disconnect(); ok(); }).observe(document.body); }));
  await page.waitForTimeout(ms);
};
// waits until `read` gives `want` and then for anything that comes too much, and returns the last value
const settles = async (page, read, want) => {
  for (const end = Date.now() + SETTLE_CAP_MS; Date.now() < end && await read() !== want;) await page.waitForTimeout(50);
  await still(page);
  return read();
};
// openMany with a clock that stands still, so a request leaves only at once or after a step of the clock
const openManyPaused = async (page, options) => {
  await page.clock.resume();
  const asked = await openMany(page, options);
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
  await still(page);
  return asked;
};
// the line with the price of each instrument in the order of the page, with its distance from the screen and the top of its first text, in a tile the symbol
const priceLines = (page) => page.locator('.tile .live, .lines .mid').evaluateAll((els) => els.map((el) => {
  const { top, bottom } = el.getBoundingClientRect(), text = (el.firstElementChild ?? el).getBoundingClientRect().top;
  return { slug: el.closest('a').pathname.split('/').pop(), top, text, away: Math.max(-bottom, top - innerHeight, 0), priced: !!el.parentElement.querySelector('[title^="Live price"]') };
}));
const nearSlugs = async (page) => (await priceLines(page)).filter((l) => l.away <= 200).map((l) => l.slug);
// scrolls until the line with the price is in the middle of the screen, `away` px below the screen or, with a negative value, above it
const put = async (page, n, away = 0) => {
  await itemOf(page, n).locator('.live, .mid').evaluate((el, px) => {
    const { top, bottom } = el.getBoundingClientRect();
    scrollBy(0, px > 0 ? top - innerHeight - px : px < 0 ? bottom - px : top - innerHeight / 2);
  }, away);
  await still(page);
};
const asksOf = (asked, slug, what) => asked.filter((a) => a.slug === slug && a.what === what).length;
const NO_CANDLES = (gran) => `This instrument has no ${gran} candles. M1 to M30 work.`;

Object.assign(PAGE_CHECKS, {
  'of 64 instruments on the Desk only those at most 200 px away from the screen ask, and the page does not jump while they load': async (page) => {
    for (const viewport of REVIEW_SIZES) for (const size of ['M', 'List']) {
      const when = `${size} at ${viewport.width} by ${viewport.height}`;
      const asked = await openMany(page, { size, viewport }), quiet = asked.length;
      const found = await page.locator('.tile, .lines li').evaluateAll((els) => els.map((el) => `${el.querySelector('h3, .line > strong').textContent} ${el.querySelector('a').pathname} ${el.querySelector('button').dataset.fav}`));
      const want = [MANY[63], ...MANY.slice(0, 63)].map((r) => `${r.name} /instruments/${r.slug} ${r.symbol}`); // the paused bot is first
      expect(found.join() === want.join(), `${when}: the names, links and stars are ${found}`);
      await page.waitForTimeout(5000);
      const lines = await priceLines(page), near = await nearSlugs(page), all = [...new Set(asked.map((a) => a.slug))];
      const silent = lines.filter((l) => !l.away && !(asksOf(asked, l.slug, 'price') && (size === 'List' || asksOf(asked, l.slug, 'live'))));
      expect(!silent.length, `${when}: on the screen, but without a request: ${silent.map((l) => l.slug)}`);
      expect(all.length < 32, `${when}: ${all.length} instruments ask`);
      const far = asked.slice(quiet).filter((a) => !near.includes(a.slug));
      expect(asked.length > quiet && !far.length, `${when}: more than 200 px away, but with a request: ${far.map((a) => a.slug)}`);
      for (const slug of all) {
        const prices = asked.filter((a) => a.slug === slug && a.what === 'price');
        expect(prices.filter((a) => a.at < prices[0].at + 5000).length <= 3, `${when}: ${slug} asks for more than three prices in 5 seconds`);
      }
      if (size === 'List') expect(!asked.some((a) => a.what === 'live'), `${when}: the list asks for candles`);
      if (viewport === VIEWPORTS.phone) {
        expect(await page.locator('.realized').innerText() === 'Realized −640.00 · 64 of 256 trades won', `${when}: the header reads ${await page.locator('.realized').innerText()}`);
        expect(await page.getByRole('checkbox', { name: 'Only with a bot or agent (3 of 64)', exact: true }).count() === 1, `${when}: the number of instruments with a bot or agent is wrong`);
        expect(![61, 62, 63].some((n) => all.includes(slugOf(n))), `${when}: an instrument at the end asks`);
        if (size === 'M') expect(await itemOf(page, 63).getByText('long +5.00', { exact: true }).count() === 1 && await page.getByText('Open paper position').count() === 1, `${when}: the paper position is wrong`);
      }
    }

    // the answers arrive after a jump to a part of the page that never loaded
    const looks = [VIEWPORTS.phone, VIEWPORTS.desktop].flatMap((viewport) => ['S', 'M', 'L', 'List'].map((size) => ({ viewport, size })));
    for (const design of LOOKS.design) for (const size of ['M', 'List']) looks.push({ viewport: VIEWPORTS.phone, size, design });
    for (const look of looks) {
      let held = [], holding = true;
      const answer = (route, what) => route.fulfill({ json: fixture[`GET /instruments/*/${what}`] });
      await openMany(page, { ...look, reply: (route, { what }) => holding && held.push(() => answer(route, what)) });
      for (const part of [1, 0.5]) {
        const when = `${look.design ?? 'standard'}, ${look.size} at ${look.viewport.width} px, jump to ${part}`;
        await page.evaluate((share) => scrollTo(0, share * document.documentElement.scrollHeight), part);
        await still(page);
        const height = () => page.evaluate(() => document.documentElement.scrollHeight);
        const high = await height(), line = (await priceLines(page)).find((l) => !l.away && !l.priced);
        expect(line, `${when}: every instrument on the screen has a price before the answers`);
        holding = false;
        await Promise.all(held.map((send) => send()));
        await page.waitForFunction(() => [...document.querySelectorAll('.tile .live, .lines .mid')].filter((el) => el.getBoundingClientRect().bottom >= 0 && el.getBoundingClientRect().top <= innerHeight)
          .every((el) => el.parentElement.querySelector('[title^="Live price"]') && (el.matches('.mid') || el.closest('a').querySelector('svg[role=img]'))), null, { timeout: SETTLE_CAP_MS });
        const now = (await priceLines(page)).find((l) => l.slug === line.slug), moved = [now.top - line.top, now.text - line.text], grown = await height() - high;
        expect([...moved, grown].every((px) => Math.abs(px) <= 1), `${when}: ${line.slug} and its symbol move by ${moved} px, and the page grows by ${grown} px`);
        held = [];
        holding = true;
      }
    }

    await page.clock.install();
    for (const size of ['M', 'List']) {
      const asked = await openManyPaused(page, { size });
      for (const [away, asks] of [[250, false], [150, true], [250, false], [-250, false], [-150, true], [-250, false]]) {
        const from = asked.length;
        await put(page, 32, away);
        const line = (await priceLines(page)).find((l) => l.slug === slugOf(32));
        expect(Math.abs(line.away - Math.abs(away)) <= 1, `${size}: the price line is ${line.away} px away, want ${away}`);
        await page.clock.fastForward(4000);
        const asking = await settles(page, () => asksOf(asked.slice(from), slugOf(32), 'price') > 0, asks);
        expect(asking === asks, `${size}: ${away} px away, the instrument ${asking ? 'asks' : 'does not ask'}`);
      }
    }

    const asked = await openManyPaused(page, { favs: [MANY[0].symbol] });
    const change = async (what, act) => {
      let before = [], from = asked.length;
      // true when each near instrument that `before` does not hold has asked, and there is one
      const asking = async () => { const fresh = (await nearSlugs(page)).filter((slug) => !before.includes(slug)); return fresh.length > 0 && fresh.every((slug) => asksOf(asked.slice(from), slug, 'price')); };
      await page.clock.fastForward(2000); // now the timers of all near instruments start together
      await settles(page, asking, true);
      before = await nearSlugs(page);
      from = asked.length;
      await act();
      await page.clock.runFor(200); // the wait of the search
      await settles(page, asking, true);
      await page.clock.runFor(1000);
      await still(page);
      const after = await nearSlugs(page), fresh = after.filter((slug) => !before.includes(slug)), since = asked.slice(from);
      const wrong = since.filter((a) => !after.includes(a.slug));
      expect(!wrong.length, `${what}: far away, but with a request: ${wrong.map((a) => a.slug)}`);
      expect(fresh.length && fresh.length < after.length, `${what}: ${fresh.length} of ${after.length} instruments are new, so this check proves nothing`);
      for (const slug of after) {
        const n = asksOf(since, slug, 'price'), want = Number(fresh.includes(slug));
        expect(n === want, `${what}: ${slug}, which is ${want ? 'new' : 'not new'}, asks ${n} times in the first second`);
      }
    };
    await change('the first letter', () => searchBox(page).fill('z'));
    await change('a cleared search', () => page.getByRole('button', { name: 'Clear search', exact: true }).click());
    await page.getByRole('button', { name: 'metals', exact: true }).click();
    await change('"Show all instruments"', () => page.getByRole('button', { name: 'Show all instruments', exact: true }).click());
  },
  'an instrument that leaves the screen keeps what it shows and asks no more, and one that returns asks at once': async (page) => {
    await page.clock.install();
    let reply;
    const open = (options) => { reply = () => false; return openManyPaused(page, { ...options, reply: (...all) => reply(...all) }); };
    const answers = (n, what, answer) => { reply = (route, a) => a.slug === slugOf(n) && a.what === what && (route.fulfill(answer), true); };
    // keeps the requests of one instrument without an answer
    const hold = (n, what) => { const held = []; reply = (route, a) => a.slug === slugOf(n) && a.what === what && held.push(route); return held; };
    const price = (mid, prevMid = null) => ({ json: { mid, prevMid, time: '2026-11-20T12:15:00Z' } });
    const refusal = (status, code) => ({ status, json: { error: code, code } });
    const seen = (locator) => locator.waitFor({ timeout: SETTLE_CAP_MS });
    const strip = (n) => itemOf(page, n).locator('svg[role=img]');

    for (const size of ['M', 'List']) {
      const asked = await open({ size }), item = itemOf(page, 33), mid = item.getByTitle('Live price'), closed = item.getByText('Market closed', { exact: true });
      const asks = (from) => `${asksOf(asked.slice(from), slugOf(33), 'price')} ${asksOf(asked.slice(from), slugOf(33), 'live')}`;
      const content = () => item.evaluate((el) => el.innerText + (el.querySelector('svg')?.outerHTML ?? ''));
      await put(page, 33);
      await seen(mid.getByText('93.02', { exact: true }));
      if (size === 'M') await seen(strip(33));
      const kept = await content();
      let from = asked.length;
      await put(page, 33, 1000);
      await page.clock.fastForward(60_000);
      await still(page);
      expect(asks(from) === '0 0' && await content() === kept, `${size}: away, it asks for ${asks(from)} prices and candles and shows ${await content()}`);

      let held = hold(33, 'price');
      from = asked.length;
      await put(page, 33);
      const both = size === 'M' ? '1 1' : '1 0';
      expect(await settles(page, () => asks(from), both) === both, `${size}: after 60 seconds it asks for ${asks(from)} prices and candles`);
      expect(await mid.count() === 0 && (size === 'M' || await item.locator('.mid').innerText() === '–'), `${size}: the old price shows before the answer`);
      await held[0].fulfill(price(100, 101)); // above the last shown price and below prevMid
      await seen(mid.getByText('100', { exact: true }));
      expect(/\bbad-t\b/.test(await mid.getAttribute('class')), `${size}: the first colour is ${await mid.getAttribute('class')}`);

      reply = () => false;
      await put(page, 33, 1000);
      await page.clock.fastForward(9000);
      from = asked.length;
      await put(page, 33);
      expect(await settles(page, () => asks(from), '1 0') === '1 0', `${size}: after 9 seconds it asks for ${asks(from)} prices and candles`);
      await seen(mid);

      answers(33, 'price', refusal(502, 'market_closed'));
      await page.clock.fastForward(2000);
      await seen(closed);
      await put(page, 33, 1000);
      await page.clock.fastForward(60_000);
      expect(await closed.count() === 1, `${size}: "Market closed" goes away with the instrument`);
      held = hold(33, 'price');
      await put(page, 33);
      expect(await settles(page, () => held.length, 1) === 1 && await closed.count() === 1 && await mid.count() === 0, `${size}: "Market closed" goes away before the answer`);
      await held[0].fulfill(price(100));
      await seen(mid.getByText('100', { exact: true }));
      expect(await closed.count() === 0, `${size}: "Market closed" stays after a price`);

      held = hold(33, 'price');
      await page.clock.fastForward(2000);
      await settles(page, () => held.length, 1);
      await put(page, 33, 1000);
      await put(page, 33);
      expect(await settles(page, () => held.length, 2) === 2,`${size}: a request that hangs leaves ${held.length} requests, want 2`);
      await held[1].fulfill(price(110));
      await seen(mid.getByText('110', { exact: true }));
      await held[0].fulfill(price(50));
      await still(page);
      expect(await mid.innerText() === '110', `${size}: the late answer replaces the price with ${await mid.innerText()}`);
    }

    const asked = await open();
    const lives = (n, gran = 'M5') => asked.filter((a) => a.slug === slugOf(n) && a.gran === gran).length;
    let held = hold(33, 'live');
    await put(page, 33);
    expect(await settles(page, () => held.length, 1) === 1 && await strip(33).count() === 0, 'the strip shows before the answer');
    await put(page, 33, 1000);
    await held[0].fulfill({ json: fixture['GET /instruments/*/live'] });
    await still(page);
    await put(page, 33);
    await seen(strip(33));
    expect(lives(33) === 1, `candles that arrived while the tile was away: it asks ${lives(33)} times`);

    // the retry after a read that is not ready finds the candles of the request from before the leaving
    held = hold(45, 'live');
    await put(page, 45);
    await settles(page, () => held.length, 1);
    await put(page, 45, 1000);
    await put(page, 45);
    expect(await settles(page, () => held.length, 2) === 2, `a request for candles that hangs leaves ${held.length} requests, want 2`);
    await held[1].fulfill(refusal(503, 'candles_loading'));
    await held[0].fulfill({ json: fixture['GET /instruments/*/live'] });
    await still(page);
    expect(await strip(45).count() === 0, 'the strip shows before the retry');
    await page.clock.fastForward(2000);
    await seen(strip(45));
    expect(lives(45) === 2, `the retry asks again for candles that are there: ${lives(45)} requests`);

    // instrument 57 was never near before
    answers(57, 'live', refusal(503, 'candles_loading'));
    await put(page, 57);
    await settles(page, () => lives(57), 1);
    await put(page, 57, 1000);
    await page.clock.fastForward(10_000);
    await still(page);
    expect(lives(57) === 1, `a first read that is not ready: the tile asks ${lives(57)} times while it is away`);
    reply = () => false;
    await put(page, 57);
    expect(await settles(page, () => lives(57), 2) === 2,`a first read that is not ready: the tile asked ${lives(57)} times after its return`);
    await seen(strip(57));

    const frames = page.getByRole('combobox', { name: 'Candle resolution', exact: true });
    const missing = (n) => itemOf(page, n).getByText(NO_CANDLES('H1'), { exact: true });
    answers(49, 'live', refusal(400, 'no_timeframe'));
    await frames.selectOption('H1');
    await put(page, 49);
    await seen(missing(49));
    await put(page, 49, 1000);
    await page.clock.fastForward(31_000);
    expect(await missing(49).count() === 1, 'a timeframe that the instrument does not have: the text goes away with the tile');
    await put(page, 49);
    expect(lives(49, 'H1') === 1 && await missing(49).count() === 1, `a timeframe that the instrument does not have: the tile asks ${lives(49, 'H1')} times`);
    // this answer arrives after the tile left, and the tile shows it after its return without a second request
    held = hold(5, 'live');
    await put(page, 5);
    await settles(page, () => held.length, 1);
    await put(page, 5, -1000);
    await held[0].fulfill(refusal(400, 'no_timeframe'));
    await still(page);
    await put(page, 5);
    await seen(missing(5));
    expect(lives(5, 'H1') === 1, `a late answer about the timeframe: the tile asks ${lives(5, 'H1')} times`);
    reply = () => false;
    await frames.selectOption('M15');
    await put(page, 49);
    await seen(itemOf(page, 49).getByRole('img', { name: /^M15 candles, last / }));

    let from = asked.length;
    await page.evaluate(() => Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' }));
    await page.clock.fastForward(60_000);
    await still(page);
    expect(asked.length === from, `a hidden tab asks ${asked.length - from} times`);
    await page.evaluate(() => { delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange')); });
    const want = (await nearSlugs(page)).map((slug) => `${slug} price`).sort().join();
    const back = await settles(page, () => asked.slice(from).map((a) => `${a.slug} ${a.what}`).sort().join(), want);
    expect(back === want, `after the return of the tab the requests are ${back}, want ${want}`);

    // the Tab key, from the last instrument on the screen of a phone to the first one that was not near
    await open({ viewport: VIEWPORTS.phone });
    const prices = [];
    reply = (route, a) => a.what === 'price' && prices.push({ route, slug: a.slug });
    const start = await nearSlugs(page), last = (await priceLines(page)).filter((l) => !l.away).at(-1).slug;
    await page.locator(`a[href^="/instruments/${last}"]`).focus();
    const focusedSlug = () => page.evaluate(() => { window.kept = document.activeElement; return window.kept.closest('a')?.pathname.split('/').pop(); });
    let slug = last;
    for (let i = 0; i < 12 && start.includes(slug); i++) { await page.keyboard.press(TAB); slug = await focusedSlug(); }
    expect(slug && !start.includes(slug), `the Tab key reaches ${slug}, which was near at the start`);
    const asking = await settles(page, () => prices.some((p) => p.slug === slug), true);
    expect((await priceLines(page)).find((l) => l.slug === slug).away === 0, `${slug} has the focus and is not on the screen`);
    expect(asking,`${slug} has the focus and does not ask`);
    await Promise.all(prices.map((p) => p.route.fulfill(price(93.02))));
    await seen(page.locator(`a[href^="/instruments/${slug}"]`).getByTitle('Live price'));
    expect(await page.evaluate(() => document.activeElement === window.kept), `${slug} loses the focus with its answer`);
  },
  'a trade of an Alpaca instrument that is older than 15 minutes and the last price of its closed market are grey with their weekday and time, and an old OANDA price is not': async (page) => {
    const local = (at, format) => page.evaluate(([t, f]) => new Date(t).toLocaleString('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', ...f }), [at, format]);
    let at, closed = false;
    const priceAt = (time) => { at = new Date(time).toISOString(); };
    const priced = () => page.route(/\/api\/v1\/instruments\/[^/]+\/price$/, (route) => route.fulfill(closed ? closedMarket({ mid: 1328.21, time: at }) : { json: { mid: 1328.21, prevMid: 1300, spread: 4.79, time: at } }));

    const state = deskState(), name = 'Alphabet Inc. Class A (GOOGL, Alpaca, one exchange)';
    state['/desk'] = { instruments: [deskRow('ALP/GOOGL', name, 'stocks'), ...DESK_ROWS].map((r) => ({ ...r, lastSignal: undefined, lastSignalAt: undefined })) };
    // no late answer about a bot or a position moves an instrument
    state['/settings'].settings.bot.bots = {};
    state['/health'].bots = [];
    state['/positions'].positions = [];
    state['/portfolio'].portfolio.positions = [];
    await stubDesk(page, state);
    await priced();
    const looks = [...['', ...LOOKS.design].map((design) => [design, VIEWPORTS.phone]), ['', LANDSCAPE['a landscape phone']], ['', VIEWPORTS.desktop]];
    for (const [design, viewport] of looks) for (const size of ['S', 'List']) {
      const what = `${design || 'standard'}, ${size} at ${viewport.width} px`;
      priceAt(Date.now() - 14 * 60_000);
      await page.setViewportSize(viewport);
      const script = await page.addInitScript((stored) => Object.assign(localStorage, stored), { 'ms-desk-active': 'off', 'ms-desk-size': size, 'ms-design': design });
      await page.goto(BASE + '/', { waitUntil: 'load' });
      await script.dispose();
      const item = page.locator('.tile, .lines li').filter({ hasText: name }), price = item.locator('.price, .line .mid');
      const box = () => item.evaluate((el) => [el, ...el.querySelectorAll('h3, .line > strong, .live, .symbol, .signal')].map((e) => { const { x, y, width, height } = e.getBoundingClientRect(); return [x, y + scrollY, width, height].map(Math.round); }).join(' '));
      await item.getByTitle(`Live price, ${await local(at, { month: 'short', day: 'numeric' })}`, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await price.innerText() === '1328.21' && /\bgood-t\b/.test(await price.getAttribute('class')), `${what}: after 14 minutes the price is ${await price.innerText()}`);
      const before = await box();
      for (const minutes of [16, 24 * 60, 5]) {
        closed = minutes === 5;
        priceAt(Date.now() - minutes * 60_000);
        await price.getByText(await local(at, { weekday: 'short' }), { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        const look = await price.evaluate((el) => {
          const probe = el.parentElement.appendChild(document.createElement('span'));
          probe.className = 'muted';
          const grey = getComputedStyle(probe).color;
          probe.remove();
          const box = (e) => e.getBoundingClientRect(), text = document.createRange(), row = el.closest('.live, .line');
          text.selectNodeContents(el);
          if (el.querySelector('.sr-only')) text.setEndBefore(el.lastChild); // nobody sees this text
          const symbol = document.createRange();
          symbol.selectNodeContents(row.querySelector('.symbol') ?? row.firstElementChild);
          const [a, b, r] = [text, symbol, row].map(box);
          return { grey: [el, el.querySelector('span')].every((e) => getComputedStyle(e).color === grey), title: el.title,
            fits: a.right <= r.right + 1 && a.left >= r.left && (a.left >= b.right || a.top >= b.bottom || a.bottom <= b.top) && document.documentElement.scrollWidth <= innerWidth, a, b, r };
        });
        const title = closed ? `Market closed, last price, ${await local(at, { month: 'short', day: 'numeric' })}` : '';
        expect(look.grey && look.title === title && look.fits, `${what}: after ${minutes} minutes the price looks like ${JSON.stringify(look)}`);
        expect(await box() === before, `${what}: after ${minutes} minutes the content moves from ${before} to ${await box()}`);
      }
      closed = false;
      await item.getByTitle(/^Live price, /).waitFor({ timeout: SETTLE_CAP_MS });
      priceAt(Date.now() - 24 * 60 * 60_000);
      const euro = page.locator('.tile, .lines li').filter({ hasText: 'EUR/USD' });
      await euro.scrollIntoViewIfNeeded();
      await euro.getByTitle(/^Live price, /).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await euro.locator('.price, .line .mid').innerText() === '1328.21', `${what}: an old OANDA price shows ${await euro.locator('.price, .line .mid').innerText()}`);
    }

    // the page compares with the time of its live answer, not with the clock of the browser
    const answered = Date.parse(fixture['GET /instruments/*/live'].fetchedAt);
    for (const symbol of ['ALP/GOOGL', 'SMOKE/TEST']) {
      await page.unrouteAll();
      await stubInstrument(page, { symbol });
      await priced();
      priceAt(answered - 14 * 60_000);
      await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
      const label = page.locator('.chart-aside');
      await label.getByText(/^live · updated .* · spread 4\.79$/).waitFor({ timeout: SETTLE_CAP_MS });
      for (const minutes of [16, 24 * 60]) {
        priceAt(answered - minutes * 60_000);
        const old = `last trade ${await local(at, { weekday: 'short' })} · spread 4.79`;
        if (symbol === 'ALP/GOOGL') await label.getByText(old, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        else {
          await page.waitForResponse(/\/instruments\/smoke-test\/price$/);
          await still(page);
          expect(/^live · updated /.test(await label.innerText()), `an old OANDA price changes the text to ${await label.innerText()}`);
        }
      }
    }
    // SMOKE/TEST is still open with recent candles, and now its prices are off
    await page.route(/\/api\/v1\/instruments\/smoke-test\/price$/, (route) => route.fulfill({ status: 503, json: { error: OANDA_OFF, code: 'prices_off' } }));
    await page.locator('.chart-aside').getByText(/^last candle /).waitFor({ timeout: SETTLE_CAP_MS });
  },
});

// The Desk "Split" with the 18 instruments of OANDA, the four funds and 42 stocks. Without more data, nothing needs the operator.
const quiet = (symbol, name, market) => ({ ...deskRow(symbol, name, market), lastSignal: undefined, lastSignalAt: undefined, trades: 0, wins: 0, realized: 0 });
const alpaca = (ticker, name, market) => quiet(`ALP/${ticker}`, `${name} (${ticker}, Alpaca, one exchange)`, market);
const SPLIT_ROWS = [
  ...Object.entries(JSON.parse(readFileSync(join(here, '../../../config/candle-symbols.json'), 'utf8')).markets).flatMap(([market, list]) => list.map((r) => quiet(r.symbol, r.name, market))),
  ...[['SPY', 'S&P 500'], ['QQQ', 'Nasdaq 100'], ['GLD', 'Gold'], ['USO', 'Oil']].map(([ticker, name]) => alpaca(ticker, `${name} fund`, 'funds')),
  alpaca('AAPL', 'Apple Inc. Common Stock', 'stocks'), ...Array.from({ length: 41 }, (_, i) => alpaca(`S${10 + i}`, `Company ${10 + i} Inc.`, 'stocks')),
];
const minutesAgo = (n) => new Date(Date.now() - n * 60_000).toISOString();
const closedMarket = (last) => ({ status: 502, json: { error: 'the market is closed', code: 'market_closed', last } });
const splitState = (more = {}) => ({
  ...deskState(), '/desk': { instruments: SPLIT_ROWS.map((r) => ({ ...r, ...more[r.symbol] })) }, '/settings': { revision: 1, settings: { bot: { bots: {} } } },
  '/health': { ok: true, mode: 'shadow', degraded: [], halted: false, bots: [] }, '/positions': { positions: [] }, '/portfolio': { portfolio: { equity: 10020.5, positions: [] } },
});
// as many bars as the api sends, the last one still open; each answer needs new ones, because a price moves the last bar only until its end
const openBars = () => Array.from({ length: 480 }, (_, i) => ({ time: minutesAgo((479 - i) * 5), open: 93, high: 93.5, low: 92.5, close: i % 2 ? 93.2 : 92.8, volume: 1, complete: i < 479 }));
// opens it and returns the list of the requests for a price, which grows, and in `live` those for candles; `price` and `live` change the answer for a slug,
// and an answer waits for the promise that `hold` gives for 'price' or 'live'
const openSplit = async (page, state, { viewport = VIEWPORTS.desktop, favs = [], price = () => ({}), live = () => ({}), hold = () => {} } = {}) => {
  const asked = Object.assign([], { live: [] });
  await stubDesk(page, state);
  await page.route(/\/instruments\/[^/]+\/(?:price$|live\?)/, async (route) => {
    const [slug, what] = new URL(route.request().url()).pathname.split('/').slice(-2);
    if (what === 'price') asked.push(slug); else asked.live.push(slug);
    await hold(what);
    return route.fulfill(what === 'price' ? { json: { mid: 93.02, prevMid: 93, time: new Date().toISOString() }, ...price(slug) } : { json: { ...fixture['GET /instruments/*/live'], candles: openBars() }, ...live(slug) });
  });
  await page.addInitScript((list) => { for (const [key, value] of [['ms-desk', 'split'], ['ms-desk-favs', list]]) if (!localStorage.getItem(key)) localStorage.setItem(key, value); }, JSON.stringify(favs));
  await page.setViewportSize(viewport);
  await page.goto(BASE + '/', { waitUntil: 'load' });
  await page.locator('.split-desk').waitFor({ timeout: SETTLE_CAP_MS });
  return asked;
};
const splitNames = (page) => page.locator('.split-name').allTextContents();
const ITEM = ':is(.split-row, .wall .tile)'; // the line or the tile of an instrument
const splitRow = (page, name) => page.locator(ITEM).filter({ has: page.getByText(name, { exact: true }) });
const splitHeads = (page) => page.locator('.split-list h3').allInnerTexts();
const seesText = (scope, text) => scope.getByText(text, { exact: true }).filter({ visible: true }).first().waitFor({ timeout: SETTLE_CAP_MS });
// each request that the page sent before is in the lists, and the page shows its answer, because the requests and the answers keep their order
const drained = async (page) => {
  await still(page);
  await page.evaluate(() => fetch('/api/v1/health').then((r) => r.text()));
  await still(page);
};
// each row on the screen has the answer for its price
const priced = async (page) => {
  await still(page, 50); // a row that comes near first drops its old price, and the next line waits for the answer
  await page.waitForFunction(() => [...document.querySelectorAll('.split-price')].every((el) => { const { top, bottom } = el.getBoundingClientRect(); return bottom < 0 || top > innerHeight || el.textContent !== '–'; }), null, { timeout: SETTLE_CAP_MS });
};
const mineBox = (page) => page.getByRole('checkbox', { name: 'Mine', exact: true });
// also on a narrow page, which hides the buttons of the categories
const showCategory = (page, id) => page.locator(`.split-views [value=${id}]`).evaluate((el) => el.click());
const CALM = 'Nothing needs you.', CHECKING = 'Checking positions, faults and bots.';
const paper = (instrument) => ({ id: 1, instrument, side: 'long', unrealized: 5 });
const SPLIT_SIZES = [VIEWPORTS.phone, LANDSCAPE['a landscape phone'], { width: 1024, height: 768 }, VIEWPORTS.desktop, { width: 1728, height: 1000 }];
const REVIEW_SIZES = SPLIT_SIZES.filter(({ width }) => width !== 1024);
const OANDA_OFF = 'OANDA is switched off. Switch it on in Settings, tab Providers'; // the text of the api, without the full stop of MiniCandles
// an event stream that opens at once; the check sends its events through window.stream
const replaceStream = (page) => page.addInitScript(() => { window.EventSource = class extends EventTarget { constructor() { super(); window.stream = this; setTimeout(() => this.onopen?.(), 0); } close() {} }; });
const storeView = (page, view) => page.addInitScript((id) => localStorage.setItem('ms-desk-view', id), view);

const isTiles = (view) => view.endsWith('tiles');
// the texts of an agent position that needs attention and of a paper position in each view
const attentionText = (view) => (view === 'small-tiles' ? 'Agent needs attention' : 'Agent position needs attention: open it'), paperText = (view) => (view === 'big-tiles' ? 'long +5.00' : 'Paper long +5.00');
const FIVE_READS = 'the Desk "Split" says that nothing needs the operator only after five good reads, and keeps the known price faults after a failed read of the health';
// what each view of the list shows; each check runs once in each view, and the one of the five reads only in "Rows" and "Slim", because its text stands above the list of each view
const LIST_CHECKS = {
  'the Desk "Split" shows each of 64 instruments once by importance, and each category and "Mine" show their number and exactly their instruments': async (page, view) => {
    const state = splitState({ 'EUR/USD': { lastSignal: 'buy', lastSignalAt: minutesAgo(59) }, 'GBP/USD': { lastSignal: 'sell', lastSignalAt: minutesAgo(61) }, 'ALP/AAPL': { agents: [deskAgent('a', 'Agent', 'M5')] } });
    state['/portfolio'].portfolio.positions = [paper('XAU/USD')];
    state['/positions'].positions = [agentPosition(7, 'XAG/USD', 'open', true)];
    state['/health'].bots = [{ combo: 'BTC/USD|M15', pause: { id: 1, reason: 'loss' } }];
    state['/settings'].settings.bot.bots = { 'BTC/USD|M15': { enabled: true }, 'NAS100/USD|M5': { enabled: true } };
    await openSplit(page, state, { favs: ['DE30/EUR'] });
    await seesText(page, 'Bot paused · M15');
    await seesText(page, attentionText(view));
    await seesText(page, paperText(view));
    await seesText(page, 'Bot on · M5'); // the settings are read on their own, and they decide which instruments are "Your other instruments"
    const heads = (await splitHeads(page)).join('|');
    expect(heads === 'Needs you 3|New signals, last hour 1|Your other instruments 3|Commodities 4, 2 above|Indices 6, 2 above|Currencies 2, 1 above|Funds 4|US stocks 41, 1 above', `the headings are ${heads}`);
    expect(await colorOf(page.getByRole('heading', { name: 'Needs you 3', exact: true })) === (await colorVars(page)).warn && await page.getByRole('button', { name: '3 need you', exact: true }).count() === 0, 'the heading "Needs you" has no warning colour, or its counter shows twice');
    const names = await splitNames(page), links = await page.locator(`${ITEM} > a:not(.attention)`).evaluateAll((els) => els.map((el) => el.pathname));
    expect(names.length === 64 && new Set(names).size === 64 && new Set(links).size === 64, `${names.length} rows with ${new Set(names).size} names and ${new Set(links).size} addresses`);
    const top = ['Gold, XAU/USD', 'Silver, XAG/USD', 'Bitcoin, BTC/USD', 'Euro, EUR/USD', 'DAX 40, DE30/EUR', 'Nasdaq 100, NAS100/USD', 'AAPL, Apple'];
    expect(names.slice(0, 7).join('|') === top.join('|'), `the first rows are ${names.slice(0, 7)}`);
    const full = await splitRow(page, 'AAPL').locator('a').getAttribute('title');
    expect(full === `Apple Inc. Common Stock (AAPL, Alpaca, one exchange)${view === 'small-tiles' ? '\nAgents: Agent, M5' : ''}`, `the title is ${full}`);

    const has = { 'All instruments': 64, Commodities: 6, Oil: 2, Gas: 1, Metals: 3, Indices: 8, US: 3, Europe: 3, Asia: 2, Currencies: 3, Crypto: 1, Funds: 4, 'US stocks': 42 };
    const own = { 'All instruments': 6, Commodities: 2, Metals: 2, Indices: 2, US: 1, Europe: 1, Crypto: 1, 'US stocks': 1 };
    const title = page.locator('.split-title h2'), entries = page.getByRole('group', { name: 'Market', exact: true }).getByRole('button'), select = page.getByRole('combobox', { name: 'Category', exact: true });
    for (const mine of [false, true]) {
      await page.setViewportSize(VIEWPORTS.desktop);
      await mineBox(page).setChecked(mine);
      const want = Object.keys(has).map((name) => `${name} ${(mine ? own : has)[name] ?? 0}`);
      const got = await entries.evaluateAll((els) => els.map((el) => `${el.firstChild.firstChild.textContent} ${el.lastChild.textContent}`));
      expect(got.join() === want.join(), `the categories are ${got}`);
      const options = (await page.locator('.category option').allTextContents()).map((t) => t.trim().replace(/[()]/g, ''));
      expect(options.join() === want.join(), `the select has ${options}`);
      for (const [i, name] of Object.keys(has).entries()) {
        if (i % 2) await page.setViewportSize(VIEWPORTS.phone); else await page.setViewportSize(VIEWPORTS.desktop);
        if (i % 2) await select.selectOption({ index: i }); else await entries.nth(i).click();
        const shown = await splitNames(page), count = (mine ? own : has)[name] ?? 0;
        expect(shown.length === count && new Set(shown).size === count, `${name}, mine ${mine}: ${shown.length} rows`);
        expect(await title.textContent() === `${name}${mine ? ', only mine' : ''}` && await mineBox(page).isChecked() === mine, `the title is ${await title.textContent()}`);
        if (i && !mine) expect(shown.every((n) => names.includes(n)) && !(await splitHeads(page)).length, `${name} shows a heading`);
        if (name === 'Metals') expect(shown.slice(0, 2).join('|') === top.slice(0, 2).join('|'), `the metals are ${shown}`);
      }
    }
    await page.setViewportSize(VIEWPORTS.phone);
    await select.selectOption('crypto');
    await page.getByRole('button', { name: '3 need you', exact: true }).press('Enter');
    expect(await title.textContent() === 'All instruments' && !await mineBox(page).isChecked() && (await splitNames(page)).length === 64, 'the counter does not open all instruments');
    expect(await mineBox(page).evaluate((el) => el === document.activeElement), 'the counter goes away and loses the focus');
  },
  [FIVE_READS]: async (page) => {
    const state = splitState(), notice = page.locator('.split-notice');
    const says = async (want, when) => {
      await page.waitForFunction((text) => document.querySelector('.split-notice')?.textContent === text, want, { timeout: SETTLE_CAP_MS }).catch(async () => { throw new Error(`${when}: the text is "${await notice.allTextContents()}"`); });
    };
    const counted = async () => /\d/.test((await page.locator('.split-views, .category').allTextContents()).join());
    const PARTS = { '/desk': 'Instruments', '/health': 'System status, bots', '/portfolio': 'Positions', '/positions': 'Positions', '/settings': 'Bots' };
    await page.clock.install();
    await replaceStream(page);
    await openSplit(page, state);
    await says(CALM, 'five good reads');
    for (const [path, part] of Object.entries(PARTS)) {
      state.hang = path;
      await page.reload({ waitUntil: 'load' });
      await says(CHECKING, `${path} does not answer`);
      await page.waitForTimeout(500);
      await says(CHECKING, `${path} still does not answer`);
      expect(path !== '/desk' || !await counted(), 'a category has a number before the first answer');
      state.hang = false;
      const good = state[path];
      delete state[path];
      await page.reload({ waitUntil: 'load' });
      await says(`${part} could not be read. This list can be incomplete.`, `${path} fails at first`);
      expect(path !== '/desk' || !await counted(), 'a category has a number after a failed first read');
      state[path] = good;
      await page.clock.fastForward(60_000);
      await says(CALM, `${path} answers again`);
      delete state[path];
      await page.clock.fastForward(60_000);
      await says(`${part} could not be read. This list can be incomplete.`, `${path} fails later`);
      state[path] = good;
    }
    state['/health'].degraded = [DESK_FAULT('feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5')];
    await page.clock.fastForward(60_000);
    const gold = splitRow(page, 'Gold').getByText('Price data stopped', { exact: true });
    await gold.waitFor({ timeout: SETTLE_CAP_MS });
    await says('', 'a fault');
    delete state['/health'];
    await page.clock.fastForward(60_000);
    await says('System status, bots could not be read. This list can be incomplete.', 'the health fails with a known fault');
    expect(await gold.count() === 1 && (await splitHeads(page))[0] === 'Needs you 1', 'a failed read removes the fault');

    state['/health'] = splitState()['/health'];
    await page.clock.fastForward(60_000);
    await says(CALM, 'the fault is over');
    state.down = true;
    await page.evaluate(() => window.stream.onerror());
    await page.clock.fastForward(6000);
    await page.locator('.split-top').getByText('No connection to the server.').waitFor({ timeout: SETTLE_CAP_MS });
    await says('', 'the connection is lost');
    // a new connection forgets the failed reads and the good ones, so each of the five holds the text back
    for (const path of Object.keys(PARTS)) {
      Object.assign(state, { down: false, hang: path });
      await page.evaluate(() => window.stream.onopen());
      await says(CHECKING, `connected again, ${path} does not answer`);
      await page.clock.fastForward(1000); // the open reads again after 250 ms
      await page.waitForTimeout(500);
      await says(CHECKING, `connected again, ${path} still does not answer`);
      state.hang = false;
      await page.clock.fastForward(60_000);
      await says(CALM, `connected again, ${path} answers`);
      state.down = true;
      await page.evaluate(() => window.stream.onerror());
      await page.clock.fastForward(6000);
      await says('', 'the connection is lost again');
    }
  },
  'the Desk "Split" shows a position without its instrument, and more than three stopped prices as one line': async (page, view) => {
    const state = splitState(), stocks = SPLIT_ROWS.slice(-18);
    state['/portfolio'].portfolio.positions = [paper('XPD/USD')];
    state['/positions'].positions = [agentPosition(12, 'XCU/USD', 'open', true)];
    const good = state['/desk'];
    for (const [desk, viewport] of [[good, VIEWPORTS.desktop], [good, VIEWPORTS.phone], [undefined, VIEWPORTS.phone]]) { // the last one fails
      state['/desk'] = desk;
      await openSplit(page, state, { viewport });
      await page.getByText('Needs you 2', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      const lines = page.locator('.split-row > a:first-child'), links = await lines.evaluateAll((els) => els.map((el) => `${el.textContent} ${el.pathname}`));
      expect(links.join('|') === 'XPD/USDPaper long +5.00 /portfolio|XCU/USDAgent position needs attention: open it /positions/12', `the lines are ${links}`);
      const heights = await lines.evaluateAll((els) => els.map((el) => { const text = document.createRange(); text.selectNodeContents(el.lastChild); return text.getBoundingClientRect().height; }));
      expect(heights.every((h) => h < 30), `${viewport.width} px: the texts are ${heights} px high, so one of them wraps`);
      await page.unrouteAll();
    }

    state['/desk'] = good;
    state['/portfolio'].portfolio.positions = [paper('XAU/USD')];
    state['/positions'].positions = [];
    state['/health'].bots = [{ combo: 'BTC/USD|M15', pause: { id: 1, reason: 'loss' } }];
    state['/health'].degraded = [DESK_FAULT('feed_age', `stored candles are more than 3 bars behind for ${stocks.map((r) => `${r.symbol}|M5`).join(', ')}`)];
    await openSplit(page, state);
    await page.getByText('Needs you 3', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const needs = await page.getByRole('region', { name: 'Needs you', exact: true }).getByRole('listitem').allInnerTexts();
    // the line has no tile, so it stands above the tiles
    const line = 'Price data stopped for 18 instruments', order = isTiles(view) ? [line, 'Gold', 'Bitcoin'] : ['Gold', line, 'Bitcoin'];
    expect(needs.length === 3 && needs.every((text, i) => (order[i] === line ? text === line : text.includes(order[i]))), `the entries are ${JSON.stringify(needs)}`);
    await seesText(page, '3 need you');
    const others = isTiles(view) ? page.locator('.split-list > .wall') : page.getByRole('region', { name: 'US stocks', exact: true });
    expect(await others.getByText('Price data stopped', { exact: true }).count() === 18, 'a stopped stock has no mark');
  },
  'the Desk "Split" has each part of the Desk at three sizes, no layout fault, and a form that follows the width of the page': async (page, view) => {
    await page.clock.install();
    const state = splitState({ 'NAS100/USD': { agents: [...THREE_AGENTS, deskAgent('off', 'Old', 'H1', false)], lastSignal: 'sell', lastSignalAt: minutesAgo(180), trades: 4, wins: 1, realized: -10 } });
    state['/portfolio'].portfolio.positions = [paper('XAU/USD')];
    state['/positions'].positions = [agentPosition(7, 'BTC/USD', 'open', true)];
    state['/health'].bots = [{ combo: 'BTC/USD|M15', pause: { id: 1, reason: 'loss' } }];
    state['/settings'].settings.bot.bots = { 'BTC/USD|M15': { enabled: true }, 'NAS100/USD|M5': { enabled: true }, 'NAS100/USD|H1': { enabled: true } };
    state['/swing-trades'].trades = [{ instrument: 'SPX500/USD', entryTime: '2026-12-29T21:00:00Z', entryPrice: 100, price: 101 }];
    await openSplit(page, state, { favs: ['DE30/EUR'] });
    const bitcoin = splitRow(page, 'Bitcoin');
    const parts = async (bots) => {
      const last = { 'small-tiles': [], 'big-tiles': ['▼ Sell', '−10.00 · 1/4 won', 'Index agent for the midday hours, H1', 'Old, H1, off'] }[view] ?? ['▼ Sell', '3 agents'];
      for (const text of ['Paper trading only', 'Equity 10,020.50', paperText(view), ...bots, ...last, 'Swing trades', '+1.0%', attentionText(view)]) {
        const found = page.locator('main').getByText(text, { exact: true }).filter({ visible: true });
        await found.first().waitFor({ timeout: SETTLE_CAP_MS });
      }
      expect((await page.locator('.realized').innerText()).endsWith('1 of 4 trades won') && /^Updated \d\d:\d\d/.test(await page.locator('.split-account').getByText('Updated').innerText()), 'the result or the time of the last read is missing');
      expect(await bitcoin.locator('a').first().getAttribute('href') === '/instruments/btc-usd?granularity=M15', 'the link of the paused bot loses its timeframe');
      expect(await page.locator(`${ITEM} .fav`).count() === 64 && await page.getByRole('button', { name: 'Remove DAX 40 from favourites', exact: true }).isVisible(), 'a star is missing');
    };
    for (const viewport of [VIEWPORTS.desktop, LANDSCAPE['a landscape phone'], VIEWPORTS.phone]) {
      await page.setViewportSize(viewport);
      await seesText(page.locator('.split-account'), HEALTHY);
      await parts(['Bot on · M5 H1', 'Bot paused · M15']);
      const [account, last] = [await page.locator('.split-account').boundingBox(), await page.locator(ITEM).last().boundingBox()];
      expect((account.y > last.y) === (viewport.height === 340), `${viewport.width} px: the account is at ${account.y} px, the last row at ${last.y} px`);
    }
    delete state['/health'];
    await page.clock.fastForward(60_000);
    await parts(['Bot state unknown · M5 H1', 'Bot state unknown · M15']);
    const fault = await page.locator('.split-top .msg').boundingBox();
    expect(fault.y + fault.height <= (await page.locator('.split-account').boundingBox()).y, 'the fault stands below the account');
    const faults = await measureLayout(page, SPLIT_SIZES);
    expect(!faults.length, faults.join('; '));
    await page.setViewportSize({ width: 740, height: 900 }); // the facts have the least room beside the name
    const wide = await page.locator('.split-facts').evaluateAll((els) => els.filter((el) => el.scrollWidth > el.clientWidth).map((el) => el.textContent));
    expect(!wide.length, `these facts reach the price: ${wide}`);

    // the form without and with the copilot beside the page; in a tile and in the phone form the chart or, without one, the facts stand below the name
    const form = async () => `${await page.locator('.split-views').isVisible() ? 'categories' : 'select'}, ${await bitcoin.evaluate((el) => ((el.querySelector('.split-chart') ?? el.querySelector('.split-facts')).getBoundingClientRect().top >= el.querySelector('.split-name').getBoundingClientRect().bottom ? 'two lines' : 'one line'))}`;
    for (const [open, want] of [[false, ['select, two lines', 'select, one line', 'select, one line', 'categories, one line', 'categories, one line']], [true, [, , 'select, two lines', 'select, one line', 'categories, one line']]]) {
      if (open) await openCopilot(page);
      for (const [i, viewport] of SPLIT_SIZES.entries()) {
        if (!want[i]) continue; // there the copilot covers the page
        await page.setViewportSize(viewport);
        expect(await form() === (isTiles(view) ? want[i].replace('one line', 'two lines') : want[i]), `${viewport.width} px, copilot ${open}: ${await form()}`);
        const low = await page.evaluate(lowControls), rows = await page.locator(ITEM).evaluateAll((els) => Math.min(...els.map((el) => el.getBoundingClientRect().height)));
        const wide = await page.locator('.page').evaluate((el) => el.clientWidth >= 900);
        expect(!low.length && rows >= (view === 'slim' && wide ? 28 : 44), `${viewport.width} px: low controls ${low}, the lowest row has ${rows} px`);
      }
    }
  },
  'the Desk "Split" shows an old OANDA price, an old Alpaca trade and the last price of a closed fund in grey with their time, until the fund opens': async (page, view) => {
    await page.clock.setFixedTime(new Date()); // so no price becomes old during the check
    const times = { 'xau-usd': minutesAgo(14), 'xag-usd': minutesAgo(16), 'xpt-usd': null, 'alp-gld': minutesAgo(16), 'alp-aapl': minutesAgo(14), 'alp-qqq': minutesAgo(5) };
    let open = false;
    await openSplit(page, splitState(), { viewport: { width: 1440, height: 5000 }, price: (slug) => (slug === 'alp-spy' ? closedMarket() : slug === 'alp-qqq' ? (open ? { json: { mid: 97, prevMid: 96, time: new Date().toISOString() } } : closedMarket({ mid: 336.95, time: times[slug] })) : slug === 'alp-uso' ? { status: 502, json: { error: 'down' } }
      : slug in times ? { json: { mid: 93.02, prevMid: 93, time: times[slug] } } : {}) });
    const local = (slug, format) => page.evaluate(([t, f]) => new Date(t).toLocaleString('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', ...f }), [times[slug], format]);
    const shown = await local('xag-usd', { weekday: 'short' }), traded = await local('alp-gld', { weekday: 'short' }), ended = await local('alp-qqq', { weekday: 'short' }), title = async (slug, what = 'Live price') => `${what}, ${await local(slug, { month: 'short', day: 'numeric' })}`;
    for (const [name, text, grey, tip] of [['Gold', '93.02', false, await title('xau-usd')], ['Silver', `93.02 ${shown}`, true, ''], ['Platinum', '93.02', false, 'Live price'], ['GLD', `93.02 ${traded}`, true, ''],
      ['AAPL', '93.02', false, await title('alp-aapl')], ['QQQ', `336.95 ${ended} Market closed`, true, await title('alp-qqq', 'Market closed, last price')], ['SPY', 'Market closed', true, ''], ['USO', '–', true, '']]) {
      const price = splitRow(page, name).locator('.split-price');
      await price.getByText(text.split(' ')[0]).first().waitFor({ timeout: SETTLE_CAP_MS });
      const got = (await price.innerText()).replace(/\s+/g, ' ');
      expect(got === text && (await colorOf(price) === (await colorVars(page)).muted) === grey && await price.evaluate((el) => el.title) === tip, `${name} shows "${got}" in ${await colorOf(price)}`);
    }
    const fund = splitRow(page, 'QQQ'), price = fund.locator('.split-price'), size = (locator) => locator.evaluate((el) => getComputedStyle(el).fontSize);
    const sizes = [await size(splitRow(page, 'SPY').locator('.split-price')), await size(price.locator('.small'))];
    expect(sizes[0] === sizes[1], `"Market closed" has ${sizes[0]}, the time of a price has ${sizes[1]}`);
    const last = async (close) => { if (BARS[view]) await fund.getByRole('img', { name: new RegExp(` to ${close}$`) }).waitFor({ timeout: SETTLE_CAP_MS }); };
    await last(93.2); // the close of the last bar of the api
    if (view === 'small-tiles') {
      await page.setViewportSize(VIEWPORTS.phone);
      await fund.scrollIntoViewIfNeeded();
      await price.locator('.small').waitFor({ timeout: SETTLE_CAP_MS });
      const { height } = await price.boundingBox(), faults = await page.evaluate(rowFaults);
      expect(height <= 20 && !faults.length, `at 390 px the last price is ${height} px high: ${faults}`);
    }
    open = true;
    await price.getByText('97', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await price.innerText() === '97' && /\bsplit-price(?: price)?$/.test(await price.getAttribute('class')), `after the market opens the price is "${await price.innerText()}"`);
    await last(97);
  },
  'no row, tile, chart or name of the Desk "Split" changes its size or its place in the row when its candles and its price arrive, also after a scroll down and back': async (page, view) => {
    const old = (mid) => ({ json: { mid, prevMid: 1, time: minutesAgo(600) } });
    // a live price, an old one beside many facts and beside one, the last one of a closed market, none, and one of eight digits, which may take more room
    const ANSWERS = { 'EUR/USD': {}, 'XAU/USD': old(4193.55), 'XAG/USD': old(48.215), 'ALP/QQQ': closedMarket({ mid: 336.95, time: minutesAgo(600) }), 'ALP/SPY': closedMarket(), 'BTC/USD': old(123456.78) }, LONG = 'BTC/USD';
    const price = (slug) => Object.entries(ANSWERS).find(([symbol]) => symbol.toLowerCase().replace('/', '-') === slug)?.[1] ?? {};
    // the size of each row or tile and the place and the size of its parts, before all its name; the last part is the spinner or the drawn candles
    const boxes = () => page.evaluate((item) => Object.fromEntries([...document.querySelectorAll(`${item}:has(> .fav)`)].map((el) => {
      const cell = el.getBoundingClientRect();
      return [el.querySelector('.fav').dataset.fav, ['.split-name', '.split-facts', '.split-chart', '.split-chart > *'].map((part) => el.querySelector(part)?.getBoundingClientRect()).flatMap((r) => (r?.width ? [r.left - cell.left, r.top - cell.top, r.width, r.height] : [])).concat(cell.width, cell.height)];
    })), ITEM);
    for (const viewport of [VIEWPORTS.phone, LANDSCAPE['a landscape phone'], VIEWPORTS.desktop]) {
      const gates = {}, close = (what) => { gates[what] = Promise.withResolvers(); };
      for (const what of ['price', 'live']) close(what);
      await page.clock.setFixedTime(new Date()); // so the age of a signal keeps its width
      await openSplit(page, fullState(), { viewport, favs: Object.keys(ANSWERS), price, hold: (what) => gates[what].promise });
      for (const text of ['Price data stopped', 'Bot paused · M15', 'Bot on · M5', paperText(view), attentionText(view)]) await seesText(page, text);
      const start = await boxes();
      const bare = await page.locator(`${ITEM}:has(> .fav):not(:has(.split-chart .mini-spin))`).count();
      expect(!BARS[view] || !bare, `${viewport.width} px: ${bare} rows or tiles have no spinner`);
      // the tiles of one line share their height, so the time of the long price can also make its neighbours higher
      const beside = await page.locator('.wall .tile > .fav').evaluateAll((stars, long) => {
        const top = (star) => Math.round(star.parentElement.getBoundingClientRect().top), own = stars.find((star) => star.dataset.fav === long);
        return stars.filter((star) => top(star) === top(own)).map((star) => star.dataset.fav);
      }, LONG);
      let unknown = Object.keys(ANSWERS);
      for (const when of ['the load', 'the way back']) {
        // the candles come first, and then the price of each instrument
        gates.live.resolve();
        for (const open of [false, true]) {
          if (open) gates.price.resolve();
          for (const symbol of Object.keys(ANSWERS)) {
            const row = page.locator(ITEM).filter({ has: page.locator(`[data-fav="${symbol}"]`) });
            await row.evaluate((el) => el.scrollIntoView({ block: 'center' }));
            if (BARS[view]) await row.getByRole('img').waitFor({ timeout: SETTLE_CAP_MS });
            // a row that comes back drops its old price first; a price that stays fails below
            if (!open && unknown.includes(symbol)) await row.locator('.split-price').filter({ hasText: /^–$/ }).waitFor({ timeout: SETTLE_CAP_MS }).catch(() => {});
            if (open) await priced(page); else await still(page, 50);
            const text = await row.locator('.split-price').innerText(), now = await boxes(), at = `${viewport.width} px, ${when}, ${symbol} "${text}"`;
            expect(open ? text !== '–' : text === '–' || !unknown.includes(symbol), `${at}: the price is ${open ? 'missing' : 'there too early'}`);
            const higher = now[LONG].at(-1) > start[LONG].at(-1) + 0.5;
            const moved = Object.keys(start).filter((s) => !(open && (s === LONG || (higher && beside.includes(s)))) && start[s].some((n, i) => Math.abs(n - now[s][i]) > 0.5));
            expect(!moved.length, `${at}: ${moved.slice(0, 3).map((s) => `${s} from ${start[s].map(Math.round)} to ${now[s].map(Math.round)}`).join('; ')}`);
            const faults = await page.evaluate(rowFaults);
            expect(!faults.length, `${at}: ${faults.join('; ')}`);
          }
        }
        close('price');
        await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
        await still(page);
        // what is more than 200 px away drops its price when it comes back, but a closed market keeps its last one until the next answer
        unknown = await page.locator(`${ITEM} > .fav`).evaluateAll((els) => els.filter((el) => el.parentElement.getBoundingClientRect().bottom < -200 && !el.dataset.fav.startsWith('ALP/')).map((el) => el.dataset.fav));
        expect(unknown.length, `${viewport.width} px: no row or tile left the screen`);
      }
      gates.price.resolve();
      await page.unrouteAll({ behavior: 'wait' });
    }
  },
  'the search of the Desk "Split" covers categories and groups, and Enter opens the first match': async (page, view) => {
    const box = searchBox(page), select = page.locator('.category'), nowhere = 'No instrument matches.';
    await openSplit(page, splitState());
    await seesText(page, CALM);
    const finds = async (text, line, first) => {
      await box.fill(text);
      await searchLine(page).getByText(line, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      const names = await splitNames(page);
      expect(names.slice(0, first.length).join('|') === first.join('|') && !(await splitHeads(page)).length, `"${text}" finds ${names}`);
      // the browser fires no change for the selected entry, so a search must select none of the real entries
      const selected = await select.evaluate((el) => `${el.value}|${el.selectedOptions[0]?.text}`);
      expect(selected === '|All instruments', `"${text}": the select has the entry "${selected}"`);
      expect(await addLink(page).count() === 0, `"${text}": the link to add a ticker shows beside a match`);
    };
    await page.getByRole('group', { name: 'Market', exact: true }).getByRole('button', { name: /^Crypto/ }).click();
    await finds('oil', '3 matches', ['Brent Crude, BCO/USD', 'WTI Crude, WTICO/USD', 'USO, Oil fund']);
    await finds('US stocks', '42 matches', ['AAPL, Apple']);
    await finds('s1', '11 matches', ['S10, Company 10']); // NAS100 also holds the text
    await finds('usd sp', '1 match', ['S&P 500, SPX500/USD']);
    await page.getByRole('group', { name: 'Market', exact: true }).getByRole('button', { name: /^Metals/ }).click();
    expect(await box.inputValue() === '' && (await splitNames(page)).length === 3, 'a category keeps the text');
    await finds('silver', '1 match', ['Silver, XAG/USD']);
    await mineBox(page).check();
    expect(await box.inputValue() === '' && await page.getByText('You have no favourites and no bots yet.').isVisible(), '"Mine" keeps the text, or the empty list has another text');
    await page.getByRole('button', { name: 'Show all instruments', exact: true }).press('Enter');
    expect((await splitNames(page)).length === 64 && await mineBox(page).evaluate((el) => el === document.activeElement && !el.checked), '"Show all instruments" loses the focus or shows another list');
    await box.press('Enter');
    await box.fill('nothing');
    await box.press('Enter');
    await searchLine(page).getByText(nowhere, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await page.setViewportSize(VIEWPORTS.phone);
    const { height } = await addLink(page).boundingBox();
    expect(height >= 44 && await addLink(page).getAttribute('href') === '/settings#providers', `the link to add a ticker is ${height} px high, or opens another page`);
    await page.waitForTimeout(500);
    expect(page.url() === `${BASE}/`, `Enter without a match opens ${page.url()}`);
    await select.selectOption('crypto');
    await finds('gold', '2 matches', ['Gold, XAU/USD']);
    await select.selectOption('all');
    expect(await box.inputValue() === '' && await page.locator('.split-title h2').textContent() === 'All instruments' && (await splitNames(page)).length === 64 && await select.inputValue() === 'all', '"All instruments" in the select keeps the search or the category');
    await box.fill('gold');
    await box.press('Enter');
    await page.waitForURL(`${BASE}/instruments/xau-usd${view === 'slim' ? '' : '?granularity=M5'}`, { timeout: SETTLE_CAP_MS });
    await page.unrouteAll();
    await openSplit(page, { ...splitState(), '/settings': undefined }); // so the bots are not known
    await seesText(page, 'Bots could not be read. This list can be incomplete.');
    await mineBox(page).check();
    await page.getByText('No instruments match these filters.').waitFor({ timeout: SETTLE_CAP_MS });
  },
  'the Desk "Split" names a paused bot and keeps it in "Mine" when the first read of the settings fails': async (page) => {
    const state = { ...splitState(), '/settings': undefined };
    state['/health'].bots = [{ combo: 'BTC/USD|M15', pause: { id: 1, reason: 'loss' } }];
    await openSplit(page, state);
    await seesText(page, 'Bots could not be read. This list can be incomplete.');
    await seesText(splitRow(page, 'Bitcoin'), 'Bot paused · M15');
    await mineBox(page).check();
    const names = await splitNames(page);
    expect(names.join('|') === 'Bitcoin, BTC/USD', `"Mine" shows ${names}`);
  },
  'on the Desk "Split" only rows at most 200 px away from the screen ask for the price and for candles': async (page, view) => {
    await page.clock.install(); // each size takes less than 29 seconds, so candles stay new, and a row asks a second time only because of a fault
    for (const viewport of REVIEW_SIZES) {
      const asked = await openSplit(page, splitState(), { viewport }), when = `${viewport.width} by ${viewport.height}`, most = viewport.width < 900 ? 39 : { slim: 64, 'small-tiles': 60 }[view] ?? 39;
      await seesText(page, CALM);
      const near = (px) => page.locator('.split-price').evaluateAll((els, limit) => els.flatMap((el) => {
        const { top, bottom } = el.getBoundingClientRect();
        return Math.max(-bottom, top - innerHeight, 0) <= limit ? el.closest('a').pathname.split('/').pop() : [];
      }), px);
      const around = []; // also the rows that were near before the last part of the page above them was there
      for (const part of [0, 1]) {
        await page.evaluate((share) => scrollTo(0, share * document.documentElement.scrollHeight), part);
        await drained(page);
        const from = asked.length, want = await near(200);
        around.push(...await near(300));
        await page.clock.fastForward(2500); // each row asks for its price every 2 seconds, so one that is too far away would also ask
        await drained(page);
        await settles(page, () => want.every((slug) => asked.includes(slug, from) && (view === 'slim' || asked.live.includes(slug))), true);
        const got = [...new Set(asked.slice(from))];
        expect(want.length <= most && got.length === want.length && got.every((slug) => want.includes(slug)), `${when}, part ${part}: ${got} ask, near are ${want.length} of at most ${most}: ${want}`);
        expect(view === 'slim' ? !asked.live.length : want.every((slug) => asked.live.includes(slug)), `${when}, part ${part}: ${asked.live} ask for candles, near are ${want}`);
      }
      expect(new Set(asked.live).size === asked.live.length && asked.live.every((slug) => around.includes(slug)), `${when}: ${asked.live} ask for candles`);
      await page.goto('about:blank');
      await page.unrouteAll();
    }
  },
};
for (const view of ['rows', 'slim', 'small-tiles', 'big-tiles']) for (const [label, check] of Object.entries(LIST_CHECKS)) if (label !== FIVE_READS || !isTiles(view)) PAGE_CHECKS[`${label}, in the view "${view}"`] = async (page) => { await storeView(page, view); await check(page, view); };

const viewSelect = (page) => page.getByRole('combobox', { name: 'View', exact: true }), viewButton = (page, name) => page.getByRole('group', { name: 'View', exact: true }).getByRole('button', { name, exact: true });
const frames = (page) => page.getByRole('combobox', { name: 'Candle resolution', exact: true });
// the view that the visible form of the control shows
const viewOf = async (page) => (await viewSelect(page).isVisible() ? viewSelect(page).evaluate((el) => el.value) : page.getByRole('group', { name: 'View', exact: true }).locator('[aria-pressed=true]').evaluate((el) => el.textContent.toLowerCase().replace(' ', '-')));
// Runs in the page: each row or tile whose first name or price is cut or covered, and a page that scrolls sideways. The tap area of a star can lie over the chart of a tile, but its sign does not.
const rowFaults = () => {
  const box = (el) => { const range = document.createRange(), unseen = el.querySelector('.sr-only'); range.selectNodeContents(el); if (unseen) range.setEndBefore(unseen); return range.getBoundingClientRect(); };
  const meet = (a, b) => Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
  const faults = document.documentElement.scrollWidth > innerWidth ? [`the page is ${document.documentElement.scrollWidth} px wide`] : [];
  for (const row of document.querySelectorAll(':is(.split-row, .wall .tile):has(.split-name)')) {
    const [name, cell, price, link, star] = [box(row.querySelector('strong')), ...['.split-name', '.split-price', 'a', '.fav'].map((s) => row.querySelector(s)).map((el, i) => (i === 1 || (i === 3 && row.matches('.tile')) ? box(el) : el.getBoundingClientRect()))];
    const others = [...row.querySelectorAll('.split-facts > *, .split-chart, .split-details > div')].map((el) => el.getBoundingClientRect());
    const time = row.querySelector('.split-price .small')?.getBoundingClientRect(); // in "Rows" on a phone it stands outside the box of the price
    const whole = name.right <= cell.right + 1 && name.bottom <= cell.bottom + 3 && price.left >= link.left && price.right <= link.right + 1;
    if (!whole || meet(name, price) || meet(name, star) || (time && meet(name, time)) || others.some((o) => o.right > link.right + 1 || [name, price, star, time].some((b) => b && meet(o, b)))) faults.push(row.innerText.replace(/\s+/g, ' '));
  }
  return faults;
};
const BARS = { slim: 0, rows: 72, 'small-tiles': 48, 'big-tiles': 96 }, TILES = ['small-tiles', 'big-tiles'];
const viewName = (view) => (view.charAt(0).toUpperCase() + view.slice(1)).replace('-', ' ');
const showView = async (page, view) => { if (await viewSelect(page).isVisible()) await viewSelect(page).selectOption(view); else await viewButton(page, viewName(view)).click(); };
const useDesign = (page, design) => page.evaluate((name) => { if (name) document.documentElement.dataset.design = name; else delete document.documentElement.dataset.design; scrollTo(0, 0); }, design);
// the free width beside the texts of the category and of the search in the head, without the arrow of the select; a wide page hides the select
const headRoom = (page) => page.locator('.split-title').evaluate((head) => ['.category', '.find'].map((part) => head.querySelector(part)).filter((el) => el.checkVisibility()).map((el) => {
  const style = getComputedStyle(el), ruler = document.createElement('canvas').getContext('2d');
  ruler.font = style.font;
  return Math.round(el.clientWidth - parseFloat(style.paddingLeft) - ruler.measureText((el.placeholder ?? el.selectedOptions[0].text).trim()).width - (el.placeholder ? parseFloat(style.paddingRight) : 20));
}));
// Gold with each fact that an instrument can have, and Silver with its own signal and a bot
const fullState = () => {
  const signal = { lastSignal: 'sell', lastSignalAt: minutesAgo(180) };
  const state = splitState({ 'XAU/USD': { ...signal, trades: 4, wins: 1, realized: -10, agents: [deskAgent('on', 'Trend', 'M5'), deskAgent('off', 'Old', 'H1', false)] }, 'XAG/USD': signal, 'EUR/USD': { ...signal, lastSignalAt: minutesAgo(20) } });
  state['/portfolio'].portfolio.positions = [paper('XAU/USD')];
  state['/positions'].positions = [agentPosition(7, 'XAU/USD', 'open', true)];
  state['/health'].bots = [{ combo: 'XAU/USD|M15', pause: { id: 1, reason: 'loss' } }];
  state['/health'].degraded = [DESK_FAULT('feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5')];
  state['/settings'].settings.bot.bots = Object.fromEntries(['XAU/USD|M5', 'XAU/USD|M15', 'XAG/USD|M5', 'EUR/USD|M5'].map((pair) => [pair, { enabled: true }]));
  return state;
};

Object.assign(PAGE_CHECKS, {
  'a small tile shows each state of "Needs you" or else one mark and names the other facts in its title, and a big tile shows all facts': async (page) => {
    await storeView(page, 'small-tiles');
    await openSplit(page, fullState());
    const gold = splitRow(page, 'Gold'), texts = async (name) => (await splitRow(page, name).locator('.split-facts > *').allInnerTexts()).map((t) => t.replace(/\s+/g, ' ')).join('|');
    const states = async (when) => {
      await seesText(gold, 'Bot paused · M15');
      expect(await texts('Gold') === 'Paper long +5.00|Price data stopped|Bot paused · M15' && await gold.getByRole('link', { name: 'Agent needs attention', exact: true }).getAttribute('title') === 'Agent position needs attention: open it, Gold M15', `${when}: Gold shows ${await texts('Gold')}`);
      const title = await gold.locator('.inst').getAttribute('title');
      expect(title === 'Gold\nLast signal: Sell 3h ago\nBot on · M5\nAgents: Trend, M5; Old, H1, off\nClosed trades: −10.00 · 1/4 won', `${when}: the title is ${title}`);
    };
    await states('in "Needs you"');
    await seesText(splitRow(page, 'Silver'), 'Bot on · M5');
    for (const [name, marks, title] of [['Silver', 'Bot on · M5', 'Silver\nLast signal: Sell 3h ago'], ['Euro', '▼ Sell 20m ago', 'Euro\nBot on · M5'], ['Platinum', '', 'Platinum']]) {
      const got = await splitRow(page, name).locator('.inst').getAttribute('title');
      expect(await texts(name) === marks && got === title, `${name} shows "${await texts(name)}" with the title "${got}"`);
    }
    await page.getByRole('group', { name: 'Market', exact: true }).getByRole('button', { name: /^Metals/ }).click();
    await states('in its category');
    await searchBox(page).fill('gold');
    await searchLine(page).getByText('2 matches', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await states('in a search');

    await showView(page, 'big-tiles');
    await gold.getByRole('img', { name: /^M5 candles, last 96: / }).waitFor({ timeout: SETTLE_CAP_MS });
    const lines = (await gold.locator('.split-details > div').allInnerTexts()).map((t) => t.replace(/\s+/g, ' ')).join('|');
    expect(lines === 'Paper position long +5.00|Last signal ▼ Sell 3h ago|Closed trades −10.00 · 1/4 won|Agent Trend, M5|Agent Old, H1, off' && await texts('Gold') === 'Price data stopped|Bot on · M5|Bot paused · M15', `the big tile shows ${lines} and ${await texts('Gold')}`);
    await seesText(gold, 'Agent position needs attention: open it');
    await searchBox(page).fill('platinum');
    await searchLine(page).getByText('1 match', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await splitRow(page, 'Platinum').locator('.split-details, .split-facts > *').count() === 0, 'a tile has a line for a fact that does not exist');
  },
  'a tile keeps its known price fault and its place in "Needs you" after a failed read of the health': async (page) => {
    await page.clock.install();
    const state = splitState(), good = { ...state['/health'], degraded: [DESK_FAULT('feed_age', 'stored candles are more than 3 bars behind for XAU/USD|M5')] };
    await openSplit(page, state);
    for (const view of TILES) {
      state['/health'] = good;
      await showView(page, view);
      await page.clock.fastForward(60_000);
      const stopped = page.getByRole('region', { name: 'Needs you', exact: true }).locator('.tile').filter({ hasText: 'Gold' }).getByText('Price data stopped', { exact: true });
      await stopped.waitFor({ timeout: SETTLE_CAP_MS });
      await page.locator('.split-notice:empty').waitFor({ state: 'attached', timeout: SETTLE_CAP_MS });
      delete state['/health'];
      await page.clock.fastForward(60_000);
      await seesText(page, 'System status, bots could not be read. This list can be incomplete.');
      expect(await stopped.count() === 1 && (await splitHeads(page))[0] === 'Needs you 1', `${view}: a failed read removes the fault`);
    }
  },
  'the tiles of "Needs you" share no line with another tile, and a heading in the other sections stands above its first tile and moves none': async (page) => {
    for (const view of TILES) for (const needs of [1, 4, 5]) {
      const state = splitState({ 'EUR/USD': { lastSignal: 'buy', lastSignalAt: minutesAgo(20) } });
      state['/portfolio'].portfolio.positions = SPLIT_ROWS.slice(0, needs).map((r, id) => ({ ...paper(r.symbol), id }));
      await openSplit(page, state, { favs: ['BTC/USD'] });
      await showView(page, view);
      await page.getByText(`Needs you ${needs}`, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      for (const viewport of REVIEW_SIZES) {
        await page.setViewportSize(viewport);
        const faults = await page.evaluate((count) => {
          const rect = (el) => el.getBoundingClientRect(), tiles = [...document.querySelectorAll('.wall .tile')], own = [...document.querySelectorAll('[aria-label="Needs you"] .tile')], rest = tiles.filter((t) => !own.includes(t)), found = [];
          if (own.length !== count || tiles.length !== 64) found.push(`${own.length} of ${tiles.length} tiles need you`);
          if (Math.max(...own.map((t) => rect(t).bottom)) >= Math.min(...rest.map((t) => rect(t).top))) found.push('another tile stands beside those that need you');
          const columns = new Set(rest.map((t) => rect(t).left)).size;
          if (rest.some((t, i) => i % columns && Math.abs(rect(t).top - rect(rest[i - i % columns]).top) > 1)) found.push('the other tiles are no full lines');
          const heads = [...document.querySelectorAll('.split-list > .wall h3')];
          if (heads.length < 6) found.push(`${heads.length} headings`);
          for (const head of heads) { const h = rect(head), t = rect(head.parentElement.querySelector('.tile')); if (Math.abs(h.left - t.left) > 1 || h.right > t.right + 1 || h.bottom > t.top) found.push(`the heading ${head.textContent} stands beside its tile`); }
          return found;
        }, needs);
        expect(!faults.length, `${view}, ${needs} need you, ${viewport.width} px: ${faults.join('; ')}`);
      }
      await page.goto('about:blank');
      await page.unrouteAll();
      await page.setViewportSize(VIEWPORTS.desktop);
    }
  },
  'the star and the price of a tile stay free with the pointer over the chart, and only a big tile shows the values of a candle': async (page) => {
    await openSplit(page, fullState());
    await seesText(page, 'Bot paused · M15');
    const gold = splitRow(page, 'Gold'), star = gold.locator('.fav');
    for (const view of TILES) for (const viewport of REVIEW_SIZES) {
      await page.setViewportSize(viewport);
      await showView(page, view);
      for (const design of ['', ...LOOKS.design]) for (const colorScheme of THEMES) {
        const when = `${view}, ${design || 'standard'}, ${colorScheme} at ${viewport.width} px`;
        await page.emulateMedia({ colorScheme });
        await useDesign(page, design);
        await gold.getByRole('img').waitFor({ timeout: SETTLE_CAP_MS });
        await gold.evaluate((el) => el.scrollIntoView({ block: 'center' }));
        await priced(page);
        const box = await gold.locator('.split-chart').boundingBox();
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        if (view === 'big-tiles') await seesText(gold, '93.5');
        const free = () => gold.evaluate((el) => ['.fav', '.split-price'].filter((part) => { const target = el.querySelector(part), { x, y, width, height } = target.getBoundingClientRect(); return target.contains(document.elementFromPoint(x + width / 2, y + height / 2)); }).join());
        const seen = await free();
        expect(seen === '.fav,.split-price' && await gold.getByText('93.5', { exact: true }).count() === Number(view === 'big-tiles'), `${when}: free are ${seen}`);
        const faults = await page.evaluate(rowFaults);
        expect(!faults.length, `${when}: ${faults.join('; ')}`);
        const size = await star.boundingBox(), least = await page.locator('.page').evaluate((el) => (el.clientWidth < 900 ? 44 : 28));
        expect(size.width >= least && size.height >= least, `${when}: the star has ${size.width} by ${size.height} px`);
        const { height } = await gold.locator('.attention').boundingBox();
        expect(height >= least, `${when}: the link of the agent position is ${height} px high`);
        await star.click();
        expect(await star.getAttribute('aria-pressed') === 'true', `${when}: a click does not press the star`);
        await star.press('Enter');
        expect(await star.getAttribute('aria-pressed') === 'false' && page.url() === `${BASE}/`, `${when}: the key does not release the star, or a page opens`);
        await page.keyboard.press(TAB);
        const beside = await free();
        expect(await focused(gold.locator('.inst')) && beside === '.fav,.split-price', `${when}: the Tab key does not go from the star to the link, or the link with the focus leaves only ${beside} free`);
        await page.mouse.move(0, 0);
      }
    }
  },
  'on a phone the head of the Desk "Split" shows the whole category and hint beside the counter, and the names in "Rows" keep one line when old prices arrive': async (page) => {
    const state = splitState({ 'BCO/USD': { lastSignal: 'sell', lastSignalAt: minutesAgo(180), agents: THREE_AGENTS } });
    state['/portfolio'].portfolio.positions = SPLIT_ROWS.slice(0, 4).map((r, id) => ({ ...paper(r.symbol), id }));
    let time = new Date().toISOString();
    const MIDS = { 'btc-usd': 98920.55, 'de30-eur': 24987.15, 'eu50-eur': 5881.05 };
    await page.clock.install();
    await openSplit(page, state, { viewport: VIEWPORTS.phone, live: (slug) => (slug === 'alp-qqq' ? { status: 400, json: { error: 'no_timeframe', code: 'no_timeframe' } } : {}), price: (slug) => ({ json: { mid: MIDS[slug] ?? 1.36285, prevMid: 1, time } }) });
    await seesText(page, 'Needs you 4');
    // all rows up to the funds are on the screen, so that each of them asks
    await page.setViewportSize({ width: 390, height: 4000 });
    for (const design of ['', ...LOOKS.design]) {
      await useDesign(page, design);
      const rows = () => page.locator('.split-row').evaluateAll((els) => els.slice(0, 22).map((el) => { const name = document.createRange(); name.selectNodeContents(el.querySelector('.split-name')); return { name: el.querySelector('strong').textContent, height: el.getBoundingClientRect().height, text: name.getBoundingClientRect().height }; }));
      time = new Date().toISOString();
      await page.clock.fastForward(2000); // the next read of the prices
      await page.waitForFunction(() => [...document.querySelectorAll('.split-row')].slice(0, 22).every((el) => el.querySelector('.split-price').textContent !== '–' && !el.querySelector('.split-price .small, .mini-spin')), null, { timeout: SETTLE_CAP_MS });
      const before = await rows();
      time = minutesAgo(600);
      await page.clock.fastForward(2000);
      await page.waitForFunction(() => [...document.querySelectorAll('.split-row')].slice(0, 22).every((el) => el.querySelector('.split-price .small')), null, { timeout: SETTLE_CAP_MS });
      const after = await rows(), wrong = after.filter((r, i) => r.text > 25 || Math.abs(r.height - before[i].height) > 0.5);
      expect(after.length === 22 && !wrong.length, `${design || 'standard'}: these rows wrap or grow: ${JSON.stringify(wrong)}`);
      const faults = await page.evaluate(rowFaults);
      expect(!faults.length, `${design || 'standard'}: ${faults.join('; ')}`);
    }
    for (const viewport of [VIEWPORTS.phone, { width: 740, height: 900 }, { width: 700, height: 900 }]) for (const design of ['', ...LOOKS.design]) {
      await page.setViewportSize(viewport);
      await useDesign(page, design);
      for (const category of ['commodities', 'currencies', 'stocks']) {
        await page.locator('.category').selectOption(category);
        await page.getByRole('button', { name: '4 need you', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        const free = await headRoom(page);
        expect(free.length === 2 && free.every((px) => px >= 0) && (await page.locator('.split-title').boundingBox()).height < 100, `${design || 'standard'}, ${viewport.width} px, ${category}: beside the category and the hint ${free} px are free`);
      }
    }
  },
  'a fund without facts has its name in the middle of its row on a wide page': async (page) => {
    await openSplit(page, splitState());
    await seesText(page, CALM);
    for (const viewport of REVIEW_SIZES.slice(1)) {
      await page.setViewportSize(viewport);
      const off = await splitRow(page, 'QQQ').evaluate((el) => { const row = el.getBoundingClientRect(), name = el.querySelector('.split-name').getBoundingClientRect(); return Math.abs(row.top + row.bottom - name.top - name.bottom) / 2; });
      expect(off <= 1.5, `${viewport.width} px: the name is ${off} px away from the middle`);
    }
  },
  'a change between the views of the Desk "Split" shows the same instruments and asks for no candles twice, and the last candle of a tile follows the price': async (page) => {
    await page.clock.setFixedTime(new Date());
    let mid = 93.02;
    const asked = await openSplit(page, splitState({ 'EUR/USD': { lastSignal: 'buy', lastSignalAt: minutesAgo(20) } }), { favs: ['XAU/USD'], price: () => ({ json: { mid, prevMid: mid, time: new Date().toISOString() } }) });
    await seesText(page, CALM);
    const heads = (await splitHeads(page)).join('|'), names = (await splitNames(page)).join('|');
    for (const view of [...TILES, 'rows', 'slim', ...TILES]) {
      await showView(page, view);
      if (BARS[view]) await splitRow(page, 'Gold').getByRole('img', { name: new RegExp(`^M5 candles, last ${BARS[view]}: `) }).waitFor({ timeout: SETTLE_CAP_MS });
      await drained(page);
      expect((await splitNames(page)).join('|') === names && (await splitHeads(page)).join('|') === heads, `${view} shows other instruments or sections`);
    }
    expect(asked.live.length > 20 && new Set(asked.live).size === asked.live.length, `${asked.live} ask for candles`);
    for (const [i, view] of TILES.entries()) {
      await showView(page, view);
      mid = 97 + i;
      await splitRow(page, 'Gold').getByRole('img', { name: new RegExp(`last ${BARS[view]}: .* to ${mid}$`) }).waitFor({ timeout: SETTLE_CAP_MS });
    }
  },
  'a chart of the Desk "Split" that starts during a read waits for it, and asks anew when the read is 29 seconds old': async (page) => {
    await page.clock.install();
    await storeView(page, 'slim');
    const asked = await openSplit(page, splitState(), { favs: ['XAU/USD', 'XAG/USD', 'XPT/USD'] }), held = {};
    await seesText(page, CALM);
    await page.clock.pauseAt(await page.evaluate(() => Date.now() + 10_000));
    await page.route(/\/instruments\/x(?:au|ag|pt)-usd\/live\?/, (route) => { const slug = route.request().url().split('/').at(-2); (held[slug] ??= []).push(route); });
    const counts = () => ['xau-usd', 'xag-usd', 'xpt-usd'].map((slug) => held[slug]?.length ?? 0).join(' ');
    await showView(page, 'small-tiles');
    expect(await settles(page, counts, '1 1 1') === '1 1 1', `the first charts ask ${counts()} times`);
    await showView(page, 'big-tiles');
    await drained(page);
    expect(counts() === '1 1 1' && await splitRow(page, 'Gold').locator('.mini-spin').count() === 1, `a change of the view during the reads: the charts ask ${counts()} times`);
    // the charts that started the reads are gone, and those of the new view show the answers
    await held['xau-usd'][0].fulfill({ json: { ...fixture['GET /instruments/*/live'], candles: openBars() } });
    await held['xag-usd'][0].fulfill({ status: 502, json: { error: 'down', code: 'down' } });
    await splitRow(page, 'Gold').getByRole('img', { name: /^M5 candles, last 96: / }).waitFor({ timeout: SETTLE_CAP_MS });
    await seesText(splitRow(page, 'Silver'), 'M5 candles could not be loaded');
    await drained(page);
    expect(counts() === '1 1 1' && new Set(asked.live).size === asked.live.length, `after the answers the charts ask ${counts()} times, and ${asked.live} ask`);
    await page.clock.fastForward(30_000);
    expect(await settles(page, counts, '2 2 2') === '2 2 2', `30 seconds later the charts asked ${counts()} times`);
  },
  'a small tile names the pause of its bot as soon as the health knows it, also before the bots are read again': async (page) => {
    await page.clock.install();
    await storeView(page, 'small-tiles');
    const bitcoin = splitRow(page, 'Bitcoin'), pauses = (grans) => grans.map((gran, id) => ({ combo: `BTC/USD|${gran}`, pause: { id, reason: 'loss' } }));
    const shows = async (when, wantFacts, wantTitle) => {
      await seesText(bitcoin, wantFacts);
      const facts = await bitcoin.locator('.split-facts').innerText(), title = await bitcoin.locator('.inst').getAttribute('title');
      expect(facts === wantFacts && title === wantTitle, `${when}: the tile shows "${facts}" with the title "${title}"`);
    };
    for (const [when, before, after, facts, title] of [
      ['one bot paused', [], ['M15'], 'Bot paused · M15', 'Bitcoin\nBot on · M5'],
      ['both bots paused at once', [], ['M5', 'M15'], 'Bot paused · M5 M15', 'Bitcoin'],
      ['one bot paused after the other', ['M15'], ['M15', 'M5'], 'Bot paused · M15 M5', 'Bitcoin'],
    ]) {
      await page.unrouteAll();
      const state = splitState();
      state['/settings'].settings.bot.bots = { 'BTC/USD|M5': { enabled: true }, 'BTC/USD|M15': { enabled: true } };
      state['/health'].bots = pauses(before);
      await openSplit(page, state);
      // only the read of the bots gives one of these texts
      await (before.length ? bitcoin.getByTitle(/Bot on · M5$/).waitFor({ timeout: SETTLE_CAP_MS }) : seesText(bitcoin, 'Bot on · M5 M15'));
      state['/health'].bots = pauses(after);
      state.hang = '/settings'; // so the page knows the pause, and the bots keep their last read
      await page.clock.fastForward(60_000);
      await shows(when, facts, title);
    }
    await page.unrouteAll();
    const state = { ...splitState(), '/settings': undefined };
    state['/health'].bots = pauses(['M5', 'M15']);
    await openSplit(page, state);
    await seesText(page, 'Bots could not be read. This list can be incomplete.');
    await shows('two paused bots without a read of the settings', 'Bot paused · M5 M15', 'Bitcoin');

    // a later failure of the settings, while the health still answers
    await page.unrouteAll();
    const later = splitState();
    later['/settings'].settings.bot.bots = { 'BTC/USD|M5': { enabled: true }, 'BTC/USD|M15': { enabled: true } };
    later['/health'].bots = pauses(['M15']);
    await openSplit(page, later);
    await bitcoin.getByTitle(/Bot on · M5$/).waitFor({ timeout: SETTLE_CAP_MS });
    delete later['/settings'];
    await page.clock.fastForward(60_000);
    await seesText(page, 'Bots could not be read. This list can be incomplete.');
    for (const text of ['Bot paused · M15', 'Bot state unknown · M5']) await seesText(bitcoin, text);
    later['/health'].bots = pauses(['M5', 'M15']);
    await page.clock.fastForward(60_000);
    await shows('both bots paused after a failed read of the settings', 'Bot paused · M5 M15', 'Bitcoin');
  },
  'the Desk "Split" starts with the view "Rows", keeps another choice after a reload, and shares no size with "Standard"': async (page) => {
    await page.addInitScript(() => { if (!localStorage.getItem('ms-desk-size')) localStorage.setItem('ms-desk-size', 'L'); });
    await openSplit(page, splitState());
    const shows = async (want, when) => {
      await seesText(page, CALM);
      await page.locator(`:is(.split-lines, .wall).${want}`).first().waitFor({ timeout: SETTLE_CAP_MS });
      expect(await viewOf(page) === want && (await page.locator('.split-chart').count() > 0) === (want !== 'slim'), `${when}: the list has the view ${await viewOf(page)}`);
    };
    await shows('rows', 'without a value');
    for (const view of [...TILES, 'slim']) {
      await showView(page, view);
      await shows(view, 'after the choice');
      await page.reload({ waitUntil: 'load' });
      await shows(view, 'after a reload');
    }
    const size = () => page.evaluate(() => localStorage.getItem('ms-desk-size'));
    await page.evaluate(() => localStorage.setItem('ms-desk', 'standard'));
    await page.reload({ waitUntil: 'load' });
    await page.locator('.seg [aria-pressed=true]').getByText('L', { exact: true }).filter({ visible: true }).waitFor({ timeout: SETTLE_CAP_MS }); // "Standard" has its controls twice and hides one copy
    expect(await size() === 'L', `"Standard" has the size ${await size()}`);
    await page.getByRole('checkbox', { name: /^Only with a bot or agent/ }).uncheck();
    await page.getByRole('img', { name: /^M5 candles, last 48: / }).first().waitFor({ timeout: SETTLE_CAP_MS }); // of the 480 bars of the answer
    await page.evaluate(() => localStorage.removeItem('ms-desk')); // openSplit sets it again at the next load
    for (const value of ['Rows', 'toString', '', 'L']) {
      await page.evaluate((v) => localStorage.setItem('ms-desk-view', v), value);
      await page.reload({ waitUntil: 'load' });
      await shows('rows', `with the value "${value}"`);
    }
    await page.evaluate(() => localStorage.setItem('ms-desk-view', 'slim'));
    await page.addInitScript(() => { const blocked = (name) => { const real = Storage.prototype[name]; Storage.prototype[name] = function (key, ...rest) { if (key === 'ms-desk-view') throw new DOMException('blocked', 'SecurityError'); return real.call(this, key, ...rest); }; }; blocked('getItem'); blocked('setItem'); });
    await page.reload({ waitUntil: 'load' });
    await shows('rows', 'with blocked storage');
    await viewButton(page, 'Slim').click();
    await shows('slim', 'after a choice with blocked storage');
  },
  'the view control of the Desk "Split" shows words on a wide page and a select on a narrow one, and keeps its place in each view': async (page) => {
    const state = splitState(), counter = page.getByRole('button', { name: '1 needs you', exact: true });
    state['/portfolio'].portfolio.positions = [paper('XAU/USD')];
    await openSplit(page, state);
    await seesText(page, 'Needs you 1');
    await seesText(page.locator('.split-account'), HEALTHY); // it can add a line above the control
    // a category also shows the counter in the head of a page below 1180 px, where the head has the least free width
    for (const [open, category] of [[false, 'all'], [false, 'crypto'], [true, 'crypto'], [true, 'all']]) {
      if (open) await openCopilot(page);
      await showCategory(page, category);
      for (const viewport of [...SPLIT_SIZES, ...[1179, 1100, 1099, 850, 844, 800, 740, 700].map((width) => ({ width, height: 900 })), { width: 740, height: 340 }]) {
        if (open && viewport.width < 1024) continue; // there the copilot covers the page
        await page.setViewportSize(viewport);
        await page.locator('.page:not([inert])').waitFor({ timeout: SETTLE_CAP_MS }); // beside a wide page the copilot stops covering it, a moment after the resize
        const width = await page.locator('.page').evaluate((el) => el.clientWidth), when = `${width} by ${viewport.height} px, ${category}, copilot ${open}`, places = [];
        expect(await counter.isVisible() === (category !== 'all' && width < 1180), `${when}: the counter`);
        for (const view of Object.keys(BARS).map(viewName)) {
          const words = viewButton(page, view), select = viewSelect(page), control = width >= 1100 ? words : select;
          expect(await words.isVisible() === width >= 1100 && await select.isVisible() === width < 1100, `${when}: the control has the wrong form`);
          if (width >= 1100) await words.click(); else await select.selectOption({ label: view });
          expect(await frames(page).count() === Number(view !== 'Slim'), `${when}: "Candles" shows in ${view}`);
          const length = { Rows: '72 bars, 6 h', 'Small tiles': '48 bars, 4 h', 'Big tiles': '96 bars, 8 h' }[view];
          if (length) expect(await page.getByText(length, { exact: true }).isVisible() === width >= 1100, `${when}: the number of bars`);
          const { x, y } = await (width >= 1100 ? viewButton(page, 'Slim') : control).boundingBox(), { height } = await page.locator('.split-title').boundingBox();
          places.push(`${x} ${y}`);
          expect(height < (width < 700 ? 100 : 50), `${when}: in ${view} the head is ${height} px high`);
        }
        expect(new Set(places).size === 1, `${when}: the control moves: ${places.join(', ')}`);
      }
    }
  },
  'the views of the Desk "Split" have their heights and whole names and prices at each size in every design, and the bubble covers no price at the end': async (page) => {
    const state = splitState({ 'NAS100/USD': { agents: THREE_AGENTS, lastSignal: 'sell', lastSignalAt: minutesAgo(4) }, 'EU50/EUR': { agents: THREE_AGENTS, lastSignal: 'buy', lastSignalAt: minutesAgo(180) } });
    state['/portfolio'].portfolio.positions = [{ ...paper('NAS100/USD'), side: 'short', unrealized: -1234.56 }];
    state['/positions'].positions = [agentPosition(7, 'NAS100/USD', 'open', true)];
    state['/health'].bots = [{ combo: 'NAS100/USD|M15', pause: { id: 1, reason: 'loss' } }];
    state['/health'].degraded = [DESK_FAULT('feed_age', 'stored candles are more than 3 bars behind for NAS100/USD|M5')];
    state['/settings'].settings.bot.bots = { 'NAS100/USD|M15': { enabled: true }, 'NAS100/USD|H1': { enabled: true }, 'EU50/EUR|M5': { enabled: true } };
    await openSplit(page, state, { price: (slug) => ({ 'de30-eur': { json: { mid: 24987.15, prevMid: 1, time: minutesAgo(600) } }, 'btc-usd': { json: { mid: 98920.55, prevMid: 1, time: minutesAgo(600) } }, 'alp-spy': closedMarket(), 'alp-qqq': closedMarket({ mid: 1336.95, time: minutesAgo(600) }) }[slug] ?? {}) });
    for (const text of ['Agent position needs attention: open it', 'Bot paused · M15', 'Price data stopped', 'Paper short −1234.56', 'Bot on · M5']) await seesText(page, text);
    for (const design of ['', ...LOOKS.design]) for (const view of ['rows', 'slim', ...TILES]) for (const viewport of [...REVIEW_SIZES, { width: 740, height: 900 }, { width: 360, height: 800 }]) {
      const when = `${design || 'standard'}, ${view} at ${viewport.width} px`;
      await page.setViewportSize(viewport);
      await useDesign(page, design);
      await showView(page, view);
      await priced(page);
      const faults = await page.evaluate(rowFaults);
      expect(!faults.length, `${when}: ${faults.join('; ')}`);
      const found = await page.evaluate(() => {
        const rows = [...document.querySelectorAll(':is(.split-row, .wall .tile)')].map((el) => el.getBoundingClientRect()), stocks = [...document.querySelectorAll(':is([aria-label="US stocks"] .split-row, .split-list > .wall .tile)')].map((el) => el.getBoundingClientRect());
        return { low: Math.min(...rows.map((r) => r.height)), plain: stocks[0].height, columns: new Set(stocks.map((r) => r.left)).size, chart: Math.min(...[...document.querySelectorAll('.split-chart')].map((el) => el.getBoundingClientRect().height)) };
      });
      if (!BARS[view]) found.chart = undefined;
      const wide = viewport.width >= 900, i = [360, 390, 740, 844, 1440, 1728].indexOf(viewport.width);
      if (isTiles(view)) {
        const small = view === 'small-tiles', columns = (small ? [2, 2, 3, 4, 5, 6] : [1, 1, 2, 2, 3, 4])[i], chart = small ? 48 : viewport.height === 340 ? 76 : 120;
        expect(found.columns === columns && found.chart >= chart && found.chart < chart + 1, `${when}: the tiles are ${JSON.stringify(found)}`);
        if (!design && viewport.width === 1440) expect(small ? found.low === 118 : found.low >= 200 && found.low <= 281, `${when}: the lowest tile has ${found.low} px`);
      }
      const want = view === 'slim' ? { low: wide ? 28 : 44, columns: wide ? 2 : 1, chart: undefined } : { low: viewport.height === 340 ? 48 : 66, columns: 1, chart: viewport.width === 740 || wide ? 56 : 40 };
      if (!isTiles(view)) expect(Math.floor(found.low) >= want.low && found.columns === want.columns && found.chart === want.chart && (view === 'rows' ? !wide || found.plain <= 70 : !wide || found.plain === 28), `${when}: the rows are ${JSON.stringify(found)}`);
      if (view === 'rows' && viewport.width === 390) { // the time of an old price stands below it, so the box of the price keeps one line and the width of a current price
        const priceBox = async (slug, shown) => {
          const price = page.locator(`.split-row a[href^="/instruments/${slug}"] .split-price`);
          await price.scrollIntoViewIfNeeded();
          await shown(price).waitFor({ timeout: SETTLE_CAP_MS });
          return price.boundingBox();
        };
        const current = await priceBox('xau-usd', (price) => price.filter({ hasText: /^93\.02$/ }));
        for (const slug of ['de30-eur', 'btc-usd']) {
          const { width, height } = await priceBox(slug, (price) => price.locator('.small'));
          expect(height <= 20 && Math.abs(width - current.width) <= 1, `${when}: the old price of ${slug} is ${width} by ${height} px, a current price is ${current.width} px wide`);
        }
      }
      await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
      await priced(page);
      const covered = await page.evaluate(() => {
        const bubble = document.querySelector('.copilot-button'), b = bubble.getBoundingClientRect();
        return getComputedStyle(bubble).position === 'fixed' ? [...document.querySelectorAll('.split-price')].map((el) => el.getBoundingClientRect()).filter((p) => p.right > b.left && p.left < b.right && p.bottom > b.top && p.top < b.bottom).length : 0;
      });
      expect(!covered, `${when}: the bubble covers ${covered} prices at the end of the page`);
    }
    // without a fault above the list
    await page.unrouteAll();
    await openSplit(page, splitState(), { viewport: LANDSCAPE['a landscape phone'] });
    await seesText(page, CALM);
    for (const view of ['rows', 'slim']) {
      await viewSelect(page).selectOption(view);
      const whole = await page.locator('.split-row').evaluateAll((els) => els.filter((el) => el.getBoundingClientRect().bottom <= innerHeight).length);
      expect(whole >= 3, `a landscape phone shows ${whole} whole instruments in the view ${view}`);
    }
  },
  'a row of the Desk "Split" shows 72 candles in the stored timeframe, moves the last one with the price, and opens the same timeframe': async (page) => {
    await page.clock.install();
    let mid = 93.02;
    const state = splitState();
    state['/health'].bots = [{ combo: 'BTC/USD|M30', pause: { id: 1, reason: 'loss' } }];
    await page.addInitScript(() => { if (!localStorage.getItem('ms-desk-gran')) localStorage.setItem('ms-desk-gran', 'M15'); });
    const refusals = { 'alp-qqq': { status: 400, json: { error: 'no_timeframe', code: 'no_timeframe' } }, 'xag-usd': { status: 503, json: { error: OANDA_OFF, code: 'prices_off' } } };
    const asked = await openSplit(page, state, { favs: ['XAU/USD', 'ALP/QQQ', 'XAG/USD'], live: (slug) => refusals[slug] ?? {}, price: () => ({ json: { mid, prevMid: mid, time: new Date().toISOString() } }) });
    const gold = splitRow(page, 'Gold'), bitcoin = splitRow(page, 'Bitcoin'), chart = gold.getByRole('img'), paths = async () => (await Promise.all([gold, bitcoin].map((row) => row.locator('a').first().getAttribute('href')))).join(' ');
    await seesText(page, 'Bot paused · M30');
    for (const gran of ['M15', 'M1']) {
      if (gran === 'M1') await frames(page).selectOption(gran);
      await page.getByText(gran === 'M1' ? '72 bars, 1.2 h' : '72 bars, 18 h', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      await gold.getByRole('img', { name: new RegExp(`^${gran} candles, last 72: `) }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await chart.locator('g').count() === 72, `${await chart.locator('g').count()} candles`);
      expect(await paths() === `/instruments/xau-usd?granularity=${gran} /instruments/btc-usd?granularity=M30`, `the addresses are ${await paths()}`);
    }
    await frames(page).selectOption('M5');
    for (const next of [97, 99]) {
      mid = next;
      await gold.getByRole('img', { name: new RegExp(` to ${next}$`) }).waitFor({ timeout: SETTLE_CAP_MS });
    }
    for (const viewport of REVIEW_SIZES) {
      await page.setViewportSize(viewport);
      const [name, facts, strip, price] = await Promise.all(['.split-name', '.signal, .chip', '.split-chart', '.split-price'].map((part) => bitcoin.locator(part).first().boundingBox()));
      const below = strip.y >= name.y + name.height && strip.y >= price.y + price.height && facts.y >= strip.y + strip.height, between = strip.x >= facts.x + facts.width && strip.x + strip.width <= price.x;
      expect(viewport.width === 390 ? below : between, `${viewport.width} px: the chart is at ${JSON.stringify({ name, facts, strip, price })}`);
    }
    await page.setViewportSize(VIEWPORTS.desktop);
    await chart.hover({ force: true });
    await still(page);
    expect(await gold.getByText('93.5', { exact: true }).count() === 0, 'the field with the values of a candle covers the next row');

    // a change between the views asks for nothing within 29 seconds
    await page.clock.pauseAt(await page.evaluate(() => Date.now() + 10_000)); // far enough ahead that this moment is not over before the pause
    await page.clock.fastForward(30_000); // now each candle is new
    await drained(page);
    const slimAndBack = async () => {
      await viewButton(page, 'Slim').click();
      expect(await paths() === '/instruments/xau-usd /instruments/btc-usd?granularity=M30' && await chart.count() === 0, `in "Slim" the addresses are ${await paths()}`);
      await viewButton(page, 'Rows').click();
      await chart.waitFor({ timeout: SETTLE_CAP_MS });
      await seesText(splitRow(page, 'QQQ'), NO_CANDLES('M5'));
      await seesText(splitRow(page, 'Silver'), `${OANDA_OFF}.`);
      await drained(page);
    };
    // a row without the timeframe asks only when it starts anew, and its refusal is older than 29 seconds
    let before = asked.live.length;
    await slimAndBack();
    expect(asked.live.slice(before).join() === 'alp-qqq', `after an old refusal, a change of the view asks for ${asked.live.slice(before)}`);
    before = asked.live.length;
    await page.clock.fastForward(20_000);
    await slimAndBack();
    expect(asked.live.length === before, `a change of the view asks for ${asked.live.slice(before)}`);
    // the chart that started on a refusal of 20 seconds ago asks once when the refusal is 29 seconds old
    delete refusals['xag-usd'];
    await page.clock.fastForward(10_000);
    await splitRow(page, 'Silver').getByRole('img').waitFor({ timeout: SETTLE_CAP_MS });
    await drained(page);
    expect(asked.live.slice(before).join() === 'xag-usd', `10 seconds after the change of the view ${asked.live.slice(before)} ask`);
    await page.clock.fastForward(20_000);
    await drained(page);
    const again = asked.live.slice(before);
    expect(again.length > 5 && new Set(again).size === again.length, `30 seconds after the change of the view ${again} ask`);

    await searchBox(page).fill('gold');
    await searchBox(page).press('Enter');
    await page.waitForURL(`${BASE}/instruments/xau-usd?granularity=M5`, { timeout: SETTLE_CAP_MS });
  },
  'a row and a tile of the Desk "Split" say inside the line or the tile why they have no candles, and a closed fund keeps its last ones': async (page) => {
    const refusal = (status, code, error = code) => ({ status, json: { error, code } });
    const answers = { 'alp-qqq': refusal(400, 'no_timeframe'), 'xau-usd': refusal(503, 'prices_off', OANDA_OFF), 'xag-usd': refusal(502, 'down') };
    await page.addInitScript(() => localStorage.setItem('ms-desk-gran', 'H1')); // the timeframe that a fund does not have
    await openSplit(page, splitState(), { favs: ['ALP/QQQ', 'XAU/USD', 'XAG/USD', 'ALP/SPY'], live: (slug) => answers[slug] ?? {}, price: (slug) => (slug === 'alp-spy' ? refusal(409, 'market_closed') : {}) });
    for (const view of ['rows', ...TILES]) for (const viewport of [...REVIEW_SIZES.slice(0, 3), { width: 740, height: 340 }]) {
      await page.setViewportSize(viewport);
      await showView(page, view);
      for (const [name, text] of [['QQQ', NO_CANDLES('H1')], ['Gold', `${OANDA_OFF}.`], ['Silver', 'H1 candles could not be loaded'], ['SPY', 'Market closed']]) {
        const row = splitRow(page, name);
        await row.scrollIntoViewIfNeeded();
        await seesText(row, text);
        if (name === 'SPY') await row.getByRole('img', { name: new RegExp(`^H1 candles, last ${BARS[view]}: `) }).waitFor({ timeout: SETTLE_CAP_MS });
        const inside = await row.getByText(text, { exact: true }).evaluate((el) => {
          const range = document.createRange(), line = (el.closest('.split-chart') ?? el).getBoundingClientRect();
          range.selectNodeContents(el);
          const box = range.getBoundingClientRect();
          return box.top >= line.top - 1 && box.bottom <= line.bottom + 1 && box.left >= line.left - 1 && box.right <= line.right + 1;
        });
        expect(inside, `${viewport.width} px: "${text}" leaves its line`);
      }
      await priced(page);
      const faults = await page.evaluate(rowFaults);
      expect(!faults.length, `${viewport.width} px: ${faults.join('; ')}`);
    }
  },
});

// The search of the Desk while the check holds each answer of the api. The clock of the page stands still and moves only with
// `pass`. `lists` reads the favourites and the other instruments, and `changes` holds each pair of lists that the page showed.
const OTHER_WORDS = 'Other words could not be searched.';
const heldSearch = async (page) => {
  const asked = [], state = deskState();
  state['/desk'] = { instruments: [...DESK_ROWS, deskRow('GBP/USD', 'Pound Sterling', 'forex'), alpaca('AAPL', 'Apple Inc. Common Stock', 'stocks')] };
  await page.addInitScript(() => localStorage.setItem('ms-desk-favs', '["XAU/USD","DE30/EUR"]'));
  await page.clock.install();
  await openDesk(page, state);
  await page.route(/\/api\/v1\/search\?/, (route) => { asked.push({ text: new URL(route.request().url()).searchParams.get('q'), route }); });
  await page.evaluate(() => {
    const names = (scope) => [...document.querySelectorAll(`${scope} a.card.inst h3`)].map((el) => el.textContent).join();
    window.lists = () => `${names('[aria-label=Favourites]')} | ${names('main > .inst-grid')}`;
    window.changes = [window.lists()];
    new MutationObserver(() => { if (window.lists() !== window.changes.at(-1)) window.changes.push(window.lists()); }).observe(document.querySelector('main'), { childList: true, subtree: true });
  });
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
  const before = await page.evaluate(() => window.lists());
  const pass = async (ms) => { await page.clock.runFor(ms); await still(page); };
  return {
    asked, pass, before,
    type: async (text) => {
      const from = asked.length;
      await searchBox(page).fill(text);
      await pass(200);
      for (const end = Date.now() + SETTLE_CAP_MS; asked.length === from && Date.now() < end;) await page.waitForTimeout(50);
      expect(asked.at(-1)?.text === text && asked.length === from + 1, `"${text}" sends ${JSON.stringify(asked.slice(from).map((a) => a.text))}`);
      return asked.at(-1).route;
    },
    shows: async (lists, line, when) => {
      await page.waitForFunction(([want, said]) => window.lists() === want && document.querySelector('.found [role=status]').textContent === said, [lists, line], { timeout: SETTLE_CAP_MS })
        .catch(async () => { throw new Error(`${when}: the lists are "${await page.evaluate(() => window.lists())}", the line is "${await searchLine(page).textContent()}"`); });
    },
    changes: () => page.evaluate(() => JSON.stringify(window.changes)),
  };
};
const symbolsOf = (...symbols) => ({ json: { symbols } });
Object.assign(PAGE_CHECKS, {
  'an answer of the search after 100 ms changes the Desk once, in the order of the api, also with a paused bot': async (page) => {
    const s = await heldSearch(page), route = await s.type('usd');
    await s.pass(100);
    expect(await s.changes() === JSON.stringify([s.before]), `before the answer the lists were ${await s.changes()}`);
    // the api names a symbol that the Desk does not have and leaves out two that the page finds
    await route.fulfill(symbolsOf('EUR/USD', 'DE30/EUR', 'XAU/USD', 'GONE/USD', 'WTICO/USD', 'XAG/USD'));
    const want = 'Germany 40,Gold | Euro,WTI Crude Oil,Silver,US Nasdaq 100,Pound Sterling';
    await s.shows(want, '7 matches', 'after 100 ms');
    await s.pass(5000);
    expect(await s.changes() === JSON.stringify([s.before, want]), `the lists were ${await s.changes()}`);
  },
  'an answer of the search after 1 second adds its other matches at the end of each section of the Desk': async (page) => {
    const s = await heldSearch(page), route = await s.type('xa');
    const first = async () => JSON.stringify(await page.locator('.tile').evaluateAll((els) => els.slice(0, 1).map((el) => [el.querySelector('h3').textContent, el.getBoundingClientRect().toJSON()])));
    await s.pass(299);
    expect(await s.changes() === JSON.stringify([s.before]), `299 ms after the request the lists were ${await s.changes()}`);
    await s.pass(1);
    const own = 'Gold | Silver';
    await s.shows(own, '2 matches', 'without an answer');
    const place = await first();
    await s.pass(500);
    await route.fulfill(symbolsOf('EUR/USD', 'DE30/EUR', 'XAG/USD', 'XAU/USD', 'WTICO/USD'));
    const want = 'Gold,Germany 40 | Silver,Euro,WTI Crude Oil';
    await s.shows(want, '5 matches', 'after 1 second');
    expect(await first() === place, `the first instrument moved from ${place} to ${await first()}`);
    await s.pass(5000);
    expect(await s.changes() === JSON.stringify([s.before, own, want]), `the lists were ${await s.changes()}`);
    // a changed favourite moves its own instrument, and the section "Favourites" keeps its place while the text stays the same
    const star = async (name, lists, line, low) => {
      await page.getByRole('button', { name, exact: true }).click();
      await s.shows(lists, line, name);
      const tops = await page.evaluate(() => ['[aria-label=Favourites]', '.filters'].map((part) => document.querySelector(part).getBoundingClientRect().top));
      expect(tops[0] > tops[1] === low, `"${name}": the favourites are at ${tops[0]} px, the filters at ${tops[1]} px`);
    };
    await star('Remove Gold from favourites', 'Germany 40 | Silver,Gold,Euro,WTI Crude Oil', '5 matches', false);
    await star('Add Gold to favourites', want, '5 matches', false);
    // the first favourite comes with the answer, so its section stands below the instrument that already shows
    const silver = await s.type('silver');
    await s.pass(300);
    await s.shows(' | Silver', '1 match', 'without an answer and without a favourite');
    const alone = await first();
    await s.pass(500);
    await silver.fulfill(symbolsOf('XAU/USD', 'XAG/USD'));
    await s.shows('Gold | Silver', '2 matches', 'after 1 second with the first favourite');
    expect(await first() === alone, `the first instrument moved from ${alone} to ${await first()}`);
    await s.pass(60_000); // the Desk reads everything again
    await star('Add Silver to favourites', 'Silver,Gold | ', '2 matches', true);
    await star('Remove Silver from favourites', 'Gold | Silver', '2 matches', true);
    // a late answer without a favourite places nothing, so the first favourite then stands above the other instruments
    const euro = await s.type('euro');
    await s.pass(500);
    await euro.fulfill(symbolsOf('WTICO/USD'));
    await s.shows(' | Euro,WTI Crude Oil', '2 matches', 'after a late answer without a favourite');
    await star('Add WTI Crude Oil to favourites', 'WTI Crude Oil | Euro', '2 matches', false);
  },
  'the Desk says that no instrument matches only after the answer of the search': async (page) => {
    const s = await heldSearch(page), none = 'No instrument matches.';
    const cable = await s.type('cable');
    await s.pass(300);
    await s.shows(' | ', '', 'without an answer');
    expect(await addLink(page).count() === 0, 'the link to add a ticker shows before the answer');
    await cable.fulfill(symbolsOf('GBP/USD'));
    await s.shows(' | Pound Sterling', '1 match', 'after the answer');
    await (await s.type('common')).fulfill(symbolsOf());
    await s.shows(' | ', none, 'the kind of a share');
    await (await s.type('apple')).fulfill(symbolsOf());
    await s.shows(' | Apple Inc. Common Stock (AAPL, Alpaca, one exchange)', '1 match', 'the name of a company');
    await (await s.type('nowhere')).fulfill(symbolsOf());
    await s.shows(' | ', none, 'a word without a match');
    await addLink(page).waitFor({ timeout: SETTLE_CAP_MS });
    const requests = s.asked.length;
    await searchBox(page).fill('x'.repeat(61));
    await s.pass(200);
    await s.shows(' | ', none, '61 letters');
    await searchBox(page).fill('');
    await s.pass(200);
    await s.shows(s.before, '', 'an empty box');
    expect(s.asked.length === requests, '61 letters or an empty box cause a request');
  },
  'a failed or a late search keeps the matches of the Desk and says so, and an answer for an older text changes nothing': async (page) => {
    const s = await heldSearch(page);
    await (await s.type('xa')).fulfill({ status: 500, json: { error: 'down' } });
    await s.shows('Gold | Silver', `2 matches. ${OTHER_WORDS}`, 'after a failure');
    await (await s.type('nowhere')).fulfill({ json: {} });
    await s.shows(' | ', `No instrument matches. ${OTHER_WORDS}`, 'after an answer without a list');
    const held = await s.type('euro');
    await s.pass(1999);
    await s.shows(' | Euro', '1 match', 'after 1999 ms');
    await s.pass(1);
    await s.shows(' | Euro', `1 match. ${OTHER_WORDS}`, 'after 2 seconds');
    const old = await s.type('silver'), fresh = await s.type('pound');
    await fresh.fulfill(symbolsOf('GBP/USD'));
    await s.shows(' | Pound Sterling', '1 match', 'the answer for the new text');
    for (const route of [held, old]) await route.fulfill(symbolsOf('EUR/USD', 'XAG/USD')).catch(() => {}); // the page ended these requests
    await s.pass(5000);
    await s.shows(' | Pound Sterling', '1 match', 'after the answers for older texts');
  },
  'Enter on the Desk "Split" waits for the answer of the search or its failure and then opens the first match': async (page) => {
    const oil = symbolsOf('WTICO/USD', 'BCO/USD', 'ALP/USO'), own = ['Brent Crude, BCO/USD', 'WTI Crude, WTICO/USD', 'USO, Oil fund'];
    await page.clock.install();
    // a late answer moves no row, so Enter then opens the first one of the page; without an answer it does this after 2 seconds
    for (const [when, text, ms, names, answer, slug] of [['100 ms', 'oil', 100, null, oil, 'wtico-usd'], ['1 second', 'oil', 1000, own, oil, 'bco-usd'],
      ['1 second', 'cable', 1000, [], symbolsOf('GBP/USD'), 'gbp-usd'], ['2 seconds', 'oil', 1999, own, null, 'bco-usd']]) {
      await page.unrouteAll();
      await openSplit(page, splitState());
      await seesText(page, CALM);
      let held;
      await page.route(/\/api\/v1\/search\?/, (route) => { held = route; });
      await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
      await searchBox(page).fill(text);
      const asked = page.waitForRequest(/\/api\/v1\/search\?/, { timeout: SETTLE_CAP_MS }); // without the wait of the box
      await searchBox(page).press('Enter');
      await asked;
      await page.clock.runFor(ms);
      await still(page);
      const shown = await splitNames(page);
      expect(page.url() === `${BASE}/` && (names ? shown.join('|') === names.join('|') : shown.length === 64), `"${text}", ${when}: before the answer the page is ${page.url()} with ${shown}`);
      if (answer) await held.fulfill(answer);
      await page.clock.resume();
      await page.waitForURL(`${BASE}/instruments/${slug}?granularity=M5`, { timeout: SETTLE_CAP_MS }).catch(() => { throw new Error(`"${text}", ${when}: Enter opens ${page.url()}`); });
    }
  },
  'a click on a row of the Desk "Split" or in the main menu wins over an earlier Enter that still waits for the answer of the search': async (page) => {
    await page.clock.install();
    for (const [path, link] of [['/instruments/alp-uso', page.locator('.split-row > a').nth(2)], ['/portfolio', page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Portfolio', exact: true })]]) {
      await page.unrouteAll();
      // the clicked page loads until the answer is there; its prefetch waits from the start, because a prefetched page opens at once
      const answered = Promise.withResolvers(), load = (url) => url.pathname === path && url.searchParams.has('_rsc');
      await page.route(load, async (route) => { await answered.promise; await route.continue(); });
      await openSplit(page, splitState());
      await seesText(page, CALM);
      let search;
      await page.route(/\/api\/v1\/search\?/, (route) => { search = route; });
      await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
      await searchBox(page).fill('oil');
      const asked = page.waitForRequest(/\/api\/v1\/search\?/, { timeout: SETTLE_CAP_MS });
      await searchBox(page).press('Enter');
      await asked;
      await page.clock.runFor(300);
      const fourth = page.locator('.split-row').nth(3);
      await fourth.waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
      const opens = page.waitForRequest((r) => load(new URL(r.url())) && !r.headers()['next-router-prefetch'], { timeout: SETTLE_CAP_MS });
      await link.click();
      await opens;
      await search.fulfill(symbolsOf('GBP/USD')); // adds a fourth row
      await fourth.waitFor({ timeout: SETTLE_CAP_MS });
      expect(page.url() === `${BASE}/`, `the click opens ${page.url()} before the answer`);
      answered.resolve();
      await page.clock.resume();
      await page.waitForURL((url) => url.pathname === path, { timeout: SETTLE_CAP_MS }).catch(() => { throw new Error(`the click on the link to ${path} opens ${page.url()}`); });
    }
  },
});
for (const view of ['rows', 'slim', ...TILES]) PAGE_CHECKS[`the view "${view}" of the Desk "Split" has the order, the lines and the first match of the search`] = async (page) => {
  await page.clock.install();
  await storeView(page, view);
  await openSplit(page, splitState());
  await seesText(page, CALM);
  let held;
  await page.route(/\/api\/v1\/search\?/, (route) => { held = route; });
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
  for (const [text, answer, line, names] of [['nowhere', symbolsOf(), 'No instrument matches.', []], ['gold', { status: 500, json: {} }, `2 matches. ${OTHER_WORDS}`, ['Gold, XAU/USD', 'GLD, Gold fund']],
    ['oil', symbolsOf('GBP/USD', 'WTICO/USD'), '4 matches', ['Pound Sterling, GBP/USD','WTI Crude, WTICO/USD', 'Brent Crude, BCO/USD', 'USO, Oil fund']]]) {
    const asked = page.waitForRequest(/\/api\/v1\/search\?/, { timeout: SETTLE_CAP_MS });
    await searchBox(page).fill(text);
    await page.clock.runFor(200);
    await asked;
    await held.fulfill(answer);
    await seesText(page.locator('.found'), line);
    const shown = await page.locator(`:is(.split-lines, .wall).${view} .split-name`).allTextContents();
    expect(shown.join('|') === names.join('|'), `"${text}" shows ${shown}`);
  }
  await searchBox(page).press('Enter');
  await page.waitForURL(`${BASE}/instruments/gbp-usd${view === 'slim' ? '' : '?granularity=M5'}`, { timeout: SETTLE_CAP_MS });
};

for (const view of ['slim', ...TILES]) PAGE_CHECKS[`an answer of the search after 1 second moves and resizes no instrument in the columns of the view "${view}" of the Desk "Split"`] = async (page) => {
  await page.clock.install();
  await storeView(page, view);
  const state = splitState(isTiles(view) ? { 'ALP/USO': { trades: 4, wins: 1, realized: -10, agents: THREE_AGENTS } } : {});
  state['/positions'].positions = [agentPosition(7, 'ALP/USO', 'open', true)];
  if (isTiles(view)) { // the late tile is much higher than the others
    state['/portfolio'].portfolio.positions = [paper('ALP/USO')];
    state['/health'].bots = [{ combo: 'ALP/USO|M15', pause: { id: 1, reason: 'loss' } }];
  }
  await openSplit(page, state);
  for (const text of [attentionText(view), ...(isTiles(view) ? [paperText(view), 'Bot paused · M15'] : [])]) await seesText(page, text);
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1000));
  const places = (part) => page.locator(part).evaluateAll((els) => els.map((el) => { const { x, y, width, height } = el.getBoundingClientRect(); return { name: el.querySelector('strong').textContent, x, y, width, height }; }));
  const lateMatch = async (text, own, part = ITEM) => {
    const held = await holdFirst(page, /\/api\/v1\/search\?/);
    await searchBox(page).fill(text);
    await page.clock.runFor(200);
    const route = await held();
    await page.clock.runFor(300);
    await seesText(page.locator('.found'), own.length === 1 ? '1 match' : `${own.length} matches`);
    await priced(page);
    const before = await places(part);
    expect(before.map((p) => p.name).join() === own.join() && before.every((p, i) => p.y === before[0].y && (!i || p.x > before[i - 1].x)), `"${text}": without an answer the list shows ${JSON.stringify(before)}`);
    await page.clock.runFor(700);
    await route.fulfill(symbolsOf(...(own.length > 1 ? ['WTICO/USD'] : []), 'BCO/USD', 'ALP/USO'));
    await seesText(page.locator('.found'), `${own.length + 1} matches`);
    await priced(page);
    const after = await places(part), late = after.at(-1);
    expect(after.length === own.length + 1 && late.name === 'USO' && JSON.stringify(after.slice(0, -1)) === JSON.stringify(before), `"${text}": the answer changes ${JSON.stringify(before)} to ${JSON.stringify(after)}`);
    return { late, first: after[0] };
  };
  const wide = await lateMatch('crude', ['Brent Crude', 'WTI Crude']);
  if (!isTiles(view)) { // the line beside the late one gets its height, and the name in it stays at its place
    const { late, first } = await lateMatch('brent', ['Brent Crude'], `${ITEM} .split-name`);
    await seesText(splitRow(page, 'USO'), attentionText(view));
    expect(late.y === first.y, `the late name is ${JSON.stringify(late)}, the first one ${JSON.stringify(first)}`);
    return;
  }
  await page.setViewportSize(VIEWPORTS.phone);
  const narrow = await lateMatch('brent', ['Brent Crude']);
  // the late tile stands in the line of the others, except in the one column of "Big tiles" on a phone
  for (const [{ late, first }, beside] of [[wide, true], [narrow, view === 'small-tiles']]) expect((late.y === first.y) === beside && late.height >= first.height + 20, `the late tile is ${JSON.stringify(late)}, the first one ${JSON.stringify(first)}`);
};

// the instruments of two lone paper positions and of a lone agent position are not in the list of the Desk
const loneState = () => {
  const state = splitState();
  state['/portfolio'].portfolio.positions = [paper('OLD/USD'), { ...paper('GONE/USD'), id: 2 }];
  state['/positions'].positions = [agentPosition(7, 'AWAY/USD', 'open', true), agentPosition(8, 'XAG/USD', 'open', true)];
  return state;
};
for (const view of ['slim', ...TILES]) PAGE_CHECKS[`the lines of "Slim" in the view "${view}" of the Desk "Split" end at their last row after each change of the width, and fill two columns from top to bottom`] = async (page) => {
  await storeView(page, view);
  await openSplit(page, loneState(), { favs: ['DE30/EUR'] });
  await seesText(page, 'OLD/USD');
  // the widths start wide, because WebKit can keep the height of the list from its first layout when the page gets narrow
  for (const width of [1440, 390, 1440, 844, 390]) {
    await page.setViewportSize(REVIEW_SIZES.find((size) => size.width === width));
    await priced(page);
    const lists = await page.locator('.slim').evaluateAll((els) => els.map((el) => {
      const rows = [...el.children].map((row) => row.getBoundingClientRect()), { bottom } = el.getBoundingClientRect();
      return { free: bottom - Math.max(...rows.map((r) => r.bottom)), columns: new Set(rows.map((r) => r.left)).size, rows: rows.length, ordered: rows.every((r, i) => !i || (r.left === rows[i - 1].left ? r.top >= rows[i - 1].bottom - 1 : r.left > rows[i - 1].left)) };
    }));
    expect(lists.length && lists.every((l) => Math.abs(l.free) < 1 && l.ordered && l.columns === (width === 1440 && l.rows > 1 ? 2 : 1)), `${width} px: the lists are ${JSON.stringify(lists)}`);
  }
};
PAGE_CHECKS['on a phone, the tap area of each star of the Desk "Split" stays in its own row below a lone position and is 44 px high'] = async (page) => {
  await openSplit(page, loneState(), { viewport: VIEWPORTS.phone });
  await seesText(page, 'OLD/USD');
  for (const view of ['rows', 'slim']) {
    await showView(page, view);
    await priced(page);
    const stars = await page.locator('.split-row > .fav').evaluateAll((els) => els.map((el) => { const star = el.getBoundingClientRect(), row = el.parentElement.getBoundingClientRect(); return { name: el.dataset.fav, height: star.height, above: row.top - star.top, below: star.bottom - row.bottom, lone: !!el.parentElement.previousElementSibling && !el.parentElement.previousElementSibling.querySelector('.fav') }; }));
    const wrong = stars.filter((s) => s.height < 44 || s.above > 0 || s.below > 0);
    expect(stars.some((s) => s.lone) && !wrong.length, `${view}: ${stars.length} stars, these leave their row or are too low: ${JSON.stringify(wrong.slice(0, 3))}`);
  }
};

// The Desk "Split" with a clock that stands still. `arrives` gives an instrument an open paper position, which the page reads after
// an event of the stream, and `waits` tells whether "Update the order" shows.
const openCalm = async (page, { state = splitState(), ...options } = {}) => {
  await page.clock.install();
  await replaceStream(page);
  await openSplit(page, state, options);
  await seesText(page, CALM);
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 10_000)); // the last use of the list is long ago
  const { positions } = state['/portfolio'].portfolio, button = page.getByRole('button', { name: 'Update the order', exact: true });
  const read = async () => {
    await page.evaluate(() => window.stream.dispatchEvent(new MessageEvent('run', { data: '{}' })));
    await page.clock.runFor(250);
    await page.waitForFunction((n) => (document.querySelector('.split-views small')?.textContent ?? '0 ').startsWith(`${n} `), positions.length, { timeout: SETTLE_CAP_MS });
  };
  return {
    button, waits: () => button.isVisible(),
    arrives: (symbol) => { positions.push({ ...paper(symbol), id: positions.length + 1 }); return read(); },
    closes: () => { positions.pop(); return read(); }, // the newest position
  };
};
// the headings and the instruments with their places on the screen, and the first instrument below the menu
const placesOf = (page) => page.evaluate(() => {
  const edge = document.querySelector('.nav').getBoundingClientRect().bottom;
  const items = [...document.querySelectorAll(':is(.split-row, .tile):has(> .fav)')].map((el) => { const { left, top, bottom } = el.getBoundingClientRect(); return { name: el.querySelector('strong').textContent, left, top, seen: (top + bottom) / 2 > Math.max(0, edge) }; });
  return { heads: [...document.querySelectorAll('.split-list h3')].map((el) => el.textContent).join('|'), names: items.map((i) => i.name), items, first: items.find((i) => i.seen) };
});
// the instruments that stand at another place than before
const movesOf = (items, after) => items.flatMap((i) => { const now = after.items.find((n) => n.name === i.name); return now && Math.hypot(now.left - i.left, now.top - i.top) <= 1 ? [] : `${i.name} from ${i.left}, ${i.top} to ${now?.left}, ${now?.top}`; });
Object.assign(PAGE_CHECKS, {
  'the order of the Desk "Split" rests in each view while the pointer is over the list, and "Update the order" applies the waiting one': async (page) => {
    const state = splitState(), { button, waits, arrives } = await openCalm(page, { state }), need = page.getByRole('region', { name: 'Needs you', exact: true });
    for (const [i, view] of Object.keys(BARS).entries()) {
      // at the top of the page, where the text "Nothing needs you." goes away in the first view, and in the middle of it
      await showView(page, view);
      await page.evaluate((top) => scrollTo(0, top), i && 700);
      await page.mouse.move(800, 500);
      await priced(page);
      await page.clock.runFor(4000);
      const before = await placesOf(page), symbol = `ALP/S${50 - i}`, name = `S${50 - i}`;
      state['/swing-trades'].trades = [{ instrument: 'SPX500/USD', entryTime: '2026-12-29T21:00:00Z', entryPrice: 100, price: 101 }]; // a section of its own
      await arrives(symbol);
      await page.clock.runFor(60_000);
      await drained(page);
      const rests = await placesOf(page), moves = movesOf(before.items, rests);
      expect(await waits() && !moves.length && rests.names.join() === before.names.join() && rests.heads === before.heads, `${view}: the button shows: ${await waits()}, the headings change from ${before.heads} to ${rests.heads}, and these move: ${moves}`);
      expect(await splitRow(page, name).getByText(paperText(view), { exact: true }).count() === 1, `${view}: the new position does not show at its instrument`);
      await button.evaluate((el) => el.click()); // a click of the mouse would scroll to the head first
      const after = await placesOf(page);
      expect(!await waits() && after.names.indexOf(name) <= i && await need.getByText(name, { exact: true }).count() === 1 && after.heads.startsWith(`Needs you ${i + 1}|Swing trades|`), `${view}: after the button the order is ${after.heads} ${after.names}`);
      const first = movesOf([before.first], after);
      expect(i ? !first.length : await page.evaluate(() => scrollY === 0), `${view}: the first visible instrument moves: ${first}`);
    }
    // the pointer leaves the list, and the button stays for 3 seconds; then the order changes on its own
    await page.evaluate(() => scrollTo(0, 0));
    await page.mouse.move(800, 500);
    await page.clock.runFor(4000);
    await arrives('XPD/USD'); // a position without its instrument
    await page.mouse.move(2, 500);
    await page.clock.runFor(2900);
    expect(await waits() && await need.getByText('XPD/USD').count() === 0, 'the order changes less than 3 seconds after the pointer left the list');
    await page.clock.runFor(400);
    expect(!await waits() && (await splitHeads(page))[0] === 'Needs you 5' && await need.getByText('XPD/USD').count() === 1, 'the order still waits without a use of the list');
    await arrives('ALP/S21');
    expect(!await waits(), 'an order waits without a use of the list');
  },
  'an instrument in "Needs you" of the Desk "Split" passes the line of stopped prices only with "Update the order" while the list is used': async (page) => {
    const state = splitState(), { button, waits } = await openCalm(page, { state }), need = page.getByRole('region', { name: 'Needs you', exact: true });
    const order = () => need.locator('.split-row').evaluateAll((els) => els.map((el) => (el.querySelector('strong') ?? el).textContent).join('|')), LINE = 'Price data stopped for 4 instruments';
    state['/health'].degraded = [DESK_FAULT('feed_age', `stored candles are more than 3 bars behind for ${[20, 21, 22, 23].map((n) => `ALP/S${n}|M5`).join(', ')}`)];
    state['/health'].bots = [{ combo: 'BTC/USD|M15', pause: { id: 1, reason: 'loss' } }];
    await page.clock.runFor(60_000);
    await seesText(need, LINE);
    await page.mouse.move(800, 500);
    await page.clock.runFor(4000);
    await priced(page);
    const before = await placesOf(page);
    expect(await order() === `${LINE}|Bitcoin` && !await waits(), `the order is ${await order()}`);
    state['/portfolio'].portfolio.positions = [paper('BTC/USD')];
    await page.clock.runFor(60_000);
    await seesText(splitRow(page, 'Bitcoin'), paperText('rows'));
    const moves = movesOf(before.items, await placesOf(page));
    expect(await waits() && await order() === `${LINE}|Bitcoin` && !moves.length, `the button shows: ${await waits()}, the order is ${await order()}, and these move: ${moves}`);
    await button.evaluate((el) => el.click());
    expect(!await waits() && await order() === `Bitcoin|${LINE}`, `after the button the order is ${await order()}`);
    // the line stands above all tiles, so there the same change moves nothing and needs no button
    await showView(page, 'small-tiles');
    await page.mouse.move(800, 500);
    state['/portfolio'].portfolio.positions = [];
    await page.clock.runFor(60_000);
    await splitRow(page, 'Bitcoin').getByText(paperText('small-tiles'), { exact: true }).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    expect(!await waits(), 'the button shows in "Small tiles" without a change of the order');
  },
  'a position that arrives late during a load shows at once in "Needs you" of the Desk "Split", also with the pointer over the list': async (page) => {
    const state = splitState();
    await openSplit(page, state);
    await seesText(page, CALM);
    const held = await holdFirst(page, /\/api\/v1\/portfolio(?:\?|$)/);
    await page.mouse.move(2, 500);
    await page.reload({ waitUntil: 'load' });
    await splitRow(page, 'S30').waitFor({ timeout: SETTLE_CAP_MS });
    await drained(page);
    await seesText(page, CHECKING);
    await page.mouse.move(800, 500);
    state['/portfolio'].portfolio.positions = [paper('ALP/S30')];
    await (await held()).fallback();
    await seesText(page.getByRole('region', { name: 'Needs you', exact: true }), 'S30');
    expect(await page.getByRole('button', { name: 'Update the order', exact: true }).count() === 0, 'the position waits for "Update the order"');
  },
  'a tile of the Desk "Split" above the screen that changes its own height moves no visible instrument': async (page) => {
    await storeView(page, 'small-tiles');
    let off = '';
    await openCalm(page, { viewport: VIEWPORTS.phone, live: (slug) => (slug === off ? { status: 503, json: { error: OANDA_OFF, code: 'prices_off' } } : {}) });
    const heightOf = (tile) => tile.evaluate((el) => el.getBoundingClientRect().height);
    // `change` gives the tile another height, and the first visible instrument stays, except for the distance that the operator scrolls
    const stays = async (tile, text, when, change, scrolled = 0) => {
      await still(page);
      const { first } = await placesOf(page), height = await heightOf(tile);
      await change();
      await tile.getByText(text).waitFor({ state: text === `${OANDA_OFF}.` && !off ? 'detached' : 'attached', timeout: SETTLE_CAP_MS });
      await still(page);
      const moves = movesOf([{ ...first, top: first.top - scrolled }], await placesOf(page)), grown = await heightOf(tile) - height;
      expect(Math.abs(grown) > 5 && !moves.length, `${when}: the tile grows by ${grown} px, and this moves: ${moves}`);
    };
    const funds = [];
    for (const [ticker, scrolled] of [['QQQ', 0], ['USO', 60]]) funds.push({ ticker, scrolled, held: await holdFirst(page, new RegExp(`/instruments/alp-${ticker.toLowerCase()}/live\\?granularity=H1`)) });
    await frames(page).selectOption('H1'); // the timeframe that a fund does not have
    for (const { ticker, scrolled, held } of funds) {
      const tile = splitRow(page, ticker);
      await tile.evaluate((el) => scrollBy(0, el.getBoundingClientRect().bottom + 10));
      const route = await held();
      await priced(page);
      // the operator scrolls in the moment of the change, before the page draws it
      if (scrolled) await tile.evaluate((el, by) => new MutationObserver((_, seen) => { if (el.textContent.includes('has no H1')) { seen.disconnect(); scrollBy(0, by); } }).observe(el, { childList: true, subtree: true }), scrolled);
      await stays(tile, NO_CANDLES('H1'), `${ticker}, scrolled by ${scrolled} px`, () => route.fulfill({ status: 400, json: { error: 'no_timeframe', code: 'no_timeframe' } }), scrolled);
    }
    // at the end of the page, which gets longer and then shorter again
    await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
    await still(page);
    await priced(page);
    const slug = await page.locator(ITEM).evaluateAll((els) => els.filter((el) => el.getBoundingClientRect().bottom < 0).at(-1).querySelector('a').pathname.split('/').pop());
    const last = page.locator(ITEM).filter({ has: page.locator(`a[href^="/instruments/${slug}"]`) });
    await last.getByRole('img').waitFor({ timeout: SETTLE_CAP_MS });
    for (const next of [slug, '']) await stays(last, `${OANDA_OFF}.`, next ? 'longer' : 'shorter', async () => { off = next; await page.clock.runFor(31_000); });
  },
  'the text above the list of the Desk "Split" moves no row while the pointer is over the list, and never says that nothing needs the operator above "Needs you"': async (page) => {
    const state = splitState(), { button, waits, arrives, closes } = await openCalm(page, { state }), notice = page.locator('.split-notice');
    for (const viewport of REVIEW_SIZES) {
      const at = `${viewport.width} px`, y = viewport.height - 60;
      const over = async () => { await page.mouse.move(viewport.width / 2, y); await page.clock.runFor(4000); await priced(page); return placesOf(page); };
      const leave = async () => { await page.mouse.move(2, y); await page.clock.runFor(3300); };
      // the rows and the headings stay, and the text that the operator sees is `want`
      const rests = async (before, want, when) => {
        await page.clock.runFor(10_000);
        await drained(page);
        const now = await placesOf(page), moves = movesOf(before.items, now), text = await notice.isVisible() ? await notice.textContent() : '';
        expect(!moves.length && now.heads === before.heads && text === want, `${at}, ${when}: the text is "${text}", the headings are ${now.heads}, and these move: ${moves}`);
      };
      await page.setViewportSize(viewport);
      await page.evaluate(() => scrollTo(0, 0));
      await showCategory(page, 'stocks');
      let before = await over();
      await arrives('XAU/USD'); // not in this category, so no order waits
      await rests(before, '', 'a position opens elsewhere');
      expect(!await waits(), `${at}: an order waits in another category`);
      await closes();
      await rests(before, CALM, 'the position closes again');
      await arrives('XAU/USD');
      await leave();
      expect(await notice.textContent() === '', `${at}: the old text keeps its room after the rest`);
      before = await over();
      await closes();
      await rests(before, '', 'the only position closes elsewhere');
      await leave();
      await seesText(page, CALM);

      await showCategory(page, 'all');
      await arrives('XAU/USD');
      before = await over();
      expect(before.heads.startsWith('Needs you 1|'), `${at}: the headings are ${before.heads}`);
      await closes();
      if (viewport.width < 700) before.items.length = 1; // Gold loses its line about the position there, so the rows below it move up
      await rests(before, '', 'the position in "Needs you" closes');
      expect(await waits(), `${at}: no order waits`);
      await button.press('Enter');
      expect(!(await placesOf(page)).heads.includes('Needs you'), `${at}: the button does not apply the order`);
      await page.clock.runFor(4000);
      await arrives('XAU/USD');
      expect(await waits(), `${at}: after the button by a key, the pointer over the list does not hold the order`);
      await closes();
      await leave();
      await seesText(page, CALM);

      // the text about a failed read, which has two lines on a phone, shows at once and may move the rows once
      const settings = state['/settings'];
      before = await over();
      delete state['/settings'];
      await page.clock.runFor(60_000);
      await seesText(page, 'Bots could not be read. This list can be incomplete.');
      const failed = await placesOf(page);
      expect(failed.heads === before.heads && failed.names.join() === before.names.join(), `${at}: after the failed read the order changes from ${before.heads} to ${failed.heads}`);
      state['/settings'] = settings;
      await page.clock.runFor(60_000);
      await rests(failed, '', 'the bots can be read again');
      await leave();
      await seesText(page, CALM);
    }
    state['/health'].degraded = [DESK_FAULT('feed_age', `stored candles are more than 3 bars behind for ${[20, 21, 22, 23].map((n) => `ALP/S${n}|M5`).join(', ')}`)];
    await page.clock.runFor(60_000);
    await seesText(page, 'Price data stopped for 4 instruments');
    await page.mouse.move(800, 700);
    state['/health'].degraded = [];
    await page.clock.runFor(60_000);
    await seesText(page, 'Price data is back');
  },
  'on a phone the order of the Desk "Split" rests during a touch and for 3 seconds after a touch, a scroll or a key, and a choice applies it at once': async (page) => {
    const { waits, arrives } = await openCalm(page, { viewport: VIEWPORTS.phone });
    const touch = (name, touches) => page.locator('.split-row').nth(40).evaluate((el, [type, count]) => el.dispatchEvent(Object.assign(new Event(type, { bubbles: true }), { touches: Array(count).fill({}) })), [name, touches]);
    const uses = { scroll: () => page.evaluate(() => scrollBy(0, 1500)), touch: async () => { await touch('touchstart', 1); await page.clock.runFor(60_000); await touch('touchend', 0); }, key: () => page.keyboard.press('Shift') };
    for (const [i, [name, use]] of Object.entries(uses).entries()) {
      await use();
      await still(page); // the event of the scroll comes with the next frame
      const before = await placesOf(page);
      await arrives(`ALP/S${40 - i}`);
      await page.clock.runFor(2500);
      // the new position adds a line to its row, which is below the screen
      const moves = movesOf(before.items.filter((i) => i.seen && i.top < VIEWPORTS.phone.height), await placesOf(page));
      expect(await waits() && !moves.length, `${name}: the button shows: ${await waits()}, and these move: ${moves}`);
      await page.clock.runFor(600);
      const after = await placesOf(page), first = movesOf([before.first], after);
      expect(!await waits() && after.heads.startsWith(`Needs you ${i + 1}|`) && !first.length, `${name}: 3 seconds later the order is ${after.heads}, and the first visible instrument moves: ${first}`);
      await page.clock.runFor(4000); // the page scrolled to keep the place
    }
    // without a use of the list, a row above the screen first gets the line of its new position and then moves to "Needs you"
    await page.evaluate(() => scrollTo(0, 3000));
    await still(page);
    await page.clock.runFor(4000);
    const before = await placesOf(page), name = before.names[before.names.indexOf(before.first.name) - 3];
    await arrives(`ALP/${name}`);
    const after = await placesOf(page), first = movesOf([before.first], after);
    expect(!await waits() && after.heads.startsWith('Needs you 4|') && after.names.indexOf(name) < 4 && !first.length, `${name} above the screen: the order is ${after.heads}, and the first visible instrument moves: ${first}`);
    await page.clock.runFor(4000);
    await touch('touchstart', 1);
    await arrives('ALP/S30');
    expect(await waits(), 'the order changes during a touch');
    await showView(page, 'slim');
    expect(!await waits() && (await splitHeads(page))[0] === 'Needs you 5', 'a choice of the view does not apply the waiting order');
    await arrives('XAU/USD');
    await page.locator('.category').selectOption('commodities');
    expect(!await waits() && (await splitNames(page))[0] === 'Gold, XAU/USD', 'a choice of the category does not apply the waiting order');
    await page.locator('.category').selectOption('crypto');
    await mineBox(page).check();
    await arrives('BTC/USD');
    expect(!await waits() && (await splitNames(page)).join() === 'Bitcoin, BTC/USD', 'an empty list waits with its first instrument');
  },
  'the focus stays on an instrument of the Desk "Split" that moves to another section, and it leaves the button that goes away': async (page) => {
    const { button, waits } = await openCalm(page), star = splitRow(page, 'S30').locator('.fav');
    await star.press('Enter');
    expect(await waits() && await star.getAttribute('aria-pressed') === 'true', 'a favourite moves at once');
    expect(await page.getByText(CALM, { exact: true }).isVisible(), `"${CALM}" goes away while it is still true`);
    await page.clock.runFor(3300);
    expect(!await waits() && (await splitHeads(page))[0] === 'Your instruments 1' && await focused(star), 'the favourite does not move, or it loses the focus');
    await star.press('Enter');
    await button.press('Enter');
    expect(!await waits() && await focused(mineBox(page)), 'the button loses the focus');
  },
  'the way back from the page of an instrument leads to the same category, "Mine" and place of the Desk "Split", and a reload shows all instruments': async (page) => {
    const title = page.locator('.split-title h2'), stocks = SPLIT_ROWS.slice(-40);
    for (const viewport of [VIEWPORTS.desktop, VIEWPORTS.phone]) for (const back of [() => page.goBack(), () => page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Desk', exact: true }).click()]) {
      await openSplit(page, splitState(), { viewport, favs: stocks.map((r) => r.symbol) });
      await seesText(page, CALM);
      await showCategory(page, 'stocks');
      await mineBox(page).check();
      await page.evaluate(() => scrollTo(0, 1200));
      await still(page);
      const before = await placesOf(page);
      await page.locator('.split-row > a').nth(before.names.indexOf(before.first.name) + 2).click();
      await page.waitForURL(/\/instruments\/alp-s/, { timeout: SETTLE_CAP_MS });
      await page.locator('.split-desk').waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
      await back();
      await seesText(page, CALM);
      await still(page, 500); // the browser can also scroll after a step back
      const after = await placesOf(page), when = `${viewport.width} px, ${back}`, moves = movesOf(before.items, after);
      expect(await title.textContent() === 'US stocks, only mine' && await mineBox(page).isChecked() && after.names.length === 40, `${when}: the title is ${await title.textContent()}`);
      expect(!moves.length, `${when}: these move: ${moves}`);
      await page.reload({ waitUntil: 'load' });
      await seesText(page, CALM);
      expect(await title.textContent() === 'All instruments' && !await mineBox(page).isChecked() && (await splitNames(page)).length === 64, `${when}: after a reload the title is ${await title.textContent()}`);
      await page.unrouteAll();
    }
  },
  'after the way back to the Desk "Split", a turn of the wheel while a read is open keeps its own place when the answer arrives': async (page) => {
    await openSplit(page, splitState());
    await seesText(page, CALM);
    await page.evaluate(() => scrollTo(0, 1200));
    await still(page);
    const before = await placesOf(page);
    await page.locator('.split-row > a').nth(before.names.indexOf(before.first.name) + 2).click();
    await page.waitForURL(/\/instruments\//, { timeout: SETTLE_CAP_MS });
    await page.locator('.split-desk').waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    const held = await holdFirst(page, /\/api\/v1\/portfolio(?:\?|$)/);
    await page.goBack();
    const route = await held();
    await splitRow(page, before.first.name).waitFor({ timeout: SETTLE_CAP_MS });
    await still(page, 500); // the browser can also scroll after a step back
    const back = movesOf([before.first], await placesOf(page));
    expect(!back.length, `the way back does not lead to the old place: ${back}`);
    await seesText(page, CHECKING);
    const from = await page.evaluate(() => scrollY);
    await page.mouse.move(800, 500);
    await page.mouse.wheel(0, 600);
    await page.waitForFunction((y) => scrollY > y + 100, from, { timeout: SETTLE_CAP_MS });
    await still(page, 500);
    await priced(page);
    const { first } = await placesOf(page);
    expect(first.name !== before.first.name, `after the wheel the first visible instrument is still ${first.name}`);
    await seesText(page, CHECKING);
    await route.fallback();
    await seesText(page, CALM);
    await still(page);
    const moves = movesOf([first], await placesOf(page));
    expect(!moves.length, `after the late answer this moves: ${moves}`);
  },
  'the head of the Desk "Split" has room for "Update the order" beside the counter in each design, and the button moves no view control': async (page) => {
    const { waits, arrives, button } = await openCalm(page, { favs: ['XAU/USD'] });
    for (const n of [0, 1, 2, 3]) await arrives(`ALP/S${20 + n}`);
    await page.clock.resume(); // the layout check waits for frames
    await showCategory(page, 'commodities');
    const control = async () => { const view = (await viewSelect(page).isVisible()) ? viewSelect(page) : viewButton(page, 'Slim'), [{ x, y }, head] = [await view.boundingBox(), await page.locator('.split-title').boundingBox()]; return `${Math.round(x)}, ${Math.round(y - head.y)}`; };
    for (const [width, height] of [[390, 844], [700, 900], [799, 900], [800, 900], [844, 340], [900, 900], [1100, 900], [1179, 900], [1180, 900], [1440, 900]]) for (const design of ['', ...LOOKS.design]) for (const view of ['rows', 'slim']) {
      const when = `${design || 'standard'}, ${view} at ${width} px`;
      await page.setViewportSize({ width, height });
      await useDesign(page, design);
      await showView(page, view);
      const place = await control();
      // a touch without an end holds the order, and the star of an instrument changes it
      await page.locator('.split-title').dispatchEvent('touchstart');
      await splitRow(page, 'WTI Crude').locator('.fav').click();
      await button.waitFor({ timeout: SETTLE_CAP_MS });
      const faults = await page.evaluate(layoutFaults), box = await button.boundingBox(), head = await page.locator('.split-title').boundingBox();
      const free = await headRoom(page), now = await control();
      expect(box.height === 44 && head.height < (width < 700 ? 100 : 50) && now === place && free.length === (width < 1180 ? 2 : 1) && free.every((px) => px >= 0) && !faults.length, `${when}: the button is ${box.height} px high, the head ${head.height} px, beside the category and the hint ${free} px are free, the view control moves from ${place} to ${now}, ${faults}`);
      await button.click();
      expect(!await waits(), `${when}: the button does not apply the order`);
    }
  },
  'no view of the Desk "Split" cuts a name or a price or scrolls sideways at 1024 by 768, and beside the open copilot': async (page) => {
    await openSplit(page, fullState());
    await seesText(page, 'Bot paused · M15');
    const wide = SPLIT_SIZES.slice(2);
    for (const open of [false, true]) {
      if (open) await openCopilot(page);
      for (const viewport of open ? wide : wide.slice(0, 1)) for (const design of ['', ...LOOKS.design]) for (const view of Object.keys(BARS)) {
        await page.setViewportSize(viewport);
        await useDesign(page, design);
        await showView(page, view);
        await priced(page);
        const faults = [...await page.evaluate(rowFaults), ...await page.evaluate(layoutFaults)];
        expect(!faults.length, `${design || 'standard'}, ${view} at ${viewport.width} px, copilot ${open}: ${faults.join('; ')}`);
      }
    }
  },
});

// Failed reads. While `state.fails`, each read of the path answers an error; otherwise the routes set before answer it.
const READ_ERROR = 'the page read failed';
const FIRST_READ = '2026-12-22T12:05:00Z';
const failReads = async (page, path) => {
  const state = { fails: false };
  await page.route((url) => url.pathname === `/api/v1${path}`, (route) => (state.fails ? route.fulfill({ status: 500, json: { error: READ_ERROR } }) : route.fallback()));
  return state;
};
const oldData = (page) => page.getByRole('alert').filter({ hasText: 'This page shows data from' });
// the line names the first read and not the failed one, which is minutes later
const expectOldData = async (page) => {
  await oldData(page).waitFor({ timeout: SETTLE_CAP_MS });
  const at = await page.evaluate((t) => new Date(t).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), FIRST_READ);
  const text = await oldData(page).innerText();
  expect(text === `This page shows data from ${at}, because the last read failed: ${READ_ERROR}`, `the line reads ${text}`);
};
const expectErrorPage = async (page) => {
  await page.locator('main .msg.err').filter({ hasText: new RegExp(`^${READ_ERROR}$`) }).waitFor({ timeout: SETTLE_CAP_MS });
  expect(await page.locator('main h1').count() === 0 && await oldData(page).count() === 0, 'the page of a failed first read shows more than the error');
};
// The first request that matches waits until the check answers it. The returned function gives its route.
const holdFirst = async (page, url) => {
  let hold;
  const held = new Promise((resolve) => { hold = resolve; });
  await page.route(url, (route) => hold(route), { times: 1 });
  return () => held;
};
// The instrument page on M5 with one agent and typed text. The first read of the M1 page waits, and `held` gives its route.
const openTimeframes = async (page) => {
  await page.clock.install({ time: FIRST_READ });
  // 80 live M5 bars and 30 live M1 bars, so the number of bars names the timeframe
  const live = await openAlert(page, 'granularity=M5', [], { agents: [deskAgent('held', 'Test agent', 'M5')] });
  await page.route(/\/instruments\/smoke-test\/live\?granularity=M1$/, (route) => route.fulfill({ json: { ...live, candles: live.candles.slice(0, 30) } }));
  const held = await holdFirst(page, /\/instruments\/smoke-test\?granularity=M1$/);
  const shows = async (title, bars) => {
    await page.getByRole('heading', { name: `Chart · ${title}`, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await alertChart(page).and(page.locator(`[aria-label*="of ${bars} bars"]`)).waitFor({ timeout: SETTLE_CAP_MS });
  };
  await shows('M5', 80);
  const message = await openCopilot(page);
  await message.fill('Half a question');
  return { held, shows, message, m1: page.getByRole('button', { name: 'M1', exact: true }) };
};
// `start` switches the agent, and the change waits until `answer`, which expects that the next read of the page is of this timeframe.
const changeAgent = async (page) => {
  const held = await holdFirst(page, /\/api\/v1\/agents\/held$/);
  return {
    start: async () => { await page.getByRole('checkbox', { name: 'Test agent M5 agent on', exact: true }).click(); await held(); },
    answer: async (granularity) => {
      const [read] = await Promise.all([page.waitForResponse(/\/instruments\/smoke-test\?granularity=\w+$/), held().then((route) => route.fulfill({ json: {} }))]);
      expect(read.url().endsWith(`=${granularity}`), `after the agent change the page read ${read.url()}`);
    },
  };
};

Object.assign(PAGE_CHECKS, {
  'the Desk shows no positions message while a first read is pending, and shows it after a failed one': async (page) => {
    for (const path of ['/portfolio', '/positions']) {
      await openDesk(page, { ...deskState(), hang: path });
      await page.getByRole('link', { name: HEALTHY, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      expect(await page.getByText(POSITIONS_FAILED).count() === 0, `${path}: a pending read shows as failed`);
      await page.unrouteAll();
      await openDesk(page, { ...deskState(), [path]: undefined });
      await page.getByText(POSITIONS_FAILED, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      const shown = await page.getByText(path === '/portfolio' ? 'Open paper position' : 'Agent position needs attention: open it').count();
      expect(shown === 0, `${path}: a failed first read shows a position`);
      await page.unrouteAll();
    }
  },
  'a failed read of the instrument page keeps the typed text and shows the time of the last good read': async (page) => {
    await page.clock.install({ time: FIRST_READ });
    await openAlert(page, 'granularity=M5');
    const reads = await failReads(page, '/instruments/smoke-test');
    const message = await openCopilot(page);
    await message.fill('Half a question');
    reads.fails = true;
    for (let i = 0; i < 2; i++) {
      await page.clock.fastForward(120_000);
      await expectOldData(page);
    }
    expect(await message.inputValue() === 'Half a question' && await alertChart(page).count() === 1, 'the failed read removed the typed text or the chart');
    reads.fails = false;
    await page.clock.fastForward(120_000);
    await oldData(page).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    expect(await message.inputValue() === 'Half a question', 'the good read removed the typed text');
  },
  'after a timeframe click with a failed read, the page stays on the old timeframe with the typed text until a new click': async (page) => {
    const { held, shows, message, m1 } = await openTimeframes(page);
    await Promise.all([page.waitForResponse(/live\?granularity=M1$/), m1.click()]);
    await page.waitForTimeout(500);
    expect(await page.getByRole('heading', { name: 'Chart · M5', exact: true }).count() === 1 && await alertChart(page).count() === 0, 'the live M1 candles show under the M5 title');
    await (await held()).fulfill({ status: 500, json: { error: READ_ERROR } });
    await oldData(page).waitFor({ timeout: SETTLE_CAP_MS });
    await shows('M5', 80);
    await page.waitForTimeout(500);
    expect(await oldData(page).count() === 1, 'the line of the failed click goes away before the next regular read');
    expect(new URL(page.url()).search === '?granularity=M5', `the address after the failed click is ${page.url()}`);
    await message.fill('Half a question, and more');
    await page.clock.fastForward(16_000);
    await oldData(page).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    await shows('M5', 80);
    expect(await message.inputValue() === 'Half a question, and more', 'the good read after the failed click removed the typed text');
    await m1.click();
    await shows('M1', 30);
  },
  'an agent change that the api answers after a failed timeframe click keeps the old timeframe and the typed text': async (page) => {
    const { held, shows, message, m1 } = await openTimeframes(page);
    const change = await changeAgent(page);
    await m1.click();
    const read = await held();
    await change.start();
    await read.fulfill({ status: 500, json: { error: READ_ERROR } });
    await oldData(page).waitFor({ timeout: SETTLE_CAP_MS });
    await shows('M5', 80);
    await change.answer('M5');
    await oldData(page).waitFor({ state: 'detached', timeout: SETTLE_CAP_MS });
    await shows('M5', 80);
    expect(new URL(page.url()).search === '?granularity=M5', `the address after the agent change is ${page.url()}`);
    expect(await message.inputValue() === 'Half a question', 'the read after the agent change removed the typed text');
  },
  'an agent change that the api answers while the read of a clicked timeframe waits shows the clicked timeframe': async (page) => {
    const { held, shows, m1 } = await openTimeframes(page);
    const change = await changeAgent(page);
    await change.start();
    await m1.click();
    await held();
    await change.answer('M1');
    await shows('M1', 30);
  },
  'a failed read of the position page shows the time of the last good read until the next one, and an older read never replaces a newer one': async (page) => {
    await page.clock.install({ time: FIRST_READ });
    const path = targets['/positions/[id]'];
    const answer = await getJSON('/api/v1' + path);
    await page.route(BASE + '/api/v1' + path, (route) => route.fulfill({ json: answer }));
    const reads = await failReads(page, path);
    await page.goto(BASE + path, { waitUntil: 'load' });
    const stop = page.locator('.stat', { hasText: 'Stop' }).locator('.stat-v');
    await stop.getByText(String(answer.position.stop), { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    reads.fails = true;
    answer.position.stop = 12.5;
    for (let i = 0; i < 2; i++) {
      await page.clock.fastForward(120_000);
      await expectOldData(page);
    }
    expect(await stop.innerText() !== '12.5', 'the failed read changed the stop');
    reads.fails = false;
    await page.clock.fastForward(120_000);
    await stop.getByText('12.5', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    expect(await oldData(page).count() === 0, 'the line stays after a good read');

    // four reads wait, each started after the one before it
    let take;
    await page.route(BASE + '/api/v1' + path, (route) => take(route));
    const poll = async () => {
      const read = new Promise((resolve) => { take = resolve; });
      await page.clock.fastForward(10_000);
      return read;
    };
    const end = (read, value) => read.fulfill({ json: { ...answer, position: { ...answer.position, stop: value } } });
    const shows = (value) => stop.getByText(String(value), { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const first = await poll(), second = await poll(), third = await poll(), fourth = await poll();
    await end(first, 13.5);
    await shows(13.5); // although later reads have started
    await end(fourth, 14.5);
    await shows(14.5);
    // every text that the page shows from here on, so an older result that shows only for a moment counts too
    await page.evaluate(() => {
      const main = document.querySelector('main');
      window.shownTexts = [];
      new MutationObserver(() => window.shownTexts.push(main.innerText)).observe(main, { subtree: true, childList: true, characterData: true });
    });
    await end(second, 7777.5);
    await third.fulfill({ status: 500, json: { error: READ_ERROR } });
    await end(await poll(), 15.5);
    await shows(15.5);
    const texts = (await page.evaluate(() => window.shownTexts)).join('\n');
    expect(texts.includes('15.5'), 'the texts of the page were not recorded');
    expect(!texts.includes('7777.5') && !texts.includes(READ_ERROR), 'an older read replaced the result of a newer one');
  },
  'at every size the copilot stands beside the page or covers it, with a wide message field and its buttons in the window, and its bubble covers no control at the end of a page': async (page) => {
    const reply = `The setup:\n\n- a_word_without_a_place_for_a_break_${'x'.repeat(80)}\n\n| ${'A wide column | '.repeat(8)}\n|${'---|'.repeat(8)}\n| ${'value | '.repeat(8)}\n\n${'A sentence of the answer. '.repeat(40)}`;
    const answer = [{ type: 'turn', id: 'go:message:e2e' }, { type: 'tool', name: 'sentinel_news', state: 'done' }, { type: 'delta', text: reply }, { type: 'done', reply }];
    const measure = async (what, open, sizes) => {
      for (const size of sizes) {
        const at = `${what} at ${size.width} by ${size.height} px, copilot ${open ? 'open' : 'closed'}`;
        const faults = await measureLayout(page, [size]);
        expect(!faults.length, `${at}: ${faults.join('; ')}`);
        const beside = size.width >= 1024 && size.height > 500;
        if (!open) {
          if (beside) continue;
          const under = await page.evaluate(() => {
            scrollTo(0, document.documentElement.scrollHeight);
            const bubble = document.querySelector('.copilot-button').getBoundingClientRect();
            const found = [...document.querySelectorAll('.page :is(button, a[href], summary, input, select, textarea)')].filter((el) => [...el.getClientRects()]
              .some((r) => r.right > bubble.left && r.left < bubble.right && r.bottom > bubble.top && r.top < bubble.bottom)).map((el) => el.outerHTML.slice(0, 100));
            scrollTo(0, 0);
            return { found, bubble: [bubble.width, bubble.height, innerWidth - bubble.right, innerHeight - bubble.bottom].join() };
          });
          expect(!under.found.length && under.bubble === '48,48,12,12', `${at}: the bubble is at ${under.bubble} and covers ${under.found}`);
          continue;
        }
        const now = await page.evaluate(() => {
          const edges = (el) => { const { left, right, top, bottom } = el.getBoundingClientRect(); return { left, right, top, bottom }; }, box = (selector) => edges(document.querySelector(selector));
          const panel = document.querySelector('.copilot'), { paddingLeft, paddingRight } = getComputedStyle(panel);
          // the top of the questions with the conversation at its start and at its end
          const boxes = document.querySelectorAll('.copilot-body, .copilot-body .chat-log');
          const asks = [0, 1e6].map((y) => { boxes.forEach((el) => el.scrollTo(0, y)); return box('.copilot-body > .chips').top; });
          return { asks, panel: box('.copilot'), page: box('.page'), menu: box('.nav').bottom, inner: panel.clientWidth - parseFloat(paddingLeft) - parseFloat(paddingRight), parts: [box('.copilot textarea'), ...[...document.querySelectorAll('.chat-form button')].map(edges)], chart: document.querySelector('.chart-card')?.getBoundingClientRect().width ?? (location.pathname.startsWith('/instruments/') ? 0 : null) };
        });
        const said = `${at}: ${JSON.stringify(now)}`, { panel } = now;
        expect(now.parts.every((b) => b.left >= 0 && b.top >= 0 && b.right <= size.width && b.bottom <= size.height && b.bottom - b.top >= 40), said);
        // the buttons stand in one line, and a panel without the place for them beside 400 px gives the field its full inner width
        const [field, ...buttons] = now.parts, width = field.right - field.left;
        expect(buttons.length > 1 && buttons.every((b) => b.top === buttons[0].top) && (now.inner < 500 ? Math.abs(width - now.inner) <= 0.5 : width >= 400), said);
        expect(panel.right === size.width && panel.bottom === size.height, said);
        // a panel of at least 560 px keeps the questions above the field, and in a lower one they scroll with the conversation
        expect(panel.bottom - panel.top >= 560 ? now.asks[0] === now.asks[1] && now.asks[1] < now.parts[0].top : now.asks[0] > now.asks[1], said);
        if (beside) expect(now.page.right <= panel.left && Math.abs(panel.top - now.menu) <= 0.5 && (now.chart ?? 560) >= 560, said);
        else expect(panel.left === 0 && panel.top === 0, said);
      }
    };
    const goto = (path) => async () => { await stubFeed(page); await page.goto(BASE + path, { waitUntil: 'load' }); };
    const strategies = async () => { const { dialog } = await openStrategies(page, {}); await dialog.getByRole('button', { name: 'Cancel' }).click(); };
    // the next answer fills in the strategy text, with the panel beside the page or over it, and then without the panel
    const filledText = async (what) => {
      const fill = { type: 'fill', label: 'Strategy text', fields: [{ field: 'Strategy prompt', value: `Prompt of the copilot.\n${'A longer line of the text. '.repeat(20)}` }] };
      await page.route(BASE + '/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: [answer[0], fill, ...answer.slice(2)].map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
      await page.getByRole('textbox', { name: 'Message', exact: true }).fill('Add a time stop');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      await page.locator('.opened').getByText('Filled in Strategy text', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      for (const open of [true, false]) {
        if (!open) await page.getByRole('button', { name: 'Close', exact: true }).click();
        await measure(`${what} with a filled text`, open, COPILOT_SIZES);
        for (const size of COPILOT_SIZES) {
          await page.setViewportSize(size);
          const seen = await page.evaluate(() => {
            const [save, text] = document.querySelector('form:has([data-filled]) .save-filled').children;
            save.scrollIntoView({ block: 'center' });
            return [save, text].map((el) => { const { left, right, top, bottom } = el.getBoundingClientRect(); return { left, right, top, bottom }; });
          });
          expect(seen.every((b) => b.right > b.left && b.left >= 0 && b.top >= 0 && b.right <= size.width && b.bottom <= size.height) && seen[1].left >= seen[0].right,
            `the description beside Save at ${size.width} by ${size.height} px: ${JSON.stringify(seen)}`);
        }
      }
    };
    for (const [what, load] of [['the Desk', () => openDesk(page, deskState())], ['Portfolio', () => CHART_PAGES.portfolio(page)], ['Strategies', strategies], ['Runs', goto('/runs')],
      ['Alerts', () => openFeed(page)], ['Settings', () => openSettings(page)], ['Bots', () => openSettings(page, '/bots')], ['Missed decisions', goto('/runs/coverage')], ['the instrument page', () => CHART_PAGES.instrument(page)]]) {
      // the answer on the instrument page also opens a page with the longest name, and the way back keeps the line "Opened". It ends with
      // the card of a changed rule with four conditions, and the next answer has the card of a bot with an open position.
      // the answer on the Alerts page switches a rule off, so the page reads its rules again and shows the mark
      const id = 'x'.repeat(64), last = what === 'the instrument page', alerts = what === 'Alerts';
      const rule = { version: 1, instrument: 'SMOKE/TEST', timeframe: 'M5', cooldownBars: 5, mode: 'repeat', expiresAt: new Date(Date.now() + 7 * 86400e3).toISOString(), conditions: [
        { kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }, { kind: 'volume_ratio', threshold: 1.5 }, { kind: 'atr_distance', reference: 'ema50', comparator: '<=', threshold: -1.25 }, { kind: 'rsi', comparator: '<=', threshold: 30 }] };
      const old = { ...rule, mode: 'once', cooldownBars: 12, expiresAt: new Date(Date.now() + 86400e3).toISOString(), muted: true, lastFire: '2026-12-20T12:00:00Z', conditions: [
        { kind: 'extreme_distance', reference: 'low', threshold: 0.75 }, { kind: 'volume_ratio', threshold: 2.5 }, { kind: 'vwap_distance', comparator: '>=', threshold: -1.75 }, { kind: 'fresh_flip', filter: 'sell', threshold: 0 }] };
      const card = { type: 'card', id: 'card:e2e', action: 'draft_alert_rule', object: 'Alert rule 1, SMOKE/TEST M5', old, new: rule, notes: [], watched: false };
      const extra = last ? [{ type: 'open', page: 'strategies', id, label: `Strategies, ${id}` }, card] : alerts ? [{ type: 'change', id: '1', label: 'Alert rule 1, SMOKE/TEST M5', state: 'off' }] : [];
      const events = [...answer.slice(0, 2), ...extra, ...answer.slice(2)];
      await page.route(BASE + '/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: events.map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
      await load();
      await measure(what, false, COPILOT_SIZES);
      if (alerts) await page.route(RULES, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, rules: [{ ...feedRule(1, 'muted', 'sent'), muted: true, mutedByCopilot: true, reason: 'pair not watched' }] } }));
      const field = await openCopilot(page);
      await field.fill('What is the setup here?');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      await page.getByRole('log', { name: 'Conversation', exact: true }).getByText('The setup:').waitFor({ timeout: SETTLE_CAP_MS });
      if (alerts) {
        await rulesCard(page).getByText('Muted by the copilot', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        expect((await page.locator('.opened').innerText()).startsWith('Alert rule 1, SMOKE/TEST M5 was switched off.') && await page.getByRole('button', { name: 'Undo', exact: true }).count() === 1, 'the line with Undo is missing');
      }
      if (last) {
        await page.waitForURL(`${BASE}/strategies?name=${id}`, { timeout: SETTLE_CAP_MS });
        await page.getByRole('button', { name: /^Back to / }).click();
        await alertChart(page).waitFor({ timeout: SETTLE_CAP_MS });
        expect((await page.locator('.opened').innerText()).startsWith(`Opened Strategies, ${id}`), 'the line "Opened" is missing');
        const off = { type: 'card', id: 'card:bot', action: 'switch_bot', object: 'SMOKE/TEST M5', old: 'on', new: 'off', notes: ['The open long position stays open. Entry 63.20, stop 62.80, target 64.10. '
          + 'Its stop and target are still checked at each completed bar. The bot makes no decision about it any more, so only its stop, its target or a safety limit closes it.'] };
        const second = [{ type: 'turn', id: 'go:message:e2e-bot' }, off, { type: 'done', reply: 'The card shows the change.' }];
        await page.route(BASE + '/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: second.map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
        await field.fill('Switch the bot off');
        await page.getByRole('button', { name: 'Send', exact: true }).click();
        await page.getByRole('form', { name: 'Switch a bot off', exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
      }
      await measure(what, true, COPILOT_SIZES);
      for (const size of last ? COPILOT_SIZES : []) for (const [name, controls] of [['Alert rule change', 3], ['Switch a bot off', 2]]) {
        // each control of the card can scroll into the window, and the layout holds before and while the card is shown
        const faults = await measureLayout(page, [size]);
        const form = page.getByRole('form', { name, exact: true });
        // a table is as wide as its card, and each text fits in its cell or line
        const wide = await form.evaluate((el) => [el, ...el.querySelectorAll('th, td, div')].filter((box) => box.scrollWidth > box.clientWidth).map((box) => box.textContent));
        expect(!wide.length, `the card "${name}" at ${size.width} by ${size.height} px is too narrow for: ${wide.join('; ')}`);
        const seen = await form.evaluate((el) => [...el.querySelectorAll('input, button')].map((el) => {
          el.scrollIntoView({ block: 'center' });
          const { left, right, top, bottom } = el.getBoundingClientRect(), at = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
          return { left, right, top, bottom, free: el === at };
        }));
        faults.push(...await page.evaluate(layoutFaults));
        expect(!faults.length && seen.length === controls && seen.every((b) => b.free && b.left >= 0 && b.top >= 0 && b.right <= size.width && b.bottom <= size.height), `the card "${name}" at ${size.width} by ${size.height} px: ${JSON.stringify(seen)} ${faults.join('; ')}`);
      }
      const unnamed = await page.evaluate(unnamedControls), low = await page.evaluate(lowControls);
      expect(!unnamed.length && !low.length, `${what}: controls without a name or too low: ${[...unnamed, ...low].join('; ')}`);
      if (what === 'Strategies') await filledText(what);
      if (!last) await page.unrouteAll();
    }
    // the instrument page stays open for the other designs
    for (const design of LOOKS.design) {
      await page.evaluate((value) => { document.documentElement.dataset.design = value; }, design);
      const sizes = [VIEWPORTS.phone, { width: 1280, height: 800 }, { width: 1728, height: 1000 }];
      await measure(design, true, sizes);
      await copilotButton(page).click();
      await measure(design, false, sizes);
      await copilotButton(page).click();
    }
  },
  'at every size the buttons of the message field stay apart, and the bar and the strip of a voice conversation stand in the window': async (page) => {
    const voice = await replaceVoice(page);
    const measure = async (what, selector, count) => {
      for (const size of COPILOT_SIZES) {
        const faults = await measureLayout(page, [size]);
        const parts = await page.evaluate((s) => [...document.querySelectorAll(s)].map((el) => {
          const { left, right, top, bottom } = el.getBoundingClientRect();
          return { left, right, top, bottom, free: el.contains(document.elementFromPoint((left + right) / 2, (top + bottom) / 2)) };
        }), selector);
        expect(!faults.length && parts.length === count && parts.every((b, i) => b.free && b.left >= 0 && b.top >= 0 && b.right <= size.width && b.bottom <= size.height
          && b.bottom - b.top >= 40 && (!i || b.left - parts[i - 1].right >= 8 && b.top === parts[i - 1].top && b.bottom === parts[i - 1].bottom)),
        `${what} at ${size.width} by ${size.height} px: ${JSON.stringify(parts)} ${faults.join('; ')}`);
      }
    };
    await CHART_PAGES.instrument(page);
    await openCopilot(page);
    await measure('Voice, Mic and Send', '.chat-form button', 3);
    await voice.start();
    await voice.get({ type: 'question', text: 'What is the setup here? '.repeat(20), page: 'instrument', id: '' }, 600, { type: 'done', reply: 'A sentence of the answer. '.repeat(40) });
    await page.locator('.voice-bar').getByText('Speaking', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await measure('the bar', '.voice-bar button', 2);
    await measure('the frame of the bar', '.voice-bar', 1);
    // the page that the answer opens closes the panel, and the strip has its widest state: "Speaking" with Stop and a card
    await page.setViewportSize(VIEWPORTS.phone);
    await voice.get({ type: 'question', text: 'Remember it', page: 'instrument', id: '' }, { type: 'open', page: 'instrument', id: 'SMOKE/TEST M5', label: 'Smoke test, M5' },
      { type: 'card', id: 'm', action: 'save_memory', object: 'Memory', old: null, new: 'Wait', notes: [] }, 600, { type: 'done', reply: 'The card shows it.' });
    await page.locator('.voice-strip').getByText('A card needs your click. Open the copilot.', { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    await measure('the strip', '.voice-strip button', 2);
    await measure('the frame of the strip', '.voice-strip', 1);
    for (const path of ['/instruments/smoke-test?granularity=M5', '/catalogue']) {
      await page.evaluate((to) => window.next.router.push(to), path);
      await page.waitForURL(BASE + path, { timeout: SETTLE_CAP_MS });
      for (const size of COPILOT_SIZES) {
        await page.setViewportSize(size);
        const at = await page.evaluate(() => {
          const box = (el) => el.getBoundingClientRect(), strip = document.querySelector('.voice-strip'), bubble = box(document.querySelector('.copilot-button'));
          const top = innerHeight - box(strip).bottom;
          scrollTo(0, document.documentElement.scrollHeight);
          const { left, right, bottom } = box(strip), end = Math.max(...[...document.querySelectorAll('main > *')].map((el) => box(el).bottom));
          const wide = [strip, ...strip.querySelectorAll('*')].some((el) => el.scrollWidth > el.clientWidth + 1 && el.clientWidth);
          const covers = right > bubble.left && left < bubble.right && box(strip).top < bubble.bottom && bottom > bubble.top;
          const free = box(strip).top - end;
          scrollTo(0, 0);
          return { top, bottom: innerHeight - bottom, free, wide, covers };
        });
        expect(Math.abs(at.top - 12) <= 0.5 && Math.abs(at.bottom - 12) <= 0.5 && at.free >= 0 && !at.wide && !at.covers, `the strip on ${path} at ${size.width} by ${size.height} px: ${JSON.stringify(at)}`);
      }
    }
  },
  'beside the copilot a page has the layout of a window that is as wide as the page': async (page) => {
    await CHART_PAGES.instrument(page);
    const layout = () => page.evaluate(async () => {
      for (let i = 0; i < 3; i++) await new Promise(requestAnimationFrame);
      return { page: document.querySelector('.page').getBoundingClientRect().width, layout: [getComputedStyle(document.querySelector('.desk')).gridTemplateColumns, getComputedStyle(document.querySelector('main')).padding, document.querySelector('.chart-card svg[role="img"]').getBoundingClientRect().height].join(' | ') };
    });
    for (const [width, columns] of [[1728, 2], [1440, 1]]) {
      const height = 1000;
      await page.setViewportSize({ width, height });
      const alone = await layout();
      await openCopilot(page);
      const beside = await layout();
      await copilotButton(page).click();
      await page.setViewportSize({ width: beside.page, height });
      const narrow = await layout();
      expect(beside.page === width - 440 && beside.layout === narrow.layout && beside.layout !== alone.layout, `${width} px: ${JSON.stringify({ alone, beside, narrow })}`);
      expect(beside.layout.split(' | ')[0].split(' ').length === columns, `${width} px: the columns are ${beside.layout}`);
    }
    await page.unrouteAll();
    const day = '2026-01-02T03:0';
    await page.route(/\/api\/v1\/decision-coverage\?/, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { expected: 1, successful: 1, failed: 0, missing: 0, unknown: 0, late: 0, rows: [{ asOf: `${day}0:00Z`, outcome: 'successful', deadline: `${day}5:00Z`, journalAt: `${day}4:00Z`, delay: '-1m0s', late: false, expiredRuns: 0 }] } }));
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(BASE + '/runs/coverage', { waitUntil: 'load' });
    for (const [name, value] of [['instrument', 'WTICO/USD'], ['granularity', 'M5'], ['first', `${day}0`], ['through', `${day}5`], ['cadence', '60'], ['afterClose', '0']]) await page.locator(`input[name="${name}"]`).fill(value);
    await page.getByRole('button', { name: 'Check', exact: true }).click();
    await page.locator('tbody td').first().waitFor({ timeout: SETTLE_CAP_MS });
    const form = () => page.evaluate(() => `${getComputedStyle(document.querySelector('.stat').parentElement).gridTemplateColumns.split(' ').length} columns, row ${getComputedStyle(document.querySelector('tbody tr')).display}`);
    const wide = await form();
    await openCopilot(page);
    const narrow = await form();
    expect(wide === '6 columns, row table-row' && narrow === '3 columns, row block', `Missed decisions has ${wide} alone and ${narrow} beside the copilot`);
    const faults = await measureLayout(page, [{ width: 1024, height: 768 }]);
    expect(!faults.length, faults.join('; '));
  },
  'an unknown instrument, position, run and address show the page "not found" from the first frame in German with that language stored, else in English': async (page) => {
    const errors = [];
    // WebKit reports a prefetch of the menu that the next address cancels
    page.on('pageerror', (e) => { if (!/^Fetch API cannot load .* due to access control checks/.test(String(e))) errors.push(String(e)); });
    page.on('console', (m) => { if (m.type() === 'error') errors.push(`${m.text()} ${m.location().url}`); });
    page.on('response', (r) => { if (r.status() >= 400) errors.push(`HTTP ${r.status()}: ${r.url()}`); });
    // keeps the language and the title of each state of the page, so an English text before the German one is seen
    await page.addInitScript(() => {
      window.shown = new Set();
      new MutationObserver(() => {
        const title = document.querySelector('h1')?.textContent;
        if (title) window.shown.add(`${document.documentElement.lang}: ${title}`);
      }).observe(document, { childList: true, subtree: true, characterData: true });
    });
    for (const [lang, ...cases] of [
      ['en', ['/instruments/no-such', 'Instrument not found', 'No instrument matches this address.', 'Back to the desk', '/'], ['/positions/999999', 'Position not found', 'No position matches this address.', 'Back to the desk', '/'],
        ['/runs/999999', 'Run not found', 'No run matches this address.', 'Back to runs', '/runs'], ['/no-such-page', 'Page not found', 'No page matches this address.', 'Back to the desk', '/']],
      ['de', ['/instruments/no-such', 'Instrument nicht gefunden', 'Kein Instrument passt zu dieser Adresse.', 'Zurück zum Desk', '/'], ['/positions/999999', 'Position nicht gefunden', 'Keine Position passt zu dieser Adresse.', 'Zurück zum Desk', '/'],
        ['/runs/999999', 'Lauf nicht gefunden', 'Kein Lauf passt zu dieser Adresse.', 'Zurück zu den Läufen', '/runs'], ['/no-such-page', 'Seite nicht gefunden', 'Keine Seite passt zu dieser Adresse.', 'Zurück zum Desk', '/']],
    ]) {
      if (lang !== 'en') await page.evaluate((value) => localStorage.setItem('ms-language', value), lang);
      for (const [path, title, text, back, to] of cases) {
        errors.length = 0;
        await page.goto(BASE + path, { waitUntil: 'load' });
        await page.getByRole('heading', { name: title, exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
        await page.locator('main').getByText(text, { exact: true }).waitFor();
        const href = await page.locator('main').getByRole('link', { name: back, exact: true }).getAttribute('href');
        const shown = await page.evaluate(() => [...window.shown]);
        expect(href === to && shown.join() === `${lang}: ${title}`, `${path} links to ${href} and showed ${shown.join()}`);
        // the document of an unknown address itself answers 404
        const faults = errors.filter((e) => path !== '/no-such-page' || !e.includes('404') || !e.endsWith(path));
        expect(!faults.length, `${path}: ${faults.join('; ')}`);
      }
    }
  },
  'a failed first read of the instrument page and of the position page shows the error page, and the link back shows there and after a good read': async (page) => {
    for (const [path, back, href] of [['/instruments/smoke-test', '← Desk', '/'], [targets['/positions/[id]'], '← Portfolio', '/portfolio']]) {
      const reads = await failReads(page, path), link = page.locator(`main a[href="${href}"]`).getByText(back, { exact: true });
      reads.fails = true;
      await page.goto(BASE + path, { waitUntil: 'load' });
      await expectErrorPage(page);
      expect(await link.count() === 1, `the error page of ${path} has no link ${back}`);
      reads.fails = false;
      await page.reload({ waitUntil: 'load' });
      await page.locator('main h1').waitFor({ timeout: SETTLE_CAP_MS });
      expect(await link.count() === 1, `${path} has no link ${back}`);
    }
  },
});

mkdirSync(OUT, { recursive: true });
for (const f of readdirSync(OUT)) if (f === 'failures.jsonl' || f.endsWith('.png')) rmSync(join(OUT, f), { force: true });
const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
try {
  for (const [vp, viewport] of Object.entries(VIEWPORTS)) {
    for (const theme of THEMES) {
      const context = await browser.newContext({ viewport, colorScheme: theme });
      const measured = vp === 'desktop' && theme === 'light'; // a theme changes only colours, so one pass measures the layout
      let note = () => {}; // records against the page under check; set per page below
      await context.route(STUBBED, (route) => {
        const req = route.request();
        const path = new URL(req.url()).pathname.slice('/api/v1'.length);
        const key = stubKey(req.method(), path);
        if (!(key in fixture)) {
          note(`no fixture for ${key}`);
          return route.fulfill({ status: 501, json: { error: `no fixture for ${key}` } });
        }
        return route.fulfill({ status: 200, json: fixture[key] });
      });
      for (const [route, path] of Object.entries(targets)) {
        const problems = [];
        const page = await context.newPage();
        let open = true;
        // page listeners bind this page's recorder: an event delivered after the loop moves on stays with this page
        const record = (msg) => { if (open) problems.push(msg); };
        note = record;
        page.on('pageerror', (e) => record(`page error: ${e.message}`));
        page.on('console', (m) => { if (m.type() === 'error') record(`console error: ${m.text()}`); });
        const inflight = new Set();
        // set on every tracked request event: a stubbed request can start and finish between two poll ticks
        let quietSince = Date.now();
        const tracked = (r) => {
          const p = new URL(r.url()).pathname;
          return p.startsWith('/api/v1/') && p !== '/api/v1/stream';
        };
        page.on('request', (r) => {
          if (tracked(r)) { inflight.add(r); quietSince = Date.now(); }
          if (route === '/catalogue' && new URL(r.url()).pathname.startsWith('/api/')) record(`the catalogue requested ${r.method()} ${r.url()}`);
        });
        page.on('requestfinished', (r) => {
          if (tracked(r)) { inflight.delete(r); quietSince = Date.now(); }
        });
        page.on('requestfailed', (r) => {
          if (tracked(r)) { inflight.delete(r); quietSince = Date.now(); }
          if (new URL(r.url()).pathname.startsWith('/api/v1/')) record(`request failed: ${r.method()} ${r.url()} ${r.failure()?.errorText ?? ''}`);
        });
        page.on('response', (r) => {
          if (r.status() >= 400 && new URL(r.url()).pathname.startsWith('/api/v1/')) record(`HTTP ${r.status()}: ${r.request().method()} ${r.url()}`);
        });
        try {
          const res = await page.goto(BASE + path, { waitUntil: 'load' });
          if (!res || res.status() !== 200) note(`navigation answered ${res?.status()}`);
          // networkidle never settles here: the pages poll and hold an EventSource
          const deadline = Date.now() + SETTLE_CAP_MS;
          quietSince = Date.now();
          while (inflight.size || Date.now() - quietSince < QUIET_MS) {
            if (Date.now() > deadline) {
              note(`settle timeout: /api/v1 requests still in flight after ${SETTLE_CAP_MS} ms: ${[...inflight].map((r) => `${r.method()} ${r.url()}`).join(', ')}`);
              break;
            }
            if (inflight.size) quietSince = Date.now();
            await new Promise((ok) => setTimeout(ok, 50));
          }
          const found = await page.evaluate((recovery) => {
            // the visible text, the tooltips, the names for a screen reader, and the title and description of the document
            const texts = [document.body.innerText, document.title, document.querySelector('meta[name=description]')?.content ?? '',
              ...[...document.querySelectorAll('[title], [aria-label]')].flatMap((el) => [el.getAttribute('title') ?? '', el.getAttribute('aria-label') ?? ''])].join('\n');
            return { texts, scrollWidth: document.documentElement.scrollWidth, innerWidth, contractError: document.body.innerText.includes(recovery) };
          }, CONTRACT_RECOVERY);
          for (const line of found.texts.split('\n')) {
            const rest = line.replace(STORED_ENGINE, '');
            if (/engine/i.test(route === '/runs/[id]' ? rest.replace(SNAPSHOT_SOURCE, '') : rest)) note(`the page names an engine: ${line}`);
          }
          if (/nothing is traded/i.test(found.texts)) note('the page says that nothing is traded');
          if (found.contractError) note(`contract error shown: the page did not parse an api response`);
          if (found.scrollWidth > found.innerWidth) note(`horizontal overflow: scrollWidth ${found.scrollWidth} > ${found.innerWidth}`);
          for (const u of await page.evaluate(unnamedControls)) note(`control without an accessible name: ${u}`);
          for (const low of await page.evaluate(lowControls)) note(`control too low: ${low}`);
          if (measured) for (const fault of await measureLayout(page)) note(fault);
        } catch (e) {
          note(`check aborted: ${e.message}`);
        }
        open = false;
        const label = `${route} ${vp} ${theme}${measured ? `, layout at ${LAYOUT_SIZES.map((s) => `${s.width} by ${s.height}`).join(', ')} px` : ''}`;
        if (problems.length) {
          failed++;
          const shot = join(OUT, `${route.replace(/[^a-z0-9]+/gi, '_')}-${vp}-${theme}.png`);
          await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
          appendFileSync(join(OUT, 'failures.jsonl'), JSON.stringify({ route, path, theme, viewport: vp, width: viewport.width, problems, screenshot: shot }) + '\n');
          console.log(`FAIL ${label} (${path})`);
          for (const p of problems) console.log(`     ${p}`);
        } else {
          console.log(`ok   ${label} (${path})`);
        }
        await page.close();
      }
      await context.close();
    }
  }
  // Label checks: the state labels show the server's values as words.
  {
    const context = await browser.newContext({ viewport: VIEWPORTS.desktop });
    for (const [i, { path, text, exact }] of TEXT_CHECKS.entries()) {
      const page = await context.newPage();
      try {
        await page.goto(BASE + path, { waitUntil: 'load' });
        await page.getByText(text, { exact }).first().waitFor({ timeout: SETTLE_CAP_MS });
        console.log(`ok   ${path} shows "${text}"`);
      } catch (e) {
        failed++;
        const shot = join(OUT, `label_${i}_${path.replace(/[^a-z0-9]+/gi, '_')}-desktop-light.png`);
        await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
        appendFileSync(join(OUT, 'failures.jsonl'), JSON.stringify({ route: 'state label', path, theme: 'light', viewport: 'desktop', width: VIEWPORTS.desktop.width, problems: [`"${text}" not shown: ${e.message}`], screenshot: shot }) + '\n');
        console.log(`FAIL ${path} shows "${text}": ${e.message}`);
      }
      await page.close();
    }
    await context.close();
  }

  for (const [i, [label, check]] of Object.entries(PAGE_CHECKS).entries()) {
    const context = await browser.newContext({ viewport: VIEWPORTS.desktop });
    await noSuggestions(context);
    const page = await context.newPage();
    try {
      await check(page);
      console.log(`ok   ${label}`);
    } catch (e) {
      failed++;
      const shot = join(OUT, `page_check_${i}-desktop-light.png`);
      await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
      appendFileSync(join(OUT, 'failures.jsonl'), JSON.stringify({ route: label, path: page.url(), theme: 'light', viewport: 'desktop', width: VIEWPORTS.desktop.width, problems: [e.message], screenshot: shot }) + '\n');
      console.log(`FAIL ${label}: ${e.message}`);
    }
    await context.close();
  }
} finally {
  await browser.close();
}
const total = appRoutes.length * Object.keys(VIEWPORTS).length * THEMES.length + TEXT_CHECKS.length + Object.keys(PAGE_CHECKS).length;
console.log(failed ? `${failed} of ${total} page checks failed; artifacts in ${OUT}` : `all ${total} page checks passed`);
if (failed) process.exitCode = 1;
