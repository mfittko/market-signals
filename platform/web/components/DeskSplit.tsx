'use client';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Fragment, useEffect, useState, type ReactNode } from 'react';
import { money, noSignals, type DeskRow, type Health, type ShadowPosition } from '@/lib/api';
import { BotBadge, type Grans } from '@/lib/bots';
import { AGENT_NEEDS_YOU, ATTENTION, findItems, isMine, marksOf, needCount, PAPER, rankItems, readText, sectionsOf, shortName, viewsOf, type Mark, type Ranked, type View } from '@/lib/desk-order';
import { barMs } from '@/lib/forming-bar';
import { priceStopped } from '@/lib/health-text';
import { mergeMatches, type useInstrumentSearch } from '@/lib/instrument-search';
import { liveTitle, useLivePrice } from '@/lib/live-price';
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
  const [chosen, setChosen] = useState('all');
  const [mine, setMine] = useState(false);
  const [displayId, setDisplayId] = useState(() => d.load(DISPLAY_KEY));
  const display = DISPLAYS.find((v) => v.id === displayId) ?? ROWS;
  const show = (id: string) => { setDisplayId(id); d.save(DISPLAY_KEY, id); };
  const href = (r: DeskRow) => d.href(r, display.bars ? d.gran : undefined); // the chart opens in the timeframe that the list shows
  const rows = d.rows ?? [], { found, clear, opened } = d.search, { query } = found;
  const attention = d.agentPositions.filter((p) => p.needsAttention);
  const all = rankItems(rows.map((row) => {
    const { symbol } = row, paused = d.pausedGrans(symbol).length > 0, at = row.lastSignal && row.lastSignalAt ? timeMs(row.lastSignalAt) : 0;
    return {
      row, paper: d.paperPositions.some((p) => p.instrument === symbol), attention: attention.some((p) => p.instrument === symbol),
      stopped: priceStopped(row, d.faults), paused, signalAt: d.now - at < HOUR_MS ? at : 0, favourite: d.favs.indexOf(symbol), used: !!d.isActive(row) || paused,
    };
  }));
  // the positions whose instrument is not in the list, for example because the answer of the api is not complete
  const lone = <P extends { instrument: string }>(list: P[]) => (d.loading ? [] : list.filter((p) => !rows.some((r) => r.symbol === p.instrument)));
  const lonePaper = lone(d.paperPositions), loneAgents = lone(attention), loneCount = lonePaper.length + loneAgents.length;

  const views = viewsOf(rows), view = views.find((v) => v.id === chosen) ?? views[0];
  const of = (v: View) => all.filter((i) => v.has(i.row) && (!mine || isMine(i)));
  const list = query ? mergeMatches(findItems(all, query).map((i) => i.row.symbol), found).flatMap((s) => all.filter((i) => i.row.symbol === s)) : of(view);
  const sections = query || view.id !== 'all' ? [] : sectionsOf(list, loneCount);
  const need = needCount(all, loneCount), needText = `${need} need${need === 1 ? 's' : ''} you`;
  const counter = need > 0 && (!!query || view.id !== 'all' || mine);
  const pick = (id: string) => { setChosen(id); clear(); };
  const only = (on: boolean) => { setMine(on); clear(); };
  // the button that calls this goes away, so the focus moves to a control that stays
  const showAll = () => { pick('all'); setMine(false); document.querySelector<HTMLInputElement>('.split-title [type=checkbox]')?.focus(); };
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
  const folded = list.filter((i) => i.folded).length;
  const needs = (list: Ranked[]) => {
    const paper = lonePaper.map((p) => <li key={`paper ${p.id}`} className="split-row"><Link href="/portfolio"><strong>{p.instrument}</strong><span className="split-facts small">{paperText(p)}</span></Link></li>);
    const agents = loneAgents.map((p) => <li key={`agent ${p.id}`} className="split-row"><Link href={`/positions/${p.id}`}><strong>{p.instrument}</strong><span className="split-facts notice">{AGENT_NEEDS_YOU}</span></Link></li>);
    const stopped = folded > 0 && <li className="split-row"><span className="notice">Price data stopped for {folded} instrument{folded > 1 && 's'}</span></li>;
    // what has no tile stands above the tiles as lines of "Slim"
    if (display.tiles) return <>{(loneCount > 0 || folded > 0) && lines(<>{paper}{agents}{stopped}</>, 'slim')}{list.length > 0 && wall(items(list))}</>;
    return lines(<>{items(list.filter((i) => i.rank === PAPER))}{paper}{items(list.filter((i) => i.rank === ATTENTION))}{agents}{stopped}{items(list.filter((i) => i.rank > ATTENTION))}</>);
  };
  const needy = sections.find((s) => s.name === 'Needs you'), others = sections.filter((s) => s !== needy);
  const head = (s: (typeof sections)[number]) => <h3 className={s === needy ? 'needy' : undefined}>{s.name} {s.count}{s.above > 0 && `, ${s.above} above`}</h3>;
  const section = (s: (typeof sections)[number], content: ReactNode) => <section key={s.name} aria-label={s.name}>{head(s)}{content}</section>;
  const swing = !!d.swingLines?.length && !query && view.id === 'all' && <section aria-label="Swing trades" className="small"><h3>Swing trades</h3><div className="split-swing">{d.swingLines}</div></section>;
  const notice = d.lost ? '' : readText(d.reads, !query && !need && d.healthy);

  return <main className="wrap low-top desk-page split-desk">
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
    <div className="split-list">
      <div className="split-title"><h2>{query ? 'All instruments' : `${view.name}${mine ? ', only mine' : ''}`}</h2>
        {/* a search has an entry of its own, because a choice of the entry that is already selected fires no change */}
        <select className="category" aria-label="Category" value={query ? '' : view.id} onChange={(e) => pick(e.target.value)}>{query && <option value="" hidden>All instruments</option>}{views.map((v) => <option key={v.id} value={v.id}>{v.sub && '\u2003'}{v.name}{d.rows && ` (${of(v).length})`}</option>)}</select>
        {d.finder(counter ? 'Find' : undefined) /* beside the counter a narrow head has no room for the long hint */}
        {counter && <button type="button" className="ghost" onClick={showAll}>{needText}</button>}
        {display.bars > 0 && d.candles(`${display.bars} bars, ${spanText(d.gran, display.bars)}`)}
        {/* the width of the page shows one of the two forms */}
        <div className="seg" role="group" aria-label="View">{DISPLAYS.map((v) => <button key={v.id} type="button" aria-pressed={v === display} onClick={() => show(v.id)}>{v.name}</button>)}</div>
        <label className="small muted view-select"><span>View </span><select aria-label="View" value={display.id} onChange={(e) => show(e.target.value)}>{DISPLAYS.map((v) => <option key={v.id} value={v.id}>{v.name}</option>)}</select></label>
        <label className="switch"><input type="checkbox" data-copilot="Only with a bot or agent" checked={mine} onChange={(e) => only(e.target.checked)} /> Mine</label></div>
      <p className="split-notice" role="status">{notice}</p>
      {d.foundLine(list.length)}
      {d.loading}
      {needy && section(needy, needs(needy.items))}
      {swing}
      {!display.tiles ? others.map((s) => section(s, lines(items(s.items)))) : others.length > 0 && wall(others.flatMap((s) => s.items.map((i, n) => item(i, n === 0 && head(s)))))}
      {!sections.length && list.length > 0 && (display.tiles ? wall : lines)(items(list))}
      {d.rows && !query && !sections.length && !list.length && <div className="empty">{!rows.length ? d.noRows : mine && d.bots?.size === 0 && !all.some(isMine) ? 'You have no favourites and no bots yet.' : 'No instruments match these filters.'}
        {rows.length > 0 && <p><button type="button" onClick={showAll}>Show all instruments</button></p>}</div>}
    </div>
  </main>;
}
