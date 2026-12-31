'use client';
// 商品组件：product-detail（blocks 容器）+ 6 个 block 组件 + product-recommendations。
// 动态数据来自公开商品/购物车 API；交互仅使用核心标准加购动作，主题不接触结算/支付。
import { createContext, useContext, useEffect, useMemo, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getTokens, setCartToken } from '@/lib/session';
import { EmptyHint, Section, bool, num, str, type ThemeComponentProps } from './shared';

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
  const state = useProductLoader(ctx.params.id ?? '', ctx);
  const { product, loading, error } = state;
  const layout = str(settings, 'media_layout', 'gallery-left');
  const showSku = bool(settings, 'show_sku', true);

  const sku = product?.skus?.find((s) => s.id === state.skuId);

  if (loading) return <Section><EmptyHint>商品加载中…</EmptyHint></Section>;
  if (error || !product) return <Section><p className="error">{error ?? '商品不存在'}</p></Section>;

  const media = (
    <div style={{
      flex: layout === 'stacked' ? '1 1 100%' : '0 0 320px',
      height: 320, background: 'var(--ns-color-surface)', borderRadius: 'var(--ns-radius-large)',
      display: 'flex', alignItems: 'center', justifyContent: 'center', overflow: 'hidden',
    }}>
      {product.images?.[0]?.url
        ? // eslint-disable-next-line @next/next/no-img-element
          <img src={product.images[0].url} alt={product.name} style={{ maxHeight: 300, maxWidth: '100%' }} />
        : <span className="muted">No image</span>}
    </div>
  );

  return (
    <ProductCtx.Provider value={state}>
      <Section>
        <div style={{ display: 'flex', gap: 32, flexWrap: 'wrap', flexDirection: layout === 'gallery-right' ? 'row-reverse' : 'row' }}>
          {media}
          <div style={{ flex: 1, minWidth: 280 }}>
            <h1 style={{ marginTop: 0 }}>{product.name}</h1>
            {product.brand ? <p className="muted">{product.brand}</p> : null}
            {showSku && sku ? <p className="muted">SKU: {sku.sku_code}</p> : null}
            {/* blocks 按 blockOrder 渲染：price / variant / buy / description / attributes / share */}
            {renderBlocks()}
            {blocks.length === 0 ? <p>{product.description}</p> : null}
          </div>
        </div>
      </Section>
    </ProductCtx.Provider>
  );
}

