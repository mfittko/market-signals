'use client';
import Link from 'next/link';
import { useEffect, useState } from 'react';
import { fetchAlerts, type AlertKind } from '@/lib/alerts';
import { AlertRules, when } from '@/components/AlertRules';
import { Card, Loading } from '@/components/ui';
import { Watches } from '@/components/Watches';

const LABEL: Record<AlertKind, string> = { signal: 'Signals', proposal: 'Agent proposals', trade: 'Paper trades', rule: 'Alert rules', watch: 'Follow-through watches' };
const TYPE: Record<AlertKind, string> = { signal: 'Signal', proposal: 'Proposal', trade: 'Trade', rule: 'Alert rule', watch: 'Watch' };
const KINDS = Object.keys(LABEL) as AlertKind[];

export default function AlertsPage() {
  const [feed, setFeed] = useState<Awaited<ReturnType<typeof fetchAlerts>> | null>(null);
  const [kind, setKind] = useState<AlertKind | 'all'>('all');
  const [passedOnly, setPassedOnly] = useState(true);
  useEffect(() => {
    let alive = true;
    const load = () => fetchAlerts().then((f) => alive && setFeed(f));
    void load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') void load(); }, 30000);
    return () => { alive = false; clearInterval(id); };
  }, []);
  const failed = KINDS.filter((k) => feed?.failed.has(k)).map((k) => LABEL[k]).join(', ');
  const shown = (feed?.events ?? []).filter((e) => (kind === 'all' || e.kind === kind) && !(passedOnly && e.kind === 'signal' && !e.tone)).slice(0, 60);
  return (
    <main className="wrap grid">
      <div className="top"><div className="left"><h1>Alerts</h1><span className="muted">What the engine, the agents, your alert rules and the follow-through watches flagged. <Link href="/settings">Choose markets and channels in Settings.</Link></span></div></div>
      <AlertRules />
      <Card title="Recent" aside={
        <span className="small">
          <select value={kind} onChange={(e) => setKind(e.target.value as AlertKind | 'all')} aria-label="Kind">
            <option value="all">All</option>{KINDS.map((k) => <option key={k} value={k}>{LABEL[k]}</option>)}
          </select>{' '}
          <label><input type="checkbox" checked={passedOnly} onChange={(e) => setPassedOnly(e.target.checked)} /> hide filtered-out signals</label>
        </span>}>
        {failed && <p className="msg err" role="alert">These alerts cannot be loaded: {failed}.</p>}
        {!feed ? <Loading /> : shown.length === 0 ? !failed && <p className="muted">Nothing to show.</p> : (
          <div className="scroll"><table className="feed">
            {/* the delivery of each row fits a phone without scrolling */}
            <style>{'@media (max-width: 560px) { .feed :is(th, td):nth-child(2) { display: none; } .feed td:nth-child(3) { overflow-wrap: anywhere; } }'}</style>
            <thead><tr><th>When</th><th>Type</th><th>What</th><th>Delivered</th></tr></thead>
            <tbody>{shown.map((e) => (
              <tr key={e.id}>
                <td style={{ whiteSpace: 'nowrap' }}>{when(e.at)}</td>
                <td>{TYPE[e.kind]}</td>
                <td><Link href={e.href ?? '#'} style={{ color: e.tone ? `var(--${e.tone})` : undefined }}>{e.title}</Link><div className="small muted">{e.detail}</div></td>
                <td>{e.kind === 'signal' ? (e.alerted ? 'sent' : e.tone ? 'not sent' : (e.why ?? 'not alerted').toLowerCase()) : e.delivery}</td>
              </tr>
            ))}</tbody>
          </table></div>
        )}
      </Card>
      <Watches />
    </main>
  );
}
