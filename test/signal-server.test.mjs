import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, writeFileSync, chmodSync, readFileSync, existsSync } from 'node:fs';
import { spawn, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { PROVIDER_DEFAULT_MODEL, storeCandles, recordSignal, sendNotification, withDb } from '../scripts/supertrend.mjs';
import { buildServer, writeSettings, maskedSettings, chartData, chatSystemFor, warnLegacyLaunchAgent } from '../scripts/signal-server.mjs';
import { mkdirSync } from 'node:fs';

const INSTRUMENT = 'WTICO/USD';

function series(closes, startMs = Date.parse('2026-07-22T08:00:00Z')) {
  return closes.map((close, i) => ({
    time: new Date(startMs + i * 300000).toISOString(),
    open: close, high: close + 0.2, low: close - 0.2, close, volume: 10, complete: true,
  }));
}

function fixtureDb(dir) {
  const dbPath = join(dir, 'db.sqlite');
  const closes = [...Array(30).fill(100), ...Array.from({ length: 30 }, (_, i) => 100 - i)];
  const candles = series(closes);
  storeCandles(dbPath, INSTRUMENT, 'M5', candles);
  const sig = candles[40];
  recordSignal(dbPath, INSTRUMENT, 'M5', { time: sig.time, signal: 'sell', price: sig.close }, 42);
  return { dbPath, sigTime: sig.time };
}

async function withServer(dir, fn) {
  const { dbPath, sigTime } = fixtureDb(dir);
  const settingsPath = join(dir, 'settings.json');
  const server = buildServer({ dbPath, settingsPath, fetcher: null });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${server.address().port}`;
  try {
    await fn({ base, sigTime, settingsPath, dbPath });
  } finally {
    server.close();
  }
}

// Mirrors bot.mjs's journalBot DDL/insert (not exported) — just enough to seed
// a decision row for the matching logic under test.
function seedDecision(dbPath, { instrument = INSTRUMENT, granularity = 'M5', at, action = 'hold', reasoning = 'held' } = {}) {
  withDb(dbPath, (db) => {
    db.exec('CREATE TABLE IF NOT EXISTS bot_journal (id INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT NOT NULL, action TEXT NOT NULL, position_id INTEGER, reason TEXT, context TEXT)');
    db.prepare('INSERT INTO bot_journal (at, action, position_id, reason, context) VALUES (?,?,NULL,?,?)')
      .run(at, 'decision', reasoning, JSON.stringify({ instrument, granularity, event: 'flip', decision: { action, reasoning } }));
  });
}

test('modal chrome (#56): every dialog closes via a top-right X; settings render as tabs with plumbing in the Advanced tab (#108)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    // #108: memories/gates are consolidated into settings TABS. The per-combo
    // bot stays its own per-view modal (instrument-specific), so three dialogs
    // remain: portfolio, the tabbed settings modal, and the bot modal.
    for (const id of ['pfdlg', 'cfgdlg', 'botdlg']) {
      const start = page.indexOf('<dialog id="' + id + '"');
      assert.ok(start >= 0, id + ' dialog exists');
      const end = page.indexOf('</dialog>', start);
      assert.ok(end > start, id + ' dialog is closed');
      const dlg = page.slice(start, end);
      assert.ok(dlg.includes('class="dlg-x"'), id + ' has a top-right X');
      assert.ok(!/<button[^>]*>\s*close\s*<\/button>/i.test(dlg.replace(/class="dlg-x"[^>]*>×/, '')), id + ' has no bottom close button');
    }
    // the removed standalone dialogs are gone (global config only); the per-combo
    // bot modal stays — bot config is instrument-specific, not global settings.
    for (const id of ['memdlg', 'gatedlg']) {
      assert.ok(!page.includes('<dialog id="' + id + '"'), id + ' standalone dialog removed (now a settings tab)');
    }
    assert.ok(page.includes('<dialog id="botdlg"'), 'per-view bot modal stays (instrument-specific, not a global tab)');
    assert.ok(!page.includes('dlg-close'), 'legacy bottom close style gone');
    assert.match(page, /const CFG_TABS = /, 'settings render as tabbed sections (#108)');
    // one pin for the whole settings-tab set (gates + notes share ONE tab; the
    // pre-#167 separate Gates/Memories pair stays collapsed), so a tab change
    // has exactly one assertion to update
    assert.match(page, /const CFG_TABS = \[\['llm', 'LLM provider'\], \['news', 'News provider'\], \['global', 'Gates & notes'\], \['adv', 'Advanced'\]\]/, 'settings tabs: llm, news, gates & notes, adv');
    assert.ok(page.includes('id="gatesTabs"') && page.includes('id="memAddBtn"'), 'gates/notes markup ships in the page');
    // the panel's controls auto-save per action, so the panel is a SIBLING of the
    // batched-Save form — inside it, its min/max weight inputs would gate the
    // form's constraint validation and silently abort a settings Save
    assert.match(page, /<form id="cfg"><\/form>[\s\S]*?<div id="cfgGlobal"/, 'the gates/notes panel markup follows the closed <form id="cfg">, not nested in it');
    assert.ok(!page.includes("['bot', 'Bot']"), 'bot is NOT a global settings tab (per-view modal)');
    assert.match(page, /\['news', 'News provider'/, 'News provider tab exists');
    assert.match(page, /flatPanel\('adv', ADV_FIELDS\)/, 'plumbing lives in the Advanced tab');
    assert.ok(page.includes("['port'") && page.includes("['instrument'"), 'launch-config plumbing present in ADV_FIELDS');
    assert.ok(page.includes("['NEWSAPI_AI_KEY', 'password']"), 'NewsAPI.ai key is a masked field in the News tab');
    assert.ok(page.includes("['watchers'"), 'watchers stays a settings field');
    // #99: provider/model live in the contextual LLM panel now, not flat fields
    assert.ok(page.includes('id="f-provider"') || page.includes('f-provider'), 'provider select rendered in the LLM panel');
    assert.ok(page.includes('llmFieldsFor') && page.includes('__model'), 'model binds per-provider in the contextual panel');
  });
});

test('header structure: two rows — pfMini right-clusters on row 1, watch bell live in hdr2 after the selects (#63)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    const hdr = page.slice(page.indexOf('<header id="topbar">'), page.indexOf('</header>'));
    const hdr2 = hdr.slice(hdr.indexOf('<span id="hdr2">'));
    assert.ok(hdr.indexOf('id="pfMini"') < hdr.indexOf('id="pfBtn"'), 'insights precede the portfolio button on row 1');
    assert.ok(hdr.indexOf('id="pfBtn"') < hdr.indexOf('id="cfgbtn"'), 'settings is the last row-1 control');
    assert.ok(hdr.indexOf('id="cfgbtn"') < hdr.indexOf('id="hdr2"'), 'row 2 comes after all row-1 controls');
    // #166: the ad-hoc bot button is gone — selects (+ watch bell) stay permanently
    // in hdr2. #170: indicators moved out of the header into a chart-corner popover.
    assert.ok(hdr2.includes('id="watchBtn"') && hdr2.indexOf('id="instSel"') < hdr2.indexOf('id="watchBtn"'), 'watch bell sits in hdr2 after the selects');
    assert.ok(!hdr2.includes('id="indbar"'), 'indicators no longer live in the header (moved to the chart popover, #170)');
    const auto = /margin-left:\s*auto/;
    assert.ok(!auto.test(page.match(/#cfgbtn[^{]*\{[^}]*\}/)[0]), 'single auto-margin: only pfMini pushes the right cluster');
    assert.match(page.match(/#pfMini \{[^}]*\}/)[0], auto);
  });
});

test('GET / serves the self-contained chart page', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const res = await fetch(base + '/');
    assert.equal(res.status, 200);
    const html = await res.text();
    assert.ok(html.includes('<canvas'), 'has chart canvas');
    assert.ok(html.includes('<dialog id="cfgdlg"'), 'settings live in a dialog, hidden by default');
    assert.ok(html.includes('id="cfgbtn"'), 'gear button opens the settings modal');
    assert.ok(html.includes('id="instSel"') && html.includes('id="granSel"'), 'instrument + granularity selectors in the header');
    assert.ok(!/src=["']http/.test(html), 'no external assets');
  });
});

test('GET /api/chart honours an optional count and ignores an invalid one', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const n = async (q) => (await (await fetch(`${base}/api/chart${q}`)).json()).candles.length;
    const all = await n('');
    assert.equal(all, 60, 'the default window holds every fixture candle');
    assert.equal(await n('?count=10'), 10, 'count narrows the window');
    assert.equal(await n('?count=5000'), all, 'a huge count still serves every candle');
    for (const bad of ['0', '-3', '2.5', 'abc', '']) assert.equal(await n(`?count=${bad}`), all, `count=${bad} keeps the default window`);
  });
});

test('GET /api/chart returns candles, supertrend, and the deep-linked signal', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, sigTime }) => {
    const d = await (await fetch(`${base}/api/chart?t=${encodeURIComponent(sigTime)}`)).json();
    assert.equal(d.instrument, INSTRUMENT);
    assert.ok(d.candles.length > 30, 'window around the signal');
    assert.ok(Date.parse(d.candles[d.candles.length - 1].time) >= Date.parse(sigTime) + 19 * 300000, 'deep-link window extends to the newest stored candle, not signal+36 bars');
    assert.ok(d.supertrend.length > 0, 'supertrend overlay computed');
    assert.equal(d.signal.time, sigTime);
    assert.equal(d.signal.signal, 'sell');
    assert.ok(d.signals.length >= 1, 'history included');
    // history rows carry both outcomes (30-min + held-to-reversal)
    assert.ok('adverseOutcomePct' in d.signals[0], 'signals carry the to-reversal outcome');
    // history is scoped to the visible candle window
    const from = Date.parse(d.candles[0].time);
    const to = Date.parse(d.candles[d.candles.length - 1].time);
    assert.ok(d.signals.every((s) => Date.parse(s.time) >= from && Date.parse(s.time) <= to), 'history scoped to the chart window');
    assert.ok(Array.isArray(d.instruments) && d.instruments.includes(INSTRUMENT), 'instrument list served for the selector');
  });
});

test('signal history: /api/signals paginates older signals; page ships the load-more button + to-reversal column', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, sigTime }) => {
    // /api/signals returns outcome-annotated signals; before=<sigTime> pages older
    const all = await (await fetch(`${base}/api/signals?instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M5&limit=50`)).json();
    assert.ok(all.ok && Array.isArray(all.signals), 'signals endpoint returns a list');
    if (all.signals.length) assert.ok('adverseOutcomePct' in all.signals[0], 'paginated rows carry the to-reversal outcome');
    const older = await (await fetch(`${base}/api/signals?instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M5&before=${encodeURIComponent(sigTime)}&limit=10`)).json();
    assert.ok(older.ok && older.signals.every((s) => Date.parse(s.time) < Date.parse(sigTime)), 'before=<t> returns only older signals');
    // served page wiring
    const page = await (await fetch(base + '/')).text();
    assert.ok(page.includes('id="histMore"'), 'load-more button ships');
    assert.ok(page.includes('to reversal') && page.includes('function fmtOutcome('), 'to-reversal column + outcome formatter present');
    assert.ok(page.includes('#chatForm { display: flex') && /#chatForm \{[^}]*max-width: none/.test(page), 'chat form is not capped by the settings-form max-width (right-align fix)');
  });
});

test('settings round-trip: unknown keys rejected, secrets masked and preserved, atomic file', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, settingsPath }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ provider: 'pi', OPENAI_API_KEY: 'sk-secret', NEWSAPI_AI_KEY: 'nai-secret', port: 9000, PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'po-tok-secret', PUSHOVER_USER: 'po-user-secret' }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.provider, 'pi');
    assert.equal(got.activeProvider, 'pi', 'resolved provider surfaced');
    // The settings UI labels the model field with each provider's default. It
    // used to hold its own copy of that table, which silently went stale the
    // moment a default changed — telling the operator the wrong model would be
    // used. Serving the real table is what keeps the two from disagreeing.
    assert.deepEqual(got.providerDefaultModels, PROVIDER_DEFAULT_MODEL, 'provider defaults served from the source table, never a UI-side duplicate');
    // A stray double comma in the SETTINGS_KEYS literal leaves an array hole,
    // and the read/write loops iterate it with for...of, which yields undefined
    // for a hole and then probes s[undefined]. Cheap to leave, invisible to
    // every other test, so assert the shape directly.
    assert.ok(!Object.prototype.hasOwnProperty.call(got, 'undefined'), 'no key named "undefined" leaks from an array hole in SETTINGS_KEYS');
    assert.equal(got.port, 9000);
    assert.equal(got.OPENAI_API_KEY, '•••', 'secret masked on read');
    assert.equal(got.NEWSAPI_AI_KEY, '•••', 'NewsAPI.ai key is a secret — masked on read (write-only)');
    assert.equal(got.PUSHOVER_ENABLED, '1', 'PUSHOVER_ENABLED is a plain toggle, not a secret — not masked (AC10)');
    assert.equal(got.PUSHOVER_TOKEN, '•••', 'Pushover token masked on read — never echoed back (AC10)');
    assert.equal(got.PUSHOVER_USER, '•••', 'Pushover user key masked on read — never echoed back (AC10)');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).OPENAI_API_KEY, 'sk-secret', 'secret stored');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).NEWSAPI_AI_KEY, 'nai-secret', 'NewsAPI.ai key stored');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).PUSHOVER_TOKEN, 'po-tok-secret', 'Pushover token stored');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).PUSHOVER_USER, 'po-user-secret', 'Pushover user key stored');

    // Re-saving the masked value must not clobber the stored secret.
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ OPENAI_API_KEY: '•••', NEWSAPI_AI_KEY: '•••', PUSHOVER_TOKEN: '•••', PUSHOVER_USER: '•••', model: 'x' }) });
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).OPENAI_API_KEY, 'sk-secret');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).NEWSAPI_AI_KEY, 'nai-secret', 'masked re-save keeps the stored NewsAPI.ai key');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).PUSHOVER_TOKEN, 'po-tok-secret', 'masked re-save keeps the stored Pushover token round-trip (AC10)');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).PUSHOVER_USER, 'po-user-secret', 'masked re-save keeps the stored Pushover user key round-trip (AC10)');

    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ nope: 1 }) });
    assert.equal(res.status, 400);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: 'not json' });
    assert.equal(res.status, 400);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ port: 'abc' }) });
    assert.equal(res.status, 400);
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).provider, 'pi', 'rejected writes never corrupt the file');
  });
});

test('settings round-trip: GNEWS_KEY is masked write-only, GNEWS_MODE/INSTRUMENTS/REQUEST_BUDGET persist', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, settingsPath }) => {
    let res = await fetch(`${base}/api/settings`, {
      method: 'POST',
      body: JSON.stringify({ GNEWS_KEY: 'gnews-secret', GNEWS_MODE: 'shadow', GNEWS_INSTRUMENTS: 'WTICO/USD', GNEWS_REQUEST_BUDGET: 2500 }),
    });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.GNEWS_KEY, '•••', 'GNews key is a secret — masked on read (write-only)');
    assert.equal(got.GNEWS_MODE, 'shadow');
    assert.equal(got.GNEWS_INSTRUMENTS, 'WTICO/USD');
    assert.equal(got.GNEWS_REQUEST_BUDGET, 2500);
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).GNEWS_KEY, 'gnews-secret', 'GNews key stored');

    // Re-saving the masked value must not clobber the stored secret.
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ GNEWS_KEY: '•••', GNEWS_MODE: 'auto' }) });
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).GNEWS_KEY, 'gnews-secret', 'masked re-save keeps the stored GNews key');
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).GNEWS_MODE, 'auto', 'a non-masked field in the same request still updates');
  });
});

test('chartData with no t returns the latest signal; empty db yields empty shapes', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath } = fixtureDb(dir);
  const d = await chartData(dbPath, INSTRUMENT, { fetcher: null });
  assert.equal(d.signal.signal, 'sell');
  const empty = await chartData(join(dir, 'fresh.sqlite'), INSTRUMENT, { fetcher: null });
  assert.deepEqual(empty.candles, []);
  assert.equal(empty.signal, null);
});

test('chartData: the windowed history includes a volume-impulse row alongside the flip, but `latest`/`signal` stay flip-only', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath, sigTime } = fixtureDb(dir);
  // An impulse recorded AFTER the flip (newest row of any kind) must not steal
  // `latest`/`signal`/isLatestSignal — those stay the flip.
  const closes = [...Array(30).fill(100), ...Array.from({ length: 30 }, (_, i) => 100 - i)];
  const impulseCandle = series(closes)[45];
  recordSignal(dbPath, INSTRUMENT, 'M5', { time: impulseCandle.time, signal: 'buy', price: impulseCandle.close }, null, 'volume-impulse');

  const d = await chartData(dbPath, INSTRUMENT, { fetcher: null });
  assert.equal(d.signal.time, sigTime, 'the shown/latest signal is still the flip, not the newer impulse row');
  assert.equal(d.isLatestSignal, true);
  // the windowed history table (`signals`) is the kinds:'all' scope — both rows show up
  const kinds = new Set(d.signals.map((s) => s.kind));
  assert.ok(kinds.has('supertrend-flip') && kinds.has('volume-impulse'), 'both kinds present in the delivered history');
});

test('stale data triggers a live refresh through the injected fetcher; fetch failure serves stale', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath } = fixtureDb(dir); // fixture times are hours old -> stale
  const fresh = series([200, 201], Date.now() - 600000).map((c) => ({ ...c, complete: true }));
  fresh[1] = { ...fresh[1], complete: false }; // the forming candle
  let calls = 0;
  const d = await chartData(dbPath, INSTRUMENT, { fetcher: async () => { calls++; return fresh; } });
  assert.equal(calls, 1, 'stale db pulled live candles once');
  assert.equal(d.quote.last, 201, 'forming candle drives the quote');
  assert.equal(d.quote.partial, true, 'quote marked partial');
  assert.equal(d.candles[d.candles.length - 1].partial, true, 'forming candle shown on the chart tail');
  // Second call inside the gate window: no re-fetch, but the cached forming candle still serves.
  const d2b = await chartData(dbPath, INSTRUMENT, { fetcher: async () => { calls++; return []; } });
  assert.equal(calls, 1, 'gate window prevents a second upstream fetch');
  assert.equal(d2b.quote.last, 201, 'cached forming candle still drives the quote while the gate is closed');
  assert.equal(d2b.quote.partial, true);
  // #154: the freshness stamp is the UPSTREAM retrieval time. A gate-closed
  // response re-serves a cached tail, so it must keep the ORIGINAL fetch time —
  // restamping it would let the UI claim data is fresher than it is.
  assert.equal(typeof d.quote.fetchedAt, 'number', 'live fetch stamps a retrieval time');
  assert.equal(d2b.quote.fetchedAt, d.quote.fetchedAt, 'gate-closed re-serve keeps the original fetch time');
  // Failure path: stale again with a throwing fetcher still serves stored data.
  const dir2 = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath: db2 } = fixtureDb(dir2);
  const d2 = await chartData(db2, INSTRUMENT, { fetcher: async () => { throw new Error('offline'); } });
  assert.equal(d2.quote.last, 71, 'stale view beats none');
  // …but it must not be dressed up as live: no partial flag, no freshness stamp
  // that the UI would render as a recent update (#154).
  assert.ok(!d2.quote.partial, 'failed fetch is not presented as a live forming candle');
  assert.equal(d2.quote.fetchedAt, undefined, 'failed fetch carries no freshness stamp');
});

test('chartData (#201): live-fetch and gate-closed ticks serve the SAME candle count (no sub-gate poll jitter)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath } = fixtureDb(dir); // 60 stored M5 bars, hours old -> stale
  // Upstream returns a complete bar NOT yet stored (newer than the fixture)
  // plus a forming tail — the mergeFetched path that used to grow the window.
  const nowMs = Date.now();
  const fresh = series([200, 201], nowMs - 600000);
  fresh[1] = { ...fresh[1], complete: false };
  const count = 20;
  const d1 = await chartData(dbPath, INSTRUMENT, { count, fetcher: async () => fresh });
  const d2 = await chartData(dbPath, INSTRUMENT, { count, fetcher: async () => { throw new Error('must not fetch: gate closed'); } });
  assert.equal(d1.candles.length, d2.candles.length,
    'alternating fetch/gated polls must not change the served bar count (chart x-axis jitter)');
  assert.equal(d1.candles.length, count + 1, 'count complete bars + the forming tail');
  assert.equal(d1.candles[d1.candles.length - 1].partial, true);
  assert.equal(d2.candles[d2.candles.length - 1].partial, true, 'gate-closed tick still carries the cached tail');
  // Content parity, not just length: the gate carries this tick's pending
  // completes, so both paths serve the identical union even before the
  // deferred persistence lands — same left edge, same supertrend seed.
  assert.deepEqual(d2.candles.map((c) => c.time), d1.candles.map((c) => c.time),
    'fetch and gated ticks serve the identical window, edge to edge');
});

test('deep-link windows never merge a discontinuous present-day island (renders as a giant gap)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath, sigTime } = fixtureDb(dir); // 60 stored M5 bars around sigTime, hours old -> stale, live fetch fires
  const granMs = 300000;
  // Live fetch returns PRESENT bars hours past the deep-linked window, plus a forming one.
  const island = series([300, 301, 302], Date.now() - 3 * granMs);
  island[2] = { ...island[2], complete: false };
  const d = await chartData(dbPath, INSTRUMENT, { t: sigTime, fetcher: async () => island });
  let maxDelta = 0;
  for (let i = 1; i < d.candles.length; i++) {
    maxDelta = Math.max(maxDelta, Date.parse(d.candles[i].time) - Date.parse(d.candles[i - 1].time));
  }
  assert.ok(maxDelta <= 2 * granMs,
    `historical window must stay contiguous — merged island would show as a ${Math.round(maxDelta / 60000)}min hole`);
  assert.ok(!d.candles.some((c) => c.close >= 300), 'none of the island bars leak into the deep-link window');
  // Contiguous fresh bars still extend the window: bars starting right after its end merge in.
  const dir2 = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath: db2, sigTime: sig2 } = fixtureDb(dir2);
  const d2pre = await chartData(db2, INSTRUMENT, { t: sig2, fetcher: null });
  const end2 = Date.parse(d2pre.candles[d2pre.candles.length - 1].time);
  const ext = series([150, 151], end2 + granMs);
  const d2 = await chartData(db2, INSTRUMENT, { t: sig2, fetcher: async () => ext });
  assert.ok(d2.candles.some((c) => c.close === 151), 'contiguous fresh bars still extend a deep-link window');
});

test('writeSettings validates directly (unit)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 's.json');
  assert.throws(() => writeSettings(p, [1]), /JSON object/);
  assert.throws(() => writeSettings(p, { port: 0 }), /port/);
  writeSettings(p, { provider: 'none' });
  assert.equal(maskedSettings(p).provider, 'none');
  writeSettings(p, { provider: '' }); // empty deletes
  assert.equal(maskedSettings(p).provider, undefined);
});

// --- #195: cycleMinutes / uiRefreshSeconds settings validation ---
test('writeSettings: cycleMinutes/uiRefreshSeconds accept a valid per-granularity map', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 's.json');
  writeSettings(p, { cycleMinutes: { M1: 1, M5: 5 }, uiRefreshSeconds: { M1: 3, M5: 10 } });
  assert.deepEqual(maskedSettings(p).cycleMinutes, { M1: 1, M5: 5 });
  assert.deepEqual(maskedSettings(p).uiRefreshSeconds, { M1: 3, M5: 10 });
  writeSettings(p, { cycleMinutes: '' }); // empty deletes
  assert.equal(maskedSettings(p).cycleMinutes, undefined);
});

test('writeSettings: cycleMinutes rejects a non-object, an unknown-shaped granularity key, or a value < 1', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 's.json');
  assert.throws(() => writeSettings(p, { cycleMinutes: 'M1:1' }), /cycleMinutes must be an object/);
  assert.throws(() => writeSettings(p, { cycleMinutes: [1] }), /cycleMinutes must be an object/);
  assert.throws(() => writeSettings(p, { cycleMinutes: { foo: 1 } }), /cycleMinutes key 'foo' must be a granularity/);
  assert.throws(() => writeSettings(p, { cycleMinutes: { M1: 0 } }), /cycleMinutes\['M1'\] must be an integer >= 1/);
  assert.throws(() => writeSettings(p, { cycleMinutes: { M1: 1.5 } }), /cycleMinutes\['M1'\] must be an integer >= 1/);
});

test('writeSettings: uiRefreshSeconds rejects a value < 2 (its own floor, distinct from cycleMinutes\' 1)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 's.json');
  writeSettings(p, { uiRefreshSeconds: { M1: 2 } }); // 2 is the floor: accepted
  assert.deepEqual(maskedSettings(p).uiRefreshSeconds, { M1: 2 });
  assert.throws(() => writeSettings(p, { uiRefreshSeconds: { M1: 1 } }), /uiRefreshSeconds\['M1'\] must be an integer >= 2/);
});

test('sendNotification: explicit notifierBin is authoritative — used when present, SUPPRESSES when missing (no phantom osascript)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const argsFile = join(dir, 'args.txt');
  const notifier = join(dir, 'terminal-notifier');
  writeFileSync(notifier, `#!/bin/sh\necho "$@" > ${argsFile}\n`);
  chmodSync(notifier, 0o755);

  sendNotification('WTI SELL @ 88.0', 'http://127.0.0.1:8787/?t=x', { notifierBin: notifier });
  const args = readFileSync(argsFile, 'utf8');
  assert.ok(args.includes('-open http://127.0.0.1:8787/?t=x'), args);
  assert.ok(args.includes('WTI SELL @ 88.0'), args);

  // Explicitly configured but MISSING → deliberate suppression: no osascript
  // fallback (this is how tests silence notifications; the old fallback made
  // every test run pop phantom AppleScript notifications with fixture numbers).
  const fakeOsa = join(dir, 'osascript');
  writeFileSync(fakeOsa, `#!/bin/sh\necho osascript-called > ${join(dir, 'osa.txt')}\n`);
  chmodSync(fakeOsa, 0o755);
  const prevPath = process.env.PATH;
  process.env.PATH = `${dir}:${prevPath}`;
  try {
    sendNotification('msg', 'http://x', { notifierBin: join(dir, 'missing') });
    assert.ok(!existsSync(join(dir, 'osa.txt')), 'no osascript fallback for a configured-but-missing notifier');
  } finally {
    process.env.PATH = prevPath;
  }
});

