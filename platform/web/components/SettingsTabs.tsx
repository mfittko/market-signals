'use client';
import { useSearchParams } from 'next/navigation';
import { useCallback, useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';
import { loadSettings, useSettings, type GoSettings } from '@/lib/settings';
import { t } from '@/lib/text';
import { Loading } from '@/components/ui';

const TABS = [['models', 'Models'], ['providers', 'Providers'], ['filter', 'Filter'], ['notifications', 'Notifications'], ['theme', 'Theme']] as const;
type Tab = (typeof TABS)[number][0];
type Area = [Tab, ReactNode];
const tabOf = (hash: string): Tab => (hash === 'alerts' || hash === 'notifications' ? 'notifications' : TABS.find(([tab]) => tab === hash)?.[0] ?? 'models');

type Loaded = { s: GoSettings['settings']; busy: boolean; reload: () => Promise<boolean>; epoch: number };
// A page whose cards show the settings. row stands above the title, and aside beside it.
export function SettingsFrame({ title, row, aside, children }: { title: string; row?: ReactNode; aside?: ReactNode; children: (loaded: Loaded) => ReactNode }) {
  // The cards wait for the first read of this visit, which waits for the queued saves. If it fails while the tab already holds
  // settings, the cards start from the held values and each card shows the error. Without held settings there is no card.
  const [loaded, setLoaded] = useState(false);
  const load = useCallback(async () => {
    const ok = await loadSettings();
    setLoaded(true);
    return ok;
  }, []);
  useEffect(() => { void load(); }, [load]);
  const { data, error, loading } = useSettings();
  // the Reload action of a conflict: the cards start again from the values just read
  const [epoch, setEpoch] = useState(0);
  const reload = useCallback(async () => {
    const ok = await load();
    if (ok) setEpoch((n) => n + 1); // a failed read keeps the drafts
    return ok;
  }, [load]);
  // the Reload button of the page for a failed first read: it goes away on success, so the heading takes the focus
  const [recovered, setRecovered] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => { if (recovered) heading.current?.focus({ preventScroll: true }); }, [recovered]);

  if (!loaded) return <main className="wrap settings-page">{row}<Loading full /></main>;
  if (!data) return (
    <main className="wrap settings-page">{row}<h1>{title}</h1>
      <div className="msg err" role="alert">The settings could not be read: {error}</div>
      <p><button type="button" onClick={() => void load().then(setRecovered)}>{loading > 0 ? 'Loading…' : 'Reload'}</button></p>
    </main>
  );
  return (
    <main className="wrap settings-page">{row}
      <div className="top"><div className="left"><h1 ref={heading} tabIndex={-1}>{title}</h1></div>{aside}</div>
      {children({ s: data.settings, busy: loading > 0, reload, epoch })}
    </main>
  );
}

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
          aria-selected={tab === selected} tabIndex={tab === selected ? 0 : -1} onClick={() => setHash(tab)}>{tab === 'notifications' ? t('Notifications') : name}</button>)}
      </div>
      <div className="grid settings-area" id="settings-area" role="tabpanel" aria-labelledby={`settings-tab-${selected}`}>
        {cards.map(([tab, card], i) => <div key={i} data-tab={tab} hidden={tab !== selected}>{card}</div>)}
      </div>
    </>
  );
}
