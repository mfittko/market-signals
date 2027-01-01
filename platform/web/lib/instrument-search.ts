import { useEffect, useRef, useState } from 'react';
import { api } from './api.ts';

// The search of the Desk, for both of its layouts, and of the field "Instrument". A list never changes its order under the finger: it waits a short
// time for the api, and a later answer only adds its other matches at the end.

const LETTERS = 60; // searchLetters in internal/api/search.go is the same number
const ASK_MS = 200; // after the last change of the text
const KEEP_MS = 300; // the list stays as it is for at most this time after the request
const END_MS = 2000;

// query is the text that the list follows, and symbols are the matches of the api. late: they came after the list had changed.
// open: the answer is still missing.
export type Search = { query: string; symbols: string[]; late: boolean; open: boolean; failed: boolean };
export const NO_SEARCH: Search = { query: '', symbols: [], late: false, open: false, failed: false };
const queryOf = (text: string) => text.trim().toLowerCase();

// The symbols of a list with the matches of the api. own are the matches that the page finds itself, in their order.
export const mergeMatches = (own: string[], { symbols, late }: Search) => [...new Set(late ? [...own, ...symbols] : [...symbols, ...own])];

// A stored name without the kind of the share before its addition, for example "Apple Inc. (AAPL, Alpaca, one exchange)". The
// page does not search these words either. shareKind in internal/search/search.go is the same pattern.
const SHARE_KIND = /([ ,-]+((common|preferred|capital) stock|(common|ordinary|american depositary) shares?( of beneficial interest|, each representing .*)?|(class|series) [a-z]))+(?= \([^()]+, [^()]+\)$)/i;
export const withoutShareKind = (name: string) => name.replace(SHARE_KIND, '');

export async function askApi(query: string, signal: AbortSignal) {
  const { symbols } = await api<{ symbols?: unknown }>(`/search?q=${encodeURIComponent(query)}`, { signal });
  if (!Array.isArray(symbols)) throw new Error(); // no text, because the page shows its own one for each failure
  return symbols as string[];
}

// Runs one search. show gets each new state of the list. now sends a request that still waits, and stop ends the search, so
// that a later answer changes nothing.
export function startSearch(query: string, show: (search: Search) => void, ask = askApi) {
  const control = new AbortController(), timers: ReturnType<typeof setTimeout>[] = [];
  let late = false, sent = false, over = false;
  const stop = () => { over = true; timers.forEach(clearTimeout); control.abort(); };
  const end = (result: Partial<Search>) => {
    if (over) return;
    stop();
    show({ ...NO_SEARCH, query, late, ...result });
  };
  const now = () => {
    if (sent || over) return;
    sent = true;
    if (!query || [...query].length > LETTERS) return end({});
    timers.push(setTimeout(() => { late = true; show({ ...NO_SEARCH, query, open: true }); }, KEEP_MS), setTimeout(() => end({ failed: true }), END_MS));
    ask(query, control.signal).then((symbols) => end({ symbols }), () => end({ failed: true }));
  };
  timers.push(setTimeout(now, ASK_MS));
  return { now, stop };
}

export function useInstrumentSearch() {
  const [text, setText] = useState('');
  const [entered, setEntered] = useState(0); // how often Enter was pressed for this text
  const [found, setFound] = useState(NO_SEARCH);
  const running = useRef<ReturnType<typeof startSearch>>(null);
  const query = queryOf(text);
  useEffect(() => {
    running.current = startSearch(query, setFound);
    return () => running.current?.stop();
  }, [query]);
  // any click ends the wait of an earlier Enter, so that a late answer does not replace the page that the operator opens
  useEffect(() => {
    if (!entered) return;
    const end = () => setEntered(0);
    document.addEventListener('click', end, true);
    return () => document.removeEventListener('click', end, true);
  }, [entered]);
  const type = (next: string) => { setText(next); setEntered(0); };
  return {
    text, found, type,
    enter: () => { running.current?.now(); setEntered((n) => n + 1); },
    clear: () => { type(''); setFound(NO_SEARCH); }, // at once, without the wait of the box
    // not 0 once the answer or the failure for the entered text is there
    opened: query && found.query === query && !found.open ? entered : 0,
  };
}