test('sendNotification: MS_NO_NOTIFY suppresses unconfigured fallbacks but not an explicitly-configured existing notifierBin (#71)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const fakeOsa = join(dir, 'osascript');
  writeFileSync(fakeOsa, `#!/bin/sh\necho osascript-called > ${join(dir, 'osa.txt')}\n`);
  chmodSync(fakeOsa, 0o755);
  const prevPath = process.env.PATH;
  const prevGuard = process.env.MS_NO_NOTIFY;
  process.env.PATH = `${dir}:${prevPath}`;
  process.env.MS_NO_NOTIFY = '1';
  try {
    // Nothing configured → suppressed, no candidate (terminal-notifier/osascript) spawn.
    sendNotification('WTI SELL @ 88.0', 'http://x', {});
    assert.ok(!existsSync(join(dir, 'osa.txt')), 'MS_NO_NOTIFY blocks the unconfigured osascript fallback');

    // Explicitly configured + existing (a recorder fixture) → still delivered.
    const argsFile = join(dir, 'args.txt');
    const notifier = join(dir, 'terminal-notifier');
    writeFileSync(notifier, `#!/bin/sh\necho "$@" > ${argsFile}\n`);
    chmodSync(notifier, 0o755);
    sendNotification('WTI SELL @ 88.0', 'http://127.0.0.1:8787/?t=x', { notifierBin: notifier });
    assert.ok(readFileSync(argsFile, 'utf8').includes('WTI SELL @ 88.0'), 'a configured, existing notifierBin still delivers under MS_NO_NOTIFY');
  } finally {
    process.env.PATH = prevPath;
    if (prevGuard === undefined) delete process.env.MS_NO_NOTIFY; else process.env.MS_NO_NOTIFY = prevGuard;
  }
});

function fakeBin(dir, name, script) {
  const p = join(dir, name);
  writeFileSync(p, `#!/bin/sh\n${script}\n`);
  chmodSync(p, 0o755);
  return p;
}

// Pushover settings that would otherwise fire a real curl POST: a missing
// notifierBin (defense in depth — no local notification either), and a
// shadowed `curl` recorder on PATH so sendNotification's real
// execFileSync('curl', …) call never reaches a real binary of that name.
function pushoverFixture(dir, curlScript) {
  fakeBin(dir, 'curl', curlScript);
  const prevPath = process.env.PATH;
  process.env.PATH = `${dir}:${prevPath}`;
  return () => { process.env.PATH = prevPath; };
}

test('sendNotification + Pushover: MS_NO_NOTIFY suppresses it structurally, even fully configured (AC9) — this is how every other test in the suite proves no test ever pushes', () => {
  assert.equal(process.env.MS_NO_NOTIFY, '1', 'the whole suite runs under MS_NO_NOTIFY — sanity-check the premise');
  const dir = mkdtempSync(join(tmpdir(), 'ss-po-'));
  const curlLog = join(dir, 'curl.log');
  const restorePath = pushoverFixture(dir, `echo "ARGV $@" >> ${curlLog}\ncat >> ${curlLog}\nexit 0`);
  try {
    sendNotification('WTI SELL @ 88.0', 'http://x', {
      notifierBin: join(dir, 'missing-notifier'),
      PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'tok', PUSHOVER_USER: 'usr',
    });
    assert.ok(!existsSync(curlLog), 'curl is never invoked under MS_NO_NOTIFY, regardless of Pushover config');
  } finally { restorePath(); }
});

test('sendNotification + Pushover: disabled is byte-identical to today — no curl call (AC1)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-po-'));
  const curlLog = join(dir, 'curl.log');
  const restorePath = pushoverFixture(dir, `echo "ARGV $@" >> ${curlLog}\ncat >> ${curlLog}\nexit 0`);
  const prevGuard = process.env.MS_NO_NOTIFY;
  delete process.env.MS_NO_NOTIFY; // prove the OFF-by-default behavior itself, not the structural guard
  try {
    sendNotification('WTI SELL @ 88.0', 'http://x', { notifierBin: join(dir, 'missing-notifier') }); // PUSHOVER_ENABLED unset
    assert.ok(!existsSync(curlLog), 'no PUSHOVER_ENABLED means no HTTP call at all');
  } finally {
    restorePath();
    if (prevGuard === undefined) delete process.env.MS_NO_NOTIFY; else process.env.MS_NO_NOTIFY = prevGuard;
  }
});

test('sendNotification + Pushover: enabled+configured posts the field shape AND the local notification still fires (AC2/AC3)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-po-'));
  const curlLog = join(dir, 'curl.log');
  const restorePath = pushoverFixture(dir, `echo "ARGV $@" >> ${curlLog}\ncat >> ${curlLog}\nexit 0`);
  const prevGuard = process.env.MS_NO_NOTIFY;
  delete process.env.MS_NO_NOTIFY;
  try {
    const notifierArgs = join(dir, 'notifier-args.txt');
    const notifier = fakeBin(dir, 'terminal-notifier', `echo "$@" > ${notifierArgs}`);
    sendNotification('WTI SELL @ 88.0', 'https://desk.example/?t=x', {
      notifierBin: notifier,
      PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'tok', PUSHOVER_USER: 'usr',
    });
    assert.ok(readFileSync(notifierArgs, 'utf8').includes('WTI SELL @ 88.0'), 'the local notification still fires — push is additive, not a replacement');
    const curlArgv = readFileSync(curlLog, 'utf8');
    // the body arrives on stdin (form-encoded), so argv carries no payload at all
    assert.match(curlArgv, /-d @-/, 'body posted on stdin, nothing sensitive in argv');
    assert.match(curlArgv, /token=tok\b/, 'token reached curl (via the recorded stdin body)');
    assert.match(curlArgv, /user=usr\b/);
    assert.match(curlArgv, /message=WTI\+SELL\+%40\+88\.0/);
    assert.match(curlArgv, /title=market-signals/);
    assert.match(curlArgv, /url=https%3A%2F%2Fdesk\.example%2F%3Ft%3Dx/);
  } finally {
    restorePath();
    if (prevGuard === undefined) delete process.env.MS_NO_NOTIFY; else process.env.MS_NO_NOTIFY = prevGuard;
  }
});

test('sendNotification + Pushover: a curl failure never throws, never blocks the local notification, and the token/user never leak into the caught error (AC4/AC6)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-po-'));
  const restorePath = pushoverFixture(dir, 'exit 22'); // curl -f treats a non-2xx as failure
  const prevGuard = process.env.MS_NO_NOTIFY;
  delete process.env.MS_NO_NOTIFY;
  const stderrChunks = [];
  const realWrite = process.stderr.write.bind(process.stderr);
  process.stderr.write = (chunk, ...rest) => { stderrChunks.push(String(chunk)); return realWrite(chunk, ...rest); };
  try {
    const notifierArgs = join(dir, 'notifier-args.txt');
    const notifier = fakeBin(dir, 'terminal-notifier', `echo "$@" > ${notifierArgs}`);
    assert.doesNotThrow(() => sendNotification('WTI SELL @ 88.0', 'http://x', {
      notifierBin: notifier,
      PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'sekret-token-do-not-log', PUSHOVER_USER: 'sekret-user-do-not-log',
    }));
    assert.ok(readFileSync(notifierArgs, 'utf8').includes('WTI SELL @ 88.0'), 'a Pushover failure does not suppress the local notification');
    const logged = stderrChunks.join('');
    assert.ok(!logged.includes('sekret-token-do-not-log') && !logged.includes('sekret-user-do-not-log'), `token/user leaked into a log line: ${logged}`);
  } finally {
    process.stderr.write = realWrite;
    restorePath();
    if (prevGuard === undefined) delete process.env.MS_NO_NOTIFY; else process.env.MS_NO_NOTIFY = prevGuard;
  }
});

test('sendNotification + Pushover: enabled but missing a key is inert — no curl call, warns once not per alert (AC5)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-po-'));
  const curlLog = join(dir, 'curl.log');
  const restorePath = pushoverFixture(dir, `echo "ARGV $@" >> ${curlLog}\ncat >> ${curlLog}\nexit 0`);
  const prevGuard = process.env.MS_NO_NOTIFY;
  delete process.env.MS_NO_NOTIFY;
  const stderrChunks = [];
  const realWrite = process.stderr.write.bind(process.stderr);
  process.stderr.write = (chunk, ...rest) => { stderrChunks.push(String(chunk)); return realWrite(chunk, ...rest); };
  try {
    const opts = { notifierBin: join(dir, 'missing-notifier'), PUSHOVER_ENABLED: '1', PUSHOVER_TOKEN: 'tok' }; // no PUSHOVER_USER
    sendNotification('alert one', 'http://x', opts);
    sendNotification('alert two', 'http://x', opts);
    assert.ok(!existsSync(curlLog), 'half-configured Pushover never attempts a call');
    const warnings = stderrChunks.join('').split('\n').filter((l) => l.includes('PUSHOVER_TOKEN/PUSHOVER_USER is missing'));
    assert.equal(warnings.length, 1, `warns once across two alerts, not per alert: ${JSON.stringify(warnings)}`);
  } finally {
    process.stderr.write = realWrite;
    restorePath();
    if (prevGuard === undefined) delete process.env.MS_NO_NOTIFY; else process.env.MS_NO_NOTIFY = prevGuard;
  }
});

test('signal-server --help exits 0 with usage, no listen', () => {
  const script = fileURLToPath(new URL('../scripts/signal-server.mjs', import.meta.url));
  const res = spawnSync('node', [script, '--help'], { encoding: 'utf8', timeout: 20000, cwd: mkdtempSync(join(tmpdir(), 'ss-help-')) });
  assert.equal(res.status, 0, res.stderr);
  assert.ok(res.stdout.includes('signal-server'), res.stdout);
});

test('viewing a combo lazily backfills historical flips, sparing the watcher-fresh window', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // Fresh M15 series with a crash old enough to be historical.
    const closes = [...Array(20).fill(50), ...Array.from({ length: 20 }, (_, i) => 50 - i)];
    const start = Date.now() - 40 * 900000; // 40 M15 bars ago
    storeCandles(dbPath, INSTRUMENT, 'M15', closes.map((c, i) => ({
      time: new Date(start + i * 900000).toISOString(), open: c, high: c + 0.2, low: c - 0.2, close: c, volume: 5, complete: true,
    })));
    const d0 = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    assert.ok(d0.flips.length >= 1, 'fixture produces flips');
    // #163: GET is side-effect-free — the backfill write now runs in a
    // deferred background task, so it may not have landed in THIS response.
    // Poll a couple more times (each a fresh GET) until it shows up.
    let d = d0;
    for (let i = 0; i < 20 && d.signals.length < 1; i++) {
      await new Promise((r) => setTimeout(r, 25));
      d = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    }
    assert.ok(d.signals.length >= 1, 'flips backfilled into signal history');
    assert.equal(d.signals[0].verdict, 'backfill');
    assert.equal(typeof d.signals[0].outcomePct, 'number', 'outcome computed from stored candles');
    // Idempotent: further views add nothing once settled.
    await new Promise((r) => setTimeout(r, 25));
    const d2 = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    assert.equal(d2.signals.length, d.signals.length);
    // Any flip inside the fresh+cooldown horizon must NOT be backfilled (watcher owns it).
    const horizon = Date.now() - 6 * 900000;
    assert.ok(d.signals.every((s) => Date.parse(s.time) < horizon), 'fresh window left to the watcher');
  });
});

test('configured instruments CSV drives the selector list', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ instruments: 'WTICO/USD, BCO/USD , XAU/USD' }) });
    const d = await (await fetch(`${base}/api/chart`)).json();
    assert.deepEqual(d.instruments, ['WTICO/USD', 'BCO/USD', 'XAU/USD']);
  });
});

test('watcher fields round-trip and oversize body gets 413', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ instrument: 'BCO/USD', granularity: 'M5', freshBars: 2 }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.instrument, 'BCO/USD');
    assert.equal(got.freshBars, 2);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ freshBars: -1 }) });
    assert.equal(res.status, 400);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: `{"model":"${'x'.repeat(70 * 1024)}"}` });
    assert.equal(res.status, 413);
  });
});

test('maxCompletionTokens (#98): round-trips as a positive integer, rejects non-positive/non-integer values', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ maxCompletionTokens: 16000 }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.maxCompletionTokens, 16000);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ maxCompletionTokens: 0 }) });
    assert.equal(res.status, 400, 'zero is not a positive integer');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ maxCompletionTokens: -1 }) });
    assert.equal(res.status, 400);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ maxCompletionTokens: 1.5 }) });
    assert.equal(res.status, 400, 'must be an integer');
    // clearing it back out (empty string deletes) is still valid
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ maxCompletionTokens: '' }) });
    assert.equal(res.status, 200);
  });
});

test('filterMaxCompletionTokens (#216): round-trips as a positive integer, rejects non-positive/non-integer values, independent of maxCompletionTokens', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ filterMaxCompletionTokens: 20000, maxCompletionTokens: 9000 }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.filterMaxCompletionTokens, 20000);
    assert.equal(got.maxCompletionTokens, 9000, 'the two budgets are independent settings keys');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ filterMaxCompletionTokens: 0 }) });
    assert.equal(res.status, 400, 'zero is not a positive integer');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ filterMaxCompletionTokens: 1.5 }) });
    assert.equal(res.status, 400, 'must be an integer');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ filterMaxCompletionTokens: '' }) });
    assert.equal(res.status, 200, 'clearing it back out (empty string deletes) is still valid');
  });
});

test('llmFallbackProvider (#216): round-trips as a known provider name, rejects unknown values, not a secret (unmasked on read)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ llmFallbackProvider: 'anthropic' }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.llmFallbackProvider, 'anthropic', 'not in SECRET_KEYS — round-trips unmasked, unlike API keys');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ llmFallbackProvider: 'made-up-vendor' }) });
    assert.equal(res.status, 400, 'must be one of the known PROVIDERS');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ llmFallbackProvider: '' }) });
    assert.equal(res.status, 200, "'' (the UI's off entry) clears it back to unset");
  });
});

test('page escapes db-backed fields (no raw script injection vector)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('const esc ='), 'esc helper present');
    assert.ok(!html.includes("+ s.reason +"), 'reason interpolations go through esc()');
  });
});

test('granularity flows: query param and settings default reach queries and response', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    storeCandles(dbPath, INSTRUMENT, 'M15', series(Array(20).fill(50)));
    let d = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    assert.equal(d.granularity, 'M15');
    assert.equal(d.candles.length, 20, 'M15 candles served');
    // settings default picks up the configured watcher granularity
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ granularity: 'M15' }) });
    d = await (await fetch(`${base}/api/chart`)).json();
    assert.equal(d.granularity, 'M15');
  });
});

test('clearing port via empty string deletes it instead of 400', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ port: 9000 }) });
    const res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ port: '' }) });
    assert.equal(res.status, 200);
    const got = await (await fetch(`${base}/api/settings`)).json();
    assert.equal(got.port, undefined);
  });
});

test('deep link to a signal older than the history window still resolves', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // 60 newer signals push the old one out of the 50-row history window.
    const old = series([100], Date.parse('2026-07-01T00:00:00Z'))[0];
    storeCandles(dbPath, INSTRUMENT, 'M5', series(Array(10).fill(100), Date.parse('2026-07-01T00:00:00Z')));
    recordSignal(dbPath, INSTRUMENT, 'M5', { time: old.time, signal: 'buy', price: 100 }, 10);
    for (let i = 0; i < 60; i++) {
      recordSignal(dbPath, INSTRUMENT, 'M5', { time: new Date(Date.parse('2026-07-21T00:00:00Z') + i * 300000).toISOString(), signal: 'sell', price: 90 }, 10);
    }
    let d = await (await fetch(`${base}/api/chart?t=${encodeURIComponent(old.time)}`)).json();
    assert.ok(d.signal, 'old signal found via direct lookup');
    assert.equal(d.isLatestSignal, false, '#70 follow-up: deep-linked historical signal is never the latest');
    const short = old.time.replace('.000Z', 'Z').replace(/\.\d+Z$/, 'Z');
    d = await (await fetch(`${base}/api/chart?t=${encodeURIComponent(short)}`)).json();
    assert.ok(d.signal, 'second-precision t resolves via nanosecond variant');
    assert.equal(d.signal.time, old.time);
    assert.equal(d.signal.signal, 'buy');
    assert.equal(d.isLatestSignal, false);

    const latest = await (await fetch(`${base}/api/chart`)).json();
    assert.equal(latest.isLatestSignal, true, 'no ?t deep-link — the latest view is always the latest signal');

    const latestDeepLink = await (await fetch(`${base}/api/chart?t=${encodeURIComponent(latest.signal.time)}`)).json();
    assert.equal(latestDeepLink.isLatestSignal, true, 'deep-linking to the latest signal itself still counts as latest');
  });
});

test('chart page ships the hover tooltip (self-contained, escaped fields)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('/vendor/chart.umd.js'), 'Chart.js vendored locally');
    assert.ok(html.includes("type: 'candlestick'"), 'candlestick renderer');
    assert.ok(html.includes('supertrend '), 'tooltip includes supertrend detail');
    assert.ok(html.includes("yAxisID: 'vol'"), 'volume underlay dataset');
    assert.ok(html.includes('d.flips'), 'flip markers drawn where the indicator fired');
    assert.ok(html.includes("type: 'timeseries'"), 'x/y scales configured');
    assert.ok(!/src=["']http/.test(html), 'no external (network) assets');
  });
});

test('vendored chart assets serve locally; unknown vendor 404s', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    for (const f of ['chart.umd.js', 'chartjs-adapter-date-fns.bundle.min.js', 'chartjs-chart-financial.min.js']) {
      const res = await fetch(`${base}/vendor/${f}`);
      assert.equal(res.status, 200, f);
      assert.match(res.headers.get('content-type'), /javascript/);
    }
    assert.equal((await fetch(`${base}/vendor/evil.js`)).status, 404);
    assert.equal((await fetch(`${base}/vendor/..%2Fsupertrend.mjs`)).status, 404);
  });
});

test('/api/chart carries the current-course quote from the latest candles', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const d = await (await fetch(`${base}/api/chart`)).json();
    assert.ok(d.quote, 'quote present');
    assert.equal(d.quote.last, 71, 'last close of the fixture crash series');
    assert.ok(d.quote.dayHigh >= d.quote.dayLow);
    assert.ok(d.quote.supertrend && ['up', 'down'].includes(d.quote.supertrend.trend));
    assert.equal(typeof d.quote.change24hPct, 'number');
    // Deep-linked historical windows still quote the LATEST data.
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('id="quote"'), 'quote strip element present');
  });
});

test('watch toggle: watchers CSV round-trips and the chart response carries watched state', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let d = await (await fetch(`${base}/api/chart`)).json();
    assert.equal(d.watched, false);
    await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ watchers: `${INSTRUMENT}|M5, XAU/USD|M15` }) });
    d = await (await fetch(`${base}/api/chart`)).json();
    assert.equal(d.watched, true, 'current combo is watched');
    assert.deepEqual(d.watchers, [`${INSTRUMENT}|M5`, 'XAU/USD|M15']);
    d = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    assert.equal(d.watched, false, 'same instrument, different granularity: not watched');
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('id="watchBtn"'), 'bell toggle present');
  });
});

// --- chat sidebar: threads + messages + SSE with a fake pi provider ---
function sseEvents(text) {
  return text.split('\n\n').filter((l) => l.startsWith('data:')).map((l) => JSON.parse(l.slice(5)));
}

test('lastNewsFetch: the newest recent news-tool turn wins; stale, tool-less and non-assistant turns do not', async () => {
  const { lastNewsFetch, NEWS_REUSE_WINDOW_MS } = await import('../scripts/signal-server.mjs');
  const now = Date.parse('2026-08-04T12:00:00.000Z');
  const at = (msAgo) => new Date(now - msAgo).toISOString();
  const msg = (role, created_at, toolsUsed) => ({ role, created_at, context: toolsUsed ? JSON.stringify({ toolsUsed }) : null });

  assert.equal(lastNewsFetch([], { now }), null, 'empty thread');
  assert.equal(lastNewsFetch([msg('assistant', at(1000), ['live_rates'])], { now }), null, 'a non-news tool is not a news fetch');
  assert.equal(lastNewsFetch([msg('assistant', at(1000), [])], { now }), null, 'no tools at all');
  assert.equal(lastNewsFetch([msg('user', at(1000), ['sentinel_news'])], { now }), null, 'only assistant turns record tool use');
  assert.equal(lastNewsFetch([{ role: 'assistant', created_at: at(1000), context: 'not json' }], { now }), null, 'a malformed context is ignored, never thrown on');
  assert.equal(lastNewsFetch([msg('assistant', at(NEWS_REUSE_WINDOW_MS + 1000), ['sentinel_news'])], { now }), null, 'past the reuse window, fetch again — breaking news goes stale');

  const hit = lastNewsFetch([msg('assistant', at(60000), ['sentinel_news', 'sentinel_news', 'live_rates'])], { now });
  assert.equal(hit.at, at(60000));
  assert.deepEqual(hit.tools, ['sentinel_news'], 'deduped, and only the news tools are named');
  // A later tool-less turn must not mask an earlier news fetch that is still current.
  const masked = lastNewsFetch([msg('assistant', at(120000), ['sentinel_news']), msg('assistant', at(30000), ['live_rates'])], { now });
  assert.equal(masked?.at, at(120000), 'scans back past turns that used no news tool');
});

test('chat: a thread that already fetched news carries newsAlreadyFetched into the next turn context', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath, dbPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho "ack"\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const first = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'any news?', instrument: INSTRUMENT, granularity: 'M5' }) });
    const threadId = sseEvents(await first.text()).find((e) => e.type === 'done').threadId;

    // The fake pi never calls a tool, so stamp the turn as if it had — this test
    // is about the replay, which is the half that was missing.
    const { withDb } = await import('../scripts/supertrend.mjs');
    withDb(dbPath, (db) => db.prepare("UPDATE chat_messages SET context=? WHERE thread_id=? AND role='assistant'")
      .run(JSON.stringify({ toolsUsed: ['sentinel_news'] }), threadId));

    await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId, message: 'and the stop?' }) }).then((r) => r.text());
    const { messages } = await (await fetch(`${base}/api/messages?thread=${threadId}`)).json();
    const followUp = messages.filter((m) => m.role === 'user').pop();
    const ctx = JSON.parse(followUp.context);
    assert.ok(ctx.newsAlreadyFetched, 'the follow-up turn is told news was already fetched');
    assert.deepEqual(ctx.newsAlreadyFetched.tools, ['sentinel_news']);
    assert.match(ctx.newsAlreadyFetched.note, /do not fetch again/i);

    const opening = messages.filter((m) => m.role === 'user')[0];
    assert.equal(JSON.parse(opening.context).newsAlreadyFetched, undefined, 'the opening turn had nothing to reuse');
  });
});

