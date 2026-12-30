'use client';
import { useState } from 'react';
import { api, money } from '@/lib/api';
import { OrderStatusBadge } from '@/components/theme/OrderStatusBadge';

interface Lookup { order_number: string; status: string; payment_status: string; fulfillment_status?: string; grand_total?: unknown; items?: { product_name: string; quantity: number }[] }

export default function OrderLookupPage() {
  const [orderNumber, setOrderNumber] = useState('');
  const [email, setEmail] = useState('');
  const [result, setResult] = useState<Lookup | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setError(null);
    setResult(null);
    const r = await api<Lookup>('/api/v1/orders/lookup', { method: 'POST', body: { order_number: orderNumber.trim(), email: email.trim() } });
    if (r.status === 200) setResult(r.data);
    else setError(r.status === 404 ? '未找到匹配的订单（订单号或邮箱不正确）' : r.error ?? '查询失败');
  }

  return (
    <div className="card" style={{ maxWidth: 560 }}>
      <h1>订单查询</h1>
      <form onSubmit={submit}>
        <label>订单号</label>
        <input value={orderNumber} onChange={(e) => setOrderNumber(e.target.value)} placeholder="ORD-YYYYMMDD-NNNN" required style={{ width: '100%' }} />
        <label>下单邮箱</label>
        <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} required style={{ width: '100%' }} />
        <div style={{ marginTop: 12 }}><button type="submit">查询</button></div>
      </form>
      {error ? <p className="error">{error}</p> : null}
      {result ? (
        <div style={{ marginTop: 16 }}>
          <p><strong>{result.order_number}</strong></p>
          <div className="row">
            <OrderStatusBadge value={result.status} />
            <OrderStatusBadge value={result.payment_status} />
            {result.fulfillment_status ? <OrderStatusBadge value={result.fulfillment_status} /> : null}
            <span>{money(result.grand_total)}</span>
          </div>
        </div>
      ) : null}
    </div>
  );
}
