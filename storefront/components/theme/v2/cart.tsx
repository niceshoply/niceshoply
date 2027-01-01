'use client';
// 购物车组件：cart-items / cart-summary / cart-checkout-button。
// 数据来自公开购物车 API + X-Cart-Token；数量/删除为核心标准动作，结算仍跳转锁定的 /checkout。
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getCartNote, getTokens, setCartNote, setCartToken } from '@/lib/session';
import { EmptyHint, Section, bool, str, type ThemeComponentProps } from './shared';

const CART_EVENT = 'ns:cart-changed';

interface CartItem {
  id: string;
  product_name: string;
  sku_code: string;
  quantity: number;
  unit_price: unknown;
  line_total: unknown;
  options?: { option_name: string; value: string }[];
  price_changed?: boolean;
}
interface Cart {
  items?: CartItem[];
  subtotal?: unknown;
  grand_total?: unknown;
  currency?: string;
  note?: string;
}

function authHeaders() {
  return { headers: cartHeaders(), token: getTokens()?.access_token ?? null };
}

function useCart() {
  const [cart, setCart] = useState<Cart | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    const r = await api<Cart & { cart_token?: string }>('/api/v1/cart', authHeaders());
    if (r.status === 200) {
      // 游客无令牌时 API 会创建游客车并返回 token，立即落盘以保证后续请求操作同一购物车。
      if (typeof r.data.cart_token === 'string' && r.data.cart_token) setCartToken(r.data.cart_token);
      setCart(r.data);
      setError(null);
    } else if (r.status !== 404) {
      setError(r.error ?? '加载购物车失败');
    } else {
      setCart({ items: [] });
    }
    setLoaded(true);
  }, []);

  useEffect(() => {
    load().catch(() => {
      setError('无法连接 API');
      setLoaded(true);
    });
    const onChange = () => load().catch(() => undefined);
    if (typeof window !== 'undefined') window.addEventListener(CART_EVENT, onChange);
    return () => {
      if (typeof window !== 'undefined') window.removeEventListener(CART_EVENT, onChange);
    };
  }, [load]);

  const notify = () => {
    if (typeof window !== 'undefined') window.dispatchEvent(new Event(CART_EVENT));
  };

  return { cart, loaded, error, reload: load, notify };
}

export function CartItems({ settings }: ThemeComponentProps) {
  const showImage = bool(settings, 'show_image', true);
  const showSku = bool(settings, 'show_sku', true);
  const showQtyEdit = bool(settings, 'show_quantity_edit', true);
  const { cart, loaded, error, reload, notify } = useCart();
  const [message, setMessage] = useState<string | null>(null);
  const items = cart?.items ?? [];

  async function updateQty(itemId: string, quantity: number) {
    const r = await api<Cart>(`/api/v1/cart/items/${itemId}`, {
      method: 'PATCH', body: { quantity }, ...authHeaders(), idem: true,
    });
    if (r.status !== 200) setMessage(r.error ?? '更新失败');
    await reload();
    notify();
  }

  async function removeItem(itemId: string) {
    const r = await api(`/api/v1/cart/items/${itemId}`, {
      method: 'DELETE', ...authHeaders(), idem: true,
    });
    if (r.status !== 204 && r.status !== 200) setMessage(r.error ?? '删除失败');
    await reload();
    notify();
  }

  if (error) return <Section><p className="error">{error}</p></Section>;
  if (!loaded) return <Section><EmptyHint>购物车加载中…</EmptyHint></Section>;
  if (items.length === 0) {
    return (
      <Section>
        <EmptyHint>购物车为空。<a href="/products">去逛逛</a></EmptyHint>
      </Section>
    );
  }

  return (
    <Section>
      {message ? <p className="error">{message}</p> : null}
      <div className="card">
        <table>
          <thead>
            <tr><th>商品</th><th>选项</th><th>单价</th><th>数量</th><th>小计</th><th /></tr>
          </thead>
          <tbody>
            {items.map((it) => (
              <tr key={it.id}>
                <td>
                  <div className="row">
                    {showImage ? (
                      <span style={{ width: 56, height: 56, background: 'var(--ns-color-surface)', borderRadius: 8, display: 'inline-block' }} />
                    ) : null}
                    <span>
                      {it.product_name}
                      {showSku ? <div className="muted">{it.sku_code}</div> : null}
                    </span>
                  </div>
                </td>
                <td>{(it.options ?? []).map((o) => `${o.option_name}: ${o.value}`).join('；')}</td>
                <td>{money(it.unit_price)}{it.price_changed ? <span className="badge">价格已变化</span> : null}</td>
                <td>
                  {showQtyEdit ? (
                    <input
                      type="number" min={0} max={999} defaultValue={it.quantity} style={{ width: 80 }}
                      onChange={(e) => updateQty(it.id, Number(e.target.value)).catch(() => setMessage('更新失败'))}
                    />
                  ) : it.quantity}
                </td>
                <td>{money(it.line_total)}</td>
                <td>
                  <button className="secondary" onClick={() => removeItem(it.id).catch(() => setMessage('删除失败'))}>删除</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Section>
  );
}

export function CartSummary({ settings }: ThemeComponentProps) {
  const showNote = bool(settings, 'show_note', true);
  const showCoupon = bool(settings, 'show_coupon', true);
  const { cart } = useCart();
  const [note, setNote] = useState('');
  useEffect(() => {
    setNote(getCartNote());
  }, []);
  const items = cart?.items ?? [];
  if (items.length === 0) return null;
  return (
    <Section>
      <div className="card" style={{ maxWidth: 420, marginLeft: 'auto' }}>
        <h3>订单摘要</h3>
        <p style={{ display: 'flex', justifyContent: 'space-between' }}>
          <span>小计</span><strong>{money(cart?.subtotal)}</strong>
        </p>
        <p style={{ display: 'flex', justifyContent: 'space-between', fontWeight: 700 }}>
          <span>合计</span><span>{money(cart?.grand_total ?? cart?.subtotal)}</span>
        </p>
        {showCoupon ? (
          <div className="row" style={{ opacity: 0.6 }} title="优惠码功能暂未开放">
            <input placeholder="优惠码（暂未开放）" style={{ flex: 1 }} disabled aria-label="优惠码" />
            <button type="button" className="secondary" disabled>应用</button>
          </div>
        ) : null}
        {showNote ? (
          <label>
            订单备注（结算时随订单提交）
            <textarea
              rows={2}
              style={{ width: '100%' }}
              maxLength={500}
              placeholder="选填，最多 500 字"
              value={note}
              onChange={(e) => {
                setNote(e.target.value);
                setCartNote(e.target.value);
              }}
            />
          </label>
        ) : null}
      </div>
    </Section>
  );
}

export function CartCheckoutButton({ settings }: ThemeComponentProps) {
  const label = str(settings, 'label', 'Checkout');
  const { cart } = useCart();
  const empty = (cart?.items ?? []).length === 0;
  return (
    <Section>
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        {/* 结算页为锁定核心页，主题只能跳转，不能改写金额/支付流程。 */}
        <a className="btn" href="/checkout" aria-disabled={empty} style={empty ? { pointerEvents: 'none', opacity: 0.5 } : undefined}>
          {label}
        </a>
      </div>
    </Section>
  );
}
