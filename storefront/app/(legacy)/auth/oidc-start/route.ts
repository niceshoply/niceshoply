// OIDC 授权发起代理：主 API 的 GET /oauth2/authorize 需要 Authorization: Bearer <会员令牌>，
// 浏览器整页跳转无法携带该头，因此由同源 Route Handler 携带令牌请求 API，读取 302 Location 后
// 返回给登录页，由前端跳转到同源 /auth/callback?code=...&state=...（见 login/page.tsx）。
import { NextRequest, NextResponse } from 'next/server';

const API_BASE = process.env.NEXT_PUBLIC_API_BASE_URL ?? 'http://localhost:8080';

interface StartBody {
  access_token?: unknown;
  query?: unknown;
}

export async function POST(req: NextRequest) {
  let body: StartBody | null = null;
  try {
    body = (await req.json()) as StartBody;
  } catch {
    body = null;
  }
  const accessToken = typeof body?.access_token === 'string' ? body.access_token : '';
  const query = typeof body?.query === 'string' ? body.query : '';
  if (!accessToken || !query) {
    return NextResponse.json({ error: '缺少 OIDC 授权参数' }, { status: 400 });
  }

  let upstream: Response;
  try {
    upstream = await fetch(`${API_BASE}/oauth2/authorize?${query}`, {
      headers: { Authorization: `Bearer ${accessToken}`, Accept: 'application/json' },
      redirect: 'manual',
      cache: 'no-store',
    });
  } catch {
    return NextResponse.json({ error: '无法连接 API' }, { status: 502 });
  }

  if (upstream.status >= 300 && upstream.status < 400) {
    const location = upstream.headers.get('location') ?? '';
    try {
      const target = new URL(location, req.nextUrl.origin);
      // 只允许跳回本站回调地址，避免开放重定向。
      if (target.origin !== req.nextUrl.origin) {
        return NextResponse.json({ error: 'OIDC 回调地址不在本站（请检查 SEED_OIDC_REDIRECT_URIS 配置）' }, { status: 400 });
      }
      return NextResponse.json({ location: `${target.pathname}${target.search}` });
    } catch {
      return NextResponse.json({ error: 'OIDC 授权返回了无效的回调地址' }, { status: 400 });
    }
  }

  let message = 'OIDC 授权失败';
  try {
    const data = (await upstream.json()) as { message?: unknown };
    if (typeof data.message === 'string' && data.message) message = data.message;
  } catch {
    /* ignore */
  }
  const status = upstream.status === 401 ? 401 : 400;
  return NextResponse.json({ error: message }, { status });
}
