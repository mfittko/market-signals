import { test } from 'node:test';
import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import ts from 'typescript';
import apiJson from './texts/api.json' with { type: 'json' };

const EXAMPLES = {
  'Open run #{run}': ['Abrir la ejecución n.º {run}', 'Lauf Nr. {run} öffnen', 'Ouvrir l’exécution nº {run}'],
  'Read the {link} first.': ['Lee primero las {link}.', 'Zuerst die {link} lesen.', 'Lisez d’abord les {link}.'],
  '{n} trade of {name}': ['{n} operación de {name}', '{n} Trade von {name}', '{n} transaction de {name}'],
  '{n} trades of {name}': ['{n} operaciones de {name}', '{n} Trades von {name}', '{n} transactions de {name}'],
  'Stop|button': ['Detener', 'Anhalten', 'Arrêter'],
};
// each address is a new module, which reads the language of its page once
const all = {};
for (const lang of ['en', 'es', 'de', 'fr', 'it']) {
  globalThis.document = { documentElement: { lang } };
  all[lang] = await import(`./text.ts?${lang}`);
  Object.assign(all[lang].TEXTS, EXAMPLES);
}
delete globalThis.document;

test('t fills in the values in each language, and an unknown language is English', () => {
  for (const [lang, want] of Object.entries({ en: 'Open run #1234', es: 'Abrir la ejecución n.º 1234', de: 'Lauf Nr. 1234 öffnen', fr: 'Ouvrir l’exécution nº 1234', it: 'Open run #1234' })) {
    assert.equal(all[lang].t('Open run #{run}', { run: 1234 }), want);
  }
  assert.equal(all.de.t('Open run #{run}', { run: '$& {run}' }), 'Lauf Nr. $& {run} öffnen');
  assert.equal(all.de.t('Open run #{run}', { run: 0 }), 'Lauf Nr. 0 öffnen');
});

test('t never shows the mark of a word with two roles', () => {
  assert.equal(all.en.t('Stop|button'), 'Stop');
  assert.equal(all.de.t('Stop|button'), 'Anhalten');
});

test('rich keeps the link and puts it where the translation has it', () => {
  const link = { type: 'a' };
  for (const [lang, want] of Object.entries({ en: ['Read the ', link, ' first.'], es: ['Lee primero las ', link, '.'], de: ['Zuerst die ', link, ' lesen.'], fr: ['Lisez d’abord les ', link, '.'] })) {
    const parts = all[lang].rich('Read the {link} first.', { link });
    assert.deepEqual(parts, want);
    assert.equal(parts[1], link);
  }
});

test('count takes the text for one or for more, and only in French 0 is one', () => {
  const texts = (lang) => [0, 1, 2, 1234].map((n) => all[lang].count(n, '{n} trade of {name}', '{n} trades of {name}', { name: 'alpha' }).replace(/\s/g, ' '));
  assert.deepEqual(texts('en'), ['0 trades of alpha', '1 trade of alpha', '2 trades of alpha', '1,234 trades of alpha']);
  assert.deepEqual(texts('es'), ['0 operaciones de alpha', '1 operación de alpha', '2 operaciones de alpha', '1.234 operaciones de alpha']);
  assert.deepEqual(texts('de'), ['0 Trades von alpha', '1 Trade von alpha', '2 Trades von alpha', '1.234 Trades von alpha']);
  assert.deepEqual(texts('fr'), ['0 transaction de alpha', '1 transaction de alpha', '2 transactions de alpha', '1 234 transactions de alpha']);
});

test('an amount has the separators of the language, and a price has none for thousands', () => {
  for (const [lang, ...want] of [['en', '-1,234.56', '0.50', '1.0626', '4079.9'], ['es', '-1.234,56', '0,50', '1,0626', '4079,9'], ['de', '-1.234,56', '0,50', '1,0626', '4079,9'], ['fr', '-1 234,56', '0,50', '1,0626', '4079,9']]) {
    const { amount, price } = all[lang];
    assert.deepEqual([amount(-1234.56, 2), amount(0.5, 2), price(1.0626, 4), price(4079.9, 1)].map((s) => s.replace(/\s/g, ' ')), want);
  }
});

