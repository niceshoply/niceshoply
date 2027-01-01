// 扩展管理纯函数与 API 封装（/api/admin/v1/extensions*、extension-packages、extension-publisher-keys、OAuth authorize）。
// spec: UC-ADMIN-003, UC-ADMIN-004
// 本模块不依赖 React/DOM，可在 Node 单测中直接调用；请求统一复用 ./api 的 api() 客户端。
import { api, API_BASE, getAdminToken, idemKey, type ApiResult } from './api';
import { mergeUniquePage, normalizeNextCursor, withQuery, type PageResponse } from './pagination';
import { formatBytes, redirectToLogin } from './media';
import { buildMarketPackageRequest, isSemVer, isUuid } from './market';

// ---------------------------------------------------------------------------
// 类型（与 niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml 对齐）
// ---------------------------------------------------------------------------

export const EXTENSION_STATUSES = [
  'discovered',
  'installed',
  'enabled',
  'disabled',
  'upgrading',
  'uninstalled',
] as const;
export type ExtensionStatus = (typeof EXTENSION_STATUSES)[number];

export const EXTENSION_RUNTIME_TYPES = ['remote', 'sidecar', 'wasm'] as const;
export type ExtensionRuntimeType = (typeof EXTENSION_RUNTIME_TYPES)[number];

export type ExtensionDataDisposition = 'retain' | 'delete';

export interface ExtensionInstallation {
  id: string;
  plugin_id: string;
  name: string;
  version: string;
  runtime_type: ExtensionRuntimeType;
  status: ExtensionStatus;
  capabilities: string[];
  granted_capabilities: string[];
  data_disposition: ExtensionDataDisposition;
  source: string;
  installed_at: string;
  updated_at: string;
  enabled_at?: string | null;
  disabled_at?: string | null;
  uninstalled_at?: string | null;
}

export type ExtensionInstallationList = PageResponse<ExtensionInstallation>;

export interface ExtensionInstallRequest {
  manifest: Record<string, unknown>;
  source?: string;
  granted_capabilities?: string[];
}

export interface ExtensionWebhook {
  id: string;
  plugin_id: string;
  topics: string[];
  url: string;
  active: boolean;
  created_at: string;
  updated_at: string;
}

export interface ExtensionWebhookList {
  items: ExtensionWebhook[];
}

export const EXTENSION_SOURCE_TYPES = ['local_dir', 'zip_file', 'git', 'registry', 'market'] as const;
export type ExtensionSourceType = (typeof EXTENSION_SOURCE_TYPES)[number];
// 管理端表单的「来源」选择：上传 ZIP 走独立的 multipart 端点。
export type ExtensionPackageSourceChoice = ExtensionSourceType | 'upload';

export interface ExtensionPackageRequest {
  source_type: ExtensionSourceType;
  path?: string;
  url?: string;
  ref?: string;
  subdir?: string;
  id?: string;
  version?: string;
  // Market 在线来源（RFC-2027-008，契约 ExtensionPackageRequest）：source_type=market 时 market_listing_id 必填 UUID。
  market_listing_id?: string;
  market_version?: string;
  allow_unsigned?: boolean;
  signature?: string;
  granted_capabilities?: string[];
}

export interface ExtensionRollbackRequest {
  granted_capabilities?: string[];
}

export type ExtensionSignatureStatus = 'verified' | 'unsigned' | 'not_required' | 'none';

export interface ExtensionPackageResult {
  installation: ExtensionInstallation;
  version: string;
  checksum: string | null;
  signature_status: ExtensionSignatureStatus;
  signature_key_id: string | null;
}

export type ExtensionVersionStatus = 'active' | 'previous' | 'archived';
export type ExtensionVersionSourceType = 'local_dir' | 'zip_file' | 'git' | 'registry' | 'manifest' | 'market';

export interface ExtensionVersion {
  id: string;
  installation_id: string;
  plugin_id: string;
  version: string;
  runtime_type: ExtensionRuntimeType;
  checksum: string | null;
  signature_status: ExtensionSignatureStatus;
  signature_key_id: string | null;
  source_type: ExtensionVersionSourceType;
  source_ref: string | null;
  status: ExtensionVersionStatus;
  created_at: string;
}

export type ExtensionVersionList = PageResponse<ExtensionVersion>;

export type ExtensionPublisherKeyStatus = 'active' | 'revoked';

export interface ExtensionPublisherKey {
  id: string;
  name: string;
  algorithm: 'Ed25519';
  public_key_pem: string;
  fingerprint: string;
  status: ExtensionPublisherKeyStatus;
  created_at: string;
  revoked_at: string | null;
}

export type ExtensionPublisherKeyList = PageResponse<ExtensionPublisherKey>;

export interface ExtensionPublisherKeyRequest {
  name: string;
  public_key_pem: string;
}

export interface OAuthAuthorizeRequest {
  plugin_id: string;
  redirect_uri: string;
  scope: string;
  state: string;
  code_challenge: string;
  code_challenge_method: 'S256';
}

export interface OAuthAuthorizeResponse {
  code: string;
  redirect_to: string;
  expires_in: number;
}

// 与后端安全解包限制保持一致：上传 ZIP ≤ 64 MiB。
export const EXTENSION_PACKAGE_MAX_BYTES = 64 * 1024 * 1024;

