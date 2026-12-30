'use client';
import { Suspense, useEffect, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { API_BASE } from '@/lib/api';
import { setTokens } from '@/lib/session';

function Callback() {
  const params = useSearchParams();
  const [message, setMessage] = useState('正在完成 OIDC 授权…');
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const code = params.get('code');
    const state = params.get('state');
    const verifier = window.sessionStorage.getItem('pkce_verifier') ?? '';
    const expected = window.sessionStorage.getItem('pkce_state') ?? '';
    if (!code || !state || state !== expected) {
      setMessage('授权回调参数无效（code/state 不匹配）');
      setFailed(true);
      return;
    }
    const form = new URLSearchParams({
      grant_type: 'authorization_code', code, client_id: 'storefront-web',
      redirect_uri: `${window.location.origin}/auth/callback`, code_verifier: verifier,
    });
    fetch(`${API_BASE}/oauth2/token`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' },
      body: form.toString(),
    })
      .then(async (res) => {
        const data = await res.json();
        if (!res.ok) {
          setMessage(data.message ?? '换取令牌失败');
          setFailed(true);
          return;
        }
        setTokens({ access_token: data.access_token, refresh_token: data.refresh_token, id_token: data.id_token });
        window.sessionStorage.removeItem('pkce_verifier');
        window.sessionStorage.removeItem('pkce_state');
        window.location.href = '/';
      })
      .catch(() => {
        setMessage('无法连接 API');
        setFailed(true);
      });
  }, [params]);

  return (
    <div className="card">
      <p className={failed ? 'error' : 'muted'}>{message}</p>
      {failed ? <a href="/login">返回登录</a> : null}
    </div>
  );
}

export default function AuthCallbackPage() {
  return (
    <Suspense fallback={<p className="muted">加载中…</p>}>
      <Callback />
    </Suspense>
  );
}
