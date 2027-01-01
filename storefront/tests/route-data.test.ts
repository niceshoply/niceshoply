// spec: UC-THEME-007, UC-THEME-024, UC-SRCH-007
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  assembleArticleData,
  assembleBlogData,
  assembleCollectionData,
  assembleCollectionsIndexData,
  assembleHomeData,
  assemblePageData,
  assembleProductData,
  assembleProductDataByHandle,
  assembleProductsData,
  assembleSearchData,
  buildProductListPath,
  buildSearchPath,
  canonicalProductPath,
  isSafeProductRedirectTarget,
  parseCatalogFilters,
  serverFetchJson,
} from '@/lib/route-data';

type MockResult = { status?: number; body?: unknown } | 'network';

interface FetchCall {
  url: string;
  pathname: string;
  search: URLSearchParams;
  init?: RequestInit;
}

function installFetch(handler: (call: FetchCall) => MockResult) {
  const calls: FetchCall[] = [];
  const fn = vi.fn(async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
    const parsed = new URL(url);
    const call: FetchCall = { url, pathname: parsed.pathname, search: parsed.searchParams, init };
    calls.push(call);
    const result = handler(call);
    if (result === 'network') throw new TypeError('connect ECONNREFUSED');
    return new Response(JSON.stringify(result.body ?? {}), {
      status: result.status ?? 200,
      headers: { 'Content-Type': 'application/json' },
    });
  });
  vi.stubGlobal('fetch', fn);
  return { calls, fn };
}

const PRODUCT_ID = '123e4567-e89b-12d3-a456-426614174000';

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('catalog filter parsing and request path builders', () => {
  it('parseCatalogFilters cleans query values and rejects invalid filters', () => {
    const filters = parseCatalogFilters(
      {
        collection: 'tops-2026',
        sort: 'price_desc',
        min_price: '100',
        max_price: '500',
        attributes: ['color:red', 'ab', 'bad\n:x', 'color:red', 'size:m'],
      },
    );
    expect(filters).toEqual({
      collection: 'tops-2026',
      sort: 'price_desc',
      minPrice: 100,
      maxPrice: 500,
      attributes: ['color:red', 'size:m'],
    });

    const dropped = parseCatalogFilters({
      collection: 'Invalid Handle',
      sort: 'relevance',
      min_price: '500',
      max_price: '100',
    });
    expect(dropped).toEqual({ attributes: [] });

    expect(parseCatalogFilters({ sort: 'relevance' }, { allowRelevance: true }).sort).toBe('relevance');
    expect(parseCatalogFilters({ min_price: '-1', max_price: 'abc' }).minPrice).toBeUndefined();
    expect(parseCatalogFilters({ attributes: 'color:blue' }).attributes).toEqual(['color:blue']);
    expect(parseCatalogFilters()).toEqual({ attributes: [] });
  });

  it('buildProductListPath and buildSearchPath encode filters with repeated attributes and clamping', () => {
    const listPath = buildProductListPath(
      {
        collection: 'tops',
        sort: 'price_asc',
        minPrice: 1000,
        maxPrice: 5000,
        attributes: ['color:red', 'size:m'],
      },
      { limit: 24, cursor: 'abc' },
    );
    const listUrl = new URL(listPath, 'http://localhost');
    expect(listUrl.pathname).toBe('/api/v1/catalog/products');
    expect(listUrl.searchParams.get('limit')).toBe('24');
    expect(listUrl.searchParams.get('collection')).toBe('tops');
    expect(listUrl.searchParams.get('sort')).toBe('price_asc');
    expect(listUrl.searchParams.get('min_price')).toBe('1000');
    expect(listUrl.searchParams.get('max_price')).toBe('5000');
    expect(listUrl.searchParams.getAll('attributes')).toEqual(['color:red', 'size:m']);
    expect(listUrl.searchParams.get('cursor')).toBe('abc');

    const searchPath = buildSearchPath(
      'red shoe',
      { sort: 'relevance', attributes: ['color:red'], collection: 'ignored-by-builder' },
      { limit: 999 },
    );
    const searchUrl = new URL(searchPath, 'http://localhost');
    expect(searchUrl.pathname).toBe('/api/v1/catalog/search');
    expect(searchUrl.searchParams.get('q')).toBe('red shoe');
    expect(searchUrl.searchParams.get('limit')).toBe('50');
    expect(searchUrl.searchParams.get('sort')).toBe('relevance');
    expect(searchUrl.searchParams.get('collection')).toBeNull();
    expect(searchUrl.searchParams.getAll('attributes')).toEqual(['color:red']);

    expect(buildProductListPath({ attributes: [] }, { limit: 0 })).toContain('limit=1');
    expect(buildProductListPath({ attributes: [] }, { limit: -10 })).toContain('limit=1');
  });
});