// Manifest 前置校验用的轻量规则（完整 Schema 校验仍由服务端执行）。
export const PLUGIN_ID_PATTERN = /^[a-z0-9]+(\.[a-z0-9-]+)+$/;
export const SEMVER_PATTERN = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/;

// ---------------------------------------------------------------------------
// 展示标签与状态徽标
// ---------------------------------------------------------------------------

export function extensionStatusLabel(status: string): string {
  switch (status) {
    case 'discovered':
      return '已发现（discovered）';
    case 'installed':
      return '已安装（installed）';
    case 'enabled':
      return '已启用（enabled）';
    case 'disabled':
      return '已禁用（disabled）';
    case 'upgrading':
      return '升级中（upgrading）';
    case 'uninstalled':
      return '已卸载（uninstalled）';
    default:
      return status;
  }
}

// 状态徽标样式类：复用 globals.css 的 .badge 系列，不引入 CSS 框架。
export function extensionStatusBadgeClass(status: string): string {
  switch (status) {
    case 'enabled':
      return 'badge';
    case 'installed':
    case 'upgrading':
      return 'badge badge-info';
    case 'disabled':
      return 'badge badge-warn';
    case 'uninstalled':
    case 'discovered':
    default:
      return 'badge badge-muted';
  }
}

export function runtimeTypeLabel(runtime: string): string {
  switch (runtime) {
    case 'remote':
      return 'Remote';
    case 'sidecar':
      return 'Sidecar';
    case 'wasm':
      return 'WASM';
    default:
      return runtime;
  }
}

export function runtimeTypeBadgeClass(runtime: string): string {
  switch (runtime) {
    case 'remote':
      return 'badge badge-info';
    case 'sidecar':
      return 'badge badge-warn';
    case 'wasm':
      return 'badge badge-muted';
    default:
      return 'badge badge-muted';
  }
}

export function signatureStatusLabel(status: string): string {
  switch (status) {
    case 'verified':
      return '已验证（verified）';
    case 'unsigned':
      return '未签名（unsigned）';
    case 'not_required':
      return '无需签名（not_required）';
    case 'none':
      return '无签名（none）';
    default:
      return status;
  }
}

export function signatureStatusBadgeClass(status: string): string {
  switch (status) {
    case 'verified':
      return 'badge';
    case 'unsigned':
      return 'badge badge-warn';
    case 'not_required':
      return 'badge badge-info';
    default:
      return 'badge badge-muted';
  }
}

export function versionStatusLabel(status: string): string {
  switch (status) {
    case 'active':
      return '当前生效（active）';
    case 'previous':
      return '上一版本（previous）';
    case 'archived':
      return '已归档（archived）';
    default:
      return status;
  }
}

export function versionStatusBadgeClass(status: string): string {
  switch (status) {
    case 'active':
      return 'badge';
    case 'previous':
      return 'badge badge-info';
    default:
      return 'badge badge-muted';
  }
}

export function sourceTypeLabel(sourceType: string): string {
  switch (sourceType) {
    case 'local_dir':
      return '本地目录（local_dir）';
    case 'zip_file':
      return 'ZIP 文件（zip_file）';
    case 'git':
      return 'Git 仓库（git）';
    case 'registry':
      return '本地 Registry（registry）';
    case 'manifest':
      return 'Manifest 直装（manifest）';
    case 'market':
      return '应用市场（market）';
    default:
      return sourceType;
  }
}

export function publisherKeyStatusLabel(status: string): string {
  switch (status) {
    case 'active':
      return '启用中（active）';
    case 'revoked':
      return '已吊销（revoked）';
    default:
      return status;
  }
}

export function dataDispositionLabel(disposition: string): string {
  switch (disposition) {
    case 'delete':
      return '删除（delete）';
    case 'retain':
      return '保留（retain）';
    default:
      return disposition;
  }
}

// ---------------------------------------------------------------------------
// 状态机可执行动作（与 extension-host.md §6 / package-management.md §6 对齐）
// ---------------------------------------------------------------------------

export const EXTENSION_ACTIONS = ['enable', 'disable', 'upgrade', 'rollback', 'uninstall'] as const;
export type ExtensionAction = (typeof EXTENSION_ACTIONS)[number];

/**
 * 按 installation 状态返回可执行的生命周期动作（顺应用于按钮渲染顺序）：
 * - installed / disabled：enable、upgrade、rollback、uninstall
 * - enabled：disable（Kill Switch）、upgrade、rollback、uninstall
 * - discovered / upgrading / uninstalled / 未知状态：无可执行动作
 * 说明：webhook 摘要 / 版本历史 / OAuth 授权助手属于只读或辅助入口，不在此列表内。
 */
export function availableActions(status: ExtensionStatus | string): ExtensionAction[] {
  switch (status) {
    case 'installed':
    case 'disabled':
      return ['enable', 'upgrade', 'rollback', 'uninstall'];
    case 'enabled':
      return ['disable', 'upgrade', 'rollback', 'uninstall'];
    default:
      return [];
  }
}

export function extensionActionLabel(action: ExtensionAction): string {
  switch (action) {
    case 'enable':
      return '启用';
    case 'disable':
      return '禁用（Kill Switch）';
    case 'upgrade':
      return '升级';
    case 'rollback':
      return '回滚';
    case 'uninstall':
      return '卸载';
  }
}

