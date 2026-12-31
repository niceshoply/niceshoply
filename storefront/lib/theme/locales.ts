// 多语言：嵌套字典扁平化、键查询与 en 默认语言回退（规范 §7）。
import type { LocaleDict } from './types';

export const DEFAULT_LOCALE = 'en';

/** 把 { a: { b: 'x' } } 扁平化为 { 'a.b': 'x' }；非字符串叶子忽略（校验器负责报错）。 */
export function flattenLocale(dict: LocaleDict | undefined, prefix = ''): Record<string, string> {
  const out: Record<string, string> = {};
  if (!dict || typeof dict !== 'object') return out;
  for (const [k, v] of Object.entries(dict)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (typeof v === 'string') {
      out[key] = v;
    } else if (v && typeof v === 'object') {
      Object.assign(out, flattenLocale(v as LocaleDict, key));
    }
  }
  return out;
}

export interface LocaleSets {
  [locale: string]: LocaleDict;
}

/**
 * 翻译器：优先当前语言，其次默认语言 en，最后返回 fallback 或键本身。
 * 不抛异常，保证渲染不被缺失文案打断。
 */
export function createTranslator(
  locales: LocaleSets,
  locale: string,
): (key: string, fallback?: string) => string {
  const flatCache = new Map<string, Record<string, string>>();
  const flat = (code: string) => {
    let f = flatCache.get(code);
    if (!f) {
      f = flattenLocale(locales[code]);
      flatCache.set(code, f);
    }
    return f;
  };
  const current = flat(locale);
  const fallback = locale === DEFAULT_LOCALE ? undefined : flat(DEFAULT_LOCALE);
  return (key: string, fb?: string) => {
    if (Object.prototype.hasOwnProperty.call(current, key) && current[key] !== '') return current[key];
    if (fallback && Object.prototype.hasOwnProperty.call(fallback, key) && fallback[key] !== '') {
      return fallback[key];
    }
    if (fb !== undefined) return fb;
    return key;
  };
}

/** settings_schema 的 labelKey/info 解析（同样走当前语言 → en → key）。 */
export function resolveLabel(
  locales: LocaleSets,
  locale: string,
  labelKey: string | undefined,
): string | undefined {
  if (!labelKey) return undefined;
  return createTranslator(locales, locale)(labelKey, labelKey);
}

/** 返回默认语言的全部键集合（校验非默认语言覆盖用）。 */
export function defaultLocaleKeys(locales: LocaleSets): Set<string> {
  return new Set(Object.keys(flattenLocale(locales[DEFAULT_LOCALE])));
}
