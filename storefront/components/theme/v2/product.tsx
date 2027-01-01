'use client';
// 商品组件：product-detail（blocks 容器）+ 6 个 block 组件 + product-recommendations。
// 动态数据来自公开商品/购物车 API；交互仅使用核心标准加购动作，主题不接触结算/支付。
// 视觉遵循 Aurelle：大图 + 右侧留白信息栏、衬线商品名、方形下拉/按钮与整行深色加购按钮。
import { createContext, useContext, useEffect, useMemo, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getTokens, setCartToken } from '@/lib/session';
import { adaptProductList, type ProductSummaryView } from '@/lib/theme/adapters';
import {
  EmptyHint, ProductGrid, Section, SectionHeading, bool, num, str, useThemeRuntime, type ThemeComponentProps,
} from './shared';

interface OptionValue { value: string }
interface ProductOption { id: string; name: string; type: string; values?: OptionValue[] }
interface Sku {
  id: string;
  sku_code: string;
  price: { amount_minor: number; currency: string };
  compare_at_price?: { amount_minor: number; currency: string };
  available: boolean;
  option_values?: { option_id?: string; option_name: string; value: string }[];
}
interface Product {
  id: string;
  name: string;
  description?: string;
  brand?: string;
  images?: { url: string; alt?: string }[];
  options?: ProductOption[];
  skus?: Sku[];
  attributes?: { name: string; value: string; display_value?: string }[];
}

interface ProductState {
  product: Product | null;
  loading: boolean;
  error: string | null;
  skuId: string;
  setSkuId: (v: string) => void;
  selectValues: Record<string, string>;
  setSelectValues: (v: Record<string, string>) => void;
  freeText: Record<string, string>;
  setFreeText: (v: Record<string, string>) => void;
  qty: number;
  setQty: (n: number) => void;
  busy: boolean;
  message: string | null;
  addToCart: () => void;
}

const ProductCtx = createContext<ProductState | null>(null);

function useProductState(): ProductState | null {
  return useContext(ProductCtx);
}

/**
 * 客户端兜底请求使用的商品 ID：优先服务端装配的商品 id。
 * 别名 URL（/products/{handle}）下 ctx.params.id 是 handle，不能直接用于仅接受 UUID 的详情/推荐端点（RFC-2027-011）。
 */
function productIdFromContext(ctx: ThemeComponentProps['ctx']): string {
  const product = ctx.data.product;
  if (product && typeof product === 'object' && typeof (product as { id?: unknown }).id === 'string') {
    return (product as { id: string }).id;
  }
  return ctx.params.id ?? '';
}

