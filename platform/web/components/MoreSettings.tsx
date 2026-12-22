'use client';
import { useEffect, useRef, useState, type RefObject } from 'react';
import { api } from '@/lib/api';
import { inTurn, useGoSave, useSettings } from '@/lib/settings';
import { Card } from '@/components/ui';
import { DEFAULT_PREFS, loadPrefs, savePrefs, useWatchers, type NotifyPrefs } from '@/lib/alerts';

export type MoreSettingsData = {
  watchers?: string; ind?: string; keepFresh?: string | boolean; freshBars?: number; filterMaxCompletionTokens?: number;
  llmFallbackProvider?: string; impulseVolMult?: number; impulseVolWindow?: number; impulseCooldownBars?: number;
  NEWSAPI_AI_MODE?: string; GNEWS_MODE?: string; sentinelSourceFootnotes?: string | boolean;
  PUSHOVER_ENABLED?: string | boolean; PUSHOVER_USER?: string; PUSHOVER_TOKEN?: string; notifierBin?: string;
  TYPESAFE_API_KEY?: string; predictionEnabled?: string | boolean;
};
type Base = { current: Record<string, unknown> };
type Run = (patch: object, text: string | undefined, base: Base) => Promise<boolean>;
const MASK = '•••';
const GRANS = ['M1', 'M5', 'M15', 'H1'];
const on = (v: unknown) => v === true || v === '1' || v === 'true' || v === 'on';
const num = (v: string) => (v.trim() === '' ? null : Number(v));

// The engine alerts on exactly the instrument and timeframe pairs in its watcher list.
export function WatchersCard() {
  const [symbols, setSymbols] = useState<string[]>([]);
  useEffect(() => { api<{ instruments: { symbol: string }[] }>('/desk').then((d) => setSymbols(d.instruments.map((i) => i.symbol))).catch(() => {}); }, []);
  const { watched: got, toggle: flip, err } = useWatchers(); // the toggle re-reads the list just before writing
  const waiting = useRef(false); // a click while a toggle waits or runs is ignored; the box stays enabled to keep the focus
  const watched = got ?? new Set<string>();
  const all = Array.from(new Set([...symbols, ...[...watched].map((c) => c.split('|')[0])])).sort();
  const toggle = (sym: string, g: string) => {
    if (waiting.current) return;
    waiting.current = true;
    void inTurn(() => flip(sym, g)).finally(() => { waiting.current = false; });
  };
  return (
    <Card title={`Signal alerts per market (${watched.size} watched)`}>
      <p className="small muted">A ticked box means the engine looks for flips on that instrument and timeframe and alerts you when the filter passes one. While the paper bot is on or holds a position there, the console keeps the box ticked.</p>
      <div className="scroll"><table>
        <thead><tr><th>Instrument</th>{GRANS.map((g) => <th key={g}>{g}</th>)}</tr></thead>
        <tbody>{all.map((sym) => (
          <tr key={sym}><td>{sym}</td>{GRANS.map((g) => (
            <td key={g}><input type="checkbox" checked={watched.has(`${sym}|${g}`)} disabled={!got} onChange={() => toggle(sym, g)} aria-label={`${sym} ${g} alerts`} /></td>
          ))}</tr>
        ))}</tbody>
      </table></div>
      {err && <p className="msg err" role="alert">{err}</p>}
    </Card>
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
export function SaveNote({ saving: { note: saved, setNote, saves }, reload, card }: { saving: ReturnType<typeof useGoSave>; reload: Reload; card: RefObject<HTMLDivElement | null> }) {
  const { error } = useSettings();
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
    if (!ok) return setNote({ ok: false, text: 'The settings could not be read again. Try Reload again.', conflict: true, reload: true });
    setNote({ ok: true, text: 'Settings reloaded.', reload: true });
    card.current?.focus({ preventScroll: true });
  };
  return <div ref={region} style={{ scrollMarginTop: 80 }}>{/* clears the sticky navigation, two lines high on a narrow screen */}
    <div role="status">{note?.ok && <p className="msg ok">{note.text}</p>}</div>
    <div role="alert">{note && !note.ok && <p className="msg err">{note.text}</p>}</div>
    {note?.conflict && <button type="button" ref={button} onClick={() => void again()}>Reload</button>}
  </div>;
}

// Channels: desktop notification from this console, Pushover, and the macOS alert that only the Node engine sends.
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
            <label><span><input type="checkbox" checked={prefs.signal} onChange={(e) => set('signal', e.target.checked)} /> Signals sent as alerts, and new alert rule fires (only the Node engine also sends a macOS alert, and only for signals)</span></label>
            <label><span><input type="checkbox" checked={prefs.prediction} onChange={(e) => set('prediction', e.target.checked)} /> Prediction flips between long and short, on instrument pages with auto-update on</span></label>
            <p className="small muted">They fire while a console tab is open. Each preference applies to this browser only.</p>
          </>}
        </div>
        <label><span><input type="checkbox" checked={on(s.PUSHOVER_ENABLED)} disabled={busy} onChange={(e) => void run({ PUSHOVER_ENABLED: e.target.checked ? '1' : '0' }, undefined, bl)} /> Pushover on the phone for signals and alert rules</span></label>
        <label>Pushover user key {s.PUSHOVER_USER === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_USER === MASK ? MASK : ''} /></label>
        <label>Pushover app token {s.PUSHOVER_TOKEN === MASK && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" placeholder={s.PUSHOVER_TOKEN === MASK ? MASK : ''} /></label>
        <div><button type="button" disabled={busy || (!user.trim() && !token.trim())} onClick={() => {
          const patch: Record<string, string> = {}; if (user.trim()) patch.PUSHOVER_USER = user.trim(); if (token.trim()) patch.PUSHOVER_TOKEN = token.trim();
          void run(patch, undefined, bl).then(() => { setUser(''); setToken(''); });
        }}>Save Pushover keys</button></div>
      </div>
    </Card>
  );
}

