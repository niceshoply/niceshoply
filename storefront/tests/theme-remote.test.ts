// spec: UC-THEME-019
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { defaultThemeDir, loadDefaultTheme } from '@/lib/theme/loader';
import { buildThemePageProps } from '@/lib/theme/page-props';
import {
  DEFAULT_THEME_REVALIDATE_SECONDS,
  mapActiveThemeToBundle,
  normalizeLocaleKey,
  resetThemeCacheForTests,
  resolveActiveThemeBundle,
  type ActiveTheme,
} from '@/lib/theme/remote';
import { renderPage } from '@/lib/theme/render';
import type { ThemeBundle } from '@/lib/theme/types';
import { TEMPLATE_NAMES, validateBundle } from '@/lib/theme/validate';

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function sha256Hex(data: string | Buffer): string {
  return crypto.createHash('sha256').update(data).digest('hex');
}

const LOGO_BYTES = fs.readFileSync(path.join(defaultThemeDir(), 'assets', 'logo.svg'));
const LOGO_SHA = sha256Hex(LOGO_BYTES);

/** 基于内置默认主题构造一份符合契约的 ActiveTheme 载荷（用于模拟远程 API 响应）。 */
function activeThemeFixture(): ActiveTheme {
  const bundle = loadDefaultTheme();
  return {
    theme_key: bundle.manifest.id,
    version: bundle.manifest.version,
    checksum: `sha256:${'ab'.repeat(32)}`,
    manifest: clone(bundle.manifest) as unknown as Record<string, unknown>,
    settings_schema: clone(bundle.settingsSchema) as unknown as Record<string, unknown>,
    // 只保留部分快照键，用于验证与 schema 默认值合并的行为。
    settings_data: {
      header_logo: '/theme-assets/logo.svg',
      header_show_cart: false,
      footer_text: '远程快照页脚',
    },
    templates: clone(bundle.templates) as unknown as Record<string, unknown>,
    locales: {
      'en.default': clone(bundle.locales.en),
      'zh-CN.json': clone(bundle.locales['zh-CN']),
    },
    assets: [
      {
        path: 'assets/logo.svg',
        size_bytes: LOGO_BYTES.byteLength,
        sha256: LOGO_SHA,
        url: '/api/v1/theme/active/assets/logo.svg',
      },
    ],
  };
}

function withHeroHeading(active: ActiveTheme, heading: string): ActiveTheme {
  const tpl = clone(active.templates.index as Record<string, unknown>) as {
    sections: Record<string, { settings?: Record<string, unknown> }>;
  };
  const hero = tpl.sections.hero;
  if (!hero) throw new Error('fixture missing hero section');
  hero.settings = { ...(hero.settings ?? {}), heading };
  return { ...active, templates: { ...active.templates, index: tpl } };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function makeFetch(handler: (url: string, init?: RequestInit) => Promise<Response> | Response) {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  const impl = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    return handler(url, init);
  });
  return { impl, calls };
}

const ENV_KEYS = [
  'THEME_SOURCE',
  'THEME_API_REVALIDATE_SECONDS',
  'API_BASE_URL',
  'NEXT_PUBLIC_API_BASE_URL',
] as const;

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
  warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => {
  resetThemeCacheForTests();
  warnSpy.mockRestore();
  for (const key of ENV_KEYS) {
    if (savedEnv[key] === undefined) delete process.env[key];
    else process.env[key] = savedEnv[key];
  }
  vi.unstubAllGlobals();
});

