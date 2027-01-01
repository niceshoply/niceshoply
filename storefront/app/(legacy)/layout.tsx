import type { ReactNode } from 'react';
import { SiteHeader } from '@/components/SiteHeader';
import { Footer } from '@/components/theme/Footer';

// 旧版硬编码页面（checkout / login / orders 等锁定交易与认证页）继续使用旧版核心实现，
// 通过 SiteHeader/Footer 与 Aurelle 主题页头页脚保持同一视觉；主题化页面走 ThemeRenderer。
export default function LegacyLayout({ children }: { children: ReactNode }) {
  return (
    <>
      <SiteHeader />
      <main className="legacy-main">{children}</main>
      <Footer />
    </>
  );
}
