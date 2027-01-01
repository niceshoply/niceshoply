// 服务端路由数据装配（仅服务器组件/测试使用）：
// 调用现有公开 API -> adapters 映射为主题视图 -> 写入 ctx.data；API 不可达或失败时返回降级标记，不抛异常。
import { API_BASE } from '@/lib/api';
import {
  adaptArticle,
  adaptBlogPostList,
  adaptCollection,
  adaptCollectionList,
  adaptOrder,
  adaptPage,
  adaptProductDetail,
  adaptProductList,
  htmlToText,
  isSafeSlug,
  isValidHandle,
  isValidProductHandle,
  isUuid,
  type ArticleView,
  type BlogPostSummaryView,
  type CollectionView,
  type CmsPageView,
  type OrderView,
  type ProductDetailView,
  type ProductSummaryView,
} from '@/lib/theme/adapters';
import { firstParam, type RawSearchParams } from '@/lib/theme/routes';

export interface ServerFetchResult<T = unknown> {
  ok: boolean;
  status: number;
  data: T | null;
  error?: string;
}

const DEFAULT_TIMEOUT_MS = 3000;

function timeoutSignal(ms: number): { signal: AbortSignal | undefined; clear: () => void } {
  if (typeof AbortController === 'undefined') return { signal: undefined, clear: () => undefined };
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), ms);
  return { signal: controller.signal, clear: () => clearTimeout(timer) };
}

/** 服务端 JSON 请求：永不抛出；网络错误返回 status=0 / error=无法连接 API。 */
export async function serverFetchJson<T = unknown>(
  path: string,
  init: { method?: string; body?: unknown; headers?: Record<string, string>; timeoutMs?: number } = {},
): Promise<ServerFetchResult<T>> {
  const { signal, clear } = timeoutSignal(init.timeoutMs ?? DEFAULT_TIMEOUT_MS);
  try {
    const headers: Record<string, string> = {
      Accept: 'application/json',
      'Accept-Language': 'zh-CN,en;q=0.8',
      ...(init.headers ?? {}),
    };
    if (init.body !== undefined) headers['Content-Type'] = 'application/json';
    const res = await fetch(`${API_BASE}${path}`, {
      method: init.method ?? 'GET',
      headers,
      body: init.body !== undefined ? JSON.stringify(init.body) : undefined,
      cache: 'no-store',
      signal,
    });
    const text = await res.text();
    let data: unknown = {};
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      data = {};
    }
    if (!res.ok) {
      const obj = (data ?? {}) as Record<string, unknown>;
      const message = typeof obj.message === 'string' ? obj.message : `请求失败（${res.status}）`;
      return { ok: false, status: res.status, data: null, error: message };
    }
    return { ok: true, status: res.status, data: data as T };
  } catch {
    return { ok: false, status: 0, data: null, error: '无法连接 API' };
  } finally {
    clear();
  }
}

const PRODUCT_SORTS = new Set(['newest', 'price_asc', 'price_desc', 'name_asc']);
const SEARCH_SORTS = new Set(['relevance', 'newest', 'price_asc', 'price_desc', 'name_asc']);

export interface CatalogFilters {
  collection?: string;
  sort?: string;
  minPrice?: number;
  maxPrice?: number;
  attributes: string[];
}

function parseNonNegativeInt(v: string): number | undefined {
  if (!/^\d{1,12}$/.test(v)) return undefined;
  const n = Number(v);
  return Number.isSafeInteger(n) ? n : undefined;
}

