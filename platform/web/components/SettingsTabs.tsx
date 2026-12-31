'use client';
import { useSearchParams } from 'next/navigation';
import { useEffect, useState, type KeyboardEvent, type ReactNode } from 'react';
import { useAddressed } from '@/lib/alerts';

const TABS = [['bots', 'Bots'], ['alerts', 'Alerts'], ['models', 'Models'], ['providers', 'Providers'], ['filter', 'Filter'], ['theme', 'Theme']] as const;
type Tab = (typeof TABS)[number][0];
type Area = [Tab, ReactNode];
const tabOf = (hash: string): Tab => (hash === 'notifications' ? 'alerts' : TABS.find(([tab]) => tab === hash)?.[0] ?? 'bots');

// The cards of the Settings page: one area at a time below a row of tabs. A hidden card stays mounted, so a change of the
// tab keeps typed text, messages and running saves.
export function SettingsTabs({ cards }: { cards: Area[] }) {
  const [hash, setHash] = useState(() => location.hash.slice(1)); // the address without its #
  const selected = tabOf(hash);
  useEffect(() => {
    const read = () => {
      setHash(location.hash.slice(1));
      scrollTo(0, 0);
      // the router learns the new hash only from replaceState, and only then does it report the menu link that removes it
      if (location.hash) history.replaceState(null, '', location.hash);
    };
    addEventListener('hashchange', read);
    return () => removeEventListener('hashchange', read);
  }, []);
  useEffect(() => { if (hash !== location.hash.slice(1)) history.replaceState(null, '', `#${hash}`); }, [hash]);
  // the menu link to this page removes the hash without a hashchange, and only the router reports that
  const navigated = useSearchParams();
  useEffect(() => { if (!location.hash) setHash(''); }, [navigated]);
  useAddressed(hash === 'notifications' ? hash : '', 'start');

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
      <div className="settings-tabs" role="tablist" aria-label="Settings" data-copilot="Tab" onKeyDown={onKey}>
        {TABS.map(([tab, name]) => <button key={tab} type="button" value={name} role="tab" id={`settings-tab-${tab}`} aria-controls="settings-area"
          aria-selected={tab === selected} tabIndex={tab === selected ? 0 : -1} onClick={() => setHash(tab)}>{name}</button>)}
      </div>
      <div className="grid settings-area" id="settings-area" role="tabpanel" aria-labelledby={`settings-tab-${selected}`}>
        {cards.map(([tab, card], i) => <div key={i} data-tab={tab} hidden={tab !== selected}>{card}</div>)}
      </div>
    </>
  );
}
