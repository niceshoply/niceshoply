'use client';
import { useCallback, useEffect, useState } from 'react';
import { useParams } from 'next/navigation';
import { api, money } from '@/lib/api';
import { cartHeaders, getTokens } from '@/lib/session';
import { OrderStatusBadge } from '@/components/theme/OrderStatusBadge';

interface OrderItem { id: string; product_name: string; sku_code: string; quantity: number; unit_price: unknown; options?: { option_name: string; value: string }[] }
interface Order {
  id: string; order_number: string; status: string; payment_status: string; fulfillment_status: string; refund_status: string;
  subtotal: unknown; shipping_total: unknown; tax_total: unknown; grand_total: unknown;
  items?: OrderItem[]; payments?: { id: string; status: string; provider: string }[];
  shipments?: { carrier: string; tracking_number: string; shipped_at?: string }[];
  shipping_address?: Record<string, string>;
}

export default function OrderDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  const [order, setOrder] = useState<Order | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  const load = useCallback(async () => {
    const r = await api<Order>(`/api/v1/orders/${id}`, { token: getTokens()?.access_token ?? null, headers: cartHeaders() });
    if (r.status === 200) setOrder(r.data);
    else setError(r.error ?? '加载失败');
  }, [id]);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  async function cancel() {
    const r = await api(`/api/v1/orders/${id}/cancel`, { method: 'POST', body: { reason: 'customer_cancelled' }, token: getTokens()?.access_token ?? null, idem: true });
    if (r.status !== 200) setMessage(r.error ?? '取消失败');
    else setMessage('订单已取消');
    await load();
  }

  async function confirm() {
    const r = await api(`/api/v1/orders/${id}/confirm`, { method: 'POST', token: getTokens()?.access_token ?? null, idem: true });
    if (r.status !== 200) setMessage(r.error ?? '确认收货失败');
    else setMessage('已确认收货');
    await load();
  }

  async function createPayment() {
    const r = await api<{ id: string }>(`/api/v1/orders/${id}/payments`, { method: 'POST', body: { provider: 'sandbox' }, token: getTokens()?.access_token ?? null, idem: true });
    if (r.status !== 201) setMessage(r.error ?? '创建支付失败');
    else setMessage(`支付单已创建：${r.data.id}（本地开发可运行 sandbox-pay 触发回调）`);
    await load();
  }

  if (error) return <p className="error">{error}</p>;
  if (!order) return <p className="muted">加载中…</p>;

  return (
    <div>
      <h1>订单 {order.order_number}</h1>
      {message ? <p className="ok">{message}</p> : null}
      <div className="card row">
        <span>订单：<OrderStatusBadge value={order.status} /></span>
        <span>支付：<OrderStatusBadge value={order.payment_status} /></span>
        <span>履约：<OrderStatusBadge value={order.fulfillment_status} /></span>
        <span>退款：<OrderStatusBadge value={order.refund_status} /></span>
      </div>
      <div className="card">
        <table>
          <thead><tr><th>商品</th><th>选项</th><th>单价</th><th>数量</th></tr></thead>
          <tbody>
            {(order.items ?? []).map((it) => (
              <tr key={it.id}>
                <td>{it.product_name}<div className="muted">{it.sku_code}</div></td>
                <td>{(it.options ?? []).map((o) => `${o.option_name}: ${o.value}`).join('；')}</td>
                <td>{money(it.unit_price)}</td>
                <td>{it.quantity}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <p style={{ textAlign: 'right' }}>商品小计 {money(order.subtotal)} · 运费 {money(order.shipping_total)} · 税费 {money(order.tax_total)} · <strong>合计 {money(order.grand_total)}</strong></p>
      </div>
      <div className="card">
        <h3>收货地址</h3>
        <p>
          {order.shipping_address?.recipient_name}，{order.shipping_address?.line1}，{order.shipping_address?.city} {order.shipping_address?.postal_code}，{order.shipping_address?.country_code}
        </p>
        {(order.shipments ?? []).length > 0 ? (
          <>
            <h3>物流</h3>
            {(order.shipments ?? []).map((s, i) => (
              <p key={i}>{s.carrier} · {s.tracking_number}<span className="muted">（{s.shipped_at}）</span></p>
            ))}
          </>
        ) : null}
        <div className="row">
          {order.status === 'pending_payment' ? (
            <>
              <button onClick={createPayment}>创建/复用沙箱支付</button>
              <button className="secondary" onClick={cancel}>取消订单</button>
            </>
          ) : null}
          {order.status === 'fulfilled' ? <button onClick={confirm}>确认收货</button> : null}
        </div>
      </div>
    </div>
  );
}
