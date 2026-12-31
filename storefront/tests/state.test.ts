// spec: UC-THEME-003
import { describe, it, expect, afterEach } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {
  activateTheme,
  previewTheme,
  getPreview,
  getActiveState,
  rollbackTheme,
  ThemeStateError,
} from '@/lib/theme/state';
import { loadThemeDir } from '@/lib/theme/loader';
import type { ThemeBundle } from '@/lib/theme/types';

const dirs: string[] = [];
function stateDir(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ns-theme-state-'));
  dirs.push(dir);
  return dir;
}

const STARTER_THEME_DIR = path.resolve(__dirname, '../../tests/parity/fixtures/theme/starter-theme/theme');

// 完整 v1 主题包（由 vendored starter theme 派生）：state 层现在强制 validateBundle，
// 既有生命周期用例的断言保持不变，只把测试夹具升级为合法完整主题。
function theme(version: string, footerText: string): ThemeBundle {
  const bundle = loadThemeDir(STARTER_THEME_DIR);
  bundle.manifest.id = 'com.test.lifecycle';
  bundle.manifest.version = version;
  bundle.settingsData = { ...bundle.settingsData, footer_text: footerText };
  // 以虚拟文件树（结构字段）计算 checksum 并落盘，避免复用 starter 原始 files 造成版本内容不生效。
  delete bundle.files;
  delete bundle.dir;
  return bundle;
}

afterEach(() => {
  for (const dir of dirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

describe('theme preview / activate / rollback state', () => {
  it('previews a version without changing the active pointer', () => {
    const dir = stateDir();
    activateTheme(theme('1.0.0', 'v1'), dir, { footer_text: 'snapshot-v1' });
    previewTheme(theme('2.0.0', 'v2 preview'), dir);

    expect(getPreview(dir)?.version).toBe('2.0.0');
    expect(getActiveState(dir)?.version).toBe('1.0.0');
  });

  it('activates v2 and rolls back to v1 including the settings_data snapshot', () => {
    const dir = stateDir();
    activateTheme(theme('1.0.0', 'v1'), dir, { footer_text: 'snapshot-v1' });
    activateTheme(theme('2.0.0', 'v2'), dir, { footer_text: 'snapshot-v2' });

    expect(getActiveState(dir)?.version).toBe('2.0.0');
    const restored = rollbackTheme(dir);
    expect(restored.version).toBe('1.0.0');
    expect(restored.settingsData).toEqual({ footer_text: 'snapshot-v1' });
    expect(getActiveState(dir)?.version).toBe('1.0.0');
  });

  it('refuses rollback when no previous version exists', () => {
    const dir = stateDir();
    activateTheme(theme('1.0.0', 'v1'), dir);
    expect(() => rollbackTheme(dir)).toThrow(ThemeStateError);
  });

  it('rejects republishing the same version with different content', () => {
    const dir = stateDir();
    activateTheme(theme('1.0.0', 'original'), dir);
    expect(() => activateTheme(theme('1.0.0', 'tampered-content'), dir)).toThrow(/不可变|checksum/);
  });

  it('detects on-disk tampering of the active version', () => {
    const dir = stateDir();
    activateTheme(theme('1.0.0', 'v1'), dir);
    const themeJson = path.join(
      dir,
      'content',
      'com.test.lifecycle',
      '1.0.0',
      'theme.json',
    );
    fs.appendFileSync(themeJson, '\n// tampered\n');
    expect(() => getActiveState(dir)).toThrow(/checksum|篡改/);
  });
});
