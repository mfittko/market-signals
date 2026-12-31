// The page of the Alpaca test account, its test order and its link on the Portfolio page, in the built console. Every
// Alpaca route has a prepared answer, so no such request reaches an api. The other requests reach the isolated Go API.
//   E2E_BASE_URL  console origin (default http://127.0.0.1:13000)
//   E2E_OUT       pictures of each state and one screenshot per failing scenario; nothing there is deleted
// Exits non-zero on any failure. A missing browser is a failure, never a skip.
import assert from 'node:assert/strict';
import { mkdirSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { webkit } from 'playwright';

const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const PAGE = '/portfolio/alpaca';
const OPEN_HOURS = '2026-01-05T15:31:00Z'; // Monday, 10:31 in New York and 16:31 in Berlin, the time zone of the browser
const SIZES = [[390, 844], [844, 340], [1440, 900]];

const NONE = { connected: false, numberEnd: '' };
const EMPTY = { connected: true, numberEnd: '2345', value: '100000.12', cash: '99999.123456789', positions: [], lastRound: '2026-01-05T15:30:59.123456789Z', failure: '', order: null, stop: null };
const order = (more) => ({ symbol: 'SPY', side: 'buy', qty: '1', type: 'market', timeInForce: 'day', state: 'waiting', sentAt: null, status: '', filledQty: '', averagePrice: '', filledAt: null, reason: '', ...more });
const known = (status, more) => ({ ...EMPTY, order: order({ state: 'known', status, filledQty: '0', ...more }) });
const FILLED = { ...known('filled', { filledQty: '1', averagePrice: '512.123456789', filledAt: '2026-01-05T15:30:01Z' }), positions: [{ symbol: 'SPY', side: 'long', qty: '1' }] };
const DIFFERENCE = 'order: none in our record, sell 2 AAPL limit gtc at Alpaca';
const RECOVERY = 'Look at both sides, disconnect, and connect a new test account.';
const STOPPED = { ...EMPTY, stop: { startedAt: '2026-01-05T15:00:00Z', difference: DIFFERENCE, recovery: RECOVERY } };
const NO_ANSWER = 'Alpaca gave no usable answer. The program tries again.';
const FAILED = 'The state of the test account could not be read. The page tries again.';
const HTML = '<img src=x onerror="document.title=1"> **bold** <b>no</b>';

mkdirSync(OUT, { recursive: true });
const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
// fake.state is the answer of the read, and undefined lets it fail. Each order request takes the next entry of answers,
// and one without an entry fails the scenario.
async function scenario(name, width, run, { at = OPEN_HOURS, state = EMPTY } = {}) {
  const context = await browser.newContext({ baseURL: BASE, viewport: { width, height: 844 }, locale: 'en-US', timezoneId: 'Europe/Berlin' });
  context.setDefaultTimeout(10_000);
  const fake = { state, answers: [], sent: [], reads: 0 }, faults = [];
  await context.route('**/api/v1/chat/suggestions', (route) => route.fulfill({ status: 503, json: { error: 'no suggestions' } }));
  await context.route('**/api/v1/alpaca', (route) => { fake.reads++; return route.fulfill(fake.state ? { json: fake.state } : { status: 500, json: { error: 'raw cause' } }); });
  await context.route('**/api/v1/operator/alpaca/**', (route) => {
    const request = route.request();
    fake.sent.push([request.method(), new URL(request.url()).pathname, request.headers().authorization, request.postData()]);
    const next = fake.answers.shift();
    if (next) return next(route);
    faults.push(`no prepared answer for ${request.method()} ${request.url()}`);
    return route.abort();
  });
  const page = await context.newPage();
  // WebKit reports a request that a page change cancels, such as the prefetch of a link, as a page error
  page.on('pageerror', (e) => { if (!/^Fetch API cannot load .* due to access control checks/.test(String(e))) faults.push(String(e)); });
  try {
    await page.clock.install({ time: at });
    await run({ page, fake, main: page.locator('main'), poll: () => Promise.all([page.waitForResponse('**/api/v1/alpaca'), page.clock.runFor(5100)]) });
    assert.deepEqual(faults, []);
    console.log(`ok   ${name} (${width} px)`);
  } catch (e) {
    failed++;
    console.error(`FAIL ${name} (${width} px)\n`, e, faults);
    await page.screenshot({ path: join(OUT, `alpaca-fail-${name.replace(/\W+/g, '-')}-${width}.png`), fullPage: true }).catch(() => {});
  }
  await context.close();
}

const button = (page) => page.getByRole('button', { name: 'Send test order', exact: true });
const dialogOf = (page) => page.getByRole('dialog', { name: 'Send the test order?', exact: true });
const tokenOf = (page) => dialogOf(page).getByLabel('Operator token', { exact: true });
const pressIn = (page, name) => dialogOf(page).getByRole('button', { name, exact: true }).click();
const shows = (region, text) => region.getByText(text, { exact: true }).waitFor();
const fact = (page, name) => page.locator('dl.kv > div').filter({ has: page.locator('dt').getByText(name, { exact: true }) }).locator('dd');
const factIs = (page, name, text) => fact(page, name).and(page.getByText(text, { exact: true })).waitFor();
const fits = async (page) => assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'the page scrolls sideways');
const leadsToSettings = async (link) => {
  assert.equal(await link.getAttribute('href'), '/settings#providers');
  assert.ok((await link.boundingBox()).height >= 44, 'the link is low for a finger');
};
const refuses = (status, json) => (route) => route.fulfill({ status, json });
const stores = (fake, state) => (route) => { fake.state = state; return route.fulfill({ json: { ok: true } }); };
const WAITING = { ...EMPTY, order: order() };

