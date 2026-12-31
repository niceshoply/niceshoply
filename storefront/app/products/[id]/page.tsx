// /products/[id]：商品详情（product 模板）；非 UUID 或 API 404 -> notFound()，API 不可达降级为错误态。
import { notFound } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleProductData } from '@/lib/route-data';
import { isUuid } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function ProductDetailPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (!isUuid(id)) notFound();
  const result = await assembleProductData(id);
  if (result.notFound) notFound();
  const props = await buildThemePageProps('product', { params: { id }, data: result.data, routePath: `/products/${id}` });
  return <ThemeRenderer {...props} />;
}
