'use client';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api, LOGIN_REQUIRED, type ApiError } from '@/lib/api';

// The login form over the page. It opens when an answer asks for a login, and nothing but a login closes it, because the
// page can read nothing without one. The reload after the login keeps the address, so a link still opens its target.
export function LoginDialog() {
  const [needed, setNeeded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  const password = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const open = () => setNeeded(true);
    addEventListener(LOGIN_REQUIRED, open);
    return () => removeEventListener(LOGIN_REQUIRED, open);
  }, []);
  useEffect(() => { if (needed) dialog.current?.showModal(); }, [needed]);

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

  if (!needed) return null;
  return (
    <dialog ref={dialog} aria-labelledby="login-title" closedby="none" onCancel={(e) => e.preventDefault()}>
      <form className="form" onSubmit={submit}>
        <h2 id="login-title">Log in</h2>
        <label>Name<input name="user" autoComplete="username" autoCapitalize="off" spellCheck={false} required /></label>
        <label>Password<input ref={password} name="password" type="password" autoComplete="current-password" required /></label>
        {error && <div className="msg err" role="alert">{error}</div>}
        <div className="dialog-actions"><button type="submit" disabled={busy}>Log in</button></div>
      </form>
    </dialog>
  );
}
