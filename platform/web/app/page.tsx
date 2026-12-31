'use client';
import Link from 'next/link';
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { api, money, type ApiError, type DeskRow, type Health, type ShadowPosition } from '@/lib/api';
import { ContractError, deskSchema, swingSchema, type Swing, type SwingTrade } from '@/lib/contract';
import { priceStopped, systemStatus } from '@/lib/health-text';
import { useLive, useNow } from '@/lib/live';
import { oldTrade, when } from '@/lib/time';
import { BotBadge, useActiveBots } from '@/lib/bots';
import { Ago, Card, Loading, ModeChip } from '@/components/ui';
import { MiniCandles } from '@/components/MiniCandles';

const GRANS = ['M1', 'M5', 'M15', 'M30', 'H1', 'H4'];
// Tile size: minimum tile width in the grid and candle strip height.
const SIZES: Record<string, { min: number; candles: number }> = { S: { min: 220, candles: 32 }, M: { min: 300, candles: 44 }, L: { min: 440, candles: 80 } };
const LIST = 'List', VIEWS = [...Object.keys(SIZES), LIST];
const SEARCH_WAIT_MS = 200;
const GRAN_KEY = 'ms-desk-gran', SIZE_KEY = 'ms-desk-size', FAV_KEY = 'ms-desk-favs', ACTIVE_KEY = 'ms-desk-active';

// Per-browser Desk preferences. shortcut: localStorage only, so favourites do not follow you to another browser; move to settings if that matters.
const load = (k: string) => { try { return localStorage.getItem(k); } catch { return null; } };
const save = (k: string, v: string) => { try { localStorage.setItem(k, v); } catch { /* private window */ } };

// True while the element with this ref is on the screen or at most 200 px above or below it.
function useNear() {
  const [near, setNear] = useState(false);
  const ref = useCallback((el: HTMLElement | null) => {
    if (!el) return;
    const seen = new IntersectionObserver((entries) => setNear(entries[entries.length - 1].isIntersecting), { rootMargin: '200px 0px' });
    seen.observe(el);
    return () => seen.disconnect();
  }, []);
  return { ref, near };
}

// Latest live price for one Desk card or row, polled every 2 s while it is near and the tab is visible, like the instrument page.
// The ref belongs to the element that holds the price, which stays in the page without a price too.
// Green or red shows the direction of the last change; the first colour compares with the api's previous different mid. A failed poll hides the price.
// shortcut: one poll per near card, and the others ask nothing; the api caches 1 s per instrument, add a batch endpoint if many are near at once.
const PRICE_POLL_MS = 2000;
type Tick = { mid: number; dir: number; time: string | null };
function useLivePrice(slug: string) {
  const { ref, near } = useNear();
  const [p, setP] = useState<Tick | null>(null);
  const [closed, setClosed] = useState(false); // only a market with a calendar says so
  useEffect(() => {
    if (!near) return;
    setP(null); // the price from before the return can be old, and a request that hangs would leave it there
    let dead = false, busy = false;
    const pull = async () => {
      // one pull at a time, so an older response never lands after a newer one
      if (busy || document.visibilityState !== 'visible') return;
      busy = true;
      try {
        const r = await api<{ mid: number; prevMid?: number | null; time?: string | null }>(`/instruments/${slug}/price`);
        // the first colour comes from the api's previous different mid; later ones from this card's own last mid
        if (dead || !Number.isFinite(r.mid)) return;
        setClosed(false);
        setP((o) => ({ mid: r.mid, time: r.time ?? null, dir: Math.sign(r.mid - (o?.mid ?? r.prevMid ?? r.mid)) || (o?.dir ?? 0) }));
      } catch (e) { if (!dead) { setP(null); setClosed((e as ApiError).code === 'market_closed'); } }
      finally { busy = false; }
    };
    void pull();
    const t = setInterval(pull, PRICE_POLL_MS);
    document.addEventListener('visibilitychange', pull); // a returning tab refreshes at once instead of showing the old mid
    return () => { dead = true; clearInterval(t); document.removeEventListener('visibilitychange', pull); };
  }, [slug, near]);
  return { ref, near, p, closed };
}

