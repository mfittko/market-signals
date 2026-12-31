'use client';
import { useRouter } from 'next/navigation';
import { useEffect, useLayoutEffect, useReducer, useRef, useState } from 'react';
import { api } from '@/lib/api';
import { LABELS } from '@/lib/settings';
import { activeProvider, DEFAULT_MODEL, llmPatch, withFlatModel, type StoredModel } from '@/lib/llm-patch';
import { Card } from '@/components/ui';
import { AlertsCard, CardSave, DesignCard, FilterCard, FilterModelCard, ModelPrice, PredictionCard, unlessEdited, VoiceCard, WatchersCard, type Run } from '@/components/MoreSettings';
import { AlpacaKey } from '@/components/AlpacaKey';
import { AlpacaPrices } from '@/components/AlpacaPrices';
import { OandaPrices } from '@/components/OandaPrices';
import { SettingsFrame, SettingsTabs } from '@/components/SettingsTabs';

type LlmSettings = StoredModel & { maxCompletionTokens?: number };
const PROVIDERS = ['openai-compatible', 'openai', 'anthropic', 'claude-code', 'pi', 'none'];
const NO_GO_BACKEND = ['pi', 'anthropic']; // FlipJudge.backend in internal/api/flip_judge.go refuses each call of these
const MASK = '•••';

export default function SettingsPage() {
  const router = useRouter();
  // the messages of a paused bot link to #bots, the old place of the bots; only the browser sees the hash
  useEffect(() => {
    const leave = (e?: Event) => {
      if (location.hash !== '#bots') return;
      e?.stopImmediatePropagation(); // the tabs would write the address, which cancels the change of the page
      router.replace('/bots');
    };
    leave();
    addEventListener('hashchange', leave, true);
    return () => removeEventListener('hashchange', leave, true);
  }, [router]);
  const [keyChange, keyChanged] = useReducer((n: number) => n + 1, 0); // the card of the prices follows the card of the key

  return (
    <SettingsFrame title="Settings" aside={<LogOut />}>{({ s, reload: reloadAll, epoch }) => (
      <SettingsTabs cards={[
        // this card shows the held settings, and a new key would drop its message and focus
        ['providers', <AlpacaKey changed={keyChanged} />],
        ['providers', <AlpacaPrices keyChange={keyChange} />],
        ['providers', <OandaPrices reload={reloadAll} />],
        ['alerts', <WatchersCard reload={reloadAll} />],
        ['theme', <DesignCard />],
        ['models', <CardSave name="Chat and model" reload={reloadAll}>{(save) => <LlmCard key={epoch} s={s} {...save} />}</CardSave>],
        ['models', <FilterModelCard s={s} reload={reloadAll} epoch={epoch} />],
        ['alerts', <CardSave name="Alerts and notifications" reload={reloadAll}>{(save) => <AlertsCard s={s} {...save} epoch={epoch} reload={reloadAll} />}</CardSave>],
        ['filter', <CardSave name="Signal filter and news" reload={reloadAll}>{(save) => <FilterCard key={epoch} s={s} {...save} />}</CardSave>],
        ['models', <CardSave name="Prediction model" reload={reloadAll}>{(save) => <PredictionCard key={epoch} s={s} {...save} />}</CardSave>],
        ['models', <CardSave name="Voice" reload={reloadAll}>{(save) => <VoiceCard key={epoch} s={s} {...save} />}</CardSave>],
      ]} />
    )}</SettingsFrame>
  );
}

// The user name and the logout, only while a login is configured. A failed read of the session shows neither.
function LogOut() {
  const [user, setUser] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const button = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => { if (error) button.current?.focus(); }, [error]); // the disabled button lost the focus
  useEffect(() => { api<{ user: string; login: boolean }>('/session').then((s) => { if (s.login) setUser(s.user); }).catch(() => {}); }, []);
  const logOut = async () => {
    setBusy(true); setError('');
    try {
      await api('/session', { method: 'DELETE' });
      location.reload(); // drops the data that this tab holds, and the first read then opens the login form
    } catch (e) { setError(`Not logged out. ${(e as Error).message}`); setBusy(false); }
  };
  if (!user) return null;
  return (
    <div className="left">
      {error && <span className="msg err" role="alert">{error}</span>}
      <span className="muted small">Logged in as {user}</span>
      <button ref={button} type="button" className="ghost" disabled={busy} onClick={() => void logOut()}>Log out</button>
    </div>
  );
}

