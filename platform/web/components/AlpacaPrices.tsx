'use client';
import Link from 'next/link';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react';
import { flushSync } from 'react-dom';
import { api, slugOf, type ApiError } from '@/lib/api';
import { loadSettings } from '@/lib/settings';
import { Card, ConfirmDialog } from '@/components/ui';

type Market = { symbol: string; name: string; ticker: string; closing?: number[] }; // closing: where a removal closes each open position
type Source = { id: string; state: 'ok' | 'fault' | 'off'; reason: string | null; instruments: Market[] };
type Asset = { ticker: string; name: string; exchange: string };
const RETRY_MS = 30_000; // the api asks Alpaca again one minute after a fault
const LIMIT_MS = 15_000; // the api waits up to 10 s for Alpaca
const FIRST_FUNDS = ['SPY', 'QQQ', 'GLD', 'USO'];
const LOST = 'The answer was lost. Check the state shown on this card.';

const sentence = ({ state, reason }: Source) =>
  state === 'off' ? 'No Alpaca key is connected.'
    : state === 'ok' ? 'Prices of one exchange (IEX), without delay. One exchange shows only a small part of the trades.'
      : reason === 'key_refused' ? 'Alpaca refused the key. Connect a new key of the test account.'
        : 'Alpaca gives no usable answer right now. The program tries again within one minute.';

const closes = (prices: number[] = []) => {
  const text = prices.map((p) => p.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 5, useGrouping: false })).join(' and ');
  if (!text) return '';
  return prices.length === 1 ? `The open paper position closes at ${text}, the last stored price. ` : `The open paper positions close at ${text}, the last stored prices. `;
};

// The reason of a refusal, or '' when the api may have stored the change: without an answer, and after a server error
// without a code.
const refusalOf = (e: unknown) => {
  const { status, code, message } = e as ApiError;
  return status && (status < 500 || code) ? message : '';
};

// Writes a market into the favourites that the Desk keeps in this browser, or takes it out. False when the browser refuses.
function setFavourite(symbol: string, on: boolean): boolean {
  const key = 'ms-desk-favs';
  try {
    let stored: unknown;
    try { stored = JSON.parse(localStorage.getItem(key) ?? '[]'); } catch { /* bad value: no favourites, as on the Desk */ }
    const others = (Array.isArray(stored) ? stored : []).filter((s) => s !== symbol);
    localStorage.setItem(key, JSON.stringify(on ? [...others, symbol] : others));
    return true;
  } catch { return false; }
}

// Opens a dialog. The control gets the focus back when the dialog closes, and the browser does not scroll to it then. The
// scroll of focus() comes in a later task and is lost behind an open dialog, so the control scrolls into view before.
function openFrom(control: HTMLElement, dialog: HTMLDialogElement | null) {
  control.focus({ preventScroll: true });
  control.scrollIntoView({ block: 'nearest' });
  dialog?.showModal();
}

