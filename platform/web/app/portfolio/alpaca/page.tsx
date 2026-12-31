'use client';
import Link from 'next/link';
import { useEffect, useRef, useState } from 'react';
import { api, type ApiError } from '@/lib/api';
import { BAD_TOKEN, operatorFailure } from '@/lib/settings';
import { inTradingHours, when } from '@/lib/time';
import { Card, ConfirmDialog, Loading, Stat } from '@/components/ui';

type Order = {
  symbol: string; side: string; qty: string; type: string; timeInForce: string; state: string;
  status: string; filledQty: string; averagePrice: string; filledAt: string | null; reason: string;
};
type Account = {
  value: string; cash: string; positions: { symbol: string; side: string; qty: string }[]; lastRound: string | null; failure: string;
  order: Order | null; stop: { startedAt: string; difference: string; recovery: string } | null;
};
type State = { numberEnd: string } & ({ connected: false } | ({ connected: true } & Account));

const NEXT_OPENING = 'Alpaca keeps a market order that arrives outside the trading hours until the next opening.';
const STATES: Record<string, string> = {
  waiting: 'Stored. Alpaca has not confirmed it yet.',
  known: 'Alpaca received the order.',
  refused: 'Alpaca refused the order.',
  expired: 'The order was not placed within 2 minutes, and the program stopped trying.',
};
const FINAL = ['filled', 'canceled', 'expired', 'rejected', 'replaced']; // every other status counts as open
const WORDS: Record<string, string> = { buy: 'Buy', market: 'at the market price', day: 'valid for one trading day' };
const word = (sent: string) => WORDS[sent] ?? sent;

// Every quantity, price and amount stays the text of the api, so it keeps every digit.
function OrderFacts({ o }: { o: Order }) {
  const waits = o.status === 'accepted' && !/[1-9]/.test(o.filledQty) && !inTradingHours(Date.now());
  const facts: [string, string][] = [['Order', `${word(o.side)} ${o.qty} ${o.qty === '1' ? 'share' : 'shares'} of ${o.symbol} ${word(o.type)}, ${word(o.timeInForce)}`], ['State', waits ? 'Accepted. Waits for the next session.' : STATES[o.state] ?? o.state]];
  if (o.status) facts.push(['Status at Alpaca', o.status], ['Filled quantity', o.filledQty || '–'], ['Average price', o.averagePrice || '–'], ['Filled at', o.filledAt ? when(o.filledAt) : '–']);
  const reason = o.reason || (o.status === 'rejected' ? 'Alpaca gives no reason' : '');
  if (reason) facts.push(['Reason', reason]);
  return <dl className="kv" style={{ marginBottom: 0 }}>{facts.map(([name, value]) => <div key={name} style={{ display: 'contents' }}><dt>{name}</dt><dd>{value}</dd></div>)}</dl>;
}

