import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import { LoginDialog } from '@/components/LoginDialog';
import { MainNav } from '@/components/MainNav';
import { Notifier } from '@/components/Notifier';
import { THEME_SCRIPT } from '@/lib/theme';

export const metadata: Metadata = {
  title: 'Market Signals',
  description: 'Trading agents per instrument, paper only',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    // the script sets data-theme before React runs
    <html lang="en" suppressHydrationWarning>
      <head><script dangerouslySetInnerHTML={{ __html: THEME_SCRIPT }} /></head>
      <body>
        <MainNav />
        <LoginDialog />
        <Notifier />
        {children}
      </body>
    </html>
  );
}
