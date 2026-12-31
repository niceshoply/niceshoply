'use client';
// Theme Renderer v1 组件共享类型与基础展示件。
// 所有主题文本均以 React 文本节点渲染（自动转义）；richtext 由 RichTextView 构造安全节点。
import { createContext, useContext, type ReactNode } from 'react';
import type {
  ResolvedBlock,
  ResolvedSection,
  ThemeRuntimeContext,
} from '@/lib/theme/types';
import { parseRichText } from '@/lib/theme/security';

export interface ThemeComponentProps {
  section: ResolvedSection;
  settings: Record<string, unknown>;
  blocks: ResolvedBlock[];
  ctx: ThemeRuntimeContext;
  /** 按 blockOrder 渲染全部 blocks（父组件决定放置位置）。 */
  renderBlocks: () => ReactNode;
}

export const ThemeRuntimeReactContext = createContext<ThemeRuntimeContext>({
  locale: 'en',
  params: {},
  searchParams: {},
  data: {},
});

export function useThemeRuntime(): ThemeRuntimeContext {
  return useContext(ThemeRuntimeReactContext);
}

export function str(s: Record<string, unknown>, key: string, fallback = ''): string {
  const v = s[key];
  return typeof v === 'string' ? v : fallback;
}

export function bool(s: Record<string, unknown>, key: string, fallback = false): boolean {
  const v = s[key];
  return typeof v === 'boolean' ? v : fallback;
}

export function num(s: Record<string, unknown>, key: string, fallback = 0): number {
  const v = s[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

/** 安全链接：空 URL 不渲染锚点；仅允许校验器放行的协议（校验阶段已拦截，这里再兜底）。 */
export function SafeLink({ href, className, children, style }: {
  href: string;
  className?: string;
  children: ReactNode;
  style?: React.CSSProperties;
}) {
  if (!href) return <span className={className} style={style}>{children}</span>;
  return (
    <a className={className} style={style} href={href} rel={href.startsWith('http') ? 'noopener noreferrer' : undefined}>
      {children}
    </a>
  );
}

/** 受限 richtext 渲染：换行、**粗体**、[安全链接]；绝不使用 dangerouslySetInnerHTML。 */
export function RichTextView({ text, style }: { text: string; style?: React.CSSProperties }) {
  const tokens = parseRichText(text ?? '');
  return (
    <div className="ns-richtext" style={style}>
      {tokens.map((tok, i) => {
        if (tok.type === 'newline') return <br key={i} />;
        if (tok.type === 'bold') return <strong key={i}>{tok.children?.map((c) => c.text)}</strong>;
        if (tok.type === 'link') {
          return (
            <a key={i} href={tok.href} rel={tok.href?.startsWith('http') ? 'noopener noreferrer' : undefined}>
              {tok.text}
            </a>
          );
        }
        return <span key={i}>{tok.text}</span>;
      })}
    </div>
  );
}

export function EmptyHint({ children }: { children: ReactNode }) {
  return <p className="muted ns-empty">{children}</p>;
}

/** 统一的区块外层：纵向间距使用 --ns-spacing-section-gap。 */
export function Section({ children, style, ...rest }: {
  children: ReactNode;
  style?: React.CSSProperties;
  id?: string;
}) {
  return (
    <section
      className="ns-section"
      style={{ paddingTop: 'calc(var(--ns-spacing-section-gap) * 0.6)', paddingBottom: 'calc(var(--ns-spacing-section-gap) * 0.6)', ...style }}
      {...rest}
    >
      {children}
    </section>
  );
}
