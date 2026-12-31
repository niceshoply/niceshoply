// 主题目录加载器（仅 Node 服务端使用；禁止进入 client bundle）。
// 负责把磁盘主题包读成 ThemeBundle，并做文件系统层安全检查：
// 禁止扩展名、符号链接、隐藏文件、路径穿越、assets 类型/大小/SVG 净化（规范 §2/§8/§9.3/§9.10）。
import fs from 'node:fs';
import path from 'node:path';
import type {
  LocaleDict,
  SettingsData,
  SettingsSchema,
  TemplateFile,
  ThemeBundle,
  ThemeManifest,
  AssetInfo,
} from './types';
import { TEMPLATE_NAMES, LOCKED_TEMPLATES, validateSvgContent } from './validate';

export const FORBIDDEN_EXTENSIONS = new Set([
  '.js', '.mjs', '.cjs', '.ts', '.tsx', '.jsx', '.css', '.html', '.htm',
  '.php', '.py', '.go', '.sh', '.wasm', '.so',
]);

export const ALLOWED_ASSET_EXTENSIONS = new Set([
  '.png', '.jpg', '.jpeg', '.webp', '.avif', '.svg', '.woff2',
]);

const MAX_IMAGE_BYTES = 2 * 1024 * 1024;
const MAX_SVG_BYTES = 100 * 1024;
const MAX_FONT_BYTES = 2 * 1024 * 1024;
const MAX_ASSETS_TOTAL = 10 * 1024 * 1024;
const MAX_PACKAGE_BYTES = 15 * 1024 * 1024;

export class ThemeLoadError extends Error {}

function readJson(file: string): unknown {
  let raw: string;
  try {
    raw = fs.readFileSync(file, 'utf8');
  } catch (err) {
    throw new ThemeLoadError(`无法读取 ${file}: ${(err as Error).message}`);
  }
  try {
    return JSON.parse(raw);
  } catch (err) {
    throw new ThemeLoadError(`JSON 解析失败 ${file}: ${(err as Error).message}`);
  }
}

function isHiddenName(name: string): boolean {
  return name.startsWith('.') && name !== '.' && name !== '..';
}

/**
 * 加载主题目录。文件系统违规收集到 bundle.fileErrors（供 validateBundle 拒绝）；
 * 必需 JSON 缺失/解析失败直接抛 ThemeLoadError。
 */
