'use client';
import Link from 'next/link';
import { useEffect, useState } from 'react';
import { chartLink } from '@/lib/alerts';
import { api, type PositionEvent, type ShadowPosition } from '@/lib/api';
import { Card, Json, Stat, Loading } from '@/components/ui';
import { pnl } from '@/components/ShadowPositions';
import { held, when } from '@/lib/time';

const ATTENTION = ['attention', 'feed_gap', 'wake_refused'];
const GENERAL = 'a failed agent wake, a gap in the price feed, an unknown granularity, or an agent that moved to another instrument or timeframe';

export default function PositionPage({ id }: { id: string }) {
  const [d, setD] = useState<{ position: ShadowPosition; events: PositionEvent[] } | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [readAt, setReadAt] = useState(0); // the last good read
  useEffect(() => {
    let alive = true, started = 0, shown = 0;
    const load = () => {
      const key = ++started;
      // Reads can overlap. A result shows unless a newer one already shows, so a slow api still updates the page.
      const show = () => {
        if (!alive || key < shown) return false;
        shown = key;
        return true;
      };
      api<{ position: ShadowPosition; events: PositionEvent[] }>(`/positions/${id}`).then((r) => { if (show()) { setD(r); setErr(null); setReadAt(Date.now()); } }).catch((e) => show() && setErr(String(e.message ?? e)));
    };
    load();
    const t = setInterval(() => { if (document.visibilityState === 'visible') load(); }, 10000);
    return () => { alive = false; clearInterval(t); };
  }, [id]);
  const back = <Link href="/portfolio">← Portfolio</Link>;
  if (err && !d) return <main className="wrap">{back}<p className="msg err">{err}</p></main>;
  if (!d) return <main className="wrap"><Loading full /></main>;
  const p = d.position, v = pnl(p);
  const events = [...d.events].reverse(); // newest first
  const raised = events.find((e) => ATTENTION.includes(e.kind))?.payload;
  return (
    <main className="wrap grid">
      <div className="top" style={{ marginBottom: 0 }}><div className="left">{back}<h1><Link href={chartLink(p.instrument, p.granularity)}>{p.instrument}</Link> {p.granularity} {p.side} <span className="muted">advisory #{p.id}</span></h1></div></div>
      {err && <div className="msg err" role="alert" style={{ overflowWrap: 'anywhere' }}>This page shows data from {when(readAt)}, because the last read failed: {err}</div>}
      {p.needsAttention && <p className="msg err">This position needs attention: {raised?.why || raised?.note || GENERAL}. The stop stays in force. Check the events below.</p>}
      <div className="grid stats">
        <Stat label={p.status === 'open' ? 'Unrealized' : 'Realized'} value={`${v > 0 ? '+' : ''}${v.toFixed(2)}`} tone={v === 0 ? undefined : v > 0 ? 'good' : 'bad'} hint={p.status === 'closed' ? `${p.exitReason}, after ${held(p.barsHeld)}` : `${held(p.barsHeld)} held`} />
        <Stat label="Entry" value={p.entryPrice} hint={when(p.entryTime)} />
        <Stat label="Stop" value={p.stop} hint={p.stop !== p.initialStop ? `started at ${p.initialStop}` : 'unmoved'} />
        <Stat label="Target" value={p.target ?? '–'} />
        <Stat label="Model wakes" value={p.wakes} hint={p.failedWakes ? `${p.failedWakes} failed` : undefined} tone={p.failedWakes ? 'warn' : undefined} />
      </div>
      <Card title="Exit plan"><Json value={p.plan} max={30} /><p className="muted">Opened by <Link href={`/runs/${p.runId}`}>run {p.runId}</Link>. The rules apply on every completed bar without a model.</p></Card>
      <Card title={`Audit trail (${d.events.length})`}>
        <div className="scroll"><table>
          <thead><tr><th>Bar time</th><th>Event</th><th>Detail</th></tr></thead>
          <tbody>{events.map((e) => (
            <tr key={e.id}><td style={{ whiteSpace: "nowrap" }}>{when(e.payload?.bar ?? e.at)}</td><td>{e.kind.replaceAll('_', ' ')}</td>
              <td>{e.payload?.why || e.payload?.note || e.payload?.rejected?.join('; ') || e.payload?.reason || e.payload?.reasoning}<Json value={e.payload} max={12} /></td></tr>
          ))}</tbody>
        </table></div>
      </Card>
    </main>
  );
}