// ---------------------------------------------------------------------------
// 错误码 → 中文提示（保留后端 message）
// ---------------------------------------------------------------------------

const EXTENSION_ERROR_HINTS: Record<string, string> = {
  VALIDATION_FAILED: '请求参数校验失败',
  VALIDATION_REQUIRED_FIELD: '缺少必填字段',
  VALIDATION_INVALID_FORMAT: '参数格式不正确',
  EXT_PACKAGE_INVALID: '扩展包无效（解包失败或 Manifest 校验未通过）',
  EXT_PACKAGE_SOURCE_INVALID: '扩展包来源不合法（路径、URL、ref 或 subdir 不在允许范围内）',
  EXT_UNSIGNED_NOT_ALLOWED: '服务端未开启允许未签名安装（EXTENSION_ALLOW_UNSIGNED=false）',
  EXT_PACKAGE_CHECKSUM_MISMATCH: '扩展包校验和与 Registry 记录不一致',
  EXT_PACKAGE_NOT_FOUND: 'Registry 中未找到对应的扩展或版本',
  EXT_SIGNATURE_REQUIRED: '该运行时类型必须提供有效签名（sidecar/wasm 默认要求签名）',
  EXT_SIGNATURE_INVALID: '扩展包签名无效，或未找到匹配的启用发布者公钥',
  EXT_PACKAGE_SOURCE_UNAVAILABLE: '扩展包来源暂不可用（git 不可用，或 Registry 未配置/不可读）',
  CONFLICT_STATE: '当前状态不允许该操作，请刷新列表后重试',
  CONFLICT_DUPLICATE: '已存在重复记录（同 plugin_id、同版本、重名公钥或重复指纹）',
  CONFLICT_NO_PREVIOUS_VERSION: '没有可回滚的上一版本',
  CONFLICT_IDEMPOTENCY: '重复请求与首次请求不一致，请刷新后重试',
  AUTH_UNAUTHENTICATED: '登录已失效，请重新登录',
  AUTH_FORBIDDEN: '当前账号没有执行该操作的权限（需要 extensions:install 或 extensions:manage）',
  NOT_FOUND: '资源不存在或已被删除',
};

/**
 * 把后端错误码映射为中文提示，并把后端 message 透出：
 * - 命中错误码：`中文提示：后端 message`（message 为空或与提示相同时只返回中文提示）；
 * - 未命中错误码：返回后端 message；message 也为空时返回 fallback。
 */
export function extensionErrorMessage(code: string | null | undefined, message?: string | null, fallback = '操作失败'): string {
  const key = typeof code === 'string' ? code.trim() : '';
  const hint = key ? EXTENSION_ERROR_HINTS[key] : undefined;
  const msg = typeof message === 'string' ? message.trim() : '';
  if (hint) {
    if (msg && msg !== hint && msg !== key) return `${hint}：${msg}`;
    return hint;
  }
  return msg || fallback;
}

// 从 api() 的 ApiResult 取出错误码/后端 message 并映射为中文提示（页面统一入口）。
export function extensionResultError<T>(r: ApiResult<T>, fallback = '操作失败'): string {
  const data = r && typeof r.data === 'object' && r.data !== null ? (r.data as { code?: unknown; message?: unknown }) : {};
  const code = typeof data.code === 'string' ? data.code : '';
  const msg = typeof data.message === 'string' ? data.message : r?.error ?? '';
  return extensionErrorMessage(code, msg, fallback);
}

// ---------------------------------------------------------------------------
// Manifest JSON 解析与安装请求构造
// ---------------------------------------------------------------------------

export interface ParsedManifest {
  manifest: Record<string, unknown>;
  id: string;
  name: string;
  version: string;
  runtimeType: string;
  capabilities: string[];
}

export type ManifestParseResult = { ok: true; value: ParsedManifest } | { ok: false; error: string };

/**
 * 解析并做轻量前置校验（必须在服务端通过 plugin.schema.json + 语义规则之前先拦截明显错误）：
 * - 必须是 JSON 对象；schemaVersion 必须为 "1"；
 * - id 为反向域名小写；version 为 SemVer；name 非空；
 * - runtime 为对象且 type ∈ remote|sidecar|wasm、entry 非空；
 * - capabilities 为非空字符串数组（去重后返回）。
 */
