'use client';
import type { ThemeComponentProps } from './registry';

export function Hero(props: ThemeComponentProps) {
  const title = typeof props.title === 'string' ? props.title : 'NiceShoply';
  const subtitle = typeof props.subtitle === 'string' ? props.subtitle : '';
  return (
    <section className="card" style={{ padding: 28 }}>
      <h1 style={{ margin: 0 }}>{title}</h1>
      {subtitle ? <p className="muted">{subtitle}</p> : null}
      <a className="btn" href="/products">浏览全部商品</a>
    </section>
  );
}
