// 服务端主题 API 消费（DEBT-M2-001 前端部分）：GET /api/v1/theme/active -> ThemeBundle。
// 仅允许服务端组件 / Route Handler / 测试引用；导入本模块会间接引入 node:fs，禁止进入 client bundle。
// 契约：niceshoply-shared/contracts/openapi/niceshoply-public-v1.yaml（ActiveTheme / ThemeAsset）。
import { API_BASE } from '@/lib/api';
import {
  ALLOWED_ASSET_EXTENSIONS,
  FORBIDDEN_EXTENSIONS,
  loadDefaultTheme,
} from './loader';
import { resolveSettings } from './settings';
import type {
  LocaleDict,
  SettingsData,
  SettingsSchema,
  ThemeBundle,
  ThemeManifest,
} from './types';
import { validateBundle } from './validate';

export const THEME_ACTIVE_PATH = '/api/v1/theme/active';
export const THEME_ACTIVE_ASSETS_PATH = '/api/v1/theme/active/assets';

export const DEFAULT_THEME_REVALIDATE_SECONDS = 30;
/** 失败/回退结果短缓存（ms），避免 API 不可用时每个请求都打一次 API。 */
export const THEME_FALLBACK_CACHE_MS = 5000;
/** 服务端请求 active 主题与远程资源的超时时间（ms）。 */
export const THEME_API_TIMEOUT_MS = 1500;

export type ThemeSourceMode = 'auto' | 'api' | 'local';

/** 可注入的 fetch 形状（测试用；默认使用全局 fetch）。 */
export type FetchLike = (url: string, init?: RequestInit) => Promise<Response>;

/** 契约 ActiveTheme.assets[] 项。 */
export interface ActiveThemeAsset {
  /** 相对主题根的 assets 路径，如 assets/logo.svg */
  path: string;
  size_bytes: number;
  /** 文件内容 SHA-256 小写十六进制 */
  sha256: string;
  /** 公开读取地址（/api/v1/theme/active/assets/<相对 assets/ 的路径>） */
  url: string;
}

/** 契约 ActiveTheme（GET /api/v1/theme/active 200 响应）。 */
export interface ActiveTheme {
  theme_key: string;
  version: string;
  checksum: string;
  manifest: Record<string, unknown>;
  settings_schema: Record<string, unknown>;
  settings_data: Record<string, unknown>;
  templates: Record<string, unknown>;
  locales: Record<string, unknown>;
  assets: ActiveThemeAsset[];
}

/** 映射后附加在 bundle 上的远程主题元信息（不参与渲染输出）。 */
export interface RemoteThemeInfo {
  themeKey: string;
  version: string;
  checksum: string;
  assetsUrlPrefix: string;
}

/** 规范化后的远程资源元数据（供 /theme-assets 代理按清单校验与 304 判定）。 */
export interface RemoteThemeAssetMeta {
  /** 相对主题根路径，如 assets/logo.svg */
  path: string;
  /** 相对 assets/ 的路径，如 logo.svg */
  relPath: string;
  sizeBytes: number;
  sha256: string;
  url: string;
}

export interface RemoteThemeBundle extends ThemeBundle {
  remoteInfo?: RemoteThemeInfo;
}

/** resolveActiveThemeBundle 的返回值；source=local 时 info 缺省。 */
export interface ResolvedActiveTheme {
  bundle: ThemeBundle | null;
  source: 'api' | 'local';
  info?: RemoteThemeInfo & { assets: RemoteThemeAssetMeta[] };
}

export interface ResolveActiveThemeOptions {
  /** 注入 fetch 实现（测试用），默认 globalThis.fetch。 */
  fetchImpl?: FetchLike;
  /** 注入时钟（测试缓存 TTL 用），默认 Date.now。 */
  now?: () => number;
  /** 单次 API 请求超时（ms），默认 1500。 */
  timeoutMs?: number;
  /** 覆盖 API 基地址（默认依次读取 API_BASE_URL / NEXT_PUBLIC_API_BASE_URL / lib/api.ts 的 API_BASE）。 */
  apiBase?: string;
}

