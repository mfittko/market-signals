'use client';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Component, Fragment, useEffect, useLayoutEffect, useReducer, useRef, useState, type ReactNode } from 'react';
import { money, noSignals, type DeskRow, type Health, type ShadowPosition } from '@/lib/api';
import { BotBadge, type Grans } from '@/lib/bots';
import { AGENT_NEEDS_YOU, ATTENTION, findItems, isMine, keepOrder, marksOf, needCount, onlyStopped, PAPER, rankItems, readText, sectionsOf, shortName, viewsOf, type Mark, type Ranked, type View } from '@/lib/desk-order';
import { barMs } from '@/lib/forming-bar';
import { priceStopped } from '@/lib/health-text';
import { mergeMatches, type useInstrumentSearch } from '@/lib/instrument-search';
import { liveTitle, useLivePrice } from '@/lib/live-price';
import { pageChange } from '@/lib/page-change';
import { t } from '@/lib/text';
import { oldPrice, oldTrade, timeMs, when } from '@/lib/time';
import { MiniCandles } from '@/components/MiniCandles';
import { Ago, ago } from '@/components/ui';

export type PaperPosition = { id: number; instrument: string; side: string; unrealized: number };
const HOUR_MS = 3600_000;
const TIME = { month: undefined, day: undefined };
// The views of the list. The id is the stored value and the class of the list, and a view without bars shows no candles.
type Display = { id: string; name: string; bars: number; height: number; tiles?: boolean };
const ROWS: Display = { id: 'rows', name: 'Rows', bars: 72, height: 56 }, SMALL: Display = { id: 'small-tiles', name: 'Small tiles', bars: 48, height: 48, tiles: true };
const DISPLAYS: Display[] = [{ id: 'slim', name: 'Slim', bars: 0, height: 0 }, ROWS, SMALL, { id: 'big-tiles', name: 'Big tiles', bars: 96, height: 120, tiles: true }], DISPLAY_KEY = 'ms-desk-view';
const spanText = (gran: string, bars: number) => { const hours = bars * barMs(gran)! / HOUR_MS; return hours < 1 ? `${hours * 60} min` : hours < 48 ? `${hours} h` : `${hours / 24} d`; };

const REST_MS = 3000; // the order rests for this time after the last key, touch or scroll

// The first instrument with at least its half below the menu, its place on the screen, and the scroll position and the height
// of the page that belong to it. None at the top of the page.
type Place = { symbol: string; top: number; y: number; page: number };
const placeOf = (): Place | undefined => {
  if (!scrollY) return;
  const y = scrollY, page = document.documentElement.scrollHeight, edge = Math.max(0, document.querySelector('.nav')?.getBoundingClientRect().bottom ?? 0);
  for (const star of document.querySelectorAll<HTMLElement>('.split-list [data-fav]')) {
    const { top, bottom } = star.parentElement!.getBoundingClientRect();
    if ((top + bottom) / 2 > edge) return { symbol: star.dataset.fav!, top, y, page };
  }
};
const itemOf = (symbol: string) => document.querySelector(`.split-list [data-fav="${CSS.escape(symbol)}"]`)?.parentElement;
const putBack = (place?: Place | null) => {
  const item = place && itemOf(place.symbol), by = item ? item.getBoundingClientRect().top - place.top : 0;
  const whole = Math.sign(by) * Math.round(Math.abs(by)); // WebKit moves a part of a pixel too far; both directions round alike, so a line that comes and goes leaves no error
  if (whole) scrollBy(0, whole); // a call without a distance could end a scroll of the operator
};
let held: Place | undefined; // after the last scroll, resize or update of the list
// A row can change its height on its own, for example with the answer for its candles. This puts the place back, without the distance that
// the operator scrolled meanwhile, and gives the place of now.
const keep = () => {
  if (held && scrollY) {
    // at the end of a page that got shorter, the browser already moved the page
    const { scrollHeight } = document.documentElement, ended = scrollHeight < held.page && scrollY + innerHeight > scrollHeight - 1;
    putBack({ ...held, top: held.top + held.y - (ended ? Math.max(held.y, scrollY) : scrollY) });
  }
  return held = placeOf();
};
const mineBox = () => document.querySelector<HTMLInputElement>('.split-title [type=checkbox]');
const controlsOf = (item?: Element | null) => [...item?.querySelectorAll<HTMLElement>('a, button') ?? []];