function useProductLoader(productId: string, ctx?: ThemeComponentProps['ctx']): ProductState {
  const initialProduct = ctx?.data.product && typeof ctx.data.product === 'object'
    ? (ctx.data.product as Product)
    : null;
  const serverError = typeof ctx?.data.productError === 'string' ? ctx.data.productError : null;
  const initialId = initialProduct?.id ?? '';
  const [product, setProduct] = useState<Product | null>(initialProduct);
  const [loading, setLoading] = useState(!initialProduct && !serverError);
  const [error, setError] = useState<string | null>(serverError);
  const [skuId, setSkuId] = useState(initialProduct?.skus?.[0]?.id ?? '');
  const [selectValues, setSelectValues] = useState<Record<string, string>>({});
  const [freeText, setFreeText] = useState<Record<string, string>>({});
  const [qty, setQty] = useState(1);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState<string | null>(null);

  useEffect(() => {
    if (initialProduct) {
      setProduct(initialProduct);
      setSkuId(initialProduct.skus?.[0]?.id ?? '');
      setError(null);
      setLoading(false);
      return;
    }
    if (serverError) {
      setProduct(null);
      setError(serverError);
      setLoading(false);
      return;
    }
    if (!productId) {
      setLoading(false);
      setError('缺少商品标识');
      return;
    }
    let alive = true;
    setLoading(true);
    setError(null);
    api<Product>(`/api/v1/catalog/products/${encodeURIComponent(productId)}`, { headers: { 'Accept-Language': 'zh-CN,en;q=0.8' } })
      .then((r) => {
        if (!alive) return;
        if (r.status === 200) {
          setProduct(r.data);
          setSkuId(r.data.skus?.[0]?.id ?? '');
        } else {
          setError(r.error ?? '商品不存在');
        }
      })
      .catch(() => alive && setError('无法连接 API'))
      .finally(() => alive && setLoading(false));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [productId, initialId, serverError]);

  function addToCart() {
    if (!product) return;
    const sku = product.skus?.find((s) => s.id === skuId);
    if (!sku) {
      setMessage('请选择规格');
      return;
    }
    setBusy(true);
    setMessage(null);
    const options: { option_id: string; value: string }[] = [];
    const freeOptions = (product.options ?? []).filter((o) => o.type !== 'select');
    for (const o of freeOptions) {
      const v = (freeText[o.id] ?? '').trim();
      if (!v) {
        setMessage(`请填写 ${o.name}`);
        setBusy(false);
        return;
      }
      options.push({ option_id: o.id, value: v });
    }
    const tokens = getTokens();
    api<{ cart_token?: string }>('/api/v1/cart/items', {
      method: 'POST',
      body: { sku_id: sku.id, quantity: qty, options },
      headers: cartHeaders(),
      token: tokens?.access_token ?? null,
      idem: true,
    })
      .then((res) => {
        if (res.status === 201) {
          if (res.data.cart_token) setCartToken(res.data.cart_token);
          if (typeof window !== 'undefined') window.dispatchEvent(new Event('ns:cart-changed'));
          setMessage(`已加入购物车：${product.name} × ${qty}`);
        } else {
          setMessage(res.error ?? '加入购物车失败');
        }
      })
      .catch(() => setMessage('无法连接 API'))
      .finally(() => setBusy(false));
  }

  return {
    product, loading, error, skuId, setSkuId,
    selectValues, setSelectValues, freeText, setFreeText,
    qty, setQty, busy, message, addToCart,
  };
}

export function ProductDetail(props: ThemeComponentProps) {
  const { settings, blocks, renderBlocks, ctx } = props;
  const state = useProductLoader(productIdFromContext(ctx), ctx);
  const { product, loading, error } = state;
  const layout = str(settings, 'media_layout', 'gallery-left');
  const showSku = bool(settings, 'show_sku', true);
  const zh = ctx.locale === 'zh-CN';

  const sku = product?.skus?.find((s) => s.id === state.skuId);

  if (loading) return <Section><EmptyHint>{zh ? '商品加载中…' : 'Loading product…'}</EmptyHint></Section>;
  if (error || !product) return <Section><p className="error">{error ?? (zh ? '商品不存在' : 'Product not found')}</p></Section>;

  const images = product.images ?? [];

  return (
    <ProductCtx.Provider value={state}>
      <Section className={`au-pdp-section layout-${layout}`}>
        <nav className="au-crumb" aria-label="面包屑">
          <span className="au-crumb-item"><a href="/">{zh ? '首页' : 'Home'}</a></span>
          <span className="au-crumb-item"><span className="au-crumb-sep" aria-hidden="true">/</span><a href="/products">{zh ? '全部商品' : 'Shop'}</a></span>
          <span className="au-crumb-item"><span className="au-crumb-sep" aria-hidden="true">/</span><span aria-current="page">{product.name}</span></span>
        </nav>
        <div className="au-pdp">
          <div className="au-pdp-media">
            {images.length > 0 ? images.slice(0, 6).map((img, i) => (
              <div key={`${img.url}-${i}`} className={`au-pdp-image${i === 0 ? ' is-main' : ''}`}>
                {/* eslint-disable-next-line @next/next/no-img-element */}
                <img src={img.url} alt={img.alt || product.name} loading={i === 0 ? 'eager' : 'lazy'} />
              </div>
            )) : (
              <div className="au-pdp-image is-main au-pdp-placeholder" aria-hidden="true">
                <span>{product.name.slice(0, 1)}</span>
              </div>
            )}
          </div>
          <div className="au-pdp-info">
            <span className="au-eyebrow">{product.brand || 'Aurelle'}</span>
            <h1 className="au-pdp-title">{product.name}</h1>
            {showSku && sku ? <p className="au-pdp-sku muted">SKU: {sku.sku_code}</p> : null}
            {/* blocks 按 blockOrder 渲染：price / variant / buy / description / attributes / share */}
            {renderBlocks()}
            {blocks.length === 0 ? <p className="ns-richtext au-pdp-desc">{product.description}</p> : null}
          </div>
        </div>
      </Section>
    </ProductCtx.Provider>
  );
}

export function ProductPrice({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const showCompare = bool(settings, 'show_compare_at_price', true);
  const sku = state?.product?.skus?.find((s) => s.id === state.skuId);
  if (!sku) return <p className="au-pdp-price">—</p>;
  return (
    <p className="au-pdp-price">
      <span>{money(sku.price)}</span>
      {showCompare && sku.compare_at_price && sku.compare_at_price.amount_minor > sku.price.amount_minor ? (
        <s className="au-pdp-compare">{money(sku.compare_at_price)}</s>
      ) : null}
      {!sku.available ? <span className="au-badge au-badge-soldout">{zh ? '已售罄' : 'Sold out'}</span> : null}
    </p>
  );
}

export function ProductVariantPicker({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const style = str(settings, 'style', 'buttons');
  const product = state?.product;
  const selectOptions = (product?.options ?? []).filter((o) => o.type === 'select');
  const freeOptions = (product?.options ?? []).filter((o) => o.type !== 'select');

  const matchedSkus = useMemo(() => {
    if (!product?.skus) return [];
    return product.skus.filter((s) =>
      selectOptions.every((o) => {
        const chosen = state?.selectValues[o.id];
        if (!chosen) return true;
        return (s.option_values ?? []).some((v) => (v.option_id === o.id || v.option_name === o.name) && v.value === chosen);
      }),
    );
  }, [product, selectOptions, state?.selectValues]);

  if (!state || !product) return null;

  function chooseOption(optionId: string, optionName: string, value: string) {
    if (!state || !product) return;
    const next = { ...state.selectValues, [optionId]: value };
    state.setSelectValues(next);
    // 与旧版商品页一致：选择规格后自动匹配首个可用 SKU。
    const match = (product.skus ?? []).find((s) =>
      selectOptions.every((o) => {
        const chosen = o.id === optionId ? value : next[o.id];
        if (!chosen) return true;
        return (s.option_values ?? []).some((v) => (v.option_id === o.id || v.option_name === o.name) && v.value === chosen);
      }),
    );
    if (match) state.setSkuId(match.id);
  }

  return (
    <div className="ns-variant-picker au-variant-picker">
      {selectOptions.map((o) => (
        <div key={o.id} className="au-field-block">
          <label htmlFor={`ns-opt-${o.id}`}>{o.name}</label>
          {style === 'dropdown' ? (
            <select
              id={`ns-opt-${o.id}`}
              className="au-select"
              value={state.selectValues[o.id] ?? ''}
              onChange={(e) => chooseOption(o.id, o.name, e.target.value)}
            >
              <option value="">{zh ? `请选择 ${o.name}` : `Select ${o.name}`}</option>
              {(o.values ?? []).map((v) => <option key={v.value} value={v.value}>{v.value}</option>)}
            </select>
          ) : (
            <div className="au-option-buttons" role="group" aria-label={o.name}>
              {(o.values ?? []).map((v) => {
                const active = state.selectValues[o.id] === v.value;
                return (
                  <button
                    type="button"
                    key={v.value}
                    aria-pressed={active}
                    className={`au-option-btn${active ? ' is-active' : ''}`}
                    onClick={() => chooseOption(o.id, o.name, v.value)}
                  >
                    {v.value}
                  </button>
                );
              })}
            </div>
          )}
        </div>
      ))}

      {freeOptions.map((o) => (
        <div key={o.id} className="au-field-block">
          <label htmlFor={`ns-opt-free-${o.id}`}>{zh ? `${o.name}（自由文本）` : `${o.name} (free text)`}</label>
          {o.type === 'textarea' ? (
            <textarea
              id={`ns-opt-free-${o.id}`}
              rows={3}
              value={state.freeText[o.id] ?? ''}
              onChange={(e) => state.setFreeText({ ...state.freeText, [o.id]: e.target.value })}
            />
          ) : (
            <input
              id={`ns-opt-free-${o.id}`}
              value={state.freeText[o.id] ?? ''}
              onChange={(e) => state.setFreeText({ ...state.freeText, [o.id]: e.target.value })}
            />
          )}
        </div>
      ))}

      <div className="au-field-block">
        <label htmlFor="ns-sku-select">SKU</label>
        <select id="ns-sku-select" className="au-select" value={state.skuId} onChange={(e) => state.setSkuId(e.target.value)}>
          <option value="">{zh ? '请选择规格' : 'Select variant'}</option>
          {matchedSkus.map((s) => (
            <option key={s.id} value={s.id} disabled={!s.available}>
              {(s.option_values ?? []).map((v) => v.value).join(' / ') || s.sku_code}
              {s.available ? '' : (zh ? '（缺货）' : ' (sold out)')} — {money(s.price)}
            </option>
          ))}
        </select>
      </div>
    </div>
  );
}

export function ProductBuyButton({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const showQty = bool(settings, 'show_quantity', true);
  // show_dynamic_checkout 为 v1 保留字段：渲染器固定不启用动态结算按钮（锁定交易流程）。
  if (!state) return null;
  const sku = state.product?.skus?.find((s) => s.id === state.skuId);
  const soldOut = sku ? !sku.available : false;
  return (
    <div className="au-buy">
      {showQty ? (
        <div className="au-buy-qty">
          <label htmlFor="ns-buy-qty">{zh ? '数量' : 'Qty'}</label>
          <input
            id="ns-buy-qty"
            type="number"
            min={1}
            max={999}
            value={state.qty}
            onChange={(e) => state.setQty(Math.max(1, Math.min(999, Number(e.target.value) || 1)))}
          />
        </div>
      ) : null}
      <div className="au-buy-actions">
        <button
          type="button"
          className="au-solid-btn au-add-to-cart"
          onClick={state.addToCart}
          disabled={state.busy || !sku?.available}
        >
          {state.busy ? '…' : soldOut ? (zh ? '已售罄' : 'Sold out') : (zh ? '加入购物车' : 'Add to cart')}
        </button>
        <a href="/cart" className="au-outline-btn">{zh ? '去购物车' : 'View bag'}</a>
      </div>
      {state.message ? (
        <p className={`au-buy-msg ${state.message.startsWith('已加入') ? 'ok' : 'error'}`} role="status">{state.message}</p>
      ) : null}
    </div>
  );
}

export function ProductDescription({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const ctx = useThemeRuntime();
  const heading = str(settings, 'heading');
  const description = state?.product?.description;
  if (!description) return null;
  return (
    <div className="ns-product-description au-pdp-block">
      <h3 className="au-pdp-block-title">{heading || (ctx.locale === 'zh-CN' ? '商品描述' : 'Description')}</h3>
      <p className="au-pdp-desc">{description}</p>
    </div>
  );
}

export function ProductAttributes({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const ctx = useThemeRuntime();
  const heading = str(settings, 'heading');
  const showLongText = bool(settings, 'show_long_text', true);
  const attrs = state?.product?.attributes ?? [];
  if (attrs.length === 0) return null;
  return (
    <div className="ns-product-attributes au-pdp-block">
      <h3 className="au-pdp-block-title">{heading || (ctx.locale === 'zh-CN' ? '商品属性' : 'Details')}</h3>
      <table className="au-spec-table">
        <tbody>
          {attrs.map((a) => (
            <tr key={a.name}>
              <th scope="row">{a.name}</th>
              <td>{showLongText ? (a.display_value ?? a.value) : (a.display_value ?? a.value).slice(0, 120)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function ProductShare({ settings }: ThemeComponentProps) {
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const showCopy = bool(settings, 'show_copy_link', true);
  const [copied, setCopied] = useState(false);
  if (!showCopy) return null;
  return (
    <div className="ns-product-share au-pdp-block au-pdp-share">
      <button
        type="button"
        className="au-outline-btn"
        onClick={() => {
          if (typeof window !== 'undefined' && navigator.clipboard) {
            navigator.clipboard.writeText(window.location.href).then(() => {
              setCopied(true);
              setTimeout(() => setCopied(false), 1500);
            }).catch(() => undefined);
          }
        }}
      >
        {copied ? (zh ? '已复制链接' : 'Link copied') : (zh ? '复制链接' : 'Copy link')}
      </button>
    </div>
  );
}

export function ProductRecommendations({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const limit = num(settings, 'limit', 4);
  const zh = ctx.locale === 'zh-CN';
  const serverRecs = Array.isArray(ctx.data.recommendations)
    ? (ctx.data.recommendations as ProductSummaryView[])
    : null;
  const productId = productIdFromContext(ctx);
  const [items, setItems] = useState<ProductSummaryView[]>(serverRecs ?? []);
  useEffect(() => {
    if (serverRecs) return;
    let alive = true;
    const load = async () => {
      if (productId) {
        try {
          const r = await api<unknown>(
            `/api/v1/catalog/products/${encodeURIComponent(productId)}/recommendations?limit=${limit}`,
          );
          if (!alive) return;
          if (r.status === 200) {
            setItems(adaptProductList(r.data).items.slice(0, Math.max(0, limit)));
            return;
          }
        } catch {
          /* 推荐位失败时回退到商品列表 */
        }
      }
      const r = await api<unknown>(`/api/v1/catalog/products?limit=${limit}`);
      if (alive && r.status === 200) setItems(adaptProductList(r.data).items.slice(0, Math.max(0, limit)));
    };
    load().catch(() => undefined);
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [limit, productId, serverRecs !== null]);
  const visible = serverRecs ? serverRecs.slice(0, Math.max(0, limit)) : items;
  if (visible.length === 0) return null;
  return (
    <Section className="au-recommendations">
      <SectionHeading title={heading || (zh ? '猜你喜欢' : 'You may also like')} />
      <ProductGrid products={visible} columns={Math.min(4, Math.max(2, visible.length))} />
    </Section>
  );
}
