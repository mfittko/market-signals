import type { ReactNode } from 'react';
import { alerts } from './texts/alerts.ts';
import { bots } from './texts/bots.ts';
import { desk } from './texts/desk.ts';
import { notFound } from './texts/not-found.ts';
import api from './texts/api.json' with { type: 'json' };

// The Spanish, the German and the French text of each English text. A name in braces stands for a value.
export type Texts = Record<string, readonly [es: string, de: string, fr: string]>;
export const TEXTS = { ...desk, ...notFound, ...alerts, ...bots };
export type Text = keyof typeof TEXTS;

const LANGUAGES = ['es', 'de', 'fr'];

// Runs in the head, so the first frame has the stored language. A constant text, like the script of the theme.
export const LANGUAGE_SCRIPT = `try{const v=localStorage.getItem('ms-language');if(${JSON.stringify(LANGUAGES)}.includes(v))document.documentElement.lang=v}catch{}`;

// Read once, so a change needs a new load of the page. The server and each unknown value have -1, which is English.
const column = typeof document === 'undefined' ? -1 : LANGUAGES.indexOf(document.documentElement.lang);
export const LOCALE = ['es-ES', 'de-DE', 'fr-FR'][column] ?? 'en-US';
const plural = new Intl.PluralRules(LOCALE);

// A sentence with a link: `rich('Read the {link} first.', { link: <Link key="link" …/> })`. React needs the key.
// The part after | tells two roles of one English word apart, and nobody sees it.
export const rich = (text: Text, values: Record<string, ReactNode>): ReactNode[] =>
  ((TEXTS as Texts)[text][column] ?? text.replace(/\|\w+$/, '')).split(/\{(\w+)\}/).map((part, i) => (i % 2 ? values[part] : part));

export const t = (text: Text, values: Record<string, string | number> = {}) => rich(text, values).join('');

// Both texts hold {n}, because the text for one also serves 0 in French.
export const count = (n: number, one: Text, more: Text, values?: Record<string, string | number>) =>
  t(plural.select(n) === 'one' ? one : more, { ...values, n: amount(n, 0) });

const number = (value: number, decimals: number, useGrouping: 'always' | false) =>
  value.toLocaleString(LOCALE, { minimumFractionDigits: decimals, maximumFractionDigits: decimals, useGrouping });
