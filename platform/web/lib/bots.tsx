'use client';
import { useEffect, useRef, useState } from 'react';
import { api, type BotPause, type Health } from '@/lib/api';
import type { Bots, GoSettings } from '@/lib/settings';
import { watcherEntries } from '@/lib/watcher-merge';

// The health route names a bot by this form of its key in bot.bots.
export const pairOf = (combo: string) => watcherEntries(combo)[0] ?? combo;

// The active pauses of the Go bots by pair. A Node bot has none.
const pausesOf = ({ bots }: Pick<Health, 'bots'>) =>
  new Map(bots?.flatMap((b) => (b.pause ? [[b.combo, b.pause] as [string, BotPause]] : [])));
export const readPauses = async () => pausesOf(await api<Health>('/health'));

// The active pauses, null after a failed read, and those of the last successful read. Undefined before the first answer.
// A changed refresh reads again. An answer counts when its read started after the read of the shown answer, so slow reads still show.
type Pauses = { active: Map<string, BotPause> | null; last?: Map<string, BotPause> };
export function usePauses(refresh: unknown): Pauses | undefined {
  const [pauses, setPauses] = useState<Pauses>();
  const started = useRef(0), shown = useRef(0);
  useEffect(() => {
    const n = ++started.current;
    readPauses().catch(() => null).then((active) => { if (n > shown.current) { shown.current = n; setPauses((old) => ({ active, last: active ?? old?.last })); } });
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
  const last = useRef<Map<string, BotPause>>(new Map()); // the pauses of the last successful health read
  useEffect(() => {
    let dead = false;
    const read = async () => {
      const go = await api<GoSettings>('/settings').catch(() => null);
      const goBot = go?.owners?.bot === 'go';
      const s = goBot ? go.settings : await api<{ bot?: { bots?: Bots } }>('/engine/settings');
      const health: Pick<Health, 'bots'> | null = go && !goBot ? {} : await api<Health>('/health').catch(() => null);
      const pauses = health && pausesOf(health);
      if (pauses && !dead) last.current = pauses;
      const known = health && (goBot || !health.bots); // the engine does not know the switch of a bot that Go owns
      const m = new Map<string, Grans>();
      const add = (pair: string, state: keyof Grans) => {
        const [inst, gran] = pair.split('|');
        const grans = m.get(inst) ?? {};
        m.set(inst, { ...grans, [state]: [...(grans[state] ?? []), gran] });
      };
      const enabled = Object.entries(s.bot?.bots ?? {}).filter(([, b]) => b?.enabled).map(([combo]) => pairOf(combo));
      // after a failed health read, a pair that was paused stays with an unknown state
      for (const pair of new Set([...enabled, ...(pauses ?? last.current).keys()])) add(pair, pauses?.has(pair) ? 'paused' : known ? 'on' : 'state unknown');
      return m;
    };
    // a failed read keeps the pairs of the last answer with an unknown state; without one it shows no indicator
    read().then((m) => { if (!dead) setBots(m); }, () => {
      if (!dead) setBots((old) => new Map([...(old ?? [])].map(([inst, grans]) => [inst, { 'state unknown': Object.values(grans).flat() }])));
    });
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
