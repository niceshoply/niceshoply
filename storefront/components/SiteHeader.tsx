'use client';
// 站点头部（旧版锁定页 checkout / login / orders 使用）：与 Aurelle 主题页头保持同一视觉语言。
// 导航按 feature flag niceshoply.storefront.new_nav 切换（默认关闭 = 经典导航）。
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
    <header className="site au-header au-legacy-header">
      <a href="/" className="au-brand" aria-label="Aurelle">Aurelle</a>
      <nav className="au-nav" data-nav={newNav ? 'v2' : 'classic'} aria-label="主导航">
        <a href="/">首页</a>
        <a href="/products">商品</a>
        <a href="/cart">购物车</a>
        <a href="/orders">我的订单</a>
        <a href="/orders/lookup">订单查询</a>
        {newNav ? <a href="/pages/about">关于</a> : null}
      </nav>
      <div className="au-actions">
        {email ? (
          <>
            <span className="au-account au-account-logged">
              <span className="au-account-email" title={email}>{email}</span>
            </span>
            <button type="button" className="au-link-btn" onClick={logout}>退出</button>
          </>
        ) : (
          <a href="/login" className="au-link">登录 / 注册</a>
        )}
      </div>
    </header>
  );
}
