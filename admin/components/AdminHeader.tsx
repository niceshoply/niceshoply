'use client';
// spec: UC-EXT-017
import type { ReactNode } from 'react';
import { usePathname } from 'next/navigation';
import { setAdminToken } from '@/lib/api';

// 菜单顺序与 href 保持不变；图标为内联 SVG（不引入图标库），颜色跟随 currentColor。
const NAV_ITEMS: { href: string; label: string; icon: ReactNode }[] = [
  {
    href: '/',
    label: '概览',
    icon: (
      <>
        <rect x="3" y="3" width="7.5" height="7.5" rx="1.5" />
        <rect x="13.5" y="3" width="7.5" height="7.5" rx="1.5" />
        <rect x="3" y="13.5" width="7.5" height="7.5" rx="1.5" />
        <rect x="13.5" y="13.5" width="7.5" height="7.5" rx="1.5" />
      </>
    ),
  },
  {
    href: '/products',
    label: '商品',
    icon: (
      <>
        <path d="M21 8.5 12 3.5 3 8.5v7L12 20.5l9-5v-7Z" />
        <path d="m3 8.5 9 5 9-5" />
        <path d="M12 13.5v7" />
      </>
    ),
  },
  {
    href: '/brands',
    label: '品牌',
    icon: (
      <>
        <path d="M20.6 13.4 13.4 20.6a2 2 0 0 1-2.83 0L3 13V3h10l7.6 7.6a2 2 0 0 1 0 2.83Z" />
        <circle cx="7.5" cy="7.5" r="1.3" />
      </>
    ),
  },
  {
    href: '/orders',
    label: '订单',
    icon: (
      <>
        <path d="M6 3h12v18l-3-2-3 2-3-2-3 2V3Z" />
        <path d="M9 8h6" />
        <path d="M9 12h6" />
      </>
    ),
  },
  {
    href: '/media',
    label: '媒体',
    icon: (
      <>
        <rect x="3" y="4" width="18" height="16" rx="2" />
        <circle cx="8.5" cy="9.5" r="1.5" />
        <path d="m21 15-5-5L5 21" />
      </>
    ),
  },
  {
    href: '/extensions',
    label: '扩展',
    icon: (
      <>
        <path d="M12 22v-5" />
        <path d="M9 8V2" />
        <path d="M15 8V2" />
        <path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z" />
      </>
    ),
  },
  {
    href: '/themes',
    label: '主题',
    icon: (
      <>
        <path d="M12 2C6.5 2 2 6.5 2 12s4.5 10 10 10c.93 0 1.65-.75 1.65-1.69 0-.44-.18-.84-.44-1.13-.29-.29-.44-.65-.44-1.12a1.64 1.64 0 0 1 1.67-1.67h2c3.05 0 5.56-2.5 5.56-5.55C21.97 6.01 17.46 2 12 2Z" />
        <circle cx="13.5" cy="6.5" r="1.1" fill="currentColor" stroke="none" />
        <circle cx="17.5" cy="10.5" r="1.1" fill="currentColor" stroke="none" />
        <circle cx="8.5" cy="7.5" r="1.1" fill="currentColor" stroke="none" />
        <circle cx="6.5" cy="12.5" r="1.1" fill="currentColor" stroke="none" />
      </>
    ),
  },
  {
    href: '/market',
    label: '应用市场',
    icon: (
      <>
        <path d="M6 2 3 6v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6l-3-4H6Z" />
        <path d="M3 6h18" />
        <path d="M16 10a4 4 0 0 1-8 0" />
      </>
    ),
  },
  {
    href: '/network-connector',
    label: '网络连接',
    icon: (
      <>
        <circle cx="12" cy="12" r="10" />
        <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20" />
        <path d="M2 12h20" />
      </>
    ),
  },
  {
    href: '/flags',
    label: '特性开关',
    icon: (
      <>
        <rect x="2" y="6" width="20" height="12" rx="6" />
        <circle cx="8" cy="12" r="2.2" />
      </>
    ),
  },
  {
    href: '/settings',
    label: '设置',
    icon: (
      <>
        <path d="M21 4h-7" />
        <path d="M10 4H3" />
        <path d="M21 12h-9" />
        <path d="M8 12H3" />
        <path d="M21 20h-5" />
        <path d="M12 20H3" />
        <path d="M14 2v4" />
        <path d="M8 10v4" />
        <path d="M16 18v4" />
      </>
    ),
  },
];

// 当前页高亮：概览仅精确匹配，其余按路径前缀匹配（如 /orders/[id] 高亮「订单」）。
function isActive(pathname: string | null, href: string): boolean {
  if (!pathname) return false;
  if (href === '/') return pathname === '/';
  return pathname === href || pathname.startsWith(`${href}/`);
}

/**
 * 后台导航：由顶部横栏改为左侧固定侧边栏（品牌区 + 纵向菜单 + 底部退出）。
 * /login 不渲染侧栏（返回 null），此时 .admin-shell 仅剩右侧 .admin-main 自动占满全宽。
 * 窄屏（<= 900px）样式见 globals.css 媒体查询：侧栏变为顶部横条、菜单横向滚动。
 */
export function AdminHeader() {
  const pathname = usePathname();
  if (pathname === '/login') return null;
  return (
    <aside className="admin-sidebar" aria-label="管理后台侧边栏">
      <div className="admin-brand">
        <span className="admin-brand-mark" aria-hidden="true">N</span>
        <span className="admin-brand-text">
          <strong className="admin-brand-name">NiceShoply Admin</strong>
          <span className="admin-brand-sub">管理后台</span>
        </span>
      </div>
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
              <svg
                className="admin-nav-icon"
                viewBox="0 0 24 24"
                width="18"
                height="18"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.8"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
                focusable="false"
              >
                {item.icon}
              </svg>
              <span>{item.label}</span>
            </a>
          );
        })}
      </nav>
      <div className="admin-sidebar-footer">
        <button
          type="button"
          className="admin-logout"
          onClick={() => {
            setAdminToken(null);
            window.location.href = '/login';
          }}
        >
          <svg
            className="admin-logout-icon"
            viewBox="0 0 24 24"
            width="16"
            height="16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
            focusable="false"
          >
            <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
            <path d="m16 17 5-5-5-5" />
            <path d="M21 12H9" />
          </svg>
          <span>退出</span>
        </button>
      </div>
    </aside>
  );
}
