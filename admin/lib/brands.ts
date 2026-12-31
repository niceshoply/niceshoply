// 品牌管理纯函数与 API 封装（/api/admin/v1/brands）。
// spec: UC-ADMIN-001
import { api, type ApiResult } from './api';
import { mergeUniquePage, normalizeNextCursor, withQuery, type PageResponse } from './pagination';

export type BrandStatus = 'active' | 'hidden';
export const BRAND_STATUSES: readonly BrandStatus[] = ['active', 'hidden'];
export const BRAND_HANDLE_PATTERN = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export interface Brand {
  id: string;
  handle: string;
  name: string;
  description?: string;
  logo_url?: string;
  status: BrandStatus;
  seo_title?: string;
  seo_description?: string;
  created_at: string;
  updated_at: string;
}

export interface BrandInput {
  handle: string;
  name: string;
  description?: string;
  logo_url?: string;
  status?: BrandStatus;
  seo_title?: string;
  seo_description?: string;
}

// PATCH 部分更新：仅包含需要变更的字段；可选文本字段传空字符串表示清空（后端存 NULL）。
export type BrandPatch = Partial<BrandInput>;

export type BrandListResponse = PageResponse<Brand>;

// 表单草稿：所有字段统一为字符串，便于受控表单编辑。
export interface BrandDraft {
  handle: string;
  name: string;
  description: string;
  logo_url: string;
  status: BrandStatus;
  seo_title: string;
  seo_description: string;
}

export function emptyBrandDraft(): BrandDraft {
  return { handle: '', name: '', description: '', logo_url: '', status: 'active', seo_title: '', seo_description: '' };
}

export function brandToDraft(brand: Brand): BrandDraft {
  return {
    handle: brand.handle ?? '',
    name: brand.name ?? '',
    description: brand.description ?? '',
    logo_url: brand.logo_url ?? '',
    status: brand.status === 'hidden' ? 'hidden' : 'active',
    seo_title: brand.seo_title ?? '',
    seo_description: brand.seo_description ?? '',
  };
}

export function brandStatusLabel(status: string): string {
  if (status === 'active') return '公开';
  if (status === 'hidden') return '隐藏';
  return status;
}

// 与后端 domain.ValidBrandHandle / ValidBrandName 对齐的前置校验；返回 null 表示通过。
export function validateBrandDraft(draft: BrandDraft): string | null {
  const handle = draft.handle.trim();
  if (!handle) return '请输入 Handle';
  if (handle.length > 120) return 'Handle 不能超过 120 个字符';
  if (!BRAND_HANDLE_PATTERN.test(handle)) return 'Handle 只能包含小写字母、数字和连字符，且不能以连字符开头或结尾';
  const name = draft.name.trim();
  if (!name) return '请输入品牌名称';
  if (name.length > 120) return '品牌名称不能超过 120 个字符';
  if (draft.description.length > 2000) return '品牌描述不能超过 2000 个字符';
  const logo = draft.logo_url.trim();
  if (logo.length > 500) return 'Logo 地址不能超过 500 个字符';
  if (logo && !/^(https?:\/\/|\/)/.test(logo)) return 'Logo 地址须以 http(s):// 或 / 开头';
  if (draft.seo_title.length > 200) return 'SEO 标题不能超过 200 个字符';
  if (draft.seo_description.length > 500) return 'SEO 描述不能超过 500 个字符';
  if (draft.status !== 'active' && draft.status !== 'hidden') return '状态只能为 active 或 hidden';
  return null;
}

// 创建请求体：必填字段去空白，可选文本为空时省略（请求精简，后端按缺省 NULL 处理）。
export function buildBrandCreatePayload(draft: BrandDraft): BrandInput {
  const payload: BrandInput = {
    handle: draft.handle.trim(),
    name: draft.name.trim(),
    status: draft.status,
  };
  const description = draft.description.trim();
  const logoUrl = draft.logo_url.trim();
  const seoTitle = draft.seo_title.trim();
  const seoDescription = draft.seo_description.trim();
  if (description) payload.description = description;
  if (logoUrl) payload.logo_url = logoUrl;
  if (seoTitle) payload.seo_title = seoTitle;
  if (seoDescription) payload.seo_description = seoDescription;
  return payload;
}

// 部分更新请求体：只包含相对原始品牌发生变化的字段；可选文本清空时发送空字符串（后端存 NULL）。
export function buildBrandPatch(original: Brand, draft: BrandDraft): BrandPatch {
  const patch: BrandPatch = {};
  const handle = draft.handle.trim();
  if (handle !== (original.handle ?? '')) patch.handle = handle;
  const name = draft.name.trim();
  if (name !== (original.name ?? '')) patch.name = name;
  const status: BrandStatus = draft.status === 'hidden' ? 'hidden' : 'active';
  if (status !== original.status) patch.status = status;
  const optionalKeys = ['description', 'logo_url', 'seo_title', 'seo_description'] as const;
  for (const key of optionalKeys) {
    const next = draft[key].trim();
    const prev = original[key] ?? '';
    // 允许空字符串：契约约定 PATCH 传空字符串表示清空该可选字段。
    if (next !== prev) patch[key] = next;
  }
  return patch;
}

export function hasBrandPatch(patch: BrandPatch): boolean {
  return Object.keys(patch).length > 0;
}

export function mergeBrands(prev: readonly Brand[], incoming: readonly Brand[]): Brand[] {
  return mergeUniquePage(prev, incoming, (b) => b.id);
}

// 错误映射：保留后端 message（409 重复 handle / 被商品引用等业务错误），补充常见状态的中文说明。
export function brandErrorMessage(r: { status: number; error?: string }, fallback = '操作失败'): string {
  if (r.status === 401) return '登录已失效，请重新登录';
  if (r.status === 403) return '当前账号没有品牌管理权限（需要 catalog:brand.write）';
  if (r.error) return r.error;
  return fallback;
}

export interface ListBrandsOptions {
  status?: BrandStatus | '';
  limit?: number;
  cursor?: string | null;
}

export async function listBrands(opts: ListBrandsOptions = {}): Promise<ApiResult<BrandListResponse>> {
  const path = withQuery('/api/admin/v1/brands', {
    status: opts.status || undefined,
    limit: opts.limit ?? 20,
    cursor: opts.cursor || undefined,
  });
  const r = await api<BrandListResponse>(path);
  if (r.status === 200) {
    return { ...r, data: { items: r.data.items ?? [], next_cursor: normalizeNextCursor(r.data.next_cursor) } };
  }
  return r;
}

export async function getBrand(id: string): Promise<ApiResult<Brand>> {
  return api<Brand>(`/api/admin/v1/brands/${encodeURIComponent(id)}`);
}

export async function createBrand(input: BrandInput): Promise<ApiResult<Brand>> {
  return api<Brand>('/api/admin/v1/brands', { method: 'POST', body: input, idem: true });
}

export async function updateBrand(id: string, patch: BrandPatch): Promise<ApiResult<Brand>> {
  return api<Brand>(`/api/admin/v1/brands/${encodeURIComponent(id)}`, { method: 'PATCH', body: patch, idem: true });
}

export async function deleteBrand(id: string): Promise<ApiResult<Record<string, never>>> {
  return api<Record<string, never>>(`/api/admin/v1/brands/${encodeURIComponent(id)}`, { method: 'DELETE', idem: true });
}