// [name, answer, texts on the page, whether the button is there, time]
const OUTSIDE = '2026-01-05T21:00:00Z'; // 16:00 in New York
const FIRST = { ...EMPTY, value: '', cash: '', lastRound: null };
const OPENING = 'Alpaca keeps a market order that arrives outside the trading hours until the next opening. An order that waits for it is no fault.';
const AGAIN = 'You can send the order again. The program asks Alpaca first, so it is not placed twice.';
for (const [name, state, texts, sends, at] of [
  ['before the first round', FIRST, ['Test account connected, number ends with 2345', 'The first complete check of the account is still to come.'], true],
  ['before the order', EMPTY, ['Last complete check of the account: Jan 5, 16:30', '100000.12', '99999.123456789', 'No positions.', 'No test order yet. Each account gets one: buy 1 share of SPY at the market price.',
    'This account fills better than a real market. It has no dividends and no slippage.'], true],
  ['no value and no number', { ...EMPTY, numberEnd: '', value: '' }, ['Test account connected', 'not given'], true],
  ['a waiting order', { ...EMPTY, order: order({ reason: 'An invented cause.' }) }, ['Buy 1 share of SPY at the market price, valid for one trading day', 'Stored. Alpaca has not confirmed it yet.', 'An invented cause.'], false],
  ['order fields that it does not know', { ...EMPTY, order: order({ side: 'sell', qty: '1', type: 'limit', timeInForce: 'gtc' }) }, ['sell 1 share of SPY limit, gtc'], false],
  ['accepted in the trading hours', known('accepted'), ['Alpaca received the order.', 'accepted'], false],
  ['accepted outside the trading hours', known('accepted'), ['Accepted. Waits for the next session.', 'accepted'], false, OUTSIDE],
  ['partly filled outside the trading hours', known('accepted', { filledQty: '0.4' }), ['Alpaca received the order.', '0.4'], false, OUTSIDE],
  ['a fill', FILLED, ['Alpaca received the order.', 'filled', '512.123456789', 'Jan 5, 16:30', 'long'], false],
  ...['canceled', 'expired', 'replaced'].map((status) => [`the status ${status}`, known(status), [status], false]),
  ['a rejection without a reason', known('rejected'), ['rejected', 'Alpaca gives no reason'], false],
  ['a rejection with a reason', known('rejected', { reason: 'an invented reason' }), ['an invented reason'], false],
  ['a refusal with HTML', { ...EMPTY, order: order({ state: 'refused', reason: HTML }) }, ['Alpaca refused the order.', HTML], true],
  ['an expired order', { ...EMPTY, order: order({ state: 'expired' }) }, ['The order was not placed within 2 minutes, and the program stopped trying.'], true],
  ['a stop', STOPPED, ['The program has sent no new order since Jan 5, 16:00, because the account differs from our record.', `Difference: ${DIFFERENCE}`, RECOVERY, 'Open the test account in Settings'], false],
  ['a failed round', { ...FILLED, failure: NO_ANSWER }, [`${NO_ANSWER} The values on this page are those of the last complete check.`, 'Last complete check of the account: Jan 5, 16:30', '512.123456789'], false],
  ['a failed first round', { ...EMPTY, lastRound: null, failure: NO_ANSWER }, [NO_ANSWER, 'The first complete check of the account is still to come.'], true],
]) {
  await scenario(`the page shows ${name}`, 390, async ({ page, main }) => {
    await page.goto(PAGE);
    // a date has a comma or "at" before the time
    for (const text of texts) await main.getByText(/Jan 5, 16/.test(text) ? new RegExp(`^${text.replace('5, 16', '5\\D+16')}$`) : text, { exact: true }).first().waitFor();
    assert.equal(await button(page).count(), sends ? 1 : 0, 'the button');
    assert.equal(await main.getByText(AGAIN, { exact: true }).count(), sends && state.order ? 1 : 0, 'the line about a second try');
    // only a record that is `known` has a status here
    const final = ['filled', 'canceled', 'expired', 'rejected', 'replaced'].includes(state.order?.status);
    assert.equal(await main.getByText(OPENING, { exact: true }).count(), final ? 0 : 1, 'the sentence about the next opening');
    assert.equal(await main.locator('img, b, strong, [data-copilot]').count(), 0, 'a text of Alpaca became HTML, or the copilot can use the page');
    if (state === STOPPED) {
      assert.equal(await main.locator('h2').first().innerText().then((t) => t.toLowerCase()), 'stopped', 'the stop does not stand first');
      await leadsToSettings(main.getByRole('link', { name: 'Open the test account in Settings', exact: true }));
    }
    await fits(page);
  }, { state, at });
}

