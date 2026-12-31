// 渲染容错入口（规范 §10.4）：解析/校验失败 -> 记录错误 -> 默认主题同名模板 -> 最小内置兜底。
// 任何路径都不向 React 渲染层抛异常，避免白屏。
import { minimalFallbackPage, resolveTemplate } from './resolve';
import type { ResolvedPage, ThemeBundle, ThemeRuntimeContext } from './types';

export interface ThemeRenderError {
  at: string;
  message: string;
  time: string;
}

/** 进程内错误计数/最近错误（可被监控/后台读取；测试可 reset）。 */
const renderErrors: ThemeRenderError[] = [];
let errorCount = 0;

export function recordRenderError(at: string, message: string): void {
  errorCount += 1;
  renderErrors.push({ at, message, time: new Date().toISOString() });
  if (renderErrors.length > 100) renderErrors.shift();
}

export function getRenderErrorCount(): number {
  return errorCount;
}

export function getRecentRenderErrors(): readonly ThemeRenderError[] {
  return renderErrors;
}

export function resetRenderErrors(): void {
  errorCount = 0;
  renderErrors.length = 0;
}

export interface RenderPageOptions {
  /** 回退主题（通常是内置默认主题）；与主主题相同或省略时直接走最小兜底。 */
  fallbackBundle?: ThemeBundle | null;
  locale?: string;
  ctx?: Partial<ThemeRuntimeContext>;
  /** 可注入错误回调（服务端日志/指标）。 */
  onError?: (err: ThemeRenderError) => void;
}

export type RenderSource = 'active' | 'default' | 'minimal';

export interface RenderPageResult {
  page: ResolvedPage;
  source: RenderSource;
  degraded: boolean;
  errors: string[];
  /** 实际产出页面所用的主题包（可能是回退主题）。 */
  bundle: ThemeBundle | null;
}

function emit(
  errors: string[],
  at: string,
  err: unknown,
  onError?: (e: ThemeRenderError) => void,
): void {
  const message = err instanceof Error ? err.message : String(err);
  errors.push(`[${at}] ${message}`);
  recordRenderError(at, message);
  onError?.({ at, message, time: new Date().toISOString() });
}

/**
 * 解析模板为稳定组件树；主主题失败时回退默认主题，默认主题也失败时使用最小内置树。
 * 注意：本函数只做数据解析，不执行 React 渲染；未知组件由 ThemeRenderer 安全跳过。
 */
export function renderPage(
  bundle: ThemeBundle | null | undefined,
  templateName: string,
  options: RenderPageOptions = {},
): RenderPageResult {
  const errors: string[] = [];
  const { fallbackBundle, ctx, onError } = options;

  if (bundle) {
    try {
      const page = resolveTemplate(bundle, templateName, ctx);
      return { page, source: 'active', degraded: false, errors, bundle };
    } catch (err) {
      emit(errors, `resolve:${bundle.manifest?.id ?? 'unknown'}@${bundle.manifest?.version ?? '?'}:${templateName}`, err, onError);
    }
  }

  if (fallbackBundle && fallbackBundle !== bundle) {
    try {
      const page = resolveTemplate(fallbackBundle, templateName, ctx);
      return { page, source: 'default', degraded: true, errors, bundle: fallbackBundle };
    } catch (err) {
      emit(errors, `fallback:${fallbackBundle.manifest?.id ?? 'default'}:${templateName}`, err, onError);
    }
  } else if (bundle) {
    // 主主题即默认主题且失败：记录第二次尝试无意义，直接兜底。
  }

  const page = minimalFallbackPage(templateName, errors[0]);
  return { page, source: 'minimal', degraded: true, errors, bundle: fallbackBundle ?? bundle ?? null };
}
