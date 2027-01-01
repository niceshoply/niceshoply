// /products/[id]：商品详情（product 模板），同时接受规范别名 handle 与历史 UUID（RFC-2027-011）。
// - UUID：按 id 取详情，命中后 308 永久重定向到 /products/{handle}（保持旧链接可用）；无合法 handle 或降级错误态按原 UUID 渲染。
// - handle：格式非法或未命中 -> notFound()；命中 -> 详情 + 推荐；旧 handle 经 redirects 解析为 /products/{新 handle} -> 308；否则 notFound()。
// - API 不可达/5xx：沿用 productError 降级为错误态（不抛 500）。
import { notFound, permanentRedirect } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleProductData, assembleProductDataByHandle, canonicalProductPath } from '@/lib/route-data';
import { isUuid } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function ProductDetailPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (isUuid(id)) {
    const result = await assembleProductData(id);
    if (result.notFound) notFound();
    const canonical = canonicalProductPath(result.data);
    if (canonical) permanentRedirect(canonical);
    const props = await buildThemePageProps('product', { params: { id }, data: result.data, routePath: `/products/${id}` });
    return <ThemeRenderer {...props} />;
  }
  const result = await assembleProductDataByHandle(id);
  if (result.redirectTo) permanentRedirect(result.redirectTo);
  if (result.notFound) notFound();
  const props = await buildThemePageProps('product', { params: { id }, data: result.data, routePath: `/products/${id}` });
  return <ThemeRenderer {...props} />;
}