await scenario('without an account the page has one sentence and a link', 390, async ({ page, main }) => {
  await page.goto(PAGE);
  await shows(main.getByRole('link', { name: 'Connect a test account in Settings', exact: true }), 'Connect a test account in Settings');
  assert.deepEqual(await main.locator('> :not(dialog)').allTextContents(), ['Alpaca test accountPortfolio', 'No test account is connected. Connect a test account in Settings']);
  await leadsToSettings(main.getByRole('link', { name: /^Connect/ }));
  assert.equal(await main.getByRole('button').count(), 0);
}, { state: NONE });

await scenario('a failed read keeps no old value, and the next good one shows the page again', 390, async ({ page, fake, main, poll }) => {
  fake.state = undefined;
  await page.goto(PAGE);
  await shows(main, FAILED);
  assert.equal(await button(page).count(), 0, 'the button before a good answer');
  fake.state = FILLED;
  await poll();
  await shows(main, '512.123456789');
  for (const broken of [undefined, {}, { ...FILLED, positions: null }, { ...FILLED, order: undefined }, { ...FILLED, stop: undefined }]) {
    fake.state = FILLED;
    await poll();
    await shows(main, '512.123456789');
    fake.state = broken;
    await poll();
    await shows(main, FAILED);
    assert.deepEqual((await main.innerText()).split(/\n+/).filter(Boolean), ['Alpaca test account', 'Portfolio', FAILED]);
  }
});

await scenario('an older read that ends later does not replace the newer state', 390, async ({ page, main, poll }) => {
  await page.goto(PAGE);
  await shows(main, '100000.12');
  const late = Promise.withResolvers();
  await page.route('**/api/v1/alpaca', async (route) => { await late.promise; await route.fulfill({ json: { ...EMPTY, value: '1.00' } }); }, { times: 1 });
  const first = page.waitForRequest('**/api/v1/alpaca');
  await page.clock.runFor(5100);
  await first;
  await poll();
  late.resolve();
  await page.waitForTimeout(300);
  await shows(main, '100000.12');
});

