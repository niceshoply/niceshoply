'use client';
// spec: UC-EXT-017
import { useCallback, useEffect, useState } from 'react';
import { api, money } from '@/lib/api';

interface AdminProduct {
  id: string; handle: string; status: string; version: number;
  translations?: { locale: string; name?: string }[];
  skus?: { id: string; sku_code: string; price_minor?: number; price?: unknown; currency?: string; on_hand?: number; available?: number }[];
}

export default function AdminProductsPage() {
  const [products, setProducts] = useState<AdminProduct[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [showCreate, setShowCreate] = useState(false);
  const [handle, setHandle] = useState('');
  const [name, setName] = useState('');
  const [price, setPrice] = useState(1999);
  const [stock, setStock] = useState(10);
  const [skuCode, setSkuCode] = useState('');

  const load = useCallback(async () => {
    const r = await api<{ items?: AdminProduct[] }>('/api/admin/v1/products?limit=50');
    if (r.status === 200) { setProducts(r.data.items ?? []); setError(null); }
    else if (r.status === 401) window.location.href = '/login';
    else setError(r.error ?? '加载失败');
  }, []);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  async function createProduct(e: React.FormEvent) {
    e.preventDefault();
    setMessage(null);
    const code = skuCode || `SKU-${handle.toUpperCase().replace(/[^A-Z0-9]/g, '')}`;
    const r = await api<{ id: string }>('/api/admin/v1/products', {
      method: 'POST',
      idem: true,
      body: {
        handle,
        translations: [{ locale: 'en', name }, { locale: 'zh-CN', name }],
        skus: [{ sku_code: code, price_minor: price, currency: 'USD', initial_on_hand: stock, option_values: [] }],
      },
    });
    if (r.status !== 201) { setMessage(r.error ?? '创建失败'); return; }
    setMessage('商品已创建（草稿）。请在列表中上架。');
    setShowCreate(false); setHandle(''); setName(''); setSkuCode('');
    await load();
  }

  async function publish(p: AdminProduct, action: 'publish' | 'unpublish') {
    const r = await api(`/api/admin/v1/products/${p.id}/${action}`, { method: 'POST', idem: true });
    if (r.status !== 200) setMessage(r.error ?? '操作失败');
    await load();
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>商品</h1>
        <button onClick={() => setShowCreate(!showCreate)}>{showCreate ? '收起' : '新建商品'}</button>
      </div>
      {error ? <p className="error">{error}</p> : null}
      {message ? <p className="ok">{message}</p> : null}
      {showCreate ? (
        <form className="card" onSubmit={createProduct}>
          <h3>新建商品（单 SKU 草稿）</h3>
          <div className="row">
            <div><label>Handle（小写字母/数字/连字符）</label><input required value={handle} onChange={(e) => setHandle(e.target.value)} pattern="[a-z0-9]+(-[a-z0-9]+)*" /></div>
            <div><label>名称</label><input required value={name} onChange={(e) => setName(e.target.value)} /></div>
            <div><label>SKU 编码（可选）</label><input value={skuCode} onChange={(e) => setSkuCode(e.target.value)} /></div>
            <div><label>价格（最小货币单位）</label><input type="number" min={0} value={price} onChange={(e) => setPrice(Number(e.target.value))} /></div>
            <div><label>初始库存</label><input type="number" min={0} value={stock} onChange={(e) => setStock(Number(e.target.value))} /></div>
          </div>
          <div style={{ marginTop: 10 }}><button type="submit">创建草稿</button></div>
        </form>
      ) : null}
      <div className="card">
        <table>
          <thead><tr><th>商品</th><th>Handle</th><th>状态</th><th>SKU / 价格</th><th>操作</th></tr></thead>
          <tbody>
            {products.map((p) => {
              const en = (p.translations ?? []).find((t) => t.locale === 'en');
              return (
                <tr key={p.id}>
                  <td><a href={`/products/${p.id}`}>{en?.name ?? p.id}</a></td>
                  <td><code>{p.handle}</code></td>
                  <td><span className="badge">{p.status}</span></td>
                  <td>
                    {(p.skus ?? []).map((s) => (
                      <div key={s.id}>{s.sku_code} · {money(s.price ?? { amount_minor: s.price_minor, currency: s.currency })}</div>
                    ))}
                  </td>
                  <td className="row">
                    {p.status === 'published' ? (
                      <button className="secondary" onClick={() => publish(p, 'unpublish')}>下架</button>
                    ) : (
                      <button onClick={() => publish(p, 'publish')}>上架</button>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {products.length === 0 && !error ? <p className="muted">暂无商品。</p> : null}
      </div>
    </div>
  );
}
