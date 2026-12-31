'use client';
import Link from 'next/link';
import { Fragment, useCallback, useEffect, useLayoutEffect, useReducer, useRef, useState, type ReactNode } from 'react';
import { api, noSignals, slugOf, type ApiError, type BotPause, type Health } from '@/lib/api';
import { decisionsLink, pairOf, pausesOf } from '@/lib/bots';
import { LABELS, loadSettings, operatorFailure, putPaidDecisions, settingsReads, useGoSave, useSettings, type BotEntry, type Bots } from '@/lib/settings';
import { activeProvider, DEFAULT_MODEL, llmPatch, withFlatModel, type StoredModel } from '@/lib/llm-patch';
import { Card, ConfirmDialog, Loading } from '@/components/ui';
import { AlertsCard, CardSave, DesignCard, FilterCard, FilterModelCard, GRANS, ModelPrice, PredictionCard, SaveNote, unlessEdited, VoiceCard, WatchersCard, type Run } from '@/components/MoreSettings';
import { AlpacaKey } from '@/components/AlpacaKey';
import { AlpacaPrices } from '@/components/AlpacaPrices';
import { OandaPrices } from '@/components/OandaPrices';
import { SettingsTabs } from '@/components/SettingsTabs';

type LlmSettings = StoredModel & { maxCompletionTokens?: number };
const PROVIDERS = ['openai-compatible', 'openai', 'anthropic', 'claude-code', 'pi', 'none'];
const NO_GO_BACKEND = ['pi', 'anthropic']; // FlipJudge.backend in internal/api/flip_judge.go refuses each call of these
const MASK = '•••';

