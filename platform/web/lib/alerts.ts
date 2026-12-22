import { useEffect, useState } from 'react';
import { api, type RunRow } from '@/lib/api';
import { alertRulesSchema, watchesSchema, type WatchEvent } from '@/lib/contract';
import { inTurn } from '@/lib/settings';
import { isAlerted, notAlertedLabel, notifiesSignal, signalId, signalTitle } from '@/lib/signal-class';
import { toggleWatcher, validPair, watcherEntries } from '@/lib/watcher-merge';

export type AlertKind = 'signal' | 'proposal' | 'trade' | 'rule' | 'watch';
export type AlertEvent = {
  id: string; kind: AlertKind; at: string; title: string; detail: string;
  href?: string; tone?: 'good' | 'bad' | 'warn'; alerted?: boolean; why?: string;
  notifies?: boolean; // signals: sent and still new; rule fires: still new; watch events: not muted and still new
  delivery?: string; // rule fires and watch events only
};

type Signal = { kind?: string; instrument: string; granularity: string; time: string; signal: string; price: number; verdict: string; reason: string; notified: number };
type Trade = { id: number; instrument: string; side: string; realized: number; close_time: string; close_reason: string; granularity?: string };
type Open = { id: number; instrument: string; side: string; entry_price: number; entry_time: string };

const slug = (s: string) => s.toLowerCase().replace('/', '-');

// The engine writes nanosecond timestamps. WebKit cannot parse more than three
// fractional digits, so trim them before parsing.
export const timeMs = (t: string) => Date.parse(t.replace(/(\.\d{3})\d+/, '$1'));
const money = (v: number) => `${v > 0 ? '+' : ''}${v.toFixed(2)}`;
const combos = (csv: string | undefined) => [...new Set(watcherEntries(csv))].map((c) => c.split('|')).filter((c) => c.length === 2 && c[0] && c[1]);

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
  // api() gives {} for a body that is not JSON; the spreads and field reads before each catch throw then, so the read counts as failed; /engine/settings accepts {}, because its watched pairs are optional
  const [settings, runs, pf, rules, watches] = await Promise.all([
    // the engine is stopped once Go owns the alerts, so the Go settings name the watched pairs then
    api<{ watchers?: string }>('/engine/settings')
      .catch(() => api<{ settings: { watchers?: string } }>('/settings').then((r) => ({ watchers: r.settings.watchers })))
      .catch(fail('signal')),
    api<{ runs: RunRow[] }>('/runs?limit=40').then((r) => [...r.runs]).catch(fail('proposal')),
    api<{ portfolio: { trades: Trade[]; positions: Open[] } }>('/engine/portfolio').then(({ portfolio: p }) => ({ trades: p.trades.slice(0, 15), positions: [...p.positions] })).catch(fail('trade')),
    api('/alert-rules', undefined, alertRulesSchema).then((r) => r.rules).catch(fail('rule')),
    api('/watches', undefined, watchesSchema).then((r) => r.watches).catch(fail('watch')),
  ]);
  const lists = await Promise.all(combos(settings?.watchers).map(([i, g]) =>
    api<{ signals: Signal[] }>(`/engine/signals?instrument=${encodeURIComponent(i)}&granularity=${g}&limit=6`).then((r) => [...r.signals]).catch(fail('signal'))));
  for (const s of lists.flatMap((l) => l ?? [])) {
    const passed = isAlerted(s);
    out.push({
      id: signalId(s), kind: 'signal', at: s.time, alerted: !!s.notified, why: passed ? undefined : notAlertedLabel(s),
      notifies: notifiesSignal(s, Date.now() - timeMs(s.time)),
      title: signalTitle(s),
      detail: `${s.verdict === 'unfiltered' ? 'Unfiltered' : passed ? 'Passed the filter' : notAlertedLabel(s)}${s.reason ? `: ${s.reason}` : ''}`, href: `/instruments/${slug(s.instrument)}?granularity=${encodeURIComponent(s.granularity)}`, tone: passed ? (s.signal === 'buy' ? 'good' : 'bad') : undefined,
    });
  }
  for (const r of runs ?? []) {
    const p = r.proposal;
    if (r.status !== 'succeeded' || !p || p.action === 'hold') continue;
    out.push({
      id: `r:${r.id}`, kind: 'proposal', at: r.finishedAt ?? r.updatedAt, title: `${r.agentName} proposes to ${p.action}${p.side ? ` ${p.side}` : ''}`,
      detail: p.reasoning ?? '', href: `/runs/${r.id}`, tone: 'warn',
    });
  }
  for (const t of pf?.trades ?? []) {
    out.push({ id: `t:${t.id}`, kind: 'trade', at: t.close_time, title: `Paper ${t.side} on ${t.instrument} closed ${money(t.realized)}`, detail: t.close_reason, href: `/instruments/${slug(t.instrument)}`, tone: t.realized >= 0 ? 'good' : 'bad' });
  }
  for (const o of pf?.positions ?? []) {
    out.push({ id: `o:${o.id}`, kind: 'trade', at: o.entry_time, title: `Paper ${o.side} opened on ${o.instrument} at ${o.entry_price}`, detail: 'Open position', href: `/instruments/${slug(o.instrument)}`, tone: 'warn' });
  }
  for (const { id, instrument, timeframe, lastFire } of rules ?? []) {
    if (!lastFire) continue;
    out.push({
      id: `rule:${id}:${lastFire.barTime}`, kind: 'rule', at: lastFire.barTime, delivery: lastFire.delivery || 'not sent',
      // a fire notifies whether or not it queued a push
      notifies: notifiesSignal({ notified: 1, granularity: timeframe }, Date.now() - timeMs(lastFire.barTime)),
      title: `${instrument} ${timeframe} alert rule ${id} fired at close ${lastFire.close}`, detail: '', href: `/instruments/${slug(instrument)}?granularity=${encodeURIComponent(timeframe)}`,
    });
  }
  for (const w of watches ?? []) {
    for (const e of w.events) {
      if (!e.text) continue;
      out.push({
        id: `watch:${w.id}:${e.time}`, kind: 'watch', at: e.time, delivery: watchDelivery(e),
        notifies: notifiesSignal({ notified: e.inputs.muted ? 0 : 1, granularity: 'M1' }, Date.now() - timeMs(e.time)),
        title: e.text, detail: '', href: `/instruments/${slug(w.instrument)}?granularity=M1`,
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

// The engine alerts on the instrument and timeframe pairs in its watcher list.
const canon = watcherEntries;
export function useWatchers() {
  const [watched, setWatched] = useState<Set<string> | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  useEffect(() => {
    let alive = true;
    api<{ watchers?: string }>('/engine/settings').then((s) => alive && setWatched(new Set(canon(s.watchers)))).catch(() => {});
    return () => { alive = false; };
  }, []);
  const toggle = async (symbol: string, gran: string) => {
    if (!watched || busy || !validPair(`${symbol}|${gran}`)) return;
    setBusy(true); setErr(null);
    try {
      await inTurn(async () => {
        // re-read just before the write so a change made in another tab is kept
        const fresh = await api<{ watchers?: string }>('/engine/settings');
        const next = toggleWatcher(fresh.watchers, `${symbol}|${gran}`);
        await api('/engine/settings', { method: 'POST', body: JSON.stringify({ watchers: next.join(', ') }) });
        setWatched(new Set(next));
      });
    } catch (e) { setErr(e instanceof Error ? e.message : String(e)); } finally { setBusy(false); }
  };
  return { watched, toggle, busy, err };
}
