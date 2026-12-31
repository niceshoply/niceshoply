'use client';
// registry v1 type -> React 实现映射（32 个白名单组件，缺一不可）。
// 主题 JSON 只能引用这里登记的 type；主题自身不能注册新组件。
import type { ComponentType } from 'react';
import type { ThemeComponentProps } from './shared';

import { AnnouncementBar, Header, Footer } from './chrome';
import {
  HeroBanner, FeaturedCollections, FeaturedProducts, ImageWithText, RichText, NewsletterSignup,
} from './home';
import {
  ProductDetail, ProductPrice, ProductVariantPicker, ProductBuyButton,
  ProductDescription, ProductAttributes, ProductShare, ProductRecommendations,
} from './product';
import {
  CollectionHeader, CollectionFilters, CollectionProductGrid, SearchForm, SearchResults,
} from './catalog';
import { CartItems, CartSummary, CartCheckoutButton } from './cart';
import { PageContent, BlogPosts, ArticleContent } from './content';
import { OrderLookupForm, OrderStatus } from './order';
import { NotFound, AppBlock } from './feedback';

export const themeComponents: Record<string, ComponentType<ThemeComponentProps>> = {
  // 全局
  'announcement-bar': AnnouncementBar,
  header: Header,
  footer: Footer,
  // 首页
  'hero-banner': HeroBanner,
  'featured-collections': FeaturedCollections,
  'featured-products': FeaturedProducts,
  'image-with-text': ImageWithText,
  'rich-text': RichText,
  'newsletter-signup': NewsletterSignup,
  // 商品
  'product-detail': ProductDetail,
  'product-price': ProductPrice,
  'product-variant-picker': ProductVariantPicker,
  'product-buy-button': ProductBuyButton,
  'product-description': ProductDescription,
  'product-attributes': ProductAttributes,
  'product-share': ProductShare,
  'product-recommendations': ProductRecommendations,
  // 分类
  'collection-header': CollectionHeader,
  'collection-filters': CollectionFilters,
  'collection-product-grid': CollectionProductGrid,
  // 搜索
  'search-form': SearchForm,
  'search-results': SearchResults,
  // 购物车
  'cart-items': CartItems,
  'cart-summary': CartSummary,
  'cart-checkout-button': CartCheckoutButton,
  // 内容
  'page-content': PageContent,
  'blog-posts': BlogPosts,
  'article-content': ArticleContent,
  // 订单
  'order-lookup-form': OrderLookupForm,
  'order-status': OrderStatus,
  // 错误
  'not-found': NotFound,
  // 扩展
  'app-block': AppBlock,
};

export function getThemeComponent(type: string): ComponentType<ThemeComponentProps> | undefined {
  return themeComponents[type];
}
