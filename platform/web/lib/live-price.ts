'use client';
import { useCallback, useEffect, useState } from 'react';
import { api, type ApiError } from '@/lib/api';
import { when } from '@/lib/time';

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
export type Tick = { mid: number; dir: number; time: string | null };
export const liveTitle = ({ time }: Tick) => (time ? `Live price, ${when(time)}` : 'Live price');
export function useLivePrice(slug: string) {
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
