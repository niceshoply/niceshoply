'use client';
import type { ThemeComponentProps } from './registry';
import { money } from '@/lib/api';

export interface ProductSummary {
  id: string;
  handle: string;
  name: string;
  price_range?: { min?: { amount_minor: number; currency: string }; max?: { amount_minor: number; currency: string } };
  image_url?: string;
  available?: boolean;
}

export function ProductCard(props: ThemeComponentProps) {
  const p = props.product as ProductSummary | undefined;
  if (!p) return null;
  const min = p.price_range?.min;
  const max = p.price_range?.max;
  const price = min && max && min.amount_minor !== max.amount_minor ? `${money(min)} – ${money(max)}` : money(min);
  return (
    <a className="card" href={`/products/${p.id}`} style={{ display: 'block', color: 'inherit' }}>
      <div style={{ height: 140, background: '#f3f4f6', borderRadius: 8, marginBottom: 10, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
        {p.image_url ? <img src={p.image_url} alt={p.name} style={{ maxHeight: 120, maxWidth: '100%' }} /> : <span className="muted">暂无图片</span>}
      </div>
      <strong>{p.name}</strong>
      <div>{price}</div>
      <div className="muted">{p.available === false ? '暂时缺货' : '现货'}</div>
    </a>
  );
}
