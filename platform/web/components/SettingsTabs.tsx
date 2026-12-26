'use client';
import { useSearchParams } from 'next/navigation';
import { useEffect, useState, type KeyboardEvent, type ReactNode } from 'react';
import { useAddressed } from '@/lib/alerts';

const TABS = [['bots', 'Bots'], ['alerts', 'Alerts'], ['models', 'Models'], ['filter', 'Filter'], ['console', 'Console']] as const;
type Tab = (typeof TABS)[number][0];
type Area = [Tab, ReactNode];
const tabOf = (hash: string): Tab => (hash === 'notifications' ? 'alerts' : TABS.find(([tab]) => tab === hash)?.[0] ?? 'bots');

// The cards of the Settings page: one area at a time below a row of tabs while `on`, else two columns. Both layouts share
// one tree, so a change of the tab or of the layout keeps typed text, messages and running saves.
export function SettingsTabs({ on, side, main }: { on: boolean; side: Area[]; main: Area[] }) {
  // the address without its #; in two columns, a click stores the area of its card, which stays open when the tabs appear
  const [hash, setHash] = useState(() => location.hash.slice(1));
  const selected = tabOf(hash);
  useEffect(() => {
    const read = () => {
      setHash(location.hash.slice(1));
      if (on) scrollTo(0, 0);
      // the router learns the new hash only from replaceState, and only then does it report the menu link that removes it
      if (on && location.hash) history.replaceState(null, '', location.hash);
    };
    addEventListener('hashchange', read);
    return () => removeEventListener('hashchange', read);
  }, [on]);
  useEffect(() => { if (on && hash !== location.hash.slice(1)) history.replaceState(null, '', `#${hash}`); }, [on, hash]);
  // the menu link to this page removes the hash without a hashchange, and only the router reports that
  const navigated = useSearchParams();
  useEffect(() => { if (on && !location.hash) setHash(''); }, [on, navigated]);
  useAddressed(on && hash === 'notifications' ? hash : '', 'start');

  const onKey = (e: KeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
    const i = TABS.findIndex(([tab]) => tab === selected);
    const next = e.key === 'ArrowLeft' ? i - 1 : e.key === 'ArrowRight' ? i + 1 : e.key === 'Home' ? 0 : e.key === 'End' ? -1 : null;
    if (next === null) return;
    e.preventDefault();
    if (e.repeat) return; // a held key would change the address too often, and WebKit throws after 100 changes in 10 seconds
    const [to] = TABS.at(next % TABS.length)!; // -1 is the last tab, so both ends wrap
    setHash(to);
    document.getElementById(`settings-tab-${to}`)?.focus();
  };

  return (
    <>
      {on && <div className="settings-tabs" role="tablist" aria-label="Settings" onKeyDown={onKey}>
        {TABS.map(([tab, name]) => <button key={tab} type="button" role="tab" id={`settings-tab-${tab}`} aria-controls="settings-area"
          aria-selected={tab === selected} tabIndex={tab === selected ? 0 : -1} onClick={() => setHash(tab)}>{name}</button>)}
      </div>}
      <div className={on ? 'grid settings-area' : 'grid two side-first'} {...(on && { id: 'settings-area', role: 'tabpanel', 'aria-labelledby': `settings-tab-${selected}` })}>
        {[side, main].map((areas, column) => (
          <div key={column} className="grid">
            {areas.map(([tab, card], i) => <div key={i} hidden={on && tab !== selected} onClickCapture={on ? undefined : () => setHash(tab)}>{card}</div>)}
          </div>
        ))}
      </div>
    </>
  );
}