// Filter and data-freshness knobs. A blank field returns to the engine default.
export function FilterCard({ s, run, busy }: { s: MoreSettingsData; run: Run; busy: boolean }) {
  const [f, setF] = useState({
    ind: s.ind ?? '', freshBars: String(s.freshBars ?? ''), impulseVolMult: String(s.impulseVolMult ?? ''), impulseVolWindow: String(s.impulseVolWindow ?? ''),
    impulseCooldownBars: String(s.impulseCooldownBars ?? ''), filterMaxCompletionTokens: String(s.filterMaxCompletionTokens ?? ''),
  });
  const [keep, setKeep] = useState(on(s.keepFresh));
  const [foot, setFoot] = useState(on(s.sentinelSourceFootnotes));
  const [news, setNews] = useState(s.NEWSAPI_AI_MODE ?? 'auto'); const [gnews, setGnews] = useState(s.GNEWS_MODE ?? 'off');
  // baseline: the form's own initial values, advanced after each successful save. A key the operator leaves alone is not sent.
  const bl = useRef<Record<string, unknown>>({
    ind: f.ind.trim() || null, freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
    impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
    keepFresh: keep ? '1' : '0', sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
  });
  // numeric fields refuse non-numbers natively: Number("abc") would send NaN, which JSON turns into a silent reset
  const field = (k: keyof typeof f, label: string, hint?: string, numeric = true) => (
    <label>{label}{hint && <span className="muted small"> ({hint})</span>}<input value={f[k]} onChange={(e) => setF({ ...f, [k]: e.target.value })} {...(numeric ? { inputMode: 'decimal' as const, pattern: '\\s*\\d*(\\.\\d+)?\\s*', title: 'a number, or blank for the default' } : {})} /></label>
  );
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void run({
      ind: f.ind.trim() || null, freshBars: num(f.freshBars), impulseVolMult: num(f.impulseVolMult), impulseVolWindow: num(f.impulseVolWindow),
      impulseCooldownBars: num(f.impulseCooldownBars), filterMaxCompletionTokens: num(f.filterMaxCompletionTokens),
      keepFresh: keep ? '1' : '0', sentinelSourceFootnotes: foot ? '1' : '0', NEWSAPI_AI_MODE: news, GNEWS_MODE: gnews,
    }, 'Saved. The engine reads these on its next cycle.', bl);
  };
  return (
    <Card title="Signal filter, indicators and news">
      <form className="form" onSubmit={submit}>
        {field('ind', 'Chart indicators', 'comma list, for example ema,bb,vwap,rsi', false)}
        {field('freshBars', 'Fresh flip window', 'bars')}
        {field('impulseVolMult', 'Impulse volume multiple', 'at least 1')}
        {field('impulseVolWindow', 'Impulse volume window', 'bars')}
        {field('impulseCooldownBars', 'Impulse cooldown', 'bars')}
        {field('filterMaxCompletionTokens', 'Filter completion token limit')}
        <label><span><input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} /> Keep candle data fresh in the background</span></label>
        <label><span><input type="checkbox" checked={foot} onChange={(e) => setFoot(e.target.checked)} /> Show source footnotes on breaking news</span></label>
        <label>NewsAPI.ai mode<select value={news} onChange={(e) => setNews(e.target.value)}>{['auto', 'shadow', 'off'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <label>GNews mode<select value={gnews} onChange={(e) => setGnews(e.target.value)}>{['off', 'shadow', 'auto'].map((m) => <option key={m}>{m}</option>)}</select></label>
        <div><button type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save'}</button></div>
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
        <label><span><input type="checkbox" checked={stored && on(s.predictionEnabled)} disabled={busy || !stored} onChange={(e) => void run({ predictionEnabled: e.target.checked ? '1' : '0' }, undefined, bl)} /> Show predictions on instrument pages</span></label>
        {!stored && <p className="small muted">Store a TypeSafe API key first.</p>}
        <label>TypeSafe API key {stored && <span className="muted small">(stored, leave blank to keep)</span>}
          <input type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" placeholder={stored ? MASK : ''} /></label>
        <div><button type="button" disabled={busy || !key.trim()} onClick={() => void run({ TYPESAFE_API_KEY: key.trim() }, undefined, bl).then(() => setKey(''))}>Save key</button></div>
      </div>
    </Card>
  );
}
