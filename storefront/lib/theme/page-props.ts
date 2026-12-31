// 服务端路由页面公共装配：解析 active 主题（远程 API / 本地默认）-> renderPage（含兜底）-> 传给 ThemeRenderer 的 props。
// 仅被 app/**/page.tsx 服务端组件调用；不进入客户端 bundle。
import { loadDefaultTheme } from '@/lib/theme/loader';
import { isNextDynamicServerError, resolveActiveThemeBundle } from '@/lib/theme/remote';
import { renderPage } from '@/lib/theme/render';
import { minimalFallbackPage } from '@/lib/theme/resolve';
import { buildRouteContext, type RawParams, type RawSearchParams } from '@/lib/theme/routes';
import type {
  ResolvedPage,
  TemplateName,
  ThemeBundle,
  ThemeRuntimeContext,
  TokenSet,
} from '@/lib/theme/types';

export const THEME_LOCALE = 'zh-CN';

export interface ThemePageProps {
  page: ResolvedPage;
  locale: string;
  tokens?: TokenSet;
  ctx: ThemeRuntimeContext;
}

export interface BuildThemePageOptions {
  locale?: string;
  params?: RawParams;
  searchParams?: RawSearchParams;
  data?: Record<string, unknown>;
  /** 当前页面路径（写入 ctx.data.routePath，供筛选表单等组件构造同页 GET 请求）。 */
  routePath?: string;
}

function tryLoadDefaultTheme(): ThemeBundle | null {
  try {
    return loadDefaultTheme();
  } catch {
    return null;
  }
}

export async function buildThemePageProps(
  template: TemplateName,
  options: BuildThemePageOptions = {},
): Promise<ThemePageProps> {
  const locale = options.locale ?? THEME_LOCALE;
  const data: Record<string, unknown> = { ...(options.data ?? {}) };
  if (options.routePath && data.routePath === undefined) data.routePath = options.routePath;
  const ctx = buildRouteContext({
    locale,
    params: options.params,
    searchParams: options.searchParams,
    data,
  });

  let activeBundle: ThemeBundle | null = null;
  let fallbackBundle: ThemeBundle | null = null;

  try {
    const resolved = await resolveActiveThemeBundle();
    activeBundle = resolved.bundle;
    if (resolved.source === 'api' && activeBundle) {
      // 远程主题生效时仍以本地默认主题作为 fallbackBundle：缺模板/解析失败时优雅降级。
      fallbackBundle = tryLoadDefaultTheme();
    } else {
      // 本地来源：active 即本地默认主题（加载失败时为 null，走最小兜底）。
      if (!activeBundle) activeBundle = tryLoadDefaultTheme();
      fallbackBundle = activeBundle;
    }
  } catch (err) {
    // Next 动态渲染控制流错误必须抛回；resolveActiveThemeBundle 约定不抛错，此处仅防御意外异常。
    if (isNextDynamicServerError(err)) throw err;
    console.warn('[theme-page-props] 解析 active 主题异常，回退本地默认主题', err);
    activeBundle = tryLoadDefaultTheme();
    fallbackBundle = activeBundle;
  }

  if (activeBundle) {
    const result = renderPage(activeBundle, template, { fallbackBundle, locale, ctx });
    return {
      page: result.page,
      locale,
      tokens: result.bundle?.manifest.tokens,
      ctx,
    };
  }

  return {
    page: minimalFallbackPage(template),
    locale,
    ctx,
  };
}
