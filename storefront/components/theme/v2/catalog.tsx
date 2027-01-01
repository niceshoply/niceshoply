'use client';
// 分类与搜索组件：collection-header / collection-filters / collection-product-grid /
// search-form / search-results。
// 路由页服务端已装配 ctx.data（products/nextCursor/collection/collections/searchResults 等）；
// 组件在缺少服务端数据时仍保留浏览器端 API 回退（首页局部使用/独立组件渲染）。
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import type { CollectionView, ProductSummaryView } from '@/lib/theme/adapters';
import {
  ArrowIcon, EmptyHint, ProductGrid, Section, bool, str, type ThemeComponentProps,
} from './shared';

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

function Breadcrumb({ items }: { items: { href?: string; label: string }[] }) {
  return (
    <nav className="au-crumb" aria-label="面包屑">
      {items.map((it, i) => (
        <span key={`${it.label}-${i}`} className="au-crumb-item">
          {i > 0 ? <span className="au-crumb-sep" aria-hidden="true">/</span> : null}
          {it.href ? <a href={it.href}>{it.label}</a> : <span aria-current="page">{it.label}</span>}
        </span>
      ))}
    </nav>
  );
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
      <Section className="au-collection-header">
        <Breadcrumb items={[{ href: '/', label: zh ? '首页' : 'Home' }, { label: zh ? '全部分类' : 'All collections' }]} />
        <h1 className="au-page-title">{zh ? '全部分类' : 'All collections'}</h1>
        {showDescription ? (
          <p className="au-page-lede">{zh ? '按分类浏览全部商品。' : 'Browse products by collection.'}</p>
        ) : null}
        {serverCollections.length === 0 ? <EmptyHint>{zh ? '暂无分类。' : 'No collections yet.'}</EmptyHint> : null}
        {serverCollections.length > 0 ? (
          <div className="au-categories">
            {serverCollections.map((c) => (
              <a key={c.id} href={`/collections/${encodeURIComponent(c.handle)}`} className="au-category-card">
                <span className="au-category-media">
                  {showImage && c.image_url ? (
                    // eslint-disable-next-line @next/next/no-img-element
                    <img src={c.image_url} alt="" loading="lazy" />
                  ) : (
                    <span className="au-category-fallback" aria-hidden="true">{c.name.slice(0, 1)}</span>
                  )}
                  <span className="au-category-name">
                    <span>{c.name}</span>
                    <ArrowIcon />
                  </span>
                </span>
                {showDescription && c.description ? <span className="au-category-desc">{c.description}</span> : null}
              </a>
            ))}
          </div>
        ) : null}
      </Section>
    );
  }

  if (!handle) {
    return (
      <Section className="au-collection-header">
        <Breadcrumb items={[{ href: '/', label: zh ? '首页' : 'Home' }, { label: zh ? '全部商品' : 'All products' }]} />
        <h1 className="au-page-title">{zh ? '全部商品' : 'All products'}</h1>
        {collectionMissing ? <p className="error">{zh ? '该分类不存在或已下线。' : 'Collection not found.'}</p> : null}
      </Section>
    );
  }

  const current = serverCollection ?? col;
  return (
    <Section className="au-collection-header">
      <Breadcrumb
        items={[
          { href: '/', label: zh ? '首页' : 'Home' },
          { href: '/products', label: zh ? '全部商品' : 'Shop' },
          { label: current?.name ?? handle },
        ]}
      />
      {showImage && current?.image_url ? (
        <div className="au-collection-banner">
          {/* eslint-disable-next-line @next/next/no-img-element */}
          <img src={current.image_url} alt={current.name ?? ''} />
        </div>
      ) : null}
      <h1 className="au-page-title">{current?.name ?? handle}</h1>
      {showDescription && current?.description ? <p className="au-page-lede">{current.description}</p> : null}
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
  const hasFilter = currentSort !== 'newest' || Boolean(minPrice) || Boolean(maxPrice);
  const clearHref = queryCollection && !ctx.params.handle
    ? `${routePath}?collection=${encodeURIComponent(queryCollection)}`
    : routePath;

  return (
    <aside className="ns-collection-filters au-filters" data-style={style} aria-label={zh ? '筛选与排序' : 'Filters'}>
      <form method="get" action={routePath} className="au-filter-form">
        {queryCollection && !ctx.params.handle ? (
          <input type="hidden" name="collection" value={queryCollection} />
        ) : null}
        <div className="au-field">
          <label htmlFor="ns-filter-sort">{zh ? '排序' : 'Sort'}</label>
          <select id="ns-filter-sort" name="sort" defaultValue={currentSort}>
            <option value="newest">{zh ? '最新' : 'Newest'}</option>
            <option value="price_asc">{zh ? '价格从低到高' : 'Price: low to high'}</option>
            <option value="price_desc">{zh ? '价格从高到低' : 'Price: high to low'}</option>
            <option value="name_asc">{zh ? '名称升序' : 'Name A–Z'}</option>
          </select>
        </div>
        <div className="au-field">
          <label htmlFor="ns-filter-min">{zh ? '最低价（分）' : 'Min price (minor units)'}</label>
          <input id="ns-filter-min" type="number" name="min_price" min={0} step={1} defaultValue={minPrice} placeholder="0" />
        </div>
        <div className="au-field">
          <label htmlFor="ns-filter-max">{zh ? '最高价（分）' : 'Max price (minor units)'}</label>
          <input id="ns-filter-max" type="number" name="max_price" min={0} step={1} defaultValue={maxPrice} placeholder={zh ? '不限' : 'Any'} />
        </div>
        <div className="au-filter-actions">
          <button type="submit" className="au-solid-btn">{zh ? '应用筛选' : 'Apply filters'}</button>
          {hasFilter ? <a href={clearHref} className="au-link-btn">{zh ? '清除筛选' : 'Clear'}</a> : null}
        </div>
      </form>
      {showCount ? (
        <p className="muted au-filters-note">
          {zh ? '商品数量以列表接口为准' : 'Product counts follow the catalog API.'}
        </p>
      ) : null}
    </aside>
  );
}