// Keeps the place of the first visible instrument when the page changes around it, and the focus when its instrument moves to
// another section or its control goes away. A class, because only its snapshot reads the page just before a change. A choice of
// the operator may move everything.
type Snapshot = { place?: Place; had: HTMLElement | null; symbol?: string; control: number };
class Anchor extends Component<{ choice: string }> {
  getSnapshotBeforeUpdate(before: { choice: string }): Snapshot | null {
    if (before.choice !== this.props.choice) return null;
    const had = document.querySelector<HTMLElement>('.split-list :is(:is(.split-row, .tile) :focus, .update:focus)'), item = had?.closest('.split-row, .tile');
    return { place: keep(), had, symbol: item?.querySelector<HTMLElement>('[data-fav]')?.dataset.fav, control: had ? controlsOf(item).indexOf(had) : -1 };
  }
  componentDidUpdate(_: unknown, __: unknown, old: Snapshot | null) {
    putBack(old?.place);
    if (old?.had && !old.had.isConnected) (controlsOf(old.symbol ? itemOf(old.symbol) : null)[old.control] ?? mineBox())?.focus({ preventScroll: true });
  }
  render() { return null; }
}

// What the way back from the page of an instrument restores. It is only in memory, so a reload forgets it.
let left: { chosen: string; mine: boolean; place?: Place } | undefined;

// One instrument in each view: globals.css arranges the same parts. One tick gives the price and moves the last candle.
function Row({ r, href, title, star, facts, details, warnings, heading, gran, display }: { r: DeskRow; href: string; title: string; gran: string; display: Display } & Record<'star' | 'facts' | 'details' | 'warnings' | 'heading', ReactNode>) {
  const { ref, near, p, closed, last } = useLivePrice(r.slug), shown = p ?? last, now = Date.now(), { lead, second } = shortName(r);
  // an old OANDA price also shows its time, because the api gives the last one at any time; only a fund or a stock says that its market is closed
  const old = shown && (shown.closed ? oldPrice(shown.time, Infinity) : noSignals(r.symbol) ? oldTrade(r.symbol, shown.time, now) : oldPrice(shown.time, now));
  const link = <Link href={href} title={title} className={display.tiles ? 'card inst' : undefined}>
    <span className="split-name"><strong>{lead}</strong><span className="comma">, </span><span className="muted">{second}</span></span>
    <span className="split-foot">
      <span ref={ref} className={`num split-price${closed && !shown ? ' small' : display.id === 'big-tiles' ? ' price' : ''}${shown && !old ? '' : ' muted'}`} title={shown && (shown.closed || !old) ? liveTitle(shown) : undefined}>
        {shown ? shown.mid : closed ? 'Market closed' : '–'}{old && <span className="small">{old}</span>}{shown?.closed && <span className="sr-only"> Market closed</span>}</span>
      <span className="split-facts small">{facts}</span>
    </span>
    {display.bars > 0 && <div className="split-chart"><MiniCandles join slug={r.slug} gran={gran} near={near} height={display.height} bars={display.bars} price={p} /></div>}
    {details}
  </Link>;
  return display.tiles ? <li>{heading}<div className="tile">{star}{link}{warnings}</div></li>
    : <li className="split-row">{star}{link}<div className="warnings">{warnings}</div></li>;
}

