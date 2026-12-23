'use client';
import { useEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import { api } from '@/lib/api';
import { LABELS, useGoOnly, useGoSave, useSettings } from '@/lib/settings';
import { changedPatch } from '@/lib/settings-merge';
import { Card } from '@/components/ui';
import { DEFAULT_PREFS, loadPrefs, savePrefs, useWatchers, type NotifyPrefs } from '@/lib/alerts';

export type MoreSettingsData = {
  watchers?: string; ind?: string; keepFresh?: string | boolean; freshBars?: number; filterMaxCompletionTokens?: number;
  llmFallbackProvider?: string; impulseVolMult?: number; impulseVolWindow?: number; impulseCooldownBars?: number;
  NEWSAPI_AI_MODE?: string; GNEWS_MODE?: string; sentinelSourceFootnotes?: string | boolean;
  PUSHOVER_ENABLED?: string | boolean; PUSHOVER_USER?: string; PUSHOVER_TOKEN?: string; notifierBin?: string;
  TYPESAFE_API_KEY?: string; predictionEnabled?: string | boolean;
};
export type Base = { current: Record<string, unknown> };
// The patch is built when the save runs, so a queued save sees the baseline that the save before it left.
export type Run = (patch: () => Record<string, unknown>, text: string | undefined, base: Base) => Promise<boolean>;
const MASK = '•••';
const GRANS = ['M1', 'M5', 'M15', 'H1'];
const on = (v: unknown) => v === true || v === '1' || v === 'true' || v === 'on';
// clears a saved key field, and keeps a key that was typed during the save
export const unlessEdited = (saved: string) => (now: string) => (now === saved ? '' : now);
const num = (v: string) => (v.trim() === '' ? null : Number(v));

// The alerts cover exactly the instrument and timeframe pairs in the watcher list.
export function WatchersCard({ reload }: { reload: Reload }) {
  const [symbols, setSymbols] = useState<string[]>([]);
  useEffect(() => { api<{ instruments: { symbol: string }[] }>('/desk').then((d) => setSymbols(d.instruments.map((i) => i.symbol))).catch(() => {}); }, []);
  // an engine toggle ignores a click while another toggle waits or runs; the box stays enabled to keep the focus
  const { watched: got, toggle, busy, err, saving } = useWatchers();
  const card = useRef<HTMLDivElement>(null);
  const rows = useRef(new Set<string>()); // a row stays after its last box is cleared, so that box keeps the focus
  const watched = got ?? new Set<string>();
  for (const sym of [...symbols, ...[...watched].map((c) => c.split('|')[0])]) rows.current.add(sym);
  const all = [...rows.current].sort();
  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="Signal alerts per market"><Card title={`Signal alerts per market (${watched.size} watched)`}>
      <p className="small muted">{saving
        ? 'A ticked box means that this instrument and timeframe are checked for flips, and you get an alert when the filter passes one. The box stays ticked while the paper bot is on or holds a position there.'
        : 'A ticked box means the engine looks for flips on that instrument and timeframe and alerts you when the filter passes one. While the paper bot is on or holds a position there, the console keeps the box ticked.'}</p>
      <div className="scroll"><table>
        <thead><tr><th>Instrument</th>{GRANS.map((g) => <th key={g}>{g}</th>)}</tr></thead>
        <tbody>{all.map((sym) => (
          <tr key={sym}><td>{sym}</td>{GRANS.map((g) => (
            <td key={g}><input type="checkbox" checked={watched.has(`${sym}|${g}`)} disabled={!got || (!!saving && busy)} onChange={(e) => void toggle(sym, g, e.target.checked)} aria-label={`${sym} ${g} alerts`} /></td>
          ))}</tr>
        ))}</tbody>
      </table></div>
      {err && <p className="msg err" role="alert">{err}</p>}
      {saving && <SaveNote saving={saving} reload={reload} card={card} />}
    </Card></div>
  );
}

