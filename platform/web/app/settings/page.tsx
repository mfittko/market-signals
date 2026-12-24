'use client';
import Link from 'next/link';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { api, type ApiError, type BotPause } from '@/lib/api';
import { pairOf, readPauses } from '@/lib/bots';
import { LABELS, loadSettings, useGoSave, useSettings, type BotEntry, type Bots } from '@/lib/settings';
import { activeProvider, llmPatch, withFlatModel } from '@/lib/llm-patch';
import { Card, Loading } from '@/components/ui';
import { AlertsCard, CardSave, DesignCard, FilterCard, PredictionCard, SaveNote, unlessEdited, WatchersCard, type Run } from '@/components/MoreSettings';

type LlmSettings = {
  provider?: string; model?: string; models?: Record<string, string>;
  OPENAI_BASE_URL?: string; OPENAI_API_KEY?: string; ANTHROPIC_API_KEY?: string; maxCompletionTokens?: number;
  [key: string]: unknown;
};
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
    <main className="wrap">
      <div className="top"><div className="left"><h1 ref={heading} tabIndex={-1}>Settings</h1></div></div>
      <div className="grid two">
        <div className="grid">
          <CardSave name="Chat and model" reload={reloadAll}>{(save) => <LlmCard key={epoch} s={s} {...save} />}</CardSave>
          <CardSave name="Alerts and notifications" reload={reloadAll}>{(save) => <AlertsCard s={s} {...save} epoch={epoch} reload={reloadAll} />}</CardSave>
          <CardSave name="Signal filter and news" reload={reloadAll}>{(save) => <FilterCard key={epoch} s={s} {...save} />}</CardSave>
          <CardSave name="Prediction model" reload={reloadAll}>{(save) => <PredictionCard key={epoch} s={s} {...save} />}</CardSave>
        </div>
        <div className="grid">
          {/* the card shows the held settings, and a new key would drop its message and focus */}
          <WatchersCard reload={reloadAll} />
          <GoBotsCard bots={s.bot?.bots ?? {}} loading={loading > 0} reload={reloadAll} />
          <DesignCard reload={reloadAll} />
        </div>
      </div>
    </main>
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
  const noBackend = (p: string) => NO_GO_BACKEND.includes(p);
  // baseline: what this card last loaded or saved, advanced by run() after each successful save
  const bl = useRef<Record<string, unknown>>({ provider: active, model: flat, models: s.models ?? {}, OPENAI_BASE_URL: s.OPENAI_BASE_URL ?? '', maxCompletionTokens: s.maxCompletionTokens });
  const onProvider = (p: string) => { setProvider(p); setModel(models[p] ?? ''); };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    let sent: Record<string, unknown> = {};
    const patch = () => {
      const last = bl.current as { provider: string; model?: string; models?: Record<string, string> };
      return sent = llmPatch({ provider, model, tokens, base, needsBase, key, akey, models: last.models ?? {}, active: last.provider, flat: last.model });
    };
    void run(patch, noBackend(provider) ? 'Saved.' : 'Saved. Chat, the signal filter and the bot use these settings from their next call.', bl)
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
            <input value={model} onChange={(e) => setModel(e.target.value)} autoCapitalize="off" spellCheck={false} />
          </label>
        )}
        {needsBase && <label>{LABELS.OPENAI_BASE_URL}<input value={base} onChange={(e) => setBase(e.target.value)} inputMode="url" autoCapitalize="off" spellCheck={false}
          required pattern="\s*https?://\S+\s*" title="an address that starts with http:// or https://" /></label>}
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
        <div><button type="submit" disabled={busy}>Save</button></div>
      </form>
    </Card>
  );
}

