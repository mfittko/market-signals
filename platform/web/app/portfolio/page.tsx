'use client';
import Link from 'next/link';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { chartLink } from '@/lib/alerts';
import { api } from '@/lib/api';
import { when } from '@/lib/time';
import { Card, ConfirmDialog, Stat, Loading } from '@/components/ui';
import { ShadowPositions } from '@/components/ShadowPositions';
import { EquityChart, type EquityPoint } from '@/components/EquityChart';

type Trade = {
  id: number; instrument: string; side: 'long' | 'short'; notional: number; entry_price: number; entry_time: string;
  close_price: number; close_time: string; leverage: number; realized: number; close_reason: string; granularity?: string;
  open_reason?: string | null; close_decision?: string | null; // the texts of the decisions that opened and closed it
  beforeReset?: boolean;
};
type Position = Partial<Trade> & { id: number; entry_time: string; unrealized?: number; stop?: number; target?: number; price?: number; mark?: number };
type Portfolio = {
  startingBalance: number; cash: number; marginLocked: number; unrealized: number; equity: number; halted: boolean;
  dayPnl?: number; realizedTotal?: number; positions: Position[]; trades: Trade[]; // the newest 50 trades
  tradeCount: number; winCount: number; // of all trades since the reset, as realizedTotal
  resetAt?: string | null; // only the Go ledger sends it, and only that book can be reset
};
type Alpaca = { connected: boolean; stop?: object | null };

