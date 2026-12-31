// spec: UC-THEME-005
import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { loadThemeDir } from '@/lib/theme/loader';
import { resolveTemplate } from '@/lib/theme/resolve';

const FIXTURE_ROOT = path.resolve(__dirname, '../../tests/parity/fixtures/theme');
const CASES = [
  'index',
  'product',
  'collection',
  'cart-empty',
  'cart-non-empty',
  'order-lookup',
  '404',
];

describe('theme parity fixtures', () => {
  it('ships at least six stable resolveTemplate fixtures', () => {
    expect(fs.existsSync(FIXTURE_ROOT)).toBe(true);
    const dirs = fs.readdirSync(FIXTURE_ROOT, { withFileTypes: true })
      .filter((d) => d.isDirectory())
      .map((d) => d.name);
    expect(dirs.length).toBeGreaterThanOrEqual(6);
  });

  it('resolves all checked-in theme parity fixtures exactly', () => {
    for (const name of CASES) {
      const caseDir = path.join(FIXTURE_ROOT, name);
      const themeDir = path.join(caseDir, 'theme');
      expect(fs.existsSync(themeDir), `fixture ${name}/theme missing`).toBe(true);

      const bundle = loadThemeDir(themeDir);
      const data = JSON.parse(fs.readFileSync(path.join(caseDir, 'data.json'), 'utf8'));
      const expected = JSON.parse(fs.readFileSync(path.join(caseDir, 'expected.json'), 'utf8'));

      const page = resolveTemplate(bundle, data.template, data.ctx);
      expect(page, `fixture ${name} mismatch`).toEqual(expected);
    }
  });
});
