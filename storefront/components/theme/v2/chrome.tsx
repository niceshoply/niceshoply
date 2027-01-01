'use client';
// 全局组件：announcement-bar / header / footer（Aurelle 主题视觉：深色公告条、三栏页头、分栏亚麻色页脚）。
// 行为与旧默认主题一致：购物车数量、会员登录态/退出、头部搜索入口与购物车入口开关、吸顶开关；主题不执行任何脚本。
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { cartHeaders, clearTokens, getTokens, setCartToken } from '@/lib/session';
import { ArrowIcon, SafeLink, bool, str, themeAssetSrc, type ThemeComponentProps } from './shared';

export function AnnouncementBar({ settings }: ThemeComponentProps) {
  const text = str(settings, 'text');
  if (!text) return null;
  const bg = str(settings, 'background', '#211f1c');
  const fg = str(settings, 'text_color', '#ffffff');
  const link = str(settings, 'link');
  const content = <span>{text}</span>;
  return (
    <div className="ns-announcement au-notice" style={{ background: bg, color: fg }}>
      {link ? <SafeLink href={link} className="au-notice-link">{content}</SafeLink> : content}
    </div>
  );
}

function MenuIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M2 6h20M2 12h20M2 18h20" />
    </svg>
  );
}

function SearchIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="10.5" cy="10.5" r="7.5" /><path d="m16 16 5 5" />
    </svg>
  );
}

function UserIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="7.5" r="4.25" /><path d="M4 21a8 7.5 0 0 1 16 0" />
    </svg>
  );
}

function BagIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M4.7 7.5h14.6l1.2 14H3.5l1.2-14ZM8.5 9V6a3.5 3.5 0 0 1 7 0v3" />
    </svg>
  );
}

function CloseIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="m5 5 14 14M5 19 19 5" />
    </svg>
  );
}