/** 解析并清洗列表/搜索 query 参数（非法值忽略，不把错误参数传给 API 造成 400）。 */
export function parseCatalogFilters(
  sp?: RawSearchParams,
  opts: { allowRelevance?: boolean } = {},
): CatalogFilters {
  const out: CatalogFilters = { attributes: [] };
  if (!sp) return out;

  const collection = firstParam(sp, 'collection').trim();
  if (collection && isValidHandle(collection)) out.collection = collection;

  const sort = firstParam(sp, 'sort').trim();
  const allowedSorts = opts.allowRelevance ? SEARCH_SORTS : PRODUCT_SORTS;
  if (sort && allowedSorts.has(sort)) out.sort = sort;

  const min = parseNonNegativeInt(firstParam(sp, 'min_price').trim());
  const max = parseNonNegativeInt(firstParam(sp, 'max_price').trim());
  if (min !== undefined) out.minPrice = min;
  if (max !== undefined) out.maxPrice = max;
  if (out.minPrice !== undefined && out.maxPrice !== undefined && out.minPrice > out.maxPrice) {
    delete out.minPrice;
    delete out.maxPrice;
  }

  const rawAttrs = sp.attributes;
  const attrList: unknown[] = Array.isArray(rawAttrs) ? rawAttrs : typeof rawAttrs === 'string' ? [rawAttrs] : [];
  for (const raw of attrList) {
    if (typeof raw !== 'string') continue;
    const a = raw.trim();
    if (a.length < 3 || a.length > 200) continue;
    if (!a.includes(':') || /[\u0000-\u001f\u007f]/.test(a)) continue;
    if (out.attributes.includes(a)) continue;
    out.attributes.push(a);
    if (out.attributes.length >= 20) break;
  }
  return out;
}

function clampLimit(limit: number | undefined, fallback: number): number {
  const n = limit === undefined || !Number.isFinite(limit) ? fallback : Math.floor(limit);
  return Math.max(1, Math.min(50, n));
}

function appendFilters(qs: URLSearchParams, filters: CatalogFilters, includeCollection: boolean): void {
  if (includeCollection && filters.collection) qs.set('collection', filters.collection);
  if (filters.sort) qs.set('sort', filters.sort);
  if (filters.minPrice !== undefined) qs.set('min_price', String(filters.minPrice));
  if (filters.maxPrice !== undefined) qs.set('max_price', String(filters.maxPrice));
  for (const attr of filters.attributes) qs.append('attributes', attr);
}

export function buildProductListPath(
  filters: CatalogFilters,
  opts: { limit?: number; cursor?: string } = {},
): string {
  const qs = new URLSearchParams();
  qs.set('limit', String(clampLimit(opts.limit, 12)));
  appendFilters(qs, filters, true);
  if (opts.cursor) qs.set('cursor', opts.cursor);
  return `/api/v1/catalog/products?${qs.toString()}`;
}

export function buildSearchPath(
  q: string,
  filters: CatalogFilters,
  opts: { limit?: number; cursor?: string } = {},
): string {
  const qs = new URLSearchParams();
  qs.set('q', q);
  qs.set('limit', String(clampLimit(opts.limit, 20)));
  appendFilters(qs, filters, false);
  if (opts.cursor) qs.set('cursor', opts.cursor);
  return `/api/v1/catalog/search?${qs.toString()}`;
}

interface ProductsData {
  products: ProductSummaryView[];
  nextCursor: string;
  productsError?: boolean;
  productsErrorMessage?: string;
}

async function fetchProductList(filters: CatalogFilters, limit = 12): Promise<ProductsData> {
  const res = await serverFetchJson(buildProductListPath(filters, { limit }));
  if (!res.ok) {
    return {
      products: [],
      nextCursor: '',
      productsError: true,
      productsErrorMessage: res.error ?? '加载失败',
    };
  }
  const list = adaptProductList(res.data);
  return { products: list.items, nextCursor: list.next_cursor };
}

