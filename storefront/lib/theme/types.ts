// 主题运行时核心类型（受限 DSL，ADR-014 / 主题模板 DSL 规范 v1）。
// 主题 = 数据：本文件只描述 JSON 结构与解析后的纯数据树，不依赖 React / fs，
// 以便校验器、解析器、状态存储与 vitest 在纯 node 环境复用。

export type TemplateName =
  | 'index'
  | 'product'
  | 'collection'
  | 'search'
  | 'cart'
  | 'page'
  | 'blog'
  | 'article'
  | '404'
  | 'order-lookup'
  | 'order-status';

export type TokenSet = {
  color: {
    background: string;
    surface: string;
    text: string;
    muted: string;
    primary: string;
    onPrimary: string;
    border: string;
  };
  typography: {
    fontFamily: string;
    baseSize: number;
    headingScale: number;
  };
  radius: { small: number; medium: number; large: number };
  spacing: { unit: number; sectionGap: number };
  layout: { pageWidth: number };
};

export interface ThemeManifest {
  schemaVersion: '1';
  id: string;
  name: string;
  description: string;
  vendor: string;
  version: string;
  license: string;
  compatibility: { themeApi: '1'; niceshoply: string };
  tokens: TokenSet;
  locales: string[];
  preview?: { image: string };
  settingsSchema?: string;
  checksum?: string;
  signature?: string;
}

export type SettingsFieldType =
  | 'text'
  | 'textarea'
  | 'boolean'
  | 'number'
  | 'range'
  | 'select'
  | 'color'
  | 'image'
  | 'url'
  | 'richtext';

export interface SettingsField {
  type: SettingsFieldType;
  default?: unknown;
  labelKey?: string;
  info?: string;
  maxLength?: number;
  min?: number;
  max?: number;
  step?: number;
  options?: { value: string; label: string }[];
}

export interface SettingsSchema {
  type: 'object';
  additionalProperties: false;
  properties: Record<string, SettingsField>;
}

export type SettingsData = Record<string, unknown>;

export interface TemplateBlock {
  type: string;
  settings?: Record<string, unknown>;
}

export interface TemplateSection {
  type: string;
  settings?: Record<string, unknown>;
  blocks?: Record<string, TemplateBlock>;
  blockOrder?: string[];
}

export interface TemplateFile {
  template: string;
  sections: Record<string, TemplateSection>;
  order: string[];
  version?: string;
}

export interface LocaleDict {
  [key: string]: string | LocaleDict;
}

export interface AssetInfo {
  /** 相对主题目录的 POSIX 路径，如 assets/logo.svg */
  path: string;
  size: number;
}

/** 从目录加载或由测试直接构造的主题包（纯数据）。 */
export interface ThemeBundle {
  /** 主题根标识（目录绝对路径或测试用逻辑名），不参与渲染输出。 */
  dir?: string;
  manifest: ThemeManifest;
  settingsSchema: SettingsSchema;
  settingsData: SettingsData;
  templates: Partial<Record<TemplateName, TemplateFile>>;
  locales: Record<string, LocaleDict>;
  assets?: AssetInfo[];
  /** 原始文件内容（相对路径 -> 内容），用于 checksum / 状态存储；测试可省略。 */
  files?: Record<string, Buffer | string>;
  /** loader 在文件系统层面发现的违规（非法扩展名/符号链接/隐藏文件等）。 */
  fileErrors?: string[];
}

export interface RegistrySettingDecl {
  kind: string;
  default?: unknown;
  min?: number;
  max?: number;
  step?: number;
  options?: string[];
  required?: boolean;
  pattern?: string;
  maxItems?: number;
  items?: string;
}

export interface RegistryComponentDecl {
  templates: string[];
  blockOnly?: boolean;
  settings: Record<string, RegistrySettingDecl>;
  blocks: string[];
}

export interface ComponentRegistry {
  registryVersion: string;
  templates: string[];
  globalComponents: string[];
  optionalGlobalComponents: string[];
  lockedTemplates: string[];
  settingsKinds: Record<string, unknown>;
  components: Record<string, RegistryComponentDecl>;
}

/** resolveTemplate 输出的稳定组件树节点（parity 夹具断言对象）。 */
export interface ResolvedBlock {
  key: string;
  type: string;
  settings: Record<string, unknown>;
}

export interface ResolvedSection {
  key: string;
  type: string;
  settings: Record<string, unknown>;
  blocks: ResolvedBlock[];
}

export interface ResolvedPage {
  template: string;
  sections: ResolvedSection[];
}

export interface ThemeRuntimeContext {
  locale: string;
  params: Record<string, string>;
  searchParams: Record<string, string | string[]>;
  /** 页面公开数据快照（SSR 注入；v0.1 多数组件仍自行请求公开 API）。 */
  data: Record<string, unknown>;
}

export interface ValidationResult {
  ok: boolean;
  errors: string[];
  warnings: string[];
}