export function loadThemeDir(dir: string): ThemeBundle {
  const absDir = path.resolve(dir);
  if (!fs.existsSync(absDir) || !fs.statSync(absDir).isDirectory()) {
    throw new ThemeLoadError(`主题目录不存在: ${absDir}`);
  }

  const fileErrors: string[] = [];
  const files: Record<string, Buffer> = {};
  const assets: AssetInfo[] = [];
  let packageBytes = 0;

  const walk = (relDir: string): void => {
    const fullDir = path.join(absDir, relDir);
    let entries: fs.Dirent[];
    try {
      entries = fs.readdirSync(fullDir, { withFileTypes: true });
    } catch (err) {
      fileErrors.push(`无法读取目录 ${relDir || '.'}: ${(err as Error).message}`);
      return;
    }

    for (const entry of entries) {
      const relPath = relDir ? `${relDir}/${entry.name}` : entry.name;

      if (entry.name.includes('..')) {
        fileErrors.push(`${relPath}: 文件名包含路径穿越片段 ".."`);
        continue;
      }
      if (isHiddenName(entry.name)) {
        fileErrors.push(`${relPath}: 不允许隐藏文件/目录`);
        continue;
      }
      if (entry.name === 'node_modules') {
        fileErrors.push(`${relPath}: 不允许 node_modules 目录`);
        continue;
      }

      const fullPath = path.join(fullDir, entry.name);

      // lstat 检测符号链接（Dirent 在部分平台已带 symlink 类型，双重保险）。
      let stat: fs.Stats;
      try {
        stat = fs.lstatSync(fullPath);
      } catch (err) {
        fileErrors.push(`${relPath}: 无法 stat: ${(err as Error).message}`);
        continue;
      }
      if (stat.isSymbolicLink() || entry.isSymbolicLink()) {
        fileErrors.push(`${relPath}: 不允许符号链接`);
        continue;
      }

      if (stat.isDirectory()) {
        walk(relPath);
        continue;
      }
      if (!stat.isFile()) continue;

      const ext = path.extname(entry.name).toLowerCase();
      if (FORBIDDEN_EXTENSIONS.has(ext)) {
        fileErrors.push(`${relPath}: 禁止的文件类型 ${ext}（主题只允许 JSON/文案/静态资源）`);
        continue;
      }

      const buf = fs.readFileSync(fullPath);
      packageBytes += buf.length;
      files[relPath.split(path.sep).join('/')] = buf;

      if (relPath.startsWith('assets/')) {
        if (!ALLOWED_ASSET_EXTENSIONS.has(ext)) {
          fileErrors.push(`${relPath}: assets 仅允许 png/jpg/jpeg/webp/avif/svg/woff2`);
          continue;
        }
        if (ext === '.svg') {
          if (buf.length > MAX_SVG_BYTES) fileErrors.push(`${relPath}: SVG 超过 100KB`);
          fileErrors.push(...validateSvgContent(relPath, buf.toString('utf8')));
        } else if (ext === '.woff2') {
          if (buf.length > MAX_FONT_BYTES) fileErrors.push(`${relPath}: 字体超过 2MB`);
        } else if (buf.length > MAX_IMAGE_BYTES) {
          fileErrors.push(`${relPath}: 图片超过 2MB`);
        }
        if (!/^[a-z0-9_-]+(?:\.[a-z0-9_-]+)*\.[a-z0-9]+$/.test(entry.name)) {
          fileErrors.push(`${relPath}: 资源文件名只能使用小写字母、数字、-、_`);
        }
        assets.push({ path: relPath, size: buf.length });
      }
    }
  };

  walk('');

  if (packageBytes > MAX_PACKAGE_BYTES) {
    fileErrors.push(`主题包总体积超过 15MB（${packageBytes} bytes）`);
  }
  const assetsTotal = assets.reduce((s, a) => s + a.size, 0);
  if (assetsTotal > MAX_ASSETS_TOTAL) {
    fileErrors.push(`assets 总大小超过 10MB（${assetsTotal} bytes）`);
  }

  // ---- 必需 JSON ----
  const manifest = readJson(path.join(absDir, 'theme.json')) as ThemeManifest;

  const schemaPath = path.join(absDir, 'config', 'settings_schema.json');
  let settingsSchema: SettingsSchema;
  if (fs.existsSync(schemaPath)) {
    settingsSchema = readJson(schemaPath) as SettingsSchema;
  } else {
    fileErrors.push('config/settings_schema.json: 必需文件缺失');
    settingsSchema = { type: 'object', additionalProperties: false, properties: {} };
  }

  let settingsData: SettingsData = {};
  const dataPath = path.join(absDir, 'config', 'settings_data.json');
  if (fs.existsSync(dataPath)) {
    settingsData = readJson(dataPath) as SettingsData;
  }

  // ---- templates ----
  const templates: ThemeBundle['templates'] = {};
  const tplDir = path.join(absDir, 'templates');
  if (fs.existsSync(tplDir)) {
    for (const file of fs.readdirSync(tplDir)) {
      if (!file.endsWith('.json')) {
        if (!FORBIDDEN_EXTENSIONS.has(path.extname(file).toLowerCase())) {
          fileErrors.push(`templates/${file}: 模板目录只允许 .json 文件`);
        }
        continue;
      }
      const name = file.slice(0, -'.json'.length);
      if ((LOCKED_TEMPLATES as string[]).includes(name)) {
        fileErrors.push(`templates/${file}: "${name}" 是锁定交易页，不允许主题模板`);
        continue;
      }
      if (!(TEMPLATE_NAMES as string[]).includes(name)) {
        fileErrors.push(`templates/${file}: 模板名不在 v1 白名单`);
        continue;
      }
      templates[name as keyof ThemeBundle['templates']] = readJson(path.join(tplDir, file)) as TemplateFile;
    }
  } else {
    fileErrors.push('templates/: 模板目录缺失');
  }

  // ---- locales ----
  const locales: Record<string, LocaleDict> = {};
  const locDir = path.join(absDir, 'locales');
  if (fs.existsSync(locDir)) {
    for (const file of fs.readdirSync(locDir)) {
      if (!file.endsWith('.json')) continue;
      let code: string;
      if (file === 'en.default.json') code = 'en';
      else code = file.slice(0, -'.json'.length);
      locales[code] = readJson(path.join(locDir, file)) as LocaleDict;
    }
  } else {
    fileErrors.push('locales/: 语言目录缺失');
  }

  return {
    dir: absDir,
    manifest,
    settingsSchema,
    settingsData,
    templates,
    locales,
    assets,
    files,
    fileErrors,
  };
}

/** 默认主题目录（内置默认主题随 storefront 发布在 themes/default，可用 NS_DEFAULT_THEME_DIR 覆盖）。 */
export function defaultThemeDir(): string {
  return process.env.NS_DEFAULT_THEME_DIR
    || path.join(process.cwd(), 'themes', 'default');
}

/** 内置默认主题（随 storefront 发布在 themes/default）。 */
export function loadDefaultTheme(): ThemeBundle {
  return loadThemeDir(defaultThemeDir());
}
