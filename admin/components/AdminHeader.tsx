'use client';
// spec: UC-EXT-017
import { usePathname } from 'next/navigation';
import { setAdminToken } from '@/lib/api';

export function AdminHeader() {
  const pathname = usePathname();
  if (pathname === '/login') return null;
  return (
    <header className="admin">
      <strong>NiceShoply Admin</strong>
      <a href="/">概览</a>
      <a href="/products">商品</a>
      <a href="/brands">品牌</a>
      <a href="/orders">订单</a>
      <a href="/media">媒体</a>
      <a href="/extensions">扩展</a>
      <a href="/themes">主题</a>
      <a href="/market">应用市场</a>
      <a href="/network-connector">网络连接</a>
      <a href="/flags">特性开关</a>
      <a href="/settings">设置</a>
      <span style={{ flex: 1 }} />
      <button
        className="secondary"
        onClick={() => {
          setAdminToken(null);
          window.location.href = '/login';
        }}
      >
        退出
      </button>
    </header>
  );
}
