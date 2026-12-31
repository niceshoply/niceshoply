// spec: UC-THEME-004
import { describe, it, expect } from 'vitest';
import { tokensToCssVars } from '@/lib/theme/tokens';
import { createTranslator, flattenLocale } from '@/lib/theme/locales';
import { resolveSettings } from '@/lib/theme/settings';
import { parseRichText, isAllowedUrl, validateRichText, containsHtmlTag } from '@/lib/theme/security';
import type { SettingsSchema, TokenSet } from '@/lib/theme/types';

const tokens: TokenSet = {
  color: {
    background: '#ffffff', surface: '#f5f5f5', text: '#111111', muted: '#6b7280',
    primary: '#2563eb', onPrimary: '#ffffff', border: '#e5e7eb',
  },
  typography: { fontFamily: 'system-ui, sans-serif', baseSize: 16, headingScale: 1.25 },
  radius: { small: 4, medium: 8, large: 16 },
  spacing: { unit: 4, sectionGap: 48 },
  layout: { pageWidth: 1200 },
};

describe('tokens / locales / settings / richtext', () => {
  it('maps tokens to aligned --ns CSS variables', () => {
    const vars = tokensToCssVars(tokens);
    expect(vars['--ns-color-primary']).toBe('#2563eb');
    expect(vars['--ns-color-on-primary']).toBe('#ffffff');
    expect(vars['--ns-typography-base-size']).toBe('16px');
    expect(vars['--ns-typography-heading-scale']).toBe('1.25');
    expect(vars['--ns-radius-medium']).toBe('8px');
    expect(vars['--ns-spacing-section-gap']).toBe('48px');
    expect(vars['--ns-layout-page-width']).toBe('1200px');
  });

  it('flattens nested locale dictionaries and falls back to English', () => {
    expect(flattenLocale({ a: { b: 'x' } })).toEqual({ 'a.b': 'x' });
    const t = createTranslator({
      en: { greeting: 'Hello', nested: { key: 'EN' } },
      'zh-CN': { greeting: '你好' },
    }, 'zh-CN');
    expect(t('greeting')).toBe('你好');
    expect(t('nested.key')).toBe('EN');
    expect(t('missing', 'fallback')).toBe('fallback');
  });

  it('merges schema defaults with settings_data and reports unknown keys', () => {
    const schema: SettingsSchema = {
      type: 'object',
      additionalProperties: false,
      properties: {
        show_search: { type: 'boolean' as const, default: true },
        limit: { type: 'range' as const, default: 4, min: 1, max: 12 },
      },
    };
    const ok = resolveSettings(schema, { limit: 8 });
    expect(ok.errors).toEqual([]);
    expect(ok.values).toEqual({ show_search: true, limit: 8 });

    const bad = resolveSettings(schema, { limit: 99, unknown: 1 });
    expect(bad.errors.join('\n')).toContain('不能大于 12');
    expect(bad.errors.join('\n')).toContain('未知设置项');
    // 非法值不覆盖默认。
    expect(bad.values.limit).toBe(4);
  });

  it('restricts richtext to bold, newlines and safe links', () => {
    const nodes = parseRichText('line1\n**strong** [ok](https://example.com)');
    expect(nodes.some((n) => n.type === 'newline')).toBe(true);
    expect(nodes.some((n) => n.type === 'bold')).toBe(true);
    const link = nodes.find((n) => n.type === 'link');
    expect(link?.href).toBe('https://example.com');

    const evil = parseRichText('[x](javascript:alert(1))');
    expect(evil.some((n) => n.type === 'link')).toBe(false);

    expect(isAllowedUrl('/products/1')).toBe(true);
    expect(isAllowedUrl('//evil.example')).toBe(false);
    expect(validateRichText('**ok**')).toBeNull();
    expect(validateRichText('<b>no</b>')).toContain('HTML');
    expect(containsHtmlTag('<img src=x>')).toBe(true);
  });
});
