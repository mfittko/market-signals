'use client';
import { useEffect, useRef, useState } from 'react';
import { refetchOnOpen } from './live-reopen';

const REOPEN_MS = 5000;

// One open EventSource per page. The server resumes from Last-Event-ID after a
// drop and re-reads a window behind its cursor for late commits; consumers
// refetch state when `tick` changes. The browser repairs a drop itself, but it
// gives up when the request gets an HTTP error, as during an api restart. The
// page then opens a new stream every 5 s until one opens. A new stream starts
// without Last-Event-ID. Every open after a drop or a failed attempt also refetches,
// because a resume can still miss a run event that committed late. A page that
// shows one instrument passes its slug, and the server then also announces
// changes to that instrument's engine signals and to its news. Those notices carry no id,
// so a resume cannot replay them. The reopen advances both tick and newsTick to repair that.
export function useLive(filter?: (e: { runId: number; kind: string }) => boolean, instrument?: string) {
  const [tick, setTick] = useState(0);
  const [newsTick, setNewsTick] = useState(0);
  const [connected, setConnected] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const filterRef = useRef(filter);
  filterRef.current = filter;
  useEffect(() => {
    const bump = () => {
      if (timer.current) clearTimeout(timer.current);
      timer.current = setTimeout(() => setTick((t) => t + 1), 250);
    };
    let es: EventSource;
    let reopen: ReturnType<typeof setTimeout> | undefined; // apart from `timer`, which every bump clears
    let refetch = false; // true after an open or a failed attempt of any stream of this effect
    const open = () => {
      es = new EventSource(instrument ? `/api/v1/stream?instrument=${encodeURIComponent(instrument)}` : '/api/v1/stream');
      es.onopen = () => {
        setConnected(true);
        const r = refetchOnOpen(refetch); // a reconnect may have missed a run event, a signal notice or a headline
        if (r.tick) bump();
        if (r.news) setNewsTick((t) => t + 1);
        refetch = true;
      };
      es.onerror = () => {
        setConnected(false);
        refetch = true;
        if (es.readyState === 2) reopen = setTimeout(open, REOPEN_MS); // 2 is closed: the browser tries no more
      };
      es.addEventListener('run', (m) => {
        try {
          const e = JSON.parse((m as MessageEvent).data);
          if (filterRef.current && !filterRef.current(e)) return;
        } catch { /* refresh anyway */ }
        bump();
      });
      es.addEventListener('signal', bump);
      es.addEventListener('news', () => setNewsTick((t) => t + 1));
    };
    open();
    return () => { es.close(); clearTimeout(reopen); if (timer.current) clearTimeout(timer.current); };
  }, [instrument]);
  return { tick, newsTick, connected };
}
export function useNow(every = 5000) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => { const t = setInterval(() => setNow(Date.now()), every); return () => clearInterval(t); }, [every]);
  return now;
}
