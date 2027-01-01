'use client';
import { useState } from 'react';
import { api, setAdminToken } from '@/lib/api';

// 后端英文错误统一映射为中文提示；不泄露账号是否存在。
function friendlyLoginError(raw: string | undefined, status: number): string {
  if (raw === 'invalid email or password' || status === 401) return '邮箱或密码错误';
  if (status === 403) return '账号已被禁用，请联系其他管理员';
  if (status === 429) return '尝试过于频繁，请稍后再试';
  return raw ?? '登录失败';
}

export default function AdminLoginPage() {
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    const r = await api<{ access_token: string }>('/api/admin/v1/auth/login', { method: 'POST', body: { email, password }, token: null });
    setBusy(false);
    if (r.status !== 200) {
      setError(friendlyLoginError(r.error, r.status));
      return;
    }
    setAdminToken(r.data.access_token);
    window.location.href = '/';
  }

  return (
    <div className="card" style={{ maxWidth: 420, margin: '60px auto' }}>
      <h1>管理后台登录</h1>
      <form onSubmit={submit}>
        <label>邮箱</label>
        <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} style={{ width: '100%' }} autoComplete="username" />
        <label>密码</label>
        <input type="password" required value={password} onChange={(e) => setPassword(e.target.value)} style={{ width: '100%' }} autoComplete="current-password" />
        {error ? <p className="error">{error}</p> : null}
        <div style={{ marginTop: 14 }}><button type="submit" disabled={busy}>{busy ? '登录中…' : '登录'}</button></div>
      </form>
      {process.env.NODE_ENV !== 'production' ? (
        <p className="muted" style={{ marginTop: 14 }}>开发环境种子管理员：admin@example.test / test-only-password-123</p>
      ) : null}
    </div>
  );
}
