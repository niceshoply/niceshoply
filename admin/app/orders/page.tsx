'use client';
// spec: UC-EXT-017
import { useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { ExtensionSlotHost } from '@/components/ExtensionSlotHost';

interface Order { id: string; order_number: string; email: string; status: string; payment_status: string; fulfillment_status: string; refund_status: string; grand_total: unknown; created_at?: string }

export default function AdminOrdersPage() {
  const [orders, setOrders] = useState<Order[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [query, setQuery] = useState('');

  useEffect(() => {
    api<{ items?: Order[] }>('/api/admin/v1/orders?limit=50')
      .then((r) => {
        if (r.status === 200) setOrders(r.data.items ?? []);
        else if (r.status === 401) window.location.href = '/login';
        else setError(r.error ?? '加载失败');
      })
      .catch(() => setError('无法连接 API'));
  }, []);

  const filtered = orders.filter((o) => !query || o.order_number.includes(query) || o.email.includes(query));
  return (
    <div>
      <h1>订单</h1>
      {error ? <p className="error">{error}</p> : null}
      <div className="card row">
        <input placeholder="按订单号 / 邮箱筛选" value={query} onChange={(e) => setQuery(e.target.value)} style={{ width: 280 }} />
      </div>
      <div className="card">
        <table>
          <thead><tr><th>订单号</th><th>邮箱</th><th>订单</th><th>支付</th><th>履约</th><th>退款</th><th>金额</th></tr></thead>
          <tbody>
            {filtered.map((o) => (
              <tr key={o.id}>
                <td><a href={`/orders/${o.id}`}>{o.order_number}</a></td>
                <td>{o.email}</td>
                <td><span className="badge">{o.status}</span></td>
                <td><span className="badge">{o.payment_status}</span></td>
                <td><span className="badge">{o.fulfillment_status}</span></td>
                <td><span className="badge">{o.refund_status}</span></td>
                <td>{money(o.grand_total)}</td>
              </tr>
            ))}
          </tbody>
        </table>
        {filtered.length === 0 && !error ? <p className="muted">暂无订单。</p> : null}
      </div>

      <ExtensionSlotHost slot="orders.index.bulk" resourceId="orders" title="扩展批量操作" />
    </div>
  );
}
