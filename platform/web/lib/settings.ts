import { useRef, useState, useSyncExternalStore } from 'react';
import { api, type ApiError } from '@/lib/api';

export type BotEntry = { enabled?: boolean; allocationPct?: number | null; strategyName?: string; riskPct?: number | null };
export type Bots = Record<string, BotEntry>;
type Values = { watchers?: string; mutedPairs?: string; instrument?: string; granularity?: string; bot?: { bots?: Bots }; noTradeGateEnabled?: boolean; [key: string]: unknown };
export type GoSettings = { revision: number; settings: Values };
type Held = { data?: GoSettings; reads: number; loading: number; error: string }; // reads: the number of successful reads

// The Go settings that this tab holds. The controls show these values, so an edit is always based on this revision.
let held: Held = { reads: 0, loading: 0, error: '' };
const initial = held;
const listeners = new Set<() => void>();
const set = (next: Partial<Held>) => { held = { ...held, ...next }; listeners.forEach((f) => f()); };
const subscribe = (f: () => void) => { listeners.add(f); return () => { listeners.delete(f); }; };
export const useSettings = () => useSyncExternalStore(subscribe, () => held, () => initial);
// The count at the time of the call, for code that runs after an answer. The count of a render can be older.
export const settingsReads = () => held.reads;

// Settings requests of one tab run in turn, so its own saves never conflict with each other.
let tail: Promise<unknown> = Promise.resolve();
function inTurn<T>(job: () => Promise<T>): Promise<T> {
  const run = tail.then(job);
  tail = run.catch(() => {});
  return run;
}

// api() gives {} for a body that is not JSON, which must not show as empty stored values
async function request(init?: RequestInit): Promise<GoSettings> {
  const data = await api<GoSettings>('/settings', init);
  if (!data?.settings) throw Object.assign(new Error('the answer holds no settings'), { code: 'no_settings' });
  return data;
}

// Reads the settings again. False means the read failed, and the held values stay.
export function loadSettings(): Promise<boolean> {
  set({ loading: held.loading + 1 });
  return inTurn(async () => {
    try {
      set({ data: await request(), reads: held.reads + 1, error: '' });
      return true;
    } catch (e) { set({ error: e instanceof Error ? e.message : String(e) }); return false; }
    finally { set({ loading: held.loading - 1 }); }
  });
}

// Sends a request to an operator route that can change a setting. The held revision follows only the change of this call.
// When another change came first or an answer was lost, it stays, and the next save is refused.
export function operatorWrite(path: string, method: 'PUT' | 'DELETE', token: string, body?: object): Promise<Record<string, unknown>> {
  return inTurn(async () => {
    const answer = await api<{ revision?: number; changed?: string[] }>(`/operator/${path}`,
      { method, headers: { Authorization: `Bearer ${token}` }, body: body && JSON.stringify(body) });
    const { revision, changed } = answer;
    if (changed?.length && held.data && revision === held.data.revision + 1) set({ data: { ...held.data, revision } });
    return answer;
  });
}

// Sorts a failed operator request: a refused token, or the text of the api. Without a text, the answer was lost, and the
// message then comes from the browser and can hold the token.
export const operatorFailure = ({ status, code, message, body }: ApiError) => ({ badToken: status === 401 && !code, text: body?.error ? message : undefined });
export const BAD_TOKEN = 'The api did not accept the operator token. The token is wrong, or MS_OPERATOR_TOKEN is not set.';

// Stores the switch for the paid decisions of the paper bots and returns the stored state.
export async function putPaidDecisions(on: boolean, token: string): Promise<boolean> {
  const { botModelCalls } = await operatorWrite('bot-model-calls', 'PUT', token, { botModelCalls: on });
  if (typeof botModelCalls !== 'boolean') throw new Error('the answer holds no state');
  return botModelCalls;
}

