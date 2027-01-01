import { LOCALE } from './text.ts';

// The api writes nanosecond timestamps. WebKit cannot parse more than three
// fractional digits, so trim them before parsing.
export const timeMs = (t: string) => Date.parse(t.replace(/(\.\d{3})\d+/, '$1'));

// The one date and time format of the console, in the zone of the browser, in the language of the app and always with 24 hours.
// h23 and not hour12: false, which shows midnight as 24:00 in some browsers.
export const when = (t: string | number, extra?: Intl.DateTimeFormatOptions) =>
  new Date(typeof t === 'string' ? timeMs(t) : t).toLocaleString(LOCALE, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', ...extra });
export const day = (at: string) => when(at, { hour: undefined, minute: undefined });
export const time = (at: string | number) => when(at, { month: undefined, day: undefined });

// The weekday and time of a price that is older than 15 minutes at `now`, else undefined.
export const oldPrice = (at: string | null | undefined, now: number) =>
  (at && now - timeMs(at) > 15 * 60_000 ? when(at, { month: undefined, day: undefined, weekday: 'short' }) : undefined);
// The same only for the last trade of an Alpaca instrument. The prefix ALP belongs to the one source whose price is the last trade.
export const oldTrade = (symbol: string, at: string | null | undefined, now: number) => (symbol.startsWith('ALP/') ? oldPrice(at, now) : undefined);

// The regular trading hours of the exchanges in New York: Monday to Friday, 9:30 to 16:00. It knows no holiday.
export function inTradingHours(t: number): boolean {
  const parts = new Intl.DateTimeFormat('en-US', { timeZone: 'America/New_York', weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).formatToParts(t);
  const { weekday, hour, minute } = Object.fromEntries(parts.map((p) => [p.type, p.value]));
  const time = `${hour}:${minute}`;
  return !weekday.startsWith('S') && time >= '09:30' && time < '16:00';
}

// How long a position was held, from its count of one-minute bars.
export const held = (minutes: number) => (minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`);