const SAFE_ASSET_DIR_RE = /^[a-z0-9][a-z0-9_-]*$/;
const SAFE_ASSET_FILE_RE = /^[a-z0-9][a-z0-9_-]*(?:\.[a-z0-9_-]+)*\.[a-z0-9]+$/;
const SHA256_RE = /^[a-fA-F0-9]{64}$/;

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/**
 * Next.js 静态预渲染期间，动态 fetch 会抛出 digest=DYNAMIC_SERVER_USAGE 的控制流错误；
 * 它不是网络故障，必须原样抛回给 Next 以正确标记路由为动态渲染（否则会被误当作网络错误吞掉）。
 */
export function isNextDynamicServerError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false;
  return (err as { digest?: unknown }).digest === 'DYNAMIC_SERVER_USAGE';
}

function firstNonEmpty(...values: Array<string | undefined>): string | undefined {
  for (const v of values) {
    if (typeof v === 'string' && v.trim() !== '') return v.trim();
  }
  return undefined;
}

/** API 基地址：仅服务端使用，读取运行时 env 优先于构建期内联的 API_BASE。 */
export function resolveThemeApiBase(explicit?: string): string {
  const raw = firstNonEmpty(
    explicit,
    process.env.API_BASE_URL,
    process.env.NEXT_PUBLIC_API_BASE_URL,
    API_BASE,
  ) ?? 'http://localhost:8080';
  return raw.replace(/\/+$/, '');
}

/** 环境开关 THEME_SOURCE=auto|api|local（默认 auto；非法值按 auto 处理）。 */
export function getThemeSourceMode(): ThemeSourceMode {
  const raw = (process.env.THEME_SOURCE ?? '').trim().toLowerCase();
  if (raw === 'local' || raw === 'api') return raw;
  return 'auto';
}

/** 成功结果缓存 TTL（ms）；THEME_API_REVALIDATE_SECONDS 默认 30，0 表示禁用缓存。 */
export function getThemeApiRevalidateMs(): number {
  const raw = process.env.THEME_API_REVALIDATE_SECONDS;
  if (raw === undefined || raw.trim() === '') return DEFAULT_THEME_REVALIDATE_SECONDS * 1000;
  const seconds = Number(raw);
  if (!Number.isFinite(seconds) || seconds < 0) return DEFAULT_THEME_REVALIDATE_SECONDS * 1000;
  return Math.floor(seconds * 1000);
}

/** locale 键归一化：en.default.json -> en、en.default -> en、zh-CN.json -> zh-CN。 */
export function normalizeLocaleKey(rawKey: string): string {
  let key = rawKey.trim();
  if (key.toLowerCase().endsWith('.json')) key = key.slice(0, -'.json'.length);
  if (key.toLowerCase().endsWith('.default')) key = key.slice(0, -'.default'.length);
  return key;
}

/** 轻量运行时结构校验：避免明显畸形的响应进入映射/校验流程。 */
export function isActiveThemePayload(value: unknown): value is ActiveTheme {
  if (!isPlainObject(value)) return false;
  if (typeof value.theme_key !== 'string' || value.theme_key === '') return false;
  if (typeof value.version !== 'string' || value.version === '') return false;
  if (typeof value.checksum !== 'string') return false;
  if (!isPlainObject(value.manifest)) return false;
  if (!isPlainObject(value.settings_schema)) return false;
  if (!isPlainObject(value.settings_data)) return false;
  if (!isPlainObject(value.templates)) return false;
  if (!isPlainObject(value.locales)) return false;
  if (!Array.isArray(value.assets)) return false;
  for (const asset of value.assets) {
    if (!isPlainObject(asset)) return false;
    if (typeof asset.path !== 'string' || typeof asset.sha256 !== 'string' || typeof asset.url !== 'string') {
      return false;
    }
    if (typeof asset.size_bytes !== 'number' || !Number.isFinite(asset.size_bytes)) return false;
  }
  return true;
}

function mapLocales(input: Record<string, unknown>): Record<string, LocaleDict> {
  const out: Record<string, LocaleDict> = {};
  for (const [rawKey, dict] of Object.entries(input)) {
    const code = normalizeLocaleKey(rawKey);
    if (!code) continue;
    // 保留原始对象交给 validateBundle 做结构/HTML 注入校验（非法值会被拒绝而不是静默丢弃）。
    out[code] = dict as LocaleDict;
  }
  return out;
}

