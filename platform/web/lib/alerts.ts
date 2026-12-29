import { useCallback, useEffect, useState } from 'react';
import { api, slugOf, type RunRow } from '@/lib/api';
import { alertRulesSchema, watchesSchema, type WatchEvent } from '@/lib/contract';
import { conditionsText } from '@/lib/rule-text';
import { loadSettings, needsPair, useGoSave, useSettings, type GoSettings } from '@/lib/settings';
import { filterFailed, isAlerted, isMutedImpulse, notifiesSignal, signalId, signalTitle, verdictLabel } from '@/lib/signal-class';
import { timeMs } from '@/lib/time';
import { mutedEntries, validPair, watcherEntries } from '@/lib/watcher-merge';

export type AlertKind = 'signal' | 'proposal' | 'trade' | 'rule' | 'watch';
export type AlertEvent = {
  id: string; kind: AlertKind; at: string; title: string; detail: string;
  href?: string; tone?: 'good' | 'bad';
  passed?: boolean; // signals only: sent, not held back, or the impulse of a muted pair
  notifies?: boolean; // signals: sent and still new; rule fires: still new; watch events: not muted and still new; proposals: false after a rejection
  delivery?: string; // signals, rule fires and watch events only
};

type Signal = { kind?: string; instrument: string; granularity: string; time: string; signal: string; price: number; verdict: string; reason: string; notified: number };
type Trade = { id: number; instrument: string; side: string; realized: number; close_time: string; close_reason: string; granularity?: string | null };
type Open = { id: number; instrument: string; side: string; entry_price: number; entry_time: string; granularity?: string | null };

// The page of an instrument, in the form of the push links: t is the bar to mark, and only a volume impulse names its kind.
export const chartLink = (instrument: string, granularity?: string | null, t?: string, kind?: string) => {
  const query = Object.entries({ granularity, t, kind }).flatMap(([k, v]) => (v ? [`${k}=${encodeURIComponent(v)}`] : [])).join('&');
  return `/instruments/${slugOf(instrument)}${query && `?${query}`}`;
};

export { timeMs };
const money = (v: number) => `${v > 0 ? '+' : ''}${v.toFixed(2)}`;

// The pairs that Go watches, by the rule of WatchedPairs in internal/settings/schema.go: the entries with an instrument,
// or the default pair when there is none.
const goPairs = ({ watchers, instrument = 'BCO/USD', granularity = 'M5' }: GoSettings['settings']) => {
  const list = watcherEntries(watchers).filter((p) => !p.startsWith('|'));
  return list.length ? list : [`${instrument.trim()}|${granularity.trim()}`];
};
// the instrument and the timeframe of each watched pair
export const pairsOf = (settings: GoSettings['settings']) => [...new Set(goPairs(settings))].map((p) => p.split('|')).filter(([i, g]) => i && g);

// The stored settings for a text that only shows them: null before the first answer and after a failed read. Another tab can
// change them, so it reads again when this tab is shown. These reads never move the revision that the tab holds.
export function useStoredSettings() {
  const [stored, setStored] = useState<GoSettings['settings'] | null>(null);
  useEffect(() => {
    let last = 0; // only the newest read counts
    const read = async () => {
      if (document.visibilityState !== 'visible') return;
      const n = ++last;
      const answer = await api<GoSettings>('/settings').catch(() => null);
      if (n === last) setStored(answer?.settings ?? null);
    };
    void read();
    const id = setInterval(read, 30_000);
    document.addEventListener('visibilitychange', read);
    return () => { last = -1; clearInterval(id); document.removeEventListener('visibilitychange', read); };
  }, []);
  return stored;
}

export const RULES_CHANGED = 'ms-rules-changed'; // the copilot changed an alert rule, so an open list reads again

// Scrolls to the element that the address names. The cards above it load later and move it, so it comes into view again
// after each change of the page, until the first input of the user or for 10 seconds.
export function useAddressed(id: string, block: ScrollLogicalPosition) {
  useEffect(() => {
    if (location.hash !== `#${id}`) return;
    const show = () => document.getElementById(id)?.scrollIntoView({ block });
    const changes = new MutationObserver(show);
    const stop = () => { changes.disconnect(); clearTimeout(timer); inputs.forEach((type) => removeEventListener(type, stop)); };
    const inputs = ['wheel', 'touchstart', 'pointerdown', 'keydown'];
    const timer = setTimeout(stop, 10_000);
    inputs.forEach((type) => addEventListener(type, stop, { passive: true }));
    show();
    changes.observe(document.body, { childList: true, subtree: true });
    return stop;
  }, [id, block]);
}

