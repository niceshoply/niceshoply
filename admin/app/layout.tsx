import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
import { AdminHeader } from '@/components/AdminHeader';

export const metadata: Metadata = { title: 'NiceShoply Admin', description: 'NiceShoply 管理后台' };

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        {/* 左右结构外壳：左侧 AdminHeader（现为固定侧边栏，/login 返回 null）+ 右侧满宽内容区 */}
        <div className="admin-shell">
          <AdminHeader />
          <div className="admin-main">
            <main>{children}</main>
          </div>
        </div>
      </body>
    </html>
  );
}
