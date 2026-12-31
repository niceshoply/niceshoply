'use client';
// Theme Renderer：把 resolveTemplate 产出的纯 JSON 组件树渲染为白名单 React 组件。
// - 根节点注入 --ns-* CSS 变量与 theme-root class；
// - blocks 按 blockOrder 通过 renderBlocks 插槽传给父组件（如 product-detail）；
// - 未知组件安全跳过并记录，不执行任何主题脚本，不使用 dangerouslySetInnerHTML。
import { Component, type ErrorInfo, type ReactNode } from 'react';
import type {
  ResolvedBlock,
  ResolvedPage,
  ResolvedSection,
  ThemeRuntimeContext,
  TokenSet,
} from '@/lib/theme/types';
import { tokensToStyle } from '@/lib/theme/tokens';
import { recordRenderError } from '@/lib/theme/render';
import { componentRegistry } from '@/lib/theme/registry';
import { ThemeRuntimeReactContext, type ThemeComponentProps } from './v2/shared';

const CHROME_TYPES = new Set(['announcement-bar', 'header', 'footer']);

export interface ThemeRendererProps {
  page: ResolvedPage;
  locale?: string;
  tokens?: TokenSet;
  ctx?: Partial<ThemeRuntimeContext>;
  /** 渲染期错误回调（未知组件/组件异常）。 */
  onError?: (at: string, message: string) => void;
}

function defaultCtx(locale: string, ctx?: Partial<ThemeRuntimeContext>): ThemeRuntimeContext {
  return {
    locale,
    params: ctx?.params ?? {},
    searchParams: ctx?.searchParams ?? {},
    data: ctx?.data ?? {},
  };
}

function BlockNode({ block, ctx, onError }: {
  block: ResolvedBlock;
  ctx: ThemeRuntimeContext;
  onError?: ThemeRendererProps['onError'];
}) {
  const entry = componentRegistry[block.type];
  if (!entry || !entry.component) {
    const msg = `未知 block 组件已跳过: ${block.type}`;
    recordRenderError('render:block', msg);
    onError?.('render:block', msg);
    return null;
  }
  const Cmp = entry.component;
  const props: ThemeComponentProps = {
    section: { key: block.key, type: block.type, settings: block.settings, blocks: [] },
    settings: block.settings,
    blocks: [],
    ctx,
    renderBlocks: () => null,
  };
  return <Cmp {...props} />;
}

function SectionNode({ section, ctx, onError }: {
  section: ResolvedSection;
  ctx: ThemeRuntimeContext;
  onError?: ThemeRendererProps['onError'];
}) {
  const entry = componentRegistry[section.type];
  if (!entry || !entry.component) {
    const msg = `未知 section 组件已跳过: ${section.type}`;
    recordRenderError('render:section', msg);
    onError?.('render:section', msg);
    return null;
  }
  const Cmp = entry.component;
  const renderBlocks = () => (
    <>
      {section.blocks.map((b) => (
        <BlockNode key={b.key} block={b} ctx={ctx} onError={onError} />
      ))}
    </>
  );
  const props: ThemeComponentProps = {
    section,
    settings: section.settings,
    blocks: section.blocks,
    ctx,
    renderBlocks,
  };
  return <Cmp {...props} />;
}

class RenderErrorBoundary extends Component<
  { children: ReactNode; fallback: ReactNode },
  { hasError: boolean }
> {
  state = { hasError: false };

  static getDerivedStateFromError() {
    return { hasError: true };
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    recordRenderError('render:boundary', `${error.message}${info.componentStack ?? ''}`);
  }

  render() {
    return this.state.hasError ? this.props.fallback : this.props.children;
  }
}

export function ThemeRenderer({ page, locale = 'en', tokens, ctx, onError }: ThemeRendererProps) {
  const runtimeCtx = defaultCtx(locale, ctx);
  const rootStyle = tokens ? tokensToStyle(tokens) : undefined;

  return (
    <ThemeRuntimeReactContext.Provider value={runtimeCtx}>
      <div className="theme-root" data-template={page.template} style={rootStyle}>
        <RenderErrorBoundary
          fallback={
            <div style={{ maxWidth: 720, margin: '0 auto', padding: '48px 24px', textAlign: 'center' }}>
              <h1>NiceShoply</h1>
              <p className="muted">页面部分内容暂时不可用，请稍后刷新。</p>
              <a className="btn" href="/">返回首页</a>
            </div>
          }
        >
          {page.sections.map((section) => {
            const node = <SectionNode key={section.key} section={section} ctx={runtimeCtx} onError={onError} />;
            if (CHROME_TYPES.has(section.type)) return node;
            return (
              <div
                key={section.key}
                className="ns-container"
                style={{ maxWidth: 'var(--ns-layout-page-width)', margin: '0 auto', padding: '0 24px' }}
              >
                {node}
              </div>
            );
          })}
        </RenderErrorBoundary>
      </div>
    </ThemeRuntimeReactContext.Provider>
  );
}