test('the script in the head takes only a language of the app and survives a blocked storage', () => {
  for (const [stored, want] of [['es', 'es'], ['de', 'de'], ['fr', 'fr'], [null, 'en'], ['en', 'en'], ['it', 'en'], ['DE', 'en'], ['de"', 'en'], [undefined, 'en']]) {
    const page = { documentElement: { lang: 'en' } };
    const storage = { getItem: (key) => { if (stored === undefined) throw new Error('blocked'); return key === 'ms-language' ? stored : null; } };
    new Function('localStorage', 'document', all.en.LANGUAGE_SCRIPT)(storage, page);
    assert.equal(page.documentElement.lang, want, `stored ${stored}`);
  }
});

// The check of the catalogue and of the code. `files` holds the source of each file by its path below platform/web, and
// `untranslated` names the files whose texts do not go through t yet.
const CATALOGUE = 'lib/texts/';
// attributes, fields and calls whose texts nobody reads
const CODE = /^(className|style|href|rel|d|viewBox|transform|data-.*|timeZone)$/;
const CODE_CALLS = /^(api|querySelector(All)?|closest|matches|matchMedia|getItem|setItem|(add|remove)EventListener|startsWith|endsWith|includes|split|replace(All)?)$/;
// names that are the same in all languages
const NAMES = /^(Market Signals|Copilot|Desk|Supertrend|EMA|RSI|VWAP|ATR|long|short)$/;
const isText = (s) => /\p{L}\S*\s+\S*\p{L}/u.test(s.replace(/\b(h|min)\b/g, '')) || /^\p{Lu}\p{Ll}[^/_]*$/u.test(s);
const names = (s) => (s.match(/\{\w+\}/g) ?? []).sort().join(' ');

function check(files, untranslated = []) {
  const faults = [], entries = new Map(), used = new Set(), outside = new Set();
  const parse = (file) => ts.createSourceFile(file, files[file], ts.ScriptTarget.Latest, true, file.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const readEntries = (file) => function visit(node) {
    if (!ts.isPropertyAssignment(node)) return ts.forEachChild(node, visit);
    const key = node.name.text, texts = node.initializer.elements?.map((e) => e.text) ?? [], fault = (what) => faults.push(`${file}: "${key}" ${what}`);
    if (entries.has(key)) fault(`is also in ${entries.get(key)}`);
    entries.set(key, file);
    if (texts.length !== 3) fault(`has ${texts.length} of 3 translations`);
    for (const text of texts) if (!text?.trim()) fault('has an empty translation'); else if (names(text) !== names(key)) fault(`has other names in the braces than "${text}"`);
  };
  const readCode = (file) => {
    const speaks = /from '[^']*\/text(\.ts)?'/.test(files[file]); // else `t` and `count` are other functions
    const keys = (node, isCount, hasValues) => {
      if (ts.isStringLiteralLike(node)) {
        used.add(node.text);
        if (!entries.has(node.text)) faults.push(`${file}: "${node.text}" has no translation`);
        if (isCount && !node.text.includes('{n}')) faults.push(`${file}: "${node.text}" has no {n} for count`);
        // count fills in {n} itself
        if (!hasValues && names(isCount ? node.text.replaceAll('{n}', '') : node.text)) faults.push(`${file}: "${node.text}" gets no values`);
      } else if (ts.isConditionalExpression(node)) [node.whenTrue, node.whenFalse].forEach((side) => keys(side, isCount, hasValues));
      else if (ts.isParenthesizedExpression(node)) keys(node.expression, isCount, hasValues);
      else visit(node);
    };
    const text = (s) => {
      const shown = s.replace(/\s+/g, ' ').trim();
      if (NAMES.test(shown)) return;
      outside.add(file);
      if (!untranslated.includes(file)) faults.push(`${file}: "${shown}" does not go through t`);
    };
    const visit = (node) => {
      if (ts.isImportDeclaration(node) || ts.isTypeNode(node) || (ts.isExpressionStatement(node) && ts.isStringLiteral(node.expression))) return;
      if ((ts.isJsxAttribute(node) || ts.isPropertyAssignment(node)) && CODE.test(node.name.getText())) return;
      if (ts.isPropertyAssignment(node)) return visit(node.initializer);
      if (ts.isBinaryExpression(node) && /^[!=]==?$/.test(node.operatorToken.getText())) return [node.left, node.right].forEach((side) => ts.isStringLiteralLike(side) || visit(side));
      if (ts.isCaseClause(node)) return node.statements.forEach(visit);
      if (ts.isCallExpression(node)) {
        const call = (node.expression.name ?? node.expression).text, from = call === 'count' ? 1 : 0, to = call === 'count' ? 3 : 1;
        if (speaks && ts.isIdentifier(node.expression) && ['t', 'rich', 'count'].includes(call)) return node.arguments.forEach((arg, i) => (i >= from && i < to ? keys(arg, call === 'count', node.arguments.length > to) : visit(arg)));
        visit(node.expression);
        // the second argument of replace is a text that a person can see
        return node.arguments.forEach((arg, i) => (CODE_CALLS.test(call) && !(i && call.startsWith('replace')) && ts.isStringLiteralLike(arg)) || visit(arg));
      }
      if (ts.isJsxText(node)) { if (/\p{L}/u.test(node.text.replace(/&\w+;/g, ''))) text(node.text); return; }
      if (ts.isStringLiteralLike(node)) { if (isText(node.text)) text(node.text); return; }
      if (ts.isTemplateExpression(node)) {
        const whole = [node.head, ...node.templateSpans.map((span) => span.literal)].map((part) => part.text).join(' … ');
        if (isText(whole)) text(whole);
      }
      ts.forEachChild(node, visit);
    };
    visit(parse(file));
  };
  for (const file of Object.keys(files)) if (file.startsWith(CATALOGUE)) readEntries(file)(parse(file));
  for (const file of Object.keys(files)) if (!file.startsWith(CATALOGUE)) readCode(file);
  for (const [key, file] of entries) if (!used.has(key)) faults.push(`${file}: "${key}" is not used`);
  for (const file of untranslated) if (!outside.has(file)) faults.push(`${file}: has no text outside t, so take it off the list`);
  return faults;
}

