// spec: UC-THEME-002
import { describe, it, expect, beforeEach, vi } from 'vitest';
import { resolveTemplate, minimalFallbackPage } from '@/lib/theme/resolve';
import {
  renderPage,
  resetRenderErrors,
  getRenderErrorCount,
} from '@/lib/theme/render';
import type { ThemeBundle, ThemeManifest, TemplateFile } from '@/lib/theme/types';

const manifest = (version = '1.0.0'): ThemeManifest => ({
  schemaVersion: '1',
  id: 'com.test.theme',
  name: 'Test',
  description: 'test bundle',
  vendor: 'Test',
  version,
  license: 'Apache-2.0',
  compatibility: { themeApi: '1', niceshoply: '>=1.0.0 <2.0.0' },
  locales: ['en'],
  tokens: {
    color: {
      background: '#ffffff', surface: '#f5f5f5', text: '#111111', muted: '#6b7280',
      primary: '#2563eb', onPrimary: '#ffffff', border: '#e5e7eb',
    },
    typography: { fontFamily: 'sans-serif', baseSize: 16, headingScale: 1.25 },
    radius: { small: 4, medium: 8, large: 16 },
    spacing: { unit: 4, sectionGap: 48 },
    layout: { pageWidth: 1200 },
  },
});

function indexTemplate(over: Partial<TemplateFile> = {}): TemplateFile {
  return {
    template: 'index',
    sections: {
      header: { type: 'header', settings: {} },
      hero: { type: 'hero-banner', settings: {} },
      footer: { type: 'footer', settings: {} },
    },
    order: ['header', 'hero', 'footer'],
    ...over,
  } as TemplateFile;
}

function bundle(version = '1.0.0', template: TemplateFile = indexTemplate()): ThemeBundle {
  return {
    manifest: manifest(version),
    settingsSchema: {
      type: 'object',
      additionalProperties: false,
      properties: {
        header_show_search: { type: 'boolean', default: true, labelKey: 'schema.x' },
      },
    },
    settingsData: {},
    templates: { [template.template]: template },
    locales: { en: { schema: { x: 'Show search' } } },
  } as unknown as ThemeBundle;
}

beforeEach(() => resetRenderErrors());

describe('resolveTemplate', () => {
  it('resolves sections and blocks in order with merged defaults', () => {
    const product: TemplateFile = {
      template: 'product',
      sections: {
        header: { type: 'header', settings: {} },
        main: {
          type: 'product-detail',
          settings: { show_sku: false },
          blocks: {
            price: { type: 'product-price', settings: {} },
            buy: { type: 'product-buy-button', settings: { show_quantity: false } },
          },
          blockOrder: ['price', 'buy'],
        },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'main', 'footer'],
    } as unknown as TemplateFile;

    const page = resolveTemplate(bundle('1.0.0', product), 'product');
    expect(page.sections.map((s) => s.key)).toEqual(['header', 'main', 'footer']);
    const main = page.sections[1];
    expect(main.settings.show_sku).toBe(false);
    expect(main.settings.media_layout).toBe('gallery-left');
    expect(main.blocks.map((b) => b.type)).toEqual(['product-price', 'product-buy-button']);
    expect(main.blocks[1].settings.show_quantity).toBe(false);
    expect(main.blocks[0].settings.show_compare_at_price).toBe(true);
  });

  it('merges global settings_data via the component mapping and lets template settings win', () => {
    const b = bundle();
    b.settingsData = { header_show_search: false };
    const tpl = indexTemplate({
      sections: {
        header: { type: 'header', settings: { show_search: true } },
        hero: { type: 'hero-banner', settings: {} },
        footer: { type: 'footer', settings: {} },
      },
    });
    const page = resolveTemplate({ ...b, templates: { index: tpl } }, 'index');
    // 模板显式 settings 优先级最高。
    expect(page.sections[0].settings.show_search).toBe(true);

    const page2 = resolveTemplate(b, 'index');
    expect(page2.sections[0].settings.show_search).toBe(false);
  });

  it('keeps unknown component types in the data tree for the renderer to skip safely', () => {
    const tpl = indexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        mystery: { type: 'future-widget', settings: {} },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'mystery', 'footer'],
    });
    const page = resolveTemplate(bundle('1.0.0', tpl), 'index');
    expect(page.sections[1].type).toBe('future-widget');
  });
});

describe('renderPage fallback', () => {
  it('falls back to the default theme and records errors for a broken template', () => {
    const broken = indexTemplate({ order: ['header', 'missing-section', 'footer'] });
    const active = bundle('2.0.0', broken);
    const fallback = bundle('1.0.0', indexTemplate());
    const onError = vi.fn();

    const result = renderPage(active, 'index', { fallbackBundle: fallback, locale: 'en', onError });

    expect(result.source).toBe('default');
    expect(result.degraded).toBe(true);
    expect(result.page.sections.map((s) => s.type)).toContain('hero-banner');
    expect(result.errors.length).toBeGreaterThan(0);
    expect(onError).toHaveBeenCalled();
    expect(getRenderErrorCount()).toBeGreaterThan(0);
  });

  it('uses the minimal fallback tree when every theme fails', () => {
    const broken = bundle('9.9.9', indexTemplate({ order: ['nope'] }));
    const result = renderPage(broken, 'index', { fallbackBundle: broken });
    expect(result.source).toBe('minimal');
    expect(result.page.sections.map((s) => s.type)).toEqual(['header', 'rich-text', 'footer']);
  });

  it('produces a usable minimal page without any bundle', () => {
    const page = minimalFallbackPage('404');
    expect(page.template).toBe('404');
    expect(page.sections).toHaveLength(3);
  });
});
