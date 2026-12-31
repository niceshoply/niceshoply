// spec: UC-THEME-001
import { describe, it, expect } from 'vitest';
import { loadDefaultTheme } from '@/lib/theme/loader';
import {
  validateBundle,
  validateTemplateOnly,
  validateTemplateFileName,
  validateSvgContent,
} from '@/lib/theme/validate';
import { checkSettingValue } from '@/lib/theme/values';
import type { TemplateFile, ThemeBundle } from '@/lib/theme/types';

function validIndexTemplate(over: Record<string, unknown> = {}): TemplateFile {
  return {
    template: 'index',
    version: '1',
    sections: {
      header: { type: 'header', settings: {} },
      body: { type: 'rich-text', settings: {} },
      footer: { type: 'footer', settings: {} },
    },
    order: ['header', 'body', 'footer'],
    ...over,
  } as unknown as TemplateFile;
}

function defaultBundle(): ThemeBundle {
  return structuredClone(loadDefaultTheme()) as unknown as ThemeBundle;
}

function templateErrors(name: string, tpl: TemplateFile): string[] {
  return validateTemplateOnly(name, tpl).errors;
}

describe('theme validator — templates', () => {
  it('accepts the built-in default theme bundle', () => {
    const result = validateBundle(defaultBundle());
    expect(result.errors).toEqual([]);
    expect(result.ok).toBe(true);
  });

  it('rejects unknown component types', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        body: { type: 'magic-carousel', settings: {} },
        footer: { type: 'footer', settings: {} },
      },
    }));
    expect(errors.join('\n')).toContain('未知组件类型');
  });

  it('rejects undeclared section settings fields', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        body: { type: 'rich-text', settings: { unknownField: 1 } },
        footer: { type: 'footer', settings: {} },
      },
    }));
    expect(errors.join('\n')).toContain('未声明该 settings 字段');
  });

  it('rejects settings values with wrong types', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        body: { type: 'rich-text', settings: { content: 42 } },
        footer: { type: 'footer', settings: {} },
      },
    }));
    expect(errors.join('\n')).toContain('必须是字符串');
  });

  it('rejects templates missing header or footer', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: { body: { type: 'rich-text', settings: {} } },
      order: ['body'],
    }));
    const text = errors.join('\n');
    expect(text).toContain('缺少必需的全局 header');
    expect(text).toContain('缺少必需的全局 footer');
  });

  it('rejects locked checkout and payment templates', () => {
    expect(validateTemplateFileName('checkout')).toContain('锁定');
    expect(validateTemplateFileName('payment')).toContain('锁定');
    const errors = templateErrors('checkout', validIndexTemplate() as unknown as TemplateFile);
    expect(errors.join('\n')).toContain('锁定交易页');
  });

  it('rejects HTML tags inside settings strings', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        body: { type: 'rich-text', settings: { heading: '<script>alert(1)</script>' } },
        footer: { type: 'footer', settings: {} },
      },
    }));
    expect(errors.join('\n')).toContain('HTML 标签');
  });

  it('rejects incomplete blockOrder coverage', () => {
    const tpl = {
      template: 'product',
      sections: {
        header: { type: 'header', settings: {} },
        main: {
          type: 'product-detail',
          settings: {},
          blocks: {
            price: { type: 'product-price', settings: {} },
            buy: { type: 'product-buy-button', settings: {} },
          },
          blockOrder: ['price'],
        },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'main', 'footer'],
    } as unknown as TemplateFile;
    const errors = templateErrors('product', tpl);
    expect(errors.join('\n')).toContain('blockOrder 必须恰好覆盖');
  });

  it('rejects unknown block types', () => {
    const tpl = {
      template: 'product',
      sections: {
        header: { type: 'header', settings: {} },
        main: {
          type: 'product-detail',
          settings: {},
          blocks: { x: { type: 'magic-block', settings: {} } },
          blockOrder: ['x'],
        },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'main', 'footer'],
    } as unknown as TemplateFile;
    const errors = templateErrors('product', tpl);
    expect(errors.join('\n')).toContain('不在 "product-detail" 允许列表');
  });

  it('rejects blockOnly components used as top-level sections', () => {
    const errors = templateErrors('product', {
      template: 'product',
      sections: {
        header: { type: 'header', settings: {} },
        price: { type: 'product-price', settings: {} },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'price', 'footer'],
    } as unknown as TemplateFile);
    expect(errors.join('\n')).toContain('blockOnly 组件');
  });

  it('rejects duplicate and missing order entries', () => {
    const dup = templateErrors('index', validIndexTemplate({
      order: ['header', 'body', 'body', 'footer'],
    }));
    expect(dup.join('\n')).toMatch(/重复 key|恰好覆盖/);

    const missing = templateErrors('index', validIndexTemplate({
      order: ['header', 'body'],
    }));
    expect(missing.join('\n')).toContain('恰好覆盖');
  });

  it('rejects invalid app block ids', () => {
    const errors = templateErrors('index', validIndexTemplate({
      sections: {
        header: { type: 'header', settings: {} },
        app: { type: 'app-block', settings: { appBlockId: 'not a valid id' } },
        footer: { type: 'footer', settings: {} },
      },
      order: ['header', 'app', 'footer'],
    }));
    expect(errors.join('\n')).toMatch(/appBlockId|必填|格式/);
  });
});

