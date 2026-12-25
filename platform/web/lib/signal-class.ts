import { barMs } from './forming-bar.ts';
import { timeMs } from './time.ts';

// The alert owner records a verdict on every signal row. 'alert' covers a flip that the filter passed, a
// flip whose filter call failed, and an impulse, which no filter judges. 'unfiltered' is a flip while the filter is off.
// Both count as alerted; the notified field tells whether the alert was sent.
// Other values: 'suppress' (filter said no), 'duplicate' (re-detected flip), 'backfill' (history loaded at start-up),
// 'muted' (held back by the no-trade gate), and null (not judged yet, or an impulse the notify rules held back).
export const isAlerted = (s: { verdict?: string | null }) => s.verdict === 'alert' || s.verdict === 'unfiltered';

// The impulse of a muted pair has no verdict, and only this stored reason names the mute. The impulses that the Node engine
// recorded while its messages were off have the same reason.
export const isMutedImpulse = (s: { kind?: string; reason?: string | null }) => s.kind === 'volume-impulse' && s.reason === 'recorded (notify off)';

// Only a sent signal raises a browser notification, and only while it is new. The age counts from the open of the bar,
// so an H1 signal is already an hour old when its bar closes: it stays new for 3 bars, and every signal for 30 minutes.
export const notifiesSignal = (s: { notified: number; granularity: string }, ageMs: number) =>
  !!s.notified && ageMs < Math.max(30 * 60_000, 3 * (barMs(s.granularity) ?? 0));

const typeName = (s: { kind?: string; signal: string }) => (s.kind === 'volume-impulse' ? 'Volume impulse' : `${s.signal === 'buy' ? 'Buy' : 'Sell'} flip`);
export const signalTitle = (s: { kind?: string; signal: string; instrument: string; granularity: string; price: number }) =>
  `${typeName(s)} ${s.instrument} ${s.granularity} at ${s.price}`;
// The type and the side, for a place that already shows the instrument.
export const signalName = (s: { kind?: string; signal: string }) => typeName(s) + (s.kind === 'volume-impulse' ? `, ${s.signal}` : '');

// The alert owner sends a flip whose filter call failed, and keeps the verdict 'alert' for it.
export const filterFailed = (s: { verdict?: string | null; reason?: string | null }) => s.verdict === 'alert' && !!s.reason?.startsWith('filter error:');

// The verdict in the words that the signals table, the chart box, the alert line and the feed show. An impulse never passes the filter.
export const verdictLabel = (s: { kind?: string; verdict?: string | null; reason?: string | null }) =>
  s.verdict === 'alert' && s.kind !== 'volume-impulse' ? (filterFailed(s) ? 'Not judged, filter failed' : 'Passed filter')
    : ({ alert: 'No filter', unfiltered: 'No filter', suppress: 'Suppressed', muted: 'Muted', duplicate: 'Duplicate', backfill: 'Backfilled' } as Record<string, string>)[s.verdict ?? ''] ?? 'Not alerted';

// One id per signal row. The kind keeps a flip and an impulse on the same bar apart; an absent kind is a legacy flip.
export const signalId = (s: { kind?: string; instrument: string; granularity: string; time: string }) =>
  `s:${s.kind ?? 'supertrend-flip'}:${s.instrument}:${s.granularity}:${s.time}`;

// The price format of the chart. A difference of two prices passes one of them as `at` and gets its decimals.
export const fmtPrice = (v: number, at = v) => v.toFixed(Math.abs(at) >= 1000 ? 1 : Math.abs(at) >= 10 ? 3 : 5);

// What an alert link shows of the bar that opened at t: its signals with a passed one first, only those of the given
// kind when the link has one, and the price then. A bar outside the loaded candles gives null.
export function alertAt<S extends { time: string; kind?: string; price?: number | null; verdict?: string | null }>(
  t: string, kind: string | null, signals: S[], candles: { time: string; close: number }[],
): { signals: S[]; price: number } | null {
  const at = timeMs(t);
  const bar = candles.find((c) => timeMs(c.time) === at);
  if (!bar) return null;
  const found = signals
    .filter((s) => timeMs(s.time) === at && (!kind || (s.kind ?? 'supertrend-flip') === kind))
    .sort((a, b) => Number(isAlerted(b)) - Number(isAlerted(a)));
  return { signals: found, price: found[0]?.price ?? bar.close };
}
