import { noSignals, type DeskRow } from './api.ts';
import { withoutShareKind } from './instrument-search.ts';

// The categories, the sections, the short names and the search of the Desk with the look "split".
type Named = Pick<DeskRow, 'symbol' | 'name'>;
type Placed = Pick<DeskRow, 'symbol' | 'market'>;

const KINDS = ['commodities', 'indices', 'currencies', 'crypto', 'funds', 'stocks'];
const GROUPS: Record<string, Record<string, string[]>> = {
  commodities: { Oil: ['BCO/USD', 'WTICO/USD'], Gas: ['NATGAS/USD'], Metals: ['XAU/USD', 'XAG/USD', 'XPT/USD'] },
  indices: { US: ['NAS100/USD', 'US30/USD', 'SPX500/USD'], Europe: ['DE30/EUR', 'EU50/EUR', 'UK100/GBP'], Asia: ['JP225/USD', 'AU200/AUD'] },
};
const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
const labelOf = (market: string) => (market === 'stocks' ? 'US stocks' : capital(market));
const marketsOf = (rows: Placed[]) => [...new Set([...KINDS, ...rows.map((r) => r.market)])].filter((m) => rows.some((r) => r.market === m));
export const groupOf = (r: Placed) => Object.entries(GROUPS[r.market] ?? {}).find(([, symbols]) => symbols.includes(r.symbol))?.[0];

export type View = { id: string; name: string; sub?: boolean; has: (r: Placed) => boolean };
export const viewsOf = (rows: Placed[]): View[] => [{ id: 'all', name: 'All instruments', has: () => true }, ...marketsOf(rows).flatMap((m) => [
  { id: m, name: labelOf(m), has: (r: Placed) => r.market === m },
  ...Object.keys(GROUPS[m] ?? {}).filter((g) => rows.some((r) => groupOf(r) === g)).map((g) => ({ id: g, name: g, sub: true, has: (r: Placed) => groupOf(r) === g })),
])];

// "Gold, XAU/USD" for OANDA, "AAPL, Apple" for a fund or a stock, whose ticker stands in the last brackets of the name.
export function shortName({ symbol, name }: Named) {
  if (!noSignals(symbol)) return { lead: name, second: symbol, ticker: symbol };
  const ticker = /\(([^(),]+)[^()]*\)$/.exec(name)?.[1] ?? symbol.slice(symbol.indexOf('/') + 1);
  const company = name.replace(/ \([^()]*\)$/, '').replace(/ Common Stock$/, '').replace(/,? (Inc\.?|Incorporated|Corp\.?|Corporation)(?= Class |$)/, '');
  return { lead: ticker, second: company, ticker };
}

// signalAt is the time of a new signal or 0, favourite the place among the favourites or -1, and used covers a bot, an
// active agent, a paper position and an agent position that needs attention.
export type Item = { row: DeskRow; paper: boolean; attention: boolean; stopped: boolean; paused: boolean; signalAt: number; favourite: number; used: boolean };
export type Ranked = Item & { rank: number; folded: boolean; mine: boolean };
export const PAPER = 0, ATTENTION = 1;
export const AGENT_NEEDS_YOU = 'Agent position needs attention: open it';
const STOPPED = 2, PAUSED = 3, NEW = 4, FAVOURITE = 5, USED = 6, OTHER = 7, FOLD_ABOVE = 3;
export const isMine = (i: Item) => i.used || i.favourite >= 0;
export const onlyStopped = (i: Item) => i.stopped && !i.paper && !i.attention && !i.paused;