// The patch of a switch carries the whole stored bot block, because the api replaces it, and changes one enabled field.
function GoBotsCard({ bots, loading, reload }: { bots: Bots; loading: boolean; reload: () => Promise<boolean> }) {
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const flip = (combo: string, enabled: boolean) => void saving.save(({ bot }) => ({
    bot: { ...bot, bots: { ...bot?.bots, [combo]: { ...bot?.bots?.[combo], enabled } } },
  }), `Saved. The ${pairOf(combo).replace('|', ' ')} paper bot is ${enabled ? 'on' : 'off'}.`);
  // The pauses by pair, undefined before the first answer. An ended pause keeps its pair with null, so the row of a pair
  // without a bot entry stays with its result. After a failed read, the last known pauses stay and unread holds the error.
  const [pauses, setPauses] = useState<Map<string, BotPause | null>>();
  const [unread, setUnread] = useState('');
  const reads = useRef(0); // only the newest read counts
  const readAgain = useCallback(async () => {
    const n = ++reads.current;
    try {
      const active = await readPauses();
      if (n !== reads.current) return;
      setPauses((old) => new Map([...[...(old?.keys() ?? [])].map((pair) => [pair, null] as const), ...active]));
      setUnread('');
    } catch (e) { if (n === reads.current) setUnread(e instanceof Error ? e.message : String(e)); }
  }, []);
  useEffect(() => { void readAgain(); }, [readAgain]);
  const known = new Set(Object.keys(bots).map(pairOf));
  const rows: Rows = { ...bots, ...Object.fromEntries([...(pauses?.keys() ?? [])].filter((pair) => !known.has(pair)).map((pair) => [pair, undefined])) };
  const on = Object.entries(rows).filter(([combo, b]) => b?.enabled && !pauses?.get(pairOf(combo))).length;
  const paused = [...(pauses?.values() ?? [])].filter(Boolean).length;
  const count = unread ? 'state unknown' : pauses ? `${on} of ${Object.keys(rows).length} on${paused ? `, ${paused} paused` : ''}` : 'reading state…';
  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="Paper bots">
      <BotTable bots={rows} count={count} control={(combo, name, bot) => {
        const pair = pairOf(combo);
        return <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}>
          {bot && <label style={{ display: 'inline-grid', placeItems: 'center', minWidth: 24, minHeight: 24 }}>
            <input type="checkbox" checked={!!bot.enabled} disabled={loading} onChange={(e) => flip(combo, e.target.checked)} aria-label={`${name} paper bot`} />
          </label>}
          {pauses?.has(pair) ? <PausedBot name={name} pause={pauses.get(pair)} unread={!!unread} readAgain={readAgain}
            ended={() => setPauses((old) => new Map(old).set(pair, null))} /> : unread && <strong className="small">State unknown</strong>}
        </div>;
      }}>
        {unread && <p className="msg err" role="alert">The state of the paper bots could not be read: {unread}. Reload the page to try again.</p>}
        <SaveNote saving={saving} reload={reload} card={card} />
        <p className="small muted">Paper trading only. A bot that is off opens nothing. Its open position keeps its stop and target. This card switches a bot on or off and resumes a paused bot. Change allocation, risk, leverage and strategy with PATCH /api/v1/settings. Agents on this console only advise. They never place orders on the paper portfolio.</p>
      </BotTable>
    </div>
  );
}

// The pause of one bot beside its switch, with the result of the last resume. Both regions are mounted before a press,
// so a screen reader announces the result.
function PausedBot({ name, pause, unread, readAgain, ended }: { name: string; pause?: BotPause | null; unread: boolean; readAgain: () => Promise<void>; ended: () => void }) {
  const [result, setResult] = useState<{ id: number; ok: boolean; text: string } | null>(null);
  const running = useRef(false);
  const place = useRef<HTMLDivElement>(null);
  // the button goes away with the pause, so the focus moves to the result
  useLayoutEffect(() => { if (result && !pause && document.activeElement === document.body) place.current?.focus(); }, [result, pause]);
  const resume = async (id: number) => {
    if (running.current) return;
    running.current = true;
    setResult({ id, ok: true, text: 'Resuming…' });
    try {
      await api(`/bot-pauses/${id}/resume`, { method: 'POST' });
      ended();
      setResult({ id, ok: true, text: 'Resumed. Earlier losses no longer count.' });
    } catch (e) {
      const { status, message, body } = e as ApiError;
      // an answer without an api error did not come from the api, which may have stored the resume
      setResult({ id, ok: false, text: !body?.error ? `The resume was not confirmed. ${message}.`
        : status === 404 || status === 409 ? 'Not resumed. The pause changed. Check the state shown here.' : `Not resumed. ${message}. Try again.` });
    }
    running.current = false;
    void readAgain();
  };
  return (
    <div ref={place} tabIndex={-1} role="group" aria-label={`${name} pause`} className="small" style={{ flex: '1 1 140px' }}>
      {(unread || pause) && <strong>{unread ? 'State unknown' : 'Paused'}</strong>}
      {pause && <>
        <div>{unread && 'Last known state: paused, '}{pause.reason}</div>
        <button type="button" style={{ marginTop: 4 }} onClick={() => void resume(pause.id)} aria-label={`Resume ${name} paper bot`}>Resume</button>
      </>}
      <div role="status">{result?.ok && (!pause || pause.id === result.id) && <p className="msg ok">{result.text}</p>}</div>
      <div role="alert">{result && !result.ok && <p className="msg err">{result.text}</p>}</div>
    </div>
  );
}

type Rows = Record<string, BotEntry | undefined>; // a paused pair without a bot entry has none
type BotControl = (combo: string, name: string, bot?: BotEntry) => ReactNode;
function BotTable({ bots, count, control, children }: { bots: Rows; count: string; control: BotControl; children: ReactNode }) {
  const rows = Object.entries(bots);
  return (
    <Card title="Paper bots" aside={<span className="muted small">{count}</span>}>
      {rows.length === 0 ? <div className="empty">No bots configured.</div> : (
        <div className="scroll"><table>
          <thead><tr><th>Bot</th><th>On</th><th>Allocation %</th></tr></thead>
          <tbody>{rows.map(([combo, b]) => {
            const [inst, gran] = pairOf(combo).split('|');
            return (
              <tr key={combo}>
                <td><Link href={`/instruments/${inst.toLowerCase().replace('/', '-')}`}>{inst} {gran}</Link><div className="small muted">{b?.strategyName}</div></td>
                <td>{control(combo, `${inst} ${gran}`, b)}</td>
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
