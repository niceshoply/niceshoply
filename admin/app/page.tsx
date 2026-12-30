'use client';
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';

interface Me { email?: string; name?: string; roles?: string[]; permissions?: string[] }

export default function DashboardPage() {
  const [me, setMe] = useState<Me | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api<Me>('/api/admin/v1/auth/me')
      .then((r) => {
        if (r.status === 200) setMe(r.data);
        else if (r.status === 401) window.location.href = '/login';
        else setError(r.error ?? '加载失败');
      })
      .catch(() => setError('无法连接 API'));
  }, []);

  return (
    <div>
      <h1>概览</h1>
      {error ? <p className="error">{error}</p> : null}
      {me ? (
        <div className="card">
          <p>当前管理员：<strong>{me.name}</strong>（{me.email}）</p>
          <p>角色：{(me.roles ?? []).join(', ') || '—'}</p>
          <p className="muted">权限：{(me.permissions ?? []).join(', ')}</p>
          <div className="row">
            <a className="btn" href="/products">商品管理</a>
            <a className="btn" href="/orders">订单管理</a>
            <a className="btn" href="/flags">特性开关</a>
          </div>
        </div>
      ) : (
        <p className="muted">加载中…</p>
      )}
    </div>
  );
}
