'use client';
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { api, LOGIN_REQUIRED, type ApiError } from '@/lib/api';

// The answer to a recovery code: the key of a new authenticator and the next recovery code.
type Setup = { secret: string; link: string; recoveryCode: string };

// Shows the console until an answer asks for a login, and then the login page in its place. The removed console sends no
// more requests. The reload after the login keeps the address, so a link still opens its target.
export function LoginPage({ children }: { children: ReactNode }) {
  const [needed, setNeeded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [setup, setSetup] = useState<Setup>();
  const entered = useRef({}); // the name, the password and the recovery code, which the end of the setup sends again
  const password = useRef<HTMLInputElement>(null), code = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const open = () => setNeeded(true);
    addEventListener(LOGIN_REQUIRED, open);
    return () => removeEventListener(LOGIN_REQUIRED, open);
  }, []);
  const title = useRef<HTMLHeadingElement>(null);
  useEffect(() => { if (setup) title.current!.focus(); }, [setup]); // the title and not the field, whose keyboard would hide the codes

  const submit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const body = { ...entered.current, ...Object.fromEntries(new FormData(e.currentTarget)) };
    setBusy(true); setError('');
    try {
      const answer = await api<{ setup?: Setup }>('/session', { method: 'POST', body: JSON.stringify(body) });
      if (!answer.setup) return location.reload(); // the form stays busy until the page is gone
      entered.current = body;
      setSetup(answer.setup);
    } catch (err) {
      const { code: reason, message } = err as ApiError;
      const refused = reason === 'login_failed', limited = reason === 'login_limited';
      setError(refused || limited ? message : `Not logged in. ${message}`);
      if (refused || limited) code.current!.value = '';
      if (refused && password.current) password.current.value = '';
      (limited || setup ? code : password).current?.focus();
    }
    setBusy(false);
  };

  if (!needed) return children;
  return (
    <main className="login">
      <p className="login-brand"><img src="/icon.svg" alt="" width={36} height={36} />Market Signals</p>
      {setup ? (
        <form key="setup" className="card form" aria-labelledby="login-title" onSubmit={submit}>
          <h1 id="login-title" ref={title} tabIndex={-1}>Set up the authenticator</h1>
          <p>On this device: <a href={setup.link}>Open the authenticator</a></p>
          <p>On another device, or when no app opens, enter this key: <b className="mono">{setup.secret.match(/.{4}/g)!.join(' ')}</b></p>
          <p>Next recovery code: <b className="mono">{setup.recoveryCode.match(/.{4}/g)!.join(' ')}</b><br />It is for a lost phone and replaces the code that you just used. Write this code down. Do not take a screenshot.</p>
          <p>Enter the code that the app shows now. After a wrong code, enter the next one.</p>
          <label>First code of the authenticator<input ref={code} name="newCode" inputMode="numeric" autoComplete="one-time-code" required /></label>
          {error && <div ref={(el) => el?.scrollIntoView({ block: 'nearest' })} className="msg err" role="alert">{error}</div>}
          <button type="submit" disabled={busy}>Finish the setup</button>
        </form>
      ) : (
        <form key="login" className="card form" aria-labelledby="login-title" onSubmit={submit}>
          <h1 id="login-title">Log in</h1>
          <label>Name<input name="user" autoComplete="username" autoCapitalize="off" spellCheck={false} autoFocus required /></label>
          <label>Password<input ref={password} name="password" type="password" autoComplete="current-password" required /></label>
          <label>Code<input ref={code} name="code" autoComplete="one-time-code" autoCapitalize="off" spellCheck={false} required /></label>
          {error && <div className="msg err" role="alert">{error}</div>}
          <button type="submit" disabled={busy}>Log in</button>
        </form>
      )}
    </main>
  );
}