// The prices that the key of the card "Alpaca" gives, and the markets that use them. keyChange is another number after
// each change of the key, and the card then reads its state again.
export function AlpacaPrices({ keyChange }: { keyChange: number }) {
  const [source, setSource] = useState<Source | null>(); // undefined before the answer and null after a failed read
  const [busy, setBusy] = useState<'find' | 'funds' | 'change' | 'leave'>();
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const [asset, setAsset] = useState<Asset>(); // what the dialog shows
  const [leaving, setLeaving] = useState<Market>(); // the market that the other dialog removes
  const reads = useRef(0); // only the newest read counts
  const line = useRef<HTMLParagraphElement>(null); // the state, which takes the focus when a control goes away
  const field = useRef<HTMLInputElement>(null);
  const result = useRef<HTMLParagraphElement>(null); // the message of note
  const [confirm, remove] = [useRef<HTMLDialogElement>(null), useRef<HTMLDialogElement>(null)];
  const read = useCallback(async (repeated = false) => {
    const n = ++reads.current;
    const answer = await api<{ sources: Source[] }>('/sources', { signal: AbortSignal.timeout(LIMIT_MS) }).catch(() => null);
    const now = answer?.sources?.find((s) => s.id === 'alpaca') ?? null;
    if (n !== reads.current) return now;
    setSource(now);
    if (repeated && now?.state === 'ok') setNote(undefined); // the read directly after a click keeps the reason
    return now;
  }, []);
  useEffect(() => {
    setSource(undefined); setNote(undefined);
    void read();
    return () => { reads.current++; };
  }, [read, keyChange]);
  const retry = source === null || source?.state === 'fault';
  useEffect(() => {
    if (!retry) return;
    const t = setInterval(() => { if (document.visibilityState === 'visible') void read(true); }, RETRY_MS);
    return () => clearInterval(t);
  }, [retry, read]);
  useLayoutEffect(() => {
    if (note && document.activeElement === document.body) line.current?.focus();
    result.current?.scrollIntoView({ block: 'nearest' }); // on a low screen it can stand below the edge
  }, [note]);

  const addFunds = async () => {
    if (busy) return;
    setBusy('funds'); setNote(undefined);
    try { await api('/sources/alpaca/first-instruments', { method: 'POST' }); } catch (e) {
      const refusal = refusalOf(e);
      setNote({ ok: false, text: refusal ? `Not added. ${refusal}` : LOST });
    }
    line.current?.focus({ preventScroll: true }); // before the read, which can remove the button
    await read();
    setBusy(undefined);
  };

  const post = (body: object) => api<{ asset?: Asset; instruments?: Market[] }>('/sources/alpaca/instruments', { method: 'POST', body: JSON.stringify(body), signal: AbortSignal.timeout(LIMIT_MS) });
  const find = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy('find'); setNote(undefined);
    let found: Asset | undefined;
    try {
      found = (await post({ ticker: field.current?.value })).asset;
      if (!found) throw new Error('the answer holds no asset');
    } catch (e) { setNote({ ok: false, text: `Not added. ${refusalOf(e) || 'The answer was lost. Press "Find" again.'}` }); }
    setBusy(undefined);
    if (!found) return;
    // a dialog of a hidden tab would block the page and show nothing
    if (!field.current?.checkVisibility()) return setNote({ ok: false, text: 'Not added, because you left this tab during the search. Press "Find" again.' });
    flushSync(() => setAsset(found)); // the dialog never opens empty or with the asset of the search before
    openFrom(field.current, confirm.current);
  };

  // Sends one change and reads the list again, which also tells the result of a lost answer. The Desk of this browser
  // follows the change.
  const change = async (ticker: string, adds: boolean, send: () => Promise<{ instruments?: Market[] }>) => {
    if (busy) return;
    setBusy('change'); setNote(undefined);
    let refusal = '', answer: { instruments?: Market[] } | undefined;
    try { answer = await send(); } catch (e) { refusal = refusalOf(e); }
    confirm.current?.close();
    if (!adds && !refusal) void loadSettings(); // a removal can change the settings, and the next save needs their revision
    const now = await read();
    setBusy(undefined);
    if (!adds) { // the result stands below the state, far above the end of a long list
      line.current?.focus({ preventScroll: true });
      line.current?.scrollIntoView({ block: 'start' });
    }
    const marketIn = (list?: Market[]) => list?.find((m) => m.ticker === ticker);
    if (refusal) return setNote({ ok: false, text: `Not ${adds ? 'added' : 'removed'}. ${refusal}` });
    if (now ? !!marketIn(now.instruments) !== adds : !answer) return setNote({ ok: false, text: LOST });
    if (!adds) {
      if (leaving) setFavourite(leaving.symbol, false);
      return setNote({ ok: true, text: `${ticker} is removed.` });
    }
    if (field.current) field.current.value = '';
    const stored = marketIn(answer?.instruments) ?? marketIn(now?.instruments);
    setNote({ ok: true, text: `${ticker} is added. ${stored && setFavourite(stored.symbol, true) ? 'The Desk shows it with your favourites.' : 'To see it on the Desk, search for its ticker there.'}` });
  };

  // Opens the dialog of a removal. The list can be old, so it is read again before: a position can be new or have another
  // closing price. Without an answer the list goes away, but an instrument without a known position can still be removed.
  const leave = async (control: HTMLElement, market: Market) => {
    if (busy) return;
    setBusy('leave'); setNote(undefined); setLeaving(market);
    const list = (await read())?.instruments;
    setBusy(undefined);
    const now = list ? list.find((m) => m.symbol === market.symbol) : market;
    if (!now) return setNote({ ok: true, text: `${market.ticker} is removed already.` });
    if (!list && market.closing) return setNote({ ok: false, text: 'Not removed, because the price of its open position could not be read. Try again.' });
    if (!line.current?.checkVisibility()) return; // a dialog of a hidden tab would block the page
    flushSync(() => setLeaving(now));
    openFrom(control.isConnected ? control : line.current, remove.current);
  };

  const labelOf = (m: Market) => busy === 'leave' && leaving?.symbol === m.symbol ? 'Reading…' : 'Remove';
  const markets = source?.instruments ?? [];
  const works = source?.state === 'ok';
  return (
    <div role="group" aria-label="Alpaca prices">
      <Card title="Alpaca prices">
        <p ref={line} tabIndex={-1} className="source-state">{source === undefined ? 'Reading the state…' : source === null ? 'State unknown. The page tries again every 30 seconds.' : sentence(source)}</p>
        {works && FIRST_FUNDS.some((ticker) => !markets.some((m) => m.ticker === ticker)) && <p><button type="button" onClick={() => void addFunds()}>{busy === 'funds' ? 'Adding…' : 'Add first funds'}</button></p>}
        {works && (
          <form className="form source-find" onSubmit={(e) => void find(e)}>
            <label>Ticker<input ref={field} required placeholder="AAPL" autoComplete="off" autoCapitalize="characters" spellCheck={false} /></label>
            <button type="submit">{busy === 'find' ? 'Searching…' : 'Find'}</button>
          </form>
        )}
        <div role="alert">{note && !note.ok && <p ref={result} className="msg err">{note.text}</p>}</div>
        <div role="status">
          {note?.ok && <p ref={result} className="msg ok">{note.text}</p>}
          {works && markets.length > 0 && <p>Charts and prices work now. For signal alerts, tick &quot;Signal alerts&quot; on the page of an instrument.</p>}
        </div>
        {markets.length > 0 && <ul className="source-funds">{markets.map((m) => (
          <li key={m.symbol}>
            <Link href={`/instruments/${slugOf(m.symbol)}`}>{m.name}</Link>
            <button type="button" className="ghost" aria-label={`${labelOf(m)} ${m.ticker}`} onClick={(e) => void leave(e.currentTarget, m)}>{labelOf(m)}</button>
          </li>))}</ul>}
      </Card>
      <ConfirmDialog ref={confirm} title="Add this instrument?" confirmLabel="Add" busy={!!busy} onConfirm={() => { if (asset) void change(asset.ticker, true, () => post({ ticker: asset.ticker, confirm: true })); }}
        fields={<dl className="kv">{Object.entries({ Ticker: asset?.ticker, Name: asset?.name, Exchange: asset?.exchange }).map(([name, value]) => <div key={name} style={{ display: 'contents' }}><dt>{name}</dt><dd>{value}</dd></div>)}</dl>}>
        You get its chart and its price. For signal alerts, tick &quot;Signal alerts&quot; on its page. Orders are not available for it.
      </ConfirmDialog>
      <ConfirmDialog ref={remove} title="Remove this instrument?" confirmLabel="Remove" busy={!!busy}
        onConfirm={() => { if (leaving) void change(leaving.ticker, false, () => api(`/sources/alpaca/instruments/${encodeURIComponent(leaving.ticker)}`, { method: 'DELETE', signal: AbortSignal.timeout(LIMIT_MS) })); }}>
        {leaving?.name}: its page, its chart and its price go away. Its signals and candles are deleted. {closes(leaving?.closing)}Decisions and trades stay. You can add it again at any time.
      </ConfirmDialog>
    </div>
  );
}
