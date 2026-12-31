// With the local console running, use E2E_BASE_URL as for smoke.e2e.mjs.
import assert from 'node:assert/strict';
import { webkit } from 'playwright';
import report from './fixtures/evaluation.json' with { type: 'json' };

const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
try {
  for (const width of [1440, 390]) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    let response;
    const methods = [];
    await page.route(/\/api\/v1\/evaluation(\?|$)/, route => {
      methods.push(route.request().method());
      return route.fulfill(response);
    });
    const checks = (...values) => [['Trading days', '10', true], ['Complete events', '30', true], ['Safety violations', '0', false], ['Duplicate effects', '0', false], ['Missing and late events', '1%', false]]
      .map(([name, limit, minimum], i) => ({ name, limit, minimum, value: values[i][0], passed: values[i][1] }));
    const good = { id: 'good', name: 'Scout', instrument: 'WTICO/USD', granularity: 'M5', from: '2026-12-24T00:05:00Z', missing: 1, late: 0, pending: 2, otherViolations: 0, otherDuplicates: 0,
      invalid: 1, recovered: 3, recoveredOk: 2, freshness: { median: 15.5, maximum: 30 }, latency: { median: 31, maximum: 60 }, costUsd: 1.25,
      checks: checks(['12', true], ['199', true], ['0', true], ['0', true], ['1 of 200', true]) };
    const bad = { ...good, id: 'bad', name: 'Rookie', freshness: null, otherViolations: 1, otherDuplicates: 2,
      checks: checks(['1', false], ['2', false], ['3', false], ['4', false], ['5 of 7', false]) };
    const moved = { ...good, id: 'moved', name: 'Moved', from: undefined, otherViolations: 1, checks: [] };
    const shadow = { ok: true, start: '2026-12-24T00:00:00Z', events: 200, agents: [good, bad, moved] };
    let shadowAnswer = { json: shadow };
    const shadowQueries = [];
    await page.route(/\/api\/v1\/evaluation\/shadow(\?|$)/, route => {
      shadowQueries.push(new URL(route.request().url()).search);
      return route.fulfill({ headers: { 'X-MS-Contract': '1' }, ...shadowAnswer });
    });
    await page.route('**/api/v1/settings', route => route.fulfill({ json: { revision: 1, settings: { bot: { bots: { 'WTICO/USD|M5': { enabled: true }, 'NAS100/USD|M5': { enabled: true } } } } } }));
    const show = async (json, status = 200) => {
      methods.length = shadowQueries.length = 0;
      response = { json, status, headers: { 'X-MS-Contract': '1' } };
      await page.goto((process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000') + '/evaluation');
      // the last card of the pair, or the alert in its place
      await page.locator('main > [role=alert], main h2:text-is("Result by market condition")').waitFor();
      await page.locator('main [role=status]').waitFor({ state: 'detached' });
      assert.deepEqual(methods, ['GET']);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      return page.locator('main').innerText();
    };
    const full = await show(report);
    assert.deepEqual(await page.locator('main h2').allTextContents(),
      ['Scoreboard', 'Agents against the paper bots', 'Baselines', 'Bot decisions', 'Bot against alert filter', 'Result by market condition']);
    for (const value of ['Stale candles', 'Unattributed', '∞', '0%', '—', '-1.5%', '2 of 10', '0.1234%', 'Trend', 'v3', 'open long', 'Confirmed breakout']) {
      assert.ok(full.includes(value), value);
    }
    assert.equal(full.match(/Confirmed breakout/g)?.length, 1);
    // Only the refused decision shows a reason, between its head and its reasoning.
    await show({ ...report, audit: [{ ...report.audit[0], id: 9, skip: 'max 3 concurrent positions' }, report.audit[0]] });
    const [refused, booked] = await page.locator('main ol.news > li').allInnerTexts();
    assert.match(refused, /^Proposal · open long · .*\nWTICO\/USD M5 · flip · Trend v3\nNot carried out: max 3 concurrent positions\nConfirmed breakout$/);
    assert.match(booked, /^Proposal · open long · .*\nWTICO\/USD M5 · flip · Trend v3\nConfirmed breakout$/);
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
      assert.ok(await page.getByRole('heading', { name: 'Agents against the paper bots', exact: true }).isVisible());
    }

    // Agents against the paper bots: the comparison does not depend on the chosen pair, and a failure stays in its card.
    await show(report);
    await page.getByRole('combobox', { name: 'Instrument and timeframe', exact: true }).selectOption('NAS100/USD|M5');
    await page.getByText(/^NAS100\/USD M5 · \d+ candles/).waitFor();
    assert.deepEqual(methods, ['GET', 'GET']);
    assert.deepEqual(shadowQueries, ['']);
    const comparison = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'Agents against the paper bots', exact: true }) });
    const agent = name => comparison.getByRole('region', { name, exact: true });
    const lines = name => agent(name).locator('tbody tr').evaluateAll(rows => rows.map(r => [...r.cells].map(c => c.innerText)));
    await comparison.getByText('This card compares technical behavior only.', { exact: true }).waitFor();
    assert.deepEqual(await lines('Scout'), [
      ['Trading days', '12', 'at least 10', 'passed'], ['Complete events', '199', 'at least 30', 'passed'], ['Safety violations', '0', 'at most 0', 'passed'],
      ['Duplicate effects', '0', 'at most 0', 'passed'], ['Missing and late events', '1 of 200', 'at most 1%', 'passed']]);
    assert.deepEqual(await lines('Rookie'), [
      ['Trading days', '1', 'at least 10', 'not reached yet'], ['Complete events', '2', 'at least 30', 'not reached yet'], ['Safety violations', '3', 'at most 0', 'failed'],
      ['Duplicate effects', '4', 'at most 0', 'failed'], ['Missing and late events', '5 of 7', 'at most 1%', 'failed']]);
    assert.match(await agent('Scout').innerText(), /^Scout\nWTICO\/USD M5 · sample from .*2026/);
    assert.doesNotMatch(await agent('Scout').innerText(), /another instrument/);
    assert.match(await agent('Rookie').innerText(), /On another instrument or timeframe: safety violations 1, duplicate effects 2\. The move does not clear them\./);
    assert.match(await agent('Moved').innerText(), /no sample yet\s+On another instrument or timeframe: safety violations 1, duplicate effects 0\./);
    assert.equal(await agent('Moved').locator('table, details').count(), 0);
    for (const [name, freshness] of [['Scout', 'median 15.5 s, maximum 30.0 s'], ['Rookie', 'no value']]) {
      const metrics = agent(name).locator('dl');
      assert.equal(await metrics.isVisible(), false);
      await agent(name).getByText('Other metrics', { exact: true }).click();
      assert.deepEqual(await metrics.locator('dt, dd').allInnerTexts(), ['Missing events', '1', 'Late events', '0', 'Pending events', '2', 'Invalid decisions', '1',
        'Recovery', '3 runs, 2 succeeded', 'Evidence freshness', freshness, 'Latency', 'median 31.0 s, maximum 60.0 s', 'Token cost', '1.250000 USD']);
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    for (const [answer, text] of [
      [{ json: { ...shadow, events: 0, agents: [] } }, 'No paper bot decision since 24 Dec 2026.'],
      [{ json: { ...shadow, agents: [] } }, 'No agent has a run on these decisions yet.'],
      [{ json: { error: 'private' }, status: 500 }, 'Comparison unavailable. Check the API connection and reload the page.'],
      [{ json: { ...shadow, agents: null } }, /^The api answered \/evaluation\/shadow in a form this console does not support/],
    ]) {
      shadowAnswer = answer;
      const all = await show(report);
      await comparison.getByText(text, typeof text === 'string' ? { exact: true } : undefined).waitFor();
      assert.doesNotMatch(all, /private/);
      assert.equal(await page.locator('main h2').count(), 6);
      assert.match(all, /Confirmed breakout/);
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
      ['v8', '0.20 (-0.01 to 0.60)', '30', '20', '0.10 (-0.11 to 0.50)', '-0.10'],
      ['v7', '0.00 (-0.10 to 0.10)', '30', '20', '-0.10 (-0.20 to 0.00)', '-0.10'],
      ['v6', '0.05 (-0.05 to 0.15)', '30', '20', '-0.05 (-0.15 to 0.05)', '-0.10'],
      ['v5', '-0.30 (-0.50 to -0.10)', '30', '20', '-0.40 (-0.60 to -0.20)', '-0.10'],
      ['v4', '0.50 (0.30 to 0.70)', '30', '20', '0.40 (0.20 to 0.60)', '-0.10'],
      ['v3', '—', '30', '20', '0.40 (0.20 to 0.60)', '—'],
      ['v2', '—', '1', '1', '—', '—'],
      ['v1', '—', '3', '2', '-0.26', '—']]);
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