describe('serverFetchJson failure handling', () => {
  it('serverFetchJson never throws on network failures and surfaces API messages', async () => {
    installFetch(() => 'network');
    await expect(serverFetchJson('/api/v1/catalog/products')).resolves.toEqual({
      ok: false,
      status: 0,
      data: null,
      error: '无法连接 API',
    });

    installFetch(() => ({ status: 404, body: { message: '分类不存在' } }));
    await expect(serverFetchJson('/api/v1/catalog/collections/none')).resolves.toEqual({
      ok: false,
      status: 404,
      data: null,
      error: '分类不存在',
    });
  });

  it('serverFetchJson sends JSON POST bodies and falls back to generic HTTP error messages', async () => {
    const { calls } = installFetch((call) => {
      expect(call.init?.method).toBe('POST');
      expect(call.init?.body).toBe(JSON.stringify({ order_number: 'NS-1', email: 'a@b.c' }));
      expect(new Headers(call.init?.headers).get('content-type')).toBe('application/json');
      return { status: 201, body: { ok: true } };
    });
    const ok = await serverFetchJson('/api/v1/orders/lookup', {
      method: 'POST',
      body: { order_number: 'NS-1', email: 'a@b.c' },
    });
    expect(ok).toEqual({ ok: true, status: 201, data: { ok: true } });
    expect(calls).toHaveLength(1);

    vi.stubGlobal('fetch', vi.fn(async () => new Response('oops', { status: 500 })));
    await expect(serverFetchJson('/api/v1/broken')).resolves.toEqual({
      ok: false,
      status: 500,
      data: null,
      error: '请求失败（500）',
    });
  });
});

