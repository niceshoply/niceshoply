'use client';
// 订单组件：order-lookup-form（公开查询：订单号 + 邮箱，由核心接口校验）
// 与 order-status（展示订单状态；/orders/[id] 由客户端适配层携带登录凭据取数并注入）。
// 视觉遵循 Aurelle：方形表单控件、衬线标题与细分隔线。
import { useState, type FormEvent } from 'react';
import { api, money } from '@/lib/api';
import { getTokens } from '@/lib/session';
import { OrderStatusBadge } from '@/components/theme/OrderStatusBadge';
import type { OrderView } from '@/lib/theme/adapters';
import { EmptyHint, Section, bool, str, type ThemeComponentProps } from './shared';

interface LookupResult {
  order_number: string;
  status: string;
  payment_status: string;
  fulfillment_status?: string;
  grand_total?: unknown;
  items?: { product_name: string; quantity: number }[];
}

interface OrderStatusState {
  loading?: boolean;
  error?: string | null;
}

interface OrderStatusActions {
  onReload?: () => void;
}

export function OrderLookupForm({ settings, ctx }: ThemeComponentProps) {
  const instructions = str(
    settings,
    'instructions',
    'Enter your order number and email to view status.',
  );
  const zh = ctx.locale === 'zh-CN';
  const [orderNumber, setOrderNumber] = useState('');
  const [email, setEmail] = useState('');
  const [result, setResult] = useState<LookupResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setResult(null);
    setBusy(true);
    try {
      // 保留原有公开查询契约：POST /api/v1/orders/lookup { order_number, email }，由核心验证凭据。
      const r = await api<LookupResult>('/api/v1/orders/lookup', {
        method: 'POST',
        body: { order_number: orderNumber.trim(), email: email.trim() },
      });
      if (r.status === 200) setResult(r.data);
      else setError(r.status === 404 ? '未找到匹配的订单（订单号或邮箱不正确）' : r.error ?? '查询失败');
    } catch {
      setError('无法连接 API');
    } finally {
      setBusy(false);
    }
  }

  return (
    <Section className="au-order-section">
      <div className="au-panel au-lookup">
        <span className="au-eyebrow">{zh ? '订单服务' : 'Client care'}</span>
        <h1 className="au-page-title">{zh ? '订单查询' : 'Order lookup'}</h1>
        <p className="au-page-lede">{instructions}</p>
        <form onSubmit={submit} className="au-form">
          <div className="au-field-block">
            <label htmlFor="ns-lookup-order">{zh ? '订单号' : 'Order number'}</label>
            <input
              id="ns-lookup-order"
              value={orderNumber}
              onChange={(e) => setOrderNumber(e.target.value)}
              placeholder="ORD-YYYYMMDD-NNNN"
              required
            />
          </div>
          <div className="au-field-block">
            <label htmlFor="ns-lookup-email">{zh ? '下单邮箱' : 'Email'}</label>
            <input
              id="ns-lookup-email"
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              required
            />
          </div>
          <button type="submit" className="au-solid-btn" disabled={busy}>
            {zh ? '查询' : 'Lookup'}
          </button>
        </form>
        {error ? <p className="error" role="alert">{error}</p> : null}
        {result ? (
          <div className="au-lookup-result">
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
    </Section>
  );
}

export function OrderStatus({ settings, ctx }: ThemeComponentProps) {
  const showItems = bool(settings, 'show_items', true);
  const showShipping = bool(settings, 'show_shipping', true);
  const order = ctx.data.order as OrderView | undefined;
  const state = (ctx.data.orderStatusState && typeof ctx.data.orderStatusState === 'object'
    ? ctx.data.orderStatusState
    : {}) as OrderStatusState;
  const actions = ctx.data.orderStatusActions && typeof ctx.data.orderStatusActions === 'object'
    ? (ctx.data.orderStatusActions as OrderStatusActions)
    : null;
  const [message, setMessage] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  if (state.loading) {
    return (
      <Section>
        <EmptyHint>订单加载中…</EmptyHint>
      </Section>
    );
  }

  if (state.error) {
    const needLogin = state.error.includes('登录') || state.error.includes('401');
    return (
      <Section className="au-order-section">
        <div className="au-panel">
          <p className="error">{state.error}</p>
          {needLogin ? <a href="/login" className="au-solid-btn">前往登录</a> : null}
        </div>
      </Section>
    );
  }

  if (!order) {
    return (
      <Section>
        <EmptyHint>请通过订单查询页并完成验证后查看订单状态。</EmptyHint>
      </Section>
    );
  }

  async function runAction(kind: 'cancel' | 'confirm' | 'pay') {
    if (!order || !actions) return;
    setBusy(true);
    setMessage(null);
    try {
      const token = getTokens()?.access_token ?? null;
      const base = `/api/v1/orders/${encodeURIComponent(order.id)}`;
      let r;
      if (kind === 'cancel') {
        r = await api(base + '/cancel', { method: 'POST', body: { reason: 'customer_cancelled' }, token, idem: true });
        if (r.status === 200) setMessage('订单已取消');
        else setMessage(r.error ?? '取消失败');
      } else if (kind === 'confirm') {
        r = await api(base + '/confirm', { method: 'POST', token, idem: true });
        if (r.status === 200) setMessage('已确认收货');
        else setMessage(r.error ?? '确认收货失败');
      } else {
        const pay = await api<{ id: string }>(base + '/payments', { method: 'POST', body: { provider: 'sandbox' }, token, idem: true });
        if (pay.status === 201) setMessage(`支付单已创建：${pay.data.id}（本地开发可运行 sandbox-pay 触发回调）`);
        else setMessage(pay.error ?? '创建支付失败');
      }
      actions.onReload?.();
    } catch {
      setMessage('无法连接 API');
    } finally {
      setBusy(false);
    }
  }

  return (
    <Section className="au-order-section">
      <div className="au-panel au-order">
        <span className="au-eyebrow">我的订单</span>
        <h1 className="au-page-title">{order.order_number}</h1>
        <div className="row au-order-badges">
          <OrderStatusBadge value={order.status} />
          <OrderStatusBadge value={order.payment_status} />
          {order.fulfillment_status ? <OrderStatusBadge value={order.fulfillment_status} /> : null}
          {order.refund_status ? <OrderStatusBadge value={order.refund_status} /> : null}
          <span className="au-order-total">{money(order.grand_total)}</span>
        </div>
        {message ? <p className="ok" role="status">{message}</p> : null}
        {showItems && order.items.length > 0 ? (
          <div className="au-table-wrap">
            <table className="au-spec-table au-order-table">
              <thead>
                <tr><th>商品</th><th>选项</th><th>单价</th><th>数量</th></tr>
              </thead>
              <tbody>
                {order.items.map((it) => (
                  <tr key={it.id}>
                    <td>
                      {it.product_name}
                      {it.sku_code ? <div className="muted">{it.sku_code}</div> : null}
                    </td>
                    <td>{it.options.map((o) => `${o.option_name}: ${o.value}`).join('；')}</td>
                    <td>{it.unit_price ? money(it.unit_price) : ''}</td>
                    <td>{it.quantity}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : null}
        {order.subtotal || order.grand_total ? (
          <p className="au-order-totals">
            {order.subtotal ? <span>商品小计 {money(order.subtotal)} · </span> : null}
            {order.shipping_total ? <span>运费 {money(order.shipping_total)} · </span> : null}
            {order.tax_total ? <span>税费 {money(order.tax_total)} · </span> : null}
            {order.discount_total ? <span>优惠 {money(order.discount_total)} · </span> : null}
            <strong>合计 {money(order.grand_total)}</strong>
          </p>
        ) : null}
        {showShipping && (order.shipping || order.shipments.length > 0) ? (
          <div className="au-order-shipping">
            {order.shipping?.address ? (
              <p className="muted">收货地址：{order.shipping.address}</p>
            ) : null}
            {order.shipments.map((s, i) => (
              <p key={s.id ?? i} className="muted">
                {s.carrier} · {s.tracking_number}
                {s.shipped_at ? <span>（{s.shipped_at}）</span> : null}
              </p>
            ))}
            {order.shipments.length === 0 && order.shipping?.tracking_number ? (
              <p className="muted">运单号：{order.shipping.tracking_number}</p>
            ) : null}
          </div>
        ) : null}
        {actions ? (
          <div className="row au-order-actions">
            {order.status === 'pending_payment' ? (
              <>
                <button type="button" className="au-solid-btn" onClick={() => runAction('pay')} disabled={busy}>创建/复用沙箱支付</button>
                <button type="button" className="au-outline-btn" onClick={() => runAction('cancel')} disabled={busy}>取消订单</button>
              </>
            ) : null}
            {order.status === 'fulfilled' ? (
              <button type="button" className="au-solid-btn" onClick={() => runAction('confirm')} disabled={busy}>确认收货</button>
            ) : null}
          </div>
        ) : null}
      </div>
    </Section>
  );
}
