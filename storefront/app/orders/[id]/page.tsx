// /orders/[id]：订单状态（order-status 模板）。
// 数据获取保留旧版鉴权逻辑（localStorage Bearer token + X-Cart-Token），由客户端适配层在浏览器取数后
// 交给 ThemeRenderer 渲染；非法订单 ID 直接 404。
import { notFound } from 'next/navigation';
import { OrderStatusRoute } from '@/components/theme/OrderStatusRoute';
import { isUuid } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function OrderStatusPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (!isUuid(id)) notFound();
  const props = await buildThemePageProps('order-status', { params: { id }, routePath: `/orders/${id}` });
  return (
    <OrderStatusRoute
      page={props.page}
      locale={props.locale}
      tokens={props.tokens}
      orderId={id}
    />
  );
}