// This switch belongs to the Go cycles. The engine settings proxy writes the legacy file.
function NoTradeGate({ reload }: { reload: Reload }) {
  const { data, loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  return <div className="form" ref={card} tabIndex={-1} role="group" aria-label="No-trade gate">
    <label><span><input type="checkbox" disabled={!data || loading > 0} checked={data?.settings.noTradeGateEnabled ?? true}
      onChange={(e) => { const noTradeGateEnabled = e.target.checked; void saving.save(() => ({ noTradeGateEnabled }), 'Saved.'); }} /> Mute alerts and block new paper entries during wide spreads or thin hours</span></label>
    <span className="small muted">Applies to Go alerts and paper decisions only. Alert rules are not muted.</span>
    <SaveNote saving={saving} reload={reload} card={card} />
  </div>;
}

type Reload = () => Promise<boolean>;
// The result of a Go save, beside the control that saved. Both regions stay mounted, so a screen reader announces a change.
// readErr: the error of a settings read from the engine, which this control also needs.
export function SaveNote({ saving: { note: saved, setNote, saves }, readErr, reload, card }: { saving: ReturnType<typeof useGoSave>; readErr?: string | null; reload: Reload; card: RefObject<HTMLDivElement | null> }) {
  const error = useSettings().error || readErr;
  const note = saved ?? (error ? { ok: false, text: `The settings could not be read: ${error}`, conflict: true } : null);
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
  return <div ref={region} style={{ scrollMarginTop: 80 }}>{/* clears the sticky navigation, two lines high on a narrow screen */}
    <div role="status">{note?.ok && <p className="msg ok">{note.text}</p>}</div>
    <div role="alert">{note && !note.ok && <p className="msg err">{note.text}</p>}</div>
    {note?.conflict && <button type="button" ref={button} onClick={() => void again()}>Reload</button>}
  </div>;
}

// The save of one settings card. With an engine file it is the save of the page. Without one, the card saves to Go,
// and its result stays mounted here while a Reload starts the fields again. Its controls stay enabled during a save to keep the focus.
// busy then means that the settings are read, not saved.
export function CardSave({ name, run, busy, reload, children }: { name: string; run: Run; busy: boolean; reload: Reload; children: (save: { run: Run; busy: boolean }) => ReactNode }) {
  const goOnly = useGoOnly();
  const { loading } = useSettings();
  const saving = useGoSave();
  const card = useRef<HTMLDivElement>(null);
  if (!goOnly) return children({ run, busy });
  const goRun: Run = (patch, text = 'Saved.', base) => {
    let sent = {};
    return saving.save((current) => changedPatch(base.current, current, sent = patch()), text, () => Object.assign(base.current, sent));
  };
  return <div ref={card} tabIndex={-1} role="group" aria-label={name}>
    {children({ run: goRun, busy: loading > 0 })}
    <SaveNote saving={saving} reload={reload} card={card} />
  </div>;
}

// A key button without a typed key. Without an engine file it stays focusable, because a save clears the typed key.
function KeyButton({ blank, busy, onClick, children }: { blank: boolean; busy: boolean; onClick: () => void; children: ReactNode }) {
  const goOnly = useGoOnly();
  return <button type="button" disabled={busy || (blank && !goOnly)} aria-disabled={blank} className={blank && goOnly ? 'ghost' : undefined} onClick={() => { if (!blank) onClick(); }}>{children}</button>;
}

// Channels: desktop notification from this console, Pushover, and the macOS alert that only the Node engine sends.
export function AlertsCard({ s, run, busy, epoch, reload }: { s: MoreSettingsData; run: Run; busy: boolean; epoch: number; reload: Reload }) {
  const goOnly = useGoOnly();
  const [perm, setPerm] = useState<string>(typeof Notification === 'undefined' ? 'unsupported' : Notification.permission);
  const [prefs, setPrefs] = useState<NotifyPrefs>(DEFAULT_PREFS);
  useEffect(() => setPrefs(loadPrefs()), []);
  const [user, setUser] = useState(''); const [token, setToken] = useState('');
  const baseline = () => ({ PUSHOVER_ENABLED: on(s.PUSHOVER_ENABLED) ? '1' : '0', PUSHOVER_USER: s.PUSHOVER_USER, PUSHOVER_TOKEN: s.PUSHOVER_TOKEN });
  const bl = useRef<Record<string, unknown>>(baseline());
  // Reload resets this card in place, because the no-trade gate in it keeps the focus and its message.
  useEffect(() => { bl.current = baseline(); setUser(''); setToken(''); }, [epoch]);
  const set = (k: keyof NotifyPrefs, v: boolean) => { const p = { ...prefs, [k]: v }; setPrefs(p); savePrefs(p); };
  return (
    <Card title="Alerts and notifications">
      <div className="form">
        <NoTradeGate reload={reload} />
        <div>
          <strong>Desktop notifications from this console</strong>
          {perm === 'unsupported' && <p className="small muted">This browser has no notification support.</p>}
          {perm === 'denied' && <p className="small muted">Blocked. Allow notifications for this site in the browser settings.</p>}
          {perm === 'default' && <p><button type="button" onClick={async () => setPerm(await Notification.requestPermission())}>Allow notifications</button></p>}
          {perm === 'granted' && <>
            <label><span><input type="checkbox" checked={prefs.proposal} onChange={(e) => set('proposal', e.target.checked)} /> Agent proposals to open or close</span></label>
            <label><span><input type="checkbox" checked={prefs.trade} onChange={(e) => set('trade', e.target.checked)} /> Paper trades opened or closed</span></label>
            <label><span><input type="checkbox" checked={prefs.signal} onChange={(e) => set('signal', e.target.checked)} /> Signals sent as alerts, new alert rule fires, and follow-through watches{!goOnly && ' (only the Node engine also sends a macOS alert, and only for signals)'}</span></label>
            <label><span><input type="checkbox" checked={prefs.prediction} onChange={(e) => set('prediction', e.target.checked)} /> Prediction flips between long and short, on instrument pages with auto-update on</span></label>
            <p className="small muted">They fire while a console tab is open. Each preference applies to this browser only.</p>
          </>}
        </div>
        <label><span><input type="checkbox" checked={on(s.PUSHOVER_ENABLED)} disabled={busy} onChange={(e) => { const PUSHOVER_ENABLED = e.target.checked ? '1' : '0'; void run(() => ({ PUSHOVER_ENABLED }), undefined, bl); }} /> Pushover on the phone for signals, alert rules, follow-through watches, the weekly strategy review and a paused paper bot</span></label>
        <label>Pushover user key {s.PUSHOVER_USER === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_USER === MASK ? MASK : ''} /></label>
        <label>Pushover app token {s.PUSHOVER_TOKEN === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_TOKEN === MASK ? MASK : ''} /></label>
        <div><KeyButton busy={busy} blank={!user.trim() && !token.trim()} onClick={() => {
          const patch: Record<string, string> = {}; if (user.trim()) patch.PUSHOVER_USER = user.trim(); if (token.trim()) patch.PUSHOVER_TOKEN = token.trim();
          void run(() => patch, undefined, bl).then((ok) => { if (ok) { setUser(unlessEdited(user)); setToken(unlessEdited(token)); } });
        }}>Save Pushover keys</KeyButton></div>
      </div>
    </Card>
  );
}

// Filter and data-freshness knobs. A blank field returns to the engine default.
export function FilterCard({ s, run, busy }: { s: MoreSettingsData; run: Run; busy: boolean }) {
  const goOnly = useGoOnly(); // no Go code reads ind and keepFresh, so their fields are hidden then
  const [f, setF] = useState({
    ind: s.ind ?? '', freshBars: String(s.freshBars ?? ''), impulseVolMult: String(s.impulseVolMult ?? ''), impulseVolWindow: String(s.impulseVolWindow ?? ''),
    impulseCooldownBars: String(s.impulseCooldownBars ?? ''), filterMaxCompletionTokens: String(s.filterMaxCompletionTokens ?? ''),
  });
  const [keep, setKeep] = useState(on(s.keepFresh));
  const [foot, setFoot] = useState(on(s.sentinelSourceFootnotes ?? goOnly)); // Go shows the footnotes when the key is unset
  const [news, setNews] = useState(s.NEWSAPI_AI_MODE ?? 'auto'); const [gnews, setGnews] = useState(s.GNEWS_MODE ?? 'off');
  // baseline: the form's own initial values, advanced after each successful save. A key the operator leaves alone is not sent.
  const bl = useRef<Record<string, unknown>>({
    ind: f.ind.trim() || null, freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
    impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
    keepFresh: keep ? '1' : '0', sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
  });
  // numeric fields refuse non-numbers natively: Number("abc") would send NaN, which JSON turns into a silent reset
  const field = (k: keyof typeof f, hint?: string, numeric = true) => (
    <label>{LABELS[k]}{hint && <span className="muted small"> ({hint})</span>}<input value={f[k]} onChange={(e) => setF({ ...f, [k]: e.target.value })} {...(numeric ? { inputMode: 'decimal' as const, pattern: '\\s*\\d*(\\.\\d+)?\\s*', title: 'a number, or blank for the default' } : {})} /></label>
  );
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void run(() => ({
      ind: f.ind.trim() || null, freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
      impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
      keepFresh: keep ? '1' : '0', sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
    }), goOnly ? 'Saved. The next cycle and the next chat news call read these.' : 'Saved. The engine reads these on its next cycle.', bl);
  };
  return (
    <Card title={goOnly ? 'Signal filter and news' : 'Signal filter, indicators and news'}>
      <form className="form" onSubmit={submit}>
        {!goOnly && field('ind', 'comma list, for example ema,bb,vwap,rsi', false)}
        {field('freshBars', 'bars')}
        {field('impulseVolMult', 'at least 1')}
        {field('impulseVolWindow', 'bars')}
        {field('impulseCooldownBars', 'bars')}
        {field('filterMaxCompletionTokens')}
        {!goOnly && <label><span><input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} /> Keep candle data fresh in the background</span></label>}
        <label><span><input type="checkbox" checked={foot} onChange={(e) => setFoot(e.target.checked)} /> Show source footnotes on breaking news</span></label>
        <label>NewsAPI.ai mode<select value={news} onChange={(e) => setNews(e.target.value)}>{['auto', 'shadow', 'off'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <label>GNews mode<select value={gnews} onChange={(e) => setGnews(e.target.value)}>{['off', 'shadow', 'auto'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <div><button type="submit" disabled={busy}>{busy && !goOnly ? 'Saving…' : 'Save'}</button></div>
      </form>
    </Card>
  );
}

// Live prediction: the instrument page shows its card only when a provider key is stored and this is on.
// The engine applies the same rule, so a toggle saved without a key still makes no call.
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
