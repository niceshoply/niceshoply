'use client';
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import { ProductCard, type ProductSummary } from '@/components/theme/ProductCard';
import { Hero } from '@/components/theme/Hero';

export default function HomePage() {
  const [items, setItems] = useState<ProductSummary[]>([]);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api<{ items?: ProductSummary[] }>('/api/v1/catalog/products?limit=8')
      .then((r) => {
        if (r.status === 200) setItems(r.data.items ?? []);
        else setError(r.error ?? '加载失败');
      })
      .catch(() => setError('无法连接 API'));
  }, []);

  return (
    <div>
      <Hero title="欢迎来到 NiceShoply" subtitle="模块化电商内核 · 默认主题骨架" />
      <h2>精选商品</h2>
      {error ? <p className="error">{error}</p> : null}
      <div className="grid">
        {items.map((p) => (
          <ProductCard key={p.id} product={p} />
        ))}
      </div>
      {items.length === 0 && !error ? <p className="muted">暂无商品（请先执行 seed）。</p> : null}
    </div>
  );
}