function extnamePosix(relPath: string): string {
  const slash = relPath.lastIndexOf('/');
  const name = slash >= 0 ? relPath.slice(slash + 1) : relPath;
  const dot = name.lastIndexOf('.');
  return dot > 0 ? name.slice(dot).toLowerCase() : '';
}

/**
 * 远程资源元数据安全校验（对应 loader 对本地 assets/ 的文件系统规则）：
 * 违规记入 fileErrors，由 validateBundle 统一拒绝，绝不渲染未通过门禁的远程包。
 */
function mapRemoteAssets(
  assets: ActiveThemeAsset[],
  fileErrors: string[],
): { bundleAssets: Array<{ path: string; size: number }>; metas: RemoteThemeAssetMeta[] } {
  const bundleAssets: Array<{ path: string; size: number }> = [];
  const metas: RemoteThemeAssetMeta[] = [];

  assets.forEach((asset, index) => {
    const label = `assets: ${asset.path || `[${index}]`}`;
    const pathStr = asset.path;

    if (!pathStr.startsWith('assets/')) {
      fileErrors.push(`${label}: 资源路径必须以 assets/ 开头`);
      return;
    }
    const relPath = pathStr.slice('assets/'.length);
    if (
      relPath === ''
      || pathStr.includes('..')
      || pathStr.includes('\\')
      || pathStr.includes('\0')
      || relPath.startsWith('/')
    ) {
      fileErrors.push(`${label}: 非法资源路径`);
      return;
    }
    const segments = relPath.split('/');
    if (segments.length > 10) {
      fileErrors.push(`${label}: 资源路径层级过深`);
      return;
    }
    let segmentOk = true;
    for (let i = 0; i < segments.length; i += 1) {
      const seg = segments[i] as string;
      if (seg === '' || seg === '.' || seg === '..' || seg.startsWith('.')) {
        fileErrors.push(`${label}: 非法资源路径段`);
        segmentOk = false;
        break;
      }
      if (/[\u0000-\u001f\u007f]/.test(seg)) {
        fileErrors.push(`${label}: 资源路径包含控制字符`);
        segmentOk = false;
        break;
      }
      const isLast = i === segments.length - 1;
      if (isLast) {
        if (!SAFE_ASSET_FILE_RE.test(seg)) {
          fileErrors.push(`${label}: 资源文件名只能使用小写字母、数字、-、_ 且需带扩展名`);
          segmentOk = false;
          break;
        }
      } else if (!SAFE_ASSET_DIR_RE.test(seg)) {
        fileErrors.push(`${label}: 资源目录名只能使用小写字母、数字、-、_`);
        segmentOk = false;
        break;
      }
    }
    if (!segmentOk) return;

    const ext = extnamePosix(relPath);
    if (FORBIDDEN_EXTENSIONS.has(ext)) {
      fileErrors.push(`${label}: 禁止的文件类型 ${ext}（主题只允许 JSON/文案/静态资源）`);
      return;
    }
    if (!ALLOWED_ASSET_EXTENSIONS.has(ext)) {
      fileErrors.push(`${label}: assets 仅允许 png/jpg/jpeg/webp/avif/svg/woff2`);
      return;
    }
    if (!SHA256_RE.test(asset.sha256)) {
      fileErrors.push(`${label}: sha256 必须为 64 位十六进制`);
      return;
    }
    if (!Number.isInteger(asset.size_bytes) || asset.size_bytes < 0) {
      fileErrors.push(`${label}: size_bytes 必须是非负整数`);
      return;
    }

    const sha256 = asset.sha256.toLowerCase();
    const url = `${THEME_ACTIVE_ASSETS_PATH}/${relPath}`;
    bundleAssets.push({ path: pathStr, size: asset.size_bytes });
    metas.push({ path: pathStr, relPath, sizeBytes: asset.size_bytes, sha256, url });
  });

  return { bundleAssets, metas };
}

function mapSettings(
  schemaInput: Record<string, unknown>,
  dataInput: Record<string, unknown>,
  fileErrors: string[],
): { schema: SettingsSchema; data: SettingsData } {
  const schema = schemaInput as unknown as SettingsSchema;
  const raw = dataInput as SettingsData;
  if (!isPlainObject(schemaInput)) {
    // 非法 schema 原样交给 validateBundle 报错；此处不合并默认值。
    return { schema, data: raw };
  }
  // 与本地加载一致：schema 默认值 <- active 指针保存的 settings_data 快照；
  // 未知 key / 非法值记录到 fileErrors，由 validateBundle 拒绝整个远程包。
  const resolved = resolveSettings(schema, raw);
  if (resolved.errors.length > 0) fileErrors.push(...resolved.errors);
  return { schema, data: resolved.values };
}

