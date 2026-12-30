'use client';
import { Suspense, useCallback, useEffect, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { api } from '@/lib/api';
import { ProductCard, type ProductSummary } from '@/components/theme/ProductCard';

function ProductList() {
  const params = useSearchParams();
  const q = params.get('q') ?? '';
  const [query, setQuery] = useState(q);
  const [items, setItems] = useState<ProductSummary[]>([]);
  const [next, setNext] = useState('');
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async (queryText: string, cursor = '') => {
    const url = queryText
      ? `/api/v1/catalog/search?q=${encodeURIComponent(queryText)}&limit=20${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`
      : `/api/v1/catalog/products?limit=20${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`;
    const r = await api<{ items?: ProductSummary[]; next_cursor?: string }>(url);
    if (r.status !== 200) {
      setError(r.error ?? '加载失败');
      return;
    }
    setError(null);
    setItems((prev) => (cursor ? [...prev, ...(r.data.items ?? [])] : r.data.items ?? []));
    setNext(r.data.next_cursor ?? '');
  }, []);

  useEffect(() => {
    load(q).catch(() => setError('无法连接 API'));
  }, [q, load]);

  return (
    <div>
      <h1>全部商品</h1>
      <form
        className="row"
        onSubmit={(e) => {
          e.preventDefault();
          window.location.href = `/products?q=${encodeURIComponent(query)}`;
        }}
      >
        <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="搜索商品名称" />
        <button type="submit">搜索</button>
      </form>
      {error ? <p className="error">{error}</p> : null}
      <div className="grid" style={{ marginTop: 16 }}>
        {items.map((p) => (
          <ProductCard key={p.id} product={p} />
        ))}
      </div>
      {items.length === 0 && !error ? <p className="muted">没有找到商品。</p> : null}
      {next ? (
        <button className="secondary" style={{ marginTop: 16 }} onClick={() => load(q, next).catch(() => setError('加载失败'))}>
          加载更多
        </button>
      ) : null}
    </div>
  );
}

export default function ProductsPage() {
  return (
    <Suspense fallback={<p className="muted">加载中…</p>}>
      <ProductList />
    </Suspense>
  );
}
