'use client';
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { watchDelivery } from '@/lib/alerts';
import { watchesSchema, type Watch, type WatchEvent } from '@/lib/contract';
import { timeMs, when } from '@/lib/time';
import { Card, Loading } from '@/components/ui';

const PILL: Record<Watch['state'], [string, string]> = {
  open: ['Open', 's-succeeded'], 'waiting for data': ['Waiting for data', 's-waiting_for_event'], concluded: ['Concluded', ''], discarded: ['Discarded', ''],
};
const side = (signal: string) => (signal === 'sell' ? 'down' : 'up');

// Newest first. With an instrument it shows only the watches of that instrument, and no card when there are none.
export function Watches({ instrument }: { instrument?: string }) {
  const [watches, setWatches] = useState<Watch[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let alive = true;
    const load = () => api('/watches', undefined, watchesSchema).then(
      (r) => { if (alive) { setWatches(r.watches.reverse()); setError(null); } },
      (e) => { if (alive) setError(e instanceof Error ? e.message : String(e)); });
    void load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') void load(); }, 30000);
    return () => { alive = false; clearInterval(id); };
  }, []);
  const shown = watches?.filter((w) => !instrument || w.instrument === instrument);
  if (instrument && !error && !shown?.length) return null;
  return (
    <Card title="Follow-through watches">
      <p className="small muted" style={{ marginTop: 0 }}>
        A watch follows a move after a volume impulse and tells how it continued. Watches run while Go owns the alerts and the M1 pair of the instrument
        is watched. An impulse shows the time at which it reached the watch. Every other step shows the time at which its bar closed.
      </p>
      {error && <p className="msg err" role="alert">The watches cannot be loaded: {error}{!!shown?.length && '. The list shows the last loaded watches.'}</p>}
      {!shown ? !error && <Loading /> : shown.length === 0 ? !error && <div className="empty">No watches.</div> : (
        <ul style={{ listStyle: 'none', margin: 0, padding: 0 }}>{shown.map((w) => <WatchRow key={w.id} watch={w} />)}</ul>
      )}
    </Card>
  );
}

function WatchRow({ watch: w }: { watch: Watch }) {
  const [label, cls] = PILL[w.state];
  // a bar is decided at its close, before the impulses that arrive then
  const steps = [
    ...w.events.map((e) => ({ at: timeMs(e.time) + 60_000, text: e.text || silentEnd(e), note: e.text && `Message ${watchDelivery(e)}` })),
    ...w.triggers.map((t, i) => ({ at: timeMs(t.arrivedAt), text: `${t.granularity} volume impulse ${side(t.signal)} ${i ? 'joined' : 'opened'} the watch`, note: '' })),
  ].sort((a, b) => a.at - b.at);
  return (
    <li className="agent" style={{ overflowWrap: 'anywhere' }}>
      <div style={{ minWidth: 0 }}><strong>{w.instrument} {side(w.triggers[0].signal)}</strong> since {when(w.openedAt)}</div>
      <div><span className={`pill ${cls}`}>{label}</span></div>
      <div className="small muted" style={{ gridColumn: '1 / -1' }}>
        {w.outcome ? `Ended: ${endReason(w)}` : w.state === 'waiting for data' ? `Waits for new M1 bars. Ends ${when(w.hardDeadline)} at the latest.` : `Ends ${when(w.deadline)} if nothing new happens, and ${when(w.hardDeadline)} at the latest.`}
      </div>
      <ul className="timeline" style={{ gridColumn: '1 / -1' }}>
        {steps.map((s, i) => <li key={i}><span className="t">{when(s.at)}</span><div>{s.text}{s.note && <div className={`small ${s.note === 'Message failed' ? 'bad-t' : 'muted'}`}>{s.note}</div>}</div></li>)}
      </ul>
    </li>
  );
}

const silentEnd = ({ decision, close, inputs }: WatchEvent) =>
  decision === 'retraced' ? `Close ${close}, start price of the impulse ${inputs.impulseOpen}` : `Close ${close}`;

function endReason({ outcome, triggers, events }: Watch): string {
  const signal = triggers[0].signal;
  switch (outcome) {
    // a reversal against a signal of the watch direction turns the move, and one against a counter signal resumes it
    case 'reversal': return events.at(-1)?.inputs.judged.signal === signal ? 'the price turned against the move.' : 'the signal against the move failed, and the move goes on.';
    case 'exhausted': return 'the move ran out of strength.';
    case 'retraced': return 'the price came back to where the impulse started.';
    case 'unconfirmed': return `no strong new ${signal === 'sell' ? 'low' : 'high'} confirmed the move within 30 minutes.`;
    case 'lifetime': return 'the time ran out before the move gave a clear answer.';
  }
  return `${outcome}.`;
}
