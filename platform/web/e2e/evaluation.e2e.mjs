// With the local console running, use E2E_BASE_URL as for smoke.e2e.mjs.
import assert from 'node:assert/strict';
import { chromium } from 'playwright';
import report from './fixtures/evaluation.json' with { type: 'json' };

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
try {
  for (const width of [1440, 390]) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    let response;
    const methods = [];
    await page.route('**/api/v1/evaluation', route => {
      methods.push(route.request().method());
      return route.fulfill(response);
    });
    const show = async (json, status = 200) => {
      methods.length = 0;
      response = { json, status, headers: { 'X-MS-Contract': '1' } };
      await page.goto((process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000') + '/evaluation');
      await page.locator('main h2, main [role=alert]').first().waitFor();
      assert.deepEqual(methods, ['GET']);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      return page.locator('main').innerText();
    };
    const full = await show(report);
    assert.deepEqual(await page.locator('main h2').allTextContents(),
      ['Scoreboard', 'Baselines', 'Gate disagreement', 'Axis expectancy', 'Decision audit']);
    for (const value of ['Stale candles', 'Unattributed', '∞', '0%', '—', '-1.5%', '2 of 10', '0.1234%', 'Trend', 'v3', 'open long', 'Confirmed breakout']) {
      assert.ok(full.includes(value), value);
    }
    assert.equal(full.match(/Confirmed breakout/g)?.length, 1);
    const proposals = await show({ ...report, scoreboard: [], stale: false, gateDisagreement: null,
      audit: [{ ...report.audit[0], reason: 'Journal note' }] });
    assert.match(proposals, /Journal note/);
    assert.match(proposals, /Fresh candles/);
    assert.match(proposals, /No recorded trades/);
    assert.match(proposals, /Confirmed breakout/);
    assert.match(proposals, /Insufficient history/);
    const empty = await show({ ok: true, stale: null, scoreboard: [], audit: [], baselines: null, gateDisagreement: null, axisExpectancy: null });
    assert.match(empty, /Candle freshness unavailable/);
    assert.match(empty, /No journal entries/);
    for (const status of [200, 500]) {
      const error = await show({ error: 'private' }, status);
      if (status === 200) {
        assert.match(error, /answered \/evaluation/);
        assert.match(error, /Rebuild and restart the console and the api from one commit\./);
      } else {
        assert.match(error, /Evaluation unavailable/);
      }
      assert.doesNotMatch(error, /No recorded trades|private/);
    }

    // Strategies page: the scorecard of the selected strategy and the type of each version.
    const version = (n, kind) => ({ version: n, kind, prompt: `rules ${n}`, active: n === 2, createdBy: 'console', createdAt: '2026-01-02T03:00:00Z' });
    await page.route(/\/api\/v1\/strategies(\/|$)/, route => route.fulfill({ json: route.request().url().endsWith('/strategies')
      ? { strategies: ['Trend', 'Fresh'].map(name => ({ name, activeVersion: 2, versions: 2, agents: 1, updatedAt: '2026-01-02T03:00:00Z', archived: false })) }
      : { versions: [version(2, 'spec'), version(1, 'prompt-only')], scopes: [] } }));
    const openStrategies = async (json, status = 200) => {
      methods.length = 0;
      response = { json, status, headers: { 'X-MS-Contract': '1' } };
      await page.goto((process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000') + '/strategies');
    };
    const card = title => page.locator('section.card').filter({ has: page.getByRole('heading', { name: title, exact: true }) });
    const cells = title => card(title).locator('tbody tr').evaluateAll(rows => rows.map(r => [...r.cells].map(c => c.innerText)));
    const row = (strategyDbVersion, trades, days, meanR) =>
      ({ ...report.scoreboard[0], strategyName: 'Trend', strategyDbVersion, trades, days, meanR });
    await openStrategies({ ...report, scoreboard: [report.scoreboard[0], row(1, 3, 2, -0.256), row(2, 1, 1, null)] });
    await card('Paper scorecard').getByRole('table').waitFor();
    assert.deepEqual(await cells('Paper scorecard'), [['v2', '1', '1', '—'], ['v1', '3', '2', '-0.26']]);
    assert.deepEqual(await card('Versions').locator('td .pill:last-child').allInnerTexts(), ['spec', 'prompt-only']);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.E2E_OUT) await page.screenshot({ path: `${process.env.E2E_OUT}/strategies-${width}.png`, fullPage: true });
    await page.getByRole('button', { name: /^Fresh/ }).click();
    await card('Paper scorecard').getByText('The Go paper bot has closed no trade with this strategy.').waitFor();
    assert.deepEqual(methods, ['GET']); // one response holds the rows of all strategies
    await openStrategies({ error: 'private' }, 500);
    await card('Paper scorecard').getByRole('alert').getByText('Scorecard unavailable.').waitFor();
    assert.equal((await cells('Versions')).length, 2);
    assert.ok(await page.getByLabel('Strategy prompt').isEditable());
    await page.close();
  }
} finally {
  await browser.close();
}