export function parseManifestText(text: string): ManifestParseResult {
  const raw = typeof text === 'string' ? text.trim() : '';
  if (!raw) return { ok: false, error: '请粘贴 Manifest JSON，或上传 plugin.json 文件' };
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch (err) {
    return { ok: false, error: `JSON 解析失败：${err instanceof Error ? err.message : String(err)}` };
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { ok: false, error: 'Manifest 必须是 JSON 对象' };
  }
  const m = parsed as Record<string, unknown>;
  if (m.schemaVersion === undefined) return { ok: false, error: 'Manifest 缺少字段 schemaVersion（必须为 "1"）' };
  if (m.schemaVersion !== '1') return { ok: false, error: 'schemaVersion 必须为 "1"' };

  const id = typeof m.id === 'string' ? m.id.trim() : '';
  if (!id) return { ok: false, error: 'Manifest 缺少字符串字段 id' };
  if (!PLUGIN_ID_PATTERN.test(id)) return { ok: false, error: 'id 必须是反向域名风格的小写标识（如 com.example.demo）' };

  const name = typeof m.name === 'string' ? m.name.trim() : '';
  if (!name) return { ok: false, error: 'Manifest 缺少字符串字段 name' };

  const version = typeof m.version === 'string' ? m.version.trim() : '';
  if (!version) return { ok: false, error: 'Manifest 缺少字符串字段 version' };
  if (!SEMVER_PATTERN.test(version)) return { ok: false, error: 'version 必须是合法 SemVer（如 1.0.0）' };

  const runtime = m.runtime;
  if (runtime === null || typeof runtime !== 'object' || Array.isArray(runtime)) {
    return { ok: false, error: 'Manifest 缺少 runtime 对象（需包含 type 与 entry）' };
  }
  const runtimeObj = runtime as Record<string, unknown>;
  const runtimeType = typeof runtimeObj.type === 'string' ? runtimeObj.type : '';
  if (!(EXTENSION_RUNTIME_TYPES as readonly string[]).includes(runtimeType)) {
    return { ok: false, error: 'runtime.type 只能为 remote、sidecar 或 wasm' };
  }
  if (typeof runtimeObj.entry !== 'string' || runtimeObj.entry.trim() === '') {
    return { ok: false, error: 'runtime.entry 不能为空' };
  }

  const capsRaw = m.capabilities;
  if (!Array.isArray(capsRaw) || capsRaw.length === 0) {
    return { ok: false, error: 'capabilities 必须是非空字符串数组' };
  }
  const capabilities: string[] = [];
  for (const cap of capsRaw) {
    if (typeof cap !== 'string' || cap.trim() === '') {
      return { ok: false, error: 'capabilities 必须是非空字符串数组' };
    }
    const t = cap.trim();
    if (!capabilities.includes(t)) capabilities.push(t);
  }

  return { ok: true, value: { manifest: m, id, name, version, runtimeType, capabilities } };
}

/**
 * 校验管理员勾选的授权能力集合（显式授权必须非空且 ⊆ Manifest capabilities）。
 * 返回 null 表示通过。
 */
export function validateGrantedSelection(all: readonly string[], selected: readonly string[]): string | null {
  if (selected.length === 0) return '至少需要授予一项能力';
  const unknown = selected.filter((c) => !all.includes(c));
  if (unknown.length > 0) return `所选能力不在 Manifest 声明中：${unknown.join(', ')}`;
  return null;
}

/**
 * 构造 ExtensionInstallRequest：
 * - manifest 为解析后的 JSON 对象；
 * - selectedCapabilities 为 null/undefined 或勾选了全部 capabilities 时省略 granted_capabilities（契约：省略时授予全部）；
 * - 仅勾选部分能力时显式提交子集；勾选为空时提交空数组让后端拒绝（绝不静默变成「全部授予」）。
 */
export function buildInstallRequest(
  parsed: Pick<ParsedManifest, 'manifest' | 'capabilities'>,
  selectedCapabilities?: readonly string[] | null,
  source?: string,
): ExtensionInstallRequest {
  const req: ExtensionInstallRequest = { manifest: parsed.manifest };
  const src = typeof source === 'string' ? source.trim() : '';
  if (src) req.source = src;
  if (selectedCapabilities !== undefined && selectedCapabilities !== null) {
    const unique = parsed.capabilities.filter((c) => selectedCapabilities.includes(c));
    if (unique.length < parsed.capabilities.length) req.granted_capabilities = unique;
  }
  return req;
}

// ---------------------------------------------------------------------------
// 包来源表单草稿：校验与请求体构造
// ---------------------------------------------------------------------------

export interface PackageSourceDraft {
  sourceType: ExtensionPackageSourceChoice;
  path: string;
  url: string;
  ref: string;
  subdir: string;
  id: string;
  version: string;
  // Market 在线来源（source_type=market）：market_listing_id 必填 UUID；market_version 可选 SemVer。
  marketListingId: string;
  marketVersion: string;
  allowUnsigned: boolean;
  signature: string;
  // 逗号或空白分隔的能力列表；留空表示省略 granted_capabilities。
  grantedCapabilities: string;
}

export function emptyPackageDraft(sourceType: ExtensionPackageSourceChoice = 'local_dir'): PackageSourceDraft {
  return {
    sourceType,
    path: '',
    url: '',
    ref: '',
    subdir: '',
    id: '',
    version: '',
    marketListingId: '',
    marketVersion: '',
    allowUnsigned: false,
    signature: '',
    grantedCapabilities: '',
  };
}

// 解析逗号/空白分隔的 capability 列表（去重、保序）。
export function parseCapabilityList(text: string): string[] {
  const out: string[] = [];
  for (const part of String(text ?? '').split(/[\s,，]+/)) {
    const t = part.trim();
    if (t && !out.includes(t)) out.push(t);
  }
  return out;
}

/**
 * 包来源表单前置校验（与 domain.ValidatePackageRequest 的规则对齐的轻量版本）：
 * 返回 null 表示通过；upload 来源的文件校验由上传函数负责。
 */
