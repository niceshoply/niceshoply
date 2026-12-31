// /orders/lookup：公开订单查询（order-lookup 模板）；表单提交 POST /api/v1/orders/lookup 由核心校验凭据。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function OrderLookupPage() {
  const props = await buildThemePageProps('order-lookup', { routePath: '/orders/lookup' });
  return <ThemeRenderer {...props} />;
}