const money = (v: number | undefined, signed = false) =>
  v == null ? '–' : `${signed && v > 0 ? '+' : ''}${v.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
const tone = (v: number | undefined) => (v == null || v === 0 ? undefined : v > 0 ? 'good' : 'bad') as 'good' | 'bad' | undefined;
const toneClass = (v: number | undefined) => (tone(v) ? `${tone(v)}-t` : '');
const price = (v?: number | null) => (v == null ? '–' : Number(v.toFixed(5)));

// A table row that opens a second row with the time and the reasons. A click on the button reaches the row.
// A click on a link in the row only follows the link.
function ReasonRow({ t, first, columns, children }: { t: Trade | Position; first: ReactNode; columns: number; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const none = 'No reason recorded';
  const at = t.close_time ? `closed ${when(t.close_time)}` : `opened ${when(t.entry_time)}`;
  return (
    <>
      <tr className="link" onClick={(e) => { if (!(e.target as Element).closest('a')) setOpen(!open); }}>
        <td><span style={{ whiteSpace: 'nowrap' }}><button type="button" className="linkish" style={{ padding: '0 5px 0 0', fontSize: 20, lineHeight: '16px', verticalAlign: -2 }} aria-expanded={open} aria-label={`Reasons for ${t.instrument}, ${at}`}>{open ? '▾' : '▸'}</button>{first}</span>{t.beforeReset && <> <span className="pill">before reset</span></>}</td>
        {children}
      </tr>
      {open && <tr><td colSpan={columns}>
        {/* the table can be wider than a phone, so the text keeps to the visible width of the scroll box */}
        <div style={{ position: 'sticky', left: 8, width: 'calc(100cqi - 16px)', overflowWrap: 'anywhere' }}>
          <div><span className="muted">Opened</span> {when(t.entry_time)}</div>
          <div><span className="muted">Opening reason</span> {t.open_reason ?? none}</div>
          {t.close_reason && <div><span className="muted">Close reason</span> {t.close_reason === 'decision' ? t.close_decision ?? none : t.close_reason}</div>}
        </div>
      </td></tr>}
    </>
  );
}

export default function PortfolioPage() {
  const [p, setP] = useState<Portfolio | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [alpaca, setAlpaca] = useState<Alpaca | null>(null);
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
      // without a good answer there is no link, and the rest of the page does not depend on it
      void api<Alpaca>('/alpaca').catch(() => null).then((a) => { if (alive && n === latest) setAlpaca(a); });
      try { const r = await api<{ portfolio: Portfolio }>('/portfolio'); if (alive && n === latest) { setP(r.portfolio); setError(null); } }
      // A failed read unmounts the page body. An open dialog would lose the typed token, so it keeps the last book.
      catch (e) { if (alive && n === latest && !dialog.current?.open) { setP(null); setError(e instanceof Error ? e.message : String(e)); } }
    };
    load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') load(); }, 15000);
    return () => { alive = false; clearInterval(id); };
  }, [resets]);

  const heading = <div className="top"><h1>Portfolio</h1><div className="left">
    {alpaca?.connected && <Link href="/portfolio/alpaca">Alpaca test account{alpaca.stop && ': stopped'}</Link>}
    <Link href="/evaluation">Evaluation</Link>
  </div></div>;
  if (!p) return <main className="wrap grid">{heading}{error ? <p className="msg err">Portfolio unavailable: {error}</p> : <Loading full />}</main>;

  const counted = p.trades.filter((t) => !t.beforeReset);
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
    <main className="wrap grid portfolio-page">
      {heading}
      <p className="muted small" style={{ margin: 0 }}>Paper money. Each result is the position size times the price change in percent. Exchange rates are not included.</p>
      {p.halted && <p className="msg err">Kill switch is on. The bot opens no new positions.</p>}
      <div className="grid stats totals">
        <Stat label="Equity" value={money(p.equity)} hint={`${money(ret, true)}% since start`} tone={tone(p.equity - p.startingBalance)} />
        <Stat label="Cash" value={money(p.cash)} hint={`${money(p.marginLocked)} margin locked`} />
        <Stat label="Unrealized" value={money(p.unrealized, true)} tone={tone(p.unrealized)} />
        <Stat label="Realized" value={money(realized, true)} tone={tone(realized)} hint={`${p.winCount} of ${p.tradeCount} trades won${earlier ? ` · earlier result of ${money(earlier, true)} not included` : ''}`} />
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
          <div className="scroll" style={{ containerType: 'inline-size' }}><table>
            <thead><tr><th>Instrument</th><th className="num">Unrealized</th><th>Side</th><th className="num">Entry</th><th className="num">Stop</th><th className="num">Target</th><th className="num">Notional</th></tr></thead>
            <tbody>{p.positions.map((o) => (
              <ReasonRow key={o.id} t={o} columns={7} first={<Link href={chartLink(o.instrument ?? '', o.granularity)}>{o.instrument}</Link>}>
                <td className={`num ${toneClass(o.unrealized)}`}>{money(o.unrealized, true)}</td>
                <td>{o.side}</td>
                <td className="num">{price(o.entry_price)}</td>
                <td className="num">{price(o.stop)}</td>
                <td className="num">{price(o.target)}</td>
                <td className="num">{money(o.notional)}</td>
              </ReasonRow>
            ))}</tbody>
          </table></div>
        )}
      </Card>

      <Card title={p.trades.length === 50 ? 'Latest 50 closed trades' : `Closed trades (${p.trades.length})`} aside={p.trades.length > 10 && <button className="link" onClick={() => setShowAll(!showAll)}>{showAll ? 'Show 10' : 'Show all'}</button>}>
        <div className="scroll" style={{ containerType: 'inline-size' }}><table>
          <thead><tr><th>Closed</th><th>Instrument</th><th className="num">Result</th><th>Side</th><th className="num">Entry</th><th className="num">Exit</th></tr></thead>
          <tbody>{closed.map((t) => (
            <ReasonRow key={t.id} t={t} columns={6} first={when(t.close_time)}>
              <td><Link href={chartLink(t.instrument, t.granularity)}>{t.instrument}</Link></td>
              <td className="num"><span className={toneClass(t.realized)}>{money(t.realized, true)}</span><div className="muted small">{t.close_reason}</div></td>
              <td style={{ whiteSpace: "nowrap" }}>{t.side}</td>
              <td className="num">{price(t.entry_price)}</td>
              <td className="num">{price(t.close_price)}</td>
            </ReasonRow>
          ))}</tbody>
        </table></div>
      </Card>

      <ShadowPositions />
    </main>
  );
}
