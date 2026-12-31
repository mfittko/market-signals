// Swing trade lines on the Desk of the built console. The browser answers GET /swing-trades from a stub per case,
// because an open trade needs days of journal and the daily feed. One case also stubs an empty GET /desk, because the
// api fills an empty database when it starts. Every other request reaches the isolated Go API.
//   E2E_BASE_URL  console origin (default http://127.0.0.1:13000)
//   E2E_OUT       one screenshot per failing case; nothing there is deleted
// Exits non-zero on any failure. A missing browser is a failure, never a skip.
import assert from 'node:assert/strict';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { webkit } from 'playwright';

const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const headers = { 'X-MS-Contract': '1' };
const answer = (trades, error = null) => ({ headers, json: { ok: true, trades, error } });
// Monday 2025-12-01 17:00 New York is 23:00 in Berlin, the time zone of the page below
const de30 = { instrument: 'DE30/EUR', entryTime: '2025-12-01T22:00:00Z', entryPrice: 24000, price: 24144 };
const CASES = {
  open: {
    stub: answer([de30, { ...de30, instrument: 'UK100/GBP', price: 23520 }, { ...de30, instrument: 'JP225/USD', price: 23999 }]),
    lines: ['Swing: DE30 long since Mon 1 Dec, +0.6%', 'Swing: UK100 long since Mon 1 Dec, −2.0%', 'Swing: JP225 long since Mon 1 Dec, +0.0%'],
  },
  unread: {
    stub: answer([{ ...de30, entryPrice: null, price: null }]),
    lines: ['Swing: DE30 long since Mon 1 Dec, price unavailable'],
  },
  none: { stub: answer([]), lines: [] },
  noInstruments: { stub: answer([]), lines: [], desk: { headers, json: { instruments: [], realized: 0, trades: 0, wins: 0 } } },
  journal: { stub: answer([], 'Swing trades unavailable: the journal failed.'), lines: [], alert: 'Swing trades unavailable: the journal failed.' },
  refused: { stub: { status: 500, json: { error: 'raw cause' } }, lines: [], alert: 'Swing trades unavailable: the console cannot load them.' },
  malformed: { stub: { headers, json: { ok: true } }, lines: [], alert: 'Swing trades unavailable: the console cannot load them.' },
  nullRow: { stub: answer([de30, null]), lines: [], alert: 'Swing trades unavailable: the console cannot load them.' },
  unnamedRow: { stub: answer([de30, { ...de30, instrument: 7 }]), lines: [], alert: 'Swing trades unavailable: the console cannot load them.' },
  noStart: { stub: answer([{ ...de30, entryTime: undefined }]), lines: [], alert: 'Swing trades unavailable: the console cannot load them.' },
};

mkdirSync(OUT, { recursive: true });
const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
for (const width of [1440, 390]) {
  for (const [name, c] of Object.entries(CASES)) {
    const page = await browser.newPage({ baseURL: BASE, timezoneId: 'Europe/Berlin', viewport: { width, height: 844 } });
    try {
      const crashes = [];
      page.on('pageerror', (e) => crashes.push(e.message));
      await page.route('**/api/v1/swing-trades', (route) => route.fulfill(c.stub));
      if (c.desk) await page.route('**/api/v1/desk', (route) => route.fulfill(c.desk));
      const read = page.waitForResponse('**/api/v1/swing-trades');
      await page.goto('/', { waitUntil: 'load' });
      await read;
      // the market filter stays in place in every case
      await page.getByRole('group', { name: 'Market', exact: true }).waitFor({ timeout: 15000 });
      const section = page.getByRole('region', { name: 'Swing trades' });
      if (c.lines.length) await section.waitFor({ timeout: 15000 });
      else if (c.alert) await page.locator('main').getByText(c.alert).waitFor({ timeout: 15000 });
      else await page.waitForTimeout(300); // an unexpected line would render by now
      assert.equal(await section.count(), c.lines.length ? 1 : 0, 'swing sections');
      if (c.lines.length) assert.deepEqual((await section.innerText()).split('\n'), c.lines);
      assert.equal(await page.getByText('Swing', { exact: false }).count() > 0, c.lines.length > 0 || !!c.alert, 'any swing text');
      assert.deepEqual(await page.locator('main [role="alert"]').allInnerTexts(), c.alert ? [c.alert] : []);
      if (c.desk) assert.equal(await page.locator('main .empty').innerText(), 'No instruments yet. The api adds them when it starts. Read the api log, then restart the api.');
      if (name === 'open') {
        assert.match(await section.getByText('+0.6%').getAttribute('title'), /before costs/);
        // a change that rounds to zero has neither the gain nor the loss colour
        const classes = await section.locator('.num').evaluateAll((els) => els.map((e) => e.className.trim()));
        assert.deepEqual(classes, ['num good-t', 'num bad-t', 'num']);
      }
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'the page scrolls sideways');
      assert.deepEqual(crashes, []);
      console.log(`ok swing ${name} ${width}`);
    } catch (e) {
      failed++;
      console.error(`FAIL swing ${name} ${width}: ${e.message}`);
      await page.screenshot({ path: join(OUT, `swing-${name}-${width}.png`) }).catch(() => {});
    }
    await page.close();
  }
}
await browser.close();
process.exit(failed ? 1 : 0);
