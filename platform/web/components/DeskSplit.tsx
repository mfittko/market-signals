'use client';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useEffect, useState, type ReactNode } from 'react';
import { money, noSignals, type DeskRow, type Health, type ShadowPosition } from '@/lib/api';
import { BotBadge, type Grans } from '@/lib/bots';
import { ATTENTION, findItems, isMine, needCount, PAPER, rankItems, readText, sectionsOf, shortName, viewsOf, type Ranked, type View } from '@/lib/desk-order';
import { barMs } from '@/lib/forming-bar';
import { priceStopped } from '@/lib/health-text';
import { mergeMatches, type useInstrumentSearch } from '@/lib/instrument-search';
import { liveTitle, useLivePrice } from '@/lib/live-price';
import { oldPrice, oldTrade, timeMs, when } from '@/lib/time';
import { MiniCandles } from '@/components/MiniCandles';
import { Ago } from '@/components/ui';

export type PaperPosition = { id: number; instrument: string; side: string; unrealized: number };
const HOUR_MS = 3600_000;
const TIME = { month: undefined, day: undefined };
// The views of the list. The id is the stored value and the class of the list, and a view without bars shows no candles.
const ROWS = { id: 'rows', name: 'Rows', bars: 72 }, DISPLAYS = [{ id: 'slim', name: 'Slim', bars: 0 }, ROWS], DISPLAY_KEY = 'ms-desk-view';
const CHART_PX = 56;
const spanText = (gran: string, bars: number) => { const hours = bars * barMs(gran)! / HOUR_MS; return hours < 48 ? `${hours} h` : `${hours / 24} d`; };

// One instrument in each view: globals.css arranges the same parts. One tick gives the price and moves the last candle.
function Row({ r, href, star, facts, warnings, gran, bars }: { r: DeskRow; href: string; gran: string; bars: number } & Record<'star' | 'facts' | 'warnings', ReactNode>) {
  const { ref, near, p, closed } = useLivePrice(r.slug), now = Date.now(), { lead, second } = shortName(r);
  // an old OANDA price also shows its time, because the api gives the last one at any time; only a fund or a stock says that its market is closed
  const old = p && (noSignals(r.symbol) ? oldTrade(r.symbol, p.time, now) : oldPrice(p.time, now));
  return <li className="split-row">
    {star}
    <Link href={href} title={r.name}>
      <span className="split-name"><strong>{lead}</strong><span className="comma">, </span><span className="muted">{second}</span></span>
      <span ref={ref} className={`num split-price${p && !old ? '' : ' muted'}`} title={p && !old ? liveTitle(p) : undefined}>
        {p ? p.mid : closed ? 'Market closed' : '–'}{old && <span className="small">{old}</span>}</span>
      {bars > 0 && <div className="split-chart"><MiniCandles slug={r.slug} gran={gran} near={near} height={CHART_PX} bars={bars} price={p} /></div>}
      <span className="split-facts small">{facts}</span>
    </Link>
    <div className="warnings">{warnings}</div>
  </li>;
}

const paperText = (p: PaperPosition) => <span key={p.id}>Paper {p.side} <strong className={`num ${p.unrealized >= 0 ? 'good-t' : 'bad-t'}`}>{money(p.unrealized)}</strong></span>;

