// spec: UC-THEME-011
import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {
  activateTheme,
  previewTheme,
  getPreview,
  getActiveState,
  getActiveContentDir,
  rollbackTheme,
  computeBundleChecksum,
  ThemeStateError,
} from '@/lib/theme/state';
import { loadThemeDir } from '@/lib/theme/loader';
import { validateBundle } from '@/lib/theme/validate';
import type { ThemeBundle } from '@/lib/theme/types';

const STARTER_THEME_DIR = path.resolve(
  __dirname,
  '../../tests/parity/fixtures/theme/starter-theme/theme',
);
const STATE_ID = 'com.niceshoply.starter';
const tmpDirs: string[] = [];

function stateDir(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ns-theme-lifecycle-'));
  tmpDirs.push(dir);
  return dir;
}

/** 由 starter theme 派生的完整 v1 版本（虚拟文件树按结构字段计算 checksum 与落盘）。 */
function starterVersion(version: string, footerText: string): ThemeBundle {
  const bundle = loadThemeDir(STARTER_THEME_DIR);
  bundle.manifest = { ...bundle.manifest, version };
  bundle.settingsData = { ...bundle.settingsData, footer_text: footerText };
  delete bundle.files;
  delete bundle.dir;
  return bundle;
}

function invalidStarter(version: string): ThemeBundle {
  const bundle = starterVersion(version, 'invalid');
  bundle.templates.index!.sections.hero!.settings!.heading = '<script>alert(1)</script>';
  return bundle;
}

function readJsonFile<T>(file: string): T {
  return JSON.parse(fs.readFileSync(file, 'utf8')) as T;
}

function contentRoot(dir: string): string {
  return path.join(dir, 'content', STATE_ID);
}