describe('route data assembly', () => {
  it('assembleProductsData maps product list and collection response', async () => {
    const { calls } = installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') {
        expect(call.search.get('limit')).toBe('12');
        expect(call.search.get('collection')).toBe('tops');
        expect(call.search.get('sort')).toBe('price_asc');
        expect(call.search.get('min_price')).toBe('100');
        expect(call.search.getAll('attributes')).toEqual(['color:red']);
        return {
          body: {
            items: [
              { id: 'p1', name: 'One', price_range: { min: { amount_minor: 100, currency: 'CNY' } } },
              { id: 'bad' },
            ],
            next_cursor: 'n1',
          },
        };
      }
      if (call.pathname === '/api/v1/catalog/collections/tops') {
        return { body: { id: 'c1', handle: 'tops', name: 'Tops' } };
      }
      return { status: 404, body: { message: 'unexpected path' } };
    });

    const data = await assembleProductsData({
      collection: 'tops',
      sort: 'price_asc',
      min_price: '100',
      attributes: 'color:red',
    });
    expect(calls).toHaveLength(2);
    expect((data.filters as { collection?: string }).collection).toBe('tops');
    expect((data.products as Array<{ id: string }>).map((p) => p.id)).toEqual(['p1']);
    expect(data.nextCursor).toBe('n1');
    expect(data.collection).toEqual({ id: 'c1', handle: 'tops', name: 'Tops' });
    expect(data.productsError).toBeUndefined();
  });

  it('assembleProductsData degrades to error flags when API is unreachable or collection is missing', async () => {
    installFetch(() => 'network');
    const degraded = await assembleProductsData({ collection: 'tops' });
    expect(degraded.products).toEqual([]);
    expect(degraded.productsError).toBe(true);
    expect(degraded.productsErrorMessage).toBe('无法连接 API');
    expect(degraded.collectionError).toBe(true);

    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') return { body: { items: [] } };
      return { status: 404, body: { message: 'not found' } };
    });
    const missing = await assembleProductsData({ collection: 'missing' });
    expect(missing.collectionMissing).toBe(true);
    expect(missing.productsError).toBeUndefined();
  });

  it('assembleCollectionsIndexData loads collections and products in parallel with degradation', async () => {
    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/collections') {
        return { body: { items: [{ id: 'c1', handle: 'tops', name: 'Tops' }] } };
      }
      if (call.pathname === '/api/v1/catalog/products') {
        return { body: { items: [{ id: 'p1', name: 'One' }], next_cursor: 'n1' } };
      }
      return { status: 404, body: {} };
    });
    const data = await assembleCollectionsIndexData({ collection: 'ignored' });
    expect(data.collections).toEqual([{ id: 'c1', handle: 'tops', name: 'Tops' }]);
    expect((data.products as Array<{ id: string }>).map((p) => p.id)).toEqual(['p1']);
    expect(data.nextCursor).toBe('n1');
    expect((data.filters as { collection?: string }).collection).toBeUndefined();

    installFetch(() => 'network');
    const failed = await assembleCollectionsIndexData();
    expect(failed.collections).toEqual([]);
    expect(failed.collectionsError).toBe(true);
    expect(failed.products).toEqual([]);
    expect(failed.productsError).toBe(true);
  });

  it('assembleCollectionData returns notFound for invalid or missing handles and maps success', async () => {
    const invalid = installFetch(() => 'network');
    await expect(assembleCollectionData('Bad Handle')).resolves.toEqual({ notFound: true, data: {} });
    expect(invalid.calls).toHaveLength(0);

    installFetch(() => ({ status: 404, body: { message: '分类不存在' } }));
    await expect(assembleCollectionData('missing')).resolves.toEqual({ notFound: true, data: {} });

    const { calls } = installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/collections/tops') {
        return { body: { id: 'c1', handle: 'tops', name: 'Tops' } };
      }
      return { body: { items: [{ id: 'p1', name: 'One' }], next_cursor: '' } };
    });
    const result = await assembleCollectionData('tops', { sort: 'newest' });
    expect(result.notFound).toBe(false);
    expect(result.data.collection).toEqual({ id: 'c1', handle: 'tops', name: 'Tops' });
    expect((result.data.products as Array<{ id: string }>).map((p) => p.id)).toEqual(['p1']);
    expect((result.data.filters as { collection?: string }).collection).toBe('tops');
    expect((result.data.filters as { sort?: string }).sort).toBe('newest');
    expect(calls).toHaveLength(2);

    installFetch(() => 'network');
    const degraded = await assembleCollectionData('tops');
    expect(degraded.notFound).toBe(false);
    expect(degraded.data.collectionError).toBe(true);
    expect(degraded.data.productsError).toBe(true);
  });

  it('assembleSearchData skips fetch for empty query and maps search results', async () => {
    const empty = installFetch(() => 'network');
    const noQuery = await assembleSearchData({ q: '   ' });
    expect(empty.calls).toHaveLength(0);
    expect(noQuery).toMatchObject({ searchQuery: '', searchResults: [], searchNextCursor: '' });

    const { calls } = installFetch((call) => {
      expect(call.pathname).toBe('/api/v1/catalog/search');
      expect(call.search.get('q')).toBe('red shoe');
      expect(call.search.get('limit')).toBe('20');
      expect(call.search.get('sort')).toBe('relevance');
      expect(call.search.get('min_price')).toBeNull();
      expect(call.search.get('max_price')).toBeNull();
      return {
        body: { items: [{ id: 'p1', name: 'Red Shoe' }], next_cursor: 'n2' },
      };
    });
    const result = await assembleSearchData({
      q: ' red shoe ',
      sort: 'relevance',
      min_price: '500',
      max_price: '100',
    });
    expect(calls).toHaveLength(1);
    expect(result.searchQuery).toBe('red shoe');
    expect((result.searchResults as Array<{ name: string }>)[0]?.name).toBe('Red Shoe');
    expect(result.searchNextCursor).toBe('n2');

    installFetch(() => 'network');
    const failed = await assembleSearchData({ q: 'shoe' });
    expect(failed.searchResults).toEqual([]);
    expect(failed.searchError).toBe(true);
    expect(failed.searchErrorMessage).toBe('无法连接 API');
  });

  it('assembleProductData validates uuid, maps product with recommendations, and degrades on failure', async () => {
    const invalid = installFetch(() => 'network');
    await expect(assembleProductData('nonexistent')).resolves.toEqual({ notFound: true, data: {} });
    expect(invalid.calls).toHaveLength(0);

    const { calls } = installFetch((call) => {
      if (call.pathname === `/api/v1/catalog/products/${PRODUCT_ID}`) {
        return {
          body: {
            id: PRODUCT_ID,
            name: 'Sneaker',
            skus: [
              { id: 's1', sku_code: 'SKU-1', price: { amount_minor: 1000, currency: 'CNY' }, available: true },
            ],
          },
        };
      }
      if (call.pathname === `/api/v1/catalog/products/${PRODUCT_ID}/recommendations`) {
        expect(call.search.get('limit')).toBe('4');
        return { body: { items: [{ id: 'p2', name: 'Other' }] } };
      }
      return { status: 404, body: {} };
    });
    const result = await assembleProductData(PRODUCT_ID);
    expect(calls).toHaveLength(2);
    expect(result.notFound).toBe(false);
    expect((result.data.product as { name: string }).name).toBe('Sneaker');
    expect((result.data.recommendations as Array<{ id: string }>).map((p) => p.id)).toEqual(['p2']);

    installFetch(() => ({ status: 404, body: { message: '商品不存在' } }));
    await expect(assembleProductData(PRODUCT_ID)).resolves.toEqual({ notFound: true, data: {} });

    installFetch(() => 'network');
    const degraded = await assembleProductData(PRODUCT_ID);
    expect(degraded.notFound).toBe(false);
    expect(degraded.data.productError).toBe('无法连接 API');
  });

  it('assembleProductDataByHandle resolves a handle to product detail and recommendations', async () => {
    const { calls } = installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') {
        expect(call.search.get('handle')).toBe('classic-tee');
        expect(call.search.get('limit')).toBe('1');
        return { body: { items: [{ id: PRODUCT_ID, handle: 'classic-tee', name: 'Tee' }], next_cursor: '' } };
      }
      if (call.pathname === `/api/v1/catalog/products/${PRODUCT_ID}`) {
        return {
          body: {
            id: PRODUCT_ID,
            handle: 'classic-tee',
            name: 'Tee',
            skus: [{ id: 's1', sku_code: 'SKU-1', price: { amount_minor: 1000, currency: 'CNY' }, available: true }],
          },
        };
      }
      if (call.pathname === `/api/v1/catalog/products/${PRODUCT_ID}/recommendations`) {
        expect(call.search.get('limit')).toBe('4');
        return { body: { items: [{ id: 'p2', handle: 'other-tee', name: 'Other' }] } };
      }
      return { status: 404, body: {} };
    });
    const result = await assembleProductDataByHandle('classic-tee');
    expect(calls.map((c) => c.pathname)).toEqual([
      '/api/v1/catalog/products',
      `/api/v1/catalog/products/${PRODUCT_ID}`,
      `/api/v1/catalog/products/${PRODUCT_ID}/recommendations`,
    ]);
    expect(result.notFound).toBe(false);
    expect(result.redirectTo).toBeUndefined();
    expect((result.data.product as { name: string; handle?: string })).toMatchObject({ name: 'Tee', handle: 'classic-tee' });
    expect((result.data.recommendations as Array<{ id: string }>).map((p) => p.id)).toEqual(['p2']);
  });

  it('assembleProductDataByHandle redirects old handles and treats unknown or unsafe targets as notFound', async () => {
    // 旧 handle：listProducts 无命中 -> 查询 redirects -> 命中 /products/{新 handle} -> redirectTo
    const old = installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') return { body: { items: [], next_cursor: '' } };
      if (call.pathname === '/api/v1/catalog/redirects') {
        expect(call.search.get('path')).toBe('/products/old-tee');
        return { body: { found: true, status: 301, to: '/products/new-tee', entity_type: 'product' } };
      }
      return { status: 404, body: {} };
    });
    await expect(assembleProductDataByHandle('old-tee')).resolves.toEqual({
      notFound: false,
      data: {},
      redirectTo: '/products/new-tee',
    });
    expect(old.calls.map((c) => c.pathname)).toEqual(['/api/v1/catalog/products', '/api/v1/catalog/redirects']);

    // 未知 handle：redirects found=false -> notFound
    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') return { body: { items: [], next_cursor: '' } };
      return { body: { found: false } };
    });
    await expect(assembleProductDataByHandle('missing-tee')).resolves.toEqual({ notFound: true, data: {} });

    // redirects 返回非法目标（开放重定向/查询串/片段/路径穿越/自身循环）-> notFound 且不返回 redirectTo
    for (const to of [
      'https://evil.example',
      '//evil.example/products/x',
      '/products/new-tee?next=https://evil.example',
      '/products/new-tee#frag',
      '/products/../admin',
      '/products/New_Tee',
      '/products/new-tee/extra',
      '/collections/new-tee',
      '/products/old-tee',
      '',
    ]) {
      installFetch((call) => {
        if (call.pathname === '/api/v1/catalog/products') return { body: { items: [], next_cursor: '' } };
        return { body: { found: true, status: 301, to, entity_type: 'product' } };
      });
      const result = await assembleProductDataByHandle('old-tee');
      expect(result.notFound, to).toBe(true);
      expect(result.redirectTo, to).toBeUndefined();
    }
  });

  it('assembleProductDataByHandle rejects invalid handles without fetching', async () => {
    const invalid = installFetch(() => 'network');
    for (const bad of ['', 'Bad Handle', 'Classic-Tee', 'classic_tee', '-tee', 'tee-', 'tee--tee', 'a'.repeat(121), '../x']) {
      await expect(assembleProductDataByHandle(bad)).resolves.toEqual({ notFound: true, data: {} });
    }
    expect(invalid.calls).toHaveLength(0);
  });

  it('assembleProductDataByHandle degrades on API failures and validates redirect targets', async () => {
    // listProducts 网络不可达 -> productError 降级（不 notFound）
    installFetch(() => 'network');
    const down = await assembleProductDataByHandle('classic-tee');
    expect(down.notFound).toBe(false);
    expect(down.data.productError).toBe('无法连接 API');

    // listProducts 5xx -> productError 降级
    installFetch(() => ({ status: 500, body: { message: '商品服务异常' } }));
    const failed = await assembleProductDataByHandle('classic-tee');
    expect(failed.notFound).toBe(false);
    expect(failed.data.productError).toBe('商品服务异常');

    // listProducts 400 -> notFound
    installFetch(() => ({ status: 400, body: { message: 'bad handle' } }));
    await expect(assembleProductDataByHandle('classic-tee')).resolves.toEqual({ notFound: true, data: {} });

    // redirects 接口不可达 -> productError 降级
    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/products') return { body: { items: [], next_cursor: '' } };
      return 'network';
    });
    const redirectDown = await assembleProductDataByHandle('old-tee');
    expect(redirectDown.notFound).toBe(false);
    expect(redirectDown.data.productError).toBe('无法连接 API');

    // 纯函数：重定向目标仅允许 /products/{合法 handle}；UUID 规范路径依赖合法 handle
    expect(isSafeProductRedirectTarget('/products/new-tee')).toBe(true);
    for (const bad of ['https://evil.example', '//evil', '/products/', '/products/Bad_Handle', '/products/a/b', '/products/a?x=1', '/products/a#x', '/collections/a', '', null, 1]) {
      expect(isSafeProductRedirectTarget(bad), String(bad)).toBe(false);
    }
    expect(canonicalProductPath({ product: { id: PRODUCT_ID, handle: 'classic-tee' } })).toBe('/products/classic-tee');
    expect(canonicalProductPath({ product: { id: PRODUCT_ID } })).toBeNull();
    expect(canonicalProductPath({ product: { id: PRODUCT_ID, handle: 'Bad Handle' } })).toBeNull();
    expect(canonicalProductPath({ productError: '无法连接 API' })).toBeNull();
    expect(canonicalProductPath({})).toBeNull();
  });

  it('assemblePageData and assembleArticleData map content and handle 404 or network failures', async () => {
    const invalid = installFetch(() => 'network');
    await expect(assemblePageData('../x')).resolves.toEqual({ notFound: true, data: {} });
    await expect(assembleArticleData('a/b')).resolves.toEqual({ notFound: true, data: {} });
    expect(invalid.calls).toHaveLength(0);

    installFetch((call) => {
      if (call.pathname === '/api/v1/content/pages/about') {
        return { body: { id: 'pg1', slug: 'about', title: 'About', body_html: '<p>Hello</p><script>x()</script>' } };
      }
      if (call.pathname === '/api/v1/content/blog/posts/hello') {
        return { body: { id: 'a1', slug: 'hello', title: 'Hello', body_html: '<h1>Title</h1><p>Body</p>' } };
      }
      return { status: 404, body: { message: 'not found' } };
    });
    const page = await assemblePageData('about');
    expect(page.notFound).toBe(false);
    expect(page.data.page).toMatchObject({ title: 'About', slug: 'about' });
    expect((page.data.page as { content: string }).content).toContain('Hello');
    expect((page.data.page as { content: string }).content).not.toContain('x()');

    const article = await assembleArticleData('hello');
    expect(article.notFound).toBe(false);
    expect(article.data.article).toMatchObject({ title: 'Hello', slug: 'hello' });
    expect((article.data.article as { content: string }).content).toContain('Title');

    installFetch(() => ({ status: 404, body: { message: 'not found' } }));
    await expect(assemblePageData('missing')).resolves.toEqual({ notFound: true, data: {} });
    await expect(assembleArticleData('missing')).resolves.toEqual({ notFound: true, data: {} });

    installFetch(() => 'network');
    const pageFail = await assemblePageData('about');
    expect(pageFail).toEqual({ notFound: false, data: { pageError: '无法连接 API' } });
    const articleFail = await assembleArticleData('hello');
    expect(articleFail).toEqual({ notFound: false, data: { articleError: '无法连接 API' } });
  });

  it('assembleBlogData maps posts and returns error state on failure', async () => {
    const { calls } = installFetch((call) => {
      expect(call.pathname).toBe('/api/v1/content/blog/posts');
      expect(call.search.get('limit')).toBe('20');
      return {
        body: {
          items: [{ id: 'b1', slug: 'hello-world', title: 'Hello World', excerpt: 'ex' }],
          next_cursor: 'c2',
        },
      };
    });
    const ok = await assembleBlogData();
    expect(calls).toHaveLength(1);
    expect(ok.posts).toEqual([
      { id: 'b1', slug: 'hello-world', handle: 'hello-world', title: 'Hello World', excerpt: 'ex' },
    ]);
    expect(ok.postsNextCursor).toBe('c2');

    installFetch(() => 'network');
    const failed = await assembleBlogData();
    expect(failed.posts).toEqual([]);
    expect(failed.postsError).toBe(true);
    expect(failed.postsErrorMessage).toBe('无法连接 API');
  });

  it('assembleHomeData loads collections and products and degrades each block independently', async () => {
    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/collections') {
        return { body: { items: [{ id: 'c1', handle: 'tops', name: 'Tops' }] } };
      }
      if (call.pathname === '/api/v1/catalog/products') {
        expect(call.search.get('limit')).toBe('12');
        return { body: { items: [{ id: 'p1', name: 'One' }] } };
      }
      return { status: 404, body: {} };
    });
    const ok = await assembleHomeData();
    expect(ok.collections).toEqual([{ id: 'c1', handle: 'tops', name: 'Tops' }]);
    expect(ok.products).toEqual([{ id: 'p1', name: 'One' }]);

    installFetch((call) => {
      if (call.pathname === '/api/v1/catalog/collections') {
        return { body: { items: [{ id: 'c1', handle: 'tops', name: 'Tops' }] } };
      }
      return { status: 500, body: { message: '商品服务异常' } };
    });
    const partial = await assembleHomeData();
    expect(partial.collections).toHaveLength(1);
    expect(partial.collectionsError).toBeUndefined();
    expect(partial.products).toEqual([]);
    expect(partial.productsError).toBe(true);

    installFetch(() => 'network');
    const down = await assembleHomeData();
    expect(down.collections).toEqual([]);
    expect(down.collectionsError).toBe(true);
    expect(down.products).toEqual([]);
    expect(down.productsError).toBe(true);
  });
});
