'use client';
import Link from 'next/link';
import { useEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import { api, noSignals } from '@/lib/api';
import { FILLED } from '@/lib/copilot-fill';
import { sharedFilterModel, type StoredModel } from '@/lib/llm-patch';
import { LABELS, useGoSave, useSettings } from '@/lib/settings';
import { changedPatch } from '@/lib/settings-merge';
import { rich, t } from '@/lib/text';
import { setLook, shownLook, type Look } from '@/lib/theme';
import { Card, Loading } from '@/components/ui';
import { DEFAULT_PREFS, loadPrefs, savePrefs, useWatchers, type NotifyPrefs } from '@/lib/alerts';

export type MoreSettingsData = {
  watchers?: string; freshBars?: number; filterMaxCompletionTokens?: number;
  llmFallbackProvider?: string; impulseVolMult?: number; impulseVolWindow?: number; impulseCooldownBars?: number;
  NEWSAPI_AI_MODE?: string; GNEWS_MODE?: string; sentinelSourceFootnotes?: string | boolean;
  PUSHOVER_ENABLED?: string | boolean; PUSHOVER_USER?: string; PUSHOVER_TOKEN?: string; notifierBin?: string;
  TYPESAFE_API_KEY?: string; predictionEnabled?: string | boolean; INWORLD_API_KEY?: string;
  voiceSensitivity?: number; voiceSilenceMs?: number; voiceInterrupt?: boolean;
};
type FilterModel = { provider: string; model: string };
export type Base = { current: Record<string, unknown> };
// The patch is built when the save runs, so a queued save sees the baseline that the save before it left.
export type Run = (patch: () => Record<string, unknown>, text: string | undefined, base: Base) => Promise<boolean>;
const MASK = '•••';
const GRANS = ['M1', 'M5', 'M15', 'H1'];
export const READ_LIMIT_MS = 4000; // as the health read of the Desk, so a hanging api cannot hide the switches
const on = (v: unknown) => v === true || v === '1' || v === 'true' || v === 'on';
// clears a saved key field, and keeps a key that was typed during the save
export const unlessEdited = (saved: string) => (now: string) => (now === saved ? '' : now);
const num = (v: string) => (v.trim() === '' ? null : Number(v));

// A ticked box is a watched pair that is not muted. The count in the title includes the muted pairs.
export function WatchersCard() {
  const [symbols, setSymbols] = useState<string[] | null>(); // undefined before the answer and null after a failed read
  useEffect(() => {
    api<{ instruments: { symbol: string }[] }>('/desk', { signal: AbortSignal.timeout(READ_LIMIT_MS) })
      .then((d) => setSymbols(d.instruments.map((i) => i.symbol))).catch(() => setSymbols(null));
  }, []);
  const { watched: got, alerting, toggle, busy, saving, reload } = useWatchers(true);
  const card = useRef<HTMLDivElement>(null);
  const rows = useRef(new Set<string>()); // a row stays after its last box is cleared, so that box keeps the focus
  const watched = got ?? new Set<string>();
  // an Alpaca instrument has a row only while it is watched, so the table stays short
  for (const sym of [...(symbols ?? []).filter((s) => !noSignals(s)), ...[...watched].map((c) => c.split('|')[0])]) rows.current.add(sym);
  const all = [...rows.current].sort();
  // only Alpaca has alerts in M30 here, and it has none in H1
  const grans = all.some(noSignals) ? ['M1', 'M5', 'M15', 'M30', 'H1'] : GRANS;
  return (
    <div ref={card} id="signal-alerts" tabIndex={-1} role="group" aria-label="Signal alerts per instrument"><Card title={got ? `Signal alerts per instrument (${got.size} watched)` : 'Signal alerts per instrument'}>
      <p className="small muted">A ticked box means that this instrument and timeframe are checked for flips, and you get an alert when the filter passes one. Clear a box to stop its flip and volume impulse alerts. While a paper bot is on or holds a position there, the pair stays watched: the bot keeps trading, and the signals are still stored and shown.</p>
      {symbols === null && <p className="msg err" role="alert">The instruments could not be read. Reload the page to try again.</p>}
      {/* as high as the window, so the late rows move no control under the finger; the margin shows the text on a landscape phone */}
      {symbols === undefined ? <div style={{ minHeight: '100vh', marginTop: -36 }}><Loading /></div> : <div className="scroll"><table>
        <thead><tr><th>Instrument</th>{grans.map((g) => <th key={g}>{g}</th>)}</tr></thead>
        <tbody>{all.map((sym) => (
          <tr key={sym}><td>{sym}</td>{grans.map((g) => (
            <td key={g} style={{ padding: 0 }}>{g !== (noSignals(sym) ? 'H1' : 'M30') && <label style={{ display: 'grid', placeItems: 'center start', minWidth: 40, minHeight: 40, paddingInline: 8 }}>
              <input type="checkbox" checked={alerting?.has(`${sym}|${g}`) ?? false} disabled={!got || busy} onChange={(e) => void toggle(sym, g, e.target.checked)} aria-label={`${sym} ${g} alerts`} />
            </label>}</td>
          ))}</tr>
        ))}</tbody>
      </table></div>}
      {symbols?.some(noSignals) && <p className="small muted">To add an Alpaca instrument, open it on the Desk and tick "Signal alerts".</p>}
      <SaveNote saving={saving} reload={reload} card={card} />
    </Card></div>
  );
}

// The switch of the no-trade gate with its own save. The gate is on while its key is not stored.
function SettingSwitch({ name, hint, reload, children }: { name: string; hint: string; reload: Reload; children: ReactNode }) {
  const { data, loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  return <div className="form" ref={card} tabIndex={-1} role="group" aria-label={name}>
    <label><span><input type="checkbox" disabled={!data || loading > 0} checked={data?.settings.noTradeGateEnabled ?? true}
      onChange={(e) => { const noTradeGateEnabled = e.target.checked; void saving.save(() => ({ noTradeGateEnabled }), 'Saved.'); }} /> {children}</span></label>
    <span className="small muted">{hint}</span>
    <SaveNote saving={saving} reload={reload} card={card} />
  </div>;
}

// The choices of one part of the look, each with its button text and its stored value. The one without a value stores nothing.
function LookChoice({ name, look, choices }: { name: string; look: Look; choices: [string, string?][] }) {
  const [shown, setShown] = useState(() => shownLook(look));
  return <div className="form">
    <strong>{name}</strong>
    <div><div className="seg" role="group" aria-label={name}>
      {choices.map(([text, value]) => <button key={text} type="button" aria-pressed={shown === value} onClick={() => { setLook(look, value); setShown(value); }}>{text}</button>)}
    </div></div>
    <span className="small muted">Applies to this browser only.</span>
  </div>;
}

export const DesignCard = () => <Card title="Theme"><div className="form">
  <LookChoice name="Design" look="design" choices={[['Standard'], ['Ledger', 'ledger'], ['Grid', 'grid'], ['Signpost', 'signpost']]} />
  <LookChoice name="Colours" look="theme" choices={[['Light', 'light'], ['Dark', 'dark'], ['As the device']]} />
  <LookChoice name="Desk" look="desk" choices={[['Standard'], ['Split (in test)', 'split']]} />
</div></Card>;

type Reload = () => Promise<boolean>;
// The result of a Go save, beside the control that saved. Both regions stay mounted, so a screen reader announces a change.
// ownOnly: another note beside this one shows the shared read error.
export function SaveNote({ saving: { note: saved, setNote, saves }, reload, card, ownOnly }: { saving: ReturnType<typeof useGoSave>; reload: Reload; card: RefObject<HTMLDivElement | null>; ownOnly?: boolean }) {
  const { error } = useSettings();
  const note = saved ?? (error && !ownOnly ? { ok: false, text: `The settings could not be read: ${error}`, conflict: true } : null);
  const button = useRef<HTMLButtonElement>(null);
  const region = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (saved && !saved.reload) region.current?.scrollIntoView({ block: 'nearest' }); // Reload keeps the scroll position
    if (saved?.conflict) button.current?.focus();
  }, [saved]);
  const again = async () => {
    setNote(note && { ...note, stale: undefined, reload: true }); // this conflict stays until the result replaces it, so the page keeps its height
    const before = saves.current;
    const ok = await reload();
    if (saves.current !== before) return; // a newer save owns the note and the focus
    // Without a stale revision, the note came from the shared read error, which any successful read clears.
    if (!ok) return setNote(note?.stale === undefined ? null : { ok: false, text: 'The settings could not be read again. Try Reload again.', conflict: true, stale: note.stale, reload: true });
    setNote({ ok: true, text: 'Settings reloaded.', reload: true });
    card.current?.focus({ preventScroll: true });
  };
  return <div ref={region} className="save-note">
    <div role="status">{note?.ok && <p className="msg ok">{note.text}</p>}</div>
    <div role="alert">{note && !note.ok && <p className="msg err">{note.text}</p>}</div>
    {note?.conflict && <button type="button" ref={button} onClick={() => void again()}>Reload</button>}
  </div>;
}

