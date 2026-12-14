// MS_BOT_BROWSER=1 go test -count=1 -run TestSwitchedBotReads ./internal/api (from platform).
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import next from 'next';
import { webkit } from 'playwright';

assert.match(process.env.MS_API_URL, /^http:\/\/127\.0\.0\.1:\d+$/);
const app = next({ dev: true, hostname: '127.0.0.1' });
await app.prepare();
const server = createServer(app.getRequestHandler()).listen(0, '127.0.0.1');
await once(server, 'listening');
const baseURL = `http://127.0.0.1:${server.address().port}`;
let browser;
try {
  browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
  for (const width of [1440, 390]) {
    const page = await browser.newPage({ baseURL, locale: 'en-US', viewport: { width, height: 900 } });
    const health = await (await page.request.get('/api/v1/health')).json();
    assert.equal(health.engine.configured, false);
    assert.equal(health.halted, false);
    assert.ok(health.llm.lastOkAt);
    assert.equal(health.bots.find(b => b.combo === 'WTICO/USD|M5').lastDecisionAt, health.llm.lastOkAt);
    await page.goto('/portfolio');
    await page.getByText('1,016.00', { exact: true }).waitFor();
    await page.getByRole('row').filter({ hasText: '+6.00' }).getByText('WTICO/USD').waitFor();
    await page.getByRole('row').filter({ hasText: '+10.00' }).getByText('decision').waitFor();
    if (process.env.E2E_OUT) await page.screenshot({ path: `${process.env.E2E_OUT}/portfolio-${width}.png`, fullPage: true });
    await page.goto('/instruments/wtico-usd');
    const header = page.getByLabel('Paper bot', { exact: true });
    await header.getByText(/trend v1/).waitFor();
    assert.match(await header.innerText(), /Bot on · M5.*long \+6\.00.*hold/s);
    if (process.env.E2E_OUT) await page.screenshot({ path: `${process.env.E2E_OUT}/chart-${width}.png` });
    await page.getByRole('button', { name: 'M1', exact: true }).click();
    await page.getByText('Bot off · M1', { exact: true }).waitFor();
    assert.doesNotMatch(await header.innerText(), /long|hold|trend/);
    if (width === 1440) {
      // The shared account can halt while no run or signal arrives.
      await page.route('**/api/v1/instruments/wtico-usd?granularity=M1', async route => {
        const response = await route.fetch();
        const json = await response.json();
        json.botState.halted = true;
        await route.fulfill({ response, json });
      });
      await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
      await header.getByText('Bot halted · M1').waitFor({ timeout: 5000 });
      // Rehearse a truncated close history and an older engine response without an all-time total.
      for (const [total, expected] of [[35, '1,025.00'], [undefined, '1,000.00']]) {
        await page.route('**/api/v1/engine/portfolio', async route => {
          const response = await route.fetch();
          const json = await response.json();
          json.portfolio.realizedTotal = total;
          json.portfolio.equity = 1006 + (total ?? 10);
          await route.fulfill({ response, json });
        });
        await page.goto('/portfolio');
        await page.getByRole('img', { name: /Equity from/ }).hover({ position: { x: 1, y: 20 } });
        await page.locator('strong').filter({ hasText: expected }).waitFor({ timeout: 5000 });
      }
    }
    console.log(`WebKit ${width}: portfolio, bot header, timeframe change and health passed`);
    await page.close();
  }
} catch (error) {
  console.error(error);
  process.exitCode = 1;
} finally {
  await browser?.close();
  server.closeAllConnections();
  server.close();
  await app.close();
}
// Next dev leaves file watchers running after close.
process.exit(process.exitCode ?? 0);
