'use client';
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
      <a href="/orders">订单</a>
      <a href="/flags">特性开关</a>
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
