'use client';
// 首页/通用组件：hero-banner、featured-collections、featured-products、
// image-with-text、rich-text、newsletter-signup。
// 视觉遵循 Aurelle：全幅摄影首屏 + 衬线标题、留白商品网格、方形分类图、亚麻色图文分栏。
import { useEffect, useState, type CSSProperties } from 'react';
import { api } from '@/lib/api';
import {
  selectFeaturedCollections,
  type CollectionView,
  type ProductSummaryView,
} from '@/lib/theme/adapters';
import {
  ArrowIcon, EmptyHint, ProductGrid, RichTextView, SafeLink, Section, SectionHeading,
  num, str, themeAssetSrc, useThemeRuntime, type ThemeComponentProps,
} from './shared';

export function HeroBanner({ settings }: ThemeComponentProps) {
  const ctx = useThemeRuntime();
  const heading = str(settings, 'heading');
  const sub = str(settings, 'subheading');
  const image = themeAssetSrc(str(settings, 'image'));
  const align = str(settings, 'align', 'center');
  const overlay = num(settings, 'overlay', 30);
  const buttonLabel = str(settings, 'button_label');
  const buttonLink = str(settings, 'button_link');
  const zh = ctx.locale === 'zh-CN';
  const overlayAlpha = Math.max(0, Math.min(80, overlay)) / 100;
  return (
    <section
      className={`ns-section ns-hero au-hero align-${align}`}
      aria-label={heading || (zh ? '精选系列' : 'Featured collections')}
      style={{ '--au-overlay': overlayAlpha } as CSSProperties}
    >
      {image ? (
        // eslint-disable-next-line @next/next/no-img-element
        <img className="au-hero-img" src={image} alt="" fetchPriority="high" />
      ) : <div className="au-hero-fallback" aria-hidden="true" />}
      {heading || sub || buttonLabel ? (
        <div className="au-copy">
          {sub ? <span className="au-eyebrow">{sub}</span> : null}
          {heading ? <h1>{heading}</h1> : null}
          {buttonLabel ? (
            <SafeLink href={buttonLink} className="au-cta">
              <span>{buttonLabel}</span>
              <ArrowIcon />
            </SafeLink>
          ) : null}
        </div>
      ) : null}
    </section>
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
  const zh = ctx.locale === 'zh-CN';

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
  const allHref = collection ? `/collections/${encodeURIComponent(collection)}` : '/products';

  return (
    <Section>
      {heading || visible.length > 0 ? (
        <SectionHeading title={heading} linkHref={allHref} linkLabel={zh ? '查看全部' : 'View all'} />
      ) : null}
      {failed ? <EmptyHint>{zh ? '商品暂时无法加载。' : 'Products are temporarily unavailable.'}</EmptyHint> : null}
      {!failed && visible.length === 0 ? <EmptyHint>{zh ? '暂无精选商品。' : 'No featured products yet.'}</EmptyHint> : null}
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
  const zh = ctx.locale === 'zh-CN';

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

  const items = serverItems
    ? selectFeaturedCollections(serverItems, handles, limit)
    : selectFeaturedCollections(clientItems, handles, limit);
  if (items.length === 0) return null;
  return (
    <Section>
      <SectionHeading
        title={heading}
        linkHref="/collections"
        linkLabel={zh ? '全部分类' : 'All categories'}
      />
      <div className="au-categories" style={{ '--ns-grid-cols': Math.max(1, Math.min(4, Math.round(columns) || 4)) } as CSSProperties}>
        {items.map((c) => (
          <a key={c.id} href={`/collections/${encodeURIComponent(c.handle)}`} className="au-category-card">
            <span className="au-category-media">
              {c.image_url ? (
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
            {c.description ? <span className="au-category-desc">{c.description}</span> : null}
          </a>
        ))}
      </div>
    </Section>
  );
}

export function ImageWithText({ settings }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const content = str(settings, 'content');
  const image = themeAssetSrc(str(settings, 'image'));
  const position = str(settings, 'image_position', 'left');
  const buttonLabel = str(settings, 'button_label');
  const buttonLink = str(settings, 'button_link');
  return (
    <Section className="au-story-section">
      <div className={`au-story${position === 'right' ? ' is-right' : ''}`}>
        <div className="au-story-media">
          {image ? (
            // eslint-disable-next-line @next/next/no-img-element
            <img src={image} alt={heading} loading="lazy" />
          ) : <div className="au-story-placeholder" aria-hidden="true" />}
        </div>
        <div className="au-story-copy">
          {heading ? <h2>{heading}</h2> : null}
          <RichTextView text={content} />
          {buttonLabel ? (
            <SafeLink href={buttonLink} className="au-link">
              <span>{buttonLabel}</span>
              <ArrowIcon />
            </SafeLink>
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
    <Section className={`au-richtext-section align-${align}`}>
      <div className="au-richtext-inner">
        {heading ? <h2>{heading}</h2> : null}
        <RichTextView text={content} />
      </div>
    </Section>
  );
}

export function NewsletterSignup({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const description = str(settings, 'description');
  const zh = ctx.locale === 'zh-CN';
  // 后端尚无订阅/邮件营销接口：不提供假提交，仅展示未开放提示（功能开放后接入真实 API）。
  return (
    <Section className="au-newsletter-section">
      <div className="au-newsletter">
        {heading ? <h2>{heading}</h2> : null}
        {description ? <p className="au-newsletter-desc">{description}</p> : null}
        <p className="au-newsletter-note">{zh ? '订阅功能暂未开放，敬请期待。' : 'Subscriptions are not open yet.'}</p>
      </div>
    </Section>
  );
}
