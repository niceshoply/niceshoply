'use client';
// 分类与搜索组件：collection-header / collection-filters / collection-product-grid /
// search-form / search-results。
// 路由页服务端已装配 ctx.data（products/nextCursor/collection/collections/searchResults 等）；
// 组件在缺少服务端数据时仍保留浏览器端 API 回退（首页局部使用/独立组件渲染）。
import { useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import type { CollectionView, ProductSummaryView } from '@/lib/theme/adapters';
import { EmptyHint, Section, bool, str, type ThemeComponentProps } from './shared';

function searchParam(ctx: ThemeComponentProps['ctx'], key: string): string {
  const v = ctx.searchParams[key];
  if (Array.isArray(v)) return v[0] ?? '';
  return v ?? '';
}

function useCollectionHandle(ctx: ThemeComponentProps['ctx']): string {
  return ctx.params.handle ?? ctx.params.id ?? searchParam(ctx, 'collection');
}

function catalogQuery(handle: string, ctx: ThemeComponentProps['ctx'], cursor: string): URLSearchParams {
  const params = new URLSearchParams({ limit: '12' });
  if (handle) params.set('collection', handle);
  const sort = searchParam(ctx, 'sort');
  if (['newest', 'price_asc', 'price_desc', 'name_asc'].includes(sort)) params.set('sort', sort);
  const min = searchParam(ctx, 'min_price');
  if (/^\d{1,12}$/.test(min)) params.set('min_price', min);
  const max = searchParam(ctx, 'max_price');
  if (/^\d{1,12}$/.test(max)) params.set('max_price', max);
  const attrs = ctx.searchParams.attributes;
  const attrList = Array.isArray(attrs) ? attrs : typeof attrs === 'string' ? [attrs] : [];
  for (const a of attrList) {
    if (typeof a === 'string' && a.includes(':') && a.length >= 3 && a.length <= 200) params.append('attributes', a);
  }
  if (cursor) params.set('cursor', cursor);
  return params;
}

export function CollectionHeader({ settings, ctx }: ThemeComponentProps) {
  const showDescription = bool(settings, 'show_description', true);
  const showImage = bool(settings, 'show_image', true);
  const handle = useCollectionHandle(ctx);
  const zh = ctx.locale === 'zh-CN';
  const serverCollections = Array.isArray(ctx.data.collections) ? (ctx.data.collections as CollectionView[]) : null;
  const serverCollection = ctx.data.collection && typeof ctx.data.collection === 'object'
    ? (ctx.data.collection as CollectionView)
    : null;
  const collectionError = ctx.data.collectionError === true;
  const collectionMissing = ctx.data.collectionMissing === true;
  const [col, setCol] = useState<CollectionView | null>(null);

  useEffect(() => {
    if (!handle || serverCollection || collectionError || collectionMissing) return;
    let alive = true;
    api<CollectionView>(`/api/v1/catalog/collections/${encodeURIComponent(handle)}`)
      .then((r) => {
        if (alive && r.status === 200) setCol(r.data);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, [handle, serverCollection, collectionError, collectionMissing]);

  if (!handle && serverCollections) {
    return (
      <Section>
        <h1 style={{ marginBottom: 4 }}>{zh ? '全部分类' : 'All collections'}</h1>
        {showDescription ? (
          <p className="muted">{zh ? '按分类浏览全部商品。' : 'Browse products by collection.'}</p>
        ) : null}
        {serverCollections.length === 0 ? <EmptyHint>{zh ? '暂无分类。' : 'No collections yet.'}</EmptyHint> : null}
        <div style={{ display: 'grid', gap: 16, gridTemplateColumns: 'repeat(auto-fill, minmax(220px, 1fr))', marginTop: 16 }}>
          {serverCollections.map((c) => (
            <a key={c.id} href={`/collections/${encodeURIComponent(c.handle)}`} className="card" style={{ color: 'inherit' }}>
              {showImage && c.image_url ? (
                // eslint-disable-next-line @next/next/no-img-element
                <img src={c.image_url} alt={c.name} style={{ width: '100%', height: 120, objectFit: 'cover', borderRadius: 8 }} />
              ) : null}
              <strong>{c.name}</strong>
              {showDescription && c.description ? <p className="muted">{c.description}</p> : null}
            </a>
          ))}
        </div>
      </Section>
    );
  }

  if (!handle) {
    return (
      <Section>
        <h1 style={{ marginBottom: 4 }}>{zh ? '全部商品' : 'All products'}</h1>
        {collectionMissing ? <p className="error">{zh ? '该分类不存在或已下线。' : 'Collection not found.'}</p> : null}
      </Section>
    );
  }

  const current = serverCollection ?? col;
  return (
    <Section>
      {showImage && current?.image_url ? (
        // eslint-disable-next-line @next/next/no-img-element
        <img src={current.image_url} alt={current.name ?? ''} style={{ width: '100%', maxHeight: 240, objectFit: 'cover', borderRadius: 'var(--ns-radius-large)' }} />
      ) : null}
      <h1 style={{ marginBottom: 4 }}>{current?.name ?? handle}</h1>
      {showDescription && current?.description ? <p className="muted">{current.description}</p> : null}
      {collectionError ? <p className="muted">{zh ? '分类信息暂时无法加载。' : 'Collection details are temporarily unavailable.'}</p> : null}
      {collectionMissing ? <p className="error">{zh ? '该分类不存在或已下线。' : 'Collection not found.'}</p> : null}
    </Section>
  );
}

export function CollectionFilters({ settings, ctx }: ThemeComponentProps) {
  const style = str(settings, 'style', 'sidebar');
  const showCount = bool(settings, 'show_count', true);
  const zh = ctx.locale === 'zh-CN';
  const routePath = typeof ctx.data.routePath === 'string' && ctx.data.routePath.startsWith('/')
    ? ctx.data.routePath
    : ctx.params.handle
      ? `/collections/${encodeURIComponent(ctx.params.handle)}`
      : '/products';
  const queryCollection = searchParam(ctx, 'collection');
  const currentSort = searchParam(ctx, 'sort') || 'newest';
  const minPrice = searchParam(ctx, 'min_price');
  const maxPrice = searchParam(ctx, 'max_price');

  return (
    <aside
      className="ns-collection-filters"
      data-style={style}
      style={{
        border: '1px solid var(--ns-color-border)', borderRadius: 'var(--ns-radius-medium)',
        padding: 16, minWidth: 200, alignSelf: 'flex-start',
      }}
    >
      <h3 style={{ marginTop: 0 }}>{zh ? '筛选' : 'Filters'}</h3>
      <form method="get" action={routePath} style={{ display: 'grid', gap: 8 }}>
        {queryCollection && !ctx.params.handle ? (
          <input type="hidden" name="collection" value={queryCollection} />
        ) : null}
        <label htmlFor="ns-filter-sort">{zh ? '排序' : 'Sort'}</label>
        <select id="ns-filter-sort" name="sort" defaultValue={currentSort}>
          <option value="newest">{zh ? '最新' : 'Newest'}</option>
          <option value="price_asc">{zh ? '价格从低到高' : 'Price: low to high'}</option>
          <option value="price_desc">{zh ? '价格从高到低' : 'Price: high to low'}</option>
          <option value="name_asc">{zh ? '名称升序' : 'Name A–Z'}</option>
        </select>
        <label htmlFor="ns-filter-min">{zh ? '最低价（分）' : 'Min price (minor units)'}</label>
        <input id="ns-filter-min" type="number" name="min_price" min={0} step={1} defaultValue={minPrice} />
        <label htmlFor="ns-filter-max">{zh ? '最高价（分）' : 'Max price (minor units)'}</label>
        <input id="ns-filter-max" type="number" name="max_price" min={0} step={1} defaultValue={maxPrice} />
        <button type="submit" className="secondary">{zh ? '应用筛选' : 'Apply filters'}</button>
      </form>
      {showCount ? (
        <p className="muted" style={{ marginTop: 12 }}>
          {zh ? '商品数量以列表接口为准' : 'Product counts follow the catalog API.'}
        </p>
      ) : null}
    </aside>
  );
}

// 与首页商品网格一致：多规格价格不同时展示区间，单一价格直接展示金额。
function priceLabel(p: ProductSummaryView): string {
  const min = p.price_range?.min;
  const max = p.price_range?.max;
  if (!min) return '';
  if (max && min.amount_minor !== max.amount_minor) return `${money(min)} – ${money(max)}`;
  return money(min);
}

function ProductGrid({ items, columns }: { items: ProductSummaryView[]; columns: number }) {
  return (
    <div className="grid" style={{ gridTemplateColumns: `repeat(${columns}, minmax(0,1fr))` }}>
      {items.map((p) => (
        <a key={p.id} href={`/products/${p.id}`} className="card" style={{ color: 'inherit' }}>
          <div style={{ height: 140, background: 'var(--ns-color-surface)', borderRadius: 8, marginBottom: 10, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
            {p.image_url
              ? // eslint-disable-next-line @next/next/no-img-element
                <img src={p.image_url} alt={p.name} style={{ maxHeight: 120, maxWidth: '100%' }} />
              : <span className="muted">No image</span>}
          </div>
          <strong>{p.name}</strong>
          <div>{priceLabel(p)}</div>
        </a>
      ))}
    </div>
  );
}

export function CollectionProductGrid({ settings, ctx }: ThemeComponentProps) {
  const columns = Number(str(settings, 'columns', '3')) || 3;
  const showPagination = bool(settings, 'show_pagination', true);
  const handle = useCollectionHandle(ctx);
  const serverItems = Array.isArray(ctx.data.products) ? (ctx.data.products as ProductSummaryView[]) : null;
  const serverCursor = typeof ctx.data.nextCursor === 'string' ? ctx.data.nextCursor : '';
  const serverError = ctx.data.productsError === true
    ? (typeof ctx.data.productsErrorMessage === 'string' ? ctx.data.productsErrorMessage : '商品加载失败，请稍后重试。')
    : null;
  const [items, setItems] = useState<ProductSummaryView[]>(serverItems ?? []);
  const [cursor, setCursor] = useState(serverCursor);
  const [error, setError] = useState<string | null>(serverError);

  const load = (more = false) => {
    if (more && !cursor) return;
    const params = catalogQuery(handle, ctx, more ? cursor : '');
    api<{ items?: ProductSummaryView[]; next_cursor?: string }>(`/api/v1/catalog/products?${params.toString()}`)
      .then((r) => {
        if (r.status !== 200) {
          setError(r.error ?? '商品加载失败，请稍后重试。');
          return;
        }
        setError(null);
        setItems((prev) => (more ? [...prev, ...(r.data.items ?? [])] : r.data.items ?? []));
        setCursor(r.data.next_cursor ?? '');
      })
      .catch(() => setError('无法连接 API'));
  };

  useEffect(() => {
    if (serverItems) return;
    load(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [handle]);

  return (
    <Section>
      {error ? <p className="error">{error}</p> : null}
      {!error && items.length === 0 ? <EmptyHint>该分类下暂无商品。</EmptyHint> : null}
      <ProductGrid items={items} columns={columns} />
      {showPagination && cursor ? (
        <div style={{ textAlign: 'center', marginTop: 16 }}>
          <button className="secondary" onClick={() => load(true)}>加载更多</button>
        </div>
      ) : null}
    </Section>
  );
}

export function SearchForm({ settings, ctx }: ThemeComponentProps) {
  const placeholder = str(settings, 'placeholder', 'Search');
  const q = searchParam(ctx, 'q');
  return (
    <Section>
      <form action="/search" method="get" className="row">
        <input type="search" name="q" defaultValue={q} placeholder={placeholder} style={{ minWidth: 280 }} />
        <button type="submit">搜索</button>
      </form>
    </Section>
  );
}

export function SearchResults({ settings, ctx }: ThemeComponentProps) {
  const columns = Number(str(settings, 'columns', '3')) || 3;
  const q = searchParam(ctx, 'q').trim();
  const serverResults = Array.isArray(ctx.data.searchResults) ? (ctx.data.searchResults as ProductSummaryView[]) : null;
  const serverError = ctx.data.searchError === true;
  const [items, setItems] = useState<ProductSummaryView[]>(serverResults ?? []);
  const [searched, setSearched] = useState(Boolean(q && (serverResults !== null || serverError)));
  const [error, setError] = useState<string | null>(
    serverError
      ? (typeof ctx.data.searchErrorMessage === 'string' ? ctx.data.searchErrorMessage : '搜索失败，请稍后重试。')
      : null,
  );

  useEffect(() => {
    if (serverResults !== null || serverError) return;
    if (!q) {
      setItems([]);
      setSearched(false);
      setError(null);
      return;
    }
    let alive = true;
    setSearched(true);
    api<{ items?: ProductSummaryView[] }>(`/api/v1/catalog/search?q=${encodeURIComponent(q)}&limit=20`)
      .then((r) => {
        if (!alive) return;
        if (r.status === 200) {
          setItems(r.data.items ?? []);
          setError(null);
        } else {
          setError(r.error ?? '搜索失败，请稍后重试。');
        }
      })
      .catch(() => alive && setError('无法连接 API'));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q, serverError, serverResults !== null]);

  return (
    <Section>
      {q ? <h2>“{q}” 的搜索结果</h2> : null}
      {!q ? <EmptyHint>输入关键词搜索商品。</EmptyHint> : null}
      {error ? <p className="error">{error}</p> : null}
      {!error && searched && items.length === 0 ? <EmptyHint>没有找到匹配商品。</EmptyHint> : null}
      <ProductGrid items={items} columns={columns} />
    </Section>
  );
}