export function validatePackageDraft(draft: PackageSourceDraft): string | null {
  const src = draft.sourceType;
  if (src === 'local_dir' || src === 'zip_file') {
    if (!draft.path.trim()) {
      return src === 'local_dir'
        ? '请填写服务器上的本地目录绝对路径（须位于 EXTENSION_SOURCE_ROOTS 允许根内）'
        : '请填写服务器上的 ZIP 文件绝对路径（须位于 EXTENSION_SOURCE_ROOTS 允许根内）';
    }
  } else if (src === 'git') {
    if (!draft.url.trim()) {
      return '请填写 Git 仓库地址（https://、ssh://、git@、file:// 或允许根内本地绝对路径）';
    }
    const ref = draft.ref.trim();
    if (ref.startsWith('-')) return 'ref 不能以 - 开头（避免 git 选项注入）';
    if (ref.length > 200) return 'ref 不能超过 200 个字符';
    const sub = draft.subdir.trim();
    if (sub) {
      if (sub.startsWith('/') || sub.includes('\\')) return 'subdir 必须是干净的相对目录（禁止 ..、反斜杠和绝对路径）';
      const segments = sub.split('/');
      if (segments.some((seg) => seg === '' || seg === '.' || seg === '..')) {
        return 'subdir 必须是干净的相对目录（禁止 ..、反斜杠和绝对路径）';
      }
    }
  } else if (src === 'registry') {
    const id = draft.id.trim();
    if (!id) return '请填写 Registry 中的扩展 id（反向域名，如 com.example.demo）';
    if (!PLUGIN_ID_PATTERN.test(id)) return '扩展 id 必须是反向域名风格的小写标识（如 com.example.demo）';
    const ver = draft.version.trim();
    if (ver && !SEMVER_PATTERN.test(ver)) return 'version 必须是合法 SemVer（如 1.0.0），或留空选择最新版本';
  } else if (src === 'market') {
    const listingId = draft.marketListingId.trim();
    if (!listingId) return '请填写 Market 条目 ID（market_listing_id，UUID）';
    if (!isUuid(listingId)) return 'market_listing_id 必须是合法 UUID（可在「应用市场」页获取）';
    const marketVersion = draft.marketVersion.trim();
    if (marketVersion && !isSemVer(marketVersion)) {
      return 'market_version 必须是合法 SemVer（如 1.0.0），或留空选择兼容最高版本';
    }
  } else if (src !== 'upload') {
    return '未知的包来源类型';
  }
  const rawGranted = draft.grantedCapabilities.trim();
  if (rawGranted !== '' && parseCapabilityList(rawGranted).length === 0) {
    return 'granted_capabilities 格式不正确';
  }
  return null;
}

/**
 * 构造 POST /api/admin/v1/extension-packages（或 .../upgrade）请求体：
 * 契约 additionalProperties:false，因此只发送当前来源允许的字段：
 * - local_dir / zip_file：path；
 * - git：url + 可选 ref/subdir；
 * - registry：id + 可选 version；
 * - market：market_listing_id + 可选 market_version（复用 lib/market.ts 的 buildMarketPackageRequest）；
 * 公共可选字段：allow_unsigned（仅 true 时发送）、signature、granted_capabilities。
 * upload 来源走 multipart 上传端点，不调用本函数。
 */
export function buildPackageRequest(draft: PackageSourceDraft): ExtensionPackageRequest {
  const src = draft.sourceType;
  if (src === 'upload') {
    throw new Error('upload 来源使用 multipart 上传端点，不构造 JSON 请求体');
  }
  const req: ExtensionPackageRequest = { source_type: src };
  if (src === 'local_dir' || src === 'zip_file') {
    req.path = draft.path.trim();
  } else if (src === 'git') {
    req.url = draft.url.trim();
    const ref = draft.ref.trim();
    if (ref) req.ref = ref;
    const sub = draft.subdir.trim();
    if (sub) req.subdir = sub;
  } else if (src === 'registry') {
    req.id = draft.id.trim();
    const ver = draft.version.trim();
    if (ver) req.version = ver;
  } else if (src === 'market') {
    const market = buildMarketPackageRequest(draft.marketListingId, draft.marketVersion);
    if (market.market_listing_id) req.market_listing_id = market.market_listing_id;
    if (market.market_version) req.market_version = market.market_version;
  }
  if (draft.allowUnsigned) req.allow_unsigned = true;
  const sig = draft.signature.trim();
  if (sig) req.signature = sig;
  const granted = parseCapabilityList(draft.grantedCapabilities);
  if (granted.length > 0) req.granted_capabilities = granted;
  return req;
}

// 回滚请求体：granted_capabilities 为空时返回 undefined（契约允许空 body）。
export function buildRollbackRequest(grantedCapabilitiesText?: string | null): ExtensionRollbackRequest | undefined {
  const granted = parseCapabilityList(grantedCapabilitiesText ?? '');
  return granted.length > 0 ? { granted_capabilities: granted } : undefined;
}

// ---------------------------------------------------------------------------
// 发布者公钥表单
// ---------------------------------------------------------------------------

export interface PublisherKeyDraft {
  name: string;
  publicKeyPem: string;
}

export function emptyPublisherKeyDraft(): PublisherKeyDraft {
  return { name: '', publicKeyPem: '' };
}

