// spec: UC-THEME-008
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import {
  ALLOWED_ASSET_CONTENT_TYPES,
  handleThemeAssetRequest,
  parseThemeAssetPathname,
  resolveThemeAsset,
} from '@/lib/theme/assets';
import { defaultThemeDir } from '@/lib/theme/loader';

const dirs: string[] = [];

function makeThemeDir(files: Record<string, string | Buffer> = {}): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ns-theme-assets-'));
  dirs.push(dir);
  for (const [rel, content] of Object.entries(files)) {
    const target = path.join(dir, rel);
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.writeFileSync(target, content);
  }
  return dir;
}

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

describe('theme asset pathname parsing', () => {
  it('parseThemeAssetPathname accepts safe asset paths and strips query/hash', () => {
    expect(parseThemeAssetPathname('/theme-assets/logo.svg')).toEqual({
      ok: true,
      status: 200,
      segments: ['logo.svg'],
    });
    expect(parseThemeAssetPathname('/theme-assets/icons/logo-2x.png?v=1#frag')).toEqual({
      ok: true,
      status: 200,
      segments: ['icons', 'logo-2x.png'],
    });
    expect(Object.keys(ALLOWED_ASSET_CONTENT_TYPES).sort()).toEqual(
      ['.avif', '.jpeg', '.jpg', '.png', '.svg', '.webp', '.woff2'].sort(),
    );
  });

  it('parseThemeAssetPathname rejects traversal, encoded variants, hidden and absolute paths with 400', () => {
    const bad = [
      '/theme-assets/../theme.json',
      '/theme-assets/%2e%2e/theme.json',
      '/theme-assets/sub/../../logo.svg',
      '/theme-assets/..%2ftheme.json',
      '/theme-assets/logo.svg%00',
      '/theme-assets/.hidden.svg',
      '/theme-assets/icons/.secret.svg',
      '/theme-assets//logo.svg',
      '/theme-assets//etc/passwd',
      '/theme-assets/icons\\..\\logo.svg',
      '/theme-assets/logo..svg',
      '/theme-assets/UPPER/logo.svg',
      '/theme-assets/Logo.svg',
      '/theme-assets/dir/',
      `/theme-assets/${Array.from({ length: 11 }, (_, i) => `d${i}`).join('/')}/logo.svg`,
      `/theme-assets/${'a'.repeat(601)}.svg`,
      '/theme-assets/logo.svg\u0000',
    ];
    for (const p of bad) {
      const result = parseThemeAssetPathname(p);
      expect(result.ok, p).toBe(false);
      expect(result.status, p).toBe(400);
    }
  });

  it('parseThemeAssetPathname returns 404 outside prefix, for empty paths and non-whitelisted types', () => {
    for (const p of [
      '/theme-assets',
      '/theme-assets/',
      '/other/logo.svg',
      '/theme-assets/theme.json',
      '/theme-assets/logo.css',
      '/theme-assets/logo.js',
      '/theme-assets/logo.html',
    ]) {
      const result = parseThemeAssetPathname(p);
      expect(result.ok, p).toBe(false);
      expect(result.status, p).toBe(404);
    }
  });
});

describe('theme asset filesystem resolution', () => {
  it('resolveThemeAsset serves the default theme logo with sha256 etag and metadata', () => {
    const dir = defaultThemeDir();
    const logoPath = path.join(dir, 'assets', 'logo.svg');
    const bytes = fs.readFileSync(logoPath);
    const result = resolveThemeAsset(dir, ['logo.svg']);
    expect(result.status).toBe(200);
    expect(result.contentType).toBe('image/svg+xml; charset=utf-8');
    expect(result.contentLength).toBe(bytes.byteLength);
    expect(result.body?.byteLength).toBe(bytes.byteLength);
    expect(result.cacheControl).toBe('public, max-age=3600, stale-while-revalidate=86400');
    expect(result.etag).toBe(`"${crypto.createHash('sha256').update(bytes).digest('hex')}"`);
  });

  it('resolveThemeAsset serves nested files from assets only and rejects invalid or missing paths', () => {
    const dir = makeThemeDir({
      'assets/logo.svg': '<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>',
      'assets/icons/mark.png': Buffer.from([0x89, 0x50, 0x4e, 0x47, 1, 2, 3]),
      'assets/not-a-dir': 'plain file',
      'theme.json': '{"id":"x"}',
    });
    const nested = resolveThemeAsset(dir, ['icons', 'mark.png']);
    expect(nested.status).toBe(200);
    expect(nested.contentType).toBe('image/png');
    expect(nested.body).toEqual(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 1, 2, 3]));

    expect(resolveThemeAsset(dir, ['missing.svg']).status).toBe(404);
    expect(resolveThemeAsset(dir, ['theme.json']).status).toBe(404);
    expect(resolveThemeAsset(dir, ['..', 'theme.json']).status).toBe(400);
    expect(resolveThemeAsset(dir, ['../theme.json']).status).toBe(400);
    expect(resolveThemeAsset(dir, ['icons']).status).toBe(400);
    expect(resolveThemeAsset(dir, ['not-a-dir', 'extra.svg']).status).toBe(404);
    expect(resolveThemeAsset(path.join(dir, 'not-a-theme'), ['logo.svg']).status).toBe(404);
  });

  it('resolveThemeAsset rejects directories disguised as assets and symbolic link escapes', () => {
    const dir = makeThemeDir({
      'assets/logo.svg': '<svg xmlns="http://www.w3.org/2000/svg"></svg>',
      'assets/dir.svg/placeholder.txt': 'x',
      'secret.svg': '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>',
    });
    expect(resolveThemeAsset(dir, ['dir.svg']).status).toBe(404);

    let symlinkSupported = true;
    try {
      fs.symlinkSync(path.join(dir, 'secret.svg'), path.join(dir, 'assets', 'escape.svg'));
    } catch {
      symlinkSupported = false; // Windows 无权限时跳过，不伪造断言。
    }
    if (symlinkSupported) {
      expect(resolveThemeAsset(dir, ['escape.svg']).status).toBe(404);
    }

    let dirSymlinkSupported = true;
    const linkedTheme = makeThemeDir({ 'assets/logo.svg': '<svg xmlns="http://www.w3.org/2000/svg"></svg>' });
    try {
      fs.symlinkSync(path.join(dir, 'assets'), path.join(linkedTheme, 'assets-link'), 'dir');
    } catch {
      dirSymlinkSupported = false;
    }
    if (dirSymlinkSupported) {
      expect(resolveThemeAsset(linkedTheme, ['logo.svg']).status).toBe(200);
      fs.rmSync(path.join(linkedTheme, 'assets'), { recursive: true, force: true });
      fs.symlinkSync(path.join(dir, 'assets'), path.join(linkedTheme, 'assets'), 'dir');
      expect(resolveThemeAsset(linkedTheme, ['logo.svg']).status).toBe(404);
    }
  });
});

