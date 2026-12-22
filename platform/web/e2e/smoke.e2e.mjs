// Route-family smoke of the built console. It drives every page under app/ in WebKit at a
// desktop and a phone width, in light and dark, against a running console (next start) that
// proxies /api/v1 to an isolated Go API. Engine-backed routes are answered from
// fixtures/engine.json inside the browser, so no engine process runs. Label checks read the mode chip
// on / and /runs and the execution text, snapshot source and proposal text on the run page. One more check answers one
// run detail with a malformed body and expects the compatibility error on the run page. The catalogue checks read
// touch sizes, focus outlines, running animations and api requests; the archive checks drive the confirmation
// dialog of /strategies with the keyboard against stubbed strategy routes. The tab check drives the history tabs of the
// instrument page, and three layout checks measure the run chart labels, the card gap on /runs and the version buttons.
// The monitor check answers the health route and reads the Monitor pass stat and the condition chips on /runs.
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

const here = dirname(fileURLToPath(import.meta.url));
const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
// the checks run once no /api/v1 request (the long-lived stream aside) has been in flight for QUIET_MS
const QUIET_MS = 500;
const SETTLE_CAP_MS = 15000;
const VIEWPORTS = { desktop: { width: 1440, height: 900 }, phone: { width: 390, height: 844 } };
const THEMES = ['light', 'dark'];
// the recovery line of every contract error; an unstubbed page that shows it failed to parse an api response
const CONTRACT_RECOVERY = 'Rebuild and restart the console and the api from one commit.';
const fixture = JSON.parse(readFileSync(join(here, 'fixtures/engine.json'), 'utf8'));

const getJSON = async (path) => {
  const res = await fetch(BASE + path);
  if (!res.ok) throw new Error(`GET ${path} answered ${res.status}`);
  return res.json();
};

