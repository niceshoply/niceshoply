'use client';
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';
import { cartHeaders, getCartNote, getTokens, setCartNote } from '@/lib/session';

interface Quote {
  subtotal?: unknown; tax_total?: unknown; shipping_total?: unknown; grand_total?: unknown;
  pricing_version?: string; price_changed?: boolean;
}
interface MoneyLike { amount_minor?: number; currency?: string }
interface ShippingOption { id: string; label: string; amount?: MoneyLike; amount_minor?: number }

// 配送方式金额：契约 Quote.shipping_options[].amount 为 Money；兼容旧形状 amount_minor。
function shippingOptionMoney(m: ShippingOption, fallbackCurrency: string) {
  const minor = typeof m.amount?.amount_minor === 'number' ? m.amount.amount_minor : m.amount_minor;
  return money({ amount_minor: minor, currency: m.amount?.currency ?? fallbackCurrency });
}

// 后端英文错误统一映射为中文提示。
function friendlyError(raw: string | undefined, fallback: string): string {
  if (!raw) return fallback;
  if (raw === 'cart is empty') return '购物车为空，请先添加商品后再结算';
  return raw;
}

const ADDRESS_FIELDS: { key: string; label: string; required?: boolean }[] = [
  { key: 'recipient_name', label: '收件人', required: true },
  { key: 'line1', label: '地址行 1', required: true },
  { key: 'line2', label: '地址行 2' },
  { key: 'city', label: '城市', required: true },
  { key: 'province', label: '省/州' },
  { key: 'postal_code', label: '邮编' },
  { key: 'country_code', label: '国家代码（ISO-2）', required: true },
  { key: 'phone', label: '电话' },
];