export default function SettingsPage() {
  // The cards wait for the first read of this visit, which waits for the queued saves. If it fails while the tab already holds
  // settings, the cards start from the held values and each card shows the error. Without held settings there is no card.
  const [loaded, setLoaded] = useState(false);
  const load = useCallback(async () => {
    const ok = await loadSettings();
    setLoaded(true);
    return ok;
  }, []);
  useEffect(() => { void load(); }, [load]);
  const { data, error, loading } = useSettings();
  // the Reload action of a conflict: the cards start again from the values just read
  const [epoch, setEpoch] = useState(0);
  const reloadAll = useCallback(async () => {
    const ok = await load();
    if (ok) setEpoch((n) => n + 1); // a failed read keeps the drafts
    return ok;
  }, [load]);
  const [keyChange, keyChanged] = useReducer((n: number) => n + 1, 0); // the card of the prices follows the card of the key
  // the Reload button of the page for a failed first read: it goes away on success, so the heading takes the focus
  const [recovered, setRecovered] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => { if (recovered) heading.current?.focus({ preventScroll: true }); }, [recovered]);

  if (!loaded) return <main className="wrap"><Loading full /></main>;
  if (!data) return (
    <main className="wrap"><h1>Settings</h1>
      <div className="msg err" role="alert">The settings could not be read: {error}</div>
      <p><button type="button" onClick={() => void load().then(setRecovered)}>{loading > 0 ? 'Loading…' : 'Reload'}</button></p>
    </main>
  );
  const s = data.settings;

  return (
    <main className="wrap settings-page">
      <div className="top"><div className="left"><h1 ref={heading} tabIndex={-1}>Settings</h1></div><LogOut /></div>
      <SettingsTabs cards={[
        // these two cards show the held settings, and a new key would drop their message and focus
        ['bots', <GoBotsCard bots={s.bot?.bots ?? {}} loading={loading > 0} reload={reloadAll} epoch={epoch} />],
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
    </main>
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

type StrategySummary = { name: string; activeVersion: number | null; archived: boolean };

// Each patch carries the whole stored bot block, because the api replaces it, and changes one field of one bot.
function GoBotsCard({ bots, loading, reload, epoch }: { bots: Bots; loading: boolean; reload: () => Promise<boolean>; epoch: number }) {
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const save = (combo: string, field: BotEntry, done: string) => saving.save(({ bot }) => ({
    bot: { ...bot, bots: { ...bot?.bots, [combo]: { ...bot?.bots?.[combo], ...field } } },
  }), done);
  // The strategies that a bot can use, undefined before the answer and null after a failed read.
  const [strategies, setStrategies] = useState<string[] | null>();
  useEffect(() => {
    api<{ strategies: StrategySummary[] }>('/strategies')
      .then((r) => setStrategies(r.strategies.filter((x) => !x.archived && x.activeVersion != null).map((x) => x.name)))
      .catch(() => setStrategies(null));
  }, []);
  // The pauses by pair, undefined before the first answer. An ended pause keeps its pair with null, so the row of a pair
  // without a bot entry stays with its result. After a failed read, the last known pauses stay and unread holds the error.
  const [pauses, setPauses] = useState<Map<string, BotPause | null>>();
  const [unread, setUnread] = useState('');
  const [health, setHealth] = useState<Health>(); // undefined before the first answer and after a failed read
  const reads = useRef(0); // only the newest read counts
  const readAgain = useCallback(async () => {
    const n = ++reads.current;
    try {
      const now = await api<Health>('/health');
      if (n !== reads.current) return;
      setHealth(now);
      setPauses((old) => new Map([...[...(old?.keys() ?? [])].map((pair) => [pair, null] as const), ...pausesOf(now)]));
      setUnread('');
    } catch (e) { if (n === reads.current) { setHealth(undefined); setUnread(e instanceof Error ? e.message : String(e)); } }
  }, []);
  useEffect(() => { void readAgain(); }, [readAgain]);
  // The dialog covers the note. A refusal that is visible when it opens was read, so only a conflict stays for its Reload.
  const paidOpened = () => saving.setNote((old) => (old && !old.ok && !old.conflict ? null : old));
  // Without a state, the answer of the api was lost. A refusal found here is unread or an open conflict, so it keeps its
  // text and its Reload button, and only the newest result of the switch follows it.
  const paidChanged = (on?: boolean) => {
    if (on !== undefined) {
      setHealth((old) => old && { ...old, botModelCalls: on });
      const text = `Paid decisions are ${on ? 'on' : 'off'}.`;
      saving.setNote((old) => (old && !old.ok && (!old.conflict || old.stale === settingsReads())
        ? { ...old, text: `${old.text.replace(/ Paid decisions are (on|off)\./, '')} ${text}` } : { ok: true, text }));
    }
    void readAgain();
  };
  const known = new Set(Object.keys(bots).map(pairOf));
  const rows: Rows = { ...bots, ...Object.fromEntries([...(pauses?.keys() ?? [])].filter((pair) => !known.has(pair)).map((pair) => [pair, undefined])) };
  const on = Object.entries(rows).filter(([combo, b]) => b?.enabled && !pauses?.get(pairOf(combo))).length;
  const paused = Object.entries(rows).filter(([combo, b]) => !isOff(b) && pauses?.get(pairOf(combo))).length;
  const count = unread ? 'state unknown' : pauses ? `${on} of ${Object.keys(rows).length} on${paused ? `, ${paused} paused` : ''}` : 'reading state…';
  return (
    // without an id, because the browser would scroll the row of tabs away for #bots
    <div ref={card} tabIndex={-1} role="group" aria-label="Paper bots">
      <BotTable bots={rows} count={count} fields={(combo, name, bot) => bot && <BotFields key={epoch} name={name} bot={bot} strategies={strategies} loading={loading}
        save={(field, done) => save(combo, field, done)} />} control={(combo, name, bot) => {
        const pair = pairOf(combo);
        return <div className="bot-control">
          {bot && <label style={{ display: 'inline-grid', placeItems: 'center', minWidth: 24, minHeight: 24 }}>
            <input type="checkbox" checked={!!bot.enabled} disabled={loading} aria-label={`${name} paper bot`}
              onChange={(e) => void save(combo, { enabled: e.target.checked }, `Saved. The ${name} paper bot is ${e.target.checked ? 'on' : 'off'}.`)} />
          </label>}
          {pauses?.has(pair) ? <PausedBot name={name} off={isOff(bot)} pause={pauses.get(pair)} unread={!!unread} readAgain={readAgain}
            ended={() => setPauses((old) => new Map(old).set(pair, null))} /> : unread && <div className="small"><strong>State unknown</strong></div>}
        </div>;
      }}>
        {unread && <p className="msg err" role="alert">The state of the paper bots could not be read: {unread}. Reload the page to try again.</p>}
        {strategies === null && <p className="msg err" role="alert">The strategies could not be read. Reload the page to try again.</p>}
        <PaidDecisions health={health} opened={paidOpened} changed={paidChanged} />
        <SaveNote saving={saving} reload={reload} card={card} />
        <AddBot loading={loading} add={(pair) => {
          const name = pair.replace('|', ' ');
          if (known.has(pair)) saving.setNote({ ok: false, text: `The ${name} paper bot exists already.` });
          else void save(pair, { enabled: false }, `Added. The ${name} paper bot is off.`);
        }} />
        <p className="small muted">Paper trading only. A bot that is off opens nothing. Its open position keeps its stop and target. A strategy can exclude a pair, and then the bot opens nothing there.</p>
      </BotTable>
    </div>
  );
}

// The switch for the paid model calls of all bots. The token leaves its field with each try, and nothing keeps it.
function PaidDecisions({ health, opened, changed }: { health?: Health; opened: () => void; changed: (on?: boolean) => void }) {
  const [ask, setAsk] = useState({ on: false, cap: 0 }); // fixed while the dialog is open, so a late read cannot reverse the change
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  const token = useRef<HTMLInputElement>(null);
  const clearToken = () => { if (token.current) token.current.value = ''; };
  const send = async () => {
    const typed = token.current?.value ?? '';
    clearToken();
    setBusy(true); setRefusal('');
    try {
      const stored = await putPaidDecisions(ask.on, typed);
      dialog.current?.close();
      changed(stored);
    } catch (e) {
      const { badToken, text } = operatorFailure(e as ApiError);
      setRefusal(badToken ? 'Not changed. The api did not accept the operator token.' : text !== undefined ? `Not changed. ${text}.` : 'The change was not confirmed. Check the state shown on the card.');
      token.current?.focus();
      if (text === undefined) changed(); // the api may have stored the change
    }
    setBusy(false);
  };
  const on = health?.botModelCalls;
  const [label, next] = [on ? 'Switch off' : 'Switch on', ask.on ? 'Switch on' : 'Switch off'];
  return <>
    <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 12, marginTop: 12 }}>
      <span>Paid decisions: {on === undefined ? 'state unknown' : on ? 'on' : 'off'}</span>
      {health && on !== undefined && <button type="button" className="ghost" aria-label={`${label} paid decisions`}
        onClick={(e) => { setAsk({ on: !on, cap: health.spend.capUsd }); e.currentTarget.focus(); dialog.current?.showModal(); opened(); }}>{label}</button>}
    </div>
    <ConfirmDialog ref={dialog} title={`${next} paid decisions?`} confirmLabel={next} busy={busy} onConfirm={() => void send()} onClose={() => { clearToken(); setRefusal(''); }}
      fields={<>
        {/* one row, so that the dialog with a refusal fits on a phone that is held sideways */}
        <label className="field" style={{ gridTemplateColumns: 'auto 1fr', alignItems: 'center', columnGap: 12 }}><span>Operator token</span><input ref={token} type="password" autoComplete="off" /></label>
        {refusal && <p className="msg err" role="alert">{refusal}</p>}
      </>}>
      {ask.on ? `Each bot that is on then makes at most one paid model call for each event of its pair. Bots use the OpenAI key from Chat and model. The provider claude-code does not work for bots. Calls stop at the daily limit of $${ask.cap}.`
        : 'The bots then make no new decision. Open positions keep their stop and target.'}
    </ConfirmDialog>
  </>;
}

function AddBot({ loading, add }: { loading: boolean; add: (pair: string) => void }) {
  const [symbols, setSymbols] = useState<string[] | null>(); // undefined before the answer and null after a failed read
  useEffect(() => { api<{ instruments: { symbol: string }[] }>('/desk').then((d) => setSymbols(d.instruments.map((i) => i.symbol).filter((s) => !noSignals(s)).sort())).catch(() => setSymbols(null)); }, []);
  if (symbols === null) return <p className="msg err" role="alert">The instruments could not be read. Reload the page to try again.</p>;
  const submit = (e: React.FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const fields = new FormData(e.currentTarget);
    add(`${fields.get('instrument')}|${fields.get('timeframe')}`);
  };
  return <>
    <form className="form" style={{ gridTemplateColumns: 'minmax(0, 1fr) auto auto', alignItems: 'end', marginTop: 12 }} onSubmit={submit}>
      <label>Instrument
        <select name="instrument" required defaultValue="" disabled={!symbols}>
          <option value="" disabled>Choose an instrument</option>
          {symbols?.map((s) => <option key={s}>{s}</option>)}
        </select>
      </label>
      <label>Timeframe<select name="timeframe" defaultValue="M5">{GRANS.map((g) => <option key={g}>{g}</option>)}</select></label>
      <button type="submit" disabled={loading || !symbols}>Add bot</button>
    </form>
    {/* a plain link, because only a native change of the hash opens another tab; the tab takes the focus, as the link goes out of view */}
    <p className="small muted">A new bot starts switched off. Before you switch it on, choose its <Link href="/strategies">strategy</Link> and tick its pair under <a
      href="/settings#alerts" onClick={() => document.getElementById('settings-tab-alerts')?.focus()}>"Signal alerts per instrument"</a>.</p>
  </>;
}

// The strategy saves on selection. The allocation is a draft until Enter or Save, and a refused save keeps it.
function BotFields({ name, bot, strategies, loading, save }: { name: string; bot: BotEntry; strategies?: string[] | null; loading: boolean; save: (field: BotEntry, done: string) => Promise<boolean> }) {
  const stored = String(bot.allocationPct ?? '');
  const [draft, setDraft] = useState<string>(); // undefined shows the stored value
  const names = [...new Set([...(bot.strategyName ? [bot.strategyName] : []), ...(strategies ?? [])])];
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    const sent = draft ?? stored;
    void save({ allocationPct: Number(sent) }, `Saved. The allocation of the ${name} paper bot is ${Number(sent)}%.`)
      .then((ok) => { if (ok) setDraft((now) => (now === sent ? undefined : now)); });
  };
  return (
    <form className="form bot-fields" onSubmit={submit}>
      <label>Strategy{strategies === null && ' (the list could not be read)'}
        <select className={strategies === null ? 'unread' : undefined} value={bot.strategyName ?? ''} disabled={loading || !strategies} aria-label={`${name} strategy`} title={bot.strategyName || undefined}
          onChange={(e) => void save({ strategyName: e.target.value }, `Saved. The ${name} paper bot uses the strategy ${e.target.value}.`)}>
          {!bot.strategyName && <option value="" disabled>Choose a strategy</option>}
          {names.map((n) => <option key={n} value={n}>{n}</option>)}
        </select>
      </label>
      <label>Allocation %
        <input type="number" inputMode="decimal" required min="0.01" max="100" step="any" title="from 0.01 to 100"
          value={draft ?? stored} onChange={(e) => setDraft(e.target.value)} aria-label={`${name} allocation %`} />
      </label>
      <button type="submit" className={(draft ?? stored) === stored ? 'ghost' : undefined} disabled={loading} aria-label={`Save ${name} allocation`}>Save</button>
    </form>
  );
}

