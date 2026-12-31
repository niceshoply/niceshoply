// 主题管理纯函数与 API 封装（/api/admin/v1/themes*，权限 themes:manage）。
// spec: UC-ADMIN-005
// 本模块不依赖 React/DOM，可在 Node 单测中直接调用；JSON 请求统一复用 ./api 的 api() 客户端，
// multipart 发布复用 ./extensions 的 uploadExtensionPackage 范式（直接 fetch + FormData）。
import { api, API_BASE, getAdminToken, idemKey, type ApiResult } from './api';
import { mergeUniquePage, normalizeNextCursor, withQuery } from './pagination';
import { formatBytes, redirectToLogin } from './media';

// ---------------------------------------------------------------------------
// 类型（与 niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml 对齐）
// ---------------------------------------------------------------------------

export interface ThemeSummary {
  id: string;
  theme_key: string;
  name: string;
  vendor: string;
  active_version: string | null;
  previous_version: string | null;
  preview_version: string | null;
  version_count: number;
  updated_at: string;
}

export interface ThemeVersion {
  id: string;
  theme_id: string;
  theme_key: string;
  version: string;
  checksum: string;
  file_count: number;
  size_bytes: number;
  created_at: string;
  created_by: string | null;
}

export interface ThemePointer {
  theme_id: string;
  theme_key: string;
  version: string;
  version_id: string;
  checksum: string;
  settings_data: Record<string, unknown>;
  updated_at: string;
  updated_by: string | null;
}

export interface ThemePointers {
  active: ThemePointer | null;
  previous: ThemePointer | null;
  preview: ThemePointer | null;
}

export interface ThemeDetail {
  theme: ThemeSummary;
  versions: ThemeVersion[];
  pointers: ThemePointers;
}

export interface ThemeList {
  items: ThemeSummary[];
  next_cursor: string | null;
}

export interface ThemeVersionRequest {
  version: string;
  settings_data?: Record<string, unknown>;
}

export interface ThemeRollbackRequest {
  settings_data?: Record<string, unknown>;
}

// 错误响应里的字段级明细（契约 ErrorDetail：field 可选、reason 必填）。
export interface ThemeErrorDetail {
  field?: string;
  reason: string;
}

export const THEME_SLOTS = ['active', 'previous', 'preview'] as const;
export type ThemeSlot = (typeof THEME_SLOTS)[number];

// 与后端 domain.MaxUploadBytes 保持一致：主题 ZIP ≤ 15 MiB。
export const THEME_PACKAGE_MAX_BYTES = 15 * 1024 * 1024;

// ---------------------------------------------------------------------------
// 槽位文案、徽标与指针展示
// ---------------------------------------------------------------------------

export function themeSlotLabel(slot: ThemeSlot | string): string {
  switch (slot) {
    case 'active':
      return '当前生效（active）';
    case 'previous':
      return '上一版本（previous）';
    case 'preview':
      return '预览中（preview）';
    default:
      return slot;
  }
}

// 槽位徽标样式类：复用 globals.css 的 .badge 系列（active 绿、previous 蓝、preview 琥珀）。
export function themeSlotBadgeClass(slot: ThemeSlot | string): string {
  switch (slot) {
    case 'active':
      return 'badge';
    case 'previous':
      return 'badge badge-info';
    case 'preview':
      return 'badge badge-warn';
    default:
      return 'badge badge-muted';
  }
}

// 槽位指针的展示文本：`theme_key@version`；未设置槽位返回「未设置」。
export function pointerBadge(pointer: ThemePointer | null | undefined): string {
  if (!pointer) return '未设置';
  return `${pointer.theme_key}@${pointer.version}`;
}

// 仅当 previous 槽位存在时才可回滚（与后端 Rollback 的 CONFLICT_NO_PREVIOUS_VERSION 判定一致）。
export function canRollback(pointers: ThemePointers | null | undefined): boolean {
  return Boolean(pointers && pointers.previous);
}

// 规范化后端返回的三槽位指针：缺失/未声明槽位统一为 null。
export function normalizePointers(raw: Partial<ThemePointers> | null | undefined): ThemePointers {
  return {
    active: raw?.active ?? null,
    previous: raw?.previous ?? null,
    preview: raw?.preview ?? null,
  };
}

/**
 * 计算某个版本当前命中的槽位标记（按 active → previous → preview 顺序）：
 * 仅当指针的 theme_id 与 version 都与版本行一致时命中，避免不同主题同版本号互相误标。
 */
