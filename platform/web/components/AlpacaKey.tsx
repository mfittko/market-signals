'use client';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react';
import { api, type ApiError } from '@/lib/api';
import { operatorWrite } from '@/lib/settings';
import { Card, ConfirmDialog } from '@/components/ui';

type State = { connected: boolean; numberEnd: string };
type Account = { id: string; number: string; status: string; currency: string; value: string };

function refusal({ status, code, message, body }: ApiError): string {
  if (status === 401 && !code) return 'The api did not accept the operator token. The token is wrong, or MS_OPERATOR_TOKEN is not set.';
  // without an answer of the api, the message comes from the browser and can hold the token
  return body?.error ? message : 'The answer was lost. Check the state shown on this card.';
}

// The connection of the Alpaca test account. The first request only checks the key, and the operator then confirms the
// account in a dialog. The secret and the token leave their fields after each try, and nothing keeps them.
export function AlpacaKey() {
  const [state, setState] = useState<State | null>(); // undefined before the answer and null after a failed read
  const [account, setAccount] = useState<Account>(); // the account that the dialog shows
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const [busy, setBusy] = useState(false);
  const card = useRef<HTMLDivElement>(null);
  const [keyId, secret, token, removeToken] = [useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null)];
  const [confirm, remove] = [useRef<HTMLDialogElement>(null), useRef<HTMLDialogElement>(null)];

  const read = useCallback(async () => {
    const now = await api<State>('/alpaca').catch(() => null);
    setState(typeof now?.connected === 'boolean' ? now : null);
  }, []);
  useEffect(() => { void read(); }, [read]);
  // the form and the button go away with the state, so the focus moves to the card
  useLayoutEffect(() => { if (note && document.activeElement === document.body) card.current?.focus({ preventScroll: true }); }, [note, state]);

  // proof is the field that only an answer of the api holds. Without an answer, the api may have stored the change.
  const send = async (proof: 'account' | 'changed', method: 'PUT' | 'DELETE', typed: string, body?: object) => {
    setBusy(true); setNote(undefined);
    let answer: Record<string, unknown> | undefined;
    try {
      const got = await operatorWrite('alpaca/key', method, typed, body);
      if (!got[proof]) throw new Error(`the answer holds no ${proof}`);
      answer = got;
    } catch (e) { setNote({ ok: false, text: refusal(e as ApiError) }); }
    if (!answer || proof === 'changed') await read();
    setBusy(false);
    return answer;
  };
  const put = (proof: 'account' | 'changed', accountId?: string) =>
    send(proof, 'PUT', token.current?.value ?? '', { keyId: keyId.current?.value, secret: secret.current?.value, accountId });
  const clear = () => {
    for (const field of [secret, token]) if (field.current) field.current.value = '';
    (secret.current ?? card.current)?.focus();
  };
  const check = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const found = (await put('account'))?.account as Account | undefined;
    if (!found) return clear();
    setAccount(found);
    confirm.current?.showModal();
  };
  const connect = async () => {
    const done = await put('changed', account?.id);
    confirm.current?.close(); // clears the fields
    if (done) setNote({ ok: true, text: 'Saved. The program can now read the test account.' });
  };
  const disconnect = async () => {
    const done = await send('changed', 'DELETE', removeToken.current?.value ?? '');
    remove.current?.close();
    if (done) setNote({ ok: true, text: 'Saved. The key is removed.' });
  };

  const facts = account && { Number: account.number, Status: account.status, Currency: account.currency, Value: account.value, Id: account.id };
  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="Alpaca">
      <Card title="Alpaca">
        <p>{state === undefined ? 'Reading the state…' : state === null ? 'State unknown. Reload the page to try again.' : state.connected ? 'Test account connected' : 'No test account connected'}
          {state?.connected && state.numberEnd && <span className="muted">, number ends with {state.numberEnd}</span>}</p>
        {state?.connected && <p><button type="button" className="ghost" onClick={(e) => { e.currentTarget.focus(); setNote(undefined); remove.current?.showModal(); }}>Disconnect</button></p>}
        {state?.connected === false && (
          <form className="form" onSubmit={(e) => void check(e)}>
            <label>Key ID<input ref={keyId} required autoComplete="off" autoCapitalize="off" spellCheck={false} /></label>
            <label>Secret<input ref={secret} type="password" required autoComplete="off" /></label>
            <label>Operator token<input ref={token} type="password" required autoComplete="off" /></label>
            <div><button type="submit">{busy ? 'Checking…' : 'Check key'}</button></div>
          </form>
        )}
        <div role="status">{note?.ok && <p className="msg ok">{note.text}</p>}</div>
        <div role="alert">{note && !note.ok && <p className="msg err">{note.text}</p>}</div>
        <p className="small muted">The program only reads this account. The key is stored as plain text in the database and its backups.</p>
      </Card>
      <ConfirmDialog ref={confirm} title="Connect this test account?" confirmLabel="Connect" busy={busy} onConfirm={() => void connect()} onClose={clear}
        fields={<dl className="kv">{Object.entries(facts ?? {}).map(([name, value]) => <div key={name} style={{ display: 'contents' }}><dt>{name}</dt><dd>{value || 'not given'}</dd></div>)}</dl>}>
        Compare the number with the Alpaca dashboard.
      </ConfirmDialog>
      <ConfirmDialog ref={remove} title="Disconnect the test account?" confirmLabel="Disconnect" busy={busy} onConfirm={() => void disconnect()} onClose={() => { if (removeToken.current) removeToken.current.value = ''; }}
        fields={<label className="field"><span>Operator token</span><input ref={removeToken} type="password" autoComplete="off" /></label>}>
        Orders and positions stay at Alpaca, and the record stays here. This program no longer watches them.
      </ConfirmDialog>
    </div>
  );
}