const IMPORT = `import { t, rich, count } from '@/lib/text';`;

test('the check names the text and the file of each kind of fault', () => {
  const entry = (key, ...texts) => `export const a = { ${JSON.stringify(key)}: ${JSON.stringify(texts)} } satisfies Texts;`;
  const good = entry('Log in', 'Iniciar sesión', 'Anmelden', 'Se connecter'), code = `${IMPORT}t('Log in');`;
  for (const [files, want] of [
    [{ 'lib/texts/a.ts': good, 'a.tsx': code }, []],
    [{ 'a.tsx': code }, ['a.tsx: "Log in" has no translation']],
    [{ 'lib/texts/a.ts': entry('Log in', 'Iniciar sesión', 'Anmelden'), 'a.tsx': code }, ['lib/texts/a.ts: "Log in" has 2 of 3 translations']],
    [{ 'lib/texts/a.ts': entry('Log in', 'Iniciar sesión', ' ', 'Se connecter'), 'a.tsx': code }, ['lib/texts/a.ts: "Log in" has an empty translation']],
    [{ 'lib/texts/a.ts': good }, ['lib/texts/a.ts: "Log in" is not used']],
    [{ 'lib/texts/a.ts': good, 'lib/texts/b.ts': good, 'a.tsx': code }, ['lib/texts/b.ts: "Log in" is also in lib/texts/a.ts']],
    [{ 'lib/texts/a.ts': entry('Run {run}', '{run}', '{id}', '{run}'), 'a.tsx': `${IMPORT}t('Run {run}', { run })` }, ['lib/texts/a.ts: "Run {run}" has other names in the braces than "{id}"']],
    [{ 'lib/texts/a.ts': good, 'a.tsx': `${IMPORT}t(('Log in'))` }, []],
    [{ 'lib/texts/a.ts': good, 'a.tsx': `${IMPORT}count(n, 'Log in', 'Log in')` }, Array(2).fill('a.tsx: "Log in" has no {n} for count')],
    [{ 'lib/texts/a.ts': entry('Run {run}', '{run}', '{run}', '{run}'), 'a.tsx': `${IMPORT}t('Run {run}'); rich('Run {run}')` }, Array(2).fill('a.tsx: "Run {run}" gets no values')],
    [{ 'lib/texts/a.ts': entry('{n} of {name}', '{n} {name}', '{n} {name}', '{n} {name}'), 'a.tsx': `${IMPORT}count(n, '{n} of {name}', '{n} of {name}')` }, Array(2).fill('a.tsx: "{n} of {name}" gets no values')],
    [{ 'lib/texts/a.ts': entry('{n} of {name}', '{n} {name}', '{n} {name}', '{n} {name}'), 'a.tsx': `${IMPORT}count(n, '{n} of {name}', '{n} of {name}', { name })` }, []],
    [{ 'lib/texts/a.ts': entry('{n} run', '{n}', '{n}', '{n}'), 'a.tsx': `${IMPORT}count(n, '{n} run', '{n} run')` }, []],
  ]) assert.deepEqual(check(files), want);
});