export function versionSlotMarks(
  version: Pick<ThemeVersion, 'theme_id' | 'version'>,
  pointers: ThemePointers | null | undefined,
): ThemeSlot[] {
  const marks: ThemeSlot[] = [];
  if (!pointers || !version) return marks;
  for (const slot of THEME_SLOTS) {
    const p = pointers[slot];
    if (p && p.theme_id === version.theme_id && p.version === version.version) {
      marks.push(slot);
    }
  }
  return marks;
}

// checksum 简写：保留 `sha256:` 前缀并截断 hex 前 hexChars 位；空值返回「—」。
export function shortChecksum(checksum: string | null | undefined, hexChars = 12): string {
  const raw = typeof checksum === 'string' ? checksum.trim() : '';
  if (!raw) return '—';
  const limit = Number.isFinite(hexChars) && hexChars > 0 ? Math.floor(hexChars) : 12;
  const prefix = 'sha256:';
  if (raw.startsWith(prefix)) {
    const hex = raw.slice(prefix.length);
    if (hex.length <= limit) return raw;
    return `${prefix}${hex.slice(0, limit)}…`;
  }
  if (raw.length <= limit) return raw;
  return `${raw.slice(0, limit)}…`;
}

// settings_data 快照的折叠展示文本（格式化 JSON）；非对象或序列化失败时回退 `{}`。
export function formatSettingsData(settings: unknown): string {
  if (settings === null || typeof settings !== 'object' || Array.isArray(settings)) return '{}';
  try {
    return JSON.stringify(settings, null, 2) ?? '{}';
  } catch {
    return '{}';
  }
}

// ---------------------------------------------------------------------------
// 版本排序与状态文案
// ---------------------------------------------------------------------------

// 按契约顺序排序：created_at DESC, id DESC；返回新数组，不修改入参。
export function sortThemeVersions(versions: readonly ThemeVersion[]): ThemeVersion[] {
  return [...versions].sort((a, b) => {
    const ta = Date.parse(a.created_at);
    const tb = Date.parse(b.created_at);
    const va = Number.isNaN(ta) ? 0 : ta;
    const vb = Number.isNaN(tb) ? 0 : tb;
    if (vb !== va) return vb - va;
    if (a.id === b.id) return 0;
    return b.id > a.id ? 1 : -1;
  });
}

// 发布成功提示：201 新发布 / 200 同版本同 checksum 幂等返回。
export function publishResultMessage(
  status: number,
  version: Pick<ThemeVersion, 'theme_key' | 'version'>,
): string {
  const ref = `${version?.theme_key ?? ''}@${version?.version ?? ''}`;
  if (status === 201) return `已发布 ${ref}`;
  if (status === 200) return `版本已存在（幂等）：${ref}`;
  return `发布完成（HTTP ${status}）：${ref}`;
}

// ---------------------------------------------------------------------------
// 错误码 → 中文提示（保留后端 message；VALIDATION_FAILED 把 details 拼成字段清单）
// ---------------------------------------------------------------------------

const THEME_ERROR_HINTS: Record<string, string> = {
  VALIDATION_FAILED: '请求参数校验失败',
  VALIDATION_REQUIRED_FIELD: '缺少必填字段',
  VALIDATION_INVALID_FORMAT: '参数格式不正确',
  NOT_FOUND: '主题或版本不存在（可能已删除或不属于当前租户）',
  CONFLICT_DUPLICATE: '同一主题版本已存在但内容不同（checksum 不一致），请提升版本号后重新发布',
  CONFLICT_NO_PREVIOUS_VERSION: '没有可回滚的上一版本（previous 槽位为空）',
  CONFLICT_IDEMPOTENCY: '重复请求与首次请求不一致，请刷新后重试',
  THEME_CHECKSUM_MISMATCH: '主题版本文件校验和不一致（对象存储内容缺失或被篡改），已取消操作',
  THEME_STORAGE_UNAVAILABLE: '主题存储暂不可用，请稍后重试',
  AUTH_UNAUTHENTICATED: '登录已失效，请重新登录',
  AUTH_TOKEN_EXPIRED: '登录已失效，请重新登录',
  AUTH_FORBIDDEN: '当前账号没有主题管理权限（需要 themes:manage）',
};

// 把后端 details（ErrorDetail[] / 字符串数组）规范化为 `field: reason` 行列表。
export function formatThemeErrorDetails(details: unknown): string[] {
  if (!Array.isArray(details)) return [];
  const out: string[] = [];
  for (const item of details) {
    if (typeof item === 'string') {
      const text = item.trim();
      if (text) out.push(text);
      continue;
    }
    if (item && typeof item === 'object') {
      const d = item as { field?: unknown; reason?: unknown; message?: unknown };
      const field = typeof d.field === 'string' ? d.field.trim() : '';
      const reason =
        typeof d.reason === 'string'
          ? d.reason.trim()
          : typeof d.message === 'string'
            ? d.message.trim()
            : '';
      if (field && reason) out.push(`${field}: ${reason}`);
      else if (reason) out.push(reason);
      else if (field) out.push(field);
    }
  }
  return out;
}

