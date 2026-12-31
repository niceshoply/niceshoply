'use client';
// spec: UC-EXT-017
import { useParams } from 'next/navigation';
import { ExtensionSlotHost } from '@/components/ExtensionSlotHost';

export default function AdminProductDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  return (
    <div>
      <p className="muted"><a href="/products">← 返回商品列表</a></p>
      <h1>商品详情</h1>
      <div className="card">
        <p className="muted">商品 ID：<code>{id || '—'}</code></p>
        <p className="muted">安装并启用声明 product.details.card 的扩展后，扩展卡片将显示在下方。</p>
      </div>
      <ExtensionSlotHost slot="product.details.card" resourceId={id} title="扩展应用" />
    </div>
  );
}
