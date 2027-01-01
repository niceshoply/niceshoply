// 应用市场（Market）浏览与安装的纯函数与 API 封装：
//   GET  /api/admin/v1/market/listings          （Market 列表只读代理；extensions:manage 或 themes:manage 任一）
//   POST /api/admin/v1/themes/market            （主题市场安装；themes:manage；不自动激活）
//   POST /api/admin/v1/extension-packages       （扩展市场安装：source_type=market，请求体由 buildMarketPackageRequest 构造）
//   POST /api/admin/v1/extensions/{id}/upgrade  （扩展市场升级：同一请求体）
// spec: UC-ADMIN-006
// 本模块不依赖 React/DOM，可在 Node 单测中直接调用；JSON 请求统一复用 ./api 的 api() 客户端。
import { api, type ApiResult } from './api';
import { mergeUniquePage, normalizeNextCursor, withQuery } from './pagination';
import { formatThemeErrorDetails, type ThemeVersion } from './themes';
import type { ExtensionPackageRequest } from './extensions';

// ---------------------------------------------------------------------------
// 类型（与 niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml 对齐）
// ---------------------------------------------------------------------------

export const MARKET_LISTING_TYPES = ['plugin', 'theme'] as const;
export type MarketListingType = (typeof MARKET_LISTING_TYPES)[number];

export interface MarketDeveloper {
  id: string;
  name: string;
}

// Market 已发布条目摘要（契约 MarketListing；不暴露 Market 内部 status/draft）。
export interface MarketListing {
  id: string;
  type: MarketListingType;
  identifier: string;
  name: string;
  summary: string;
  category: string;
  developer: MarketDeveloper;
  latest_version: string | null;
  compat_range: string;
  license: string;
  updated_at: string;
}

export interface MarketListingList {
  items: MarketListing[];
  next_cursor: string | null;
}

// POST /api/admin/v1/themes/market 请求体：契约 ThemeMarketInstallRequest，market_listing_id 与 version 均必填。
export interface ThemeMarketInstallRequest {
  market_listing_id: string;
  version: string;
}

// 列表/搜索常量：admin 契约 limit 允许 1..100，但 Market Public API 上限 50（51..100 透传会被 Market
// 以 400 拒绝 → 400 VALIDATION_FAILED，见 DEBT-M5-005）；管理端页面固定使用 20 条/页，前置校验按 1..50。
export const MARKET_LISTINGS_PAGE_SIZE = 20;
export const MARKET_LISTINGS_MAX_LIMIT = 50;
export const MARKET_SEARCH_MAX_LENGTH = 200;

// 轻量校验规则（完整校验仍由服务端执行）：UUID（小写或大写均接受，与 api/internal/platform/ids.Normalize 一致）。
export const MARKET_UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
// 与 lib/extensions.ts 的 SEMVER_PATTERN 保持一致（此处独立声明，避免 lib 模块间的运行时循环依赖）。
export const MARKET_SEMVER_PATTERN = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/;

// ---------------------------------------------------------------------------
// 展示标签与轻量校验
// ---------------------------------------------------------------------------

export function isMarketListingType(value: unknown): value is MarketListingType {
  return value === 'plugin' || value === 'theme';
}

export function isUuid(value: unknown): boolean {
  return typeof value === 'string' && MARKET_UUID_PATTERN.test(value.trim());
}

export function isSemVer(value: unknown): boolean {
  return typeof value === 'string' && MARKET_SEMVER_PATTERN.test(value.trim());
}

export function marketListingTypeLabel(type: string): string {
  switch (type) {
    case 'plugin':
      return '插件（plugin）';
    case 'theme':
      return '主题（theme）';
    default:
      return type;
  }
}

export function marketListingTypeBadgeClass(type: string): string {
  switch (type) {
    case 'plugin':
      return 'badge badge-info';
    case 'theme':
      return 'badge badge-warn';
    default:
      return 'badge badge-muted';
  }
}

// 关键词长度前置校验（与后端 q ≤ 200 字符一致）；返回 null 表示通过。
export function validateMarketSearchText(q: string): string | null {
  const text = typeof q === 'string' ? q.trim() : '';
  if (Array.from(text).length > MARKET_SEARCH_MAX_LENGTH) {
    return `关键词不能超过 ${MARKET_SEARCH_MAX_LENGTH} 个字符`;
  }
  return null;
}

// 管理端页面 limit 前置校验：必须是 1..50 的整数（Market 上限 50，避免 51..100 透传后被 Market 拒绝）。
export function validateMarketListLimit(limit: number): string | null {
  if (!Number.isInteger(limit) || limit < 1 || limit > MARKET_LISTINGS_MAX_LIMIT) {
    return `limit 必须是 1..${MARKET_LISTINGS_MAX_LIMIT} 的整数（Market 上限 50）`;
  }
  return null;
}

// ---------------------------------------------------------------------------
// 安装输入校验与请求体构造
// ---------------------------------------------------------------------------

