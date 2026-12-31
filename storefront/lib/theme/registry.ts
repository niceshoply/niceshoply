// 组件 registry v1：元数据（vendored 权威 JSON）+ storefront React 实现映射。
//
// 权威契约源：niceshoply-shared/contracts/manifests/component-registry.v1.json
// 本目录下的 registry.v1.json 为原样 vendored 副本；漂移测试会在共享仓库存在时深比较两者。
// 校验/解析逻辑请使用 validate.ts 中的 REGISTRY（纯数据）；本文件额外绑定 React 组件，
// 仅被 ThemeRenderer 与 registry 完整性测试引用。
import type { ComponentType } from 'react';
import registryJson from './registry.v1.json';
import type { ComponentRegistry, RegistryComponentDecl } from './types';
import { themeComponents } from '@/components/theme/v2';
import type { ThemeComponentProps } from '@/components/theme/v2/shared';

export const REGISTRY_VERSION = '1';
export const registryMetadata = registryJson as unknown as ComponentRegistry;

const DESCRIPTIONS: Record<string, string> = {
  'announcement-bar': '顶部公告条（纯文本+可选链接）',
  header: '站点头部（导航/搜索/购物车入口）',
  footer: '站点页脚',
  'hero-banner': '首页主视觉横幅',
  'featured-collections': '精选分类',
  'featured-products': '精选商品网格',
  'image-with-text': '图文并排区块',
  'rich-text': '受限富文本区块',
  'newsletter-signup': '订阅表单（v0.1 仅前端态）',
  'product-detail': '商品详情主区块（blocks 容器）',
  'product-price': '商品价格 block',
  'product-variant-picker': '规格/SKU/自由选项选择 block',
  'product-buy-button': '加购按钮 block（不承载动态结算）',
  'product-description': '商品描述 block',
  'product-attributes': '商品属性表 block',
  'product-share': '分享/复制链接 block',
  'product-recommendations': '推荐商品',
  'collection-header': '分类页头（名称/描述/图）',
  'collection-filters': '分类筛选器',
  'collection-product-grid': '分类商品网格与分页',
  'search-form': '搜索框',
  'search-results': '搜索结果网格',
  'cart-items': '购物车行列表与数量编辑',
  'cart-summary': '购物车金额/优惠券/备注',
  'cart-checkout-button': '跳转锁定结算页的按钮',
  'page-content': '自定义页面内容',
  'blog-posts': '博客文章列表',
  'article-content': '文章正文',
  'order-lookup-form': '订单公开查询表单',
  'order-status': '订单状态展示',
  'not-found': '404 区块',
  'app-block': 'Theme App Extension 沙箱区块（未安装 App 时不渲染）',
};

export interface ThemeRegistryEntry extends RegistryComponentDecl {
  key: string;
  type: string;
  description: string;
  component: ComponentType<ThemeComponentProps>;
}

/** 按 v1 type 建立的完整映射：{ key,type,templates,blockOnly,settings,blocks,description,component }。 */
export const componentRegistry: Record<string, ThemeRegistryEntry> = Object.fromEntries(
  Object.entries(registryMetadata.components).map(([type, decl]) => [
    type,
    {
      key: type,
      type,
      description: DESCRIPTIONS[type] ?? type,
      templates: decl.templates,
      blockOnly: decl.blockOnly,
      settings: decl.settings,
      blocks: decl.blocks,
      component: themeComponents[type],
    },
  ]),
);

export function getRegistryEntry(type: string): ThemeRegistryEntry | undefined {
  return componentRegistry[type];
}

/** 32 个 v1 组件 type（顺序与契约 JSON 一致）。 */
export const REGISTRY_COMPONENT_TYPES = Object.keys(registryMetadata.components);
