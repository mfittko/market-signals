import { barMs } from './forming-bar.ts';

// The alert owner records a verdict on every signal row. 'alert' (the filter said yes) and 'unfiltered' (the filter is
// off) passed; the notified field tells whether the alert was sent.
// Other values: 'suppress' (filter said no), 'duplicate' (re-detected flip), 'backfill' (history loaded at start-up),
// 'muted' (held back by the no-trade gate), and null (not judged yet, or an impulse the notify rules held back).
export const isAlerted = (s: { verdict?: string | null }) => s.verdict === 'alert' || s.verdict === 'unfiltered';

// Only a sent signal raises a browser notification, and only while it is new. The age counts from the open of the bar,
// so an H1 signal is already an hour old when its bar closes: it stays new for 3 bars, and every signal for 30 minutes.
export const notifiesSignal = (s: { notified: number; granularity: string }, ageMs: number) =>
  !!s.notified && ageMs < Math.max(30 * 60_000, 3 * (barMs(s.granularity) ?? 0));

export const signalTitle = (s: { kind?: string; signal: string; instrument: string; granularity: string; price: number }) =>
  `${s.kind === 'volume-impulse' ? 'Volume impulse' : `${s.signal === 'buy' ? 'Buy' : 'Sell'} flip`} ${s.instrument} ${s.granularity} at ${s.price}`;

// Why a signal row was not alerted, in the words the alerts page shows.
export const notAlertedLabel = (s: { verdict?: string | null }) =>
  ({ suppress: 'Suppressed', duplicate: 'Duplicate', backfill: 'Backfilled' } as Record<string, string>)[s.verdict ?? ''] ?? 'Not alerted';

// One id per signal row. The kind keeps a flip and an impulse on the same bar apart; an absent kind is a legacy flip.
export const signalId = (s: { kind?: string; instrument: string; granularity: string; time: string }) =>
  `s:${s.kind ?? 'supertrend-flip'}:${s.instrument}:${s.granularity}:${s.time}`;