describe('remote active theme mapping', () => {
  it('maps an ActiveTheme payload to a validated ThemeBundle with manifest templates locales settings and assets', () => {
    const active = activeThemeFixture();
    const bundle = mapActiveThemeToBundle(active);

    expect(bundle.manifest).toEqual(active.manifest);
    expect(bundle.settingsSchema).toEqual(active.settings_schema);
    expect(Object.keys(bundle.templates).sort()).toEqual([...TEMPLATE_NAMES].sort());
    expect(Object.keys(bundle.templates)).toHaveLength(11);
    expect(Object.keys(bundle.locales).sort()).toEqual(['en', 'zh-CN']);
    expect(bundle.locales.en).toEqual(active.locales['en.default']);
    expect(bundle.locales['zh-CN']).toEqual(active.locales['zh-CN.json']);
    expect(bundle.assets).toEqual([{ path: 'assets/logo.svg', size: LOGO_BYTES.byteLength }]);
    expect(bundle.files).toBeUndefined();
    expect(bundle.remoteInfo).toEqual({
      themeKey: active.theme_key,
      version: active.version,
      checksum: active.checksum,
      assetsUrlPrefix: '/api/v1/theme/active/assets',
    });

    const report = validateBundle(bundle);
    expect(report.errors).toEqual([]);
    expect(report.ok).toBe(true);
  });

  it('normalizes locale keys such as en.default and json suffixes to BCP47 language codes', () => {
    expect(normalizeLocaleKey('en.default')).toBe('en');
    expect(normalizeLocaleKey('en.default.json')).toBe('en');
    expect(normalizeLocaleKey('zh-CN.json')).toBe('zh-CN');
    expect(normalizeLocaleKey('zh-CN')).toBe('zh-CN');

    const active = activeThemeFixture();
    active.locales = {
      'en.default.json': clone(active.locales['en.default']),
      'zh-CN.json': clone(active.locales['zh-CN.json']),
      'ja.default': clone(active.locales['en.default']),
    };
    const bundle = mapActiveThemeToBundle(active);
    expect(Object.keys(bundle.locales).sort()).toEqual(['en', 'ja', 'zh-CN']);
    expect(bundle.locales.en).toEqual(active.locales['en.default.json']);
    expect(validateBundle(bundle).ok).toBe(true);
  });

  it('merges settings_data over schema defaults and rejects unknown settings_data keys', () => {
    const active = activeThemeFixture();
    const bundle = mapActiveThemeToBundle(active);

    // 快照显式值覆盖 schema 默认值；快照缺省的键回填 schema 默认值。
    expect(bundle.settingsData.header_show_cart).toBe(false);
    expect(bundle.settingsData.footer_text).toBe('远程快照页脚');
    expect(bundle.settingsData.header_show_search).toBe(true);
    expect(bundle.settingsData.header_logo).toBe('/theme-assets/logo.svg');
    expect(validateBundle(bundle).ok).toBe(true);

    const rendered = renderPage(bundle, 'index', { locale: 'zh-CN' });
    expect(rendered.source).toBe('active');
    const header = rendered.page.sections.find((s) => s.type === 'header');
    expect(header?.settings.show_cart).toBe(false);

    const invalid = activeThemeFixture();
    invalid.settings_data = { ...invalid.settings_data, not_in_schema: 'x' };
    const invalidBundle = mapActiveThemeToBundle(invalid);
    expect(validateBundle(invalidBundle).ok).toBe(false);
    expect((invalidBundle.fileErrors ?? []).join('\n')).toContain('not_in_schema');
  });
});