export function CollectionProductGrid({ settings, ctx }: ThemeComponentProps) {
  const columns = Number(str(settings, 'columns', '3')) || 3;
  const showPagination = bool(settings, 'show_pagination', true);
  const handle = useCollectionHandle(ctx);
  const zh = ctx.locale === 'zh-CN';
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
    <Section className="au-plp-grid-section">
      {error ? <p className="error">{error}</p> : null}
      {!error && items.length === 0 ? <EmptyHint>{zh ? '该分类下暂无商品。' : 'No products in this collection yet.'}</EmptyHint> : null}
      {items.length > 0 ? <ProductGrid products={items} columns={columns} /> : null}
      {showPagination && cursor ? (
        <div className="au-loadmore">
          <button type="button" className="au-outline-btn" onClick={() => load(true)}>
            {zh ? '加载更多' : 'Load more'}
          </button>
        </div>
      ) : null}
    </Section>
  );
}

export function SearchForm({ settings, ctx }: ThemeComponentProps) {
  const placeholder = str(settings, 'placeholder', '搜索商品');
  const q = searchParam(ctx, 'q');
  const zh = ctx.locale === 'zh-CN';
  return (
    <Section className="au-search-section">
      <Breadcrumb items={[{ href: '/', label: zh ? '首页' : 'Home' }, { label: zh ? '搜索' : 'Search' }]} />
      <h1 className="au-page-title">{zh ? '搜索' : 'Search'}</h1>
      <form action="/search" method="get" className="au-find" role="search">
        <input
          type="search"
          name="q"
          defaultValue={q}
          placeholder={placeholder}
          aria-label={placeholder}
          required
        />
        <button type="submit" className="au-solid-btn">{zh ? '搜索' : 'Search'}</button>
      </form>
    </Section>
  );
}

export function SearchResults({ settings, ctx }: ThemeComponentProps) {
  const columns = Number(str(settings, 'columns', '3')) || 3;
  const q = searchParam(ctx, 'q').trim();
  const zh = ctx.locale === 'zh-CN';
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
    <Section className="au-search-results">
      {q ? (
        <div className="au-results-head">
          <h2 className="au-results-title">
            {zh ? <>“{q}” 的搜索结果</> : <>Results for “{q}”</>}
          </h2>
          {!error && searched ? (
            <span className="muted">{zh ? `共 ${items.length} 件商品` : `${items.length} products`}</span>
          ) : null}
        </div>
      ) : null}
      {!q ? <EmptyHint>{zh ? '输入关键词搜索商品。' : 'Enter a keyword to search products.'}</EmptyHint> : null}
      {error ? <p className="error">{error}</p> : null}
      {!error && searched && items.length === 0 ? <EmptyHint>{zh ? '没有找到匹配商品。' : 'No matching products found.'}</EmptyHint> : null}
      {items.length > 0 ? <ProductGrid products={items} columns={columns} /> : null}
    </Section>
  );
}