interface MappedActiveTheme {
  bundle: RemoteThemeBundle;
  assets: RemoteThemeAssetMeta[];
}

function mapActiveTheme(active: ActiveTheme): MappedActiveTheme {
  const fileErrors: string[] = [];

  const { schema: settingsSchema, data: settingsData } = mapSettings(
    active.settings_schema,
    active.settings_data,
    fileErrors,
  );

  // 保留全部模板键（包括锁定模板 checkout 等），让 validateBundle 显式拒绝而不是静默丢弃。
  const templates = { ...(active.templates as ThemeBundle['templates']) };
  const locales = mapLocales(active.locales);
  const { bundleAssets, metas } = mapRemoteAssets(active.assets, fileErrors);

  const bundle: RemoteThemeBundle = {
    manifest: active.manifest as unknown as ThemeManifest,
    settingsSchema,
    settingsData,
    templates,
    locales,
    assets: bundleAssets,
    remoteInfo: {
      themeKey: active.theme_key,
      version: active.version,
      checksum: active.checksum,
      assetsUrlPrefix: THEME_ACTIVE_ASSETS_PATH,
    },
  };
  if (fileErrors.length > 0) bundle.fileErrors = fileErrors;

  return { bundle, assets: metas };
}

/**
 * ActiveTheme -> ThemeBundle（纯函数）。
 * - manifest/settingsSchema/settingsData/templates/locales/assets 与本地 loader 的输出结构一致；
 * - settingsData 按 settings.ts 语义与 schema 默认值合并（未知/非法项写入 fileErrors 供校验拒绝）；
 * - locales 键做 en.default(.json) -> en 归一化；
 * - files 留空（远程包没有原始文件树）；
 * - 附加 remoteInfo { themeKey, version, checksum, assetsUrlPrefix }，不改变 renderPage 输出结构。
 */
export function mapActiveThemeToBundle(active: ActiveTheme): RemoteThemeBundle {
  return mapActiveTheme(active).bundle;
}

// ---- 进程内缓存 / 并发去重 ----

interface ThemeCacheEntry {
  value: ResolvedActiveTheme;
  expiresAt: number;
}

let themeCache: ThemeCacheEntry | null = null;
let themeInflight: Promise<ResolvedActiveTheme> | null = null;

/** 测试用：清空 active 主题缓存与 in-flight 状态。 */
export function resetThemeCacheForTests(): void {
  themeCache = null;
  themeInflight = null;
}

function loadLocalThemeResult(): ResolvedActiveTheme {
  try {
    return { bundle: loadDefaultTheme(), source: 'local' };
  } catch (err) {
    console.warn(`[theme-remote] 本地默认主题加载失败：${errorMessage(err)}`);
    return { bundle: null, source: 'local' };
  }
}

async function safeReadErrorCode(res: Response): Promise<string | undefined> {
  try {
    if (typeof res.json !== 'function') return undefined;
    const body: unknown = await res.json();
    if (isPlainObject(body) && typeof body.code === 'string') return body.code;
  } catch {
    // 仅用于日志增强，读取失败忽略。
  }
  return undefined;
}

interface RemoteFetchInternals {
  fetchImpl: FetchLike;
  timeoutMs: number;
  apiBase: string;
}

