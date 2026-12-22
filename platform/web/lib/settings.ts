import { useState, useSyncExternalStore } from 'react';
import { api, type ApiError } from '@/lib/api';

export type BotEntry = { enabled?: boolean; allocationPct?: number | null; strategyName?: string; riskPct?: number | null };
export type Bots = Record<string, BotEntry>;
type Values = { bot?: { bots?: Bots }; noTradeGateEnabled?: boolean };
export type GoSettings = { revision: number; settings: Values; owners?: { bot?: string } };
type Held = { data?: GoSettings; loading: number; error: string };

// The Go settings that this tab holds. The controls show these values, so an edit is always based on this revision.
let held: Held = { loading: 0, error: '' };
const initial = held;
const listeners = new Set<() => void>();
const set = (next: Partial<Held>) => { held = { ...held, ...next }; listeners.forEach((f) => f()); };
const subscribe = (f: () => void) => { listeners.add(f); return () => { listeners.delete(f); }; };
export const useSettings = () => useSyncExternalStore(subscribe, () => held, () => initial);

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
function refusal(e: ApiError): string {
  switch (e.code) {
    case 'stale_base_revision': return 'Not saved. Another tab or client changed the settings. Reload to see the current settings, then repeat your change.';
    case 'bot_needs_pair': return `Not saved. ${pairList(e)} is not watched, and a bot trades only a watched pair. Tick ${pairList(e)} under "Signal alerts per market", then switch the bot on again. If that list is not available, add the pair to "watchers" in data/settings.json and restart the api.`;
    case 'position_needs_pair': return `Not saved. The paper bot holds an open position on ${pairList(e)}, and its stop and target are checked only while the pair is watched. Keep the pair watched until the position closes.`;
    default: return `Not saved. ${e.message || 'The settings could not be written.'}`;
  }
}

export type Note = { ok: boolean; text: string; conflict?: boolean; stale?: number };
// The saves of one control and their note. A stale save is never repeated against a fresh revision.
export function useGoSave() {
  const [last, setNote] = useState<Note | null>(null);
  const { data } = useSettings();
  // a reload from any card ends the conflict of every card
  const note = last?.stale !== undefined && last.stale !== data?.revision ? null : last;
  const save = async (patch: (current: Values) => Values, done: string) => {
    setNote(null);
    try {
      await inTurn(async () => {
        if (!held.data) throw new Error('The settings are not loaded.');
        const body = JSON.stringify({ ...patch(held.data.settings), baseRevision: held.data.revision });
        const { revision, settings } = await api<GoSettings>('/settings', { method: 'PATCH', body });
        set({ data: { ...held.data, revision, settings } });
      });
      setNote({ ok: true, text: done });
    } catch (e) {
      const err = e as ApiError;
      const conflict = err.code === 'stale_base_revision';
      setNote({ ok: false, text: refusal(err), conflict, stale: conflict ? held.data?.revision : undefined });
    }
  };
  return { note, setNote, save };
}
