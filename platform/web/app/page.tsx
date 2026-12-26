'use client';
import Link from 'next/link';
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { api, money, type DeskRow, type Health, type ShadowPosition } from '@/lib/api';
import { ContractError, deskSchema, swingSchema, type Swing, type SwingTrade } from '@/lib/contract';
import { priceStopped, systemStatus } from '@/lib/health-text';
import { useLive, useNow } from '@/lib/live';
import { loadSettings, useSettings } from '@/lib/settings';
import { BotBadge, useActiveBots } from '@/lib/bots';
import { Ago, Card, Loading, ModeChip } from '@/components/ui';
import { MiniCandles } from '@/components/MiniCandles';

const GRANS = ['M1', 'M5', 'M15', 'M30', 'H1', 'H4'];
// Tile size: minimum tile width in the grid and candle strip height.
const SIZES: Record<string, { min: number; candles: number }> = { S: { min: 220, candles: 32 }, M: { min: 300, candles: 44 }, L: { min: 440, candles: 80 } };
const GRAN_KEY = 'ms-desk-gran', SIZE_KEY = 'ms-desk-size', FAV_KEY = 'ms-desk-favs';

// Per-browser Desk preferences. shortcut: localStorage only, so favourites do not follow you to another browser; move to settings if that matters.
const load = (k: string) => { try { return localStorage.getItem(k); } catch { return null; } };
const save = (k: string, v: string) => { try { localStorage.setItem(k, v); } catch { /* private window */ } };

// Latest tick (near-live mid) for one Desk card, polled every 2 s while the tab is visible, like the instrument page.
// Green or red shows the direction of the last change; the first colour compares with the api's previous different mid. A failed poll hides the price.
// shortcut: one poll per card; the api caches 1 s per instrument, add a batch endpoint if the grid grows large.
const PRICE_POLL_MS = 2000;
type Tick = { mid: number; dir: number; time: string | null };
function useLivePrice(slug: string) {
  const [p, setP] = useState<Tick | null>(null);
  useEffect(() => {
    let dead = false, busy = false;
    const pull = async () => {
      // one pull at a time, so an older response never lands after a newer one
      if (busy || document.visibilityState !== 'visible') return;
      busy = true;
      try {
        const r = await api<{ mid: number; prevMid?: number | null; time?: string | null }>(`/instruments/${slug}/price`);
        // the first colour comes from the api's previous different mid; later ones from this card's own last mid
        if (!dead && Number.isFinite(r.mid)) setP((o) => ({ mid: r.mid, time: r.time ?? null, dir: Math.sign(r.mid - (o?.mid ?? r.prevMid ?? r.mid)) || (o?.dir ?? 0) }));
      } catch { if (!dead) setP(null); }
      finally { busy = false; }
    };
    void pull();
    const t = setInterval(pull, PRICE_POLL_MS);
    document.addEventListener('visibilitychange', pull); // a returning tab refreshes at once instead of showing the old mid
    return () => { dead = true; clearInterval(t); document.removeEventListener('visibilitychange', pull); };
  }, [slug]);
  return p;
}

// Symbol, latest tick and candle strip of one card. The same tick moves the strip's forming candle, so price and strip agree.
function LiveRow({ r, gran, height }: { r: DeskRow; gran: string; height: number }) {
  const p = useLivePrice(r.slug);
  return <>
    <div className="row small"><span className="muted">{r.symbol}</span>
      {p && <span className={`num price ${p.dir > 0 ? 'good-t' : p.dir < 0 ? 'bad-t' : ''}`} title="Live mid price">{p.mid}</span>}</div>
    <MiniCandles slug={r.slug} gran={gran} height={height} price={p} />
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
function usePositions<T>(path: string, pick: (body: any) => T[] | undefined, refresh: string, on = true) {
  const [list, setList] = useState<T[]>([]);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (!on) return;
    let dead = false;
    api(path).then((body) => {
      const read = pick(body);
      if (dead) return;
      if (read) setList(read);
      setFailed(!read);
    }).catch(() => { if (!dead) setFailed(true); });
    return () => { dead = true; };
  }, [path, refresh, on]);
  return { list, failed, setFailed };
}

