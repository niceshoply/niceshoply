// 主题包纯函数校验器（不依赖 fs）：实现 DSL 规范 §5/§6/§7/§9 的运行时校验。
// 文件系统相关校验（扩展名/符号链接/资源体积）见 loader.ts，SVG 内容净化规则在本文件导出。
import registryJson from './registry.v1.json';
import type {
  ComponentRegistry,
  LocaleDict,
  SettingsSchema,
  TemplateFile,
  ThemeBundle,
  ThemeManifest,
  ValidationResult,
} from './types';
import { checkSettingValue, registryDeclToValue, schemaFieldToValue } from './values';
import { resolveSettings } from './settings';
import { containsHtmlTag } from './security';

export const REGISTRY = registryJson as unknown as ComponentRegistry;

export const TEMPLATE_NAMES = REGISTRY.templates;
export const LOCKED_TEMPLATES = REGISTRY.lockedTemplates;
export const GLOBAL_COMPONENTS = REGISTRY.globalComponents;

const ID_RE = /^[a-z0-9]+(\.[a-z0-9-]+)+$/;
const SEMVER_RE = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/;
const BCP47_RE = /^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$/;
const HEX_RE = /^#[0-9a-fA-F]{6}$/;
const APP_BLOCK_ID_RE = /^[a-z0-9]+(\.[a-z0-9-]+)+:[a-z0-9-]+$/;

const TEMPLATE_TOP_KEYS = new Set(['template', 'sections', 'order', 'version']);
const SECTION_KEYS = new Set(['type', 'settings', 'blocks', 'blockOrder']);
const BLOCK_KEYS = new Set(['type', 'settings']);

export function validateTemplateFileName(name: string): string | null {
  if ((LOCKED_TEMPLATES as string[]).includes(name)) {
    return `模板 "${name}" 是锁定交易页，不允许主题覆盖（checkout/payment/login 等由 Storefront 核心渲染）`;
  }
  if (!(TEMPLATE_NAMES as string[]).includes(name)) {
    return `模板名 "${name}" 不在 v1 白名单（${TEMPLATE_NAMES.join(', ')}）`;
  }
  return null;
}