// What happened to the message of a watch event, with the stored reason of a muted one in plain words.
export const watchDelivery = ({ delivery, inputs: { muted } }: WatchEvent) =>
  delivery || (muted ? `muted: ${muted.replace('spread wide', 'wide spread').replace('thin hour', 'thin trading hour')}` : 'not sent');

// One feed for the alerts page and the desktop notifier: signals the filter let through, agent proposals that ask for a
// trade, paper-portfolio activity, the last fire of each alert rule, and the messages of the follow-through watches.
// A failed read adds its kind to `failed`; the other sources still give their events.
export async function fetchAlerts(): Promise<{ events: AlertEvent[]; failed: Set<AlertKind> }> {
  const out: AlertEvent[] = [];
  const failed = new Set<AlertKind>();
  const fail = (kind: AlertKind) => () => { failed.add(kind); return null; };
  // api() gives {} for a body that is not JSON; the spreads and field reads before each catch throw then, so the read counts as failed
  const [pairs, runs, pf, rules, watches] = await Promise.all([
    // This read never moves the revision that the tab holds, so a stale save still conflicts.
    api<GoSettings>('/settings').then(({ settings }) => pairsOf(settings)).catch(fail('signal')),
    api<{ runs: RunRow[] }>('/runs?limit=40').then((r) => [...r.runs]).catch(fail('proposal')),
    api<{ portfolio: { trades: Trade[]; positions: Open[] } }>('/portfolio').then(({ portfolio: p }) => ({ trades: p.trades.slice(0, 15), positions: [...p.positions] })).catch(fail('trade')),
    api('/alert-rules', undefined, alertRulesSchema).then((r) => r.rules).catch(fail('rule')),
    api('/watches', undefined, watchesSchema).then((r) => r.watches).catch(fail('watch')),
  ]);
  const lists = await Promise.all((pairs ?? []).map(([i, g]) =>
    api<{ signals: Signal[] }>(`/signals?instrument=${encodeURIComponent(i)}&granularity=${g}&limit=6`).then((r) => [...r.signals]).catch(fail('signal'))));
  for (const s of lists.flatMap((l) => l ?? [])) {
    const passed = isAlerted(s) || isMutedImpulse(s), label = verdictLabel(s);
    out.push({
      id: signalId(s), kind: 'signal', at: s.time, passed: passed || !!s.notified, delivery: s.notified ? 'sent' : passed ? 'not sent' : label.toLowerCase(),
      notifies: notifiesSignal(s, Date.now() - timeMs(s.time)),
      title: signalTitle(s), detail: `${label}${s.reason ? `: ${s.reason}` : ''}`,
      href: chartLink(s.instrument, s.granularity, s.time, s.kind === 'volume-impulse' ? s.kind : undefined),
      tone: passed && !filterFailed(s) ? (s.signal === 'buy' ? 'good' : 'bad') : undefined,
    });
  }
  for (const r of runs ?? []) {
    const p = r.proposal;
    if (r.status !== 'succeeded' || !p || p.action === 'hold') continue;
    const refused = r.validation?.valid === false ? `Rejected by the safety checks: ${r.validation.reasons.join('; ')}` : undefined;
    out.push({
      id: `r:${r.id}`, kind: 'proposal', at: r.finishedAt ?? r.updatedAt, title: `${r.agentName} proposes to ${p.action}${p.side ? ` ${p.side}` : ''}`,
      detail: refused ?? p.reasoning ?? '', notifies: refused ? false : undefined, href: `/runs/${r.id}`,
    });
  }
  for (const t of pf?.trades ?? []) {
    out.push({ id: `t:${t.id}`, kind: 'trade', at: t.close_time, title: `Paper ${t.side} on ${t.instrument} closed ${money(t.realized)}`, detail: t.close_reason, href: chartLink(t.instrument, t.granularity), tone: t.realized >= 0 ? 'good' : 'bad' });
  }
  for (const o of pf?.positions ?? []) {
    out.push({ id: `o:${o.id}`, kind: 'trade', at: o.entry_time, title: `Paper ${o.side} opened on ${o.instrument} at ${o.entry_price}`, detail: 'Open position', href: chartLink(o.instrument, o.granularity) });
  }
  for (const { id, instrument, timeframe, conditions, lastFire } of rules ?? []) {
    if (!lastFire) continue;
    out.push({
      id: `rule:${id}:${lastFire.barTime}`, kind: 'rule', at: lastFire.barTime, delivery: lastFire.delivery || 'not sent',
      // a fire notifies whether or not it queued a push
      notifies: notifiesSignal({ notified: 1, granularity: timeframe }, Date.now() - timeMs(lastFire.barTime)),
      title: `${instrument} ${timeframe} alert rule ${id} fired at close ${lastFire.close}`, detail: `Rule: ${conditionsText({ conditions })}`, href: chartLink(instrument, timeframe, lastFire.barTime),
    });
  }
  for (const w of watches ?? []) {
    for (const e of w.events) {
      if (!e.text) continue;
      out.push({
        id: `watch:${w.id}:${e.time}`, kind: 'watch', at: e.time, delivery: watchDelivery(e),
        notifies: notifiesSignal({ notified: e.inputs.muted ? 0 : 1, granularity: 'M1' }, Date.now() - timeMs(e.time)),
        title: e.text, detail: '', href: chartLink(w.instrument, 'M1', e.time),
      });
    }
  }
  // ids must be unique: React keys and the notifier's "already seen" set both rely on it
  const unique = [...new Map(out.map((e) => [e.id, e])).values()];
  return { events: unique.sort((a, b) => timeMs(b.at) - timeMs(a.at)), failed };
}

