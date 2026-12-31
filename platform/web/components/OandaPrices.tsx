'use client';
import { useEffect, useRef, useState } from 'react';
import { api, hiddenOf } from '@/lib/api';
import { useGoSave, useSettings } from '@/lib/settings';
import { day, timeMs, when } from '@/lib/time';
import { SaveNote } from '@/components/MoreSettings';
import { Card, ConfirmDialog } from '@/components/ui';

type Pair = { symbol: string; name: string; granularity: string };
type Use = { symbol: string; use: string; recovery: string };
type Instrument = { symbol: string; name: string; uses: Use[] };
type Source = {
  state: 'ok' | 'fault' | 'unknown'; checkedAt: string | null; failing: Pair[]; stale: Pair[]; instruments: number; instrumentUses: Instrument[];
  offSince: string | null; holding: Use[]; alertRules: number; // holding: the open positions and the bots that are on
};
const READ_MS = 30_000;

const named = (pairs: Pair[]) => pairs.map((p) => `${p.name} ${p.granularity}`).join(', ');
const clock = (iso: string) => {
  const today = new Date(timeMs(iso)).toDateString() === new Date().toDateString();
  return `${when(iso, { month: undefined, day: undefined })}${today ? '' : ` on ${day(iso)}`}`;
};

function sentence({ state, checkedAt, failing, stale, offSince }: Source): string {
  const off = offSince && `OANDA is switched off since ${clock(offSince)}.`;
  if (off && state !== 'fault') return off;
  if (!checkedAt) return 'OANDA prices were not checked yet.';
  const at = clock(checkedAt);
  if (state === 'unknown') return `The last check ended at ${at}. No newer one has ended.`;
  if (state === 'ok') return `OANDA prices were checked at ${at}. No problem was found.`;
  return [
    off, // an open position still gets its prices, so they can fail while OANDA is off
    failing.length && `At ${at}, the program could not load or store prices for ${named(failing)}. It tries again by itself.`,
    stale.length && `At ${at}, the prices of ${named(stale)} were late.`,
  ].filter(Boolean).join(' ');
}

// The uses of one kind as "WTI M5" for a pair and as the name for an agent. The api names the kind first in each use.
const usesOf = (source: Source, kind: string, own = false) => source.instrumentUses.flatMap(({ name, uses }) =>
  uses.filter(({ use }) => use.startsWith(`${kind} `)).map(({ use }) => `${own ? '' : `${name} `}${use.slice(kind.length + 1)}`)).join(', ');

const MISSING = 'The program loads missing candles when the prices come back. After more than 3 days, some M1 candles stay missing. After more than 17 days, some M5 candles too.';

function SwitchOff({ source, busy, onConfirm }: { source: Source; busy: boolean; onConfirm: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const held = source.holding;
  const pairs = [usesOf(source, 'Watched pair'), usesOf(source, 'Default pair')].filter(Boolean).join(', ');
  const agents = usesOf(source, 'Agent', true);
  return <>
    <p><button type="button" className="ghost" disabled={busy || held.length > 0} aria-describedby={held.length ? 'oanda-held' : undefined}
      onClick={(e) => { e.currentTarget.focus(); dialog.current?.showModal(); dialog.current?.scrollTo(0, 0); /* on a low screen the focus scrolls to the buttons */ }}>Switch off</button></p>
    {held.length > 0 && <div id="oanda-held" className="small muted">OANDA stays on while a bot is on or a position is open:
      <ul>{held.map((u) => <li key={u.symbol + u.use}>{source.instrumentUses.find((i) => i.symbol === u.symbol)?.name ?? u.symbol}, {u.use}: {u.recovery}</li>)}</ul></div>}
    <ConfirmDialog ref={dialog} title="Switch OANDA off?" confirmLabel="Switch off" onConfirm={onConfirm}>
      {pairs && <>Watched pairs: {pairs}.<br /></>}
      {source.alertRules > 0 && <>Alert rules that wait: {source.alertRules}.<br /></>}
      {agents && <>Agents without new candles: {agents}.<br /></>}
      While OANDA is off, you get no signal alerts for these instruments. Signals from this time are not sent later. Alert rules can expire meanwhile.<br /><br />
      {MISSING} The daily index test reads its own prices and goes on.
    </ConfirmDialog>
  </>;
}

// The result of the last check of the OANDA prices, which the program does every minute, the switch for all of them, and the choice of the shown instruments.
export function OandaPrices({ reload }: { reload: () => Promise<boolean> }) {
  const { data, loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const [source, setSource] = useState<Source | null>(); // undefined before the first answer and null after a failed read
  const revision = data?.revision; // a change of the bots or the watched pairs changes the uses, so the card reads again
  useEffect(() => {
    let latest = 0; // only the newest read counts
    const asking = () => !!card.current?.querySelector('dialog[open]'); // a failed read would remove the open dialog
    const read = async () => {
      const n = ++latest;
      const next = await api<Source>('/sources/oanda', { signal: AbortSignal.timeout(15_000) }).catch(() => null);
      if (n !== latest) return;
      if (next?.state) setSource(next); // api() answers {} for a page of a proxy
      else if (!asking()) setSource(null);
    };
    void read();
    const readVisible = () => { if (document.visibilityState === 'visible' && !asking()) void read(); };
    const id = setInterval(readVisible, READ_MS);
    document.addEventListener('visibilitychange', readVisible); // a returning tab shows the new state at once
    return () => { latest++; clearInterval(id); document.removeEventListener('visibilitychange', readVisible); };
  }, [revision]);
  const hidden = hiddenOf(data?.settings.oandaHidden);
  const choose = ({ symbol, name }: Instrument, show: boolean) => saving.save(({ oandaHidden }) => {
    const others = hiddenOf(oandaHidden).filter((s) => s !== symbol);
    return { oandaHidden: show ? others : [...others, symbol] };
  }, `Saved. ${name} is ${show ? 'shown' : 'hidden'}.`);
  // it stores false and no empty value, because the time of the change tells whether a check is newer than the switch
  const turn = (oandaOff: boolean) => {
    card.current?.focus({ preventScroll: true }); // the button goes away
    void saving.save(() => ({ oandaOff }), `Saved. OANDA is switched ${oandaOff ? 'off' : 'on'}.`);
  };
  const open = source?.offSince ? source.instrumentUses.filter((i) => i.uses.some(({ use }) => use.startsWith('Open '))) : [];

  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="OANDA prices">
      <Card title="OANDA prices">
        <p>{source === undefined ? 'Reading the state…' : source === null ? 'State unknown. The page tries again every 30 seconds.' : sentence(source)}</p>
        {open.length > 0 && <p>Still loading prices for {open.map((i) => i.name).join(', ')}, because a position is open.</p>}
        {source && <p className="small muted">OANDA has {source.instruments} {source.instruments === 1 ? 'instrument' : 'instruments'}.</p>}
        {source && (source.offSince
          ? <p><button type="button" disabled={loading > 0} onClick={() => turn(false)}>Switch on</button></p>
          : <SwitchOff source={source} busy={!data || loading > 0} onConfirm={() => turn(true)} />)}
        <details>
          <summary>Choose instruments</summary>
          <p className="small muted">A hidden instrument gets no prices. Its history stays. {MISSING}</p>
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
