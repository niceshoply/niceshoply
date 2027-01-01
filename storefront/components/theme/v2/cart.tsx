'use client';
// 购物车组件：cart-items / cart-summary / cart-checkout-button。
// 数据来自公开购物车 API + X-Cart-Token；数量/删除为核心标准动作，结算仍跳转锁定的 /checkout。
// 视觉遵循 Aurelle：编辑式购物车行（图片/名称/数量步进/行小计/删除）+ 亚麻色订单摘要。
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getCartNote, getTokens, setCartNote, setCartToken } from '@/lib/session';
import { EmptyHint, Section, bool, str, useThemeRuntime, type ThemeComponentProps } from './shared';

const CART_EVENT = 'ns:cart-changed';

interface CartItem {
  id: string;
  product_name: string;
  sku_code: string;
  quantity: number;
  unit_price: unknown;
  line_total: unknown;
  image_url?: string | null;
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
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const showImage = bool(settings, 'show_image', true);
  const showSku = bool(settings, 'show_sku', true);
  const showQtyEdit = bool(settings, 'show_quantity_edit', true);
  const { cart, loaded, error, reload, notify } = useCart();
  const [message, setMessage] = useState<string | null>(null);
  const items = cart?.items ?? [];

  async function updateQty(itemId: string, quantity: number) {
    const qty = Math.max(1, Math.min(999, Math.round(quantity) || 1));
    const r = await api<Cart>(`/api/v1/cart/items/${itemId}`, {
      method: 'PATCH', body: { quantity: qty }, ...authHeaders(), idem: true,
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
  if (!loaded) return <Section><EmptyHint>{zh ? '购物车加载中…' : 'Loading your bag…'}</EmptyHint></Section>;
  if (items.length === 0) {
    return (
      <Section className="au-cart-section">
        <nav className="au-crumb" aria-label="面包屑">
          <span className="au-crumb-item"><a href="/">{zh ? '首页' : 'Home'}</a></span>
          <span className="au-crumb-item"><span className="au-crumb-sep" aria-hidden="true">/</span><span aria-current="page">{zh ? '购物车' : 'Shopping bag'}</span></span>
        </nav>
        <h1 className="au-page-title">{zh ? '购物车' : 'Shopping bag'}</h1>
        <div className="au-empty-state">
          <p>{zh ? '购物车为空。' : 'Your bag is empty.'}</p>
          <a href="/products" className="au-solid-btn">{zh ? '去逛逛' : 'Continue shopping'}</a>
        </div>
      </Section>
    );
  }

  return (
    <Section className="au-cart-section">
      <nav className="au-crumb" aria-label="面包屑">
        <span className="au-crumb-item"><a href="/">{zh ? '首页' : 'Home'}</a></span>
        <span className="au-crumb-item"><span className="au-crumb-sep" aria-hidden="true">/</span><span aria-current="page">{zh ? '购物车' : 'Shopping bag'}</span></span>
      </nav>
      <h1 className="au-page-title">{zh ? '购物车' : 'Shopping bag'}</h1>
      {message ? <p className="error" role="alert">{message}</p> : null}
      <div className="au-cart-lines">
        {items.map((it) => (
          <div key={it.id} className="au-cart-line">
            {showImage ? (
              <div className="au-cart-thumb">
                {it.image_url ? (
                  // eslint-disable-next-line @next/next/no-img-element
                  <img src={it.image_url} alt={it.product_name} />
                ) : (
                  <span aria-hidden="true">{it.product_name.slice(0, 1)}</span>
                )}
              </div>
            ) : null}
            <div className="au-cart-item-info">
              <strong className="au-cart-name">{it.product_name}</strong>
              {showSku && it.sku_code ? <small className="muted">{it.sku_code}</small> : null}
              {(it.options ?? []).length > 0 ? (
                <small className="muted">{(it.options ?? []).map((o) => `${o.option_name}: ${o.value}`).join('；')}</small>
              ) : null}
              {it.price_changed ? <span className="badge">价格已变化</span> : null}
              <span className="au-cart-unit muted">{money(it.unit_price)}</span>
            </div>
            <div className="au-cart-qty">
              {showQtyEdit ? (
                <div className="au-qty-stepper">
                  <button
                    type="button"
                    className="au-qty-btn"
                    aria-label={zh ? '减少数量' : 'Decrease quantity'}
                    disabled={it.quantity <= 1}
                    onClick={() => updateQty(it.id, it.quantity - 1).catch(() => setMessage('更新失败'))}
                  >−</button>
                  <input
                    key={`${it.id}-${it.quantity}`}
                    type="number"
                    min={1}
                    max={999}
                    defaultValue={it.quantity}
                    aria-label={zh ? '数量' : 'Quantity'}
                    onChange={(e) => {
                      const v = Number(e.target.value);
                      if (Number.isFinite(v) && v >= 1) updateQty(it.id, v).catch(() => setMessage('更新失败'));
                    }}
                  />
                  <button
                    type="button"
                    className="au-qty-btn"
                    aria-label={zh ? '增加数量' : 'Increase quantity'}
                    disabled={it.quantity >= 999}
                    onClick={() => updateQty(it.id, it.quantity + 1).catch(() => setMessage('更新失败'))}
                  >+</button>
                </div>
              ) : <span>{it.quantity}</span>}
            </div>
            <div className="au-cart-line-total">{money(it.line_total)}</div>
            <button
              type="button"
              className="au-link-btn au-cart-remove"
              onClick={() => removeItem(it.id).catch(() => setMessage('删除失败'))}
            >
              {zh ? '删除' : 'Remove'}
            </button>
          </div>
        ))}
      </div>
    </Section>
  );
}

export function CartSummary({ settings }: ThemeComponentProps) {
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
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
    <Section className="au-cart-summary-section">
      <div className="au-summary">
        <h2 className="au-summary-title">{zh ? '订单摘要' : 'Order summary'}</h2>
        <div className="au-summary-row">
          <span>{zh ? '小计' : 'Subtotal'}</span>
          <strong>{money(cart?.subtotal)}</strong>
        </div>
        <div className="au-summary-row is-total">
          <span>{zh ? '合计' : 'Total'}</span>
          <span>{money(cart?.grand_total ?? cart?.subtotal)}</span>
        </div>
        <p className="muted au-summary-shipping">
          {zh ? '运费与税费将在结算时计算。' : 'Shipping and taxes are calculated at checkout.'}
        </p>
        {showCoupon ? (
          <div className="au-coupon" title={zh ? '优惠码功能暂未开放' : 'Coupons are not available yet'}>
            <input
              placeholder={zh ? '优惠码（暂未开放）' : 'Promo code (coming soon)'}
              disabled
              aria-label={zh ? '优惠码' : 'Promo code'}
            />
            <button type="button" className="au-outline-btn" disabled>{zh ? '应用' : 'Apply'}</button>
          </div>
        ) : null}
        {showNote ? (
          <label className="au-field-block au-note-field" htmlFor="ns-cart-note">
            <span>{zh ? '订单备注（结算时随订单提交）' : 'Order note (submitted at checkout)'}</span>
            <textarea
              id="ns-cart-note"
              rows={3}
              maxLength={500}
              placeholder={zh ? '选填，最多 500 字' : 'Optional, up to 500 characters'}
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
  const ctx = useThemeRuntime();
  const zh = ctx.locale === 'zh-CN';
  const label = str(settings, 'label', zh ? '去结算' : 'Checkout');
  const { cart, loaded } = useCart();
  const empty = (cart?.items ?? []).length === 0;
  // 空车时购物车页只保留空车提示（与 cart-summary 一致），不渲染禁用状态的结算条。
  if (loaded && empty) return null;
  return (
    <Section className="au-cart-checkout-section">
      <div className="au-cart-checkout">
        {/* 结算页为锁定核心页，主题只能跳转，不能改写金额/支付流程。 */}
        <a
          className={`au-solid-btn au-checkout-btn${empty ? ' is-disabled' : ''}`}
          href="/checkout"
          aria-disabled={empty}
          onClick={empty ? (e) => e.preventDefault() : undefined}
        >
          {label}
        </a>
      </div>
    </Section>
  );
}