// 主题市场安装前置校验（契约要求 market_listing_id 为 UUID、version 为 SemVer，二者均必填）；返回 null 表示通过。
export function validateThemeMarketInstall(listingId: string, version: string): string | null {
  const id = typeof listingId === 'string' ? listingId.trim() : '';
  if (!id) return '请填写 Market 条目 ID（market_listing_id）';
  if (!isUuid(id)) return 'market_listing_id 必须是合法 UUID（可在「应用市场」页复制条目 ID）';
  const ver = typeof version === 'string' ? version.trim() : '';
  if (!ver) return '请填写要安装的主题版本号（version，SemVer，如 1.0.0）';
  if (!isSemVer(ver)) return 'version 必须是合法 SemVer（如 1.0.0）';
  return null;
}

export function buildThemeMarketInstallRequest(listingId: string, version: string): ThemeMarketInstallRequest {
  return { market_listing_id: (listingId ?? '').trim(), version: (version ?? '').trim() };
}

/**
 * 构造扩展包安装/升级（POST /api/admin/v1/extension-packages、…/{id}/upgrade）的 Market 来源请求体：
 * 契约 ExtensionPackageRequest additionalProperties:false，source_type=market 时必填 market_listing_id，
 * market_version 可选（留空/空白时省略 = 服务端取满足当前兼容范围的最高已发布版本）。
 */
export function buildMarketPackageRequest(listingId: string, version?: string | null): ExtensionPackageRequest {
  const req: ExtensionPackageRequest = { source_type: 'market', market_listing_id: (listingId ?? '').trim() };
  const ver = typeof version === 'string' ? version.trim() : '';
  if (ver) req.market_version = ver;
  return req;
}

// ---------------------------------------------------------------------------
// 扩展安装页 URL 预填（/extensions?market_listing_id=…&market_version=…）
// ---------------------------------------------------------------------------

export function buildExtensionMarketLink(listingId: string, version?: string | null): string {
  const search = new URLSearchParams();
  search.set('market_listing_id', (listingId ?? '').trim());
  const ver = typeof version === 'string' ? version.trim() : '';
  if (ver) search.set('market_version', ver);
  return `/extensions?${search.toString()}`;
}

// 从 URL 查询串（URLSearchParams / ReadonlyURLSearchParams / 等价 get(name) 实现）解析预填参数。
export function parseMarketInstallQuery(params: { get(name: string): string | null }): { listingId: string; version: string } {
  const listingId = (params.get('market_listing_id') ?? '').trim();
  const version = (params.get('market_version') ?? '').trim();
  return { listingId, version };
}

// ---------------------------------------------------------------------------
// 错误码 → 中文提示（保留后端 message；details 拼成字段清单）
// ---------------------------------------------------------------------------

const MARKET_ERROR_HINTS: Record<string, string> = {
  VALIDATION_FAILED: '请求参数校验失败',
  VALIDATION_REQUIRED_FIELD: '缺少必填字段',
  VALIDATION_INVALID_FORMAT: '参数格式不正确',
  MARKET_UNAVAILABLE:
    '应用市场暂不可用（Market 未配置 MARKET_BASE_URL、不可达或超时）；不影响本地扩展包/主题上传安装与交易',
  MARKET_LISTING_NOT_FOUND: 'Market 中未找到该条目或版本（可能不存在、未发布、已下架或类型不符）',
  RATE_LIMITED: '请求过于频繁（Market 限流），请稍后重试',
  CONFLICT_DUPLICATE: '同一版本已存在但内容不同（checksum 不一致），请更换版本或提升版本号',
  CONFLICT_IDEMPOTENCY: '重复请求与首次请求不一致，请刷新后重试',
  CONFLICT_STATE: '当前状态不允许该操作，请刷新后重试',
  THEME_CHECKSUM_MISMATCH: '主题包校验和不一致（Market 制品被篡改或与版本元数据不符），已取消安装',
  THEME_STORAGE_UNAVAILABLE: '主题存储暂不可用，请稍后重试',
  EXT_PACKAGE_CHECKSUM_MISMATCH: '扩展包校验和与 Market 版本元数据不一致，已取消安装',
  EXT_PACKAGE_INVALID: '扩展包无效（解包失败、Manifest 校验未通过，或下载超过大小上限）',
  EXT_UNSIGNED_NOT_ALLOWED: '服务端未开启允许未签名安装（EXTENSION_ALLOW_UNSIGNED=false）',
  EXT_SIGNATURE_REQUIRED: '该运行时类型必须提供有效签名（sidecar/wasm 默认要求签名）',
  EXT_SIGNATURE_INVALID: '扩展包签名无效，或未找到匹配的启用发布者公钥',
  NOT_FOUND: '资源不存在或已被删除',
  AUTH_UNAUTHENTICATED: '登录已失效，请重新登录',
  AUTH_TOKEN_EXPIRED: '登录已失效，请重新登录',
  AUTH_FORBIDDEN: '当前账号没有对应权限（应用市场列表需 extensions:manage 或 themes:manage；安装主题需 themes:manage；安装扩展需 extensions:install）',
};