/** `/products`（collection 模板）：支持 collection/sort/价格/属性筛选。 */
export async function assembleProductsData(sp?: RawSearchParams): Promise<Record<string, unknown>> {
  const filters = parseCatalogFilters(sp);
  const [list, collectionRes] = await Promise.all([
    fetchProductList(filters, 12),
    filters.collection
      ? serverFetchJson(`/api/v1/catalog/collections/${encodeURIComponent(filters.collection)}`)
      : Promise.resolve(null),
  ]);
  const data: Record<string, unknown> = {
    filters,
    products: list.products,
    nextCursor: list.nextCursor,
  };
  if (list.productsError) {
    data.productsError = true;
    data.productsErrorMessage = list.productsErrorMessage;
  }
  if (collectionRes) {
    if (collectionRes.ok) {
      const collection = adaptCollection(collectionRes.data);
      if (collection) data.collection = collection;
      else data.collectionError = true;
    } else if (collectionRes.status === 404) {
      data.collectionMissing = true;
    } else {
      data.collectionError = true;
    }
  }
  return data;
}

/** `/collections` 列表页：分类树 + 全部商品（支持筛选）。 */
export async function assembleCollectionsIndexData(sp?: RawSearchParams): Promise<Record<string, unknown>> {
  const filters = parseCatalogFilters(sp);
  delete filters.collection;
  const [collectionsRes, list] = await Promise.all([
    serverFetchJson('/api/v1/catalog/collections'),
    fetchProductList(filters, 12),
  ]);
  const data: Record<string, unknown> = {
    filters,
    products: list.products,
    nextCursor: list.nextCursor,
  };
  if (collectionsRes.ok) {
    const collections: CollectionView[] = adaptCollectionList(collectionsRes.data);
    data.collections = collections;
  } else {
    data.collections = [];
    data.collectionsError = true;
  }
  if (list.productsError) {
    data.productsError = true;
    data.productsErrorMessage = list.productsErrorMessage;
  }
  return data;
}

export interface RouteAssemblyResult {
  notFound: boolean;
  data: Record<string, unknown>;
  /** 需要 308 永久重定向的目标（RFC-2027-011：仅旧 handle 命中 slug 重定向时返回，由页面调用 permanentRedirect）。 */
  redirectTo?: string;
}

/** `/collections/[handle]`：分类详情 + 该分类商品；分类 404 -> notFound。 */
export async function assembleCollectionData(handle: string, sp?: RawSearchParams): Promise<RouteAssemblyResult> {
  if (!isValidHandle(handle)) return { notFound: true, data: {} };
  const filters: CatalogFilters = { ...parseCatalogFilters(sp), collection: handle };
  const [collectionRes, list] = await Promise.all([
    serverFetchJson(`/api/v1/catalog/collections/${encodeURIComponent(handle)}`),
    fetchProductList(filters, 12),
  ]);
  if (collectionRes.status === 404 || collectionRes.status === 400) {
    return { notFound: true, data: {} };
  }
  const data: Record<string, unknown> = {
    filters,
    products: list.products,
    nextCursor: list.nextCursor,
  };
  if (collectionRes.ok) {
    const collection = adaptCollection(collectionRes.data);
    if (collection) data.collection = collection;
    else data.collectionError = true;
  } else {
    data.collectionError = true;
  }
  if (list.productsError) {
    data.productsError = true;
    data.productsErrorMessage = list.productsErrorMessage;
  }
  return { notFound: false, data };
}

/** `/search`：q 为空不发请求；否则调用 /api/v1/catalog/search 并传筛选/排序。 */
export async function assembleSearchData(sp?: RawSearchParams): Promise<Record<string, unknown>> {
  const q = firstParam(sp, 'q').trim().slice(0, 200);
  const filters = parseCatalogFilters(sp, { allowRelevance: true });
  delete filters.collection;
  if (!q) {
    return { searchQuery: '', searchResults: [], searchNextCursor: '', filters };
  }
  const res = await serverFetchJson(buildSearchPath(q, filters, { limit: 20 }));
  if (!res.ok) {
    return {
      searchQuery: q,
      filters,
      searchResults: [],
      searchNextCursor: '',
      searchError: true,
      searchErrorMessage: res.error ?? '搜索失败',
    };
  }
  const list = adaptProductList(res.data);
  return {
    searchQuery: q,
    filters,
    searchResults: list.items,
    searchNextCursor: list.next_cursor,
  };
}