test('chat: a halted turn is named by the replacement and dropped — no orphan question, no out-of-order reply', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    // Slow enough that the halt lands mid-completion, which is the case that
    // used to write an assistant row after the replacement wrote its own.
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\nsleep 2\necho "late answer"\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const seed = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'first', instrument: INSTRUMENT, granularity: 'M5' }) });
    const threadId = sseEvents(await seed.text()).find((e) => e.type === 'done').threadId;

    // Halt a turn the way the page does: read the turn id off the stream, abort,
    // then name that id on the replacement.
    const ctrl = new AbortController();
    let haltedTurnId = null;
    const halted = (async () => {
      const r = await fetch(`${base}/api/chat`, { signal: ctrl.signal, method: 'POST', body: JSON.stringify({ threadId, message: 'abandoned question' }) });
      const reader = r.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      while (haltedTurnId == null) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        for (const line of buf.split('\n\n')) {
          if (!line.startsWith('data:')) continue;
          const ev = JSON.parse(line.slice(5));
          if (ev.type === 'turn') haltedTurnId = ev.id;
        }
      }
    })().catch(() => {});
    await halted;
    assert.ok(Number.isInteger(haltedTurnId), 'the server names the turn it just persisted');
    ctrl.abort();

    const replacement = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId, message: 'abandoned question\n\nand the follow-up', discard: [haltedTurnId] }) });
    await replacement.text();
    // Outlast the halted completion the server may still be running, so a late
    // write would show up.
    await new Promise((r) => setTimeout(r, 2500));

    const { messages } = await (await fetch(`${base}/api/messages?thread=${threadId}`)).json();
    const shape = messages.map((m) => [m.role, m.content.slice(0, 30)]);
    assert.equal(messages.filter((m) => m.content === 'abandoned question').length, 0, `orphan question survived: ${JSON.stringify(shape)}`);
    const users = messages.filter((m) => m.role === 'user');
    assert.equal(users.at(-1).content, 'abandoned question\n\nand the follow-up', 'the replacement carries both questions');
    // The halted completion is still running server-side when the replacement
    // lands. Dropping only its user row is not enough — its assistant row must
    // never be written either, or the thread gains a reply to a question that
    // is no longer there.
    assert.deepEqual(
      messages.map((m) => m.role),
      ['user', 'assistant', 'user', 'assistant'],
      `exactly one exchange per surviving question: ${JSON.stringify(shape)}`,
    );
  });
});

test('chat: a discard id naming an assistant turn is inert — only a question can be dropped', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho "keep me"\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const ev = sseEvents(await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'opening', instrument: INSTRUMENT, granularity: 'M5' }) })).text());
    const threadId = ev.find((e) => e.type === 'done').threadId;
    const before = (await (await fetch(`${base}/api/messages?thread=${threadId}`)).json()).messages;
    const assistantId = before.find((m) => m.role === 'assistant').id;

    await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId, message: 'next', discard: [assistantId] }) })).text();
    const { messages } = await (await fetch(`${base}/api/messages?thread=${threadId}`)).json();
    assert.ok(messages.some((m) => m.id === assistantId), 'an assistant turn named in discard survives — discard drops questions only');
  });
});

test('chat: an OLDER question named in discard is inert — forward-delete cannot wipe a thread', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho "ok"\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const ev = sseEvents(await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'oldest question', instrument: INSTRUMENT, granularity: 'M5' }) })).text());
    const threadId = ev.find((e) => e.type === 'done').threadId;
    const oldestTurnId = ev.find((e) => e.type === 'turn').id;
    await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId, message: 'second question' }) })).text();

    // Discard only ever legitimately names the turn just halted, i.e. the newest
    // question. Naming an older one would otherwise take every later turn with
    // it, since the discard deletes forward.
    await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId, message: 'third', discard: [oldestTurnId] }) })).text();
    const { messages } = await (await fetch(`${base}/api/messages?thread=${threadId}`)).json();
    assert.ok(messages.some((m) => m.content === 'oldest question'), 'a stale discard id cannot delete an older question');
    assert.ok(messages.some((m) => m.content === 'second question'), 'nor the turns that followed it');
  });
});

test('chat: an unknown tool still sends its done event, so the chip stops running', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const bin = join(dir, 'claude');
    const res = (text) => JSON.stringify({ type: 'result', is_error: false, result: text, usage: { input_tokens: 1, output_tokens: 1 } });
    writeFileSync(bin, `#!/bin/sh\ncase "$*" in *"[tool result]"*) echo '${res('no such tool')}';; *) echo '${res('TOOL_CALL {"name":"nope","input":{}}')}';; esac\n`);
    chmodSync(bin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'claude-code', claudeBin: bin }));

    const ev = sseEvents(await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'hi', instrument: INSTRUMENT, granularity: 'M5' }) })).text());
    const tool = ev.filter((e) => e.type === 'tool' && e.name === 'nope').map((e) => e.state);
    assert.deepEqual(tool, ['running', 'done']);
    assert.equal(ev.find((e) => e.type === 'done')?.reply, 'no such tool');
  });
});

test('chat: a discard id from another thread is inert', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho "ok"\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const a = sseEvents(await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'thread A', instrument: INSTRUMENT, granularity: 'M5' }) })).text());
    const threadA = a.find((e) => e.type === 'done').threadId;
    const victimId = a.find((e) => e.type === 'turn').id;
    const b = sseEvents(await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'thread B', instrument: INSTRUMENT, granularity: 'M5' }) })).text());
    const threadB = b.find((e) => e.type === 'done').threadId;

    await (await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId: threadB, message: 'next', discard: [victimId] }) })).text();
    const { messages } = await (await fetch(`${base}/api/messages?thread=${threadA}`)).json();
    assert.ok(messages.some((m) => m.content === 'thread A'), "thread A's turn is untouched by a discard sent on thread B");
  });
});

test('chat: SSE reply via fake pi, thread auto-created, context + messages persisted, delete cascades', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho "Floor holds at 87.7, ceiling 88.8."\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'worth re-entering short here?', instrument: INSTRUMENT, granularity: 'M5' }) });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /text\/event-stream/);
    const events = sseEvents(await res.text());
    const done = events.find((e) => e.type === 'done');
    assert.ok(done, 'done event');
    assert.match(done.reply, /Floor holds/);
    const threadEv = events.find((e) => e.type === 'thread');
    assert.equal(threadEv.title, 'worth re-entering short here?');

    const scopeQs = `instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M5`;
    const { threads } = await (await fetch(`${base}/api/threads?${scopeQs}`)).json();
    assert.equal(threads.length, 1);
    assert.equal(threads[0].messages, 2, 'user + assistant persisted');
    assert.equal(threads[0].instrument, INSTRUMENT, 'new thread stamped with its view instrument');
    assert.equal(threads[0].granularity, 'M5', 'new thread stamped with its view granularity');

    const { messages } = await (await fetch(`${base}/api/messages?thread=${done.threadId}`)).json();
    assert.equal(messages[0].role, 'user');
    const ctx = JSON.parse(messages[0].context);
    assert.equal(ctx.view.instrument, INSTRUMENT, 'context snapshot attached');
    assert.ok(ctx.viewCandles.length >= 60, 'full current-view candles in context, not a tail slice');
    assert.equal(ctx.view.candleTimesAreLocal, true);
    assert.equal(ctx.view.traderTimezone, 'UTC', 'tz defaults to UTC when client omits it');
    assert.ok(ctx.quote && typeof ctx.quote.last === 'number', 'quote in context');
    assert.equal(typeof ctx.traderNotes, 'string', 'notes tail attached to context');
    assert.equal(messages[1].role, 'assistant');

    // Follow-up in the same thread includes history and persists more rows.
    const res2 = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId: done.threadId, message: 'and the stop? \u{1F4C9} \u00e9\u00e9' }) });
    sseEvents(await res2.text());
    const after = await (await fetch(`${base}/api/messages?thread=${done.threadId}`)).json();
    assert.equal(after.messages.length, 4);

    // A stamped thread cannot be continued from a different view; legacy NULL threads can.
    const cross = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId: done.threadId, message: 'wrong view', instrument: INSTRUMENT, granularity: 'M1' }) });
    assert.equal(cross.status, 409, 'cross-view thread reuse rejected');

    await fetch(`${base}/api/threads?id=${done.threadId}`, { method: 'DELETE' });
    const gone = await (await fetch(`${base}/api/threads?${scopeQs}`)).json();
    assert.equal(gone.threads.length, 0);
    const emptied = await (await fetch(`${base}/api/messages?thread=${done.threadId}`)).json();
    assert.equal(emptied.messages.length, 0, 'messages cascade-deleted');
  });
});

test('chat context transmits localized timestamps (#34): tz applied, invalid tz falls back to UTC', async () => {
  const { localTimeFormatters } = await import('../scripts/supertrend.mjs');
  const f = localTimeFormatters('Etc/GMT-2'); // fixed UTC+2, DST-free
  assert.equal(f.hm('2026-07-22T18:17:00Z'), '20:17', 'chart-axis time, not UTC');
  assert.equal(f.full('2026-07-22T18:17:00Z'), '22/07 20:17', 'single shared DD/MM HH:MM encoding');
  assert.equal(localTimeFormatters('No/Such_Zone').tz, 'UTC', 'invalid tz falls back');

  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, '#!/bin/sh\necho ok\n');
    chmodSync(piBin, 0o755);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }) });
    const res = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'time check', tz: 'Etc/GMT-2', instrument: INSTRUMENT, granularity: 'M5' }) });
    const done = sseEvents(await res.text()).find((e) => e.type === 'done');
    const { messages } = await (await fetch(base + '/api/messages?thread=' + done.threadId)).json();
    const ctx = JSON.parse(messages[0].context);
    assert.equal(ctx.view.candleTimesAreLocal, true);
    assert.equal(ctx.view.traderTimezone, 'Etc/GMT-2');
    assert.equal(ctx.viewCandles[0].t, '10:00', 'first fixture candle 08:00Z shown as 10:00 local');
    assert.match(ctx.signal.time, /^22\/07 \d{2}:\d{2}$/, 'signal time carries date + local time (DD/MM)');
    assert.match(ctx.signalHistory[0].time, /^22\/07 /, 'history localized with date part');
  });
});

test('chat: no provider configured yields a clear 400; provider errors persist as error role', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    let res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'hi' }) });
    assert.equal(res.status, 400);
    assert.match((await res.json()).error, /no chat provider/);

    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin: join(dir, 'missing-pi') }));
    res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'hi' }) });
    const events = sseEvents(await res.text());
    const errEv = events.find((e) => e.type === 'error');
    assert.ok(errEv, 'error event delivered in-stream');
    const { messages } = await (await fetch(`${base}/api/messages?thread=${errEv.threadId}`)).json();
    assert.equal(messages[1].role, 'error', 'provider failure persisted without losing the thread');
  });
});

test('page ships the chat sidebar', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('<aside>'), 'sidebar present');
    assert.ok(html.includes('id="threadBar"') && html.includes('id="chatForm"'), 'thread bar + input');
    assert.ok(html.includes('threadSel') && html.includes('delThread'), 'timestamped thread select + delete-after-selection');
    assert.ok(html.includes('function md('), 'markdown renderer for assistant messages');
    assert.ok(html.includes('openai (official)') && html.includes('openai-compatible (base URL)'), 'provider select is explicit (#99 split)');
    assert.ok(html.includes('@media (max-width: 900px)'), 'responsive: sidebar stacks underneath on narrow screens');
    assert.ok(html.includes('text/event-stream') === false, 'client parses stream via fetch reader');
    // #172 (must-fix 1): a fresh/empty thread renders a muted onboarding hint
    // instead of a blank pane, and it's cleared once a message exists.
    assert.ok(html.includes('Ask about the current view'), 'chat empty-state onboarding hint shipped');
    assert.ok(/CHAT_EMPTY_HINT[\s\S]*?function renderMsgs/.test(html), 'renderMsgs renders the empty-state hint');
    assert.ok(/chatHint[^;]*\.remove\(\)/.test(html), 'appendMsg clears the empty-state hint once a message exists');
  });
});

test('a11y + collapsible chat sidebar (#126)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    // icon-only header buttons carry an accessible name (aria-label), not just title
    // #166: the ad-hoc bot button is gone — the rail toggle takes its place in the a11y sweep
    for (const [id, label] of [['cfgbtn', 'settings'], ['railToggle', 'show or hide the bot rail'], ['watchBtn', 'toggle alerts']])
      assert.ok(new RegExp('id="' + id + '"[^>]*aria-label="' + label).test(html), id + ' has an aria-label');
    // canvas charts expose a text alternative
    assert.ok(/id="chart"[^>]*role="img"[^>]*aria-label=/.test(html), 'price chart canvas has role=img + aria-label');
    assert.ok(/id="osc"[^>]*role="img"/.test(html), 'oscillator canvas has role=img');
    // placeholder-only inputs now have an accessible name
    assert.ok(/id="chatMsg"[^>]*aria-label=/.test(html), 'chat input has an aria-label');
    assert.ok(/id="memNewContent"[^>]*aria-label=/.test(html), 'memory input has an aria-label');
    // reduced-motion honored + a consistent focus-visible ring
    assert.ok(html.includes('prefers-reduced-motion: reduce'), 'reduced-motion guard present');
    assert.ok(html.includes(':focus-visible'), 'focus-visible ring defined');
    // collapsible chat: toggle present, collapsed by default (localStorage opt-in)
    assert.ok(/id="chatToggle"[^>]*aria-expanded/.test(html), 'chat toggle present with aria-expanded');
    assert.ok(html.includes('chat-collapsed'), 'collapse class wired');
    assert.ok(/<div id="app" class="chat-collapsed"/.test(html), 'app ships collapsed in markup (no first-paint flash of the empty column)');
    assert.ok(html.includes("localStorage.getItem('chatOpen') === '1'"), 'chat collapsed by default (open is opt-in)');
    // staleness humanized past ~90 min (shared humanAge helper, #166: h/d units
    // are now built from a suffix param rather than literal 'h ago'/'d ago')
    assert.ok(/function humanAge\(m, suffix/.test(html), 'shared humanAge helper present');
    assert.ok(html.includes("m < 1440 ? Math.floor(m / 60) + 'h' + suffix"), 'staleness humanized to hours/days');
  });
});

test('chat: unknown threadId is rejected, provider errors stay short (no prompt leak)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin: join(dir, 'missing-pi') }));
    let res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ threadId: 999, message: 'hi' }) });
    assert.equal(res.status, 404);
    assert.equal((await fetch(`${base}/api/threads`, { method: 'DELETE' })).status, 400, 'DELETE without id rejected');
    assert.equal((await fetch(`${base}/api/messages`)).status, 400, 'messages without thread rejected');
    res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'hi' }) });
    const errEv = sseEvents(await res.text()).find((e) => e.type === 'error');
    assert.ok(errEv.error.length < 250, 'sanitized error');
    assert.ok(!errEv.error.includes('context:'), 'prompt not leaked into the error');
  });
});

test('served page <script> parses as valid JS (template-literal escape guard)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const src = html.match(/<script>([\s\S]*)<\/script>/)[1];
    const dir = mkdtempSync(join(tmpdir(), 'ss-page-'));
    writeFileSync(join(dir, 'page.js'), src);
    const res = spawnSync('node', ['--check', join(dir, 'page.js')], { encoding: 'utf8' });
    assert.equal(res.status, 0, `served page JS is broken:\n${res.stderr.slice(0, 400)}`);
  });
});

test('chat tools: registry executes with clamped args, rejects unknown tools and bad input', async () => {
  const { CHAT_TOOLS, execChatTool } = await import('../scripts/signal-server.mjs');
  assert.deepEqual(CHAT_TOOLS.map((t) => t.name), ['market_prediction', 'fxempire_articles', 'sentinel_news', 'truthsocial_posts', 'live_rates', 'save_strategy', 'save_memory', 'save_gate_prompt']);
  for (const t of CHAT_TOOLS) assert.equal(t.input_schema.additionalProperties, false, t.name);
  assert.throws(() => execChatTool('nope', {}), /unknown tool/);
  assert.throws(() => execChatTool('live_rates', { market: 'commodities', slugs: 'x; rm -rf /' }), /invalid slugs/);
  assert.throws(() => execChatTool('live_rates', { market: 'evil', slugs: 'gold' }), /invalid market/);
  // Regression: the executors spawn via execFileSync/process.execPath — a tool
  // whose spawn path is broken must throw a real spawn error, not ReferenceError.
  // The executor spawns its script relative to the cwd; an empty cwd makes the
  // spawn fail with module-not-found, so no fetch and no data/ access happens.
  const cwd = process.cwd();
  process.chdir(mkdtempSync(join(tmpdir(), 'ss-empty-cwd-')));
  try {
    assert.throws(() => execChatTool('fxempire_articles', { hours: 1, maxItems: 1 }), (err) => {
      assert.ok(!/is not defined/.test(err.message), `executor wiring broken: ${err.message}`);
      assert.match(err.message, /Cannot find module/);
      return true;
    });
  } finally {
    process.chdir(cwd);
  }
});

test('sentinel_news chat tool (#86): present in both CHAT_TOOLS and botToolDefs (read-only), view-defaults the instrument, never guesses an unconfigured one', async () => {
  const { CHAT_TOOLS, botToolDefs, execChatTool } = await import('../scripts/signal-server.mjs');
  assert.ok(CHAT_TOOLS.some((t) => t.name === 'sentinel_news'), 'present in the chat surface');
  assert.ok(botToolDefs().some((t) => t.name === 'sentinel_news'), 'read-only news belongs in the bot deliberation surface too');

  // Hermetic: SENTINEL_NEWS_OFFLINE short-circuits the skill script before any
  // network call, so this exercises real arg/view-default wiring, not a live fetch.
  const prevOffline = process.env.SENTINEL_NEWS_OFFLINE;
  process.env.SENTINEL_NEWS_OFFLINE = '1';
  // Clear any ambient NEWSAPI_AI_* so the injection assertions below are
  // deterministic (the tool spawns with {...process.env, ...settings}); restored below.
  const naiKeys = ['NEWSAPI_AI_KEY', 'NEWSAPI_AI_MODE', 'NEWSAPI_AI_INSTRUMENTS', 'NEWSAPI_AI_REQUEST_BUDGET', 'NEWSAPI_AI_BACKGROUND'];
  const gnewsKeys = ['GNEWS_KEY', 'GNEWS_MODE', 'GNEWS_INSTRUMENTS', 'GNEWS_REQUEST_BUDGET'];
  const prevNai = Object.fromEntries([...naiKeys, ...gnewsKeys].map((k) => [k, process.env[k]]));
  for (const k of [...naiKeys, ...gnewsKeys]) delete process.env[k];
  try {
    const out = JSON.parse(execChatTool('sentinel_news', {}, { view: { instrument: 'XAU/USD', granularity: 'M5' } }));
    assert.equal(out.meta.instrument, 'XAU/USD', 'defaults to the current view instrument when none is given');

    const explicit = JSON.parse(execChatTool('sentinel_news', { instrument: 'WTICO/USD' }, { view: { instrument: 'XAU/USD', granularity: 'M5' } }));
    assert.equal(explicit.meta.instrument, 'WTICO/USD', 'an explicit instrument arg wins over the view default');

    // #114: the tool injects settings-derived NEWSAPI_AI_* into the subprocess env,
    // so the spawned CLI resolves the provider from settings (not the bare env).
    const withKey = JSON.parse(execChatTool('sentinel_news', { instrument: 'WTICO/USD' }, { view: { instrument: 'XAU/USD', granularity: 'M5' }, settings: { NEWSAPI_AI_KEY: 'from-settings', NEWSAPI_AI_MODE: 'shadow' } }));
    assert.equal(withKey.meta.newsApiAiMode, 'shadow', 'settings NEWSAPI_AI_MODE reaches the spawned tool');
    assert.equal(withKey.meta.newsApiAiEnabled, true, 'a settings key enables the provider in the spawned tool');
    const noKey = JSON.parse(execChatTool('sentinel_news', { instrument: 'WTICO/USD' }, { view: { instrument: 'XAU/USD', granularity: 'M5' }, settings: {} }));
    assert.equal(noKey.meta.newsApiAiEnabled, false, 'no settings key => provider disabled in the spawned tool');

    // the tool injects settings-derived GNEWS_* too, same wiring as NAI.
    const withGnews = JSON.parse(execChatTool('sentinel_news', { instrument: 'WTICO/USD' }, { view: { instrument: 'XAU/USD', granularity: 'M5' }, settings: { GNEWS_KEY: 'from-settings', GNEWS_MODE: 'shadow' } }));
    assert.equal(withGnews.meta.gnewsMode, 'shadow', 'settings GNEWS_MODE reaches the spawned tool');
    assert.equal(withGnews.meta.gnewsEnabled, true, 'a settings key enables gnews in the spawned tool');
    const noGnews = JSON.parse(execChatTool('sentinel_news', { instrument: 'WTICO/USD' }, { view: { instrument: 'XAU/USD', granularity: 'M5' }, settings: {} }));
    assert.equal(noGnews.meta.gnewsEnabled, false, 'no settings key => gnews disabled in the spawned tool');
  } finally {
    if (prevOffline === undefined) delete process.env.SENTINEL_NEWS_OFFLINE;
    else process.env.SENTINEL_NEWS_OFFLINE = prevOffline;
    for (const [k, v] of Object.entries(prevNai)) { if (v === undefined) delete process.env[k]; else process.env[k] = v; }
  }

  assert.throws(
    () => execChatTool('sentinel_news', { instrument: 'ZZZ/USD' }, {}),
    /no sentinel query configured/,
    'an instrument with no committed sentinel entry fails loud instead of guessing',
  );

  // Review fix: an unvalidated ctx.view.instrument must never reach the CLI
  // verbatim — it gets the same guard as an explicit arg, falling back to
  // the settings-default instrument (mirroring resolveView) instead.
  const prevOffline2 = process.env.SENTINEL_NEWS_OFFLINE;
  process.env.SENTINEL_NEWS_OFFLINE = '1';
  try {
    const withBadView = JSON.parse(execChatTool('sentinel_news', {}, { view: { instrument: '; rm -rf /', granularity: 'M5' } }));
    assert.equal(withBadView.meta.instrument, 'WTICO/USD', 'an unvalidated view instrument falls back to the settings default, never passed through raw');
  } finally {
    if (prevOffline2 === undefined) delete process.env.SENTINEL_NEWS_OFFLINE;
    else process.env.SENTINEL_NEWS_OFFLINE = prevOffline2;
  }
});

test('mutating routes reject cross-origin requests (CSRF guard), same-origin and CLI pass', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ model: 'x' }), headers: { origin: 'https://evil.example' } });
    assert.equal(res.status, 403);
    res = await fetch(`${base}/api/chat`, { method: 'POST', body: JSON.stringify({ message: 'hi' }), headers: { origin: 'http://evil.example' } });
    assert.equal(res.status, 403);
    res = await fetch(`${base}/api/threads?id=1`, { method: 'DELETE', headers: { origin: 'https://evil.example' } });
    assert.equal(res.status, 403);
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ model: 'x' }), headers: { origin: 'http://127.0.0.1:8787' } });
    assert.equal(res.status, 200, 'same-origin passes');
    res = await fetch(`${base}/api/settings`, { method: 'POST', body: JSON.stringify({ model: 'y' }) });
    assert.equal(res.status, 200, 'no-origin CLI passes');
  });
});

test('portfolio endpoint is GET-only: reads serve, every mutation verb is rejected', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const ok = await (await fetch(base + '/api/portfolio')).json();
    assert.equal(ok.ok, true);
    assert.equal(ok.portfolio.equity, 10000, 'fresh virtual portfolio at starting balance');
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) {
      const r = await fetch(base + '/api/portfolio', { method, body: '{}' });
      assert.equal(r.status, 405, method + ' rejected: bot-only trades');
    }
  });
});