// All items by importance. More than three with only stopped prices are folded: they keep their normal place, and one line stands for them.
export function rankItems(items: Item[]): Ranked[] {
  const alone = items.filter(onlyStopped);
  const markets = marketsOf(items.map((i) => i.row));
  return items.map((i) => {
    const folded = alone.length > FOLD_ABOVE && alone.includes(i);
    const rank = i.paper ? PAPER : i.attention ? ATTENTION : i.stopped && !folded ? STOPPED : i.paused ? PAUSED : i.signalAt ? NEW : i.favourite >= 0 ? FAVOURITE : i.used ? USED : OTHER;
    return { ...i, folded, rank, mine: isMine(i) };
  }).sort((a, b) => {
    if (a.rank !== b.rank) return a.rank - b.rank;
    if (a.rank === NEW) return b.signalAt - a.signalAt || Number(isMine(b)) - Number(isMine(a));
    if (a.rank === FAVOURITE) return a.favourite - b.favourite;
    if (a.rank !== OTHER) return 0;
    const [x, y] = [a, b].map((i) => shortName(i.row).ticker);
    return markets.indexOf(a.row.market) - markets.indexOf(b.row.market) || (a.row.market === 'stocks' ? Number(x > y) - Number(x < y) : 0);
  });
}

// An order that rests: `kept` gives the places, the sections and the members of "Mine", and `now` the values. An instrument that
// left the answer of the api keeps its place and its old values until the next order.
export const keepOrder = (kept: Ranked[], now: Ranked[]): Ranked[] => kept.map((old) => ({ ...old, ...now.find((i) => i.row.symbol === old.row.symbol), rank: old.rank, folded: old.folded, mine: old.mine }));

// `lone` is the number of positions whose market is not in the list.
export const needCount = (list: Ranked[], lone = 0) => list.filter((i) => i.rank <= PAUSED).length + lone + Number(list.some((i) => i.folded));

export function sectionsOf(list: Ranked[], lone = 0) {
  const part = (from: number, to = from) => list.filter((i) => i.rank >= from && i.rank <= to);
  const count = needCount(list, lone), fresh = part(NEW), mine = part(FAVOURITE, USED);
  return [
    { name: 'Needs you', items: part(PAPER, PAUSED), count, above: 0 },
    { name: 'New signals, last hour', items: fresh, count: fresh.length, above: 0 },
    { name: count || fresh.length ? 'Your other instruments' : 'Your instruments', items: mine, count: mine.length, above: 0 },
    ...marketsOf(list.map((i) => i.row)).map((m) => {
      const all = list.filter((i) => i.row.market === m), items = all.filter((i) => i.rank === OTHER);
      return { name: labelOf(m), items, count: items.length, above: all.length - items.length };
    }),
  ].filter((s) => s.count);
}

// The items that hold each word of the lower-case text. A ticker that starts with it comes first, then such a name.
export function findItems<T extends { row: Named & Placed }>(list: T[], text: string) {
  const score = ({ row }: T) => { const { lead, ticker } = shortName(row); return [lead, ticker].findLastIndex((s) => s.toLowerCase().startsWith(text)); };
  return list.filter(({ row: r }) => text.split(/\s+/).every((word) => `${withoutShareKind(r.name)} ${r.symbol} ${labelOf(r.market)} ${groupOf(r) ?? ''}`.toLowerCase().includes(word)))
    .sort((a, b) => score(b) - score(a));
}

// What a small tile shows: each state of "Needs you" that is true, or else the first of new signal, bot and older signal.
// `texts` has the words of each other fact that the instrument has, and `hidden` those that the tile leaves to its title.
const NEEDS = ['paper', 'attention', 'stopped', 'paused'] as const;
export type Mark = (typeof NEEDS)[number] | 'signal' | 'bot';
export function marksOf(i: Item, texts: Partial<Record<'signal' | 'bot' | 'agents' | 'trades', string>>) {
  const needs: Mark[] = NEEDS.filter((f) => i[f]), first = i.signalAt ? 'signal' : (['bot', 'signal'] as const).find((f) => texts[f]);
  const marks = needs.length || !first ? needs : [first];
  return { marks, hidden: Object.entries(texts).filter(([f, text]) => text && !marks.includes(f as Mark)).map(([, text]) => text) };
}

// The text above the list. A read is undefined before its first answer and false after a failure.
export function readText(reads: [string, boolean | undefined][], calm: boolean) {
  const failed = [...new Set(reads.filter(([, ok]) => ok === false).map(([name]) => name))];
  if (failed.length) return `${capital(failed.join(', '))} could not be read. This list can be incomplete.`;
  if (reads.some(([, ok]) => ok === undefined)) return 'Checking positions, faults and bots.';
  return calm ? 'Nothing needs you.' : '';
}