export function ProductPrice({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const showCompare = bool(settings, 'show_compare_at_price', true);
  const sku = state?.product?.skus?.find((s) => s.id === state.skuId);
  if (!sku) return <p style={{ fontSize: 22, fontWeight: 700 }}>—</p>;
  return (
    <p style={{ fontSize: 22, fontWeight: 700, margin: '8px 0' }}>
      {money(sku.price)}
      {showCompare && sku.compare_at_price && sku.compare_at_price.amount_minor > sku.price.amount_minor ? (
        <s className="muted" style={{ fontSize: 14, fontWeight: 400, marginLeft: 8 }}>{money(sku.compare_at_price)}</s>
      ) : null}
    </p>
  );
}

export function ProductVariantPicker({ settings }: ThemeComponentProps) {
  const state = useProductState();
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
    <div className="ns-variant-picker" style={{ margin: '12px 0' }}>
      {selectOptions.map((o) => (
        <div key={o.id} style={{ marginBottom: 10 }}>
          <label>{o.name}</label>
          {style === 'dropdown' ? (
            <select
              value={state.selectValues[o.id] ?? ''}
              onChange={(e) => chooseOption(o.id, o.name, e.target.value)}
            >
              <option value="">请选择 {o.name}</option>
              {(o.values ?? []).map((v) => <option key={v.value} value={v.value}>{v.value}</option>)}
            </select>
          ) : (
            <div className="row" style={{ gap: 8 }}>
              {(o.values ?? []).map((v) => {
                const active = state.selectValues[o.id] === v.value;
                return (
                  <button
                    type="button"
                    key={v.value}
                    className={active ? '' : 'secondary'}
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
        <div key={o.id} style={{ marginBottom: 10 }}>
          <label>{o.name}（自由文本）</label>
          {o.type === 'textarea' ? (
            <textarea
              rows={3}
              style={{ width: '100%' }}
              value={state.freeText[o.id] ?? ''}
              onChange={(e) => state.setFreeText({ ...state.freeText, [o.id]: e.target.value })}
            />
          ) : (
            <input
              style={{ width: '100%' }}
              value={state.freeText[o.id] ?? ''}
              onChange={(e) => state.setFreeText({ ...state.freeText, [o.id]: e.target.value })}
            />
          )}
        </div>
      ))}

      <div>
        <label>SKU</label>
        <select value={state.skuId} onChange={(e) => state.setSkuId(e.target.value)}>
          <option value="">请选择规格</option>
          {matchedSkus.map((s) => (
            <option key={s.id} value={s.id} disabled={!s.available}>
              {(s.option_values ?? []).map((v) => v.value).join(' / ') || s.sku_code}
              {s.available ? '' : '（缺货）'} — {money(s.price)}
            </option>
          ))}
        </select>
      </div>
    </div>
  );
}

export function ProductBuyButton({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const showQty = bool(settings, 'show_quantity', true);
  // show_dynamic_checkout 为 v1 保留字段：渲染器固定不启用动态结算按钮（锁定交易流程）。
  if (!state) return null;
  const sku = state.product?.skus?.find((s) => s.id === state.skuId);
  return (
    <div className="row" style={{ margin: '16px 0' }}>
      {showQty ? (
        <>
          <label style={{ margin: 0 }}>数量</label>
          <input
            type="number" min={1} max={999} value={state.qty} style={{ width: 90 }}
            onChange={(e) => state.setQty(Math.max(1, Math.min(999, Number(e.target.value) || 1)))}
          />
        </>
      ) : null}
      <button onClick={state.addToCart} disabled={state.busy || !sku?.available}>
        {state.busy ? '…' : '加入购物车'}
      </button>
      <a href="/cart" className="secondary btn">去购物车</a>
      {state.message ? (
        <span className={state.message.startsWith('已加入') ? 'ok' : 'error'}>{state.message}</span>
      ) : null}
    </div>
  );
}

export function ProductDescription({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const heading = str(settings, 'heading');
  const description = state?.product?.description;
  if (!description) return null;
  return (
    <div className="ns-product-description" style={{ marginTop: 24 }}>
      {heading ? <h3>{heading}</h3> : <h3>商品描述</h3>}
      <p style={{ whiteSpace: 'pre-line' }}>{description}</p>
    </div>
  );
}

export function ProductAttributes({ settings }: ThemeComponentProps) {
  const state = useProductState();
  const heading = str(settings, 'heading');
  const showLongText = bool(settings, 'show_long_text', true);
  const attrs = state?.product?.attributes ?? [];
  if (attrs.length === 0) return null;
  return (
    <div className="ns-product-attributes" style={{ marginTop: 16 }}>
      {heading ? <h3>{heading}</h3> : <h3>商品属性</h3>}
      <table>
        <tbody>
          {attrs.map((a) => (
            <tr key={a.name}>
              <th style={{ width: 160 }}>{a.name}</th>
              <td>{showLongText ? (a.display_value ?? a.value) : (a.display_value ?? a.value).slice(0, 120)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function ProductShare({ settings }: ThemeComponentProps) {
  const showCopy = bool(settings, 'show_copy_link', true);
  const [copied, setCopied] = useState(false);
  if (!showCopy) return null;
  return (
    <div className="ns-product-share" style={{ margin: '12px 0' }}>
      <button
        type="button"
        className="secondary"
        onClick={() => {
          if (typeof window !== 'undefined' && navigator.clipboard) {
            navigator.clipboard.writeText(window.location.href).then(() => {
              setCopied(true);
              setTimeout(() => setCopied(false), 1500);
            }).catch(() => undefined);
          }
        }}
      >
        {copied ? '已复制链接' : '复制链接'}
      </button>
    </div>
  );
}

export function ProductRecommendations({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading');
  const limit = num(settings, 'limit', 4);
  const serverRecs = Array.isArray(ctx.data.recommendations)
    ? (ctx.data.recommendations as { id: string; name: string }[])
    : null;
  const [items, setItems] = useState<{ id: string; name: string }[]>(serverRecs ?? []);
  useEffect(() => {
    if (serverRecs) return;
    let alive = true;
    const load = async () => {
      const productId = ctx.params.id;
      if (productId) {
        try {
          const r = await api<{ items?: { id: string; name: string }[] }>(
            `/api/v1/catalog/products/${encodeURIComponent(productId)}/recommendations?limit=${limit}`,
          );
          if (!alive) return;
          if (r.status === 200) {
            setItems(r.data.items ?? []);
            return;
          }
        } catch {
          /* 推荐位失败时回退到商品列表 */
        }
      }
      const r = await api<{ items?: { id: string; name: string }[] }>(`/api/v1/catalog/products?limit=${limit}`);
      if (alive && r.status === 200) setItems(r.data.items ?? []);
    };
    load().catch(() => undefined);
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [limit, ctx.params.id, serverRecs !== null]);
  if (items.length === 0) return null;
  return (
    <Section>
      {heading ? <h2>{heading}</h2> : <h2>猜你喜欢</h2>}
      <div className="grid">
        {items.map((p) => (
          <a key={p.id} href={`/products/${p.id}`} className="card" style={{ color: 'inherit' }}>
            <strong>{p.name}</strong>
          </a>
        ))}
      </div>
    </Section>
  );
}
