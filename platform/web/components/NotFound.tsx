'use client';
import Link from 'next/link';
import { useSyncExternalStore } from 'react';
import { t } from '@/lib/text';

const TEXTS = {
  instrument: [t('Instrument not found'), t('No instrument matches this address.')],
  position: [t('Position not found'), t('No position matches this address.')],
  run: [t('Run not found'), t('No run matches this address.')],
  page: [t('Page not found'), t('No page matches this address.')],
};
const never = () => () => {};

export function NotFound({ what }: { what: keyof typeof TEXTS }) {
  // the server does not know the language, so the text appears only in the browser
  if (!useSyncExternalStore(never, () => true, () => false)) return null;
  const [title, text] = TEXTS[what];
  return (
    <main className="wrap">
      <p className="crumb">{what === 'run' ? <Link href="/runs">{t('Back to runs')}</Link> : <Link href="/">{t('Back to the desk')}</Link>}</p>
      <h1>{title}</h1>
      <p className="muted">{text}</p>
    </main>
  );
}
