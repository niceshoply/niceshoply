'use client';
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { getTokens } from '@/lib/session';
import { OrderStatusBadge } from '@/components/theme/OrderStatusBadge';

interface Order { id: string; order_number: string; status: string; payment_status: string; fulfillment_status?: string; refund_status?: string; grand_total: unknown; created_at?: string }

export default function OrdersPage() {
  const [orders, setOrders] = useState<Order[]>([]);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    const t = getTokens();
    if (!t?.access_token) {
      setError('请先登录');
      return;
    }
    const r = await api<{ items?: Order[] }>('/api/v1/orders?limit=20', { token: t.access_token });
    if (r.status === 200) setOrders(r.data.items ?? []);
    else if (r.status === 401) setError('登录已过期，请重新登录');
    else setError(r.error ?? '加载失败');
  }, []);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  return (
    <div>
      <h1>我的订单</h1>
      {error ? <p className="error">{error} {error === '请先登录' ? <a href="/login">去登录</a> : null}</p> : null}
      {orders.length === 0 && !error ? <p className="muted">暂无订单。</p> : null}
      {orders.map((o) => (
        <div className="card row" key={o.id} style={{ justifyContent: 'space-between' }}>
          <div>
            <a href={`/orders/${o.id}`}><strong>{o.order_number}</strong></a>
            <div className="muted">{o.created_at}</div>
          </div>
          <div className="row">
            <OrderStatusBadge value={o.status} />
            <OrderStatusBadge value={o.payment_status} />
            {o.fulfillment_status ? <OrderStatusBadge value={o.fulfillment_status} /> : null}
            <strong>{money(o.grand_total)}</strong>
          </div>
        </div>
      ))}
    </div>
  );
}