// The pause of one bot beside its switch, with the result of the last resume. Both regions are mounted before a press,
// so a screen reader announces the result. A bot that is off stays off, so its button only clears the pause.
function PausedBot({ name, off, pause, unread, readAgain, ended }: { name: string; off: boolean; pause?: BotPause | null; unread: boolean; readAgain: () => Promise<void>; ended: () => void }) {
  const [result, setResult] = useState<{ id: number; ok: boolean; off: boolean; text: string } | null>(null); // off: the bot was off at the press
  const running = useRef(false);
  const place = useRef<HTMLDivElement>(null);
  // the button goes away with the pause, so the focus moves to the result
  useLayoutEffect(() => { if (result && !pause && document.activeElement === document.body) place.current?.focus(); }, [result, pause]);
  const resume = async (id: number) => {
    if (running.current) return;
    running.current = true;
    setResult({ id, ok: true, off, text: off ? 'Clearing the pause…' : 'Resuming…' });
    const refused = off ? 'Not cleared.' : 'Not resumed.';
    try {
      await api(`/bot-pauses/${id}/resume`, { method: 'POST' });
      ended();
      setResult({ id, ok: true, off, text: `${off ? 'Pause cleared' : 'Resumed'}. Earlier losses no longer count.` });
    } catch (e) {
      const { status, message, body } = e as ApiError;
      // an answer without an api error did not come from the api, which may have stored the resume
      setResult({ id, ok: false, off, text: !body?.error ? `${off ? 'The end of the pause' : 'The resume'} was not confirmed. ${message}.`
        : status === 404 || status === 409 ? `${refused} The pause changed. Check the state shown here.` : `${refused} ${message}. Try again.` });
    }
    running.current = false;
    void readAgain();
  };
  return (
    <div ref={place} tabIndex={-1} role="group" aria-label={`${name} pause`} className="small" style={{ flex: '1 1 140px' }}>
      {(unread || pause) && <strong>{unread ? 'State unknown' : off ? 'Off, loss limit reached' : 'Paused'}</strong>}
      {pause && <>
        <div>{unread && 'Last known state: paused, '}{pause.reason}</div>
        <button type="button" className={off ? 'ghost' : undefined} style={{ marginTop: 4 }} onClick={() => void resume(pause.id)}
          aria-label={off ? `Clear pause of ${name} paper bot` : `Resume ${name} paper bot`}>{off ? 'Clear pause' : 'Resume'}</button>
      </>}
      <div role="status">{result?.ok && (!pause || pause.id === result.id) && <p className="msg ok" style={{ margin: '4px 0 0' }}>{result.text}{result.off && off && !pause && ' The bot is still off.'}</p>}</div>
      <div role="alert">{result && !result.ok && <p className="msg err" style={{ margin: '4px 0 0' }}>{result.text}</p>}</div>
    </div>
  );
}