test('chat threads are view-scoped: stamped on create, filtered per view, legacy NULL threads visible everywhere', async () => {
  const { listThreads, resolveView } = await import('../scripts/signal-server.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    const { DatabaseSync } = await import('node:sqlite');
    const db = new DatabaseSync(dbPath);
    db.exec(`CREATE TABLE IF NOT EXISTS chat_threads (
      id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, created_at TEXT NOT NULL)`);
    db.prepare('INSERT INTO chat_threads (title, created_at) VALUES (?,?)').run('legacy', '2026-07-01T00:00:00Z');
    db.close();

    assert.deepEqual(
      listThreads(dbPath, { instrument: 'WTICO/USD', granularity: 'M5' }).map((t) => t.title),
      ['legacy'], 'pre-migration thread survives ALTER and stays visible in a scoped view');

    const { DatabaseSync: DS } = await import('node:sqlite');
    const db2 = new DS(dbPath);
    db2.prepare('INSERT INTO chat_threads (title, created_at, instrument, granularity) VALUES (?,?,?,?)')
      .run('wti-m5', '2026-07-22T10:00:00Z', 'WTICO/USD', 'M5');
    db2.prepare('INSERT INTO chat_threads (title, created_at, instrument, granularity) VALUES (?,?,?,?)')
      .run('spx-m1', '2026-07-22T11:00:00Z', 'SPX500/USD', 'M1');
    db2.close();

    const wti = await (await fetch(base + '/api/threads?instrument=WTICO/USD&granularity=M5')).json();
    assert.deepEqual(wti.threads.map((t) => t.title).sort(), ['legacy', 'wti-m5'], 'scoped list = own view + legacy');
    const spx = await (await fetch(base + '/api/threads?instrument=SPX500/USD&granularity=M1')).json();
    assert.deepEqual(spx.threads.map((t) => t.title).sort(), ['legacy', 'spx-m1']);
    assert.deepEqual(resolveView({}, 'bad instrument!', 'X9'), resolveView({}), 'invalid view input falls back to defaults');
    const dflt = await (await fetch(base + '/api/threads')).json();
    assert.deepEqual(dflt.threads.map((t) => t.title).sort(), ['legacy', 'wti-m5'], 'no params scopes to settings-default view');
  });
});

test('thread titles evolve from the model annotation (#38): stripped, applied on change, SSE event, no-op without it', async () => {
  const { extractThreadTitle } = await import('../scripts/signal-server.mjs');
  assert.deepEqual(extractThreadTitle('Answer text.\n<!--title: WTI short setup-->'), { text: 'Answer text.', title: 'WTI short setup' });
  assert.deepEqual(extractThreadTitle('No annotation here'), { text: 'No annotation here', title: null });
  assert.equal(extractThreadTitle('x\n<!--title: ' + 'y'.repeat(90) + '-->').title.length, 48, 'clamped');
  // Deliberately reversed: the annotation is now matched wherever it sits.
  // End-anchoring meant a reply that appended anything after it — source
  // footnotes, say — both rendered the annotation to the trader AND lost the
  // title, leaving the thread on its first-question placeholder.
  assert.deepEqual(extractThreadTitle('mid <!--title: nope--> stream'), { text: 'mid stream', title: 'nope' }, 'an annotation anywhere is extracted and removed, without gluing words together');
  assert.deepEqual(
    extractThreadTitle('Body.\n\n<!--title: My Title-->\n\n---\n1 "headline" — src'),
    { text: 'Body.\n\n\n---\n1 "headline" — src', title: 'My Title' },
    'the reported shape: footnotes AFTER the annotation keep the footnotes and still yield the title',
  );
  assert.equal(extractThreadTitle('keeps <!--an ordinary note--> intact').title, null, 'a non-title comment is not an annotation');
  assert.equal(extractThreadTitle('keeps <!--an ordinary note--> intact').text, 'keeps <!--an ordinary note--> intact', 'and is left in the text');
  // A self-correcting model emits more than one. Leaving the extras behind
  // renders them verbatim, since md() escapes '<' and an HTML comment then
  // shows as text — so every annotation goes and the last one is the title.
  assert.deepEqual(
    extractThreadTitle('Body.\n<!--title: first take-->\nmore\n<!--title: better take-->'),
    { text: 'Body.\nmore', title: 'better take' },
    'all annotations removed; the last wins',
  );
  assert.equal(extractThreadTitle('x\r\n<!--title: crlf reply-->').title, 'crlf reply', 'CRLF before the annotation accepted');
  assert.equal(extractThreadTitle('x\n<!--title: A > B breakout-->').title, 'A > B breakout', 'titles may contain >');
  assert.equal(extractThreadTitle('x\n<!--title: never closed').title, null, 'missing --> is a silent no-op');
  assert.equal(extractThreadTitle('x\n<!--title: line one\nline two-->').title, null, 'multiline title is a silent no-op');
  assert.equal(extractThreadTitle('x\n<!--title: -->').title, null, 'empty title is a no-op');
  assert.equal(extractThreadTitle('hard break  \n<!--title: t-->').text, 'hard break  ', 'markdown hard-break spaces survive extraction');

  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, '#!/bin/sh\ncat > /dev/null\nprintf "Floor holds.\\n<!--title: floor check-->\\n"\n');
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));
    const res = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'does the floor hold?', instrument: INSTRUMENT, granularity: 'M5' }) });
    const events = sseEvents(await res.text());
    const done = events.find((e) => e.type === 'done');
    assert.equal(done.reply, 'Floor holds.', 'annotation stripped from the reply');
    const titleEv = events.find((e) => e.type === 'title');
    assert.equal(titleEv.title, 'floor check', 'title event emitted');
    const { threads } = await (await fetch(base + '/api/threads?instrument=' + encodeURIComponent(INSTRUMENT) + '&granularity=M5')).json();
    assert.equal(threads[0].title, 'floor check', 'thread renamed');
    const { messages } = await (await fetch(base + '/api/messages?thread=' + done.threadId)).json();
    assert.ok(!messages[1].content.includes('<!--title'), 'persisted assistant message is clean');
  });
});

test('served client stripTitleTail behaves correctly as DELIVERED (escape-drift guard)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const m = html.match(/const stripTitleTail = \(t\) => \{[\s\S]*?\n\};/);
    assert.ok(m, 'client stripTitleTail found in the served page');
    const stripTitleTail = new Function(`${m[0]}; return stripTitleTail;`)();
    assert.equal(stripTitleTail('Answer.\n<!--title: done-->'), 'Answer.');
    assert.equal(stripTitleTail('Answer.\n<!--title: partial stream'), 'Answer.');
    assert.equal(stripTitleTail('Answer.\n<!--tit'), 'Answer.');
    assert.equal(stripTitleTail('legit <!--note--> stays put'), 'legit <!--note--> stays put');
    // Matched anywhere now — see the extractThreadTitle test for why.
    assert.equal(stripTitleTail('explains <!--title: x--> then more'), 'explains then more', 'an inline annotation is removed without gluing the surrounding words together');
    assert.equal(stripTitleTail('Body.\n\n<!--title: t-->\n\n---\nsources'), 'Body.\n\n\n---\nsources', 'annotation removed, trailing footnotes kept');
    assert.equal(stripTitleTail('ends with <e'), 'ends with <e', 'non-prefix tails untouched');
  });
});

test('portfolio UI (#24): endpoints GET-only, page ships read-only views, P&L agrees with the engine to the cent', async () => {
  const { botConfig, instrumentSpread, openPosition, closePosition } = await import('../scripts/portfolio.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    const cfg = botConfig({ bot: { riskPct: 100 } });
    const id = openPosition(dbPath, cfg, { instrument: INSTRUMENT, side: 'long', notional: 1000, price: 87, stop: 85, target: 90, reason: 'flip long on **volume**' });
    closePosition(dbPath, cfg, id, 88, 'target');
    openPosition(dbPath, cfg, { instrument: INSTRUMENT, side: 'short', notional: 500, price: 88, reason: 'rejection at **resistance**' });

    const pf = (await (await fetch(base + '/api/portfolio')).json()).portfolio;
    const expectedRealized = (88 - (87 + instrumentSpread(cfg, INSTRUMENT))) * (1000 / 87);
    assert.ok(Math.abs(pf.trades[0].realized - expectedRealized) < 0.005, 'realized matches engine to the cent');
    assert.ok(Math.abs(pf.equity - (pf.cash + pf.marginLocked + pf.unrealized)) < 1e-9, 'equity identity holds in the API payload');

    assert.equal(pf.positions[0].reason, 'rejection at **resistance**', 'open position exposes its journaled opening reasoning');
    assert.equal(pf.trades[0].close_reason, 'target');
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) {
      assert.equal((await fetch(base + '/api/portfolio', { method, body: '{}' })).status, 405, method + ' rejected');
    }

    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('<details id="pf"'), 'collapsible portfolio section present');
    assert.ok(html.includes('<dialog id="pfdlg"'), 'portfolio modal present');
    assert.ok(html.includes('id="pfSpark"'), 'equity sparkline canvas present');
    const script = html.slice(html.indexOf('<script>'));
    assert.ok(!/fetch\((['"])\/api\/portfolio\1[^)]*method/.test(script), 'no mutating fetch wired to portfolio route (either quote style)');
    // status chip copy (operator-facing) is pinned — a future refactor that
    // silently renames it would otherwise slip past every other assertion here.
    assert.ok(script.includes('trading enabled'), 'status chip renders the "trading enabled" copy');
    const botTradesRes = await fetch(base + '/api/bot-trades');
    assert.equal(botTradesRes.status, 404, '/api/bot-trades retired (#172)');
    assert.equal((await botTradesRes.json()).error, 'not found', '/api/bot-trades 404 body carries the generic not-found error');
    const portfolioModule = await import('../scripts/portfolio.mjs');
    assert.ok(!('botTrades' in portfolioModule), 'botTrades is no longer exported from portfolio.mjs (#172)');
  });
});

test('strategy management (#25): chat drafts never activate, human activation via same-origin POST, bot uses the active strategy', async () => {
  const { activeStrategy, saveStrategy } = await import('../scripts/strategies.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\ncat > /dev/null\necho '{"tool":"save_strategy","input":{"name":"chat-draft","prompt":"Draft from chat with enough length to pass validation checks."}}'\necho done\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ provider: 'pi', piBin }));

    // listing an empty table seeds nothing
    const l1 = await (await fetch(base + '/api/strategies')).json();
    assert.deepEqual(l1.strategies, []);
    assert.equal(l1.activeId, null);

    // save_strategy tool executes draft-only (direct registry call, db ctx)
    const { execChatTool } = await import('../scripts/signal-server.mjs');
    const out = JSON.parse(execChatTool('save_strategy', { name: 'chat-draft', prompt: 'Draft from chat with enough length to pass validation checks.' }, { dbPath, caller: 'chat' }));
    assert.equal(out.version, 1);
    assert.match(out.note, /NOT active/);
    assert.equal(activeStrategy(dbPath), null, 'drafting cannot activate');

    // activation endpoint: POST works same-origin, GET is not a route
    const act = await (await fetch(base + '/api/strategies/activate', { method: 'POST', body: JSON.stringify({ id: out.id }) })).json();
    assert.equal(act.ok, true);
    assert.equal(activeStrategy(dbPath).id, out.id);
    const cross = await fetch(base + '/api/strategies/activate', { method: 'POST', body: JSON.stringify({ id: out.id }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403, 'cross-origin activation rejected');
    const bad = await (await fetch(base + '/api/strategies/activate', { method: 'POST', body: JSON.stringify({ id: 99999 }) })).json();
    assert.equal(bad.ok, false);

    // the bot deliberates with the ACTIVE strategy and journals its id+version
    const { runBot } = await import('../scripts/bot.mjs');
    const { botConfig, portfolioView } = await import('../scripts/portfolio.mjs');
    const holdBin = join(dir, 'pi2');
    writeFileSync(holdBin, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"hold","reasoning":"per strategy"}\'\n');
    chmodSync(holdBin, 0o755);
    const botSettings = { provider: 'pi', piBin: holdBin, bot: { enabled: true, riskPct: 100 } };
    await runBot(dbPath, botSettings, { instrument: INSTRUMENT, granularity: 'M5', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:00:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'buy' } });
    const jd = JSON.parse(portfolioView(dbPath, botConfig(botSettings)).journal.find((j) => j.action === 'decision').context);
    assert.equal(jd.strategyId, out.id, 'journal pins the active strategy id');
    assert.equal(jd.strategyDbVersion, 1);
    assert.equal(jd.strategyName, 'chat-draft');

    // page ships the bot settings section
    const html = await (await fetch(base + '/')).text();
    assert.ok(!html.includes('id="botcfg"'), 'settings dialog no longer carries the bot row (#49)');
    assert.ok(html.includes('id="pfBtn"'), 'header portfolio button always present');
    // #166: per-view bot config is reached via a rail row's ⚙ (railcfg) now — no header bot button
    assert.ok(html.includes('id="rail"'), 'fleet rail nav present');
    assert.ok(html.includes('railcfg'), 'rail rows carry a configure control');
    assert.ok(html.includes('id="botdlg"'), 'per-combo bot modal shipped (per-view, instrument-specific)');
    // #165 review: the read-only activated-bots list is gone — the rail is authoritative
    assert.ok(html.includes('data-tab="overview"') && !html.includes('id="botList"') && html.includes('id="haltBanner"'), 'portfolio overview drops the redundant bot list (rail is authoritative) but keeps the halt banner');
    assert.ok(!html.includes('id="botAdd"') && !html.includes('id="botTable"'), 'editable bots table removed from the read-only portfolio modal');

    // settings whitelist accepts the bot object, rejects junk bot keys
    const okSet = await (await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { enabled: false, riskPct: 2 } }) })).json();
    assert.equal(okSet.error, undefined, 'bot object accepted (settings write returns masked settings, no error)');
    const badSet = await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { evil: 1 } }) });
    assert.equal(badSet.status, 400, 'unknown bot keys rejected');
    // deep-merge: partial bot saves keep stored keys the form doesn't carry
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { leverage: { 'WTICO/USD': 12 }, maxPositions: 5 } }) });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { riskPct: 3 } }) });
    const merged = JSON.parse(readFileSync(settingsPath, 'utf8')).bot;
    assert.equal(merged.riskPct, 3);
    assert.equal(merged.maxPositions, 5, 'partial save preserves maxPositions');
    assert.deepEqual(merged.leverage, { 'WTICO/USD': 12 }, 'partial save preserves the leverage map');
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { maxPositions: null } }) });
    assert.equal(JSON.parse(readFileSync(settingsPath, 'utf8')).bot.maxPositions, undefined, 'null deletes a bot key');
  });
});

test('dedicated per-combo strategies (#75): /api/strategies id lookup + manual draft POST, cross-origin rejected, scope carried', async () => {
  const { saveStrategy } = await import('../scripts/strategies.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, {
      name: 'xag-scalper', prompt: 'Scalp XAG on confirmed flips only, tight stop, no chop.',
      spec: { schema_version: 1, entry: { minAxesAligned: 2 }, exit: { stopAtr: 1 } },
      instrument: 'XAG/USD', granularity: 'M5', dedicated: true,
    });
    const full = await (await fetch(base + '/api/strategies?id=' + st.id)).json();
    assert.equal(full.strategy.prompt, 'Scalp XAG on confirmed flips only, tight stop, no chop.', 'full prompt (not the 120-char preview) is served');
    assert.deepEqual(full.strategy.spec, { schema_version: 1, entry: { minAxesAligned: 2 }, exit: { stopAtr: 1 } }, 'spec round-trips parsed, not a JSON string');
    assert.equal(full.strategy.dedicated, 1);
    assert.equal(full.strategy.instrument, 'XAG/USD');

    const missing = await fetch(base + '/api/strategies?id=999999');
    assert.equal(missing.status, 404);
    const badId = await fetch(base + '/api/strategies?id=nope');
    assert.equal(badId.status, 400);

    // manual draft save (bot-modal inline edit path): new INACTIVE version
    const saved = await (await fetch(base + '/api/strategies', { method: 'POST', body: JSON.stringify({ name: 'xag-scalper', prompt: 'Scalp XAG, revised chop filter, tighter stop discipline.', dedicated: true, instrument: 'XAG/USD', granularity: 'M5' }) })).json();
    assert.equal(saved.ok, true);
    assert.equal(saved.strategy.version, 2);
    const list = await (await fetch(base + '/api/strategies')).json();
    assert.equal(list.strategies.find((s) => s.id === saved.strategy.id).active, 0, 'manual draft never activates itself');

    const invalid = await (await fetch(base + '/api/strategies', { method: 'POST', body: JSON.stringify({ name: 'bad', prompt: 'too short' }) })).json();
    assert.equal(invalid.ok, false);

    const cross = await fetch(base + '/api/strategies', { method: 'POST', body: JSON.stringify({ name: 'evil', prompt: 'x'.repeat(30) }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403, 'cross-origin strategy save rejected (same-origin guard applies to every non-GET route)');
  });
});

test('/api/strategies?id= a malformed stored spec never throws/500s — structured null-spec + specError (review fix)', async () => {
  const { withDb } = await import('../scripts/supertrend.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const { saveStrategy } = await import('../scripts/strategies.mjs');
    const st = saveStrategy(dbPath, { name: 'corrupt-spec', prompt: 'A strategy whose stored spec column got hand-edited into garbage.' });
    // bypass saveStrategy's validation to simulate an older/manually-edited row with non-JSON spec
    withDb(dbPath, (db) => db.prepare('UPDATE strategies SET spec=? WHERE id=?').run('{not valid json', st.id));

    const res = await fetch(base + '/api/strategies?id=' + st.id);
    assert.equal(res.status, 200, 'malformed spec must never 500 the handler');
    const body = await res.json();
    assert.equal(body.ok, true);
    assert.equal(body.strategy.spec, null, 'unparseable spec surfaces as null, not a thrown error');
    assert.match(body.strategy.specError, /not valid JSON/, 'structured error flag explains why');
    assert.equal(body.strategy.prompt.startsWith('A strategy whose stored spec'), true, 'the rest of the row is still served');
  });
});

test('save_strategy scope defaulting from the current view (#75): dedicated drafts default instrument/granularity, chat copy points at the bot modal', async () => {
  const { execChatTool } = await import('../scripts/signal-server.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ dbPath }) => {
    const out = JSON.parse(execChatTool('save_strategy', { name: 'view-scoped', prompt: 'Dedicated strategy for the currently viewed combo, holds otherwise.', dedicated: true }, { dbPath, caller: 'chat', view: { instrument: 'XAG/USD', granularity: 'M5' } }));
    assert.match(out.note, /bot modal/, 'chat confirmation copy points at the bot modal, not settings (#75 decision 6)');
    const { strategyById } = await import('../scripts/strategies.mjs');
    const row = strategyById(dbPath, out.id);
    assert.equal(row.instrument, 'XAG/USD', 'scope defaulted from ctx.view since dedicated was requested without an explicit combo');
    assert.equal(row.granularity, 'M5');
    assert.equal(row.dedicated, 1);

    // non-dedicated saves never pick up a scope from the view — shared/unscoped stays the default
    const shared = JSON.parse(execChatTool('save_strategy', { name: 'shared-copilot-strat', prompt: 'A shared strategy usable on any watched combo, holds when unclear.' }, { dbPath, caller: 'chat', view: { instrument: 'XAG/USD', granularity: 'M5' } }));
    assert.equal(strategyById(dbPath, shared.id).instrument, null);

    // an explicit instrument/granularity always wins over the view default
    const explicit = JSON.parse(execChatTool('save_strategy', { name: 'explicit-scope', prompt: 'Dedicated to a different combo than the current view, holds otherwise.', dedicated: true, instrument: 'WTICO/USD', granularity: 'H1' }, { dbPath, caller: 'chat', view: { instrument: 'XAG/USD', granularity: 'M5' } }));
    assert.equal(strategyById(dbPath, explicit.id).instrument, 'WTICO/USD');
  });
});

test('bot modal ships setup + strategy tabs (#75 structural)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('id="botdlg"'), 'per-combo bot modal shipped (per-view, instrument-specific)');
    // #187 review: buttons are generated from TAB_NAMES (one source of truth),
    // so pin the array literal's order instead of literal button markup.
    assert.match(html, /'setup', 'strategy', 'trades', 'audit'\]/, 'bot modal tab set derives from TAB_NAMES, setup first, history tabs present, nothing global');
    // #166: setup/strategy bodies + control ids are namespaced (bid(p, ...)) —
    // this modal is single-instance-only (only openBotModal mounts it), the
    // namespacing just keeps its own ids out of the way of every other id on
    // the page — check for the id-composing calls.
    assert.match(html, /bid\(p, '-setup'\)/, 'setup tab body id present');
    assert.match(html, /bid\(p, '-strategy'\)/, 'strategy tab body id present');
    assert.match(html, /bid\(p, 'StratSel'\)/, 'scope-filtered strategy assignment select present');
    assert.match(html, /bid\(p, 'ShowAll'\)/, '"show all" scope-escape checkbox present');
    assert.match(html, /assigning to /, 'scope mismatch warning copy present');
    assert.match(html, /bmActivate/, 'per-version activate control present');
    assert.match(html, /bid\(p, 'SaveVersion'\)/, 'inline edit → new version control present');
  });
});

test('bmWarn (UI review finding 1) is driven by the RESOLVED botState.strategyName, not the raw settings name, and options flag draft/no-active-version names', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    // the setup-tab warning span must gate on the resolved active-version name
    // for the MODAL's own combo (modalState, from /api/chart — #165 review:
    // renamed from the shared botStateCache so a rail ⚙ open for a different
    // combo than the current view can't read/clobber the wrong state), never
    // on entry.strategyName — an assigned name with zero active versions must
    // still warn.
    assert.match(html, /entry\.enabled && !modalState\?\.strategyName/, 'bmWarn gates on resolved modalState.strategyName (scoped to the modal\'s combo)');
    assert.doesNotMatch(html, /entry\.enabled && !entry\.strategyName/, 'bmWarn no longer trusts the raw settings name alone');
    // the assign <select> must label each option with its active-version
    // state so an operator sees "won't trade" risk before assigning.
    assert.match(html, /— draft, no active version/, 'select options flag names with no active version');
    assert.match(html, /\(active v' \+ av\.version \+ '\)/, 'select options surface the active version number');
  });
});

test('strategy select (UI review finding 2) only previews on change — no write — and assignment is a separate explicit action', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const onchangeBlock = html.match(/document\.getElementById\(bid\(p, 'StratSel'\)\)\.onchange = \(e\) => \{[\s\S]*?\};/);
    assert.ok(onchangeBlock, 'bmStratSel onchange handler found');
    assert.doesNotMatch(onchangeBlock[0], /save\(/, 'selecting a strategy name must never call save() directly — browsing must not rebind a live bot');
    assert.match(onchangeBlock[0], /el\.dataset\.editing = e\.target\.value/, 'selecting still previews (updates editing state + rerenders)');
    // the explicit, reachable single write path for select-driven assignment
    assert.match(html, /bid\(p, 'AssignBtn'\)/, 'explicit assign button present');
    assert.match(html, /getElementById\(bid\(p, 'AssignBtn'\)\)\.onclick = \(e\) => save\(\{ strategyName: editing \|\| null \}, e\.target\);/, 'assign button is the single explicit write path');
    assert.match(html, /n === editing \? ' selected' : ''/, 'the select shows the PREVIEWED name, i.e. exactly what + assign would write');
    assert.match(html, /'editing' in el\.dataset \? el\.dataset\.editing : current/, "an explicit '— none —' preview stays representable so a strategy can be detached");
    // both activation call sites surface a failed activation instead of assigning anyway
    assert.match(html, /if \(!a\.ok\) \{ document\.getElementById\(bid\(p, 'EditErr'\)\)\.textContent = a\.error \|\| 'activation failed'; return; \}/, 'save + activate checks the response before assigning');
    assert.match(html, /if \(await postSave\(row, '\/api\/strategies\/activate', \{ id \}\)\) await assignActivated\(id, editing, row\);/, 'per-version activate assigns only after a stored activation');
  });
});

test('strategy tab "current" derivation prefers the resolved modalState RAW name over the raw legacy-only entry (#197 pre-approval fix + follow-up)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const m = html.match(/const current = modalState\?\.strategyRef \|\| entry\.strategyName \|\| '';/);
    assert.ok(m, "current must be seeded from modalState.strategyRef (RAW kebab-case name), not modalState.strategyName (which is the '<name> v<n>' DISPLAY string and would never match byName)");
    const fn = new Function('modalState', 'entry', `const current = modalState?.strategyRef || entry.strategyName || ''; return current;`);
    assert.equal(fn({ strategyRef: 'resolved-legacy', strategyName: 'resolved-legacy v1' }, {}), 'resolved-legacy', 'legacy-only bot (no entry.strategyName) resolves to the RAW server-resolved name, not the "name vN" display string');
    assert.equal(fn(null, { strategyName: 'named' }), 'named', 'falls back to entry.strategyName when no modalState');
    assert.equal(fn(null, {}), '', 'no strategy assigned stays representable as empty string, not "unset"');
  });
});

test('/api/chart botState.strategyRef is the raw kebab-case strategy name, distinct from strategyName\'s "name vN" display string (#197 follow-up review fix)', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, { name: 'conservative-supertrend', prompt: 'A strategy prompt long enough to pass validation rules.' });
    activateStrategy(dbPath, st.id);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { enabled: true, strategyId: st.id } } } }) });
    const d = await (await fetch(base + '/api/chart?' + new URLSearchParams({ instrument: 'WTICO/USD', granularity: 'M5' }))).json();
    assert.equal(d.botState.strategyRef, 'conservative-supertrend', 'strategyRef is the raw name, matching what byName in the strategy tab is keyed by');
    assert.equal(d.botState.strategyName, 'conservative-supertrend v1', 'strategyName stays the existing "name vN" display string used elsewhere');
  });
});

