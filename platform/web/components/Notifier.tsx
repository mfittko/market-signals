'use client';
import { useRouter } from 'next/navigation';
import { useEffect } from 'react';
import { fetchAlerts, loadPrefs, loadSeen, saveSeen, timeMs } from '@/lib/alerts';

// Raises desktop notifications for new alert events while any console tab is open.
// The first poll only records what already exists, so opening the console never floods.
export function Notifier() {
  const router = useRouter();
  useEffect(() => {
    if (typeof Notification === 'undefined') return;
    let alive = true;
    const tick = async () => {
      if (Notification.permission !== 'granted') return;
      const prefs = loadPrefs();
      const feed = await fetchAlerts().catch(() => null);
      if (!alive || !feed) return;
      const seen = loadSeen();
      const next = new Set(seen ?? []);
      for (const e of feed.events) {
        // an unsent signal stays unseen, because its owner can still mark it as sent
        if (e.notifies === false || next.has(e.id)) continue;
        next.add(e.id);
        // a proposal or trade older than 30 minutes is history; the other kinds carry their own age limit
        const fresh = e.notifies ?? Date.now() - timeMs(e.at) < 30 * 60_000;
        if (seen && fresh && prefs[e.kind === 'rule' || e.kind === 'watch' ? 'signal' : e.kind]) {
          // the condition of a rule can name buy or sell, so it stays in the console
          const n = new Notification(e.title, { body: e.kind === 'rule' ? '' : e.detail.slice(0, 180), tag: e.id });
          n.onclick = () => { window.focus(); if (e.href) router.push(e.href); n.close(); };
        }
      }
      saveSeen(next);
    };
    void tick();
    const id = setInterval(tick, 30_000);
    return () => { alive = false; clearInterval(id); };
  }, [router]); // the router is the same object on every page, so the poll runs on
  return null;
}