const refusedPairs = (e: ApiError) => (Array.isArray(e.body?.pairs) ? e.body.pairs as string[] : []);
const pairList = (e: ApiError) => refusedPairs(e).map((p) => p.replace('|', ' ')).join(', ');
// The api refused to unwatch this pair, because its bot or its open position needs it.
export const needsPair = (e: ApiError, pair: string) => (e.code === 'position_needs_pair' || e.code === 'bot_needs_pair') && refusedPairs(e).includes(pair);
// The labels of the fields whose typed value the api can refuse.
export const LABELS = {
  models: 'Model', OPENAI_BASE_URL: 'Base URL', maxCompletionTokens: 'Max completion tokens', freshBars: 'Fresh flip window',
  impulseVolMult: 'Impulse volume multiple', impulseVolWindow: 'Impulse volume window', impulseCooldownBars: 'Impulse cooldown',
  filterMaxCompletionTokens: 'Filter completion token limit', filterModel: 'Model of the alert filter',
  voiceSensitivity: 'Sensitivity (%)', voiceSilenceMs: 'Silence that ends a question (ms)', voiceInterrupt: 'Speech can interrupt an answer',
};
const labelled = (text: string) => text.replace(/^invalid settings: /, '').replace(/(^|; )(\w+):/g, (_, start, key) => `${start}${LABELS[key as keyof typeof LABELS] ?? key}:`);
function refusal(e: ApiError, toggle: boolean): string {
  switch (e.code) {
    case 'stale_base_revision': return 'Not saved. Another tab or client changed the settings. Reload to see the current settings, then repeat your change.';
    // the api may have stored the change
    case 'no_settings': return 'The save was not confirmed. Reload to see the stored settings. If your change is missing, repeat it.';
    case 'invalid_setting': return `Not saved. ${labelled(e.message)}. Correct the value, then save again.`;
    case 'position_needs_pair': return `Not saved. The paper bot holds an open position on ${pairList(e)}. Its stop and target are checked only while the pair is watched. Keep the pair ticked until the position closes, then repeat your change.`;
    case 'bot_needs_pair': return `Not saved. Each bot that is on needs its watched pair. Not watched: ${pairList(e)}. ${toggle
      ? 'First switch each of these bots off, then repeat your change.'
      : 'Tick each of these pairs under "Signal alerts per instrument" in the tab Alerts of Settings, then repeat your change. A pair without a box there cannot be added in the console. If the instrument is hidden, show it first in the tab Providers of Settings, under OANDA prices.'}`;
    default: return `Not saved. ${e.message || 'The settings could not be written.'}`;
  }
}

export type Note = { ok: boolean; text: string; conflict?: boolean; stale?: number; reload?: boolean };
const SAVING: Note = { ok: true, text: 'Saving…' };
// A reload from any card ends the conflict of every card. stale holds the count of successful reads at the time of the
// note. A save keeps the count, so a later save never hides that an earlier one was not confirmed.
const current = (n: Note | null, reads: number) => (n?.stale !== undefined && n.stale !== reads ? null : n);
// The saves of one control and their note. A stale save is never repeated against a fresh revision.
// toggle: the control changes a watched pair.
export function useGoSave(toggle = false) {
  const [last, setLast] = useState<Note | null>(null);
  const { reads } = useSettings();
  const note = current(last, reads);
  const saves = useRef(0); // the number of clicks, so a late Reload result can see a newer save
  // A click clears the visible note, so a refusal found here came from an earlier queued save and is still unread.
  const setNote = (next: Note) => setLast((prev) => {
    const unread = current(prev, held.reads);
    if (!unread || unread.ok) return next;
    if (next === SAVING || unread.text.includes(next.text)) return unread;
    return { ...next, ok: false, text: `${unread.text} ${next.text}`, conflict: unread.conflict || next.conflict, stale: next.stale ?? unread.stale };
  });
  // stored runs before the next waiting save, so that save sees the new baseline. The result says whether this save was stored.
  // instead gives the patch that answers a refusal, or null to show the refusal. It is sent in the same turn and on the same revision.
  const save = async (patch: (current: Values) => object, done: string, stored?: () => void, instead?: (current: Values, e: ApiError) => object | null): Promise<boolean> => {
    saves.current++;
    setLast(SAVING);
    try {
      await inTurn(async () => {
        setNote(SAVING); // again, because an earlier save of this control may have ended while this one waited
        if (!held.data) throw new Error('The settings are not loaded.');
        const { settings: before, revision: baseRevision } = held.data;
        const send = (body: object) => request({ method: 'PATCH', body: JSON.stringify({ ...body, baseRevision }) });
        const { revision, settings } = await send(patch(before)).catch((e: ApiError) => {
          const other = instead?.(before, e);
          if (!other) throw e;
          return send(other);
        });
        set({ data: { ...held.data, revision, settings } });
        stored?.();
      });
      setNote({ ok: true, text: done });
      return true;
    } catch (e) {
      const err = e as ApiError;
      const conflict = err.code === 'stale_base_revision' || err.code === 'no_settings'; // both need a Reload
      setNote({ ok: false, text: refusal(err, toggle), conflict, stale: conflict ? held.reads : undefined });
      return false;
    }
  };
  return { note, setNote: setLast, saves, save };
}