test('served client scopeOf/mismatched tolerate an assigned name with zero visible rows, e.g. all-archived (review fix, escape-drift guard)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const m = html.match(/const scopeOf = \(name\) => [\s\S]*?\n\s*const mismatched = \(name\) => \{[\s\S]*?\};/);
    assert.ok(m, 'client scopeOf/mismatched found in the served page');
    const { scopeOf, mismatched } = new Function('byName', 'inst', 'gran', `${m[0]}; return { scopeOf, mismatched };`)(new Map(), 'WTICO/USD', 'M5');
    assert.equal(scopeOf('assigned-but-archived'), undefined, 'no throw for a name with zero visible (non-archived) rows');
    assert.equal(mismatched('assigned-but-archived'), false, 'unknown scope is treated as no-mismatch, never throws');
    assert.match(html, /has no active versions \(archived\?\)/, 'strategy tab renders an explicit note for an assigned name with no visible rows');
  });
});

test('silver flow (#75): bot follows a strategy NAME\'s active version across chat iterations, without ever touching bot config', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  const { runBot } = await import('../scripts/bot.mjs');
  const { botConfig, portfolioView } = await import('../scripts/portfolio.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath, settingsPath }) => {
    // v1: drafted dedicated to XAG/M5, activated + assigned via the bot modal's flow
    const v1 = saveStrategy(dbPath, { name: 'silver-flow', prompt: 'Hold unless a confirmed flip breaks the recent range with volume.', instrument: 'XAG/USD', granularity: 'M5', dedicated: true, createdBy: 'chat' });
    activateStrategy(dbPath, v1.id);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'XAG/USD|M5': { enabled: true, strategyName: 'silver-flow' } } } }) });

    const holdBin = join(dir, 'pi-silver');
    writeFileSync(holdBin, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"hold","reasoning":"per strategy"}\'\n');
    chmodSync(holdBin, 0o755);
    const botSettings = { ...JSON.parse(readFileSync(settingsPath, 'utf8')), provider: 'pi', piBin: holdBin };

    await runBot(dbPath, botSettings, { instrument: 'XAG/USD', granularity: 'M5', candle: { open: 24, high: 24.1, low: 23.9, close: 24, time: '2026-07-23T08:00:00Z' }, quote: { last: 24 }, freshFlip: { signal: 'buy' } });
    const j1 = JSON.parse(portfolioView(dbPath, botConfig(botSettings)).journal.find((j) => j.action === 'decision').context);
    assert.equal(j1.strategyDbVersion, 1, 'first deliberation used v1');

    // chat iterates a v2 draft; activating it moves the pointer — bot config untouched
    const v2 = saveStrategy(dbPath, { name: 'silver-flow', prompt: 'Hold unless a confirmed flip breaks the recent range with volume; tighter chop filter now.', instrument: 'XAG/USD', granularity: 'M5', dedicated: true, createdBy: 'chat' });
    activateStrategy(dbPath, v2.id);
    const cfgAfter = await (await fetch(base + '/api/settings')).json();
    assert.deepEqual(cfgAfter.bot.bots['XAG/USD|M5'], { enabled: true, strategyName: 'silver-flow' }, 'bot config never changed across the v2 activation');

    await runBot(dbPath, botSettings, { instrument: 'XAG/USD', granularity: 'M5', candle: { open: 24, high: 24.1, low: 23.9, close: 24, time: '2026-07-23T08:05:00Z' }, quote: { last: 24 }, freshFlip: { signal: 'sell' } });
    const j2 = JSON.parse(portfolioView(dbPath, botConfig(botSettings)).journal.find((j) => j.action === 'decision').context);
    assert.equal(j2.strategyDbVersion, 2, 'the bot picked up v2 at the next deliberation, unassisted');
    assert.equal(j2.strategyName, 'silver-flow');

    const bots = await (await fetch(base + '/api/bots')).json();
    assert.equal(bots.bots.find((b) => b.combo === 'XAG/USD|M5').strategyName, 'silver-flow v2', '/api/bots reflects the active version too');
  });
});

test('trader memories (#44): save_memory chat tool is trader-initiated (chat-only, no bot side effect)', async () => {
  const { execChatTool } = await import('../scripts/signal-server.mjs');
  const { listMemories } = await import('../scripts/memories.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ dbPath }) => {
    // mirrors save_strategy's test: the tool executes directly against the
    // registry with a db ctx, not through the pi loop, so no pi fixture needed
    const out = execChatTool('save_memory', { content: 'Never chase a flip older than 2 bars.', weight: 4 }, { dbPath, caller: 'chat' });
    assert.match(out, /weight 4/);
    assert.match(out, /Never chase a flip older than 2 bars\./);
    const rows = listMemories(dbPath);
    assert.equal(rows.length, 1);
    assert.equal(rows[0].source, 'chat', 'chat tool saves are source=chat');
    assert.equal(rows[0].weight, 4);

    // default weight when omitted
    execChatTool('save_memory', { content: 'Default weight rule.' }, { dbPath, caller: 'chat' });
    assert.equal(listMemories(dbPath).find((r) => r.content === 'Default weight rule.').weight, 3);

    // numeric-string weight coerces; garbage throws instead of silently defaulting
    assert.match(execChatTool('save_memory', { content: 'Numeric string coerces.', weight: '5' }, { dbPath, caller: 'chat' }), /weight 5/);
    assert.throws(() => execChatTool('save_memory', { content: 'Bad weight.', weight: 'high' }, { dbPath, caller: 'chat' }), /weight/);

    // the bot deliberation loop's tool surface (botToolDefs, the same helper
    // supertrend.mjs wires up for the bot run) excludes both save_strategy AND
    // save_memory: memory saves are chat-only, never a side effect of a trade decision
    const { CHAT_TOOLS, botToolDefs } = await import('../scripts/signal-server.mjs');
    const chatToolNames = CHAT_TOOLS.map((t) => t.name);
    assert.ok(chatToolNames.includes('save_memory') && chatToolNames.includes('save_strategy'), 'full chat surface includes both');
    const botToolNames = botToolDefs().map((t) => t.name);
    assert.ok(!botToolNames.includes('save_memory') && !botToolNames.includes('save_strategy'), 'bot deliberation tool surface excludes both');
  });
});

test('trader memories (#44): /api/memories CRUD over HTTP, cross-origin POST rejected, injected as advisory context', async () => {
  const { memoriesContext } = await import('../scripts/memories.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const empty = await (await fetch(base + '/api/memories')).json();
    assert.deepEqual(empty, { ok: true, memories: [], archivedCount: 0 });

    const saved = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'save', content: 'Trail stops on WTI after a 1% move.', weight: 4 }) })).json();
    const strSaved = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'save', content: 'Numeric-string weight via API.', weight: '2' }) })).json();
    assert.equal(strSaved.ok && strSaved.memory.weight, 2, 'API save coerces numeric-string weights like the chat tool');
    const xss = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'save', content: '<img src=x onerror=alert(1)>', weight: 1 }) })).json();
    const served = await (await fetch(base + '/')).text();
    assert.match(served, /esc\(m\.content\)/, 'the memories list renders content through esc() — markup in a memory can never become live DOM');
    await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'archive', id: xss.memory.id }) });
    await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'archive', id: strSaved.memory.id }) });
    assert.equal(saved.ok, true);
    assert.equal(saved.memory.source, 'manual', 'HTTP-driven saves are source=manual, never chat');
    const id = saved.memory.id;

    const listed = await (await fetch(base + '/api/memories')).json();
    assert.equal(listed.memories.length, 1);
    assert.equal(listed.memories[0].content, 'Trail stops on WTI after a 1% move.');

    const reweighted = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'reweight', id, weight: 2 }) })).json();
    assert.equal(reweighted.ok, true);
    assert.equal((await (await fetch(base + '/api/memories')).json()).memories[0].weight, 2);

    const edited = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'edit', id, content: 'Trail stops after a 1.5% move.' }) })).json();
    assert.equal(edited.ok, true);
    assert.equal((await (await fetch(base + '/api/memories')).json()).memories[0].content, 'Trail stops after a 1.5% move.');

    const badAction = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'nope', id }) })).json();
    assert.equal(badAction.ok, false);
    const badWeight = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'reweight', id, weight: 99 }) })).json();
    assert.equal(badWeight.ok, false, 'weight validated server-side');

    const archived = await (await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'archive', id }) })).json();
    assert.equal(archived.ok, true);
    const afterArchive = await (await fetch(base + '/api/memories')).json();
    assert.equal(afterArchive.memories.length, 0, 'archived memory drops from the active list');
    assert.equal(afterArchive.archivedCount, 3, 'all fixture memories (coercion + XSS probe) are archived');

    // cross-origin POST rejected by the same CSRF guard as /api/settings
    const cross = await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'archive', id }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403);

    // advisory context injection: non-empty once an active memory exists
    await fetch(base + '/api/memories', { method: 'POST', body: JSON.stringify({ action: 'save', content: 'Hold through FOMC unless stopped out.', weight: 5 }) });
    const ctx = memoriesContext(dbPath);
    assert.match(ctx, /Hold through FOMC unless stopped out\./);

    const html = await (await fetch(base + '/')).text();
    // #108: memories is a tab inside the consolidated settings modal — the static
    // cfgdlg markup stays empty (panels are rendered by cfg()); the container ids
    // live in the inline script and the standalone memdlg is gone.
    assert.ok(!html.includes('<dialog id="memdlg"'), 'standalone memories dialog removed');
    assert.ok(html.includes('id="memList"') && html.includes('id="memArchivedWrap"'), 'memories tab ships list + archived count');
    assert.ok(html.includes('id="memNewContent"') && html.includes('id="memAddBtn"'), 'memories tab ships an add affordance (new memory input + button)');
    // (the settings-tab set itself is pinned once in the modal-chrome test above)
    assert.ok(!html.includes('id="memBtn"'), 'redundant header memories button removed — reached via the settings modal');
  });
});

test('gate prompts (#58): save_gate_prompt chat tool stores INACTIVE drafts, excluded from botToolDefs, human-only activation via /api/gate-prompts', async () => {
  const { execChatTool, botToolDefs } = await import('../scripts/signal-server.mjs');
  const { activeGatePrompt, listGatePrompts } = await import('../scripts/gate-prompts.mjs');
  const { FILTER_RULES, FILTER_SCHEMA_SUFFIX } = await import('../scripts/supertrend.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // the tool executes directly against the registry with a db ctx, no pi fixture needed
    const out = JSON.parse(execChatTool('save_gate_prompt', { gate: 'filter', prompt: 'Draft: require two confirming bars before any alert.' }, { dbPath }));
    assert.equal(out.gate, 'filter');
    assert.equal(out.version, 1);
    assert.match(out.note, /NOT active/);
    assert.equal(activeGatePrompt(dbPath, 'filter'), null, 'drafting cannot activate — chat tool has no activate param at all');
    assert.equal(botToolDefs().map((t) => t.name).includes('save_gate_prompt'), false, 'gate-prompt drafting is chat-only, never a bot deliberation side effect');

    // GET /api/gate-prompts: no active override yet — filter effective prompt is the builtin, byte-identical
    const g1 = await (await fetch(base + '/api/gate-prompts')).json();
    assert.equal(g1.ok, true);
    assert.equal(g1.gates.filter.prompt, FILTER_RULES + FILTER_SCHEMA_SUFFIX, 'unset: fallback is byte-identical to the shipped constant');
    assert.equal(g1.gates.filter.promptVersion, 'builtin');
    assert.equal(g1.gates.filter.drafts.length, 1);
    assert.equal(g1.gates.filter.drafts[0].active, 0);
    assert.deepEqual(g1.gates.bot.toolset, [...botToolDefs().map((t) => t.name), 'web_search']);
    assert.equal(g1.gates.bot.strategyName, null, 'no active strategy — the bot does not trade');
    assert.ok(g1.gates.chat.toolset.includes('save_memory') && g1.gates.chat.toolset.includes('save_gate_prompt'));

    // human activation: same-origin POST works, cross-origin rejected
    const draftId = g1.gates.filter.drafts[0].id;
    const cross = await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'activate', id: draftId }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403, 'cross-origin activation rejected');
    assert.equal(activeGatePrompt(dbPath, 'filter'), null, 'rejected cross-origin call never activated anything');
    const act = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'activate', id: draftId }) })).json();
    assert.equal(act.ok, true);
    assert.equal(activeGatePrompt(dbPath, 'filter').id, draftId);

    // now-active override is what /api/gate-prompts and the chat context both carry
    const g2 = await (await fetch(base + '/api/gate-prompts')).json();
    assert.equal(g2.gates.filter.promptVersion, 1);
    assert.match(g2.gates.filter.prompt, /Draft: require two confirming bars/);
    assert.ok(g2.gates.filter.prompt.endsWith(FILTER_SCHEMA_SUFFIX), 'schema suffix always appended after the override text');

    const bad = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'activate', id: 99999 }) })).json();
    assert.equal(bad.ok, false);

    // human-only deactivation restores the builtin fallback
    const deact = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'deactivate', id: draftId }) })).json();
    assert.equal(deact.ok, true);
    assert.equal(activeGatePrompt(dbPath, 'filter'), null);

    // #108: gates is a tab inside the consolidated settings modal (was a standalone dialog)
    const html = await (await fetch(base + '/')).text();
    assert.ok(!html.includes('<dialog id="gatedlg"'), 'standalone gates dialog removed');
    assert.ok(html.includes('id="gatesTabs"') && html.includes('id="gatesList"'), 'gates tab ships the gates transparency section');
    // (the settings-tab set itself is pinned once in the modal-chrome test above)
    assert.ok(!html.includes('id="gateBtn"'), 'redundant header gates button removed — reached via the settings modal');
  });
});

test('gate prompts (#90): inline "save" draft action from the dedicated gates modal — same writer as the chat tool, gate-enum-validated, stored INACTIVE, cross-origin rejected, activation stays its own human-only step', async () => {
  const { activeGatePrompt } = await import('../scripts/gate-prompts.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // cross-origin rejected by the same generic CSRF guard as every other non-GET route
    const cross = await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'save', gate: 'filter', prompt: 'Cross-origin draft attempt.' }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403, 'cross-origin save rejected');

    // same-origin save creates a new INACTIVE draft version for the gate
    const saved = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'save', gate: 'filter', prompt: 'Inline UI draft: require two confirming bars.' }) })).json();
    assert.equal(saved.ok, true);
    assert.equal(saved.draft.gate, 'filter');
    assert.equal(saved.draft.version, 1);
    assert.equal(activeGatePrompt(dbPath, 'filter'), null, 'saving a draft never activates it — activation is a separate call');

    const g = await (await fetch(base + '/api/gate-prompts')).json();
    assert.equal(g.gates.filter.drafts.length, 1);
    assert.equal(g.gates.filter.drafts[0].active, 0);

    // gate enum validated — only filter/recheck are overridable; bot/chat rejected
    const badGate = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'save', gate: 'bot', prompt: 'Not overridable.' }) })).json();
    assert.equal(badGate.ok, false);
    assert.match(badGate.error, /gate must be one of/);

    // human-only activation still requires the separate 'activate' action + id, same-origin
    const draftId = g.gates.filter.drafts[0].id;
    const act = await (await fetch(base + '/api/gate-prompts', { method: 'POST', body: JSON.stringify({ action: 'activate', id: draftId }) })).json();
    assert.equal(act.ok, true);
    assert.equal(activeGatePrompt(dbPath, 'filter').id, draftId);

    // the dedicated gates modal ships the inline draft editor (reuses the #75 strategy-tab pattern)
    const html = await (await fetch(base + '/')).text();
    assert.match(html, /gateSaveDraft/, 'inline save-as-draft control present');
    assert.match(html, /gateEditPrompt/, 'inline draft textarea present');
  });
});

test('re-check (#70): POST /api/recheck runs the LATEST signal via fake pi, persists, returns, rides with /api/chart on reload; cross-origin + no-signal + no-provider handled; gate visible in settings + save_gate_prompt accepts it', async () => {
  const { execChatTool } = await import('../scripts/signal-server.mjs');
  const { RECHECK_RULES, RECHECK_SCHEMA_SUFFIX } = await import('../scripts/supertrend.mjs');
  const { latestRecheck } = await import('../scripts/signal-rechecks.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, sigTime, settingsPath, dbPath }) => {
    // cross-origin rejected before any provider/signal work happens
    const cross = await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }), headers: { origin: 'https://evil.example' } });
    assert.equal(cross.status, 403);

    // no signal recorded for this combo yet: 404, no crash
    const none = await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: 'XAU/USD', granularity: 'M5' }) });
    assert.equal(none.status, 404);

    // no LLM provider configured: fail-open UX — a visible error, not a 500/crash
    writeFileSync(settingsPath, JSON.stringify({ provider: 'none' }));
    const noProvider = await (await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }) })).json();
    assert.equal(noProvider.ok, false);
    assert.match(noProvider.error, /provider/);

    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho '{"verdict": "invalidated", "reason": "reversed hard through the flip level"}'\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ provider: 'pi', piBin }));

    const beforeSignals = withDb(dbPath, (d) => d.prepare('SELECT * FROM signals').all());
    const r = await (await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }) })).json();
    assert.equal(r.ok, true);
    assert.equal(r.verdict, 'invalidated');
    assert.equal(r.reason, 'reversed hard through the flip level');
    assert.equal(r.promptVersion, 'builtin');
    assert.match(r.at, /^\d{4}-\d{2}-\d{2}T/);

    // persisted to signal_rechecks, and the ORIGINAL signal row untouched
    const persisted = latestRecheck(dbPath, INSTRUMENT, 'M5', sigTime);
    assert.equal(persisted.verdict, 'invalidated');
    const afterSignals = withDb(dbPath, (d) => d.prepare('SELECT * FROM signals').all());
    assert.deepEqual(afterSignals, beforeSignals, 'the signals table is byte-identical after a re-check');

    // /api/chart reload carries the last re-check under the signal, no extra POST
    const chart = await (await fetch(base + '/api/chart?' + new URLSearchParams({ instrument: INSTRUMENT, granularity: 'M5' }))).json();
    assert.deepEqual(chart.recheck, { verdict: 'invalidated', reason: 'reversed hard through the flip level', at: r.at, promptVersion: 'builtin' });

    // the settings gates section lists 'recheck' with its effective prompt + no toolset
    const gates = await (await fetch(base + '/api/gate-prompts')).json();
    assert.equal(gates.gates.recheck.prompt, RECHECK_RULES + RECHECK_SCHEMA_SUFFIX);
    assert.equal(gates.gates.recheck.promptVersion, 'builtin');
    assert.deepEqual(gates.gates.recheck.toolset, []);
    assert.equal(gates.gates.recheck.drafts.length, 0);

    // save_gate_prompt now accepts 'recheck' too (chat-only, human activates in settings)
    const out = JSON.parse(execChatTool('save_gate_prompt', { gate: 'recheck', prompt: 'Weigh realized excursion heavily.' }, { dbPath }));
    assert.equal(out.gate, 'recheck');
    const gates2 = await (await fetch(base + '/api/gate-prompts')).json();
    assert.equal(gates2.gates.recheck.drafts.length, 1);

    // the verdict row ships the 🔁 button and its INFO overlay entry
    const html = await (await fetch(base + '/')).text();
    assert.match(html, /id="recheckBtn"/);
    assert.match(html, /recheck: '[^']*re-check/i, 'INFO overlay entry documents the 🔁 button');
  });
});

test('#163: /api/recheck accepts ?signal=<time> to recheck an explicit signal (back-compat: no param rechecks latest)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, sigTime, settingsPath, dbPath }) => {
    // a second, older signal for the same combo
    const olderTime = '2026-07-22T09:00:00.000Z';
    recordSignal(dbPath, INSTRUMENT, 'M5', { time: olderTime, signal: 'buy', price: 99 }, 40);

    const piBin = join(dir, 'pi');
    writeFileSync(piBin, `#!/bin/sh\necho '{"verdict": "valid", "reason": "still holds"}'\n`);
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ provider: 'pi', piBin }));

    // explicit signal param rechecks THAT signal, not the latest one
    const r = await (await fetch(`${base}/api/recheck?${new URLSearchParams({ signal: olderTime })}`, {
      method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }),
    })).json();
    assert.equal(r.ok, true);
    assert.equal(r.verdict, 'valid');
    const { latestRecheck } = await import('../scripts/signal-rechecks.mjs');
    assert.ok(latestRecheck(dbPath, INSTRUMENT, 'M5', olderTime), 'recheck persisted against the explicit signal, not the latest');
    assert.equal(latestRecheck(dbPath, INSTRUMENT, 'M5', sigTime), null, 'the latest signal was NOT touched');

    // unknown signal id -> 404-style error, not a crash
    const unknown = await (await fetch(`${base}/api/recheck?${new URLSearchParams({ signal: '2099-01-01T00:00:00.000Z' })}`, {
      method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }),
    }));
    assert.equal(unknown.status, 404);

    // no param: back-compat, latest signal
    const latest = await (await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }) })).json();
    assert.equal(latest.ok, true);
    assert.ok(latestRecheck(dbPath, INSTRUMENT, 'M5', sigTime), 'no-param recheck lands on the latest signal');
  });
});

test('#163 review: a failing deferred chart acquisition (setImmediate) is caught, not an unhandled exception', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath } = fixtureDb(dir);
  const fresh = series([200, 201], Date.now() - 600000).map((c) => ({ ...c, complete: true }));
  fresh[1] = { ...fresh[1], complete: false }; // forming candle drives quote.last
  let uncaught = null;
  const onUncaught = (err) => { uncaught = err; };
  process.on('uncaughtException', onUncaught);
  try {
    const d = await chartData(dbPath, INSTRUMENT, { fetcher: async () => fresh });
    assert.equal(d.quote.last, 201, 'GET still serves the live tail even though the write is about to fail');
    // Make the DEFERRED write fail: the read already happened above, so this
    // only breaks the setImmediate-scheduled storeCandles() call.
    chmodSync(dbPath, 0o444);
    // Flush the setImmediate queue a few times over.
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setTimeout(r, 20));
    assert.equal(uncaught, null, 'deferred write failure must be caught internally, never surface as an unhandled exception');
  } finally {
    process.off('uncaughtException', onUncaught);
    chmodSync(dbPath, 0o644);
  }
});

test('#163: a live fetch\'s newly-COMPLETE candles are in the response candles array before the deferred write lands (no gap)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const { dbPath } = fixtureDb(dir);
  // one brand-new complete candle the DB has never seen, plus a forming tail
  const fresh = series([202, 203], Date.now() - 600000).map((c) => ({ ...c, complete: true }));
  fresh[1] = { ...fresh[1], complete: false };
  const d = await chartData(dbPath, INSTRUMENT, { fetcher: async () => fresh });
  assert.ok(d.candles.some((c) => c.time === fresh[0].time && c.close === 202), 'the newly-fetched complete candle is already in the response');
  // and it is NOT yet in the DB — persistence is still deferred
  const stillNotPersisted = withDb(dbPath, (d2) => d2.prepare('SELECT * FROM candles WHERE instrument=? AND granularity=? AND time=?').get(INSTRUMENT, 'M5', fresh[0].time));
  assert.equal(stillNotPersisted, undefined, 'the deferred write has not run yet — merge is in-memory only');
});

test('gap backfill: a hole in the stored window is repaired via a deferred ranged fetch (from=gap start), not blocking the GET', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const dbPath = join(dir, 'db.sqlite');
  const before = series([100, 101, 102], Date.parse('2026-07-22T08:00:00Z'));
  const after = series([110, 111, 112], Date.parse('2026-07-22T09:00:00Z')); // 55 min gap after `before` (>> 3x M5)
  storeCandles(dbPath, INSTRUMENT, 'M5', [...before, ...after]);
  const gapStart = before[before.length - 1].time;
  const gapEnd = after[0].time;
  const requests = [];
  const fetcher = async (opts) => {
    if (!opts.from) return []; // the freshness live-tail probe inside chartData — irrelevant here
    requests.push(opts);
    const ms = Date.parse(opts.from);
    const step = 300000;
    const rows = [];
    for (let t = ms; t < Date.parse(gapEnd); t += step) {
      rows.push({ time: new Date(t).toISOString(), open: 105, high: 105.2, low: 104.8, close: 105, volume: 5, complete: true });
    }
    return rows;
  };
  await chartData(dbPath, INSTRUMENT, { fetcher });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(requests.length, 1, 'exactly one ranged repair fetch scheduled for the one gap');
  assert.equal(requests[0].from, gapStart);
  const repaired = withDb(dbPath, (db) => db.prepare(
    'SELECT COUNT(*) AS n FROM candles WHERE instrument=? AND granularity=? AND time > ? AND time < ?')
    .get(INSTRUMENT, 'M5', gapStart, gapEnd));
  assert.ok(Number(repaired.n) > 0, 'the gap now has rows persisted');

  // A second chartData call for the same combo must NOT re-fetch the same gap
  // (still visible in the stored window until the repair rows fill it in, but
  // the attempted-memory prevents a second network hit regardless).
  await chartData(dbPath, INSTRUMENT, { fetcher });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(requests.length, 1, 'the already-attempted gap is not re-fetched on a second read');
});

