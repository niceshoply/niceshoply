import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import { AdminHeader } from '@/components/AdminHeader';

export const metadata: Metadata = { title: 'NiceShoply Admin', description: 'NiceShoply 管理后台' };

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        <AdminHeader />
        <main>{children}</main>
      </body>
    </html>
  );
}