function validateManifest(m: unknown, errors: string[]): m is ThemeManifest {
  const p = 'theme.json';
  if (!m || typeof m !== 'object') {
    errors.push(`${p}: 必须是 JSON 对象`);
    return false;
  }
  const mf = m as Record<string, unknown>;
  const required = [
    'schemaVersion', 'id', 'name', 'description', 'vendor',
    'version', 'license', 'compatibility', 'tokens', 'locales',
  ];
  for (const k of required) {
    if (mf[k] === undefined) errors.push(`${p}: 缺少必填字段 ${k}`);
  }
  if (mf.schemaVersion !== undefined && mf.schemaVersion !== '1') {
    errors.push(`${p}: schemaVersion 必须为 "1"`);
  }
  if (typeof mf.id === 'string' && !ID_RE.test(mf.id)) {
    errors.push(`${p}: id 必须为反向域名风格（^[a-z0-9]+(\\.[a-z0-9-]+)+$）`);
  }
  for (const k of ['name', 'description', 'vendor'] as const) {
    const v = mf[k];
    if (typeof v === 'string') {
      if (!v.trim()) errors.push(`${p}: ${k} 不能为空`);
      if (/[<>]/.test(v)) errors.push(`${p}: ${k} 不允许包含 < 或 >`);
    } else if (v !== undefined) {
      errors.push(`${p}: ${k} 必须是字符串`);
    }
  }
  if (typeof mf.version === 'string' && !SEMVER_RE.test(mf.version)) {
    errors.push(`${p}: version 必须是 SemVer`);
  }
  if (typeof mf.license !== 'string' || !mf.license.trim()) {
    if (mf.license !== undefined) errors.push(`${p}: license 必须是非空字符串`);
  }
  const compat = mf.compatibility as Record<string, unknown> | undefined;
  if (compat) {
    if (compat.themeApi !== '1') errors.push(`${p}: compatibility.themeApi 必须为 "1"`);
    if (typeof compat.niceshoply !== 'string' || !compat.niceshoply.trim()) {
      errors.push(`${p}: compatibility.niceshoply 必须是非空版本范围字符串`);
    }
    for (const k of Object.keys(compat)) {
      if (k !== 'themeApi' && k !== 'niceshoply') errors.push(`${p}: compatibility 含未知字段 ${k}`);
    }
  }
  if (Array.isArray(mf.locales)) {
    if (!mf.locales.includes('en')) errors.push(`${p}: locales 必须包含 "en"`);
    for (const code of mf.locales) {
      if (typeof code !== 'string' || !BCP47_RE.test(code)) {
        errors.push(`${p}: locale "${String(code)}" 不是合法 BCP47 标签`);
      }
    }
  } else if (mf.locales !== undefined) {
    errors.push(`${p}: locales 必须是数组`);
  }
  validateTokens(mf.tokens, errors);
  if (mf.preview !== undefined) {
    const pv = mf.preview as Record<string, unknown>;
    if (!pv || typeof pv !== 'object' || typeof pv.image !== 'string' ||
      !/^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.(png|jpg|jpeg|webp)$/.test(pv.image) || pv.image.includes('..')) {
      errors.push(`${p}: preview.image 非法`);
    }
  }
  // 顶层额外字段（checksum/signature/settingsSchema 为规范允许）。
  const allowedTop = new Set([...required, 'preview', 'settingsSchema', 'checksum', 'signature']);
  for (const k of Object.keys(mf)) {
    if (!allowedTop.has(k)) errors.push(`${p}: 未知字段 ${k}`);
  }
  return errors.length === 0;
}

