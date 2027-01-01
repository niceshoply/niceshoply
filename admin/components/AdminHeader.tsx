'use client';
// spec: UC-EXT-017
import { usePathname } from 'next/navigation';
import { setAdminToken } from '@/lib/api';

const NAV_ITEMS: { href: string; label: string }[] = [
  { href: '/', label: '概览' },
  { href: '/products', label: '商品' },
  { href: '/brands', label: '品牌' },
  { href: '/orders', label: '订单' },
  { href: '/media', label: '媒体' },
  { href: '/extensions', label: '扩展' },
  { href: '/themes', label: '主题' },
  { href: '/market', label: '应用市场' },
  { href: '/network-connector', label: '网络连接' },
  { href: '/flags', label: '特性开关' },
  { href: '/settings', label: '设置' },
];

// 当前页高亮：概览仅精确匹配，其余按路径前缀匹配（如 /orders/[id] 高亮「订单」）。
function isActive(pathname: string | null, href: string): boolean {
  if (!pathname) return false;
  if (href === '/') return pathname === '/';
  return pathname === href || pathname.startsWith(`${href}/`);
}

export function AdminHeader() {
  const pathname = usePathname();
  if (pathname === '/login') return null;
  return (
    <header className="admin">
      <strong>NiceShoply Admin</strong>
      <nav className="admin-nav" aria-label="管理后台导航">
        {NAV_ITEMS.map((item) => {
          const active = isActive(pathname, item.href);
          return (
            <a
              key={item.href}
              href={item.href}
              aria-current={active ? 'page' : undefined}
              className={active ? 'active' : undefined}
            >
              {item.label}
            </a>
          );
        })}
      </nav>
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
