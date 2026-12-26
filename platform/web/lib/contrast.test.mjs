import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

const css = readFileSync(new URL('../app/globals.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
const chart = readFileSync(new URL('../components/CandleChart.tsx', import.meta.url), 'utf8');

const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(([, selector, body]) => ({
  selector: selector.trim(),
  decl: Object.fromEntries(body.split(';').filter((d) => d.includes(':')).map((d) => [d.slice(0, d.indexOf(':')).trim(), d.slice(d.indexOf(':') + 1).trim()])),
}));
const root = rules.find((r) => r.selector === ':root').decl;
const values = (i) => Object.fromEntries(Object.entries(root).map(([name, value]) => [name, value.replace(/^light-dark\(([^,]+), ([^)]+)\)$/, (_, ...both) => both[i])]));
const THEMES = { light: values(0), dark: values(1) };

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

test('text on every filled rule has a contrast of at least 4.5 in light and dark', () => {
  const filled = rules.filter(({ decl }) => decl.color && decl.background && !['none', 'transparent'].includes(decl.background) && decl.color !== 'inherit');
  const selectors = filled.map((r) => r.selector);
  for (const s of ['button', 'button.danger', '.seg button[aria-pressed=true]', '.wizard-steps li.on', '.msg.err', '.msg.ok', '.pill', '.chip']) {
    assert.ok(selectors.includes(s), `no filled rule ${s} in globals.css`);
  }
  const low = [];
  for (const [name, theme] of Object.entries(THEMES)) {
    for (const { selector, decl } of filled) {
      const r = ratio(resolve(decl.color, theme), resolve(decl.background, theme));
      if (r < 4.5) low.push(`${name} ${selector} ${r.toFixed(2)}`);
    }
  }
  assert.deepEqual(low, []);
});

test('the border of every field has a contrast of at least 3 to its fill and to the page in light and dark', () => {
  const fields = rules.filter(({ selector, decl }) => /\b(?:input|select|textarea)\b/.test(selector) && decl.border);
  assert.deepEqual(fields.map((r) => r.selector), ['select', '.chat-form textarea', 'input:not([type=checkbox])', 'textarea']);
  const low = [];
  for (const [name, theme] of Object.entries(THEMES)) {
    for (const { selector, decl } of fields) {
      for (const against of [decl.background, 'var(--bg)']) {
        const r = ratio(resolve(decl.border.replace('1px solid ', ''), theme), resolve(against, theme));
        if (r < 3) low.push(`${name} ${selector} on ${against} ${r.toFixed(2)}`);
      }
    }
  }
  assert.deepEqual(low, []);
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

test('no inline style of a page or component sets an opacity', () => {
  const root = new URL('../', import.meta.url);
  const files = ['app', 'components'].flatMap((dir) => readdirSync(new URL(dir, root), { recursive: true }).filter((f) => f.endsWith('.tsx')).map((f) => `${dir}/${f}`));
  assert.ok(files.includes('app/page.tsx') && files.includes('components/PredictionPanel.tsx'), 'the scan does not see the pages and components');
  // an SVG attribute is written opacity=, a style property opacity:
  assert.deepEqual(files.filter((f) => /\bopacity\s*:/.test(readFileSync(new URL(f, root), 'utf8'))).sort(), []);
});

test('no pill rule runs an animation that changes the opacity', () => {
  const fading = [...css.matchAll(/@keyframes\s+([\w-]+)\s*\{((?:[^{}]*\{[^{}]*\})*)/g)].filter(([, , frames]) => /\bopacity\s*:/.test(frames)).map(([, name]) => name);
  assert.ok(fading.includes('pulse'), 'the scan does not see the fading keyframes of the status dots');
  const faded = pills.filter(({ decl }) => `${decl.animation ?? ''} ${decl['animation-name'] ?? ''}`.split(/[\s,]+/).some((word) => fading.includes(word))).map((r) => r.selector);
  assert.deepEqual(faded, []);
});