test('the check finds a text outside t in each form, and no text in code', () => {
  for (const [code, want] of [
    ['<p>closed</p>', 'closed'], ['<p title="Live price" />', 'Live price'], ['<p>{on ? "Open" : "x"}</p>', 'Open'], ['`${n} open runs`', '… open runs'], ['`${n} is ${state}`', undefined],
    ['say("no price")', 'no price'], ['total.count("no price")', 'no price'], ['const row = { label: "Entry" }', 'Entry'], ['t("Log in", { name: <b>Bot</b> })', 'Bot'],
    ['"use client"; import a from "./Some file"; type A = "Two words";', undefined], ['kind === "Two words"', undefined], ['switch (a) { case "Two words": }', undefined],
    ['<p className="page beside">{t("Log in")}</p>', undefined], ['el.closest("div p")', undefined], ['`${h} h ${m} min`', undefined], ['<p>{a}&nbsp;·</p>', undefined], ['["ALP/", "WTICO/USD", "M5", "open"]', undefined],
    ['s.replace("a b", "wide spread")', 'wide spread'], ['<p title="Market Signals">long</p>', undefined],
  ]) {
    const faults = check({ 'lib/texts/a.ts': 'export const a = { "Log in": ["a", "b", "c"], "{n} run": ["{n}", "{n}", "{n}"] };', 'a.tsx': IMPORT + code, 'b.tsx': `${IMPORT}t("Log in"); count(n, "{n} run", on ? "{n} run" : "{n} run")` });
    assert.deepEqual(faults, want ? [`a.tsx: "${want}" does not go through t`] : [], code);
  }
  assert.deepEqual(check({ 'a.tsx': '<p>closed</p>' }, ['a.tsx']), []);
  assert.deepEqual(check({ 'a.tsx': '<p />' }, ['a.tsx', 'gone.tsx']), ['a.tsx: has no text outside t, so take it off the list', 'gone.tsx: has no text outside t, so take it off the list']);
});

// a file leaves this list when all its texts go through t
const UNTRANSLATED = `
  app/alerts/page.tsx app/bots/page.tsx app/evaluation/page.tsx app/instruments/[slug]/InstrumentPage.tsx app/page.tsx app/portfolio/alpaca/page.tsx
  app/portfolio/page.tsx app/positions/[id]/PositionPage.tsx app/runs/[id]/RunPage.tsx app/runs/coverage/page.tsx app/runs/page.tsx
  app/settings/page.tsx app/strategies/page.tsx
  components/ActionCard.tsx components/AgentList.tsx components/AgentsPanel.tsx components/AlertRules.tsx components/AlpacaKey.tsx
  components/AlpacaPrices.tsx components/AutoGrill.tsx components/CandleChart.tsx components/ChatPanel.tsx components/Copilot.tsx
  components/DeskSplit.tsx components/EquityChart.tsx components/GoBots.tsx components/GrillPanel.tsx components/InstrumentSearch.tsx components/LoginPage.tsx components/MainNav.tsx components/Microphone.tsx
  components/MiniCandles.tsx components/MoreSettings.tsx components/OandaPrices.tsx components/PredictionPanel.tsx components/RuleDraft.tsx
  components/SettingsTabs.tsx components/ShadowPositions.tsx components/StrategyWizard.tsx components/Voice.tsx components/Watches.tsx components/ui.tsx
  lib/alerts.ts lib/api.ts lib/bots.tsx lib/chat-stream.ts lib/contract.ts lib/copilot-fill.ts lib/copilot-pages.ts lib/desk-order.ts lib/governed-by.ts
  lib/health-text.ts lib/live-price.ts lib/llm-patch.ts lib/rule-text.ts lib/settings.ts lib/signal-class.ts lib/strategy-conflict.ts`.trim().split(/\s+/);
