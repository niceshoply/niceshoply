'use client';
// 全局组件：announcement-bar / header / footer。
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { cartHeaders, clearTokens, getTokens, setCartToken } from '@/lib/session';
import { SafeLink, bool, str, type ThemeComponentProps } from './shared';

export function AnnouncementBar({ settings }: ThemeComponentProps) {
  const text = str(settings, 'text');
  if (!text) return null;
  const bg = str(settings, 'background', '#111111');
  const fg = str(settings, 'text_color', '#ffffff');
  const link = str(settings, 'link');
  const content = <span>{text}</span>;
  return (
    <div className="ns-announcement" style={{ background: bg, color: fg, textAlign: 'center', fontSize: 13, padding: '8px 16px' }}>
      {link ? <SafeLink href={link} style={{ color: fg, textDecoration: 'underline' }}>{content}</SafeLink> : content}
    </div>
  );
}

export function Header({ settings, ctx }: ThemeComponentProps) {
  const logo = str(settings, 'logo');
  const showSearch = bool(settings, 'show_search', true);
  const showCart = bool(settings, 'show_cart', true);
  const sticky = bool(settings, 'sticky', true);
  const [cartCount, setCartCount] = useState<number | null>(null);
  const [email, setEmail] = useState<string | null>(null);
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
  const nav = [
    { href: '/', label: zh ? '首页' : 'Home' },
    { href: '/products', label: zh ? '商品' : 'Products' },
    { href: '/collections', label: zh ? '分类' : 'Collections' },
    { href: '/orders', label: zh ? '我的订单' : 'My orders' },
    { href: '/orders/lookup', label: zh ? '订单查询' : 'Order lookup' },
    { href: '/blog', label: zh ? '博客' : 'Journal' },
  ];

  return (
    <header
      className="ns-header"
      style={{
        borderBottom: '1px solid var(--ns-color-border)',
        background: 'var(--ns-color-background)',
        position: sticky ? 'sticky' : 'static',
        top: 0,
        zIndex: 20,
      }}
    >
      <div
        className="ns-container"
        style={{
          maxWidth: 'var(--ns-layout-page-width)',
          margin: '0 auto',
          padding: '12px 24px',
          display: 'flex',
          alignItems: 'center',
          gap: 18,
          flexWrap: 'wrap',
        }}
      >
        <a href="/" className="ns-header-brand" style={{ fontWeight: 700, color: 'var(--ns-color-text)' }}>
          {logo
            ? // eslint-disable-next-line @next/next/no-img-element
              <img src={logo} alt="logo" style={{ maxHeight: 32 }} />
            : 'NiceShoply'}
        </a>
        <nav style={{ display: 'flex', gap: 14, flex: 1, flexWrap: 'wrap' }}>
          {nav.map((n) => (
            <a key={n.href} href={n.href} style={{ color: 'var(--ns-color-text)' }}>{n.label}</a>
          ))}
        </nav>
        {showSearch ? (
          <form action="/search" method="get" style={{ display: 'flex', gap: 6 }}>
            <input type="search" name="q" placeholder={locale === 'zh-CN' ? '搜索商品' : 'Search'} aria-label="search" />
          </form>
        ) : null}
        {showCart ? (
          <a href="/cart" className="ns-header-cart" style={{ color: 'var(--ns-color-text)', fontWeight: 600 }}>
            {locale === 'zh-CN' ? '购物车' : 'Cart'}{cartCount !== null && cartCount > 0 ? ` (${cartCount})` : ''}
          </a>
        ) : null}
        {email ? (
          <span style={{ display: 'flex', alignItems: 'center', gap: 10, fontSize: 14 }}>
            <span style={{ color: 'var(--ns-color-muted)' }}>{email}</span>
            <button type="button" className="secondary" onClick={logout} style={{ fontSize: 14, padding: '4px 10px' }}>
              {zh ? '退出' : 'Sign out'}
            </button>
          </span>
        ) : (
          <a href="/login" style={{ color: 'var(--ns-color-muted)', fontSize: 14 }}>
            {zh ? '登录' : 'Sign in'}
          </a>
        )}
      </div>
    </header>
  );
}

export function Footer({ settings, ctx }: ThemeComponentProps) {
  const text = str(settings, 'text');
  const showPayments = bool(settings, 'show_payment_icons', false);
  const year = new Date().getFullYear();
  return (
    <footer
      className="ns-footer"
      style={{
        borderTop: '1px solid var(--ns-color-border)',
        marginTop: 'var(--ns-spacing-section-gap)',
        background: 'var(--ns-color-surface)',
        color: 'var(--ns-color-muted)',
      }}
    >
      <div
        className="ns-container"
        style={{ maxWidth: 'var(--ns-layout-page-width)', margin: '0 auto', padding: '32px 24px', fontSize: 14 }}
      >
        <div style={{ display: 'flex', gap: 24, flexWrap: 'wrap', justifyContent: 'space-between' }}>
          <div>
            <strong style={{ color: 'var(--ns-color-text)' }}>NiceShoply</strong>
            {text ? <p style={{ maxWidth: 420 }}>{text}</p> : null}
          </div>
          <nav style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
            <a href="/products">{ctx.locale === 'zh-CN' ? '全部商品' : 'Products'}</a>
            <a href="/collections">{ctx.locale === 'zh-CN' ? '全部分类' : 'Collections'}</a>
            <a href="/blog">{ctx.locale === 'zh-CN' ? '博客' : 'Journal'}</a>
            <a href="/orders">{ctx.locale === 'zh-CN' ? '我的订单' : 'My orders'}</a>
            <a href="/orders/lookup">{ctx.locale === 'zh-CN' ? '订单查询' : 'Order lookup'}</a>
            <a href="/pages/about">{ctx.locale === 'zh-CN' ? '关于我们' : 'About'}</a>
          </nav>
        </div>
        <div style={{ marginTop: 24, display: 'flex', justifyContent: 'space-between', gap: 12, flexWrap: 'wrap' }}>
          <span>© {year} NiceShoply</span>
          {showPayments ? (
            <span className="ns-footer-payments" aria-label="payment methods">VISA · Mastercard · PayPal</span>
          ) : null}
        </div>
      </div>
    </footer>
  );
}
