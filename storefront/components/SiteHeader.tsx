'use client';
// 站点头部：导航按 feature flag niceshoply.storefront.new_nav 切换（默认关闭 = 经典导航）。
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { clearTokens, getTokens } from '@/lib/session';

export function SiteHeader() {
  const [newNav, setNewNav] = useState(false);
  const [email, setEmail] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    api<{ flags?: Record<string, { enabled?: boolean }> }>('/api/v1/meta/flags')
      .then((r) => {
        if (alive && r.status === 200) setNewNav(Boolean(r.data.flags?.['niceshoply.storefront.new_nav']?.enabled));
      })
      .catch(() => undefined);
    const t = getTokens();
    if (t?.access_token) {
      api<{ email?: string }>('/api/v1/auth/me', { token: t.access_token })
        .then((r) => {
          if (alive && r.status === 200) setEmail(typeof r.data.email === 'string' ? r.data.email : null);
        })
        .catch(() => undefined);
    }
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

  return (
    <header className="site">
      <strong><a href="/" style={{ color: 'inherit' }}>NiceShoply</a></strong>
      <nav data-nav={newNav ? 'v2' : 'classic'}>
        <a href="/products">商品</a>
        <a href="/cart">购物车</a>
        <a href="/orders">我的订单</a>
        <a href="/orders/lookup">订单查询</a>
        {newNav ? <a href="/pages/about">关于</a> : null}
      </nav>
      {email ? (
        <span className="row">
          <span className="muted">{email}</span>
          <button className="secondary" onClick={logout}>退出</button>
        </span>
      ) : (
        <a href="/login">登录 / 注册</a>
      )}
    </header>
  );
}