type Rows = Record<string, BotEntry | undefined>; // a paused pair without a bot entry has none
const isOff = (bot?: BotEntry) => !!bot && !bot.enabled;
type BotControl = (combo: string, name: string, bot?: BotEntry) => ReactNode;
function BotTable({ bots, count, control, fields, children }: { bots: Rows; count: string; control: BotControl; fields: BotControl; children: ReactNode }) {
  const rows = Object.entries(bots);
  return (
    <Card title="Paper bots" aside={<span className="muted small">{count}</span>}>
      {rows.length === 0 ? <div className="empty">No bots configured.</div> : (
        // globals.css changes the display of these elements, which removes their built-in table roles
        <div className="scroll"><table className="bot-table" role="table">
          <thead><tr role="row"><th role="columnheader">Bot</th><th role="columnheader">On</th></tr></thead>
          <tbody>{rows.map(([combo, b]) => {
            const [inst, gran] = pairOf(combo).split('|');
            const more = fields(combo, `${inst} ${gran}`, b);
            return (
              <Fragment key={combo}>
                <tr role="row" className={more ? 'bot-head' : undefined}>
                  <td role="cell"><Link href={`/instruments/${slugOf(inst)}?granularity=${encodeURIComponent(gran)}`}>{inst} {gran}</Link>
                    <div className="bot-links small">
                      <Link href={decisionsLink(pairOf(combo))} aria-label={`Decisions of ${inst} ${gran}`}>Decisions</Link>
                      {b?.strategyName && <Link href={`/strategies?name=${encodeURIComponent(b.strategyName)}`} aria-label={`Read and edit the strategy of ${inst} ${gran}`}>Read and edit</Link>}
                    </div></td>
                  <td role="cell">{control(combo, `${inst} ${gran}`, b)}</td>
                </tr>
                {more && <tr role="row"><td role="cell" colSpan={2}>{more}</td></tr>}
              </Fragment>
            );
          })}</tbody>
        </table></div>
      )}
      {children}
    </Card>
  );
}