// a page for developers, the title of the document, prompts for a model, and the two scripts in the head
const EXCEPTIONS = ['app/catalogue/page.tsx', 'app/layout.tsx', 'lib/strategy-prompt.ts', 'lib/text.ts', 'lib/theme.ts'];

test('each text of the console has its translations, except in the files that are not translated yet', () => {
  const root = new URL('..', import.meta.url);
  const files = Object.fromEntries(globSync('{app,components,lib}/**/*.{ts,tsx}', { cwd: root }).sort().map((file) => [file, readFileSync(new URL(file, root), 'utf8')]));
  assert.deepEqual(check(files, [...UNTRANSLATED, ...EXCEPTIONS]), []);
});

// The catalogue of the texts of the api is Go fmt input; these helpers build Go-style fills and expected texts.
function formatParts(format) {
  const parts = [];
  let last = 0;
  for (let i = format.indexOf('%'); i >= 0;) {
    if (format[i + 1] === '%') {
      parts.push({ literal: format.slice(last, i), spec: '%%', verb: '%' });
      last = i + 2;
    } else {
      const m = /^%(?:s|d|[+]?\.(\d+)f)/.exec(format.slice(i));
      if (!m) return null;
      parts.push({ literal: format.slice(last, i), spec: m[0], verb: m[0].endsWith('f') ? 'f' : m[0][1] });
      last = i + m[0].length;
    }
    i = format.indexOf('%', last);
  }
  parts.push({ literal: format.slice(last) });
  return parts;
}

function specsOf(format) {
  return formatParts(format).filter((part) => part.spec).map((part) => part.spec);
}

function fixedOf(format) {
  return formatParts(format).map((part) => part.literal + (part.spec === '%%' ? '%' : '')).join('');
}

function isEligible(format) {
  return /\p{L}{2,}/u.test(fixedOf(format));
}

function localizeForTest(raw, lang) {
  const sign = '+-'.includes(raw[0]) ? raw[0] : '';
  const [whole, frac] = (sign ? raw.slice(1) : raw).split('.');
  let intPart = whole;
  if (intPart.length > 3 && !intPart.startsWith('0')) {
    const sep = lang === 'fr' ? '\u202f' : '.';
    const first = intPart.length % 3 || 3;
    let grouped = intPart.slice(0, first);
    for (let i = first; i < intPart.length; i += 3) grouped += sep + intPart.slice(i, i + 3);
    intPart = grouped;
  }
  return sign + intPart + (frac === undefined ? '' : ',' + frac);
}

function fillFormat(format, lang) {
  const parts = formatParts(format);
  assert.ok(parts, `unsupported form in ${format}`);
  let out = '', n = 0;
  for (const part of parts) {
    out += part.literal;
    if (!part.spec) continue;
    if (part.spec === '%%') { out += '%'; continue; }
    const verb = part.verb;
    let raw;
    if (verb === 's') {
      raw = `value${++n}`;
    } else if (verb === 'd') {
      raw = String(1234 + n++);
    } else {
      const prec = Number(part.spec.match(/\.(\d+)/)[1]);
      raw = (12.3 + 0.1 * n++).toFixed(prec);
      if (part.spec.includes('+')) raw = '+' + raw;
    }
    out += lang && verb !== 's' ? localizeForTest(raw, lang) : raw;
  }
  return out;
}

const hasAdjacent = (format) => {
  const parts = formatParts(format);
  return parts.some((part, i) => part.spec && part.spec !== '%%' && !part.literal && parts[i - 1]?.spec && parts[i - 1].spec !== '%%');
};

