'use client';
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { api, LOGIN_REQUIRED, type ApiError } from '@/lib/api';

// Shows the console until an answer asks for a login, and then the login page in its place. The removed console sends no
// more requests. The reload after the login keeps the address, so a link still opens its target.
export function LoginPage({ children }: { children: ReactNode }) {
  const [needed, setNeeded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const password = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const open = () => setNeeded(true);
    addEventListener(LOGIN_REQUIRED, open);
    return () => removeEventListener(LOGIN_REQUIRED, open);
  }, []);

  const submit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const body = JSON.stringify(Object.fromEntries(new FormData(e.currentTarget)));
    setBusy(true); setError('');
    try {
      await api('/session', { method: 'POST', body });
      location.reload(); // the form stays busy until the page is gone
    } catch (err) {
      const { code, message } = err as ApiError;
      setError(code === 'login_failed' ? 'Wrong name or password.' : `Not logged in. ${message}`);
      setBusy(false);
      if (code === 'login_failed') password.current!.value = '';
      password.current?.focus();
    }
  };

  if (!needed) return children;
  return (
    <main className="login">
      <p className="login-brand"><img src="/icon.svg" alt="" width={36} height={36} />Market Signals</p>
      <form className="card form" aria-labelledby="login-title" onSubmit={submit}>
        <h1 id="login-title">Log in</h1>
        <label>Name<input name="user" autoComplete="username" autoCapitalize="off" spellCheck={false} autoFocus required /></label>
        <label>Password<input ref={password} name="password" type="password" autoComplete="current-password" required /></label>
        {error && <div className="msg err" role="alert">{error}</div>}
        <button type="submit" disabled={busy}>Log in</button>
      </form>
    </main>
  );
}