export const amount = (value: number, decimals: number) => number(value, decimals, 'always');
// without a separator for thousands, so that nobody reads 1.234 as a price
export const price = (value: number, decimals: number) => number(value, decimals, false);
type StoredLanguage = 'es' | 'de' | 'fr';
type StoredDirective = { spec: string; verb: 's' | 'd' | 'f'; precision: number };
type StoredPart = string | StoredDirective;
interface StoredFormat { key: string; fixed: number; literals: string[]; tests: (RegExp | null)[]; translations: (StoredPart[] | null)[] }
// The card note whose capture is a "; " joined list of reasons, so each reason is translated on its own.
const CARD_NOTE_LIST = 'The bot will be on, but it opens nothing: %s.';
const SUPPORTED = /^%(?:s|d|[+]?\.(\d+)f)/;
const fixedText = (parts: StoredPart[]) => parts.filter((p): p is string => typeof p === 'string').join('');
const directivesOf = (parts: StoredPart[]) => parts.filter((p): p is StoredDirective => typeof p !== 'string');
function parse(format: string): StoredPart[] | null {
  const parts: StoredPart[] = [];
  let at = 0;
  for (let i = format.indexOf('%'); i >= 0; i = format.indexOf('%', at)) {
    if (i > at) parts.push(format.slice(at, i));
    if (format[i + 1] === '%') { parts.push('%'); at = i + 2; continue; }
    const m = SUPPORTED.exec(format.slice(i));
    if (!m) return null;
    parts.push({ spec: m[0], verb: m[0].endsWith('f') ? 'f' : m[0][1] as 's' | 'd', precision: m[1] ? Number(m[1]) : 0 });
    at = i + m[0].length;
  }
  if (at < format.length) parts.push(format.slice(at));
  return parts;
}
function readTranslation(value: unknown, specs: string): StoredPart[] | null {
  if (typeof value !== 'string' || !value.trim()) return null;
  const parts = parse(value);
  return parts && directivesOf(parts).map((d) => d.spec).join('\0') === specs ? parts : null;
}
function compileCatalogue(): StoredFormat[] {
  const out: StoredFormat[] = [];
  for (const [key, values] of Object.entries(api as Record<string, readonly string[]>)) {
    const parts = parse(key);
    if (!parts) continue;
    const fixed = fixedText(parts);
    if (!/\p{L}{2,}/u.test(fixed)) continue;
    const dirs = directivesOf(parts), specs = dirs.map((d) => d.spec).join('\0');
    const literals = [''];
    for (const p of parts) if (typeof p === 'string') literals[literals.length - 1] += p; else literals.push('');
    const tests = dirs.map((d) => d.verb === 's' ? null : d.verb === 'd' || !d.precision ? /^[+-]?\d+$/ : new RegExp(`^[+-]?\\d+\\.\\d{${d.precision}}$`));
    const translations = Array.isArray(values) && values.length === 3 ? values.map((v) => readTranslation(v, specs)) : [null, null, null];
    out.push({ key, fixed: fixed.length, literals, tests, translations });
  }
  return out;
}
const CATALOGUE = compileCatalogue();
function matchFormat(entry: StoredFormat, text: string): string[] | null {
  const { literals, tests } = entry;
  if (!text.startsWith(literals[0])) return null;
  const values: string[] = [];
  let pos = literals[0].length, from = pos, retry: { i: number; pos: number; from: number } | null = null;
  for (let i = 1; i < literals.length; i++) {
    const lit = literals[i], last = i === literals.length - 1;
    const end = last ? (text.endsWith(lit) ? text.length - lit.length : -1) : text.indexOf(lit, from);
    if (end < from) return null;
    const value = text.slice(pos, end), test = tests[i - 1];
    if (test && !test.test(value)) {
      if (!retry) return null;
      // The nearest text value can hold its next literal, like the name "Trend v2", so it ends at a later one.
      ({ i, pos, from } = retry);
      values.length = --i;
      continue;
    }
    if (!test) retry = { i, pos, from: end + 1 };
    values.push(value);
    pos = from = end + lit.length;
  }
  return pos === text.length ? values : null;
}
function localize(raw: string, lang: StoredLanguage): string {
  const sign = raw[0] === '+' || raw[0] === '-' ? raw[0] : '';
  const [whole, frac] = (sign ? raw.slice(1) : raw).split('.');
  const sep = lang === 'fr' ? '\u202f' : '.';
  let grouped = whole;
  if (whole.length > 3 && !whole.startsWith('0')) {
    grouped = '';
    for (let i = 0; i < whole.length; i++) grouped += (i && (whole.length - i) % 3 === 0 ? sep : '') + whole[i];
  }
  return sign + grouped + (frac === undefined ? '' : ',' + frac);
}
function translateOnce(text: string, lang: StoredLanguage, columnAt: number, depth: number): string {
  let best: StoredFormat | null = null, captures: string[] | null = null;
  for (const entry of CATALOGUE) {
    const found = matchFormat(entry, text);
    if (found && (!best || entry.fixed > best.fixed)) { best = entry; captures = found; }
  }
  if (!best || !captures) return text;
  const entry = best, values = captures, translation = entry.translations[columnAt];
  if (!translation) return text;
  const captured = (value: string) => {
    if (depth < 1) return value;
    const whole = translateOnce(value, lang, columnAt, 0);
    return entry.key === CARD_NOTE_LIST && whole === value
      ? value.split('; ').map((part) => translateOnce(part, lang, columnAt, 0)).join('; ')
      : whole;
  };
  let i = 0, out = '';
  for (const part of translation) {
    if (typeof part === 'string') out += part;
    else if (part.verb === 's') out += captured(values[i++]);
    else out += localize(values[i++], lang);
  }
  return i === values.length ? out : text;
}
export const stored = (text: string): string => column < 0 || text.length > 2000 ? text : translateOnce(text, LANGUAGES[column] as StoredLanguage, column, 1);
