'use client';
// spec: UC-EXT-017
import { useCallback, useEffect, useState } from 'react';
import { useParams } from 'next/navigation';
import { api, money } from '@/lib/api';
import { ExtensionSlotHost } from '@/components/ExtensionSlotHost';

interface AdminOrder {
  id: string; order_number: string; email: string; status: string; payment_status: string; fulfillment_status: string; refund_status: string;
  subtotal: unknown; shipping_total: unknown; tax_total: unknown; grand_total: unknown; version?: number;
  items?: { id: string; product_name: string; sku_code: string; quantity: number; unit_price: unknown; line_total?: unknown; options?: { option_name: string; value: string }[]; attributes?: { name: string; value: string }[] }[];
  payments?: { id: string; status: string; provider: string; amount?: unknown; external_txn_id?: string }[];
  refunds?: { id: string; refund_number: string; status: string; amount: unknown; reason?: string; failure_reason?: string }[];
  shipments?: { id: string; carrier: string; tracking_number: string; shipped_at?: string }[];
  status_history?: { field: string; from: string; to: string; reason?: string; changed_by: string; changed_at: string }[];
  shipping_address?: Record<string, string>;
}

export default function AdminOrderDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  const [order, setOrder] = useState<AdminOrder | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [carrier, setCarrier] = useState('UPS');
  const [tracking, setTracking] = useState('');
  const [refundAmount, setRefundAmount] = useState(0);
  const [refundReason, setRefundReason] = useState('customer_request');
  const [restock, setRestock] = useState(true);

  const load = useCallback(async () => {
    const r = await api<AdminOrder>(`/api/admin/v1/orders/${id}`);
    if (r.status === 200) { setOrder(r.data); setError(null); }
    else if (r.status === 401) window.location.href = '/login';
    else setError(r.status === 404 || r.error === 'order not found' ? '订单不存在或已被删除' : r.error ?? '加载失败');
  }, [id]);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  async function ship() {
    setMessage(null);
    const r = await api(`/api/admin/v1/orders/${id}/shipments`, { method: 'POST', idem: true, body: { carrier, tracking_number: tracking } });
    if (r.status !== 201) setMessage(r.error ?? '发货失败');
    else setMessage('已发货');
    await load();
  }

  async function refund() {
    setMessage(null);
    const r = await api(`/api/admin/v1/orders/${id}/refunds`, {
      method: 'POST', idem: true,
      body: { amount_minor: refundAmount, currency: order?.grand_total && typeof order.grand_total === 'object' ? (order.grand_total as { currency?: string }).currency ?? 'USD' : 'USD', reason: refundReason, restock },
    });
    if (r.status !== 201) setMessage(r.error ?? '退款失败');
    else setMessage('退款请求已处理');
    await load();
  }

  async function adminCancel() {
    const r = await api(`/api/admin/v1/orders/${id}/cancel`, { method: 'POST', idem: true, body: { reason: 'admin_cancelled' } });
    if (r.status !== 200) setMessage(r.error ?? '取消失败');
    await load();
  }

  if (error) {
    return (
      <div>
        <p className="error">{error}</p>
        <a href="/orders">← 返回订单列表</a>
      </div>
    );
  }
  if (!order) return <p className="muted">加载中…</p>;

  const canShip = order.status === 'paid' || order.status === 'processing';
  const canRefund = order.payment_status === 'succeeded' || order.payment_status === 'partially_refunded';

  return (
    <div>
      <h1>订单 {order.order_number}</h1>
      {message ? <p className="ok">{message}</p> : null}
      <div className="card row">
        <span>订单 <span className="badge">{order.status}</span></span>
        <span>支付 <span className="badge">{order.payment_status}</span></span>
        <span>履约 <span className="badge">{order.fulfillment_status}</span></span>
        <span>退款 <span className="badge">{order.refund_status}</span></span>
        <span className="muted">{order.email}</span>
      </div>

      <div className="card">
        <h3>商品明细</h3>
        <table>
          <thead><tr><th>商品 / 选项</th><th>单价</th><th>数量</th><th>小计</th></tr></thead>
          <tbody>
            {(order.items ?? []).map((it) => (
              <tr key={it.id}>
                <td>
                  {it.product_name} <span className="muted">{it.sku_code}</span>
                  <div className="muted">{(it.options ?? []).map((o) => `${o.option_name}: ${o.value}`).join('；')}</div>
                  {(it.attributes ?? []).length > 0 ? <div className="muted">{(it.attributes ?? []).map((a) => `${a.name}: ${a.value}`).join('；')}</div> : null}
                </td>
                <td>{money(it.unit_price)}</td>
                <td>{it.quantity}</td>
                <td>{money(it.line_total ?? it.unit_price)}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <p style={{ textAlign: 'right' }}>小计 {money(order.subtotal)} · 运费 {money(order.shipping_total)} · 税费 {money(order.tax_total)} · <strong>合计 {money(order.grand_total)}</strong></p>
      </div>

      <div className="card">
        <h3>发货</h3>
        {canShip ? (
          <div className="row">
            <input value={carrier} onChange={(e) => setCarrier(e.target.value)} placeholder="承运商" style={{ width: 160 }} />
            <input value={tracking} onChange={(e) => setTracking(e.target.value)} placeholder="运单号" style={{ width: 220 }} />
            <button onClick={ship} disabled={!tracking}>整单发货</button>
          </div>
        ) : (
          <p className="muted">当前状态（{order.status}）不可发货。</p>
        )}
        {(order.shipments ?? []).map((s) => (
          <p key={s.id} className="muted">{s.carrier} · {s.tracking_number} · {s.shipped_at}</p>
        ))}
      </div>

      <div className="card">
        <h3>退款</h3>
        {canRefund ? (
          <div className="row">
            <input type="number" min={1} value={refundAmount} onChange={(e) => setRefundAmount(Number(e.target.value))} placeholder="退款金额（分）" style={{ width: 180 }} />
            <input value={refundReason} onChange={(e) => setRefundReason(e.target.value)} placeholder="原因" style={{ width: 220 }} />
            <label className="row" style={{ margin: 0 }}><input type="checkbox" checked={restock} onChange={(e) => setRestock(e.target.checked)} /> 回补库存</label>
            <button onClick={refund} disabled={refundAmount <= 0}>发起退款</button>
          </div>
        ) : (
          <p className="muted">当前支付状态（{order.payment_status}）不可退款。</p>
        )}
        {(order.refunds ?? []).map((r) => (
          <p key={r.id} className="muted">{r.refund_number} · {r.status} · {money(r.amount)} {r.failure_reason ? `（${r.failure_reason}）` : ''}</p>
        ))}
      </div>

      <div className="card row">
        {order.status === 'pending_payment' ? <button className="secondary" onClick={adminCancel}>取消订单</button> : null}
        <button className="secondary" onClick={() => load().catch(() => undefined)}>刷新</button>
      </div>

      <div className="card">
        <h3>状态历史</h3>
        <table>
          <tbody>
            {(order.status_history ?? []).map((h, i) => (
              <tr key={i}><td>{h.field}</td><td>{h.from} → {h.to}</td><td>{h.reason}</td><td className="muted">{h.changed_by}</td><td className="muted">{h.changed_at}</td></tr>
            ))}
          </tbody>
        </table>
      </div>

      <ExtensionSlotHost slot="order.details.card" resourceId={id} title="扩展应用" />
    </div>
  );
}
