'use client';
import { useEffect, useMemo, useState } from 'react';
import { useParams } from 'next/navigation';
import { api, money } from '@/lib/api';
import { cartHeaders, getTokens, setCartToken } from '@/lib/session';

interface OptionValue { id?: string; value: string }
interface ProductOption { id: string; name: string; type: string; values?: OptionValue[] }
interface Sku { id: string; sku_code: string; price: { amount_minor: number; currency: string }; available: boolean; option_values?: { option_id?: string; option_name: string; value: string }[] }
interface Product {
  id: string; handle: string; name: string; description?: string; brand?: string;
  images?: { url: string; alt?: string }[];
  options?: ProductOption[]; skus?: Sku[];
  attributes?: { name: string; value: string; display_value?: string }[];
}
interface CartView { cart_token?: string; items?: unknown[]; grand_total?: unknown }

export default function ProductDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  const [product, setProduct] = useState<Product | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [skuId, setSkuId] = useState('');
  const [selectValues, setSelectValues] = useState<Record<string, string>>({});
  const [freeText, setFreeText] = useState<Record<string, string>>({});
  const [qty, setQty] = useState(1);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api<Product>(`/api/v1/catalog/products/${id}`, { headers: { 'Accept-Language': 'zh-CN,en;q=0.8' } })
      .then((r) => {
        if (r.status !== 200) {
          setError(r.error ?? '商品不存在');
          return;
        }
        setProduct(r.data);
        const first = r.data.skus?.[0];
        if (first) setSkuId(first.id);
      })
      .catch(() => setError('无法连接 API'));
  }, [id]);

  const sku = useMemo(() => product?.skus?.find((s) => s.id === skuId), [product, skuId]);
  const selectOptions = (product?.options ?? []).filter((o) => o.type === 'select');
  const freeOptions = (product?.options ?? []).filter((o) => o.type !== 'select');

  // 选择型选项自动过滤可用 SKU
  const matchedSkus = useMemo(() => {
    if (!product?.skus) return [];
    return product.skus.filter((s) =>
      selectOptions.every((o) => {
        const chosen = selectValues[o.id];
        if (!chosen) return true;
        return (s.option_values ?? []).some((v) => (v.option_id === o.id || v.option_name === o.name) && v.value === chosen);
      }),
    );
  }, [product, selectOptions, selectValues]);

  async function addToCart() {
    if (!product || !sku) return;
    setBusy(true);
    setMessage(null);
    try {
      const options: { option_id: string; value: string }[] = [];
      for (const o of freeOptions) {
        const v = (freeText[o.id] ?? '').trim();
        if (!v) {
          setMessage(`请填写 ${o.name}`);
          return;
        }
        options.push({ option_id: o.id, value: v });
      }
      const tokens = getTokens();
      const res = await api<CartView>('/api/v1/cart/items', {
        method: 'POST',
        body: { sku_id: sku.id, quantity: qty, options },
        headers: cartHeaders(),
        token: tokens?.access_token ?? null,
        idem: true,
      });
      if (res.status !== 201) {
        setMessage(res.error ?? '加入购物车失败');
        return;
      }
      if (res.data.cart_token) setCartToken(res.data.cart_token);
      setMessage(`已加入购物车：${product.name} × ${qty}（${money(sku.price)}）`);
    } catch {
      setMessage('无法连接 API');
    } finally {
      setBusy(false);
    }
  }

  if (error) return <p className="error">{error}</p>;
  if (!product) return <p className="muted">加载中…</p>;

  return (
    <div className="card">
      <div className="row" style={{ alignItems: 'flex-start', gap: 24 }}>
        <div style={{ flex: '0 0 280px', height: 240, background: '#f3f4f6', borderRadius: 8, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
          {product.images?.[0]?.url ? <img src={product.images[0].url} alt={product.name} style={{ maxHeight: 220, maxWidth: '100%' }} /> : <span className="muted">暂无图片</span>}
        </div>
        <div style={{ flex: 1, minWidth: 260 }}>
          <h1 style={{ marginTop: 0 }}>{product.name}</h1>
          {product.brand ? <p className="muted">品牌：{product.brand}</p> : null}
          <p>{product.description}</p>
          <p style={{ fontSize: 22, fontWeight: 700 }}>{sku ? money(sku.price) : '—'}</p>

          {selectOptions.map((o) => (
            <div key={o.id}>
              <label>{o.name}</label>
              <select
                value={selectValues[o.id] ?? ''}
                onChange={(e) => {
                  const next = { ...selectValues, [o.id]: e.target.value };
                  setSelectValues(next);
                  const match = (product.skus ?? []).find((s) =>
                    selectOptions.every((oo) => {
                      const chosen = oo.id === o.id ? e.target.value : next[oo.id];
                      if (!chosen) return true;
                      return (s.option_values ?? []).some((v) => (v.option_id === oo.id || v.option_name === oo.name) && v.value === chosen);
                    }),
                  );
                  if (match) setSkuId(match.id);
                }}
              >
                <option value="">请选择 {o.name}</option>
                {(o.values ?? []).map((v) => (
                  <option key={v.value} value={v.value}>{v.value}</option>
                ))}
              </select>
            </div>
          ))}
          {freeOptions.map((o) => (
            <div key={o.id}>
              <label>{o.name}（自由文本）</label>
              {o.type === 'textarea' ? (
                <textarea value={freeText[o.id] ?? ''} onChange={(e) => setFreeText({ ...freeText, [o.id]: e.target.value })} rows={3} style={{ width: '100%' }} />
              ) : (
                <input value={freeText[o.id] ?? ''} onChange={(e) => setFreeText({ ...freeText, [o.id]: e.target.value })} />
              )}
            </div>
          ))}
          <div>
            <label>SKU</label>
            <select value={matchedSkus.some((s) => s.id === skuId) ? skuId : ''} onChange={(e) => setSkuId(e.target.value)}>
              <option value="">请选择规格</option>
              {matchedSkus.map((s) => (
                <option key={s.id} value={s.id} disabled={!s.available}>
                  {(s.option_values ?? []).map((v) => v.value).join(' / ') || s.sku_code}{s.available ? '' : '（缺货）'} — {money(s.price)}
                </option>
              ))}
            </select>
          </div>
          <div className="row" style={{ marginTop: 12 }}>
            <label style={{ margin: 0 }}>数量</label>
            <input type="number" min={1} max={999} value={qty} onChange={(e) => setQty(Math.max(1, Math.min(999, Number(e.target.value) || 1)))} style={{ width: 90 }} />
            <button onClick={addToCart} disabled={busy || !sku || !sku.available}>加入购物车</button>
            <a href="/cart">去购物车</a>
          </div>
          {message ? <p className={message.startsWith('已加入') ? 'ok' : 'error'}>{message}</p> : null}
          {product.attributes && product.attributes.length > 0 ? (
            <div style={{ marginTop: 16 }}>
              <h3>商品属性</h3>
              <ul>
                {product.attributes.map((a) => (
                  <li key={a.name}><strong>{a.name}</strong>：{a.display_value ?? a.value}</li>
                ))}
              </ul>
            </div>
          ) : null}
        </div>
      </div>
    </div>
  );
}