// 客户端前置校验：name 1..100；PEM 必须是单一 PUBLIC KEY 块（Ed25519 PKIX），拒绝私钥。
export function validatePublisherKeyDraft(draft: PublisherKeyDraft): string | null {
  const name = draft.name.trim();
  if (!name) return '请输入公钥名称';
  if (name.length > 100) return '公钥名称不能超过 100 个字符';
  const pem = draft.publicKeyPem.trim();
  if (!pem) return '请粘贴 Ed25519 公钥 PEM';
  if (pem.includes('-----BEGIN PRIVATE KEY-----') || pem.includes('-----BEGIN OPENSSH PRIVATE KEY-----')) {
    return '请勿粘贴私钥；这里只接受 Ed25519 公钥 PEM';
  }
  if (!pem.includes('-----BEGIN PUBLIC KEY-----') || !pem.includes('-----END PUBLIC KEY-----')) {
    return '公钥必须是 PEM 格式（-----BEGIN PUBLIC KEY----- 与 -----END PUBLIC KEY-----）';
  }
  const begin = pem.indexOf('-----BEGIN PUBLIC KEY-----');
  const end = pem.indexOf('-----END PUBLIC KEY-----');
  if (begin === -1 || end === -1 || end < begin) return 'PEM 块顺序不正确';
  if (pem.indexOf('-----BEGIN PUBLIC KEY-----', begin + 1) !== -1) return '一次只能提交一个公钥 PEM 块';
  return null;
}

export function buildPublisherKeyRequest(draft: PublisherKeyDraft): ExtensionPublisherKeyRequest {
  return { name: draft.name.trim(), public_key_pem: draft.publicKeyPem.trim() };
}

// ---------------------------------------------------------------------------
// OAuth 授权助手：表单校验、PKCE（S256）与请求构造
// ---------------------------------------------------------------------------

export interface OAuthDraft {
  pluginId: string;
  redirectUri: string;
  scope: string;
  state: string;
}

// 与后端 domain.ParseScopes 对齐：按空白拆分并去重保序。
export function parseScopeList(scope: string): string[] {
  const out: string[] = [];
  for (const part of String(scope ?? '').split(/\s+/)) {
    const t = part.trim();
    if (t && !out.includes(t)) out.push(t);
  }
  return out;
}

// 与后端 domain.ValidateRedirectURI 对齐：绝对 URI；https；仅 localhost/127.0.0.1/::1 允许 http。
export function validateOAuthDraft(draft: OAuthDraft): string | null {
  const pluginId = draft.pluginId.trim();
  if (!pluginId) return '请输入 plugin_id';
  if (!PLUGIN_ID_PATTERN.test(pluginId)) return 'plugin_id 必须是反向域名风格的小写标识（如 com.example.demo）';
  const uri = draft.redirectUri.trim();
  if (!uri) return '请输入 redirect_uri';
  let parsed: URL;
  try {
    parsed = new URL(uri);
  } catch {
    return 'redirect_uri 必须是绝对 URI';
  }
  if (parsed.hostname === '') return 'redirect_uri 必须是绝对 URI';
  const host = parsed.hostname.toLowerCase();
  const isLocalhost = host === 'localhost' || host === '127.0.0.1' || host === '::1' || host === '[::1]';
  if (parsed.protocol !== 'https:' && !(parsed.protocol === 'http:' && isLocalhost)) {
    return 'redirect_uri 除 localhost 外必须使用 https';
  }
  if (parseScopeList(draft.scope).length === 0) return 'scope 至少包含一项能力（空格分隔）';
  const state = draft.state.trim();
  if (state.length < 8 || state.length > 200) return 'state 长度必须在 8..200 个字符之间';
  return null;
}

export function buildOAuthAuthorizeRequest(draft: OAuthDraft, codeChallenge: string): OAuthAuthorizeRequest {
  return {
    plugin_id: draft.pluginId.trim(),
    redirect_uri: draft.redirectUri.trim(),
    scope: parseScopeList(draft.scope).join(' '),
    state: draft.state.trim(),
    code_challenge: codeChallenge,
    code_challenge_method: 'S256',
  };
}

const BASE64URL_ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';

// 纯 JS 的 base64url（无 padding）编码：浏览器与 Node 行为一致，不依赖 Buffer/btoa。
export function base64UrlEncode(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i];
    const b1 = i + 1 < bytes.length ? bytes[i + 1] : undefined;
    const b2 = i + 2 < bytes.length ? bytes[i + 2] : undefined;
    out += BASE64URL_ALPHABET[b0 >> 2];
    out += BASE64URL_ALPHABET[((b0 & 0x03) << 4) | ((b1 ?? 0) >> 4)];
    if (b1 === undefined) break;
    out += BASE64URL_ALPHABET[((b1 & 0x0f) << 2) | ((b2 ?? 0) >> 6)];
    if (b2 === undefined) break;
    out += BASE64URL_ALPHABET[b2 & 0x3f];
  }
  return out;
}

export function randomBytes(length: number): Uint8Array {
  const size = Number.isFinite(length) && length > 0 ? Math.floor(length) : 0;
  const out = new Uint8Array(size);
  if (size === 0) return out;
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    crypto.getRandomValues(out);
    return out;
  }
  for (let i = 0; i < size; i++) out[i] = Math.floor(Math.random() * 256);
  return out;
}

// PKCE code_verifier：32 字节随机 → 43 字符 base64url（满足 43..128 约束）。
export function generateCodeVerifier(): string {
  return base64UrlEncode(randomBytes(32));
}

