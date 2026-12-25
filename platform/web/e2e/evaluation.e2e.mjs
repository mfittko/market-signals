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
    await page.route(/\/api\/v1\/evaluation(\?|$)/, route => {
      methods.push(route.request().method());
      return route.fulfill(response);
    });
    await page.route('**/api/v1/settings', route => route.fulfill({ json: { revision: 1, settings: { bot: { bots: { 'WTICO/USD|M5': { enabled: true } } } } } }));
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
      ['Scoreboard', 'Baselines', 'Bot decisions', 'Bot against alert filter', 'Result by market condition']);
    for (const value of ['Stale candles', 'Unattributed', '∞', '0%', '—', '-1.5%', '2 of 10', '0.1234%', 'Trend', 'v3', 'open long', 'Confirmed breakout']) {
      assert.ok(full.includes(value), value);
    }
    assert.equal(full.match(/Confirmed breakout/g)?.length, 1);
    if (width === 390) {
      const region = page.getByRole('region', { name: 'Scoreboard', exact: true });
      await region.focus();
      await page.keyboard.press('ArrowRight');
      await page.waitForFunction(el => el.scrollLeft > 0, await region.elementHandle(), { timeout: 5000 });
    }
    const proposals = await show({ ...report, scoreboard: [], stale: false, gateDisagreement: null,
      audit: [{ ...report.audit[0], reason: 'Journal note' }] });
    assert.match(proposals, /Journal note/);
    assert.match(proposals, /Fresh candles/);
    assert.match(proposals, /No trades to score/);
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
      assert.doesNotMatch(error, /No trades to score|private/);
    }

    // Strategies page: the scorecard of the selected strategy and the type of each version.
    const version = (n, kind) => ({ version: n, kind, prompt: `rules ${n}`, active: n === 2, createdBy: 'console', createdAt: '2026-01-02T03:00:00Z' });
    await page.route(/\/api\/v1\/strategies(\/|$)/, route => route.fulfill({ json: route.request().url().endsWith('/strategies')
      ? { strategies: ['Trend', 'Fresh'].map(name => ({ name, activeVersion: 2, versions: 2, agents: 1, bots: 0, updatedAt: '2026-01-02T03:00:00Z', archived: false })) }
      : { versions: [version(2, 'spec'), version(1, 'prompt-only')], scopes: [] } }));
    const openStrategies = async (json, status = 200) => {
      methods.length = 0;
      response = { json, status, headers: { 'X-MS-Contract': '1' } };
      await page.goto((process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000') + '/strategies');
    };
    const card = title => page.locator('section.card').filter({ has: page.getByRole('heading', { name: title, exact: true }) });
    const cells = title => card(title).locator('tbody tr').evaluateAll(rows => rows.map(r => [...r.cells].map(c => c.innerText)));
    const row = (strategyDbVersion, trades, days, meanR, meanRInterval = null, baseline = null) =>
      ({ ...report.scoreboard[0], strategyName: 'Trend', strategyDbVersion, trades, days, meanR, meanRInterval, baseline });
    const against = (excessR, excessRInterval, tradesNeeded) => ({ meanR: -0.1, excessR, excessRInterval, tradesNeeded });
    await openStrategies({ ...report, scoreboard: [report.scoreboard[0], row(1, 3, 2, -0.256), row(2, 1, 1, null),
      row(3, 30, 20, 0.4, [0.2, 0.6]), row(4, 30, 20, 0.4, [0.2, 0.6], against(0.5, [0.3, 0.7], 5)),
      row(5, 30, 20, -0.4, [-0.6, -0.2], against(-0.3, [-0.5, -0.1], 14)), row(6, 30, 20, -0.05, [-0.15, 0.05], against(0.05, [-0.05, 0.15], 1640)),
      row(7, 30, 20, -0.1, [-0.2, -0.004], against(-0.001, [-0.1, 0.1], null)),
      row(8, 30, 20, 0.1, [-0.11, 0.5], against(0.2, [-0.01, 0.6], 30))] });
    await card('Paper scorecard').getByRole('table').waitFor();
    assert.deepEqual(await cells('Paper scorecard'), [
      ['v8', '30', '20', '0.10 (-0.11 to 0.50)', '-0.10', '0.20 (-0.01 to 0.60)'],
      ['v7', '30', '20', '-0.10 (-0.20 to 0.00)', '-0.10', '0.00 (-0.10 to 0.10)'],
      ['v6', '30', '20', '-0.05 (-0.15 to 0.05)', '-0.10', '0.05 (-0.05 to 0.15)'],
      ['v5', '30', '20', '-0.40 (-0.60 to -0.20)', '-0.10', '-0.30 (-0.50 to -0.10)'],
      ['v4', '30', '20', '0.40 (0.20 to 0.60)', '-0.10', '0.50 (0.30 to 0.70)'],
      ['v3', '30', '20', '0.40 (0.20 to 0.60)', '—', '—'],
      ['v2', '1', '1', '—', '—', '—'],
      ['v1', '3', '2', '-0.26', '—', '—']]);
    const heights = await card('Paper scorecard').locator('tbody tr').evaluateAll(rows => rows.map(r => r.offsetHeight));
    assert.ok(Math.max(...heights) - Math.min(...heights) <= 1, `a value and its interval share one line: ${heights}`);
    assert.deepEqual(await card('Paper scorecard').locator('p:has(strong)').allInnerTexts(), [
      'v8 No difference from random entries shown yet.',
      'v7 No difference from random entries shown yet.',
      'v6 No difference from random entries shown yet. An excess of this size needs about 1,640 trades to show.',
      'v5 Loses to random entries.',
      'v4 Beats random entries.',
      'v3 No comparison with random entries. The stored bars or the trade data do not cover every trade.',
      'v2 1 of 20 trading days. The comparison with random entries needs 20.',
      'v1 2 of 20 trading days. The comparison with random entries needs 20.']);
    assert.deepEqual(await card('Versions').locator('td .pill:last-child').allInnerTexts(), ['spec', 'prompt-only']);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.E2E_OUT) await page.screenshot({ path: `${process.env.E2E_OUT}/strategies-${width}.png`, fullPage: true });
    await page.getByRole('button', { name: /^Fresh/ }).click();
    await card('Paper scorecard').getByText('No trades to score.').waitFor();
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
