// spec: UC-THEME-010
import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { loadThemeDir } from '@/lib/theme/loader';
import { validateBundle, validateSvgContent } from '@/lib/theme/validate';
import type { TemplateSection, ThemeBundle } from '@/lib/theme/types';

const STARTER_THEME_DIR = path.resolve(
  __dirname,
  '../../tests/parity/fixtures/theme/starter-theme/theme',
);
const tmpDirs: string[] = [];

function starter(): ThemeBundle {
  return loadThemeDir(STARTER_THEME_DIR);
}

function rejected(bundle: ThemeBundle): string {
  const report = validateBundle(bundle);
  expect(report.ok).toBe(false);
  return report.errors.join('\n');
}

function withHeroHeading(value: unknown): ThemeBundle {
  const bundle = starter();
  bundle.templates.index!.sections.hero.settings = {
    ...bundle.templates.index!.sections.hero.settings,
    heading: value,
  };
  return bundle;
}

afterEach(() => {
  for (const dir of tmpDirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

describe('illegal theme rejection and security boundaries', () => {
  it('rejects script event handler style iframe and svg payloads in template strings and locales', () => {
    const payloads: Array<[string, string]> = [
      ['script', '<script>alert(1)</script>'],
      ['event handler', '<img src=x onerror=alert(1)>'],
      ['inline style', '<div style="position:fixed" onclick="alert(1)">x</div>'],
      ['style tag', '<style>body{display:none}</style>'],
      ['iframe', '<iframe src="https://evil.example"></iframe>'],
      ['svg onload', '<svg onload=alert(1)></svg>'],
    ];
    for (const [label, payload] of payloads) {
      const text = rejected(withHeroHeading(payload));
      expect(text, label).toContain('HTML');
    }

    const localeBundle = starter();
    localeBundle.locales.en = { ...localeBundle.locales.en, injected: '<script>alert(1)</script>' };
    expect(rejected(localeBundle)).toContain('HTML');

    const svgPayloads = [
      '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>',
      '<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>',
      '<svg xmlns="http://www.w3.org/2000/svg"><iframe src="https://evil.example"/></svg>',
      '<svg xmlns="http://www.w3.org/2000/svg"><style>@import url(https://evil.example/x.css);</style></svg>',
      '<svg xmlns="http://www.w3.org/2000/svg"><a href="//evil.example">x</a></svg>',
    ];
    for (const svg of svgPayloads) {
      expect(validateSvgContent('assets/evil.svg', svg).length, svg).toBeGreaterThan(0);
    }
  });

  it('rejects javascript and data text html URLs in links and settings', () => {
    const badLinks = [
      'javascript:alert(1)',
      'data:text/html;base64,PHNjcmlwdD4=',
      'http://evil.example/x',
      '//evil.example/x',
    ];
    for (const bad of badLinks) {
      const bundle = starter();
      bundle.templates.index!.sections.hero!.settings!.button_link = bad;
      expect(rejected(bundle), bad).toContain('URL 仅允许');
    }

    const badRichtext = [
      'Read [click](javascript:alert(1))',
      'Read [data](data:text/html;base64,PHNjcmlwdD4=)',
    ];
    for (const content of badRichtext) {
      const bundle = starter();
      bundle.templates.index!.sections.story.settings = {
        ...bundle.templates.index!.sections.story.settings,
        content,
      };
      expect(rejected(bundle), content).toContain('链接协议不被允许');
    }
  });

  it('rejects unknown components unknown template versions and registry themeApi mismatches', () => {
    const unknownComponent = starter();
    unknownComponent.templates.index!.sections.hero = {
      type: 'magic-carousel',
      settings: {},
    } as unknown as TemplateSection;
    expect(rejected(unknownComponent)).toContain('未知组件类型');

    const unknownBlock = starter();
    unknownBlock.templates.product!.sections.main.blocks!.variants.type = 'magic-block';
    expect(rejected(unknownBlock)).toContain('不在 "product-detail" 允许列表');

    const unknownTemplate = starter();
    (unknownTemplate.templates as Record<string, unknown>).landing = {
      template: 'landing',
      sections: { header: { type: 'header', settings: {} }, footer: { type: 'footer', settings: {} } },
      order: ['header', 'footer'],
    };
    expect(rejected(unknownTemplate)).toContain('v1 白名单');

    const badVersion = starter();
    badVersion.templates.index!.version = 'v2';
    expect(rejected(badVersion)).toContain('version 必须是正整数字符串');

    const badApi = starter();
    badApi.manifest.compatibility.themeApi = '2' as '1';
    expect(rejected(badApi)).toContain('themeApi 必须为 "1"');

    const badSchema = starter();
    badSchema.manifest.schemaVersion = '2' as '1';
    expect(rejected(badSchema)).toContain('schemaVersion');

    const badPreview = starter();
    badPreview.manifest.preview = { image: '../evil.png' };
    expect(rejected(badPreview)).toContain('preview.image 非法');
  });

  it('rejects undeclared settings missing required settings and invalid settings defaults', () => {
    const undeclared = starter();
    undeclared.templates.index!.sections.hero!.settings!.extra_field = 'x';
    expect(rejected(undeclared)).toContain('未声明该 settings 字段');

    const missingRequired = starter();
    missingRequired.templates.index!.sections.app = { type: 'app-block', settings: {} };
    missingRequired.templates.index!.order.push('app');
    expect(rejected(missingRequired)).toMatch(/必填/);

    const unknownData = starter();
    unknownData.settingsData = { ...unknownData.settingsData, not_declared: true };
    expect(rejected(unknownData)).toContain('未知设置项');

    const badDefault = starter();
    badDefault.settingsSchema.properties.brand_name.default = 42;
    expect(rejected(badDefault)).toContain('必须是字符串');

    const badDataValue = starter();
    badDataValue.settingsData = { ...badDataValue.settingsData, show_announcement: 'yes' };
    expect(rejected(badDataValue)).toContain('必须是 boolean');
  });

  it('rejects template JSON over depth length and component count limits', () => {
    let deep: unknown = 'x';
    for (let i = 0; i < 60; i++) deep = { nested: deep };
    expect(rejected(withHeroHeading(deep))).toContain('必须是字符串');

    expect(rejected(withHeroHeading('x'.repeat(201)))).toContain('长度不能超过 200');

    const tooManySections = starter();
    for (let i = 0; i < 30; i++) {
      tooManySections.templates.index!.sections[`extra_${i}`] = { type: 'rich-text', settings: {} };
      tooManySections.templates.index!.order.push(`extra_${i}`);
    }
    expect(rejected(tooManySections)).toContain('section 不得超过 30');

    const tooManyBlocks = starter();
    const main = tooManyBlocks.templates.product!.sections.main;
    for (let i = 0; i < 30; i++) {
      main.blocks![`extra_${i}`] = { type: 'product-share', settings: {} };
      main.blockOrder!.push(`extra_${i}`);
    }
    expect(rejected(tooManyBlocks)).toContain('block 不得超过 30');
  });

  it('rejects path traversal symlinks hidden and forbidden files plus unsafe svg in the loader', () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'ns-theme-security-'));
    tmpDirs.push(tmp);
    const themeDir = path.join(tmp, 'theme');
    fs.cpSync(STARTER_THEME_DIR, themeDir, { recursive: true });

    fs.writeFileSync(path.join(themeDir, 'assets', 'evil.js'), 'alert(1)');
    fs.writeFileSync(
      path.join(themeDir, 'assets', 'evil.svg'),
      '<svg xmlns="http://www.w3.org/2000/svg"><iframe src="https://evil.example"/><style>@import url(https://evil.example/x.css);</style></svg>',
    );
    fs.writeFileSync(path.join(themeDir, '.hidden.json'), '{}');
    fs.writeFileSync(path.join(themeDir, 'evil..json'), '{}');
    fs.symlinkSync(
      path.join(themeDir, 'assets'),
      path.join(themeDir, 'assets-link'),
      process.platform === 'win32' ? 'junction' : 'dir',
    );

    const loaded = loadThemeDir(themeDir);
    const errors = (loaded.fileErrors ?? []).join('\n');
    expect(errors).toContain('禁止的文件类型 .js');
    expect(errors).toContain('不允许隐藏文件');
    expect(errors).toContain('路径穿越');
    expect(errors).toContain('不允许符号链接');
    expect(errors).toMatch(/SVG 不允许/);
    expect(validateBundle(loaded).ok).toBe(false);
  });
});
