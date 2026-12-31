'use client';
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { day, timeMs, when } from '@/lib/time';
import { Card } from '@/components/ui';

type Pair = { symbol: string; name: string; granularity: string };
type Source = { state: 'ok' | 'fault' | 'unknown'; checkedAt: string | null; failing: Pair[]; stale: Pair[]; instruments: number };
const READ_MS = 30_000;

const named = (pairs: Pair[]) => pairs.map((p) => `${p.name} ${p.granularity}`).join(', ');

function sentence({ state, checkedAt, failing, stale }: Source): string {
  if (!checkedAt) return 'OANDA prices were not checked yet.';
  const today = new Date(timeMs(checkedAt)).toDateString() === new Date().toDateString();
  const at = `${when(checkedAt, { month: undefined, day: undefined })}${today ? '' : ` on ${day(checkedAt)}`}`;
  if (state === 'unknown') return `The last check ended at ${at}. No newer one has ended.`;
  if (state === 'ok') return `OANDA prices were checked at ${at}. No problem was found.`;
  return [
    failing.length && `At ${at}, the program could not load or store prices for ${named(failing)}. It tries again by itself.`,
    stale.length && `At ${at}, the prices of ${named(stale)} were late.`,
  ].filter(Boolean).join(' ');
}

// The result of the last check of the OANDA prices, which the program does every minute.
export function OandaPrices() {
  const [source, setSource] = useState<Source | null>(); // undefined before the first answer and null after a failed read
  useEffect(() => {
    let latest = 0; // only the newest read counts
    const read = async () => {
      const n = ++latest;
      const next = await api<Source>('/sources/oanda', { signal: AbortSignal.timeout(15_000) }).catch(() => null);
      if (n === latest) setSource(next?.state ? next : null); // api() answers {} for a page of a proxy
    };
    void read();
    const readVisible = () => { if (document.visibilityState === 'visible') void read(); };
    const id = setInterval(readVisible, READ_MS);
    document.addEventListener('visibilitychange', readVisible); // a returning tab shows the new state at once
    return () => { latest++; clearInterval(id); document.removeEventListener('visibilitychange', readVisible); };
  }, []);

  return (
    <div role="group" aria-label="OANDA prices">
      <Card title="OANDA prices">
        <p>{source === undefined ? 'Reading the state…' : source === null ? 'State unknown. The page tries again every 30 seconds.' : sentence(source)}</p>
        {source && <p className="small muted">OANDA has {source.instruments} {source.instruments === 1 ? 'instrument' : 'instruments'}.</p>}
      </Card>
    </div>
  );
}