describe('theme validator — manifest/locales/settings/tokens', () => {
  it('rejects missing and empty locale strings', () => {
    const missingEn = defaultBundle();
    missingEn.locales = {};
    expect(validateBundle(missingEn).errors.join('\n')).toContain('默认语言文件缺失');

    const emptyValue = defaultBundle();
    emptyValue.locales = { en: { a: { b: '' } } };
    expect(validateBundle(emptyValue).errors.join('\n')).toContain('为空字符串');
  });

  it('rejects disallowed URL protocols', () => {
    const errors = checkSettingValue('link', 'javascript:alert(1)', { kind: 'url' });
    expect(errors.join('\n')).toContain('URL 仅允许');
    expect(checkSettingValue('link', 'https://example.com', { kind: 'url' })).toEqual([]);
    expect(checkSettingValue('link', '/products', { kind: 'url' })).toEqual([]);
  });

  it('rejects unknown token keys and invalid colors', () => {
    const unknownKey = defaultBundle();
    (unknownKey.manifest.tokens!.color as Record<string, unknown>).brand = '#123456';
    expect(validateBundle(unknownKey).errors.join('\n')).toContain('未知 token 键');

    const badColor = defaultBundle();
    badColor.manifest.tokens!.color.primary = 'blue';
    expect(validateBundle(badColor).errors.join('\n')).toContain('#RRGGBB');
  });

  it('rejects unknown settings_data keys', () => {
    const bundle = defaultBundle();
    bundle.settingsData = { notDeclared: true };
    expect(validateBundle(bundle).errors.join('\n')).toContain('未知设置项');
  });

  it('rejects invalid settings_data values', () => {
    const bundle = defaultBundle();
    bundle.settingsData = { header_show_search: 'yes-please' };
    expect(validateBundle(bundle).errors.join('\n')).toContain('必须是 boolean');
  });

  it('validateSvgContent rejects script, foreignObject, handlers and external href', () => {
    const dirty = [
      '<svg><script>alert(1)</script></svg>',
      '<svg><foreignObject><body/></foreignObject></svg>',
      '<svg onload="alert(1)"></svg>',
      '<svg><a href="javascript:alert(1)">x</a></svg>',
      '<svg><image href="http://evil.example/x.png"/></svg>',
    ].join('\n');
    const errors = validateSvgContent('assets/logo.svg', dirty);
    expect(errors.length).toBeGreaterThanOrEqual(4);
  });
});
