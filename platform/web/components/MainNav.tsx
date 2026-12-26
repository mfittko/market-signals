'use client';
import Link from 'next/link';
import { usePathname } from 'next/navigation';

// each link with the path sections that belong to it
const LINKS: [string, string, string[]][] = [
  ['/', 'Desk', ['', 'instruments']],
  ['/portfolio', 'Portfolio', ['portfolio', 'evaluation', 'positions']],
  ['/strategies', 'Strategies', ['strategies']],
  ['/runs', 'Runs', ['runs']],
  ['/alerts', 'Alerts', ['alerts']],
  ['/settings', 'Settings', ['settings']],
];

export function MainNav() {
  const section = usePathname().split('/')[1];
  const current = (sections: string[]) => (sections.includes(section) ? 'page' : undefined);
  return (
    <nav className="nav" aria-label="Main">
      <Link href="/" className="brand" aria-current={current(LINKS[0][2])}>Market Signals</Link>
      {LINKS.map(([href, label, sections]) => (
        <Link key={href} href={href} aria-current={current(sections)}>
          {href === '/' ? <><img src="/icon.svg" alt="" width={28} height={28} /><span>{label}</span></> : label}
        </Link>
      ))}
    </nav>
  );
}
