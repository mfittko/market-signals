import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import { LoginDialog } from '@/components/LoginDialog';
import { MainNav } from '@/components/MainNav';
import { Notifier } from '@/components/Notifier';

export const metadata: Metadata = {
  title: 'Market Signals',
  description: 'Trading agents per instrument, paper only',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body>
        <MainNav />
        <LoginDialog />
        <Notifier />
        {children}
      </body>
    </html>
  );
}
