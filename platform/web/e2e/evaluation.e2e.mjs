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
    await page.close();
  }
} finally {
  await browser.close();
}