describe('theme asset route handler responses', () => {
  it('handleThemeAssetRequest returns 200 with content type, cache and security headers', async () => {
    const dir = defaultThemeDir();
    const expected = fs.readFileSync(path.join(dir, 'assets', 'logo.svg'));
    const res = handleThemeAssetRequest(new Request('http://localhost/theme-assets/logo.svg'), ['logo.svg'], dir);
    expect(res.status).toBe(200);
    expect(res.headers.get('content-type')).toBe('image/svg+xml; charset=utf-8');
    expect(res.headers.get('content-length')).toBe(String(expected.byteLength));
    expect(res.headers.get('cache-control')).toBe('public, max-age=3600, stale-while-revalidate=86400');
    expect(res.headers.get('etag')).toBe(`"${crypto.createHash('sha256').update(expected).digest('hex')}"`);
    expect(res.headers.get('x-content-type-options')).toBe('nosniff');
    expect(res.headers.get('content-security-policy')).toBe("default-src 'none'; sandbox");
    const body = Buffer.from(await res.arrayBuffer());
    expect(body.equals(expected)).toBe(true);
  });

  it('handleThemeAssetRequest supports If-None-Match 304 and rejects mismatched raw segments', () => {
    const dir = defaultThemeDir();
    const first = handleThemeAssetRequest(new Request('http://localhost/theme-assets/logo.svg'), ['logo.svg'], dir);
    const etag = first.headers.get('etag');
    expect(etag).toBeTruthy();
    const cached = handleThemeAssetRequest(
      new Request('http://localhost/theme-assets/logo.svg', { headers: { 'If-None-Match': etag as string } }),
      ['logo.svg'],
      dir,
    );
    expect(cached.status).toBe(304);
    expect(cached.headers.get('etag')).toBe(etag);
    expect(cached.headers.get('cache-control')).toBe('public, max-age=3600, stale-while-revalidate=86400');

    const mismatch = handleThemeAssetRequest(new Request('http://localhost/theme-assets/logo.svg'), ['other.svg'], dir);
    expect(mismatch.status).toBe(400);
    expect(mismatch.headers.get('cache-control')).toBe('no-store');

    const lengthMismatch = handleThemeAssetRequest(
      new Request('http://localhost/theme-assets/logo.svg'),
      ['icons', 'logo.svg'],
      dir,
    );
    expect(lengthMismatch.status).toBe(400);
  });

  it('handleThemeAssetRequest blocks traversal, encoded variants, missing files and directories', () => {
    const dir = defaultThemeDir();
    const cases: Array<[string, number[]]> = [
      ['/theme-assets/%6cogo.svg', [400]],
      ['/theme-assets/%2e%2e/theme.json', [400, 404]],
      ['/theme-assets/..%2ftheme.json', [400, 404]],
      ['/theme-assets//logo.svg', [400, 404]],
      ['/theme-assets/', [404]],
      ['/theme-assets', [404]],
      ['/theme-assets/missing.svg', [404]],
      ['/theme-assets/theme.json', [404]],
    ];
    for (const [pathname, statuses] of cases) {
      const res = handleThemeAssetRequest(new Request(`http://localhost${pathname}`), undefined, dir);
      expect(statuses, pathname).toContain(res.status);
      expect(res.headers.get('content-type'), pathname).toContain('text/plain');
      expect(res.headers.get('cache-control'), pathname).toBe('no-store');
    }
  });
});

describe('default theme header logo configuration', () => {
  it('default theme settings point header_logo at a servable /theme-assets URL', () => {
    const dir = defaultThemeDir();
    const settings = JSON.parse(
      fs.readFileSync(path.join(dir, 'config', 'settings_data.json'), 'utf8'),
    ) as Record<string, unknown>;
    const logo = settings.header_logo;
    expect(logo).toBe('/theme-assets/logo.svg');
    const parsed = parseThemeAssetPathname(logo as string);
    expect(parsed.ok).toBe(true);
    expect(parsed.segments).toEqual(['logo.svg']);
    expect(resolveThemeAsset(dir, parsed.segments).status).toBe(200);
  });
});
