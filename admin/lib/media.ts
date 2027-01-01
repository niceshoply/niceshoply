// 媒体库纯函数与 API 封装（/api/admin/v1/media/assets）。
// spec: UC-ADMIN-002
import { api, API_BASE, getAdminToken, setAdminToken, type ApiResult } from './api';
import { mergeUniquePage, normalizeNextCursor, withQuery, type PageResponse } from './pagination';

export const MEDIA_ALLOWED_TYPES = ['image/jpeg', 'image/png', 'image/webp', 'image/gif'] as const;
export const MEDIA_ACCEPT = MEDIA_ALLOWED_TYPES.join(',');
// 与后端 MediaMaxBytes 默认值保持一致：10 MiB。
export const DEFAULT_MEDIA_MAX_BYTES = 10 * 1024 * 1024;

// parseMediaMaxBytes 解析 NEXT_PUBLIC_MEDIA_MAX_BYTES（字节）：仅接受正的十进制整数；空/非法/非正数回退默认 10 MiB。
export function parseMediaMaxBytes(raw: string | number | null | undefined): number {
  if (typeof raw === 'number') {
    return Number.isSafeInteger(raw) && raw > 0 ? raw : DEFAULT_MEDIA_MAX_BYTES;
  }
  if (typeof raw !== 'string') return DEFAULT_MEDIA_MAX_BYTES;
  const trimmed = raw.trim();
  if (!/^[0-9]+$/.test(trimmed)) return DEFAULT_MEDIA_MAX_BYTES;
  const n = Number(trimmed);
  return Number.isSafeInteger(n) && n > 0 ? n : DEFAULT_MEDIA_MAX_BYTES;
}

// 前端媒体上传大小上限：构建期由 NEXT_PUBLIC_MEDIA_MAX_BYTES 注入（Next.js 内联到客户端包），默认 10 MiB；
// deploy/compose.yaml 将 MEDIA_MAX_BYTES 作为 admin 构建参数传入，与后端 MediaMaxBytes 同源。
export const MEDIA_MAX_BYTES = parseMediaMaxBytes(process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES);

export interface MediaAsset {
  id: string;
  filename: string;
  content_type: string;
  size_bytes: number;
  sha256: string;
  width?: number | null;
  height?: number | null;
  url: string;
  created_at: string;
}

export type MediaListResponse = PageResponse<MediaAsset>;

export interface MediaFileLike {
  name?: string;
  type: string;
  size: number;
}

export function isAllowedMediaType(type: string): boolean {
  return (MEDIA_ALLOWED_TYPES as readonly string[]).includes(type);
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '—';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

// 客户端上传前置校验（实际类型仍由服务端按内容魔数判定）；返回 null 表示通过。
export function validateMediaFile(
  file: MediaFileLike,
  opts: { maxBytes?: number; allowedTypes?: readonly string[] } = {},
): string | null {
  const maxBytes = opts.maxBytes ?? MEDIA_MAX_BYTES;
  const allowed = opts.allowedTypes ?? MEDIA_ALLOWED_TYPES;
  if (!Number.isFinite(file.size) || file.size <= 0) return '文件为空，请选择有效的图片文件';
  if (!allowed.includes(file.type)) return '仅支持 JPEG / PNG / WebP / GIF 图片';
  if (file.size > maxBytes) return `文件大小超过上限（${formatBytes(maxBytes)}），请压缩后重试`;
  return null;
}

export function mergeMediaAssets(prev: readonly MediaAsset[], incoming: readonly MediaAsset[]): MediaAsset[] {
  return mergeUniquePage(prev, incoming, (a) => a.id);
}

// 列表/删除错误映射：保留后端 message，补充常见状态的中文说明。
export function mediaErrorMessage(r: { status: number; error?: string }, fallback = '操作失败'): string {
  if (r.status === 401) return '登录已失效，请重新登录';
  if (r.status === 403) return '当前账号没有媒体库权限（需要 media:write）';
  if (r.error) return r.error;
  return fallback;
}

// 上传失败错误映射：把后端校验信息翻译为中文提示，保留未知错误的后端 message。
export function mapUploadError(status: number, body?: { code?: string; message?: string } | null): string {
  const code = body?.code ?? '';
  const message = body?.message ?? '';
  if (status === 401) return '登录已失效，请重新登录';
  if (status === 403) return '当前账号没有媒体库权限（需要 media:write）';
  if (status === 413 || /exceeds maximum size/i.test(message)) return `文件大小超过上限（${formatBytes(MEDIA_MAX_BYTES)}）`;
  if (status === 400) {
    if (code === 'VALIDATION_REQUIRED_FIELD') return '缺少文件字段或文件为空';
    if (/unsupported media type|invalid image data|malformed multipart/i.test(message)) {
      return '仅支持有效的 JPEG / PNG / WebP / GIF 图片（服务端按文件内容识别）';
    }
    return message ? `上传失败：${message}` : '上传失败：文件校验未通过';
  }
  return message ? `上传失败：${message}` : `上传失败（${status}）`;
}

// 401 统一处理：清除本地管理员 token 并跳转登录页。
export function redirectToLogin(): void {
  setAdminToken(null);
  if (typeof window !== 'undefined' && window.location) {
    window.location.href = '/login';
  }
}

export interface UploadMediaOptions {
  token?: string | null;
}

// 上传媒体资产：直接用 fetch 发送 FormData（不手动设置 Content-Type，交给浏览器生成 multipart boundary）。
export async function uploadMediaAsset(file: File, opts: UploadMediaOptions = {}): Promise<ApiResult<MediaAsset>> {
  const precheck = validateMediaFile(file);
  if (precheck) return { status: 0, data: {} as MediaAsset, error: precheck };
  const form = new FormData();
  form.append('file', file, file.name || 'image');
  const headers: Record<string, string> = { Accept: 'application/json' };
  const token = opts.token === undefined ? getAdminToken() : opts.token;
  if (token) headers['Authorization'] = `Bearer ${token}`;
  let res: Response;
  try {
    res = await fetch(`${API_BASE}/api/admin/v1/media/assets`, {
      method: 'POST',
      headers,
      body: form,
      cache: 'no-store',
    });
  } catch {
    return { status: 0, data: {} as MediaAsset, error: '无法连接 API' };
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
    return { status: res.status, data: {} as MediaAsset, error: mapUploadError(res.status, body) };
  }
  return { status: res.status, data: parsed as MediaAsset };
}

export async function listMediaAssets(opts: { limit?: number; cursor?: string | null } = {}): Promise<ApiResult<MediaListResponse>> {
  const path = withQuery('/api/admin/v1/media/assets', { limit: opts.limit ?? 20, cursor: opts.cursor || undefined });
  const r = await api<MediaListResponse>(path);
  if (r.status === 200) {
    return { ...r, data: { items: r.data.items ?? [], next_cursor: normalizeNextCursor(r.data.next_cursor) } };
  }
  return r;
}

export async function getMediaAsset(id: string): Promise<ApiResult<MediaAsset>> {
  return api<MediaAsset>(`/api/admin/v1/media/assets/${encodeURIComponent(id)}`);
}

export async function deleteMediaAsset(id: string): Promise<ApiResult<Record<string, never>>> {
  return api<Record<string, never>>(`/api/admin/v1/media/assets/${encodeURIComponent(id)}`, { method: 'DELETE', idem: true });
}