test('gap backfill: a hole OLDER than the served window (outside chartData default count) is still detected and repaired', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const dbPath = join(dir, 'db.sqlite');
  const before = series([100, 101, 102], Date.parse('2026-06-01T08:00:00Z'));
  const after = series([110, 111, 112], Date.parse('2026-06-01T09:00:00Z')); // 55 min gap, far in the past
  // 200 contiguous candles right after `after` (no interior gap) — well past
  // the default served window (count=120)
  const filler = series(Array.from({ length: 200 }, (_, i) => 120 + i), Date.parse('2026-06-01T09:15:00Z'));
  storeCandles(dbPath, INSTRUMENT, 'M5', [...before, ...after, ...filler]);
  const gapStart = before[before.length - 1].time;
  const gapEnd = after[0].time;
  const requests = [];
  const fetcher = async (opts) => {
    if (!opts.from) return []; // the freshness live-tail probe inside chartData — irrelevant here
    requests.push(opts);
    const ms = Date.parse(opts.from);
    const step = 300000;
    const rows = [];
    for (let t = ms; t < Date.parse(gapEnd); t += step) {
      rows.push({ time: new Date(t).toISOString(), open: 105, high: 105.2, low: 104.8, close: 105, volume: 5, complete: true });
    }
    return rows;
  };
  const d = await chartData(dbPath, INSTRUMENT, { fetcher });
  assert.ok(!d.candles.some((c) => c.time === gapStart), 'sanity: the gap boundary is outside the served window');
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(requests.length, 1, 'the out-of-window gap was still detected (full stored-span scan) and scheduled for repair');
  assert.equal(requests[0].from, gapStart);
  const repaired = withDb(dbPath, (db) => db.prepare(
    'SELECT COUNT(*) AS n FROM candles WHERE instrument=? AND granularity=? AND time > ? AND time < ?')
    .get(INSTRUMENT, 'M5', gapStart, gapEnd));
  assert.ok(Number(repaired.n) > 0, 'the out-of-window gap now has rows persisted');
});

test('AC3: chartData with fetcher:null over a gappy stored window schedules no repair (a null fetcher must never be called)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const dbPath = join(dir, 'db.sqlite');
  const before = series([100, 101, 102], Date.parse('2026-07-22T08:00:00Z'));
  const after = series([110, 111, 112], Date.parse('2026-07-22T09:00:00Z'));
  storeCandles(dbPath, INSTRUMENT, 'M5', [...before, ...after]);
  const d = await chartData(dbPath, INSTRUMENT, { fetcher: null });
  assert.ok(d.candles.length, 'chart still renders with a null fetcher');
  await new Promise((r) => setTimeout(r, 20));
  const { n } = withDb(dbPath, (db) => db.prepare('SELECT COUNT(*) AS n FROM candles').get());
  assert.equal(Number(n), 6, 'no repair rows were inserted');
});

test('#163: GET /api/health serves feed freshness, halted, llm/news/bots summaries — read-only', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath, settingsPath }) => {
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ watchers: `${INSTRUMENT}|M5` }) });
    seedDecision(dbPath, { at: new Date().toISOString(), action: 'buy', reasoning: 'trend' });

    const h = await (await fetch(base + '/api/health')).json();
    assert.equal(h.ok, true);
    assert.equal(h.halted, false);
    assert.equal(h.feed.length, 1);
    assert.equal(h.feed[0].instrument, INSTRUMENT);
    assert.equal(h.feed[0].granularity, 'M5');
    assert.equal(typeof h.feed[0].ageSec, 'number');
    assert.equal(h.news.mode, 'free', 'no NEWSAPI_AI_KEY configured');
    assert.equal(h.news.gnewsMode, 'off', 'no GNEWS_KEY configured');
    assert.equal(typeof h.llm, 'object');
    assert.ok(h.llm.lastOkAt === null || typeof h.llm.lastOkAt === 'string');
    assert.ok(Array.isArray(h.bots));
    // #199: the heartbeat is the only cycle owner — no owner field, cycle status only
    assert.deepEqual(h.cycle, { lastCycleAt: null, lastCycleError: null });
    // fixtureDb's seeded row carries no verdict (recordSignal alone never
    // sets one) — it must not count as a filter-judged row.
    assert.deepEqual(h.filter, { checked: 0, errors: 0, rate: 0, warn: false, dominantKind: null });

    // mutating verbs are never accepted on a read-only surface
    const post = await fetch(base + '/api/health', { method: 'POST' });
    assert.equal(post.status, 404, 'health only registers a GET route');
  });
});

test('GET /api/health: a configured GNEWS_KEY + mode surfaces as news.gnewsMode', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ GNEWS_KEY: 'gk-secret', GNEWS_MODE: 'shadow' }) });
    const h = await (await fetch(base + '/api/health')).json();
    assert.equal(h.news.gnewsMode, 'shadow');
  });
});

// The filter fails open, so a degraded gate looks identical to a
// healthy one everywhere else — GET /api/health is where the health strip
// gets the derived rate/warn/dominantKind it renders.
test('GET /api/health: a recent filter-error rate at/above the named threshold surfaces filter.warn=true with the dominant error kind', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    withDb(dbPath, (db) => {
      const ins = db.prepare('INSERT INTO signals (instrument, granularity, time, signal, price, verdict, reason, notified) VALUES (?,?,?,?,?,?,?,?)');
      for (let i = 0; i < 20; i++) {
        const t = new Date(Date.parse('2026-07-25T00:00:00Z') + i * 60000).toISOString();
        const reason = i < 5 ? 'filter error: openai HTTP 503: upstream unavailable' : 'fine';
        ins.run(INSTRUMENT, 'M5', t, 'buy', 100, 'alert', reason, 1);
      }
    });
    const h = await (await fetch(base + '/api/health')).json();
    assert.equal(h.filter.checked, 20);
    assert.equal(h.filter.errors, 5);
    assert.equal(h.filter.rate, 0.25);
    assert.equal(h.filter.warn, true);
    assert.equal(h.filter.dominantKind, 'server error');
  });
});

test('#199: a legacy stored watcherOwner key never breaks settings reads/writes and never leaks over GET', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    writeFileSync(settingsPath, JSON.stringify({ watcherOwner: 'server', instrument: 'XAU/USD' }));

    const get = await (await fetch(base + '/api/settings')).json();
    assert.equal(get.watcherOwner, undefined, 'legacy key never leaks over GET');
    assert.equal(get.instrument, 'XAU/USD', 'other stored settings still read fine');

    // a PATCH that doesn't touch watcherOwner must not be rejected by its presence
    const patch = await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ granularity: 'M15' }) });
    assert.equal(patch.status, 200, 'legacy key in the stored file never blocks an unrelated write');

    const stored = JSON.parse(readFileSync(settingsPath, 'utf8'));
    assert.equal(stored.watcherOwner, undefined, 'an unrelated write also scrubs the retired key from disk');

    // explicitly patching the retired key is now an unknown-key rejection
    const bad = await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ watcherOwner: 'server' }) });
    assert.equal(bad.status, 400);

    const h = await (await fetch(base + '/api/health')).json();
    assert.equal(h.cycle.owner, undefined, 'no owner field anywhere in health');
  });
});

test('#199: warnLegacyLaunchAgent logs once when the decommissioned plist is still installed, and never when absent', () => {
  const homeAbsent = mkdtempSync(join(tmpdir(), 'home-'));
  const warningsAbsent = [];
  warnLegacyLaunchAgent((msg) => warningsAbsent.push(msg), homeAbsent);
  assert.equal(warningsAbsent.length, 0, 'no leftover plist → no warning');

  const homePresent = mkdtempSync(join(tmpdir(), 'home-'));
  mkdirSync(join(homePresent, 'Library/LaunchAgents'), { recursive: true });
  writeFileSync(join(homePresent, 'Library/LaunchAgents/com.market-signals.supertrend.plist'), '');
  const warningsPresent = [];
  warnLegacyLaunchAgent((msg) => warningsPresent.push(msg), homePresent);
  assert.equal(warningsPresent.length, 1);
  assert.match(warningsPresent[0], /launchctl bootout gui\/\$UID\/com\.market-signals\.supertrend/);
});

test('#163 review: GET /api/health never runs portfolio.mjs migrations (no positions/portfolio/bot_trades tables)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const h = await (await fetch(base + '/api/health')).json();
    assert.equal(h.ok, true);
    assert.equal(h.halted, false, 'missing portfolio table reads as not-halted');

    const { DatabaseSync } = await import('node:sqlite');
    const db = new DatabaseSync(dbPath);
    const tables = db.prepare("SELECT name FROM sqlite_master WHERE type='table'").all().map((r) => r.name);
    db.close();
    for (const t of ['portfolio', 'positions', 'bot_trades', 'bot_journal']) {
      assert.ok(!tables.includes(t), `health must not create portfolio table "${t}"`);
    }
  });
});

test('#163: the 24h stat is granularity-independent — same value whether the chart is viewed at M5 or a coarser granularity', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    // 24h of M5 candles (288 bars) trending from 100 to 90, PLUS a sparser M15
    // series over the same span whose endpoints differ slightly — proves the
    // 24h% comes from the fixed M5 resolution, not the requested granularity.
    const start = Date.now() - 24 * 3600000;
    const m5 = Array.from({ length: 289 }, (_, i) => {
      const close = 100 - (i / 288) * 10;
      return { time: new Date(start + i * 300000).toISOString(), open: close, high: close + 0.2, low: close - 0.2, close, volume: 5, complete: true };
    });
    storeCandles(dbPath, INSTRUMENT, 'M5', m5);
    const m15 = Array.from({ length: 20 }, (_, i) => {
      const close = 50; // deliberately flat/different so a granularity-scoped read would disagree
      return { time: new Date(start + i * 900000).toISOString(), open: close, high: close + 0.2, low: close - 0.2, close, volume: 5, complete: true };
    });
    storeCandles(dbPath, INSTRUMENT, 'M15', m15);

    const d5 = await (await fetch(`${base}/api/chart?${new URLSearchParams({ instrument: INSTRUMENT, granularity: 'M5' })}`)).json();
    const d15 = await (await fetch(`${base}/api/chart?${new URLSearchParams({ instrument: INSTRUMENT, granularity: 'M15' })}`)).json();
    assert.equal(d5.quote.change24hPct, d15.quote.change24hPct, 'same 24h% regardless of viewed granularity');
    assert.ok(d5.quote.change24hPct < 0, 'sanity: the fixed M5 series drives the number (trending down), not the flat M15 one');
  });
});

test('#163: GET /api/chart persists its backfill via the deferred acquisition task (never crashes the response), and settles idempotently', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const closes = [...Array(20).fill(50), ...Array.from({ length: 20 }, (_, i) => 50 - i)];
    const start = Date.now() - 40 * 900000;
    storeCandles(dbPath, INSTRUMENT, 'M15', closes.map((c, i) => ({
      time: new Date(start + i * 900000).toISOString(), open: c, high: c + 0.2, low: c - 0.2, close: c, volume: 5, complete: true,
    })));
    const beforeSignals = withDb(dbPath, (d) => d.prepare('SELECT * FROM signals').all());
    const res = await fetch(`${base}/api/chart?granularity=M15`);
    assert.equal(res.status, 200, 'the GET itself never fails even though persistence is deferred');
    // the deferred task settles shortly after — same guarantee the "lazily
    // backfills" test exercises via the response body; here we assert on the
    // table directly to prove the write is the DEFERRED task's, not the GET's.
    let after = beforeSignals;
    for (let i = 0; i < 40 && after.length === beforeSignals.length; i++) {
      await new Promise((r) => setTimeout(r, 25));
      after = withDb(dbPath, (d) => d.prepare('SELECT * FROM signals').all());
    }
    assert.ok(after.length > beforeSignals.length, 'backfill eventually persists via the deferred task');
    // a second GET after settling adds nothing more (idempotent, no duplicate writes)
    await fetch(`${base}/api/chart?granularity=M15`);
    await new Promise((r) => setTimeout(r, 50));
    const final = withDb(dbPath, (d) => d.prepare('SELECT * FROM signals').all());
    assert.equal(final.length, after.length, 'idempotent: no duplicate backfill rows on a settled combo');
  });
});

test('gate prompts (#58): chat context carries the effective per-gate prompt for discussion', async () => {
  const { activateGatePrompt, saveGatePrompt } = await import('../scripts/gate-prompts.mjs');
  const { FILTER_RULES, FILTER_SCHEMA_SUFFIX } = await import('../scripts/supertrend.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath, settingsPath }) => {
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, '#!/bin/sh\necho ok\n');
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));

    const draft = saveGatePrompt(dbPath, { gate: 'filter', prompt: 'Chat-visible override rules text.' });
    const res1 = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'what are your filter rules?', instrument: INSTRUMENT, granularity: 'M5' }) });
    const done1 = sseEvents(await res1.text()).find((e) => e.type === 'done');
    const msgs1 = await (await fetch(base + `/api/messages?thread=${done1.threadId}`)).json();
    const ctx1 = JSON.parse(msgs1.messages[0].context);
    assert.equal(ctx1.gatePrompts.filter, FILTER_RULES + FILTER_SCHEMA_SUFFIX, 'no active override: builtin carried');
    assert.match(ctx1.gatePrompts.note, /bot prompt is strategy-owned/);

    activateGatePrompt(dbPath, draft.id);
    const res2 = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'and now?', instrument: INSTRUMENT, granularity: 'M5' }) });
    const done2 = sseEvents(await res2.text()).find((e) => e.type === 'done');
    const msgs2 = await (await fetch(base + `/api/messages?thread=${done2.threadId}`)).json();
    const ctx2 = JSON.parse(msgs2.messages[msgs2.messages.length - 2].context);
    assert.match(ctx2.gatePrompts.filter, /Chat-visible override rules text\./, 'active override reflected in the next chat context');
  });
});

test('gates modal is tabbed, one tab per gate (#117)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    // a dedicated gates tab bar exists and shares the modal tab-bar styling
    assert.ok(page.includes('id="gatesTabs"'), 'gates tab bar element present');
    assert.ok(page.includes('#pfTabs, .bmtabs, #cfgTabs, #gatesTabs'), 'gates tabs reuse the shared tab styling');
    // one tab per gate, last tab remembered, rendered as .gatepanel tab panels
    assert.match(page, /GATE_ORDER = \['filter', 'recheck', 'bot', 'chat'\]/, 'one tab per gate in fixed order');
    assert.ok(page.includes("localStorage.getItem('gatesTab')") && page.includes("localStorage.setItem('gatesTab'"), 'last gates tab remembered');
    assert.ok(page.includes('class="gatepanel"'), 'each gate renders in its own tab panel');
  });
});

test('evaluation endpoint (#26): read-only, serves scoreboard+baselines+audit; page ships the tabs', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const r = await (await fetch(base + '/api/evaluation')).json();
    assert.equal(r.ok, true);
    assert.ok(Array.isArray(r.scoreboard) && Array.isArray(r.audit));
    assert.ok(r.baselines && r.baselines.flipFollowing, 'baselines computed from the fixture candles');
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) {
      assert.equal((await fetch(base + '/api/evaluation', { method, body: '{}' })).status, 405, method + ' rejected');
    }
    const html = await (await fetch(base + '/')).text();
    assert.ok(html.includes('id="pfTabs"'), 'portfolio modal tab bar present');
    assert.ok(html.includes('data-tab="audit"') && html.includes('data-tab="performance"'), 'performance + audit tabs present');
  });
});

test('chart ind= param serves display series + state axis gate; chat context carries axisGate (#32)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, settingsPath }) => {
    const d = await (await fetch(base + '/api/chart?ind=ema,rsi,vwap,bogus')).json();
    assert.ok(Array.isArray(d.indicators.ema.ema20) && d.indicators.ema.ema20.length === d.candles.length, 'ema series aligned to candles');
    assert.ok(Array.isArray(d.indicators.rsi) && Array.isArray(d.indicators.vwap));
    assert.equal(d.indicators.macd, undefined, 'unrequested series omitted');
    assert.ok(d.axisGate === null || d.axisGate.axes.trendStrength !== undefined, 'axis gate attached (state-only) when indicators requested');
    const plain = await (await fetch(base + '/api/chart')).json();
    assert.equal(plain.indicators, undefined, 'no ind param → no indicator payload');
    assert.ok(plain.axisGate === null || plain.axisGate.axes, 'axis gate always attached, independent of display toggles');

    // and the chat context carries the same axis block
    const piBin = join(dir, 'pi');
    writeFileSync(piBin, '#!/bin/sh\ncat > /dev/null\necho ok\n');
    chmodSync(piBin, 0o755);
    writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin }));
    const res = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'axis check', instrument: INSTRUMENT, granularity: 'M5' }) });
    const done = sseEvents(await res.text()).find((e) => e.type === 'done');
    const { messages } = await (await fetch(base + '/api/messages?thread=' + done.threadId)).json();
    const ctx = JSON.parse(messages[0].context);
    assert.ok(ctx.axisGate && ctx.axisGate.trendStrength !== undefined, 'chat context carries the axis gate block');
  });
});

test('page ships the always-visible indicator row and oscillator panel (#32, #170)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    assert.ok(!html.includes('id="indbtn"') && html.includes('id="indpanel"'), 'indicator checkboxes always visible — the dead popover trigger is gone');
    assert.ok(html.includes('id="oscwrap"') && html.includes('id="osc"'), 'oscillator sub-panel canvas present');
    assert.ok(html.includes("data-ind"), 'toggles carry indicator keys');
  });
});

test('per-combo bots (#49): map validation, per-combo merge, null-delete, stored indicator default', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    // validation: bad combo key and unknown per-bot keys rejected
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'nope': { enabled: true } } } }) })).status, 400);
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { evil: 1 } } } }) })).status, 400);
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { strategyId: '3' } } } }) })).status, 400, 'string strategyId rejected — no silent never-running bots');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { riskPct: '1.5' } } } }) })).status, 400, 'string riskPct rejected');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { enabled: 'yes' } } } }) })).status, 400, 'non-boolean enabled rejected');
    // add two bots, then patch one field — the other bot and other fields survive
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { enabled: true, strategyId: 3, riskPct: 2 }, 'SPX500/USD|M1': { enabled: false } } } }) });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { riskPct: 1.5 } } } }) });
    let got = await (await fetch(base + '/api/settings')).json();
    assert.deepEqual(got.bot.bots['WTICO/USD|M5'], { enabled: true, strategyId: 3, riskPct: 1.5 }, 'per-combo merge keeps sibling fields');
    assert.ok(got.bot.bots['SPX500/USD|M1'], 'sibling bot untouched');
    // key normalization: a spaced patch merges INTO the normalized entry, never duplicates
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD | M5': { riskPct: 3 } } } }) });
    got = await (await fetch(base + '/api/settings')).json();
    assert.equal(Object.keys(got.bot.bots).filter((k) => k.startsWith('WTICO')).length, 1, 'no duplicate spaced/unspaced keys');
    assert.equal(got.bot.bots['WTICO/USD|M5'].riskPct, 3, 'spaced patch reached the normalized entry');
    // null deletes exactly one bot entry
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'SPX500/USD|M1': null } } }) });
    got = await (await fetch(base + '/api/settings')).json();
    assert.equal(got.bot.bots['SPX500/USD|M1'], undefined);
    assert.ok(got.bot.bots['WTICO/USD|M5']);
    // stored indicator selection becomes the chart default when the URL has none
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ ind: 'ema,rsi' }) });
    const d = await (await fetch(base + '/api/chart')).json();
    assert.deepEqual(d.activeInd, ['ema', 'rsi'], 'global selection applies without URL params');
    assert.ok(d.indicators.ema && d.indicators.rsi, 'series served from the stored default');
    const overridden = await (await fetch(base + '/api/chart?ind=vwap')).json();
    assert.deepEqual(overridden.activeInd, ['vwap'], 'URL still overrides');
  });
});

test('bot merge (#197): a saved strategyName (string OR explicit null) heals a legacy strategyId out of the stored entry', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    // AC3: assigning a new strategyName in a LATER patch (not carrying its own
    // strategyId) drops the stale id already stored from a prior write
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { enabled: true, strategyId: 1 } } } }) });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { strategyName: 'wti-m5-impulse-flip' } } } }) });
    let got = await (await fetch(base + '/api/settings')).json();
    assert.deepEqual(got.bot.bots['WTICO/USD|M5'], { enabled: true, strategyName: 'wti-m5-impulse-flip' }, 'strategyId healed away by the new strategyName write');

    // AC1: a detach (strategyName: null) on an entry carrying a legacy id also
    // clears the id — no ghost fallback on the next read
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { strategyId: 1 } } } }) });
    got = await (await fetch(base + '/api/settings')).json();
    assert.equal(got.bot.bots['WTICO/USD|M5'].strategyId, 1, 'sanity: legacy id is present before the detach');
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { strategyName: null } } } }) });
    got = await (await fetch(base + '/api/settings')).json();
    assert.deepEqual(got.bot.bots['WTICO/USD|M5'], { enabled: true, strategyName: null }, 'detach records the explicit null and clears the legacy strategyId');

    // AC(d): /api/bots (the modal's data source) surfaces the detach as
    // strategyName: null — no ghost fallback to the legacy strategy — which
    // is what drives the "won't trade until assigned" warning.
    const bots = await (await fetch(base + '/api/bots')).json();
    const row = bots.bots.find((b) => b.combo === 'WTICO/USD|M5');
    assert.equal(row.strategyName, null, 'detached bot surfaces no strategy, not the resurrected legacy one');

    // review fix: a patch that sends strategyId ALONGSIDE strategyName is a
    // caller-supplied value, not a stale leftover — the heal must never
    // silently discard it.
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { strategyName: 'wti-m5-impulse-flip', strategyId: 7 } } } }) });
    got = await (await fetch(base + '/api/settings')).json();
    assert.equal(got.bot.bots['WTICO/USD|M5'].strategyId, 7, 'a strategyId sent in the SAME patch as strategyName is preserved, not healed away');
  });
});

test('/api/bots serves the read-only activated-bots list; /api/chart carries botState (#49 design)', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, { name: 'ux-strat', prompt: 'A strategy prompt long enough to pass validation rules.' });
    activateStrategy(dbPath, st.id); // #75: bots follow the ACTIVE version of a name, not a frozen row
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { enabled: true, strategyId: st.id }, 'XAG/USD|M1': { enabled: false } } } }) });
    const r = await (await fetch(base + '/api/bots')).json();
    assert.equal(r.bots.length, 2);
    const wti = r.bots.find((b) => b.combo === 'WTICO/USD|M5');
    assert.equal(wti.enabled, true);
    assert.equal(wti.strategyName, 'ux-strat v1');
    assert.equal(typeof wti.trades, 'number');
    assert.equal(r.halted, false);
    for (const method of ['POST', 'PUT', 'DELETE']) {
      const resp = await fetch(base + '/api/bots', { method, body: '{}' });
      assert.ok([404, 405].includes(resp.status), method + ' has no mutation surface on /api/bots');
    }
    const d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.botState.configured, true);
    assert.equal(d.botState.enabled, true);
    assert.equal(d.botState.strategyName, 'ux-strat v1');
    assert.equal(d.botState.halted, false);
    const d2 = await (await fetch(base + '/api/chart?instrument=XAG/USD&granularity=M1')).json();
    assert.equal(d2.botState.enabled, false);
    assert.equal(d2.botState.configured, true);
  });
});

