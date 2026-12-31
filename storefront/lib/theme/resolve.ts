// 模板解析：JSON 模板 -> 有序 ResolvedPage 组件树（纯数据，parity 夹具断言对象）。
// 合并优先级：registry 组件默认值 <- settings_data 全局配置映射 <- 模板显式 settings。
import { REGISTRY } from './validate';
import { resolveSettings } from './settings';
import type {
  ResolvedBlock,
  ResolvedPage,
  ResolvedSection,
  ThemeBundle,
  ThemeRuntimeContext,
} from './types';

/**
 * 全局组件与 settings_schema 扁平 key 的映射。
 * settings_schema 是扁平表单（header_show_search 等），这里映射回组件 settings 字段。
 */
export const GLOBAL_SETTINGS_MAP: Record<string, Record<string, string>> = {
  'announcement-bar': {
    announcement_text: 'text',
    announcement_link: 'link',
  },
  header: {
    header_logo: 'logo',
    header_menu: 'menu',
    header_show_search: 'show_search',
    header_show_cart: 'show_cart',
    header_sticky: 'sticky',
  },
  footer: {
    footer_menu: 'menu',
    footer_text: 'text',
    footer_show_payment_icons: 'show_payment_icons',
  },
};

function componentDefaults(type: string): Record<string, unknown> {
  const decl = REGISTRY.components[type];
  const out: Record<string, unknown> = {};
  if (!decl) return out;
  for (const [key, field] of Object.entries(decl.settings)) {
    if (field.default !== undefined) out[key] = field.default;
  }
  return out;
}

function globalOverrides(type: string, globalValues: Record<string, unknown>): Record<string, unknown> {
  const map = GLOBAL_SETTINGS_MAP[type];
  if (!map) return {};
  const out: Record<string, unknown> = {};
  for (const [schemaKey, field] of Object.entries(map)) {
    if (Object.prototype.hasOwnProperty.call(globalValues, schemaKey) && globalValues[schemaKey] !== '') {
      out[field] = globalValues[schemaKey];
    }
  }
  return out;
}

function resolveBlock(type: string, rawSettings: Record<string, unknown> | undefined): ResolvedBlock {
  return {
    key: '', // 由调用方填入 block key
    type,
    settings: {
      ...componentDefaults(type),
      ...(rawSettings ?? {}),
    },
  };
}

/**
 * 解析模板。结构损坏（缺模板/order 不覆盖/section 缺失）时抛错，
 * 由 renderPage 捕获并回退；未知组件不抛错（渲染层安全跳过）。
 */
export function resolveTemplate(
  bundle: ThemeBundle,
  templateName: string,
  _ctx?: Partial<ThemeRuntimeContext>,
): ResolvedPage {
  const tpl = bundle.templates?.[templateName as keyof typeof bundle.templates];
  if (!tpl) {
    throw new Error(`模板 "${templateName}" 不存在于主题 ${bundle.manifest?.id ?? '?'}@${bundle.manifest?.version ?? '?'}`);
  }

  const globalValues = bundle.settingsSchema
    ? resolveSettings(bundle.settingsSchema, bundle.settingsData).values
    : (bundle.settingsData ?? {});

  const order = Array.isArray(tpl.order) ? tpl.order : [];
  const sections: ResolvedSection[] = [];

  for (const key of order) {
    const raw = tpl.sections?.[key];
    if (!raw) {
      throw new Error(`模板 "${templateName}" 的 order 引用了不存在的 section "${key}"`);
    }
    if (typeof raw.type !== 'string') {
      throw new Error(`模板 "${templateName}" section "${key}" 缺少合法 type`);
    }

    const settings: Record<string, unknown> = {
      ...componentDefaults(raw.type),
      ...globalOverrides(raw.type, globalValues),
      ...(raw.settings ?? {}),
    };

    const blockKeys = raw.blocks ? Object.keys(raw.blocks) : [];
    const blockOrder = Array.isArray(raw.blockOrder) && raw.blockOrder.length > 0
      ? raw.blockOrder
      : blockKeys;

    const blocks: ResolvedBlock[] = [];
    for (const bKey of blockOrder) {
      const rawBlock = raw.blocks?.[bKey];
      if (!rawBlock) {
        throw new Error(`模板 "${templateName}" section "${key}" 的 blockOrder 引用了不存在的 block "${bKey}"`);
      }
      const block = resolveBlock(rawBlock.type, rawBlock.settings);
      block.key = bKey;
      blocks.push(block);
    }

    sections.push({ key, type: raw.type, settings, blocks });
  }

  return { template: templateName, sections };
}

/** 最小内置兜底组件树（默认主题也损坏时使用；渲染器保证不白屏）。 */
export function minimalFallbackPage(templateName: string, message?: string): ResolvedPage {
  const text = message ?? '页面暂时无法使用，已切换到安全兜底视图。';
  return {
    template: templateName,
    sections: [
      { key: 'header', type: 'header', settings: componentDefaults('header'), blocks: [] },
      {
        key: 'fallback',
        type: 'rich-text',
        settings: { ...componentDefaults('rich-text'), heading: 'NiceShoply', content: text, align: 'center' },
        blocks: [],
      },
      { key: 'footer', type: 'footer', settings: componentDefaults('footer'), blocks: [] },
    ],
  };
}
