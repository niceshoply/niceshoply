'use client';
// 旧版锁定页（checkout / login / orders）的页脚：与 Aurelle 主题页脚保持统一的分栏亚麻色风格。
import type { ThemeComponentProps } from './registry';

export function Footer(props: ThemeComponentProps) {
  const text = typeof props.text === 'string' && props.text
    ? props.text
    : 'Aurelle — 以简约剪裁与天然面料，陪伴每一个日常。';
  return (
    <footer className="au-footer au-legacy-footer">
      <div className="au-footer-grid">
        <div className="au-footer-brand">
          <a href="/" className="au-brand">Aurelle</a>
          <p className="au-footer-text">{text}</p>
        </div>
        <div className="au-footer-col">
          <strong>选购</strong>
          <a href="/products">全部商品</a>
          <a href="/collections">全部分类</a>
          <a href="/cart">购物车</a>
        </div>
        <div className="au-footer-col">
          <strong>客户服务</strong>
          <a href="/orders">我的订单</a>
          <a href="/orders/lookup">订单查询</a>
          <a href="/login">会员登录</a>
        </div>
        <div className="au-footer-col">
          <strong>探索</strong>
          <a href="/">首页</a>
          <a href="/pages/about">关于我们</a>
          <a href="/blog">品牌杂志</a>
        </div>
      </div>
      <div className="au-credits">
        <span>© {new Date().getFullYear()} Aurelle</span>
        <span>由 NiceShoply 驱动</span>
      </div>
    </footer>
  );
}