describe('resolveActiveThemeBundle fetch fallback gate and cache', () => {
  it('returns source api with a validated remote bundle when GET /api/v1/theme/active succeeds', async () => {
    const active = activeThemeFixture();
    const { impl, calls } = makeFetch(() => jsonResponse(active));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl, apiBase: 'http://api.test:8080' });

    expect(result.source).toBe('api');
    expect(result.bundle).not.toBeNull();
    expect(validateBundle(result.bundle as ThemeBundle).ok).toBe(true);
    expect(result.info).toMatchObject({
      themeKey: active.theme_key,
      version: active.version,
      checksum: active.checksum,
      assetsUrlPrefix: '/api/v1/theme/active/assets',
    });
    expect(result.info?.assets).toEqual([
      {
        path: 'assets/logo.svg',
        relPath: 'logo.svg',
        sizeBytes: LOGO_BYTES.byteLength,
        sha256: LOGO_SHA,
        url: '/api/v1/theme/active/assets/logo.svg',
      },
    ]);
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('http://api.test:8080/api/v1/theme/active');
    expect((calls[0].init?.headers as Record<string, string>).Accept).toBe('application/json');
    expect(calls[0].init?.signal).toBeInstanceOf(AbortSignal);
  });

  it('falls back to local default on 404 THEME_NOT_ACTIVE with a warning', async () => {
    const { impl } = makeFetch(() =>
      jsonResponse({ code: 'THEME_NOT_ACTIVE', message: 'no active theme', request_id: 'r1' }, 404));
    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.info).toBeUndefined();
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(warnSpy).toHaveBeenCalled();
    const firstWarn = String(warnSpy.mock.calls[0]?.[0] ?? '');
    expect(firstWarn).toContain('404');
    expect(firstWarn).toContain('THEME_NOT_ACTIVE');
  });

  it('falls back to local default on 503 THEME_STORAGE_UNAVAILABLE with a warning', async () => {
    const { impl } = makeFetch(() =>
      jsonResponse({ code: 'THEME_STORAGE_UNAVAILABLE', message: 'storage down', request_id: 'r2' }, 503));
    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.info).toBeUndefined();
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    const warnings = warnSpy.mock.calls.map((c) => String(c[0])).join('\n');
    expect(warnings).toContain('503');
    expect(warnings).toContain('THEME_STORAGE_UNAVAILABLE');
  });

  it('falls back to local default when fetch rejects with a network error', async () => {
    const { impl } = makeFetch(() => {
      throw new Error('connect ECONNREFUSED 127.0.0.1:8080');
    });
    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(String(warnSpy.mock.calls[0]?.[0] ?? '')).toContain('ECONNREFUSED');
  });

  it('falls back to local default when the API request times out via AbortSignal', async () => {
    const { impl } = makeFetch((_url, init) => new Promise<Response>((_resolve, reject) => {
      const signal = init?.signal;
      if (!signal) {
        reject(new Error('missing abort signal'));
        return;
      }
      if (signal.aborted) {
        reject(new Error('aborted'));
        return;
      }
      signal.addEventListener('abort', () => reject(new Error('aborted by timeout')), { once: true });
    }));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl, timeoutMs: 20 });

    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(String(warnSpy.mock.calls[0]?.[0] ?? '')).toContain('aborted by timeout');
  });

  it('rejects a remote bundle containing a locked checkout template and falls back to local', async () => {
    const active = activeThemeFixture();
    active.templates = {
      ...active.templates,
      checkout: {
        template: 'checkout',
        sections: {
          header: { type: 'header', settings: {} },
          body: { type: 'rich-text', settings: {} },
          footer: { type: 'footer', settings: {} },
        },
        order: ['header', 'body', 'footer'],
      },
    };
    const { impl } = makeFetch(() => jsonResponse(active));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(String(warnSpy.mock.calls[0]?.[0] ?? '')).toContain('校验失败');
    expect(String(warnSpy.mock.calls[0]?.[0] ?? '')).toContain('checkout');
  });

  it('rejects a remote bundle containing an unknown component and falls back to local', async () => {
    const active = activeThemeFixture();
    const tpl = clone(active.templates.index as Record<string, unknown>) as {
      sections: Record<string, { type: string }>;
    };
    tpl.sections.hero.type = 'evil-widget';
    active.templates = { ...active.templates, index: tpl };
    const { impl } = makeFetch(() => jsonResponse(active));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    const warnings = warnSpy.mock.calls.map((c) => String(c[0])).join('\n');
    expect(warnings).toContain('校验失败');
    expect(warnings).toContain('evil-widget');
  });

  it('rejects a remote bundle containing a forbidden asset extension and falls back to local', async () => {
    const active = activeThemeFixture();
    active.assets = [
      ...active.assets,
      {
        path: 'assets/evil.js',
        size_bytes: 12,
        sha256: 'a'.repeat(64),
        url: '/api/v1/theme/active/assets/evil.js',
      },
    ];
    const { impl } = makeFetch(() => jsonResponse(active));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    const warnings = warnSpy.mock.calls.map((c) => String(c[0])).join('\n');
    expect(warnings).toContain('校验失败');
    expect(warnings).toContain('evil.js');
  });

  it('serves cached remote results within the revalidate TTL and refetches after expiry', async () => {
    let clock = 1_000_000;
    const active = activeThemeFixture();
    const { impl, calls } = makeFetch(() => jsonResponse(active));
    const opts = { fetchImpl: impl, now: () => clock };

    expect(DEFAULT_THEME_REVALIDATE_SECONDS).toBe(30);
    const first = await resolveActiveThemeBundle(opts);
    expect(first.source).toBe('api');
    const second = await resolveActiveThemeBundle(opts);
    expect(second.source).toBe('api');
    expect(calls).toHaveLength(1);

    clock += 29_000;
    await resolveActiveThemeBundle(opts);
    expect(calls).toHaveLength(1);

    clock += 2_000; // 超过 30s TTL
    await resolveActiveThemeBundle(opts);
    expect(calls).toHaveLength(2);
  });

  it('honors THEME_API_REVALIDATE_SECONDS override and disables caching when set to 0', async () => {
    let clock = 1_000_000;
    const { impl, calls } = makeFetch(() => jsonResponse(activeThemeFixture()));
    process.env.THEME_API_REVALIDATE_SECONDS = '10';

    await resolveActiveThemeBundle({ fetchImpl: impl, now: () => clock });
    clock += 9_000;
    await resolveActiveThemeBundle({ fetchImpl: impl, now: () => clock });
    expect(calls).toHaveLength(1);
    clock += 2_000;
    await resolveActiveThemeBundle({ fetchImpl: impl, now: () => clock });
    expect(calls).toHaveLength(2);

    resetThemeCacheForTests();
    process.env.THEME_API_REVALIDATE_SECONDS = '0';
    await resolveActiveThemeBundle({ fetchImpl: impl, now: () => clock });
    await resolveActiveThemeBundle({ fetchImpl: impl, now: () => clock });
    expect(calls).toHaveLength(4);
  });

  it('caches fallback results briefly to avoid hammering the API on every request', async () => {
    let clock = 1_000_000;
    const { impl, calls } = makeFetch(() =>
      jsonResponse({ code: 'THEME_NOT_ACTIVE', message: 'none', request_id: 'r3' }, 404));
    const opts = { fetchImpl: impl, now: () => clock };

    const first = await resolveActiveThemeBundle(opts);
    expect(first.source).toBe('local');
    clock += 4_000;
    const second = await resolveActiveThemeBundle(opts);
    expect(second.source).toBe('local');
    expect(calls).toHaveLength(1);

    clock += 2_000; // 超过失败短缓存 5s
    await resolveActiveThemeBundle(opts);
    expect(calls).toHaveLength(2);
  });

  it('deduplicates concurrent in-flight theme requests into a single fetch', async () => {
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const active = activeThemeFixture();
    let count = 0;
    const fetchImpl = vi.fn(async () => {
      count += 1;
      await gate;
      return jsonResponse(active);
    });

    const p1 = resolveActiveThemeBundle({ fetchImpl });
    const p2 = resolveActiveThemeBundle({ fetchImpl });
    const p3 = resolveActiveThemeBundle({ fetchImpl });
    expect(count).toBe(1);
    release?.();
    const [r1, r2, r3] = await Promise.all([p1, p2, p3]);

    expect([r1.source, r2.source, r3.source]).toEqual(['api', 'api', 'api']);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('skips the API entirely when THEME_SOURCE=local', async () => {
    process.env.THEME_SOURCE = 'local';
    const { impl, calls } = makeFetch(() => jsonResponse(activeThemeFixture()));

    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(result.source).toBe('local');
    expect(result.info).toBeUndefined();
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(calls).toHaveLength(0);
  });

  it('forces the API call under THEME_SOURCE=api and still falls back to local on failure', async () => {
    process.env.THEME_SOURCE = 'api';
    const { impl, calls } = makeFetch(() => {
      throw new Error('connect ECONNREFUSED');
    });

    const result = await resolveActiveThemeBundle({ fetchImpl: impl });

    expect(calls).toHaveLength(1);
    expect(result.source).toBe('local');
    expect(result.bundle?.manifest.id).toBe('com.niceshoply.default');
    expect(warnSpy).toHaveBeenCalled();
  });

  it('resetThemeCacheForTests clears cached and in-flight state', async () => {
    const active = activeThemeFixture();
    const { impl, calls } = makeFetch(() => jsonResponse(active));

    await resolveActiveThemeBundle({ fetchImpl: impl });
    await resolveActiveThemeBundle({ fetchImpl: impl });
    expect(calls).toHaveLength(1);
    resetThemeCacheForTests();
    await resolveActiveThemeBundle({ fetchImpl: impl });
    expect(calls).toHaveLength(2);

    // in-flight 期间 reset 后新请求不复用旧 promise
    resetThemeCacheForTests();
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const slowFetch = vi.fn(async () => {
      await gate;
      return jsonResponse(active);
    });
    const p1 = resolveActiveThemeBundle({ fetchImpl: slowFetch });
    resetThemeCacheForTests();
    const p2 = resolveActiveThemeBundle({ fetchImpl: slowFetch });
    expect(slowFetch).toHaveBeenCalledTimes(2);
    release?.();
    const [r1, r2] = await Promise.all([p1, p2]);
    expect([r1.source, r2.source]).toEqual(['api', 'api']);
  });

  it('rethrows Next dynamic server usage errors instead of swallowing them during static prerender', async () => {
    const dynamicErr = Object.assign(new Error('Dynamic server usage: Route /_not-found'), {
      digest: 'DYNAMIC_SERVER_USAGE',
    });
    const { impl } = makeFetch(() => {
      throw dynamicErr;
    });

    await expect(resolveActiveThemeBundle({ fetchImpl: impl })).rejects.toThrow('Dynamic server usage');
    expect(warnSpy).not.toHaveBeenCalled();
  });

  it('renders a validated remote template differently from the local default theme', () => {
    const local = loadDefaultTheme();
    const active = withHeroHeading(activeThemeFixture(), '远程主题专属标题');
    const remote = mapActiveThemeToBundle(active);
    expect(validateBundle(remote).ok).toBe(true);

    const localPage = renderPage(local, 'index', { fallbackBundle: local, locale: 'zh-CN' });
    const remotePage = renderPage(remote, 'index', { fallbackBundle: local, locale: 'zh-CN' });
    expect(remotePage.source).toBe('active');
    expect(remotePage.degraded).toBe(false);

    const localHero = localPage.page.sections.find((s) => s.type === 'hero-banner');
    const remoteHero = remotePage.page.sections.find((s) => s.type === 'hero-banner');
    expect(localHero?.settings.heading).toBe('欢迎来到 NiceShoply');
    expect(remoteHero?.settings.heading).toBe('远程主题专属标题');
    expect(JSON.stringify(remotePage.page)).not.toBe(JSON.stringify(localPage.page));
  });

  it('buildThemePageProps uses the remote active theme so remote templates override the default theme', async () => {
    const active = withHeroHeading(activeThemeFixture(), '通过页面装配生效的远程标题');
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(active)));
    resetThemeCacheForTests();

    const props = await buildThemePageProps('index', { routePath: '/' });
    const hero = props.page.sections.find((s) => s.type === 'hero-banner');
    expect(hero?.settings.heading).toBe('通过页面装配生效的远程标题');
    expect(props.ctx.data.routePath).toBe('/');
  });
});
