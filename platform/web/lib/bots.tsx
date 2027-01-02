'use client';
import { useEffect, useRef, useState } from 'react';
import { api, readHealth, slugOf, type BotPause, type BotSkip, type Health } from '@/lib/api';
import type { GoSettings } from '@/lib/settings';
import { t } from '@/lib/text';
import { when } from '@/lib/time';
import { watcherEntries } from '@/lib/watcher-merge';

// The health route names a bot by this form of its key in bot.bots.
export const pairOf = (combo: string) => watcherEntries(combo)[0] ?? combo;

// The address of the decisions of one pair on the Evaluation page.
export function decisionsLink(pair: string) {
  const [instrument, granularity] = pair.split('|');
  return `/evaluation?${new URLSearchParams({ instrument, granularity })}#bot-decisions`;
}

// The id of the row of one pair on the page Bots, for example wtico-usd-m5.
export const rowId = (pair: string) => slugOf(pair).replace('|', '-');

// The active pauses of the paper bots by pair.
export const pausesOf = (health: Health) => new Map(health.bots?.flatMap((b) => (b.pause ? [[b.combo, b.pause] as [string, BotPause]] : [])));

// The reasons of platform/internal/api/paper.go, in the past tense, because the cause can be gone.
const SKIPPED: Record<string, string> = {
  'paid model calls are off': t('Paid decisions were off.'),
  'paused': t('The bot was paused after its loss limit.'),
  'halted': t('The paper account was halted.'),
  'no strategy assigned to this bot': t('The bot had no strategy with an active version.'),
  'combo not in active strategy scope': t('Its strategy did not cover this pair.'),
  'not watched': t('The pair was not watched.'),
  'The daily budget for Alpaca instruments is used up': t('The daily budget for Alpaca instruments was used up.'),
  'no time left for the model call': t('No time was left for the model call.'),
};
export const skipText = ({ bar, reason }: BotSkip) => t('Last skipped bar: {time}. {reason}', { time: when(bar), reason: SKIPPED[reason] ?? reason });

const readPauses = async () => pausesOf(await readHealth());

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
export type Grans = Partial<Record<(typeof STATES)[number], string[]>>;

// Instruments whose paper bot is switched on or paused, with the timeframes of each state. A changed refresh reads again.
// A changed tick reads again only when a part of the last read failed, because each read also reads the settings and the health.
// ok tells whether the last read got both, and is undefined before the first one ends.
export function useActiveBots(refresh?: unknown, tick?: number) {
  const [bots, setBots] = useState<Map<string, Grans> | null>(null);
  const [ok, setOk] = useState<boolean>();
  const last = useRef<Map<string, BotPause>>(new Map()); // the pauses of the last successful health read
  const failed = useRef(false);
  const [retry, setRetry] = useState(0);
  useEffect(() => { if (failed.current) setRetry((n) => n + 1); }, [tick]);
  useEffect(() => {
    let dead = false;
    const read = async () => {
      const { settings } = await api<GoSettings>('/settings');
      const pauses = await readPauses().catch(() => null);
      if (!dead) { failed.current = !pauses; if (pauses) last.current = pauses; }
      const m = new Map<string, Grans>();
      const add = (pair: string, state: keyof Grans) => {
        const [inst, gran] = pair.split('|');
        const grans = m.get(inst) ?? {};
        m.set(inst, { ...grans, [state]: [...(grans[state] ?? []), gran] });
      };
      const enabled = Object.entries(settings.bot?.bots ?? {}).filter(([, b]) => b?.enabled).map(([combo]) => pairOf(combo));
      // after a failed health read, a pair that was paused stays with an unknown state
      for (const pair of new Set([...enabled, ...(pauses ?? last.current).keys()])) add(pair, !pauses ? 'state unknown' : pauses.has(pair) ? 'paused' : 'on');
      return m;
    };
    // a failed read keeps the pairs of the last answer with an unknown state; without one it shows no indicator
    read().then((m) => { if (!dead) { setBots(m); setOk(!failed.current); } }, () => {
      if (dead) return;
      failed.current = true;
      setOk(false);
      setBots((old) => old && new Map([...old].map(([inst, grans]) => [inst, { 'state unknown': Object.values(grans).flat() }])));
    });
    return () => { dead = true; };
  }, [refresh, retry]);
  return { bots, ok, setOk };
}

export function BotBadge({ grans }: { grans?: Grans }) {
  return STATES.map((state) => grans?.[state] && (
    <span key={state} className={state === 'on' ? 'bot-on' : state === 'paused' ? 'chip warn' : 'chip'}
      title={state === 'on' ? 'The paper bot is on for this instrument' : state === 'paused' ? 'The paper bot is paused above its loss limit. Resume it on the page Bots' : 'The state of the paper bot could not be read'}>
      {state === 'on' && <span className="dot" aria-hidden="true" />}Bot {state} · {grans[state].join(' ')}
    </span>
  ));
}