/**
 * 把应用市场相关错误码映射为中文提示，并保留后端 message 与 details：
 * - 命中错误码：`中文提示（details 字段清单）：后端 message`（无 details 则无括号段；
 *   message 为空或与提示/错误码相同时只返回中文提示段）；
 * - 未命中错误码：后端 message，其次 details 字段清单，最后 fallback；
 * - 默认 fallback 为「操作失败」。
 */
export function marketErrorMessage(
  code: string | null | undefined,
  message?: string | null,
  details?: unknown,
  fallback = '操作失败',
): string {
  const key = typeof code === 'string' ? code.trim() : '';
  const hint = key ? MARKET_ERROR_HINTS[key] : undefined;
  const msg = typeof message === 'string' ? message.trim() : '';
  const fieldLines = formatThemeErrorDetails(details);
  const detailText = fieldLines.length > 0 ? `（${fieldLines.join('；')}）` : '';
  if (hint) {
    const head = `${hint}${detailText}`;
    if (msg && msg !== hint && msg !== key) return `${head}：${msg}`;
    return head;
  }
  if (msg) return msg;
  if (fieldLines.length > 0) return fieldLines.join('；');
  return fallback;
}

// 从 api() 的 ApiResult 取出 code/message/details 并映射为中文提示（页面统一入口）。
export function marketResultError<T>(r: ApiResult<T>, fallback = '操作失败'): string {
  const data =
    r && typeof r.data === 'object' && r.data !== null
      ? (r.data as { code?: unknown; message?: unknown; details?: unknown })
      : {};
  const code = typeof data.code === 'string' ? data.code : '';
  const msg = typeof data.message === 'string' ? data.message : r?.error ?? '';
  return marketErrorMessage(code, msg, data.details, fallback);
}

// 主题市场安装结果提示：201 新安装 / 200 同 theme_key+version 且 checksum 相同的幂等返回；均不自动激活。
export function themeMarketInstallMessage(
  status: number,
  version: Pick<ThemeVersion, 'theme_key' | 'version'> | null | undefined,
): string {
  const ref = `${version?.theme_key ?? ''}@${version?.version ?? ''}`;
  if (status === 201) return `已从应用市场安装主题 ${ref}（未自动激活，请到「主题」页预览或激活）`;
  if (status === 200) return `主题版本已存在（幂等）：${ref}（未自动激活，请到「主题」页预览或激活）`;
  return `主题安装完成（HTTP ${status}）：${ref}`;
}

// ---------------------------------------------------------------------------
// 游标分页拼接去重（复用 pagination.ts 的 mergeUniquePage）
// ---------------------------------------------------------------------------

export function mergeMarketListings(prev: readonly MarketListing[], incoming: readonly MarketListing[]): MarketListing[] {
  return mergeUniquePage(prev, incoming, (item) => item.id);
}

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

export interface ListMarketListingsOptions {
  type?: MarketListingType | '' | null;
  q?: string | null;
  cursor?: string | null;
  limit?: number;
}

/**
 * 浏览 Market 条目：GET /api/admin/v1/market/listings?type=&q=&limit=&cursor=。
 * - 空 type/q/cursor 不参与编码；q 去首尾空白；limit 默认 20（按调用方传入值透传，不静默截断）；
 * - 200 时把 items 归一为数组、next_cursor 归一为 string | null；
 * - 错误（503 MARKET_UNAVAILABLE、429 RATE_LIMITED、400 VALIDATION_FAILED、401 等）原样返回给调用方映射。
 */
export async function listMarketListings(opts: ListMarketListingsOptions = {}): Promise<ApiResult<MarketListingList>> {
  const type = isMarketListingType(opts.type) ? opts.type : undefined;
  const q = typeof opts.q === 'string' ? opts.q.trim() : '';
  const path = withQuery('/api/admin/v1/market/listings', {
    type,
    q: q || undefined,
    limit: opts.limit ?? MARKET_LISTINGS_PAGE_SIZE,
    cursor: opts.cursor || undefined,
  });
  const r = await api<MarketListingList>(path);
  if (r.status === 200) {
    return {
      ...r,
      data: {
        items: Array.isArray(r.data.items) ? r.data.items : [],
        next_cursor: normalizeNextCursor(r.data.next_cursor),
      },
    };
  }
  return r;
}

/**
 * 从 Market 安装主题版本：POST /api/admin/v1/themes/market（themes:manage）。
 * 请求体 {market_listing_id, version}（契约两项均必填，version 不是可选字段）；携带 Idempotency-Key；
 * 201 新写入主题版本库 / 200 同 theme_key+version 且 checksum 相同幂等返回；**不自动激活**。
 * 本地校验（UUID/SemVer）不通过时返回 status=0 且不发起请求。
 */
export async function installThemeFromMarket(listingId: string, version: string): Promise<ApiResult<ThemeVersion>> {
  const pre = validateThemeMarketInstall(listingId, version);
  if (pre) return { status: 0, data: {} as ThemeVersion, error: pre };
  return api<ThemeVersion>('/api/admin/v1/themes/market', {
    method: 'POST',
    body: buildThemeMarketInstallRequest(listingId, version),
    idem: true,
  });
}
