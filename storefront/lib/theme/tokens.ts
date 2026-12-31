// 设计 Token → CSS 变量（--ns-*），变量名与 niceshoply-shared/ui/src/tokens.css 对齐。
import type { CSSProperties } from 'react';
import type { TokenSet } from './types';

export type CssVarMap = Record<`--ns-${string}`, string>;

function px(n: number): string {
  return `${n}px`;
}

/**
 * 把 theme.json.tokens 转为可注入根节点 style 的 CSS 自定义属性映射。
 * 数值型尺寸统一补 px；headingScale 为无单位倍率。
 */
export function tokensToCssVars(tokens: TokenSet): CssVarMap {
  return {
    '--ns-color-background': tokens.color.background,
    '--ns-color-surface': tokens.color.surface,
    '--ns-color-text': tokens.color.text,
    '--ns-color-muted': tokens.color.muted,
    '--ns-color-primary': tokens.color.primary,
    '--ns-color-on-primary': tokens.color.onPrimary,
    '--ns-color-border': tokens.color.border,

    '--ns-typography-font-family': tokens.typography.fontFamily,
    '--ns-typography-base-size': px(tokens.typography.baseSize),
    '--ns-typography-heading-scale': String(tokens.typography.headingScale),

    '--ns-radius-small': px(tokens.radius.small),
    '--ns-radius-medium': px(tokens.radius.medium),
    '--ns-radius-large': px(tokens.radius.large),

    '--ns-spacing-unit': px(tokens.spacing.unit),
    '--ns-spacing-section-gap': px(tokens.spacing.sectionGap),

    '--ns-layout-page-width': px(tokens.layout.pageWidth),
  };
}

/** React CSSProperties 可用对象（自定义属性键需要类型断言）。 */
export function tokensToStyle(tokens: TokenSet): CSSProperties {
  return tokensToCssVars(tokens) as unknown as CSSProperties;
}