// Every save sends only the fields that changed. Keys are write-only: blank keeps the stored key.
function LlmCard({ s, run, busy }: { s: LlmSettings; run: Run; busy: boolean }) {
  const active = activeProvider(s);
  const flat = s.model;
  const models = withFlatModel(s.models ?? {}, active, flat);
  const [provider, setProvider] = useState(active);
  const [model, setModel] = useState(models[active] ?? '');
  const [base, setBase] = useState(s.OPENAI_BASE_URL ?? '');
  const [key, setKey] = useState('');
  const [akey, setAkey] = useState('');
  const [tokens, setTokens] = useState(String(s.maxCompletionTokens ?? ''));
  const needsBase = provider === 'openai-compatible';
  const priced = provider === 'openai' ? model.trim() || DEFAULT_MODEL : needsBase ? model.trim() : '';
  const noBackend = (p: string) => NO_GO_BACKEND.includes(p);
  // baseline: what this card last loaded or saved, advanced by run() after each successful save
  const bl = useRef<Record<string, unknown>>({ provider: active, model: flat, models: s.models ?? {}, OPENAI_BASE_URL: s.OPENAI_BASE_URL ?? '', maxCompletionTokens: s.maxCompletionTokens });
  // each provider with a key field answers no call without its key
  const keyRule = (stored?: string) => (stored === MASK ? {} : { required: true, pattern: '.*\\S.*', title: 'an API key' });
  const onProvider = (p: string) => { setProvider(p); setModel(models[p] ?? ''); };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    let sent: Record<string, unknown> = {};
    const patch = () => {
      const last = bl.current as { provider: string; model?: string; models?: Record<string, string> };
      return sent = llmPatch({ provider, model, tokens, base, needsBase, key, akey, models: last.models ?? {}, active: last.provider, flat: last.model });
    };
    void run(patch, noBackend(provider) ? 'Saved.' : 'Saved. The next calls use these settings.', bl)
      .then((ok) => {
        // a key of another provider was not sent and stays in its field
        if (ok && sent.OPENAI_API_KEY) setKey(unlessEdited(key));
        if (ok && sent.ANTHROPIC_API_KEY) setAkey(unlessEdited(akey));
      });
  };

  return (
    <Card title="Chat and model" aside={<span className="muted small">active: {active}</span>}>
      <form onSubmit={submit} className="form">
        <label>Provider
          <select value={provider} onChange={(e) => onProvider(e.target.value)}>{PROVIDERS.filter((p) => p === active || p === provider || !noBackend(p)).map((p) => <option key={p} value={p}>{p}</option>)}</select>
        </label>
        {noBackend(provider) && <p className="small">This provider is not supported. Choose another one.</p>}
        {provider !== 'none' && provider !== 'pi' && (
          <label>{LABELS.models}
            <input value={model} onChange={(e) => setModel(e.target.value)} autoCapitalize="off" spellCheck={false}
              placeholder={provider === 'openai' ? DEFAULT_MODEL : undefined} required={needsBase} pattern={needsBase ? '.*\\S.*' : undefined} title={needsBase ? 'a model name' : undefined} />
          </label>
        )}
        {priced && <ModelPrice model={priced} />}
        {needsBase && <label>{LABELS.OPENAI_BASE_URL}<input value={base} onChange={(e) => setBase(e.target.value)} inputMode="url" autoCapitalize="off" spellCheck={false}
          required pattern="\s*https?://\S+\s*" title="an address that starts with http:// or https://" /></label>}
        {(provider === 'openai' || provider === 'openai-compatible') && (
          <label>API key {s.OPENAI_API_KEY === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
            <input type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" placeholder={s.OPENAI_API_KEY === MASK ? MASK : ''} {...keyRule(s.OPENAI_API_KEY)} />
          </label>
        )}
        {provider === 'anthropic' && (
          <label>API key {s.ANTHROPIC_API_KEY === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
            <input type="password" value={akey} onChange={(e) => setAkey(e.target.value)} autoComplete="off" placeholder={s.ANTHROPIC_API_KEY === MASK ? MASK : ''} {...keyRule(s.ANTHROPIC_API_KEY)} />
          </label>
        )}
        {provider === 'claude-code' && <p className="small muted">Uses your local Claude Code login. No key is stored.</p>}
        {provider === 'claude-code' && <p className="small muted">Only the chat, and the alert filter without its own model, use Claude Code. The other parts need a stored API key.</p>}
        {(provider === 'openai' || provider === 'openai-compatible') && (
          <p className="small muted">The chat, the paper bots, agents with the runtime llm, the strategy coach and the news use this model. The alert filter uses it too, unless it has its own.</p>
        )}
        <label>{LABELS.maxCompletionTokens}<input value={tokens} onChange={(e) => setTokens(e.target.value.replace(/\D/g, ''))} inputMode="numeric" /></label>
        <div><button type="submit" disabled={busy}>Save</button></div>
      </form>
    </Card>
  );
}