test('/api/bots exposes per-combo openPnl (sum of unrealized for attributed open positions), keeps existing fields (#162)', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  const { runBot } = await import('../scripts/bot.mjs');
  const { portfolioView, botConfig } = await import('../scripts/portfolio.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, { name: 'openpnl-strat', prompt: 'A strategy prompt long enough to pass validation rules.' });
    activateStrategy(dbPath, st.id);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true, strategyId: st.id, riskPct: 100 } } } }) });

    const bin = join(dir, 'pi-openpnl');
    writeFileSync(bin, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"open","side":"long","notional":500,"stop":85,"reasoning":"openpnl fixture"}\'\n');
    chmodSync(bin, 0o755);
    const settings = { ...JSON.parse(readFileSync(join(dir, 'settings.json'), 'utf8')), provider: 'pi', piBin: bin };
    await runBot(dbPath, settings, { instrument: INSTRUMENT, granularity: 'M5', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:00:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'buy' } });

    const pos = portfolioView(dbPath, botConfig(settings)).positions[0];
    const before = await (await fetch(base + '/api/bots')).json();
    const row = before.bots.find((b) => b.combo === `${INSTRUMENT}|M5`);
    assert.ok(Math.abs(row.openPnl - pos.unrealized) < 0.01, 'openPnl sums unrealized for attributed open positions');
    // a bot that just ran a decision must surface it — regression guard for
    // matching decision rows on the wrong shape (top-level fields, not ctx.*)
    assert.ok(row.lastDecisionAt, 'lastDecisionAt is populated for a bot with a recorded decision');
    assert.equal(row.lastDecisionReason, 'openpnl fixture', 'lastDecisionReason surfaces the actual decision reason');
    // existing fields untouched
    for (const f of ['combo', 'instrument', 'granularity', 'enabled', 'strategyId', 'strategyName', 'riskPct', 'allocationPct', 'leverage', 'trades', 'realized', 'lastDecisionAt', 'lastDecisionReason']) {
      assert.ok(Object.hasOwn(row, f), `existing field ${f} still present`);
    }

    // a combo with no attributed open positions gets null, not 0
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'XAG/USD|M5': { enabled: false } } } }) });
    const after = await (await fetch(base + '/api/bots')).json();
    assert.equal(after.bots.find((b) => b.combo === 'XAG/USD|M5').openPnl, null, 'no attributed open positions → openPnl null');
  });
});

test('/api/bots (#171 review): gateDisagreement ships raw {checked, disagreements} data once disagreements reach the note threshold, excluding forced holds', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true }, [`${INSTRUMENT}|M1`]: { enabled: true } } } }) });
    withDb(dbPath, (db) => {
      db.exec("CREATE TABLE IF NOT EXISTS bot_journal (id INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT NOT NULL, action TEXT NOT NULL, position_id INTEGER, reason TEXT, context TEXT)");
      db.exec("CREATE TABLE IF NOT EXISTS signals (instrument TEXT NOT NULL, granularity TEXT NOT NULL, time TEXT NOT NULL, signal TEXT NOT NULL, price REAL, win_rate REAL, verdict TEXT, reason TEXT, notified INTEGER DEFAULT 0, PRIMARY KEY (instrument, granularity, time))");
      const sig = db.prepare('INSERT INTO signals (instrument, granularity, time, signal, verdict) VALUES (?,?,?,?,?)');
      const dec = db.prepare('INSERT INTO bot_journal (at, action, reason, context) VALUES (?,?,?,?)');
      // M5 combo: 10 gate-bearing flips, 3 real disagreements, PLUS a forced
      // hold on an alert flip that must NOT count as a disagreement or dilute
      // `checked` — this is the exact seeded shape a naive alert+hold check
      // would over-count.
      const rows = [
        ['suppress', 'open'], ['suppress', 'open'], ['alert', 'hold'],
        ['suppress', 'hold'], ['alert', 'open'], ['alert', 'open'], ['alert', 'open'],
        ['suppress', 'hold'], ['alert', 'open'], ['suppress', 'hold'],
      ];
      rows.forEach(([verdict, action], i) => {
        const t = `2026-07-25T00:${String(i).padStart(2, '0')}:00.000Z`;
        sig.run(INSTRUMENT, 'M5', t, 'buy', verdict);
        dec.run(t, 'decision', 'x', JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5', event: 'flip', decision: { action }, instrumentContext: { flip: { time: t } } }));
      });
      const forcedT = '2026-07-25T00:10:00.000Z';
      sig.run(INSTRUMENT, 'M5', forcedT, 'buy', 'alert');
      dec.run(forcedT, 'decision', 'x', JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5', event: 'flip', decision: { action: 'hold', reasoning: 'fail-safe hold: timeout' }, error: 'timeout', instrumentContext: { flip: { time: forcedT } } }));
      // M1 combo: only 1 gate-bearing flip decision — below the need=10
      // window, so gateDisagreement must stay null regardless of outcome.
      const t1 = '2026-07-25T01:00:00.000Z';
      sig.run(INSTRUMENT, 'M1', t1, 'buy', 'suppress');
      dec.run(t1, 'decision', 'x', JSON.stringify({ instrument: INSTRUMENT, granularity: 'M1', event: 'flip', decision: { action: 'open' }, instrumentContext: { flip: { time: t1 } } }));
    });
    const r = await (await fetch(base + '/api/bots')).json();
    const m5 = r.bots.find((b) => b.combo === `${INSTRUMENT}|M5`);
    assert.deepEqual(m5.gateDisagreement, { checked: 10, disagreements: 3 }, 'forced hold on an alert is excluded from both checked and disagreements');
    const m1 = r.bots.find((b) => b.combo === `${INSTRUMENT}|M1`);
    assert.equal(m1.gateDisagreement, null, 'a combo below the need=10 window ships null, not a noisy small-sample note');
  });
});

test('/api/bots (#162): unattributed OPEN positions on an instrument with exactly one configured combo absorb into that combo\'s openPnl', async () => {
  const { botConfig, openPosition } = await import('../scripts/portfolio.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true, riskPct: 100 } } } }) });
    const settings = JSON.parse(readFileSync(join(dir, 'settings.json'), 'utf8'));
    const cfg = botConfig(settings);
    // opened directly via openPosition() — never attributed to any combo's decision journal
    openPosition(dbPath, cfg, { instrument: INSTRUMENT, side: 'long', notional: 1000, price: 87 });
    const { portfolioView } = await import('../scripts/portfolio.mjs');
    const pos = portfolioView(dbPath, cfg).positions[0];
    const bots = await (await fetch(base + '/api/bots')).json();
    const row = bots.bots.find((b) => b.combo === `${INSTRUMENT}|M5`);
    assert.ok(Math.abs(row.openPnl - pos.unrealized) < 0.01, 'unattributed open position absorbed into the sole combo\'s openPnl');
  });
});

test('/api/chart botState (#162 F5/F6): two positions on one instrument at M1 and M5 — each granularity sees only its own', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  const { runBot } = await import('../scripts/bot.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, { name: 'bleed-strat', prompt: 'A strategy prompt long enough to pass validation rules.' });
    activateStrategy(dbPath, st.id);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M1`]: { enabled: true, strategyId: st.id, riskPct: 10 }, [`${INSTRUMENT}|M5`]: { enabled: true, strategyId: st.id, riskPct: 10 } } } }) });
    const settings = JSON.parse(readFileSync(join(dir, 'settings.json'), 'utf8'));

    const binM1 = join(dir, 'pi-m1');
    writeFileSync(binM1, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"open","side":"long","notional":300,"stop":85,"reasoning":"m1 open"}\'\n');
    chmodSync(binM1, 0o755);
    await runBot(dbPath, { ...settings, provider: 'pi', piBin: binM1 }, { instrument: INSTRUMENT, granularity: 'M1', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:00:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'buy' } });

    const binM5 = join(dir, 'pi-m5');
    writeFileSync(binM5, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"open","side":"short","notional":300,"stop":90,"reasoning":"m5 open"}\'\n');
    chmodSync(binM5, 0o755);
    await runBot(dbPath, { ...settings, provider: 'pi', piBin: binM5 }, { instrument: INSTRUMENT, granularity: 'M5', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:05:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'sell' } });

    const dM1 = await (await fetch(base + `/api/chart?instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M1`)).json();
    assert.equal(dM1.botState.openPosition.side, 'long', 'M1 chart sees only its own long position');

    const dM5 = await (await fetch(base + `/api/chart?instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M5`)).json();
    assert.equal(dM5.botState.openPosition.side, 'short', 'M5 chart sees only its own short position, not M1\'s');
  });
});

test('GET /api/trades (#162): canonical timeline route, filters + limit clamp, mutations rejected', async () => {
  const { saveStrategy, activateStrategy } = await import('../scripts/strategies.mjs');
  const { runBot } = await import('../scripts/bot.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  await withServer(dir, async ({ base, dbPath }) => {
    const st = saveStrategy(dbPath, { name: 'trades-route-strat', prompt: 'A strategy prompt long enough to pass validation rules.' });
    activateStrategy(dbPath, st.id);
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true, strategyId: st.id, riskPct: 100 } } } }) });
    const bin = join(dir, 'pi-trades');
    writeFileSync(bin, '#!/bin/sh\ncat > /dev/null\necho \'{"action":"open","side":"long","notional":500,"stop":85,"reasoning":"trades route fixture"}\'\n');
    chmodSync(bin, 0o755);
    const settings = { ...JSON.parse(readFileSync(join(dir, 'settings.json'), 'utf8')), provider: 'pi', piBin: bin };
    await runBot(dbPath, settings, { instrument: INSTRUMENT, granularity: 'M5', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:00:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'buy' } });

    const all = await (await fetch(base + '/api/trades')).json();
    assert.equal(all.ok, true);
    assert.equal(all.trades.length, 1);
    const row = all.trades[0];
    assert.equal(row.state, 'open');
    assert.equal(row.combo, `${INSTRUMENT}|M5`);
    assert.equal(row.strategyName, 'trades-route-strat');

    const scoped = await (await fetch(base + `/api/trades?instrument=${encodeURIComponent(INSTRUMENT)}&granularity=M5&state=open`)).json();
    assert.equal(scoped.trades.length, 1);
    const excluded = await (await fetch(base + '/api/trades?instrument=SPX500/USD')).json();
    assert.equal(excluded.trades.length, 0);
    const closedOnly = await (await fetch(base + '/api/trades?state=closed')).json();
    assert.equal(closedOnly.trades.length, 0);

    const overLimit = await (await fetch(base + '/api/trades?limit=99999')).json();
    assert.equal(overLimit.trades.length <= 500, true, 'limit clamps to 500');

    for (const method of ['POST', 'PUT', 'DELETE']) {
      const resp = await fetch(base + '/api/trades', { method, body: '{}' });
      assert.ok([404, 405].includes(resp.status), method + ' has no mutation surface on /api/trades');
    }
  });
});

test('halt reset never half-applies: an invalid combined patch leaves the halt intact (#50 deep lens)', async () => {
  const { botConfig, openPosition, markToMarket, portfolioView } = await import('../scripts/portfolio.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // force a halt: tiny portfolio, catastrophic mark
    const cfg = botConfig({ bot: { riskPct: 100 } });
    openPosition(dbPath, cfg, { instrument: INSTRUMENT, side: 'long', notional: 90000, price: 87 });
    markToMarket(dbPath, cfg, { [INSTRUMENT]: 1 });
    assert.equal(portfolioView(dbPath, cfg).halted, true, 'halted precondition');
    // invalid patch alongside resetHalt → 400 AND the halt must survive
    const bad = await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { resetHalt: true, bots: { 'nope': { enabled: true } } } }) });
    assert.equal(bad.status, 400);
    assert.equal(portfolioView(dbPath, cfg).halted, true, 'invalid patch did not clear the halt');
    // clean reset works and is one-shot (flag never persisted)
    const ok = await (await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { resetHalt: true } }) })).json();
    assert.equal(ok.error, undefined);
    assert.equal(portfolioView(dbPath, cfg).halted, false, 'clean reset clears the halt');
    const stored = await (await fetch(base + '/api/settings')).json();
    assert.equal(stored.bot?.resetHalt, undefined, 'flag never persisted');
  });
});

test('per-bot allocationPct + leverage map validation and merge (#51)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { 'WTICO/USD|M5': { allocationPct: 150 } } } }) })).status, 400, 'allocation > 100 rejected');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { leverage: { 'WTICO/USD': '15' } } }) })).status, 400, 'string leverage rejected');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: '{"bot":{"leverage":{"__proto__":5}}}' })).status, 400, 'prototype-pollution keys rejected at validation (raw JSON — a JS literal would swallow the key)');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { leverage: { 'WTICO/USD ': 5 } } }) })).status, 400, 'trailing-space key rejected — exact-lookup keys must match the instrument rule');
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { leverage: { 'WTICO/USD': 15, 'XAG/USD': 5 }, bots: { 'WTICO/USD|M5': { enabled: true, allocationPct: 10 } } } }) });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { leverage: { 'XAG/USD': null } } }) });
    const got = await (await fetch(base + '/api/settings')).json();
    assert.deepEqual(got.bot.leverage, { 'WTICO/USD': 15 }, 'per-instrument leverage merge with null-delete');
    const bots = await (await fetch(base + '/api/bots')).json();
    const row = bots.bots.find((b) => b.combo === 'WTICO/USD|M5');
    assert.equal(row.allocationPct, 10);
    assert.equal(row.leverage, 15, 'effective leverage exposed per bot');
  });
});

test('settings: OPENAI_BASE_URL whitelisted + URL-validated; provider select is explicit-only (#42)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ OPENAI_BASE_URL: 'not a url' }) })).status, 400);
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ OPENAI_BASE_URL: 'ftp://x.example' }) })).status, 400, 'non-http(s) rejected');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ provider: 'auto' }) })).status, 400, 'invalid provider strings rejected — no auto reintroduction');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ OPENAI_BASE_URL: 'https://host.example?x=1' }) })).status, 400, 'query strings rejected');
    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ OPENAI_BASE_URL: 'https://user:pass@host.example' }) })).status, 400, 'embedded credentials rejected — the field is unmasked');
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ OPENAI_BASE_URL: 'http://localhost:9999' }) });
    const got = await (await fetch(base + '/api/settings')).json();
    assert.equal(got.OPENAI_BASE_URL, 'http://localhost:9999', 'stored unmasked (not a secret)');
    const html = await (await fetch(base + '/')).text();
    assert.ok(!html.includes('auto (use API keys)'), 'auto option gone — providers are explicit');
    // #99: OpenAI split into official + compatible options in the contextual panel
    assert.ok(html.includes('openai (official)'), 'official openai option present');
    assert.ok(html.includes('openai-compatible (base URL)'), 'openai-compatible option present');
  });
});

test('per-provider models map: round-trip, per-provider merge, validation, seed + migration (#99)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const post = (body) => fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify(body) });
    const get = async () => (await (await fetch(base + '/api/settings')).json());

    // validation: non-object, unknown provider key, non-string value → 400
    assert.equal((await post({ models: [1, 2] })).status, 400, 'array rejected');
    assert.equal((await post({ models: { bogus: 'x' } })).status, 400, 'unknown provider key rejected');
    assert.equal((await post({ models: { openai: 5 } })).status, 400, 'non-string model rejected');

    // bind two providers across two saves — per-provider merge keeps both
    assert.equal((await post({ provider: 'anthropic', models: { anthropic: 'claude-x' } })).status, 200);
    assert.equal((await post({ models: { 'openai-compatible': 'GLM-5' } })).status, 200);
    let s = await get();
    assert.equal(s.models.anthropic, 'claude-x', 'first binding survived the second save');
    assert.equal(s.models['openai-compatible'], 'GLM-5', 'second provider bound too');

    // a whitespace-only model id is a clear, not a broken configured value
    assert.equal((await post({ models: { anthropic: '   ' } })).status, 200);
    assert.equal((await get()).models.anthropic, undefined, 'whitespace-only model treated as a clear');
    // model ids are trimmed on store
    assert.equal((await post({ models: { anthropic: '  claude-y  ' } })).status, 200);
    assert.equal((await get()).models.anthropic, 'claude-y', 'model id trimmed on store');
    // empty string deletes one provider's binding, leaves the other
    assert.equal((await post({ models: { anthropic: '' } })).status, 200);
    s = await get();
    assert.equal(s.models.anthropic, undefined, 'anthropic binding deleted');
    assert.equal(s.models['openai-compatible'], 'GLM-5', 'other binding intact');

    // #99: openai-compatible with no base URL is rejected at write (would always
    // fail at request time). Validated on the merged state.
    assert.equal((await post({ provider: 'openai-compatible', OPENAI_BASE_URL: '' })).status, 400, 'compatible + blank base URL rejected');
    assert.equal((await post({ provider: 'openai-compatible', OPENAI_BASE_URL: 'http://makora' })).status, 200, 'compatible + base URL accepted');
    // a later partial patch clearing the base URL while compatible is active is also rejected
    assert.equal((await post({ OPENAI_BASE_URL: '' })).status, 400, 'clearing base URL under an active compatible provider rejected');
  });
});

test('maskedSettings seeds models[activeProvider] from flat model + migrates openai+base-url (#99)', async () => {
  const { maskedSettings } = await import('../scripts/signal-server.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 'settings.json');
  // pre-#99 live config: provider openai + a Makora base URL + flat GLM model, no models map
  writeFileSync(p, JSON.stringify({ provider: 'openai', OPENAI_BASE_URL: 'http://makora', model: 'zai-org/GLM-5' }));
  const m = maskedSettings(p);
  assert.equal(m.activeProvider, 'openai-compatible', 'openai+base-url migrates to openai-compatible on read');
  assert.equal(m.models['openai-compatible'], 'zai-org/GLM-5', 'flat model seeded under the resolved active provider');
});

test('legacy flat model is retired on first models write, so clearing a binding sticks (#99 r4)', async () => {
  const { writeSettings, maskedSettings, readSettings } = await import('../scripts/signal-server.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 'settings.json');
  // legacy config: anthropic active with a flat model, no models map
  writeFileSync(p, JSON.stringify({ provider: 'anthropic', model: 'claude-legacy' }));
  assert.equal(maskedSettings(p).models.anthropic, 'claude-legacy', 'seeded for display while pristine');
  // first save persists the models map (migrating the flat model) and retires flat `model`
  writeSettings(p, { provider: 'anthropic', models: { anthropic: 'claude-legacy' } });
  const raw = readSettings ? readSettings(p) : JSON.parse(readFileSync(p, 'utf8'));
  assert.equal(raw.model, undefined, 'flat model retired after first models write');
  // now clearing the binding actually sticks — no re-seed on read
  writeSettings(p, { provider: 'anthropic', models: { anthropic: '' } });
  const m = maskedSettings(p);
  assert.equal(m.models.anthropic, undefined, 'cleared binding stays cleared (not repopulated from a legacy flat model)');
});

test('models merge carries only allow-listed provider keys — junk/proto keys dropped (#99 review)', async () => {
  const { writeSettings, maskedSettings } = await import('../scripts/signal-server.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  const p = join(dir, 'settings.json');
  // pre-seed stored settings with a junk key alongside a real one
  writeFileSync(p, JSON.stringify({ models: { openai: 'old', bogusProvider: 'x' } }));
  writeSettings(p, { models: { anthropic: 'claude-x' } });
  const s = maskedSettings(p);
  assert.equal(s.models.anthropic, 'claude-x', 'valid new binding stored');
  assert.equal(s.models.openai, 'old', 'existing allow-listed binding preserved');
  assert.ok(!('bogusProvider' in s.models), 'non-provider junk key dropped by the merge');
});

test('info overlays (#57/#67): one explanation map covers the axis keys, toggle lives in the settings dialog', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const html = await (await fetch(base + '/')).text();
    const src = html.match(/const INFO = \{[\s\S]*?\n\};/);
    assert.ok(src, 'a single INFO explanation map is present');
    for (const key of ['adx', 'regime', 'impulse', 'vwap', 'rsi']) {
      assert.match(src[0], new RegExp('\\b' + key + ':'), key + ' has an INFO map entry');
    }
    assert.ok(!html.includes('id="infoBtn"'), 'no dedicated header ⓘ button (#67 — toggle moved into settings)');
    assert.ok(html.includes('for="f-infoToggle"') && html.includes('id="f-infoToggle"'), 'settings dialog renders the info-overlays label + checkbox markup, not just JS references');
    assert.ok(html.includes('data-info="'), 'at least one rendered element carries data-info');
    assert.match(html, /body\.info-on \[data-info\]:hover::before/, 'CSS-only tooltip rule on ::before — ::after belongs to the bot status dot (#67)');
    assert.ok(!/info-on \[data-info\]:hover::after/.test(html), 'no tooltip rule on ::after (would merge with the bot dot)');
    assert.match(html, /width: max-content/, 'tooltips lay out at natural width, not the trigger width (#67)');
  });
});

test('info toggle (#57): settings key round-trips like ind, invalid values rejected, /api/chart carries it', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    let d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.info, false, 'off by default');

    assert.equal((await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ info: 'yes' }) })).status, 400, 'non-boolean rejected');

    let res = await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ info: true }) });
    assert.equal(res.status, 200);
    assert.equal((await (await fetch(base + '/api/settings')).json()).info, true);
    d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.info, true, 'persisted globally, same pattern as ind');

    // null deletes the key, same convention as every other settings field
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ info: null }) });
    assert.equal((await (await fetch(base + '/api/settings')).json()).info, undefined);
    d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.info, false);
  });
});

test('bot decision annotation on /api/chart (#73): matched by combo + candle-window timing, absent when unconfigured', async () => {
  const { saveStrategy } = await import('../scripts/strategies.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath, sigTime }) => {
    const at = new Date(Date.parse(sigTime) + 6 * 60000).toISOString(); // within M5's 2x-candle grace window
    seedDecision(dbPath, { at, action: 'hold', reasoning: 'chop, staying flat until the next confirmed flip' });

    // no bot configured for this combo yet: silent even though a matching decision exists
    let d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.botDecision, undefined, 'unarmed combo: no botDecision');
    assert.equal(d.botDecisions, undefined, 'unarmed combo: no botDecisions map');

    const st = saveStrategy(dbPath, { name: 'bd-strat', prompt: 'A strategy prompt long enough to pass validation rules.' });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true, strategyId: st.id } } } }) });

    d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.botDecision.action, 'hold');
    assert.ok(d.botDecision.reasoning.startsWith('chop'));
    assert.equal(d.botDecisions[sigTime].action, 'hold', 'history map keyed by signal time');

    // a decision outside the candle-window grace never matches, even if it's the newest row
    const stale = new Date(Date.parse(sigTime) + 20 * 60000).toISOString();
    seedDecision(dbPath, { at: stale, action: 'open', reasoning: 'too late to attribute to this signal' });
    const d2 = await (await fetch(base + '/api/chart')).json();
    assert.equal(d2.botDecision.action, 'hold', 'the in-window decision still wins over an out-of-window one');
  });
});

test('bot decision INFO overlay entry present, verdict/history render the inline annotation (#73)', async () => {
  const { saveStrategy } = await import('../scripts/strategies.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath, sigTime }) => {
    const html = await (await fetch(base + '/')).text();
    const src = html.match(/const INFO = \{[\s\S]*?\n\};/);
    assert.ok(src, 'INFO map block extracted from the served page');
    assert.match(src[0], /botDecision:/, 'INFO map explains the inline bot decision annotation');
    assert.match(html, /botDecision\.reasoning/, 'verdict row renders the escaped bot annotation');
    assert.match(html, /class="botnote"/, 'bot note is its own dimmed line, not an inline fragment (#78)');
    assert.ok(!/reasoning\s*\.\s*slice\s*\(/.test(html), 'reasoning is no longer truncated at all (#78)');
    // #164: the signal word is strictly buy/sell — a hold decision no longer
    // recolours it grey. Instead a labelled two-lane display (gates:/bot:) plus
    // a relationship badge ("⚑ declined an alert" etc) carries that signal.
    assert.ok(!/overruled/.test(html), 'the .overruled recolouring is gone (#164)');
    assert.match(html, /gatesBotBadge/, 'a shared gates/bot relationship-badge function renders both the verdict row and history rows');
    assert.match(html, /⚑ declined an alert/, 'the amber "declined an alert" badge vocabulary is present');
    assert.match(html, /⚑ acted against gates/, 'the amber "acted against gates" badge vocabulary is present');
    assert.doesNotMatch(html, /✓ agreed/, 'agreement badge retired — agreement is the default, only exceptions are flagged (operator, 27/07)');
    assert.match(html, /botDecisions\[s\.time\]/, 'history rows look up the per-signal decision map');

    const at = new Date(Date.parse(sigTime) + 6 * 60000).toISOString();
    seedDecision(dbPath, { at, action: 'hold', reasoning: 'held' });
    const st = saveStrategy(dbPath, { name: 'bd-strat2', prompt: 'A strategy prompt long enough to pass validation rules.' });
    await fetch(base + '/api/settings', { method: 'POST', body: JSON.stringify({ bot: { bots: { [`${INSTRUMENT}|M5`]: { enabled: true, strategyId: st.id } } } }) });
    const d = await (await fetch(base + '/api/chart')).json();
    assert.equal(d.botDecision.action, 'hold', 'armed combo with a recorded decision carries botDecision');
  });
});

// --- MS_DEBUG_LLM (#93): local dev flag surfacing LLM provider/model/usage as headers/SSE events ---

async function withDebugLlm(value, fn) {
  const prev = process.env.MS_DEBUG_LLM;
  if (value == null) delete process.env.MS_DEBUG_LLM; else process.env.MS_DEBUG_LLM = value;
  try { await fn(); } finally {
    if (prev == null) delete process.env.MS_DEBUG_LLM; else process.env.MS_DEBUG_LLM = prev;
  }
}

test('MS_DEBUG_LLM unset: /api/recheck carries NO X-LLM-* headers (byte-identical off-behavior)', async () => {
  await withDebugLlm(null, async () => {
    const dir = mkdtempSync(join(tmpdir(), 'ss-'));
    await withServer(dir, async ({ base, settingsPath }) => {
      const piBin = join(dir, 'pi');
      writeFileSync(piBin, '#!/bin/sh\necho \'{"verdict": "valid", "reason": "holds"}\'\n');
      chmodSync(piBin, 0o755);
      writeFileSync(settingsPath, JSON.stringify({ provider: 'pi', piBin }));
      const res = await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }) });
      assert.equal(res.status, 200);
      for (const h of ['x-llm-provider', 'x-llm-model', 'x-llm-usage-input', 'x-llm-usage-output']) {
        assert.equal(res.headers.get(h), null, `${h} absent when MS_DEBUG_LLM is unset`);
      }
    });
  });
});

test('MS_DEBUG_LLM=1: /api/recheck (fake openai-compatible provider) carries the four X-LLM-* headers, never the API key', async () => {
  await withDebugLlm('1', async () => {
    const { createServer } = await import('node:http');
    const srv = createServer((req, res) => {
      res.setHeader('content-type', 'application/json');
      res.end(JSON.stringify({ choices: [{ message: { content: JSON.stringify({ verdict: 'valid', reason: 'still holds' }) } }], usage: { prompt_tokens: 210, completion_tokens: 18 } }));
    });
    await new Promise((r) => srv.listen(0, '127.0.0.1', r));
    const base2 = `http://127.0.0.1:${srv.address().port}`;
    const secretKey = 'sk-super-secret-test-key';
    try {
      const dir = mkdtempSync(join(tmpdir(), 'ss-'));
      await withServer(dir, async ({ base, settingsPath }) => {
        writeFileSync(settingsPath, JSON.stringify({ provider: 'openai', OPENAI_API_KEY: secretKey, OPENAI_BASE_URL: base2, model: 'gpt-recheck-test' }));
        const res = await fetch(base + '/api/recheck', { method: 'POST', body: JSON.stringify({ instrument: INSTRUMENT, granularity: 'M5' }) });
        assert.equal(res.status, 200);
        assert.equal(res.headers.get('x-llm-provider'), 'openai-compatible', '#99: openai+base-url resolves to openai-compatible in the debug header');
        assert.equal(res.headers.get('x-llm-model'), 'gpt-recheck-test');
        assert.equal(res.headers.get('x-llm-usage-input'), '210');
        assert.equal(res.headers.get('x-llm-usage-output'), '18');
        for (const [name, value] of res.headers.entries()) {
          assert.ok(!value.includes(secretKey), `header ${name} must never leak the API key`);
        }
      });
    } finally { await new Promise((r) => srv.close(r)); }
  });
});

