// Operator workflow checks of the built console, run after the swing and evaluation checks against the same
// isolated Go stack: a console run request that fails at its model call, a queued run that
// cancels, chat cancellation and errors, the copilot across page changes with its page data, questions, suggestions of the model, text, recording, history, focus and keyboard, the pages that it opens with the way back and the question about typed text, a voice conversation with its interruptions, its ends, its strip and its pause, the switch of an alert rule by the copilot with its Undo and its mark, the cards of the chat for a new, a changed and a deleted alert rule, for a memory, for the switch of a paper bot, for the messages of a pair, for a strategy version and for a check, stream recovery, a failed live poll, a Desk tile without candles, a failed portfolio poll, failed reads of the alerts, advisory positions and headlines, an alert rule notification, the phone message state, the reuse of an ended rule, the links of the rules card, a signal notification, notifications and a Runs row that change the page without a reload, a rejected proposal without a notification, the follow-through watches with their notification and link,
// strategy creation, coach replies and edit conflicts, the version comparison, unsaved strategy text and the scrolling of the Strategies page, the weekly strategy review, the agent choice of a new run, the filters of the runs list, a refused change of an agent, the reasons and totals of the paper trades, the pair of the Evaluation page, a new agent for the shown timeframe, and worker offline. The live and price routes are answered from
// fixtures/market-data.json inside the browser, the signal feed is empty, and the strategy scenarios stub each coach reply. The CI worker has no provider key and no claude
// binary, so an llm run fails and a claude-code run stays queued. A browser request to any host
// but 127.0.0.1 fails its scenario, so E2E_BASE_URL must use 127.0.0.1.
// The scenarios of the filters and forms that the copilot fills in read the names and values in internal/chat/pages.json.
//   E2E_BASE_URL         console origin (default http://127.0.0.1:13000)
//   E2E_OUT              failure artifacts: one screenshot per failing scenario and lines appended
//                        to failures.jsonl; nothing there is deleted, so the artifacts of the swing test stay
//   E2E_WORKER_PID_FILE  pid of the worker; the last scenario stops it
//   PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH  another WebKit build (default: the one Playwright pins)
// Exits non-zero on any failure. A missing browser is a failure, never a skip.
import { mkdirSync, readFileSync, appendFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';
import { webkit } from 'playwright';
import { expect } from 'playwright/test';
import { localInput } from '../lib/rule-text.ts';
import { replaceVoice } from './fixtures/voice.mjs';

const here = dirname(fileURLToPath(import.meta.url));
const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:13000';
const OUT = process.env.E2E_OUT ?? join(tmpdir(), 'console-e2e');
const WAIT_MS = 15000;
// no stored signal of a real pair may raise a notification in a scenario
const fixture = { 'GET /signals': { signals: [] }, ...JSON.parse(readFileSync(join(here, 'fixtures/market-data.json'), 'utf8')) };
// stubbed paths below /api/v1
const STUBBED = /^https?:\/\/[^/]+\/api\/v1\/(?:signals(?:\?|$)|instruments\/[^/]+\/(?:live|price)(?:\?|$))/;
const stubKey = (method, path) => `${method} ${path.replace(/^\/instruments\/[^/]+\//, '/instruments/*/')}`;
const STREAM = /\/api\/v1\/stream(?:\?|$)/;

const api = async (method, path, body) => {
  const res = await fetch(BASE + '/api/v1' + path, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`${method} ${path} answered ${res.status}: ${await res.text()}; read api.log in the failure artifact`);
  return res.json();
};

// every wait names the scenario, the expected text and the log to read
let current = '';
const see = async (locator, text, log, timeout = WAIT_MS) => {
  try {
    await locator.first().waitFor({ timeout });
  } catch {
    throw new Error(`${current}: "${text}" not shown within ${timeout} ms; read ${log} in the failure artifact`);
  }
};
const press = async (locator, text, log) => {
  await see(locator, text, log);
  await locator.first().click();
};

// waits until a text box or select holds the value; each try finds the field again, because the page can replace it
const holds = async (field, want, log) => {
  await see(field, want, log);
  await expect(field).toHaveValue(want, { timeout: WAIT_MS })
    .catch(async () => { throw new Error(`${current}: field holds "${await field.inputValue()}", want "${want}"; read ${log} in the failure artifact`); });
};

const GRILL = BASE + '/api/v1/strategies/grill';
const createStrategy = (name, prompt, baseVersion) => api('POST', `/strategies/${encodeURIComponent(name)}/versions`, { prompt, baseVersion, instrument: 'SMOKE/TEST', granularity: 'M5' });
const readStrategy = (name) => api('GET', `/strategies/${encodeURIComponent(name)}`);
const openStrategy = async (page, name, prompt) => {
  await page.goto(BASE + `/strategies?name=${encodeURIComponent(name)}`, { waitUntil: 'load' });
  const editor = page.getByRole('textbox', { name: 'Strategy prompt', exact: true });
  await holds(editor, prompt, 'api.log');
  return editor;
};
// opens the wizard, names the strategy and walks to the given step
// a scenario that holds the answer of the list passes listed = false
const wizardStep = async (page, name, last, query = '', listed = true) => {
  // the page requests its list only after hydration, and a click before that is lost
  await Promise.all([page.waitForRequest(BASE + '/api/v1/strategies'), page.goto(BASE + '/strategies' + query, { waitUntil: 'load' })]);
  // the button stands below the list, which pushes it down when it arrives; an empty list shows one sentence
  const card = page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'All strategies', exact: true }) });
  if (listed) await see(card.locator('li, p'), 'the list of strategies', 'api.log');
  await press(page.getByRole('button', { name: 'New strategy', exact: true }), 'New strategy', 'console.log');
  await page.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
  await page.getByRole('combobox', { name: 'Instrument', exact: true }).fill('SMOKE/TEST');
  await press(page.getByRole('option', { name: 'Smoke test, SMOKE/TEST', exact: true }), 'Smoke test, SMOKE/TEST', 'console.log');
  const steps = ['Style', 'Entry', 'Risk', 'Review'];
  for (const step of steps.slice(0, steps.indexOf(last) + 1)) await wizardMove(page, 'Next', step);
};
const wizardMove = async (page, button, step) => {
  await press(page.getByRole('button', { name: button, exact: true }), button, 'console.log');
  await see(page.locator('[aria-current="step"]', { hasText: step }), step, 'console.log');
};
// walks the wizard to its Review step and returns the prompt editor
const wizardReview = async (page, name, query, listed) => {
  await wizardStep(page, name, 'Review', query, listed);
  await press(page.getByText('Sharpen it with the coach (optional)', { exact: true }), 'Sharpen it with the coach', 'console.log');
  return page.getByRole('textbox', { name: 'Strategy prompt. You can edit it.', exact: true });
};

mkdirSync(OUT, { recursive: true });
const browser = await webkit.launch({ executablePath: process.env.PLAYWRIGHT_WEBKIT_EXECUTABLE_PATH });
let failed = 0;
const scenarios = [];
const scenario = (name, fn) => scenarios.push([name, fn]);

const copilotButton = (page) => page.getByRole('button', { name: 'Copilot', exact: true });
const copilot = (page) => page.getByRole('complementary', { name: 'Copilot', exact: true });
const messageField = (page) => copilot(page).getByRole('textbox', { name: 'Message', exact: true });
const conversation = (page) => copilot(page).getByRole('log', { name: 'Conversation', exact: true });
const sendButton = (page) => copilot(page).getByRole('button', { name: 'Send', exact: true });
// the button works only after hydration, so the click repeats until it shows the panel
const openCopilot = (page) => expect(async () => {
  if (!await copilot(page).isVisible()) await copilotButton(page).click();
  await expect(copilot(page)).toBeVisible({ timeout: 500 });
}).toPass({ timeout: WAIT_MS });
const openCopilotOn = async (page, path) => { await page.goto(BASE + path, { waitUntil: 'load' }); await openCopilot(page); };
const reopenCopilot = async (page) => { await copilot(page).getByRole('button', { name: 'Close', exact: true }).click(); await expect(copilot(page)).toBeHidden(); await openCopilot(page); };
const ask = async (page, text) => { await messageField(page).fill(text); await sendButton(page).click(); };
// changes the page without a reload
const goTo = async (page, path) => {
  await page.evaluate((p) => window.next.router.push(p), path);
  await page.waitForURL(BASE + path, { timeout: WAIT_MS });
};
// Answers the chat requests inside the page, one event after the other. `requests` gives their bodies, `running` tells whether one still
// waits, `send` adds events to one of them, and `fail` breaks its connection.
const holdChats = async (page) => {
  await page.addInitScript(() => {
    const real = window.fetch;
    window.chats = [];
    window.fetch = (url, init) => {
      if (url !== '/api/v1/chat') return real(url, init);
      const chat = { request: JSON.parse(init.body), running: true };
      const body = new ReadableStream({ start: (stream) => { chat.stream = stream; } });
      init.signal.addEventListener('abort', () => { chat.running = false; });
      window.chats.push(chat);
      return Promise.resolve(new Response(body));
    };
  });
  return {
    requests: () => page.evaluate(() => window.chats.map((c) => c.request)),
    running: (n) => page.evaluate((i) => window.chats[i].running, n),
    send: (n, ...events) => page.evaluate(([i, list]) => list.forEach((e) => window.chats[i].stream.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`))), [n, events]),
    fail: (n) => page.evaluate((i) => window.chats[i].stream.error(new TypeError('Load failed')), n),
  };
};
const FIRST_ANSWER = [{ type: 'thread', id: 'go:thread:e2e', title: 'First question' }, { type: 'turn', id: 'go:message:1' }, { type: 'delta', text: 'Part one' }];

scenario('an answer continues over two quick page changes, and each question carries only the chart of its own page', async (page) => {
  const chats = await holdChats(page);
  const url = BASE + '/api/v1/instruments/smoke-test?granularity=M5', chart = '/instruments/smoke-test?granularity=M5';
  await openCopilotOn(page, chart);
  await see(copilot(page).getByText('Smoke test, M5', { exact: true }), 'Smoke test, M5', 'console.log');
  await ask(page, 'First question');
  await chats.send(0, ...FIRST_ANSWER);
  await see(conversation(page).getByText('Part one', { exact: true }), 'Part one', 'console.log');
  const menu = page.getByRole('navigation', { name: 'Main' });
  await menu.getByRole('link', { name: 'Runs', exact: true }).click({ noWaitAfter: true });
  await menu.getByRole('link', { name: 'Portfolio', exact: true }).click();
  await page.waitForURL(BASE + '/portfolio', { timeout: WAIT_MS });
  await see(copilot(page).getByText('Sees Portfolio: balance, positions and closed trades', { exact: true }), 'the name of the last page', 'console.log');
  if (!await chats.running(0)) throw new Error(`${current}: the page change stopped the answer`);
  // a pick of the shown conversation in the history keeps its answer too
  await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: [{ id: 'go:thread:e2e', title: 'First question', instrument: 'SMOKE/TEST', granularity: 'M5', created_at: '2026-12-20T12:00:00Z', messages: 1, deletable: true }] } }));
  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  await press(copilot(page).getByRole('button', { name: /^First question/ }), 'the shown conversation in the history', 'console.log');
  await see(conversation(page).getByText('Part one', { exact: true }), 'Part one after the pick', 'console.log');
  if (!await chats.running(0)) throw new Error(`${current}: the pick of the shown conversation stopped its answer`);
  await chats.send(0, { type: 'done', reply: 'Part one and part two.' });
  await see(conversation(page).getByText('Part one and part two.', { exact: true }), 'the full answer', 'console.log');
  const done = [{ type: 'turn', id: 'go:message:2' }, { type: 'done', reply: 'Next.' }];
  await ask(page, 'On the Portfolio');
  await chats.send(1, ...done);
  // the next chart has not answered yet, and the panel does not take the earlier one
  let read = await heldBy(page, url, () => goTo(page, chart));
  await messageField(page).fill('On the chart');
  await see(copilot(page).getByText('Reading the chart of this page…', { exact: true }), 'Reading the chart', 'console.log');
  await messageField(page).press('Control+Enter');
  if (!await sendButton(page).isDisabled() || (await chats.requests()).length !== 2) throw new Error(`${current}: a question leaves before the page has its chart`);
  await read.fallback();
  await expect(sendButton(page)).toBeEnabled({ timeout: WAIT_MS });
  await sendButton(page).click();
  await chats.send(2, ...done);
  await goTo(page, '/instruments/wtico-usd?granularity=H1');
  await see(copilot(page).getByText(/, H1$/), 'the chart of WTICO/USD H1', 'api.log');
  await ask(page, 'On another chart');
  await chats.send(3, ...done);
  read = await heldBy(page, url, () => goTo(page, chart));
  await messageField(page).fill('After a failed read');
  if (!await sendButton(page).isDisabled()) throw new Error(`${current}: Send works before the failed read`);
  await read.fulfill({ status: 500, json: { error: 'read failed' } });
  await expect(sendButton(page)).toBeEnabled({ timeout: WAIT_MS });
  await sendButton(page).click();
  const sent = (await chats.requests()).map(({ tz, ...rest }) => rest);
  const on = (message, view, threadId = 'go:thread:e2e') => ({ message, ...view, threadId });
  const smoke = { page: 'instrument', instrument: 'SMOKE/TEST', granularity: 'M5' };
  const want = [on('First question', smoke, null), on('On the Portfolio', { page: 'portfolio' }), on('On the chart', smoke), on('On another chart', { page: 'instrument', instrument: 'WTICO/USD', granularity: 'H1' }), on('After a failed read', { page: 'instrument' })];
  expect(sent).toEqual(want);
});

scenario('each running tool call has its own mark, and it ends when this call ends', async (page) => {
  const chats = await holdChats(page);
  await openCopilotOn(page, '/portfolio');
  await ask(page, 'What is new?');
  const tool = (state, ...names) => names.map((name) => ({ type: 'tool', name, state }));
  const marks = conversation(page).getByRole('list', { name: 'Tools used', exact: true }).getByRole('listitem');
  await chats.send(0, { type: 'turn', id: 'go:message:1' }, ...tool('running', 'sentinel_news', 'fxempire_articles', 'fxempire_articles'));
  await expect(marks).toHaveText(['sentinel_news running', 'fxempire_articles running', 'fxempire_articles running'], { timeout: WAIT_MS });
  await chats.send(0, ...tool('done', 'fxempire_articles'));
  await expect(marks).toHaveText(['sentinel_news running', 'fxempire_articles done', 'fxempire_articles running']);
  await expect(conversation(page).getByText(/^Fetching data… \d+s$/)).toBeVisible();
  await chats.send(0, ...tool('done', 'sentinel_news'));
  await expect(marks).toHaveText(['sentinel_news done', 'fxempire_articles done', 'fxempire_articles running']);
  await chats.send(0, ...tool('done', 'fxempire_articles'));
  await expect(marks).toHaveText(['sentinel_news done', 'fxempire_articles done', 'fxempire_articles done']);
  await expect(conversation(page).getByText(/^Reading the results… \d+s$/)).toBeVisible();
});

scenario('the text of an answer shows while it is written, disappears with a call and with an error, and a screen reader gets the complete answer once', async (page) => {
  const chats = await holdChats(page), log = conversation(page), part = (text) => ({ type: 'delta', text });
  const text = (words) => log.getByText(words, { exact: true }), last = log.locator('.bubble').last();
  await openCopilotOn(page, '/portfolio');
  // what a screen reader can announce: the text that arrives while the log is not busy
  await log.evaluate((el) => {
    window.announced = [];
    new MutationObserver((changes) => {
      if (el.ariaBusy !== 'true') window.announced.push(...changes.flatMap((c) => c.type === 'childList' ? [...c.addedNodes] : [c.target]).map((n) => n.textContent));
    }).observe(el, { childList: true, characterData: true, subtree: true });
  });
  const announced = (words) => page.evaluate((w) => window.announced.filter((t) => t.includes(w)).length, words);
  await ask(page, 'What is new?');
  await chats.send(0, { type: 'turn', id: 'go:message:1' }, part('\n'));
  await expect(log.getByText('Delivery unconfirmed')).toHaveCount(0, { timeout: WAIT_MS });
  await expect(last.getByText(/^Thinking… \d+s$/), 'white space alone').toBeVisible();
  await expect(log).toHaveAttribute('aria-busy', 'false');
  await chats.send(0, part('Let me '), part('look.'));
  await expect(text('Let me look.')).toBeVisible({ timeout: WAIT_MS });
  await expect(log).toHaveAttribute('aria-busy', 'true');
  await chats.send(0, { type: 'tool', name: 'sentinel_news', state: 'running' });
  await expect(text('Let me look.')).toHaveCount(0);
  await expect(log).toHaveAttribute('aria-busy', 'false');
  await expect(last.getByText(/^Fetching data… \d+s$/)).toBeVisible();
  await chats.send(0, { type: 'tool', name: 'sentinel_news', state: 'done' }, part('Oil is '));
  await expect(text('Oil is')).toBeVisible();
  await chats.send(0, part('higher.'));
  await expect(text('Oil is higher.')).toBeVisible();
  expect(await announced('Oil is'), 'announcements of a part').toBe(0);
  await chats.send(0, { type: 'done', reply: 'Oil is higher.' });
  await expect(log).toHaveAttribute('aria-busy', 'false');
  await expect(text('Oil is higher.')).toBeVisible();
  expect(await announced('Oil is higher.'), 'announcements of the complete answer').toBe(1);
  expect(await announced('Let me'), 'announcements of the text before the call').toBe(0);

  // a late error removes the text, and the line of an opened page stays
  await ask(page, 'And gold?');
  await chats.send(1, { type: 'turn', id: 'go:message:3' }, opening('runs', '', 'Runs'), part('Gold is'));
  await expect(text('Gold is')).toBeVisible({ timeout: WAIT_MS });
  await chats.send(1, { type: 'error', error: 'chat failed' });
  const alert = copilot(page).getByRole('alert'), failed = 'chat failed Check Settings for an enabled OpenAI, OpenAI-compatible or Claude Code model.';
  await expect(alert).toHaveText(failed, { timeout: WAIT_MS });
  await expect(text('Gold is')).toHaveCount(0);
  await expect(last).toContainText('Opened Runs');
  await expect(log).toHaveAttribute('aria-busy', 'false');

  // a link of the text keeps the focus while the text grows, and the focus goes to the conversation when a call, the complete
  // answer or an error takes the link away
  const source = '[Source](https://example.com/)', link = last.getByRole('link', { name: 'Source', exact: true });
  const loses = async (n, event) => {
    await chats.send(n, part(source));
    await link.focus({ timeout: WAIT_MS });
    await chats.send(n, part(' and more'));
    await expect(text('Source and more')).toBeVisible();
    await expect(link, 'the link after more text').toBeFocused();
    await chats.send(n, event);
    await expect(log, `the focus after ${event.type}`).toBeFocused();
  };
  await ask(page, 'And the source?');
  await loses(2, { type: 'tool', name: 'sentinel_news', state: 'running' });
  await expect(link).toHaveCount(0);
  await loses(2, { type: 'done', reply: source });
  await expect(link).toBeVisible();
  await ask(page, 'And another one?');
  await loses(3, { type: 'error', error: 'chat failed' });

  // the error is the same after text before a call and without any text
  await ask(page, 'And silver?');
  await chats.send(4, part('Let me look.'), { type: 'tool', name: 'sentinel_news', state: 'running' }, { type: 'error', error: 'chat failed' });
  await expect(alert).toHaveText(failed, { timeout: WAIT_MS });
  await ask(page, 'And copper?');
  await chats.send(5, part('\n'), { type: 'error', error: 'chat failed' });
  await expect(alert).toHaveText(failed, { timeout: WAIT_MS });
});

scenario('the conversation follows the text of an answer only while the operator is at its end', async (page) => {
  const chats = await holdChats(page), log = conversation(page), lines = (n) => ({ type: 'delta', text: 'A line of the answer.\n\n'.repeat(n) });
  const frames = () => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))); // the scroll event has run
  for (const [width, height, scroller] of [[1440, 900, '.chat-log'], [844, 340, '.copilot-body']]) {
    const what = (when) => `${width} by ${height} px, ${when}`, box = page.locator('.copilot ' + scroller);
    const top = () => box.evaluate((el) => el.scrollTop), shown = (n) => expect(log.locator('.bubble').last().getByText('A line of the answer.', { exact: true })).toHaveCount(n, { timeout: WAIT_MS });
    // the distance from the end of the last answer to the lower edge of the part that shows
    const below = () => box.evaluate((el) => Math.round(document.querySelector('.chat-log').lastElementChild.getBoundingClientRect().bottom - el.getBoundingClientRect().bottom));
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/portfolio');
    await ask(page, 'First');
    await chats.send(0, { type: 'turn', id: 'go:message:1' }, lines(40));
    await shown(40);
    expect(await below(), what('at the end')).toBeLessThanOrEqual(1);
    await chats.send(0, lines(10));
    await shown(50);
    expect(await below(), what('after more text')).toBeLessThanOrEqual(1);
    await box.hover();
    await page.mouse.wheel(0, -200);
    await expect.poll(below, { message: what('scrolled up') }).toBeGreaterThan(100);
    let before;
    await expect.poll(async () => { before = await top(); await frames(); return await top() === before; }, { message: what('the wheel has stopped') }).toBe(true);
    await chats.send(0, lines(10));
    await shown(60);
    await frames();
    expect(await top(), what('while the operator reads above')).toBe(before);
    await chats.send(0, { type: 'done', reply: 'A line of the answer.\n\n'.repeat(61) });
    await shown(61);
    expect(await top(), what('after the end of the answer')).toBe(before);
    await box.evaluate((el) => el.scrollTo({ top: el.scrollHeight }));
    await ask(page, 'Second');
    await chats.send(1, { type: 'turn', id: 'go:message:3' }, lines(40));
    await shown(40);
    expect(await below(), what('at the end again')).toBeLessThanOrEqual(1);
    await box.evaluate((el) => el.scrollTo({ top: 0 }));
    await frames();
    await chats.send(1, { type: 'done', reply: 'Done.' });
    await expect(log.getByText('Done.', { exact: true })).toBeAttached();
    expect(await top(), what('at the start')).toBe(0);
    await ask(page, 'Third');
    await expect(log.getByText('Third', { exact: true })).toBeInViewport({ ratio: 1 });
  }
});

const suggestions = (page) => copilot(page).getByRole('group', { name: 'Questions about this page', exact: true }).getByRole('button');

scenario('the copilot names the data of each page, and a tap or a double click on a suggestion sends it once and keeps the typed text', async (page) => {
  const name = 'e2e-copilot';
  await createStrategy(name, 'Text of the copilot check.');
  const chats = await holdChats(page), sees = copilot(page).locator('.copilot-sees'), want = [];
  const questions = suggestions(page), answer = () => chats.send(want.length - 1, { type: 'turn', id: `go:message:${want.length}` }, { type: 'done', reply: `Answer ${want.length}` });
  const sent = async (what) => {
    await expect(messageField(page), what).toHaveValue('Typed.');
    expect((await chats.requests()).map(({ tz, ...rest }) => rest), `requests after ${what}`).toEqual(want);
  };
  const disabled = async (when) => { for (const q of await questions.all()) await expect(q, when).toBeDisabled(); };
  await openCopilotOn(page, '/');
  await messageField(page).fill('Typed.');
  for (const [path, line, view, question] of [
    ['/', 'Sees Desk: system state, bots and instrument names', { page: 'desk' }, 'Which bots are on?'],
    ['/instruments/smoke-test?granularity=M5', 'Sees Smoke test, M5: candles, signals and your standing rules', { page: 'instrument', instrument: 'SMOKE/TEST', granularity: 'M5' }, 'Explain the last signal'],
    ['/portfolio', 'Sees Portfolio: balance, positions and closed trades', { page: 'portfolio' }, 'Worst bot in the last trades?'],
    [`/strategies?name=${name}`, `Sees Strategies, ${name}: its active version and the list of all`, { page: 'strategies', id: name }, 'What are its weak points?'],
    ['/runs', 'Sees Runs: newest runs with proposal and check result', { page: 'runs' }, 'Which runs were rejected?'],
    ['/runs/1', 'Sees Run 1: its proposal, status and check result', { page: 'run', id: '1' }, 'Did it pass the check?'],
    ['/runs/coverage', 'Sees Missed decisions: newest runs with proposal and check result', { page: 'coverage' }, 'When did each agent run last?'],
    ['/alerts', 'Sees Alerts: alert rules and follow-through watches', { page: 'alerts' }, 'Which rule fired last?'],
    ['/bots', 'Sees Bots: system state, model spend and bots', { page: 'bots' }, 'Which bots are paused?'],
    ['/settings', 'Sees Settings: system state, model spend and bots, no other setting', { page: 'settings' }, 'How much of the daily cap is used?'],
    ['/catalogue', 'Catalogue: the copilot sees no data of this page', { page: 'catalogue' }, 'What does a supertrend flip mean?'],
  ]) {
    await goTo(page, path);
    await expect(sees).toHaveText(line, { timeout: WAIT_MS });
    await expect(questions).toHaveCount(3);
    if (want.length) {
      await disabled(`a suggestion on ${path} while the answer of the page before runs`);
      await answer();
    }
    await messageField(page).focus();
    await questions.nth(1).click();
    want.push({ message: question, ...view, threadId: null });
    await expect(conversation(page)).toBeFocused();
    await sent(`the tap on ${path}`);
  }
  await answer();
  await questions.first().dblclick();
  want.push({ message: 'What is a volume impulse?', page: 'catalogue', threadId: null });
  await expect(messageField(page)).not.toBeFocused(); // the second press meets a disabled button, so the browser focuses the panel
  await sent('the double click');
  await answer();
  await expect(questions.first()).toBeEnabled();
  const read = await heldBy(page, BASE + '/api/v1/instruments/smoke-test?granularity=M5', () => goTo(page, '/instruments/smoke-test?granularity=M5'));
  await see(copilot(page).getByText('Reading the chart of this page…', { exact: true }), 'Reading the chart', 'console.log');
  await disabled('a suggestion while the chart loads');
  await read.fallback();
  await expect(questions.first()).toBeEnabled({ timeout: WAIT_MS });
  // a new strategy has no text to see
  await goTo(page, `/strategies?name=${name}`);
  await expect(sees).toContainText(`Strategies, ${name}`, { timeout: WAIT_MS });
  await press(page.getByRole('button', { name: 'New strategy', exact: true }), 'New strategy', 'console.log');
  await expect(sees).toHaveText('Sees Strategies: active versions and their use');
  // an archived strategy has no active version, so the api would send no text of it
  await api('POST', `/strategies/${name}/archive`, { archived: true, baseVersion: 1 });
  await openCopilotOn(page, `/strategies?name=${name}`);
  await see(page.getByRole('heading', { name: `${name} · archived`, exact: true }), 'the archived strategy', 'api.log');
  await expect(sees).toHaveText('Sees Strategies: active versions and their use');
});

scenario('after a broken connection the question and the typed text stay, and the next question joins the same conversation', async (page) => {
  const chats = await holdChats(page);
  await openCopilotOn(page, '/portfolio');
  await ask(page, 'First question');
  await chats.send(0, ...FIRST_ANSWER);
  await see(conversation(page).getByText('Part one', { exact: true }), 'Part one', 'console.log');
  await messageField(page).fill('Next question');
  await chats.fail(0);
  await see(copilot(page).getByRole('alert').filter({ hasText: 'Load failed' }), 'Load failed', 'console.log');
  await see(conversation(page).getByText('First question', { exact: true }), 'First question', 'console.log');
  await holds(messageField(page), 'Next question', 'console.log');
  await sendButton(page).click();
  await chats.send(1, { type: 'turn', id: 'go:message:2' }, { type: 'done', reply: 'It works again.' });
  await see(conversation(page).getByText('It works again.', { exact: true }), 'It works again.', 'console.log');
  if ((await chats.requests())[1].threadId !== 'go:thread:e2e') throw new Error(`${current}: the next question starts another conversation`);
  if (await copilot(page).getByRole('alert').count()) throw new Error(`${current}: the error stays after the next answer`);
});

scenario('typed text stays when the page changes, the panel closes and the window passes 1024 px', async (page) => {
  await openCopilotOn(page, '/portfolio');
  await messageField(page).fill('Half a question');
  const kept = (after) => expect(messageField(page), after).toHaveValue('Half a question', { timeout: WAIT_MS });
  await goTo(page, '/runs');
  await kept('a page change');
  await reopenCopilot(page);
  await kept('closing and opening');
  await page.getByRole('link', { name: 'Missed decisions', exact: true }).focus();
  await page.setViewportSize({ width: 1000, height: 900 });
  // the focused link is behind the panel now
  await expect(copilot(page).getByRole('heading', { name: 'Copilot', exact: true })).toBeFocused();
  await kept('1000 px');
  await page.setViewportSize({ width: 1100, height: 900 });
  await kept('1100 px');
});

const replaceRecorder = (page) => page.addInitScript(() => {
  window.released = 0;
  Object.defineProperty(navigator, 'mediaDevices', { value: { getUserMedia: async () => ({ getTracks: () => [{ stop() { window.released++; } }] }) } });
  window.MediaRecorder = class { mimeType = 'audio/webm'; start() {} stop() { this.ondataavailable({ data: new Blob(['x']) }); void this.onstop(); } };
});

scenario('on a small phone and on one in landscape a tapped suggestion scrolls into view, and the message field stays wide with "Stop" and with "Transcribing…"', async (page) => {
  const chats = await holdChats(page), clip = Promise.withResolvers();
  await replaceRecorder(page);
  await page.route('**/api/v1/transcribe', async (route) => { await clip.promise; return route.fulfill({ json: { text: 'spoken' } }); });
  for (const [width, height] of [[320, 568], [844, 340]]) {
    const fits = async (names) => {
      const { inner, field, buttons } = await page.evaluate(() => {
        const panel = document.querySelector('.copilot'), { paddingLeft, paddingRight } = getComputedStyle(panel);
        const box = (el) => { const { left, right, top, bottom } = el.getBoundingClientRect(); return { name: el.textContent, left, right, top, bottom }; };
        return { inner: panel.clientWidth - parseFloat(paddingLeft) - parseFloat(paddingRight), field: box(panel.querySelector('textarea')), buttons: [...panel.querySelectorAll('.chat-form button')].map(box) };
      });
      const said = `${width} by ${height} px: ${JSON.stringify({ inner, field, buttons })}`;
      expect(buttons.map((b) => b.name), said).toEqual(names);
      expect(field.right - field.left, said).toBeGreaterThanOrEqual(Math.min(inner, 400));
      expect([field, ...buttons].every((b) => b.left >= 0 && b.top >= 0 && b.right <= width && b.bottom <= height), said).toBe(true);
      expect(buttons.every((b, i) => b.top === buttons[0].top && (!i || b.left - buttons[i - 1].right >= 8)), said).toBe(true);
    };
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/portfolio');
    await suggestions(page).first().click();
    await chats.send(0, { type: 'turn', id: 'go:message:1' }, { type: 'done', reply: 'A sentence of the answer. '.repeat(40) });
    await suggestions(page).nth(1).click();
    await expect(conversation(page).getByText('Worst bot in the last trades?', { exact: true })).toBeInViewport({ ratio: 1 });
    await fits(['Stop']);
    await chats.send(1, { type: 'turn', id: 'go:message:2' }, { type: 'done', reply: 'Next.' });
    for (const name of ['Start recording', 'Stop recording']) await press(copilot(page).getByRole('button', { name, exact: true }), name, 'console.log');
    await see(copilot(page).getByRole('button', { name: 'Transcribing…', exact: true }), 'Transcribing…', 'console.log');
    await fits(['Voice', 'Transcribing…', 'Send']);
  }
  clip.resolve();
});

// Answers the requests for suggestions inside the page, also after the console stopped waiting. `aborted` tells whether it did.
const holdSuggestions = async (page) => {
  await page.addInitScript(() => {
    const real = window.fetch;
    window.asks = [];
    window.fetch = (url, init) => {
      if (url !== '/api/v1/chat/suggestions') return real(url, init);
      return new Promise((answer) => { window.asks.push({ request: JSON.parse(init.body), signal: init.signal, answer }); });
    };
  });
  const requests = () => page.evaluate(() => window.asks.map((a) => a.request)), aborted = (n) => page.evaluate((i) => window.asks[i].signal.aborted, n);
  return {
    // waits for request n, counted from 0
    request: async (n, want) => {
      await expect.poll(async () => (await requests()).length, { message: `requests, for ${JSON.stringify(want)}`, timeout: WAIT_MS }).toBe(n + 1);
      const { tz, ...rest } = (await requests())[n];
      expect(tz).toBeTruthy();
      expect(rest).toEqual(want);
    },
    // a request would leave after 1 second
    none: async (total, when) => { await page.waitForTimeout(1500); expect((await requests()).length, `requests ${when}`).toBe(total); },
    aborted,
    stopped: (n, what) => expect.poll(() => aborted(n), { message: `${what} stops the request`, timeout: WAIT_MS }).toBe(true),
    reply: (n, suggestions, status = 200) => page.evaluate(([i, body, status]) => window.asks[i].answer(new Response(JSON.stringify(body), { status })), [n, status === 200 ? { suggestions } : { error: 'private' }, status]),
  };
};
const threeOf = (name) => [1, 2, 3].map((n) => `${name} ${n}?`);

scenario('the copilot shows its fixed questions first, then the suggestions of the model for the page and for the last answer', async (page) => {
  await replaceRecorder(page);
  const chats = await holdChats(page), asks = await holdSuggestions(page);
  await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: ['Other', 'Live'].map((title) => ({ id: `go:thread:${title.toLowerCase()}`, title, instrument: null, granularity: null, created_at: '2026-12-20T12:00:00Z', messages: 2, deletable: true })) } }));
  const stored = (...texts) => texts.map(([id, content], i) => ({ id, role: i % 2 ? 'assistant' : 'user', content }));
  await page.route(BASE + '/api/v1/chat/threads/*/messages', (route) => route.fulfill({ json: { messages: route.request().url().includes('live')
    ? stored(['go:message:7', 'Live 1'], ['go:message:8', 'Same answer.'], ['go:message:9', 'Live 2'], ['go:message:10', 'Same answer.']) : stored(['m1', 'Earlier'], ['m2', 'The stored answer.']) } }));
  const shows = (texts, when) => expect(suggestions(page), when).toHaveText(texts, { timeout: WAIT_MS });
  const keeps = async (texts, when) => { await page.waitForTimeout(300); await shows(texts, when); await expect(copilot(page).getByRole('alert'), when).toHaveCount(0); };
  const fixed = { portfolio: ['How did the last trades go?', 'Worst bot in the last trades?', 'Explain the last trade'], alerts: ['Which rules can still fire?', 'Which rule fired last?', 'How did the last watch end?'],
    runs: ['What did the last runs propose?', 'Which runs were rejected?', 'Did any run fail?'] };
  await openCopilotOn(page, '/portfolio');
  await shows(fixed.portfolio, 'after the opening');
  await asks.request(0, { page: 'portfolio', threadId: null });
  await copilot(page).getByRole('button', { name: 'Close', exact: true }).click();
  await asks.stopped(0, 'the closed panel');
  await asks.reply(0, threeOf('Late'));
  await asks.none(1, 'with a closed panel');
  await openCopilot(page);
  await asks.request(1, { page: 'portfolio', threadId: null });
  await shows(fixed.portfolio, 'while the request runs');
  await asks.reply(1, threeOf('Portfolio'));
  await shows(threeOf('Portfolio'), 'after the reply');

  // a reply for the page before is dropped, and an error or a reply of another form changes nothing
  await goTo(page, '/alerts');
  await shows(fixed.alerts, 'on another page');
  await asks.request(2, { page: 'alerts', threadId: null });
  await goTo(page, '/runs');
  await shows(fixed.runs, 'on the third page');
  await asks.stopped(2, 'the page change');
  await asks.reply(2, threeOf('Late'));
  await keeps(fixed.runs, 'after a late reply');
  await asks.request(3, { page: 'runs', threadId: null });
  await asks.reply(3, null, 503);
  await keeps(fixed.runs, 'after an error');
  await goTo(page, '/portfolio');
  await shows(threeOf('Portfolio'), 'on the way back');
  await asks.none(4, 'for a page that has its suggestions and after an error');
  await goTo(page, '/alerts');
  await asks.request(4, { page: 'alerts', threadId: null });
  await asks.reply(4, ['One?', 2, 'Three?']);
  await keeps(fixed.alerts, 'after a reply of another form');

  // a running answer keeps the present ones, and its end asks once, also when it gives the conversation its id
  await goTo(page, '/portfolio');
  await suggestions(page).first().click();
  expect((await chats.requests()).map((r) => r.message), 'a suggestion of the model is sent as a question').toEqual(['Portfolio 1?']);
  await chats.send(0, ...FIRST_ANSWER);
  await see(conversation(page).getByText('Part one', { exact: true }), 'Part one', 'console.log');
  await asks.none(5, 'while an answer runs');
  await shows(threeOf('Portfolio'), 'while the answer runs');
  await chats.send(0, { type: 'done', reply: 'Part one and two.' });
  await asks.request(5, { page: 'portfolio', threadId: 'go:thread:e2e' });
  await shows(threeOf('Portfolio'), 'until the ones of the answer arrive');
  await suggestions(page).nth(1).focus();
  await asks.reply(5, threeOf('Unwanted'));
  await keeps(threeOf('Portfolio'), 'while the focus is on one');
  await expect(suggestions(page).nth(1)).toBeFocused();
  await messageField(page).focus();
  await asks.none(6, 'after a dropped reply');
  await ask(page, 'Next');
  await chats.send(1, { type: 'turn', id: 'go:message:2' }, { type: 'done', reply: 'Second answer.' });
  await asks.request(6, { page: 'portfolio', threadId: 'go:thread:e2e' });
  await asks.reply(6, threeOf('Answer'));
  await shows(threeOf('Answer'), 'after the answer');

  // a stopped and a failed answer
  await ask(page, 'Stop this');
  await chats.send(2, { type: 'turn', id: 'go:message:3' }, { type: 'delta', text: 'Half' });
  await see(conversation(page).getByText('Half', { exact: true }), 'Half', 'console.log');
  await copilot(page).getByRole('button', { name: 'Stop', exact: true }).click();
  await see(conversation(page).getByText('(stopped)', { exact: true }), '(stopped)', 'console.log');
  await asks.none(7, 'after a stopped answer');
  await ask(page, 'This fails');
  await chats.send(3, { type: 'turn', id: 'go:message:4' }, { type: 'delta', text: 'Broken' });
  await chats.fail(3);
  await see(copilot(page).getByRole('alert').filter({ hasText: 'Load failed' }), 'Load failed', 'console.log');
  await asks.none(7, 'after a failed answer');
  await shows(threeOf('Answer'), 'after a stopped and a failed answer');

  // an answer that opens a page causes one request, and a reply for the conversation before is dropped
  await askOpen(page, chats, 4, opening('runs', '', 'Runs'));
  await isOn(page, '/runs');
  await shows(fixed.runs, 'on the opened page');
  await asks.none(7, 'on the opened page before the answer ends');
  await finish(page, chats, 4);
  await asks.request(7, { page: 'runs', threadId: 'go:thread:e2e' });
  await copilot(page).getByRole('button', { name: 'New conversation', exact: true }).click();
  await asks.stopped(7, 'another conversation');
  await asks.reply(7, threeOf('Late'));
  await keeps(fixed.runs, 'in a new conversation');
  await asks.none(8, 'for the same page without a message');

  // a first question that is stopped leaves the suggestions of the start, which know nothing of its conversation
  await goTo(page, '/catalogue');
  await ask(page, 'Stop the first');
  await chats.send(5, { type: 'thread', id: 'go:thread:stopped', title: 'Stop the first' }, { type: 'turn', id: 'go:message:6' }, { type: 'delta', text: 'Begun' });
  await see(conversation(page).getByText('Begun', { exact: true }), 'Begun', 'console.log');
  await copilot(page).getByRole('button', { name: 'Stop', exact: true }).click();
  await asks.request(8, { page: 'catalogue', threadId: null });
  await asks.reply(8, threeOf('Catalogue'));
  await shows(threeOf('Catalogue'), 'after a stopped first question');
  await copilot(page).getByRole('button', { name: 'New conversation', exact: true }).click();
  await shows(threeOf('Catalogue'),'in a new conversation on the same page');
  await asks.none(9, 'for the same start');

  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  await copilot(page).getByRole('button', { name: /^Other/ }).click();
  await see(conversation(page).getByText('The stored answer.', { exact: true }), 'The stored answer.', 'console.log');
  await asks.request(9, { page: 'catalogue', threadId: 'go:thread:other' });

  // a dictation neither stops a request nor causes one
  await press(copilot(page).getByRole('button', { name: 'Start recording', exact: true }), 'Start recording', 'console.log');
  await see(copilot(page).getByRole('button', { name: 'Stop recording', exact: true }), 'Stop recording', 'console.log');
  expect(await asks.aborted(9), 'a dictation stops the request').toBe(false);
  await asks.reply(9, threeOf('Other'));
  await shows(threeOf('Other'), 'after the opening of another conversation');
  await asks.none(10, 'during a dictation');

  // each answer asks, also with the text of the one before, and the way back through the history asks for none of them again
  await copilot(page).getByRole('button', { name: 'New conversation', exact: true }).click();
  for (const n of [1, 2]) {
    await ask(page, `Live ${n}`);
    await chats.send(5 + n, ...(n === 1 ? [{ type: 'thread', id: 'go:thread:live', title: 'Live' }] : []), { type: 'turn', id: `go:message:${5 + 2 * n}` }, { type: 'done', reply: 'Same answer.' });
    await asks.request(9 + n, { page: 'catalogue', threadId: 'go:thread:live' });
    await asks.reply(9 + n, threeOf(`Live ${n}`));
    await shows(threeOf(`Live ${n}`), `after answer ${n} of the live conversation`);
  }
  for (const [title, answer, want] of [['Other', 'The stored answer.', 'Other'], ['Live', 'Same answer.', 'Live 2']]) {
    await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
    await copilot(page).getByRole('button', { name: new RegExp(`^${title}`) }).click();
    await see(conversation(page).getByText(answer, { exact: true }), answer, 'console.log');
    await shows(threeOf(want), `after the return to ${title}`);
  }
  await asks.none(12, 'after the return to a conversation');
});

scenario('voice and a loading chart cause no suggestions until they end', async (page) => {
  const asks = await holdSuggestions(page), voice = await replaceVoice(page), smoke = { page: 'instrument', instrument: 'SMOKE/TEST', granularity: 'M5' };
  await page.goto(BASE + '/catalogue', { waitUntil: 'load' });
  const read = await heldBy(page, BASE + '/api/v1/instruments/smoke-test?granularity=M5', () => goTo(page, '/instruments/smoke-test?granularity=M5'));
  await openCopilot(page);
  await asks.none(0, 'while the chart loads');
  await read.fallback();
  await asks.request(0, { ...smoke, threadId: null });
  await voice.start();
  await voiceIs(page, 'Listening');
  await asks.stopped(0, 'voice');
  await asks.reply(0, threeOf('Late'));
  await voice.get(question('How is gold?', 'instrument', 'SMOKE/TEST M5'), { type: 'thread', id: 'go:thread:e2e', title: 'Gold' }, { type: 'turn', id: 'go:message:1' }, { type: 'done', reply: 'Gold is up.' });
  await see(conversation(page).getByText('Gold is up.', { exact: true }), 'the spoken answer', 'console.log');
  await asks.none(1, 'during voice');
  await expect(suggestions(page)).toHaveCount(0);
  await inVoice(page, 'Stop voice').click();
  await asks.request(1, { ...smoke, threadId: 'go:thread:e2e' });
  await expect(suggestions(page)).toHaveText(['What is the setup here?', 'Explain the last signal', 'What would change this view?']);
  await asks.reply(1, threeOf('Gold'));
  await expect(suggestions(page)).toHaveText(threeOf('Gold'));
});

scenario('three suggestions of 40 characters fit on a small phone and on one in landscape', async (page) => {
  const long = ['How far is the gold price from the stop?', 'Which of my bots lost the most this week', 'W'.repeat(40)];
  expect(long.map((q) => q.length)).toEqual([40, 40, 40]);
  await page.route(BASE + '/api/v1/chat/suggestions', (route) => route.fulfill({ json: { suggestions: long } }));
  for (const [width, height] of [[320, 568], [844, 340]]) {
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/portfolio');
    await expect(suggestions(page)).toHaveText(long, { timeout: WAIT_MS });
    for (const q of await suggestions(page).all()) {
      await q.scrollIntoViewIfNeeded();
      await expect(q).toBeInViewport({ ratio: 1 });
    }
    const wide = await page.evaluate(() => [document.documentElement, ...document.querySelectorAll('.copilot, .copilot *')].filter((el) => !el.matches('.sr-only') && el.clientWidth && el.scrollWidth > el.clientWidth).map((el) => el.outerHTML.slice(0, 100)));
    expect(wide, `wider than its box at ${width} by ${height} px`).toEqual([]);
    for (const b of [messageField(page), sendButton(page)]) await expect(b).toBeInViewport({ ratio: 1 });
  }
});

scenario('a voice recording continues over a page change and ends with the panel', async (page) => {
  await replaceRecorder(page);
  let clips = 0, answer = Promise.withResolvers();
  await page.route('**/api/v1/transcribe', async (route) => { clips++; await answer.promise; return route.fulfill({ json: { text: 'spoken words' } }); });
  await openCopilotOn(page, '/portfolio');
  const mic = (name) => copilot(page).getByRole('button', { name, exact: true });
  const filter = page.getByRole('combobox', { name: 'Filter by instrument', exact: true });
  const questions = (state, when) => expect(suggestions(page).and(page.locator(`:${state}`)), `${state} suggestions ${when}`).toHaveCount(3);
  const record = async () => {
    await questions('enabled', 'before a recording');
    await press(mic('Start recording'), 'Start recording', 'console.log');
    await see(mic('Stop recording'), 'Stop recording', 'console.log');
    await questions('disabled', 'during a recording');
  };
  await record();
  await goTo(page, '/runs');
  await press(mic('Stop recording'), 'Stop recording after the page change', 'console.log');
  await see(mic('Transcribing…'), 'Transcribing…', 'console.log');
  await questions('disabled', 'during the transcription');
  await filter.focus().then(answer.resolve); // the text arrives while the operator uses the page
  await holds(messageField(page), 'spoken words', 'console.log');
  await expect(filter).toBeFocused();
  await record();
  if (await page.evaluate(() => window.released) !== 1) throw new Error(`${current}: the second recording does not hold the microphone`);
  await copilot(page).getByRole('button', { name: 'Close', exact: true }).click();
  await page.waitForFunction(() => window.released === 2, null, { timeout: WAIT_MS });
  await expect(copilot(page)).toBeHidden();
  await openCopilot(page);
  await record();
  await press(mic('Stop recording'), 'Stop recording in the opened panel', 'console.log');
  await holds(messageField(page), 'spoken words spoken words', 'console.log');
  await expect(messageField(page)).toBeFocused();
  await questions('enabled', 'after the text arrived');
  if (clips !== 2) throw new Error(`${current}: ${clips} clips were sent, want two`);
});

scenario('the history lists the conversations with their label, opens them and deletes one after a question', async (page) => {
  const row = (id, title, instrument, granularity, deletable) => ({ id, title, instrument, granularity, created_at: '2026-12-20T12:00:00Z', messages: 2, deletable });
  let threads = [row('go:thread:3', 'Without a chart', null, null, true), row('go:thread:2', 'On a chart', 'WTICO/USD', 'M5', true), row('thread:1', 'Imported', null, null, false)], reads = 0;
  await page.route(BASE + '/api/v1/chat/threads', (route) => { reads++; return route.fulfill({ json: { threads } }); });
  await page.route(BASE + '/api/v1/chat/threads/*/messages', (route) => {
    const id = decodeURIComponent(new URL(route.request().url()).pathname.split('/').at(-2));
    return route.fulfill({ json: { messages: [{ id: 'm1', role: 'user', content: `Question of ${id}` }, { id: 'm2', role: 'assistant', content: `Answer of ${id}` }] } });
  });
  await page.route(BASE + '/api/v1/chat/threads/go%3Athread%3A2/messages', (route) => route.fulfill({ status: 500, json: { error: 'read failed' } }), { times: 1 });
  const deleted = [], refused = { status: 500, json: { error: 'delete failed' } }, done = { json: { ok: true } };
  let answer = Promise.withResolvers();
  answer.resolve(refused);
  await page.route(BASE + '/api/v1/chat/threads/*', async (route) => { deleted.push(`${route.request().method()} ${new URL(route.request().url()).pathname}`); return route.fulfill(await answer.promise); });
  await openCopilotOn(page, '/portfolio');
  const history = copilot(page).getByRole('button', { name: 'History', exact: true }), list = copilot(page).getByRole('list', { name: 'Conversations', exact: true });
  await history.click();
  await see(list, 'the list of conversations', 'console.log');
  const rows = (await list.getByRole('listitem').allInnerTexts()).map((text) => text.replace(/\s+/g, ' '));
  expect(rows).toEqual(['Without a chart No instrument · Dec 20 Delete', 'On a chart WTICO/USD M5 · Dec 20 Delete', 'Imported No instrument · Dec 20']);
  for (const { id, title } of threads) {
    await list.getByRole('button', { name: new RegExp(`^${title}`) }).click();
    if (id === 'go:thread:2') await press(copilot(page).getByRole('button', { name: 'Retry conversation', exact: true }), 'Retry conversation', 'console.log');
    await see(conversation(page).getByText(`Answer of ${id}`, { exact: true }), `Answer of ${id}`, 'console.log');
    await expect(history).toBeFocused();
    await history.click();
  }
  // Escape closes only the dialog above the panel
  const remove = list.getByRole('button', { name: 'Delete On a chart', exact: true }), dialog = page.getByRole('dialog', { name: 'Delete this conversation?', exact: true });
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    await remove.click();
    await see(dialog.getByText('“On a chart”'), 'the question of the dialog', 'console.log');
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(copilot(page)).toBeVisible();
    await expect(remove).toBeFocused();
    if (deleted.length) throw new Error(`${current}: Escape sent ${deleted}`);
  }
  const confirm = async (button) => { await button.click(); await dialog.getByRole('button', { name: 'Delete', exact: true }).click(); };
  const readOnce = async (after, total, left) => { await expect.poll(() => reads, { message: `one read of the list, after ${after}`, timeout: WAIT_MS }).toBe(total); await expect(list.getByRole('listitem')).toHaveCount(left); };
  // a failed deletion reads the list again, and the keyboard stays in the panel
  const earlier = reads;
  await confirm(remove);
  await see(copilot(page).getByRole('alert').filter({ hasText: 'delete failed' }), 'delete failed', 'console.log');
  await readOnce('the failed deletion', earlier + 1, 3);
  await expect(history).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(copilot(page)).toBeHidden();
  await openCopilot(page);
  answer = Promise.withResolvers();
  await confirm(remove);
  // a list that is read during the deletion could show the row again
  await expect(history).toBeDisabled();
  const before = reads;
  await reopenCopilot(page);
  await expect(list.getByRole('listitem')).toHaveCount(3);
  expect(reads, 'reads of the list during the deletion').toBe(before);
  threads = threads.filter(({ id }) => id !== 'go:thread:2');
  answer.resolve(done);
  await readOnce('the deletion', before + 1, 2);
  await expect(history).toBeFocused();
  // the end of a deletion leaves the focus in the menu and in the page beside the panel
  const link = page.getByRole('navigation', { name: 'Main', exact: true }).getByRole('link', { name: 'Runs', exact: true });
  for (const [beside, result, left] of [[link, refused, 2], [page.getByRole('button', { name: 'Reset paper balance', exact: true }), done, 1]]) {
    answer = Promise.withResolvers();
    await confirm(list.getByRole('button', { name: 'Delete Without a chart', exact: true }));
    await expect(history).toBeDisabled();
    await beside.focus();
    await expect(beside).toBeFocused();
    threads = threads.slice(-left);
    answer.resolve(result);
    await readOnce(`the deletion that leaves ${left}`, before + 4 - left, left);
    await expect(history).toBeEnabled();
    await expect(beside).toBeFocused();
  }
  expect(deleted).toEqual([2, 2, 3, 3].map((n) => `DELETE /api/v1/chat/threads/go%3Athread%3A${n}`));
});

scenario('the keyboard opens and closes the copilot, and in a small window it stays inside', async (page) => {
  const outside = () => page.evaluate(() => { const el = document.activeElement; return el.closest('.nav, .page') ? el.outerHTML.slice(0, 100) : ''; });
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    const button = copilotButton(page), log = conversation(page);
    await openCopilotOn(page, '/portfolio'); // the page is ready for the keyboard after it
    await copilot(page).getByRole('button', { name: 'Close', exact: true }).click();
    await expect(button).toBeFocused();
    await expect(button).toHaveAttribute('aria-expanded', 'false');
    await page.keyboard.press('Enter');
    await expect(width === 390 ? copilot(page).getByRole('heading', { name: 'Copilot', exact: true }) : messageField(page)).toBeFocused();
    await expect(page.locator('.copilot-button')).toHaveAttribute('aria-expanded', 'true');
    for (const name of ['New conversation', 'History', 'Close']) await expect(copilot(page).getByRole('button', { name, exact: true })).toBeVisible();
    await expect(log).toHaveAttribute('aria-live', 'polite');
    for (let i = 0; width === 390 && i < 12; i++) {
      await page.keyboard.press(process.platform === 'darwin' ? 'Alt+Tab' : 'Tab');
      if (i === 2) await expect(copilot(page).getByRole('button', { name: 'Close', exact: true })).toBeFocused(); // after New and History
      if (i === 3) await expect(log).toBeFocused(); // so that the keyboard can scroll a long answer
      const at = await outside();
      if (at) throw new Error(`${current}: Tab ${i + 1} reaches ${at} behind the panel`);
    }
    await messageField(page).focus();
    await page.keyboard.press('Escape');
    await expect(copilot(page)).toBeHidden();
    await expect(button).toBeFocused();
  }
  // Escape in the page beside the panel does not close it
  await page.keyboard.press('Enter');
  await page.getByRole('button', { name: 'Reset paper balance', exact: true }).focus();
  await page.keyboard.press('Escape');
  await expect(copilot(page)).toBeVisible();
});

// Replaces the visual viewport, which the keyboard of a phone makes lower. The result changes it and sends `event`.
const replaceView = async (page, width, height) => {
  await page.addInitScript((size) => {
    const view = Object.assign(new EventTarget(), { ...size, offsetTop: 0, offsetLeft: 0, scale: 1 });
    Object.defineProperty(window, 'visualViewport', { value: view });
  }, { width, height });
  await page.setViewportSize({ width, height });
  return (change, event = 'resize') => page.evaluate(([to, name]) => { Object.assign(window.visualViewport, to); window.visualViewport.dispatchEvent(new Event(name)); }, [change, event]);
};

scenario('the message field and Send stay above the keyboard of a phone', async (page) => {
  const view = await replaceView(page, 390, 844);
  await openCopilotOn(page, '/portfolio');
  const parts = async () => [await messageField(page).boundingBox(), await sendButton(page).boundingBox()];
  const before = await parts();
  await view({ height: 420, offsetTop: 60 });
  const after = await parts(), said = JSON.stringify({ before, after });
  if (!before.every((b) => b.y > 480)) throw new Error(`${current}: without the keyboard the parts are not at the lower edge, so this proves nothing: ${said}`);
  if (!after.every((b) => b.y >= 60 && b.y + b.height <= 480 && b.height >= 40)) throw new Error(`${current}: ${said}`);
});

const opening = (page, id = '', label = page) => ({ type: 'open', page, id, label });
const SMOKE = opening('instrument', 'SMOKE/TEST M5', 'Smoke test, M5');
const isOn = (page, path) => page.waitForURL(BASE + path, { timeout: WAIT_MS });
const line = (page) => conversation(page).locator('.opened').last();
const backTo = (page, name) => line(page).getByRole('button', { name: `Back to ${name}`, exact: true });
const leaves = (page) => page.getByRole('dialog', { name: 'Leave this page?', exact: true });
// asks question n, whose answer opens a page and stays unfinished
const askOpen = async (page, chats, n, event) => {
  await ask(page, `Question ${n}`);
  await chats.send(n, { type: 'turn', id: `go:message:${n}` }, event);
};
const finish = async (page, chats, n) => {
  await chats.send(n, { type: 'done', reply: `Answer ${n}.` });
  await see(conversation(page).getByText(`Answer ${n}.`, { exact: true }), `Answer ${n}.`, 'console.log');
};
// a wrong page change would follow within this time
const staysOn = async (page, path) => { await page.waitForTimeout(500); expect(page.url()).toBe(BASE + path); };

scenario('the copilot opens a chart before the answer ends, and the way back leads to the page where the operator was then', async (page) => {
  const chats = await holdChats(page), before = '/instruments/wtico-usd?granularity=H1';
  await openCopilotOn(page, '/portfolio');
  await ask(page, 'Show me the silver chart');
  await goTo(page, before); // the question came from the Portfolio
  await see(copilot(page).locator('.copilot-sees', { hasText: ', H1:' }), 'the chart of WTICO/USD H1', 'api.log');
  const name = (await copilot(page).locator('.copilot-sees strong').textContent());
  await markWindow(page);
  await chats.send(0, ...FIRST_ANSWER, SMOKE);
  await isOn(page, '/instruments/smoke-test?granularity=M5');
  await expect(line(page)).toHaveText(`Opened Smoke test, M5Back to ${name}`);
  await expect(copilot(page).locator('.copilot-sees')).toContainText('Sees Smoke test, M5', { timeout: WAIT_MS });
  expect(await chats.running(0), 'the answer runs').toBe(true);
  await finish(page, chats, 0);
  await backTo(page, name).click();
  await isOn(page, before);
  await sameLoad(page, 'the copilot');
  await expect(copilot(page)).toBeVisible();
  // the shown chart needs no change of the page
  await askOpen(page, chats, 1, opening('instrument', 'WTICO/USD H1', name));
  await expect(line(page)).toHaveText(`Opened ${name}`);
  await finish(page, chats, 1);
  // it also stays when another timeframe or another page still loads
  const { runs: [{ id }] } = await api('GET', '/runs?limit=1');
  const chart = '/instruments/smoke-test?granularity=H1', title = 'Smoke test, H1';
  await goTo(page, chart);
  await expect(copilot(page).locator('.copilot-sees strong')).toHaveText(title, { timeout: WAIT_MS });
  await see(page.locator('.chart-card svg[role="img"]'), 'the chart', 'console.log');
  const changes = [[BASE + '/api/v1/instruments/smoke-test?granularity=M5', () => page.getByRole('button', { name: /^M5/ }).click()],
    [new RegExp(`/runs/${id}\\?.*_rsc=`), () => page.evaluate((path) => window.next.router.push(path), `/runs/${id}`)]];
  await page.setViewportSize({ width: 1440, height: 600 }); // the page scrolls, and the panel stands beside it
  for (const [i, [url, act]] of changes.entries()) {
    const read = await heldBy(page, url, act);
    const at = await page.evaluate(() => { scrollTo(0, 200); return scrollY; });
    expect(at, 'the page is scrolled down').toBeGreaterThan(0);
    await askOpen(page, chats, 2 + i, opening('instrument', 'SMOKE/TEST H1', title));
    await expect(line(page)).toHaveText(`Opened ${title}`);
    await read.continue();
    await staysOn(page, chart);
    expect(await page.evaluate(() => scrollY), 'the scroll position').toBe(at);
    await expect(copilot(page).locator('.copilot-sees strong')).toHaveText(title);
    await finish(page, chats, 2 + i);
  }
  // while another timeframe loads, the way back names and opens the shown one
  const read = await heldBy(page, ...changes[0]);
  await askOpen(page, chats, 4, opening('runs', '', 'Runs'));
  await isOn(page, '/runs');
  await read.continue();
  await finish(page, chats, 4);
  await backTo(page, title).click();
  await isOn(page, chart);
  await expect(copilot(page).locator('.copilot-sees strong')).toHaveText(title, { timeout: WAIT_MS });
  // a broken connection keeps the way back, and no tool seems to run
  await askOpen(page, chats, 5, opening('runs', '', 'Runs'));
  await isOn(page, '/runs');
  await chats.send(5, { type: 'tool', name: 'sentinel_news', state: 'running' });
  const tools = conversation(page).getByRole('list', { name: 'Tools used', exact: true });
  await see(tools, 'the running tool', 'console.log');
  await chats.fail(5);
  await see(copilot(page).getByRole('alert').filter({ hasText: 'Load failed' }), 'Load failed', 'console.log');
  await expect(tools).toHaveCount(0);
  await backTo(page, title).click();
  await isOn(page, chart);
});

scenario('the copilot opens each page of the map, another timeframe and another strategy, and refuses other events', async (page) => {
  const [one, two] = ['e2e-open-one', 'e2e-open-two'];
  for (const name of [one, two]) await createStrategy(name, `Text of ${name}.`);
  const map = JSON.parse(readFileSync(join(here, '../../internal/chat/pages.json'), 'utf8'));
  const { runs: [{ id: run }] } = await api('GET', '/runs?limit=1');
  const ids = { instrument: 'SMOKE/TEST M5', run: String(run) };
  const paths = { desk: '/', instrument: '/instruments/smoke-test?granularity=M5', run: `/runs/${run}`, coverage: '/runs/coverage' };
  const chats = await holdChats(page), sees = copilot(page).locator('.copilot-sees');
  const visits = map.map(({ name, title }) => [opening(name, ids[name], title), paths[name] ?? `/${name}`]);
  visits.push([SMOKE, paths.instrument], [opening('instrument', 'SMOKE/TEST H1', 'Smoke test, H1'), '/instruments/smoke-test?granularity=H1', 'Smoke test, H1'],
    [opening('strategies', one, `Strategies, ${one}`), `/strategies?name=${one}`, `Strategies, ${one}`], [opening('strategies', two, `Strategies, ${two}`), `/strategies?name=${two}`, `Strategies, ${two}`]);
  await openCopilotOn(page, '/catalogue');
  await markWindow(page);
  let n = 0;
  for (const [event, path, seen = event.page === 'run' ? `Run ${run}` : event.page === 'instrument' ? 'Smoke test, M5' : event.label] of visits) {
    await askOpen(page, chats, n, event);
    await isOn(page, path);
    await expect(line(page)).toContainText(`Opened ${event.label}`);
    await expect(sees).toContainText(seen, { timeout: WAIT_MS });
    await finish(page, chats, n++);
  }
  await holds(promptBox(page), `Text of ${two}.`, 'api.log');
  // a tap in the list leaves the address, and the way back still names and opens the strategy that was open
  await listRow(page, one).click();
  await expect(sees).toContainText(`Strategies, ${one}`, { timeout: WAIT_MS });
  await askOpen(page, chats, n, opening('strategies', two, `Strategies, ${two}`));
  await holds(promptBox(page), `Text of ${two}.`, 'api.log');
  await finish(page, chats, n++);
  await backTo(page, `Strategies, ${one}`).click();
  await holds(promptBox(page), `Text of ${one}.`, 'api.log');
  await sameLoad(page, 'the copilot');
  for (const event of [opening('orders'), opening('https://example.com/'), opening('run', '../settings'), opening('instrument', 'SMOKE/TEST')]) {
    await askOpen(page, chats, n++, event);
    await see(copilot(page).getByRole('alert').filter({ hasText: 'Invalid chat event.' }), 'Invalid chat event.', 'console.log');
    await staysOn(page, `/strategies?name=${one}`);
  }
  // the strategies that the copilot opened on the page are no steps of the browser history
  await page.goBack();
  await isOn(page, '/instruments/smoke-test?granularity=H1');
  await expect(sees).toContainText('Smoke test, H1', { timeout: WAIT_MS });
  // the list read of the page itself ends first, and the strategy of the copilot still opens
  const list = BASE + '/api/v1/strategies', reads = [];
  await goTo(page, '/catalogue');
  await page.route(list, (route) => { reads.push(route); });
  await goTo(page, '/strategies');
  await expect.poll(() => reads.length, { timeout: WAIT_MS }).toBe(1);
  await askOpen(page, chats, n, opening('strategies', two, `Strategies, ${two}`));
  await expect.poll(() => reads.length, { timeout: WAIT_MS }).toBe(2);
  await reads[0].continue();
  await see(page.getByRole('button', { name: /^Unused \([1-9]/ }), 'the list of the first read', 'api.log');
  await reads[1].continue();
  await holds(promptBox(page), `Text of ${two}.`, 'api.log');
  await page.unroute(list);
  await finish(page, chats, n++);
  // the way back opens a tapped strategy without an active version, which the address does not name
  await api('POST', `/strategies/${two}/archive`, { archived: true, baseVersion: 1 });
  await goTo(page, '/catalogue');
  await goTo(page, '/strategies');
  await press(page.getByRole('button', { name: /^Archived \([1-9]/ }), 'Archived', 'api.log');
  await press(listRow(page, two), two, 'api.log');
  const heading = page.getByRole('heading', { name: `${two} · archived`, exact: true });
  await see(heading, 'the archived strategy', 'api.log');
  await askOpen(page, chats, n, opening('runs', '', 'Runs'));
  await isOn(page, '/runs');
  await finish(page, chats, n++);
  await backTo(page, 'Strategies').click();
  await isOn(page, `/strategies?name=${two}`);
  await see(heading, 'the archived strategy after the way back', 'api.log');
  // this shown strategy stays too, without a question about the typed text
  const search = page.getByRole('textbox', { name: 'Search strategies', exact: true });
  await search.fill('e2e-open');
  await askOpen(page, chats, n, opening('strategies', two, `Strategies, ${two}`));
  await expect(line(page)).toHaveText(`Opened Strategies, ${two}`);
  await expect(leaves(page)).toBeHidden();
  await expect(search).toHaveValue('e2e-open');
  await see(heading, 'the shown archived strategy', 'api.log');
  await finish(page, chats, n++);
  // a strategy whose read failed is no shown text, so a second event loads it
  await page.route(detailOf(one), (route) => route.fulfill({ status: 503, json: { error: 'Strategy unavailable' } }), { times: 1 });
  await askOpen(page, chats, n, opening('strategies', one, `Strategies, ${one}`));
  await answer(leaves(page), 'Leave');
  await see(page.locator('main').getByRole('alert').filter({ hasText: 'Strategy unavailable' }), 'Strategy unavailable', 'console.log');
  await finish(page, chats, n++);
  await askOpen(page, chats, n, opening('strategies', one, `Strategies, ${one}`));
  await holds(promptBox(page), `Text of ${one}.`, 'api.log');
  await finish(page, chats, n++);
});

scenario('a strategy that the copilot opens last is the one that opens, also while an earlier one still loads', async (page) => {
  const [one, two] = ['e2e-last-one', 'e2e-last-two'], typed = 'Typed while the other strategy loads.';
  for (const name of [one, two]) await createStrategy(name, `Text of ${name}.`);
  const event = (name) => opening('strategies', name, `Strategies, ${name}`);
  const chats = await holdChats(page);
  await openCopilotOn(page, `/strategies?name=${one}`);
  await holds(promptBox(page), `Text of ${one}.`, 'api.log');
  // the page reads the list first, and then the strategy
  for (const [i, url] of [detailOf(two), STRATEGIES].entries()) {
    const read = await heldBy(page, url, () => askOpen(page, chats, 2 * i, event(two)));
    await finish(page, chats, 2 * i);
    // while the list loads, the first strategy is still shown and takes text
    if (url === STRATEGIES) await promptBox(page).fill(typed);
    await askOpen(page, chats, 2 * i + 1, event(one));
    await expect(line(page)).toContainText(`Opened Strategies, ${one}`);
    await read.continue();
    await staysOn(page, `/strategies?name=${one}`);
    await holds(promptBox(page), url === STRATEGIES ? typed : `Text of ${one}.`, 'api.log');
    await expect(copilot(page).locator('.copilot-sees strong')).toHaveText(`Strategies, ${one}`);
    await finish(page, chats, 2 * i + 1);
  }
  // the address gets the name of a tapped strategy, and the page keeps its scroll position
  await page.setViewportSize({ width: 1440, height: 600 }); // the panel stands beside the page
  await openCopilotOn(page, '/strategies');
  await press(page.getByRole('button', { name: /^Unused \([1-9]/ }), 'Unused', 'api.log');
  await press(listRow(page, one), one, 'api.log');
  await holds(promptBox(page), `Text of ${one}.`, 'api.log');
  await ask(page, 'Question 0');
  await promptBox(page).evaluate((el) => el.scrollIntoView({ block: 'start' }));
  const at = await page.evaluate(() => scrollY);
  expect(await page.evaluate(() => document.querySelector('main').getBoundingClientRect().top), 'the top of the page is out of view').toBeLessThan(0);
  await chats.send(0, { type: 'turn', id: 'go:message:0' }, event(one));
  await isOn(page, `/strategies?name=${one}`);
  await staysOn(page, `/strategies?name=${one}`);
  expect(await page.evaluate(() => scrollY)).toBe(at);
});

scenario('after Stop, a new or another conversation and the end of the session, a late event opens nothing', async (page) => {
  const chats = await holdChats(page);
  await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: [{ id: 'go:thread:other', title: 'Other', instrument: null, granularity: null, created_at: '2026-12-20T12:00:00Z', messages: 0, deletable: true }] } }));
  await page.route(BASE + '/api/v1/chat/threads/*/messages', (route) => route.fulfill({ json: { messages: [] } }));
  await openCopilotOn(page, '/portfolio');
  const button = (name) => copilot(page).getByRole('button', { name, exact: true }).click();
  const ends = [() => button('Stop'), () => button('New conversation'), async () => { await button('History'); await copilot(page).getByRole('button', { name: /^Other/ }).click(); },
    () => page.evaluate(() => dispatchEvent(new Event('ms-login-required')))];
  for (const [n, end] of ends.entries()) {
    await ask(page, `Question ${n}`);
    await chats.send(n, { type: 'turn', id: `go:message:${n}` });
    await end();
    await expect.poll(() => chats.running(n), { timeout: WAIT_MS }).toBe(false);
    await chats.send(n, SMOKE);
    await staysOn(page, '/portfolio');
  }
  await see(page.getByRole('heading', { name: 'Log in', exact: true }), 'Log in', 'console.log');
});

scenario('with typed text on the page, the copilot asks before it leaves, and so does the way back', async (page) => {
  const name = 'e2e-leave';
  await createStrategy(name, 'Stored text.');
  await listRules(page, () => [listedRule(1, { conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }] })]);
  const chats = await holdChats(page);
  const entry = page.locator('main textarea').first(), tokens = page.locator('main input[inputmode="numeric"]');
  const level = page.getByRole('form', { name: 'Edit rule 1', exact: true }).locator('input[type="number"]').first();
  const editor = async () => { await openStrategy(page, name, 'Stored text.'); return promptBox(page); };
  const fields = [
    ['the strategy editor', editor, 'Text that nobody saved.'],
    ['the wizard', async () => { await wizardStep(page, 'E2E leave', 'Style'); return null; }],
    ['a settings field', async () => { await page.goto(BASE + '/settings#models', { waitUntil: 'load' }); await see(tokens, 'the token field', 'api.log'); return tokens; }, '4321'],
    ['an alert rule', async () => { await page.goto(BASE + '/alerts', { waitUntil: 'load' }); await press(page.getByRole('button', { name: 'Edit rule 1', exact: true }), 'Edit rule 1', 'console.log'); return level; }, '88.5'],
  ];
  for (const [what, open, text] of fields) {
    const field = await open(), at = new URL(page.url());
    await field?.fill(text);
    await openCopilot(page);
    await askOpen(page, chats, 0, SMOKE);
    await see(leaves(page).getByText('“Smoke test, M5”'), `the question after ${what}`, 'console.log');
    await answer(leaves(page), 'Cancel');
    await expect(line(page), what).toHaveText('Not opened: Smoke test, M5');
    await staysOn(page, at.pathname + at.search + at.hash);
    if (field) await expect(field, what).toHaveValue(text);
    else await see(page.locator('[aria-current="step"]', { hasText: 'Style' }), 'the open wizard', 'console.log');
    await finish(page, chats, 0);
    await askOpen(page, chats, 1, SMOKE);
    await answer(leaves(page), 'Leave');
    await isOn(page, '/instruments/smoke-test?granularity=M5');
    await finish(page, chats, 1);
  }
  // the page that the copilot opened holds no typed text, so the way back does not ask
  await backTo(page, 'Alerts').click();
  await isOn(page, '/alerts');
  await expect(leaves(page)).toBeHidden();
  // now the operator types, and the way back from there asks
  await askOpen(page, chats, 2, opening('strategies', name, `Strategies, ${name}`));
  await finish(page, chats, 2);
  await holds(promptBox(page), 'Stored text.', 'api.log');
  await promptBox(page).fill('Typed after the change.');
  await backTo(page, 'Alerts').click();
  await see(leaves(page).getByText('“Alerts”'), 'the question of the way back', 'console.log');
  await answer(leaves(page), 'Cancel');
  await staysOn(page, `/strategies?name=${name}`);
  await holds(promptBox(page), 'Typed after the change.', 'console.log');
  // a question about a page that the operator left meanwhile goes away and opens nothing
  await askOpen(page, chats, 3, SMOKE);
  await see(leaves(page), 'the question', 'console.log');
  await goTo(page, '/runs');
  await expect(leaves(page)).toBeHidden();
  await staysOn(page, '/runs');
  await expect(line(page)).toHaveText('Not opened: Smoke test, M5');
});

scenario('on a phone the copilot closes when it opens a page, and its answer continues', async (page) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const chats = await holdChats(page);
  await openCopilotOn(page, '/portfolio');
  await askOpen(page, chats, 0, SMOKE);
  await isOn(page, '/instruments/smoke-test?granularity=M5');
  await expect(copilot(page)).toBeHidden();
  await expect(copilotButton(page)).toBeFocused();
  await expect(page.getByRole('status').filter({ hasText: 'Opened Smoke test, M5' })).toHaveCount(1);
  expect(await chats.running(0), 'the answer runs').toBe(true);
  await chats.send(0, { type: 'done', reply: 'The end of the answer.' });
  await openCopilot(page);
  await see(conversation(page).getByText('The end of the answer.', { exact: true }), 'the end of the answer', 'console.log');
  await backTo(page, 'Portfolio').click();
  await isOn(page, '/portfolio');
  await expect(copilot(page)).toBeHidden();
  await expect(copilotButton(page)).toBeFocused();
  // the status is empty again, so a second opening of the Portfolio is announced too
  const status = page.getByRole('status').filter({ hasText: 'Opened Portfolio' });
  await expect(status).toHaveCount(1);
  await openCopilot(page);
  await expect(status).toHaveCount(0);
  // the panel also uncovers the page that is already shown
  await askOpen(page, chats, 1, opening('portfolio', '', 'Portfolio'));
  await expect(copilot(page)).toBeHidden();
  await expect(copilotButton(page)).toBeFocused();
  await expect(status).toHaveCount(1);
  await staysOn(page, '/portfolio');
  // the line about a filled field stands in the closed panel, so the status announces it
  await chats.send(1, opening('settings', '', 'Settings'), filling('Tab: Theme', { Tab: 'Theme' }));
  await expect(page.getByRole('status').filter({ hasText: 'Filled in Tab: Theme' })).toHaveCount(1, { timeout: WAIT_MS });
});

const voiceBar = (page) => page.getByRole('group', { name: 'Voice', exact: true }); // in the open panel or in the strip
const voiceButton = (page) => copilot(page).getByRole('button', { name: 'Voice', exact: true });
const voiceIs = (page, state) => expect(voiceBar(page).locator('span').first(), `the state ${state}`).toHaveText(state, { timeout: WAIT_MS });
const inVoice = (page, name) => voiceBar(page).getByRole('button', { name, exact: true });
const question = (text, page = 'runs', id = '') => ({ type: 'question', text, page, id });

scenario('the operator asks two spoken questions after one tap, hears the answers and interrupts them', async (page) => {
  await page.clock.install();
  const chats = await holdChats(page), voice = await replaceVoice(page);
  const speak = () => page.evaluate(() => window.voice.speak()), sounds = () => page.evaluate(() => [window.voice.played.length, window.voice.sounds()]);
  await openCopilotOn(page, '/runs');
  await messageField(page).fill('Typed before');
  await page.evaluate(() => {
    window.said = [];
    new MutationObserver((all) => all.forEach(({ target }) => { const text = target.parentElement?.closest('[role=status]')?.textContent ?? target.textContent; if (/^Voice|card/.test(text)) window.said.push(text); }))
      .observe(document.body, { subtree: true, childList: true, characterData: true });
  });
  await page.evaluate(() => { window.voice.permission = Promise.withResolvers(); });
  await voiceButton(page).click();
  await voiceIs(page, 'Starting');
  await expect(inVoice(page, 'Stop voice')).toBeFocused();
  expect(await page.evaluate(() => [window.voice.speakers.map((s) => s.plays), window.voice.tracks.length]), 'the sound starts inside the tap, before the permission').toEqual([[['click']], 0]);
  await page.evaluate(() => window.voice.permission.resolve());
  await page.waitForFunction(() => window.voice.socket);
  await speak();
  await page.evaluate(() => window.voice.open());
  await speak();
  await voiceIs(page, 'Starting');
  const tz = await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone);
  expect(await voice.sent(), 'sound left before "ready"').toEqual([{ type: 'start', sampleRate: 48000, threadId: null, page: 'runs', loading: false, tz }]);
  expect(await page.evaluate(() => window.voice.asked)).toEqual([{ audio: { echoCancellation: true, noiseSuppression: true } }]);
  await voice.get({ type: 'ready' });
  await voiceIs(page, 'Listening');
  await speak();
  expect((await voice.sent()).at(-1), 'the bytes of 100 ms').toBe(9600);
  const cut = await page.evaluate(() => {
    const { pieces, process, speak, sent } = window.voice, sound = new Float32Array(4800), before = pieces.length, left = sent.length;
    sound.set([2, -2, 0.5, -0.5]);
    process([]); // an input without sound has no channel
    speak(sound.subarray(0, 4799));
    const early = pieces.length - before;
    speak(sound.subarray(4799));
    process([]);
    return { early, pieces: pieces.slice(before).map((p) => [p.length, ...p.slice(0, 4)]), sent: sent.slice(left) };
  });
  expect(cut, 'one full piece of the microphone with its values in 16 bits').toEqual({ early: 0, pieces: [[4800, 32767, -32767, 16383, -16383]], sent: [9600] });
  // no typed question can leave
  for (const name of ['Send', 'Start recording', 'Voice']) await expect(copilot(page).getByRole('button', { name, exact: true })).toHaveCount(0);
  await expect(suggestions(page)).toHaveCount(0);
  await messageField(page).press('Control+Enter');
  expect(await chats.requests()).toEqual([]);

  await voice.get({ type: 'speech' }, question('Open the portfolio'), { type: 'thread', id: 'go:thread:e2e', title: 'Open' }, { type: 'turn', id: 'go:message:1' }, opening('portfolio', '', 'Portfolio'));
  await voiceIs(page, 'Thinking');
  await isOn(page, '/portfolio');
  await expect(conversation(page).locator('.bubble.user .bubble-t')).toHaveText('Open the portfolio');
  await expect.poll(async () => (await voice.sent()).at(-1)).toEqual({ type: 'page', page: 'portfolio', loading: false, tz });
  await voice.get(2, 3, { type: 'done', reply: 'Here it is.' });
  await voiceIs(page, 'Speaking'); // the sound still plays after the end of the answer
  await see(conversation(page).getByText('Here it is.', { exact: true }), 'the first answer', 'console.log');
  expect(await page.evaluate(() => { const [a, b] = window.voice.played; return Math.abs(b.at - a.at - 2) < 0.001; }), 'the second piece follows the first').toBe(true);
  expect(await page.evaluate(() => {
    const { played, speakers: [speaker], contexts: [context] } = window.voice;
    speaker.pause(); // by a headset key
    return [played.every(({ to }) => to !== context.destination && to.stream === speaker.srcObject), speaker.plays.length, speaker.paused];
  }), 'each piece plays through the element, which goes on after a pause').toEqual([true, 2, false]);
  await voiceIs(page, 'Speaking');
  await page.clock.fastForward(31_000); // also over the limit for "ready", which arrived
  await voiceIs(page, 'Listening');

  // speech silences the answer, and what still arrives of it is not played
  await voice.get(question('And the bots?'), 60, 60);
  expect(await sounds()).toEqual([4, 2]);
  await voice.get({ type: 'speech' }, 1);
  expect(await sounds()).toEqual([4, 0]);
  await voiceIs(page, 'Listening');
  await voice.get({ type: 'done', reply: 'One (interrupted)' }, question('And gold?'), 60);
  await voiceIs(page, 'Speaking');
  await inVoice(page, 'Stop').press('Enter'); // a click gives a button no focus in WebKit
  await voice.get(1, { type: 'delta', text: 'Gold' });
  expect(await sounds()).toEqual([5, 0]);
  expect((await voice.sent()).at(-1)).toEqual({ type: 'stop' });
  await voiceIs(page, 'Listening');
  await expect(inVoice(page, 'Stop')).toHaveCount(0);
  await expect(inVoice(page, 'Stop voice')).toBeFocused();

  // the list hides the conversation and not the bar; a card is announced, and the spoken answer is not
  await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: [] } }));
  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  await expect(conversation(page)).toBeHidden();
  await expect(inVoice(page, 'Stop voice')).toBeVisible();
  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  await expect(conversation(page)).toHaveAttribute('aria-live', 'off');
  await voice.get({ type: 'done', reply: 'Gold (interrupted)' }, question('Remember it'), { type: 'card', id: 'm', action: 'save_memory', object: 'Memory', old: null, new: 'Wait', notes: [] }, { type: 'done', reply: 'The card shows it.' });
  await expect(conversation(page).getByRole('form')).toHaveCount(1);
  const said = (await page.evaluate(() => window.said)).filter((text, i, all) => text !== all[i - 1]);
  expect(said.slice(0, 5)).toEqual(['Voice: Starting', 'Voice: Listening', 'Voice: Thinking', 'Voice: Speaking', 'Voice: Listening']);
  expect(said).toContain('A card needs your click.');
  await inVoice(page, 'Stop voice').press('Enter');
  await expect(voiceButton(page)).toBeFocused();
  await expect(suggestions(page)).toHaveCount(3);
  await expect(conversation(page)).toHaveAttribute('aria-live', 'polite');
  await holds(messageField(page), 'Typed before', 'console.log');

  // a start from the open list shows the conversation again
  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  await expect(conversation(page)).toBeHidden();
  await page.evaluate(() => { window.voice.socket = null; });
  await voice.start();
  await voice.get(question('Which rules are on?'));
  await expect(conversation(page).getByText('Which rules are on?', { exact: true })).toBeVisible();
  await inVoice(page, 'Stop voice').press('Enter');

  // a connection that dies before "ready" gives no event
  await page.evaluate(() => { window.voice.socket = null; });
  await voiceButton(page).click();
  await page.waitForFunction(() => window.voice.socket);
  await page.evaluate(() => window.voice.open());
  await page.clock.fastForward(15_000);
  await voiceIs(page, 'Starting');
  await page.clock.fastForward(15_000);
  await expect(copilot(page).getByRole('alert')).toHaveText('The connection to the platform ended. Check the network, then start voice again.');
  await expect(voiceBar(page)).toHaveCount(0);
  expect(await page.evaluate(() => [window.voice.on(), window.voice.socket.readyState, window.voice.contexts.some((c) => c.open)])).toEqual([0, 3, false]);
});

scenario('without an interruption by speech, the microphone sends silence until 500 ms after an answer, and a notice ends nothing', async (page) => {
  await page.clock.install();
  const voice = await replaceVoice(page);
  const off = (text) => ({ ...question(text), speechInterrupts: false }), done = { type: 'done', reply: 'Yes.' };
  const hears = (what, wanted) => page.evaluate(() => { window.voice.speak(new Float32Array(4800).fill(0.5)); return [window.voice.heard.at(-1), window.voice.sent.at(-1)]; })
    .then((got) => expect(got, what).toEqual([wanted, 9600]));
  await openCopilotOn(page, '/runs');
  await voice.start();
  const REFUSED = 'The voice provider refused the sensitivity and the silence from Settings. Voice goes on without them.', alert = copilot(page).getByRole('alert');
  await voice.get({ type: 'notice', text: REFUSED });
  await expect(alert).toHaveText(REFUSED);
  await voiceIs(page, 'Listening');
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 5000));

  await hears('before the question', true);
  await voice.get(off('One?'));
  await voiceIs(page, 'Thinking');
  await hears('while the copilot thinks', false);
  await voice.get(2, done, off('Two?'), 1, done); // the second question waited for the first answer
  await voiceIs(page, 'Speaking');
  expect(await page.evaluate(() => { const [a, b] = window.voice.played; return [window.voice.sounds(), Math.abs(b.at - a.at - 2) < 0.001]; }), 'the second answer follows the first').toEqual([2, true]);
  await page.clock.runFor(2900);
  await hears('at the end of the second answer', false);
  await page.clock.runFor(200);
  await voiceIs(page, 'Listening');
  await page.clock.runFor(300);
  await hears('400 ms after the sound', false);
  await page.clock.runFor(200);
  await hears('600 ms after the sound', true);

  await voice.get(off('Three?'), 60);
  await hears('during the third answer', false);
  await inVoice(page, 'Stop').click();
  expect((await voice.sent()).at(-1)).toEqual({ type: 'stop' });
  await voiceIs(page, 'Listening');
  await page.clock.runFor(200);
  await voice.get(done, { ...off('Four?'), stopped: true }); // this question waited, and "Stop" ended its answer too
  await voiceIs(page, 'Listening');
  await page.clock.runFor(290);
  await hears('490 ms after Stop', false);
  await page.clock.runFor(20);
  await hears('510 ms after Stop', true);
  await voiceIs(page, 'Listening');
  await voice.get(done);
  await hears('directly after the end of the stopped question', true);
  await voice.get({ ...off('Five?'), stopped: true });
  await voiceIs(page, 'Listening');
  await hears('during a stopped question that comes later', true);
  await voice.get(done);
  await hears('directly after the end of the later one', true);
  await voice.get(off('Six?'));
  await voiceIs(page, 'Thinking');
  await hears('during a new question', false);

  // the next answer uses the changed setting
  await voice.get(done, question('Seven?'), 60);
  await hears('during an answer that speech interrupts', true);
  await expect(alert).toHaveText(REFUSED);
  await inVoice(page, 'Stop voice').click();
  await expect(alert).toHaveCount(0);
});

scenario('each end of voice turns the microphone and the sound off, and a typed question then works', async (page) => {
  const chats = await holdChats(page), voice = await replaceVoice(page);
  const thread = (id, title) => ({ id, title, instrument: null, granularity: null, created_at: '2026-12-20T12:00:00Z', deletable: true });
  await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: [thread('go:thread:e2e', 'Shown'), thread('go:thread:other', 'Other')] } }));
  await page.route(BASE + '/api/v1/chat/threads/**', (route) => route.fulfill({ json: route.request().method() === 'DELETE' ? { ok: true } : { messages: [] } }));
  await page.route(BASE + '/api/v1/session', (route) => route.fulfill({ json: { user: 'local', login: false } }));
  const click = (name) => copilot(page).getByRole('button', { name, exact: true }).click();
  const run = (fn, arg) => () => page.evaluate(fn, arg);
  const refuse = (name) => run((n) => window.voice.permission.reject(new DOMException('no', n)), name);
  const allow = run(() => window.voice.permission.resolve());
  const hide = run(() => { Object.defineProperty(document, 'hidden', { value: true, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); });
  const loseFocus = run(() => dispatchEvent(new Event('blur')));
  const LEFT = 'Voice ended because you left the console. Start voice again.';
  const MUTE = 'The browser stopped the sound of voice. Check the speaker or the headset, then start voice again.';
  // `from` is the state of the start: "talk" plays an answer, "ask" waits for the permission, "dial" for the connection
  const ends = [
    ['Stop voice', 'talk', () => click('Stop voice')],
    ['Close', 'talk', () => click('Close')],
    ['Escape', 'talk', () => page.keyboard.press('Escape')],
    ['the button of the panel', 'talk', () => copilotButton(page).click()],
    ['a new conversation', 'talk', () => click('New conversation')],
    ['another conversation', 'talk', async () => { await click('History'); await copilot(page).getByRole('button', { name: /^Other/ }).click(); }],
    ['the deletion of the shown conversation', 'talk', async () => { await click('History'); await click('Delete Shown'); await page.getByRole('dialog').getByRole('button', { name: 'Delete', exact: true }).click(); await click('History'); }],
    ['a hidden page or a locked phone', 'talk', hide, LEFT],
    ['another window', 'talk', loseFocus, LEFT],
    ['Close on a phone', 'talk', () => click('Close'), undefined, 390],
    ['Escape on a phone', 'talk', () => page.keyboard.press('Escape'), undefined, 390],
    ['Stop voice in the strip of a phone', 'talk', async () => { await voice.get(opening('portfolio', '', 'Portfolio')); await expect(copilot(page)).toBeHidden(); await inVoice(page, 'Stop voice').press('Enter'); await expect(copilotButton(page)).toBeFocused(); }, undefined, 390],
    ['a hidden page while the strip shows', 'talk', async () => { await voice.get(opening('portfolio', '', 'Portfolio')); await expect(copilot(page)).toBeHidden(); await hide(); }, LEFT, 390],
    ['the end of the login while the strip shows', 'talk', async () => { await voice.get(opening('portfolio', '', 'Portfolio')); await expect(copilot(page)).toBeHidden(); await run(() => dispatchEvent(new Event('ms-login-required')))(); }, undefined, 390],
    ['an error of the route', 'talk', () => voice.get({ type: 'error', error: 'Voice ended after 10 minutes. Start voice again.' }), 'Voice ended after 10 minutes. Start voice again.'],
    ['a lost connection', 'talk', run(() => window.voice.drop()), 'The connection to the platform ended. Check the network, then start voice again.'],
    ['a dead connection without a close event', 'talk', run(() => { window.voice.socket.bufferedAmount = 960_001; window.voice.speak(); }), 'The connection to the platform ended. Check the network, then start voice again.'],
    ['an unknown message', 'talk', () => voice.get({ type: 'other' }), 'The platform sent no valid voice message. Reload the console, then start voice again.'],
    ['a microphone that ends by itself', 'talk', run(() => window.voice.tracks[0].dispatchEvent(new Event('ended'))), 'The microphone stopped. Check it, then start voice again.'],
    ['a paused sound that does not play again', 'talk', run(() => { window.voice.mute = true; window.voice.speakers[0].pause(); }), MUTE],
    ['a refused sound at the start', 'off', async () => { await page.evaluate(() => { window.voice.mute = true; }); await click('Voice'); }, MUTE],
    ['a refused connection', 'dial', run(() => window.voice.drop()), 'The platform refused the voice connection. Check the network and the login, then start voice again.'],
    ['a refused permission', 'ask', refuse('NotAllowedError'), 'The browser refused the microphone. Allow it for this page in the browser settings, then start voice again.'],
    ['a missing microphone', 'ask', refuse('NotFoundError'), 'No microphone was found. Connect one, then start voice again.'],
    ['a microphone in use', 'ask', refuse('NotReadableError'), 'The microphone did not start. Check it, then start voice again.'],
    ['a sound that cannot be read', 'ask', async () => { await page.evaluate(() => { window.voice.broken = true; }); await allow(); }, 'The browser cannot read the sound of the microphone. Reload the console, then start voice again.'],
    ['a permission after Stop voice', 'ask', async () => { await click('Stop voice'); await allow(); }],
    ['a permission after a hidden page', 'ask', async () => { await hide(); await allow(); }, LEFT],
    ['a permission without the focus', 'ask', async () => { await loseFocus(); await voiceIs(page, 'Starting'); await page.evaluate(() => { document.hasFocus = () => false; }); await allow(); }, LEFT],
    ['an address without a microphone', 'off', async () => { await page.evaluate(() => Object.defineProperty(navigator, 'mediaDevices', { value: undefined })); await click('Voice'); }, 'This address gives the console no microphone. Open the console with an address that starts with https://, then start voice again.'],
    ['the end of the login', 'talk', run(() => dispatchEvent(new Event('ms-login-required')))],
  ];
  for (const [what, from, end, reason, width = 1440] of ends) {
    await page.setViewportSize({ width, height: 900 });
    await openCopilotOn(page, '/runs');
    if (from === 'talk') {
      await voice.start();
      await voice.get(question('How is gold?'), { type: 'thread', id: 'go:thread:e2e', title: 'Shown' }, { type: 'turn', id: 'go:message:1' }, 60);
      await voiceIs(page, 'Speaking');
    } else if (from !== 'off') {
      if (from === 'ask') await page.evaluate(() => { window.voice.permission = Promise.withResolvers(); });
      await voiceButton(page).click();
      await voiceIs(page, 'Starting');
      if (from === 'dial') await page.waitForFunction(() => window.voice.socket);
    }
    await end();
    await expect(page.locator('.voice-bar'), what).toHaveCount(0, { timeout: WAIT_MS });
    await page.waitForTimeout(100); // a late permission would turn something on within this time
    expect(await page.evaluate(() => { const { on, sounds, socket, contexts, speakers, tracks } = window.voice; return [on(), sounds(), socket?.readyState ?? 3, contexts.some((c) => c.open), speakers.some((s) => !s.paused || s.srcObject), tracks.length]; }), what)
      .toEqual([0, 0, 3, false, false, /refused permission|missing|in use|address/.test(what) ? 0 : 1]);
    if (what.startsWith('the end of the login')) continue;
    // the reason stands in the closed panel, so a status says where to find it
    const ended = page.getByRole('status').filter({ hasText: 'Voice ended. Open the copilot for the reason.' });
    await expect(ended, what).toHaveCount(reason && what.includes('strip') ? 1 : 0);
    await openCopilot(page);
    await expect(ended, what).toHaveCount(0);
    const alert = copilot(page).getByRole('alert');
    if (reason) await expect(alert, what).toHaveText(reason);
    else await expect(alert, what).toHaveCount(0);
    await ask(page, 'Typed');
    expect((await chats.requests()).map((r) => r.message), what).toEqual(['Typed']);
  }
});

for (const [width, height] of [[390, 844], [844, 340]]) scenario(`voice goes on in a strip when the copilot opens a page at ${width} by ${height} px`, async (page) => {
  await page.setViewportSize({ width, height });
  const voice = await replaceVoice(page), strip = page.locator('.voice-strip');
  const NEEDS = 'A card needs your click. Open the copilot.';
  // the microphone is on, and exactly one visible bar shows it, in the panel or in the strip
  const shows = async (where) => {
    await expect(voiceBar(page), where).toHaveCount(1);
    await expect((where === 'strip' ? strip : copilot(page)).getByRole('button', { name: 'Stop voice', exact: true })).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => window.voice.on())).toBe(1);
  };
  const openPanel = async () => { await copilotButton(page).click(); await expect(copilot(page)).toBeVisible(); };
  const card = { type: 'card', id: 'm', action: 'save_memory', object: 'Memory', old: null, new: 'Wait', notes: [] };
  const announced = page.getByRole('status').filter({ hasText: 'A card needs your click.' });
  await openCopilotOn(page, '/runs');
  await voice.start();
  await shows('panel');
  await voice.get(question('Open the portfolio'), { type: 'thread', id: 'go:thread:e2e', title: 'Open' }, { type: 'turn', id: 'go:message:1' }, opening('portfolio', '', 'Portfolio'), 60);
  await isOn(page, '/portfolio');
  await expect(copilot(page)).toBeHidden();
  await expect(copilotButton(page)).toBeFocused();
  await voiceIs(page, 'Speaking');
  await shows('strip');
  await expect(strip.getByText(NEEDS)).toHaveCount(0);
  // Stop works as in the bar, and the focus stays in the strip
  await inVoice(page, 'Stop').press('Enter');
  expect((await voice.sent()).at(-1)).toEqual({ type: 'stop' });
  await voiceIs(page, 'Listening');
  await expect(inVoice(page, 'Stop voice')).toBeFocused();
  await voice.get({ type: 'done', reply: 'Here it is. (interrupted)' });

  // the next question sees the new page, and its card shows in the strip
  expect((await voice.sent()).filter((m) => m.type === 'page').at(-1)).toMatchObject({ page: 'portfolio', loading: false });
  const opened = page.getByRole('status').filter({ hasText: 'Opened Portfolio' });
  await expect(opened).toHaveCount(1);
  await voice.get(question('Remember it', 'portfolio'), { type: 'turn', id: 'go:message:2' }, card, { type: 'done', reply: 'The card shows it.' });
  await expect(opened, 'a new question empties the status, so a second opening of the page is announced too').toHaveCount(0);
  await expect(strip.getByText(NEEDS)).toBeVisible();
  await expect(announced).toHaveText([NEEDS]);
  await shows('strip');

  // the strip gives way to the bar of the panel
  await openPanel();
  await shows('panel');
  await expect(strip).toHaveCount(0);
  await expect(copilot(page).getByRole('heading', { name: 'Copilot', exact: true })).toBeFocused();
  await expect(announced).toHaveText(['A card needs your click.']);
  await voiceIs(page, 'Listening');
  // a card without its click still counts after the way back to a page, and a discarded one does not
  const back = backTo(page, 'Runs');
  await back.click();
  await isOn(page, '/runs');
  await expect(strip.getByText(NEEDS)).toBeVisible();
  await openPanel();
  await copilot(page).getByRole('button', { name: 'Discard', exact: true }).click();
  await expect(announced).toHaveCount(0);
  await back.click();
  await shows('strip');
  await expect(strip.getByText(NEEDS)).toHaveCount(0);

  // a window that passes the limit between beside and covers, in both directions, closed and open
  for (const size of [{ width: 1440, height: 900 }, { width: height, height: width }, { width, height }]) { await page.setViewportSize(size); await shows('strip'); }
  await openPanel();
  for (const size of [{ width: 1440, height: 900 }, { width: height, height: width }, { width, height }]) { await page.setViewportSize(size); await shows('panel'); }
  await voice.get(question('Open gold'), SMOKE);
  await isOn(page, '/instruments/smoke-test?granularity=M5');
  await shows('strip');
  await voice.get({ type: 'done', reply: 'Opened.' });

  // the page keeps its scroll position when the strip goes away, appears again and takes the focus
  const scrolled = async (to) => { await page.evaluate((y) => scrollTo(0, y), to); await expect.poll(() => page.evaluate(() => scrollY)).toBe(to); };
  const keeps = async (what) => { await page.waitForTimeout(300); expect(await page.evaluate(() => scrollY), what).toBe(100); }; // WebKit scrolls to a focused control a moment later
  await see(page.locator('.chart-card svg[role="img"]'), 'the chart', 'console.log');
  await scrolled(100);
  await openPanel();
  await keeps('the strip goes away');
  await voice.get(question('Open it again', 'instrument', 'SMOKE/TEST M5'), SMOKE, 60);
  await shows('strip');
  await keeps('the strip appears');
  await inVoice(page, 'Stop').focus();
  await keeps('the focus moves into the strip');
  await page.keyboard.press('Enter');
  await expect(inVoice(page, 'Stop voice')).toBeFocused();
  await keeps('Stop passes the focus on');
  await voice.get({ type: 'done', reply: 'Opened. (interrupted)' });
  await scrolled(0);

  // an open dialog turns the microphone off, and the strip still shows it
  await page.evaluate(() => document.querySelector('.copilot ~ dialog').showModal());
  await voiceIs(page, 'Paused');
  expect(await page.evaluate(() => window.voice.on())).toBe(0);
  await expect(strip).toBeInViewport({ ratio: 1 });
  await page.evaluate(() => document.querySelector('.copilot ~ dialog').close());
  await voiceIs(page, 'Listening');
  await shows('strip');

  // beside the page the panel opens with the focus in the message field, also from the focused strip
  await page.setViewportSize({ width: 1440, height: 900 });
  await inVoice(page, 'Stop voice').focus();
  await openPanel();
  await expect(messageField(page)).toBeFocused();
  await shows('panel');
});

for (const [width, height, low] of [[390, 844, 420], [844, 340, 150]]) scenario(`the strip of a voice conversation stays above the keyboard at ${width} by ${height} px`, async (page) => {
  const view = await replaceView(page, width, height), voice = await replaceVoice(page);
  await openCopilotOn(page, '/runs');
  await voice.start();
  await voice.get(question('Open the portfolio'), opening('portfolio', '', 'Portfolio'), { type: 'card', id: 'm', action: 'save_memory', object: 'Memory', old: null, new: 'Wait', notes: [] }, 60, { type: 'done', reply: 'The card shows it.' });
  await isOn(page, '/portfolio');
  await expect(copilot(page)).toBeHidden();
  await voiceIs(page, 'Speaking');
  const stands = async (top, bottom) => {
    const box = await page.locator('.voice-strip').boundingBox();
    expect(Math.abs(box.y + box.height - (bottom - 12)) <= 1 && box.y >= top, `the strip between ${top} and ${bottom}: ${JSON.stringify(box)}`).toBe(true);
  };
  await stands(0, height);
  await view({ height: low });
  await stands(0, low);
  await view({ offsetTop: 40 }, 'scroll');
  await stands(40, low + 40);
  await view({ height, offsetTop: 0 });
  await stands(0, height);
});

scenario('the strip of a voice conversation covers no match of the instrument search at 390 by 844 px', async (page) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const voice = await replaceVoice(page), strip = page.locator('.voice-strip');
  // more matches than the list shows at once, so it has its full height
  await page.route(BASE + '/api/v1/desk', (route) => route.fulfill({ json: { instruments: Array.from({ length: 10 }, (_, i) => ({ symbol: `US${i}/USD`, name: `US index ${i}`, market: 'indices', agents: [] })) } }));
  await openCopilotOn(page, '/runs');
  await voice.start();
  await voice.get(question('Open the strategies'), opening('strategies', '', 'Strategies'), { type: 'done', reply: 'Opened.' });
  await isOn(page, '/strategies');
  await expect(strip).toBeVisible();
  // a list of strategies that arrives later would move the field
  await see(page.locator('section.card').filter({ has: page.getByRole('heading', { name: 'All strategies', exact: true }) }).locator('li, p'), 'the list of strategies', 'api.log');
  await press(page.getByRole('button', { name: 'New strategy', exact: true }), 'New strategy', 'console.log');
  const field = page.getByRole('combobox', { name: 'Instrument', exact: true }), list = page.getByRole('listbox', { name: 'Instruments', exact: true });
  await expect(field).toBeEnabled({ timeout: WAIT_MS });
  // the field stands directly above the strip, so the page must scroll to show the list
  await field.evaluate((el) => el.scrollIntoView({ block: 'end' }));
  const before = await page.evaluate(() => scrollY);
  await field.fill('us');
  await see(list, 'the matches for "us"', 'console.log');
  await expect.poll(async () => { const at = await list.boundingBox(), bar = await strip.boundingBox(); return at.y + at.height <= bar.y; }, { message: 'the list ends above the strip', timeout: WAIT_MS }).toBe(true);
  await expect(field).toBeInViewport({ ratio: 1 });
  expect(await page.evaluate(() => scrollY), 'the list scrolled the page').toBeGreaterThan(before);
});

scenario('an open dialog stops the microphone, and a question can wait for the chart of its page', async (page) => {
  await createStrategy('e2e-voice', 'Stored text.');
  const voice = await replaceVoice(page);
  const microphone = () => page.evaluate(() => [window.voice.tracks.length, window.voice.on()]);
  const last = async () => (await voice.sent()).at(-1);
  await openStrategy(page, 'e2e-voice', 'Stored text.');
  await openCopilot(page);
  await voice.start();
  // the question waited while the operator opened this strategy, so its answer belongs to the one before
  await voice.get(question('Rewrite the text', 'strategies', 'e2e-voice-before'), writing('For the one before.'), { type: 'done', reply: 'Rewritten.' });
  await expect(line(page)).toHaveText('Not filled in: Strategy text', { timeout: WAIT_MS });
  await holds(promptBox(page), 'Stored text.', 'console.log');
  await voice.get(question('Rewrite this text', 'strategies', 'e2e-voice'), writing('For this one.'), { type: 'done', reply: 'Rewritten.' });
  await holds(promptBox(page), 'For this one.', 'console.log');
  await promptBox(page).fill('Typed text.');
  await voice.get(question('Open gold', 'strategies', 'e2e-voice'), SMOKE, { type: 'done', reply: 'Opened.' });
  await see(leaves(page), 'the question about typed text', 'console.log');
  await voiceIs(page, 'Paused');
  expect(await microphone()).toEqual([1, 0]);
  await page.evaluate(() => window.voice.speak());
  expect(await last()).toEqual({ type: 'pause' });
  // words that were spoken before the dialog do not answer it
  await voice.get(question('Yes'), 5, { type: 'done', reply: 'The question needs your click.' });
  expect(await page.evaluate(() => [window.voice.sounds(), window.voice.speakers[0].paused]), 'the answer plays during the dialog').toEqual([1, false]);
  await expect(leaves(page)).toBeVisible();
  // the dialog closes, and another one opens before the new permission arrives
  await page.evaluate(() => { window.voice.permission = Promise.withResolvers(); });
  await answer(leaves(page), 'Cancel');
  await expect.poll(() => page.evaluate(() => window.voice.asked.length)).toBe(2);
  await voiceIs(page, 'Paused');
  await page.evaluate(async () => { const dialog = document.querySelector('.copilot dialog'); dialog.showModal(); window.voice.permission.resolve(); });
  await expect.poll(microphone).toEqual([2, 0]);
  await voiceIs(page, 'Paused');
  await page.evaluate(() => document.querySelector('.copilot dialog').close());
  await voiceIs(page, 'Listening');
  expect(await microphone()).toEqual([3, 1]);
  expect((await voice.sent()).filter((m) => ['pause', 'resume'].includes(m.type))).toEqual([{ type: 'pause' }, { type: 'resume' }]);

  // the api holds a question until the next message about the page
  const chart = '/instruments/smoke-test?granularity=M5';
  const read = await heldBy(page, BASE + '/api/v1/instruments/smoke-test?granularity=M5', () => goTo(page, chart));
  await expect.poll(last).toMatchObject({ type: 'page', page: 'instrument', loading: true });
  await read.fallback();
  await expect.poll(last).toMatchObject({ type: 'page', page: 'instrument', instrument: 'SMOKE/TEST', granularity: 'M5', loading: false });
  await inVoice(page, 'Stop voice').click();

  // a dialog during the start: the connection waits for the microphone. The output device has a rate that the api refuses.
  await page.evaluate(() => { window.voice.rate = 96000; window.voice.permission = Promise.withResolvers(); window.voice.module = Promise.withResolvers(); window.voice.socket = null; });
  await voiceButton(page).click();
  await page.evaluate(() => { document.querySelector('.copilot dialog').showModal(); window.voice.permission.resolve(); });
  await expect.poll(microphone).toEqual([4, 0]);
  await voiceIs(page, 'Paused');
  // it opens again while the new microphone waits for the capture
  await page.evaluate(() => document.querySelector('.copilot dialog').close());
  await expect.poll(microphone).toEqual([5, 1]);
  await page.evaluate(() => document.querySelector('.copilot dialog').showModal());
  await expect.poll(microphone).toEqual([5, 0]);
  await page.evaluate(() => window.voice.module.resolve());
  await voiceIs(page, 'Paused');
  expect(await page.evaluate(() => window.voice.socket)).toBe(null);
  await page.evaluate(() => document.querySelector('.copilot dialog').close());
  await voiceIs(page, 'Starting');
  await page.waitForFunction(() => window.voice.socket);
  expect(await microphone()).toEqual([6, 1]);
  await page.evaluate(() => window.voice.open());
  expect(await last()).toMatchObject({ type: 'start', sampleRate: 48000 });
  expect(await page.evaluate(() => window.voice.contexts.map((c) => c.open)), 'the unused audio context is closed').toEqual([false, false, true]);
});

const switched = (rule, state) => ({ type: 'change', id: String(rule + 4), label: `Alert rule ${rule}, SMOKE/TEST M5`, state });
const byCopilot = { state: 'muted', muted: true, mutedByCopilot: true, reason: 'muted by the copilot' };
const mark = (page) => page.locator('main').getByText('Muted by the copilot', { exact: true });
const undoButton = (page) => line(page).getByRole('button', { name: 'Undo', exact: true });

scenario('the copilot switches an alert rule off, the open Alerts page follows, and Undo works while the answer runs', async (page) => {
  const chats = await holdChats(page);
  let rules, sent;
  await listRules(page, () => rules);
  await page.route(BASE + '/api/v1/chat/undo', (route) => {
    sent.push(route.request().postDataJSON());
    rules = [listedRule(1)];
    return route.fulfill({ json: { ok: true } });
  });
  for (const [width, height] of [[1440, 900], [390, 844], [844, 340]]) {
    [rules, sent] = [[listedRule(1)], []];
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/alerts');
    await markWindow(page);
    await expect(page.locator('main').getByText(/^Rule 1 · /)).toHaveCount(1, { timeout: WAIT_MS });
    await expect(mark(page)).toHaveCount(0);
    await ask(page, 'Switch the alert off');
    rules = [listedRule(1, byCopilot)];
    await chats.send(0, { type: 'turn', id: 'go:message:0' }, switched(1, 'off'));
    await expect(mark(page), `the mark at ${width} px`).toHaveCount(1);
    await expect(line(page)).toHaveText('Alert rule 1, SMOKE/TEST M5 was switched off.Undo');
    await expect(undoButton(page), `Undo at ${width} px`).toBeInViewport({ ratio: 1 });
    await undoButton(page).click();
    await focused(page, 'Undone. The rule is on again.');
    await expect(mark(page), `the mark after Undo at ${width} px`).toHaveCount(0);
    expect(sent).toEqual([{ id: '5' }]);
    expect(await chats.running(0), 'the answer runs').toBe(true);
    await finish(page, chats, 0);
    await expect(line(page)).toHaveText('Alert rule 1, SMOKE/TEST M5 was switched off.Undone. The rule is on again.');
    await sameLoad(page, 'the copilot');
  }
});

scenario('the line with Undo stays after a failed, a broken and a stopped answer, and Undo says why nothing changed', async (page) => {
  const chats = await holdChats(page);
  const answers = [{ status: 409, json: { error: 'The rule was deleted.' } }, { status: 500, json: { error: 'internal error' } }, { json: { ok: true } }, { json: { ok: true } }];
  await page.route(BASE + '/api/v1/chat/undo', (route) => route.fulfill(answers.shift()));
  await openCopilotOn(page, '/portfolio');
  const alert = (text) => see(copilot(page).getByRole('alert').filter({ hasText: text }), text, 'console.log');
  const ends = [
    [async () => { await chats.send(0, { type: 'error', error: 'chat failed' }); await alert('chat failed'); }, 'Nothing changed. The rule was deleted.'],
    [async () => { await chats.fail(1); await alert('Load failed'); }, 'Undone. The rule is off again.'],
    [async () => { await copilot(page).getByRole('button', { name: 'Stop', exact: true }).click(); await see(conversation(page).getByText('(stopped)'), '(stopped)', 'console.log'); }, 'Undone. The rule is off again.'],
  ];
  for (const [n, [end, said]] of ends.entries()) {
    await askOpen(page, chats, n, switched(n, 'on'));
    await see(undoButton(page), 'Undo', 'console.log');
    await end();
    await expect(line(page)).toHaveText(`Alert rule ${n}, SMOKE/TEST M5 was switched on.Undo`);
    await undoButton(page).click();
    if (n === 1) { // the lost answer keeps the button
      await alert('No usable answer arrived, so the change may be undone.');
      await undoButton(page).click();
    }
    await focused(page, said);
    await expect(undoButton(page)).toHaveCount(0);
  }
  await expect(conversation(page).locator('.opened')).toHaveCount(3);
});

scenario('the mark of the copilot stands beside the note of an unwatched pair and ends with Unmute', async (page) => {
  let rules = [listedRule(1, { ...byCopilot, reason: 'pair not watched' })];
  await listRules(page, () => rules);
  await page.route(RULES + '/1', (route) => {
    const { muted } = route.request().postDataJSON();
    rules = [listedRule(1, { muted, state: muted ? 'muted' : 'active' })];
    return route.fulfill({ json: { ok: true, id: 1 } });
  });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await see(mark(page), 'Muted by the copilot', 'console.log');
  await see(alertRulesCard(page).getByText(NOT_WATCHED), NOT_WATCHED, 'console.log');
  for (const [name, next] of [['Unmute', 'Mute'], ['Mute', 'Unmute']]) {
    await alertRulesCard(page).getByRole('button', { name: `${name} rule 1`, exact: true }).click();
    await see(alertRulesCard(page).getByRole('button', { name: `${next} rule 1`, exact: true }), next, 'console.log');
    await expect(mark(page), `after ${name}`).toHaveCount(0);
  }
});

scenario('stop keeps the chat draft and late list errors preserve recovery guidance', async (page) => {
  const list = Promise.withResolvers();
  await page.route('**/chat/threads', async route => {
    await list.promise;
    await route.fulfill({ status: 500, json: { error: 'List unavailable' } });
  });
  let posts = 0;
  await page.route(BASE + '/api/v1/chat', route => {
    if (++posts === 1) return; // Hold the first reply until Stop aborts it.
    return route.fulfill({ status: 503, json: { error: 'Provider unavailable.' } });
  });
  await openCopilotOn(page, '/instruments/smoke-test');
  const draft = messageField(page), send = sendButton(page);
  await draft.fill('First turn');
  await Promise.all([page.waitForRequest(BASE + '/api/v1/chat'), send.click()]);
  await draft.fill('Follow-up');
  await page.getByRole('button', { name: 'Stop', exact: true }).click();
  await see(page.getByText('(stopped)'), '(stopped)', 'console.log');
  if (await draft.inputValue() !== 'Follow-up' || posts !== 1) throw new Error('Stop lost or sent the draft');
  await send.click();
  const guidance = page.getByRole('alert').filter({ hasText: 'Provider unavailable. Check Settings' });
  await see(guidance, 'Check Settings', 'console.log');
  await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
  list.resolve();
  await see(page.getByRole('alert').filter({ hasText: 'List unavailable' }), 'List unavailable', 'console.log');
  if (!await guidance.isVisible()) throw new Error('List error hid provider guidance');
});

const RULES = BASE + '/api/v1/alert-rules';
const DAY = 24 * 3600e3;
const CONFIRM = BASE + '/api/v1/chat/confirm';
const ruleCard = (rule, fields) => ({ type: 'card', id: 'card:e2e', action: 'draft_alert_rule', object: `${rule.instrument} ${rule.timeframe}`, old: null, new: rule, notes: [], watched: true, ...fields });
// answers one chat turn with this draft and a reply that contradicts it, and returns the card
const draftCard = async (page, rule, watched) => {
  const reply = 'I saved a rule that repeats when gold rises above 10.';
  const frames = [{ type: 'turn', id: 'go:message:e2e' }, { type: 'delta', text: reply }, ruleCard(rule, { watched }), { type: 'done', reply }];
  await page.route(BASE + '/api/v1/chat', (route) => route.fulfill({ contentType: 'text/event-stream', body: frames.map((f) => `data: ${JSON.stringify(f)}\n\n`).join('') }));
  await openCopilotOn(page, '/instruments/smoke-test');
  await ask(page, 'Tell me when it closes below 91.69');
  await see(page.getByText(reply, { exact: true }), reply, 'console.log');
  const card = page.getByRole('form', { name: 'Alert rule draft', exact: true });
  await see(card.getByText('Alert rule draft, not saved', { exact: true }), 'Alert rule draft, not saved', 'console.log');
  return card;
};
const cardShows = async (card, wanted, unwanted) => {
  const text = await card.textContent();
  for (const t of wanted) if (!text.includes(t)) throw new Error(`${current}: the card lacks "${t}": ${text}`);
  for (const t of unwanted) if (text.includes(t)) throw new Error(`${current}: the card shows "${t}": ${text}`);
};
const focused = (page, text) => page.waitForFunction((t) => document.activeElement?.role === 'status' && document.activeElement.textContent.includes(t), text, { timeout: WAIT_MS })
  .catch(() => { throw new Error(`${current}: the focus is not on "${text}"`); });
const draftRule = (fields) => ({
  version: 1, instrument: 'SMOKE/TEST', timeframe: 'M5', cooldownBars: 5, mode: 'once', expiresAt: new Date(Date.now() + 7 * DAY).toISOString(),
  conditions: [{ kind: 'close_beyond', dir: 'below', level: 91.69, threshold: 0 }, { kind: 'volume_ratio', threshold: 1.5 }], ...fields,
});
const NOT_WATCHED = 'This instrument and timeframe are not watched, so the rule is not evaluated.';

scenario('Create on a rule draft sends only the number of the card and the expiry', async (page) => {
  const rule = draftRule();
  let watchers = 'SMOKE/TEST|H1'; // null fails the read
  await page.route('**/api/v1/settings', (route) => route.fulfill(watchers ? { json: { revision: 1, settings: { watchers } } } : { status: 500, json: { error: 'read failed' } }));
  const card = await draftCard(page, rule, false);
  await cardShows(card, [
    'SMOKE/TEST M5 Fires when the bar closes below 91.69 and volume is at least 1.5 times the average of the 20 bars before.', 'Fires once', NOT_WATCHED,
    'Browser notifications follow the signal preference in Settings.',
  ], ['gold', 'silent for']);
  await see(card.getByText(/^Phone messages: off/), 'Phone messages: off', 'console.log');
  const hidden = await card.getByRole('button', { name: 'Create', exact: true }).evaluate((el) => el.getBoundingClientRect().bottom - el.closest('[role="log"]').getBoundingClientRect().bottom);
  if (hidden > 0) throw new Error(`${current}: the phone line pushes Create ${hidden} px out of the conversation box`);
  const watch = card.getByRole('link', { name: 'Watch SMOKE/TEST M5', exact: true });
  if (await watch.getAttribute('href') !== '/instruments/smoke-test?granularity=M5' || await watch.getAttribute('target') !== '_blank') throw new Error(`${current}: the link to the unwatched pair does not open its chart in a new tab`);
  // the operator watches the pair in the new tab and returns
  watchers += ', SMOKE/TEST|M5';
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await watch.waitFor({ state: 'detached', timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: the card still links to a pair that is watched now`); });
  await cardShows(card, [], [NOT_WATCHED]);
  // a failed read removes the phone line, but the pair stays watched
  watchers = null;
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  await card.getByText(/^Phone messages: /).waitFor({ state: 'detached', timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: a failed read keeps the phone line`); });
  await cardShows(card, [], [NOT_WATCHED, 'Watch SMOKE/TEST M5']);
  const expiry = card.getByLabel(/^Expiry/);
  await holds(expiry, localInput(Date.parse(rule.expiresAt)), 'console.log');
  const edited = localInput(Date.now() + 3 * DAY);
  await expiry.fill(edited);

  const held = Promise.withResolvers(), sent = [];
  await page.route(RULES, (route) => { if (route.request().method() === 'POST') sent.push('a new rule'); return route.continue(); });
  await page.route(CONFIRM, async (route) => { sent.push(route.request().postDataJSON()); await held.promise; return route.fulfill({ json: { ok: true, id: 7 } }); });
  const create = card.getByRole('button', { name: 'Create', exact: true });
  await Promise.all([page.waitForRequest(CONFIRM), create.click()]);
  await create.click();
  await card.getByRole('button', { name: 'Discard', exact: true }).click();
  held.resolve();
  await focused(page, 'Rule 7 is created and expires');
  expect(sent).toEqual([{ id: 'card:e2e', threadId: null, expiresAt: new Date(edited).toISOString() }]);
  await cardShows(card, ['Rule 7 is created'], ['not saved']);
  if (await card.getByRole('button').count()) throw new Error(`${current}: the card keeps buttons after Create`);
  if (await card.getByRole('link', { name: 'Alerts page', exact: true }).getAttribute('href') !== '/alerts') throw new Error(`${current}: no link to the Alerts page`);
});

scenario('a refused rule draft works again after the correction, and an unanswered one says that the result is unknown', async (page) => {
  await page.route('**/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: { watchers: 'SMOKE/TEST|M5' } } }));
  const refusal = 'invalid rule: expiresAt: must be at most 30 days ahead', sent = [];
  for (const [width, end, said] of [[390, { json: { ok: true, id: 7 } }, 'Rule 7 is created'], [1440, { status: 500, body: 'Internal Server Error' }, 'The result is unknown. Check the Alerts page.']]) {
    await page.setViewportSize({ width, height: 900 });
    const card = await draftCard(page, draftRule({ mode: 'repeat' }), true);
    await cardShows(card, ['Repeats, silent for 5 bars after a fire'], [NOT_WATCHED]);
    const answers = [{ status: 409, json: { error: refusal } }, end];
    await page.route(CONFIRM, (route) => { sent.push(route.request().postDataJSON().expiresAt); return route.fulfill(answers.shift()); });
    const expiry = card.getByLabel(/^Expiry/), create = card.getByRole('button', { name: 'Create', exact: true });
    const late = localInput(Date.now() + 31 * DAY), edited = localInput(Date.now() + 3 * DAY);
    await expiry.fill(late);
    await create.click();
    await see(card.getByRole('alert').filter({ hasText: refusal }), refusal, 'console.log');
    await holds(expiry, late, 'console.log');
    // the message and both buttons lie inside the conversation box and the window
    await page.waitForFunction(() => {
      const log = document.querySelector('[role="log"]'), box = log.getBoundingClientRect();
      return [...log.querySelectorAll('form [role="alert"], form button')].every((el) => {
        const r = el.getBoundingClientRect();
        return r.top >= Math.max(box.top, 0) && r.bottom <= Math.min(box.bottom, innerHeight);
      });
    }, null, { timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: the message or a button is cut off at ${width} px`); });
    await expiry.fill(edited);
    await expect(card.getByRole('alert'), 'the refusal after a new expiry').toHaveCount(0);
    await create.click();
    await focused(page, said);
    await expect(card.getByRole('link', { name: 'Alerts page', exact: true })).toHaveAttribute('href', '/alerts');
    await expect(card.locator('button, input')).toHaveCount(0);
    expect(sent.splice(0)).toEqual([late, edited].map((at) => new Date(at).toISOString()));
  }
});

scenario('each card shows the change as the server read it, runs with the keyboard and keeps its result', async (page) => {
  const chats = await holdChats(page), sent = [];
  let rules, answer;
  await listRules(page, () => rules);
  await page.route(CONFIRM, (route) => { sent.push(route.request().postDataJSON()); if (answer.deletes) rules = []; return route.fulfill(answer.reply); });
  const old = { ...draftRule(), muted: false, lastFire: null }, object = 'Alert rule 1, SMOKE/TEST M5';
  const card = { type: 'card', id: 'card:e2e', object, old, notes: [] };
  const create = ['Alert rule draft', 'Create', ruleCard(draftRule()), ['SMOKE/TEST M5 Fires when the bar closes below 91.69 and volume', 'Fires once']];
  const later = (days) => new Date(Date.now() + days * DAY).toISOString(), below = (level) => ({ conditions: [{ kind: 'close_beyond', dir: 'below', level, threshold: 0 }] });
  const change = ['Alert rule change', 'Change rule', ruleCard(draftRule({ ...below(90), cooldownBars: 1 }), { object, old: { ...old, ...below(95), lastFire: '2026-12-20T12:00:00Z', expiresAt: later(5) }, notes: ['This rule has fired. The change starts it again.'] }),
    [object, 'Last fire: bar of Dec 20', 'This rule has fired. The change starts it again.']];
  const remove = ['Delete an alert rule', 'Delete rule', { ...card, action: 'delete_alert_rule', new: 'deleted', notes: ['You cannot undo it. Its recorded fires are deleted too.'] },
    [object, 'Now: Fires when the bar closes below 91.69 and volume', 'Fires once. Expires', 'New: deleted', 'You cannot undo it. Its recorded fires are deleted too.']];
  const fired = [...remove.slice(0, 2), { ...remove[2], old: { ...old, lastFire: '2026-12-20T12:00:00Z' } }, ['Fires once. Last fire: bar of Dec 20', '. Expires']];
  const muted = [...remove.slice(0, 2), { ...remove[2], old: { ...old, muted: true } }, ['Fires once. Muted. Expires']];
  const memory = ['Save a memory', 'Save memory', { ...card, action: 'save_memory', object: 'Memory, weight 4', old: null, new: 'Wait for the close.' }, ['Memory, weight 4', 'Now: none', 'New: Wait for the close.']];
  const done = { reply: { json: { ok: true, id: 1 } } }, failed = { reply: { status: 500, json: { error: 'internal error' } } }, lost = { reply: { status: 502, body: 'Bad Gateway' } };
  const refused = (status, error) => ({ reply: { status, json: { error } } });
  const changed = 'Not done. The state changed. Ask again.', expired = 'The card expired. Ask again.';
  for (const [width, height] of [[390, 844], [1440, 900]]) {
    rules = [listedRule(1)];
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/alerts');
    const row = page.locator('main').getByText(/^Rule 1 · /);
    await expect(row).toHaveCount(1, { timeout: WAIT_MS });
    const cases = [[create, null, 'Discarded. Nothing changed.'], [create, done, 'Rule 1 is created and expires'], [change, refused(412, changed), changed], [change, done, 'Rule 1 is changed and expires'], [fired, refused(412, changed), changed], [muted, null, 'Discarded. Nothing changed.'], [remove, refused(404, expired), expired],
      [remove, failed, 'The result is unknown. Check the Alerts page.'], [memory, null, 'Discarded. Nothing changed.'], [memory, lost, 'The result is unknown. No page lists the memories.'], [memory, done, 'The memory is saved.'], [remove, { ...done, deletes: true }, 'The rule is deleted.']];
    for (const [n, [[name, button, event, texts], reply, said]] of cases.entries()) {
      [rules, answer] = [[listedRule(1)], reply];
      await ask(page, 'Do it');
      await chats.send(n, ...(n ? [] : [{ type: 'thread', id: 'go:thread:e2e', title: 'Do it' }]), { type: 'turn', id: `go:message:${n}` }, event, { type: 'done', reply: `Answer ${n}: I set the level to 10.` });
      const shown = conversation(page).getByRole('form').last();
      await expect(conversation(page).getByRole('form'), 'the previous card can have the same name').toHaveCount(n + 1, { timeout: WAIT_MS });
      await expect(shown).toHaveAccessibleName(name, { timeout: WAIT_MS });
      await cardShows(shown, texts, ['level to 10', ...(event.old?.muted ? [] : ['Muted.'])]);
      let { expiresAt } = event.new;
      if (name === 'Alert rule change') {
        const at = (t) => page.evaluate((ms) => new Date(ms).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), Date.parse(t));
        expect(await shown.locator('tr').evaluateAll((rows) => rows.map((r) => [...r.cells].map((c) => c.textContent)))).toEqual([['', 'Now', 'New'], ['Conditions', 'the bar closes below 95', 'the bar closes below 90'],
          ['Mode', 'Fires once', 'Fires once'], ['Cooldown', '5 bars', '1 bar'], ['Expiry', await at(event.old.expiresAt), await at(expiresAt)]]);
        await expect(shown.getByRole('columnheader')).toHaveText(['Now', 'New']);
        await expect(shown.getByRole('rowheader')).toHaveText(['Conditions', 'Mode', 'Cooldown', 'Expiry']);
        await expect(shown.locator('td strong'), 'only the new values that differ stand out').toHaveText(['the bar closes below 90', '1 bar', await at(expiresAt)]);
        const edited = localInput(Date.now() + 3 * DAY);
        await shown.getByLabel(/^Expiry/).fill(edited);
        expiresAt = new Date(edited).toISOString();
        await expect(shown.locator('td').last(), 'the new expiry follows the field').toHaveText(await at(expiresAt));
      }
      await shown.getByRole('button', { name: reply ? button : 'Discard', exact: true }).press('Enter');
      await focused(page, said);
      await expect(shown.locator('button, input')).toHaveCount(0);
      await expect(shown.getByRole('link', { name: 'Alerts page', exact: true }), said).toHaveCount(/unknown. Check|expires/.test(said) ? 1 : 0);
      const body = { id: 'card:e2e', threadId: 'go:thread:e2e' };
      expect(sent.splice(0), said).toEqual(!reply ? [] : [event.action === 'draft_alert_rule' ? { ...body, expiresAt } : body]);
    }
    await expect(row, 'the deleted rule on the open page').toHaveCount(0);
    // each card keeps its result behind the list and in a closed panel, and a conversation that is loaded again has no card
    const results = conversation(page).getByRole('form').getByRole('status'), texts = await results.allTextContents();
    await reopenCopilot(page);
    await page.route(BASE + '/api/v1/chat/threads', (route) => route.fulfill({ json: { threads: [{ id: 'go:thread:e2e', title: 'Do it', instrument: null, granularity: null, created_at: '2026-12-20T12:00:00Z', messages: 2, deletable: true }] } }));
    await page.route(BASE + '/api/v1/chat/threads/*/messages', (route) => route.fulfill({ json: { messages: [{ id: 'm1', role: 'user', content: 'Do it' }, { id: 'm2', role: 'assistant', content: 'The stored answer.' }] } }));
    const pick = async () => {
      await copilot(page).getByRole('button', { name: 'History', exact: true }).click();
      await press(copilot(page).getByRole('button', { name: /^Do it/ }), 'the conversation in the history', 'console.log');
    };
    await pick();
    expect(await results.allTextContents()).toEqual(texts);
    expect(texts).toHaveLength(cases.length);
    await expect(conversation(page).locator('form button')).toHaveCount(0);
    await copilot(page).getByRole('button', { name: 'New conversation', exact: true }).click();
    await pick();
    await see(conversation(page).getByText('The stored answer.', { exact: true }), 'the stored answer', 'console.log');
    await expect(conversation(page).getByRole('form')).toHaveCount(0);
  }
});

scenario('an open page Bots shows a bot and an open Alerts page the messages of a pair as the click on a card left them, and its next save works', async (page) => {
  const chats = await holdChats(page), pair = 'SMOKE/TEST|M5', object = 'SMOKE/TEST M5', saves = [], sent = [];
  let revision = 4, answer, down = false;
  const settings = { watchers: pair, bot: { reviewTriggerPct: 2, bots: { [pair]: { enabled: true, allocationPct: 20 }, 'WTICO/USD|M5': { enabled: false } } } };
  await page.route(BASE + '/api/v1/settings', (route) => {
    if (down) return route.fulfill({ status: 500, json: { error: 'store down' } });
    if (route.request().method() === 'PATCH') {
      const { baseRevision, ...patch } = route.request().postDataJSON();
      if (baseRevision !== revision) return route.fulfill({ status: 409, json: { error: 'stale', code: 'stale_base_revision', currentRevision: revision } });
      saves.push(patch);
      Object.assign(settings, patch);
      revision++;
    }
    return route.fulfill({ json: { ok: true, revision, settings } });
  });
  // each answer comes with a change that the page does not know yet, of the click or of another tab
  await page.route(CONFIRM, (route) => { sent.push(route.request().postDataJSON()); answer.change(); revision++; return route.fulfill(answer.reply); });
  await page.setViewportSize({ width: 1440, height: 900 });
  await openCopilotOn(page, '/bots');
  const main = page.locator('main'), box = main.getByRole('checkbox', { name: `${object} paper bot`, exact: true }), alerts = main.getByRole('checkbox', { name: `${object} alerts`, exact: true });
  const share = main.getByRole('spinbutton', { name: `${object} allocation %`, exact: true });
  await expect(box).toBeChecked({ timeout: WAIT_MS });
  await share.fill('35');
  const done = { json: { ok: true } }, refused = { status: 412, json: { error: 'Not done. The state changed. Ask again.' } };
  const bot = (next, reply, said, notes) => ({ action: 'switch_bot', next, reply, said, notes, name: `Switch a bot ${next}`, title: `Switch this bot ${next}?`, change: () => { settings.bot.bots[pair].enabled = next === 'on'; } });
  const messages = (next, reply, said) => ({ action: 'switch_pair_messages', next, reply, said, notes: ['The pair stays watched. Its bot and its alert rules do not change.'], name: `Switch flip and impulse messages ${next}`,
    title: `Switch the flip and impulse messages of this pair ${next}?`, change: () => { settings.mutedPairs = next === 'on' ? '' : pair; } });
  const stays = 'The open long position stays open. Entry 63.20, stop 62.80, target 64.10. Its stop and target are still checked at each completed bar. The bot makes no decision about it any more, so only its stop, its target or a safety limit closes it.';
  const run = async (n, control, step) => {
    const old = step.next === 'on' ? 'off' : 'on';
    await expect(control).toBeChecked({ checked: old === 'on' });
    answer = step;
    await askOpen(page, chats, n, { type: 'card', id: `card:${n}`, action: step.action, object, old, new: step.next, notes: step.notes });
    await finish(page, chats, n);
    const card = conversation(page).getByRole('form').last();
    await expect(card).toHaveAccessibleName(step.name);
    await cardShows(card, [step.title, object, `Now: ${old}`, `New: ${step.next}`, ...step.notes], []);
    await card.getByRole('button', { name: `Switch ${step.next}`, exact: true }).press('Enter');
    await focused(page, step.said);
    await step.failedRead?.();
    await expect(control, `${step.action} after "${step.said}"`).toBeChecked({ checked: step.next === 'on', timeout: WAIT_MS });
    expect(sent.splice(0)).toEqual([{ id: `card:${n}`, threadId: null }]);
    return card;
  };
  await run(0, box, bot('off', done, 'The bot is off.', [stays, stays]));
  // typed text stays, and its save uses the new revision and the new state of the bot
  await expect(share).toHaveValue('35');
  await main.getByRole('button', { name: `Save ${object} allocation`, exact: true }).click();
  await see(main.getByText(`Saved. The allocation of the ${object} paper bot is 35%.`, { exact: true }), 'Saved. The allocation', 'console.log');
  expect(saves.splice(0)).toEqual([{ bot: { reviewTriggerPct: 2, bots: { [pair]: { enabled: false, allocationPct: 35 }, 'WTICO/USD|M5': { enabled: false } } } }]);
  revision++; // of another tab, so the click is a conflict
  await box.click();
  await see(main.getByText(/^Not saved\. Another tab or client changed the settings\./), 'Not saved. Another tab', 'console.log');
  // the page also reads the settings again when the click did nothing and when its result is unknown
  await run(1, box, bot('on', refused, 'Not done. The state changed. Ask again.', ['The bot will be on, but it opens nothing: the paper account is halted.']));
  // that read ended the conflict, so the next change of the paid decisions shows only its own result
  await page.route(BASE + '/api/v1/operator/bot-model-calls', (route) => route.fulfill({ json: { botModelCalls: true } }));
  await main.getByRole('button', { name: 'Switch on paid decisions', exact: true }).click();
  await main.getByLabel('Operator token', { exact: true }).fill('e2e');
  await main.getByRole('dialog').getByRole('button', { name: 'Switch on', exact: true }).click();
  await see(main.getByText('Paid decisions are on.', { exact: true }), 'Paid decisions are on.', 'console.log');
  // the read after the next click fails, and its error shows once, beside the message of the paid decisions
  down = true;
  const failedRead = async () => {
    const failed = main.getByText('The settings could not be read: store down', { exact: true }), reload = main.getByRole('button', { name: 'Reload', exact: true });
    const held = [main.getByText('Paid decisions are on.', { exact: true }), main.getByText(/^Not saved\. One pair stays watched\./)];
    await expect(failed).toHaveCount(1, { timeout: WAIT_MS });
    await expect(held[0]).toBeVisible();
    // the box of the only watched pair gets its message without a request, so both notes hold one when the next read fails
    await main.getByRole('checkbox', { name: `Signal alerts ${object}`, exact: true }).click();
    await expect(held[1]).toBeVisible();
    await Promise.all([page.waitForResponse(BASE + '/api/v1/settings'), reload.click()]);
    for (const part of [...held, failed, reload]) await expect(part, 'both messages, the error and its button, each once').toHaveCount(1);
    down = false;
    await reload.click();
    await expect(failed).toHaveCount(0, { timeout: WAIT_MS });
    await expect(reload).toHaveCount(0);
    await expect(main.getByRole('group', { name: 'Paper bots', exact: true })).toBeFocused();
    for (const part of held) await expect(part).toBeVisible();
  };
  for (const [n, name, path, control, step] of [[2, 'Bots page', '/bots', box, { ...bot('off', { status: 500, json: { error: 'internal error' } }, 'The result is unknown. Check the Bots page.', ['The bot has no open position.']), failedRead }],
    [3, 'Alerts page', '/alerts#signal-alerts', alerts, messages('off', { status: 502, body: 'Bad Gateway' }, 'The result is unknown. Check the Alerts page.')]]) {
    if (path !== '/bots') await goTo(page, path);
    const card = await run(n, control, step), link = card.getByRole('link', { name, exact: true });
    await expect(link).toHaveAttribute('href', path);
    await expect(link).toHaveAttribute('target', '_blank');
  }
  await run(4, alerts, messages('on', done, 'The flip and impulse messages are on.'));
  await run(5, alerts, messages('off', done, 'The flip and impulse messages are off.'));
  await alerts.click();
  await see(main.getByText(`Saved. Signal alerts for ${object} are on.`, { exact: true }), 'Saved. Signal alerts', 'console.log');
  expect(saves).toEqual([{ mutedPairs: '' }]);
});

scenario('the late answer to Create leaves the focus in the page beside the copilot', async (page) => {
  const card = await draftCard(page, draftRule(), true), held = Promise.withResolvers();
  await page.route(CONFIRM, async (route) => { await held.promise; return route.fulfill({ json: { ok: true, id: 7 } }); });
  await Promise.all([page.waitForRequest(CONFIRM), card.getByRole('button', { name: 'Create', exact: true }).click()]);
  const beside = page.locator('main button:enabled').first();
  await beside.focus();
  await expect(beside).toBeFocused();
  held.resolve();
  await see(card.getByText(/^Rule 7 is created/), 'Rule 7 is created', 'console.log');
  await page.evaluate(() => new Promise(requestAnimationFrame)); // the focus would move in an effect after the text
  await expect(beside).toBeFocused();
});

scenario('failed model run from the console', async (page, problems) => {
  await api('POST', '/agents', { id: 'e2e-llm-fail', name: 'E2E failing model agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'llm', budgets: { maxAttempts: 1 }, enabled: false });
  // SMOKE/TEST has no stored candles, so the run request of the console becomes a demo run
  await page.route(BASE + '/api/v1/runs', (route) => {
    const req = route.request();
    if (req.method() !== 'POST') return route.continue();
    let body = null;
    try { body = req.postDataJSON(); } catch { /* reported below */ }
    if (!body?.agentId) {
      problems.push(`${current}: the console sent a run request without an agentId: ${req.postData()}`);
      return route.continue();
    }
    return route.continue({ postData: JSON.stringify({ ...body, source: 'demo' }) });
  });
  const name = 'E2E failing model agent';
  await page.goto(BASE + '/', { waitUntil: 'load' });
  await page.getByRole('checkbox', { name: /^Only with/ }).uncheck({ timeout: WAIT_MS });
  await see(page.locator('a.card.inst').getByText(`${name} · M5 · off`, { exact: true }), `${name} · M5 · off`, 'console.log');
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  const row = page.locator('details.agent-row').filter({ has: page.locator('summary strong').getByText(name, { exact: true }) });
  await see(row.getByRole('checkbox', { name: `${name} M5 agent on`, exact: true }), `${name} M5 agent on`, 'console.log');
  await see(row.getByText('M5 · no strategy', { exact: true }), 'M5 · no strategy', 'console.log');
  // open the row by its title; the summary also holds the on/off switch
  await press(row.locator('summary .agent-title'), name, 'api.log');
  await see(row.getByRole('combobox', { name: `Strategy for ${name} M5`, exact: true }), `Strategy for ${name} M5`, 'console.log');
  await see(row.getByText('Runtime: llm', { exact: true }), 'Runtime: llm', 'console.log');
  await press(row.getByRole('button', { name: 'Check this one now' }), 'Check this one now', 'console.log');
  await see(row.getByText('Run failed', { exact: true }), 'Run failed', 'worker.log', 30000);
  await see(row.getByText('Failed', { exact: true }), 'Failed', 'worker.log');
  await press(row.getByRole('link', { name: /^Open run #\d+$/ }), 'Open run #N', 'api.log');
  // the panel also shows "Failed", so the check waits for the run detail page first
  await page.waitForURL(/\/runs\/\d+$/, { timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: run detail not opened within ${WAIT_MS} ms; read console.log in the failure artifact`); });
  await see(page.getByText('Failed', { exact: true }), 'Failed', 'api.log');
  await see(page.getByText('No decision, nothing was traded', { exact: true }), 'No decision, nothing was traded', 'worker.log');
  const box = page.locator('.msg.err', { hasText: 'No decision, nothing was traded' });
  await see(box.getByText('model gateway: not_configured'), 'model gateway: not_configured', 'worker.log');
  await see(box.getByRole('link', { name: 'Open Settings', exact: true }), 'Open Settings', 'console.log');
  const proposal = await page.locator('section.card', { has: page.getByRole('heading', { name: 'Agent proposal', exact: true }) }).innerText();
  if (/hold|safety checks|engine/i.test(proposal)) throw new Error(`${current}: the proposal card reads ${proposal}`);
  await see(page.getByRole('heading', { name: 'Engine decision', exact: true }), 'Engine decision', 'console.log');

  // the Runs page lists only agents with a strategy
  await page.route(BASE + '/api/v1/agents', async (route) => {
    const response = await route.fetch();
    const { agents } = await response.json();
    await route.fulfill({ response, json: { agents: agents.map((a) => (a.id === 'e2e-llm-fail' ? { ...a, strategyName: 'E2E strategy' } : a)) } });
  });
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  await see(row, name, 'console.log');
  await see(row.getByText('SMOKE/TEST M5 · E2E strategy', { exact: true }), 'SMOKE/TEST M5 · E2E strategy', 'console.log');
  await see(row.getByRole('checkbox', { name: `${name} M5 agent on`, exact: true }), `${name} M5 agent on`, 'console.log');
  await press(row.locator('summary .agent-title'), name, 'console.log');
  await see(row.getByText(/^Runtime: llm/), 'Runtime: llm', 'console.log');
  await see(page.getByRole('cell', { name: new RegExp(`^${name}`) }), name, 'console.log');
});

scenario('the card of a check sends one request for two quick clicks, and its link opens the run', async (page) => {
  const [{ id: run }] = (await api('GET', '/runs')).runs; // of the scenario before
  const chats = await holdChats(page), sent = [], stale = 'The market data of SMOKE/TEST M5 is too old or incomplete, so nothing started.';
  let answer;
  await page.route(CONFIRM, async (route) => { sent.push(route.request().postDataJSON()); return route.fulfill(await answer); });
  await openCopilotOn(page, '/portfolio');
  const notes = ['The check makes paid model calls. They stop at the daily limit of $5. Nothing is executed.', 'It can also ask for a prediction. The daily limit does not count that call.'];
  const shown = async (n) => {
    await askOpen(page, chats, n, { type: 'card', id: `card:${n}`, action: 'start_check', object: 'Smoke agent, SMOKE/TEST M5', old: null, new: 'one run', notes });
    await finish(page, chats, n);
    const card = conversation(page).getByRole('form').last();
    await expect(card).toHaveAccessibleName('Start a check');
    await cardShows(card, ['Start this check?', 'Smoke agent, SMOKE/TEST M5', 'Now: none', 'New: one run', ...notes], []);
    return [card, card.getByRole('button', { name: 'Start check', exact: true })];
  };
  const [card, start] = await shown(0), body = { id: 'card:0', threadId: null };
  expect(sent).toEqual([]);
  answer = { status: 409, json: { error: stale } };
  await start.click();
  await expect(card.getByRole('alert')).toHaveText(stale, { timeout: WAIT_MS });
  // the same card works, and the second click falls into the running request
  const held = Promise.withResolvers();
  answer = held.promise;
  await Promise.all([page.waitForRequest(CONFIRM), start.dblclick()]);
  held.resolve({ json: { ok: true, id: run } });
  await focused(page, `The check started. Open run #${run}.`);
  expect(sent.splice(0)).toEqual([body, body]);
  const [tab] = await Promise.all([page.waitForEvent('popup'), card.getByRole('link', { name: `Open run #${run}`, exact: true }).click()]);
  await tab.waitForURL(`${BASE}/runs/${run}`, { timeout: WAIT_MS });
  await see(tab.getByRole('heading', { name: `Run #${run}`, exact: true }), `Run #${run}`, 'api.log');
  await tab.close();
  await expect(card.getByRole('status')).toHaveText(`The check started. Open run #${run}.`); // the card stays in the panel

  const [lost, again] = await shown(1);
  answer = { status: 502, body: 'Bad Gateway' };
  await again.press('Enter');
  await focused(page, 'The result is unknown. Check the Runs page.');
  await expect(lost.getByRole('link', { name: 'Runs page', exact: true })).toHaveAttribute('href', '/runs');
  await expect(lost.getByRole('button')).toHaveCount(0);
  expect(sent).toHaveLength(1);
});

const trade = (id, realized, more) => ({ id, instrument: 'SMOKE/TEST', side: 'long', notional: 100, entry_price: 100, entry_time: '2026-01-05T10:00:00Z', close_price: 100 + realized, close_time: `2026-01-05T1${id}:00:00Z`, leverage: 2, realized, close_reason: 'decision', granularity: 'M5', ...more });

scenario('reset the paper balance from the Portfolio page', async (page) => {
  const book = { startingBalance: 10000, cash: 9907, marginLocked: 100, unrealized: 3, equity: 10010, halted: true, dayPnl: 10, realizedTotal: 7, tradeCount: 1, winCount: 1, positions: [{ id: 3, instrument: 'SMOKE/TEST', side: 'long', entry_price: 100, notional: 100, unrealized: 3 }] };
  let portfolio = { ...book, trades: [trade(1, 7)] };
  let held; // a held read fails once it is released
  await page.route('**/api/v1/portfolio', async (route) => {
    if (!held) return route.fulfill({ status: 200, json: { ok: true, portfolio } });
    await held.promise;
    return route.fulfill({ status: 500, json: { error: 'read failed' } });
  });
  const answers = [[409, { error: 'no backup newer than 26 hours in MS_BACKUP_DIR' }], [200, { ok: true }]];
  const sent = [];
  let release;
  await page.route('**/api/v1/operator/paper/reset-balance', async (route) => {
    sent.push(route.request().headers().authorization);
    await new Promise((ok) => { release = ok; });
    const [status, json] = answers.shift();
    await route.fulfill({ status, json });
  });
  const want = (ok, text) => { if (!ok) throw new Error(`${current}: ${text}`); };
  const opener = page.getByRole('button', { name: 'Reset paper balance', exact: true });
  const realized = (hint) => see(page.locator('.stat', { hasText: 'Realized' }).getByText(hint, { exact: true }), hint, 'console.log');

  // the Node book sends no resetAt
  await page.clock.install(); // time still runs; the poll checks below jump over the 15 s interval
  await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
  await realized('1 of 1 trades won');
  want(await opener.count() === 0, 'the reset button shows for a Node book');

  portfolio = { ...portfolio, resetAt: null };
  await page.reload({ waitUntil: 'load' });
  await press(opener, 'Reset paper balance', 'console.log');
  const dialog = page.getByRole('dialog', { name: 'Reset paper balance?' });
  await see(dialog.getByText(/^This closes 1 open position and sets the cash to the starting balance of 10.000.00\. It also turns off the kill switch\./), 'This closes 1 open position', 'console.log');
  const token = dialog.getByLabel('Operator token');
  want(await token.getAttribute('type') === 'password', 'the token field shows its text');
  await token.fill('typed');
  await page.keyboard.press('Escape');
  want(await opener.evaluate((el) => el === document.activeElement), 'Escape did not return the focus to the button');
  await opener.click();
  want(await token.inputValue() === '', 'a cancelled dialog kept the token');

  // a poll that began before the dialog opened fails, and the next one updates the open dialog
  const cancel = dialog.getByRole('button', { name: 'Cancel', exact: true });
  await cancel.click();
  held = Promise.withResolvers();
  await Promise.all([page.waitForRequest('**/api/v1/portfolio'), page.clock.fastForward(16000)]);
  await opener.click();
  await token.fill('typed');
  const failedRead = page.waitForResponse('**/api/v1/portfolio');
  held.resolve();
  await (await failedRead).finished();
  held = undefined;
  // this read ends after the page has handled the failed one
  await page.evaluate(() => fetch('/api/v1/portfolio').then((r) => r.text()));
  want(await token.isVisible() && await token.inputValue() === 'typed', 'a failed poll closed the dialog or lost the token');
  portfolio = { ...portfolio, halted: false, positions: [...book.positions, { ...book.positions[0], id: 4 }] };
  await page.clock.fastForward(16000);
  await see(dialog.getByText(/^This closes 2 open positions /), 'This closes 2 open positions', 'console.log');
  want(await dialog.getByText('kill switch').count() === 0, 'the open dialog still names the kill switch after it turned off');
  want(await token.inputValue() === 'typed', 'a poll lost the typed token');

  const submit = dialog.getByRole('button', { name: 'Reset balance', exact: true });
  const send = async (value) => {
    await token.fill(value);
    await Promise.all([page.waitForRequest('**/api/v1/operator/paper/reset-balance'), submit.click()]);
    want(await submit.isDisabled(), 'the submit button stays enabled while the request runs');
    want(await token.inputValue() === '', 'the page kept the token after the request');
    want(await cancel.isDisabled(), 'Cancel stays enabled while the request runs');
    for (let i = 0; i < 2; i++) await page.keyboard.press('Escape');
    want(await dialog.isVisible(), 'Escape closed the dialog while the request runs');
    release();
  };
  await send('first');
  await see(dialog.getByRole('alert').getByText('no backup newer than 26 hours'), 'no backup newer than 26 hours', 'console.log');
  want(await token.evaluate((el) => el === document.activeElement), 'the token field has no focus after a refusal');
  await cancel.click();
  await opener.click();
  want(await dialog.isVisible() && await dialog.getByRole('alert').count() === 0, 'a reopened dialog still shows the last refusal');

  // the reset closed the position as trade 2, and trade 3 closed after it
  portfolio = { ...book, cash: 9998, marginLocked: 0, unrealized: 0, equity: 9998, halted: false, dayPnl: -2, realizedTotal: -2, tradeCount: 1, winCount: 0, positions: [], resetAt: '2026-01-05T12:00:00Z', trades: [trade(3, -2), trade(2, 3, { close_reason: 'reset', beforeReset: true }), trade(1, 7, { beforeReset: true })] };
  await send('second');
  await dialog.waitFor({ state: 'hidden', timeout: WAIT_MS });
  await realized('0 of 1 trades won');
  await realized('-2.00');
  want(sent.join() === 'Bearer first,Bearer second', `the page sent ${sent.length} requests with unexpected tokens`);
  const rows = page.locator('section.card', { has: page.getByRole('heading', { name: /^Closed trades/ }) }).locator('tbody tr');
  const labels = await rows.evaluateAll((all) => all.map((r) => r.textContent.includes('before reset')).join());
  want(labels === 'false,true,true', `before reset labels: ${labels}`);
  // the curve starts at the starting balance: the older results are not in it
  await page.getByRole('img', { name: /Equity from/ }).hover({ position: { x: 1, y: 20 } });
  await see(page.locator('strong').filter({ hasText: /^10.000.00$/ }), '10,000.00 at the start of the curve', 'console.log');
});

scenario('the Portfolio page names the earlier result that the trades do not contain', async (page) => {
  const book = { startingBalance: 10000, cash: 9864.15, marginLocked: 0, unrealized: 0, equity: 9864.15, halted: false, dayPnl: 0, realizedTotal: -7.62, tradeCount: 1, winCount: 0, positions: [], trades: [trade(1, -7.62)] };
  const open = { cash: 9764.15, marginLocked: 100, unrealized: 3, equity: 9867.15, positions: [{ id: 2, instrument: 'SMOKE/TEST', side: 'long', entry_price: 100, notional: 100, unrealized: 3 }] };
  const earlier = '0 of 1 trades won · earlier result of -128.23 not included';
  let portfolio;
  await page.route('**/api/v1/portfolio', (route) => route.fulfill({ status: 200, json: { portfolio } }));
  for (const [name, change, hint, start] of [
    ['an earlier result', {}, earlier, '9,871.77'],
    ['an open position', open, earlier, '9,871.77'],
    ['older trades outside the list', { realizedTotal: 12.38, cash: 9884.15, equity: 9884.15 }, earlier, '9,891.77'],
    ['no earlier result', { cash: 9992.38, equity: 9992.38 }, '0 of 1 trades won', '10,000.00'],
  ]) {
    portfolio = { ...book, ...change };
    await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
    await see(page.locator('.stat', { hasText: 'Realized' }).getByText(hint, { exact: true }), `${name}: ${hint}`, 'console.log');
    await see(page.getByText('Paper money. Each result is the position size times the price change in percent. Exchange rates are not included.', { exact: true }), `${name}: the money line`, 'console.log');
    const chart = page.getByRole('img', { name: /Equity from/ });
    await chart.hover({ position: { x: 1, y: 20 } });
    await see(page.locator('strong').getByText(start, { exact: true }), `${name}: ${start} at the start of the curve`, 'console.log');
    // only an open position may move the curve after the last trade
    const [close, now] = (await chart.locator('path[fill="none"]').getAttribute('d')).split(' ').slice(-2).map((point) => point.split(',')[1]);
    if ((close === now) !== !portfolio.positions.length) throw new Error(`${current}: ${name}: the curve ends at y ${close}, then ${now}`);
  }
});

scenario('cancel a queued run', async (page) => {
  await api('POST', '/agents', { id: 'e2e-claude-queued', name: 'E2E queued agent', instrument: 'SMOKE/TEST', granularity: 'M5', runtime: 'claude-code', enabled: false });
  const { runs } = await api('POST', '/runs', { agentId: 'e2e-claude-queued', source: 'demo' });
  await page.goto(BASE + `/runs/${runs[0].runId}`, { waitUntil: 'load' });
  // a worker with the claude binary would claim the run before this check
  await see(page.getByText('Queued', { exact: true }), 'Queued', 'worker.log (a worker that offers claude-code claimed the run)');
  await press(page.getByRole('button', { name: 'Cancel run' }), 'Cancel run', 'console.log');
  await see(page.getByText('Cancelled', { exact: true }), 'Cancelled', 'api.log');
});

scenario('stream recovery', async (page) => {
  let blocked = 0;
  await page.route(STREAM, (route) => { blocked++; return route.abort(); });
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  // the chip starts at Reconnecting, so a blocked stream request must also be seen
  await see(page.locator('.chip', { hasText: /^Reconnecting$/ }), 'Reconnecting', 'api.log');
  for (const end = Date.now() + WAIT_MS; !blocked; await new Promise((ok) => setTimeout(ok, 100))) {
    if (Date.now() > end) throw new Error(`${current}: no /api/v1/stream request within ${WAIT_MS} ms; read console.log in the failure artifact`);
  }
  await page.unroute(STREAM);
  await see(page.locator('.chip', { hasText: /^Live$/ }), 'Live', 'api.log');
});

const LIVE = /\/api\/v1\/instruments\/[^/]+\/live(?:\?|$)/;
scenario('failed live poll', async (page) => {
  // the seed stores no candles, and only a page with candles names its history
  const detail = { ...await api('GET', '/instruments/smoke-test'), candles: [{ time: '2026-11-20T11:40:00Z', open: 93.4, high: 93.7, low: 92.9, close: 93.1, volume: 100 }] };
  await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => route.fulfill({ json: detail }));
  // the page polls at once on visibilitychange, so no 15 s wait
  const poll = () => page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
  const label = page.locator('.chart-aside');
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  await see(label.filter({ hasText: 'live · updated' }), 'live · updated', 'console.log');
  // a page route wins over the fixture of the context
  await page.route(LIVE, (route) => route.fulfill({ status: 503, json: { error: 'stored candles are stale' } }));
  await poll();
  // 30 s: an interval poll already in flight before the route may still succeed; the next one fails
  await see(label.filter({ hasText: 'live data unavailable · last update' }), 'live data unavailable · last update', 'console.log', 30000);
  await see(page.locator('.chart-card svg[role="img"]'), 'the chart', 'console.log');
  if (await page.getByText(/^Live data unavailable: /).count()) throw new Error(`${current}: "Live data unavailable" shown while the chart keeps the last live data`);
  // without an earlier success only the line below the chart gives the reason
  await page.reload({ waitUntil: 'load' });
  await see(page.getByText('Live data unavailable: stored candles are stale. Showing imported history.', { exact: true }), 'Live data unavailable: stored candles are stale.', 'console.log');
  const aside = await label.innerText();
  if (!aside.startsWith('imported history through') || /engine|offline/i.test(aside)) throw new Error(`${current}: the chart header reads "${aside}"`);
  await page.unroute(LIVE);
  await poll();
  await see(label.filter({ hasText: 'live · updated' }), 'live · updated', 'console.log');
});

// the seed watches only SMOKE/TEST
scenario('an unwatched market shows its chart, and candles older than 3 bars show the last candle', async (page) => {
  const live = fixture['GET /instruments/*/live'], last = Date.parse('2026-11-20T12:10:00Z');
  const asked = [];
  page.on('request', (r) => { if (LIVE.test(r.url())) asked.push(new URL(r.url()).search); });
  const label = page.locator('.chart-aside');
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    for (const [age, text] of [[15 * 60e3, 'live · updated '], [15 * 60e3 + 1000, `last candle ${await page.evaluate((t) => new Date(t).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), last)}`]]) {
      await page.route(LIVE, (route) => route.fulfill({ json: { ...live, source: 'provider', fetchedAt: new Date(last + age).toISOString() } }));
      await page.goto(BASE + '/instruments/xag-usd', { waitUntil: 'load' });
      await see(page.locator('.chart-card svg[role="img"]'), 'the chart', 'console.log');
      const aside = await label.innerText();
      if (!aside.startsWith(text)) throw new Error(`${current}: ${age / 1000} s after the last candle the header at ${width} px reads "${aside}", want "${text}"`);
    }
  }
  if (!asked.length || asked.some((q) => q !== '?granularity=M5')) throw new Error(`${current}: the page asked for ${asked}`);
  // a tile names itself, because the api reads the provider less often for it
  page.once('framenavigated', () => { asked.length = 0; }); // the instrument page asks for candles until the Desk replaces it
  await page.goto(BASE + '/', { waitUntil: 'load' });
  await see(page.getByRole('img', { name: /^M\d+ candles, last / }), 'the candles of a tile', 'console.log');
  if (!asked.length || asked.some((q) => !q.endsWith('&tile=1'))) throw new Error(`${current}: the tiles asked for ${asked}`);
});

scenario('the header of the chart leaves out the spread when the price has none', async (page) => {
  const PRICE = /\/api\/v1\/instruments\/smoke-test\/price$/, price = fixture['GET /instruments/*/price'];
  const label = page.locator('.chart-aside', { hasText: 'live · updated' });
  await page.route(PRICE, (route) => route.fulfill({ json: { ...price, bid: null, ask: null, spread: null } }));
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  await see(label, 'live · updated', 'console.log');
  // the page asks again only after it took over the last answer, so the second answer proves that the first one shows
  for (let i = 0; i < 2; i++) await page.waitForResponse(PRICE);
  const aside = await label.innerText();
  if (/spread|null/.test(aside)) throw new Error(`${current}: without a spread the header reads "${aside}"`);
  await page.route(PRICE, (route) => route.fulfill({ json: price }));
  await see(label.filter({ hasText: / · spread 0\.03$/ }), 'the spread', 'console.log');
});

scenario('a tile says that its candles could not be loaded, and a later poll shows them', async (page) => {
  await page.clock.install();
  await page.route(LIVE, (route) => route.fulfill({ status: 503, json: { error: 'the candles of SMOKE/TEST M5 could not be loaded' } }));
  await page.goto(BASE + '/', { waitUntil: 'load' });
  const failed = page.locator('.tile').getByText('M5 candles could not be loaded', { exact: true });
  await see(failed, 'M5 candles could not be loaded', 'console.log');
  await page.unroute(LIVE);
  await page.clock.fastForward(31000); // jumps over the 30 s interval
  await see(page.getByRole('img', { name: /^M5 candles, last / }), 'the candles of a tile', 'console.log');
  await expect(failed).toHaveCount(0, { timeout: WAIT_MS });
});

// Replaces the browser notifications of the page. The returned function waits for the first poll after a load and gives
// the titles raised since that load.
const recordNotifications = async (page) => {
  await page.addInitScript(() => {
    localStorage['ms.notify.prefs'] ??= JSON.stringify({ signal: true, proposal: false, trade: false });
    localStorage['ms.notify.seen'] ??= '[]'; // an earlier visit, so the first poll may notify
    window.raised = [];
    window.Notification = class { static permission = 'granted'; constructor(title, { body } = {}) { this.title = title; this.body = body; window.raised.push(this); } close() {} };
    // the notifier saves the ids it has seen after it raised its notifications, so this save ends a poll
    const set = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) { set.call(this, key, value); if (key === 'ms.notify.seen') window.polled = true; };
  });
  return async () => {
    await page.waitForFunction(() => window.polled, null, { timeout: WAIT_MS });
    return page.evaluate(() => window.raised.map((n) => n.title).join());
  };
};

scenario('a new alert rule fire raises one browser notification and shows its delivery', async (page) => {
  const rule = (id, barTime, close, delivery) => ({
    id, version: 1, instrument: 'SMOKE/TEST', timeframe: 'H1', cooldownBars: 0, mode: 'repeat', expiresAt: '2026-12-29T10:00:00Z', muted: false, state: 'active', reason: '',
    conditions: [{ kind: 'fresh_flip', filter: 'sell', threshold: 0 }], lastFire: { barTime, close, delivery },
  });
  const title = (id, close) => `SMOKE/TEST H1 alert rule ${id} fired at close ${close}`;
  let rules;
  await page.route('**/api/v1/alert-rules', (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, rules } }));
  const raised = await recordNotifications(page);
  await page.clock.install({ time: '2026-12-22T12:05:00Z' }); // an H1 fire is new for three bars after its bar opens
  // loads the page with these rules and checks the raised titles and the feed row of the rule under test
  const check = async (what, list, want, [id, close, delivery]) => {
    rules = list;
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const got = await raised();
    if (got !== want) throw new Error(`${current}: ${what} raised "${got}", want "${want}"`);
    const bodies = await page.evaluate(() => window.raised.map((n) => n.body));
    if (bodies.some((body) => body !== '')) throw new Error(`${current}: the notification of ${what} reads ${JSON.stringify(bodies)}`);
    const row = page.locator('tr', { has: page.getByRole('link', { name: title(id, close), exact: true }) });
    await see(row, title(id, close), 'console.log');
    const cells = (await row.locator('td').allTextContents()).slice(1).join('|');
    if (cells !== `Alert rule|${title(id, close)}Rule: the supertrend flips to sell|${delivery}`) throw new Error(`${current}: the row of ${what} reads "${cells}"`);
  };
  const first = rule(1, '2026-12-22T10:00:00Z', 70, ''), next = rule(1, '2026-12-22T11:00:00Z', 71, 'pending');
  const old = rule(2, '2026-12-22T09:00:00Z', 72, 'failed'), quiet = rule(3, '2026-12-22T11:00:00Z', 73, 'sent');
  await check('a new fire without a push', [first], title(1, 70), [1, 70, 'not sent']);
  await page.evaluate(() => window.raised[0].onclick());
  await page.waitForURL(BASE + '/instruments/smoke-test?granularity=H1&t=2026-12-22T10%3A00%3A00Z', { timeout: WAIT_MS });
  await check('a reload', [first], '', [1, 70, 'not sent']);
  await check('the next fire', [next], title(1, 71), [1, 71, 'pending']);
  await check('an old fire', [next, old], '', [2, 72, 'failed']);
  await page.evaluate(() => localStorage.setItem('ms.notify.prefs', JSON.stringify({ signal: false, proposal: true, trade: true })));
  await check('a new fire with the signal preference off', [next, old, quiet], '', [3, 73, 'sent']);
});

const alertRulesCard = (page) => page.locator('section.card', { has: page.getByRole('heading', { name: 'Alert rules', exact: true }) });
const listRules = (page, rules) => page.route(RULES, (route) => route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, rules: rules() } }));
const listedRule = (id, fields) => ({ id, ...draftRule(), muted: false, state: 'active', reason: '', lastFire: null, ...fields });

scenario('the rules card and a rule draft show whether phone messages are on', async (page) => {
  const KEY = '•••', keys = { PUSHOVER_USER: KEY, PUSHOVER_TOKEN: KEY };
  let stored; // null fails the read
  await page.route('**/api/v1/settings', (route) => route.fulfill(stored ? { json: { revision: 1, settings: { watchers: 'SMOKE/TEST|M5', ...stored } } } : { status: 500, json: { error: 'read failed' } }));
  await listRules(page, () => []);
  const check = async (region, target) => {
    const text = region.getByText(/^Phone messages: /), link = region.getByRole('link', { name: 'Turn on phone messages', exact: true });
    // the texts read the settings again when the tab is shown
    const show = async (settings, want) => {
      stored = settings;
      await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
      if (!want) return text.waitFor({ state: 'detached', timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: a failed read keeps the text`); });
      await see(region.getByText(want), String(want), 'console.log');
      const links = want === 'Phone messages: on' ? 0 : 1;
      if (await link.count() !== links) throw new Error(`${current}: ${JSON.stringify(settings)} shows ${await link.count()} links, want ${links}`);
    };
    for (const missing of ['PUSHOVER_USER', 'PUSHOVER_TOKEN']) {
      await show({ ...keys, PUSHOVER_ENABLED: '1' }, 'Phone messages: on');
      await show({ ...keys, PUSHOVER_ENABLED: '1', [missing]: undefined }, 'Phone messages: off');
    }
    await show({ ...keys, PUSHOVER_ENABLED: '1' }, 'Phone messages: on');
    await show({ ...keys, PUSHOVER_ENABLED: '0' }, 'Phone messages: off');
    if (await link.getAttribute('href') !== '/settings#notifications' || await link.getAttribute('target') !== target) throw new Error(`${current}: the link opens ${await link.getAttribute('href')} in ${await link.getAttribute('target')}`);
    await show(null, '');
    return show;
  };
  await check(await draftCard(page, draftRule(), true), '_blank');
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  // the feed names its failed read of the same settings
  await see(page.getByText('These alerts cannot be loaded: Signals.', { exact: true }), 'These alerts cannot be loaded: Signals.', 'console.log');
  if (await page.getByText(/^Phone messages/).count()) throw new Error(`${current}: the card shows a text after a failed first read`);
  const show = await check(alertRulesCard(page), null);
  await show({}, 'Phone messages: off');
  await press(alertRulesCard(page).getByText('Add a rule', { exact: true }), 'Add a rule', 'console.log');
  await show(null, '');
  if (!await alertRulesCard(page).getByRole('link', { name: 'SMOKE/TEST M5', exact: true }).isVisible()) throw new Error(`${current}: a failed read closes the list of Add a rule`);

  stored = {};
  // above 500 px, so that it is no landscape phone
  await page.setViewportSize({ width: 390, height: 501 });
  await page.reload({ waitUntil: 'load' });
  await press(alertRulesCard(page).getByRole('link', { name: 'Turn on phone messages', exact: true }), 'Turn on', 'console.log');
  await page.waitForURL(BASE + '/settings#notifications', { timeout: WAIT_MS });
  const card = page.locator('#notifications');
  await see(card, 'Alerts and notifications', 'console.log');
  const [top, bottom, nav, height] = await card.getByRole('heading', { name: 'Alerts and notifications', exact: true }).evaluate((el) => {
    const box = el.getBoundingClientRect();
    return [box.top, box.bottom, document.querySelector('.nav').getBoundingClientRect().bottom, innerHeight];
  });
  if (top < nav || bottom > height) throw new Error(`${current}: the link shows the notifications card at ${top} to ${bottom}, with the menu end at ${nav} and the window end at ${height}`);
});

scenario('a fired or expired rule is used again with a new expiry and the same conditions', async (page) => {
  const past = new Date(Date.now() - DAY).toISOString(), ahead = new Date(Date.now() + 2 * DAY).toISOString();
  let rules = [
    listedRule(1, { state: 'fired', expiresAt: past }), listedRule(2, { state: 'expired', expiresAt: past }), listedRule(3, { state: 'fired', expiresAt: ahead }),
    listedRule(4, { state: 'fired', expiresAt: past, muted: true }), listedRule(5), listedRule(6, { state: 'muted', muted: true }),
  ];
  const sent = [];
  await listRules(page, () => rules);
  await page.route(RULES + '/*', (route) => {
    const req = route.request(), id = Number(req.url().split('/').at(-1)), body = req.postDataJSON();
    sent.push([req.method(), id, body]);
    rules = rules.map((r) => (r.id !== id ? r : req.method() === 'PATCH' ? { ...r, ...body } : { ...r, ...body, state: 'active' }));
    return route.fulfill({ json: { ok: true, id } });
  });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  const button = (name, id) => alertRulesCard(page).getByRole('button', { name: `${name} rule ${id}`, exact: true });
  await see(button('Use again', 1), 'Use again', 'console.log');
  const names = async (id) => (await alertRulesCard(page).getByRole('listitem').nth(id - 1).getByRole('button').allTextContents()).join();
  for (const [id, want] of [[1, 'Use again,Delete'], [2, 'Use again,Delete'], [3, 'Use again,Delete'], [4, 'Use again,Unmute,Delete'], [5, 'Edit,Mute,Delete'], [6, 'Edit,Unmute,Delete']]) {
    if (await names(id) !== want) throw new Error(`${current}: rule ${id} shows ${await names(id)}, want ${want}`);
  }
  for (const id of [1, 2, 3]) {
    const { conditions } = rules[id - 1], before = Date.now();
    await button('Use again', id).click();
    const form = page.getByRole('form', { name: `Edit rule ${id}`, exact: true });
    await form.getByRole('button', { name: 'Save', exact: true }).click();
    await form.waitFor({ state: 'detached', timeout: WAIT_MS });
    const [method, sentId, body] = sent.at(-1);
    if (sent.length !== id || method !== 'PUT' || sentId !== id || JSON.stringify(body.conditions) !== JSON.stringify(conditions)) throw new Error(`${current}: rule ${id} sent ${JSON.stringify(sent)}`);
    const at = Date.parse(body.expiresAt);
    // the field holds whole minutes
    if (id === 3 ? body.expiresAt !== ahead : at <= before + 7 * DAY - 60_000 || at > Date.now() + 7 * DAY) throw new Error(`${current}: rule ${id} expires ${body.expiresAt}`);
    await see(button('Edit', id), `Edit rule ${id}`, 'console.log');
  }
  await button('Unmute', 4).click();
  await button('Unmute', 4).waitFor({ state: 'detached', timeout: WAIT_MS });
  if (JSON.stringify(sent.at(-1)) !== '["PATCH",4,{"muted":false}]') throw new Error(`${current}: Unmute sent ${JSON.stringify(sent.at(-1))}`);
  if (!await button('Use again', 4).evaluate((el) => el === document.activeElement)) throw new Error(`${current}: the focus is lost with the Unmute button`);
});

// the seed stores no H1 candles, so the page of the link opens on a timeframe without any
scenario('a rule that is not watched links to its instrument and timeframe', async (page) => {
  let hint;
  await page.route(LIVE, (route) => route.fulfill({ status: 503, json: { error: 'the candles of SMOKE/TEST H1 could not be loaded', hint } }));
  await listRules(page, () => [listedRule(1), listedRule(2, { timeframe: 'H1', reason: 'pair not watched' }),
    listedRule(3, { reason: 'pair not watched', conditions: [{ kind: 'news_escalation', threshold: 0 }] })]);
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await see(alertRulesCard(page).getByRole('listitem').nth(2).getByText('News conditions are not available yet, so this rule never fires.', { exact: true }), 'the news sentence', 'console.log');
  const link = alertRulesCard(page).getByRole('link', { name: /^Watch / });
  await see(link, 'Watch SMOKE/TEST H1', 'console.log');
  if ((await link.allTextContents()).join() !== 'Watch SMOKE/TEST H1') throw new Error(`${current}: the links are ${await link.allTextContents()}`);
  await link.click();
  await page.waitForURL(BASE + '/instruments/smoke-test?granularity=H1', { timeout: WAIT_MS });
  await see(page.getByRole('checkbox', { name: 'Signal alerts H1', exact: true }), 'Signal alerts H1', 'console.log');
  await see(page.getByText('No candles for this granularity.', { exact: true }), 'the text of the empty chart', 'console.log');
  await see(page.getByText('Live data unavailable: the candles of SMOKE/TEST H1 could not be loaded.', { exact: true }), 'the failed load', 'console.log');
  if (await page.locator('main').getByText(/imported history/).count()) throw new Error(`${current}: the page without candles names a history`);
  hint = 'check the keeper in health'; // the api adds it when the keeper reports the pair
  await page.reload({ waitUntil: 'load' });
  await see(page.getByText('Live data unavailable: the candles of SMOKE/TEST H1 could not be loaded: check the keeper in health.', { exact: true }), 'the hint to health', 'console.log');
});

scenario('Add a rule opens the chart of the chosen pair and the copilot with the message field in view', async (page) => {
  await listRules(page, () => []);
  await page.route('**/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: { watchers: 'SMOKE/TEST|M5, SMOKE/TEST|H1' } } }));
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const card = alertRulesCard(page);
    await press(card.getByText('Add a rule', { exact: true }), 'Add a rule', 'console.log');
    const links = (await card.locator('details a').allTextContents()).join();
    if (links !== 'SMOKE/TEST M5,SMOKE/TEST H1') throw new Error(`${current}: the links are ${links}`);
    await card.getByRole('link', { name: 'SMOKE/TEST H1', exact: true }).click();
    await page.waitForURL(BASE + '/instruments/smoke-test?granularity=H1', { timeout: WAIT_MS });
    await see(copilot(page).getByText('Smoke test, H1', { exact: true }), 'the copilot with Smoke test, H1', 'console.log');
    await expect(messageField(page)).toBeInViewport({ ratio: 1 });
    if (await page.getByText('Ask the copilot', { exact: true }).count()) throw new Error(`${current}: the page still has the card of the chat`);
  }
});

scenario('a sent signal raises one browser notification', async (page) => {
  // the H1 bar that closed last: its open is already more than 30 minutes ago
  const time = new Date(Math.floor(Date.now() / 3600e3 - 1) * 3600e3).toISOString();
  await page.route('**/api/v1/settings', (route) => route.fulfill({ status: 200, json: { revision: 1, settings: { watchers: 'SMOKE/TEST|H1' } } }));
  let sent = false; // the owner stores the row first and marks it as sent later
  await page.route('**/api/v1/signals?*', (route) => {
    const q = new URL(route.request().url()).searchParams;
    const row = { instrument: 'SMOKE/TEST', granularity: 'H1', time, kind: 'supertrend-flip', signal: 'buy', price: 70, verdict: sent ? 'unfiltered' : null, reason: null, notified: sent ? 1 : 0 };
    return route.fulfill({ status: 200, json: { signals: q.get('instrument') === 'SMOKE/TEST' && q.get('granularity') === 'H1' ? [row] : [] } });
  });
  const raised = await recordNotifications(page);
  const title = 'Buy flip SMOKE/TEST H1 at 70';
  const row = page.locator('tr', { hasText: title });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.getByLabel('hide filtered-out signals').uncheck();
  await see(row.getByText('not alerted', { exact: true }), 'not alerted', 'console.log');
  const recent = page.locator('section.card', { has: page.getByRole('heading', { name: 'Recent', exact: true }) });
  if (await recent.getByRole('alert').count()) throw new Error(`${current}: the Recent card shows an error`);
  const unsent = await raised();
  if (unsent) throw new Error(`${current}: raised "${unsent}" for an unsent signal`);
  sent = true;
  await page.reload({ waitUntil: 'load' });
  await see(row.getByText('sent', { exact: true }), 'sent', 'console.log');
  await see(row.getByText('No filter', { exact: true }), 'No filter', 'console.log');
  const first = await raised();
  if (first !== title) throw new Error(`${current}: raised "${first}", want one "${title}"`);
  await page.evaluate(() => window.raised[0].onclick());
  await page.waitForURL(BASE + `/instruments/smoke-test?granularity=H1&t=${encodeURIComponent(time)}`, { timeout: WAIT_MS });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.reload({ waitUntil: 'load' });
  const again = await raised();
  if (again) throw new Error(`${current}: raised "${again}" again after a reload`);
});

// 400 bars of each timeframe from the time of the page on. A bar after that time is always new enough for a notification.
const LINK_START = '2026-12-22T12:00:00.000Z';
const linkBar = (timeframe, i) => new Date(Date.parse(LINK_START) + i * { M5: 300e3, H1: 3600e3 }[timeframe]).toISOString();
// answers one fired rule for each [timeframe, bar] and the chart data and the agents of the instrument, and gives the timeframe of each read of the page
const notificationLinks = async (page, bars, agents = []) => {
  await listRules(page, () => bars.map(([timeframe, i], n) => listedRule(n + 1, { timeframe, lastFire: { barTime: linkBar(timeframe, i), close: 90 + i / 100, delivery: 'sent' } })));
  const reads = [];
  const { granularities: _, ...detail } = await api('GET', '/instruments/smoke-test');
  await page.route(/\/api\/v1\/instruments\/smoke-test(?:\/live)?(?:\?|$)/, (route) => {
    const { pathname, searchParams } = new URL(route.request().url());
    const granularity = searchParams.get('granularity') ?? 'M5';
    const candles = Array.from({ length: 400 }, (__, i) => ({ time: linkBar(granularity, i), open: 90 + i / 100, high: 91 + i / 100, low: 89 + i / 100, close: 90 + i / 100, volume: 100, complete: true }));
    if (!pathname.endsWith('/live')) {
      reads.push(granularity);
      return route.fulfill({ json: { ...detail, agents, granularity, granularities: ['M5', 'H1'].map((g) => ({ granularity: g, candles: 400, last: null })), candles, signals: [], trades: [] } });
    }
    return route.fulfill({ json: { source: 'store', symbol: 'SMOKE/TEST', fetchedAt: LINK_START, candles, supertrend: [], signals: [] } });
  });
  await recordNotifications(page);
  await page.clock.install({ time: LINK_START });
  return reads;
};
// clicks the notification of the bar and waits for its address
const clickNotification = async (page, timeframe, i) => {
  const title = `SMOKE/TEST ${timeframe} alert rule `, close = `fired at close ${90 + i / 100}`;
  await page.waitForFunction(([a, b]) => window.raised.some((n) => n.title.startsWith(a) && n.title.endsWith(b)), [title, close], { timeout: WAIT_MS })
    .catch(() => { throw new Error(`${current}: no notification "${title}N ${close}"`); });
  await page.evaluate(([a, b]) => window.raised.find((n) => n.title.startsWith(a) && n.title.endsWith(b)).onclick(), [title, close]);
  await page.waitForURL(`${BASE}/instruments/smoke-test?granularity=${timeframe}&t=${encodeURIComponent(linkBar(timeframe, i))}`, { timeout: WAIT_MS });
};
// a reload of the site removes the mark
const markWindow = (page) => page.evaluate(() => { window.sameLoad = true; });
const sameLoad = async (page, step) => {
  if (!await page.evaluate(() => window.sameLoad)) throw new Error(`${current}: ${step} reloaded the site`);
};

scenario('three notifications of one instrument each show their timeframe and mark their bar without a reload', async (page) => {
  // each bar lies outside the view that the bar before leaves
  const bars = [['H1', 350], ['H1', 100], ['M5', 50]];
  const reads = await notificationLinks(page, bars);
  await page.route('**/api/v1/settings', (route) => route.fulfill({ json: { revision: 1, settings: {} } })); // a watched pair changes the name of its button
  await page.goto(BASE + '/instruments/smoke-test?granularity=M5', { waitUntil: 'load' });
  await see(page.getByRole('heading', { name: 'Chart · M5', exact: true }), 'Chart · M5', 'console.log');
  const chart = page.locator('.chart-card svg[role="img"]');
  await see(chart, 'the chart', 'console.log');
  await openCopilot(page);
  await markWindow(page);
  for (const [timeframe, i] of bars) {
    const step = `the notification of ${timeframe} bar ${i}`;
    await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
    await clickNotification(page, timeframe, i);
    await see(page.getByRole('heading', { name: `Chart · ${timeframe}`, exact: true }), `Chart · ${timeframe}`, 'console.log');
    await see(page.getByRole('button', { name: timeframe, exact: true, pressed: true }), `the pressed ${timeframe} button`, 'console.log');
    await see(page.getByRole('note', { name: 'Alert', exact: true }).getByText(`price then ${(90 + i / 100).toFixed(3)}`), `the price of ${step}`, 'console.log');
    const mark = chart.getByText('alert', { exact: true });
    await see(mark, `the mark of ${step}`, 'console.log');
    const [at, box] = [await mark.boundingBox(), await chart.boundingBox()];
    if (at.x < box.x || at.x + at.width > box.x + box.width || at.y < 0 || at.y + at.height > 900) throw new Error(`${current}: the mark of ${step} is at ${JSON.stringify(at)} in ${JSON.stringify(box)}`);
    const shown = Number(/of (\d+) bars/.exec(await chart.getAttribute('aria-label'))[1]);
    if (shown < 400 - i) throw new Error(`${current}: the chart shows ${shown} bars, so bar ${i} is outside`);
    await sameLoad(page, step);
    await expect(copilot(page), step).toBeVisible();
  }
  // a click on a timeframe button writes the address, which must not bring an earlier timeframe back
  await page.getByRole('button', { name: 'H1', exact: true }).click();
  await see(page.getByRole('heading', { name: 'Chart · H1', exact: true }), 'Chart · H1', 'console.log');
  await page.getByRole('note', { name: 'Alert', exact: true }).waitFor({ state: 'detached', timeout: WAIT_MS });
  if (new URL(page.url()).search !== '?granularity=H1') throw new Error(`${current}: after the timeframe click the address is ${page.url()}`);
  const order = reads.filter((g, i) => g !== reads[i - 1]).join();
  if (order !== 'M5,H1,M5,H1') throw new Error(`${current}: the page read the timeframes ${order}`);
});

scenario('a notification whose timeframe cannot be read marks its bar after the next good read', async (page) => {
  await notificationLinks(page, [['H1', 100]]);
  let down = true;
  await page.route('**/api/v1/instruments/smoke-test?granularity=H1', (route) => (down ? route.fulfill({ status: 500, json: { error: 'H1 read failed' } }) : route.fallback()));
  await page.goto(BASE + '/instruments/smoke-test?granularity=M5', { waitUntil: 'load' });
  await see(page.getByRole('heading', { name: 'Chart · M5', exact: true }), 'Chart · M5', 'console.log');
  await clickNotification(page, 'H1', 100);
  await see(page.getByRole('alert').filter({ hasText: 'H1 read failed' }), 'H1 read failed', 'console.log');
  await see(page.getByRole('heading', { name: 'Chart · M5', exact: true }), 'Chart · M5', 'console.log');
  const chart = page.locator('.chart-card svg[role="img"]');
  await see(chart, 'the chart of M5 while H1 cannot be read', 'console.log');
  await see(page.locator('.chart-aside', { hasText: 'imported history through' }), 'imported history through', 'console.log');
  const want = `?granularity=H1&t=${encodeURIComponent(linkBar('H1', 100))}`;
  if (new URL(page.url()).search !== want) throw new Error(`${current}: after the failed read the address is ${page.url()}`);
  down = false;
  await page.clock.fastForward(16000); // jumps over the 15 s interval
  await see(page.getByRole('heading', { name: 'Chart · H1', exact: true }), 'Chart · H1', 'console.log');
  await see(chart.getByText('alert', { exact: true }), 'the mark of H1 bar 100', 'console.log');
  await page.getByRole('alert').filter({ hasText: 'H1 read failed' }).waitFor({ state: 'detached', timeout: WAIT_MS });
});

scenario('a timeframe read that fails after a change of the page keeps the address of the new page', async (page) => {
  await notificationLinks(page, []);
  await page.goto(BASE + '/instruments/smoke-test?granularity=M5', { waitUntil: 'load' });
  await see(page.getByRole('heading', { name: 'Chart · M5', exact: true }), 'Chart · M5', 'console.log');
  const url = BASE + '/api/v1/instruments/smoke-test?granularity=H1';
  const read = await heldBy(page, url, () => page.getByRole('button', { name: 'H1', exact: true }).click());
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Runs', exact: true }).click();
  await page.waitForURL(BASE + '/runs', { timeout: WAIT_MS });
  await page.getByRole('heading', { name: 'Chart · M5', exact: true }).waitFor({ state: 'detached', timeout: WAIT_MS });
  await Promise.all([page.waitForResponse(url), read.fulfill({ status: 500, json: { error: 'H1 read failed' } })]);
  await page.waitForTimeout(500); // the closed page would write the address after the answer
  if (page.url() !== BASE + '/runs') throw new Error(`${current}: after the failed read the address is ${page.url()}`);
});

scenario('a timeframe read that fails while another page still loads does not cancel the change of the page', async (page) => {
  await notificationLinks(page, []);
  const { runs: [{ id }] } = await api('GET', '/runs?limit=1');
  await page.goto(BASE + '/instruments/smoke-test?granularity=M5', { waitUntil: 'load' });
  await see(page.getByRole('heading', { name: 'Chart · M5', exact: true }), 'Chart · M5', 'console.log');
  const url = BASE + '/api/v1/instruments/smoke-test?granularity=H1';
  const read = await heldBy(page, url, () => page.getByRole('button', { name: 'H1', exact: true }).click());
  const load = await heldBy(page, new RegExp(`/runs/${id}\\?.*_rsc=`), () => page.evaluate((path) => window.next.router.push(path), `/runs/${id}`));
  await Promise.all([page.waitForResponse(url), read.fulfill({ status: 500, json: { error: 'H1 read failed' } })]);
  await page.waitForTimeout(500); // the old page would write its address after the answer
  await load.continue();
  await see(page.getByRole('heading', { name: `Run #${id}`, exact: true }), `Run #${id}`, 'console.log');
  expect(page.url()).toBe(`${BASE}/runs/${id}`);
});

scenario('an agent request that ends after a change of the page starts no read and keeps the address of the new page', async (page) => {
  await notificationLinks(page, [], [{ id: 'closed-page', name: 'One', granularity: 'M5', runtime: 'llm', enabled: false }]);
  await page.goto(BASE + '/instruments/smoke-test?granularity=M5', { waitUntil: 'load' });
  const toggle = agentsCard(page).getByRole('checkbox', { name: 'One M5 agent on', exact: true });
  await see(toggle, 'the switch of the agent', 'console.log');
  const agentUrl = BASE + '/api/v1/agents/closed-page', url = BASE + '/api/v1/instruments/smoke-test?granularity=H1';
  const change = await heldBy(page, agentUrl, () => toggle.click());
  await page.route(url, (route) => route.fulfill({ status: 500, json: { error: 'H1 read failed' } }));
  await heldBy(page, url, () => page.getByRole('button', { name: 'H1', exact: true }).click()); // this read gets no answer
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Runs', exact: true }).click();
  await page.waitForURL(BASE + '/runs', { timeout: WAIT_MS });
  await page.getByRole('heading', { name: 'Chart · M5', exact: true }).waitFor({ state: 'detached', timeout: WAIT_MS });
  let reads = 0;
  page.on('request', (r) => { if (r.url() === url) reads++; });
  await Promise.all([page.waitForResponse(agentUrl), change.fulfill({ json: { ok: true } })]);
  await page.waitForTimeout(500); // the closed page would read the instrument and write the address after the answer
  if (reads) throw new Error(`${current}: the closed page read the instrument ${reads} times`);
  if (page.url() !== BASE + '/runs') throw new Error(`${current}: after the agent request the address is ${page.url()}`);
});

scenario('a row of the Runs page and a notification change the page without a reload', async (page) => {
  await notificationLinks(page, [['H1', 100]]);
  const { runs: [{ id }] } = await api('GET', '/runs?limit=1');
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  const row = page.locator('tbody tr', { has: page.getByRole('link', { name: `#${id}`, exact: true }) });
  await see(row, `#${id}`, 'api.log');
  await openCopilot(page);
  await markWindow(page);
  await row.locator('td').nth(1).click(); // beside the link of the row
  await see(page.getByRole('heading', { name: `Run #${id}`, exact: true }), `Run #${id}`, 'api.log');
  await sameLoad(page, 'the row');
  await expect(copilot(page), 'after the row').toBeVisible();
  await clickNotification(page, 'H1', 100);
  await see(page.getByRole('heading', { name: 'Chart · H1', exact: true }), 'Chart · H1', 'console.log');
  await sameLoad(page, 'the notification');
  await expect(copilot(page), 'after the notification').toBeVisible();
});

scenario('a rejected proposal shows its rejection in the feed and raises no browser notification', async (page) => {
  const run = (id, agentName, validation) => ({ id, status: 'succeeded', agentName, finishedAt: new Date().toISOString(), proposal: { action: 'open', side: 'long', reasoning: 'Trend is up.' }, validation: { freshnessSeconds: 1, priceUsed: 1, committed: false, ...validation } });
  await page.route('**/api/v1/runs?limit=40', (route) => route.fulfill({ json: { runs: [
    run(1, 'Rejected agent', { valid: false, reasons: ['too late', 'the price is stale'] }), run(2, 'Accepted agent', { valid: true, reasons: [] }),
  ] } }));
  await page.addInitScript(() => { localStorage['ms.notify.prefs'] = JSON.stringify({ signal: false, proposal: true, trade: false }); });
  const raised = await recordNotifications(page);
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  const got = await raised();
  if (got !== 'Accepted agent proposes to open long') throw new Error(`${current}: raised "${got}"`);
  const body = await page.evaluate(() => window.raised[0].body);
  if (body !== 'Trend is up.') throw new Error(`${current}: the notification reads "${body}"`);
  for (const [agent, detail] of [['Rejected', 'Rejected by the safety checks: too late; the price is stale'], ['Accepted', 'Trend is up.']]) {
    const row = page.locator('tr', { has: page.getByRole('link', { name: `${agent} agent proposes to open long`, exact: true }) });
    await see(row.getByText(detail, { exact: true }), detail, 'console.log');
  }
});

scenario('the wizard creates a strategy after a coach proposal is undone', async (page) => {
  const name = 'E2E wizard undo', edit = 'Edited by hand before the coach.', proposal = 'Proposed by the stubbed coach.';
  await page.route(GRILL, (route) => route.fulfill({ status: 200, json: { reply: 'A rewrite.', turn: { prompt: proposal } } }));
  const editor = await wizardReview(page, name);
  const generated = await editor.inputValue();
  if (!generated.startsWith(`Strategy ${name} for SMOKE/TEST on M5.`)) throw new Error(`the wizard prompt reads "${generated}"`);
  // a hand edit tells a restored text from a regenerated one
  await editor.fill(edit);
  // a click on the label text must reach the text box, not the button that appears beside it after an edit
  await see(page.getByText('Regenerate from my answers', { exact: true }), 'Regenerate from my answers', 'console.log');
  await holds(editor, edit, 'console.log'); // the text box keeps its name beside the button
  await press(page.getByText('Strategy prompt. You can edit it.'), 'Strategy prompt. You can edit it.', 'console.log');
  await holds(editor, edit, 'console.log');
  if (!await editor.evaluate((el) => el === document.activeElement)) throw new Error('a click on the label text did not focus the text box');
  await press(page.getByRole('button', { name: 'Start the coach', exact: true }), 'Start the coach', 'console.log');
  await holds(editor, proposal, 'console.log');
  await press(page.getByRole('button', { name: 'Undo the proposal', exact: true }), 'Undo the proposal', 'console.log');
  await holds(editor, edit, 'console.log');
  await press(page.getByRole('button', { name: 'Create strategy', exact: true }), 'Create strategy', 'console.log');
  await see(page.getByRole('status').filter({ hasText: `Created ${name}.` }), `Created ${name}.`, 'api.log');
  const { versions } = await readStrategy(name);
  if (versions.length !== 1 || versions[0].version !== 1 || versions[0].prompt !== edit) throw new Error(`the API holds ${JSON.stringify(versions)}, want version 1 with the text from before the proposal`);
});

scenario('a failed coach reply shows the error and keeps the draft', async (page) => {
  const name = 'E2E coach error', draft = 'Unsaved draft before the coach fails.';
  await createStrategy(name, 'Saved text of the coach error check.');
  await page.route(GRILL, (route) => route.fulfill({ status: 503, json: { error: 'Coach unavailable' } }));
  const editor = await openStrategy(page, name, 'Saved text of the coach error check.');
  await editor.fill(draft);
  await press(page.getByRole('button', { name: 'Start the coach', exact: true }), 'Start the coach', 'console.log');
  await see(page.getByRole('alert').filter({ hasText: 'Coach unavailable' }), 'Coach unavailable', 'console.log');
  await holds(editor, draft, 'console.log');
});

const noSlashDate = async (page) => {
  const found = (await page.locator('main').innerText()).match(/.*\d+\/\d+\/\d+.*/);
  if (found) throw new Error(`${current}: the page shows a date with slashes: ${found[0]}`);
};

scenario('a backtest result stays while the wizard prompt is edited', async (page) => {
  const stats = { trades: 12, winRate: 0.5, expectancy: 0.2, profitFactor: 1.4, maxDrawdownR: 2 };
  const baseline = { params: { stopAtr: 1.5, rr: 2, maxBars: 60, minAdx: 0, minVolume: 0 }, train: stats, test: stats };
  const backtest = { instrument: 'SMOKE/TEST', granularity: 'M5', from: '2026-11-01T00:00:00Z', to: '2026-11-20T00:00:00Z', candles: 5000, flips: 40, tried: 192, baseline, candidates: [], caveats: ['Stubbed backtest caveat'] };
  await page.route(BASE + '/api/v1/strategies/autogrill', (route) => route.fulfill({ status: 200, json: { backtest, turn: null } }));
  const editor = await wizardReview(page, 'E2E wizard auto');
  await press(page.getByRole('button', { name: 'Auto (backtest)', exact: true }), 'Auto (backtest)', 'console.log');
  await press(page.getByRole('button', { name: 'Test settings automatically', exact: true }), 'Test settings automatically', 'console.log');
  const result = page.getByText('Stubbed backtest caveat', { exact: true });
  await see(result, 'Stubbed backtest caveat', 'console.log');
  await see(page.getByText(/^SMOKE\/TEST M5 · [A-Z][a-z]{2} \d+ to Nov \d+ · 5,000 candles/), 'the dates of the backtest', 'console.log');
  await noSlashDate(page);
  await editor.fill('Edited while the result is shown.');
  // the button appears only after the page has processed the edit
  await see(page.getByText('Regenerate from my answers', { exact: true }), 'Regenerate from my answers', 'console.log');
  if (!await result.isVisible()) throw new Error('the backtest result disappeared after an edit of the prompt');
});

scenario('a late coach reply does not change another strategy', async (page) => {
  const first = 'E2E late reply first', second = 'E2E late reply second', text = 'Saved text of the second strategy.';
  await createStrategy(first, 'Saved text of the first strategy.');
  await createStrategy(second, text);
  const release = Promise.withResolvers();
  await page.route(GRILL, async (route) => {
    if (route.request().postDataJSON().name === second) return route.fulfill({ status: 200, json: { reply: 'Reply for the second strategy.' } });
    await release.promise;
    return route.fulfill({ status: 200, json: { reply: 'Late.', turn: { prompt: 'Late proposal for the first strategy.' } } });
  });
  const editor = await openStrategy(page, first, 'Saved text of the first strategy.');
  const start = page.getByRole('button', { name: 'Start the coach', exact: true });
  await Promise.all([page.waitForRequest(GRILL), press(start, 'Start the coach', 'console.log')]);
  await press(page.getByRole('button', { name: new RegExp(`^${second}`) }), second, 'api.log');
  await holds(editor, text, 'api.log');
  const late = page.waitForResponse(GRILL);
  release.resolve();
  await (await late).finished();
  // this later round trip renders only after the page has processed the late reply
  await press(start, 'Start the coach', 'console.log');
  await see(page.getByText('Reply for the second strategy.', { exact: true }), 'Reply for the second strategy.', 'console.log');
  await holds(editor, text, 'console.log');
  if (await page.getByRole('button', { name: 'Undo the proposal', exact: true }).count()) throw new Error('the second strategy offers to undo a proposal of the first');
});

scenario('a stale tab cannot overwrite a saved strategy', async (page) => {
  const name = 'E2E two tabs', original = 'Text that both tabs load.', saved = 'Saved by the first tab.', draft = 'Draft of the stale tab.';
  await createStrategy(name, original);
  // the runner's page is the stale tab, so a failure screenshot shows the conflict
  const other = await page.context().newPage();
  const editor = await openStrategy(page, name, original);
  const otherEditor = await openStrategy(other, name, original);
  await editor.fill(draft);
  await otherEditor.fill(saved);
  await press(other.getByRole('button', { name: 'Save as v2', exact: true }), 'Save as v2', 'console.log');
  await see(other.getByRole('status').filter({ hasText: 'Saved as a new version.' }), 'Saved as a new version.', 'api.log');
  await press(page.getByRole('button', { name: 'Save as v2', exact: true }), 'Save as v2', 'console.log');
  const conflict = page.getByRole('alert').filter({ hasText: 'The current version is v2. Your draft is kept until you reload.' });
  await see(conflict, 'Your draft is kept until you reload.', 'api.log');
  await holds(editor, draft, 'console.log');
  const prompts = (await readStrategy(name)).versions.map((v) => v.prompt);
  if (prompts.join('|') !== `${saved}|${original}`) throw new Error(`the API holds the versions ${JSON.stringify(prompts)}`);
  // a tap on the open strategy loads nothing, so the conflict and its Reload button stay
  await press(listRow(page, name), name, 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, original, 'console.log');
  await press(conflict.getByRole('button', { name: 'Reload', exact: true }), 'Reload', 'console.log');
  await holds(editor, saved, 'api.log');
});

const SIZES = [{ width: 1440, height: 900 }, { width: 390, height: 844 }];
// waits until the whole element stands between the menu and the lower edge of the screen
const onScreen = async (locator, text) => {
  await see(locator, text, 'console.log');
  await locator.page().waitForFunction((el) => {
    const { top, bottom } = el.getBoundingClientRect();
    return top >= document.querySelector('.nav').getBoundingClientRect().bottom && bottom <= innerHeight;
  }, await locator.elementHandle(), { timeout: WAIT_MS }).catch(async () => { throw new Error(`${current}: "${text}" is outside the screen at ${locator.page().viewportSize().width} px: ${JSON.stringify(await locator.boundingBox())}`); });
};
const versionRow = (page, v) => page.locator('table.versions tbody tr').filter({ hasText: new RegExp(`^v${v}(?!\\d)`) });
const listRow = (page, name) => page.getByRole('listitem').getByRole('button', { name: new RegExp(`^${name} `) });
const discard = (page) => page.getByRole('dialog', { name: 'Discard your unsaved changes?', exact: true });
const answer = async (dialog, button) => {
  await press(dialog.getByRole('button', { name: button, exact: true }), button, 'console.log');
  await dialog.waitFor({ state: 'hidden', timeout: WAIT_MS });
};
const asked = (page) => see(discard(page), 'Discard your unsaved changes?', 'console.log');
const notAsked = async (page) => { if (await discard(page).isVisible()) throw new Error(`${current}: the page asks without unsaved text`); };

scenario('Load compares with the active version, and Save and Activate show their result', async (page) => {
  for (const size of SIZES) {
    const name = `E2E versions ${size.width}`, first = 'Line that stays.\nLine of version 1.', second = 'Line that stays.\nLine of version 2.';
    await createStrategy(name, first);
    await createStrategy(name, second, 1);
    await page.setViewportSize(size);
    const editor = await openStrategy(page, name, second);
    await press(versionRow(page, 1).getByRole('button', { name: 'Load', exact: true }), 'Load', 'console.log');
    await holds(editor, first, 'console.log');
    await onScreen(editor, 'Strategy prompt');
    await see(page.getByText('Changes against v2', { exact: true }), 'Changes against v2', 'console.log');
    const marked = await page.locator('.diff > div:is(.d-add, .d-del)').allInnerTexts();
    if (marked.join('|') !== '- Line of version 2.|+ Line of version 1.') throw new Error(`${current}: the comparison marks ${JSON.stringify(marked)}`);
    // a loaded version is no unsaved text
    await press(versionRow(page, 2).getByRole('button', { name: 'Load', exact: true }), 'Load', 'console.log');
    await notAsked(page);
    await holds(editor, second, 'console.log');
    await onScreen(editor, 'Strategy prompt');

    const result = async (text) => {
      const message = page.getByRole('status').filter({ hasText: text });
      await onScreen(message, text);
      if (await page.evaluate(() => document.activeElement === document.body)) throw new Error(`${current}: the focus is on the page body after "${text}" at ${size.width} px`);
    };
    await editor.fill('Text of version 3.');
    await press(page.getByRole('button', { name: 'Save as v3', exact: true }), 'Save as v3', 'console.log');
    await result('Saved as a new version. It is active now.');
    await press(versionRow(page, 1).getByRole('button', { name: 'Activate', exact: true }), 'Activate', 'console.log');
    await notAsked(page);
    await result('v1 is active again.');
    await holds(editor, first, 'console.log');
  }
});

scenario('unsaved strategy text is replaced only after a question', async (page) => {
  const name = 'E2E unsaved', other = 'E2E unsaved other', stored = 'Stored version 2.', text = 'Text that nobody saved.';
  await createStrategy(name, 'Stored version 1.');
  await createStrategy(name, stored, 1);
  await createStrategy(other, 'Stored text of the other strategy.');
  const editor = await openStrategy(page, name, stored);
  const openers = {
    'a list tap': listRow(page, other),
    Load: versionRow(page, 1).getByRole('button', { name: 'Load', exact: true }),
    Activate: versionRow(page, 1).getByRole('button', { name: 'Activate', exact: true }),
    'New strategy': page.getByRole('button', { name: 'New strategy', exact: true }),
  };
  await editor.fill(text);
  for (const [what, opener] of Object.entries(openers)) {
    await press(opener, what, 'console.log');
    await asked(page);
    await answer(discard(page), 'Cancel');
    await holds(editor, text, 'console.log');
    if (!await opener.evaluate((el) => el === document.activeElement)) throw new Error(`${current}: the focus did not return to ${what}`);
  }
  if ((await readStrategy(name)).versions.find((v) => v.active).version !== 2) throw new Error(`${current}: Cancel activated version 1`);
  await press(page.getByRole('button', { name: 'Archive', exact: true }), 'Archive', 'console.log');
  const archive = page.getByRole('dialog', { name: `Archive ${name}?`, exact: true });
  await see(archive.getByText('Your unsaved changes are lost.'), 'Your unsaved changes are lost.', 'console.log');
  await answer(archive, 'Cancel');

  await press(openers.Load, 'Load', 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, 'Stored version 1.', 'console.log');
  await press(page.getByRole('button', { name: 'Archive', exact: true }), 'Archive', 'console.log');
  await see(archive, `Archive ${name}?`, 'console.log');
  if (await archive.getByText('Your unsaved changes are lost.').count()) throw new Error(`${current}: the Archive dialog warns about a loaded version`);
  await answer(archive, 'Cancel');
  await editor.fill(text);
  await press(openers.Activate, 'Activate', 'console.log');
  await answer(discard(page), 'Discard');
  await see(page.getByRole('status').filter({ hasText: 'v1 is active again.' }), 'v1 is active again.', 'api.log');
  await editor.fill(text);
  await press(openers['New strategy'], 'New strategy', 'console.log');
  await answer(discard(page), 'Discard');
  await press(page.getByRole('button', { name: 'Cancel', exact: true }), 'Cancel', 'console.log');
  await holds(editor, 'Stored version 1.', 'console.log');
  await editor.fill(text);
  await press(openers['a list tap'], other, 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, 'Stored text of the other strategy.', 'api.log');
});

scenario('no link to the page Bots drops unsaved strategy text without a question', async (page) => {
  const name = 'E2E way to the bots', stored = 'Stored text.', text = 'Text that nobody saved.';
  await createStrategy(name, stored);
  await page.route(BASE + '/api/v1/strategies', async (route) => { // a bot uses it, so its page has the sentence with the link
    const response = await route.fetch(), { strategies } = await response.json();
    return route.fulfill({ response, json: { strategies: strategies.map((s) => (s.name === name ? { ...s, bots: 1 } : s)) } });
  });
  for (const [what, link] of [
    ['the row', page.getByRole('navigation', { name: 'Bots', exact: true }).getByRole('link', { name: 'Paper bots', exact: true })],
    ['the menu', page.getByRole('navigation', { name: 'Main', exact: true }).getByRole('link', { name: 'Bots', exact: true })],
    ['the sentence', page.locator('main p').getByRole('link', { name: 'Paper bots', exact: true })],
  ]) {
    const editor = await openStrategy(page, name, stored);
    await editor.fill(text);
    await press(link, what, 'console.log');
    await asked(page);
    await answer(discard(page), 'Cancel');
    await holds(editor, text, 'console.log');
    await expect(link, what).toBeFocused();
    await press(link, what, 'console.log');
    await answer(discard(page), 'Discard');
    await page.waitForURL(BASE + '/bots', { timeout: WAIT_MS });
    await openStrategy(page, name, stored);
    await press(link, what, 'console.log');
    await page.waitForURL(BASE + '/bots', { timeout: WAIT_MS });
    await notAsked(page);
  }
});

scenario('a late strategy answer replaces no typed text', async (page) => {
  const name = 'E2E pending answer', stored = 'Stored text of the pending answer check.', saved = 'Saved while the answer is late.';
  const other = 'E2E pending other', otherText = 'Stored text of the other pending check.', typed = 'Typed after a later tap.';
  await createStrategy(name, stored);
  await createStrategy(other, otherText);
  const editor = await openStrategy(page, other, otherText);
  const detail = BASE + `/api/v1/strategies/${encodeURIComponent(name)}`;
  const held = [];
  await page.route(detail, (route) => { held.push(route); });
  const pending = async (locator, text) => {
    await Promise.all([page.waitForRequest(detail), press(locator, text, 'console.log')]);
    await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100))); // the state of the press is rendered
  };
  const noEditor = async (when) => { if (await editor.count()) throw new Error(`${current}: the editor is shown ${when}`); };

  // a second tap makes the first answer stale, so the editor waits for the second one
  await pending(listRow(page, name), name);
  await noEditor('while the answer is late');
  await pending(listRow(page, name), name);
  const stale = page.waitForResponse(detail);
  await held.shift().continue();
  await (await stale).finished();
  await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100)));
  await noEditor('after the answer of an earlier tap');
  await held.shift().continue();
  await holds(editor, stored, 'api.log');

  // the failure of an earlier tap shows nothing over the strategy that a later tap opened
  const failure = page.getByRole('alert').filter({ hasText: 'Strategy unavailable' });
  const openOther = async () => {
    await press(listRow(page, other), other, 'console.log');
    await holds(editor, otherText, 'api.log');
  };
  await openOther();
  await pending(listRow(page, name), name);
  await openOther();
  await editor.fill(typed);
  const late = page.waitForResponse(detail);
  await held.shift().fulfill({ status: 503, json: { error: 'Strategy unavailable' } });
  await (await late).finished();
  await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100)));
  if (await failure.count()) throw new Error(`${current}: the failure of an earlier tap is shown over ${other}`);
  await holds(editor, typed, 'console.log');
  await editor.fill(otherText);

  // a failed tap leaves the list, and the next tap opens the strategy
  await pending(listRow(page, name), name);
  await held.shift().fulfill({ status: 503, json: { error: 'Strategy unavailable' } });
  await see(failure, 'Strategy unavailable', 'console.log');
  await pending(listRow(page, name), name);
  await held.shift().continue();
  await holds(editor, stored, 'api.log');

  await editor.fill(saved);
  const steps = [['Save as v2', page, 'Saved as a new version. It is active now.', saved], ['Activate', versionRow(page, 1), 'v1 is active again.', stored]];
  for (const [button, scope, message, want] of steps) {
    await pending(scope.getByRole('button', { name: button, exact: true }), button);
    if (!await editor.evaluate((el) => el.readOnly)) throw new Error(`${current}: the editor takes text while ${button} runs`);
    await held.shift().continue();
    await see(page.getByRole('status').filter({ hasText: message }), message, 'api.log');
    await holds(editor, want, 'api.log');
    if (await page.evaluate(() => document.activeElement === document.body)) throw new Error(`${current}: the focus is on the page body after ${button}`);
  }
  await editor.fill('Typed after the answer.'); // fill waits until the editor takes text again
});

scenario('an address and a list tap open the strategy on a phone, an unknown name opens none, and a tap replaces the wizard', async (page) => {
  const name = 'E2E tap first', other = 'E2E tap second', text = 'Stored text of the first strategy.', otherText = 'Stored text of the second strategy.';
  await createStrategy(name, text);
  await createStrategy(other, otherText);
  await page.setViewportSize(SIZES[1]);
  await page.goto(BASE + '/strategies', { waitUntil: 'load' });
  await see(promptBox(page), 'the first strategy', 'console.log');
  if (await page.evaluate(() => scrollY)) throw new Error(`${current}: a page load without a name scrolled`);
  await page.goto(BASE + '/strategies?name=E2E%20missing', { waitUntil: 'load' });
  await expect(page.locator('main').getByRole('alert')).toHaveText('The strategy E2E missing does not exist', { timeout: WAIT_MS });
  if (await promptBox(page).count()) throw new Error(`${current}: an unknown name opens a strategy`);
  // the results arrive after the scroll and must not push the strategy away
  let editor;
  const results = await heldBy(page, BASE + '/api/v1/evaluation', async () => { editor = await openStrategy(page, name, text); });
  const heading = (n) => page.getByRole('heading', { name: `${n} · v1 active`, exact: true });
  await onScreen(heading(name), name);
  await results.continue();
  await see(page.getByText('No trades to score.', { exact: true }), 'No trades to score.', 'console.log');
  await onScreen(heading(name), name);
  await press(listRow(page, other), other, 'console.log');
  await holds(editor, otherText, 'api.log');
  await onScreen(heading(other), other);

  const newStrategy = page.getByRole('button', { name: 'New strategy', exact: true }), field = page.getByRole('textbox', { name: 'Name', exact: true });
  await press(newStrategy, 'New strategy', 'console.log');
  await see(field, 'Name', 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await notAsked(page);
  await holds(editor, text, 'api.log');
  await onScreen(heading(name), name);
  if (await field.count()) throw new Error(`${current}: the wizard is still open`);

  await press(newStrategy, 'New strategy', 'console.log');
  await field.fill('E2E tap named');
  await press(listRow(page, other), other, 'console.log');
  await asked(page);
  await answer(discard(page), 'Cancel');
  await holds(field, 'E2E tap named', 'console.log');
  await press(listRow(page, other), other, 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, otherText, 'api.log');
  // the name of the closed wizard does not count for the next one
  await press(newStrategy, 'New strategy', 'console.log');
  await see(field, 'Name', 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await notAsked(page);
  await holds(editor, text, 'api.log');
});

scenario('a tap on the open strategy keeps its coach conversation and shows its details', async (page) => {
  const name = 'E2E tap open', text = 'Stored text of the open strategy.', question = 'Which session do you trade?';
  await createStrategy(name, text);
  await page.route(GRILL, (route) => route.fulfill({ status: 200, json: { reply: 'A question.', turn: { question } } }));
  await page.setViewportSize(SIZES[1]);
  const editor = await openStrategy(page, name, text);
  const heading = page.getByRole('heading', { name: `${name} · v1 active`, exact: true });
  await press(page.getByRole('button', { name: 'Start the coach', exact: true }), 'Start the coach', 'console.log');
  await see(page.getByText(question, { exact: true }), question, 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await notAsked(page);
  await onScreen(heading, name);
  if (!await page.getByText(question, { exact: true }).isVisible()) throw new Error(`${current}: the tap erased the coach conversation`);

  await editor.fill('Text that nobody saved.');
  await press(listRow(page, name), name, 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, text, 'console.log');
  await onScreen(heading, name);
  if (!await page.getByText(question, { exact: true }).isVisible()) throw new Error(`${current}: Discard erased the coach conversation`);

  // the details replace an open wizard
  await press(page.getByRole('button', { name: 'New strategy', exact: true }), 'New strategy', 'console.log');
  await see(page.getByRole('textbox', { name: 'Name', exact: true }), 'Name', 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await onScreen(heading, name);
  await holds(editor, text, 'console.log');
});

scenario('a discarded wizard adds its strategy only to the list', async (page) => {
  const name = 'E2E late create', other = 'E2E late create other', otherText = 'Stored text of the late create check.', typed = 'Typed while Create runs.';
  await createStrategy(other, otherText);
  const write = BASE + `/api/v1/strategies/${encodeURIComponent(name)}/versions`;
  const release = Promise.withResolvers();
  await page.route(write, async (route) => { await release.promise; await route.continue(); });
  await wizardStep(page, name, 'Review');
  await press(page.getByRole('button', { name: /^All \(/ }), 'All', 'console.log');
  await Promise.all([page.waitForRequest(write), press(page.getByRole('button', { name: 'Create strategy', exact: true }), 'Create strategy', 'console.log')]);
  await press(listRow(page, other), other, 'console.log');
  await answer(discard(page), 'Discard');
  const editor = page.getByRole('textbox', { name: 'Strategy prompt', exact: true });
  await holds(editor, otherText, 'api.log');
  await editor.fill(typed);
  release.resolve();
  await see(listRow(page, name), name, 'api.log');
  await page.evaluate(() => new Promise((ok) => setTimeout(ok, 500))); // time for an unwanted request of the new strategy
  await holds(editor, typed, 'console.log');
  if (await page.getByText(`Created ${name}.`, { exact: true }).count()) throw new Error(`${current}: the discarded wizard shows its message`);
});

scenario('the wizard keeps an entry rule that the user wrote', async (page) => {
  await wizardStep(page, 'E2E own rule', 'Style');
  const style = page.getByRole('button', { name: /^Mean reversion/ }), entry = page.getByRole('textbox', { name: 'When should the agent enter?', exact: true });
  await press(style, 'Mean reversion', 'console.log');
  await wizardMove(page, 'Next', 'Entry');
  if (await page.getByRole('checkbox', { name: 'Skip entries when the exhaustion axis vetoes', exact: true }).isChecked()) throw new Error(`${current}: the exhaustion option is on for mean reversion`);
  await entry.fill('MY OWN RULE');
  await wizardMove(page, 'Back', 'Style');
  await press(style, 'Mean reversion', 'console.log');
  await wizardMove(page, 'Next', 'Entry');
  await holds(entry, 'MY OWN RULE', 'console.log');
});

scenario('Review and save brings the Save button into view and saves nothing', async (page) => {
  await page.route(GRILL, (route) => route.fulfill({ status: 200, json: { reply: 'A rewrite.', turn: { prompt: 'Proposed line.\n'.repeat(60).trim() } } }));
  const notice = page.getByText('The coach put a proposal into the editor.', { exact: false }), undo = page.getByRole('button', { name: 'Undo the proposal', exact: true });
  // the page removes the notice in a render after the one that shows the message of the save
  const noNotice = (when) => notice.or(undo).first().waitFor({ state: 'detached', timeout: WAIT_MS })
    .catch(() => { throw new Error(`${current}: the notice of the proposal is shown ${when}`); });
  for (const size of SIZES) {
    const name = `E2E review ${size.width}`;
    await createStrategy(name, 'Stored text.');
    await page.setViewportSize(size);
    const editor = await openStrategy(page, name, 'Stored text.');
    await press(page.getByRole('button', { name: 'Start the coach', exact: true }), 'Start the coach', 'console.log');
    await see(notice, 'the notice of the proposal', 'console.log');
    await press(page.getByRole('button', { name: 'Review and save', exact: true }), 'Review and save', 'console.log');
    await onScreen(page.getByRole('button', { name: 'Save as v2', exact: true }), 'Save as v2');
    const { versions } = await readStrategy(name);
    if (versions.length !== 1) throw new Error(`${current}: Review and save stored ${versions.length - 1} versions`);
    await press(page.getByRole('button', { name: 'Save as v2', exact: true }), 'Save as v2', 'console.log');
    await see(page.getByRole('status').filter({ hasText: 'Saved as a new version.' }), 'Saved as a new version.', 'api.log');
    if (await page.getByRole('button', { name: 'Review and save', exact: true }).count()) throw new Error(`${current}: Review and save is shown after the save`);
    await noNotice('after the save');
    await editor.pressSequentially(' More.');
    await see(page.locator('button:enabled', { hasText: /^Save as v3$/ }), 'Save as v3', 'console.log'); // the page has rendered the typed text
    await noNotice('after typing');
  }
  await wizardReview(page, 'E2E review wizard');
  await press(page.getByRole('button', { name: 'Start the coach', exact: true }), 'Start the coach', 'console.log');
  await see(notice, 'the notice of the proposal', 'console.log');
  await see(undo, 'Undo the proposal', 'console.log');
  if (await page.getByRole('button', { name: 'Review and save', exact: true }).count()) throw new Error(`${current}: the wizard shows Review and save`);
});

scenario('a coach proposal can be undone when it equals the active version and applied again after a discard', async (page) => {
  const name = 'E2E proposal again', stored = 'Stored text of the proposal check.', typed = 'Typed before the coach.', other = 'Proposed text of the coach.';
  await createStrategy(name, stored);
  let proposal = stored;
  await page.route(GRILL, (route) => route.fulfill({ status: 200, json: { reply: 'A rewrite.', turn: { prompt: proposal } } }));
  const start = page.getByRole('button', { name: 'Start the coach', exact: true }), undo = page.getByRole('button', { name: 'Undo the proposal', exact: true });
  let editor = await openStrategy(page, name, stored);
  await editor.fill(typed);
  await press(start, 'Start the coach', 'console.log');
  await holds(editor, stored, 'console.log');
  await press(undo, 'Undo the proposal', 'console.log');
  await holds(editor, typed, 'console.log');

  proposal = other;
  editor = await openStrategy(page, name, stored);
  await press(start, 'Start the coach', 'console.log');
  await holds(editor, other, 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await answer(discard(page), 'Discard');
  await holds(editor, stored, 'console.log');
  await press(page.getByRole('button', { name: 'Apply to the editor', exact: true }), 'Apply to the editor', 'console.log');
  await holds(editor, other, 'console.log');
  await see(undo, 'Undo the proposal', 'console.log');
});

scenario('typed strategy text survives an api answer that lands inside the key press', async (page) => {
  // The page gets the held answer in the first listener of an input event, so its state changes before React reads the field.
  await page.addInitScript(() => {
    const load = window.fetch;
    window.fetch = async (url, init) => {
      const res = await load(url, init);
      if (!window.name || !String(url).endsWith(window.name)) return res;
      const body = await res.json();
      await new Promise((ok) => { window.landAnswer = ok; });
      return { ok: true, status: 200, headers: res.headers, json: async () => body };
    };
    addEventListener('input', () => { if (window.landNow) window.landAnswer(); }, true);
  });
  // window.name survives a page load, so it carries the path of the answer to hold
  const hold = (path) => page.evaluate((p) => { window.name = p; }, path);
  const type = async (field, text) => {
    await page.waitForFunction(() => window.landAnswer, null, { timeout: WAIT_MS });
    await page.evaluate(() => { window.landNow = true; });
    await field.fill(text);
    await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100))); // a lost text is gone after the next render
    await holds(field, text, 'console.log');
  };
  const wizardPrompt = page.getByRole('textbox', { name: 'Strategy prompt. You can edit it.', exact: true });
  // the wizard fields are uncontrolled, so the box can show a text that the answers of the wizard lost
  const reaches = async (text, steps) => {
    for (const step of steps) await wizardMove(page, 'Next', step);
    const prompt = await wizardPrompt.inputValue();
    if (!prompt.includes(text)) throw new Error(`${current}: the prompt lacks "${text}": ${prompt}`);
  };
  const name = 'E2E late answer', stored = 'Stored text of the late answer check.';
  await createStrategy(name, stored);
  await openStrategy(page, name, stored);
  await hold('/api/v1/desk');
  await press(page.getByRole('button', { name: 'New strategy', exact: true }), 'New strategy', 'console.log');
  await type(page.getByRole('textbox', { name: 'Name', exact: true }), 'E2E typed name');
  await reaches('E2E typed name', ['Style', 'Entry', 'Risk', 'Review']);
  await hold('/api/v1/evaluation');
  await wizardStep(page, 'E2E typed entry', 'Entry');
  await type(page.getByRole('textbox', { name: 'When should the agent enter?', exact: true }), 'Typed entry rule.');
  await reaches('Typed entry rule.', ['Risk', 'Review']);
  const query = `?name=${encodeURIComponent(name)}`;
  for (const path of ['/api/v1/evaluation', `/api/v1/strategies/${encodeURIComponent(name)}`, '/api/v1/strategies']) {
    await hold(path);
    await wizardReview(page, 'E2E typed prompt', query, path !== '/api/v1/strategies');
    const generated = await wizardPrompt.inputValue();
    await type(wizardPrompt, 'Typed wizard prompt.');
    await wizardMove(page, 'Back', 'Risk');
    await wizardMove(page, 'Next', 'Review');
    await holds(wizardPrompt, 'Typed wizard prompt.', 'console.log');
    await press(page.getByRole('button', { name: 'Regenerate from my answers', exact: true }), 'Regenerate from my answers', 'console.log');
    await holds(wizardPrompt, generated, 'console.log');
  }
  await hold('/api/v1/evaluation');
  await type(await openStrategy(page, name, stored), 'Typed strategy prompt.');

  // the list answer after a discarded Create
  const created = 'E2E late list', write = BASE + `/api/v1/strategies/${encodeURIComponent(created)}/versions`;
  const release = Promise.withResolvers();
  await page.route(write, async (route) => { await release.promise; await route.continue(); });
  await hold('');
  await wizardStep(page, created, 'Review');
  await press(page.getByRole('button', { name: /^All \(/ }), 'All', 'console.log');
  await Promise.all([page.waitForRequest(write), press(page.getByRole('button', { name: 'Create strategy', exact: true }), 'Create strategy', 'console.log')]);
  await press(listRow(page, name), name, 'console.log');
  await answer(discard(page), 'Discard');
  const editor = page.getByRole('textbox', { name: 'Strategy prompt', exact: true });
  await holds(editor, stored, 'api.log');
  await hold('/api/v1/strategies');
  release.resolve();
  await type(editor, 'Typed after a discarded Create.');
  await see(listRow(page, created), created, 'api.log');
  await holds(editor, 'Typed after a discarded Create.', 'console.log');
});

const STRATEGIES = BASE + '/api/v1/strategies', detailOf = (name) => `${STRATEGIES}/${encodeURIComponent(name)}`;
const button = (page, name) => page.getByRole('button', { name, exact: true });
const promptBox = (page) => page.getByRole('textbox', { name: 'Strategy prompt', exact: true });
// acts and returns the request that the act sends to the url; the test answers it later
const heldBy = async (page, url, act) => {
  const sent = Promise.withResolvers();
  await page.route(url, (route) => sent.resolve(route), { times: 1 });
  await Promise.all([page.waitForRequest(url), act()]);
  return sent.promise;
};
const takesNoText = (page, when) => see(page.locator('textarea[readonly]'), `an editor that takes no text ${when}`, 'console.log');
// opens another strategy over an unsaved text
const switchTo = async (page, name, text, dirty) => {
  await press(listRow(page, name), name, 'console.log');
  if (dirty) await answer(discard(page), 'Discard');
  await holds(promptBox(page), text, 'api.log');
};
// fill waits until the editor takes text again, so the request that ran is finished
const staysOpen = async (page, name, text) => {
  await holds(promptBox(page), text, 'console.log');
  await promptBox(page).fill('Typed in the strategy that stayed open.');
  await holds(promptBox(page), 'Typed in the strategy that stayed open.', 'console.log');
  if (await listRow(page, name).getAttribute('aria-current') !== 'true') throw new Error(`${current}: ${name} is not the open strategy`);
};

scenario('an open Strategies page shows the version that a card activated, and typed text there stays', async (page) => {
  const name = 'E2E copilot version', texts = [1, 2, 3].map((n) => `Stored version ${n}.`), chats = await holdChats(page), sent = [];
  for (const [n, text] of texts.entries()) await createStrategy(name, text, n || undefined);
  let version, reply;
  // the click or another tab activates a version before the answer arrives
  await page.route(CONFIRM, async (route) => {
    sent.push(route.request().postDataJSON());
    await api('POST', `/strategies/${encodeURIComponent(name)}/versions/${version}/activate`, { baseVersion: 3 });
    return route.fulfill(reply);
  });
  await page.setViewportSize(SIZES[0]);
  const editor = await openStrategy(page, name, texts[2]);
  await openCopilot(page);
  const listed = (v) => expect(listRow(page, name)).toContainText(`v${v} active`, { timeout: WAIT_MS });
  const opened = async (v, text) => {
    await expect(page.getByRole('heading', { name: `${name} · v${v} active`, exact: true })).toBeVisible({ timeout: WAIT_MS });
    await expect(page.locator('table.versions tbody tr').filter({ has: page.getByText('Active', { exact: true }) })).toHaveText(new RegExp(`^v${v}Active`));
    await holds(editor, text, 'console.log');
  };
  const done = { json: { ok: true } };
  let n = 0;
  const click = async (from, to, answer, said) => {
    [version, reply] = [to, answer];
    await askOpen(page, chats, n, { type: 'card', id: `card:${n}`, action: 'activate_strategy', object: name, old: `v${from}`, new: `v${to}`, notes: ['No agent and no bot that is on uses it now.'] });
    await finish(page, chats, n);
    const card = conversation(page).getByRole('form').last();
    await expect(card).toHaveAccessibleName('Activate a strategy version');
    await cardShows(card, ['Activate this version?', name, `Now: v${from}`, `New: v${to}`, 'No agent and no bot that is on uses it now.'], []);
    const link = card.getByRole('link', { name: `Read v${to} on the Strategies page: press Load in Versions`, exact: true });
    await expect(link).toHaveAttribute('href', `/strategies?name=${encodeURIComponent(name)}`);
    await expect(link).toHaveAttribute('target', '_blank');
    await card.getByRole('button', { name: 'Activate', exact: true }).press('Enter');
    await focused(page, said);
    expect(sent.splice(0)).toEqual([{ id: `card:${n++}`, threadId: null }]);
    await listed(to);
    return card;
  };
  await opened(3, texts[2]);
  await click(3, 1, done, 'v1 is the active version now.');
  await opened(1, texts[0]);
  // the page also reads again when the click did nothing and when its result is unknown
  await click(1, 2, { status: 412, json: { error: 'Not done. The state changed. Ask again.' } }, 'Not done. The state changed. Ask again.');
  await opened(2, texts[1]);
  const unknown = await click(2, 3, { status: 502, body: 'Bad Gateway' }, 'The result is unknown. Check the Strategies page.');
  await expect(unknown.getByRole('link', { name: 'Strategies page', exact: true })).toHaveAttribute('href', `/strategies?name=${encodeURIComponent(name)}`);
  await opened(3, texts[2]);

  // typed text stays with its versions, and so do the search and the filter
  const search = page.getByRole('textbox', { name: 'Search strategies', exact: true }), all = page.getByRole('button', { name: /^All \(/ });
  await all.click();
  await search.fill('copilot v');
  await editor.fill('Typed by the operator.');
  await click(3, 1, done, 'v1 is the active version now.');
  await opened(3, 'Typed by the operator.');
  await expect(search).toHaveValue('copilot v');
  await expect(all).toHaveAttribute('aria-pressed', 'true');
  await button(page, 'Save as v4').click();
  await see(page.getByRole('alert').filter({ hasText: 'Your draft is kept until you reload.' }), 'Your draft is kept until you reload.', 'api.log');
  await opened(3, 'Typed by the operator.');
  if ((await readStrategy(name)).versions.length !== 3) throw new Error(`${current}: the refused save stored a version`);
  await button(page, 'Reload').click();
  await opened(1, texts[0]);

  // a loaded older version is no typed text: the page shows the new state, and the text stays in the editor
  await versionRow(page, 3).getByRole('button', { name: 'Load', exact: true }).click();
  await click(1, 2, done, 'v2 is the active version now.');
  await opened(2, texts[2]);
  await button(page, 'Discard changes').click();

  // text that is typed while the read runs
  const detail = await heldBy(page, detailOf(name), () => click(2, 3, done, 'v3 is the active version now.'));
  await editor.fill('Typed while the page reads.');
  const late = page.waitForResponse(detailOf(name));
  await detail.continue();
  await (await late).finished();
  await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100)));
  await opened(2, 'Typed while the page reads.');
  await button(page, 'Discard changes').click();

  // the list answers both the copilot that opens another strategy and the page that reads again, before the page renders the new strategy
  const other = 'E2E copilot neighbor';
  await createStrategy(other, 'Stored text of the neighbor.');
  await page.evaluate(() => {
    const load = window.fetch;
    window.lists = [];
    window.fetch = (url, init) => (url === '/api/v1/strategies' ? new Promise((ok) => window.lists.push(ok)) : load(url, init));
    window.answerLists = async () => {
      window.fetch = load;
      const body = await (await load('/api/v1/strategies')).json();
      for (const ok of window.lists) ok({ ok: true, status: 200, headers: new Headers(), json: async () => body });
    };
  });
  await askOpen(page, chats, n, opening('strategies', other));
  await answer(leaves(page), 'Leave');
  await finish(page, chats, n++);
  await page.waitForFunction(() => window.lists.length === 1, null, { timeout: WAIT_MS });
  await page.evaluate(() => { dispatchEvent(new Event('ms-strategies-changed')); return window.answerLists(); });
  await holds(editor, 'Stored text of the neighbor.', 'console.log');
  await switchTo(page, name, texts[2]);

  // an open wizard keeps its answers
  await button(page, 'New strategy').click();
  const wizard = page.getByRole('textbox', { name: 'Name', exact: true });
  await wizard.fill('E2E half a wizard');
  await click(3, 1, done, 'v1 is the active version now.');
  await holds(wizard, 'E2E half a wizard', 'console.log');
});

scenario('text typed while the coach works stays, and Undo restores the text from before the reply', async (page) => {
  const name = 'E2E typed for the coach', first = 'Stored version 1.';
  await createStrategy(name, first);
  await createStrategy(name, 'Stored version 2.', 1);
  const stats = { trades: 12, winRate: 0.5, expectancy: 0.2, profitFactor: 1.4, maxDrawdownR: 2 };
  const baseline = { params: { stopAtr: 1.5, rr: 2, maxBars: 60, minAdx: 0, minVolume: 0 }, train: stats, test: stats };
  const backtest = { instrument: 'SMOKE/TEST', granularity: 'M5', from: '2026-11-01T00:00:00Z', to: '2026-11-20T00:00:00Z', candles: 5000, flips: 40, tried: 192, baseline, candidates: [], caveats: [] };
  const undo = button(page, 'Undo the proposal'), apply = page.locator('button:enabled', { hasText: /^Apply to the editor$/ }).last();
  const noNotice = async (when) => { if (await undo.count()) throw new Error(`${current}: the notice of the proposal is shown ${when}`); };
  const modes = [['Guided', GRILL, 'Start the coach', 'Show the revised prompt'], ['Auto (backtest)', STRATEGIES + '/autogrill', 'Test settings automatically', 'Test settings automatically']];
  for (const place of ['page', 'wizard']) for (const [mode, url, start, again] of modes) {
    const editor = place === 'page' ? await openStrategy(page, name, 'Stored version 2.') : await wizardReview(page, 'E2E typed in the wizard');
    const generated = await editor.inputValue();
    const reply = async (ask, prompt, typed) => {
      const route = await heldBy(page, url, () => press(button(page, ask), ask, 'console.log'));
      if (typed) await editor.fill(typed);
      await route.fulfill({ json: { reply: 'A rewrite.', turn: { prompt }, backtest } });
    };
    const undoTo = async (text) => {
      await press(undo, 'Undo the proposal', 'console.log');
      await holds(editor, text, 'console.log');
    };
    await press(button(page, mode), mode, 'console.log');
    await editor.fill('Text of the request.');
    await reply(start, 'First proposal.', 'Typed while the coach works.');
    await see(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'Typed while the coach works.', 'console.log');
    await noNotice('over a typed text');
    await press(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'First proposal.', 'console.log');
    await undoTo('Typed while the coach works.');

    await press(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'First proposal.', 'console.log');
    await editor.fill('First proposal, changed by hand.');
    await see(apply, 'Apply to the editor', 'console.log');
    await noNotice('after a change of the proposal');
    await reply(again, 'Second proposal.');
    await holds(editor, 'Second proposal.', 'console.log');
    await undoTo('First proposal, changed by hand.');
    // a proposal that directly replaces another one keeps the last text of the operator for Undo
    await press(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'Second proposal.', 'console.log');
    await reply(again, 'Third proposal.');
    await holds(editor, 'Third proposal.', 'console.log');
    await undoTo('First proposal, changed by hand.');
    await press(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'Third proposal.', 'console.log');

    if (place === 'page') {
      await press(versionRow(page, 1).getByRole('button', { name: 'Load', exact: true }), 'Load', 'console.log');
      await answer(discard(page), 'Discard');
    } else await press(button(page, 'Regenerate from my answers'), 'Regenerate from my answers', 'console.log');
    await holds(editor, place === 'page' ? first : generated, 'console.log');
    await noNotice('after another text replaced the proposal');
    await press(apply, 'Apply to the editor', 'console.log');
    await holds(editor, 'Third proposal.', 'console.log');
    await undoTo(place === 'page' ? first : generated);
    await reply(again, place === 'page' ? first : generated);
    await see(button(page, 'Applied to the editor'), 'Applied to the editor', 'console.log');
    await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100))); // a wrong notice comes with the next render
    await noNotice('after a proposal equal to the text');
  }
});

scenario('a strategy opened during Save, Reload or Create stays open', async (page) => {
  const name = 'E2E left behind', other = 'E2E opened meanwhile', otherText = 'Stored text of the strategy opened meanwhile.', created = 'E2E created meanwhile';
  await createStrategy(name, 'Text 1.');
  await createStrategy(other, otherText);
  const editor = await openStrategy(page, name, 'Text 1.');
  const save = async (version, text) => {
    await editor.fill(text);
    return heldBy(page, `${detailOf(name)}/versions`, () => press(button(page, `Save as v${version}`), `Save as v${version}`, 'console.log'));
  };
  const saving = await save(2, 'Text 2.');
  await switchTo(page, other, otherText, true);
  await saving.continue();
  const saved = `${name}: Saved as a new version. It is active now.`;
  await see(page.getByRole('status').filter({ hasText: saved }), saved, 'api.log');
  await staysOpen(page, other, otherText);

  const conflict = page.getByRole('alert').filter({ hasText: 'reload to see the current version' }), reload = conflict.getByRole('button', { name: 'Reload', exact: true });
  await switchTo(page, name, 'Text 2.', true);
  await createStrategy(name, 'Text 3.', 2);
  const refused = await save(3, 'Draft of the stale page.');
  await switchTo(page, other, otherText, true);
  await refused.continue();
  await see(conflict.filter({ hasText: `${name}: ` }), `${name}: a conflict`, 'api.log');
  if (await reload.count()) throw new Error(`${current}: the conflict of ${name} offers Reload over ${other}`);
  await staysOpen(page, other, otherText);

  // the editor takes no text until the answer of Reload arrives
  await switchTo(page, name, 'Text 3.', true);
  await createStrategy(name, 'Text 4.', 3);
  await (await save(4, 'Draft of the stale page.')).continue();
  const reading = await heldBy(page, detailOf(name), () => press(reload, 'Reload', 'api.log'));
  await takesNoText(page, 'while Reload runs');
  await reading.continue();
  await holds(editor, 'Text 4.', 'api.log');
  await createStrategy(name, 'Text 5.', 4);
  await (await save(5, 'Draft of the stale page.')).continue();
  const listing = await heldBy(page, STRATEGIES, () => press(reload, 'Reload', 'api.log'));
  await takesNoText(page, 'while Reload runs');
  await switchTo(page, other, otherText, true);
  await listing.continue();
  await staysOpen(page, other, otherText);

  await wizardStep(page, created, 'Review', `?name=${encodeURIComponent(name)}`);
  const creating = await heldBy(page, `${detailOf(created)}/versions`, () => press(button(page, 'Create strategy'), 'Create strategy', 'console.log'));
  await takesNoText(page, 'while Create runs');
  const refreshing = await heldBy(page, STRATEGIES, () => creating.continue());
  await see(editor, 'Strategy prompt', 'console.log');
  await takesNoText(page, 'after Create');
  await switchTo(page, other, otherText);
  await refreshing.continue();
  await see(page.getByRole('status').filter({ hasText: `Created ${created}.` }), `Created ${created}.`, 'api.log');
  await see(listRow(page, created), created, 'api.log');
  await staysOpen(page, other, otherText);

  // activates a version of the open strategy, and walks the wizard to its last step while the request runs
  const wizardDuringActivate = async (version, wizardName) => {
    const activating = await heldBy(page, `${detailOf(name)}/versions/${version}/activate`, () => press(versionRow(page, version).getByRole('button', { name: 'Activate', exact: true }), 'Activate', 'console.log'));
    await press(button(page, 'New strategy'), 'New strategy', 'console.log');
    await page.getByRole('textbox', { name: 'Name', exact: true }).fill(wizardName);
    for (const step of ['Style', 'Entry', 'Risk', 'Review']) await wizardMove(page, 'Next', step);
    return activating;
  };
  const shows = (text) => see(page.getByRole('status').filter({ hasText: text }), text, 'api.log');

  // Create ends first: it shows its message and refreshes only the list
  const late = 'E2E created during Activate';
  await switchTo(page, name, 'Text 5.', true);
  const activating = await wizardDuringActivate(1, late);
  await press(page.getByRole('button', { name: /^In use \(/ }), 'In use', 'console.log'); // the new strategy is not in use, so Create must change the filter
  await press(button(page, 'Create strategy'), 'Create strategy', 'console.log');
  await shows(`Created ${late}.`);
  await see(listRow(page, late), late, 'api.log');
  await see(editor, 'Strategy prompt', 'console.log');
  await activating.continue();
  await shows(`${name}: v1 is active again.`);
  await staysOpen(page, name, 'Text 1.');

  // Create starts during Activate and ends after it: the new strategy opens
  const last = 'E2E created after Activate';
  await page.route('**/no-such-request', () => {}); // Playwright releases every held request when it drops its last route
  await switchTo(page, name, 'Text 1.', true);
  const older = await wizardDuringActivate(5, last);
  const text = await page.getByRole('textbox', { name: 'Strategy prompt. You can edit it.', exact: true }).inputValue();
  const younger = await heldBy(page, `${detailOf(last)}/versions`, () => press(button(page, 'Create strategy'), 'Create strategy', 'console.log'));
  await older.continue();
  await shows(`${name}: v5 is active again.`);
  await younger.continue();
  await shows(`Created ${last}.`);
  await staysOpen(page, last, text);

  // Create ends while the Discard dialog of a tap is open: Discard opens the tapped strategy
  const behind = 'E2E created behind the dialog';
  await switchTo(page, name, 'Text 5.', true);
  await (await wizardDuringActivate(1, behind)).continue();
  await shows(`${name}: v1 is active again.`);
  const ending = await heldBy(page, `${detailOf(behind)}/versions`, () => press(button(page, 'Create strategy'), 'Create strategy', 'console.log'));
  await press(listRow(page, name), name, 'console.log');
  await asked(page);
  await ending.continue();
  await shows(`Created ${behind}.`);
  await answer(discard(page), 'Discard');
  await staysOpen(page, name, 'Text 1.');

  // Save ends while the Discard dialog is open: Discard keeps the saved text
  const saveBehind = async (version, opener, label) => {
    const held = await save(version, `Text ${version}.`);
    await press(opener, label, 'console.log');
    await asked(page);
    await held.continue();
    await shows(saved);
    await answer(discard(page), 'Discard');
  };
  await saveBehind(6, listRow(page, name), name);
  await staysOpen(page, name, 'Text 6.');
  await saveBehind(7, button(page, 'New strategy'), 'New strategy');
  await press(button(page, 'Cancel'), 'Cancel', 'console.log');
  await staysOpen(page, name, 'Text 7.');

  // the other strategy fails to open during Save: its error stays, and each result that arrives later follows it
  const unavailable = { status: 503, json: { error: 'Strategy unavailable' } };
  const opensOther = () => heldBy(page, detailOf(other), async () => {
    await press(listRow(page, other), other, 'console.log');
    await answer(discard(page), 'Discard');
  });
  const failsToOpen = async () => {
    await (await opensOther()).fulfill(unavailable);
    await see(page.getByRole('alert').getByText('Strategy unavailable', { exact: true }), 'Strategy unavailable', 'console.log');
  };
  const keepsError = async (text) => {
    await see(page.getByRole('alert').filter({ hasText: `${other}: Strategy unavailable · ${text}` }), `the error of ${other} and "${text}"`, 'api.log');
    if (await listRow(page, other).getAttribute('aria-current') !== 'true') throw new Error(`${current}: ${other} is not the open strategy`);
  };
  const besideError = 'E2E created beside the error';
  const kept = await save(8, 'Text 8.');
  await failsToOpen();
  await press(button(page, 'New strategy'), 'New strategy', 'console.log');
  await page.getByRole('textbox', { name: 'Name', exact: true }).fill(besideError);
  for (const step of ['Style', 'Entry', 'Risk', 'Review']) await wizardMove(page, 'Next', step);
  await press(button(page, 'Create strategy'), 'Create strategy', 'console.log');
  await keepsError(`Created ${besideError}.`);
  await kept.continue();
  await keepsError(`Created ${besideError}. · ${saved}`);

  await switchTo(page, name, 'Text 8.');
  await createStrategy(name, 'Text 9.', 8);
  const conflicting = await save(9, 'Draft of the stale page.');
  await failsToOpen();
  await conflicting.continue();
  const keepsConflict = async () => {
    await keepsError(`${name}: `);
    await see(conflict, 'a conflict', 'api.log');
    if (await reload.count()) throw new Error(`${current}: the conflict of ${name} offers Reload over ${other}`);
  };
  await keepsConflict();

  // the other order: Save ends first, and the late error of the other strategy keeps its result
  await switchTo(page, name, 'Text 9.');
  const savedFirst = await save(10, 'Text 10.');
  const failsLate = await opensOther();
  await savedFirst.continue();
  await shows(saved);
  await failsLate.fulfill(unavailable);
  await keepsError(saved);

  await switchTo(page, name, 'Text 10.');
  await createStrategy(name, 'Text 11.', 10);
  const refusedFirst = await save(11, 'Draft of the stale page.');
  const failsLast = await opensOther();
  await refusedFirst.continue();
  await see(conflict.filter({ hasText: `${name}: ` }), `${name}: a conflict`, 'api.log');
  await failsLast.fulfill(unavailable);
  await keepsConflict();
});

scenario('the search, answer and number fields and the editors keep a key press that an answer lands in', async (page) => {
  // The page gets the next answer of the path in window.late in the first listener of the input event of type().
  await page.addInitScript(() => {
    const load = window.fetch;
    window.fetch = async (url, init) => {
      const res = await load(url, init);
      if (!window.late || !String(url).endsWith(window.late)) return res;
      window.late = '';
      const body = await res.json();
      await new Promise((ok) => { window.land = ok; });
      return { ok: true, status: 200, headers: res.headers, json: async () => body };
    };
  });
  const type = async (field, text) => {
    await page.waitForFunction(() => window.land, null, { timeout: WAIT_MS });
    await page.evaluate(() => { addEventListener('input', () => { window.land(); window.land = null; }, { capture: true, once: true }); });
    await field.fill(text);
    await page.evaluate(() => new Promise((ok) => setTimeout(ok, 100))); // a lost text is gone after the next render
    await holds(field, text, 'console.log');
  };
  const holdLate = (path) => page.evaluate((p) => { window.late = p; }, path);
  const name = 'E2E key press', other = 'E2E other key press', stored = 'Stored text of the key press check.', otherText = 'Stored text of the other key press check.';
  await createStrategy(name, stored);
  await createStrategy(other, otherText);
  const asked = [];
  await page.route(GRILL, (route) => { asked.push(route.request().postDataJSON()); return route.fulfill({ json: { reply: 'A rewrite.', turn: { question: 'Which session?', prompt: 'Proposed text.' } } }); });
  const openLate = async () => {
    await holdLate(`/strategies/${encodeURIComponent(other)}`);
    await press(listRow(page, other), other, 'console.log');
  };

  const editor = await openStrategy(page, name, stored);
  await openLate();
  await type(page.getByRole('textbox', { name: 'Search strategies', exact: true }), other);
  await holds(editor, otherText, 'api.log');
  if (await listRow(page, name).count()) throw new Error(`${current}: the list ignores the typed search`);

  // the reply of the coach, then the end of a Save
  await holdLate('/strategies/grill');
  await press(button(page, 'Start the coach'), 'Start the coach', 'console.log');
  await type(editor, 'Typed text of the editor.');
  await see(page.locator('button:enabled', { hasText: /^Apply to the editor$/ }), 'Apply to the editor', 'console.log');
  await press(button(page, 'Answer in my own words'), 'Answer in my own words', 'console.log');
  await holdLate(`/strategies/${encodeURIComponent(other)}`);
  await press(button(page, 'Save as v2'), 'Save as v2', 'console.log');
  await type(page.getByRole('textbox', { name: 'Your answer', exact: true }), 'Typed answer.');
  await press(button(page, 'Send'), 'Send', 'console.log');
  await see(page.locator('.grill-msg.user', { hasText: 'Typed answer.' }), 'Typed answer.', 'console.log');
  if (asked.at(-1).messages.at(-1).content !== 'Typed answer.') throw new Error(`${current}: the coach got ${JSON.stringify(asked.at(-1).messages.at(-1))}`);

  // the answer of a tap lands in the wizard that the operator opened after the tap
  const prompt = page.getByRole('textbox', { name: 'Strategy prompt. You can edit it.', exact: true });
  const walk = async (steps) => { for (const step of steps) await wizardMove(page, 'Next', step); };
  const openWizard = async () => {
    await openStrategy(page, name, stored);
    await openLate();
    await press(button(page, 'New strategy'), 'New strategy', 'console.log');
    await page.getByRole('textbox', { name: 'Name', exact: true }).fill('E2E number');
    await walk(['Style', 'Entry']);
  };
  const numbers = [['Minimum ADX (0 = off)', '31', 'ADX of at least 31.'], ['Minimum volume ratio (0 = off)', '1.7', 'volume ratio of at least 1.7.'], ['Stop distance (ATR)', '3.5', 'stop 3.5 ATR'],
    ['Target (times the stop, 0 = none)', '4.5', 'at 4.5 times'], ['Time stop (minutes held, 0 = none)', '45', 'after 45 one-minute']];
  for (const [i, [label, value, want]] of numbers.entries()) {
    await openWizard();
    if (i > 1) await walk(['Risk']);
    const field = page.getByLabel(label);
    await type(field, value);
    await walk(i > 1 ? ['Review'] : ['Risk', 'Review']);
    if (!(await prompt.inputValue()).includes(want)) throw new Error(`${current}: the prompt lacks "${want}": ${await prompt.inputValue()}`);
    if (i !== 1) continue;
    // the box shows the number that the prompt uses once the operator leaves it
    await wizardMove(page, 'Back', 'Risk');
    await wizardMove(page, 'Back', 'Entry');
    await field.fill('-5');
    await field.blur();
    await holds(field, '0', 'console.log');
  }

  // the coach reply in the wizard
  await holdLate('/strategies/grill');
  await press(page.getByText('Sharpen it with the coach (optional)', { exact: true }), 'Sharpen it with the coach', 'console.log');
  await press(button(page, 'Start the coach'), 'Start the coach', 'console.log');
  await type(prompt, 'Typed text of the wizard.');
  await see(page.locator('button:enabled', { hasText: /^Apply to the editor$/ }), 'Apply to the editor', 'console.log');
  await holds(prompt, 'Typed text of the wizard.', 'console.log');
});

scenario('a failed first read offers Reload and names its cause', async (page) => {
  const name = 'E2E failed first read', stored = 'Stored text of the failed first read.';
  await createStrategy(name, stored);
  await page.route(STRATEGIES, (route) => route.fulfill({ status: 500, body: '' }), { times: 1 });
  await page.goto(`${BASE}/strategies?name=${encodeURIComponent(name)}`, { waitUntil: 'load' });
  const failure = page.getByRole('alert').filter({ hasText: 'request failed (500)' });
  await see(failure, 'request failed (500)', 'console.log');
  await page.evaluate(() => new Promise((ok) => setTimeout(ok, 300))); // the loading text appears after 200 ms
  if (await page.getByText('Loading…', { exact: true }).count()) throw new Error(`${current}: the page still loads after the failure`);
  // Reload asks before it closes a named wizard
  await press(button(page, 'New strategy'), 'New strategy', 'console.log');
  await page.getByRole('textbox', { name: 'Name', exact: true }).fill('E2E named before Reload');
  await press(failure.getByRole('button', { name: 'Reload', exact: true }), 'Reload', 'console.log');
  await answer(discard(page), 'Discard');
  await holds(promptBox(page), stored, 'api.log');
  if (await failure.count()) throw new Error(`${current}: the failure stays after Reload`);

  await page.route(detailOf(name), (route) => route.fulfill({ status: 503, json: { error: 'Strategy unavailable' } }), { times: 1 });
  await page.reload({ waitUntil: 'load' });
  await see(page.getByRole('alert').filter({ hasText: 'Strategy unavailable' }), 'Strategy unavailable', 'console.log');
  await press(listRow(page, name), name, 'console.log');
  await holds(promptBox(page), stored, 'api.log');
});

scenario('the Strategies page shows the weekly review and its empty cases', async (page) => {
  const name = 'E2E weekly review', other = 'E2E not reviewed', text = 'Text of the weekly review check.';
  await createStrategy(name, text);
  await createStrategy(other, 'Text of the other strategy.');
  const reason = 'The trades did worse than random entries. This is a proposal, and the bot continues. This was the last decision for this version.';
  const entry = { name, version: 3, pairs: ['WTICO/USD|M5', 'XAU/USD|H1', 'NAS100/USD|M15', 'SPX500/USD|M15'], verdict: 'retire', reason, trades: 812, days: 251, meanR: 0.04, excessR: -0.02,
    decision: { checkpoint: 240, days: 243, meanR: -0.11, excessR: -0.21, excessRInterval: [-0.4, -0.05] } };
  const early = { ...entry, version: 2, pairs: ['WTICO/USD|M5'], verdict: 'too early', reason: 'Too few days.', trades: 0, days: 0, meanR: null, excessR: null, decision: null };
  const review = (date, entries, balanceResetAt = null) => ({ dueAt: `${date}T06:00:00Z`, reviewedAt: `${date}T12:00:00Z`, balanceResetAt, entries });
  const day = (date) => new Date(`${date}T12:00:00Z`).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
  const reviews = [review('2026-01-24', [entry], '2025-02-03T12:00:00Z'), review('2026-01-17', [{ ...entry, verdict: 'watch' }]), review('2026-01-10', [early])];
  const scored = { strategyId: 1, strategyName: name, strategyDbVersion: 1, strategyVersion: null, trades: 1, wins: 1, losses: 0, winRatePct: 100, avgWin: 1, avgLoss: null,
    profitFactor: 'inf', totalRealized: 1, maxDrawdownPct: 0, days: 1, meanR: 0.1, meanRInterval: null, baseline: null };
  const headers = { 'X-MS-Contract': '1' };
  await page.route(BASE + '/api/v1/evaluation', (route) => route.fulfill({ headers, json: { ok: true, stale: null, scoreboard: [scored], baselines: null, gateDisagreement: null, axisExpectancy: null, audit: [] } }));
  let answer, reads = 0;
  await page.route(BASE + '/api/v1/strategy-reviews', (route) => { reads++; return route.fulfill({ headers, ...answer }); });
  const card = (title) => page.locator('section.card').filter({ has: page.getByRole('heading', { name: title, exact: true }) });
  const weekly = card('Weekly review');
  const show = async (next) => { answer = next; await openStrategy(page, name, text); };
  const shows = (t) => see(weekly.getByText(t, { exact: true }), t, 'console.log');
  const earlier = async (want) => {
    const rows = await weekly.locator('tbody tr').evaluateAll((all) => all.map((r) => [...r.cells].map((c) => c.innerText).join(' ')));
    if (rows.join('|') !== want.join('|')) throw new Error(`${current}: earlier verdicts ${JSON.stringify(rows)}, want ${JSON.stringify(want)}`);
  };

  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await show({ json: { ok: true, reviews } });
    for (const t of ['Retire (proposal)', `v3 · reviewed ${day('2026-01-24')}`, reason, 'WTICO/USD M5, XAU/USD H1, NAS100/USD M15, SPX500/USD M15', '812 on 251 entry days',
      `${day('2025-02-03')}, a balance reset`, '0.04', '-0.02', 'checkpoint 240, with 243 entry days: mean R -0.11, excess R -0.21 (-0.40 to -0.05)']) await shows(t);
    await earlier([`${day('2026-01-17')} v3 Watch`, `${day('2026-01-10')} v2 Too early`]);
    await see(versionRow(page, 1), 'the row of version 1', 'api.log');
    await noSlashDate(page);
    if (!await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)) throw new Error(`${current}: the page scrolls sideways at ${width} px`);
  }
  const verdictSource = 'Repeated looks find a difference by chance, so the weekly review gives the verdict.';
  await see(card('Paper scorecard').getByText(verdictSource), verdictSource, 'console.log');
  reads = 0;
  await press(page.getByRole('button', { name: new RegExp(`^${other}`) }), other, 'api.log');
  const missing = (date) => `The review of ${day(date)} does not cover this strategy. A review covers each strategy that an enabled paper bot uses on a watched pair in its scope.`;
  await shows(missing('2026-01-24'));
  await earlier([]);
  if (reads) throw new Error(`${current}: a change of the strategy read the reviews again`);

  await show({ json: { ok: true, reviews: [review('2026-01-31', []), review('2026-01-10', [early])] } });
  await shows(missing('2026-01-31'));
  await earlier([`${day('2026-01-10')} v2 Too early`]);
  await show({ json: { ok: true, reviews: [review('2026-01-10', [early])] } });
  for (const t of ['Too early', '0 on 0 entry days', 'the first trade']) await shows(t);
  if (await weekly.getByText('Decided at').count()) throw new Error(`${current}: a verdict without a decision shows a checkpoint`);
  await show({ json: { ok: true, reviews: [] } });
  await shows('No review yet.');
  await show({ status: 500, json: { error: 'private' } });
  await see(weekly.getByRole('alert').getByText('Weekly review unavailable. Check the API connection and reload the page.', { exact: true }), 'Weekly review unavailable.', 'console.log');
  await see(card('Paper scorecard').getByRole('table'), 'the scorecard next to a failed review', 'console.log');
});

scenario('a new run uses an agent of the filtered instrument', async (page) => {
  const strategyName = 'E2E run form';
  await createStrategy(strategyName, 'Text of the run form check.');
  const agent = { granularity: 'M5', runtime: 'llm', strategyName, enabled: false };
  await api('POST', '/agents', { ...agent, id: 'e2e-form-first', name: 'E2E form first', instrument: 'E2E/FIRST' });
  await api('POST', '/agents', { ...agent, id: 'e2e-form-second', name: 'E2E form second', instrument: 'E2E/SECOND' });
  const sent = [];
  await page.route(BASE + '/api/v1/runs', (route) => {
    sent.push(route.request().postDataJSON().agentId);
    return route.fulfill({ status: 200, json: { runs: [{ runId: 4242 }] } });
  });
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  const choice = page.getByRole('combobox', { name: 'Agent', exact: true });
  await choice.selectOption('e2e-form-first');
  await page.getByRole('combobox', { name: 'Filter by instrument', exact: true }).selectOption('E2E/SECOND');
  await holds(choice, 'e2e-form-second', 'console.log');
  const offered = await choice.locator('option').allTextContents();
  if (offered.join() !== 'E2E form second') throw new Error(`the run form offers "${offered.join()}" for E2E/SECOND`);
  await press(page.getByRole('button', { name: 'Run', exact: true }), 'Run', 'console.log');
  await see(page.getByRole('status').filter({ hasText: 'Queued run #4242.' }), 'Queued run #4242.', 'console.log');
  if (sent.join() !== 'e2e-form-second') throw new Error(`the run request names the agent "${sent.join()}", want e2e-form-second`);
});

scenario('a failed portfolio poll hides the old figures until the next good poll', async (page) => {
  const book = (equity) => ({ startingBalance: 10000, cash: equity, marginLocked: 0, unrealized: 0, equity, halted: false, dayPnl: 0, realizedTotal: 0, tradeCount: 0, winCount: 0, positions: [], trades: [] });
  let portfolio = book(10123.45); // null fails every read; the notifier may read this route too, so no request count
  await page.route('**/api/v1/portfolio', (route) => route.fulfill(portfolio ? { status: 200, json: { portfolio } } : { status: 500, json: { error: 'Book read failed' } }));
  const poll = () => page.clock.fastForward(16000); // jumps over the 15 s interval
  const figure = page.locator('.stat', { hasText: 'Equity' }).locator('.stat-v');
  const unavailable = page.getByText('Portfolio unavailable: Book read failed', { exact: true });
  await page.clock.install();
  await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
  await see(figure.getByText(/^10.123.45$/), '10,123.45', 'console.log');

  portfolio = null;
  await poll();
  await see(unavailable, 'Portfolio unavailable: Book read failed', 'console.log');
  if (await figure.count() || await page.getByText(/10.123.45/).count()) throw new Error('the page still shows an equity figure after a failed poll');

  portfolio = book(10234.56);
  await poll();
  await see(figure.getByText(/^10.234.56$/), '10,234.56', 'console.log');
  if (await unavailable.count()) throw new Error('the error stays after a good poll');
});

scenario('the Recent alerts card names each source that cannot be read', async (page) => {
  let down = ['trade'];
  let runs = [{ id: 7, status: 'succeeded', agentName: 'E2E agent', finishedAt: '2026-11-20T12:00:00Z', proposal: { action: 'open', side: 'long', reasoning: 'Stubbed proposal' } }];
  let bare = ''; // this source answers 200 without its field
  const source = (url, name, json) => page.route(url, (route) => route.fulfill(down.includes(name) ? { status: 500, json: { error: 'read failed' } } : bare === name ? { status: 200, body: 'not JSON' } : { status: 200, headers: { 'X-MS-Contract': '1' }, json: json() }));
  await source('**/api/v1/alert-rules', 'rule', () => ({ ok: true, rules: [] }));
  await source('**/api/v1/portfolio', 'trade', () => ({ portfolio: { trades: [], positions: [] } }));
  await source('**/api/v1/signals?*', 'signal', () => fixture['GET /signals']);
  await source('**/api/v1/settings', 'settings', () => ({ revision: 1, settings: { watchers: 'SMOKE/TEST|M5' } }));
  await source('**/api/v1/runs?limit=40', 'proposal', () => ({ runs }));
  const card = page.locator('section.card', { has: page.getByRole('heading', { name: 'Recent', exact: true }) });
  const error = card.getByRole('alert');
  const proposal = card.getByRole('link', { name: 'E2E agent proposes to open long', exact: true });
  const empty = card.getByText('Nothing to show.', { exact: true });
  const poll = () => page.clock.fastForward(31000); // jumps over the 30 s interval
  const failed = (kinds) => see(error.getByText(`These alerts cannot be loaded: ${kinds}.`, { exact: true }), `These alerts cannot be loaded: ${kinds}.`, 'console.log');
  await page.clock.install();
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await failed('Paper trades');
  if (!await proposal.isVisible()) throw new Error('a failed portfolio read hid the proposal row');
  // the filter hides the only row
  await card.getByLabel('Kind').selectOption('trade');
  await proposal.waitFor({ state: 'detached', timeout: WAIT_MS });
  if (await empty.count() || !await error.isVisible()) throw new Error('a filter without rows hid the failed read');
  await card.getByLabel('Kind').selectOption('all');

  for (const [name, kind] of [['signal', 'Signals'], ['settings', 'Signals'], ['rule', 'Alert rules']]) {
    down = [name];
    await poll();
    await failed(kind);
    if (!await proposal.isVisible()) throw new Error(`a failed ${name} read hid the proposal row`);
    down = [];
    await poll();
    await error.waitFor({ state: 'detached', timeout: WAIT_MS });
  }

  for (const [name, kind] of [['signal', 'Signals'], ['proposal', 'Agent proposals'], ['settings', 'Signals'], ['trade', 'Paper trades'], ['rule', 'Alert rules']]) {
    bare = name;
    await poll();
    await failed(kind);
  }
  bare = '';

  down = ['signal', 'proposal', 'trade', 'rule'];
  await poll();
  await failed('Signals, Agent proposals, Paper trades, Alert rules');
  if (await empty.count() || await proposal.count()) throw new Error('the card shows the empty text or an old row after all reads failed');

  down = [];
  runs = [];
  await poll();
  await see(empty, 'Nothing to show.', 'console.log');
  if (await error.count()) throw new Error('the error stays after a good poll');
});

scenario('a failed read of the advisory positions shows an error until the next good poll', async (page) => {
  let ok = false;
  await page.route('**/api/v1/positions?limit=50', (route) => route.fulfill(ok ? { status: 200, json: { positions: [] } } : { status: 500, json: { error: 'Positions read failed' } }));
  const card = page.locator('section.card', { has: page.getByRole('heading', { name: /^Agent positions, advisory/ }) });
  const error = card.getByRole('alert');
  const empty = card.getByText(/^No agent has opened a position yet\./);
  await page.clock.install();
  await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
  await see(error.getByText('Advisory positions cannot be loaded: Positions read failed', { exact: true }), 'Advisory positions cannot be loaded: Positions read failed', 'console.log');
  if (await empty.count() || await card.getByText(/\d+ open/).count()) throw new Error('the card shows the empty text or an open count after a failed read');

  ok = true;
  await page.clock.fastForward(16000); // jumps over the 15 s interval
  await see(empty, 'No agent has opened a position yet.', 'console.log');
  await see(card.getByRole('heading', { name: 'Agent positions, advisory (0 open)', exact: true }), '(0 open)', 'console.log');
  if (await error.count()) throw new Error('the error stays after a good poll');
});

scenario('a failed read of the headlines shows an error until the next good read', async (page) => {
  let ok = false;
  const item = { title: 'Stubbed headline', source: 'E2E', time: '2026-11-20T12:00:00Z', url: null, tone: null, escalation: false };
  await page.route('**/api/v1/instruments/smoke-test/news?*', (route) => route.fulfill(ok ? { status: 200, json: { items: [item] } } : { status: 500, json: { error: 'News read failed' } }));
  const card = page.locator('section.card', { has: page.getByRole('heading', { name: 'News', exact: true }) });
  const error = card.getByRole('alert');
  await page.goto(BASE + '/instruments/smoke-test', { waitUntil: 'load' });
  await see(error.getByText('Headlines cannot be loaded: News read failed', { exact: true }), 'Headlines cannot be loaded: News read failed', 'console.log');
  await see(card.getByText('last 72h', { exact: true }), 'last 72h without a count', 'console.log');
  if (await card.getByText('No cached headlines.').count()) throw new Error('the card shows the empty text after a failed read');

  ok = true;
  await page.reload({ waitUntil: 'load' });
  await see(card.getByText('Stubbed headline', { exact: true }), 'Stubbed headline', 'console.log');
  await see(card.getByText('last 72h · 1', { exact: true }), 'last 72h · 1', 'console.log');
  if (await error.count()) throw new Error('the error stays after a good read');
});

// Follow-through watches. The browser answers their list, because the seeded stack has no volume impulse.
const WATCHES = '**/api/v1/watches';
const watchesCard = (page) => page.locator('section.card', { has: page.getByRole('heading', { name: 'Follow-through watches', exact: true }) });
const watchList = (watches) => ({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, watches } });
const watchEvent = (time, decision, text, delivery, inputs) => ({ time: `2026-12-22T${time}:00.000000000Z`, close: 70.2, decision, text, delivery, inputs: { judged: { signal: 'buy' }, impulseOpen: 70.25, ...inputs } });
const watchOf = (id, state, outcome, events, signal = 'buy', joined = []) => ({
  id, instrument: 'SMOKE/TEST', openedAt: '2026-12-22T11:00:00.000000Z', deadline: '2026-12-22T12:30:00.000000Z', hardDeadline: '2026-12-22T15:00:00.000000Z', state, outcome, events,
  triggers: [{ granularity: 'M1', barTime: '2026-12-22T10:59:00.000000Z', signal, arrivedAt: '2026-12-22T11:00:00.000000Z' }, ...joined],
});

scenario('the Alerts page shows each follow-through watch, its steps and why it ended', async (page) => {
  const card = watchesCard(page), rows = card.locator('li.agent');
  const held = Promise.withResolvers();
  let answer = watchList([]);
  await page.route(WATCHES, async (route) => { await held.promise; return route.fulfill(answer); });
  await page.clock.install({ time: '2026-12-22T12:05:00Z' });
  const poll = () => page.clock.fastForward(31000); // jumps over the 30 s interval
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await page.clock.fastForward(1000); // Loading stays blank for 200 ms
  await see(card.getByText('Loading…'), 'Loading…', 'console.log');
  held.resolve();
  await see(card.getByText('No watches.', { exact: true }), 'No watches.', 'console.log');

  answer = { status: 500, json: { error: 'Watch read failed' } };
  await poll();
  await see(card.getByRole('alert').getByText('The watches cannot be loaded: Watch read failed', { exact: true }), 'The watches cannot be loaded', 'console.log');
  if (await card.getByText('No watches.').count()) throw new Error('a failed read shows the empty text');

  const joined = [{ granularity: 'M5', barTime: '2026-12-22T11:00:00.000000Z', signal: 'buy', arrivedAt: '2026-12-22T11:05:00.000000Z' }];
  answer = watchList([
    watchOf(1, 'concluded', 'reversal', [watchEvent('11:02', 'confirmed', 'First text', 'sent'), watchEvent('11:06', 'pullback', 'Second text', 'failed'), watchEvent('11:09', 'reversal', 'Third text', '', { judged: { signal: 'sell' } })], 'buy', joined),
    watchOf(2, 'discarded', 'retraced', [watchEvent('11:03', 'retraced', '', '')]),
    watchOf(3, 'waiting for data', '', [watchEvent('11:04', 'confirmed', 'Muted text', '', { muted: 'spread wide, thin hour' })]),
    watchOf(4, 'open', '', [], 'sell'),
  ]);
  await poll();
  await card.getByRole('alert').waitFor({ state: 'detached', timeout: WAIT_MS });
  const up = 'M1 volume impulse up opened the watch';
  const latest = await page.evaluate(() => new Date('2026-12-22T15:00:00Z').toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }));
  const want = [
    ['Open', 'SMOKE/TEST down', /^Ends .+ if nothing new happens, and .+ at the latest\.$/, 'M1 volume impulse down opened the watch'],
    ['Waiting for data', 'SMOKE/TEST up', new RegExp(`^Waits for new M1 bars\\. Ends ${latest} at the latest\\.$`), `${up}|Muted textMessage muted: wide spread, thin trading hour`],
    ['Discarded', 'SMOKE/TEST up', /^Ended: the price came back to where the impulse started\.$/, `${up}|Close 70.2, start price of the impulse 70.25`],
    ['Concluded', 'SMOKE/TEST up', /^Ended: the signal against the move failed, and the move goes on\.$/, `${up}|First textMessage sent|M5 volume impulse up joined the watch|Second textMessage failed|Third textMessage not sent`],
  ];
  if (await rows.count() !== want.length) throw new Error(`the card shows ${await rows.count()} watches, want ${want.length}`);
  for (const [i, [pill, title, end, steps]] of want.entries()) {
    const row = rows.nth(i);
    const got = [await row.locator('.pill').textContent(), await row.locator('strong').textContent(), await row.locator('> .small').textContent(), (await row.locator('.timeline li > div').allTextContents()).join('|')];
    if (got[0] !== pill || got[1] !== title || !end.test(got[2]) || got[3] !== steps) throw new Error(`watch ${i} reads ${JSON.stringify(got)}, want ${pill}, ${title}, ${end}, ${steps}`);
  }
  const width = await page.evaluate(() => document.documentElement.scrollWidth);
  if (width > 390) throw new Error(`the page is ${width} px wide at phone width`);

  for (const [outcome, signal, text] of [['reversal', 'buy', 'the price turned against the move.'], ['exhausted', 'buy', 'the move ran out of strength.'], ['lifetime', 'buy', 'the time ran out before the move gave a clear answer.'],
    ['unconfirmed', 'buy', 'no strong new high confirmed the move within 30 minutes.'], ['unconfirmed', 'sell', 'no strong new low confirmed the move within 30 minutes.']]) {
    answer = watchList([watchOf(5, 'concluded', outcome, [watchEvent('11:30', outcome, '', '')], signal)]);
    await poll();
    await see(card.getByText(`Ended: ${text}`, { exact: true }), `Ended: ${text}`, 'console.log');
  }
  answer = { status: 500, json: { error: 'Watch read failed' } };
  await poll();
  await see(card.getByRole('alert').getByText('The watches cannot be loaded: Watch read failed. The list shows the last loaded watches.', { exact: true }), 'The list shows the last loaded watches.', 'console.log');
  if (await rows.count() !== 1) throw new Error('a failed read hid the last loaded watch');
});

scenario('a new watch message raises one browser notification and its link opens the watch', async (page) => {
  let answer;
  await page.route(WATCHES, (route) => route.fulfill(answer));
  await page.route('**/api/v1/runs?limit=40', (route) => route.fulfill({ json: { runs: [{ id: 7, status: 'succeeded', agentName: 'E2E agent', finishedAt: '2026-12-22T09:00:00Z', proposal: { action: 'open', side: 'long' } }] } }));
  const granularities = ['M1', 'M5'].map((granularity) => ({ granularity, candles: 0, last: null }));
  const botState = { configured: false, enabled: false, halted: false, strategyName: null, strategyRef: null, openPosition: null };
  await page.route('**/api/v1/instruments/smoke-test?granularity=M1', (route) => route.fulfill({ json: { botState, botDecisions: {}, symbol: 'SMOKE/TEST', slug: 'smoke-test', name: 'Smoke test', market: 'test', granularity: 'M1', granularities, candles: [], signals: [], trades: [], agents: [] } }));
  const raised = await recordNotifications(page);
  await page.clock.install({ time: '2026-12-22T12:05:00Z' });
  // loads the page with this event and checks the raised titles and the feed row of the event
  const check = async (what, event, want, delivery) => {
    answer = watchList([watchOf(1, 'open', '', [event])]);
    await page.goto(BASE + '/alerts', { waitUntil: 'load' });
    const got = await raised();
    if (got !== want) throw new Error(`${current}: ${what} raised "${got}", want "${want}"`);
    const row = page.locator('tr', { has: page.getByRole('link', { name: event.text, exact: true }) });
    await see(row, event.text, 'console.log');
    const cells = (await row.locator('td').allTextContents()).slice(1).join('|');
    if (cells !== `Watch|${event.text}|${delivery}`) throw new Error(`${current}: the row of ${what} reads "${cells}"`);
  };
  const fresh = watchEvent('11:40', 'confirmed', 'Fresh text', '');
  await check('a new event', fresh, 'Fresh text', 'not sent');
  await page.evaluate(() => window.raised[0].onclick());
  await page.waitForURL(BASE + '/instruments/smoke-test?granularity=M1&t=2026-12-22T11%3A40%3A00.000000000Z', { timeout: WAIT_MS });
  await check('a reload', fresh, '', 'not sent');
  await check('an old event', watchEvent('11:34', 'confirmed', 'Old text', 'failed'), '', 'failed');
  await check('a muted event', watchEvent('11:41', 'confirmed', 'SMOKE/TEST UP confirmed @ 70.2: 20-bar high on 1.7x volume', '', { muted: 'spread wide, thin hour' }), '', 'muted: wide spread, thin trading hour');
  // at phone width each row shows its delivery without sideways scrolling
  const feed = page.locator('section.card', { has: page.getByRole('heading', { name: 'Recent', exact: true }) }).locator('.scroll');
  const type = feed.getByRole('columnheader', { name: 'Type' });
  if (!await type.isVisible()) throw new Error('the feed hides the type at desktop width');
  await page.setViewportSize({ width: 390, height: 844 });
  const fit = await feed.evaluate((box) => ({ table: box.scrollWidth, view: box.clientWidth, cut: [...box.querySelectorAll('tr > :last-child')].filter((c) => c.scrollWidth > c.clientWidth || c.getBoundingClientRect().right > box.getBoundingClientRect().right).map((c) => c.textContent) }));
  if (fit.table > fit.view || fit.cut.length || await type.isVisible()) throw new Error(`the feed does not fit the phone: ${JSON.stringify(fit)}`);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.evaluate(() => localStorage.setItem('ms.notify.prefs', JSON.stringify({ signal: false, proposal: true, trade: true })));
  await check('a new event with the signal preference off', watchEvent('11:42', 'confirmed', 'Quiet text', 'sent'), '', 'sent');

  // the link that the api stores with a message
  await page.goto(BASE + '/instruments/smoke-test?granularity=M1&t=2026-12-22T11%3A42%3A00Z', { waitUntil: 'load' });
  await see(watchesCard(page).getByText('Quiet text'), 'Quiet text', 'console.log');
  await see(page.getByRole('button', { name: 'M1', exact: true, pressed: true }), 'the pressed M1 button', 'console.log');
  // The card shows loaded data above. It must go away once only another instrument has a watch.
  answer = watchList([{ ...watchOf(2, 'open', '', []), instrument: 'OTHER/TEST' }]);
  await page.clock.fastForward(31000); // jumps over the 30 s interval
  await watchesCard(page).waitFor({ state: 'detached', timeout: WAIT_MS }).catch(() => { throw new Error('an instrument without a watch shows the watch card'); });

  answer = { status: 500, json: { error: 'Watch read failed' } };
  await page.reload({ waitUntil: 'load' });
  await see(watchesCard(page).getByRole('alert'), 'The watches cannot be loaded', 'console.log');
  await page.goto(BASE + '/alerts', { waitUntil: 'load' });
  await see(page.getByText(/^These alerts cannot be loaded: .*Follow-through watches\.$/), 'These alerts cannot be loaded: Follow-through watches.', 'console.log');
  await see(page.getByRole('link', { name: 'E2E agent proposes to open long', exact: true }), 'the proposal row', 'console.log');
});

scenario('the filters of the runs list stay after opening a run', async (page) => {
  const { runs: [stored] } = await api('GET', '/runs?limit=1');
  const { agents: [seeded] } = await api('GET', '/agents');
  const row = (id, more) => ({ ...stored, id, instrument: 'SMOKE/TEST', status: 'succeeded', proposal: { action: 'hold', reasoning: 'no setup' }, validation: { valid: true, reasons: [], freshnessSeconds: 1, priceUsed: 1, committed: false }, ...more });
  const failSafe = { action: 'hold', reasoning: 'fail-safe hold: malformed decision' }, invalid = { valid: false, reasons: ['too late'], freshnessSeconds: 1, priceUsed: 1, committed: false };
  const good = [row(9001), row(9002, { status: 'running' }), row(9003, { status: 'cancelled', validation: invalid }), row(9004, { status: 'waiting_for_event', validation: invalid })];
  // the first row has the id of a stored run, so its page opens
  const bad = [row(stored.id, { status: 'failed' }), row(9005, { status: 'expired' }), row(9006, { validation: invalid }), row(9007, { proposal: failSafe })];
  let runs = [...good, ...bad, row(9008, { status: 'failed', instrument: 'OTHER/TEST' })], instruments = ['SMOKE/TEST', 'OTHER/TEST'];
  await page.route(BASE + '/api/v1/runs?limit=50', (route) => route.fulfill({ json: { runs } }));
  await page.route(BASE + '/api/v1/agents', (route) => route.fulfill({ json: { agents: instruments.map((instrument, i) => ({ ...seeded, id: `a${i}`, instrument, runtime: 'llm', strategyName: 'Trend' })) } }));
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  const problems = page.getByRole('checkbox', { name: 'Only failed or rejected', exact: true });
  const instrument = page.getByRole('combobox', { name: 'Filter by instrument', exact: true });
  const shows = async (want) => {
    const ids = want.map((r) => `#${r.id}`).join();
    await page.waitForFunction((text) => [...document.querySelectorAll('tbody tr td:first-child a')].map((a) => a.textContent).join() === text, ids, { timeout: WAIT_MS })
      .catch(async () => { throw new Error(`${current}: the list shows ${(await page.locator('tbody tr td:first-child a').allTextContents()).join()}, want ${ids}; read console.log in the failure artifact`); });
  };
  await shows(runs);
  await problems.check();
  await shows(runs.slice(good.length));
  await instrument.selectOption('SMOKE/TEST');
  await shows(bad);
  await page.getByRole('link', { name: `#${stored.id}`, exact: true }).click();
  await press(page.getByRole('link', { name: 'Back to runs', exact: true }), 'Back to runs', 'api.log');
  await shows(bad);
  if (!await problems.isChecked() || await instrument.inputValue() !== 'SMOKE/TEST') throw new Error(`${current}: Back to runs lost a filter`);

  runs = good;
  await page.reload({ waitUntil: 'load' });
  await see(page.getByText('No failed or rejected run for SMOKE/TEST in the newest 50.', { exact: true }), 'No failed or rejected run for SMOKE/TEST in the newest 50.', 'console.log');
  // no agent uses the kept instrument any more
  instruments = ['OTHER/TEST'];
  await page.reload({ waitUntil: 'load' });
  await see(page.getByText('No failed or rejected run in the newest 50.', { exact: true }), 'No failed or rejected run in the newest 50.', 'console.log');
  await holds(instrument, 'all', 'console.log');
});

scenario('a refused change of an agent shows the message of the api in the agent list and in the agents panel', async (page) => {
  const { agents: [seeded] } = await api('GET', '/agents');
  const detail = await api('GET', '/instruments/smoke-test');
  const agents = ['One', 'Two'].map((name) => ({ ...seeded, id: `refused-${name}`, name, granularity: 'M5', runtime: 'llm', enabled: true, strategy: 'Trend', strategyName: 'Trend' }));
  let refuse = true;
  await page.route(BASE + '/api/v1/agents', (route) => route.fulfill({ json: { agents } }));
  await page.route(BASE + '/api/v1/strategies', (route) => route.fulfill({ json: { strategies: ['Trend', 'Range'].map((name) => ({ name, archived: false })) } }));
  await page.route(/\/api\/v1\/instruments\/smoke-test(?:\?|$)/, (route) => route.fulfill({ json: { ...detail, agents } }));
  await page.route(/\/api\/v1\/agents\/refused-/, (route) => {
    const agent = agents.find((a) => route.request().url().endsWith(a.id)), patch = route.request().postDataJSON();
    if (refuse) return route.fulfill({ status: 409, json: { error: `${agent.name} refused`, hint: Object.keys(patch).join() } });
    Object.assign(agent, patch);
    return route.fulfill({ json: { ok: true } });
  });
  const message = (text) => page.getByRole('alert').filter({ hasText: text });
  const toggle = (name) => page.getByRole('checkbox', { name: `${name} M5 agent on`, exact: true });
  const on = async (name, want) => { if (await toggle(name).isChecked() !== want) throw new Error(`${current}: the switch of ${name} is ${want ? 'off' : 'on'}`); };
  for (const path of ['/runs', '/instruments/smoke-test']) {
    refuse = true;
    await page.goto(BASE + path, { waitUntil: 'load' });
    // each agent keeps its own message
    for (const name of ['One', 'Two']) {
      await press(toggle(name), `the switch of ${name}`, 'console.log');
      await see(message(`${name} refused: enabled`), `${name} refused: enabled`, 'console.log');
      await on(name, true);
    }
    if (!await message('One refused').isVisible()) throw new Error(`${current}: ${path} lost the first message`);
    if (path !== '/runs') {
      await page.getByText('One', { exact: true }).click();
      const strategy = page.getByRole('combobox', { name: 'Strategy for One M5', exact: true });
      await strategy.selectOption('Range');
      await see(message('One refused: strategy'), 'One refused: strategy', 'console.log');
      await holds(strategy, 'Trend', 'console.log');
      refuse = false;
      await strategy.selectOption('Range');
      await holds(strategy, 'Range', 'console.log');
      await message('One refused').waitFor({ state: 'detached', timeout: WAIT_MS });
    }
    refuse = false;
    await toggle('Two').click();
    await message('Two refused').waitFor({ state: 'detached', timeout: WAIT_MS });
    await page.waitForFunction((label) => !document.querySelector(`[aria-label="${label}"]`).checked, 'Two M5 agent on', { timeout: WAIT_MS });
    agents[1].enabled = true;
  }
});

const RESIDUE = /\d\.\d{6,}/;
// the light theme: --good and --bad
const GOOD = 'rgb(20, 117, 56)', BAD = 'rgb(179, 38, 30)';
const colorOf = (locator) => locator.evaluate((el) => getComputedStyle(el).color);

scenario('each paper trade and position shows why it opened and closed', async (page) => {
  const want = (ok, text) => { if (!ok) throw new Error(`${current}: ${text}`); };
  const wti = { instrument: 'WTICO/USD', entry_price: 70.14099999999999, close_time: '2026-01-05T12:00:00Z' };
  const position = (id, more) => ({ id, instrument: 'WTICO/USD', side: 'long', notional: 1000, entry_price: 70.14099999999999, entry_time: '2026-01-05T10:00:00Z', stop: null, target: null, ...more });
  const portfolio = {
    startingBalance: 10000, cash: 10847.06, marginLocked: 100, unrealized: -17.33, equity: 10929.73, halted: false, dayPnl: 0, realizedTotal: 1075.2899999999997, tradeCount: 89, winCount: 39, resetAt: null,
    positions: [position(91, { unrealized: 49.300000000000004, stop: 69.30000000000001, open_reason: 'Volume impulse above the range.' }), position(92, { instrument: 'NAS100/USD', side: 'short', unrealized: -66.63 })],
    trades: [
      trade(90, -273.35941789203156, { ...wti, close_reason: 'decision', open_reason: 'The flip follows a higher low.', close_decision: `The momentum is gone. ${'The higher timeframe turned down. '.repeat(5)}End of the reason.` }),
      trade(89, 12.5, { ...wti, close_time: '2026-01-05T11:45:00Z', close_reason: 'stop', open_reason: null, close_decision: null }),
      ...Array.from({ length: 48 }, (_, i) => trade(88 - i, 1, { close_time: '2026-01-05T11:30:00Z' })),
    ],
  };
  const advisory = { id: 5, instrument: 'WTICO/USD', granularity: 'M5', side: 'long', notional: 100, entryPrice: 70.14099999999999, stop: 69.30000000000001, lastClose: 70.5, barsHeld: 75, status: 'open' };
  await page.route('**/api/v1/portfolio', (route) => route.fulfill({ json: { portfolio } }));
  await page.route('**/api/v1/positions?limit=50', (route) => route.fulfill({ json: { positions: [advisory] } }));
  const card = (name) => page.locator('section.card', { has: page.getByRole('heading', { name }) });
  const closed = card('Latest 50 closed trades'), open = card(/^Open positions/), agents = card(/^Agent positions, advisory/);
  // the visible part of the scroll box that holds the item, before any sideways scroll
  const inView = async (item, what) => {
    const at = await item.evaluate((el) => {
      const box = el.closest('.scroll'), view = box.getBoundingClientRect(), range = document.createRange();
      range.selectNodeContents(el);
      const text = range.getBoundingClientRect();
      return { left: text.left - view.left, right: view.right - text.right, scrolled: box.scrollLeft };
    });
    want(at.left >= 0 && at.right >= 0 && at.scrolled === 0, `${what} is outside the visible table: ${JSON.stringify(at)}`);
  };
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(BASE + '/portfolio', { waitUntil: 'load' });
    const hint = '39 of 89 trades won · earlier result of -128.23 not included';
    await see(page.locator('.stat', { hasText: 'Realized' }).getByText(hint, { exact: true }), hint, 'console.log');
    await see(closed, 'Latest 50 closed trades', 'console.log');
    await see(agents.getByText('not in the paper balance', { exact: true }), 'not in the paper balance', 'console.log');
    await see(agents.getByRole('columnheader', { name: 'Held', exact: true }), 'Held', 'console.log');
    const titles = await page.locator('main h2').allTextContents();
    want(titles.indexOf('Latest 50 closed trades') < titles.findIndex((t) => t.startsWith('Agent positions')), `the cards stand in the order ${titles}`);
    const at = (time) => page.evaluate((t) => new Date(t).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }), time);
    const openedAt = await at('2026-01-05T10:00:00Z'), opened = `Opened ${openedAt}`;

    // the time in the name tells the buttons of one instrument apart
    const names = await page.getByRole('button', { name: /^Reasons for (WTICO|NAS100)/ }).evaluateAll((all) => all.map((b) => b.getAttribute('aria-label')));
    const wantNames = [`WTICO/USD, opened ${openedAt}`, `NAS100/USD, opened ${openedAt}`, `WTICO/USD, closed ${await at(wti.close_time)}`, `WTICO/USD, closed ${await at('2026-01-05T11:45:00Z')}`].map((n) => `Reasons for ${n}`);
    want(names.join('|') === wantNames.join('|'), `the reason buttons are named ${names.join('|')}`);

    // a click on a link follows the link and leaves the row closed; the page stays here to read the row
    await page.evaluate(() => document.addEventListener('click', (e) => { if (e.target.closest('td a')) e.preventDefault(); }, true));
    for (const box of [open, closed]) {
      await box.getByRole('link', { name: 'WTICO/USD', exact: true }).first().click();
      want(await box.getByRole('button', { name: 'Reasons for WTICO/USD' }).first().getAttribute('aria-expanded') === 'false', 'a click on a link opened the row');
    }

    // one click anywhere on the row
    const lastWti = closed.getByRole('row').filter({ hasText: 'WTICO/USD' }).first();
    const result = lastWti.getByText('-273.36', { exact: true }), reason = lastWti.getByText('decision', { exact: true });
    await see(result, '-273.36', 'console.log');
    await inView(result, 'the result');
    await inView(reason, 'the close reason');
    await result.click();
    const shows = async (box, text) => { await see(box.getByText(text, { exact: true }), text, 'console.log'); await inView(box.getByText(text, { exact: true }).first(), text); };
    for (const text of [opened, 'Opening reason The flip follows a higher low.', `Close reason ${portfolio.trades[0].close_decision}`]) await shows(closed, text);
    await lastWti.getByRole('button', { name: 'Reasons for WTICO/USD', expanded: true }).press('Enter');
    await closed.getByText(opened, { exact: true }).waitFor({ state: 'detached', timeout: WAIT_MS });

    // the row without a journal entry
    await closed.getByRole('button', { name: 'Reasons for WTICO/USD' }).nth(1).click();
    await shows(closed, 'Opening reason No reason recorded');
    await shows(closed, 'Close reason stop');

    const won = open.getByText('+49.30', { exact: true }), lost = open.getByText('-66.63', { exact: true });
    await inView(won, 'the open result');
    await inView(lost, 'the open result');
    want(await colorOf(won) === GOOD && await colorOf(lost) === BAD, `the open results have the colors ${await colorOf(won)} and ${await colorOf(lost)}`);
    want(await colorOf(result) === BAD, `the closed result has the color ${await colorOf(result)}`);
    await open.getByRole('button', { name: 'Reasons for WTICO/USD' }).click();
    for (const text of [opened, 'Opening reason Volume impulse above the range.']) await shows(open, text);
    want(await open.getByText('Close reason').count() === 0, 'an open position shows a close reason');
    await open.getByRole('button', { name: 'Reasons for NAS100/USD' }).click();
    await shows(open, 'Opening reason No reason recorded');

    const text = await page.locator('main').innerText();
    want(!RESIDUE.test(text), `the page shows ${text.match(/\S*\d\.\d{6,}/)?.[0]}`);
    const cells = await open.getByRole('row').filter({ hasText: 'NAS100/USD' }).first().getByRole('cell').allInnerTexts();
    want(cells.slice(2).join() === 'short,70.141,–,–,1,000.00', `the cells of the short position are ${cells}`);
    want(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `the page scrolls sideways at ${width} px`);
  }
});

scenario('the Evaluation page shows the bot decisions of the selected pair', async (page) => {
  const want = (ok, text) => { if (!ok) throw new Error(`${current}: ${text}`); };
  const row = (strategyName, totalRealized, more) => ({ strategyId: 1, strategyName, strategyDbVersion: 1, strategyVersion: null, trades: 3, wins: 1, losses: 2, winRatePct: 33.33333333333333, avgWin: 5.000000000000001, avgLoss: null,
    profitFactor: 0.8300000000000001, totalRealized, maxDrawdownPct: 2.7300000000000004, days: 1, meanR: null, meanRInterval: null, baseline: null, ...more });
  const bucket = { signals: 4, expectancyPct: 0.12340000000000001 };
  const report = (instrument, granularity) => ({
    ok: true, stale: false, scoreboard: [row('Best', 12.000000000000002, { profitFactor: 'inf' }), row('Worst', -273.35941789203156), row('Even', 0, { profitFactor: null })],
    baselines: { window: { from: '2026-01-02T03:00:00Z', to: '2026-01-02T04:35:00Z', candles: 20 }, flipFollowing: { trades: 0, winRatePct: null, totalReturnPct: 0 }, buyAndHold: { totalReturnPct: -1.5000000000000002 } },
    gateDisagreement: { checked: 10, disagreements: 2 },
    axisExpectancy: { trendStrength: { trending: bucket, ranging: bucket, neutral: bucket }, direction: { aligned: bucket, counter: bucket, mixed: bucket }, impulse: { impulsive: bucket, thin: bucket }, location: { aligned: bucket }, exhaustion: { clear: bucket, veto: bucket }, newAxis: { newState: bucket } },
    audit: [{ id: 8, at: '2026-01-02T04:00:00Z', action: 'decision', reason: `Reason for ${instrument}`, instrument, granularity, event: 'flip', strategyId: 1, strategyName: 'Best', strategyDbVersion: 1, decision: { action: 'open', side: 'long' } }],
  });
  let bots = { 'WTICO/USD|M5': { enabled: true }, 'NAS100/USD|M5': { enabled: false } }; // null fails the read of the settings
  let held, down = false;
  const sent = [];
  await page.route('**/api/v1/settings', (route) => route.fulfill(bots ? { json: { revision: 1, settings: { bot: { bots } } } } : { status: 500, json: { error: 'private' } }));
  await page.route(/\/api\/v1\/evaluation(\?|$)/, async (route) => {
    const { search, searchParams } = new URL(route.request().url());
    sent.push(search);
    await held?.promise;
    return route.fulfill(down ? { status: 500, json: { error: 'private' } } : { headers: { 'X-MS-Contract': '1' }, json: report(searchParams.get('instrument') ?? 'DEFAULT/PAIR', searchParams.get('granularity') ?? 'M5') });
  });
  const select = page.getByRole('combobox', { name: 'Instrument and timeframe', exact: true });
  const card = (name) => page.locator('section.card', { has: page.getByRole('heading', { name, exact: true }) });
  const decisions = card('Bot decisions');
  const reason = (instrument) => decisions.getByText(`Reason for ${instrument}`, { exact: true });
  const requested = (query) => { const got = JSON.stringify(sent.splice(0)); want(got === JSON.stringify([query]), `the page sent ${got}, want one request with "${query}"`); };

  await page.goto(BASE + '/evaluation', { waitUntil: 'load' });
  await see(reason('WTICO/USD'), 'Reason for WTICO/USD', 'console.log');
  requested('?instrument=WTICO%2FUSD&granularity=M5');
  await holds(select, 'WTICO/USD|M5', 'console.log');
  const titles = (await page.locator('main h2').allTextContents()).join();
  want(titles === 'Scoreboard,Agents against the paper bots,Baselines,Bot decisions,Bot against alert filter,Result by market condition', `the cards stand in the order ${titles}`);

  const text = await page.locator('main').innerText();
  want(!RESIDUE.test(text), `the page shows ${text.match(/\S*\d\.\d{6,}/)?.[0]}`);
  const rows = async (name) => (await card(name).locator('tbody tr').evaluateAll((all) => all.map((r) => [...r.cells].map((c) => c.innerText.trim()).join(' | '))));
  const board = await rows('Scoreboard');
  want(board.join('\n') === ['Worst v1 | 3 | -273.36 | 1 | 2 | 33.3333% | 5.00 | — | 0.83 | 2.73%', 'Even v1 | 3 | 0.00 | 1 | 2 | 33.3333% | 5.00 | — | — | 2.73%', 'Best v1 | 3 | 12.00 | 1 | 2 | 33.3333% | 5.00 | — | ∞ | 2.73%'].join('\n'), `the scoreboard shows ${JSON.stringify(board)}`);
  const conditions = await rows('Result by market condition');
  want(conditions.map((r) => r.replace(' | 4 | 0.1234%', '')).join() === ['Trend strength | Trending', 'Trend strength | Sideways', 'Trend strength | Neutral', 'Direction | With the signal', 'Direction | Against the signal', 'Direction | Mixed',
    'Impulse | Strong', 'Impulse | Weak', 'Distance from average price | With the signal', 'Exhaustion | Not exhausted', 'Exhaustion | Exhausted', 'newAxis | newState'].join(), `the market conditions are ${JSON.stringify(conditions)}`);
  want(await colorOf(card('Scoreboard').getByText('-273.36', { exact: true })) === BAD && await colorOf(card('Scoreboard').getByText('12.00', { exact: true })) === GOOD, 'the realized results have no color');

  // while the next answer is on its way, no decision of the old pair stands under the new name
  held = Promise.withResolvers();
  await select.selectOption('NAS100/USD|M5');
  await reason('WTICO/USD').waitFor({ state: 'detached', timeout: WAIT_MS });
  want(await card('Scoreboard').isVisible(), 'the scoreboard of all instruments went away');
  held.resolve();
  await see(reason('NAS100/USD'), 'Reason for NAS100/USD', 'console.log');
  await see(decisions.getByText(/^NAS100\/USD M5 · /), 'NAS100/USD M5', 'console.log');
  await see(card('Baselines').getByText(/^NAS100\/USD M5 · 20 candles/), 'NAS100/USD M5 in Baselines', 'console.log');
  requested('?instrument=NAS100%2FUSD&granularity=M5');
  await page.reload({ waitUntil: 'load' });
  await see(reason('NAS100/USD'), 'Reason for NAS100/USD after a reload', 'console.log');
  await holds(select, 'NAS100/USD|M5', 'console.log');
  requested('?instrument=NAS100%2FUSD&granularity=M5');

  // a failed read keeps the select, so another pair can still be read
  down = true;
  await select.selectOption('WTICO/USD|M5');
  await see(page.getByRole('alert').getByText(/^Evaluation unavailable\./), 'Evaluation unavailable.', 'console.log');
  down = false;
  await select.selectOption('NAS100/USD|M5');
  await see(reason('NAS100/USD'), 'Reason for NAS100/USD after an error', 'console.log');
  want(await page.locator('main').getByRole('alert').count() === 0, 'the error stays after a good read');

  await page.setViewportSize({ width: 390, height: 900 });
  const region = page.getByRole('region', { name: 'Scoreboard', exact: true });
  await region.focus();
  const box = await region.evaluate((el) => ({ focused: el === document.activeElement, tab: el.tabIndex, hidden: el.scrollWidth - el.clientWidth, overflow: getComputedStyle(el).overflowX }));
  want(box.focused && box.tab === 0 && box.hidden > 0 && box.overflow === 'auto', `the keyboard cannot scroll the scoreboard: ${JSON.stringify(box)}`);
  // WebKit under Playwright on macOS does not scroll with arrow keys, so only other systems, such as the Linux CI, press them.
  if (process.platform !== 'darwin') {
    await page.keyboard.press('ArrowRight');
    await page.waitForFunction((el) => el.scrollLeft > 0, await region.elementHandle(), { timeout: WAIT_MS })
      .catch(() => { throw new Error(`${current}: ArrowRight does not scroll the scoreboard`); });
  }
  want(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'the page scrolls sideways at 390 px');

  sent.length = 0;
  // an address that names no valid pair selects the first bot
  await page.goto(BASE + '/evaluation?instrument=WTICO%2FUSD%7CH1&granularity=M5', { waitUntil: 'load' });
  await see(reason('WTICO/USD'), 'Reason for WTICO/USD after an invalid address', 'console.log');
  await holds(select, 'WTICO/USD|M5', 'console.log');
  requested('?instrument=WTICO%2FUSD&granularity=M5');
  await page.goto(BASE + '/evaluation?instrument=XAU%2FUSD&granularity=H1', { waitUntil: 'load' });
  await see(reason('XAU/USD'), 'Reason for XAU/USD', 'console.log');
  await holds(select, 'XAU/USD|H1', 'console.log');
  want((await select.locator('option').allTextContents()).join() === 'WTICO/USD M5,NAS100/USD M5,XAU/USD H1', 'the select does not hold the bots and the pair of the address');
  requested('?instrument=XAU%2FUSD&granularity=H1');
  for (const none of [{}, null]) {
    bots = none;
    await page.goto(BASE + '/evaluation?instrument=XAU%2FUSD&granularity=H1', { waitUntil: 'load' });
    await see(reason('XAU/USD'), 'Reason for XAU/USD without a bot', 'console.log');
    await holds(select, 'XAU/USD|H1', 'console.log');
    requested('?instrument=XAU%2FUSD&granularity=H1');
    await page.goto(BASE + '/evaluation', { waitUntil: 'load' });
    await see(reason('DEFAULT/PAIR'), 'Reason for DEFAULT/PAIR', 'console.log');
    want(await select.count() === 0, 'the page shows a select without configured bots');
    requested('');
  }

  // the address of the card: it is in view after the report, and stays there when a card above it loads later
  await page.setViewportSize({ width: 390, height: 844 });
  const later = Promise.withResolvers();
  await page.route('**/api/v1/evaluation/shadow', async (route) => {
    await later.promise;
    const checks = Array.from({ length: 12 }, (_, i) => ({ name: `Check ${i}`, value: '1', minimum: true, limit: '2', passed: false }));
    const agent = { id: 'a', name: 'Late agent', instrument: 'XAU/USD', granularity: 'H1', from: '2026-01-02T03:00:00Z', missing: 0, late: 0, pending: 0, invalid: 0, recovered: 0, recoveredOk: 0,
      freshness: null, latency: null, costUsd: 0, otherViolations: 0, otherDuplicates: 0, checks };
    return route.fulfill({ headers: { 'X-MS-Contract': '1' }, json: { ok: true, start: '2026-01-01T00:00:00Z', events: 1, agents: [agent] } });
  });
  const inView = () => page.waitForFunction(() => {
    const top = document.querySelector('#bot-decisions h2')?.getBoundingClientRect().top;
    return top >= document.querySelector('.nav').getBoundingClientRect().bottom && top < innerHeight / 2;
  }, null, { timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: the card Bot decisions is not in view`); });
  await page.goto(BASE + '/evaluation?instrument=XAU%2FUSD&granularity=H1#bot-decisions', { waitUntil: 'load' });
  await see(reason('XAU/USD'), 'Reason for XAU/USD below the late card', 'console.log');
  await inView();
  await see(decisions.getByText('Bars without a decision are not listed.', { exact: true }), 'Bars without a decision are not listed.', 'console.log');
  const before = await page.evaluate(() => scrollY);
  later.resolve();
  await see(card('Agents against the paper bots').getByText('Late agent', { exact: true }), 'Late agent', 'console.log');
  await page.waitForFunction((y) => scrollY > y + 200, before, { timeout: WAIT_MS }).catch(() => { throw new Error(`${current}: the late card did not move the page`); });
  await inView();
});

const TEXT_FORM = 'Strategy text', SETTINGS_FORM = 'Signal values';
const filling = (label, values) => ({ type: 'fill', label, fields: Object.entries(values).map(([field, value]) => ({ field, value })) });
const writing = (text) => filling(TEXT_FORM, { 'Strategy prompt': text });
const COPILOT_SETTINGS = { 'Fresh flip window': '3', 'Impulse volume multiple': '2.5', 'Impulse volume window': '30', 'Impulse cooldown': '4' };
const control = (page, field) => page.locator(`main [data-copilot="${field}"]`);
const besideSave = (page, form) => control(page, form === TEXT_FORM ? 'Strategy prompt' : 'Fresh flip window').locator('xpath=ancestor::form').getByText('Filled in by the copilot, not saved', { exact: true });
const isFilled = async (page, form, fields) => {
  for (const field of fields) {
    await expect(control(page, field), field).toHaveAttribute('data-filled', '');
    await expect(control(page, field), field).toHaveAccessibleDescription('Filled in by the copilot, not saved');
    expect(await control(page, field).evaluate((el) => getComputedStyle(el).borderStyle), field).toBe('dashed');
  }
  await expect(besideSave(page, form)).toBeVisible();
};
const isUnmarked = async (page, form) => {
  await expect(page.locator('main [data-filled]')).toHaveCount(0);
  await expect(besideSave(page, form)).toBeHidden();
};
const replaces = (page) => page.getByRole('dialog', { name: 'Replace your text?', exact: true });
// the requests of the page that can store something
const writesOf = (page) => {
  const sent = [];
  page.on('request', (r) => { if (r.method() !== 'GET' && r.url().startsWith(BASE + '/api/v1/')) sent.push(r); });
  return sent;
};
const shown = (page) => page.evaluate(() => [...document.querySelectorAll('main form [data-copilot]')].map((el) => el.value));

scenario('the copilot fills in the strategy text, and only Save sends the shown text', async (page) => {
  const name = 'e2e-fill', stored = 'Stored text.', text = 'Text of the copilot.\nClose after 20 bars.';
  await createStrategy(name, stored);
  const chats = await holdChats(page), writes = writesOf(page);
  await openCopilotOn(page, `/strategies?name=${name}`);
  await holds(promptBox(page), stored, 'api.log');
  await askOpen(page, chats, 0, writing('First text.'));
  await holds(promptBox(page), 'First text.', 'console.log');
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  await expect(line(page)).toHaveText('Filled in Strategy text');
  // a marked field is replaced without a question
  await chats.send(0, writing(text));
  await holds(promptBox(page), text, 'console.log');
  await expect(replaces(page)).toBeHidden();
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  expect(await chats.running(0), 'the answer runs').toBe(true);
  await finish(page, chats, 0);
  // Discard takes the text of the copilot away, and so does an edit of the operator with its mark
  await button(page, 'Discard changes').click();
  await holds(promptBox(page), stored, 'console.log');
  await isUnmarked(page, TEXT_FORM);
  await askOpen(page, chats, 1, writing(text));
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  await promptBox(page).press('End');
  await promptBox(page).pressSequentially('!');
  await isUnmarked(page, TEXT_FORM);
  await chats.send(1, writing(text));
  await answer(replaces(page), 'Replace');
  await holds(promptBox(page), text, 'console.log');
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  await finish(page, chats, 1);
  expect(writes.map((r) => r.url()), 'writes before Save').toEqual([]);
  await page.route(`${detailOf(name)}/versions`, (route) => route.fulfill({ status: 500, json: { error: 'Not stored' } }));
  await button(page, 'Save as v2').click();
  await see(page.locator('main').getByRole('alert').filter({ hasText: 'Not stored' }), 'Not stored', 'console.log');
  await isUnmarked(page, TEXT_FORM);
  await holds(promptBox(page), text, 'console.log');
  expect(writes.map((r) => r.postDataJSON())).toEqual([{ prompt: text, baseVersion: 1, editedVersion: 1 }]);
});

scenario('the copilot fills in the signal values, and only Save sends the shown values', async (page) => {
  const chats = await holdChats(page), writes = writesOf(page), fields = Object.keys(COPILOT_SETTINGS);
  const { revision } = await api('GET', '/settings');
  await page.route(BASE + '/api/v1/settings', (route) => (route.request().method() === 'GET' ? route.continue() : route.fulfill({ status: 500, json: { error: 'Not stored' } })));
  await openCopilotOn(page, '/alerts');
  await askOpen(page, chats, 0, filling(SETTINGS_FORM, COPILOT_SETTINGS));
  await expect(line(page)).toHaveText(`Filled in ${SETTINGS_FORM}`, { timeout: WAIT_MS });
  await expect(control(page, 'Fresh flip window')).toBeInViewport(); // the form stands below the other cards
  await isFilled(page, SETTINGS_FORM, fields);
  expect(await shown(page)).toEqual(Object.values(COPILOT_SETTINGS));
  await expect(page.getByRole('textbox', { name: 'Fresh flip window (bars)', exact: true })).toHaveValue('3'); // the description is no part of the name
  // an edit ends the mark of its field only, and the other fields still take a value without a question
  await control(page, 'Fresh flip window').fill('5');
  await expect(page.locator('main [data-filled]')).toHaveCount(3);
  await chats.send(0, filling(SETTINGS_FORM, { 'Impulse cooldown': '6' }));
  await expect(control(page, 'Impulse cooldown')).toHaveValue('6');
  await expect(replaces(page)).toBeHidden();
  await finish(page, chats, 0);
  expect(writes.map((r) => r.url()), 'writes before Save').toEqual([]);
  await button(page, 'Save').filter({ visible: true }).click();
  await see(page.locator('main').getByRole('alert').filter({ hasText: 'Not stored' }), 'Not stored', 'console.log');
  await isUnmarked(page, SETTINGS_FORM);
  expect(writes.map((r) => r.postDataJSON())).toEqual([{ freshBars: 5, impulseVolMult: 2.5, impulseVolWindow: 30, impulseCooldownBars: 6, baseRevision: revision }]);
});

scenario('a later read that replaces a filled-in signal value ends the mark of its field only', async (page) => {
  const chats = await holdChats(page), path = BASE + '/api/v1/settings', bars = control(page, 'Fresh flip window');
  const stored = await api('GET', '/settings');
  const answerWith = (freshBars) => (route) => route.fulfill({ json: { ...stored, settings: { ...stored.settings, freshBars, impulseVolMult: 2, impulseCooldownBars: 4 } } });
  await page.route(path, answerWith(3));
  await openCopilotOn(page, '/alerts');
  await expect(bars).toHaveValue('3', { timeout: WAIT_MS });
  // the next visit shows the held values while its reads still run; the alert feed reads the settings too
  await goTo(page, '/runs');
  await expect(bars).toHaveCount(0);
  const later = Promise.withResolvers();
  await page.route(path, async (route) => { await later.promise; await answerWith(5)(route); });
  await goTo(page, '/alerts');
  await expect(bars).toHaveValue('3');
  // the first and the last value are the ones that the fields show already
  const fields = { 'Fresh flip window': '3', 'Impulse volume multiple': '2.5', 'Impulse cooldown': '4' };
  await askOpen(page, chats, 0, filling(SETTINGS_FORM, fields));
  await expect(line(page)).toHaveText(`Filled in ${SETTINGS_FORM}`, { timeout: WAIT_MS });
  await isFilled(page, SETTINGS_FORM, Object.keys(fields));
  later.resolve();
  await expect(bars).toHaveValue('5', { timeout: WAIT_MS });
  await expect(bars).not.toHaveAttribute('data-filled');
  await expect(bars).toHaveAccessibleDescription('a number, or blank for the default'); // the title of the field
  await isFilled(page, SETTINGS_FORM, ['Impulse volume multiple', 'Impulse cooldown']);
  await expect(control(page, 'Impulse volume multiple')).toHaveValue('2.5');
  await expect(control(page, 'Impulse cooldown')).toHaveValue('4');
  await finish(page, chats, 0);
});

scenario('each filter and form field of the map has its control, and the copilot sets each filter', async (page) => {
  const map = JSON.parse(readFileSync(join(here, '../../internal/chat/pages.json'), 'utf8'));
  await createStrategy('e2e-filter', 'Text.');
  const { agents: [seeded] } = await api('GET', '/agents'), { runs: [stored] } = await api('GET', '/runs?limit=1');
  const run = (id, more) => ({ ...stored, id, status: 'succeeded', instrument: 'SMOKE/TEST', agentName: `Agent ${id}`, proposal: { action: 'open', side: 'long', reasoning: 'x' }, validation: { valid: true, reasons: [] }, ...more });
  await page.route(/\/api\/v1\/runs\?limit=(40|50)$/, (route) => route.fulfill({ json: { runs: [run(9001), run(9002, { status: 'failed' }), run(9003, { instrument: 'OTHER/TEST' })] } }));
  const signal = { instrument: 'SMOKE/TEST', granularity: 'M5', time: '2026-12-20T12:00:00Z', kind: 'supertrend-flip', signal: 'buy', price: 70, verdict: null, reason: null, notified: 0 };
  await page.route('**/api/v1/signals?*', (route) => route.fulfill({ json: { signals: [signal] } }));
  const settings = await api('GET', '/settings');
  settings.settings.bot = { bots: { 'WTICO/USD|M5': { enabled: true }, 'NAS100/USD | H1': { enabled: false } } };
  await page.route('**/api/v1/settings', (route) => route.fulfill({ json: settings }));
  const main = page.locator('main'), tiles = page.locator('.tile'), total = (await api('GET', '/desk')).instruments.length;
  const has = (text, yes = true) => () => expect(main.getByText(text)).toHaveCount(yes ? 1 : 0, { timeout: WAIT_MS });
  // the steps of each filter: a value and what the page shows after it
  const steps = {
    desk: [['Only with a bot or agent', 'off', () => expect(tiles).toHaveCount(total)], ['Market', 'test', () => expect(tiles).toHaveCount(1)], ['Market', 'all', () => expect(tiles).toHaveCount(total)], ['Only with a bot or agent', 'on', () => expect(tiles).not.toHaveCount(total)]],
    evaluation: [['Instrument and timeframe', 'NAS100/USD H1', () => page.waitForURL(/instrument=NAS100%2FUSD&granularity=H1$/)]],
    strategies: [['Filter strategies', 'Archived', () => expect(listRow(page, 'e2e-filter')).toHaveCount(0)], ['Filter strategies', 'All', () => expect(listRow(page, 'e2e-filter')).toHaveCount(1)]],
    runs: [['Instrument', 'SMOKE/TEST', has('#9003', false)], ['Only failed or rejected', 'on', has('#9001', false)], ['Instrument', 'All instruments', has('#9002')]],
    alerts: [['hide filtered-out signals', 'off', has('Buy flip SMOKE/TEST M5 at 70')], ['Kind', 'Agent proposals', has('Buy flip SMOKE/TEST M5 at 70', false)], ['Kind', 'Signals', has('Agent 9001 proposes to open long', false)]],
    settings: [['Tab', 'Theme', () => expect(main.getByRole('group', { name: 'Colours', exact: true })).toBeVisible()], ['Tab', 'Models', () => expect(main.getByRole('group', { name: 'Colours', exact: true })).toBeHidden()]],
  };
  const chats = await holdChats(page), writes = writesOf(page);
  for (const { name, title, filters = [], forms = [], values = {} } of map.filter((p) => p.filters || p.forms)) {
    if (name === 'runs') await page.route(BASE + '/api/v1/agents', (route) => route.fulfill({ json: { agents: ['SMOKE/TEST', 'OTHER/TEST'].map((instrument, i) => ({ ...seeded, id: `a${i}`, instrument, runtime: 'llm', strategyName: 'Trend' })) } }));
    await openCopilotOn(page, name === 'desk' ? '/' : name === 'strategies' ? '/strategies?name=e2e-filter' : `/${name}`);
    const fields = [...filters, ...forms.flatMap((f) => f.fields)];
    await expect(page.locator('main [data-copilot]'), title).toHaveCount(fields.length, { timeout: WAIT_MS });
    for (const field of fields) {
      await expect(control(page, field), `${title}: ${field}`).toHaveCount(1);
      const { type, offers } = await control(page, field).evaluate((el) => ({ type: el.type, offers: el.type === 'checkbox' ? ['on', 'off'] : el.options ? [...el.options].map((o) => o.text) : el.matches('div') ? [...el.querySelectorAll('button')].map((b) => b.value) : undefined }));
      expect(type, field).not.toBe('password');
      if (values[field]) expect(offers, `${title}: the values of ${field}`).toEqual(values[field]);
    }
    expect([...new Set(steps[name].map(([field]) => field))].sort(), `the checked filters of ${title}`).toEqual([...filters].sort());
    await ask(page, 'Question 0');
    for (const [field, value, check] of steps[name]) {
      await chats.send(0, filling(`${field}: ${value}`, { [field]: value }));
      await expect(line(page)).toHaveText(`Filled in ${field}: ${value}`, { timeout: WAIT_MS });
      await check();
    }
    await expect(page.locator('main [data-filled]')).toHaveCount(0);
  }
  expect(writes.map((r) => r.url())).toEqual([]);
});

scenario('on the Desk "Split" one answer with both filters gives the same list in both orders and from each start state', async (page) => {
  const FILTERS = [['Market', 'indices'], ['Only with a bot or agent', 'on']];
  const chats = await holdChats(page), title = page.locator('.split-title h2'), mine = control(page, 'Only with a bot or agent'), names = page.locator('.split-name');
  await page.addInitScript(() => { localStorage.setItem('ms-desk', 'split'); localStorage.setItem('ms-desk-favs', '["DE30/EUR","XAU/USD"]'); });
  for (const [width, height] of [[1440, 900], [390, 844]]) {
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/');
    await expect(names, `${width} px`).not.toHaveCount(0, { timeout: WAIT_MS });
    await ask(page, 'Question 0');
    const fill = async (fields) => {
      const label = fields.map(([field, value]) => `${field}: ${value}`).join(', ');
      await chats.send(0, filling(label, Object.fromEntries(fields)));
      await expect(line(page)).toHaveText(`Filled in ${label}`, { timeout: WAIT_MS });
    };
    for (const market of ['all', 'commodities', 'indices']) for (const on of ['off', 'on']) for (const search of ['', 'gold']) for (const fields of [FILTERS, FILTERS.toReversed()]) {
      if (search && width === 390) continue; // there the open copilot covers the search box
      await fill([['Market', market], ['Only with a bot or agent', on]]);
      if (search) await page.getByRole('textbox', { name: 'Find an instrument', exact: true }).fill(search);
      await fill(fields);
      await expect(title, `${width} px, from ${market}, ${on} and "${search}"`).toHaveText('Indices, only mine');
      await expect(mine).toBeChecked();
      await expect(names).toHaveText(['DAX 40, DE30/EUR']);
    }
  }
});

scenario('with typed text the copilot asks before it fills in a form, and it asks before it leaves its own text', async (page) => {
  const name = 'e2e-fill-asks';
  await createStrategy(name, 'Stored text.');
  const chats = await holdChats(page), writes = writesOf(page);
  const forms = [[TEXT_FORM, `/strategies?name=${name}`, 'Strategy prompt', 'Typed text.', 'Text of the copilot.'], [SETTINGS_FORM, '/alerts', 'Impulse cooldown', '9', '4']];
  for (const [width, height] of [[1440, 900], [390, 844]]) {
    await page.setViewportSize({ width, height });
    for (const [form, path, name, typed, text] of forms) {
      await page.goto('about:blank'); // a change of the hash alone loads no page
      await page.goto(BASE + path, { waitUntil: 'load' });
      const field = control(page, name);
      await expect(field, `${form} at ${width} px`).toBeVisible({ timeout: WAIT_MS });
      await field.fill(typed);
      await openCopilot(page);
      await askOpen(page, chats, 0, filling(form, { [name]: text }));
      await see(replaces(page).getByText(`“${form}”`), 'the question with the name of the form', 'console.log');
      await answer(replaces(page), 'Cancel');
      await expect(line(page)).toHaveText(`Not filled in: ${form}`);
      await expect(field).toHaveValue(typed);
      await isUnmarked(page, form);
      await chats.send(0, filling(form, { [name]: text }));
      await answer(replaces(page), 'Replace');
      await expect(line(page)).toHaveText(`Filled in ${form}`);
      await expect(field).toHaveValue(text);
      await expect(field).toHaveAttribute('data-filled', '');
      if (form === SETTINGS_FORM) { // one press of Replace fills in several fields
        const two = { 'Fresh flip window': '3', 'Impulse volume multiple': '2.5' };
        await copilot(page).getByRole('button', { name: 'Close', exact: true }).click(); // on a phone the open panel covers the page
        await field.fill(typed);
        await openCopilot(page);
        await chats.send(0, filling(form, two));
        await answer(replaces(page), 'Replace');
        for (const [other, value] of Object.entries(two)) await expect(control(page, other), other).toHaveValue(value);
        await isFilled(page, form, Object.keys(two));
        await expect(field).toHaveValue(typed);
      }
      // text of the copilot alone counts as text of the page too
      await page.reload({ waitUntil: 'load' });
      await openCopilot(page);
      await askOpen(page, chats, 0, filling(form, { [name]: text }));
      await expect(line(page)).toHaveText(`Filled in ${form}`, { timeout: WAIT_MS });
      await chats.send(0, SMOKE);
      await answer(leaves(page), 'Cancel');
      await expect(field).toHaveValue(text);
      await expect(field).toHaveAttribute('data-filled', '');
    }
  }
  expect(writes.map((r) => r.url())).toEqual([]);
});

scenario('one answer opens a strategy and fills in its text, and a page or a field that is missing after 5 seconds changes nothing', async (page) => {
  const [one, two] = ['e2e-fill-one', 'e2e-fill-two'];
  for (const name of [one, two]) await createStrategy(name, `Text of ${name}.`);
  const chats = await holdChats(page);
  await page.clock.install();
  await openCopilotOn(page, '/portfolio');
  const read = await heldBy(page, detailOf(one), () => askOpen(page, chats, 0, opening('strategies', one, `Strategies, ${one}`)));
  await chats.send(0, writing('With a time stop.'));
  await read.continue();
  await holds(promptBox(page), 'With a time stop.', 'api.log');
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  await expect(line(page)).toHaveText('Filled in Strategy text');
  // a broken connection keeps the line and the text
  await chats.fail(0);
  await see(copilot(page).getByRole('alert').filter({ hasText: 'Load failed' }), 'Load failed', 'console.log');
  await expect(line(page)).toHaveText('Filled in Strategy text');
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  // the strategy behind the open wizard takes the text only after its read ends
  await openCopilotOn(page, `/strategies?name=${one}`);
  await holds(promptBox(page), `Text of ${one}.`, 'api.log');
  await button(page, 'New strategy').click();
  const again = await heldBy(page, detailOf(one), () => askOpen(page, chats, 0, opening('strategies', one, `Strategies, ${one}`)));
  await chats.send(0, writing('With a time stop.'));
  await expect(line(page)).toContainText(`Opened Strategies, ${one}`);
  await page.waitForTimeout(500); // a wrong fill would follow within this time
  await expect(promptBox(page)).toHaveCount(0);
  await expect(line(page)).toContainText(`Opened Strategies, ${one}`);
  await again.continue();
  await holds(promptBox(page), 'With a time stop.', 'api.log');
  await isFilled(page, TEXT_FORM, ['Strategy prompt']);
  await expect(line(page)).toHaveText('Filled in Strategy text');
  await finish(page, chats, 0);
  const late = async (n, event) => {
    await chats.send(n, event);
    await page.clock.runFor(4000);
    await expect(conversation(page).locator('.bubble').last()).not.toContainText('illed in');
    await page.clock.runFor(2000);
    await expect(line(page)).toHaveText(`Not filled in: ${event.label}`);
    await finish(page, chats, n);
  };
  // the operator opened another strategy during the answer, also after a question in the wizard, and later another page
  for (const wizard of [false, true]) {
    await openCopilotOn(page, `/strategies?name=${one}`);
    await holds(promptBox(page), `Text of ${one}.`, 'api.log');
    if (wizard) await button(page, 'New strategy').click();
    await askOpen(page, chats, 0, { type: 'tool', name: 'fill_form', state: 'running' });
    await listRow(page, two).click();
    await holds(promptBox(page), `Text of ${two}.`, 'api.log');
    await late(0, writing('For the first strategy.'));
    await holds(promptBox(page), `Text of ${two}.`, 'console.log');
  }
  await askOpen(page, chats, 1, opening('strategies', two, `Strategies, ${two}`));
  await expect(line(page)).toContainText(`Opened Strategies, ${two}`);
  await goTo(page, '/runs');
  await late(1, writing('For the second strategy.'));
  // a field without its value, a password field and an address find no control
  await openCopilotOn(page, '/settings#models');
  await page.getByLabel(/key/i).filter({ visible: true }).first().evaluate((el) => { el.dataset.copilot = 'Key'; });
  await askOpen(page, chats, 0, opening('settings', '', 'Settings'));
  await late(0, filling('Key', { Key: 'x' }));
  expect(await control(page, 'Key').evaluate((el) => [el.type, el.value])).toEqual(['password', '']);
  // a connection that breaks while the fields are awaited keeps the line too
  await askOpen(page, chats, 1, filling('Tab: https://example.com/', { Tab: 'https://example.com/' }));
  await chats.fail(1);
  await expect(line(page)).toHaveText('Not filled in: Tab: https://example.com/');
  await staysOn(page, '/settings#models');
});

scenario('the description stands beside Save of the signal values whenever Save is in view', async (page) => {
  const chats = await holdChats(page);
  for (const [width, height] of [[390, 844], [844, 340]]) {
    await page.setViewportSize({ width, height });
    await openCopilotOn(page, '/alerts');
    await askOpen(page, chats, 0, filling(SETTINGS_FORM, COPILOT_SETTINGS));
    await expect(line(page)).toHaveText(`Filled in ${SETTINGS_FORM}`, { timeout: WAIT_MS });
    await copilot(page).getByRole('button', { name: 'Close', exact: true }).click();
    const save = button(page, 'Save').filter({ visible: true }), text = besideSave(page, SETTINGS_FORM);
    await save.evaluate((el) => el.scrollIntoView({ block: 'center' }));
    await expect(save).toBeInViewport({ ratio: 0.99 });
    await expect(text, `the description at ${width} px`).toBeInViewport({ ratio: 0.99 });
    const [a, b] = [await save.boundingBox(), await text.boundingBox()];
    expect(b.x >= a.x + a.width && b.y < a.y + a.height && b.y + b.height > a.y, `${width} px: ${JSON.stringify([a, b])}`).toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `no sideways scroll at ${width} px`).toBe(true);
  }
});

const agentsCard = (page) => page.getByRole('group', { name: 'Agents', exact: true });
const addAgent = (page, granularity) => agentsCard(page).getByRole('button', { name: `Add agent for ${granularity}`, exact: true });
// the requests that could start a run or change a paid switch
const costsOf = (page) => {
  const sent = [];
  page.on('request', (r) => { if (/\/api\/v1\/(?:runs|operator)(?:[/?]|$)/.test(r.url())) sent.push(`${r.method()} ${r.url()}`); });
  return sent;
};
const agentsOf = async (instrument) => (await api('GET', '/agents')).agents.filter((a) => a.instrument === instrument);
const cardFocused = (page) => page.waitForFunction(() => document.activeElement?.ariaLabel === 'Agents', null, { timeout: WAIT_MS })
  .catch(() => { throw new Error(`${current}: the focus is not in the Agents card`); });

scenario('an agent is added for the shown timeframe, switched off and with the runtime of the active provider', async (page) => {
  const costs = costsOf(page);
  const answer = await api('GET', '/settings');
  let provider, settingsRead, stored;
  await page.route(BASE + '/api/v1/settings', async (route) => {
    await settingsRead.promise;
    await route.fulfill({ json: { ...answer, settings: { ...answer.settings, provider } } });
  });
  await page.route(BASE + '/api/v1/agents', async (route) => { await stored.promise; await route.continue(); });
  for (const [active, granularity, runtime] of [['claude-code', 'M5', 'claude-code'], ['openai', 'M15', 'llm']]) {
    [provider, settingsRead, stored] = [active, Promise.withResolvers(), Promise.withResolvers()];
    await page.goto(`${BASE}/instruments/xag-usd?granularity=${granularity}`, { waitUntil: 'load' });
    const button = addAgent(page, granularity);
    await see(button, `Add agent for ${granularity}`, 'console.log');
    if (await button.isEnabled()) throw new Error(`${current}: the button is enabled before the settings are read`);
    settingsRead.resolve();
    await expect(button).toBeEnabled({ timeout: WAIT_MS });
    await button.focus();
    await Promise.all([page.waitForRequest((r) => r.method() === 'POST' && r.url() === BASE + '/api/v1/agents'), page.keyboard.press('Enter')]);
    await expect(button).toBeDisabled({ timeout: WAIT_MS });
    stored.resolve();
    const name = `XAG/USD ${granularity}`;
    await expect(agentsCard(page).getByRole('checkbox', { name: `${name} ${granularity} agent on`, exact: true })).not.toBeChecked({ timeout: WAIT_MS });
    await cardFocused(page);
    if (await button.count()) throw new Error(`${current}: the button stays beside the agent of ${granularity}`);
    const added = (await agentsOf('XAG/USD')).filter((a) => a.granularity === granularity);
    const got = JSON.stringify(added.map((a) => [a.name, a.runtime, a.enabled, a.strategyName ?? '']));
    if (got !== JSON.stringify([[name, runtime, false, '']])) throw new Error(`${current}: with ${active} the stored agents are ${got}`);
  }
  if (costs.length) throw new Error(`${current}: the page sent ${costs}`);
});

scenario('a refused agent shows the message of the api, and a second try adds one agent', async (page) => {
  const costs = costsOf(page);
  await page.route(BASE + '/api/v1/agents', (route) => route.fulfill({ status: 400, json: { error: 'the agent was refused' } }), { times: 1 });
  // the page offers a timeframe without candles only while it is shown or watched
  await page.route(/\/api\/v1\/instruments\/xag-usd\?/, async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), granularities: ['M1', 'H1'].map((granularity) => ({ granularity, candles: 0, last: null })) } });
  });
  await page.goto(BASE + '/instruments/xag-usd?granularity=M1', { waitUntil: 'load' });
  const button = addAgent(page, 'M1');
  await expect(button).toBeEnabled({ timeout: WAIT_MS });
  await button.click();
  const message = agentsCard(page).getByRole('alert').filter({ hasText: 'the agent was refused' });
  await see(message, 'the agent was refused', 'console.log');
  await expect(button).toBeEnabled({ timeout: WAIT_MS });
  await expect(button).toBeFocused({ timeout: WAIT_MS });
  if ((await agentsOf('XAG/USD')).some((a) => a.granularity === 'M1')) throw new Error(`${current}: a refused agent is stored`);
  // the message belongs to its timeframe
  await page.getByRole('button', { name: 'H1', exact: true }).click();
  await see(addAgent(page, 'H1'), 'Add agent for H1', 'console.log');
  if (await message.count()) throw new Error(`${current}: the message shows at another timeframe`);
  await page.getByRole('button', { name: 'M1', exact: true }).click();
  await button.click();
  await see(agentsCard(page).getByRole('checkbox', { name: 'XAG/USD M1 M1 agent on', exact: true }), 'XAG/USD M1 M1 agent on', 'console.log');
  await cardFocused(page);
  if (await button.count() || await message.count()) throw new Error(`${current}: the button or the message stays`);
  if ((await agentsOf('XAG/USD')).filter((a) => a.granularity === 'M1').length !== 1) throw new Error(`${current}: not one agent is stored`);
  if (costs.length) throw new Error(`${current}: the page sent ${costs}`);
});

scenario('an agent whose answer is lost shows its row and is stored once', async (page) => {
  let posts = 0, readsFail = false;
  await page.route(/\/api\/v1\/instruments\/xag-usd\?/, (route) => (readsFail ? route.abort() : route.continue()));
  // with H4 the read after the first POST fails too, so the button is used a second time
  await page.route(BASE + '/api/v1/agents', async (route) => {
    posts++;
    readsFail = route.request().postDataJSON().granularity === 'H4' && !readsFail;
    await route.fetch();
    await route.abort();
  });
  for (const [granularity, tries] of [['H1', 1], ['H4', 2]]) {
    posts = 0;
    await page.goto(`${BASE}/instruments/xag-usd?granularity=${granularity}`, { waitUntil: 'load' });
    const button = addAgent(page, granularity);
    for (let i = 0; i < tries; i++) {
      await expect(button).toBeEnabled({ timeout: WAIT_MS });
      await button.click();
      if (i + 1 < tries) await see(agentsCard(page).getByRole('alert'), 'the message of the lost answer', 'console.log');
    }
    // less than the time between two polls of the page
    await see(agentsCard(page).getByRole('checkbox', { name: `XAG/USD ${granularity} ${granularity} agent on`, exact: true }), `XAG/USD ${granularity}`, 'console.log', 8000);
    await cardFocused(page);
    if (await button.count() || await agentsCard(page).getByRole('alert').count()) throw new Error(`${current}: the button or the message stays`);
    const stored = (await agentsOf('XAG/USD')).filter((a) => a.granularity === granularity).length;
    if (posts !== tries || stored !== 1) throw new Error(`${current}: ${posts} requests stored ${stored} agents of ${granularity}`);
  }
});

// last: nothing restarts the worker
scenario('worker offline', async (page) => {
  const pidFile = process.env.E2E_WORKER_PID_FILE;
  if (!pidFile) throw new Error(`${current}: E2E_WORKER_PID_FILE is not set`);
  const pid = Number(readFileSync(pidFile, 'utf8').trim());
  // 0, 1 and negative values would signal a process group or init, never the worker
  if (!Number.isInteger(pid) || pid <= 1) throw new Error(`${current}: no worker pid in ${pidFile}`);
  await page.goto(BASE + '/runs', { waitUntil: 'load' });
  // the chip reads 0 before /health loads, so the worker must first be seen online
  await see(page.locator('.chip', { hasText: /^1 worker online$/ }), '1 worker online', 'worker.log');
  process.kill(pid, 'SIGTERM');
  await see(page.locator('.chip', { hasText: /^0 workers online$/ }), '0 workers online', 'worker.log', 30000);
});

try {
  for (const [name, fn] of scenarios) {
    current = name;
    const problems = [];
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: 'en-US' });
    context.on('request', (r) => {
      const u = new URL(r.url());
      if (u.protocol.startsWith('http') && u.hostname !== '127.0.0.1') problems.push(`request outside 127.0.0.1: ${r.method()} ${r.url()}`);
    });
    await context.route(STUBBED, (route) => {
      const req = route.request();
      const key = stubKey(req.method(), new URL(req.url()).pathname.slice('/api/v1'.length));
      if (!(key in fixture)) {
        problems.push(`no fixture for ${key}`);
        return route.fulfill({ status: 501, json: { error: `no fixture for ${key}` } });
      }
      return route.fulfill({ status: 200, json: fixture[key] });
    });
    // without a model the fixed questions stay, and a scenario that needs other ones answers itself
    await context.route(BASE + '/api/v1/chat/suggestions', (route) => route.fulfill({ status: 503, json: { error: 'no suggestions' } }));
    const page = await context.newPage();
    try {
      await fn(page, problems);
    } catch (e) {
      // a raw error (a missing pid file, a stale pid, a Playwright call) gets the scenario and the logs
      problems.push(e.message.startsWith(`${name}:`) ? e.message : `${name}: ${e.message}; read api.log, worker.log and console.log in the failure artifact`);
    }
    if (problems.length) {
      failed++;
      const shot = join(OUT, `workflow_${name.replace(/[^a-z0-9]+/gi, '_')}-desktop-light.png`);
      await page.screenshot({ path: shot, fullPage: true }).catch(() => {});
      appendFileSync(join(OUT, 'failures.jsonl'), JSON.stringify({ scenario: name, path: page.url(), theme: 'light', viewport: 'desktop', width: 1440, problems, screenshot: shot }) + '\n');
      console.log(`FAIL ${name}`);
      for (const p of problems) console.log(`     ${p}`);
    } else {
      console.log(`ok   ${name}`);
    }
    await context.close();
  }
} finally {
  await browser.close();
}
console.log(failed ? `${failed} of ${scenarios.length} workflow scenarios failed; artifacts in ${OUT}` : `all ${scenarios.length} workflow scenarios passed`);
if (failed) process.exitCode = 1;