// Every route family under app/ with a page.tsx, mapped to a concrete URL from the seeded data.
const ROUTES = {
  '/': async () => '/',
  '/alerts': async () => '/alerts',
  '/catalogue': async () => '/catalogue',
  '/evaluation': async () => '/evaluation',
  '/instruments/[slug]': async () => '/instruments/smoke-test',
  '/portfolio': async () => '/portfolio',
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
console.log(`console ${BASE} answered 200; /api/v1/health reports an online worker`);

const targets = Object.fromEntries(await Promise.all(Object.entries(ROUTES).map(async ([k, f]) => [k, await f()])));

// engine-backed paths below /api/v1: the engine proxy and the instrument routes the API forwards to the engine
const ENGINE = /^https?:\/\/[^/]+\/api\/v1\/(?:engine\/|instruments\/[^/]+\/(?:live|price|news)(?:\?|$))/;
const stubKey = (method, path) => `${method} ${path.replace(/^\/instruments\/[^/]+\//, '/instruments/*/')}`;

const runPath = targets['/runs/[id]'];
// the seeded flip run succeeded, so its detail page has a validation, an engine snapshot and the mock proposal
const TEXT_CHECKS = [
  { path: '/', text: 'Shadow · agents advise, nothing is traded', exact: true },
  { path: '/runs', text: 'Shadow · agents advise, nothing is traded', exact: true },
  { path: runPath, text: 'not executed', exact: false },
  // "engine" shows in many places; the frozen snapshot card ends its Taken line with the source
  { path: runPath, text: /· engine$/, exact: false },
  { path: runPath, text: 'follow the sell flip; stop beyond the supertrend line, target 1.5R', exact: false },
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
    if (key === 'GET /strategies') return route.fulfill({ json: { strategies: [{ name: 'alpha', activeVersion: 2, versions: 3, agents: 0, updatedAt: '2026-11-20T11:40:00Z', archived }] } });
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
  'history tabs move with Left, Right, Home and End': async (page) => {
    await page.route(ENGINE, (route) => {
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
  'run chart labels with five-digit prices fit at phone width': async (page) => {
    const detail = await getJSON('/api/v1' + runPath);
    detail.run.proposal = { action: 'open', side: 'short', stop: 25120.4, target: 24780.6 };
    detail.run.legacyDecision = { action: 'open', side: 'short', stop: 25190.4, target: 24650.6 };
    detail.snapshot.payload.quote = { last: 25010.5 };
    await page.route(BASE + '/api/v1' + runPath, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: detail }));
    await page.setViewportSize(VIEWPORTS.phone);
    await page.goto(BASE + runPath, { waitUntil: 'load' });
    const chart = page.locator('.chart-card svg[role="img"]');
    for (const text of ['agent stop 25120.4', 'agent target 24780.6', 'engine stop 25190.4', 'engine target 24650.6', 'entry 25010.5']) await chart.getByText(text, { exact: true }).waitFor({ timeout: SETTLE_CAP_MS });
    const cut = await chart.evaluate((svg) => {
      const right = svg.getBoundingClientRect().right;
      return [...svg.querySelectorAll('text')].map((t) => [t.textContent, t.getBoundingClientRect().right - right]).filter(([, over]) => over > 0);
    });
    expect(!cut.length, `labels past the right edge, in px: ${JSON.stringify(cut)}`);
  },
  'runs page keeps the gap under the pipeline health card': async (page) => {
    await page.goto(BASE + '/runs', { waitUntil: 'load' });
    const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Pipeline health' }) });
    await card.waitFor({ timeout: SETTLE_CAP_MS });
    const gap = await card.evaluate((el) => el.nextElementSibling.getBoundingClientRect().top - el.getBoundingClientRect().bottom);
    expect(Math.abs(gap - 16) < 0.5, `the gap is ${gap} px`);
  },
  'monitor pass is red exactly while the monitor_overdue chip shows': async (page) => {
    let answer;
    await page.route(BASE + '/api/v1/health', (route) => route.fulfill({ json: { ...health, ...answer } }));
    const overdue = [{ name: 'monitor_overdue', detail: 'the position monitor has not judged every open position for over 2 minutes; stops and targets may be missed' }];
    const none = { configured: false, reachable: false };
    const unseeded = { engine: none, bots: [], halted: null };
    const noEngine = { engine: none, bots: undefined, halted: undefined };
    const engine = { engine: { configured: true, reachable: true }, bots: undefined, halted: undefined };
    for (const [state, degraded, lastPassAgeSeconds, want] of [
      [unseeded, overdue, 300, 'stat bad|5 min ago|paper account not seeded|monitor overdue'],
      [noEngine, overdue, null, 'stat bad|none yet|no engine configured|monitor overdue'],
      [engine, overdue, 300, 'stat bad|5 min ago|open positions not judged|monitor overdue'],
      [unseeded, [], 5, 'stat|5 s ago|runs every 15 s|No degraded conditions'],
      [engine, [], 45, 'stat|45 s ago|runs every 15 s|No degraded conditions'],
    ]) {
      answer = { ...state, degraded, monitor: { intervalSeconds: 15, lastPassAgeSeconds } };
      await page.goto(BASE + '/runs', { waitUntil: 'load' });
      const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Pipeline health' }) });
      const stat = card.locator('.stat').filter({ hasText: 'Monitor pass' });
      await stat.waitFor({ timeout: SETTLE_CAP_MS });
      const read = await stat.evaluate((el) => [el.className.trim(), ...['.stat-v', '.stat-h'].map((c) => el.querySelector(c).textContent)]);
      const got = [...read, ...await card.locator('.chip').allTextContents()].join('|');
      expect(got === want, `the stat and the chips read ${got}, want ${want}`);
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

mkdirSync(OUT, { recursive: true });
for (const f of readdirSync(OUT)) if (f === 'failures.jsonl' || f.endsWith('.png')) rmSync(join(OUT, f), { force: true });
const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
try {
  for (const [vp, viewport] of Object.entries(VIEWPORTS)) {
    for (const theme of THEMES) {
      const context = await browser.newContext({ viewport, colorScheme: theme });
      let note = () => {}; // records against the page under check; set per page below
      await context.route(ENGINE, (route) => {
        const req = route.request();
        const path = new URL(req.url()).pathname.slice('/api/v1'.length);
        const key = stubKey(req.method(), path);
        if (!(key in fixture)) {
          note(`unstubbed engine route ${key}`);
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
            const unnamed = [...document.querySelectorAll('a[href], button, input:not([type=hidden]), select, textarea, [role=button], [role=link]')]
              .filter((el) => el.checkVisibility() && !named(el))
              .map((el) => el.outerHTML.slice(0, 120));
            return { unnamed, scrollWidth: document.documentElement.scrollWidth, innerWidth, contractError: document.body.innerText.includes(recovery) };
          }, CONTRACT_RECOVERY);
          if (found.contractError) note(`contract error shown: the page did not parse an api response`);
          if (found.scrollWidth > found.innerWidth) note(`horizontal overflow: scrollWidth ${found.scrollWidth} > ${found.innerWidth}`);
          for (const u of found.unnamed) note(`control without an accessible name: ${u}`);
          if (route === '/catalogue' && vp === 'phone') {
            const controls = await page.locator('main').locator('button, select, textarea, input:not([type=checkbox])').filter({ visible: true }).all();
            if (!controls.length) note('no control to measure');
            for (const c of controls) {
              const box = await c.boundingBox();
              if (box.width < 24 || box.height < 24) note(`control smaller than 24 by 24: ${box.width} by ${box.height} ${await c.evaluate((el) => el.outerHTML.slice(0, 120))}`);
            }
          }
        } catch (e) {
          note(`check aborted: ${e.message}`);
        }
        open = false;
        const label = `${route} ${vp} ${theme}`;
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
