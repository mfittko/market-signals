import type { ReactNode } from 'react';
import { alerts } from './texts/alerts.ts';
import { desk } from './texts/desk.ts';
import { notFound } from './texts/not-found.ts';
import api from './texts/api.json' with { type: 'json' };

// The Spanish, the German and the French text of each English text. A name in braces stands for a value.
export type Texts = Record<string, readonly [es: string, de: string, fr: string]>;
export const TEXTS = { ...desk, ...notFound, ...alerts };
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

interface FormatToken {
  spec: string;
  verb: string;
  literal: boolean;
  flags: string;
  precision?: number;
}

type RawPiece = { text: string } | { token: FormatToken };
type MatchPiece = { kind: 'lit'; text: string } | { kind: 'text' } | { kind: 'num'; verb: string; flags: string; precision?: number };
type Capture = { kind: 'text' | 'num'; value: string };

interface CompiledFormat {
  pieces: MatchPiece[];
  translations: (MatchPiece[] | null)[];
  fixed: number;
  minLength: number;
  prefix: string | null;
  suffix: string | null;
}

const NUMERIC_VERBS = 'dfFeEgG';
const isAsciiLetter = (c: string) => (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z');
const isDigit = (c: string) => c >= '0' && c <= '9';

// Go fmt formats only; star widths, explicit argument indexes and unknown verbs fall back to the input.
function parseFormat(format: string): RawPiece[] | null {
  const pieces: RawPiece[] = [];
  let i = 0;
  while (i < format.length) {
    const j = format.indexOf('%', i);
    if (j < 0) {
      pieces.push({ text: format.slice(i) });
      break;
    }
    if (j > i) pieces.push({ text: format.slice(i, j) });
    if (j + 1 >= format.length) return null;
    if (format[j + 1] === '%') {
      pieces.push({ token: { spec: '%%', verb: '%', literal: true, flags: '' } });
      i = j + 2;
      continue;
    }
    let k = j + 1;
    const flagStart = k;
    while (k < format.length && '+- #0'.includes(format[k])) k++;
    const flags = format.slice(flagStart, k);
    while (k < format.length && isDigit(format[k])) k++;
    if (k < format.length && format[k] === '*') return null;
    let precision: number | undefined;
    if (k < format.length && format[k] === '.') {
      k++;
      const precisionStart = k;
      while (k < format.length && isDigit(format[k])) k++;
      if (k < format.length && format[k] === '*') return null;
      precision = k > precisionStart ? Number(format.slice(precisionStart, k)) : 0;
    }
    if (k >= format.length || format[k] === '[') return null;
    const verb = format[k];
    if (!isAsciiLetter(verb)) return null;
    if (verb !== 's' && !NUMERIC_VERBS.includes(verb)) return null;
    const spec = format.slice(j, k + 1);
    pieces.push({ token: { spec, verb, literal: false, flags, precision } });
    i = k + 1;
  }
  return pieces;
}

const specsOf = (pieces: RawPiece[]) => pieces.flatMap((piece) => ('token' in piece ? [piece.token.spec] : []));

const fixedTextOf = (pieces: RawPiece[]) =>
  pieces.map((piece) => ('text' in piece ? piece.text : piece.token.literal ? '%' : '')).join('');

// A bare word or a format without fixed words could match a name or a text of a model too easily.
function isEligible(raw: RawPiece[]): boolean {
  const fixed = fixedTextOf(raw);
  return /\p{L}{2,}/u.test(fixed) && /[^\p{L}]/u.test(fixed);
}

function toMatchPieces(raw: RawPiece[]): MatchPiece[] {
  const out: MatchPiece[] = [];
  let literal = '';
  const flush = () => {
    if (literal) {
      out.push({ kind: 'lit', text: literal });
      literal = '';
    }
  };
  for (const piece of raw) {
    if ('text' in piece) {
      literal += piece.text;
      continue;
    }
    if (piece.token.literal) {
      literal += '%';
      continue;
    }
    flush();
    if (piece.token.verb === 's') out.push({ kind: 'text' });
    else out.push({ kind: 'num', verb: piece.token.verb, flags: piece.token.flags, precision: piece.token.precision });
  }
  flush();
  return out;
}

function compileCatalogue(): CompiledFormat[] {
  const compiled: CompiledFormat[] = [];
  for (const [key, values] of Object.entries(api as Record<string, readonly string[]>)) {
    const keyPieces = parseFormat(key);
    if (!keyPieces || !isEligible(keyPieces)) continue;
    const keySpecs = specsOf(keyPieces);
    const translations = Array.isArray(values) && values.length === 3
      ? values.map((value): MatchPiece[] | null => {
          if (typeof value !== 'string' || value.trim() === '') return null;
          const pieces = parseFormat(value);
          if (!pieces) return null;
          const specs = specsOf(pieces);
          if (specs.length !== keySpecs.length || specs.some((spec, i) => spec !== keySpecs[i])) return null;
          return toMatchPieces(pieces);
        })
      : [null, null, null];
    const pieces = toMatchPieces(keyPieces);
    let minLength = 0;
    for (const piece of pieces) minLength += piece.kind === 'lit' ? piece.text.length : piece.kind === 'num' ? 1 : 0;
    const first = pieces[0];
    const last = pieces[pieces.length - 1];
    compiled.push({
      pieces,
      translations,
      fixed: fixedTextOf(keyPieces).length,
      minLength,
      prefix: first?.kind === 'lit' ? first.text : null,
      suffix: last?.kind === 'lit' ? last.text : null,
    });
  }
  return compiled;
}

const CATALOGUE = compileCatalogue();
const storedCache = new Map<string, string>();

function digitRunEnds(text: string): Int32Array {
  const ends = new Int32Array(text.length + 1);
  ends[text.length] = text.length;
  for (let i = text.length - 1; i >= 0; i--) ends[i] = isDigit(text[i]) ? ends[i + 1] : i;
  return ends;
}

function numberEnd(text: string, start: number, piece: { verb: string; flags: string; precision?: number }, digitEnds: Int32Array): number {
  const n = text.length;
  let p = start;
  if (p < n && (text[p] === '+' || text[p] === '-')) p++;
  else if (p < n && piece.flags.includes(' ') && text[p] === ' ') p++;
  if (p >= n || !isDigit(text[p])) return -1;
  const intEnd = digitEnds[p];
  const verb = piece.verb;
  if (verb === 'd') return intEnd;
  if (verb === 'f' || verb === 'F') {
    const precision = piece.precision ?? 6;
    if (text[intEnd] !== '.') return precision === 0 ? intEnd : -1;
    if (precision === 0) return -1;
    const fracStart = intEnd + 1;
    if (fracStart >= n || !isDigit(text[fracStart])) return -1;
    const fracEnd = digitEnds[fracStart];
    return fracEnd - fracStart === precision ? fracEnd : -1;
  }
  if (verb === 'e' || verb === 'E') {
    const precision = piece.precision ?? 6;
    let mantEnd = intEnd;
    if (text[mantEnd] === '.') {
      if (precision === 0) return -1;
      const fracStart = mantEnd + 1;
      if (fracStart >= n || !isDigit(text[fracStart])) return -1;
      const fracEnd = digitEnds[fracStart];
      if (fracEnd - fracStart !== precision) return -1;
      mantEnd = fracEnd;
    } else if (precision !== 0) {
      return -1;
    }
    if (mantEnd >= n || (text[mantEnd] !== 'e' && text[mantEnd] !== 'E')) return -1;
    let q = mantEnd + 1;
    if (q < n && (text[q] === '+' || text[q] === '-')) q++;
    if (q >= n || !isDigit(text[q])) return -1;
    return digitEnds[q];
  }
  if (verb === 'g' || verb === 'G') {
    let q = intEnd;
    if (text[q] === '.') {
      const fracStart = q + 1;
      if (fracStart < n && isDigit(text[fracStart])) q = digitEnds[fracStart];
    }
    if (q < n && (text[q] === 'e' || text[q] === 'E')) {
      let r = q + 1;
      if (r < n && (text[r] === '+' || text[r] === '-')) r++;
      if (r < n && isDigit(text[r])) q = digitEnds[r];
    }
    return q;
  }
  return -1;
}

function matchFormat(entry: CompiledFormat, text: string, digitEnds: Int32Array): Capture[] | null {
  const n = text.length;
  if (n < entry.minLength) return null;
  if (entry.prefix !== null && !text.startsWith(entry.prefix)) return null;
  if (entry.suffix !== null && !text.endsWith(entry.suffix)) return null;
  const pieces = entry.pieces;
  const count = pieces.length;
  const feasible: Uint8Array[] = new Array(count + 1);
  const end = new Uint8Array(n + 1);
  end[n] = 1;
  feasible[count] = end;
  for (let pi = count - 1; pi >= 0; pi--) {
    const piece = pieces[pi];
    const next = feasible[pi + 1];
    const cur = new Uint8Array(n + 1);
    if (piece.kind === 'lit') {
      const literal = piece.text;
      if (literal.length === 0) cur.set(next);
      else for (let i = 0; i + literal.length <= n; i++) if (next[i + literal.length] && text.startsWith(literal, i)) cur[i] = 1;
    } else if (piece.kind === 'text') {
      let seen = 0;
      for (let i = n; i >= 0; i--) {
        if (next[i]) seen = 1;
        if (seen) cur[i] = 1;
      }
    } else {
      for (let i = 0; i < n; i++) {
        const numberEndAt = numberEnd(text, i, piece, digitEnds);
        if (numberEndAt > i && next[numberEndAt]) cur[i] = 1;
      }
    }
    feasible[pi] = cur;
  }
  if (!feasible[0][0]) return null;
  const captures: Capture[] = [];
  let i = 0;
  for (let pi = 0; pi < count; pi++) {
    const piece = pieces[pi];
    const next = feasible[pi + 1];
    if (piece.kind === 'lit') {
      i += piece.text.length;
    } else if (piece.kind === 'text') {
      let j = i;
      while (j <= n && !next[j]) j++;
      if (j > n) return null;
      captures.push({ kind: 'text', value: text.slice(i, j) });
      i = j;
    } else {
      const numberEndAt = numberEnd(text, i, piece, digitEnds);
      if (numberEndAt <= i) return null;
      captures.push({ kind: 'num', value: text.slice(i, numberEndAt) });
      i = numberEndAt;
    }
  }
  return i === n ? captures : null;
}

function groupDigits(digits: string, lang: StoredLanguage): string {
  if (digits.length <= 3 || digits.startsWith('0')) return digits;
  for (let i = 0; i < digits.length; i++) if (!isDigit(digits[i])) return digits;
  const separator = lang === 'fr' ? '\u202f' : '.';
  const first = digits.length % 3 || 3;
  let out = digits.slice(0, first);
  for (let i = first; i < digits.length; i += 3) out += separator + digits.slice(i, i + 3);
  return out;
}

function localizeNumber(raw: string, lang: StoredLanguage): string {
  let mantissa = raw;
  let exponent = '';
  const exponentAt = raw.search(/[eE]/);
  if (exponentAt >= 0) {
    mantissa = raw.slice(0, exponentAt);
    exponent = raw.slice(exponentAt);
  }
  let sign = '';
  if (mantissa.length > 0 && (mantissa[0] === '+' || mantissa[0] === '-' || mantissa[0] === ' ')) {
    sign = mantissa[0];
    mantissa = mantissa.slice(1);
  }
  const dot = mantissa.indexOf('.');
  const integer = groupDigits(dot >= 0 ? mantissa.slice(0, dot) : mantissa, lang);
  if (dot >= 0) return sign + integer + ',' + mantissa.slice(dot + 1) + exponent;
  return sign + integer + exponent;
}

function translateStored(text: string, lang: StoredLanguage, columnAt: number): string {
  const digitEnds = digitRunEnds(text);
  let best: CompiledFormat | null = null;
  let bestCaptures: Capture[] | null = null;
  for (const entry of CATALOGUE) {
    const captures = matchFormat(entry, text, digitEnds);
    if (captures && (!best || entry.fixed > best.fixed)) {
      best = entry;
      bestCaptures = captures;
    }
  }
  if (!best || !bestCaptures) return text;
  const translation = best.translations[columnAt];
  if (!translation) return text;
  let out = '';
  let captureIndex = 0;
  for (const piece of translation) {
    if (piece.kind === 'lit') {
      out += piece.text;
      continue;
    }
    const captured = bestCaptures[captureIndex++];
    if (!captured) return text;
    out += piece.kind === 'num' ? localizeNumber(captured.value, lang) : captured.value;
  }
  return captureIndex === bestCaptures.length ? out : text;
}

export const stored = (text: string): string => {
  if (column < 0) return text;
  if (text.length > 2000) return text;
  const cached = storedCache.get(text);
  if (cached !== undefined) return cached;
  const lang = LANGUAGES[column] as StoredLanguage;
  const result = translateStored(text, lang, column);
  storedCache.set(text, result);
  return result;
};
