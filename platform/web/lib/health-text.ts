import type { DeskRow, Health } from './api.ts';
import { inTradingHours, timeMs, when } from './time.ts';

// The state of the pipeline in plain words, from the health answer. The fault names are those of degradedConditions
// and calendar_ends in internal/api/server.go. Any other fault, such as filter_failing, shows the detail of the api.
type Fault = Health['degraded'][number];
type Named = Pick<DeskRow, 'symbol' | 'name' | 'dataThrough'>;

// The instruments that a feed fault names. Its detail holds pairs like "XAU/USD|M5".
const symbolsIn = (detail: string) => [...new Set([...detail.matchAll(/([^\s,|]+)\|\w+/g)].map((m) => m[1]))];

// The api joins the causes of a feed fault with "; ". A changed price basis is no stopped feed, and its sentence names the recovery.
const isBasis = (cause: string) => cause.includes('have changed their basis');
const withoutBasis = (detail: string) => detail.split('; ').filter((c) => !isBasis(c)).join('; ');
const isLate = (detail: string) => detail.includes('has not finished a sweep');

function feedText(detail: string, rows: Named[], now: number): string {
  const stopped = withoutBasis(detail);
  return [...(stopped ? [stoppedText(stopped, rows, now)] : []), ...detail.split('; ').filter(isBasis)].join(' ');
}

function stoppedText(detail: string, rows: Named[], now: number): string {
  const symbols = symbolsIn(detail);
  if (!symbols.length || isLate(detail)) return 'The price feed has stopped for all instruments.';
  return symbols.map((symbol, i) => {
    const row = rows.find((r) => r.symbol === symbol);
    const last = row?.dataThrough;
    const today = !!last && new Date(timeMs(last)).toDateString() === new Date(now).toDateString();
    return `${row?.name ?? symbol}${i ? '' : ' gets no new prices'}${last ? ` since ${when(last, today ? { month: undefined, day: undefined } : {})}` : ''}`;
  }).join(', ') + '.';
}

function faultText({ name, detail }: Fault, rows: Named[], now: number): string {
  const timeframes = detail.split(':')[0]; // the cycle faults start with them
  switch (name) {
    case 'worker_missing': return 'Some agents cannot run, because no worker is online for them.';
    case 'model_cap_reached': return 'The daily model budget is used up, so model calls stop until 00:00 UTC.';
    case 'feed_unreachable':
    case 'feed_age': return feedText(detail, rows, now);
    case 'monitor_overdue': return 'Open positions are not checked right now, so a stop or target can be missed.';
    case 'cycle_deadline': return `The last check of the instruments took too long for ${timeframes}.`;
    case 'cycle_hook_error': return `A step of the last check of the instruments failed for ${timeframes}.`;
    case 'cycle_overdue': return `The check of the instruments is late for ${timeframes}.`;
    case 'calendar_ends': return 'The trading calendar of US funds and stocks needs its next dates, so install a newer version.';
    default: return detail;
  }
}

// The first state that applies wins. health is undefined before the first answer and null after a failed read.
export function systemStatus(lost: boolean, health: Pick<Health, 'degraded' | 'halted' | 'oandaOff'> | null | undefined, rows: Named[] | null, now: number, positionsFailed = false): { ok: boolean; lines: string[] } | null {
  if (lost) return { ok: false, lines: ['No connection to the server. The data on this page can be old.'] };
  if (health === undefined) return null;
  const lines = health?.degraded ? health.degraded.map((f) => faultText(f, rows ?? [], now)) : ['The system status could not be read.'];
  if (health?.oandaOff) lines.push('OANDA is switched off, so its instruments get no new prices. Switch it on in Settings, tab Providers.');
  if (health?.halted) lines.push('Paper trading is halted, so the bots open no new trades.');
  if (positionsFailed) lines.push('Positions could not be read');
  return lines.length ? { ok: false, lines: [...new Set(lines)] } : { ok: true, lines: ['All systems working'] };
}

// The api also marks a row as stale while its market is closed, so stale alone is no fault. The candle keeper checks each
// watched Alpaca pair against the trading calendar, so when a finished sweep names other instruments only, an Alpaca row
// has no fault. While a sweep is unfinished, the names can be old, so the row then counts during the trading hours.
// shortcut: inTradingHours knows no holiday, so with an unfinished sweep the row counts on one; use the calendar of the api if that matters.
export function priceStopped(row: Pick<DeskRow, 'symbol' | 'stale'>, degraded?: Fault[] | null, now = Date.now()) {
  const feed = (degraded ?? []).filter(({ name }) => name === 'feed_unreachable' || name === 'feed_age');
  const named = feed.flatMap(({ detail }) => symbolsIn(detail));
  if (named.includes(row.symbol)) return true;
  const late = feed.some(({ detail }) => isLate(detail));
  if (row.symbol.startsWith('ALP/') && named.length && !(late && inTradingHours(now))) return false;
  return !!row.stale && feed.some(({ name, detail }) => name === 'feed_unreachable' && withoutBasis(detail) !== '');
}