// The connected test account as the loop of the api saw it last. The page sends only the fixed test order, after its dialog.
export default function AlpacaPage() {
  const [state, setState] = useState<State>(); // the last good answer, which an open dialog still needs after a failed read
  const [failed, setFailed] = useState(false); // the newest read failed, so the page shows no old value
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const [refusal, setRefusal] = useState('');
  const [busy, setBusy] = useState(false);
  const [sends, setSends] = useState(0);
  const dialog = useRef<HTMLDialogElement>(null);
  const token = useRef<HTMLInputElement>(null);
  const notes = useRef<HTMLDivElement>(null); // takes the focus after the dialog when its button goes away or a read replaced it
  const clearToken = () => { if (token.current) token.current.value = ''; };

  // An answer to an order restarts the effect: it reads the new state at once and drops a read that began before.
  useEffect(() => {
    let alive = true, latest = 0;
    const load = async () => {
      const n = ++latest;
      // it ends before the next read starts, so a slow api cannot keep the newest read open for ever
      const next = await api<State>('/alpaca', { signal: AbortSignal.timeout(4500) }).catch(() => undefined);
      if (!alive || n !== latest) return;
      const good = next?.connected === false || (next?.connected === true && Array.isArray(next.positions) && next.order !== undefined && next.stop !== undefined);
      setFailed(!good);
      if (!good) return;
      setState(next);
      if (!next.connected || next.order?.state !== 'waiting') setNote((old) => (old?.ok ? undefined : old)); // the order is on its way
    };
    void load();
    const loadVisible = () => { if (document.visibilityState === 'visible') void load(); };
    const id = setInterval(loadVisible, 5000);
    document.addEventListener('visibilitychange', loadVisible); // a returning tab shows the new state at once
    return () => { alive = false; clearInterval(id); document.removeEventListener('visibilitychange', loadVisible); };
  }, [sends]);

  const focusNotes = () => notes.current?.focus({ preventScroll: true });
  const leave = (next: typeof note) => { dialog.current?.close(); setNote(next); focusNotes(); };
  const send = async () => {
    const Authorization = `Bearer ${token.current?.value ?? ''}`;
    clearToken();
    setBusy(true); setRefusal('');
    try {
      // the order changes no setting, so it does not wait behind the settings requests of the tab
      const { ok } = await api<{ ok?: boolean }>('/operator/alpaca/test-order', { method: 'POST', headers: { Authorization }, signal: AbortSignal.timeout(10_000) });
      if (!ok) throw new Error('the answer does not confirm the order');
      leave({ ok: true, text: 'The test order is stored. The program sends it within seconds.' });
    } catch (e) {
      const { badToken, text } = operatorFailure(e as ApiError);
      if (badToken || text) { setRefusal(badToken ? BAD_TOKEN : text!); token.current?.focus(); }
      else leave({ ok: false, text: 'The answer was lost. The order may be stored. Check the stored state on this page.' });
    }
    setBusy(false);
    setSends((n) => n + 1);
  };

  const account = !failed && state?.connected ? state : undefined;
  const sendable = account && !account.stop && !['waiting', 'known'].includes(account.order?.state ?? '');
  return (
    <main className="wrap grid">
      <div>
        <div className="top" style={{ marginBottom: 0 }}><h1>Alpaca test account</h1><Link href="/portfolio">Portfolio</Link></div>
        <div ref={notes} tabIndex={-1}>
          <div role="status">{note?.ok && <p className="msg ok" style={{ margin: '16px 0 0' }}>{note.text}</p>}</div>
          <div role="alert">{note && !note.ok && <p className="msg err" style={{ margin: '16px 0 0' }}>{note.text}</p>}</div>
        </div>
      </div>
      {failed && <p className="msg err" style={{ margin: 0 }}>The state of the test account could not be read. The page tries again.</p>}
      {!failed && !state && <Loading full />}
      {!failed && state?.connected === false && <p style={{ margin: 0 }}>No test account is connected. <Link className="tap" href="/settings#providers">Connect a test account in Settings</Link></p>}
      {account && <>
        {account.stop && (
          <Card title="Stopped">
            <p className="msg err">The program has sent no new order since {when(account.stop.startedAt)}, because the account differs from our record.</p>
            <p style={{ overflowWrap: 'anywhere' }}>Difference: {account.stop.difference}</p>
            <p>{account.stop.recovery}</p>
            <p style={{ margin: 0 }}><Link className="tap" href="/settings#providers">Open the test account in Settings</Link></p>
          </Card>
        )}
        <Card title="Account">
          <p style={{ marginTop: 0 }}>Test account connected{account.numberEnd && <span className="muted">, number ends with {account.numberEnd}</span>}</p>
          {account.failure && <p className="msg err">{account.failure}{account.lastRound && ' The values on this page are those of the last complete check.'}</p>}
          <p>{account.lastRound ? `Last complete check of the account: ${when(account.lastRound)}` : 'The first complete check of the account is still to come.'}</p>
          <p className="small muted" style={{ marginBottom: 0 }}>This account fills better than a real market. It has no dividends and no slippage.</p>
        </Card>
        {account.lastRound && <>
          <div className="grid stats" style={{ marginBottom: 0, overflowWrap: 'anywhere' }}>
            <Stat label="Account value" value={account.value || 'not given'} />
            <Stat label="Cash" value={account.cash || 'not given'} />
          </div>
          <Card title="Positions">
            {account.positions.length === 0 ? <p className="muted" style={{ margin: 0 }}>No positions.</p> : (
              <div className="scroll"><table>
                <thead><tr><th>Symbol</th><th>Side</th><th className="num">Quantity</th></tr></thead>
                <tbody>{account.positions.map((p, i) => <tr key={i}><td>{p.symbol}</td><td>{p.side}</td><td className="num">{p.qty}</td></tr>)}</tbody>
              </table></div>
            )}
          </Card>
        </>}
        <Card title="Test order">
          {account.order ? <OrderFacts o={account.order} /> : <p style={{ marginTop: 0 }}>No test order yet. Each account gets one: buy 1 share of SPY at the market price.</p>}
          {sendable && account.order && <p>You can send the order again. The program asks Alpaca first, so it is not placed twice.</p>}
          {!(account.order?.state === 'known' && FINAL.includes(account.order.status)) && <p className="small muted" style={sendable ? undefined : { marginBottom: 0 }}>{NEXT_OPENING} An order that waits for it is no fault.</p>}
          {sendable && (
            <button type="button" onClick={(e) => { e.currentTarget.focus(); setNote(undefined); dialog.current?.showModal(); }}>Send test order</button>
          )}
        </Card>
      </>}
      <ConfirmDialog ref={dialog} title="Send the test order?" confirmLabel="Send order" busy={busy} onConfirm={() => void send()} onClose={() => { clearToken(); setRefusal(''); if (document.activeElement === document.body) focusNotes(); }}
        fields={<>
          {/* above the field, so a low screen shows both */}
          {refusal && <p className="msg err" role="alert">{refusal}</p>}
          <label className="field"><span>Operator token</span><input ref={token} type="password" autoComplete="off" /></label>
        </>}>
        Buy 1 share of SPY at the market price, in the test account{state?.numberEnd && ` with the number that ends with ${state.numberEnd}`}. This is test money. No real money is used. {NEXT_OPENING}
      </ConfirmDialog>
    </main>
  );
}