// Desktop notification preferences live in this browser only.
export type NotifyPrefs = { signal: boolean; proposal: boolean; trade: boolean; prediction: boolean };
export const DEFAULT_PREFS: NotifyPrefs = { signal: false, proposal: true, trade: true, prediction: true };
const KEY = 'ms.notify.prefs', SEEN = 'ms.notify.seen';
export function loadPrefs(): NotifyPrefs {
  try { return { ...DEFAULT_PREFS, ...JSON.parse(localStorage.getItem(KEY) ?? '{}') }; } catch { return DEFAULT_PREFS; }
}
export function savePrefs(p: NotifyPrefs) { try { localStorage.setItem(KEY, JSON.stringify(p)); } catch { /* private window */ } window.dispatchEvent(new Event('ms-notify-prefs')); }
export function loadSeen(): Set<string> | null {
  try { const v = localStorage.getItem(SEEN); return v ? new Set(JSON.parse(v) as string[]) : null; } catch { return null; }
}
export function saveSeen(s: Set<string>) { try { localStorage.setItem(SEEN, JSON.stringify([...s].slice(-400))); } catch { /* ignore */ } }

// The watched instrument and timeframe pairs of the held settings, so a toggle sends the revision that its box shows, and saving
// carries the result. alerting holds the watched pairs that are not muted: their boxes are ticked.
// read: the page itself does not read the settings, and reload is the Reload action of its note.
export function useWatchers(read = false) {
  const { data, loading } = useSettings();
  const saving = useGoSave(true);
  const [loaded, setLoaded] = useState(!read);
  const reload = useCallback(async () => {
    const ok = await loadSettings();
    setLoaded(true);
    return ok;
  }, []);
  useEffect(() => { if (read) void reload(); }, [read, reload]);
  const watched = loaded && data ? new Set(goPairs(data.settings)) : null;
  const muted = new Set(mutedEntries(data?.settings.mutedPairs));
  const alerting = watched && new Set([...watched].filter((p) => !muted.has(p)));
  const toggle = async (symbol: string, gran: string, on: boolean) => {
    const pair = `${symbol}|${gran}`;
    if (!watched || !validPair(pair)) return;
    // the list is built when the save runs, so it keeps the change of a save that waited before it
    await saving.save((current) => {
      const [pairs, muted] = [goPairs(current), mutedEntries(current.mutedPairs)];
      const unmute = muted.includes(pair) ? { mutedPairs: muted.filter((p) => p !== pair).join(', ') } : {};
      if (on) return pairs.includes(pair) ? unmute : { ...unmute, watchers: [...pairs, pair].join(', ') };
      const rest = pairs.filter((p) => p !== pair);
      // Go watches the default pair for an empty list, so the box could not stay clear
      if (!rest.length) throw new Error('One pair stays watched. Tick another pair first, then repeat your change.');
      return { ...unmute, watchers: rest.join(', ') };
    }, `Saved. Signal alerts for ${symbol} ${gran} are ${on ? 'on' : 'off'}.`, undefined,
    // a pair that its bot or its open position needs stays watched, and only its alerts stop
    (current, e) => (!on && needsPair(e, pair) ? { mutedPairs: [...new Set([...mutedEntries(current.mutedPairs), pair])].join(', ') } : null));
  };
  // busy means that the settings are read; a box stays enabled during its save to keep the focus
  return { watched, alerting, toggle, busy: loading > 0, saving, reload };
}
