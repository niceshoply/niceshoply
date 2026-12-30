// 内置默认主题组件 registry v1 初始实现（与 contracts/manifests/component-registry.v1.json 的白名单组件键对应）。
// Theme Renderer 骨架：页面只通过 registry 中的组件键组合渲染，不允许主题注入任意脚本/结算逻辑。
import type { ComponentType } from 'react';

export type ThemeComponentProps = Record<string, unknown>;

export interface ThemeComponent {
  key: string;
  version: number;
  description: string;
  component: ComponentType<ThemeComponentProps>;
}

import { Hero } from './Hero';
import { ProductCard } from './ProductCard';
import { PriceTag } from './PriceTag';
import { OrderStatusBadge } from './OrderStatusBadge';
import { Footer } from './Footer';

export const registry: Record<string, ThemeComponent> = {
  'commerce.hero': { key: 'commerce.hero', version: 1, description: '首页主视觉（标题/副标题/CTA）', component: Hero },
  'commerce.product-card': { key: 'commerce.product-card', version: 1, description: '商品卡片（名称/价格/图片）', component: ProductCard },
  'commerce.price-tag': { key: 'commerce.price-tag', version: 1, description: '金额展示（最小货币单位转本地化）', component: PriceTag },
  'commerce.order-status-badge': { key: 'commerce.order-status-badge', version: 1, description: '订单/支付/履约/退款状态徽标', component: OrderStatusBadge },
  'commerce.footer': { key: 'commerce.footer', version: 1, description: '页脚（不承载结算/支付逻辑）', component: Footer },
};

export function getThemeComponent(key: string): ThemeComponent | undefined {
  return registry[key];
}