// OAuth state：16 字节随机 → 22 字符 base64url（满足 8..200 约束）。
export function generateOAuthState(): string {
  return base64UrlEncode(randomBytes(16));
}

// PKCE S256：BASE64URL(SHA256(ASCII(verifier)))。crypto.subtle 仅在安全上下文（HTTPS/localhost）可用。
export async function pkceChallengeS256(verifier: string): Promise<string> {
  const subtle = typeof crypto !== 'undefined' ? crypto.subtle : undefined;
  if (!subtle || typeof subtle.digest !== 'function') {
    throw new Error('当前环境不支持 WebCrypto（crypto.subtle 仅在 HTTPS 或 localhost 下可用）');
  }
  const data = new TextEncoder().encode(verifier);
  const digest = await subtle.digest('SHA-256', data);
  return base64UrlEncode(new Uint8Array(digest));
}

// ---------------------------------------------------------------------------
// 游标分页拼接去重（复用 pagination.ts 的 mergeUniquePage）
// ---------------------------------------------------------------------------

export function mergeExtensions(prev: readonly ExtensionInstallation[], incoming: readonly ExtensionInstallation[]): ExtensionInstallation[] {
  return mergeUniquePage(prev, incoming, (e) => e.id);
}

export function mergeExtensionVersions(prev: readonly ExtensionVersion[], incoming: readonly ExtensionVersion[]): ExtensionVersion[] {
  return mergeUniquePage(prev, incoming, (v) => v.id);
}

export function mergePublisherKeys(prev: readonly ExtensionPublisherKey[], incoming: readonly ExtensionPublisherKey[]): ExtensionPublisherKey[] {
  return mergeUniquePage(prev, incoming, (k) => k.id);
}

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

export interface ListExtensionsOptions {
  status?: ExtensionStatus | '';
  limit?: number;
  cursor?: string | null;
}

export async function listExtensions(opts: ListExtensionsOptions = {}): Promise<ApiResult<ExtensionInstallationList>> {
  const path = withQuery('/api/admin/v1/extensions', {
    status: opts.status || undefined,
    limit: opts.limit ?? 20,
    cursor: opts.cursor || undefined,
  });
  const r = await api<ExtensionInstallationList>(path);
  if (r.status === 200) {
    return { ...r, data: { items: r.data.items ?? [], next_cursor: normalizeNextCursor(r.data.next_cursor) } };
  }
  return r;
}

export async function getExtension(id: string): Promise<ApiResult<ExtensionInstallation>> {
  return api<ExtensionInstallation>(`/api/admin/v1/extensions/${encodeURIComponent(id)}`);
}

// 安装扩展（Manifest 直装）：POST /api/admin/v1/extensions，Idempotency-Key 必填。
export async function installExtension(req: ExtensionInstallRequest): Promise<ApiResult<ExtensionInstallation>> {
  return api<ExtensionInstallation>('/api/admin/v1/extensions', { method: 'POST', body: req, idem: true });
}

export async function enableExtension(id: string): Promise<ApiResult<ExtensionInstallation>> {
  return api<ExtensionInstallation>(`/api/admin/v1/extensions/${encodeURIComponent(id)}/enable`, { method: 'POST', idem: true });
}

export async function disableExtension(id: string): Promise<ApiResult<ExtensionInstallation>> {
  return api<ExtensionInstallation>(`/api/admin/v1/extensions/${encodeURIComponent(id)}/disable`, { method: 'POST', idem: true });
}

// 卸载扩展：契约返回 200 + ExtensionInstallation（status=uninstalled）；页面同时兼容 204 空响应。
export async function uninstallExtension(id: string): Promise<ApiResult<ExtensionInstallation>> {
  return api<ExtensionInstallation>(`/api/admin/v1/extensions/${encodeURIComponent(id)}`, { method: 'DELETE', idem: true });
}

export async function listExtensionWebhooks(id: string): Promise<ApiResult<ExtensionWebhookList>> {
  const r = await api<ExtensionWebhookList>(`/api/admin/v1/extensions/${encodeURIComponent(id)}/webhooks`);
  if (r.status === 200) {
    return { ...r, data: { items: Array.isArray(r.data.items) ? r.data.items : [] } };
  }
  return r;
}

// 从本地目录 / ZIP / Git / Registry 安装扩展包。
export async function installExtensionPackage(req: ExtensionPackageRequest): Promise<ApiResult<ExtensionPackageResult>> {
  return api<ExtensionPackageResult>('/api/admin/v1/extension-packages', { method: 'POST', body: req, idem: true });
}

export function validateExtensionPackageFile(file: { name?: string; size: number } | null | undefined): string | null {
  if (!file || typeof file.size !== 'number' || file.size <= 0) return '请选择要上传的扩展 ZIP 包（文件不能为空）';
  if (file.size > EXTENSION_PACKAGE_MAX_BYTES) {
    return `扩展包大小超过上限（${formatBytes(EXTENSION_PACKAGE_MAX_BYTES)} / 64 MiB）`;
  }
  return null;
}

export interface UploadExtensionPackageOptions {
  signature?: string;
  allowUnsigned?: boolean;
  token?: string | null;
}