test('every api.json entry uses only supported forms', () => {
  for (const [key, translations] of Object.entries(apiJson)) {
    for (const text of [key, ...translations]) assert.ok(formatParts(text), `unsupported form in ${text}`);
  }
});

test('stored uses each eligible api format in all languages and leaves the excluded keys alone', () => {
  const api = JSON.parse(readFileSync(new URL('./texts/api.json', import.meta.url), 'utf8'));
  const excluded = Object.keys(api).filter((key) => !isEligible(key)).sort();
  assert.ok(excluded.includes('%s %s @ %s: %s'));
  if ('%.2f' in api) assert.ok(excluded.includes('%.2f'));
  assert.equal(excluded.length, 1 + ('%.2f' in api ? 1 : 0));
  for (const key of excluded) {
    const input = fillFormat(key, null);
    for (const lang of ['es', 'de', 'fr']) assert.equal(all[lang].stored(input), input, `${lang} ${key}`);
  }
  for (const [key, translations] of Object.entries(api)) {
    if (!isEligible(key)) continue;
    const input = fillFormat(key, null);
    assert.ok(input.length <= 2000, key);
    assert.deepEqual(specsOf(translations[1]), specsOf(key), key);
    for (const [lang, col] of [['es', 0], ['de', 1], ['fr', 2]]) {
      assert.equal(all[lang].stored(input), fillFormat(translations[col], lang), `${lang} ${key}`);
    }
  }
});

test('stored gives all of two adjacent directives to the second for each entry', () => {
  const adjacent = Object.keys(apiJson).filter((key) => isEligible(key) && hasAdjacent(key));
  assert.ok(adjacent.includes('%s %s %s @ %s — flip %s, win rate %s%%%s%s'));
  for (const key of adjacent) {
    for (const text of [key, ...apiJson[key]]) assert.ok(hasAdjacent(text), text);
    const input = fillFormat(key, null);
    for (const [lang, col] of [['es', 0], ['de', 1], ['fr', 2]]) {
      assert.equal(all[lang].stored(input), fillFormat(apiJson[key][col], lang), `${lang} ${key}`);
    }
  }
  assert.equal(all.de.stored('BTC USD BUY @ 1 — flip 2, win rate 3%tail with spaces 4'), 'BTC USD KAUF @ 1 — Flip 2, Trefferquote 3%tail with spaces 4');
});

test('stored translates a one-word entry alone and inside a format', () => {
  assert.equal(all.de.stored('keep'), 'behalten');
  assert.equal(all.de.stored('high'), 'Hoch');
  assert.equal(all.de.stored('bull regime'), 'bullisches Regime');
  assert.equal(all.de.stored('20-bar high on 2.1x volume'), '20-Balken-Hoch bei 2,1x Volumen');
});

test('stored finds the version after a strategy name that holds the letter v', () => {
  assert.equal(all.de.stored('\nTrend v2 v3: keep, now watch'), '\nTrend v2 v3: behalten, jetzt beobachten');
  assert.equal(all.de.stored('\nGold volatility v3: keep, now watch'), '\nGold volatility v3: behalten, jetzt beobachten');
});

test('stored prefers the format with the most fixed literal text and translates its capture once more', () => {
  const input = 'pullback held the supertrend line 123 reversal';
  assert.equal(all.de.stored(input), 'Rückzug hielt die Supertrend-Linie 123-Wende');
  assert.equal(all.es.stored(input), 'el retroceso mantuvo la línea de supertrend giro a la 123');
  assert.equal(all.fr.stored(input), 'le repli a tenu la ligne supertrend retournement à la 123');
  assert.notEqual(all.de.stored(input), '123-Wende');
});

test('stored leaves an unknown text, names and model-like texts unchanged', () => {
  for (const lang of ['es', 'de', 'fr']) {
    for (const text of ['The model says buy now', 'NVDA', 'Open run #1234', 'some unknown format %s', 'too early for a signal', '']) {
      assert.equal(all[lang].stored(text), text, `${lang} ${text}`);
    }
  }
});

test('stored translates a 2000 character text and leaves a 2001 character text unchanged', () => {
  const prefix = 'invalidation ';
  const value2000 = 'x'.repeat(2000 - prefix.length);
  assert.equal(all.de.stored(prefix + value2000), 'Invalidierung ' + value2000);
  const value2001 = 'x'.repeat(2001 - prefix.length);
  assert.equal(all.de.stored(prefix + value2001), prefix + value2001);
});

