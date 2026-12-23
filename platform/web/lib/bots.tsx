'use client';
import { useEffect, useState } from 'react';
import { api, type BotPause, type Health } from '@/lib/api';
import type { Bots, GoSettings } from '@/lib/settings';
import { watcherEntries } from '@/lib/watcher-merge';

// The health route names a bot by this form of its key in bot.bots.
export const pairOf = (combo: string) => watcherEntries(combo)[0] ?? combo;

// The active pauses of the Go bots by pair. A Node bot has none.
export const readPauses = async () =>
  new Map((await api<Health>('/health')).bots?.flatMap((b) => (b.pause ? [[b.combo, b.pause] as [string, BotPause]] : [])));

// The active pauses, null after a failed read and undefined before the first answer. A changed refresh reads again.
export function usePauses(refresh: unknown): Map<string, BotPause> | null | undefined {
  const [pauses, setPauses] = useState<Map<string, BotPause> | null>();
  useEffect(() => {
    let dead = false;
    readPauses().catch(() => null).then((p) => { if (!dead) setPauses(p); });
    return () => { dead = true; };
  }, [refresh]);
  return pauses;
}

const STATES = ['on', 'paused', 'state unknown'] as const;
type Grans = Partial<Record<(typeof STATES)[number], string[]>>;

// Instruments whose paper bot is switched on or paused, with the timeframes of each state. A changed refresh reads again.
// The owner of the bot holds the switch, so read it live from the Go settings or from the engine.
// Without the Go settings the owner is unknown, and the engine answers as for a Node bot.
export function useActiveBots(refresh?: unknown): Map<string, Grans> | null {
  const [bots, setBots] = useState<Map<string, Grans> | null>(null);
  useEffect(() => {
    let dead = false;
    const read = async () => {
      const go = await api<GoSettings>('/settings').catch(() => null);
      const goBot = go?.owners?.bot === 'go';
      const s = goBot ? go.settings : await api<{ bot?: { bots?: Bots } }>('/engine/settings');
      const pauses = go && !goBot ? new Map<string, BotPause>() : await readPauses().catch(() => null);
      const m = new Map<string, Grans>();
      const add = (pair: string, state: keyof Grans) => {
        const [inst, gran] = pair.split('|');
        const grans = m.get(inst) ?? {};
        m.set(inst, { ...grans, [state]: [...(grans[state] ?? []), gran] });
      };
      for (const [combo, b] of Object.entries(s.bot?.bots ?? {})) {
        const pair = pairOf(combo);
        if (b?.enabled && !pauses?.has(pair)) add(pair, pauses ? 'on' : 'state unknown');
      }
      for (const pair of pauses?.keys() ?? []) add(pair, 'paused');
      return m;
    };
    read().catch(() => new Map<string, Grans>()) // a failed read shows no indicator rather than a wrong one
      .then((m) => { if (!dead) setBots(m); });
    return () => { dead = true; };
  }, [refresh]);
  return bots;
}

export function BotBadge({ grans }: { grans?: Grans }) {
  return STATES.map((state) => grans?.[state] && (
    <span key={state} className={state === 'on' ? 'bot-on' : state === 'paused' ? 'chip warn' : 'chip'}
      title={state === 'on' ? 'The paper bot is on for this instrument' : state === 'paused' ? 'The paper bot is paused above its loss limit. Resume it on the Settings page' : 'The state of the paper bot could not be read'}>
      {state === 'on' && <span className="dot" aria-hidden="true" />}Bot {state} · {grans[state].join(' ')}
    </span>
  ));
}