await scenario('a returning tab reads again at once, and a hidden one does not', 390, async ({ page, fake, main }) => {
  await page.goto(PAGE);
  await shows(main, '100000.12');
  await page.clock.pauseAt(new Date(Date.parse(OPEN_HOURS) + 3_600_000)); // from here no timer of the page runs
  await page.waitForTimeout(300);
  const turn = (to) => page.evaluate((state) => { Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state }); document.dispatchEvent(new Event('visibilitychange')); }, to);
  const before = fake.reads;
  fake.state = FILLED;
  await turn('hidden');
  await page.waitForTimeout(300);
  assert.equal(fake.reads, before, 'a hidden tab reads');
  await turn('visible');
  await shows(main, '512.123456789');
  assert.equal(fake.reads, before + 1);
});

for (const width of [390, 1440]) {
  await scenario('the button only opens the dialog, and Escape and Cancel send nothing', width, async ({ page, fake, main, poll }) => {
    await page.goto(PAGE);
    const focusIsOn = (selector) => page.waitForFunction((s) => document.activeElement.matches(s), selector);
    for (const leave of [() => page.keyboard.press('Escape'), () => pressIn(page, 'Cancel')]) {
      await button(page).click();
      await leave();
      await focusIsOn('main section button');
      await button(page).click();
      await dialogOf(page).getByText('Buy 1 share of SPY at the market price, in the test account with the number that ends with 2345. This is test money. No real money is used. '
        + 'Alpaca keeps a market order that arrives outside the trading hours until the next opening.', { exact: true }).waitFor();
      assert.equal(await tokenOf(page).getAttribute('type'), 'password');
      await tokenOf(page).fill('invented-token');
      // neither a new state nor a failed read closes the dialog or empties the field
      for (const [state, text] of [[undefined, FAILED], [{ ...EMPTY, value: '7.00' }, '7.00']]) { fake.state = state; await poll(); await shows(main, text); }
      assert.equal(await tokenOf(page).inputValue(), 'invented-token', 'a poll changed the token');
      await leave();
      await dialogOf(page).waitFor({ state: 'hidden' });
      await page.waitForFunction(() => document.querySelector('dialog input').value === '');
      await focusIsOn(':has(> [role=status])'); // the failed read replaced the button
    }
    assert.deepEqual(fake.sent, []);
  });
}

await scenario('a refusal stays readable in the dialog, and a double click sends one request', 390, async ({ page, fake, main, poll }) => {
  await page.goto(PAGE);
  await button(page).click();
  for (const [answer, text] of [
    [refuses(401, { error: 'unauthorized' }), 'The api did not accept the operator token. The token is wrong, or MS_OPERATOR_TOKEN is not set.'],
    [refuses(409, { error: 'No test account is connected. Connect a test account in Settings first.', code: 'alpaca_not_connected' }), 'No test account is connected. Connect a test account in Settings first.'],
    [refuses(409, { error: `No order leaves during a stop. ${RECOVERY}`, code: 'alpaca_stopped' }), `No order leaves during a stop. ${RECOVERY}`],
  ]) {
    fake.answers.push(answer);
    await tokenOf(page).fill('invented-token');
    await pressIn(page, 'Send order');
    await shows(dialogOf(page).getByRole('alert'), text);
    assert.equal(await tokenOf(page).inputValue(), '', 'the token is kept');
    assert.equal(await tokenOf(page).evaluate((el) => el === document.activeElement), true, 'the focus is not in the empty field');
  }
  await poll();
  await shows(dialogOf(page).getByRole('alert'), `No order leaves during a stop. ${RECOVERY}`);
  assert.equal(fake.sent.length, 3);

  const answer = Promise.withResolvers();
  fake.answers.push(async (route) => { await answer.promise; await stores(fake, WAITING)(route); });
  await tokenOf(page).fill('invented-token');
  await dialogOf(page).getByRole('button', { name: 'Send order', exact: true }).dblclick();
  await page.keyboard.press('Escape');
  await dialogOf(page).waitFor(); // it stays open while the request runs
  answer.resolve();
  await dialogOf(page).waitFor({ state: 'hidden' });
  await shows(main.getByRole('status'), 'The test order is stored. The program sends it within seconds.');
  await factIs(page, 'State', 'Stored. Alpaca has not confirmed it yet.');
  assert.equal(await button(page).count(), 0, 'a waiting order leaves the button');
  assert.deepEqual(fake.sent.slice(3), [['POST', '/api/v1/operator/alpaca/test-order', 'Bearer invented-token', null]]);
  assert.equal(await page.evaluate(() => !!document.activeElement.querySelector(':scope > [role=status]')), true, 'the focus is lost');
  fake.state = FILLED;
  await poll();
  await factIs(page, 'Status at Alpaca', 'filled');
  assert.equal(await main.getByRole('status').innerText(), '', 'the message stays after the order left');
});

