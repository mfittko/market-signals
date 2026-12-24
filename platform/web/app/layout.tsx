import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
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
        <Notifier />
        {children}
      </body>
    </html>
  );
}
