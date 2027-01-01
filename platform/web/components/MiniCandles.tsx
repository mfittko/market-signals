'use client';
import { useEffect, useRef, useState } from 'react';
import { api, LOADING_RETRY_MS, type ApiError } from '@/lib/api';
import { withPrice, type PollRange, type Price } from '@/lib/forming-bar';
import { when } from '@/lib/time';

type C = { time: string; open: number; high: number; low: number; close: number; complete?: boolean };
const KEPT = 96; // the store keeps enough bars for each chart, and a chart draws its own number of them
const W = 280;

const REFRESH = 30000;
// Client cache per slug|gran for the page session: switching resolution back or returning to the Desk draws at once,
// and a fresh entry skips the request. A full reload clears it.
const cache = new Map<string, { at: number; cs: C[] }>();
// The last refusal per slug|gran, so a card that mounts anew within 29 s shows it and asks nothing.
const refused = new Map<string, { at: number; error: ApiError }>();
const FRESH = REFRESH - 1000;
const fresh = (at: number) => Date.now() - at < FRESH;
// The newest running read per slug|gran. No chart cancels it, so it fills the store also after its chart is gone.
const running = new Map<string, { at: number; read: Promise<void> }>();

function startRead(key: string, slug: string, gran: string) {
  // `at` is the request start: a slower response from an older request (an unmounted effect or another card)
  // never overwrites candles from a request that started later.
  const at = Date.now();
  const read = api<{ candles: C[] }>(`/instruments/${slug}/live?granularity=${gran}&tile=1`).then((r) => {
    if ((cache.get(key)?.at ?? -1) <= at) cache.set(key, { at, cs: r.candles.slice(-KEPT) });
    refused.delete(key);
  }).catch((error: ApiError) => {
    // as above, a late answer never replaces a newer one
    if (error.code !== 'candles_loading' && (refused.get(key)?.at ?? -1) <= at) refused.set(key, { at, error });
    throw error;
  }).finally(() => { if (running.get(key)?.read === read) running.delete(key); });
  running.set(key, { at, read });
  return read;
}

