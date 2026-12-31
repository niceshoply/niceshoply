// 主题版本状态存储（v0.1：storefront 本地文件系统；规范 §10.5 / ADR-014 §5）。
// 边界：这是单实例本地状态，不是 admin/API 的多租户持久化；M2 后续由 API + DB/对象存储承接，
// 届时本模块的状态机与 checksum 规则保持不变，仅替换存储适配器。
//
// 目录布局（THEME_STATE_DIR，默认 <cwd>/.theme-state）：
//   active.json                 当前激活版本指针 + settings_data 快照
//   previous.json               上一激活版本（回滚用）
//   preview.json                预览指针（不影响 active）
//   versions.json               id@version -> checksum 登记表（已发布版本不可变）
//   content/<id>/<version>/     版本主题文件副本（用于 checksum 与篡改检测）
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import type { SettingsData, ThemeBundle } from './types';
import { validateBundle } from './validate';

export interface VersionPointer {
  id: string;
  version: string;
  checksum: string;
  activatedAt?: string;
  previewedAt?: string;
  /** 激活时的 settings_data 快照（回滚一并恢复）。 */
  settingsData?: SettingsData;
}

export class ThemeStateError extends Error {}

export function defaultStateDir(): string {
  return process.env.THEME_STATE_DIR || path.join(process.cwd(), '.theme-state');
}

function sha256(data: string | Buffer): string {
  return crypto.createHash('sha256').update(data).digest('hex');
}

/**
 * 无原始文件（内存构造/测试）时的规范化虚拟文件树。
 * checksum 计算与 persistContent 落盘必须共用同一份字节，
 * 否则 hashVersionDir 重算会因 JSON 格式化差异永远判定为篡改。
 */
export function virtualBundleFiles(bundle: ThemeBundle): Record<string, string> {
  const files: Record<string, string> = {};
  files['theme.json'] = JSON.stringify(bundle.manifest, null, 2);
  files['config/settings_schema.json'] = JSON.stringify(bundle.settingsSchema ?? {}, null, 2);
  files['config/settings_data.json'] = JSON.stringify(bundle.settingsData ?? {}, null, 2);
  for (const [name, tpl] of Object.entries(bundle.templates ?? {})) {
    if (tpl) files[`templates/${name}.json`] = JSON.stringify(tpl, null, 2);
  }
  for (const [code, dict] of Object.entries(bundle.locales ?? {})) {
    if (!/^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$/.test(code)) continue;
    const fileName = code === 'en' ? 'en.default.json' : `${code}.json`;
    files[`locales/${fileName}`] = JSON.stringify(dict ?? {}, null, 2);
  }
  // 二进制资源无法从内存结构还原，登记元数据作为 checksum 的一部分。
  files['assets.json'] = JSON.stringify(
    (bundle.assets ?? []).map((a) => ({ path: a.path, size: a.size }))
      .sort((x, y) => x.path.localeCompare(y.path)),
    null,
    2,
  );
  return files;
}

function hashFileEntries(entries: Array<[string, Buffer | string]>): string {
  const parts = entries
    .map(([rel, content]) => {
      const buf = Buffer.isBuffer(content) ? content : Buffer.from(content, 'utf8');
      return `${rel}\0${sha256(buf)}`;
    })
    .sort((a, b) => a.localeCompare(b));
  return `sha256:${sha256(parts.join('\n'))}`;
}

/** 计算主题包 checksum：优先原始文件树（路径+内容），否则用规范化虚拟文件树。 */
export function computeBundleChecksum(bundle: ThemeBundle): string {
  if (bundle.files && Object.keys(bundle.files).length > 0) {
    return hashFileEntries(Object.entries(bundle.files));
  }
  return hashFileEntries(Object.entries(virtualBundleFiles(bundle)));
}

function safeId(id: string): string {
  return id.replace(/[^a-zA-Z0-9._-]/g, '_');
}

function readJson<T>(file: string): T | null {
  try {
    return JSON.parse(fs.readFileSync(file, 'utf8')) as T;
  } catch {
    return null;
  }
}