/**
 * 重定向目标安全校验（RFC-2027-011）：必须严格为 `/products/{合法 handle}`。
 * 拒绝外部 URL、`//host`、查询串/片段、编码字符、路径穿越与多段路径，避免开放重定向。
 */
export function isSafeProductRedirectTarget(target: unknown): target is string {
  if (typeof target !== 'string' || !target.startsWith('/products/')) return false;
  return isValidProductHandle(target.slice('/products/'.length));
}

/** UUID 商品详情命中后返回规范别名路径 `/products/{handle}`；缺失/非法 handle（含降级错误态）返回 null。 */
export function canonicalProductPath(data: Record<string, unknown>): string | null {
  const product = data.product;
  if (!product || typeof product !== 'object' || Array.isArray(product)) return null;
  const handle = (product as { handle?: unknown }).handle;
  return typeof handle === 'string' && isValidProductHandle(handle) ? `/products/${handle}` : null;
}

/**
 * `/products/{handle}`（RFC-2027-011）：
 * - handle 格式非法（1..120，小写字母/数字/连字符）直接 notFound，不发起任何请求；
 * - 先 `listProducts?handle={handle}&limit=1` 解析商品 id，命中后复用 `assembleProductData(id)` 取详情 + 推荐；
 * - 未命中时调用 `GET /api/v1/catalog/redirects?path=/products/{handle}`：目标严格校验为 `/products/{合法 handle}`
 *   且不同于当前路径才返回 `redirectTo`（页面 308），否则 notFound；
 * - API 400 -> notFound；网络/5xx 沿用 `productError` 降级（与 `assembleProductData` 一致）。
 */
export async function assembleProductDataByHandle(handle: string): Promise<RouteAssemblyResult> {
  if (!isValidProductHandle(handle)) return { notFound: true, data: {} };
  const listRes = await serverFetchJson(
    `/api/v1/catalog/products?${new URLSearchParams({ handle, limit: '1' }).toString()}`,
  );
  if (listRes.status === 400) return { notFound: true, data: {} };
  if (!listRes.ok) {
    return { notFound: false, data: { productError: listRes.error ?? '商品加载失败' } };
  }
  const found = adaptProductList(listRes.data).items[0];
  if (found) return assembleProductData(found.id);

  const redirectRes = await serverFetchJson(
    `/api/v1/catalog/redirects?${new URLSearchParams({ path: `/products/${handle}` }).toString()}`,
  );
  if (redirectRes.status === 400 || redirectRes.status === 404) return { notFound: true, data: {} };
  if (!redirectRes.ok) {
    return { notFound: false, data: { productError: redirectRes.error ?? '商品加载失败' } };
  }
  const resolution = redirectRes.data && typeof redirectRes.data === 'object'
    ? (redirectRes.data as { found?: unknown; to?: unknown })
    : null;
  const current = `/products/${handle}`;
  if (resolution?.found === true && isSafeProductRedirectTarget(resolution.to) && resolution.to !== current) {
    return { notFound: false, data: {}, redirectTo: resolution.to };
  }
  return { notFound: true, data: {} };
}

