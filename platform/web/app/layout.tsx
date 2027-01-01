import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import './designs.css';
import { Copilot } from '@/components/Copilot';
import { LoginPage } from '@/components/LoginPage';
import { Notifier } from '@/components/Notifier';
import { THEME_SCRIPT } from '@/lib/theme';

export const metadata: Metadata = {
  title: 'Market Signals',
  description: 'Trading agents per instrument, paper only',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    // the script sets data-theme, data-design and data-desk before React runs
    <html lang="en" suppressHydrationWarning>
      <head><script dangerouslySetInnerHTML={{ __html: THEME_SCRIPT }} /></head>
      <body>
        <LoginPage>
          <Notifier />
          <Copilot>{children}</Copilot>
        </LoginPage>
      </body>
    </html>
  );
}
