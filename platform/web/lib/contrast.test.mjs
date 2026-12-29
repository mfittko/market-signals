import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { LOOKS } from './theme.ts';

const read = (file) => readFileSync(new URL(`../app/${file}`, import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
const css = read('globals.css'), designCss = read('designs.css');
const chart = readFileSync(new URL('../components/CandleChart.tsx', import.meta.url), 'utf8');

const rulesOf = (text) => [...text.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(([, selector, body]) => ({
  selector: selector.trim(),
  decl: Object.fromEntries(body.split(';').filter((d) => d.includes(':')).map((d) => [d.slice(0, d.indexOf(':')).trim(), d.slice(d.indexOf(':') + 1).trim()])),
}));
const globalRules = rulesOf(css), designRules = rulesOf(designCss);
const rules = [...globalRules, ...designRules];
const root = globalRules.find((r) => r.selector === ':root').decl;
const themesOf = (tokens) => Object.fromEntries(['light', 'dark'].map((mode, i) => [mode, Object.fromEntries(Object.entries(tokens)
  .map(([name, value]) => [name, value.replace(/^light-dark\(([^,]+), ([^)]+)\)$/, (_, ...both) => both[i])]))]));
const THEMES = themesOf(root);
// each design with its rules, which follow the global ones, and with its tokens in place of the global ones
const DESIGNS = [{ name: 'standard', rules: globalRules, themes: THEMES }, ...LOOKS.design.map((name) => {
  const start = `:root[data-design=${name}]`, own = designRules.filter((r) => r.selector.startsWith(start));
  return { name, rules: [...globalRules, ...own], themes: themesOf({ ...root, ...own.find((r) => r.selector === start).decl }) };
})];

test('each rule of designs.css, also inside @media, is limited to one design', () => {
  assert.deepEqual([...new Set(designRules.map((r) => r.selector.match(/^:root\[data-design=(\w+)\]/)?.[1]))], LOOKS.design);
  // without the parts in brackets, a comma separates two selectors, and the second one can miss the design
  const plain = (selector) => { const inner = selector.replace(/\([^()]*\)/g, ''); return inner === selector ? inner : plain(inner); };
  assert.deepEqual(designRules.map((r) => r.selector).filter((s) => plain(s).includes(',')), []);
});

test('a design rule that sets the text colour or the fill also states the other one', () => {
  assert.deepEqual(designRules.filter(({ decl }) => ('color' in decl) !== ('background' in decl)).map((r) => r.selector), []);
  assert.doesNotMatch(designCss, /background-color/); // the scan sees only the short form
});

const HEX = /^#(?:[0-9a-f]{3}|[0-9a-f]{6})$/i;
test('each colour token has a light and a dark value', () => {
  const colours = Object.keys(root).filter((name) => HEX.test(THEMES.light[name]) || HEX.test(THEMES.dark[name]));
  assert.ok(colours.includes('--bg') && colours.includes('--on-accent'), 'the scan does not see the colour tokens');
  assert.deepEqual(colours.filter((name) => THEMES.light[name] === THEMES.dark[name]), []);
});

const resolve = (value, theme) => {
  const v = value.replace(/^var\((--[\w-]+)\)$/, (_, name) => theme[name]);
  assert.match(v, HEX, `cannot read the colour ${value}`);
  return v.length === 4 ? v.replace(/[0-9a-f]/gi, '$&$&') : v;
};
const luminance = (hex) => {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
};
const ratio = (a, b) => {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
};

test('ratio matches the WCAG reference values', () => {
  assert.equal(ratio('#000000', '#ffffff'), 21);
  assert.equal(ratio('#777777', '#ffffff').toFixed(2), '4.48');
});

for (const { name: design, rules, themes } of DESIGNS) test(`${design}: text on every filled rule has a contrast of at least 4.5 in light and dark`, () => {
  const filled = rules.filter(({ decl }) => decl.color && decl.background && !['none', 'transparent'].includes(decl.background) && decl.color !== 'inherit');
  const selectors = filled.map((r) => r.selector);
  for (const s of ['button', 'button.danger', '.seg button[aria-pressed=true]', '.wizard-steps li.on', '.msg.err', '.msg.ok', '.pill', '.chip', '.copilot']) {
    assert.ok(selectors.includes(s), `no filled rule ${s} in globals.css`);
  }
  const low = [];
  for (const [name, theme] of Object.entries(themes)) {
    for (const { selector, decl } of filled) {
      const r = ratio(resolve(decl.color, theme), resolve(decl.background, theme));
      if (r < 4.5) low.push(`${name} ${selector} ${r.toFixed(2)}`);
    }
  }
  assert.deepEqual(low, []);
});

// text without an own fill stands on one of these: the page, a card, a hovered row, and the selected row of the predictions
for (const { name: design, themes } of DESIGNS) test(`${design}: each text token has a contrast of at least 4.5 on each plain surface in light and dark`, () => {
  const low = [];
  for (const [name, theme] of Object.entries(themes)) {
    for (const text of ['--text', '--muted', '--accent', '--good', '--bad', '--warn', '--info']) {
      for (const surface of ['--bg', '--surface', '--surface-2', '--neutral-bg']) {
        const r = ratio(resolve(theme[text], theme), resolve(theme[surface], theme));
        if (r < 4.5) low.push(`${name} ${text} on ${surface} ${r.toFixed(2)}`);
      }
    }
  }
  assert.deepEqual(low, []);
});

for (const { name: design, rules, themes } of DESIGNS) test(`${design}: the border of every field has a contrast of at least 3 to its fill and to the page in light and dark`, () => {
  const fields = rules.filter(({ selector, decl }) => /\b(?:input|select|textarea)\b/.test(selector) && decl.border);
  assert.deepEqual(fields.map((r) => r.selector), ['select', '.chat-form textarea', 'input:not([type=checkbox])', 'textarea']);
  const low = [];
  for (const [name, theme] of Object.entries(themes)) {
    for (const { selector, decl } of fields) {
      for (const against of [decl.background, 'var(--bg)']) {
        const r = ratio(resolve(decl.border.replace('1px solid ', ''), theme), resolve(against, theme));
        if (r < 3) low.push(`${name} ${selector} on ${against} ${r.toFixed(2)}`);
      }
    }
  }
  assert.deepEqual(low, []);
});

for (const { name: design, rules, themes } of DESIGNS) test(`${design}: the mark of a field that the copilot filled in has a contrast of at least 3 to the field, its card and the page in light and dark`, () => {
  const marks = rules.filter(({ selector, decl }) => selector.includes('[data-filled]') && decl.border);
  assert.deepEqual(marks.map((r) => r.selector), ['.page [data-filled]', '.form label:has([type=checkbox][data-filled])']);
  for (const [name, theme] of Object.entries(themes)) {
    for (const { selector, decl } of marks) {
      for (const against of ['--surface', '--bg', ...rules.filter((r) => ['textarea', 'input:not([type=checkbox])'].includes(r.selector)).map((r) => r.decl.background)]) {
        const r = ratio(resolve(decl.border.replace('2px dashed ', ''), theme), resolve(against.replace(/^(--.+)/, 'var($1)'), theme));
        assert.ok(r >= 3, `${name} ${selector} on ${against} ${r.toFixed(2)}`);
      }
    }
  }
});

test('button, wizard, tab and chart price label text uses no literal white', () => {
  const white = /#fff(?:fff)?\b|\bwhite\b/i;
  const literal = rules.filter(({ selector, decl }) => /button|wizard|tabs|seg/.test(selector) && white.test(decl.color ?? '')).map((r) => r.selector);
  assert.deepEqual(literal, []);
  const label = chart.match(/<text[^>]*>\{fmt\(lastPrice\)\}<\/text>/);
  assert.ok(label, 'no last price label in CandleChart.tsx');
  assert.match(label[0], /fill="var\(--on-accent\)"/);
});

const pills = rules.filter(({ selector }) => /\.(?:pill|chip|bot-on|[sc]-[a-z_]+)\b/.test(selector));

test('no pill rule sets an opacity', () => {
  assert.deepEqual(pills.filter(({ decl }) => 'opacity' in decl).map((r) => r.selector), []);
});

const web = new URL('../', import.meta.url);
const sources = Object.fromEntries(['app', 'components'].flatMap((dir) => readdirSync(new URL(dir, web), { recursive: true })
  .filter((f) => f.endsWith('.tsx')).map((f) => [`${dir}/${f}`, readFileSync(new URL(`${dir}/${f}`, web), 'utf8')])));

test('no inline style of a page or component sets an opacity', () => {
  assert.ok('app/page.tsx' in sources && 'components/PredictionPanel.tsx' in sources, 'the scan does not see the pages and components');
  // an SVG attribute is written opacity=, a style property opacity:
  assert.deepEqual(Object.keys(sources).filter((f) => /\bopacity\s*:/.test(sources[f])).sort(), []);
});

test('no text is smaller than 12px in a style sheet, a page or a component', () => {
  // the declarations whose size is not at least 12px, not inherited and not --fs-small; a size in another unit counts as too small
  const small = (text) => [...text.matchAll(/(?:\bfont(?:-size)?|--fs-small)\s*:\s*([^;}]+)/g)]
    .filter(([, value]) => !/^(?:inherit$|var\(--fs-small\))/.test(value) && !(/^(?:min\()?([\d.]+)px/.exec(value)?.[1] >= 12)).map(([found]) => found);
  // the number of an SVG attribute, fontSize="12" or fontSize={12}, and of a style property, fontSize: 12
  const smallInline = (text) => [...text.matchAll(/\bfontSize(?:=["{]|:\s*)([^,"}]+)/g)].filter(([, value]) => !(value >= 12)).map(([found]) => found);
  assert.deepEqual(small('th { font-size: 11px; }'), ['font-size: 11px']);
  assert.deepEqual(smallInline('<text fontSize={11}>'), ['fontSize={11']);
  assert.deepEqual([css, designCss, read('runs/coverage/coverage.module.css')].flatMap(small), []);
  assert.deepEqual(Object.values(sources).flatMap(smallInline), []);
});

test('no design sets the height of a control', () => {
  const height = /(?<!line-)\bheight\s*:/;
  assert.match(css, height); // the pattern sees the heights of globals.css
  assert.doesNotMatch(designCss, height);
});

test('no pill rule runs an animation that changes the opacity', () => {
  const fading = [...css.matchAll(/@keyframes\s+([\w-]+)\s*\{((?:[^{}]*\{[^{}]*\})*)/g)].filter(([, , frames]) => /\bopacity\s*:/.test(frames)).map(([, name]) => name);
  assert.ok(fading.includes('pulse'), 'the scan does not see the fading keyframes of the status dots');
  const faded = pills.filter(({ decl }) => `${decl.animation ?? ''} ${decl['animation-name'] ?? ''}`.split(/[\s,]+/).some((word) => fading.includes(word))).map((r) => r.selector);
  assert.deepEqual(faded, []);
});
