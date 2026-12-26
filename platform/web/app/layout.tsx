import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import './designs.css';
import { LoginPage } from '@/components/LoginPage';
import { MainNav } from '@/components/MainNav';
import { Notifier } from '@/components/Notifier';
import { THEME_SCRIPT } from '@/lib/theme';

export const metadata: Metadata = {
  title: 'Market Signals',
  description: 'Trading agents per instrument, paper only',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    // the script sets data-theme and data-design before React runs
    <html lang="en" suppressHydrationWarning>
      <head><script dangerouslySetInnerHTML={{ __html: THEME_SCRIPT }} /></head>
      <body>
        <LoginPage>
          <MainNav />
          <Notifier />
          {children}
        </LoginPage>
      </body>
    </html>
  );
}