function validateTokens(tokens: unknown, errors: string[]): void {
  const p = 'theme.json.tokens';
  if (!tokens || typeof tokens !== 'object') return; // 必填缺失已在上面记录
  const t = tokens as Record<string, unknown>;
  const groups: Record<string, Record<string, (v: unknown) => string | null>> = {
    color: {
      background: hex, surface: hex, text: hex, muted: hex,
      primary: hex, onPrimary: hex, border: hex,
    },
    typography: {
      fontFamily: (v) => (typeof v === 'string' && v.trim() ? null : '必须是非空字体栈字符串'),
      baseSize: (v) => rangeNum(v, 12, 24),
      headingScale: (v) => rangeNum(v, 1.05, 1.6),
    },
    radius: { small: (v) => rangeNum(v, 0, 32), medium: (v) => rangeNum(v, 0, 48), large: (v) => rangeNum(v, 0, 96) },
    spacing: { unit: (v) => rangeNum(v, 1, 16), sectionGap: (v) => rangeNum(v, 0, 200) },
    layout: { pageWidth: (v) => integerRange(v, 640, 2400) },
  };
  for (const g of Object.keys(groups)) {
    const gv = t[g];
    if (gv === undefined) {
      errors.push(`${p}.${g}: 缺失`);
      continue;
    }
    if (!gv || typeof gv !== 'object') {
      errors.push(`${p}.${g}: 必须是对象`);
      continue;
    }
    const go = gv as Record<string, unknown>;
    for (const key of Object.keys(go)) {
      if (!groups[g][key]) errors.push(`${p}.${g}.${key}: 未知 token 键`);
    }
    for (const [key, check] of Object.entries(groups[g])) {
      if (go[key] === undefined) {
        errors.push(`${p}.${g}.${key}: 缺失`);
        continue;
      }
      const err = check(go[key]);
      if (err) errors.push(`${p}.${g}.${key}: ${err}`);
    }
  }
  for (const k of Object.keys(t)) {
    if (!groups[k]) errors.push(`${p}.${k}: 未知 token 分组`);
  }
  const ff = (t.typography as Record<string, unknown> | undefined)?.fontFamily;
  if (typeof ff === 'string' && /url\(|https?:\/\/|@import|javascript:/i.test(ff)) {
    errors.push(`${p}.typography.fontFamily: 禁止远程字体 URL / @import`);
  }
}

function hex(v: unknown): string | null {
  return typeof v === 'string' && HEX_RE.test(v) ? null : '必须是 #RRGGBB 颜色';
}
function rangeNum(v: unknown, min: number, max: number): string | null {
  if (typeof v !== 'number' || !Number.isFinite(v)) return '必须是数字';
  if (v < min || v > max) return `必须在 ${min}~${max} 之间`;
  return null;
}
function integerRange(v: unknown, min: number, max: number): string | null {
  const r = rangeNum(v, min, max);
  if (r) return r;
  return Number.isInteger(v) ? null : '必须是整数';
}

function validateLocales(
  locales: Record<string, LocaleDict> | undefined,
  errors: string[],
  warnings: string[],
): Set<string> {
  const enFlat = new Set<string>();
  if (!locales || !locales.en) {
    errors.push('locales/en.default.json: 默认语言文件缺失（必须存在 en）');
    return enFlat;
  }
  const flatten = (dict: unknown, prefix: string, file: string, keys: Set<string>): void => {
    if (!dict || typeof dict !== 'object' || Array.isArray(dict)) {
      errors.push(`${file}: 顶层必须是 JSON 对象`);
      return;
    }
    for (const [k, v] of Object.entries(dict as Record<string, unknown>)) {
      const path = prefix ? `${prefix}.${k}` : k;
      if (typeof v === 'string') {
        if (v === '') errors.push(`${file}: ${path} 为空字符串（不允许）`);
        else if (containsHtmlTag(v)) errors.push(`${file}: ${path} 不允许包含 HTML 标签`);
        keys.add(path);
      } else if (v && typeof v === 'object' && !Array.isArray(v)) {
        flatten(v, path, file, keys);
      } else {
        errors.push(`${file}: ${path} 的值必须是字符串或嵌套对象`);
      }
    }
  };
  flatten(locales.en, '', 'locales/en.default.json', enFlat);

  const BCP47 = /^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$/;
  for (const code of Object.keys(locales)) {
    if (!BCP47.test(code)) {
      errors.push(`locales/${code}.json: 非法的语言代码（必须为 BCP47，如 zh-CN）`);
    }
    if (code === 'en') continue;
    const keys = new Set<string>();
    flatten(locales[code], '', `locales/${code}.json`, keys);
    for (const k of enFlat) {
      if (!keys.has(k)) warnings.push(`locales/${code}.json: 缺少默认语言键 ${k}（运行时回退 en）`);
    }
    for (const k of keys) {
      if (!enFlat.has(k)) warnings.push(`locales/${code}.json: 多余键 ${k}（默认语言不存在）`);
    }
  }
  return enFlat;
}

function validateSettingsSchema(schema: unknown, enKeys: Set<string>, errors: string[]): void {
  const p = 'config/settings_schema.json';
  if (!schema || typeof schema !== 'object') {
    errors.push(`${p}: 必须是 JSON 对象`);
    return;
  }
  const s = schema as Record<string, unknown>;
  if (s.type !== 'object') errors.push(`${p}: type 必须为 "object"`);
  if (s.additionalProperties !== false) errors.push(`${p}: additionalProperties 必须为 false`);
  if (!s.properties || typeof s.properties !== 'object') {
    errors.push(`${p}: properties 必须是对象`);
    return;
  }
  const allowedTypes = new Set(['text', 'textarea', 'boolean', 'number', 'range', 'select', 'color', 'image', 'url', 'richtext']);
  for (const [key, rawField] of Object.entries(s.properties as Record<string, unknown>)) {
    const fp = `${p}.properties.${key}`;
    if (!rawField || typeof rawField !== 'object') {
      errors.push(`${fp}: 必须是对象`);
      continue;
    }
    const f = rawField as Record<string, unknown>;
    if (!allowedTypes.has(f.type as string)) errors.push(`${fp}.type: 不支持的字段类型 ${String(f.type)}`);
    if (f.labelKey !== undefined) {
      if (typeof f.labelKey !== 'string') errors.push(`${fp}.labelKey 必须是字符串`);
      else if (enKeys.size > 0 && !enKeys.has(f.labelKey)) {
        errors.push(`${fp}.labelKey "${f.labelKey}" 在默认语言文件中不存在`);
      }
    }
    if (f.info !== undefined && typeof f.info !== 'string') errors.push(`${fp}.info 必须是字符串`);
    if (f.type === 'select') {
      if (!Array.isArray(f.options) || f.options.length === 0) {
        errors.push(`${fp}.options: select 必须声明非空 options`);
      } else {
        for (const o of f.options) {
          const opt = o as Record<string, unknown>;
          if (!opt || typeof opt.value !== 'string' || typeof opt.label !== 'string') {
            errors.push(`${fp}.options: 每项必须含字符串 value 与 label`);
          }
        }
      }
    }
    if ((f.type === 'number' || f.type === 'range') && f.min !== undefined && f.max !== undefined) {
      if (typeof f.min === 'number' && typeof f.max === 'number' && f.min > f.max) {
        errors.push(`${fp}: min 不能大于 max`);
      }
    }
    // 默认值本身也要合法。
    if (f.default !== undefined) {
      const field = f as never;
      const errs = checkSettingValue(`${fp}.default`, f.default, schemaFieldToValue(field as never));
      errors.push(...errs);
    }
  }
}

function validateTemplate(
  name: string,
  tpl: unknown,
  errors: string[],
): void {
  const file = `templates/${name}.json`;
  const nameErr = validateTemplateFileName(name);
  if (nameErr) {
    errors.push(`${file}: ${nameErr}`);
    return; // 锁定/非法模板不再做结构校验
  }
  if (!tpl || typeof tpl !== 'object' || Array.isArray(tpl)) {
    errors.push(`${file}: 必须是 JSON 对象`);
    return;
  }
  const t = tpl as Record<string, unknown>;

  for (const k of Object.keys(t)) {
    if (!TEMPLATE_TOP_KEYS.has(k)) errors.push(`${file}: 顶层不允许字段 "${k}"`);
  }
  if (t.template !== name) {
    errors.push(`${file}: template 字段必须等于文件名 "${name}"，实际为 ${JSON.stringify(t.template)}`);
  }
  if (t.version !== undefined && !/^[1-9][0-9]*$/.test(String(t.version))) {
    errors.push(`${file}: version 必须是正整数字符串`);
  }
  const sections = t.sections;
  const order = t.order;
  if (!sections || typeof sections !== 'object' || Array.isArray(sections)) {
    errors.push(`${file}: sections 必须是对象`);
    return;
  }
  if (!Array.isArray(order)) {
    errors.push(`${file}: order 必须是数组`);
    return;
  }
  const secMap = sections as Record<string, unknown>;
  const secKeys = Object.keys(secMap);
  if (secKeys.length === 0) errors.push(`${file}: sections 至少包含一个 section`);
  if (secKeys.length > 30) errors.push(`${file}: 每模板 section 不得超过 30 个`);

  if (order.length !== secKeys.length) {
    errors.push(`${file}: order 必须恰好覆盖全部 section key（order ${order.length} 项，sections ${secKeys.length} 项）`);
  } else {
    const seen = new Set<string>();
    for (const k of order) {
      if (typeof k !== 'string') {
        errors.push(`${file}: order 项必须是字符串`);
        continue;
      }
      if (seen.has(k)) errors.push(`${file}: order 存在重复 key "${k}"`);
      seen.add(k);
      if (!secKeys.includes(k)) errors.push(`${file}: order 引用了不存在的 section "${k}"`);
    }
    for (const k of secKeys) {
      if (!seen.has(k)) errors.push(`${file}: order 缺少 section "${k}"`);
    }
  }

  let hasHeader = false;
  let hasFooter = false;

  for (const [secKey, rawSec] of Object.entries(secMap)) {
    const sp = `${file}.sections.${secKey}`;
    if (!rawSec || typeof rawSec !== 'object' || Array.isArray(rawSec)) {
      errors.push(`${sp}: section 必须是对象`);
      continue;
    }
    const sec = rawSec as Record<string, unknown>;
    for (const k of Object.keys(sec)) {
      if (!SECTION_KEYS.has(k)) errors.push(`${sp}: 不允许字段 "${k}"`);
    }
    const type = sec.type;
    if (typeof type !== 'string') {
      errors.push(`${sp}.type 必须是字符串`);
      continue;
    }
    if (type === 'header') hasHeader = true;
    if (type === 'footer') hasFooter = true;

    const comp = REGISTRY.components[type];
    if (!comp) {
      errors.push(`${sp}: 未知组件类型 "${type}"（不在 registry v1 白名单）`);
      continue;
    }
    if (comp.blockOnly) {
      errors.push(`${sp}: "${type}" 是 blockOnly 组件，不能作为顶层 section`);
    }
    if (!(comp.templates as string[]).includes(name)) {
      errors.push(`${sp}: 组件 "${type}" 不允许出现在模板 "${name}"（允许：${comp.templates.join(', ')}）`);
    }

    const settings = (sec.settings ?? {}) as Record<string, unknown>;
    if (!sec.settings || typeof sec.settings !== 'object' || Array.isArray(sec.settings)) {
      errors.push(`${sp}.settings 必须是对象`);
    } else {
      validateSettings(`${sp}.settings`, type, settings, errors);
    }

    const blocks = sec.blocks;
    const blockOrder = sec.blockOrder;
    const blockKeys = blocks && typeof blocks === 'object' && !Array.isArray(blocks)
      ? Object.keys(blocks as Record<string, unknown>)
      : [];

    if (blocks !== undefined) {
      if (comp.blocks.length === 0) {
        errors.push(`${sp}: 组件 "${type}" 不允许声明 blocks`);
      }
      if (!blocks || typeof blocks !== 'object' || Array.isArray(blocks)) {
        errors.push(`${sp}.blocks 必须是对象`);
      } else if (blockKeys.length > 30) {
        errors.push(`${sp}: 每 section block 不得超过 30 个`);
      } else {
        if (!Array.isArray(blockOrder)) {
          errors.push(`${sp}.blockOrder: 存在 blocks 时必须提供 blockOrder 数组`);
        } else {
          if (blockOrder.length !== blockKeys.length) {
            errors.push(`${sp}.blockOrder 必须恰好覆盖全部 block key（order ${blockOrder.length}，blocks ${blockKeys.length}）`);
          }
          const bseen = new Set<string>();
          for (const bk of blockOrder) {
            if (typeof bk !== 'string') continue;
            if (bseen.has(bk)) errors.push(`${sp}.blockOrder 重复 key "${bk}"`);
            bseen.add(bk);
            if (!blockKeys.includes(bk)) errors.push(`${sp}.blockOrder 引用不存在的 block "${bk}"`);
          }
          for (const bk of blockKeys) {
            if (!bseen.has(bk)) errors.push(`${sp}.blockOrder 缺少 block "${bk}"`);
          }
        }

        for (const [bKey, rawBlock] of Object.entries(blocks as Record<string, unknown>)) {
          const bp = `${sp}.blocks.${bKey}`;
          if (!rawBlock || typeof rawBlock !== 'object' || Array.isArray(rawBlock)) {
            errors.push(`${bp}: block 必须是对象`);
            continue;
          }
          const block = rawBlock as Record<string, unknown>;
          for (const k of Object.keys(block)) {
            if (!BLOCK_KEYS.has(k)) errors.push(`${bp}: block 不允许字段 "${k}"（不支持嵌套 block）`);
          }
          const bType = block.type;
          if (typeof bType !== 'string') {
            errors.push(`${bp}.type 必须是字符串`);
            continue;
          }
          if (!comp.blocks.includes(bType)) {
            errors.push(`${bp}: block 类型 "${bType}" 不在 "${type}" 允许列表（${comp.blocks.join(', ')}）`);
          }
          const bSettings = (block.settings ?? {}) as Record<string, unknown>;
          if (!block.settings || typeof block.settings !== 'object') {
            errors.push(`${bp}.settings 必须是对象`);
          } else {
            validateSettings(`${bp}.settings`, bType, bSettings, errors);
          }
        }
      }
    } else if (blockOrder !== undefined) {
      if (!Array.isArray(blockOrder) || blockOrder.length > 0) {
        errors.push(`${sp}.blockOrder: 未声明 blocks 时 blockOrder 必须缺省或为空数组`);
      }
    }
  }

  if (!hasHeader) errors.push(`${file}: 缺少必需的全局 header 组件`);
  if (!hasFooter) errors.push(`${file}: 缺少必需的全局 footer 组件`);
}

function validateSettings(
  path: string,
  componentType: string,
  settings: Record<string, unknown>,
  errors: string[],
): void {
  const comp = REGISTRY.components[componentType];
  if (!comp) return; // 未知组件已在调用处报错
  const decls = comp.settings;
  for (const key of Object.keys(settings)) {
    if (!Object.prototype.hasOwnProperty.call(decls, key)) {
      errors.push(`${path}.${key}: 组件 "${componentType}" 未声明该 settings 字段（未知字段拒绝）`);
      continue;
    }
    const decl = decls[key];
    const errs = checkSettingValue(`${path}.${key}`, settings[key], registryDeclToValue(decl));
    errors.push(...errs);
  }
  // required 字段（如 app-block.appBlockId）缺失/空串。
  for (const [key, decl] of Object.entries(decls)) {
    if (decl.required) {
      const v = settings[key];
      if (v === undefined || v === null || v === '') {
        errors.push(`${path}.${key}: 必填字段缺失`);
      } else if (typeof v === 'string' && decl.pattern) {
        if (!new RegExp(decl.pattern).test(v)) {
          errors.push(`${path}.${key}: 不符合 ${decl.pattern}`);
        }
      }
    }
  }
  // app-block id 即便未标 required 的兜底格式检查（registry 已带 pattern）。
  if (componentType === 'app-block') {
    const id = settings.appBlockId;
    if (typeof id === 'string' && id !== '' && !APP_BLOCK_ID_RE.test(id)) {
      errors.push(`${path}.appBlockId: 格式应为 <pluginId>.<blockId 前缀>:<blockId>（${APP_BLOCK_ID_RE.source}）`);
    }
  }
}

/** SVG 内容净化：禁止脚本、foreignObject、事件属性、javascript: 与外链。 */
export function validateSvgContent(relPath: string, content: string): string[] {
  const errors: string[] = [];
  const lower = content.toLowerCase();
  if (lower.includes('<script')) errors.push(`${relPath}: SVG 不允许 <script>`);
  if (lower.includes('<foreignobject')) errors.push(`${relPath}: SVG 不允许 <foreignObject>`);
  if (/<\s*(iframe|embed|object)\b/i.test(content)) errors.push(`${relPath}: SVG 不允许嵌入外部内容元素`);
  if (/<\s*style\b/i.test(content)) errors.push(`${relPath}: SVG 不允许 <style> 内联样式`);
  if (/\son[a-z]+\s*=/i.test(content)) errors.push(`${relPath}: SVG 不允许事件属性（on*=）`);
  if (/javascript\s*:/i.test(content)) errors.push(`${relPath}: SVG 不允许 javascript: URL`);
  if (/href\s*=\s*["']\s*(?:https?:)?\/\//i.test(content)) errors.push(`${relPath}: SVG 不允许外部 href 引用`);
  if (/url\(\s*["']?\s*(?:https?:)?\/\//i.test(content)) errors.push(`${relPath}: SVG 不允许外部 url() 引用`);
  if (/@import/i.test(content)) errors.push(`${relPath}: SVG 不允许 @import`);
  return errors;
}

/** 主题包总校验入口（纯数据；loader 的文件系统错误通过 bundle.fileErrors 传入）。 */
export function validateBundle(bundle: ThemeBundle): ValidationResult {
  const errors: string[] = [];
  const warnings: string[] = [];

  if (bundle.fileErrors?.length) errors.push(...bundle.fileErrors);

  const manifestOk = validateManifest(bundle.manifest, errors);
  const enKeys = validateLocales(bundle.locales, errors, warnings);
  validateSettingsSchema(bundle.settingsSchema, enKeys, errors);

  // settings_data 校验（未知 key / 类型 / 范围）。
  if (bundle.settingsSchema) {
    const resolved = resolveSettings(bundle.settingsSchema, bundle.settingsData);
    errors.push(...resolved.errors);
  } else if (bundle.settingsData && Object.keys(bundle.settingsData).length > 0) {
    errors.push('config/settings_data.json: settings_schema 缺失，无法校验');
  }

  // 11 个模板必须全部存在且合法（v1 基线）；额外声明的模板（尤其锁定交易页）必须显式拒绝。
  for (const name of Object.keys(bundle.templates ?? {})) {
    if ((TEMPLATE_NAMES as readonly string[]).includes(name)) continue;
    const nameErr = validateTemplateFileName(name);
    errors.push(`templates/${name}.json: ${nameErr ?? `模板名 "${name}" 不在 v1 白名单`}`);
  }
  for (const name of TEMPLATE_NAMES) {
    const tpl = bundle.templates?.[name as keyof typeof bundle.templates];
    if (!tpl) {
      errors.push(`templates/${name}.json: 必需模板缺失（v1 基线要求 11 个模板全部存在）`);
      continue;
    }
    validateTemplate(name, tpl, errors);
  }

  // 资源元数据（loader 已做体积/扩展名校验；此处兜底 SVG 内容与路径）。
  for (const asset of bundle.assets ?? []) {
    if (asset.path.includes('..')) errors.push(`assets: 路径穿越 "${asset.path}"`);
    if (asset.size > 2 * 1024 * 1024 && !asset.path.endsWith('.woff2')) {
      errors.push(`assets/${asset.path}: 单图超过 2MB`);
    }
    if (asset.path.endsWith('.woff2') && asset.size > 2 * 1024 * 1024) {
      errors.push(`assets/${asset.path}: 字体超过 2MB`);
    }
    if (asset.path.endsWith('.svg') && asset.size > 100 * 1024) {
      errors.push(`assets/${asset.path}: SVG 超过 100KB`);
    }
  }
  const totalAssets = (bundle.assets ?? []).reduce((s, a) => s + a.size, 0);
  if (totalAssets > 10 * 1024 * 1024) errors.push('assets: 总大小超过 10MB');

  void manifestOk;

  return { ok: errors.length === 0, errors, warnings };
}

/** 仅校验单个模板对象（测试与主题 CLI 复用）。 */
export function validateTemplateOnly(name: string, tpl: TemplateFile): ValidationResult {
  const errors: string[] = [];
  validateTemplate(name, tpl, errors);
  return { ok: errors.length === 0, errors, warnings: [] };
}
