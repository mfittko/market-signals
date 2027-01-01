'use client';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import type { Ref } from 'react';

// each link with the path sections that belong to it
const LINKS: [string, string, string[]][] = [
  ['/', 'Desk', ['', 'instruments']],
  ['/portfolio', 'Portfolio', ['portfolio', 'evaluation', 'positions']],
  ['/bots', 'Bots', ['bots', 'strategies']],
  ['/runs', 'Runs', ['runs']],
  ['/alerts', 'Alerts', ['alerts']],
  ['/settings', 'Settings', ['settings']],
];

// The two parts of the place Bots, on the page of each part.
export function BotsRow() {
  const path = usePathname();
  return <nav className="settings-tabs" aria-label="Bots">
    {[['/bots', 'Paper bots'], ['/strategies', 'Strategies']].map(([href, label]) => <Link key={href} href={href} aria-current={path === href ? 'page' : undefined}>{label}</Link>)}
  </nav>;
}

// The style sheet shows the button of the copilot as a word in the menu or, in a small window, as a round bubble.
export function MainNav({ button, open, covered, onToggle }: { button: Ref<HTMLButtonElement>; open: boolean; covered: boolean; onToggle: () => void }) {
  const section = usePathname().split('/')[1];
  const current = (sections: string[]) => (sections.includes(section) ? 'page' : undefined);
  const logo = <img src="/icon.svg" alt="" width={28} height={28} />;
  return (
    <nav className="nav" aria-label="Main" inert={covered}>
      <Link href="/" className="brand" aria-current={current(LINKS[0][2])}>{logo}Market Signals</Link>
      {LINKS.map(([href, label, sections]) => (
        <Link key={href} href={href} aria-current={current(sections)}>
          {href === '/' ? <>{logo}<span>{label}</span></> : label}
        </Link>
      ))}
      <button ref={button} type="button" className="copilot-button" aria-label="Copilot" aria-expanded={open} aria-controls="copilot" onClick={onToggle}>
        <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" strokeLinecap="round" aria-hidden="true"><path d="M4 5h16v11H11l-5 4v-4H4z" /><path d="M8 9h8M8 12h5" /></svg>
        <span>Copilot</span>
      </button>
    </nav>
  );
}
