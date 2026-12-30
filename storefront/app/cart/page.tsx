'use client';
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getTokens } from '@/lib/session';

interface CartItem { id: string; product_name: string; sku_code: string; quantity: number; unit_price: unknown; line_total: unknown; options?: { option_name: string; value: string }[]; price_changed?: boolean; available?: number }
interface Cart { items?: CartItem[]; subtotal?: unknown; grand_total?: unknown; currency?: string }

export default function CartPage() {
  const [cart, setCart] = useState<Cart | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  const load = useCallback(async () => {
    const r = await api<Cart>('/api/v1/cart', { headers: cartHeaders(), token: getTokens()?.access_token ?? null });
    if (r.status === 200) setCart(r.data);
    else if (r.status !== 404) setError(r.error ?? '加载购物车失败');
  }, []);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  async function updateQty(itemId: string, quantity: number) {
    const r = await api<Cart>(`/api/v1/cart/items/${itemId}`, {
      method: 'PATCH', body: { quantity }, headers: cartHeaders(), token: getTokens()?.access_token ?? null, idem: true,
    });
    if (r.status !== 200) setMessage(r.error ?? '更新失败');
    await load();
  }

  async function removeItem(itemId: string) {
    const r = await api(`/api/v1/cart/items/${itemId}`, { method: 'DELETE', headers: cartHeaders(), token: getTokens()?.access_token ?? null, idem: true });
    if (r.status !== 204 && r.status !== 200) setMessage(r.error ?? '删除失败');
    await load();
  }

  const items = cart?.items ?? [];
  return (
    <div>
      <h1>购物车</h1>
      {error ? <p className="error">{error}</p> : null}
      {message ? <p className="error">{message}</p> : null}
      {items.length === 0 ? (
        <p className="muted">购物车为空。<a href="/products">去逛逛</a></p>
      ) : (
        <div className="card">
          <table>
            <thead><tr><th>商品</th><th>选项</th><th>单价</th><th>数量</th><th>小计</th><th></th></tr></thead>
            <tbody>
              {items.map((it) => (
                <tr key={it.id}>
                  <td>{it.product_name}<div className="muted">{it.sku_code}</div></td>
                  <td>{(it.options ?? []).map((o) => `${o.option_name}: ${o.value}`).join('；')}</td>
                  <td>{money(it.unit_price)} {it.price_changed ? <span className="badge">价格已变化</span> : null}</td>
                  <td>
                    <input type="number" min={0} max={999} value={it.quantity} onChange={(e) => updateQty(it.id, Number(e.target.value)).catch(() => setMessage('更新失败'))} style={{ width: 80 }} />
                  </td>
                  <td>{money(it.line_total)}</td>
                  <td><button className="secondary" onClick={() => removeItem(it.id).catch(() => setMessage('删除失败'))}>删除</button></td>
                </tr>
              ))}
            </tbody>
          </table>
          <p style={{ textAlign: 'right', fontWeight: 700 }}>小计：{money(cart?.subtotal)}</p>
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <a className="btn" href="/checkout">去结算</a>
          </div>
        </div>
      )}
    </div>
  );
}
