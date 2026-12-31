// 路由选择与运行时上下文构建（纯函数，无 fs / React 依赖）。
// 约定：锁定交易/认证页永远不进入主题渲染；未登记路由回退旧版 (legacy) 实现。
import type { TemplateName, ThemeRuntimeContext } from './types';

export type RouteKind = 'theme' | 'legacy' | 'locked';

export interface RouteDecision {
  kind: RouteKind;
  template?: TemplateName;
  reason: string;
}

export type RawSearchParams = Record<string, string | string[] | undefined>;
export type RawParams = Record<string, string | string[] | undefined>;

interface ThemeRouteRule {
  pattern: RegExp;
  template: TemplateName;
  reason: string;
}

// 注意规则顺序：/orders/lookup 必须先于 /orders/:id 匹配。
const THEME_ROUTE_RULES: ThemeRouteRule[] = [
  { pattern: /^\/$/, template: 'index', reason: '首页' },
  { pattern: /^\/products\/[^/]+$/, template: 'product', reason: '商品详情' },
  { pattern: /^\/products$/, template: 'collection', reason: '商品列表/筛选' },
  { pattern: /^\/collections\/[^/]+$/, template: 'collection', reason: '分类详情' },
  { pattern: /^\/collections$/, template: 'collection', reason: '分类列表' },
  { pattern: /^\/search$/, template: 'search', reason: '商品搜索' },
  { pattern: /^\/pages\/[^/]+$/, template: 'page', reason: '自定义页面' },
  { pattern: /^\/blog$/, template: 'blog', reason: '博客列表' },
  { pattern: /^\/blog\/[^/]+$/, template: 'article', reason: '文章详情' },
  { pattern: /^\/cart$/, template: 'cart', reason: '购物车' },
  { pattern: /^\/orders\/lookup$/, template: 'order-lookup', reason: '订单查询' },
  { pattern: /^\/orders\/[^/]+$/, template: 'order-status', reason: '订单状态' },
];

const LOCKED_PATTERNS: RegExp[] = [
  /^\/checkout(?:\/|$)/,
  /^\/payment(?:\/|$)/,
  // 支付结果/回调也可能以顶层路径出现（支付结果页、回调页），一并锁定。
  /^\/payment-result(?:\/|$)/,
  /^\/payment-callback(?:\/|$)/,
  /^\/login(?:\/|$)/,
  /^\/register(?:\/|$)/,
  /^\/auth(?:\/|$)/,
  /^\/admin(?:\/|$)/,
];

const LEGACY_PATTERNS: Array<{ pattern: RegExp; reason: string }> = [
  { pattern: /^\/orders$/, reason: '我的订单列表暂无对应 v1 模板，保留旧版实现' },
];

function pathnameOnly(input: string): string {
  const q = input.indexOf('?');
  const hash = input.indexOf('#');
  let end = input.length;
  if (q >= 0) end = Math.min(end, q);
  if (hash >= 0) end = Math.min(end, hash);
  const p = input.slice(0, end);
  return p.startsWith('/') ? p : `/${p}`;
}

/** 锁定交易/认证/后台路由：必须由旧版核心实现接管，禁止主题渲染。 */
export function isLockedRoute(pathname: string): boolean {
  const p = pathnameOnly(pathname);
  return LOCKED_PATTERNS.some((re) => re.test(p));
}

/** 路由 -> 主题模板名；未登记或锁定路由返回 null。 */
export function resolveRouteTemplate(pathname: string): TemplateName | null {
  if (isLockedRoute(pathname)) return null;
  const p = pathnameOnly(pathname);
  for (const rule of THEME_ROUTE_RULES) {
    if (rule.pattern.test(p)) return rule.template;
  }
  return null;
}

/** 完整路由决策（供测试与文档断言：主题 / 旧版 / 锁定）。 */
export function decideRoute(pathname: string): RouteDecision {
  if (isLockedRoute(pathname)) {
    return { kind: 'locked', reason: '锁定交易/认证页由核心旧版实现接管' };
  }
  const p = pathnameOnly(pathname);
  for (const rule of THEME_ROUTE_RULES) {
    if (rule.pattern.test(p)) return { kind: 'theme', template: rule.template, reason: rule.reason };
  }
  const legacy = LEGACY_PATTERNS.find((rule) => rule.pattern.test(p));
  if (legacy) return { kind: 'legacy', reason: legacy.reason };
  return { kind: 'legacy', reason: '未登记主题模板的路由，保留旧版实现' };
}

/** 取同名 query 参数的首个字符串值（用于页面服务端装配与纯函数测试）。 */
export function firstParam(
  params: Record<string, string | string[] | undefined> | Record<string, string | string[]> | undefined,
  key: string,
): string {
  if (!params) return '';
  const v = (params as Record<string, unknown>)[key];
  if (Array.isArray(v)) return typeof v[0] === 'string' ? v[0] : '';
  return typeof v === 'string' ? v : '';
}

function sanitizeParamValue(v: string): string {
  // 控制字符不进入上下文；限制单值长度，避免超大 query 放大 SSR 负载。
  let out = '';
  for (const ch of v) {
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || code === 0x7f) continue;
    out += ch;
  }
  return out.trim().slice(0, 300);
}

export function normalizeParams(params?: RawParams): Record<string, string> {
  const out: Record<string, string> = {};
  if (!params) return out;
  for (const [k, v] of Object.entries(params)) {
    if (!/^[A-Za-z0-9_.-]{1,64}$/.test(k)) continue;
    const raw = Array.isArray(v) ? v[0] : v;
    if (typeof raw !== 'string') continue;
    const s = sanitizeParamValue(raw);
    if (s !== '') out[k] = s.slice(0, 200);
  }
  return out;
}

export function normalizeSearchParams(sp?: RawSearchParams): Record<string, string | string[]> {
  const out: Record<string, string | string[]> = {};
  if (!sp) return out;
  for (const [k, v] of Object.entries(sp)) {
    if (!/^[A-Za-z0-9_.-]{1,64}$/.test(k)) continue;
    if (typeof v === 'string') {
      const s = sanitizeParamValue(v);
      if (s !== '') out[k] = s;
    } else if (Array.isArray(v)) {
      const arr = v
        .filter((x): x is string => typeof x === 'string')
        .map(sanitizeParamValue)
        .filter((x) => x !== '')
        .slice(0, 20);
      if (arr.length > 0) out[k] = arr;
    }
  }
  return out;
}

export interface RouteContextInput {
  locale?: string;
  params?: RawParams;
  searchParams?: RawSearchParams;
  data?: Record<string, unknown>;
}

/** 构建传给 ThemeRenderer 的服务端运行时上下文（保证纯数据、已归一化）。 */
export function buildRouteContext(input: RouteContextInput = {}): ThemeRuntimeContext {
  return {
    locale: input.locale ?? 'zh-CN',
    params: normalizeParams(input.params),
    searchParams: normalizeSearchParams(input.searchParams),
    data: input.data ?? {},
  };
}
