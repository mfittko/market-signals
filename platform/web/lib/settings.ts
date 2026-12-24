import { useRef, useState, useSyncExternalStore } from 'react';
import { api, type ApiError } from '@/lib/api';

export type BotEntry = { enabled?: boolean; allocationPct?: number | null; strategyName?: string; riskPct?: number | null };
export type Bots = Record<string, BotEntry>;
type Values = { watchers?: string; instrument?: string; granularity?: string; bot?: { bots?: Bots }; noTradeGateEnabled?: boolean; [key: string]: unknown };
// engineFile: the api mirrors an engine settings file, so the settings cards save through the engine.
export type GoSettings = { revision: number; settings: Values; owners?: { bot?: string }; engineFile?: boolean };
type Held = { data?: GoSettings; loading: number; error: string };

// The Go settings that this tab holds. The controls show these values, so an edit is always based on this revision.
let held: Held = { loading: 0, error: '' };
const initial = held;
const listeners = new Set<() => void>();
const set = (next: Partial<Held>) => { held = { ...held, ...next }; listeners.forEach((f) => f()); };
const subscribe = (f: () => void) => { listeners.add(f); return () => { listeners.delete(f); }; };
export const useSettings = () => useSyncExternalStore(subscribe, () => held, () => initial);
// True when Go has no engine file. Before the first successful read this is false, and the engine answers as before.
export const goOnly = () => held.data?.engineFile === false;
export const useGoOnly = () => useSettings().data?.engineFile === false;

// Settings requests of one tab run in turn, so its own saves never conflict with each other.
let tail: Promise<unknown> = Promise.resolve();
export function inTurn<T>(job: () => Promise<T>): Promise<T> {
  const run = tail.then(job);
  tail = run.catch(() => {});
  return run;
}

// Reads the settings again. False means the read failed and the held values stay.
export function loadSettings(): Promise<boolean> {
  set({ loading: held.loading + 1 });
  return inTurn(async () => {
    try { set({ data: await api<GoSettings>('/settings'), error: '' }); return true; }
    catch (e) { set({ error: e instanceof Error ? e.message : String(e) }); return false; }
    finally { set({ loading: held.loading - 1 }); }
  });
}

// The import after an engine save of this tab moves the revision. A change by another tab in between leaves the
// held revision stale, so the next save still conflicts. The import never changes a value shown from here.
if (typeof window !== 'undefined') window.addEventListener('ms-settings-imported', (e) => {
  const [before, revision] = (e as CustomEvent<string>).detail.split(' ').map(Number);
  if (held.data?.revision === before) set({ data: { ...held.data, revision } });
});

const pairList = (e: ApiError) => (Array.isArray(e.body?.pairs) ? e.body.pairs as string[] : []).map((p) => p.replace('|', ' ')).join(', ');
// The labels of the fields whose typed value the api can refuse.
export const LABELS = {
  models: 'Model', OPENAI_BASE_URL: 'Base URL', maxCompletionTokens: 'Max completion tokens', ind: 'Chart indicators', freshBars: 'Fresh flip window',
  impulseVolMult: 'Impulse volume multiple', impulseVolWindow: 'Impulse volume window', impulseCooldownBars: 'Impulse cooldown',
  filterMaxCompletionTokens: 'Filter completion token limit',
};
const labelled = (text: string) => text.replace(/^invalid settings: /, '').replace(/(^|; )(\w+):/g, (_, start, key) => `${start}${LABELS[key as keyof typeof LABELS] ?? key}:`);
function refusal(e: ApiError, watcherCard: boolean, toggle: boolean): string {
  const goBot = held.data?.owners?.bot === 'go';
  switch (e.code) {
    case 'stale_base_revision': return 'Not saved. Another tab or client changed the settings. Reload to see the current settings, then repeat your change.';
    case 'invalid_setting': return `Not saved. ${labelled(e.message)}. Correct the value, then save again.`;
    case 'position_needs_pair': return `Not saved. The paper bot holds an open position on ${pairList(e)}. Its stop and target are checked only while the pair is watched. Keep the pair ticked until the position closes, then repeat your change. A position without a timeframe closes only with a balance reset, which closes every open position and has no undo.${goBot ? '' : ' The position closes only while Go owns the paper bot.'}`;
    case 'bot_needs_pair': return `Not saved. Each bot that is on needs its watched pair. Not watched: ${pairList(e)}. ${toggle
      // the Paper bots card lists only bot.bots, so a flat bot has no switch there
      ? `First switch each of these bots off ${goBot && held.data?.settings.bot?.bots ? 'under "Paper bots" on the Settings page' : 'in "bot" with PATCH /api/v1/settings and reload this page'}, then repeat your change.`
      : goOnly() ? 'Tick each of these pairs under "Signal alerts per market", then repeat your change. Add a pair without a box there to "watchers" with PATCH /api/v1/settings. Then reload this page and repeat your change.'
      : `${watcherCard ? 'Tick each of these pairs under "Signal alerts per market"' : 'Add each of these pairs to "watchers" in data/settings.json and restart the api'}, then repeat your change.${watcherCard ? ' A pair without a box there goes to "watchers" in data/settings.json. Then restart the api.' : ''}`}`;
    default: return `Not saved. ${e.message || 'The settings could not be written.'}`;
  }
}

export type Note = { ok: boolean; text: string; conflict?: boolean; stale?: number; reload?: boolean };
const SAVING: Note = { ok: true, text: 'Saving…' };
// a reload from any card ends the conflict of every card
const current = (n: Note | null, revision?: number) => (n?.stale !== undefined && n.stale !== revision ? null : n);
// The saves of one control and their note. A stale save is never repeated against a fresh revision.
// watcherCard: the page shows the watcher card, so a refusal can point to it. toggle: the control changes a watched pair.
export function useGoSave(watcherCard = true, toggle = false) {
  const [last, setLast] = useState<Note | null>(null);
  const { data } = useSettings();
  const note = current(last, data?.revision);
  const saves = useRef(0); // the number of clicks, so a late Reload result can see a newer save
  // A click clears the visible note, so a refusal found here came from an earlier queued save and is still unread.
  const setNote = (next: Note) => setLast((prev) => {
    const unread = current(prev, held.data?.revision);
    if (!unread || unread.ok) return next;
    if (next === SAVING || unread.text.includes(next.text)) return unread;
    return { ...next, ok: false, text: `${unread.text} ${next.text}`, conflict: unread.conflict || next.conflict, stale: next.stale ?? unread.stale };
  });
  // stored runs before the next waiting save, so that save sees the new baseline. The result says whether this save was stored.
  const save = async (patch: (current: Values) => object, done: string, stored?: () => void): Promise<boolean> => {
    saves.current++;
    setLast(SAVING);
    try {
      await inTurn(async () => {
        setNote(SAVING); // again, because an earlier save of this control may have ended while this one waited
        if (!held.data) throw new Error('The settings are not loaded.');
        const body = JSON.stringify({ ...patch(held.data.settings), baseRevision: held.data.revision });
        const { revision, settings } = await api<GoSettings>('/settings', { method: 'PATCH', body });
        set({ data: { ...held.data, revision, settings } });
        stored?.();
      });
      setNote({ ok: true, text: done });
      return true;
    } catch (e) {
      const err = e as ApiError;
      const conflict = err.code === 'stale_base_revision';
      setNote({ ok: false, text: refusal(err, watcherCard, toggle), conflict, stale: conflict ? held.data?.revision : undefined });
      return false;
    }
  };
  return { note, setNote: setLast, saves, save };
}
