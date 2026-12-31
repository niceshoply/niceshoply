// spec: UC-THEME-001
import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { loadThemeDir } from '@/lib/theme/loader';

const dirs: string[] = [];

function makeTheme(files: Record<string, string | Buffer> = {}): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ns-theme-loader-'));
  dirs.push(dir);
  fs.writeFileSync(path.join(dir, 'theme.json'), JSON.stringify({ schemaVersion: '1' }));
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

describe('theme loader filesystem guards', () => {
  it('rejects forbidden script, style and markup file extensions', () => {
    const dir = makeTheme({
      'evil.js': 'console.log(1)',
      'evil.css': 'body{}',
      'evil.html': '<script></script>',
    });
    const bundle = loadThemeDir(dir);
    const text = (bundle.fileErrors ?? []).join('\n');
    expect(text).toContain('.js');
    expect(text).toContain('.css');
    expect(text).toContain('.html');
  });

  it('rejects hidden files and directories', () => {
    const dir = makeTheme({ '.secret.json': '{}' });
    const bundle = loadThemeDir(dir);
    expect((bundle.fileErrors ?? []).join('\n')).toContain('隐藏文件');
  });

  it('rejects symbolic links when the platform allows creating them', () => {
    const dir = makeTheme({ 'logo.svg': '<svg xmlns="http://www.w3.org/2000/svg"></svg>' });
    let symlinkSupported = true;
    try {
      fs.symlinkSync(path.join(dir, 'logo.svg'), path.join(dir, 'link.svg'));
    } catch {
      symlinkSupported = false; // Windows 无权限时跳过，不伪造断言。
    }
    if (!symlinkSupported) return;
    const bundle = loadThemeDir(dir);
    expect((bundle.fileErrors ?? []).join('\n')).toContain('符号链接');
  });

  it('rejects unsanitized SVG assets', () => {
    const dir = makeTheme({
      'assets/x.svg': '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>',
    });
    const bundle = loadThemeDir(dir);
    expect((bundle.fileErrors ?? []).join('\n')).toContain('<script>');
  });

  it('rejects oversized raster images', () => {
    const dir = makeTheme({ 'assets/big.png': Buffer.alloc(2 * 1024 * 1024 + 10, 0) });
    const bundle = loadThemeDir(dir);
    expect((bundle.fileErrors ?? []).join('\n')).toContain('图片超过 2MB');
  });

  it('loads a minimal clean theme directory without file errors', () => {
    const dir = makeTheme({
      'config/settings_schema.json': JSON.stringify({ type: 'object', additionalProperties: false, properties: {} }),
      'locales/en.default.json': '{}',
      'templates/index.json': JSON.stringify({
        template: 'index',
        sections: {
          header: { type: 'header', settings: {} },
          body: { type: 'rich-text', settings: {} },
          footer: { type: 'footer', settings: {} },
        },
        order: ['header', 'body', 'footer'],
      }),
    });
    const bundle = loadThemeDir(dir);
    expect(bundle.fileErrors).toEqual([]);
    expect(bundle.templates.index?.template).toBe('index');
  });
});
