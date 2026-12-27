'use client';
import { useRef, useState } from 'react';
import { Card, ComparisonPill, ConfirmDialog, Loading, ModeChip, Stat, StatusPill } from '@/components/ui';
import type { Status } from '@/lib/api';

const STATUSES: Status[] = ['queued', 'running', 'waiting_for_event', 'awaiting_approval', 'succeeded', 'failed', 'cancelled', 'expired'];

// The console's building blocks with fixed example data. It has no navigation link and requests nothing from the api.
export default function CataloguePage() {
  const dialog = useRef<HTMLDialogElement>(null);
  const [confirmed, setConfirmed] = useState(false);
  return (
    <main className="wrap grid">
      <h1>Catalogue</h1>
      <p className="muted small" style={{ margin: 0 }}>The building blocks of the console with example data.</p>
      <Card title="Buttons">
        <div className="chips">
          <button>Primary</button>
          <button className="ghost">Secondary</button>
          <button className="danger">Danger</button>
          <button disabled>Disabled</button>
          <div className="seg" role="group" aria-label="Example granularity">
            <button aria-pressed={true}>M5</button>
            <button aria-pressed={false}>H1</button>
          </div>
          <button className="linkish">Show all 12</button>
        </div>
      </Card>
      <Card title="Fields">
        <label className="field"><span>Text</span><input defaultValue="Example strategy" /></label>
        <label className="field"><span>Select</span><select><option>Long and short</option><option>Long only</option></select></label>
        <label className="field"><span>Text area</span><textarea rows={3} defaultValue="Enter when the trend and the flip agree." /></label>
        <label className="switch"><input type="checkbox" defaultChecked /> Checkbox</label>
      </Card>
      <Card title="Table">
        <div className="scroll"><table>
          <thead><tr><th>Instrument</th><th>Side</th><th className="num">Entry</th><th className="num">Result</th></tr></thead>
          <tbody>
            <tr><td>EXAMPLE/ONE</td><td>long</td><td className="num">91.340</td><td className="num good-t">+12.50</td></tr>
            <tr><td>EXAMPLE/TWO</td><td>short</td><td className="num">92.100</td><td className="num bad-t">−4.20</td></tr>
          </tbody>
        </table></div>
      </Card>
      <div className="grid stats" style={{ marginBottom: 0 }}>
        <Stat label="Trades" value="24" hint="last 7 days" />
        <Stat label="Won" value="14" tone="good" />
        <Stat label="Open risk" value="1.2%" tone="warn" />
        <Stat label="Drawdown" value="3.4%" tone="bad" />
      </div>
      <Card title="Pills">
        <div className="chips">
          {STATUSES.map((s) => <StatusPill key={s} status={s} />)}
          {['agree', 'differ', 'pending', 'no_legacy'].map((v) => <ComparisonPill key={v} value={v} />)}
        </div>
      </Card>
      <Card title="Chips">
        <div className="chips">
          <ModeChip mode="shadow" />
          <span className="chip">Neutral</span>
          <span className="chip ok">Healthy</span>
          <span className="chip warn">Warning</span>
          <span className="chip bad">Degraded</span>
        </div>
      </Card>
      <Card title="Messages">
        <p className="msg ok">Saved as a new version. It is active now.</p>
        <p className="msg err">The strategy changed in another tab.</p>
        <p className="msg">This strategy is archived.</p>
      </Card>
      <Card title="Dialog">
        <button className="ghost" onClick={(e) => { e.currentTarget.focus(); dialog.current?.showModal(); }}>Open dialog</button>
        {confirmed && <p className="msg ok" role="status">Confirmed.</p>}
        <ConfirmDialog ref={dialog} title="Archive Example strategy?" confirmLabel="Archive" onConfirm={() => setConfirmed(true)}>
          It leaves the default list and no agent can use it. You can restore it later.
        </ConfirmDialog>
      </Card>
      <Card title="Loading state"><Loading /></Card>
      <Card title="Empty state"><div className="empty">No signals.</div></Card>
      <Card title="Error state"><div className="msg err" role="alert">Cannot reach the control plane: request failed (503)</div></Card>
      <Card title="Stale state" aside={<span className="chip warn">Stale candles</span>}>
        <p style={{ margin: 0 }}>EXAMPLE/ONE · last candle 3h ago · <strong>stale</strong></p>
      </Card>
    </main>
  );
}
