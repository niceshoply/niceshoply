'use client';
// Theme Renderer v1 组件共享类型与基础展示件（Aurelle 主题视觉基础）。
// 所有主题文本均以 React 文本节点渲染（自动转义）；richtext 由 RichTextView 构造安全节点。
import { createContext, useContext, type CSSProperties, type ReactNode } from 'react';
import type {
  ResolvedBlock,
  ResolvedSection,
  ThemeRuntimeContext,
} from '@/lib/theme/types';
import { parseRichText } from '@/lib/theme/security';
import { money } from '@/lib/api';
import { productHref, type ProductSummaryView } from '@/lib/theme/adapters';

export interface ThemeComponentProps {
  section: ResolvedSection;
  settings: Record<string, unknown>;
  blocks: ResolvedBlock[];
  ctx: ThemeRuntimeContext;
  /** 按 blockOrder 渲染全部 blocks（父组件决定放置位置）。 */
  renderBlocks: () => ReactNode;
}

export const ThemeRuntimeReactContext = createContext<ThemeRuntimeContext>({
  locale: 'en',
  params: {},
  searchParams: {},
  data: {},
});

export function useThemeRuntime(): ThemeRuntimeContext {
  return useContext(ThemeRuntimeReactContext);
}

export function str(s: Record<string, unknown>, key: string, fallback = ''): string {
  const v = s[key];
  return typeof v === 'string' ? v : fallback;
}

/**
 * 主题资源路径映射（主题 DSL：image 类型设置使用 assets/ 相对路径，如 assets/images/hero.webp）：
 * 映射到 /theme-assets/<rel> 静态资源路由；已以 /、协议或 // 开头的值原样返回（兼容既有数据）。
 */
export function themeAssetSrc(value: string): string {
  if (!value) return '';
  if (/^(?:[a-z][a-z0-9+.-]*:|\/\/|\/)/i.test(value)) return value;
  const rel = value.startsWith('assets/') ? value.slice('assets/'.length) : value;
  return `/theme-assets/${rel}`;
}

export function bool(s: Record<string, unknown>, key: string, fallback = false): boolean {
  const v = s[key];
  return typeof v === 'boolean' ? v : fallback;
}

export function num(s: Record<string, unknown>, key: string, fallback = 0): number {
  const v = s[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

/** 安全链接：空 URL 不渲染锚点；仅允许校验器放行的协议（校验阶段已拦截，这里再兜底）。 */
export function SafeLink({ href, className, children, style }: {
  href: string;
  className?: string;
  children: ReactNode;
  style?: CSSProperties;
}) {
  if (!href) return <span className={className} style={style}>{children}</span>;
  return (
    <a className={className} style={style} href={href} rel={href.startsWith('http') ? 'noopener noreferrer' : undefined}>
      {children}
    </a>
  );
}

/** 受限 richtext 渲染：换行、**粗体**、[安全链接]；绝不使用 dangerouslySetInnerHTML。 */
export function RichTextView({ text, style }: { text: string; style?: CSSProperties }) {
  const tokens = parseRichText(text ?? '');
  return (
    <div className="ns-richtext" style={style}>
      {tokens.map((tok, i) => {
        if (tok.type === 'newline') return <br key={i} />;
        if (tok.type === 'bold') return <strong key={i}>{tok.children?.map((c) => c.text)}</strong>;
        if (tok.type === 'link') {
          return (
            <a key={i} href={tok.href} rel={tok.href?.startsWith('http') ? 'noopener noreferrer' : undefined}>
              {tok.text}
            </a>
          );
        }
        return <span key={i}>{tok.text}</span>;
      })}
    </div>
  );
}

export function EmptyHint({ children }: { children: ReactNode }) {
  return <p className="muted ns-empty">{children}</p>;
}

/** Aurelle 箭头图标（与模板一致的 1.55 线宽线性图标）。 */
export function ArrowIcon() {
  return (
    <svg className="au-icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M2 12h20m-7-7 7 7-7 7" />
    </svg>
  );
}

/** 统一的区块外层：间距与左右留白由 globals.css 的 .ns-section（--au-gutter）控制。 */
export function Section({ children, style, className, id }: {
  children: ReactNode;
  style?: CSSProperties;
  className?: string;
  id?: string;
}) {
  return (
    <section id={id} className={`ns-section${className ? ` ${className}` : ''}`} style={style}>
      {children}
    </section>
  );
}

/** 与 Aurelle `.au-heading` 一致的区块标题行：左侧衬线大标题，右侧「查看全部 →」文本链接。 */
export function SectionHeading({ title, linkHref, linkLabel }: {
  title?: string;
  linkHref?: string;
  linkLabel?: string;
}) {
  if (!title && !(linkHref && linkLabel)) return null;
  return (
    <div className="au-heading">
      {title ? <h2>{title}</h2> : <span aria-hidden="true" />}
      {linkHref && linkLabel ? (
        <SafeLink href={linkHref} className="au-heading-link">
          <span>{linkLabel}</span>
          <ArrowIcon />
        </SafeLink>
      ) : null}
    </div>
  );
}

/** 商品多规格价格区间：最低价与最高价不同时展示区间，单一价格直接展示金额。 */
export function priceLabel(p: ProductSummaryView): string {
  const min = p.price_range?.min;
  const max = p.price_range?.max;
  if (!min) return '';
  if (max && min.amount_minor !== max.amount_minor) return `${money(min)} – ${money(max)}`;
  return money(min);
}

/** Aurelle 商品卡片：4:5 留白摄影图 + 名称 + 价格（悬停轻微放大图片）。链接优先 handle，缺失回退 id（RFC-2027-011）。 */
export function ProductCard({ product }: { product: ProductSummaryView }) {
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const soldOut = product.available === false;
  return (
    <a href={productHref(product)} className="ns-product-card au-card">
      <div className="au-photo">
        {product.image_url ? (
          // eslint-disable-next-line @next/next/no-img-element
          <img src={product.image_url} alt={product.name} loading="lazy" />
        ) : (
          <span className="au-photo-fallback" aria-hidden="true">{product.name.slice(0, 1)}</span>
        )}
        {soldOut ? <span className="au-badge au-badge-soldout">{zh ? '已售罄' : 'Sold out'}</span> : null}
      </div>
      <div className="au-info">
        <span className="au-card-name">{product.name}</span>
        <div className="au-price">{priceLabel(product)}</div>
      </div>
    </a>
  );
}

/** 商品网格：列数来自各组件 settings（2/3/4），移动端由 CSS 收敛为两列。 */
export function ProductGrid({ products, columns, className }: {
  products: ProductSummaryView[];
  columns: number;
  className?: string;
}) {
  const cols = Math.max(1, Math.min(4, Math.round(columns) || 4));
  return (
    <div
      className={`ns-grid au-grid${className ? ` ${className}` : ''}`}
      style={{ '--ns-grid-cols': cols } as CSSProperties}
    >
      {products.map((p) => <ProductCard key={p.id} product={p} />)}
    </div>
  );
}
