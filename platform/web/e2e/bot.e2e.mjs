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
    assert.equal(health.engine, undefined);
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
    await page.getByRole('button', { name: /^M1(?!\d)/ }).click();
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
      // Rehearse a truncated close history and a response without an all-time total.
      for (const [total, expected] of [[35, '1,025.00'], [undefined, '1,000.00']]) {
        await page.route('**/api/v1/portfolio', async route => {
          const response = await route.fetch();
          const json = await response.json();
          json.portfolio.realizedTotal = total;
          json.portfolio.cash = 900 + (total ?? 10);
          json.portfolio.equity = 1006 + (total ?? 10);
          await route.fulfill({ response, json });
        });
        await page.goto('/portfolio');
        await page.getByRole('img', { name: /Equity from/ }).hover({ position: { x: 1, y: 20 } });
        await page.locator('strong').filter({ hasText: expected }).waitFor({ timeout: 5000 });
      }
      // A retained trade that opened two days before its close must not date the carried gains at its entry.
      // A float residue between the SQL total and the retained sum carries nothing, so the start stays at the entry.
      for (const [carry, early, expected] of [[25, 0, '1,025.00'], [1e-12, 2 * 86400e3, '1,000.00']]) {
        await page.unroute('**/api/v1/portfolio');
        await page.route('**/api/v1/portfolio', async route => {
          const response = await route.fetch();
          const json = await response.json();
          const [trade] = json.portfolio.trades;
          trade.entry_time = new Date(+new Date(trade.close_time) - 2 * 86400e3).toISOString();
          json.portfolio.realizedTotal = trade.realized + carry;
          json.portfolio.cash += carry;
          json.portfolio.equity += carry;
          await route.fulfill({ response, json });
        });
        await page.goto('/portfolio');
        await page.getByRole('img', { name: /Equity from/ }).hover({ position: { x: 1, y: 20 } });
        const tip = page.locator('div.card').filter({ hasText: 'window start' });
        await tip.waitFor({ timeout: 5000 });
        const close = (await (await page.request.get('/api/v1/portfolio')).json()).portfolio.trades[0].close_time;
        const when = await page.evaluate(t => new Date(t).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), +new Date(close) - early);
        assert.match(await tip.innerText(), new RegExp(`${expected.replace('.', '\\.')} · ${when}`));
      }
      // An older poll that settles after a newer one must neither restore nor clear the newer book.
      for (const late of ['fulfill', 'abort']) {
        await page.unroute('**/api/v1/portfolio');
        // Hold every request issued before the poll, including the discarded dev-mode effect's.
        let fresh = false;
        const held = [];
        await page.route('**/api/v1/portfolio', route => fresh ? route.continue() : new Promise(r => held.push(async () => {
          if (late === 'abort') await route.abort();
          else {
            const response = await route.fetch();
            const json = await response.json();
            json.portfolio.equity = 999;
            await route.fulfill({ response, json });
          }
          r();
        })));
        await page.clock.install();
        const first = page.waitForRequest('**/api/v1/portfolio');
        await page.goto('/portfolio');
        await first;
        await page.waitForTimeout(300);
        assert.ok(held.length > 0);
        fresh = true;
        await page.clock.runFor(15000);
        await page.getByText('1,016.00', { exact: true }).waitFor({ timeout: 5000 });
        await Promise.all(held.map(f => f()));
        await page.waitForTimeout(300);
        assert.equal(await page.getByText('999.00', { exact: true }).count(), 0, `late ${late} restored the older book`);
        assert.equal(await page.getByText(/Portfolio unavailable/).count(), 0, `late ${late} cleared the newer book`);
        await page.getByText('1,016.00', { exact: true }).waitFor({ timeout: 1000 });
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
