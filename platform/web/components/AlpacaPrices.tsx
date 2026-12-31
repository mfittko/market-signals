'use client';
import Link from 'next/link';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, slugOf, type ApiError } from '@/lib/api';
import { Card } from '@/components/ui';

type Source = { id: string; state: 'ok' | 'fault' | 'off'; reason: string | null; instruments: { symbol: string; name: string }[] };
const RETRY_MS = 30_000; // the api asks Alpaca again one minute after a fault
const FIRST_FUNDS = 4; // SPY, QQQ, GLD and USO, which only the button adds

const sentence = ({ state, reason }: Source) =>
  state === 'off' ? 'No Alpaca key is connected.'
    : state === 'ok' ? 'Prices of one exchange (IEX), without delay. One exchange shows only a small part of the trades.'
      : reason === 'key_refused' ? 'Alpaca refused the key. Connect a new key of the test account.'
        : 'Alpaca gives no usable answer right now. The program tries again within one minute.';

// The prices that the key of the card "Alpaca" gives, and the button for the first funds. keyChange is another number
// after each change of the key, and the card then reads its state again.
export function AlpacaPrices({ keyChange }: { keyChange: number }) {
  const [source, setSource] = useState<Source | null>(); // undefined before the answer and null after a failed read
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState('');
  const reads = useRef(0); // only the newest read counts
  const line = useRef<HTMLParagraphElement>(null); // the state, which takes the focus when the button goes away
  const read = useCallback(async (repeated = false) => {
    const n = ++reads.current;
    // the api waits up to 10 s for the first price
    const answer = await api<{ sources: Source[] }>('/sources', { signal: AbortSignal.timeout(15_000) }).catch(() => null);
    if (n !== reads.current) return;
    const now = answer?.sources?.find((s) => s.id === 'alpaca') ?? null;
    setSource(now);
    if (repeated && now?.state === 'ok') setRefusal(''); // the read directly after a click keeps the reason
  }, []);
  useEffect(() => {
    setSource(undefined); setRefusal('');
    void read();
    return () => { reads.current++; };
  }, [read, keyChange]);
  const retry = source === null || source?.state === 'fault';
  useEffect(() => {
    if (!retry) return;
    const t = setInterval(() => { if (document.visibilityState === 'visible') void read(true); }, RETRY_MS);
    return () => clearInterval(t);
  }, [retry, read]);

  const add = async () => {
    if (busy) return;
    setBusy(true); setRefusal('');
    try { await api('/sources/alpaca/first-instruments', { method: 'POST' }); } catch (e) {
      const { status, message } = e as ApiError;
      // without an answer or after a server error, the api may have stored the funds
      setRefusal(status && status < 500 ? `Not added. ${message}` : 'The answer was lost. Check the state shown on this card.');
    }
    line.current?.focus({ preventScroll: true }); // before the read, which can remove the button
    await read();
    setBusy(false);
  };

  const funds = source?.instruments ?? [];
  return (
    <div role="group" aria-label="Alpaca prices">
      <Card title="Alpaca prices">
        <p ref={line} tabIndex={-1}>{source === undefined ? 'Reading the state…' : source === null ? 'State unknown. The page tries again every 30 seconds.' : sentence(source)}</p>
        {source?.state === 'ok' && funds.length < FIRST_FUNDS && <p><button type="button" onClick={() => void add()}>{busy ? 'Adding…' : 'Add first funds'}</button></p>}
        <div role="status">{source?.state === 'ok' && funds.length > 0 && <p>Charts and prices work now. Signal alerts for these markets are not available yet.</p>}</div>
        <div role="alert">{refusal && <p className="msg err">{refusal}</p>}</div>
        {funds.length > 0 && <ul className="source-funds">{funds.map(({ symbol, name }) => <li key={symbol}><Link href={`/instruments/${slugOf(symbol)}`}>{name}</Link></li>)}</ul>}
      </Card>
    </div>
  );
}
