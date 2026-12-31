'use client';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react';
import { flushSync } from 'react-dom';
import { api, type ApiError } from '@/lib/api';
import { operatorFailure, operatorWrite } from '@/lib/settings';
import { Card, ConfirmDialog } from '@/components/ui';

type State = { connected: boolean; numberEnd: string };
type Account = { id: string; number: string; status: string; currency: string; value: string };

function refusal(e: ApiError): string {
  const { badToken, text } = operatorFailure(e);
  if (badToken) return 'The api did not accept the operator token. The token is wrong, or MS_OPERATOR_TOKEN is not set.';
  return text ?? 'The answer was lost. Check the state shown on this card.';
}

// The connection of the Alpaca test account. The first request only checks the key, and the operator then confirms the
// account in a dialog. The secret and the token leave their fields after each try, and nothing keeps them. changed runs
// after each request that can have changed the stored key.
export function AlpacaKey({ changed }: { changed: () => void }) {
  const [state, setState] = useState<State | null>(); // undefined before the answer and null after a failed read
  const [account, setAccount] = useState<Account>(); // the account that the dialog shows
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const [busy, setBusy] = useState(false);
  const line = useRef<HTMLParagraphElement>(null); // the state, which takes the focus when its control goes away
  const [keyId, secret, token, removeToken] = [useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null), useRef<HTMLInputElement>(null)];
  const [confirm, remove] = [useRef<HTMLDialogElement>(null), useRef<HTMLDialogElement>(null)];

  const read = useCallback(async () => {
    const now = await api<State>('/alpaca', { signal: AbortSignal.timeout(10_000) }).catch(() => null);
    setState(typeof now?.connected === 'boolean' ? now : null);
  }, []);
  useEffect(() => { void read(); }, [read]);
  useLayoutEffect(() => { if (note && document.activeElement === document.body) line.current?.focus({ preventScroll: true }); }, [note, state]);
  // in a hidden tab, no element takes the focus
  const clear = () => {
    for (const field of [secret, token, removeToken]) if (field.current) field.current.value = '';
    (secret.current ?? line.current)?.focus();
  };

  // proof is the field that only an answer of the api holds. Without an answer, the api may have stored the change.
  const send = async (proof: 'account' | 'changed', method: 'PUT' | 'DELETE', typed: string, body?: object) => {
    setBusy(true); setNote(undefined);
    let answer: Record<string, unknown> | undefined;
    try {
      const got = await operatorWrite('alpaca/key', method, typed, body);
      if (!got[proof]) throw new Error(`the answer holds no ${proof}`);
      answer = got;
    } catch (e) { setNote({ ok: false, text: refusal(e as ApiError) }); }
    if (!answer || proof === 'changed') {
      clear(); // before the read, which can take long
      if (!answer) for (const dialog of [confirm, remove]) dialog.current?.close();
      changed();
      await read();
    }
    setBusy(false);
    return answer;
  };
  const put = (proof: 'account' | 'changed', accountId?: string) =>
    send(proof, 'PUT', token.current?.value ?? '', { keyId: keyId.current?.value, secret: secret.current?.value, accountId });
  const check = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const found = (await put('account'))?.account as Account | undefined;
    if (!found) return;
    // a dialog of a hidden tab would block the page and show nothing
    if (!line.current?.checkVisibility()) {
      clear();
      return setNote({ ok: false, text: 'Nothing is connected, because you left this tab during the check. Enter the secret and the operator token, then check the key again.' });
    }
    flushSync(() => setAccount(found)); // the dialog never opens empty or with the account of the check before
    confirm.current?.showModal();
  };
  const connect = async () => {
    if (!await put('changed', account?.id)) return;
    confirm.current?.close();
    setNote({ ok: true, text: 'Saved. The program can now read the test account.' });
  };
  const disconnect = async () => {
    if (!await send('changed', 'DELETE', removeToken.current?.value ?? '')) return;
    remove.current?.close();
    setNote({ ok: true, text: 'Saved. The key is removed.' });
  };

  const facts = account && { Number: account.number, Status: account.status, Currency: account.currency, Value: account.value, 'Account ID': account.id };
  return (
    <div role="group" aria-label="Alpaca">
      <Card title="Alpaca">
        <p ref={line} tabIndex={-1}>{state === undefined ? 'Reading the state…' : state === null ? 'State unknown. Reload the page to try again.' : state.connected ? 'Test account connected' : 'No test account connected'}
          {state?.connected && state.numberEnd && <span className="muted">, number ends with {state.numberEnd}</span>}</p>
        {state?.connected && <p><button type="button" className="ghost" onClick={(e) => { e.currentTarget.focus(); setNote(undefined); remove.current?.showModal(); }}>Disconnect</button></p>}
        {state?.connected === false && (
          <form className="form" onSubmit={(e) => void check(e)}>
            <p style={{ margin: 0 }}>Use a key from the test account of Alpaca.</p>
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
        If a number is given, compare it with the Alpaca dashboard.
      </ConfirmDialog>
      <ConfirmDialog ref={remove} title="Disconnect the test account?" confirmLabel="Disconnect" busy={busy} onConfirm={() => void disconnect()} onClose={() => { if (removeToken.current) removeToken.current.value = ''; }}
        fields={<label className="field"><span>Operator token</span><input ref={removeToken} type="password" autoComplete="off" /></label>}>
        Orders and positions stay at Alpaca, and the record stays here. This program no longer watches them.
      </ConfirmDialog>
    </div>
  );
}
