// spec: UC-THEME-009
import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { loadThemeDir, loadDefaultTheme } from '@/lib/theme/loader';
import { validateBundle, REGISTRY, TEMPLATE_NAMES, LOCKED_TEMPLATES } from '@/lib/theme/validate';
import { renderPage } from '@/lib/theme/render';
import { decideRoute, isLockedRoute, resolveRouteTemplate } from '@/lib/theme/routes';
import type { TemplateName, ThemeBundle } from '@/lib/theme/types';

const FIXTURE_ROOT = path.resolve(__dirname, '../../tests/parity/fixtures/theme');
const STARTER_THEME_DIR = path.join(FIXTURE_ROOT, 'starter-theme', 'theme');
const TEMPLATES = [...TEMPLATE_NAMES] as TemplateName[];
const LOCKED = [...LOCKED_TEMPLATES] as string[];
const tmpDirs: string[] = [];

function starter(): ThemeBundle {
  return loadThemeDir(STARTER_THEME_DIR);
}

function makeTempDir(prefix: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  tmpDirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of tmpDirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

describe('starter theme coverage matrix and locked page rejection', () => {
  it('validates vendored starter and default themes against registry v1', () => {
    expect(REGISTRY.registryVersion).toBe('1');
    expect(TEMPLATES).toEqual([
      'index', 'product', 'collection', 'search', 'cart', 'page', 'blog', 'article',
      '404', 'order-lookup', 'order-status',
    ]);
    expect(LOCKED).toEqual([
      'checkout', 'payment', 'payment-result', 'payment-callback', 'login', 'register', 'admin',
    ]);
    expect(LOCKED.some((name) => (TEMPLATES as string[]).includes(name))).toBe(false);

    const bundles: Array<[string, ThemeBundle]> = [
      ['starter', starter()],
      ['default', loadDefaultTheme()],
    ];
    for (const [label, bundle] of bundles) {
      const report = validateBundle(bundle);
      expect(report.errors, label).toEqual([]);
      expect(report.ok, label).toBe(true);
      expect(bundle.fileErrors ?? [], label).toEqual([]);
      expect(Object.keys(bundle.templates).sort(), label).toEqual([...TEMPLATES].sort());
      for (const name of TEMPLATES) {
        expect(bundle.templates[name], `${label}:${name}`).toBeDefined();
      }
    }
  });

  it('renders every starter and default template through renderPage without unknown components or missing required props', () => {
    const defaultBundle = loadDefaultTheme();
    const bundles: Array<[string, ThemeBundle]> = [
      ['starter', starter()],
      ['default', defaultBundle],
    ];

    for (const [label, bundle] of bundles) {
      expect(validateBundle(bundle).ok, label).toBe(true);
      for (const name of TEMPLATES) {
        const result = renderPage(bundle, name, { fallbackBundle: defaultBundle, locale: 'en' });
        expect(result.source, `${label}:${name}`).toBe('active');
        expect(result.degraded, `${label}:${name}`).toBe(false);
        expect(result.errors, `${label}:${name}`).toEqual([]);
        expect(result.page.template, `${label}:${name}`).toBe(name);
        expect(result.page.sections.length, `${label}:${name}`).toBeGreaterThan(0);
        expect(result.page.sections.some((s) => s.type === 'header'), `${label}:${name}:header`).toBe(true);
        expect(result.page.sections.some((s) => s.type === 'footer'), `${label}:${name}:footer`).toBe(true);

        for (const section of result.page.sections) {
          const decl = REGISTRY.components[section.type];
          expect(decl, `${label}:${name}:${section.type}`).toBeDefined();
          for (const key of Object.keys(section.settings)) {
            expect(decl.settings, `${label}:${name}:${section.type}.${key}`).toHaveProperty(key);
          }
          for (const [key, setting] of Object.entries(decl.settings)) {
            if (!setting.required) continue;
            const value = section.settings[key];
            expect(value, `${label}:${name}:${section.type}.${key}`).not.toBeUndefined();
            expect(value, `${label}:${name}:${section.type}.${key}`).not.toBeNull();
            expect(value, `${label}:${name}:${section.type}.${key}`).not.toBe('');
          }
          for (const block of section.blocks) {
            const blockDecl = REGISTRY.components[block.type];
            expect(blockDecl, `${label}:${name}:${block.type}`).toBeDefined();
            expect(decl.blocks, `${label}:${name}:${section.type}`).toContain(block.type);
            for (const key of Object.keys(block.settings)) {
              expect(blockDecl.settings, `${label}:${name}:${block.type}.${key}`).toHaveProperty(key);
            }
            for (const [key, setting] of Object.entries(blockDecl.settings)) {
              if (!setting.required) continue;
              const value = block.settings[key];
              expect(value, `${label}:${name}:${block.type}.${key}`).not.toBeUndefined();
              expect(value, `${label}:${name}:${block.type}.${key}`).not.toBe('');
            }
          }
        }
      }
    }
  });

  it('produces a passing template coverage matrix for starter and default themes', () => {
    const defaultBundle = loadDefaultTheme();
    const themes: Array<[string, ThemeBundle]> = [
      ['starter', starter()],
      ['default', defaultBundle],
    ];
    interface Row {
      template: TemplateName;
      theme: string;
      valid: boolean;
      source: string;
      degraded: boolean;
      errors: number;
      sections: number;
      blocks: number;
    }
    const rows: Row[] = [];
    for (const [theme, bundle] of themes) {
      const report = validateBundle(bundle);
      for (const template of TEMPLATES) {
        const rendered = renderPage(bundle, template, { fallbackBundle: defaultBundle, locale: 'en' });
        rows.push({
          template,
          theme,
          valid: report.ok,
          source: rendered.source,
          degraded: rendered.degraded,
          errors: rendered.errors.length,
          sections: rendered.page.sections.length,
          blocks: rendered.page.sections.reduce((sum, s) => sum + s.blocks.length, 0),
        });
      }
    }
    expect(rows).toHaveLength(22);
    expect(rows.every((r) => r.valid && r.source === 'active' && !r.degraded && r.errors === 0 && r.sections > 0)).toBe(true);
    for (const template of TEMPLATES) {
      expect(rows.filter((r) => r.template === template).map((r) => r.theme).sort()).toEqual(['default', 'starter']);
    }
  });

  it('rejects all seven locked page templates in bundles and via the loader', () => {
    for (const name of LOCKED) {
      const bundle = starter();
      (bundle.templates as Record<string, unknown>)[name] = {
        template: name,
        sections: {
          header: { type: 'header', settings: {} },
          body: { type: 'rich-text', settings: {} },
          footer: { type: 'footer', settings: {} },
        },
        order: ['header', 'body', 'footer'],
      };
      const report = validateBundle(bundle);
      expect(report.ok, name).toBe(false);
      expect(report.errors.join('\n'), name).toContain('锁定');
    }

    const tmp = makeTempDir('ns-starter-locked-');
    const themeDir = path.join(tmp, 'theme');
    fs.cpSync(STARTER_THEME_DIR, themeDir, { recursive: true });
    for (const name of LOCKED) {
      fs.writeFileSync(
        path.join(themeDir, 'templates', `${name}.json`),
        JSON.stringify({ template: name, sections: {}, order: [] }),
        'utf8',
      );
    }
    const loaded = loadThemeDir(themeDir);
    const fileErrors = (loaded.fileErrors ?? []).join('\n');
    for (const name of LOCKED) {
      expect(fileErrors, name).toContain(`templates/${name}.json`);
      expect(fileErrors, name).toContain('锁定');
      expect((loaded.templates as Record<string, unknown>)[name], name).toBeUndefined();
    }
    expect(validateBundle(loaded).ok).toBe(false);
  });

  it('never routes locked checkout payment result callback login register and admin paths to theme templates', () => {
    const lockedPaths = [
      '/checkout',
      '/checkout/success',
      '/payment',
      '/payment/result',
      '/payment/callback',
      '/payment-result',
      '/payment-result/abc',
      '/payment-result?x=1',
      '/payment-callback',
      '/payment-callback/nicepay#done',
      '/login',
      '/register',
      '/auth/callback',
      '/admin',
      '/admin/themes',
    ];
    for (const pathname of lockedPaths) {
      expect(isLockedRoute(pathname), pathname).toBe(true);
      expect(resolveRouteTemplate(pathname), pathname).toBeNull();
      const decision = decideRoute(pathname);
      expect(decision.kind, pathname).toBe('locked');
      expect(decision.template, pathname).toBeUndefined();
    }
    expect(decideRoute('/products').kind).toBe('theme');
    expect(decideRoute('/orders/lookup').template).toBe('order-lookup');
  });
});
