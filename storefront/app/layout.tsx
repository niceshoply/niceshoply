import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';

export const metadata: Metadata = {
  title: 'NiceShoply Storefront',
  description: 'NiceShoply 默认 Web 商城（受限 DSL Theme Renderer + 内置默认主题）',
};

// 根 layout 只保留 html/body 与全局样式。
// 旧版硬编码页面的站点头/尾在 app/(legacy)/layout.tsx；
// 主题化页面（首页/404 及后续接入模板）由 ThemeRenderer 输出主题自身的 header/footer。
export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>{children}</body>
    </html>
  );
}
