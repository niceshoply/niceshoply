// spec: UC-THEME-012
import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { loadThemeDir } from '@/lib/theme/loader';
import { validateBundle, REGISTRY, TEMPLATE_NAMES } from '@/lib/theme/validate';
import { resolveTemplate } from '@/lib/theme/resolve';
import { renderPage } from '@/lib/theme/render';
import type { ResolvedPage, TemplateName, ThemeRuntimeContext } from '@/lib/theme/types';

const FIXTURE_ROOT = path.resolve(
  __dirname,
  '../../tests/parity/fixtures/theme/starter-theme',
);
const THEME_DIR = path.join(FIXTURE_ROOT, 'theme');
const CASES_DIR = path.join(FIXTURE_ROOT, 'cases');
const TEMPLATES = [...TEMPLATE_NAMES] as TemplateName[];

interface ParityData {
  template: TemplateName;
  ctx: ThemeRuntimeContext;
}

function readCase(name: TemplateName): { data: ParityData; expected: ResolvedPage } {
  const dir = path.join(CASES_DIR, name);
  const data = JSON.parse(fs.readFileSync(path.join(dir, 'data.json'), 'utf8')) as ParityData;
  const expected = JSON.parse(fs.readFileSync(path.join(dir, 'expected.json'), 'utf8')) as ResolvedPage;
  return { data, expected };
}

describe('starter theme parity fixtures', () => {
  it('ships deterministic parity cases for all eleven starter templates', () => {
    expect(fs.existsSync(THEME_DIR)).toBe(true);
    const bundle = loadThemeDir(THEME_DIR);
    expect(validateBundle(bundle).ok).toBe(true);

    const caseNames = fs.readdirSync(CASES_DIR, { withFileTypes: true })
      .filter((entry) => entry.isDirectory())
      .map((entry) => entry.name)
      .sort();
    expect(caseNames).toEqual([...TEMPLATES].sort());

    for (const name of TEMPLATES) {
      const { data, expected } = readCase(name);
      expect(data.template, name).toBe(name);
      expect(data.ctx.locale, name).toBe('en');
      expect(data.ctx.data && Object.keys(data.ctx.data).length, name).toBeGreaterThan(0);
      expect(expected.template, name).toBe(name);
      expect(expected.sections.length, name).toBeGreaterThan(0);
      expect(expected.sections.some((s) => s.type === 'header'), name).toBe(true);
      expect(expected.sections.some((s) => s.type === 'footer'), name).toBe(true);
      for (const section of expected.sections) {
        const decl = REGISTRY.components[section.type];
        expect(decl, `${name}:${section.type}`).toBeDefined();
        for (const block of section.blocks) {
          expect(REGISTRY.components[block.type], `${name}:${block.type}`).toBeDefined();
          expect(decl.blocks, `${name}:${section.type}:${block.type}`).toContain(block.type);
        }
      }
    }
  });

  it('resolves every starter theme template to its checked-in expected tree and renders without degradation', () => {
    const bundle = loadThemeDir(THEME_DIR);
    for (const name of TEMPLATES) {
      const { data, expected } = readCase(name);
      const page = resolveTemplate(bundle, data.template, data.ctx);
      expect(page, `starter parity ${name}`).toEqual(expected);

      const rendered = renderPage(bundle, data.template, { locale: data.ctx.locale, ctx: data.ctx });
      expect(rendered.source, name).toBe('active');
      expect(rendered.degraded, name).toBe(false);
      expect(rendered.errors, name).toEqual([]);
      expect(rendered.page, name).toEqual(expected);
    }
  });
});