const tone = (dir: number) => (dir > 0 ? 'good-t' : dir < 0 ? 'bad-t' : '');

// An old last trade is grey and shows its time, a newer price has the time in its tooltip.
function priceLook(symbol: string, p: Tick) {
  const old = oldTrade(symbol, p.time, Date.now());
  return {
    look: old ? 'muted old' : tone(p.dir), title: old ? undefined : p.time ? `Live price, ${when(p.time)}` : 'Live price',
    text: old ? <>{p.mid} <span className="small">{old}</span></> : p.mid,
  };
}

function ListPrice({ r }: { r: DeskRow }) {
  const { ref, p, closed } = useLivePrice(r.slug);
  const shown = p && priceLook(r.symbol, p);
  return <span ref={ref} className={shown ? `num mid ${shown.look}` : 'mid muted'} title={shown?.title}>{shown ? shown.text : closed ? 'Market closed' : '–'}</span>;
}

const lastSignal = (r: DeskRow) => (r.lastSignal ? <>Last signal <strong>{r.lastSignal}</strong> <Ago iso={r.lastSignalAt} /></> : 'No signals');

// Symbol, latest tick and candle strip of one card. The same tick moves the strip's forming candle, so price and strip agree.
function LiveRow({ r, gran, height }: { r: DeskRow; gran: string; height: number }) {
  const { ref, near, p, closed } = useLivePrice(r.slug);
  const shown = p && priceLook(r.symbol, p);
  return <>
    <div ref={ref} className="row small live"><span className="muted">{r.symbol}</span>
      {closed && <span className="muted">Market closed</span>}
      {shown && <span className={`num price ${shown.look}`} title={shown.title}>{shown.text}</span>}</div>
    <MiniCandles slug={r.slug} gran={gran} near={near} height={height} price={p} />
  </>;
}

function SwingLine({ t }: { t: SwingTrade }) {
  const day = new Date(t.entryTime).toLocaleDateString('en-GB', { weekday: 'short', day: 'numeric', month: 'short' }).replace(',', '');
  // round first, so a tiny loss does not show as −0.0%
  const pct = t.entryPrice && t.price ? Math.round((t.price / t.entryPrice - 1) * 1000) / 10 : null;
  return <div>Swing: {t.instrument.split('/')[0]} long since {day}, {pct === null ? 'price unavailable'
    : <span className={`num ${pct > 0 ? 'good-t' : pct < 0 ? 'bad-t' : ''}`} title="Price change since the entry, before costs">{pct >= 0 ? '+' : '−'}{Math.abs(pct).toFixed(1)}%</span>}</div>;
}

// The positions of a route, read again on each change of refresh. Empty before the first good answer. A failed read keeps
// the last list, and an answer without a list counts as a failed read.
function usePositions<T>(path: string, pick: (body: any) => T[] | undefined, refresh: string) {
  const [list, setList] = useState<T[]>([]);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let dead = false;
    api(path).then((body) => {
      const read = pick(body);
      if (dead) return;
      if (read) setList(read);
      setFailed(!read);
    }).catch(() => { if (!dead) setFailed(true); });
    return () => { dead = true; };
  }, [path, refresh]);
  return { list, failed, setFailed };
}

type PaperPosition = { id: number; instrument: string; side: string; unrealized: number };
const LOST_AFTER_MS = 5000, READ_LIMIT_MS = 4000; // the limit ends each read before the next one starts