type PaperPosition = { id: number; instrument: string; side: string; unrealized: number };
const LOST_AFTER_MS = 5000, READ_LIMIT_MS = 4000; // the limit ends each read before the next one starts

export default function Desk() {
  // The page waits for the first read of the settings, so the layout never jumps. After a failed read, the held settings count.
  // The limit also ends the wait while the read still stands behind another settings request.
  const [ready, setReady] = useState(false);
  useEffect(() => {
    const limit = AbortSignal.timeout(READ_LIMIT_MS), show = () => setReady(true);
    limit.addEventListener('abort', show);
    void loadSettings(limit).then(show);
  }, []);
  const { data: settings } = useSettings();
  const newDesign = settings?.settings.newDesign === true;
  const [rows, setRows] = useState<DeskRow[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [market, setMarket] = useState('all');
  const [active, setActive] = useState(true);
  const [gran, setGran] = useState('M5');
  const [size, setSize] = useState('M');
  const [favs, setFavs] = useState<string[]>([]);
  useEffect(() => {
    const g = load(GRAN_KEY), s = load(SIZE_KEY);
    if (g && GRANS.includes(g)) setGran(g);
    if (s && SIZES[s]) setSize(s);
    try { const f = JSON.parse(load(FAV_KEY) ?? '[]'); if (Array.isArray(f)) setFavs([...new Set(f.filter((x): x is string => typeof x === 'string'))]); } catch { /* bad value: no favourites */ }
  }, []);
  const pickGran = (g: string) => { setGran(g); save(GRAN_KEY, g); };
  const pickSize = (s: string) => { setSize(s); save(SIZE_KEY, s); };
  // Starring moves the tile to the other section and remounts it. A keyboard toggle moves focus to the star's new place;
  // a mouse toggle does not, because focusing scrolls the page away from where the user clicked.
  const refocus = useRef<string | null>(null);
  const toggleFav = (sym: string, keyboard: boolean) => { refocus.current = keyboard ? sym : null; setFavs((f) => { const n = f.includes(sym) ? f.filter((x) => x !== sym) : [...f, sym]; save(FAV_KEY, JSON.stringify(n)); return n; }); };
  useEffect(() => {
    if (refocus.current) document.querySelector<HTMLButtonElement>(`button[data-fav="${CSS.escape(refocus.current)}"]`)?.focus();
    refocus.current = null;
  }, [favs]);
  const { tick, connected } = useLive();
  // A page that opened while the api was down holds no settings. Held settings stay, because an edit is based on their revision.
  useEffect(() => { if (tick > 0 && !settings) void loadSettings(AbortSignal.timeout(READ_LIMIT_MS)); }, [tick, settings]);
  // the server sets the stale label per /desk response, so refetch once a minute too: a stopped feed sends no run event
  const now = useNow(60000);
  // Only the new design shows a lost connection. A refused event stream opens again only some seconds after the server is
  // back, so without a stream a read of /health decides, the first one 5 s after the drop or the page load.
  const [lost, setLost] = useState(false);
  useEffect(() => {
    if (!newDesign || connected) return setLost(false);
    let dead = false;
    const read = () => api('/health', { signal: AbortSignal.timeout(READ_LIMIT_MS) })
      .then(() => { if (!dead) setLost(false); }, () => { if (!dead) setLost(true); });
    const t = setInterval(read, LOST_AFTER_MS);
    return () => { dead = true; clearInterval(t); };
  }, [newDesign, connected]);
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
    api('/desk', undefined, deskSchema).then((d) => { if (!dead) { setRows(d.instruments); setError(null); } })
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
  const { list: paperPositions, failed: paperFailed, setFailed: setPaperFailed } = usePositions<PaperPosition>('/portfolio', (b) => b.portfolio?.positions, `${tick} ${minute}`, newDesign);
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
  const favRows = favs.map((s) => (rows ?? []).find((r) => r.symbol === s)).filter((r): r is DeskRow => !!r);
  const shown = (rows ?? []).filter((r) => !favs.includes(r.symbol) && (market === 'all' || r.market === market) && (!active || isActive(r)));
  if (newDesign) shown.sort((a, b) => Number(!!pausedGran(b.symbol)) - Number(!!pausedGran(a.symbol)));
  const total = (rows ?? []).reduce((s, r) => s + r.realized, 0);
  const trades = (rows ?? []).reduce((s, r) => s + r.trades, 0);
  const wins = (rows ?? []).reduce((s, r) => s + r.wins, 0);
  const sz = SIZES[size];
  const gridStyle = { gridTemplateColumns: `repeat(auto-fill, minmax(min(${sz.min}px, 100%), 1fr))` };

  const tile = (r: DeskRow) => {
    const fav = favs.includes(r.symbol);
    const paused = pausedGran(r.symbol);
    // the position links stand outside the card, because the whole card is one link
    return <div className="tile" key={r.symbol}>
      <Link href={`/instruments/${r.slug}${paused ? `?granularity=${encodeURIComponent(paused)}` : ''}`} className="card inst">
        <div className="row"><h3>{r.name}</h3>
          <span className="marks"><span className="bots"><BotBadge grans={bots?.get(r.symbol)} /></span>
            {/* shortcut: a button inside the card link; preventDefault keeps the click from navigating. Split the card into link + actions if more buttons arrive. */}
            <button type="button" data-fav={r.symbol} className={`fav${fav ? ' on' : ''}`} aria-pressed={fav} aria-label={fav ? `Remove ${r.name} from favourites` : `Add ${r.name} to favourites`}
              onClick={(e) => { e.preventDefault(); e.stopPropagation(); toggleFav(r.symbol, e.detail === 0); }}>{fav ? '★' : '☆'}</button></span></div>
        <LiveRow r={r} gran={gran} height={sz.candles} />
        {priceStopped(r, health?.degraded) && <div><span className="pill warn">Price data stopped</span></div>}
        {newDesign && paperPositions.filter((p) => p.instrument === r.symbol).map((p) => (
          <div className="row small" key={p.id}><span className="muted">Open paper position</span>
            <strong className="num">{p.side} <span className={p.unrealized >= 0 ? 'good-t' : 'bad-t'}>{money(p.unrealized)}</span></strong></div>
        ))}
        <div className="row small">
          <span className="muted">{newDesign ? 'Closed trades' : `${r.market} · ${r.granularities.join(' ')}`}</span>
          <span className={`num ${!r.trades ? 'muted' : r.realized >= 0 ? 'good-t' : 'bad-t'}`}>{r.trades ? `${money(r.realized)} · ${r.wins}/${r.trades} won` : 'no trades yet'}</span>
        </div>
        <div className="small muted">
          {r.lastSignal ? <>Last signal <strong>{r.lastSignal}</strong> <Ago iso={r.lastSignalAt} /></> : 'No signals'}
          {!newDesign && r.dataThrough && <> · {r.live ? "last candle" : "imported data through"} <Ago iso={r.dataThrough} /></>}
        </div>
        <div className="tools">
          {r.agents.length === 0 && <span className="muted small">No agents</span>}
          {r.agents.map((a) => (
            <span className="tool" key={a.id} title={`${a.runtime}${a.strategy ? ` · ${a.strategy}` : ''}`}>
              {a.name} · {a.granularity}{a.enabled ? '' : ' · off'}
            </span>
          ))}
        </div>
      </Link>
      {agentPositions.filter((p) => p.instrument === r.symbol && p.needsAttention).map((p) => (
        <Link key={p.id} href={`/positions/${p.id}`} className="attention small" title={`${r.name} ${p.granularity}`}>Agent position needs attention: open it</Link>
      ))}
    </div>;
  };

  if (!ready) return <main className="wrap"><Loading full /></main>;

  // the new design shows them above the tiles or, on a phone, below them; globals.css hides the other copy
  const controls = <>
    <span className="small muted">Tiles</span>
    <div className="seg" role="group" aria-label="Tile size">
      {Object.keys(SIZES).map((s) => <button key={s} aria-pressed={size === s} onClick={() => pickSize(s)}>{s}</button>)}
    </div>
    <label className="small muted">Candles <select value={gran} onChange={(e) => pickGran(e.target.value)} aria-label="Candle resolution">{GRANS.map((g) => <option key={g}>{g}</option>)}</select></label>
  </>;
  // one message for one cause: a lost connection explains a failed /desk read, and that explains the other failed reads
  const status = systemStatus(lost, health, rows, now, agentsFailed || paperFailed);

  return (
    <main className={`wrap low-top${newDesign ? ' desk-new' : ''}`}>
      <div className="top"><div className="left"><h1>Desk</h1><ModeChip mode={mode} />
        {rows && trades > 0 && <Link href="/portfolio" className={`small realized${newDesign ? ' muted' : ''}`} title="Closed paper trades, including the previous bot versions">Realized <span className={total >= 0 ? 'good-t' : 'bad-t'}>{money(total)}</span> · {wins} of {trades} trades won</Link>}</div>
        <div className="left controls">{controls}</div>
        {newDesign && (lost || !error) && <div className="system" role="status">
          {status && (status.ok ? <Link href="/runs" className="good-t"><span className="dot" aria-hidden="true" />{status.lines[0]}</Link>
            : <div className="msg err"><div>{status.lines.map((line) => <div key={line}>{line}</div>)}</div><Link href="/runs">Open Runs</Link></div>)}
        </div>}
      </div>
      {error && !lost && <div className="msg err" role="alert" style={{ marginBottom: 16 }}>{error}</div>}
      {swing?.error && !error && !lost && <div className="msg err" role="alert" style={{ marginBottom: 16 }}>{swing.error}</div>}
      {!!swing?.trades.length && <section aria-label="Swing trades" className="small" style={{ marginBottom: 16 }}>{swing.trades.map((t) => <SwingLine key={t.instrument + t.entryTime} t={t} />)}</section>}
      {!rows ? !error && !lost && <Loading /> : <>
        {favRows.length > 0 && <section aria-label="Favourites" style={{ marginBottom: 20 }}>
          <h2 className="small muted" style={{ margin: '0 0 8px' }}>Favourites</h2>
          <div className="inst-grid" style={gridStyle}>{favRows.map(tile)}</div>
        </section>}
        <div className="filters">
          <div className="seg" role="group" aria-label="Market">
            {markets.map((m) => <button key={m} aria-pressed={market === m} onClick={() => setMarket(m)}>{m}</button>)}
          </div>
          <label className="switch"><input type="checkbox" checked={active} onChange={(e) => setActive(e.target.checked)} /> {newDesign ? 'Only with a bot or agent' : 'Only instruments with a bot or agent on, or a paused bot'} ({rows.filter(isActive).length} of {rows.length})</label>
        </div>
        {shown.length === 0 ? (
          <Card><div className="empty">{rows.length === 0 ? 'No instruments yet. The api adds them when it starts. Read the api log, then restart the api.'
            // a bot can be on for an instrument that is not listed, and bots is null before its first good read
            : active && bots?.size === 0 && !rows.some(isActive) ? <>No bot or agent is on. <Link href="/strategies">Create a strategy</Link>. Then add a bot, or switch one on, under <Link href="/settings#bots">Paper bots in Settings</Link>. You can also add an agent on the page of an instrument.</>
            : `No ${favRows.length ? 'other ' : ''}instruments match these filters.`}
            {rows.length > 0 && (active || market !== 'all') && <p><button type="button" className="show-all" onClick={() => {
              setMarket('all'); setActive(false);
              document.querySelector<HTMLButtonElement>('.filters button')?.focus(); // this button goes away
            }}>Show all instruments</button></p>}</div></Card>
        ) : (
          <div className="inst-grid" style={gridStyle}>{shown.map(tile)}</div>
        )}
        {newDesign && <div className="controls below">{controls}</div>}
      </>}
    </main>
  );
}
