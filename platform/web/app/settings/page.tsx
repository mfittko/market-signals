'use client';
import Link from 'next/link';
import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';
import { api } from '@/lib/api';
import { goOnly, inTurn, LABELS, loadSettings, useGoOnly, useGoSave, useSettings, type Bots } from '@/lib/settings';
import { changedPatch } from '@/lib/settings-merge';
import { activeProvider, llmPatch, withFlatModel } from '@/lib/llm-patch';
import { Card, Loading } from '@/components/ui';
import { AlertsCard, CardSave, FilterCard, PredictionCard, SaveNote, unlessEdited, WatchersCard, type Base, type Run } from '@/components/MoreSettings';

type Settings = {
  provider?: string; activeProvider?: string; model?: string; models?: Record<string, string>; providerDefaultModels?: Record<string, string>;
  OPENAI_BASE_URL?: string; OPENAI_API_KEY?: string; ANTHROPIC_API_KEY?: string; maxCompletionTokens?: number;
  NEWSAPI_AI_MODE?: string; GNEWS_MODE?: string; sentinelSourceFootnotes?: string;
  bot?: { bots?: Bots };
};
const PROVIDERS = ['openai-compatible', 'openai', 'anthropic', 'claude-code', 'pi', 'none'];
const NO_GO_BACKEND = ['pi', 'anthropic']; // FlipJudge.backend in internal/api/flip_judge.go refuses each call of these
const MASK = '•••';

// Every save sends only the fields that changed. Keys are write-only: blank keeps the stored key.
// The console proxy accepts only known keys (consoleSettingsKeys in internal/api/proxy.go); a new field goes there too.
async function save(patch: object) {
  return api<{ ok: boolean; error?: string }>('/engine/settings', { method: 'POST', body: JSON.stringify(patch) });
}

function useSave(reload: () => Promise<void>) {
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const run = async (build: () => Record<string, unknown>, text = 'Saved.', base: Base): Promise<boolean> => {
    if (busy) return false;
    const patch = build();
    setBusy(true); setMsg(null);
    try {
      // Re-read just before writing. Send only what the operator changed against the card baseline: the values it last loaded or saved.
      await inTurn(async () => {
        const fresh = await api<Settings>('/engine/settings');
        await save(changedPatch(base.current, fresh as Record<string, unknown>, patch));
      });
      Object.assign(base.current, patch);
      setMsg({ ok: true, text }); await reload(); return true;
    }
    catch (e) { setMsg({ ok: false, text: e instanceof Error ? e.message : String(e) }); return false; }
    finally { setBusy(false); }
  };
  return { run, busy, msg };
}

export default function SettingsPage() {
  const [s, setS] = useState<Settings | null>(null);
  const [error, setError] = useState<string | null>(null);
  const reload = useCallback(async () => {
    try { setS(await api<Settings>('/engine/settings')); setError(null); }
    catch (e) { setError(e instanceof Error ? e.message : String(e)); }
  }, []);
  // The Go settings say whether an engine file is set, so they are read first. They also wait for the queued saves.
  const [loaded, setLoaded] = useState(false);
  const load = useCallback(async () => {
    const ok = await loadSettings();
    if (!goOnly()) await reload();
    setLoaded(true);
    return ok;
  }, [reload]);
  useEffect(() => { void load(); }, [load]);
  const { run, busy, msg } = useSave(reload);
  const go = useSettings();
  const noEngine = useGoOnly();
  const goBot = go.data?.owners?.bot === 'go';
  // the Reload action of a conflict: the cards start again from the values just read
  const [epoch, setEpoch] = useState(0);
  const watchers = useRef<HTMLDivElement>(null);
  const reloadAll = useCallback(async () => {
    const ok = await load();
    // the engine watcher list is empty until its own read answers; keep its height, so the page does not jump
    if (!goOnly() && watchers.current) watchers.current.style.minHeight = `${watchers.current.offsetHeight}px`;
    if (ok || !goOnly()) setEpoch((n) => n + 1); // a failed read of the only source keeps the drafts
    return ok;
  }, [load]);
  // the Reload button of the page for two failed reads: it goes away on success, so the heading takes the focus
  const [retry, setRetry] = useState<'running' | 'done' | null>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => { if (retry === 'done') heading.current?.focus({ preventScroll: true }); }, [retry]);
  const title = <h1 ref={heading} tabIndex={-1}>Settings</h1>;

  // Neither source answered, so the page cannot know whether an engine file is set.
  if (!go.data && go.error && error) return (
    <main className="wrap"><h1>Settings</h1>
      <div className="msg err" role="alert">The settings could not be read: {go.error}</div>
      <p><button type="button" onClick={() => { setRetry('running'); void load().then(() => setRetry('done')); }}>{go.loading > 0 ? 'Loading…' : 'Reload'}</button></p>
    </main>
  );
  // Go answered and the new engine read still runs, so the held engine error is old.
  if (retry === 'running') return <main className="wrap"><Loading full /></main>;
  // The bot card of the Go bot needs no engine.
  if (!noEngine && error && !goBot) return <main className="wrap">{title}<div className="msg err" role="alert">{error}</div></main>;
  // Without an engine file, the cards start only from the values of this visit; the tab may still hold older ones.
  if (noEngine ? !loaded : !s && !goBot) return <main className="wrap"><Loading full /></main>;
  const engine = noEngine || error ? null : s;
  const stored: Settings = go.data?.settings ?? {};
  const values = noEngine ? { ...stored, activeProvider: activeProvider(stored) } : engine;
  const saver = { run, busy, reload: reloadAll };

  return (
    <main className="wrap">
      <div className="top"><div className="left">{title}{engine && <span className="muted">{goBot ? 'Most of these cards edit' : 'These edit'} the trading engine&apos;s own settings file.</span>}</div></div>
      <div aria-live="polite">{msg && <div className={`msg ${msg.ok ? 'ok' : 'err'}`} role={msg.ok ? 'status' : 'alert'}>{msg.text}</div>}</div>
      {!noEngine && error && <p className="msg err" role="alert">The other settings need the engine, which did not answer: {error}</p>}
      <div className="grid two">
        {values && <div className="grid">
          <CardSave name="Chat and model" {...saver}>{(save) => <LlmCard key={epoch} s={values} {...save} />}</CardSave>
          <CardSave name="Alerts and notifications" {...saver}>{(save) => <AlertsCard s={values} {...save} epoch={epoch} reload={reloadAll} />}</CardSave>
          <CardSave name="Signal filter and news" {...saver}>{(save) => <FilterCard key={epoch} s={values} {...save} />}</CardSave>
          <CardSave name="Prediction model" {...saver}>{(save) => <PredictionCard key={epoch} s={values} {...save} />}</CardSave>
        </div>}
        <div className="grid">
          {/* without an engine file the card shows the held settings, and a new key would drop its message and focus */}
          {values && <div ref={watchers}><WatchersCard key={noEngine ? 'go' : epoch} reload={reloadAll} /></div>}
          {goBot ? <GoBotsCard bots={go.data?.settings.bot?.bots ?? {}} loading={go.loading > 0} reload={reloadAll} watcherCard={!!values} /> : values && (go.data || go.error) && <BotsCard s={values} />}
        </div>
      </div>
    </main>
  );
}

