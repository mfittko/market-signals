'use client';
import { useEffect, useRef, useState } from 'react';
import { api } from '@/lib/api';
import { useGoSave, useSettings } from '@/lib/settings';
import { day, timeMs, when } from '@/lib/time';
import { SaveNote } from '@/components/MoreSettings';
import { Card } from '@/components/ui';

type Pair = { symbol: string; name: string; granularity: string };
type Instrument = { symbol: string; name: string; uses: { use: string; recovery: string }[] };
type Source = { state: 'ok' | 'fault' | 'unknown'; checkedAt: string | null; failing: Pair[]; stale: Pair[]; instruments: number; instrumentUses: Instrument[] };
const READ_MS = 30_000;

const named = (pairs: Pair[]) => pairs.map((p) => `${p.name} ${p.granularity}`).join(', ');
const hiddenOf = (stored: unknown): string[] => (Array.isArray(stored) ? stored : []);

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

// The result of the last check of the OANDA prices, which the program does every minute, and the choice of the shown instruments.
export function OandaPrices({ reload }: { reload: () => Promise<boolean> }) {
  const { data, loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const [source, setSource] = useState<Source | null>(); // undefined before the first answer and null after a failed read
  const revision = data?.revision; // a change of the bots or the watched pairs changes the uses, so the card reads again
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
  }, [revision]);
  const hidden = hiddenOf(data?.settings.oandaHidden);
  const choose = ({ symbol, name }: Instrument, show: boolean) => saving.save(({ oandaHidden }) => {
    const others = hiddenOf(oandaHidden).filter((s) => s !== symbol);
    return { oandaHidden: show ? others : [...others, symbol] };
  }, `Saved. ${name} is ${show ? 'shown' : 'hidden'}.`);

  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="OANDA prices">
      <Card title="OANDA prices">
        <p>{source === undefined ? 'Reading the state…' : source === null ? 'State unknown. The page tries again every 30 seconds.' : sentence(source)}</p>
        {source && <p className="small muted">OANDA has {source.instruments} {source.instruments === 1 ? 'instrument' : 'instruments'}.</p>}
        <details>
          <summary>Choose instruments</summary>
          <p className="small muted">A hidden instrument is left out of the Desk and the lists. Its history stays.</p>
          <ul className="source-choice">{source?.instrumentUses.map((i) => (
            <li key={i.symbol}>
              <label><input type="checkbox" checked={i.uses.length > 0 || !hidden.includes(i.symbol)} disabled={i.uses.length > 0 || loading > 0}
                aria-describedby={i.uses.length ? `uses-${i.symbol}` : undefined} onChange={(e) => void choose(i, e.target.checked)} /> {i.name}</label>
              {i.uses.length > 0 && <ul id={`uses-${i.symbol}`} className="small muted">{i.uses.map(({ use, recovery }) => <li key={use}>{use}: {recovery}</li>)}</ul>}
            </li>
          ))}</ul>
        </details>
        <SaveNote saving={saving} reload={reload} card={card} />
      </Card>
    </div>
  );
}