test('stored localizes numeric verbs but not text values or the point of a number text', () => {
  assert.equal(all.de.stored('bot halted — equity 12.30, all positions closed'), 'Bot angehalten — Kapital 12,30, alle Positionen geschlossen');
  assert.equal(all.de.stored('invalidation 12.30'), 'Invalidierung 12.30');
  assert.equal(all.de.stored('BTCUSD H1 alert rule 12.30 fired at close 12.30'), 'BTCUSD H1 alert rule 12.30 fired at close 12.30');
  assert.equal(all.de.stored('bot halted — equity 12.3, all positions closed'), 'bot halted — equity 12.3, all positions closed');
  assert.equal(all.de.stored('BTCUSD H1 alert rule 1234 fired at close 12.30'), 'BTCUSD H1 Alarmregel 1.234 wurde beim Schluss 12.30 ausgelöst');
  assert.equal(all.es.stored('BTCUSD H1 alert rule 123456 fired at close 12.30'), 'BTCUSD H1 la regla de alerta 123.456 se activó al cierre 12.30');
  assert.equal(all.fr.stored('BTCUSD H1 alert rule 1234 fired at close 12.30'), `BTCUSD H1 la règle d'alerte 1\u202f234 s'est déclenchée à la clôture 12.30`);
  assert.equal(
    all.de.stored('BTCUSD swing closed: win\nTrading days held: 5\nResult: +2.00% before costs, -1.50% after costs'),
    'BTCUSD Swing geschlossen: win\nHalterdauer in Handelstagen: 5\nErgebnis: +2,00% vor Kosten, -1,50% nach Kosten',
  );
});

test('stored inserts a captured text literally when it has no entry', () => {
  for (const value of ['', 'a b', 'line1\nline2', '%s', '{name}', '$&', '<b>tag</b>', '%d', 'a.*+?^${}()|[]\\']) {
    assert.equal(all.de.stored('invalidation ' + value), 'Invalidierung ' + value, JSON.stringify(value));
  }
});

test('stored translates a captured composed text and each reason of the card note list once more', async () => {
  const added = {
    'The alert filter gets no usable answer. %s': ['El filtro de alertas no recibe una respuesta utilizable. %s', 'Der Alert-Filter erhält keine verwertbare Antwort. %s', 'Le filtre d’alerte ne reçoit aucune réponse exploitable. %s'],
    'Both providers failed. The second one: %s': ['Fallaron ambos proveedores. El segundo: %s', 'Beide Anbieter sind ausgefallen. Der zweite: %s', 'Les deux fournisseurs ont échoué. Le second : %s'],
    'The bot will be on, but it opens nothing: %s.': ['El bot estará activo, pero no abre nada: %s.', 'Der Bot ist an, öffnet aber nichts: %s.', 'Le bot sera actif, mais n’ouvre rien : %s.'],
    'paid decisions are off': ['las decisiones pagadas están desactivadas', 'bezahlte Entscheidungen sind aus', 'les décisions payantes sont désactivées'],
    'the rule stays off': ['la regla sigue desactivada', 'die Regel bleibt aus', 'la règle reste désactivée'],
    'portfolio is halted; only hold is allowed': ['la cartera está detenida; solo se permite mantener', 'Das Portfolio ist angehalten; nur Halten ist erlaubt', 'le portefeuille est arrêté; seule la conservation est permise'],
  };
  Object.assign(apiJson, added);
  try {
    globalThis.document = { documentElement: { lang: 'de' } };
    const fresh = await import('./text.ts?composed');
    assert.equal(
      fresh.stored('The alert filter gets no usable answer. Both providers failed. The second one: timeout'),
      'Der Alert-Filter erhält keine verwertbare Antwort. Beide Anbieter sind ausgefallen. Der zweite: timeout',
    );
    assert.equal(
      fresh.stored('The bot will be on, but it opens nothing: paid decisions are off; the rule stays off.'),
      'Der Bot ist an, öffnet aber nichts: bezahlte Entscheidungen sind aus; die Regel bleibt aus.',
    );
    assert.equal(
      fresh.stored('The bot will be on, but it opens nothing: portfolio is halted; only hold is allowed.'),
      'Der Bot ist an, öffnet aber nichts: Das Portfolio ist angehalten; nur Halten ist erlaubt.',
    );
  } finally {
    for (const key of Object.keys(added)) delete apiJson[key];
    delete globalThis.document;
  }
});