/**
 * 上传 ZIP 包安装扩展（multipart/form-data）：
 * 直接 fetch（不经过 api()），字段 file（必填）、signature（可选）、allow_unsigned（仅 true 时发送）；
 * 不手动设置 Content-Type（交给浏览器/运行时生成 multipart boundary）；
 * 与 api() 一致携带 Authorization Bearer 与 Idempotency-Key（契约声明必填）。
 */
export async function uploadExtensionPackage(
  file: File,
  opts: UploadExtensionPackageOptions = {},
): Promise<ApiResult<ExtensionPackageResult>> {
  const precheck = validateExtensionPackageFile(file);
  if (precheck) return { status: 0, data: {} as ExtensionPackageResult, error: precheck };

  const form = new FormData();
  form.append('file', file, file.name || 'package.zip');
  const signature = (opts.signature ?? '').trim();
  if (signature) form.append('signature', signature);
  if (opts.allowUnsigned) form.append('allow_unsigned', 'true');

  const headers: Record<string, string> = { Accept: 'application/json' };
  const token = opts.token === undefined ? getAdminToken() : opts.token;
  if (token) headers['Authorization'] = `Bearer ${token}`;
  headers['Idempotency-Key'] = idemKey();

  let res: Response;
  try {
    res = await fetch(`${API_BASE}/api/admin/v1/extension-packages/upload`, {
      method: 'POST',
      headers,
      body: form,
      cache: 'no-store',
    });
  } catch {
    return { status: 0, data: {} as ExtensionPackageResult, error: '无法连接 API' };
  }
  const text = await res.text();
  let parsed: unknown = {};
  try {
    parsed = text ? JSON.parse(text) : {};
  } catch {
    parsed = { message: text };
  }
  const body = (parsed ?? {}) as { code?: string; message?: string };
  if (!res.ok) {
    if (res.status === 401) redirectToLogin();
    return { status: res.status, data: {} as ExtensionPackageResult, error: extensionErrorMessage(body.code, body.message) };
  }
  return { status: res.status, data: parsed as ExtensionPackageResult };
}

export async function upgradeExtension(id: string, req: ExtensionPackageRequest): Promise<ApiResult<ExtensionPackageResult>> {
  return api<ExtensionPackageResult>(`/api/admin/v1/extensions/${encodeURIComponent(id)}/upgrade`, {
    method: 'POST',
    body: req,
    idem: true,
  });
}

// 回滚：body 可选（契约允许空 body）；req 省略或 granted_capabilities 为空时不发送 body。
export async function rollbackExtension(id: string, req?: ExtensionRollbackRequest): Promise<ApiResult<ExtensionPackageResult>> {
  const granted = req?.granted_capabilities;
  const body = Array.isArray(granted) && granted.length > 0 ? { granted_capabilities: granted } : undefined;
  return api<ExtensionPackageResult>(`/api/admin/v1/extensions/${encodeURIComponent(id)}/rollback`, {
    method: 'POST',
    body,
    idem: true,
  });
}

export interface ListVersionsOptions {
  limit?: number;
  cursor?: string | null;
}

export async function listExtensionVersions(
  id: string,
  opts: ListVersionsOptions = {},
): Promise<ApiResult<ExtensionVersionList>> {
  const path = withQuery(`/api/admin/v1/extensions/${encodeURIComponent(id)}/versions`, {
    limit: opts.limit ?? 20,
    cursor: opts.cursor || undefined,
  });
  const r = await api<ExtensionVersionList>(path);
  if (r.status === 200) {
    return { ...r, data: { items: r.data.items ?? [], next_cursor: normalizeNextCursor(r.data.next_cursor) } };
  }
  return r;
}

export interface ListPublisherKeysOptions {
  limit?: number;
  cursor?: string | null;
}

export async function listPublisherKeys(opts: ListPublisherKeysOptions = {}): Promise<ApiResult<ExtensionPublisherKeyList>> {
  const path = withQuery('/api/admin/v1/extension-publisher-keys', {
    limit: opts.limit ?? 20,
    cursor: opts.cursor || undefined,
  });
  const r = await api<ExtensionPublisherKeyList>(path);
  if (r.status === 200) {
    return { ...r, data: { items: r.data.items ?? [], next_cursor: normalizeNextCursor(r.data.next_cursor) } };
  }
  return r;
}

export async function createPublisherKey(req: ExtensionPublisherKeyRequest): Promise<ApiResult<ExtensionPublisherKey>> {
  return api<ExtensionPublisherKey>('/api/admin/v1/extension-publisher-keys', { method: 'POST', body: req, idem: true });
}

// 吊销公钥：幂等，重复吊销仍返回 200 + 原记录（status=revoked）。
export async function revokePublisherKey(keyId: string): Promise<ApiResult<ExtensionPublisherKey>> {
  return api<ExtensionPublisherKey>(`/api/admin/v1/extension-publisher-keys/${encodeURIComponent(keyId)}`, {
    method: 'DELETE',
    idem: true,
  });
}

// OAuth 授权助手：管理员批准 Remote App 授权（POST /api/ext/v1/oauth/authorize，Idempotency-Key 必填）。
export async function authorizeExtensionOAuth(req: OAuthAuthorizeRequest): Promise<ApiResult<OAuthAuthorizeResponse>> {
  return api<OAuthAuthorizeResponse>('/api/ext/v1/oauth/authorize', { method: 'POST', body: req, idem: true });
}
