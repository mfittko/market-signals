'use client';
import Link from 'next/link';
import { useEffect, useRef, useState } from 'react';
import { api } from '@/lib/api';
import { Card, ConfirmDialog, Stat, Loading } from '@/components/ui';
import { ShadowPositions } from '@/components/ShadowPositions';
import { EquityChart, type EquityPoint } from '@/components/EquityChart';

type Trade = {
  id: number; instrument: string; side: 'long' | 'short'; notional: number; entry_price: number; entry_time: string;
  close_price: number; close_time: string; leverage: number; realized: number; close_reason: string; granularity?: string;
  beforeReset?: boolean;
};
type Position = Partial<Trade> & { id: number; unrealized?: number; stop?: number; target?: number; price?: number; mark?: number };
type Portfolio = {
  startingBalance: number; cash: number; marginLocked: number; unrealized: number; equity: number; halted: boolean;
  dayPnl?: number; realizedTotal?: number; positions: Position[]; trades: Trade[];
  resetAt?: string | null; // only the Go ledger sends it, and only that book can be reset
};

const money = (v: number | undefined, signed = false) =>
  v == null ? '–' : `${signed && v > 0 ? '+' : ''}${v.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
const tone = (v: number | undefined) => (v == null || v === 0 ? undefined : v > 0 ? 'good' : 'bad') as 'good' | 'bad' | undefined;
const short = (iso: string) => new Date(iso).toLocaleString(undefined, { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });
const slug = (s: string) => s.toLowerCase().replace('/', '-');

export default function PortfolioPage() {
  const [p, setP] = useState<Portfolio | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [showAll, setShowAll] = useState(false);
  const [resets, setResets] = useState(0);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const token = useRef<HTMLInputElement>(null);
  const clearToken = () => { if (token.current) token.current.value = ''; };
  const reset = async () => {
    const Authorization = `Bearer ${token.current?.value ?? ''}`;
    clearToken();
    setBusy(true); setRefusal(null);
    try {
      await api('/operator/paper/reset-balance', { method: 'POST', headers: { Authorization } });
      dialog.current?.close();
      setResets((n) => n + 1);
    } catch (e) { setRefusal(e instanceof Error ? e.message : String(e)); token.current?.focus(); }
    finally { setBusy(false); }
  };
  // A reset restarts the effect: it loads the new book at once and drops a read that began before the reset.
  useEffect(() => {
    let alive = true, latest = 0;
    // Polls can overlap; only the newest request may set or clear the book.
    const load = async () => {
      const n = ++latest;
      try { const r = await api<{ portfolio: Portfolio }>('/portfolio'); if (alive && n === latest) { setP(r.portfolio); setError(null); } }
      // A failed read unmounts the page body. An open dialog would lose the typed token, so it keeps the last book.
      catch (e) { if (alive && n === latest && !dialog.current?.open) { setP(null); setError(e instanceof Error ? e.message : String(e)); } }
    };
    load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') load(); }, 15000);
    return () => { alive = false; clearInterval(id); };
  }, [resets]);

  const heading = <div className="top"><h1>Portfolio</h1><Link href="/evaluation">Evaluation</Link></div>;
  if (!p) return <main className="wrap grid">{heading}{error ? <p className="msg err">Portfolio unavailable: {error}</p> : <Loading full />}</main>;

  const counted = p.trades.filter((t) => !t.beforeReset);
  const wins = counted.filter((t) => t.realized > 0).length;
  const recentRealized = counted.reduce((s, t) => s + t.realized, 0);
  const realized = p.realizedTotal ?? recentRealized;
  const ret = ((p.equity - p.startingBalance) / p.startingBalance) * 100;
  // Equity after each closed trade, oldest first, ending at the live equity.
  const byClose = [...counted].sort((a, b) => +new Date(a.close_time) - +new Date(b.close_time));
  // The cash holds every result, but the list holds recent closes only, and results from before the import have no trade.
  // The account and the trades add in another order, so a sub-cent difference is float residue.
  const beyond = (known: number) => { const rest = p.cash + p.marginLocked - p.startingBalance - known; return Math.abs(rest) < 0.005 ? 0 : rest; };
  const earlier = beyond(realized);
  const carried = beyond(recentRealized);
  let run = p.startingBalance + carried;
  // Carried results predate the first retained close only, never its entry: positions can overlap.
  const start = byClose.length ? +new Date(carried ? byClose[0].close_time : byClose[0].entry_time) : Date.now();
  const points: EquityPoint[] = [{ t: start, v: run, label: "window start" }];
  for (const t of byClose) { run += t.realized; points.push({ t: +new Date(t.close_time), v: run, label: `${t.instrument} ${t.realized >= 0 ? "+" : ""}${t.realized.toFixed(2)}` }); }
  points.push({ t: Date.now(), v: p.equity, label: "now" });
  const closed = showAll ? p.trades : p.trades.slice(0, 10);

  return (
    <main className="wrap grid">
      {heading}
      <p className="muted small" style={{ margin: 0 }}>Paper money. Each result is the position size times the price change in percent. Exchange rates are not included.</p>
      {p.halted && <p className="msg err">Kill switch is on. The bot opens no new positions.</p>}
      <div className="grid stats">
        <Stat label="Equity" value={money(p.equity)} hint={`${money(ret, true)}% since start`} tone={tone(p.equity - p.startingBalance)} />
        <Stat label="Cash" value={money(p.cash)} hint={`${money(p.marginLocked)} margin locked`} />
        <Stat label="Unrealized" value={money(p.unrealized, true)} tone={tone(p.unrealized)} />
        <Stat label="Realized" value={money(realized, true)} tone={tone(realized)} hint={`${wins} of ${counted.length} trades won${earlier ? ` · earlier result of ${money(earlier, true)} not included` : ''}`} />
        <Stat label="Today" value={money(p.dayPnl, true)} tone={tone(p.dayPnl)} />
      </div>

      <Card title="Equity" aside={'resetAt' in p && <button type="button" className="ghost" onClick={(e) => { e.currentTarget.focus(); dialog.current?.showModal(); }}>Reset paper balance</button>}>
        <EquityChart points={points} baseline={p.startingBalance} />
      </Card>
      <ConfirmDialog ref={dialog} title="Reset paper balance?" confirmLabel="Reset balance" busy={busy} onConfirm={() => void reset()} onClose={() => { clearToken(); setRefusal(null); }}
        fields={<>
          <label className="field"><span>Operator token</span><input ref={token} type="password" autoComplete="off" /></label>
          {refusal && <p className="msg err" role="alert">{refusal}</p>}
        </>}>
        This closes {p.positions.length} open {p.positions.length === 1 ? 'position' : 'positions'} and sets the cash to the starting balance of {money(p.startingBalance)}.{p.halted && ' It also turns off the kill switch.'} Closed trades stay listed as history. You cannot undo a reset.
      </ConfirmDialog>

      <Card title={`Open positions (${p.positions.length})`}>
        {p.positions.length === 0 ? <p className="muted">No open positions.</p> : (
          <div className="scroll"><table>
            <thead><tr><th>Instrument</th><th>Side</th><th className="num">Entry</th><th className="num">Stop</th><th className="num">Target</th><th className="num">Notional</th><th className="num">Unrealized</th></tr></thead>
            <tbody>{p.positions.map((o) => (
              <tr key={o.id}>
                <td><Link href={`/instruments/${slug(o.instrument ?? '')}`}>{o.instrument}</Link></td>
                <td>{o.side}</td>
                <td className="num">{o.entry_price}</td>
                <td className="num">{o.stop ?? '–'}</td>
                <td className="num">{o.target ?? '–'}</td>
                <td className="num">{money(o.notional)}</td>
                <td className={`num ${tone(o.unrealized) ?? ''}`}>{money(o.unrealized, true)}</td>
              </tr>
            ))}</tbody>
          </table></div>
        )}
      </Card>

      <ShadowPositions />

      <Card title={`Closed trades (${p.trades.length})`} aside={p.trades.length > 10 && <button className="link" onClick={() => setShowAll(!showAll)}>{showAll ? 'Show 10' : 'Show all'}</button>}>
        <div className="scroll"><table>
          <thead><tr><th>Closed</th><th>Instrument</th><th className="num">Result</th><th>Side</th><th>Reason</th><th className="num">Entry</th><th className="num">Exit</th></tr></thead>
          <tbody>{closed.map((t) => (
            <tr key={t.id}>
              <td><span style={{ whiteSpace: "nowrap" }}>{short(t.close_time)}</span>{t.beforeReset && <> <span className="pill">before reset</span></>}</td>
              <td><Link href={`/instruments/${slug(t.instrument)}`}>{t.instrument}</Link></td>
              <td className="num" style={{ color: `var(--${t.realized >= 0 ? "good" : "bad"})` }}>{money(t.realized, true)}</td>
              <td style={{ whiteSpace: "nowrap" }}>{t.side}</td>
              <td style={{ whiteSpace: "nowrap" }}>{t.close_reason}</td>
              <td className="num">{t.entry_price}</td>
              <td className="num">{t.close_price}</td>
            </tr>
          ))}</tbody>
        </table></div>
      </Card>
    </main>
  );
}
