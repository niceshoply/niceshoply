// spec: UC-THEME-020
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  REMOTE_ASSET_CACHE_TTL_MS,
  handleThemeAssetRequestAsync,
  resetThemeAssetCacheForTests,
} from '@/lib/theme/assets';
import { defaultThemeDir, loadDefaultTheme } from '@/lib/theme/loader';
import { resetThemeCacheForTests, type ActiveTheme } from '@/lib/theme/remote';

const REMOTE_LOGO = Buffer.from(
  '<svg xmlns="http://www.w3.org/2000/svg"><rect width="2" height="2" fill="red"/></svg>',
  'utf8',
);
const REMOTE_SHA = crypto.createHash('sha256').update(REMOTE_LOGO).digest('hex');
const LOCAL_LOGO = fs.readFileSync(path.join(defaultThemeDir(), 'assets', 'logo.svg'));
const LOCAL_ETAG = `"${crypto.createHash('sha256').update(LOCAL_LOGO).digest('hex')}"`;

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function activeFixtureWithRemoteLogo(): ActiveTheme {
  const bundle = loadDefaultTheme();
  return {
    theme_key: bundle.manifest.id,
    version: bundle.manifest.version,
    checksum: `sha256:${'cd'.repeat(32)}`,
    manifest: clone(bundle.manifest) as unknown as Record<string, unknown>,
    settings_schema: clone(bundle.settingsSchema) as unknown as Record<string, unknown>,
    settings_data: clone(bundle.settingsData) as unknown as Record<string, unknown>,
    templates: clone(bundle.templates) as unknown as Record<string, unknown>,
    locales: {
      en: clone(bundle.locales.en),
      'zh-CN': clone(bundle.locales['zh-CN']),
    },
    assets: [
      {
        path: 'assets/logo.svg',
        size_bytes: REMOTE_LOGO.byteLength,
        sha256: REMOTE_SHA,
        url: '/api/v1/theme/active/assets/logo.svg',
      },
    ],
  };
}

interface FetchCall {
  url: string;
  init?: RequestInit;
}

function makeRouter(
  active: ActiveTheme,
  assetHandler?: (url: string, init?: RequestInit) => Promise<Response> | Response,
) {
  const calls: FetchCall[] = [];
  const impl = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    if (url.endsWith('/api/v1/theme/active')) return jsonResponse(active);
    if (assetHandler) return assetHandler(url, init);
    if (url.endsWith('/api/v1/theme/active/assets/logo.svg')) {
      return new Response(new Uint8Array(REMOTE_LOGO), {
        status: 200,
        headers: { 'Content-Type': 'image/svg+xml', ETag: `"${REMOTE_SHA}"` },
      });
    }
    return jsonResponse({ code: 'NOT_FOUND', message: 'not found', request_id: 'r1' }, 404);
  });
  return { impl, calls };
}

const ENV_KEYS = ['THEME_SOURCE', 'THEME_API_REVALIDATE_SECONDS', 'API_BASE_URL', 'NEXT_PUBLIC_API_BASE_URL'] as const;

let savedEnv: Record<string, string | undefined> = {};
let warnSpy: ReturnType<typeof vi.spyOn>;

