import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import { SiteHeader } from '@/components/SiteHeader';
import { Footer } from '@/components/theme/Footer';

export const metadata: Metadata = {
  title: 'NiceShoply Storefront',
  description: 'NiceShoply 默认 Web 商城（Theme Renderer 骨架 + 内置默认主题）',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        <SiteHeader />
        <main>{children}</main>
        <div style={{ maxWidth: 1080, margin: '0 auto', padding: '0 24px 24px' }}>
          <Footer />
        </div>
      </body>
    </html>
  );
}