function LlmCard({ s, run, busy }: { s: Settings; run: Run; busy: boolean }) {
  const noEngine = useGoOnly();
  const active = s.activeProvider ?? s.provider ?? 'none';
  const flat = noEngine ? s.model : undefined; // the engine moves the flat model itself
  const models = withFlatModel(s.models ?? {}, active, flat);
  const [provider, setProvider] = useState(active);
  const [model, setModel] = useState(models[active] ?? '');
  const [base, setBase] = useState(s.OPENAI_BASE_URL ?? '');
  const [key, setKey] = useState('');
  const [akey, setAkey] = useState('');
  const [tokens, setTokens] = useState(String(s.maxCompletionTokens ?? ''));
  const needsBase = provider === 'openai-compatible';
  const noBackend = (p: string) => noEngine && NO_GO_BACKEND.includes(p);
  // baseline: what this card last loaded or saved, advanced by run() after each successful save
  const bl = useRef<Record<string, unknown>>({ provider: active, model: flat, models: s.models ?? {}, OPENAI_BASE_URL: s.OPENAI_BASE_URL ?? '', maxCompletionTokens: s.maxCompletionTokens });
  const onProvider = (p: string) => { setProvider(p); setModel(models[p] ?? ''); };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    let sent: Record<string, unknown> = {};
    const patch = () => {
      const last = bl.current as { provider: string; model?: string; models?: Record<string, string> };
      return sent = llmPatch({ provider, model, tokens, base, needsBase, key, akey, models: last.models ?? {}, active: last.provider, flat: last.model, goOnly: noEngine });
    };
    void run(patch, noBackend(provider) ? 'Saved.' : noEngine ? 'Saved. Chat, the signal filter and the bot use these settings from their next call.' : 'Saved. The engine uses the new provider for chat, the signal filter and the bot from their next call.', bl)
      .then((ok) => {
        // without an engine file, a key of another provider was not sent and stays in its field
        if (ok && (!noEngine || sent.OPENAI_API_KEY)) setKey(unlessEdited(key));
        if (ok && (!noEngine || sent.ANTHROPIC_API_KEY)) setAkey(unlessEdited(akey));
      });
  };

  return (
    <Card title="Chat and model" aside={<span className="muted small">active: {active}</span>}>
      <form onSubmit={submit} className="form">
        <label>Provider
          <select value={provider} onChange={(e) => onProvider(e.target.value)}>{PROVIDERS.filter((p) => p === active || p === provider || !noBackend(p)).map((p) => <option key={p} value={p}>{p}</option>)}</select>
        </label>
        {noBackend(provider) && <p className="small">Go cannot run this provider. Choose another one.</p>}
        {provider !== 'none' && provider !== 'pi' && (
          <label>{LABELS.models}
            <input value={model} onChange={(e) => setModel(e.target.value)} placeholder={s.providerDefaultModels?.[provider] ?? ''} autoCapitalize="off" spellCheck={false} />
          </label>
        )}
        {needsBase && <label>{LABELS.OPENAI_BASE_URL}<input value={base} onChange={(e) => setBase(e.target.value)} inputMode="url" autoCapitalize="off" spellCheck={false}
          {...(noEngine ? { required: true, pattern: '\\s*https?://\\S+\\s*', title: 'an address that starts with http:// or https://' } : {})} /></label>}
        {(provider === 'openai' || provider === 'openai-compatible') && (
          <label>API key {s.OPENAI_API_KEY === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
            <input type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" placeholder={s.OPENAI_API_KEY === MASK ? MASK : ''} />
          </label>
        )}
        {provider === 'anthropic' && (
          <label>API key {s.ANTHROPIC_API_KEY === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
            <input type="password" value={akey} onChange={(e) => setAkey(e.target.value)} autoComplete="off" placeholder={s.ANTHROPIC_API_KEY === MASK ? MASK : ''} />
          </label>
        )}
        {provider === 'claude-code' && <p className="small muted">Uses your local Claude Code login. No key is stored.</p>}
        <label>{LABELS.maxCompletionTokens}<input value={tokens} onChange={(e) => setTokens(e.target.value.replace(/\D/g, ''))} inputMode="numeric" /></label>
        <div><button type="submit" disabled={busy}>{busy && !noEngine ? 'Saving…' : 'Save'}</button></div>
      </form>
    </Card>
  );
}

// Read-only while Node owns the bot: the console proxy accepts only the settings this page writes and refuses bot writes, because the switch
// and the allocation change what the engine trades on the paper ledger. Console agents only advise.
function BotsCard({ s }: { s: Settings }) {
  const noEngine = useGoOnly();
  return (
    <BotTable title={noEngine ? 'Paper bots' : 'Engine bots (paper)'} bots={s.bot?.bots ?? {}}>
      <p className="small muted">Paper trading only. {noEngine ? 'This card is read-only until Go owns the paper bot.' : <>Switch bots and change allocation in the engine&apos;s own settings page.</>} Agents on this console only advise. They never place orders on the paper portfolio.</p>
    </BotTable>
  );
}

// While Go owns the bot, the switch saves to the Go settings. The patch carries the whole stored bot block,
// because the api replaces it, and changes one enabled field.
function GoBotsCard({ bots, loading, reload, watcherCard }: { bots: Bots; loading: boolean; reload: () => Promise<boolean>; watcherCard: boolean }) {
  const saving = useGoSave(watcherCard);
  const card = useRef<HTMLDivElement>(null);
  const flip = (combo: string, enabled: boolean) => void saving.save(({ bot }) => ({
    bot: { ...bot, bots: { ...bot?.bots, [combo]: { ...bot?.bots?.[combo], enabled } } },
  }), `Saved. The ${combo.replace('|', ' ')} paper bot is ${enabled ? 'on' : 'off'}.`);
  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="Paper bots">
      <BotTable title="Paper bots" bots={bots} control={(combo, name, on) => (
        <label style={{ display: 'inline-grid', placeItems: 'center', minWidth: 24, minHeight: 24 }}>
          <input type="checkbox" checked={on} disabled={loading} onChange={(e) => flip(combo, e.target.checked)} aria-label={`${name} paper bot`} />
        </label>
      )}>
        <SaveNote saving={saving} reload={reload} card={card} />
        <p className="small muted">Paper trading only. A bot that is off opens nothing. Its open position keeps its stop and target. This card changes only on and off. Change allocation, risk, leverage and strategy with PATCH /api/v1/settings. Agents on this console only advise. They never place orders on the paper portfolio.</p>
      </BotTable>
    </div>
  );
}

type BotControl = (combo: string, name: string, on: boolean) => ReactNode;
function BotTable({ title, bots, control, children }: { title: string; bots: Bots; control?: BotControl; children: ReactNode }) {
  const rows = Object.entries(bots);
  return (
    <Card title={title} aside={<span className="muted small">{rows.filter(([, b]) => b?.enabled).length} of {rows.length} on</span>}>
      {rows.length === 0 ? <div className="empty">No bots configured.</div> : (
        <div className="scroll"><table>
          <thead><tr><th>Bot</th><th>On</th><th>Allocation %</th></tr></thead>
          <tbody>{rows.map(([combo, b]) => {
            const [inst, gran] = combo.split('|').map((p) => p.trim());
            return (
              <tr key={combo}>
                <td><Link href={`/instruments/${inst.toLowerCase().replace('/', '-')}`}>{inst} {gran}</Link><div className="small muted">{b?.strategyName}</div></td>
                <td>{control ? control(combo, `${inst} ${gran}`, !!b?.enabled) : b?.enabled ? 'on' : 'off'}</td>
                <td className="num">{b?.allocationPct ?? '–'}</td>
              </tr>
            );
          })}</tbody>
        </table></div>
      )}
      {children}
    </Card>
  );
}
