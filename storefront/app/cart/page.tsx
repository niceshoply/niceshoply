// /cart：购物车（cart 模板）。购物车数据依赖浏览器端 X-Cart-Token / 登录令牌，
// 由主题 cart-items / cart-summary / cart-checkout-button 组件在客户端调用 /api/v1/cart；
// 结算仍跳转锁定页 /checkout。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function CartPage() {
  const props = await buildThemePageProps('cart', { routePath: '/cart' });
  return <ThemeRenderer {...props} />;
}