const LOST = 'The answer was lost. The order may be stored. Check the stored state on this page.';
// the clock of the scenario does not move the limit of the request, so this case waits for 10 real seconds
await scenario('an order request without an answer ends, and the dialog closes', 390, async ({ page, fake, main }) => {
  await page.goto(PAGE);
  await button(page).click();
  await tokenOf(page).fill('invented-token');
  fake.answers.push(() => {});
  await pressIn(page, 'Send order');
  await main.getByRole('alert').getByText(LOST, { exact: true }).waitFor({ timeout: 15_000 });
  await dialogOf(page).waitFor({ state: 'hidden' });
  assert.equal(fake.sent.length, 1);
});

await scenario('an open settings request does not hold the order', 390, async ({ page, fake, main }) => {
  await page.route('**/api/v1/settings', () => {}); // it gets no answer
  const asked = page.waitForRequest('**/api/v1/settings');
  await page.goto('/settings');
  await asked;
  await page.getByRole('link', { name: 'Portfolio', exact: true }).first().click(); // without a reload, so the request stays open
  await main.getByRole('link', { name: 'Alpaca test account', exact: true }).click();
  await button(page).click();
  await tokenOf(page).fill('invented-token');
  fake.answers.push(stores(fake, WAITING));
  await pressIn(page, 'Send order');
  await shows(main.getByRole('status'), 'The test order is stored. The program sends it within seconds.');
  await dialogOf(page).waitFor({ state: 'hidden' });
  assert.equal(fake.sent.length, 1);
});

await scenario('after a lost answer the page shows the stored state', 390, async ({ page, fake, main }) => {
  await page.goto(PAGE);
  for (const lose of [(route) => route.abort(), (route) => route.fulfill({ contentType: 'text/html', body: '<p>proxy</p>' }), (route) => { fake.state = WAITING; return route.abort(); }]) {
    fake.answers.push(lose);
    await button(page).click();
    assert.equal(await main.getByRole('alert').first().innerText(), '', 'the message of the last try stays');
    await tokenOf(page).fill('invented-token');
    await pressIn(page, 'Send order');
    await shows(main.getByRole('alert'), LOST);
    await dialogOf(page).waitFor({ state: 'hidden' });
  }
  await factIs(page, 'State', 'Stored. Alpaca has not confirmed it yet.');
  assert.equal(await button(page).count(), 0);
  await shows(main.getByRole('alert'), LOST);
  assert.equal(await page.locator('dialog input[type=password]').evaluateAll((all) => all.map((el) => el.value).join('')), '', 'the token is kept');
});

await scenario('the copilot sees no data of the page', 1440, async ({ page }) => {
  await page.goto(PAGE);
  await button(page).waitFor();
  await page.getByRole('button', { name: 'Copilot', exact: true }).click();
  await page.getByText('This page: the copilot sees no data of this page', { exact: true }).waitFor();
});

for (const [width, height] of SIZES) {
  await scenario('the Portfolio page links to a connected account and names a stop', width, async ({ page, fake, main }) => {
    await page.setViewportSize({ width, height });
    const links = async (want) => {
      const read = page.waitForResponse('**/api/v1/alpaca');
      await page.goto('/portfolio');
      await read;
      await main.getByRole('heading', { name: 'Equity', exact: true }).waitFor();
      for (const name of want) await main.getByRole('link', { name, exact: true }).waitFor();
      assert.deepEqual(await main.locator('.top a').allInnerTexts(), want);
      assert.equal(await main.locator('.msg.err').count(), 0, 'the page shows an error');
      await fits(page);
    };
    for (const [name, state, want] of [['none', NONE, []], ['failed', undefined, []], ['connected', EMPTY, ['Alpaca test account']], ['stopped', STOPPED, ['Alpaca test account: stopped']]]) {
      fake.state = state;
      await links([...want, 'Evaluation']);
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await page.screenshot({ path: join(OUT, `portfolio-${name}-${width}-${colorScheme}.png`) });
      }
    }
    await main.getByRole('link', { name: 'Alpaca test account: stopped', exact: true }).click();
    await shows(main, `Difference: ${DIFFERENCE}`);
  });
}