// The last `bars` candles of one instrument at one resolution, refreshed every 30 s while the card is near the screen and the tab is visible.
// `price` is the card's latest tick; it moves the forming (last) candle between refreshes.
// `tile=1` lets the api read the provider for an unwatched market once per bar, at least every 5 minutes, and for four cards at a time.
// With `join`, a chart waits for a read that started less than 29 s ago, and without it a card that returns asks anew.
// shortcut: one /live call per near card, and the others ask nothing; add a batch endpoint if many are near at once.
export function MiniCandles({ slug, gran, near, height: H = 44, bars = 48, price = null, join = false }: { slug: string; gran: string; near: boolean; height?: number; bars?: number; price?: Price | null; join?: boolean }) {
  const key = `${slug}|${gran}`;
  const [raw, setCs] = useState<C[] | null>(() => cache.get(key)?.cs ?? null);
  const range = useRef<PollRange | null>(null);
  const [hover, setHover] = useState<number | null>(null);
  const [missing, setMissing] = useState<string | null>(null); // the key whose resolution the market never has
  const [off, setOff] = useState<string | null>(null); // why the instrument gets no prices, while the operator has them off
  useEffect(() => {
    setCs(cache.get(key)?.cs ?? null); // also what arrived after the card left
    if (!near || missing === key) return;
    let dead = false, soon: ReturnType<typeof setTimeout> | undefined, t: ReturnType<typeof setInterval> | undefined;
    const refuse = ({ code, message }: ApiError) => {
      if (code === 'no_timeframe') { setMissing(key); return; } // this ends the effect
      setOff(code === 'prices_off' ? message : null);
      setCs(cache.get(key)?.cs ?? []); // a failed request shows whatever is cached, which another request may have filled
    };
    const pull = async () => {
      if (document.visibilityState !== 'visible') return;
      const hit = cache.get(key), no = refused.get(key);
      if (hit && fresh(hit.at)) { setCs(hit.cs); setOff(null); return; } // another request brought it moments ago
      if (no && fresh(no.at)) { // the next read starts when the refusal is 29 s old
        refuse(no.error);
        clearTimeout(soon);
        soon = setTimeout(start, no.at + FRESH - Date.now());
        return;
      }
      const open = join ? running.get(key) : undefined;
      try {
        await (open && fresh(open.at) ? open.read : startRead(key, slug, gran));
        if (!dead) { setCs(cache.get(key)!.cs); setOff(null); }
      } catch (e) {
        const error = e as ApiError;
        if (dead) return;
        if (error.code === 'candles_loading') { clearTimeout(soon); soon = setTimeout(again, LOADING_RETRY_MS); return; } // the tile stays as it is
        refuse(error);
      }
    };
    // a hidden tab keeps the retry, so a returning tab does not wait for the interval
    const again = () => { if (document.visibilityState === 'visible') void pull(); else soon = setTimeout(again, LOADING_RETRY_MS); };
    // the interval counts from this read, so it never adds a second one within 29 s
    const start = () => { clearInterval(t); t = setInterval(pull, REFRESH); void pull(); };
    start();
    return () => { dead = true; clearInterval(t); clearTimeout(soon); };
  }, [key, slug, gran, near, missing, join]);

  // only a fund or a stock misses a resolution of the Desk
  if (missing === key) return <div className="small muted" style={{ minHeight: H }}>This instrument has no {gran} candles. M1 to M30 work.</div>;
  if (off) return <div className="small muted" style={{ minHeight: H }}>{off}.</div>;
  const cs = raw && withPrice(raw.slice(-bars), price, gran, range);
  if (!cs) return <div className="mini-spin" style={{ height: H }} role="status" aria-label={`Loading ${gran} candles`}><span /></div>;
  if (cs.length === 0) return <div className="small muted" style={{ height: H }}>{gran} candles could not be loaded</div>;
  const lo = Math.min(...cs.map((c) => c.low)), hi = Math.max(...cs.map((c) => c.high));
  const y = (v: number) => (hi === lo ? H / 2 : 1 + (H - 2) * (hi - v) / (hi - lo));
  const slot = W / cs.length, bw = Math.max(1, slot * 0.6);
  const first = cs[0].open, last = cs[cs.length - 1].close;
  const hv = hover !== null ? cs[hover] : null;
  const move = (e: React.MouseEvent<SVGSVGElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    setHover(Math.max(0, Math.min(cs.length - 1, Math.floor(((e.clientX - r.left) / r.width) * cs.length))));
  };
  return (
    <div style={{ position: 'relative' }}>
    <svg viewBox={`0 0 ${W} ${H}`} width="100%" height={H} preserveAspectRatio="none" role="img" style={{ display: 'block' }}
      onMouseMove={move} onMouseLeave={() => setHover(null)}
      aria-label={`${gran} candles, last ${cs.length}: ${last >= first ? 'up' : 'down'} from ${first} to ${last}`}>
      {hover !== null && <rect x={hover * slot} width={slot} y={0} height={H} fill="var(--surface-2)" />}
      {cs.map((c, i) => {
        const x = i * slot + slot / 2, up = c.close >= c.open;
        const col = up ? 'var(--good)' : 'var(--bad)';
        return (
          <g key={i} stroke={col} fill={col}>
            <line x1={x} x2={x} y1={y(c.high)} y2={y(c.low)} strokeWidth={1} vectorEffect="non-scaling-stroke" />
            <rect x={x - bw / 2} width={bw} y={Math.min(y(c.open), y(c.close))} height={Math.max(1, Math.abs(y(c.open) - y(c.close)))} stroke="none" />
          </g>
        );
      })}
    </svg>
    {hv && (
      // below the strip so it never covers a candle; it overlays the stats line only while hovering
      <div className="small num" style={{ position: 'absolute', top: '100%', left: 0, right: 0, pointerEvents: 'none', zIndex: 1,
        background: 'var(--surface)', border: '1px solid var(--border)', borderRadius: 5, padding: '2px 6px' }}>
        <span className="muted">{when(hv.time)}</span>
        {/* four items that wrap on a narrow card instead of cutting a price off */}
        <div style={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'space-between', columnGap: 8 }}>
          {(['open', 'high', 'low', 'close'] as const).map((k) => (
            <span key={k} style={{ whiteSpace: 'nowrap' }}><span className="muted">{k[0].toUpperCase()}</span>{' '}
              <span className={k === 'close' ? (hv.close >= hv.open ? 'good-t' : 'bad-t') : ''}>{hv[k]}</span></span>
          ))}
        </div>
      </div>
    )}
    </div>
  );
}