beforeEach(() => {
  savedEnv = {};
  for (const key of ENV_KEYS) savedEnv[key] = process.env[key];
  delete process.env.THEME_SOURCE;
  delete process.env.THEME_API_REVALIDATE_SECONDS;
  delete process.env.API_BASE_URL;
  delete process.env.NEXT_PUBLIC_API_BASE_URL;
  resetThemeCacheForTests();
  resetThemeAssetCacheForTests();
  warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => {
  resetThemeCacheForTests();
  resetThemeAssetCacheForTests();
  warnSpy.mockRestore();
  for (const key of ENV_KEYS) {
    if (savedEnv[key] === undefined) delete process.env[key];
    else process.env[key] = savedEnv[key];
  }
});

describe('theme-assets remote proxy for active API theme', () => {
  it('proxies active remote theme assets through /theme-assets with immutable cache headers and ETag', async () => {
    const active = activeFixtureWithRemoteLogo();
    const { impl, calls } = makeRouter(active);

    const res = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      { fetchImpl: impl, apiBase: 'http://api.test:8080' },
    );

    expect(res.status).toBe(200);
    expect(res.headers.get('content-type')).toBe('image/svg+xml; charset=utf-8');
    expect(res.headers.get('etag')).toBe(`"${REMOTE_SHA}"`);
    expect(res.headers.get('cache-control')).toBe('public, max-age=31536000, immutable');
    expect(res.headers.get('x-content-type-options')).toBe('nosniff');
    expect(res.headers.get('content-security-policy')).toBe("default-src 'none'; sandbox");
    expect(res.headers.get('content-length')).toBe(String(REMOTE_LOGO.byteLength));
    const body = Buffer.from(await res.arrayBuffer());
    expect(body.equals(REMOTE_LOGO)).toBe(true);

    const assetCall = calls.find((c) => c.url === 'http://api.test:8080/api/v1/theme/active/assets/logo.svg');
    expect(assetCall).toBeTruthy();
    expect((assetCall?.init?.headers as Record<string, string>).Accept).toBe('image/svg+xml; charset=utf-8');
    expect(assetCall?.init?.signal).toBeInstanceOf(AbortSignal);
  });

  it('returns 304 without refetching when If-None-Match matches the active asset sha256', async () => {
    const { impl, calls } = makeRouter(activeFixtureWithRemoteLogo());

    const res = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg', {
        headers: { 'If-None-Match': `"${REMOTE_SHA}"` },
      }),
      ['logo.svg'],
      { fetchImpl: impl },
    );

    expect(res.status).toBe(304);
    expect(res.headers.get('etag')).toBe(`"${REMOTE_SHA}"`);
    expect(res.headers.get('cache-control')).toBe('public, max-age=31536000, immutable');
    expect(res.headers.get('x-content-type-options')).toBe('nosniff');
    expect(calls.filter((c) => c.url.includes('/assets/'))).toHaveLength(0);
  });

  it('rejects traversal and encoded path variants before contacting the theme API', async () => {
    const { impl, calls } = makeRouter(activeFixtureWithRemoteLogo());
    const cases: Array<[string, number[]]> = [
      ['/theme-assets/%2e%2e/theme.json', [400, 404]],
      ['/theme-assets/..%2ftheme.json', [400, 404]],
      ['/theme-assets/%6cogo.svg', [400]],
      ['/theme-assets/logo..svg', [400]],
      ['/theme-assets/icons/../../logo.svg', [400, 404]],
      ['/theme-assets/theme.json', [404]],
      ['/theme-assets/logo.css', [404]],
    ];
    for (const [pathname, statuses] of cases) {
      const res = await handleThemeAssetRequestAsync(
        new Request(`http://localhost${pathname}`),
        undefined,
        { fetchImpl: impl },
      );
      expect(statuses, pathname).toContain(res.status);
      expect(res.headers.get('cache-control'), pathname).toBe('no-store');
    }
    expect(calls).toHaveLength(0);

    const mismatch = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['other.svg'],
      { fetchImpl: impl },
    );
    expect(mismatch.status).toBe(400);
    expect(calls).toHaveLength(0);
  });

  it('falls back to the local default theme when the remote asset endpoint fails', async () => {
    const failures: Array<(url: string, init?: RequestInit) => Promise<Response> | Response> = [
      () => new Response('Not Found', { status: 404 }),
      () => new Response('Service Unavailable', { status: 503 }),
      () => Promise.reject(new Error('socket hang up')),
    ];
    for (const failure of failures) {
      resetThemeCacheForTests();
      resetThemeAssetCacheForTests();
      const { impl } = makeRouter(activeFixtureWithRemoteLogo(), failure);
      const res = await handleThemeAssetRequestAsync(
        new Request('http://localhost/theme-assets/logo.svg'),
        ['logo.svg'],
        { fetchImpl: impl },
      );
      expect(res.status).toBe(200);
      expect(res.headers.get('etag')).toBe(LOCAL_ETAG);
      expect(res.headers.get('cache-control')).toBe('public, max-age=3600, stale-while-revalidate=86400');
      const body = Buffer.from(await res.arrayBuffer());
      expect(body.equals(LOCAL_LOGO)).toBe(true);
    }
    expect(warnSpy).toHaveBeenCalled();
  });

  it('falls back to local default when the requested asset is not in the active theme manifest', async () => {
    const active = activeFixtureWithRemoteLogo();
    active.assets = [];
    const { impl, calls } = makeRouter(active);

    const res = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      { fetchImpl: impl },
    );
    expect(res.status).toBe(200);
    expect(res.headers.get('etag')).toBe(LOCAL_ETAG);
    expect(calls.filter((c) => c.url.includes('/assets/'))).toHaveLength(0);

    const missing = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/missing.svg'),
      ['missing.svg'],
      { fetchImpl: impl },
    );
    expect(missing.status).toBe(404);
    expect(calls.filter((c) => c.url.includes('/assets/'))).toHaveLength(0);
  });

  it('serves local assets without touching the theme API when THEME_SOURCE=local', async () => {
    process.env.THEME_SOURCE = 'local';
    const { impl, calls } = makeRouter(activeFixtureWithRemoteLogo());

    const res = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      { fetchImpl: impl },
    );

    expect(res.status).toBe(200);
    expect(res.headers.get('etag')).toBe(LOCAL_ETAG);
    expect(calls).toHaveLength(0);
  });

  it('caches proxied remote assets briefly in process memory', async () => {
    let clock = 2_000_000;
    const { impl, calls } = makeRouter(activeFixtureWithRemoteLogo());
    const opts = { fetchImpl: impl, now: () => clock };
    const assetCallCount = () => calls.filter((c) => c.url.includes('/assets/')).length;

    expect(REMOTE_ASSET_CACHE_TTL_MS).toBe(60_000);
    const first = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      opts,
    );
    expect(first.status).toBe(200);
    expect(assetCallCount()).toBe(1);

    const second = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      opts,
    );
    expect(second.status).toBe(200);
    expect(assetCallCount()).toBe(1);
    expect(Buffer.from(await second.arrayBuffer()).equals(REMOTE_LOGO)).toBe(true);

    // 超过 60s 字节缓存（同时超过 30s active 缓存）后重新回源。
    clock += 61_000;
    const third = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      opts,
    );
    expect(third.status).toBe(200);
    expect(assetCallCount()).toBe(2);
  });

  it('falls back to local when proxied bytes do not match the manifest sha256', async () => {
    const { impl } = makeRouter(activeFixtureWithRemoteLogo(), () =>
      new Response(new Uint8Array(Buffer.from('tampered bytes', 'utf8')), { status: 200 }));

    const res = await handleThemeAssetRequestAsync(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['logo.svg'],
      { fetchImpl: impl },
    );

    expect(res.status).toBe(200);
    expect(res.headers.get('etag')).toBe(LOCAL_ETAG);
    expect(String(warnSpy.mock.calls[0]?.[0] ?? '')).toContain('sha256');
  });
});
