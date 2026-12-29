// The api writes nanosecond timestamps. WebKit cannot parse more than three
// fractional digits, so trim them before parsing.
export const timeMs = (t: string) => Date.parse(t.replace(/(\.\d{3})\d+/, '$1'));

// The one date and time format of the console, in the zone and language of the browser and always with 24 hours.
// h23 and not hour12: false, which shows midnight as 24:00 in some browsers.
export const when = (t: string | number, extra?: Intl.DateTimeFormatOptions) =>
  new Date(typeof t === 'string' ? timeMs(t) : t).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', ...extra });
export const day = (at: string) => when(at, { hour: undefined, minute: undefined });

// How long a position was held, from its count of one-minute bars.
export const held = (minutes: number) => (minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`);
