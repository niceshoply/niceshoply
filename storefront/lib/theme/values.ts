// 设置值类型校验：同时服务于组件 settings（registry 声明）与主题全局 settings_schema。
import type { RegistrySettingDecl, SettingsField } from './types';
import { containsHtmlTag, isAllowedUrl, validateRichText } from './security';

export type ValueDecl = {
  kind: string;
  min?: number;
  max?: number;
  step?: number;
  options?: readonly string[] | { value: string; label: string }[];
  maxItems?: number;
  required?: boolean;
  pattern?: string;
  maxLength?: number;
};

export function registryDeclToValue(decl: RegistrySettingDecl): ValueDecl {
  return {
    kind: decl.kind,
    min: decl.min,
    max: decl.max,
    step: decl.step,
    options: decl.options,
    maxItems: decl.maxItems,
    required: decl.required,
    pattern: decl.pattern,
  };
}

export function schemaFieldToValue(field: SettingsField): ValueDecl {
  return {
    kind: field.type,
    min: field.min,
    max: field.max,
    step: field.step,
    options: field.options,
    maxLength: field.maxLength,
  };
}

function optionValues(options: ValueDecl['options']): string[] | undefined {
  if (!options) return undefined;
  return options.map((o) => (typeof o === 'string' ? o : o.value));
}

const HEX_RE = /^#[0-9a-fA-F]{6}$/;

/**
 * 校验单个设置值。path 用于错误定位（如 templates/index.json sections.hero.settings.heading）。
 * 返回错误消息数组（空数组 = 合法）。
 */
export function checkSettingValue(path: string, value: unknown, decl: ValueDecl): string[] {
  const errors: string[] = [];
  const fail = (msg: string) => errors.push(`${path}: ${msg}`);

  if (value === undefined || value === null || value === '') {
    if (decl.required) fail('为必填项');
    return errors; // 空值不继续做类型检查（required 已处理）
  }

  const kind = decl.kind;

  if (kind === 'boolean') {
    if (typeof value !== 'boolean') fail('必须是 boolean');
    return errors;
  }

  if (kind === 'number' || kind === 'range') {
    if (typeof value !== 'number' || !Number.isFinite(value)) {
      fail('必须是数字');
      return errors;
    }
    if (kind === 'range' && !Number.isInteger(value)) fail('必须是整数');
    if (decl.min !== undefined && value < decl.min) fail(`不能小于 ${decl.min}`);
    if (decl.max !== undefined && value > decl.max) fail(`不能大于 ${decl.max}`);
    if (decl.step && decl.step > 0 && decl.min !== undefined) {
      const steps = (value - decl.min) / decl.step;
      if (Math.abs(steps - Math.round(steps)) > 1e-6) fail(`必须是步长 ${decl.step} 的整数倍`);
    }
    return errors;
  }

  if (kind === 'collection_list') {
    if (!Array.isArray(value)) {
      fail('必须是数组');
      return errors;
    }
    if (decl.maxItems !== undefined && value.length > decl.maxItems) {
      fail(`最多 ${decl.maxItems} 项`);
    }
    value.forEach((item, i) => {
      if (typeof item !== 'string') fail(`第 ${i + 1} 项必须是字符串`);
      else if (containsHtmlTag(item)) fail('不允许包含 HTML 标签');
    });
    return errors;
  }

  // 其余 kind 均为字符串。
  if (typeof value !== 'string') {
    fail('必须是字符串');
    return errors;
  }

  const maxLength = decl.maxLength ?? (kind === 'textarea' ? 2000 : kind === 'richtext' ? 4000 : 200);
  if (value.length > maxLength) fail(`长度不能超过 ${maxLength}`);

  if (kind === 'richtext') {
    const rtErr = validateRichText(value);
    if (rtErr) fail(rtErr);
  } else if (containsHtmlTag(value)) {
    fail('不允许包含 HTML 标签');
  }

  if (kind === 'color' && !HEX_RE.test(value)) fail('颜色必须是 #RRGGBB 格式');

  if (kind === 'url' && !isAllowedUrl(value)) {
    fail('URL 仅允许 / 开头相对路径、https://、mailto:、tel:');
  }

  if (kind === 'image') {
    if (value.includes('..')) fail('图片路径不允许包含 ..');
    if (!/^[A-Za-z0-9_./-]+\.(png|jpg|jpeg|webp|avif|svg)$/.test(value) && value !== '') {
      fail('图片路径扩展名不被允许');
    }
  }

  if (decl.pattern) {
    let re: RegExp;
    try {
      re = new RegExp(decl.pattern);
    } catch {
      fail(`registry 声明的 pattern 非法: ${decl.pattern}`);
      return errors;
    }
    if (!re.test(value)) fail(`不符合格式要求 ${decl.pattern}`);
  }

  const allowed = optionValues(decl.options);
  if (allowed && allowed.length > 0 && !allowed.includes(value)) {
    fail(`必须是允许的选项之一: ${allowed.join(', ')}`);
  }

  return errors;
}