test('MS_DEBUG_LLM=1: chat SSE carries X-LLM-Provider/Model headers up front + a trailing usage event (fake pi: usage null, never faked)', async () => {
  await withDebugLlm('1', async () => {
    const dir = mkdtempSync(join(tmpdir(), 'ss-'));
    await withServer(dir, async ({ base, settingsPath }) => {
      const piBin = join(dir, 'pi');
      writeFileSync(piBin, '#!/bin/sh\necho "chat reply"\n');
      chmodSync(piBin, 0o755);
      writeFileSync(settingsPath, JSON.stringify({ notesFile: join(dir, 'notes.md'), provider: 'pi', piBin, model: 'pi-chat-test' }));
      const res = await fetch(base + '/api/chat', { method: 'POST', body: JSON.stringify({ message: 'debug flag check', instrument: INSTRUMENT, granularity: 'M5' }) });
      assert.equal(res.status, 200);
      assert.equal(res.headers.get('x-llm-provider'), 'pi');
      assert.equal(res.headers.get('x-llm-model'), 'pi-chat-test');
      for (const [name, value] of res.headers.entries()) {
        assert.ok(!value.includes(piBin), `header ${name} must never leak local paths/secrets`);
      }
      const events = sseEvents(await res.text());
      const usage = events.find((e) => e.type === 'usage');
      assert.ok(usage, 'trailing usage SSE event present');
      assert.equal(usage.provider, 'pi');
      assert.equal(usage.model, 'pi-chat-test');
      assert.equal(usage.inputTokens, null, 'pi has no structured usage — null, never faked');
      assert.equal(usage.outputTokens, null);
    });
  });
});

test('chat md(): renders http(s) markdown links, rejects non-http schemes (#113)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    // link rule present, http(s)-gated, opens safely
    // Assert the key properties independently (robust to formatting changes):
    assert.ok(page.includes('https?:\\/\\/'), 'md() link rule is http(s)-gated');
    assert.ok(page.includes('rel="noopener noreferrer"'), 'md() links open safely (rel=noopener)');
    assert.ok(page.includes('target="_blank"'), 'md() links open in a new tab');
  });
});

test('NewsAPI.ai modes: dropped primary; client uses NEWSAPI_AI_MODE_VALUES, not a server import (#128)', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    // the client mode list is a client-side const (browser can't import the server one)
    assert.ok(/const\s+NEWSAPI_AI_MODE_VALUES\s*=\s*\[\s*'auto'\s*,\s*'shadow'\s*,\s*'off'\s*\]/.test(page), 'client-side modes const present');
    // the client code must NOT *use* the server-only NEWSAPI_AI_MODES (dot OR
    // bracket access would ReferenceError in the browser); a mention in a comment is fine
    assert.ok(!/NEWSAPI_AI_MODES\s*[.[]/.test(page), 'no server-only NEWSAPI_AI_MODES.<...> / [<...>] leaked into the page');
    // primary is gone from the mode UI
    assert.ok(!/NEWSAPI_AI_MODE'.*primary/.test(page), 'primary mode dropped from the select');
  });
  const { NEWSAPI_AI_MODES } = await import('../skills/market-sentinel/scripts/lib/newsapi-ai-source.mjs');
  assert.deepEqual(NEWSAPI_AI_MODES, ['auto', 'shadow', 'off'], 'server/skill modes list has no primary');
});

test('provider footnotes (#116, default flipped ON by #171): toggle round-trips, appends chat rule unless explicitly off, ships in News tab', async () => {
  // chatSystemFor: base prompt with no footnote rule vs. the on variant
  const base = chatSystemFor({ sentinelSourceFootnotes: '0' });
  const on = chatSystemFor({ sentinelSourceFootnotes: '1' });
  assert.ok(on.length > base.length && /provider/i.test(on.slice(base.length)), 'on ⇒ provider footnote rule appended');
  // #171: an untouched setting (never saved) now defaults ON, not off
  assert.equal(chatSystemFor({}), on, 'default (unset) ⇒ on');
  assert.equal(chatSystemFor({ sentinelSourceFootnotes: '0' }), base, '"0" ⇒ explicit off');
  assert.equal(chatSystemFor({ sentinelSourceFootnotes: '' }), base, '"" is still off (only an entirely UNSET key gets the new default)');

  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base: b }) => {
    let res = await fetch(b + '/api/settings', { method: 'POST', body: JSON.stringify({ sentinelSourceFootnotes: '0' }) });
    assert.equal(res.status, 200, 'accepted (whitelisted key)');
    assert.equal((await (await fetch(b + '/api/settings')).json()).sentinelSourceFootnotes, '0', 'explicit off persists (not the deletable "" sentinel)');
    await fetch(b + '/api/settings', { method: 'POST', body: JSON.stringify({ sentinelSourceFootnotes: '' }) });
    assert.equal((await (await fetch(b + '/api/settings')).json()).sentinelSourceFootnotes, undefined, 'empty deletes it, reverting to the new default (on)');
    // the toggle ships as a field in the settings modal
    assert.ok((await (await fetch(b + '/')).text()).includes('sentinelSourceFootnotes'), 'rendered as a settings field');
  });
});

test('chartData: an explicit kind pins the deep-linked signal on a same-bar flip+impulse collision; without it the flip wins', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'srv-kindlink-'));
  const dbPath = join(dir, 'db.sqlite');
  const gran = 'M5';
  const now = Date.now() - (Date.now() % 300000);
  const rows = Array.from({ length: 30 }, (_, i) => ({
    time: new Date(now - (29 - i) * 300000).toISOString(),
    open: 100, high: 100.5, low: 99.5, close: 100, volume: 10, complete: true,
  }));
  storeCandles(dbPath, 'K/T', gran, rows);
  const barTime = rows[10].time;
  recordSignal(dbPath, 'K/T', gran, { time: barTime, signal: 'buy', price: 100 }, null);
  recordSignal(dbPath, 'K/T', gran, { time: barTime, signal: 'sell', price: 100 }, null, 'volume-impulse');
  const pinned = await chartData(dbPath, 'K/T', { t: barTime, kind: 'volume-impulse', granularity: gran, fetcher: null });
  assert.equal(pinned.signal.kind, 'volume-impulse');
  const dflt = await chartData(dbPath, 'K/T', { t: barTime, granularity: gran, fetcher: null });
  assert.equal(dflt.signal.kind, 'supertrend-flip');
});

test('detectHistoricalImpulses: finds spaced impulse events over a window, honoring the cooldown', async () => {
  const { detectHistoricalImpulses } = await import('../scripts/supertrend.mjs');
  const period = 20;
  const bar = (i, vol) => ({
    time: new Date(Date.parse('2026-07-28T00:00:00Z') + i * 60000).toISOString(),
    open: 100, high: 100.6, low: 99.8, close: 100.4, volume: vol,
  });
  // baseline 10-vol bars with two qualifying pairs 15 bars apart (cooldown 10)
  const vols = Array(60).fill(10);
  vols[25] = 30; vols[26] = 30; // pair 1
  vols[40] = 30; vols[41] = 30; // pair 2
  const candles = vols.map((v, i) => bar(i, v));
  const events = detectHistoricalImpulses(candles, { mult: 2, period, cooldownBars: 10 });
  assert.equal(events.length, 2, JSON.stringify(events));
  assert.equal(events[0].time, candles[26].time);
  assert.equal(events[1].time, candles[41].time);
  assert.equal(events[0].direction, 'up');
  // within-cooldown second pair collapses to one event
  const tight = Array(60).fill(10); tight[25] = 30; tight[26] = 30; tight[30] = 30; tight[31] = 30;
  const one = detectHistoricalImpulses(tight.map((v, i) => bar(i, v)), { mult: 2, period, cooldownBars: 10 });
  assert.equal(one.length, 1);
});

test('viewing a combo lazily backfills historical volume impulses with kind + backfill verdict', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base, dbPath }) => {
    // Flat closes: no supertrend flip fires, only the volume impulse pair.
    const start = Date.now() - 60 * 900000;
    const rows = Array.from({ length: 40 }, (_, i) => ({
      time: new Date(start + i * 900000).toISOString(),
      open: 50, high: 50.6, low: 49.9, close: 50.4,
      volume: i === 25 || i === 26 ? 40 : 10, complete: true,
    }));
    storeCandles(dbPath, INSTRUMENT, 'M15', rows);
    let d = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    for (let i = 0; i < 20 && !d.signals.some((s) => s.kind === 'volume-impulse'); i++) {
      await new Promise((r) => setTimeout(r, 25));
      d = await (await fetch(`${base}/api/chart?granularity=M15`)).json();
    }
    const imp = d.signals.find((s) => s.kind === 'volume-impulse');
    assert.ok(imp, 'impulse backfilled into signal history');
    assert.equal(imp.verdict, 'backfill');
    assert.equal(imp.time, rows[26].time, 'second bar of the qualifying pair');
    assert.equal(imp.signal, 'buy');
    assert.equal(imp.notified, 0);
  });
});

// The served page hand-mirrors the server's mode list because browser code cannot
// import a server module. Nothing else keeps the two honest, so pin them against
// each other: a mode added on one side and forgotten on the other would render a
// select whose options the server rejects (or hide one it accepts).
test('GNews modes: the served page\'s client-side list matches the server\'s GNEWS_MODES exactly', async () => {
  const { GNEWS_MODES } = await import('../skills/market-sentinel/scripts/lib/gnews-source.mjs');
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const page = await (await fetch(base + '/')).text();
    const m = /const\s+GNEWS_MODE_VALUES\s*=\s*\[([^\]]*)\]/.exec(page);
    assert.ok(m, 'the page ships a client-side GNEWS_MODE_VALUES const');
    const clientModes = m[1].split(',').map((t) => t.trim().replace(/^'|'$/g, '')).filter(Boolean);
    assert.deepEqual(clientModes, GNEWS_MODES, 'client select options match the server mode list');
    // and the server-only symbol must never be dereferenced in browser code
    assert.ok(!/GNEWS_MODES\s*[.[]/.test(page), 'no server-only GNEWS_MODES.<...> leaked into the page');
  });
});

test('decision-context serves the standing rules and cached news read-only, and rejects a bad instrument', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const ok = await (await fetch(`${base}/api/decision-context?instrument=WTICO/USD`)).json();
    assert.equal(ok.ok, true);
    assert.equal(ok.instrument, 'WTICO/USD');
    assert.equal(ok.traderMemories, undefined, 'no rules saved: block omitted');
    const bad = await fetch(`${base}/api/decision-context?instrument=${encodeURIComponent('x;rm -rf')}`);
    assert.equal(bad.status, 400);
    const post = await fetch(`${base}/api/decision-context`, { method: 'POST', body: '{}' });
    assert.notEqual(post.status, 200, 'read-only route');
  });
});

test('decision-context news=fresh reads the cache and never calls a news provider', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'ss-'));
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ NEWSAPI_AI_KEY: 'nai-test', NEWSAPI_AI_MODE: 'auto' }));
  const real = globalThis.fetch;
  const external = [];
  globalThis.fetch = (u, o) => {
    if (String(u).startsWith('http://127.0.0.1')) return real(u, o);
    external.push(String(u));
    return Promise.reject(new Error('offline'));
  };
  try {
    await withServer(dir, async ({ base }) => {
      const res = await (await real(`${base}/api/decision-context?instrument=WTICO/USD&news=fresh`)).json();
      assert.equal(res.ok, true);
    });
  } finally {
    globalThis.fetch = real;
  }
  assert.deepEqual(external, [], 'a GET spends no paid-provider budget');
});

test('indicators endpoint serves the strategy-prompt numbers read-only and rejects bad input', async () => {
  await withServer(mkdtempSync(join(tmpdir(), 'ss-')), async ({ base }) => {
    const r = await (await fetch(`${base}/api/indicators?instrument=WTICO/USD&granularity=M5`)).json();
    assert.equal(r.ok, true);
    if (r.indicators) { // the fixture may hold too little history; when it does not, the shape must hold
      assert.equal(typeof r.indicators.atr14, 'number');
      assert.ok('extremes' in r.indicators && 'bollinger' in r.indicators);
    }
    assert.equal((await fetch(`${base}/api/indicators?instrument=${encodeURIComponent('a b')}`)).status, 400);
    assert.equal((await fetch(`${base}/api/indicators?granularity=x`)).status, 400);
    assert.notEqual((await fetch(`${base}/api/indicators`, { method: 'POST', body: '{}' })).status, 200);
  });
});

// Starts the CLI as launchd does: in a working directory with data/, with no path flags.
async function withEngineProcess(cwd, fn) {
  const { MS_CONTROL_PLANE_URL, MS_INGEST_TOKEN, ...env } = process.env;
  const child = spawn(process.execPath, [fileURLToPath(new URL('../scripts/signal-server.mjs', import.meta.url)), '--port', '0'], {
    cwd, env: { ...env, HOME: cwd, MS_NO_NOTIFY: '1' }, stdio: ['ignore', 'pipe', 'pipe'],
    timeout: 50000, // below the 60 s of the tests, so a hung engine still gets killed
  });
  const exited = new Promise((r) => child.once('exit', r));
  try {
    let out = '';
    const base = await new Promise((r, reject) => {
      child.stdout.on('data', (b) => { out += b; const m = out.match(/listening on (http:\S+)\n/); if (m) r(m[1]); });
      child.stderr.on('data', (b) => { out += b; });
      exited.then(() => reject(new Error(`engine exited early: ${out}`)));
    });
    return await fn(base);
  } finally {
    child.kill();
    await exited;
  }
}

test('the engine process refuses every settings, strategy and memory write, also after a restart', { timeout: 60000 }, async () => {
  const { activateStrategy, saveStrategy } = await import('../scripts/strategies.mjs');
  const { saveMemory } = await import('../scripts/memories.mjs');
  const { botConfig, openPosition, markToMarket, portfolioView } = await import('../scripts/portfolio.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-ro-'));
  mkdirSync(join(dir, 'data'));
  const dbPath = join(dir, 'data', 'candles.db');
  const settingsPath = join(dir, 'data', 'settings.json');
  const prompt = 'Follow the flip with a stop beyond the line, hold when unclear.';
  const active = saveStrategy(dbPath, { name: 'kept', prompt });
  activateStrategy(dbPath, active.id);
  const draft = saveStrategy(dbPath, { name: 'kept', prompt: `${prompt} Second version.` });
  const memory = saveMemory(dbPath, { content: 'Kept rule.', weight: 4, source: 'manual' });
  const cfg = botConfig({ bot: { riskPct: 100 } });
  openPosition(dbPath, cfg, { instrument: INSTRUMENT, side: 'long', notional: 90000, price: 87 });
  markToMarket(dbPath, cfg, { [INSTRUMENT]: 1 });

  // a CLI that calls both save tools, then answers with the prompt it was given
  const seen = join(dir, 'seen.txt');
  const bin = join(dir, 'claude');
  const calls = [['save_strategy', { name: 'chat-draft', prompt }], ['save_memory', { content: 'Chat rule.' }]].map(([name, input]) => `TOOL_CALL ${JSON.stringify({ name, input })}`).join('\n');
  writeFileSync(join(dir, 'calls.json'), `${JSON.stringify({ type: 'result', is_error: false, result: calls })}\n`);
  writeFileSync(join(dir, 'answer.json'), `${JSON.stringify({ type: 'result', is_error: false, result: 'answered' })}\n`);
  writeFileSync(bin, `#!/bin/sh\nprintf '%s\\n' "$@" >> '${seen}'\ncase "$*" in *"[tool result]"*) cat '${dir}/answer.json';; *) cat '${dir}/calls.json';; esac\n`);
  chmodSync(bin, 0o755);
  writeFileSync(settingsPath, JSON.stringify({ provider: 'claude-code', claudeBin: bin, notesFile: join(dir, 'notes.md'), keepFresh: false, watchers: 'WTICO/USD|M5' }));

  const stores = () => ({
    file: readFileSync(settingsPath, 'utf8'),
    ...withDb(dbPath, (db) => ({ strategies: db.prepare('SELECT * FROM strategies ORDER BY id').all(), memories: db.prepare('SELECT * FROM memories ORDER BY id').all() })),
  });
  const before = stores();
  const writes = [
    ['/api/settings', { watchers: '' }],
    ['/api/settings', { bot: { resetHalt: true } }],
    ['/api/strategies', { name: 'direct', prompt }],
    ['/api/strategies/activate', { id: draft.id }],
    ['/api/memories', { action: 'save', content: 'Direct rule.' }],
    ['/api/memories', { action: 'edit', id: memory.id, content: 'Changed.' }],
    ['/api/memories', { action: 'reweight', id: memory.id, weight: 1 }],
    ['/api/memories', { action: 'archive', id: memory.id }],
  ];
  const strategiesRefusal = 'Not saved. This dashboard no longer changes strategies. Change them in the Market Signals console.';
  const memoriesRefusal = 'Not saved. This dashboard no longer changes memories. To add one, ask the chat of the Market Signals console and confirm its proposal. To edit, reweight or archive one, use POST /api/v1/memories of the platform api.';
  const refusals = {
    '/api/settings': 'Not saved. This dashboard no longer changes settings. An edit by hand in data/settings.json changes only this engine. The Market Signals console changes the settings of the Go platform.',
    '/api/strategies': strategiesRefusal,
    '/api/strategies/activate': strategiesRefusal,
    '/api/memories': memoriesRefusal,
  };
  for (let start = 0; start < 2; start++) {
    await withEngineProcess(dir, async (base) => {
      const post = (path, body, headers) => fetch(base + path, { method: 'POST', body: JSON.stringify(body), headers });
      for (const [path, body] of writes) {
        const res = await post(path, body);
        assert.equal(res.status, 409, `${path} ${JSON.stringify(body)}`);
        assert.deepEqual(await res.json(), { ok: false, error: refusals[path] }, `${path} names its own store only`);
      }
      assert.equal((await post('/api/settings', { info: true }, { origin: 'https://evil.example' })).status, 403, 'the origin guard still runs first');
      assert.equal((await (await fetch(`${base}/api/settings`)).json()).watchers, 'WTICO/USD|M5', 'reads still work');
      assert.equal((await (await fetch(`${base}/api/strategies`)).json()).activeId, active.id);

      const ev = sseEvents(await (await post('/api/chat', { message: 'save both', instrument: INSTRUMENT, granularity: 'M5' })).text());
      assert.deepEqual(ev.filter((e) => e.type === 'tool' && e.state === 'done').map((e) => e.name), ['save_strategy', 'save_memory'], 'both calls reached the dispatch');
      assert.equal(ev.find((e) => e.type === 'done')?.reply, 'answered');
      const { gates } = await (await fetch(`${base}/api/gate-prompts`)).json();
      assert.ok(!gates.chat.toolset.includes('save_strategy') && !gates.chat.toolset.includes('save_memory'), 'the listed chat toolset matches the offered one');
      assert.ok(gates.chat.toolset.includes('save_gate_prompt'), 'gate prompts are no part of the refusal');
    });
    assert.deepEqual(stores(), before);
  }
  const prompts = readFileSync(seen, 'utf8');
  assert.match(prompts, /- save_gate_prompt:/, 'the offered tools were captured');
  assert.doesNotMatch(prompts, /- save_(strategy|memory):/, 'neither tool is offered');
  const toolRefusals = [strategiesRefusal, memoriesRefusal];
  assert.deepEqual([...prompts.matchAll(/\[tool result\]\nerror: (Not saved\..*)/g)].map((m) => m[1]), [...toolRefusals, ...toolRefusals], 'each call got the refusal of its store as its result');
  assert.equal(portfolioView(dbPath, cfg).halted, true, 'the refused halt reset changed nothing');
});

test('an empty strategy table stays empty: no seed from the engine process or the bot cycle', { timeout: 60000 }, async () => {
  const { listStrategies } = await import('../scripts/strategies.mjs');
  const { runBot } = await import('../scripts/bot.mjs');
  const dir = mkdtempSync(join(tmpdir(), 'ss-seed-'));
  mkdirSync(join(dir, 'data'));
  const dbPath = join(dir, 'data', 'candles.db');
  await withEngineProcess(dir, async (base) => {
    assert.deepEqual(await (await fetch(`${base}/api/strategies`)).json(), { ok: true, strategies: [], activeId: null });
  });
  assert.equal(existsSync(join(dir, 'data', 'settings.json')), false, 'a start writes no settings file');
  const r = await runBot(dbPath, { bot: { enabled: true } }, { instrument: INSTRUMENT, granularity: 'M5', candle: { open: 87, high: 87.1, low: 86.9, close: 87, time: '2026-07-23T08:00:00Z' }, quote: { last: 87 }, freshFlip: { signal: 'buy' } });
  assert.equal(r.skipped, 'no strategy assigned to this bot');
  assert.deepEqual(listStrategies(dbPath, { includeArchived: true }), []);
});

test('the save tools run for the copilot chat only: a bot call to an unlisted tool is refused', async () => {
  const { execChatTool } = await import('../scripts/signal-server.mjs');
  const { listStrategies } = await import('../scripts/strategies.mjs');
  const { listMemories } = await import('../scripts/memories.mjs');
  const dbPath = join(mkdtempSync(join(tmpdir(), 'ss-')), 'db.sqlite');
  // the context that the bot cycle passes: no caller
  assert.throws(() => execChatTool('save_strategy', { name: 'bot-draft', prompt: 'Long enough prompt for a valid draft.' }, { dbPath, settings: {} }), /copilot chat only/);
  assert.throws(() => execChatTool('save_memory', { content: 'Bot rule.' }, { dbPath, settings: {} }), /copilot chat only/);
  assert.deepEqual([listStrategies(dbPath), listMemories(dbPath)], [[], []]);
});