for (const [width, height] of SIZES) {
  await scenario(`every state and the dialog fit at a height of ${height} px`, width, async ({ page, fake, main }) => {
    await page.setViewportSize({ width, height });
    const picture = async (name) => {
      for (const colorScheme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme });
        await fits(page);
        await page.screenshot({ path: join(OUT, `alpaca-${name}-${width}-${colorScheme}.png`), fullPage: !name.startsWith('dialog') });
      }
    };
    // the message below the heading and the cards have the same distance
    const near = async (role) => {
      const [message, card] = [await main.getByRole(role).locator('.msg').boundingBox(), await main.locator('.card').first().boundingBox()];
      assert.equal(Math.round(card.y - message.y - message.height), 16, `the distance below the ${role}`);
    };
    for (const [name, state, text, at = OPEN_HOURS] of [
      ['none', NONE, 'Alpaca test account'], ['before', EMPTY, 'No positions.'], ['waiting', WAITING, 'Stored. Alpaca has not confirmed it yet.'], ['filled', FILLED, '512.123456789'],
      ['stop', { ...STOPPED, order: FILLED.order }, `Difference: ${DIFFERENCE}`], ['failure', { ...FILLED, failure: NO_ANSWER }, 'filled'], ['unread', undefined, FAILED],
      ['first', FIRST, 'The first complete check of the account is still to come.'], ['accepted', known('accepted'), 'Accepted. Waits for the next session.', OUTSIDE],
      ['expired', { ...EMPTY, order: order({ state: 'expired' }) }, AGAIN], ['rejected', known('rejected'), 'Alpaca gives no reason'],
      ['refused', { ...EMPTY, order: order({ state: 'refused', reason: 'x'.repeat(300) }), value: '12345678901234567890.123456789012345678' }, 'x'.repeat(300)],
    ]) {
      fake.state = state;
      await page.clock.setSystemTime(at);
      await page.goto(PAGE);
      await shows(main, text);
      if (name === 'none') await main.getByRole('link', { name: /^Connect/ }).waitFor();
      await picture(name);
    }
    const whole = async () => {
      const box = await dialogOf(page).boundingBox();
      assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= width && box.y + box.height <= height, `the dialog stands at ${JSON.stringify(box)}`);
      return box;
    };
    fake.state = EMPTY;
    await page.goto(PAGE);
    await button(page).click();
    await whole();
    assert.ok(await dialogOf(page).evaluate((el) => el.scrollHeight <= el.clientHeight), 'the dialog scrolls');
    await picture('dialog');
    fake.answers.push((route) => route.abort());
    await pressIn(page, 'Send order');
    await shows(main.getByRole('alert'), LOST);
    await near('alert');
    await picture('lost');
    await button(page).click();
    fake.answers.push(refuses(401, { error: 'unauthorized' }));
    await pressIn(page, 'Send order');
    await dialogOf(page).getByRole('alert').waitFor();
    // a low screen scrolls inside the dialog, but it shows the refusal and the field
    const { y, height: high } = await whole();
    for (const seen of [dialogOf(page).getByRole('alert'), tokenOf(page)]) {
      const box = await seen.boundingBox();
      assert.ok(box.y >= y && box.y + box.height <= y + high, `the dialog hides a part of its refusal or field: ${JSON.stringify(box)}`);
    }
    await picture('dialog-refused');
    fake.answers.push(stores(fake, WAITING));
    await pressIn(page, 'Send order');
    await shows(main.getByRole('status'), 'The test order is stored. The program sends it within seconds.');
    await factIs(page, 'State', 'Stored. Alpaca has not confirmed it yet.');
    await near('status');
    await picture('stored');
  });
}

await browser.close();
process.exit(failed ? 1 : 0);