export default function CheckoutPage() {
  const [address, setAddress] = useState<Record<string, string>>({ country_code: 'US' });
  const [methodId, setMethodId] = useState('standard');
  const [quote, setQuote] = useState<Quote | null>(null);
  const [methods, setMethods] = useState<ShippingOption[]>([]);
  const [email, setEmail] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<{ orderNumber: string; orderId: string; paymentId?: string; redirectUrl?: string } | null>(null);
  const [busy, setBusy] = useState(false);

  const loadQuote = useCallback(async () => {
    const r = await api<Quote & { shipping_options?: ShippingOption[] }>('/api/v1/checkout/quote', {
      method: 'POST', body: { address, shipping_method_id: methodId }, headers: cartHeaders(), token: getTokens()?.access_token ?? null, idem: true,
    });
    if (r.status === 200) {
      setQuote(r.data);
      setMethods(r.data.shipping_options ?? []);
      setError(null);
    } else {
      setError(friendlyError(r.error, '报价失败（请确认购物车非空）'));
    }
  }, [address, methodId]);

  useEffect(() => {
    const t = getTokens();
    if (t?.access_token) {
      api<{ email?: string }>('/api/v1/auth/me', { token: t.access_token }).then((r) => {
        if (r.status === 200 && typeof r.data.email === 'string') setEmail(r.data.email);
      }).catch(() => undefined);
    }
    loadQuote().catch(() => setError('无法连接 API'));
    // 仅首次进入时报价
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  async function placeOrder() {
    setBusy(true);
    setError(null);
    try {
      const note = getCartNote();
      const r = await api<{ id: string; order_number: string }>('/api/v1/orders', {
        method: 'POST',
        body: {
          email, shipping_address: address, shipping_method_id: methodId, pricing_version: quote?.pricing_version ?? '',
          ...(note ? { note } : {}),
        },
        headers: cartHeaders(),
        token: getTokens()?.access_token ?? null,
        idem: true,
      });
      if (r.status !== 201) {
        setError(r.status === 409 ? `${friendlyError(r.error, '下单冲突')}（价格或库存已变化，请重新报价）` : friendlyError(r.error, '下单失败'));
        return;
      }
      setCartNote('');
      const orderId = r.data.id;
      // 创建沙箱支付意图（同一订单重复调用复用同一支付单）
      const pay = await api<{ id: string; redirect_url?: string }>(`/api/v1/orders/${orderId}/payments`, {
        method: 'POST', body: { provider: 'sandbox' }, token: getTokens()?.access_token ?? null, idem: true,
      });
      setResult({
        orderNumber: r.data.order_number,
        orderId,
        paymentId: pay.status === 201 ? pay.data.id : undefined,
        redirectUrl: pay.status === 201 ? pay.data.redirect_url : undefined,
      });
    } catch {
      setError('无法连接 API');
    } finally {
      setBusy(false);
    }
  }

  if (result) {
    return (
      <div className="card">
        <h1>订单已创建</h1>
        <p>订单号：<strong>{result.orderNumber}</strong>（状态：待支付）</p>
        {result.paymentId ? (
          <p>
            支付单：<code>{result.paymentId}</code>
            <br />
            <span className="muted">沙箱支付：本地开发环境可运行 <code>go run ./cmd/sandbox-pay -payment {result.paymentId} -status succeeded</code> 触发签名回调；回调成功后订单变为已支付。</span>
          </p>
        ) : (
          <p className="error">支付意图创建失败，可在订单详情页重试。</p>
        )}
        <div className="row">
          <a className="btn" href={`/orders/${result.orderId}`}>查看订单</a>
          <a href="/orders/lookup">订单查询</a>
        </div>
      </div>
    );
  }

  return (
    <div>
      <h1>结算</h1>
      {error ? <p className="error">{error}</p> : null}
      <div className="card">
        <h3>收货地址</h3>
        <div className="grid" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(220px, 1fr))' }}>
          {ADDRESS_FIELDS.map((f) => (
            <div key={f.key}>
              <label>{f.label}{f.required ? ' *' : ''}</label>
              <input
                value={address[f.key] ?? ''}
                onChange={(e) => setAddress({ ...address, [f.key]: e.target.value })}
                style={{ width: '100%' }}
              />
            </div>
          ))}
        </div>
        <label>联系邮箱 *</label>
        <input value={email} onChange={(e) => setEmail(e.target.value)} style={{ width: 320 }} />
        <div className="row" style={{ marginTop: 12 }}>
          <button className="secondary" onClick={() => loadQuote().catch(() => setError('报价失败'))}>重新报价</button>
        </div>
      </div>

      <div className="card">
        <h3>配送方式与价格明细</h3>
        {methods.length > 0 ? (
          <div className="row">
            {methods.map((m) => (
              <label key={m.id} className="row" style={{ margin: 0 }}>
                <input type="radio" name="ship" checked={methodId === m.id} onChange={() => { setMethodId(m.id); setTimeout(() => loadQuote().catch(() => undefined), 0); }} />
                {m.label}（{shippingOptionMoney(m, quote ? (quote.grand_total as { currency?: string })?.currency ?? 'USD' : 'USD')}）
              </label>
            ))}
          </div>
        ) : (
          <p className="muted">当前币种未配置配送方式（运费 0）。</p>
        )}
        {quote ? (
          <table style={{ marginTop: 12 }}>
            <tbody>
              <tr><td>商品小计</td><td>{money(quote.subtotal)}</td></tr>
              <tr><td>税费</td><td>{money(quote.tax_total)}</td></tr>
              <tr><td>运费</td><td>{money(quote.shipping_total)}</td></tr>
              <tr><td><strong>应付总额</strong></td><td><strong>{money(quote.grand_total)}</strong></td></tr>
            </tbody>
          </table>
        ) : null}
        {quote?.price_changed ? <p className="error">价格已发生变化，请确认最新金额后下单。</p> : null}
        <div className="row" style={{ marginTop: 16 }}>
          <button onClick={placeOrder} disabled={busy || !quote || !email}>{busy ? '提交中…' : '提交订单并创建支付'}</button>
        </div>
      </div>
    </div>
  );
}
