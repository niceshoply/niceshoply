'use client';
import { useState } from 'react';
import { api, idemKey } from '@/lib/api';
import { randomVerifier, pkceChallenge, setTokens, type Tokens } from '@/lib/session';

export default function LoginPage() {
  const [mode, setMode] = useState<'login' | 'register'>('login');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [name, setName] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const r = mode === 'login'
        ? await api<Tokens>('/api/v1/auth/login', { method: 'POST', body: { email, password } })
        : await api<Tokens>('/api/v1/auth/register', { method: 'POST', body: { email, password, name: name || 'Customer' }, idem: true });
      if (r.status !== 200 && r.status !== 201) {
        setError(r.error ?? '操作失败');
        return;
      }
      setTokens({ access_token: r.data.access_token, refresh_token: r.data.refresh_token });
      window.location.href = '/';
    } catch {
      setError('无法连接 API');
    } finally {
      setBusy(false);
    }
  }

  async function oidcLogin() {
    try {
      const verifier = randomVerifier();
      const challenge = await pkceChallenge(verifier);
      const state = idemKey();
      const redirectUri = `${window.location.origin}/auth/callback`;
      window.sessionStorage.setItem('pkce_verifier', verifier);
      window.sessionStorage.setItem('pkce_state', state);
      const apiBase = process.env.NEXT_PUBLIC_API_BASE_URL ?? 'http://localhost:8080';
      const q = new URLSearchParams({
        response_type: 'code', client_id: 'storefront-web', redirect_uri: redirectUri,
        scope: 'openid profile email', state, code_challenge: challenge, code_challenge_method: 'S256',
      });
      window.location.href = `${apiBase}/oauth2/authorize?${q.toString()}`;
    } catch {
      setError('无法发起 OIDC 授权（需要已登录会话）');
    }
  }

  return (
    <div className="card" style={{ maxWidth: 440 }}>
      <h1>{mode === 'login' ? '会员登录' : '会员注册'}</h1>
      <form onSubmit={submit}>
        {mode === 'register' ? (
          <>
            <label>姓名</label>
            <input value={name} onChange={(e) => setName(e.target.value)} style={{ width: '100%' }} />
          </>
        ) : null}
        <label>邮箱</label>
        <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} style={{ width: '100%' }} />
        <label>密码（至少 8 位，含字母与数字）</label>
        <input type="password" required value={password} onChange={(e) => setPassword(e.target.value)} style={{ width: '100%' }} />
        {error ? <p className="error">{error}</p> : null}
        <div className="row" style={{ marginTop: 12 }}>
          <button type="submit" disabled={busy}>{busy ? '提交中…' : mode === 'login' ? '登录' : '注册'}</button>
          <button type="button" className="secondary" onClick={() => setMode(mode === 'login' ? 'register' : 'login')}>
            {mode === 'login' ? '没有账号？去注册' : '已有账号？去登录'}
          </button>
        </div>
      </form>
      <hr style={{ margin: '20px 0', border: 0, borderTop: '1px solid var(--line)' }} />
      <p className="muted">已登录会员可使用 OIDC 授权码 + PKCE 登录本商城：</p>
      <button type="button" className="secondary" onClick={oidcLogin}>使用 OIDC 登录</button>
    </div>
  );
}
