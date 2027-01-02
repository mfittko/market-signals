import type { ReactNode } from 'react';
import { alerts } from './texts/alerts.ts';
import { bots } from './texts/bots.ts';
import { desk } from './texts/desk.ts';
import { notFound } from './texts/not-found.ts';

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
