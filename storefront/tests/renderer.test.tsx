// spec: UC-THEME-002, UC-THEME-004
import { describe, it, expect, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import type { ResolvedPage } from '@/lib/theme/types';

function page(sections: ResolvedPage['sections']): ResolvedPage {
  return { template: 'index', sections };
}

describe('ThemeRenderer', () => {
  it('renders theme text as escaped React nodes and skips unknown components', () => {
    const onError = vi.fn();
    const tree = page([
      {
        key: 'intro',
        type: 'rich-text',
        settings: { heading: 'Hello', content: '**bold** and [safe](https://example.com)', align: 'left' },
        blocks: [],
      },
      { key: 'future', type: 'future-widget', settings: {}, blocks: [] },
    ]);

    const html = renderToStaticMarkup(
      <ThemeRenderer page={tree} locale="en" onError={onError} />,
    );

    expect(html).toContain('Hello');
    expect(html).toContain('<strong>bold</strong>');
    expect(html).toContain('href="https://example.com"');
    expect(onError).toHaveBeenCalled();
  });

  it('never emits raw HTML tags from theme settings strings', () => {
    const tree = page([
      {
        key: 'x',
        type: 'rich-text',
        settings: { heading: '<script>alert(1)</script>', content: '', align: 'left' },
        blocks: [],
      },
    ]);
    const html = renderToStaticMarkup(<ThemeRenderer page={tree} locale="en" />);
    expect(html).not.toContain('<script>alert(1)</script>');
    expect(html).toContain('&lt;script&gt;');
  });

  it('renders app-block as empty when the app is not installed or granted', () => {
    const tree = page([
      {
        key: 'ext',
        type: 'app-block',
        settings: { appBlockId: 'acme.demo:badge-1' },
        blocks: [],
      },
    ]);
    const html = renderToStaticMarkup(
      <ThemeRenderer page={tree} locale="en" ctx={{ data: { installedThemeApps: {} } }} />,
    );
    expect(html).not.toContain('<iframe');
  });

  it('injects --ns-* CSS variables on the theme root', () => {
    const tree = page([
      { key: 'intro', type: 'rich-text', settings: { heading: 'X', content: '', align: 'left' }, blocks: [] },
    ]);
    const html = renderToStaticMarkup(
      <ThemeRenderer
        page={tree}
        locale="en"
        tokens={{
          color: {
            background: '#ffffff', surface: '#f5f5f5', text: '#111111', muted: '#6b7280',
            primary: '#2563eb', onPrimary: '#ffffff', border: '#e5e7eb',
          },
          typography: { fontFamily: 'sans-serif', baseSize: 16, headingScale: 1.25 },
          radius: { small: 4, medium: 8, large: 16 },
          spacing: { unit: 4, sectionGap: 48 },
          layout: { pageWidth: 1200 },
        }}
      />,
    );
    expect(html).toContain('--ns-color-primary:#2563eb');
    expect(html).toContain('--ns-layout-page-width:1200px');
    expect(html).toContain('theme-root');
  });
});
