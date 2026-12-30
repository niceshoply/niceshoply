// 管理端 API 客户端：统一携带 API base、管理员 Bearer token 与 Idempotency-Key。
export const API_BASE = process.env.NEXT_PUBLIC_API_BASE_URL ?? 'http://localhost:8080';
export type Json = Record<string, unknown>;
export interface ApiResult<T = Json> { status: number; data: T; error?: string }

const TOKEN_KEY = 'niceshoply.admin_token';
export function getAdminToken(): string | null {
  if (typeof window === 'undefined') return null;
  try { return window.localStorage.getItem(TOKEN_KEY); } catch { return null; }
}
export function setAdminToken(t: string | null): void {
  try { if (t) window.localStorage.setItem(TOKEN_KEY, t); else window.localStorage.removeItem(TOKEN_KEY); } catch { /* ignore */ }
}
export function idemKey(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  return `${Date.now()}-${Math.random().toString(16).slice(2)}-${Math.random().toString(16).slice(2)}`;
}
export async function api<T = Json>(path: string, opts: { method?: string; body?: unknown; idem?: boolean; token?: string | null } = {}): Promise<ApiResult<T>> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  const token = opts.token === undefined ? getAdminToken() : opts.token;
  if (token) headers['Authorization'] = `Bearer ${token}`;
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
  if (opts.idem) headers['Idempotency-Key'] = idemKey();
  const res = await fetch(`${API_BASE}${path}`, {
    method: opts.method ?? 'GET', headers,
    body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    cache: 'no-store',
  });
  const text = await res.text();
  let data: unknown = {};
  try { data = text ? JSON.parse(text) : {}; } catch { data = { message: text }; }
  const obj = data as Json;
  if (!res.ok) {
    if (res.status === 401 && path !== '/api/admin/v1/auth/login') { setAdminToken(null); }
    return { status: res.status, data: obj as T, error: typeof obj.message === 'string' ? obj.message : `请求失败（${res.status}）` };
  }
  return { status: res.status, data: data as T };
}
export function money(m: unknown): string {
  const mm = (m ?? {}) as { amount_minor?: number; currency?: string };
  const minor = typeof mm.amount_minor === 'number' ? mm.amount_minor : 0;
  const cur = mm.currency ?? 'USD';
  try { return new Intl.NumberFormat('zh-CN', { style: 'currency', currency: cur }).format(minor / 100); } catch { return `${(minor / 100).toFixed(2)} ${cur}`; }
}