async function fetchActiveTheme(internals: RemoteFetchInternals): Promise<ResolvedActiveTheme> {
  const url = `${internals.apiBase}${THEME_ACTIVE_PATH}`;
  let res: Response;
  try {
    res = await internals.fetchImpl(url, {
      method: 'GET',
      headers: { Accept: 'application/json' },
      cache: 'no-store',
      signal: AbortSignal.timeout(internals.timeoutMs),
    });
  } catch (err) {
    if (isNextDynamicServerError(err)) throw err;
    console.warn(`[theme-remote] 请求 ${THEME_ACTIVE_PATH} 失败（网络错误/超时）：${errorMessage(err)}；回退本地默认主题`);
    return loadLocalThemeResult();
  }

  if (res.status === 404) {
    const code = await safeReadErrorCode(res);
    console.warn(`[theme-remote] 当前租户无 active 主题（HTTP 404${code ? ` ${code}` : ''}）；回退本地默认主题`);
    return loadLocalThemeResult();
  }
  if (res.status === 503) {
    const code = await safeReadErrorCode(res);
    console.warn(`[theme-remote] 主题存储不可用（HTTP 503${code ? ` ${code}` : ''}）；回退本地默认主题`);
    return loadLocalThemeResult();
  }
  if (!res.ok) {
    console.warn(`[theme-remote] 拉取 active 主题失败（HTTP ${res.status}）；回退本地默认主题`);
    return loadLocalThemeResult();
  }

  let payload: unknown;
  try {
    payload = await res.json();
  } catch (err) {
    console.warn(`[theme-remote] active 主题响应 JSON 解析失败：${errorMessage(err)}；回退本地默认主题`);
    return loadLocalThemeResult();
  }
  if (!isActiveThemePayload(payload)) {
    console.warn('[theme-remote] active 主题响应结构不符合契约（ActiveTheme）；回退本地默认主题');
    return loadLocalThemeResult();
  }

  let mapped: MappedActiveTheme;
  try {
    mapped = mapActiveTheme(payload);
  } catch (err) {
    console.warn(`[theme-remote] active 主题映射失败：${errorMessage(err)}；回退本地默认主题`);
    return loadLocalThemeResult();
  }

  let report;
  try {
    report = validateBundle(mapped.bundle);
  } catch (err) {
    console.warn(`[theme-remote] validateBundle 执行异常：${errorMessage(err)}；回退本地默认主题`);
    return loadLocalThemeResult();
  }
  if (!report.ok) {
    const detail = report.errors.slice(0, 5).join('; ');
    const more = report.errors.length > 5 ? `; 另有 ${report.errors.length - 5} 项` : '';
    console.warn(`[theme-remote] active 主题校验失败（${report.errors.length} 项）：${detail}${more}；回退本地默认主题`);
    return loadLocalThemeResult();
  }

  const info: ResolvedActiveTheme['info'] = {
    themeKey: payload.theme_key,
    version: payload.version,
    checksum: payload.checksum,
    assetsUrlPrefix: THEME_ACTIVE_ASSETS_PATH,
    assets: mapped.assets,
  };
  return { bundle: mapped.bundle, source: 'api', info };
}

/**
 * 解析当前生效主题包：
 * - THEME_SOURCE=local：直接本地默认主题，跳过 API；
 * - auto/api：GET `${API_BASE}/api/v1/theme/active`，200 映射 + validateBundle 门禁；
 * - 404/503/网络错误/超时/非法响应/校验失败：warn 日志并回退本地默认主题（绝不抛错、绝不渲染未校验远程包）；
 * - 成功结果缓存 THEME_API_REVALIDATE_SECONDS（默认 30s，0 禁用），失败/回退结果短缓存 5s；
 * - 并发请求复用同一个 in-flight promise。
 */
export async function resolveActiveThemeBundle(
  opts: ResolveActiveThemeOptions = {},
): Promise<ResolvedActiveTheme> {
  const mode = getThemeSourceMode();
  if (mode === 'local') {
    return loadLocalThemeResult();
  }

  const now = opts.now ?? Date.now;
  const ttlMs = getThemeApiRevalidateMs();

  if (ttlMs > 0 && themeCache && now() < themeCache.expiresAt) {
    return themeCache.value;
  }
  if (themeInflight) {
    return themeInflight;
  }

  const internals: RemoteFetchInternals = {
    fetchImpl: opts.fetchImpl ?? (fetch as unknown as FetchLike),
    timeoutMs: opts.timeoutMs ?? THEME_API_TIMEOUT_MS,
    apiBase: resolveThemeApiBase(opts.apiBase),
  };

  const task = (async (): Promise<ResolvedActiveTheme> => {
    const result = await fetchActiveTheme(internals);
    if (ttlMs > 0) {
      const ttl = result.source === 'api' ? ttlMs : Math.min(THEME_FALLBACK_CACHE_MS, ttlMs);
      if (ttl > 0) themeCache = { value: result, expiresAt: now() + ttl };
    }
    return result;
  })();

  themeInflight = task;
  try {
    return await task;
  } finally {
    if (themeInflight === task) themeInflight = null;
  }
}