const paperValue = (p: PaperPosition) => <>{p.side} <strong className={`num ${p.unrealized >= 0 ? 'good-t' : 'bad-t'}`}>{money(p.unrealized)}</strong></>;
const paperText = (p: PaperPosition) => <span key={p.id}>Paper {paperValue(p)}</span>;
const agentText = (a: DeskRow['agents'][number]) => `${a.name}, ${a.granularity}${a.enabled ? '' : ', off'}`;

type Props = {
  rows: DeskRow[] | null; favs: string[]; bots: Map<string, Grans> | null; isActive: (r: DeskRow) => boolean | undefined; pausedGrans: (symbol: string) => string[];
  faults: Health['degraded']; agentPositions: ShadowPosition[]; paperPositions: PaperPosition[]; now: number; lost: boolean; healthy: boolean; healthRead: boolean; reads: [string, boolean | undefined][];
  search: ReturnType<typeof useInstrumentSearch>; finder: (hint?: string) => ReactNode; foundLine: (matches: number) => ReactNode;
  href: (r: DeskRow, gran?: string) => string; star: (r: DeskRow) => ReactNode; warnings: (r: DeskRow, look: string, short?: string) => ReactNode;
  load: (key: string) => string | null; save: (key: string, value: string) => void; gran: string; candles: (note: string) => ReactNode;
  equity?: number; readAt: number; swingLines?: ReactNode[]; noRows: string;
} & Record<'loading' | 'errors' | 'modeChip' | 'realized' | 'statusText', ReactNode>;