/** `/products/[id]`：商品详情 + 推荐位；404/400 -> notFound；网络/5xx -> 降级 productError。 */
export async function assembleProductData(id: string): Promise<RouteAssemblyResult> {
  if (!isUuid(id)) return { notFound: true, data: {} };
  const encoded = encodeURIComponent(id);
  const [productRes, recRes] = await Promise.all([
    serverFetchJson(`/api/v1/catalog/products/${encoded}`),
    serverFetchJson(`/api/v1/catalog/products/${encoded}/recommendations?limit=4`),
  ]);
  if (productRes.status === 404 || productRes.status === 400) {
    return { notFound: true, data: {} };
  }
  if (!productRes.ok) {
    return {
      notFound: false,
      data: { productError: productRes.error ?? '商品加载失败' },
    };
  }
  const product: ProductDetailView | null = adaptProductDetail(productRes.data);
  if (!product) {
    return { notFound: false, data: { productError: '商品数据格式无效' } };
  }
  const data: Record<string, unknown> = { product };
  if (recRes.ok) {
    const recs = adaptProductList(recRes.data);
    data.recommendations = recs.items;
  }
  return { notFound: false, data };
}

/** `/pages/[slug]`：404 -> notFound；网络/5xx -> 页面错误态降级。 */
export async function assemblePageData(slug: string): Promise<RouteAssemblyResult> {
  if (!isSafeSlug(slug)) return { notFound: true, data: {} };
  const res = await serverFetchJson(`/api/v1/content/pages/${encodeURIComponent(slug)}`);
  if (res.status === 404) return { notFound: true, data: {} };
  if (!res.ok) {
    return { notFound: false, data: { pageError: res.error ?? '页面暂时无法加载' } };
  }
  const page: CmsPageView | null = adaptPage(res.data);
  if (!page) return { notFound: false, data: { pageError: '页面内容格式无效' } };
  return { notFound: false, data: { page } };
}

/** `/blog`：文章列表（最多取 20 条，组件按模板 limit 截断）。 */
export async function assembleBlogData(): Promise<Record<string, unknown>> {
  const res = await serverFetchJson('/api/v1/content/blog/posts?limit=20');
  if (!res.ok) {
    return {
      posts: [],
      postsError: true,
      postsErrorMessage: res.error ?? '文章加载失败',
    };
  }
  const list = adaptBlogPostList(res.data);
  const posts: BlogPostSummaryView[] = list.items;
  return { posts, postsNextCursor: list.next_cursor };
}

/** `/blog/[slug]`：文章详情；404 -> notFound；网络/5xx -> articleError 降级。 */
export async function assembleArticleData(slug: string): Promise<RouteAssemblyResult> {
  if (!isSafeSlug(slug)) return { notFound: true, data: {} };
  const res = await serverFetchJson(`/api/v1/content/blog/posts/${encodeURIComponent(slug)}`);
  if (res.status === 404) return { notFound: true, data: {} };
  if (!res.ok) {
    return { notFound: false, data: { articleError: res.error ?? '文章暂时无法加载' } };
  }
  const article: ArticleView | null = adaptArticle(res.data);
  if (!article) return { notFound: false, data: { articleError: '文章内容格式无效' } };
  return { notFound: false, data: { article } };
}

/** 首页：并行取精选分类与精选商品；失败写 error 标记供组件降级。 */
export async function assembleHomeData(): Promise<Record<string, unknown>> {
  const [collectionsRes, productsRes] = await Promise.all([
    serverFetchJson('/api/v1/catalog/collections'),
    serverFetchJson('/api/v1/catalog/products?limit=12'),
  ]);
  const data: Record<string, unknown> = {};
  if (collectionsRes.ok) {
    data.collections = adaptCollectionList(collectionsRes.data);
  } else {
    data.collections = [];
    data.collectionsError = true;
  }
  if (productsRes.ok) {
    const list = adaptProductList(productsRes.data);
    data.products = list.items;
  } else {
    data.products = [];
    data.productsError = true;
  }
  return data;
}

/** 供 `/orders/[id]` 客户端适配层复用（保持与旧页面相同的 token + cart 凭据）。 */
export function adaptOrderForTheme(raw: unknown): OrderView | null {
  return adaptOrder(raw);
}

/** 仅供测试/文档：把 HTML 转纯文本函数统一导出（避免页面层再直接使用 body_html）。 */
export const pageHtmlToText = htmlToText;