type Props = {
  rows: DeskRow[] | null; favs: string[]; bots: Map<string, Grans> | null; isActive: (r: DeskRow) => boolean | undefined; pausedGran: (symbol: string) => string | undefined;
  faults: Health['degraded']; agentPositions: ShadowPosition[]; paperPositions: PaperPosition[]; now: number; lost: boolean; healthy: boolean; reads: [string, boolean | undefined][];
  search: ReturnType<typeof useInstrumentSearch>; foundLine: (matches: number) => ReactNode;
  href: (r: DeskRow, gran?: string) => string; star: (r: DeskRow) => ReactNode; warnings: (r: DeskRow, look: string) => ReactNode;
  load: (key: string) => string | null; save: (key: string, value: string) => void; gran: string; candles: (note: string) => ReactNode;
  equity?: number; readAt: number; swingLines?: ReactNode[]; noRows: string;
} & Record<'finder' | 'loading' | 'errors' | 'modeChip' | 'realized' | 'statusText', ReactNode>;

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
    const { symbol } = row, at = row.lastSignal && row.lastSignalAt ? timeMs(row.lastSignalAt) : 0;
    return {
      row, paper: d.paperPositions.some((p) => p.instrument === symbol), attention: attention.some((p) => p.instrument === symbol),
      stopped: priceStopped(row, d.faults), paused: !!d.pausedGran(symbol), signalAt: d.now - at < HOUR_MS ? at : 0, favourite: d.favs.indexOf(symbol), used: !!d.isActive(row) || !!d.pausedGran(symbol),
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
  const pick = (id: string) => { setChosen(id); clear(); };
  const only = (on: boolean) => { setMine(on); clear(); };
  // the button that calls this goes away, so the focus moves to a control that stays
  const showAll = () => { pick('all'); setMine(false); document.querySelector<HTMLInputElement>('.split-title [type=checkbox]')?.focus(); };
  useEffect(() => { if (opened && list[0]) router.push(href(list[0].row)); }, [opened]); // only for Enter, so a later read opens nothing

  const item = (i: Ranked) => {
    const r = i.row, agents = r.agents.filter((a) => a.enabled).length, buy = r.lastSignal === 'buy', paused = d.pausedGran(r.symbol);
    return <Row key={r.symbol} {...{ r, href: href(r), gran: d.gran, bars: display.bars, star: d.star(r), warnings: d.warnings(r, 'notice') }} facts={<>
      {d.paperPositions.filter((p) => p.instrument === r.symbol).map(paperText)}
      {i.stopped && <span className="pill warn">Price data stopped</span>}
      {/* the health also names a paused bot while the settings could not be read */}
      <BotBadge grans={d.bots?.get(r.symbol) ?? (paused ? { paused: [paused] } : undefined)} />
      {r.lastSignal && <span className="signal"><span className={buy ? 'good-t' : 'bad-t'}><span aria-hidden="true">{buy ? '▲' : '▼'}</span> {buy ? 'Buy' : 'Sell'}</span> <span className="muted"><Ago iso={r.lastSignalAt} /></span></span>}
      {agents > 0 && <span className="muted">{agents} {agents === 1 ? 'agent' : 'agents'}</span>}
    </>} />;
  };
  // the role stays in the markup, because WebKit hides a list without bullets from VoiceOver
  // the key starts each row anew in another view, so a row that was near the screen only in "Slim" asks for no candles in "Rows"
  const lines = (content: ReactNode) => <ul key={display.id} className={`split-lines ${display.id}${query ? ' by-line' : ''}`} role="list">{content}</ul>;
  const folded = list.filter((i) => i.folded).length;
  const needs = (items: Ranked[]) => lines(<>
    {items.filter((i) => i.rank === PAPER).map(item)}
    {lonePaper.map((p) => <li key={`paper ${p.id}`} className="split-row"><Link href="/portfolio"><strong>{p.instrument}</strong><span className="split-facts small">{paperText(p)}</span></Link></li>)}
    {items.filter((i) => i.rank === ATTENTION).map(item)}
    {loneAgents.map((p) => <li key={`agent ${p.id}`} className="split-row"><Link href={`/positions/${p.id}`}><strong>{p.instrument}</strong><span className="split-facts notice">Agent position needs attention: open it</span></Link></li>)}
    {folded > 0 && <li className="split-row"><span className="notice">Price data stopped for {folded} instrument{folded > 1 && 's'}</span></li>}
    {items.filter((i) => i.rank > ATTENTION).map(item)}
  </>);
  const needy = sections.find((s) => s.name === 'Needs you');
  const section = (s: (typeof sections)[number], content: ReactNode) => <section key={s.name} aria-label={s.name}><h3 className={s === needy ? 'needy' : undefined}>{s.name} {s.count}{s.above > 0 && `, ${s.above} above`}</h3>{content}</section>;
  const swing =!!d.swingLines?.length && !query && view.id === 'all' && <section aria-label="Swing trades" className="small"><h3>Swing trades</h3><div className="split-swing">{d.swingLines}</div></section>;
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
        {d.finder}
        {need > 0 && (query || view.id !== 'all' || mine) && <button type="button" className="ghost" onClick={showAll}>{needText}</button>}
        {display.bars > 0 && d.candles(`${display.bars} bars, ${spanText(d.gran, display.bars)}`)}
        {/* the width of the page shows one of the two forms */}
        <div className="seg" role="group" aria-label="View">{DISPLAYS.map((v) => <button key={v.id} type="button" aria-pressed={v === display} onClick={() => show(v.id)}>{v.name}</button>)}</div>
        <label className="small muted view-select">View <select value={display.id} onChange={(e) => show(e.target.value)}>{DISPLAYS.map((v) => <option key={v.id} value={v.id}>{v.name}</option>)}</select></label>
        <label className="switch"><input type="checkbox" data-copilot="Only with a bot or agent" checked={mine} onChange={(e) => only(e.target.checked)} /> Mine</label></div>
      <p className="split-notice" role="status">{notice}</p>
      {d.foundLine(list.length)}
      {d.loading}
      {needy && section(needy, needs(needy.items))}
      {swing}
      {sections.filter((s) => s !== needy).map((s) => section(s, lines(s.items.map(item))))}
      {!sections.length && list.length > 0 && lines(list.map(item))}
      {d.rows && !query && !sections.length && !list.length && <div className="empty">{!rows.length ? d.noRows : mine && d.bots?.size === 0 && !all.some(isMine) ? 'You have no favourites and no bots yet.' : 'No instruments match these filters.'}
        {rows.length > 0 && <p><button type="button" onClick={showAll}>Show all instruments</button></p>}</div>}
    </div>
  </main>;
}