// The Desk with categories and one list by importance, which Settings switches on. The page reads everything and passes it in.
export function DeskSplit(d: Props) {
  const router = useRouter();
  const [chosen, setChosen] = useState(left?.chosen ?? 'all');
  const [mine, setMine] = useState(left?.mine ?? false);
  const [displayId, setDisplayId] = useState(() => d.load(DISPLAY_KEY));
  const display = DISPLAYS.find((v) => v.id === displayId) ?? ROWS;
  const show = (id: string) => { setDisplayId(id); d.save(DISPLAY_KEY, id); };
  const href = (r: DeskRow) => d.href(r, display.bars ? d.gran : undefined); // the chart opens in the timeframe that the list shows
  const rows = d.rows ?? [], { found, clear, opened } = d.search, { query } = found;
  const attention = d.agentPositions.filter((p) => p.needsAttention);
  // the positions whose instrument is not in the list, for example because the answer of the api is not complete
  const lone = <P extends { instrument: string }>(list: P[]) => (d.loading ? [] : list.filter((p) => !rows.some((r) => r.symbol === p.instrument)));
  const now = { swing: d.swingLines ?? [], lonePaper: lone(d.paperPositions), loneAgents: lone(attention), all: rankItems(rows.map((row) => {
    const { symbol } = row, paused = d.pausedGrans(symbol).length > 0, at = row.lastSignal && row.lastSignalAt ? timeMs(row.lastSignalAt) : 0;
    return {
      row, paper: d.paperPositions.some((p) => p.instrument === symbol), attention: attention.some((p) => p.instrument === symbol),
      stopped: priceStopped(row, d.faults), paused, signalAt: d.now - at < HOUR_MS ? at : 0, favourite: d.favs.indexOf(symbol), used: !!d.isActive(row) || paused,
    };
  })) };

  const views = viewsOf(rows), view = views.find((v) => v.id === chosen) ?? views[0];
  const of = (v: View, all = now.all) => all.filter((i) => v.has(i.row) && (!mine || i.mine));
  // what the list shows of a state, and in `key` the places of its parts
  const arrange = (state: typeof now) => {
    const { all, lonePaper, loneAgents, swing } = state, loneCount = lonePaper.length + loneAgents.length;
    const list = query ? mergeMatches(findItems(all, query).map((i) => i.row.symbol), found).flatMap((s) => all.filter((i) => i.row.symbol === s)) : of(view, all);
    const sections = query || view.id !== 'all' ? [] : sectionsOf(list, loneCount), folded = list.some((i) => i.folded), symbols = (items: Ranked[]) => items.map((i) => i.row.symbol);
    // without tiles, the lone positions and the line of stopped prices stand between the instruments: how many of these two parts are above one
    const above = (i: Ranked) => (display.tiles ? 0 : Number(i.rank > PAPER && lonePaper.length > 0) + Number(i.rank > ATTENTION && (loneAgents.length > 0 || folded)));
    const key = JSON.stringify(sections.length ? [sections.map((s) => [s.name, symbols(s.items), s.items.map(above)]), folded, swing.length, ...[lonePaper, loneAgents].map((l) => l.map((p) => p.id))] : symbols(list));
    return { ...state, loneCount, list, sections, folded, key };
  };
  // The order rests while the list is used. The kept state then gives the places, and the new one the values. A choice takes the new order at once.
  const choice = JSON.stringify([chosen, mine, display.id, query]);
  const [kept, setKept] = useState({ ...now, choice, notice: '' });
  const live = <P extends { id: number }>(old: P[], list: P[]) => old.map((p) => list.find((n) => n.id === p.id) ?? p);
  const next = arrange(now), rests = arrange({ swing: kept.swing.length === now.swing.length ? now.swing : kept.swing, all: keepOrder(kept.all, now.all), lonePaper: live(kept.lonePaper, now.lonePaper), loneAgents: live(kept.loneAgents, now.loneAgents) });
  const waits = next.key !== rests.key, { lonePaper, loneAgents, swing, loneCount, list, sections, folded } = waits ? rests : next;
  const need = needCount(now.all, next.loneCount), needText = `${need} need${need === 1 ? 's' : ''} you`;
  const counter = need > 0 && (!!query || view.id !== 'all' || mine);
  const pick = (id: string) => { setChosen(id); clear(); };
  const only = (on: boolean) => { setMine(on); clear(); };
  // the button that calls this goes away, so the focus moves to a control that stays
  const showAll = () => { pick('all'); setMine(false); mineBox()?.focus(); };
  // The text above the list rests too: an old one keeps its room but is not seen, and a new one waits. Only the text about a failed read shows at once.
  // "Nothing needs you." never stands above a resting section "Needs you".
  const needy = sections.find((s) => s.name === 'Needs you'), others = sections.filter((s) => s !== needy);
  const noticeOf = (calm: boolean) => (d.lost ? '' : readText(d.reads, calm && !query && !need && d.healthy)), failed = !d.lost && d.reads.some(([, ok]) => ok === false);
  const notice = noticeOf(!needy), fresh = { ...now, choice, notice: noticeOf(true) }, stale = waits || fresh.notice !== kept.notice;
  if (kept.choice !== choice) setKept(fresh);
  else if (failed && kept.notice !== notice) setKept({ ...kept, notice });

  const box = useRef<HTMLDivElement>(null);
  const [, look] = useReducer((n: number) => n + 1, 0);
  // `at` is the time of the last use, and `back` the place to restore. The first order is complete when each read has an answer, and only then it can rest.
  const use = useRef({ over: false, touched: false, at: 0, complete: false, back: left?.place, chosen, mine }).current;
  const inUse = () => use.over || use.touched || Date.now() - use.at < REST_MS;
  useLayoutEffect(() => {
    Object.assign(use, { chosen, mine });
    held = placeOf(); // `Anchor` already put the place back, and a second order can follow at once
    // an empty list has nothing that could move; this runs again before the page shows the new order
    if (stale && !(use.complete && inUse() && (list.length || sections.length))) return setKept(fresh);
    if (use.back) { putBack(use.back); held = placeOf(); }
    if (d.rows && d.swingLines && d.reads.every(([, ok]) => ok !== undefined)) { use.complete = true; use.back = undefined; }
  });
  useEffect(() => {
    if (!stale) return;
    const timer = setInterval(() => { if (!inUse()) look(); }, 250);
    return () => clearInterval(timer);
  }, [stale]);
  useEffect(() => {
    const control = new AbortController(), on = (to: EventTarget, names: string[], act: (e: any) => void) => names.forEach((name) => to.addEventListener(name, act, { signal: control.signal, passive: true }));
    // the element of the touch gets its end also when it has left the page meanwhile
    const lift = (e: Event) => { use.touched = (e as TouchEvent).touches.length > 0; use.at = Date.now(); };
    on(window, ['keydown', 'wheel', 'pointerdown'], () => { use.back = undefined; }); // the operator already goes to another place
    on(window, ['keydown', 'touchstart', 'scroll'], (e: Event) => {
      use.at = Date.now();
      if (e.type === 'touchstart') { use.touched = true; on(e.target!, ['touchend', 'touchcancel'], lift); }
    });
    on(window, ['scroll'], keep);
    const sizes = new ResizeObserver(keep);
    sizes.observe(box.current!);
    // The head does not hold the order, except its button. After the pointer leaves the list, the button stays long enough to reach it.
    on(box.current!, ['pointerover', 'pointerleave'], ({ type, pointerType, target }: PointerEvent & { target: Element }) => {
      const over = type === 'pointerover' && pointerType !== 'touch' && (!target.closest('.split-title') || !!target.closest('.update'));
      if (use.over && !over) use.at = Date.now();
      use.over = over;
    });
    return () => { control.abort(); sizes.disconnect(); held = undefined; };
  }, []);
  useLayoutEffect(() => () => { left = new URL(pageChange.href, location.href).pathname.startsWith('/instruments/') ? { chosen: use.chosen, mine: use.mine, place: placeOf() } : undefined; }, []);
  useEffect(() => { if (opened && list[0]) router.push(href(list[0].row)); }, [opened]); // only for Enter, so a later read opens nothing

  const item = (i: Ranked, heading?: ReactNode) => {
    const r = i.row, agents = r.agents.filter((a) => a.enabled).length, side = r.lastSignal === 'buy' ? 'Buy' : 'Sell', paused = d.pausedGrans(r.symbol), papers = d.paperPositions.filter((p) => p.instrument === r.symbol);
    // two reads name a paused bot: the health knows it also while the settings could not be read, or before the bots are read again
    // after a failed read of the health its pauses are old, so an unknown state stays unknown
    const known: Grans = d.bots?.get(r.symbol) ?? {}, others = (state: keyof Grans) => { const left = known[state]?.filter((g) => !paused.includes(g)); return left?.length ? left : undefined; };
    const bots: Grans = paused.length && (d.healthRead || !known['state unknown']) ? { on: others('on'), paused: [...new Set([...known.paused ?? [], ...paused])], 'state unknown': others('state unknown') } : known, { on, ...off } = bots;
    const parts: Record<Mark, ReactNode> = {
      paper: papers.map(paperText), stopped: i.stopped && <span className="pill warn">Price data stopped</span>, bot: <BotBadge grans={bots} />, paused: <BotBadge grans={off} />,
      signal: r.lastSignal && <span className="signal"><span className={side === 'Buy' ? 'good-t' : 'bad-t'}><span aria-hidden="true">{side === 'Buy' ? '▲' : '▼'}</span> {side}</span> <span className="muted"><Ago iso={r.lastSignalAt} /></span></span>,
      attention: null, // its link stands below the line or the tile
    };
    const trades = r.trades > 0 && `${money(r.realized)} · ${r.wins}/${r.trades} won`;
    const row = (facts: ReactNode, warnings: ReactNode, hidden: string[] = [], details: [string, ReactNode][] = []) => <Row key={r.symbol} {...{ r, href: href(r), gran: d.gran, display, star: d.star(r), heading, facts, warnings }}
      title={[r.name, ...hidden].join('\n')} details={details.length > 0 && <div className="split-details small">{details.map(([name, value], n) => <div key={n}><span className="muted">{name}</span><span>{value}</span></div>)}</div>} />;
    if (display === SMALL) {
      const { marks, hidden } = marksOf(i, {
        signal: r.lastSignal && `Last signal: ${side} ${ago(r.lastSignalAt, d.now)}`, bot: Object.entries(i.paused ? { on } : bots).flatMap(([state, grans]) => (grans ? `Bot ${state} · ${grans.join(' ')}` : [])).join(', '),
        agents: r.agents.length ? `Agents: ${r.agents.map(agentText).join('; ')}` : '', trades: trades ? `Closed trades: ${trades}` : '',
      });
      return row(marks.map((m) => <Fragment key={m}>{parts[m]}</Fragment>), d.warnings(r, 'attention', 'Agent needs attention'), hidden);
    }
    if (display.tiles) return row(<>{parts.stopped}{parts.bot}</>, d.warnings(r, 'attention'), [], ([
      ...papers.map((p) => ['Paper position', paperValue(p)]), ['Last signal', parts.signal],
      ['Closed trades', trades && <span key="trades" className={`num ${r.realized >= 0 ? 'good-t' : 'bad-t'}`}>{trades}</span>], ...r.agents.map((a) => ['Agent', agentText(a)]),
    ] as [string, ReactNode][]).filter(([, value]) => value));
    return row(<>{parts.paper}{parts.stopped}{parts.bot}{parts.signal}{agents > 0 && <span className="muted">{agents} {agents === 1 ? 'agent' : 'agents'}</span>}</>, d.warnings(r, 'notice'));
  };
  const items = (list: Ranked[]) => list.map((i) => item(i));
  // the role stays in the markup, because WebKit hides a list without bullets from VoiceOver
  // the key starts each row anew in another view, so a row that was near the screen only in "Slim" asks for no candles in "Rows"
  const byLine = query ? ' by-line' : ''; // a late match of a search changes nothing that already shows
  const lines = (content: ReactNode, look = display.id) => <ul key={look} className={`split-lines ${look}${byLine}`} role="list">{content}</ul>;
  const wall = (content: ReactNode) => <ul key={display.id} className={`wall ${display.id}${byLine}`} role="list">{content}</ul>;
  const stops = list.filter((i) => i.stopped && (i.folded || onlyStopped(i))).length; // 0 while the line rests and its prices are back
  const needs = (list: Ranked[]) => {
    const paper = lonePaper.map((p) => <li key={`paper ${p.id}`} className="split-row"><Link href="/portfolio"><strong>{p.instrument}</strong><span className="split-facts small">{paperText(p)}</span></Link></li>);
    const agents = loneAgents.map((p) => <li key={`agent ${p.id}`} className="split-row"><Link href={`/positions/${p.id}`}><strong>{p.instrument}</strong><span className="split-facts notice">{AGENT_NEEDS_YOU}</span></Link></li>);
    const stopped = folded && <li className="split-row"><span className="notice">{stops ? `Price data stopped for ${stops} instrument${stops > 1 ? 's' : ''}` : t('Price data is back')}</span></li>;
    // what has no tile stands above the tiles as lines of "Slim"
    if (display.tiles) return <>{(loneCount > 0 || folded) && lines(<>{paper}{agents}{stopped}</>, 'slim')}{list.length > 0 && wall(items(list))}</>;
    return lines(<>{items(list.filter((i) => i.rank === PAPER))}{paper}{items(list.filter((i) => i.rank === ATTENTION))}{agents}{stopped}{items(list.filter((i) => i.rank > ATTENTION))}</>);
  };
  const head = (s: (typeof sections)[number]) => <h3 className={s === needy ? 'needy' : undefined}>{s.name} {s.count}{s.above > 0 && `, ${s.above} above`}</h3>;
  const section = (s: (typeof sections)[number], content: ReactNode) => <section key={s.name} aria-label={s.name}>{head(s)}{content}</section>;
  const swings = swing.length > 0 && !query && view.id === 'all' && <section aria-label="Swing trades" className="small"><h3>Swing trades</h3><div className="split-swing">{swing}</div></section>;

  return <main className="wrap low-top desk-page split-desk">
    <Anchor choice={choice} />
    <h1 className="sr-only">Desk</h1>
    <div className="split-top"><div className="system" role="status">{!d.healthy && d.statusText}</div>{d.errors}</div>
    <div className="split-side">
      <div className="split-account small">{d.modeChip}
        {d.equity !== undefined && <span>Equity <strong className="num">{d.equity.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}</strong></span>}
        {d.realized}{d.readAt > 0 && <span className="muted">Updated {when(d.readAt, TIME)}</span>}
        <div className="system">{d.healthy && d.statusText}</div></div>
      {/* a narrow page hides the buttons and shows the select, but the copilot always presses the buttons */}
      <div className="split-views" role="group" aria-label="Market" data-copilot="Market">
        {views.map((v) => <button key={v.id} type="button" value={v.id} className={v.sub ? 'sub' : undefined} aria-pressed={!query && v === view} onClick={() => pick(v.id)}>
          <span>{v.name}{v.id === 'all' && need > 0 && <small>{needText}</small>}</span><span className="num">{d.rows && of(v).length}</span></button>)}
      </div>
    </div>
    <div className="split-list" ref={box}>
      <div className="split-title"><h2>{query ? 'All instruments' : `${view.name}${mine ? ', only mine' : ''}`}</h2>
        {/* a search has an entry of its own, because a choice of the entry that is already selected fires no change */}
        <select className="category" aria-label="Category" value={query ? '' : view.id} onChange={(e) => pick(e.target.value)}>{query && <option value="" hidden>All instruments</option>}{views.map((v) => <option key={v.id} value={v.id}>{v.sub && '\u2003'}{v.name}{d.rows && ` (${of(v).length})`}</option>)}</select>
        {d.finder(counter ? 'Find' : undefined) /* beside the counter a narrow head has no room for the long hint */}
        {counter && <button type="button" className="ghost" onClick={showAll}>{needText}</button>}
        {display.bars > 0 && d.candles(`${display.bars} bars, ${spanText(d.gran, display.bars)}`)}
        {waits && <button type="button" className="update" onClick={(e) => { if (e.detail) use.over = false; /* a key leaves the pointer where it is */ setKept(fresh); }}>{t('Update the order')}</button>}
        {/* the width of the page shows one of the two forms */}
        <div className="seg" role="group" aria-label="View">{DISPLAYS.map((v) => <button key={v.id} type="button" aria-pressed={v === display} onClick={() => show(v.id)}>{v.name}</button>)}</div>
        <label className="small muted view-select"><span>View </span><select aria-label="View" value={display.id} onChange={(e) => show(e.target.value)}>{DISPLAYS.map((v) => <option key={v.id} value={v.id}>{v.name}</option>)}</select></label>
        <label className="switch"><input type="checkbox" data-copilot="Only with a bot or agent" checked={mine} onChange={(e) => only(e.target.checked)} /> Mine</label></div>
      <p className="split-notice" role="status" style={notice === kept.notice ? undefined : { visibility: 'hidden' }}>{kept.notice}</p>
      {d.foundLine(list.length)}
      {d.loading}
      {needy && section(needy, needs(needy.items))}
      {swings}
      {!display.tiles ? others.map((s) => section(s, lines(items(s.items)))) : others.length > 0 && wall(others.flatMap((s) => s.items.map((i, n) => item(i, n === 0 && head(s)))))}
      {!sections.length && list.length > 0 && (display.tiles ? wall : lines)(items(list))}
      {d.rows && !query && !sections.length && !list.length && <div className="empty">{!rows.length ? d.noRows : mine && d.bots?.size === 0 && !now.all.some(isMine) ? 'You have no favourites and no bots yet.' : 'No instruments match these filters.'}
        {rows.length > 0 && <p><button type="button" onClick={showAll}>Show all instruments</button></p>}</div>}
    </div>
  </main>;
}
