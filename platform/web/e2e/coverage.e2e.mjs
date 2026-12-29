// From platform, run MS_COVERAGE_E2E=1 go test -count=1 -v ./internal/api -run TestDecisionCoverage.
// In web, use the printed MS_API_URL with pnpm exec next dev -H 127.0.0.1 -p 13059,
// then run node e2e/coverage.e2e.mjs. The test API shuts down after three minutes.
import assert from 'node:assert/strict';
import { chromium } from 'playwright';

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
try {
  for (const [name, width] of [['desktop', 1440], ['phone', 390]]) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    await page.goto('http://127.0.0.1:13059/runs/coverage');
    assert.equal(await page.locator('main .chip').textContent(), 'Read only');
    const fill = (field, value) => page.locator(`input[name="${field}"]`).fill(value);
    const submit = () => page.getByRole('button', { name: 'Check', exact: true }).click();
    await fill('instrument', 'WTICO/USD');
    await fill('granularity', 'M5');
    await fill('first', '9999-01-02T03:05');
    await fill('through', '9999-01-02T03:25');
    await fill('cadence', '60');
    await fill('afterClose', '0');
    await submit();
    await page.getByText('No cycles due in this window.').waitFor();
    await fill('through', '2026-01-02T03:25');
    await submit();
    await page.getByText(/Check the instrument/).waitFor();
    await fill('first', '2026-01-02T03:05');
    await submit();
    await page.locator('tbody').waitFor();
    assert.deepEqual(await page.locator('.stat-v').allTextContents(), ['5', '2', '1', '1', '1', '2']);
    const rows = await page.locator('tbody tr').evaluateAll(trs => trs.map(tr => [...tr.cells].map(td => td.textContent)));
    const day = '2026-01-02 03:';
    assert.deepEqual(rows, [
      [day+'00:00', 'successful', day+'05:00', day+'04:59', '-1s', '2'],
      [day+'05:00', 'successful', day+'10:00', day+'10:00.000001', 'Late +1µs', '2'],
      [day+'10:00', 'failed', day+'15:00', day+'16:00', 'Late +1m0s', '2'],
      [day+'15:00', 'missing', day+'20:00', '—', '—', '0'],
      [day+'20:00', 'unknown', day+'25:00', day+'25:00', '0s', '2'],
    ]);
    assert.doesNotMatch(await page.locator('main').innerText(), /private|prompt|reason/i);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.screenshot({ fullPage: true, path: `../../tmp/coverage-${name}.png`, style: 'nextjs-portal { display: none; }' });
    await page.route('**/api/v1/decision-coverage?*', route => route.fulfill({ status: 500, json: { error: 'private' } }));
    await submit();
    await page.getByText(/Coverage unavailable/).waitFor();
    assert.equal(await page.locator('tbody').count(), 0);
    assert.doesNotMatch(await page.locator('main').innerText(), /private/i);
    await page.close();
  }
} finally {
  await browser.close();
}
