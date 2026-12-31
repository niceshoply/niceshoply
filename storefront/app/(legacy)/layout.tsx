import type { ReactNode } from 'react';
import { SiteHeader } from '@/components/SiteHeader';
import { Footer } from '@/components/theme/Footer';

// 旧版硬编码页面（cart/checkout/orders/login/products 等）继续使用原有站点头尾，
// 保持 M2-02 v0.1 不回归；这些页面将在后续模板接入波次迁移到 ThemeRenderer。
export default function LegacyLayout({ children }: { children: ReactNode }) {
  return (
    <>
      <SiteHeader />
      <main>{children}</main>
      <div style={{ maxWidth: 1080, margin: '0 auto', padding: '0 24px 24px' }}>
        <Footer />
      </div>
    </>
  );
}
