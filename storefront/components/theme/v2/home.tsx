'use client';
// 首页/通用组件：hero-banner、featured-collections、featured-products、
// image-with-text、rich-text、newsletter-signup。
import { useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import {
  selectFeaturedCollections,
  type CollectionView,
  type ProductSummaryView,
} from '@/lib/theme/adapters';
import {
  EmptyHint, RichTextView, SafeLink, Section, num, str, type ThemeComponentProps,
} from './shared';

function ProductGrid({ products, columns }: { products: ProductSummaryView[]; columns: number }) {
  return (
    <div
      className="ns-grid"
      style={{
        display: 'grid',
        gap: 'var(--ns-spacing-unit, 4px)',
        gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))`,
      }}
    >
      {products.map((p) => {
        const min = p.price_range?.min;
        const max = p.price_range?.max;
        const price = min && max && min.amount_minor !== max.amount_minor
          ? `${money(min)} – ${money(max)}`
          : money(min);
        return (
          <a key={p.id} href={`/products/${p.id}`} className="ns-product-card card" style={{ color: 'inherit' }}>
            <div style={{ height: 160, background: 'var(--ns-color-surface)', borderRadius: 'var(--ns-radius-medium)', marginBottom: 10, display: 'flex', alignItems: 'center', justifyContent: 'center', overflow: 'hidden' }}>
              {p.image_url
                ? // eslint-disable-next-line @next/next/no-img-element
                  <img src={p.image_url} alt={p.name} style={{ maxHeight: 150, maxWidth: '100%' }} />
                : <span className="muted">No image</span>}
            </div>
            <strong>{p.name}</strong>
            <div style={{ color: 'var(--ns-color-muted)' }}>{price}</div>
          </a>
        );
      })}
    </div>
  );
}

export function HeroBanner({ settings }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const sub = str(settings, 'subheading');
  const image = str(settings, 'image');
  const align = str(settings, 'align', 'center');
  const overlay = num(settings, 'overlay', 30);
  const buttonLabel = str(settings, 'button_label');
  const buttonLink = str(settings, 'button_link');
  return (
    <Section
      style={{
        borderRadius: 'var(--ns-radius-large)',
        overflow: 'hidden',
        background: image
          ? `linear-gradient(rgba(0,0,0,${overlay / 100}), rgba(0,0,0,${overlay / 100})), url(${image}) center/cover`
          : 'linear-gradient(135deg, var(--ns-color-primary), var(--ns-color-text))',
        color: '#fff',
        textAlign: align as 'left' | 'center' | 'right',
        padding: '72px 32px',
      }}
    >
      <h1 style={{ fontSize: 'calc(2rem * var(--ns-typography-heading-scale))', margin: '0 0 12px' }}>{heading}</h1>
      {sub ? <p style={{ maxWidth: 640, margin: align === 'center' ? '0 auto 20px' : '0 0 20px', whiteSpace: 'pre-line' }}>{sub}</p> : null}
      {buttonLabel ? (
        <SafeLink href={buttonLink} className="btn" style={{ background: '#fff', color: 'var(--ns-color-primary)' }}>
          {buttonLabel}
        </SafeLink>
      ) : null}
    </Section>
  );
}

export function FeaturedProducts({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const limit = num(settings, 'limit', 4);
  const columns = Number(str(settings, 'columns', '4')) || 4;
  const collection = str(settings, 'collection');
  const serverItems = Array.isArray(ctx.data.products) ? (ctx.data.products as ProductSummaryView[]) : null;
  const serverError = ctx.data.productsError === true;
  const [items, setItems] = useState<ProductSummaryView[]>(
    serverItems ? serverItems.slice(0, Math.max(0, limit)) : [],
  );
  const [failed, setFailed] = useState(serverError);

  useEffect(() => {
    if (serverItems || serverError) return;
    const params = new URLSearchParams({ limit: String(limit) });
    if (collection) params.set('collection', collection);
    let alive = true;
    api<{ items?: ProductSummaryView[] }>(`/api/v1/catalog/products?${params.toString()}`)
      .then((r) => {
        if (!alive) return;
        if (r.status === 200) setItems((r.data.items ?? []).slice(0, Math.max(0, limit)));
        else setFailed(true);
      })
      .catch(() => alive && setFailed(true));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [limit, collection, serverError, serverItems !== null]);

  const visible = serverItems ? serverItems.slice(0, Math.max(0, limit)) : items;

  return (
    <Section>
      {heading ? <h2>{heading}</h2> : null}
      {failed ? <EmptyHint>商品暂时无法加载。</EmptyHint> : null}
      {!failed && visible.length === 0 ? <EmptyHint>暂无精选商品。</EmptyHint> : null}
      {visible.length > 0 ? <ProductGrid products={visible} columns={columns} /> : null}
    </Section>
  );
}

export function FeaturedCollections({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const limit = num(settings, 'limit', 4);
  const columns = Number(str(settings, 'columns', '4')) || 4;
  const handles = Array.isArray(settings.collections) ? (settings.collections as string[]) : [];
  const serverItems = Array.isArray(ctx.data.collections) ? (ctx.data.collections as CollectionView[]) : null;
  const serverError = ctx.data.collectionsError === true;
  const [clientItems, setClientItems] = useState<CollectionView[]>([]);

  useEffect(() => {
    if (serverItems || serverError) return;
    let alive = true;
    // 公开 API 的 /catalog/collections 不支持 limit/handles，全部取回后在组件内按配置过滤。
    api<{ items?: CollectionView[] }>('/api/v1/catalog/collections')
      .then((r) => {
        if (alive && r.status === 200) setClientItems(r.data.items ?? []);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [serverError, serverItems !== null]);

  const items = serverItems ? selectFeaturedCollections(serverItems, handles, limit) : selectFeaturedCollections(clientItems, handles, limit);
  if (items.length === 0) return null;
  return (
    <Section>
      {heading ? <h2>{heading}</h2> : null}
      <div style={{ display: 'grid', gap: 16, gridTemplateColumns: `repeat(${columns}, minmax(0,1fr))` }}>
        {items.map((c) => (
          <a key={c.id} href={`/collections/${encodeURIComponent(c.handle)}`} className="card" style={{ color: 'inherit' }}>
            {c.image_url ? (
              // eslint-disable-next-line @next/next/no-img-element
              <img src={c.image_url} alt={c.name} style={{ width: '100%', height: 120, objectFit: 'cover', borderRadius: 8 }} />
            ) : null}
            <strong>{c.name}</strong>
            {c.description ? <p className="muted">{c.description}</p> : null}
          </a>
        ))}
      </div>
    </Section>
  );
}

export function ImageWithText({ settings }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const content = str(settings, 'content');
  const image = str(settings, 'image');
  const position = str(settings, 'image_position', 'left');
  const buttonLabel = str(settings, 'button_label');
  const buttonLink = str(settings, 'button_link');
  return (
    <Section>
      <div style={{ display: 'grid', gap: 32, gridTemplateColumns: '1fr 1fr', alignItems: 'center', direction: position === 'right' ? 'rtl' : 'ltr' }}>
        <div style={{ direction: 'ltr' }}>
          {image ? (
            // eslint-disable-next-line @next/next/no-img-element
            <img src={image} alt={heading} style={{ width: '100%', borderRadius: 'var(--ns-radius-large)' }} />
          ) : (
            <div style={{ aspectRatio: '4/3', background: 'var(--ns-color-surface)', borderRadius: 'var(--ns-radius-large)' }} />
          )}
        </div>
        <div style={{ direction: 'ltr' }}>
          {heading ? <h2>{heading}</h2> : null}
          <RichTextView text={content} />
          {buttonLabel ? (
            <SafeLink href={buttonLink} className="btn" style={{ marginTop: 12 }}>{buttonLabel}</SafeLink>
          ) : null}
        </div>
      </div>
    </Section>
  );
}

export function RichText({ settings }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const content = str(settings, 'content');
  const align = str(settings, 'align', 'left');
  if (!heading && !content) return null;
  return (
    <Section style={{ textAlign: align as 'left' | 'center' }}>
      {heading ? <h2>{heading}</h2> : null}
      <RichTextView text={content} />
    </Section>
  );
}

export function NewsletterSignup({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const description = str(settings, 'description');
  const buttonLabel = str(settings, 'button_label', 'Subscribe');
  const [email, setEmail] = useState('');
  const [done, setDone] = useState(false);
  const zh = ctx.locale === 'zh-CN';
  return (
    <Section style={{ background: 'var(--ns-color-surface)', borderRadius: 'var(--ns-radius-large)', textAlign: 'center', padding: '48px 24px' }}>
      {heading ? <h2>{heading}</h2> : null}
      {description ? <p className="muted">{description}</p> : null}
      {done ? (
        <p className="ok">{zh ? '订阅成功，感谢！' : 'Subscribed. Thank you!'}</p>
      ) : (
        <form
          className="row"
          style={{ justifyContent: 'center', marginTop: 12 }}
          onSubmit={(e) => {
            e.preventDefault();
            if (email.includes('@')) setDone(true);
          }}
        >
          <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="email@example.com" style={{ minWidth: 260 }} />
          <button type="submit">{buttonLabel}</button>
        </form>
      )}
    </Section>
  );
}