export default function Desk() {
  const [rows, setRows] = useState<DeskRow[] | null>(null);
  const [closed, setClosed] = useState({ realized: 0, trades: 0, wins: 0 });
  const [error, setError] = useState<string | null>(null);
  const [market, setMarket] = useState('all');
  const [active, setActive] = useState(true);
  const [gran, setGran] = useState('M5');
  const [size, setSize] = useState('M');
  const [favs, setFavs] = useState<string[]>([]);
  const box = useRef<HTMLInputElement>(null);
  const [text, setText] = useState('');
  const [query, setQuery] = useState(''); // the part of the text that the instruments follow
  useEffect(() => { const t = setTimeout(() => setQuery(text.trim().toLowerCase()), SEARCH_WAIT_MS); return () => clearTimeout(t); }, [text]);
  const locked = !!(text.trim() || query); // a search ignores the filters
  useEffect(() => {
    const g = load(GRAN_KEY), s = load(SIZE_KEY);
    if (g && GRANS.includes(g)) setGran(g);
    if (s && VIEWS.includes(s)) setSize(s);
    if (load(ACTIVE_KEY) === 'off') setActive(false);
    try { const f = JSON.parse(load(FAV_KEY) ?? '[]'); if (Array.isArray(f)) setFavs([...new Set(f.filter((x): x is string => typeof x === 'string'))]); } catch { /* bad value: no favourites */ }
  }, []);
  const pickGran = (g: string) => { setGran(g); save(GRAN_KEY, g); };
  const pickSize = (s: string) => { setSize(s); save(SIZE_KEY, s); };
  const pickActive = (on: boolean) => { setActive(on); save(ACTIVE_KEY, on ? 'on' : 'off'); };
  // Starring moves the tile to the other section and remounts it. A keyboard toggle moves focus to the star's new place;
  // a mouse toggle does not, because focusing scrolls the page away from where the user clicked.
  const refocus = useRef<string | null>(null);
  const toggleFav = (sym: string, keyboard: boolean) => { refocus.current = keyboard ? sym : null; setFavs((f) => { const n = f.includes(sym) ? f.filter((x) => x !== sym) : [...f, sym]; save(FAV_KEY, JSON.stringify(n)); return n; }); };
  useEffect(() => {
    if (refocus.current) document.querySelector<HTMLButtonElement>(`button[data-fav="${CSS.escape(refocus.current)}"]`)?.focus();
    refocus.current = null;
  }, [favs]);
  const { tick, connected } = useLive();
  // the server sets the stale label per /desk response, so refetch once a minute too: a stopped feed sends no run event
  const now = useNow(60000);
  // A refused event stream opens again only some seconds after the server is back, so without a stream a read of /health
  // decides, the first one 5 s after the drop or the page load.
  const [lost, setLost] = useState(false);
  useEffect(() => {
    if (connected) return setLost(false);
    let dead = false;
    const read = () => api('/health', { signal: AbortSignal.timeout(READ_LIMIT_MS) })
      .then(() => { if (!dead) setLost(false); }, () => { if (!dead) setLost(true); });
    const t = setInterval(read, LOST_AFTER_MS);
    return () => { dead = true; clearInterval(t); };
  }, [connected]);
  const minute = `${now} ${lost}`; // a lost connection reads everything again at once
  // undefined before the first answer, null after a failed read
  const [health, setHealth] = useState<Health | null>();
  const [mode, setMode] = useState<string>(); // constant for one api process, so a later failed read keeps it
  // The paused pairs of the last successful read. A failed read keeps them, so no tile moves and no link loses its timeframe.
  const [pausedPairs, setPausedPairs] = useState<string[]>([]);
  const pausedGran = (symbol: string) => pausedPairs.find((p) => p.startsWith(`${symbol}|`))?.split('|')[1];
  // A run event changes no health, so a tick reads it again only after a failed read.
  const healthFailed = useRef(false);
  const [healthRetry, setHealthRetry] = useState(0);
  useEffect(() => { if (healthFailed.current) setHealthRetry((n) => n + 1); }, [tick]);
  useEffect(() => {
    let dead = false;
    api<Health>('/health').then((h) => {
      if (dead) return;
      healthFailed.current = false;
      setHealth(h); setMode(h.mode); setPausedPairs((h.bots ?? []).filter((b) => b.pause).map((b) => b.combo));
    }).catch(() => { if (!dead) { healthFailed.current = true; setHealth(null); } });
    return () => { dead = true; };
  }, [minute, healthRetry]);

  useEffect(() => {
    let dead = false;
    api('/desk', undefined, deskSchema).then((d) => { if (!dead) { setRows(d.instruments); setClosed(d); setError(null); } })
      .catch((e) => { if (!dead) setError(e instanceof ContractError ? e.message : `Cannot reach the control plane: ${e instanceof Error ? e.message : String(e)}`); });
    return () => { dead = true; };
  }, [tick, minute]);
  // read apart from /desk, so a failure here leaves the instruments in place
  const [swing, setSwing] = useState<Swing | null>(null);
  useEffect(() => {
    let dead = false;
    api('/swing-trades', undefined, swingSchema).then((s) => { if (!dead) setSwing(s); })
      .catch(() => { if (!dead) setSwing({ trades: [], error: 'Swing trades unavailable: the console cannot load them.' }); });
    return () => { dead = true; };
  }, [tick, minute]);
  const { list: agentPositions, failed: agentsFailed, setFailed: setAgentsFailed } = usePositions<ShadowPosition>('/positions?status=open', (b) => b.positions, `${tick} ${minute}`);
  const { list: paperPositions, failed: paperFailed, setFailed: setPaperFailed } = usePositions<PaperPosition>('/portfolio', (b) => b.portfolio?.positions, `${tick} ${minute}`);
  // The failed reads of a lost connection are old when it ends. A layout effect clears them before the page shows them.
  useLayoutEffect(() => {
    if (!lost) { setError(null); setHealth((h) => h ?? undefined); setSwing((s) => (s?.error ? null : s)); setAgentsFailed(false); setPaperFailed(false); }
  }, [lost]);

  const markets = useMemo(() => ['all', ...Array.from(new Set((rows ?? []).map((r) => r.market)))], [rows]);
  const bots = useActiveBots(minute, tick); // a pause sends no run event
  // an open position stays in view after its bot or agent is switched off
  const isActive = (r: DeskRow) => bots?.has(r.symbol) || r.agents.some((a) => a.enabled)
    || agentPositions.some((p) => p.instrument === r.symbol && p.needsAttention) || paperPositions.some((p) => p.instrument === r.symbol);
  // Favourites ignore the filters and keep the order they were starred in; the filtered grid below leaves them out.
  // A favourite missing from /desk is skipped, not deleted: a partial response must not wipe stored favourites.
  const found = (r: DeskRow) => query.split(/\s+/).every((word) => `${r.name} ${r.symbol}`.toLowerCase().includes(word));
  const favRows = favs.map((s) => (rows ?? []).find((r) => r.symbol === s)).filter((r): r is DeskRow => !!r && found(r));
  const shown = (rows ?? []).filter((r) => !favs.includes(r.symbol) && (query ? found(r) : (market === 'all' || r.market === market) && (!active || isActive(r))));
  shown.sort((a, b) => Number(!!pausedGran(b.symbol)) - Number(!!pausedGran(a.symbol)));

  const href = (r: DeskRow, tileGran?: string) => { const g = pausedGran(r.symbol) ?? tileGran; return `/instruments/${r.slug}${g ? `?granularity=${encodeURIComponent(g)}` : ''}`; };
  // shortcut: in a tile it is a button inside the card link; preventDefault keeps the click from navigating. Split the card into link + actions if more buttons arrive.
  const star = (r: DeskRow) => {
    const fav = favs.includes(r.symbol);
    return <button type="button" data-fav={r.symbol} className={`fav${fav ? ' on' : ''}`} aria-pressed={fav} aria-label={fav ? `Remove ${r.name} from favourites` : `Add ${r.name} to favourites`}
      onClick={(e) => { e.preventDefault(); e.stopPropagation(); toggleFav(r.symbol, e.detail === 0); }}>{fav ? '★' : '☆'}</button>;
  };
  const stopped = (r: DeskRow) => priceStopped(r, health?.degraded) && <span className="pill warn">Price data stopped</span>;
  const warnings = (r: DeskRow, look: string) => agentPositions.filter((p) => p.instrument === r.symbol && p.needsAttention).map((p) => (
    <Link key={p.id} href={`/positions/${p.id}`} className={`${look} small`} title={`${r.name} ${p.granularity}`}>Agent position needs attention: open it</Link>
  ));

  const line = (r: DeskRow) => {
    const agents = r.agents.filter((a) => a.enabled).length;
    return <li key={r.symbol}>
      {star(r)}
      <Link href={href(r)} className="line">
        <strong>{r.name}</strong>
        <span className="symbol small muted">{r.symbol}</span>
        <ListPrice r={r} />
        <span className="signal small muted">{lastSignal(r)}</span>
        <span className="marks"><BotBadge grans={bots?.get(r.symbol)} />{agents > 0 && <span className="small muted">{agents} {agents === 1 ? 'agent' : 'agents'}</span>}{stopped(r)}</span>
      </Link>
      <div className="warnings">{warnings(r, 'notice')}</div>
    </li>;
  };

  const tile = (r: DeskRow) => {
    const stop = stopped(r);
    // the position links stand outside the card, because the whole card is one link
    return <div className="tile" key={r.symbol}>
      <Link href={href(r, gran)} className="card inst">
        <div className="row"><h3>{r.name}</h3>
          <span className="marks"><span className="bots"><BotBadge grans={bots?.get(r.symbol)} /></span>{star(r)}</span></div>
        <LiveRow r={r} gran={gran} height={SIZES[size].candles} />
        {stop && <div>{stop}</div>}
        {paperPositions.filter((p) => p.instrument === r.symbol).map((p) => (
          <div className="row small" key={p.id}><span className="muted">Open paper position</span>
            <strong className="num">{p.side} <span className={p.unrealized >= 0 ? 'good-t' : 'bad-t'}>{money(p.unrealized)}</span></strong></div>
        ))}
        <div className="row small">
          <span className="muted">Closed trades</span>
          <span className={`num ${!r.trades ? 'muted' : r.realized >= 0 ? 'good-t' : 'bad-t'}`}>{r.trades ? `${money(r.realized)} · ${r.wins}/${r.trades} won` : 'no trades yet'}</span>
        </div>
        <div className="small muted">{lastSignal(r)}</div>
        <div className="tools">
          {r.agents.length === 0 && <span className="muted small">No agents</span>}
          {r.agents.map((a) => (
            <span className="tool" key={a.id} title={`${a.runtime}${a.strategy ? ` · ${a.strategy}` : ''}`}>
              {a.name} · {a.granularity}{a.enabled ? '' : ' · off'}
            </span>
          ))}
        </div>
      </Link>
      {warnings(r, 'attention')}
    </div>;
  };
  // the role stays in the markup, because WebKit hides a list without bullets from VoiceOver
  const show = (list: DeskRow[]) => (size === LIST ? <ul className="lines" role="list">{list.map(line)}</ul>
    : <div className="inst-grid" style={{ gridTemplateColumns: `repeat(auto-fill, minmax(min(${SIZES[size].min}px, 100%), 1fr))` }}>{list.map(tile)}</div>);
  const matches = favRows.length + shown.length;

  // they stand above the tiles or, on a phone, below them; globals.css hides the other copy
  const controls = <>
    <span className="small muted">Tiles</span>
    <div className="seg" role="group" aria-label="Tile size">
      {VIEWS.map((s) => <button key={s} aria-pressed={size === s} onClick={() => pickSize(s)}>{s}</button>)}
    </div>
    {size !== LIST && <label className="small muted">Candles <select value={gran} onChange={(e) => pickGran(e.target.value)} aria-label="Candle resolution">{GRANS.map((g) => <option key={g}>{g}</option>)}</select></label>}
  </>;
  // one message for one cause: a lost connection explains a failed /desk read, and that explains the other failed reads
  const status = systemStatus(lost, health, rows, now, agentsFailed || paperFailed);

  return (
    <main className="wrap low-top desk-page">
      <div className="top"><div className="left"><h1>Desk</h1>{(mode || health !== undefined) && <ModeChip mode={mode} />}
        {rows && closed.trades > 0 && <Link href="/portfolio" className="small realized muted" title="Closed paper trades, including the previous bot versions">Realized <span className={closed.realized >= 0 ? 'good-t' : 'bad-t'}>{money(closed.realized)}</span><span className="won"> · {closed.wins} of {closed.trades} trades won</span></Link>}</div>
        <div className="left finder">
          {/* the search is no typed text of the page, so its input event stays away from the copilot */}
          {rows && <input ref={box} type="text" className="find" placeholder="Find an instrument" aria-label="Find an instrument" autoComplete="off" autoCorrect="off" value={text}
            onInput={(e) => e.stopPropagation()} onChange={(e) => setText(e.target.value)} onKeyDown={(e) => { if (e.key === 'Escape') setText(''); }} />}
          <div className="left controls">{controls}</div></div>
        {(lost || !error) && <div className="system" role="status">
          {status && (status.ok ? <Link href="/runs" className="good-t"><span className="dot" aria-hidden="true" />{status.lines[0]}</Link>
            : <div className="msg err"><div>{status.lines.map((line) => <div key={line}>{line}</div>)}</div>{health?.oandaOff && <Link href="/settings#providers">Open Settings</Link>}<Link href="/runs">Open Runs</Link></div>)}
        </div>}
      </div>
      {error && !lost && <div className="msg err" role="alert" style={{ marginBottom: 16 }}>{error}</div>}
      {swing?.error && !error && !lost && <div className="msg err" role="alert" style={{ marginBottom: 16 }}>{swing.error}</div>}
      {!!swing?.trades.length && <section aria-label="Swing trades" className="small" style={{ marginBottom: 16 }}>{swing.trades.map((t) => <SwingLine key={t.instrument + t.entryTime} t={t} />)}</section>}
      {!rows ? !error && !lost && <Loading /> : <>
        <div className="found"><span role="status">{query && (matches === 0 ? 'No instrument matches.' : `${matches} ${matches === 1 ? 'match' : 'matches'}`)}</span>
          {query && matches === 0 && <Link href="/settings#providers">Add a US stock or fund by its ticker</Link>}
          {query && <button type="button" className="ghost" onClick={() => { setText(''); box.current?.focus(); }}>Clear search</button>}</div>
        {favRows.length > 0 && <section aria-label="Favourites" style={{ marginBottom: 20 }}>
          <h2 className="small muted" style={{ margin: '0 0 8px' }}>Favourites</h2>
          {show(favRows)}
        </section>}
        <div className="filters">
          <div className="seg" role="group" aria-label="Market" data-copilot="Market">
            {markets.map((m) => <button key={m} value={m} disabled={locked} aria-pressed={market === m} onClick={() => setMarket(m)}>{m}</button>)}
          </div>
          <label className="switch"><input type="checkbox" data-copilot="Only with a bot or agent" disabled={locked} checked={active} onChange={(e) => pickActive(e.target.checked)} /> Only with a bot or agent ({rows.filter(isActive).length} of {rows.length})</label>
        </div>
        {shown.length > 0 ? show(shown) : !query && (
          <Card><div className="empty">{rows.length === 0 ? 'No instruments yet. The api adds them when it starts. Read the api log, then restart the api.'
            // a bot can be on for an instrument that is not listed, and bots is null before its first good read
            : active && bots?.size === 0 && !rows.some(isActive) ? <>No bot or agent is on. <Link href="/strategies">Create a strategy</Link>. Then add a bot, or switch one on, under <Link href="/settings#bots">Paper bots in Settings</Link>. You can also add an agent on the page of an instrument.</>
            : `No ${favRows.length ? 'other ' : ''}instruments match these filters.`}
            {rows.length > 0 && (active || market !== 'all') && <p><button type="button" className="show-all" onClick={() => {
              setMarket('all'); pickActive(false);
              document.querySelector<HTMLButtonElement>('.filters button')?.focus(); // this button goes away
            }}>Show all instruments</button></p>}</div></Card>
        )}
        <div className="controls below">{controls}</div>
      </>}
    </main>
  );
}