afterEach(() => {
  for (const dir of tmpDirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

describe('starter theme preview / activate / rollback lifecycle', () => {
  it('rejects invalid bundles on preview and activate without mutating active state', () => {
    const dir = stateDir();
    activateTheme(starterVersion('1.0.0', 'v1'), dir);
    const beforeActive = getActiveState(dir);
    expect(beforeActive?.version).toBe('1.0.0');

    const invalid = invalidStarter('1.1.0');
    expect(validateBundle(invalid).ok).toBe(false);
    expect(() => previewTheme(invalid, dir)).toThrow(ThemeStateError);
    expect(() => previewTheme(invalid, dir)).toThrow(/校验失败/);
    expect(getPreview(dir)).toBeNull();
    expect(() => activateTheme(invalid, dir)).toThrow(ThemeStateError);
    expect(() => activateTheme(invalid, dir)).toThrow(/校验失败/);

    const locked = starterVersion('1.2.0', 'locked');
    (locked.templates as Record<string, unknown>).checkout = {
      template: 'checkout',
      sections: { header: { type: 'header', settings: {} }, footer: { type: 'footer', settings: {} } },
      order: ['header', 'footer'],
    };
    expect(() => previewTheme(locked, dir)).toThrow(/校验失败.*锁定/);
    expect(() => activateTheme(locked, dir)).toThrow(/校验失败.*锁定/);

    const fileErr = starterVersion('1.3.0', 'file-errors');
    fileErr.fileErrors = ['assets/evil.js: 禁止的文件类型 .js'];
    expect(() => activateTheme(fileErr, dir)).toThrow(/校验失败/);

    expect(getActiveState(dir)).toEqual(beforeActive);
    expect(fs.existsSync(path.join(contentRoot(dir), '1.1.0'))).toBe(false);
    expect(fs.existsSync(path.join(contentRoot(dir), '1.2.0'))).toBe(false);
    const versions = readJsonFile<Record<string, unknown>>(path.join(dir, 'versions.json'));
    expect(Object.keys(versions)).toEqual([`${STATE_ID}@1.0.0`]);
  });

  it('previews a starter version without changing active or previous snapshots and replaces the single preview slot', () => {
    const dir = stateDir();
    const v1 = starterVersion('1.0.0', 'v1');
    const v2 = starterVersion('2.0.0', 'v2');
    activateTheme(v1, dir, { ...v1.settingsData, footer_text: 'snap-v1' });
    activateTheme(v2, dir, { ...v2.settingsData, footer_text: 'snap-v2' });
    const activeBefore = getActiveState(dir);
    const previousBefore = readJsonFile<Record<string, unknown>>(path.join(dir, 'previous.json'));

    const v3 = starterVersion('3.0.0', 'preview-v3');
    const pointer = previewTheme(v3, dir);
    expect(pointer.version).toBe('3.0.0');
    expect(pointer.checksum).toBe(computeBundleChecksum(v3));
    expect(getPreview(dir)?.version).toBe('3.0.0');
    expect(getActiveState(dir)).toEqual(activeBefore);
    expect(readJsonFile<Record<string, unknown>>(path.join(dir, 'previous.json'))).toEqual(previousBefore);
    expect(fs.existsSync(path.join(contentRoot(dir), '3.0.0'))).toBe(false);
    const previewData = readJsonFile<Record<string, unknown>>(
      path.join(dir, 'preview-content', 'config', 'settings_data.json'),
    );
    expect(previewData.footer_text).toBe('preview-v3');

    const v4 = starterVersion('4.0.0', 'preview-v4');
    previewTheme(v4, dir);
    expect(getPreview(dir)?.version).toBe('4.0.0');
    const previewManifest = readJsonFile<{ version: string }>(
      path.join(dir, 'preview-content', 'theme.json'),
    );
    expect(previewManifest.version).toBe('4.0.0');
    expect(fs.existsSync(path.join(contentRoot(dir), '4.0.0'))).toBe(false);
    expect(fs.readdirSync(path.join(dir, 'preview-content'))).toContain('templates');
    expect(getActiveState(dir)).toEqual(activeBefore);
  });

  it('rejects checksum mismatches when a version directory is tampered on disk', () => {
    const activateTamperDir = stateDir();
    const v1 = starterVersion('1.0.0', 'v1');
    activateTheme(v1, activateTamperDir);
    const themeJson = path.join(contentRoot(activateTamperDir), '1.0.0', 'theme.json');
    fs.appendFileSync(themeJson, '\n// tampered\n', 'utf8');
    expect(() => activateTheme(v1, activateTamperDir)).toThrow(ThemeStateError);
    expect(() => activateTheme(v1, activateTamperDir)).toThrow(/checksum|不可变/);
    expect(() => getActiveState(activateTamperDir)).toThrow(/checksum|篡改/);
    expect(readJsonFile<{ version: string }>(path.join(activateTamperDir, 'active.json')).version).toBe('1.0.0');

    const rollbackTamperDir = stateDir();
    activateTheme(starterVersion('1.0.0', 'v1'), rollbackTamperDir);
    activateTheme(starterVersion('2.0.0', 'v2'), rollbackTamperDir);
    const oldIndex = path.join(contentRoot(rollbackTamperDir), '1.0.0', 'templates', 'index.json');
    fs.appendFileSync(oldIndex, '\n', 'utf8');
    expect(() => rollbackTheme(rollbackTamperDir)).toThrow(/checksum/);
    expect(getActiveState(rollbackTamperDir)?.version).toBe('2.0.0');
  });

  it('rolls back and redoes with settings_data snapshots across consecutive rollbacks', () => {
    const dir = stateDir();
    const v1 = starterVersion('1.0.0', 'v1');
    const v2 = starterVersion('2.0.0', 'v2');
    activateTheme(v1, dir, { ...v1.settingsData, footer_text: 'snap-v1' });
    activateTheme(v2, dir, { ...v2.settingsData, footer_text: 'snap-v2' });

    const first = rollbackTheme(dir);
    expect(first.version).toBe('1.0.0');
    expect(first.settingsData?.footer_text).toBe('snap-v1');
    expect(getActiveState(dir)?.settingsData?.footer_text).toBe('snap-v1');
    const previousAfterFirst = readJsonFile<{ version: string; settingsData?: Record<string, unknown> }>(
      path.join(dir, 'previous.json'),
    );
    expect(previousAfterFirst.version).toBe('2.0.0');
    expect(previousAfterFirst.settingsData?.footer_text).toBe('snap-v2');

    const second = rollbackTheme(dir);
    expect(second.version).toBe('2.0.0');
    expect(second.settingsData?.footer_text).toBe('snap-v2');
    expect(getActiveState(dir)?.version).toBe('2.0.0');
    expect(getActiveContentDir(dir)).toBe(path.join(contentRoot(dir), '2.0.0'));

    const activeDir = getActiveContentDir(dir);
    expect(activeDir).not.toBeNull();
    const reloaded = loadThemeDir(activeDir!);
    expect(validateBundle(reloaded).ok).toBe(true);
  });

  it('keeps version history and content directories bounded by distinct versions', () => {
    const dir = stateDir();
    const v1 = starterVersion('1.0.0', 'v1');
    const v2 = starterVersion('2.0.0', 'v2');
    previewTheme(v2, dir);
    previewTheme(v1, dir);
    expect(fs.existsSync(path.join(dir, 'versions.json'))).toBe(false);

    activateTheme(v1, dir);
    activateTheme(v2, dir);
    rollbackTheme(dir);
    activateTheme(v2, dir);
    activateTheme(v1, dir);

    const versions = readJsonFile<Record<string, { checksum: string }>>(path.join(dir, 'versions.json'));
    expect(Object.keys(versions).sort()).toEqual([`${STATE_ID}@1.0.0`, `${STATE_ID}@2.0.0`]);
    expect(versions[`${STATE_ID}@1.0.0`].checksum).toBe(computeBundleChecksum(v1));
    expect(versions[`${STATE_ID}@2.0.0`].checksum).toBe(computeBundleChecksum(v2));
    expect(fs.readdirSync(contentRoot(dir)).sort()).toEqual(['1.0.0', '2.0.0']);
    expect(fs.existsSync(path.join(dir, 'preview-content'))).toBe(true);
    expect(fs.readdirSync(path.join(dir, 'preview-content')).filter((name) => /^\d+\.\d+\.\d+$/.test(name))).toEqual([]);
  });

  it('rejects unsafe bundle file paths and preserves active state', () => {
    const dir = stateDir();
    activateTheme(starterVersion('1.0.0', 'v1'), dir);
    const activeBefore = getActiveState(dir);
    const unsafePaths = [
      '../escape.txt',
      '..\\escape.txt',
      '/escape.txt',
      'C:\\escape.txt',
      'nested/../../escape.txt',
    ];
    for (const badRel of unsafePaths) {
      const bundle = starterVersion('9.0.0', 'evil');
      bundle.files = { [badRel]: 'x' };
      expect(() => activateTheme(bundle, dir), badRel).toThrow(ThemeStateError);
      expect(() => previewTheme(bundle, dir), badRel).toThrow(ThemeStateError);
    }
    expect(getActiveState(dir)).toEqual(activeBefore);
    expect(getPreview(dir)).toBeNull();
    expect(fs.existsSync(path.join(dir, '..', 'escape.txt'))).toBe(false);
    expect(fs.existsSync(path.join(dir, 'escape.txt'))).toBe(false);
  });
});