/**
 * 把主题管理错误码映射为中文提示，并保留后端 message 与 details：
 * - 命中错误码：`中文提示（details 字段清单）：后端 message`（无 details 则无括号段；
 *   message 为空或与提示/错误码相同时只返回中文提示段）；
 * - 未命中错误码：后端 message，其次 details 字段清单，最后 fallback；
 * - 默认 fallback 为「操作失败」。
 */
export function themeErrorMessage(
  code: string | null | undefined,
  message?: string | null,
  details?: unknown,
  fallback = '操作失败',
): string {
  const key = typeof code === 'string' ? code.trim() : '';
  const hint = key ? THEME_ERROR_HINTS[key] : undefined;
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
export function themeResultError<T>(r: ApiResult<T>, fallback = '操作失败'): string {
  const data =
    r && typeof r.data === 'object' && r.data !== null
      ? (r.data as { code?: unknown; message?: unknown; details?: unknown })
      : {};
  const code = typeof data.code === 'string' ? data.code : '';
  const msg = typeof data.message === 'string' ? data.message : r?.error ?? '';
  return themeErrorMessage(code, msg, data.details, fallback);
}

// ---------------------------------------------------------------------------
// settings_data 输入解析与请求体构造
// ---------------------------------------------------------------------------

export type SettingsDataParseResult =
  | { ok: true; value: Record<string, unknown> | undefined }
  | { ok: false; error: string };

/**
 * 解析 settings_data 文本输入：
 * - 空串/纯空白 → `{ok:true, value: undefined}`（请求中省略该字段）；
 * - 合法 JSON 对象 → `{ok:true, value: object}`；
 * - 非法 JSON / 非对象（数组、null、标量）→ 中文错误提示。
 */
export function parseSettingsDataInput(text: string): SettingsDataParseResult {
  const raw = typeof text === 'string' ? text.trim() : '';
  if (!raw) return { ok: true, value: undefined };
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch (err) {
    return {
      ok: false,
      error: `settings_data 不是合法的 JSON：${err instanceof Error ? err.message : String(err)}`,
    };
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { ok: false, error: 'settings_data 必须是 JSON 对象（例如 {"logo":"/media/logo.png"}）' };
  }
  return { ok: true, value: parsed as Record<string, unknown> };
}

// 构造 ThemeVersionRequest：settings_data 仅在已提供时发送（省略 = 后端写入 `{}`）。
export function buildThemeVersionRequest(
  version: string,
  settingsData?: Record<string, unknown>,
): ThemeVersionRequest {
  const req: ThemeVersionRequest = { version: version.trim() };
  if (settingsData !== undefined) req.settings_data = settingsData;
  return req;
}

// 构造 ThemeRollbackRequest：无 settings_data 时返回 undefined（空 body 回滚，恢复 previous 快照）。
export function buildThemeRollbackRequest(
  settingsData?: Record<string, unknown>,
): ThemeRollbackRequest | undefined {
  return settingsData !== undefined ? { settings_data: settingsData } : undefined;
}

// ---------------------------------------------------------------------------
// 发布文件前置校验与列表拼接
// ---------------------------------------------------------------------------

// 与后端限制一致的客户端前置校验：非空、.zip 扩展名、≤ 15 MiB；返回 null 表示通过。
export function validateThemePackageFile(file: { name?: string; size: number } | null | undefined): string | null {
  if (!file || typeof file.size !== 'number' || file.size <= 0) {
    return '请选择要上传的主题 ZIP 包（文件不能为空）';
  }
  const name = typeof file.name === 'string' ? file.name.trim() : '';
  if (!/\.zip$/i.test(name)) return '仅支持 .zip 格式的主题包';
  if (file.size > THEME_PACKAGE_MAX_BYTES) {
    return `主题包大小超过上限（${formatBytes(THEME_PACKAGE_MAX_BYTES)} / 15 MiB）`;
  }
  return null;
}

export function mergeThemes(prev: readonly ThemeSummary[], incoming: readonly ThemeSummary[]): ThemeSummary[] {
  return mergeUniquePage(prev, incoming, (t) => t.id);
}

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

export interface ListThemesOptions {
  limit?: number;
  cursor?: string | null;
}

// 主题列表：GET /api/admin/v1/themes?limit=&cursor=，next_cursor 空串/null 归一为 null。
export async function listThemes(opts: ListThemesOptions = {}): Promise<ApiResult<ThemeList>> {
  const path = withQuery('/api/admin/v1/themes', {
    limit: opts.limit ?? 20,
    cursor: opts.cursor || undefined,
  });
  const r = await api<ThemeList>(path);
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

// 当前主题指针状态：GET /api/admin/v1/themes/state。
export async function getThemeState(): Promise<ApiResult<ThemePointers>> {
  const r = await api<ThemePointers>('/api/admin/v1/themes/state');
  if (r.status === 200) {
    return { ...r, data: normalizePointers(r.data) };
  }
  return r;
}

// 主题详情：GET /api/admin/v1/themes/{themeId}。
export async function getTheme(themeId: string): Promise<ApiResult<ThemeDetail>> {
  const r = await api<ThemeDetail>(`/api/admin/v1/themes/${encodeURIComponent(themeId)}`);
  if (r.status === 200) {
    return {
      ...r,
      data: {
        theme: r.data.theme,
        versions: Array.isArray(r.data.versions) ? r.data.versions : [],
        pointers: normalizePointers(r.data.pointers),
      },
    };
  }
  return r;
}

export interface PublishThemeOptions {
  token?: string | null;
}

/**
 * 发布主题版本包（multipart/form-data，字段仅 file）：
 * 直接 fetch（不经过 api()），携带 Bearer 与 Idempotency-Key，不手动设置 Content-Type
 * （交给浏览器/运行时生成 multipart boundary）；成功返回 201（新发布）或 200（幂等返回既有版本）。
 */
export async function publishTheme(file: File, opts: PublishThemeOptions = {}): Promise<ApiResult<ThemeVersion>> {
  const precheck = validateThemePackageFile(file);
  if (precheck) return { status: 0, data: {} as ThemeVersion, error: precheck };

  const form = new FormData();
  form.append('file', file, file.name || 'theme.zip');

  const headers: Record<string, string> = { Accept: 'application/json' };
  const token = opts.token === undefined ? getAdminToken() : opts.token;
  if (token) headers['Authorization'] = `Bearer ${token}`;
  headers['Idempotency-Key'] = idemKey();

  let res: Response;
  try {
    res = await fetch(`${API_BASE}/api/admin/v1/themes`, {
      method: 'POST',
      headers,
      body: form,
      cache: 'no-store',
    });
  } catch {
    return { status: 0, data: {} as ThemeVersion, error: '无法连接 API' };
  }
  const text = await res.text();
  let parsed: unknown = {};
  try {
    parsed = text ? JSON.parse(text) : {};
  } catch {
    parsed = { message: text };
  }
  const body = (parsed ?? {}) as { code?: string; message?: string; details?: unknown };
  if (!res.ok) {
    if (res.status === 401) redirectToLogin();
    const error = themeErrorMessage(body.code, body.message, body.details);
    // 失败时把错误响应体保留在 data 中，页面可继续通过 themeResultError 读取 details。
    return { status: res.status, data: parsed as ThemeVersion, error };
  }
  return { status: res.status, data: parsed as ThemeVersion };
}

// 预览指定版本：POST /api/admin/v1/themes/{themeId}/preview（只改 preview 槽位）。
export async function previewTheme(themeId: string, req: ThemeVersionRequest): Promise<ApiResult<ThemePointers>> {
  const r = await api<ThemePointers>(`/api/admin/v1/themes/${encodeURIComponent(themeId)}/preview`, {
    method: 'POST',
    body: req,
    idem: true,
  });
  if (r.status === 200) {
    return { ...r, data: normalizePointers(r.data) };
  }
  return r;
}

// 激活指定版本：POST /api/admin/v1/themes/{themeId}/activate（旧 active 转入 previous）。
export async function activateTheme(themeId: string, req: ThemeVersionRequest): Promise<ApiResult<ThemePointers>> {
  const r = await api<ThemePointers>(`/api/admin/v1/themes/${encodeURIComponent(themeId)}/activate`, {
    method: 'POST',
    body: req,
    idem: true,
  });
  if (r.status === 200) {
    return { ...r, data: normalizePointers(r.data) };
  }
  return r;
}

/**
 * 回滚到上一激活版本：POST /api/admin/v1/themes/rollback。
 * 请求体可省略（空 body，不发送 Content-Type）；提供 settings_data 时发送 `{settings_data}`。
 */
export async function rollbackTheme(req?: ThemeRollbackRequest): Promise<ApiResult<ThemePointers>> {
  const settings = req && req.settings_data !== undefined ? req.settings_data : undefined;
  const body = settings !== undefined ? { settings_data: settings } : undefined;
  const r = await api<ThemePointers>('/api/admin/v1/themes/rollback', {
    method: 'POST',
    body,
    idem: true,
  });
  if (r.status === 200) {
    return { ...r, data: normalizePointers(r.data) };
  }
  return r;
}