// The save of one settings card. Its result stays mounted here while a Reload starts the fields again. Its controls stay
// enabled during a save to keep the focus. busy means that the settings are read, not saved.
export function CardSave({ name, reload, children }: { name: string; reload: Reload; children: (save: { run: Run; busy: boolean }) => ReactNode }) {
  const { loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const run: Run = (patch, text = 'Saved.', base) => {
    let sent = {};
    return saving.save((current) => changedPatch(base.current, current, sent = patch()), text, () => Object.assign(base.current, sent));
  };
  return <div ref={card} tabIndex={-1} role="group" aria-label={name}>
    {children({ run, busy: loading > 0 })}
    <SaveNote saving={saving} reload={reload} card={card} />
  </div>;
}

// A key button without a typed key stays focusable, because a save clears the typed key.
function KeyButton({ blank, busy, onClick, children }: { blank: boolean; busy: boolean; onClick: () => void; children: ReactNode }) {
  return <button type="button" disabled={busy} aria-disabled={blank} className={blank ? 'ghost' : undefined} onClick={() => { if (!blank) onClick(); }}>{children}</button>;
}

const pushoverKeys = (s: MoreSettingsData) => s.PUSHOVER_USER === MASK && s.PUSHOVER_TOKEN === MASK;
// Whether the Pushover switch is on and both keys are stored. Without read settings it shows nothing.
export function PhoneMessages({ s, target }: { s: MoreSettingsData | null; target?: '_blank' }) {
  if (!s) return null;
  if (on(s.PUSHOVER_ENABLED) && pushoverKeys(s)) return <div>Phone messages: on</div>;
  return <div>Phone messages: off <Link href="/settings#notifications" target={target} aria-label="Turn on phone messages">Turn on</Link></div>;
}

// Channels: desktop notification from this console, and Pushover.
export function AlertsCard({ s, run, busy, epoch, reload }: { s: MoreSettingsData; run: Run; busy: boolean; epoch: number; reload: Reload }) {
  const [perm, setPerm] = useState<string>(typeof Notification === 'undefined' ? 'unsupported' : Notification.permission);
  const [prefs, setPrefs] = useState<NotifyPrefs>(DEFAULT_PREFS);
  useEffect(() => setPrefs(loadPrefs()), []);
  const [user, setUser] = useState(''); const [token, setToken] = useState('');
  const baseline = () => ({ PUSHOVER_ENABLED: on(s.PUSHOVER_ENABLED) ? '1' : '0', PUSHOVER_USER: s.PUSHOVER_USER, PUSHOVER_TOKEN: s.PUSHOVER_TOKEN });
  const bl = useRef<Record<string, unknown>>(baseline());
  // Reload resets this card in place, because the no-trade gate in it keeps the focus and its message.
  useEffect(() => { bl.current = baseline(); setUser(''); setToken(''); }, [epoch]);
  const set = (k: keyof NotifyPrefs, v: boolean) => { const p = { ...prefs, [k]: v }; setPrefs(p); savePrefs(p); };
  const pushover = on(s.PUSHOVER_ENABLED), keys = pushoverKeys(s);
  const locked = !pushover && !keys; // not disabled, because the box keeps the focus after it is switched off without keys
  return (
    <div id="notifications"><div id="alerts"><Card title="Alerts and notifications">
      <p className="small muted" style={{ marginTop: 0 }}>{rich('The watched pairs and their alerts are under {link}.', { link: <Link key="link" href="/alerts#signal-alerts">{t('Signal alerts per instrument')}</Link> })}</p>
      <div className="form">
        <SettingSwitch name="No-trade gate" reload={reload}
          hint="Alert rules are not muted.">Mute alerts and block new paper entries during wide spreads or thin hours</SettingSwitch>
        <div>
          <strong>Desktop notifications from this console</strong>
          {perm === 'unsupported' && <p className="small muted">This browser has no notification support.</p>}
          {perm === 'denied' && <p className="small muted">Blocked. Allow notifications for this site in the browser settings.</p>}
          {perm === 'default' && <p><button type="button" onClick={async () => setPerm(await Notification.requestPermission())}>Allow notifications</button></p>}
          {perm === 'granted' && <>
            <label><span><input type="checkbox" checked={prefs.proposal} onChange={(e) => set('proposal', e.target.checked)} /> Agent proposals to open or close</span></label>
            <label><span><input type="checkbox" checked={prefs.trade} onChange={(e) => set('trade', e.target.checked)} /> Paper trades opened or closed</span></label>
            <label><span><input type="checkbox" checked={prefs.signal} onChange={(e) => set('signal', e.target.checked)} /> Signals sent as alerts, new alert rule fires, and follow-through watches</span></label>
            <label><span><input type="checkbox" checked={prefs.prediction} onChange={(e) => set('prediction', e.target.checked)} /> Prediction flips between long and short, on instrument pages with auto-update on</span></label>
            <p className="small muted">They fire while a console tab is open. Each preference applies to this browser only.</p>
          </>}
        </div>
        <label><span><input type="checkbox" checked={pushover} disabled={busy} aria-disabled={locked} aria-describedby={keys ? undefined : 'pushover-keys'} onChange={(e) => { const PUSHOVER_ENABLED = e.target.checked ? '1' : '0'; if (!locked) void run(() => ({ PUSHOVER_ENABLED }), undefined, bl); }} /> Pushover on the phone for signals, alert rules, follow-through watches, the weekly strategy review and a paused paper bot</span></label>
        {!keys && <span id="pushover-keys" className="small muted">{pushover ? 'No phone message is sent, because a key is missing. Save both keys below.' : 'Save both keys below first. Then you can switch this on.'}</span>}
        <label>Pushover user key {s.PUSHOVER_USER === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_USER === MASK ? MASK : ''} /></label>
        <label>Pushover app token {s.PUSHOVER_TOKEN === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_TOKEN === MASK ? MASK : ''} /></label>
        <div><KeyButton busy={busy} blank={!user.trim() && !token.trim()} onClick={() => {
          const patch: Record<string, string> = {}; if (user.trim()) patch.PUSHOVER_USER = user.trim(); if (token.trim()) patch.PUSHOVER_TOKEN = token.trim();
          void run(() => patch, undefined, bl).then((ok) => { if (ok) { setUser(unlessEdited(user)); setToken(unlessEdited(token)); } });
        }}>Save Pushover keys</KeyButton></div>
      </div>
    </Card></div></div>
  );
}

// Filter and news knobs. A blank field returns to the default.
export function FilterCard({ s, run, busy }: { s: MoreSettingsData; run: Run; busy: boolean }) {
  const [f, setF] = useState({
    freshBars: String(s.freshBars ?? ''), impulseVolMult: String(s.impulseVolMult ?? ''), impulseVolWindow: String(s.impulseVolWindow ?? ''),
    impulseCooldownBars: String(s.impulseCooldownBars ?? ''), filterMaxCompletionTokens: String(s.filterMaxCompletionTokens ?? ''),
  });
  const [foot, setFoot] = useState(on(s.sentinelSourceFootnotes ?? true)); // Go shows the footnotes when the key is unset
  const [news, setNews] = useState(s.NEWSAPI_AI_MODE ?? 'auto'); const [gnews, setGnews] = useState(s.GNEWS_MODE ?? 'off');
  // baseline: the form's own initial values, advanced after each successful save. A key the operator leaves alone is not sent.
  const bl = useRef<Record<string, unknown>>({
    freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
    impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
    sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
  });
  // numeric fields refuse non-numbers natively: Number("abc") would send NaN, which JSON turns into a silent reset
  const field = (k: keyof typeof f, hint?: string) => (
    <label>{LABELS[k]}{hint && <span className="muted small"> ({hint})</span>}<input data-copilot={k === 'filterMaxCompletionTokens' ? undefined : LABELS[k]} value={f[k]} onChange={(e) => { const { value } = e.target; setF((old) => ({ ...old, [k]: value })); }} inputMode="decimal" pattern="\s*\d*(\.\d+)?\s*" title="a number, or blank for the default" /></label>
  );
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void run(() => ({
      freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
      impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
      sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
    }), 'Saved. The next cycle reads these, except the two news modes.', bl);
  };
  return (
    <Card title="Signal filter and news">
      <form className="form filter-form" onSubmit={submit}>
        {field('freshBars', 'bars')}
        {field('impulseVolMult', 'at least 1')}
        {field('impulseVolWindow', 'bars')}
        {field('impulseCooldownBars', 'bars')}
        {field('filterMaxCompletionTokens')}
        <label><span><input type="checkbox" data-copilot="Show source footnotes on breaking news" checked={foot} onChange={(e) => setFoot(e.target.checked)} /> Show source footnotes on breaking news</span></label>
        <label>NewsAPI.ai mode<select value={news} onChange={(e) => setNews(e.target.value)}>{['auto', 'shadow', 'off'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <label>GNews mode<select value={gnews} onChange={(e) => setGnews(e.target.value)}>{['off', 'shadow', 'auto'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <div className="save-filled"><button type="submit" disabled={busy}>Save</button><span>{FILLED}</span></div>
      </form>
    </Card>
  );
}

type Price = { inputPerMTok: number; outputPerMTok: number; source: 'litellm' | 'own' | 'careful' };
const PRICE_SOURCE = {
  litellm: 'LiteLLM, highest of its providers', own: 'your own price', careful: 'assumed, because no price is known for this name',
};
const usd = (v: number) => v.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 4 });
// The price that the daily limit counts for the model in the field. While the price of a new name is read, the last text
// keeps its place but is not visible, so it never stands beside another name.
export function ModelPrice({ model }: { model: string }) {
  const name = model.trim();
  const [shown, setShown] = useState<{ name: string; text: string }>();
  useEffect(() => {
    let newest = true;
    const show = (text: string) => { if (newest) setShown({ name, text }); };
    const timer = setTimeout(() => {
      api<Price>(`/model-price?model=${encodeURIComponent(name)}`)
        .then((p) => show(`${usd(p.inputPerMTok)} USD input, ${usd(p.outputPerMTok)} USD output per million tokens (${PRICE_SOURCE[p.source]})`))
        .catch(() => show('The price could not be read.'));
    }, 300);
    return () => { newest = false; clearTimeout(timer); };
  }, [name]);
  return <p className="small muted" role="status"><span style={{ visibility: shown?.name === name ? undefined : 'hidden' }}>{shown?.text ?? '\u00a0'}</span></p>;
}

// The own model of the alert filter. It saves without changedPatch, which cannot compare objects.
export function FilterModelCard({ s, reload, epoch }: { s: StoredModel & { filterModel?: FilterModel }; reload: Reload; epoch: number }) {
  const { loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState<FilterModel>(); // undefined shows the stored choice
  useEffect(() => setDraft(undefined), [epoch]);
  const stored = s.filterModel ?? { provider: '', model: '' };
  const { provider, model } = draft ?? stored;
  const keyed = s.OPENAI_API_KEY === MASK;
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void saving.save(() => ({ filterModel: provider ? { provider, model: model.trim() } : null }), 'Saved. The next flip uses this setting.')
      .then((ok) => { if (ok) setDraft((now) => (now === draft ? undefined : now)); });
  };
  return <div ref={card} tabIndex={-1} role="group" aria-label={LABELS.filterModel}>
    <Card title={LABELS.filterModel}>
      <form onSubmit={submit} className="form">
        <label>Provider
          <select value={provider} onChange={(e) => setDraft({ provider: e.target.value, model: e.target.value === stored.provider ? stored.model : '' })}>
            <option value="">Same as Chat and model</option>
            {(keyed || provider === 'openai') && <option value="openai">Connection of Chat and model ({s.OPENAI_BASE_URL?.trim() ? 'openai-compatible' : 'openai'})</option>}
            <option value="claude-code">claude-code</option>
          </select>
        </label>
        {provider ? <label>Model name
          <input value={model} onChange={(e) => setDraft({ provider, model: e.target.value })} autoCapitalize="off" spellCheck={false} required pattern=".*\S.*" title="a model name" />
        </label> : <p className="small" style={{ overflowWrap: 'anywhere' }}>{sharedFilterModel(s)}</p>}
        {provider === 'openai' && model.trim() && <ModelPrice key={epoch} model={model} />}
        {provider === 'claude-code' && <p className="small muted">Uses your local Claude Code login. No key is stored.</p>}
        {!keyed && <p className="small muted">No API key is stored. To use the connection, select openai or openai-compatible under Chat and model and save its key.</p>}
        <div><button type="submit" disabled={loading > 0}>Save</button></div>
      </form>
    </Card>
    <SaveNote saving={saving} reload={reload} card={card} />
  </div>;
}

export function VoiceCard({ s, run, busy }: { s: MoreSettingsData; run: Run; busy: boolean }) {
  const [key, setKey] = useState('');
  const stored = s.INWORLD_API_KEY === MASK;
  // voiceDetection in internal/api/voice.go has the same defaults
  const { voiceSensitivity = 25, voiceSilenceMs = 192, voiceInterrupt = true } = s;
  const [draft, setDraft] = useState<{ voiceSensitivity?: string; voiceSilenceMs?: string; voiceInterrupt?: boolean }>({}); // without a field, it shows the stored value
  const shown = { voiceSensitivity, voiceSilenceMs, voiceInterrupt, ...draft };
  const bl = useRef<Record<string, unknown>>({ INWORLD_API_KEY: s.INWORLD_API_KEY, voiceSensitivity, voiceSilenceMs, voiceInterrupt });
  const save = (value: string | null, text?: string) => run(() => ({ INWORLD_API_KEY: value }), text, bl).then((ok) => { if (ok && value) setKey(unlessEdited(key)); });
  const tune = (patch: Record<string, unknown>) => void run(() => patch, 'Saved. Voice uses this from the next answer, or after a new start of voice.', bl)
    .then((ok) => { if (ok) setDraft((now) => (now === draft ? {} : now)); });
  // the api refuses a wrong number, also an empty field, which gives 0
  const number = (k: 'voiceSensitivity' | 'voiceSilenceMs', min: number, max: number, step: number, hint: string) => <>
    <label>{LABELS[k]}<input type="number" min={min} max={max} step={step} value={shown[k]} aria-describedby={`${k}-hint`} onChange={(e) => { const { value } = e.target; setDraft((old) => ({ ...old, [k]: value })); }} /></label>
    <span id={`${k}-hint`} className="small muted">{hint}</span>
  </>;
  return (
    <Card title="Voice">
      <div className="form">
        <p className="small muted">Voice sends your speech, the conversation and the page data to Inworld in the USA, and to the language model that Inworld calls. The platform stores the text and no audio. The key needs the right for the Realtime API only.</p>
        <label>Inworld API key {stored && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" placeholder={stored ? MASK : ''} /></label>
        <div className="chips"><KeyButton busy={busy} blank={!key.trim()} onClick={() => void save(key.trim())}>Save key</KeyButton>
          <KeyButton busy={busy} blank={!stored} onClick={() => void save(null, 'Key cleared. Voice does not start without a key.')}>Clear key</KeyButton></div>
        <form className="form" noValidate onSubmit={(e) => { e.preventDefault(); tune({ voiceSensitivity: Number(shown.voiceSensitivity), voiceSilenceMs: Number(shown.voiceSilenceMs), voiceInterrupt: shown.voiceInterrupt }); }}>
          {number('voiceSensitivity', 10, 90, 5, 'Lower ignores more noise and echo. Higher also hears a quiet voice.')}
          {number('voiceSilenceMs', 96, 2880, 96, 'Longer lets you pause within a question. The answer then starts later.')}
          <label><span><input type="checkbox" checked={shown.voiceInterrupt} aria-describedby="voiceInterrupt-hint" onChange={(e) => { const { checked } = e.target; setDraft((old) => ({ ...old, voiceInterrupt: checked })); }} /> {LABELS.voiceInterrupt}</span></label>
          <span id="voiceInterrupt-hint" className="small muted">When this is off, the copilot does not hear you while it thinks and speaks. Stop ends an answer.</span>
          <div className="chips"><button type="submit" disabled={busy}>Save</button>
            <button type="button" className="ghost" disabled={busy} onClick={() => tune({ voiceSensitivity: null, voiceSilenceMs: null, voiceInterrupt: null })}>Reset</button></div>
        </form>
      </div>
    </Card>
  );
}

// Live prediction: the instrument page shows its card only when a provider key is stored and this is on.
// The api applies the same rule, so a toggle saved without a key still makes no call.
export function PredictionCard({ s, run, busy }: { s: MoreSettingsData; run: Run; busy: boolean }) {
  const [key, setKey] = useState('');
  const stored = s.TYPESAFE_API_KEY === MASK;
  const bl = useRef<Record<string, unknown>>({ predictionEnabled: on(s.predictionEnabled) ? '1' : '0', TYPESAFE_API_KEY: s.TYPESAFE_API_KEY });
  return (
    <Card title="Prediction model">
      <div className="form">
        <p className="small muted">Adds a Prediction card to each instrument page. It predicts whether to enter long, short or not at all over the next 3 candles, and keeps every run. Advisory only: it never places a trade.</p>
        <label><span><input type="checkbox" checked={stored && on(s.predictionEnabled)} disabled={busy || !stored} onChange={(e) => { const predictionEnabled = e.target.checked ? '1' : '0'; void run(() => ({ predictionEnabled }), undefined, bl); }} /> Show predictions on instrument pages</span></label>
        {!stored && <p className="small muted">Store a TypeSafe API key first.</p>}
        <label>TypeSafe API key {stored && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" placeholder={stored ? MASK : ''} /></label>
        <div><KeyButton busy={busy} blank={!key.trim()} onClick={() => void run(() => ({ TYPESAFE_API_KEY: key.trim() }), undefined, bl).then((ok) => { if (ok) setKey(unlessEdited(key)); })}>Save key</KeyButton></div>
      </div>
    </Card>
  );
}