test('stored returns the text unchanged in English and in an unknown language', () => {
  const samples = ['invalidation 1234', 'bot halted — equity 12.30, all positions closed', 'too early', 'pullback held the supertrend line 123 reversal', '%.2f', 'UP'];
  for (const text of samples) {
    assert.equal(all.en.stored(text), text, text);
    assert.equal(all.it.stored(text), text, text);
  }
});

test('stored rejects unsupported formats and invalid translations, and falls back to the input', async () => {
  const added = {
    'control %s': ['vale %s', 'gut %s', 'bien %s'],
    'star %*d': ['estrella %d', 'Stern %d', 'étoile %d'],
    'indexed %[1]s': ['indexado %s', 'indiziert %s', 'indexé %s'],
    'trailing %': ['final %', 'Ende %', 'fin %'],
    'width %5s': ['ancho %s', 'Breite %s', 'largeur %s'],
    'padded %02.2f': ['relleno %.2f', 'Polsterung %.2f', 'remplissage %.2f'],
    'plus int %+d': ['más %d', 'plus %d', 'plus %d'],
    'rate %.2e': ['tasa %.2e', 'Satz %.2e', 'taux %.2e'],
    'ratio %g': ['ratio %g', 'Verhältnis %g', 'ratio %g'],
    'upper %.2F': ['alto %.2F', 'hoch %.2F', 'haut %.2F'],
    'broken translation %s': ['roto %d', 'kaputt %d', 'cassé %d'],
    'empty translation %s': ['uno %s', '   ', 'un %s'],
    'wrong count %s': ['mal %s %s', 'falsch %s %s', 'mal %s %s'],
    'portfolio is halted; only hold is allowed': ['la cartera está detenida; solo se permite mantener', 'Das Portfolio ist angehalten; nur Halten ist erlaubt', 'le portefeuille est arrêté; seule la conservation est permise'],
  };
  Object.assign(apiJson, added);
  try {
    globalThis.document = { documentElement: { lang: 'de' } };
    const fresh = await import(`./text.ts?fault-${Date.now()}`);
    assert.equal(fresh.stored('control x'), 'gut x');
    assert.equal(fresh.stored('star 7'), 'star 7');
    assert.equal(fresh.stored('indexed x'), 'indexed x');
    assert.equal(fresh.stored('trailing %'), 'trailing %');
    assert.equal(fresh.stored('width x'), 'width x');
    assert.equal(fresh.stored('padded 12.30'), 'padded 12.30');
    assert.equal(fresh.stored('plus int 7'), 'plus int 7');
    assert.equal(fresh.stored('rate 1.23e+03'), 'rate 1.23e+03');
    assert.equal(fresh.stored('ratio 12.30'), 'ratio 12.30');
    assert.equal(fresh.stored('upper 12.30'), 'upper 12.30');
    assert.equal(fresh.stored('broken translation x'), 'broken translation x');
    assert.equal(fresh.stored('empty translation x'), 'empty translation x');
    assert.equal(fresh.stored('wrong count x'), 'wrong count x');
    assert.equal(fresh.stored('portfolio is halted; only hold is allowed'), 'Das Portfolio ist angehalten; nur Halten ist erlaubt');
  } finally {
    for (const key of Object.keys(added)) delete apiJson[key];
    delete globalThis.document;
  }
});

test('stored leaves a long hostile text unchanged', () => {
  const head = 'BTC swing setup: LONG\nEntry: open of the next daily bar, ';
  const tail = '\nExit: first close above the 5-day average, else the close of the 10th bar\nCatastrophe stop: nope points below the entry';
  const hostile = head + 'x'.repeat(2000 - head.length - tail.length) + tail;
  assert.equal(hostile.length, 2000);
  assert.equal(all.de.stored(hostile), hostile);
});
