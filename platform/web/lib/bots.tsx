'use client';
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import type { Bots, GoSettings } from '@/lib/settings';

// Instruments whose paper bot is switched on, with the timeframes it trades.
// The owner of the bot holds this switch, so read it live from the Go settings or from the engine.
// Without the Go settings the owner is unknown, and the engine answers as for a Node bot.
export function useActiveBots(): Map<string, string[]> | null {
  const [bots, setBots] = useState<Map<string, string[]> | null>(null);
  useEffect(() => {
    let dead = false;
    api<GoSettings>('/settings').catch(() => null)
      .then((go) => (go?.owners?.bot === 'go' ? go.settings : api<{ bot?: { bots?: Bots } }>('/engine/settings')))
      .then((s) => {
        const m = new Map<string, string[]>();
        for (const [combo, b] of Object.entries(s.bot?.bots ?? {})) {
          if (!b?.enabled) continue;
          const [inst, gran] = combo.split('|').map((p) => p.trim());
          m.set(inst, [...(m.get(inst) ?? []), gran]);
        }
        if (!dead) setBots(m);
      })
      .catch(() => { if (!dead) setBots(new Map()); }); // a failed read shows no indicator rather than a wrong one
    return () => { dead = true; };
  }, []);
  return bots;
}

export function BotBadge({ grans }: { grans?: string[] }) {
  if (!grans || grans.length === 0) return null;
  return (
    <span className="bot-on" title="The paper bot is on for this instrument">
      <span className="dot" aria-hidden="true" />Bot on · {grans.join(' ')}
    </span>
  );
}