export function Header({ settings, ctx }: ThemeComponentProps) {
  const logo = themeAssetSrc(str(settings, 'logo'));
  const showSearch = bool(settings, 'show_search', true);
  const showCart = bool(settings, 'show_cart', true);
  const sticky = bool(settings, 'sticky', true);
  const [cartCount, setCartCount] = useState<number | null>(null);
  const [email, setEmail] = useState<string | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const locale = ctx.locale;

  useEffect(() => {
    if (!showCart) return;
    let alive = true;
    const load = () => {
      api<{ items?: unknown[]; cart_token?: string }>('/api/v1/cart', {
        headers: cartHeaders(),
        token: getTokens()?.access_token ?? null,
      })
        .then((r) => {
          if (!alive) return;
          if (r.status === 200) {
            // 游客首次访问时 API 会创建游客车并返回 token，落盘以便后续页面/加购复用同一购物车。
            if (typeof r.data.cart_token === 'string' && r.data.cart_token) setCartToken(r.data.cart_token);
            setCartCount(r.data.items?.length ?? 0);
          }
        })
        .catch(() => undefined);
    };
    load();
    const onChange = () => load();
    if (typeof window !== 'undefined') window.addEventListener('ns:cart-changed', onChange);
    return () => {
      alive = false;
      if (typeof window !== 'undefined') window.removeEventListener('ns:cart-changed', onChange);
    };
  }, [showCart]);

  // 读取当前会员登录态（与 legacy SiteHeader 共用 localStorage 的 niceshoply.tokens）。
  useEffect(() => {
    const t = getTokens();
    if (!t?.access_token) return;
    let alive = true;
    api<{ email?: string }>('/api/v1/auth/me', { token: t.access_token })
      .then((r) => {
        if (alive && r.status === 200) setEmail(typeof r.data.email === 'string' ? r.data.email : null);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, []);

  function logout() {
    const t = getTokens();
    if (t) {
      api('/api/v1/auth/logout', { method: 'POST', body: { refresh_token: t.refresh_token ?? '' }, token: t.access_token, idem: true }).catch(() => undefined);
    }
    clearTokens();
    setEmail(null);
    window.location.href = '/';
  }

  const zh = locale === 'zh-CN';
  // 与旧默认主题一致的导航集合；新增「品牌故事」对应 CMS 页面 /pages/about。
  const nav = [
    { href: '/', label: zh ? '首页' : 'Home' },
    { href: '/products', label: zh ? '全部商品' : 'Shop' },
    { href: '/collections', label: zh ? '分类' : 'Collections' },
    { href: '/pages/about', label: zh ? '品牌故事' : 'Our story' },
    { href: '/blog', label: zh ? '品牌杂志' : 'Journal' },
    { href: '/orders', label: zh ? '我的订单' : 'My orders' },
    { href: '/orders/lookup', label: zh ? '订单查询' : 'Order lookup' },
  ];

  return (
    <header className={`ns-header au-header${sticky ? ' is-sticky' : ''}`}>
      <button
        type="button"
        className="au-menu"
        aria-controls="ns-nav"
        aria-expanded={menuOpen}
        aria-label={zh ? '打开导航菜单' : 'Menu'}
        onClick={() => setMenuOpen((v) => !v)}
      >
        {menuOpen ? <CloseIcon /> : <MenuIcon />}
      </button>

      <a href="/" className="ns-header-brand au-brand" aria-label="Aurelle">
        {logo ? (
          // eslint-disable-next-line @next/next/no-img-element
          <img src={logo} alt="Aurelle" />
        ) : 'Aurelle'}
      </a>

      <nav id="ns-nav" className={`au-nav${menuOpen ? ' is-open' : ''}`} aria-label={zh ? '主导航' : 'Main menu'}>
        {nav.map((n) => (
          <a key={n.href} href={n.href} onClick={() => setMenuOpen(false)}>{n.label}</a>
        ))}
      </nav>

      <div className="au-actions">
        {showSearch ? (
          <button
            type="button"
            className="au-action-btn"
            aria-controls="ns-search"
            aria-expanded={searchOpen}
            aria-label={zh ? '搜索' : 'Search'}
            onClick={() => setSearchOpen((v) => !v)}
          >
            <SearchIcon />
          </button>
        ) : null}
        {email ? (
          <span className="au-account au-account-logged">
            <UserIcon />
            <span className="au-account-email" title={email}>{email}</span>
            <button type="button" className="au-link-btn" onClick={logout}>{zh ? '退出' : 'Sign out'}</button>
          </span>
        ) : (
          <a href="/login" className="au-account" aria-label={zh ? '登录' : 'Sign in'}>
            <UserIcon />
            <span className="au-action-text">{zh ? '登录' : 'Sign in'}</span>
          </a>
        )}
        {showCart ? (
          <a href="/cart" className="ns-header-cart au-bag" aria-label={zh ? '购物车' : 'Shopping bag'}>
            <BagIcon />
            {cartCount !== null ? <span className="icon-quantity">{cartCount}</span> : null}
            <span className="au-action-text">{zh ? '购物车' : 'Bag'}</span>
          </a>
        ) : null}
      </div>

      {showSearch ? (
        <form id="ns-search" className="au-search" action="/search" method="get" role="search" hidden={!searchOpen}>
          <input
            type="search"
            name="q"
            required
            placeholder={zh ? '搜索商品名称、颜色或材质' : 'Search products'}
            aria-label={zh ? '搜索商品' : 'Search products'}
          />
          <button type="submit" aria-label={zh ? '提交搜索' : 'Search'}><ArrowIcon /></button>
          <button type="button" aria-label={zh ? '关闭搜索' : 'Close search'} onClick={() => setSearchOpen(false)}><CloseIcon /></button>
        </form>
      ) : null}
    </header>
  );
}

export function Footer({ settings, ctx }: ThemeComponentProps) {
  const text = str(settings, 'text');
  const showPayments = bool(settings, 'show_payment_icons', false);
  const year = new Date().getFullYear();
  const zh = ctx.locale === 'zh-CN';
  const groups: { title: string; links: { href: string; label: string }[] }[] = [
    {
      title: zh ? '选购' : 'Shop',
      links: [
        { href: '/products', label: zh ? '全部商品' : 'Shop all' },
        { href: '/collections', label: zh ? '全部分类' : 'Collections' },
        { href: '/cart', label: zh ? '购物车' : 'Shopping bag' },
        { href: '/search', label: zh ? '搜索' : 'Search' },
      ],
    },
    {
      title: zh ? '客户服务' : 'Client care',
      links: [
        { href: '/orders/lookup', label: zh ? '订单查询' : 'Order lookup' },
        { href: '/orders', label: zh ? '我的订单' : 'My orders' },
        { href: '/login', label: zh ? '会员登录' : 'Account' },
      ],
    },
    {
      title: zh ? '探索' : 'Explore',
      links: [
        { href: '/', label: zh ? '首页' : 'Home' },
        { href: '/pages/about', label: zh ? '品牌故事' : 'Our story' },
        { href: '/blog', label: zh ? '品牌杂志' : 'Journal' },
      ],
    },
  ];
  return (
    <footer className="ns-footer au-footer">
      <div className="au-footer-grid">
        <div className="au-footer-brand">
          <a href="/" className="au-brand">Aurelle</a>
          {text ? <p className="au-footer-text">{text}</p> : null}
        </div>
        {groups.map((g) => (
          <div key={g.title} className="au-footer-col">
            <strong>{g.title}</strong>
            {g.links.map((l) => (
              <a key={`${l.href}-${l.label}`} href={l.href}>{l.label}</a>
            ))}
          </div>
        ))}
      </div>
      <div className="au-credits">
        <span>© {year} Aurelle</span>
        <span>{zh ? '由 NiceShoply 驱动' : 'Powered by NiceShoply'}</span>
        {showPayments ? (
          <span className="ns-footer-payments au-payments" aria-label="payment methods">VISA · Mastercard · PayPal</span>
        ) : null}
      </div>
    </footer>
  );
}
