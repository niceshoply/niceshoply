'use client';
import type { ThemeComponentProps } from './registry';

export function Footer(props: ThemeComponentProps) {
  return (
    <footer className="muted" style={{ borderTop: '1px solid var(--line)', marginTop: 32, paddingTop: 16 }}>
      {typeof props.text === 'string' ? props.text : 'NiceShoply — 模块化电商内核默认主题'} · <a href="/pages/about">关于我们</a>
    </footer>
  );
}
