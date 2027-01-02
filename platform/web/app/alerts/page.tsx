'use client';
import Link from 'next/link';
import { useEffect, useState } from 'react';
import { fetchAlerts, useAddressed, type AlertKind } from '@/lib/alerts';
import { t } from '@/lib/text';
import { when } from '@/lib/time';
import { AlertRules } from '@/components/AlertRules';
import { SignalValuesCard, WatchersCard } from '@/components/MoreSettings';
import { Card, Loading } from '@/components/ui';
import { Watches } from '@/components/Watches';

const LABEL: Record<AlertKind, string> = { signal: 'Signals', proposal: 'Agent proposals', trade: 'Paper trades', rule: 'Alert rules', watch: 'Follow-through watches' };
const TYPE: Record<AlertKind, string> = { signal: 'Signal', proposal: 'Proposal', trade: 'Trade', rule: 'Alert rule', watch: 'Watch' };
const KINDS = Object.keys(LABEL) as AlertKind[];

export default function AlertsPage() {
  const [feed, setFeed] = useState<Awaited<ReturnType<typeof fetchAlerts>> | null>(null);
  const [kind, setKind] = useState<AlertKind | 'all'>('all');
  const [passedOnly, setPassedOnly] = useState(true);
  const [all, setAll] = useState(false);
  useAddressed('signal-alerts', 'start');
  useEffect(() => {
    let alive = true;
    const load = () => fetchAlerts().then((f) => alive && setFeed(f));
    void load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') void load(); }, 30000);
    return () => { alive = false; clearInterval(id); };
  }, []);
  const failed = KINDS.filter((k) => feed?.failed.has(k)).map((k) => LABEL[k]).join(', ');
  const list = (feed?.events ?? []).filter((e) => (kind === 'all' || e.kind === kind) && !(passedOnly && e.kind === 'signal' && !e.passed)).slice(0, 60);
  const shown = all ? list : list.slice(0, 10);
  return (
    <main className="wrap grid alerts-page">
      <div className="top"><div className="left"><h1>Alerts</h1><span className="muted">What the signals, the agents, your alert rules and the follow-through watches flagged. <Link href="/settings#notifications">{t('Choose channels in Settings.')}</Link></span></div></div>
      <Card title="Recent" aside={
        <span className="small chips" style={{ alignItems: 'center' }}>
          <select value={kind} onChange={(e) => setKind(e.target.value as AlertKind | 'all')} aria-label="Kind" data-copilot="Kind">
            <option value="all">All</option>{KINDS.map((k) => <option key={k} value={k}>{LABEL[k]}</option>)}
          </select>
          <label><input type="checkbox" data-copilot="hide filtered-out signals" checked={passedOnly} onChange={(e) => setPassedOnly(e.target.checked)} /> hide filtered-out signals</label>
        </span>}>
        {failed && <p className="msg err" role="alert">These alerts cannot be loaded: {failed}.</p>}
        {!feed ? <Loading /> : shown.length === 0 ? !failed && <p className="muted">Nothing to show.</p> : (
          // the phone layout changes the display of these elements, which removes their built-in table roles
          <div className="scroll"><table className="feed" role="table">
            <thead><tr role="row"><th role="columnheader">When</th><th role="columnheader">Type</th><th role="columnheader">What</th><th role="columnheader">Delivered</th></tr></thead>
            <tbody>{shown.map((e) => (
              <tr key={e.id} role="row">
                <td role="cell" style={{ whiteSpace: 'nowrap' }}>{when(e.at)}</td>
                <td role="cell">{TYPE[e.kind]}</td>
                <td role="cell"><Link href={e.href ?? '#'} style={{ color: e.tone ? `var(--${e.tone})` : undefined }}>{e.title}</Link><div className="small muted">{e.detail}</div></td>
                <td role="cell" className={e.delivery === 'failed' ? 'bad-t' : undefined}>{e.delivery}</td>
              </tr>
            ))}</tbody>
          </table></div>
        )}
        {list.length > 10 && <button type="button" className="linkish" onClick={() => setAll(!all)}>{all ? t('Show fewer') : t('Show all {n}', { n: list.length })}</button>}
      </Card>
      <AlertRules />
      <Watches />
      <WatchersCard />
      <SignalValuesCard />
    </main>
  );
}