function writeJson(file: string, value: unknown): void {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`, 'utf8');
}

function versionDir(stateDir: string, id: string, version: string): string {
  return path.join(stateDir, 'content', safeId(id), version);
}

/** 主题包校验门禁：非法/锁定页/注入包不得进入预览、激活或版本登记。 */
function assertBundleValid(bundle: ThemeBundle, action: string): void {
  let result;
  try {
    result = validateBundle(bundle);
  } catch (err) {
    throw new ThemeStateError(
      `主题包校验异常，无法${action}: ${err instanceof Error ? err.message : String(err)}`,
    );
  }
  if (!result.ok) {
    const detail = result.errors.slice(0, 5).join('; ');
    const more = result.errors.length > 5 ? `; 另有 ${result.errors.length - 5} 项` : '';
    throw new ThemeStateError(`主题包校验失败，无法${action}: ${detail}${more}`);
  }
}

function isSafeContentRelPath(rel: string): boolean {
  if (!rel || rel.includes('\0') || rel.includes('\\')) return false;
  if (rel.startsWith('/') || /^[A-Za-z]:/.test(rel)) return false;
  return rel.split('/').every((seg) => seg.length > 0 && seg !== '.' && seg !== '..');
}

/** 把主题内容落盘到版本目录（有原始文件用原始文件，否则按结构写 JSON）。 */
function persistContent(target: string, bundle: ThemeBundle): void {
  const entries: Array<[string, Buffer | string]> =
    bundle.files && Object.keys(bundle.files).length > 0
      ? Object.entries(bundle.files)
      : Object.entries(virtualBundleFiles(bundle));
  const resolvedTarget = path.resolve(target);
  // 先完成全部路径校验，避免在创建/清空目录后才发现非法路径留下半成品目录。
  for (const [rel] of entries) {
    if (!isSafeContentRelPath(rel)) throw new ThemeStateError(`非法文件路径: ${rel}`);
    const dest = path.resolve(target, rel);
    if (!dest.startsWith(`${resolvedTarget}${path.sep}`)) {
      throw new ThemeStateError(`非法文件路径（越出主题目录）: ${rel}`);
    }
  }
  fs.rmSync(target, { recursive: true, force: true });
  fs.mkdirSync(target, { recursive: true });
  for (const [rel, content] of entries) {
    const dest = path.resolve(target, rel);
    fs.mkdirSync(path.dirname(dest), { recursive: true });
    if (Buffer.isBuffer(content)) fs.writeFileSync(dest, content);
    else fs.writeFileSync(dest, content, 'utf8');
  }
}

/** 重新计算已落盘版本目录的树 checksum（篡改检测）。 */
export function hashVersionDir(dir: string): string {
  if (!fs.existsSync(dir)) throw new ThemeStateError(`版本目录不存在: ${dir}`);
  const rels: string[] = [];
  const walk = (rel: string) => {
    for (const name of fs.readdirSync(path.join(dir, rel))) {
      const r = rel ? `${rel}/${name}` : name;
      const st = fs.statSync(path.join(dir, r));
      if (st.isDirectory()) walk(r);
      else rels.push(r);
    }
  };
  walk('');
  const parts = rels.sort().map((rel) => {
    const hash = sha256(fs.readFileSync(path.join(dir, rel)));
    return `${rel}\0${hash}`;
  });
  return `sha256:${sha256(parts.join('\n'))}`;
}

interface VersionRegistry {
  [key: string]: { checksum: string; createdAt: string };
}

function readVersions(stateDir: string): VersionRegistry {
  return readJson<VersionRegistry>(path.join(stateDir, 'versions.json')) ?? {};
}

function ensureImmutable(stateDir: string, bundle: ThemeBundle, checksum: string): void {
  const key = `${bundle.manifest.id}@${bundle.manifest.version}`;
  const versions = readVersions(stateDir);
  const existing = versions[key];
  const dir = versionDir(stateDir, bundle.manifest.id, bundle.manifest.version);

  if (existing) {
    if (existing.checksum !== checksum) {
      throw new ThemeStateError(
        `版本 ${key} 已发布且内容不可变：本次 checksum ${checksum} 与已登记 ${existing.checksum} 不一致；请提升 SemVer 后再激活。`,
      );
    }
    if (fs.existsSync(dir)) {
      const onDisk = hashVersionDir(dir);
      if (onDisk !== checksum) {
        throw new ThemeStateError(`版本 ${key} 落盘内容 checksum 不符（可能被篡改）：期望 ${checksum}，实际 ${onDisk}`);
      }
    }
  }
}

function registerVersion(stateDir: string, bundle: ThemeBundle, checksum: string): void {
  const key = `${bundle.manifest.id}@${bundle.manifest.version}`;
  const versions = readVersions(stateDir);
  if (!versions[key]) {
    versions[key] = { checksum, createdAt: new Date().toISOString() };
    writeJson(path.join(stateDir, 'versions.json'), versions);
  }
}

/** 预览主题：落盘预览内容并写 preview.json，不改变 active/previous。 */
export function previewTheme(
  bundle: ThemeBundle,
  stateDir: string = defaultStateDir(),
): VersionPointer {
  assertBundleValid(bundle, '预览');
  const checksum = computeBundleChecksum(bundle);
  const dir = path.join(stateDir, 'preview-content');
  persistContent(dir, bundle);
  const pointer: VersionPointer = {
    id: bundle.manifest.id,
    version: bundle.manifest.version,
    checksum,
    previewedAt: new Date().toISOString(),
  };
  writeJson(path.join(stateDir, 'preview.json'), pointer);
  return pointer;
}

export function getPreview(stateDir: string = defaultStateDir()): VersionPointer | null {
  return readJson<VersionPointer>(path.join(stateDir, 'preview.json'));
}

/**
 * 激活主题：校验同版本不可变 -> 保留当前 active 与 settings_data 快照到 previous -> 写 active。
 * settingsData 可显式传入（商家在后台保存的配置），默认使用包内 settings_data。
 */
export function activateTheme(
  bundle: ThemeBundle,
  stateDir: string = defaultStateDir(),
  settingsData?: SettingsData,
): VersionPointer {
  assertBundleValid(bundle, '激活');
  const checksum = computeBundleChecksum(bundle);
  ensureImmutable(stateDir, bundle, checksum);

  const dir = versionDir(stateDir, bundle.manifest.id, bundle.manifest.version);
  const key = `${bundle.manifest.id}@${bundle.manifest.version}`;
  if (!readVersions(stateDir)[key] || !fs.existsSync(dir)) persistContent(dir, bundle);
  registerVersion(stateDir, bundle, checksum);

  const activeFile = path.join(stateDir, 'active.json');
  const current = readJson<VersionPointer>(activeFile);
  if (current) {
    // 激活同版本且 checksum 一致：幂等，不覆盖 previous。
    if (current.id === bundle.manifest.id && current.version === bundle.manifest.version &&
      current.checksum === checksum) {
      return current;
    }
    writeJson(path.join(stateDir, 'previous.json'), current);
  }

  const pointer: VersionPointer = {
    id: bundle.manifest.id,
    version: bundle.manifest.version,
    checksum,
    activatedAt: new Date().toISOString(),
    settingsData: settingsData ?? bundle.settingsData ?? {},
  };
  writeJson(activeFile, pointer);
  return pointer;
}

export function getActiveState(stateDir: string = defaultStateDir()): VersionPointer | null {
  const active = readJson<VersionPointer>(path.join(stateDir, 'active.json'));
  if (!active) return null;
  const dir = versionDir(stateDir, active.id, active.version);
  if (fs.existsSync(dir)) {
    const actual = hashVersionDir(dir);
    if (actual !== active.checksum) {
      throw new ThemeStateError(
        `当前激活版本 ${active.id}@${active.version} 内容校验失败（checksum 不符，可能被篡改）`,
      );
    }
  }
  return active;
}

/** 回滚到上一版本（含 settings_data 快照）；无上一版本时抛错。 */
export function rollbackTheme(stateDir: string = defaultStateDir()): VersionPointer {
  const activeFile = path.join(stateDir, 'active.json');
  const previousFile = path.join(stateDir, 'previous.json');
  const previous = readJson<VersionPointer>(previousFile);
  if (!previous) {
    throw new ThemeStateError('没有可回滚的上一主题版本（previous.json 不存在）');
  }

  const dir = versionDir(stateDir, previous.id, previous.version);
  if (fs.existsSync(dir)) {
    const actual = hashVersionDir(dir);
    if (actual !== previous.checksum) {
      throw new ThemeStateError(`回滚目标版本 ${previous.id}@${previous.version} checksum 校验失败`);
    }
  }

  const current = readJson<VersionPointer>(activeFile);
  if (current) writeJson(previousFile, current); // 交换，支持再次回滚（redo）
  else fs.rmSync(previousFile, { force: true });

  const restored: VersionPointer = { ...previous, activatedAt: new Date().toISOString() };
  writeJson(activeFile, restored);
  return restored;
}

/** 读取激活版本的主题目录（供 loader.loadThemeDir 重新加载）。 */
export function getActiveContentDir(stateDir: string = defaultStateDir()): string | null {
  const active = getActiveState(stateDir);
  if (!active) return null;
  return versionDir(stateDir, active.id, active.version);
}
